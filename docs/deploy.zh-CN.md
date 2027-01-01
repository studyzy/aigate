# 部署

[English](deploy.md) | [简体中文](deploy.zh-CN.md)

本文档说明如何运行 Tencent Cloud AIGate、完整的配置项参考、密钥加密、Docker 镜像、上游
SSRF 策略、可选的 MemoryCore 集成以及日常运维要点。项目概览见 [README](../README.zh-CN.md)。

网关是单二进制（内置 `/ui/` 管理台）。它需要一个数据库（本地用 SQLite，生产可用 MySQL、
PostgreSQL、人大金仓或 openGauss），以及到其转发目标模型端点的网络连通性（如配置了 webhook，
还需要到投递接收端的连通性）。

## 本地：SQLite

SQLite 用于本地开发与体验。它是单写数据库，无法以多副本方式部署。

```bash
make run
```

`make run` 会构建 `bin/aigate`，并以开发模式（`-dev`）基于 SQLite 文件启动：

```bash
bin/aigate -db-type sqlite -db-dsn aigate.db -init-admin-token dev-admin-token -dev
```

`-dev` 仅用于本地体验：它只放宽两项默认值——允许缺主密钥（明文存储 + 启动告警），且
`-allow-private-upstreams` 默认 `true`。`dev-admin-token` 是 `make run` 传入的本地开发
token，不是生产默认凭据；不传 `-init-admin-token` 时网关会自动生成管理员 token 并打印一次。

走 SQLite 时，网关在启动阶段自动建表，无需任何 schema 步骤。`make build` 单独产出
二进制，`make test` 运行单测。执行 `bin/aigate -version` 会在不触碰数据库的情况下
打印版本号、commit、构建时间与 Go 版本。

## 生产：MySQL

MySQL 是默认的生产数据库；PostgreSQL 协议族（PostgreSQL、人大金仓、openGauss）见下一节。
Schema 由外部显式管理：网关**不会**对 MySQL 做自动迁移，因此必须先导入 `sql/init.sql`。

```bash
# 1) 建库
mysql -h 127.0.0.1 -P 3306 -u root \
  -e "CREATE DATABASE aigate DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;"

# 2) 导入 schema
mysql -h 127.0.0.1 -P 3306 -u root aigate < sql/init.sql
```

`sql/init.sql` 会创建全部表（共 60 张：`users`、`user_sessions`、`oidc_login_states`、`ai_model`、`api_keys`、
`llm_usage_logs`、`quota_buckets`、`quota_reservations`、`quota_reservation_items`、
`usage_outbox`、`daily_usage_summaries`、`daily_usage_models`、`daily_usage_keys`、
`daily_usage_users`、`daily_usage_groups`、`daily_usage_agents`、`daily_usage_errors`、`user_groups`、`user_group_admins`、
`user_project_admins`、`settings`、`credentials`、`webhooks`、`webhook_deliveries`、`response_states`、`ai_model_prices`、
`ai_model_price_rates`、`ai_model_price_corrections`、`billing_calendar`、`currency_rates`、`ai_model_targets`、
`api_key_service_models`、`api_key_model_rate_limits`、`mcp_servers`、`api_key_mcp_servers`、`mcp_tool_calls`、
`agents`、`api_key_agents`、`agent_calls`、`memory_bindings`、`guardrails`、`guardrail_bindings`、`guardrail_runs`、`agent_context_policies`、
`admin_audit_logs`、`quota_soft_alerts`、`quota_requests`、`notifications`、`agent_ua_samples`、`agent_profiles`、`sessions`、`turns`、`finops_alert_overrides`、`finops_alert_states`、`assistant_config`、`assistant_sessions`、`assistant_runs`、`assistant_session_events`、`assistant_run_events`、`assistant_approvals`），
并写入单例 `settings` 行，作为全局默认值的承载。
`ai_model` 一张表同时承载上下游模型行，由 `model_type` 区分（`up` 上游部署、`down` 公开下游名），
协议列为 `protocol_type`（`up` 行存 JSON 字符串数组，`down` 行为空串）；`ai_model_targets` 是路由关联边（`router_id` 必须是
`down` 行，`upstream_id` 可以是 `up` 或 `down` 行），`api_key_service_models` 是密钥可见性（列
`model_id`）；`api_key_model_rate_limits` 是密钥 × 下游模型的限流配置；
`ai_model_price_rates` 是价目扩展费率行、`ai_model_price_corrections` 是价目纠错审计。三张 `mcp_*` 是 MCP 网关的服务器注册表、密钥级授权与
工具调用审计（见 [docs/mcp.zh-CN.md](mcp.zh-CN.md)）；三张 Agent 网关表（`agents`、`api_key_agents`、
`agent_calls`）分别是其登记表、密钥级授权与调用审计；三张 `guardrail*` 是护栏引擎的配置、
绑定与运行审计（见 [docs/guardrail.zh-CN.md](guardrail.zh-CN.md)）。
`quota_buckets`、`quota_reservations`、`quota_reservation_items` 与 `usage_outbox` 是持久配额
预占账本与用量派生投影 outbox（见「用量必须入账与配额硬上限」）；`llm_usage_logs.usage_id`
是记账幂等键。`quota_requests` / `quota_soft_alerts` 承载配额提额申请与软预算去重，
`notifications` 承载通知/SMTP，`agent_ua_samples` 为观察到的 User-Agent 样本，`user_sessions`
为 WebUI 登录会话，`user_project_admins` 为项目管理员 RBAC，`finops_alert_overrides` /
`finops_alert_states` 为 FinOps 告警覆盖与去重状态；`memory_bindings` 承载 API Key 到 Agent Memory
身份的映射（见「MemoryCore 集成」）。

然后用 DSN 启动网关。DSN 采用 `go-sql-driver/mysql` 格式，且必须保留
`parseTime=True`：

```bash
bin/aigate \
  -db-type mysql \
  -db-dsn 'user:password@tcp(127.0.0.1:3306)/aigate?charset=utf8mb4&parseTime=True&loc=Local' \
  -timezone Asia/Shanghai \
  -init-admin-token '<引导管理员 token>' \
  -master-key '<64 hex 或 base64 主密钥>'
```

DSN 结构为 `user:password@tcp(host:port)/database?params`。请保留 `parseTime=True`
以保证时间列正确扫描，并设置 `charset=utf8mb4`。

schema 变更需在 GORM 模型与 `sql/init.sql` 两处同步（`init.sql` 是全新安装的单一
事实源）：直接修改 `sql/init.sql`。**0.3.0 不提供从 0.2.x 的就地升级**：既有
MySQL 实例（0.2.x 及更早）请先备份，再按新的 `sql/init.sql` 重新初始化并重新创建业务数据
（模型、路由、密钥、价格等）；旧库无法原地推导合并后的 `ai_model` 表、软删除列、限流表与纳元化列。
SQLite 开发库由启动时 AutoMigrate 重建（删除旧数据库文件）。0.3.0 相对 0.2.x 仅支持全新安装：截至
0.3.0 的增量脚本（含仅适用于 pre-0.3.0 实例的 `sql/20261216-rate-limit.sql`）不得对 0.3.0
schema 执行。增量升级脚本见 `CHANGELOG.md` 的 0.3.0 → Database migration 段；用更新后的
`sql/init.sql` 全新安装的实例已包含所有列与表。
0.4.0 变更的增量脚本记录在 `CHANGELOG.md`（0.4.0 → Breaking 与 0.4.0 → Database migration）：
例如 `sql/20261226-quota-accounting.sql` 增加 `llm_usage_logs.usage_id` 与四张配额/outbox 表，
`sql/20261227-finops.sql` 增加 FinOps 设置列与表，`sql/20261228-memory-bindings.sql` 创建
`memory_bindings` 表。用更新后的 `sql/init.sql` 全新安装的实例已包含这些结构，不得再执行这些脚本；
`sql/20261228-mcp-openapi.sql` 为 `mcp_servers` 增加 `spec_path` / `base_url` / `source` 三列；
`sql/20261229-usage-sessions.sql` 为 `llm_usage_logs` 增加 `session_key` / `session_id` 两列与
`idx_llm_usage_logs_session_key` 索引，供用量页会话特性使用；`sql/20261230-agent-workdir.sql` 为
`llm_usage_logs` 增加 `work_dir` 列、为 `settings` 增加 `agent_workdir_rules` 列并创建
`session_workdirs` 表（见「工作目录识别 schema 升级（仅 MySQL）」）；`sql/20261230-session-identify.sql` 为
`settings` 增加 `session_identify_rules` 列、创建 `sessions` 表，把旧 `session_workdirs` 与历史
`llm_usage_logs` 会话迁移进 `sessions` 后删除旧表（见「会话识别 schema 升级（仅 MySQL）」）；
`sql/20261230-turns.sql` 创建 `turns` 表（`CREATE TABLE IF NOT EXISTS` 可重复执行，与其它
`20261230` 脚本无顺序依赖，可在升级前任意时点执行；新表本轮只写不读、不回填历史行；SQLite 由
AutoMigrate 自动建表）；`sql/20261230-custom-api-passthrough.sql` 为 `ai_model_prices` 增加自定义计价列
（`pricing_mode`、`unit_price_nanos`、`usage_field`、`usage_aggregate`）并为 `llm_usage_logs` 增加
`usage_quantity` 列（高流量表不加 `AFTER`），仅用于升级、不可重复执行，与其它 `20261230` 脚本无顺序依赖；
`sql/20261230-agent-proxy.sql` 为 `settings` 增加 `proxy_hosts`、`proxy_ca_cert`、`proxy_ca_key`
三列（`ALTER TABLE ... ADD COLUMN` 不可重复执行；全新安装的 `sql/init.sql` 已包含，不得再执行；
见「Agent 透明代理（HTTPS 前向代理）」）。
`sql/20261231-audio-endpoints.sql` 为 `ai_model_prices` 增加 5 个音频基础价列
（`base_input_character_nanos`、`base_input_audio_nanos`、`base_output_audio_nanos`、
`base_input_second_nanos`、`base_output_second_nanos`），并为 `llm_usage_logs` 增加 4 个音频计量列
（`input_characters`、`prompt_audio_tokens`、`completion_audio_tokens`、`input_audio_seconds`；
高流量表不加 `AFTER` 子句）。`ALTER TABLE ... ADD COLUMN` 不可重复执行；全新安装的 `sql/init.sql`
已包含这些列，不得再执行该脚本（SQLite 由 AutoMigrate 自动加列）。
`sql/20261231-quota-sum-indexes.sql` 为 `llm_usage_logs` 增加 4 个配额窗口 token 求和覆盖复合索引
（`idx_llm_usage_quota_api_key` / `_user` / `_group` / `_provider_model`，列序均为
`(<作用域列>, count_toward_quota, created_at, total_tokens)`；高流量表不加 `AFTER` 子句，保留原有单列索引）。
`ALTER TABLE ... ADD KEY` 不可重复执行；全新安装的 `sql/init.sql` 已包含这些索引，不得再执行该脚本
（SQLite 由 AutoMigrate 自动建索引）。

## 生产：人大金仓 / openGauss

人大金仓（`-db-type kingbase`）与 openGauss（`-db-type opengauss`）属于 PostgreSQL 协议族，
共用基于纯 Go 驱动 `gorm.io/driver/postgres`（pgx）的同一套 GORM 方言路径；`-db-type postgres`
选择官方 PostgreSQL（e2e/CI 矩阵以 PostgreSQL 16 验证），供 CI 与直连 PostgreSQL 使用。

Schema 由外部显式管理：网关**不会**对人大金仓、openGauss 或 PostgreSQL 做自动迁移，因此必须
先导入 `sql/init-postgres.sql`。它是 PostgreSQL 协议族全新安装的单一事实源：以幂等
`CREATE TABLE IF NOT EXISTS` 创建全部 60 张表并写入单例 `settings` 行。不要把 MySQL 的
`sql/init.sql` 导入这些数据库。

```bash
# 人大金仓（PostgreSQL 兼容模式）
ksql -h 127.0.0.1 -p 54321 -U system -d test -c "CREATE DATABASE aigate;"
ksql -h 127.0.0.1 -p 54321 -U system -d aigate -f sql/init-postgres.sql

# openGauss（A 兼容模式）
gsql -h 127.0.0.1 -p 5432 -U gaussdb -d postgres -c "CREATE DATABASE aigate;"
gsql -h 127.0.0.1 -p 5432 -U gaussdb -d aigate -f sql/init-postgres.sql
```

然后用 PostgreSQL DSN 启动网关（URL 形式 `postgres://user:password@host:port/database?sslmode=disable`，
也支持键值形式 `host=... port=... user=... password=... dbname=... sslmode=disable`）：

```bash
bin/aigate \
  -db-type kingbase \
  -db-dsn 'postgres://user:password@127.0.0.1:54321/aigate?sslmode=disable' \
  -timezone Asia/Shanghai \
  -init-admin-token '<引导管理员 token>' \
  -master-key '<64 hex 或 base64 主密钥>'

bin/aigate \
  -db-type opengauss \
  -db-dsn 'postgres://user:password@127.0.0.1:5432/aigate?sslmode=disable' \
  -timezone Asia/Shanghai \
  -init-admin-token '<引导管理员 token>' \
  -master-key '<64 hex 或 base64 主密钥>'
```

**支持基线。** 人大金仓使用 PostgreSQL 兼容模式，openGauss 使用 A 兼容模式，各自主流稳定版；
实际验收版本记录在下方「真机验收」表中。CI 的 e2e 矩阵用官方 PostgreSQL 16 兜底该方言路径，
不等于对国产库的真机验收。真机验收命令：

```bash
AIGATE_E2E_DB_TYPE=kingbase AIGATE_E2E_DSN='postgres://...' bash test/e2e/run.sh
AIGATE_E2E_DB_TYPE=opengauss AIGATE_E2E_DSN='postgres://...' bash test/e2e/run.sh
```

**已知差异。**

- **大小写敏感。** 人大金仓 / openGauss 按各自默认的大小写敏感排序规则运行，与 MySQL 的
  `utf8mb4_unicode_ci` 大小写不敏感语义不同（与 SQLite 开发库一致）。因此 `Foo@example.com`
  与 `foo@example.com` 可并存为两个用户，重名判定也与 MySQL 不同；需要与 MySQL 完全一致的
  大小写语义不在本轮支持范围内。
- **UPSERT。** openGauss 不支持 PostgreSQL 的 `ON CONFLICT`；网关把 GORM 的 UPSERT 子句改写为
  openGauss 支持的 `ON DUPLICATE KEY UPDATE` 形式（人大金仓走标准 PostgreSQL 路径）。
- **软删唯一性。** 与 MySQL 一样使用生成列（`users.active_username_key`、`ai_model.active_name_key`）
  上的唯一约束，定义在 `sql/init-postgres.sql` 中。

### 真机验收

人大金仓与 openGauss 必须在真实实例上用全量 e2e 验收
（`AIGATE_E2E_DB_TYPE=kingbase|opengauss AIGATE_E2E_DSN='postgres://...' bash test/e2e/run.sh`），
并把版本、兼容模式、日期与结果写入下表。在结果填写前，这两种 `-db-type` **不是**已验收的
生产支持目标，不得对外表述为已验收支持；CI 的 PostgreSQL 16 覆盖的只是 PostgreSQL 方言路径。

| 数据库 | 版本 | 兼容模式 | 日期 | 结果 |
|--------|------|----------|------|------|
| 人大金仓 | — | PostgreSQL 兼容模式 | — | 待真机验收 |
| openGauss | — | A 模式 | — | 待真机验收 |

## 配置项

每项配置都同时提供命令行 flag、`AIGATE_*` 环境变量与 YAML 配置键，优先级为：
**flag > 环境变量 > YAML 配置文件 > 内置默认值**（见下文「YAML 配置文件」）。配置在启动阶段校验；非法取值（未知 `db-type`、非法
`timezone`、`usage-buffer < 1`、`webhook-buffer < 1`、保留天数超出 `0`..`36500`
（`webhook-delivery-retention-days`、`response-retention-days`、`mcp-call-retention-days`、
`agent-call-retention-days`、`guardrail-run-retention-days` 或 `notification-retention-days`）、
`max-request-body-mb` 超出 `1`..`1024`、`upstream-max-idle-conns-per-host` 超出 `1`..`1024`、`response-background-timeout` 非正数、`redis-url` 非法、`quota-exceeded-status` 非
429/403、`quota-fail-open` 非布尔值、`addr`/`db-dsn` 为空、`proxy-addr` 非空时代理 CA 加载/解密失败、`debug-addr` 非回环 IP 字面量/主机名/通配地址或端口非法、`request-log`/`callback` 为空或其配置对象非法（含 `-alert-config`）、不支持的 `-memory` 模式或非法记忆配置对象、主密钥格式错误、未传 `-dev` 时缺主密钥、只配 `-previous-master-key` 而无 `-master-key`、`-migrate-encrypt` 未配主密钥、`crypto-provider` 不是 `international`/`gm`、`log-level`/`log-format` 非法、`log-max-size-mb`/`log-max-backups`/`log-max-age-days` 越界、`log-slow-sql-threshold-ms` 为负数、`log-file` 空白路径或非普通文件、`log-console=false` 且无 `log-file`、打开 `log-file` 失败、YAML 未知键（含值为 `null` 的未知键）、YAML 已知键值为 `null` 或类型不符、YAML 语法错误或文件缺失）会让进程直接退出，而不是静默兜底。被显式命令行 flag 覆盖的非法环境变量不再校验（例如同时传 `-response-background-timeout 90s` 与 `AIGATE_RESPONSE_BACKGROUND_TIMEOUT=bad` 可正常启动）；未被更高优先级覆盖的非法环境变量与 YAML 值仍拒绝启动。

| Flag | 环境变量 | 默认值 | 校验 / 说明 |
|------|----------|--------|-------------|
| `-config` | `AIGATE_CONFIG` | （空） | YAML 总配置文件路径；为空则不解析任何配置文件（不隐式发现 `aigate.yaml` 等）。指定后文件缺失/不可读、YAML 语法错误、未知键（含值为 `null` 的未知键）、已知键值为 `null` 或类型不符都会拒绝启动；`config` 不能写入 YAML。见「YAML 配置文件」。 |
| `-addr` | `AIGATE_ADDR` | `:8080` | 监听地址，不能为空。 |
| `-proxy-addr` | `AIGATE_PROXY_ADDR` | （空） | Agent HTTPS 透明代理监听地址；为空（默认）时关闭，不监听、不生成 CA、无新增启动依赖；非空时额外启动独立代理监听（仅代理语义，不暴露管理面/数据面/WebUI 路由），启动日志输出 `agent proxy listening`（带 `addr`）。**只应绑定受信内网地址，不要暴露公网**；代理 URL 为 `http://`，Basic 凭据明文经内网一跳。CA 生成与失败拒绝启动见下文「Agent 透明代理（HTTPS 前向代理）」。 |
| `-debug-addr` | `AIGATE_DEBUG_ADDR` | （空） | pprof 调试 HTTP 服务监听地址；为空（默认）时关闭。非空仅接受回环 IP 字面量（`127.0.0.0/8` 或 `::1`）加端口 `0`..`65535`（端口 `0` 表示随机分配），如 `127.0.0.1:6060`；拒绝 `:6060`、`0.0.0.0`、`[::]`、`localhost` 及域名。使用独立 `http.ServeMux` 只暴露 `/debug/pprof/*`（不含 `/healthz` 与业务路由），随网关优雅停机。 |
| `-db-type` | `AIGATE_DB_TYPE` | `sqlite` | 取值 `sqlite`、`mysql`、`postgres`、`kingbase` 或 `opengauss`。 |
| `-db-dsn` | `AIGATE_DB_DSN` | `aigate.db` | SQLite 文件路径、MySQL DSN 或 PostgreSQL DSN（`postgres`、`kingbase`、`opengauss`），不能为空。 |
| `-dev` | `AIGATE_DEV` | `false` | 开发模式。只放宽两项默认值：允许缺主密钥（明文存储 + 启动告警），`-allow-private-upstreams` 默认 `true`；其余一律严格，显式 flag/环境变量仍优先。不要用于生产。 |
| `-timezone` | `AIGATE_TIMEZONE` | `Asia/Shanghai` | IANA 名称，用于配额窗口与日聚合标签；必须可加载。 |
| `-usage-buffer` | `AIGATE_USAGE_BUFFER` | `256` | 已废弃（no-op），仅为向后兼容保留。仍会解析并校验 >= 1；用量已改为同步记账，不再使用该队列。 |
| `-webhook-buffer` | `AIGATE_WEBHOOK_BUFFER` | `256` | webhook 事件投递队列容量，须 >= 1；非法取值在启动阶段直接拒绝，不做静默归一。 |
| `-webhook-delivery-retention-days` | `AIGATE_WEBHOOK_DELIVERY_RETENTION_DAYS` | `7` | `webhook_deliveries` 记录的保留天数（`0` = 永久保留）；投递器启动时清理一次、此后每小时清理过期记录；须 >= 0 且 <= 36500。 |
| `-allow-response-storage` | `AIGATE_ALLOW_RESPONSE_STORAGE` | `true` | 站点级 Responses 存储开关。为 `false` 时全部请求按 `store:false` 处理，`store` / `previous_response_id` / `conversation` / `background` 一律返回 `400`（显式 `store:true` 明确拒绝，不静默改写）。 |
| `-response-retention-days` | `AIGATE_RESPONSE_RETENTION_DAYS` | `7` | `response_states` 记录的保留天数（`0` = 永久保留）；网关启动时清理一次、此后每小时清理过期记录；须 >= 0 且 <= 36500。 |
| `-response-background-timeout` | `AIGATE_RESPONSE_BACKGROUND_TIMEOUT` | `30m` | `background:true` 任务的总时长上限；超时或进程重启遗留的行被置为 `failed`；须为正数。 |
| `-max-request-body-mb` | `AIGATE_MAX_REQUEST_BODY_MB` | `200` | 数据面（`/v1/*`）请求体上限（MiB，1–1024）。默认 200 MiB 已覆盖 Codex 等每轮携带完整历史与截图的 Agent 客户端；管理面与用户面固定 1 MiB。 |
| `-upstream-max-idle-conns-per-host` | `AIGATE_UPSTREAM_MAX_IDLE_CONNS_PER_HOST` | `32` | 共享上游 HTTP Transport 连接池的单主机最大空闲连接数（1–1024）。启动时首次上游调用前生效。 |
| `-upstream-http2` | `AIGATE_UPSTREAM_HTTP2` | `false` | 共享上游 Transport 是否对 HTTPS 上游启用 HTTP/2；须为布尔值，默认 `false` 保持 HTTP/1.1。 |
| `-quota-exceeded-status` | `AIGATE_QUOTA_EXCEEDED_STATUS` | `429` | 仅支持 `429` 或 `403`；配额校验拒绝请求时使用的状态码。 |
| `-quota-fail-open` | `AIGATE_QUOTA_FAIL_OPEN` | `false` | 配额预占基础设施失败（如数据库错误）时默认 fail-closed 返回 `503`；置 `true` 时仅告警并放行请求（不保留预占）。配额超限仍照常拒绝。须为布尔值。 |
| `-redis-url` | `AIGATE_REDIS_URL` | （空） | 限流与路由运行态（在途、延迟、健康冷却）共用的 Redis 连接串：`redis://` 或 `rediss://`（如 `redis://user:pass@host:6379/0`）。为空则用进程内限流器且路由指标仅在单实例生效，**只对单实例有效**；生产多副本**必须**配置 Redis，否则各副本各算各的、各自按本实例状态路由。非法 URL 拒绝启动（`invalid redis-url: ...`）；启动时 Ping 失败只告警。见「限流」与「路由运行态指标」。 |
| `-init-admin-token` | `AIGATE_INIT_ADMIN_TOKEN` | （空） | 引导管理员 token；为空表示「自动生成并打印一次」。 |
| `-allow-private-upstreams` | `AIGATE_ALLOW_PRIVATE_UPSTREAMS` | `false`（`-dev` 下 `true`） | 是否放行私网/回环上游。未传 `-dev` 时默认 `false`（拒绝）；显式写 `true` 或使用 `-dev` 才放行。显式 flag/环境变量/YAML 键始终优先于模式默认。见「上游 SSRF 策略」。 |
| `-crypto-provider` | `AIGATE_CRYPTO_PROVIDER` | `international` | 加密算法提供者：`international`（AES-256-GCM / SHA-256 / HMAC-SHA256）或 `gm`（SM4-GCM / SM3 / HMAC-SM3）；同时作用于落盘加密与 webhook 签名。其它取值拒绝启动。见「密钥加密」。 |
| `-master-key` | `AIGATE_MASTER_KEY` | （空） | 加密主密钥（算法按 `-crypto-provider` 选择：`international` 为 AES-256-GCM，`gm` 为 SM4-GCM）：64 位 hex 或 base64（解码后 32 字节）；`gm` 下 16 字节 SM4 密钥由同一把主密钥经 HKDF-SM3 派生。**未传 `-dev` 时为必填**：两者皆无时进程拒绝启动。`-dev` 下为空则禁用加密（明文存储 + 启动告警）。敏感值建议用环境变量或 `-master-key` 传入。见「密钥加密」。 |
| `-previous-master-key` | `AIGATE_PREVIOUS_MASTER_KEY` | （空） | 轮换窗口期的旧主密钥。需同时配置 `-master-key` 且必须与之不同。设置后启动即后台轮换六列密文为当前主密钥与当前算法；清完旧 tokenvault 条目后才能移除。仅切换 `crypto-provider` 而主密钥不变时不会自动轮换，需执行 `-migrate-encrypt`。见「密钥加密」。 |
| `-migrate-encrypt` | `AIGATE_MIGRATE_ENCRYPT` | `false` | 一次性启动开关：把存量明文与旧密钥/旧算法密文（`enc:v1:`、旧密钥 `enc:v2:`、与当前算法不符的密文）转换/重加密为当前主密钥与当前算法的目标密文（覆盖六列）后退出（不起服务）；`failed > 0` 时以失败退出。需同时配置 `-master-key`。见「密钥加密」。 |
| `-request-log` | `AIGATE_REQUEST_LOG` | `none` | 请求日志实现：`none`（默认，关闭）、`sqlite`、`postgres`、`mysql`、`es` 或 `cls`；未知名字在启动阶段拒绝。启用后注册 `GET /admin/request-logs` 与 `GET /admin/request-logs/{id}`。 |
| `-request-log-config` | `AIGATE_REQUEST_LOG_CONFIG` | （空） | flag/env 为 JSON 对象字符串，覆盖 YAML 对应 `integrations.request-log.config` 嵌套配置；非空时必须是合法 JSON 对象。 |
| `-callback` | `AIGATE_CALLBACK` | `none` | 日志回调实现：`none`（默认，关闭）、`langfuse` 或 `langfuse_otel`；未知名字在启动阶段拒绝。 |
| `-callback-config` | `AIGATE_CALLBACK_CONFIG` | （空） | flag/env 为 JSON 对象字符串，覆盖 YAML 对应 `integrations.callback.config` 嵌套配置；非空时必须是合法 JSON 对象。 |
| `-memory` | `AIGATE_MEMORY` | `none` | Agent Memory（MemoryCore）集成模式：`none`（默认，关闭）或 `core`；其它取值在启动阶段拒绝。见「MemoryCore 集成」。 |
| `-memory-config` | `AIGATE_MEMORY_CONFIG` | （空） | flag/env 为 JSON 对象字符串，覆盖 YAML 对应 `integrations.memory.config` 嵌套配置；非空时必须是合法 JSON 对象。**不要把 Core token 写在这里**——请在配置里用 `credential_id` 引用凭据。 |
| `-mcp-call-retention-days` | `AIGATE_MCP_CALL_RETENTION_DAYS` | `30` | `mcp_tool_calls` 审计行的保留天数（`0` = 永久保留）；启动时清理一次、此后每小时清理；须 >= 0 且 <= 36500。 |
| `-mcp-openapi-manifest` | `AIGATE_MCP_OPENAPI_MANIFEST` | （空） | 启动期读一次的本地清单文件，用于同步 `transport=openapi` 的 MCP 服务器（审计 actor=`system/startup`）；为空不做启动同步。清单属于受信配置：**能写清单 = 能决定出站目标与凭据绑定**；启动时要求绝对路径（`config.validate()` 拒绝相对清单路径），且经 `Lstat` 必须是常规文件、非符号链接、非 world-writable、属主与进程 euid 一致（非 root 时），并按 1 MiB 有界读取（超限即拒绝，不静默截断）。条目的 `enabled` 省略即 `false`（fail-closed），需显式写 `enabled: true`。 |
| `-mcp-openapi-spec-root` | `AIGATE_MCP_OPENAPI_SPEC_ROOT` | （空） | 本地 `spec_path` 的受信绝对根目录（须存在、非符号链接、非 `/`、非 world-writable）；为空时只接受 `http(s)://` 形式的规格位置，拒绝本地路径。 |
| `-agent-call-retention-days` | `AIGATE_AGENT_CALL_RETENTION_DAYS` | `30` | `agent_calls` 审计行的保留天数（`0` = 永久保留）；启动时清理一次、此后每小时清理；须 >= 0 且 <= 36500。 |
| `-guardrail-run-retention-days` | `AIGATE_GUARDRAIL_RUN_RETENTION_DAYS` | `0` | `guardrail_runs` 运行记录的保留天数（`0` = 永久保留）；启动时清理一次、此后每小时清理；须 >= 0 且 <= 36500。 |
| `-notification-retention-days` | `AIGATE_NOTIFICATION_RETENTION_DAYS` | `90` | `notifications` 记录的保留天数（`0` = 永久保留）；通知服务启动时清理一次、此后每小时清理；须 >= 0 且 <= 36500。 |
| `-alert-config` | `AIGATE_ALERT_CONFIG` | （空） | flag/env 为 JSON 对象字符串，覆盖 YAML `cluster.alerts.config` 嵌套配置；非空时必须是合法 JSON 对象，规则取值非法拒绝启动。 |
| `-log-level` | `AIGATE_LOG_LEVEL` | `info` | 进程日志级别：`debug`、`info`、`warn` 或 `error`（区分大小写）；空串或其它取值拒绝启动。`info` 及以上不输出 Debug；`debug` 会打开生产代码 31 处 `Debug` 调用点，日志量会明显放大，建议仅排障时短时开启。见「日志输出与部署形态」。 |
| `-log-format` | `AIGATE_LOG_FORMAT` | `text` | 进程日志格式：`text` 或 `json`；其它取值（含空串）拒绝启动。K8s Pod 交采集器 / `kubectl logs` 推荐 `json`（单行可解析）。 |
| `-log-file` | `AIGATE_LOG_FILE` | （空） | 进程日志文件路径；空 = 不写文件（仅 stderr）。非空必须是普通文件路径：空白路径、符号链接、目录、设备文件等非普通文件及打开失败均拒绝启动；父目录不存在时自动创建（0755），文件以追加方式打开（0640）；相对路径相对进程工作目录，建议绝对路径。非空且 `log-console` 为 `true` 时同时写 stderr 与文件；只写文件置 `log-console=false`。同一文件只允许一个进程写；内置轮转与外部 logrotate 二选一。见「日志输出与部署形态」。 |
| `-log-console` | `AIGATE_LOG_CONSOLE` | `true` | 是否写 stderr；`false` 且 `log-file` 为空视为无日志输出，启动期拒绝。 |
| `-log-add-source` | `AIGATE_LOG_ADD_SOURCE` | `true` | 是否输出调用点 `source` 字段（text 为 `source=file:line`，json 为 `source.function/file/line`）；会略微增加单行体积，不需要可设 `false`。 |
| `-log-max-size-mb` | `AIGATE_LOG_MAX_SIZE_MB` | `100` | 单个日志文件的内置轮转大小上限（MiB）：`0` = 关闭内置轮转（单文件无限追加，交给外部 logrotate；此时 `log-max-backups` 与 `log-max-age-days` 不生效），否则 `1`..`10240`；负值或越界拒绝启动。启用时磁盘占用上限 ≈ `(log-max-backups + 1) × log-max-size-mb`（默认 ≈ 400 MiB）；仅在配置了 `log-file` 时生效。 |
| `-log-max-backups` | `AIGATE_LOG_MAX_BACKUPS` | `3` | 轮转保留的旧日志份数：`0`..`100`，`0` = 轮转时丢弃旧文件、不保留备份；越界拒绝启动。仅在 `log-file` 非空且 `log-max-size-mb` > 0（内置轮转开启）时有意义。 |
| `-log-max-age-days` | `AIGATE_LOG_MAX_AGE_DAYS` | `0` | 旧日志备份按天清理阈值：`0` = 不按时间清理，`1`..`3650` = 启动与每次轮转后按 mtime 删除超过该天数的备份；越界拒绝启动。仅在 `log-file` 非空且 `log-max-size-mb` > 0（内置轮转开启）时有意义。 |
| `-log-slow-sql-threshold-ms` | `AIGATE_LOG_SLOW_SQL_THRESHOLD_MS` | `200` | GORM 慢 SQL 日志阈值（毫秒）：执行耗时超过该值的 SQL 以 WARN 记录（参数不回填，SQL 执行错误始终记录）；`0` = 关闭慢 SQL 日志；负值拒绝启动。 |

请求日志插件**默认关闭**；核心存储 schema 未变，启用**不需要 SQL 迁移**。实现专属配置
（含 ES/CLS 凭据）放在 0600 权限 YAML 总配置文件的 `integrations.request-log.config` 嵌套段（或
`AIGATE_REQUEST_LOG_CONFIG` 环境变量），避免凭据出现在进程命令行，见 [docs/request-log.zh-CN.md](request-log.zh-CN.md)。

启用 `-request-log=es`（`timeout` 默认 `5s`）或 `-request-log=cls`（`timeout` 默认 `10s`）时，
**网关启动之前**对应后端必须可达、索引必须可用或可创建：`Init` 在启动时探测/创建索引，
失败即拒绝启动。而运行期故障只产生告警，绝不阻塞数据面。

日志回调同样**默认关闭**（`-callback=none`），启用 `-callback=langfuse` 时按请求向 Langfuse
异步投递 trace/generation，配置说明（含凭据文件、覆盖范围与限制）见
[docs/log-callback.zh-CN.md](log-callback.zh-CN.md)。自建的 Langfuse v4 `events_only` 部署
（如 docker-compose 部署）请改用 `-callback=langfuse_otel`（OTLP 端点）：旧摄取端点在此类部署
下只接受 score，返回 207 且每条事件 400，trace/generation 全被拒；两个实现配置键相同，凭据
文件同一份即可。

Agent Memory（MemoryCore）注入同样**默认关闭**（`-memory=none`），数据面行为不变，也不会发起任何
Core 调用。启用 `-memory=core` 后，网关在推理前读取记忆、在完成后异步回写对话；Core 侧要求、配置项
与验收命令见下文「MemoryCore 集成」。

`-init-admin-token` 只在尚不存在管理员时生效。若管理员已存在，该 flag 被忽略并记
一条日志。token 以哈希入库，明文不落库。

`-version`（或 `--version`）会在任何配置/数据库动作之前打印多行构建信息
（`Tencent Cloud AIGate <版本号>`、`commit`、`dirty`、`build time`、`go version`）并退出；
它不接受其它 flag。同样的数据在运行时由 `GET /version` 提供（见 `API.zh-CN.md`），
额外包含 `started_at` 与 `features`（例如 `features.request_logs`，表示可选能力是否启用）。

各字段的取值方式：

- `version` 由构建期注入。`make build` 使用 `git describe --tags --always --dirty`，
  因此本地构建可能是 `v0.1.0-59-g6d75021-dirty` 而不是裸的 `v0.1.0`；Docker 镜像取
  `--build-arg VERSION=...`（CI 传 tag 名）。两种形式都不是严格 SemVer，不要按
  SemVer 解析 `version`；判断工作区是否有未提交改动请看独立的 `dirty` 字段。
- `commit` / `build_time` 未注入时取自 Go 工具链写入的 VCS 元数据。
- `dirty` 只对直接在工作区构建出的二进制有意义。Docker 与 CI 构建复制的是干净树，
  恒为 `false`。

### YAML 配置文件

`-config <path>`（或 `AIGATE_CONFIG`）可指定一份 YAML 总配置文件；不指定时不读取任何文件，
也不隐式查找 `aigate.yaml` 等。YAML 配置按 11 个主题嵌套分组：`server`、`database`、`logging`、
`limits`、`retention`、`security`、`integrations`、`cluster`、`mcp`、`oidc`、`email`（最多三层，如
`security.crypto.provider`）；键名不再等于 flag 名，命令行 flag 与环境变量名保持不变。规则：

- **键名**：YAML 键使用点号嵌套路径，例如 `database.dsn` ↔ `-db-dsn` ↔ `AIGATE_DB_DSN`；
  环境变量仍为 `AIGATE_` + 原键名（flag 名去掉 `-`）大写、`-` 换 `_`。全部 60 项的完整映射见下表。
- **优先级**：命令行 flag > 环境变量 > YAML 配置文件 > 内置默认值，每个配置项独立按此解析。
- **严格校验**：未知节、未知键（含值为 `null` 的未知节/未知键）、已知节或键的值为 `null`、
  节写成非映射（如字符串、列表）、类型不符（整数必须为 YAML 整数、布尔必须为 YAML 布尔、
  duration 必须为合法 Go duration 字符串如 `30m`、字符串必须为 YAML 字符串）、文件缺失或
  YAML 语法错误都会拒绝启动；空节（如 `logging: {}`）与空文件合法（等价于未写任何配置）。
  旧扁平键（如 `db-dsn`、`log-level`、`crypto-provider`）不再接受，启动报错会指出对应新
  路径（如 `addr` → `server.addr`、`db-dsn` → `database.dsn`）。`request-log-config`、
  `callback-config`、`memory-config`、`alert-config` 在 YAML 中对应
  `integrations.request-log.config`、`integrations.callback.config`、
  `integrations.memory.config` 与 `cluster.alerts.config`，这四个 `config` 叶子为嵌套 YAML
  映射，加载层转为 JSON 对象字符串交给插件；`-*-config` / `AIGATE_*_CONFIG` 的 flag/env
  覆盖入口仍为 JSON 对象字符串。顶层 `config`（`-config` 路径）不是 YAML 键，不能写入文件。
  **升级说明**：旧的四个外部 JSON 配置文件入口（四个 `config` 各自的「外部文件路径」YAML 叶子，
  以及对应的旧 flag 与环境变量）已全部移除，不再读取任何外部 JSON 配置文件；请把各 JSON 配置
  文件的内容移入同一 YAML 的 `integrations.*.config` / `cluster.alerts.config` 嵌套映射。
  旧启动命令带旧 flag 会因 flag 未定义报错、旧 YAML 键会因未知键报错，不会静默忽略。
- **环境变量覆盖**：被显式命令行 flag 覆盖的非法环境变量不再参与取值与校验；未被覆盖的非空
  非法环境变量仍会拒绝启动（空环境变量按未设置处理）。
- **敏感值**：`security.crypto.master-key` / `security.crypto.previous-master-key` /
  `security.init-admin-token` / `oidc.client-secret` / `email.password` 等允许写在 YAML 中，
  但更建议用环境变量或命令行传入；配置文件权限建议限制为 `0600`。

完整映射表（新 YAML 路径 ↔ 不变的 flag / 环境变量，60 项）：

| YAML 路径 | Flag | 环境变量 | 类型 |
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
| `integrations.request-log.config` | `-request-log-config` | `AIGATE_REQUEST_LOG_CONFIG` | mapping（YAML） |
| `integrations.callback.type` | `-callback` | `AIGATE_CALLBACK` | string |
| `integrations.callback.config` | `-callback-config` | `AIGATE_CALLBACK_CONFIG` | mapping（YAML） |
| `integrations.memory.type` | `-memory` | `AIGATE_MEMORY` | string |
| `integrations.memory.config` | `-memory-config` | `AIGATE_MEMORY_CONFIG` | mapping（YAML） |
| `cluster.redis-url` | `-redis-url` | `AIGATE_REDIS_URL` | string |
| `cluster.metrics-public` | `-metrics-public` | `AIGATE_METRICS_PUBLIC` | bool |
| `cluster.alerts.config` | `-alert-config` | `AIGATE_ALERT_CONFIG` | mapping（YAML） |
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

示例文件见 [`docs/aigate.example.yaml`](aigate.example.yaml)（简版）与 `etc/aigate.example.yaml`
（带注释的全量模板）。启动：

```bash
aigate -config /etc/aigate/config.yaml
# 或
AIGATE_CONFIG=/etc/aigate/config.yaml aigate
```

## MemoryCore 集成

AIGate 可原生集成 TencentDB Agent Memory Core（Agent Memory v2.0.4 的 v3 API）：在推理请求中注入
长期记忆，并把完成的对话轮次回写到 Core 的 L0 与 Skill 存储。该集成**默认关闭**（`-memory=none`
不构造 Core 客户端、不改变数据面行为）。它只需要配置与验收，不需要修改 Core 源码、打补丁或编写
脚本；用到的 `memory_bindings` 表定义在 `sql/init.sql` 中；schema 早于该表的已有 MySQL 部署必须在
启动新二进制前执行 `sql/20261228-memory-bindings.sql`（全新安装只需 `sql/init.sql`；SQLite 由
AutoMigrate 创建）。

### Core 侧部署与启用

使用 Core 的 `standalone` 部署模式（SQLite/文件存储，默认端口 `8420`，不需要私有集成模式）。
Skill 模块需要先启用模块并配置可用的 LLM；未启用 Skill 模块时 `/v3/skill/*` 返回 `404`，
Skill 注入与归档不会工作。

| Core 配置 | 要求 |
|-----------|------|
| `TDAI_GATEWAY_HOST` / `TDAI_GATEWAY_PORT` | 监听地址必须能被 AIGate 访问。Core 监听非回环地址时必须同时设置 `TDAI_GATEWAY_API_KEY`；standalone 默认端口为 `8420`。 |
| `TDAI_GATEWAY_API_KEY` | 强随机 token。与 AIGate 凭据（`credential_id`）保存为同一个值，请求时以 `Authorization: Bearer <token>` 发送；禁止写入 AIGate 的记忆配置 JSON。 |
| `TDAI_SKILL_ENABLED=true`（或配置文件 `skill.enabled: true`） | 启用 Skill 模块。Core 默认关闭；关闭期间 `/v3/skill/*` 返回 `404`，Skill 列表读取与 Skill 会话写入全部失效。 |
| `V3_STRICT_ISOLATION=1` | 对 L0–L3 的 `/v3` 数据面接口强制 team/agent/user 隔离；缺少 `team_id`、`agent_id` 或 `user_id` 的请求返回 `422`。建议所有部署开启。 |
| `MEMORY_LLM_API_KEY` / `MEMORY_LLM_BASE_URL` / `MEMORY_LLM_MODEL` | 供 L1→L3 抽取与 Skill 抽取使用的 LLM。由部署脚本 `start-memory-core.sh` 启动时，生成的 yaml 只读 **`MEMORY_LLM_*`**——改 `TDAI_LLM_*` 无效，因为容器 `-e` 白名单不会透传它。未配置可用 LLM 时，记忆虽被写入但不会被真正提取。`MEMORY_LLM_BASE_URL` 指向网关的 `/v1` 地址（如 `http://172.27.0.1:8080/v1`；容器网络未配 `extra_hosts` 时解析不到 `host.docker.internal`），并保证生成的 yaml 中 `llm.timeoutMs` 为 **`240000`** 而非 `300000`——否则 Core 非流式超时与 AIGate 上游 5 分钟超时同值竞争，Core 已中止而网关触发 fallback 重发。 |
| `x-tdai-service-id` | AIGate 每个请求都会携带；值必须等于 AIGate 的 `service_id`（例如 `aigate`），standalone 部署下同样必填。 |
| 部署模式 | `standalone`（SQLite/文件存储，默认端口 `8420`）。 |

例如，可在 Core 自身进程环境中设置 `TDAI_GATEWAY_HOST=0.0.0.0`、`TDAI_GATEWAY_PORT=8420`、
`TDAI_GATEWAY_API_KEY=<token>`、`TDAI_SKILL_ENABLED=true`、`V3_STRICT_ISOLATION=1` 与
`MEMORY_LLM_*`（不是 `TDAI_LLM_*`）。这些说明不修改任何 Core 源文件。

**验收命令**（把主机与 token 换成你的实际值）：

```bash
# 1. Core 健康。
curl -fsS http://memory-core.example.com:8420/health

# 2. Skill 模块已启用（期望 "code":0；返回 404 说明 Skill 模块未启用）。
curl -sS -X POST http://memory-core.example.com:8420/v3/skill/listing \
  -H 'Authorization: Bearer <TDAI_GATEWAY_API_KEY>' \
  -H 'x-tdai-service-id: aigate' \
  -H 'Content-Type: application/json' \
  -d '{"team_id":"team-1","user_id":"user-1","agent_id":"agent-1","char_budget":8000}'

# 3. L3 读取接口可用（期望 "code":0；"data.content" 可能为 null）。
curl -sS -X POST http://memory-core.example.com:8420/v3/core/read \
  -H 'Authorization: Bearer <TDAI_GATEWAY_API_KEY>' \
  -H 'x-tdai-service-id: aigate' \
  -H 'Content-Type: application/json' \
  -d '{"team_id":"team-1","user_id":"user-1","agent_id":"agent-1"}'
```

若 `/v3/skill/listing` 返回 `404`，设置 `TDAI_SKILL_ENABLED=true`（或 `skill.enabled: true`）后重启
Core，再重试验收。若 `x-tdai-service-id` 与 AIGate 的 `service_id` 不一致，AIGate 的请求会被 Core 拒绝。

### AIGate 侧配置

在 YAML 总配置中写 `integrations.memory: {type: core, config: {...}}`（或用 `-memory-config` / `AIGATE_MEMORY_CONFIG` 的 JSON 对象字符串覆盖）。配置是一个 JSON 对象（YAML 嵌套映射由加载层序列化为 JSON 对象字符串）；未知字段、尾随内容与越界取值都会拒绝启动。

| 字段 | 默认值 | 含义 |
|------|--------|------|
| `endpoint` | （无） | `-memory=core` 时必填。必须是 `http(s)` **根地址** `scheme://host[:port][/]`：拒绝 userinfo、路径、查询串与 fragment。 |
| `credential_id` | `0` | 保存 Core token（`TDAI_GATEWAY_API_KEY`）的凭据。`0` 表示不发送 `Authorization` 头（仅适用于未设 API key 的回环 Core）。非 0 时启动期要求凭据存在、已启用且有首条 header 密钥；运行时每次请求实时解析，因此轮换或禁用凭据无需重启即可生效。 |
| `service_id` | `aigate` | 取值须匹配 `^[A-Za-z0-9_-]{1,32}$`。同时作为请求头 `x-tdai-service-id` 与 Skill 写入的 `space_id`，必须与 Core 侧一致。 |
| `timeout_ms` | `800` | 单次 Core 请求超时，`1`–`30000`。 |
| `char_budget` | `6000` | 注入记忆块的最大长度（含上下文包裹标签），`1`–`64000`。 |
| `cache_ttl_seconds` | `300` | 读侧缓存 TTL，`0`–`86400`；`0` 表示禁用读侧缓存。 |
| `inject` | `true` | 读侧注入开关；设为 `false` 时只回写记忆。 |
| `extract` | `true` | 写侧抽取/回写开关；设为 `false` 时只注入记忆。 |
| `admin_user_key_credential_id` | `0` | 保存 Core 该实例 `system_admin` 的 `user_key` 的凭据（取该凭据的**首条 header 密钥**，即首条 `location=header` 或为空位置的 SecretItem，其 value 即该 `user_key`；AIGate 以 `x-tdai-user-key` 发送）。`auto_provision` 开启时必填（非 0）；启动期用 `POST /v3/meta/auth/verify` 校验（`valid` 且 `user.user_type == "system_admin"`），运行时每次请求解析。关闭自动开通时保持 `0`。 |
| `auto_provision` | 配置了 `admin_user_key_credential_id` 时默认 `true`，否则 `false` | 开启按属主用户自动映射：后台开通器为每个启用的 AIGate 用户/项目创建 Core 同名 meta 用户、个人 team 与 default agent（`memory_user_mappings` 保存映射与加密的 `default_user_key`），没有手工绑定的 Key 继承属主映射。显式 `auto_provision=true` 却未设 `admin_user_key_credential_id` 会拒绝启动。 |
| `internal_api_key_ids` | 空 | 额外的内部专用 LLM Key ID 列表：这些 Key 的请求既不注入也不回流（最高优先级，不能被 `memory_bindings` 覆盖）。网关每次快照刷新还会自动按名识别 admin 名下名为 `memory-core-llm` 的 Key；该列表作为显式兜底。 |
| `meta_timeout_ms` | `5000` | Core 元数据（`/v3/meta/*`）请求的单次超时，`500`–`30000`。 |

配置示例（写在 YAML 总配置中；不含明文 token，只引用凭据 ID；开启按用户自动映射并配置 Core 管理员 `user_key` 凭据）：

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

**1. 创建 Core token 凭据。** 凭据把 token 原文（`TDAI_GATEWAY_API_KEY`）保存到 `credentials`；
AIGate 调用 Core 时自行拼接 `Authorization: Bearer ` 前缀。使用 `header` 位置的密钥；配置文件里只写
返回的 `credential_id`。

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

配置主密钥后 token 以密文落库，任何接口都不会回显明文。把返回的 `id` 填入 `credential_id`。
token 不得写进记忆配置文件，也不得出现在进程命令行参数中。

**1b. 创建 Core 管理员 `user_key` 凭据（按用户自动映射用）。** 开通器调用 `/v3/meta/*` 时用 Core
`system_admin` 的 `user_key` 作为 `x-tdai-user-key`。另建一条**独立**凭据，只放这一条 `header`
SecretItem（`key` 为 `x-tdai-user-key`，value 为该 `user_key`），绝不复用保存 `TDAI_GATEWAY_API_KEY`
Bearer token 的 `credential_id`：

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

在 Core 侧（同一个 `service_id` 下）取该实例 `system_admin` 的 `user_key`（例如用实例 `system_admin`
key 调 `POST /v3/meta/user-key/create`，带 Layer 1 Bearer + `x-tdai-service-id`）。`user_key` 不是网关
API Key，**绝不能分发给普通用户**。把返回的凭据 `id` 填入 `admin_user_key_credential_id`；启动期会用
`POST /v3/meta/auth/verify` 校验它确为 `system_admin`，运行时每次请求实时解析。

**2. 启用集成并启动 AIGate。**

```bash
bin/aigate -config /etc/aigate/aigate.yaml \
  -db-type mysql -db-dsn '<dsn>' \
  -master-key '<64 hex 或 base64 主密钥>' \
  -allow-private-upstreams=true
```

仅当 Core 使用公网可达地址时才能省略 `-allow-private-upstreams=true`；见下文「网络与安全」。

**3. 按用户自动映射与可选绑定。** 开启 `auto_provision: true` 后，启动存量扫描会为已有且启用的
AIGate 用户/项目逐个开通，新用户创建时也会异步开通：网关为每位创建一个 Core 同名 meta 用户
（`auth_provider: "aigate"`、`external_id: "aigate:<users.id>"`）、个人 team 与 `default` agent，把映射
（以及加密的 `default_user_key`）写入 `memory_user_mappings` 并立即刷新进程内快照。**没有**
`memory_bindings` 行的 Key 都会使用属主用户的映射；三元组按 `users.id` 锚定，用户改名不丢记忆空间，
禁用或软删后不再自动映射。无需手工同步成员：数据面首次未命中时也会投递后台开通，并让该次请求 fail-open。

`memory_bindings` 仅作例外覆盖，解析优先级为：`内部专用 Key 排除 > enabled=false（关闭记忆）> enabled=true（覆盖）> 属主用户自动映射`。
**删除绑定会恢复默认按用户映射；如需关闭某个 Key 的记忆请用 `enabled=false`。** 只覆盖单个 Key 为
指定身份（例如沿用旧共享空间）时再创建绑定：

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

`api_key_id` 是 AIGate 的 API Key id（客户端实际使用的 `sk-ag-…`），不是 Core token。
`memory_user_id`、`team_id`、`agent_id` 必填，且不得包含空白字符或 `|`；`task_id` 可选。每个 API Key
同时只能有一条生效绑定；可用 `aigatectl memory-binding list`、`update --id <id> --data @file` 与
`delete --id <id>` 管理。修改绑定（例如换到另一个 agent）后，下一次请求即按新绑定执行。

**4. Core 抽取 LLM 走 AIGate 专用 Key（防自我循环）。** Core 的 L1→L3 与 Skill 抽取调用必须走
`admin` 名下的一把专用 API Key：

- `name`：**`memory-core-llm`**（网关每次快照刷新都会自动识别 admin 名下该名称并把它排除在记忆
  注入与回流之外；可再在 `internal_api_key_ids` 写它的 key ID 作显式兜底）；`max_tokens: 0`
  （`0` 表示不限制；若非 0 必须 ≥ 32000：Core 抽取请求带 `maxTokens: 32000`，较小的 key 上限会截断 JSON）；
  `rpm_limit` / `tpm_limit` / `max_parallel_requests: 0`（不限）且不过期；绑定抽取模型（如
  `hai/deepseek-flash`）。
- Core `.env`（`deploy/global-images/.env`）需设置 **`MEMORY_LLM_BASE_URL`**、**`MEMORY_LLM_API_KEY`**
  （专用 `sk-ag-…`）与 **`MEMORY_LLM_MODEL`**；改 `TDAI_LLM_*` 对脚本启动的容器无效。固定当前 Core 镜像
  tag 后重跑 `./start-memory-core.sh` 重建容器（数据保存在 named volume 不丢）。
- 用户较多前先调大 Core 实例配额：用 Layer 1 Bearer + `x-tdai-service-id` + `x-tdai-user-key: <system_admin user_key>`
  调 `POST /v3/meta/config/instance/set`，请求体为
  `{"module":"quota","param_name":"max_teams_per_instance","param_value":"2000"}`（`max_users_per_instance` 同理）；
  Core 默认值为 100 / 500。
- 必须**先**上线并重启启用排除规则的 AIGate，**再**把 Core 的 `MEMORY_LLM_*` 指向网关，避免抽取提示词被回流进记忆空间。

**网关行为。** 在转发 `/v1/chat/completions`、`/v1/messages` 与 `/v1/responses` 之前，网关并发读取
`/v3/core/read`、`/v3/scenario/ls` 与 `/v3/skill/listing`，把 `<aigate_memory_context>` 块追加到
system 消息（chat 与 Anthropic；保留已有 system 块与 `cache_control`）或 `instructions`（Responses）。
在最终答复成功后，把用户/助手轮次写入 `/v3/conversation/add` 与 `/v3/skill/conversation/add`
（后者携带 `space_id = service_id`），超长内容按 8192 个 UTF-16 code unit 切块。工具调用中间态、失败
或截断的请求，以及 `background:true` 的 Responses 在 v1 均不回写。注入块**不会回显**在 Responses 的
响应/SSE 事件中，也不会固化进 `response_states` 的 instructions。Core 故障只产生 warn：读侧不注入
该块、写侧跳过回写，数据面请求仍正常返回（不重试）。`-memory` 不占用 `-callback`；记忆回写
Dispatcher 与日志回调可以同时启用。

### 网络与安全

- Core 请求属于出站上游请求，走与模型上游相同的 SSRF 策略。`-allow-private-upstreams` 默认 `false`
  （只有 `-dev` 下默认 `true`），因此 Core 在私网或回环地址时必须显式设置
  `-allow-private-upstreams=true`（或 `AIGATE_ALLOW_PRIVATE_UPSTREAMS=true`），否则请改用公网可达的
  Core 地址。`-dev` 仅用于本地开发。永久拒绝集（云元数据、link-local、TEST-NET 等）在任何配置下都
  保持拦截。
- `endpoint` 必须是 `http(s)` 根地址；路径、查询串、userinfo 与 fragment 会在启动阶段被拒绝。
- Core token 只放在被引用的凭据（`credential_id`）中，绝不写入 YAML 的 `integrations.memory.config`
  或 `AIGATE_MEMORY_CONFIG` 环境变量。使用强随机 `TDAI_GATEWAY_API_KEY`，并在 Core 侧开启
  `V3_STRICT_ISOLATION=1`，保证绑定不同身份的 `sk-ag-` Key 互相看不到对方的记忆。

### 会话标识

读侧缓存键与写侧 `session_id` 共用同一会话来源链：首个非空候选生效；候选去除首尾空白，
超过 128 字节的候选被拒绝，首个非空候选超长时直接得到空会话。优先级为：`X-AIGate-Session-Id` → 请求体
`metadata.session_id` → `X-Conversation-ID` → `x-deepseek-harness-session-id` → `session-id` →
`session_id` → `x-client-request-id` → `x-session-id` → 请求体 `prompt_cache_key` →
`X-Langfuse-Session-Id`（最后兜底）。完全不携带上述标识的客户端，写侧每个请求都会使用新的会话
（回退到网关请求 ID），读侧则按绑定维度共享缓存；如需跨轮累积记忆，请携带其中任一标识。同一个值
也用于 Langfuse session（见 [log-callback.zh-CN.md](log-callback.zh-CN.md)）。

## 限流

限流只覆盖三个推理入口：`POST /v1/chat/completions`、`POST /v1/messages` 与
`POST /v1/responses`。`/v1/decisions`、`/v1/systemone`、路由策略的内部决策调用、MCP 面与
`GET /v1/models` **不接入**限流。

**窗口与桶。** 每个桶都是固定 **60 秒**窗口，由 TTL 驱动；走 Redis 时桶 key 以
`aigate:rl:` 为前缀。窗口起点是该桶在本窗口的**首次写入**：首次 `INCRBY` 时用 `PEXPIRE`
设置 60 秒 TTL，`PTTL` 给出剩余窗口（用于 `Retry-After`），key 过期即开启下一个窗口。
Lua 脚本刻意**不调用** Redis `TIME`，因此不存在多实例时钟漂移，也便于用 miniredis
`FastForward` 推进 TTL 驱动窗口。固定窗口允许边界处的瞬时突发（相邻两个窗口合计最多约为
上限的两倍），这是固定窗口的固有行为，属预期。三组桶互不混用、各自独立检查：

1. 密钥整体 —— `api_keys.rpm_limit` / `tpm_limit`。
2. 密钥 × 下游服务模型 —— `api_key_model_rate_limits`，管理面密钥接口以 `model_rpm_limit` /
   `model_tpm_limit` 映射暴露，键为下游 `down` 行的 `ai_model.name`。
3. 上游供应商模型 —— 选中 `up` 行的 `ai_model.rpm_limit` / `tpm_limit`，按实际选中的
   `provider_model_id` 计数。

`0` = 不限（所有字段缺省为 0）。RPM 每请求只记一次、不退桶；TPM 在准入时预留「输入估算 +
输出预留」（缺省 `1024` token，且不超过最小生效 TPM 上限），请求结束时按真实用量结算
（多退少补）。占用后提前返回的路径全额退回预留。上游供应商模型桶在每次尝试上都会累加，即使
其配置的上限为 `0`（`0` 只关闭拒绝，不关闭计数），因此 `usage-based` 与策略限额预过滤能读到
真实用量。

**Redis 与 fail-open。** `-redis-url` 为空时使用进程内限流器，并记 INFO 日志
`redis is not configured; rate limits are enforced per instance only`；多副本部署必须配置
`redis://` / `rediss://` 才能共享计数与路由运行态。非法 URL 拒绝启动（`invalid redis-url: ...`），启动时
Ping 失败只产生告警。运行期 Redis 命令出错按 fail-open 处理：记 `slog.Warn` 并放行本次请求，
**不会**自动切换到进程内计数（避免多副本下计数口径漂移）。桶 key 不含配置、上限实时查库，
因此改上限即时生效；删除或停用密钥/模型无需清理桶，靠 60 秒 TTL 自然过期。

**拒绝与路由。** 限流**恒为** `429` 并带 `Retry-After`（秒，≥ 1），与
`-quota-exceeded-status` 无关（后者只作用于用量配额）。chat/responses 用 OpenAI 风格错误体，
`/v1/messages` 用 Anthropic `rate_limit_error` 信封；文案为
`Key rate limit exceeded (rpm|tpm)`、`Key model rate limit exceeded (rpm|tpm)` 与
`Upstream model rate limit exceeded`。不回 `X-RateLimit-*` 响应头，也不新增 webhook 事件。
上游桶满时跳到候选链的下一个候选；全部已满且未发起任何尝试 → `429`（仅熔断跳过仍为 `502`，
一旦发起过尝试则既有失败语义不变）。`background: true` 的 Responses 在创建 queued 行之前
先预留主上游（满 → `429`，不建行）。

## 用量必须入账与配额硬上限

用量记账与硬预算走同步数据库账本：

- **成功终态之前必先入账。** 请求的 `llm_usage_logs` 行（含计价结果）及其配额预占的结算
  在同一个数据库事务内提交，之后才向客户端发出成功终态。流式响应由尾帧门缓存最后一个
  SSE 事件直到记账事务成功；非流式响应在提交后才写成功响应体；后台 Responses 在提交后
  才置 `completed`。记账失败时非流式返回 `503`、流式绝不发出成功终态、后台任务标记为
  失败。没有本地落盘兜底：数据库不可用期间在途请求以错误终态结束，预占由租约到期回收。
- **硬预算在准入时预占。** 每条硬规则（Org `global`、模型日配额、分组祖先链、
  用户/项目、密钥；token 与 cost 两种计量）按
  `已入账 + 在途预占 + 本次估算 <= 上限` 判定，判定与写入在锁住对应 `quota_buckets`
  行的事务内完成。桶行不存计数：已入账用量由 `llm_usage_logs` 求和，在途预占只算
  `active` 且 `expires_at > now` 的预占（过期租约自动不再计入）。对话类入口
  （`/v1/chat/completions`、`/v1/messages`、`/v1/responses`、`/v1/decisions`、
  `/v1/systemone`）的估算为输入估算加上按请求 `max_tokens`（缺省 `1024`）的输出预留；
  embeddings、images、rerank 只预留输入。估算**不按限额封顶**。实际用量超过估算时，
  结算差额会把已入账用量一次性推过上限——这是估算偏差，不是并发超卖。cost 规则按本地
  价目估算平台纳元；缺价目/币种/汇率的任何情形都 fail-closed。
- **默认 fail-closed。** 解析配额规则或汇总已入账用量时的数据库读取失败、cost 估算拿不到
  可用平台金额（缺价目/币种/汇率）、桶事务失败、死锁重试耗尽、预占/结算/记账事务失败都会
  拒绝请求（基础设施失败 `503`；配额超限仍沿用 `-quota-exceeded-status` 与既有文案/
  Retry-After）。`-quota-fail-open`（默认 `false`）显式打开后，配额基础设施失败退回旧行为：
  仅告警并放行且不预占；此时不保证不超卖。软预算告警与读取/展示接口不受开关影响。历史
  遗留或外部直接写入的畸形配额规则 JSON 沿用既有「视为未配置（跳过）」语义，不按
  fail-closed 报错；API 写入会校验规则 JSON，正常不会产生这类数据。
- **派生投影异步。** 记账事务同时插入一条 `usage_outbox`；后台 worker 在同一事务内完成
  派生投影（User-Agent 样本、维度日表、旧日汇总）并把该行置 `done`。失败按指数退避重试，
  达最大次数后置 `dead` 并保留 `last_error`，可经 `POST /admin/usage/outbox/retry` 重驱动。
  投影失败绝不回滚账本行。`-usage-buffer` 已废弃为 no-op：仍解析且须 `>= 1`，用量不再走
  队列。若价目纠错命中记账行的 outbox 仍为 `pending` / `dead`，同一事务改写该 outbox 载荷中的
  成本与计费时段，不再直接改日汇总与派生日表，由 worker 据此投影修正后的金额一次；outbox 为
  `done`（或没有 outbox 行）的行则仍由纠错直接更新日汇总与派生日表。
- **对账。** `GET /admin/usage/reconciliation` 返回账本计数/合计、未定价（`price_id = 0`）
  行数、预占状态计数与一致性异常、在途金额与估算超出、outbox 的 pending/dead 计数与死信
  样本（CLI：`aigatectl usage reconciliation` / `aigatectl usage outbox-retry`）。算不出的
  金额仍会入账、绝不丢行：无生效价目或计价失败时两个金额都为 0 且 `price_id = 0`（计入
  未定价行数）；只缺汇率时保留模型币种金额、仅平台金额为 0（该类行仍可能保留非零
  `price_id`）。网关仍不等同于上游账单。
- **记账时间取准入时刻。** `llm_usage_logs.created_at` 固定为请求准入时刻（不是完成
  时刻），配额窗口归属、峰谷计费时段与日聚合归属都以它为准；跨零点请求归属准入那一日。
  窗口键在准入时定下并随预占明细保存，结算不重新计算。

租约、重试与清理常量默认值（代码内常量，不提供 flag）：

- 预占租约 TTL `2m`，在途请求由心跳按 TTL/3（约 `40s`）续租；准入/退回/结算事务对
  死锁、锁等待、序列化冲突最多重试 `3` 次（含初次），仍失败按 fail-closed 处理；
- outbox worker：轮询 `1s`、批大小 `50`、抢占租约 `1m`、退避基准 `5s`、指数封顶 `5m`
  （`min(5s * 2^(attempts-1), 5m)`）、最大尝试 `10` 次、维护周期 `1m`；`quota_buckets`、
  终态预占（`settled`/`released`/`expired`）与 `done` outbox 行保留 `7d`；`dead` 行保留
  到被重驱动。

行为边界：

- 规则与限额每次准入都从账本重新解析。窗口内启用规则或调低限额后，已入账的历史用量立即
  计入，新的准入立即按新限额判定。
- **规则变更不追溯在途请求。** 启用/调低瞬间仍在途、准入时没有该桶预占的请求，结算时
  仍会把用量写入账本，可能让该桶在变更瞬间一次性超出上限，随后新准入被拦下；对账报表
  会体现「已入账超过限额」。若需零偏差，请在无在途请求的窗口边界变更规则。
- 估算偏差（实际用量高于估算）同样只进入对账报表（`overshoot_count` /
  `overshoot_total`），不做事后拒绝。
- 租约到期极端情形：数据库长时间不可用可能让在途请求租约过期且心跳续租失败，而请求仍在
  继续；恢复后其结算照常入账，同窗口其他准入可能一次性超卖。对账报表可观察到超期的
  active 预占（`active_overdue`），后台维护会把它改写为 `expired`。
- **多实例部署必须共享同一 MySQL 并保持主机时钟同步。** 跨实例正确性依赖 MySQL 在
  `quota_buckets` 上的行锁与共享账本表；Redis 不参与记账与配额准入。时间戳与窗口键来自
  各实例本地时钟，时钟不同步会破坏跨实例预期。SQLite 仅支持单实例。

## 路由运行态指标

运行态感知的路由策略除了限流桶之外，还会读取每个上游的路由状态：在途尝试、最近的 TTFT/总延迟
样本与健康冷却。每次上游尝试运行期间都会增加在途数（10 分钟租约；Redis key TTL 20 分钟），每个
模型最多保留最近 50 条 TTFT 与总延迟样本（样本 key 保留 1 小时，每次写入刷新）；延迟只在成功
尝试上记录。可用性失败——连接/传输错误、可重试 5xx 响应、流式已开始后中断——计入失败；非可重试
4xx、429 与客户端取消记中性。60 秒窗口内 3 次失败会为该上游打开 30 秒冷却；一次成功会清除失败
计数与冷却。策略运行前统一剔除处于冷却的候选；若全部候选都在冷却，则保留全部（fail-open）。策略
的 RPM/TPM 预过滤把每个候选当前窗口的用量加上与强制阶段相同的 TPM 预留量（输入估算 + 输出预留，
按最小生效 TPM 上限封顶）与候选上限比较，因此预过滤与 `429` 的判定口径一致。

配置 `-redis-url` 后，在途、延迟与健康状态存放在 Redis 的 `aigate:route:` key 前缀下，由所有
副本共享，并与限流使用同一 client。指标读写有超时上限（快照 200 ms、结束 500 ms）；任何 Redis
命令错误均 fail-open——指标返回空/零值，绝不让请求失败——并触发 5 秒命令冷却，期间指标命令跳过
Redis（错误告警限频为每 10 秒一次）。`-redis-url` 为空时，在途、延迟与健康状态只在单实例内
生效，与进程内限流器一致。

## 指标与告警

`GET /metrics` 以 Prometheus 文本格式暴露 9 个 `aigate_` 指标（请求、耗时、在途、token、成本、
上游尝试/延迟、告警状态与触发次数），外加 Go 运行时与进程采集器。指标与标签清单见
[API.zh-CN.md](API.zh-CN.md) 第 8 节，两个集群级规则示例见
[prometheus-alert-rules.yaml](prometheus-alert-rules.yaml)。

**抓取与访问。** 默认 `GET /metrics` 需要管理员访问令牌（`auth.RequireAdmin`）；`aigatectl metrics`
使用该令牌并原样打印响应体。仅当抓取来源可信时才设置 `-metrics-public=true` /
`AIGATE_METRICS_PUBLIC=true`：把网关绑定到私网接口，或在入口 / 网络策略上限制 `/metrics` 的源地址。
**不要把免鉴权的 `/metrics` 暴露到公网**——模型名与流量模式会在这里可见。该端点始终只报告
**本实例**的计数器；集群级汇总交给 Prometheus。

**单实例（`-redis-url` 为空）。** 阈值评估器只使用进程内滑动窗口；不发送任何 Redis 命令，
启动日志会记录单实例模式。`error_rate`、`latency`、`slow_request` 与 `upstream_failure_rate`
都在本地评估，每条规则各有冷却状态机。`/metrics` 无需额外配置。

**多 Pod（配置了 `-redis-url`）。** 数据面观测仍保留在进程内（原子计数，请求路径无 I/O）。
每个评估 tick，各实例把自己的窗口增量发布到 `aigate:alert:` 前缀下（带短 TTL），读取所有实例的
增量并累加为**集群级窗口**，因此分散在多个 Pod 的 5% 错误率仍会触发，而单个 Pod 的抖动不会被
报成全站故障。规则级可重入锁（Lua：`GET == instance` 则续期，否则 `SET NX EX`；TTL 为该规则的
`cooldown`）选出一个实例执行状态机、翻转 `aigate_alert_state`、递增 `aigate_alerts_triggered_total`
并发出告警事件；持锁者每次评估都可重入并续期 TTL，因此恢复与后续事故不会被冻结整个冷却周期，
而其它实例在 TTL 到期前仍被排除。其它实例只记 `slog.Debug`。Publish、Fleet 或选主失败时
fail-open，回落到本地窗口评估并记 `slog.Warn`（Publish 失败会完全跳过 Fleet 读取）；数据面不会
接触 Redis 状态。使用与限流、路由运行态相同的 `redis://` / `rediss://` URL。

**规则与事件。** 告警规则写在 YAML 的 `cluster.alerts.config`（嵌套映射，示例见
`etc/aigate.example.yaml`）；`-alert-config` 接收 JSON 对象字符串覆盖 YAML 对应配置；两者都未提供时
使用默认规则集。省略 `cluster.alerts.config` 保留默认告警规则；写 `rules: []`（或 `config: {}`）关闭内置告警。
负数或零阈值、过短/过长或为零的
窗口、未知 `kind`、重复规则名与非法时长都会拒绝启动。触发或恢复经现有签名 webhook 通道投递
`alert.triggered` / `alert.resolved`，载荷只含结构化的 `rule`、`kind`、`value`、`threshold`、
`window`、`model`、`instance`、`triggered_at` 字段——不含凭据、请求体或用户标识。通过
`/admin/webhooks` 的 `event_types` 订阅，并在 `/admin/webhooks/{id}/deliveries` 查看投递记录。

包含全部字段与四条默认规则的可复制配置是 `etc/aigate.example.yaml` 的 `cluster.alerts.config` 段
（字段说明如下）。同一内容的 YAML 嵌套写法：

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

同一内容的 `-alert-config` 内联值与 `AIGATE_ALERT_CONFIG` 环境变量（JSON 对象字符串）：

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

| 字段 | 类型 | 含义 |
|-------|------|---------|
| `name` | string | 唯一且非空的规则名；同时作为 `rule` 标签与事件字段。 |
| `kind` | string | `error_rate`、`latency`、`upstream_failure_rate` 或 `slow_request`。 |
| `threshold` | number | 必填且为正。`error_rate` / `upstream_failure_rate` 是**比例**（如 `0.05` = 5%）；`latency`（P99）/ `slow_request`（单请求）是**秒**。 |
| `window` | string | 窗口类规则固定为 `5m`（更短或更长会在启动阶段被拒绝，绝不会静默按 5m 数据评估）；`slow_request` **不允许**设置。 |
| `min_samples` | integer | 可选，`>= 0`；窗口规则触发所需的最小样本数；`slow_request` **不允许**设置。 |
| `cooldown` | string | 必填且为正的时长（`time.ParseDuration`，如 `10m`）；同时作为选主锁 TTL。 |
| `model` / `provider_model` | string | 必须为空：本版本不支持按模型过滤，非空值会以 `model filter is not supported` 拒绝启动。 |

四条默认规则（`-alert-config` 与 YAML 的 `cluster.alerts.config` 都未提供时使用）：`error_rate` 阈值 `0.05`（5%）、`latency` 阈值 `10`
（秒，P99）、`upstream_failure_rate` 阈值 `0.10`（10%），均为 `window: 5m`、
`cooldown: 10m`、`min_samples: 20`；另有 `slow_request` 阈值 `30`（秒），`cooldown: 5m`，
无 `window` / `min_samples`。

要完全关闭内置告警，可在 YAML 中写 `cluster.alerts.config: {rules: []}`（或 `config: {}`），
或显式传入空数组（空的 `-alert-config` 字符串会回退到默认值）：

```bash
aigate -alert-config '{"rules":[]}'
```

告警只按全站 5m 窗口评估；按模型过滤的规则字段（`model` / `provider_model`）不受支持，这样的
配置会在启动时以 `model filter is not supported` 被拒绝。`slow_request` 在请求路径上用原子标志
检测，但事件由 10s 评估 tick 在同样的选主之后发出：单实例/正常情况下投递最多滞后一个 tick；
集群模式下若该规则的选主锁仍被持有，命中会本地保留，并在锁释放后的第一个 tick 被发出——不会
丢失，但延迟可能更长。

## 邮件通知（SMTP）

通知（阈值告警与 FinOps 成本告警的触发/恢复事件）按收件人逐行存入 `notifications` 表。
配置了 SMTP 时，同一条通知还会镜像发到收件人的账号邮箱；邮件投递异步且带重试，发送失败
不影响站内通知。未配置 SMTP 时站内通知照常工作，只是不发邮件。

SMTP 配置在 YAML 的 `email` 节（或 `-smtp-*` flag / `AIGATE_SMTP_*` 环境变量）提供，见
「YAML 配置文件」；属于启动配置，修改后需重启生效，不再存于数据库 settings 行。

- 字段：`email.host`（`-smtp-host`）、`email.port`（`-smtp-port`）、`email.username`
  （`-smtp-username`）、`email.password`（`-smtp-password`，建议用环境变量或 `0600` 文件权限）、
  `email.from`（`-smtp-from`）、`email.security`（`-smtp-security`，`none` / `starttls` /
  `tls`，默认 `starttls`，始终校验证书）；邮件绝对链接的站点源地址由
  `server.public-base-url`（`-public-base-url` / `AIGATE_PUBLIC_BASE_URL`）提供，OIDC 回调地址
  `<public_base_url>/api/auth/oidc/callback` 也由它派生（通知邮件追加 `/ui/...` 等 UI 路径）。
  该值非空时须为绝对 `http`/`https` URL 且不含查询/片段；启用 OIDC 时须为不带路径的站点源地址。
- 启动时按当前配置整体校验（`email.security` 三值、密码长度上限、`email.port` 范围、
  `email.from` 邮箱格式、用户名与 `none` 仅限 loopback、有用户名须有密码等），非法值直接拒绝
  启动；`email.host` 为空表示停用邮件通道。
- `POST /admin/settings/test-email` 保留，使用启动时配置的 SMTP 立即发送一封测试邮件。
- **SMTP 同样受 SSRF 策略约束。** SMTP 连接与其他出站请求一致走 SSRF 防护拨号。私网/回环
  SMTP 中继默认被拒绝；显式 `-allow-private-upstreams=true`（或 `-dev` 下的默认 `true`）才
  放行。未放开时私网/回环 SMTP 主机在拨号时被拒绝：邮件记录为失败，站内通知不受影响。
  请使用可达的公网 SMTP 中继，或对内网中继显式放开本开关。

## OIDC 单点登录（SSO）

OIDC 单点登录为可选能力，默认关闭。配置在 YAML 的 `oidc` 节（或 `-oidc-*` flag /
`AIGATE_OIDC_*` 环境变量）提供，属于启动配置，修改后需重启；不落库、不加密、日志与错误
不回显。字段：`oidc.enabled`、`oidc.issuer-url`、`oidc.client-id`、`oidc.client-secret`
（建议用环境变量或 `0600` 文件权限）、`oidc.display-name`（登录按钮文案）。密码登录与既有
访问 token 不受影响。

- **回调地址由 `server.public-base-url` 计算**，不单独存储：
  `<server.public-base-url>/api/auth/oidc/callback`（先去末尾 `/`）。该值必须是外部可访问、
  能到达网关 `/api/auth/*` 路由且不带路径的站点源地址（例如 `https://aigate.example.com`）；
  请在身份提供方登记完全相同的值。启用 OIDC 时若该值为空或带路径，登录发起失败并跳
  `/ui/login?sso_error=1`。
- 启用需要 `oidc.issuer-url`、`oidc.client-id`、`oidc.client-secret` 均非空。
  `oidc.issuer-url` 必须为 `https` URL（仅 `localhost` / `127.0.0.1` 允许 `http`），且不含
  userinfo、查询或片段；须与 IdP 的 `issuer` 值逐字节一致（含末尾 `/`），discovery 按精确匹配
  校验。
- **OIDC 同样受 SSRF 策略约束。** issuer discovery、token 端点与 JWKS 都走与上游请求相同的
  SSRF 防护出站路径。私网/回环 IdP 默认被拒绝；需显式 `-allow-private-upstreams=true`（或
  `-dev` 下的默认 `true`）才放行。未放开时登录在 discovery 阶段失败，浏览器被重定向到
  `/ui/login?sso_error=1`。
- **MySQL 升级：** 存量实例需执行 `sql/20261231-remove-config-columns.sql` 删除 `settings`
  的 12 列（SMTP 6 列、`public_base_url` 与 OIDC 5 列）；`oidc_login_states` 表保留。升级前请
  先把原设置页里的 OIDC / SMTP / `public_base_url` 配置迁到 YAML 的 `oidc` / `email` 节与
  `server.public-base-url`，否则会随删列丢失。

## 密钥加密

有六种加密列：`credentials.secrets_json`（上游凭据，每个上游 `ai_model` 行以
`credential_id` 引用一个）、`webhooks.secret`、
`assistant_config.internal_key_enc`（管理助手内部专用 API Key，只写，接口永不回显）、
`assistant_approvals.arguments_enc`（审批待执行参数密文，审批进入终态后清空）、
`oidc_login_states.code_verifier`（OIDC 登录的 PKCE code verifier，随 OIDC 登录创建，
缓存消费或过期后机会式清理，可能长期留存）与 `settings.proxy_ca_key`（Agent HTTPS 代理
根 CA 私钥，只写、接口永不回显，随 CA 生成写入；`-dev` 未配主密钥时明文落库，直至执行
一次性迁移）。
模型行本身不带密钥。六列在写入时按同一策略加密。SMTP 密码与 OIDC 客户端密钥已随配置迁到
YAML（`email.password` / `oidc.client-secret`），不再落库、不参与加密与轮换。

**覆盖范围说明。** `-previous-master-key` 轮换、`-migrate-encrypt` 与启动安全自检扫描全部
六列（`credentials.secrets_json`、`webhooks.secret`、`assistant_config.internal_key_enc`、
`assistant_approvals.arguments_enc`、`oidc_login_states.code_verifier` 与
`settings.proxy_ca_key`），包括管理助手内部密钥、审批参数密文、PKCE verifier 与代理 CA 私钥。

| 状态 | 行为 |
|------|------|
| 未配置主密钥、未传 `-dev` | 进程拒绝启动：`master key is required unless -dev is set: pass -master-key or AIGATE_MASTER_KEY, or use -dev`。 |
| 未配置主密钥、已传 `-dev` | 明文存储。启动时输出告警：`AIGATE_MASTER_KEY is not configured: credential secrets and upstream api keys will be stored in plaintext...`。 |
| 已配置主密钥 | 新写入按 `-crypto-provider` 加密：`international` 为 AES-256-GCM，落库形态为 `enc:v2:<key-id>:<base64(nonce‖ciphertext)>`；`gm` 为 SM4-GCM，落库形态为 `enc:v3:sm4gcm:<key-id>:<base64(nonce‖ciphertext)>`。读取与转发时透明解密为明文发给上游。 |
| 主密钥非法 | 进程拒绝启动并给出原因。 |

**密文格式。** `international` 的 `key-id` 为主密钥原始 32 字节做 SHA-256 后取前 8 字节的 16 位小写 hex；`gm` 为同一 32 字节做 SM3 后取前 8 字节的 16 位小写 hex。`v2` 为 AES-256-GCM 密文，`v3`（`enc:v3:<alg>:<key-id>:<base64(nonce‖ciphertext)>`，当前 `alg` 仅 `sm4gcm`）为 SM4-GCM 密文，其 SM4 密钥由主密钥经 `HKDF-SM3(ikm=主密钥, salt=nil, info="aigate:crypto:sm4-key", L=16)` 派生。`v2`/`v3` 密文按密文自身算法与 `key-id` 匹配当前密钥或轮换窗口内的旧密钥解密；读取行为不依赖当前 `crypto-provider`，两种模式都能读 `enc:v1:`/`enc:v2:`/`enc:v3:`。历史 `enc:v1:<base64(nonce‖ciphertext)>` 为 AES 密文，不带 key id，网关依次用当前密钥、旧密钥尝试。未知算法、未知 `key-id`、缺少分隔符或损坏密文一律报错，绝不把密文当明文返回；三种前缀都不带的值按明文处理。

**主密钥格式。** 必须解码为恰好 32 字节，形态为 64 位 hex 或 base64（标准或 URL-safe、
带或不带填充均可）。`international` 与 `gm` 共用同一把 32 字节主密钥（`gm` 的 SM4 密钥由其派生）。可用如下方式生成：

```bash
openssl rand -hex 32
```

**「配置后新写入加密」。** 开启 `-master-key` 只改变*新增与更新*值的写入方式，**不会**
改写已明文落库的存量行；仅切换 `crypto-provider` 也不会自动改写已有密文为当前算法，需要执行
一次性迁移。过渡期转发不受影响：读取端把不带 `enc:v1:`/`enc:v2:`/`enc:v3:` 前缀的值一律按
明文处理（带前缀的则按密文算法解密）。要把存量行就地转换与加密，使用与网关相同的配置执行
一次性迁移：

```bash
# 把存量明文与旧密钥/旧算法密文转换为当前主密钥与当前算法后退出（不会启动服务）
bin/aigate -config /etc/aigate/config.yaml -migrate-encrypt
```

迁移会输出一行汇总：

```text
encryption migration finished: migrated=<n> skipped=<n> failed=<n>
```

- `migrated` —— 本次被加密的明文行，或被转换为当前主密钥与当前算法目标密文（`international`
  为 `enc:v2:`，`gm` 为 `enc:v3:sm4gcm:`）的已封存行数。
- `skipped` —— 为空、已是当前主密钥与当前算法目标密文，或因扫描后被并发改写而未命中的行。
- `failed` —— 加解密失败或更新失败的行数；迁移不会因单行失败而中断，请查看日志；`failed > 0`
  时命令以失败退出。

迁移是**幂等**的：重复执行会跳过已是目标格式与当前密钥的密文，不会二次加密。它覆盖全部六列
（含 `oidc_login_states.code_verifier` 与 `settings.proxy_ca_key`），要求已配置主密钥；未配置时会报错退出：
`-migrate-encrypt requires a master key (-master-key or AIGATE_MASTER_KEY)`。未配置
`-previous-master-key` 时无法解密旧密钥封存的密文，这些行计入 `failed`；同时换钥与换算法请
配上旧密钥后执行迁移或后台轮换。

**在线换钥。** 把新密钥配为 `-master-key`，旧密钥配为 `-previous-master-key`（或
`AIGATE_MASTER_KEY` / `AIGATE_PREVIOUS_MASTER_KEY`）。旧密钥要求同时有当前密钥且必须与
当前密钥不同（格式相同）；非法或相同的一对会拒绝启动。两者都配置后，启动即在后台对全部
六列（`credentials.secrets_json`、`webhooks.secret`、
`assistant_config.internal_key_enc`、`assistant_approvals.arguments_enc`、
`oidc_login_states.code_verifier` 与 `settings.proxy_ca_key`）执行轮换；每个
副本都会跑。行从 `enc:v1:`、旧密钥密文或旧算法密文通过条件更新改写为当前主密钥与当前算法的
目标密文（`international` 为 `enc:v2:`，`gm` 为 `enc:v3:sm4gcm:`），不会覆盖并发写入，多副本
并发安全。结果计数：

- `migrated` —— 已改写为当前主密钥与当前算法目标密文的行。
- `skipped` —— 已是当前主密钥与当前算法目标密文、明文，或因并发改写而条件更新未命中的行。
  空行不会被轮换扫描。
- `unrecoverable` —— 已封存但用当前或旧密钥都解不开的行（未知 `key-id`、未知算法或密文损坏）。
  逐行记日志（含表名与行 ID，绝不记录值）后永久跳过、不重试；处置方式是找回能解密该行的
  密钥，或重新录入该条凭据 / webhook 密钥 / SMTP 密码；管理助手需重新保存配置以重建内部密钥
  （`assistant_config.internal_key_enc`），参数密文（`assistant_approvals.arguments_enc`）解不开的
  审批需拒绝或等待过期；OIDC 登录状态行会在过期清理后消失；`settings.proxy_ca_key`
  解不开时需找回封存密钥，或清理 `proxy_ca_cert` 与 `proxy_ca_key` 并重新分发 CA。
  移除 `-previous-master-key` 前必须处理这些行。
- `failed` —— 单行更新失败或扫描失败，按每分钟重试，直到成功或进程停机。

轮换完成会输出日志
`master key rotation finished: remove -previous-master-key only after clearing old tokenvault entries (see docs/deploy)`，
带 `migrated`、`skipped`、`unrecoverable` 计数；`unrecoverable > 0` 时追加 `WARN`。未配置
旧密钥时不启动后台轮换（`enc:v1:` 仍可读）；仅切换 `crypto-provider` 而主密钥不变时也不启动
后台轮换，需显式执行一次 `-migrate-encrypt`。

**移除旧密钥前先清理 tokenvault 旧条目。** Guardrail `tokenize` 的映射由主密钥加密，**不在**
DB 轮换范围内。使用 Redis 时位于 `aigate:pii:` 前缀下；未使用 Redis 时在进程内，重启即清空。
双密钥窗口内这些旧条目仍可读；在旧条目仍在时移除 `-previous-master-key` 会使它们无法解密：
只要某个 scope 内有一条条目无法解密，该 scope 的 `Snapshot` 就会失败，整个 scope 的还原都
降级为掩码（包括该 scope 内新写入的当前密钥令牌），直到旧条目被清理；新写入仍然成功。请在
维护窗口清理 `aigate:pii:*` key（或确认已过期）后再移除旧密钥。

**切换 crypto-provider 时的 tokenvault。** Guardrail `tokenize` 的去重索引使用当前提供者的 HMAC（`international` 为 HMAC-SHA256，`gm` 为 HMAC-SM3），去重子密钥由主密钥按当前提供者的 HKDF 摘要派生（`international` 为 HKDF-SHA256，`gm` 为 HKDF-SM3），映射值密文由 `crypto.Seal` 产生（`international` 写 `enc:v2:`，`gm` 写 `enc:v3:`）。切换 provider 后，Redis 中 `aigate:pii:*` 的旧条目不会被新逻辑的去重索引命中；旧密文本身仍可解密，条目按既有 TTL 过期。为满足国密环境「Redis 不残留旧算法产物」的合规要求，切换后请清理 `aigate:pii:*`（或等待其 TTL 到期）。

> **务必备份并妥善保管主密钥。** 没有密钥托管或找回路径：主密钥一旦丢失，所有密文都
> 无法解密、上游调用会失败。请放入密钥管理服务，不要写进仓库或数据库。换钥需按上述方式
> 同时配置新旧密钥；步骤见「升级到 0.4.0 与主密钥轮换」。

### 国密算法切换

国密（SM4-GCM / SM3 / HMAC-SM3）与默认国际算法共用同一把 32 字节主密钥，无需新增密钥格式；
`crypto-provider` 是进程级启动参数，同时作用于落盘加密与 webhook 签名。

> **先升级二进制再切换。** 早于本次改动的二进制会把 `enc:v3:` 当作明文。必须先在全部实例仍使用
> `security.crypto.provider: international` 时，让每个副本运行能识别 `enc:v3:` 的构建，然后再全局切换
> `crypto-provider`。绝不可混用旧于 v3 的二进制与写入国密密文（`gm`）的实例；也绝不可对可能
> 含 `enc:v3:` 行的数据库执行旧于 v3 的 `-migrate-encrypt`——旧二进制会把这些行当作明文再包成
> `enc:v2:`，导致密文损坏。回退到旧于 v3 的二进制前，同样需先在能识别 v3 的构建上用
> `-migrate-encrypt` 把全部 `enc:v3:` 行转换回去。

推荐切换步骤（先让全部实例切到 `gm`，再迁移存量数据）：

1. 先通知 webhook 订阅方（须早于切换）：`gm` 下 `X-Gateway-Signature` 变为
   `sm3=<hex(HMAC-SM3(secret, raw body))>`，接收方需在第一个 `gm` 实例开始发送 webhook 前按
   `sm3=` 前缀验签。
2. 在全部实例的配置中设置 `security.crypto.provider: gm`（或 `-crypto-provider gm` /
   `AIGATE_CRYPTO_PROVIDER=gm`）并重启。此时旧密文（`enc:v1:`/`enc:v2:` AES）仍可读，新写入已是
   `enc:v3:sm4gcm:`；启动自检会报告 `encryption.provider=gm`，并在发现残留 `enc:v1:`/`enc:v2:`
   AES 密文时告警、给出 `action: run -migrate-encrypt`。
3. 以同一份配置执行一次一次性迁移：`aigate -config <file> -migrate-encrypt`（或设置
   `AIGATE_CRYPTO_PROVIDER=gm` 并传入主密钥）。它把全部六列（含 `oidc_login_states.code_verifier` 与 `settings.proxy_ca_key`）
   中的明文与 `enc:v1:`/`enc:v2:` AES 密文转换为 `enc:v3:sm4gcm:`，输出
   `migrated`/`skipped`/`failed`；`failed > 0` 时命令以失败退出。迁移幂等，可重复执行。
4. 清理 Redis 中 `aigate:pii:*` 旧 tokenvault 条目（或等待其 TTL 过期；未使用 Redis 时重启即
   清空），避免残留旧算法产物。
5. 确认全部实例启动自检无 `legacy_v1` 与 `unknown_key` 告警（`secret_rows` 中两者计数为 0），
   且 `encryption.provider` 为 `gm`。

回退到国际算法同理：先通知 webhook 接收方改按 `sha256=` 前缀验签（须早于第一个
`international` 实例发送），再让全部实例切回 `security.crypto.provider: international` 并重启，执行
`aigate -config <file> -migrate-encrypt` 把 `enc:v3:sm4gcm:` 转回 `enc:v2:`，并清理 `aigate:pii:*`
旧条目。仅切换 provider 时无需配置 `-previous-master-key`。

## 管理助手

管理助手（API `/admin/assistant/*`、页面 `/ui/assistant`、CLI `aigatectl assistant ...`）默认
**关闭**（`enabled=false`）。它不引入任何新的必填 flag 或环境变量：沿用现有主密钥保护新增的两列
密文；管理员在助手配置页选择启用中的 `chat` 服务模型（审查模型可选协议兼容的 `chat` 服务模型，或
`mode=decisions` 且单一决策协议的决策服务模型）后开启。
首次启用时在同一事务内为当前操作管理员创建名为 `管理助手（自动创建）` 的内部专用 API Key，其
明文只以加密形式保存在 `assistant_config.internal_key_enc`，接口只暴露前缀/状态。发起的模型调用
用量记在该密钥与属主名下，属主配额耗尽或其被停用会导致助手不可用；在普通密钥页轮换、删除或停用
该密钥会使配置变为 `ready=false`，重新保存配置或显式重建（`rebuild_internal_key=true`，同时接管
归属）即可修复。模型调用以进程内方式经过数据面（护栏、上下文策略、配额/限流、路由缓存、用量记账、
webhook），但**不经过**外层请求日志/回调/metrics 中间件。

**Schema 与迁移。** 管理助手新增六张表（`assistant_config`、`assistant_sessions`、`assistant_runs`、
`assistant_session_events`、`assistant_run_events`、`assistant_approvals`）。SQLite 启动时由
AutoMigrate 创建；MySQL **不自动迁移**，存量实例须在启动提供管理助手的二进制前执行一次性脚本：

```bash
mysql -u... -p dbname < sql/20261228-admin-assistant.sql
```

该脚本使用不带 `IF NOT EXISTS` 的 `CREATE TABLE`，**非幂等**：只能执行一次，重复执行会因表已存在而
报错（全新安装只导入 `sql/init.sql`，其中已包含这六张表）。

**滚动升级与回滚。** 旧二进制没有 `/admin/assistant/*` 路由、也不读写新表，因此脚本可在发布前先执行；
旧副本收到助手路由请求会返回 404。请先升级全部副本（或仅把助手流量路由到已升级副本）再启用功能：
混合版本期间旧副本仍返回 404，且不参与进程内运行。回滚时先在新副本上把 `enabled=false`（停止新运行；
优雅停机取消在途运行），再回滚二进制；**保留六张新表**——旧二进制能容忍它们并保留审计/审批历史。
删除这些表需要停止全部助手写入方且会丢失会话/审批历史，既非必需也不推荐。回滚遗留的待决审批会留在
数据库中，直到升级后的二进制运行助手清理/恢复流程时才被置为过期（旧二进制不会触碰它们）；旧/新二进制
都不会自动执行它们：已批准但尚未执行的审批在恢复时按中止处理，绝不自动执行。

**实时模型与混合版本滚动升级。** 两个实时协议（`openai-realtime`、`gemini-live`）存放在既有
`ai_model.protocol_type` JSON 列，无需 schema 变更。旧版本二进制不认识这两个值：读到这类行时协议
集合会被静默置空，再经正常创建/更新路径写回时会被补成默认协议 `openai-completions`，等于静默降级
实时模型行。滚动升级期间不要在旧副本上编辑含实时协议的供应商模型；先升级全部副本（或只把实时流量
与管理面模型编辑路由到已升级副本），升级完成后复核协议集合。保留实时模型行时回滚也同理。

**主密钥轮换。** 轮换、`-migrate-encrypt` 与启动安全自检现覆盖全部六列，包括
`assistant_config.internal_key_enc`、`assistant_approvals.arguments_enc`、
`oidc_login_states.code_verifier` 与 `settings.proxy_ca_key`。双密钥窗口内新旧密钥密文
（含 PKCE verifier、助手内部密钥、审批参数密文与代理 CA 私钥）均可读；若移除旧密钥后这些列出现 `unrecoverable`，
助手配置会显示 `ready=false`（重新保存配置以重建内部密钥），参数密文无法解密的审批无法执行
（拒绝或等待过期），`settings.proxy_ca_key` 不可恢复会使代理启动失败，需找回封存密钥或清理
CA 两列并重新分发 CA。移除 `-previous-master-key` 前仍须清理旧 tokenvault 条目。

**反向代理与 SSE 超时。** 助手事件流（`GET /admin/assistant/sessions/{id}/stream`）是长连接
`text/event-stream`。它会发送 `X-Accel-Buffering: no`（以及 `Cache-Control: no-cache, no-store`），并每
15 秒输出一条 `: keepalive` 注释。对 nginx / 负载均衡等代理，请为该路径关闭响应缓冲，把读超时设置得
**大于审批超时**（`approval_timeout_seconds`，默认 600 秒），且由于单次运行最长可达 30 分钟，最好大于
运行时长；不要重试或缓冲发往 `/admin/assistant/*` 的 POST 请求，并确保空闲 keepalive 超时大于 15 秒；
不要改写或压缩 SSE 响应体。**必须配置会话粘性：** 实时 SSE 扇出仅在进程内生效（事件会持久化以支持重连回放，但实时文本增量与审批卡片只推送给与运行在同一副本上的订阅者，`secret_once` 永不落库）。请为 `/admin/assistant/*` 配置粘性路由，使同一对话的消息、SSE、审批决策与取消请求固定在同一个副本（例如基于 Cookie 或会话 ID 的亲和策略）；未配置时，重连只能回放已持久化事件，实时投递与一次性明文会丢失。

**反向代理与实时 WebSocket 会话。** `GET /v1/realtime`、`GET /realtime` 与
`GET /ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent` 都是 WebSocket
升级请求：代理必须转发 `Upgrade` 与 `Connection` 头（nginx：
`proxy_set_header Upgrade $http_upgrade; proxy_set_header Connection "upgrade";`，并设
`proxy_http_version 1.1`），不得缓冲、重试或压缩升级后的连接，并放行 `101 Switching Protocols`
响应。网关不限制单会话最大时长、也不做 WebSocket 层业务心跳：请配置**合理的 idle timeout** 作为
长会话空闲占用的运维兜底（例如把 `proxy_read_timeout` / `proxy_send_timeout` 设为略大于最长预期
静默间隔，而不是沿用很短的 HTTP 默认值）；这是长会话空闲占用的 follow-up 兜底，不新增网关 flag
或环境变量。配额预占与并发租约仍按既有心跳续租，会话结束时统一释放。

## Docker

仓库提供多阶段 `Dockerfile`：先构建静态二进制（关闭 CGO；SQLite 使用纯 Go 驱动），
再拷贝到极简的 `alpine` 运行镜像，以非 root 用户（UID/GID 65532）运行。

```bash
docker build -t aigate .
```

发布镜像打 `0.4.0` 标签（`ghcr.io/tencentcloud/aigate:0.4.0`）。

用 SQLite（默认）运行。默认 DSN 为 `/data/aigate.db`，镜像已为非 root 用户预建可写的
`/data`，因此把宿主目录挂载到该处以持久化数据：

```bash
docker run -d --name aigate \
  -p 8080:8080 \
  -v "$PWD/gateway-data:/data" \
  -e AIGATE_MASTER_KEY='<64 hex 或 base64 主密钥>' \
  aigate
```

`AIGATE_MASTER_KEY` 是必填项：不传时容器启动即退出（`master key is required unless -dev is set...`），
不要在生产的容器上加 `-dev`。首次启动且尚无管理员时，网关会自动生成管理员 token 并在 stdout
**只打印一次**——用 `docker logs aigate` 查看；也可用 `AIGATE_INIT_ADMIN_TOKEN` 指定自己的 token。

说明：

- **端口** —— 镜像暴露 `8080`，按需发布（`-p 8080:8080`）。
- **数据目录** —— SQLite 默认落在容器工作目录下的 `/data/aigate.db`。把 volume 挂到
  `/data` 才能跨重启保留数据库；不挂载则容器重启即丢失全部数据。
- **主密钥** —— 必须传 `-e AIGATE_MASTER_KEY=…`；见「密钥加密」。
- **管理员 token** —— `AIGATE_INIT_ADMIN_TOKEN` 可选。为空时首次启动自动生成并打印一次
  （见上）；服务端只存哈希。
- **健康检查** —— 镜像声明了 `HEALTHCHECK`，每 30s 通过 `wget` 调用 `GET /healthz`，
  超时 3s、启动期 5s。`docker ps` 会显示 `healthy`/`unhealthy`；健康响应为
  `{"status":"ok"}`。
- **MySQL** —— 覆盖启动命令以指向外部数据库：
  `docker run ... aigate -db-type mysql -db-dsn '<DSN>' -master-key '<主密钥>'`。

**Docker Compose。** 仓库的 `docker-compose.yml` 使用
`ghcr.io/tencentcloud/aigate:0.4.0`，并从环境读取 `AIGATE_MASTER_KEY`；未设置时
`docker compose up` 会直接报错。compose 不传 `-dev`，且 `AIGATE_INIT_ADMIN_TOKEN` 没有默认值：
为空时首次启动自动生成管理员 token 并打印一次到容器日志（`docker compose logs aigate`）。

## 上游 SSRF 策略

发往上游模型端点与 webhook 接收端的出站请求都会经过 SSRF 防护，覆盖三个点位：
请求前的 URL 校验、拨号时的地址校验（会重新解析 DNS）、以及每一个重定向目标的校验。

日志回调的 Langfuse 出口不在此策略内：目标由运维配置的 `host` 决定，使用标准库
HTTP 客户端、不经过 SSRF 拨号器，也不受 `-allow-private-upstreams` 约束。

被拒绝的地址分两档：

1. **永久拒绝** —— 与配置无关、始终拒绝，因为放行它们不存在合法用途。包含云元数据
   地址（`169.254.169.254`、`100.100.100.200`、`fd00:ec2::254`）、link-local
   （`169.254.0.0/16`、`fe80::/10`）、未指定地址（`0.0.0.0`、`::`）、多播/广播、
   `0.0.0.0/8`、`192.0.0.0/24`、`240.0.0.0/4`，以及 TEST-NET 网段
   （`192.0.2.0/24`、`198.51.100.0/24`、`203.0.113.0/24`）。
2. **私网/回环档** —— 默认拒绝。仅显式设置 `-allow-private-upstreams=true`（或
   `AIGATE_ALLOW_PRIVATE_UPSTREAMS=true`）才放行，或使用 `-dev`（该模式下本开关默认
   `true`）。包含回环（`127.0.0.0/8`、`::1`）、RFC1918（`10/8`、`172.16/12`、`192.168/16`）、
   CGNAT（`100.64.0.0/10`）、`198.18.0.0/15`、ULA（`fc00::/7`）与
   `2001:db8::/32`。

生产（未传 `-dev`）下，私网与回环上游默认被拒绝，需要显式放开。启动安全自检会报告本开关
的生效值及其来源（显式 flag / 环境变量 / 模式默认）。要放行本机的 Ollama/vLLM、内网自建的
模型服务或本地 API 代理：

```bash
bin/aigate ... -allow-private-upstreams=true
# 或
AIGATE_ALLOW_PRIVATE_UPSTREAMS=true bin/aigate ...
```

本地开发可整体使用 `-dev` 同时放宽本开关与主密钥要求。未放开时，解析到私网或回环地址的
上游会被拒绝，报 `target address not allowed`。该开关只控制这一档；永久拒绝集（含云元数据
地址）在任何配置下都保持拦截。同一策略也作用于 webhook 投递（以及 SMTP）——内网接收端受
同一开关控制。

**OpenAPI 型 MCP 服务器同样走这两档。** 非内置行中，`http(s)://` 形式的 `spec_path` 与
`openapi` 型服务器的 `base_url` 都经过该策略；本机回环也属于私网，要让网关调用
`http://127.0.0.1:8080` 这类本机 OpenAPI 服务，必须显式放开（或 `-dev`），不提供按服务器的私网后门。
内置 `aigate` 行（`source=builtin`）不发起任何出站请求：规格内嵌于二进制、调用在进程内分发，
因此既不需要 `-mcp-openapi-spec-root` 也不需要 `-allow-private-upstreams`。注意
`-allow-private-upstreams` 是**进程级**开关：仅为某一台本机 OpenAPI 服务打开它，也会同时放大
webhook 投递、SMTP 与模型上游等全部出站面；永久拒绝集保持不变。

上游请求**不使用环境变量代理**（`HTTP_PROXY` / `HTTPS_PROXY`）：一旦走代理，拨号层
校验的将是代理地址而非真实目标，与「SSRF 全链硬化」冲突。需要代理出口时请使用透明
代理或专用 NAT。

## Agent 透明代理（HTTPS 前向代理）

网关可选启动一个独立的 HTTPS 前向代理监听，让员工自购的 agent 工具通过 `HTTPS_PROXY` 接入，
由网关终结 inspect 白名单域名的 TLS、执行请求侧护栏并落请求日志审计。完整接入、CA 分发与
主机规则示例见 [docs/agent-proxy.zh-CN.md](agent-proxy.zh-CN.md)；管理接口字段见 API 参考与
[openapi.yaml](openapi.yaml)。默认关闭：`-proxy-addr` 为空时不监听、不生成 CA、不读取代理配置，
也不改变现有管理面/数据面/WebUI 的启动与行为。

**配置与启动。** `-proxy-addr`（或 `AIGATE_PROXY_ADDR`、YAML `server.proxy-addr`）设为监听地址即启用，
例如 `-proxy-addr 10.0.0.10:18080`；为空即关闭。代理监听是独立 `http.Server`，只接受代理语义
（`CONNECT host:443`），不注册任何 `/v1/*`、`/admin/*`、`/ui/*` 路由，也不套主站的请求日志、
回调或指标中间件；代理监听失败与主监听失败同样按启动失败处理。启动日志输出 `agent proxy listening`
（带 `addr`）。**代理端口只应绑定受信内网地址，不要暴露公网**：代理 URL 是 `http://`，Basic 凭据
（`sk-ag-` 密钥）在客户端到网关的内网一跳到明文传输；建议为代理用途发放独立、可单独吊销的密钥。

**CA 生成与启动失败。** 仅在 `-proxy-addr` 非空时，启动阶段会确保根 CA 存在：不存在则生成
ECDSA P-256 自签根 CA（有效期 10 年），公钥证书写入 `settings.proxy_ca_cert`，PKCS#8 私钥经
`internal/crypto` 加密后写入 `settings.proxy_ca_key`（`-dev` 未配主密钥时明文落库并沿用现有告警
口径）；存在则解密加载；多实例首次并发启动由条件更新保证只生成一张 CA。**已存在但解密或解析
失败时拒绝启动并输出明确错误，绝不静默重新生成**（否则已下发 CA 的客户端全部失效）；此时应找回
原主密钥，或在确认更换 CA 并准备重新分发后清理损坏的 CA 行再重启。`GET /admin/proxy/ca` 只返回
公钥证书 PEM（`proxy-addr` 为空或 CA 尚未生成时返回 `409` `proxy is not enabled`），私钥无任何
导出通道；该私钥列与其他密钥列一样纳入 `-migrate-encrypt`、主密钥轮换与启动自检。
首期无 CA 轮换/吊销（CRL/OCSP），更换 CA 需重新下发。

**出站与安全。** 代理转发与 tunnel 拨号沿用上游 SSRF 防护（URL 校验 + 拨号时重解析，永久拒绝集
始终拦截；不跟随重定向，不使用环境变量代理）；默认拒绝私网/回环目标，需要代理到私网目标时才
显式放开 `-allow-private-upstreams`。主机规则存于 `settings.proxy_hosts`，每次 `CONNECT` 从数据库
读取，修改立即生效；规则为空或解析失败按空名单处理（全部拒绝），绝不 fail open。代理管理接口
`GET/PUT /admin/proxy/config` 与 `GET /admin/proxy/ca` 仅管理员可访问；`PUT` 严格校验主机规则并记
admin audit log。CA 分发与 `HTTPS_PROXY` 配置示例见 [docs/agent-proxy.zh-CN.md](agent-proxy.zh-CN.md)。

## 运维要点

### 启动与优雅停机

收到 `SIGINT`/`SIGTERM` 后，网关先停止接受新请求，最多等待 10 秒让在途请求完成，随后
按 `srv.Shutdown` → 代理监听（启用时）→ MCP 网关 → Agent 审计写入器 → 请求日志 writer → 回调 Dispatcher
→ 告警与 FinOps 评估循环 → 通知服务 → 护栏 → 用量派生投影 worker → webhook 队列的顺序
排空；各阶段共用同一 10 秒预算，预算耗尽时未排空事件会丢失。`stopped` 日志给出四个
计数：`webhook_dropped` / `request_log_dropped` / `callback_dropped` / `mcp_dropped`
（回调计数只统计 `Submit` 侧丢弃）。没有用量丢弃计数：用量记账是同步的，要么在成功
终态前提交、要么让请求失败（见「用量必须入账与配额硬上限」）。派生日聚合经 outbox 异步
投影；webhook 投递仍是「尽力而为 + 重试」语义。代理监听与主服务共用同一 10 秒预算；
停机回调会直接关闭在途 `CONNECT` 隧道与 `inspect` 连接，不做额外排空；未启用代理时跳过该阶段。

### 启动安全自检

初始管理员就绪后、HTTP 开始监听前，网关会输出一次结构化启动安全自检报告。它不阻断启动，
也绝不打印密钥材料或令牌。每项结论是一条 `security self-check` 结构化日志，带 `check`、
`warn` 与下表字段；末尾一条 `security self-check complete` 给出 `warnings` 条数。

| `check` | 字段 | 告警条件 |
|---------|------|----------|
| `mode` | `dev` | —（报告是否启用 `-dev`） |
| `encryption` | `enabled`、`provider`、`key_id`、`previous_key_id`（配置了旧密钥时另有 `rotation`: `on-startup`） | 未启用加密（未配置时 `key_id` / `previous_key_id` 为空） |
| `ssrf` | `allow_private_upstreams`、`source`（`flag` / `env` / `config` / `default`） | 私网/回环上游被放行 |
| `admin_bootstrap` | `outcome`（`existing` / `configured` / `generated`；`generated` 时另有 `token`: `printed once`） | —（`generated` 表示 token 已在前述位置打印一次） |
| `secret_rows` | `table`、`column`、`plaintext`、`current_key`、`legacy_v1`、`unknown_key`（逐列一条；存在明文行，或 `gm` 下存在 `legacy_v1`/`unknown_key` 行时另有 `action`: `run -migrate-encrypt`） | 存在明文、历史 `enc:v1:` 或 `unknown_key` 行（任何非当前密钥且非当前算法目标格式的密文，含轮换窗口内的旧密钥行、`gm` 下残留的 `enc:v2:` AES 密文与跨算法密文）；或加密未启用却存在密文；扫描失败则输出一条带 `error` 的告警 |
| `risky_flags` | `metrics_public` | `-metrics-public=true` |

扫描的六列是 `credentials.secrets_json`、`webhooks.secret`、
`assistant_config.internal_key_enc`、`assistant_approvals.arguments_enc`、
`oidc_login_states.code_verifier` 与 `settings.proxy_ca_key`。`encryption` 的 `provider` 报告当前 `crypto-provider`；
`key_id`/`previous_key_id` 是主密钥在当前 provider 对应算法下的指纹（`international` 为 SHA-256
前 8 字节 hex，`gm` 为 SM3 前 8 字节 hex）。生产中的明文行只告警、不阻断启动：执行
`-migrate-encrypt` 或重新保存相关配置即可加密。`legacy_v1` 行在封存它的密钥（当前或旧密钥）
仍配置时可读，双密钥轮换会将其改写为当前主密钥与当前算法的目标密文（`international` 为
`enc:v2:`，`gm` 为 `enc:v3:sm4gcm:`）。`unknown_key` 统计所有非当前密钥与当前算法目标格式的
密文：轮换窗口内的旧密钥行包含在内，会由后台轮换改写；`gm` 模式下残留的 `enc:v2:` AES 密文也
计入 `unknown_key`，因此 `gm` 下存在 `legacy_v1` 或 `unknown_key` 时会附带
`action: run -migrate-encrypt` 提示执行迁移。只有真正未知 key-id、未知算法或损坏的密文无法
解密，需要找回封存它的密钥或重新录入该配置。自检在后台轮换启动之前执行，因此这些行会在该次
启动告警。扫描失败只记一条告警，不阻断启动。

### 日志

日志为结构化输出，经 `internal/logger`（当前实现基于标准库 `log/slog`）写到 stderr（级别、格式
与输出目标可按「日志输出与部署形态」配置）。启动日志包含监听地址、DB 类型、时区，以及
启动安全自检报告（其中包含 SSRF 设置与未启用加密的告警）；`stopped` 日志包含上述四个丢弃
计数。请求链路中的失败（模型解析、上游错误、记账写入失败）与 webhook 投递失败都会连同
相关标识一起记录。

### 日志输出与部署形态

进程日志统一由 `internal/logger` 封装输出（当前实现基于标准库 `log/slog`）。默认 `logging.level: info`、
`logging.format: text`、`logging.console: true` 写 stderr、`logging.file` 为空；不配置任何日志项时输出位置与级别
与先前一致（写 stderr、Info 级别）。`logging.add-source` 默认开启，每行会带调用点 `source`（text 为
`source=file:line`，json 为 `source.function/file/line`），会略微增加单行体积，不需要可设为 `false`。
`logging.level: debug` 会打开生产代码 31 处 `Debug` 调用点，日志量会明显放大，只建议排障时短时开启。

- **K8s Pod**：保持默认 stderr（`logging.console: true`、`logging.file` 为空），不写容器文件；推荐
  `logging.format: json` 交日志采集器或 `kubectl logs`。确需写容器文件时同时置 `logging.console: false`
  （否则 stderr 与文件双写）。
- **单机二进制 / systemd**：配置 `logging.file`（建议绝对路径，如 `/var/log/aigate/aigate.log`）启用
  内置大小轮转，磁盘占用上限 ≈ `(logging.max-backups + 1) × logging.max-size-mb`（默认 ≈ 400 MiB），
  可按需置 `logging.console: false` 仅写文件；也可不配置 `logging.file`、保持默认 stderr 交给 journald 收集。
- **内置轮转与外部 logrotate**：`logging.max-size-mb` 默认 `100`；内置轮转把备份重命名为
  `<logging.file>.1`..`<logging.file>.N`（`logging.max-backups: 0` 时轮转直接丢弃旧文件），`logging.max-age-days > 0`
  时在启动与每次轮转后按 mtime 清理超龄备份。`logging.max-size-mb: 0` 关闭内置轮转、单文件无限追加，
  交给外部 logrotate；**同一文件不可同时由内置轮转与外部 logrotate 处理**，关闭内置轮转后
  `logging.max-backups`、`logging.max-age-days` 不生效。同一 `logging.file` 不支持多实例共享（只允许一个进程写）。

### 首次启动的管理员 token

当不存在管理员且 `-init-admin-token` 为空时，网关会生成一个 token 并**只打印一次**
到 stdout，前缀为 `initial admin token (shown once):`。服务端只存哈希，因此 token
丢失无法找回——请改为通过管理面 API 重新签发。重启网关不会重建或重新打印管理员。

### 请求限制

管理面与用户面请求体上限为 1 MiB；数据面 `/v1/*` 默认 200 MiB（`-max-request-body-mb`，1–1024）。
HTTP 服务使用 10 秒的请求头读取超时；上游调用使用 5 分钟超时；决策模型调用为 2 分钟，
流式 `/v1/messages` 与 `/v1/responses` 请求（以及 Gemini 流式）最长可运行 30 分钟。

### 健康检查

`GET /healthz` 返回 `{"status":"ok"}`，免鉴权，可用于存活探针。Docker 镜像即用它作为
`HEALTHCHECK`。

### webhook 投递

webhook 订阅位于 `/admin/webhooks`；每条投递最多尝试 **3 次**（两次尝试之间分别等待
1s 与 5s），单次超时 10 秒，最终记录为 `success` 或 `failed`。信封、请求头与签名口径
见 API 参考的「webhook 事件交付」附录。

排查投递请使用可查询的投递记录：

```bash
# 查看某订阅的近期投递（分页、按时间倒序）
curl -sS "http://127.0.0.1:8080/admin/webhooks/1/deliveries?page=1&page_size=50" \
  -H "Authorization: Bearer <ADMIN_TOKEN>"
```

每条记录带 `status`、`attempts`、`last_status` 与 `last_error`：接收端不可达时 `last_status`
为 0 且 `last_error` 为传输错误，接收端返回错误时 `last_status` 为 5xx。
由于投递是异步的，接收端缓慢或不可用不会影响数据面：事件队列（`-webhook-buffer`）满时
事件被丢弃并计数，而非阻塞调用方。

> **投递记录保留策略。** `webhook_deliveries` 行按 `-webhook-delivery-retention-days`
> （默认 `7`；`0` = 永久保留）清理：投递器启动时清理一次、此后每小时清理过期记录。
> 设为 `0` 可无限保留历史，请自行归档或删除旧的 `webhook_deliveries` 行。

## 构建与测试

```bash
make build      # 构建 bin/aigate
make test       # 单测
make vet        # go vet
make test-e2e       # 端到端冒烟（SQLite，无外部依赖）
make test-e2e-mysql # 同一套用例跑 MySQL（起 mysql:8.0 容器；需 Docker）
```

从源码构建需要 **Go 1.27+**（`go.mod` 声明 `go 1.27.0`）。`make build` 还会先构建内置 WebUI，
因此还需要 Node.js 与 pnpm（Dockerfile 使用 `node:22-alpine` 并固定 `pnpm@10.4.1`）。

`make test-e2e` 构建两个二进制，用 mock 上游驱动，后端是临时 SQLite 库（由网关启动时
AutoMigrate 建表，跑完删除）。`make test-e2e-mysql` 默认启动一次性 `mysql:8.0` 容器（需
Docker；宿主机没有 `mysql` 客户端时会自动 `docker exec` 进容器执行 SQL），重置专用
`aigate_e2e` 库、导入 `sql/init.sql` 后跑同一套用例；设置 `AIGATE_E2E_MYSQL_USE_EXISTING=1`
可改为复用已有 MySQL 实例。前置条件与环境变量覆盖见 `test/e2e/README.md`。

## 升级到 0.4.0 与主密钥轮换

本节只覆盖 0.4.0 的默认值、密文格式与主密钥切换，不替代 schema 升级工作：0.4.0 的 MySQL
schema 迁移仍以 `CHANGELOG.md` 的 0.4.0 Breaking 段与下方「仅 MySQL」各升级节为准（含
`protocol_type` 的 JSON 数组化变更——它不兼容旧的裸字符串行，升级时需按更新后的
`sql/init.sql` 重建）。SQLite 在启动时由 AutoMigrate 补齐 schema。

**0.3.0 与 0.4.0 副本不得混跑**：0.3.0 只识别 `enc:v1:`，会把 `enc:v2:` 当作明文，从而把
密文本身当凭据发给上游。必须一次性替换全部副本。

现有部署升级到 0.4.0 时，必须满足其一：

- 配置主密钥（`-master-key` 或 `AIGATE_MASTER_KEY`；0.3.0 当时配了主密钥就沿用那把，
  否则现在配置一把）；或
- 传 `-dev`（仅开发用途，绝不能用于生产部署）。

依赖私网/回环上游的部署还必须显式设置 `-allow-private-upstreams=true`（或
`AIGATE_ALLOW_PRIVATE_UPSTREAMS=true`），因为生产默认值已是 `false`。

### 从 0.3.0 升级到 0.4.0（沿用主密钥）

1. 停掉所有 0.3.0 副本。
2. 在 MySQL 上执行 0.4.0 所需的 schema 迁移——特别是
   `sql/20261223-remove-routing-scope.sql`、`sql/20261225-user-access-token.sql`、
   `sql/20261225-quota-unit.sql`、`sql/20261226-quota-accounting.sql` 与
   `sql/20261227-finops.sql`，以及 `CHANGELOG.md` 0.4.0 说明与下方「仅 MySQL」各节要求的
   其它脚本——并按更新后的 `sql/init.sql` 重建以处理 `protocol_type` 的 JSON 数组化变更。
   SQLite 在启动时由 AutoMigrate 补齐。（管理助手是 Unreleased 特性，不属于 0.4.0；启用它的存量
   MySQL 实例还需要执行 `sql/20261228-admin-assistant.sql`，见「管理助手」。）若同时升级到包含 Agent 识别重设计
   的后续构建，存量 MySQL 实例还须先执行 `sql/20261229-agent-identification.sql`（见「Agent 识别规则与图标
   schema 升级（仅 MySQL）」）；若升级到包含工作目录统计的后续构建，还须先执行
   `sql/20261230-agent-workdir.sql`（见「工作目录识别 schema 升级（仅 MySQL）」）。
3. 所有副本用 0.3.0 当时的同一把主密钥启动 0.4.0，若它当时未配主密钥则现在配置一把（这一步
   不需要旧密钥）。
4. 确认启动自检报告显示加密已启用、`provider` 与 `key_id` 符合预期，且告警符合你的意图；随后验证请求正常。

存量 `enc:v1:` 行仍可读（该行被更新时会重新加密为 `enc:v2:`，其余由双密钥轮换改写）。明文行
只告警；需要加密请执行 `-migrate-encrypt`。

### 主密钥在线轮换

所有副本都必须运行 0.4.0，且密钥环必须在所有副本上一起切换。

1. 在每个副本上把新密钥配为 `-master-key`、旧密钥配为 `-previous-master-key`（或
   `AIGATE_MASTER_KEY` / `AIGATE_PREVIOUS_MASTER_KEY`），然后所有副本一起重启。**密钥环必须
   在所有副本上一起切换**：仍停留在旧密钥环（`current=A` 且无旧密钥）的副本无法解密已被新
   密钥 B 重新封存的行。必须先让全部旧环副本退出服务，再让新环副本开始提供服务；不得逐个
   滚动切换密钥环。不要只给部分副本配旧密钥。
2. 网关会在后台轮换 `credentials.secrets_json`、`webhooks.secret`、
   `assistant_config.internal_key_enc`、`assistant_approvals.arguments_enc`、
   `oidc_login_states.code_verifier` 与 `settings.proxy_ca_key`；更新是条件更新，
   多副本并发安全。在每个副本上等待
   `master key rotation finished: remove -previous-master-key only after clearing old tokenvault entries (see docs/deploy)`。
   `migrated` 与 `skipped` 属正常。若 `unrecoverable > 0`，这些行会记日志并永久跳过：找回
   能解密它们的密钥，或重新录入该条凭据 / webhook 密钥 / SMTP 密码（管理助手需重新保存配置重建
   内部密钥；参数密文解不开的审批需拒绝或等待过期），然后重启副本让轮换重跑（幂等）。`failed`
   行与扫描错误会每分钟自动重试。
3. 在维护窗口清理旧密钥封存的 tokenvault 条目（Redis 的 `aigate:pii:` 前缀下），或确认已过期。
   未使用 Redis 时条目在进程内，重启网关即可清空。
4. 完成上述步骤后，才从所有副本移除 `-previous-master-key` 并重启。

旧 tokenvault 条目仍在时移除旧密钥会使这些条目无法解密：只要某个 scope 内有一条条目无法
解密，该 scope 的 `Snapshot` 就会失败，整个 scope 的还原都降级为掩码（包括该 scope 内新写入
的当前密钥令牌），直到旧条目被清理；新写入仍然成功。`-previous-master-key` 需要同时配置
`-master-key`，格式相同且必须不同；非法或相同的密钥会拒绝启动。再次换钥按同一流程执行。

## 历史版本：从 0.1.0 升级到 0.2.0（仅适用于 0.2.x；0.3.0 仅支持全新安装）

MySQL 部署**不会**自动迁移；SQLite 部署由 AutoMigrate 在启动时补齐。MySQL 请在启动新版本前
按下面顺序执行六个增量脚本。全新安装只导入 `sql/init.sql` 就够了；前四个脚本不可重复执行，
第二次会以 `Duplicate column name` 报错，这是刻意为之，避免静默漏建。**最后两个是例外**：
`sql/20261214-guardrails.sql` 与 `sql/20261214-mcp-gateway.sql` 只含
`CREATE TABLE IF NOT EXISTS`，可以重复执行。

```bash
mysql -u... -p dbname < sql/20261123-cost-billing.sql         # billing_mode 与价格/汇率表
mysql -u... -p dbname < sql/20261124-auto-routing.sql         # 路由规则与 auto 伪模型
mysql -u... -p dbname < sql/20261124-model-capabilities.sql   # context_window、max_output_tokens、supports_image、effort_levels
mysql -u... -p dbname < sql/20261130-model-compat-options.sql # compat_options（存量行回填为 '{}'）
mysql -u... -p dbname < sql/20261214-guardrails.sql          # 护栏三张表：guardrails / guardrail_bindings / guardrail_runs
mysql -u... -p dbname < sql/20261214-mcp-gateway.sql         # MCP 三张表：mcp_servers / api_key_mcp_servers / mcp_tool_calls
```

六个脚本都只加列/建表并回填新增列（其中 `sql/20261124-auto-routing.sql` 在旧自动路由配置启用时
会迁移出一条 `model_routers` 行）；它们不删除既有数据，可在线执行，但加列可能短暂锁表。
存量模型行为保持到有人在管理面配置新字段。Responses 有状态调用所需的 `response_states` 表在 SQLite 由
AutoMigrate 创建，MySQL 侧已包含在 `sql/init.sql` 中——比它更早的实例请先补导入该脚本。
MCP 面路由始终注册，没有单独开关；新装启动即幂等登记内置服务器 `aigate`，因此列表至少包含这一行，
其余服务器只在显式登记后出现。

**升级必须先执行 `sql/20261214-mcp-gateway.sql`。** 本版本的既有密钥管理
接口会读 `api_key_mcp_servers`：`dto.BuildKeyResponse` / `ListKeyResponses` 调
`ListMCPServers`，凭据删除调 `CountMCPCredentialRefs`。存量 MySQL 未执行
`sql/20261214-mcp-gateway.sql` 时，既有密钥 CRUD/列表与凭据删除接口会直接 500。
启动新二进制前请按顺序执行完六个脚本。

数据面请求体上限是启动参数而非表结构：`-max-request-body-mb` 默认 200，只作用于 `/v1/*`。

### 限流相关的 schema 升级（仅 pre-0.3.0）

> 历史说明：执行当时模型表还是 `provider_models` / `service_models`。在当前（合并为 `ai_model` 的）
> 版本上，唯一受支持的安装路径是全新导入 `sql/init.sql`（0.3.0 起的全新安装口径）；本脚本仅保留其
> 历史升级窗口。

`api_key_model_rate_limits` 与限流列随 **0.3.0** 发布（`sql/init.sql` 共 26 张表并已包含）。
`sql/20261216-rate-limit.sql` 仅适用于 0.3.0 之前创建
（pre-0.3.0 / 20261216 前）的 MySQL 实例，不得对 0.3.0 schema 执行；
**0.3.0 相对 0.2.x 仅支持全新安装**，请直接导入 `sql/init.sql`。

```bash
mysql -u... -p dbname < sql/20261216-rate-limit.sql     # （历史，仅 pre-0.3.0）api_keys / provider_models 的 rpm_limit + tpm_limit，以及 api_key_model_rate_limits 表
```

该脚本**仅用于升级、不可重复执行**（`ALTER TABLE ... ADD COLUMN` + `CREATE TABLE`），第二次执行
会以 `Duplicate column name` 报错，这是刻意为之。SQLite 由 AutoMigrate 补齐列与新表。
脚本只加列/建表、不改写已有行，因此未配置上限时（全部为 0 = 不限）数据面行为与之前一致。

### 自动服务模型 schema 升级（仅 MySQL；pre-0.3.0 模型 schema）

> 历史说明：本脚本面向 pre-0.3.0 模型 schema，当时的模型表是 `provider_models` 与 `service_models` /
> `service_model_targets`。0.3.0 版本已将它们合并为 `ai_model` + `ai_model_targets`；请在新库上全新
> 导入当前 `sql/init.sql`，不要执行这些增量脚本。

自动创建服务模型能力新增 `service_models.auto_key`（`CHAR(64) NULL`，唯一键
`uk_service_models_auto_key`）、`service_model_targets.auto_created`（`TINYINT(1) NOT NULL
DEFAULT 0`）与 `settings.auto_service_model_backfill_v1`（`TINYINT(1) NOT NULL DEFAULT 0`）。
MySQL 请在启动新二进制前执行一次新增的增量脚本：

```bash
mysql -u... -p dbname < sql/20261216-auto-service-model.sql # auto_key + uk_service_models_auto_key、目标边 auto_created、回填标记
```

这是适用于**尚未包含这些列的 pre-0.3.0 `sql/init.sql` 安装实例**的升级脚本。用更新后的
`sql/init.sql` 全新安装的实例已包含这三项，**不得**再执行该脚本。脚本仅用于升级、不可重复
执行（`ALTER TABLE ... ADD COLUMN` 与新增唯一索引）；第二次执行会以
`Duplicate column name` 报错，这是刻意为之。SQLite 由启动时 AutoMigrate 补齐列。脚本只加
列/索引、不改写已有行，因此升级前路由行为不变；新二进制首次启动时的一次性回填
（`settings.auto_service_model_backfill_v1`）会为每个既有 `(provider, model_id)` 模型组
创建一个服务模型、挂上 `auto_created=true` 关联边、名称冲突跳过并告警，然后置位回填标记。

### 用量 Dashboard 与 Agent schema 升级（仅 MySQL）

用量页 Dashboard 能力为 `llm_usage_logs` 增加 `endpoint` 列，并新增五张派生日聚合表
（`daily_usage_models`、`daily_usage_keys`、`daily_usage_users`、`daily_usage_groups`、
`daily_usage_errors`）及其索引。**MySQL 升级前请先执行 `sql/20261222-usage-dashboard.sql`**：

```bash
mysql -u... -p dbname < sql/20261222-usage-dashboard.sql # endpoint 列 + 五张日聚合表
```

Agent 维度为 `llm_usage_logs` 增加 `agent` 列并新增 `daily_usage_agents` 派生日聚合表。
**MySQL 升级前请在 Dashboard 脚本之后执行 `sql/20261222-usage-agent.sql`**（该脚本把
`agent` 列放在 `endpoint` 之后）：

```bash
mysql -u... -p dbname < sql/20261222-usage-agent.sql # agent 列 + daily_usage_agents 表
```

两份脚本的 `ALTER TABLE` 部分均仅用于升级且不可重复执行（第二次执行会以
`Duplicate column name` 报错，这是刻意的）；`CREATE TABLE IF NOT EXISTS` 部分可安全
重复执行。SQLite 由 AutoMigrate 在启动时补齐新列与新表。旧二进制兼容新增列（带默认值）。
历史用量不会回填到新表；跨升级日期的查询用 `coverage_start` 提示部分覆盖。

### 管理操作审计日志 schema 升级（仅 MySQL）

管理操作审计日志能力新增 `admin_audit_logs` 表（记录 `/admin/*` 写请求的仅追加审计行）。
**MySQL 升级前请先执行 `sql/20261222-admin-audit-log.sql`**：

```bash
mysql -u... -p dbname < sql/20261222-admin-audit-log.sql # admin_audit_logs 表
```

该脚本仅包含 `CREATE TABLE IF NOT EXISTS`，可安全重复执行，不改写任何存量行。SQLite 由
AutoMigrate 在启动时自动建表。

### Agent 网关 schema 升级（仅 MySQL）

A2A Agent 网关新增 `agents`、`api_key_agents` 与 `agent_calls` 三张表。
**MySQL 升级前请先执行 `sql/20261223-agent-gateway.sql`**：

```bash
mysql -u... -p dbname < sql/20261223-agent-gateway.sql # agents、api_key_agents、agent_calls 表
```

该脚本仅包含 `CREATE TABLE IF NOT EXISTS`，可安全重复执行，不改写任何存量行。SQLite 由
AutoMigrate 在启动时自动建表，旧二进制不会读写这些表。

### 分组层级 schema 升级（仅 MySQL）

分组层级新增 `user_groups.parent_group_id`（`0` = 根分组）及该列的普通索引
`idx_user_groups_parent_group_id`。**MySQL 升级前请先执行
`sql/20261224-group-hierarchy.sql`**：

```bash
mysql -u... -p dbname < sql/20261224-group-hierarchy.sql # parent_group_id 列 + idx_user_groups_parent_group_id 索引
```

该脚本仅包含 `ALTER TABLE ... ADD COLUMN` / `ADD KEY`，不可重复执行（第二次执行会报
`Duplicate column name` / `Duplicate key name`，这是刻意的）。SQLite 由 AutoMigrate 在
启动时补齐列与索引，旧二进制会忽略它们。

### 活跃下游服务模型 name_key 唯一约束 schema 升级（仅 MySQL）

活跃下游服务模型（`model_type='down'` 且未软删）的 `name_key` 新增数据库级唯一约束：
`ai_model` 增加生成列 `active_name_key`（仅活跃 down 行取 `name_key`，其余与已软删行为 `NULL`）
及唯一索引 `uk_ai_model_active_name_key`。**MySQL 升级前请先执行
`sql/20261224-service-model-name-key.sql`**：

```bash
mysql -u... -p dbname < sql/20261224-service-model-name-key.sql # active_name_key 生成列 + 唯一索引
```

执行前建议先跑脚本头部注释中的预检 SQL，确认不存在同名活跃 down 行；若存在重复，需先人工保留
一条并改名/软删其余行（同时迁移其路由边、密钥绑定、密钥级限流与 scope=model 护栏绑定），再执行
脚本。存在重复时单条 `ALTER TABLE` 会整体失败回滚，不会留下半迁移 schema。该脚本不可重复执行
（第二次会报 `Duplicate column name` / `Duplicate key name`，这是刻意的）。SQLite 由 AutoMigrate
在启动时补齐生成列与索引。

### 路由作用域、服务模型别名与分层路由 schema 升级（仅 MySQL）

本版本移除 `ai_model_targets.scope` / `scope_id`（唯一键收窄为
`router_id, upstream_id, deleted_at`），为下游模型全局别名新增 `ai_model.aliases`，并为分层
`decision` 路由新增 `ai_model_targets.tier`。**MySQL 请先停旧版本二进制，按以下顺序执行三个
脚本，再启动新版本**：

```bash
mysql -u... -p dbname < sql/20261223-remove-routing-scope.sql # 去重候选边、删 scope 列、重建唯一键
mysql -u... -p dbname < sql/20261223-service-model-alias.sql  # ai_model.aliases
mysql -u... -p dbname < sql/20261223-tiered-auto-routing.sql  # ai_model_targets.tier
```

`20261223-remove-routing-scope.sql` 会先按 `(router_id, upstream_id, deleted_at)` 分组去重
（每组保留 `priority` 最小、同值保留 `id` 最小的行），再按路由重排活跃边的 `priority`，避免
存量跨作用域重复边导致唯一键创建失败。数据清洗在事务内提交，schema 变更由单条
`ALTER TABLE` 原子完成，因此重跑失败不会留下半迁移 schema。三个脚本均不可重复执行（第二次
会因列/索引/键已缺失或已存在而失败，这是刻意的）。

### Agent 上下文提示词策略 schema 升级（仅 MySQL）

Agent 上下文提示词策略功能新增 `agent_context_policies` 表（每行一个规范化后的 agent 名，
`''` = 全局默认）。**MySQL 升级前请先执行 `sql/20261224-agent-context-prompts.sql`**：

```bash
mysql -u... -p dbname < sql/20261224-agent-context-prompts.sql # agent_context_policies 表
```

该脚本仅包含 `CREATE TABLE IF NOT EXISTS`，可安全重复执行；不会改写存量行。SQLite 由 AutoMigrate
在启动时补齐该表，旧二进制会忽略它。

### 部门管理员 RBAC schema 升级（仅 MySQL）

部门管理员 RBAC 新增 `user_group_admins` 表，并为 `users` 增加 `allowed_model_ids` 列，
为 `user_groups` 增加 `allowed_model_ids`、`allowed_model_ids_cap`、`member_token_quota_cap`、
`shared_token_quota_cap`、`rpm_limit_cap`、`tpm_limit_cap`、`max_parallel_requests_cap` 列。
**MySQL 升级前请先执行 `sql/20261224-group-admin-rbac.sql`**：

```bash
mysql -u... -p dbname < sql/20261224-group-admin-rbac.sql # user_group_admins 表 + 允许模型/上限列
```

`ALTER TABLE` 部分仅用于升级且不可重复执行（第二次执行会以 `Duplicate column name` 失败，
这是刻意的）；`CREATE TABLE IF NOT EXISTS` 部分可安全重复执行。存量行的新增文本列按类型
隐式默认值填充为空串，整型上限列填充为 `0`。SQLite 由 AutoMigrate 在启动时补齐列与表，
旧二进制会忽略它们。

### 项目管理员 RBAC schema 升级（仅 MySQL）

项目管理员 RBAC 新增 `user_project_admins` 表（每行一条项目管理员绑定）。**MySQL 升级前
请先执行 `sql/20261225-project-admin-rbac.sql`**：

```bash
mysql -u... -p dbname < sql/20261225-project-admin-rbac.sql # user_project_admins 表
```

脚本仅包含 `CREATE TABLE IF NOT EXISTS`，可安全重复执行；不会改写存量行。SQLite 由
AutoMigrate 在启动时补齐该表，旧二进制会忽略它。
### 用户访问 token 自助管理 schema 升级（仅 MySQL）

访问 token 自助管理移除 `users.api_token_prefix` 列，并把 `api_token_hash` 上的唯一索引
`uk_users_api_token_hash` 替换为普通索引 `idx_users_api_token_hash`（未生成 token 的用户
哈希为空串，唯一索引会让多个这样的用户冲突）。**MySQL 请先停旧版本二进制，执行
`sql/20261225-user-access-token.sql`，再启动新版本**：

```bash
mysql -u... -p dbname < sql/20261225-user-access-token.sql # 删除 api_token_prefix 列，唯一索引改为普通索引
```

`ALTER TABLE` 仅用于升级且不可重复执行（第二次执行会以 `Can't DROP ... check that
column/key exists` 失败，这是刻意的）。存量 `api_token_hash` 保留，已签发的 token 继续有效。
旧二进制依赖被删除的列与唯一索引，不能运行在迁移后的 schema 上。SQLite 由 AutoMigrate 在
启动时补齐；用更新后的 `sql/init.sql` 全新安装的实例已包含新 schema，不得执行该脚本。

### User-Agent 规范化规则 schema 升级（仅 MySQL）

User-Agent 规范化改为可配置：`settings` 新增 `agent_ua_rules` 列（`TEXT NOT NULL DEFAULT ('')`；
空串表示「尚未初始化」，`[]` 表示管理员显式清空规则）。**MySQL 启动新版本二进制前请先执行
`sql/20261225-agent-ua-rules.sql`**：

```bash
mysql -u... -p dbname < sql/20261225-agent-ua-rules.sql # settings.agent_ua_rules 列
```

`ALTER TABLE` 仅用于升级且不可重复执行（第二次会以 `Duplicate column name` 失败，这是刻意的）。
用更新后的 `sql/init.sql` 全新安装的实例已包含该列，不得执行该脚本。升级后首次启动时，引擎向
空列写入 9 条初始规则（旧内置识别规则）；存 `[]` 的行不会被重新写入。SQLite 由 AutoMigrate
在启动时补齐该列，旧二进制会忽略它。

### User-Agent 观察列表 schema 升级（仅 MySQL）

原始 User-Agent 观察列表新增 `agent_ua_samples` 表（原始 `User-Agent` 文本、请求次数、首次与
最近观察时间），最多保留 2000 个不同原文。**MySQL 启动新版本二进制前请先执行
`sql/20261225-agent-ua-samples.sql`**：

```bash
mysql -u... -p dbname < sql/20261225-agent-ua-samples.sql # agent_ua_samples 表
```

脚本仅包含 `CREATE TABLE IF NOT EXISTS`，可安全重复执行，不会改写存量行；`user_agent` 使用
`utf8mb4_bin` 排序规则，保证按字节精确、大小写敏感去重。用更新后的 `sql/init.sql` 全新安装的
实例已包含该表，不得执行该脚本；SQLite 由 AutoMigrate 在启动时补齐。样本只从新版本二进制启动
后的请求开始采集，历史请求不回填。

### 通知与 SMTP schema 升级（仅 MySQL）

通知与 SMTP 设置新增 `notifications` 表，并为 `settings` 增加 7 列（`smtp_host`、`smtp_port`、
`smtp_username`、`smtp_password`、`smtp_from`、`smtp_security`、`public_base_url`）。
**MySQL 升级前请先执行 `sql/20261225-notifications.sql`**：

```bash
mysql -u... -p dbname < sql/20261225-notifications.sql # notifications 表 + settings SMTP 列
```

脚本的 `CREATE TABLE IF NOT EXISTS` 可安全重复执行，但 `ALTER TABLE ... ADD COLUMN` 不可重复
执行（第二次会以 `Duplicate column name` 失败，这是刻意的）。SQLite 由 AutoMigrate 在启动时
补齐表与列；用更新后的 `sql/init.sql` 全新安装的实例已包含它们，不得执行该脚本。SMTP 配置
已迁至 YAML `email` 节（见「邮件通知（SMTP）」），`sql/20261231-remove-config-columns.sql`
删除的 12 列中包含 SMTP 6 列与 `public_base_url`（另 5 列为 OIDC 列）。

### Agent 识别规则与图标 schema 升级（仅 MySQL）

Agent 识别规则升级支持自定义请求头与系统提示词正则规则，并新增自定义 Agent 图标配置：`settings` 新增
`agent_identify_rules` 列（`TEXT NOT NULL DEFAULT ('')`，位于 `agent_ua_rules` 之后），并新增
`agent_profiles` 表（`name` 主键、`icon`、`updated_at`）。**先执行 SQL 脚本再升级二进制——MySQL
启动新版本二进制前请先执行 `sql/20261229-agent-identification.sql`**：

```bash
mysql -u... -p dbname < sql/20261229-agent-identification.sql # settings.agent_identify_rules 列 + agent_profiles 表
```

脚本的 `CREATE TABLE IF NOT EXISTS` 可安全重复执行，但 `ALTER TABLE ... ADD COLUMN` 不可重复
执行（第二次会以 `Duplicate column name` 失败，这是刻意的）。SQLite 由 AutoMigrate 在启动时
补齐列与表；用更新后的 `sql/init.sql` 全新安装的实例已包含它们，不得执行该脚本。旧二进制忽略新列
与新表（滚动升级与回滚时结构可保留），但升级窗口内仍须遵循先执行 SQL 脚本再升级二进制的顺序。

新二进制启动时若 `agent_identify_rules` 仍为空串，识别引擎会在启动阶段执行一次性 CAS 种子/迁移写入：
旧 `agent_ua_rules` 列也为空串时写入 12 条默认识别规则（含 Vercel AI SDK `ai-sdk` 规则与 OpenClaw/Hermes 预置系统提示词规则）；旧列
非空时解析旧规则并在默认 User-Agent 兜底规则前插入尚未存在的内置提示词规则（旧列为 `[]` 时仅插入这两条
提示词规则，不恢复 UA 规则）。管理员显式写入新列的 `[]` 重启不会被覆盖；若库中规则与旧版未改动的
11 条默认种子语义等价，启动时也会经 CAS 自动升级为 12 条新默认。

### 其它 0.4.0 schema 升级脚本（仅 MySQL）

以下其余 0.4.0 schema 变更同样需要在 schema 早于它们的 MySQL 实例上执行对应脚本（详见
`CHANGELOG.md`）。请在启动新二进制前执行对应脚本。用更新后的 `sql/init.sql` 全新安装的实例
已包含全部结构，不得执行这些脚本；SQLite 在启动时由 AutoMigrate 补齐。仅含
`CREATE TABLE IF NOT EXISTS` 的脚本（`sql/20261225-quota-increase-request.sql`、
`sql/20261228-memory-bindings.sql`）可安全重复执行；
含 `ALTER TABLE` 的脚本仅用于升级，第二次执行会以 `Duplicate column name` / `Duplicate key name`
失败，这是刻意的。（管理助手是 Unreleased 特性，不属于 0.4.0；其
`sql/20261228-admin-assistant.sql` 使用不带 `IF NOT EXISTS` 的 `CREATE TABLE`，同样仅用于升级、
只能执行一次，是启用助手的存量 MySQL 实例所需脚本，见「管理助手」。
OIDC 单点登录同样属于 Unreleased 特性、不属于 0.4.0；其 `sql/20261229-oidc-sso.sql` 增加五个
OIDC `settings` 列并创建 `oidc_login_states` 表；配置迁到 YAML 后，
`sql/20261231-remove-config-columns.sql` 删除 `settings` 的 12 列（OIDC 5 列、SMTP 6 列与
`public_base_url`）而保留 `oidc_login_states` 表——两个脚本均仅用于升级、只能执行一次，见
「OIDC 单点登录（SSO）」。用量页会话同样是 Unreleased 特性，不属于 0.4.0；
其 `sql/20261229-usage-sessions.sql` 仅用于升级，见下方列表与说明。
下方列表末尾按日期顺序附上以下八个 Unreleased 脚本：`sql/20261229-oidc-sso.sql`、
`sql/20261229-agent-identification.sql`、`sql/20261229-usage-sessions.sql`、
`sql/20261230-agent-workdir.sql`、`sql/20261230-session-identify.sql`、
`sql/20261230-turns.sql`、`sql/20261230-custom-api-passthrough.sql` 与
`sql/20261231-remove-config-columns.sql`（分别见对应专节说明）；
`agent-workdir` 必须先于 `session-identify`；`turns` 与 `custom-api-passthrough` 无顺序依赖
（可在升级前任意时点执行）。`20261231-remove-config-columns.sql` 必须在 `20261225-notifications.sql`
与 `20261229-oidc-sso.sql`（建出它要删的列）之后、把旧配置迁到 YAML 后、启动新二进制前执行；
所有脚本均须在启动新二进制前执行。

```bash
mysql -u... -p dbname < sql/20261222-tenant-hierarchy-quota.sql # 用户/分组/全站限制 + quota_soft_alerts
mysql -u... -p dbname < sql/20261224-user-login.sql            # users email/password_hash + user_sessions
mysql -u... -p dbname < sql/20261225-quota-unit.sql            # settings.quota_unit
mysql -u... -p dbname < sql/20261225-user-profile.sql          # users display_name + active_username_key
mysql -u... -p dbname < sql/20261225-quota-increase-request.sql # quota_requests 表
mysql -u... -p dbname < sql/20261225-usage-turns.sql           # turn_key/turn_source/turn_id/request_id 列 + 索引
mysql -u... -p dbname < sql/20261226-agent-summary.sql         # agents 探测健康列 + agent_calls 索引
mysql -u... -p dbname < sql/20261226-mcp-summary.sql           # mcp_servers 探测健康列 + mcp_tool_calls 索引
mysql -u... -p dbname < sql/20261226-quota-accounting.sql      # usage_id + 配额/outbox 表
mysql -u... -p dbname < sql/20261227-finops.sql                # FinOps 设置列 + 告警覆盖/状态表
mysql -u... -p dbname < sql/20261228-memory-bindings.sql       # memory_bindings 表
mysql -u... -p dbname < sql/20261228-mcp-openapi.sql           # mcp_servers 的 spec_path/base_url/source 三列（仅 MySQL）
mysql -u... -p dbname < sql/20261229-oidc-sso.sql              # OIDC 设置列 + oidc_login_states 表
mysql -u... -p dbname < sql/20261229-agent-identification.sql # settings.agent_identify_rules 列 + agent_profiles 表（Unreleased，含 ALTER TABLE 不可重复执行）
mysql -u... -p dbname < sql/20261229-usage-sessions.sql        # llm_usage_logs 的 session_key/session_id 两列 + session_key 索引
mysql -u... -p dbname < sql/20261230-agent-workdir.sql         # llm_usage_logs.work_dir 列 + settings.agent_workdir_rules 列 + session_workdirs 表（Unreleased）
mysql -u... -p dbname < sql/20261230-session-identify.sql      # settings.session_identify_rules 列 + sessions 表（迁移旧会话后删除 session_workdirs；Unreleased，含 ALTER TABLE 不可重复执行）
mysql -u... -p dbname < sql/20261230-turns.sql                 # turns 表（Unreleased；可重复执行；无顺序依赖）
mysql -u... -p dbname < sql/20261230-custom-api-passthrough.sql # ai_model_prices 自定义计价列 + llm_usage_logs.usage_quantity（Unreleased，含 ALTER TABLE 不可重复执行，无顺序依赖）
mysql -u... -p dbname < sql/20261231-remove-config-columns.sql # 删除 settings 的 12 个配置列（Unreleased，不可重复执行；先迁移旧配置到 YAML）
```

`20261230` 脚本中 `agent-workdir` 必须先执行（建立旧工作目录表），再由 `session-identify` 迁移并删除旧表；
`sql/20261230-turns.sql` 与 `sql/20261230-custom-api-passthrough.sql` 无顺序依赖，可在升级前任意时点执行。

**用量页会话（`sql/20261229-usage-sessions.sql`，Unreleased）。** 请在启动新二进制前执行本脚本。
旧二进制会忽略新增列并继续把两列写成空默认值，因此脚本可在升级前先执行。两列在一条
`ALTER TABLE` 中添加且**不带** `AFTER` 位置子句，MySQL 8 可用 INSTANT DDL 完成加列；随后的
`ADD KEY idx_llm_usage_logs_session_key` 要为高流量 `llm_usage_logs` 表建索引，需要维护窗口。
脚本仅用于升级且不可重复执行（第二次执行会以 `Duplicate column name` / `Duplicate key name`
失败，这是刻意的）；用更新后的 `sql/init.sql` 全新安装的实例已包含两列与索引，不得执行该脚本，
SQLite 由 AutoMigrate 在启动时补齐。历史行不回填：会话字段为空，不出现在会话 Tab。

### 工作目录识别 schema 升级（仅 MySQL）

Agent 工作目录识别为 `llm_usage_logs` 新增 `work_dir` 列（`VARCHAR(512) NOT NULL DEFAULT ''`），为
`settings` 新增 `agent_workdir_rules` 列（`TEXT NOT NULL DEFAULT ('')`），并新建 `session_workdirs` 表
（`session_key` 主键 `VARCHAR(64)`、`work_dir` `VARCHAR(512)`、`agent` `VARCHAR(64)`、`created_at`、
`updated_at`）。**升级 MySQL 前请先执行 `sql/20261230-agent-workdir.sql`**：

```bash
mysql -u... -p dbname < sql/20261230-agent-workdir.sql # llm_usage_logs.work_dir 列 + settings.agent_workdir_rules 列 + session_workdirs 表
```

脚本的 `CREATE TABLE IF NOT EXISTS` 可安全重复执行，但两条 `ALTER TABLE ... ADD COLUMN` 不可重复执行
（第二次会以 `Duplicate column name` 失败，这是刻意的）。`llm_usage_logs` 的加列**不带** `AFTER` 位置
子句，MySQL 8 可用 INSTANT DDL 完成；`session_workdirs` 只按主键访问，不新建索引（该表随后并入 `sessions`，
并在执行会话升级脚本时删除，见下节）。SQLite 由 AutoMigrate
在启动时补齐列与表；用更新后的 `sql/init.sql` 全新安装的实例已包含它们，不得执行该脚本。旧二进制忽略
新列与新表（滚动升级与回滚时结构可保留），但升级窗口内仍须遵循先执行 SQL 脚本再升级二进制的顺序。

新二进制启动时若 `settings.agent_workdir_rules` 仍为空串（尚未初始化），规则引擎会在启动阶段执行一次性
CAS 种子写入：写入 3 条默认工作目录规则（`codex`、`kilo-code`、`dsh`）。管理员显式保存 `[]` 后重启不会
重新写入种子；列中已有值时原样沿用（不从其他列迁移）。工作目录只写入用量行与会话表并在 `/my` 个人看板
聚合，历史用量行不回填（`work_dir` 为空，聚合时归「未知工作目录」）。

### 会话识别 schema 升级（仅 MySQL）

会话与父会话识别为 `settings` 新增 `session_identify_rules` 列（`TEXT NOT NULL DEFAULT ('')`），并新建
`sessions` 表（会话实体，同时承接原 `session_workdirs` 数据）。**请在按上文执行
`sql/20261230-agent-workdir.sql` 之后、启动新二进制之前执行 `sql/20261230-session-identify.sql`**：

```bash
mysql -u... -p dbname < sql/20261230-session-identify.sql # settings.session_identify_rules 列 + sessions 表（迁移旧会话后删除 session_workdirs）
```

脚本做三件事：

1. `ALTER TABLE settings ADD COLUMN session_identify_rules ...`（不可重复执行，第二次会以 `Duplicate column name` 失败）；
2. `CREATE TABLE IF NOT EXISTS sessions`（与 `sql/init.sql` 一致，含 `parent_session_id` 及归属/末次活动索引）；
3. 把旧 `session_workdirs` 已保存的工作目录与 `llm_usage_logs` 中已有 `session_key` 的历史会话合并写入
   `sessions`，随后 `DROP TABLE IF EXISTS session_workdirs`。历史会话可回填归属快照、会话标识与首末活动
   时间，工作目录仅保留旧 `session_workdirs` 中已有的值，无法追溯父会话标识（`parent_session_id` 保持为空）；
   `llm_usage_logs` 自身不回填。

旧二进制仍会访问旧 `session_workdirs` 表，脚本删除该表后旧实例的工作目录读写会失败并记录日志（不阻断
数据面请求），因此请在一次升级窗口内完成脚本与新二进制切换，不要长期保留混跑实例。SQLite 由启动时
AutoMigrate 建 `sessions` 表，`store.BackfillSessions` 在启动时执行同样的数据迁移（幂等，失败仅告警、
下次启动重试）；用更新后的 `sql/init.sql` 全新安装的实例已包含全部结构，不得执行本脚本。新二进制启动时
若 `settings.session_identify_rules` 仍为空串，会写入默认会话识别规则种子（与 Agent 识别规则相同的
一次性 CAS 种子语义）；显式保存 `[]` 后重启不会重新写入。若 `session_identify_rules` 已存且与旧 41 条
默认种子等价，启动时自动替换为新 17 条默认；管理员自定义规则或显式 `[]` 不变。
