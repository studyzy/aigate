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

package assistant

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
)

// 执行器默认与安全相关常量。
const (
	// defaultMaxResultBytes 是模型可见工具结果的默认上限（设计 §6.10：16 KiB）。
	defaultMaxResultBytes = 16 << 10
	// maxAuditTargetValueRunes 是台账 query_target_ids 单个值的最大字符数。
	maxAuditTargetValueRunes = 128
	// maxErrorSummaryRunes 是非 2xx 错误摘要的最大字符数。
	maxErrorSummaryRunes = 512
)

// 模型可见错误正文的稳定英文消息（不含内部错误细节）。
const (
	errOperationNotApproved   = "operation not approved"
	errInvalidInvocation      = "invalid invocation"
	errRunContextUnavailable  = "assistant run context is unavailable"
	errExecutorNotConfigured  = "executor is not configured"
	errOperationNotPermitted  = "operation is not permitted by the executor catalog"
	errRouterUnavailable      = "operation router is unavailable"
	errInvalidOperationResult = "invalid operation request"
	errUnprocessableResult    = "tool result could not be processed safely"
)

// 台账 outcome 取值：每次调用的最终归类。
const (
	execOutcomeOK        = "ok"
	execOutcomeFileReady = "file_ready"
	execOutcomeDenied    = "denied"
	execOutcomeError     = "error"
	execOutcomeNon2xx    = "non_2xx"
)

// truncatedResultMessage 是 JSON 结果超限时的稳定截断消息。
const truncatedResultMessage = "tool result exceeded the size limit and was truncated"

// RunInfo 是一次工具调用所属运行的安全上下文：管理员身份、会话/运行标识、模式快照与
// 当前管理员认证头（仅用于按认证来源转发，绝不整体复制给内层请求）。
type RunInfo struct {
	AdminID       uint
	AdminUsername string
	SessionID     string
	RunID         string
	Mode          string
	AuthHeaders   http.Header
}

// runInfoContextKey 是 RunInfo 在 context 中的私有键类型。
type runInfoContextKey struct{}

// WithRunInfo 将运行上下文写入 context；ctx 为 nil 时以背景 context 兜底。
func WithRunInfo(ctx context.Context, info RunInfo) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, runInfoContextKey{}, info)
}

// RunInfoFrom 读取运行上下文；未设置时返回零值与 false。
func RunInfoFrom(ctx context.Context) (RunInfo, bool) {
	if ctx == nil {
		return RunInfo{}, false
	}
	info, ok := ctx.Value(runInfoContextKey{}).(RunInfo)
	if !ok {
		return RunInfo{}, false
	}
	return info, true
}

// approvalGrantContextKey 是审批授权 ID 在 context 中的私有键类型。
type approvalGrantContextKey struct{}

// WithApprovalGrant 将审批授权 ID 写入 context（Task 10 的闸门在批准后注入）。
// 执行器不会仅凭该值跳过 GrantChecker.Consume/Finish 校验。
func WithApprovalGrant(ctx context.Context, approvalID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, approvalGrantContextKey{}, approvalID)
}

// ApprovalGrantFrom 读取审批授权 ID；缺失或为空时返回 ("", false)。
func ApprovalGrantFrom(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	approvalID, ok := ctx.Value(approvalGrantContextKey{}).(string)
	if !ok || strings.TrimSpace(approvalID) == "" {
		return "", false
	}
	return approvalID, true
}

// toolCallIDFromContext 读取框架注入的工具调用 ID 并去除首尾空白；无上下文时返回空串。
func toolCallIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	toolCallID, ok := tool.ToolCallIDFromContext(ctx)
	if !ok {
		return ""
	}
	return strings.TrimSpace(toolCallID)
}

// GrantChecker 是一次性执行授权检查器：Task 10 的 ApprovalService 实现该接口。
// Consume 在每次需授权调用入口验证并原子消费授权（approval_id + args_sha256 + 已 claim），
// 返回本次审批 ID；Finish 在执行完成（或消费授权后因不变量失败）时登记最终结果。
type GrantChecker interface {
	Consume(ctx context.Context, inv *Invocation) (approvalID string, err error)
	Finish(ctx context.Context, approvalID string, executed bool, httpStatus int)
}

// ApprovedInvocationProvider 是可选接口：审批服务在授权消费（claim）成功后为执行器提供
// 合并了管理员秘密字段的执行调用（仅用于出站 HTTP 请求；审计仍使用原模型调用）。
type ApprovedInvocationProvider interface {
	ExecutionInvocation(ctx context.Context, approvalID string) (*Invocation, error)
}

// ExecDeps 是执行器依赖；Store、Events、Approvals 可为 nil（单元测试/只读路径）。
// Catalog 是执行器的权威目录：Execute 用它校验 Invocation、决定授权/文件输出分类；
// Catalog 为 nil 时执行器拒绝所有调用（"executor is not configured"）。
type ExecDeps struct {
	Mux            http.Handler
	Store          *model.Store
	Sanitizer      *Sanitizer
	Events         EventSink
	Approvals      GrantChecker
	Clock          func() time.Time
	MaxResultBytes int
	Catalog        *Catalog
}

// ExecResult 是一次工具执行的结果。Body 已是模型可见的安全正文（JSON 或文本）；
// FileReady 仅在文件导出调用时非 nil；SecretOnce 是仅经内存事件交付的一次性明文映射；
// AuditID 为成功写入的台账行 ID（未写入为 0）。
type ExecResult struct {
	StatusCode int
	Body       []byte
	Redacted   bool
	Truncated  bool
	FileReady  *FileReady
	SecretOnce map[string]string
	AuditID    uint
}

// Executor 在进程内受限 mux 上执行规范化调用：校验授权不变量、按认证来源转发凭据、
// 限长读取响应、先脱敏再截断，并为每次调用记录台账。
type Executor struct {
	mux            http.Handler
	store          *model.Store
	sanitizer      *Sanitizer
	events         EventSink
	approvals      GrantChecker
	clock          func() time.Time
	maxResultBytes int
	catalog        *Catalog
}

// NewExecutor 构造执行器并回填默认依赖：脱敏器、时钟（time.Now）与结果上限（16 KiB）。
func NewExecutor(d ExecDeps) *Executor {
	e := &Executor{
		mux:            d.Mux,
		store:          d.Store,
		sanitizer:      d.Sanitizer,
		events:         d.Events,
		approvals:      d.Approvals,
		clock:          d.Clock,
		maxResultBytes: d.MaxResultBytes,
		catalog:        d.Catalog,
	}
	if e.sanitizer == nil {
		e.sanitizer = NewSanitizer()
	}
	if e.clock == nil {
		e.clock = time.Now
	}
	if e.maxResultBytes <= 0 {
		e.maxResultBytes = defaultMaxResultBytes
	}
	return e
}

// now 返回执行器时钟的当前时间。
func (e *Executor) now() time.Time {
	return e.clock()
}

// Execute 执行一次调用并返回模型可见结果；不返回 Go error，所有预期失败/不变量失败都表现为
// 脱敏 JSON 错误正文并记录台账。
//
// 顺序不变量：
//  1. nil Invocation 直接拒绝；缺失/无效 RunInfo（未设置、AdminID=0 或 RunID 为空）在消费授权前拒绝。
//  2. 必须以 Executor 持有的权威目录校验 Invocation：op ID 必须存在于 Catalog，Op 拷贝的
//     Method/Path、Req.Method 必须与目录一致，Req.Path 必须匹配目录路径模板；授权需求、
//     FileOutput 分类与文件输出收窄一律取自目录元数据而非 Invocation 里可伪造的标志。
//  3. 非读或敏感读必须经 Approvals.Consume 取得一次性授权；上下文里的 WithApprovalGrant 不能替代。
//  4. 文件输出不执行 HTTP、不读响应体，仅发布 file_ready 事件。
//  5. 认证只从 RunInfo.AuthHeaders 按 Authorization 优先、其次 Cookie(+X-CSRF-Token) 注入；
//     Invocation 里的保留头一律剔除（纵深防御手工构造的 Invocation）。
//  6. 消费授权后若发生路由缺失等不变量失败，调用 Finish(false, 0)。
func (e *Executor) Execute(ctx context.Context, inv *Invocation) ExecResult {
	if ctx == nil {
		ctx = context.Background()
	}
	started := e.now()
	if inv == nil {
		return ExecResult{Body: toolErrorBody(errInvalidInvocation)}
	}
	info, hasInfo := RunInfoFrom(ctx)
	if !hasValidRunInfo(hasInfo, info) {
		// 缺失/无效运行上下文先于 Consume 拒绝：不得消费或收尾任何授权。
		res := ExecResult{Body: toolErrorBody(errRunContextUnavailable)}
		return e.finalizeAudit(ctx, inv, info, "", 0, execOutcomeError, started, res)
	}
	if e.catalog == nil {
		res := ExecResult{Body: toolErrorBody(errExecutorNotConfigured)}
		return e.finalizeAudit(ctx, inv, info, "", 0, execOutcomeError, started, res)
	}
	meta, ok := e.catalog.Ops[inv.Op.ID]
	if !ok || inv.Op.Method != meta.Method || inv.Op.Path != meta.Path ||
		!strings.EqualFold(inv.Req.Method, meta.Method) ||
		!matchCatalogPathTemplate(meta.Path, inv.Req.Path) {
		res := ExecResult{Body: toolErrorBody(errOperationNotPermitted)}
		return e.finalizeAudit(ctx, inv, info, "", 0, execOutcomeError, started, res)
	}
	needsGrant := !meta.ReadOnly || meta.SensitiveRead
	fileOutput := requestNarrowFileOutput(meta, invocationQueryValues(inv.Req.RawQuery))
	approvalID := ""
	if needsGrant {
		if e.approvals == nil {
			res := ExecResult{Body: toolErrorBody(errOperationNotApproved)}
			return e.finalizeAudit(ctx, inv, info, "", 0, execOutcomeDenied, started, res)
		}
		id, err := e.approvals.Consume(ctx, inv)
		if err != nil || strings.TrimSpace(id) == "" {
			// 拒绝原因不交给模型，日志也只记元数据（不记参数/结果/密钥）。
			logger.WarnContext(ctx, "assistant tool invocation denied",
				"operation", inv.Op.ID, "run_id", info.RunID, "session_id", info.SessionID)
			res := ExecResult{Body: toolErrorBody(errOperationNotApproved)}
			return e.finalizeAudit(ctx, inv, info, "", 0, execOutcomeDenied, started, res)
		}
		approvalID = id
	}
	finishFailed := func() {
		if approvalID != "" {
			e.approvals.Finish(ctx, approvalID, false, 0)
		}
	}
	execInv := inv
	if approvalID != "" {
		if provider, ok := e.approvals.(ApprovedInvocationProvider); ok {
			merged, err := provider.ExecutionInvocation(ctx, approvalID)
			if err != nil || !validApprovedInvocation(inv, merged) {
				// 合并调用不合法：不得发起任何 HTTP，收尾为未执行并记脱敏错误。
				finishFailed()
				res := ExecResult{Body: toolErrorBody(errInvalidOperationResult)}
				return e.finalizeAudit(ctx, inv, info, approvalID, 0, execOutcomeError, started, res)
			}
			execInv = merged
		}
	}
	if fileOutput {
		// 目录中文件输出均为只读；若极端情况下消费了授权，视为未执行 HTTP。
		finishFailed()
		res := e.fileReadyResult(ctx, info, inv)
		return e.finalizeAudit(ctx, inv, info, approvalID, 0, execOutcomeFileReady, started, res)
	}
	if e.mux == nil {
		finishFailed()
		res := ExecResult{Body: toolErrorBody(errRouterUnavailable)}
		return e.finalizeAudit(ctx, inv, info, approvalID, 0, execOutcomeError, started, res)
	}
	// 内层请求使用可取消 context：响应超限时由限长 ResponseWriter 取消，供 handler 停止。
	baseCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := execInv.Req.HTTPRequest(baseCtx)
	if err != nil {
		finishFailed()
		res := ExecResult{Body: toolErrorBody(errInvalidOperationResult)}
		return e.finalizeAudit(ctx, inv, info, approvalID, 0, execOutcomeError, started, res)
	}
	applyOutboundHeaders(req, info.AuthHeaders)
	writer := newBoundedResponseWriter(e.maxResultBytes, cancel)
	e.mux.ServeHTTP(writer, req)
	status := writer.statusCode()
	if approvalID != "" {
		e.approvals.Finish(ctx, approvalID, true, status)
	}
	res := e.processResponse(ctx, info, status, writer)
	outcome := execOutcomeOK
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		outcome = execOutcomeNon2xx
	}
	return e.finalizeAudit(ctx, inv, info, approvalID, status, outcome, started, res)
}

// hasValidRunInfo 判断 RunInfo 是否存在且具备有效管理员与服务运行标识。
func hasValidRunInfo(hasInfo bool, info RunInfo) bool {
	return hasInfo && info.AdminID != 0 && info.RunID != ""
}

// validApprovedInvocation 校验审批服务返回的合并执行调用：必须与原模型调用同一操作、同一方法、
// 同一已解析路径（仍在目录模板内）且 args_sha256 一致；秘密字段合并只允许改变 query/body/header。
func validApprovedInvocation(original, merged *Invocation) bool {
	if original == nil || merged == nil {
		return false
	}
	if merged.Op.ID != original.Op.ID || merged.ArgsSHA256 == "" || merged.ArgsSHA256 != original.ArgsSHA256 {
		return false
	}
	if !strings.EqualFold(merged.Req.Method, original.Req.Method) ||
		!strings.EqualFold(merged.Req.Method, original.Op.Method) {
		return false
	}
	if merged.Req.Path != original.Req.Path || !matchCatalogPathTemplate(original.Op.Path, merged.Req.Path) {
		return false
	}
	return true
}

// RecordRejection 记录被审批闸门拒绝/超时/取消等未执行调用的台账（Task 10 使用）。
// 不包含参数与响应体；outcome 由调用方传入安全码（如 approval_denied/approval_timeout/
// approval_cancelled），approvalID 记入台账；Store 为 nil 时安全跳过；inv 可为 nil。
func (e *Executor) RecordRejection(ctx context.Context, inv *Invocation, outcome string, approvalID string) {
	if e == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if inv == nil {
		inv = &Invocation{}
	}
	info, _ := RunInfoFrom(ctx)
	started := e.now()
	e.recordAudit(ctx, inv, info, approvalID, 0, outcome, started)
}

// recordToolFailure 记录未形成可执行 Invocation 的工具调用失败台账（参数解析/校验失败）。
// operation 为目录内 op ID 或已脱敏限长的未知 op ID；method/path 仅在 op 已知时给出；
// 不包含参数值、错误正文或任何密钥。
func (e *Executor) recordToolFailure(ctx context.Context, operation, method, requestPath, outcome string) {
	if e == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	info, _ := RunInfoFrom(ctx)
	inv := &Invocation{
		Op:  OpMeta{ID: operation, Method: strings.ToLower(method), Path: requestPath},
		Req: CanonicalRequest{Method: method, Path: requestPath},
	}
	started := e.now()
	e.recordAudit(ctx, inv, info, "", 0, outcome, started)
}

// NewRestrictedMux 构造执行器专用的受限 mux：只注册目录中每个操作的 Go 路由 pattern
// （op.Method + " " + op.Path），仅把 /admin/ 前缀分发给 adminHandler、/api/user/ 前缀分发
// 给 userHandler；其余路径（含 /admin/import、/admin/assistant*、/v1*、/ui*、/mcp*、/a2a*）
// 一律 404。nil handler 对应路由返回 404。任一目录 pattern 非法或冲突时 fail-closed 为全 404。
//
// 因此受限 mux 不依赖前缀兜底：非目录路由（例如 /admin/import 或未来新增的 /admin/*）即使
// adminHandler 能处理，也不会通过本 mux 到达；Task 13 仍应保持 adminHandler 不挂载助手路由。
func NewRestrictedMux(catalog *Catalog, adminHandler, userHandler http.Handler) http.Handler {
	notFound := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	admin := adminHandler
	if admin == nil {
		admin = notFound
	}
	user := userHandler
	if user == nil {
		user = notFound
	}
	mux := http.NewServeMux()
	if catalog != nil {
		// 先以独立 mux 校验全部 pattern：任一非法/冲突即 fail-closed 为全 404，
		// 避免部分注册造成意外暴露。
		patterns := make([]string, 0, len(catalog.Ops))
		for _, op := range catalog.Ops {
			if !strings.HasPrefix(op.Path, "/admin/") && !strings.HasPrefix(op.Path, "/api/user/") {
				return notFound
			}
			patterns = append(patterns, strings.ToUpper(op.Method)+" "+op.Path)
		}
		sort.Strings(patterns)
		validation := http.NewServeMux()
		for _, pattern := range patterns {
			if err := registerPattern(validation, pattern, notFound); err != nil {
				return notFound
			}
		}
		for _, op := range catalog.Ops {
			handler := admin
			if strings.HasPrefix(op.Path, "/api/user/") {
				handler = user
			}
			if err := registerPattern(mux, strings.ToUpper(op.Method)+" "+op.Path, handler); err != nil {
				return notFound
			}
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r == nil || r.URL == nil || !restrictedPathAllowed(r.URL.Path) {
			notFound.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// registerPattern 注册 Go ServeMux pattern 并捕获 panic（非法 pattern/冲突）转为错误。
func registerPattern(mux *http.ServeMux, pattern string, handler http.Handler) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("register pattern %q: %v", pattern, recovered)
		}
	}()
	mux.Handle(pattern, handler)
	return nil
}

// restrictedPathAllowed 判断路径是否允许进入受限 mux：只允许规范化的 /admin/ 与 /api/user/
// 前缀，且不能命中保留子树（/admin/assistant、/v1、/ui、/mcp、/a2a）。
func restrictedPathAllowed(requestPath string) bool {
	if requestPath == "" || !strings.HasPrefix(requestPath, "/") || strings.ContainsRune(requestPath, '\\') {
		return false
	}
	clean := path.Clean(requestPath)
	if clean != requestPath && clean != strings.TrimSuffix(requestPath, "/") {
		return false
	}
	if restrictedPathBlocked(requestPath) || restrictedPathBlocked(clean) {
		return false
	}
	return strings.HasPrefix(requestPath, "/admin/") || strings.HasPrefix(requestPath, "/api/user/")
}

// restrictedPathBlocked 判断路径是否属于助手自身或非控制面子树。
func restrictedPathBlocked(requestPath string) bool {
	switch {
	case requestPath == "/admin/assistant" || strings.HasPrefix(requestPath, "/admin/assistant/"):
		return true
	case requestPath == "/v1" || strings.HasPrefix(requestPath, "/v1/"):
		return true
	case requestPath == "/ui" || strings.HasPrefix(requestPath, "/ui/"):
		return true
	case requestPath == "/mcp" || strings.HasPrefix(requestPath, "/mcp/"):
		return true
	case requestPath == "/a2a" || strings.HasPrefix(requestPath, "/a2a/"):
		return true
	default:
		return false
	}
}

// execReservedHeaders 是出站请求绝不接受的保留 header（小写）；x-forwarded-* 前缀同样保留。
var execReservedHeaders = map[string]struct{}{
	"authorization":       {},
	"cookie":              {},
	"x-csrf-token":        {},
	"host":                {},
	"content-length":      {},
	"transfer-encoding":   {},
	"connection":          {},
	"proxy-authorization": {},
}

// outboundHeaderReserved 判断 header 名是否为保留项（大小写不敏感）。
func outboundHeaderReserved(name string) bool {
	lower := strings.ToLower(name)
	if _, reserved := execReservedHeaders[lower]; reserved {
		return true
	}
	return strings.HasPrefix(lower, "x-forwarded-")
}

// applyOutboundHeaders 从规范请求中剔除保留 header，并按认证来源注入认证头：
// Authorization 非空时只转发 Authorization；否则 Cookie 非空时转发 Cookie，并在非空时附带
// X-CSRF-Token；其余 AuthHeaders 一律不转发。
func applyOutboundHeaders(req *http.Request, auth http.Header) {
	kept := make(http.Header)
	for name, values := range req.Header {
		if outboundHeaderReserved(name) {
			continue
		}
		kept[name] = append([]string(nil), values...)
	}
	req.Header = kept
	req.Host = ""
	if authorization := foldedHeaderValue(auth, "Authorization"); authorization != "" {
		req.Header.Set("Authorization", authorization)
		return
	}
	cookie := foldedHeaderValue(auth, "Cookie")
	if cookie == "" {
		return
	}
	req.Header.Set("Cookie", cookie)
	if csrf := foldedHeaderValue(auth, "X-CSRF-Token"); csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
}

// foldedHeaderValue 大小写不敏感读取首个非空 header 值（兼容手工构造的 Header map）。
func foldedHeaderValue(h http.Header, name string) string {
	if h == nil {
		return ""
	}
	if value := h.Get(name); value != "" {
		return value
	}
	for key, values := range h {
		if !strings.EqualFold(key, name) {
			continue
		}
		for _, value := range values {
			if value != "" {
				return value
			}
		}
	}
	return ""
}

// boundedResponseWriter 是限长响应写入器：最多缓冲 limit 字节，首次溢出即标记截断并取消
// 内层请求 context；后续字节被丢弃但仍返回 len(p), nil 以免 handler 阻塞或报错。
type boundedResponseWriter struct {
	header      http.Header
	limit       int
	cancel      context.CancelFunc
	status      int
	wroteHeader bool
	buf         bytes.Buffer
	truncated   bool
}

// newBoundedResponseWriter 构造限长写入器；cancel 可为 nil。
func newBoundedResponseWriter(limit int, cancel context.CancelFunc) *boundedResponseWriter {
	if limit <= 0 {
		limit = defaultMaxResultBytes
	}
	return &boundedResponseWriter{header: make(http.Header), limit: limit, cancel: cancel}
}

// Header 返回响应头映射。
func (w *boundedResponseWriter) Header() http.Header {
	return w.header
}

// WriteHeader 记录首次写入的状态码；默认状态为 200。
func (w *boundedResponseWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	w.status = statusCode
	w.wroteHeader = true
}

// Write 缓冲至上限；溢出后标记截断并取消内层 context，同时丢弃多余字节。
func (w *boundedResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	remaining := w.limit - w.buf.Len()
	if remaining <= 0 {
		if len(p) > 0 {
			w.markTruncated()
		}
		return len(p), nil
	}
	if len(p) <= remaining {
		w.buf.Write(p)
		return len(p), nil
	}
	w.buf.Write(p[:remaining])
	w.markTruncated()
	return len(p), nil
}

// markTruncated 标记截断并取消内层请求 context（仅首次触发）。
func (w *boundedResponseWriter) markTruncated() {
	if w.truncated {
		return
	}
	w.truncated = true
	if w.cancel != nil {
		w.cancel()
	}
}

// statusCode 返回响应状态码（未显式写入时为 200）。
func (w *boundedResponseWriter) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

// processResponse 按状态码与内容类型处理内层响应：先脱敏、再按需截断。
// 2xx 的 text/csv 永不返回数据行，仅返回脱敏表头 + 行数摘要（见 csvSummaryResult）。
func (e *Executor) processResponse(ctx context.Context, info RunInfo, status int, w *boundedResponseWriter) ExecResult {
	limit := e.maxResultBytes
	body := w.buf.Bytes()
	contentType := w.header.Get("Content-Type")
	jsonContentType := isJSONMediaType(contentType)
	csvContentType := isCSVMediaType(contentType)
	likeJSON := looksLikeJSONBody(body)
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return e.non2xxResult(status, body, w.truncated, jsonContentType, csvContentType, likeJSON)
	}
	if len(body) == 0 {
		return ExecResult{StatusCode: status, Body: []byte("{}")}
	}
	if csvContentType {
		return e.csvSummaryResult(status, body, w.truncated, limit)
	}
	if w.truncated && (jsonContentType || likeJSON) {
		// 截断的 JSON 绝不返回半截正文。
		return ExecResult{StatusCode: status, Body: truncationMarker(limit), Truncated: true}
	}
	if jsonContentType {
		value, err := decodeJSONValue(body)
		if err != nil {
			return ExecResult{StatusCode: status, Body: toolErrorBody(errUnprocessableResult)}
		}
		return e.jsonSuccessResult(ctx, info, status, body, value, limit)
	}
	if !w.truncated && likeJSON {
		if value, err := decodeJSONValue(body); err == nil && isJSONComposite(value) {
			return e.jsonSuccessResult(ctx, info, status, body, value, limit)
		}
	}
	return e.textSuccessResult(status, body, w.truncated, limit)
}

// jsonSuccessResult 处理 2xx JSON 结果：先提取一次性秘密字段原值（仅内存事件使用），
// 再经唯一脱敏器脱敏、归一化；结果超限时返回安全截断标记。
func (e *Executor) jsonSuccessResult(ctx context.Context, info RunInfo, status int, raw []byte, value any, limit int) ExecResult {
	secrets := collectSecretValues(value)
	sanitized, err := e.sanitizer.SanitizeJSON(raw)
	if err != nil {
		return ExecResult{StatusCode: status, Body: toolErrorBody(errUnprocessableResult)}
	}
	redacted := len(secrets) > 0
	if !redacted {
		if sanitizedValue, err := decodeJSONValue(sanitized); err == nil {
			redacted = !reflect.DeepEqual(value, sanitizedValue)
		} else {
			redacted = true
		}
	}
	truncated := false
	if len(sanitized) > limit {
		sanitized = truncationMarker(limit)
		truncated = true
	}
	res := ExecResult{StatusCode: status, Body: sanitized, Redacted: redacted, Truncated: truncated}
	if len(secrets) > 0 {
		res.SecretOnce = secrets
		e.publish(ctx, info.RunID, Event{
			Type:    EventTypeSecretOnce,
			Payload: mustMarshalJSON(SecretOnce{Values: secrets, ToolCallID: toolCallIDFromContext(ctx)}),
		})
		if !e.hasSecretSubscriber(info.RunID) {
			res.Body = secretOnceUndeliveredBody(sanitized, truncated)
		}
	}
	return res
}

// secretSubscriberPresence 由能报告在线订阅者的 EventSink 实现（生产 Broker 实现；
// 其它测试替身未实现时按“未知=已送达”处理，避免改变既有调用方语义）。
type secretSubscriberPresence interface {
	HasSubscribers(runID string) bool
}

// hasSecretSubscriber 判断一次性明文是否有在线 SSE 订阅者；没有 EventSink 时视为无订阅者。
func (e *Executor) hasSecretSubscriber(runID string) bool {
	if e.events == nil {
		return false
	}
	if presence, ok := e.events.(secretSubscriberPresence); ok {
		return presence.HasSubscribers(runID)
	}
	return true
}

// secretOnceUndeliveredMessage 是 secret_once 无在线订阅者时模型与界面可见的替代提示。
const secretOnceUndeliveredMessage = "A one-time secret was generated but could not be delivered because no live SSE subscriber is connected; ask the user to keep the assistant page open and generate it again."

// secretOnceUndeliveredBody 把已脱敏结果改写为带未送达提示的安全 JSON：保留原对象字段与
// [REDACTED] 标记（页面据此显示“明文已丢失”），并加入 secret_once_delivered=false 与提示文案。
func secretOnceUndeliveredBody(sanitized []byte, truncated bool) []byte {
	if !truncated {
		if decoded, err := decodeJSONValue(sanitized); err == nil {
			if object, ok := decoded.(map[string]any); ok {
				object["secret_once_delivered"] = false
				object["assistant_notice"] = secretOnceUndeliveredMessage
				if raw, err := requestCanonicalJSON(object); err == nil {
					return raw
				}
			}
		}
	}
	return mustMarshalJSON(map[string]any{
		"ok":                    true,
		"redacted":              true,
		"secret_once_delivered": false,
		"assistant_notice":      secretOnceUndeliveredMessage,
	})
}

// CSV 摘要上限：仅返回表头名称列表与行数，绝不返回数据行。
const (
	maxCSVHeaderFields     = 64
	maxCSVHeaderFieldRunes = 64
)

// csvSummaryBody 是 2xx text/csv 响应的安全摘要（模型永远拿不到 CSV 数据行）。
type csvSummaryBody struct {
	OK         bool     `json:"ok"`
	CSVSummary bool     `json:"csv_summary"`
	Header     []string `json:"header"`
	RowCount   int      `json:"row_count"`
	Truncated  bool     `json:"truncated,omitempty"`
	Message    string   `json:"message,omitempty"`
}

// csvSummaryResult 将 text/csv 响应折叠为脱敏表头列表 + 行数，永不向模型返回数据行。
// 截断标记来自限长写入器（正文未完整读入）或摘要本身超过模型可见上限。
func (e *Executor) csvSummaryResult(status int, body []byte, rawTruncated bool, limit int) ExecResult {
	header, rowCount, redacted := e.csvHeaderAndRowCount(body)
	truncated := rawTruncated
	summary := csvSummaryBody{
		OK:         true,
		CSVSummary: true,
		Header:     header,
		RowCount:   rowCount,
		Truncated:  truncated,
		Message:    "CSV rows are omitted from the conversation; the administrator can download the full export from the file card.",
	}
	payload := mustMarshalJSON(summary)
	if len(payload) > limit {
		summary.Message = ""
		summary.Header = []string{}
		summary.Truncated = true
		truncated = true
		payload = mustMarshalJSON(summary)
	}
	if len(payload) > limit {
		payload = truncationMarker(limit)
		truncated = true
	}
	return ExecResult{StatusCode: status, Body: payload, Redacted: redacted, Truncated: truncated}
}

// csvHeaderAndRowCount 解析首记录为表头并统计已缓冲正文中的记录数；只保留脱敏且限长的
// 表头名称，不保留任何数据行内容。解析失败的尾部记录停止计数。
func (e *Executor) csvHeaderAndRowCount(body []byte) ([]string, int, bool) {
	reader := csv.NewReader(bytes.NewReader(body))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	header := make([]string, 0)
	rowCount := 0
	redacted := false
	first := true
	for {
		record, err := reader.Read()
		if err != nil {
			break
		}
		if first {
			first = false
			for index, field := range record {
				if index >= maxCSVHeaderFields {
					break
				}
				safe := e.sanitizer.SanitizeText(field)
				if safe != field {
					redacted = true
				}
				header = append(header, truncateRunes(safe, maxCSVHeaderFieldRunes))
			}
			continue
		}
		rowCount++
	}
	return header, rowCount, redacted
}

// trailingPartialTokenPattern 匹配位于文本末尾、可能被长度上限截断的凭据前缀片段。
// 限长写入器在达到上限时丢弃后续字节，文本正文需再确保结尾不残留半个凭据。
var trailingPartialTokenPattern = regexp.MustCompile(`(sk-ag-|gk-)[A-Za-z0-9_-]*$`)

// textSuccessResult 处理 2xx 非 JSON 结果（文本/CSV 异常路径）：按文本策略脱敏，UTF-8 安全
// 截断至上限；被截断的文本额外打码结尾可能不完整的凭据片段。调用方不会从这里拿到原始大正文。
func (e *Executor) textSuccessResult(status int, raw []byte, truncated bool, limit int) ExecResult {
	text := trimIncompleteUTF8(raw)
	original := string(text)
	safe := e.sanitizer.SanitizeText(original)
	redacted := safe != original
	if truncated {
		if masked := trailingPartialTokenPattern.ReplaceAllString(safe, sanitizeMarker); masked != safe {
			safe = masked
			redacted = true
		}
	}
	if len(safe) > limit {
		safe = string(utf8Truncate([]byte(safe), limit))
		truncated = true
	}
	return ExecResult{StatusCode: status, Body: []byte(safe), Redacted: redacted, Truncated: truncated}
}

// execErrorEnvelope 是非 2xx 结果的稳定信封：模型可见状态码、脱敏摘要与脱敏响应正文。
type execErrorEnvelope struct {
	OK                bool   `json:"ok"`
	Status            int    `json:"status"`
	Error             string `json:"error"`
	Response          any    `json:"response,omitempty"`
	ResponseTruncated bool   `json:"response_truncated,omitempty"`
}

// non2xxResult 处理非 2xx 响应：返回状态码 + 脱敏错误摘要 + 脱敏响应体；超限时安全丢弃正文
// 并标记 response_truncated，绝不返回半截 JSON 或原始密钥。
func (e *Executor) non2xxResult(status int, raw []byte, rawTruncated, jsonContentType, csvContentType, likeJSON bool) ExecResult {
	limit := e.maxResultBytes
	summary := fmt.Sprintf("request failed with status %d", status)
	redacted := false
	var response any
	hasResponse := false
	responseTruncated := rawTruncated
	if !rawTruncated && len(raw) > 0 && !csvContentType {
		if jsonContentType || likeJSON {
			if value, err := decodeJSONValue(raw); err == nil && (jsonContentType || isJSONComposite(value)) {
				if sanitized, serr := e.sanitizer.SanitizeJSON(raw); serr == nil {
					if sanitizedValue, derr := decodeJSONValue(sanitized); derr == nil {
						response = sanitizedValue
						hasResponse = true
						if !reflect.DeepEqual(value, sanitizedValue) {
							redacted = true
						}
						if extracted := extractErrorSummary(sanitizedValue); extracted != "" {
							summary = extracted
						}
					}
				}
			} else if !jsonContentType {
				rawText := string(trimIncompleteUTF8(raw))
				safe := e.sanitizer.SanitizeText(rawText)
				redacted = safe != rawText
				response = safe
				hasResponse = true
			}
		} else {
			rawText := string(trimIncompleteUTF8(raw))
			safe := e.sanitizer.SanitizeText(rawText)
			redacted = safe != rawText
			response = safe
			hasResponse = true
		}
	}
	envelope := execErrorEnvelope{OK: false, Status: status, Error: summary}
	if hasResponse {
		envelope.Response = response
	}
	if responseTruncated {
		envelope.ResponseTruncated = true
	}
	body := mustMarshalJSON(envelope)
	truncated := responseTruncated
	if len(body) > limit {
		// 信封加正文超过上限：丢弃正文，仅保留状态与摘要。
		envelope.Response = nil
		envelope.ResponseTruncated = true
		truncated = true
		body = mustMarshalJSON(envelope)
	}
	if len(body) > limit {
		body = truncationMarker(limit)
		truncated = true
	}
	return ExecResult{StatusCode: status, Body: body, Redacted: redacted, Truncated: truncated}
}

// extractErrorSummary 从脱敏后的错误 JSON 中提取摘要：优先 error 字符串或 error.message，
// 其次 message/msg；没有可读摘要时返回空串（调用方使用默认状态消息）。
func extractErrorSummary(value any) string {
	object, ok := value.(map[string]any)
	if !ok {
		return ""
	}
	if rawErr, exists := object["error"]; exists {
		if message := errorMessageFromValue(rawErr); message != "" {
			return truncateRunes(message, maxErrorSummaryRunes)
		}
	}
	for _, key := range []string{"message", "msg"} {
		if text, ok := object[key].(string); ok && strings.TrimSpace(text) != "" {
			return truncateRunes(strings.TrimSpace(text), maxErrorSummaryRunes)
		}
	}
	return ""
}

// errorMessageFromValue 从 error 字段值提取可读消息。
func errorMessageFromValue(value any) string {
	switch item := value.(type) {
	case string:
		if strings.TrimSpace(item) != "" {
			return strings.TrimSpace(item)
		}
	case map[string]any:
		for _, key := range []string{"message", "msg", "error", "code"} {
			if text, ok := item[key].(string); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
		}
	}
	return ""
}

// collectSecretValues 从已解码 JSON（脱敏前）递归收集秘密字段的字符串原值，键为点分路径；
// 数组以 [] 标注（如 secrets[].value）。容器整体命中的秘密键不深入（避免把 headers 等
// 非秘密子值当一次性秘密交付）。无秘密时返回 nil。
func collectSecretValues(value any) map[string]string {
	out := make(map[string]string)
	walkSecretValues(value, "", out)
	if len(out) == 0 {
		return nil
	}
	return out
}

// walkSecretValues 递归遍历 JSON 值并收集秘密字段原值。
func walkSecretValues(value any, fieldPath string, out map[string]string) {
	if fieldPath != "" && IsSecretField(fieldPath) {
		if text, ok := value.(string); ok && text != "" {
			out[fieldPath] = text
		}
		return
	}
	switch node := value.(type) {
	case map[string]any:
		for key, item := range node {
			child := key
			if fieldPath != "" {
				child = fieldPath + "." + key
			}
			walkSecretValues(item, child, out)
		}
	case []any:
		child := fieldPath + "[]"
		for _, item := range node {
			walkSecretValues(item, child, out)
		}
	}
}

// auditChanges 是工具调用台账 ChangesJSON 的固定结构（字段顺序固定，map 键有序编码，
// 保证测试确定性）。绝不包含参数值、header、响应体或密钥。
type auditChanges struct {
	SessionID      string            `json:"session_id"`
	RunID          string            `json:"run_id"`
	ApprovalID     string            `json:"approval_id"`
	Mode           string            `json:"mode"`
	Operation      string            `json:"operation"`
	Method         string            `json:"method"`
	Path           string            `json:"path"`
	QueryTargetIDs map[string]string `json:"query_target_ids"`
	HTTPStatus     int               `json:"http_status"`
	DurationMS     int64             `json:"duration_ms"`
	Outcome        string            `json:"outcome"`
}

// finalizeAudit 写台账并把行 ID 回填到结果。
func (e *Executor) finalizeAudit(ctx context.Context, inv *Invocation, info RunInfo, approvalID string, httpStatus int, outcome string, started time.Time, res ExecResult) ExecResult {
	res.AuditID = e.recordAudit(ctx, inv, info, approvalID, httpStatus, outcome, started)
	return res
}

// recordAudit 写入一条 assistant_tool_invocation 审计台账；Store 为 nil 时跳过，写入失败仅告警。
// httpStatus 仅在真正执行过 HTTP 时非 0（被拒/不变量失败/文件导出为 0）。
func (e *Executor) recordAudit(ctx context.Context, inv *Invocation, info RunInfo, approvalID string, httpStatus int, outcome string, started time.Time) uint {
	if e.store == nil || inv == nil {
		return 0
	}
	now := e.now()
	durationMS := now.Sub(started).Milliseconds()
	if durationMS < 0 {
		durationMS = 0
	}
	changesJSON, err := json.Marshal(auditChanges{
		SessionID:      info.SessionID,
		RunID:          info.RunID,
		ApprovalID:     approvalID,
		Mode:           info.Mode,
		Operation:      inv.Op.ID,
		Method:         inv.Req.Method,
		Path:           inv.Req.Path,
		QueryTargetIDs: extractQueryTargetIDs(inv.Req.RawQuery),
		HTTPStatus:     httpStatus,
		DurationMS:     durationMS,
		Outcome:        outcome,
	})
	if err != nil {
		logger.WarnContext(ctx, "assistant tool invocation audit encode failed",
			"operation", inv.Op.ID, "run_id", info.RunID, "error", err)
		return 0
	}
	entry := &model.AdminAuditLog{
		CreatedAt:     now.UTC(),
		ActorID:       info.AdminID,
		ActorUsername: info.AdminUsername,
		Action:        model.AuditActionAssistantInvoke,
		ResourceType:  model.AuditResourceAssistantToolInvocation,
		ResourceName:  inv.Op.ID,
		Method:        inv.Req.Method,
		Path:          inv.Req.Path,
		ChangesJSON:   string(changesJSON),
		StatusCode:    httpStatus,
		ClientIP:      "",
	}
	if err := e.store.CreateAdminAuditLog(ctx, entry); err != nil {
		logger.WarnContext(ctx, "assistant tool invocation audit write failed",
			"operation", inv.Op.ID, "run_id", info.RunID, "session_id", info.SessionID, "error", err)
		return 0
	}
	return entry.ID
}

// extractQueryTargetIDs 仅提取白名单目标 ID query 键（id 与 *_id）的值并截断至 128 字符；
// 其余 query 参数一律不进入台账。
func extractQueryTargetIDs(rawQuery string) map[string]string {
	targets := make(map[string]string)
	if strings.TrimSpace(rawQuery) == "" {
		return targets
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return targets
	}
	for key, items := range values {
		lowerKey := strings.ToLower(key)
		if lowerKey != "id" && !strings.HasSuffix(lowerKey, "_id") {
			continue
		}
		targets[key] = truncateRunes(strings.Join(items, ","), maxAuditTargetValueRunes)
	}
	return targets
}

// fileReadyResult 构造文件导出结果：不执行 HTTP、不读正文，发布 file_ready 事件并向模型
// 返回「已生成文件，可在文件卡片下载」的安全 JSON 提示。状态码语义为 200（执行成功）。
func (e *Executor) fileReadyResult(ctx context.Context, info RunInfo, inv *Invocation) ExecResult {
	ready := FileReady{
		Operation:    inv.Op.ID,
		Method:       inv.Req.Method,
		Path:         inv.Req.Path,
		Query:        inv.Req.RawQuery,
		ToolCallID:   toolCallIDFromContext(ctx),
		FilenameHint: fileReadyFilenameHint(inv.Req.Path),
	}
	e.publish(ctx, info.RunID, Event{Type: EventTypeFileReady, Payload: mustMarshalJSON(ready)})
	body := mustMarshalJSON(struct {
		OK           bool   `json:"ok"`
		FileReady    bool   `json:"file_ready"`
		Operation    string `json:"operation"`
		Method       string `json:"method"`
		Path         string `json:"path"`
		Query        string `json:"query"`
		FilenameHint string `json:"filename_hint,omitempty"`
		Message      string `json:"message"`
	}{
		OK:           true,
		FileReady:    true,
		Operation:    inv.Op.ID,
		Method:       inv.Req.Method,
		Path:         inv.Req.Path,
		Query:        inv.Req.RawQuery,
		FilenameHint: ready.FilenameHint,
		Message:      "The file export is ready. The administrator can download it from the file card; the file content is not shown in the conversation.",
	})
	return ExecResult{StatusCode: http.StatusOK, Body: body, FileReady: &ready}
}

// fileReadyFilenameHint 依据解析后的路径生成稳定的 CSV 文件名提示（仅提示，不参与下载鉴权）。
func fileReadyFilenameHint(requestPath string) string {
	segments := strings.Split(strings.Trim(requestPath, "/"), "/")
	if len(segments) > 0 && segments[0] == "admin" {
		segments = segments[1:]
	}
	name := strings.Join(segments, "-")
	if name == "" {
		name = "export"
	}
	return name + ".csv"
}

// publish 仅在 EventSink 存在且 runID 非空时发布事件。
func (e *Executor) publish(ctx context.Context, runID string, ev Event) {
	if e.events == nil || strings.TrimSpace(runID) == "" {
		return
	}
	e.events.Publish(ctx, runID, ev)
}

// toolErrorBody 生成稳定的模型可见 JSON 错误正文。
func toolErrorBody(message string) []byte {
	return mustMarshalJSON(struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}{OK: false, Error: message})
}

// mustMarshalJSON 序列化已知可序列化值；失败时回退为空对象，绝不会返回原始数据。
func mustMarshalJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("{}")
	}
	return raw
}

// truncationMarker 返回不超过 limit 的安全 JSON 截断标记（优先带完整消息，空间不足时退化）。
func truncationMarker(limit int) []byte {
	candidates := [][]byte{
		[]byte(`{"truncated":true,"message":"` + truncatedResultMessage + `"}`),
		[]byte(`{"truncated":true}`),
		[]byte(`{"t":1}`),
		[]byte(`{}`),
	}
	if limit <= 0 {
		return candidates[0]
	}
	for _, candidate := range candidates {
		if len(candidate) <= limit {
			return candidate
		}
	}
	return candidates[len(candidates)-1]
}

// matchCatalogPathTemplate 判断已解析请求路径是否匹配目录操作的路径模板：段数相同、字面段
// 相等、占位段非空且不为点段。用于拦截伪造/手工构造的 Req.Path。
func matchCatalogPathTemplate(template, requestPath string) bool {
	if !strings.HasPrefix(template, "/") || !strings.HasPrefix(requestPath, "/") {
		return false
	}
	templateSegments := strings.Split(template, "/")
	pathSegments := strings.Split(requestPath, "/")
	if len(templateSegments) != len(pathSegments) {
		return false
	}
	for index, segment := range templateSegments {
		actual := pathSegments[index]
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") && len(segment) > 2 {
			if actual == "" || actual == "." || actual == ".." {
				return false
			}
			continue
		}
		if segment != actual {
			return false
		}
	}
	return true
}

// invocationQueryValues 解析调用快照 query；解析失败按空 query 处理（权威收窄走默认规则）。
func invocationQueryValues(rawQuery string) url.Values {
	if strings.TrimSpace(rawQuery) == "" {
		return url.Values{}
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return url.Values{}
	}
	return values
}

// isCSVMediaType 判断 Content-Type 是否为 text/csv（大小写不敏感，忽略参数）。
func isCSVMediaType(contentType string) bool {
	contentType = strings.TrimSpace(contentType)
	if index := strings.IndexByte(contentType, ';'); index >= 0 {
		contentType = strings.TrimSpace(contentType[:index])
	}
	return strings.EqualFold(contentType, "text/csv")
}

// isJSONMediaType 判断 Content-Type 是否为 JSON（application/json 或 +json 后缀）。
func isJSONMediaType(contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	if contentType == "" {
		return false
	}
	if index := strings.IndexByte(contentType, ';'); index >= 0 {
		contentType = strings.TrimSpace(contentType[:index])
	}
	return contentType == "application/json" || strings.HasSuffix(contentType, "+json")
}

// looksLikeJSONBody 判断正文首个非空白字节是否为 JSON 对象/数组起始符。
func looksLikeJSONBody(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')
}

// isJSONComposite 判断解码后的 JSON 值是否为对象或数组。
func isJSONComposite(value any) bool {
	switch value.(type) {
	case map[string]any, []any:
		return true
	default:
		return false
	}
}

// decodeJSONValue 解码单个 JSON 值（保留数字字面量），拒绝尾随数据。
func decodeJSONValue(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("unexpected trailing JSON data")
	}
	return value, nil
}

// trimIncompleteUTF8 去掉被截断的尾部不完整 UTF-8 序列（最多 3 字节）。
func trimIncompleteUTF8(data []byte) []byte {
	for len(data) > 0 {
		r, size := utf8.DecodeLastRune(data)
		if r == utf8.RuneError && size == 1 {
			data = data[:len(data)-1]
			continue
		}
		break
	}
	return data
}

// utf8Truncate 把字节串截到不超过 limit 且以完整 UTF-8 字符结尾。
func utf8Truncate(data []byte, limit int) []byte {
	if limit <= 0 {
		return []byte{}
	}
	if len(data) <= limit {
		return data
	}
	return trimIncompleteUTF8(data[:limit])
}

// truncateRunes 按字符（rune）截断字符串到不超过 max 个字符；max<=0 返回空串。
func truncateRunes(text string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max])
}
