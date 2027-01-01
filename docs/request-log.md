# Request log plugin

Request logging is a **replaceable capability** (an ability with pluggable
implementations), not a plugin chain. One edge middleware wraps the data plane, tees the
client-side request/response bodies for the captured inference ingresses, and hands them to
whatever implementation is selected — the core only knows the plugin interface and three
configuration strings. It is **off by default**: `-request-log=none` (the default) does
not install the middleware, does not write any request/response body to disk, and does not
register the admin read routes. Enabling it needs **no SQL migration**: the core schema
(`sql/init.sql`) is unchanged.

This document is the source of truth for the plugin contract, per-implementation
configuration, and how to add a new implementation. The HTTP contract (endpoints,
payloads, error codes) lives in [API.md](API.md) §3.12 and [openapi.yaml](openapi.yaml).
[API.zh-CN.md](API.zh-CN.md) and [request-log.zh-CN.md](request-log.zh-CN.md) are the
Chinese mirrors.

The MCP plane (`/mcp*`) does not go through this plugin — see "Caveats and known
differences"; its call audit is the `mcp_tool_calls` rows described in [mcp.md](mcp.md).

## Core configuration

| Flag | Environment variable | Default | Meaning |
|------|----------------------|---------|---------|
| `-request-log` | `AIGATE_REQUEST_LOG` | `none` | Implementation name. |
| `-request-log-config` | `AIGATE_REQUEST_LOG_CONFIG` | `""` | JSON object string (flag/env), overriding the YAML `integrations.request-log.config` nested config. |

Precedence is flag > env > YAML > default. The core only
validates the *shape*: a non-empty name, and that a non-empty config value is a JSON object
(the YAML `integrations.request-log.config` nested mapping is serialized into a JSON object
string by the loader).
The content of that object belongs to the implementation — the core has no
`es_endpoints`-style field. An unknown implementation name is rejected at startup. The
config is validated even when `-request-log=none`, so invalid JSON still
refuses startup.

Built-in implementations: `none` (no-op), `sqlite`, `postgres`, `mysql`, `es`, `cls`.

## Plugin contract

`internal/requestlog` defines the interface, the named registry and the selector. The
contract files depend only on the standard library; implementation files may depend on
whatever they need (`gorm.io/gorm` + `github.com/glebarez/sqlite` for sqlite, `gorm.io/gorm` + `gorm.io/driver/postgres` (pgx) for postgres, `gorm.io/gorm` + `gorm.io/driver/mysql` for mysql, `net/http`
for es, `tencentcloud-sdk-go` for cls). The admin plane depends only on the narrow `Reader` interface, never on gorm.

```go
type Plugin interface {
    Name() string
    Init(ctx context.Context, raw json.RawMessage) error // parse/validate own config, create table/index/connection
    Write(ctx context.Context, entries []Entry) error    // batch write, called by the async queue
    Search(ctx context.Context, q Query) (Page, error)   // list read
    Get(ctx context.Context, id string) (*Entry, error)  // detail read
    Prune(ctx context.Context, before time.Time) (int64, error)
    Retention() time.Duration                            // <= 0 disables the prune loop
    Close() error
}

type Reader interface {   // all the admin plane needs
    Search(ctx context.Context, q Query) (Page, error)
    Get(ctx context.Context, id string) (*Entry, error)
}

type Factory func() Plugin
func Register(name string, f Factory)   // called from each implementation's init; duplicate name panics
func Names() []string                   // sorted names, used in startup error messages
func Open(ctx context.Context, name string, raw json.RawMessage) (Plugin, error)
```

`Open` looks the name up in the registry, constructs an instance and calls `Init`; an
unknown name returns `unknown request log implementation %q (available: cls, es, mysql, none, postgres, sqlite)`
and **refuses to start** rather than silently falling back. `none` is itself a registered
implementation, so it goes through the same code path.

`Entry` is the full record. `Row` (the list row) is `Entry` minus the four large fields
`request_body`, `response_body`, `request_headers`, `response_headers` — the list API
never pulls bodies back. `Query` carries all filter fields as UTC values; `Page` carries
`rows`, `total`, `page`, `page_size`. The exact JSON field names are in
[API.md](API.md) §3.12.

`Entry` and `Row` both carry `provider_model_id`: the auto-increment `ai_model.id` of
the upstream model actually used or last attempted for the request (a routing fallback
records the last attempt). `0` / absent means no upstream was attempted — including
requests rejected before forwarding (authentication, routing, quota, rate-limit
admission, protocol guards, or a pre-call guardrail) — as well as old logs written
before this field existed. `model` remains the requested model name parsed from the
request body, not the upstream row. The list filter is an exact integer match; `0` /
absent means "no filter".

Each request gets a 16-random-byte (32 hex char) ID, set on the response header
`X-AIGate-Request-Id` before the handler runs, and stored as the row `id`.

## Adding an implementation (three steps)

All implementations live in the **same package** `internal/requestlog`, so an `init()` in
a new file is always compiled into the binary — `cmd/aigate` needs no new import and the
core needs no changes.

1. **New file in `internal/requestlog`** implementing `requestlog.Plugin` (and `Reader`):
   its own config struct, an `Init` that parses/validates config and creates its
   table/index, plus `Write` / `Search` / `Get` / `Prune` / `Retention` / `Close`. It
   owns its schema and its config; the core knows neither.
2. **`init()` calls `Register(name, factory)`** in that file, e.g.
   `func init() { Register("myimpl", func() Plugin { return &myImpl{} }) }`. Names must be
   unique (duplicate registration panics, like `registerStrategy`).
3. **Select it with `-request-log=<name>`** and supply its own config via the YAML
   `integrations.request-log.config` nested section or `-request-log-config` /
   `AIGATE_REQUEST_LOG_CONFIG` (prefer the YAML file for secrets). Nothing
   else changes: the middleware, queue, retention loop and admin routes are
   implementation-agnostic.

Keep the read implementations behaviourally aligned: the same `Query` must produce the
same field set, the same half-open date semantics and the same pagination window, so a
filter never silently works in one backend and is ignored in another.

## Implementation configuration

Config is a JSON object. Omitted keys take the implementation's defaults; `{}` works only
when the implementation has no required keys (`sqlite`; `postgres` / `mysql` require `dsn`; `es` requires `endpoints`, `cls`
requires `region` / `topic_id` / `secret_id` / `secret_key`). Invalid config is a startup
error, never silently normalised.

### sqlite

```json
{"path":"request-logs.db","retention_days":7}
```

| Key | Default | Notes |
|-----|---------|-------|
| `path` | `request-logs.db` | SQLite file, relative to the process working directory. |
| `retention_days` | `7` | `0` = never prune; upper bound `36500`. |

The plugin opens its own SQLite file and creates the `request_logs` table and indexes
itself. It is a **local, single-process store** — for a shared, searchable store in a
MySQL production deployment, use `es`. It does not touch `sql/init.sql`.

### es

```json
{"endpoints":["http://es:9200"],"index":"aigate-request-logs","retention_days":7,"timeout":"5s"}
```

Authentication fields (add them to the same object):

```json
{
  "endpoints": ["http://es:9200"],
  "index": "aigate-request-logs",
  "username": "elastic",
  "password": "<secret>",
  "api_key": "",
  "retention_days": 7,
  "timeout": "5s"
}
```

| Key | Default | Notes |
|-----|---------|-------|
| `endpoints` | (required) | ES REST endpoints; non-empty. |
| `index` | `aigate-request-logs` | Index name; created with mappings if absent. |
| `username` / `password` | `""` | Basic auth. |
| `api_key` | `""` | `Authorization: ApiKey <...>`; **mutually exclusive with `password`** (giving both is an error). |
| `retention_days` | `7` | `0` = never prune; upper bound `36500`. |
| `timeout` | `5s` | Parsed with `time.ParseDuration` (e.g. `5s`, `10s`); must be positive. |

Only stdlib `net/http` is used (`_bulk` / `_search` / `_doc` / `_delete_by_query`), so
there is no new dependency and no version probing; target ES 8.x/9.x. Endpoints come
from operator config, not from request input — do not put untrusted addresses there.

Only the first `endpoints` entry is used; the rest are ignored; v1 provides no failover
or load balancing.

**Startup is fail-fast.** With `-request-log=es`, `Init` probes the index (HEAD) and
creates it with mappings (PUT) when absent, before the gateway starts serving. ES must be
reachable and the index creatable **before startup**, otherwise the gateway refuses to
start; the probe is bounded by `http.Client.Timeout` (`timeout`, default `5s`). This
asymmetry with runtime is intentional: after startup, ES failures are warn-only (the
async writer logs and drops batches, prune failures are logged) and never block the data
plane.

### cls

Tencent Cloud Log Service (CLS). Fully implements `Write` / `Search` / `Get`; the admin
list/detail and the WebUI request-log page keep the same semantics.

```json
{
  "region": "ap-guangzhou",
  "topic_id": "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx",
  "secret_id": "<AKID...>",
  "secret_key": "<secret>",
  "timeout": "10s",
  "compress_type": "lz4"
}
```

| Key | Default | Meaning |
|-----|---------|---------|
| `region` | (required) | CLS region, e.g. `ap-guangzhou`. |
| `topic_id` | (required) | Log topic ID (not the name). |
| `secret_id` / `secret_key` | (required) | Permanent AK/SK. |
| `timeout` | `10s` | SDK request timeout; must be positive and is truncated to whole seconds. |
| `compress_type` | `""` | `lz4` / `zstd` / `""` (no compression). |

**There is no `retention_days`.** CLS cannot delete by condition; retention is owned by the
**log topic's lifecycle configuration**. The gateway never prunes (`Retention()` is always
`0`, no prune loop, `Prune` is a no-op).

**Permissions.** The key needs both **write** on the topic and **`ModifyIndex`** (control
plane). Put it in the 0600 YAML configuration file's `integrations.request-log.config` nested
section or the `AIGATE_REQUEST_LOG_CONFIG` environment variable, not on the command line.

The implementation uses `tencentcloud-sdk-go` (the generic cloud API SDK, not the
CLS-only SDK) for `DescribeIndex` / `ModifyIndex` / `SearchLog` / `UploadLog`. The
`LogGroupList` for `UploadLog` is built by a hand-written protobuf encoder (`cls_pb.go`),
so no `protoc` toolchain is needed.

**Startup is fail-fast.** `Init` probes the index with `DescribeIndex`: creates it via
`ModifyIndex` when absent, **validates field types** and fills missing fields when present
(keeping operator-added rules); probe failure, auth failure, a missing topic, or a
**type mismatch on an existing field** (e.g. `status_code` built as `text`) all refuse
startup — index type decides search semantics, and a wrong type silently breaks filtering,
which is harder to diagnose than a startup failure.

Indexed fields (`clsIndexFields` in `cls.go` is the single source of truth): `id` / `method`
/ `path` / `model` / `api_key_hash` / `error` / `stream` / `truncated` are `text` (`stream` /
`truncated` hold `"true"` / `"false"`; CLS has no boolean index), `provider_model_id` /
`status_code` / `latency_ms` / `ttft_ms` are `long`. The four body/header fields are **not indexed**. `created_at` is
**also not indexed**: the time range is filtered by `SearchLog`'s `From` / `To` parameters
(log timestamps), not CQL; it is written only as a field to restore the time for detail.

**Search** uses CQL explicitly (`QuerySyntax=1`). Non-time filters map to CQL: strings as
`field:"value"`, exact numeric matches as `field:N`, numeric ranges as
`field>=a AND field<=b` (CQL has no `[a TO b]`). `q` is
free text; its CQL special characters (including `|`) are escaped and searched literally —
an unescaped `|` opens a SQL pipe and changes the returned columns. `start` / `end` are
passed as `SearchLog`'s `From` / `To`, and `page` / `page_size` become `Offset` /
`Limit`. A final condition over 12KB (the CLS limit) returns an error.

**Time window**: defaults to the last 7 days (both `Search` and `Get`).

**Total**: `SearchLogResponse` has no direct total, so `Search` issues two calls — one for
the raw logs, one for `<condition> | select count(*)`. If the count fails, `total` degrades
to `0` and results are still returned.

**Pagination**: `page_size` is capped at **500** (= `queryparams.MaxPageSize`). CLS `Limit`
can reach 1000, but CLS cannot project fields server-side like es's `_source`, so every
result carries the full bodies; the cap keeps a single list request from allocating too
much memory.

**Batching and fault tolerance**: a single LogGroup is capped at 5MB, so `Write` splits into
multiple `UploadLog` calls by byte budget (including per-field encoding overhead); a failing
batch does not abort the rest, and the first error is returned for the writer to log.

## Read API and all 14 filter parameters

`GET /admin/request-logs` (list) and `GET /admin/request-logs/{id}` (detail) are
registered **only when a plugin is enabled**; both sit behind the existing admin auth
subtree (admin role required). The list returns `{"logs":[...],"total":N,"page":P,"page_size":S}`:
each plugin `Row` (metadata only — no bodies or headers) plus admin-plane derived fields:
`username` / `key_name` resolved from `api_key_hash` against current keys/users, and
`agent` / `prompt_tokens` / `completion_tokens` / `prompt_cache_read_tokens` / `cost_platform_nanos` /
`provider` enriched from the matching usage log by completion time and latency (empty or
`0` when unmatched). The detail returns the full `Entry` (the Row plus `request_body`,
`response_body`, `request_headers`, `response_headers`); it does not add the derived
fields, so they are empty/`0` in detail responses.

All 14 filter parameters are optional and combinable; `0` / empty means "no filter":

| # | Parameter | Meaning |
|---|-----------|---------|
| 1 | `start` | Range start (inclusive). |
| 2 | `end` | Range end (see date semantics below). |
| 3 | `api_key_id` | Key ID; translated by the admin plane to the key's current `proxy_token_hash`. Unknown key → 404. Wins over `api_key_hash`. |
| 4 | `api_key_hash` | Direct credential sha256 hex filter. |
| 5 | `model` | Exact raw model name parsed from the request body. It may be a downstream service-model alias; the response body echoes the canonical service-model name, so `model=<canonical-name>` does not match alias requests. |
| 6 | `provider_model_id` | Exact match on the upstream model actually used or last attempted (`ai_model.id`); `0` / absent means no filter. |
| 7 | `path` | Exact ingress path, e.g. `/v1/messages`. |
| 8 | `status_code` | Exact HTTP status code. |
| 9 | `stream` | Boolean parsed with `strconv.ParseBool` (`true` / `false` and its other accepted forms); non-boolean → 400 `invalid stream`. |
| 10 | `min_latency_ms` | Inclusive lower latency bound. |
| 11 | `max_latency_ms` | Inclusive upper latency bound; `min > max` → 400. |
| 12 | `q` | Full text, best effort over `request_body` and `response_body`: `LIKE` in sqlite / postgres / mysql, `multi_match` in es. No consistent scoring is promised. |
| 13 | `page` | 1-based, default `1`. |
| 14 | `page_size` | Default `50`, capped at `500`. |

## Date and pagination semantics

The backends consume the same normalised, **half-open UTC interval
`[start, end)`**: `created_at >= start AND created_at < end` (never `BETWEEN`, which
would drop everything after 00:00 on the `end` day).

- `start` / `end` accept `YYYY-MM-DD` (business timezone, whole day) or RFC3339
  (`2026-11-25T10:30:00+08:00` / `...Z`). A value containing `T` is parsed as RFC3339.
- For a **date** `end`, the day is **inclusive**: it is converted to an exclusive upper
  bound by adding one day (`+1 day`). For an **RFC3339** `end`, the supplied instant is
  already the exclusive upper bound.
- `start > end` → `400 invalid time range`.
- `page` / `page_size` default to `1` / `50`, `page_size` is capped at `500`, and the
  shared **`maxResultWindow = 10000`** applies: `(page-1)*page_size + page_size > 10000`
  → `400 page out of range`. sqlite's / postgres's / mysql's `OFFSET` has no such limit, so the check is applied
  in the shared parser to keep the backends identical. Results are ordered
  `created_at DESC` (newest first).
- A `YYYY-MM-DD` value in `/admin/request-logs` is interpreted in the **configured
  business timezone** (`-timezone`, default `Asia/Shanghai`): the whole local day, with
  `end` inclusive. This differs from `/admin/usage/logs`, which keeps the project's
  existing UTC-calendar-day label convention (`ParseUsageFilter` /
  `model.ParseDateLabel`); do not assume the two endpoints share a day boundary.
- `created_at` is the **capture-completion instant** (response written / stream ended),
  not the request-arrival time. A long SSE stream can therefore be logged on the day
  after it started and is filtered by that completion day.

## Rotate caveat

`api_key_id` is translated to the key's **current** `proxy_token_hash` at query time.
After a key **rotate** (or delete), that hash changes, so `api_key_id` only matches rows
recorded *after* the rotate. **Older rows are reachable only via `api_key_hash`**, i.e.
by passing the sha256 hex of the old credential directly. This is why the direct
`api_key_hash` filter exists; keep a record of old hashes if you need to audit rotated
keys.

## Security

- Credential headers (`Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, any
  `*-key` / `*-token` / `*-secret` / `*-password` header) and transport/framing headers
  (`Connection`, `Keep-Alive`, `Proxy-Connection`, `TE`, `Trailer`, `Transfer-Encoding`,
  `Upgrade`, `Content-Length`) are **never stored**; only `hex(sha256(token))` is kept,
  under the same algorithm as `model.HashToken`. All other request and response headers
  are recorded as-is as JSON objects, including custom headers (e.g. `x-opencode-session-id`).
- The **raw plugin config is never logged** and never put into argv display: startup logs
  only carry the implementation name. ES `password` / `api_key` and CLS `secret_key` live
  inside that config, so **prefer the 0600 YAML configuration file's
  `integrations.request-log.config` nested section or the `AIGATE_REQUEST_LOG_CONFIG`
  environment variable** over the `-request-log-config` flag, which would expose secrets in
  the process command line.
- Bodies are captured as the client sent and saw them, except that keyword guardrail
  matches are replaced with masked fragments (`ab****om`; a value of ≤4 runes becomes
  `****`) before storage — the original text and any reversible token are never stored.
  PII not matched by any guardrail rule is still stored raw. The request body is capped
  by the data-plane request body limit (`-max-request-body-mb`, default 200 MiB), and the
  response body at 1 MiB (`truncated` marks a cut). They may contain prompts and other
  user data — set retention to match your compliance requirements. Do not put untrusted
  addresses in `endpoints`.

## Retention

Retention is per-implementation, configured with `retention_days`. `0` means **never
prune**; the default is `7` days and the upper bound is `36500` (avoiding
`time.Duration` overflow). The gateway prunes once at startup and then hourly by calling
`Plugin.Prune(ctx, now-retention)`; `none` starts no prune loop. Pruning is best effort —
a failure is logged, not returned to the caller.

**CLS is the exception**: it has no `retention_days`, `Retention()` is always `0`, no prune
loop starts, and retention is owned by the CLS log topic lifecycle configuration.

### postgres

```json
{"dsn":"postgres://aigate:password@127.0.0.1:5432/requestlog?sslmode=disable","retention_days":7}
```

| Key | Default | Notes |
|-----|---------|-------|
| `dsn` | none (required) | PostgreSQL DSN in URL form (`postgres://...`) or keyword form (`host=... port=... dbname=...`). |
| `retention_days` | `7` | `0` = never prune; upper bound `36500`. |

The plugin connects via GORM (`gorm.io/driver/postgres`, pgx under the hood) to `dsn` and
runs `AutoMigrate` on its own `request_logs` table and indexes in that database at startup
(`created_at` is `timestamptz`), never touching business tables. Use a **separate database**
(e.g. `requestlog`) with a dedicated role in production; it does not change `sql/init.sql`
or `sql/init-postgres.sql`. The connection pool is capped at 20 max open / 5 max idle
connections, and writes are idempotent by primary key `id` (`ON CONFLICT DO NOTHING`).

1. Create the database once manually: `CREATE DATABASE requestlog OWNER aigate;`.
2. Set `-request-log=postgres` (or `AIGATE_REQUEST_LOG=postgres`) and
   `-request-log-config='{"dsn":"postgres://aigate:password@127.0.0.1:5432/requestlog?sslmode=disable","retention_days":7}'`
   (or `AIGATE_REQUEST_LOG_CONFIG`, or the YAML `integrations.request-log.config` nested section).

Unit tests for config parsing and query building run without a live PostgreSQL. Live
PostgreSQL integration tests are enabled by setting `AIGATE_TEST_REQUESTLOG_PG_DSN` to a
dedicated test database (they drop and recreate `request_logs` there).
### mysql

```json
{"dsn":"aigate:password@tcp(127.0.0.1:3306)/requestlog?charset=utf8mb4","retention_days":7}
```

| Key | Default | Notes |
|-----|---------|-------|
| `dsn` | none (required) | go-sql-driver MySQL DSN including the database name (e.g. `user:pass@tcp(host:3306)/requestlog`). The plugin forces `parseTime=true` and `loc=UTC` automatically. |
| `retention_days` | `7` | `0` = never prune; upper bound `36500`. |

The plugin connects via GORM (`gorm.io/driver/mysql`) to `dsn` and runs `AutoMigrate` on its
own `request_logs` table at startup (`datetime(3)` timestamps, `mediumtext` bodies, sized
`varchar` index columns within the InnoDB 3072-byte limit), never touching business tables.
Use an `utf8mb4` **separate database** (e.g. `requestlog`) in production; it does not touch
`sql/init.sql`. Pool size is capped at 20 max open / 5 max idle connections, and writes are
idempotent by `id`.

1. Create the database once manually: `CREATE DATABASE requestlog DEFAULT CHARACTER SET utf8mb4;`.
2. Set `-request-log=mysql` (or `AIGATE_REQUEST_LOG=mysql`) and
   `-request-log-config='{"dsn":"aigate:password@tcp(127.0.0.1:3306)/requestlog?charset=utf8mb4","retention_days":7}'`
   (or `AIGATE_REQUEST_LOG_CONFIG`, or the YAML `integrations.request-log.config` nested section).

Live MySQL integration tests are enabled by setting `AIGATE_TEST_REQUESTLOG_MYSQL_DSN` to a
dedicated test database DSN (e.g. `rltest:pass@tcp(127.0.0.1:3306)/requestlog_test`); they
drop and recreate `request_logs` there.
## Schema ownership

Each implementation **owns its own schema**: sqlite, postgres and mysql run `AutoMigrate` on their own
`request_logs` table (in their own file or target `dsn` database); es creates its own index and mappings; cls probes
and creates the log topic's index. The core
`sql/init.sql` is **unchanged**, no `autoMigrateModels` entry is added, and **no MySQL
migration / incremental script is needed**. Existing MySQL deployments carry no new
table; enabling the plugin with `sqlite` writes to a local file, with `postgres` / `mysql` writes to the target `dsn` database, and with `es` writes to
the configured cluster. The backends must still return the same fields, filters and
pagination so the admin UI and API contract stay identical.

## Internal model-call rows

Besides the seven data-plane inference ingresses, an enabled request log also records one
row per internal direct model call, so auto-routing judges and guardrail evaluators can be
inspected in `/ui/request-logs`:

| Synthetic path | Source |
|----------------|--------|
| `/internal/routing/decision` | Auto-routing `decision` strategy calling the decision model (`decision_model_id`) |
| `/internal/routing/llm` | Auto-routing `llm` strategy calling the judge model (`llm_model_id`) |
| `/internal/guardrail/decision` | Each `decision_model` guardrail model call (one row per chunk) |
| `/internal/guardrail/llm` | `llm_judge` guardrail (and `llm_enrichment` template generation) chat call |

Internal rows are produced only when the call context derives from a captured inference
ingress: the middleware injects a recorder into the request ctx and the internal call
writes through it. Admin previews, the guardrail `/test` panel, template instantiation and
background Responses jobs are outside a captured request context and produce no internal row.

Rows share the outer row's field semantics: `method` is always `POST`; `path` is one of the
synthetic paths above; `model` is the selected internal upstream model name and
`provider_model_id` its upstream row; `api_key_hash` is inherited from the outer request (so
the rows match the same key filter); `status_code` is the upstream status, with `502`
recorded when no upstream response arrived (transport error/timeout); `response_body` is the
raw upstream response (both 200 and non-200). For `llm` internal calls `request_body` is the
internally built request body (use `model` for the model name); for `decision` calls it is
the request encoded for the upstream protocol. Bodies use the outer request's PII masking
and truncation limits; `request_headers` / `response_headers` are `{}`, `stream` is always
`false` and `ttft_ms` is 0.

Each row gets its own 32-hex `id` and never reuses the outer `X-AIGate-Request-Id`. Routing
internal calls (`decision` / `llm`) write that row ID into their usage row's `request_id`, so
the request-log list/detail enriches tokens and cost exactly; usage still records
`count_toward_quota = 0`. Guardrail internal calls currently write no usage row. The `path`
filter accepts any of the synthetic paths above.

## Caveats and known differences

- **`q` matching differs, not just scoring.** sqlite, postgres and mysql use a literal `LIKE` substring
  match; es uses a tokenized `multi_match` (split by the analyser). The same `q` can
  therefore match different rows in different backends — a matching-semantics difference,
  beyond the lack of consistent scoring noted above.
- **Captured ingress set.** Only POST requests to these seven paths are captured:
  `/v1/chat/completions`, `/v1/messages`, `/v1/responses`, `/v1/decisions` (alias
  `/decisions`), `/v1/systemone` (alias `/systemone`). All other paths — including
  `/v1/embeddings`, `/v1/images/generations`, `/v1/rerank` and `/mcp*` — pass through
  uncaptured. When enabled, the internal model-call rows listed above are also written
  (synthetic paths, not HTTP ingresses).
- **MCP paths are not covered.** `shouldCapture` matches the seven fixed inference POST
  paths exactly; `/mcp`, `/mcp/{name}` and `/mcp/sse` are not among them. MCP requests
  generate the same-format 32-hex `X-AIGate-Request-Id`, but their audit rows land in
  `mcp_tool_calls.request_id` (metadata only, no bodies) and retention is controlled by
  `-mcp-call-retention-days`, independent of this plugin's `retention_days`; see
  [mcp.md](mcp.md).
- **Bodies over the request-body limit lose best-effort metadata.** `model` and `stream`
  are parsed only from the captured request-body prefix (capped by
  `-max-request-body-mb`). A request body over that limit is rejected by the data plane
  with 413, and its incomplete prefix usually fails to parse, so both fields are left
  empty in the log.
- **Mixed `x-api-key` and `Authorization: Bearer`.** When a client sends both, the log
  records `sha256(x-api-key)` (x-api-key takes priority), but `/v1/chat/completions`
  authenticates the Bearer key. Filtering by that Bearer key's `api_key_id` may therefore
  not find the row; use the `api_key_hash` of the actually-used x-api-key instead.
- **Unknown config keys are rejected.** `sqlite`, `postgres`, `mysql`, `es` and `cls` use
  `DisallowUnknownFields`: a misspelled key such as `retention_day` is a startup error,
  not a silent fallback to the 7-day default.
- **`es` is tested against a mock; smoke-test your real cluster.** The `es` implementation
  is exercised in tests only against an in-process mock Elasticsearch. Before production
  use, run a smoke test (create index, `_bulk`, `_search`, `_delete_by_query`) against
  your real ES 8.x/9.x cluster and its actual mappings/credentials.
- **`created_at` precision and ordering.** `es` maps `created_at` as `date_nanos` and
  writes it in RFC3339Nano (nanosecond precision); sqlite keeps full Go `time.Time`
  precision; postgres stores `timestamptz` and mysql `datetime(3)` (both in UTC); `cls` writes Unix milliseconds. sqlite, postgres, mysql and es sort `created_at DESC, id
  DESC`, so `id` breaks ties for stable paging; `cls` requests `Sort=desc` on the log
  timestamp and has no secondary `id` order.
- **`cls` has no `retention_days`.** Retention is owned by the CLS topic lifecycle
  configuration; the gateway never prunes.
- **`cls` requires a time range.** `Search` / `Get` default to the last 7 days; `Get` has
  no time parameter, so it **cannot find a single row older than 7 days**.
- **`cls` writes are not immediately searchable** (seconds of delay).
- **`cls` `q` semantics differ**: it uses CQL search semantics, matching neither sqlite's
  `LIKE` nor es's `multi_match`.
- **`cls` `Search` issues two calls** per request (results + `count(*)`); when the count
  fails, `total` degrades to 0.
- **`cls` is tested against a mock; smoke-test your real cluster.** The `cls` tests run
  only against an in-process mock CLS cloud API. Before production, smoke-test against a
  real CLS topic and its actual index/credentials (create index, `UploadLog`, `SearchLog`,
  count).
- **`cls` needs `ModifyIndex` permission**, because it creates the index at startup.
