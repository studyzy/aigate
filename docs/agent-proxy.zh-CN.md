# Agent HTTPS 透明代理接入指南

[English API](API.md) | [中文 API](API.zh-CN.md) | [OpenAPI](openapi.yaml) | [部署配置](deploy.zh-CN.md)

AIGate 可额外启动一个显式的 HTTPS 前向代理监听：员工在自购的 agent 工具里把 `HTTPS_PROXY`
指向 AIGate，请求经 `CONNECT` 到达网关后，由网关用自有 CA 对 inspect 白名单域名终结 TLS、
读取明文内容、执行请求侧护栏并落请求日志审计，再携带员工自己的供应商 key 转发到原厂。
员工调用的是员工自己的供应商账号，AIGate 不做模型路由，也不产生配额、计费与用量。

本文是接入与使用的事实源，覆盖功能前提、`CONNECT → 认证 → inspect/tunnel` 流程、CA 分发、
代理 URL、主机规则、四类推理入口与错误契约、限制与部署要点。管理接口的字段级契约以
[API.zh-CN.md](API.zh-CN.md) 与 [openapi.yaml](openapi.yaml) 为准；配置项与停机序列见
[deploy.zh-CN.md](deploy.zh-CN.md)。

## 1. 功能目标与前提

**目标。** 员工自购的 agent 工具通常直连供应商 API，请求里带的是员工自己的供应商 key，
不经过 AIGate；企业既看不到 prompt 与响应内容，也无法施加内容护栏。代理入口在受控内网中
承接这些流量：对管理员配置为 `inspect` 的域名做 TLS 终结与内容级检查，对配置为 `tunnel` 的
域名只做盲转发，其余一律拒绝。

**前提（缺一不可）：**

1. **企业受控网络与出口封堵。** 员工终端位于受控内网；防火墙/出口策略封死供应商 API 直连，
   只放行到 AIGate 代理端口的访问。不封直连时，员工可以直接绕过代理，审计与护栏无法生效。
2. **终端信任网关根 CA。** 终端必须信任从 AIGate 下载的根 CA（装进系统信任库，或通过工具的
   自定义 CA 环境变量/配置指定，见第 3 节）。不信任 CA 时，TLS 终结会因证书校验失败而中断。
3. **工具支持代理与 Basic 凭据。** 工具必须支持把 `HTTPS_PROXY` 设为带用户名密码的
   `http://` 代理 URL；不支持代理 URL 携带凭据、或自带证书固定（pinning）/不支持自定义 CA 的
   工具无法通过本代理接入（防火墙封直连后这些工具会直接失败）。不承诺全工具兼容。
4. **员工持有 `sk-ag-` 密钥。** 代理凭据复用现有 AIGate API 密钥，作为 Basic 密码使用。
   建议为代理用途发放**每人/每设备独立、可随时吊销**的密钥。认证只校验密钥存在、启用、未过期，
   不校验模型绑定/可见性、配额、限流与并发上限。
5. **按需开启护栏与请求日志。** 内容护栏复用现有护栏引擎（只命中站点级与密钥级绑定）；
   请求/响应正文审计复用现有 `requestlog` 插件（`-request-log` 默认 `none`，不采集正文，
   但不影响代理转发）。

## 2. 工作流程

```text
员工 agent ── HTTP CONNECT（Proxy-Authorization: Basic）──> AIGate 代理监听
   ├─ 非 CONNECT / 认证失败 / 主机拒绝 ── 405 / 407 / 403，不拨号上游
   ├─ tunnel 主机 ── SSRF 安全拨号 ── 双向 TCP 拷贝（无 TLS 终结、无内容解析、无正文日志）
   └─ inspect 主机
        └─ 200 Connection Established → TLS 终结（动态叶证书）
             ├─ 校验 SNI 与 Host 等于 CONNECT 目标
             ├─ 四类推理入口（4 种 route）
             │    ├─ 读完整 body（上限 -max-request-body-mb）→ 请求日志采集
             │    ├─ guardrail pre_call（站点级 + 密钥级）→ block/mask/allow
             │    └─ 转发 https://<host><path>?<query>（保留供应商凭据头）
             └─ 其他路径 ── 原样流式转发（不缓冲 body 做内容检查）
```

**`CONNECT` 处理顺序固定：**

1. 非 `CONNECT` 方法 → `405`，不拨号。
2. 校验 `Proxy-Authorization: Basic base64("<username>:<password>")`：`<password>` 必须是现行、
   启用且未过期的 `sk-ag-` 密钥，`<username>` 任意且不用于身份判定。缺失、非法 base64、密码
   为空、查无密钥、密钥禁用或过期，一律 `407`（附 `Proxy-Authenticate: Basic realm="AIGate"`），
   不拨号上游、不区分失败原因、不泄漏凭据。认证先于主机策略判断，避免未认证枚举域名。
3. 解析 authority：必须恰好是 `host:443`（合法主机名、无 userinfo、端口只能是 443），否则 `400`。
4. 从数据库读取 `settings.proxy_hosts` 主机规则并匹配 `host`：未命中 → `403`；命中 `tunnel` 走
   隧道分支；命中 `inspect` 走 TLS 终结分支。规则为空列表或解析失败按空名单处理（全部拒绝）
   并记 error 日志，**绝不 fail open**；每次 `CONNECT` 读取数据库，修改立即生效、多实例一致。

**tunnel 分支。** 先经 `provider.ValidateOutboundURL` 校验 `https://<host>:443`，再用 SSRF 安全
拨号（DNS 重解析、IP 校验与永久拒绝规则照旧）；**拨号成功后才回 `200 Connection Established`**，
失败返回 `502` JSON 错误信封并关闭连接。成功后双向 TCP 拷贝直到任一端关闭或出错；不做任何
TLS 解析与内容采集，连接结束只留下结构化日志（用户 ID、主机、动作，不含凭据）。

**inspect 分支。** 先回 `200 Connection Established` 并接管连接，再以该 host 的动态叶证书完成
服务端 TLS 握手（TLS 1.2 起，ALPN 只提供 `http/1.1`）；SNI 必须等于 `CONNECT` 目标，不匹配直接
拒绝握手（不产生 HTTP 响应）。随后在该连接上按 HTTP/1.1 服务多个请求（Keep-Alive）；每个请求
校验 `Host` 头（允许 `host` 或 `host:443`）等于 `CONNECT` 目标，且请求行不是指向其他 authority 的
absolute-form，不匹配返回 `421` 并关闭连接。

**身份与连接。** 身份（UserID / APIKeyID / GroupID / 密钥哈希）在 `CONNECT` 时确定，绑定到这条
连接上的所有内部请求；同一连接复用（Keep-Alive）不再逐请求校验。密钥吊销或过期在**下一次
`CONNECT`** 生效，已在途的长连接不会被强制断开。

## 3. CA 分发

代理启用后，网关在启动阶段确保根 CA 存在：首次启动生成 ECDSA P-256 自签 X.509 v3 根 CA
（CN `AIGate Agent Proxy Root CA`，有效期 10 年），公钥证书存于 `settings.proxy_ca_cert`，
PKCS#8 私钥经 `internal/crypto` 加密后存于 `settings.proxy_ca_key`（`-dev` 未配主密钥时明文落库
并沿用现有告警口径）；该私钥列与其他密钥列一样纳入 `-migrate-encrypt`、主密钥轮换与启动安全自检。
多实例并发首次启动由条件更新保证只生成一张 CA。私钥永不离开网关；
`GET /admin/proxy/ca` **只返回公钥证书 PEM**。

### 3.1 下载 CA 证书

管理接口（需要管理员凭据）：

```bash
curl -sS -H "Authorization: Bearer <ADMIN_TOKEN>" \
  http://<aigate-host>:8080/admin/proxy/ca -o aigate-proxy-ca.pem
# 响应头：Content-Type: application/x-pem-file
#         Content-Disposition: attachment; filename="aigate-proxy-ca.pem"
```

或使用 CLI（响应体原样写到 stdout）：

```bash
AIGATE_ADMIN_TOKEN=<ADMIN_TOKEN> aigatectl --url http://<aigate-host>:8080 proxy ca > aigate-proxy-ca.pem
```

也可在 WebUI「设置 → Agent 透明代理」中点击 CA 下载按钮。代理未启用（`-proxy-addr` 为空）或
CA 尚未生成时，接口返回 `409`，错误文案 `proxy is not enabled`；`GET /admin/proxy/config` 的
`proxy_enabled` 反映处理请求的进程是否配置了 `-proxy-addr`。

### 3.2 安装到系统信任库或工具自定义 CA

**系统信任库**（推荐由 MDM/镜像统一下发；具体命令以发行版为准）：

```bash
# Debian/Ubuntu
sudo cp aigate-proxy-ca.pem /usr/local/share/ca-certificates/aigate-proxy-ca.crt
sudo update-ca-certificates

# RHEL/CentOS/Fedora
sudo cp aigate-proxy-ca.pem /etc/pki/ca-trust/source/anchors/aigate-proxy-ca.pem
sudo update-ca-trust extract

# macOS
sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain aigate-proxy-ca.pem

# Windows（管理员）
certutil -addstore -f Root aigate-proxy-ca.pem
```

**工具自定义 CA 环境变量**（在启动 agent 进程时导出；以工具实际支持为准）：

| 常见环境变量 | 典型使用方 | 说明 |
| --- | --- | --- |
| `NODE_EXTRA_CA_CERTS=/path/to/aigate-proxy-ca.pem` | Node.js 运行时与基于它的 CLI | 必须指向 PEM 文件，进程启动时读取；不会替代系统信任库 |
| `SSL_CERT_FILE=/path/to/aigate-proxy-ca.pem` | OpenSSL 系与部分 Python/Go 运行时 | 部分工具会用它**替换**默认 CA 路径，必要时也可能是 `SSL_CERT_DIR` |
| `REQUESTS_CA_BUNDLE=/path/to/aigate-proxy-ca.pem` | Python `requests` 生态 | 只覆盖使用 `requests` 的工具 |
| `CURL_CA_BUNDLE=/path/to/aigate-proxy-ca.pem` | `curl` 与部分封装 | 与 `SSL_CERT_FILE` 同时存在时以工具实现为准 |

不少自研工具或语言运行时并不读取上述环境变量，而是要求命令行/配置项显式指定 CA 路径（如
`--cacert` 或各自的配置键），请查阅工具文档。内部自签证书、自制信任库或内置根证书的运行时
可能完全忽略系统信任库与这些环境变量——这类工具需要确认是否支持注入自定义 CA，否则无法接入。

### 3.3 校验与排障

接入后可用工具自带的连通性检查验证：客户端应能完成 TLS 握手（证书由网关动态签发、链到已信任
的根 CA），再收到供应商正常响应。若报证书不受信任，优先检查 CA 是否装进了**实际发起请求的
进程**（系统信任库、环境变量、沙箱或容器内路径都可能不同）；若报 `407`，检查代理 URL 里的
密码是否是启用且未过期的 `sk-ag-` 密钥；若报 `403`，检查目标主机是否在主机规则中。

**CA 更换与含义。** 首期不提供 CA 轮换/吊销（CRL/OCSP）与外部 PKI 导入：**更换 CA 需要重新
下发**（删除/重建 `proxy_ca_cert`/`proxy_ca_key` 会让已签发信任发生根本变化）。已存在 CA 在
启动时解密或解析失败会**拒绝启动并输出明确错误，绝不静默重新生成**（否则已下发 CA 的客户端
全部失效）；此时应找回原主密钥，或在确认要更换 CA 并准备好重新下发后清理损坏的 CA 行再重启。

## 4. 代理 URL 与 `HTTPS_PROXY`

代理 URL 格式：

```text
http://<任意用户名>:<sk-ag-密钥>@<aigate 主机>:<代理端口>
```

- 用户名任意，只用于拼出合法 Basic 凭据，不参与身份判定；密码必须是启用且未过期的 `sk-ag-` 密钥。
- 代理 URL 只能是 `http://`（首期不做代理端口的 HTTPS 监听）；Basic 凭据在客户端到网关的内网
  一跳中以明文传输。**代理端口只应绑定内网地址、不暴露公网**，并用防火墙/安全组限制来源。
- 代理只接受 `CONNECT host:443`；明文 HTTP 正向代理请求（非 `CONNECT`）返回 `405`。请按工具实际
  支持的变量名配置（常见 `HTTPS_PROXY`，部分工具只读小写 `https_proxy` 或自带代理设置项）。
- 请求转发到上游时，`Proxy-Authorization` 会被剥离，不会发给供应商；员工请求里的供应商凭据头
  （`Authorization`、`x-api-key`、`x-goog-api-key` 等）原样保留并透传。
- 启用请求日志时，日志里的 `APIKeyHash` 是代理凭据对应 AIGate 密钥的哈希，不记录供应商 key。

示例（在员工终端或 agent 服务的运行环境中设置）：

```bash
export HTTPS_PROXY="http://alice:<sk-ag-密钥>@10.0.0.10:18080"
# 部分工具只读取小写变量：
# export https_proxy="http://alice:<sk-ag-密钥>@10.0.0.10:18080"
```

若工具同时探测 `HTTP_PROXY`，注意本代理不处理明文 HTTP 请求，不要把非 HTTPS 流量导向本代理；
需要跳过内网域名时按工具支持使用 `NO_PROXY`。建议每个员工/设备使用独立的 `sk-ag-` 密钥；
吊销或过期后对该密钥的下一次 `CONNECT` 立即返回 `407`，已建立的长连接不会被立即中断。

## 5. 主机规则

主机规则保存在 `settings.proxy_hosts`（JSON 文本数组），由管理员通过管理接口、CLI 或 WebUI 维护：

```json
[
  {"host": "api.anthropic.com", "action": "inspect"},
  {"host": "api.openai.com", "action": "inspect"},
  {"host": "generativelanguage.googleapis.com", "action": "inspect"},
  {"host": "registry.npmjs.org", "action": "tunnel"}
]
```

| `action` | 行为 |
| --- | --- |
| `inspect` | TLS 终结 + 内容检查：四类推理入口（见第 6 节）读 body、跑请求侧护栏并采集请求日志；同一主机上的其余路径仍做 TLS 终结但原样流式转发，不解析 body、不跑护栏、不采集正文。 |
| `tunnel` | 盲转发：只做 SSRF 安全拨号与双向 TCP 拷贝，不终结 TLS、不解析内容、不采集正文；仅可选 `Host` 级放行。 |

规则约束（管理面保存时严格校验，非法返回 `400` 且不改库）：

- `host` 必须是合法 DNS 域名（小写化、去首尾空白）；拒绝 IP 字面量、拒绝通配符/正则、不接受端口。
- `action` 只能是 `inspect` 或 `tunnel`；同一 `host` 不得重复；数组上限 256 条。
- 不在规则里的主机一律 `403`；空数组表示全部拒绝。规则每次 `CONNECT` 从数据库读取，修改立即
  生效、无需重启，多实例之间一致。若存储的 JSON 无法解析，连接处理按空名单全部拒绝并记 error 日志。

管理入口：

```bash
# 查询当前配置（proxy_enabled 反映该进程是否配置了 -proxy-addr）
curl -sS -H "Authorization: Bearer <ADMIN_TOKEN>" http://<aigate-host>:8080/admin/proxy/config

# 整体替换主机规则（成功记 admin audit log，resource=agent_proxy）
curl -sS -X PUT http://<aigate-host>:8080/admin/proxy/config \
  -H "Authorization: Bearer <ADMIN_TOKEN>" -H "Content-Type: application/json" \
  -d '{"hosts":[{"host":"api.anthropic.com","action":"inspect"},{"host":"registry.npmjs.org","action":"tunnel"}]}'

# aigatectl 等价命令
AIGATE_ADMIN_TOKEN=<ADMIN_TOKEN> aigatectl --url http://<aigate-host>:8080 proxy config-get
AIGATE_ADMIN_TOKEN=<ADMIN_TOKEN> aigatectl --url http://<aigate-host>:8080 proxy config-update --data '{"hosts":[{"host":"api.openai.com","action":"inspect"}]}'
```

WebUI「设置 → Agent 透明代理」显示代理启用状态、可增删主机规则（host 输入 + `inspect`/`tunnel`
下拉）并保存，同时提供 CA 下载。代理未启用时也允许预配置规则（`PUT` 仍成功），便于先配好规则再重启开启。

## 6. 四类推理入口与护栏

只有以下 `POST` 推理入口会读完整 body、识别协议、执行护栏并采集请求日志：

| 方法 | 路径 | guardrail route |
| --- | --- | --- |
| POST | `/v1/messages` | `anthropic.messages` |
| POST | `/v1/chat/completions` | `chat.completions` |
| POST | `/v1/responses` | `responses` |
| POST | `/v1beta/models/{...}:generateContent`、`:streamGenerateContent` | `gemini.generate` |

路径识别只看 URL path（忽略 query），不依赖 Host：给任意厂商域名配 `inspect` 后，只要路径命中
上表就获得护栏能力。其余方法/路径在 inspect 主机上不读 body、不跑护栏、不采集请求日志，流式转发。

**护栏语义（复用现有护栏引擎）：**

- 生效的绑定只有**站点级绑定**与**密钥级绑定**；代理没有服务模型，模型级绑定不会命中
  （`ServiceModelID=0`）。请求体里的 `metadata.guardrails`、`metadata.session_id` 与
  `X-AIGate-Session-Id` 一律不读取、不剥离。
- 只执行请求侧 `pre_call`（`Event=pre_call`、`InputType=request`）：`block` 返回 `400`、`mask` 将改写
  后的 body 重新序列化并更新 `Content-Length` 再转发；`fail_closed` 聚合/引擎不可用返回 `503`；
  `mask` 回写失败返回 `500` 且绝不转发半成品。引擎为 nil 或无命中护栏时行为与未接入完全一致。
- 请求 body 超过 `-max-request-body-mb` 时返回 `413` 且不转发。推理路径上请求 `Content-Encoding`
  存在且不是 `identity`（忽略大小写与首尾空白）时直接返回 `415`，不解压、不转发。
- body 不是合法 JSON 对象时跳过护栏并原样转发（由上游裁决），仍按现有采集逻辑尝试记请求日志。
- 响应头附加 `X-AIGate-Guardrails`（护栏 ID 升序）与 `X-AIGate-Guardrail-Outcome`；启用请求日志时
  还附加 `X-AIGate-Request-Id`。护栏决策事件、错误事件与 `guardrail_runs`（仅请求侧 pre_call）走既有
  提交路径；首期**不投递** guardrail `logging_only` 的请求/响应文本副本。
- 转发请求保留方法、path、query、请求头（除逐跳头、`Proxy-Authorization`、`Proxy-Authenticate`）
  与 body（除护栏 mask 改写），`Host` 设为 `CONNECT` 的 host，`Accept-Encoding` 统一设为 `identity`。
  上游响应状态码（含 3xx，不跟随重定向）、响应头（除逐跳头）与响应体原样回写，SSE 逐块 `Flush`，
  不整块缓冲、不压缩/解压、不做内容改写。

**请求日志（审计）语义：** 采集范围与上表一致，复用现有 `requestlog` 插件（SQLite/ES/CLS，
`-request-log=none` 时不采集且不影响转发）。代理日志行与数据面日志行的差异：

- `Path` = `https://<CONNECT host><path>`（例如 `https://api.anthropic.com/v1/messages`）；
  请求日志查询的 `path` 仍按精确匹配，不新增 host/前缀过滤——请按完整 URL path 过滤。
- `APIKeyHash` = 代理凭据对应 AIGate 密钥的哈希（由 CONNECT 身份传入），不取供应商 key 的哈希。
- 供应商 key 出现在内部请求头里，按现有头黑名单被过滤，不落日志；`RequestBody`/`ResponseBody`
  按现有采集上限与 PII 掩码规则采集（含 SSE 流式响应），受既有截断上限约束。
- `Model`/`Stream` 按现有解析逻辑从 body 或 Gemini 路径取；`ProviderModelID=0`；`LatencyMS`、
  `StatusCode`、`Error`、TTFT 口径沿用现有采集层。
- 不改任何请求日志插件 schema；回调（Langfuse/OTLP）、指标与用量账本均不参与代理链路。

## 7. 错误契约摘要

**`CONNECT` 阶段（明文代理响应）。** 统一使用 JSON 错误信封
`{"error":{"message":"...","type":"..."}}`（英文 `message`），不泄漏凭据、认证失败不区分原因：

| 场景 | 状态码 | 备注 |
| --- | --- | --- |
| 非 `CONNECT` 方法 | 405 | 不拨号 |
| 认证缺失/无效/禁用/过期 | 407 | 附 `Proxy-Authenticate: Basic realm="AIGate"`；不拨号 |
| authority 非法（非 `host:443`、含 userinfo、非法 host） | 400 | 不拨号 |
| 主机未在主机规则中 | 403 | 不拨号 |
| tunnel 分支上游拨号失败 | 502 | 先拨号成功才回 200；失败回错误信封并关闭连接 |

**inspect 会话内（命中第 6 节四类 route 的请求）。** 按协议原生错误体输出，`message` 沿用现有
英文错误文案，不含命中内容或 reason：

| 场景 | 状态码 | chat.completions / responses | anthropic.messages | gemini.generate |
| --- | --- | --- | --- | --- |
| 护栏 block | 400 | `type=guardrail_violation`、`code=guardrail_violation`、`param=null` | `error.type=invalid_request_error` | `status=INVALID_ARGUMENT` |
| 请求体超 `-max-request-body-mb` | 413 | `type=invalid_request_error`、`code=request_body_too_large` | `error.type=invalid_request_error` | `status=INVALID_ARGUMENT` |
| 推理路径请求 `Content-Encoding` 非 identity | 415 | `type=invalid_request_error`、`code=unsupported_content_encoding` | `error.type=invalid_request_error` | `status=INVALID_ARGUMENT` |
| 护栏不可用 / fail_closed | 503 | `type=guardrail_unavailable`、`code=guardrail_unavailable` | `error.type=api_error` | `status=UNAVAILABLE` |
| 护栏 mask 回写失败 / 内部错误 | 500 | `type=server_error`、`code=guardrail_rewrite_failed` 或 `internal_error` | `error.type=api_error` | `status=INTERNAL` |
| 上游拨号/连接/TLS 失败（响应头尚未写出） | 502 | `type=server_error`、`code=upstream_error` | `error.type=api_error` | `status=UNAVAILABLE` |

协议信封格式：

- chat.completions / responses：`{"error":{"message":"...","type":"...","param":null,"code":"..."}}`。
- anthropic.messages：`{"type":"error","error":{"type":"...","message":"..."}}`；4xx 为 `invalid_request_error`，5xx 为 `api_error`。
- gemini.generate：`{"error":{"code":<HTTP 状态码>,"message":"...","status":"..."}}`。

**inspect 会话内（非四类 route 或框架级错误）。** 统一使用通用 JSON 错误信封：`Host` 与 `CONNECT`
目标不符或 absolute-form 指向其他 authority 返回 `421` 并关闭连接；非推理路径的上游失败返回
`502`；未识别 route 的框架级错误返回通用信封。SNI 与 `CONNECT` 目标不符在 TLS 握手阶段直接拒绝，
不产生 HTTP 响应。上游响应头或字节已写出后的错误不再写错误体，只记结构化日志并关闭连接；上游
3xx 状态码、头与 body 原样回写，不跟随重定向。客户端断开时取消上游请求。

## 8. 限制清单（首期）

- **无响应侧护栏。** 只做请求侧 `pre_call`（block/mask）；不做 `post_call`、流式响应扫描与改写；
  不投递 guardrail `logging_only` 的请求/响应文本副本。响应正文只由请求日志按既有上限采集。
- **协议范围窄。** 只支持 HTTP/1.1 + TLS 的 HTTPS 代理（TLS 1.2 起，ALPN 仅 `http/1.1`）；
  不支持 HTTP/2、HTTP/3、WebSocket、gRPC、`Upgrade` 透传与裸 HTTP 正向代理（非 CONNECT 返回 405）；
  只接受 `CONNECT host:443`，不做非 443 端口。
- **推理路径请求压缩直接 415。** 四类推理入口上请求 `Content-Encoding` 非 `identity` 直接 `415`，
  不解压、不转发，避免压缩请求绕过护栏；非推理路径原样透传，不做解压/重编码。出站 `Accept-Encoding`
  统一为 `identity`。
- **不接用量/计费/路由。** 不接入模型路由、服务模型、上游模型与凭据体系；不做配额检查、硬预算、
  限流、计费、用量账本、usage 报表、Langfuse/OTLP 回调、Agent 上下文策略、记忆注入、会话/轮次
  识别。供应商 key 由员工原样透传，AIGate 不托管也不记账；代理凭据只用于认人与审计。
- **不兼容所有工具。** 不支持证书固定（certificate pinning）的工具、不支持系统/自定义 CA 的工具、
  不支持代理 URL 携带 Basic 凭据的工具；防火墙封直连后这类工具会失败。不承诺全工具兼容。
- **明文 Basic 内网一跳。** 代理 URL 为 `http://`，Basic 凭据（`sk-ag-` 密钥）在内网一跳到明文
  传输；首期不做代理端口的 HTTPS 监听、客户端证书认证、IP/设备兜底认证或专用代理令牌。代理端口
  只应绑定内网地址、不暴露公网。
- **CA 无轮换。** 无 CA 轮换/吊销（CRL/OCSP）、无外部 PKI 证书导入；**更换 CA 需重新下发**。CA
  加载/解密失败拒绝启动而不是重建；CA 私钥无任何导出通道；叶证书仅按需对 inspect 域名签发、只驻内存。
- **主机规则受限。** 不支持通配符/正则/端口/IP 规则；上限 256 条；不自动从供应商目录生成规则。
  规则列表为空或解析失败时全部拒绝。
- **非推理路径不检查。** `/v1/models`、`/v1/messages/count_tokens`、`/v1/files`、`/backend-api/...` 等
  路径在 inspect 主机上仍 TLS 终结并原样转发，但不做内容解析、护栏与请求日志采集。
- **密钥吊销在下次 CONNECT 生效。** 已在途的长连接不会被强制断开。
- **请求日志查询契约不变。** 不改请求日志插件 schema，不新增 host/前缀过滤（`Path` 带 `https://<host>`
  前缀后，`path` 查询按完整 path 精确匹配），不新增 metrics 指标。

## 9. 部署要点

配置项（优先级 flag > 环境变量 > YAML > 默认）：

| Flag | 环境变量 | YAML | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `-proxy-addr` | `AIGATE_PROXY_ADDR` | `server.proxy-addr` | （空） | 代理监听地址；为空即关闭。非空时只在进程内额外启动独立代理监听（仅代理语义，不注册 `/v1/*`、`/admin/*`、`/ui/*` 路由），日志输出 `agent proxy listening`（带 `addr`）。 |

示例：

```bash
bin/aigate -proxy-addr 10.0.0.10:18080 ...
# 或
AIGATE_PROXY_ADDR=10.0.0.10:18080 bin/aigate ...
```

- **只监听内网。** 代理监听地址绑定受信内网 IP/网卡，不要用 `0.0.0.0` 或公网地址；管理面与 API 仍在
  主监听 `-addr` 上，不要通过代理端口访问管理面（代理端口只处理 `CONNECT`）。
- **默认关闭无副作用。** `-proxy-addr` 为空时不监听、不生成 CA、不读取代理配置，也不改变现有管理面、
  数据面与 WebUI 的启动与行为。
- **启动失败语义。** 代理启用时：CA 解密/解析失败或首次 CA 写入失败、`NewForwardProxy` 初始化失败、
  代理监听绑定失败或运行中监听出错，均按启动失败/进程失败处理（与主监听失败口径一致）。
- **出站安全。** 代理转发与 tunnel 拨号复用上游 SSRF 防护（URL 校验 + 拨号时重解析、永久拒绝规则
  始终拦截，不跟随重定向，不使用环境变量代理）。默认拒绝私网/回环目标；需要代理到私网目标时
  才显式放开 `-allow-private-upstreams`（沿用现有口径）。主机规则与 SSRF 校验是双重保护。
- **优雅停机。** 收到 `SIGINT`/`SIGTERM` 后，在现有 10 秒共享预算内：`srv.Shutdown` 排空数据面 →
  代理监听 `Shutdown`（失败仅记 Warn）→ MCP 网关 → Agent 审计写入器 → 请求日志 writer → 回调
  Dispatcher → 告警与 FinOps 评估循环 → 通知服务 → 护栏 → 用量派生投影 worker → webhook 队列。
  正在传输的 `CONNECT` 隧道直接关闭连接，不做额外排空。
- **多实例。** CA 与主机规则存于共享数据库：CA 首次由条件更新原子创建、所有实例加载同一张；主机
  规则每次 `CONNECT` 读取，修改立即在所有实例生效；叶证书缓存各实例独立，但由同一 CA 签发，
  客户端无感。
- **管理入口与依赖。** 管理面 `GET/PUT /admin/proxy/config`、`GET /admin/proxy/ca`；CLI 三条命令
  `proxy config-get`、`proxy config-update`、`proxy ca`；WebUI「设置 → Agent 透明代理」区块。
  代理链路本身不新增第三方依赖，也不依赖模型路由、计费或用量相关表。

更完整的配置项、启动安全自检与停机顺序见 [deploy.zh-CN.md](deploy.zh-CN.md)；管理接口字段见
[API.zh-CN.md](API.zh-CN.md) 与 [openapi.yaml](openapi.yaml)。
