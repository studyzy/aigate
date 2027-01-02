# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- **Admin Assistant TDesign Chat UI.** The assistant chat bubbles and composer now use
  `@tdesign-react/chat` `ChatMessage` / `ChatSender` (markdown still rendered by the existing
  `AssistantMarkdown` via the fallback-free `custom-0` slot, so CherryStream rendering is not
  enabled; mode selector and send/stop actions via `footer-prefix` / `actions` slots), with
  AIGate light/dark theme tokens mapped onto the chat CSS variables. The rest of the assistant
  page (header, banners, empty state, session list, approval/tool/file/secret cards) uses
  TDesign components and `tdesign-icons-react`; native `<details>`/`<summary>` is kept for
  accessible tool-argument disclosure, and the self-drawn `icons.tsx` is removed. The page is
  split into hooks and focused components.
- **Memory per-owner-user auto mapping.** New `memory_user_mappings` table (per-user Core identity + lease-based provisioning state, incremental DDL `sql/20261231-memory-user-mappings*.sql`) plus an idempotent background provisioner: for every enabled AIGate user/project (startup scan, admin/userapi create hooks, OIDC user creation, and the data plane's unmapped-owner hook) the gateway creates a same-name Core meta user (`auth_provider: "aigate"`, `external_id: "aigate:<users.id>"`), personal team and default agent, persists the triple and encrypted `default_user_key` (reused on resume; one-off temp `aigate-provision-tmp` user keys only as a fallback and revoked afterwards), and enqueues periodic retry scans for pending/failed rows. New memory config fields (in the YAML `integrations.memory.config` section): `admin_user_key_credential_id` (first header secret item holding the Core `system_admin` `user_key`, validated at startup via `/v3/meta/auth/verify`), `auto_provision` (defaults to on when the admin credential is set), `internal_api_key_ids`, `meta_timeout_ms` (`500`–`30000`, default `5000`), served by an isolated `MetaClient` that sends `x-tdai-user-key` and never injects identity into meta bodies. The binding engine now resolves `internal keys > enabled=false > enabled=true > owner-user mapping`, with the unmapped case failing open and enqueuing provisioning; keys owned by `admin` named `memory-core-llm` are auto-discovered on every reload and never inject or write back memory (prevents a Core LLM self-loop).
- **Request-log `agent` field.** `GET /admin/request-logs` rows and the `GET /admin/request-logs/{id}`
  detail gain `agent` — the client Agent resolved for the request, enriched from the matching usage log
  by `request_id` (empty when unmatched) and marked required in the OpenAPI schema
  (`docs/openapi.yaml` + embedded snapshot). `docs/API*.md`, `docs/request-log*.md` updated; no schema
  change or new route.
- **Quota window SUM covering indexes on `llm_usage_logs`.** Adds four composite covering indexes
  `idx_llm_usage_quota_api_key` / `_user` / `_group` / `_provider_model` on
  `(<scope_id>, count_toward_quota, created_at, total_tokens)` so quota token-sum window queries
  (including `SumProviderModelTokensInWindow`, which previously had no `provider_model_id` index)
  can be served from the index without row lookups. Fresh MySQL installs get them from `sql/init.sql`
  (PostgreSQL-family installs from `sql/init-postgres.sql`); existing MySQL instances must run
  `sql/20261231-quota-sum-indexes.sql` once before starting the new binary (upgrade-only, non-idempotent,
  no `AFTER` clause, existing single-column indexes are kept). SQLite dev databases add them via AutoMigrate.
- **Upstream HTTP transport pool tuning.** New `limits.upstream-max-idle-conns-per-host` (`-upstream-max-idle-conns-per-host` / `AIGATE_UPSTREAM_MAX_IDLE_CONNS_PER_HOST`, default `32`, range `1`..`1024`) and `limits.upstream-http2` (`-upstream-http2` / `AIGATE_UPSTREAM_HTTP2`, default `false`) configure idle connection reuse and optional HTTP/2 on the shared SSRF-safe upstream transport.
- **Loopback-only pprof debug server.** New `server.debug-addr` (`-debug-addr` / `AIGATE_DEBUG_ADDR`, default empty = disabled) starts a dedicated `http.ServeMux` serving only `/debug/pprof/*` on a loopback IP literal (`127.0.0.0/8` or `::1`, port `0`..`65535`); wildcards (`:6060`, `0.0.0.0`, `[::]`) and hostnames (`localhost`) are rejected at startup.
- **Configurable slow SQL log threshold.** New `logging.slow-sql-threshold-ms` (`-log-slow-sql-threshold-ms` / `AIGATE_LOG_SLOW_SQL_THRESHOLD_MS`, default `200` ms, `0` disables slow SQL logging) controls GORM's slow-query threshold; SQL errors are unaffected.
- **DeepSeek Tools API proxy.** Adds four data-plane routes: `POST /v1/tools/search`,
  `POST /v1/tools/fetch` and their `/{provider}` mirrors (canonical paths default to provider
  `deepseek`; an invalid prefix segment falls through to 404). These are non-model endpoints:
  `sk-ag-` Bearer auth only, with no key model-binding or allowed-model allowlist checks and no
  model routing, request logs, callbacks, guardrails or agent context. The upstream is the first
  enabled `custom-passthrough` row of the provider by id; the target is
  `NormalizeChatBaseURL(ai_model.url)` + `/tools/search` or `/tools/fetch`, with the client
  query appended verbatim. Request bodies stream through raw (not subject to
  `-max-request-body-mb`), credential headers are injected literally (client `Authorization`,
  `x-api-key`, `Cookie`, `Host`, hop-by-hop headers and `Accept-Encoding` are stripped),
  outbound requests are SSRF-protected without following redirects, and upstream status codes,
  headers and bodies pass through verbatim. Billing is per call: only HTTP 200 with a JSON
  `Content-Type` and a non-empty search `results` array / non-whitespace fetch `content`
  records `usage_quantity=1` and costs `unit_price_nanos` (0.005 CNY per call at `5000000`);
  non-200 and non-billable responses still record one 0-cost usage row attributed to the key
  owner. Requires an admin-configured `custom-passthrough` upstream row (`url`,
  `currency: "CNY"`, and a credential whose header value is the complete
  `Authorization: Bearer <DeepSeek API Key>`, such as
  `{"key":"Authorization","value":"Bearer <DeepSeek API Key>","location":"header"}`) plus a
  currently effective `per_call` price (append `{"pricing_mode":"per_call","unit_price_nanos":"5000000"}`
  via `POST /admin/provider-models/{id}/prices`); a missing or non-`per_call` price returns 503
  `tools pricing is not configured` and forwards nothing. The row also keeps its existing
  auto-created `/custom` service model. Quota and key rate-limit admission reuse the existing
  pipeline (`ServiceModelID=0`), and the built-in OpenAPI MCP server exposes 4 new data-plane
  tools under key-level tool grants. No schema, flag or CLI changes.
- WebUI: default agent icons for `qwencode` (Qwen Code, reusing the Qwen mark) and `charm-crush` (Charm Crush official pixel heart mark, also selectable as built-in icon `builtin:charm-crush`).
- **Speech synthesis and transcription endpoints (OpenAI-compatible passthrough only).** Adds two upstream
  protocol families `openai-speech` and `openai-transcriptions` (model `mode` values `speech` /
  `transcription`) and four data-plane routes: `POST /v1/audio/speech`, `POST /audio/speech`,
  `POST /v1/audio/transcriptions` and `POST /audio/transcriptions` (unversioned aliases share the handlers; both
  routes record the usage `endpoint` under the `/v1/audio/...` canonical path). Authentication, model binding,
  recursive routing, candidate filtering, quota, rate limits, circuit breaker/fallback and usage accounting reuse
  the existing pipeline. Outbound paths are `{base}/audio/speech` and `{base}/audio/transcriptions` (`base`
  includes `/v1`); the upstream wire protocol is OpenAI-compatible only — no Gemini or other native audio protocol
  conversion, no Azure deployment shapes, no `/v1/audio/translations`. Request parameters are forwarded verbatim
  (no voice/response_format/speed semantic validation by the gateway); speech replaces only the top-level
  `model` and, when usage SSE is injected, adds `stream_format: "sse"` + `Accept-Encoding: identity`; the
  gateway decodes `speech.audio.delta` base64 audio back to audio bytes for the caller, maps `response_format`
  to media types (mp3→`audio/mpeg`, opus→`audio/opus`, aac/flac/wav/pcm likewise; default `audio/mpeg`) and
  passes through caller-requested SSE or binary audio unchanged. Transcriptions accepts
  `multipart/form-data` only (415/400 validation), rebuilds the multipart body replacing only the `model` form
  field, buffers 2xx bodies up to 64 MiB, and streams SSE (`transcript.text.done` usage parsed) or buffers JSON /
  text responses without rewriting response bytes.
  Metering and billing: Speech uses the character basis when `base.input_character_nanos > 0` (input code points:
  `openai` provider includes whitespace, other providers exclude it) and otherwise the audio-token basis
  (`completion_tokens = completion_audio_tokens = floor(duration seconds × speed × 20)`, falling back to the
  event `output_tokens` when duration is unavailable or speed invalid; prompt tokens at `base.input_nanos`,
  output audio tokens at `base.output_audio_nanos` with fallback to `base.output_nanos`). Gateway injects usage
  SSE per attempt only when the token-priced target (`input_character_nanos == 0`) declares some token price > 0
  and the caller did not set `stream_format`. Transcriptions uses the token basis when token usage is present and
  the price declares any token price (audio input tokens at `base.input_audio_nanos` with fallback
  `base.input_nanos`), otherwise the second basis (`output_second_nanos` > 0 preferred over
  `input_second_nanos`); duration precedence is usage duration → response top-level `duration` → SRT/VTT
  timestamp (only when the response Content-Type contains `text`) → uploaded file container duration (wav/mp3/flac/ogg sniffing via the new pure-Go `internal/audiodur`,
  never written back to the response). Audio pricing always uses flat base prices (never `peak_hours` or
  `rates` tiers); audio token prices of 0 fall back to the same-name text token prices; upstream `usage.cost`
  still wins under `use_upstream_cost`; FX, correction recomputation and quota cost rules are unchanged.
  Schema and API: adds five `ai_model_prices` columns (`base_input_character_nanos`, `base_input_audio_nanos`,
  `base_output_audio_nanos`, `base_input_second_nanos`, `base_output_second_nanos`) and four `llm_usage_logs`
  columns (`input_characters`, `prompt_audio_tokens`, `completion_audio_tokens`, `input_audio_seconds`);
  `GET /admin/usage/logs` and `GET /admin/usage/export` expose the four usage fields (CSV appends them after
  `usage_quantity`, which is no longer the last column; JSON rows include them; user-safe usage rows and sessions/
  turns do not). The admin price API and WebUI price editor accept the five new non-negative string base fields
  (optional on create → `"0"`; on correction omitted/null inherits the current snapshot value; responses always
  echo all nine base keys); price correction snapshots/recomputation include all nine fields and pass the four
  usage fields plus model family into the pricing engine. `daily_usage_summaries` keeps its columns and only
  widens its zero-token skip guard to rows with any audio metering > 0, and the projection path forwards all
  quota-counted rows so zero-token audio rows are aggregated (token columns accumulate the row's actual
  prompt/completion tokens — token-priced audio rows may be non-zero while character/second-priced rows
  without tokens stay 0; request count and cost accumulate normally; the five derived daily tables and
  sessions/turns add no audio columns); `usage_quantity` remains 0 for audio. MySQL upgrade adds
  `sql/20261231-audio-endpoints.sql` (fresh installs use `sql/init.sql`; SQLite AutoMigrate); docs
  (`API*.md`, `openapi.yaml` and the embedded snapshot, `deploy*.md`) are updated and `Version` /
  `info.version` bump to `0.5.0`. Audio connectivity probes return HTTP 200 `ok:false`
  (`network_unreachable`) early without contacting the upstream (use the audio endpoints for verification), and
  audio models are not auto-probed. Guardrails, request-log capture and log callbacks do not cover audio
  ingresses; audio metering columns are not added to `usage_sessions` / `usage_turns` (no per-session audio
  aggregation); no new flag and no `aigatectl` command.
  Acknowledged deviations: binary audio streams cannot withhold a terminal frame, so an accounting failure after
  the response is already streaming logs `audio_usage_record_failed` (logger `audio usage loss alert`) instead of
  returning 503 (SSE keeps the terminal gate; buffered results still return 503 on accounting failure).


- **Configurable process logging via `internal/logger`.** Process log calls go through a new
  `internal/logger` wrapper (currently backed by the standard library `log/slog`), so the backend
  can be replaced later without touching call sites; production code outside `internal/logger` no
  longer imports `log/slog`. Adds eight options (flag / `AIGATE_*` env / YAML key, defaults shown;
  YAML keys are now under `logging.*`: `logging.level` for `log-level`, `logging.format` for
  `log-format`, `logging.file` for `log-file`, `logging.console` for `log-console`,
  `logging.add-source` for `log-add-source`, `logging.max-size-mb` for `log-max-size-mb`,
  `logging.max-backups` for `log-max-backups` and `logging.max-age-days` for `log-max-age-days`,
  while the flags and `AIGATE_*` env names are unchanged):
  `log-level` (`debug` | `info` | `warn` | `error`, default `info`), `log-format` (`text` | `json`,
  default `text`), `log-file` (default empty = stderr only), `log-console` (default `true`; `false`
  requires `log-file`), `log-add-source` (default `true`, includes the caller source), `log-max-size-mb`
  (default `100`; `0` disables built-in rotation, otherwise `1`..`10240`), `log-max-backups` (default
  `3`; `0`..`100`, `0` discards old files) and `log-max-age-days` (default `0`; `0` keeps backups,
  `1`..`3650` prunes by mtime). With `log-file` set, output goes to both stderr and a rotating file
  (backups named `<file>.1`..`<file>.N` next to `log-file`, disk cap roughly `(log-max-backups + 1) × log-max-size-mb`);
  set `logging.console: false` for file-only output. Invalid values reject startup (invalid level/format,
  out-of-range rotation settings, blank or non-regular `log-file`, `log-console=false` without
  `log-file`, or failing to open `log-file`). `logging.level: debug` enables the 31 existing `Debug`
  call sites; request-log middleware attaches `request_id` as a context field, and the GORM logger and
  `net/http` `ErrorLog` are bridged through the wrapper. Both example configs and `deploy.md` /
  `deploy.zh-CN.md` document the new options; no new dependency and no version bump.

- **MySQL and PostgreSQL request-log backends.** Adds `mysql` and `postgres` as `-request-log` implementations backed by GORM with their own self-migrated `request_logs` table (independent of the main database schema and DSN), configured via `dsn` (required) and `retention_days` (default 7, 0 = keep forever).

- **Custom API passthrough routes.** Adds a `custom-passthrough` upstream protocol family and a
  prefix-mirror data-plane ingress `/custom/{name}` / `/custom/{name}/{rest...}` (any HTTP method):
  after route resolution by service-model `name_key` or global alias (with key binding, allow-lists,
  quota, rate limits and enabled checks), method, raw escaped path, query, headers and streamed body
  are mirrored to the registered upstream base URL (absolute `http(s)`, no userinfo/query/fragment;
  no `/v1` normalisation or tail appending), and the upstream status, headers and body (including SSE)
  stream back unchanged. 3xx responses are never followed, no retry/fallback/circuit breaker exists,
  and the ingress is exempt from `-max-request-body-mb`. The feature reuses `sk-ag-` keys,
  `x-api-key`-then-`Authorization` auth, key-level and key × service-model limits, the usage ledger and
  cost accounting, and requires an effective custom price snapshot before forwarding (`per_call` or
  `field` with dot-path extraction over JSON up to 8 MiB / SSE events up to 1 MiB and `last`/`sum`
  aggregation; miss logs `custom usage field not found` and bills 0; only upstream 2xx is billed;
  missing price returns `503 custom route pricing is not configured`; `usage_quantity` is recorded on
  admin usage rows, exports and the new CSV column; price correction rejects custom snapshots with
  `400 custom pricing does not support correction`). `custom-passthrough` must be registered manually
  (`discover` rejects it with 400, `connectivity` returns HTTP 200 `ok:false`, `probe-protocols` never
  infers it) and is supported by manual service-model preview; model-group updates that switch
  `protocol_types` to `custom-passthrough` validate each variant's existing `url` and reject invalid
  variants with 400; custom traffic is excluded from
  guardrails, request-log capture, session/turn correlation and callbacks. Custom-passthrough service
  models and their aliases are also excluded from `/v1/models` (a spec-mandated fix to `handleModels`,
  with tests), while `/v1beta/models*` already listed chat-family candidates only. No new admin route,
  flag or `aigatectl` command (existing `--data` commands pass the new protocol and price fields
  through); docs (`API*.md`, `CLI*.md`, `deploy*.md`, `openapi.yaml` and the embedded OpenAPI snapshot)
  and this changelog are updated. No version bump.

- **Agent HTTPS transparent forward proxy.** Adds an optional standalone forward-proxy listener selected
  by `-proxy-addr` / `AIGATE_PROXY_ADDR` / YAML `server.proxy-addr` (empty, the default, keeps the proxy off
  with no listener, no CA generation and no extra startup dependency). It accepts only
  `CONNECT host:443`; `Proxy-Authorization: Basic` authenticates with an existing enabled, unexpired
  `sk-ag-` key as the password (any username; missing, invalid, disabled or expired credentials return
  407 with `Proxy-Authenticate: Basic realm="AIGate"` and never dial upstream), then applies the
  per-host rules in `settings.proxy_hosts`, read from the database on every CONNECT. `inspect` hosts get
  a dynamically signed 24-hour leaf certificate from a gateway-generated ECDSA P-256 root CA (10-year
  validity; private key sealed in `settings.proxy_ca_key`, CA values loaded or generated at startup,
  and a load/decrypt failure refuses to start instead of silently regenerating), TLS 1.2+ termination
  with `http/1.1` ALPN, SNI/Host pinning (mismatch is rejected), request-side `pre_call` guardrails
  (site- and key-level bindings only; `block`/`mask`/fail-closed with protocol-native error envelopes)
  and existing `requestlog` capture for the four inference routes (`POST /v1/messages`,
  `/v1/chat/completions`, `/v1/responses`, Gemini `:generateContent`/`:streamGenerateContent`, with an
  `https://<host><path>` Path and the proxy key's hash), while other paths on inspect hosts and allowed
  `tunnel` hosts are forwarded transparently. `tunnel` dials through SSRF-safe resolution; non-CONNECT
  methods, invalid authorities, unlisted hosts and tunnel dial failures return 405/400/403/502 without
  fail-open. Upstream requests keep the employee's provider credentials, never follow redirects and
  never use environment proxies; responses including SSE stream back unchanged, `Accept-Encoding` is
  normalized to `identity`, and inference requests with a non-identity `Content-Encoding` return 415.
  Adds admin endpoints `GET/PUT /admin/proxy/config` (strict host-rule validation: lower-case DNS host
  without IP/wildcard/port, action `inspect|tunnel`, max 256, unique; PUT records an admin audit log)
  and `GET /admin/proxy/ca` (CA public PEM only, 409 while the proxy is disabled or the CA has not been
  generated); `aigatectl proxy config-get`, `proxy config-update` and `proxy ca`; and a WebUI settings
  tab showing proxy status, editing host rules and downloading the CA. No usage/billing/quota/rate-limit
  integration, no response-side guardrails, no HTTP/2, HTTP/3, WebSocket or gRPC, no CA rotation; the
  proxy URL is plain `http://` (Basic credential on an internal hop in plaintext), so bind the listener
  to an internal address only. The CA private key is covered by `-migrate-encrypt`, online master-key
  rotation and the startup security self-check (`secret_rows`) as the eighth sealed column. Docs
  (`deploy*.md`, `aigate.example.yaml`, new
  `docs/agent-proxy.zh-CN.md`) updated. Schema adds three `settings` columns (`proxy_hosts`,
  `proxy_ca_cert`, `proxy_ca_key`): MySQL needs `sql/20261230-agent-proxy.sql`; fresh `sql/init.sql`
  and `sql/init-postgres.sql` include them and SQLite uses AutoMigrate. No new Go dependency and no
  version bump.

- **Batch API passthrough.** Adds four OpenAI-compatible batch endpoints — `POST /v1/batches`,
  `GET /v1/batches`, `GET /v1/batches/{batch_id}` and `POST /v1/batches/{batch_id}/cancel` — each
  with the unversioned `/batches` and provider-segment `/{provider}/v1/batches` aliases (4 endpoints ×
  3 prefixes, 12 routes). `sk-ag-` Bearer auth plus `model` (create body or `?model=`) or the `provider`
  path segment selects one upstream; only `openai-completions` / `openai-responses` upstreams are
  allowed (otherwise 400 `unsupported upstream protocol for batches`). Create strips the routing-only
  `model` / `custom_llm_provider` keys; list forwards only a whitelisted `after` / `limit`; upstream
  status codes and bodies (including 4xx/5xx) pass through byte-for-byte. No local batch state, no
  batch ID encoding, no file hosting (`/v1/files` is not supported), and no quota, rate limiting,
  guardrails, fallback, usage accounting, request log or callback. Docs (`API*.md`, `openapi.yaml`)
  and the embedded OpenAPI snapshot are updated; no database schema change, no `aigatectl` command
  and no new flag or environment variable.
- **YAML configuration file and GM crypto provider.** Adds `-config <path>` / `AIGATE_CONFIG`
  selecting a YAML master configuration file (keys grouped under nine topic sections — `server`,
  `database`, `logging`, `limits`, `retention`, `security`, `integrations`, `cluster`, `mcp` —
  with nested paths such as `database.dsn` and `security.crypto.provider`, no longer equal to
  flag names; env = `AIGATE_` + upper-case flag key with `-`→`_`; precedence flag > env > YAML >
  built-in default; unknown sections and keys including `null` ones, known sections or keys with
  `null` values, type mismatches, syntax errors and missing files refuse startup, and `config`
  is never a YAML key; no implicit file discovery). Adds `-crypto-provider` /
  `AIGATE_CRYPTO_PROVIDER` (`international` default or
  `gm`) selecting encryption-at-rest and webhook-signature algorithms: AES-256-GCM / SHA-256 /
  HMAC-SHA256 under `international`, SM4-GCM / SM3 / HMAC-SM3 under `gm`. Under `gm` new
  ciphertexts use `enc:v3:sm4gcm:<sm3 key-id>:...` (SM4 key derived from the same 32-byte master
  key via HKDF-SM3; v1/v2 AES stay readable in both modes and `-migrate-encrypt` / rotation
  convert both ways), guardrail `tokenize` dedupe uses HMAC-SM3/HKDF-SM3, and webhook
  `X-Gateway-Signature` switches to `sm3=<hex(HMAC-SM3(secret, raw body))>`; the startup
  self-check reports `encryption.provider` and guides `action: run -migrate-encrypt`; all eight
  sealed columns now include `oidc_login_states.code_verifier` and `settings.proxy_ca_key`. Docs
  (`deploy*.md`, `API*.md`,
  new `docs/aigate.example.yaml`) updated: the GM switch runbook warns that every replica must
  run a build understanding `enc:v3:` while still `international` before flipping
  `crypto-provider` globally, that pre-v3 `-migrate-encrypt` and pre-v3 binaries must never touch
  `enc:v3:` rows, and that webhook subscribers must be notified before the switch and rollback;
  no API, route, CLI or schema change.
- **Built-in provider Chinese names.** Built-in catalog providers carry optional `name_zh`
  (Chinese display name, display only — match providers by `key`), populated for 14 domestic
  providers; the console built-in provider select shows `<name_zh> · <name>` and provider rows
  show `name_zh` after the provider key (included in list search).

- **Image edits ingress.** Adds `POST /v1/images/edits`, a `multipart/form-data` OpenAI-compatible
  passthrough for the existing `openai-images` upstream protocol family (`<url>/images/edits`).
  The ingress reuses the `/v1/images/generations` admission chain (API key auth, service-model
  resolution and aliases, `openai-images` protocol guard, `KindImage` quota/rate limit/concurrency,
  fallback and circuit breaking, `input_only` accounting and byte-for-byte response passthrough),
  and rebuilds the multipart body in provider code replacing only the `model` form field with the
  resolved upstream `model_id`; all other parts keep their name, order, filename, part
  `Content-Type`, duplicates and bytes. Non-multipart bodies return 415; missing boundary or
  malformed multipart, a non-unique `model` field and `stream=true` return 400. Upstream
  `usage.input_tokens` and `usage.cost` are honoured; when usage is missing, cost is estimated from
  the form `prompt` with the same runes/4 formula used by admission. No streaming, no JSON input,
  no `url` ↔ `b64_json` conversion, no per-image billing, no protocol enum / schema / WebUI change,
  no new flag and no `aigatectl` command. Docs (`API*.md`, `openapi.yaml`) and the embedded
  OpenAPI snapshot are updated; the operation is skipped by the OpenAPI→MCP tool sync because
  `multipart/form-data` is not a JSON body.

- **Files API proxy by provider name.** Adds 10 data-plane routes (5 operations x 2 path forms):
  `POST`/`GET /v1/files`, `GET`/`DELETE /v1/files/{id...}`, `GET /v1/files/{id}/content` and their
  `/{provider}/v1/...` mirrors. The provider prefix selects an enabled `up` model row (lowest `id`
  with an OpenAI-compatible chat/responses protocol) as the representative upstream; the canonical
  `/v1/files...` form always uses `openai`. Credentials are resolved per request, outbound requests
  use the existing SSRF protection, and upstream statuses, whitelisted headers and bodies (including
  `/content` raw bytes) pass through unchanged. All valid `sk-ag-` keys share the entire file
  namespace of the same provider account, and clients keep `file_id` themselves. Docs, OpenAPI
  (`6` path templates / `10` operations) and the embedded snapshot are synced; the 8 non-multipart
  operations are also exposed as built-in MCP data-plane tools under the existing key-level tool
  authorization, while the 2 multipart uploads are skipped. No schema change, no new flag, no
  `aigatectl` command and no version bump.
- **Built-in provider catalog expansion.** The embedded provider catalog grows from 17 to 36
  providers: adds Baidu Qianfan, iFlytek Spark, StepFun, SenseNova, SiliconFlow, LongCat,
  Xiaomi MiMo, Huawei Cloud MaaS, StreamLake and ModelScope, plus Meta, Perplexity, NVIDIA NIM,
  DeepInfra, Novita AI, Cerebras, SambaNova, Vercel AI Gateway and Hugging Face. New domestic
  providers carry official CNY reference prices (including peak and context-tier rates); models
  absent from the external model listing come from a committed supplement table
  (`provider_catalog_extra_models.json`, generator flag `--extra-models`). No API, CLI or
  schema change.
- **PostgreSQL protocol-family database support (`kingbase` / `opengauss` / `postgres`).**
  Adds two new `-db-type` / `AIGATE_DB_TYPE` values, `kingbase` (KingbaseES) and `opengauss`
  (openGauss), plus `postgres` for official PostgreSQL (used by the CI/e2e matrix). All three share
  the PostgreSQL dialect path over the pure-Go `gorm.io/driver/postgres` (pgx) driver while
  `CGO_ENABLED=0` stays enforced, with a dialect capability layer replacing scattered driver-name
  checks (row locks, upsert expressions, advisory locks, internal SQL). Ships `sql/init-postgres.sql`,
  the idempotent fresh-install DDL for the whole schema (60 tables and the seeded `settings` row),
  guarded against the GORM models by schema-parity tests; like MySQL, these databases are not
  auto-migrated and the schema must be imported before the first start. openGauss does not accept
  PostgreSQL `ON CONFLICT`, so GORM upsert clauses are rewritten to the `ON DUPLICATE KEY UPDATE`
  form for `opengauss`. Extends `test/e2e` and the CI matrix with a `postgres` run against
  PostgreSQL 16 as the CI fallback for this dialect path. No API, OpenAPI or `aigatectl`/CLI changes,
  and no change for existing SQLite/MySQL deployments. KingbaseES and openGauss have not yet been
  accepted on real instances; until that acceptance is recorded in `docs/deploy*.md`, do not present
  them as validated production support.
- **Gemini native downstream ingress.** Adds `POST /v1beta/models/{model}:generateContent`,
  `POST /v1beta/models/{model}:streamGenerateContent` (`?alt=sse` returns SSE; omitting `alt=sse`
  returns a JSON array stream), `GET /v1beta/models` and `GET /v1beta/models/{model}` for model
  discovery (canonical names and aliases). Authentication accepts `x-goog-api-key` (preferred)
  or `Authorization: Bearer` with `sk-ag-` keys (`?key=` is not accepted); all errors use the
  Gemini envelope `{"error":{"code","message","status"}}` (`429` maps to `RESOURCE_EXHAUSTED`
  with `Retry-After`). Candidates routed to `gemini-generate-content` upstreams pass through
  natively (preserving `thoughtSignature`, `sessionId`, `parametersJsonSchema` and built-in tool
  declarations); OpenAI / Anthropic / Responses upstreams bridge through OpenAI chat (built-in
  Google tools and non-image file parts skipped, no `thoughtSignature` generated, streamed tool
  arguments assembled before emitting a `functionCall`). Candidate selection across mixed-protocol
  service models follows the service model's routing strategy (as on `/v1/messages`). Quota, key
  rate limits, pre/post guardrails (`mask` and reversible `tokenize`), fallback/circuit breaking
  and usage accounting are supported; request logging (`requestlog`) captures Gemini calls and
  correlates `X-AIGate-Request-Id` with usage `request_id`. Log callbacks (Langfuse / OTLP) and
  `agentcontext` / Memory prompt injection are not wired on this ingress. Docs (`API*.md`,
  `openapi.yaml`) updated; no schema change, no new flag and no `aigatectl` command.
- **Built-in OpenAPI MCP server.** Every start idempotently registers an `aigate` MCP server with
  `source=builtin`, `transport=openapi` and `spec_path=builtin:aigate-openapi`; its spec is the
  binary-embedded AIGate OpenAPI snapshot (150 paths / 211 operations, shared with the admin
  assistant) and all operations are enabled by default. It stores no credentials and creates no
  key grants. Calls dispatch in process (no loopback HTTP) using the calling MCP key's identity
  (its owner user and the same key), so admin endpoints still return 403 for non-admin owners;
  streaming responses fail fast with `streaming responses are not supported`, and SSE-only or
  cookie-login operations remain callable but have no useful effect. Built-in rows cannot be
  deleted (`400 built-in MCP server cannot be deleted`) and only accept
  `tool_allowlist` / `tool_denylist` / `enabled` on `PUT` (`400 built-in MCP server fields are
  read-only` for any other field); the reserved `:disabled` allowlist entry keeps all operations
  disabled. Existing manual rows named `aigate` are never overwritten (startup warns and skips).
  The WebUI shows the localized source `Built-in`, disables delete and hides Test, auto-loads the method
  catalog in the edit drawer and saves only the allow/deny lists while keeping other fields
  read-only. Covered by model/admin/mcp/cmd/WebUI tests; docs (`API*.md`, `mcp*.md`,
  `WEBUI.zh-CN.md`, `er-diagram.md`, `openapi.yaml` and the embedded snapshot) updated.
- **Realtime voice protocol ingresses (`openai-realtime`, `gemini-live`).** Adds two WebSocket
  data-plane ingresses: `GET /v1/realtime` (alias `GET /realtime`) for OpenAI Realtime GA events
  and `GET /ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent` for
  native Gemini Live BidiGenerateContent. The OpenAI ingress accepts the key via Bearer,
  `api-key` or the `openai-insecure-api-key.` subprotocol (never echoed back), takes the service
  model from `?model=`, and ignores any `model` in `session.update`; the Gemini ingress accepts
  `x-goog-api-key` or Bearer and takes the service model from the first `{"setup": {...}}` frame.
  Both do key auth, one-shot routing (no session fallback), quota/rate-limit admission and usage
  accounting per session; `GET /v1/models` and the admin model responses can now report
  `mode: realtime`. The OpenAI ingress passes `openai-realtime` upstreams through verbatim and
  translates to `gemini-live` upstreams; the Gemini ingress only passes `gemini-live` upstreams
  through. JSON text frames are capped at 16 MiB, with close codes 1000/1003/1007/1008/1009/1011
  and per-ingress error envelopes documented in `docs/API.md` / `docs/API.zh-CN.md`. The WebUI
  provider drawer offers both protocols as single-value options with per-protocol EN/ZH labels and
  shows a realtime model-type badge; discovery/auto-probe never infer realtime protocols and the
  admin connectivity probe now returns an explicit "probe not supported" result instead of sending
  a chat request. No schema change, no new control-plane route, no `aigatectl` command and no new
  flag or environment variable; reverse proxies must forward `Upgrade`/`Connection` and configure
  a reasonable idle timeout as the backstop for idle long sessions (see `docs/deploy*.md`).

  Known limitations of the OpenAI → `gemini-live` bridge: `response.create` is not sent upstream in
  automatic activity detection mode; any `session.update` after the first frame is answered with
  an `error` event; pure-text clients must send a first frame `session.update` with
  `turn_detection: null` to disable automatic detection before driving replies manually.
  `gemini-live` usage is provisionally parsed under the connection-cumulative assumption
  (`RealtimeUsageCumulative` is the injected default; a per-response snapshot strategy is also
  available): the default strategy will be fixed only after a real-credential multi-turn
  acceptance run, and billing may deviate until then. This is not a finalized billing decision
  or a release gate.
  **Realtime sessions are billed with the existing text-token price table: audio tokens and text
  tokens share the same token price, which may differ from the upstream's actual audio cost.**
  Usage is recorded once when the session ends; because a WebSocket session is already over, an
  accounting failure cannot return 503 like the HTTP data plane. The ledger row and its pending
  outbox row are written in the same transaction, so a failed `Record` leaves no outbox row to
  retry: the gateway emits a distinct `realtime_usage_loss` alert
  (`error_category=realtime_usage_record_failed`) carrying the unpersisted token counts for
  operator reconciliation, keeps the rate-limit settlement of the real token count (so the deferred
  refund cannot undo it), and releases only the unsettled quota reservation. There is no in-session
  retry and no new table, flag or scheduled task; quota can under-count these tokens until they are
  reconciled. Guardrails, request-log plugins, log callbacks, agent-context and memory injection do
  not run on realtime frames.

- **OIDC single sign-on (SSO).** Configured through the startup YAML `oidc` section
  (`oidc.enabled`, `oidc.issuer-url`, `oidc.client-id`, `oidc.client-secret`,
  `oidc.display-name`) — or the matching `-oidc-*` flags / `AIGATE_OIDC_*` environment variables —
  and no longer through the admin settings API, the database or the Settings page; the OIDC
  `settings` columns and the related admin API/WebUI fields are removed. The callback URI is derived
  from `server.public-base-url` as `<public_base_url>/api/auth/oidc/callback`, and enabling requires
  issuer (which must exactly match the IdP's `issuer` value byte-for-byte), client ID, secret and
  `server.public-base-url` (a bare origin with no path). Three public endpoints are
  added: `GET /api/auth/providers` (login-page SSO entry info only), `GET /api/auth/oidc/start`
  (authorization code + PKCE S256 with one-time `state`/nonce/verifier rows in the new
  `oidc_login_states` table, browser binding cookie `aigate_oidc_state`, 60/min/IP limit) and
  `GET /api/auth/oidc/callback` (verifies ID token, then reuses the enabled `type=user` account
  matched by normalized email without changing role/group/rules, or auto-provisions a
  `role=user` account with no password, no access token and no stored `sub`; an email change is a
  new account; disabled accounts and project principals are rejected). Discovery/state/verifier/
  login-state failures on `/api/auth/oidc/start` and every callback failure redirect to
  `/ui/login?sso_error=1` without exposing details (start returns 404 when disabled); password
  login and access tokens remain unchanged, and administrators can set a password on an email-only
  account with `PUT /admin/users/{id}`. The WebUI login page shows the SSO button (only when
  `/api/auth/providers` reports it enabled); the admin assistant tool catalog excludes the three
  new login endpoints. MySQL upgrades need `sql/20261229-oidc-sso.sql` (OIDC `settings` columns +
  `oidc_login_states` table); the subsequent migration to YAML drops those columns via
  `sql/20261231-remove-config-columns.sql` (12 columns: OIDC 5, SMTP 6 and `public_base_url`;
  `oidc_login_states` is kept). `docs/openapi.yaml`, `docs/API*.md`, `docs/CLI*.md`,
  `docs/deploy*.md`, `docs/WEBUI.zh-CN.md`, `docs/er-diagram.md` and `CHANGELOG.md` are updated.
  Auto-provisioned usernames (the email local part) are capped at the 128-byte `users.username`
  limit even when a `-N` collision suffix is appended.
- **SMTP and `public_base_url` migrated to YAML.** The six SMTP settings
  (`smtp_host`, `smtp_port`, `smtp_username`, `smtp_password`, `smtp_from` and
  `smtp_security`) move to the new `email` section (keys `email.host`, `email.port`,
  `email.username`, `email.password`, `email.from`, `email.security`; the `-smtp-*` flags and
  `AIGATE_SMTP_*` environment variables are added), and `public_base_url` becomes
  `server.public-base-url` (`-public-base-url` / `AIGATE_PUBLIC_BASE_URL`); values are validated at
  startup. The 12 `settings` columns, the corresponding `GET/PUT /admin/settings` request/response
  fields and the WebUI Settings «Email notifications» / «Single sign-on (OIDC)» tabs are removed;
  `POST /admin/settings/test-email` remains and uses the SMTP configuration from startup. Existing
  MySQL instances must copy the old settings-page values to YAML first (the old configuration is not
  auto-migrated), then run `sql/20261231-remove-config-columns.sql` once (non-idempotent; drops the
  12 columns); `sql/init.sql` and `sql/init-postgres.sql` already omit the columns, and the SMTP
  password / OIDC client secret are no longer among the encrypted columns (six sealed columns
  remain).
- **Decision models as the management assistant reviewer.** `PUT /admin/assistant/config` now also accepts an enabled `mode=decisions` service model with a single decision protocol (`openai-decisions` or `systemone`) for `reviewer_service_model_id`, in addition to `mode=chat` models using `openai-completions`; the WebUI settings drawer lists both kinds in separate groups. In `auto_review` mode the decision model's predicate probability `p` maps to `risk_score = round(p*100)` (0–100) and the existing `risk_threshold` applies (a score ≥ threshold denies); any anomaly — missing or out-of-range probability, refusal, non-200 response, malformed body, transport error or timeout — fails closed and denies the approval. LLM reviewer behaviour, the three approval modes, the internal key, audit logging and the "heuristic, not a security guarantee" warnings are unchanged; no schema, CLI command, config flag or environment variable changes (docs: `docs/API*.md` §3.21, `docs/openapi.yaml`, `docs/WEBUI.zh-CN.md`, `docs/deploy*`).
- **Request-log rows for internal model calls.** When a request-log plugin is enabled, every
  auto-routing judge call (`decision` / `llm`) and guardrail model call (`decision_model` /
  `llm_judge`) now gets its own request-log row under the synthetic paths
  `/internal/routing/decision`, `/internal/routing/llm`, `/internal/guardrail/decision` and
  `/internal/guardrail/llm` (shared PII masking/truncation, API-key hash inherited from the
  outer request, independent row ID). Routing internal usage rows now store that row ID in
  `request_id`, so their tokens and cost enrich the internal row exactly. Docs
  (`API*.md`, `guardrail.zh-CN.md`, `request-log*.md`, `openapi.yaml`) updated.
- **Admin management assistant (admin-only, disabled by default).** Adds 11 admin-only endpoints under `/admin/assistant/*` (config read/save, own-session CRUD with pagination, message submit returning `202 {run_id, mode}`, SSE event stream with `after`/`Last-Event-ID` replay, cancel, and tool-approval decision), documented in `docs/API.md` / `docs/API.zh-CN.md` §3.21 and `docs/openapi.yaml`. Sessions run an in-process agent with three approval modes (`manual`, `auto_review`, `full_auto`), a generated tool catalog restricted to control-plane operations (excluding all `/admin/assistant/*` routes), structured approval cards, one-time `secret_once` delivery, `file_ready` download events and audit for config/session/approval changes (including non-secret internal-key rotation markers). Enabling the assistant creates a dedicated internal API Key under the acting administrator (plaintext stored only encrypted; usage charged to the owner's quota) and the feature stays off until an administrator enables it. Adds the Admin Assistant WebUI (a bottom-right floating launcher that expands a conversation window with minimize and full-screen controls, plus the standalone `/ui/assistant` page; conversation, structured approval cards, mode warnings, settings/dedicated-key panel, downloads and one-time secrets), 11 `aigatectl assistant ...` commands plus the streaming client (`aigatectl assistant sessions stream`, arbitrary string session/approval IDs), and documentation updates (`docs/API*`, `docs/CLI*`, `docs/WEBUI.zh-CN.md`, `docs/deploy*`, `docs/er-diagram.md`, `NOTICE`). No new required flag or environment variable beyond the existing master key.
- **Key summary page.** Clicking a key name in the console key list opens the read-only
  summary at `/ui/keys/:keyId`: identity details and key-level rate limits, a two-layer quota
  view (key rules as the main layer, owner quota as a companion) and interval usage by
  model/date. Quota and usage areas are visible to admins only; group admins see just the
  identity area.
- **Department-scoped read-only views for group admins.** `GET /admin/settings` returns a three-field display projection (`default_token_quota_rules`, `quota_unit`, `platform_currency`) to `group_admin`; `GET /admin/usage/summary` and the read-only user-plane quota/usage views (`GET /api/user/quota`, `/api/user/usage/summary`, `dashboard`, `logs`, `by-model`) accept department-scoped reads.
- **Memory identity bindings.** New `memory_bindings` table plus admin API `GET/POST /admin/memory/bindings`, `PUT/DELETE /admin/memory/bindings/{id}` map each `sk-ag-` API key to your agent-memory identity (`memory_user_id`/`team_id`/`agent_id`, optional `task_id`, `enabled` defaults to `true`). One active binding per API key (soft delete allows recreation), 409 on conflict, 400 for invalid identity fields; deleting an API key cascades the logical delete. `aigatectl memory-binding list|create|update|delete` wraps the four routes, and `docs/openapi.yaml`/`docs/API*.md`/`docs/CLI*.md` are updated.
- **Native MemoryCore integration (`-memory=core`).** New flags/environment variables `-memory` / `AIGATE_MEMORY` (`none` default, off; or `core`), `-memory-config` / `AIGATE_MEMORY_CONFIG` (or the `integrations.memory.config` YAML mapping in the single config file) configure TencentDB Agent Memory Core (pinned v2.0.4 v3 API); enabling it never modifies Core source. On `POST /v1/chat/completions`, `POST /v1/messages` and `POST /v1/responses` the gateway concurrently reads `/v3/core/read`, `/v3/scenario/ls` and `/v3/skill/listing` and appends a `<aigate_memory_context>` block to the upstream system prompt (chat/Anthropic, preserving existing blocks and `cache_control`) or `instructions` (Responses). After a successful final answer it writes the user/assistant turn to `/v3/conversation/add` and `/v3/skill/conversation/add` (skill writes carry `space_id = service_id`), chunked to 8192 UTF-16 code units; streaming turns write back the full assistant text. Responses strip the injected block from their response/SSE events and persisted `instructions`; `background:true` Responses, tool-call intermediate states and failed/truncated turns are not written back. Core errors, timeouts and unavailable credentials fail open with warnings (no retries), so the data plane still succeeds. The Core token is referenced by `credential_id` (stored in `credentials`, resolved on every request so rotation/disable takes effect without restart) and is never placed in the memory config; `-memory` is independent of `-callback`, so memory write-back and log callbacks can run together. Session identity uses the shared header/request-body chain. `docs/deploy.md` / `docs/deploy.zh-CN.md` gain the MemoryCore chapter (Core `TDAI_*` settings, `TDAI_SKILL_ENABLED=true` / `skill.enabled: true`, `V3_STRICT_ISOLATION=1`, LLM config, acceptance checks, credential and `memory-binding` steps, `-allow-private-upstreams` note for private/loopback Core, and session rules); `test/e2e/memory_test.go` adds the end-to-end smoke coverin... (line truncated to 2000 chars)
- **Usage sessions tab.** The usage page gains a 会话 / Sessions tab after 轮次, showing one row per
  session (all calls under one session key, scoped per API key): most recent activity, session ID,
  agents, turn count, call count, models, status, tokens and settlement cost. Expanding a row shows
  its ownership block and lazily loads that session's turns with inner pagination; turns still expand
  to calls. New admin endpoint `GET /admin/usage/sessions` returns paginated session summaries
  (ownership filters are session-level, model/date filters are call-level), and
  `GET /admin/usage/turns` gains an optional `session_key` filter (64 lowercase hex, `400 invalid
  session_key`) used to expand a session with `start`/`end`/model filters only. `aigatectl usage
  sessions` and `usage turns --session-key` wrap both, with OpenAPI, assistant catalog, API/CLI/WebUI
  docs, deploy docs and ER diagram updated. The gateway stores the session key and sanitized raw
  session ID on `llm_usage_logs`; session identity is resolved independently of turn classification,
  and session and turn time ranges now use `started_at = min(created_at)` and
  `ended_at = max(created_at + latency)`. Historical rows have no session fields and are not
  backfilled, and requests without a session identifier never appear in the sessions tab.
- **`turns` entity table.** New `turns` table (API-Key-scoped 64-hex `turn_key` primary key, written in
  the same transaction as every usage ledger row; `CREATE TABLE IF NOT EXISTS` in
  `sql/20261230-turns.sql` and `sql/init.sql`) stores the turn source (`header` / `inferred`), the raw
  header `turn_id`, the ownership snapshot (`session_key` / `api_key_id` / `user_id` / `group_id`),
  `agent`, and `created_at` / `last_seen_at`; non-empty metadata is fixed on first write and blank
  fields are only filled in. This round writes the table only: existing read paths keep aggregating
  from `llm_usage_logs`, and historical rows are not backfilled (legacy rows without `turn_key` still
  fall back to single turns). `docs/er-diagram.md` updated.
- **Memory library page.** The WebUI adds a Security → Memory library page at /ui/memory for
  creating, editing and deleting API-key-to-MemoryCore identity bindings; bindings apply only when
  the gateway runs with -memory=core. With no bindings yet, the page shows a step-by-step setup
  guide covering TencentDB-Agent-Memory installation, MemoryCore and AIGate configuration, identity
  preparation and the binding form.
- **Configurable Agent identification rules and built-in OpenClaw/Hermes presets.** `settings.agent_identify_rules` holds up to 100 ordered rules (each `pattern` a Go RE2 regex of at most 512 bytes) matching either HTTP `header` rules (defaulting to `User-Agent`, normalized to canonical MIME header case) or `system_prompt` rules. Fixed-name rules (`name`) forbid capture groups and require a canonical `name`; capture rules require exactly one capture group and canonicalize its text (ASCII lowercase, RFC 9110 product token characters, at most 64 bytes). Credential headers (`authorization`, `cookie`, `x-api-key`, etc., and `x-api-*` names containing `key`) are rejected. The 11-rule default seed adds preset `system_prompt` rules for OpenClaw (`^You are a personal assistant running inside OpenClaw` → `openclaw`) and Hermes (`^You are Hermes Agent, built by Nous Research` → `hermes`) at indices 8 and 9 before the `User-Agent` catch-all at index 10; on startup an uninitialized `settings.agent_identify_rules` column is seeded with the defaults (when legacy `agent_ua_rules` is empty) or migrated from existing `agent_ua_rules` (inserting the two built-in prompt rules before the default UA catch-all, deduplicated by `name`/`pattern`). On `POST /v1/chat/completions`, `POST /v1/messages` and `POST /v1/responses` system prompt is extracted per protocol and matched on the pre-rewrite raw request body (up to 8192 bytes), before Agent context prompt rewriting/injection, and the resolved identity is shared by usage `agent` accounting/aggregation and Agent context prompt policies; non-chat endpoints match `header` rules only.
- **Custom Agent icons and Settings "Agent Identification" tab.** New `agent_profiles` storage (up to 200 entries) maps a canonical Agent `name` to a unique profile icon: `builtin:<id>` (1–40 character `[a-z0-9-]` suffix) or a PNG data URI (`data:image/png;base64,...`, base64 ≤43000 characters, 8–32768 decoded bytes with PNG magic bytes); items with an empty `icon` are filtered out before saving. Configured icons are served from a shared engine icon snapshot and applied across the admin dashboard and usage views and the `/my` dashboard and usage pages; the WebUI rasterizes uploaded PNG/JPEG/WebP/SVG images to PNG client-side (64/48/32 px fallback) to fit the size budget. The WebUI Settings page is reorganized into three tabs — General & Quota (通用与配额), Agent Identification (智能体识别) and Email & Notifications (邮件与通知) — with the Agent Identification tab providing an ordered rule editor, icon profile editor (built-in picker or image upload) and a live identification rule tester. New endpoints: `PUT /admin/settings/agent-profiles` (admin only, full replace with audit summary only), `POST /admin/settings/agent-identify-test` (admin only, trials draft `rules` or live rules over `headers` (case-insensitive names) and `system_prompt`, returns 8 fields including `icon`, never writes rules/DB/audit) and `GET /api/user/agent-icons` (all logged-in roles `admin`/`group_admin`/`project_admin`/`user`). `GET` and `PUT /admin/settings` add `agent_identify_rules`; `GET /admin/settings/agent-ua-samples` items add `match_source`. `aigatectl` adds three commands — `aigatectl settings update-agent-profiles`, `aigatectl settings agent-identify-test` and `aigatectl self agent-icons` — and `aigatectl settings update` also accepts `agent_identify_rules` via `--data`. Documentation synced (`docs/API.md` / `docs/API.zh-CN.md`, `docs/openapi.yaml`, `docs/CLI*.md`, `docs/deploy*.md`).
- **Configurable session and parent-session identification rules and the `sessions` table.** `settings.session_identify_rules` holds up to 100 ordered `{agent?, header?, parent_header?}` rules: `agent` is an optional canonical Agent name (empty matches every Agent), `header` and `parent_header` are valid, non-credential HTTP header names normalized to canonical MIME case, and each rule must set at least one of them. The default seed is the 17-rule cleaned set: global `X-Aigate-Session-Id` and `X-Conversation-Id`; Claude only `X-Claude-Code-Session-Id`; `codex` `Thread-Id`; `dsh`-scoped `X-Deepseek-Harness-Session-Id` and the DSH subagent parent header; `omp` `X-Litellm-Session-Id`; OpenCode `X-Opencode-Session-Id` / `X-Session-Affinity` plus parent header `X-Opencode-Parent-Session-Id`; deduplicated generic fallbacks (`X-Session-Id`, `Session-Id`, `Session_id`, `X-Client-Request-Id`, `X-Session-Affinity`, `X-Opencode-Session`); and `kilo-code` `X-Kilocode-Taskid`; there is no global `X-Parent-Session-Id` fallback. On startup, stored rules still semantically equivalent to the legacy 41-rule default are migrated to this new default (custom rules and an explicit `[]` are left unchanged). Own and parent headers are matched independently in array order; header rules are scoped by the resolved Agent, and chat ingresses keep the existing request-body metadata fallbacks for session identity (Codex metadata also supplies `parent_thread_id` / `parent_session_id`, with `thread_source=subagent` falling back to the thread's own id). A parent identifier is recorded only when non-empty and different from the session identifier. New `sessions` entity table (API-Key-scoped `session_key` primary key) stores `session_id`, `parent_session_id`, an ownership snapshot (`api_key_id`/`user_id`/`group_id`), `agent`, the first extracted `work_dir`, `created_at` and `last_seen_at`; it is created in the same transaction as the first usage ledger row, blank fields are only filled and never overw... (line truncated to 2000 chars)

- **Configurable workdir rules and `/my` workdir usage dashboard.** `settings.agent_workdir_rules` holds up to 100 ordered `{agent, pattern}` rules (each `pattern` a Go RE2 regex of at most 512 bytes with exactly one capture group, each `agent` a canonical Agent name); the default seed covers `codex`, `kilo-code` and `dsh`, is written once on startup when the column is still empty, and an explicit `[]` saved by an administrator is never re-seeded. `GET` and `PUT /admin/settings` add `agent_workdir_rules` (always an array; `null` or invalid rules return `400` with an `agent_workdir_rules` prefix; `[]` clears it; omitted keeps the current value; only the `agent_workdir_rules` column is written; saving reloads the rule snapshot immediately on the writing instance and other instances converge within 30 seconds; `settings` audit records the before/after rule text only). On the three chat ingresses (`/v1/chat/completions`, `/v1/messages`, `/v1/responses`) the gateway extracts a candidate working directory from the pre-rewrite raw request body (system prompt and user text up to 16 KiB, never assistant/tool output or prompt text stored), after the Agent is resolved and before Agent context prompt rewriting/injection and Responses history merging. The first successfully extracted directory is fixed per API-Key-scoped session in the new `session_workdirs` table (earlier empty `work_dir` rows of that session are backfilled once); sessionless requests only record the candidate on their own row; extraction or session-table failures only log warnings and never block or alter requests. Every usage row gains `work_dir` (empty when unknown or non-chat). `GET /api/user/usage/dashboard` adds `group_by=work_dir` (rows carry `work_dir`, empty string = unknown directory) and the `/my` dashboard adds a 「工作目录使用汇总」 / Working directory usage tab; this dimension serves only the `/my` personal dashboard with the existing isolation and does not appear in admin dashboards, exports, usage logs or... (line truncated to 2000 chars)

### Changed
- **WebUI shared display primitives moved to TDesign.** `EmptyState`, `Spinner`, `Badge`,
  `Card` and `ErrorText` now render TDesign `Empty`, `Loading`, `Tag`, `Card` and `Alert`
  respectively (thin wrappers keep existing props and DOM roles); `RouteFallback` uses
  `Loading`, `MetricIcon` uses `tdesign-icons-react`, and the unused `Placeholder`
  component is removed.
- **Breaking: integration plugin configs are YAML nested mappings in the single YAML file.** The four
  `config` leaves `integrations.request-log.config`, `integrations.callback.config`,
  `integrations.memory.config` and `cluster.alerts.config` are now written as nested YAML mappings
  (plugin/rule keys unchanged, snake_case) and serialized into JSON object strings by the config loader
  before reaching the plugins; plugin contracts are unchanged. The four `*-config` flag/env overrides
  (`-request-log-config` / `AIGATE_REQUEST_LOG_CONFIG` etc.) remain JSON object strings and keep the
  `flag > env > YAML > default` precedence. The four external JSON config-file entry points are removed:
  YAML keys `integrations.request-log.config-file`, `integrations.callback.config-file`,
  `integrations.memory.config-file` and `cluster.alerts.config-file`, flags `-request-log-config-file`,
  `-callback-config-file`, `-memory-config-file` and `-alert-config-file`, and environment variables
  `AIGATE_REQUEST_LOG_CONFIG_FILE`, `AIGATE_CALLBACK_CONFIG_FILE`, `AIGATE_MEMORY_CONFIG_FILE` and
  `AIGATE_ALERT_CONFIG_FILE`; `docs/alert-rules.example.json` is deleted, so the YAML leaf count goes
  64 → 60. Upgrade:
  move each JSON config file's content into the same YAML as an `integrations.*.config` /
  `cluster.alerts.config` nested mapping; old startup commands with the removed flags fail with an
  unknown-flag error and old YAML keys fail as unknown keys (never silently ignored). Omit
  `cluster.alerts.config` to keep the default alert rules, or write `rules: []` (or `config: {}`) to
  disable built-in alerting. Docs (`deploy*.md`, `request-log*.md`, `log-callback*.md`, `API*.md`),
  `README*.md` and `etc/aigate.example.yaml` updated; no new dependency, no schema/API/CLI change.
- **Shared proxy orchestration for passthrough ingresses and pre-call guardrails.**
  `internal/proxy/passthrough.go` now owns the single passthrough pipeline (quota/rate-limit
  admission, credential headers, SSRF outbound without redirects, streamed passthrough with metering
  before client writes, and usage accounting) for the Tools and custom-passthrough ingresses, which
  supply only their spec and meter adapter; per-entry failure handling and refund fallbacks have one
  implementation. `internal/proxy/precall.go` owns the shared `pre_call` guardrail flow (named-guardrail
  and session extraction, control-key stripping, `Before`, headers/events, block/error/mask branches and
  fail-closed) across chat, Messages, Responses and Gemini, keeping per-entry error bodies and body
  rebuilds in four adapters. Admission handles for quota and key rate limiting are unified behind one
  `admission` lease (`admitAndBind` / `admitQuotaBind`) so every ingress releases with one defer. No
  route, request/response contract, status code or error-body change.
- **Request-log page shows the Agent column and cache-hit ratio.** The WebUI request-log list
  gains an Agent column right after the time column (brand icon via the shared agent-icon resolver,
  agent name on hover, `—` when empty), the provider label moves from the downstream Model column
  to the Upstream model column (falling back to the row's `provider`), and the Token column appends
  the cache-hit percentage (`prompt_cache_read_tokens / prompt_tokens`) after the cached count.
  `RequestLogRow` gains `agent`, i18n adds `requestLogs.agent` (「智能体」 / "Agent"), and
  `docs/WEBUI.zh-CN.md` is updated.
- **WebUI migrated to Tencent TDesign.** Rebuilt console controls, overlays, tables and UI icons on `tdesign-react` and `tdesign-icons-react` while keeping existing light/dark/system themes and locale behavior. Charts stay on Recharts and the assistant markdown/input stack is unchanged; TDesign Chat is not adopted. `NOTICE` gains third-party attribution for the newly added TDesign npm components and their bundled transitive dependencies only; the historical npm/Go dependency inventory is out of scope and remains tracked separately. Verified with WebUI build, 1145 Vitest tests, 57 Playwright e2e cases, the Go `internal/webui` tests, Go build/vet and the SQLite e2e suite.
- **Memory bindings are now exceptions to default per-user mapping.** A key without a `memory_bindings` row resolves through its owner user's active `memory_user_mappings` triple instead of being unbound; `enabled=true` still overrides, `enabled=false` still turns memory off, and **deleting a binding now restores the default per-user mapping rather than disabling memory** (use `enabled=false` to disable). `MemoryCore` deployment docs updated: `memory-core-llm` dedicated key spec (`max_tokens: 0`, no rate limits, bound to the extraction model), Core LLM env is `MEMORY_LLM_*` (not `TDAI_LLM_*`), `llm.timeoutMs` `240000`, `max_teams_per_instance` / `max_users_per_instance` raising via `POST /v3/meta/config/instance/set`, member manual sync no longer needed; WebUI memory hint and API docs (`API*.md`) describe the resolution order and delete semantics.
- **Missing Redis fallback logs at INFO, not WARN.** When Redis is not configured, rate limiting and reversible tokenization falling back to per-instance in-memory storage are expected single-instance modes; their startup log lines moved from WARN to INFO (`ratelimit.New("")` and startup wiring).
- **Breaking: YAML master configuration is grouped into topic sections.** All 49 YAML keys
  moved from flat keys named after flags to nested paths under nine topics — `server`,
  `database`, `logging`, `limits`, `retention`, `security`, `integrations`, `cluster` and `mcp`
  (e.g. `db-dsn` → `database.dsn`, `log-level` → `logging.level`, `crypto-provider` →
  `security.crypto.provider`, `webhook-delivery-retention-days` →
  `retention.webhook-delivery-days`); the full 49-key mapping table is in `docs/deploy.md` /
  `docs/deploy.zh-CN.md`. Old flat keys are no longer accepted and refuse startup with an error
  naming the path (e.g. `addr` → `server.addr`). Command-line flags, `AIGATE_*` environment
  variables, precedence (flag > env > YAML > built-in default) and strict validation semantics
  are unchanged, and the four `*-config` options (`integrations.request-log.config`,
  `integrations.callback.config`, `integrations.memory.config`, `cluster.alerts.config`) remain
  JSON object strings. Both example configs (`etc/aigate.example.yaml`,
  `docs/aigate.example.yaml`) and the docs are updated. No new dependency and no version bump.

- **Admin Assistant chat timeline.** `GET /admin/assistant/sessions/{id}` now returns an ordered
  `timeline` array (same shape for active and finished runs) covering user messages, assistant text
  segments, tool calls with embedded approval/file/result data, fallback tool results/approvals/files,
  error and stopped markers, plus `active_run.last_event_seq` as the SSE resume cursor; `file_ready`
  and `secret_once` payloads gain an optional `tool_call_id` anchor (the file export tool result JSON
  also gains `query` so historical file cards can be rebuilt). The WebUI renders the assistant chat as
  a single auto-sticking timeline (approval/file/secret cards inline in their tool-call blocks) and
  subscribes from the detail cursor instead of replaying from `after=0`; legacy detail fields
  (`messages`/`approvals`/`cards`) and existing SSE events are unchanged. Docs (`API*.md`,
  `openapi.yaml` + embedded snapshot, `WEBUI.zh-CN.md`) updated; no schema change or new route.
- **Self-service "all models" key binding.** `POST`/`PUT /api/user/keys` now accept `bindings: [{"service_model_id": 0}]` ("all models") on the user plane, and the `/ui/my/keys` drawer exposes the 「所有模型」 / "All models" option (exclusive with positive model selections, editable on existing keys). The key sees exactly the owner's visible models: the member's `allowed_model_ids`, falling back to the owning group's effective allowlist, then to the parent group along the active ancestor chain, and to every enabled downstream model (including future ones) when no layer is set; runtime still narrows by that effective set. Every user-plane binding item must explicitly carry `service_model_id` (`400 service_model_id is required` when absent, so a misspelled field can never silently become a wildcard); mixing `0` with positive ids still returns `400`. Docs (`API*.md`, `openapi.yaml` + embedded snapshot, `WEBUI.zh-CN.md`) and tests updated; no schema change, no new route and no version bump.
- **Model capability declarations no longer constrain forwarding.** Provider-model `context_window` and `max_output_tokens` remain declarations surfaced via `GET /v1/models` but no longer affect request handling: chat / Messages / Responses / Gemini passthrough requests are no longer capped or default-filled from the model declaration, and fallback no longer skips candidates whose `context_window` is below the estimated history. Key `max_tokens` limits, `compat_options` (`default_max_output_tokens` / `max_output_tokens_limit`) and the Anthropic required `max_tokens` defaults are unchanged; DB columns, admin API fields and `/v1/models` output are unchanged. Docs (`API*.md`, `openapi.yaml` + embedded snapshot, `WEBUI.zh-CN.md`), WebUI copy and this changelog updated; no schema change, no new flag and no version bump.
- **Process logs are now configurable (default destination, format and level unchanged).** With no
  logging option set the gateway still writes `text` logs at `info` level to stderr, but
  `log-level`, `log-format`, `log-file` (built-in size rotation), `log-console`, `log-add-source`,
  `log-max-size-mb`, `log-max-backups` and `log-max-age-days` can now be set via flag, environment
  variable or YAML (`logging.level`, `logging.format`, `logging.file`, `logging.console`,
  `logging.add-source`, `logging.max-size-mb`, `logging.max-backups` and `logging.max-age-days`).
  `log-add-source` defaults to `true`, so each line now carries the caller `source` field.
- **Session identification settings tab and cleaned default rules.** The WebUI settings page gains a
  dedicated "Session Identification" / 「会话识别」 tab right after "Agent Identification": it edits the
  ordered `session_identify_rules` entries (`agent` optional and empty matching every Agent, `header` for
  the session identifier and `parent_header` for the parent session identifier, at least one header per
  rule, add/remove and move up/down) and saves only `session_identify_rules` via `PUT /admin/settings`,
  refreshing the draft from the response and keeping it on error; the Agent Identification tab keeps the
  identification rules and icons, workdir rules, tester and UA samples. The default session
  identification seed is trimmed from 41 to 17 rules: it adds the highest-priority `X-Aigate-Session-Id`
  global header, keeps only `X-Claude-Code-Session-Id` for Claude (dropping the `X-Claude-Code-Agent-Id`
  and `X-Claude-Code-Parent-Agent-Id` session/parent rules), scopes DSH headers to `dsh`, deduplicates
  the generic fallbacks, and removes the generic `X-Parent-Session-Id` fallback. On startup, stored rules
  that are still semantically equivalent to the legacy 41-rule default are automatically replaced by the
  new 17-rule default; administrator-customized rules and an explicit `[]` are left unchanged (compared
  canonically by `DecodeSessionRules`; order/Agent/header names count, header-name case, whitespace and
  field order do not). No new route, field or CLI command and no version bump.

- **Unified configuration precedence and help text.** Configuration is resolved as command-line
  flag > environment variable > YAML file > built-in default (previously flag > env > default),
  and `-config` is the only way to point at a configuration file (no implicit discovery). An
  invalid environment variable overridden by an explicit flag is no longer validated (previously
  all environment defaults were parsed and rejected regardless of flags); unoverridden invalid
  env/YAML values still refuse startup. The `-master-key`, `-previous-master-key` and
  `-migrate-encrypt` help strings no longer hardcode AES-256-GCM and describe migration of
  plaintext and legacy ciphertexts.
- **Generic turn inference and derived sessions.** Turn grouping now runs for all chat clients rather
  than only the known profiles: without a turn header, a chat request that is not auxiliary, is not a
  stateful Responses continuation (`previous_response_id` / `conversation`), and carries counted human
  user messages is grouped by its explicit session identifier (`settings.session_identify_rules` header
  rules plus request-body fallbacks) and the counted user-message sequence. Clients with no explicit
  session identifier (opencode without session headers, bare requests, and other clients outside the
  declared profiles) derive `aigate-auto:<first 32 hex of sha256(first counted user message)>` as their
  session identifier, and that derived session enters `sessions` / `GET /admin/usage/sessions` under an
  API-Key-scoped key. Codex `turn_id` grouping and the existing injection/auxiliary rules for DSH, omp,
  Claude Code CLI, pi, Kilo Code and Codex are unchanged; auxiliary requests, stateful Responses,
  non-chat ingresses and requests with no counted user messages remain `single`. Known limitation:
  derived identifiers collide on content — under one API key, different conversations with the same
  first counted user message merge into one session, and identical counted message sequences (for
  example repeated identical scripts) merge into one turn. A Codex request without `turn_id` that
  only continues a conversation via `previous_response_id` / `conversation` (stateful Responses) now
  classifies as `single`; the previous implementation inferred a turn from the request body. This
  change adds no route, parameter, field or CLI command; OpenAPI/API edits in this release are
  description-only.

- **Request log headers switch from allowlist to denylist.** `request_headers` and
  `response_headers` now record every request/response header as-is as a JSON object except
  credential headers (`Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, and any
  `*-key` / `*-token` / `*-secret` / `*-password` header) and transport/framing headers
  (`Connection`, `Keep-Alive`, `Proxy-Connection`, `TE`, `Trailer`, `Transfer-Encoding`,
  `Upgrade`, `Content-Length`), so custom client headers such as `x-opencode-session-id` are
  captured. No schema, UI or CLI change; existing rows are not backfilled.

- **Inline Agent icon configuration in identification rules.** The WebUI Settings Agent
  Identification tab now configures each Agent icon alongside the Agent name in each rule row:
  clicking the icon opens a floating picker with a large preview, built-in icon search, image
  upload (rasterized client-side) and restore-default. Icons stay keyed by Agent name, so rules
  sharing a name share one icon; the standalone icon profile panel is removed. Saving rules now
  submits the rules and the rule-derived, deduplicated icon profiles in one click (unreferenced
  profiles are dropped). The built-in icon library also gains the official `openclaw`, `hermes`
  and `antigravity` marks plus the `aigate` mark (the default icon for `aigate-assistant`).
  Frontend-only change; no backend, API, database or CLI change.

- The OpenAPI spec (`docs/openapi.yaml` and the byte-identical
  `internal/assistant/openapi_snapshot.yaml`) gains the three WebSocket `get:` paths, the two
  protocol enum values and `realtime` in the `mode` enums; its content hash therefore changes.
  **MCP OpenAPI-type tool authorisations carry the hash of the spec they were granted against and
  are fail-closed on mismatch** (`internal/mcp/openapi_auth.go`): re-check/re-grant affected
  key-level tool authorisations after upgrading. `docs/CLI.md` / `docs/CLI.zh-CN.md` keep their
  175-command tables (WebSocket data-plane ingresses have no CLI command).
- **Mixed-version rolling upgrades with realtime models.** Realtime protocols live in the existing
  `ai_model.protocol_type` JSON column, so no SQL migration is needed, but an old binary does not
  know `openai-realtime` / `gemini-live`: reading such a row silently yields an empty protocol set
  and writing it back through the normal create/update path fills in the default
  `openai-completions` protocol, silently downgrading the realtime model row. Do not edit provider
  models containing realtime protocols on old replicas during a rolling upgrade; upgrade all
  replicas first (or route realtime traffic and admin model edits only to upgraded replicas) and
  verify the protocol set after the rollout. The same caution applies to rollback.
- **Admin Assistant reviewer protocol filter relaxed.** `GET /admin/service-models` now reports
  `reviewer_compatible: true` whenever `protocols` contains `openai-completions` (previously every
  entry had to be `openai-completions`), and reviewer validation accepts enabled `chat` models
  whose candidate protocol set contains `openai-completions`. API docs and `openapi.yaml` updated.
- **Admin Assistant window layout refresh.** The floating assistant window now uses a single
  toolbar row for the model/status pill and icon-only New conversation, Conversations, Settings
  and Instructions actions (consistent 18px icon set), shows the conversation title and running
  state in a slim compact bar, moves the approval-mode selector into the composer footer, aligns
  message and composer paddings, centers full-screen message content, restyles tool-call and
  approval cards (stacked change rows, status callouts) and cleans up session drawer items (icon
  actions, tighter rows). The settings drawer groups status, chat models, approval/activation and
  dedicated API key cards with consistent field heights, a key property grid and icon action
  buttons; the key editor drawer follows the same spacing.
- **Admin Assistant chat and settings polish.** The floating chat window now uses a compact header
  with icon-only Settings/Instructions actions, shows the current conversation title and running
  state in compact mode, offers quick-start prompts in empty conversations and a Jump to latest
  button when the user scrolls up; message bubbles cap their width for readability. The settings
  drawer now presents an assistant status summary, sectioned cards, inline field validation with
  focus on the first invalid field, a fixed footer save action, and a clearer dedicated-key card.

### Fixed

- **Vercel AI SDK requests misidentified as agent `ai`.** The Vercel AI SDK sends `User-Agent` values such as
  `ai/6.0.356 ai-sdk/provider-utils/4.0.69 runtime/node.js/26`; with no specific rule the first-token catch-all
  recorded the agent as `ai`. Both default rule sets now include `(?i)^(?:ai|ai-sdk)(?:[/;(\s]|$)` mapped to the
  fixed name `ai-sdk` before the OpenClaw/Hermes prompt rules (12 default rules, 10 in the `agent_ua_rules` UA
  subset). On startup the engine replaces an unmodified legacy 11-rule default `agent_identify_rules` with the
  new 12-rule seed via compare-and-swap; custom, edited, or explicitly emptied (`[]`) configurations are untouched.
- **SQLite upgrades rebuild a legacy 5-column `uk_daily_usage` unique index.** GORM `AutoMigrate` does not alter an existing same-name index, so SQLite databases created before `group_id` joined `uk_daily_usage` rejected every quota-counted `UpsertDailyUsage` (`ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint`) and retried usage outbox rows until dead-lettering. `AutoMigrate` now rebuilds a subset-shaped `uk_daily_usage` transactionally into the 6-column key (idempotent; MySQL upgrades continue to use `sql/20261228-daily-usage-group-key.sql`).
- **Derived sessions and turns stay separated per Agent.** Without an explicit session identifier,
  the derived `aigate-auto:` session and inferred turn keys hashed only the API key and the first
  counted user message, so different Agents (for example QwenCode and pi) starting with the same
  first prompt under one API key were merged into one session and one turn and the turn row listed
  both Agents. The derivation now hashes the JSON array `[agent, first counted user message]`, so
  different Agents never merge while the same Agent and user message sequence still group as before;
  historical rows keep their stored keys (no backfill). Docs (`API*.md`, `openapi.yaml` + embedded
  snapshot, `WEBUI.zh-CN.md`) updated; no API/schema change and no version bump.

- **Admin Assistant refresh duplication and pinned bottom cards.** Refreshing or switching back to a
  running assistant session no longer duplicates already-persisted text (the stream resumes from
  `active_run.last_event_seq` and events already included in the detail snapshot are ignored), and
  approval cards, file cards, one-time plaintext cards, errors and stopped markers no longer stay
  pinned below the streaming output: they render in chronological order inside the single chat
  timeline (the fixed footer above the composer is removed) and auto-scroll keeps sticking to the
  bottom after window resize, minimize/restore and fullscreen changes.
