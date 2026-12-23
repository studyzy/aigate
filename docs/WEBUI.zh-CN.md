# 管控 WebUI

AIGate 自带浏览器管理后台，编译进同一个二进制，不需要额外部署前端服务。

## 访问与登录

- 启动后打开 `http://<host>:8080/ui/`；访问 `/` 会自动 302 跳转到 `/ui/`。
- 登录凭据为管理员 token：`-init-admin-token`（或环境变量 `AIGATE_INIT_ADMIN_TOKEN`）
  初始化值，或任何 `role=admin` 用户的访问 token。
- token 只存在浏览器的 `sessionStorage`：关掉标签页即失效，不落 cookie，也不写 localStorage。
- 任意接口返回 401 会自动清掉本地 token 并跳回登录页。

## 页面

| 分组 | 页面 | 能力 |
| --- | --- | --- |
| 监控 | 总览 | 时间范围切换、请求与 token 趋势、模型与密钥计数、模型 Top、「本期花费」卡片（结算币种金额） |
| 监控 | 用量 | 8 个标签页：总览（区间合计卡片、每日趋势、模型 Top 5、密钥 Top 5）、模型 / 密钥 / 用户 / 分组 / 智能体 / 端点排名（可按花费、请求数、token、成功率或维度排序并分页，展开行查看按天趋势与 token 构成；智能体行展开按该智能体筛选的按天趋势，且不提供「查看明细」跳转，端点行另显示状态码构成）与请求明细（状态码、延迟、token 拆分、分页）；排名与总览读派生日报表，仅统计已记账且计入配额的请求（含失败）；保留 CSV 导出；排名带「花费（结算币）」列，明细带「智能体」列及「花费（模型币）」与「花费（结算币）」两列，智能体为空时显示「—」 |
| 监控 | 请求日志 | 独立页面：按起止时刻、密钥、模型、路径、状态码、流式、延迟区间与全文筛选，筛选与页码都写在 URL 上；列表只列元数据、分页，点开行看请求/响应正文（JSON 尝试美化、可复制）与请求/响应头，流式行标注正文为原始 SSE |
| 资源 | 供应商 | 按 `(provider, model_id)` 聚合模型条目，展开为凭据变体；支持凭据多选（已有 / 新建（名称 + API Key） / 无凭据）、上游地址与模型协议，「拉取模型」列出上游 `/models` 结果供勾选，并在每行展示解析出的能力摘要（显示名、上下文窗口、输出上限、图片、思考等级），勾选保存时随模型一起落库；上游没有该接口时用「添加模型」手动登记（模型 ID、显示名、上下文窗口、输出上限、是否支持图片、支持的 effort 等级），加入待创建列表后随表单一起保存，两个上限支持 `128K` / `1M` 简写；模型级显示名、每日配额、RPM/TPM 限流、能力参数与价目只配一次并事务同步全部变体；变体维护凭据、URL、启停与连通性测试；整组启停/重命名/删除；模型抽屉维护**模型能力**（上下文窗口、输出 Token 上限、是否支持图片、支持的 effort 等级）并显示当前生效价目状态；「价目」按钮打开价目抽屉：顶部是**计价设置**（计价币种下拉或手输 ISO 4217、启用峰谷定价、采信上游成本，改动后点「保存设置」写回模型），下方是历史版本列表（标出当前生效与引用用量数）与按生效时刻追加新版本的表单：四个计费项（输入 / 输出 / 缓存读 / 缓存写）按上下文档位 × 基础价/高峰价填写，首档是适用于全部上下文的默认档，后续档位按上下文最小 token 升序增加、留空即继承上一档（默认档高峰价留空继承基础价），所有单价按「每百万 token 的币种单位数」录入并换算为纳元字符串；关闭峰谷定价时隐藏高峰价列并提示所有时段按基础价计费；附峰谷时段编辑器，窗口可按星期多选或勾选「工作日」按计费日历判定工作日（未登记日期按周一至周五推断）；支持「追加价目（调价）」与「修正并重算历史」（确认后展示重算与跳过上游自报条数）；缓存写入价未配置为 0 且输入价 > 0 时提示缓存写入免费并要求确认；被用量引用的快照禁用删除并说明原因；模型服务候选上游显示凭据名 |
| 资源 | 凭据 | 列表（名称、API Key 掩码、模型/MCP 引用数、状态）、名称搜索、新建/编辑（名称 + API Key）、删除（被引用 409 提示） |
| 资源 | MCP 服务器 | 服务器列表（名称、别名、传输、URL、工具数、启停），行内「测试」「编辑」「删除」；新建/编辑抽屉配名称、别名、描述、传输、URL、鉴权方式、凭据下拉、自定义头、工具白/黑名单与超时，抽屉内「测试连接」调 `POST /admin/mcp/servers/test`（未保存）或 `POST /admin/mcp/servers/{id}/test`（已保存）；工具数按 `/admin/mcp/servers/{id}/tools` 懒加载，凭据明文不回显。路由始终可用，未登记服务器时为空列表，见 [docs/mcp.zh-CN.md](mcp.zh-CN.md) |
| 访问 | 密钥 | CRUD、模型绑定多选（含「所有模型」，`service_model_id=0` 通配）、RPM/TPM 输入与「按模型限流」行式编辑器、配额规则行式编辑、MCP 服务器多选与每服务器工具勾选（拉 `/admin/mcp/servers/{id}/tools`，空勾选 = 该服务器全部工具；编辑态全量替换 `mcp_servers`）、rotate 后一次性明文 |
| 访问 | 用户 | CRUD、角色与分组、rotate 后一次性明文 |
| 访问 | 分组 | CRUD、密钥级与全局配额规则 |
| 计费 | 计费日历 | 年历网格，点某天切换工作日/节假日、右键清除登记；「批量导入」每行一天（`YYYY-MM-DD,是否工作日,备注`）。未登记的日期按周一到周五为工作日推断 |
| 计费 | 汇率 | 选源币/目标币后列出该币种对的汇率版本，新增（数值最多 6 位小数，> 0 且 ≤ 1000）与删除；含义是「1 单位源币等于该数值单位的目标币」 |
| 系统 | 设置 | 默认配额、全局配额与作用域、用户密钥上限、平台结算币种（所有花费在记账时折算到该币种） |
| 系统 | Webhook | CRUD、投递记录 |
| 系统 | 导入 | 上传 JSON → 本地预览 → 写入并展示逐条结果 |

金额在接口里一律是记账时的整数纳元（1 单位 = `1_000_000_000` 纳元），并以十进制字符串传输；界面用字符串 / BigInt 换算展示，汇率 `rate_micros` 仍为微元比率。
价目按生效时刻追加（调价不回溯历史），录入错误的已有快照走「修正并重算历史」。计价/结算币种下拉只是常用选项（CNY、USD、HKD、EUR、
GBP、JPY、SGD、AUD、CAD、KRW），也可手输任意 ISO 4217 三位代码。

**供应商协议探测**：上游模型可维护多个对话协议（`openai-responses`、`anthropic-messages`、`openai-completions`，可多选）或单个非对话协议；供应商抽屉填好上游地址与凭据后自动调用 `POST /admin/provider-models/probe-protocols` 探测对话协议端点并预选协议（不覆盖已手动勾选的协议），也可点「重新探测」强制回填；供应商页行内展示该供应商的协议集合。

## 模型服务页

「模型服务」页（`/admin/service-models`）管理下游对外模型名。合并回 `ai_model` 单表后，上游模型
（供应商页）与下游服务模型（本页）是同一张表的两类行，接口以 `kind`（`up` / `down`）区分
（上游行的协议集合在 `protocol_types`）；本页只操作 `kind=down` 的行。

- **简单路由 / 自动路由两个 Tab**：页头下方按策略的 `category` 把模型服务分为「简单路由」
  （`simple`：`simple-shuffle`、`least-busy`、`latency-based`、`usage-based`、`cost-based`）与
  「自动路由」（`auto`：`decision`、`llm`、`keyword`）两个 Tab（显示各自数量，默认「简单路由」；
  归类一律取 `GET /admin/service-models/strategies` 下发的 `category`，策略不在目录里时归简单路由）。
  「新建模型服务」按当前 Tab 限定策略：新建抽屉的策略下拉只列本类策略，默认策略为简单 →
  `simple-shuffle`、自动 → `decision`（该类没有时取该类首个策略）。已有模型的「路由设置」抽屉
  中策略下拉展示全部策略并按类别分组（`optgroup`），允许跨类切换，保存后模型移到另一 Tab。
- **行操作**：每行提供「路由设置」「预览」「编辑」「删除」。
  - 「路由设置」抽屉把路由策略、策略参数与上游候选边合在一处配置；候选边管理优先级、
    启停与自动创建标记。
  - 「编辑」抽屉只维护模型自身的基本信息与能力（名称、展示名、描述、启停、上下文窗口、输出上限、
    是否支持图片、effort 等级）。
  - 「删除」需确认，级联清理该下游名的关联边、密钥绑定与 `scope=model` 护栏绑定。
- **新建服务模型**：一个新的抽屉在一个表单里配齐基本信息、能力、路由策略与参数、候选边。
- **策略参数可视化编辑**：策略参数不再只靠原始 JSON 文本域，按 `GET /admin/service-models/strategies`
  下发的字段渲染成表单——`simple-shuffle` 的 `weights` 是「上游 → 权重」行编辑器（每行从
  `/admin/provider-models` 的**全部上游行**里选一个，填 1..10000 的整数权重，可增删行；空行与
  越界权重忽略、不提交），`default_weight` 是数字输入；`latency-based` 的 `max_samples`/
  `buffer_percent` 是数字输入；其余 `json` 字段（含未知字段）仍用 JSON 文本域承接；`model` 字段
  （`decision` 的 `decision_model_id`、`llm` 的 `llm_model_id`）是下拉，按字段声明的 `model_mode`
  过滤 `/admin/provider-models` 中的 `kind !== "down"` 行：`model_mode=decisions` 只列决策协议行
  （`openai-decisions`/`systemone`），`model_mode=chat` 只列 chat 协议行（`openai-completions`/
  `anthropic-messages`/`openai-responses`/`gemini-generate-content`），没有可选模型时显示空态提示；
  该过滤对所有 `type=model` 字段无条件生效：字段未声明 `model_mode` 时按 `decisions` 过滤（不列出
  全部上游）；
  `keyword` 的 `rules`（`keyword_rules` 类型）是规则行编辑器：每行一个关键字输入（逗号分隔）+
  目标上游下拉（选项取 `/admin/provider-models` 的全部上游行，已保存但目录里没有的 ID 保留为
  选项）+ 删除按钮，可「新增规则」，规则数组以配置数组承接、不转成 JSON 文本。
- **候选边**：候选边下拉仍只列 `/admin/provider-models` 中的上游行（`up` 行）。合并后的
  `ai_model_targets.upstream_id` 在 API 层已允许指向 `down` 行（数据面递归解析，见
  [docs/API.zh-CN.md](API.zh-CN.md) §2/§3.11），但当前 UI 的候选边选择器尚未提供下游模型。
- **预览图**：预览抽屉先跑一次策略（`POST /admin/service-models/{id}/preview`，`decision` 策略
  会真实调用决策模型、`llm` 策略会真实调用配置的 chat 模型），再用三层图展示「候选上游卡片 → 路由策略与参数 → 下游模型」：上层只读
  该下游名的候选边（`GET /admin/service-models/{id}/targets`）按上游去重，`up` 行显示
  「模型名 · 凭据 · #id」，指向 `down` 行的边只显示 `#id`；中层显示本次命中的策略标题与参数
  （仅当结果的 `strategy` 与保存的 `routing_strategy` 一致时才展示保存的参数）；下层是下游模型
  卡片（展示名、对外名与能力摘要）；结果信息条显示策略、`cause` 与 `#provider_model_id`。
  所有候选卡片一视同仁，**没有选中态**；候选边加载中/失败/为空均有对应占位提示。

计价相关的三个配置（币种、峰谷开关、采信上游成本）属于**价目**，在价目抽屉里改；模型编辑抽屉只管
模型自身的能力与身份。这四个能力字段都是**纯声明**：配置后经数据面 `GET /v1/models` 原样下发给下游 Agent，
让它们自行判断该模型的上下文多大、能否收图、有哪些 effort 可选；网关自身不据此做任何
逻辑处理，输出长度仍只由密钥级 `max_tokens` 限制。

**限流输入**（RPM = 每分钟请求数，TPM = 每分钟 token 数）在密钥页与供应商模型页都有，
`0` = 不限（缺省值）。密钥页除整体 RPM/TPM 外，「按模型限流」编辑器可按下游服务模型名
（`down` 行的 `ai_model.name`，下拉取 `/admin/service-models`）逐行设置该模型的 RPM/TPM，对应接口
的 `model_rpm_limit` / `model_tpm_limit` 两个映射；保存时两个映射**分别按指标整体替换**
（映射中未列出的模型该指标被清空，`{}` 清空该指标），只有非零项会回显。供应商模型页的
RPM/TPM 对应上游模型行（`model_type='up'`）的 `ai_model.rpm_limit` / `tpm_limit`，按模型组事务同步到全部凭据变体，对实际选中的那条上游模型生效。
三组桶（密钥整体、密钥 × 下游模型、上游模型）互不混用，固定 60 秒窗口；配置实时查库，
保存后立即生效。详见 [docs/deploy.zh-CN.md](deploy.zh-CN.md) 的「限流」。

界面支持 English / 简体中文，默认跟随浏览器语言，切换即时生效并记忆在 `localStorage`。

界面支持亮色 / 暗色 / 跟随系统三态主题（默认跟随系统），切换控件在顶栏语言切换旁与登录页右上角，偏好记忆在 `localStorage` 的 `aigate.ui.theme`；切换即时生效，暗色下图表、弹窗遮罩与代码块同样适配。

## 构建

前端源码在 `webui/`（React + TypeScript + Vite + Tailwind）。

```bash
make build          # 先 pnpm build 生成 internal/webui/dist，再 go build
make build-webui    # 只构建前端
make test-webui     # 前端单测（Vitest）
make test-e2e-webui # 浏览器端到端（Playwright + 真实二进制 + mock 上游）
```

`internal/webui/dist` 只提交了占位 `.gitkeep`：没有 node 环境时 `go build ./...` 仍可
编译，此时访问 `/ui/` 会看到提示构建方式的页面。Docker 镜像走 `Dockerfile` 的 node
阶段，产物始终是真实前端。

## 本地开发

```bash
make run            # 网关监听 :8080
pnpm --dir webui dev  # Vite dev server :5173，代理 /admin、/api、/v1 到 :8080
```

## 约束

- 前端只调用现有管理面接口，不改变任何 API 契约；字段类型手写对齐 `docs/openapi.yaml`。
- SPA 挂载在 `/ui/` 前缀内，未知路径回退到 `index.html`，不影响 `/admin`、`/api`、`/v1` 的 404 语义。
