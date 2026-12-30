# MCP 网关

MCP 网关**始终启用**（不是插件链）。没有登记任何上游 MCP 服务器时，MCP 路由照常注册，
只是列表为空、调用不具备可用的上游服务器。它把管理面登记的上游 MCP
服务器聚合成一个下游 MCP 端点：用同一把数据面密钥（`sk-ag-…`）鉴权，按密钥授权服务器与工具，
给工具名加服务器前缀，逐请求复核会话归属，并把工具调用元数据写入审计表。它不需要额外服务；
MySQL 存量实例的建表/升级说明见「接入步骤」。

本文是能力说明、客户端接入示例与鉴权/授权语义的事实源。HTTP 契约（端点、字段、错误码）
见 [API.zh-CN.md](API.zh-CN.md) §3.13 与 §5、[openapi.yaml](openapi.yaml)；部署与配置见
[deploy.zh-CN.md](deploy.zh-CN.md)；管理台页面见 [WEBUI.zh-CN.md](WEBUI.zh-CN.md)。
英文镜像见 [mcp.md](mcp.md)、[API.md](API.md) 与 [deploy.md](deploy.md)。

## 核心配置

| Flag | 环境变量 | 默认值 | 说明 |
|------|----------|--------|------|
| `-mcp-call-retention-days` | `AIGATE_MCP_CALL_RETENTION_DAYS` | `30` | `mcp_tool_calls` 保留天数（`0` = 永久保留）；须 >= 0 且 <= 36500。 |
| `-mcp-openapi-manifest` | `AIGATE_MCP_OPENAPI_MANIFEST` | （空） | 启动期读一次的本地清单文件，收敛 `source=manifest` 的 `openapi` 型服务器（审计 actor=`system/startup`）；为空不做启动同步。条目 `enabled` 省略即 `false`（fail-closed），需显式写 `enabled: true`。 |
| `-mcp-openapi-spec-root` | `AIGATE_MCP_OPENAPI_SPEC_ROOT` | （空） | 本地 `spec_path` 的受信绝对根目录（须存在、非符号链接、非 `/`、非 world-writable）；为空时本地规格一律拒绝，只接受 `http(s)://` 形式。 |

优先级为 flag > 环境变量 > YAML 配置文件 > 默认值。完整配置表见 [deploy.zh-CN.md](deploy.zh-CN.md)。
清单与 spec root 视为受信配置：**能写清单 = 能决定出站目标与凭据绑定**（`base_url` 决定调用目标，
`auth_mode` / `credential_id` 决定凭据注入），请按密钥文件同等权限管控。`http(s)` 形式的
`spec_path` 与 `base_url` 都走 SSRF 策略；本机回环也属于私网，默认 fail-closed，只有显式
`-allow-private-upstreams=true`（或 `-dev`）才放行，不提供按服务器的私网后门。该开关是
**进程级**的：为某一台本机 OpenAPI 服务打开它，会同时放大 webhook 投递、SMTP 与模型上游等
全部出站面，永久拒绝集保持不变。
上游单次调用超时按服务器配 `timeout_seconds`（默认 60），只作用于单次 RPC 的 context，
不设 `http.Client.Timeout`：SSE 是长连接，client 级超时会周期性掐断会话。
工具目录默认缓存 60 秒（上游声明更短 TTL 提示时取更短者），目录并发上限 16，单次 `tools/list` 工具总数上限 2000
（超限截断并在 `_meta["aigate/truncated"]` 标记）。

## 接入步骤

1. **建表**：全新安装只导入 `sql/init.sql` 即可（已含全部表与索引）；SQLite 由启动时 AutoMigrate
   补齐。0.3.0 不支持从 0.2.x 就地升级——按 `sql/init.sql` 重建。schema 早于当前版本的 MySQL
   存量实例（0.3.0/0.4.0）执行 `CHANGELOG.md`（0.4.0 → Breaking 与 0.4.0 → Database migration）
   及 [deploy.zh-CN.md](deploy.zh-CN.md)「其它 0.4.0 schema 升级脚本（仅 MySQL）」列出的 0.4.0
   增量脚本；MCP 相关的是 `sql/20261226-mcp-summary.sql`：为 `mcp_servers` 增加最近探测缓存五列、
   为 `mcp_tool_calls` 增加 `(mcp_server_id, created_at)` 索引。该脚本**非幂等**——重复执行会因
   列或索引已存在而报错；用更新后的 `sql/init.sql` 全新安装的实例不得执行。
   `sql/20261214-mcp-gateway.sql` 是 0.3.0 之前（0.1.0 → 0.2.0）的历史脚本：它只含
   `CREATE TABLE IF NOT EXISTS`，**可以重复执行**，但不得对 0.3.0 及之后的 schema 执行。
   OpenAPI 型对应的增量脚本是 `sql/20261228-mcp-openapi.sql`（**仅 MySQL**）：为 `mcp_servers`
   增加 `spec_path` / `base_url` / `source` 三列（位于 `transport` 与 `url` 之间）；同样**非幂等**，
   只适用于缺列的存量 MySQL 实例，用更新后的 `sql/init.sql` 全新安装的实例不得执行，SQLite 由
   启动时 AutoMigrate 补齐，不存在 SQLite 增量脚本。
2. **核对路由**：网关启动后 `GET /mcp/enabled` 免鉴权返回 `{"enabled": true}`，只回布尔开关、
   不含目录或授权信息。
3. **登记上游服务器**：`POST /admin/mcp/servers`，必要时先建凭据再用
   `auth_mode=credential` 或 `auth_mode=bearer`。可用 `POST /admin/mcp/servers/test` 在未保存前探测连通性，
   或 `POST /admin/mcp/servers/{id}/test` 探测已保存服务器——**只有已保存服务器的探测**会写入或更新
   最近探测健康缓存（尽力而为；未保存表单探测不写缓存）；`GET /admin/mcp/servers/{id}/summary?start=…&end=…`
   返回该健康状态、区间调用汇总与当前密钥授权，连接字段（`transport` / `url` / `auth_mode` /
   `credential_id` / `custom_headers` / `timeout_seconds`）变化会清空缓存；
   `GET /admin/mcp/servers/{id}/tools` 看完整工具目录（含被过滤掉的，逐项按服务器级白/黑名单标 `allowed`）。
   写操作会立刻重载注册表并失效目录缓存；注册表还会在每 30 秒从数据库收敛一次（内容未变化时不重建快照）。
   `transport=openapi` 的服务器由清单同步注册：启动期 `-mcp-openapi-manifest` 自动同步，管理面
   `POST /admin/mcp/servers/import-openapi` 只收 JSON `{"sources":[...]}`（不接受 `path`），两者
   都按 `name` 收敛 `source=manifest` 行。WebUI 首期不提供录入控件，但管理面 API 仍可手动登记
   （`POST/PUT /admin/mcp/servers` 接受 `transport=openapi`，建 `source=manual` 行）；WebUI 首期
   只读展示 `spec_path` / `base_url` / `source` 与
   按组工具预览。此时 `GET /admin/mcp/servers/{id}/tools` 返回组工具、组内 operation 清单（逐项
   `allowed`）与 `skipped_operations`，不触发网络 I/O。
4. **给密钥授权**：`PUT /admin/keys/{id}` 的 `mcp_servers` 是**全量替换**字段，形如
   `[{"server_id": 1, "allowed_tools": ["echo"]}]`；`allowed_tools` 为 `[]` 表示该服务器
   全部工具（仍受服务器级白/黑名单约束）。省略该字段表示不改动。管理面 `POST /admin/keys`
   **不接受**该字段；用户面 `POST|PUT /api/user/keys` 接受，但只能选「该用户名下已有密钥
   已授予的服务器与工具并集」，超出即 403，防止普通用户自授任意 MCP 服务器。只有系统
   `admin` 能在 `PUT /admin/keys/{id}` 上设置 `mcp_servers`；`group_admin` 会被拒绝并返回
   `403 group_admin cannot update mcp_servers or agents`。
5. **客户端接入**：见下文「客户端接入示例」。

> **重启后管理员需重新授权**：启动期首次以 `actor=system/startup` 同步清单时，停机窗口内 spec
> 可能已变化且无旧快照可比对，网关会单事务删除所有 `source=manifest` 行的旧密钥授权（fail-closed）。
> 同步不会自动创建授权，**网关重启后管理员须经既有 `PUT /admin/keys/{id}` 重新授权**。清单中消失的
> 条目只置 `enabled=false`（保留审计行，不删除），管理员手建的 `source=manual` 行永不覆盖。

三张表：`mcp_servers`（注册表）、`api_key_mcp_servers`（密钥级授权）、
`mcp_tool_calls`（工具调用审计）。删除服务器会同事务清掉引用它的授权行；删除仍被 MCP
服务器引用的凭据会返回 409
`credential is referenced by %d mcp server(s); detach them before deleting`。

## 端点

| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/mcp` | 聚合端点，Streamable HTTP JSON-RPC |
| GET | `/mcp` | 聚合端点的 SSE 流 |
| DELETE | `/mcp` | 结束会话 |
| GET | `/mcp/enabled` | 免鉴权开关探测，只回 `{"enabled": true}` |
| POST / GET / DELETE | `/mcp/{name}` | 单服务器端点，只暴露这一台 |
| GET | `/mcp/sse` | 旧版 SSE：建流 |
| POST | `/mcp/sse` | 旧版 SSE：消息回传（带 `?sessionid=`） |

`/mcp/enabled`、`/mcp/sse` 是字面量路由，比 `/mcp/{name}` 优先；`/mcp/a/b` 为 404。
`/mcp/sse/messages` **不注册**：旧版 SSE 的 `endpoint` 事件给出带 `?sessionid=` 的回传
URL，客户端按该 URL POST 即可。聚合端点可用 `?servers=a,b` 或 `x-mcp-servers: a,b`
（查询参数优先）**收窄**本次范围，名字按 `name` 或 `alias` 匹配，绝不能扩大授权集合。
该收窄在**每个**走 `sk-ag-` 鉴权的 Streamable HTTP 请求上逐次重算（含带会话 id 的
GET/DELETE）。旧版 `/mcp/sse` 不同：服务器范围在 `GET /mcp/sse` 建流时确定（SDK 的
handler ctx 派生自该 GET），之后每个请求只把该冻结集合与密钥当前授权求交（只收窄不扩大），
密钥级 `allowed_tools` 每请求重读。`/mcp/sse` 的消息回传 POST **不支持** `?servers=` /
`x-mcp-servers` 收窄参数；单服务器端点 `/mcp/{name}` 不做收窄。

## 内置服务器（builtin）

网关自身的 OpenAPI（`docs/openapi.yaml`：150 条 path / 211 个操作）以 `source=builtin` 的内置服务器
`aigate` 经 MCP 暴露。它仍是一行 `mcp_servers`，但形状由服务端固定维护：

- **身份与形状**：`name=aigate`、`prefix=aigate`、`source=builtin`、`transport=openapi`、
  `spec_path=builtin:aigate-openapi`、`base_url` 为空、`auth_mode=none`、`credential_id=0`、
  `custom_headers={}`、`tool_allowlist=[]`、`tool_denylist=[]`（默认全部 211 个操作启用）、
  `timeout_seconds=60`、`enabled=true`。`source` 只读，管理面 API 不能创建内置行。
- **启动期 ensure**：每次启动幂等登记（缺则补；已有内置行不改动，保留管理员已配置的白名单与启停状态）。
  名称 `aigate` 已被非内置行占用，或 `aigate` 已被其它行的名称/别名/前缀占用时，只写结构化告警并跳过：
  不改写既有行、不创建第二行、不阻断启动。写库失败同样告警并继续启动，下次启动重试。
- **内嵌规格哨兵**：规格来自二进制内嵌快照（与 `docs/openapi.yaml` 字节一致），不依赖
  `-mcp-openapi-spec-root`、`-allow-private-upstreams` 或磁盘文件。`builtin:` 前缀的 `spec_path`
  只保留给 `source=builtin` 行：非内置行（创建/更新/清单同步）写哨兵报
  `400 spec path with "builtin:" prefix is reserved for built-in mcp servers`，清单条目按
  `spec_invalid` 跳过。启动时为全部内置行（无论启停）装入规格快照，停用状态下重启后再启用仍有目录可用；
  解析失败只告警并留空快照（fail-closed）。
- **进程内执行与身份**：调用不发起任何网络请求，也不保存或注入管理员 token、凭据或下游请求头；
  请求直接交给本进程根 HTTP handler 执行。身份经 context 传递为**当前 MCP 调用方的 API 密钥与密钥
  所有者用户**：`/admin/*` 仍按所有者用户的角色裁决（非管理员密钥得到与 HTTP 相同的 `403`），
  `/v1/*` 等仍按同一把密钥的配额、模型绑定与授权语义。响应头（含 `Set-Cookie`）不进入工具结果；
  外层请求日志/回调/metrics 中间件不重复记录这次内部调用。
- **不存凭据、不自动授权**：内置行没有任何凭据；种子不创建密钥也不创建授权。管理员仍须经既有
  `PUT /admin/keys/{id}` 给密钥授权该服务器（`allowed_tools: []` 表示该服务器全部工具，仍受服务器级
  白/黑名单约束）；未授权的密钥在 `tools/list` 看不到，调用被拒。**谨慎授权**：密钥一旦获授权，其调用
  即以密钥所有者身份执行内置服务器暴露的全部操作（所有者是管理员时包括管理操作，以及令牌轮换等），
  请谨慎控制授权范围与方法白名单。
- **默认全开与 `:disabled`**：默认 `tool_allowlist=[]`、`tool_denylist=[]` 放行全部 211 个操作；白名单
  沿用既有 `<组>` / `<组>:<operation>` 语义。`:disabled` 是保留白名单条目（组名与 operation 标识都不含
  冒号），`tool_allowlist=[":disabled"]` 无法匹配任何组/操作，因此把全部操作（包括未来新增组）保持停用。
  WebUI 全选发送 `([],[])`、全不选发送 `([":disabled"],[])`、部分选择发送按升序的启用条目列表。
- **不可删除与只读字段**：`DELETE /admin/mcp/servers/{id}` 对内置行返回
  `400 built-in MCP server cannot be deleted`，不删行、不清密钥授权、不写删除审计。`PUT` 只接受
  `tool_allowlist`、`tool_denylist`、`enabled`；请求中出现任何其它受支持的输入字段（即使值与现值相同、
  或与允许字段混传）整体返回 `400 built-in MCP server fields are read-only`；未识别的 JSON 属性与
  显式 `null` 按 API 其它接口的约定忽略；空请求返回当前行。内置 `PUT` 不重读
  规格、不比对 spec hash、不重绑或撤销密钥授权，即使启动快照加载失败，改白名单或启停也不撤销授权。
- **SSE-only 与 Cookie 登录操作**：按设计全部 211 个操作默认启用，不默认剔除 SSE-only 端点
  （`GET /mcp`、`GET /mcp/sse`、`GET /mcp/{name}`、`GET /admin/assistant/sessions/{id}/stream`）与
  Cookie 登录操作（`POST /api/auth/login`、`POST /api/auth/logout`）；这些操作经 MCP 调用没有实际效果，
  管理员可经白名单关闭。进程内 handler 返回 `Content-Type: text/event-stream` 时，立即取消内层
  context 并以固定工具错误 `streaming responses are not supported` 结束（`is_error=true`、
  `error_kind=upstream_error`），不等待 `timeout_seconds`。
- **本机手工行迁移**：`source=manual` 的 `aigate` 行不会被覆盖，启动只告警。此类实例需手工删除
  `aigate` 行及其密钥授权（以及此前为该手工服务器建的管理员凭据），重启后由内置种子生成
  `source=builtin` 行并加载快照，再经 `PUT /admin/keys/{id}` 重新授权原密钥。内置服务器不再需要
  仅为回环自调用准备 `-mcp-openapi-spec-root` 或 `-allow-private-upstreams`。
- **WebUI**：列表来源列显示本地化「内置」，删除按钮禁用且不显示「测试」；编辑弹窗自动拉取
  `/admin/mcp/servers/{id}/tools`，按组列出方法并用勾选控制启停白名单，其余配置只读，保存只提交
  `tool_allowlist` / `tool_denylist`。

## 鉴权与授权语义

- 每个 MCP HTTP 请求（含带 session id 的 GET/POST/DELETE）都重新鉴权一次。取 token 时
  `x-api-key` 优先、回落 `Authorization: Bearer`，两者都是 `sk-ag-…` 数据面密钥；不接受
  查询串里的 token。密钥哈希查库、`enabled` 与过期判定同数据面口径（属主用户缺失或禁用的
  密钥按不存在处理，过期同样发出一次 `key.expired` 事件）。缺失为 `401 missing API key`，
  不存在/禁用/过期以及属主用户禁用或缺失的密钥统一为 `401 invalid API key`，不区分具体原因。
- 准入后按 `api_key_mcp_servers` 算本次可访问的服务器集合；停用/删除的服务器不在注册表内，
  不会被凭空造出来。单服务器端点还要求 `name` 在授权集合内，否则
  `403 MCP server is not available to this key`。Streamable HTTP 的范围逐请求现算，经内部头
  交给中间件；SDK handler ctx 派生自建连请求，只承载收窄回落值。旧版 SSE 是例外：建流 GET 的
  服务器范围放进该 GET 的 ctx（SDK handler ctx 由此派生），之后逐请求只与当前授权求交；
  工具级授权仍每请求重读，`?servers=` / `x-mcp-servers` 不作用于 SSE POST。
- 三层工具收窄依次生效：服务器级 `tool_denylist`（优先）→ 服务器级 `tool_allowlist` →
  密钥级 `allowed_tools`。任何一层都不能被下层绕过；`tools/list` 只列最终可见的工具，
  `tools/call` 传未授权工具名返回 JSON-RPC `-32602`。
- 上游凭据由 `auth_mode` 注入：`none` 不注入；`credential` 引用凭据保险柜里的凭据，
  按凭据项的 `key` 注入请求头；`bearer` 同样引用凭据保险柜，但取首条 header 位置的非空
  密钥值发 `Authorization: Bearer <值>`（已带 `Bearer ` 前缀则原样使用，不依赖凭据项的
  `key` 名）。凭据按调用实时解析（停用后调用返回 `-32603` 且不回落到其它凭据）。上游返回
  HTTP 401/403 时，探测归为 `unauthorized`，工具调用返回 `-32603 upstream rejected credential`，
  审计连接期错误记 `upstream_error`。`custom_headers` 只接受
  字符串 value，禁止设置 `Authorization` / `x-api-key`；跨主机重定向会剥掉凭据头，
  出站链路沿用 [deploy.zh-CN.md](deploy.zh-CN.md) 的 SSRF 策略（云元数据地址等永久拒绝集
  在任何配置下都拦截）。
- 响应、WebUI 页面与审计表都不出现上游凭据明文；管理面服务器对象只回 `credential_id`。

**会话绑定。** 建连时把会话 id 绑定到那把密钥，逐请求复核：旧版 SSE 用另一把密钥向同一
`sessionid` POST 返回 401；Streamable HTTP 带别人的 `Mcp-Session-Id` 返回
`403 session does not belong to this key`。两种传输都不允许复用别人的工具范围。
会话绑定在 30 分钟无已鉴权请求后过期；绑定表上限 4096 条（超出时优先淘汰最早过期的条目）。

## 工具命名与目录

工具名 = `{prefix}-{tool}`，`prefix` 取服务器 `alias`（空则 `name`），写入时算出并唯一；
`name` / `alias` 必须匹配 `^[A-Za-z0-9][A-Za-z0-9_.]{0,63}$`（`-` 是分隔符，不允许），
且不得是路由保留字 `enabled` / `sse` / `toolsets`。反解工具名按已知前缀最长匹配，
不按第一个 `-` 切。目录拉取会跟随上游 `tools/list` 分页，默认缓存 60 秒（上游 TTL 提示更短时取更短者）；单台服务器失败
不影响聚合端点其它服务器，全部失败才返回 `-32603`。

## 审计与保留期

每次完成的 `tools/call` 写一行 `mcp_tool_calls`（上下文在完成前被取消的调用不写行，例如
`notifications/cancelled`）：32 位十六进制 `request_id`（同时是
`X-AIGate-Request-Id` 响应头）、`session_id`（Streamable HTTP 取 `Mcp-Session-Id`，旧版 SSE
调用为空）、密钥/用户/分组 id、服务器、上游原始工具名与
带前缀工具名、请求/响应字节数、`is_error`、`error_kind`、`latency_ms`；`cost_nanos` 列已由 0.3.0 从旧微元列更名为纳元（当前无读写方，仅预留）。**不记调用正文、
不记凭据明文**。`error_kind` 是封闭枚举：`""`、`upstream_timeout`、`upstream_unreachable`、
`upstream_error`、`invalid_arguments`、`tool_not_found`、`forbidden`。写入是异步有界队列，
满即丢弃计数、绝不阻塞请求；网关启动时清理一次、此后每小时按
`-mcp-call-retention-days` 清理过期行。请求日志插件（`-request-log`）在 M1 **不覆盖**
MCP 路径，见 [request-log.zh-CN.md](request-log.zh-CN.md)。

## 客户端接入示例

示例里的 `<SK_TOKEN>`、`<ADMIN_TOKEN>`、`<AIGATE_PUBLIC_HOST>` 都是占位符；不要提交真实
token 或内部端点。`http://127.0.0.1:8080` 只是本地默认监听地址。

### Claude Code

```bash
claude mcp add --transport http aigate http://127.0.0.1:8080/mcp \
  --header "x-api-key: <SK_TOKEN>"
```

或在 `~/.claude.json` 里配置：

```json
{
  "mcpServers": {
    "aigate": {
      "type": "http",
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {"x-api-key": "<SK_TOKEN>"}
    }
  }
}
```

只连某一台服务器时用 `http://127.0.0.1:8080/mcp/<name>`；客户端只支持旧版 SSE
时用 `http://127.0.0.1:8080/mcp/sse`。

### Cursor

项目级 `.cursor/mcp.json`：

```json
{
  "mcpServers": {
    "aigate": {
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {"x-api-key": "<SK_TOKEN>"}
    }
  }
}
```

不支持 `x-api-key` 的客户端可改用 `Authorization: Bearer <SK_TOKEN>`；两者等价，
`x-api-key` 优先。可在 URL 上加 `?servers=<name1>,<name2>` 主动收窄可见工具范围。

### OpenAI SDK（远程 MCP 工具）

```python
from openai import OpenAI

client = OpenAI()
resp = client.responses.create(
    model="<MODEL_ID>",
    input="Use the registered tools to answer the question.",
    tools=[{
        "type": "mcp",
        "server_label": "aigate",
        "server_url": "https://<AIGATE_PUBLIC_HOST>/mcp",
        "headers": {"x-api-key": "<SK_TOKEN>"},
        "require_approval": "never",
    }],
)
print(resp.output_text)
```

注意：`server_url` 由 OpenAI 服务端发起调用，必须是它可访问的地址（本地回环地址不行，
且通常需要 HTTPS）；密钥经 `headers` 传给 AIGate，OpenAI 侧不会替你做 AIGate 的授权。
M1 没有内嵌桥接（`/v1/responses` 里的 `aigate_proxy` 工具循环属 M4），这里走的是标准
远程 MCP 工具。

### 管理面示例

```bash
# 登记一台上游服务器（先确认它已在凭据保险柜里有凭据）
curl -X POST http://127.0.0.1:8080/admin/mcp/servers \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"name":"github","alias":"gh","transport":"http",
       "url":"https://<UPSTREAM_HOST>/mcp","auth_mode":"credential",
       "credential_id":1,"timeout_seconds":60}'

# 给密钥 7 授权该服务器与 echo 工具（全量替换）
curl -X PUT http://127.0.0.1:8080/admin/keys/7 \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"mcp_servers":[{"server_id":1,"allowed_tools":["echo"]}]}'
```

`POST /admin/mcp/servers/test` 与 `POST /admin/mcp/servers/{id}/test` 对探测结果返回 200 + `ok`
响应（`{ok, latency_ms, server_name, server_version, tool_count, tools_preview,
error_kind, message}`），不回显原始上游错误链；只有请求格式错误或 id 非法（`400`）、已保存
服务器不存在（`404`）、凭据解析失败或已保存配置无法解析（`500 internal server error`）
使用统一错误响应。
上游返回 HTTP 401/403 时 `error_kind=unauthorized`、`message=upstream rejected credential`。

## 已知限制（后续里程碑）

- 目前支持 `auth_mode=none` / `credential` / `bearer`；上游 OAuth（含 RFC 9728 下游发现）、
  `passthrough` 属 M3，`/.well-known/oauth-protected-resource` 尚未注册。
- toolset、`/mcp-rest/*`、虚拟工具、按次计价与请求日志插件覆盖 MCP 路径属 M2；
  `/v1/responses` / `/v1/chat/completions` 的内嵌 `aigate_proxy` 工具循环与 MCP 调用护栏属 M4。
- 上游 SSE 重连/续传在 M1 关闭；`protocol_version` 由 SDK 协商，不由管理员配置。
- M1 每次 `tools/call` 与目录缓存 miss 都新建上游 client/session，无连接复用与空闲回收
  （§8.3 的上游会话池属 M2）；代价是每次调用多一次 `initialize` 与凭据读，M2 补会话池。
- stateful Streamable/SSE 下客户端直接 TCP 断连在 SDK handler 内不可观测（§8.9 step 7 的
  M1 waiver）：可能在单次 RPC 超时后留下一行虚假的 `upstream_timeout` 审计记录，
  M2 在重连/续传语义期评估。
