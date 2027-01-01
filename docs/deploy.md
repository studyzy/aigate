# Deployment

[English](deploy.md) | [简体中文](deploy.zh-CN.md)

This document covers how to run Tencent Cloud AIGate, the full configuration
reference, secret encryption, the Docker image, the upstream SSRF policy, and
day-to-day operations. For a project overview see the [README](../README.md).

The gateway is a single binary with an embedded `/ui/` console. It needs a database
(SQLite for local use; MySQL, PostgreSQL, Kingbase or openGauss for production) and
network access to the upstream model endpoints it forwards to (and, if webhooks are
configured, to the receivers it delivers to).

## Local: SQLite

SQLite is intended for local development and evaluation. It is single-writer
and cannot be deployed as multiple replicas.

```bash
make run
```

`make run` builds `bin/aigate` and starts it in development mode (`-dev`) with a
SQLite file:

```bash
bin/aigate -db-type sqlite -db-dsn aigate.db -init-admin-token dev-admin-token -dev
```

`-dev` is for local evaluation only: it relaxes exactly two defaults — a missing
master key is allowed (plaintext storage plus a startup warning) and
`-allow-private-upstreams` defaults to `true`. `dev-admin-token` is the local
development token passed by `make run`, not a production default; omit
`-init-admin-token` to have the gateway generate and print an admin token once.

On SQLite the gateway creates its tables automatically at startup, so there is
no schema step. `make build` produces the binary on its own, and `make test`
runs the unit tests. Run `bin/aigate -version` to print the version, commit, build
time and Go version, without touching the database.

## Production: MySQL

MySQL is the default production database; for the PostgreSQL protocol family
(PostgreSQL, KingbaseES, openGauss) see the next section. Schema management is
explicit: the gateway does **not** auto-migrate MySQL, so import `sql/init.sql` first.

```bash
# 1) Create the database.
mysql -h 127.0.0.1 -P 3306 -u root \
  -e "CREATE DATABASE aigate DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;"

# 2) Import the schema.
mysql -h 127.0.0.1 -P 3306 -u root aigate < sql/init.sql
```

`sql/init.sql` creates every table (60 tables: `users`, `user_sessions`, `oidc_login_states`, `ai_model`,
`api_keys`, `llm_usage_logs`, `quota_buckets`, `quota_reservations`,
`quota_reservation_items`, `usage_outbox`, `daily_usage_summaries`,
`daily_usage_models`, `daily_usage_keys`, `daily_usage_users`, `daily_usage_groups`,
`daily_usage_agents`, `daily_usage_errors`, `user_groups`, `user_group_admins`,
`user_project_admins`, `settings`, `credentials`, `webhooks`, `webhook_deliveries`,
`response_states`, `ai_model_prices`, `ai_model_price_rates`,
`ai_model_price_corrections`, `billing_calendar`, `currency_rates`, `ai_model_targets`,
`api_key_service_models`, `api_key_model_rate_limits`, `mcp_servers`,
`api_key_mcp_servers`, `mcp_tool_calls`, `agents`, `api_key_agents`, `agent_calls`, `memory_bindings`,
`guardrails`, `guardrail_bindings`, `guardrail_runs`, `agent_context_policies`,
`admin_audit_logs`, `quota_soft_alerts`, `quota_requests`, `notifications`,
`agent_ua_samples`, `agent_profiles`, `sessions`, `turns`, `finops_alert_overrides`, `finops_alert_states`, `assistant_config`,
`assistant_sessions`, `assistant_runs`, `assistant_session_events`, `assistant_run_events`,
`assistant_approvals`) and seeds the
singleton `settings` row used for global defaults.
`ai_model` holds both kinds of model row, distinguished by `model_type` (`up`
for upstream deployments, `down` for public downstream names); the protocol
column is `protocol_type` (a JSON string array on `up` rows, empty on `down`
rows). `ai_model_targets` holds the
routing edges (`router_id` = `down` row, `upstream_id` = `up` or `down` row) and
`api_key_service_models` key visibility (column `model_id`);
`api_key_model_rate_limits` holds the
per-key, per-downstream-model rate limits; `ai_model_price_rates` holds extension
rate rows and `ai_model_price_corrections` the price-correction audit. The three
`mcp_*` tables are the MCP gateway's server registry, per-key grants and tool-call
audit (see [docs/mcp.md](mcp.md)); the three Agent gateway tables (`agents`,
`api_key_agents`, `agent_calls`) are its registry, per-key grants and call audit; the
three `guardrail*` tables are the guardrail
engine's configuration, bindings and run audit (see [docs/guardrail.zh-CN.md](guardrail.zh-CN.md)).
`quota_buckets`, `quota_reservations`, `quota_reservation_items` and `usage_outbox`
are the durable quota reservation ledger and the usage projection outbox (see "Durable usage
accounting and quota reservation"); `llm_usage_logs.usage_id` is the accounting idempotency
key. `quota_requests` / `quota_soft_alerts` back quota-increase requests and soft-alert dedup,
`notifications` backs notifications/SMTP, `agent_ua_samples` observed User-Agent samples,
`user_sessions` WebUI login sessions, `user_project_admins` project admin RBAC, and
`finops_alert_overrides` / `finops_alert_states` FinOps alert overrides and dedup state;
`memory_bindings` maps API keys to Agent Memory identities (see "MemoryCore integration").

Then start the gateway against the DSN. The DSN follows the
`go-sql-driver/mysql` format and must keep `parseTime=True`:

```bash
bin/aigate \
  -db-type mysql \
  -db-dsn 'user:password@tcp(127.0.0.1:3306)/aigate?charset=utf8mb4&parseTime=True&loc=Local' \
  -timezone Asia/Shanghai \
  -init-admin-token '<bootstrap-admin-token>' \
  -master-key '<64-hex-or-base64-key>'
```

The DSN is `user:password@tcp(host:port)/database?params`. Keep `parseTime=True`
so timestamp columns scan correctly, and set `charset=utf8mb4`.

Schema changes must be kept in sync between the GORM models and `sql/init.sql`
(the single source of truth for a fresh install): edit `sql/init.sql` directly.
**0.3.0 does not support in-place upgrades from 0.2.x**: back up any existing MySQL
instance (0.2.x or older), re-initialize it from the new `sql/init.sql`, and recreate the
application data (models, routing, keys, prices, etc.); the old schema cannot derive the
merged `ai_model` tables, soft-delete columns, rate-limit tables or nano pricing columns
in place. SQLite dev databases are rebuilt by AutoMigrate on startup (delete the old
file). 0.3.0 is fresh-install only from 0.2.x: the incremental scripts shipped before
0.3.0 (including `sql/20261216-rate-limit.sql`, which applies to pre-0.3.0 instances
only) must not be run against a 0.3.0 schema. The upgrade-only scripts for instances
whose schema predates these columns are documented in `CHANGELOG.md` (0.3.0 → Database
migration); fresh installs from the updated `sql/init.sql` already include all columns
and tables.
Incremental scripts for the 0.4.0 changes are documented in `CHANGELOG.md` (0.4.0 → Breaking and
0.4.0 → Database migration): for example `sql/20261226-quota-accounting.sql` adds
`llm_usage_logs.usage_id` and the four quota/outbox tables, and `sql/20261227-finops.sql` adds
the FinOps settings columns and tables, and `sql/20261228-memory-bindings.sql` creates the
`memory_bindings` table. Fresh installs from `sql/init.sql` already include them and must not
run those scripts; `sql/20261228-mcp-openapi.sql` adds the
`mcp_servers.spec_path` / `base_url` / `source` columns; `sql/20261229-usage-sessions.sql` adds the
`llm_usage_logs.session_key` / `session_id` columns and the `idx_llm_usage_logs_session_key` index
used by the usage sessions feature; `sql/20261230-agent-workdir.sql` adds the `llm_usage_logs.work_dir`
column, the `settings.agent_workdir_rules` column and the `session_workdirs` table (see "Agent workdir
schema upgrade (MySQL only)"); `sql/20261230-session-identify.sql` adds the
`settings.session_identify_rules` column, creates the `sessions` table, migrates the old `session_workdirs`
rows and historical `llm_usage_logs` sessions into `sessions`, and drops the old table (see "Session
identification schema upgrade (MySQL only)"); `sql/20261230-turns.sql` creates the `turns` table
(`CREATE TABLE IF NOT EXISTS`, safe to re-run, no ordering dependency with the other `20261230` scripts,
may be applied at any time before the upgrade; the table is write-only and historical rows are not
backfilled; SQLite creates it through AutoMigrate); `sql/20261230-custom-api-passthrough.sql` adds the
`ai_model_prices` custom-pricing columns (`pricing_mode`, `unit_price_nanos`, `usage_field`,
`usage_aggregate`) and `llm_usage_logs.usage_quantity` (no `AFTER` clause on the high-traffic table), is
upgrade-only and non-idempotent, and has no ordering dependency with the other `20261230` scripts;
`sql/20261230-agent-proxy.sql` adds the `settings.proxy_hosts`, `proxy_ca_cert` and `proxy_ca_key`
columns (its `ALTER TABLE ... ADD COLUMN` statements are non-idempotent; fresh installs from
`sql/init.sql` already include them and must not run it; see "Agent HTTPS forward proxy").
`sql/20261231-audio-endpoints.sql` adds the five audio base-price columns to `ai_model_prices`
(`base_input_character_nanos`, `base_input_audio_nanos`, `base_output_audio_nanos`,
`base_input_second_nanos`, `base_output_second_nanos`) and the four audio metering columns to
`llm_usage_logs` (`input_characters`, `prompt_audio_tokens`, `completion_audio_tokens`,
`input_audio_seconds`; no `AFTER` clause on the high-traffic table). Its `ALTER TABLE ... ADD COLUMN`
statements are non-idempotent; fresh installs from `sql/init.sql` already include them and must not run
it (SQLite uses AutoMigrate).
`sql/20261231-quota-sum-indexes.sql` adds four covering composite indexes on `llm_usage_logs` for quota
window token sums (`idx_llm_usage_quota_api_key` / `_user` / `_group` / `_provider_model` on
`(<scope_id>, count_toward_quota, created_at, total_tokens)`; no `AFTER` clause, existing single-column
indexes kept). Its `ALTER TABLE ... ADD KEY` statements are non-idempotent; fresh installs from
`sql/init.sql` already include them and must not run it (SQLite uses AutoMigrate).

## Production: Kingbase / openGauss

KingbaseES (`-db-type kingbase`) and openGauss (`-db-type opengauss`) belong to the
PostgreSQL protocol family and share one GORM dialect path through the pure-Go
`gorm.io/driver/postgres` (pgx) driver. `-db-type postgres` selects official PostgreSQL
on the same path (verified with PostgreSQL 16 in the e2e/CI matrix) for CI and
direct PostgreSQL connections.

Schema management is explicit: the gateway does **not** auto-migrate KingbaseES,
openGauss or PostgreSQL, so import `sql/init-postgres.sql` first. It is the single
source of truth for a fresh install on the PostgreSQL protocol family: it creates all
60 tables with idempotent `CREATE TABLE IF NOT EXISTS` statements and seeds the
singleton `settings` row. Do not run `sql/init.sql` (MySQL DDL) against these
databases.

```bash
# KingbaseES (PostgreSQL compatibility mode)
ksql -h 127.0.0.1 -p 54321 -U system -d test -c "CREATE DATABASE aigate;"
ksql -h 127.0.0.1 -p 54321 -U system -d aigate -f sql/init-postgres.sql

# openGauss (A compatibility mode)
gsql -h 127.0.0.1 -p 5432 -U gaussdb -d postgres -c "CREATE DATABASE aigate;"
gsql -h 127.0.0.1 -p 5432 -U gaussdb -d aigate -f sql/init-postgres.sql
```

Then start the gateway with a PostgreSQL DSN (`postgres://user:password@host:port/database?sslmode=disable`,
or the key-value form `host=... port=... user=... password=... dbname=... sslmode=disable`):

```bash
bin/aigate \
  -db-type kingbase \
  -db-dsn 'postgres://user:password@127.0.0.1:54321/aigate?sslmode=disable' \
  -timezone Asia/Shanghai \
  -init-admin-token '<bootstrap-admin-token>' \
  -master-key '<64-hex-or-base64-key>'

bin/aigate \
  -db-type opengauss \
  -db-dsn 'postgres://user:password@127.0.0.1:5432/aigate?sslmode=disable' \
  -timezone Asia/Shanghai \
  -init-admin-token '<bootstrap-admin-token>' \
  -master-key '<64-hex-or-base64-key>'
```

**Support baseline.** KingbaseES runs in PostgreSQL compatibility mode and openGauss in
A compatibility mode, each on its mainstream stable releases; the versions actually
accepted are recorded in "Real-instance acceptance" below. The CI e2e matrix uses
official PostgreSQL 16 as the fallback for this dialect path, which is not acceptance
of the domestic databases on real instances. Real-instance acceptance commands:

```bash
AIGATE_E2E_DB_TYPE=kingbase AIGATE_E2E_DSN='postgres://...' bash test/e2e/run.sh
AIGATE_E2E_DB_TYPE=opengauss AIGATE_E2E_DSN='postgres://...' bash test/e2e/run.sh
```

**Known differences.**

- **Case sensitivity.** KingbaseES and openGauss use their own default case-sensitive
  collation, unlike MySQL's `utf8mb4_unicode_ci` case-insensitive semantics (this matches
  the SQLite development database). As a result `Foo@example.com` and `foo@example.com`
  can coexist as two users, and duplicate-name checks differ from MySQL; matching
  MySQL's case-insensitive semantics is out of scope for this round.
- **UPSERT.** openGauss does not support PostgreSQL's `ON CONFLICT`; the gateway rewrites
  GORM UPSERT clauses to the `ON DUPLICATE KEY UPDATE` form openGauss accepts
  (KingbaseES uses the standard PostgreSQL path).
- **Soft-delete uniqueness.** Generated columns (`users.active_username_key`,
  `ai_model.active_name_key`) with unique constraints are defined in
  `sql/init-postgres.sql`, as on MySQL.

### Real-instance acceptance

KingbaseES and openGauss must each pass the full e2e suite on a real instance
(`AIGATE_E2E_DB_TYPE=kingbase|opengauss AIGATE_E2E_DSN='postgres://...' bash test/e2e/run.sh`),
and the version, compatibility mode, date and result must be recorded in the table below.
Until the result is filled in, these two `-db-type` values are **not** an accepted
production target and must not be presented as accepted support; the CI PostgreSQL 16
run only covers the PostgreSQL dialect path.

| Database | Version | Compatibility mode | Date | Result |
|----------|---------|--------------------|------|--------|
| KingbaseES | — | PostgreSQL compatibility mode | — | Pending real-instance acceptance |
| openGauss | — | A compatibility mode | — | Pending real-instance acceptance |

## Configuration reference

Every option is available as a command-line flag, an `AIGATE_*` environment
variable and a YAML key. Precedence is: **flag > environment variable > YAML file > built-in default**
(see "YAML configuration file" below). Configuration is validated at startup; an invalid value (unknown `db-type`,
bad `timezone`, `usage-buffer < 1`, `webhook-buffer < 1`, a retention-days value
outside `0`..`36500` (`webhook-delivery-retention-days`, `response-retention-days`,
`mcp-call-retention-days`, `agent-call-retention-days`,
`guardrail-run-retention-days` or `notification-retention-days`),
`max-request-body-mb` outside `1`..`1024`, `upstream-max-idle-conns-per-host` outside `1`..`1024`, a non-positive
`response-background-timeout`, a `quota-exceeded-status` other than 429 or 403, a
non-boolean `quota-fail-open`, an invalid `redis-url`, empty `addr`/`db-dsn`, a proxy
CA load/decrypt failure while `proxy-addr` is set, an invalid `debug-addr` (non-loopback, hostname, wildcard or malformed port), an empty `request-log`/`callback`
name or an invalid config object for either or
for `-alert-config`, an unsupported `-memory` mode or an invalid memory config
object, a malformed master key, a missing master key when `-dev` is not
set, a `-previous-master-key` without `-master-key`, `-migrate-encrypt` without a
master key, a `crypto-provider` other than `international`/`gm`, an invalid
`log-level`/`log-format`, an out-of-range
`log-max-size-mb`/`log-max-backups`/`log-max-age-days`, negative `log-slow-sql-threshold-ms`, a blank or non-regular
`log-file`, `log-console=false` without `log-file`, a failure to open `log-file`, a YAML unknown
key (including an unknown key whose value is `null`), a known key with a `null`
value or a mismatched YAML type, or a missing/invalid YAML file)
makes the process exit rather than fall back silently. An invalid environment
variable overridden by an explicit command-line flag is no longer validated (for
example `AIGATE_RESPONSE_BACKGROUND_TIMEOUT=bad` with `-response-background-timeout 90s`
starts normally); an invalid environment variable or YAML value that is not
overridden still refuses to start.

| Flag | Environment variable | Default | Validation / notes |
|------|----------------------|---------|--------------------|
| `-config` | `AIGATE_CONFIG` | (empty) | Path to the YAML configuration file; empty means no file is read (no implicit discovery of `aigate.yaml` etc.). A missing/unreadable file, YAML syntax error, unknown key (including an unknown key with value `null`), known key with a `null` value, or type mismatch refuses to start; `config` cannot be written in YAML. See "YAML configuration file". |
| `-addr` | `AIGATE_ADDR` | `:8080` | Listen address. Must not be empty. |
| `-proxy-addr` | `AIGATE_PROXY_ADDR` | (empty) | Agent HTTPS forward-proxy listen address. Empty (the default) disables the proxy: no listener, no CA generation, no extra startup dependency. Non-empty starts an independent proxy listener that serves only proxy semantics (`CONNECT host:443`) and exposes no `/admin/*`, `/v1/*` or WebUI routes; startup logs `agent proxy listening` with `addr`. **Bind it to a trusted internal address only; never expose it publicly.** The proxy URL is plain `http://` (the Basic credential crosses the internal hop in plaintext); issue dedicated revocable keys for the proxy. CA generation and startup refusal are described under "Agent HTTPS forward proxy" and in [docs/agent-proxy.zh-CN.md](agent-proxy.zh-CN.md). |
| `-debug-addr` | `AIGATE_DEBUG_ADDR` | (empty) | Loopback-only pprof debug HTTP server listen address. Empty (the default) disables it. Non-empty must be a loopback IP literal (`127.0.0.0/8` or `::1`) with port `0`..`65535` (port `0` picks a free port), e.g. `127.0.0.1:6060`; `:6060`, `0.0.0.0`, `[::]`, `localhost` and DNS names are rejected. Uses a dedicated `http.ServeMux` exposing only `/debug/pprof/*` (never `/healthz` or business routes) and shuts down gracefully with the gateway. |
| `-db-type` | `AIGATE_DB_TYPE` | `sqlite` | `sqlite`, `mysql`, `postgres`, `kingbase` or `opengauss`. |
| `-db-dsn` | `AIGATE_DB_DSN` | `aigate.db` | SQLite file path, MySQL DSN, or PostgreSQL DSN (`postgres`, `kingbase`, `opengauss`). Must not be empty. |
| `-dev` | `AIGATE_DEV` | `false` | Development mode. Relaxes exactly two defaults: a missing master key is allowed (plaintext storage plus a startup warning), and `-allow-private-upstreams` defaults to `true`. Everything else stays strict, and an explicit flag or env value still overrides. Do not use in production. |
| `-timezone` | `AIGATE_TIMEZONE` | `Asia/Shanghai` | IANA name; used for quota windows and daily aggregation labels. Must load. |
| `-usage-buffer` | `AIGATE_USAGE_BUFFER` | `256` | Deprecated no-op, retained for backward compatibility. The value is still parsed and must be >= 1; usage accounting is synchronous and no longer uses this queue. |
| `-webhook-buffer` | `AIGATE_WEBHOOK_BUFFER` | `256` | Capacity of the webhook event queue. Must be >= 1; an invalid value is rejected at startup rather than silently clamped. |
| `-webhook-delivery-retention-days` | `AIGATE_WEBHOOK_DELIVERY_RETENTION_DAYS` | `7` | Days to retain `webhook_deliveries` rows before they are pruned (`0` = keep forever). The dispatcher prunes at startup and then hourly; must be >= 0 and <= 36500. |
| `-allow-response-storage` | `AIGATE_ALLOW_RESPONSE_STORAGE` | `true` | Site-level Responses storage switch. When `false` every request is treated as `store:false`, and `store` / `previous_response_id` / `conversation` / `background` all return `400` (an explicit `store:true` is rejected rather than silently rewritten). |
| `-response-retention-days` | `AIGATE_RESPONSE_RETENTION_DAYS` | `7` | Days to retain `response_states` rows (`0` = keep forever). The gateway prunes at startup and then hourly; must be >= 0 and <= 36500. |
| `-response-background-timeout` | `AIGATE_RESPONSE_BACKGROUND_TIMEOUT` | `30m` | Maximum run time of a `background:true` Responses job; rows that time out or are left behind by a restart are marked `failed`. Must be positive. |
| `-max-request-body-mb` | `AIGATE_MAX_REQUEST_BODY_MB` | `200` | Data-plane (`/v1/*`) request body limit in MiB (1–1024). The 200 MiB default covers agent clients such as Codex, which resend the full history plus screenshots on every turn. Admin and user planes stay at 1 MiB. |
| `-upstream-max-idle-conns-per-host` | `AIGATE_UPSTREAM_MAX_IDLE_CONNS_PER_HOST` | `32` | Maximum idle upstream connections kept per host in the shared HTTP transport pool (1–1024). Applies to the shared SSRF-safe transport before first use. |
| `-upstream-http2` | `AIGATE_UPSTREAM_HTTP2` | `false` | Enable HTTP/2 for upstream HTTPS connections on the shared SSRF-safe transport. Must be a boolean; default `false` keeps HTTP/1.1. |
| `-quota-exceeded-status` | `AIGATE_QUOTA_EXCEEDED_STATUS` | `429` | `429` or `403` only. Status code used when a quota check rejects a request. |
| `-quota-fail-open` | `AIGATE_QUOTA_FAIL_OPEN` | `false` | When quota reservation infrastructure fails (e.g. a database error), fail closed with `503` by default; set `true` to warn and admit the request without a reservation. Quota-limit rejections stay enforced either way. Must be a boolean. |
| `-redis-url` | `AIGATE_REDIS_URL` | (empty) | Redis URL shared by rate limiting **and** routing runtime state (inflight, latency, health cooldown): `redis://` or `rediss://` (e.g. `redis://user:pass@host:6379/0`). Empty = in-process limiter and per-instance routing metrics, **per instance only** (correct for a single replica); a production multi-replica deployment **must** set Redis or each replica counts and routes on its own state. An invalid URL rejects startup (`invalid redis-url: ...`); a failed startup Ping only warns. See "Rate limiting" and "Routing runtime metrics". |
| `-init-admin-token` | `AIGATE_INIT_ADMIN_TOKEN` | (empty) | Bootstrap admin token. Empty means "generate and print once". |
| `-allow-private-upstreams` | `AIGATE_ALLOW_PRIVATE_UPSTREAMS` | `false` (`true` with `-dev`) | Allow private/loopback upstreams. Without `-dev` the default `false` denies them; opt in explicitly with `true` (or run with `-dev`). An explicit flag, env value or YAML key always wins over the mode default. See "Upstream SSRF policy". |
| `-crypto-provider` | `AIGATE_CRYPTO_PROVIDER` | `international` | Crypto algorithm provider: `international` (AES-256-GCM / SHA-256 / HMAC-SHA256) or `gm` (SM4-GCM / SM3 / HMAC-SM3); applies to both encryption at rest and webhook signatures. Any other value refuses to start. See "Secret encryption". |
| `-master-key` | `AIGATE_MASTER_KEY` | (empty) | Encryption master key (algorithm selected by `-crypto-provider`: AES-256-GCM for `international`, SM4-GCM for `gm`): 64 hex characters or base64 decoding to 32 bytes; under `gm` the 16-byte SM4 key is derived from the same master key via HKDF-SM3. **Required unless `-dev` is set**: without either the process refuses to start. With `-dev`, empty disables encryption (plaintext storage plus a startup warning). Prefer passing sensitive values via the environment or `-master-key`. See "Secret encryption". |
| `-previous-master-key` | `AIGATE_PREVIOUS_MASTER_KEY` | (empty) | Old master key for an online rotation window. Requires `-master-key` and must differ from it. When set, startup launches background rotation of all six encrypted columns to the current master key and current algorithm. Remove it only after clearing old tokenvault entries. Switching only `crypto-provider` without changing the master key does not start rotation; run `-migrate-encrypt` instead. See "Secret encryption". |
| `-migrate-encrypt` | `AIGATE_MIGRATE_ENCRYPT` | `false` | One-off start-up switch: migrate existing plaintext and legacy ciphertext rows (`enc:v1:`, old-key `enc:v2:`, and ciphertexts of another algorithm) to the current master key and current algorithm target across all six columns, then exit without serving; exits non-zero when `failed > 0`. Requires `-master-key`. See "Secret encryption". |
| `-request-log` | `AIGATE_REQUEST_LOG` | `none` | Request-log implementation: `none` (default, off), `sqlite`, `postgres`, `mysql`, `es` or `cls`. An unknown name is rejected at startup. Enabling it registers `GET /admin/request-logs` and `GET /admin/request-logs/{id}`. |
| `-request-log-config` | `AIGATE_REQUEST_LOG_CONFIG` | (empty) | Flag/env JSON object string overriding the YAML `integrations.request-log.config` nested config; a non-empty value must be a valid JSON object. |
| `-callback` | `AIGATE_CALLBACK` | `none` | Log callback implementation: `none` (default, off), `langfuse` or `langfuse_otel`. An unknown name is rejected at startup. |
| `-callback-config` | `AIGATE_CALLBACK_CONFIG` | (empty) | Flag/env JSON object string overriding the YAML `integrations.callback.config` nested config; a non-empty value must be a valid JSON object. |
| `-memory` | `AIGATE_MEMORY` | `none` | Agent Memory (MemoryCore) integration mode: `none` (default, off) or `core`. Any other value is rejected at startup. See "MemoryCore integration". |
| `-memory-config` | `AIGATE_MEMORY_CONFIG` | (empty) | Flag/env JSON object string overriding the YAML `integrations.memory.config` nested config; a non-empty value must be a valid JSON object. **Never put the Core token here** — reference a credential with `credential_id`. |
| `-mcp-call-retention-days` | `AIGATE_MCP_CALL_RETENTION_DAYS` | `30` | Days to retain `mcp_tool_calls` audit rows (`0` = keep forever). Pruned at startup and then hourly; must be >= 0 and <= 36500. |
| `-mcp-openapi-manifest` | `AIGATE_MCP_OPENAPI_MANIFEST` | (empty) | Local manifest file read once at startup to sync `transport=openapi` MCP servers (`actor=system/startup`); empty = no startup sync. The manifest is trusted configuration: whoever can write it decides outbound targets and credential bindings; startup requires an absolute path (`config.validate()` rejects a relative manifest path) and an `Lstat` regular file that is not a symlink or world-writable and whose owner matches the process euid (non-root), read under a 1 MiB bound (overage is rejected, never silently truncated). `enabled` defaults to `false` (fail-closed), so entries need an explicit `enabled: true`. |
| `-mcp-openapi-spec-root` | `AIGATE_MCP_OPENAPI_SPEC_ROOT` | (empty) | Trusted absolute root for local `spec_path` values (must exist, must not be a symlink or `/`, must not be world-writable). Empty = only `http(s)://` spec locations are accepted; local paths are rejected. |
| `-agent-call-retention-days` | `AIGATE_AGENT_CALL_RETENTION_DAYS` | `30` | Days to retain `agent_calls` audit rows (`0` = keep forever). Pruned at startup and then hourly; must be >= 0 and <= 36500. |
| `-guardrail-run-retention-days` | `AIGATE_GUARDRAIL_RUN_RETENTION_DAYS` | `0` | Days to retain `guardrail_runs` rows (`0` = keep forever). Pruned at startup and then hourly; must be >= 0 and <= 36500. |
| `-notification-retention-days` | `AIGATE_NOTIFICATION_RETENTION_DAYS` | `90` | Days to retain `notifications` rows (`0` = keep forever). The notification service prunes at startup and then hourly; must be >= 0 and <= 36500. |
| `-metrics-public` | `AIGATE_METRICS_PUBLIC` | `false` | Allow unauthenticated access to `GET /metrics`. By default the endpoint requires an admin access token; enabling this must be paired with a private listener or ingress source restriction. See "Metrics and alerting". |
| `-alert-config` | `AIGATE_ALERT_CONFIG` | (empty) | Flag/env JSON object string overriding the YAML `cluster.alerts.config` nested config; a non-empty value must be a valid JSON object; rule fields out of range reject startup. |
| `-log-level` | `AIGATE_LOG_LEVEL` | `info` | Process log level: `debug`, `info`, `warn` or `error` (case-sensitive); an empty or other value refuses to start. `info` and above never emit Debug; `debug` enables the 31 `Debug` call sites in production code and can noticeably increase log volume — use it briefly for troubleshooting only. See "Log output and deployment shapes". |
| `-log-format` | `AIGATE_LOG_FORMAT` | `text` | Process log format: `text` or `json`; any other value (including empty) refuses to start. `json` (one parseable line per record) is recommended for Kubernetes log collectors and `kubectl logs`. |
| `-log-file` | `AIGATE_LOG_FILE` | (empty) | Process log file path; empty = no file (stderr only). A non-empty value must be a regular-file path: a blank path, symlink, directory, device file or any other non-regular file, and a failure to open it, all refuse to start; a missing parent directory is created (0755) and the file is opened in append mode (0640); relative paths resolve against the process working directory, so an absolute path is recommended. When non-empty and `log-console` is `true`, logs go to both stderr and the file; set `log-console=false` for file-only output. Only one process may write a given file; built-in rotation and external logrotate are mutually exclusive. See "Log output and deployment shapes". |
| `-log-console` | `AIGATE_LOG_CONSOLE` | `true` | Whether to write stderr; `false` with an empty `log-file` would produce no log output and refuses to start. |
| `-log-add-source` | `AIGATE_LOG_ADD_SOURCE` | `true` | Whether to include the caller `source` field (`source=file:line` in text, `source.function/file/line` in JSON); slightly enlarges each line, set to `false` if not needed. |
| `-log-max-size-mb` | `AIGATE_LOG_MAX_SIZE_MB` | `100` | Built-in rotation size limit per log file in MiB: `0` disables built-in rotation (one file growing without bound, handed to an external logrotate; `log-max-backups` and `log-max-age-days` then have no effect), otherwise `1`..`10240`; negative or out-of-range values refuse to start. When enabled, disk usage is capped at roughly `(log-max-backups + 1) × log-max-size-mb` (about 400 MiB by default); only takes effect when `log-file` is set. |
| `-log-max-backups` | `AIGATE_LOG_MAX_BACKUPS` | `3` | Number of rotated log backups to keep: `0`..`100`, where `0` discards old files on rotation; out-of-range values refuse to start. Only meaningful when `log-file` is non-empty and `log-max-size-mb` > 0 (built-in rotation enabled). |
| `-log-max-age-days` | `AIGATE_LOG_MAX_AGE_DAYS` | `0` | Age threshold for pruning backups: `0` = no time-based pruning, `1`..`3650` = prune backups older than that many days by mtime at startup and after every rotation; out-of-range values refuse to start. Only meaningful when `log-file` is non-empty and `log-max-size-mb` > 0 (built-in rotation enabled). |
| `-log-slow-sql-threshold-ms` | `AIGATE_LOG_SLOW_SQL_THRESHOLD_MS` | `200` | GORM slow SQL log threshold in milliseconds: SQL taking longer than this logs at WARN (parameters not interpolated; SQL errors always log); `0` disables slow SQL logging; negative values refuse to start. |

The request-log plugin is **off by default**; the core storage schema is unchanged, so
enabling it needs **no SQL migration**. Implementation-specific configuration (and ES
credentials) belongs in the `integrations.request-log.config` nested section of a mode-0600
YAML configuration file (or the `AIGATE_REQUEST_LOG_CONFIG` environment variable), which keeps
secrets out of the process command line — see [docs/request-log.md](request-log.md).

With `-request-log=es` (`timeout` default `5s`) or `-request-log=cls` (`timeout` default
`10s`), the backend must be reachable and its index usable or creatable **before the gateway
starts**: `Init` probes/creates the index at startup and a failure makes the gateway refuse
to start. Runtime outages, by contrast, only produce warnings and never block the data
plane.

Log callbacks are also **off by default** (`-callback=none`). With `-callback=langfuse` the
gateway asynchronously delivers a trace/generation to Langfuse per request; for the setup
(credentials file, coverage and limitations) see [docs/log-callback.md](log-callback.md).
For self-hosted Langfuse v4 `events_only` deployments (such as a docker-compose deployment) use
`-callback=langfuse_otel` (OTLP endpoint) instead: the legacy ingestion endpoint accepts only
scores there, returning 207 with a 400 for every event, so all trace/generation events are
rejected. Both implementations share the same config keys, so the same credentials file is
enough.

Agent Memory (MemoryCore) injection is also **off by default** (`-memory=none`), which keeps the
data plane unchanged and starts no Core calls. With `-memory=core` the gateway reads memory before
inference and writes completed turns back asynchronously; setup, Core requirements and verification
are in "MemoryCore integration" below.

`-init-admin-token` is consulted only when no admin exists yet. If an admin is
already present the flag is ignored and a log line records that. The token is
stored as a hash; the plaintext is never persisted.

`-version` (or `--version`) prints the multi-line build info (`Tencent Cloud AIGate
<version>`, `commit`, `dirty`, `build time`, `go version`) and exits before any
configuration or database work; it takes no other flags. The same data is served
at runtime by `GET /version` (see `API.md`), where `started_at` is also included.
The response also carries `features` (for example `features.request_logs`) describing
which optional capabilities are enabled.

How the fields are filled:

- `version` is injected at build time. `make build` uses `git describe --tags
  --always --dirty`, so a local build may read `v0.1.0-59-g6d75021-dirty` rather
  than a bare `v0.1.0`. The Docker image takes `--build-arg VERSION=...` (CI passes
  the tag name). Neither form is strict SemVer — do not parse `version` as one;
  use the separate `dirty` field to detect an uncommitted tree.
- `commit` / `build_time` come from the Go toolchain's VCS stamp unless injected.
- `dirty` is only meaningful for builds made directly from a working tree. Docker
  and CI builds copy a clean tree, so it is always `false` there.

### YAML configuration file

`-config <path>` (or `AIGATE_CONFIG`) selects a YAML configuration file; when unset no
file is read and no `aigate.yaml` is discovered implicitly. YAML keys are grouped under eleven
topic sections — `server`, `database`, `logging`, `limits`, `retention`, `security`,
`integrations`, `cluster`, `mcp`, `oidc` and `email` (at most three levels deep, e.g.
`security.crypto.provider`); keys no longer equal flag names, while command-line flag and
environment variable names are unchanged. Rules:

- **Names**: YAML keys are dotted nested paths, e.g. `database.dsn` ↔ `-db-dsn` ↔
  `AIGATE_DB_DSN`; the environment variable remains `AIGATE_` + upper-case original key (the
  flag name without `-`) with `-` replaced by `_`. The complete mapping for all 60 options is
  in the table below.
- **Precedence**: command-line flag > environment variable > YAML file > built-in
  default, resolved independently per option.
- **Strict validation**: unknown sections and keys (including those whose value is `null`),
  known sections or keys with a `null` value, a section written as a non-mapping (such as a
  string or list), type mismatches (integers must be YAML integers, booleans YAML booleans,
  durations valid Go duration strings such as `30m`, strings YAML strings), missing files and
  YAML syntax errors refuse startup; empty sections (such as `logging: {}`) and empty files
  are valid (equivalent to setting no option). Old flat keys (e.g. `db-dsn`, `log-level`,
  `crypto-provider`) are no longer accepted: startup errors point at the new path (e.g.
  `addr` → `server.addr`, `db-dsn` → `database.dsn`). `request-log-config`, `callback-config`,
  `memory-config` and `alert-config` correspond to `integrations.request-log.config`,
  `integrations.callback.config`, `integrations.memory.config` and `cluster.alerts.config`;
  these four `config` leaves are nested YAML mappings, serialized by the loader into JSON
  object strings for the plugins. The flag/env override entry points (`-*-config` /
  `AIGATE_*_CONFIG`) remain JSON object strings. The top-level `config` (the -config path key)
  is not a YAML key and cannot appear in the file. **Upgrade note**: the four legacy
  external JSON file entry points (the external
  file-path YAML leaf under each `config` leaf, plus its old flag and environment
  variable) are removed and no external JSON file is read; move each JSON config
  file's content into the same YAML as an `integrations.*.config` / `cluster.alerts.config`
  nested mapping. Old startup commands with the removed flags fail with an undefined-flag
  error and old YAML keys fail as unknown keys — never silently ignored.
- **Environment override**: an invalid environment variable overridden by an explicit
  command-line flag is ignored for value selection and validation; an unoverridden
  non-empty invalid environment variable still refuses startup (an empty environment
  variable is treated as unset).
- **Sensitive values**: `security.crypto.master-key`, `security.crypto.previous-master-key`,
  `security.init-admin-token`, `oidc.client-secret` and `email.password` may be written in YAML,
  but prefer environment variables or command-line flags; restrict the file to mode `0600`.

Complete mapping (new YAML path ↔ unchanged flag / environment variable, 60 options):

| YAML path | Flag | Environment variable | Type |
| --- | --- | --- | --- |
| `server.addr` | `-addr` | `AIGATE_ADDR` | string |
| `server.proxy-addr` | `-proxy-addr` | `AIGATE_PROXY_ADDR` | string |
| `server.debug-addr` | `-debug-addr` | `AIGATE_DEBUG_ADDR` | string |
| `server.timezone` | `-timezone` | `AIGATE_TIMEZONE` | string |
| `server.dev` | `-dev` | `AIGATE_DEV` | bool |
| `server.public-base-url` | `-public-base-url` | `AIGATE_PUBLIC_BASE_URL` | string |
| `database.type` | `-db-type` | `AIGATE_DB_TYPE` | string |
| `database.dsn` | `-db-dsn` | `AIGATE_DB_DSN` | string |
| `logging.level` | `-log-level` | `AIGATE_LOG_LEVEL` | string |
| `logging.format` | `-log-format` | `AIGATE_LOG_FORMAT` | string |
| `logging.file` | `-log-file` | `AIGATE_LOG_FILE` | string |
| `logging.console` | `-log-console` | `AIGATE_LOG_CONSOLE` | bool |
| `logging.add-source` | `-log-add-source` | `AIGATE_LOG_ADD_SOURCE` | bool |
| `logging.max-size-mb` | `-log-max-size-mb` | `AIGATE_LOG_MAX_SIZE_MB` | int |
| `logging.max-backups` | `-log-max-backups` | `AIGATE_LOG_MAX_BACKUPS` | int |
| `logging.max-age-days` | `-log-max-age-days` | `AIGATE_LOG_MAX_AGE_DAYS` | int |
| `logging.slow-sql-threshold-ms` | `-log-slow-sql-threshold-ms` | `AIGATE_LOG_SLOW_SQL_THRESHOLD_MS` | int |
| `limits.max-request-body-mb` | `-max-request-body-mb` | `AIGATE_MAX_REQUEST_BODY_MB` | int |
| `limits.usage-buffer` | `-usage-buffer` | `AIGATE_USAGE_BUFFER` | int |
| `limits.webhook-buffer` | `-webhook-buffer` | `AIGATE_WEBHOOK_BUFFER` | int |
| `limits.quota-exceeded-status` | `-quota-exceeded-status` | `AIGATE_QUOTA_EXCEEDED_STATUS` | int |
| `limits.quota-fail-open` | `-quota-fail-open` | `AIGATE_QUOTA_FAIL_OPEN` | bool |
| `limits.allow-response-storage` | `-allow-response-storage` | `AIGATE_ALLOW_RESPONSE_STORAGE` | bool |
| `limits.response-background-timeout` | `-response-background-timeout` | `AIGATE_RESPONSE_BACKGROUND_TIMEOUT` | duration |
| `limits.upstream-max-idle-conns-per-host` | `-upstream-max-idle-conns-per-host` | `AIGATE_UPSTREAM_MAX_IDLE_CONNS_PER_HOST` | int |
| `limits.upstream-http2` | `-upstream-http2` | `AIGATE_UPSTREAM_HTTP2` | bool |
| `retention.webhook-delivery-days` | `-webhook-delivery-retention-days` | `AIGATE_WEBHOOK_DELIVERY_RETENTION_DAYS` | int |
| `retention.response-days` | `-response-retention-days` | `AIGATE_RESPONSE_RETENTION_DAYS` | int |
| `retention.mcp-call-days` | `-mcp-call-retention-days` | `AIGATE_MCP_CALL_RETENTION_DAYS` | int |
| `retention.agent-call-days` | `-agent-call-retention-days` | `AIGATE_AGENT_CALL_RETENTION_DAYS` | int |
| `retention.guardrail-run-days` | `-guardrail-run-retention-days` | `AIGATE_GUARDRAIL_RUN_RETENTION_DAYS` | int |
| `retention.notification-days` | `-notification-retention-days` | `AIGATE_NOTIFICATION_RETENTION_DAYS` | int |
| `security.init-admin-token` | `-init-admin-token` | `AIGATE_INIT_ADMIN_TOKEN` | string |
| `security.allow-private-upstreams` | `-allow-private-upstreams` | `AIGATE_ALLOW_PRIVATE_UPSTREAMS` | bool |
| `security.crypto.provider` | `-crypto-provider` | `AIGATE_CRYPTO_PROVIDER` | string |
| `security.crypto.master-key` | `-master-key` | `AIGATE_MASTER_KEY` | string |
| `security.crypto.previous-master-key` | `-previous-master-key` | `AIGATE_PREVIOUS_MASTER_KEY` | string |
| `security.crypto.migrate` | `-migrate-encrypt` | `AIGATE_MIGRATE_ENCRYPT` | bool |
| `integrations.request-log.type` | `-request-log` | `AIGATE_REQUEST_LOG` | string |
| `integrations.request-log.config` | `-request-log-config` | `AIGATE_REQUEST_LOG_CONFIG` | mapping (YAML) |
| `integrations.callback.type` | `-callback` | `AIGATE_CALLBACK` | string |
| `integrations.callback.config` | `-callback-config` | `AIGATE_CALLBACK_CONFIG` | mapping (YAML) |
| `integrations.memory.type` | `-memory` | `AIGATE_MEMORY` | string |
| `integrations.memory.config` | `-memory-config` | `AIGATE_MEMORY_CONFIG` | mapping (YAML) |
| `cluster.redis-url` | `-redis-url` | `AIGATE_REDIS_URL` | string |
| `cluster.metrics-public` | `-metrics-public` | `AIGATE_METRICS_PUBLIC` | bool |
| `cluster.alerts.config` | `-alert-config` | `AIGATE_ALERT_CONFIG` | mapping (YAML) |
| `mcp.openapi-manifest` | `-mcp-openapi-manifest` | `AIGATE_MCP_OPENAPI_MANIFEST` | string |
| `mcp.openapi-spec-root` | `-mcp-openapi-spec-root` | `AIGATE_MCP_OPENAPI_SPEC_ROOT` | string |
| `oidc.enabled` | `-oidc-enabled` | `AIGATE_OIDC_ENABLED` | bool |
| `oidc.issuer-url` | `-oidc-issuer-url` | `AIGATE_OIDC_ISSUER_URL` | string |
| `oidc.client-id` | `-oidc-client-id` | `AIGATE_OIDC_CLIENT_ID` | string |
| `oidc.client-secret` | `-oidc-client-secret` | `AIGATE_OIDC_CLIENT_SECRET` | string |
| `oidc.display-name` | `-oidc-display-name` | `AIGATE_OIDC_DISPLAY_NAME` | string |
| `email.host` | `-smtp-host` | `AIGATE_SMTP_HOST` | string |
| `email.port` | `-smtp-port` | `AIGATE_SMTP_PORT` | int |
| `email.username` | `-smtp-username` | `AIGATE_SMTP_USERNAME` | string |
| `email.password` | `-smtp-password` | `AIGATE_SMTP_PASSWORD` | string |
| `email.from` | `-smtp-from` | `AIGATE_SMTP_FROM` | string |
| `email.security` | `-smtp-security` | `AIGATE_SMTP_SECURITY` | string |

See [`docs/aigate.example.yaml`](aigate.example.yaml) (short example) and
`etc/aigate.example.yaml` (fully commented template). Start with:

```bash
aigate -config /etc/aigate/config.yaml
# or
AIGATE_CONFIG=/etc/aigate/config.yaml aigate
```

## MemoryCore integration

AIGate can integrate natively with TencentDB Agent Memory Core (the v3 API of Agent Memory
v2.0.4): it injects long-term memory into inference requests and writes completed turns back to
Core's L0 and skill stores. The integration is **off by default** (`-memory=none` builds no Core
client and changes no data-plane behaviour). It is configuration and verification only — no Core
source changes, patches or scripts are needed. The `memory_bindings` table it uses is defined in
`sql/init.sql`; existing MySQL deployments whose schema predates it must run
`sql/20261228-memory-bindings.sql` before starting the new binary (fresh installs only need
`sql/init.sql`; SQLite creates it through AutoMigrate).

### Core setup and enablement

Run Core in its `standalone` deployment mode: the default port is `8420`, the store is SQLite/file
based, and no private integration mode is needed. The skill module requires its module to be
enabled and a working LLM configuration; without the skill module `/v3/skill/*` returns `404`, so
skill injection and archival are inactive.

| Core setting | Requirement |
|--------------|-------------|
| `TDAI_GATEWAY_HOST` / `TDAI_GATEWAY_PORT` | Listen address reachable from AIGate. When Core listens on a non-loopback address, Core requires `TDAI_GATEWAY_API_KEY` to be set. The default standalone port is `8420`. |
| `TDAI_GATEWAY_API_KEY` | Strong random token. Save the same value as an AIGate credential (`credential_id`) and send it as `Authorization: Bearer <token>`; never write it into the AIGate memory config JSON. |
| `TDAI_SKILL_ENABLED=true` (or config file `skill.enabled: true`) | Enables the skill module. Core disables it by default; `/v3/skill/*` returns `404` while it is disabled, so skill listing and skill conversation writes do not work. |
| `V3_STRICT_ISOLATION=1` | Enforce team/agent/user isolation on the L0–L3 `/v3` data-plane endpoints; requests missing `team_id`, `agent_id` or `user_id` are rejected with `422`. Recommended for all deployments. |
| `MEMORY_LLM_API_KEY` / `MEMORY_LLM_BASE_URL` / `MEMORY_LLM_MODEL` | LLM used by L1→L3 extraction and skill extraction. When Core is started from the deploy script (`start-memory-core.sh`), the generated yaml reads **`MEMORY_LLM_*`** — editing `TDAI_LLM_*` has no effect because the container `-e` whitelist does not pass it through. Without a working LLM configuration, memory is accepted but not actually extracted. Point `MEMORY_LLM_BASE_URL` at the gateway's `/v1` address (e.g. `http://172.27.0.1:8080/v1` — the container network does not resolve `host.docker.internal` unless you add an `extra_hosts` entry), and make sure the generated yaml's `llm.timeoutMs` is **`240000`** instead of `300000`: Core's non-streaming timeout otherwise races AIGate's 5-minute upstream timeout and triggers fallback retries while Core has already aborted. |
| `x-tdai-service-id` | Sent by AIGate on every request; must equal AIGate's `service_id` (for example `aigate`). Required in standalone deployments too. |
| Deployment mode | `standalone` (SQLite/file store, default port `8420`). |

For example, Core can be started with `TDAI_GATEWAY_HOST=0.0.0.0`,
`TDAI_GATEWAY_PORT=8420`, `TDAI_GATEWAY_API_KEY=<token>`, `TDAI_SKILL_ENABLED=true`,
`V3_STRICT_ISOLATION=1` and the `MEMORY_LLM_*` settings (`MEMORY_LLM_BASE_URL` / `MEMORY_LLM_API_KEY` / `MEMORY_LLM_MODEL`) in its own process environment. No Core
source files are modified by these instructions.

**Acceptance checks** (replace the host and token with your own values):

```bash
# 1. Core is healthy.
curl -fsS http://memory-core.example.com:8420/health

# 2. The skill module is enabled (expect "code":0; a 404 means the skill module is off).
curl -sS -X POST http://memory-core.example.com:8420/v3/skill/listing \
  -H 'Authorization: Bearer <TDAI_GATEWAY_API_KEY>' \
  -H 'x-tdai-service-id: aigate' \
  -H 'Content-Type: application/json' \
  -d '{"team_id":"team-1","user_id":"user-1","agent_id":"agent-1","char_budget":8000}'

# 3. The L3 read endpoint answers (expect "code":0; "data.content" may be null).
curl -sS -X POST http://memory-core.example.com:8420/v3/core/read \
  -H 'Authorization: Bearer <TDAI_GATEWAY_API_KEY>' \
  -H 'x-tdai-service-id: aigate' \
  -H 'Content-Type: application/json' \
  -d '{"team_id":"team-1","user_id":"user-1","agent_id":"agent-1"}'
```

If `/v3/skill/listing` returns `404`, set `TDAI_SKILL_ENABLED=true` (or `skill.enabled: true`) and
restart Core, then repeat the check. If `x-tdai-service-id` does not match the AIGate `service_id`,
AIGate requests are rejected by Core.

### AIGate configuration

Write `integrations.memory: {type: core, config: {...}}` in the YAML configuration file (or
override with the `-memory-config` / `AIGATE_MEMORY_CONFIG` JSON object string). The
configuration is a JSON object (the YAML nested mapping is serialized into a JSON object
string by the loader); unknown fields, trailing content and out-of-range values reject startup.

| Field | Default | Meaning |
|-------|---------|---------|
| `endpoint` | (none) | Required when `-memory=core`. Must be an `http(s)` **root** address `scheme://host[:port][/]`: no userinfo, path, query or fragment. |
| `credential_id` | `0` | Credential holding the Core token (`TDAI_GATEWAY_API_KEY`). `0` sends no `Authorization` header (only valid for a loopback Core started without an API key). A non-zero value must reference an existing, enabled credential with a first header secret at startup; it is resolved on every request, so rotating or disabling the credential takes effect without a restart. |
| `service_id` | `aigate` | `^[A-Za-z0-9_-]{1,32}$`. Sent as `x-tdai-service-id` and used as `space_id` on skill writes; must match the Core side. |
| `timeout_ms` | `800` | Per-request Core timeout, `1`–`30000`. |
| `char_budget` | `6000` | Maximum length of the injected memory block (including the context wrapper), `1`–`64000`. |
| `cache_ttl_seconds` | `300` | Read-side cache TTL, `0`–`86400`; `0` disables read caching. |
| `inject` | `true` | Read-side injection switch. Set `false` to only write memory back. |
| `extract` | `true` | Write-side extraction switch. Set `false` to only inject memory. |
| `admin_user_key_credential_id` | `0` | Credential holding the Core `system_admin` `user_key` (its **first header secret item** — `location=header` (or empty) — holds that `user_key`; AIGate sends it as `x-tdai-user-key`). Required (non-zero) when `auto_provision` is enabled; validated at startup with `POST /v3/meta/auth/verify` (`valid` and `user.user_type == "system_admin"`) and resolved on every request. Leave `0` when auto-provisioning is off. |
| `auto_provision` | `true` when `admin_user_key_credential_id` is set, else `false` | Enables automatic per-owner-user mapping: the gateway creates a same-name Core meta user + personal team + default agent for every enabled AIGate user/project (background provisioner, `memory_user_mappings` stores the mapping and the encrypted `default_user_key`), and keys without their own binding inherit the owner's mapping. Explicit `auto_provision=true` without `admin_user_key_credential_id` rejects startup. |
| `internal_api_key_ids` | empty | Extra AIGate API key IDs whose requests are excluded from memory injection and write-back (highest priority, cannot be overridden by `memory_bindings`). The gateway additionally auto-discovers the admin-owned key named `memory-core-llm` on every snapshot reload; list exists as an explicit safety net. |
| `meta_timeout_ms` | `5000` | Per-request timeout for Core meta (`/v3/meta/*`) calls, `500`–`30000`. |

Example (in the YAML configuration file; no plaintext token — only credential ids; per-user auto mapping with a dedicated Core admin `user_key` credential):

```yaml
integrations:
  memory:
    type: core
    config:
      endpoint: http://memory-core.example.com:8420
      credential_id: 7
      service_id: aigate
      timeout_ms: 800
      char_budget: 6000
      cache_ttl_seconds: 300
      inject: true
      extract: true
      admin_user_key_credential_id: 8
      auto_provision: true
      internal_api_key_ids: [42]
      meta_timeout_ms: 5000
```

**1. Create the Core token credential.** The credential stores the token value
(`TDAI_GATEWAY_API_KEY`) in `credentials`; AIGate adds the `Authorization: Bearer ` prefix when
calling Core. Use a `header` secret; the configuration JSON contains only its `credential_id`.

```bash
cat > /tmp/memory-credential.json <<'JSON'
{
  "name": "memory-core",
  "secrets": [
    {"key": "Authorization", "value": "<TDAI_GATEWAY_API_KEY>", "location": "header"}
  ]
}
JSON
bin/aigatectl credentials create --data @/tmp/memory-credential.json
```

The token is encrypted at rest when a master key is configured and is never echoed by any API.
Use the returned `id` as `credential_id`. Keep the token out of the memory config file and out of
the process command line.

**1b. Create the Core admin `user_key` credential (for per-user auto mapping).** The provisioner
calls `/v3/meta/*` with a Core `system_admin` `user_key` sent as `x-tdai-user-key`. Create a
**separate** credential that holds only that `user_key` as its single `header` secret, keyed
`x-tdai-user-key` (never reuse `credential_id`, which carries the `TDAI_GATEWAY_API_KEY` Bearer
token):

```bash
cat > /tmp/memory-admin-user-key-credential.json <<'JSON'
{
  "name": "memory-core-admin-user-key",
  "secrets": [
    {"key": "x-tdai-user-key", "value": "<system_admin_user_key>", "location": "header"}
  ]
}
JSON
bin/aigatectl credentials create --data @/tmp/memory-admin-user-key-credential.json
```

In Core, obtain the `system_admin` `user_key` for the same `service_id` (for example via
`POST /v3/meta/user-key/create` with an instance `system_admin` key and the Layer 1 Bearer + `x-tdai-service-id`).
A `user_key` is not a gateway API key and must never be handed to ordinary users. Use the returned
credential `id` as `admin_user_key_credential_id`. The gateway validates it at startup with
`POST /v3/meta/auth/verify` (must be `system_admin`) and resolves it on every request.

**2. Start AIGate with the integration enabled.**

```bash
bin/aigate -config /etc/aigate/aigate.yaml \
  -db-type mysql -db-dsn '<dsn>' \
  -master-key '<64-hex-or-base64-key>' \
  -allow-private-upstreams=true
```

Omit `-allow-private-upstreams=true` only when Core is reachable at a public address; see
"Network and security" below.

**3. Per-user auto mapping and optional bindings.** With `auto_provision: true`, existing enabled
AIGate users/projects are provisioned by a startup scan and new users when they are created: for
each, the gateway creates a same-name Core meta user (`auth_provider: "aigate"`, `external_id:
"aigate:<users.id>"`), a personal team and a `default` agent, stores the mapping (and the encrypted
`default_user_key`) in `memory_user_mappings`, and immediately reloads its in-process snapshot.
Every key **without** its own `memory_bindings` row then uses its owner user's mapping; because the
triple is keyed by `users.id`, renaming a user keeps the memory space, and a disabled/deleted user
loses automatic mapping. No manual member sync is needed — the data plane also enqueues an
auto-provisioning request on the first miss and fails open for that request.

`memory_bindings` rows are exceptions only and resolve as: `internal keys (excluded) > enabled=false
(memory off) > enabled=true (override) > automatic owner-user mapping`. **Deleting a binding
restores the default per-user mapping; use `enabled=false` to turn memory off for a key.** To
override one key with an explicit identity (for example a shared legacy space), create a binding:

```bash
cat > /tmp/memory-binding.json <<'JSON'
{
  "api_key_id": 42,
  "memory_user_id": "user-1",
  "team_id": "team-1",
  "agent_id": "agent-1",
  "task_id": "task-1",
  "enabled": true
}
JSON
bin/aigatectl memory-binding create --data @/tmp/memory-binding.json
```

`api_key_id` is the AIGate API key (the key clients use as `sk-ag-…`), not the Core token.
`memory_user_id`, `team_id` and `agent_id` are required, must not contain whitespace or `|`;
`task_id` is optional. There is one active binding per API key; use
`aigatectl memory-binding list`, `update --id <id> --data @file`, and `delete --id <id>` to manage
it. Changing the binding (for example to another agent) takes effect on the next request.

**4. Core-side LLM through a dedicated gateway key (prevents a self-loop).** Core's L1→L3 and
skill extraction calls must go through a dedicated AIGate API key owned by `admin`:

- `name`: **`memory-core-llm`** (the gateway auto-discovers this name under `admin` on every
  snapshot reload and excludes it from memory injection and write-back; list its key id in
  `internal_api_key_ids` as an explicit safety net); `max_tokens: 0` (unlimited; if non-zero it must be >= 32000 —
  Core extraction requests ask for `maxTokens: 32000` and a smaller key cap truncates the JSON);
  `rpm_limit` / `tpm_limit` / `max_parallel_requests: 0` (unlimited) and no expiry; bind the
  extraction model (for example `hai/deepseek-flash`).
- Core `.env` (`deploy/global-images/.env`) must set **`MEMORY_LLM_BASE_URL`**,
  **`MEMORY_LLM_API_KEY`** (the dedicated `sk-ag-…`) and **`MEMORY_LLM_MODEL`**; editing
  `TDAI_LLM_*` has no effect on the script-started container. Keep the core image tag pinned and
  rerun `./start-memory-core.sh` to recreate the container (data stays in the named volume).
- Raise Core's per-instance quota before onboarding many users: call
  `POST /v3/meta/config/instance/set` with the Layer 1 Bearer + `x-tdai-service-id` +
  `x-tdai-user-key: <system_admin user_key>` and body
  `{"module":"quota","param_name":"max_teams_per_instance","param_value":"2000"}` (and
  `max_users_per_instance` likewise); the Core defaults are 100 / 500.
- Enable the exclusion and restart AIGate **before** pointing Core's `MEMORY_LLM_*` at the gateway,
  so no extraction prompt is ever written back into a memory space.

**What the gateway does.** Before forwarding `/v1/chat/completions`, `/v1/messages` and
`/v1/responses`, the gateway concurrently reads `/v3/core/read`, `/v3/scenario/ls` and
`/v3/skill/listing` and appends an `<aigate_memory_context>` block to the request's system message
(chat and Anthropic; existing blocks and `cache_control` are preserved) or `instructions`
(Responses). After a successful final answer it writes the user/assistant turn to
`/v3/conversation/add` and `/v3/skill/conversation/add` (the latter with `space_id = service_id`),
chunking long content to 8192 UTF-16 code units. Tool-call intermediate responses, failed/truncated
requests and `background:true` Responses are not written back in v1. The injected block is **not
echoed** in a Responses response or its SSE events, and is not persisted in `response_states`
instructions. Core failures only produce warnings: injection writes no block and write-back is
skipped, while the data-plane request still succeeds (no retries). `-memory` does not occupy
`-callback`; the memory write-back dispatcher and log callbacks can be enabled together.

### Network and security

- Core requests are outbound upstream requests and go through the same SSRF policy as model
  upstreams. `-allow-private-upstreams` defaults to `false` (only `-dev` defaults it to `true`), so
  a Core on a private or loopback address must be allowed explicitly with
  `-allow-private-upstreams=true` (or `AIGATE_ALLOW_PRIVATE_UPSTREAMS=true`); otherwise use a
  publicly reachable Core address. `-dev` is for local development only. The permanently denied
  address set (cloud metadata, link-local, TEST-NET and similar) stays blocked in every
  configuration.
- `endpoint` must be an `http(s)` root address; paths, queries, userinfo and fragments are
  rejected at startup.
- The Core token lives only in the referenced credential (`credential_id`), never in YAML
  `integrations.memory.config` or the `AIGATE_MEMORY_CONFIG` environment variable. Use a strong
  random `TDAI_GATEWAY_API_KEY` and set
  `V3_STRICT_ISOLATION=1` on Core so two different `sk-ag-` keys with different bindings cannot see
  each other's memory.

### Session identifiers

Read-side cache keys and write-side session IDs use the shared session-source chain (first
non-empty candidate wins; candidates are trimmed, a candidate over 128 bytes is rejected, and an
over-long first candidate yields an empty session): `X-AIGate-Session-Id` → request-body
`metadata.session_id` → `X-Conversation-ID` → `x-deepseek-harness-session-id` → `session-id` →
`session_id` → `x-client-request-id` → `x-session-id` → request-body `prompt_cache_key` →
`X-Langfuse-Session-Id` (last fallback). Clients that send none of these get a new write-side
session per request (the gateway request ID is used) and share the read-side cache across the
binding, so send one of these identifiers to keep memory across turns. The same value is used for
Langfuse sessions (see [log-callback.md](log-callback.md)).

## Rate limiting

Rate limiting covers the three inference ingresses `POST /v1/chat/completions`,
`POST /v1/messages` and `POST /v1/responses` only. `/v1/decisions`, `/v1/systemone`,
internal routing decision calls, the MCP plane and `GET /v1/models` are **not** rate
limited.

**Window and buckets.** Every bucket is a fixed **60-second** window driven by its TTL;
with Redis, bucket keys are prefixed `aigate:rl:`. The window starts at the bucket's first
write: `PEXPIRE` sets the 60 s TTL on that first `INCRBY`, `PTTL` reports the remaining
window (used for `Retry-After`), and the key expiring starts the next window. The Lua script
deliberately does **not** call Redis `TIME`, so there is no replica clock drift and the
TTL-driven window can be advanced with miniredis `FastForward` in tests. A fixed window
permits a short burst across a window boundary (up to twice a limit in two adjacent
windows) — this is inherent to fixed windows and is expected. Three independent bucket
groups are checked with no mixing:

1. Key overall — `api_keys.rpm_limit` / `tpm_limit`.
2. Key × downstream service model — `api_key_model_rate_limits`, exposed on the admin
   key API as `model_rpm_limit` / `model_tpm_limit` maps keyed by the downstream
   `ai_model.name` (a `down` row).
3. Upstream provider model — `ai_model.rpm_limit` / `tpm_limit` on the selected `up` row,
   counted against the `provider_model_id` actually selected.

`0` means unlimited (the default for every field). RPM is counted once per request and
is never refunded; TPM reserves an input estimate plus an output reserve (default
`1024` tokens, capped by the smallest effective TPM limit) and is settled against real
usage when the request ends (multi-return / less-make-up). An early return after
reservation refunds the reserve in full. The upstream provider-model buckets are
incremented on every attempt even when their configured limit is `0` (`0` only disables
rejection, not counting), so `usage-based` and the strategy limit pre-filter can read
real usage.

**Redis and fail-open.** With `-redis-url` empty the gateway uses an in-process limiter
and logs at INFO `redis is not configured; rate limits are enforced per instance only`; a
multi-replica deployment must configure `redis://` / `rediss://` to share counters and routing
runtime state.
An invalid URL refuses to start (`invalid redis-url: ...`); a failed startup Ping only
produces a warning. Redis command errors during a request fail open: the gateway logs
`slog.Warn` and lets that request through, **without** falling back to in-process
counting (which would make multi-replica accounting drift). Buckets carry no
configuration, and limits are read from the database in real time, so changing a limit
takes effect immediately. Deleting or disabling a key or model needs no bucket
cleanup — the buckets expire naturally with the 60-second TTL.

**Rejections and routing.** Rate limiting is **always** `429` with `Retry-After` in
seconds (≥ 1), unrelated to `-quota-exceeded-status` (which only governs usage quotas).
Chat/Responses use the OpenAI-style error body, `/v1/messages` the Anthropic
`rate_limit_error` envelope; messages are `Key rate limit exceeded (rpm|tpm)`,
`Key model rate limit exceeded (rpm|tpm)` and `Upstream model rate limit exceeded`.
No `X-RateLimit-*` headers and no new webhook event types. An upstream whose bucket is
full is skipped for the next candidate in the chain; when all candidates are full and
no attempt was made the response is `429` (breaker-only skips keep `502`, and once an
attempt occurred the existing failure semantics remain). `background: true` Responses
reserves the primary upstream before creating the queued row (full → `429`, no row).

## Durable usage accounting and quota reservation

Usage accounting and hard budgets are synchronous and backed by the database ledger:

- **Success requires a booked ledger row first.** `llm_usage_logs` (with its pricing result)
  and the settlement of the request's quota reservation commit in one database transaction
  before a success terminal reaches the client. For streaming responses the last SSE event
  is held behind a tail gate until the accounting transaction succeeds; for non-streaming
  responses the success body is written after the commit; background Responses mark
  `completed` only after the commit. If accounting fails, non-streaming requests return `503`,
  streaming requests never emit a success terminal, and background jobs are marked failed.
  There is no local write-ahead fallback: while the database is unavailable, in-flight requests
  end with an error terminal and their reservations are reclaimed by lease expiry.
- **Hard budgets are reserved at admission.** Every hard rule (Org `global`, model daily,
  group ancestor chain, user/project, key; token and cost units) is checked as
  `booked + in-flight reservations + this request's estimate <= limit` inside a transaction
  that locks the relevant `quota_buckets` rows. Bucket rows hold no counters: booked usage is
  summed from `llm_usage_logs`, and in-flight reservations are the `active` reservations with
  `expires_at > now` (expired leases stop counting automatically). For conversation-type
  ingresses (`/v1/chat/completions`, `/v1/messages`, `/v1/responses`, `/v1/decisions`,
  `/v1/systemone`) the estimate is input estimate plus output reserve from the request's
  `max_tokens` (default `1024`); embeddings, images, and rerank reserve input only. The estimate
  is never capped by the limit. Actual usage above the estimate pushes the settled usage past
  the limit once: this is an estimation deviation, not a concurrent oversell. Cost rules
  estimate platform nanos from the local prices; any missing price/currency/rate fails closed.
- **Fail-closed by default.** Database failures while resolving quota rules or summing ledger
  usage, cost estimation without a usable platform amount (missing price, currency or rate),
  bucket transaction failures, exhausted deadlock retries, and reservation/settlement/accounting
  transaction failures reject the request (`503` for infrastructure failures; quota rejections
  keep `-quota-exceeded-status` and its messages/Retry-After). `-quota-fail-open` (default
  `false`) restores the legacy fail-open behavior for quota infrastructure failures: warn and
  admit without a reservation; when enabled, oversell is no longer guaranteed to be prevented.
  Soft-budget alerts and read/display APIs are unaffected. Malformed quota-rule JSON already
  stored in the database keeps its legacy semantics and is treated as unconfigured (skipped)
  rather than a fail-closed error; API writes validate rule JSON, so this applies only to
  legacy or externally edited data.
- **Derived projections are asynchronous.** The accounting transaction also inserts one
  `usage_outbox` row. A worker applies the derived projections (User-Agent sample, daily
  dimension tables, legacy daily summary) and marks the row `done` in the same transaction.
  Failures retry with exponential backoff; after the maximum attempts the row becomes `dead`
  with `last_error` and can be re-driven via `POST /admin/usage/outbox/retry`. Ledger rows are
  never rolled back by projection failures. `-usage-buffer` is a deprecated no-op: the flag is
  still parsed and must be `>= 1`, but usage no longer uses a queue. A price correction for a
  ledger row whose outbox row is still `pending` or `dead` rewrites the cost/period in that
  outbox payload and leaves the daily-summary and derived-row deltas to the outbox worker, so
  the corrected amount is projected once; rows whose outbox is `done` (or that have no outbox
  row) get the direct daily-summary and derived-row deltas instead.
- **Reconciliation.** `GET /admin/usage/reconciliation` reports ledger counts/totals, unpriced
  rows (`price_id = 0`), reservation status counts and consistency anomalies, in-flight amount
  and estimation overshoot, and outbox pending/dead counts with dead-letter samples (CLI:
  `aigatectl usage reconciliation` / `aigatectl usage outbox-retry`). Amounts that cannot be
  computed are still booked, never dropped: with no effective price or a pricing failure both
  amounts are zero and `price_id = 0` (the unpriced row count); when only the FX rate is missing,
  the model-currency amount is kept and the platform amount is zero (such rows may still keep a
  non-zero `price_id`). The gateway is still not the upstream bill's source of truth.
- **Admission-time timestamps.** `llm_usage_logs.created_at` is fixed at admission, not
  completion, so quota-window attribution, peak/off-peak pricing and daily grouping follow
  admission time; a request crossing midnight belongs to the admission day. Window keys are
  fixed at admission and stored on reservation items; settlement never recomputes them.

Defaults for the lease, retry and cleanup constants (code constants, not flags):

- reservation lease TTL `2m`, renewed by a heartbeat every TTL/3 (`~40s`) while a request is in
  flight; admission, release and settlement transactions retry transient deadlock/lock-wait
  conflicts up to `3` attempts in total, then fail closed;
- outbox worker: poll every `1s`, batch `50`, claim lease `1m`, retry base `5s`, exponential cap
  `5m` (`min(5s * 2^(attempts-1), 5m)`), max `10` attempts, maintenance every `1m`; `quota_buckets`,
  terminal reservations (`settled`/`released`/`expired`) and `done` outbox rows are retained
  `7d`; `dead` outbox rows are kept until re-driven.

Behavioral boundaries:

- Rules and limits are re-resolved on every admission from the ledger. Enabling a rule or
  lowering a limit immediately counts already-booked usage in the current window, and new
  admissions follow the new limit.
- **Rule changes do not apply retroactively to in-flight requests.** Requests already in
  flight when a rule is enabled or lowered and that had no reservation for that bucket still
  book their usage at settlement, so they can push the bucket over the limit once at the
  moment of change; admissions after that are rejected. The reconciliation report reflects
  this as booked usage exceeding the limit; to get zero deviation, change rules at a window
  boundary with no in-flight requests.
- Estimation deviations (actual usage above the estimate) likewise appear in the report
  (`overshoot_count` / `overshoot_total`) instead of a post-hoc rejection.
- Lease-expiry extreme case: if the database is unavailable long enough for an in-flight
  request's lease to expire and heartbeat renewal to fail while the request keeps running,
  its later settlement still books usage; concurrent admissions in the same window can
  temporarily oversell once. The report exposes overdue active leases (`active_overdue`) and
  background maintenance rewrites them to `expired`.
- **Multi-instance deployments must share MySQL and keep host clocks synchronized.**
  Correctness across replicas relies on MySQL row locks on `quota_buckets` and shared ledger
  tables; Redis does not participate in accounting or quota admission. Timestamps and window
  keys come from each instance's local clock, so unsynchronized clocks break cross-instance
  expectations. SQLite is single-instance only.

## Routing runtime metrics

Runtime-aware routing strategies read per-upstream routing state in addition to the rate-limit
buckets: inflight attempts, recent TTFT/total latency samples and health cooldown. Each upstream
attempt increments inflight while it is running (a 10-minute lease; the Redis key TTL is 20
minutes) and records at most the last 50 TTFT and total samples per model (sample keys are kept
for 1 hour and refreshed on each write); latency is recorded only for successful attempts.
Availability failures — connection/transport errors, retryable 5xx responses and a stream
interrupted after it started — count as failures; non-retryable 4xx, 429 and client cancellation
are neutral. Three failures within a 60-second window open a 30-second cooldown for that
upstream; a success clears the failure count and the cooldown. Before a strategy runs, all
cooled-down candidates are filtered out centrally; if every candidate is cooling down, all are
kept (fail-open). The strategy RPM/TPM pre-filter compares each candidate's current-window usage
plus the same TPM reservation used by enforcement (input estimate + output reserve, capped by the
smallest effective TPM limit) against its limit, so the pre-filter and the `429` path agree.

With `-redis-url` set, inflight, latency and health state is stored in Redis under the
`aigate:route:` key prefix and shared by all replicas, using the same client as rate limiting.
Metric reads and writes are bounded (200 ms snapshot, 500 ms finish); any Redis command error
fails open — metrics return empty/zero values and never fail a request — and triggers a
5-second command cooldown during which metric commands skip Redis (the error warning is
rate-limited to once per 10 seconds). With `-redis-url` empty, inflight, latency and health are
per-instance only, alongside the in-process rate limiter.

## Metrics and alerting

`GET /metrics` serves Prometheus text exposition with the nine `aigate_` metrics (requests,
duration, inflight, tokens, cost, upstream attempts/latency, alert state and trigger count),
plus the Go runtime and process collectors. See §8 of [API.md](API.md) for the metric and
label list and [prometheus-alert-rules.yaml](prometheus-alert-rules.yaml) for two cluster-level
rule examples.

**Scrape and access.** By default `GET /metrics` requires an admin access token
(`auth.RequireAdmin`); `aigatectl metrics` uses it and prints the body verbatim. Set
`-metrics-public=true` / `AIGATE_METRICS_PUBLIC=true` only when the scrape source is trusted:
bind the gateway to a private interface, or restrict `/metrics` by source at the ingress /
network policy. **Do not expose an unauthenticated `/metrics` to the public internet** —
model names and traffic patterns are observable there. The endpoint always reports **this
instance's** counters; cluster-level sums belong in Prometheus.

**Single instance (`-redis-url` empty).** The threshold evaluator uses only the in-memory
sliding window; no Redis commands are issued and startup logs the single-instance mode.
`error_rate`, `latency`, `slow_request` and `upstream_failure_rate` are evaluated locally,
with a cooldown state machine per rule. `/metrics` needs no extra configuration.

**Multiple pods (`-redis-url` set).** Data-plane observation stays in-memory (atomic
counters, no request-path I/O). On each evaluation tick every instance publishes its window
delta under the `aigate:alert:` key prefix with a short TTL, reads all instance deltas and
sums them into a **cluster-level window**, so a 5% error rate spread across pods still
triggers and a single-pod wobble is not reported as a site-wide failure. A rule-level
reentrant lock (Lua: `GET == instance` renews, otherwise `SET NX EX`; TTL = the rule's
`cooldown`) elects one instance to run the state machine, flip `aigate_alert_state`,
increment `aigate_alerts_triggered_total` and emit the alert event; the holder re-enters on
every evaluation and renews the TTL, so recovery and later incidents are not frozen for a
whole cooldown, while other instances stay excluded until the TTL lapses. The others only
log `slog.Debug`. Publish, Fleet or election failures fail open to local window evaluation
with `slog.Warn` (a failed publish skips the Fleet read entirely); the data plane never sees
Redis state. Use the same `redis://` / `rediss://` URL as rate limiting and routing runtime
state.

**Rules and events.** Alert rules live in the YAML `cluster.alerts.config` nested mapping (see
`etc/aigate.example.yaml`); `-alert-config` takes a JSON object string overriding that YAML
config; when neither is provided the default rule set applies. Omit `cluster.alerts.config` to
keep the default rules; write `rules: []` (or `config: {}`) to disable built-in alerting.
Negative or zero thresholds, short/long or zero windows,
unknown `kind`, duplicate names and invalid durations reject startup. A trigger or
recovery emits `alert.triggered` / `alert.resolved` through the existing signed
webhook channel, with only structured `rule`, `kind`, `value`, `threshold`, `window`,
`model`, `instance`, `triggered_at` fields —
no credentials, request bodies or user identifiers. Subscribe with `/admin/webhooks`
`event_types` and inspect `/admin/webhooks/{id}/deliveries`.

A copyable configuration with all fields and the four default rules is the
`cluster.alerts.config` section of `etc/aigate.example.yaml` (the field explanations are
below). The same content as a YAML nested mapping:

```yaml
cluster:
  alerts:
    config:
      rules:
        - name: error_rate
          kind: error_rate
          threshold: 0.05
          window: 5m
          min_samples: 20
          cooldown: 10m
          model: ""
          provider_model: ""
        - name: latency
          kind: latency
          threshold: 10
          window: 5m
          min_samples: 20
          cooldown: 10m
          model: ""
          provider_model: ""
        - name: upstream_failure_rate
          kind: upstream_failure_rate
          threshold: 0.10
          window: 5m
          min_samples: 20
          cooldown: 10m
          model: ""
          provider_model: ""
        - name: slow_request
          kind: slow_request
          threshold: 30
          cooldown: 5m
          model: ""
          provider_model: ""
```

The same content as an inline `-alert-config` value / `AIGATE_ALERT_CONFIG` environment variable (JSON object string):

```json
{
  "rules": [
    {"name": "error_rate", "kind": "error_rate", "threshold": 0.05, "window": "5m", "min_samples": 20, "cooldown": "10m", "model": "", "provider_model": ""},
    {"name": "latency", "kind": "latency", "threshold": 10, "window": "5m", "min_samples": 20, "cooldown": "10m", "model": "", "provider_model": ""},
    {"name": "upstream_failure_rate", "kind": "upstream_failure_rate", "threshold": 0.10, "window": "5m", "min_samples": 20, "cooldown": "10m", "model": "", "provider_model": ""},
    {"name": "slow_request", "kind": "slow_request", "threshold": 30, "cooldown": "5m", "model": "", "provider_model": ""}
  ]
}
```

| Field | Type | Meaning |
|-------|------|---------|
| `name` | string | Unique, non-empty rule name; also the `rule` label and event field. |
| `kind` | string | `error_rate`, `latency`, `upstream_failure_rate` or `slow_request`. |
| `threshold` | number | Required and positive. A **ratio** for `error_rate` / `upstream_failure_rate` (e.g. `0.05` = 5%); **seconds** for `latency` (P99) / `slow_request` (single request). |
| `window` | string | Fixed `5m` for window rules (a shorter or longer value is rejected at startup, not silently evaluated on 5m data); **not allowed** for `slow_request`. |
| `min_samples` | integer | Optional, `>= 0`; minimum sample count for a window rule; **not allowed** for `slow_request`. |
| `cooldown` | string | Required and positive duration (`time.ParseDuration`, e.g. `10m`); also the leader-lock TTL. |
| `model` / `provider_model` | string | Must stay empty: per-model filtering is not supported in this release, and a non-empty value rejects startup with `model filter is not supported`. |

The four default rules, used when both `-alert-config` and YAML `cluster.alerts.config` are unset: `error_rate` threshold `0.05`
(5%), `latency` threshold `10` (seconds, P99), `upstream_failure_rate` threshold `0.10`
(10%), all with `window: 5m`, `min_samples: 20`, `cooldown: 10m`; plus `slow_request`
threshold `30` (seconds) with `cooldown: 5m` and no `window` / `min_samples`.

To disable built-in alerting entirely, write `cluster.alerts.config: {rules: []}` (or
`config: {}`) in the YAML configuration, or pass an explicit empty array (an empty
`-alert-config` string would fall back to the defaults):

```bash
aigate -alert-config '{"rules":[]}'
```

Alerts are evaluated against the site-wide 5m window only; per-model rule filters
(`model` / `provider_model`) are not supported and such a config is rejected at
startup with `model filter is not supported`. `slow_request` is detected on the
request path with an atomic flag, but its event is emitted by the 10s evaluation
tick (after the same leader election): in single-instance/normal cases delivery
lags by at most one tick; in cluster mode, if the rule's leader lock is still
held, the hit is kept locally and emitted on the first tick after the lock is
released — never lost, but the delay can be longer.

## Email notifications (SMTP)

Notifications (threshold-alert and FinOps cost-alert trigger/resolve events) are stored in the
`notifications` table, one row per recipient. When SMTP is configured, the same notification is
also mirrored to the recipient's account email; email delivery is asynchronous and retried, and a
failure never affects the in-site notification. With no SMTP configuration, in-site notifications
still work and no email is sent.

SMTP is configured in the YAML `email` section (or `-smtp-*` flags / `AIGATE_SMTP_*`
environment variables), see "YAML configuration file"; it is startup configuration, so changes take
effect after a restart and are no longer stored in the database settings row.

- Fields: `email.host` (`-smtp-host`), `email.port` (`-smtp-port`), `email.username`
  (`-smtp-username`), `email.password` (`-smtp-password`; prefer an environment variable or a
  `0600` file), `email.from` (`-smtp-from`), `email.security` (`-smtp-security`; `none` /
  `starttls` / `tls`, default `starttls`, certificates always verified); the bare site origin is
  `server.public-base-url` (`-public-base-url` / `AIGATE_PUBLIC_BASE_URL`), from which UI paths
  for email links such as `/ui/...` and the OIDC redirect URI
  `<public_base_url>/api/auth/oidc/callback` are derived. When non-empty it must be an absolute
  `http`/`https` URL without query or fragment; enabling OIDC additionally requires it to be a
  bare origin with no path.
- The effective configuration is validated at startup (the `email.security` three values,
  password length limit, `email.port` range, `email.from` mailbox format, username with `none`
  only on loopback, username requires password, and so on); invalid values refuse startup. An
  empty `email.host` disables the email channel.
- `POST /admin/settings/test-email` remains and sends a test email immediately using the SMTP
  configuration provided at startup.
- **The SSRF policy applies to SMTP too.** SMTP connections are dialed through the same outbound
  SSRF protection as upstream requests. Private and loopback SMTP relays are denied by default;
  opt in with `-allow-private-upstreams=true` (or run with `-dev`, whose default for the switch is
  `true`). Without the opt-in, a private/loopback SMTP host is rejected at dial time: delivery is
  recorded as failed while in-site notifications are unaffected. Use a reachable public SMTP
  relay, or explicitly opt in for an internal relay.

## OIDC single sign-on (SSO)

OIDC SSO is optional and disabled by default. Configure it in the YAML `oidc` section (or
`-oidc-*` flags / `AIGATE_OIDC_*` environment variables); it is startup configuration, so changes
take effect after a restart. It is not stored in the database, not encrypted, and never echoed in
logs or errors. Fields: `oidc.enabled`, `oidc.issuer-url`, `oidc.client-id`,
`oidc.client-secret` (prefer an environment variable or a `0600` file), `oidc.display-name`
(login button label). Password login and existing access tokens keep working.

- **The redirect URI is derived from `server.public-base-url`**, not stored separately:
  `<server.public-base-url>/api/auth/oidc/callback` (a trailing `/` is trimmed first). It must be
  the bare externally reachable origin that serves the gateway's `/api/auth/*` routes (no path,
  for example `https://aigate.example.com`); register exactly that value in the identity
  provider. With a bare origin, notification emails append UI paths such as `/ui/...` while the
  OIDC redirect URI appends `/api/auth/oidc/callback`. When OIDC is enabled, an empty or
  path-bearing value makes the login start fail and redirect to `/ui/login?sso_error=1`.
- Enabling requires non-empty `oidc.issuer-url`, `oidc.client-id` and `oidc.client-secret`.
  `oidc.issuer-url` must be an `https` URL (only `localhost` / `127.0.0.1` may use `http`)
  without userinfo, query or fragment, and must exactly match the IdP's `issuer` value
  byte-for-byte, including any trailing slash, because discovery requires exact equality.
- **The SSRF policy applies to OIDC too.** The issuer discovery, token endpoint and JWKS are fetched
  through the SSRF-protected outbound path as upstream requests. A private or loopback IdP is
  denied by default; opt in with `-allow-private-upstreams=true` (or run with `-dev`, whose default
  for the switch is `true`). Without the opt-in, login fails at discovery and the browser is
  redirected to `/ui/login?sso_error=1`.
- **MySQL upgrade:** existing instances need `sql/20261231-remove-config-columns.sql` to drop the
  12 `settings` columns (SMTP 6, `public_base_url` and OIDC 5); the `oidc_login_states` table is
  kept. Before upgrading, copy the old settings-page OIDC / SMTP / `public_base_url` values into
  the YAML `oidc` / `email` sections and `server.public-base-url`, or they are lost with the
  dropped columns.

## Secret encryption

Six columns hold secrets: `credentials.secrets_json` (the upstream credentials; every
upstream `ai_model` row references one by `credential_id`), `webhooks.secret`,
`assistant_config.internal_key_enc` (the management assistant's internal API key, write-only
and never returned by the API), `assistant_approvals.arguments_enc` (sealed approval
arguments, cleared to empty when the approval reaches a terminal state),
`oidc_login_states.code_verifier` (the PKCE code verifier for an OIDC login, created with the
login state and opportunistically cleared on callback consumption or expiry, so it can persist
for a while), and `settings.proxy_ca_key` (the agent HTTPS forward-proxy root CA private key,
write-only and never returned by the API, stored when the CA is generated; under `-dev`
without a master key it stays plaintext until the one-off migration runs). Model rows carry
no key of their own. The six columns are encrypted on write under the same policy. The SMTP
password and OIDC client secret have moved to YAML (`email.password`, `oidc.client-secret`):
they are no longer stored in the database and take no part in encryption or rotation.

**Coverage note.** `-previous-master-key` rotation, `-migrate-encrypt` and the startup security
self-check scan all six columns (`credentials.secrets_json`, `webhooks.secret`,
`assistant_config.internal_key_enc`, `assistant_approvals.arguments_enc`,
`oidc_login_states.code_verifier` and `settings.proxy_ca_key`), including the assistant
internal key, sealed approval arguments, the PKCE verifier and the proxy CA private key.

| State | Behaviour |
|-------|-----------|
| No master key, `-dev` not set | The process refuses to start: `master key is required unless -dev is set: pass -master-key or AIGATE_MASTER_KEY, or use -dev`. |
| No master key with `-dev` | Values are stored as plaintext. The gateway logs a warning at startup: `AIGATE_MASTER_KEY is not configured: credential secrets and upstream api keys will be stored in plaintext...`. |
| Master key configured | New writes are encrypted according to `-crypto-provider`: `international` uses AES-256-GCM and stores `enc:v2:<key-id>:<base64(nonce‖ciphertext)>`; `gm` uses SM4-GCM and stores `enc:v3:sm4gcm:<key-id>:<base64(nonce‖ciphertext)>`. Reads and forwards transparently decrypt to the plaintext for the upstream. |
| Malformed master key | The process refuses to start and reports why. |

**Ciphertext format.** Under `international`, `key-id` is the first 8 bytes of the SHA-256 of
the raw 32-byte key; under `gm`, it is the first 8 bytes of the SM3 of the same 32 bytes; both
are written as 16 lowercase hex characters. `v2` ciphertexts use AES-256-GCM; `v3` ciphertexts
(`enc:v3:<alg>:<key-id>:<base64(nonce‖ciphertext)>`, currently `alg` is only `sm4gcm`) use
SM4-GCM with the 16-byte SM4 key derived as
`HKDF-SM3(ikm=master key, salt=nil, info="aigate:crypto:sm4-key", L=16)`. A `v2`/`v3`
ciphertext is decrypted with the key whose fingerprint for the ciphertext's own algorithm
matches — the current key, or the previous key during a rotation window. Reading does not
depend on the current `crypto-provider`: both modes can read `enc:v1:`, `enc:v2:` and
`enc:v3:`. Legacy `enc:v1:<base64(nonce‖ciphertext)>` ciphertexts (AES, no key id) stay
readable: the gateway tries the current key and then the previous key. An unknown algorithm,
unknown `key-id`, missing separator or corrupt ciphertext is an error and is never returned as
plaintext; a value with none of the three prefixes is treated as plaintext.

**Master key format.** It must decode to exactly 32 bytes, given as either 64
hex characters or a base64 value (standard or URL-safe, padded or unpadded).
`international` and `gm` share the same 32-byte master key (the `gm` SM4 key is derived
from it). Generate one, for example, with:

```bash
openssl rand -hex 32
```

**"Configured means new writes are encrypted."** Enabling `-master-key` changes
how *new and updated* values are written; it does **not** rewrite rows already
stored in plaintext; switching only `crypto-provider` also does not rewrite existing
ciphertexts to the new algorithm — run the one-off migration. Forwarding keeps working
during the transition because the reader treats any value without the
`enc:v1:`/`enc:v2:`/`enc:v3:` prefix as plaintext (and decrypts values that have one).
To convert and encrypt the existing rows in place, run the one-off migration with the
same configuration the gateway uses:

```bash
# Convert plaintext and old-key/old-algorithm ciphertexts to the current master key and algorithm, then exit (no server is started).
bin/aigate -config /etc/aigate/config.yaml -migrate-encrypt
```

The migration prints a single summary line:

```text
encryption migration finished: migrated=<n> skipped=<n> failed=<n>
```

- `migrated` — plaintext rows that were encrypted in this run, or sealed rows converted to
  the current master key and current algorithm target (`enc:v2:` for `international`,
  `enc:v3:sm4gcm:` for `gm`).
- `skipped` — rows that are empty, already sealed with the current master key and current
  algorithm target, or concurrently rewritten after the scan.
- `failed` — rows that could not be encrypted/decrypted or updated; the run does not abort
  on the first failure, so review the log for these; the command exits non-zero when
  `failed > 0`.

The migration is **idempotent**: re-running it skips ciphertext already in the target format
and under the current key, and does not double-encrypt. It covers all six columns
(including `oidc_login_states.code_verifier` and `settings.proxy_ca_key`) and requires a master key; run without one it
exits with `-migrate-encrypt requires a master key (-master-key or AIGATE_MASTER_KEY)`.
Without `-previous-master-key`, ciphertexts sealed by an old key cannot be decrypted and are
counted as `failed`; to rotate the key and algorithm together, configure the previous key and
run the migration or background rotation.

**Online key rotation.** Set the new key as `-master-key` and the old key as
`-previous-master-key` (or `AIGATE_MASTER_KEY` / `AIGATE_PREVIOUS_MASTER_KEY`).
The previous key requires a current key and must differ from it (same format);
an invalid or identical pair refuses startup. When both are configured, startup
launches a background rotation over all six columns (`credentials.secrets_json`,
`webhooks.secret`, `assistant_config.internal_key_enc`, `assistant_approvals.arguments_enc`,
`oidc_login_states.code_verifier` and `settings.proxy_ca_key`) on every replica. Rows are rewritten from `enc:v1:`,
old-key ciphertext or ciphertext of another algorithm to the current master key and
current algorithm target (`enc:v2:` for `international`, `enc:v3:sm4gcm:` for `gm`)
with conditional updates, so concurrent writes are never overwritten; every replica
can run it safely. The rotation result counts:

- `migrated` — rows rewritten to the current master key and current algorithm target.
- `skipped` — rows already sealed with the current master key and current algorithm target,
  plaintext, or concurrently rewritten (the conditional update did not match). Empty rows
  are not scanned by the rotation.
- `unrecoverable` — rows that are sealed but cannot be decrypted with the
  current or previous key (unknown `key-id`, unknown algorithm or corrupt ciphertext).
  They are logged with the table and row ID (never the value) and skipped permanently;
  they are not retried. Fix by restoring the key that can decrypt those rows or
  by re-entering that credential, webhook secret or SMTP password; re-save the
  assistant config to rebuild the internal key (`assistant_config.internal_key_enc`),
  and deny/cancel an approval whose sealed arguments (`assistant_approvals.arguments_enc`)
  cannot be decrypted; expired OIDC login-state rows disappear through cleanup; for
  `settings.proxy_ca_key`, restore the sealing key or clear `proxy_ca_cert` and `proxy_ca_key`
  and redistribute a new CA. Resolve
  these rows before removing `-previous-master-key`.
- `failed` — rows whose update failed, and scan failures. These are retried every
  minute until they succeed or the process shuts down.

Completion is logged as
`master key rotation finished: remove -previous-master-key only after clearing old tokenvault entries (see docs/deploy)`
with `migrated`, `skipped` and `unrecoverable` counts; `unrecoverable > 0` adds a
`WARN` line. Without a previous key no background rotation runs (`enc:v1:` rows
stay readable); switching only `crypto-provider` without changing the master key also
does not start rotation — run `-migrate-encrypt` explicitly.

**Clear tokenvault entries before removing the old key.** Guardrail `tokenize`
mappings are sealed with the master key and are **not** part of the DB rotation.
With Redis they live under the `aigate:pii:` key prefix; without Redis they are
in-process and cleared by a restart. During the current+previous window these
entries remain readable. Removing `-previous-master-key` while old entries still
exist makes them undecryptable: a scope's `Snapshot` fails if any entry in it
cannot be decrypted, so restoration degrades to masking for that entire scope
(including current-key tokens newly written in that scope) until the old entries
are cleaned up; new writes still succeed. Clear the `aigate:pii:*` keys in a
maintenance window (or confirm they have expired) before removing the previous
key.

**tokenvault when switching crypto-provider.** Guardrail `tokenize` dedupe indexes use the current
provider's digest (HMAC-SHA256 for `international`, HMAC-SM3 for `gm`), the dedupe subkey is
derived from the master key with the provider's HKDF digest (HKDF-SHA256 for `international`,
HKDF-SM3 for `gm`), and mapping values are sealed by `crypto.Seal` (`enc:v2:` for `international`,
`enc:v3:` for `gm`). After a provider switch, old `aigate:pii:*` entries in Redis are not matched
by the new dedupe index; the old ciphertext itself remains decryptable and entries expire by their
existing TTL. To satisfy the GM requirement that Redis contains no old-algorithm artifacts, clear
`aigate:pii:*` after the switch (or wait for its TTL).

> **Back up the master key and keep it safe.** There is no key-escrow or
> recovery path: if the master key is lost, every encrypted value becomes
> unreadable and upstream calls fail. Store it in your secret manager, not in
> the repository or the database. Rotation requires both keys to be configured
> as described above; see "Upgrading to 0.4.0 and rotating the master key".

### Switching to the GM crypto provider

The GM algorithms (SM4-GCM / SM3 / HMAC-SM3) share the same 32-byte master key as the default
international algorithms; no new key format is required. `crypto-provider` is a process-level
startup setting that applies to both encryption at rest and webhook signatures.

> **Upgrade binaries before switching.** Binaries predating the GM provider treat `enc:v3:` as
> plaintext. Every replica must first run a build that understands `enc:v3:` while all replicas
> are still on `security.crypto.provider: international`, then flip `crypto-provider` globally. Never mix
> pre-v3 binaries with replicas writing GM ciphertext (`gm`), and never run a pre-v3
> `-migrate-encrypt` against a database that may contain `enc:v3:` rows: a pre-v3 binary treats
> them as plaintext and wraps them as `enc:v2:`, which breaks them. Likewise convert all
> `enc:v3:` rows back with `-migrate-encrypt` on a v3-aware build before rolling back to a pre-v3
> binary.

Recommended switch (move every replica to `gm` first, then migrate the stored data):

1. Notify webhook subscribers ahead of the switch: under `gm`, `X-Gateway-Signature` changes to
   `sm3=<hex(HMAC-SM3(secret, raw body))>`, so receivers must verify the `sm3=` prefix before the
   first `gm` replica starts sending webhooks.
2. Set `security.crypto.provider: gm` (or `-crypto-provider gm` / `AIGATE_CRYPTO_PROVIDER=gm`) on every
   replica and restart. Existing ciphertexts (`enc:v1:`/`enc:v2:` AES) stay readable while new
   writes already use `enc:v3:sm4gcm:`; the startup self-check reports `encryption.provider=gm`
   and warns with `action: run -migrate-encrypt` when residual `enc:v1:`/`enc:v2:` AES
   ciphertexts are found.
3. Run the one-off migration with the same configuration: `aigate -config <file> -migrate-encrypt`
   (or set `AIGATE_CRYPTO_PROVIDER=gm` and provide the master key). It converts plaintext and
   `enc:v1:`/`enc:v2:` AES ciphertexts in all six columns (including
   `oidc_login_states.code_verifier` and `settings.proxy_ca_key`) to `enc:v3:sm4gcm:`, reporting `migrated`/`skipped`/`failed`
   and exiting non-zero when `failed > 0`. The migration is idempotent and can be re-run.
4. Clear the old tokenvault entries under `aigate:pii:*` in Redis (or wait for their TTL;
   in-process entries without Redis are cleared by a restart) so no old-algorithm artifacts remain.
5. Confirm every replica's startup self-check has no `legacy_v1` or `unknown_key` warnings
   (`secret_rows` counts for both are 0) and reports `encryption.provider=gm`.

Rolling back to the international algorithms works the same way: first notify webhook receivers
to expect `sha256=` before the first `international` replica sends, then switch every replica back
to `security.crypto.provider: international`, restart, run `aigate -config <file> -migrate-encrypt` to
convert `enc:v3:sm4gcm:` back to `enc:v2:`, and clear old `aigate:pii:*` entries. Switching only
the provider does not require `-previous-master-key`.

## Management assistant

The management assistant (API `/admin/assistant/*`, UI `/ui/assistant`, CLI `aigatectl assistant ...`)
is **off by default** (`enabled=false`). No new required flag or environment variable is introduced:
the existing master key protects its two encrypted columns, and an administrator enables the
feature from the assistant settings page after choosing an enabled `chat` service model (and,
optionally, either a compatible `mode=chat` reviewer model using `openai-completions` or a
`mode=decisions` service model with a single decision protocol). On first enable, a dedicated internal API Key
named `管理助手（自动创建）` is created in the same transaction under the acting administrator; its
plaintext lives only encrypted in `assistant_config.internal_key_enc` and the API exposes only its
prefix/state. Usage of assistant model calls is attributed to that key and its owner's quota, so
exhausting the owner's quota or disabling the owner makes the assistant unavailable; key rotation,
deletion or disabling on the ordinary keys page makes the config `ready=false` until it is re-saved
or explicitly rebuilt (`rebuild_internal_key=true`, which also takes ownership). Model calls run
in-process through the data plane (guardrails, context policy, quota/rate limits, routing cache,
usage ledger, webhooks) but are excluded from the outer request-log/callback/metrics middleware.

**Schema and migration.** The assistant adds six tables (`assistant_config`, `assistant_sessions`,
`assistant_runs`, `assistant_session_events`, `assistant_run_events`, `assistant_approvals`).
SQLite creates them through AutoMigrate at startup. On MySQL they are **not** auto-migrated:
existing instances must stop the old binary (or accept that old replicas ignore the tables) and run

```bash
mysql -u... -p dbname < sql/20261228-admin-assistant.sql
```

before starting a binary that serves the assistant. That script uses plain `CREATE TABLE` and is
**non-idempotent**: run it once; a second run fails with "table already exists" (fresh installs
only import `sql/init.sql`, which already contains all six tables).

**Rolling upgrade and rollback.** The old binary has no `/admin/assistant/*` routes and never reads
or writes the new tables, so the script may be applied before the rollout; requests to assistant
routes on old replicas return 404. Upgrade all replicas (or route assistant traffic only to upgraded
replicas) before enabling the feature: while assistant traffic is served by a mixed pool, old
replicas still return 404 and do not participate in the in-process runtime. To roll back, first set
`enabled=false` on a new replica (stops new runs; in-flight runs are cancelled by graceful shutdown),
then roll the binary back; **keep the six new tables** — the old binary tolerates them and they
preserve audit/approval history. Dropping them requires stopping all assistant writers and loses
session/approval history; it is neither required nor recommended. Pending approvals left behind by a
rollback remain pending in the database until an upgraded binary runs the assistant
cleanup/recovery path; the old binary never touches them. Neither the old nor the upgraded
binary executes them automatically: approved-but-unclaimed approvals are aborted on recovery,
never executed.

**Realtime models in mixed-version rolling upgrades.** The two realtime protocols
(`openai-realtime`, `gemini-live`) are stored in the existing `ai_model.protocol_type` JSON column;
no schema migration is needed. An old binary does not know them: reading such a row silently
produces an empty protocol set, and writing it back through the normal create/update path fills in
the default `openai-completions` protocol, silently downgrading the realtime row. During a rolling
upgrade, do not edit provider models containing realtime protocols on old replicas; upgrade all
replicas first (or route realtime traffic and admin model edits only to upgraded replicas), and
verify the protocol set after the rollout. The same applies to a rollback with realtime rows present.

**Master key rotation.** The rotation, `-migrate-encrypt` and the startup security self-check now
cover all six columns, including `assistant_config.internal_key_enc`,
`assistant_approvals.arguments_enc`, `oidc_login_states.code_verifier` and
`settings.proxy_ca_key`. During the dual-key window both the old and new ciphertexts
remain readable, including the PKCE verifier, the assistant's internal key,
sealed pending approval arguments and the proxy CA private key. If these columns are `unrecoverable`
after removing the previous key, the assistant config reports `ready=false` (re-save it to rebuild
the internal key), an approval whose sealed arguments cannot be decrypted cannot be executed
(deny or let it expire), and an unrecoverable `settings.proxy_ca_key` makes proxy startup refuse
until the sealing key is restored or the CA rows are cleared and a new CA is redistributed. Clear
old tokenvault entries before removing `-previous-master-key` as usual.

**Reverse proxy and SSE timeouts.** The assistant event stream
(`GET /admin/assistant/sessions/{id}/stream`) is a long-lived `text/event-stream` response. It sends
`Cache-Control: no-cache, no-store` and `X-Accel-Buffering: no`, and a `: keepalive` comment every
15 seconds. For proxies (nginx, load balancers) disable response buffering for this path and set the
read timeout **longer than the approval timeout** (`approval_timeout_seconds`, default 600s) and,
because a run may last up to 30 minutes, preferably longer than the run duration; do not retry or
buffer POST requests to `/admin/assistant/*`, and ensure idle keepalive timeouts exceed 15 seconds.
Do not rewrite or compress the SSE body. **Session affinity is required:** live SSE fan-out is
process-local (events are persisted for reconnect replay, but live chunks and approval cards are
pushed only to subscribers on the replica running the run, and `secret_once` is never persisted).
Configure sticky routing for `/admin/assistant/*` so each conversation's messages, stream,
decisions and cancellation stay on one replica (for example a cookie- or session-id-based affinity
policy); without it, reconnecting can replay persisted events but live delivery and one-time
secrets are lost.

**Reverse proxy and realtime WebSocket sessions.** `GET /v1/realtime`, `GET /realtime` and
`GET /ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent` are WebSocket
upgrades; the proxy must forward `Upgrade` and `Connection` (nginx: `proxy_set_header Upgrade
$http_upgrade; proxy_set_header Connection "upgrade";`, plus `proxy_http_version 1.1`), must not
buffer, retry or compress the upgraded connection, and must allow the `101 Switching Protocols`
response. Sessions have no gateway-enforced maximum duration or WebSocket business heartbeat:
configure a **reasonable idle timeout** as the operational backstop for idle long-lived sessions
(for example `proxy_read_timeout` / `proxy_send_timeout` sized to the longest expected silence,
not a short HTTP default). That timeout is the follow-up for long-session idle occupancy; there is
no new gateway flag or environment variable for it. Quota reservations and concurrency leases keep
their existing heartbeats and are released when the session ends.

## Docker

The repository ships a multi-stage `Dockerfile`: it builds a static binary
(CGO disabled; SQLite uses a pure-Go driver) and copies it into a minimal
`alpine` runtime that runs as a non-root user (UID/GID 65532).

```bash
docker build -t aigate .
```

Release images are tagged `0.4.0` (`ghcr.io/tencentcloud/aigate:0.4.0`).

Run it with SQLite (the default). The default DSN is `/data/aigate.db`, and the
image pre-creates `/data` as a writable volume for the non-root user, so mount a
host directory there to persist data:

```bash
docker run -d --name aigate \
  -p 8080:8080 \
  -v "$PWD/gateway-data:/data" \
  -e AIGATE_MASTER_KEY='<64-hex-or-base64-key>' \
  aigate
```

`AIGATE_MASTER_KEY` is required: without it the container exits at startup with
`master key is required unless -dev is set...` (do not add `-dev` to a production
container). On the first start with no admin, the gateway generates an admin token
and prints it **once** to stdout — read it with `docker logs aigate`; set
`AIGATE_INIT_ADMIN_TOKEN` to choose your own token instead.

Notes:

- **Port** — the image exposes `8080`; publish it as needed (`-p 8080:8080`).
- **Data directory** — SQLite defaults to the container working directory path
  `/data/aigate.db`. Mount a volume at `/data` to keep the database across
  restarts; without a mount, a container restart loses all data.
- **Master key** — `-e AIGATE_MASTER_KEY=…` is required; see "Secret encryption".
- **Admin token** — `AIGATE_INIT_ADMIN_TOKEN` is optional. When empty, the first
  start generates a token and prints it once (see above); only its hash is stored.
- **Health check** — the image declares a `HEALTHCHECK` that calls
  `GET /healthz` (via `wget`) every 30s, with a 3s timeout and a 5s start
  period. `docker ps` shows `healthy`/`unhealthy`; a healthy response is
  `{"status":"ok"}`.
- **MySQL** — override the command to point at an external database:
  `docker run ... aigate -db-type mysql -db-dsn '<DSN>' -master-key '<key>'`.

**Docker Compose.** The repository's `docker-compose.yml` runs
`ghcr.io/tencentcloud/aigate:0.4.0` and reads `AIGATE_MASTER_KEY` from the
environment; `docker compose up` fails with an error when it is unset. It does
not pass `-dev`, and `AIGATE_INIT_ADMIN_TOKEN` has no default: when empty, the
first start generates an admin token and prints it once to the container logs
(`docker compose logs aigate`).

## Upstream SSRF policy

Outbound requests to upstream model endpoints and to webhook receivers
pass through SSRF protection on three points: URL validation before the request,
address validation at dial time (re-resolving DNS), and validation of every
redirect target.

The Langfuse log-callback egress is outside this policy: its target is set by the
operator-configured `host`, it uses the standard-library HTTP client instead of the
SSRF dialer, and `-allow-private-upstreams` does not apply to it.

Two tiers of addresses are denied:

1. **Permanently denied** — rejected regardless of configuration, because
   allowing them has no legitimate use. This covers cloud metadata endpoints
   (`169.254.169.254`, `100.100.100.200`, `fd00:ec2::254`), link-local
   (`169.254.0.0/16`, `fe80::/10`), unspecified (`0.0.0.0`, `::`),
   multicast/broadcast, `0.0.0.0/8`, `192.0.0.0/24`, `240.0.0.0/4`, and the
   TEST-NET ranges (`192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`).
2. **Private/loopback tier** — denied by default. Allowed only when
   `-allow-private-upstreams=true` (or `AIGATE_ALLOW_PRIVATE_UPSTREAMS=true`) is
   set explicitly, or when the process runs with `-dev`, which supplies `true` as
   the default for this switch. This covers loopback (`127.0.0.0/8`, `::1`),
   RFC1918 (`10/8`, `172.16/12`, `192.168/16`), CGNAT
   (`100.64.0.0/10`), `198.18.0.0/15`, ULA (`fc00::/7`), and `2001:db8::/32`.

In production (no `-dev`) private and loopback upstreams are blocked unless you
opt in explicitly. The startup security self-check reports the effective value and
whether it came from the flag, the environment variable, or the mode default. To
allow a local Ollama/vLLM instance, a self-hosted model service on a private
network, or a local API proxy:

```bash
bin/aigate ... -allow-private-upstreams=true
# or
AIGATE_ALLOW_PRIVATE_UPSTREAMS=true bin/aigate ...
```

For local development you can relax both this default and the master-key
requirement at once with `-dev`. Without the opt-in, an upstream that resolves to
a private or loopback address is rejected with a `target address not allowed`
error. The switch only controls this tier; the permanently denied set (including
cloud metadata addresses) stays blocked in every configuration. The same policy
applies to webhook delivery (and SMTP), so a webhook receiver on a private network
is governed by the same switch.

**OpenAPI MCP servers use the same tier.** For non-built-in rows, a `http(s)://` `spec_path` and
the `base_url` of an `openapi` server both go through this policy; loopback is private too, so
calling a local OpenAPI service such as `http://127.0.0.1:8080` needs the explicit opt-in (or
`-dev`), with no per-server bypass. The built-in `aigate` row (`source=builtin`) makes no outbound
request: its spec is embedded in the binary and its calls dispatch in process, so it needs neither
`-mcp-openapi-spec-root` nor `-allow-private-upstreams`. Note that `-allow-private-upstreams` is a
**process-wide** switch: enabling
it for one local OpenAPI service simultaneously widens the outbound surface of webhook delivery,
SMTP and model upstreams for the whole process. The permanently denied set is unchanged.

Environment proxies (`HTTP_PROXY` / `HTTPS_PROXY`) are **not** honored for
upstream requests: with a proxy, the dial-time check would validate the proxy
address instead of the real target, which conflicts with the always-on SSRF
chain. Terminate egress through a transparent proxy or a dedicated NAT instead.

## Agent HTTPS forward proxy

The gateway can optionally start an independent HTTPS forward-proxy listener so employee-owned agent
tools can connect through `HTTPS_PROXY`: the gateway terminates TLS for `inspect` allowlisted hosts,
runs request-side guardrails and writes request-log audit records. The full client setup, CA
distribution and host-rule examples are in [docs/agent-proxy.zh-CN.md](agent-proxy.zh-CN.md); the
management API contract is in the API reference and [openapi.yaml](openapi.yaml). The proxy is off by
default: an empty `-proxy-addr` starts no listener, generates no CA, reads no proxy configuration and
does not change the startup or behaviour of the admin plane, data plane or WebUI.

**Configuration and startup.** Set `-proxy-addr` (or `AIGATE_PROXY_ADDR`, YAML `server.proxy-addr`) to a
listen address to enable it, for example `-proxy-addr 10.0.0.10:18080`; empty disables it. The proxy
listener is an independent `http.Server` that accepts only proxy semantics (`CONNECT host:443`),
registers no `/v1/*`, `/admin/*` or `/ui/*` routes and is not wrapped by the main request-log, callback
or metrics middleware; a proxy listener failure fails startup just like a main listener failure.
Startup logs `agent proxy listening` with `addr`. **Bind the proxy port to a trusted internal address
only; never expose it publicly.** The proxy URL is plain `http://`, so the Basic credential (an
`sk-ag-` key) crosses the internal hop in plaintext; issue dedicated, separately revocable keys for
proxy use.

**CA generation and startup failure.** Only when `-proxy-addr` is non-empty, startup ensures the root
CA exists: if absent it generates an ECDSA P-256 self-signed root CA (10-year validity), stores the
public certificate in `settings.proxy_ca_cert` and the PKCS#8 private key sealed by `internal/crypto`
in `settings.proxy_ca_key` (under `-dev` without a master key it is stored in plaintext with the
existing warning), and if present it decrypts and loads it; concurrent first starts create one CA via
a conditional update. **If existing CA material fails to decrypt or parse, startup is refused with an
explicit error and the CA is never silently regenerated** (that would invalidate every distributed
CA); restore the original master key, or after deciding to replace the CA and redistribute it, clear
the corrupt CA rows and restart. `GET /admin/proxy/ca` returns only the public CA certificate PEM (409
`proxy is not enabled` while `proxy-addr` is empty or the CA has not been generated); the private key
has no export channel. The CA private key column participates in `-migrate-encrypt`, online
master-key rotation and the startup security self-check like the other sealed columns. There is no
CA rotation or revocation (CRL/OCSP) in this release, so changing the CA requires redistributing it.

**Outbound and security.** Proxy forwarding and tunnel dialing reuse the upstream SSRF protection
(URL validation plus re-resolution at dial time, permanent-deny rules always enforced; no redirect
following and no environment proxy); private/loopback targets are denied by default and require an
explicit `-allow-private-upstreams` to proxy to them. Host rules live in `settings.proxy_hosts` and
are read from the database on every `CONNECT`, so changes take effect immediately; an empty or
unparseable list denies everything and never fails open. The proxy management endpoints
`GET/PUT /admin/proxy/config` and `GET /admin/proxy/ca` are admin-only; `PUT` validates host rules
strictly and records an admin audit log entry. See [docs/agent-proxy.zh-CN.md](agent-proxy.zh-CN.md)
for CA distribution and `HTTPS_PROXY` examples.

## Operations

### Start-up and graceful shutdown

On `SIGINT`/`SIGTERM` the gateway stops accepting new requests, waits up to
10 seconds for in-flight requests to finish, then drains in this order:
`srv.Shutdown` → agent proxy listener (when enabled) → MCP gateway → Agent audit writer
→ request-log writer → callback Dispatcher
→ alert and FinOps evaluators → notification service → guardrail → usage outbox worker →
webhook event queue. All stages share the same 10-second budget, so undrained events are
lost when it runs out. The `stopped` log line reports four counters: `webhook_dropped`,
`request_log_dropped`, `callback_dropped` and `mcp_dropped` (the callback counter covers
`Submit`-side drops only). There is no usage counter: usage accounting is synchronous and
either commits before a success terminal or fails the request (see "Durable usage accounting
and quota reservation"). Derived daily aggregates are projected asynchronously through the
outbox, and webhook delivery is best-effort with retries. The proxy listener shares the
same 10-second budget; a close hook terminates in-flight `CONNECT` tunnel and `inspect`
connections without extra drain, and the stage is skipped when the proxy is disabled.

### Startup security self-check

After the bootstrap admin is ready and before the HTTP listener starts, the
gateway logs a structured startup self-check report. It never blocks startup and
never prints key material or tokens. Each finding is one structured slog line
`security self-check` with `check`, `warn` and the fields below; a final
`security self-check complete` line reports the `warnings` count.

| `check` | Fields | Warns when |
|---------|--------|------------|
| `mode` | `dev` | — (reports whether `-dev` is active) |
| `encryption` | `enabled`, `provider`, `key_id`, `previous_key_id` (plus `rotation`: `on-startup` while a previous key is configured) | encryption is disabled (`key_id` / `previous_key_id` are empty when not configured) |
| `ssrf` | `allow_private_upstreams`, `source` (`flag` / `env` / `config` / `default`) | private/loopback upstreams are allowed |
| `admin_bootstrap` | `outcome` (`existing` / `configured` / `generated`; plus `token`: `printed once` when `generated`) | — (`generated` means the token was printed once at startup) |
| `secret_rows` | `table`, `column`, `plaintext`, `current_key`, `legacy_v1`, `unknown_key` (one line per column; plus `action`: `run -migrate-encrypt` when plaintext rows exist, or when in `gm` mode `legacy_v1`/`unknown_key` rows exist) | any plaintext, legacy `enc:v1:`, or `unknown_key` row (any ciphertext not sealed by the current key and current algorithm target, including old-key rows during a rotation window, residual `enc:v2:` AES rows under `gm`, and cross-algorithm ciphertexts); or ciphertext rows while encryption is disabled; a failed scan is one line with `error` |
| `risky_flags` | `metrics_public` | `-metrics-public=true` |

The six scanned columns are `credentials.secrets_json`, `webhooks.secret`,
`assistant_config.internal_key_enc`, `assistant_approvals.arguments_enc`,
`oidc_login_states.code_verifier` and `settings.proxy_ca_key`. The `encryption`
`provider` field reports the current `crypto-provider`; `key_id`/`previous_key_id` are the master
key's fingerprint for the provider's algorithm (first 8 bytes of SHA-256 as hex under
`international`, of SM3 as hex under `gm`). Plaintext rows in production are only warned about
and do not block startup: run `-migrate-encrypt` or re-save the configuration to encrypt them.
`legacy_v1` rows remain readable while the key that sealed them is configured (current or
previous); the dual-key rotation rewrites them to the current master key and current algorithm
target (`enc:v2:` under `international`, `enc:v3:sm4gcm:` under `gm`). `unknown_key` counts every
ciphertext not sealed by the current key and current algorithm target: old-key rows in a rotation
window are included and will be rewritten by the background rotation; residual `enc:v2:` AES
ciphertexts under `gm` are also counted as `unknown_key`, so in `gm` mode any `legacy_v1` or
`unknown_key` rows add `action: run -migrate-encrypt`. Only a truly unknown key-id, unknown
algorithm or corrupt ciphertext cannot be decrypted and needs the sealing key restored or that
configuration re-entered. The self-check runs before the background rotation starts, so those
rows warn on that startup. A failed scan is reported as one warning and does not block startup.

### Logging

Logs are structured and go to stderr via `internal/logger` (currently backed by the
standard library `log/slog`; level, format and output destination are configurable as
described under "Log output and deployment shapes"). Startup logs the listen
address, DB type, timezone, and the startup security self-check report (which
includes the SSRF setting and an encryption-disabled warning); the `stopped` line
logs all four dropped counters. Request-path failures (model resolution, upstream
errors, accounting write failures) and webhook delivery failures are logged with the
relevant identifiers.

### Log output and deployment shapes

Process logs are emitted through the `internal/logger` wrapper (currently backed by the
standard library `log/slog`). Defaults are `logging.level: info`, `logging.format: text`,
`logging.console: true` (stderr) and an empty `logging.file`; with no logging option set, the output
destination and level stay as before (stderr, `info` level). `logging.add-source` defaults to
`true` and adds the caller `source` to every line (`source=file:line` in text,
`source.function/file/line` in JSON); it slightly enlarges each line, so set it to `false`
if you do not need it. `logging.level: debug` enables the 31 `Debug` call sites in production
code and can noticeably increase log volume — use it briefly for troubleshooting only.

- **Kubernetes pods**: keep the default stderr (`logging.console: true`, empty `logging.file`) and
  write no files into the container; `logging.format: json` is recommended for log collectors and
  `kubectl logs`. If you do need a file inside the container, also set `logging.console: false`,
  otherwise logs go to both stderr and the file.
- **Single binary / systemd**: set `logging.file` (an absolute path such as
  `/var/log/aigate/aigate.log` is recommended) to enable built-in size-based rotation. Disk
  usage is capped at roughly `(logging.max-backups + 1) × logging.max-size-mb` (about 400 MiB by
  default); set `logging.console: false` for file-only output. Alternatively leave `logging.file` empty
  and keep the default stderr for journald to collect.
- **Built-in rotation vs. external logrotate**: `logging.max-size-mb` defaults to `100`; built-in
  rotation renames backups to `<logging.file>.1`..`<logging.file>.N` (`logging.max-backups: 0` discards them
  on rotation), and `logging.max-age-days > 0` prunes backups older than that many days by mtime at
  startup and after every rotation. `logging.max-size-mb: 0` disables built-in rotation (the file
  grows without bound) and hands it to an external logrotate; **the same file must not be
  handled by both built-in rotation and external logrotate at once**, and with built-in
  rotation disabled `logging.max-backups` and `logging.max-age-days` have no effect. Only one process
  may write a given `logging.file`; sharing across instances is not supported.

### First-boot admin token

When no admin exists and `-init-admin-token` is empty, the gateway generates a
token and prints it to stdout **once**, prefixed with
`initial admin token (shown once):`. Only the hash is stored, so a lost token
cannot be recovered — issue a new one from the admin API instead. Restarting
the gateway does not recreate or reprint the admin.

### Request limits

Admin and user-plane request bodies are limited to 1 MiB; data-plane `/v1/*`
requests default to 200 MiB (`-max-request-body-mb`, 1–1024). The HTTP server uses
a 10-second header read timeout; upstream calls use a 5-minute timeout;
decision-model calls use 2 minutes, and streaming `/v1/messages` and `/v1/responses`
requests (and Gemini streaming) may run up to 30 minutes.

### Health check

`GET /healthz` returns `{"status":"ok"}` and requires no authentication; use it
for liveness probes. The Docker image uses it as its `HEALTHCHECK`.

### Webhook delivery

Webhook subscriptions live under `/admin/webhooks`; each delivery is attempted
at most **3 times** (waiting 1s and 5s between attempts) with a 10-second
timeout per attempt, and the outcome is recorded as `success` or `failed`. See
the API reference's "Webhook event delivery" appendix for the envelope, headers,
and signature.

To debug deliveries, use the queryable delivery records:

```bash
# Inspect recent deliveries for a subscription (paginated, newest first).
curl -sS "http://127.0.0.1:8080/admin/webhooks/1/deliveries?page=1&page_size=50" \
  -H "Authorization: Bearer <ADMIN_TOKEN>"
```

Each record carries `status`, `attempts`, `last_status`, and `last_error`; an
unreachable receiver has `last_status` 0 and the transport error in `last_error`,
while a receiver returning an error reports `last_status` 5xx. Because delivery is
asynchronous, a receiver that is slow or unavailable cannot affect the data
plane: when the event queue (`-webhook-buffer`) is full, events are dropped and
counted rather than blocking.

> **Delivery-record retention.** `webhook_deliveries` rows are pruned by
> `-webhook-delivery-retention-days` (default `7`; `0` keeps them forever): the
> dispatcher prunes expired rows at startup and then hourly. Set it to `0` to keep
> the history indefinitely and archive or delete old rows yourself.

## Building and testing

```bash
make build      # build bin/aigate
make test       # unit tests
make vet        # go vet
make test-e2e       # end-to-end smoke test on SQLite (no external service needed)
make test-e2e-mysql # the same suite on MySQL (starts a mysql:8.0 container; requires Docker)
```

Building from source requires **Go 1.27+** (`go.mod` declares `go 1.27.0`). `make build`
also builds the embedded WebUI first, so it additionally requires Node.js and pnpm (the
Dockerfile uses `node:22-alpine` and pins `pnpm@10.4.1`).

`make test-e2e` builds both binaries and drives them with a mock upstream against a
throwaway SQLite database (created by the gateway via `AutoMigrate`, deleted after the run).
`make test-e2e-mysql` starts a disposable `mysql:8.0` container (Docker required; the host
`mysql` client is optional because the script falls back to `docker exec`), resets the
dedicated `aigate_e2e` database, imports `sql/init.sql`, and runs the same suite; set
`AIGATE_E2E_MYSQL_USE_EXISTING=1` to reuse an already running MySQL service instead. See
`test/e2e/README.md` for prerequisites and environment overrides.

## Upgrading to 0.4.0 and rotating the master key

This section covers only the 0.4.0 defaults, ciphertext format and master-key
switching. It does not replace the schema work: 0.4.0 MySQL schema migrations still
follow the 0.4.0 Breaking section of `CHANGELOG.md` and the MySQL sections below
(including the `protocol_type` JSON-array change, which has no compatibility with
legacy bare-string rows — rebuild from the updated `sql/init.sql` when upgrading).
SQLite picks up schema changes through AutoMigrate at startup.

**0.3.0 and 0.4.0 replicas must not run at the same time**: 0.3.0
only recognises `enc:v1:` and treats an `enc:v2:` value as plaintext, so it would
forward the ciphertext itself as a credential. Replace every replica in one step.

Existing deployments upgrading to 0.4.0 must either:

- configure a master key (`-master-key` or `AIGATE_MASTER_KEY`; reuse the key the
  0.3.0 deployment used if it had one, otherwise set one now), or
- pass `-dev` (development only; never for a production deployment).

A deployment that relies on private/loopback upstreams must also set
`-allow-private-upstreams=true` (or `AIGATE_ALLOW_PRIVATE_UPSTREAMS=true`), because
the production default is now `false`.

### Upgrade from 0.3.0 to 0.4.0 (keeping the master key)

1. Stop all 0.3.0 replicas.
2. On MySQL, run the schema migrations required by 0.4.0 — in particular
   `sql/20261223-remove-routing-scope.sql`, `sql/20261225-user-access-token.sql`,
   `sql/20261225-quota-unit.sql`, `sql/20261226-quota-accounting.sql` and
   `sql/20261227-finops.sql` and `sql/20261228-daily-usage-group-key.sql` (rebuilds
   `daily_usage_summaries.uk_daily_usage` as the 6-column key including `group_id`),
   plus any other script required by the `CHANGELOG.md`
   0.4.0 notes and the MySQL sections below — and rebuild from the updated
   `sql/init.sql` for the `protocol_type` JSON-array change. SQLite uses
   AutoMigrate at startup. (The management assistant is an Unreleased feature, not part of
   0.4.0; existing MySQL instances that enable it additionally need
   `sql/20261228-admin-assistant.sql` — see "Management assistant".) If also upgrading to a subsequent build with
   the Agent identification changes, existing MySQL instances must additionally run
   `sql/20261229-agent-identification.sql` first (see "Agent identification and icon schema upgrade
   (MySQL only)" below). If upgrading to a build that includes workdir usage statistics, existing
   MySQL instances must additionally run `sql/20261230-agent-workdir.sql` first (see "Agent workdir
   schema upgrade (MySQL only)" below).
3. Start 0.4.0 on all replicas with the same master key the 0.3.0 deployment used,
   or set a master key now if it had none (no previous key is needed in this step).
4. Confirm the startup self-check reports encryption enabled with the expected
   `provider` and `key_id`, and that its warnings match your intent; then verify requests work.

Existing `enc:v1:` rows stay readable (any row that is updated is re-encrypted as
`enc:v2:`, and the dual-key rotation rewrites the rest). Plaintext rows are only
warned about; encrypt them with `-migrate-encrypt`.

### Rotate the master key (online)

Every replica must run 0.4.0, and the key ring must switch on all replicas together.

1. On every replica, set the new key as `-master-key` and the old key as
   `-previous-master-key` (or `AIGATE_MASTER_KEY` / `AIGATE_PREVIOUS_MASTER_KEY`),
   then restart all replicas together. **The key ring must switch on all replicas
   together**: a replica still on the old ring alone (`current=A`, no previous
   key) cannot decrypt rows already re-sealed under the new key B. Take all
   old-ring replicas out of service before any new-ring replica starts serving
   requests; never roll the key-ring change replica by replica. Do not configure
   the previous key on only some replicas.
2. The gateway starts background rotation of `credentials.secrets_json`,
   `webhooks.secret`, `assistant_config.internal_key_enc`,
   `assistant_approvals.arguments_enc`, `oidc_login_states.code_verifier` and
   `settings.proxy_ca_key`; concurrent replicas are safe
   because updates are conditional. On every replica wait for
   `master key rotation finished: remove -previous-master-key only after clearing old tokenvault entries (see docs/deploy)`.
   `migrated` and `skipped` are normal. If `unrecoverable > 0`, those rows are
   logged and skipped permanently: restore the key that can decrypt them or
   re-enter that credential, webhook secret or SMTP password (re-save the assistant
   config to rebuild its internal key; deny or cancel an approval with undecryptable
   sealed arguments), then restart the replica so rotation runs again (it is
   idempotent). `failed` rows and scan errors retry every minute automatically.
3. Clear tokenvault entries sealed with the old key (Redis keys under the
   `aigate:pii:` prefix) in a maintenance window, or confirm they have expired.
   In-process (no Redis) entries are cleared by restarting the gateway.
4. Only after that, remove `-previous-master-key` from every replica and restart.

Removing the previous key while old tokenvault entries still exist makes those
entries undecryptable: a scope's `Snapshot` fails if any entry in it cannot be
decrypted, so restoration degrades to masking for that entire scope — including
current-key tokens newly written in that scope — until the old entries are
cleaned up. New writes still succeed. `-previous-master-key` requires `-master-key`,
uses the same format, and must differ from it; an invalid or identical key refuses
startup. Rotating again uses the same procedure.

## Historical: upgrading from 0.1.0 to 0.2.0 (0.2.x only; 0.3.0 is fresh-install only)

MySQL deployments do **not** auto-migrate; SQLite deployments pick everything up from
AutoMigrate at startup. On MySQL, run the scripts below **in this order** before
starting the new binary. A fresh install only needs `sql/init.sql`. The first four
are not idempotent — a second run fails with `Duplicate column name`, which is
deliberate. **The last two are exceptions**: `sql/20261214-guardrails.sql` and
`sql/20261214-mcp-gateway.sql` contain only `CREATE TABLE IF NOT EXISTS` and can be
re-run.

```bash
mysql -u... -p dbname < sql/20261123-cost-billing.sql         # billing_mode + prices/rates
mysql -u... -p dbname < sql/20261124-auto-routing.sql         # model routers + auto routing
mysql -u... -p dbname < sql/20261124-model-capabilities.sql   # context_window, max_output_tokens, supports_image, effort_levels
mysql -u... -p dbname < sql/20261130-model-compat-options.sql # compat_options (backfilled to '{}')
mysql -u... -p dbname < sql/20261214-guardrails.sql          # guardrail tables: guardrails / guardrail_bindings / guardrail_runs
mysql -u... -p dbname < sql/20261214-mcp-gateway.sql         # MCP tables: mcp_servers / api_key_mcp_servers / mcp_tool_calls
```

All six only add columns/tables and backfill newly added columns (plus migrate an enabled
legacy auto-router config into one `model_routers` row when present); they delete no existing
data and can run online, though the column additions may lock tables briefly. Existing models
keep their previous behaviour until someone sets the new fields. The `response_states` table
for stateful Responses calls is created by
AutoMigrate on SQLite and is part of `sql/init.sql` for MySQL — run that script first if
the instance predates it. MCP routes are always registered with no separate switch; a fresh
install idempotently registers the built-in `aigate` server at startup, so the server list always
contains at least that row, and other servers appear only after you register them.

**Run the `sql/20261214-mcp-gateway.sql` script on every upgrade.** Existing key-management
endpoints read `api_key_mcp_servers` on this version: `BuildKeyResponse` / `ListKeyResponses`
call `ListMCPServers` and credential deletion calls `CountMCPCredentialRefs`. On a MySQL
instance where `sql/20261214-mcp-gateway.sql` has not been applied, those pre-existing key
CRUD/list and credential-delete requests fail with 500. The upgrade must apply all six
scripts before starting the new binary.

The data-plane body limit is a flag rather than a schema change: `-max-request-body-mb`
defaults to 200 and applies to `/v1/*` only.

### Rate-limiting schema upgrade (pre-0.3.0 only)

`api_key_model_rate_limits` and the rate-limit columns ship in **0.3.0** (`sql/init.sql`
creates 26 tables including them). `sql/20261216-rate-limit.sql`
applies only to MySQL instances created before 0.3.0 (pre-0.3.0 / 20261216); do not run it
on a 0.3.0 schema. **0.3.0 is fresh-install only** from 0.2.x — import `sql/init.sql`.

> Historical note: at the time of this script the model schema was `provider_models` /
> `service_models`. On the current (merged `ai_model`) release the only supported install
> path is a fresh `sql/init.sql` (0.3.0 fresh-install policy); the script below is kept for
> its historical upgrade window only.

```bash
mysql -u... -p dbname < sql/20261216-rate-limit.sql     # (historical, pre-0.3.0) api_keys / provider_models rpm_limit + tpm_limit, api_key_model_rate_limits
```

It is an **upgrade-only, non-idempotent** script (`ALTER TABLE ... ADD COLUMN` plus
`CREATE TABLE`); a second run fails with `Duplicate column name`, which is deliberate.
SQLite picks up the columns and the new table from AutoMigrate. The script only adds
columns/tables and rewrites no existing rows, so with no limits configured (all `0` =
unlimited) data-plane behaviour is unchanged.

### Auto service model schema upgrade (MySQL only; pre-0.3.0 model schema)

> Historical note: this script targets the pre-0.3.0 model schema, whose model tables were
> `provider_models` and `service_models` / `service_model_targets`. The 0.3.0 release
> merges them into `ai_model` + `ai_model_targets`; import the current `sql/init.sql` on a
> fresh database instead of running these incremental scripts.

The auto-created service model feature adds `service_models.auto_key` (`CHAR(64) NULL` with
unique key `uk_service_models_auto_key`), `service_model_targets.auto_created` (`TINYINT(1)
NOT NULL DEFAULT 0`), and `settings.auto_service_model_backfill_v1` (`TINYINT(1) NOT NULL
DEFAULT 0`). On MySQL, apply the new incremental script once before starting the new binary:

```bash
mysql -u... -p dbname < sql/20261216-auto-service-model.sql # auto_key + uk_service_models_auto_key, target auto_created, backfill marker
```

This is the upgrade script for a MySQL instance created from a pre-0.3.0 `sql/init.sql`
**before** these columns existed. Fresh installs from the updated `sql/init.sql` already
contain all three columns and must not run it. It is upgrade-only and non-idempotent
(`ALTER TABLE ... ADD COLUMN` and a new unique index); a second run fails with
`Duplicate column name`, deliberately. SQLite picks the columns up from AutoMigrate at
startup. The script only adds columns/indexes and rewrites no existing rows, so existing
routing behaviour is unchanged until the new binary backfills: on first start, the
one-time backfill (`settings.auto_service_model_backfill_v1`) creates one service model per
existing `(provider, model_id)` group, attaches `auto_created=true` edges, skips name clashes
with a warning, and marks the backfill done.

### Usage dashboard and agent schema upgrade (MySQL only)

The usage dashboard feature adds `llm_usage_logs.endpoint` and five daily aggregate tables
(`daily_usage_models`, `daily_usage_keys`, `daily_usage_users`, `daily_usage_groups`,
`daily_usage_errors`) with their indexes. **On MySQL, run `sql/20261222-usage-dashboard.sql`
before upgrading the binary**:

```bash
mysql -u... -p dbname < sql/20261222-usage-dashboard.sql # endpoint column + five daily aggregate tables
```

The usage agent dimension adds `llm_usage_logs.agent` and the `daily_usage_agents` daily
aggregate table. **On MySQL, run `sql/20261222-usage-agent.sql` after the dashboard script
and before upgrading the binary** (it places `agent` after `endpoint`):

```bash
mysql -u... -p dbname < sql/20261222-usage-agent.sql # agent column + daily_usage_agents table
```

The `ALTER TABLE` parts of both scripts are upgrade-only and non-idempotent (a second run
fails with `Duplicate column name`, deliberately); the `CREATE TABLE IF NOT EXISTS` parts
are safe to re-run. SQLite picks up the new columns and tables from AutoMigrate at
startup. The old binary tolerates the added columns (they have defaults). Existing
historical usage is not backfilled into the new tables; queries spanning the upgrade date
use `coverage_start` to indicate partial coverage.

### Admin audit log schema upgrade (MySQL only)

The admin operation audit log feature adds the `admin_audit_logs` table (append-only rows
for `/admin/*` write requests). **On MySQL, run `sql/20261222-admin-audit-log.sql` before
upgrading the binary**:

```bash
mysql -u... -p dbname < sql/20261222-admin-audit-log.sql # admin_audit_logs table
```

The script contains only `CREATE TABLE IF NOT EXISTS` and is safe to re-run; no existing
rows are rewritten. SQLite picks the table up from AutoMigrate at startup.

### Agent gateway schema upgrade (MySQL only)

The A2A Agent gateway adds the `agents`, `api_key_agents` and `agent_calls` tables.
**On MySQL, run `sql/20261223-agent-gateway.sql` before upgrading the binary**:

```bash
mysql -u... -p dbname < sql/20261223-agent-gateway.sql # agents, api_key_agents, agent_calls tables
```

The script contains only `CREATE TABLE IF NOT EXISTS` and is safe to re-run; no existing
rows are rewritten. SQLite picks the tables up from AutoMigrate at startup, and the old
binary ignores them.

### Group hierarchy schema upgrade (MySQL only)

Group hierarchy adds `user_groups.parent_group_id` (`0` = root group) and the ordinary index
`idx_user_groups_parent_group_id` on that column. **On MySQL, run
`sql/20261224-group-hierarchy.sql` before upgrading the binary**:

```bash
mysql -u... -p dbname < sql/20261224-group-hierarchy.sql # parent_group_id column + idx_user_groups_parent_group_id index
```

The script contains only `ALTER TABLE ... ADD COLUMN` / `ADD KEY` and is not safe to re-run
(a second run fails with `Duplicate column name` / `Duplicate key name`, deliberately).
SQLite picks up the column and index from AutoMigrate at startup, and the old binary ignores
them.

### Active service-model name uniqueness schema upgrade (MySQL only)

Active downstream service models (`model_type='down'` and not soft-deleted) gain a
database-level unique constraint on `name_key`: `ai_model` adds a generated column
`active_name_key` (equal to `name_key` for active `down` rows, `NULL` for `up` and
soft-deleted rows) plus unique index `uk_ai_model_active_name_key`. **On MySQL, run
`sql/20261224-service-model-name-key.sql` before upgrading the binary**:

```bash
mysql -u... -p dbname < sql/20261224-service-model-name-key.sql # active_name_key generated column + unique index
```

Before running it, execute the preflight query in the script header to confirm there are no
active duplicate `down` rows with the same `name_key`. If any exist, keep one, rename or
soft-delete the rest, and migrate their target edges, key bindings, per-key rate limits and
`scope=model` guardrail bindings first. A duplicate makes the single `ALTER TABLE` fail and
roll back as a whole, leaving no half-migrated schema. The script is not safe to re-run (a
second run fails with `Duplicate column name` / `Duplicate key name`, deliberately). SQLite
picks up the generated column and index from AutoMigrate at startup.

### Routing scope, service-model alias, and tiered routing schema upgrades (MySQL only)

This release removes `ai_model_targets.scope` / `scope_id` (and narrows the unique key to
`router_id, upstream_id, deleted_at`), adds `ai_model.aliases` for global downstream-model
aliases, and adds `ai_model_targets.tier` for tiered `decision` routing. **On MySQL, stop the
old binary and run these three scripts in order before starting the new binary**:

```bash
mysql -u... -p dbname < sql/20261223-remove-routing-scope.sql # dedupe edges, drop scope columns, rebuild unique key
mysql -u... -p dbname < sql/20261223-service-model-alias.sql  # ai_model.aliases
mysql -u... -p dbname < sql/20261223-tiered-auto-routing.sql  # ai_model_targets.tier
```

`20261223-remove-routing-scope.sql` first keeps one row per `(router_id, upstream_id, deleted_at)`
group (lowest `priority`, then lowest `id`) and renumbers active `priority` values per router, so
existing duplicate scoped edges do not fail unique-key creation. The data cleanup commits in a
transaction; the schema change is a single atomic `ALTER TABLE`, so a failed rerun cannot leave a
half-migrated schema. None of the three scripts is safe to re-run (a second run fails on
already-missing or already-existing columns/indexes, deliberately).

### Agent context prompt policies schema upgrade (MySQL only)

The agent context prompt policy feature adds the `agent_context_policies` table (one row per
normalized agent name, `''` = global default). **On MySQL, run
`sql/20261224-agent-context-prompts.sql` before upgrading the binary**:

```bash
mysql -u... -p dbname < sql/20261224-agent-context-prompts.sql # agent_context_policies table
```

The script contains only `CREATE TABLE IF NOT EXISTS` and is safe to re-run; no existing
rows are rewritten. SQLite picks the table up from AutoMigrate at startup, and the old binary
ignores it.

### Group admin RBAC schema upgrade (MySQL only)

Department admin RBAC adds the `user_group_admins` table and new columns on `users`
(`allowed_model_ids`) and `user_groups` (`allowed_model_ids`, `allowed_model_ids_cap`,
`member_token_quota_cap`, `shared_token_quota_cap`, `rpm_limit_cap`, `tpm_limit_cap`,
`max_parallel_requests_cap`). **On MySQL, run `sql/20261224-group-admin-rbac.sql` before
upgrading the binary**:

```bash
mysql -u... -p dbname < sql/20261224-group-admin-rbac.sql # user_group_admins + allow-list and cap columns
```

The `ALTER TABLE` parts are upgrade-only and not safe to re-run (a second run fails with
`Duplicate column name`, deliberately); the `CREATE TABLE IF NOT EXISTS` part is safe to
re-run. Existing rows receive implicit type defaults (empty strings for text columns, `0`
for the integer cap columns). SQLite picks up the columns and table from AutoMigrate at
startup, and the old binary ignores them.

### Project admin RBAC schema upgrade (MySQL only)

Project admin RBAC adds the `user_project_admins` table (one row per project-admin binding).
**On MySQL, run `sql/20261225-project-admin-rbac.sql` before upgrading the binary**:

```bash
mysql -u... -p dbname < sql/20261225-project-admin-rbac.sql # user_project_admins table
```

The script contains only `CREATE TABLE IF NOT EXISTS` and is safe to re-run; no existing
rows are rewritten. SQLite picks the table up from AutoMigrate at startup, and the old binary
ignores it.
### Self-service user access token schema upgrade (MySQL only)

Self-service access tokens drop `users.api_token_prefix` and replace the unique
`uk_users_api_token_hash` index with the non-unique `idx_users_api_token_hash` index (users
without a token store an empty hash, which the unique index rejects). **On MySQL, stop the old
binary, run `sql/20261225-user-access-token.sql`, then start the new binary**:

```bash
mysql -u... -p dbname < sql/20261225-user-access-token.sql # drop api_token_prefix, replace uk_users_api_token_hash with idx_users_api_token_hash
```

The `ALTER TABLE` is upgrade-only and not safe to re-run (a second run fails with `Can't DROP
... check that column/key exists`, deliberately). Existing `api_token_hash` values are kept,
so issued tokens stay valid. The old binary expects the dropped column and unique index, so it
must not run against the migrated schema. SQLite picks up the change through AutoMigrate at
startup. Fresh installs from the updated `sql/init.sql` already contain the new schema and
must not run the script.

### User-Agent normalization rules schema upgrade (MySQL only)

User-Agent normalization becomes configurable through `settings.agent_ua_rules`, a
`TEXT NOT NULL DEFAULT ('')` column on `settings` (the empty string means "not yet initialized";
`[]` means an administrator explicitly cleared the rules). **On MySQL, run
`sql/20261225-agent-ua-rules.sql` before starting the new binary**:

```bash
mysql -u... -p dbname < sql/20261225-agent-ua-rules.sql # settings.agent_ua_rules column
```

The `ALTER TABLE` is upgrade-only and not safe to re-run (a second run fails with
`Duplicate column name`, deliberately). Fresh installs from the updated `sql/init.sql` already
contain the column and must not run the script. On the first start after the upgrade the engine
writes the nine initial rules (the old built-in recognition rules) into the empty column; a row
holding `[]` is never re-seeded. SQLite picks up the column from AutoMigrate at startup, and the
old binary ignores it.

### Observed User-Agent samples schema upgrade (MySQL only)

The observed User-Agent list adds the `agent_ua_samples` table (raw `User-Agent` text, request
count, first/last seen time), capped at 2000 distinct strings. **On MySQL, run
`sql/20261225-agent-ua-samples.sql` before starting the new binary**:

```bash
mysql -u... -p dbname < sql/20261225-agent-ua-samples.sql # agent_ua_samples table
```

The script only contains `CREATE TABLE IF NOT EXISTS`, so it is safe to re-run and never rewrites
existing rows. `user_agent` uses the `utf8mb4_bin` collation for byte-exact, case-sensitive
deduplication. Fresh installs from the updated `sql/init.sql` already contain the table and must
not run the script; SQLite picks it up through AutoMigrate at startup. Samples are collected
from requests made after the new binary starts — historical requests are not backfilled.

### Notifications and SMTP schema upgrade (MySQL only)

Notifications and SMTP settings add the `notifications` table and seven `settings` columns
(`smtp_host`, `smtp_port`, `smtp_username`, `smtp_password`, `smtp_from`, `smtp_security`,
`public_base_url`). **On MySQL, run `sql/20261225-notifications.sql` before upgrading the
binary**:

```bash
mysql -u... -p dbname < sql/20261225-notifications.sql # notifications table + settings SMTP columns
```

`CREATE TABLE IF NOT EXISTS` is safe to re-run, but the `ALTER TABLE ... ADD COLUMN` statement
is not (a second run fails with `Duplicate column name`, deliberately). SQLite picks up the table
and columns through AutoMigrate at startup. Fresh installs from the updated `sql/init.sql` already
include them and must not run the script. SMTP configuration has moved to the YAML `email` section
(see "Email notifications (SMTP)"); the 12 `settings` columns dropped by
`sql/20261231-remove-config-columns.sql` include the six SMTP columns and `public_base_url`
(plus the five OIDC columns).

### Agent identification and icon schema upgrade (MySQL only)

Agent identification now supports custom header and system-prompt regex rules alongside custom
Agent icons: `settings` gains the `agent_identify_rules` column (`TEXT NOT NULL DEFAULT ('')`,
placed after `agent_ua_rules`) and a new `agent_profiles` table (`name` primary key,
`icon`, `updated_at`). **Run the SQL script before upgrading the binary — on MySQL, run
`sql/20261229-agent-identification.sql` before starting the new binary**:

```bash
mysql -u... -p dbname < sql/20261229-agent-identification.sql # settings.agent_identify_rules column + agent_profiles table
```

The `CREATE TABLE IF NOT EXISTS` statement is safe to re-run, but the `ALTER TABLE ... ADD COLUMN`
statement is not (a second run fails with `Duplicate column name`, deliberately). SQLite picks up the
column and table through AutoMigrate at startup. Fresh installs from the updated `sql/init.sql` already
include them and must not run the script. The old binary ignores the new column and table (so the
schema can remain in place across rolling upgrades and rollbacks), but the script must still be
applied before starting the new binary.

On startup, if `agent_identify_rules` is still the empty string, the identification engine performs a
one-time compare-and-swap seed/migration write: when legacy `agent_ua_rules` is also empty it writes the
12 default rules (including the Vercel AI SDK `ai-sdk` rule and the preset OpenClaw/Hermes system-prompt rules); when legacy `agent_ua_rules`
is non-empty it parses those rules and inserts the two built-in prompt rules that are not yet present before
the default User-Agent catch-all (if legacy `agent_ua_rules` is `[]`, only the two prompt rules are
inserted and no UA rules are restored). An explicit `[]` saved into `agent_identify_rules` by an
administrator is never overwritten on restart. On startup, if `agent_identify_rules` is semantically equal to the
previous unmodified 11-rule default seed, it is also replaced via CAS with the 12-rule default seed.

### Additional 0.4.0 schema upgrade scripts (MySQL only)

The remaining 0.4.0 schema changes below also require their scripts on a MySQL instance
whose schema predates them (they are documented in `CHANGELOG.md`). Run the matching
scripts before starting the new binary. Fresh installs from the updated `sql/init.sql`
already contain all of them and must not run the scripts; SQLite picks them up through
AutoMigrate at startup. Scripts containing only `CREATE TABLE IF NOT EXISTS`
(`sql/20261225-quota-increase-request.sql`, `sql/20261228-memory-bindings.sql`) are safe to
re-run; scripts with `ALTER TABLE`
are upgrade-only, and a second run fails with `Duplicate column name` / `Duplicate key name`,
deliberately. (The management assistant is an Unreleased feature, not part of 0.4.0; its
`sql/20261228-admin-assistant.sql` script uses plain `CREATE TABLE` without `IF NOT EXISTS`,
is also upgrade-only, and is required on existing MySQL instances that enable the assistant —
see "Management assistant". OIDC SSO is likewise an Unreleased feature, not part of 0.4.0; its
`sql/20261229-oidc-sso.sql` script adds the five OIDC `settings` columns and creates
`oidc_login_states`. After the migration to YAML,
`sql/20261231-remove-config-columns.sql` drops the 12 `settings` columns (OIDC 5, SMTP 6 and
`public_base_url`) while keeping the `oidc_login_states` table — both are upgrade-only and required
on existing MySQL instances, see "OIDC single sign-on (SSO)". The usage page sessions is likewise
an Unreleased feature, not part of 0.4.0; its `sql/20261229-usage-sessions.sql` is upgrade-only and
is listed below — run it for the sessions feature. The last lines of the block below also append the
Unreleased `sql/20261229-oidc-sso.sql`, `sql/20261229-agent-identification.sql` and
`sql/20261229-usage-sessions.sql` scripts plus the Unreleased `sql/20261230-agent-workdir.sql`,
`sql/20261230-session-identify.sql`, `sql/20261230-turns.sql`,
`sql/20261230-custom-api-passthrough.sql` and `sql/20261231-remove-config-columns.sql` scripts in
date order (see their dedicated sections); `agent-workdir` must run before `session-identify`; `turns` and `custom-api-passthrough` have no
ordering dependency with the others and may be applied before the upgrade. `remove-config-columns`
must run after `20261225-notifications.sql` and `20261229-oidc-sso.sql` (which create the columns it
drops) and after copying the old configuration to YAML; all scripts must be applied before starting
the new binary.)

```bash
mysql -u... -p dbname < sql/20261222-tenant-hierarchy-quota.sql # user/group/site limits + quota_soft_alerts
mysql -u... -p dbname < sql/20261224-user-login.sql            # users email/password_hash + user_sessions
mysql -u... -p dbname < sql/20261225-quota-unit.sql            # settings.quota_unit
mysql -u... -p dbname < sql/20261225-user-profile.sql          # users display_name + active_username_key
mysql -u... -p dbname < sql/20261225-quota-increase-request.sql # quota_requests table
mysql -u... -p dbname < sql/20261225-usage-turns.sql           # turn_key/turn_source/turn_id/request_id columns + indexes
mysql -u... -p dbname < sql/20261226-agent-summary.sql         # agents probe-health columns + agent_calls index
mysql -u... -p dbname < sql/20261226-mcp-summary.sql           # mcp_servers probe-health columns + mcp_tool_calls index
mysql -u... -p dbname < sql/20261226-quota-accounting.sql      # usage_id + quota/outbox tables
mysql -u... -p dbname < sql/20261227-finops.sql                # FinOps settings columns + alert override/state tables
mysql -u... -p dbname < sql/20261228-memory-bindings.sql       # memory_bindings table
mysql -u... -p dbname < sql/20261228-mcp-openapi.sql           # mcp_servers spec_path/base_url/source columns (MySQL only)
mysql -u... -p dbname < sql/20261229-oidc-sso.sql              # OIDC settings columns + oidc_login_states
mysql -u... -p dbname < sql/20261229-agent-identification.sql # settings.agent_identify_rules column + agent_profiles table (Unreleased; non-idempotent ALTER TABLE)
mysql -u... -p dbname < sql/20261229-usage-sessions.sql        # llm_usage_logs session_key/session_id columns + session_key index
mysql -u... -p dbname < sql/20261230-agent-workdir.sql         # llm_usage_logs.work_dir + settings.agent_workdir_rules columns + session_workdirs table (Unreleased)
mysql -u... -p dbname < sql/20261230-session-identify.sql      # settings.session_identify_rules column + sessions table (migrates and drops session_workdirs; Unreleased; non-idempotent ALTER TABLE)
mysql -u... -p dbname < sql/20261230-turns.sql                 # turns table (Unreleased; safe to re-run; no ordering dependency)
mysql -u... -p dbname < sql/20261230-custom-api-passthrough.sql # ai_model_prices custom-pricing columns + llm_usage_logs.usage_quantity (Unreleased; non-idempotent ALTER TABLE; no ordering dependency)
mysql -u... -p dbname < sql/20261231-remove-config-columns.sql # drop the 12 settings config columns (Unreleased; non-idempotent; migrate old config to YAML first)
```

The `20261230` scripts have one ordering requirement: `agent-workdir` creates the old workdir table
and `session-identify` migrates its rows and drops it, so `agent-workdir` must run before
`session-identify`; `sql/20261230-turns.sql` and `sql/20261230-custom-api-passthrough.sql` have no ordering
dependency and may be applied at any time before the upgrade.

**Usage page sessions (`sql/20261229-usage-sessions.sql`, Unreleased).** Run this script before
starting the new binary. The old binary ignores the new columns and keeps writing them with their
empty defaults, so the script may be applied before upgrading. The two columns are added in a single
`ALTER TABLE` statement **without** an `AFTER` clause, so MySQL 8 can apply the column addition as an
INSTANT DDL; the separate `ADD KEY idx_llm_usage_logs_session_key` on the high-traffic
`llm_usage_logs` table builds an index and needs a maintenance window. The script is upgrade-only and
non-idempotent (a second run fails with `Duplicate column name` / `Duplicate key name`); fresh
installs from `sql/init.sql` already include both columns and the index and must not run it, and
SQLite picks them up through AutoMigrate. Historical rows are not backfilled: they keep empty session
fields and do not appear in the sessions tab.

### Agent workdir schema upgrade (MySQL only)

Agent workdir identification adds the `work_dir` column (`VARCHAR(512) NOT NULL DEFAULT ''`) to
`llm_usage_logs`, the `agent_workdir_rules` column (`TEXT NOT NULL DEFAULT ('')`) to `settings`, and
a new `session_workdirs` table (`session_key` primary key `VARCHAR(64)`, `work_dir` `VARCHAR(512)`,
`agent` `VARCHAR(64)`, `created_at`, `updated_at`). **On MySQL, run
`sql/20261230-agent-workdir.sql` before upgrading the binary**:

```bash
mysql -u... -p dbname < sql/20261230-agent-workdir.sql # llm_usage_logs.work_dir + settings.agent_workdir_rules columns + session_workdirs table
```

The `CREATE TABLE IF NOT EXISTS` statement is safe to re-run, but the two `ALTER TABLE ... ADD COLUMN`
statements are not (a second run fails with `Duplicate column name`, deliberately). The column added to
`llm_usage_logs` has **no** `AFTER` clause, so MySQL 8 can apply it as INSTANT DDL; `session_workdirs` is
only accessed by primary key and adds no index (that table is subsequently folded into `sessions` and dropped
by the session upgrade script, see the next section). SQLite picks up the columns and table through AutoMigrate
at startup. Fresh installs from the updated `sql/init.sql` already include them and must not run the
script. The old binary ignores the new columns and table (so the schema can remain in place across
rolling upgrades and rollbacks), but the script must still be applied before starting the new binary.

On first start with an empty `settings.agent_workdir_rules` column (not yet initialized), the rules
engine performs a one-time compare-and-swap seed write of the 3 default workdir rules (`codex`,
`kilo-code`, `dsh`). An explicit `[]` saved by an administrator is never re-seeded on restart, and a
non-empty column is used as-is (there is no migration from another column). Workdir values are written
only to usage rows and the session table and are aggregated on the `/my` personal dashboard; historical
usage rows are not backfilled (empty `work_dir` aggregates as "unknown directory").

### Session identification schema upgrade (MySQL only)

Session and parent-session identification adds the `session_identify_rules` column
(`TEXT NOT NULL DEFAULT ('')`) to `settings` and creates the `sessions` table (the session entity that also
takes over the old `session_workdirs` data). **On MySQL, run `sql/20261230-session-identify.sql` after
`sql/20261230-agent-workdir.sql` above and before starting the new binary**:

```bash
mysql -u... -p dbname < sql/20261230-session-identify.sql # settings.session_identify_rules column + sessions table (migrates and drops session_workdirs)
```

The script does three things:

1. `ALTER TABLE settings ADD COLUMN session_identify_rules ...` (non-idempotent; a second run fails with
   `Duplicate column name`);
2. `CREATE TABLE IF NOT EXISTS sessions` (identical to `sql/init.sql`, including `parent_session_id` and the
   ownership / last-seen indexes);
3. merges the old `session_workdirs` rows and historical `llm_usage_logs` sessions that already have a
   non-empty `session_key` into `sessions`, then runs `DROP TABLE IF EXISTS session_workdirs`. Historical
   sessions backfill ownership snapshots, session identifiers and first/last activity times; work directories are
   kept only where the old `session_workdirs` rows already had them, and parent identifiers cannot be
   reconstructed, so `parent_session_id` stays empty; `llm_usage_logs` itself is not backfilled.

An old binary still accesses the old `session_workdirs` table, so after the script drops it old instances will
fail workdir reads/writes and log errors (data-plane requests are not blocked); complete the script and binary
rollout within one upgrade window and do not keep mixed instances running for long. On SQLite, AutoMigrate creates
`sessions` at startup and `store.BackfillSessions` performs the same data migration at startup (idempotent;
failures only log a warning and retry on the next start). Fresh installs from the updated `sql/init.sql` already
include all of these structures and must not run the script. On first start with an empty
`settings.session_identify_rules` column, the new binary writes the default session rule seeds (the same one-time
compare-and-swap seed semantics as the Agent rules); an explicit `[]` saved by an administrator is never
re-seeded on restart. If `session_identify_rules` already holds rules semantically equivalent to the legacy
41-rule default seed, startup automatically replaces them with the new 17-rule default; administrator-customized
rules or an explicit `[]` are left unchanged.
