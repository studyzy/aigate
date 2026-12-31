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

// 审批状态机与授权服务：三档模式（manual/auto_review/full_auto）下的审批创建、等待、
// 决策、一次性执行授权消费、执行收尾、秘密输入合并与审批卡片生成。
//
// 不变量：
//   - 授权只在审批状态为 approved 且由 Consume 原子 claim 为 executing 后签发；
//     模式快照、args_sha256、归属、运行活跃性/租约/取消标记全部在消费与执行前校验。
//   - 人工/自动审查创建的 pending 审批等待期间只读数据库；会话当前 mode 变化不影响已创建审批。
//   - 管理员填写的秘密字段只进入加密的 arguments_enc 与执行时出站请求，绝不进模型上下文、
//     事件、台账或模型可读结果；args_sha256 始终保持模型调用（无秘密）的规范化哈希。
//   - 所有状态迁移走数据库 CAS；超时/取消由等待方用 ResolveAssistantApproval 迁移并写事件。

package assistant

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"trpc.group/trpc-go/trpc-agent-go/plugin/guardrail/approval/review"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
)

// 审批服务默认值、上限与稳定文案（设计 §6.5/§6.10）。
const (
	approvalDefaultPollInterval      = 50 * time.Millisecond
	approvalDefaultReviewerTimeout   = 30 * time.Second
	approvalDefaultApprovalTimeout   = 600 * time.Second
	approvalDefaultRiskThreshold     = 80
	approvalMaxReasonRunes           = 512
	approvalMaxAutoReviewReasonRunes = 200
	approvalMaxRiskLevelRunes        = 16
	approvalMaxCardValueRunes        = 200
	approvalMaxCardFieldRunes        = 128
	approvalMaxCardLabelRunes        = 256
	approvalMaxCardChanges           = 64
	approvalMaxCardResourceRunes     = 128
	approvalMaxArgumentsEncBytes     = 64 * 1024
	approvalBackgroundCleanupTimeout = 2 * time.Second
	approvalSealedPayloadVersion     = 1
)

// 审批审计与结果稳定码。
const (
	// ApprovalOutcomeApproved 审批通过并返回授权。
	ApprovalOutcomeApproved = "approved"
	// ApprovalOutcomeDenied 审批被管理员/自动审查拒绝。
	ApprovalOutcomeDenied = "denied"
	// ApprovalOutcomeExpired 审批超时或被过期清理。
	ApprovalOutcomeExpired = "expired"
	// ApprovalOutcomeCancelled 运行取消/租约丢失/上下文结束导致取消。
	ApprovalOutcomeCancelled = "cancelled"
	// ApprovalOutcomeExecuted 已执行完成。
	ApprovalOutcomeExecuted = "executed"
	// ApprovalOutcomeFailed 执行失败或执行前中止。
	ApprovalOutcomeFailed = "failed"
	// ApprovalOutcomeAborted 已批准但未执行即失效。
	ApprovalOutcomeAborted = "aborted"
)

// 工具调用台账 outcome 安全码（被闸门拒绝/超时/取消/过期时传入 RecordRejection）。
const (
	ApprovalAuditOutcomeDenied    = "approval_denied"
	ApprovalAuditOutcomeTimeout   = "approval_timeout"
	ApprovalAuditOutcomeCancelled = "approval_cancelled"
	ApprovalAuditOutcomeExpired   = "approval_expired"
)

// 受控英文消息（不含内部错误、参数或密钥）。
const (
	approvalMessageDeniedByAdmin   = "operation not approved: the administrator denied this request."
	approvalMessageDeniedByReview  = "operation not approved: automatic review denied this request."
	approvalMessageTimeout         = "operation not approved: the approval request timed out."
	approvalMessageCancelled       = "operation not approved: the approval request was cancelled."
	approvalMessageExpired         = "operation not approved: the approval request expired."
	approvalMessageGateUnavailable = "operation not approved: approval could not be completed."
	approvalMessageTooLarge        = "operation not approved: approval payload is too large."
	approvalGateRunContextMissing  = "operation not approved: assistant run context is unavailable."
	approvalGateNotConfigured      = "operation not approved: approval gate is not configured."
	approvalGateDeniedFallback     = "operation not approved."
)

// 审批服务哨兵错误（errors.Is 判定）。
var (
	// ErrApprovalSecrets 表示管理员提交的秘密字段缺失、未知、为空或无法合并（HTTP 层映射 400）。
	ErrApprovalSecrets = errors.New("invalid approval secrets")
	// ErrApprovalNotGranted 表示执行入口的一次性授权校验失败（无内部细节，模型不可见）。
	ErrApprovalNotGranted = errors.New("approval grant is not valid")
	// ErrApprovalInvocation 表示审批快照密文/载荷不可用或与权威目录不一致（内部错误，不含细节）。
	ErrApprovalInvocation = errors.New("approval invocation is unavailable")
	// ErrApprovalTooLarge 表示密封审批载荷（arguments_enc）超过 64 KiB 上限（HTTP 层映射 400）。
	ErrApprovalTooLarge = errors.New("approval payload is too large")
	// ErrApprovalNotConfigured 表示审批服务缺少必要依赖。
	ErrApprovalNotConfigured = errors.New("approval service is not configured")
)

// StateReader 读取资源当前状态，供审批卡片生成 from → to 对比（Task 12 用执行器 GET 实现）。
// args 是模型工具参数中的 arguments 命名空间对象（{"path":{...},"query":{...}}），
// 可直接作为对应 GET 操作的 arguments 传给 BuildInvocation；opID 是目录中非敏感 GET 操作的 ID。
type StateReader interface {
	ReadState(ctx context.Context, opID string, args json.RawMessage) (json.RawMessage, error)
}

// GuardianReviewerFactory 按当前风险阈值构造审查器（每次请求重建，避免使用过期阈值）。
type GuardianReviewerFactory func(threshold int) (review.Reviewer, error)

// ApprovalDeps 是审批服务的构造依赖；Store/Catalog 必需，其余按默认值回填。
type ApprovalDeps struct {
	Store           *model.Store
	Catalog         *Catalog
	Sanitizer       *Sanitizer
	Events          EventSink
	Executor        *Executor
	StateReader     StateReader
	ReviewerFactory GuardianReviewerFactory
	RiskThreshold   func() int
	ApprovalTimeout func() time.Duration
	Clock           func() time.Time
	PollInterval    time.Duration
	ReviewerTimeout time.Duration
	// TranscriptProvider 提供最近对话摘录（Task 12 用 SessionService.History 实现；Role 为
	// "user"/"assistant"）；为空时审查仅使用服务端证据摘要。摘录内容会先脱敏再截断。
	TranscriptProvider func(ctx context.Context) []ReviewTranscriptEntry
}

// ApprovalService 是审批状态机、GrantChecker 与 ApprovedInvocationProvider 的实现。
type ApprovalService struct {
	store              *model.Store
	catalog            *Catalog
	sanitizer          *Sanitizer
	events             EventSink
	stateReader        StateReader
	reviewerFactory    GuardianReviewerFactory
	riskThreshold      func() int
	approvalTimeout    func() time.Duration
	clock              func() time.Time
	pollInterval       time.Duration
	reviewerTimeout    time.Duration
	transcriptProvider func(ctx context.Context) []ReviewTranscriptEntry
	executor           atomic.Pointer[Executor]

	mu   sync.Mutex
	wake chan struct{}
}

// ApprovalRequestResult 是 Request 的返回值：闸门据此注入授权或返回受控拒绝文案。
type ApprovalRequestResult struct {
	ApprovalID string `json:"approval_id,omitempty"`
	Approved   bool   `json:"approved"`
	Denied     bool   `json:"denied"`
	Outcome    string `json:"outcome,omitempty"`
	Message    string `json:"message,omitempty"`
	DecidedBy  string `json:"decided_by,omitempty"`
	RiskScore  int    `json:"risk_score,omitempty"`
	RiskLevel  string `json:"risk_level,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// ApprovalCardOperation 是审批卡片中的服务端生成操作信息。
type ApprovalCardOperation struct {
	ID     string `json:"id"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Label  string `json:"label"`
}

// ApprovalCardTarget 是审批卡片中的服务端生成操作对象：路径模板参数值与白名单 query 目标 ID。
type ApprovalCardTarget struct {
	ResourceIDs    map[string]string `json:"resource_ids,omitempty"`
	QueryTargetIDs map[string]string `json:"query_target_ids,omitempty"`
}

// ApprovalChange 是审批卡片中的一项服务端生成改动；秘密字段只显示掩码标记。
type ApprovalChange struct {
	Field     string `json:"field"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	Sensitive bool   `json:"sensitive,omitempty"`
}

// ApprovalCard 是 approval_required 事件载荷与审批卡片接口返回结构。
type ApprovalCard struct {
	ApprovalID           string                `json:"approval_id"`
	SessionID            string                `json:"session_id,omitempty"`
	RunID                string                `json:"run_id,omitempty"`
	ToolCallID           string                `json:"tool_call_id,omitempty"`
	ToolName             string                `json:"tool_name,omitempty"`
	Mode                 string                `json:"mode"`
	Source               string                `json:"source,omitempty"`
	Operation            ApprovalCardOperation `json:"operation"`
	Target               ApprovalCardTarget    `json:"target"`
	Changes              []ApprovalChange      `json:"changes"`
	ImpactLabel          string                `json:"impact_label,omitempty"`
	Destructive          bool                  `json:"destructive"`
	Reason               string                `json:"reason,omitempty"`
	RawArguments         json.RawMessage       `json:"raw_arguments,omitempty"`
	MaskedFieldCount     int                   `json:"masked_field_count,omitempty"`
	SecretFields         []string              `json:"secret_fields,omitempty"`
	RequiredSecretFields []string              `json:"required_secret_fields,omitempty"`
	Status               string                `json:"status,omitempty"`
	DecidedBy            string                `json:"decided_by,omitempty"`
	RiskScore            int                   `json:"risk_score"`
	RiskLevel            string                `json:"risk_level,omitempty"`
	RiskThreshold        int                   `json:"risk_threshold,omitempty"`
	DecidedAt            *time.Time            `json:"decided_at,omitempty"`
	ExecutedAt           *time.Time            `json:"executed_at,omitempty"`
	Executed             *bool                 `json:"executed,omitempty"`
	HTTPStatus           int                   `json:"http_status,omitempty"`
	ExpiresAt            time.Time             `json:"expires_at"`
	TimeoutSeconds       int                   `json:"timeout_seconds"`
}

// ApprovalResolvedEvent 是 approval_resolved 事件载荷：包含审批结果/执行结果元数据，
// 完全放行自动批准的记录额外携带 Card（无 approval_required 事件时供 UI 展示完整卡片）。
type ApprovalResolvedEvent struct {
	ApprovalID    string        `json:"approval_id"`
	Status        string        `json:"status"`
	Outcome       string        `json:"outcome,omitempty"`
	DecidedBy     string        `json:"decided_by,omitempty"`
	RiskScore     int           `json:"risk_score"`
	RiskLevel     string        `json:"risk_level,omitempty"`
	RiskThreshold int           `json:"risk_threshold,omitempty"`
	Reason        string        `json:"reason,omitempty"`
	ExpiresAt     time.Time     `json:"expires_at"`
	DecidedAt     *time.Time    `json:"decided_at,omitempty"`
	ExecutedAt    *time.Time    `json:"executed_at,omitempty"`
	Executed      *bool         `json:"executed,omitempty"`
	HTTPStatus    int           `json:"http_status,omitempty"`
	Card          *ApprovalCard `json:"card,omitempty"`
}

// NewApprovalService 构造审批服务并回填默认依赖（脱敏器、时钟、轮询/超时、阈值）。
func NewApprovalService(d ApprovalDeps) *ApprovalService {
	s := &ApprovalService{
		store:              d.Store,
		catalog:            d.Catalog,
		sanitizer:          d.Sanitizer,
		events:             d.Events,
		stateReader:        d.StateReader,
		reviewerFactory:    d.ReviewerFactory,
		riskThreshold:      d.RiskThreshold,
		approvalTimeout:    d.ApprovalTimeout,
		clock:              d.Clock,
		pollInterval:       d.PollInterval,
		reviewerTimeout:    d.ReviewerTimeout,
		transcriptProvider: d.TranscriptProvider,
		wake:               make(chan struct{}),
	}
	if s.sanitizer == nil {
		s.sanitizer = NewSanitizer()
	}
	if s.clock == nil {
		s.clock = time.Now
	}
	if s.pollInterval <= 0 {
		s.pollInterval = approvalDefaultPollInterval
	}
	if s.reviewerTimeout <= 0 {
		s.reviewerTimeout = approvalDefaultReviewerTimeout
	}
	if s.executor.Load() == nil && d.Executor != nil {
		s.executor.Store(d.Executor)
	}
	return s
}

// BindExecutor 绑定审批拒绝台账使用的执行器（装配期调用；用于解除 Executor ↔ ApprovalService 的构造环）。
func (s *ApprovalService) BindExecutor(executor *Executor) {
	if s == nil {
		return
	}
	s.executor.Store(executor)
}

// now 返回服务时钟当前时间（UTC）。
func (s *ApprovalService) now() time.Time {
	return s.clock().UTC()
}

// approvalTimeoutValue 返回本次审批超时；非正值回退默认 600s。
func (s *ApprovalService) approvalTimeoutValue() time.Duration {
	if s.approvalTimeout != nil {
		if d := s.approvalTimeout(); d > 0 {
			return d
		}
	}
	return approvalDefaultApprovalTimeout
}

// riskThresholdValue 返回当前风险阈值；缺省 80。
func (s *ApprovalService) riskThresholdValue() int {
	if s.riskThreshold != nil {
		return s.riskThreshold()
	}
	return approvalDefaultRiskThreshold
}

// reviewerTimeoutValue 返回单次审查超时；缺省 30s。
func (s *ApprovalService) reviewerTimeoutValue() time.Duration {
	if s.reviewerTimeout > 0 {
		return s.reviewerTimeout
	}
	return approvalDefaultReviewerTimeout
}

// wakeChannel 返回当前广播通道；状态变化时旧通道被关闭，等待方会被唤醒后重新读取数据库。
func (s *ApprovalService) wakeChannel() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wake
}

// broadcast 关闭并替换广播通道，唤醒所有等待方。
func (s *ApprovalService) broadcast() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wake != nil {
		close(s.wake)
	}
	s.wake = make(chan struct{})
}

// requestExecutor 返回已绑定的执行器（可能为 nil）。
func (s *ApprovalService) requestExecutor() *Executor {
	if s == nil {
		return nil
	}
	return s.executor.Load()
}

// sanitizeReason 脱敏并限长审批理由（控制字符折叠为空格）。
func (s *ApprovalService) sanitizeReason(reason string, maxRunes int) string {
	return sanitizeApprovalReason(s.sanitizer, reason, maxRunes)
}

// sanitizeApprovalReason 用给定脱敏器规范化理由文本：脱敏、折叠控制字符、去首尾空白、限长。
func sanitizeApprovalReason(sanitizer *Sanitizer, reason string, maxRunes int) string {
	if sanitizer == nil {
		sanitizer = NewSanitizer()
	}
	text := sanitizer.SanitizeText(reason)
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	return truncateRunes(text, maxRunes)
}

// detachedRunContext 构造携带运行上下文的后台清理 context（用于取消/过期迁移与台账，
// 避免等待方 ctx 已取消导致状态迁移或审计写入被跳过）。
func detachedRunContext(info RunInfo) (context.Context, context.CancelFunc) {
	return context.WithTimeout(WithRunInfo(context.Background(), info), approvalBackgroundCleanupTimeout)
}

// validApprovalMode 判断模式是否为三档合法取值之一。
func validApprovalMode(mode string) bool {
	switch mode {
	case model.AssistantModeManual, model.AssistantModeAutoReview, model.AssistantModeFullAuto:
		return true
	default:
		return false
	}
}

// approvalOperation 返回审批记录 Operation 列的统一格式：大写方法 + 空格 + 模板路径。
func approvalOperation(op OpMeta) string {
	return strings.ToUpper(op.Method) + " " + op.Path
}

// parseApprovalOperation 拆分 Operation 列为方法（小写）与模板路径。
func parseApprovalOperation(operation string) (string, string) {
	trimmed := strings.TrimSpace(operation)
	idx := strings.IndexByte(trimmed, ' ')
	if idx <= 0 {
		return "", trimmed
	}
	return strings.ToLower(strings.TrimSpace(trimmed[:idx])), strings.TrimSpace(trimmed[idx+1:])
}

// newApprovalID 生成随机审批 ID（apr_ 前缀 + base64url）。
func newApprovalID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate approval id: %w", err)
	}
	return "apr_" + base64.RawURLEncoding.EncodeToString(buf[:]), nil
}

// sealedApprovalPayload 是 arguments_enc 解密后的载荷：权威操作 ID、规范化请求快照与原始模型参数。
type sealedApprovalPayload struct {
	Version     int                      `json:"v"`
	OperationID string                   `json:"operation_id"`
	Request     requestCanonicalSnapshot `json:"request"`
	Arguments   json.RawMessage          `json:"arguments"`
}

// sealApprovalPayload 把规范化请求快照与原始参数序列化后用 crypto.Seal 加密。
func sealApprovalPayload(operationID string, req CanonicalRequest, args json.RawMessage) (string, error) {
	arguments := json.RawMessage("{}")
	if len(args) > 0 && json.Valid(args) {
		arguments = append(json.RawMessage(nil), args...)
	}
	payload := sealedApprovalPayload{
		Version:     approvalSealedPayloadVersion,
		OperationID: operationID,
		Request: requestCanonicalSnapshot{
			Method:   req.Method,
			Path:     req.Path,
			RawQuery: req.RawQuery,
			Body:     json.RawMessage(req.Body),
			Headers:  req.Headers,
		},
		Arguments: arguments,
	}
	plain, err := requestCanonicalJSON(payload)
	if err != nil {
		return "", fmt.Errorf("seal approval payload: %w", err)
	}
	sealed, err := crypto.Seal(string(plain))
	if err != nil {
		return "", fmt.Errorf("seal approval payload: %w", err)
	}
	return sealed, nil
}

// openApprovalPayload 解密 arguments_enc 并解析载荷；密文为空/损坏返回 ErrApprovalInvocation。
func openApprovalPayload(encrypted string) (*sealedApprovalPayload, error) {
	if strings.TrimSpace(encrypted) == "" {
		return nil, fmt.Errorf("%w: empty ciphertext", ErrApprovalInvocation)
	}
	plain, err := crypto.Open(encrypted)
	if err != nil {
		return nil, fmt.Errorf("%w: decrypt failed", ErrApprovalInvocation)
	}
	var payload sealedApprovalPayload
	if err := json.Unmarshal([]byte(plain), &payload); err != nil {
		return nil, fmt.Errorf("%w: malformed payload", ErrApprovalInvocation)
	}
	if payload.Version != approvalSealedPayloadVersion || strings.TrimSpace(payload.OperationID) == "" {
		return nil, fmt.Errorf("%w: unsupported payload", ErrApprovalInvocation)
	}
	return &payload, nil
}

// canonicalRequestFromSnapshot 把规范化快照还原为 CanonicalRequest 并校验基本结构。
func canonicalRequestFromSnapshot(snapshot requestCanonicalSnapshot) (CanonicalRequest, error) {
	body := []byte(nil)
	if trimmed := strings.TrimSpace(string(snapshot.Body)); trimmed != "" && trimmed != "null" {
		if !json.Valid(snapshot.Body) {
			return CanonicalRequest{}, fmt.Errorf("%w: invalid body", ErrApprovalInvocation)
		}
		body = append([]byte(nil), snapshot.Body...)
	}
	headers := make(map[string]string, len(snapshot.Headers))
	for name, value := range snapshot.Headers {
		if requestHeaderReserved(name) {
			return CanonicalRequest{}, fmt.Errorf("%w: reserved header", ErrApprovalInvocation)
		}
		headers[name] = value
	}
	return CanonicalRequest{
		Method:   strings.ToUpper(snapshot.Method),
		Path:     snapshot.Path,
		RawQuery: snapshot.RawQuery,
		Body:     body,
		Headers:  headers,
	}, nil
}

// invocationFromPayload 从审批记录与密封载荷重建权威 Invocation（Op 元数据取自目录）。
// ArgsSHA256 始终保留审批记录中的模型调用哈希；Req 为（可能已合并管理员秘密的）加密快照。
func (s *ApprovalService) invocationFromPayload(approval *model.AssistantApproval, payload *sealedApprovalPayload) (*Invocation, error) {
	if s.catalog == nil || approval == nil || payload == nil {
		return nil, fmt.Errorf("%w: not configured", ErrApprovalInvocation)
	}
	meta, ok := s.catalog.Ops[payload.OperationID]
	if !ok {
		return nil, fmt.Errorf("%w: unknown operation", ErrApprovalInvocation)
	}
	if strings.TrimSpace(approval.Operation) == "" || approval.Operation != approvalOperation(meta) {
		return nil, fmt.Errorf("%w: operation mismatch", ErrApprovalInvocation)
	}
	if strings.TrimSpace(approval.ArgsSHA256) == "" {
		return nil, fmt.Errorf("%w: missing args hash", ErrApprovalInvocation)
	}
	req, err := canonicalRequestFromSnapshot(payload.Request)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(req.Method, meta.Method) || !matchCatalogPathTemplate(meta.Path, req.Path) {
		return nil, fmt.Errorf("%w: request mismatch", ErrApprovalInvocation)
	}
	meta.FileOutput = requestNarrowFileOutput(meta, invocationQueryValues(req.RawQuery))
	args := payload.Arguments
	if len(args) == 0 || strings.TrimSpace(string(args)) == "null" {
		args = json.RawMessage("{}")
	}
	if !json.Valid(args) {
		return nil, fmt.Errorf("%w: invalid arguments", ErrApprovalInvocation)
	}
	return &Invocation{
		Op:         meta,
		Req:        req,
		ArgsSHA256: approval.ArgsSHA256,
		Args:       append(json.RawMessage(nil), args...),
	}, nil
}

// findApprovalOperation 按（方法 + 模板路径）在目录中查找操作；多个命中时取稳定 ID 序最小者。
func findApprovalOperation(catalog *Catalog, operation string) (OpMeta, bool) {
	if catalog == nil {
		return OpMeta{}, false
	}
	method, path := parseApprovalOperation(operation)
	if method == "" || path == "" {
		return OpMeta{}, false
	}
	ids := make([]string, 0, len(catalog.Ops))
	for id := range catalog.Ops {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		meta := catalog.Ops[id]
		if strings.EqualFold(meta.Method, method) && meta.Path == path {
			return meta, true
		}
	}
	return OpMeta{}, false
}

// Request 根据运行模式快照处理一次写/敏感读调用，返回闸门决策结果。
// manual/强制人工（秘密字段/自身凭据）阻塞等待管理员决策；auto_review 同步审查后 CAS 决策；
// full_auto 直接创建 decided_by=full_auto 的 approved 记录并立即返回授权。
// 预期拒绝都表现为 Denied=true + 受控英文 Message 且返回 nil error；error 仅表示配置/内部错误。
func (s *ApprovalService) Request(ctx context.Context, inv *Invocation, mode, toolCallID string) (ApprovalRequestResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.store == nil || s.catalog == nil {
		return ApprovalRequestResult{}, ErrApprovalNotConfigured
	}
	info, ok := RunInfoFrom(ctx)
	if !ok || info.AdminID == 0 || info.RunID == "" || info.SessionID == "" {
		return ApprovalRequestResult{}, fmt.Errorf("%w: run context is missing", ErrApprovalNotConfigured)
	}
	if mode == "" {
		mode = info.Mode
	}
	if mode != info.Mode || !validApprovalMode(mode) {
		return ApprovalRequestResult{}, fmt.Errorf("%w: invalid mode", ErrApprovalNotConfigured)
	}
	if inv == nil {
		return ApprovalRequestResult{}, errors.New("approval request invocation is nil")
	}
	meta, ok := s.catalog.Ops[inv.Op.ID]
	if !ok || inv.Op.Method != meta.Method || inv.Op.Path != meta.Path ||
		!strings.EqualFold(inv.Req.Method, meta.Method) || !matchCatalogPathTemplate(meta.Path, inv.Req.Path) {
		return ApprovalRequestResult{}, errors.New("approval request operation mismatch")
	}
	digest, err := requestComputeArgsSHA256(meta.ID, inv.Req)
	if err != nil || digest == "" || digest != inv.ArgsSHA256 {
		return ApprovalRequestResult{}, errors.New("approval request digest mismatch")
	}
	normalized := *inv
	normalized.Op = meta
	normalized.Op.FileOutput = requestNarrowFileOutput(meta, invocationQueryValues(inv.Req.RawQuery))
	inv = &normalized

	now := s.now()
	timeout := s.approvalTimeoutValue()
	expires := now.Add(timeout)
	approvalID, err := newApprovalID()
	if err != nil {
		return ApprovalRequestResult{}, err
	}
	sealed, err := sealApprovalPayload(meta.ID, inv.Req, inv.Args)
	if err != nil {
		return ApprovalRequestResult{}, err
	}
	if len(sealed) > approvalMaxArgumentsEncBytes {
		return ApprovalRequestResult{}, fmt.Errorf("%w: sealed approval payload exceeds %d bytes", ErrApprovalTooLarge, approvalMaxArgumentsEncBytes)
	}
	row := &model.AssistantApproval{
		ID:           approvalID,
		SessionID:    info.SessionID,
		RunID:        info.RunID,
		AdminUserID:  info.AdminID,
		ToolCallID:   toolCallID,
		ToolName:     s.catalog.ToolName(meta.Group),
		Operation:    approvalOperation(meta),
		ArgsSHA256:   inv.ArgsSHA256,
		ArgumentsEnc: sealed,
		ModeSnapshot: mode,
		Status:       model.AssistantApprovalStatusPending,
		CreatedAt:    now,
		ExpiresAt:    expires,
	}
	forcedManual := meta.SelfCredential || len(meta.SecretFields) > 0
	switch {
	case forcedManual || mode == model.AssistantModeManual:
		return s.requestManual(ctx, inv, info, row)
	case mode == model.AssistantModeAutoReview:
		return s.requestAutoReview(ctx, inv, info, row)
	case mode == model.AssistantModeFullAuto:
		return s.requestFullAuto(ctx, inv, info, row)
	default:
		return ApprovalRequestResult{}, fmt.Errorf("%w: invalid mode", ErrApprovalNotConfigured)
	}
}

// newPendingCard 为已落库的 pending 审批构造卡片（含元数据）。
func (s *ApprovalService) newPendingCard(ctx context.Context, row *model.AssistantApproval, inv *Invocation) ApprovalCard {
	info := RunInfo{AdminID: row.AdminUserID, RunID: row.RunID, SessionID: row.SessionID, Mode: row.ModeSnapshot}
	card, err := BuildApprovalCard(ctx, s.catalog, inv, row.ModeSnapshot, info, s.stateReader, s.sanitizer)
	if err != nil {
		card = ApprovalCard{Mode: row.ModeSnapshot, Changes: []ApprovalChange{}}
		card.Operation = ApprovalCardOperation{Method: strings.ToUpper(strings.SplitN(row.Operation, " ", 2)[0]), Path: row.Operation}
	}
	s.applyApprovalMetadata(&card, row)
	return card
}

// requestManual 创建 pending 记录、发布 approval_required 并阻塞等待管理员决策/超时/取消。
func (s *ApprovalService) requestManual(ctx context.Context, inv *Invocation, info RunInfo, row *model.AssistantApproval) (ApprovalRequestResult, error) {
	if err := s.store.CreateAssistantApproval(ctx, row); err != nil {
		return ApprovalRequestResult{}, fmt.Errorf("create approval: %w", err)
	}
	card := s.newPendingCard(ctx, row, inv)
	s.publishEvent(ctx, info.RunID, EventTypeApprovalRequired, card)
	return s.waitForDecision(ctx, inv, info, row)
}

// waitForDecision 轮询数据库并监听唤醒/超时/上下文结束，直至审批有终局或可授权结果。
func (s *ApprovalService) waitForDecision(ctx context.Context, inv *Invocation, info RunInfo, row *model.AssistantApproval) (ApprovalRequestResult, error) {
	poll := s.pollInterval
	if poll <= 0 {
		poll = approvalDefaultPollInterval
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	remaining := row.ExpiresAt.Sub(s.now())
	if remaining < 0 {
		remaining = 0
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	timeoutCh := timer.C

	for {
		if ctx.Err() != nil {
			cleanupCtx, cancel := detachedRunContext(info)
			resolved, owned := s.waiterResolve(cleanupCtx, info, row, model.AssistantApprovalStatusCancelled, "approval request was cancelled")
			cancel()
			return s.waiterResolutionResult(info, inv, row, resolved, owned,
				model.AssistantApprovalStatusCancelled, ApprovalOutcomeCancelled, approvalMessageCancelled,
				"approval request was cancelled", ApprovalAuditOutcomeCancelled, false)
		}
		wake := s.wakeChannel()
		current, err := s.store.GetAssistantApproval(ctx, info.AdminID, row.ID)
		if err != nil {
			if ctx.Err() != nil {
				cleanupCtx, cancel := detachedRunContext(info)
				resolved, owned := s.waiterResolve(cleanupCtx, info, row, model.AssistantApprovalStatusCancelled, "approval request was cancelled")
				cancel()
				return s.waiterResolutionResult(info, inv, row, resolved, owned,
					model.AssistantApprovalStatusCancelled, ApprovalOutcomeCancelled, approvalMessageCancelled,
					"approval request was cancelled", ApprovalAuditOutcomeCancelled, false)
			}
			// 审批行不可读（被清理/不存在）：fail closed 且不改写其他状态。
			s.recordRejectionDetached(info, inv, ApprovalAuditOutcomeCancelled, row.ID)
			return approvalDeniedRequestResult(row.ID, ApprovalOutcomeCancelled, approvalMessageCancelled, "", 0, "", ""), nil
		}
		now := s.now()
		switch current.Status {
		case model.AssistantApprovalStatusApproved:
			if row.ExpiresAt.After(now) && current.ExpiresAt.After(now) {
				return ApprovalRequestResult{
					ApprovalID: row.ID,
					Approved:   true,
					Outcome:    ApprovalOutcomeApproved,
					DecidedBy:  current.DecidedBy,
					RiskScore:  current.RiskScore,
					RiskLevel:  current.RiskLevel,
					Reason:     s.sanitizeReason(current.Reason, approvalMaxCardValueRunes),
				}, nil
			}
			s.recordRejectionDetached(info, inv, ApprovalAuditOutcomeExpired, row.ID)
			return approvalDeniedRequestResult(row.ID, ApprovalOutcomeExpired, approvalMessageExpired, current.DecidedBy, current.RiskScore, current.RiskLevel, current.Reason), nil
		case model.AssistantApprovalStatusDenied:
			// Decide/自动审查在迁移时已发布 approval_resolved，等待方不重复发布。
			result, audit := s.terminalDeniedResult(current)
			s.recordRejectionDetached(info, inv, audit, row.ID)
			return result, nil
		case model.AssistantApprovalStatusExpired:
			s.publishResolved(ctx, current, ApprovalOutcomeExpired, nil)
			result, audit := s.terminalDeniedResult(current)
			s.recordRejectionDetached(info, inv, audit, row.ID)
			return result, nil
		case model.AssistantApprovalStatusCancelled, model.AssistantApprovalStatusAborted:
			s.publishResolved(ctx, current, approvalOutcomeForStatus(current.Status), nil)
			result, audit := s.terminalDeniedResult(current)
			s.recordRejectionDetached(info, inv, audit, row.ID)
			return result, nil
		case model.AssistantApprovalStatusPending:
			if !current.ExpiresAt.After(now) {
				cleanupCtx, cancel := detachedRunContext(info)
				resolved, owned := s.waiterResolve(cleanupCtx, info, current, model.AssistantApprovalStatusExpired, "approval timed out")
				cancel()
				return s.waiterResolutionResult(info, inv, current, resolved, owned,
					model.AssistantApprovalStatusExpired, ApprovalOutcomeExpired, approvalMessageTimeout,
					"approval timed out", ApprovalAuditOutcomeTimeout, true)
			}
			if !s.runActive(ctx, info, now) {
				cleanupCtx, cancel := detachedRunContext(info)
				resolved, owned := s.waiterResolve(cleanupCtx, info, current, model.AssistantApprovalStatusCancelled, "run is no longer active")
				cancel()
				return s.waiterResolutionResult(info, inv, current, resolved, owned,
					model.AssistantApprovalStatusCancelled, ApprovalOutcomeCancelled, approvalMessageCancelled,
					"run is no longer active", ApprovalAuditOutcomeCancelled, false)
			}
			select {
			case <-ctx.Done():
				cleanupCtx, cancel := detachedRunContext(info)
				resolved, owned := s.waiterResolve(cleanupCtx, info, current, model.AssistantApprovalStatusCancelled, "approval request was cancelled")
				cancel()
				return s.waiterResolutionResult(info, inv, current, resolved, owned,
					model.AssistantApprovalStatusCancelled, ApprovalOutcomeCancelled, approvalMessageCancelled,
					"approval request was cancelled", ApprovalAuditOutcomeCancelled, false)
			case <-wake:
				continue
			case <-ticker.C:
				continue
			case <-timeoutCh:
				timeoutCh = nil
				continue
			}
		default:
			result, audit := s.terminalDeniedResult(current)
			s.recordRejectionDetached(info, inv, audit, row.ID)
			return result, nil
		}
	}
}

// recordRejectionDetached 用独立后台 context（携带运行信息）记录拒绝台账，避免等待方 ctx 已取消时漏记。
func (s *ApprovalService) recordRejectionDetached(info RunInfo, inv *Invocation, outcome, approvalID string) {
	ctx, cancel := detachedRunContext(info)
	defer cancel()
	s.recordRejection(ctx, inv, outcome, approvalID)
}

// terminalDeniedResult 按实际存储的终态行构造拒绝结果与对应的台账安全码（用于等待方/并发到达观察，
// 确保不会对已被 Decide/自动审查发布的终态重复发事件或返回与存储状态不符的文案）。
func (s *ApprovalService) terminalDeniedResult(current *model.AssistantApproval) (ApprovalRequestResult, string) {
	switch current.Status {
	case model.AssistantApprovalStatusDenied:
		message := approvalMessageDeniedByAdmin
		if current.DecidedBy == model.AssistantDecidedByAutoReview {
			message = autoReviewDeniedMessage(s.sanitizeReason(current.Reason, approvalMaxAutoReviewReasonRunes))
		}
		return approvalDeniedRequestResult(current.ID, ApprovalOutcomeDenied, message, current.DecidedBy, current.RiskScore, current.RiskLevel, current.Reason), ApprovalAuditOutcomeDenied
	case model.AssistantApprovalStatusExpired:
		return approvalDeniedRequestResult(current.ID, ApprovalOutcomeExpired, approvalMessageExpired, current.DecidedBy, current.RiskScore, current.RiskLevel, current.Reason), ApprovalAuditOutcomeExpired
	case model.AssistantApprovalStatusCancelled, model.AssistantApprovalStatusAborted:
		return approvalDeniedRequestResult(current.ID, ApprovalOutcomeCancelled, approvalMessageCancelled, current.DecidedBy, current.RiskScore, current.RiskLevel, current.Reason), ApprovalAuditOutcomeCancelled
	default:
		return approvalDeniedRequestResult(current.ID, ApprovalOutcomeCancelled, approvalMessageCancelled, current.DecidedBy, current.RiskScore, current.RiskLevel, current.Reason), ApprovalAuditOutcomeCancelled
	}
}

// waiterResolutionResult 归一化等待方迁移/观察后的返回结果：own 迁移按请求的目标状态返回对应文案，
// 并发/外部终态按实际存储状态返回，绝不把已拒绝/已取消行误报为超时，也不重复发布 resolved 事件。
func (s *ApprovalService) waiterResolutionResult(info RunInfo, inv *Invocation, row *model.AssistantApproval, resolved *model.AssistantApproval, owned bool, targetStatus, fallbackOutcome, fallbackMessage, fallbackReason, fallbackAudit string, allowApproved bool) (ApprovalRequestResult, error) {
	if resolved == nil {
		s.recordRejectionDetached(info, inv, fallbackAudit, row.ID)
		return approvalDeniedRequestResult(row.ID, fallbackOutcome, fallbackMessage, "", 0, "", fallbackReason), nil
	}
	switch resolved.Status {
	case model.AssistantApprovalStatusApproved:
		if !allowApproved {
			s.recordRejectionDetached(info, inv, fallbackAudit, row.ID)
			return approvalDeniedRequestResult(row.ID, fallbackOutcome, fallbackMessage, resolved.DecidedBy, resolved.RiskScore, resolved.RiskLevel, fallbackReason), nil
		}
		if resolved.ExpiresAt.After(s.now()) {
			return ApprovalRequestResult{ApprovalID: row.ID, Approved: true, Outcome: ApprovalOutcomeApproved, DecidedBy: resolved.DecidedBy, RiskScore: resolved.RiskScore, RiskLevel: resolved.RiskLevel, Reason: s.sanitizeReason(resolved.Reason, approvalMaxCardValueRunes)}, nil
		}
		s.recordRejectionDetached(info, inv, ApprovalAuditOutcomeExpired, row.ID)
		return approvalDeniedRequestResult(row.ID, ApprovalOutcomeExpired, approvalMessageExpired, resolved.DecidedBy, resolved.RiskScore, resolved.RiskLevel, resolved.Reason), nil
	case model.AssistantApprovalStatusDenied, model.AssistantApprovalStatusExpired, model.AssistantApprovalStatusCancelled, model.AssistantApprovalStatusAborted:
		if resolved.Status == targetStatus && owned {
			s.recordRejectionDetached(info, inv, fallbackAudit, row.ID)
			return approvalDeniedRequestResult(row.ID, fallbackOutcome, fallbackMessage, resolved.DecidedBy, resolved.RiskScore, resolved.RiskLevel, resolved.Reason), nil
		}
		result, audit := s.terminalDeniedResult(resolved)
		s.recordRejectionDetached(info, inv, audit, row.ID)
		return result, nil
	default:
		s.recordRejectionDetached(info, inv, fallbackAudit, row.ID)
		return approvalDeniedRequestResult(row.ID, fallbackOutcome, fallbackMessage, resolved.DecidedBy, resolved.RiskScore, resolved.RiskLevel, fallbackReason), nil
	}
}

// waiterResolve 由等待方把 pending 审批条件迁移到 expired/cancelled（decided_by=system）。
// 返回迁移后的行与是否由本次迁移拥有：CAS 成功时由本函数发布 approval_resolved；CAS 冲突重读时，
// 仅对系统终态（external cleanup/cancel）补发一次事件；已由 Decide/自动审查发布过的 approved/denied
// 绝不重复发布。
func (s *ApprovalService) waiterResolve(ctx context.Context, info RunInfo, row *model.AssistantApproval, targetStatus, reason string) (*model.AssistantApproval, bool) {
	now := s.now()
	updated, err := s.store.ResolveAssistantApproval(ctx, row.ID, row.RunID, targetStatus, model.AssistantDecidedBySystem,
		row.RiskScore, row.RiskLevel, s.sanitizeReason(reason, approvalMaxReasonRunes), now)
	if err != nil {
		if errors.Is(err, model.ErrAssistantConflict) || errors.Is(err, model.ErrAssistantNotFound) {
			reloaded, rerr := s.store.GetAssistantApproval(ctx, info.AdminID, row.ID)
			if rerr != nil {
				return nil, false
			}
			if approvalStatusIsTerminalNotApproved(reloaded.Status) && reloaded.DecidedBy == model.AssistantDecidedBySystem {
				s.publishResolved(ctx, reloaded, approvalOutcomeForStatus(reloaded.Status), nil)
			}
			return reloaded, false
		}
		logger.WarnContext(ctx, "assistant approval transition failed", "approval_id", row.ID, "run_id", info.RunID, "target_status", targetStatus)
		return nil, false
	}
	s.publishResolved(ctx, updated, approvalOutcomeForStatus(updated.Status), nil)
	return updated, true
}

// requestAutoReview 创建 pending、发布卡片并评估；通过则授权，否则拒绝并记录一次台账。
func (s *ApprovalService) requestAutoReview(ctx context.Context, inv *Invocation, info RunInfo, row *model.AssistantApproval) (ApprovalRequestResult, error) {
	if err := s.store.CreateAssistantApproval(ctx, row); err != nil {
		return ApprovalRequestResult{}, fmt.Errorf("create approval: %w", err)
	}
	card := s.newPendingCard(ctx, row, inv)
	s.publishEvent(ctx, info.RunID, EventTypeApprovalRequired, card)

	threshold := s.riskThresholdValue()
	assessment := s.evaluateAutoReview(ctx, inv, threshold)
	if assessment.FailClosed {
		logger.WarnContext(ctx, "assistant auto review failed closed",
			"approval_id", row.ID, "run_id", info.RunID, "operation", inv.Op.ID,
			"error", fmt.Errorf("%w: %s", ErrAutoReviewFailClosed, assessment.FailClosedReason))
	}
	if ctx.Err() != nil {
		cleanupCtx, cancel := detachedRunContext(info)
		s.waiterResolve(cleanupCtx, info, row, model.AssistantApprovalStatusCancelled, "approval request was cancelled")
		s.recordRejection(cleanupCtx, inv, ApprovalAuditOutcomeCancelled, row.ID)
		cancel()
		return approvalDeniedRequestResult(row.ID, ApprovalOutcomeCancelled, approvalMessageCancelled, "", 0, "", "approval request was cancelled"), nil
	}
	if !s.runActive(ctx, info, s.now()) {
		cleanupCtx, cancel := detachedRunContext(info)
		s.waiterResolve(cleanupCtx, info, row, model.AssistantApprovalStatusCancelled, "run is no longer active")
		s.recordRejection(cleanupCtx, inv, ApprovalAuditOutcomeCancelled, row.ID)
		cancel()
		return approvalDeniedRequestResult(row.ID, ApprovalOutcomeCancelled, approvalMessageCancelled, "", 0, "", "run is no longer active"), nil
	}
	targetStatus := model.AssistantApprovalStatusDenied
	outcome := ApprovalOutcomeDenied
	if assessment.Approved {
		targetStatus = model.AssistantApprovalStatusApproved
		outcome = ApprovalOutcomeApproved
	}
	updated, err := s.store.ResolveAssistantApproval(ctx, row.ID, info.RunID, targetStatus, model.AssistantDecidedByAutoReview,
		assessment.RiskScore, assessment.RiskLevel, s.sanitizeReason(assessment.Reason, approvalMaxAutoReviewReasonRunes), s.now())
	if err != nil {
		// CAS 未命中（被清理/取消/并发迁移）：fail closed，不签发批准。
		cleanupCtx, cancel := detachedRunContext(info)
		if reloaded, rerr := s.store.GetAssistantApproval(cleanupCtx, info.AdminID, row.ID); rerr == nil {
			if approvalStatusIsTerminalNotApproved(reloaded.Status) {
				if reloaded.DecidedBy == model.AssistantDecidedBySystem {
					s.publishResolved(cleanupCtx, reloaded, approvalOutcomeForStatus(reloaded.Status), nil)
				}
				result, audit := s.terminalDeniedResult(reloaded)
				s.recordRejection(cleanupCtx, inv, audit, row.ID)
				cancel()
				return result, nil
			}
		}
		s.recordRejection(cleanupCtx, inv, ApprovalAuditOutcomeCancelled, row.ID)
		cancel()
		return approvalDeniedRequestResult(row.ID, ApprovalOutcomeCancelled, approvalMessageGateUnavailable, model.AssistantDecidedByAutoReview, assessment.RiskScore, assessment.RiskLevel, assessment.Reason), nil
	}
	s.publishResolved(ctx, updated, outcome, nil)
	s.broadcast()
	if assessment.Approved {
		return ApprovalRequestResult{
			ApprovalID: row.ID,
			Approved:   true,
			Outcome:    ApprovalOutcomeApproved,
			DecidedBy:  updated.DecidedBy,
			RiskScore:  updated.RiskScore,
			RiskLevel:  updated.RiskLevel,
			Reason:     s.sanitizeReason(updated.Reason, approvalMaxAutoReviewReasonRunes),
		}, nil
	}
	cleanupCtx, cancel := detachedRunContext(info)
	s.recordRejection(cleanupCtx, inv, ApprovalAuditOutcomeDenied, row.ID)
	cancel()
	message := assessment.Message
	if message == "" {
		message = approvalMessageDeniedByReview
	}
	return approvalDeniedRequestResult(row.ID, ApprovalOutcomeDenied, message, updated.DecidedBy, updated.RiskScore, updated.RiskLevel, updated.Reason), nil
}

// requestFullAuto 直接创建 decided_by=full_auto 的 approved 记录并签发授权；不发布 approval_required，
// 只发布携带完整卡片的 approval_resolved 供 UI/历史展示。
func (s *ApprovalService) requestFullAuto(ctx context.Context, inv *Invocation, info RunInfo, row *model.AssistantApproval) (ApprovalRequestResult, error) {
	now := s.now()
	row.Status = model.AssistantApprovalStatusApproved
	row.DecidedBy = model.AssistantDecidedByFullAuto
	row.DecidedAt = &now
	row.RiskScore = 0
	row.RiskLevel = "low"
	row.Reason = "auto-approved by full auto mode"
	if err := s.store.CreateAssistantApproval(ctx, row); err != nil {
		return ApprovalRequestResult{}, fmt.Errorf("create approval: %w", err)
	}
	card := s.newPendingCard(ctx, row, inv)
	s.publishResolved(ctx, row, ApprovalOutcomeApproved, &card)
	s.broadcast()
	return ApprovalRequestResult{
		ApprovalID: row.ID,
		Approved:   true,
		Outcome:    ApprovalOutcomeApproved,
		DecidedBy:  row.DecidedBy,
		RiskScore:  row.RiskScore,
		RiskLevel:  row.RiskLevel,
	}, nil
}

// Decide 处理管理员审批决策：校验归属/pending，批准时校验并合并秘密字段（缺失/未知/非法→
// ErrApprovalSecrets 且不改任何状态），拒绝时清空密文；成功后发布 approval_resolved 并唤醒等待方。
func (s *ApprovalService) Decide(ctx context.Context, adminID uint, id string, approve bool, reason string, secrets map[string]string) (*model.AssistantApproval, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.store == nil {
		return nil, ErrApprovalNotConfigured
	}
	now := s.now()
	row, err := s.store.GetAssistantApproval(ctx, adminID, id)
	if err != nil {
		return nil, err
	}
	if row.Status != model.AssistantApprovalStatusPending {
		return nil, model.ErrAssistantConflict
	}
	if !row.ExpiresAt.After(now) {
		// 让数据层按过期语义置 expired 并返回冲突。
		_, derr := s.store.DecideAssistantApproval(ctx, id, adminID, approve, s.sanitizeReason(reason, approvalMaxReasonRunes), nil, now)
		if derr != nil {
			return nil, derr
		}
		return nil, model.ErrAssistantConflict
	}
	sanitizedReason := s.sanitizeReason(reason, approvalMaxReasonRunes)
	var encryptedArgs []byte
	if approve {
		if len(secrets) > 0 {
			sealed, serr := s.sealedArgsWithSecrets(row, secrets)
			if serr != nil {
				return nil, serr
			}
			encryptedArgs = []byte(sealed)
		} else {
			op, oerr := s.opForApproval(row)
			if oerr != nil {
				return nil, oerr
			}
			if len(RequiredSecretFields(op)) > 0 {
				return nil, fmt.Errorf("%w: required secret fields must be supplied", ErrApprovalSecrets)
			}
		}
	}
	updated, err := s.store.DecideAssistantApproval(ctx, id, adminID, approve, sanitizedReason, encryptedArgs, now)
	if err != nil {
		return nil, err
	}
	outcome := ApprovalOutcomeDenied
	if updated != nil && updated.Status == model.AssistantApprovalStatusApproved {
		outcome = ApprovalOutcomeApproved
	}
	if updated != nil {
		s.publishResolved(ctx, updated, outcome, nil)
	}
	s.broadcast()
	return updated, nil
}

// opForApproval 取审批记录对应的权威目录操作。
func (s *ApprovalService) opForApproval(approval *model.AssistantApproval) (OpMeta, error) {
	if s == nil || s.catalog == nil || approval == nil {
		return OpMeta{}, ErrApprovalInvocation
	}
	op, ok := findApprovalOperation(s.catalog, approval.Operation)
	if !ok {
		return OpMeta{}, ErrApprovalInvocation
	}
	return op, nil
}

// sealedArgsWithSecrets 解密既有快照、合并管理员秘密字段并重新加密；args_sha256 不变。
func (s *ApprovalService) sealedArgsWithSecrets(approval *model.AssistantApproval, secrets map[string]string) (string, error) {
	payload, err := openApprovalPayload(approval.ArgumentsEnc)
	if err != nil {
		return "", err
	}
	op, ok := s.catalog.Ops[payload.OperationID]
	if !ok {
		return "", ErrApprovalInvocation
	}
	if approval.Operation != "" && approval.Operation != approvalOperation(op) {
		return "", ErrApprovalInvocation
	}
	req, err := canonicalRequestFromSnapshot(payload.Request)
	if err != nil {
		return "", err
	}
	merged, err := mergeApprovalSecrets(op, req, secrets, s.sanitizer)
	if err != nil {
		return "", err
	}
	sealed, err := sealApprovalPayload(op.ID, merged, payload.Arguments)
	if err != nil {
		return "", err
	}
	if len(sealed) > approvalMaxArgumentsEncBytes {
		return "", fmt.Errorf("%w: sealed approval payload exceeds %d bytes", ErrApprovalTooLarge, approvalMaxArgumentsEncBytes)
	}
	return sealed, nil
}

// Consume 是执行入口的一次性授权校验并原子 claim（approved → executing）。
// 任一不变量失败都返回固定脱敏错误 ErrApprovalNotGranted，绝不透露参数、密钥或内部状态。
func (s *ApprovalService) Consume(ctx context.Context, inv *Invocation) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.store == nil || s.catalog == nil || inv == nil {
		return "", ErrApprovalNotGranted
	}
	info, ok := RunInfoFrom(ctx)
	if !ok || info.AdminID == 0 || info.RunID == "" || info.SessionID == "" || info.Mode == "" {
		return "", ErrApprovalNotGranted
	}
	approvalID, ok := ApprovalGrantFrom(ctx)
	if !ok {
		return "", ErrApprovalNotGranted
	}
	row, err := s.store.GetAssistantApproval(ctx, info.AdminID, approvalID)
	if err != nil || row == nil {
		return "", ErrApprovalNotGranted
	}
	now := s.now()
	if !s.approvalMatches(row, info, inv, now) {
		return "", ErrApprovalNotGranted
	}
	if !s.runActive(ctx, info, now) {
		return "", ErrApprovalNotGranted
	}
	claimed, err := s.store.ClaimAssistantApproval(ctx, approvalID, info.RunID, now)
	if err != nil || claimed == nil {
		return "", ErrApprovalNotGranted
	}
	if claimed.Status != model.AssistantApprovalStatusExecuting ||
		claimed.AdminUserID != info.AdminID || claimed.SessionID != info.SessionID ||
		claimed.RunID != info.RunID || claimed.ModeSnapshot != info.Mode ||
		claimed.ArgsSHA256 != inv.ArgsSHA256 || claimed.Operation != approvalOperation(inv.Op) ||
		!claimed.ExpiresAt.After(now) || claimed.ArgumentsEnc == "" {
		_ = s.store.FinishAssistantApproval(ctx, approvalID, false, 0, now)
		s.broadcast()
		return "", ErrApprovalNotGranted
	}
	if !s.runActive(ctx, info, now) {
		_ = s.store.FinishAssistantApproval(ctx, approvalID, false, 0, now)
		s.broadcast()
		return "", ErrApprovalNotGranted
	}
	return approvalID, nil
}

// approvalMatches 校验审批记录与本次运行调用/一次性授权快照的全部绑定关系。
func (s *ApprovalService) approvalMatches(row *model.AssistantApproval, info RunInfo, inv *Invocation, now time.Time) bool {
	if row.AdminUserID != info.AdminID || row.SessionID != info.SessionID || row.RunID != info.RunID {
		return false
	}
	if row.Status != model.AssistantApprovalStatusApproved || !row.ExpiresAt.After(now) {
		return false
	}
	if row.ModeSnapshot != info.Mode || !validApprovalMode(row.ModeSnapshot) {
		return false
	}
	if row.ArgsSHA256 == "" || row.ArgsSHA256 != inv.ArgsSHA256 {
		return false
	}
	if row.Operation != approvalOperation(inv.Op) || row.ArgumentsEnc == "" {
		return false
	}
	meta, ok := s.catalog.Ops[inv.Op.ID]
	if !ok || inv.Op.Method != meta.Method || inv.Op.Path != meta.Path ||
		!strings.EqualFold(inv.Req.Method, meta.Method) || !matchCatalogPathTemplate(meta.Path, inv.Req.Path) {
		return false
	}
	digest, err := requestComputeArgsSHA256(meta.ID, inv.Req)
	if err != nil || digest != inv.ArgsSHA256 {
		return false
	}
	return true
}

// runActive 判断 RunInfo 指向的运行仍是会话活跃运行、租约未过期且未请求取消。
func (s *ApprovalService) runActive(ctx context.Context, info RunInfo, now time.Time) bool {
	run, err := s.store.GetActiveAssistantRun(ctx, info.AdminID, info.SessionID)
	if err != nil || run == nil || run.ID != info.RunID {
		return false
	}
	if run.Status != model.AssistantRunStatusRunning && run.Status != model.AssistantRunStatusWaitingApproval {
		return false
	}
	if run.CancelRequested {
		return false
	}
	if run.LeaseUntil == nil || !run.LeaseUntil.After(now) {
		return false
	}
	return true
}

// Finish 登记一次执行收尾（executed/failed + http_status）并发布 approval_resolved 执行结果事件。
// 存储错误只记录元数据日志，不泄露参数/密钥；事件在收尾成功后发送。
func (s *ApprovalService) Finish(ctx context.Context, approvalID string, executed bool, httpStatus int) {
	if s == nil || s.store == nil || strings.TrimSpace(approvalID) == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.now()
	if err := s.store.FinishAssistantApproval(ctx, approvalID, executed, httpStatus, now); err != nil {
		logger.WarnContext(ctx, "assistant approval finish failed",
			"approval_id", approvalID, "executed", executed, "http_status", httpStatus)
		s.broadcast()
		return
	}
	info, _ := RunInfoFrom(ctx)
	if info.AdminID != 0 {
		if row, err := s.store.GetAssistantApproval(ctx, info.AdminID, approvalID); err == nil && row != nil {
			outcome := ApprovalOutcomeExecuted
			if !executed {
				outcome = ApprovalOutcomeFailed
			}
			s.publishResolved(ctx, row, outcome, nil)
		}
	}
	s.broadcast()
}

// ExecutionInvocation 在 Consume 成功后为执行器重建用于出站 HTTP 的合并调用（含管理员秘密字段）。
// 仅 status=executing 的审批可被重建；任何异常返回 ErrApprovalInvocation（调用方不得发起请求）。
func (s *ApprovalService) ExecutionInvocation(ctx context.Context, approvalID string) (*Invocation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.store == nil || s.catalog == nil || strings.TrimSpace(approvalID) == "" {
		return nil, ErrApprovalInvocation
	}
	info, ok := RunInfoFrom(ctx)
	if !ok || info.AdminID == 0 || info.RunID == "" || info.SessionID == "" {
		return nil, ErrApprovalInvocation
	}
	row, err := s.store.GetAssistantApproval(ctx, info.AdminID, approvalID)
	if err != nil || row == nil {
		return nil, ErrApprovalInvocation
	}
	if row.AdminUserID != info.AdminID || row.SessionID != info.SessionID || row.RunID != info.RunID {
		return nil, ErrApprovalInvocation
	}
	if row.Status != model.AssistantApprovalStatusExecuting || row.ArgumentsEnc == "" {
		return nil, ErrApprovalInvocation
	}
	payload, err := openApprovalPayload(row.ArgumentsEnc)
	if err != nil {
		return nil, ErrApprovalInvocation
	}
	inv, err := s.invocationFromPayload(row, payload)
	if err != nil {
		return nil, ErrApprovalInvocation
	}
	return inv, nil
}

// ApprovalCard 读取当前管理员的审批并按状态生成卡片：有密文时从密封快照重建（含脱敏原参数），
// 终态（密文已清）只返回元数据与脱敏理由，不含 RawArguments/秘密字段。
func (s *ApprovalService) ApprovalCard(ctx context.Context, adminID uint, id string) (*ApprovalCard, error) {
	if s == nil || s.store == nil {
		return nil, ErrApprovalNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	row, err := s.store.GetAssistantApproval(ctx, adminID, id)
	if err != nil {
		return nil, err
	}
	return s.CardForApproval(ctx, row)
}

// CardForApproval 从未受信任的审批记录生成卡片；密文不可解或已清空时降级为元数据卡片。
func (s *ApprovalService) CardForApproval(ctx context.Context, approval *model.AssistantApproval) (*ApprovalCard, error) {
	if s == nil || approval == nil {
		return nil, errors.New("approval is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(approval.ArgumentsEnc) != "" {
		payload, err := openApprovalPayload(approval.ArgumentsEnc)
		if err == nil {
			inv, ierr := s.invocationFromPayload(approval, payload)
			if ierr == nil {
				info := RunInfo{AdminID: approval.AdminUserID, RunID: approval.RunID, SessionID: approval.SessionID, Mode: approval.ModeSnapshot}
				card, cerr := BuildApprovalCard(ctx, s.catalog, inv, approval.ModeSnapshot, info, s.stateReader, s.sanitizer)
				if cerr == nil {
					s.applyApprovalMetadata(&card, approval)
					return &card, nil
				}
			}
		}
	}
	return s.metadataApprovalCard(approval), nil
}

// metadataApprovalCard 构造不含参数/秘密字段的元数据卡片（终态或密文损坏兜底）。
func (s *ApprovalService) metadataApprovalCard(approval *model.AssistantApproval) *ApprovalCard {
	oper := ApprovalCardOperation{Label: strings.TrimSpace(approval.Operation)}
	if method, path := parseApprovalOperation(approval.Operation); method != "" {
		oper.Method = strings.ToUpper(method)
		oper.Path = path
	}
	card := &ApprovalCard{
		Mode:       approval.ModeSnapshot,
		SessionID:  approval.SessionID,
		RunID:      approval.RunID,
		ToolCallID: approval.ToolCallID,
		ToolName:   approval.ToolName,
		Operation:  oper,
		Changes:    []ApprovalChange{},
	}
	if op, ok := findApprovalOperation(s.catalog, approval.Operation); ok {
		card.Operation = ApprovalCardOperation{
			ID:     op.ID,
			Method: strings.ToUpper(op.Method),
			Path:   op.Path,
			Label:  approvalOperationLabel(s.sanitizer, op),
		}
		impact, destructive := approvalImpact(op)
		card.ImpactLabel = impact
		card.Destructive = destructive
	}
	s.applyApprovalMetadata(card, approval)
	return card
}

// applyApprovalMetadata 把审批记录的运行时元数据覆盖到卡片（状态/决策/风险/理由/过期/来源等）。
func (s *ApprovalService) applyApprovalMetadata(card *ApprovalCard, approval *model.AssistantApproval) {
	if card == nil || approval == nil {
		return
	}
	card.ApprovalID = approval.ID
	card.SessionID = approval.SessionID
	card.RunID = approval.RunID
	card.ToolCallID = approval.ToolCallID
	if approval.ToolName != "" {
		card.ToolName = approval.ToolName
	}
	card.Mode = approval.ModeSnapshot
	card.Status = approval.Status
	card.DecidedBy = approval.DecidedBy
	card.RiskScore = approval.RiskScore
	card.RiskLevel = truncateRunes(s.sanitizeReason(approval.RiskLevel, approvalMaxRiskLevelRunes), approvalMaxRiskLevelRunes)
	card.Reason = s.sanitizeReason(approval.Reason, approvalMaxReasonRunes)
	card.DecidedAt = approval.DecidedAt
	card.ExecutedAt = approval.ExecutedAt
	card.HTTPStatus = approval.HTTPStatus
	if approval.ExecutedAt != nil {
		executed := approval.Status == model.AssistantApprovalStatusExecuted
		card.Executed = &executed
	}
	if approval.ModeSnapshot == model.AssistantModeAutoReview || approval.DecidedBy == model.AssistantDecidedByAutoReview {
		card.RiskThreshold = s.riskThresholdValue()
	}
	card.Source = approvalCardSource(approval)
	card.ExpiresAt = approval.ExpiresAt
	if !approval.CreatedAt.IsZero() && !approval.ExpiresAt.IsZero() {
		seconds := int(approval.ExpiresAt.Sub(approval.CreatedAt) / time.Second)
		if seconds < 0 {
			seconds = 0
		}
		card.TimeoutSeconds = seconds
	}
}

// approvalCardSource 返回卡片来源标签：manual（管理员）/auto_review/full_auto/system。
func approvalCardSource(approval *model.AssistantApproval) string {
	switch {
	case approval.DecidedBy == model.AssistantDecidedByAutoReview:
		return "auto_review"
	case approval.DecidedBy == model.AssistantDecidedByFullAuto:
		return "full_auto"
	case strings.HasPrefix(approval.DecidedBy, model.AssistantDecidedByAdminPrefix):
		return "manual"
	case approval.DecidedBy == model.AssistantDecidedBySystem:
		return "system"
	default:
		// 尚未决策的 pending（尤其 full_auto 下强制人工作出的卡片）来源为 manual，
		// 不按模式快照误标为 full_auto/auto_review。
		return "manual"
	}
}

// publishEvent 仅在事件桥存在且 runID 非空时发布；方向载荷必须是已脱敏 JSON。
func (s *ApprovalService) publishEvent(ctx context.Context, runID, eventType string, payload any) {
	if s == nil || s.events == nil || strings.TrimSpace(runID) == "" {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		logger.WarnContext(ctx, "assistant approval event encode failed", "run_id", runID, "event_type", eventType)
		return
	}
	s.events.Publish(ctx, runID, Event{Type: eventType, Payload: raw})
}

// publishResolved 构造并发布 approval_resolved 事件（含决策/风险/执行结果元数据与可选卡片）。
func (s *ApprovalService) publishResolved(ctx context.Context, row *model.AssistantApproval, outcome string, card *ApprovalCard) {
	if s == nil || row == nil {
		return
	}
	ev := ApprovalResolvedEvent{
		ApprovalID: row.ID,
		Status:     row.Status,
		Outcome:    outcome,
		DecidedBy:  row.DecidedBy,
		RiskScore:  row.RiskScore,
		RiskLevel:  s.sanitizeReason(row.RiskLevel, approvalMaxRiskLevelRunes),
		Reason:     s.sanitizeReason(row.Reason, approvalMaxReasonRunes),
		ExpiresAt:  row.ExpiresAt,
		DecidedAt:  row.DecidedAt,
		ExecutedAt: row.ExecutedAt,
		HTTPStatus: row.HTTPStatus,
		Card:       card,
	}
	if row.ModeSnapshot == model.AssistantModeAutoReview || row.DecidedBy == model.AssistantDecidedByAutoReview {
		ev.RiskThreshold = s.riskThresholdValue()
	}
	if row.ExecutedAt != nil {
		executed := row.Status == model.AssistantApprovalStatusExecuted
		ev.Executed = &executed
	}
	s.publishEvent(ctx, row.RunID, EventTypeApprovalResolved, ev)
}

// recordRejection 经执行器记录一次未执行调用的台账（不含参数/响应体/密钥）。
func (s *ApprovalService) recordRejection(ctx context.Context, inv *Invocation, outcome, approvalID string) {
	if exec := s.requestExecutor(); exec != nil {
		exec.RecordRejection(ctx, inv, outcome, approvalID)
	}
}

// approvalDeniedRequestResult 构造受控拒绝结果。
func approvalDeniedRequestResult(approvalID, outcome, message, decidedBy string, riskScore int, riskLevel, reason string) ApprovalRequestResult {
	return ApprovalRequestResult{
		ApprovalID: approvalID,
		Denied:     true,
		Outcome:    outcome,
		Message:    message,
		DecidedBy:  decidedBy,
		RiskScore:  riskScore,
		RiskLevel:  riskLevel,
		Reason:     reason,
	}
}

// approvalStatusIsTerminalNotApproved 判断状态是否为不可授权终态（拒绝/过期/取消/中止）。
func approvalStatusIsTerminalNotApproved(status string) bool {
	switch status {
	case model.AssistantApprovalStatusDenied, model.AssistantApprovalStatusExpired,
		model.AssistantApprovalStatusCancelled, model.AssistantApprovalStatusAborted:
		return true
	}
	return false
}

// approvalOutcomeForStatus 把审批状态映射为事件 outcome。
func approvalOutcomeForStatus(status string) string {
	switch status {
	case model.AssistantApprovalStatusApproved:
		return ApprovalOutcomeApproved
	case model.AssistantApprovalStatusDenied:
		return ApprovalOutcomeDenied
	case model.AssistantApprovalStatusExpired:
		return ApprovalOutcomeExpired
	case model.AssistantApprovalStatusCancelled:
		return ApprovalOutcomeCancelled
	case model.AssistantApprovalStatusAborted:
		return ApprovalOutcomeAborted
	case model.AssistantApprovalStatusExecuted:
		return ApprovalOutcomeExecuted
	case model.AssistantApprovalStatusFailed:
		return ApprovalOutcomeFailed
	default:
		return ""
	}
}

// ---------------------------------------------------------------------------
// 审批卡片生成
// ---------------------------------------------------------------------------

// BuildApprovalCard 生成服务端结构化审批卡片：操作/对象/改动/影响提示全部取自权威目录与
// 规范化请求快照（不采用模型自由文案），理由字段留空由决策/自动审查另行填充；原始参数先脱敏。
// stateReader 可为 nil（无 from 对比）；目录为空/参数不可读时只展示新值（To）。
func BuildApprovalCard(ctx context.Context, catalog *Catalog, inv *Invocation, mode string, runInfo RunInfo, stateReader StateReader, sanitizer *Sanitizer) (ApprovalCard, error) {
	if inv == nil {
		return ApprovalCard{}, errors.New("approval card requires an invocation")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if sanitizer == nil {
		sanitizer = NewSanitizer()
	}
	op := inv.Op
	card := ApprovalCard{
		Mode:      mode,
		SessionID: runInfo.SessionID,
		RunID:     runInfo.RunID,
		Operation: ApprovalCardOperation{
			ID:     op.ID,
			Method: strings.ToUpper(op.Method),
			Path:   op.Path,
			Label:  approvalOperationLabel(sanitizer, op),
		},
		Target:  ApprovalCardTarget{},
		Changes: buildApprovalCardChanges(ctx, catalog, op, inv, stateReader, sanitizer),
	}
	if catalog != nil {
		card.ToolName = catalog.ToolName(op.Group)
	}
	impact, destructive := approvalImpact(op)
	card.ImpactLabel = impact
	card.Destructive = destructive
	card.Target = approvalCardTarget(sanitizer, inv)
	card.RawArguments, card.MaskedFieldCount = approvalCardRawArguments(sanitizer, inv.Args)
	if len(op.SecretFields) > 0 {
		card.SecretFields = append([]string(nil), op.SecretFields...)
	}
	if required := RequiredSecretFields(op); len(required) > 0 {
		card.RequiredSecretFields = required
	}
	return card, nil
}

// approvalOperationLabel 返回操作标签：优先目录摘要，其次「方法 路径」，已脱敏限长。
func approvalOperationLabel(sanitizer *Sanitizer, op OpMeta) string {
	label := catalogSingleLine(op.Summary)
	if label == "" {
		label = strings.ToUpper(op.Method) + " " + op.Path
	}
	return truncateRunes(sanitizeText(sanitizer, label), approvalMaxCardLabelRunes)
}

// approvalImpact 返回服务端生成的影响提示与是否破坏性标记。
func approvalImpact(op OpMeta) (string, bool) {
	method := strings.ToLower(op.Method)
	path := strings.ToLower(op.Path)
	destructive := method == "delete" || op.SelfCredential
	switch {
	case op.SensitiveRead:
		return "sensitive read: the response content will be sent to the model service", destructive
	case op.SelfCredential:
		return "self credential change: may invalidate or reissue the current administrator credential", destructive
	case method == "delete":
		return "destructive change: deletion may be irreversible", destructive
	case strings.Contains(path, "/credentials") || strings.Contains(path, "/keys") || strings.Contains(path, "/webhooks") ||
		strings.Contains(path, "/tokens") || strings.Contains(path, "/password") || len(op.SecretFields) > 0:
		return "credential or secret change: modifies credentials or secrets", destructive
	case strings.Contains(path, "/settings"):
		return "global settings change: modifies global settings", destructive
	case strings.Contains(path, "/users") || strings.Contains(path, "/groups") || strings.Contains(path, "/projects") || strings.Contains(path, "/permissions"):
		return "permission or quota change: modifies users, groups, projects, or access", destructive
	default:
		return "write operation: modifies configuration data", destructive
	}
}

// approvalCardTarget 提取路径模板参数值与白名单 query 目标 ID（id 与 *_id），全部脱敏限长。
func approvalCardTarget(sanitizer *Sanitizer, inv *Invocation) ApprovalCardTarget {
	target := ApprovalCardTarget{}
	if params := approvalPathParams(inv.Op.Path, inv.Req.Path); len(params) > 0 {
		ids := make(map[string]string, len(params))
		for name, value := range params {
			ids[name] = truncateRunes(sanitizeText(sanitizer, value), approvalMaxCardResourceRunes)
		}
		target.ResourceIDs = ids
	}
	if queryIDs := extractQueryTargetIDs(inv.Req.RawQuery); len(queryIDs) > 0 {
		ids := make(map[string]string, len(queryIDs))
		for name, value := range queryIDs {
			ids[name] = truncateRunes(sanitizeText(sanitizer, value), approvalMaxCardResourceRunes)
		}
		target.QueryTargetIDs = ids
	}
	return target
}

// approvalPathParams 从模板路径与已解析路径中提取占位符参数值。
func approvalPathParams(template, resolved string) map[string]string {
	templateSegments := strings.Split(template, "/")
	resolvedSegments := strings.Split(resolved, "/")
	if len(templateSegments) != len(resolvedSegments) {
		return nil
	}
	params := make(map[string]string)
	for i, segment := range templateSegments {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") && len(segment) > 2 && resolvedSegments[i] != "" {
			params[segment[1:len(segment)-1]] = resolvedSegments[i]
		}
	}
	if len(params) == 0 {
		return nil
	}
	return params
}

// approvalCardRawArguments 返回脱敏后的原始模型参数 JSON 与被打码字段计数。
func approvalCardRawArguments(sanitizer *Sanitizer, raw json.RawMessage) (json.RawMessage, int) {
	if len(raw) == 0 {
		return nil, 0
	}
	masked := approvalMaskedFieldCount(sanitizer, raw)
	sanitized, err := sanitizer.SanitizeJSON(raw)
	if err != nil {
		return json.RawMessage("{}"), masked
	}
	return cloneRawMessage(sanitized), masked
}

// approvalMaskedFieldCount 统计原始参数中被脱敏器替换的敏感字段/令牌数量。
func approvalMaskedFieldCount(sanitizer *Sanitizer, raw json.RawMessage) int {
	value, err := decodeJSONValue(raw)
	if err != nil {
		return 0
	}
	return countMaskedArgValue(sanitizer, value, "")
}

// countMaskedArgValue 递归统计被脱敏的字段或令牌。
func countMaskedArgValue(sanitizer *Sanitizer, value any, fieldPath string) int {
	switch item := value.(type) {
	case map[string]any:
		count := 0
		for _, key := range requestSortedKeys(item) {
			child := key
			if fieldPath != "" {
				child = fieldPath + "." + key
			}
			if IsSecretField(child) {
				count++
				continue
			}
			count += countMaskedArgValue(sanitizer, item[key], child)
		}
		return count
	case []any:
		count := 0
		for _, element := range item {
			count += countMaskedArgValue(sanitizer, element, fieldPath+"[]")
		}
		return count
	case string:
		if sanitizer.SanitizeText(item) != item {
			return 1
		}
		return 0
	default:
		return 0
	}
}

// approvalSecretProperty 判断 body/state 顶层属性是否整体属于秘密字段（含嵌套秘密路径的父属性）。
func approvalSecretProperty(property string, op OpMeta) bool {
	if IsSecretField(property) {
		return true
	}
	for _, field := range op.SecretFields {
		if strings.HasPrefix(field, property+".") || strings.HasPrefix(field, property+"[") {
			return true
		}
	}
	return false
}

// buildApprovalCardChanges 生成确定性改动的 from → to 列表：
//   - PUT/PATCH/DELETE 匹配同模板的非敏感 GET 用 StateReader 读取当前值生成 from；
//   - 读取失败或创建操作只有 to；DELETE 显示各当前字段（除秘密）→ "deleted"；
//   - 秘密字段只输出掩码标记（Sensitive=true），绝不输出任何真实值；
//   - 非目标 ID 的 query 参数显示为 query.<name> 新值。
func buildApprovalCardChanges(ctx context.Context, catalog *Catalog, op OpMeta, inv *Invocation, stateReader StateReader, sanitizer *Sanitizer) []ApprovalChange {
	changes := make([]ApprovalChange, 0)
	method := strings.ToLower(op.Method)
	var state map[string]any
	stateOK := false
	if stateReader != nil && catalog != nil && (method == "put" || method == "patch" || method == "delete") {
		if getOp, ok := approvalCounterpartGet(catalog, op); ok {
			if raw, err := stateReader.ReadState(ctx, getOp.ID, approvalStateArgs(inv)); err == nil && len(raw) > 0 {
				if decoded, derr := decodeJSONValue(raw); derr == nil {
					if object, ok := decoded.(map[string]any); ok {
						state = object
						stateOK = true
					}
				}
			}
		}
	}
	if method == "delete" {
		if stateOK {
			for _, key := range requestSortedKeys(state) {
				if len(changes) >= approvalMaxCardChanges {
					break
				}
				if approvalSecretProperty(key, op) || IsSecretField(key) {
					continue
				}
				changes = append(changes, ApprovalChange{
					Field: truncateRunes(key, approvalMaxCardFieldRunes),
					From:  approvalDisplayValue(sanitizer, state[key]),
					To:    "deleted",
				})
			}
		}
		if len(changes) == 0 {
			changes = append(changes, ApprovalChange{Field: "resource", To: "deleted"})
		}
	} else if len(inv.Req.Body) > 0 {
		if decoded, err := decodeJSONValue(inv.Req.Body); err == nil {
			if body, ok := decoded.(map[string]any); ok {
				for _, field := range requestSortedKeys(body) {
					if len(changes) >= approvalMaxCardChanges {
						break
					}
					if approvalSecretProperty(field, op) || IsSecretField(field) {
						changes = append(changes, ApprovalChange{
							Field:     truncateRunes(field, approvalMaxCardFieldRunes),
							To:        sanitizeMarker,
							Sensitive: true,
						})
						continue
					}
					change := ApprovalChange{
						Field: truncateRunes(field, approvalMaxCardFieldRunes),
						To:    approvalDisplayValue(sanitizer, body[field]),
					}
					if stateOK {
						if fromValue, exists := state[field]; exists && !approvalSecretProperty(field, op) && !IsSecretField(field) {
							change.From = approvalDisplayValue(sanitizer, fromValue)
						}
					}
					changes = append(changes, change)
				}
			}
		}
	}
	if len(changes) < approvalMaxCardChanges {
		if values, err := url.ParseQuery(inv.Req.RawQuery); err == nil {
			keys := make([]string, 0, len(values))
			for key := range values {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				if len(changes) >= approvalMaxCardChanges {
					break
				}
				lower := strings.ToLower(key)
				if lower == "id" || strings.HasSuffix(lower, "_id") {
					continue
				}
				change := ApprovalChange{Field: truncateRunes("query."+key, approvalMaxCardFieldRunes)}
				if IsSecretField("query." + key) {
					change.To = sanitizeMarker
					change.Sensitive = true
				} else {
					change.To = truncateRunes(sanitizeText(sanitizer, strings.Join(values[key], ",")), approvalMaxCardValueRunes)
				}
				changes = append(changes, change)
			}
		}
	}
	return changes
}

// approvalCounterpartGet 查找同路径模板的非敏感 GET 操作（按操作 ID 稳定排序）。
func approvalCounterpartGet(catalog *Catalog, op OpMeta) (OpMeta, bool) {
	if catalog == nil {
		return OpMeta{}, false
	}
	ids := make([]string, 0, len(catalog.Ops))
	for id := range catalog.Ops {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		meta := catalog.Ops[id]
		if meta.Method == "get" && meta.ReadOnly && !meta.SensitiveRead && meta.Path == op.Path {
			return meta, true
		}
	}
	return OpMeta{}, false
}

// approvalStateArgs 构造 StateReader 的 arguments 对象：保留 path 参数原始类型与白名单 query 参数。
func approvalStateArgs(inv *Invocation) json.RawMessage {
	pathArg := map[string]any{}
	queryArg := map[string]any{}
	if len(inv.Args) > 0 {
		if root, err := requestDecodeJSON(inv.Args); err == nil {
			if rootObj, ok := root.(map[string]any); ok {
				if argsObj, ok := rootObj["arguments"].(map[string]any); ok {
					if p, ok := argsObj["path"].(map[string]any); ok {
						pathArg = p
					}
					if q, ok := argsObj["query"].(map[string]any); ok {
						for key, value := range q {
							lower := strings.ToLower(key)
							if lower == "id" || strings.HasSuffix(lower, "_id") {
								queryArg[key] = value
							}
						}
					}
				}
			}
		}
	}
	if len(pathArg) == 0 {
		for key, value := range approvalPathParams(inv.Op.Path, inv.Req.Path) {
			pathArg[key] = value
		}
	}
	out := make(map[string]any)
	if len(pathArg) > 0 {
		out["path"] = pathArg
	}
	if len(queryArg) > 0 {
		out["query"] = queryArg
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return json.RawMessage("{}")
	}
	return raw
}

// approvalDisplayValue 脱敏后把 JSON 值转为卡片展示字符串（脱敏限长）。
func approvalDisplayValue(sanitizer *Sanitizer, value any) string {
	if sanitizer == nil {
		sanitizer = NewSanitizer()
	}
	sanitized := sanitizer.SanitizeValue(value)
	switch item := sanitized.(type) {
	case nil:
		return ""
	case string:
		return truncateRunes(item, approvalMaxCardValueRunes)
	default:
		raw, err := json.Marshal(item)
		if err != nil {
			return sanitizeMarker
		}
		return truncateRunes(string(raw), approvalMaxCardValueRunes)
	}
}

// ---------------------------------------------------------------------------
// 管理员秘密字段校验、合并与加密
// ---------------------------------------------------------------------------

// approvalSecretNamespace 是秘密字段所属请求位置。
type approvalSecretNamespace int

const (
	approvalSecretBody approvalSecretNamespace = iota
	approvalSecretQuery
	approvalSecretHeader
	approvalSecretPath
)

// approvalSecretToken 是秘密字段路径的一段：属性名与可选的数组下标（-1 表示 [] 全部）。
type approvalSecretToken struct {
	name     string
	hasIndex bool
	index    int
}

// parseApprovalSecretPath 解析秘密字段路径（如 password、secrets[].value、secrets[0].value）。
func parseApprovalSecretPath(path string) ([]approvalSecretToken, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("empty secret field path")
	}
	tokens := make([]approvalSecretToken, 0, 3)
	pos := 0
	for pos < len(path) {
		nameEnd := pos
		for nameEnd < len(path) && path[nameEnd] != '.' && path[nameEnd] != '[' {
			nameEnd++
		}
		name := path[pos:nameEnd]
		if name == "" {
			return nil, errors.New("invalid secret field path")
		}
		token := approvalSecretToken{name: name, index: -1}
		pos = nameEnd
		if pos < len(path) && path[pos] == '[' {
			closeIdx := strings.IndexByte(path[pos+1:], ']')
			if closeIdx < 0 {
				return nil, errors.New("invalid secret field path")
			}
			inside := path[pos+1 : pos+1+closeIdx]
			if inside != "" {
				value, err := strconv.Atoi(inside)
				if err != nil || value < 0 {
					return nil, errors.New("invalid secret field index")
				}
				token.index = value
			}
			token.hasIndex = true
			pos = pos + 1 + closeIdx + 1
			if pos < len(path) && path[pos] == '[' {
				return nil, errors.New("nested array index not supported")
			}
		}
		tokens = append(tokens, token)
		if pos < len(path) {
			if path[pos] != '.' {
				return nil, errors.New("invalid secret field path")
			}
			pos++
			if pos >= len(path) {
				return nil, errors.New("invalid secret field path")
			}
		}
	}
	return tokens, nil
}

// approvalSecretPatterns 返回该操作允许管理员填写的秘密字段路径（op.SecretFields 与必填集合的并集）。
func approvalSecretPatterns(op OpMeta) []string {
	set := make(map[string]struct{})
	for _, field := range op.SecretFields {
		if field != "" {
			set[field] = struct{}{}
		}
	}
	for _, field := range RequiredSecretFields(op) {
		if field != "" {
			set[field] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for field := range set {
		out = append(out, field)
	}
	sort.Strings(out)
	return out
}

// approvalSecretKeyAllowed 判断管理员提交的秘密字段键是否匹配允许模式（[] 可替换为数字下标）。
func approvalSecretKeyAllowed(key string, patterns []string) bool {
	keyTokens, err := parseApprovalSecretPath(key)
	if err != nil {
		return false
	}
	for _, pattern := range patterns {
		patternTokens, perr := parseApprovalSecretPath(pattern)
		if perr != nil || len(patternTokens) != len(keyTokens) {
			continue
		}
		matched := true
		for i := range patternTokens {
			if patternTokens[i].name != keyTokens[i].name {
				matched = false
				break
			}
			if patternTokens[i].hasIndex {
				if !keyTokens[i].hasIndex {
					matched = false
					break
				}
				if patternTokens[i].index >= 0 && patternTokens[i].index != keyTokens[i].index {
					matched = false
					break
				}
			} else if keyTokens[i].hasIndex {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// classifyApprovalSecretKey 判定秘密字段键落在 path/query/header/body 哪一位置；未知或歧义报错。
func classifyApprovalSecretKey(op OpMeta, tokens []approvalSecretToken) (approvalSecretNamespace, string, error) {
	if len(tokens) == 0 {
		return 0, "", fmt.Errorf("%w: invalid secret field", ErrApprovalSecrets)
	}
	base := tokens[0].name
	hasIndex := tokens[0].hasIndex
	pathMatch, queryMatch, headerMatch := false, false, false
	headerName := ""
	pathName := ""
	queryName := ""
	for _, p := range op.Params {
		switch strings.ToLower(p.In) {
		case "path":
			if strings.EqualFold(p.Name, base) && !hasIndex {
				pathMatch = true
				pathName = p.Name
			}
		case "query":
			if p.Name == base && !hasIndex {
				queryMatch = true
				queryName = p.Name
			}
		case "header":
			if strings.EqualFold(p.Name, base) && !hasIndex {
				headerMatch = true
				headerName = p.Name
			}
		}
	}
	bodyMatch := false
	if op.Body != nil {
		for _, name := range op.Body.Properties {
			if name == base {
				bodyMatch = true
				break
			}
		}
	}
	matches := 0
	for _, flag := range []bool{pathMatch, queryMatch, headerMatch, bodyMatch} {
		if flag {
			matches++
		}
	}
	if matches == 0 {
		return 0, "", fmt.Errorf("%w: unknown secret field", ErrApprovalSecrets)
	}
	if matches > 1 {
		return 0, "", fmt.Errorf("%w: ambiguous secret field", ErrApprovalSecrets)
	}
	switch {
	case pathMatch:
		return approvalSecretPath, pathName, nil
	case queryMatch:
		return approvalSecretQuery, queryName, nil
	case headerMatch:
		return approvalSecretHeader, headerName, nil
	default:
		return approvalSecretBody, base, nil
	}
}

// approvalHeaderKey 在 headers map 中按大小写不敏感查找 header 值。
func approvalHeaderValue(headers map[string]string, name string) string {
	for key, value := range headers {
		if strings.EqualFold(key, name) && value != "" {
			return value
		}
	}
	return ""
}

// approvalSecretPresentInBody 判断 body 中指定秘密路径是否存在且为非空字符串。
// 数组通配段要求数组存在且每个元素都满足。
func approvalSecretPresentInBody(node any, tokens []approvalSecretToken) bool {
	if len(tokens) == 0 || node == nil {
		return false
	}
	object, ok := node.(map[string]any)
	if !ok {
		return false
	}
	token := tokens[0]
	child, exists := object[token.name]
	if !exists {
		return false
	}
	if token.hasIndex {
		array, ok := child.([]any)
		if !ok || len(array) == 0 {
			return false
		}
		if len(tokens) == 1 {
			for _, element := range array {
				text, ok := element.(string)
				if !ok || text == "" {
					return false
				}
			}
			return true
		}
		for index, element := range array {
			if token.index >= 0 && token.index != index {
				continue
			}
			if !approvalSecretPresentInBody(element, tokens[1:]) {
				return false
			}
		}
		return true
	}
	if len(tokens) == 1 {
		text, ok := child.(string)
		return ok && text != ""
	}
	return approvalSecretPresentInBody(child, tokens[1:])
}

// applyApprovalSecretTokens 把秘密值写入 body 的嵌套数组路径（通配 [] 作用于每个元素，带下标作用于单个元素）。
func applyApprovalSecretTokens(node any, tokens []approvalSecretToken, value string) error {
	if len(tokens) == 0 {
		return fmt.Errorf("%w: invalid secret field", ErrApprovalSecrets)
	}
	object, ok := node.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: secret field parent is not an object", ErrApprovalSecrets)
	}
	token := tokens[0]
	child, exists := object[token.name]
	if token.hasIndex {
		array, ok := child.([]any)
		if !exists || !ok || len(array) == 0 {
			return fmt.Errorf("%w: secret field array is missing or empty", ErrApprovalSecrets)
		}
		if len(tokens) == 1 {
			return fmt.Errorf("%w: secret field array element is not addressable", ErrApprovalSecrets)
		}
		if token.index >= 0 {
			if token.index >= len(array) {
				return fmt.Errorf("%w: secret field array index out of range", ErrApprovalSecrets)
			}
			if err := applyApprovalSecretTokens(array[token.index], tokens[1:], value); err != nil {
				return err
			}
			return nil
		}
		for _, element := range array {
			if err := applyApprovalSecretTokens(element, tokens[1:], value); err != nil {
				return err
			}
		}
		return nil
	}
	if len(tokens) == 1 {
		object[token.name] = value
		return nil
	}
	if !exists {
		return fmt.Errorf("%w: secret field parent is missing", ErrApprovalSecrets)
	}
	return applyApprovalSecretTokens(child, tokens[1:], value)
}

// mergeApprovalSecrets 把管理员提交的秘密字段合并进规范化请求快照，并校验必填字段全部非空。
// 任何缺失、未知、空值、路径不支持或结构无法推断都返回 ErrApprovalSecrets（不修改入参）。
func mergeApprovalSecrets(op OpMeta, req CanonicalRequest, secrets map[string]string, sanitizer *Sanitizer) (CanonicalRequest, error) {
	if len(secrets) == 0 {
		return CanonicalRequest{}, fmt.Errorf("%w: no secret fields supplied", ErrApprovalSecrets)
	}
	patterns := approvalSecretPatterns(op)
	keys := make([]string, 0, len(secrets))
	for key := range secrets {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if strings.TrimSpace(key) == "" {
			return CanonicalRequest{}, fmt.Errorf("%w: secret field name is empty", ErrApprovalSecrets)
		}
		if secrets[key] == "" {
			return CanonicalRequest{}, fmt.Errorf("%w: secret values must not be empty", ErrApprovalSecrets)
		}
		if !approvalSecretKeyAllowed(key, patterns) {
			return CanonicalRequest{}, fmt.Errorf("%w: unknown secret field", ErrApprovalSecrets)
		}
	}

	merged := req
	merged.Headers = make(map[string]string, len(req.Headers))
	for name, value := range req.Headers {
		merged.Headers[name] = value
	}
	bodyParsed := false
	var body map[string]any
	bodyModified := false
	ensureBody := func() (map[string]any, error) {
		if bodyParsed {
			return body, nil
		}
		if len(req.Body) == 0 {
			body = map[string]any{}
			bodyParsed = true
			return body, nil
		}
		decoded, err := decodeJSONValue(req.Body)
		if err != nil {
			return nil, fmt.Errorf("%w: stored body is invalid", ErrApprovalSecrets)
		}
		object, ok := decoded.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: stored body is invalid", ErrApprovalSecrets)
		}
		body = object
		bodyParsed = true
		return body, nil
	}
	queryParsed := false
	queryValues := url.Values{}
	queryModified := false
	ensureQuery := func() url.Values {
		if !queryParsed {
			if values, err := url.ParseQuery(req.RawQuery); err == nil {
				queryValues = values
			}
			queryParsed = true
		}
		return queryValues
	}

	for _, key := range keys {
		value := secrets[key]
		tokens, err := parseApprovalSecretPath(key)
		if err != nil {
			return CanonicalRequest{}, fmt.Errorf("%w: invalid secret field", ErrApprovalSecrets)
		}
		namespace, name, cerr := classifyApprovalSecretKey(op, tokens)
		if cerr != nil {
			return CanonicalRequest{}, cerr
		}
		switch namespace {
		case approvalSecretBody:
			bodyMap, berr := ensureBody()
			if berr != nil {
				return CanonicalRequest{}, berr
			}
			if len(tokens) == 1 && !tokens[0].hasIndex {
				bodyMap[tokens[0].name] = value
			} else {
				if len(req.Body) == 0 {
					return CanonicalRequest{}, fmt.Errorf("%w: secret field array is missing", ErrApprovalSecrets)
				}
				if err := applyApprovalSecretTokens(bodyMap, tokens, value); err != nil {
					return CanonicalRequest{}, err
				}
			}
			body = bodyMap
			bodyModified = true
		case approvalSecretQuery:
			if len(tokens) != 1 || tokens[0].hasIndex {
				return CanonicalRequest{}, fmt.Errorf("%w: query secret field is not supported", ErrApprovalSecrets)
			}
			values := ensureQuery()
			values.Set(name, value)
			queryModified = true
		case approvalSecretHeader:
			if len(tokens) != 1 || tokens[0].hasIndex {
				return CanonicalRequest{}, fmt.Errorf("%w: header secret field is not supported", ErrApprovalSecrets)
			}
			if requestHeaderReserved(name) {
				return CanonicalRequest{}, fmt.Errorf("%w: reserved header secret field is not allowed", ErrApprovalSecrets)
			}
			if requestContainsControl(value) {
				return CanonicalRequest{}, fmt.Errorf("%w: invalid secret value", ErrApprovalSecrets)
			}
			merged.Headers[http.CanonicalHeaderKey(name)] = value
		case approvalSecretPath:
			return CanonicalRequest{}, fmt.Errorf("%w: path secret fields are not supported", ErrApprovalSecrets)
		default:
			return CanonicalRequest{}, fmt.Errorf("%w: unknown secret field", ErrApprovalSecrets)
		}
	}

	if bodyModified {
		raw, err := requestCanonicalJSON(body)
		if err != nil {
			return CanonicalRequest{}, fmt.Errorf("%w: encode merged body failed", ErrApprovalSecrets)
		}
		merged.Body = raw
		if _, ok := merged.Headers["Content-Type"]; !ok {
			merged.Headers["Content-Type"] = "application/json"
		}
	}
	if queryModified {
		merged.RawQuery = queryValues.Encode()
	}

	// 必填秘密字段必须全部以非空值存在（数组路径按实际数组元素校验）。
	var validationBody any
	if len(merged.Body) > 0 {
		if decoded, err := decodeJSONValue(merged.Body); err == nil {
			validationBody = decoded
		}
	}
	var parsedQuery url.Values
	queryValidated := false
	for _, pattern := range RequiredSecretFields(op) {
		tokens, perr := parseApprovalSecretPath(pattern)
		if perr != nil {
			return CanonicalRequest{}, fmt.Errorf("%w: invalid required secret field", ErrApprovalSecrets)
		}
		namespace, name, cerr := classifyApprovalSecretKey(op, tokens)
		if cerr != nil {
			return CanonicalRequest{}, cerr
		}
		switch namespace {
		case approvalSecretBody:
			if !approvalSecretPresentInBody(validationBody, tokens) {
				return CanonicalRequest{}, fmt.Errorf("%w: missing required secret field %q", ErrApprovalSecrets, pattern)
			}
		case approvalSecretQuery:
			if !queryValidated {
				if values, err := url.ParseQuery(merged.RawQuery); err == nil {
					parsedQuery = values
				}
				queryValidated = true
			}
			if parsedQuery.Get(name) == "" {
				return CanonicalRequest{}, fmt.Errorf("%w: missing required secret field %q", ErrApprovalSecrets, pattern)
			}
		case approvalSecretHeader:
			if approvalHeaderValue(merged.Headers, name) == "" {
				return CanonicalRequest{}, fmt.Errorf("%w: missing required secret field %q", ErrApprovalSecrets, pattern)
			}
		case approvalSecretPath:
			return CanonicalRequest{}, fmt.Errorf("%w: path secret fields are not supported", ErrApprovalSecrets)
		default:
			return CanonicalRequest{}, fmt.Errorf("%w: missing required secret field %q", ErrApprovalSecrets, pattern)
		}
	}
	if sanitizer == nil {
		sanitizer = NewSanitizer()
	}
	return merged, nil
}
