# API 参考

[English](API.md) | [简体中文](API.zh-CN.md)

Tencent Cloud AIGate 是自托管的 LLM API 网关。对外提供七个层面——数据面、自定义 API 透传入口、管理面、用户面、MCP 面、A2A 面，以及一个免鉴权的健康检查；同一个二进制内还内置了 `/ui/` 管理控制台。

下文所有示例使用基础地址 `http://127.0.0.1:8080`。

## 1. 概览

### 层面与认证方式

| 层面 | 路径前缀 | 认证方式 | 凭据 |
|------|----------|----------|------|
| 数据面 | `/v1/*`、`/v1beta/models*` | `Authorization: Bearer <token>`；`/v1/messages` 另接受 `x-api-key`；`/v1beta/models*` 另接受 `x-goog-api-key` | 数据面密钥（`sk-ag-…`） |
| 音频入口（语音合成 / 转写） | `/v1/audio/speech`、`/audio/speech`、`/v1/audio/transcriptions`、`/audio/transcriptions` | `Authorization: Bearer <token>` | 数据面密钥（`sk-ag-…`） |
| 自定义 API 透传 | `/custom/{name}`、`/custom/{name}/{rest...}`（任意 HTTP 方法） | `x-api-key`（优先）或 `Authorization: Bearer <token>` | 数据面密钥（`sk-ag-…`） |
| 实时入口（WebSocket） | `/v1/realtime`、`/realtime`、`/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent` | `Authorization: Bearer <token>`；OpenAI 入口另接受 `api-key` 头或 `openai-insecure-api-key.` 子协议，Gemini 入口另接受 `x-goog-api-key` | 数据面密钥（`sk-ag-…`） |
| 管理面 | `/admin/*` | `Authorization: Bearer <token>`；也接受 `aigate_session` Cookie（写操作需带 `X-CSRF-Token`） | `role=admin` 用户（全部路由）或 `role=group_admin` 用户（仅部门范围路由）的访问 token（`gk-…`） |
| 用户面 | `/api/user/*` | `Authorization: Bearer <token>`；也接受 `aigate_session` Cookie（写操作需带 `X-CSRF-Token`） | 任意启用用户的访问 token（`gk-…`） |
| 网页登录 | `/api/auth/*` | 登录无需鉴权；退出需会话 Cookie 与 `X-CSRF-Token` | 用户名或邮箱与密码；可选 OIDC 单点登录（在设置中配置） |
| MCP 面 | `/mcp/*` | `x-api-key`（优先）或 `Authorization: Bearer <token>` | 数据面密钥（`sk-ag-…`） |
| A2A 面 | `/a2a/*` | `x-api-key`（优先）或 `Authorization: Bearer <token>` | 数据面密钥（`sk-ag-…`） |
| 健康检查 | `/healthz` | 无 | — |
| 构建信息 | `/version` | 无 | — |
| Prometheus 指标 | `/metrics` | 默认 `Authorization: Bearer <token>`；`-metrics-public=true` 时为无 | `role=admin` 用户的访问 token（`gk-…`） |

`Authorization` 头的值必须以 `Bearer ` 开头（管理面对 scheme 大小写不敏感；数据面要求精确的 `Bearer ` 前缀）。token 两端的空白会被去除。除上述列出的请求头外，不接受来自查询串的 token（所有入口均不支持 `?key=` 查询参数传密钥）。`/v1/messages`、MCP 面、A2A 面与自定义 API 透传入口上若同时携带 `x-api-key` 与 `Authorization`，以 `x-api-key` 为准；`/v1beta/models*` 上若同时携带 `x-goog-api-key` 与 `Authorization`，以 `x-goog-api-key` 为准；实时 WebSocket 入口（见 §2）另接受 `api-key` / `x-goog-api-key` 头与 OpenAI 密钥子协议。

用户面上，`user`、`group_admin` 与 `project_admin` 角色 token 被强制作用于本人数据；`admin` 角色 token 可用 `?user_id=` 指定其他用户。只读配额 / 用量视图（`GET /api/user/quota`、`GET /api/user/usage/summary` 以及 `dashboard`、`logs`、`by-model`）是例外：`group_admin` 可用 `?user_id=` 指定其绑定分组子树内（用户或项目所属分组）的 `role=user` 普通用户或 `type=project` 项目，范围外返回 404、非法 ID 返回 400；`/api/user/keys` 等密钥接口口径不变。`project_admin` token 还可通过 `?project_id=` 选择其已绑定的项目（见 §4.9）。

控制面路由（`/admin/*` 与 `/api/user/*`）同时接受 `POST /api/auth/login` 下发的 HttpOnly Cookie
`aigate_session`。请求同时携带 `Authorization` 头时只按 Bearer 认证，绝不回落 Cookie。Cookie 认证下的
`POST`/`PUT`/`PATCH`/`DELETE` 请求须在 `X-CSRF-Token` 头携带会话绑定的 token，缺失或不匹配返回
`403 invalid csrf token`。数据面、MCP 与 A2A 路由不接受该 Cookie。会话 24 小时过期；禁用或删除用户、
重置其密码会使已有会话失效（用户自助改密保留发起改密的那个会话）。

### 错误响应格式

除 Responses 端点外，各平面的错误响应形状一致，`code` 等于 HTTP 状态码：

```json
{
  "error": {
    "message": "invalid API key",
    "type": "error",
    "code": 401
  }
}
```

数据面的 Responses 端点（`/v1/responses` 及其三个生命周期端点）使用官方 OpenAI Error
结构：`message` 与 `type` 为字符串，`param` 与 `code` 恒存在且为 `string | null`
（不会输出数字状态码）。网关自身产生的错误按状态码回退 `type`（401 为
`authentication_error`、403 为 `permission_error`、429 为 `rate_limit_error`、5xx 为
`server_error`，其余为 `invalid_request_error`）；`param` / `code` 缺省为 `null`
（护栏错误保留自己的 `type` 与扩展元数据）：

```json
{
  "error": {
    "message": "invalid input",
    "type": "invalid_request_error",
    "param": null,
    "code": null
  }
}
```

`/v1/messages` 使用 Anthropic 错误信封（见该端点）。`/v1beta/models` 与 `/v1beta/models/{model}`（Gemini 下游入口）统一使用 Gemini 官方错误信封
`{"error":{"code":<HTTP 状态码>,"message":"…","status":"<STATUS>"}}`（见下文 Gemini 端点）。

错误体可选的还会在 `error` 内必填键之外带补充键：`/v1/responses` 的护栏拒绝额外给出
`guardrail_name`、`guardrail_kind`、`stage`、`categories`；配额拒绝额外给出 `unit`
（`token` 或 `cost`），金额口径再给出 `currency` —— 见 §3.10。Gemini 入口的错误对象恒为 `code` / `message` / `status` 三个键，不附加这些补充键（护栏详情经 `X-AIGate-Guardrails` 等响应头给出）。

### 管理员 token 引导

启动时网关确保至少存在一个 `role=admin` 用户：

| 情形 | 行为 |
|------|------|
| 已存在任一管理员 | 不创建任何用户。若指定了 `-init-admin-token`，该参数被忽略并输出一条日志。 |
| 无管理员，且指定 `-init-admin-token <TOKEN>` | 以该 token 创建用户 `admin`。 |
| 无管理员，且未指定 token | 自动生成一个 token，并**向 stdout 打印一次**：`initial admin token (shown once): gk-…` |

### token 与密钥安全语义

| 规则 | 说明 |
|------|------|
| 存储 | 明文永不落库：用户访问 token 只持久化 SHA-256 哈希；数据面密钥另保留展示前缀。 |
| 一次性展示 | 用户访问 token 仅由 `POST /api/user/token` 返回一次；数据面密钥仅在创建与 rotate 时返回一次。任何列表/详情接口都不会回显。 |
| 上游凭据 | 只存于 `credentials.secrets_json`，`ai_model.credential_id`（上游行，`model_type='up'`）引用它；明文在任何响应中都不出现（见 §3.2）。模型行本身不带密钥。 |
| 凭据密钥 | 凭据中的密钥值在每次读取时都以掩码返回（见 §3.2），明文绝不回显。 |
| webhook secret | webhook 的 secret 只写不读回：读侧恒返回掩码（见 §3.8）。 |
| rotate | `POST /api/user/token` 替换用户访问 token 的哈希；密钥 rotate 替换密钥哈希与展示前缀。旧凭据立即失效。 |
| 回显控制 | 除创建/重新生成响应外，`token` 字段经 `omitempty` 省略。 |

### 请求体限制

- 数据面（`/v1/*` 与 `/v1beta/models*`）请求体默认上限为 **200 MiB**，可用 `-max-request-body-mb`（`AIGATE_MAX_REQUEST_BODY_MB`，1–1024）调整；管理面与用户面仍为 1 MiB。超限**直接拒绝、不做截断**：数据面返回 `413`，管理面与用户面返回 `400`，文案均为 `request body too large`。
- 写接口要求 JSON 对象请求体；空请求体返回 `400`：数据面文案为 `invalid json body`，管理面与用户面附带解析器原因（如 `invalid json body: EOF`）。
- MCP 面（`/mcp*`）单独由 MCP SDK 限 **8 MiB**（`MaxRequestBodyBytes`），不受 `httpx` 的 1 MiB 约束；`tools/call` 的 arguments 可能是大段文本。
- A2A 面（`POST /a2a/{name}`）单独将 JSON-RPC 请求体限为 **8 MiB**。
- 自定义 API 透传入口（`/custom/{name}`、`/custom/{name}/{rest...}`）不读取、不缓冲请求体，按流式直接转发上游，因此**不套用** `-max-request-body-mb` 上限。
- DeepSeek Tools API 代理（`/v1/tools/search`、`/v1/tools/fetch` 及 `/{provider}` 前缀镜像）同样不读取、不缓冲请求体，按流式直接转发上游，因此**不套用** `-max-request-body-mb` 上限。

## 2. 数据面

### POST /v1/chat/completions

把 OpenAI 风格的对话补全请求转发给密钥绑定命中的上游模型。流式与非流式均支持。转发协议
按入口从上游模型的 `protocol_types` 中选择：包含 `openai-completions` 时直接透传，否则按
`openai-responses` > `anthropic-messages` > `openai-completions` 选择一个目标协议并转换
（例如 `anthropic-messages` 上游会与 Anthropic Messages API 互相转换）。

**认证：** `Authorization: Bearer sk-ag-…`

**请求字段**

请求体是一个 OpenAI Chat Completions 对象。网关只读取并改写下列字段，其余字段原样转发。

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `model` | string | **是** | 目标模型。必须非空，且解析到该密钥绑定的下游服务模型（`model_type='down'` 行的 `ai_model.name_key` 或全局别名）（见解析规则）。 |
| `stream` | bool | 否 | 为 `true` 时走 SSE 流式。 |
| `max_tokens` | integer | 否 | 当密钥 `max_tokens` 上限 `> 0` 时被截断至该上限。 |
| `max_completion_tokens` | integer | 否 | 同样受上限截断。 |
| 其他任意字段 | — | 否 | 原样转发。 |

**网关改写（转发前）**

| 改写 | 规则 |
|------|------|
| 模型名替换 | body 中的 `model` 被替换为解析命中的上游 `model_id`（保留原始大小写）。客户端原值绝不原样转发。 |
| `max_tokens` 上限 | 仅在密钥 `max_tokens > 0` 时生效。若存在 `max_tokens` 与 `max_completion_tokens` 则一并封顶；若**两者都不存在**，则按上限注入 `max_tokens`。上限 `<= 0` 时 body 不做改动。模型级 `max_output_tokens` 是能力声明，从不压制请求。 |
| 参数归一化 | 对 OpenAI 类型上游，GPT-5+ 与 o 系列模型使用 `max_completion_tokens` 而非 `max_tokens`（其余模型相反）。 |
| 流式 | `stream: true` 时，OpenAI 类型上游还会收到 `stream: true` 与 `stream_options.include_usage: true`。 |
| 自定义请求头 | 见下文「自定义请求头透传」。 |

**模型解析规则**

请求给出的是**下游服务模型**名（`model_type='down'` 的 `ai_model` 行），不是上游行。解析先按下游名的
`name_key`（`name` 小写、去空白、`/` `:` 归一为 `-`）精确匹配；未命中时再按同一归一化口径匹配
某条未软删下游模型的全局别名（`aliases`，见 §3.11）。大小写与 `/`/`:`/`-` 差异都被归一吸收，
规范名优先，命中别名与直接使用规范名完全等价，**没有** `provider/model_id` 前缀消歧。

| 客户端 `model` | 结果 |
|----------------|------|
| 缺失或空串 | `400 model is required`。没有默认（primary）模型。 |
| 命中一个**已绑定**且启用的下游服务模型，且其候选集非空 | 由该下游名的路由策略（`routing_strategy` / `routing_strategy_args`）选出候选上游并转发。实际选中的上游见 `X-AIGate-Routed-Model`。 |
| 没有该 `name_key` 或归一化别名的下游服务模型（未知或已停用） | `400 unknown model`。 |
| 下游名存在，但该密钥未绑定它 | `400 model not allowed for this key`。 |
| 已绑定，但候选集为空（全部上游停用/不可用） | `400 no available upstream model for this model`。 |

密钥绑定之后还有白名单校验：目标服务模型必须属于该密钥的有效成员白名单，即密钥属主的
`users.allowed_model_ids` 与有效分组白名单（沿活跃祖先链从根到叶取
`user_groups.allowed_model_ids_cap` ∩ `user_groups.allowed_model_ids`）的交集。任一层为空
表示不限制；所有层都为空时允许全部启用的服务模型。属主与分组取自密钥的
`api_keys.user_id` 与 `api_keys.group_id` 快照。白名单外的模型同样返回
`400 model not allowed for this key`；`GET /v1/models` 也会省略白名单外的模型。

下游服务模型从 `ai_model_targets` 关联边取**候选集**：取该下游名的全部启用候选边；由下游名的 `routing_strategy` /
`routing_strategy_args` 选出候选（内置策略：`decision`、`llm`、`keyword`、`simple-shuffle`、
`least-busy`、`latency-based`、`usage-based`、`cost-based`，见 §3.11）。并列与策略出错时按
`(priority, upstream_id)` 排序取首个候选。优先级只是排序提示，不是硬性分组，
多个上游可以同优先级。候选集同时就是 fallback 链：上游重试用尽失败且选中上游的
`compat_options.fallback` 为 `on` 时，按 `(priority, upstream_id)` 尝试下一个候选；递归链上则先按最深一层的其余候选顺延，再逐层向外。

一条候选边可以指向 `up` 行（直接转发目标），**也可以指向另一条 `down` 行**（递归路由）：该
`down` 候选按它自己的路由策略与候选边再解析一次；所有入口族（chat / decision / embedding / image / rerank）都允许 down 候选，仅叶子 `up` 行按入口协议族过滤。递归口径：当前路径上重复出现某个 router 时
返回 `400 routing loop detected`；相对请求的下游名嵌套**超过 4 层**（more than 4 nested
levels）时返回 `400 routing depth limit exceeded`。递归跳转同样使用该 `down` 候选的全部启用候选边；
密钥仍必须绑定**请求的**
服务模型（否则 `model not allowed for this key`）。fallback 链走到 `down` 候选时同样递归解析。
响应体与 `Resolved` 身份字段保留**最外层**请求的下游名，`X-AIGate-Routed-Model` 报最终选中的
`up` 行的 `model_id`。

候选受三层开关约束：下游服务模型行的 `enabled`、关联边 `ai_model_targets.enabled`、目标
`ai_model` 行的 `enabled` 全为真。停用下游名表现为 `unknown model`；候选边中的上游停用表现为
`no available upstream model for this model`。

上游凭据从选中候选的 `credential_id` 实时解析（取首条 header 密钥）。凭据缺失/禁用/解密失败
**不是**终态错误：记一条 warn，跳过该候选尝试下一个；只有所有候选都不可用时才返回
`500 internal server error`。

同一套解析、配额与 `max_tokens` 逻辑同样作用于 `/v1/chat/completions`、`/v1/messages` 与 `/v1/responses`。

**响应头**

| 响应头 | 含义 |
|--------|------|
| `X-AIGate-Routed-Model` | 实际服务的上游 `model_id`。 |
| `X-AIGate-Fallback-Model` | 仅在 fallback 到另一候选成功时出现，携带该候选的上游 `model_id`；`X-AIGate-Routed-Model` 同步更新为最终目标。 |

响应体**回显解析到的下游服务模型规范名**（`down` 行的 `ai_model.name`）：用别名请求时仍回显规范名，
绝不携带上游 `model_id`。`response_states.request_model`、用量/计费、密钥绑定、限流与 webhook 事件
同样按规范名记账；`GET /v1/models` 列出规范名及其别名条目（见 §2 `/v1/models`）。

**自定义请求头透传**

模型可声明 `custom_http_headers`（字符串值的 JSON 对象）。透传是全有或全无：

| 条件 | 行为 |
|------|------|
| 配置的每个头都在入站请求中**完全相等**地出现 | 这些头被转发到上游（头名做规范化）。 |
| 任一配置头缺失或值不同 | **不转发任何**自定义头，并记录一条告警。 |
| 模型未配置 `custom_http_headers` | 不做任何自定义头处理。 |

**请求示例**

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H "Authorization: Bearer <SK_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "glm-5.1",
    "messages": [{"role": "user", "content": "hello"}],
    "stream": false
  }'
```

**响应 —— 非流式**

上游状态码与响应体**原样透传**（不重新包装）。因此 `200` 的内容就是上游返回的内容，例如：

```json
{
  "id": "chatcmpl-…",
  "object": "chat.completion",
  "created": 1730000000,
  "model": "glm-5.1",
  "choices": [
    {
      "index": 0,
      "message": {"role": "assistant", "content": "hi"},
      "finish_reason": "stop"
    }
  ],
  "usage": {"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7}
}
```

上游错误状态码（如 `400`、`429`）连同上游响应体同样原样透传。

**响应 —— 流式（`stream: true`）**

响应使用 `Content-Type: text/event-stream`，带 `Cache-Control: no-cache` 与
`X-Accel-Buffering: no`，并增量 flush。对 `anthropic-messages` 上游，Anthropic SSE
事件会被转成 OpenAI `chat.completion.chunk` 帧并以 `data: [DONE]` 收尾。若上游在流开始
前返回非 `200`，该状态码与响应体按 JSON 原样透传。用量在流结束后记录。

**错误**

| 状态码 | `message` | 原因 |
|--------|-----------|------|
| 401 | `missing API key` / `invalid API key` | 无 `Authorization` 头（missing）vs 格式错误、未知或已禁用（invalid）。 |
| 400 | `failed to read request body` | 请求体读取失败。 |
| 413 | `request body too large` | 请求体超过数据面上限（默认 200 MiB，`-max-request-body-mb`）；直接拒绝，不截断。 |
| 400 | `invalid json body` | 请求体不是 JSON 对象。 |
| 400 | `model is required` | 缺少 `model` 字段或为空。 |
| 400 | `unknown model` | 没有该 `name_key` 或归一化别名的启用下游服务模型（未知或已停用）。 |
| 400 | `model not allowed for this key` | 下游名存在且启用，但该密钥未绑定它。 |
| 400 | `no available upstream model for this model` | 无可用候选（如全部上游停用）。 |
| 400 | `routing strategy is not available` | 下游名的 `routing_strategy` 未注册（配置错误）。 |
| 400 | `routing loop detected` | `down` 候选重新进入当前解析路径上的 router。 |
| 400 | `routing depth limit exceeded` | 相对请求的下游名递归嵌套超过 4 层。 |
| 429 / 403 | `Global token quota exceeded` / `Group token quota exceeded` / `Model daily token quota exceeded` / `User token quota exceeded` / `Key token quota exceeded` | 配额校验拒绝请求。状态码取 `-quota-exceeded-status`（默认 `429`），并带 `Retry-After` 头。响应体还标出计量口径：`unit`（`token` / `cost`），金额规则另带 `currency` —— 见 §3.10。 |
| 429 | `Org rate limit exceeded (rpm\|tpm)` / `User rate limit exceeded (rpm\|tpm)` / `Key rate limit exceeded (rpm\|tpm)` / `Key model rate limit exceeded (rpm\|tpm)` / `Upstream model rate limit exceeded` / `Max parallel requests exceeded` | 限流或并发限制已满。恒为 `429` 并带 `Retry-After`（秒，≥ 1；并发拒绝为 `1`），与 `-quota-exceeded-status` 无关；见下文「429 限流」。 |
| 500 | `internal server error` | 模型解析失败（数据库错误），或所有候选的凭据都缺失/禁用/解密失败。 |
| 500 | `streaming not supported by server` | `stream: true` 但服务端无法 flush 响应。 |
| 502 | `failed to connect to LLM backend` | 非流式：到上游的 DNS/连接/TLS/超时失败。细节（含上游地址）只记服务端日志，不回显给调用方。 |

#### 429 限流（Rate Limiting）

本入口（与 `/v1/messages`、`/v1/responses` 一样）由多组互不混用的固定 **60 秒**窗口
RPM/TPM 桶限流（由 TTL 驱动，Redis key 前缀 `aigate:rl:`，窗口边界可能出现瞬时突发）：
Org 档（`settings.global_rpm_limit` / `global_tpm_limit`）、有效用户/项目层
（`users.rpm_limit` / `tpm_limit`）、密钥（`api_keys.rpm_limit` / `tpm_limit`），以及
密钥 × 下游服务模型（`model_rpm_limit` / `model_tpm_limit`）与选中的上游供应商模型
（选中的 `up` 行的 `ai_model.rpm_limit` / `tpm_limit`）。`0` = 不限。分组的
`rpm_limit` / `tpm_limit` / `max_parallel_requests` 是成员默认上限：沿活跃组树祖先链（含
自身）取非零最小值，成为该密钥所属用户桶的有效上限；密钥没有所属用户记录时兜底并入密钥桶。
并发在 Org（`settings.global_max_parallel_requests`）、有效用户/项目和密钥三层分别由
`max_parallel_requests` 控制：槽位在准入时占用，请求结束（含流结束；`/v1/responses` 的
`background: true` 请求由后台任务结束结算时释放）才释放，租约 60 秒 TTL 并随请求存活续期。
RPM 每请求只记一次、不退桶；TPM 在准入时预留「输入估算 + 输出预留」
（缺省 1024），请求结束时按真实用量结算（多退少补）。改上限即时生效；Redis 命令出错按
fail-open 处理并记 `slog.Warn`（**不**回退到进程内计数），见 `docs/deploy.zh-CN.md` 的「限流」。

被限流的请求**恒返回** `429` 并带 `Retry-After`（秒，≥ 1），与 `-quota-exceeded-status` 无关
（该 flag 只作用于用量配额拒绝）。本入口使用 OpenAI 风格错误体；`/v1/responses` 使用官方
Responses 错误体（见 §2）；
`/v1/messages` 使用 Anthropic `rate_limit_error` 信封，同样带 `Retry-After`。文案为
`Org rate limit exceeded (rpm|tpm)`、`User rate limit exceeded (rpm|tpm)`、
`Key rate limit exceeded (rpm|tpm)`、
`Key model rate limit exceeded (rpm|tpm)`、`Upstream model rate limit exceeded` 与
`Max parallel requests exceeded`。不回 `X-RateLimit-*` 响应头，也不新增 webhook 事件。
并发拒绝（`Max parallel requests exceeded`）同样恒为 `429` 并带 `Retry-After: 1`。

上游桶满时跳到候选链的下一个候选；全部已满且未发起任何尝试时返回 `429`（仅熔断跳过仍为
`502`；一旦发起过尝试，既有失败语义不变）。`background: true` 的 Responses 在创建 queued 行
之前先预留主上游（满 → `429`，不建行）。`/v1/decisions`、`/v1/systemone`、`decision` / `llm`
策略发起的内部调用、MCP 面与 `GET /v1/models` **不接入**限流；`/v1/embeddings`、`/v1/images/generations`、`/v1/images/edits`、`/v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/rerank` 接入同一套桶（层级桶、密钥 × 服务模型、上游桶与并发上限）；`/v1/tools/search`、`/v1/tools/fetch`、`/{provider}/v1/tools/search` 与 `/{provider}/v1/tools/fetch` 接入 Org / 用户 / 密钥层桶与并发上限（无密钥 × 服务模型桶与上游桶）。

#### 层级预算与限流

用量配额按配额链（Org → 模型日配额 → 分组祖先链 → 用户/项目 → 密钥）依次检查，首个超限
层级拒绝请求（状态码取 `-quota-exceeded-status`，默认 `429`，并带 `Retry-After`）：

1. **Org** — `settings.global_token_quota_rules`，按全站用量统计。
2. **模型日配额** — 本次路由到的上游模型 `ai_model.quota_day`。
3. **分组祖先链** — `user_groups.global_token_quota_rules` 沿密钥所属分组
   （`api_keys.group_id` 快照）的活跃祖先链从根到叶逐层判定，每层按该分组的整棵子树
   （含自身与全部后代，含已软删除后代）的用量统计；未配置或 `"[]"` 的层跳过。分组规则与 Org
   规则**叠加生效**，不再覆盖 Org 规则。每层还追加管理员设置的上限规则 `shared_token_quota_cap`；
   `rpm_limit_cap` / `tpm_limit_cap` / `max_parallel_requests_cap` 与分配值一起参与
   作用于用户桶的非零最小值上限。
4. **用户/项目** — `users.token_quota_rules`，按该用户名下全部密钥汇总的用量统计。规则
   解析按个人规则 → 沿分组祖先链向上取第一个已配置的成员默认策略
   （`user_groups.token_quota_rules`）→ `settings.default_token_quota_rules` 依次回退；
   `"[]"` 表示显式不限并终止回退。各活跃祖先 `member_token_quota_cap` 解析出的规则
   追加在基础规则之后。
5. **密钥** — `api_keys.token_quota_rules`。

所有预算规则统一使用站点级计量单位 `settings.quota_unit`（`token` = Token 数量，实际缺省；
`cost` = 平台结算币种金额）。所有规则写入口（设置、分组含上限、用户、项目、密钥与导入）都必须
与当前单位一致，否则返回 400 —— token 规则保存时不写 `unit`，cost 规则写 `"unit":"cost"`。
（cost 规则必须显式携带 `"unit":"cost"`，省略按 token 处理并返回 400。）
模型日配额 `ai_model.quota_day` 不纳入该设置，始终按 Token 数量。启动解析与切换守卫见 §3.7。

每条规则支持可选整数 `soft_limit`（`>= 0`；`limit >= 0` 时须严格小于 `limit`；`unit=cost`
时同样上限为 `9,223,372,036`）。当生效规则的窗口用量达到 `soft_limit` 且请求通过所有硬配额
检查时，网关发送 `quota.soft_exceeded` webhook 事件（按 `scope` + `scope_id` + `rule_index` +
`window_start` 去重），请求仍继续转发。事件包含 `scope`（Org 为 `global`，或 `group`、
`user`、`key`）、`scope_id`、`rule_index`、`mode`、`unit`、`used`、`soft_limit`、`limit`、
`window_start`、可选 `window_end` 与 `api_key_id`；token 规则的 `used` 为 token 数，cost
规则为平台结算币种纳元。被任一硬配额拒绝的请求只发送 `quota.exceeded`，不发送软告警。
`settings.global_quota_scope` 仅为兼容保留，不再影响配额检查。

### POST /v1/messages

Anthropic Messages 入站。把 Anthropic 格式的请求转发给密钥绑定命中的上游模型：对
Anthropic 上游保留 Anthropic 语义，对 OpenAI 兼容上游做转换。支持流式与非流式、文本、
图片与工具调用。

**认证：** `x-api-key: sk-ag-…`（优先）或 `Authorization: Bearer sk-ag-…`。鉴权失败一律使用
Anthropic 错误信封。

**请求字段**

请求体是一个 Anthropic Messages 对象。网关只校验并改写下列字段。

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `model` | string | **是** | 必须非空。解析规则与 `/v1/chat/completions` 完全一致（下游服务模型 `name_key`；`model is required` / `unknown model` / `model not allowed for this key` / `no available upstream model for this model`）。 |
| `max_tokens` | integer | **是** | 必须为整数且 `> 0`。当密钥 `max_tokens` 上限 `> 0` 时被截断至该上限。 |
| `stream` | bool | 否 | 为 `true` 时走 Anthropic SSE 流式。 |
| `messages` / `system` / `tools` / `tool_choice` / `thinking` / `stop_sequences` | — | 否 | 见下方两条上游路径。 |
| 其他任意字段 | — | 否 | 直通路径保留；转换路径按可映射范围转发。 |

校验顺序：`model` 缺失 → `400 model is required`；`max_tokens` 缺失或 `<= 0` → `400 max_tokens is required`。

**上游路径**

网关从命中上游模型的 `protocol_types` 中选择转发协议：包含 `anthropic-messages` 时直通，
否则按 `openai-responses` > `anthropic-messages` > `openai-completions` 选择并转换。下表按
选中的协议描述行为：

| 上游 | 行为 |
|------|------|
| `anthropic-messages` | **原生直通。** 入站 body 原样转发，仅两处修改：`model` 替换为解析命中的上游 ID，`max_tokens` 施加密钥上限。因此 `cache_control` 等 Anthropic 专有字段端到端保留。上游响应（JSON 或 SSE）原样回传。 |
| `openai-completions`（及其它类型） | **转换。** Anthropic 请求转换为 OpenAI 请求（`system` → system 消息、图片 → data URI、`tool_use`/`tool_result` → `tool_calls`/`role=tool`，`tools`/`tool_choice`/`stop_sequences` 映射），OpenAI 响应或 SSE 流再回译为 Anthropic 格式。 |

直通请求头：`x-api-key`（解析出的上游密钥）、`anthropic-version`（入站值，缺省
`2023-06-01`）、`anthropic-beta`（存在时转发），以及命中的 `custom_http_headers`。

上游超时：非流式 5 分钟，流式 30 分钟。

**流式事件序列**

转换路径的 SSE 流是一条合法的 Anthropic 事件序列：

```text
message_start → content_block_start → content_block_delta* → content_block_stop
             → （后续 block）→ message_delta → message_stop
```

直通路径原样转发上游自身的 Anthropic 事件流。两条路径都在流结束后记录用量（输入/cache
计数取自 `message_start.message.usage`，输出取自 `message_delta.usage`）。

**响应 —— 非流式**

`200` 返回 Anthropic Messages 响应对象（直通路径原样，转换路径由 OpenAI 响应回译）。

**错误**

所有错误使用 Anthropic 信封：

```json
{
  "type": "error",
  "error": {"type": "invalid_request_error", "message": "max_tokens is required"}
}
```

| 状态码 | `error.type` | 原因 |
|--------|--------------|------|
| 401 | `authentication_error` | 密钥缺失或无效/已禁用。 |
| 400 | `invalid_request_error` | 请求体不可读、JSON 非法、`model` 缺失，或 `max_tokens` 缺失/为 0；解析失败的 `unknown model` / `model not allowed for this key` / `no available upstream model for this model`；也包括转换失败。 |
| 413 | `invalid_request_error` | 请求体超过数据面上限（默认 200 MiB，`-max-request-body-mb`）；直接拒绝，不截断。 |
| 429 / 403 | `rate_limit_error` | 配额超限（状态码同 `-quota-exceeded-status` 配置）；带 `Retry-After` 头。 |
| 429 | `rate_limit_error` | 限流或并发超限；**恒为** `429`（与 `-quota-exceeded-status` 无关），带 `Retry-After`（秒，≥ 1）。见下文「429 限流」。 |
| 500 | `api_error` | 内部错误，或服务端不支持流式。 |
| 502 | `api_error` | 无法连接上游，或上游响应无法转换。 |

#### 429 限流（Rate Limiting）

与 `/v1/chat/completions` 使用同一套 60 秒固定窗口限流（见其「429 限流」）：多组互不混用的桶——
Org、有效用户/项目、密钥三层桶（分组限流与并发上限是沿活跃组树继承的成员默认上限），
密钥 × 下游服务模型、选中的上游供应商模型——`0` = 不限，以及各层 `max_parallel_requests`
并发上限。限流与并发超限**恒为** `429` 并带
`Retry-After`（秒，≥ 1；并发拒绝为 `1`），与 `-quota-exceeded-status` 无关；本入口错误体是 Anthropic
`{"type": "error", "error": {"type": "rate_limit_error", "message": "…"}}` 信封，chat
沿用 OpenAI 风格错误体，`/v1/responses` 使用官方 Responses 错误体。文案包含
`Org rate limit exceeded (rpm|tpm)`、
`User rate limit exceeded (rpm|tpm)`、
`Key rate limit exceeded (rpm|tpm)`、`Key model rate limit exceeded (rpm|tpm)`、
`Upstream model rate limit exceeded` 与 `Max parallel requests exceeded`。不回
`X-RateLimit-*` 响应头，也不新增 webhook 事件。

上游桶满时跳到下一个候选；全部已满且未发起任何尝试 → `429`（仅熔断跳过仍为 `502`）。
`/v1/decisions`、`/v1/systemone`、`decision` / `llm` 策略发起的内部调用、MCP 面与 `GET /v1/models`
**不接入**限流；`/v1/embeddings`、`/v1/images/generations`、`/v1/images/edits`、`/v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/rerank` 接入同一套桶（层级桶、密钥 × 服务模型、上游桶与并发上限）；`/v1/tools/search`、`/v1/tools/fetch`、`/{provider}/v1/tools/search` 与 `/{provider}/v1/tools/fetch` 接入 Org / 用户 / 密钥层桶与并发上限（无密钥 × 服务模型桶与上游桶）。

**已知限制**

- 转换路径（OpenAI 兼容上游）对 OpenAI 无对应概念的字段是**有损**的——`cache_control`
  尤其会被丢弃。需要 cache 断点时请使用 `anthropic-messages` 上游。
- 未知请求字段被忽略而非拒绝（前向兼容）。

```bash
curl http://127.0.0.1:8080/v1/messages \
  -H "x-api-key: <SK_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "claude-sonnet-4",
    "max_tokens": 256,
    "messages": [{"role": "user", "content": "hello"}]
  }'
```

### POST /v1beta/models/{model}:generateContent

Gemini Developer API 非流式入站。按 URL 中的下游服务模型名解析候选上游：命中 `gemini-generate-content` 上游时原生直通，命中 `openai-completions`、`anthropic-messages` 或 `openai-responses` 上游时经 OpenAI chat 桥接为 Gemini 响应。

本系列共 4 个端点（路由注册见 `internal/proxy/proxy.go`）：

| 方法与路径 | 说明 |
|------|------|
| `POST /v1beta/models/{model}:generateContent` | 非流式生成，返回 `application/json` 的 Gemini `GenerateContentResponse` 对象。 |
| `POST /v1beta/models/{model}:streamGenerateContent` | 流式生成：带 `?alt=sse` 返回 `text/event-stream` SSE；不带 `alt=sse` 返回 `application/json` 的 JSON 数组流（见该端点小节）。 |
| `GET /v1beta/models` | 列出当前密钥可见的 Gemini 模型（同时含规范名与全局别名条目）。 |
| `GET /v1beta/models/{model}` | 查询单个 Gemini 模型详情（支持规范名、全局别名与可选 `models/` 前缀）。 |

不挂载 `/v1` 前缀的 Gemini 别名路由（避免与 `GET /v1/models` 的 OpenAI 模型命名空间冲突）；目标客户端固定请求 `/v1beta`。

**URL 与模型名规则**

- 模型名为 AIGate **下游服务模型名**（`name`）或其**全局别名**，也允许带 `models/` 前缀（如 `models/svc-gemini`）。**支持含 `/` 的服务模型名**，例如服务模型 `hai/deepseek-flash` 的请求路径为 `/v1beta/models/hai/deepseek-flash:generateContent`。
- 网关取 `/v1beta/models/` 之后完整路径的**最后一个 `:`** 切分：`:` 左侧去首尾空白并去掉可选 `models/` 前缀后为模型名，右侧为 action。
- body 中**不需要也不读取 `model` 或 `stream` 字段**（模型名来自 URL，流式开关来自 action；body 里即使写了同名键也不会当作模型名或切换流式）。
- 校验错误（在鉴权之前按 URL 判定）：
  - 缺少 `:` → `400 INVALID_ARGUMENT`（`model action is required, expected <model>:generateContent or <model>:streamGenerateContent`）；
  - 模型名为空 → `400 INVALID_ARGUMENT`（`model name is required`）；
  - action 不是 `generateContent` / `streamGenerateContent` → `404 NOT_FOUND`（`unsupported action: <action>`）。

**认证：** `x-goog-api-key: sk-ag-…`（优先）或 `Authorization: Bearer sk-ag-…`，同时携带时以 `x-goog-api-key` 为准。**不支持 `?key=` 查询参数传密钥**（避免密钥进入 URL 访问/请求日志；只带 `?key=` 而无上述请求头时返回 `401 UNAUTHENTICATED`）。也不接受 `aigate_session` Cookie。密钥缺失、无效、已禁用或已过期均返回 Gemini 信封 `401`（`missing API key` / `invalid API key`）。

**请求字段**

body 是一个 Gemini `GenerateContentRequest` JSON 对象：

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `contents` | object[] | 协议必填（非空数组） | 对话轮次数组，元素含 `role`（`user` 或 `model`）与 `parts`。非流式/流式 Gemini 协议本身要求 `contents` 为非空数组：直通路径原样转发给原生上游校验（非法 `contents` 由上游自身返回 `400`），网关前置解析也要求 `contents` 为数组且非空；桥接路径在网关侧要求转换后非 system 消息非空且 `candidateCount <= 1`，否则返回 `400 INVALID_ARGUMENT`。 |
| `systemInstruction` | object | 否 | 系统指令（`parts[].text`）。直通透传；桥接提取全部非空 `text`（含不带 `type` 的文本 part）以双换行拼接为首条 `system` 消息。 |
| `tools` | object[] | 否 | 工具声明列表（`functionDeclarations`、`parametersJsonSchema` / `parameters`、内置工具声明等）。两条路径差异见下文「上游路径与降级口径」。 |
| `toolConfig` | object | 否 | 工具调用配置。直通透传；桥接把 `functionCallingConfig.mode` 映射为 OpenAI `tool_choice`（`NONE` 转为 `"none"`，`AUTO`/缺省/未知转为 `"auto"`，`ANY` 且 `allowedFunctionNames` 恰 1 个转为指定该函数对象、否则转为 `"required"`），仅在有转换后的 `tools` 时写入。 |
| `generationConfig` | object | 否 | 生成配置，映射规则见下表。 |
| `sessionId` | string | 否 | 会话标识。直通路径原样透传给 Gemini 上游；护栏会话关联优先取它（非空字符串），否则回退通用会话头/body 提取。桥接路径不把它发给非 Gemini 上游。 |
| `safetySettings` / `cachedContent` / `labels` | — | 否 | 直通路径原样保留；桥接路径忽略。 |
| 其他任意字段 | — | 否 | 直通路径原样保留；桥接路径忽略（未知字段不报错）。 |

`generationConfig` 字段映射：

| Gemini 字段 | 直通（`gemini-generate-content` 上游） | 桥接（非 Gemini chat 上游） |
|------|------|------|
| `maxOutputTokens`（兼容 `max_output_tokens`） | **只压不增**：只按密钥 `max_tokens` 上限收敛——密钥 `max_tokens` 上限大于 0 时恒写入该上限（即使客户端未给）；客户端已提供有效 `maxOutputTokens > 0` 时，高于该上限则压到该上限。**从不默认塞 4096**；客户端未给且密钥无上限时不写入任何值。 | 数值大于 0 时写 `max_tokens`（兼容 `max_output_tokens`）；未给时不写，随后只按密钥 `max_tokens` 上限收敛（模型声明不参与）。 |
| `temperature` | 原样透传 | 转为 `temperature` |
| `topP`（兼容 `top_p`） | 原样透传 | 转为 `top_p`（`topK` 忽略） |
| `stopSequences` | 原样透传 | 非空数组时转为 `stop`（空数组 `[]` 忽略） |
| `presencePenalty` / `frequencyPenalty` / `seed` | 原样透传 | 分别转为 `presence_penalty` / `frequency_penalty` / `seed`（输入也兼容蛇形键名） |
| `candidateCount` | 原样透传给上游处理（网关原生直通入口不因 `>1` 返回 `400`） | 大于 1 时网关桥接路径返回 `400 INVALID_ARGUMENT`（`candidateCount > 1 is not supported`）。 |
| `responseMimeType` / `responseJsonSchema` / `responseSchema` | 原样透传 | 当 `responseMimeType`（兼容 `response_mime_type`）为 `application/json` 时：有 schema（`responseJsonSchema` / `responseSchema` / `response_schema`）时输出 `response_format` 为 `json_schema` 类型（schema 名固定 `response`，内容取该 schema）；无 schema 时输出 `{"type":"json_object"}`。 |
| `thinkingConfig` | 原样透传 | 仅当 `thinkingConfig.thinkingLevel` 为 `minimal` / `low` / `medium` / `high` 时写 `reasoning_effort` 为同名值；仅有 `thinkingBudget` 时不猜测区间换算，忽略。 |

**上游路径与降级口径**

候选选择**完全遵循服务模型已有的路由策略（`routing_strategy`）与优先级**，与 `/v1/messages` 一致：当一个服务模型下混挂 Gemini 上游候选与 OpenAI/Anthropic/Responses 上游候选时，网关**不做「Gemini 候选优先」过滤或重排**，而是先由路由策略选中候选 target，再按**选中候选自身的协议类型**决定走哪条路径（候选池为 `KindChat` 对话协议族）：

| 选中上游候选协议 | 路径 | 行为 |
|------|------|------|
| `gemini-generate-content` | **同协议原生直通** | 入站 Gemini body 原样转发到上游 `<url>/models/<上游 model_id>:generateContent`（流式为 `:streamGenerateContent?alt=sse`；上游 base 去尾部斜杠，上游 `model_id` 剥除 `models/` 前缀），**只按密钥 `max_tokens` 上限收敛 `generationConfig.maxOutputTokens`**，其余字段（`thoughtSignature`、`sessionId`、`parametersJsonSchema`、`functionDeclarations`、内置工具 `googleSearch` 等、未知字段）原样保留。上游 2xx 响应（JSON / SSE）原样回传（非流式不改 `modelVersion`；流式 SSE 持续读到上游 EOF，不因提前看到 `finishReason` 截断尾随元数据帧）。 |
| `openai-completions` / `anthropic-messages` / `openai-responses` | **跨协议桥接** | Gemini 请求转为 OpenAI chat 请求，经现有 Provider 发往上游，再把 OpenAI 响应/SSE 回译为 Gemini 格式（Responses 与 Anthropic 上游由现有 Provider 内部完成 chat 与各自协议之间的桥接）。 |

直通请求头与出站规则：

- 上游鉴权只使用**解析出的上游凭据**：非空时写 `x-goog-api-key: <上游凭据>`，并删除 `Authorization` 头；**绝不透传客户端入站的 `x-goog-api-key`、`Authorization`、Cookie**（客户端的 `sk-ag-` 只用于 AIGate 鉴权）。
- 出站请求设置 `Content-Type: application/json`（流式加 `Accept: text/event-stream`），随后应用管理员在上游模型配置的 `custom_http_headers`（**非覆盖式**：已有同名头则跳过并记 warn，因此不会覆盖凭据头或 Content-Type）。
- 出站一律经 SSRF 防护（URL 校验、拨号重解析、重定向校验）；上游超时：非流式 5 分钟、流式 30 分钟。桥接路径超时沿用对应 Provider 的上游设置。

桥接降级项与字段映射（有损部分务必知悉）：

1. **忽略 Google 平台内置工具**：`tools` 中非 `functionDeclarations` 的项（如 `googleSearch` / `google_search`、`codeExecution` / `code_execution`）直接跳过并记 debug 日志，**不返回 400**（这类工具依赖 Google 侧执行环境，非 Gemini 上游无法执行）；转换后 `tools` 为空则不写 `tools` 键。Antigravity SDK / agy 的自定义函数工具均走 `functionDeclarations`，不受影响。直通路径内置工具原样透传。
2. **不生成也不传递 `thoughtSignature`**：桥接响应的 `functionCall` 不带 `thoughtSignature`；入站历史里的 `thoughtSignature` 也不会传给非 Gemini 上游。多轮工具配对依赖 `functionCall.id` 与 OpenAI `tool_call_id` 配对闭环：
   - `functionCall` 转为 assistant `tool_calls` 项（`id` 取 `call.id`，空则确定性兜底 `call_gemini_<序号>`；`args` 序列化为 JSON 字符串，缺失或为 null 时是空对象字符串，非对象值包成带 `value` 键的对象后再序列化）。
   - `functionResponse` 转为 `role: "tool"` 消息：`content` 优先取 `response` 对象里字符串 `output` 键的值（兼容 Antigravity 的 `{"output": ...}` 形状），其次 `response` 为字符串时直接取，其余序列化为 JSON（空值用空对象字符串）；`tool_call_id` 优先取 `functionResponse.id`，为空则按序匹配最近一条未消费的同名 `tool_calls[].id`，仍无则回退用 `name`（容错不拒绝，记 debug）。同一 content 含多个 `functionResponse` 时依次紧邻输出多条 `tool` 消息；全局做稳定重排，保证 `tool` 消息紧邻在其所属 `tool_calls` assistant 消息之后（不跨轮移动、不伪造工具结果）。
3. **忽略非图片文件 part**：`inlineData`（兼容 `inline_data`）仅当 `mimeType` 以 `image/` 开头且 `data` 非空时转为 `image_url` data URI；`fileData`（兼容 `file_data`）仅当 `fileUri` 为 `http(s)://` 且 `mimeType`（若有）以 `image/` 开头时转为 `image_url` URL（**网关绝不代下载 URL**，遵守 SSRF 红线）。PDF、音频、视频等非图片 part 直接跳过并记 `slog.Warn`。若一条 content 的全部 part 都被忽略，桥接跳过该条普通消息（不输出空 content 的普通消息）并记 debug。仅含 PDF/音频等非图片 part 的纯媒体请求在原生直通路径仍会原样转发给上游（网关前置 token 估算使用宽松转换，不会因此被 `400` 拦截）；桥接路径若因此没有任何非 system 消息则返回 `400 INVALID_ARGUMENT`。
4. **工具参数 schema 与文本/thought 映射**：
   - `functionDeclarations[]` 转为 `{"type":"function","function":{"name","description","parameters"}}`；`parameters` **优先取 `parametersJsonSchema`**（兼容 `parameters_json_schema`），无则取 `parameters`，都没有则默认空 object 类型的 schema（含空 `properties`）。schema 内全部键在桥接侧原样保留（含 `toolSummary`、`toolAction`、`additionalProperties`、`required` 等——非 Gemini 上游接受标准 JSON Schema；剥除 `additionalProperties`/`$schema` 只发生在真正发往 Gemini 上游适配器时，见 §9 Gemini 上游说明）。
   - 普通文本 part（有非空 `text` **无论是否带 `"type":"text"`**）累积为文本：`thought == true` 的文本在含工具调用或归一化 role 为 `assistant` 时归入 `reasoning_content`（role 为 user 且该 content 无 functionCall 时按普通文本处理；纯 thought 的 model content 暂存并入随后的 assistant `reasoning_content`）。content 含 `functionCall` 时合并为一条 `assistant` 消息（`content` 为拼接文本或空串，附 `tool_calls` 与非空 `reasoning_content`）；`role: "model"` 归一化为 `assistant`；含图片时普通消息 `content` 用 part 数组，纯文本用字符串。桥接转换后非 system 消息为空时返回 `400 INVALID_ARGUMENT`（如 `contents must not be empty`）。
   - 入站 `thoughtSignature` 忽略；桥接响应回译也不输出 `thoughtSignature`（OpenAI `reasoning_content` 回译为带 `"thought": true` 的 text part，无签名）。

复用的横切能力（与 `/v1/messages` 对齐）：

- 四级配额准入（Org → 模型日配额 → Group 祖先链 → User/Project → Key）、密钥与层级限流/并发上限、候选 fallback（L1 重试与 L3 切换；**一旦已向客户端写出字节绝不换候选**；发生 fallback 时回 `X-AIGate-Fallback-Model` 响应头）。
- pre_call / post_call 护栏（`Route = "gemini.generate"`），支持 `block`、`mask` 脱敏（脱敏后重建请求再转发）与可逆令牌化 `tokenize`（流式经流式还原器还原后再交给数组适配器）。护栏执行时返回 `X-AIGate-Guardrails` / `X-AIGate-Guardrail-Outcome` 响应头；护栏阻断/错误响应体也是纯 Gemini 错误信封（pre_call 阻断为 `400 INVALID_ARGUMENT`，错误文案为英文 `message`）。

**响应 —— 非流式（`200`）**

- 直通：原样返回上游 `200` JSON 响应体（`Content-Type: application/json`，不改动 `modelVersion` 等字段）。
- 桥接：回译为 Gemini `GenerateContentResponse`：
  - `candidates[0].index` 为 0，`candidates[0].content.role` = `"model"`，`parts` 顺序为 thought → text → functionCall：非空 `reasoning_content` 输出带 `thought: true` 的 text part；非空 `content`（字符串或其中的 text 拼接）输出普通 text part；每个 `tool_calls[]` 输出一个 `functionCall` part（含 `name` 与完整 JSON 对象类型的 `args`，上游 `tool_call.id` 非空时附 `id`——`args` 解析失败或为空时兜底为空对象 `{}`，绝不为字符串；不写 `thoughtSignature`）。`parts` 为空时兜底一个空 text part。
  - `finishReason`：OpenAI `stop` / `tool_calls` / 空或其它均映射为 `STOP`（Gemini 协议工具调用结束就是 `STOP`）；`length` 映射为 `MAX_TOKENS`；`content_filter` 映射为 `SAFETY`。
  - `usageMetadata`（有上游 `usage` 时输出）：`promptTokenCount` 取 `prompt_tokens`、`totalTokenCount` 取 `total_tokens`；当 `completion_tokens_details.reasoning_tokens` 大于 0 时写 `thoughtsTokenCount` 且 `candidatesTokenCount` 取 `completion_tokens` 减去该 reasoning 值（若差值小于 0 则回退用 `completion_tokens` 且不写 reasoning），否则 `candidatesTokenCount` 取 `completion_tokens`；`prompt_tokens_details.cached_tokens` 大于 0 时输出 `cachedContentTokenCount`。注意这里的 `candidatesTokenCount` 是不含 thought token 的口径。
  - 上游 OpenAI 响应有非空 `id` 时写顶层 `responseId`。上游 `choices` 为空等无法解析的响应按 `502` 返回 Gemini 错误信封。

**错误格式**

所有 Gemini 入口错误统一输出 Gemini 官方错误信封（`Content-Type: application/json`），不会漏出 OpenAI `error.type` 或 Anthropic `type: "error"` 格式：

```json
{"error":{"code":401,"message":"invalid API key","status":"UNAUTHENTICATED"}}
```

`error.status` 由 HTTP 状态码映射（鉴权失败、模型解析/权限、配额、限流、护栏、上游错误等全部走这一出口）：

| HTTP 状态码 | `error.status` |
|------|------|
| 400 | `INVALID_ARGUMENT` |
| 401 | `UNAUTHENTICATED` |
| 403 | `PERMISSION_DENIED` |
| 404 | `NOT_FOUND` |
| 413 | `INVALID_ARGUMENT` |
| 429 | `RESOURCE_EXHAUSTED` |
| 500 | `INTERNAL` |
| 502 / 503 | `UNAVAILABLE` |
| 504 | `DEADLINE_EXCEEDED` |
| 其它 4xx | `INVALID_ARGUMENT` |
| 其它 5xx | `INTERNAL` |

常见触发原因：

| HTTP 状态 | 典型原因 |
|--------|----------|
| 401 | 缺少 `x-goog-api-key` / `Authorization: Bearer`（含只传 `?key=` 的情况）、密钥无效/禁用/过期。 |
| 400 | URL 缺 action 或模型名为空、body 读取失败/非法 JSON、`contents` 缺失/非数组/为空数组（网关前置校验）、桥接请求 `candidateCount` 大于 1、桥接 `contents` 转换后无非 system 消息、模型解析失败（如模型不存在、密钥未绑定该模型、无可用上游）、pre_call 护栏阻断或脱敏重写失败。 |
| 403 | 配额超限且 `-quota-exceeded-status` 配置为 `403` 时（此时带 `Retry-After`，`error.status` 为 `PERMISSION_DENIED`）。 |
| 404 | 不支持的 action（如 `embedContent`、`countTokens`、`batchGenerateContent`）；`GET /v1beta/models/{model}` 模型不存在或对密钥不可见。 |
| 413 | 请求体超过数据面上限（默认 200 MiB，`-max-request-body-mb`）；直接拒绝不截断，文案 `request body too large`。 |
| 429（或 403） | **配额超限**：返回 `-quota-exceeded-status`（默认 `429`，此时 `error.status` 为 `RESOURCE_EXHAUSTED`；配为 403 时为 `PERMISSION_DENIED`），带 `Retry-After`（秒）并发送 `quota.exceeded` webhook 事件。**限流/并发超限**：恒为 `429`（与 `-quota-exceeded-status` 无关）、`RESOURCE_EXHAUSTED` 并带 `Retry-After`（秒，至少 1）。 |
| 500 | 网关内部未预期错误（如内部请求体重写/序列化失败、护栏内部改写失败、服务端不支持流式 `streaming not supported by server`）。 |
| 502 / 504 | 无法连接上游（502 `UNAVAILABLE`）、全部候选不可用（502 `UNAVAILABLE`）、桥接上游响应无法解析/转换（502 `UNAVAILABLE`）、超时（504 `DEADLINE_EXCEEDED`）；上游本身返回其它 4xx/5xx 且未发生 fallback 切换时，按其上游状态码与下述归一化规则回写。 |
| 503 | 配额基础设施不可用（`admitQuota` fail-closed 拒绝、路由判定 `errQuotaUnavailable` 等未开启 fail-open 放行的场景）或同步用量记账落库失败（`writeUsageRecordError`，含非流式同步记账失败与护栏 `Commit` 延迟记账失败，统一写 `503 UNAVAILABLE`）；上游服务不可用返回 503 且未发生 fallback 切换时同样回 `503 UNAVAILABLE`。 |

**上游非 2xx 错误归一化（直通保证 Gemini 信封，桥接错误同样走 Gemini 信封）**：直通路径的上游非 2xx body **仅当**同时满足「合法 JSON 对象、含 `error` 对象、`error.code` 为数值、`error.status` 为字符串、且 `error` 内不含 `type` 键」时，才视为标准 Gemini 错误信封原样透传（保留上游状态码与 body）；其余一律（OpenAI `error.type` 错误、Anthropic `type: "error"`、纯文本/HTML 错误页等）重新包装成 Gemini 错误信封——`message` 优先取上游 `error.message` 字符串，其次顶层 `message` 字符串，都没有则用 `upstream request failed with status <code>`（最长截断 1024 字符），`status` 按上表映射。桥接路径的错误（无论上游 Provider 返回何种错误体）一律由网关写成 Gemini 错误信封。

#### 429 限流与配额（Rate Limiting）

与 `/v1/chat/completions` 使用同一套 60 秒固定窗口限流桶：Org、有效用户/项目、Key 三层桶（分组限流与并发上限沿活跃组树继承），密钥 × 下游服务模型桶、选中的上游供应商模型桶（`0` 表示不限），以及 `max_parallel_requests` 并发上限。限流与并发拒绝恒为 `429` 并带 `Retry-After`（秒，至少 1），错误体为 `{"error":{"code":429,"message":"…","status":"RESOURCE_EXHAUSTED"}}`；`message` 文案为 `Org rate limit exceeded (rpm|tpm)`、`User rate limit exceeded (rpm|tpm)`、`Key rate limit exceeded (rpm|tpm)`、`Key model rate limit exceeded (rpm|tpm)`、`Upstream model rate limit exceeded`、`Max parallel requests exceeded` 之一。不回 `X-RateLimit-*` 头，不新增 webhook 事件。

上游桶满时跳过该候选尝试下一个；全部已满且未发起任何尝试返回 `429`（仅熔断跳过保持 `502`）。`GET /v1beta/models` 与 `GET /v1beta/models/{model}` **不接入**密钥限流（与 `GET /v1/models` 一致），也不触发配额预占。

**可观测性与非目标（本期边界）**

- **请求日志（requestlog）支持**：配置 `-request-log` 为 `sqlite` / `es` / `cls` 后，`POST /v1beta/models/<model>:generateContent` 与 `:streamGenerateContent`（无论是否带 `alt=sse`）都会被采集为请求日志（SSE 响应按流文本采集；身份哈希在 `x-api-key`、`Authorization` 都为空时回退取 `x-goog-api-key` 参与哈希，只存哈希不存明文；日志中的 `model` 与 `stream` 从 URL 解析而非 body，`stream` 只看 action 是否为 `streamGenerateContent`、不看 `alt`）。启用请求日志（requestlog）时，响应头 `X-AIGate-Request-Id`（32 位 hex）与请求日志行 `id` 及用量记录（`llm_usage_logs`）的 `request_id` 关联。未启用请求日志时，requestlog 中间件不挂载，不产生请求日志行、用量记录的 `request_id` 也不写入；但启用护栏引擎并经过 pre_call 流程的请求仍可能携带护栏为运行审计生成的同格式响应头（对应 `guardrail_runs.request_id`，而非请求日志行）。用量同步/延迟记账照常落库（与是否开启 requestlog 无关）。
- **日志回调（callback，Langfuse / OTLP）暂不支持**：Gemini 入口不在 `internal/callback` 的采集路径白名单与响应重构范围内，配置回调后这些路径会被**直接跳过**——不报错，也不会产生空上报。
- **不接入 `agentcontext` 提示词注入与 Memory 注入**：Gemini 入口不调用 Agent 上下文策略的提示词改写/过滤（`ApplyPrompt` / `ApplyFilter` 仅支持 Chat、Anthropic、Responses 三种报文），也不做 `-memory=core` 的 Memory 读侧注入与写回（保持直通 body 不被有损中转改写）。User-Agent 归一化的 Agent 标识与轮次归组照常记录。
- **其它非目标**：不支持 Gemini `embedContent`、`batchGenerateContent`、`countTokens`、Files API、Cached Content 管理接口、Tuned Models（对这些 action 的生成路径请求返回 `404 NOT_FOUND`）；不支持 Code Assist 内部协议 `/v1internal:streamGenerateContent` 与 Google OAuth 登录态网关（统一走 `sk-ag-` API Key，不走 Google OAuth）；不支持 `?key=` 查询参数鉴权；不放宽上游模型协议互斥规则（`gemini-generate-content` 不能与 `openai-*` / `anthropic-*` 写在同一个上游模型的 `protocol_types` 里）。

#### 客户端接入示例

**URL 根地址规则（最容易配错的地方）**：Antigravity Python SDK 与 agy CLI 的 Gemini 模式都把配置的地址当作**服务根地址**，自己在后面拼 `/v1beta/models/{model}:streamGenerateContent?alt=sse`（非流式拼 `:generateContent`）。

- **正确**：填网关**根地址** `http://127.0.0.1:8080`（不带 `/v1beta`，也不带 `/v1`），模型名填 AIGate 的下游服务模型名（如 `svc-gemini`，支持含 `/` 的名字）。
- **错误**：填 `http://127.0.0.1:8080/v1beta`——客户端会拼出 `/v1beta/v1beta/models/...`，导致 404。模型名若带 `models/` 前缀网关也兼容剥除，但建议统一填不带前缀的服务模型名。

**1. Antigravity Python SDK（`google-antigravity`）**

客户端用 `x-goog-api-key` 头发送 `api_key`（`base_url` 未给时 SDK 读环境变量 `GOOGLE_GEMINI_BASE_URL`，`api_key` 未给时读 `GEMINI_API_KEY`）：

```python
import asyncio
from google.antigravity import Agent, GeminiAPIEndpoint, LocalAgentConfig, ModelTarget

endpoint = GeminiAPIEndpoint(
    base_url="http://127.0.0.1:8080",  # 网关根地址，不带 /v1beta
    api_key="sk-ag-...",               # AIGate 数据面密钥（sk-ag- 开头）
)
target = ModelTarget(name="svc-gemini", endpoint=endpoint)  # 下游服务模型名（或全局别名）

async def main():
    config = LocalAgentConfig(model=target)
    async with Agent(config) as agent:
        resp = await agent.chat("hello")
        print(await resp.text())

asyncio.run(main())
```

使用环境变量的等价写法：

```bash
export GOOGLE_GEMINI_BASE_URL="http://127.0.0.1:8080"   # 根地址，不带 /v1beta
export GEMINI_API_KEY="sk-ag-..."
```

此时 `GeminiAPIEndpoint()` 可省略 `base_url` / `api_key` 参数（SDK 会自动填充上述环境变量），`ModelTarget(name="svc-gemini", endpoint=GeminiAPIEndpoint())` 即可。多模型场景也可在 `LocalAgentConfig(models=[ModelTarget(name="svc-a", endpoint=...), ...])` 中挂多个指向同一网关的 target。

**2. Google Gen AI Python SDK（`google-genai`）**

官方 `google-genai` 默认 `api_version` 就是 `v1beta`，因此 `http_options.base_url` 同样填**网关根地址**（SDK 内部拼 `<base_url>/<api_version>/models/...` 路径，若 `base_url` 已含 `/v1beta` 会叠成双份版本段）：

```python
from google import genai

client = genai.Client(
    api_key="sk-ag-...",
    http_options={"base_url": "http://127.0.0.1:8080", "api_version": "v1beta"},
)
resp = client.models.generate_content(model="svc-gemini", contents="hello")
print(resp.text)
```

**3. agy CLI（Gemini wireProtocol 模式 vs OpenAI 模式）**

agy 支持两种网关接入模式，**两种 AIGate 都支持，但 URL 拼法不同**，切勿混用：

| 配置项 | Gemini 模式（默认） | OpenAI 模式（显式开启） |
|------|------|------|
| `AGY_LLM_GATEWAY_WIRE_PROTOCOL` | **不设或留空**（默认即 Gemini wireProtocol） | 显式设为 `openai` |
| `AGY_LLM_GATEWAY_URL` | **根地址** `http://127.0.0.1:8080`（**不带 `/v1` 或 `/v1beta`**，agy 自动拼 `/v1beta/models/...`） | **带 `/v1` 的地址** `http://127.0.0.1:8080/v1`（走 OpenAI 路径拼接） |
| `AGY_LLM_GATEWAY_API_KEY` | `sk-ag-...`（作为 Gemini API Key 发送） | `sk-ag-...`（作为 OpenAI Bearer 发送） |
| `AGY_LLM_GATEWAY_MODELS`（可选） | 如 `svc-gemini,svc-bridge` | 同左 |
| AIGate 实际命中的入口 | `POST /v1beta/models/{model}:streamGenerateContent?alt=sse` 等 | `POST /v1/chat/completions` 等 |

agy Gemini 模式接入示例（shell 中先确保旧的 OpenAI 模式变量不残留）：

```bash
unset AGY_LLM_GATEWAY_WIRE_PROTOCOL
export AGY_LLM_GATEWAY_URL="http://127.0.0.1:8080"        # 根地址：不带 /v1、不带 /v1beta
export AGY_LLM_GATEWAY_API_KEY="sk-ag-..."
export AGY_LLM_GATEWAY_MODELS="svc-gemini,svc-bridge"

agy --model svc-gemini -p "hi"
```

若显式改用 OpenAI 模式（`AGY_LLM_GATEWAY_WIRE_PROTOCOL=openai`），此时 `AGY_LLM_GATEWAY_URL` 才填带 `/v1` 的地址 `http://127.0.0.1:8080/v1`。只改其中一个（例如 Gemini 模式下误带 `/v1`，或 OpenAI 模式下漏写 `/v1`）都会导致客户端拼出 404 路径。

**4. curl 示例**

非流式（推荐 `x-goog-api-key`；也支持 `Authorization: Bearer` 方式）：

```bash
curl http://127.0.0.1:8080/v1beta/models/svc-gemini:generateContent \
  -H "x-goog-api-key: <SK_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "contents": [{"role": "user", "parts": [{"text": "hello"}]}],
    "generationConfig": {"maxOutputTokens": 256}
  }'
```

含 `/` 的下游服务模型名与流式 SSE（`?alt=sse`）：

```bash
curl -N "http://127.0.0.1:8080/v1beta/models/hai/deepseek-flash:streamGenerateContent?alt=sse" \
  -H "x-goog-api-key: <SK_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}'
```

---

### POST /v1beta/models/{model}:streamGenerateContent

Gemini Developer API 流式入站。URL 解析、模型名规则、鉴权、错误信封与横切能力均与上面的 `generateContent` 小节相同（把路径 action 换成 `streamGenerateContent` 即可），**流式响应的外形由 `alt` 查询参数决定**：

| 请求 URL | 响应 `Content-Type` | 响应体格式 |
|------|------|------|
| `...:streamGenerateContent?alt=sse` | `text/event-stream`（并带 `Cache-Control: no-cache` 等 SSE 头） | 标准 Gemini SSE：每帧为 `data: <GenerateContentResponse JSON>` 加空行分隔，**不发 `data: [DONE]`**。 |
| `...:streamGenerateContent`（不带 `alt=sse`，或 `alt` 为其它值） | `application/json` | **JSON 数组流**：首行 `[`，随后每帧一个 JSON 对象、帧间以逗号加换行分隔，正常结束时换行写 `]` 闭合的合法 JSON 数组（形如 `[ 换行 {...}, 换行 {...} 换行 ]`，元素为 `GenerateContentResponse` 对象，**不是 NDJSON**）。 |

实现要点与边界行为：

- 不带 `alt=sse` 时，内部管线仍全程产出标准 SSE（保证护栏流式文本累加扫描与可逆令牌流式还原正常工作），由最外层适配器把完整的 `data: {...}` 帧逐个改写为 JSON 数组元素，并在正常完成且状态为 2xx 时补写闭合符。若流中途出错或客户端断开，**不会伪造闭合符**，也不会把 Gemini 错误 JSON 追加进已写出一部分的数组流（错误状态码与 Gemini 错误体只会在尚未写出响应字节时返回）。
- **直通路径**：上游固定以 `?alt=sse` 请求 Gemini SSE，网关原样读取直到上游 EOF 并把帧交给内层管线（旁路从 `usageMetadata` 累计最新非空用量用于记账）；客户端要 `alt=sse` 则原样收 SSE，不要则经上述适配器转 JSON 数组流。上游返回的 `thoughtSignature`、`thought` 等原生 part 全部原样保留。
- **跨协议桥接路径**：把 Provider 返回的 OpenAI chat SSE 回译为 Gemini 事件：
  - `reasoning_content` 增量：立即下发一帧仅含带 `"thought": true` 的 text part 的事件（无 `finishReason`、无 `thoughtSignature`）。
  - 正文 `content` 增量：立即下发一帧仅含普通 `text` part 的事件。
  - `tool_calls[]` 增量：**先按 `index` 缓冲累积，不立即发帧**；直到收到非空 `finish_reason` 或 `data: [DONE]` 时，才一次性发出**唯一一帧终止事件**，其中 `parts` 按工具出现顺序包含全部已缓冲 `functionCall`（每个含 `name` 与完整 JSON 对象类型的 `args`，上游工具调用 `id` 非空时附 `id`——`args` 收全后整体解析，解析失败/空兜底 `{}` 并记 warn），并附映射后的 `finishReason` 与累计 `usageMetadata`（字段折算规则同非流式桥接）。**客户端绝不会收到未闭合的参数 JSON 字符串分片**。终止帧发出后的后续文本/工具增量被忽略（`finishReason` 映射同非流式：`tool_calls` 映射为 `STOP`）。
  - 若上游流结束（EOF）仍未给 `finish_reason`，网关收尾时会补发一帧含剩余缓冲 `functionCall`（若有）、`finishReason: "STOP"` 与已知 `usageMetadata` 的终止帧，保证客户端总能收到完整结束信号。桥接 SSE 同样**不写 `[DONE]`**。
- 用量记账在流结束后进行（token 数以真实上游用量为准：直通取上游 `usageMetadata`，桥接取上游 Provider 解析的 OpenAI `usage`，不从回译文本估算）。Fallback 只发生在首字节写出之前（遵循 L1 重试 / L3 候选切换与熔断规则）；一旦流已开始输出，上游断流不会切换到别的候选重发。

curl 示例见上文「客户端接入示例 — curl 示例」（流式把 URL action 改为 `:streamGenerateContent` 并按需加 `?alt=sse`）。

---

### GET /v1beta/models

以 Gemini `Model` 列表格式列出当前数据面密钥可见的下游对话模型，供 Gemini SDK / Antigravity / agy 做模型发现（Antigravity 与 agy 默认不调用本接口也能直接对话）。

**认证：** `x-goog-api-key: sk-ag-…`（优先）或 `Authorization: Bearer sk-ag-…`；不支持 `?key=`。不接受 Cookie。鉴权失败返回 Gemini `401 UNAUTHENTICATED`。

**可见范围与展开规则**

- 可见性口径与 `GET /v1/models` 完全一致：密钥绑定的已启用下游服务模型；持有通配绑定（`service_model_id: 0`）的密钥可见全部已启用下游服务模型（含以后新增的）。不注入 `auto` 伪模型。
- 在上述可见集合中只保留候选协议集合属于 **chat 对话协议族**的模型（排除纯 embedding / images / rerank / decisions 等非对话模型；含 Gemini 上游或其它 chat 上游的模型都在集合内）。
- **规范名与全局别名都下发**：每个模型先输出规范名条目，再为其每个全局别名各输出一个独立条目（`name` / `displayName` 取别名原文），与 `GET /v1/models` 展开别名的口径一致。别名可直接用作生成请求 URL 的模型名。
- 一次全量返回，**不返回 `nextPageToken`**（传 `pageSize` 等分页参数也全量返回）；当前不输出 `inputTokenLimit` / `outputTokenLimit` 字段。本接口不接入密钥限流。

**响应 —— 200 OK**

```json
{
  "models": [
    {
      "name": "models/svc-gemini",
      "displayName": "svc-gemini",
      "supportedGenerationMethods": ["generateContent", "streamGenerateContent"]
    },
    {
      "name": "models/gemini-flash-alias",
      "displayName": "gemini-flash-alias",
      "supportedGenerationMethods": ["generateContent", "streamGenerateContent"]
    }
  ]
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `models` | array | 可见模型条目列表；无可见模型时为空数组 `[]`。 |
| `models[].name` | string | 恒为 `"models/<规范名或别名>"`（带 `models/` 前缀）。传入生成 URL 时带不带该前缀均可（网关会剥除）。 |
| `models[].displayName` | string | 规范名或别名原文（不带 `models/` 前缀）。 |
| `models[].supportedGenerationMethods` | string[] | 恒为 `["generateContent", "streamGenerateContent"]`。 |

**错误**：`401`（`UNAUTHENTICATED`，缺少或无效密钥）、`500`（`INTERNAL`，内部查询失败），均为 Gemini 错误信封。

```bash
curl http://127.0.0.1:8080/v1beta/models \
  -H "x-goog-api-key: <SK_TOKEN>"
```

---

### GET /v1beta/models/{model}

查询单个 Gemini `Model` 详情，返回对象结构与列表项完全一致。

**认证：** `x-goog-api-key: sk-ag-…`（优先）或 `Authorization: Bearer sk-ag-…`；不支持 `?key=`。本接口不接入密钥限流。

**路径与查找规则**

- 路径通配捕获 `/v1beta/models/` 之后的完整内容作为模型名（支持含 `/` 的服务模型名或别名），去首尾空白后**剥除可选的 `models/` 前缀**。因此 `/v1beta/models/svc-gemini` 与 `/v1beta/models/models/svc-gemini` 等价。
- 只在**当前密钥可见的对话模型集合**（同 `GET /v1beta/models` 的过滤口径，绝不绕过密钥绑定直接查库返回）内查找：先按规范名匹配，再按全局别名匹配（归一化规则与模型名解析一致）。
- 命中规范名时返回规范名条目；仅命中别名时返回别名原文条目（`name` 为 `"models/<别名>"`、`displayName` 为 `"<别名>"`）。
- 未找到或对该密钥不可见 → `404` Gemini 错误信封：

```json
{"error":{"code":404,"message":"model not found","status":"NOT_FOUND"}}
```

```bash
curl http://127.0.0.1:8080/v1beta/models/svc-gemini \
  -H "x-goog-api-key: <SK_TOKEN>"
```

### GET /v1/models

以 OpenAI list 格式列出该密钥可用的模型。

**认证：** `Authorization: Bearer sk-ag-…`

**响应**

| 字段 | 类型 | 说明 |
|------|------|------|
| `object` | string | 恒为 `"list"`。 |
| `data[].id` | string | **下游服务模型规范名 `name`**，或该模型的一个全局别名（别名各自作为独立条目，`id` 为别名原文）。`id` 可直接作为请求 `model` 使用。 |
| `data[].object` | string | 恒为 `"model"`。 |
| `data[].created` | integer | 请求时刻的 Unix 秒（非存储时间戳）。 |
| `data[].owned_by` | string | 恒为 `"aigate"`。 |
| `data[].context_window` | integer \| null | 上下文窗口 token 数，供下游 Agent 估算提示预算；未配置时为 `null`。 |
| `data[].max_output_tokens` | integer \| null | 模型单次最多能产出的 token 数；未配置时为 `null`。不要与密钥级 `max_tokens`（网关侧上限）混淆。 |
| `data[].supports_image` | bool | 是否支持图片输入；未配置时为 `false`。 |
| `data[].effort_levels` | string[] \| null | 支持的 `reasoning_effort` 取值，升序（`none`、`minimal`、`low`、`medium`、`high`、`xhigh`、`max`）；未配置时为 `null`。 |
| `data[].name` | string | 显示名（`model_name`），为空时回退 `id`。 |
| `data[].display_name` | string | 与 `name` 同值；Claude Code 网关发现读取的别名。 |
| `data[].context_length` | integer | 与 `context_window` 同值；未配置时省略。 |
| `data[].max_input_tokens` | integer | 派生的输入上限：`context_window - max_output_tokens`，未配输出上限时取 `context_window`；减法结果 `<= 0` 或未配置时省略。这是**派生值**，不是上游数字的透传。 |
| `data[].input` / `data[].input_modalities` | string[] | `supports_image` 为 true 时 `["text","image"]`，否则 `["text"]`。 |
| `data[].output_modalities` | string[] | 恒为 `["text"]`。 |
| `data[].mode` | string | 由该下游模型的候选上游协议族按写死优先级 image > embedding > rerank > decisions > realtime > speech > transcription > passthrough > chat 推导：任一候选为生图族（`openai-images`）→ `"image"`；否则任一候选为嵌入族（`openai-embeddings`）→ `"embedding"`；否则任一候选为重排族（`cohere-rerank`）→ `"rerank"`；否则任一候选为决策族（`openai-decisions` / `systemone`）→ `"decisions"`；否则任一候选为实时族（`openai-realtime` / `gemini-live`）→ `"realtime"`；否则任一候选为语音合成族（`openai-speech`）→ `"speech"`；否则任一候选为语音转写族（`openai-transcriptions`）→ `"transcription"`；否则任一候选为自定义透传族（`custom-passthrough`）→ `"passthrough"`（`/v1/models` 不列出自定义服务模型，故此处不会出现 `"passthrough"`）；其余（含没有候选边）→ `"chat"`。下游行本身不保存上游协议，`mode` 每次请求按 `ai_model_targets` 边的候选上游计算。混合族候选本期不承诺（建议一个下游服务模型只挂同一协议族候选）。 |
| `data[].effort.supported_levels` | string[] | `effort_levels` 去掉 `none`；未配置、或只配了 `none`（过滤后无可下发档位）时省略。 |
| `data[].supported_reasoning_levels` / `data[].reasoning.supported_efforts` | string[] | `effort_levels` 去掉 `minimal`（保留 `none` 作为关闭开关）；未配置或过滤后无档位时省略。 |

只返回该密钥绑定的**启用**下游服务模型，每个以其规范名 `name` 出现一次，并为其每个全局别名再追加一个
独立条目（`id` 为别名，能力字段与 `mode` 和规范名条目一致）；不再注入合成的 `auto` 项。
持有通配绑定（`service_model_id: 0`）的密钥列出全部已启用下游服务模型（含以后新增的）。
候选上游协议族包含 `custom-passthrough` 的服务模型（及其全部别名）**不列出**：自定义路由只通过 `/custom/{name}` 前缀镜像入口访问（见 §2「自定义 API 透传」）。
因此 `/v1/models` 的 `mode` 取值不含 `passthrough`（管理面模型响应与服务模型列表的 `mode` 仍会给出 `passthrough`）。

**从 `max_input_tokens` 是真实输入上限的上游拉取时**，该数字会被当作上下文窗口，
因此下游 `max_input_tokens` 等于它减去模型的输出上限。`POST /admin/provider-models/discover` 返回的是上游
声明的原值，若上游那两个数字是输入上限而非总容量，保存前请先核对 `model_info`。

上述别名都是同一组能力真值的投影。由身份或网关行为即可推出的字段（`name`、`display_name`、
`input`、`input_modalities`、`output_modalities`、`mode`）每行都发；能力派生字段
（`context_length`、`max_input_tokens`、`effort`、`supported_reasoning_levels`、`reasoning`）
在真值未配置、或过滤后已无可下发档位时**省略**，不会下发 `null`/空数组/空对象。`context_window` 的语义是
**输入与输出 token 合计**（[DeepSeek 官方定义](https://api-docs.deepseek.com/zh-cn/api/list-models.md)），
`context_length` 与它同值。`auto` 伪模型仍只发四个骨架字段。网关没有默认档位的真值，
因此不下发 `default_level` / `default_effort`。

这四个能力字段是**纯声明**：在管理面配置，原样下发，供下游 Agent 自行决定请求规模。
网关不据此做任何强制——不会因提示过长、含图片或 `reasoning_effort` 不在列表里而拒绝请求；
输出长度仍只由密钥级 `max_tokens` 限制。

`output_modalities` 恒为 `["text"]`，本期不按 `mode: image` 派生为图片模态：`mode` 承担
区分生图模型的职责，`output_modalities` 仍是下游别名的对外承诺（与最终路由到的上游无关）。

```bash
curl http://127.0.0.1:8080/v1/models \
  -H "Authorization: Bearer <SK_TOKEN>"
```

```json
{
  "object": "list",
  "data": [
    {
      "id": "glm-5.1",
      "object": "model",
      "created": 1730000000,
      "owned_by": "zhipu",
      "context_window": 200000,
      "max_output_tokens": 128000,
      "supports_image": true,
      "effort_levels": ["low", "medium", "high"]
    }
  ]
}
```

**错误**

| 状态码 | `message` |
|--------|-----------|
| 401 | `missing API key` / `invalid API key` |
| 500 | `internal server error` |

### WebSocket 实时入口（GET /v1/realtime、GET /realtime、Gemini Live）

两个 WebSocket 入口承载长连接实时语音会话，对应上游协议 `openai-realtime` 与 `gemini-live`
（两者都只允许单元素协议集合）。都只接受带 WebSocket `Upgrade` / `Connection` 升级头的 GET；
普通 GET 会在升级**之前**按入口协议返回 HTTP 错误信封（OpenAI 入口
`{"error":{"message":…,"type":…,"code":…}}`，Gemini 入口
`{"error":{"code":…,"message":…,"status":…}}`）。`Origin` 缺省（非浏览器客户端）或与 `Host`
同源才接受，跨源 `Origin` 在握手阶段返回 HTTP 403。WebSocket 库自身对非法升级头产生的
426/403/400 text/plain 只作兜底例外，不是对外承诺的错误格式。
密钥鉴权一律在升级前完成；模型解析与配额/限流准入在 OpenAI 入口位于升级前，在 Gemini 入口
位于首帧 `setup` 之后。升级前失败按固定状态码返回对应错误信封（401 密钥缺失/无效、403 无权、
400 模型错误、429 配额/限流并带 `Retry-After`、503 基础设施不可用）；`101` 升级之后所有错误
都以协议事件/帧下发，Gemini 入口的准入失败帧也带等价状态码。

**OpenAI Realtime 入口** —— `GET /v1/realtime`，别名 `GET /realtime`（同一 handler）：

- **鉴权**（升级前，按顺序）：`Authorization: Bearer <sk-ag-…>`、`api-key: <token>`
  （OpenAI 兼容头，大小写不敏感）、`Sec-WebSocket-Protocol` 中首个以
  `openai-insecure-api-key.` 为前缀的协议值（取剩余部分作为密钥，供无法自定义请求头的客户端）。
  不接受 `?key=` 或其它查询参数传密钥。密钥子协议只用于取 token，绝不回显到握手响应头
  （回显会把完整密钥写进代理与访问日志）；若同时提供其它子协议，只选择第一个非密钥子协议。
- **模型**：查询参数 `model`（必需）为下游服务模型名。客户端 `session.update` 中的 `model`
  字段一律忽略：直通路径在转发前删除该字段（唯一改写的客户端帧），转换路径的 `setup.model`
  固定使用解析出的上游模型。
- **路由**：升级前只解析一次，候选限定 `realtime` 协议族；`openai-realtime` 原生直通，
  `gemini-live` 做会话配置、音频/文本增量、工具调用、打断与用量的双向转换。升级后不做
  会话级 fallback 与重试，也不把 `X-AIGate-Routed-Model` 写进 101 握手头。
- **帧格式**：两侧均为 OpenAI Realtime GA 的 JSON 对象文本帧（VAD、输入/输出音频、文本、
  工具调用、转录事件）；不转发 `OpenAI-Beta` 头，不兼容旧 beta 协议。单帧上限
  **16 MiB**（桥接建立前缓冲 8 MiB），二进制帧被拒绝；上游握手失败时下发 OpenAI `error`
  事件后关闭。
- **升级后错误**：`{"type":"error","error":{"message":"…","type":"…","code":"…"}}`；
  可恢复的客户端错误保持连接，不可恢复错误发事件后关闭。

**Gemini Live 原生入口** ——
`GET /ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent`：

- **鉴权**（升级前，按顺序）：`x-goog-api-key: <sk-ag-…>`、`Authorization: Bearer <sk-ag-…>`；
  不接受 `?key=`。状态码与信封映射：400 `INVALID_ARGUMENT`、401 `UNAUTHENTICATED`、
  403 `PERMISSION_DENIED`、404 `NOT_FOUND`、429 `RESOURCE_EXHAUSTED`、503 `UNAVAILABLE`。
- **首帧模型**：首条客户端帧必须是 JSON 对象 `{"setup": {...}}` 且 `setup.model` 为非空字符串，
  值为下游服务模型名（允许 `models/` 前缀，解析前只去掉该前缀；服务模型名本身可含 `/`）。
  首帧超时（30 s）、非 JSON、非 `setup`、缺 `model` 都下发 Gemini 错误帧后关闭。
  首帧之后才做模型解析、路由与准入，候选只允许 `gemini-live`（不做反向转换到
  `openai-realtime`）；连上游前把 `setup.model` 改写为 `"models/" + 上游模型行 ModelID`，
  其余字段原样保留。
- **帧格式**：后续 JSON 对象文本帧（`realtimeInput`、`clientContent`、`toolResponse`、
  `serverContent`、`toolCall`、`usageMetadata`、`sessionResumptionUpdate`、`goAway` 等）
  双向原样转发，网关只旁路解析用量。不保存会话恢复状态：重连是一次新的 AIGate 会话，
  重新鉴权、解析模型、准入，用量按连接分别记录。
- **升级后错误**：`{"error":{"code":<HTTP 等价码>,"message":"…","status":"…"}}`；
  首帧错误、上游握手失败与超限错误后关闭。

**关闭码**（两个入口一致）：

| 码 | 含义 |
|----|------|
| 1000 | 任一侧正常关闭，网关清理另一侧后结束。 |
| 1008 | 升级后发生的鉴权/模型/配额/限流/协议策略拒绝；Gemini 首帧模型不可用。 |
| 1007 | 首帧不是合法 JSON、缺必要结构或非法会话配置。 |
| 1009 | 单帧超过 16 MiB，或桥接缓冲超过 8 MiB。 |
| 1003 | 收到二进制帧（两协议均为 JSON 文本帧）。 |
| 1011 | 上游握手失败、上游异常断开、内部错误。 |

上游关闭原因与响应体不原样回显；日志只记会话维度字段与脱敏错误文本。缺
`Upgrade`/`Connection` 头、跨源 `Origin`、非法 `Sec-WebSocket-Version` 由入口在升级前
自行按错误信封处理。

**已知限制**

- OpenAI 入口 → `gemini-live` 上游的桥接在自动活动检测模式下**不上送** `response.create`
  （Gemini 由活动检测驱动回复，与 OpenAI 手动 response 驱动语义不同）。纯文本客户端可能
  永远等不到回复：**必须首帧** `session.update` 带 `turn_detection: null` 关闭自动检测，
  再按 `conversation.item.create` 文本 → `{"clientContent":{"turns":[…],"turnComplete":true}}`
  → 手动 `activityStart` / `activityEnd` / `response.create` 驱动回复。
- 首帧之后的任何 `session.update` 一律回 OpenAI `error` 事件且会话配置不变：Gemini 的
  `setup` 只接受一次，无法映射会话中改配置。
- **`gemini-live` 用量口径暂定。** 当前暂按连接内累计假设解析（注入的默认策略为
  `RealtimeUsageCumulative`，另提供每次响应快照策略）；真实凭据多轮会话验收在本环境挂起，
  验收完成后才固定默认策略并同步 §7 用例。验收前可能存在计费偏差，不宣称计费口径已定稿、
  不以此为发版依据。
- **实时会话按现有文本 token 价目计价，音频 token 与文本 token 同价，与上游实际音频成本
  可能存在偏差。** 不新增音频专属价目字段或协议调节费率；`billing_mode` 仍为 `per_token`，
  峰谷、汇率与 `use_upstream_cost` 行为不变。用量在会话结束时只记一次；WebSocket 会话
  已结束，记账失败不能像 HTTP 数据面那样返回 503。用量账本行与 pending outbox 行在同一
  事务写入，写失败后没有可重试的 outbox 行：网关改发一条独立告警
  （`error_category=realtime_usage_record_failed`、`alert=realtime_usage_loss`），带上未落库的
  token 数供运维对账；限流租约已按真实 token 结算，入口兜底退回不会把它冲掉，仅退回未结算的
  配额预占。不做会话内重试，也不新增表、flag 或定时任务；对账前这部分 token 可能少计配额。
- 实时帧不接护栏、请求日志插件、日志回调（Langfuse/OTLP）、Agent 上下文注入与 Memory 注入。
  RPM 与并发限流仍按一次会话占用 1 个请求/并行位；准入时 token 预占为 0，用量到会话结束才入账。
- 单会话不限制最大时长，也不做 WebSocket 层业务心跳。长会话空闲占用由反向代理的 idle
  timeout 作运维兜底（见 `docs/deploy.zh-CN.md`），不新增网关 flag。

### POST /v1/responses

OpenAI Responses API 入站。把 Responses 请求转发给密钥绑定命中的上游模型：对
`openai-responses` 上游直通，对 `openai-completions` / `anthropic-messages` 上游经 chat
completions 转换。支持流式与非流式、文本、图片与函数工具调用，以及 `store` /
`previous_response_id` / `conversation` / `background` 四项有状态能力。

**认证：** `Authorization: Bearer sk-ag-…`。网关自身产生的错误使用官方 OpenAI Error 结构
（`message`、`type`、`param`、`code`，其中 `param` / `code` 为可为 null 的字符串）——**不是**
Anthropic 信封。上游的非 2xx 错误体原样透传。

> ⚠️ **隐私警示一：`store` 缺省为 `true`——不传 `store` 也会落库。**
>
> OpenAI 语义下 `store` 的默认值是 `true`。因此**客户端完全不带 `store` 字段时，网关同样会把
> 本轮对话正文写入数据库**，默认保留 7 天（`-response-retention-days`）。这与「只有显式要求
> 才保存」的直觉相反。
>
> | 需求 | 做法 |
> |------|------|
> | 本轮不落库 | 请求里**显式**传 `"store": false`。 |
> | 站点整体禁止落库 | 以 `-allow-response-storage=false`（或 `AIGATE_ALLOW_RESPONSE_STORAGE=false`）启动：所有请求按 `store:false` 处理，有状态能力整体不可用。 |
> | 缩短保留期 | `-response-retention-days`（默认 `7`，`0` = 永不清理）。 |
>
> 站点关闭存储后，**显式**传 `"store": true` 会返回 `400 response storage is disabled on this
> gateway`——网关明确拒绝，而不是静默改写为 `store:false` 让你以为数据存下了、实际没有。

> ⚠️ **隐私警示二：`store: false` ≠ 不读库。**
>
> 只要请求带了 `previous_response_id` 或 `conversation`，网关**仍会读取**父行的历史内容，
> 并把它前置拼进本次 `input` 发给上游。`store: false` 只表示「**本轮结果不再写入存储**」，
> 它**不是**隐私开关：上一轮的正文依然会作为上下文被读出、发往上游。
>
> 要完全不碰历史，就既不要传 `previous_response_id` / `conversation`，又显式传
> `"store": false`。

**请求字段**

请求体是一个 OpenAI Responses 对象。网关只读取并改写下列字段，其余字段在直通路径上原样转发。

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `model` | string | 否 | 目标模型，解析规则与 `/v1/chat/completions` 完全一致（下游服务模型；`model is required` / `unknown model` / `model not allowed for this key` / `no available upstream model for this model`）。 |
| `input` | string \| array | **是** | 字符串，或 input item 数组。转换路径上若无法产出任何 chat 消息则 `400 invalid input`。 |
| `instructions` | string | 否 | 系统提示。转换路径映射为 system 消息；**不写入**会话历史快照（避免续接时重复注入）。 |
| `stream` | bool | 否 | 为 `true` 时走 SSE 流式。 |
| `max_output_tokens` | integer | 否 | 当密钥 `max_tokens` 上限 `> 0` 时被截断至该上限。 |
| `tools` | array | 否 | Responses 扁平工具数组；非数组返回 `400 invalid tools`。 |
| `tool_choice` / `text` / 其他任意字段 | — | 否 | 直通路径原样转发；转换路径按可映射范围转发。 |
| `reasoning` | object | 否 | 接受该字段；网关自身不实现推理摘要或加密推理。`reasoning.effort` 仍会被使用（`compat_options.default_reasoning_effort` 补值及 `messages` 路线的 thinking 映射），直通路径下原样转发。 |
| `include` | array | 否 | 接受并忽略；直通路径下原样转发。 |
| `store` | bool | 否 | **缺省 `true`**（即缺省落库，见上方警示一）。非布尔值返回 `400 invalid store`。 |
| `previous_response_id` | string | 否 | 以前一轮为前缀续接（见上方警示二）。 |
| `conversation` | string \| `{"id": "…"}` | 否 | 以会话中最新完成的一行为前缀续接（见上方警示二）。 |
| `background` | bool | 否 | 为 `true` 时异步执行（见下文「后台执行」）。 |

**有状态规则**

| 情形 | 行为 |
|------|------|
| `previous_response_id` 与 `conversation` 同时出现 | `400 previous_response_id and conversation are mutually exclusive`。 |
| `previous_response_id` 指向的行不存在、**不属于本用户**，或已被保留期清理 | `404 previous response not found`。三种情形**同码同文**，不给枚举他人响应 ID 留缝隙。 |
| `conversation` 指定的会话尚无可用行 | 按新会话处理（不报错）。 |
| 会话中最新一行被 `DELETE` 删除 | 该 `conversation` 回退到上一行；若无更早的行，则按新会话处理。 |
| 父行 `items` 快照损坏 | 降级为「无历史」（不让整条请求失败）。 |
| 站点 `-allow-response-storage=false` + 任何有状态字段 | `400`：`previous_response_id`/`conversation` 报 `response storage is disabled on this gateway, previous_response_id and conversation are unavailable`；`background:true` 报 `response storage is disabled on this gateway, background is unavailable`。 |

续接用的历史是**累积快照**：每行的快照 = 上一次的历史 + 本轮 `input` + 本轮输出 items，**不含**
`instructions`。同一用户的另一把数据面密钥可以续接本人的行（归属只按用户校验，不按密钥）。

> ⚠️ **同一用户下的所有数据面密钥共享同一个会话空间。**
> 归属校验的粒度是**用户**，不是密钥——这样设计是为了让密钥轮换（`rotate`）后既有会话不断掉。
> 代价是：若你用同一用户建了多把密钥分别给**不同的下游应用**，应用 A 生成的
> `previous_response_id`，应用 B 若拿到这个 ID 就能读到 A 的完整对话历史。
> `conversation` 尤其要注意：它的 ID 由**客户端任意指定**，同名 `conversation` 在本用户下
> 指向同一片历史。
> **需要按应用隔离时，请为每个应用开独立用户**，不要用同一用户的多把密钥区分应用。

**上游路径**

网关从命中上游模型的 `protocol_types` 中选择转发协议：包含 `openai-responses` 时直通，
否则按 `openai-responses` > `anthropic-messages` > `openai-completions` 选择并转换。下表按
选中的协议描述行为：

| 上游 | 行为 |
|------|------|
| `openai-responses` | **直通。** 请求体原样转发（仅把 `model` 替换为上游 ID，并**强制** `store:false`）到 `<url>/responses`。上游响应与每个官方 SSE 事件都会归一化为本网关视角（见下文「直通归一化」）；未知扩展事件帧逐字节透传。 |
| `openai-completions` / `anthropic-messages` | **转换。** Responses 请求转换为 OpenAI chat 请求（`instructions`/system → system 消息、input items → messages、`max_output_tokens` → `max_tokens`、`text.format` → `response_format`（`json_schema` 格式包进 `response_format.json_schema`）、扁平 `tools` → 嵌套 `tools`），chat 响应或 SSE 事件再回译为 Responses 响应 / 事件序列。 |

两条路径都**强制上游 `store: false`**——网关不会把数据同时写进上游厂商的存储。
两条路径的上游超时一致：非流式 5 分钟，流式 30 分钟。

**响应 —— 非流式**

`200` 返回 Responses 响应对象。`id` 恒为网关生成的 `resp_` + 32 位十六进制，不直接透传上游
ID；上游 ID 既不记录也不对外暴露。

```json
{
  "id": "resp_0f3a6c1d8b2e4a7c9d5f1b3e6a8c0d2e",
  "object": "response",
  "access_programs": null,
  "created_at": 1766659200,
  "error": null,
  "incomplete_details": null,
  "instructions": null,
  "model": "glm-5.1",
  "status": "completed",
  "store": true,
  "output": [
    {
      "id": "resp_0f3a6c1d8b2e4a7c9d5f1b3e6a8c0d2e_msg",
      "type": "message",
      "role": "assistant",
      "status": "completed",
      "content": [{"type": "output_text", "text": "hi", "annotations": [], "logprobs": []}]
    }
  ],
  "tools": [],
  "tool_choice": "auto",
  "temperature": 1,
  "top_p": 1,
  "parallel_tool_calls": true,
  "previous_response_id": null,
  "usage": {
    "input_tokens": 5,
    "output_tokens": 2,
    "total_tokens": 7,
    "input_tokens_details": {"cached_tokens": 0, "cache_write_tokens": 0},
    "output_tokens_details": {"reasoning_tokens": 0}
  }
}
```

响应始终携带 `Response` 的必填字段；`usage` 在终态之前为 `null`。请求回显字段
（`instructions`、`tools`、`tool_choice`、`temperature`、`top_p`、`parallel_tool_calls`、
`metadata`、`previous_response_id`）取自 HTTP 请求，缺省时采用官方默认值
（`null`、`[]`、`"auto"`、`1`、`1`、`true`、`{}`、`null`）。`usage` 的 details 始终包含
`cached_tokens`、`cache_write_tokens` 与 `reasoning_tokens`；缺失或无效的计数按 0 上报。
message item 的 ID 由响应 ID 派生（`<response id>_msg`），文本 part 始终带 `annotations`
与 `logprobs` 数组。

`status` 取值：`queued`、`in_progress`、`completed`、`incomplete`、`failed`、`cancelled`。
上游 `finish_reason=length`（或内容过滤 / 拒绝停止）时状态为 `incomplete`，并带
`incomplete_details.reason`——截断显式告知，不静默当作成功。
`failed` 时带 `error` 对象（`message`、`type`，以及可为 null 的 `code`、`param`）；
后台任务失败时 `type` 为 `"background_error"`；常见 `message` 有
`failed to connect to LLM backend`、`upstream returned status <code>`、`invalid upstream response`、
`internal server error`。

**响应 —— 流式（`stream: true`）**

`Content-Type: text/event-stream`，带 `Cache-Control: no-cache` 与 `X-Accel-Buffering: no`。
转换路径的事件顺序为：

```text
response.created → response.in_progress
  → response.output_item.added → response.content_part.added
  → response.output_text.delta* → response.output_text.done
  → response.content_part.done → response.output_item.done
  → response.completed（或 response.incomplete / response.failed）
```

当 chat 上游流式返回工具调用时，每个调用成为独立的 `function_call` item：

```text
response.output_item.added
  → response.function_call_arguments.delta* → response.function_call_arguments.done
  → response.output_item.done
```

`message` 与 `function_call` item 不共用 `output_index`。上游中途失败时，网关先发出
`event: error` 再发出终态事件——被截断的流永远不会报告为 `status: "completed"`。

每个发出的官方 SSE 事件都带 `sequence_number`，从 0 开始每个事件递增 1；直通扩展帧按原字节
透传（见下文）。`response.output_text.delta` 与 `response.output_text.done` 带 `logprobs`
（数组；上游未提供时为空数组）。转换路径上的终态事件语义：

- `response.completed`——流正常结束。
- `response.incomplete`——上游提前停止：长度停止（`finish_reason=length`，或 `messages` 路线的
  `max_tokens` / `model_context_window_exceeded`）对应 `incomplete_details.reason: "max_output_tokens"`；
  内容过滤或 `messages` 路线的 `refusal` 对应 `"content_filter"`。
- `response.failed`——上游返回 `error` 事件或流被中断。`error` 事件不是终态；网关随后发出
  `response.failed`，其 `response.error` 携带失败原因（可用时含 `code`，例如 `messages` 路线
  上游上下文超限 `400` 的 `context_length_exceeded`）。

**直通归一化**

在 `openai-responses` 路径上，同步 JSON 响应与 SSE 流中的每个官方事件（`type` 为 `error`
或以 `response.` 开头的载荷）都会归一化：

- 网关身份字段 `id`、`model`、`store`、`created_at` 始终取本次请求的值（`response.created` 亦然），
  不暴露上游 ID。
- 请求回显字段 `instructions`、`tools`、`tool_choice`、`temperature`、`top_p`、
  `parallel_tool_calls`、`metadata` 与 `previous_response_id` 始终取网关收到的请求值；缺失字段
  补默认值，上游冲突值被覆盖。
- 上游业务结果（`status`、`usage`、`output` 等）保留；缺失的必填字段补齐，已有值不改写，
  未知扩展字段保留。
- `sequence_number` 由网关从 0 重新编号，上游序号被忽略。非 JSON 帧、注释帧和非官方扩展事件
  （`type` 不是 `response.*` 也不是 `error`）逐字节透传，不占用网关序号。
- 上游终态事件在归一化后原样转发；直通流中网关不会凭空合成终态事件。用量在流结束后记录。

**模型兼容选项（`compat_options`）**

模型的 `compat_options`（见 §3.1 `POST /admin/provider-models`）用于让 `/v1/responses` 流量适配其上游。所有字段均可选；空对象表示「不做适配」，行为与上文一致。

| 字段 | 类型 | 作用 |
|------|------|------|
| `default_max_output_tokens` | integer | 客户端未给 `max_output_tokens` 时补上的默认值（否则 Anthropic 默认 4096，Agent 长任务会以 `incomplete` 结束）。 |
| `max_output_tokens_limit` | integer | `max_output_tokens` 的模型级封顶；密钥 `max_tokens` 仍生效，取更严者。 |
| `default_reasoning_effort` | string | 客户端未给 `reasoning.effort` 时补上的默认值（`none`、`minimal`、`low`、`medium`、`high`、`xhigh`、`max`）。 |
| `upstream_headers` | object | 每次上游调用都附带的固定头（如 `anthropic-beta`），优先于透传的 `custom_http_headers`；鉴权与传输层头会被拒绝；最多 32 项。 |
| `responses_route` | string | 仅 `anthropic-messages` 模型：`chat`（默认）经 chat completions 转换；`messages` 直接做 Responses ⇄ Anthropic Messages 转换，见下文。 |
| `anthropic_thinking` | object | `messages` 路线：原样下发的 `thinking` 对象（如 `{"type":"adaptive"}`）。`type: adaptive` 时 `reasoning.effort` 映射为 `output_config.effort`；未配置时按 `reasoning.effort` 生成 `{"type":"enabled","budget_tokens":N}`。 |
| `reasoning_history` | string | `openai-responses` 模型：转发哪些历史 `reasoning` 项——`keep`（默认）、`openai_only`（丢弃明文推理与非 OpenAI 密文，用于会话中途从其他模型切入）或 `drop`。 |
| `strip_images` | bool | 把输入图片替换为一句文字说明（上游拒绝或静默忽略图片时使用）。 |
| `repair_history` | bool | `openai-responses` 模型：直通前修复历史——去掉其他上游格式或前缀与类型不符的 item id（会话中途切换模型后严格上游会拒绝）、修复或丢弃非法工具参数、重命名重复 `call_id`、丢弃 `__unknown_tool__` 占位调用、展开被序列化为 `[{type=text, text=…}]` 的助手文本。`messages` 路线恒做这些修复，并额外丢弃未配对的调用/结果。 |
| `max_retries` | integer | 全部数据面路线：**向客户端写出任何字节之前**，对连接失败、`429`、`5xx`、`529` 的重试次数（0–5，退避 1 秒、3 秒）。请求体可重放；被放弃的响应体会读空并关闭。`4xx` 永不重试。 |
| `stream_idle_timeout_seconds` | integer | `messages` 路线：两次上游 SSE 事件之间允许的最长静默（0–3600，`0` 不限）；超时以 `response.failed` 结束。 |
| `fallback` | string | `off`（默认）或 `on`。为 `on` 时，重试用尽仍失败的请求会在**同一下游服务模型的候选集内**按 `(priority, upstream_id)` 切到下一个候选（排除已试过的），候选集即该下游服务模型的启用关联边。只在**首字节写出之前**生效；`4xx` 永不换模型。实际使用的上游经 `X-AIGate-Fallback-Model` 响应头告知，`X-AIGate-Routed-Model` 同步更新为它。 |
| `breaker_threshold` | integer | **60 秒窗口内**连续多少次可用性失败后打开该模型的熔断（0–100，`0` 表示不熔断）。熔断打开期间该模型完全不参与转发（含 fallback 候选）。一次成功、距上次失败超过 60 秒的失败、以及冷却期结束都会清零计数（因此每天失败两次的模型不会被熔断，持续挂掉的上游在冷却后仍能得到探测）。 |
| `breaker_cooldown_seconds` | integer | 熔断打开后的冷却时长（0–3600；配置了 `breaker_threshold` 时默认 30）。必须与 `breaker_threshold` 同时配置。 |
| `drop_tool_fields` | object | `openai-responses` 模型：直通前按工具 `type` 删除工具定义上的字段（`namespace` 内的子工具同样处理），键为工具类型，值为字段名数组（各 1–32 项，最多 32 种类型，不得删除 `type`）。客户端常给托管工具带上新版协议字段，按旧 schema 严格校验的上游会以 `unknown field` 拒绝整次请求，例如 HaiHub DeepSeek 对 Codex 的 `web_search.search_content_types`：`{"web_search":["search_content_types"]}`。 |

`messages` 路线保留了 chat 转换会丢失的信息：`instructions` 与开头的 `system` / `developer` 消息合并为 `system`；思考块以 `reasoning` 项返回，其 `encrypted_content`（前缀 `aigate-anthropic-thinking-v1:`）在下一轮回放带签名的原始块；`custom` 工具（如 Codex 的 `apply_patch`）投影为只有一个 `input` 字符串参数的函数，并以 `custom_tool_call` 返回；`namespace` 工具被展平；托管工具被丢弃；工具结果中的图片挪到独立的 user 消息。转换前会修复历史（非对象参数、重复 `call_id`、未配对的调用/结果）。上游以 `400` 拒绝回放的思考签名时，去掉历史思考块重试一次。流式请求遇到上下文超限的 `400` 时以 `response.failed`（`code: context_length_exceeded`）结束，Codex 据此压缩历史后重试。任何路线下，`messages` 路线产生的推理项在 `openai-responses` 直通前都会被丢弃。发往 Anthropic 上游的内联（base64）图片会先做规整：WebP 重新编码为 PNG（Anthropic 对部分大尺寸、无损或带 ICC 的 WebP 会不稳定地返回 `400 Could not process image`，图片留在历史里后会让之后每一轮都失败），超过 8000 像素或 5 MB 的图片等比缩小。无法解码的图片和 GIF 原样转发。


**后台执行（`background: true`）**

1. 网关先完成鉴权、模型解析与配额校验——**被拒的请求不会在库里留下行**；随后建一行
   `status: queued`，**立即返回该对象**（HTTP `200`）。
2. 后台任务把状态推进为 `in_progress`，最终落到 `completed` / `failed`（或取消后的 `cancelled`）。
3. 客户端用 `GET /v1/responses/{id}` 轮询。`POST` 的回包与后台写回之前的 `GET` 是**同一行、
   逐字相同**的内容。
4. 任务总时长受 `-response-background-timeout` 限制（默认 `30m`）。

`background: true` 要求落库（结果要有地方存放）：`store` 恒为 `true`，显式 `store: false` 返回
`400 background requires store to be true`（这是参数自身的矛盾，先于站点开关判定）。

进程重启会留下无人推进的在途行：启动后网关每分钟把「老过后台超时」的 `queued` / `in_progress`
行标记为 `failed`，`error.message` 为 `interrupted by restart`。多实例部署下，后台任务由**接收
请求的那个实例**执行，不迁移；状态在数据库中，因此轮询打到别的实例也能读到正确状态。

**错误**

| 状态码 | `message` | 原因 |
|--------|-----------|------|
| 401 | `missing API key` / `invalid API key` | 无 `Authorization` 头 vs 格式错误、未知或已禁用。 |
| 400 | `failed to read request body` | 请求体读取失败。 |
| 413 | `request body too large` | 请求体超过数据面上限（默认 200 MiB，`-max-request-body-mb`）；直接拒绝，不截断。 |
| 400 | `invalid json body` | 请求体不是 JSON 对象。 |
| 400 | `invalid input` / `invalid tools` | `input` 无法产出任何消息 / `tools` 不是数组（转换路径）。 |
| 400 | `invalid store` / `invalid background` | 字段不是布尔值。 |
| 400 | `previous_response_id and conversation are mutually exclusive` | 两个续接字段同时出现。 |
| 404 | `previous response not found` | 父行不存在、不属于本用户或已被清理。 |
| 400 | `background requires store to be true` | `background:true` 与显式 `store:false` 冲突。 |
| 400 | `response storage is disabled on this gateway` | 站点关闭存储，但客户端显式要求 `store:true`。 |
| 400 | `response storage is disabled on this gateway, previous_response_id and conversation are unavailable` | 站点关闭存储，但带续接字段。 |
| 400 | `response storage is disabled on this gateway, background is unavailable` | 站点关闭存储，但请求 `background:true`。 |
| 400 | `model is required` / `unknown model` / `model not allowed for this key` / `no available upstream model for this model` | 模型解析失败（规则同 `/v1/chat/completions`）。 |
| 429 / 403 | 同 `/v1/chat/completions` 的配额文案 | 配额校验拒绝；状态码取 `-quota-exceeded-status`，带 `Retry-After`。 |
| 429 | `Org rate limit exceeded (rpm\|tpm)` / `User rate limit exceeded (rpm\|tpm)` / `Key rate limit exceeded (rpm\|tpm)` / `Key model rate limit exceeded (rpm\|tpm)` / `Upstream model rate limit exceeded` / `Max parallel requests exceeded` | 限流或并发超限；**恒为** `429`（与 `-quota-exceeded-status` 无关），带 `Retry-After`（秒，≥ 1）。见下文「429 限流」。 |
| 500 | `internal server error` | 内部错误（含无法生成 `resp_` ID 的熵源故障）。 |
| 502 | `failed to connect to LLM backend` / `invalid upstream response` | 无法连接上游 / 上游响应无法解析。 |

#### 429 限流（Rate Limiting）

与 `/v1/chat/completions` 使用同一套 60 秒固定窗口限流（见其「429 限流」）：多组互不混用的桶——
Org、有效用户/项目、密钥三层桶（分组限流与并发上限是沿活跃组树继承的成员默认上限），
密钥 × 下游服务模型、选中的上游供应商模型——`0` = 不限，以及各层 `max_parallel_requests`
并发上限。限流与并发超限**恒为** `429` 并带
`Retry-After`（秒，≥ 1；并发拒绝为 `1`），与 `-quota-exceeded-status` 无关；本入口使用官方
Responses 错误体，chat 沿用 OpenAI 风格错误体，`/v1/messages` 则用 Anthropic `rate_limit_error`
信封。文案包含
`Org rate limit exceeded (rpm|tpm)`、
`User rate limit exceeded (rpm|tpm)`、`Key rate limit exceeded (rpm|tpm)`、
`Key model rate limit exceeded (rpm|tpm)`、`Upstream model rate limit exceeded` 与
`Max parallel requests exceeded`。不回 `X-RateLimit-*` 响应头，也不新增 webhook 事件。

上游桶满时跳到下一个候选；全部已满且未发起任何尝试 → `429`（仅熔断跳过仍为 `502`）。
`background: true` 在创建 queued 行之前先预留主上游（满 → `429`，不建行），其并发槽位在后台任务结束时释放。`/v1/decisions`、
`/v1/systemone`、`decision` / `llm` 策略发起的内部调用、MCP 面与 `GET /v1/models` **不接入**限流；`/v1/embeddings`、`/v1/images/generations`、`/v1/images/edits`、`/v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/rerank` 接入同一套桶（层级桶、密钥 × 服务模型、上游桶与并发上限）；`/v1/tools/search`、`/v1/tools/fetch`、`/{provider}/v1/tools/search` 与 `/{provider}/v1/tools/fetch` 接入 Org / 用户 / 密钥层桶与并发上限（无密钥 × 服务模型桶与上游桶）。

**不支持的能力**

- **内置工具**（`web_search`、`file_search`、`code_interpreter` 等）：转换路径没有对应物，
  **被丢弃**。`function` 工具原样映射；`namespace` 工具（如 Codex 的 MCP server）展平为
  `namespace__name`；`custom` 工具（如 Codex 的 `apply_patch`）投影为只有一个 `input` 字符串参数的函数。
  工具调用以 `function_call`（原工具有 namespace 时带 `namespace` 字段）或 `custom_tool_call` 返回，
  历史中两类调用都按同样的展平名回放。会话中途通过 `additional_tools` 输入项追加的工具同样会声明。
- **Responses 专有结构**：`reasoning` item、`encrypted_content`、内置工具输出、`annotations`
  等在转换路径上**有损**（被丢弃）。需要端到端保留这些结构时请使用 `openai-responses` 上游。
- **非函数工具、上游侧 `store`**：上游 `store` 恒被强制为 `false`，网关不接受让上游代存。
- 未知请求字段在直通路径原样转发，在转换路径被忽略而非拒绝（前向兼容）。

**请求示例 —— 无状态（显式不落库）**

```bash
curl http://127.0.0.1:8080/v1/responses \
  -H "Authorization: Bearer <SK_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "glm-5.1",
    "input": "hello",
    "store": false
  }'
```

**请求示例 —— 有状态续接**

```bash
# 第一轮：缺省 store=true，本轮会被保存
curl http://127.0.0.1:8080/v1/responses \
  -H "Authorization: Bearer <SK_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"model": "glm-5.1", "input": "你好"}'
# → {"id": "resp_0f3a…", "status": "completed", …}

# 第二轮：以上一轮为前缀续接
curl http://127.0.0.1:8080/v1/responses \
  -H "Authorization: Bearer <SK_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "glm-5.1",
    "input": "再说一遍",
    "previous_response_id": "resp_0f3a…"
  }'
```

### GET /v1/responses/{id}

读取一行已存储的响应。返回的响应对象与 `POST /v1/responses` 同一形状。

**认证：** `Authorization: Bearer sk-ag-…`

**响应**：`200` 返回该行的响应对象——后台任务尚未写回时是 `status: queued` 的对象，写回后是
终态对象（`completed` / `incomplete` / `failed` / `cancelled`）。

```bash
curl http://127.0.0.1:8080/v1/responses/resp_0f3a… \
  -H "Authorization: Bearer <SK_TOKEN>"
```

**错误**

| 状态码 | `message` |
|--------|-----------|
| 401 | `missing API key` / `invalid API key` |
| 404 | `previous response not found`（不存在 / 不属于本用户 / 已过期清理，三者同文同码） |
| 500 | `internal server error` |

### DELETE /v1/responses/{id}

删除已完成的响应。**仅终态**（`completed` / `failed` / `incomplete` / `cancelled`）可删除；
在途的行必须先 `cancel`。

**认证：** `Authorization: Bearer sk-ag-…`

**响应**：`200`

```json
{"id": "resp_0f3a…", "object": "response.deleted", "deleted": true}
```

删除会话中最新一行会使该 `conversation` 回退到上一行；若无更早的行，按新会话处理。删除后该
ID 不能再作为 `previous_response_id` 使用（返回 404）。

**错误**

| 状态码 | `message` | 原因 |
|--------|-----------|------|
| 401 | `missing API key` / `invalid API key` | — |
| 404 | `previous response not found` | 不存在 / 不属于本用户 / 已过期清理。 |
| 400 | `response is still running, cancel it before deleting` | 行仍在 `queued` / `in_progress`。 |
| 500 | `internal server error` | — |

### POST /v1/responses/{id}/cancel

取消一个在途（`queued` / `in_progress`）的响应：状态置为 `cancelled`，**并中断其正在进行的上游
请求**（避免算力与配额白烧到后台超时）。

**认证：** `Authorization: Bearer sk-ag-…`

**响应**：`200` 返回取消后的响应对象（`status: "cancelled"`）。

**已终态的行不可取消**，返回 `400`，响应体是错误信封**加上当前响应对象**——客户端不必再发一次
GET 就能拿到结果或失败原因：

```json
{
  "error": {
    "message": "response already finished and cannot be cancelled",
    "type": "invalid_request_error",
    "param": null,
    "code": null
  },
  "response": {
    "id": "resp_0f3a…",
    "object": "response",
    "status": "completed",
    "output": []
  }
}
```

取消与完成竞争时**以先到者为准**：若终态已被写入，取消只会返回该终态。

**错误**

| 状态码 | `message` | 原因 |
|--------|-----------|------|
| 401 | `missing API key` / `invalid API key` | — |
| 404 | `previous response not found` | 不存在 / 不属于本用户 / 已过期清理。 |
| 400 | `response already finished and cannot be cancelled` | 行已终态（响应体另含 `response` 字段）。 |
| 500 | `internal server error` | — |

### POST /v1/embeddings（嵌入模型）

把 OpenAI 兼容的嵌入请求（`input` 字符串或数组，可选 `dimensions` / `encoding_format`）转发到 `protocol_types` 包含 `openai-embeddings` 的上游。入口与 `/v1/chat/completions` 使用同一条模型解析链（密钥绑定、配额、路由策略、候选集），再转发到 `<url>/embeddings`，请求体只把 `model` 替换为解析出的上游 `model_id`。

- **协议守卫**：只接受 `openai-embeddings` 模型；chat 或决策模型在该入口的候选集里被协议族过滤，返回 `400 no available upstream model for this model`，不会到达上游。
- **响应**：`Content-Type: application/json`，状态码透传；只有 2xx 响应体的顶层 `model` 会回显为下游服务模型名，非 2xx 的上游错误体逐字原样透传。不支持流式。
- **限流、熔断与降级**：与 `/v1/chat/completions` 同一套 60 秒窗口桶（Org、有效用户/项目、密钥层级桶——分组限流与并发上限沿活跃组树继承——密钥 × 下游服务模型、选中的上游模型与并发上限）。嵌入请求没有输出 token，TPM 预留只按估算输入（不叠加默认输出预留）；fallback 候选只保留同一协议族（嵌入）。
- **计费**：嵌入模型默认 `billing_mode: input_only`；200 响应的用量行记 `completion_tokens = 0`、`total_tokens = prompt_tokens`，响应体里的 `usage` 仍保持上游原值。上游未返回 `usage` 时，provider 按输入文本估算兜底。

```bash
curl http://127.0.0.1:8080/v1/embeddings \
  -H "Authorization: Bearer sk-ag-your-data-plane-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"text-embedding-3-small","input":"hello world"}'
```

### POST /v1/images/generations（生图模型）

把 OpenAI 兼容的文生图请求（`prompt` 必填；`size` / `quality` / `n` / `response_format` 等按上游原生语义填写）转发到 `protocol_types` 包含 `openai-images` 的上游。入口与 `/v1/chat/completions` 使用同一条模型解析链（密钥绑定、配额、路由策略、候选集），再请求 `<url>/images/generations`，请求体只把顶层 `model` 替换为解析出的上游 `model_id`。

- **验收基线**：只保证 `POST {base}/images/generations` 路径、鉴权头/自定义头与响应字节透传，不承诺上游属于 gpt-image 系还是 dall-e-2/3 系。不做形态归一：`size` / `quality` / `output_format` / `response_format` 不做枚举校验，不做 `url` ↔ `b64_json` 转换，参数按上游原生语义填写。上游 `url` 按**含 `/v1`** 登记（与 `openai-embeddings` 同口径，见 §9「上游 URL 拼接规则」）。
- **协议守卫**：只接受 `openai-images` 模型；chat / 决策 / 嵌入模型在该入口的候选集里被协议族过滤，返回 `400 no available upstream model for this model`，不会到达上游。`strategy_decision.go` 既有的 non-chat 短路（请求没有 `messages`）同样对生图请求生效，不会发起决策调用。
- **响应**：`Content-Type: application/json`，状态码透传，**响应体逐字节原样写回**（不回显 `model`、不重编码 `data[].b64_json`、不 `sanitizeUsage`）；非 2xx 的上游错误体原样透传。不支持流式；不暴露 `/v1/images/variations`（图片编辑由独立的 `/v1/images/edits` 入口承接）；不加无版本别名。
- **限流、熔断与降级**：与 `/v1/chat/completions` 同一套 60 秒窗口桶（Org、有效用户/项目、密钥层级桶——分组限流与并发上限沿活跃组树继承——密钥 × 下游模型、选中的上游模型与并发上限）；生图请求没有输出 token，TPM 预留只按 `prompt` 估算输入（UTF-8 字符数 / 4，向上取整，至少 1；不叠加默认输出预留）。fallback 候选只保留 `openai-images` 协议族。
- **计费**：生图模型默认 `billing_mode: input_only`；仅 2xx 时用量行记 `completion_tokens = 0`、`total_tokens = prompt_tokens`。上游 `usage.input_tokens` 映射 `prompt_tokens`，`output_tokens` / `total_tokens` 丢弃，`usage.cost` 存在时仍优先（上游自报成本）；上游未回 `usage`（含只回非 token 字段）时按 `prompt` 估算兜底。
- **大响应**：上游响应经 `ReadUpstreamBody`，**64 MiB** 上限；超限返回明确错误而非静默截断（多图 base64 可能触达）。`url` 与 `b64_json` 由上游决定：网关不做 URL 代理、不落盘、不续期、不做格式转换；上游返回签名 URL 时有效期由上游决定，并把 URL 当作秘密对待。
- **请求体**：默认 200 MiB（`-max-request-body-mb`）；超限返回 `413 request body too large`（不截断）。
- **不采集**：请求日志与 callback 不采集 `/v1/images/generations` 与 `/v1/images/edits`（与 `/v1/embeddings` 同口径）。

```bash
curl http://127.0.0.1:8080/v1/images/generations \
  -H "Authorization: Bearer sk-ag-your-data-plane-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-image-1","prompt":"雪地里的红狐狸"}'
```

### POST /v1/images/edits（图片编辑模型）

把 OpenAI 兼容的 `multipart/form-data` 图片编辑请求转发到 `protocol_types` 包含 `openai-images` 的上游，
出站路径 `<url>/images/edits`。入口与 `/v1/images/generations` 复用同一条准入链（密钥鉴权、模型解析、
配额、限流、fallback、`input_only` 记账），转发时重组 multipart 并只把 `model` 表单字段替换为解析出的
上游 `model_id`。

- **入站校验**：只接受 `multipart/form-data`（否则 `415`）；缺 boundary 或 multipart 解析失败 → `400`；
  `model` 必须是恰好一个、无 filename 的非空表单字段（否则 `400`）；`stream=true`（含 `TRUE` / `1` / `t`）→ `400`。
  `prompt` 可缺失；`n` 原样透传给上游，网关不按张数做配额/限流估算（配额预占只按 `prompt` 文本
  估算），非数值或 `NaN` 等值网关不拦截，由上游校验；`image` / `image[]` / `mask` / `markup`
  等字段的必填、互斥与内容校验完全交给上游。重复字段、filename 与 part `Content-Type` 逐字节保留，
  不强制把 `image` 改成 `image[]`；自定义头不能覆盖重新生成的 boundary。
- **响应**：`Content-Type: application/json`，状态码透传，**响应体逐字节原样写回**；非 2xx 错误体原样透传。
  不支持流式，不做 `url` ↔ `b64_json` 转换，不做上游形态归一，不预检上游是否支持编辑。
- **计费**：`input_only`；仅 2xx 时记 `completion_tokens=0`、`total_tokens=prompt_tokens`。上游
  `usage.input_tokens` 映射 `prompt_tokens`，`usage.cost` 优先；上游未回 `usage` 时按表单 `prompt`
  估算兜底（UTF-8 字符数 / 4，向上取整，至少 1），与准入预占同口径。
- **上限**：请求体沿用 `-max-request-body-mb`（默认 200 MiB），超限 `413`；上游响应经 `ReadUpstreamBody`，
  上限 64 MiB。
- **不采集**：请求日志与 callback 不采集 `/v1/images/edits`（与 `/v1/images/generations` 同口径），
  不新增 `aigatectl` 命令。

```bash
curl http://127.0.0.1:8080/v1/images/edits \
  -H "Authorization: Bearer sk-ag-your-data-plane-key" \
  -F "model=gpt-image-1" \
  -F "image[]=@soap.png" \
  -F 'prompt=把它改成吉卜力风格'
```

### POST /v1/rerank（重排模型）

把 Cohere 兼容的重排请求（`query` + `documents`，可选 `top_n` / `return_documents` / `rank_fields` 等）转发到 `protocol_types` 包含 `cohere-rerank` 的上游。入口与 `/v1/chat/completions` 使用同一条模型解析链（密钥绑定、配额、路由策略、候选集），再请求 `<url>/rerank`，请求体只把顶层 `model` 替换为解析出的上游 `model_id`。

- **协议守卫**：只接受 `cohere-rerank` 模型；chat / 决策 / 嵌入 / 生图模型在该入口的候选集里被协议族过滤，返回 `400 no available upstream model for this model`，不会到达上游。`strategy_decision.go` 既有的 non-chat 短路（请求没有 `messages`）同样生效，不会发起决策调用。
- **请求与响应**：原始请求字节直传，只替换顶层 `model` 字符串区间，`query` / `documents` / `top_n` 与未知字段（含大整数）保持原样。2xx 响应只把顶层 `model` 回显为下游服务模型名，`results`、`usage`、`provider` 等其余字节原样透传；2xx 但 `results` 为空或缺失也照常透传（该判定只属于连通性探测）；非 2xx 的上游错误体逐字透传。不支持流式；不提供 `/v2/rerank`、无版本别名；不接护栏。
- **限流、熔断与降级**：与 `/v1/chat/completions` 同一套 60 秒窗口桶（Org、有效用户/项目、密钥层级桶——分组限流与并发上限沿活跃组树继承——密钥 × 下游模型、选中的上游模型与并发上限）；重排请求没有输出 token，TPM 预留只按 `query` + `documents` 文本估算（字符串文档取自身、对象文档只取 `text`，忽略 `image`；UTF-8 字符数 / 4，向上取整，至少 1；不叠加默认输出预留）。fallback 候选只保留 `cohere-rerank` 协议族。
- **计费**：重排模型默认 `billing_mode: input_only`；仅 2xx 时用量行记 `completion_tokens = 0`、`total_tokens = prompt_tokens`。上游 `usage.input_tokens`（优先）/ `prompt_tokens` / `total_tokens` 映射输入 token；`usage.cost > 0` 作为上游自报成本；`search_units` 不落库、不参与计价；上游未回 token 字段时按 `query` 与文档文本估算兜底。响应体 `usage` 保持上游原值。
- **大请求/大响应**：请求体默认 200 MiB（`-max-request-body-mb`），超限返回 `413 request body too large`（不截断）；上游响应经 `ReadUpstreamBody`，上限 64 MiB，超限返回明确错误。
- **不采集**：请求日志与 callback 不采集 `/v1/rerank`（与 `/v1/embeddings` 同口径）。
- **手动添加模型**：上游登记 `protocol_types: ["cohere-rerank"]`、`url` 含 `/v1`，再挂到服务模型；控制台中需手动选择 `cohere-rerank`，因为上游发现的 `mode` 不含 `rerank`。

```bash
curl http://127.0.0.1:8080/v1/rerank \
  -H "Authorization: Bearer sk-ag-your-data-plane-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"rerank-v3","query":"什么是网关？","documents":["一个代理","一个 LLM 网关"],"top_n":2}'
```

### POST /v1/audio/speech（语音合成模型）

把 OpenAI 兼容的语音合成请求（`model`、`input`、`voice`、`response_format`、`speed`、`stream_format` 等按上游原生语义填写）转发到 `protocol_types` 包含 `openai-speech` 的上游。无版本别名 `POST /audio/speech` 为同一 handler；两条路径的用量行 `endpoint` 均记 `/v1/audio/speech`。出站路径 `<url>/audio/speech`（`url` 须含 `/v1`，见 §9「上游 URL 拼接规则」）。入口复用 `/v1/chat/completions` 同一条准入链（密钥鉴权、模型绑定、递归路由、候选过滤、配额、限流、熔断/fallback）。

- **鉴权与管线**：`Authorization: Bearer sk-ag-…` → 读取 JSON 请求体（非法 JSON 或非对象 400 `invalid json body`；请求体上限 `-max-request-body-mb`，默认 200 MiB，超限 413 `request body too large`）→ 模型解析（KindSpeech 候选过滤、配额预检）→ 协议守卫（只接受 `openai-speech`，否则 400 `model type %s does not support speech synthesis`；跨族模型更早在候选集被过滤，返回 400 `no available upstream model for this model`）→ 配额准入 → 限流准入 → 转发/fallback → 记账。
- **参数原样透传、不做归一**：网关只读取路由与计量辅助字段：`input`（非字符串/缺失按空串计费）、`response_format`、`speed` 与顶层是否出现 `stream_format` 键（任意值即视为调用方已指定）。`voice`、`response_format` 枚举、`speed` 范围等全部由上游校验，网关不校验。`speed` 省略等价 1.0；显式非数值或不在 [0.25, 4.0] 视为无效（不参与时长折算，回退事件 `output_tokens` / 0）。
- **请求改写**：只把顶层 `model` 替换为解析出的上游 `model_id`（逐字节区间替换保留其余字段，缺失时追加）；网关注入用量 SSE 时再追加 `stream_format: "sse"` 并加请求头 `Accept-Encoding: identity`。
- **上游用量 SSE 注入与解码**（逐 attempt 按 target 当前生效价目判定）：target 为 token 口径（`base.input_character_nanos == 0`）、任一 token 价（`input_nanos` / `output_nanos` / `input_audio_nanos` / `output_audio_nanos`）> 0 且调用方未指定 `stream_format` 时，网关注入 `stream_format: "sse"` + `Accept-Encoding: identity`；上游返回 `text/event-stream` 时把 `speech.audio.delta` 的 `audio`（base64）解码为音频字节写给调用方（逐块 flush，`Content-Type` 按 `response_format` 映射），解码音频喂时长统计器，并从 `speech.audio.done` 读 `input_tokens` / `output_tokens` / `cost`。调用方显式指定 `stream_format`（如 `audio` 或 `sse`）时不注入、不改写请求：SSE 事件逐行原样透传并旁路解析用量，二进制音频原样透传。字符价模型（`input_character_nanos > 0`）不注入。
- **媒体类型**：`response_format` 映射 mp3→`audio/mpeg`、opus→`audio/opus`、aac→`audio/aac`、flac→`audio/flac`、wav→`audio/wav`、pcm→`audio/pcm`，缺省/未知→`audio/mpeg`；二进制音频响应优先沿用上游 `audio/*` Content-Type，否则按 `response_format` 映射；SSE 响应 `Content-Type: text/event-stream`。响应体字节**绝不重编码、不改写**（不回写合成 usage）；只设置 `Content-Type`（不复制上游其它响应头、不复制 `Content-Length`）；流式逐块 flush。
- **响应形态**：调用方指定 `stream_format: "sse"` → SSE 原样透传并旁路解析用量；二进制音频（默认或 `stream_format: "audio"`）→ 原样流式透传并测算时长；网关注入的 SSE → 解码回音频流给调用方，并按 `speech.audio.done` 计量。
- **计量与计费**：
  - 字符口径（`base.input_character_nanos > 0`）：`input_characters × base.input_character_nanos`，完成侧不计费。输入字符数按最终记账 target 的 `Provider` 判定：`"openai"` 取 `input` 的 Unicode 码点数（**含空白**）；其它 provider 名去空白后计数。
  - token 口径（否则）：`prompt_tokens` 来自上游 SSE 用量事件（`input_tokens`）；`completion_tokens = completion_audio_tokens = floor(音频时长秒 × speed × 20)`（时长来自 mp3/opus/aac/flac/wav/pcm 流式容器测算；时长不可得或 speed 无效时回退事件 `usage.output_tokens` / 0）；`total_tokens = prompt_tokens + completion_tokens`。提示 token 固定按 `base.input_nanos`；输出音频 token 按 `base.output_audio_nanos`，为 0 回退 `base.output_nanos`。
  - 音频计价全部按价目快照的**基础价**平铺：**不参与 `peak_hours` 峰谷与 `rates` 扩展费率档位**；音频 token 价为 0 回退同名文字 token 价。上游 `usage.cost > 0` 仍按 `use_upstream_cost` 优先；汇率折算、价目纠错重算与配额成本规则沿用既有逻辑；音频模型 `usage_quantity` 保持 0。
- **限流、熔断与降级**：与 `/v1/chat/completions` 同一套 60 秒窗口桶（Org、有效用户/项目、密钥层级、密钥 × 下游模型、选中的上游模型与并发上限；分组限流与并发上限沿活跃组树继承）。准入预占输入 token（`input` 为字符串时取 UTF-8 字符数 / 4 向上取整至少 1，缺失或非字符串为 0）与输入字符数（字符串时取含空白码点数，缺失或非字符串为 0），无输出预留；成本预占按 target 当前生效价目的字符价/token 价估算。fallback 候选只保留 `openai-speech` 协议族；已向客户端写出 2xx 字节后禁止 fallback；429/5xx 在未写响应前可切换候选。决策策略既有的 non-chat 短路同样生效（无 `messages` 不发起决策模型调用）。
- **记账与偏差**：仅 2xx 产生用量；非 2xx 原样透传状态码、`Content-Type` 与上游错误体（≤1 MiB 缓冲）并记状态行。SSE 沿用尾帧门：记账成功才放行最后一个完整事件（失败丢弃终态）。**二进制音频流直通，无法扣终态帧**：记账在流结束后执行，失败时无法改写已发出的 200 响应，只记录服务端结构化告警 `logger.Error("audio usage loss alert", "error_category", "audio_usage_record_failed", ...)`（不新增重试表、flag 或 503——显式偏差）。缓冲结果（非 2xx）先记账成功再写响应，记账失败经 `writeUsageRecordError` 返回 503 且不写响应。流式已写 2xx 后中途错误按 200 记部分用量并记告警。
- **不接入与不承诺**：不接护栏；请求日志（requestlog）与日志回调（Langfuse/OTLP）不采集音频入口；不采集 Agent 提示词（仅请求头参与 Agent 识别）；不做上游形态归一、参数语义校验或响应重编码；不做 Gemini 或其它厂商原生音频协议转换；不做 `/v1/audio/translations`。
- **上限**：请求体 `-max-request-body-mb`（默认 200 MiB）；上游响应流式透传（无 `ReadUpstreamBody` 上限）；非 2xx 错误体上限 1 MiB。

```bash
curl http://127.0.0.1:8080/v1/audio/speech \
  -H "Authorization: Bearer <SK_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"model":"tts-1","input":"你好世界","voice":"alloy","response_format":"mp3"}' -o out.mp3
```

### POST /v1/audio/transcriptions（语音转写模型）

把 OpenAI 兼容的 `multipart/form-data` 语音转写请求转发到 `protocol_types` 包含 `openai-transcriptions` 的上游；出站路径 `<url>/audio/transcriptions`（`url` 须含 `/v1`）。无版本别名 `POST /audio/transcriptions` 为同一 handler；两条路径的用量行 `endpoint` 均记 `/v1/audio/transcriptions`。

- **鉴权与入站校验**：`Authorization: Bearer sk-ag-…`；读取原始 body（请求体上限 `-max-request-body-mb`，默认 200 MiB，超限 413 `request body too large`）。`Content-Type` 非 `multipart/form-data` → 415 `unsupported media type: multipart/form-data required`；缺 boundary、缺收尾 boundary 或 multipart 格式非法 → 400 `invalid multipart form body`。按 part 顺序遍历：`model` 必须恰好出现一次且为无 filename 的非空文本表单字段（缺失/重复/文件型/空值 → 400 `model is required as a single multipart form field`）；`response_format` 与 `stream`（表单值 `true`/`1`，大小写不敏感，视为流式）由网关读取；`file` 文件 part 边读边喂时长嗅探器（wav/mp3/flac/ogg 可识别，其余时长未知），不缓存独立副本；其余 part 在解析表单中丢弃但原样保留在原始 body 中。
- **转发**：按 part 顺序重组 multipart，只把 `model` 表单字段值替换为解析出的上游 `model_id`；其余 part 字段名、顺序、filename、part `Content-Type` 与文件字节逐字节保留；出站 `Content-Type` 重新生成 boundary。fallback 换目标时用入站原始 body 与 boundary 重新重组。
- **管线与守卫**：模型解析按 KindTranscription 过滤候选；协议守卫只接受 `openai-transcriptions`（`400 model type %s does not support audio transcription` 是第二道防线——跨族模型更早被候选过滤，返回 400 `no available upstream model for this model`）；转发前做配额准入与密钥限流准入。限流桶与熔断/fallback 同 `/v1/chat/completions`；fallback 只保留 `openai-transcriptions` 协议族，429/5xx 未写响应前可切换，已向客户端写出 SSE 后禁止 fallback。准入预占固定输入 1 token 与上传文件嗅探出的音频秒数（最小正输入值满足预占封顶规则，无输出预留）；秒价/字符价成本预占按 target 当前生效价目估算。决策策略 non-chat 短路同样生效。
- **响应**：上游状态码透传，**响应体字节绝不改写**（不写回合成 usage）。上游给了 `Content-Type` 就原样保留；缺失时按 `response_format` 兜底（text/srt/vtt → `text/plain`，其余 → `application/json`）。非 2xx 上游错误体按 64 MiB 上限完整缓冲后原样透传并记状态行。
- **流式**：表单 `stream=true`（或 `1`）走流式上游调用。上游 200 且 `Content-Type: text/event-stream` 时 SSE 行原样透传（遇 `data: [DONE]` 写出后补事件分隔空行并立即结束，不再等上游关闭），旁路解析 `transcript.text.done` 的 `usage`；响应 `Content-Type: text/event-stream`。上游忽略 `stream`（2xx 非 SSE）或返回非 200 的 2xx 时按非流式缓冲路径处理（仅 200 解析用量）。非 2xx 走缓冲错误路径并允许 fallback。SSE 沿用尾帧门：记账成功才放行最后一个事件。
- **计量与计费**：仅 2xx 产生用量。JSON/SSE 的 `usage` 解析：usage 对象中的 `input_tokens` / `output_tokens` / `total_tokens`（缺省按两者之和）与 `input_token_details.audio_tokens`（缺省 0）存在时总会读取；`usage.type == "duration"` 且 `seconds > 0` 时读取 `seconds`；`usage.cost > 0` 作为上游自报成本（`use_upstream_cost` 口径）。时长回退优先级：usage duration 秒数 → 响应顶层 `duration` → SRT/VTT 文本时间戳（仅当响应 Content-Type 包含 `text` 时；`hh:mm:ss[.,]mmm` 取最大）→ 上传文件容器时长；无任何时长按 0。**上传文件时长只用于记账，不写回响应。** 计价模式选择：有 token 用量（`prompt_tokens > 0` 或 `completion_tokens > 0` 或 `prompt_audio_tokens > 0`）且价目声明了任一 token 价（`input_nanos` / `output_nanos` / `input_audio_nanos` / `output_audio_nanos` > 0）→ token 口径：输入音频 token 按 `base.input_audio_nanos`（为 0 回退 `base.input_nanos`），其余提示 token 按 `base.input_nanos`，输出 token 按 `base.output_nanos`；否则按秒口径：`round(秒数 × rate)`，`rate` 优先 `base.output_second_nanos > 0`，否则 `base.input_second_nanos > 0`，否则 0（秒价均为 0 时秒口径费用为 0；秒数非法或非正时费用为 0）；两套都声明且响应带 token 用量时 token 优先；只配秒价时响应给的 token 不覆盖秒价。音频计价全部按基础价平铺（不参与 `peak_hours` / `rates`）；`input_audio_seconds` 记录最终采用的时长秒（0 表示未知）。
- **记账与偏差**：非流式（含流式上游返回非 SSE）先同步记账成功再写状态码、`Content-Type` 与响应体；记账失败经 `writeUsageRecordError` 返回 503 且不写响应。流式已写出响应后的记账失败只记录结构化告警 `logger.Error("audio usage loss alert", "error_category": "audio_usage_record_failed", ...)`（尾帧门按既有语义丢弃终态），不返回 503。流式中途错误/中止用已解析字段与上传文件时长记部分用量（按秒模型有上传时长保底；token 模型无 done 时 tokens 为 0）。
- **不接入与不承诺**：不接护栏；请求日志与日志回调不采集音频入口；不做 `/v1/audio/translations`、不做 Gemini 或其它厂商原生协议转换、不做异步音频作业；上传文件时长解析限定 wav/mp3/flac/ogg。
- **上限**：请求体 `-max-request-body-mb`（默认 200 MiB）；非 2xx 与 2xx 缓冲响应体上限 64 MiB。

```bash
curl http://127.0.0.1:8080/v1/audio/transcriptions \
  -H "Authorization: Bearer <SK_TOKEN>" \
  -F "model=whisper-1" \
  -F "file=@audio.mp3" \
  -F "response_format=json"
```


### 批处理 API（POST /v1/batches、GET /v1/batches、GET /v1/batches/{batch_id}、POST /v1/batches/{batch_id}/cancel）

把 OpenAI 兼容的批处理请求做一层薄转发：先以 `sk-ag-` 数据面密钥鉴权，解析出唯一一条上游模型行，
再把四个端点转发到该上游的 `<base>/batches`。网关不落批次状态、不改写批次 ID 与响应体；上游状态码与
响应体（含非 2xx 错误体）逐字节原样写回。四个端点各有规范路径、无版本别名与带 `provider` 段的别名，
共 12 条路由，共用同一组 handler 与端点契约。`provider` 指上游模型行的 `ai_model.provider` 键
（例如 `openai`），只作路由信息，绝不参与上游路径拼接。

| 方法 | 路径 | 上游请求 |
|------|------|----------|
| POST | `/v1/batches` | `POST <base>/batches` |
| POST | `/batches` | 同上 |
| POST | `/{provider}/v1/batches` | 同上 |
| GET | `/v1/batches` | `GET <base>/batches` |
| GET | `/batches` | 同上 |
| GET | `/{provider}/v1/batches` | 同上 |
| GET | `/v1/batches/{batch_id}` | `GET <base>/batches/{escaped}` |
| GET | `/batches/{batch_id}` | 同上 |
| GET | `/{provider}/v1/batches/{batch_id}` | 同上 |
| POST | `/v1/batches/{batch_id}/cancel` | `POST <base>/batches/{escaped}/cancel` |
| POST | `/batches/{batch_id}/cancel` | 同上 |
| POST | `/{provider}/v1/batches/{batch_id}/cancel` | 同上 |

- **鉴权**：只接受 `Authorization: Bearer sk-ag-…`；缺失、不存在、已禁用或已过期的密钥返回 401。
  入站请求头一律不透传。出站使用该上游凭据（`Authorization: Bearer …`）与非覆盖式自定义头，经 SSRF
  校验、固定 60 秒超时发出，不重试、不 fallback、不熔断。
- **上游选择**：创建 JSON 顶层的 `model`（优先）或所有端点的 `?model=` 走既有只读解析链
  （下游名/别名 → 密钥绑定 → 候选集与路由策略 → 凭据可用）。无 `model` 时按 `provider` 路径段，
  在该密钥可见的下游模型里按「下游模型 ID 升序 → 每个下游内 `(priority, upstream_id)` 顺序」
  确定性选取首个 `provider` 相等且凭据可用的上游行。两者都没有 → 400 `model or provider is required`；
  两者同时给出但解析出的 provider 不一致 → 400 `provider does not match model`；无命中 → 400
  `no available upstream model for this provider`。绝不绕过密钥授权做全局扫描，也不提供环境变量凭据兜底。
- **协议守卫**：`model` 路径与仅 `provider` 路径都只放行 `openai-completions` / `openai-responses`
  上游；选中其它协议一律在出站前返回 400 `unsupported upstream protocol for batches`，不访问上游。
  不新增协议适配器，不按 `ModelType` 派生批次路径或鉴权头。
- **仅 provider 的 down 候选与落点漂移**：down（下游）候选不做扁平扫描，而是经 `resolveRouter`
  递归下钻（沿用环/深度守卫），因此 down 子树的落点由该子树自己的路由策略决定。策略选中的落点
  provider 不匹配时，整个 down 候选顺延到下一个候选，不在子树内二次挑选。创建、列表、查询、取消
  使用同一算法，凭据与配置不变时落点稳定；凭据可用性（或策略选择）变化会让后续调用落到别的上游，
  从而看到不同的批次集合。这种漂移沿用既有候选顺延口径，不新增歧义拒绝错误码。
- **请求体、查询参数与请求头**：创建要求 JSON 对象；删除 `model` 与 `custom_llm_provider` 后重新编码，
  `input_file_id`、`endpoint`、`completion_window`、`metadata` 及未知字段原样转发。列表只透传
  `after` 与 `limit`（`limit` 必须是单值正整数，非法或重复 → 400 `invalid limit`；`model` 与其余
  查询键一律剔除）；查询与取消不透传查询参数、忽略客户端请求体。`batch_id` 为单段路径值，转发前经
  `url.PathEscape` 转义。出站 `Content-Type: application/json` 只在创建（唯一带 body 的端点）设置；
  取消是空 POST，不带该头。入站请求体沿用 `-max-request-body-mb`（默认 200 MiB），上游响应经
  `ReadUpstreamBody` 限 64 MiB。
- **响应**：上游状态码与 `Content-Type` 原样透传，响应体逐字节原样写回（含上游 4xx/5xx 错误体）；
  不回显 `model`、不改写 `usage`。上游连接/读取失败与 SSRF 拦截返回 502
  `failed to connect to LLM backend`。
- **不接入**：配额、限流、护栏、fallback、用量/成本记账、请求日志与 callback 采集均不接入，
  也不做 WebUI 展示。

下面四个 `curl` 示例后给出示例上游响应体；网关不生成、也不改写这些响应体。

**创建** —— `POST <base>/batches`：

```bash
curl http://127.0.0.1:8080/v1/batches \
  -H "Authorization: Bearer sk-ag-your-data-plane-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"down-batch","input_file_id":"file-1","endpoint":"/v1/chat/completions","completion_window":"24h"}'
```

```json
{"id":"batch_1","status":"validating"}
```

**列表** —— `GET <base>/batches`（provider 别名，`after` / `limit` 白名单）：

```bash
curl "http://127.0.0.1:8080/openai/v1/batches?after=batch_0&limit=20" \
  -H "Authorization: Bearer sk-ag-your-data-plane-key"
```

```json
{"object":"list","data":[],"has_more":false}
```

**查询** —— `GET <base>/batches/{escaped}`（无版本别名 + `?model=` 选路）：

```bash
curl "http://127.0.0.1:8080/batches/batch_1?model=down-batch" \
  -H "Authorization: Bearer sk-ag-your-data-plane-key"
```

```json
{"id":"batch_1","status":"completed"}
```

**取消** —— `POST <base>/batches/{escaped}/cancel`（空 POST，忽略客户端 body）：

```bash
curl -X POST "http://127.0.0.1:8080/v1/batches/batch_1/cancel?model=down-batch" \
  -H "Authorization: Bearer sk-ag-your-data-plane-key"
```

```json
{"id":"batch_1","status":"cancelling"}
```

网关侧错误沿用 §1 的统一错误体；上游错误体则原样透传，不套网关错误体：

| 状态码 | `error.message` | 触发条件 |
|--------|------------------|----------|
| 401 | `missing API key` / `invalid API key` | 未带 Bearer 密钥；密钥不存在、已禁用或已过期 |
| 400 | `model or provider is required` | `model` 与 `provider` 路径段都没有 |
| 400 | `provider does not match model` | 解析出的上游 provider 与路径段 `provider` 不一致 |
| 400 | `no available upstream model for this provider` | 无 provider 相等且凭据可用的上游行 |
| 400 | `unsupported upstream protocol for batches` | 选中上游非 `openai-completions` / `openai-responses` |
| 400 | `invalid json body` | 创建体不是 JSON 对象 |
| 400 | `invalid limit` | `limit` 不是单值正整数 |
| 413 | `request body too large` | 创建体超过 `-max-request-body-mb` |
| 502 | `failed to connect to LLM backend` | 上游连接/读取失败、响应超限或 SSRF 拦截 |

**边界**：

- 网关不落批次状态、不编码批次 ID：列表、查询、取消必须再次带上与创建时相同的 `provider` 路径段
  或 `?model=`。不同上游的同名批次 ID 不区分，列表只反映单个选中上游的批次，不做跨上游聚合。
- 不代管文件：`input_file_id` 原样转发，须是上游自己的文件 ID；不支持 `/v1/files`。不支持自定义
  模型头（如各类 `x-*-model`）；`custom_llm_provider` 不作为选路参数（出现时仅从创建体删除）。
- `url.PathEscape` 会转义 `/` 等路径分隔符，但保留 `..`：`batch_id=".."` 会以单段 `..` 到达上游，
  网关侧不会造成多段路径注入；上游是否自行归一化点段属于上游行为。

### POST /v1/decisions 与 POST /v1/systemone（决策模型）

决策模型不生成文本，只回答「有类型的问题」并返回概率。网关同时开放两种协议入口，
任一入口都能落到任一上游格式（跨协议由网关翻译）：

| 入口 | 协议 | 上游 `protocol_types` 取值 | 说明 |
|------|------|-------------------|------|
| `POST /v1/decisions`（别名 `POST /decisions`） | OpenAI Decisions | `openai-decisions` 或 `systemone` | `input` + `questions` 数组 |
| `POST /v1/systemone`（别名 `POST /systemone`） | TypeSafe System One | `systemone` 或 `openai-decisions` | `state` + `questions` 对象 |

两条入口都**不支持流式**：请求体出现 `stream: true` 直接返回 `400`。

这两条入口（以及 `decision` / `llm` 策略发起的内部调用）**不接入**限流；
`/v1/chat/completions`、`/v1/messages`、`/v1/responses`、`/v1/embeddings`、`/v1/images/generations`、`/v1/images/edits`、`/v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/rerank`、`/v1/tools/search`、`/v1/tools/fetch`、`/{provider}/v1/tools/search` 与 `/{provider}/v1/tools/fetch` 接入（其中 Tools 路由仅使用 Org / 用户 / 密钥层桶与并发上限，见 §2「429 限流」）。

#### 请求：OpenAI Decisions 形态

```bash
curl -X POST http://127.0.0.1:8080/v1/decisions \
  -H "Authorization: Bearer sk-ag-xxx" -H "Content-Type: application/json" \
  -d '{"model":"luna","input":"Customer wrote: I was charged twice.",
       "questions":[{"type":"predicate","name":"is_refund","instructions":"Refund request?"},
                    {"type":"choice","name":"dept","instructions":"Team?",
                     "choices":[{"value":"billing"},{"value":"technical"}]},
                    {"type":"score","name":"frustration","instructions":"How angry?",
                     "levels":[{"label":"calm"},{"label":"angry"}]}]}'
```

| 字段 | 规则 |
|------|------|
| `model` | 必填，必须是该密钥绑定的模型名 |
| `input` | 必填；字符串，或 `{role, content}` 消息数组（content 为字符串或 `input_text` / `input_image` part） |
| `questions` | 1..128 项；`type` 为 `predicate` / `choice` / `score` / `box`；`name` 缺省按序号 |
| `questions[].choices` | 2..255 项，`value` 为字符串或布尔，且互不重复 |
| `questions[].levels` | 2..10 项，`label` 必填 |
| `safety_identifier` | 可选；仅在 `openai-decisions` 上游生效，落到 `systemone` 上游返回 400 |

#### 请求：System One 形态

```bash
curl -X POST http://127.0.0.1:8080/v1/systemone \
  -H "Authorization: Bearer sk-ag-xxx" -H "Content-Type: application/json" \
  -d '{"model":"jev","state":"Customer wrote: I was charged twice.",
       "questions":{"is_refund":{"type":"noul","instructions":"Refund request?"},
                    "dept":{"type":"choice","instructions":"Team?","criteria":{"billing":"","technical":""}},
                    "frustration":{"type":"score","instructions":"How angry?","criteria":["calm","angry"]}}}'
```

| 字段 | 规则 |
|------|------|
| `state` | 必填；字符串、对象或数组 |
| `questions` | 对象，1..128 个 key（**key 的顺序即答案顺序**）；`type` 为 `noul` / `choice` / `score` / `box` |
| `questions[].criteria` | choice：1..255 个 key；score：1..10 个字符串 |
| `images` / `assets` | 可选；`assets` 无法翻译到 `openai-decisions` 上游，跨协议时返回 400 |

两种入口的 `type` 互不通用：在 `/v1/decisions` 上写 `noul`、在 `/v1/systemone` 上写
`predicate` 都会返回 400，并提示应使用的等价类型。

#### 响应

响应永远与**入口**协议一致：

- `/v1/decisions`：`answers` 为数组，顺序与请求 `questions` 一致，每项带 `name` 与 `type`；
- `/v1/systemone`：`answers` 为对象，key 与请求 `questions` 一致。

两边都保留上游 `usage`（`input_tokens` / `output_tokens` / `total_tokens`）。上游拒答时：
OpenAI 入口返回 `{"type":"refusal","name":...}`；System One 上游的 422 `decision_refused`
原样透传到客户端。

#### 跨协议映射

| 概念 | OpenAI Decisions | System One |
|------|------------------|------------|
| 上下文 | `input`（字符串或消息数组） | `state`；消息数组按 `\n\n` 拍平成字符串 |
| 二元判断 | `predicate` → `probability` | `noul` → `noul` |
| 多选 | `choices[{value,description}]`（value 可为布尔） | `criteria{key: description}`（key 恒为字符串） |
| 打分 | `levels[{label,description}]` | `criteria: [label, ...]` |
| 框选 | `box` | `box` |

有损字段一律 400，不静默丢弃：`assets`（→ OpenAI）、`safety_identifier`（→ System One）、
`input` 里非 `user` / `system` / `developer` 角色的消息。

#### 用量计费

决策模型的 `ai_model.billing_mode` 默认 `input_only`：用量表记
`completion_tokens = 0`、`total_tokens = prompt_tokens`，响应体里的 `usage` 仍是上游原值。
显式设成 `per_token` 时按上游返回值如实记账。

### Files API 代理（`/v1/files`、`/{provider}/v1/files`）

网关把 OpenAI 兼容的 Files API 按供应商名代理到上游。文件请求是**非模型请求**：只做鉴权与
本地查行，不做模型解析、配额 / 限流、用量记账与请求日志采集。

**两种路径形式**：规范形式 `/v1/files…` 恒默认供应商 `openai`；镜像形式
`/{provider}/v1/files…` 显式选择供应商（转小写，须匹配 `[a-z0-9_-]{1,64}`）。不提供请求头
或 query 覆盖，前缀形式就是显式选择入口。共 10 条注册路由（5 个操作 × 两种路径形式）：

| 方法 | 规范路径 | 供应商前缀镜像 | 操作 |
|------|----------|----------------|------|
| POST | `/v1/files` | `/{provider}/v1/files` | 上传（multipart） |
| GET | `/v1/files` | `/{provider}/v1/files` | 列表 |
| GET | `/v1/files/{id...}` | `/{provider}/v1/files/{id...}` | 查询元数据 |
| DELETE | `/v1/files/{id...}` | `/{provider}/v1/files/{id...}` | 删除 |
| GET | `/v1/files/{id}/content` | `/{provider}/v1/files/{id}/content` | 下载原始字节 |

**鉴权**：`Authorization: Bearer sk-ag-…`（数据面密钥）。客户端的 `Authorization`、`Host`、
`Cookie` 及所有其它请求头**都不会**复制到上游；上游密钥在请求时从代表行的 `credential_id`
服务端实时解析后注入 `Authorization: Bearer <secret>`（空密钥不注入鉴权头）。目标 scheme/host
只来自 `ai_model.url`，经 `NormalizeChatBaseURL` 归一化，出站一律走既有 SSRF 防护（URL 校验、
拨号重解析、重定向校验）。

**供应商选择**：在该供应商启用的 `model_type=up` 行中，按 `id` 升序取第一条 `protocol_types`
含 `openai-completions` 或 `openai-responses` 的行作为代表行。无行、无兼容协议行、非法供应商名
统一返回 400 `provider not configured or does not support files`，不区分原因以免枚举配置。

**上传**：`POST` 要求 `Content-Type: multipart/form-data` 且带 boundary。multipart 字段
`file`（文件字节）与 `purpose`（字符串）由上游负责校验：网关不解析、不校验字段，整个请求体
（连同保留 boundary 的 `Content-Type`）逐字节透传。上传体整块读到内存，上限沿用
`-max-request-body-mb`（默认 200 MiB，超限 413）；不实现流式上传，不写本地 / 临时文件。

**列表**：`GET /v1/files`（或镜像）接受 `purpose`、`after`、`limit` 查询参数；原始 query 串原样
附到上游 URL，供应商特有的参数（如 `api-version`）同样透传。

**查询 / 删除**：`GET` / `DELETE` 按 `file_id` 操作。ID 按 `/` 分段逐段 `url.PathEscape` 后拼接，
因此支持多段 ID（如 `files/abc`）；空段、`.`、`..` 一律 400 `invalid file id`。`DELETE` 命中
以 `/content` 结尾的 ID 也按 400 `invalid file id` 拒绝。

**内容下载**：`GET /v1/files/{id}/content` 返回**原始字节**，不做 JSON 包装。响应体经 `io.Copy`
分块流式写回；只复制 `Content-Type`、`Content-Length`、`Content-Disposition`、`ETag`、
`Last-Modified`、`Cache-Control` 响应头（不复制 `Set-Cookie`、`Connection`、
`Transfer-Encoding`、`Authorization` 等）。上游成功与任意非 2xx 状态码、白名单头与错误体
原样透传；不受 64 MiB 响应体上限约束，不落盘。响应体写出途中失败（头已写出）只记结构化日志
并关闭连接，不再追加错误体。

**共享命名空间（既定口径，不是越权缺陷）**：网关不做任何归属判断。所有有效 `sk-ag-` 密钥
共享**同一供应商账号的整个文件命名空间**，任一密钥都可查询 / 下载 / 删除任意 `file_id`。
网关不保存文件索引，**客户端须自行保管 `file_id`**（来自上传响应或上游列表 / 控制台）。
需要按密钥隔离文件的场景不应启用该入口。

**错误码表**（网关自身错误；上游状态按上文原样透传）：

| 状态 | 触发 | 文案 |
|------|------|------|
| 401 | 缺失 / 无效 / 过期的数据面密钥 | `missing API key` / `invalid API key` |
| 400 | 非 multipart 上传、非法 provider、非法 `file_id` | `invalid multipart request` / `provider not configured or does not support files` / `invalid file id` |
| 413 | 上传体超过 `-max-request-body-mb` | `request body too large` |
| 500 | 查库等内部错误 | `internal server error` |
| 502 | 出站传输失败、凭据不可用 | `failed to connect to LLM backend` / `upstream credential unavailable` |
| 上游状态 | 上游返回任意状态 | 上游状态码 + 白名单头 + 响应体原样透传 |

**内置 OpenAPI MCP 服务器**：内嵌 OpenAPI 快照同时也是内置 MCP 服务器的规格。8 个非 multipart
Files 操作（列表 / 查询 / 内容 / 删除 × 两种路径形式）成为 `data-plane` 组工具；2 个 multipart
上传按既有 multipart 判定跳过。调用以调用方密钥身份在进程内派发，密钥级 `AllowedTools`
在列举期与调用期都复核，`DELETE` 操作与只读操作适用同一套工具授权口径。

```bash
# 上传（规范形式，默认供应商 openai）
curl http://127.0.0.1:8080/v1/files \
  -H "Authorization: Bearer sk-ag-your-data-plane-key" \
  -F "purpose=assistants" \
  -F "file=@./report.pdf"

# 带过滤条件列表，显式指定供应商
curl "http://127.0.0.1:8080/openai/v1/files?purpose=assistants&limit=20" \
  -H "Authorization: Bearer sk-ag-your-data-plane-key"

# 下载原始字节与按 file_id 删除
curl http://127.0.0.1:8080/v1/files/file-abc/content \
  -H "Authorization: Bearer sk-ag-your-data-plane-key" -o report.pdf
curl -X DELETE http://127.0.0.1:8080/v1/files/file-abc \
  -H "Authorization: Bearer sk-ag-your-data-plane-key"
```

### DeepSeek Tools API 代理（`/v1/tools/search`、`/v1/tools/fetch`）

网关按供应商名把 DeepSeek Tools API（网页/图片搜索与网页抓取）代理到上游。这两个入口是**非模型端点**：
只做 `sk-ag-` 鉴权、供应商代表行查询、配额/限流准入、按次计费与用量记账；**不校验密钥的模型绑定与
允许模型白名单**（未绑定任何模型、或白名单不含任何模型的密钥同样可调用），不做模型解析、模型路由、
候选重试/fallback/熔断、护栏、Agent 上下文改写、会话/轮次识别、Agent UA 识别、请求日志插件采集与
Langfuse/OTLP 回调。

**两种路径形式**：规范形式 `/v1/tools/…` 恒默认供应商 `deepseek`；镜像形式 `/{provider}/v1/tools/…`
显式选择供应商（路径段转小写，须匹配 `[a-z0-9_-]{1,64}`；不匹配时由根兜底返回 404）。不存在请求头或
query 覆盖，前缀形式就是显式选择入口。共 4 条注册路由：

| 方法 | 规范路径 | 供应商前缀镜像 | 操作 |
|------|----------|----------------|------|
| POST | `/v1/tools/search` | `/{provider}/v1/tools/search` | 网页/图片搜索（返回结构化 `results`） |
| POST | `/v1/tools/fetch` | `/{provider}/v1/tools/fetch` | 单个网页抓取（返回 `title` 与 Markdown `content`） |

**鉴权**：`Authorization: Bearer sk-ag-…`（数据面密钥，精确的 `Bearer ` 前缀）。缺失返回
`401 missing API key`；密钥不存在、已禁用、已过期或其属主用户不存在/已禁用返回 `401 invalid API key`。
不接受 `x-api-key` 头或 Cookie。

**管理端配置前置条件**

1. 登记一条 `protocol_types: ["custom-passthrough"]` 的供应商上游模型行（`POST /admin/provider-models`）：
   `provider: "deepseek"`、`model_id` 取任意非空标识（例如 `"tools"`）、`url` 写
   `https://api.deepseek.com` 或 `https://api.deepseek.com/v1`、`credential_id` 指向工具凭据、
   `currency: "CNY"`（`unit_price_nanos` 按该行币种计价），并保持 `enabled: true`。按既有行为，创建
   `custom-passthrough` 上游行还会自动创建下游服务模型与 `/custom/<provider>-<model_id>` 入口（例如
   `/custom/deepseek-tools`）；工具路由不隐藏、不修改该行为，两者共用同一行配置。
2. 为该行绑定凭据，密钥项写成**完整头值**：
   `[{"key":"Authorization","value":"Bearer <DeepSeek API Key>","location":"header"}]`（`value` 必须是完整的
   `Authorization: Bearer <DeepSeek API Key>`，不能只写裸密钥；`location` 省略即 `header`）。网关按头
   字面量注入，同名客户端头被覆盖。若已有凭据只保存裸密钥（普通对话模型的常见格式），请为工具行另建凭据
   或在该凭据追加对应条目，否则上游会收到缺少 `Bearer ` 的鉴权头而被拒绝。`credential_id: 0` 时不注入
   任何上游鉴权头。
3. 通过 `POST /admin/provider-models/{id}/prices` 为该行追加一份**当前生效**的 `per_call` 价目，例如：
   `{"pricing_mode":"per_call","unit_price_nanos":"5000000","currency":"CNY","effective_at":"<不晚于当前时刻的 RFC 3339>"}`。
   `5000000` 纳元 = 0.005 元/次（官方 1,000 次 5 元）；search 与 fetch 共用同一代表行的同一份价目。
   转发前必须存在 `effective_at <= now` 的最新快照且其 `pricing_mode` 为 `per_call`；否则返回
   `503 tools pricing is not configured` 且不转发、不记账（免费也必须显式配置 `unit_price_nanos: "0"` 的
   `per_call` 价目；`field` 模式价目不适用于工具路由）。币种与平台结算币种不同时按既有汇率快照换算，
   缺汇率时模型币种金额照记、平台金额记 0 并告警。

**供应商选择与目标 URL**：在该供应商启用的 `model_type=up` 行中，按 `id` 升序取第一条 `protocol_types`
含 `custom-passthrough` 的行作为代表行（停用行跳过；同供应商多条时取第一条）。无代表行（含只有其它协议
行）或代表行 base URL 无法解析时返回 `400 provider not configured or does not support tools`，不区分
原因以免枚举配置。目标地址 =
`NormalizeChatBaseURL(ai_model.url)` + `/tools/search` 或 `/tools/fetch`，客户端原始 query 串原样附上。
`NormalizeChatBaseURL` 去掉尾 `/`，若路径已以 `/v<数字>` 版本段结尾则保留，否则补 `/v1`；因此
`https://api.deepseek.com` 与 `https://api.deepseek.com/v1` 都归一为 `https://api.deepseek.com/v1`，
目标分别为 `https://api.deepseek.com/v1/tools/search` 与 `.../tools/fetch`。只保留 base URL 的
scheme/host/path（query、fragment 与 userinfo 不进入出站目标）。

**转发与响应**

- 请求方法固定 `POST`。请求体不读取、不解析、不校验字段（`type`/`query`/`image`/`region`/`count` 等
  范围由 DeepSeek 校验），不缓冲、直接流式原样转发并保留 `Content-Length`（chunked 保持 chunked），
  **不套用** `-max-request-body-mb` 上限；上游自己的限制（如请求体过大返回 413）原样透传回客户端。
- 客户端请求头复制到上游时剔除：逐跳头（`Connection` 及其中列出的头名、`Proxy-Connection`、
  `Keep-Alive`、`Proxy-Authenticate`、`Proxy-Authorization`、`TE`、`Trailer`、`Transfer-Encoding`、
  `Upgrade`）、`Authorization`、`x-api-key`、`Cookie`、`Accept-Encoding` 与 `Host`。其余头
  （`Content-Type`、自定义业务头等）原样转发；凭据头按字面量注入并覆盖同名头。
- 出站复用既有 SSRF 防护（URL 级校验 + 拨号重解析），只发一次请求、不重试、不 fallback、**不跟随重定向**；
  客户端断开时取消上游请求。目标 host 只能来自库内 `ai_model.url`，客户端无法通过路径、请求头或 query
  控制上游地址。
- 响应：上游状态码原样写回；响应头剔除逐跳头与 `Content-Length` 后逐项复制（保留多条 `Set-Cookie`）；
  响应体分块读取、逐块写回并 `Flush`，**不改写响应字节**，不整段缓存（仅计费判定器保留少量流式状态）。
  上游任意状态（含 3xx、4xx、5xx 与错误体）原样透传；上游自身 QPS 超限的 429 也原样透传。响应写出或上游
  读取失败只记结构化日志，不追加错误体。
- 网关自身错误用统一 `ErrorResponse`（`{"error":{"message","type","code"}}`），上游状态码、响应头与
  响应体不重包装、不包裹。

**计费与用量行**

- 每次已转发到上游的调用记一条 `llm_usage_logs` 用量行（即使非 200 或未判定到结果也记）：归属
  `sk-ag-` 密钥属主（`APIKeyID`、`UserID`、`GroupID`）与代表行（`ProviderModelID` 为代表行 ID、
  `ServiceModelID` 固定为 `0`、`Model` 为代表行 `model_id`、`Provider` 为代表行 `provider`）；
  `Endpoint` 固定记规范端点 `/v1/tools/search` 或 `/v1/tools/fetch`（前缀镜像同），`StatusCode`、
  `Latency`、`CreatedAt` 照记；`UsageQuantity` 记 1 或 0；token 各列与音频各列恒为 `0`；
  `CountTowardQuota` 为 `true`。
- 仅在以下条件同时成立时记 `UsageQuantity=1` 并按次计费：
  - 上游 HTTP 状态为 `200`，且响应 `Content-Type` 为 JSON（`application/json` 或
    `application/*+json`，忽略媒体类型参数与大小写）；
  - Search：响应 JSON 顶层字段 `results` 是**非空数组**；
  - Fetch：响应 JSON 顶层字段 `content` 是**去空白后非空**的字符串。
- 其余情况（非 200、非 JSON 响应、200 但空数组/空字符串/缺字段/非 JSON、响应中途截断且尚未确认）记
  `UsageQuantity=0`、费用 `0`（仍记一行用量）。判定为流式增量扫描：确认条件成立后立即停止扫描，其余
  字节直接透传；响应中途读取失败时，若中断前已确认则仍记 1 次。
- 费用：`UsageQuantity=1` 时由代表行 `per_call` 价目算出 `CostVendorNanos = unit_price_nanos × 1`
  （模型币种）与 `CostPlatformNanos`（按汇率折算平台结算币种），并写入 `PriceID`、`Currency`、
  `FXRateMicros`、`PricingSource=computed`；`UsageQuantity=0` 时费用为 0。
- 扣费归属为密钥的属主用户/分组与密钥本身；管理端与用户端用量看板按既有口径统计费用。网关没有预付余额
  钱包，费用通过 `llm_usage_logs` 与配额/价目口径体现。记账使用脱离请求取消的上下文与独立超时，客户端
  断开也完成记账且不重复记账。

**配额与限流**

- 处理顺序：鉴权 → 代表行与按次价目预检 → 配额预占 → 密钥限流预占 → 凭据解析 → 单次转发 → 流式写回 →
  记账与结算。任一前置失败都不转发、不记账；已预占的配额与限流租约退回。未转发成功（前置失败或传输失败）
  不记用量行。
- 配额：复用标准 `admitQuota` 准入。工具流量的 token 估算与入账恒为 `0`；站点配额单位为 `cost` 时，
  cost 规则在准入前按 `per_call` 单价精确估算平台币种费用（`unit_price_nanos × 1` 折算），超限返回
  `-quota-exceeded-status`（默认 429，可配 403）并带 `Retry-After` 与 `unit`（`token` / `cost`，金额
  规则另带 `currency`）字段。站点 `quota_unit=token` 时 token 桶不被推高，但既有桶已满
  （`used+reserved >= limit`）仍会被拒绝；代表行的 `ai_model.quota_day`（token 桶）同口径。要按费用
  拦截工具消费，必须把站点配额单位设为
  `quota_unit=cost`。
- 限流：复用密钥级 RPM / TPM / 并发上限与 Org / 用户层桶（TPM 预留沿用下限 1 token）；因
  `ServiceModelID=0`，密钥 × 下游模型桶不适用；不做上游模型级桶、熔断与降级链。未配置限流规则时不
  拦截；限流或并发拒绝恒为 429 并带 `Retry-After`。上游账号级 QPS 超限的 429 原样透传给客户端。

**错误码表**（网关自身错误；上游状态码、去逐跳头后的响应头与响应体按上文原样透传）：

| 状态 | 触发 | 文案 |
|------|------|------|
| 400 | 无启用的 `custom-passthrough` 代表行，或代表行 base URL 无法解析 | `provider not configured or does not support tools` |
| 401 | 缺失 / 无效 / 禁用 / 过期的数据面密钥 | `missing API key` / `invalid API key` |
| 404 | 供应商前缀段不匹配 `[a-z0-9_-]{1,64}`（根兜底未命中） | 标准 404 `404 page not found`（非 `ErrorResponse`） |
| 429/403 | 配额超限（状态码取 `-quota-exceeded-status`，带 `Retry-After`） | `Global token quota exceeded` / `Group token quota exceeded` / `Model daily token quota exceeded` / `User token quota exceeded` / `Key token quota exceeded`（响应体另带 `unit`/`currency`） |
| 429 | 密钥限流或并发超限（恒为 429，带 `Retry-After`） | `Org rate limit exceeded (rpm\|tpm)` / `User rate limit exceeded (rpm\|tpm)` / `Key rate limit exceeded (rpm\|tpm)` / `Max parallel requests exceeded` |
| 500 | 查库（代表行/价目查询等）内部错误 | `internal server error` |
| 502 | 凭据不存在 / 禁用 / 解密失败 / 无有效条目 | `upstream credential unavailable` |
| 502 | 上游请求构造或传输失败（DNS、连接、TLS、超时等） | `upstream request failed` |
| 503 | 无生效价目，或最新生效价目不是 `per_call` | `tools pricing is not configured` |
| 503 | 配额基础设施失败且未 fail-open（既有） | `Quota check temporarily unavailable` |
| 上游状态 | 上游返回任意状态（含 200 / 3xx / 4xx / 5xx） | 上游状态码 + 去逐跳头后的响应头 + 响应体原样透传 |

不适用 413：网关不限制工具请求体大小；上游自己的 413 原样透传。上游返回的 429 也原样透传，不是网关限流。

**内置 OpenAPI MCP 服务器**：内嵌 OpenAPI 快照同时也是内置 MCP 服务器的规格。4 个 Tools 操作
（`post_v1_tools_search`、`post_v1_tools_fetch`、`post_provider_v1_tools_search`、
`post_provider_v1_tools_fetch`）成为 `data-plane` 组工具；调用以调用方密钥身份在进程内派发，
密钥级 `allowed_tools` 在列举期与调用期都复核。经 MCP 调用 Tools 同样遵循上述鉴权、配额、按次计费与
凭据口径。

```bash
# 文本搜索（规范形式，默认供应商 deepseek）
curl http://127.0.0.1:8080/v1/tools/search \
  -H "Authorization: Bearer sk-ag-your-data-plane-key" \
  -H "Content-Type: application/json" \
  -d '{"type":"text","query":"AIGate 是什么","count":5}'

# 抓取网页，显式指定供应商
curl http://127.0.0.1:8080/deepseek/v1/tools/fetch \
  -H "Authorization: Bearer sk-ag-your-data-plane-key" \
  -H "Content-Type: application/json" \
  -d '{"url":"https://api-docs.deepseek.com/"}'
```

### A2A Agent 数据面

管理面登记的 Agent（见 §3.16）通过 `/a2a/{name}` 对外提供。路由始终注册；数据面只会
访问已启用的 Agent。

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/a2a/{name}/.well-known/agent-card.json` | 改写后的 Agent 卡片（新版发现路径） |
| GET | `/a2a/{name}/.well-known/agent.json` | 同一张卡片，旧版发现别名 |
| POST | `/a2a/{name}` | A2A JSON-RPC 2.0 转发；请求体上限 8 MiB |

- 以数据面密钥（`sk-ag-…`）鉴权：`x-api-key` 优先，其次 `Authorization: Bearer`。
  缺少 token 返回 `401 missing API key`；密钥不存在、已禁用或已过期，或其属主用户不存在、已禁用，
  返回 `401 invalid API key`（过期时另发一次 `key.expired` 事件）。401 响应带 `WWW-Authenticate: Bearer` 认证挑战。
- 密钥必须通过 `api_key_agents` 被授予该 Agent（通过 §3.3 密钥的 `agents` 字段写入），
  否则返回 `403 agent is not available to this key`。未登记或已停用的 Agent 返回
  `404 agent not found`。`POST /a2a/{name}` 的 401 / 403 / 404 与 500 使用 JSON-RPC 2.0
  错误对象（`error.code = -32010`，`id = null`），卡片发现端点仍用统一错误结构。
  `-32010` 位于 A2A 0.3 §8.2 / 1.0 §9.5 为实现自定义保留的 `-32000`~`-32099` 区段，
  表示「网关在转发前拒绝请求」。
- 卡片按每次请求改写，形状由登记时得到的协议版本决定（主版本 ≥ 1 为 A2A 1.0，否则为 0.3）：
  接口一律指向 `{scheme}://{host}/a2a/{name}`，安全方案换成 `AIGateApiKey` bearer，移除上游
  `signatures`。0.3 卡片输出 `url` / `preferredTransport` / `protocolVersion` / `security` 与
  OpenAPI 3.0 形状的 `securitySchemes`，并移除 `supportedInterfaces`；1.0 卡片输出
  `supportedInterfaces` / `securityRequirements` 与判别联合形状的 `securitySchemes`，并移除
  0.3 专属字段。`protocolVersion` 与接口版本统一规范化为 `Major.Minor`（不带 patch 段），
  `supportsAuthenticatedExtendedCard` 在 0.3 卡片中强制为 `false`。网关以 `r.TLS`/`r.Host`
  推导 scheme/host，不信任 `X-Forwarded-*`。
- 卡片端点返回 `ETag`（卡片内容哈希）与 `Cache-Control: private, max-age=300`；用
  `If-None-Match` 命中时返回 `304 Not Modified`。
- `POST /a2a/{name}` 把 JSON-RPC 信封转发到发现时选定的上游 JSON-RPC 地址。上游状态码与响应体
  （含 SSE）原样透传；响应带 `X-AIGate-Request-Id`，与 `agent_calls.request_id` 一致。
  非法 JSON-RPC 信封或超限请求体由网关返回 JSON-RPC 错误体，而非统一错误结构。
- 版本协商：空的 `A2A-Version` 按 `0.3` 解释；与接口声明版本（`Major.Minor`）不匹配时返回
  `400 Bad Request` 与 `error.code = -32009`（`VersionNotSupportedError`），不转发到上游。
  patch 段不参与协商。全部 `A2A-*` service parameter 头（如 `A2A-Extensions`）原样透传，
  `A2A-Version` 规范化为 `Major.Minor` 后转发。
  调用异步写入 `agent_calls` 审计；保留期由 `-agent-call-retention-days` 控制
  （默认 30，`0` = 永久保留）。

### 自定义 API 透传（`/custom/{name}` 与 `/custom/{name}/{rest...}`）

自定义 API 透传把登记为 `custom-passthrough` 协议族的上游模型暴露为**前缀镜像入口**：下游把 base URL 配成
`http://<网关>/custom/<路由名>`，`/custom/<路由名>` 之后的方法、原始转义路径、query、请求头与请求体一律
透传到上游 base URL，上游状态码、响应头与响应体（含 SSE）原样流回。它复用 `sk-ag-` 数据面密钥、密钥绑定/
白名单、配额与限流准入、价目快照、用量账本与费用记账；**不做**协议解析/转换与 `model` 改写、护栏、Agent
上下文改写、记忆注入、会话/轮次识别、请求日志插件采集与 Langfuse/OTLP 回调。

**入口与路由名**

| 方法 | 路径 | 说明 |
|------|------|------|
| 任意 HTTP 方法 | `/custom/{name}` | 后缀为空，转发到上游 base URL 本身 |
| 任意 HTTP 方法 | `/custom/{name}/{rest...}` | `/custom/{name}` 之后的原始转义路径 `rest` 原样拼接 |

- 路由名从 `r.URL.EscapedPath()` 的 `/custom/` 后首段取出，`PathUnescape` 后必须匹配
  `^[a-z0-9][a-z0-9._-]{0,127}$` 且不能是 `.` 或 `..`；不合法按未知路由处理（`400 unknown model`）。
- 路由名按既有服务模型解析口径匹配：先按 `name_key`（`name` 转小写、`/` 与 `:` → `-`），再按全局别名
  （同样归一化）匹配；同时执行密钥绑定（含 `service_model_id: 0` 通配绑定）、分组/成员允许模型白名单与
  服务模型启用状态检查。未知或停用路由 `400 unknown model`；密钥未绑定或白名单拒绝
  `400 model not allowed for this key`；没有启用的 custom 候选 `400 no available upstream model for this model`。
- 自动服务模型：`POST /admin/provider-models` 创建 `custom-passthrough` 上游模型时仍按 `(provider, model_id)`
  自动创建服务模型（名 `provider/model_id`）与 `auto_created=true` 候选边；`name_key` 归一化后入口名为
  `provider-model_id`。例如 `provider: "acme"`、`model_id: "pipelines"` 的自动服务模型名为 `acme/pipelines`，
  入口为 `/custom/acme-pipelines`。也可手工创建服务模型并挂 custom 叶子候选；服务模型改名或添加全局别名即
  改入口名。`custom-passthrough` 服务模型及其别名**不出现在 `/v1/models`**（`/v1beta/models*` 同样只列
  chat 协议族候选）。
- 上游模型：`protocol_types: ["custom-passthrough"]`（**单元素**协议，只能手工登记；发现、协议探测与连通性
  探测均不支持它）。`url` 是上游 **base URL**，不套用对话协议的 `/v1` 归一化与尾路径拼接；创建/更新时
  校验为绝对 `http(s)` URL、host 非空、无 userinfo/query/fragment，否则 `400`。目标地址 = 上游 base URL
  去掉末尾 `/` 的路径 + `rest`（保留原始转义，如 `%2F`、`%20`），query 原样取客户端 `RawQuery`。
- 已知限制：Go `ServeMux` 会在到达处理前对非规范路径（`//`、`..` 段）做 301 规范化，这类路径本期不支持。

**鉴权与请求头**

- 鉴权头依次取 `x-api-key`、`Authorization: Bearer`；缺失 `401 missing API key`，密钥不存在/禁用/过期
  `401 invalid API key`；不接受 Cookie。
- 客户端请求头复制到上游时剔除：逐跳头（`Connection` 及其中列出的头名、`Proxy-Connection`、`Keep-Alive`、`Proxy-Authenticate`、
  `Proxy-Authorization`、`TE`、`Trailer`、`Transfer-Encoding`、`Upgrade`）、`Authorization`、`x-api-key`、
  `Accept-Encoding` 与 `Host`。其余头（`Content-Type`、`Cookie`、自定义业务头等）原样转发。
- 上游凭据：`credential_id=0` 时不注入任何上游头；否则每次请求实时读取凭据，把所有 `location=header`（或空
  location）的 `{key, value}` 按**头字面量**注入（`key` 为头名、`value` 为完整头值，如
  `Authorization: Bearer xxx`），同名客户端头被凭据覆盖。凭据不存在、已禁用、解密失败或无有效条目（key 或
  value 为空）返回 `502 upstream credential unavailable` 且不转发。
- 上游模型行上的模型级 `custom_http_headers` 与 `compat_options.upstream_headers` 对自定义路由**不注入**
  （管理端填写不报错，但无效果）。

**转发、响应与错误**

- 候选选择：只保留 `custom-passthrough` 协议族的启用叶子 `up` 候选（**不接受 `down` 候选、不递归下钻**），
  按既有候选顺序 `(priority, upstream_id)` 取**第一个**；**不执行服务模型路由策略**（simple-shuffle、关键词、
  LLM、决策、成本等策略均不生效），不做重试、fallback 与熔断。管理端 `POST /admin/service-models/{id}/preview`
  对 custom 服务模型按同样顺序返回首个 custom 叶子候选（`cause=custom_priority`）。预览请求体仍须是 JSON 且包含 `api_key_id`，仅 `request` 对象在自定义路由下可省略。
- 请求体：不读取、不解析、不缓冲，直接以流式作为上游请求体转发并保留 `Content-Length`（chunked 保持 chunked）；
  不套用 `-max-request-body-mb` 上限。
- 响应：状态码原样写回；响应头剔除逐跳头与 `Content-Length` 后逐项复制（保留多条 `Set-Cookie`）；响应体分块
  读取、逐块写回并 `Flush`（SSE 不等缓冲）。上游非 2xx（含 3xx）同样原样透传，**3xx 不自动跟随**
  （`Location` 原样返回；客户端若自行按绝对地址跳转将绕过网关）。
- 出站复用数据面 SSRF 防护（URL 级校验 + 拨号重解析）但不跟随重定向，只发一次上游请求；客户端断开时取消
  上游请求，但已产生的用量仍通过脱离取消的上下文记账；响应写出失败只记结构化日志，不追加错误体。
- 网关自身错误用统一 `ErrorResponse`：鉴权 401；路由名非法/未知/停用/未绑定/无候选 400；配额超限使用
  `-quota-exceeded-status`（默认 429，带 `Retry-After` 与 `unit`/`currency`）；限流或并发超限 429（带
  `Retry-After`）；无生效价目 503；凭据不可用、上游不可达或库中 base URL 无法解析（上游配置错误）502；
  入库等其它网关错误 500。上游返回的状态码、响应头与响应体不重包装。

**计价（`custom-passthrough` 价目）**

自定义路由转发前必须存在**当前生效**的自定义价目快照：取 `effective_at <= now` 的最新一条快照，不存在或该
快照的 `pricing_mode` 为空时返回 `503 custom route pricing is not configured` 且不转发（不会回退去用更早的
自定义快照）。免费路由也必须显式配置
`unit_price_nanos: "0"` 的价目。价目快照字段：

| 字段 | 类型 | 含义 |
|------|------|------|
| `pricing_mode` | string | `per_call`（按次固定价）或 `field`（按响应字段提取数量计价）。 |
| `unit_price_nanos` | string | 每次调用或每单位数量的纳元单价（模型币种，`^[0-9]+$` 十进制字符串；`"0"` 表示免费）。 |
| `usage_field` | string | 仅 `field` 模式：点号分隔的对象键/数组下标路径（如 `usage.total_tokens`、`data.0.credits`），每段非空；纯数字段按数组下标处理，不支持含 `.` 的键名、通配或完整 JSONPath。 |
| `usage_aggregate` | string | 仅 `field` 模式：SSE 多帧命中时的聚合口径，`last`（默认，取最后一个命中值）或 `sum`（逐帧求和）；普通 JSON 只有一个值，两种口径等价。 |

- 自定义模型的价目只允许上述字段：`base`、`rates` 与非 `{}` 的 `peak_hours` 一律返回 `400`；`per_call` 不允许
  `usage_field`/`usage_aggregate`，`field` 必填 `usage_field`。快照落库时 `base` 全为 0、`rates` 为空、
  `peak_hours` 固定为 `{}`；模型的 `enable_peak_pricing` 与 `use_upstream_cost` 对自定义路由不生效。
- 费用：`vendor_nanos = unit_price_nanos × quantity`（int64 饱和并告警）；随后按既有汇率快照折算到平台结算
  币种，记 `cost_vendor_nanos` / `cost_platform_nanos` / `Currency` / `PriceID` / `PricingSource=computed`，
  缺汇率时保留模型币种金额、平台金额记 `0` 并告警。
- 只对上游 **2xx** 计费：`per_call` 的数量恒为 `1`；`field` 模式从响应提取数量。上游 3xx 与其它非 2xx 状态
  不解析、数量记 `0`、费用 `0`，仍记一条用量行（金额 0）。
- `field` 提取规则（按上游响应 `Content-Type` 忽略参数与大小写分类）：
  - `application/json` 或 `application/*+json`：响应体边透传边写入提取缓冲，整段上限 **8 MiB**；结束时若是
    合法 JSON 则取字段，超限或非合法 JSON 视为未命中。
  - `text/event-stream`：按行解析 `data:` 行（支持多行 `data` 以换行符拼接、空行结束事件；忽略 `:` 注释
    与 `event:`/`id:` 字段；`[DONE]` 忽略），每个事件数据尝试解析 JSON 并取字段；单事件数据上限 **1 MiB**，
    超限跳过该事件；流结束处理未以空行收尾的最后事件。
  - 其它 `Content-Type` 不提取（视为未命中）。
  - 命中的值必须是 JSON number 且为非负整数（`12`、`12.0` 视为有效；字符串、布尔、负数、小数、`null`、
    超出 int64 均按未命中）；`0` 是有效命中值（数量 0、费用 0，且不告警）。
  - `last` 每次命中覆盖结果；`sum` 逐帧饱和相加，多帧累计超出 int64 时按 int64 上界计费；单次命中值超出 int64 不算命中（数量 0）。
- 2xx 但字段未命中（含非 JSON、非法值、缓冲超限、SSE 始终未出现）时数量记 `0`、费用 `0`，并记一条结构化
  告警日志 `custom usage field not found`（字段 `route`/`status`/`content_type`）；不改写响应，也不阻断转发。
- 价目纠错（单模型与模型组的 `/correct`）对自定义价目返回 `400 custom pricing does not support correction`；
  调价只能追加新快照，不对历史自定义用量做按价重算。

**准入、配额、限流与记账**

- 处理顺序：鉴权 → 路由解析/绑定/白名单 → 候选选择 → 配额预占 → 密钥限流预占 → 生效价目检查 → 凭据解析 →
  单次转发 → 响应流式写回 → 记账与结算。任一前置失败都不转发、不收费。
- 配额：复用 `quota.ReserveRequest`；自定义入口的 token 估算为 `0`，成本估算由计价口径给出——`per_call` 精确
  等于单价的平台币种金额（可准确预占与拦截），`field` 数量响应后才知道、估算为 `0`（准入只检查当前已用未达上限，
  最终按实际数量结算，可能小幅超出配额）。
- **`quota_unit=cost` 注意事项**：自定义流量的 token 列恒记 `0`，不会推高 token 用量；当站点 `quota_unit=token`
  时，token 规则仍按既有 `ReserveRequest` 语义参与准入——**若所在配额桶已被占满（`used+reserved >= limit`），
  该自定义请求仍会被拒绝**，但估算为 0 的本次请求不会在未满时新增占用。模型日配额（`ai_model.quota_day`，token
  桶）同口径：自定义请求不推高该桶，但桶已满时仍拒绝。**要按费用拦截自定义消费，必须把站点配额单位设为
  `quota_unit=cost`**，让 Org/Group/User/Key 的 cost 规则累计平台结算币种费用。
- 限流：复用密钥级 RPM/TPM/并发上限与密钥 × 服务模型 RPM 限流；自定义流量 token 估算与入账为 `0`，TPM 预留
  沿用下限 1 token（与实时入口一致），因此 TPM 规则几乎不会触发。自定义入口不做上游模型级 RPM/TPM 桶、熔断
  与降级链（单候选单次尝试）。
- 用量行：`ProviderModelID`/`ServiceModelID` 指向选中的上游与服务模型，`Model` 记上游 `model_id`，`Provider`
  记上游 `provider`，`Endpoint` 固定记 `/custom`（不把路由名写入端点列），`StatusCode`、`Latency`、`CreatedAt`
  照记；token 各列恒为 `0`；`UsageQuantity` 记计费数量（`per_call` 2xx 为 1、`field` 2xx 为提取数量、其余为 0）；
  `CountTowardQuota` 为 true；非 2xx 也记一行（金额 0）。记账使用脱离请求取消的上下文与独立超时，客户端断开
  也完成记账。
- 管理端用量明细 `GET /admin/usage/logs` 与导出 `GET /admin/usage/export`（JSON 与 CSV）增加只读字段 `usage_quantity`（CSV 列顺序末尾现为 `usage_quantity,input_characters,prompt_audio_tokens,completion_audio_tokens,input_audio_seconds`）；`GET /api/user/usage/logs` 的用户安全字段不含该列；日聚合不新增数量维度。
- 不接护栏、请求日志采集、回调、会话/轮次识别；自定义流量不参与既有推理入口的候选列表。

**管理面与 CLI**

- `POST/PUT /admin/provider-models` 与模型组接口的 `protocol_types` 接受单元素 `custom-passthrough`；URL 校验
  如上。模型组更新把 `protocol_types` 切到 `custom-passthrough` 时逐行校验组内每个变体现有的 `url`，任一行非法
  返回 `400` 并回滚整次更新；向 `custom-passthrough` 模型组新增变体时同样校验变体 `url`（非法返回 `400`）。
  连通性探测返回 HTTP 200 `ok:false`（`error_kind=network_unreachable`，消息说明
  `connectivity probe is not supported for custom-passthrough protocol ...`，不发起上游请求）；`discover` 对
  `model_type=custom-passthrough` 返回 `400 model_type=custom-passthrough is not supported for model discovery`；
  `probe-protocols` 只探测三种对话协议且不会推断自定义协议。
- 价目接口：`POST /admin/provider-models/{id}/prices`（与模型组价目接口）按上述字段校验；`GET` 价目列表与模型
  `current_price` 返回 `pricing_mode`、`unit_price_nanos`、`usage_field`、`usage_aggregate`；纠错返回 400。
- 控制面路由未变，故 `aigatectl` **没有新增命令或 flag**：`aigatectl provider-models create/update` 与
  `aigatectl prices create` 仍以 `--data` 原样提交 JSON（协议取值 `custom-passthrough`、新价目字段都在 JSON 内）。

## 3. 管理面

所有 `/admin/*` 路由都要求 `Authorization: Bearer <ADMIN_TOKEN>`，且该 token 属于
`role=admin` 或 `role=group_admin` 用户。全局路由（设置写入、模型、凭据、webhook、护栏、
MCP 服务器、Agent、全局用量/审计（`GET /admin/usage/summary` 除外）、分组的创建与删除、分组与项目管理员任命）
仅允许 `admin`，`group_admin` 访问会得到 `403 insufficient role`；`GET /admin/settings` 与
`GET /admin/usage/summary` 例外，是部门作用域读取接口（见 §3.7、§3.6）。部门范围路由还接受 `group_admin`，
并把目标限制在其绑定的分组及其全部子分组内：`GET /admin/settings`（只读三字段投影）、
`GET /admin/usage/summary`、`GET/PUT /admin/user-groups`、
`GET /admin/user-groups/{id}`、`GET /admin/user-groups/{id}/quota`、分组成员增删、
`GET /admin/users`、`PUT /admin/users/{id}`、
`GET /admin/service-models`（只读）、`/admin/projects*`、`/admin/quota-requests*`（仅按路由分组精确匹配，见 §3.18）
以及密钥相关路由（仅属主为范围内的项目）。范围外目标按不存在响应（`GET /admin/usage/summary` 例外：缺少或越界的 `group_id` 返回 403
`group must be within your scope`）。`project_admin` token 不具备任何管理面访问权限，访问任意
`/admin/*` 路由都返回 `403 insufficient role`。路径 `{id}` 必须为正整数；非数字或 0 返回
`400 invalid <model|credential|key|user|group|project|webhook|service model|target|quota request> id`。目标不存在返回
`404 <model|credential|key|user|group|project|webhook|service model|target> not found`。

`401` 与 `403` 的语义见附录「鉴权失败语义」。

上游模型（§3.1）与下游服务模型（§3.11）是同一张 `ai_model` 表的两类行，由 `model_type`
（`up` | `down`）区分，并经由两条按它过滤的资源路径提供。上游行的 `ai_model.protocol_type`
列保存协议集合（JSON 字符串数组；`down` 行为空串），管理面模型响应把它输出为数组字段
`protocol_types`，并带只读的 `kind`。
同时还会返回由协议族派生的只读 `mode`：上游模型响应与服务模型列表返回它，单资源服务模型响应省略。

### 3.1 上游模型

**上游供应商模型**是一行可直连的上游部署：供应商 + 单凭据 + 单上游 `model_id`；它与下游服务模型
（§3.11）共用同一张 `ai_model` 表，由 `model_type` 区分（上游行 `up`，下游行 `down`），一行
只能是其一。管理面保留两条资源路径（`/admin/provider-models` 与 `/admin/service-models`），各自
按 `model_type` 过滤同一张表。模型对象的字段（`/admin/provider-models*` 路由返回 `kind: "up"` 的行）：

> **软删除**：本节资源的删除接口均为逻辑删除——行保留在库中（`deleted_at` 记删除时间），不是物理删除，可由运维恢复。

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `kind` | string | 只读资源种类：本资源为 `up`（§3.11 的下游服务模型响应返回 `down`）。两者共用 `ai_model`。 |
| `provider` | string | 自由标签。 |
| `model_id` | string | 发给上游的模型标识。 |
| `model_name` | string | 展示名。 |
| `url` | string | 上游基础地址。 |
| `credential_id` | integer | 引用的凭据 ID；`0` 表示未引用。 |
| `protocol_types` | string[] | 上游协议集合（落库为 `ai_model.protocol_type` 的 JSON 字符串数组）：取值 `openai-completions`、`anthropic-messages`、`openai-responses`、`openai-decisions`、`systemone`、`gemini-generate-content`、`openai-embeddings`、`openai-images`、`openai-speech`、`openai-transcriptions`、`cohere-rerank`、`openai-realtime`、`gemini-live`、`custom-passthrough`。仅三种对话协议（`openai-responses`、`anthropic-messages`、`openai-completions`）允许多值，服务端去重并按该优先级排序；其它协议（含两个实时协议、两个音频协议与 `custom-passthrough`）为单元素集合。转发时按下游入口协议从集合中选择：命中入口协议则直通，否则按同一优先级选一个转换目标。同时决定 `url` 的拼接方式（见 §9「运行须知」）：`openai-speech` 请求 `<url>/audio/speech`、`openai-transcriptions` 请求 `<url>/audio/transcriptions`（`url` 须含 `/v1`）。音频协议保持 `billing_mode=per_token`（音频计价由音频基础价字段驱动）。`custom-passthrough` 的 `url` 是上游 base URL（绝对 `http(s)`、无 userinfo/query/fragment），不做 `/v1` 归一化与尾路径拼接，只经 `/custom/{name}` 前缀镜像入口转发（见 §2「自定义 API 透传」），且只能手工登记（发现、协议探测、连通性探测均不支持）。 |
| `mode` | string | 只读模型类型，由 `protocol_types` 的协议族派生：`chat`、`embedding`、`decisions`、`image`、`rerank`、`realtime`、`speech`、`transcription` 或 `passthrough`（`openai-decisions` / `systemone` → `decisions`；`openai-images` → `image`；`cohere-rerank` → `rerank`；`openai-realtime` / `gemini-live` → `realtime`；`openai-speech` → `speech`；`openai-transcriptions` → `transcription`；`custom-passthrough` → `passthrough`）。与 `GET /v1/models` 的 `mode` 同源（`/v1/models` 不列出 `custom-passthrough` 服务模型，故其取值不含 `passthrough`）。优先级 image > embedding > rerank > decisions > realtime > speech > transcription > passthrough > chat。 |
| `billing_mode` | string | 计费口径：`per_token`（默认，如实记账）或 `input_only`（completion 记 0）。决策类协议（`openai-decisions` / `systemone`）、`openai-embeddings`、`openai-images` 与 `cohere-rerank` 创建时缺省为 `input_only`；音频协议（`openai-speech` / `openai-transcriptions`）保持 `per_token`，音频计价按音频基础价字段执行，不受 `billing_mode` 影响。 |
| `custom_http_headers` | object \| null | 允许透传的头（字符串值）。 |
| `compat_options` | object | `/v1/responses` 的模型兼容选项（见 §2 `POST /v1/responses`「模型兼容选项」）；未配置时为 `{}`。 |
| `quota_day` | integer | 模型级日 token 配额；`-1` 表示不限。 |
| `rpm_limit` | integer | 该上游模型的每分钟请求数；`0` = 不限。计入独立的一组 60 秒桶（见 §2「429 限流」）。 |
| `tpm_limit` | integer | 该上游模型的每分钟 token 数；`0` = 不限。准入时预留、请求结束时按真实用量结算。 |
| `enabled` | bool | 禁用后立即不可路由。 |
| `currency` | string | 计价币种（ISO 4217）。`""` 表示未配置，该模型不参与金额记账（见 §3.10「计费与金额」）。 |
| `enable_peak_pricing` | bool | 峰谷定价开关（默认 `false`）。关闭时时段维度固定为 `""`，只使用基础价与 `period=""` 的通配费率行（忽略 `peak` / `offpeak` 行）。 |
| `use_upstream_cost` | bool | 是否优先采信上游自报的 `usage.cost`（默认 `true`）。开启且上游自报 `cost > 0` 时直接采用，不再按价目自算。 |
| `context_window` | integer | 上下文窗口 token 数；`0` 表示未配置。纯能力声明，经 `GET /v1/models` 下发。 |
| `max_output_tokens` | integer | 模型单次最多能产出的 token 数；`0` 表示未配置。纯能力声明，经 `GET /v1/models` 下发，**不参与任何强制逻辑**（输出上限只由密钥级 `max_tokens` 决定）。 |
| `supports_image` | bool | 是否支持图片输入。纯能力声明，不拦截含图请求。 |
| `effort_levels` | string[] | 支持的 `reasoning_effort` 等级，按阶梯升序归一化（`none`、`minimal`、`low`、`medium`、`high`、`xhigh`、`max`）；`[]` 表示未配置。纯能力声明，不按等级校验请求。 |
| `current_price` | object \| null | 当前生效的价目快照（`effective_at` 不晚于当前时刻的最新一条）；无价目时为 `null`。形状同价目行（含 `base`、`rates` 与 `pricing_mode` / `unit_price_nanos` / `usage_field` / `usage_aggregate`，见 §3.10）。单模型读取、列表与模型组接口均会填充，包括 `GET /admin/provider-models`。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

`api_key` **绝不**出现在任何响应中：上游模型行不保存密钥。上游密钥从 `credential_id`
的凭据首条 header 密钥实时解析（§3.2）；凭据缺失、禁用或解密失败使该候选在数据面不可用
（`slog.Warn`，顺延下一个候选）。

创建上游模型时会为它的 `(provider, model_id)` 模型组确保一个**自动创建的服务模型**，并把
组内变体作为 `auto_created=true` 的关联边挂到它下面（见 §3.11「自动创建的服务模型」）。
创建模型组、新增变体时同样会执行该 ensure。通过 `PUT /admin/provider-models/{id}` 修改
`provider` / `model_id` 按 §3.11 的重命名规则维护自动归属（旧身份仍有其他行时旧组保留自动
实例、只把该行改挂目的地实例；最后一行重命名迁移归属键；目的地 key 冲突时改挂既有目的地
实例并保留旧实例、记录 warning）。删除模型行或变体行时，先清理它自己的
`auto_created=true` 关联边；剩余手工边仍以 `409` 拒绝删除，此情形下自动服务模型保留。
否则若自动服务模型（`auto_key` 非空）的候选边归零且无其他路由以其为候选目标，则在同一事务内
级联删除该自动服务模型及其附属数据（详见 §3.11）。

#### POST /admin/provider-models

| 字段 | 类型 | 必填 | 默认值 | 说明 |
|------|------|------|--------|------|
| `provider` | string | 否 | `""` | |
| `model_id` | string | **是** | — | 去空白后必须非空。 |
| `model_name` | string | 否 | `""` | |
| `url` | string | **是** | — | 去空白后必须非空。 |
| `credential_id` | integer | 否 | `0` | 必须引用存在的凭据，否则 `400 credential <id> not found`。 |
| `protocol_types` | string[] | **是** | — | 新上游行的协议集合（写入 `ai_model.protocol_type` 列；**响应**字段同名 `protocol_types`）。单协议传单元素数组；仅 `openai-responses`、`anthropic-messages`、`openai-completions` 三种对话协议允许多元素，混合协议族或未知取值返回 `400`。服务端去重并按 Responses > Messages > Completions 排序。合法取值：`openai-completions`、`anthropic-messages`、`openai-responses`、`openai-decisions`、`systemone`、`gemini-generate-content`、`openai-embeddings`、`openai-images`、`openai-speech`、`openai-transcriptions`、`cohere-rerank`、`openai-realtime`、`gemini-live`、`custom-passthrough`。实时模型、音频模型（`openai-speech` / `openai-transcriptions`）与自定义透传模型须人工登记：协议自动探测不会推断音频/实时/自定义协议。`custom-passthrough` 为单元素协议：`url` 必须是绝对 `http(s)` base URL 且不含 userinfo/query/fragment，否则返回 `400`（见 §2「自定义 API 透传」）。 |
| `billing_mode` | string | 否 | 按 `protocol_types` 推 | `per_token` 或 `input_only`；决策、嵌入、生图与重排模型缺省为 `input_only`。 |
| `custom_http_headers` | object | 否 | 无 | 字符串值的 JSON 对象；`null` 存为空值。 |
| `compat_options` | object | 否 | `{}` | 严格校验：未知字段或越界取值返回 `400`，文案指明字段（如 `compat_options.responses_route must be one of: chat, messages`）。 |
| `quota_day` | integer | 否 | `-1` | |
| `rpm_limit` | integer | 否 | `0` | 该上游模型的每分钟请求数；`0` = 不限。负值 → `400 rpm_limit must not be negative`。 |
| `tpm_limit` | integer | 否 | `0` | 该上游模型的每分钟 token 数；`0` = 不限。负值 → `400 tpm_limit must not be negative`。 |
| `enabled` | bool | 否 | `true` | |
| `currency` | string | 否 | `""` | 计价币种，ISO 4217 三位字母（大小写不敏感，归一为大写）。否则返回 `400 currency must be a 3-letter ISO 4217 code`。 |
| `enable_peak_pricing` | bool | 否 | `false` | |
| `use_upstream_cost` | bool | 否 | `true` | |
| `context_window` | integer | 否 | `0` | 必须 `>= 0`，否则 `400 context_window must not be negative`。 |
| `max_output_tokens` | integer | 否 | `0` | 必须 `>= 0`，否则 `400 max_output_tokens must not be negative`。 |
| `supports_image` | bool | 否 | `false` | |
| `effort_levels` | string[] | 否 | `[]` | 未知取值或重复取值返回 `400`。大小写不敏感，按阶梯升序落库。 |

```bash
curl -X POST http://127.0.0.1:8080/admin/provider-models \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "provider": "zhipu",
    "model_id": "glm-5.1",
    "model_name": "GLM-5.1",
    "url": "https://open.bigmodel.cn/api/paas/v4",
    "credential_id": 1,
    "protocol_types": ["openai-completions"],
    "quota_day": -1,
    "enabled": true
  }'
```

响应 `201 Created` —— 上述模型对象。自动服务模型及 `auto_created=true` 关联边在同一事务内
写入；若默认名与既有服务模型冲突，创建仍成功，自动 ensure 跳过并记录 warning（见 §3.11）。

| 状态码 | 条件 |
|--------|------|
| 201 | 已创建。 |
| 400 | JSON 非法；`model_id` 为空；`url` 为空；`protocol_types` 非法（空、未知或混合协议族）；`custom-passthrough` 的 URL 不是合法 base URL（见 §2「自定义 API 透传」）；`custom_http_headers` 格式错误；`credential_id` 不存在；`rpm_limit` / `tpm_limit` 为负（`... must not be negative`）。 |
| 401 / 403 | 鉴权 / 授权失败。 |
| 500 | 数据库错误。 |

#### GET /admin/provider-models

响应 `200 OK`：

```json
{"models": [ /* 模型对象 */ ]}
```

无模型时数组为 `[]`。每个模型对象的 `current_price` 都会填充（当前生效的快照，或 `null`），与单模型读取一致。

#### GET /admin/provider-models/{id}

响应 `200 OK` —— 单个模型对象；不存在时 `404 model not found`。

#### PUT /admin/provider-models/{id}

局部更新：只修改请求体中出现的字段（未出现的不动）。
修改 `provider` 和/或 `model_id` 按 §3.11 的自动归属规则处理：旧身份仍有其他行时旧组保留
自动实例、只把该行改挂目的地实例；最后一行重命名迁移归属键（保留实例名与已有边）；目的地
key 已被占用时由既有目的地实例接管该行并保留旧实例、记录 warning。

| 字段 | 类型 | 说明 |
|------|------|------|
| `provider` | string | |
| `model_id` | string | 为空返回 `400`。 |
| `model_name` | string | |
| `url` | string | 为空返回 `400`。 |
| `credential_id` | integer | `> 0` 必须引用存在的凭据；`0` 解除引用。 |
| `protocol_types` | string[] | 协议集合（落库到 `ai_model.protocol_type`）。必须是合法枚举；单元素可为任意协议，多元素仅限三种对话协议；服务端去重并按 Responses > Messages > Completions 排序。最终协议含 `custom-passthrough` 时按合并后的 `protocol_types` + `url` 校验 base URL（同创建），失败返回 400 并回滚。 |
| `billing_mode` | string | `per_token` 或 `input_only`；校验同创建。 |
| `custom_http_headers` | object \| null | 对象则替换；`null` 清空。 |
| `compat_options` | object \| null | 对象则整体替换；`null` 或 `{}` 清空；校验同创建。 |
| `quota_day` | integer | |
| `rpm_limit` | integer | `>= 0`；`0` = 不限。负值 → `400 rpm_limit must not be negative`。 |
| `tpm_limit` | integer | `>= 0`；`0` = 不限。负值 → `400 tpm_limit must not be negative`。 |
| `enabled` | bool | |
| `currency` | string | ISO 4217 三位字母；`""` 清除计价币种。改动后立即失效该模型的计价缓存，且不改写已记账的历史行。 |
| `context_window` | integer | `>= 0`。 |
| `max_output_tokens` | integer | `>= 0`；纯能力声明，经 `/v1/models` 下发，不参与转发（输出长度只由密钥级 `max_tokens` 限制），`0` 表示未配置。 |
| `supports_image` | bool | |
| `effort_levels` | string[] | 整体替换；`[]` 清除。校验同创建。 |
| `enable_peak_pricing` | bool | |
| `use_upstream_cost` | bool | |

```bash
curl -X PUT http://127.0.0.1:8080/admin/provider-models/1 \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"enabled": false}'
```

响应 `200 OK` —— 更新后的模型对象。

| 状态码 | 条件 |
|--------|------|
| 200 | 已更新。 |
| 400 | JSON 非法；`model_id`/`url` 为空；`protocol_types` 非法（空、未知或混合协议族）；`custom-passthrough` 的合并 URL 非法；`custom_http_headers` 格式错误；`credential_id` 不存在；`rpm_limit` / `tpm_limit` 为负（`... must not be negative`）；id 非法；跨协议族（chat / embedding / rerank / decisions / image）改 `protocol_types`（协议）而该模型仍被下游服务模型的**手工**关联边（`auto_created=false`）引用（`upstream model is a target of N service model(s); detach it before changing protocol_types family`）。自动创建边不阻塞。 |
| 404 | 模型不存在。 |

#### DELETE /admin/provider-models/{id}

删除上游模型。同一事务内先清理由自动创建流程产生的关联边（`auto_created=true`）；若仍有
**手工**关联边引用该行，则什么都不删并返回 `409`，需先解除这些手工边。若删边后某个自动创建的
服务模型（`auto_key` 非空）的候选边归零、且没有其他路由以其为候选目标，则在同一事务内**级联
删除**该自动服务模型及其附属数据（密钥绑定、密钥级模型限流、`scope=model` 护栏绑定）；手工创建的
服务模型（`auto_key` 为空）不在此列。

删除会在同一事务内**级联**清理该模型的价目快照与费率行，即使历史 `llm_usage_logs.price_id`
引用了这些快照；用量明细行与 `ai_model_price_corrections` 纠错审计行保留。直接调用
`DELETE /admin/model-prices/{id}` 仍保留 `409` 已计费用量保护。

响应 `200 OK`：

```json
{"ok": true}
```

| 状态码 | 条件 |
|--------|------|
| 200 | 已删除；价目快照与费率行在同一事务内级联删除（即使有历史用量引用；用量与纠错审计行保留）。 |
| 400 | id 非法。 |
| 404 | 模型不存在。 |
| 409 | `provider model is referenced by N service model target(s); detach them before deleting`（自动边已排除后统计的剩余手工边）。 |

#### POST /admin/provider-models/{id}/connectivity

以最小请求（单条 user 消息，要求模型只回一个 `hello`，`max_tokens=8`）探测上游，验证地址可达、凭据有效且模型可调用。

按模型的协议族分派：生图模型（`openai-images`）退化为一次 `/v1/models` **可达性检查**，不发送真实生图请求、不产生真实计费；成功时 `reply` 为固定文案
`reachability check only: /v1/models responded, this does not guarantee image generation will succeed`
——**生图模型的连通性 = 可达性检查，不代表模型可成功出图**。其余协议族的探测口径不变。

重排模型（`cohere-rerank`）发送一次最小 `/rerank` 请求（`query: "hello"`、`documents: ["world"]`、`top_n: 1`），响应须为合法 JSON 且 `results` 非空才算成功（`reply` 为 `rerank ok`）；这是真实上游调用，**可能产生上游费用**。

实时模型（`openai-realtime` / `gemini-live`）的探测在凭据解析与任何出站请求之前**早退**：
`{"ok": false, "error_kind": "network_unreachable", "message": "connectivity probe is not supported for realtime protocol …; no request was sent, verify the model through the realtime endpoint"}`。不会向实时端点发 chat 探测请求，也不新增 `error_kind` 枚举值。

自定义透传模型（`custom-passthrough`）同样在凭据解析与任何出站请求之前早退：
`{"ok": false, "error_kind": "network_unreachable", "message": "connectivity probe is not supported for custom-passthrough protocol …; no request was sent, verify the model through the custom API route"}`；不向上游发任何请求，也不新增 `error_kind` 枚举值。

语音合成（`openai-speech`）与语音转写（`openai-transcriptions`）模型同样在凭据解析与任何出站请求之前**早退**：
`{"ok": false, "error_kind": "network_unreachable", "message": "connectivity probe is not supported for speech protocol \"openai-speech\"; no request was sent, verify the model through the corresponding audio endpoint"}`（转写同构，协议名为 `openai-transcriptions`）；不向上游发任何请求，也不新增 `error_kind` 枚举值——请用对应音频入口验证。

**探测完成时以 HTTP `200` 返回**，成功/失败体现在 body 的 `ok`：

| Body | 含义 |
|------|------|
| `{"ok": true, "latency_ms": N, "reply": "hello", "upstream_id": "…", "upstream_model": "…"}` | 成功。`latency_ms` 是完整往返毫秒数（读完响应体才计时，不是收到响应头就停），取整且至少为 `1`；`reply` 为上游真实返回的助手文本；`upstream_id`/`upstream_model` 是上游自报的请求 id 与模型名，便于和上游日志对齐。 |
| `{"ok": false, "error_kind": "…", "message": "…"}` | 失败。`error_kind` 为封闭枚举，`message` 为人类可读原因。 |

`error_kind` 取值：

| 取值 | 原因 |
|------|------|
| `network_unreachable` | DNS/连接/TLS/超时，或被 SSRF 拦截（默认兜底项）。 |
| `invalid_api_key` | 上游拒绝凭据。 |
| `forbidden` | 上游禁止该请求。 |
| `rate_limited` | 上游对探测限流。 |
| `upstream_server` | 上游返回 5xx。 |
| `upstream_client` | 上游返回其它 4xx。 |

模型没有 `credential_id` 引用时，探测不会发送 `Authorization` 头；上游若因此回 401，
`error_kind` 仍是 `invalid_api_key`，但 `message` 末尾会补一句
`no upstream API key is configured for this model ...`，提示这是本地未配置密钥而非密钥填错。
空密钥本身不判失败（本地 Ollama / vLLM 等常无需鉴权）。

出站请求复用数据面一致的 SSRF 防护：私网/回环上游默认被拒绝，显式
`-allow-private-upstreams=true`（或 `-dev`）才放行；被拦截时归类为
`network_unreachable`。上游密钥从凭据首条 header 密钥实时解析；解析失败属服务端配置问题，
按 `500` 返回而非探测结果。

路径 id 非法（`400`）、模型不存在（`404`）与凭据/密钥解析失败（`500`）走统一错误体。

| 状态码 | 条件 |
|--------|------|
| 200 | 探测完成（无论 `ok` 真假）。 |
| 400 | id 非法。 |
| 404 | 模型不存在。 |
| 500 | 凭据/密钥解析失败。 |

#### POST /admin/provider-models/discover

用一把密钥向上游查询可用模型 ID，供管理界面列出候选模型，避免手工抄写 `model_id`。

请求体：

| 字段 | 类型 | 说明 |
|------|------|------|
| `model_type` | string，必填 | `openai-completions`、`anthropic-messages`、`openai-responses`、`openai-decisions`、`systemone`、`gemini-generate-content`、`openai-embeddings`、`openai-images`、`openai-speech`、`openai-transcriptions` 或 `cohere-rerank`。不支持 `custom-passthrough`：显式返回 `400 model_type custom-passthrough is not supported for model discovery`，不发起上游请求。 |
| `url` | string，必填 | 与 `model.url` 语义一致；三种对话协议共用 BaseUrl（去掉末尾 `/`；路径以 `/v1`、`/v4` 等版本段结尾时保留该段并直接拼协议尾路径，否则先补 `/v1`），`gemini-generate-content` 是带 `/v1beta` 的 base。 |
| `api_key` | string，可选 | 直接使用（适用于尚未落库的新密钥）；保留兼容。 |
| `credential_id` | number，可选 | 改用已保存凭据的第一个 header 密钥；`0` 表示不使用凭据。 |

两种密钥来源都是可选的；同时给时以 `api_key` 为准。当 `api_key` 为空且 `credential_id` 为 `0`（或未传）时，以匿名请求上游 `/models`，不发送 `Authorization` 头。

返回沿用连通性探测的口径：探测完成时返回 HTTP `200`，成功/失败体现在 body：

| Body | 含义 |
|------|------|
| `{"ok": true, "models": ["gpt-4o", …]}` | 上游 `/models` 返回的模型 ID 列表。 |
| `{"ok": false, "error_kind": "…", "message": "…"}` | `error_kind` 与连通性探测同一枚举。 |

成功时还会返回 `model_info`：解析后的能力真值形状数组（`id`，以及可选的 `name`、
`context_window`、`max_output_tokens`、`supports_image`、`effort_levels`、`mode`），与 `models` 一一对应、
顺序一致；只包含上游确实声明过的字段，上游只给 id 时每项也只有 `id`。`models` 仍是
`string[]`，失败响应不变。解析器同时接受 DeepSeek 标准格式、能力字段格式以及
OpenAI / Anthropic / Gemini 的老形状，把各路别名归一到这一套字段。

`mode` 取自上游模型项的 `mode`（别名优先级 `mode` > `model_info.mode` > `architecture.mode`），
只保留 `chat` / `embedding` / `decisions` 三种；上游的 `evaluation` 归一为 `decisions`，
缺失或未知值省略该字段（如上游未返回 `mode` 的模型）。**discover 的 `mode` 不会返回
`image` 或 `rerank`**（上游声明的 `mode` 归一化只有这三种，与 `/v1/models` 的 `mode` 枚举不同）；
生图模型需在控制台手动选择 `openai-images` 协议，重排模型需手动选择 `cohere-rerank` 协议，语音合成/转写模型需手动选择 `openai-speech` / `openai-transcriptions` 协议。新建供应商时，控制台按此字段自动
选择模型协议：`embedding` → `openai-embeddings`，`decisions` → `openai-decisions`，其余沿用
表单选择的协议。

出站请求复用数据面 SSRF 防护：私网/回环地址默认被拒绝，显式 `-allow-private-upstreams=true`（或 `-dev`）才放行；被拦截时归类为 `network_unreachable`。

| 状态码 | 条件 |
|--------|------|
| 200 | 探测完成（无论 `ok` 真假）。 |
| 400 | `model_type`/`url` 非法、`model_type=custom-passthrough`（不支持模型发现），或正数 `credential_id` 对应的凭据没有 header 密钥。 |
| 404 | 正数 `credential_id` 不存在。 |

#### POST /admin/provider-models/probe-protocols

用 BaseUrl 与凭据探测供应商实际支持哪些对话协议端点，供控制台在添加或编辑供应商时预选协议。
只对 `openai-completions`、`anthropic-messages`、`openai-responses` 三个对话协议端点各发一次
空对象 `POST {}`，不消耗推理 token。探测结果仅作预填建议，用户可手动调整后再保存。
协议自动探测不会推断 `custom-passthrough`（该协议只能手工登记）。

请求体：

| 字段 | 类型 | 说明 |
|------|------|------|
| `url` | string，必填 | 上游 BaseUrl。三种对话协议共用同一 BaseUrl；会去掉末尾 `/`，保留 `/v1`、`/v4` 等版本段，没有版本段时补 `/v1`。 |
| `api_key` | string，可选 | 尚未落库的临时明文密钥；与 `credential_id` 同时给出时以它为准。 |
| `credential_id` | number，可选 | 改用已保存凭据的第一个 header 密钥；`0` 表示不使用凭据。 |

端点判定口径：

| 上游响应 | `supported` | `error` | 说明 |
|----------|-------------|---------|------|
| `404` / `405` / `501` | `false` | 空 | 端点不存在，不算探测错误 |
| `5xx`、网络错误、超时或 SSRF 拦截 | `false` | 非空英文原因 | 该端点探测失败 |
| 其它状态码（如 `400`、`401`、`429`） | `true` | 空 | 端点存在；鉴权或参数不影响支持判定 |

探测完成后返回 HTTP `200`（入参非法返回 `400`，凭据不存在返回 `404`），body：

```json
{
  "protocols": ["openai-responses", "anthropic-messages", "openai-completions"],
  "results": [
    {"protocol": "openai-responses", "supported": true, "status": 401},
    {"protocol": "anthropic-messages", "supported": false, "status": 500, "error": "upstream returned status 500"},
    {"protocol": "openai-completions", "supported": false}
  ]
}
```

`protocols` 只含确认支持的协议，按 Responses > Messages > Completions 排序，全部不支持时为空数组 `[]`；
`results` 固定包含三个端点且顺序相同。部分端点失败不影响其余端点结果。

出站请求复用数据面 SSRF 防护：私网/回环上游默认被拒绝，显式 `-allow-private-upstreams=true`（或 `-dev`）才放行。

| 状态码 | 条件 |
|--------|------|
| 200 | 探测完成（无论是否支持、是否有个别端点失败）。 |
| 400 | JSON 非法、缺少 `url`，或正数 `credential_id` 对应的凭据没有 header 密钥。 |
| 404 | 正数 `credential_id` 不存在。 |

#### GET /admin/provider-catalog

返回编译进二进制的内置供应商与模型目录：从嵌入数据加载的只读快照，不访问数据库、
不发起外部请求。控制台与 `aigatectl provider-catalog list` 用它预填供应商与模型表单。
鉴权与权限口径与其它 `/admin/provider-*` 接口一致（admin token 或管理员会话 cookie）。

响应字段：

| 字段 | 类型 | 说明 |
|------|------|------|
| `version` | string | 目录快照版本号。 |
| `providers` | object[] | 内置供应商列表。 |
| `providers[].key` | string | 供应商唯一键（小写标识，如 `openai`）。 |
| `providers[].name` | string | 供应商展示名。 |
| `providers[].name_zh` | string | 可选中文展示名，仅供展示，请勿作为匹配依据（匹配用 `key`）；无中文名时省略。 |
| `providers[].default_url` | string | 默认上游 BaseUrl。 |
| `providers[].protocols` | string[] | 供应商默认协议列表（用于预填）。 |
| `providers[].models` | object[] | 该供应商的内置模型清单。 |
| `models[].id` | string | 发往上游的模型 id。 |
| `models[].name` | string | 模型展示名。 |
| `models[].protocols` | string[] | 该模型支持的协议。 |
| `models[].context_window` | integer | 上下文窗口（token 数；未知为 `0`）。 |
| `models[].max_output_tokens` | integer | 最大输出 token 数（未知为 `0`）。 |
| `models[].supports_image` | boolean | 是否支持图片输入。 |
| `models[].effort_levels` | string[] | 支持的推理强度档位。 |
| `models[].pricing` | object，可选 | 每百万 token 的参考价，基础字段是 `pricing.currency` 币种的十进制字符串（缺失字段为空串）；模型没有参考价时省略整个对象。 |
| `models[].pricing.currency` | string | 币种代码：`USD`，7 家国产供应商为 `CNY`。 |
| `models[].pricing.{input,output,cache_read,cache_write}_per_million` | string | 平时价（无峰谷时的常规价、有峰谷时的波谷价）与首档价；有 `rates` 时作为上下文分档的兜底。 |
| `models[].pricing.peak_hours` | object，可选 | 高峰时段配置（`timezone` 与 `windows[]`，窗口含 `workdays` 或 `days` 及 `start`/`end`）；有 `period="peak"` 费率时出现。 |
| `models[].pricing.rates` | object[]，可选 | 扩展费率：`component`（`input`/`output`/`cache_read`/`cache_write`）、`period`（空串为上下文分档，`peak` 为峰值价）、`context_min_tokens`、`amount_per_million`。 |

响应示例：

```json
{
  "version": "2026-12-25",
  "providers": [
    {
      "key": "openai",
      "name": "OpenAI",
      "default_url": "https://api.openai.com/v1",
      "protocols": ["openai-completions"],
      "models": [
        {
          "id": "chat-latest",
          "name": "chat-latest",
          "protocols": ["openai-completions"],
          "context_window": 272000,
          "max_output_tokens": 128000,
          "supports_image": true,
          "effort_levels": [],
          "pricing": {
            "currency": "USD",
            "input_per_million": "5",
            "output_per_million": "30",
            "cache_read_per_million": "0.5",
            "cache_write_per_million": ""
          }
        }
      ]
    }
  ]
}
```

模型带峰值价或上下文分档时，`pricing` 还会携带如下可选字段（示意）：

```json
{
  "currency": "CNY",
  "input_per_million": "4.5",
  "output_per_million": "13.5",
  "cache_read_per_million": "0.15",
  "cache_write_per_million": "",
  "peak_hours": {
    "timezone": "Asia/Shanghai",
    "windows": [
      { "workdays": true, "start": "09:00", "end": "12:00" },
      { "workdays": true, "start": "14:00", "end": "18:00" }
    ]
  },
  "rates": [
    { "component": "input", "period": "peak", "context_min_tokens": 0, "amount_per_million": "9" },
    { "component": "output", "period": "peak", "context_min_tokens": 0, "amount_per_million": "27" },
    { "component": "input", "period": "", "context_min_tokens": 128000, "amount_per_million": "10" }
  ]
}
```

`peak_hours` 与 `period="peak"` 费率总是同时出现。四个基础字段是平时价（或波谷价）与首档价；
`period=""` 的费率在达到 `context_min_tokens` 后覆盖基础字段。

| 状态码 | 条件 |
|--------|------|
| 200 | 返回目录快照。 |
| 401 | 缺少或无效凭据。 |
| 403 | 已鉴权但不是管理员。 |

#### 模型组

**模型组**是共享 `(provider, model_id)` 的一组上游 `ai_model` 行（`model_type='up'`）：一个逻辑上游模型可带一个或多个凭据/URL 变体。每个变体仍是一行普通的上游模型；下文 `{id}` 可以是组内任意一行的 ID，服务端按该行的 `(provider, model_id)` 解析整组。

**字段归属：**

- **模型级（组共享）字段** —— `model_name`、`protocol_types`、`billing_mode`、`custom_http_headers`、`compat_options`、`quota_day`、`rpm_limit`、`tpm_limit`、`currency`、`enable_peak_pricing`、`use_upstream_cost`、`context_window`、`max_output_tokens`、`supports_image`、`effort_levels` —— 每组只配置一次，并在同一事务内写入全部变体行。
- **变体级字段** —— `credential_id`、`url`、`enabled` —— 属于各自行；通过新增变体或 `PUT /admin/provider-models/{id}` 维护，组更新接口不会修改它们；`enabled` 也可在创建模型组时设置（作用于全部新建变体）。
- `provider` 与 `model_id` 是组身份，组更新接口不接收也不修改它们。

模型组的所有写操作都在单个事务内完成：要么全部变体成功，要么全部不生效。删除组会在同一事务内删除全部变体及其价目快照；只要有变体仍被下游服务模型的关联边引用，就整体拒绝。组价目的新增/删除/纠错同样事务性作用到每个变体；新增变体时对组加锁，串行化同组并发写，避免重复凭据校验被绕过。

##### POST /admin/provider-model-groups

按去重后的 `credential_ids` 每条创建一个变体。请求体字段与 `POST /admin/provider-models` 相同，只是用 `credential_ids` 取代 `credential_id`，其余字段应用到每个创建行。`model_id`、`url`、`protocol_types` 与 `credential_ids` 必填；`provider` 可选，缺省为空串 `""`。

`credential_ids` 必须是非空数组；重复 ID 去重并保留首次出现顺序；`0`（无凭据）不能与正数 ID 混用；每个正数 ID 必须引用存在的凭据（否则 `400 credential <id> not found`）。

响应 `201 Created`：

```json
{"models": [ /* 每个去重后的 credential_id 对应一个模型对象，顺序一致 */ ]}
```

该模型组的自动服务模型以及每个新建变体对应的 `auto_created=true` 关联边在同一事务内
ensure；名称冲突只跳过并告警（见 §3.11）。

| 状态码 | 条件 |
|--------|------|
| 201 | 已创建。 |
| 400 | JSON 非法；必填字段缺失/非法；`credential_ids` 为空；`0` 与真实凭据混用；凭据不存在。 |
| 401 / 403 | 鉴权 / 授权失败。 |
| 409 | 相同 `provider` 与 `model_id` 的模型组已存在。 |
| 500 | 数据库错误。 |

##### PUT /admin/provider-model-groups/{id}

在一个事务内把请求体里的模型级字段应用到组内全部变体，并返回更新后的整组。请求体接受与 `PUT /admin/provider-models/{id}` 相同的字段，但去掉 `provider`、`model_id`、`url`、`credential_id` 与 `enabled`（身份字段和变体级字段不在请求体中，也不会被修改）。当任一变体仍被下游服务模型的**手工**关联边（`auto_created=false`）引用时，跨协议族修改 `protocol_types` 返回 `400`；自动创建边不阻塞。若更新把 `protocol_types` 改为 `custom-passthrough`，组内每个变体现有的 `url` 都必须是合法 custom base URL；任一行非法返回 `400`，整次更新回滚。

响应 `200 OK`：

```json
{"models": [ /* 更新后的模型对象，均带 current_price */ ]}
```

| 状态码 | 条件 |
|--------|------|
| 200 | 已更新。 |
| 400 | JSON 非法；id 非法；字段取值非法；`custom_http_headers`/`compat_options` 格式错误；某变体仍被手工关联边引用时跨族改 `protocol_types`；`protocol_types` 改为 `custom-passthrough` 时任一变体现有 `url` 不是合法 custom base URL。 |
| 401 / 403 | 鉴权 / 授权失败。 |
| 404 | 模型/模型组不存在。 |
| 500 | 数据库错误。 |

##### DELETE /admin/provider-model-groups/{id}

在一个事务内删除组内全部变体及其全部价目快照与费率行。删除会**级联**清理，即使历史 `llm_usage_logs.price_id` 引用了这些快照；用量明细行与 `ai_model_price_corrections` 纠错审计行保留（直接调用 `DELETE /admin/provider-model-groups/{id}/prices/{price_id}` 与 `DELETE /admin/model-prices/{id}` 仍保留 `409` 已计费用量保护）。自动创建流程产生的关联边（`auto_created=true`）先被清理；只要任一变体仍被**手工**关联边引用，就不删除任何行并返回 `409 provider model is referenced by N service model target(s); detach them before deleting`。组删除后若某自动创建的服务模型（`auto_key` 非空）的候选边归零且没有其他路由以其为候选目标，则在同一事务内**级联删除**该自动服务模型及其附属数据。

响应 `200 OK`：

```json
{"ok": true}
```

| 状态码 | 条件 |
|--------|------|
| 200 | 已删除；全部变体、价目快照与费率行级联删除（用量与纠错审计行保留）。 |
| 400 | id 非法。 |
| 401 / 403 | 鉴权 / 授权失败。 |
| 404 | 模型/模型组不存在。 |
| 409 | 仍被一个或多个下游服务模型的关联边引用。 |
| 500 | 数据库错误。 |

##### POST /admin/provider-model-groups/{id}/prices

在一个事务内为组内每个变体追加同一条价目快照。请求体与 `POST /admin/provider-models/{id}/prices` 完全相同：`base` 四个 `*_nanos` 纳元十进制字符串必填，`rates[]` 可省略且每行 `amount_nanos` 必填，`peak_hours` 为 JSON 字符串，`effective_at` 必填（见 §3.10）。任一变体在该 `effective_at` 已有价目时返回 `409 a price for model <id> already exists at <RFC3339>`。

响应 `201 Created`：

```json
{"models": [ /* 整组模型对象，均带 current_price */ ]}
```

| 状态码 | 条件 |
|--------|------|
| 201 | 已为全部变体追加。 |
| 400 | JSON 非法；id 非法；价目字段非法。 |
| 401 / 403 | 鉴权 / 授权失败。 |
| 404 | 模型/模型组不存在。 |
| 409 | 该 `effective_at` 已有价目。 |
| 500 | 数据库错误。 |

##### DELETE /admin/provider-model-groups/{id}/prices/{price_id}

在一个事务内删除组内每个变体在 `price_id` 对应 `effective_at` 的价目快照及其费率行。`price_id` 必须属于组内某一行，否则返回 `404 price not found`。若任何 `llm_usage_logs` 行引用被删除的任一份快照，则不删除任何行并返回 `409 price snapshot has billed usage; correct it instead of deleting`。与这种直接删价不同，删除整个上游模型或模型组会级联删除价目快照/费率行而不再因引用拒绝，同时保留用量与纠错审计行。

响应 `200 OK`：

```json
{"ok": true}
```

| 状态码 | 条件 |
|--------|------|
| 200 | 整组已删除。 |
| 400 | id 或 `price_id` 非法。 |
| 401 / 403 | 鉴权 / 授权失败。 |
| 404 | 模型/模型组不存在，或价目不属于该组。 |
| 409 | 该 `effective_at` 的任一变体快照已被用量引用（`price snapshot has billed usage; correct it instead of deleting`）。 |
| 500 | 数据库错误。 |

##### POST /admin/provider-model-groups/{id}/prices/{price_id}/correct

在一个事务内纠错组内每个变体在 `price_id` 对应 `effective_at` 的价目快照，并重算引用任一快照的历史自算用量。请求体与 `POST /admin/model-prices/{id}/correct` 相同：必须显式给出 `peak_hours`、`base`（四个 `*_nanos` 字段全必填）与 `rates`（每行 `amount_nanos` 必填），且出现 `provider_model_id`、`currency` 或 `effective_at` 任一字段时返回 `400`。`price_id` 必须属于组内某一行，否则返回 `404 price not found`。重算语义与单快照纠错一致（见 §3.10），作用于组内全部变体快照；任一失败整体回滚，提交后失效各模型的计价缓存。

响应 `200 OK`：

```json
{"models": [ /* 整组模型对象，均带 current_price */ ], "affected_usage_count": 0, "skipped_upstream_count": 0, "resynced_usage_count": 0}
```

| 状态码 | 条件 |
|--------|------|
| 200 | 已整组纠错并重算。 |
| 400 | JSON 非法；id 或 `price_id` 非法；价目字段非法/缺失；带了不可变字段。 |
| 401 / 403 | 鉴权 / 授权失败。 |
| 404 | 模型/模型组不存在，或价目不属于该组。 |
| 500 | 数据库错误。 |

##### POST /admin/provider-model-groups/{id}/variants

在一个事务内为模型组新增一个凭据变体。新行复制目标行的全部模型级字段，复制代表行当前生效的价目快照（如有），`url` 省略/为空时缺省用代表行的 `url`。
新增变体同时会 ensure 该模型组的自动服务模型，并把新行挂为 `auto_created=true` 关联边（名称冲突跳过并告警，见 §3.11）。

| 字段 | 类型 | 必填 | 默认值 | 说明 |
|------|------|------|--------|------|
| `credential_id` | integer | **是** | — | 必须引用存在的凭据；`0` 表示无凭据；不能与组内其它变体的 `credential_id` 重复。 |
| `url` | string | 否 | 代表行的 `url` | 空白时复制代表行的 `url`。 |
| `enabled` | bool | 否 | `true` | |

响应 `201 Created`：

```json
{"model": { /* 新建的变体，带 current_price */ }}
```

| 状态码 | 条件 |
|--------|------|
| 201 | 变体已创建。 |
| 400 | JSON 非法；id 非法；缺少 `credential_id`；凭据不存在；`custom-passthrough` 模型组的变体 `url` 非法。 |
| 401 / 403 | 鉴权 / 授权失败。 |
| 404 | 模型/模型组不存在。 |
| 409 | `a variant with this credential already exists in the model group`。 |
| 500 | 数据库错误。 |

### 3.2 凭据

> **软删除**：本节资源的删除接口均为逻辑删除——行保留在库中（`deleted_at` 记删除时间），不是物理删除，可由运维恢复。

上游凭据把一条或多条密钥组织在一起，由模型的 `credential_id` 引用。上游密钥只取凭据的首条
`location=header` 密钥，并在转发时实时解析（不使用快照）；模型行不保存 `api_key`。凭据缺失、
已禁用、解密失败或无 header 密钥时该候选不可用：网关会在候选之间绕过它尝试下一个，只有全部
候选都不可用时才返回 `500 internal server error`。

凭据对象的字段：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `name` | string | 去空白并忽略大小写后唯一。 |
| `description` | string | |
| `secrets` | array | 密钥项；`value` 恒为掩码。 |
| `enabled` | bool | 禁用后引用该凭据的候选在转发时不可用，网关会在候选间尝试下一个。 |
| `model_refs` | integer | 只读。引用该凭据的上游 `ai_model` 行（`model_type='up'`）数。 |
| `mcp_refs` | integer | 只读。引用该凭据的 `mcp_servers` 行数。 |
| `agent_refs` | integer | 只读。引用该凭据的 `agents` 行数。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

密钥项对象：

| 字段 | 类型 | 说明 |
|------|------|------|
| `key` | string | 头名。 |
| `value` | string | 读取时掩码：长度 > 4 时保留首 2 + `*`*(n-4) + 末 2；更短时整体为 `*`。 |
| `location` | string | 仅支持 `header`；省略/空串会归一化为 `header`。 |

#### POST /admin/credentials

| 字段 | 类型 | 必填 | 默认值 | 说明 |
|------|------|------|--------|------|
| `name` | string | **是** | — | 去空白后必须非空；去空白并忽略大小写后必须唯一，重名返回 `400 credential name already exists`。 |
| `description` | string | 否 | `""` | |
| `secrets` | array | 否 | 无 | 每项 `key` 必填；`location` 必须为 `header`。 |
| `enabled` | bool | 否 | `true` | |

```bash
curl -X POST http://127.0.0.1:8080/admin/credentials \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "zhipu-prod",
    "description": "生产上游密钥",
    "secrets": [{"key": "Authorization", "value": "Bearer <上游密钥>", "location": "header"}]
  }'
```

响应 `201 Created` —— 带掩码 `secrets` 的凭据对象。

| 状态码 | 条件 |
|--------|------|
| 201 | 已创建。 |
| 400 | JSON 非法；`name` 为空；`name` 重名（`credential name already exists`）；某条密钥 `key` 为空或 `location` 非 `header`。 |
| 500 | 数据库错误。 |

#### GET /admin/credentials

```json
{"credentials": [ /* 凭据对象，secrets 已掩码 */ ]}
```

#### GET /admin/credentials/{id}

响应 `200 OK` —— 单个凭据对象（secrets 掩码）；不存在时 `404 credential not found`。

#### PUT /admin/credentials/{id}

局部更新。

| 字段 | 类型 | 说明 |
|------|------|------|
| `name` | string | 为空返回 `400`。去空白后与当前名称不同时才校验唯一性（去空白并忽略大小写，排除自身），重名返回 `400 credential name already exists`。 |
| `description` | string | |
| `secrets` | array | 出现时**整体替换**；不传则该字段不动。 |
| `enabled` | bool | |

响应 `200 OK` —— 更新后的凭据对象。

#### DELETE /admin/credentials/{id}

删除凭据。若仍有模型、MCP 服务器或 Agent 引用它，请求被拒绝并返回 `409`，message 含引用数量（`credential is referenced by N model(s); detach them before deleting`、`credential is referenced by N mcp server(s); detach them before deleting` 或 `credential is referenced by N agent(s); detach them before deleting`）：

```json
{
  "error": {
    "message": "credential is referenced by 2 model(s); detach them before deleting",
    "type": "error",
    "code": 409
  }
}
```

请先解除引用（把模型的 `credential_id` 置 `0` 或改指其它凭据，并解除 MCP 服务器与 Agent 的引用）。

| 状态码 | 条件 |
|--------|------|
| 200 | 已删除（`{"ok": true}`）。 |
| 404 | 凭据不存在。 |
| 409 | 仍被一个或多个模型、MCP 服务器或 Agent 引用。 |

### 3.3 密钥

> **软删除**：本节资源的删除接口均为逻辑删除——行保留在库中（`deleted_at` 记删除时间），不是物理删除，可由运维恢复。

数据面密钥（`sk-ag-…`）归属于某个用户，并可绑定一组下游服务模型。

`group_admin` 在本节只能访问属主位于其授权分组内的项目密钥：列表/查询/更新/删除/rotate
遇到普通用户密钥或范围外项目密钥时返回 `404 key not found`。`POST /admin/keys` 要求属主
是范围内的项目，且 `group_id` 必须等于该项目的 `group_id`（否则分别返回
`403 insufficient permission` / `400 group_id must match the project's group_id`）。
`PUT /admin/keys/{id}` 还拒绝 `group_admin` 提交 `mcp_servers` 或 `agents`（即使为 `[]`），
返回 `403 group_admin cannot update mcp_servers or agents`。

密钥对象的字段：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `name` | string | |
| `user_id` | integer | 属主用户 ID。 |
| `group_id` | integer | 可选分组，未设置时为 `0`。 |
| `proxy_token_prefix` | string | 展示前缀，形如 `sk-ag-abcd1234…wxyz`。 |
| `max_tokens` | integer | 请求侧上限；`<= 0` 表示不限。 |
| `rpm_limit` | integer | 密钥整体的每分钟请求数；`0` = 不限。 |
| `tpm_limit` | integer | 密钥整体的每分钟 token 数；`0` = 不限。 |
| `max_parallel_requests` | integer | 密钥最大并发请求数；`0` = 不限。 |
| `model_rpm_limit` | object | 按下游模型的每分钟请求数，键为下游 `down` 行的 `ai_model.name`；只含非零项，未配置时为 `{}`。 |
| `model_tpm_limit` | object | 按下游模型的每分钟 token 数，键为下游 `down` 行的 `ai_model.name`；只含非零项，未配置时为 `{}`。 |
| `token_quota_rules` | string | 密钥级周期配额（规范化后的规则 JSON）；`""` = 无密钥级限制。用户面只读。规则可包含可选 `soft_limit`（见 §2「层级预算与限流」）。 |
| `enabled` | bool | 禁用后数据面鉴权返回 `401`。 |
| `expires_at` | string / null | 可选有效期（RFC 3339，UTC）；`null` = 永不过期。 |
| `expired_at` | string / null | 首次因过期被拒绝的观测时间；`null` = 未发生。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |
| `bindings` | array | 绑定视图（无绑定时为 `[]`）。 |
| `mcp_servers` | array | MCP 服务器授权视图（无授权时为 `[]`）；见下。 |
| `agents` | array | Agent 授权视图（无授权时为 `[]`）；见下。 |
| `token` | string | **仅**在创建与 rotate 响应中出现。 |

绑定视图对象 —— 绑定只表达**可见性**（该密钥可调用哪些下游服务模型）；路由到哪个上游属于下游模型，
不属于绑定：

| 字段 | 类型 | 说明 |
|------|------|------|
| `service_model_id` | integer | 引用的下游服务模型 ID；`0` 为通配项。 |
| `name` | string | 下游服务模型 `name`；通配项为 `"*"`。 |
| `name_key` | string | 归一化匹配键。 |
| `display_name` | string | 展示名。 |
| `description` | string | 描述。 |
| `enabled` | bool | 下游服务模型是否启用。 |
| `context_window` | integer | 能力声明。 |
| `max_output_tokens` | integer | 能力声明。 |
| `supports_image` | bool | 能力声明。 |
| `effort_levels` | string | 能力声明（逗号分隔的升序等级）。 |

持有通配绑定的密钥，其 `bindings` 视图首位补出一个
`{service_model_id: 0, name: "*", enabled: true}` 项（其余字段为零值）；详情与列表响应一致。

MCP 授权视图对象（`mcp_servers[]`）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `server_id` | integer | 引用的 MCP 服务器 ID。 |
| `name` | string | 服务器名；由服务器配置补出，请求侧只读。 |
| `prefix` | string | 工具名前缀；由服务器配置补出，请求侧只读。 |
| `allowed_tools` | array | 该服务器下允许的工具（上游原始名）；`[]` = 全部工具，仍受服务器级白/黑名单约束。 |

Agent 授权视图对象（`agents[]`）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `agent_id` | integer | 引用的 Agent ID。 |
| `name` | string | Agent 名；由 Agent 配置补出，请求侧只读。 |

#### POST /admin/keys

| 字段 | 类型 | 必填 | 默认值 | 说明 |
|------|------|------|--------|------|
| `name` | string | 否 | `""` | |
| `user_id` | integer | **是** | — | 必须引用存在的用户，否则 `400 user_id does not exist`。 |
| `group_id` | integer | 否 | `0` | |
| `max_tokens` | integer | 否 | `0` | `<= 0` 表示不封顶。 |
| `rpm_limit` | integer | 否 | `0` | 密钥整体的每分钟请求数；`0` = 不限。负值 → `400 rpm_limit must not be negative`。 |
| `tpm_limit` | integer | 否 | `0` | 密钥整体的每分钟 token 数；`0` = 不限。负值 → `400 tpm_limit must not be negative`。 |
| `max_parallel_requests` | integer | 否 | `0` | 密钥最大并发请求数；`0` = 不限。负值 → `400 max_parallel_requests must not be negative`。 |
| `model_rpm_limit` | object | 否 | `{}` | 下游模型名（`down` 行的 `ai_model.name`）→ 每分钟请求数的映射；该模型的 `0` = 不限。负值、空键、未知下游名均返回 `400`。 |
| `model_tpm_limit` | object | 否 | `{}` | 下游模型名（`down` 行的 `ai_model.name`）→ 每分钟 token 数的映射；该模型的 `0` = 不限。负值、空键、未知下游名均返回 `400`。 |
| `token_quota_rules` | string | 否 | `""` | 密钥级周期配额（规则数组 JSON，会做校验与规范化）。`""` = 无密钥级限制；`"[]"` = 显式不限。 |
| `expires_at` | string | 否 | `null` | RFC 3339 时间戳；缺省/`null` = 永不过期。无法解析时报 `400 expires_at must be an RFC3339 timestamp`。 |
| `bindings` | array | 否 | 无 | 见下。 |

每个绑定对象：

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `service_model_id` | integer | **是** | `> 0` 且引用存在的下游服务模型，或为 `0` 表示所有已启用下游模型（含以后新增的）；`0` 必须独占。 |

`bindings` 是下游服务模型 ID 的**集合**：`[]` 表示不可调用任何模型；`0` 是独占的通配哨兵，
表示所有已启用下游模型（含以后新增的），运行时按通配解析，不能与其它 ID 混用或重复。
重复 ID 返回 `duplicate service model binding: service_model_id N`（含 `N=0`），`0` 与正 ID
混用返回 `service_model_id 0 must be exclusive`。
没有 `role`、`sort_order` 或绑定级 `api_key`。

注意：每用户 `settings.user_key_limit` 只作用于自助接口（§4.4），**不**约束管理面创建的密钥。

```bash
curl -X POST http://127.0.0.1:8080/admin/keys \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "team-a default",
    "user_id": 2,
    "group_id": 0,
    "max_tokens": 8192,
    "bindings": [
      {"service_model_id": 1},
      {"service_model_id": 2}
    ]
  }'
```

响应 `201 Created` —— 密钥对象，其 `token` 字段为一次性明文（`sk-ag-…`）。除 rotate 外这是唯一一次返回。

| 状态码 | 条件 |
|--------|------|
| 201 | 已创建。 |
| 400 | JSON 非法；`user_id` 不存在；`service_model_id` 不存在；绑定重复（`duplicate service model binding: service_model_id N`）；`0` 与正 ID 混用（`service_model_id 0 must be exclusive`）；限流/并发值为负（`rpm_limit must not be negative` / `tpm_limit must not be negative` / `max_parallel_requests must not be negative` / `model_rpm_limit must not be negative` / `model_tpm_limit must not be negative`）；映射键为空（`model_rpm_limit key must not be empty`）；未知下游名（`unknown service model "…"`）。 |
| 401 / 403 | 鉴权 / 授权失败。 |
| 500 | 数据库错误。 |

#### GET /admin/keys

响应 `200 OK`：

```json
{"keys": [ /* 密钥对象，不含 token */ ]}
```

#### GET /admin/keys/{id}

响应 `200 OK` —— 单个密钥对象（无 `token`）；不存在时 `404 key not found`。

#### PUT /admin/keys/{id}

局部更新。

| 字段 | 类型 | 说明 |
|------|------|------|
| `name` | string | |
| `max_tokens` | integer | |
| `rpm_limit` | integer | `>= 0`；`0` = 不限。负值 → `400 rpm_limit must not be negative`。 |
| `tpm_limit` | integer | `>= 0`；`0` = 不限。负值 → `400 tpm_limit must not be negative`。 |
| `max_parallel_requests` | integer | `>= 0`；`0` = 不限。负值 → `400 max_parallel_requests must not be negative`。 |
| `model_rpm_limit` | object | 出现时**按指标整体替换**所有下游模型的 RPM 上限；`{}` 清空。映射键为下游模型名（`down` 行的 `ai_model.name`），值 `>= 0`（`0` = 不限）；不传则不变。 |
| `model_tpm_limit` | object | 出现时**按指标整体替换**所有下游模型的 TPM 上限；`{}` 清空。映射键为下游模型名（`down` 行的 `ai_model.name`），值 `>= 0`（`0` = 不限）；不传则不变。 |
| `token_quota_rules` | string | `""` 清除密钥级配额；否则必须是合法规则数组（会做校验与规范化）。 |
| `enabled` | bool | |
| `expires_at` | string / null | RFC 3339 值 = 设置新有效期（并清空 `expired_at`）；显式 `null` = 两者都清除；其余非法值为 `400`。 |
| `bindings` | array | 出现时**整体替换**；`[]` 清空（不可调用任何模型）。`[{service_model_id: 0}]` 设为通配（所有已启用下游模型，含以后新增的），且 `0` 必须独占；重复或混用同样返回 `400`。不传则保持原绑定。 |
| `mcp_servers` | array | 出现时**整体替换**该密钥的 MCP 服务器授权；`[]` 清空。不传则不改动。各项只需 `server_id` 与 `allowed_tools`，`name` / `prefix` 被忽略。引用不存在的服务器返回 `400 mcp server not found`。 |
| `agents` | array | 出现时**整体替换**该密钥的 Agent 授权；`[]` 清空。不传则不改动。各项只需 `agent_id`，`name` 被忽略；引用不存在的 Agent 返回 `400 agent not found`。 |

`user_id` 与 `group_id` 不可更新。

`group_admin` 不能提交 `mcp_servers` 或 `agents`（即使为 `[]`），否则返回
`403 group_admin cannot update mcp_servers or agents`。

```bash
curl -X PUT http://127.0.0.1:8080/admin/keys/1 \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"enabled": false, "bindings": []}'
```

响应 `200 OK` —— 更新后的密钥对象（无 `token`）。

| 状态码 | 条件 |
|--------|------|
| 200 | 已更新。 |
| 400 | JSON 非法；绑定集合非法；MCP 授权集合非法或引用不存在的服务器；限流/并发值为负（`rpm_limit must not be negative` / `tpm_limit must not be negative` / `max_parallel_requests must not be negative`）；`model_rpm_limit` / `model_tpm_limit` 含负值、空键或未知下游名（`... must not be negative`、`model_..._limit key must not be empty`、`unknown service model "…"`）；id 非法。 |
| 403 | `group_admin` 提交了 `mcp_servers` 或 `agents`（即使为 `[]`）—— `group_admin cannot update mcp_servers or agents`。 |
| 404 | 密钥不存在。 |

#### DELETE /admin/keys/{id}

删除密钥及其绑定。响应 `200 OK`：

```json
{"ok": true}
```

#### POST /admin/keys/{id}/rotate

换发新的 `sk-ag-` 凭据，旧凭据立即失效。密钥的绑定与设置保留。

响应 `200 OK` —— 带一次性 `token` 的密钥对象。

| 状态码 | 条件 |
|--------|------|
| 200 | 已 rotate。 |
| 400 | id 非法。 |
| 404 | 密钥不存在。 |

### 3.4 用户

> **软删除**：本节资源的删除接口均为逻辑删除——行保留在库中（`deleted_at` 记删除时间），不是物理删除，可由运维恢复。

用户持有访问 token（`gk-…`），用于管理面（`role=admin`，或在部门范围路由上 `role=group_admin`）与用户面鉴权。访问 token 由本人在用户面通过 `POST /api/user/token` 生成与 rotate（§4.7），创建用户不会签发 token。项目主体（`type=project`）与用户共用同一张 `users` 表，但只能通过下文的 `/admin/projects` 端点维护；本节的用户接口只列出和写入普通用户。
`role=project_admin` 的账号是普通用户（`type=user`），由系统管理员通过 `/admin/projects/{id}/admins` 绑定到项目（见下文「项目」）；它只能访问用户面，不能访问 `/admin/*`。

用户对象的字段：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `username` | string | 登录用户名（活跃普通用户范围内唯一，不区分大小写）。 |
| `display_name` | string | 显示名；未设置时为空串。 |
| `type` | string | 用户接口恒为 `user`；项目行由 `/admin/projects` 返回（见下文「项目」）。 |
| `role` | string | `admin`、`group_admin`、`project_admin` 或 `user`。 |
| `group_id` | integer | 未设置时为 `0`。 |
| `email` | string | 登录邮箱（trim 后小写）；未设置时为空串。 |
| `has_password` | bool | 是否已设置登录密码；密码与哈希不会返回。 |
| `enabled` | bool | 禁用后鉴权返回 `401`，禁用期间名下数据面密钥返回 `401 invalid API key`。 |
| `token_quota_rules` | string | 个人预算规则 JSON；`""` 表示未配置（回退组默认成员策略 → `settings.default_token_quota_rules`）。 |
| `rpm_limit` | integer | 用户整体每分钟请求数上限（`0` = 不限）。 |
| `tpm_limit` | integer | 用户整体每分钟 token 上限（`0` = 不限）。 |
| `max_parallel_requests` | integer | 用户最大并发请求数（`0` = 不限）。 |
| `allowed_model_ids` | integer[] | 成员可使用的下游服务模型 ID，`[]` = 不额外限制；有效集合为成员列表与分组白名单（祖先链上的 cap ∩ 分配）的交集。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

#### POST /admin/users

| 字段 | 类型 | 必填 | 默认值 | 说明 |
|------|------|------|--------|------|
| `username` | string | 否 | `""` | 登录用户名；活跃普通用户范围内唯一（不区分大小写），重复 → `409 username already exists`。 |
| `display_name` | string | 否 | `""` | 显示名。 |
| `type` | string | 否 | `user` | 只能为 `user`；其它值（含 `project`）→ `400 type must be user`。项目请用 `POST /admin/projects` 创建。 |
| `role` | string | 否 | `user` | 必须为 `admin`、`group_admin`、`project_admin` 或 `user`。 |
| `group_id` | integer | 否 | `0` | |
| `enabled` | bool | 否 | `true` | |
| `token_quota_rules` | string | 否 | `""` | 省略/空串 = 未配置；否则必须是合法规则 JSON 数组（会做校验与规范化）。 |
| `rpm_limit` | integer | 否 | `0` | 用户整体每分钟请求数；负值 → `400 rpm_limit must not be negative`。 |
| `tpm_limit` | integer | 否 | `0` | 用户整体每分钟 token 数；负值 → `400 tpm_limit must not be negative`。 |
| `max_parallel_requests` | integer | 否 | `0` | 用户最大并发请求数；负值 → `400 max_parallel_requests must not be negative`。 |
| `allowed_model_ids` | integer[] | 否 | 无 | 成员模型白名单；省略/空 = 不限制，不存在的下游模型返回 `400`。 |
| `email` | string | 是 | — | 登录邮箱（trim 后小写，≤254 字节），必填。非法 → `400 invalid email`；重复 → `409 email already exists`。 |
| `password` | string | 是 | — | 登录密码（8–128 字节），必填；仅写入，响应与日志中不回显。 |

```bash
curl -X POST http://127.0.0.1:8080/admin/users \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"username": "alice", "role": "user", "email": "alice@example.com", "password": "your-password"}'
```

响应 `201 Created` —— 创建出的用户对象；不签发访问 token（本人通过 `POST /api/user/token` 自行生成）。

| 状态码 | 条件 |
|--------|------|
| 201 | 已创建。 |
| 400 | JSON 非法；`role` 非法；`type` 非空且不是 `user`（`type must be user`）；负值限额；缺失或非法邮箱；缺失密码或密码长度不在 8–128 字节。 |
| 409 | 该邮箱或用户名已被其他用户占用。 |
| 500 | 数据库错误。 |

#### GET /admin/users

响应 `200 OK`；只返回普通用户（`type=user`），项目行不包含在内：

```json
{"users": [ /* 用户对象，不含 token */ ]}
```

`admin` 返回全部普通用户；`group_admin` 只返回其绑定分组及子分组内的普通用户（`role=user`）。
可选查询参数（仅对 `group_admin` 生效）：

| 参数 | 类型 | 说明 |
|---|---|---|
| `q` | string | 用户名片段，大小写不敏感。 |
| `unassigned` | `1` | 只返回 `group_id=0` 的未分组用户；与 `q` 同时给出时叠加过滤。 |

没有单用户 `GET /admin/users/{id}` 端点。

#### PUT /admin/users/{id}

局部更新。

| 字段 | 类型 | 说明 |
|------|------|------|
| `username` | string | 登录用户名；活跃普通用户范围内唯一（不区分大小写）。省略视为不变；重复 → `409 username already exists`。 |
| `display_name` | string | 显示名；省略视为不变。 |
| `role` | string | 必须为 `admin`、`group_admin`、`project_admin` 或 `user`。 |
| `group_id` | integer | |
| `enabled` | bool | |
| `token_quota_rules` | string | `""` 清除个人规则（回退组默认成员策略 → 站点默认规则）。 |
| `rpm_limit` | integer | `>= 0`；`0` = 不限。负值 → `400 rpm_limit must not be negative`。 |
| `tpm_limit` | integer | `>= 0`；`0` = 不限。负值 → `400 tpm_limit must not be negative`。 |
| `max_parallel_requests` | integer | `>= 0`；`0` = 不限。负值 → `400 max_parallel_requests must not be negative`。 |
| `allowed_model_ids` | integer[] | 成员模型白名单；显式 `[]` 清除限制。 |
| `email` | string | 登录邮箱；省略或空串视为不变。既无邮箱又无密码的存量账号首次启用登录时必须与 `password` 同时提供；已有邮箱但尚无密码的账号（例如 OIDC 单点登录自动创建或其他仅凭邮箱存在的账号）可单独通过 `password` 设置密码，无需再次提供 `email`。非法 → `400 invalid email`，重复 → `409 email already exists`。 |
| `password` | string | 新登录密码（8–128 字节）；提供后吊销该用户的全部会话。既无邮箱又无密码的存量账号首次启用登录时必须同时提供 `email` 与 `password`，否则返回 `400 email and password must be provided together`。 |

`type` 在更新时不可修改（请求中的 `type` 被忽略）。本节接口只操作普通用户：id 命中项目行时
返回 `404 user not found`（id 不存在时同样）。

`group_admin` 只能对授权分组及子分组内的普通成员（`role=user`）执行更新；其余目标返回
`403 insufficient permission`。`group_admin` 不能改 `role`（`403 group_admin cannot change role`），
也不能把成员移出授权范围（`403 group must be within your scope`）。新建与删除用户仍仅限 `admin`。
设置 `enabled: false` 同样会吊销该用户全部会话，并使该用户名下全部数据面密钥在用户重新启用前返回 `401 invalid API key`。

响应 `200 OK` —— 更新后的用户对象（无 `token`）；不存在时 `404 user not found`。

#### DELETE /admin/users/{id}

删除用户，并级联删除其密钥及绑定。历史用量日志保留。id 命中项目行时返回
`404 user not found`；项目请用 `DELETE /admin/projects/{id}` 删除。

响应 `200 OK`：

```json
{"ok": true}
```

#### 项目

项目是配额、限流与并发的归属主体，存放在同一张 `users` 表中：`type='project'`、`role='user'`，
不签发可用 token。数据面密钥通过 `api_keys.user_id` = 项目 `id` 归属项目，行为与归属
用户一致。以下端点才是项目的唯一管理入口：`/admin/users` 既不列出也不接受项目。删除项目会级联
删除其名下密钥及绑定，历史用量日志保留。

`group_admin` 只能看到并管理 `group_id` 位于其授权分组内的项目：创建时必须把 `group_id`
设为范围内的分组（缺省返回 `400 group_id is required`，越界返回 `403 group must be within your scope`），
更新时不能把项目移出范围；范围外项目按 `404 project not found` 响应。

`role=project_admin` 的账号可以由系统管理员通过下列端点绑定到一个或多个项目，之后可在用户面
携带 `?project_id=`（§4.9）读取已绑定项目的信息、配额与用量，并管理项目名下的密钥。项目自身
配置与绑定关系仍只有系统管理员可修改，`group_admin` 无权访问该配置。项目或绑定账号删除时
绑定会自动清理。

项目对象的字段（不返回 `token`、`role`、`type`）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配；即其名下密钥的 `user_id`。 |
| `name` | string | 对应 `users.username`。 |
| `group_id` | integer | 未设置时为 `0`。 |
| `enabled` | bool | 项目是否启用（存于 `users.enabled`）；禁用期间其名下数据面密钥返回 `401 invalid API key`。 |
| `token_quota_rules` | string | 项目级预算规则 JSON；`""` 表示未配置（回退组默认成员策略 → `settings.default_token_quota_rules`）。 |
| `rpm_limit` | integer | 项目整体每分钟请求数上限（`0` = 不限）。 |
| `tpm_limit` | integer | 项目整体每分钟 token 数上限（`0` = 不限）。 |
| `max_parallel_requests` | integer | 项目最大并发请求数（`0` = 不限）。 |
| `allowed_model_ids` | integer[] | 项目名下密钥可使用的下游模型白名单；`[]` = 不额外限制。 |
| `cost_spike_multiplier` | number \| null | 项目级成本突增倍率覆盖；`null` = 继承 `settings.cost_spike_multiplier`。响应中始终返回。 |
| `cost_spike_min_amount` | integer \| null | 项目级成本突增最小金额覆盖（结算币种整单位）；`null` = 继承 `settings.cost_spike_min_amount`。响应中始终返回。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

##### GET /admin/projects

响应 `200 OK`；只含 `type=project` 行，按 `id` 升序：

```json
{"projects": [ /* 项目对象 */ ]}
```

没有单项目读取端点。

##### POST /admin/projects

| 字段 | 类型 | 必填 | 默认值 | 说明 |
|------|------|------|--------|------|
| `name` | string | 是 | — | 去除首尾空白后不得为空，否则 `400 name is required`。 |
| `group_id` | integer | 否 | `0` | |
| `enabled` | bool | 否 | `true` | |
| `token_quota_rules` | string | 否 | `""` | 省略/空串 = 未配置；否则必须是合法规则 JSON 数组（会做校验与规范化）。 |
| `rpm_limit` | integer | 否 | `0` | 负值 → `400 rpm_limit must not be negative`。 |
| `tpm_limit` | integer | 否 | `0` | 负值 → `400 tpm_limit must not be negative`。 |
| `max_parallel_requests` | integer | 否 | `0` | 负值 → `400 max_parallel_requests must not be negative`。 |
| `allowed_model_ids` | integer[] | 否 | 无 | 项目模型白名单；省略/空 = 不限制。 |

请求体中的 `type` / `role` 会被忽略：项目行恒为 `type='project'`、`role='user'`，且不签发可用 token。

响应 `201 Created` —— 创建出的项目对象。

##### PUT /admin/projects/{id}

局部更新，可修改 `name`、`group_id`、`enabled`、`token_quota_rules`（`""` 清空）、`rpm_limit`、
`tpm_limit`、`max_parallel_requests` 与 `allowed_model_ids`，校验规则同创建。

响应 `200 OK` —— 更新后的项目对象。id 非数字或为 0 返回 `400 invalid project id`；id 不存在
**或是普通用户**时返回 `404 project not found`（两个接口互不越界）。

`PUT` 还接受两个成本告警覆盖字段 `cost_spike_multiplier`（number，1..1000）与
`cost_spike_min_amount`（integer，`>= 0`）：省略保持原覆盖；显式 `null` 清除覆盖（两字段均为
`null` 时删除该覆盖行）；数值则写入覆盖。仅系统管理员可提交任一字段——`group_admin` 携带任一
字段（即使为 `null`）返回 `403 only admin can update cost alert overrides`；非法值返回 `400`
（`cost_spike_multiplier must be a number`、`cost_spike_multiplier must be between 1 and 1000`、
`cost_spike_min_amount must be an integer`、`cost_spike_min_amount must not be negative`）。
`POST /admin/projects` 忽略覆盖字段；请先创建项目，再用 `PUT` 设置。覆盖字段如何生效见 §3.19。

##### DELETE /admin/projects/{id}

删除项目，级联删除其名下密钥及绑定，历史用量日志保留。

响应 `200 OK`：

```json
{"ok": true}
```

id 非数字或为 0 返回 `400 invalid project id`；id 不存在或是普通用户时返回 `404 project not found`。

##### GET /admin/projects/{id}/admins

仅限 `admin`。返回项目的项目管理员绑定列表（按用户 id 升序），账号已不存在的脏绑定会被跳过：

```json
{"admins": [{"id": 5, "username": "proj-admin", "role": "project_admin"}]}
```

id 非数字或为 0 返回 `400 invalid project id`；id 不存在或不是 `type=project` 行时返回
`404 project not found`。

##### PUT /admin/projects/{id}/admins

仅限 `admin`，全量替换。请求体：`{"user_ids": [5, 6]}` —— `user_ids` 必填（缺失或 `null`
返回 `400 user_ids is required`），`[]` 清空全部绑定。每个用户必须存在（`400 user N not found`）、
为普通用户（`type=user`）且当前角色为 `project_admin`（否则 `400 user N must have role project_admin`）。
替换在事务内完成，并审计 `project` 资源的 `admins` 前后值；响应为替换后的 `admins` 列表，
结构同 `GET`。

### 3.5 分组

> **软删除**：本节资源的删除接口均为逻辑删除——行保留在库中（`deleted_at` 记删除时间），不是物理删除，可由运维恢复。

分组可组成树状层级（`parent_group_id`，`0` 表示根分组）。分组承载可选的组共享预算
（`global_token_quota_rules`）与组内成员默认预算规则（`token_quota_rules`），用户通过
`user.group_id` 归属。数据面配额判定时，组共享预算沿密钥所属分组的活跃祖先链从根到叶逐层
按各祖先的整棵子树用量叠加生效（不再覆盖站点规则），用户个人规则的解析链为个人 → 沿组链
向上第一个已配置的组默认成员策略 → 站点默认（见 §2「层级预算与限流」）。分组还可配置
`rpm_limit` / `tpm_limit` / `max_parallel_requests`，它们作为成员默认上限沿活跃祖先链继承
（取非零最小值），作用于以该分组或其子孙分组 ID 创建的密钥。

分组还承载部门管理员（`group_admin`）的权限字段：`allowed_model_ids` 与系统管理员上限
（`allowed_model_ids_cap`、`member_token_quota_cap`、`shared_token_quota_cap`、
`rpm_limit_cap`、`tpm_limit_cap`、`max_parallel_requests_cap`）。上限只有 `admin` 可写；
`group_admin` 可编辑其作用域内分组的分配值（`name`、`token_quota_rules`、
`global_token_quota_rules`、`rpm_limit`、`tpm_limit`、`max_parallel_requests`、
`allowed_model_ids`）。有效值均在运行时计算：配额上限作为额外规则层追加，限流/并发上限取
活跃祖先链上分配值与上限的非零最小值，分组白名单为沿该链的
`allowed_model_ids_cap ∩ allowed_model_ids`。`group_admin` 的列表/查询/配额视图只含其绑定分组
及子孙；分组创建/删除与管理员绑定仍仅限 `admin`。

分组对象的字段：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `name` | string | |
| `parent_group_id` | integer | 父分组 ID；`0` 表示根分组。分组树为邻接表，写入时保证无环。 |
| `token_quota_rules` | string | 组内成员默认预算规则 JSON **文本**。`""` 或非法 JSON 表示**未配置**（回退站点默认规则）；`"[]"` 表示显式不限并终止回退；其余为规范化后的规则 JSON。 |
| `global_token_quota_rules` | string | 组共享预算规则 JSON 文本：`""` 或非法 JSON = 未配置；`"[]"` = 显式不限；否则沿密钥分组快照的活跃祖先链逐层按该祖先的子树用量计量。与 Org 规则叠加生效，不再覆盖站点规则。 |
| `rpm_limit` | integer | 成员默认每分钟请求数上限（沿活跃祖先链取非零最小值）；`0` = 不限。 |
| `tpm_limit` | integer | 成员默认每分钟 token 上限（继承规则同上）；`0` = 不限。 |
| `max_parallel_requests` | integer | 成员默认最大并发请求数（继承规则同上）；`0` = 不限。 |
| `allowed_model_ids` | integer[] | 组内成员允许使用的下游服务模型 ID，`[]` = 不额外限制。 |
| `allowed_model_ids_cap` | integer[] | 仅 admin 可写的白名单上限，`[]` = 无上限。 |
| `member_token_quota_cap` | string | 仅 admin 可写的成员预算硬上限规则 JSON，`""` = 无上限。 |
| `shared_token_quota_cap` | string | 仅 admin 可写的组共享预算硬上限规则 JSON，`""` = 无上限。 |
| `rpm_limit_cap` | integer | 仅 admin 可写的 RPM 上限，`0` = 无上限。 |
| `tpm_limit_cap` | integer | 仅 admin 可写的 TPM 上限，`0` = 无上限。 |
| `max_parallel_requests_cap` | integer | 仅 admin 可写的并发上限，`0` = 无上限。 |
| `cost_spike_multiplier` | number \| null | 分组级成本突增倍率覆盖；`null` = 继承 `settings.cost_spike_multiplier`。响应中始终返回。 |
| `cost_spike_min_amount` | integer \| null | 分组级成本突增最小金额覆盖（结算币种整单位）；`null` = 继承 `settings.cost_spike_min_amount`。响应中始终返回。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

#### POST /admin/user-groups

| 字段 | 类型 | 必填 | 默认值 | 说明 |
|------|------|------|--------|------|
| `name` | string | 否 | `""` | |
| `parent_group_id` | integer | 否 | `0` | 父分组 ID；父分组不存在或已软删除 → `400 parent group not found`。 |
| `token_quota_rules` | string | 否 | `""` | 省略/空串 = 未配置；否则必须是合法 JSON 数组（会做规则校验与规范化）。 |
| `global_token_quota_rules` | string | 否 | `""` | 可选的组共享预算；校验同上。配置后（含 `"[]"`）沿活跃祖先链从根到叶逐层按各祖先子树用量判定。 |
| `rpm_limit` | integer | 否 | `0` | 成员默认每分钟请求数上限；`0` = 不限。负值 → `400 rpm_limit must not be negative`。 |
| `tpm_limit` | integer | 否 | `0` | 成员默认每分钟 token 上限；`0` = 不限。负值 → `400 tpm_limit must not be negative`。 |
| `max_parallel_requests` | integer | 否 | `0` | 成员默认最大并发请求数；`0` = 不限。负值 → `400 max_parallel_requests must not be negative`。 |
| `allowed_model_ids` | integer[] | 否 | 无 | 分组模型白名单；不存在的下游模型返回 `400`。 |
| `allowed_model_ids_cap` | integer[] | 否 | 无 | 仅 admin 可写的白名单上限。 |
| `member_token_quota_cap` | string | 否 | `""` | 仅 admin 可写的成员预算上限规则 JSON。 |
| `shared_token_quota_cap` | string | 否 | `""` | 仅 admin 可写的组共享预算上限规则 JSON。 |
| `rpm_limit_cap` | integer | 否 | `0` | 仅 admin 可写的 RPM 上限。 |
| `tpm_limit_cap` | integer | 否 | `0` | 仅 admin 可写的 TPM 上限。 |
| `max_parallel_requests_cap` | integer | 否 | `0` | 仅 admin 可写的并发上限。 |

```bash
curl -X POST http://127.0.0.1:8080/admin/user-groups \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"name": "team-a", "token_quota_rules": "[{\"mode\":\"day\",\"limit\":1000000}]"}'
```

响应 `201 Created` —— 分组对象。

| 状态码 | 条件 |
|--------|------|
| 201 | 已创建。 |
| 400 | JSON 非法；`token_quota_rules` / `global_token_quota_rules` 不是 JSON 数组或规则校验失败；负值限流/并发/上限值；未知的下游模型 ID；`parent_group_id` 指向不存在的分组。 |
| 500 | 数据库错误。 |

#### GET /admin/user-groups

```json
{"user_groups": [ /* 分组对象 */ ]}
```

`admin` 返回全部分组；`group_admin` 只返回其绑定分组及子分组。

#### GET /admin/user-groups/{id}

响应 `200 OK` —— 单个分组对象；不存在或超出 `group_admin` 作用域时 `404 group not found`。

#### GET /admin/user-groups/{id}/quota

按该分组自身 `global_token_quota_rules` 逐条返回实时规则窗口：`usages[]` 的用量取自该分组
整棵子树（含自身与全部子代分组）在 `llm_usage_logs` 中的实时聚合，字段口径与 §4.2 的规则视图
一致。本视图只覆盖组共享预算，不含成员默认规则（`token_quota_rules`）及其它档位。未配置共享
预算或规则为空数组时返回 `usages: []`。id 非法返回 `400 invalid group id`；分组不存在、已
删除或超出 `group_admin` 作用域时返回 `404 group not found`。

```json
{
  "group_id": 1,
  "usages": [
    {"rule_index": 0, "mode": "day", "limit": 100, "unit": "token", "used": "30",
     "active": true, "period_start": 1775088000, "period_end": 1775174400}
  ]
}
```

#### PUT /admin/user-groups/{id}

局部更新。

| 字段 | 类型 | 说明 |
|------|------|------|
| `name` | string | |
| `parent_group_id` | integer | 省略保持原值；显式 `0` 升为根分组；父分组不存在、为自身或为自身后代 → `400`。 |
| `token_quota_rules` | string | 校验同创建。 |
| `global_token_quota_rules` | string | 校验同创建；`""` 清除组共享预算。 |
| `rpm_limit` | integer | `>= 0`；`0` = 不限；负值 → `400 rpm_limit must not be negative`。 |
| `tpm_limit` | integer | `>= 0`；`0` = 不限；负值 → `400 tpm_limit must not be negative`。 |
| `max_parallel_requests` | integer | `>= 0`；`0` = 不限；负值 → `400 max_parallel_requests must not be negative`。 |
| `allowed_model_ids` | integer[] | 分组白名单；显式 `[]` 清空。 |
| `allowed_model_ids_cap` | integer[] | 仅 admin 可写的白名单上限；显式 `[]` 清空。 |
| `member_token_quota_cap` | string | 仅 admin 可写的成员预算上限规则；`""` 清空。 |
| `shared_token_quota_cap` | string | 仅 admin 可写的组共享预算上限规则；`""` 清空。 |
| `rpm_limit_cap` | integer | 仅 admin 可写的 RPM 上限。 |
| `tpm_limit_cap` | integer | 仅 admin 可写的 TPM 上限。 |
| `max_parallel_requests_cap` | integer | 仅 admin 可写的并发上限。 |

响应 `200 OK` —— 更新后的分组对象。

对 `group_admin`，上表仅允许提交 `name`、`token_quota_rules`、`global_token_quota_rules`、
`rpm_limit`、`tpm_limit`、`max_parallel_requests` 与 `allowed_model_ids`；提交
`parent_group_id` 或任一上限字段会返回 `403 only admin can update parent_group_id or quota and rate caps`。
分配值超过上限不会在写入时被拒绝，而是在运行时按上限生效。

`PUT` 还接受 `cost_spike_multiplier`（number，1..1000）与 `cost_spike_min_amount`（integer，
`>= 0`），省略 / `null` / 数值语义同项目（§3.4）。两字段均仅系统管理员可写：`group_admin`
携带任一字段（即使为 `null`）返回 `403 only admin can update cost alert overrides`，该判定先于
其他仅管理员字段。`POST /admin/user-groups` 忽略覆盖字段；请先创建分组，再用 `PUT` 设置。

#### POST /admin/user-groups/{id}/members

把已有普通用户加入分组：将 `users.group_id` 设为 `id`。请求体：`{"user_id": N}`（必填）。
`admin` 与 `group_admin` 均可调用；`group_admin` 的目标分组与用户必须在其作用域内。

| 状态码 | 条件 |
|--------|------|
| 200 | 更新后的用户对象。 |
| 400 | `invalid group id`、`user_id is required`，或目标不是普通用户（`type=user`、`role=user`）。 |
| 403 | 目标用户当前分组在调用者作用域之外。 |
| 404 | 分组或用户不存在。 |

#### DELETE /admin/user-groups/{id}/members/{user_id}

把普通用户移出分组：将 `users.group_id` 设为 `0`，返回 `{"ok": true}`。目标不是普通用户
或当前不属于该分组返回 `400`；作用域外分组返回 `404`。

#### GET /admin/user-groups/{id}/admins

仅限 `admin`。返回分组绑定的部门管理员：

```json
{"admins": [{"id": 2, "username": "dept-admin", "role": "group_admin"}]}
```

分组不存在时返回 `404 group not found`。

#### PUT /admin/user-groups/{id}/admins

仅限 `admin`，全量替换。请求体：`{"user_ids": [2, 3]}` —— `user_ids` 必填，`[]` 清空全部绑定。
每个用户必须存在且当前角色为 `group_admin`（否则 `400`）。响应为替换后的 `admins` 列表，
结构同 `GET`。

#### DELETE /admin/user-groups/{id}

分组仍有活跃子分组时返回 `400 group has child groups`；否则只删除分组本身，**不**级联
用户/密钥。`group_id` 变为悬空的用户回退全局默认规则。

响应 `200 OK`：

```json
{"ok": true}
```

### 3.6 用量查询

#### GET /admin/usage/summary

聚合 token 用量。查询参数：

| 参数 | 类型 | 说明 |
|------|------|------|
| `group_by` | string | `date`（默认）、`model`、`key`、`user` 或 `group`。 |
| `start` / `end` | string | `YYYY-MM-DD`，按业务时区解释；`end` 含当日整天。 |
| `user_id` / `group_id` / `api_key_id` / `provider_model_id` / `service_model_id` | integer | 可选过滤。`provider_model_id` 是实际转发到的上游模型；`service_model_id` 是请求命中的下游服务模型。 |
| `include_descendants` | boolean | 仅对 `group_id` 有意义：为 `true` 时 `group_id` 匹配该分组的整棵子树（含自身与全部后代），缺省 `false` 维持仅匹配单个分组。为真却缺少 `group_id` 时，仅 `admin` 返回 `400 include_descendants requires group_id`（`group_admin` 因先做作用域校验返回 403）；非布尔值返回 `400 invalid include_descendants`。 |

部门作用域接口：`admin` 行为不变；`group_admin` 仅能查询绑定分组及其后代，且必须传作用域内（绑定分组或其后代）的 `group_id`，缺失或越界返回 403，禁止携带非零 `user_id` / `api_key_id`（显式 `0` 为合法 no-op）；`group_by` 仅支持 `date` / `model` / `key`，`user` / `group` 返回 403 `insufficient permission`；`include_descendants=true` 只展开到作用域内的后代分组。

```json
{
  "group_by": "date",
  "rows": [
    {
      "date": "2026-09-01T16:00:00Z",
      "prompt_tokens": 120,
      "completion_tokens": 40,
      "total_tokens": 160,
      "prompt_cache_read_tokens": 0,
      "prompt_cache_write_tokens": 0,
      "request_count": 3,
      "currency": "",
      "cost_vendor_nanos": "0",
      "cost_platform_nanos": "500000000"
    }
  ],
  "total_cost_platform_nanos": "500000000",
  "platform_currency": "CNY"
}
```

`date` 字段仅在 `group_by=date` 时出现。当 `group_by=date`、显式提供合法 `start`/`end` 区间（`start` <= `end`）且跨度不超过 366 天（含首尾）时，区间内缺失日期以零值行补齐并按日期升序返回；其他情况只返回存在数据的日期。无数据时 `rows` 为 `[]`。

金额字段（口径详见 §3.10；金额字段都是十进制字符串，单位为纳元）：

| 字段 | 说明 |
|------|------|
| `cost_platform_nanos` | 结算币种金额（纳元，十进制字符串）。记账时刻已统一到 `platform_currency`，任何聚合维度都可相加。 |
| `cost_vendor_nanos` | 模型币种金额（纳元，十进制字符串）。**仅 `group_by=model` 时有意义**；其余维度可能跨币种、不可相加，恒为 `"0"`。 |
| `currency` | 本行金额的币种。仅 `group_by=model` 时唯一；其余维度取 `MAX(currency)`。 |
| `mixed_currency` | 本行跨越多个计价币种时出现且为 `true`；此时金额要按模型分别看。 |
| `total_cost_platform_nanos` / `platform_currency` | 信封级合计：当前返回各行结算金额之和（纳元，十进制字符串）及其币种。 |

#### GET /admin/usage/logs

逐请求用量明细，按时间倒序。接受与 `summary` 相同的时间区间与 id 过滤，外加 `page`
（默认 1）与 `page_size`（默认 50，上限 500）。

```json
{
  "logs": [
    {
      "id": 1,
      "api_key_id": 3,
      "user_id": 2,
      "group_id": 1,
      "provider_model_id": 1,
      "service_model_id": 2,
      "model": "glm-5.1",
      "provider": "zhipu",
      "agent": "dsh",
      "prompt_tokens": 120,
      "completion_tokens": 40,
      "total_tokens": 160,
      "prompt_cache_read_tokens": 0,
      "prompt_cache_write_tokens": 0,
      "input_characters": 0,
      "prompt_audio_tokens": 0,
      "completion_audio_tokens": 0,
      "input_audio_seconds": 0,
      "status_code": 200,
      "latency": 512,
      "currency": "CNY",
      "cost_vendor_nanos": "500000000",
      "cost_platform_nanos": "500000000",
      "usage_quantity": 0,
      "count_toward_quota": true,
      "created_at": "2026-09-01T16:00:00Z"
    }
  ],
  "total": 42,
  "page": 1,
  "page_size": 50
}
```

`agent` 是请求记账时按当前 `settings.agent_identify_rules` 规则识别出的规范 Agent 标识（例如 `codex`、`dsh`、`openclaw`，或 `curl` 这类产品 token；识别规则与三协议提示词口径见 §3.7「Agent 识别规则」）：规则按配置顺序匹配，首条产生非空名字的规则生效；捕获模式取唯一捕获组文本经规范名口径规范化（ASCII 小写、仅保留 RFC 9110 产品 token 字符、最多 64 字节），固定名模式取固定名。三个聊天入口在提示词改写前结合请求头与系统提示词识别，非聊天入口仅按请求头规则识别。全部未命中或规则为空时取空串 `""`。规则变更不回溯改写历史行；该字段出现前的历史行取值为空串 `""`。

`usage_quantity` 是自定义计价的计费数量：`per_call` 在上游 2xx 时为 `1`，`field` 在上游 2xx 时为响应字段提取到的非负整数数量；token 计价、上游非 2xx、字段未命中或未计费行为 `0`。自定义流量的四个 token 字段恒为 `0`。

音频计量字段（非音频请求均为 `0`）：`input_characters` 是 Speech 输入字符数（字符价口径计费依据）；`prompt_audio_tokens` 是 Transcription 输入音频 token 数（`input_token_details.audio_tokens`）；`completion_audio_tokens` 是 Speech 按音频时长 × 语速 × 20 折算的输出音频 token 数；`input_audio_seconds` 是 Transcription 最终采用的计费时长（秒，0 表示未知）。这四个字段只出现在管理端用量视图（`GET /admin/usage/logs`、`GET /admin/usage/export` 与 `GET /admin/usage/turns` 的 `calls`）；`GET /api/user/usage/logs` 的用户安全行不含它们，`usage_sessions` / `usage_turns` 聚合也不加音频列。`GET /admin/usage/export` 的 JSON 行同样包含该字段，CSV 在原有列末尾依次追加 `usage_quantity` 与 4 个音频列（`input_characters`、`prompt_audio_tokens`、`completion_audio_tokens`、`input_audio_seconds`）——`usage_quantity` 不再是末列。

两者的错误：日期 / `group_by` / id 过滤非法返回 `400`；数据库错误返回 `500`。

#### GET /admin/usage/turns

按轮聚合的用量查询：一轮 = 一次用户提问触发的全部 LLM 调用。按轮内最新调用时间倒序分页，
每轮的 `calls` 按时间升序。

| 参数 | 类型 | 说明 |
|------|------|------|
| `start` / `end` / `user_id` / `group_id` / `api_key_id` / `provider_model_id` / `service_model_id` | — | 参数名与含义同 `/admin/usage/logs`。`user_id` / `group_id` / `api_key_id` 是轮级归属：命中轮次后返回该轮全部调用（含内部路由调用，其归属字段为 0、`count_toward_quota=false`）；`provider_model_id` / `service_model_id` 与 `start` / `end` 作用在调用上，只返回匹配调用并据此重算轮次汇总。 |
| `session_key` | string | 可选，仅本接口接受。非空值必须是 64 位小写十六进制；空表示不过滤，其他取值返回 `400`（`invalid session_key`）。作为调用级筛选：至少有一条匹配调用带该会话键的轮次才入选，轮次汇总只含匹配调用。 |
| `page` / `page_size` | integer | `page` 默认 1；`page_size` 默认 50（上限 500）。非法值返回 `400`（`invalid page` / `invalid page_size`）。 |

排序与分页：轮次按 `MAX(created_at)` 倒序（同一时间按轮次键倒序），先分页取当前页轮次再取调用；
`calls` 按 `created_at` 升序，同一时间按行 id 升序。

汇总口径：`call_count = len(calls)`；`success_count` 为 2xx 调用数，`failure_count` 为其余调用数；
五个 token 字段与 `cost_platform_nanos` 为组内调用求和（`cost_platform_nanos` 为十进制字符串）；
`started_at` 取最早调用的 `created_at`（请求开始），`ended_at` 取最晚调用的 `created_at + latency`，
`duration_ms = ended_at - started_at`（毫秒，非负）；轮级 `api_key_id` / `user_id` / `group_id`
取最早一条 `api_key_id != 0` 的调用，全部为 0 时回到最早调用。

展开会话：传 `session_key=<key>`（会话列表行的 `key`），并只传 `start`、`end`、
`provider_model_id`、`service_model_id` 与分页参数，不传 `user_id` / `group_id` / `api_key_id`。
会话级归属已在会话列表命中，这样展开后的 `total` 与该会话的 `turn_count` 一致；轮级归属筛选
可能命中不同的轮次集合。

`source` 取值：`header`（请求头 `X-Conversation-Request-ID` 显式指定，`turn_id` 为该头原始值）、
`inferred`（无轮次请求头：按显式或派生会话标识 + 计入的真人用户消息序列推断；Codex 提供 `turn_id`
时按会话 + `turn_id` 精确分组）、`single`（单条轮；包括 `turn_key` 为空的历史行，接口把空的
存储 `source` 映射为 `single`）。历史行 `key` 为 `r:<用量行 id>`、`turn_id` 为空串。`currency`
取 `settings.platform_currency`，轮与调用金额均以该币种计。

通用推断适用于所有 chat 客户端（含无会话头、无轮次头的 opencode 等未命中声明表的客户端）：在非
辅助请求、非有状态 Responses（仅带 `previous_response_id` / `conversation` 续接且无 `turn_id`）且
请求体存在计入的真人用户消息时，按「显式会话标识（或派生会话标识）+ 计入用户消息序列」推断；显式
会话标识来自 `settings.session_identify_rules` 头部规则与请求体兜底（见下文「会话识别规则」），全部
缺失时由 Agent 与首条计入用户消息派生 `aigate-auto:<sha256([Agent, 首条计入消息] JSON 数组)前32位>`
（44 字节）会话标识并按 API Key 作用域填入会话键（同 Agent 下同一首条消息的不同会话仍会合并；不同
Agent 不合并）。Codex 提供 `turn_id` 时仍精确分组；已知
客户端（DSH、omp、Claude Code CLI、pi、Kilo Code、Codex）的注入消息过滤与辅助请求判定规则保持不变
（见下）。辅助请求、有状态 Responses、非 chat 入口或没有计入用户消息的请求按 `single` 处理且不派生
会话。

DSH 请求的会话标识按 `settings.session_identify_rules` 解析（默认顺序：全局 `X-Aigate-Session-Id`、
`X-Conversation-Id`；DSH `X-Deepseek-Harness-Session-Id`；通用兜底 `X-Session-Id`、`Session-Id`、
`Session_id`、`X-Client-Request-Id`、`X-Session-Affinity`、`X-Opencode-Session`），最后请求体
`prompt_cache_key`；DSH 父会话头为 `X-Deepseek-Harness-Subagent-Parent-Session-Id`。推断时忽略
DSH 注入的上下文消息（含辅助指令），按计入的用户消息序列分组：
新增真人提问，或满足条件（非紧跟带工具调用的 assistant 之后）的 DSH 通知 / 代理消息会改变序列，
工具续跑保持同一序列；DSH 的会话标题、摘要修复、压缩摘要等辅助请求按 `single` 处理。

omp 请求（`User-Agent` 产品 token 为 `omp`）的会话标识按 `settings.session_identify_rules` 解析
（默认顺序：全局 `X-Aigate-Session-Id`、`X-Conversation-Id`；omp `X-Litellm-Session-Id`；通用兜底
`X-Session-Id`、`Session-Id`、`Session_id`、`X-Client-Request-Id`、`X-Session-Affinity`、
`X-Opencode-Session`），最后请求体 `prompt_cache_key`。推断时忽略 omp 渲染在
`user` 消息中的内联工具输出、工具调用失败反馈、`<system-injection>` / `<title-request>` /
`<recap>` / `<composer-prediction>` 等注入消息以及非用户插话的 `<system-notice>`，按计入的
用户消息序列分组（新增真人提问——含用户工作期间的插话——会改变序列，工具续跑保持同一序列）；
只有注入/辅助消息的请求按 `single` 处理。

pi 请求（`User-Agent` 产品 token 为 `pi`）的会话标识按 `settings.session_identify_rules` 解析
（默认顺序：全局 `X-Aigate-Session-Id`、`X-Conversation-Id`，无 pi 专用规则，随后通用兜底
`X-Session-Id`、`Session-Id`、`Session_id`、`X-Client-Request-Id`、`X-Session-Affinity`、
`X-Opencode-Session`），最后请求体 `prompt_cache_key`。推断时忽略
注入在 `user` 消息中的 `<hindsight_*>` 等上下文消息，承接上一 Agent 的上下文消息只取
`[End of prior conversation context. ...]` 标记之后的真实提问，按计入的用户消息序列分组（新增
真人提问会改变序列，工具续跑保持同一序列）；下一条指令预测与上下文摘要等辅助请求按 `single`
处理。

Claude Code CLI 请求（`User-Agent` 产品 token 为 `claude-cli`）的会话标识按
`settings.session_identify_rules` 解析（默认顺序：全局 `X-Aigate-Session-Id`、`X-Conversation-Id`；
Claude 仅 `X-Claude-Code-Session-Id`，无默认 Claude 父会话规则；通用兜底 `X-Session-Id`、
`Session-Id`、`Session_id`、`X-Client-Request-Id`、`X-Session-Affinity`、`X-Opencode-Session`），
其次请求体 `metadata.user_id` JSON 字符串内的 `session_id`
（也接受对象形态或 `metadata.session_id` 直接值），最后 `prompt_cache_key`；轮次键基于该会话标识
与计入用户消息序列生成。推断时忽略 Claude Code 的本地斜杠命令及其输出、`Tool loaded.`、
transcript 包装与注入的 `user` 消息，按计入的用户消息序列分组（新增真人提问会改变序列，工具续跑
保持同一序列）；会话标题生成、安全监控与对话摘要等辅助请求按 `single` 处理。

Kilo Code 请求（`User-Agent` 产品 token 为 `kilo-code`）的会话标识按 `settings.session_identify_rules`
解析（默认顺序：全局 `X-Aigate-Session-Id`、`X-Conversation-Id`；通用兜底 `X-Session-Id`、
`Session-Id`、`Session_id`、`X-Client-Request-Id`、`X-Session-Affinity`、`X-Opencode-Session`；
最后 kilo-code `X-Kilocode-Taskid`），最后请求体 `prompt_cache_key`。推断时忽略合成的
`<environment_details>` 块、`<system-reminder>` 块以及最大步数提示、后台任务续跑等内部注入的
`user` 消息，按计入的用户消息序列分组（新增真人提问会改变序列，工具续跑保持同一序列）；会话标题
生成、上下文压缩与对话摘要等辅助请求按 `single` 处理。

Codex 请求（`User-Agent` 产品 token 为 `codex`，如 `codex_cli_rs` / `codex_exec` / `Codex Desktop`，
或带 `originator: codex*` / `x-codex-turn-metadata`）：有 `turn_id` 时按 `thread_id`（缺省回退
`session_id`）+ `turn_id` 精确分组（不受 Responses `previous_response_id` / `conversation`
续接的单条限制，同一 `turn_id` 下的工具循环与多模型调用归为一轮；子代理轮次按各自的 `turn_id`
独立成轮）。`turn_id` 依次取请求体 `client_metadata["x-codex-turn-metadata"]`（权威）、HTTP 头
`x-codex-turn-metadata`、扁平 `client_metadata.turn_id`。请求头 `session-id`、`thread-id`、
`x-client-request-id`（Codex 中其值等于 `thread_id`）与请求体 `prompt_cache_key` 用于补充会话标识。
无 `turn_id` 时回退为「会话 + 计入用户消息序列」推断（仅带 `previous_response_id` /
`conversation` 续接且无 `turn_id` 的有状态 Responses 仍按 `single` 处理），忽略
`# AGENTS.md instructions`、`<environment_context>`、`<turn_aborted>` 等 Codex 注入的 `user`
上下文包装；`request_kind` 为
`prewarm` / `compaction` / `memory` 的请求以及 `thread_title` / `memory_consolidation`
来源的辅助请求按 `single` 处理。

每条调用另带 `endpoint`（命中的数据面端点，无法归类或内部调用时为空串）与 `request_id`
（对应请求日志行 ID / `X-AIGate-Request-Id`，可用于在 `/admin/request-logs` 中定位该次调用；
路由内部调用 `decision` / `llm` 的用量行指向各自的内部请求日志行（`/internal/routing/*`）；
未启用 requestlog 或历史行为空串）。调用内其余字段与 `/admin/usage/logs` 的行对象一致。

```json
{
  "turns": [
    {
      "key": "8f3c2a0b9d4e5f60718293a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4",
      "source": "header",
      "turn_id": "conv-123",
      "started_at": "2026-09-01T16:00:00Z",
      "ended_at": "2026-09-01T16:00:00.768Z",
      "duration_ms": 768,
      "api_key_id": 3,
      "user_id": 2,
      "group_id": 1,
      "call_count": 2,
      "success_count": 2,
      "failure_count": 0,
      "prompt_tokens": 240,
      "completion_tokens": 80,
      "total_tokens": 320,
      "prompt_cache_read_tokens": 0,
      "prompt_cache_write_tokens": 0,
      "cost_platform_nanos": "1000000000",
      "calls": [
        {
          "id": 10,
          "api_key_id": 3,
          "user_id": 2,
          "group_id": 1,
          "provider_model_id": 1,
          "service_model_id": 2,
          "model": "glm-5.1",
          "provider": "zhipu",
          "agent": "dsh",
          "endpoint": "/v1/chat/completions",
          "prompt_tokens": 120,
          "completion_tokens": 40,
          "total_tokens": 160,
          "prompt_cache_read_tokens": 0,
          "prompt_cache_write_tokens": 0,
          "status_code": 200,
          "latency": 512,
          "currency": "CNY",
          "cost_vendor_nanos": "500000000",
          "cost_platform_nanos": "500000000",
          "usage_quantity": 0,
          "count_toward_quota": true,
          "created_at": "2026-09-01T16:00:00Z",
          "request_id": "req-abc"
        },
        {
          "id": 11,
          "api_key_id": 3,
          "user_id": 2,
          "group_id": 1,
          "provider_model_id": 1,
          "service_model_id": 2,
          "model": "glm-5.1",
          "provider": "zhipu",
          "agent": "dsh",
          "endpoint": "/v1/messages",
          "prompt_tokens": 120,
          "completion_tokens": 40,
          "total_tokens": 160,
          "prompt_cache_read_tokens": 0,
          "prompt_cache_write_tokens": 0,
          "status_code": 200,
          "latency": 256,
          "currency": "CNY",
          "cost_vendor_nanos": "500000000",
          "cost_platform_nanos": "500000000",
          "usage_quantity": 0,
          "count_toward_quota": true,
          "created_at": "2026-09-01T16:00:00.512Z",
          "request_id": "req-def"
        }
      ]
    }
  ],
  "total": 12,
  "page": 1,
  "page_size": 50,
  "currency": "CNY"
}
```

错误：日期 / id 过滤 / `session_key` / 分页非法返回 `400`（`session_key` 仅本接口接受）；数据库错误返回 `500`。旧的
`/admin/usage/logs` 与 `/admin/usage/export` 的字段与语义保持不变；`/api/user/usage/logs`
保留其分页与隔离语义，字段改为 §4.3 所述的服务端模型安全字段。

#### GET /admin/usage/sessions

以 `sessions` 会话实体聚合的用量查询。一个会话 = `sessions` 中按 `session_key` 记录的会话实体及其在
`llm_usage_logs` 中的全部调用（可包含多轮、辅助请求与内部路由调用）。会话在首次写入用量账本的
同一事务内创建，保存 `session_id`、`parent_session_id`（subagent 场景）、归属快照与首末活动时间；
旧 `session_workdirs` 与历史用量会话在升级/启动时一次性迁移回填（历史父会话标识为空）。按会话内
匹配调用的最近活动时间（`MAX(created_at)` 倒序，同一时间按会话键倒序）分页。响应只含摘要，
不内联轮次或调用明细；展开会话请用 `GET /admin/usage/turns?session_key=<key>`。

| 参数 | 类型 | 说明 |
|------|------|------|
| `start` / `end` / `user_id` / `group_id` / `api_key_id` / `provider_model_id` / `service_model_id` | — | 参数名与含义同 `/admin/usage/logs`。`user_id` / `group_id` / `api_key_id` 是会话级归属：按 `sessions` 实体的创建时归属快照字段命中整个会话，不受调用级 `provider_model_id` / `service_model_id` / `start` / `end` 条件影响。模型与日期条件作用在调用上：只返回至少有一条匹配调用的会话，会话汇总按匹配调用重算。 |
| `page` / `page_size` | integer | `page` 默认 1；`page_size` 默认 50（上限 500）。非法值返回 `400`（`invalid page` / `invalid page_size`）。 |

范围与会话标识：仅包含存在 `sessions` 实体且 `session_key` 非空的会话。会话标识由
`settings.session_identify_rules` 及既有客户端请求体兜底解析（见下文「会话识别规则」），独立于
轮次分类：一个请求无论被归为 `header`、`inferred` 还是 `single` 轮，是辅助请求还是内部路由调用，
只要解析出会话标识就归入其会话。会话标识先去空白；超过 128 字节、非法 UTF-8 或含 C0/DEL
控制字符的标识按缺失处理。`session_id` 与 `parent_session_id` 取自 `sessions` 实体。会话键包含
API Key 作用域（`api_key_id` + 标识哈希）：同一 `session_id` 在不同 API Key 下是互不合并的两个会话。
历史 `llm_usage_logs` 会话在升级/启动时一次性回填 `sessions`（无会话标识的旧行不出现）。

无显式会话标识的 chat 请求在轮次推断成功时由派生标识进入会话列表：派生标识为
`aigate-auto:<sha256([Agent, 首条计入用户消息] JSON 数组)前32位>`，`session_id` 以 `aigate-auto:` 开头（非 chat 入口、
辅助请求、有状态 Responses 与无计入用户消息的请求不派生，仍不进入会话列表）。派生会话只按
API Key 作用域、Agent 与首条计入用户消息分组；已知限制是同一 API Key 同 Agent 下首条计入用户消息
相同的不同会话会合并为一个会话，计入用户消息序列完全相同的轮次也会合并（例如同内容重复脚本/请求）；
不同 API Key 或不同 Agent 之间不合并。

归属与元数据：`api_key_id` / `user_id` / `group_id` / `session_id` / `parent_session_id` 取自
`sessions` 实体。实体在首次写入用量账本时记录当时的归属快照；后续只补空字段，不覆盖已有归属。
密钥中途改分组/归属不会改变已创建会话的归属快照（旧行为按调用重算归属的限制已随 `sessions` 表引入
而取消）。

汇总口径：`turn_count` 为匹配调用去重后的轮次数（按 `turn_key`，历史行回退 `r:<id>`），包含
`single` 轮——等于只带 `session_key`、调用级筛选与分页展开该会话时轮次接口返回的 `total`；
`call_count` 为匹配调用数；`success_count` 为 2xx 调用数，`failure_count` 为其余调用数；五个 token
字段与 `cost_platform_nanos`（十进制字符串）为匹配调用之和；`started_at = min(created_at)`、
`ended_at = max(created_at + latency)` 均按匹配调用计算（`created_at` 为请求开始时刻、`latency`
为其耗时毫秒）；`agents` 为非空 `agent` 去重后升序列表；`models` 为非空 `{provider, model}` 去重后
按 `provider`、`model` 升序列表。`parent_session_id` 为父会话标识（无则空串）。响应不内联 `turns` 或 `calls`。

```json
{
  "sessions": [
    {
      "key": "[REDACTED]",
      "session_id": "conv-123",
      "parent_session_id": "",
      "started_at": "2026-09-01T16:00:00Z",
      "ended_at": "2026-09-01T16:00:00.768Z",
      "api_key_id": 3,
      "user_id": 2,
      "group_id": 1,
      "turn_count": 1,
      "call_count": 2,
      "success_count": 2,
      "failure_count": 0,
      "prompt_tokens": 240,
      "completion_tokens": 80,
      "total_tokens": 320,
      "prompt_cache_read_tokens": 0,
      "prompt_cache_write_tokens": 0,
      "cost_platform_nanos": "1000000000",
      "agents": ["dsh"],
      "models": [
        { "provider": "zhipu", "model": "glm-5.1" }
      ]
    }
  ],
  "total": 1,
  "page": 1,
  "page_size": 50,
  "currency": "CNY"
}
```

排序与分页：会话按匹配调用的 `MAX(created_at)` 倒序（同一时间按会话键倒序）；`total` 为匹配会话数，
只对当前页会话键聚合。`sessions` 恒为数组（空结果 `[]`）。`currency` 取 `settings.platform_currency`，
所有 `cost_platform_nanos` 均以该币种计。错误：无有效 token 返回 `401`，非管理员 token（如
`group_admin`）返回 `403`，日期 / id 筛选 / 分页非法返回 `400`，数据库错误返回 `500`。`session_key`
不是本接口参数；格式非法的 `session_key` 只在 `/admin/usage/turns` 返回 `400 invalid session_key`。

#### GET /admin/usage/export

以文件流导出用量明细（字段与 `/admin/usage/logs` 一致）；过滤参数与 `logs` 同源；导出按批流式写出（不会整表载入内存）。CSV 表头在 `usage_quantity` 之后追加 4 个音频计量列 `input_characters`、`prompt_audio_tokens`、`completion_audio_tokens`、`input_audio_seconds`（`usage_quantity` 不再是末列）；JSON 导出行同样包含这 4 个字段。

| 参数 | 类型 | 说明 |
|------|------|------|
| `format` | string | `csv`（默认）或 `json`；其余取值返回 `400 format must be csv or json`。 |
| `start` / `end` / `user_id` / `group_id` / `api_key_id` / `provider_model_id` / `service_model_id` | — | 语义同 `/admin/usage/logs`。 |

- `format=csv` → `text/csv` 附件，首行为表头（`id,api_key_id,user_id,group_id,provider_model_id,service_model_id,model,provider,agent,prompt_tokens,completion_tokens,total_tokens,prompt_cache_read_tokens,prompt_cache_write_tokens,status_code,latency,cost_vendor_nanos,cost_platform_nanos,created_at,usage_quantity,input_characters,prompt_audio_tokens,completion_audio_tokens,input_audio_seconds`）。
- `format=json` → `{"logs": [ … ]}` 流式输出，行对象与 `logs` 一致（含 `agent`、`cost_vendor_nanos`、`cost_platform_nanos`、`usage_quantity`、`currency` 与 4 个音频计量字段）。

两种格式里的金额都是**整数纳元**的十进制数字串（CSV 列与 JSON 字段同名），单位与两列含义见 §3.10。

```bash
curl -OJ "http://127.0.0.1:8080/admin/usage/export?format=csv&start=2026-09-01" \
  -H "Authorization: Bearer <ADMIN_TOKEN>"
```

#### GET /admin/usage/dashboard

按维度查询用量 Dashboard。仅统计已记账且计入配额的请求（含失败）；旧 `summary`/`logs`/`export` 的字段与语义保持不变。

| 参数 | 类型 | 说明 |
|------|------|------|
| `group_by` | string | `date`（默认）、`model`、`key`、`user`、`group`、`endpoint`、`agent` 或 `status_code`。 |
| `start` / `end` | string | `YYYY-MM-DD`，按业务时区解释；`end` 含当日整天；都不传则不限日期；非法日期或 `start > end` 返回 `400`。 |
| `provider_model_id` / `service_model_id` / `api_key_id` / `user_id` / `group_id` | integer | 可选精确过滤；参数出现即过滤，所以显式 `0` 也生效（`group_id=0` 表示未分组，`service_model_id=0` 表示未解析下游模型的流量）；出现但非合法非负整数返回 `400`。 |
| `endpoint` | string | 可选精确过滤；参数出现即过滤，`endpoint=` 匹配空串（无法归类的流量）。 |
| `agent` | string | 可选精确过滤，值为记账时按当前 `settings.agent_identify_rules` 规则识别得到的规范名（与 `/admin/usage/logs` 的 `agent` 字段同一口径，见 §3.7）。仅允许与 `group_by=agent` 或 `group_by=date` 组合（两者均可再带 `endpoint`），且不能与模型 / 密钥 / 用户 / 分组的 id 过滤同时使用，其他组合返回 `400`。参数出现即过滤，`agent=` 匹配未知智能体（空串）；与 `group_by=date` 组合时得到该智能体的按日走势。 |
| `sort` | string | `cost`（默认）、`requests`、`tokens`、`success_rate` 或 `dimension`；`date` 与 `status_code` 固定升序。 |
| `order` | string | `asc` 或 `desc`（默认）。 |
| `limit` / `offset` | integer | `limit` 默认 50（上限 500），`offset` 默认 0；两者只影响 `rows`。 |

表选择（单表回答，不支持跨类过滤；如 `group_by=key` 同时带 `group_id` 等组合返回 `400`）：`date` 单独或仅带 `endpoint` 读 `daily_usage_keys`；`date` 带 `agent`（可再带 `endpoint`）读 `daily_usage_agents`；`date` 带一类实体过滤读该实体日表；`model`/`key`/`user`/`group` 各读其日表；`endpoint` 聚合 `daily_usage_keys`；`status_code` 读 `daily_usage_errors`（仅失败请求）。`totals` 与 `row_count` 始终覆盖完整过滤集合。按 `success_rate` 排序时无请求的行按 `0` 计。

```json
{
  "group_by": "model",
  "platform_currency": "CNY",
  "row_count": 123,
  "coverage_start": "2026-09-01",
  "rows": [
    {
      "provider_model_id": 1,
      "service_model_id": 2,
      "request_count": 3,
      "success_count": 2,
      "failure_count": 1,
      "prompt_tokens": 120,
      "completion_tokens": 40,
      "total_tokens": 160,
      "prompt_cache_read_tokens": 0,
      "prompt_cache_write_tokens": 0,
      "latency_sum_ms": 900,
      "timed_requests": 3,
      "cost_platform_nanos": "500000000"
    }
  ],
  "totals": {
    "request_count": 3,
    "success_count": 2,
    "failure_count": 1,
    "prompt_tokens": 120,
    "completion_tokens": 40,
    "total_tokens": 160,
    "prompt_cache_read_tokens": 0,
    "prompt_cache_write_tokens": 0,
    "latency_sum_ms": 900,
    "timed_requests": 3,
    "cost_platform_nanos": "500000000"
  }
}
```

每行只包含 `group_by` 选中的维度字段：按日期为 `date`；按模型为 `provider_model_id` 与 `service_model_id`；按密钥为 `api_key_id`；按用户为 `user_id`；按分组为 `group_id`；按智能体为 `agent`；按端点为 `endpoint`；按状态码为 `date`、`endpoint` 与 `status_code`。未选中的维度字段省略；选中的维度即使值为 `0` 或 `""` 也显式序列化，不省略。`status_code` 的行只有 `date`、`endpoint`、`status_code` 与 `request_count`，其 `totals` 只有 `request_count`。`coverage_start` 是所查数据表的最早日期，无数据时为 `null`。`cost_platform_nanos` 是结算币种纳元的十进制字符串；本接口不返回模型币种。

`GET /admin/usage/dashboard?group_by=agent` 返回形如 `{"agent": "dsh", …指标}` 的行（未知智能体为 `agent: ""`）；`GET /admin/usage/dashboard?group_by=date&agent=dsh` 返回该智能体的按日走势（行内不带 `agent` 字段）。

#### GET /admin/usage/group-tree

分组树用量报表：返回全部活跃分组（按 id 升序、零值补齐）及各自的自身用量（`direct`）与子树用量
（`subtree`，含自身与全部后代，包含已软删除后代的用量）。未分组流量（`group_id=0`）不进入结果。
数据取自 `daily_usage_groups` 异步日汇总，口径与用量看板一致。

| 参数 | 类型 | 说明 |
|------|------|------|
| `start` / `end` | string | `YYYY-MM-DD`，按业务时区解释；`end` 含当日整天；都不传则不限日期；非法日期或 `start > end` 返回 `400`。 |

```json
{
  "platform_currency": "CNY",
  "coverage_start": "2026-09-01",
  "groups": [
    {
      "id": 1,
      "name": "root",
      "parent_group_id": 0,
      "direct": { "request_count": 1, "total_tokens": 120 },
      "subtree": { "request_count": 1, "total_tokens": 120 }
    }
  ]
}
```

`direct` 与 `subtree` 的字段与 `/admin/usage/dashboard` 的 `totals` 一致：`request_count`、
`success_count`、`failure_count`、`prompt_tokens`、`completion_tokens`、`total_tokens`、
`prompt_cache_read_tokens`、`prompt_cache_write_tokens`、`latency_sum_ms`、`timed_requests`、
`cost_platform_nanos`。`coverage_start` 是过滤区间内日汇总表的最早日期，无数据时为 `null`。

错误：日期非法返回 `400`；数据库错误返回 `500`。

#### GET /admin/usage/budgets

管理端预算页的批量实时视图：一次返回全局、分组、普通用户、密钥四层预算规则的窗口与已用量。
需管理面 token（`Authorization: Bearer <ADMIN_TOKEN>`，见 §3 管理面）。

| 数组 | 规则来源 | 用量口径 |
|------|----------|----------|
| `global` | `settings.global_token_quota_rules` | 全站 |
| `groups[].usages` | `user_groups.global_token_quota_rules` | 该分组整棵子树（含自身与全部后代） |
| `users[].usages` | 普通用户的显式 `token_quota_rules` | 该用户本人的全部用量 |
| `keys[].usages` | `api_keys.token_quota_rules` | 该单个密钥 |

`users` 只列出普通用户（不含项目主体），且只反映本人显式配置的规则——从组默认成员规则或
`settings.default_token_quota_rules` 继承的策略不会出现在这里。规则为空、非法或 `[]` 的实体
仍会返回条目，其 `usages` 为 `[]`。`groups`、`users`、`keys` 三个数组均按实体 id 升序。

响应 `200 OK`：

```json
{
  "global": [
    {"rule_index": 0, "mode": "day", "limit": 100, "unit": "token", "used": "13",
     "active": true, "period_start": 1775088000, "period_end": 1775174400}
  ],
  "groups": [
    {"group_id": 1, "usages": [
      {"rule_index": 0, "mode": "day", "limit": 100, "unit": "token", "used": "10",
       "active": true, "period_start": 1775088000, "period_end": 1775174400}
    ]},
    {"group_id": 2, "usages": []}
  ],
  "users": [
    {"user_id": 2, "usages": [
      {"rule_index": 0, "mode": "month", "limit": 500, "unit": "token", "used": "6",
       "active": true, "period_start": 1775001600, "period_end": 1777676800}
    ]}
  ],
  "keys": [
    {"api_key_id": 3, "usages": [
      {"rule_index": 0, "mode": "day", "limit": 100, "unit": "token", "used": "6",
       "active": true, "period_start": 1775088000, "period_end": 1775174400}
    ]}
  ]
}
```

每条 `usages[]` 与 §4.2 的规则视图同形（`RuleUsage`）。错误：数据库错误返回 `500`。

#### GET /admin/usage/reconciliation

对账报表：汇总持久账本（`llm_usage_logs`）、配额预占（`quota_reservations` /
`quota_reservation_items`）与派生投影队列（`usage_outbox`）。需管理员访问 token。

| 参数 | 类型 | 说明 |
|------|------|------|
| `start` / `end` | string | 可选，半开 UTC 区间 `[start, end)`：`YYYY-MM-DD` 按业务时区解释（日期形式的 `end` 含当日整天），或 RFC 3339 时刻。非法值返回 `400 invalid start` / `invalid end`；倒置区间返回 `400 invalid time range`。**时间区间只过滤 `ledger`**（按 `llm_usage_logs.created_at`）；`reservations` 与 `outbox` 反映查询时刻的当前状态，不随时间范围变化。 |

响应 `200 OK`：

```json
{
  "ledger": {
    "rows": 3,
    "count_toward_quota_rows": 2,
    "non_quota_rows": 1,
    "total_tokens": 150,
    "total_cost_platform_nanos": "750",
    "unpriced_rows": 1
  },
  "reservations": {
    "status_counts": {"active": 2, "settled": 4, "released": 1, "expired": 1},
    "active_reserved_amount": 30,
    "overshoot_count": 1,
    "overshoot_total": 5,
    "settled_missing_usage_id": 0,
    "settled_missing_usage_row": 0,
    "released_with_usage_row": 0,
    "expired_with_usage_row": 0,
    "active_overdue": 1
  },
  "outbox": {
    "pending": 2,
    "dead": 1,
    "dead_samples": [
      {"usage_id": "…", "attempts": 10, "last_error": "…", "updated_at": "2026-12-27T04:00:00Z"}
    ]
  }
}
```

- `ledger.rows` 是区间内 `llm_usage_logs` 行数；`count_toward_quota_rows` / `non_quota_rows` 按 `count_toward_quota` 拆分；`total_tokens` 是 `total_tokens` 合计；`total_cost_platform_nanos` 是 `cost_platform_nanos` 合计（平台结算币种纳元，十进制字符串）；`unpriced_rows` 统计 `price_id = 0`（未选中价目/计价失败）的行数。
- `reservations.status_counts` 按状态统计预占条数（`active` / `settled` / `released` / `expired`）。`active_reserved_amount` 汇总整单 `active` 且未过期预占（`expires_at > now`）的明细 `reserved_amount`，是跨明细的原始诊断合计：不同桶/作用域（`global` / 分组 / 用户或项目 / 密钥 / `model`）以及 `token` 与 `cost` 两种单位的数值都按原值相加，因此它不是单一单位或单一作用域的总量，不能直接与某条配额上限比较。`overshoot_count` / `overshoot_total` 统计 `settled` 预占明细中 `actual_amount > reserved_amount` 的项数与 `actual_amount - reserved_amount` 合计，同样是跨作用域、跨单位的原始相加（属估算偏差，不是并发超卖）。
- `reservations` 一致性异常：`settled_missing_usage_id`（`settled` 缺 `usage_id`）、`settled_missing_usage_row`（`settled` 的 `usage_id` 关联不到账本行）、`released_with_usage_row` / `expired_with_usage_row`（`released` / `expired` 仍关联存在账本行）、`active_overdue`（`active` 且 `expires_at` 已过但尚未被清理改写成 `expired`，不计入 `active_reserved_amount`）。
- `outbox.pending` / `outbox.dead` 分别统计该状态的 outbox 条数。`outbox.dead_samples` 按 `updated_at` 倒序最多列出 20 条死信，每条含 `usage_id`、`attempts`、`last_error`、`updated_at`；无死信时为 `[]`。

错误：时间非法 `400`、无凭据 `401`、非管理员 `403`、数据库错误 `500`。

#### POST /admin/usage/outbox/retry

重驱动 outbox 死信：命中的 `status='dead'` 行置回 `pending`、`attempts` 清零、`next_attempt_at` 设为当前时刻，供 worker 重新投递。请求体可选（省略或为空等价于 `{}`）：

```json
{"usage_ids": ["0123…cdef"]}
```

`usage_ids` 省略、为空数组或 `null` 时重驱动全部死信，否则只匹配列出的 `usage_id`。返回 `200 OK` 与 `{"retried": n}`（本次置回 `pending` 的行数）。非法 JSON 返回 `400 invalid json body: ...`；无凭据 `401`、非管理员 `403`、数据库错误 `500`。

### 3.7 全局设置

全局设置以单行存储。

| 字段 | 类型 | 说明 |
|------|------|------|
| `default_token_quota_rules` | string | 规则数组的 JSON 文本，作用于既无个人规则也无组默认成员规则的用户。 |
| `global_token_quota_rules` | string | Org 档规则数组的 JSON 文本；始终生效，不再被组规则覆盖。 |
| `quota_unit` | string | 全局预算计量单位：`token` = Token 数量，`cost` = 平台结算币种金额（`platform_currency`）；实际缺省 `token`。所有预算规则必须使用该单位，详见下文「全局预算计量单位」。 |
| `global_quota_scope` | string | 兼容字段（`site` 或 `group`）：仍校验与存储，但不再影响配额判定。 |
| `global_rpm_limit` | integer | 全站（Org）整体每分钟请求数上限；默认 `0` = 不限。 |
| `global_tpm_limit` | integer | 全站（Org）整体每分钟 token 数上限；默认 `0` = 不限。 |
| `global_max_parallel_requests` | integer | 全站（Org）最大并发请求数；默认 `0` = 不限。 |
| `user_key_limit` | integer | 每用户自助密钥数量上限，默认 `5`；`0` = 不限（见 §4.4）。 |
| `platform_currency` | string | 平台结算币种（ISO 4217 大写），默认 `CNY`。每笔请求的 `cost_platform_nanos` 按记账时刻汇率折算到该币种并定死。 |
| `agent_ua_rules` | array | 旧版 User-Agent 规则视图（兼容字段）：当前生效规则中 User-Agent 头规则的子集，元素严格只含 `pattern` 与可选 `name`（`name` 为空时省略该键），**恒为数组**（`[]` 不为 `null`）。完整识别规则见 `agent_identify_rules`；读写与兼容合并语义见下文。 |
| `agent_identify_rules` | array | 完整有序 Agent 识别规则数组（OpenAPI `Settings.required` 包含本字段，**恒为数组**，空列表为 `[]`）。元素结构 `{source?, header?, pattern, name?}`（仅 `pattern` 必填），数组顺序即匹配优先级，最多 100 条。识别结果同时作用于用量 `agent` 维度与 Agent 上下文策略（§3.17）；结构、校验、默认 11 条规则与迁移行为详见下文「Agent 识别规则」。 |
| `agent_workdir_rules` | array | 工作目录抽取规则数组（OpenAPI `Settings.required` 包含本字段，**恒为数组**，空列表为 `[]`）。元素结构 `{agent, pattern}`（两者必填，`additionalProperties: false`），数组顺序即匹配优先级，最多 100 条。服务启动时列未初始化会写入默认 3 条种子规则（`codex`/`kilo-code`/`dsh`）；显式保存 `[]` 后重启不会重写。仅作用于 `/my` 个人看板的 `work_dir` 聚合；结构、校验、默认种子与保存行为详见下文「工作目录规则」。 |
| `session_identify_rules` | array | 会话与父会话识别规则数组（OpenAPI `Settings.required` 包含本字段，**恒为数组**，空列表为 `[]`）。元素结构 `{agent?, header?, parent_header?}`（`additionalProperties: false`，`header`/`parent_header` 至少填一个），数组顺序即匹配优先级，最多 100 条。服务启动时列未初始化会写入默认种子；显式保存 `[]` 后重启不会重写。结果写入 `sessions` 表并驱动 `llm_usage_logs.session_key`/`session_id`；结构、校验、默认种子与保存行为详见下文「会话识别规则」。 |
| `smtp_host` | string | SMTP 主机；`""` = 邮件通道关闭（站内通知照常工作）。 |
| `smtp_port` | integer | SMTP 端口；配置 `smtp_host` 时必填且在 1..65535。 |
| `smtp_username` | string | SMTP 用户名；`""` = 不认证；`smtp_host` 非空且用户名非空时必须有已保存密码。 |
| `smtp_password_set` | bool | **只读输出**：是否已保存 SMTP 密码；密码、密文与掩码永不返回。 |
| `smtp_from` | string | 发件人地址（`a@b` 或 `显示名 <a@b>`）；配置 `smtp_host` 时必填。 |
| `smtp_security` | string | 连接加密方式：`none`、`starttls`（默认）或 `tls`；始终校验证书，不提供跳过证书校验的开关。 |
| `public_base_url` | string | 站点基础地址（站点源地址、不含路径，如 `https://aigate.example.com`）：通知邮件据此追加 UI 路径（如 `/ui/...`）拼成绝对链接，OIDC 回调地址也由它派生为 `<public_base_url>/api/auth/oidc/callback`；可为 `""`，尾部 `/` 保存时去掉。未启用 OIDC 时可保存带路径的地址，但启用 OIDC 时会拒绝。 |
| `cost_alert_enabled` | bool | 成本告警总开关；默认 `true`。为 `false` 时跳过燃烧率与成本突增评估（覆盖配置与 showback 不受影响，见 §3.19）。 |
| `cost_burn_threshold_percent` | integer | 燃烧率阈值百分比，1..100，默认 `90`；触发规则见 §3.19。 |
| `cost_spike_multiplier` | number | 成本突增倍率，1..1000，默认 `2`。 |
| `cost_spike_min_amount` | integer | 成本突增最小金额（结算币种整单位，`>= 0`），默认 `1`；`0` = 无门槛。 |
| `oidc_enabled` | bool | OIDC 单点登录总开关；默认 `false`。 |
| `oidc_issuer_url` | string | OIDC issuer URL；未设置时为空串。非空须为 `https` 绝对 URL（仅 `localhost` / `127.0.0.1` 允许 `http`），不含 userinfo、查询或片段，最长 512 字节，且须与 IdP 的 `issuer` 值逐字节一致（含末尾 `/`）。 |
| `oidc_client_id` | string | OIDC 客户端 ID；未设置时为空串，最长 255 字节。 |
| `oidc_client_secret_set` | bool | **只读输出**：是否已保存 OIDC 客户端密钥；密钥、密文与掩码永不返回。 |
| `oidc_display_name` | string | 登录按钮显示名；空串表示使用默认文案，最长 64 字节。 |

#### GET /admin/settings

本读取为部门作用域接口：`admin` 返回完整 `Settings`；`group_admin` 只返回 3 个展示字段 `default_token_quota_rules`、`quota_unit`、`platform_currency`，不含 SMTP 字段、`agent_ua_rules`、`agent_identify_rules`、`agent_workdir_rules`、`session_identify_rules`、`public_base_url`、OIDC 字段等其它设置。`PUT /admin/settings` 仍仅 `admin` 可用。

服务启动时创建默认行；启动阶段识别规则引擎（`agentUAEng.Start`）若发现 `settings.agent_identify_rules` 列
为空串（尚未初始化），会先执行一次性种子或迁移并写回该新列（旧 `agent_ua_rules` 列不再由引擎或 `PUT` 写入）：
旧 `agent_ua_rules` 也为空时写入 **12 条默认规则**（9 条专用 `User-Agent` 规则 + 2 条预置 OpenClaw/Hermes
`system_prompt` 规则 + 1 条 `User-Agent` 首 token 兜底规则，见下文「Agent 识别规则」）；旧 `agent_ua_rules`
非空（如旧版默认 9 条或自定义 UA 规则）时解析旧规则，把尚未存在的两条内置 `system_prompt` 规则（按 `name` 或
`pattern` 判重）插入默认 `User-Agent` 兜底规则 `^([^/;(\s]+)` 之前（无兜底规则则追加到末尾），
再写入新列。管理员显式保存 `[]` 后重启不会重新写入种子。此外，启动阶段（`Start`，非 `Reload`）若库中
`agent_identify_rules` 与旧版未改动的 11 条默认种子语义等价，会通过 CAS 自动替换为当前 12 条默认种子
（自定义或修改过的规则不迁移）。
`settings.agent_workdir_rules` 列为空串（尚未初始化）时同样由启动阶段一次性写入默认 **3** 条工作目录
种子规则（`codex`、`kilo-code`、`dsh`，该字段没有旧列可迁移，见下文「工作目录规则」）；显式保存 `[]`
后重启不会重新写入，恒为数组。
`settings.session_identify_rules` 列为空串（尚未初始化）时同样由启动阶段一次性写入默认会话识别
种子规则（17 条：全局 `X-Aigate-Session-Id`、`X-Conversation-Id`；Claude `X-Claude-Code-Session-Id`；
Codex `Thread-Id`；DSH 会话/父会话；omp `X-Litellm-Session-Id`；OpenCode 会话/父会话；
kilo-code `X-Kilocode-Taskid`；底部通用兜底，见下文「会话识别规则」）；显式保存 `[]` 后重启不会重新
写入，恒为数组。启动时若已存规则与旧 41 条默认种子语义等价，会自动替换为新 17 条默认；管理员自定义
规则或显式 `[]` 不动。

除规则字段外其余字段默认 `"[]"`、`"[]"`、`token`、`site`、`0`、`0`、`0`、`5`、`CNY`；SMTP 字段默认
`smtp_security = "starttls"`，其余为空/`0`（因此 `smtp_password_set` 为 `false`）；OIDC 字段默认 `oidc_enabled = false`、其余为空串（因此 `oidc_client_secret_set` 为 `false`）；成本告警字段默认
`cost_alert_enabled = true`、`cost_burn_threshold_percent = 90`、`cost_spike_multiplier = 2`、
`cost_spike_min_amount = 1`。

`GET` 的 `agent_identify_rules` 返回当前完整规则（仅在新列仍为空串的未初始化兼容环境下回退读取旧
`agent_ua_rules` 列）；`agent_ua_rules` 是从同一组规则中筛出的 `User-Agent` 头规则子集（只含 `pattern`
与非空 `name`）。因此全新默认配置下 `agent_identify_rules` 有 **12** 条，而 `agent_ua_rules` 有 **10** 条；
两者都返回已存储规则的当前视图，显式清空后均为 `[]`。

```json
{
  "default_token_quota_rules": "[]",
  "global_token_quota_rules": "[]",
  "quota_unit": "token",
  "global_quota_scope": "site",
  "global_rpm_limit": 0,
  "global_tpm_limit": 0,
  "global_max_parallel_requests": 0,
  "user_key_limit": 5,
  "platform_currency": "CNY",
  "agent_ua_rules": [
    {"pattern": "(?i)^(codex)(?:[-_]|[/;(\\s]|$)"},
    {"pattern": "(?i)^(dsh)(?:[-_]|[/;(\\s]|$)"},
    {"pattern": "(?i)^deepseek-harness(?:[-_]|[/;(\\s]|$)", "name": "dsh"},
    {"pattern": "(?i)^codebuddy-code(?:[/;(\\s]|$)", "name": "codebuddy-code"},
    {"pattern": "(?i)^codebuddy-ide(?:[/;(\\s]|$)", "name": "codebuddy-ide"},
    {"pattern": "(?i)^(?:cli\\b.*codebuddy(?:[/_\\s-]|$)|codebuddy(?:[/_\\s-]|$).*\\bcli\\b)", "name": "codebuddy-code"},
    {"pattern": "(?i)^(?:codebuddy[-_ ]?ide\\b|codebuddy(?:[/_\\s-]|$))", "name": "codebuddy-ide"},
    {"pattern": "(?i)^workbuddy\\b|^cli\\b.*workbuddy(?:[/_\\s-]|$)", "name": "workbuddy"},
    {"pattern": "(?i)^(?:ai|ai-sdk)(?:[/;(\\s]|$)", "name": "ai-sdk"},
    {"pattern": "^([^/;(\\s]+)"}
  ],
  "agent_identify_rules": [
    {"source": "header", "header": "User-Agent", "pattern": "(?i)^(codex)(?:[-_]|[/;(\\s]|$)"},
    {"source": "header", "header": "User-Agent", "pattern": "(?i)^(dsh)(?:[-_]|[/;(\\s]|$)"},
    {"source": "header", "header": "User-Agent", "pattern": "(?i)^deepseek-harness(?:[-_]|[/;(\\s]|$)", "name": "dsh"},
    {"source": "header", "header": "User-Agent", "pattern": "(?i)^codebuddy-code(?:[/;(\\s]|$)", "name": "codebuddy-code"},
    {"source": "header", "header": "User-Agent", "pattern": "(?i)^codebuddy-ide(?:[/;(\\s]|$)", "name": "codebuddy-ide"},
    {"source": "header", "header": "User-Agent", "pattern": "(?i)^(?:cli\\b.*codebuddy(?:[/_\\s-]|$)|codebuddy(?:[/_\\s-]|$).*\\bcli\\b)", "name": "codebuddy-code"},
    {"source": "header", "header": "User-Agent", "pattern": "(?i)^(?:codebuddy[-_ ]?ide\\b|codebuddy(?:[/_\\s-]|$))", "name": "codebuddy-ide"},
    {"source": "header", "header": "User-Agent", "pattern": "(?i)^workbuddy\\b|^cli\\b.*workbuddy(?:[/_\\s-]|$)", "name": "workbuddy"},
    {"source": "header", "header": "User-Agent", "pattern": "(?i)^(?:ai|ai-sdk)(?:[/;(\\s]|$)", "name": "ai-sdk"},
    {"source": "system_prompt", "pattern": "^You are a personal assistant running inside OpenClaw", "name": "openclaw"},
    {"source": "system_prompt", "pattern": "^You are Hermes Agent, built by Nous Research", "name": "hermes"},
    {"source": "header", "header": "User-Agent", "pattern": "^([^/;(\\s]+)"}
  ],
  "agent_workdir_rules": [
    {"agent": "codex", "pattern": "<cwd>([^<\\r\\n]+)</cwd>"},
    {"agent": "kilo-code", "pattern": "(?m)^Working directory: ([^\\r\\n]+)$"},
    {"agent": "dsh", "pattern": "Current working directory: \"?([^\"\\r\\n]+)\"?"}
  ],
  "session_identify_rules": [
    {"header": "X-Aigate-Session-Id"},
    {"header": "X-Conversation-Id"},
    {"agent": "claude-cli", "header": "X-Claude-Code-Session-Id"},
    {"agent": "codex", "header": "Thread-Id"},
    {"agent": "dsh", "header": "X-Deepseek-Harness-Session-Id"},
    {"agent": "dsh", "parent_header": "X-Deepseek-Harness-Subagent-Parent-Session-Id"},
    {"agent": "omp", "header": "X-Litellm-Session-Id"},
    {"agent": "opencode", "header": "X-Opencode-Session-Id"},
    {"agent": "opencode", "header": "X-Session-Affinity"},
    {"agent": "opencode", "parent_header": "X-Opencode-Parent-Session-Id"},
    {"header": "X-Session-Id"},
    {"header": "Session-Id"},
    {"header": "Session_id"},
    {"header": "X-Client-Request-Id"},
    {"header": "X-Session-Affinity"},
    {"header": "X-Opencode-Session"},
    {"agent": "kilo-code", "header": "X-Kilocode-Taskid"}
  ],
  "smtp_host": "",
  "smtp_port": 0,
  "smtp_username": "",
  "smtp_password_set": false,
  "smtp_from": "",
  "smtp_security": "starttls",
  "public_base_url": "",
  "cost_alert_enabled": true,
  "cost_burn_threshold_percent": 90,
  "cost_spike_multiplier": 2,
  "cost_spike_min_amount": 1,
  "oidc_enabled": false,
  "oidc_issuer_url": "",
  "oidc_client_id": "",
  "oidc_client_secret_set": false,
  "oidc_display_name": ""
}
```

#### PUT /admin/settings

局部更新。

| 字段 | 类型 | 说明 |
|------|------|------|
| `default_token_quota_rules` | string | 必须是合法 JSON **数组**（空串或 `null` 被拒绝）。 |
| `global_token_quota_rules` | string | 必须是合法 JSON 数组。 |
| `quota_unit` | string | 可选。只能是 `token` 或 `cost`，否则返回 `400 quota_unit must be token or cost`。切换受守卫约束（见下文「全局预算计量单位」）；不会做 Token 与金额的换算。 |
| `global_quota_scope` | string | 必须为 `site` 或 `group`；仅为兼容接受，不再影响配额判定。 |
| `global_rpm_limit` | integer | 必须 `>= 0`；`0` = 不限。负值 → `400 global_rpm_limit must be >= 0`。 |
| `global_tpm_limit` | integer | 必须 `>= 0`；`0` = 不限。负值 → `400 global_tpm_limit must be >= 0`。 |
| `global_max_parallel_requests` | integer | 必须 `>= 0`；`0` = 不限。负值 → `400 global_max_parallel_requests must be >= 0`。 |
| `user_key_limit` | integer | 必须 `>= 0`；`0` 表示不限。 |
| `platform_currency` | string | 必须是 ISO 4217 三位字母；空串被拒绝（结算币种没有「未配置」态）。大小写不敏感，落库为大写。改动只影响此后记账的请求。 |
| `agent_ua_rules` | array | 可选兼容字段，**仅接受 `User-Agent` 头规则**（元素仅含 `pattern` 与可选 `name`（旧版规则结构））。含 `system_prompt` 或其他头名返回 `400`（`agent_ua_rules[i]: only User-Agent header rules are accepted in agent_ua_rules; use agent_identify_rules instead`）。省略保持不变；传非空数组时与当前完整规则**合并**：顺序为「本次非兜底 UA 规则 → 现有非 User-Agent 规则（`system_prompt` 与自定义头规则，保留其相对顺序）→ 本次默认兜底规则 `^([^/;(\s]+)`」，合并后总条数须 ≤100；传 `[]` **清空全部规则**（连同 prompt 与自定义头规则一起清空）。只写 `agent_identify_rules` 新列。 |
| `agent_identify_rules` | array | 可选。新版完整识别规则数组（最多 100 条）：省略保持不变；**必须传 JSON 数组，显式 `null` 返回 `400`**；传数组（含 `[]`）整体替换完整规则列表与顺序，`[]` 表示清空全部规则。同请求同时提供 `agent_identify_rules` 与 `agent_ua_rules` 时，**以 `agent_identify_rules` 为准**（`agent_ua_rules` 不再校验也不生效）。元素校验规则见下文「Agent 识别规则」：未知字段、非法 `source`、凭据请求头、非法正则、空 `pattern`、捕获组数量不符或非规范 `name` 均返回 `400` 且不落库。保存后本实例立即重载规则快照，其他实例在 30 秒内收敛。 |
| `agent_workdir_rules` | array | 可选。工作目录抽取规则数组（最多 100 条）：省略保持不变；**必须传 JSON 数组，显式 `null` 返回 `400`**；传数组（含 `[]`）整体替换规则列表与顺序，`[]` 表示清空全部工作目录规则（显式清空后重启不会重新写入默认种子）。元素校验见下文「工作目录规则」：未知字段、超 100 条、`agent` 为空或非规范名、`pattern` 去空白后为空/超 512 字节/非法正则/捕获组数量不为 1 均返回 `400` 且不落库（错误前缀 `agent_workdir_rules`）。只写 `settings.agent_workdir_rules` 列，不影响其他设置字段；保存后本实例立即重载规则快照，其他实例在 30 秒内收敛。 |
| `session_identify_rules` | array | 可选。会话与父会话识别规则数组（最多 100 条）：省略保持不变；**必须传 JSON 数组，显式 `null` 返回 `400`**；传数组（含 `[]`）整体替换规则列表与顺序，`[]` 表示清空全部规则（显式清空后重启不会重新写入默认种子）。元素校验见下文「会话识别规则」：未知字段、超 100 条、`agent` 非规范名、`header`/`parent_header` 均为空、请求头名非法或为凭据头，均返回 `400` 且不落库（错误前缀 `session_identify_rules`）。只写 `settings.session_identify_rules` 列，不影响其他设置字段；保存后本实例立即重载规则快照，其他实例在 30 秒内收敛。 |
| `smtp_host` | string | `""` 表示停用邮件通道；保存时先去首尾空白，内部含空白或控制字符则拒绝。 |
| `smtp_port` | integer | `smtp_host` 非空时必填且在 1..65535。 |
| `smtp_username` | string | `smtp_host` 非空时，非空用户名必须有已保存或本次设置的密码，否则 `400 smtp password is required when smtp_username is set`；`smtp_host` 为空时不校验该项。 |
| `smtp_password` | string | **只写**：出现且非空时更新密码（落库加密）；省略或空串保持原密码（不能用空值清除）。明文最长 256 字节（`400 smtp_password must be at most 256 bytes`）。 |
| `smtp_from` | string | `smtp_host` 非空时必填，且必须能被 `net/mail.ParseAddress` 解析出非空地址。 |
| `smtp_security` | string | 必须为 `none`、`starttls` 或 `tls`；`smtp_host` 为空时也校验。 |
| `public_base_url` | string | `""` 允许；非空必须是带主机名的绝对 `http`/`https` URL，不含查询/片段，尾部 `/` 保存时去掉。启用 OIDC 时该 URL 不得带路径（须为站点源地址，如 `https://aigate.example.com`），否则返回 `400 public_base_url must not contain a path when oidc is enabled`。使用站点源地址时，通知邮件追加 `/ui/...` 等 UI 路径，OIDC 回调地址追加 `/api/auth/oidc/callback`。 |
| `cost_alert_enabled` | bool | 可选；省略保持原值。 |
| `cost_burn_threshold_percent` | integer | 可选；须在 1..100，否则返回 `400 cost_burn_threshold_percent must be between 1 and 100`。 |
| `cost_spike_multiplier` | number | 可选；须在 1..1000，否则返回 `400 cost_spike_multiplier must be between 1 and 1000`。 |
| `cost_spike_min_amount` | integer | 可选；须 `>= 0`，负值返回 `400 cost_spike_min_amount must not be negative`。 |
| `oidc_enabled` | bool | 可选。启用时要求 `oidc_issuer_url`、`oidc_client_id`、已保存或本次提供的 `oidc_client_secret` 齐全，且 `public_base_url` 非空；否则返回 `400 oidc_issuer_url, oidc_client_id and oidc_client_secret are required when oidc_enabled is true` 或 `400 public_base_url is required when oidc_enabled is true`。启用时 `public_base_url` 带路径还会返回 `400 public_base_url must not contain a path when oidc is enabled`。 |
| `oidc_issuer_url` | string | 可选；去首尾空白。非空须为 `https` 绝对 URL（仅 `localhost` / `127.0.0.1` 允许 `http`），不含 userinfo、查询或片段，最长 512 字节，且须与 IdP 的 `issuer` 值逐字节一致（含末尾 `/`）。非法 → `400 oidc_issuer_url must be an https URL`；超长 → `400 oidc_issuer_url is too long`。 |
| `oidc_client_id` | string | 可选；去首尾空白。最长 255 字节，超长 → `400 oidc_client_id is too long`。 |
| `oidc_client_secret` | string | **只写**：出现且非空时更新（落库加密）；省略或空串保持原值（不能用空值清除）。 |
| `oidc_display_name` | string | 可选；去首尾空白。登录按钮显示名，最长 64 字节，超长 → `400 oidc_display_name is too long`。 |

`agent_identify_rules` 校验失败返回 `400`，错误文案以 `agent_identify_rules` 开头（如 `agent_identify_rules must be a JSON array`、`agent_identify_rules[0].pattern is not a valid regular expression: …`）；`agent_ua_rules` 自身校验失败以 `agent_ua_rules` 开头，含非 User-Agent 规则时文案为 `agent_ua_rules[i]: only User-Agent header rules are accepted in agent_ua_rules; use agent_identify_rules instead`。两种字段更新都只写 `settings.agent_identify_rules` 列，成功后当前实例立即 `Reload` 规则与图标快照，其他实例通过 30 秒 TTL 刷新收敛。
`agent_workdir_rules` 校验失败同样返回 `400` 且错误文案以 `agent_workdir_rules` 开头（如 `agent_workdir_rules must be a JSON array`、`agent_workdir_rules[0].pattern must contain exactly one capture group`、`agent_workdir_rules[0].agent must be a canonical agent name`）；该字段更新只写 `settings.agent_workdir_rules` 列，成功后当前实例立即 `Reload` 规则快照，其他实例通过 30 秒 TTL 刷新收敛；`settings` 资源的审计条目记录 `agent_workdir_rules` 前后规则文本（不记录抽取出的目录）。
`session_identify_rules` 校验失败同样返回 `400` 且错误文案以 `session_identify_rules` 开头（如 `session_identify_rules must be a JSON array`、`session_identify_rules[0].header or .parent_header must be set`、`session_identify_rules[0].header must not be a credential header`）；该字段更新只写 `settings.session_identify_rules` 列，成功后当前实例立即 `Reload` 规则快照，其他实例通过 30 秒 TTL 刷新收敛；`settings` 资源的审计条目记录 `session_identify_rules` 前后规则文本。

SMTP 字段按「当前已保存配置 + 本次提交字段」合并后的生效配置整体校验；任一项非法则整个请求
返回 `400` 且不写库。`smtp_password_set` 只读，请求中出现会被忽略。审计逐字段记录变更，
`smtp_password` 只记 `***`/`***`。

OIDC 字段同样按「当前已保存配置 + 本次提交字段」合并后的候选态整体校验，且仅在本次请求涉及任一
OIDC 字段或 `public_base_url` 时才校验——无关字段更新不会因已存 OIDC 配置当前不完整而被拒绝。
任一校验失败返回 `400` 且不写库。`oidc_client_secret` 只写、永不返回；`oidc_client_secret_set`
只读，请求中出现会被忽略。审计中 `oidc_client_secret` 变更只记 `***`/`***`。OIDC 回调地址不单独
存储，由 `public_base_url` 计算：`<public_base_url>/api/auth/oidc/callback`（先去掉
`public_base_url` 末尾 `/`）。

**升级说明：** 存量 `public_base_url` 若带路径（例如旧示例中的 `/ui`，即
`https://aigate.example.com/ui`），在未启用 OIDC 时仍可接受，但必须在启用 OIDC 前改为站点源地址；
否则启用时返回 `400 public_base_url must not contain a path when oidc is enabled`。使用站点源地址时，
通知邮件追加 `/ui/...` 等 UI 路径，OIDC 回调地址追加 `/api/auth/oidc/callback`。

成本告警字段非法时整个请求在写库前被拒绝；四个成本告警字段的变更与其他设置字段一样记录在
`settings` 资源的审计中。

依赖 `smtp_host` 的校验（端口、发件人、用户名必须有密码）只在 `smtp_host` 非空时生效；
`smtp_host` 为空时只校验 `smtp_security`、`smtp_password` 长度上限与 `public_base_url`。

```bash
curl -X PUT http://127.0.0.1:8080/admin/settings \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"global_rpm_limit": 600, "user_key_limit": 10}'
```

响应 `200 OK` —— 完整的设置对象。

| 状态码 | 条件 |
|--------|------|
| 200 | 已更新。 |
| 400 | JSON 非法或请求体超过 1 MiB；配额规则不是 JSON 数组；scope 非法；`user_key_limit < 0`；负值限流/并发上限；`platform_currency` 非法；`agent_identify_rules` 为 `null`/非数组、超 100 条、含未知字段、非法 `source`/`header`、凭据请求头、正则非法、空 `pattern`、捕获组数量不符或固定名不合法；`agent_ua_rules` 含非 User-Agent 头规则、非数组或其自身校验失败（或与保留规则合并后超过 100 条）；`agent_workdir_rules` 为 `null`/非数组、超 100 条、含未知字段、`agent` 为空或非规范名、`pattern` 为空/超 512 字节/正则非法/捕获组数量不为 1；`session_identify_rules` 为 `null`/非数组、超 100 条、含未知字段、`agent` 非规范名、`header`/`parent_header` 均缺失或非法、请求头为凭据头；SMTP 配置非法（security 取值、host/port、发件人、密码长度、`smtp_host` 非空时的用户名密码要求、`public_base_url`）；OIDC 配置非法（issuer URL 协议/格式/长度、client ID 或显示名长度、启用时必填项缺失、启用时 `public_base_url` 为空、启用时 `public_base_url` 带路径）；成本告警字段非法（`cost_burn_threshold_percent`、`cost_spike_multiplier`、`cost_spike_min_amount`）；`quota_unit` 非法或被切换守卫阻止。 |
| 500 | 数据库错误；或设置已保存但当前实例重载 User-Agent 规则失败（`settings saved, but this instance failed to reload user-agent rules: …`）。 |

##### 全局预算计量单位

`quota_unit` 固定全站所有预算规则的计量单位：`token` 比较 `SUM(total_tokens)`；`cost` 以
`limit × 1_000_000_000` 纳元比较 `SUM(cost_platform_nanos)`（`limit` 为结算币种整单位金额）。
不存在 Token 与金额的换算，切换不会改写任何限额。

- **规则写入**：设置（`default_token_quota_rules`、`global_token_quota_rules`）、分组
  （`token_quota_rules`、`global_token_quota_rules`、`member_token_quota_cap`、
  `shared_token_quota_cap`）、用户、项目、密钥与导入路径都按当前单位校验每条规则；单位不一致
  返回 400（错误前缀为被校验的字段名，如设置的
  `default_token_quota_rules: rule unit "cost" does not match quota_unit "token"`、
  分组/用户/项目/密钥写入的 `token_quota_rules: rule unit "cost" does not match quota_unit "token"`），
  不会被改写。`token` 单位下规则不写 `unit`，`cost` 单位下规则必须显式携带 `"unit":"cost"`
  （省略按 token 处理并返回 400）。`""` 与 `[]` 不含规则，始终允许。
- **切换守卫**：`PUT` 请求的 `quota_unit` 与当前值不同时，除同一请求中显式提供的两条 settings
  规则字段外，任何预算作用域仍有规则都会阻止切换，返回
  `400 quota_unit cannot be changed while quota rules exist in <字段列表>`。`limit=-1` 的规则也算；
  空串或 `[]` 不算。字段名形如 `users.token_quota_rules`、`user_groups.member_token_quota_cap`、
  `api_keys.token_quota_rules` 等。
- **同请求替换 settings 规则**：请求可以同时切换单位并替换两条 settings 规则字段，它们按新单位
  校验；原样回提交旧单位规则会因校验失败被 400 拒绝，而不是被静默改写——请提交 `"[]"` 或先改成
  新单位规则。未提供 settings 规则字段且库里已有规则时，按已有规则阻止切换。
- **启动解析**：`settings.quota_unit` 是新增列（MySQL 升级脚本
  `sql/20261225-quota-unit.sql`；全新安装使用 `sql/init.sql`）。升级后的存量行初始为空串；
  服务对外前启动会扫描全部预算作用域：无规则 → `token`；全部规则单位唯一 → 该单位；混合单位，
  或规则与已设值冲突，则拒绝启动并列出冲突字段（形如 `字段(单位)`，例如
  `quota rules use mixed units: api_keys.token_quota_rules(cost), users.token_quota_rules(token)`）。
  启动不会改写任何限额。
- **模型日配额**：`ai_model.quota_day` 没有 `unit` 字段，不纳入本设置，始终按 Token 数量。
- **审计**：设置更新记录在 `settings` 资源上；`quota_unit` 变化会产生 `quota_unit` 的
  before/after 审计项。

##### Agent 识别规则（`agent_identify_rules`）

`agent_identify_rules` 对应 OpenAPI schema `AgentIdentifyRule`（`type: object`，`additionalProperties: false`，
`required: [pattern]`）。每条规则的字段如下（响应中 `source`、`header` 归一化后输出，空 `header` 与空 `name` 省略）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `source` | string | 可选（OpenAPI `enum: [header, system_prompt]`）：`header` 匹配 HTTP 请求头，`system_prompt` 匹配系统提示词文本。请求中省略或传 `""` 按 `header` 处理；响应中恒为 `"header"` 或 `"system_prompt"`。其他取值返回 `400`。 |
| `header` | string | `source=header`（或省略 `source`）时指定请求头名：省略或 `""` 默认 `User-Agent`；必须是合法 RFC 9110 头名字符（字母数字与 `tchar` 符号），保存时按 HTTP 规范归一为标准 MIME 头大小写形式（`CanonicalMIMEHeaderKey`，如 `x-my-agent` → `X-My-Agent`），响应中返回归一后的名字。**凭据类请求头禁止作为来源**（名单见下），否则 `400`。`source=system_prompt` 时 `header` 必须省略或为空串，响应中省略该字段（非空返回 `400`）。 |
| `pattern` | string（**必填**） | Go RE2 正则表达式（OpenAPI `required: [pattern]`、`pattern: '\S'`，即不能为纯空白），**最长 512 字节**（按 UTF-8 字节数计，不是字符数），首尾空白不裁剪但纯空白字符串拒绝。默认区分大小写，需要忽略大小写时在正则内写 `(?i)`。必须是可编译的合法正则。 |
| `name` | string | 可选固定名（OpenAPI `maxLength: 64`）。**固定名模式**（`name` 非空）：`pattern` **不得含捕获组**（`NumSubexp == 0`；`(?:...)` 非捕获组不计入），命中后直接返回 `name`；`name` 本身必须是规范名（ASCII 小写、仅 RFC 9110 产品 token 字符 `tchar`、非空、不超过 64 字节，即 `CanonicalName(name) == name`，含大写字母或非规范字符会返回 `400`）。**捕获模式**（`name` 省略或 `""`，响应中省略 `name`）：`pattern` **必须恰好包含一个捕获组**（`NumSubexp == 1`），命中后取捕获组文本做规范化（转 ASCII 小写、剔除非 `tchar` 字符、截断至最多 64 字节）作为 Agent 标识；规范化后为空串时视为未命中，继续匹配后续规则。 |

凭据头黑名单（大小写不敏感）：以下 9 个头名一律拒绝——`authorization`、`proxy-authorization`、`cookie`、
`set-cookie`、`x-api-key`、`x-api-token`、`api-key`、`x-auth-token`、`x-access-token`；此外任何小写形式
以 `x-api-` 开头且包含 `key` 的头名也拒绝（错误 `...header must not be a credential header`）。目的是防止密钥或会话片段
被截入 Agent 标识并泄露到用量看板、导出或审计日志。

匹配顺序与求值口径：

- 按数组顺序自上而下匹配，**首条产生非空 Agent 标识的规则生效**并停止匹配；全部未命中时 `agent` 为空串 `""`。
- `header` 规则：读取对应请求头的值并做 `TrimSpace`，去空白后为空则跳过该规则；HTTP 头名查找大小写不敏感。
- `system_prompt` 规则：**惰性求值**——只有匹配推进到第一条需要它的 `system_prompt` 规则且前面的规则都未命中时才提取一次系统提示词，单次请求内复用；参与正则匹配的文本**最多截取前 8192 字节**（截断处按有效 UTF-8 处理）。
- 数组总条数上限 **100**（`0`–`100` 均合法；显式 `[]` 表示清空全部规则，所有请求 `agent` 均为 `""`，重启不会重新种子）。

默认 12 条规则（全新安装写入种子的精确顺序，0-based 下标）：

| 下标 | `source` | `header` | `pattern`（正则原文） | `name` | 说明 |
|------|-----------|-----------|------------------------|--------|------|
| 0 | `header` | `User-Agent` | `(?i)^(codex)(?:[-_]|[/;(\s]|$)` | —（捕获模式） | Codex（捕获组模式） |
| 1 | `header` | `User-Agent` | `(?i)^(dsh)(?:[-_]|[/;(\s]|$)` | —（捕获模式） | dsh 短名（捕获组模式） |
| 2 | `header` | `User-Agent` | `(?i)^deepseek-harness(?:[-_]|[/;(\s]|$)` | dsh | DeepSeek Harness（固定名 dsh） |
| 3 | `header` | `User-Agent` | `(?i)^codebuddy-code(?:[/;(\s]|$)` | codebuddy-code | CodeBuddy Code（固定名） |
| 4 | `header` | `User-Agent` | `(?i)^codebuddy-ide(?:[/;(\s]|$)` | codebuddy-ide | CodeBuddy IDE（固定名） |
| 5 | `header` | `User-Agent` | `(?i)^(?:cli\b.*codebuddy(?:[/_\s-]|$)|codebuddy(?:[/_\s-]|$).*\bcli\b)` | codebuddy-code | CLI 与 codebuddy 组合 UA（固定名） |
| 6 | `header` | `User-Agent` | `(?i)^(?:codebuddy[-_ ]?ide\b|codebuddy(?:[/_\s-]|$))` | codebuddy-ide | CodeBuddy IDE 变体 UA（固定名） |
| 7 | `header` | `User-Agent` | `(?i)^workbuddy\b|^cli\b.*workbuddy(?:[/_\s-]|$)` | workbuddy | WorkBuddy（固定名） |
| 8 | `header` | `User-Agent` | `(?i)^(?:ai|ai-sdk)(?:[/;(\s]|$)` | ai-sdk | Vercel AI SDK（`ai/<ver>` 或 `ai-sdk` 产品 token，固定名 ai-sdk，避免兜底成 `ai`） |
| 9 | `system_prompt` | （省略） | `^You are a personal assistant running inside OpenClaw` | openclaw | 预置 OpenClaw 系统提示词规则（固定名） |
| 10 | `system_prompt` | （省略） | `^You are Hermes Agent, built by Nous Research` | hermes | 预置 Hermes 系统提示词规则（固定名） |
| 11 | `header` | `User-Agent` | `^([^/;(\s]+)` | —（捕获模式） | 默认兜底：取 User-Agent 首个产品 token（捕获组） |

预置系统提示词正则原文（均为无捕获组的固定名规则，锚定在系统提示词开头匹配）：

- OpenClaw：`source=system_prompt`，`pattern` 为 `^You are a personal assistant running inside OpenClaw`，`name` 为 `openclaw`（默认下标 9）。
- Hermes：`source=system_prompt`，`pattern` 为 `^You are Hermes Agent, built by Nous Research`，`name` 为 `hermes`（默认下标 10）。
- 默认 `User-Agent` 首 token 兜底正则 `^([^/;(\s]+)`固定排在默认顺序的最后（0-based 下标 **11**）。

全新安装默认的完整 `agent_identify_rules` JSON 数组（与 `GET /admin/settings` 响应一致）：

```json
[
  {"source": "header", "header": "User-Agent", "pattern": "(?i)^(codex)(?:[-_]|[/;(\\s]|$)"},
  {"source": "header", "header": "User-Agent", "pattern": "(?i)^(dsh)(?:[-_]|[/;(\\s]|$)"},
  {"source": "header", "header": "User-Agent", "pattern": "(?i)^deepseek-harness(?:[-_]|[/;(\\s]|$)", "name": "dsh"},
  {"source": "header", "header": "User-Agent", "pattern": "(?i)^codebuddy-code(?:[/;(\\s]|$)", "name": "codebuddy-code"},
  {"source": "header", "header": "User-Agent", "pattern": "(?i)^codebuddy-ide(?:[/;(\\s]|$)", "name": "codebuddy-ide"},
  {"source": "header", "header": "User-Agent", "pattern": "(?i)^(?:cli\\b.*codebuddy(?:[/_\\s-]|$)|codebuddy(?:[/_\\s-]|$).*\\bcli\\b)", "name": "codebuddy-code"},
  {"source": "header", "header": "User-Agent", "pattern": "(?i)^(?:codebuddy[-_ ]?ide\\b|codebuddy(?:[/_\\s-]|$))", "name": "codebuddy-ide"},
  {"source": "header", "header": "User-Agent", "pattern": "(?i)^workbuddy\\b|^cli\\b.*workbuddy(?:[/_\\s-]|$)", "name": "workbuddy"},
  {"source": "header", "header": "User-Agent", "pattern": "(?i)^(?:ai|ai-sdk)(?:[/;(\\s]|$)", "name": "ai-sdk"},
  {"source": "system_prompt", "pattern": "^You are a personal assistant running inside OpenClaw", "name": "openclaw"},
  {"source": "system_prompt", "pattern": "^You are Hermes Agent, built by Nous Research", "name": "hermes"},
  {"source": "header", "header": "User-Agent", "pattern": "^([^/;(\\s]+)"}
]
```

不同入口的系统提示词提取口径（基于**改写前的原始请求体**提取，多段文本以换行符 `\n` 拼接；提取后整体最多取前 8192 字节）：

| 入口协议 | 路由 | `system_prompt` 提取范围 |
|---------|------|--------------------------|
| Chat Completions（`chat.completions`） | `POST /v1/chat/completions` | `messages` 数组**开头连续** `role` 为 `system` 或 `developer` 的消息（遇到首个其他 `role` 或非对象元素即停止）；每条消息的 `content` 支持字符串或内容块数组（块 `type` 为 `text` 或未写 `type` 时取非空 `text`），非空文本段依次拼接。 |
| Anthropic Messages（`anthropic.messages`） | `POST /v1/messages` | 顶层 `system` 字段（字符串，或 `type` 为 `text`/未写 `type` 的内容块数组拼接）；不从 `messages` 提取。 |
| Responses（`responses`） | `POST /v1/responses` | 顶层非空字符串 `instructions`（若存在）在前，后接 `input` 数组**开头连续** `role` 为 `system` 或 `developer` 的消息（内容块额外允许 `type: input_text`）。 |

识别结果的作用范围与时序：

- **三个聊天入口**（`POST /v1/chat/completions`、`POST /v1/messages`、`POST /v1/responses`）：在解析出原始请求 JSON 后、
  **Agent 上下文提示词改写/注入与 Responses 历史合并之前**执行完整识别（同时评估 `header` 与 `system_prompt` 规则）。
  识别出的规范名写入请求上下文，**同时用于**：
  1. **用量统计的 `agent` 维度**：随用量记录落库到 `llm_usage_logs.agent`，并用于用量查询的 `agent` 过滤与 `group_by=agent` 聚合（规则变更不回溯改写历史用量行）；
  2. **Agent 上下文策略**（§3.17）：按该 `agent` 匹配提示词改写、禁用裁剪等策略。因此策略匹配的是客户端原始提示词对应的身份，而不是被网关注入改写后的提示词。
- **非聊天入口**（如 `POST /v1/embeddings`、`POST /v1/images/generations`、`POST /v1/images/edits`、`POST /v1/audio/speech`、`POST /v1/audio/transcriptions`、`POST /v1/rerank`、`/v1/decisions`、`/decisions`、`/v1/systemone`、`/systemone`）：只传入请求头，**仅匹配 `header` 规则**，`system_prompt` 规则一律跳过。

##### 工作目录规则（`agent_workdir_rules`）

`agent_workdir_rules` 对应 OpenAPI schema `AgentWorkdirRule`（`type: object`，`additionalProperties: false`，
`required: [agent, pattern]`），把每个 Agent 规范名绑定到一条 Go RE2 正则，用于从会话 Prompt 中抽取项目
工作目录（落库 `llm_usage_logs.work_dir`），供 `/my` 个人看板按工作目录聚合（§4.3）。规则数组最多 100 条，
数组顺序即匹配优先级，同一 Agent 可配置多条规则。

| 字段 | 类型 | 说明 |
|------|------|------|
| `agent` | string（**必填**） | Agent 规范名（ASCII 小写、仅 RFC 9110 产品 token 字符、非空、最多 64 字节，即 `CanonicalName(agent) == agent`），与 `agent_identify_rules` 识别出的规范名精确匹配。为空返回 `400`（`agent_workdir_rules[i].agent must not be empty`），非规范名返回 `400`（`agent_workdir_rules[i].agent must be a canonical agent name`）。 |
| `pattern` | string（**必填**） | Go RE2 正则：去空白后必须非空、最长 512 字节（按 UTF-8 字节数）、可编译且**恰好包含一个捕获组**（`NumSubexp == 1`）；默认区分大小写（需要时写 `(?i)`）。非法返回 `400`（如 `agent_workdir_rules[i].pattern must contain exactly one capture group`）。 |

提取与匹配语义：

- **三个聊天入口**（`POST /v1/chat/completions`、`POST /v1/messages`、`POST /v1/responses`）在识别出 Agent 之后、
  Agent 上下文提示词改写/注入与 Responses 历史合并之前，从**改写前的原始请求体**构造 Prompt 文本，只评估
  该 Agent 的规则；**非聊天入口**（`POST /v1/embeddings`、`POST /v1/images/generations`、`POST /v1/images/edits`、`POST /v1/rerank`、
  `/v1/decisions`、`/decisions`、`/v1/systemone`、`/systemone`）不抽取，`work_dir` 恒为空串。
- **Prompt 文本口径**：系统提示词在前、用户消息按原顺序在后。系统提示词（或 Responses 的 `instructions`
  字符串）算一个部分，每条 `user`/`system`/`developer` 消息文本各算一个部分；任一部分超过 8 KiB 时取头部
  4 KiB 与尾部 4 KiB 并以 `\n` 连接，切分均落在 UTF-8 rune 边界；各部分按顺序累积，总长上限 **32 KiB**，
  达到上限即按 rune 边界截断当前部分并停止添加后续部分。Chat Completions 取开头连续的 `system`/`developer`
  消息文本与所有 `role=user` 消息的文本块（跳过 tool 结果）；Anthropic Messages 取顶层 `system` 与 `messages`
  中 `role=user` 的文本块（跳过 `tool_result`）；Responses 取顶层 `instructions` 与 `input` 中 role 为
  `user`/`system`/`developer` 的 message 文本块，`input` 为纯字符串时也作为一个部分纳入。
  assistant 输出与 tool 结果不参与；只读原始请求体，不读服务端历史；不保存任何 Prompt 原文。
- **规则匹配**：按数组顺序逐条在该 Agent 的规则中查找匹配，每条规则取**首个**匹配的捕获组文本，
  `TrimSpace` 后仍须非空、UTF-8 合法、不含控制字符（C0/DEL）且 ≤512 字节，否则继续下一条规则；
  无命中或规则列表为空时返回空串。
- **会话级固定**：以 API Key 作用域的 `session_key` 为键记录到 `sessions.work_dir`（旧 `session_workdirs` 已并入），
  **首次成功抽到的目录即固定**（同会话后续请求即使不再带首条 Prompt 也沿用；会话中途切换目录不追踪）。
  首次写入时把该会话此前 `work_dir` 为空的用量行回填为该目录；无会话标识的请求只把本次抽到的目录记到
  当前用量行，不落会话表。会话表读写失败只记告警并按当前候选/空目录继续，不阻断数据面请求。
- **存储与隐私**：工作目录只保存于 `llm_usage_logs.work_dir`、`sessions.work_dir` 与 `/my` 用户接口响应中；
  **不出现在管理端看板、导出、用量明细、请求日志或审计日志**；不保存 Prompt 原文或系统提示词；不回填历史
  `work_dir`（本次改动前的用量行保持为空串，聚合时归「未知工作目录」）。该维度只服务 `/my` 个人看板，
  沿用现有登录用户与行级隔离（`currentUsageFilter`）。
- **默认种子**：`settings.agent_workdir_rules` 列为空串（尚未初始化）时，启动阶段一次性写入以下 3 条规则；
  显式保存 `[]` 后重启不会重新写入：

```json
[
  {"agent": "codex", "pattern": "<cwd>([^<\\r\\n]+)</cwd>"},
  {"agent": "kilo-code", "pattern": "(?m)^Working directory: ([^\\r\\n]+)$"},
  {"agent": "dsh", "pattern": "Current working directory: \"?([^\"\\r\\n]+)\"?"}
]
```

- **读取、保存与收敛**：`GET /admin/settings` 返回当前规则数组（恒为数组，未初始化时 `[]`；`group_admin` 的
  受限响应不含该字段）；`PUT /admin/settings` 省略该字段保持不变、传数组（含 `[]`）整体替换并只写
  `settings.agent_workdir_rules` 列，`[]` 为显式清空；显式 `null` 或校验失败返回 `400` 且不落库。
  保存成功后当前实例立即 `Reload` 规则快照，其他实例通过 30 秒 TTL 刷新收敛。`settings` 资源的审计条目
  记录 `agent_workdir_rules` 前后规则文本（不记录抽取出的工作目录）。

##### 会话识别规则（`session_identify_rules`）

`session_identify_rules` 对应 OpenAPI schema `AgentSessionRule`（`type: object`，`additionalProperties: false`，`header` 与 `parent_header` 至少填一个），按 Agent 作用域绑定 HTTP 请求头，用于解析会话自身标识（`header`）与父会话标识（`parent_header`）。规则数组最多 100 条，数组顺序即匹配优先级；`header` 与 `parent_header` 是两个相互独立的有序匹配列，各自取第一条命中的去空白非空值，因此可以只配置父会话头。

| 字段 | 类型 | 说明 |
|------|------|------|
| `agent` | string | 可选；Agent 规范名（ASCII 小写、仅 RFC 9110 产品 token 字符、非空、最多 64 字节，即 `CanonicalName(agent) == agent`），与 `agent_identify_rules` 识别出的规范名精确匹配。省略或空串匹配任意 Agent；非规范名返回 `400`（`session_identify_rules[i].agent must be a canonical agent name`）。 |
| `header` | string | 可选（与 `parent_header` 至少填一个）；读取会话自身标识的 HTTP 请求头名。须为合法 RFC 9110 头名，凭据类头禁止配置（同 Agent 识别规则的黑名单口径），保存时归一化为 `CanonicalMIMEHeaderKey` 形式。 |
| `parent_header` | string | 可选（与 `header` 至少填一个）；读取父会话标识的 HTTP 请求头名；校验、归一化与凭据头限制同 `header`。 |

匹配与解析语义：

- **Agent 识别先行**：chat / Anthropic / Responses 入口在写入会话与轮次前完成完整 Agent 识别（含系统提示词惰性匹配），会话规则按该 Agent 作用域筛选；`agent` 为空的规则对所有 Agent 生效。
- **会话标识**：按数组顺序扫描 `header` 列，跳过 Agent 不匹配或规则未配置 `header` 的项，取第一条去空白后非空的请求头值并按 `sanitizeSessionID` 清洗（去空白；超 128 字节、非法 UTF-8、含 C0/DEL 控制字符按缺失处理，不回退）。配置规则全部未命中且为聊天入口时回退既有客户端请求体来源：Codex 取 `client_metadata`/`x-codex-turn-metadata` 的 `thread_id`、`session_id`，Claude 取 metadata 的 `session_id`，随后各既有客户端回退 `prompt_cache_key`；非聊天入口只按配置规则读请求头。解析出合法标识时写入 `llm_usage_logs.session_key`/`session_id`，会话键为 `sha256(JSON [api_key_id, session_id])` 的 64 位十六进制。
- **父会话标识**：按数组顺序扫描 `parent_header` 列，规则同 `header`；命中但清洗失败按缺失处理且不回退请求体。全部未命中且为聊天入口时，Codex 取元数据 `parent_thread_id`，其次 `parent_session_id`，`thread_source=subagent` 且无父字段时回退 `session_id`（顶层 subagent 的父会话即根会话）；其他客户端不读请求体父字段。父标识仅在会话标识非空且父标识不同于自身时写入 `sessions.parent_session_id`（忽略自环）。
- **默认种子**：`settings.session_identify_rules` 列为空串（尚未初始化）时，启动阶段一次性写入上方 GET 示例中的 17 条规则（顺序即优先级）；显式保存 `[]` 后重启不会重新写入。17 条默认依次为：全局 `X-Aigate-Session-Id`、`X-Conversation-Id`；Claude 仅 `X-Claude-Code-Session-Id`；Codex `Thread-Id`；DSH 会话头 `X-Deepseek-Harness-Session-Id` 与父会话头 `X-Deepseek-Harness-Subagent-Parent-Session-Id`；omp `X-Litellm-Session-Id`；OpenCode 会话头 `X-Opencode-Session-Id`、`X-Session-Affinity` 与父会话头 `X-Opencode-Parent-Session-Id`；底部通用兜底 `X-Session-Id`、`Session-Id`、`Session_id`、`X-Client-Request-Id`、`X-Session-Affinity`、`X-Opencode-Session`；以及 kilo-code `X-Kilocode-Taskid`。启动时若已存规则与旧 41 条默认种子解析后语义等价（`DecodeSessionRules` 规范化比较，含顺序/Agent/头名，忽略头名大小写、字段顺序与空白），会自动替换为新 17 条默认；管理员自定义规则或显式 `[]` 不动。
- **与轮次无关**：只做会话与父会话识别，不改变轮次分类逻辑；辅助请求、有状态 Responses 续接与内部路由调用只要解析出会话标识就记录会话。显式会话缺失时，chat 轮次推断成功会派生 `aigate-auto:` 会话并写入 `sessions`（见 `/admin/usage/turns`）。

`sessions` 表与合并迁移：

- `sessions` 以 API Key 作用域的 `session_key`（64 位十六进制）为主键，保存 `session_id`、`parent_session_id`、归属快照（`api_key_id`/`user_id`/`group_id`）、`agent`、首次抽到的 `work_dir` 与 `created_at`/`last_seen_at`。会话在首次写入用量账本的同一事务内创建；后续写入只补空字段（标识、父标识、归属、Agent、工作目录），`created_at` 取更早值、`last_seen_at` 取更晚值，不覆盖已有值。
- **合并旧表**：原 `session_workdirs` 已并入 `sessions`。新安装的 `sql/init.sql` 不再创建旧表；升级时 MySQL 增量脚本 `sql/20261230-session-identify.sql` 会把旧表数据与 `llm_usage_logs` 历史会话一次性迁移到 `sessions`（旧表随后删除），SQLite/启动路径由 `BackfillSessions` 做同样迁移。历史会话的 `parent_session_id` 无从追溯，保持为空串；历史 `llm_usage_logs.session_id` 非空时按会话归属行补入 `sessions.session_id`（归属行为空则取该会话最早非空值）。
- **接口消费**：`GET /admin/usage/sessions` 的会话集合以 `sessions` 实体为准，`session_id`/`parent_session_id` 与归属快照取自该表，区间内用量汇总仍按 `session_key` 聚合 `llm_usage_logs`。工作目录读写也改走 `sessions.work_dir`（首次固定并回填该会话此前空目录的用量行）。
- **读取、保存与收敛**：`GET /admin/settings` 返回当前规则数组（恒为数组，未初始化时 `[]`；`group_admin` 的受限响应不含该字段）；`PUT /admin/settings` 省略该字段保持不变、传数组（含 `[]`）整体替换并只写 `settings.session_identify_rules` 列，`[]` 为显式清空；显式 `null` 或校验失败返回 `400` 且不落库（错误前缀 `session_identify_rules`）。保存成功后当前实例立即 `Reload` 规则快照，其他实例通过 30 秒 TTL 刷新收敛；`settings` 资源的审计条目记录 `session_identify_rules` 前后规则文本。

#### POST /admin/settings/test-email

用**当前已保存**的 SMTP 配置同步发送一封测试邮件（标题 `[AIGate] 测试邮件`，超时 10 秒）。
不写 `notifications` 行、不发 webhook、不改设置。仅系统管理员可用（权限同其他全局设置路由）。

请求体：

```json
{"to": "ops@example.com"}
```

| 状态码 | 条件 |
|--------|------|
| 200 | 已发送：`{"ok": true}`。 |
| 400 | JSON 非法（`invalid json body: ...`）；`to` 无法解析（`invalid email address`）；SMTP 未配置或不完整（`smtp is not configured`）。 |
| 401 | 未认证。 |
| 403 | 角色不足，或 Cookie 会话认证调用缺少 `X-CSRF-Token`（`invalid csrf token`）。 |
| 500 | 数据库错误。 |
| 502 | 发送失败：`failed to send test email`（详细错误只记服务端日志）。 |

#### GET /admin/settings/agent-ua-samples

返回数据面累计观察到的原始 `User-Agent` 字符串（按字节精确、大小写敏感去重），并按**当前完整
`agent_identify_rules` 规则快照**逐行实时预览分类（仅作 UA 视角预览，口径见下文）。仅系统管理员可用
（权限同其他全局设置路由）；无请求体、无 query 参数。

```json
{
  "samples": [
    {
      "user_agent": "codex/1.0",
      "request_count": 12,
      "first_seen_at": "2026-12-25T10:00:00Z",
      "last_seen_at": "2026-12-25T12:30:00Z",
      "agent": "codex",
      "matched_rule_index": 0,
      "match_kind": "rule",
      "match_source": "header"
    }
  ],
  "rule_count": 12,
  "limit": 2000
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `samples` | array | **恒为数组**；空列表为 `[]`，不会是 `null`。按 `request_count` 降序、`last_seen_at` 降序、`id` 升序排列。 |
| `samples[].user_agent` | string | 未经改写的原始 `User-Agent` 头。 |
| `samples[].request_count` | integer | 携带该原文的请求次数。 |
| `samples[].first_seen_at` / `last_seen_at` | string | 首次与最近一次观察到的时间，RFC 3339。 |
| `samples[].agent` | string | 当前规则快照预览给出的规范名；未命中规则时为空串 `""`。 |
| `samples[].matched_rule_index` | integer | 命中的规则在**当前完整规则快照**（即 `agent_identify_rules` 顺序）中的下标，**从 0 开始**；未命中任何规则时为 `-1`。**不是** `agent_ua_rules` 子集数组的下标：默认 12 条完整规则下，`User-Agent` 首 token 兜底规则位于下标 **`11`**，OpenClaw/Hermes prompt 规则位于下标 `9`/`10`。 |
| `samples[].match_kind` | string | `rule` = 命中普通规则；`prefix` = 命中默认兜底规则 `^([^/;(\s]+)`，`agent` 取首个产品 token；`none` = 未命中任何规则（`agent` 为空串、`matched_rule_index` 为 `-1`）。 |
| `samples[].match_source` | string | 命中规则的来源类型：命中请求头规则时为 `"header"`，未命中时为 `""`（空串）。本预览不执行 `system_prompt` 规则，因此此处不会出现 `"system_prompt"`。字段恒返回（代码中不带 `omitempty`）。 |
| `rule_count` | integer | 本次预览所用的**当前完整规则快照**条数（与 `matched_rule_index` 基于同一快照；默认完整规则下为 **`12`**，规则未初始化时为 `0`）。 |
| `limit` | integer | 观察列表容量上限（`2000`），达到上限后不再接纳新的 `User-Agent`。 |

预览匹配口径（与线上完整识别不同）：样本记录只保存了 `User-Agent`，因此预览时**只向引擎提供 `User-Agent`
请求头的取值，不提供系统提示词**。结果是只有 `User-Agent` 头规则可能命中样本；`system_prompt` 规则不会执行，
**其他自定义请求头（非 `User-Agent`）规则也不会在此预览中命中**（线上真实请求若带相应自定义头仍可能命中它们）。
同理，本接口的 `rule_count` 与 `matched_rule_index` 仍基于完整快照计算，不受预览只传 UA 的影响。

分类在每次读取时按当前规则快照现场计算、不落库：保存新规则后下一次读取立即变化，既不会改写已存
样本，也不回溯重算历史；启用该功能之前的请求不做回填。空列表也会返回 `samples`、`rule_count`
与 `limit`。

| 状态码 | 条件 |
|--------|------|
| 200 | 返回列表。 |
| 401 | 未认证。 |
| 403 | 角色不足，或 Cookie 会话认证调用缺少 `X-CSRF-Token`（`invalid csrf token`）。 |
| 500 | 数据库错误。 |

#### PUT /admin/settings/agent-profiles

全量替换自定义 Agent 图标配置（存储于 `agent_profiles` 表），对应 OpenAPI `PUT /admin/settings/agent-profiles`。
**仅系统管理员（`admin`）可用**（`auth.RequireAdmin`）；`group_admin`、`project_admin`、`user` 返回 `403 insufficient role`。

语义要点：

- **整体替换**：本次提交的 `profiles` 完整替换原有自定义图标配置（事务内写入传入项并删除未传入项）。显式传 `[]` 清空全部自定义图标（之后前端回退使用内置 Agent 图标映射）。
- **空图标过滤**：校验时允许 `icon` 为 `""`（空串），但**落库前会忽略（过滤）所有 `icon == ""` 的项**；200 响应也只返回过滤后实际保存的项。
- **生效与多实例收敛**：保存成功后当前实例立即重载识别引擎快照（`Reload`，同时包含规则与图标）；其他实例在 **30 秒**内通过后台 TTL 刷新自动收敛。
- **审计**：记录 `settings` 资源（`field = "agent_profiles"`）的 before/after 摘要——内置图标记为 `name=builtin:<id>`，自定义 PNG 只记 `name=custom-png:<base64字符数>chars`，**不把 base64 原文写入审计日志**。
- **请求体大小上限**：请求体 JSON 整体受全局 `httpx.MaxBodyBytes`（**1 MiB** = 1,048,576 字节）上限约束，超过返回 `400 request body too large`。一次提交多个自定义 PNG 图标时请控制图片体积（WebUI 上传时会先在浏览器端光栅化为小尺寸 PNG 再提交）。

请求体对应 OpenAPI schema `UpdateAgentProfilesRequest`（`type: object`，`required: [profiles]`）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `profiles` | array | **必填数组**（OpenAPI `required: [profiles]`、`maxItems: 200`、元素 `AgentProfile`）：最多 **200** 条（按提交的数组长度校验，在过滤空图标项之前检查），**不接受省略、`null` 或非数组**（否则 `400 profiles must be a JSON array`）。显式 `[]` 清空全部自定义图标。 |

数组元素的 schema 为 `AgentProfile`（`type: object`，`required: [name, icon]`，`additionalProperties: false`，保存时拒绝元素中的未知字段）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `name` | string | **必填**（`required: [name, icon]` 包含）：非空且**数组内唯一**的规范化 Agent 标识——必须等于其规范名（ASCII 小写、仅 RFC 9110 产品 token 字符 `tchar`、不超过 64 字节，`CanonicalName(name) == name`），为空、含大写/非法字符或与前面的项重复均返回 `400`。 |
| `icon` | string | **必填键**（在 `required` 中；值为字符串，允许为空串 `""`，但空串项在保存时被忽略）。允许的图标值三种形式：① `""`（保存时过滤，不落库）；② `builtin:<id>`——固定前缀 `builtin:` 加 **1..40 位**后缀，后缀字符仅限 `[a-z0-9-]`（如 `builtin:codex`、`builtin:openai`、`builtin:pi`；后端只校验格式，WebUI 按内置图标目录渲染，未识别的内置 key 回退默认 Agent 图标）；③ PNG data URI `data:image/png;base64,<base64>`——其中 base64 部分**不超过 43000 个字符**，必须是合法的 standard base64，解码后字节数在 **8 到 32768（32 KiB）字节之间**（含两端）且以 8 字节 PNG 魔数（`89 50 4E 47 0D 0A 1A 0A`）开头。直接提交 SVG/JPEG/WebP data URI 或其他前缀会返回 `400`（WebUI 上传框支持选择 PNG/JPEG/WebP/SVG 文件，并在浏览器端按 64×64、48×48、32×32 依次等比居中光栅化为 PNG data URI，直到 base64 长度不超限后再提交）。 |

请求 JSON 示例（第 3 项演示 `icon: ""` 会在保存时被忽略）：

```json
{
  "profiles": [
    {"name": "openclaw", "icon": "builtin:codex"},
    {"name": "hermes", "icon": "builtin:pi"},
    {"name": "codex", "icon": ""}
  ]
}
```

响应 `200 OK`（OpenAPI schema `AgentProfilesResponse`，`required: [profiles]`；`profiles` **恒为非 `null` 数组**，已过滤 `icon` 为空串的项，顺序按提交顺序保留）：

```json
{
  "profiles": [
    {"name": "openclaw", "icon": "builtin:codex"},
    {"name": "hermes", "icon": "builtin:pi"}
  ]
}
```

| 状态码 | 条件 |
|--------|------|
| 200 | 全量替换成功，返回过滤空图标项后的配置列表。 |
| 400 | JSON 非法或请求体超过 1 MiB（`request body too large`）；`profiles` 缺失、为 `null` 或非数组（`profiles must be a JSON array`）；超过 200 条；元素含未知字段；`name` 为空/非规范名/重复；`icon` 前缀非法、内置后缀长度或字符集不符、base64 超 43000 字符、base64 解码失败、解码字节数不在 8–32768 之间或缺少 PNG 魔数。错误文案通常以 `agent_profiles` 或 `agent_profiles[i]` 开头。 |
| 401 | 未认证（无凭据、token 无效或用户已禁用）。 |
| 403 | 角色不足（非 `admin`，返回 `insufficient role`），或 Cookie 会话认证调用缺少/携带错误的 `X-CSRF-Token`（`invalid csrf token`）。 |
| 500 | 数据库读写失败；或配置已落库但当前实例重载失败（`settings saved, but this instance failed to reload agent profiles: …`，此时其他实例仍会在 30 秒内收敛）。 |

#### POST /admin/settings/agent-identify-test

用当前线上生效规则或给定的草稿规则，对一组测试请求头与系统提示词试算一次 Agent 识别（对应 OpenAPI
`POST /admin/settings/agent-identify-test`）。**仅系统管理员（`admin`）可用**（`auth.RequireAdmin`）。
本接口**只读**：不修改、不保存任何识别规则，不写数据库，也不写审计日志（路由使用 `withoutAudit` 包装）。
请求体 JSON 同样受全局 **1 MiB** 上限约束（超限 `400`），且必须是一个合法 JSON 对象（`{}` 合法）。

请求体对应 OpenAPI schema `AgentIdentifyTestRequest`（`type: object`，**无必填属性**，三个字段均可省略）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `rules` | array | 可选草稿规则数组（OpenAPI `maxItems: 100`，元素为 `AgentIdentifyRule`）。**省略该键**表示使用当前实例线上生效的规则快照试算；传入**数组**（含空数组 `[]`）则按该草稿规则数组试算（数组顺序即匹配优先级，每条规则须通过 `AgentIdentifyRule` 全部校验且总数 ≤100）。**切勿传 `null`**：显式传 `"rules": null` 会返回 `400 agent_identify_rules must be a JSON array`。 |
| `headers` | object | 可选请求头键值对（OpenAPI `type: object`，`additionalProperties` 值为 `string`）。**头名大小写不敏感**（服务端统一转小写后按键查找，与规则的 `header` 字段对应）。属性值必须是字符串，否则 JSON 反序列化失败返回 `400`。 |
| `system_prompt` | string | 可选系统提示词文本，供 `source=system_prompt` 的规则匹配；同样最多扫描前 **8192 字节**（超出部分截断）。省略或为空串时 `system_prompt` 规则因目标文本为空而跳过。 |

请求 JSON 示例一（使用线上生效规则：省略 `rules`；`User-Agent: curl/8.10.0` 不匹配下标 0–8 的专用 UA 规则，随后命中下标 9 的 OpenClaw prompt 规则）：

```json
{
  "headers": {
    "User-Agent": "curl/8.10.0"
  },
  "system_prompt": "You are a personal assistant running inside OpenClaw.\nFollow the user instructions."
}
```

对应的 `200 OK` 响应示例（全新默认规则下 `rule_count` 为 12、OpenClaw 规则下标为 9；尚未给 `openclaw` 配置自定义图标时 `icon` 为 `""`）：

```json
{
  "matched": true,
  "agent": "openclaw",
  "matched_rule_index": 9,
  "rule_count": 12,
  "source": "system_prompt",
  "header": "",
  "pattern": "^You are a personal assistant running inside OpenClaw",
  "icon": ""
}
```

请求 JSON 示例二（使用草稿 `rules` 试算自定义头 `X-My-Agent`）：

```json
{
  "rules": [
    {"source": "header", "header": "X-My-Agent", "pattern": "^([a-z]+)"},
    {"pattern": "^([^/;(\\s]+)"}
  ],
  "headers": {"x-my-agent": "mybot/1.0"}
}
```

上例命中草稿下标 0 的规则，返回 `matched: true`、`agent: "mybot"`、`matched_rule_index: 0`、`rule_count: 2`、`source: "header"`、`header: "X-My-Agent"`、`pattern: "^([a-z]+)"`（`icon` 取决于当前是否给 `mybot` 配置了图标）。

响应字段对应 OpenAPI schema `AgentIdentifyTestResponse`（`type: object`，`required` 包含全部 **8 个字段**，任何情况下都完整返回）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `matched` | boolean | 是否命中规则（等价于 `matched_rule_index >= 0`）。 |
| `agent` | string | 识别出的规范 Agent 标识（固定名或规范化后的捕获文本）；未命中时为 `""`。 |
| `matched_rule_index` | integer | 命中的规则下标（**0-based**）：传了草稿 `rules` 时为草稿数组中的下标，未传 `rules` 时为线上完整规则快照中的下标；未命中任何规则时为 `-1`。 |
| `rule_count` | integer | 本次试算使用的规则条数：传了草稿 `rules` 时为草稿数组长度（如 `[]` 时为 `0`），未传 `rules` 时为当前线上规则快照条数（默认 **`12`**；快照未初始化时为 `0`）。 |
| `source` | string | 命中规则的来源：`"header"` 或 `"system_prompt"`；未命中时为 `""`。 |
| `header` | string | `source` 为 `"header"` 时命中规则匹配的归一化请求头名（如 `"User-Agent"`、`"X-My-Agent"`）；未命中或 `source` 为 `"system_prompt"` 时为 `""`。 |
| `pattern` | string | 命中规则的正则表达式原文；未命中时为 `""`。 |
| `icon` | string | 命中 `agent` 当前在实例图标配置快照中配置的图标（`builtin:<id>` 或 PNG data URI）；未命中、未给该 Agent 配置图标时，或引擎未装配时为 `""`。注意：即使使用草稿 `rules` 试算，`icon` 也取自当前已保存的图标配置。 |

匹配逻辑与线上请求一致：按数组顺序逐条匹配，`headers` 值先 `TrimSpace`、`system_prompt` 截断至前 8192 字节，首条产生非空规范名的规则胜出（捕获组规范化后为空串会继续后续规则）。

| 状态码 | 条件 |
|--------|------|
| 200 | 试算完成（未命中也返回 `200`，此时 `matched=false`、`matched_rule_index=-1`）。 |
| 400 | JSON 非法或请求体超过 1 MiB（`request body too large`）；`rules` 显式为 `null` 或非数组；`rules` 超过 100 条或存在未知字段、非法 `source`/`header`、凭据请求头、非法/空正则、捕获组数量不符、非规范 `name`（错误前缀为 `agent_identify_rules`）；`headers` 的值不是字符串。 |
| 401 | 未认证（无凭据、token 无效或用户已禁用）。 |
| 403 | 角色不足（非 `admin`，返回 `insufficient role`），或 Cookie 会话认证调用缺少/携带错误的 `X-CSRF-Token`（`invalid csrf token`）。 |
| 500 | 通用内部错误兜底（本接口正常路径不访问数据库、不修改规则）。 |

### 3.8 webhook

> **软删除**：本节资源的删除接口均为逻辑删除——行保留在库中（`deleted_at` 记删除时间），不是物理删除，可由运维恢复。

webhook 订阅用于接收出站事件。投递是异步且带签名的；确切语义见附录。

webhook 对象的字段：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `name` | string | |
| `url` | string | 接收端地址；必须为 `http` 或 `https`。 |
| `secret` | string | **恒为掩码**（只写不读回）。 |
| `event_types` | array | 订阅的事件类型；`[]` 表示订阅全部。 |
| `enabled` | bool | 禁用后不接收任何投递。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

#### POST /admin/webhooks

| 字段 | 类型 | 必填 | 默认值 | 说明 |
|------|------|------|--------|------|
| `name` | string | 否 | `""` | |
| `url` | string | **是** | — | 必须能解析为带 host 的 `http`/`https` URL。 |
| `secret` | string | 否 | `""` | 用于签名投递（至多 256 字节）；绝不回读。 |
| `event_types` | array | 否 | `[]` | 非空字符串；`[]`（或省略）表示订阅全部。 |
| `enabled` | bool | 否 | `true` | |

```bash
curl -X POST http://127.0.0.1:8080/admin/webhooks \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"name": "siem", "url": "https://example.com/hooks/llm",
       "secret": "<HMAC_SECRET>", "event_types": ["quota.exceeded"]}'
```

响应 `201 Created` —— webhook 对象；`secret` 为掩码。

| 状态码 | 条件 |
|--------|------|
| 201 | 已创建。 |
| 400 | JSON 非法；URL 非法；`event_types` 含空串。 |
| 500 | 数据库错误。 |

#### GET /admin/webhooks

```json
{"webhooks": [ /* webhook 对象，secret 已掩码 */ ]}
```

#### GET /admin/webhooks/{id}

响应 `200 OK` —— 单个 webhook 对象（secret 掩码）；不存在时 `404 webhook not found`。

#### PUT /admin/webhooks/{id}

局部更新。

| 字段 | 类型 | 说明 |
|------|------|------|
| `name` | string | |
| `url` | string | 必须是合法 `http(s)` URL。 |
| `secret` | string | **空串表示保持不变**——该字段不可读回，因此也无法用空值清空。 |
| `event_types` | array | 整体替换订阅集合；`[]` 表示订阅全部。 |
| `enabled` | bool | |

响应 `200 OK` —— 更新后的 webhook 对象。

#### DELETE /admin/webhooks/{id}

响应 `200 OK`：

```json
{"ok": true}
```

#### GET /admin/webhooks/{id}/deliveries

该订阅的投递记录，按时间倒序分页（`page` 默认 1，`page_size` 默认 50，上限 500）。

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 投递 ID。 |
| `webhook_id` | integer | 所属订阅。 |
| `event_type` | string | 投递的事件类型。 |
| `status` | string | `pending`、`success` 或 `failed`。 |
| `attempts` | integer | 已尝试次数。 |
| `last_status` | integer | 最后一次尝试的 HTTP 状态码（网络错误为 `0`）。 |
| `last_error` | string | 最后一次尝试的错误文本。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

```json
{
  "deliveries": [
    {"id": 11, "webhook_id": 1, "event_type": "quota.exceeded", "status": "success",
     "attempts": 2, "last_status": 200, "last_error": "",
     "created_at": "2026-09-01T16:00:00Z", "updated_at": "2026-09-01T16:00:06Z"}
  ],
  "total": 1,
  "page": 1,
  "page_size": 50
}
```

### 3.9 导入

一次性导入存量数据（分组、用户、凭据、上游模型、下游模型、路由边与密钥）。这是唯一的**批量**写入入口——
每个实体另有各自的 `POST` 端点，`GET /admin/usage/export` 是用量明细导出，与本接口无关。

**处理顺序**固定为
`user_groups → users → credentials → provider_models → service_models → targets → auto service models → keys`：
后者可引用同一请求中先前创建的实体（上游模型按名字引用凭据、路由边引用下游名与上游模型、
密钥引用下游名）。`dry_run=true` 只做校验与计划，不写库。`auto service models` 步骤位于
显式 `service_models` 与 `targets` 之后：本次新建的每个 `(provider, model_id)` 模型组都会
ensure 其自动服务模型与 `auto_created=true` 关联边（见 §3.11），因此显式导入的同名服务模型
优先，自动 ensure 按 skipped 告警。

payload 的分节名（`provider_models[]`、`service_models[]`、`targets[]`、`keys[]`）是**导入契约**，
保持不变；合并后的 schema 下它们分别创建 `model_type='up'` / `model_type='down'` 的 `ai_model`
行与 `ai_model_targets` 边。

分组导入保持扁平：`user_groups[]` 不接受 `parent_group_id` 字段，导入的分组一律为根节点
（`parent_group_id = 0`）；payload 中未知的 `parent_group_id` 会被忽略。如需父子关系，
请在导入后通过 `PUT /admin/user-groups/{id}` 设置。

**幂等键** —— 已存在的实体记为 `skipped`，因此重跑同一份 payload 不会产生重复数据：

| 种类 | 幂等键 |
|------|--------|
| `user_groups` | `name` |
| `users` | `name` |
| `credentials` | `name` |
| `provider_models` | `(provider, model_id)`（up 行内） |
| `service_models` | `name_key`（由 `name` 归一化生成，down 行内） |
| `targets` | `(下游名 name_key, (provider, model_id))` —— 按上游**身份** `(provider, model_id)` 而不是数值 ID 做键，因此 `dry_run` 下新建行也能一致解析 |
| `keys` | `token`（哈希后比较） |

**同一份 payload 内**重复出现的条目按同一口径处理（第二条记为 `skipped`），因此 payload 里
出现重复是合法的。

自动服务模型及其 `auto_created` 关联边按本次新建的上游模型组维护，并在 `details` 中以
`service_model` / `target` 记录。名称键冲突时记一条 `service_model` 的 `skipped` 告警，
`message` 为 `auto service model skipped: name key already taken`（计入 `skipped`，不计入
`errors`）。`dry_run=true` 同样报告计划中的自动 `created` / `skipped` 明细，但不写库。

**请求体**

| 字段 | 类型 | 说明 |
|------|------|------|
| `dry_run` | bool | 只做计划，不写库。 |
| `user_groups[].name` | string | 必填。 |
| `user_groups[].token_quota_rules` | string | 可选；校验同 `/admin/user-groups`。 |
| `users[].username` | string | 必填。导入的用户不设置邮箱、密码与访问 token；需管理员通过 `PUT /admin/users/{id}` 设置凭据。 |
| `users[].display_name` | string | 可选，显示名。 |
| `users[].role` | string | `admin`、`group_admin`、`project_admin` 或 `user`；默认 `user`。 |
| `users[].group` | string | 分组**名**；空 = 不指定。必须能解析到库中/本次计划的分组。 |
| `credentials[].name` | string | 必填。 |
| `credentials[].description` | string | 可选。 |
| `credentials[].enabled` | bool | 可选；默认 `true`。 |
| `credentials[].secrets` | array | 与 `POST /admin/credentials` 同一形态与校验：`[{key, value, location}]`；`key` 必填，`location` 只支持 `header`（省略即 `header`）。value 加密落库、绝不回显。 |
| `provider_models[].provider` / `model_id` | string | `model_id` 必填；`(provider, model_id)` 为幂等键。 |
| `provider_models[].url` | string | 必填。 |
| `provider_models[].credential` | string | 凭据**名**；空 = 不引用凭据。必须能解析到库中/本次计划的凭据。 |
| `provider_models[].protocol_types` | string[] | 协议集合（写入 `ai_model.protocol_type` 列）：`openai-completions`、`anthropic-messages`、`openai-responses`、`openai-decisions`、`systemone`、`gemini-generate-content`、`openai-embeddings`、`openai-images`、`openai-speech`、`openai-transcriptions`、`cohere-rerank`、`openai-realtime`、`gemini-live` 或 `custom-passthrough`。 |
| `provider_models[].model_name` | string | 可选展示名。 |
| `provider_models[].quota_day` / `enabled` | integer / bool | 可选；默认 `-1` / `true`。 |
| `provider_models[].context_window` | integer | 可选能力声明；须 `>= 0`（校验同 `POST /admin/provider-models`），并复制到自动创建的服务模型。 |
| `provider_models[].max_output_tokens` | integer | 可选能力声明；须 `>= 0`，并复制到自动创建的服务模型。 |
| `provider_models[].supports_image` | bool | 可选能力声明；复制到自动创建的服务模型。 |
| `provider_models[].effort_levels` | array | 可选；校验与归一化同 `POST /admin/provider-models`，并复制到自动创建的服务模型。 |
| `provider_models[].compat_options` | object | 可选；校验同 `POST /admin/provider-models`。 |
| `service_models[].name` | string | 必填。对外下游名；`name_key` 由它派生。 |
| `service_models[].display_name` / `description` | string | 可选。 |
| `service_models[].enabled` | bool | 可选；默认 `true`。 |
| `service_models[].routing_strategy` | string | 必填；必须是已注册策略（见 `GET /admin/service-models/strategies`）。 |
| `service_models[].routing_strategy_args` | string | 策略私有配置 JSON；校验与规范化同 `POST /admin/service-models`。 |
| `service_models[].classification_frequency` | string | 可选；`every_request`（默认）、`per_message` 或 `per_session`，校验同 `POST /admin/service-models`。 |
| `service_models[].aliases` | array | 可选全局别名；校验同 `POST /admin/service-models`（见 §3.11）。导入引用键仍是规范名 `name`。 |
| `service_models[].context_window` / `max_output_tokens` / `supports_image` / `effort_levels` | integer / integer / bool / array | 可选能力声明；仅供 `/v1/models` 展示，不参与网关强制。 |
| `targets[].service_model` | string | 下游**名**；必填且必须能解析。 |
| `targets[].provider` / `model_id` | string | 上游模型引用；必填且必须解析到库中/本次计划的上游行（`model_type='up'` 的 `ai_model`）。 |
| `targets[].priority` | integer | 可选；默认 `0`。越小越先尝试。 |
| `targets[].enabled` | bool | 可选；默认 `true`。 |
| `targets[].tier` | string | 可选层级标签；去首尾空白且最多 64 个字符（超长时该条目记 `error`，文案 `tier must not exceed 64 characters`）。`service_models` 条目配置了 `tiers` 时，保存该服务模型会按本次导入声明的目标集合校验层级引用与 `default_model_id`；不通过则记为该服务模型的 `error` 明细且不写库，`dry_run` 走同一套校验。 |
| `keys[].token` | string | **明文**，必填。导入时哈希，明文不落库、不回显。 |
| `keys[].user` | string | 属主**名**，必填且必须可解析。 |
| `keys[].group` | string | 分组名；空 = 不指定。 |
| `keys[].name` / `max_tokens` | string / integer | 可选。 |
| `keys[].service_models` | array | 该密钥可调用的下游**名**；空 = 该密钥不能调用任何模型。同一条目内重复会被拒绝。 |

上游密钥**不**在模型行里：写进 `credentials[].secrets`，再由 `provider_models[].credential`
按名引用。

导入的关联边**没有 weight 字段**，也不能设置 `auto_created`；路由权重只存在于所属服务模型的
`routing_strategy_args`（见 §3.11），导入的手工边一律落为 `auto_created=false`。
导入条目中旧版的 `scope` / `scope_id` 字段会被忽略。
`routing_strategy` 为 `keyword` 的服务模型由规则派生候选边（见 §3.11「派生候选边」）：新建时按
规则写入，`targets` 中显式指向它的条目会被跳过（`details` 记 `skipped`，`message` 为
`candidate targets are derived from keyword rules`）。

**响应**

```json
{
  "dry_run": false,
  "summary": {"created": 7, "skipped": 1, "errors": 1},
  "details": [
    {"kind": "group", "ref": "team-a", "action": "created"},
    {"kind": "provider_model", "ref": "zhipu/glm-5.1", "action": "created"},
    {"kind": "target", "ref": "glm-5.1→zhipu/glm-5.1", "action": "created"},
    {"kind": "key", "ref": "[REDACTED]…wxyz", "action": "error", "message": "user not found: bob"}
  ]
}
```

- `details[].kind` 取值 `group` / `user` / `credential` / `provider_model` / `service_model` /
  `target` / `key`。
- `details[].action` 取值 `created` / `skipped` / `error`；错误时给出 `message`。
  自动创建同名冲突表现为 `service_model` 条目、`action=skipped`，并带 `message`
  （`auto service model skipped: name key already taken`）。
- `details[].ref` 只承载非敏感标识——名字、`provider/model_id`、
  `下游名→provider/model_id`、或 token 展示前缀，
  绝不含 token 明文，也绝不含密钥值。

单条失败会被记录且不中断其余条目；请求本身返回 `200`。导入的用户**不返回**访问 token，且创建时不设置邮箱与登录密码，因此管理员需先通过 `PUT /admin/users/{id}` 设置凭据，之后用户才能登录并通过 `POST /api/user/token` 自行生成或 rotate token。

```bash
curl -X POST http://127.0.0.1:8080/admin/import \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "dry_run": true,
    "user_groups": [{"name": "team-a", "token_quota_rules": "[{\"mode\":\"day\",\"limit\":1000000}]"}],
    "users": [{"username": "bob", "role": "user", "group": "team-a"}],
    "credentials": [{"name": "zhipu", "secrets": [{"key": "Authorization", "value": "Bearer <上游密钥>"}]}],
    "provider_models": [{"provider": "zhipu", "model_id": "glm-5.1", "url": "https://open.bigmodel.cn/api/paas/v4",
                         "credential": "zhipu", "protocol_types": ["openai-completions"]}],
    "service_models": [{"name": "glm-5.1", "routing_strategy": "decision",
                        "routing_strategy_args": "{\"decision_model_id\": 1, \"tiers\": [{\"id\": \"simple\", \"name\": \"SIMPLE\"}, {\"id\": \"complex\", \"name\": \"COMPLEX\"}], \"fallback_tier\": \"complex\"}"}],
    "targets": [{"service_model": "glm-5.1", "provider": "zhipu", "model_id": "glm-5.1", "tier": "simple"}],
    "keys": [{"name": "bob-default", "user": "bob", "group": "team-a", "token": "sk-legacy-…",
              "service_models": ["glm-5.1"]}]
  }'
```

### 3.10 计费与金额

网关可以在 token 之外**按钱**计量：每个模型可配价目，每笔请求记录花了多少，配额可以按
金额限额，用量报表也能给出金额。这些都默认关闭——模型不配 `currency` 时一切照旧记 `0`。

#### 金额一律是纳元（JSON 字符串）

API 里所有金额都是**整数纳元**（字段后缀 `_nanos`），1 纳元 = `1e-9` 个币种单位，
1 个币种单位 = `1000000000` 纳元。因此 0.075 元/百万 token 记作单价 `"75000000"`，
1 token 的成本是 `75` 纳元，不再像微元那样被截断为 0。

跨 JSON API 的 `*_nanos` 字段——价目的 `base.*_nanos` 与 `rates[].amount_nanos`、
用量的 `cost_vendor_nanos` / `cost_platform_nanos`、汇总的
`total_cost_platform_nanos`——一律用**十进制字符串**（`"75000000"`，匹配
`^[0-9]+$`）传输；服务端内部为 int64。原因是 JS `Number` 的安全整数上限约 `9e15`，
纳元下约 900 万币种单位就会越界。请求中 `*_nanos` 使用 JSON 数字、负数、非数字字符串
或超过 int64 的值都返回 400。CSV 导出使用同名的 `cost_vendor_nanos` /
`cost_platform_nanos` 列，值是十进制数字串。`/api/user/quota` 的 `used` 也统一为
字符串（token 与 cost 一致），`limit` 保持 JSON 数字。

单价单位仍是**每百万 token 的金额单位数**，现在刻度是纳元：「1 元/百万 token」记作
`"1000000000"`，「0.075 元/百万」记作 `"75000000"`。成本公式为
`Σ(组件 token 数 × 组件单价_nanos) / 1_000_000`，128 位乘加、结果饱和到 int64 上界。
**`currency_rates.rate_micros` 不变**：汇率仍是微元比率（JSON 数字），折算公式仍是
`amount × rate_micros / 1e6`，只是 `amount` 现在以纳元计。

#### 两个金额列、两种币种

每行用量带两个金额，都在记账时刻定死（字段为纳元十进制字符串）：

| 字段 | 币种 | 含义 |
|------|------|------|
| `cost_vendor_nanos` | 记账时选中上游行的 `ai_model.currency` | 这笔请求在厂商币种下花了多少。 |
| `cost_platform_nanos` | `settings.platform_currency`（默认 `CNY`） | 同一笔花费按记账时刻生效的汇率折算到结算币种的结果。 |

两列只在请求记账时写一次。此后追加价目、改模型币种、改汇率或改 `platform_currency`
**都不会改写历史**（显式价目纠错重算除外，见下）：老行保持当时记账的金额。模型币种与
结算币种相同时无需汇率（`platform = vendor`）。两者不同且记账时刻没有可用汇率时，
模型币种金额照常落库，平台金额记 `"0"`。

用量行不冗余币种：`cost_vendor_nanos` 的币种要去 `ai_model.currency`（上游行）取。这也是为什么
汇总行的 `currency` 只描述 `cost_platform_nanos`（以及 `group_by=model` 时的模型币种金额），
以及为什么 `cost_vendor_nanos` 在 `group_by=model` 之外恒为 `"0"`。

#### 价目快照：base + rates 扩展费率

价目以**追加式快照**保存。每份快照由规则头、四个**基础价** `base` 与若干**扩展费率行**
`rates` 组成，不再有固定的峰谷六列：

| 字段 | 说明 |
|------|------|
| `base.input_nanos` / `base.output_nanos` / `base.cache_read_nanos` / `base.cache_write_nanos` | 基础输入 / 输出 / 缓存读 / 缓存写价（纳元/百万 token，十进制字符串）。任何组件找不到扩展行时的最终回退值；`0` 是合法价格。 |
| `base.input_character_nanos` | Speech 每输入字符价格（纳元，十进制字符串）。`> 0` 时 Speech 走字符口径。 |
| `base.input_audio_nanos` / `base.output_audio_nanos` | 每百万输入 / 输出音频 token 价格（纳元，十进制字符串）。为 `0` 时分别回退 `base.input_nanos` / `base.output_nanos`。 |
| `base.input_second_nanos` / `base.output_second_nanos` | Transcription 每秒价格（纳元，十进制字符串）。秒口径下 `output_second_nanos > 0` 优先于 `input_second_nanos`。 |
| `rates[].component` | `input` / `output` / `cache_read` / `cache_write`。 |
| `rates[].period` | `peak` / `offpeak` / `""`（空串 = 不分时段的通配行）。 |
| `rates[].context_min_tokens` | 该行生效的最小 prompt token 数（整数，`>= 0`，`0` = 基础档）。 |
| `rates[].amount_nanos` | 该行单价（纳元/百万 token，十进制字符串）。 |

扩展费率行按 `(component, period, context_min_tokens)` 唯一。计价过程：

1. **Token 拆分**：`prompt = max(0, prompt_tokens)`；
   `cache_read = min(max(0, prompt_cache_read_tokens), prompt)`；
   `cache_write = min(max(0, prompt_cache_write_tokens), prompt - cache_read)`；
   `input = prompt - cache_read - cache_write`；`output = max(0, completion_tokens)`。
   四个分量都非负且 `input + cache_read + cache_write == prompt`。
2. **每个组件独立选价**：候选行必须 component 匹配、`context_min_tokens <= prompt_tokens`、
   `period` 等于当前时段或为空串（当前时段为 `""` 时只匹配空串行）。先取
   `context_min_tokens` 最大的档位（**档位优先于时段精确度**）；同档内精确 `period`
   优先于空串通配；没有候选时回退 `base.<component>_nanos`。支持只有部分组件/档位配置了
   扩展价。
3. **金额**：`Σ(组件 token 数 × 组件单价_nanos) / 1_000_000` 得纳元（128 位乘加，超界
   饱和到 int64 上界）。
4. **`cache_write` 独立计价**：缓存写入 token 不再并入输入未命中档，而是按
   `cache_write` 组件计价；未配置匹配行时使用 `base.cache_write_nanos`，其默认 `0`
   即**免费**，**不会**自动回退输入价。
5. **上游自报优先**：`use_upstream_cost` 为 `true`（默认）且上游响应带 `usage.cost > 0`
   时，直接采信该值（四舍五入到纳元；NaN/Inf/非正值按 0）作为 `cost_vendor_nanos`，
   不再查价目。
6. **否则网关自算**，`enable_peak_pricing` 决定时段维度：
   - `enable_peak_pricing = false`（默认）→ 时段固定为 `""`，**只使用基础价与
     `period=""` 的扩展行**，忽略所有 `peak` / `offpeak` 行。这是破坏性变化：旧实现
     关闭峰谷时恒取空闲价三列；若只配置了 `peak` / `offpeak` 行而基础价为 `0`，现在
     会按 `0` 计费。
   - `enable_peak_pricing = true` → 按下面的峰谷规则判定；时段**无法评估**（没配
     `peak_hours`、时区非法、窗口格式错、`days` 全越界）时按**高峰价**计价——fail-closed，
     绝不静默打折。只有显式开启峰谷的模型会走到这条路径。

#### 音频计价（speech / transcription）

音频模型（`openai-speech` / `openai-transcriptions` 协议族）在上述五个音频基础价字段与四个文字 token 价格之外计量。
音频计价始终使用价目快照的**基础价平铺**：`peak_hours` 峰谷与 `rates` 扩展费率档位**都不参与**音频计价；
音频 token 价为 `0` 时回退同名文字 token 价（`input_audio_nanos` → `input_nanos`、`output_audio_nanos` → `output_nanos`）。
上游自报 `usage.cost > 0` 仍按 `use_upstream_cost` 优先；汇率折算、价目纠错重算与配额成本规则沿用既有逻辑；
音频流量 `usage_quantity` 保持 `0`。端点行为（SSE 注入/解码、媒体类型与时长优先级）见 §2
`POST /v1/audio/speech` 与 `POST /v1/audio/transcriptions`。

- **Speech 口径**：`base.input_character_nanos > 0` 时走字符口径（`input_characters × input_character_nanos`，
  完成侧不计费）；否则 token 口径：提示 token 按 `base.input_nanos`，完成音频 token 按
  `base.output_audio_nanos`（为 0 回退 `base.output_nanos`）。
  `completion_tokens = completion_audio_tokens = floor(音频时长秒 × speed × 20)`；时长不可得或 speed
  无效时回退上游事件 `output_tokens`。输入字符数按最终记账 target 的 provider 名判定：`openai` 取
  Unicode 码点数（含空白），其它 provider 名忽略空白。
- **Transcription 口径**：有 token 用量（`prompt_tokens > 0` 或 `completion_tokens > 0` 或
  `prompt_audio_tokens > 0`）且价目声明了任一 token 价（`input_nanos` / `output_nanos` /
  `input_audio_nanos` / `output_audio_nanos` > 0）时走 token 口径：输入音频 token 按
  `base.input_audio_nanos`（为 0 回退 `base.input_nanos`），其余提示 token 按 `base.input_nanos`，
  输出 token 按 `base.output_nanos`；否则走秒口径 `round(秒数 × rate)`，`rate` 为
  `base.output_second_nanos`（> 0 优先）否则 `base.input_second_nanos`（> 0）否则 0（秒价均为 0 或秒数非法/非正时
  秒口径费用为 0；两套都声明且响应带 token 用量时 token 优先；只配秒价时响应给的 token 不覆盖秒价）。
  `input_audio_seconds` 记录最终采用的时长秒（0 表示未知）；时长优先级：usage duration → 响应顶层
  `duration` → SRT/VTT 时间戳（仅当响应 Content-Type 包含 `text` 时）→ 上传文件容器时长。
- **汇总表口径**：`daily_usage_summaries` 不新增音频计量列；零 token 跳过守卫放宽，且投影路径对计入配额的所有行都调用日汇总，因此 `total_tokens > 0` **或** `input_characters` / `prompt_audio_tokens` / `completion_audio_tokens` / `input_audio_seconds` 任一 > 0 的行都会写入聚合行。请求数与成本列照常累计；token 列按现有口径累计该行实际 prompt/completion tokens（token 计价的音频请求可带 token 值，按字符/按秒且无 token 的请求 token 列为 0）。音频计量本身只存管理端用量明细/导出中的四个字段；五张派生日报表（`daily_usage_models`、`daily_usage_keys`、`daily_usage_users`、`daily_usage_groups`、`daily_usage_agents`）与 `usage_sessions` / `usage_turns` 不加音频计量列。配额成本规则读 `llm_usage_logs.cost_platform_nanos`，音频成本自然纳入；token 配额规则看到实际（可能为 0 的）token 数。
- **价目纠错**：纠错快照与审计值包含全部 9 个基础价字段；重算受影响用量时把行上记录的
  `input_characters` / `prompt_audio_tokens` / `completion_audio_tokens` / `input_audio_seconds` 与
  token 数一并传入计价输入，并由模型家族（`speech` / `transcription`）选择音频公式。


**调价 ≠ 纠错**：调整正式价格请 `POST /admin/provider-models/{id}/prices` **追加新快照**
（从 `effective_at` 起影响新请求，不回溯历史）。若某份已有快照是录入错误，必须用
`POST /admin/model-prices/{id}/correct` 修正并重算引用它的历史用量。

#### 自定义计价（`custom-passthrough` 模型）

`protocol_types` 含 `custom-passthrough` 的模型只接受**自定义计价**，字段与 token 计价互斥：

- `pricing_mode`：必填，`per_call`（按次固定价）或 `field`（按响应字段提取数量计价）；
- `unit_price_nanos`：必填，非负整数**十进制 JSON 字符串**纳元单价（如 `"12"`；`"0"` 合法，表示免费）；JSON 数字（含 `0`）返回 `400`；
- `usage_field`：`field` 模式必填，点号分隔的对象键/数组下标路径（各段非空，如 `usage.total_tokens` 或 `data.0.credits`）；
  `per_call` 模式必须为空；
- `usage_aggregate`：`field` 模式可选，`""` / `last`（默认，取最后一个命中值）/ `sum`（逐帧求和）；`per_call` 模式必须为空。

自定义价目只允许 `effective_at` + 上述字段 + `currency`（缺省沿用模型币种）；`base`、`rates` 与非 `{}` 的
`peak_hours` 一律 `400`（若提供 `base`，全部 9 个基础价字段必须为零，包括 5 个音频字段）。快照 `peak_hours` 固定落库为 `{}`，模型的峰谷开关、token 单价与
`custom_http_headers` 等推理适配设置不参与自定义计价。计费数量 `quantity`：`per_call` 恒为 `1`；
`field` 在非流式响应体（`application/json` 或 `+json`，上限 8 MiB）或流式 SSE（`text/event-stream`，单事件上限
1 MiB）中按路径提取 JSON 数字，必须是非负整数（`12.0` 接受，负数/小数/字符串/缺失不算命中）。费用为
`unit_price_nanos × quantity`（饱和到 int64 上界），记入用量行 `cost_vendor_nanos` 与 `usage_quantity`；
`usage_quantity` 在 token 计价、上游非 2xx、字段未命中或未计费行为 `0`。提取未命中在服务端日志记
`custom usage field not found` 警告并按数量 `0` 计费（费用 `0`）；只有上游 2xx 计费，3xx/4xx/5xx 记
`usage_quantity = 0` 与零费用。自定义模型无生效价目时 `/custom` 转发前返回 `503 custom route pricing is not configured`。
若要免费，必须显式配置 `unit_price_nanos = "0"`。按协议族计价：token 计价模型只选择
`pricing_mode` 为空的快照——模型从 `custom-passthrough` 切到其它协议后遗留的自定义价目快照不参与
token 计费，若没有生效的 token 快照则按无生效价目 fail-closed（不会按 0 元计费）；`custom-passthrough`
模型要求最新生效价目为自定义计价，否则也 fail-closed（`no effective custom pricing`），与 `/custom`
入口的 503 预检口径一致。

**纠错不支持自定义价目**：对自定义计价快照调用
`POST /admin/model-prices/{id}/correct`（或模型组纠错）返回 `400 custom pricing does not support correction`；
需要改价时追加新快照（调价语义仍适用）。

#### 峰谷时段与计费日历

`peak_hours` 按价目快照配置，以 JSON **字符串**传递：

```json
{
  "timezone": "Asia/Shanghai",
  "windows": [
    {"days": [1, 2, 3, 4, 5], "start": "09:00", "end": "12:00"},
    {"days": [1, 2, 3, 4, 5], "start": "14:00", "end": "18:00"}
  ]
}
```

- `timezone` 为 IANA 名称；配了时区就必须有非空 `windows`。
- 窗口按以下两种方式之一匹配日期：
  - `days` 用 Go `time.Weekday` 编号（`0` = 周日 … `6` = 周六），指窗口**开始**的那一天；
    非 `workdays` 窗口至少需含一个 `0..6` 的合法值。
  - `workdays: true` 表示按计费日历匹配工作日（未登记的日期回落到周一至周五）；此时
    `days` 必须为空/省略。
- `start`/`end` 为 `HH:MM`（`24:00` 合法）。区间半开 `[start, end)`；`end <= start`
  表示跨午夜，此时次日 `[00:00, end)` 也算。跨午夜窗口的匹配日仍是窗口**开始**的那一天
  （即前一日）。
- `{}`、空串与字面量字符串 `"null"` 均表示无时段配置；JSON `null` 在纠错请求中作为缺失必填字段返回 `400`（创建时解码为空串，同样表示无时段）。
- **计费日历**修正星期规则：登记 `is_workday: false` 的日期（节假日）整日判为非高峰，
  登记 `true` 的（调休上班）照常按工作日判定。未登记的日期回落到「周一至周五为工作日」。
  `workdays` 窗口遵循同一日历：登记的节假日不匹配，登记的调休上班日匹配。
- 管理面写入时会拒绝无法评估的 `peak_hours`（时区非法、时钟串格式错、`days` 不可用），
  以及同时给出 `days` 与 `workdays: true` 的窗口，因为这样的配置会让该模型一直按高峰价计费。

#### 路由与校验

| 路由 | 用途 |
|------|------|
| `GET /admin/provider-models/{id}/prices` | 列价目快照，新版本在前：`{"prices": [...]}`。每份快照含 `base`、`rates` 与 `usage_count`。 |
| `POST /admin/provider-models/{id}/prices` | **追加**一份快照（调价，不影响历史）；成功返回 `201` 与价目行。`effective_at`（RFC 3339）必填；`currency` 缺省取模型币种；同模型同 `effective_at` 重复追加返回 `409`。token 计价用 `base + rates`，`custom-passthrough` 模型用自定义计价字段（见上「自定义计价」）。 |
| `DELETE /admin/model-prices/{id}` | 按**价目行** id 删除：`{"ok": true}`。若任何 `llm_usage_logs.price_id = id` 的用量行引用该快照，返回 `409`（`price snapshot has billed usage; correct it instead of deleting`）；未被引用的快照仍可删除，已有纠错审计行不删除。删除上游模型或模型组则改为级联删除其全部快照/费率行（即使有用量引用），并保留用量与审计行。 |
| `POST /admin/model-prices/{id}/correct` | **纠错**已有快照并回溯重算历史自算用量；请求体必须显式给出 `peak_hours`、`base`、`rates`（见下），成功返回 `200` 与 `{"price", "affected_usage_count", "skipped_upstream_count", "resynced_usage_count"}`；价目不存在返回 `404`；自定义计价快照返回 `400 custom pricing does not support correction`。 |
| `POST /admin/provider-model-groups/{id}/prices` | 为组内每个变体追加同一份 `base + rates` 快照（`custom-passthrough` 变体用自定义计价字段）；成功返回 `201` 与 `{"models": [...]}`。任一变体该 `effective_at` 已有价目返回 `409`。 |
| `DELETE /admin/provider-model-groups/{id}/prices/{price_id}` | 删除组内该 `effective_at` 的全部变体快照及其费率行；任一快照被用量引用返回 `409`。 |
| `POST /admin/provider-model-groups/{id}/prices/{price_id}/correct` | 纠错组内该 `effective_at` 的全部变体快照并回溯重算历史自算用量；请求体同单快照纠错的必填 `peak_hours` + `base` + `rates`；任一被纠错变体为自定义计价返回 `400 custom pricing does not support correction`；成功返回 `200` 与 `{"models": [...], "affected_usage_count", "skipped_upstream_count", "resynced_usage_count"}`。 |
| `GET /admin/billing-calendar?year=2026[&month=10]` | 该年（或该月）已登记的日期：`{"year": 2026, "days": [...]}`。`year` 缺省取业务时区当年。 |
| `PUT /admin/billing-calendar` | 按日期 upsert：`{"days": [{"date": "2026-10-01", "is_workday": false, "note": "国庆"}]}`。数组不可为空、`date` 不可重复、`is_workday` 每条必填；响应用同一形状。 |
| `DELETE /admin/billing-calendar/{date}` | 删除某天（`YYYY-MM-DD`）的登记：`{"ok": true}`。 |
| `GET /admin/currency-rates?from=USD&to=CNY` | 列该币种对的汇率快照（两个参数均必填）：`{"from_currency": "USD", "to_currency": "CNY", "rates": [...]}`。 |
| `POST /admin/currency-rates` | 追加一条汇率：`{"from_currency", "to_currency", "effective_at", "rate_micros"}` → `201`。同币种返回 `400`；同 `effective_at` 重复返回 `409`。 |
| `DELETE /admin/currency-rates/{id}` | 按 id 删除汇率行：`{"ok": true}`。 |

创建与纠错共用的校验规则（错误文案英文，一律 `400`）：

- `currency`：ISO 4217 三位字母（大小写不敏感，落库大写）；创建时缺省取模型当前币种，
  两处都没有或非法 → `400`；纠错不可修改。
- `effective_at`：RFC 3339 时间戳必填；同一模型同一 `effective_at` 重复返回 `409`；纠错不可修改。
- `peak_hours`：JSON 字符串；空串、字面量字符串 `"null"` 与 `{}` 表示无时段，其余须
  可评估（上述规则）。JSON `null` 在纠错请求中作为缺失必填字段返回 `400`；创建时解码为
  空串（同样表示无时段）。
- `base`：创建与纠错均必填；必须是 JSON 对象且 `input_nanos` / `output_nanos` /
  `cache_read_nanos` / `cache_write_nanos` 四个文字 token 字段全部存在且非 null（省略、`null`、
  `{}` 或任一字段缺失/null 均返回 `400`）。每个值必须是合法非负十进制整数字符串
  （`^[0-9]+$` 且不超过 int64）；JSON 数字、负数、非法字符串均 `400`。这四个字段不再有隐式零默认值。
  5 个音频字段 `input_character_nanos` / `input_audio_nanos` / `output_audio_nanos` /
  `input_second_nanos` / `output_second_nanos` 可选：创建时省略或 `null` 落 `"0"`；纠错时省略或 `null`
  沿用当前快照对应值（不静默清零），显式提供则替换。每个音频值也必须是合法非负十进制整数字符串
  （`^[0-9]+$`、不超过 int64），否则 `400`。响应始终回显全部 9 个基础价字段。
- `rates`：创建时可省略或为空数组（纠错时必须提供）；每行要求 `component` ∈
  `input|output|cache_read|cache_write`，`period` ∈ `""|peak|offpeak`，
  `context_min_tokens` 为整数且 `>= 0`，`amount_nanos` 为非 null 的非负十进制整数字符串
  （缺失或 null 的 `amount_nanos` 返回 `400`）；同一快照内
  `(component, period, context_min_tokens)` 重复 `400`。
- 纠错额外要求：`peak_hours`、`base`、`rates` 三项都必须显式提供（省略或 `null` 返回
  `400`，整份替换，不会静默按零值落库）；`base` 四个文字 token 字段必须全部提供且非 null（部分
  字段或 `{}` 返回 `400`）；5 个音频 `base` 字段可选（省略或 `null` 从当前快照继承、显式提供则替换）；
  请求中若出现 `provider_model_id`、`currency` 或 `effective_at` 任一字段（无论取值）返回 `400`。
- 旧六列峰谷价目请求字段不再被读取：未知 JSON 字段会被忽略；沿用旧请求体因缺少 `base`
  会返回 `400`，请改用 `base + rates`。
- 自定义计价额外校验：`pricing_mode` 必须为 `per_call` 或 `field`，`unit_price_nanos` 必须为非负十进制
  整数字符串（JSON 数字、负数、小数、超出 int64 返回 `400`）；`field` 模式 `usage_field` 必填且每段非空，
  `usage_aggregate` ∈ `""|last|sum`；`per_call` 模式 `usage_field` / `usage_aggregate` 必须为空；
  自定义请求出现 `base`、`rates` 或非 `{}` 的 `peak_hours` 返回 `400`；token 计价请求带非空
  `pricing_mode` / `usage_field` / `usage_aggregate`，或出现 `unit_price_nanos` 字符串（无论取值，含 `"0"`；
  `null` 等同缺省）同样返回 `400`（token 价目请勿携带该字段）。

价目对象字段：`id`、`provider_model_id`、`currency`、`effective_at`、`peak_hours`、
`base`、`rates`（每行含 `id`）、`pricing_mode`（`""` 为 token 计价，`per_call`/`field` 为自定义计价）、
`unit_price_nanos`（十进制字符串；token 计价为 `"0"`）、`usage_field`、`usage_aggregate`、
`usage_count`（引用该快照的用量明细条数；列表与纠错
响应给出实际值，创建响应与模型 `current_price` 中为 `0`）、`created_at`。`pricing_mode` 等四个自定义字段
在所有价目响应中恒返回（token 计价为空串或 `"0"`）。`base` 恒包含全部 9 个基础价键（4 个文字 token + 5 个音频，缺省音频值回显 `"0"`）。`rates` 按
`(component, period, context_min_tokens)` 排序。`DELETE` 只对 `usage_count == 0` 的快照
成功；被引用的快照只能纠错。

**纠错重算语义**（`POST /admin/model-prices/{id}/correct`）：在单个事务内完成，任一步
失败整体回滚；提交后立即失效该模型的计价缓存。

- 只更新 `peak_hours`、`base`（全部 9 个基础价字段，含 5 个音频价）并整体替换该快照的 `rates`；
  `provider_model_id`、`currency`、`effective_at` 保持不变；纠错审计快照包含全部 9 个基础价字段。
- 扫描 `llm_usage_logs WHERE price_id = id`：`pricing_source='computed'` 的行重算
  成本并更新，`pricing_source='upstream'` 的行金额不变并计入 `skipped_upstream_count`；重算把行上记录的
  `input_characters` / `prompt_audio_tokens` / `completion_audio_tokens` / `input_audio_seconds` 与模型家族
  一并传入计价输入，使音频计价行按音频公式重算。
- 重算沿用行上记录的 `pricing_period`；若 `peak_hours` 变化且原 `pricing_period` 非空，
  按新调度与**当前** `billing_calendar` 在该行 `created_at` 重新判定峰谷并写回；原
  `pricing_period` 为 `""`（关闭峰谷计价）时保持 `""`。
- 平台金额按行上记录的 `fx_rate_micros` 折算（`0` 保持 `0`；同币种 `1e6` 等价于不折算）。
- 若用量的 outbox 投影尚未执行（`usage_outbox.status` 为 `pending` 或 `dead`），同一
  事务会把新成本与时段改写进 outbox payload，并跳过日聚合与派生日表差额；后续 worker
  按修正后的金额投影一次。对已投影（`done`）或无 outbox 行的历史用量，日聚合按每条
  重算行的新旧差额增量更新已有 `daily_usage_summaries` 行（仅 `count_toward_quota=true`
  且 `total_tokens > 0` 的行；不新增聚合行）；同一平台金额差额也会增量更新已有五张派生
  日报表 `daily_usage_models`、`daily_usage_keys`、`daily_usage_users`、
  `daily_usage_groups`、`daily_usage_agents` 的行（缺失的历史派生行跳过，不补插）。
- 写入 `ai_model_price_corrections` 审计行：规范化前后快照 JSON、`affected_usage_count`、
  `skipped_upstream_count`、`corrected_at`；审计只追加，不随价目/模型删除而删除。
- 纠错事务提交后，handler 先失效该模型缓存，再在独立事务中执行提交后重同步：重新读取
  修正后的快照并再次扫描自算行（兜住纠错事务期间并发落库的行），按记录的
  `pricing_period` 重算（`peak_hours` 变化时重判峰谷），仅更新金额或时段实际变化的行，
  并按同一规则处理未投影 outbox 与已投影日聚合（不写审计行）；`resynced_usage_count`
  给出该轮更新的行数。
  重同步失败只记服务端警告，因纠错已提交仍返回 `200`；提交后的快照/用量条数回读失败同样
  记警告并以请求值兜底构造响应，不返回 `500`。
- 无任何用量引用该快照时仍可纠错，计数为 `0`。

`rate_micros` 的含义是「1 单位 `from_currency` = `rate_micros/1e6` 单位 `to_currency`」
（FX 报价惯例，折算直接相乘），取值 `1` 到 `1000000000`：这是**汇率比率**，仍以微元
计并保持 JSON 数字，不变更为 `rate_nanos`。

每个写操作成功后都会失效数据面进程内的对应缓存，下一个请求就能看到新价目、新日历或新
汇率——无需重启。

**创建示例**（`POST /admin/provider-models/1/prices`）：

```json
{
  "currency": "CNY",
  "effective_at": "2026-12-16T00:00:00Z",
  "peak_hours": "{}",
  "base": {
    "input_nanos": "75000000",
    "output_nanos": "300000000",
    "cache_read_nanos": "15000000",
    "cache_write_nanos": "93750000"
  },
  "rates": [
    {"component": "input", "period": "peak", "context_min_tokens": 0, "amount_nanos": "150000000"},
    {"component": "output", "period": "offpeak", "context_min_tokens": 128000, "amount_nanos": "600000000"}
  ]
}
```

`201` 响应（其中 `id` 与 `created_at` 为示例值）：

```json
{
  "id": 7,
  "provider_model_id": 1,
  "currency": "CNY",
  "effective_at": "2026-12-16T00:00:00Z",
  "peak_hours": "{}",
  "base": {
    "input_nanos": "75000000",
    "output_nanos": "300000000",
    "cache_read_nanos": "15000000",
    "cache_write_nanos": "93750000"
  },
  "rates": [
    {"id": 11, "component": "input", "period": "peak", "context_min_tokens": 0, "amount_nanos": "150000000"},
    {"id": 12, "component": "output", "period": "offpeak", "context_min_tokens": 128000, "amount_nanos": "600000000"}
  ],
  "usage_count": 0,
  "created_at": "2026-12-16T01:02:03Z"
}
```

**纠错示例**（`POST /admin/model-prices/7/correct`，全部三个可变字段必填）：

```json
{
  "peak_hours": "{}",
  "base": {
    "input_nanos": "75000000",
    "output_nanos": "200000000",
    "cache_read_nanos": "15000000",
    "cache_write_nanos": "93750000"
  },
  "rates": []
}
```

`200` 响应：

```json
{
  "price": {
    "id": 7,
    "provider_model_id": 1,
    "currency": "CNY",
    "effective_at": "2026-12-16T00:00:00Z",
    "peak_hours": "{}",
    "base": {
      "input_nanos": "75000000",
      "output_nanos": "200000000",
      "cache_read_nanos": "15000000",
      "cache_write_nanos": "93750000"
    },
    "rates": [],
    "usage_count": 12,
    "created_at": "2026-12-16T01:02:03Z"
  },
  "affected_usage_count": 10,
  "skipped_upstream_count": 2,
  "resynced_usage_count": 0
}
```

```bash
# 上游按美元计价、平台按人民币结算时，配一条汇率（rate_micros 仍为微元比率）
curl -X POST http://127.0.0.1:8080/admin/currency-rates \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"from_currency": "USD", "to_currency": "CNY", "effective_at": "2026-11-01T00:00:00Z", "rate_micros": 7100000}'
```

#### 按金额限额的配额规则

每条规则带可选的 `unit`，但站点级 `settings.quota_unit`（§3.7）决定所有规则必须使用的单位：
提交与当前单位不一致的规则返回 400（错误前缀为被校验的字段名，如
`token_quota_rules: rule unit "cost" does not match quota_unit "token"`），不改写限额。
逐条规则的 `unit` 语义：

| `unit` | 窗口用量与 `limit` 的比较 |
|--------|---------------------------|
| `""` / `"token"`（缺省） | `SUM(total_tokens)` —— 存量规则行为完全不变。 |
| `"cost"` | `SUM(cost_platform_nanos)` 与 `limit × 1_000_000_000` 比较；`limit` 是结算币种的**整单位**金额，上限 `9,223,372,036`（`MaxCostLimit`；超过返回 `400 cost limit must be <= 9223372036`）。 |

其余取值写入时被拒绝。写入时按全局单位规范化：`quota_unit=token` 时 `unit=token`（含空串）
会被规范化掉，故存量规则文本逐字节不变；`quota_unit=cost` 时每条规则必须显式携带
`"unit":"cost"` 并原样保存。逐条规则的视图里怎么体现见 `/api/user/quota`（§4.2）。
`/api/user/quota` 的 `used` 是
十进制字符串；cost 规则下为平台结算币种纳元。配额拒绝触发的 `quota.exceeded` webhook 中，
`used` 同样在 cost 规则下为纳元、token 规则下为 token 数（`limit` 仍为规则配置值）。

#### 配额拒绝带 `unit` 与 `currency`

配额拒绝的文案与状态码不变（仍为 `… token quota exceeded`、`-quota-exceeded-status`
默认 `429`、带 `Retry-After`），但错误体现在会标出计量口径：

```json
{
  "error": {
    "message": "User token quota exceeded",
    "type": "error",
    "code": 429,
    "unit": "cost",
    "currency": "CNY"
  }
}
```

`unit` 恒出现（`token` 或 `cost`；没写 `unit` 的规则报 `token`）。`currency` 只在金额
规则下出现，为平台结算币种。`/v1/messages` 仍是 Anthropic 信封，不带这两个键。

### 3.11 服务模型（下游模型名与路由）

> **软删除**：本节资源的删除接口均为逻辑删除——行保留在库中（`deleted_at` 记删除时间），不是物理删除，可由运维恢复。

**服务模型**是客户端作为 `model` 发送的公开稳定模型名；它是 `model_type='down'` 的 `ai_model`
行（上游行是 `model_type='up'`，§3.1）。两者共用一张 `ai_model` 表，但保留两条资源路径——
`/admin/service-models` 按 `model_type='down'` 过滤。服务模型承载路由配置
（一种策略加它的私有 JSON 配置），以及通过**关联边**（`ai_model_targets`）挂上来的候选上游。
没有单独的路由规则表，也没有 `auto` 伪模型：每个请求都指名一个服务模型，每个服务模型与它的
路由配置 1:1。候选边可以指向 `up` 行或另一条 `down` 行（递归路由，见 §2）。

**配置建议：一个服务模型仍以同一协议族候选为主**（chat / embedding / rerank / decisions / image / custom-passthrough）。
允许挂 `down` 行：入口按协议族过滤候选（生图入口只保留可达的 image 族叶子候选），递归下钻后由
叶子 `up` 行决定协议族；`mode` 按递归后的可见叶子协议族推导，优先级 image > embedding > rerank >
decisions > realtime > speech > transcription > passthrough > chat（含 `passthrough` 叶子候选的服务模型 `mode` 为 `passthrough`）。
候选含 `custom-passthrough` 的服务模型不参与对话/嵌入等常规入口，`/v1/models` 及其别名**不列出**它，
只通过数据面 `/custom/{服务模型 name_key 或别名}` 前缀镜像入口访问（见 §2「自定义 API 透传」）；
管理面不做强制校验。

**服务模型对象**

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `kind` | string | 只读。本资源恒为 `"down"`（上游模型响应返回 `"up"`）。 |
| `protocol_type` | string | `down` 行恒为空串（协议值只出现在 `up` 行）。 |
| `mode` | string | 只读模型类型，由沿候选边递归收集到的叶子 `up` 行协议族派生，优先级 image > embedding > rerank > decisions > realtime > speech > transcription > passthrough > chat（不过滤 disabled）；取值与口径同 `GET /v1/models` 的 `mode` 并额外可能为 `passthrough`（`/v1/models` 不列出 `custom-passthrough` 服务模型，故其不含 `passthrough`）。**仅 `GET /admin/service-models` 列表响应返回**，单资源响应省略。 |
| `protocols` | string[] | 只读：叶子 `up` 候选协议去重后的升序集合（如 `["openai-completions"]`）；无候选为空数组。**仅 `GET /admin/service-models` 列表响应返回**，单资源响应省略。 |
| `reviewer_compatible` | boolean | 只读：`protocols` 包含 `openai-completions` 时为 `true`（管理助手审查模型协议白名单口径）。**仅 `GET /admin/service-models` 列表响应返回**，单资源响应省略。 |
| `name` | string | 公开名；回显给客户端。`name_key` 由它派生。 |
| `name_key` | string | 只读归一化匹配键（`name` 小写、去空白、`/` `:` → `-`），全局唯一。数据面先按它精确匹配，未命中再按归一化别名匹配（见下文「全局别名」）。 |
| `display_name` / `description` | string | 可选。 |
| `aliases` | string[] | 全局别名（`down` 行专用，库内为 JSON 字符串数组）；未配置时返回空数组。解析与校验见下文「全局别名」。 |
| `enabled` | bool | 停用的服务模型解析为 `unknown model`。 |
| `routing_strategy` | string | 已注册策略名：`decision`、`llm`、`keyword`、`simple-shuffle`、`least-busy`、`latency-based`、`usage-based` 或 `cost-based`。 |
| `routing_strategy_args` | string | 策略私有配置 JSON 字符串。写入时由策略解析、校验并规范化；未知字段会被拒绝。各策略接受的字段见下文「策略」。 |
| `classification_frequency` | string | 同一会话内策略的判定频率：`every_request`（默认）、`per_message` 或 `per_session`，见下文「路由决策频率」。空值/未知值按 `every_request`。 |
| `context_window` / `max_output_tokens` / `supports_image` / `effort_levels` | int / int / bool / string[] | 能力声明，仅由 `/v1/models` 展示，不参与强制。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

**全局别名。** `aliases` 是该下游模型的全局备用可调用名。数据面解析请求 `model` 时先按规范名
`name_key` 精确匹配，未命中再按同一归一化口径（小写、trim、`/` `:` → `-`）匹配某条未软删下游模型的
别名；命中后与直接使用规范名完全等价：路由候选、密钥绑定与密钥级模型限流、配额按规范名
`name` 生效，用量/计费也按规范名 `name` 记账，响应体 `model` 回写规范名；请求日志 `model`
记录客户端发送的原始名字（别名或规范名），故 `GET /admin/request-logs?model=<规范名>` 无法命中别名请求。
停用的模型命中别名仍按 `unknown model` 处理。
规范名与别名共用命名空间：空别名、超过 191 rune、归一化后重复，或与任何未软删下游模型
（含停用模型）的规范名/别名冲突，均返回 `400`（英文错误文案）；`POST` / `PUT` / 导入同口径，
`PUT` 省略 `aliases` 表示不变，`[]` 清空。`GET /v1/models` 除规范名外，为对密钥可见且已启用的模型
把每个别名作为独立条目下发（`id` 为别名，能力字段与 `mode` 同规范名条目）。别名不作为引用键：
导入关联边、密钥级模型限流映射仍按规范名 `name` 引用下游模型。

**关联边对象**

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `service_model_id` | integer | 所属服务模型（`ai_model_targets.router_id`；必须是 `down` 行）。 |
| `provider_model_id` | integer | 目标 `ai_model.id`（`ai_model_targets.upstream_id`）；可以是 `up` 行或另一条 `down` 行（递归路由）；不能等于本条边所属服务模型自身的 id（`400 upstream model cannot be the router itself`）。 |
| `priority` | integer | 排序提示；多个边可同优先级。 |
| `tier` | string | 可选层级标签，去首尾空白且最多 64 个字符（`400 tier must not exceed 64 characters`）；空串表示未标注层级。所属服务模型的 `routing_strategy_args` 配置了 `tiers`（`decision` 策略）时，每条启用边都必须标注已定义的层级 `id`（否则保存返回 `400 invalid config: tier of target <边 id> (provider_model_id <upstream id>, tier <tier label>) is not defined`），且非 0 的 `default_model_id` 必须等于某条边的 `provider_model_id`（否则返回 `400 invalid config: default_model_id must be a target of this route`）。禁用边不参与层级校验。 |
| `enabled` | bool | 边级开关。 |
| `auto_created` | bool | 只读。由自动创建流程产生/维护的边为 `true`；手工创建的边与 `keyword` 路由由规则派生的边为 `false`（按手工边保护）。创建/更新请求体不接受该字段（未知 JSON 字段会被忽略）。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

关联边唯一约束为 `(service_model_id, provider_model_id)`（落在 `ai_model_targets(router_id, upstream_id, deleted_at)` 上，
软删除行不参与）：同一上游不能对同一下游名重复。
关联边**没有 weight 字段**；路由权重只存在于所属服务模型的 `routing_strategy_args`
（见下文 `simple-shuffle`）。
创建/更新请求中的旧版 `scope` / `scope_id` 字段会被忽略；响应也不再返回这两个字段。

自动创建的服务模型内部归属键 `auto_key` **不对外暴露**；它在接口响应中与普通服务模型无差别。

**路由**

| 路由 | 说明 |
|------|------|
| `GET /admin/service-models` | 列出服务模型：`{"service_models": [...]}`。 |
| `POST /admin/service-models` | 新建：`{"name", "display_name", "description", "enabled", "routing_strategy", "routing_strategy_args", "classification_frequency", "context_window", "max_output_tokens", "supports_image", "effort_levels", "aliases"}` → `201`。`aliases` 可选（`string[]`，缺省为空数组）；`enabled` 缺省为 `true`，`classification_frequency` 缺省为 `every_request`。`name_key` 重复 → `409 a service model with the same name already exists`；别名非法或冲突 → `400`（见上文「全局别名」）。`keyword` 策略保存时按规则派生候选边（见下文「派生候选边」）。 |
| `GET /admin/service-models/{id}` | 读取单个服务模型。 |
| `PUT /admin/service-models/{id}` | 局部更新；未出现字段不变。`aliases` 省略不变、`[]` 清空，非法或冲突返回 `400`（见上文「全局别名」）。策略配置重新校验，规范化结果写回；派生策略（`keyword`）保存时重算并替换候选边（见下文「派生候选边」）。 |
| `DELETE /admin/service-models/{id}` | 删除：`204`。同一事务内清掉它的关联边、密钥绑定与 `guardrail_bindings.scope=model` 绑定。 |
| `GET /admin/service-models/strategies` | 可用策略及其配置字段：`{"strategies": [...]}`。数据面未装配时返回 `503`。 |
| `POST /admin/service-models/{id}/preview` | 用一个真实密钥跑一次该服务模型的策略判断，不发出转发请求：`{"api_key_id", "request": {...}}` → `{"service_model_id", "strategy", "provider_model_id", "model_id", "model_name", "cause", "detail"}`。`cause` 为 `single_candidate` / `llm_classifier` / `tier_fallback` / `default_model` / `llm_route` / `keyword_match` / `keyword_no_match` / `non-chat request` / `simple_shuffle` / `least_busy` / `latency_based` / `usage_based` / `cost_based` / `first_candidate` / `custom_priority` 之一（`custom_priority`：`custom-passthrough` 服务模型不跑策略，按 `(priority, upstream_id)` 返回首个 custom 叶子候选；请求体仍需 `api_key_id`，但 `request` 可省略；`first_candidate`：策略未给出可用结论时按 `(priority, upstream_id)` 取首个候选；`llm_classifier`：`decision` 判定命中某个层级并在该层级池中选出候选；`tier_fallback`：`decision` 判定命中未知层级或该层级池为空，改用回退层级池；`default_model`：`decision` 判定调用失败或回退层级池也为空，改用配置的默认模型；`detail.tier` 在 `llm_classifier` 与 `tier_fallback` 时给出所选层级 `id`（`default_model` 不带该字段）；`llm_route`：`llm` 策略的 chat 模型选出了候选；`keyword_match`：`keyword` 策略命中规则，`detail.keyword` 为规则原始大小写关键字；`keyword_no_match`：`keyword` 策略无命中，回退候选序首个；`non-chat request`：非 chat 且无 `LatestAsk` 的请求（如嵌入/生图/重排），`decision` / `llm` 策略跳过判定模型、直接返回首个已定价候选，`keyword` 走无命中路径）。`decision` / `llm` 策略会真实调用对应判定模型（`decision` 调决策模型，`llm` 调配置的 chat 模型）。注意：Responses 入口（原生 `instructions` + `input`，无 `messages` 但 `LatestAsk` 非空）不再因无 messages 被跳过，`decision` / `llm` / `keyword` 都按最新人类输入正常判定。 |
| `GET /admin/service-models/{id}/targets` | 列出关联边：`{"targets": [...]}`。 |
| `POST /admin/service-models/{id}/targets` | 新建关联边：`{"provider_model_id", "priority", "tier", "enabled"}` → `201`。`provider_model_id` 可以是 `up` 行或另一条 `down` 行（`ai_model.id`），但不能等于 `{id}` 自身（`400 upstream model cannot be the router itself`）。`tier` 去首尾空白且最多 64 个字符。重复 → `409 this upstream model is already a target`；`provider_model_id` 不存在 → `400 upstream model N not found`。此接口不校验 `tier` 是否在已定义层级内，该检查在保存所属服务模型时执行。旧请求中的 `scope` / `scope_id` 字段被忽略。 |
| `PUT /admin/service-models/{id}/targets/{target_id}` | 局部更新属于服务模型 `{id}` 的边；属于别的服务模型的边返回 `404 target not found`；把 `provider_model_id` 改成自身同样返回 `400 upstream model cannot be the router itself`。`tier` 去首尾空白且最多 64 个字符，空串表示清除标注；已定义层级校验在保存所属服务模型时执行。 |
| `DELETE /admin/service-models/{id}/targets/{target_id}` | 删除关联边：`204`。若 `{id}` 是自动创建的服务模型（`auto_key` 非空）且删边后候选边归零、没有其他路由以其为候选目标，则在同一事务内级联删除该自动服务模型及其附属数据。 |

**策略是可插拔的。** `GET /admin/service-models/strategies` 下发每种策略的配置字段，
客户端据此渲染表单，不需要硬编码任何策略。字段含 `key`、`type`
（`string` | `int` | `bool` | `enum` | `model` | `json` | `keyword_rules`）、`title`、`description`、
`default`、`enum`、`min`、`max`、`required` 与 `model_mode`（仅 `type=model` 的字段有意义，取值
`chat` / `decisions`）。策略级含 `name`、`category`（`simple` 简单路由 / `auto` 自动路由）、`title`、
`description` 与 `fields`；`keyword_rules` 是「关键字 → 候选」规则数组字段（见下文 `keyword`）。
策略级另含 `candidate_source`：`manual`（默认，字段可省略）表示候选边由人工维护，`derived` 表示
候选集由策略配置派生（当前仅 `keyword`，见下文「派生候选边」）。

**校验。** 管理面做结构性校验——名称必填、策略必填且已注册（`400 unknown routing strategy: <名>`）、
`classification_frequency` 为 `every_request` / `per_message` / `per_session` 之一
（`400 classification_frequency must be one of every_request, per_message, per_session`）、
能力取值非负，以及 `aliases` 的合法性与命名空间冲突（见上文「全局别名」）——再加上策略自身的校验器
（必填、未知与越界字段）；两者都在写库前执行，
因此配错的服务模型是 `400`，而不是运行期意外。`routing_strategy_args` 由策略在写入时规范化。
`decision` 配置还会交叉校验该服务模型的关联边：每条启用边都必须标注已定义层级 `id`，且非 0 的
`default_model_id` 必须匹配某条边的上游 ID（见上文「关联边对象」）；导入路径执行同一套校验。

**派生候选边。** 部分策略的候选集由策略配置直接派生，而不是由候选边接口维护。当前仅
`keyword`：保存（`POST /admin/service-models` / `PUT /admin/service-models/{id}`）时按 `rules` 中
`provider_model_id` 的首次出现顺序去重，写入该路由的候选边（`priority` 为 0 起始的首次出现下标、
`enabled=true`、`tier` 为空、`auto_created=false`），并替换原有候选边（不再出现在规则中的旧边被删除）。
规则中的目标必须存在（软删除视为不存在）且不能等于路由自身，否则保存返回 `400`
（`invalid config: rule target upstream model <id> not found` /
`invalid config: rule target cannot be the router itself`）。把策略从 `keyword` 切到其它策略不会删除
已派生的候选边，它们此后作为普通候选边保留。`POST /admin/import` 新建的 `keyword` 路由同样按规则
派生候选边；显式为 `keyword` 路由列出的 `targets` 条目会被跳过（`details` 记 `skipped`，
`message` 为 `candidate targets are derived from keyword rules`）。

**路由决策频率。** `classification_frequency` 决定同一会话内路由策略多久跑一次。会话与轮次
判定复用与用量记账同源的每请求结果（见上文「会话识别规则」与轮次接口）：会话标识由
`settings.session_identify_rules`（默认种子：全局 `X-Aigate-Session-Id` / `X-Conversation-Id`、
各客户端会话头，随后通用头兜底 `X-Session-Id`、`Session-Id`、`Session_id`、
`X-Client-Request-Id`、`X-Session-Affinity`、`X-Opencode-Session`）与文档化的请求体兜底
（Claude metadata `session_id`、Codex 元数据或 `prompt_cache_key`）解析；`per_message` 的轮次键
取 `X-Conversation-Request-ID`、客户端轮次 ID（如 Codex `turn_id`）或计入用户消息序列推断
（与 `/admin/usage/turns` 的 `inferred` 分组一致：工具续跑保持同一轮，新增真人提问开启新轮）。
`every_request` 每次请求都跑策略；`per_session` 每个显式会话只跑一次，后续请求复用缓存的候选
（只有派生会话标识的请求按 `every_request` 处理）；`per_message` 在同一轮次内复用缓存，新一轮
重判并覆盖缓存（没有轮次归属的单条请求——辅助请求、有状态 Responses 续接、非 chat 入口或没有
计入用户消息的请求——按 `every_request` 处理）。复用的候选必须仍在当前候选集内，且对运行态策略
（`least-busy`、`latency-based`、`usage-based`、`cost-based`、`simple-shuffle`）必须不在冷却中、
并通过与策略路径同一口径的上游 RPM/TPM 限额预过滤，否则重新跑策略并刷新缓存。
决策缓存是进程内的；配置 `-redis-url` 时使用共享 Redis，空闲 TTL 一小时；读写一律 fail-open。
只有数据面读取缓存：命中时日志记 `cause = cache_replay`。预览接口
（`POST /admin/service-models/{id}/preview`）总是跑策略、不读缓存。

**策略。** 内置八种策略（按 `category` 分为简单路由 `simple` 与自动路由 `auto`；策略目录
`GET /admin/service-models/strategies` 原样下发 `category`）。简单路由：
`simple-shuffle`、`least-busy`、`latency-based`、`usage-based`、`cost-based`；自动路由：
`decision`、`llm`、`keyword`。策略名与 `routing_strategy_args` 字段名是 AIGate 自己的命名；
选择语义沿用常见路由策略，配置自成体系：没有 `ttl` / `ttft_percentile` 参数，
`priority` 只是排序提示，权重也不设置在关联边上——权重只存在于路由实例的
`routing_strategy_args`。所有策略都会拒绝未知字段（`400`），并在写入时规范化配置。

- `decision`：用一个决策协议模型判断请求所属层级，再在该层级的模型池内选出最便宜的候选。配置项：
  `decision_model_id`（必填，`ai_model.id`，可为启用的、`protocol_types` 含决策协议
  ——`openai-decisions` 或 `systemone`——的 `up` 行，或启用的 `down` 服务模型；`down` 行运行时
  按其自身的路由策略递归解析到决策协议族的叶子 `up` 行，沿用既有的环与深度守卫；解析不需要
  用户密钥（不执行用户/密钥准入限流、不读写路由决策缓存），判定调用本身照常记账且
  `count_toward_quota = 0`，`timeout_ms` 覆盖整个解析加协议调用；停用的 `up`/`down` 行报
  `decision model is disabled`，启用的 `up` 行协议族不含决策协议时决策调用报
  `decision model is not a decision-protocol model`；`down` 行解析失败则原样透传内层解析错误
  （例如 `no available upstream model for this model`、内层策略不可用或凭据缺失），不存在的 ID
  返回 NotFound 错误。它是一个站点级 ID，本身不进候选集）、`tiers`（必填，1–32 项
  `{"id","name","description"}`，按从简单到困难排序：`id`、`name` 去首尾空白后非空且不超过
  64 个字符，`id` 与 `name` 均忽略大小写唯一，`description` 去首尾空白后不超过 500 个字符且为空时省略）、
  `fallback_tier`（必填，必须是已定义层级的 `id`）、`default_model_id`（可选，`0` 或省略表示未设置，
  非 0 时必须匹配该服务模型某条关联边的 `provider_model_id`）、`max_chars`（默认 `8000`）、
  `timeout_ms`（默认 `2000`，覆盖整个判定调用（含 `down` 判定模型的递归解析））、
  `cooldown_seconds`（默认 `30`）。已下线的
  `max_candidates` 字段按未知字段拒绝（`400 invalid config: unknown field "max_candidates"`），
  缺少 `tiers` / `fallback_tier` 会校验失败（`invalid config: tiers is required` /
  `fallback_tier is required`）。选择顺序：候选仅一个时返回 `single_candidate`；
  非 chat 请求跳过判定模型、返回首个已定价候选（`non-chat request`）；
  其余情况判定模型收到每个层级一个选项
  （`value` 为层级 `id`，描述为 `name`，有 `description` 时为 `name — description`），
  回答去首尾空白后忽略大小写地先按 `id`、再按 `name` 匹配层级。匹配层级池非空时在其中选最便宜候选，
  `cause = llm_classifier`、`detail.tier = <层级 id>`；回答未知或该层级池为空时改用
  `fallback_tier` 的池，`cause = tier_fallback`、`detail.tier = <回退层级 id>`，回退路径不调用额外模型。
  判定调用失败（含空回答）或回退层级池也为空时，若配置了 `default_model_id` 且它仍在当前候选中，
  以 `cause = default_model` 选中它；否则策略报错并按 `(priority, upstream_id)` 取首个候选
  （`cause = first_candidate`）。
  Responses 入口（原生 `instructions` + `input`，无 `messages` 但 `LatestAsk` 非空）不再按非
  chat 跳过：按 chat 处理、调用决策模型，题面用 `SystemPrompt + "\n\n" + LatestAsk`；嵌入/生图/
  重排入口仍为 `non-chat request`。
- `llm`：用一个配置的上游 chat 模型，在当前候选里直接选一个目标候选；题面以 chat 消息发送、
  要求返回 JSON `{"choice":"<候选键>"}`，判定调用真实记账但不占用户配额。配置项：
  `llm_model_id`（必填，`ai_model.id`，可为启用的、`protocol_types` 含 chat 协议（`openai-completions` / `anthropic-messages` / `openai-responses`）的 `up` 行，
  或启用的 `down` 服务模型；`down` 行运行时按其自身路由策略递归解析到 chat 协议族的叶子
  `up` 行，沿用既有的环与深度守卫；解析不需要用户密钥（不执行用户/密钥准入限流、不读写路由
  决策缓存），判定调用本身照常记账且 `count_toward_quota = 0`，`timeout_ms` 覆盖整个解析加协议
  调用；停用的 `up`/`down` 行报 `routing chat model is disabled`，启用的 `up` 行协议族不含 chat
  协议时判定调用报 `routing model is not a chat-protocol model`；`down` 行解析失败则原样透传内层
  解析错误（例如 `no available upstream model for this model`、内层策略不可用或凭据缺失），不存在的
  ID 返回 NotFound 错误）、`max_candidates`（候选超过此数按价格升序
  截断，默认 8）、`max_chars`（发给判定模型的对话文本上限，按 rune 截断，默认 8000）、`timeout_ms`
  （整个判定调用（含 `down` 判定模型的递归解析）的硬超时，默认 3000）、`cooldown_seconds`（判定失败后的熔断冷却时长，默认 30）。
  行为：候选仅一个返回 `single_candidate`；无可判定文本（`LatestAsk` 为空，即嵌入/生图/重排入口）
  返回首个已定价候选、`cause = non-chat request`；判定成功返回 `llm_route`；判定失败、超时或
  非法回答时回退按 `(priority, upstream_id)` 的首个候选、`cause = first_candidate`。`llm` 预览会
  真实调用配置的 chat 模型；Responses 入口可用（按最新人类输入判定）。
- `keyword`：按「关键字 → 候选」规则匹配最新人类输入（`LatestAsk`），纯本地计算、不调用模型。
  配置项：`rules` 必填、至少一条规则；每条形如
  `{"keywords":["python","代码"],"provider_model_id":12}`，`keywords` 至少一个非空字符串，
  `provider_model_id` 为候选目标 `ai_model.id`（可指 `up` 或 `down` 行），该策略的候选边由规则派生
  （见上文「派生候选边」）；关键字去首尾空白、
  丢弃空串、大小写不敏感去重（保留首见大小写）。匹配大小写不敏感：关键字含空白或含任何
  非 ASCII 字符时按子串匹配（覆盖中文、日文、韩文、俄文等），否则（纯 ASCII 且无空白）按
  Unicode 词边界匹配（避免 `api` 命中 `capital`、`error` 命中 `terrorism`；词字符按 Unicode
  字母/数字/下划线判定；首/尾为词字符的一侧才要求边界，`c++`、`.net` 等标点起止关键字也能
  匹配）。多条规则命中不同候选时，按候选顺序取首个有规则命中的候选；候选顺序为
  `(priority, upstream_id)`。管理面保存的 keyword 路由中，`priority` 为目标在规则里首次出现的
  0 起始下标（因此规则中越早出现的目标越优先）；遗留/手工边保留其手工 `priority`，同 priority
  时按 `upstream_id` 排序；命中的候选不在当前候选集时忽略该规则。候选仅一个返回 `single_candidate`；
  命中返回 `keyword_match`，`Detail = {"keyword": <规则里配置的原始大小写关键字>}`；无命中
  （或 `LatestAsk` 为空）返回候选序首个、`cause = keyword_no_match`（正常结果，不报错、不打
  warning）。
- `simple-shuffle`：按配置在本路由实例上的权重对候选加权随机。配置项：`weights`（JSON 对象，
  键为规范的十进制正整数 `provider_model_id` 字符串——如 `"12"`，不接受 `"0"`、`"+1"`、
  `"01"` 或带空白——值为 1..10000 的整数）与 `default_weight`（1..10000 的整数，默认 `1`，
  `weights` 未列出的候选使用它）。空输入会被接受并规范化为
  `{"weights":{},"default_weight":1}`。权重键引用候选的 `ai_model` ID（上游行，或递归路由时
  的 `down` 行）。自动创建的路由实例默认使用本策略。`cause`：`simple_shuffle`。
- `least-busy`：取在途请求数最少的候选，并列随机。配置只能是 `{}`。`cause`：`least_busy`。
- `latency-based`：在平均延迟处于最低均值 `buffer_percent`% 范围内的候选里随机选择；
  流式取 TTFT、非流式取总延迟，对应序列为空回退另一序列，仍无样本按 `0` ms（新候选预热语义）。
  配置项：`max_samples`（1..50 的整数，默认 `10`，每次取最近 N 个样本平均）与
  `buffer_percent`（0..100 的整数，默认 `0`）。`cause`：`latency_based`。
- `usage-based`：取当前 1 分钟窗口 TPM 用量最低的候选（与上游限流使用同一计数器），
  并列随机。配置只能是 `{}`。`cause`：`usage_based`。
- `cost-based`：取当前生效价目最低的候选；无价目的候选排在有价目候选之后，同价保持候选顺序。
  配置只能是 `{}`。`cause`：`cost_based`。

除 `decision`、`llm`、`keyword` 外，这些策略会先过滤掉已达到上游 `rpm_limit` / `tpm_limit` 的候选（与产生
`429` 的是同一份 1 分钟计数器）；`cost-based` 仅在候选多于一个时做此过滤。TPM 判定与强制使用
同一预留量：输入估算 + 输出预留（取请求中
首个为正的 `max_tokens` / `max_completion_tokens` / `max_output_tokens`，否则 1024），并以密钥
整体、密钥 × 下游模型限流行与全部候选上游的最小正 TPM 上限封顶（至少 1）。`decision`、`llm`、
`keyword` 与 `cost-based` 在候选集恰好只有一个候选时、在任何上游限额过滤之前直接短路为 `single_candidate`
（因此唯一的候选即使已超限也会被返回；`cost-based` 在初始候选多于一个时，即使过滤后只剩一个
有效候选也仍返回 `cost_based`）。`simple-shuffle`、`least-busy`、`latency-based`、`usage-based`
这四个过滤策略先做上游限额过滤，仅在过滤后恰好只剩一个有效候选时返回 `single_candidate`；
唯一候选若已超上游限额会被过滤掉并回退到 `first_candidate`。策略无法给出可用结论时（包括所有
候选都超上游限额、决策模型失败等），网关按 `(priority, upstream_id)` 排序回退到首个候选，
`cause` 为 `first_candidate`。

**运行态指标与冷却。** 运行态感知策略还会读取每个上游的在途尝试数、最近的 TTFT/总延迟样本与健康
冷却，并与上面同一份当前窗口上游 RPM/TPM 用量合并。上游 RPM/TPM 桶在每次尝试上都计数，即使其
上限为 `0`（`0` 只关闭拒绝，不关闭计数），因此 `usage-based` 与限额预过滤能看到真实用量。每次
尝试以 10 分钟租约增加在途数；每个模型最多保留最近 50 条 TTFT 与总延迟样本（保留 1 小时，每次
写入刷新）；延迟样本只在成功尝试上记录。可用性失败——连接/传输错误、可重试 5xx 响应、流式已
开始后中断——计入失败；非可重试 4xx、429 与客户端取消记中性。60 秒窗口内累计 3 次失败会为该
上游打开 30 秒冷却；一次成功会清除失败计数与冷却。策略运行前会统一剔除处于冷却的候选；若全部
候选都在冷却，则保留全部候选（fail-open）。配置 `-redis-url` 后，在途、延迟与健康状态经 Redis
在副本间共享（key 前缀 `aigate:route:`），与限流共用同一 client；指标读写有超时上限（快照
200 ms、结束 500 ms），任何 Redis 命令错误均 fail-open（返回空/零值指标，绝不让请求失败）并触发
5 秒命令冷却。`-redis-url` 为空时，在途、延迟、健康与限流计数均只在单实例内生效。

**自动创建的服务模型。** 为了让每个已配置的上游模型都能立即以公开名调用，网关为每个
`(provider, model_id)` 模型组维护一个自动创建的路由实例。归属记录在内部 `auto_key`
（`sha256(provider + "\x00" + model_id)` 的十六进制）中，不对外暴露；手工创建的服务模型没有
`auto_key`，也不会被该流程认领。

- **触发入口。** 创建上游模型（`POST /admin/provider-models`）、创建模型组、新增模型组变体、
  导入上游模型（在显式 `service_models` / `targets` 导入分节之后），以及启动时的一次性回填。
- **默认名。** `<provider>/<model_id>`，按普通服务模型规则归一化出 `name_key`。若名字或归一化后的
  `name_key` 超过 191 个 rune，则截断并追加 `-` 加 `auto_key` 前 12 位十六进制作为后缀。
- **默认值。** `display_name` = `<provider>/<model_name>`（上游 `model_name` 为空则用 `model_id`，超过 191 rune 则截断）、`enabled=true`、
  `routing_strategy=simple-shuffle`、`routing_strategy_args="{}"`；能力字段
  （`context_window`、`max_output_tokens`、`supports_image`、`effort_levels`）复制自上游模型。
  组内变体挂为 `priority=0` / `enabled=true` /
  `auto_created=true` 的关联边。
- **手工实例优先。** 若算出的 `name_key` 已被手工服务模型（或另一实例）占用，ensure 步骤
  **不会**接管、改名、修改或往它下面挂边：直接跳过并记录 warning。上游模型/模型组/变体的写
  接口仍然成功；导入时记一条 `skipped` 明细，`message` 为
  `auto service model skipped: name key already taken`。
- **非破坏性维护。** 自动实例存在后，ensure 只补挂缺失的 `auto_created` 关联边，绝不覆盖管理员
  改过的名称、策略、策略参数、能力或 `enabled`，也不会在手工边已占用同一
  `(service_model_id, provider_model_id)` 组合时重复建边。
- **生命周期。** 通过单行 `PUT /admin/provider-models/{id}` 重命名上游 `provider` / `model_id`
  （模型组更新禁止改这两个字段）时，自动归属按如下规则更新：旧身份仍有其他行时，**不**移动旧
  实例的 `auto_key`，先删除被重命名行的 `auto_created` 关联边，再 ensure 目的地模型组（新身份
  的全部行），使该行挂到目的地自动实例（不存在则创建，名称冲突按既有跳过规则处理）；旧组保留
  其自动实例与剩余行。被重命名行是旧身份最后一行且旧自动实例存在时，把旧实例的 `auto_key` 迁
  到新身份（保留实例、名称与已有边），再 ensure 目的地组以给既有目的地行补挂自动边。若新
  `auto_key` 已被其他自动实例占用，则不覆盖：删除该行的 `auto_created` 关联边，由目的地实例
  接管该行，旧实例保留（成为孤儿）并记录 warning。若旧身份没有自动实例，则只 ensure 目的地组。
  重命名不会修改手工边、实例名、策略、策略参数与能力声明；除上述情形删除被重命名行的
  `auto_created` 边外，不把自动边从一个服务模型搬到另一个服务模型。删除上游模型、变体行或模型
  组时，先清理其 `auto_created=true` 关联边；仍有手工边时返回 `409` 且该上游的自动服务模型保留；
  否则（无手工边）在同一事务内，若某自动服务模型（`auto_key` 非空）的候选边归零且没有其他路由以其为
  候选目标，则级联删除该自动服务模型及其附属数据（密钥绑定、密钥级模型限流、`scope=model` 护栏绑定）。
  手工创建的服务模型（`auto_key` 为空）不在此列。
  删掉自动服务模型会移除其归属；之后新增上游/变体/模型组（或重新导入）可能按默认值重建它，但
  一次性回填标记置位后不会复活它。
- **一次性启动回填。** 启动时检查内部标记 `settings.auto_service_model_backfill_v1`
  （`/admin/settings` 不暴露）。为 false 时，对所有既有 `(provider, model_id)` 模型组执行
  ensure，名称冲突跳过并记录 warning，然后置为 true。失败只记录 warning 并保持 false，
  下次启动重试。

**计费与可观测性。** 路由判定模型调用（`decision` 与 `llm`）以 `count_toward_quota = 0`
记入用量明细：成本可见，但不消耗用户配额。用量行同时记录 `provider_model_id`（实际服务的上游）与 `service_model_id`
（请求命中的下游名）。实际选中的上游 `model_id` 经 `X-AIGate-Routed-Model` 响应头告知
（fallback 生效时 `X-AIGate-Fallback-Model` 给出最终目标，`X-AIGate-Routed-Model` 更新为它）；
响应体回显客户端所问的下游 `name`。没有路由标识响应头，也没有 `router_id` 用量列。
启用请求日志时，每次路由判定调用还会各记一条请求日志行（决策模型为
`/internal/routing/decision`，LLM 判定为 `/internal/routing/llm`）。

### 3.12 请求日志

请求日志记录固定推理入口（POST `/v1/chat/completions`、`/v1/messages`、`/v1/responses`、
`/v1/decisions`、`/decisions`、`/v1/systemone`、`/systemone`；`/v1/embeddings`、
`/v1/images/generations`、`/v1/images/edits`、`/v1/rerank` 与音频入口（`/v1/audio/speech`、`/audio/speech`、
`/v1/audio/transcriptions`、`/audio/transcriptions`）不采集）在客户端侧发来与看到的请求/响应对；
keyword 护栏命中的片段在入库前替换为掩码。启用时还会为自动路由判定（`decision` / `llm`）与
护栏裁判（`decision_model` / `llm_judge`）的内部模型调用各记一行，合成路径分别为
`/internal/routing/decision`、`/internal/routing/llm`、`/internal/guardrail/decision`、
`/internal/guardrail/llm`；字段语义、状态码约定与用量关联见
[docs/request-log.zh-CN.md](request-log.zh-CN.md)。
该能力**默认关闭**（`-request-log=none`）：只有启用插件时才会注册下面两个路由，否则返回 `404`。仅管理员
可读（挂在既有 `/admin/` 鉴权子树下）。每个被采集的请求都会带一个
`X-AIGate-Request-Id` 响应头，取值与日志行的 `id` 一致。插件契约、各实现的配置、
保留期与「如何新增实现」见 [docs/request-log.zh-CN.md](request-log.zh-CN.md)。

#### GET /admin/request-logs

请求日志分页列表，按时间倒序。**列表行只含元数据**——不含请求/响应正文，也不含头列；
完整字段需调 `GET /admin/request-logs/{id}`。14 个筛选参数全部可选、可组合；`0` / 空串
表示「不过滤」。

| 参数 | 类型 | 说明 |
|------|------|------|
| `start` / `end` | string | 时间范围。`YYYY-MM-DD`（业务时区整天，`end` 含当日）或 RFC3339（`2026-11-25T10:30:00+08:00` / `...Z`）。两侧统一归一为半开 UTC 区间 `[start, end)`：日期形式的 `end` 靠 +1 天变成排他上界，RFC3339 形式的 `end` 本身即排他。取值含 `T` 时按 RFC3339 解析。`start > end` → `400 invalid time range`。 |
| `api_key_id` | integer | 按密钥过滤。管理面取出该密钥当前的 `proxy_token_hash` 后据此过滤；密钥不存在 → `404 api key not found`。与 `api_key_hash` 同时给出时以 `api_key_id` 为准。 |
| `api_key_hash` | string | 直接按凭据 sha256 hex 过滤。**密钥 rotate 之后，旧日志只能用本参数查到**，不能用 `api_key_id`。 |
| `model` | string | 精确匹配从请求体解析出的模型名。 |
| `provider_model_id` | integer | 按请求实际使用或最后尝试的上游部署行过滤（`ai_model.id`）；转发前被拒绝的请求没有上游尝试，记录为 `0`。与 `model`（从请求体解析出的模型名）不同，它匹配路由选中的具体上游行。 |
| `path` | string | 精确匹配入口路径或内部模型调用合成路径，如 `/v1/messages`、`/internal/routing/decision`。 |
| `status_code` | integer | 精确匹配 HTTP 状态码。 |
| `stream` | bool | `true` / `false`，只取流式或非流式行。 |
| `min_latency_ms` / `max_latency_ms` | integer | 延迟区间（毫秒，含端点）。`min > max` → `400 invalid latency range`。 |
| `q` | string | 全文，尽力而为：sqlite 用 `LIKE`、ES 用 `multi_match`、CLS 用 CQL 字面检索，不承诺打分一致。 |
| `page` / `page_size` | integer | 默认 `1` / `50`，`page_size` 上限 `500`。`(page-1)*page_size + page_size` 不得超过共享的 `10000` 结果窗口，否则 `400 page out of range`。 |

```json
{
  "logs": [
    {
      "id": "0123456789abcdef0123456789abcdef",
      "created_at": "2026-11-25T08:12:34.512Z",
      "method": "POST",
      "path": "/v1/chat/completions",
      "model": "glm-5.1",
      "provider_model_id": 1,
      "api_key_hash": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
      "username": "alice",
      "key_name": "prod-key",
      "prompt_tokens": 128,
      "completion_tokens": 64,
      "prompt_cache_read_tokens": 0,
      "cost_platform_nanos": "123000000",
      "provider": "hai",
      "ttft_ms": 180,
      "status_code": 200,
      "latency_ms": 512,
      "stream": false,
      "error": "",
      "truncated": false
    }
  ],
  "total": 42,
  "page": 1,
  "page_size": 50
}
```

无匹配时 `logs` 为 `[]`（不会是 `null`）。`model` 是从请求体解析出的模型名，
`provider_model_id` 是请求实际使用或最后尝试的上游 `ai_model.id`；未发起任何上游尝试时为 `0`，
包括在转发前被拒绝的请求。所有内置实现返回同一套字段、同一套筛选与分页
语义。`created_at` 为 UTC；`error` 仅在 `status_code >= 400` 时填状态归类；
`truncated` 表示正文被采集上限截断：请求体上限跟随 `-max-request-body-mb`
（默认 200 MiB），响应体上限 1 MiB。`username` / `key_name` 由管理面按
`api_key_hash` 关联当前密钥与用户补齐；`prompt_tokens` / `completion_tokens` /
`prompt_cache_read_tokens` / `cost_platform_nanos` / `provider` 由管理面按完成时间与耗时
关联对应的用量日志补齐，无法匹配时为空串或 0；`ttft_ms` 是流式请求的首字耗时（毫秒），
非流式或历史行为 0。

错误码：`400`（参数非法、时间/延迟区间非法或页码超出结果窗口）、`401`（凭据缺失或无效）、
`403`（非管理员）、`404`（`api_key_id` 指向的密钥不存在时返回 `api key not found`）、
`500`（存储错误）。

#### GET /admin/request-logs/{id}

`request_headers`、`response_headers`。`request_body` 是客户端发来的请求体文本；
`response_body` 是响应体文本（流式响应为原始 SSE 字节）；keyword 护栏命中片段入库前
替换为掩码，未命中内容按原样存储。头字段是黑名单外全部请求头 / 响应头的 JSON 对象；
凭据类头与传输/框架头一律不入库（黑名单见 `docs/request-log.zh-CN.md` 安全说明）。

路径参数 `id` —— 取自 `X-AIGate-Request-Id` 的 32 位十六进制请求 ID。

```json
{
  "id": "0123456789abcdef0123456789abcdef",
  "created_at": "2026-11-25T08:12:34.512Z",
  "method": "POST",
  "path": "/v1/chat/completions",
      "model": "glm-5.1",
      "provider_model_id": 1,
      "api_key_hash": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
      "username": "",
      "key_name": "",
      "prompt_tokens": 0,
      "completion_tokens": 0,
      "prompt_cache_read_tokens": 0,
      "cost_platform_nanos": "",
      "provider": "",
      "ttft_ms": 0,
      "status_code": 200,
      "latency_ms": 512,
      "stream": false,
      "error": "",
      "truncated": false,
      "request_body": "{\"model\":\"glm-5.1\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}",
  "response_body": "{\"id\":\"chatcmpl-1\",\"choices\":[{\"message\":{\"role\":\"assistant\",\"content\":\"hello\"}}]}",
  "request_headers": "{\"Content-Type\":[\"application/json\"],\"User-Agent\":[\"openai-python/1.0\"]}",
  "response_headers": "{\"Content-Type\":[\"application/json\"],\"X-AIGate-Request-Id\":[\"0123456789abcdef0123456789abcdef\"]}"
}
```

错误码：`400`（id 为空）、`401`（凭据缺失或无效）、`403`（非管理员）、
`404`（`request log not found`）、`500`（存储错误）。

### 3.13 MCP 服务器

> **软删除**：本节资源的删除接口均为逻辑删除——行保留在库中（`deleted_at` 记删除时间），不是物理删除，可由运维恢复。

管理面登记上游 MCP 服务器、探测连通性并读取工具目录。全部挂在既有 `/admin/` 子树下，
始终注册。管理面仍用 `role=admin` 的 `gk-…` token，与下游 MCP 面的 `sk-ag-…` 密钥鉴权互不相干。

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/admin/mcp/servers` | 列表（含停用）；可选 `enabled=true|false`、`keyword`（名称/别名/前缀/描述子串，大小写不敏感） |
| POST | `/admin/mcp/servers` | 创建，201 |
| POST | `/admin/mcp/servers/test` | 对未保存表单做连通性测试 |
| POST | `/admin/mcp/servers/import-openapi` | 按内联清单同步 `openapi` 型服务器（`{"sources":[...]}`）；仅管理员，写配置审计 |
| GET | `/admin/mcp/servers/{id}` | 详情 |
| PUT | `/admin/mcp/servers/{id}` | 局部更新；内置行只接受 `tool_allowlist` / `tool_denylist` / `enabled` |
| DELETE | `/admin/mcp/servers/{id}` | 删除，同事务清理引用它的密钥授权行；内置行不可删除 |
| POST | `/admin/mcp/servers/{id}/test` | 对已保存服务器做连通性测试 |
| GET | `/admin/mcp/servers/{id}/tools` | 完整工具目录（含被过滤掉的，逐项标 `allowed`） |
| GET | `/admin/mcp/servers/{id}/summary` | 只读汇总：最近一次探测健康、区间调用汇总与当前密钥授权；可选 `start` / `end`（`YYYY-MM-DD` 业务时区日期或 RFC 3339） |

服务器对象：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `name` | string | 唯一名称，也是 `/mcp/{name}` 的路径名。 |
| `alias` | string | 可选别名；非空时用作工具名前缀。 |
| `prefix` | string | 工具名前缀，写入时由 `alias`（空则 `name`）算出并唯一；不接受入参。 |
| `description` | string | 描述。 |
| `transport` | string | `http`（Streamable HTTP）、`sse` 或 `openapi`；默认 `http`。`openapi` 由 spec 生成按组工具，不连 MCP 上游。 |
| `spec_path` | string | `openapi` 型必填：`-mcp-openapi-spec-root` 下的本地绝对路径，或 `http(s)://` URL；抓取一律匿名且受 SSRF 策略约束，凭据只注入对 `base_url` 的实际调用。内置行固定使用保留哨兵 `builtin:aigate-openapi`（读取二进制内嵌快照）；非内置行写 `builtin:` 前缀报 `400 spec path with "builtin:" prefix is reserved for built-in mcp servers`。 |
| `base_url` | string | `openapi` 型必填：绝对 `http(s)://` 调用基址，不含 userinfo / query / fragment / `{变量}`；出站经 SSRF 校验。 |
| `source` | string | 服务端赋值、只读：`manual`（管理面手建）、`manifest`（清单同步建）或 `builtin`（内置 OpenAPI 服务器：随网关启动幂等登记，固定 `transport=openapi`、`spec_path=builtin:aigate-openapi`、`base_url` 为空、`auth_mode=none`、无凭据，不可删除，`PUT` 只能改 `tool_allowlist` / `tool_denylist` / `enabled`）；不接受入参。 |
| `url` | string | 上游 MCP 服务器地址。 |
| `auth_mode` | string | `none`（默认）、`credential` 或 `bearer`。`credential` 按凭据项的 `key` 注入请求头；`bearer` 取凭据首条 header 密钥值发 `Authorization: Bearer <值>`（已带 `Bearer ` 前缀时不重复）。 |
| `credential_id` | integer | `auth_mode=credential` 或 `bearer` 时必填且 `> 0`，其它模式必须为 `0`。响应只回 ID，绝不回显凭据明文。 |
| `custom_headers` | object | 自定义头的 JSON 对象；value 必须是字符串，且禁止设置 `Authorization` / `x-api-key`；空对象为 `{}`。 |
| `tool_allowlist` / `tool_denylist` | array | 服务器级工具白/黑名单，黑名单优先；空数组 = 不启用该名单。 |
| `timeout_seconds` | integer | 单次 RPC 的 context 超时（秒，默认 60）；不设 client 级超时，SSE 长连接不会被截断。 |
| `enabled` | bool | 默认 `true`；停用后不出现在注册表与工具目录里。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

`name` 与 `alias` 必须匹配 `^[A-Za-z0-9][A-Za-z0-9_.]{0,63}$`（不允许 `-`，它是工具名分隔符），
且不能是路由保留字 `enabled` / `sse` / `toolsets`；违规报
`400 prefix must match ^[A-Za-z0-9][A-Za-z0-9_.]{0,63}$ (hyphen is the tool-name separator)` 或
`400 prefix "<name>" is a reserved route word`。`custom_headers` 的 value 非字符串报
`400 custom headers value for "<key>" must be a string`；凭据头冲突报
`400 custom headers must not set credential header "<key>"`。名称或前缀重复报
`409 mcp server name or prefix already exists`。路径 `id` 非法报 `400 invalid mcp server id`。
非法 `transport` 或 `auth_mode` 报 `400 transport must be "http", "sse" or "openapi"` 或
`400 auth mode must be "none", "credential" or "bearer"`。

**内置服务器（`source=builtin`）**：启动时幂等登记固定名称 `aigate` 的内置行（缺则补，已有内置行
保留管理员的白名单与启停状态；名称/别名/前缀冲突时只告警跳过，不改写既有行）；默认
`tool_allowlist=[]` / `tool_denylist=[]` 放行内嵌 OpenAPI 快照（150 条 path / 211 个操作）的全部操作。
内置行无凭据、不自动授权密钥，管理员仍须经 `PUT /admin/keys/{id}` 授权。`DELETE` 内置行返回
`400 built-in MCP server cannot be deleted`，不删行、不清理密钥授权、不写删除审计。`PUT` 内置行只接受
`tool_allowlist` / `tool_denylist` / `enabled`：出现任何其它受支持的输入字段（即使值与现值相同、或与
允许字段混传）整体返回 `400 built-in MCP server fields are read-only`；未识别的 JSON 属性与显式
`null` 按 API 其它接口的约定忽略。内置 `PUT` 不重读规格、不比对 spec hash、不重绑或撤销
密钥授权；空请求返回当前行。`:disabled` 是保留白名单条目，`tool_allowlist=[":disabled"]` 把全部操作
保持停用。流式响应对内置调用返回固定工具错误 `streaming responses are not supported`。

`POST /admin/mcp/servers/import-openapi` 是 `openapi` 型服务器的清单同步入口。请求体只收 JSON
`{"sources":[...]}`（1 MiB 上限）：`sources` 缺失或为 `null` 报 `400 sources is required`，显式
`sources: []` 才是有意识的「清空清单」收敛；出现 `path` 报
`400 manifest path is not supported; provide inline sources`——管理面不读磁盘清单、不获得任意文件
读取能力。`sources` 是清单条目数组（`name`、`spec_path`、`base_url`、`auth_mode`、`credential_id`、
`enabled`）而非 spec 正文，`enabled` 省略即 `false`（fail-closed）。本地 `spec_path` 受 spec root
约束，`http(s)` 形式的 `spec_path` 与 `base_url` 都走 SSRF 校验；单条抓取/解析失败只计入 `errors`
与 `skipped`，其余条目继续。按 `name` 收敛：只更新/停用 `source=manifest` 行（清单中消失的条目
置 `enabled=false`，不删除），`source=manual` 行不覆盖，也不创建密钥授权。成功后重载注册表与目录
缓存，并写字段级配置审计（`spec_path` / `base_url` 的 query 与凭据不进审计表）。启动期
`-mcp-openapi-manifest` 同步用 actor `system/startup`，会删除 manifest 行的旧密钥授权，**网关重启后
管理员须经 `PUT /admin/keys/{id}` 重新授权**。

响应 `200 OK`（单条失败不改变状态码）：

```json
{"created": 1, "updated": 0, "disabled": 0, "skipped": 0, "errors": [],
 "skipped_operation_summary": [{"reason": "external ref", "count": 1, "operations": ["ref_legacy"]}]}
```

`skipped_operation_summary` 按固定英文 `reason` 聚合本轮成功解析的各份 spec 的解析期跳过项，
给出 `count` 与排序后的操作标识 `operations`；无跳过项为 `[]`，既有计数字段不变。

创建、局部更新与「未保存表单探测」共用一份入参对象（字段同上，除 `id` / `prefix` /
`source` / `created_at` / `updated_at` 外全部可选）：创建时未传字段按列默认值补齐，更新时只改出现的字段，
改 `name` / `alias` 会重算 `prefix`。**条件必填**：合并后 `transport=openapi` 时 `spec_path` 与
`base_url` 都必填（留空返回 400），其余字段仍为可选。写操作后立即重载
进程内注册表并失效工具目录缓存。
进程内注册表还会每 30 秒从数据库刷新一次；内容未变化时不重建快照，变化时失效工具目录缓存。

`GET /admin/mcp/servers` 响应 `200 OK`：

```json
{"mcp_servers": [ /* 服务器对象 */ ]}
```

无记录、过滤无结果时 `mcp_servers` 为 `[]`（不是 `null`）。`enabled` 非 `true`/`false` 报
`400 enabled must be true or false`。

`POST /admin/mcp/servers/test` 与 `POST /admin/mcp/servers/{id}/test` 连接上游、完成
`initialize` 并拉取 `tools/list`，沿用 §3.1「连通性测试」的口径：成功/失败**一律 200**，
体现在 `ok` 字段，只有「服务器不存在」(404)、「id 非法」(400)、已保存配置无法解析 (500)、
凭据解析失败 (500) 走统一错误体：

| 字段 | 类型 | 说明 |
|------|------|------|
| `ok` | bool | 是否成功。 |
| `latency_ms` | integer | 往返耗时（毫秒）。 |
| `server_name` / `server_version` | string | 上游 `initialize` 返回的服务器信息。 |
| `tool_count` | integer | 完整上游工具目录数量。 |
| `tools_preview` | array | `[{name, description}]`，最多 10 项；失败时为 `[]`。 |
| `error_kind` | string | 失败归类（如 `timeout` / `unauthorized` / `unreachable`）；成功为 `""`。 |
| `message` | string | 失败提示；不回显原始上游错误链（可能含 URL 与凭据明文）。 |

上游返回 HTTP 401/403 时 `error_kind` 为 `unauthorized`，`message` 为 `upstream rejected credential`。

`GET /admin/mcp/servers/{id}/tools` 响应 `200 OK`，含被服务器级白/黑名单过滤掉的工具；
配置/凭据解析失败或上游目录获取失败返回统一 `500 internal server error`：

```json
{"tools": [{"name": "echo", "description": "Echo the input", "allowed": true}]}
```

`transport=openapi` 时同一端点只读进程内 spec 快照（不做网络 I/O），返回组工具、组内 operation
清单与 `skipped_operations`：

```json
{"tools": [{"name": "pets", "description": "宠物操作", "allowed": true,
  "operations": [{"name": "list_pets", "allowed": true}, {"name": "create_pet", "allowed": false}]}],
 "skipped_operations": 1,
 "skipped_operation_summary": [{"reason": "external ref", "count": 1, "operations": ["ref_legacy"]}],
 "derived_base_url": "https://spec.example.test/api", "example_url": "https://api.example.test/v1/pets"}
```

`allowed` 标记服务器级白/黑名单是否放行该组或该 operation；被整组拒绝的组仍出现，标
`allowed: false`。`derived_base_url` 是 spec 的 `servers[0].url`（或 `host` + `basePath`）脱敏后
的参考值，只展示、不自动生效，userinfo / query / fragment 一律不回显；`example_url` 由配置的
`base_url` 与 spec 首个可调用 operation 的 path 拼出的示例 URL（占位符替换为 `example`），不含凭据、query 或本地
规格路径；`skipped_operation_summary` 给出 `skipped_operations` 对应的操作标识、固定英文原因与计数。

**最近探测健康缓存**：只有已保存服务器的连通性探测（`POST /admin/mcp/servers/{id}/test`）会在写出响应前
记录最近一次探测结果（`mcp_servers` 的 `last_probe_at` / `last_probe_ok` / `last_probe_latency_ms` /
`last_probe_tool_count` / `last_probe_error_kind`）。写入是尽力而为：写库失败只记日志，不改变探测接口的
响应与状态码；不修改 `updated_at`，不写管理审计；探测期间连接字段被改或行被删除时丢弃本次写缓存。
未保存表单探测（`POST /admin/mcp/servers/test`）、拉取工具目录与数据面工具调用都不写缓存。
`PUT /admin/mcp/servers/{id}` 在连接相关字段（`transport` / `url` / `auth_mode` / `credential_id` /
`custom_headers` / `timeout_seconds`）**实际发生变化**时，在同一更新里把缓存清回「未探测」；仅
`name` / `alias` / `description` / `enabled` / `tool_allowlist` / `tool_denylist` 变化时保留缓存。

`GET /admin/mcp/servers/{id}/summary` 只读：不触发上游探测、不修改缓存。`start` 与 `end` 都可选
（`YYYY-MM-DD` 按业务时区解释，或 RFC 3339）；同时缺省表示不设时间边界（仍受调用记录保留期影响），
日期形式的 `end` 含当日，区间为半开 `[start, end)`。处理顺序：解析路径 `id`（非法 400 `invalid mcp server id`）
→ 解析日期（格式非法 400 `invalid start` / `invalid end`，倒序 400 `invalid time range`）→ 读取服务器
（不存在或已删除 404 `mcp server not found`）→ 查询汇总；数据库错误统一 500 通用错误体。

响应 `200 OK`：

```json
{
  "health": {
    "probed_at": "2026-12-26T10:20:00Z",
    "ok": true,
    "latency_ms": 120,
    "tool_count": 48,
    "error_kind": ""
  },
  "calls": {
    "total_calls": 1203,
    "error_calls": 4,
    "avg_latency_ms": 210,
    "by_tool": [
      { "tool_name": "create_issue", "calls": 1000, "errors": 3, "avg_latency_ms": 190 }
    ],
    "by_error_kind": [
      { "error_kind": "upstream_timeout", "calls": 2 },
      { "error_kind": "", "calls": 1 }
    ],
    "recent_failures": [
      {
        "created_at": "2026-12-26T10:19:00Z",
        "tool_name": "create_issue",
        "namespaced_tool_name": "GitHub-create_issue",
        "error_kind": "upstream_timeout",
        "api_key_id": 5,
        "api_key_name": "ci",
        "user_id": 3,
        "user_name": "alice",
        "user_type": "user",
        "latency_ms": 1200,
        "request_id": "0123456789abcdef0123456789abcdef"
      }
    ]
  },
  "authorizations": [
    {
      "api_key_id": 5,
      "api_key_name": "ci",
      "api_key_prefix": "sk-a1",
      "api_key_enabled": true,
      "user_id": 3,
      "user_name": "alice",
      "user_type": "user",
      "allowed_tools": []
    }
  ]
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `health` | object \| null | 从未探测（`last_probe_at IS NULL`）时为 `null`；否则 `{probed_at, ok, latency_ms, tool_count, error_kind}`。`ok=false` 时 `error_kind` 为封闭集合 `timeout` / `unauthorized` / `unreachable` / `invalid_config` 之一且 `tool_count` 为 `0`；成功时 `error_kind` 为 `""`。 |
| `calls.total_calls` | integer | 区间内该服务器的调用总数。 |
| `calls.error_calls` | integer | 区间内失败调用数；失败行口径为 `is_error = true OR error_kind <> ''`。 |
| `calls.avg_latency_ms` | integer | 区间内全部调用的平均耗时，四舍五入到整数毫秒；无调用为 `0`。 |
| `calls.by_tool` | array | 按 `tool_name` 分组（早期失败可能为空串）；每项 `{tool_name, calls, errors, avg_latency_ms}`，排序 `calls DESC, tool_name ASC`。 |
| `calls.by_error_kind` | array | 只统计失败行，按 `error_kind` 分组（空串 = 上游工具返回错误）；每项 `{error_kind, calls}`，排序 `calls DESC, error_kind ASC`。 |
| `calls.recent_failures` | array | 区间内失败行按 `created_at DESC, id DESC` 取前 50 条：`{created_at, tool_name, namespaced_tool_name, error_kind, api_key_id, api_key_name, user_id, user_name, user_type, latency_ms, request_id}`。 |
| `authorizations` | array | 该服务器当前有效（未软删除）的密钥授权，不受 `start` / `end` 过滤，按 `api_key_id` 升序：`{api_key_id, api_key_name, api_key_prefix, api_key_enabled, user_id, user_name, user_type, allowed_tools}`。被禁用的密钥仍出现并标 `api_key_enabled=false`；`allowed_tools: []` 表示该服务器全部工具（仍受服务器级白/黑名单约束）。 |

所有数组在空结果时返回 `[]`（不是 `null`）。失败率不由服务端返回，由调用方用 `error_calls / total_calls` 计算。
`recent_failures` 不返回参数/结果原文或错误正文；`api_key_name` / `user_name` 的名称关联**不施加**
`deleted_at` 过滤——已软删除的密钥/用户仍显示最后的名称，只有物理行确实缺失时才为空串。

`DELETE /admin/mcp/servers/{id}` 与其余 `DELETE` 一样返回 `200 OK` 的 `{"ok": true}`；内置
（`source=builtin`）行返回 `400 built-in MCP server cannot be deleted`。

删除仍被 MCP 服务器引用的凭据时，`DELETE /admin/credentials/{id}` 返回
`409 credential is referenced by %d mcp server(s); detach them before deleting`
（模型引用则是 `... %d model(s) ...`、Agent 引用则是 `... %d agent(s) ...`；
三者依次检查，顺序为 MCP、模型、Agent）。

### 3.14 护栏 Guardrails

> **软删除**：本节资源的删除接口均为逻辑删除——行保留在库中（`deleted_at` 记删除时间），不是物理删除，可由运维恢复。

护栏在 `pre_call`、`post_call` 与 `logging_only` 三个阶段扫描请求与响应文本。配置落在三张
MySQL 表（`guardrails`、`guardrail_bindings`、`guardrail_runs`）；部署与运维说明见
[docs/guardrail.zh-CN.md](guardrail.zh-CN.md)。以下路由统一经 `auth.RequireAdmin`，写操作
「先落库、再由当前实例同步 Reload 引擎快照」，其余实例在 30 秒快照 TTL 内收敛。

四个已注册类型：`keyword`（本地关键词/正则）、`llm_judge`（LLM 裁判）、
`decision_model`（决策模型）、`http`（通用远程 HTTP 护栏）。

`keyword` 的规则动作接受 `block` / `mask` / `log` / `tokenize`。`tokenize` 把命中片段替换为可逆令牌
（`[[AIGATE_PII:<TYPE>:<16 hex>]]`）后再转发上游，并在响应里还原；映射存在内存或 Redis
（`-redis-url`），经主密钥加密。作用域 = 虚拟密钥 + 可选会话标识（`X-AIGate-Session-Id` 头优先，
`metadata.session_id` 次之并在转发前剥离）。未配主密钥或存储失败时 `tokenize` 降级为不可逆的
`mask_tag`。请求/响应日志与回调记录掩码片段（如 `ab****om`），不落原文。

**护栏对象**（列表、详情、创建与更新的响应）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `name` | string | 唯一，1–128 字符。 |
| `kind` | string | 已注册的类型之一。 |
| `enabled` | bool | 只有管理员能停用护栏。 |
| `event_hooks` | array | `pre_call` / `post_call` / `logging_only` 的非空子集。 |
| `action` | string | 默认处置（省略为 `block`）；`action_effective=false` 表示该类型只用其作展示。 |
| `action_effective` | bool | 仅 `llm_judge` 的顶层 action 才是动作来源。 |
| `failure_mode` | string | `fail_open` / `fail_closed`，由管理面显式落值；`keyword` 恒 `fail_closed`，`llm_judge` 恒 `fail_open`。 |
| `stream_mode` | string | `off` / `observe` / `buffer`（存储态）。 |
| `timeout_ms` | integer | 100–60000，默认 5000。 |
| `config` | object | 类型专属 JSON，经 `DisallowUnknownFields` 校验；读接口对密钥类值脱敏，**读回的 `config` 不是可直接回写的 payload**。 |
| `bindings` | array | 绑定对象；未绑定时为 `[]`。 |
| `runtime` | object | **本实例**运行态：`invalid`、`last_error`（可选）、`effective_stream_mode`、`downgrade_reason`（可选）。不是数据库字段。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

**绑定对象**：`id`、`guardrail_id`、`scope`（`site` / `model` / `key`）、`target_id`
（`site` 时为 `0`）、`enabled`、`created_at`。`scope=model` 指向**下游服务模型**（`down` 行的 `ai_model.id`），
绑定公开名不随其路由候选变化而漂移。删除服务模型或密钥时在同一事务内清理其绑定。

**运行记录对象**（`guardrail_runs`）：`id`、`request_id`、`api_key_id`、`user_id`、
`group_id`、`model`、`guardrail_id`、`guardrail_name`、`kind`、`stage`、`action`、
`latency_ms`、`score`（可空）、`detail`（结构化 JSON，**绝不含原文**）、`created_at`。

#### GET /admin/guardrails

```json
{"items": [ /* 带 bindings 与 runtime 的护栏对象 */ ]}
```

`items` 恒为 `[]`（不是 `null`）。`runtime` 是进程内状态，多实例部署下此处看到的降级
不是全集群事实。

#### POST /admin/guardrails

| 字段 | 类型 | 必填 | 默认 | 说明 |
|------|------|------|------|------|
| `name` | string | **是** | — | 唯一，1–128 字符。 |
| `kind` | string | **是** | — | 必须是已注册类型。 |
| `enabled` | bool | 否 | `true` | |
| `event_hooks` | array | **是** | — | 非空，只含三个阶段，重复项被拒。 |
| `action` | string | 否 | `block` | `llm_judge` / `decision_model` 只接受 `block` / `log`；`keyword` / `decision_model` 拒绝 `mask`；`http` **写了即拒绝**。 |
| `failure_mode` | string | 否 | 按类型默认值 | `keyword` 只接受 `fail_closed`；`decision_model` / `http` 接受 `fail_open` / `fail_closed`；`llm_judge` **写了即拒绝**（恒 fail-open）。 |
| `stream_mode` | string | 否 | `observe` | `off` / `observe` / `buffer`。 |
| `timeout_ms` | integer | 否 | `5000` | 100–60000；类型自带的 `config.timeout` 优先。 |
| `config` | object | **是** | — | 由对应 Kind 校验，未知键被拒。`http` 额外拒绝指向 `/v1/*` 的 `url` 与不存在的 `credential_id`。`llm_judge` / `decision_model` 的 `config.model_id` 必须是 `up` 行且协议族匹配：`llm_judge` 必须是 chat 族模型（image / embedding / 重排 / 决策模型作为 chat 模型一律被拒），`decision_model` 必须是决策协议模型。 |
| `bindings` | array | 否 | — | 整体替换绑定；每项 `{scope, target_id, enabled}`。 |

```bash
curl -X POST http://127.0.0.1:8080/admin/guardrails \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"name": "prompt-injection-filter", "kind": "keyword",
       "event_hooks": ["pre_call"], "failure_mode": "fail_closed",
       "config": {"words": [{"value": "ignore previous instructions", "action": "block"}]},
       "bindings": [{"scope": "site", "target_id": 0, "enabled": true}]}'
```

响应 `201 Created` —— 护栏对象。状态码：`400`（JSON 非法、未知字段、校验失败、重名、
绑定非法）、`401`、`403`、`500`（存储错误或 `guardrail_reload_failed`）。

#### GET /admin/guardrails/{id}

响应 `200 OK` —— 单个护栏对象，含完整（脱敏后）配置与绑定。
`400`（路径 id 非法）、`401`、`403`、`404`（`guardrail not found`）、`500`。

#### PUT /admin/guardrails/{id}

局部更新；创建请求体的任一字段都可出现。指针字段区分「未传」与「显式零值」，因此
`enabled: false`、`config: {}`、`bindings: []` 都会生效。出现 `bindings` 时整体替换；
若护栏行已落库、绑定替换失败，则先 Reload 再返回 `400`/`500`，文案为
`guardrail saved, but bindings were not replaced: …`。响应 `200 OK` —— 更新后的护栏对象。

**不要把 `GET` 读到的 `config` 原样 PUT 回去**：读接口对密钥类值脱敏（例如
`header_secrets.Authorization: "api_key"` 返回 `"ap***ey"`），回写掩码会把真实凭据键名替换掉，
运行期随即报 `has no usable header secret`（`fail_closed` 下放大成 503）。含掩码的 `config`
会被明确拒绝为 `400`；要么重填原始键名，要么省略 `config` 沿用库中原值（`POST` 同理）。

#### DELETE /admin/guardrails/{id}

删除护栏及其绑定，返回 `200 OK` `{"ok": true}`；错误码同上。

#### GET /admin/guardrails/kinds

```json
{"items": [{"name": "keyword", "actions": ["allow", "flag", "block", "log"],
            "rule_actions": ["block", "mask", "log", "tokenize"],
            "supports_mask": true,
            "events": ["pre_call", "post_call", "logging_only"],
            "failure_modes": ["fail_closed"], "default_failure_mode": "fail_closed",
            "buffer_ok": false}]}
```

每个已注册类型一项（有序）：支持的顶层 `actions`、规则级 `rule_actions`、`supports_mask`、
支持的 `events`、允许的 `failure_modes`、`default_failure_mode`，以及能否用于
`stream_mode=buffer`（`buffer_ok`）。空集合一律序列化为 `[]`（如 `http.actions`），不会是
`null`；`mask` 是规则级动作，不是顶层动作。

#### GET /admin/guardrails/presets

```json
{"items": [{"name": "credit_card", "category": "Payment Card Patterns", "description": "…",
            "embedded": true, "contextual": false, "default_action": ""}]}
```

内嵌预置模式库；`embedded` 表示网关内嵌实现，`contextual` 表示带邻近关键词约束，
`default_action` 是预置自带的默认动作（共 15 条均不带）。

#### GET /admin/guardrails/templates

```json
{"items": [ /* 模板摘要：id、title、description、complexity、tags、定义条数、参数、是否可用 */ ]}
```

列出 3 个内嵌策略模板。可选查询参数 `lang` 选择模板卡片展示字段（`title`、`description`、
`complexity`、`tags` 与参数 `label`/`placeholder`）的语言：`zh-CN` 返回内嵌中文覆盖后的值；
`en`、缺省或未知值返回英文；缺译字段回退英文。状态码：`401`、`403`、`503`（内嵌模板数据加载失败）。

#### POST /admin/guardrails/templates/{id}/instantiate

单事务实例化一个模板。请求体字段均可省略：`parameters`（字符串 map）、`model_id`
（`llm_enrichment` 使用的 chat 模型，必须是 chat 族模型——image / embedding / 重排 / 决策模型一律被拒）、`name_prefix`。

```json
{"created": [ /* 新建护栏的名字列表 */ ],
 "skipped": [{"name": "…", "reason": "name already exists"}],
 "note": "created guardrails are disabled and unbound; review and enable them individually; …"}
```

产出的护栏**恒 `enabled=false` 且不绑定**。`llm_enrichment` 模板会发起两次真实上游调用，
失败即整次实例化回滚。状态码：`400`（请求体/参数非法）、`401`、`403`、
`404`（未知模板）、`500`、`502`（`llm_enrichment` 失败）、`503`（依赖不可用）。

#### GET /admin/guardrails/{id}/bindings

```json
{"bindings": [ /* 绑定对象 */ ]}
```

`400`、`401`、`403`、`404`（`guardrail not found`）、`500`。

#### PUT /admin/guardrails/{id}/bindings

整体替换；`bindings` 必填，传 `[]` 即清空。`scope` ∈ `site|model|key`；
`scope=site` 要求 `target_id=0`，`model`（`down` 行的 `ai_model.id`）/`key`（`api_keys.id`）的目标必须存在，同一护栏内
`(scope,target_id)` 不可重复。响应 `200 OK` —— `{"bindings": [...]}`（落库后的行）。

#### POST /admin/guardrails/{id}/test

```json
{"texts": ["用户提示词"], "metadata": {"model": "gpt-4o", "stage": "pre_call"}}
```

`texts` 必填且非空；`metadata` 可带 `model`、`stage`（默认 `pre_call`）、`route`、
`input_type`、`request_id`、`stream`。测试使用护栏**当前**配置，即使 `enabled=false`
也可测试，且不受 `event_hooks` 限制；**不写 `guardrail_runs`、不发 webhook**，但
`llm_judge`、`decision_model`、`http` 三类**会真实调用并消耗上游**。

```json
{"action": "block",
 "results": [{"guardrail_name": "pii", "kind": "keyword", "action": "block",
              "event": "pre_call", "reason": "…", "categories": ["secret"],
              "score": null, "latency_ms": 2}],
 "note": "test is not restricted by event_hooks; …"}
```

状态码：`400`（请求体非法、未知护栏或非法配置）、`401`、`403`、`500`、
`429`（按管理员维度的限流：每分钟 20 次）、`503`（护栏不可用 / 未装配引擎）。

#### GET /admin/guardrail-runs

运行记录分页查询，按时间倒序。可选参数：`request_id`、`guardrail_id`、`action`、
`start` / `end`（`YYYY-MM-DD` 或 RFC3339，归一为半开 UTC 区间 `[start, end)`）、
`page`（默认 `1`）、`page_size`（默认 `50`，上限 `500`）。

```json
{"runs": [ /* 运行记录；detail 为结构化 JSON，绝不含原文 */ ],
 "total": 42, "page": 1, "page_size": 50}
```

状态码：`400`（过滤参数非法）、`401`、`403`、`500`。

#### GET /admin/guardrail-runs/{id}

响应 `200 OK` —— 单条运行记录（含 `detail`）。`400`、`401`、`403`、
`404`（`guardrail run not found`）、`500`。

**数据面契约。** 护栏新增三个增量响应头：`X-AIGate-Request-Id`（32 位十六进制，与
`guardrail_runs.request_id` 及请求日志一致）、`X-AIGate-Guardrails`（本次 `pre_call`
执行过的护栏名，逗号分隔、按 ID 序）、`X-AIGate-Guardrail-Outcome`（结论确定时为
`allow` / `flag` / `mask` / `block` / `error`）。错误仍用 `{"error": {...}}` 信封，
`type` 可为 `guardrail_violation`（命中 block，`400`）、`guardrail_unavailable`
（`fail_closed` 下护栏失败，`503`）、`unknown_guardrail`（`400`）；管理面快照 Reload
失败用 `guardrail_reload_failed`（`500`）。错误详情可补 `guardrail_name`、
`guardrail_kind`、`stage`、`categories`。请求体 `metadata.guardrails` 只能**点名启用**
护栏，不提供任何关闭键，且转发前会被剥离。

### 3.15 审计日志

管理面的写操作会追加写入审计日志（`admin_audit_logs`）：既有请求级兜底行，也有 handler
补充的动作、资源与字段级变更前后值。敏感字段（密钥、token、请求头映射、带凭据的 URL）
在落库前统一脱敏。API 不提供审计记录的写入或删除接口，审计日志仅可读。

#### GET /admin/audit-logs

按时间倒序分页返回审计记录（`created_at DESC, id DESC`）。全部查询参数可选、可组合；
`0` / 空串表示「不过滤」。

| 参数 | 类型 | 说明 |
|------|------|------|
| `actor_id` | integer | 按操作者用户 ID 过滤。 |
| `action` | string | 精确匹配审计动作，如 `create`、`update`、`delete`、`rotate`。 |
| `resource_type` | string | 精确匹配资源类型，如 `user`、`api_key`、`settings`。 |
| `resource_id` | integer | 按受影响资源 ID 过滤。 |
| `start` / `end` | string | 时间范围。支持 `YYYY-MM-DD`（业务时区整天，日期形式的 `end` 含当日）或 RFC3339。两侧统一归一为半开 UTC 区间 `[start, end)`；含 `T` 的值按 RFC3339 解析。`start > end` → `400 invalid time range`。 |
| `page` / `page_size` | integer | 默认 `1` / `50`，`page_size` 上限 `500`。与请求日志不同，这里没有结果窗口上限。 |

```json
{
  "logs": [
    {
      "id": 12,
      "created_at": "2026-12-22T07:30:00Z",
      "actor_id": 1,
      "actor_username": "root",
      "action": "update",
      "resource_type": "user",
      "resource_id": 5,
      "resource_name": "alice",
      "changes": [
        {"field": "role", "before": "user", "after": "admin"}
      ],
      "method": "PUT",
      "path": "/admin/users/5",
      "status_code": 200,
      "client_ip": "127.0.0.1"
    }
  ],
  "total": 1,
  "page": 1,
  "page_size": 50
}
```

无匹配时 `logs` 恒为 `[]`（不会是 `null`）。某行没有字段级明细或存储的 JSON 无法解码时，
`changes` 为 `[]`。请求级兜底行的 `action` 为空串；handler 未描述资源时
`resource_type` / `resource_id` / `resource_name` 为空串或 0。`path` 不含查询串，
`client_ip` 只取连接地址；`actor_username` 与 `resource_name` 是动作发生时的名称快照。

错误码：`400`（参数或时间范围非法）、`401`（凭据缺失或无效）、`403`（非管理员）、
`500`（存储错误）。

#### GET /admin/audit-logs/export

以 CSV 附件流式导出符合筛选条件的全部审计记录（`Content-Type: text/csv; charset=utf-8`，
`Content-Disposition: attachment; filename="audit-logs.csv"`）。查询参数与
`GET /admin/audit-logs` 的筛选一致（`actor_id`、`action`、`resource_type`、`resource_id`、
`start`、`end`），校验规则与 `400` 报错文案也一致；不接受分页参数（`page` / `page_size`
被忽略）。记录按 `id` 升序写出，无行数上限。CSV 表头为 `id, created_at, actor_id,
actor_username, action, resource_type, resource_id, resource_name, changes, method, path,
status_code, client_ip`；`created_at` 为 RFC 3339 UTC，`changes` 为紧凑 JSON 数组文本
（为空或无法解码时为 `[]`）。错误码：`400`（参数或时间范围非法）、`401`、`403`、`500`。
开始流式写出之后的失败只会中止响应。

### 3.16 Agent 登记

> **软删除**：删除 Agent 为逻辑删除——行保留在数据库中并记录 `deleted_at`。

管理面登记上游 A2A Agent、探测其 Agent 卡片并刷新已保存的卡片快照。数据面路由见
§2「A2A Agent 数据面」。进程内 Agent 注册表每 30 秒从数据库刷新一次；内容未变化时不重建快照。

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/admin/agents` | 列表（含停用）；可选 `enabled=true|false` |
| POST | `/admin/agents` | 先发现 Agent 卡片，成功后再创建（201） |
| POST | `/admin/agents/discover` | 探测未保存的表单；不落库、不写审计 |
| GET | `/admin/agents/{id}` | 详情 |
| PUT | `/admin/agents/{id}` | 局部更新；`name` 不可修改 |
| DELETE | `/admin/agents/{id}` | 删除；同事务清理引用它的密钥授权记录 |
| POST | `/admin/agents/{id}/refresh` | 用已存配置重拉卡片；失败保留旧快照并返回 502 |
| GET | `/admin/agents/{id}/summary` | 只读汇总：最近一次探测健康、区间调用汇总与当前密钥授权；可选 `start` / `end`（`YYYY-MM-DD` 业务时区日期或 RFC 3339） |

Agent 对象：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `name` | string | 唯一名，同时是 `/a2a/{name}` 的路径段；须匹配 `^[a-z0-9][a-z0-9-]{0,63}$`。 |
| `description` | string | 描述；为空串时回落到卡片内的 `description`。 |
| `card_url` | string | 上游 Agent 卡片地址（绝对 `http(s)`，不允许 userinfo）。 |
| `jsonrpc_url` | string | 最近一次发现/刷新从卡片选定的上游 JSON-RPC 地址。 |
| `protocol_version` | string | 最近一次发现/刷新算出的对外声明 A2A 协议版本，规范化为 `Major.Minor`（0.3 取卡片顶层声明，1.0 取选定接口条目的版本）；决定下游卡片形状与版本协商。 |
| `card` | object | 保存的上游原始卡片快照。 |
| `auth_mode` | string | `none`（默认）或 `credential`；`credential` 要求 `credential_id > 0`，其它模式要求为 `0`。 |
| `credential_id` | integer | 引用的凭据 ID；响应只返回 ID。 |
| `enabled` | boolean | 默认 `true`；停用的 Agent 不注册到数据面（`/a2a/{name}` 返回 404），但仍出现在管理面列表。 |
| `timeout_seconds` | integer | 发现与转发的超时秒数，`1..3600`（默认 60）。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

发现规则：`card_url` 只有主机（无路径）时依次尝试 `/.well-known/agent-card.json` 与
`/.well-known/agent.json`；带路径时按原地址请求一次。响应必须是携带 JSON-RPC 接口的
JSON 对象。所有鉴权方式下重定向都须与 `card_url` 同源；`auth_mode=credential` 时选定的
JSON-RPC 接口还须与 `card_url` 同源。
名称重复返回 `409 agent name already exists`；路径 id 非法返回 `400 invalid agent id`，
不存在的 Agent 返回 `404 agent not found`；卡片发现失败返回 `502`。

**最近探测健康缓存**：创建 Agent（`POST /admin/agents`）时把本次成功发现结果作为最近一次探测健康
（`agents` 的 `last_probe_at` / `last_probe_ok` / `last_probe_latency_ms` / `last_probe_skill_count` /
`last_probe_error_kind`）与登记同一次 INSERT 落库；创建失败不落库、不写缓存。
`PUT /admin/agents/{id}` 在连接字段（`card_url` / `auth_mode` / `credential_id` / `timeout_seconds`）
**实际发生变化**时，在同一更新里把缓存清回「未探测」；重拉卡片失败返回 502、不落库且保留旧健康。
连接字段更新成功后再按更新后的连接字段条件写回本次成功探测；并发局部更新导致合并配置未被任一探测
完整覆盖时，条件写回被丢弃、健康保持「未探测」。仅 `description` / `enabled` 变化时保留缓存。
`POST /admin/agents/{id}/refresh` 成功时随卡片快照更新写入成功健康（`probed_at` 与 `card_fetched_at`
取同一时间戳）；失败（请求未取消时）先写入失败健康再照旧返回 502 并保留旧快照。健康写入本身不改变
`updated_at`、不写管理审计（刷新成功时 `updated_at` 仍由既有快照更新改变）；条件写回在探测期间连接
字段被改或 Agent 被删除时丢弃，写库失败只记日志、不改变响应与状态码；刷新失败且请求已取消/断开
（`r.Context().Err() != nil`）视为探测未完成、不写健康。
本功能上线前已存在的旧行（迁移）`last_probe_at` 为 `NULL`，直到下次写入前其汇总 `health` 为 `null`。

`GET /admin/agents/{id}/summary` 只读：不触发上游探测、不修改缓存。`start` 与 `end` 都可选
（`YYYY-MM-DD` 按业务时区解释，或 RFC 3339）；同时缺省表示不设时间边界（仍受调用记录保留期影响），
日期形式的 `end` 含当日，区间为半开 `[start, end)`。处理顺序：解析路径 `id`（非法 400
`invalid agent id`）→ 解析日期（非法 400 `invalid start` / `invalid end`，倒序 400
`invalid time range`）→ 读取 Agent（不存在或已删除 404 `agent not found`）→ 查询汇总；数据库错误
统一 500 通用错误体。

响应 `200 OK`：

```json
{
  "health": {
    "probed_at": "2026-12-26T10:20:00Z",
    "ok": true,
    "latency_ms": 120,
    "skill_count": 3,
    "error_kind": ""
  },
  "calls": {
    "total_calls": 1203,
    "error_calls": 4,
    "avg_latency_ms": 210,
    "by_method": [
      { "method": "message/send", "calls": 1000, "errors": 3, "avg_latency_ms": 190 }
    ],
    "by_error_kind": [
      { "error_kind": "upstream_timeout", "calls": 2 },
      { "error_kind": "client_canceled", "calls": 1 }
    ],
    "recent_failures": [
      {
        "created_at": "2026-12-26T10:19:00Z",
        "method": "message/send",
        "error_kind": "upstream_timeout",
        "status_code": 504,
        "api_key_id": 5,
        "api_key_name": "ci",
        "user_id": 3,
        "user_name": "alice",
        "user_type": "user",
        "latency_ms": 1200,
        "request_id": "00000000000000000000000000000001"
      }
    ]
  },
  "authorizations": [
    {
      "api_key_id": 5,
      "api_key_name": "ci",
      "api_key_prefix": "sk-a1",
      "api_key_enabled": true,
      "user_id": 3,
      "user_name": "alice",
      "user_type": "user"
    }
  ]
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `health` | object \| null | 从未探测（`last_probe_at IS NULL`）时为 `null`；否则 `{probed_at, ok, latency_ms, skill_count, error_kind}`。`ok=false` 时 `error_kind` 为封闭集合 `timeout` / `unauthorized` / `unreachable` / `invalid_card` / `invalid_config` 之一且 `skill_count` 为 `0`；成功时 `error_kind` 为 `""`、`skill_count` 为探测到的卡片技能数。健康错误类型与调用错误类型是两套独立封闭集合。 |
| `calls.total_calls` | integer | 区间内该 Agent 的调用总数。 |
| `calls.error_calls` | integer | 区间内失败调用数；失败行口径为 `is_error = true OR error_kind <> ''`。 |
| `calls.avg_latency_ms` | integer | 区间内全部调用的平均耗时，四舍五入到整数毫秒；无调用为 `0`。 |
| `calls.by_method` | array | 按 `method` 分组（早期失败可能为空串）；每项 `{method, calls, errors, avg_latency_ms}`，排序 `calls DESC, method ASC`。 |
| `calls.by_error_kind` | array | 只统计失败行，按 `error_kind` 分组（空串分组只作兼容）；每项 `{error_kind, calls}`，排序 `calls DESC, error_kind ASC`。调用错误类型沿用既有枚举 `upstream_timeout` / `upstream_unreachable` / `upstream_error` / `invalid_request` / `client_canceled`。 |
| `calls.recent_failures` | array | 区间内失败行按 `created_at DESC, id DESC` 取前 50 条：`{created_at, method, error_kind, status_code, api_key_id, api_key_name, user_id, user_name, user_type, latency_ms, request_id}`。 |
| `authorizations` | array | 该 Agent 当前有效（未软删除）的密钥授权，不受 `start` / `end` 过滤，按 `api_key_id` 升序：`{api_key_id, api_key_name, api_key_prefix, api_key_enabled, user_id, user_name, user_type}`。授权粒度为整台 Agent（没有 `allowed_tools`）；被禁用的密钥仍出现并标 `api_key_enabled=false`。 |

所有数组在空结果时返回 `[]`（不是 `null`）。失败率不由服务端返回，由调用方用 `error_calls / total_calls`
计算。`recent_failures` 不返回请求/响应正文或错误正文；`api_key_name` / `user_name` 的名称关联**不施加**
`deleted_at` 过滤——已软删除的密钥/用户仍显示最后的名称，只有物理行确实缺失时才为空串。`authorizations`
的所有者名称关联同样遵循该规则。

### 3.17 Agent 上下文提示词策略

Agent 上下文策略按入口用当前 `settings.agent_identify_rules` 规则识别出的规范 Agent 标识
（例如 `codex`、`dsh`、`codebuddy-code`、`openclaw`、`hermes`）改写发往上游的提示词上下文。
三个聊天入口的识别基于**提示词改写前**的原始请求体（按规则同时匹配请求头与提取的系统提示词，口径见 §3.7），
同一识别结果也写入用量记账的 `agent` 字段。`agent` 须为空串（全局
默认策略）或规范名（小写、仅 RFC 9110 产品 token 字符、不超过 64 字节），不要求能被某条规则
解析。策略在数据面对 `POST /v1/chat/completions`、`POST /v1/messages` 与
`POST /v1/responses` 生效，每个请求只改写一次，且发生在模型路由、token 预算估算、TPM
预留与护栏 `pre_call` 阶段之前——因此注入的文本对护栏可见。以下路由均要求管理面 token
（`auth.RequireAdmin`）。写操作先落库，再同步 Reload 当前实例的引擎快照；其它实例在 30 s
快照 TTL 内收敛。

匹配优先级：存在 Agent 专属行时只使用该行，其 `enabled=false` 表示完全不改写（不回落
到全局默认）；否则使用已启用的全局默认行。当所有识别规则均未命中或规则列表为空时，`agent` 为 `""`，只匹配全局默认策略。

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/admin/agent-context/policies` | 列表，按 `id` 升序，包裹为 `{"items": [...]}` |
| POST | `/admin/agent-context/policies` | 创建（201） |
| GET | `/admin/agent-context/policies/{id}` | 详情 |
| PUT | `/admin/agent-context/policies/{id}` | 局部更新；省略字段保持不变 |
| DELETE | `/admin/agent-context/policies/{id}` | 逻辑删除；返回 `{"ok": true}` |

**策略对象**（列表、详情、创建与更新响应共用）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `agent` | string | 规范名（小写、仅 RFC 9110 产品 token 字符、不超过 64 字节）；`""` 表示全局默认策略。 |
| `enabled` | bool | 创建时默认 `true`。 |
| `config` | object | 规范化后的策略配置（见下）。存储态非法时读接口退化为 `{}`。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

**`config.prompt.system`**：

| 字段 | 类型 | 说明 |
|------|------|------|
| `mode` | string | `keep`（默认）、`append`、`replace` 或 `clear`。 |
| `text` | string | `append` / `replace` 时必填且非空；`keep` / `clear` 时必须为空或省略。 |

**`config.prompt.user_message_suffix`**：追加到最后一条 `role=user` 消息的后缀（字符串内容
以 `\n\n` 拼接；内容分片数组追加一个 text 块）。省略或空串表示不追加。配置里的未知键一律
拒绝（`DisallowUnknownFields`）；`{}` 可接受并归一化为 `keep`。

以下三个可选名单同样严格校验：未知段与段内未知键返回 400，任一空字符串或纯空白项返回
400；重复项在落库前去除并保持首次出现顺序，省略的段不会出现在响应中。它们只裁剪发往
上游的上下文——网关不拦截、检查或审计模型调用，模型若在响应中伪造对已禁用工具的调用，
网关不会拒绝。

**`config.tools.disabled`**：要从上游上下文移除的工具规范名列表。精确匹配 Chat 的
`tools[].function.name` 与旧式 `functions[].name`、Anthropic 的 `tools[].name`、Responses
的 `function` / `custom` 工具名（带 `namespace` 的 Responses 工具按 `namespace + "__" + name`
匹配）。命中的工具定义及历史中成对的调用/结果一并移除，指向被禁用工具的 `tool_choice` /
`function_call` 也会被删除。

**`config.mcp.disabled_servers`**：要从上游上下文移除的 MCP 服务器名列表。精确匹配扁平工具名
`mcp__<server>__*`、Responses 的 namespace `mcp__<server>`，以及 `type: "mcp"` 工具的
`server_label`；命中的工具定义与历史项一并移除。

**`config.skills.disabled`**：要清理的 skill 名列表。只清理可安全定位的标记：
`<available_skills>` 内的目录行（``- `name`: description``）或 `<skill>...<name>name</name>...</skill>`
元素，以及完整的 `<skill_content name="name">...</skill_content>` 块；普通文字提及或格式不
完整的标记原样保留。清理后变空的文本块、消息或工具结果连同配对调用一起移除。

#### GET /admin/agent-context/policies

```json
{"items": [ /* 策略对象，按 id 升序 */ ]}
```

`items` 为 `[]`（不会是 `null`）。错误码：`401`、`403`、`500`。

#### POST /admin/agent-context/policies

| 字段 | 类型 | 必填 | 默认 | 说明 |
|------|------|------|------|------|
| `agent` | string | 否 | `""` | 规范名（ASCII 小写、仅 RFC 9110 产品 token 字符、不超过 64 字节），不要求能被某条规则解析；`""` 为全局默认。不合规返回 400。 |
| `enabled` | bool | 否 | `true` | |
| `config` | object | 是 | — | 落库前校验并归一化。 |

```bash
curl -X POST http://127.0.0.1:8080/admin/agent-context/policies \
  -H "Authorization: Bearer <ADMIN_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"agent":"codex","enabled":true,"config":{"prompt":{"system":{"mode":"append","text":"Follow the repository conventions."},"user_message_suffix":"Answer concisely."}}}'
```

响应 `201 Created`——策略对象。错误码：`400`（非法 JSON、未知字段、不支持的 mode 或
mode/text 不匹配、非法或过长的 agent，或该 agent 已存在策略：
`agent context policy already exists for this agent`）、`401`、`403`、`500`（存储错误，
或策略已落库但当前实例 Reload 失败：
`agent context policy saved, but this instance failed to reload: …`）。

#### GET /admin/agent-context/policies/{id}

响应 `200 OK`——单个策略对象。`400`（路径 id 非法）、`401`、`403`、`404`
（`agent context policy not found`）、`500`。

#### PUT /admin/agent-context/policies/{id}

局部更新；创建请求体的任一字段都可出现。省略字段保持当前值，显式零值（`enabled: false`）
照常生效。出现 `config` 时整体替换配置（传 `{}` 会归一化回 `keep`）；`agent` 也可修改，
只要仍然合法且唯一。响应 `200 OK`——更新后的策略对象。错误码同上。

#### DELETE /admin/agent-context/policies/{id}

逻辑删除——行保留并设置 `deleted_at`，因此之后可重新创建同一 `agent`。返回 `200 OK`
`{"ok": true}`。错误码同上。

### 3.18 提额申请

成员可申请追加当月额度，由管理员或申请路由到的分组管理员审批。申请单以用户行或项目行为目标，
记录提交时月度规则的 `unit`，并归属提交时所在的业务月（`YYYY-MM`）；上个月仍为 `pending` 的
申请单在读取时报告为 `expired`，不重写库内状态。

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/admin/quota-requests` | 列出当前账号可见范围内的申请单；可选 `status` 过滤 |
| POST | `/admin/quota-requests/{id}/approve` | 全额同意；请求体可选，携带审批备注 |
| POST | `/admin/quota-requests/{id}/reject` | 拒绝；请求体可选，携带审批备注 |

可见性：`admin` 可见全部申请单；`group_admin` 仅可见 `routed_group_id` 精确等于其当前绑定分组的
申请单（不展开子树）；范围外申请单与不存在同样响应。列表返回
`{"requests": [...], "platform_currency": "CNY"}`，`requests` 恒为数组。`status` 按派生状态过滤，
合法值为 `pending`、`approved`、`rejected`、`withdrawn`、`expired`；其他非空取值返回
`400 invalid status`。

`QuotaRequest` 对象（与用户面 §4.10 共用）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 申请单 ID。 |
| `target_user_id` / `target_type` / `target_name` | integer / string / string | 目标用户行或项目行（`user` \| `project`）及其名称（项目取项目名称）；目标行已删除时 `target_type` 与 `target_name` 均为空串（ID 保留），其他被引用对象已删除时名称回退为空串并保留 ID。 |
| `requester_user_id` / `requester_name` | integer / string | 提交申请的成员。 |
| `month` | string | 所属业务月（`YYYY-MM`）。 |
| `unit` | string | `token` 或 `cost`，取提交时的月度规则。 |
| `amount` | integer | 申请追加的额度（`unit=cost` 时为结算币种整单位）。 |
| `reason` | string | 申请原因（去首尾空白后最多 500 rune）。 |
| `status` | string | 派生状态：`pending`、`approved`、`rejected`、`withdrawn` 或 `expired`。 |
| `routed_group_id` / `routed_group_name` | integer / string | 路由到的审批分组（`0` 表示没有可用的分组管理员绑定，由站点管理员审批）。 |
| `approver_user_id` / `approver_name` | integer / string | 审批人；未决定时为 `0` / `""`。 |
| `approver_note` | string | 去首尾空白后的审批备注（最多 500 rune）；未决定或未填写时为空串。 |
| `created_at` | string | RFC 3339 时间戳。 |
| `decided_at` | string \| null | RFC 3339 决定时间；未决定时为 `null`。 |

approve 与 reject 接受可选 JSON 请求体 `{"note": "string"}`：空请求体或全空白等价无备注，备注
先去掉首尾空白再判长度。只有本月仍为 `pending` 的申请单可决定。approve 额外重查目标当前月度
规则：规则必须仍存在、有限额且 `unit` 与申请单一致，且 `limit + approved_amount + amount` 不超过
该单位上限。成功后写入 `approved` 或 `rejected`、审批人、去空白后的备注与决定时间，并写一条审计
（`action=update`、`resource_type=quota_request`，字段 `status` 与 `approver_note`）。已通过额度
此后由配额引擎计入该业务月（见 §2 的配额层级说明），不改写存储的规则本身。

错误：

| 状态码 | 文案 | 触发条件 |
|--------|------|----------|
| 400 | `invalid quota request id` | 路径 `id` 不是正整数。 |
| 400 | `invalid status` | 列表 `status` 不是上述五种派生状态之一。 |
| 400 | `invalid json body: ...` | 审批请求体不是合法 JSON。 |
| 400 | `note is too long` | 去首尾空白后的备注超过 500 rune。 |
| 403 | `insufficient role` | 调用者既不是 `admin` 也不是 `group_admin`。 |
| 403 | `cannot decide own quota request` | 审批人就是申请人本人。 |
| 404 | `quota request not found` | 申请单不存在或不在可见范围内。 |
| 409 | `quota request is no longer pending` | 库内状态已非 pending，或并发下已被他人决定。 |
| 409 | `quota request expired` | 申请单属于上一个月。 |
| 409 | `monthly quota rule changed` | 仅 approve：目标用户不存在，或月度规则被删除、改为不限或单位变化。 |
| 409 | `amount exceeds maximum allowed limit` | 仅 approve：申请额度已超出当前限额。 |

### 3.19 FinOps 成本告警与月度 Showback

本节所有自然日/自然月按业务时区计算（`-timezone`，默认 `Asia/Shanghai`；与配额窗口及计费一致）；
`_nanos` 字段为结算币种（`platform_currency`）的整数纳元（1 单位 = 1,000,000,000 纳元）。

#### 告警评估

网关启动时启动成本告警评估器：启动后立即评估一次，此后每 **5 分钟**评估一次（固定，不可配置）。
评估不在请求路径上发生：绝不阻塞数据面；任何读写失败只记 warning 并跳过该次评估，不发事件。
两类告警 `cost_burn_rate` 与 `cost_spike` 共用 §3.7 的全局设置，复用同样的
`alert.triggered` / `alert.resolved` 事件名（§8、§9「webhook 事件交付」）及与阈值告警相同的
站内通知/邮件通道。

**成本燃烧率告警（`cost_burn_rate`）**仅评估两个作用域的 cost 预算规则：

- 分组规则：`user_groups.global_token_quota_rules`，用量按整棵子树（本组及全部子孙）统计；
- 项目规则：`users.token_quota_rules`，按项目自身用量统计。

站点全局/默认规则（`settings.global_token_quota_rules`、`settings.default_token_quota_rules`）、
普通用户规则、分组 `token_quota_rules` 成员默认规则与密钥规则不参与评估。

只有单位为 `cost` 且 `limit > 0` 的规则参与，且仅在其窗口当前生效并带有结束时间时参与。项目
月度规则若存在已批准且符合条件的月度提额，使用提额后的 limit。已花金额为规则当前窗口
`[window_start, window_end)` 内 `count_toward_quota = true` 的用量行 `cost_platform_nanos` 之和。

窗口已过至少 **10%** 时才评估。命中条件为
`spent / budget >= (elapsed / total) × threshold_percent / 100`（整数比较），等价于
*预计期末花费 ≥ `budget × threshold_percent / 100`*，其中预计期末花费为 `spent × total / elapsed`
按整纳元截断。默认 90% 时，已花金额达到预算的「已过时间比例 × 90%」即触发。

状态按 `alert_key = cost_burn:<scope_type>:<scope_id>:<rule_index>`（下标为该作用域规则数组的
0-based 下标）按窗口保存：

- 首次命中写入 `active` 并发出 `alert.triggered`；同一窗口内条件持续满足不会重复通知。
- 后续评估不再命中时转为 `resolved` 并发出 `alert.resolved`；该窗口内保持 resolved，不再触发。
- 窗口切换时，旧窗口的 `active` 先按旧快照补发 `alert.resolved` 并删除旧状态行；新窗口重新开始。
- 规则或其作用域消失时，`active` 告警先补发 resolved 再删除状态行。

`alert.triggered` 与 `alert.resolved` 的载荷字段：

| 字段 | 类型 | 含义 |
|------|------|------|
| `kind` | string | `cost_burn_rate`。 |
| `rule` | string | `cost_burn:<scope_type>:<scope_id>:<rule_index>`。 |
| `scope_type` | string | `group` 或 `project`。 |
| `scope_id` | integer | 分组或项目 id。 |
| `scope_name` | string | 触发时的分组名或项目名。 |
| `currency` | string | 结算币种。 |
| `window` | string | 规则窗口模式（`day`、`month`、`year`、`custom`）。 |
| `window_start` / `window_end` | string | RFC3339 UTC 窗口边界。 |
| `triggered_at` | string | 首次触发的 RFC3339 UTC 时间。 |
| `value` | number | 预计期末花费（结算币种单位）。 |
| `threshold` | number | `budget × threshold_percent / 100`（结算币种单位）。 |
| `spent` | number | 当前已花金额（结算币种单位）。 |
| `threshold_percent` | integer | 触发时的阈值百分比。 |
| `spent_nanos` | string | 已花金额的整数纳元字符串。 |
| `projected_nanos` | string | 预计期末花费的整数纳元字符串。 |
| `budget_nanos` | string | 规则 limit × 1,000,000,000。 |

`alert.resolved` 保留触发快照的身份字段（同样的 `rule`、`scope_type`、`scope_id`、`scope_name`、
`window`、`window_start`、`window_end` 与原 `triggered_at`），增加 `resolved_at`（RFC3339 UTC）；
在因条件不再命中而 resolved 的路径下同时覆写当前数值字段（`value`、`threshold`、`spent`、
`threshold_percent`、`spent_nanos`、`projected_nanos`、`budget_nanos`）。因窗口切换或
规则/作用域消失产生的 resolved 没有当前数值，保留触发快照的数值字段，仅增加 `resolved_at`。

**单日成本突增告警（`cost_spike`）**覆盖所有活跃分组与项目（不论是否有预算）。目标日为业务时区
最近一个**已结束**的自然日；基线为目标日前连续 7 个完整自然日花费之和除以 **7**（分母固定）。
分组花费为子树汇总（本组及全部子孙），项目花费为自身用量；两者都只统计
`count_toward_quota = true` 的行。阈值优先取项目/分组的覆盖值（`cost_spike_multiplier`、
`cost_spike_min_amount`，见 §3.4/§3.5），未覆盖时继承全局设置。命中需同时满足：基线 `> 0`、
目标日花费**严格大于** `基线 × 倍率`、且目标日花费至少 `min_amount` 整货币单位
（`min_amount = 0` 表示无门槛）。基线为 0 永不触发。

状态按 `alert_key = cost_spike:<scope_type>:<scope_id>` 保存：

- 无状态行且命中：写入 `active` 并发出 `alert.triggered`。
- 连续命中：保持 `active` 不重复通知（只前移记录的指标日期）。
- 后续目标日不再命中：转为 `resolved` 并发出 `alert.resolved`。
- 已 resolved：同一或更早目标日不处理；仅在更晚目标日再次命中时重新触发。
- 实体消失：`active` 告警补发 resolved，然后删除状态行。

两类事件的载荷字段：

| 字段 | 类型 | 含义 |
|------|------|------|
| `kind` | string | `cost_spike`。 |
| `rule` | string | `cost_spike:<scope_type>:<scope_id>`。 |
| `scope_type` / `scope_id` / `scope_name` | string / integer / string | 同上。 |
| `currency` | string | 结算币种。 |
| `window` | string | 恒为 `day`。 |
| `window_start` / `window_end` | string | 目标日的 RFC3339 UTC 边界。 |
| `metric_date` | string | 目标日（业务时区 `YYYY-MM-DD`）。 |
| `triggered_at` | string | 首次触发的 RFC3339 UTC 时间。 |
| `value` | number | 目标日花费（结算币种单位）。 |
| `threshold` | number | `基线 × 倍率`（结算币种单位）。 |
| `baseline` | number | 7 天日均（结算币种单位）。 |
| `cost_nanos` | string | 目标日花费的整数纳元字符串。 |
| `baseline_nanos` | string | 7 天日均的整数纳元字符串（截断）。 |
| `multiplier` | number | 生效倍率。 |
| `min_amount` | integer | 生效最小金额（结算币种整单位）。 |

`alert.resolved` 保留触发快照的身份字段、`metric_date`、窗口与原 `triggered_at`，增加
`resolved_at`，并覆写当前数值字段（`value`、`threshold`、`baseline`、`cost_nanos`、
`baseline_nanos`、`multiplier`、`min_amount`）。因实体删除产生的 resolved 没有当前数值，只在
快照上增加 `resolved_at`。

**投递与通知。** 每次成功完成状态迁移后，评估器用上述载荷在带签名的 webhook 通道发出
`alert.triggered` / `alert.resolved`，并把同一载荷转成管理员的站内通知（配置 SMTP 时同时镜像
邮件）。成本告警通知使用独立标题：燃烧率为 `成本燃烧率告警：<项目|分组> <名称>` 与
`成本燃烧率告警恢复：<项目|分组> <名称>`，突增为 `成本突增告警：<项目|分组> <名称>` 与
`成本突增告警恢复：<项目|分组> <名称>`。燃烧率触发正文展示规则、预计期末花费、阈值（含阈值
百分比）、当前已花金额、窗口模式与窗口边界（结算币种）；突增触发正文展示规则、指标日期、目标日
花费、7 天基线、倍率与最小金额（不含计算得到的阈值）。恢复通知不含金额：只重复作用域、规则与
原 `triggered_at`，以及窗口（燃烧率为窗口模式与边界，突增为指标日期）。通知失败只记日志，
不影响状态迁移。

**关闭与停机。** `settings.cost_alert_enabled = false` 时两类评估都被整体跳过：不做状态迁移、
不发事件、不通知。已有状态行（含 `active`）保持不变，因此关闭不会补发 `alert.resolved`；重新
开启后从已存状态继续评估。showback 与覆盖配置不受影响。优雅停机时评估器先于 webhook 与通知
出口被停止；停止会在停机预算内等待评估循环退出，超时只记警告。

#### GET /admin/finops/showback

仅系统管理员可用的月度成本分摊（showback）报告。`group_admin` 及更低角色返回
`403 insufficient role`；缺少或无效凭据返回 401。

查询参数（按下列顺序校验；所有校验都在写出任何响应头之前完成）：

| 参数 | 类型 | 必填 | 默认值 | 说明 |
|------|------|------|--------|------|
| `scope` | string | 是 | — | `project` 或 `group`；其他值 → `400 scope must be project or group`。 |
| `period` | string | 否 | 当前业务月 | 业务时区 `YYYY-MM`；格式非法 → `400 period must be YYYY-MM`。默认账期与 `generated_at` 使用同一 `now`，因此二者总是一致。 |
| `format` | string | 否 | `json` | `json` 或 `csv`；其他值 → `400 format must be json or csv`。 |

数据库错误（500）在任何下载响应头写出前以 JSON 返回。

**JSON**（`application/json`，`format=json` 或省略）：`200 OK`

```json
{
  "scope": "project",
  "period": "2026-12",
  "period_start": "2026-11-30T16:00:00Z",
  "period_end": "2026-12-31T16:00:00Z",
  "generated_at": "2026-12-27T03:00:00Z",
  "currency": "CNY",
  "rows": [
    {"project_id": 7, "project_name": "team-a", "cost": "12.345678000"}
  ]
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `scope` | string | `project` 或 `group`。 |
| `period` | string | 解析后的 `YYYY-MM` 账期。 |
| `period_start` / `period_end` | string | 业务时区自然月转 UTC 的 RFC3339 时刻；区间为半开 `[period_start, period_end)`。默认 `Asia/Shanghai` 下月初对应前一天 16:00 UTC（如示例）。 |
| `generated_at` | string | 报告生成时间（UTC，RFC3339）。 |
| `currency` | string | `settings.platform_currency`。 |
| `rows` | array | 按 `scope` 为项目行或分组行；无数据时为 `[]`，不为 `null`。 |

行结构：

- `scope=project`：`{"project_id": uint, "project_name": string, "cost": string}` —— 成本非零的
  当前 `type=project` 项目，按 `project_id` 升序；`project_name` 为项目名。普通用户不出现。
- `scope=group`：`{"group_id": uint, "group_name": string, "parent_group_id": uint, "direct_cost":
  string, "subtree_cost": string}` —— 活跃分组按先序输出（根与同级按 `group_id` 升序；悬空父
  视为根，成环时按 `group_id` 顺序兜底）。仅当直属成本或子树成本非零时输出行；`direct_cost` 为
  本组直属用量，`subtree_cost` 含全部活跃子孙。`group_id = 0`、已删除分组及不在活跃树中的
  分组成本汇总为最后一行 `group_id = 0`、`group_name = "未归属"`、`parent_group_id = 0`、
  `direct_cost = subtree_cost =` 该汇总值，仅当汇总非零时追加。

金额为**固定 9 位小数的字符串**（结算币种，如 `"3.456789000"`），不是 JSON 数字。汇总覆盖窗口内
全部用量行（含 `count_toward_quota = false` 的行，即完整账本）。

**CSV**（`text/csv; charset=utf-8`，`format=csv`）：`Content-Disposition: attachment;
filename="showback-projects-<period>.csv"`（或 `showback-groups-<period>.csv`）。每行数据重复账期、
账期起止、生成时间与币种。

- 项目表头：`period,period_start,period_end,generated_at,project_id,project_name,currency,cost`
- 分组表头：`period,period_start,period_end,generated_at,group_id,group_name,parent_group_id,currency,direct_cost,subtree_cost`

| 状态码 | 条件 |
|--------|------|
| 200 | 报告（JSON）或 CSV 附件。 |
| 400 | `scope`、`period` 或 `format` 非法（文案见上；JSON 错误体，不写 CSV 响应头）。 |
| 401 | 未认证。 |
| 403 | 角色不足（`insufficient role`）：仅系统管理员可调用本端点。 |
| 500 | 数据库错误。 |

同一报告也可通过 `aigatectl finops showback`（`--scope`、`--period`、`--format`，见
[docs/CLI.zh-CN.md](CLI.zh-CN.md)）及 WebUI 的 `/ui/finops` 访问
（见 [docs/WEBUI.zh-CN.md](WEBUI.zh-CN.md)）。

### 3.20 Memory 身份绑定

把每个 AIGate 数据面密钥（`api_keys.id`）映射到 Memory Core 身份（user/team/agent/task），
供记忆注入与回流使用。**默认所有未单独绑定的 Key 都按属主用户自动映射**（`api_keys.user_id` →
`memory_user_mappings`，由网关在 `-memory=core` 且开启自动开通时后台补齐）；下方绑定仅作例外。
解析优先级为：`内部专用 Key 排除（最高）> enabled=false（关闭记忆）> enabled=true（覆盖）> 属主用户自动映射`；
全部未命中时本次请求 fail-open（不注入、不回流），并由网关投递后台开通。**删除绑定会恢复默认按用户映射
而非关闭记忆**，若要关闭某个 Key 的记忆请设 `enabled=false`。映射由管理员在此维护；数据面只经
进程内快照读取，因此写成功后在装配了记忆引擎的实例会立即刷新快照。删除 API Key 时会在同一事务内
级联逻辑删除其绑定。

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/admin/memory/bindings` | 列表，按 `id` 升序，包裹为 `{"items": [...]}` |
| POST | `/admin/memory/bindings` | 创建（201）；同一 `api_key_id` 已有活动绑定返回 409 |
| PUT | `/admin/memory/bindings/{id}` | 局部更新；省略字段保持不变；`api_key_id` 冲突返回 409 |
| DELETE | `/admin/memory/bindings/{id}` | 逻辑删除；返回 `{"ok": true}` |

**绑定对象**（列表、创建与更新返回；不含任何凭据或 token 字段）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 服务端分配。 |
| `api_key_id` | integer | 目标数据面密钥，必须指向存在且未删除的密钥。 |
| `memory_user_id` | string | Core `user_id`。 |
| `team_id` | string | Core `team_id`。 |
| `agent_id` | string | Core `agent_id`。 |
| `task_id` | string | Core `task_id`；空串表示不设置（更新时传 `""` 清空）。 |
| `enabled` | bool | 创建时默认 `true`；`false` 时该密钥不注入、不回流。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

字段校验（创建与更新共同遵守）：`memory_user_id`、`team_id`、`agent_id` 必填，trim 后非空、
不超过 128 字节、不含空白且不得包含 `|`；`task_id` 可空，不超过 128 字节且不得包含 `|`。
`api_key_id` 创建时必填且必须指向存在且未删除的 API Key。同一 `api_key_id` 只能有一条活动
绑定（软删后可重建）。违规输入返回 `400` 英文文案（如 `api_key_id is required`、
`api_key_id does not exist`、`<field> is required`、`<field> must be at most 128 bytes`、
`<field> must not contain '|'`、`<field> must not contain whitespace`、`invalid memory binding id`
或 404 的 `memory binding not found`）；同一 `api_key_id` 重复返回 `409`
`memory binding already exists for this api key`。

四条操作也可通过 `aigatectl memory-binding list|create|update|delete` 调用
（见 [docs/CLI.zh-CN.md](CLI.zh-CN.md)）。
### 3.21 管理助手（仅管理员）

管理助手是内置在网关中的管理助手，WebUI 提供右下角悬浮入口与独立页 `/ui/assistant`（见 [docs/WEBUI.zh-CN.md](WEBUI.zh-CN.md)）。其 API 共 11 条，全部位于 `/admin/assistant/` 且**仅 `role=admin` 可访问**：`group_admin` / `project_admin` 返回 `403 insufficient role`；同时接受 `aigate_session` Cookie（写操作须带 `X-CSRF-Token`）。会话与审批 ID 是不透明**字符串**（非整数）；其他管理员探测他人的会话/审批时一律返回 `404 assistant resource not found`，与不存在不可区分。

| 方法 | 路径 | 成功 | 用途 |
|------|------|------|------|
| GET | `/admin/assistant/config` | 200 | 配置、就绪判定、模型有效性与内部密钥状态（永远 200；无配置行时返回稳定默认值） |
| PUT | `/admin/assistant/config` | 200 | 保存完整配置（`enabled`、模型、阈值、超时、显式重建/接管） |
| GET | `/admin/assistant/sessions` | 200 | 当前管理员的会话分页（`page`、`page_size`） |
| POST | `/admin/assistant/sessions` | 201 | 新建会话（`title`、`mode`；空 `mode` 默认 `manual`） |
| GET | `/admin/assistant/sessions/{id}` | 200 | 会话详情：会话、消息投影、审批、审批卡片、活跃运行、有序消息时间线 |
| PUT | `/admin/assistant/sessions/{id}` | 200 | 改名或切换审批模式（下一运行生效） |
| DELETE | `/admin/assistant/sessions/{id}` | 200 | 取消活跃运行并软删会话（`{"ok": true}`） |
| POST | `/admin/assistant/sessions/{id}/messages` | 202 | 提交消息并启动运行：`{"run_id": "...", "mode": "..."}` |
| GET | `/admin/assistant/sessions/{id}/stream` | 200（SSE） | 活跃运行的实时/重连 `text/event-stream` 事件流 |
| POST | `/admin/assistant/sessions/{id}/cancel` | 200 | 取消活跃运行（幂等 `{"ok": true}`） |
| POST | `/admin/assistant/approvals/{id}/decision` | 200 | 批准/拒绝待决工具审批（`approve`、可选 `reason`、`secrets`） |

#### 配置、就绪判定与内部专用密钥

`GET /admin/assistant/config` 返回：

```json
{
  "enabled": true, "ready": true,
  "service_model_id": 1, "service_model_name": "assistant-chat", "service_model_valid": true,
  "reviewer_service_model_id": 0, "reviewer_service_model_valid": true,
  "risk_threshold": 80, "approval_timeout_seconds": 600,
  "internal_key": {
    "id": 3, "name": "管理助手（自动创建）", "prefix": "sk-ag-...",
    "owner_id": 1, "owner_username": "admin", "owner_enabled": true, "enabled": true,
    "expires_at": "2027-01-01T00:00:00Z", "status": "ready", "ready": true, "ready_reason": "..."
  },
  "updated_by": 1, "updated_by_username": "admin",
  "updated_at": "2026-12-28T12:00:00Z", "version": 1
}
```

（`ready_reason`、两个模型问题原因、模型名与 `expires_at` 为空/未设置时省略。）配置行缺失时返回稳定默认值（`enabled=false`、`service_model_id=0`、`reviewer_service_model_id=0`、`risk_threshold=80`、`approval_timeout_seconds=600`、`version=0`），永不 404。`ready` 仅在助手启用、助手/审查模型均有效、且内部密钥存在、启用、未过期、属主存在且启用、密文可解密并与存储的令牌哈希一致、绑定包含助手与审查模型时为 true；否则 `ready_reason` 说明原因。响应绝不包含内部密钥明文、密文或哈希。

`PUT /admin/assistant/config` 请求体是完整配置：

```json
{"enabled": true, "service_model_id": 1, "reviewer_service_model_id": 0,
 "risk_threshold": 80, "approval_timeout_seconds": 600, "rebuild_internal_key": false}
```

- `service_model_id` 必填，必须是启用中的 `chat` 服务模型；`reviewer_service_model_id` 为 0 表示与助手模型相同（此时仍须满足 chat 协议白名单），非 0 时可选启用中的 `mode=chat` 且候选协议集合包含 `openai-completions`（OpenAI Chat Completions）协议的服务模型，或启用中的 `mode=decisions` 且仅配置单一决策协议（`openai-decisions` / `systemone`）的服务模型（chat 协议集合不含 `openai-completions`、混合协议或其它不兼容模型返回 400）。
- `risk_threshold` 0–100、`approval_timeout_seconds` 30–1800；畸形 JSON、模型不存在/禁用/协议不符或越界数值返回 `400`（安全校验文案）；并发保存冲突返回 `409 assistant configuration was modified concurrently; reload and retry`。
- 启用助手时在同一事务内为当前操作管理员创建或原地重建内部专用 API Key，并同步绑定到助手与审查模型；当密钥不可用（已删除、停用、过期、属主停用、解密/哈希不匹配）或 `rebuild_internal_key=true` 时原地重建并归当前操作管理员所有（旧 token 立即失效）。保存失败整体事务回滚。
- `enabled` 默认 `false`（未配置模型并启用前功能关闭）。

**内部密钥**：名称为 `管理助手（自动创建）`，出现在普通密钥列表中；明文只以加密形式保存在 `assistant_config.internal_key_enc`（接口只返回前缀与状态，绝不回显明文）。模型调用以该密钥在进程内发起，用量同时记在密钥与属主名下：**用量计入属主配额；属主配额耗尽或属主被停用将导致助手不可用**。管理员可通过既有 `/admin/keys*` 接口编辑/停用/轮换/删除该密钥；轮换或停用后配置变为 `ready=false` 并给出原因，重新保存配置（或 `rebuild_internal_key=true`）即可修复；其他管理员可用 `rebuild_internal_key=true` 显式接管归属。

助手设置中的密钥面板只编辑密钥级限流；按模型限流（`model_rpm_limit` / `model_tpm_limit`）位于同一密钥资源上，在该面板保存时保持不变，仍通过既有 `/admin/keys*` 接口管理。助手用该密钥调用所选模型与审查模型，因此密钥级限流与对应模型的按模型限流都会生效。

#### 会话、运行与 SSE 生命周期

- `GET /admin/assistant/sessions` 仅列出当前管理员自己的未软删会话，按 `updated_at DESC, id ASC` 排序，返回 `{"sessions": [...], "total": N, "page": 1, "page_size": 50}`；`page` 默认 1、`page_size` 默认 50（上限 500），非法值返回 400（`invalid page` / `invalid page_size`）。每个会话项带 `last_message_preview`（最近一条 `user`/`assistant` 消息内容，脱敏、折叠空白并截断到 80 rune；无消息为空串）与 `pending_approval_count`（仍为 `pending` 的审批数），会话列表因此无需逐会话请求即可为所有已加载会话显示预览与待确认徽标。
- `POST /admin/assistant/sessions` 接受可选 `title`（脱敏并截断到 191 rune）与可选 `mode`（`manual`/`auto_review`/`full_auto`；省略/空值默认 `manual`）。每管理员未软删会话上限 200（`429 assistant session limit reached`）。标题为空时首条消息会自动生成脱敏且 ≤40 字符的标题。
- `PUT /admin/assistant/sessions/{id}` 接受可选的 `title` 和/或 `mode`（指针语义：未传保持原值，显式空/非法 `mode` 返回 400）；新模式在**下一次**运行启动时快照，已有活跃运行或待决审批保持原模式。`DELETE` 先取消活跃运行与待决审批，再软删会话。
- `GET /admin/assistant/sessions/{id}` 返回 `{"session": ..., "messages": [...], "approvals": [...], "cards": [...], "active_run": ..., "timeline": [...]}`；内嵌 `session` 与列表项一样带 `last_message_preview`/`pending_approval_count` 摘要。`messages`/`approvals`/`cards`/`timeline` 恒为数组（非 null），`active_run` 仅在存在活跃运行时输出且此时带 `last_event_seq`（见下文「消息时间线与游标」）。消息只投影脱敏后的 `user`/`assistant`/`tool` 历史（`tool_calls[].arguments`/`result` 为脱敏 JSON 值，`status` 为 `requested` 或 `completed`）；审批视图/卡片不含 `arguments_enc`、`args_sha256`、`admin_user_id` 或秘密值。创建/更新会话响应不计算摘要，两字段分别为 `last_message_preview: ""` 与 `pending_approval_count: 0`。
- `POST /admin/assistant/sessions/{id}/messages` 请求 `{"content": "..."}`（`content` 必填且 ≤16 KiB；空/空白/超限返回 400），成功返回 **202** `{"run_id": "run_...", "mode": "..."}`（仅这两个字段）。错误：不存在/越权 404；助手禁用或未就绪 409（`assistant is disabled` / `assistant is not ready`）；同会话已有活跃运行 409（`assistant run already active`）；每管理员 2 条/全站 16 条活跃运行上限 429（`assistant run limit reached`）；运行启动失败或内部错误 500（固定 `assistant run failed to start`）；停机中 503（`assistant service is shutting down`）。取消接口幂等（无活跃运行也返回 `{"ok": true}`），并取消待决审批。
- 运行生命周期：运行类型为 `running`，终止状态为 `completed`/`failed`/`cancelled`/`aborted`；等待审批时运行行仍为 `running`。租约 60 秒、每 15 秒续租；实例崩溃/重启后陈旧运行标记 `aborted`，待决审批置为过期；已批准未执行的审批标记 `aborted` 且**绝不会**自动执行。运行最长 30 分钟（`run_timeout`）；优雅停机时在途运行取消（`server_shutdown`）。
- 模型/工具调用：每次工具调用经受限进程内 mux，只暴露助手工具目录（不含 `/admin/assistant/*`、`/v1`、`/mcp`、`/a2a`、`/ui`、`/admin/import`）；模型调用仍经过数据面内部处理（护栏、Agent 上下文策略、配额/限流、路由缓存、用量记账、webhook 事件），但**不经过**外层请求日志/回调/metrics 中间件。
- **SSE 流**：`GET /admin/assistant/sessions/{id}/stream` 要求存在活跃运行（否则 `409 assistant session has no active run`）且会话属于当前管理员（否则 404）；每管理员最多 2 条并发 SSE 连接（第三条 `429 too many assistant streams`）。游标为查询参数 `after`（`int64`）或请求头 `Last-Event-ID`（`int64`），`after` 优先；只回放 `seq > cursor` 的事件，被采用的游标非整数时**在写 SSE 头之前**返回 400 JSON。成功响应头为 `Content-Type: text/event-stream`、`Cache-Control: no-cache, no-store`、`X-Accel-Buffering: no`；帧格式 `id: <seq>`（`secret_once` 不输出 `id`）、`event: <type>`、`data: <AssistantEvent JSON>`，每 15 秒输出 `: keepalive` 注释；写完 `done` 事件后关闭连接。客户端断开只取消订阅，绝不取消运行；SSE 头写出后的错误不再补写 JSON，而以 `error`/`done` 事件结束流。持久化事件按 run 内 `seq` 单调递增；`secret_once` 只投递当前在线订阅者，不落库、不占 `seq`、无 `id:` 行。
- `approval_required`/`approval_resolved` 事件与两个审批接口覆盖三档模式：`manual` 每个写操作/敏感读都需管理员在卡片确认；`auto_review` 由审查模型按风险分与阈值自动批准/拒绝；`full_auto` 自动批准所有写操作但仍在审批记录留痕（涉及秘密字段的操作与修改自身凭据在任何档位仍需人工确认）。批准后的操作在运行进程内执行，审批行记录 `pending`/`approved`/`denied`/`expired`/`cancelled`/`executing`/`executed`/`failed`/`aborted` 等状态。决策请求的 `secrets` 只对 `required_secret_fields`（由 OpenAPI `required` 推导）强制非空；仅出现在 `secret_fields` 中的字段是可选字段，留空即保持底层接口原有的“不修改”语义（例如更新用户时不填 `password` 不会修改密码）。
- **决策模型自动审查**：`auto_review` 档选中 `mode=decisions` 审查服务模型时，由该决策模型裁决每个待审批操作；其 predicate 概率 `p` 按 `risk_score = round(p*100)` 映射为 0–100 风险分，沿用既有 `risk_threshold`（风险分 ≥ 阈值拒绝）。概率缺失/越界、`refusal`、非 200、响应体非法、传输错误或超时等任何异常一律 fail-closed 拒绝；LLM 审查路径行为不变。

> **反向代理提示**：SSE 通过 `X-Accel-Buffering: no` 关闭代理缓冲。为了让对话界面及时收到审批卡片，代理读超时必须大于审批超时（`approval_timeout_seconds`，默认 600 秒），且单次运行最长可达 30 分钟；请为 `/admin/assistant/sessions/*/stream` 调大读/写超时并关闭响应缓冲。每 15 秒的心跳（`: keepalive`）用于保持空闲连接。**实时事件扇出仅在进程内生效**：运行只向连接在同一网关副本上的 SSE 订阅者推送实时事件。持久化事件在重连时可按 `after`/`Last-Event-ID` 从数据库回放，但同一对话的请求若分散到不同副本，实时文本增量与审批卡片不会及时出现，且不落库的 `secret_once` 明文无法送达。请为 `/admin/assistant/*` 配置会话粘性（sticky routing），使同一对话的消息、SSE、审批决策与取消请求落到执行其运行的实例。

#### 消息时间线与游标

- 会话详情新增 `timeline`（恒为数组，顺序即展示顺序）与活跃运行的 `last_event_seq`（本次详情快照对应的该 run 已持久化运行事件最大 `seq`；无事件为 0；解码失败被跳过的已落库事件不进入 `timeline` 但仍计入游标）。`timeline` 是后端权威的唯一顺序：覆盖用户消息、助手文本段、工具调用（内嵌审批卡、文件与结果）、兜底工具结果/审批/文件、错误与停止标记，运行中与已结束会话同构；旧的 `messages`/`approvals`/`cards` 字段输出保持不变（仅兼容旧消费者），前端只渲染 `timeline`。条目只含脱敏数据，绝不含 `secret_once` 明文、`arguments_enc`、`args_sha256` 或 `admin_user_id`。
- 条目公共字段为 `id`、`kind` 与可选 `run_id`；按 `kind` 取用额外字段（空值省略）：

| `kind` | 额外字段 | 说明 |
|--------|----------|------|
| `user_message` | `content` | 用户消息 |
| `assistant_text` | `content` | 助手一段文本（同一 run 内每次工具调用前后各成一段） |
| `tool_call` | `tool_call_id`、可选 `tool_name`/`operation`/`arguments`、`status`（`requested`/`completed`/`error`）、可选 `result`/`error`/`approval`/`files` | 一次工具调用的完整块：请求参数、内嵌审批、内嵌文件与结果 |
| `tool_result` | 可选 `tool_call_id`/`tool_name`/`result`/`error`、`status` | 仅用于无法挂到工具调用的孤立工具结果（兜底） |
| `approval` | `approval_id`、`approval` | 仅用于找不到对应工具调用的审批（兜底）；`approval` 与 `tool_call` 内嵌的 `{card, approval?}` 同结构 |
| `file` | `file` | 仅用于找不到对应工具调用的文件（兜底）；`file` 为 `FileReady` 结构 |
| `error` | 可选 `code`/`message` | 运行失败/中止的错误卡 |
| `stopped` | — | 运行被停止的标记 |

  `approval` 内嵌的 `card` 复用审批卡片安全视图、`approval` 复用审批安全视图；`files` 元素与 `file` 为 `FileReady` 结构（`operation`、`method`、`path`、可选 `query`/`filename_hint`；时间线条目不含 `tool_call_id`）。`arguments`/`result` 为脱敏后的 JSON 值。工具结果状态判定与 `tool_result` 事件一致：结果 JSON 是对象且 `ok === false` 且带 `error` 或 `status` 字段时 `status=error`、`error` 取脱敏后的 `error` 文本；否则为 `completed`（只带业务字段的 `{"ok":false}` 仍是 `completed`）。同一 `tool_call` 出现多条结果时以最后一条覆盖。
- 稳定 ID 规则（用于详情快照与 SSE 增量按 ID 合并去重）：

| 条目 | ID |
|------|----|
| 会话事件投影的 user_message / assistant_text | `msg:<session_event_id>:<choice_index>:user` / `msg:<session_event_id>:<choice_index>:text` |
| 活动 run 的流式文本段 | `run:<run_id>:text:<n>`，`n` = 1 + 该 run 已创建的 `tool_call` 条目数 |
| tool_call | `tc:<run_id>:<tool_call_id>`；`tool_call_id` 为空时历史为 `tc-ev:<session_event_id>:<choice_index>:<tool_call_index>`、活动 run 为 `tc-ev:<run_id>:<seq>` |
| 孤立 tool_result | `tr:<session_event_id>:<choice_index>`（活动 run 为 `tr:<run_id>:<seq>`） |
| 兜底 approval | `approval:<approval_id>` |
| 兜底 file | 活动 run 为 `file:<run_id>:<seq>`；历史为 `file:<session_event_id>:<choice_index>:<file_index>` |
| error | `run:<run_id>:error` |
| stopped | `run:<run_id>:stopped` |

  ID 在整个会话内唯一；异常数据导致重复时按出现顺序追加 `#<n>` 后缀兜底，正常路径严格按上表。同一 run 内相同 `tool_call_id` 的调用合并到同一条 `tool_call` 条目（更新字段而不新增）。
- 顺序与归位：
  - 全部 run 按 `(started_at, id)` 正序输出各自条目块。
  - 已结束 run 按会话事件行 ID 正序重建：`user` 产出 `user_message`；`assistant` 先产出非空 `assistant_text`、再按 `tool_calls` 顺序为每个调用产出 `tool_call`（`status=requested`，同 `tool_call_id` 合并更新）；`tool` 结果回填该 run 内最近一个匹配 `tool_call_id` 的 `tool_call`（写入 `result`/`status`/`error`/`files`），找不到则产出孤立 `tool_result`（其文件以紧跟其后的兜底 `file` 条目保留）。该 run 的审批按 `(created_at, id)` 挂载：优先挂到同 `tool_call_id` 且尚无审批的 `tool_call`；同一调用有多条审批或找不到工具调用时作为兜底 `approval:<id>` 紧跟该工具调用（找不到则追加在该 run 末尾、终态标记之前）。
  - 活动 run 块内先放该 run 的会话事件 `user` 消息（按事件行序）；其余只按该 run 的 run 事件 `seq` 正序重建（忽略该 run 在会话事件中已落库的 assistant/tool 消息，避免与 run 事件重复）：`message_delta` 追加到当前末尾的 `assistant_text`（否则新建 `run:<run_id>:text:<n>`）；`tool_call` 按 `tc:<run_id>:<tool_call_id>` 新建或更新已有条目；`tool_result` 按 `tool_call_id` 回填对应 `tool_call`（找不到则产出孤立 `tool_result`）；`file_ready` 按载荷的 `tool_call_id` 挂到 `tool_call.files`（按 `operation`+`method`+`path`+`query` 去重；找不到或无 `tool_call_id` 时产出兜底 `file:<run_id>:<seq>`）；`error` 保证 `run:<run_id>:error` 存在；`approval_required`/`approval_resolved`/`done` 不产生条目（审批经审批行挂载，状态以审批行当前值为准）。`secret_once` 不落库，构造器看不到也不进入 `timeline`。
  - 终态标记追加在该 run 末尾：`failed` 或带非空 `error_code` 的 `aborted` → `error`（`code`/`message` 取 run 行）；`cancelled` 或无错误码的 `aborted` → `stopped`；`completed` 不追加。
  - 无法归到任何 run 的会话事件（`requestID` 为空或找不到对应 run）按 `created_at` 与 run 的 `started_at` 混合排序，在对应时间点产出独立条目（消息 ID 仍为 `msg:<event_id>:...`）；找不到归属 run 的审批以兜底 `approval` 追加在时间线末尾（按 `(created_at, id)` 排序）。
  - 历史文件卡从会话事件的 `role=tool` 结果 JSON 重建：要求 `file_ready === true`、非空 `operation`/`path` 且存在 `query` 键；缺少 `query` 的旧结果不生成文件卡（避免生成丢失下载参数的错误链接）。活动 run 的文件卡来自带 `tool_call_id` 的 `file_ready` 事件。
- 会话详情刷新后，客户端以 `active_run.last_event_seq` 作为 SSE 的 `after` 游标，只叠加游标之后的事件，使详情快照与流式增量不重叠；刷新后游标前移，已纳入快照的事件不会重复应用。

#### SSE 事件类型与载荷字段

每个 `data:` 行是一个 `AssistantEvent`：

```json
{"id": 12, "run_id": "run_...", "type": "message_delta", "payload": {"content": "..."}}
```

| `event` / `type` | `payload` 字段 |
|------------------|----------------|
| `message_delta` | `content`（脱敏后的增量文本） |
| `tool_call` | `tool_call_id`、可选 `tool_name`、`operation`、`arguments`（脱敏 JSON 值）；按 `tool_call_id` 去重 |
| `tool_result` | `tool_call_id`、可选 `tool_name`、`result`（脱敏 JSON 值）、`status`（`completed`/`error`）、可选 `error`（脱敏截断） |
| `approval_required` | `ApprovalCard`：`approval_id`、可选 `session_id`/`run_id`/`tool_call_id`/`tool_name`、`mode`、可选 `source`、`operation`（`id`、`method`、`path`、`label`）、`target`（`resource_ids`、`query_target_ids`）、`changes`（`field`、可选 `from`/`to`/`sensitive`）、可选 `impact_label`、`destructive`、可选 `reason`/`raw_arguments`（已脱敏/掩码）/`masked_field_count`、可选 `secret_fields`/`required_secret_fields`（仅字段名；`secret_fields` 列出卡片可填写的全部秘密字段，`required_secret_fields` 只列必须填写的子集）、可选 `status`/`decided_by`、`risk_score`、可选 `risk_level`/`risk_threshold`、可选 `decided_at`/`executed_at`/`executed`/`http_status`、`expires_at`、`timeout_seconds` |
| `approval_resolved` | `approval_id`、`status`、可选 `outcome`（`approved`/`denied`/`expired`/`cancelled`/`executed`/`failed`/`aborted`）、可选 `decided_by`、`risk_score`、可选 `risk_level`/`risk_threshold`/`reason`/`decided_at`/`executed_at`/`executed`/`http_status`、`expires_at`；`card` 仅在 `full_auto` 自动批准时携带。同一个审批每次数据库状态迁移恰好发一次 resolved 事件 |
| `file_ready` | `operation`、`method`、`path`、可选 `query`/`filename_hint`（指向既有导出接口；模型不读取导出正文）、可选 `tool_call_id`（关联的工具调用 ID，前端据此把文件卡内嵌到对应工具调用块；时间线条目亦按此锚定） |
| `secret_once` | `values`（一次性明文映射；仅在线订阅者可见，不落库、不进模型上下文、无 `id:` 行、不进入 `timeline`）、可选 `tool_call_id`（关联的工具调用 ID，前端按 `${run_id}:${tool_call_id}` 把明文卡内嵌到对应工具调用块；缺省时回退到该 run 最后一个工具调用块） |
| `error` | `code`、`message`（脱敏，≤512 字符）。稳定 code 含 `rate_limited`、`quota_exceeded`、`model_auth_error`、`model_error`、`runner_error`、`run_timeout`、`lease_expired`、`server_shutdown`、`start_failed` |
| `done` | `status`（`completed`/`failed`/`cancelled`/`aborted`）；每次运行恰好发一次，写完即关闭 SSE |

完整 JSON schema 见 `docs/openapi.yaml`（`AssistantEvent` 及各载荷 schema、`AssistantApprovalCard`、`AssistantConfig`、`AssistantSessionDetail` 等）。

#### 错误码矩阵

所有错误使用统一 `{"error":{"message","type","code"}}` 错误体，`message` 为英文；404/409/429/503 使用固定文案，不回显包装的底层错误（详细原因仅记服务端日志）；`400` 保留服务层构造的安全校验文案（不含秘密值或 DB 内部细节）。

| 条件 | 状态码 | `message` |
|------|--------|-----------|
| `ErrConfigInvalid` / `ErrMessageInvalid` / `ErrSessionInvalid` / `ErrApprovalSecrets` / `ErrApprovalTooLarge` / `model.IsValidationError` | 400 | 安全校验文案（如 `invalid assistant configuration: service_model_id is required`、`approve is required`、`invalid after query parameter`） |
| `model.ErrAssistantNotFound`（不存在或越权） | 404 | `assistant resource not found` |
| `model.ErrAssistantConflict`（审批非 pending/已过期） | 409 | `assistant state conflict` |
| `assistant.ErrRunInProgress`（同会话活跃运行） | 409 | `assistant run already active` |
| `assistant.ErrServiceDisabled` | 409 | `assistant is disabled` |
| `assistant.ErrServiceNotReady` | 409 | `assistant is not ready` |
| `assistant.ErrNoActiveRun`（无活跃运行建流） | 409 | `assistant session has no active run` |
| `model.ErrAssistantConfigConflict` | 409 | `assistant configuration was modified concurrently; reload and retry` |
| `assistant.ErrRunLimitReached` / `ErrSessionLimitReached` / `ErrTooManyStreams` | 429 | `assistant run limit reached` / `assistant session limit reached` / `too many assistant streams` |
| `assistant.ErrShuttingDown` | 503 | `assistant service is shutting down` |
| `assistant.ErrRunStartFailed` | 500 | `assistant run failed to start` |
| 其它内部错误（含未配置/审批服务不可用） | 500 | `internal server error` |
| 凭据缺失/无效、用户禁用、角色非 `admin` | 401 / 403 | 标准鉴权文案（`missing or invalid bearer token`、`user is disabled`、`insufficient role`） |

`GET /admin/assistant/config` 配置行缺失时返回稳定默认值、永远 200（仅存储失败 500）。

#### 审计

所有 `/admin/assistant/*` 路由继承管理面审计包装；GET 与失败写请求不落行。字符串资源 ID 存入 `resource_name`，`resource_id=0`。

| 操作 | `resource_type` | `action` | `resource_name` | `changes` |
|------|-----------------|----------|-----------------|-----------|
| `PUT /admin/assistant/config` | `assistant_config` | `update` | `assistant_config` | 仅变化字段：`enabled`、`service_model_id`、`reviewer_service_model_id`、`risk_threshold`、`approval_timeout_seconds`、`internal_key_id`；适用时另含非敏感密钥标记：`internal_key_rebuilt`、`internal_key_rebuild_requested`、`internal_key_owner_id`（管理员 ID 前后值）、`internal_key_prefix_changed`、`internal_key_enabled_changed`、`internal_key_status`（状态前后值）、`internal_key_ready`（就绪前后值）。绝不记录密钥材料 |
| `POST /admin/assistant/sessions` | `assistant_session` | `create` | 新会话 ID | `title`、`mode`（`before=null`） |
| `PUT /admin/assistant/sessions/{id}` | `assistant_session` | `update` | 会话 ID | 仅本次请求给出的 `title`/`mode` |
| `DELETE /admin/assistant/sessions/{id}` | `assistant_session` | `delete` | 会话 ID | 无 |
| `POST /admin/assistant/approvals/{id}/decision` | `assistant_approval` | `update` | 审批 ID | 固定为 `approval_id`、`approve`（bool）、`status`；**不记录** `reason` 与 `secrets` |
| `POST .../messages`、`GET .../stream`、`POST .../cancel` | — | — | — | 显式跳过审计（`withoutAudit`） |

工具调用由执行器另行记录工具调用台账（`resource_type=assistant_tool_invocation`、`action=invoke`、`resource_name` 为操作 ID，操作人为当前管理员），不在这些 HTTP 审计行中。

#### 安全说明

- **秘密**：内部密钥明文永不返回（配置接口只暴露前缀/状态）；审批 `arguments_enc` 静态加密并在终态清空；审批 `secrets` 值绝不回显于决策响应、事件、审计行或日志；`secret_once` 明文只经在线 SSE 交付，不落库、不进入模型上下文、不进入详情 `timeline`。会话标题与原因均脱敏截断。
- **归属**：会话、审批与 SSE/详情流按当前管理员隔离；他人资源按 404 处理。SSE 断开不取消运行；切换会话模式不会绕过已有待决审批；审批执行前再次校验授权，缺少必要秘密字段或未知操作不会执行。
- **工具**：助手只能经受限进程内 mux 调用生成的工具目录内操作；`/admin/assistant/*`、`/v1`、`/ui`、`/mcp`、`/a2a` 与 `/admin/import` 不在该 mux 中。所有出站调用仍走数据面的 SSRF 与权限校验；助手无法调用自身接口修改配置。
- **数据暴露**：对话内容与工具结果会发送到所选助手模型上游，也可能到达审查模型或路由流程使用的决策/评判模型；若开启 tokenize 类护栏，内容可能按护栏现有 TTL 策略进入 tokenvault。助手发起的模型调用不经过外层请求日志/回调/metrics 中间件，但仍计入用量、配额与限流；用量记在内部密钥与属主配额上。
- **访问控制**：11 条路由全部仅管理员可用，数据面密钥不能调用；请使用 TLS 与标准 token/Cookie 防护。管理 token 与助手内部密钥均属凭据，`GET /admin/assistant/config` 是唯一暴露内部密钥前缀/状态的接口。
- **运维**：助手默认关闭（`enabled=false`）。SSE 需要代理关闭缓冲并放大读超时（见上方反向代理提示）。待决审批超过 `approval_timeout_seconds` 过期；进程重启后陈旧的已批准未执行审批按中止处理而非执行。

`aigatectl assistant ...` 命令见 [docs/CLI.zh-CN.md](CLI.zh-CN.md)，迁移、轮换与代理配置见 [docs/deploy.zh-CN.md](deploy.zh-CN.md)。

### 3.22 Agent 透明代理

Agent HTTPS 透明代理（由 `-proxy-addr` / `AIGATE_PROXY_ADDR` 配置的前向代理监听，见 [docs/deploy.zh-CN.md](deploy.zh-CN.md)）的管理面配置与 CA 下发接口。三条路由仅 `role=admin` 可访问：使用 `Authorization: Bearer <ADMIN_TOKEN>` 或 `aigate_session` Cookie（写操作须带 `X-CSRF-Token`）；`group_admin` 与 `project_admin` 访问返回 `403 insufficient role`。

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/admin/proxy/config` | 返回 `{"proxy_enabled": bool, "hosts": [{"host": "...", "action": "inspect"\|"tunnel"}]}`；`proxy_enabled` 反映本进程是否配置了代理监听，不随 `PUT` 改变 |
| PUT | `/admin/proxy/config` | 全量替换主机规则（`{"hosts": [...]}`），严格校验并归一化，返回同一 `ProxyConfig` 结构；非法输入返回 400 且不改库；写管理面审计记录 |
| GET | `/admin/proxy/ca` | 返回 CA 公钥证书 PEM（`200`，`Content-Type: application/x-pem-file`，`Content-Disposition: attachment; filename="aigate-proxy-ca.pem"`）；代理未启用或 CA 尚未生成时返回 `409 proxy is not enabled` |

**配置对象**：`proxy_enabled` 仅在本进程配置了代理监听地址（`-proxy-addr` / `AIGATE_PROXY_ADDR`，默认空即关闭）时为 `true`；代理禁用时仍可读取并预配置主机规则。`hosts` 恒为数组（无规则为 `[]`，不为 `null`），按保存顺序返回且 `host` 已归一化为小写。代理在每次 `CONNECT` 时从数据库重新读取规则，因此保存后立即对多实例生效；存储内容损坏或无法解析时按空名单处理（全部拒绝），绝不 fail-open。

保存时严格校验并归一化主机规则：`host` 去首尾空白并转小写，须为合法 DNS 域名（最长 253 字节；label 为 1–63 位 `a-z`、`0-9`、`-` 且首尾为字母数字），不接受 scheme、端口、通配符（`*`）、userinfo 或 IP 字面量；`action` 只能是 `inspect` 或 `tunnel`；同一 `host` 不得重复；最多 256 条。`hosts` 省略、`null` 或 `[]` 均清空全部规则。JSON 非法或任一规则不合法返回 `400` 英文校验信息（如 `invalid proxy host ...`、`invalid proxy action ...`、`duplicate proxy host ...`、`proxy hosts: at most 256 rules are allowed, got ...`）且不改库。

`action` 语义：`inspect` 使用网关 CA 签发的叶证书终结 TLS，并对四类推理入口做内容级审计与护栏；`tunnel` 仅经 SSRF 安全拨号做 TCP 盲转发，不终结 TLS、不采集内容。不在名单内的主机一律拒绝。CA 公钥证书只用于 `inspect` 主机的 TLS 终结；这些接口不暴露任何叶证书。

**CA 下载**：`GET /admin/proxy/ca` 返回网关根 CA 的公钥证书 PEM（`-----BEGIN CERTIFICATE-----` …），供企业通过 MDM/镜像下发或配置工具的自定义 CA 环境变量（如 `NODE_EXTRA_CA_CERTS`、`SSL_CERT_FILE`、`REQUESTS_CA_BUNDLE`，以工具实际支持为准）。接口只返回公钥证书；CA 私钥加密存储，没有任何导出通道。代理未启用或 CA 尚未生成时返回 `409`，错误体 message 为 `proxy is not enabled`。不支持 CA 轮换/吊销；更换 CA 需要重新分发给客户端。

`PUT /admin/proxy/config` 成功写管理面审计记录：`resource_type=agent_proxy`、`action=update`、`resource_name=agent_proxy`，`changes` 记录 `hosts` 的 before/after；`GET` 与被拒绝的写请求不写审计记录。三条接口分别对应 `aigatectl proxy config-get`、`aigatectl proxy config-update --data <json>` 与 `aigatectl proxy ca`（见 [docs/CLI.zh-CN.md](CLI.zh-CN.md)）。

## 4. 用户面

前缀 `/api/user/*`。任意启用用户 token（`user`、`group_admin`、`project_admin` 或 `admin`）均可访问；这些路由也接受
`POST /api/auth/login` 下发的 `aigate_session` Cookie（§4.8）。`user`、`group_admin` 与 `project_admin`
角色 token 被强制作用于本人数据（其中的 `user_id` 被忽略）；`admin` 角色 token 可用
`?user_id=` 指定其他用户。
只读配额 / 用量视图（`GET /api/user/quota`、`GET /api/user/usage/summary`、`dashboard`、`logs`、
`by-model`）例外：`group_admin` 可用 `?user_id=` 指定其绑定分组子树内（用户或项目所属分组）的
`role=user` 普通用户或 `type=project` 项目，
范围外返回 404、非法 ID 返回 400——该作用域口径只适用于 `group_admin` 的这些只读配额 / 用量视图；
`admin` 保持原有口径：用量视图中目标不存在返回 200 空数据（`GET /api/user/quota` 仍返回 404 `user not found`）；
`/api/user/keys` 等密钥接口保持原有口径。

**项目工作区**：`project_admin` token 可在接受该参数的端点上附加 `?project_id=<id>`——`GET /api/user/quota`、
四个 `/api/user/usage/*` 端点（`summary`、`dashboard`、`logs`、`by-model`）、`GET/POST /api/user/keys`、`/api/user/keys/{id}` 的全部方法（含 `/rotate` 与
`/usage`）、`GET/POST /api/user/quota-requests` 以及 `GET /api/user/models`——把目标属主从调用者切换为已绑定的项目。非数字或 0 返回
`400 invalid project_id`（空值视作未提供）；调用者角色不是 `project_admin` 返回 `403 insufficient role`；
未绑定、不存在或非项目目标返回 `404 project not found`。`?project_id=` 优先于 `?user_id=`；缺省时行为不变。
`GET /api/user/me` 与 `PUT /api/user/password` 不接受该参数，始终作用于调用者。`GET /api/user/projects`（§4.9）
列出已绑定项目。

### 4.1 GET /api/user/me

返回调用者身份，含显示名、分组名（未分组或分组已删除时为空串）与邮箱（未设置时为空串）。
Cookie 认证调用还会返回 `csrf_token` 供后续写请求使用；Bearer 调用省略该字段。
只读字段 `quota_unit` 返回全局预算计量单位（`token` 或 `cost`；存量空值按 `token` 返回），
供前端规则编辑器跟随 `settings.quota_unit`。

```json
{"id": 2, "username": "alice", "display_name": "Alice", "email": "alice@example.com", "role": "user", "group_id": 1, "group_name": "team-a", "quota_unit": "token"}
```

### 4.2 GET /api/user/quota

目标用户生效规则的逐条视图（经由个人规则 → 组默认成员规则 → 全局默认规则链解析；
组默认成员规则沿活跃祖先组链向根方向取第一个已配置组，`"[]"` 表示显式不限并终止回退）；
组/成员的配额上限（`member_token_quota_cap`）解析出的规则也追加在基础规则之后。
Org 档与组共享预算不在此视图内。

目标属主默认是调用者；`admin` 可用 `?user_id=` 指定其他用户，`project_admin` 可用带绑定校验的
`?project_id=` 指定项目（§4「项目工作区」）。响应的 `user_id` 是解析后的属主（项目工作区即项目 id）。
`group_admin` 也可用 `?user_id=` 指定其绑定分组子树内（用户或项目所属分组）的
`role=user` 普通用户或 `type=project` 项目，范围外返回
404、非法 ID 返回 400；其它角色忽略该参数。

| 字段 | 类型 | 说明 |
|------|------|------|
| `user_id` | integer | 解析后的目标用户。 |
| `usages[]` | array | 每条生效规则一项。 |
| `usages[].rule_index` | integer | 规则在解析集合中的序号。 |
| `usages[].mode` | string | `day`、`month`、`year` 或 `custom`。 |
| `usages[].limit` | integer | `-1` 表示参与窗口计算但不限用量。`unit=cost` 时是结算币种的整单位金额（上限 `9,223,372,036`，见 §3.10）。 |
| `usages[].unit` | string | `token` 或 `cost`，恒为字面量：没写 `unit` 的规则报 `token`。 |
| `usages[].used` | string | 当前窗口用量，十进制字符串（token 与 cost 统一为字符串）：`unit=token` 时为 token 数，`unit=cost` 时为平台结算币种**纳元**（1 单位 = `1e9` 纳元）。 |
| `usages[].active` | bool | 规则当前是否生效。 |
| `usages[].period_start` / `period_end` | integer \| null | 窗口起止（Unix 秒）；`end` 为 `null` 表示无终止。 |

```json
{
  "user_id": 2,
  "usages": [
    {"rule_index": 0, "mode": "day", "limit": 1000000, "unit": "token", "used": "25310",
     "active": true, "period_start": 1758038400, "period_end": 1758124800}
  ]
}
```

### 4.3 用量查询

`GET /api/user/usage/summary` 与
`GET /api/user/usage/by-model` 与管理面对应端点同源，但行级隔离：`user` / `project_admin` 角色 token
无论带什么 `user_id` 过滤都只能看到自己的用量。`GET /api/user/usage/logs` 保留分页与同样的行级隔离，
但返回下方所述的服务端模型安全视图。`GET /api/user/usage/dashboard` 提供个人看板维度聚合，
采用相同的行级隔离。`admin` token 可用 `?user_id=` 指定其他用户（缺省为本人），目标不存在时返回 200 空数据而非 404。
`group_admin` token 可用 `?user_id=` 指定其绑定分组子树内（用户或项目所属分组）的目标，四个端点
（`summary`、`dashboard`、`logs`、`by-model`）共用同一过滤逻辑：范围外返回 404、非法 ID 返回 400，
该作用域口径只适用于 `group_admin`，缺省 `user_id` 时仍为本人数据。

`project_admin` token 可在上述四个端点附加 `?project_id=`，把用量限定到已绑定的项目（请求中的
`user_id` 被忽略）；其他角色按 §4 的 `project_id` 错误处理。

| 端点 | 说明 |
|------|------|
| `GET /api/user/usage/summary` | 参数、响应及 `group_by=date` 缺失日期补齐语义均同 `/admin/usage/summary`（`group_by`、`start`/`end`、id 过滤）。 |
| `GET /api/user/usage/dashboard` | 个人看板维度聚合，按 `agent`（缺省）/ `key` / `service_model` / `work_dir` 分组；详见下文。 |
| `GET /api/user/usage/logs` | 只含计入配额记录的服务端模型安全视图，带 `page` / `page_size` 分页（时间倒序）；详见下文。 |
| `GET /api/user/usage/by-model` | 同 `summary`，但固定按 `model` 聚合；`group_by` 参数被忽略。 |

**个人看板（`GET /api/user/usage/dashboard`）** `group_by` 缺省 `agent`，只接受 `agent`、`key`、
`service_model`、`work_dir`，其他值返回 `400`（`group_by must be one of agent, key, service_model, work_dir`）。过滤参数为 `start` / `end`、`user_id`、`project_id`、
`group_id`、`api_key_id` 与 `service_model_id`。`provider_model_id` 不属于本端点契约，不参与看板
过滤（非法值仍由公共用量查询解析器返回 `400`）。只统计 `count_toward_quota = true` 的明细，口径与
额度合计及用量明细一致。响应含 `group_by`、`platform_currency`、`rows` 与 `totals`；金额均为平台结算
币种纳元，以十进制字符串（`cost_platform_nanos`）序列化。每行只携带选中的维度（`agent`，或
`api_key_id`，或 `service_model_id` 与 `service_model_name`，或 `work_dir`；选中的维度即使为空串或 0 也显式序列化），
以及 `request_count`、`prompt_tokens`、`completion_tokens`、`total_tokens`、`cost_platform_nanos`。
`service_model_name` 按服务端模型表解析，查不到为空串。行按 `cost_platform_nanos` 降序、同费用按
维度值升序。无匹配数据时 `rows` 为 `[]`、`totals` 全为 0。响应中绝不出现供应商模型 ID、供应商名称
或模型币种金额。

`group_by=work_dir` 按 `llm_usage_logs.work_dir` 聚合（沿用相同时间范围、id 筛选、配额计入口径与排序），
行的 `work_dir` 为识别出的工作目录路径；**空串表示未知目录**（历史用量行、未识别请求或无会话请求），
对应界面上的「未知工作目录」；空串维度行与其他维度一样显式序列化并参与排序。工作目录的抽取规则与
会话归属见 §3.7「工作目录规则（`agent_workdir_rules`）」。该维度**只服务 `/my` 个人看板**：不出现在
管理端看板、导出、用量明细或请求日志；不回填历史 `work_dir`（改动前的历史行恒为空串），且沿用
现有登录用户与行级隔离，不向其他用户暴露。

```json
{
  "group_by": "service_model",
  "platform_currency": "CNY",
  "rows": [
    {"service_model_id": 12, "service_model_name": "gpt-5", "request_count": 3,
     "prompt_tokens": 1200, "completion_tokens": 350, "total_tokens": 1550,
     "cost_platform_nanos": "1250000000"}
  ],
  "totals": {"request_count": 3, "prompt_tokens": 1200, "completion_tokens": 350,
             "total_tokens": 1550, "cost_platform_nanos": "1250000000"}
}
```

**个人用量明细（`GET /api/user/usage/logs`）** 只返回 `count_toward_quota = true` 的记录，每行恰为
17 个用户安全字段 `id`、`user_id`、`group_id`、`api_key_id`、`service_model_id`、
`service_model_name`、`agent`、`prompt_tokens`、`completion_tokens`、`total_tokens`、
`prompt_cache_read_tokens`、`prompt_cache_write_tokens`、`status_code`、`latency`、`currency`、
`cost_platform_nanos` 与 `created_at`。不再包含供应商侧字段 `provider_model_id`、`provider`、`model`、
`cost_vendor_nanos` 与 `count_toward_quota`。`service_model_name` 由 `service_model_id` 经服务端模型表
解析（查不到为空串），`agent` 按已配置的 `agent_identify_rules` 规则在记账时识别，`currency` 为当前平台结算币种。
既有过滤参数（含作为过滤参数的 `provider_model_id`）、`page` / `page_size` 分页、时间倒序与行级隔离
保持不变。`/admin/usage/logs`、`summary` 与 `by-model` 契约不变。

### 4.4 自助密钥

> **软删除**：本节资源的删除接口均为逻辑删除——行保留在库中（`deleted_at` 记删除时间），不是物理删除，可由运维恢复。

`/api/user/keys` 让用户自行签发与管理数据面密钥。四条护栏：

- **数量上限** —— `settings.user_key_limit`（默认 `5`；`0` = 不限）。超限返回
  `400 key limit reached (limit N)`。
- **模型范围** —— 新建或更新的密钥只能绑定成员有效白名单内的下游服务模型：属主的
  `users.allowed_model_ids` 与有效分组白名单（沿活跃祖先链取
  `user_groups.allowed_model_ids_cap ∩ user_groups.allowed_model_ids`）的交集。任一层为空
  表示不限制；所有层都为空时可绑定任意未删除的下游服务模型（无论是否启用）。新建密钥使用用户当前分组，
  更新密钥使用密钥自身的 `group_id` 快照。超出范围返回 `400 model not available for this user`；
  白名单存在但交集为空时返回 `400 no available models, please contact an administrator`。
  通配绑定（`service_model_id: 0`，即「所有模型」）在用户面可自助选择：Key 可调用的模型即属主的
  有效允许模型集合（成员未设置则落在所在组；组未设置则沿活跃祖先链回退到 Parent 组；均未设置时为
  全局全量已启用下游模型，含以后新增的模型），运行时仍按该集合收窄，不扩大范围。`0` 必须独占，
  混用正 ID 或重复返回 `400`；绑定项必须显式提供 `service_model_id`，缺失返回 `400 service_model_id is required`。
- **MCP 授权范围** —— 用户面可读 `mcp_servers`（§3.3），新建或更新时也只能选「该用户名下
  已有密钥已授予的服务器与工具并集」（用户级并集，不是全站级）。超出返回
  `403 mcp server not available for this user` 或 `403 mcp tool not available for this user`；
  请求在落库前整体校验，不会留下半更新。
- **Agent 授权范围** —— `agents`（§3.3）在新建或更新时也只能选「该用户名下已有密钥已授予的
  Agent 并集」（用户级并集，不是全站级）。超出返回 `403 agent not available for this user`；
  请求在落库前整体校验，不会留下半更新。

`project_admin` 可在全部密钥端点附加 `?project_id=`，操作已绑定项目名下的密钥。此时上述每条规则都以
项目为属主：数量上限按项目名下密钥计数，模型白名单按项目所在分组与 `allowed_model_ids` 计算，新建密钥
写入项目的 `user_id` / `group_id`；其他属主的密钥仍返回 `404 key not found`。项目的 `enabled` 标志
不影响该访问。

隔离：密钥不存在**或**不属于本人一律返回 `404 key not found`，避免通过 id 探测。

方法：`POST /api/user/keys`、`GET /api/user/keys`、`GET /api/user/keys/{id}`、
`PUT /api/user/keys/{id}`、`DELETE /api/user/keys/{id}`、
`POST /api/user/keys/{id}/rotate`。

密钥对象形状与管理面一致（§3.3）。`token` 仅在创建与 rotate 时返回。

#### POST /api/user/keys

| 字段 | 类型 | 必填 | 默认值 | 说明 |
|------|------|------|--------|------|
| `name` | string | 否 | `""` | |
| `max_tokens` | integer | 否 | `0` | `<= 0` 表示不封顶。 |
| `bindings` | array | 否 | 无 | `[{service_model_id}]`；正 ID 必须在成员有效白名单内（成员白名单 ∩ 分组白名单）；`[{service_model_id: 0}]` 单独表示「所有模型」（运行时按属主有效允许集合收窄）。每项必须显式提供 `service_model_id`，缺失返回 `400 service_model_id is required`；`0` 与正 ID 混用或重复返回 `400`。 |
| `mcp_servers` | array | 否 | 无 | `[{server_id, allowed_tools}]`；必须在已有密钥的授权并集内，`allowed_tools` 为空表示「该服务器全部工具」，但不得绕开已收窄的工具上限。 |
| `agents` | array | 否 | 无 | `[{agent_id}]`；必须在已有密钥已授予的 Agent 并集内。 |

`token_quota_rules`（密钥级配额）在用户面**只读**：接口会返回该字段，但用户面的写入会被忽略（仅管理员可配置密钥级配额）。

```bash
curl -X POST http://127.0.0.1:8080/api/user/keys \
  -H "Authorization: Bearer <USER_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"name": "my-key", "max_tokens": 4096,
       "bindings": [{"service_model_id": 1}]}'
```

响应 `201 Created` —— 带一次性 `token` 的密钥对象。

| 状态码 | 条件 |
|--------|------|
| 201 | 已创建。 |
| 400 | JSON 非法；已达数量上限；模型超出允许范围；无可绑定模型；绑定集合非法。 |
| 403 | `mcp_servers` / `agents` 超出用户级授权并集。 |
| 404 | 目标用户不存在。 |

#### GET /api/user/keys

```json
{"keys": [ /* 密钥对象，不含 token */ ]}
```

#### GET /api/user/keys/{id}

响应 `200 OK` —— 单个密钥对象（无 `token`）；不存在或非本人时 `404 key not found`。

#### PUT /api/user/keys/{id}

局部更新。

| 字段 | 类型 | 说明 |
|------|------|------|
| `name` | string | |
| `max_tokens` | integer | |
| `enabled` | bool | |
| `bindings` | array | 出现时整体替换绑定，并重新按模型范围校验；支持 `[{service_model_id: 0}]` 单独表示「所有模型」，规则同 POST。 |
| `mcp_servers` | array | 出现时整体替换 MCP 服务器授权，并重新按用户级并集校验；`[]` 清空。 |
| `agents` | array | 出现时整体替换 Agent 授权，并重新按用户级并集校验；`[]` 清空。 |

#### DELETE /api/user/keys/{id}

响应 `200 OK`：

```json
{"ok": true}
```

#### POST /api/user/keys/{id}/rotate

换发新的 `sk-ag-` 凭据，旧凭据立即失效。响应 `200 OK` —— 带一次性 `token` 的密钥对象。

#### GET /api/user/keys/{id}/usage

单个密钥的按日用量趋势（与 `/api/user/usage/summary` 同一套日聚合）。`user` / `group_admin` / `project_admin` 角色 token 只能查询自己名下的密钥（其余返回 `404 key not found`）；`project_admin` 携带 `?project_id=` 时可查询已绑定项目名下的密钥；`admin` 可用 `?user_id=` 查询任意密钥。

| 参数 | 类型 | 说明 |
|------|------|------|
| `start` / `end` | string | `YYYY-MM-DD`（业务时区，含首含尾）；两者都不传时默认**最近 30 天**。 |

```json
{
  "key_id": 3,
  "group_by": "date",
  "start": "2026-09-03",
  "end": "2026-10-02",
  "rows": [
    {"date": "2026-10-02T00:00:00Z", "prompt_tokens": 120, "completion_tokens": 40,
     "total_tokens": 160, "prompt_cache_read_tokens": 0, "prompt_cache_write_tokens": 0,
     "request_count": 1}
  ]
}
```

### 4.5 GET /api/user/models

返回当前用户可绑定的已启用下游服务模型：所在分组的有效白名单与成员 `allowed_model_ids`
的交集；两者均未配置白名单时返回全部已启用的下游服务模型。`project_admin` token 可附加
`?project_id=`，改为按已绑定项目（其分组与 `allowed_model_ids`）计算候选；其他角色按 §4 的
`project_id` 错误处理。除该参数外始终以当前身份为准（没有 `user_id` 参数）。

```json
{"service_models": [{"id": 1, "name": "gpt-4o"}]}
```

无可绑定模型时返回空数组；未认证返回 `401`。

### 4.6 PUT /api/user/password

修改当前用户密码。请求体：`{"current_password": "...", "new_password": "..."}`。新密码须为
8–128 字节且与当前密码不同。响应 `200 {"ok": true}`。

Cookie 认证调用保留当前会话并吊销该用户其它会话；Bearer 调用吊销该用户全部会话。密码与哈希
不会出现在响应中。Cookie 认证调用须携带 `X-CSRF-Token`。

| 状态码 | 条件 |
|--------|------|
| 400 | 当前密码缺失或不匹配（`invalid current password`）；新密码长度不合规（`password must be 8-128 bytes`）；新旧密码相同（`new password must differ from current password`）。 |
| 401 | 未认证。 |
| 403 | Cookie 认证请求缺少或不匹配 `X-CSRF-Token`（`invalid csrf token`）。 |

### 4.7 访问 token

用户访问 token（`gk-…`）用于管理面与用户面鉴权（§1）。token 属于本人，由本人在用户面管理；管理员无法读取或 rotate 其他用户的 token。

方法：`GET /api/user/token`、`POST /api/user/token`。

#### GET /api/user/token

返回当前用户是否已生成访问 token，响应 `200 OK`：

```json
{"has_token": true}
```

始终不返回明文或前缀。未认证返回 `401`；内部错误返回 `500`（`internal server error`）。

#### POST /api/user/token

为当前用户生成新的访问 token 并立即失效旧 token；重复调用等价于 rotate。明文只在本次响应中出现：

```json
{"token": "gk-…"}
```

Cookie 认证调用须携带 `X-CSRF-Token`。未认证返回 `401`；CSRF token 缺失或错误返回 `403`（`invalid csrf token`）；rotate 时数据库出错返回 `500`（`internal server error`）。

### 4.8 网页登录与会话

浏览器客户端使用会话 Cookie 而非 Bearer token 认证。`POST /api/auth/login` 为公开接口；
下发的 `aigate_session` Cookie 为 HttpOnly，`Path=/`、`SameSite=Lax`，有效期 24 小时，请求为
TLS 或携带 `X-Forwarded-Proto: https` 时附加 `Secure`。该 Cookie 仅被 `/api/user/*` 与
`/admin/*` 接受；数据面、MCP 与 A2A 路由仍只接受 API key。请求携带 `Authorization` 头时只按
Bearer 认证。

#### POST /api/auth/login

请求体 `{"identifier": "alice", "password": "..."}`，`identifier` 可为用户名或邮箱；兼容字段
`username`、`email` 在 `identifier` 为空时依次生效。邮箱先 trim 再小写后匹配，用户名不区分大小写。
账号不存在、未设密码、密码错误、账号被禁用统一返回 `401 invalid username or password`。登录按
IP（60 次/分钟）与 IP + 登录标识（10 次/分钟）限流，超限返回 `429 too many login attempts` 并带
`Retry-After` 头。成功后：

- `200` 响应体：`{"user": {"id": 2, "username": "alice", "display_name": "Alice", "email": "alice@example.com", "role": "user"}, "csrf_token": "..."}`。
- 响应头：`Set-Cookie: aigate_session=…`。

#### POST /api/auth/logout

吊销 `aigate_session` Cookie 对应的会话并清除 Cookie。该接口幂等：Cookie 缺失或已失效仍返回
`200 {"ok": true}`。合法会话须携带匹配的 `X-CSRF-Token`，否则返回 `403 invalid csrf token`。

#### OIDC 单点登录

OIDC 单点登录为可选能力，默认关闭，需管理员在设置中启用（见 §3.7）。启用需要
`oidc_issuer_url`、`oidc_client_id`、`oidc_client_secret` 与非空的 `public_base_url`（回调地址由
`<public_base_url>/api/auth/oidc/callback` 计算，先去掉 `public_base_url` 末尾 `/`；启用 OIDC 时
`public_base_url` 必须为不带路径的站点源地址，旧示例中带 `/ui` 的地址须先改为站点源地址），并可配置
`oidc_display_name` 作为登录按钮文案。启用 SSO 不会移除用户名/邮箱 + 密码登录，也不会改动既有
访问 token：已有密码的用户仍可调用 `POST /api/auth/login`，OIDC 登录不消费也不修改 API key 与
访问 token。OIDC 客户端访问 issuer 的 discovery、token 与 JWKS 端点时走与上游请求相同的 SSRF
防护出站路径；生产默认 `-allow-private-upstreams=false`，私网/回环 IdP 需显式开启
`-allow-private-upstreams=true`。

使用站点源地址 `public_base_url`（如 `https://aigate.example.com`）时，通知邮件追加 `/ui/...`
等 UI 路径，OIDC 回调地址追加 `/api/auth/oidc/callback`。`oidc_issuer_url` 须与 IdP 的 `issuer`
值逐字节一致（含末尾 `/`），discovery 按精确匹配校验。

##### GET /api/auth/providers

公开接口。返回 `200` 与 `{"oidc": {"enabled": <bool>, "display_name": "<配置的显示名>"}}`；
`display_name` 为已配置的显示名（未配置时为空串），未启用时被忽略。只暴露启用标记与显示名，永不
返回 issuer、client ID、密钥或回调地址。读取设置失败返回 `500 internal server error`。WebUI 登录页
调用该接口决定是否显示 SSO 按钮；请求失败时按未启用处理。

##### GET /api/auth/oidc/start

公开接口。按已保存设置发起授权码 + PKCE（S256）流程：

- 拉取 issuer 的 discovery 文档，生成一次性的 `state`、`nonce` 与 PKCE verifier。数据库
  `oidc_login_states` 行只存 `state` 的 SHA-256、nonce 与密封后的 verifier，10 分钟后过期；
  每次发起时尽力清理过期行。
- 下发登录流程绑定 Cookie `aigate_oidc_state`（值为 `state`，`HttpOnly`、`SameSite=Lax`、
  `Path=/api/auth/oidc`、`Max-Age=600`；请求为 TLS 或携带 `X-Forwarded-Proto: https` 时加
  `Secure`）。
- 返回 `302`，`Location` 指向 IdP 授权端点，携带 `response_type=code`、`client_id`、
  `redirect_uri`、`scope=openid email profile`、`state`、`nonce`、`code_challenge` 与
  `code_challenge_method=S256`。

`oidc_enabled` 为 false 时返回 `404 oidc login is not enabled`。按客户端 IP 限流每分钟 60 次，超限
返回 `429 too many requests` 并带 `Retry-After` 头（至少 1 秒）；限流后端异常时放行。discovery
失败、state/nonce/verifier 生成失败或写登录状态失败时统一 `302` 跳转 `/ui/login?sso_error=1`，
不暴露任何细节；读取设置失败返回 `500`。

##### GET /api/auth/oidc/callback

公开的浏览器回调地址。查询参数：`code`、`state`、`error`、`error_description`。处理顺序：

1. 校验 `state` 存在且与 `aigate_oidc_state` Cookie 常量时间相等；Cookie 缺失或不一致时不消费
   状态行，清除 Cookie 并 `302` 跳转 `/ui/login?sso_error=1`。
2. 立即清除绑定 Cookie，然后原子消费 `oidc_login_states` 行；不存在、已过期或已消费均按失败处理
   （防重放）。
3. 出现 `error` 或 `error_description`，或缺少 `code` 时按失败处理。
4. 打开保存的 PKCE verifier，按当前设置向 token 端点换取 token，并校验 ID Token（用 issuer
   JWKS 验签，以及 `iss`、`aud`/`azp`、`exp`/`iat`、`nonce` 与邮箱声明）。
5. 规范化邮箱声明（trim + 小写）；缺失或非法邮箱按失败处理，显式 `email_verified: false` 一律
   拒绝。
6. 按规范化邮箱复用既有账号或自动创建新账号（规则见下）。
7. 下发与密码登录一致的 `aigate_session` Cookie（`HttpOnly`、`Path=/`、`SameSite=Lax`、24 小时；
   请求为 TLS 或携带 `X-Forwarded-Proto: https` 时加 `Secure`），并 `302` 跳转 `/ui/`。

任何失败都只 `302` 跳转 `/ui/login?sso_error=1`、清除 `aigate_oidc_state`、不下发会话，并仅以日志
记录失败阶段与错误，绝不记录 `state`、`nonce`、`code`、`code_verifier`、token 或 `client_secret`。
登录页带 `sso_error=1` 加载时会显示一次性错误提示并移除该查询参数。

自动建号规则：

- 严格按规范化邮箱声明匹配账号；不存储也不使用 `sub` 声明；IdP 上报的邮箱发生变化时视为新账号。
- 命中既有账号仅在账号已启用且 `type=user` 时复用；其角色、分组、个人规则、限流、模型可见性、
  密码哈希与 token 均不被修改——既有 `admin` / `group_admin` / `project_admin` 用户保留原角色。
  已禁用账号或项目主体被拒绝（跳转错误页）。
- 新账号为 `role=user`、`type=user`、`group_id=0`、`enabled=true`，不设置密码与访问 token。用户名
  基础为邮箱本地部分（截断到 128 字节），被占用时依次追加 `-2`、`-3`、… 至 `-50`；显示名依次取
  `name` 声明、`preferred_username`、邮箱本地部分。并发首登造成同邮箱冲突时复用已落库账号。
- SSO 自动创建的用户 `has_password: false`，管理员可通过 `PUT /admin/users/{id}` 单独设置密码
  （仅凭邮箱存在的账号只需 `password` 即可）后才可密码登录；访问 token 仍是调用 API 的常规方式。

### 4.9 GET /api/user/projects

调用者角色为 `project_admin` 时返回其被绑定的项目列表（按项目 id 升序），其他角色返回空列表。
调用者只能看到自己的绑定；项目行已删除或不是 `type=project` 行的悬空绑定会被跳过。没有查询参数。
每个元素是项目的只读字段（字段含义同 §3.4 的项目对象，另有 `group_name`）：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 项目 id（即项目名下密钥的 `user_id`）。 |
| `name` | string | 项目名称。 |
| `group_id` | integer | 未分组时为 `0`。 |
| `group_name` | string | 分组名；未分组或分组已删除时为空串。 |
| `enabled` | bool | 项目是否启用。 |
| `token_quota_rules` | string | 项目级预算规则 JSON；`""` 表示未配置。 |
| `rpm_limit` / `tpm_limit` | integer | 项目整体速率上限（`0` = 不限）。 |
| `max_parallel_requests` | integer | 项目整体并发上限（`0` = 不限）。 |
| `allowed_model_ids` | integer[] | 下游服务模型白名单；`[]` = 不额外限制。 |
| `created_at` / `updated_at` | string | RFC 3339 时间戳。 |

```json
{"projects": [{"id": 7, "name": "team-a", "group_id": 2, "group_name": "dept-a", "enabled": true,
  "token_quota_rules": "", "rpm_limit": 0, "tpm_limit": 0, "max_parallel_requests": 0,
  "allowed_model_ids": [1], "created_at": "2026-12-25T00:00:00Z", "updated_at": "2026-12-25T00:00:00Z"}]}
```

### 4.10 提额申请

成员可为自己或已绑定 `?project_id=` 的项目（`project_admin`）申请追加当月配额、查看申请列表，
并撤回本人仍为 pending 的申请。申请按月生效：只有所属业务月为当前月且仍为 pending 的申请可被同意、拒绝或撤回；
跨月仍为 pending 的申请报告为 `expired`（对象与审批规则见 §3.18）。

| 方法 | 路径 | 说明 |
|------|------|------|
| GET | `/api/user/quota-requests` | 列出目标全部申请单及当月可提额资格 |
| POST | `/api/user/quota-requests` | 提交本月提额申请（201） |
| POST | `/api/user/quota-requests/{id}/withdraw` | 撤回本人的 pending 申请 |

GET 的目标解析同 §4.2（`admin` 可传 `?user_id=`，`project_admin` 可传已绑定的 `?project_id=`，
其他角色作用于本人）。创建只接受 `?project_id=` 并忽略 `user_id`：成员不能代他人提交。

GET 响应示例：

```json
{"requests": [{"id": 1, "target_user_id": 2, "target_type": "user", "target_name": "alice",
  "requester_user_id": 2, "requester_name": "alice", "month": "2026-12", "unit": "cost",
  "amount": 50, "reason": "Launch week traffic", "status": "pending",
  "routed_group_id": 3, "routed_group_name": "dept-a", "approver_user_id": 0,
  "approver_name": "", "approver_note": "", "created_at": "2026-12-25T00:00:00Z",
  "decided_at": null}],
 "monthly_increase": {"eligible": true, "unit": "cost", "limit": 150, "approved_amount": 50},
 "platform_currency": "CNY"}
```

`requests` 恒为数组。`monthly_increase` 描述目标当前业务月的资格且始终存在；`eligible` 为 `false`
时返回 `unit: ""`、`limit: 0`、`approved_amount: 0`：

| 字段 | 类型 | 说明 |
|------|------|------|
| `eligible` | bool | 月度规则是否存在且不为不限（无月度规则或规则为 `-1` 时为 `false`）。 |
| `unit` | string | 月度规则的 `token` 或 `cost`；`eligible=false` 时为空串。 |
| `limit` | integer | 基础月度上限加上 `approved_amount`（当前有效上限）；不可提额时为 `0`。 |
| `approved_amount` | integer | 该目标本月同单位已通过的提额额度合计；不可提额时为 `0`。 |

创建请求体：`{"amount": 50, "reason": "Launch week traffic"}`。

| 字段 | 类型 | 说明 |
|------|------|------|
| `amount` | integer（仅接受 JSON 整数） | 必填；正整数，且不超过当前可追加上限。 |
| `reason` | string | 去首尾空白后必填；最多 500 rune。 |

创建校验顺序：目标 → 请求体 → 月度规则（`target has no monthly quota rule` /
`monthly quota is unlimited`）→ `amount`（`amount must be positive` /
`amount exceeds maximum allowed limit`）→ `reason`（`reason is required` /
`reason is too long`）→ 同目标同月唯一 pending。成功返回 `201` 与新建的 `QuotaRequest`；其
`routed_group_id` 取目标分组链上最近的、绑定了申请人以外可用分组管理员的分组（没有则为 `0`）。

撤回仅允许申请人本人：申请不存在或非本人提交都返回 `404 quota request not found`；调用者当前
不再能访问目标（例如项目管理员已失绑）仍可撤回。只有本月 pending 的申请可撤回；成功返回 `200`
与状态为 `withdrawn` 的 `QuotaRequest`。

错误：

| 状态码 | 文案 | 触发条件 |
|--------|------|----------|
| 400 | `invalid project_id` / `403 insufficient role` / `404 project not found` | 项目选择器错误（见上文「项目工作区」）。 |
| 400 | `invalid json body: ...` | 创建请求体非法 JSON，或 `amount` 不是整数。 |
| 400 | `target has no monthly quota rule` | 创建：目标基础规则链没有月度规则。 |
| 400 | `monthly quota is unlimited` | 创建：月度规则限额为 `-1`。 |
| 400 | `amount must be positive` | 创建：`amount <= 0`。 |
| 400 | `amount exceeds maximum allowed limit` | 创建：`amount` 不满足当前限额与单位上限。 |
| 400 | `reason is required` / `reason is too long` | 创建：去空白后的原因为空或超过 500 rune。 |
| 409 | `a pending quota request already exists for this target this month` | 创建：该目标本月已有 pending 申请。 |
| 400 | `invalid quota request id` | 撤回：路径 `id` 不是正整数。 |
| 404 | `quota request not found` | 撤回：不存在或由他人提交。 |
| 409 | `quota request is no longer pending` | 撤回：库内状态已非 pending（或并发下已被决定）。 |
| 409 | `quota request expired` | 撤回：pending 申请属于上一个月。 |

### 4.11 通知

每个用户只能读取自己的通知；不提供管理员读取或管理他人通知的接口。调用者身份始终生效——
任何通知端点都不接受 `user_id` 或 `project_id` 选择器；标记已读以 `(id, user_id)` 联合约束：他人的通知与
不存在的通知统一返回 `404 notification not found`，不泄露存在性。Cookie 会话认证的写操作需要
`X-CSRF-Token`。

通知行独立于邮件存在。配置了 SMTP（见 §3.7）且收件人有有效账号邮箱时，同一条通知会同时镜像
发邮件：投递异步且带重试，发送失败不会删除或阻塞站内通知。未配置完整 SMTP，或收件人无有效
邮箱时，站内通知照常创建与使用，只是不发邮件。邮件状态仅内部记录，不经这些端点暴露。

通知对象：

| 字段 | 类型 | 说明 |
|------|------|------|
| `id` | integer | 通知 ID。 |
| `type` | string | 与事件类型同形的类型，如 `alert.triggered`、`alert.resolved`、`quota_request.submitted`。 |
| `title` | string | 标题。 |
| `body` | string | 纯文本正文（服务端生成的文案按原样展示）。 |
| `link` | string | 站内相对跳转路径（以单个 `/` 开头，不允许 `//`）；`""` 表示无链接。 |
| `read_at` | string 或 `null` | 已读时间（RFC 3339）；未读为 `null`。 |
| `created_at` | string | 创建时间（RFC 3339，UTC）。 |

#### GET /api/user/notifications

查询参数：`status` —— `all`（默认）或 `unread`；其他值返回 `400 invalid status`。分页沿用
统一约定：`page`（默认 1）与 `page_size`（默认 50，上限 500），非法值返回 `400`。结果按
`created_at` 倒序、`id` 倒序（新在前）。`total` 按 `status` 过滤后计数，`unread_count` 始终为本人未读总数
（与 `status` 无关，供页面与角标使用）。空列表时 `notifications` 为 `[]`（非 `null`）。
`400`、`401`、`500`。

```json
{
  "notifications": [
    {
      "id": 12,
      "type": "alert.triggered",
      "title": "告警触发：5xx 错误率",
      "body": "规则 5xx 错误率（error_rate）命中：当前值 3.50%，阈值 2.00%，窗口 5m，模型：全部模型",
      "link": "",
      "read_at": null,
      "created_at": "2026-12-25T02:00:00Z"
    }
  ],
  "total": 23,
  "unread_count": 3,
  "page": 1,
  "page_size": 50
}
```

#### POST /api/user/notifications/{id}/read

把本人的一条通知标记为已读并返回该通知；对已读通知重复调用幂等，返回同一对象。路径 id 非法
→ `400 invalid notification id`；不存在或非本人 → `404 notification not found`。Cookie 会话
认证调用需要 `X-CSRF-Token`（`403 invalid csrf token`）。

#### POST /api/user/notifications/read-all

把本人全部未读通知标记为已读并返回受影响数量：

```json
{"updated": 3}
```

没有未读时返回 `{"updated": 0}`。不写审计。Cookie 会话认证调用需要 `X-CSRF-Token`
（`403 invalid csrf token`）。

### 4.12 GET /api/user/agent-icons

返回全部已配置的自定义 Agent 图标（对应 OpenAPI `GET /api/user/agent-icons`），供前端在用量看板与列表中按规范
Agent 名称展示图标。**所有登录用户角色均可读取**：`admin`、`group_admin`、`project_admin`、`user`
（经 `auth.RequireUser` 鉴权，支持 `Authorization: Bearer …` 或网页登录会话 Cookie；`GET` 不要求 `X-CSRF-Token`）。
这是全局展示配置，不按用户隔离，也不做部门作用域裁剪；无请求体、无业务 query 参数。

数据读取优先使用本实例内存中的引擎图标快照（保存后本实例立即刷新，其他实例 30 秒内收敛），未装配快照提供者时
回读数据库；两种来源返回的 `profiles` 都**按 `name` 字典序升序排列**，且都是**非 `null` 数组**（无配置时为 `[]`）。
返回项只包含 `name` 与 `icon` 两个字段（均为 string），其中 `icon` 均为已落库的非空图标值（`builtin:<id>` 或
PNG data URI；空串图标项在保存时已被过滤，不会出现在响应中）。

响应 `200 OK`（OpenAPI schema `AgentProfilesResponse`，`type: object`，`required: [profiles]`）：

```json
{
  "profiles": [
    {"name": "hermes", "icon": "builtin:pi"},
    {"name": "openclaw", "icon": "builtin:codex"}
  ]
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `profiles` | array | Agent 图标配置数组（`AgentProfile` 列表，每项 `required: [name, icon]`）；恒为非 `null` 数组（无配置为 `[]`），按 `name` 升序排列。 |
| `profiles[].name` | string | 规范 Agent 标识（ASCII 小写规范名），用于与用量/看板中的 `agent` 字段匹配。 |
| `profiles[].icon` | string | 图标值：`builtin:<id>`（内置图标，后缀 1..40 位 `[a-z0-9-]`）或 `data:image/png;base64,...`（PNG data URI，解码后 8 B–32 KiB 且带 PNG 魔数，base64 ≤43000 字符）。 |

配套命令：`aigatectl self agent-icons`（使用用户面/管理面凭据调用同一 `GET /api/user/agent-icons` 接口）。

| 状态码 | 条件 |
|--------|------|
| 200 | 返回当前图标配置列表。 |
| 400 | 本接口无请求体、无必填 query 参数，正常调用不会触发 `400`（统一错误格式见 §9 附录）。 |
| 401 | 未认证：缺少或无效 Bearer token、用户已禁用（`missing or invalid bearer token` / `user is disabled`）或会话无效。 |
| 403 | 角色不足或 CSRF 校验失败时的通用拒绝码；本接口 `RequireUser` 允许全部四种登录角色且 `GET` 不校验 CSRF，正常不会因角色返回 `403`。 |
| 500 | 数据库查询失败（未走内存快照回读数据库出错时）。 |

## 5. MCP 面

MCP 面把管理面登记的上游 MCP 服务器聚合成带鉴权、密钥级授权与工具调用审计的下游
MCP 端点。路由始终注册；未登记任何上游服务器时列表为空。接入方式、三张表与保留期见
[docs/deploy.zh-CN.md](deploy.zh-CN.md)，能力说明、客户端接入示例与授权语义见
[docs/mcp.zh-CN.md](mcp.zh-CN.md)。

| 方法 | 路径 | 说明 |
|------|------|------|
| POST | `/mcp` | 聚合端点，Streamable HTTP JSON-RPC |
| GET | `/mcp` | 聚合端点的 SSE 流 |
| DELETE | `/mcp` | 结束会话 |
| GET | `/mcp/enabled` | 开关探测，免鉴权，只回 `{"enabled": true}` |
| POST | `/mcp/{name}` | 单服务器端点（Streamable HTTP JSON-RPC） |
| GET | `/mcp/{name}` | 单服务器端点的 SSE 流 |
| DELETE | `/mcp/{name}` | 结束会话 |
| GET | `/mcp/sse` | 旧版 SSE：建流 |
| POST | `/mcp/sse` | 旧版 SSE：消息回传（带 `?sessionid=`） |

静态路由比 `/mcp/{name}` 优先：`/mcp/enabled`、`/mcp/sse` 都命中自己的 handler；
`/mcp/a/b` 为 404。`GET /mcp/enabled` 只能返回布尔开关，不返回目录或授权信息。
`/mcp/sse/messages` **不注册**：旧版 SSE 的 `endpoint` 事件直接给出带 `?sessionid=` 的
回传 URL，客户端按该 URL POST 即可。

### 鉴权与授权

- 每个 MCP HTTP 请求（含带 session id 的 GET/POST/DELETE）都重新鉴权一次。取 token 时
  `x-api-key` 优先，回落 `Authorization: Bearer`；两者都是数据面密钥 `sk-ag-…`。
  缺失返回 `401 missing API key`，密钥不存在/禁用/过期，或其属主用户不存在/禁用返回
  `401 invalid API key`（不可区分），过期密钥同样发出一次 `key.expired` 事件。
- 准入后按 `api_key_mcp_servers` 计算本次可访问的服务器集合；停用/删除的服务器不在注册表内，
  不会被凭空造出来。聚合端点可用 `?servers=a,b` 或 `x-mcp-servers: a,b`（查询参数优先）
  **收窄**范围，绝不能扩大；`/mcp/{name}` 要求该 name 在授权集合内，否则
  `403 MCP server is not available to this key`。
  该收窄在每个走 `sk-ag-` 鉴权的 Streamable HTTP 请求上逐次重算（含带会话 id 的 GET/DELETE）。
  旧版 `/mcp/sse` 是例外：服务器集合在建流 GET 时确定，之后逐请求与当前授权求交，SSE POST
  不接受这两个参数；收窄也不作用于单服务器端点 `/mcp/{name}`。
- 密钥级 `allowed_tools` 再收窄工具：`[]` 表示该服务器全部工具。服务器级
  `tool_denylist` 优先于 `tool_allowlist`，两者对所有密钥生效，不能被密钥授权绕过。
- 会话与建连时的密钥绑定：旧版 SSE 用别人 `sessionid` POST 返回 `401`；Streamable HTTP
  复用别人的 `Mcp-Session-Id` 返回 `403 session does not belong to this key`，都不得复用
  别人的工具范围。

工具名 = `{prefix}-{tool}`，`prefix` 取服务器 `alias`（空则 `name`），工具目录默认缓存 60 秒（上游 TTL 提示更短时取更短者）并在
管理面写操作后失效。`tools/list` 只列该密钥可见的工具；`tools/call` 传未授权工具名返回
JSON-RPC `-32602`，上游不可用/超时/凭据停用返回 `-32603`（不回落到其他凭据）。工具目录总数
超过 2000 时截断并在 `_meta["aigate/truncated"]` 标记。

每个请求生成一个 32 位十六进制 `X-AIGate-Request-Id` 响应头，与 `mcp_tool_calls.request_id`
对账。审计表只记元数据（会话 id、密钥/用户/分组 id、服务器、工具名、请求/响应字节数、
`is_error`、`error_kind`、`latency_ms`），**不记工具调用正文，也不记任何凭据明文**；
`error_kind` 是封闭枚举：`""`、`upstream_timeout`、`upstream_unreachable`、`upstream_error`、
`invalid_arguments`、`tool_not_found`、`forbidden`。写入异步、队列满即丢弃计数，绝不阻塞
MCP 请求；保留期由 `-mcp-call-retention-days`（默认 30，`0` = 永久保留）控制。

## 6. 健康检查

### GET /healthz

无需鉴权。

响应 `200 OK`：

```json
{"status": "ok"}
```

## 7. 构建信息

### GET /version

无需鉴权。返回当前运行二进制的构建与启动身份，以及本实例开启的可选功能开关，供运维核对一次部署实际服务的是哪份代码、哪个 commit，并供 WebUI 隐藏未启用的功能入口。
响应不含任何配置值、依赖或内部端点清单信息。

响应 `200 OK`：

```json
{
  "version": "v0.1.0",
  "commit": "b5744933e2f316b6d50f780ed7f7c7fb1cb87dcc",
  "build_time": "2026-11-23T03:49:23Z",
  "dirty": true,
  "go_version": "go1.27.5",
  "started_at": "2026-11-23T05:56:29Z",
  "features": {
    "request_logs": true
  }
}
```

未启用请求日志插件时，`features` 为 `{"request_logs": false}`。

| 字段 | 含义 |
|------|------|
| `version` | 构建期注入的字符串（`-ldflags`），未注入时回落到编译内置默认值。`make build` 注入的是 `git describe --tags --always --dirty`（例如 `v0.1.0-59-g6d75021-dirty`），**不是**严格 SemVer，不要按 SemVer 解析。 |
| `commit` | 完整 git commit；优先取注入值，其次取 Go 工具链写入的 VCS 元数据，都没有时为 `unknown`。 |
| `build_time` | 构建（即 commit）时间，RFC3339 UTC；不可得时为 `unknown`。 |
| `dirty` | 构建时工作区是否有未提交改动；为 `true` 说明该二进制不对应任何 git commit。只对直接在工作区构建出的二进制有意义：Docker 与 CI 构建复制的是干净树，恒为 `false`。 |
| `go_version` | 编译所用的 Go 工具链版本。 |
| `started_at` | 进程启动时间，RFC3339 UTC；未记录时为 `unknown`。 |
| `features` | 本实例可选功能开关对象。 |
| `features.request_logs` | 请求日志插件是否启用（`-request-log` 非 `none`、`/admin/request-logs` 路由已注册时为 `true`，否则为 `false`）。WebUI 据此隐藏请求日志入口，直接打开 `/ui/request-logs` 时显示未启用提示。 |

## 8. Prometheus 指标

### GET /metrics

**鉴权。** 默认经 `auth.RequireAdmin` 要求 admin 访问 token
（`Authorization: Bearer <gk-…>`），缺失或非法时返回 401 与统一的 `ErrorResponse`。
`-metrics-public=true` / `AIGATE_METRICS_PUBLIC=true` 显式放开为免鉴权，供内网 scrape；
此时应只监听内网地址或由 ingress 限制来源（见 `deploy.md`）。`aigatectl metrics`
携带 admin token 请求该端点，并把响应体原样写到 stdout。

**Content-Type。** Prometheus 文本格式（`text/plain; version=0.0.4; charset=utf-8`），
同时注册 Go runtime 与 process collector；未开启 OpenMetrics 变体，不按 `Accept` 协商，
没有 JSON 响应体。

**口径。** 只暴露**本实例**的指标，集群级聚合由 Prometheus 侧按实例求和完成
（示例见 `prometheus-alert-rules.yaml`）。标签只保留低基数维度（`endpoint`、`model`、
`provider_model`、`status_code`、`outcome`、`kind`、`rule`），不含凭据、token、请求 ID、
用户标识与上游地址；标签值由 exposition 库转义，按标签维度取值上限 1000，
超限归入 `overflow` 序列。

| 指标 | 类型 | 标签 | 含义 |
|------|------|------|------|
| `aigate_requests_total` | counter | `endpoint`、`status_code` | 推理入口请求数，按客户端可见状态码分类。 |
| `aigate_request_duration_seconds` | histogram | `endpoint` | 请求墙钟耗时；流式即整条 SSE 生命周期。 |
| `aigate_inflight_requests` | gauge | `endpoint` | 当前在途请求数。 |
| `aigate_tokens_total` | counter | `endpoint`、`model`、`kind` | token 计数；`kind` 为 `input` 或 `output`。 |
| `aigate_cost_nanos_total` | counter | `endpoint`、`model` | 站点唯一结算币种的纳元金额计数（不带币种标签）。 |
| `aigate_upstream_requests_total` | counter | `provider_model`、`outcome` | 上游尝试数；`outcome` 为 `success`、`failure` 或 `neutral`。 |
| `aigate_upstream_duration_seconds` | histogram | `provider_model`、`kind` | 上游尝试延迟；`kind` 为 `ttft` 或 `total`。 |
| `aigate_alert_state` | gauge | `rule` | 内置阈值规则处于告警态为 1，恢复后为 0。 |
| `aigate_alerts_triggered_total` | counter | `rule` | 内置告警触发次数的单调计数。 |

`endpoint` 是推理入口的有限枚举（`/v1/chat/completions`、`/v1/messages`、
`/v1/responses`、`/v1/embeddings`、`/v1/rerank`、`/v1/images/generations`、`/v1/images/edits`、
`/v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/decisions`、`/v1/systemone`），不含 `/v1/models` 与 Responses 生命周期路由。
`model` 为下游对外服务模型名（与 `request.completed` 的 `model` 同口径），
`provider_model` 为上游展示名。重试/回退会产生多次 `aigate_upstream_requests_total`
增长，但 `aigate_requests_total` 只增长一次。

响应示例（节选）：

```text
# HELP aigate_requests_total 按客户端可见状态码统计的推理入口请求数。
# TYPE aigate_requests_total counter
aigate_requests_total{endpoint="/v1/chat/completions",status_code="200"} 42
# HELP aigate_alert_state 内置阈值规则状态（0/1）。
# TYPE aigate_alert_state gauge
aigate_alert_state{rule="error_rate"} 0
```

### 告警事件

内置阈值评估（`-alert-config` / `-alert-config-file` 配置）复用既有带签名的 webhook
事件出口，新增两种事件类型：`alert.triggered`（规则条件命中、状态机进入 active）与
`alert.resolved`（条件恢复）。`data` 载荷只含结构化字段。告警只按全站 5m 窗口评估，
带 `model` / `provider_model` 的规则在启动期被拒绝，因此 `model` 字段本期恒为空：

| 字段 | 含义 |
|------|------|
| `rule` | 告警配置里的规则名。 |
| `kind` | `error_rate`、`slow_request`、`latency` 或 `upstream_failure_rate`。 |
| `value` | 与阈值比较的实测值。 |
| `threshold` | 规则配置的阈值。 |
| `window` | 评估窗口（`slow_request` 按单次请求即时判定，无窗口）。 |
| `model` | 本期恒为空，不支持按模型过滤。 |
| `instance` | 发出事件的进程稳定标识。 |
| `triggered_at` | 触发时间，RFC3339。 |

载荷不含请求内容、凭据、token、客户数据与上游地址。可用 `/admin/webhooks` 的
`event_types` 精确订阅，并在 `/admin/webhooks/{id}/deliveries` 查投递记录；签名与
「至少一次」投递语义同 §9「webhook 事件交付」。触发时 `aigate_alert_state{rule}`
翻转为 1，`aigate_alerts_triggered_total{rule}` 递增。

成本告警（§3.19）复用这两种事件类型，`kind` 为 `cost_burn_rate` 或 `cost_spike`，载荷字段
（作用域、金额、窗口）不同，逐字段见该节；上述指标只针对内置阈值规则生效。

## 9. 附录

### 状态码汇总

| 状态码 | 出现位置 | 含义 |
|--------|----------|------|
| 200 | 全部层面 | 成功；`DELETE` 返回 `{"ok": true}`。 |
| 201 | 管理面写接口（models、credentials、keys、users、groups、webhooks、mcp servers、Agents、管理助手会话）与用户面密钥创建 | 资源已创建。 |
| 400 | 全部层面 | 请求体格式错误、路径 id 非法，或字段/业务校验失败；自定义透传另含 `unknown model`、`model not allowed for this key`、`no available upstream model for this model`、`model is required`，以及自定义计价快照纠错 `custom pricing does not support correction`；Tools 代理另含 `provider not configured or does not support tools`。 |
| 401 | 全部层面 | 凭据缺失、格式错误、不存在或已禁用。 |
| 403 | 管理面 / 用户面 / MCP 面 / A2A 面 | 管理面：凭据有效但角色不是 `admin`；用户面：`mcp_servers` / `agents` 超出用户级授权并集；MCP 面：服务器未授权或会话不属于该密钥；A2A 面：密钥未被授予该 Agent。 |
| 404 | 管理面 / 用户面 | 目标资源不存在（或不属于本人）。 |
| 409 | 管理面 | 凭据仍被模型、MCP 服务器或 Agent 引用，无法删除；MCP 服务器名称/前缀重复；Agent 名称重复；同一 `effective_at` 的价目或汇率已存在；管理助手状态冲突（同会话活跃运行、禁用/未就绪、无活跃运行、审批非 pending/已过期、并发配置更新）——见 §3.21。 |
| 429 / 403 | 数据面 | 配额超限；确切状态码由 `-quota-exceeded-status` 决定（默认 `429`），并带 `Retry-After` 头。响应体带 `unit`（`token` / `cost`），金额规则另带 `currency`（§3.10）。 |
| 429 | 管理面 | 管理助手并发/会话/流上限：`assistant run limit reached`、`assistant session limit reached`、`too many assistant streams`（§3.21）。 |
| 429 | 数据面 | 限流或并发超限（`/v1/chat/completions`、`/v1/messages`、`/v1/responses`、`/v1/embeddings`、`/v1/images/generations`、`/v1/images/edits`、`/v1/audio/speech`、`/v1/audio/transcriptions`、`/v1/rerank`、`/v1/tools/search`、`/v1/tools/fetch`、`/{provider}/v1/tools/search`、`/{provider}/v1/tools/fetch`）；**恒为** `429`，与 `-quota-exceeded-status` 无关，带 `Retry-After`（秒，≥ 1；并发拒绝为 1）。`/v1/responses` 用官方 Responses 错误体，chat 用 OpenAI 风格错误体，`/v1/messages` 用 Anthropic `rate_limit_error` 信封（§2「429 限流」）。Tools 代理使用 Org/用户/密钥级桶与并发上限（无密钥 × 模型桶与上游桶，§2「DeepSeek Tools API 代理」）。 |
| 500 | 全部层面 | 内部错误。 |
| 503 | 数据面 / 护栏测试接口 / 管理助手 | 数据面：`fail_closed` 护栏失败（`guardrail_unavailable`）、护栏引擎不可用、自定义透传转发前没有生效的 `custom-passthrough` 价目（`custom route pricing is not configured`，§3.10），或 Tools 代理转发前无生效 `per_call` 价目（`tools pricing is not configured`）；管理助手服务停机中（`assistant service is shutting down`，§3.21）。 |
| 502 | 数据面 / 管理面 | 数据面：上游连接失败、上游响应无法转换，或自定义透传 / Tools 代理缺少可用上游凭据（`upstream credential unavailable`）/ 上游请求失败（`upstream request failed`）。管理面：Agent 卡片的发现或刷新失败。 |

### 鉴权失败语义：401 vs 403

| 条件 | 状态码 | `message` |
|------|--------|-----------|
| 头缺失、非 `Bearer …`，或 token 不存在 | 401 | `missing or invalid bearer token` |
| token 有效但用户被禁用 | 401 | `user is disabled` |
| token 有效、用户启用，但角色不允许 | 403 | `insufficient role` |

数据面上，未携带凭据返回 `401 missing API key`；「密钥不存在」「密钥被禁用」与
「密钥所属用户被禁用或不存在」不可区分，均返回 `401 invalid API key`。`/v1/messages` 上同类情形
返回 `401` 且 `error.type = authentication_error`。`/custom/{name}*` 取 `x-api-key`（优先）或
`Authorization: Bearer`，同样返回 `401 missing API key` / `401 invalid API key`。

MCP 面沿用 `401 missing API key` / `401 invalid API key`，并增加
`403 MCP server is not available to this key` 与 `403 session does not belong to this key`；
用户面越权自授 MCP 服务器/工具返回 `403 mcp server not available for this user` /
`403 mcp tool not available for this user`。MCP 会话内发生的工具错误走 JSON-RPC 错误码
（`-32602` / `-32603`），不是 HTTP 状态码。

A2A 面沿用 `401 missing API key` / `401 invalid API key`（401 带 `WWW-Authenticate: Bearer`）；
Agent 未登记或已停用返回 `404 agent not found`，密钥未被授予该 Agent 返回
`403 agent is not available to this key`；用户面越权自授 Agent 返回
`403 agent not available for this user`。`POST /a2a/{name}` 的这些错误用 JSON-RPC 错误对象
承载（`error.code = -32010`），卡片发现端点仍用统一错误结构；`A2A-Version` 与接口声明不符
返回 `400` 与 `error.code = -32009`（`VersionNotSupportedError`）。

### webhook 事件交付

**信封。** 每次投递向订阅 URL `POST` 一个 JSON body：

```json
{
  "id": "11",
  "type": "quota.exceeded",
  "created_at": "2026-09-01T16:00:00Z",
  "data": { }
}
```

`id` 即投递 ID（与 `/admin/webhooks/{id}/deliveries` 的行 id 一致）；`created_at` 为 UTC。

**请求头。**

| 头 | 值 |
|----|----|
| `Content-Type` | `application/json` |
| `X-Gateway-Event` | 事件类型（如 `request.completed`） |
| `X-Gateway-Delivery` | 投递 ID |
| `X-Gateway-Signature` | `crypto-provider=international`（默认）时为 `sha256=<hex(hmac-sha256(secret, 原始 body))>`；`crypto-provider=gm` 时为 `sm3=<hex(hmac-sm3(secret, 原始 body))>` |

`X-Gateway-Signature` 的前缀取决于 `-crypto-provider` / `AIGATE_CRYPTO_PROVIDER`（YAML
`security.crypto.provider`）：`international` 下为 `sha256=<hex(HMAC-SHA256(secret, 原始 body))>`，`gm`
下为 `sm3=<hex(HMAC-SM3(secret, 原始 body))>`。校验签名：用订阅 secret 对**原始请求 body**
计算对应的 HMAC 并 hex 编码，与匹配前缀之后的值比较；接收方应按前缀分别验签并支持国密环境。

**投递语义。**

- 投递异步、由单 consumer 串行处理，绝不阻塞数据面。
- 单次尝试超时 **10 秒**；非 2xx 响应或网络错误都会触发重试。
- **至多 3 次尝试**；第 2、3 次尝试前分别等待 **1s** 与 **5s**。
- 每次尝试都更新投递记录（`attempts`、`last_status`、`last_error`），最终落终态
  `success` 或 `failed`。
- 事件队列（`-webhook-buffer`，默认 `256`）有界：队满时新事件被丢弃并计数
  （`webhook_dropped`），而非阻塞调用方。
- 重试复用同一投递 ID，因此接收端可能多次收到同一事件。请按**至少一次**语义处理，并用
  `X-Gateway-Delivery` 去重。最后一次尝试失败后事件不再重发。

**事件类型与 `data` 字段。**

| `type` | 触发时机 | `data` 字段 |
|--------|----------|-------------|
| `request.completed` | 一次数据面转发（含流式）完成。 | `api_key_id`、`user_id`、`group_id`、`model`、`provider`、`status_code`、`latency_ms`、`usage`（`prompt_tokens`、`completion_tokens`、`total_tokens`、`prompt_cache_read_tokens`、`prompt_cache_write_tokens`） |
| `quota.exceeded` | 请求因配额校验被拒绝。 | `api_key_id`、`user_id`、`group_id`、`model`、`kind`（`global` / `group` / `model` / `user` / `key`）、`limit`、`used`（`unit=cost` 的规则为平台结算币种纳元，token 规则为 token 数；`limit` 为规则配置值） |
| `quota.soft_exceeded` | 请求通过所有硬配额校验，但某条生效规则的窗口用量达到其 `soft_limit`；同一规则同一窗口至多发送一次。 | `api_key_id`、`scope`（`global` / `group` / `user` / `key`）、`scope_id`、`rule_index`、`mode`、`unit`、`used`、`soft_limit`、`limit`、`window_start`、`window_end`（开放窗口时省略） |
| `key.disabled` | 管理员禁用或删除密钥。 | `key_id`、`name`、`user_id`、`reason`（`disabled` / `deleted`） |
| `key.expired` | 密钥在 `expires_at` 之后被使用（首次拒绝时发出，同一有效期内只发一次）。 | `key_id`、`name`、`user_id` |
| `guardrail.blocked` | `pre_call` 或 `post_call` 护栏拒绝内容。 | `request_id`、`guardrail`、`kind`、`stage`、`model`、`categories` |
| `guardrail.flagged` | 护栏命中但只记录（`log` / `flag`）。 | `request_id`、`guardrail`、`kind`、`stage`、`model`、`categories` |
| `guardrail.error` | 护栏自身失败（含 `fail_closed` 不可用）。 | `request_id`、`guardrail`、`kind`、`stage`、`model`、`categories`、`error_type` |
| `alert.triggered` | 内置阈值规则条件命中（§8），或成本燃烧率/突增告警触发（§3.19）。 | 阈值规则：`rule`、`kind`、`value`、`threshold`、`window`、`model`、`instance`、`triggered_at`；成本告警：§3.19 的载荷。 |
| `alert.resolved` | 已触发的内置阈值规则条件恢复（§8），或成本燃烧率/突增告警恢复（§3.19）。 | 阈值规则：`rule`、`kind`、`value`、`threshold`、`window`、`model`、`instance`、`triggered_at`；成本告警：§3.19 的载荷。 |

只有 `enabled=true` 且 `event_types` 为空或包含该类型的订阅才会收到。

### 密钥加密

网关可用 AES-256-GCM（`international`，默认）或 SM4-GCM（`gm`）对密钥类列做静态加密，由
`-crypto-provider` / `AIGATE_CRYPTO_PROVIDER`（YAML `security.crypto.provider`）选择：

| 事项 | 说明 |
|------|------|
| 覆盖列 | 共八列在写入时按同一策略加密：`credentials.secrets_json`、`webhooks.secret`、`settings.smtp_password`、`settings.oidc_client_secret`（OIDC 客户端密钥，只写）、`assistant_config.internal_key_enc`（管理助手内部专用 API Key，只写）、`assistant_approvals.arguments_enc`（审批待执行参数密文，终态清空）、`oidc_login_states.code_verifier`（OIDC 登录的 PKCE code verifier，随登录创建，消费或过期后机会式清理）与 `settings.proxy_ca_key`（Agent HTTPS 代理根 CA 私钥，只写、接口永不回显）。模型行不再自带密钥，上游密钥只存在于凭据库。 |
| 密文格式 | `international` 写 `enc:v2:<key-id>:<base64(nonce ‖ ciphertext)>`（AES-256-GCM），`key-id` 为主密钥原始 32 字节 SHA-256 前 8 字节的 16 位小写 hex；`gm` 写 `enc:v3:sm4gcm:<key-id>:<base64(nonce ‖ ciphertext)>`（SM4-GCM），`key-id` 为同一 32 字节 SM3 前 8 字节的 16 位小写 hex，SM4 密钥由主密钥经 `HKDF-SM3(ikm=主密钥, salt=nil, info="aigate:crypto:sm4-key", L=16)` 派生。历史 `enc:v1:` + base64(nonce ‖ ciphertext) 继续可读（AES，不带 key id，依次按当前密钥、旧密钥尝试）；两种模式都能读 v1/v2/v3（按密文自身算法匹配密钥），读取不依赖当前 `crypto-provider`；未知算法、未知 key-id、缺少分隔符或损坏密文一律报错，三种前缀都不带的值按明文。 |
| 主密钥 | 64 位 hex 或 base64（解码后 32 字节），经 `-master-key` / `AIGATE_MASTER_KEY` 注入；`international` 与 `gm` 共用同一把主密钥。**未传 `-dev` 时必填**；缺失时拒绝启动（`master key is required unless -dev is set...`）。 |
| 未配置 | 仅 `-dev` 下允许：明文存储并在启动时输出告警；读取照常可用。 |
| 已配置 | 新增/更新值按当前 `crypto-provider` 与当前密钥加密；存量明文行在迁移前保持原样；仅切换 `crypto-provider` 不会自动改写旧密文。 |
| 轮换 | 配置 `-previous-master-key` / `AIGATE_PREVIOUS_MASTER_KEY`（需同时有当前主密钥且必须不同）。后台轮换把八列（`credentials.secrets_json`、`webhooks.secret`、`settings.smtp_password`、`settings.oidc_client_secret`、`assistant_config.internal_key_enc`、`assistant_approvals.arguments_enc`、`oidc_login_states.code_verifier`、`settings.proxy_ca_key`）从 `enc:v1:` / 旧密钥密文 / 旧算法密文改写为当前主密钥与当前算法目标密文（`international` 为 `enc:v2:`，`gm` 为 `enc:v3:sm4gcm:`），输出 `migrated` / `skipped` / `unrecoverable` / `failed`（`unrecoverable` 为终态；`failed` 每分钟重试）。移除旧密钥前先清理旧 tokenvault 条目（Redis `aigate:pii:` 前缀）。 |
| 迁移 | `-migrate-encrypt` 就地转换/加密上述八列的存量明文与旧密钥/旧算法密文后退出，输出 `migrated`/`skipped`/`failed`；`failed > 0` 时失败退出；幂等且需主密钥。 |
| 启动自检 | 启动时输出 `security self-check` 报告（运行模式、加密与 `provider`/key id、SSRF 生效值与来源、管理员引导结果、逐列 `plaintext`/`current_key`/`legacy_v1`/`unknown_key` 计数、`metrics_public`），以 `security self-check complete` 结束；明文行只告警、不阻断启动；`gm` 下残留 `enc:v1:`/`enc:v2:` AES 密文时提示 `action: run -migrate-encrypt`。 |

完整操作手册（含「务必备份主密钥」的告诫——主密钥丢失将使所有密文不可读，以及升级/换钥
步骤）见 [docs/deploy.zh-CN.md](deploy.zh-CN.md)。0.3.0 与 0.4.0 副本不得混跑（0.3.0 会把
`enc:v2:` 当明文）。

### 运行须知

| 事项 | 说明 |
|------|------|
| 请求日志采集 | 请求日志中间件覆盖固定 POST 路径 `/v1/chat/completions`、`/v1/messages`、`/v1/responses`、`/v1/decisions`、`/decisions`、`/v1/systemone` 与 `/systemone`；启用时另记内部模型调用行（`/internal/routing/decision`、`/internal/routing/llm`、`/internal/guardrail/decision`、`/internal/guardrail/llm`）；`/v1/embeddings`、`/v1/images/generations`、`/v1/images/edits`、`/v1/rerank`、`/v1/audio/speech`、`/audio/speech`、`/v1/audio/transcriptions`、`/audio/transcriptions` 与 `/custom/{name}*` **不采集**。 |
| 回调采集 | callback 中间件只采集三个对话路径 `/v1/chat/completions`、`/v1/messages` 与 `/v1/responses`；不采集 decisions/systemone 入口，也不采集 embeddings/images/rerank、音频入口（`/v1/audio/speech`、`/audio/speech`、`/v1/audio/transcriptions`、`/audio/transcriptions`）与 `/custom/{name}*`。 |
| 上游 URL 拼接 | 见下方「上游 URL 拼接规则」。`url` 末尾的斜杠会被去除。 |
| SSRF 策略 | 出站请求（上游与 webhook 接收端）始终经 URL、拨号与重定向校验。私网/回环地址**默认拒绝**；以 `-allow-private-upstreams=true`（或 `AIGATE_ALLOW_PRIVATE_UPSTREAMS=true`）显式放行，或 `-dev` 下默认放行。永久拒绝集（云元数据、link-local、未指定、多播、TEST-NET）在任何配置下都拦截。 |
| 请求体大小 | 数据面默认每请求 200 MiB（可用 `-max-request-body-mb` 调整）、管理面与用户面 1 MiB；超限直接拒绝（数据面 413、管理面/用户面 400），不截断。`/custom/{name}*` 不读取、不缓冲请求体，按流式转发到上游，不套用该限制。 |
| 业务时区 | 仅影响配额窗口与用量/日期记账口径，不改变 API 响应。 |
| 用量写入 | 用量账本行在成功终态响应之前同步提交；记账失败时请求失败而不是返回成功。派生日聚合经 usage outbox 异步投影。算不出的金额仍会按零值或部分结果入账：无生效价目或计价失败时两个金额都为 0 且 `price_id = 0`（计入 `GET /admin/usage/reconciliation` 的 `ledger.unpriced_rows`）；只缺汇率时保留模型币种金额、仅平台金额为 0（该类行仍可能保留非零 `price_id`）。网关仍不承担上游账单真源职责。 |
| 投递保留 | `webhook_deliveries` 记录按 `-webhook-delivery-retention-days`（默认 `7`，`0` = 永久保留）清理：投递器启动时清理一次，此后每小时一次；没有表容量上限。 |

#### 上游 URL 拼接规则

`ai_model.protocol_type`（`up` 行的协议集合，管理 API 字段为 `protocol_types`）里的值决定 `url` 如何拼接。
三种对话协议（`openai-completions`、`openai-responses`、`anthropic-messages`）共用同一个 BaseUrl：
会先去掉 `url` 末尾的 `/`；若路径以版本段 `/v<数字>`（如 `/v1`、`/v4`）结尾，则保留该段并直接追加协议尾路径，否则先补 `/v1` 再追加。
其它协议族的拼接方式保持不变：

| `protocol_types` 中的值 | `url` 应写成 | 网关实际请求的地址 |
|--------------|--------------|--------------------|
| `openai-completions` | `<host>` 或 `<host>/v<数字>` | `<host>/v1/chat/completions` 或 `<host>/v<数字>/chat/completions` |
| `openai-responses` | `<host>` 或 `<host>/v<数字>` | `<host>/v1/responses` 或 `<host>/v<数字>/responses` |
| `anthropic-messages` | `<host>` 或 `<host>/v<数字>` | `<host>/v1/messages` 或 `<host>/v<数字>/messages` |
| `openai-decisions` | `<host>/v1` | `<url>/decisions` |
| `systemone` | `<host>/v1` | `<url>/systemone` |
| `gemini-generate-content` | `https://generativelanguage.googleapis.com/v1beta` | `<url>/models/{model}:generateContent`（流式 `<url>/models/{model}:streamGenerateContent?alt=sse`） |
| `openai-embeddings` | `<host>/v1` | `<url>/embeddings` |
| `openai-images` | `<host>/v1` | `<url>/images/generations` 或 `<url>/images/edits` |
| `openai-speech` | `<host>/v1` | `<url>/audio/speech` |
| `openai-transcriptions` | `<host>/v1` | `<url>/audio/transcriptions` |
| `cohere-rerank` | `<host>/v1` | `<url>/rerank` |
| `openai-realtime` | `<host>` 或 `<host>/v<数字>` | `<ws(s)://host>/v<数字>/realtime?model=<urlencode(ModelID)>`（版本段归一与三种对话协议相同） |
| `gemini-live` | `https://generativelanguage.googleapis.com`（可带 `/v1beta`） | `<ws(s)://host>/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent`（去掉尾部斜杠与末尾 `/v1beta`） |
| `custom-passthrough` | `https://host/base/path`（绝对 `http(s)` URL，无 userinfo/query/fragment） | 数据面 `/custom/{服务模型 name_key 或别名}` 之后的原始转义路径与 query 原样拼接到该 base URL（不做 `/v1` 归一化，不追加协议尾路径；3xx 不自动跟随） |

三种对话协议都会去掉 `url` 末尾斜杠；路径以版本段 `/v<数字>` 结尾时直接追加协议尾路径（`/chat/completions`、`/responses`、`/messages`），否则先补 `/v1`。因此
`https://api.openai.com/v1` 与 `https://api.openai.com` 配 `openai-responses` 都请求
`https://api.openai.com/v1/responses`，`https://open.bigmodel.cn/api/paas/v4` 配 `openai-completions` 请求
`https://open.bigmodel.cn/api/paas/v4/chat/completions`。`protocol_types` 为空、含未知取值或格式非法时协议集合为空，
该行不会成为任何请求的候选；新建模型建议显式填写。

两个实时协议拼接的是 WebSocket 地址而非 HTTP 路径：`openai-realtime` 按与对话协议同款规则
归一版本段后把 `http(s)` 转为 `ws(s)`，再拼 `/realtime?model=<urlencode(ModelID)>`；
`gemini-live` 去掉尾部斜杠与末尾 `/v1beta` 后把 `http(s)` 转为 `ws(s)`，再拼
BidiGenerateContent 路径。上游鉴权分别用 `Authorization: Bearer <供应商密钥>` 与
`x-goog-api-key: <供应商密钥>`，客户端请求头不参与上游请求头构造。

`openai-speech` 与 `openai-transcriptions` 使用含 `/v1` 的上游 base URL（去掉末尾斜杠），分别拼接 `/audio/speech` 与 `/audio/transcriptions`；上游鉴权用 `Authorization: Bearer <供应商密钥>` 加模型自定义头，客户端请求头不参与上游请求头构造。

`custom-passthrough` 不归一化 base URL：`/custom/{name}` 后为空时直接请求 base URL 本身，有后缀时把原始转义
路径（保留 `%2F` 等转义）与 query 原样拼接到 base URL 路径之后；请求头复制客户端头但剔除逐跳头、
`Authorization`、`x-api-key`、`Accept-Encoding` 与 `Host`，再按上游凭据的 header 条目注入（覆盖客户端同名头）。

#### Gemini 上游（`gemini-generate-content`）的限制

- **只支持单候选**：`n > 1` 返回 400。
- **图片**：`image_url` 只能是 `https://` 且带文件扩展名（`.png`/`.jpg`/`.jpeg`/`.webp`/`.gif`/`.heic`/`.heif`），
  或 base64 data URI。网关**不会下载**图片，`https` URL 由 Google 抓取；
  扩展名缺失或 `http://` 直接 400。
- **思考签名**：Gemini 3.x / 2.5 的多轮工具调用依赖 `thoughtSignature`，网关把它编进
  返回的 `tool_calls[].id`（形如 `call_xxx_ts_<签名>`）。客户端回传时需原样带回 `id`。
  经 `/v1/responses` 入口时签名会降级为 Gemini 的跳过哨兵（该入口不保留 reasoning）。
- **不支持**：音频、视频、PDF 输入；`googleSearch` / `codeExecution` 等 Google 侧工具；
  Vertex AI 端点；`cachedContents` 显式缓存管理。

**上游适配器行为修复（v0.4.1 起，作用于 `/v1/chat/completions`、`/v1/messages`、`/v1/responses` 桥接到 Gemini 上游的流量）**：

- **未传 `max_tokens` 不再默认写死 `maxOutputTokens: 4096`**：只有客户端传了 `max_completion_tokens > 0` 或 `max_tokens > 0` 时才写 `generationConfig.maxOutputTokens`；两者都没传时不写该字段（也不再输出空 `generationConfig`），长输出不会被静默截断到 4096。同时修复了未传 `max_tokens` 时 `thinkingBudget` / `thinkingLevel` 被连带丢弃的问题：Gemini 3+ 照常发 `thinkingLevel`；2.5 系列先按区间钳制 `thinkingBudget`，仅在 `maxOutputTokens > 0` 时额外做「不超过 `maxOutputTokens` 一半」的保护。
- **工具与响应 schema 清洗**：`tools[].functionDeclarations[].parameters` 与 `responseSchema` 统一递归剥除 Gemini 不支持的 `additionalProperties` 与 `$schema` 键（保留 `properties`、`required`、`items`、`enum`、`anyOf` 等合法键），避免上游 400 拒绝。注意：这与 `/v1beta` 入口跨协议桥接到非 Gemini 上游时原样保留 schema 键是两个不同环节。
- **多轮工具 `thoughtSignature` 绑定修复**：支持真实上游把签名放在前一个 `thought: true` part 或独立 `text: ""` 签名 part 上的形态——非流式与流式共用提取逻辑与 FIFO 签名队列：非 functionCall 签名 part 的签名入队（该 part 的 thought 文本仍计入 reasoning，但 `text: ""` 纯签名 part 不再被过滤丢弃也不作为普通文本输出）；随后的 `functionCall` 优先用自己的签名（若队列非空丢弃队首一个暂存签名防错位），否则弹出队首签名使用。流式签名队列跨帧保留（不在单帧末尾清空）。回传 `functionCall.thoughtSignature` 用**标准 base64** 编码（替换原 RawURL 编码）；无签名时写 Gemini 跳过哨兵（`functionCall.id` 用非空 baseID 或省略），且**不再把 OpenAI `reasoning_content` 包成无签名的 `thought: true` text part** 发给上游。任何情况下返回给下游的 `tool_calls[].id` 都保证非空。
- **流式 `finishReason` 不再被工具调用覆盖**：流中出现过工具调用后，仅当上游 `finishReason` 本身映射为 `stop`（`STOP`）时才改写为 `tool_calls`；`MAX_TOKENS`（`length`）与 `SAFETY`（`content_filter`）保持原映射，不再误报为 `tool_calls`（与非流式一致）。
- **无 `type` 的文本 part 兼容**：用户消息 content part 中 `type` 为 `"text"`，或 `type` 缺省/空字符串且 `text` 是字符串时，都会正常提取文本（不再因缺 `type` 把真实文本吞掉只剩兜底空格）。
- **非流式缓存 token 明细补全**：上游非流式 `usageMetadata.cachedContentTokenCount` 解析出的缓存读取 token 数大于 0 时，返回给客户端的 OpenAI `usage` 中增加 `prompt_tokens_details`（内含 `cached_tokens` 数值；内部记账 `Usage` 结构不变）。

#### Responses 有状态能力与保留期

| 事项 | 说明 |
|------|------|
| 存储开关 | `-allow-response-storage`（`AIGATE_ALLOW_RESPONSE_STORAGE`，默认 `true`）。置 `false` 后全部请求按 `store:false` 处理，`store:true` / `previous_response_id` / `conversation` / `background` 一律 `400`。 |
| 保留期 | `-response-retention-days`（`AIGATE_RESPONSE_RETENTION_DAYS`，默认 `7`）：`response_states` 行的保留天数；`0` = 永不清理；取值须在 `0`–`36500` 之间。网关启动时清理一次，此后每小时清理一次。 |
| 后台超时 | `-response-background-timeout`（`AIGATE_RESPONSE_BACKGROUND_TIMEOUT`，默认 `30m`）：`background:true` 任务的总时长上限；须为正数。 |
| 落库内容 | 每行保存请求体改写后的 `items` 累积快照（不含 `instructions`）与响应体。**对话正文属于用户数据**，请据保留期与合规要求配置开关。 |
| 过期 | 行被清理后，其 ID 不能再作为 `previous_response_id`（`404`）；以它为最新行的 `conversation` 回退到上一行。 |

### 请求日志配置

请求日志是可替换实现的能力，**默认关闭**。核心只保留下面三项「如何把配置交给插件」
的设置；JSON 内容归实现所有（见
[docs/request-log.zh-CN.md](request-log.zh-CN.md)）。

| Flag | 环境变量 | 默认值 | 说明 |
|------|----------|--------|------|
| `-request-log` | `AIGATE_REQUEST_LOG` | `none` | 实现名：`none` / `sqlite` / `postgres` / `mysql` / `es` / `cls`；未知名字在启动阶段拒绝。 |
| `-request-log-config` | `AIGATE_REQUEST_LOG_CONFIG` | （空） | 内联 JSON 对象，原样交给实现；非空时必须是合法 JSON 对象。 |
| `-request-log-config-file` | `AIGATE_REQUEST_LOG_CONFIG_FILE` | （空） | JSON 配置文件路径，优先于 `-request-log-config`；ES/CLS 凭据建议放这里，避免出现在命令行。 |

核心存储 schema 未变，**不需要 SQL 迁移**。
