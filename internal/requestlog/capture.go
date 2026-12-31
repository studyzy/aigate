//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

package requestlog

// 本文件实现数据面的边缘采集中间件：只拦推理入口，读请求体前缀后还原完整 body，
// 包装 ResponseWriter 累积响应，最后组装一条 Entry 投递给 Sink。
// 采集与投递失败都不影响数据面响应；契约文件保持零内部依赖，本文件同样只用标准库。

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/piimask"
)

// MaxCapturedResponseBytes 是响应正文的采集上限；请求正文上限跟随数据面请求体上限
// （-max-request-body-mb），由调用方通过 Middleware 传入，保证被接受的请求体完整入库。
const MaxCapturedResponseBytes = 1 << 20

// responseCaptureHeadroom 是响应采集保留的余量：先按「上限 + 余量」累积再掩码，
// 掩码完成后才截断到上限，避免跨在截断边界的 PII 只留下未掩码的前缀。
const responseCaptureHeadroom = 64 << 10

// RequestIDHeader 是回给客户端、并与日志行 id 对齐的响应头。
const RequestIDHeader = "X-AIGate-Request-Id"

// 内部模型调用在请求日志中的合成路径。自动路由判定与护栏裁判类内部调用不经过数据面
// 推理入口，用固定路径区分来源，便于 /admin/request-logs?path= 精确筛选。
const (
	InternalPathRoutingDecision   = "/internal/routing/decision"
	InternalPathRoutingLLM        = "/internal/routing/llm"
	InternalPathGuardrailDecision = "/internal/guardrail/decision"
	InternalPathGuardrailLLM      = "/internal/guardrail/llm"
)

// requestIDContextKey 是采集到的请求日志行 ID 的 context 键（空结构体避免跨包冲突）。
type requestIDContextKey struct{}

// WithRequestID 把请求日志行 ID 注入请求上下文，供数据面记账关联。
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDContextKey{}, id)
}

// RequestIDFromContext 读取请求日志采集到的行 ID；未采集时返回空串。
func RequestIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(requestIDContextKey{}).(string)
	return id
}

// internalLogKey 是内部调用请求日志记录器的 context 键。
type internalLogKey struct{}

// internalLog 由采集中间件注入请求 ctx，供路由判定与护栏在内部直连模型调用完成后
// 补记一条请求日志。apiKeyHash 与正文上限沿用外层请求取值，使内部调用行可按密钥过滤、
// 并与外层行使用同一套截断规则。
type internalLog struct {
	sink                Sink
	apiKeyHash          string
	maxRequestBodyBytes int64
}

// withInternalLog 把内部调用日志记录器注入上下文。
func withInternalLog(ctx context.Context, rec *internalLog) context.Context {
	return context.WithValue(ctx, internalLogKey{}, rec)
}

// InternalCall 描述一次网关内部模型调用（路由判定 / 护栏裁判 / 模板生成）的日志内容。
// 这些调用不经过数据面 HTTP 中间件，由调用方提供合成路径、选中的上游模型与
// 发往上游的请求/响应正文。
type InternalCall struct {
	// Path 是合成路径，应取本包的 InternalPath* 常量。
	Path            string
	Model           string
	ProviderModelID uint
	StatusCode      int
	LatencyMS       int
	RequestBody     []byte
	ResponseBody    []byte
}

// RecordInternalCall 把一次内部模型调用记为一条请求日志行，返回该行 ID。
// 仅在请求日志启用且调用发生在被采集的外层请求内生效：ctx 没有中间件注入的记录器时
// 返回空串，不做任何事。正文复用外层请求的 PII Recorder 掩码并遵循与外层相同的截断上限；
// StatusCode 为 0（未拿到上游响应）时按 502 记录。
func RecordInternalCall(ctx context.Context, call InternalCall) string {
	if ctx == nil {
		return ""
	}
	rec, _ := ctx.Value(internalLogKey{}).(*internalLog)
	if rec == nil || rec.sink == nil {
		return ""
	}
	requestBody := call.RequestBody
	responseBody := call.ResponseBody
	if pr := piimask.RecorderFrom(ctx); pr != nil {
		requestBody = []byte(pr.Apply(string(requestBody)))
		responseBody = []byte(pr.Apply(string(responseBody)))
	}
	truncated := int64(len(call.RequestBody)) > rec.maxRequestBodyBytes
	if int64(len(requestBody)) > rec.maxRequestBodyBytes {
		requestBody = requestBody[:rec.maxRequestBodyBytes]
		truncated = true
	}
	if len(responseBody) > MaxCapturedResponseBytes {
		responseBody = responseBody[:MaxCapturedResponseBytes]
		truncated = true
	}
	status := call.StatusCode
	if status == 0 {
		status = http.StatusBadGateway
	}
	id := NewRequestID()
	rec.sink.Submit(Entry{
		ID:              id,
		CreatedAt:       time.Now().UTC(),
		Method:          http.MethodPost,
		Path:            call.Path,
		Model:           call.Model,
		ProviderModelID: call.ProviderModelID,
		APIKeyHash:      rec.apiKeyHash,
		StatusCode:      status,
		LatencyMS:       call.LatencyMS,
		RequestBody:     string(requestBody),
		ResponseBody:    string(responseBody),
		RequestHeaders:  "{}",
		ResponseHeaders: "{}",
		Error:           statusClass(status),
		Truncated:       truncated,
	})
	return id
}

// Sink 是采集结果的下游出口（由异步 Writer 实现），Submit 必须非阻塞。
type Sink interface {
	Submit(e Entry)
}

// providerModelKey 是请求上下文中上游模型记录器的键。
type providerModelKey struct{}

// providerModelRecorder 记录本轮请求最后一次选中/尝试的上游模型 ID。
// 数据面与采集中间件通过请求上下文共享同一实例，并以互斥锁保证并发安全。
type providerModelRecorder struct {
	mu              sync.Mutex
	providerModelID uint
}

// withProviderModelRecorder 把记录器注入上下文，供后续子上下文继承。
func withProviderModelRecorder(ctx context.Context, rec *providerModelRecorder) context.Context {
	return context.WithValue(ctx, providerModelKey{}, rec)
}

// RecordProviderModel 记录本轮请求最后一次选中/尝试的上游模型 ID（后写覆盖先写）。
// 上下文没有记录器时直接返回，不 panic：未启用请求日志（未经过本包中间件）时调用是安全的空操作。
func RecordProviderModel(ctx context.Context, providerModelID uint) {
	rec, ok := ctx.Value(providerModelKey{}).(*providerModelRecorder)
	if !ok || rec == nil {
		return
	}
	rec.mu.Lock()
	rec.providerModelID = providerModelID
	rec.mu.Unlock()
}

// capturedPaths 是唯一会被采集的推理入口（POST + 精确路径），其余一律直通。
var capturedPaths = map[string]struct{}{
	"/v1/chat/completions": {},
	"/v1/messages":         {},
	"/v1/responses":        {},
	"/v1/decisions":        {},
	"/decisions":           {},
	"/v1/systemone":        {},
	"/systemone":           {},
}

// Middleware 包装 next：命中推理入口时采集一次请求/响应并投递给 sink，否则原样直通。
// maxRequestBodyBytes 是请求正文采集上限，应与数据面请求体上限一致；<= 0 时退回 1 MiB。
func Middleware(next http.Handler, sink Sink, maxRequestBodyBytes int64) http.Handler {
	return captureMiddleware(next, sink, maxRequestBodyBytes, nil)
}

// captureOverride 是代理采集入口的可选覆盖项：非 nil 时用代理会话传入的 AIGate 密钥哈希
// 替代从请求头提取的身份哈希、给日志行 Path 加上 https://<host> 前缀，并改用代理专用的
// 四类推理路由采集匹配；为 nil 时与数据面原有行为完全一致。
type captureOverride struct {
	apiKeyHash string
	host       string
}

// captureEligible 判断当前采集模式下的请求是否应被采集：数据面沿用 shouldCapture（含决策路由），
// 代理模式使用代理专用的四类推理路由匹配（设计 §4.7）。
func captureEligible(r *http.Request, override *captureOverride) bool {
	if override != nil {
		return shouldCaptureProxy(r)
	}
	return shouldCapture(r)
}

// captureMiddleware 是 Middleware 与 ProxyMiddleware 共享的采集实现；override 为 nil 时
// 与数据面原有行为完全一致：身份哈希从请求头提取、Path 原样记录、采集条件沿用 shouldCapture。
func captureMiddleware(next http.Handler, sink Sink, maxRequestBodyBytes int64, override *captureOverride) http.Handler {
	if maxRequestBodyBytes <= 0 {
		maxRequestBodyBytes = MaxCapturedResponseBytes
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !captureEligible(r, override) {
			next.ServeHTTP(w, r)
			return
		}

		// 请求 ID 在调用 next 之前写入响应头，保证客户端能拿到并与日志行对齐。
		// 两侧都是 generate-if-empty，因此外层无论是本层还是日志回调，任一包裹顺序都共享同一 ID，
		// trace 与请求日志可对账。不变量：写入方（当前仅 callback）只允许写 32 位 hex，这里不做 TrimSpace 等净化。
		id := w.Header().Get(RequestIDHeader)
		if id == "" {
			id = NewRequestID()
		}
		w.Header().Set(RequestIDHeader, id)

		// 身份只取哈希：x-api-key 优先、其次 Authorization: Bearer，最后回退 Gemini 的 x-goog-api-key。
		// 请求头在进入 next 之前取，代表边缘看到的原始请求。
		// 代理入口直接使用 CONNECT 会话传入的 AIGate 密钥哈希，不读取请求头凭据，
		// 避免取到供应商 key 的哈希。
		var apiKeyHash string
		entryPath := r.URL.Path
		if override != nil {
			apiKeyHash = override.apiKeyHash
			entryPath = "https://" + override.host + r.URL.Path
		} else {
			apiKeyHash = credentialHash(r)
		}
		requestHeaders := filterHeaders(r.Header)

		// 读请求体前缀后必须还原完整 body：prefix + 未读的 r.Body 拼回原始字节流，
		// 这样超过上限的请求仍会被数据面的请求体读取判为 413，语义不变。
		original := r.Body
		prefix, err := io.ReadAll(io.LimitReader(original, maxRequestBodyBytes+1))
		if err != nil {
			logger.Warn("request log: read request body prefix failed", "error", err)
		}
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(prefix), original))

		model, stream := parseRequestMeta(r, prefix)

		// 日志掩码：护栏命中区间通过 ctx 里的 Recorder 汇集，组装 Entry 前统一替换。
		// ctx 已有 Recorder（外层 callback 先装）时复用同一个，两侧掩码结果一致。
		// 上游模型记录器同样随请求上下文注入，数据面在转发时调用 RecordProviderModel 记录最后
		// 选中/尝试的上游模型；日志未启用（未经过本中间件）时该调用为空操作。
		ctx := piimask.WithRecorder(r.Context(), piimask.NewRecorder())
		pmRec := &providerModelRecorder{}
		ctx = withProviderModelRecorder(ctx, pmRec)
		ctx = WithRequestID(ctx, id)
		ctx = logger.WithField(ctx, "request_id", id)
		ctx = withInternalLog(ctx, &internalLog{
			sink:                sink,
			apiKeyHash:          apiKeyHash,
			maxRequestBodyBytes: maxRequestBodyBytes,
		})
		r = r.WithContext(ctx)

		cw := &captureWriter{w: w, statusCode: http.StatusOK}
		start := time.Now()
		cw.start = start
		next.ServeHTTP(cw, r)
		latencyMS := int(time.Since(start).Milliseconds())
		pmRec.mu.Lock()
		providerModelID := pmRec.providerModelID
		pmRec.mu.Unlock()

		// 先掩码再截断：截断边界若切在 PII 中间，先掩码能救回完全落在 prefix 内的片段。
		// 是否截断按掩码前的采集长度判定，避免掩码缩短正文后把已丢弃的尾部误标为完整。
		rec := piimask.RecorderFrom(r.Context())
		requestBody := prefix
		if rec != nil {
			requestBody = []byte(rec.Apply(string(requestBody)))
		}
		responseBody := cw.buf.String()
		if rec != nil {
			responseBody = rec.Apply(responseBody)
		}
		truncated := cw.truncated || int64(len(prefix)) > maxRequestBodyBytes
		if int64(len(requestBody)) > maxRequestBodyBytes {
			requestBody = requestBody[:maxRequestBodyBytes]
			truncated = true
		}
		// 先掩码后截断：余量区让跨边界的原文完整参与替换，最终输出仍受上限约束。
		if len(responseBody) > MaxCapturedResponseBytes {
			responseBody = responseBody[:MaxCapturedResponseBytes]
			truncated = true
		}

		e := Entry{
			ID:              id,
			CreatedAt:       time.Now().UTC(),
			Method:          r.Method,
			Path:            entryPath,
			Model:           model,
			ProviderModelID: providerModelID,
			APIKeyHash:      apiKeyHash,
			StatusCode:      cw.statusCode,
			LatencyMS:       latencyMS,
			TTFTMS:          cw.ttftMS,
			Stream:          stream,
			RequestBody:     string(requestBody),
			ResponseBody:    responseBody,
			RequestHeaders:  requestHeaders,
			ResponseHeaders: filterHeaders(cw.Header()),
			Error:           statusClass(cw.statusCode),
			Truncated:       truncated,
		}
		// Submit 由契约保证非阻塞；同步调用使投递在 ServeHTTP 返回前完成，不等待落库。
		sink.Submit(e)
	})
}

// shouldCapture 判断是否为「POST + 固定推理入口或 Gemini generateContent 入口」。
func shouldCapture(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	if _, ok := capturedPaths[r.URL.Path]; ok {
		return true
	}
	return isGeminiGeneratePath(r.URL.Path)
}

// isGeminiGeneratePath 判断是否为 Gemini 的 generateContent / streamGenerateContent 路径（模型名可含斜杠）。
func isGeminiGeneratePath(path string) bool {
	if !strings.HasPrefix(path, "/v1beta/models/") {
		return false
	}
	return strings.HasSuffix(path, ":generateContent") || strings.HasSuffix(path, ":streamGenerateContent")
}

// NewRequestID 生成 16 随机字节的 32 位十六进制请求 ID，供 MCP 等非采集路径复用同一格式。
func NewRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 在 Go 1.24 下实际不会返回错误；万一发生仍返回合法 32 位 hex。
		logger.Warn("request log: generate request id failed", "error", err)
	}
	return hex.EncodeToString(b[:])
}

// credentialHash 按数据面取键顺序解析凭据，只返回 hex(sha256(token))，缺失时为 ""。
// 该值与 model.HashToken / api_keys.proxy_token_hash 完全一致，但本包不 import internal/model。
func credentialHash(r *http.Request) string {
	token := strings.TrimSpace(r.Header.Get("x-api-key"))
	if token == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
	}
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("x-goog-api-key"))
	}
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// headerDenied 报告采集头是否命中黑名单：凭据类（Authorization / Proxy-Authorization /
// Cookie / Set-Cookie，以及任何 *-key / *-token / *-secret / *-password 结尾的头）与
// 传输/框架头不入库；其余请求头与响应头（含各类自定义头）原样记录。
func headerDenied(key string) bool {
	k := strings.ToLower(key)
	for _, suffix := range []string{"-key", "-token", "-secret", "-password"} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	switch k {
	case "authorization", "proxy-authorization", "cookie", "set-cookie",
		"connection", "keep-alive", "proxy-connection", "transfer-encoding",
		"te", "trailer", "upgrade", "content-length":
		return true
	}
	return false
}

// filterHeaders 把黑名单外的头原样序列化为 JSON 对象字符串；无命中时为 "{}"。
func filterHeaders(h http.Header) string {
	kept := make(http.Header, len(h))
	for k, v := range h {
		if !headerDenied(k) {
			kept[k] = v
		}
	}
	b, err := json.Marshal(kept)
	if err != nil {
		// map[string][]string 的 json.Marshal 不会失败；保底返回空对象，不影响数据面。
		logger.Warn("request log: marshal headers failed", "error", err)
		return "{}"
	}
	return string(b)
}

// parseBodyMeta 尽力解析请求体中的 model / stream 字段，失败时返回零值。
func parseBodyMeta(body []byte) (model string, stream bool) {
	var v struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return "", false
	}
	return strings.TrimSpace(v.Model), v.Stream
}

// parseRequestMeta 提取请求日志的 model 与 stream：Gemini 入口的模型与流式标记在 URL 中，其余入口读 body。
func parseRequestMeta(r *http.Request, body []byte) (model string, stream bool) {
	if isGeminiGeneratePath(r.URL.Path) {
		rest := strings.TrimPrefix(r.URL.Path, "/v1beta/models/")
		idx := strings.LastIndex(rest, ":")
		if idx < 0 {
			return strings.TrimPrefix(strings.TrimSpace(rest), "models/"), false
		}
		return strings.TrimPrefix(strings.TrimSpace(rest[:idx]), "models/"), rest[idx+1:] == "streamGenerateContent"
	}
	return parseBodyMeta(body)
}

// statusClass 把 >=400 的状态码归类为一段英文状态文本；成功请求返回空串。
func statusClass(code int) string {
	if code < http.StatusBadRequest {
		return ""
	}
	if text := http.StatusText(code); text != "" {
		return text
	}
	// 非标准状态码兜底，保证 error 非空。
	if code < http.StatusInternalServerError {
		return "client error"
	}
	return "server error"
}

// captureWriter 包装 ResponseWriter：透传语义的同时累积响应正文到上限。
type captureWriter struct {
	w           http.ResponseWriter
	statusCode  int
	wroteHeader bool
	start       time.Time
	ttftMS      int
	buf         bytes.Buffer
	truncated   bool
	dropped     bool
}

func (cw *captureWriter) Header() http.Header { return cw.w.Header() }

func (cw *captureWriter) WriteHeader(code int) {
	if cw.wroteHeader {
		return
	}
	cw.wroteHeader = true
	cw.statusCode = code
	cw.w.WriteHeader(code)
}

func (cw *captureWriter) Write(p []byte) (int, error) {
	if cw.ttftMS == 0 && len(p) > 0 && !cw.start.IsZero() {
		cw.ttftMS = int(time.Since(cw.start).Milliseconds())
		if cw.ttftMS == 0 {
			cw.ttftMS = 1
		}
	}
	if !cw.wroteHeader {
		cw.WriteHeader(http.StatusOK)
	}
	// 先累积 handler 试图写出的字节；底层 Write 的错误原样透传给调用方，
	// 但既不 panic 也不阻止之后组装并投递 Entry。
	cw.accumulate(p)
	return cw.w.Write(p)
}

// Flush 透传 http.Flusher 语义给底层（流式 SSE 需要）。
func (cw *captureWriter) Flush() {
	if f, ok := cw.w.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap 供 http.ResponseController 取得底层 ResponseWriter。
func (cw *captureWriter) Unwrap() http.ResponseWriter { return cw.w }

// accumulate 按「最终上限 + 余量」累积：余量供掩码完整匹配跨边界的原文，
// 到余量上限后只置 dropped/truncated、不再追加；空写入不改变状态。
func (cw *captureWriter) accumulate(p []byte) {
	if cw.dropped || len(p) == 0 {
		return
	}
	remaining := MaxCapturedResponseBytes + responseCaptureHeadroom - cw.buf.Len()
	if len(p) > remaining {
		cw.buf.Write(p[:remaining])
		cw.dropped = true
		cw.truncated = true
		return
	}
	cw.buf.Write(p)
	if cw.buf.Len() > MaxCapturedResponseBytes {
		// 按掩码前的采集长度判定截断，掩码缩短正文也不能把已丢弃的尾部误标为完整。
		cw.truncated = true
	}
}
