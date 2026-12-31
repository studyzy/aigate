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

// 助手运行时服务：配置读写与校验、运行创建（租约/限额/快照）、后台事件映射与生命周期、
// 会话详情/SSE/取消/审批决策，以及装配辅助（Runtime 构造 + ApprovalService 注入）。

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	trpcevent "trpc.group/trpc-go/trpc-agent-go/event"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/version"
)

// 运行时固定上限/默认间隔（设计 §6.6/§6.10）。
const (
	assistantDefaultRunTimeout       = 30 * time.Minute
	assistantDefaultLeaseRenew       = 15 * time.Second
	assistantDefaultCancelPoll       = 500 * time.Millisecond
	assistantDefaultReviewerTimeout  = 30 * time.Second
	assistantMaxMessageBytes         = 16 << 10
	assistantSessionTitleMaxRunes    = 40
	assistantSessionTitleLimit       = 191
	assistantSessionListDefaultLimit = 50
	assistantSessionListMaxLimit     = 500
	assistantMaxStreamsPerAdmin      = 2
	assistantTranscriptMaxEntries    = 20
	assistantBackgroundTimeout       = 10 * time.Second
	assistantEventPublishTimeout     = 5 * time.Second
	assistantConfigMaxRiskThreshold  = 100
	assistantConfigMinTimeoutSeconds = 30
	assistantConfigMaxTimeoutSeconds = 1800
)

// 服务层哨兵错误（调用方用 errors.Is 映射 HTTP 状态）。
var (
	// ErrConfigInvalid 表示配置校验失败（Task 13 映射 400）。
	ErrConfigInvalid = errors.New("invalid assistant configuration")
	// ErrServiceDisabled 表示助手配置未启用（映射 409）。
	ErrServiceDisabled = errors.New("assistant is disabled")
	// ErrServiceNotReady 表示助手内部密钥/模型未就绪（映射 409）。
	ErrServiceNotReady = errors.New("assistant is not ready")
	// ErrMessageInvalid 表示用户消息为空或超过 16 KiB（映射 400）。
	ErrMessageInvalid = errors.New("invalid assistant message")
	// ErrRunLimitReached 表示达到每管理员 ≤2 或全站 ≤16 的并发运行上限（映射 429）。
	ErrRunLimitReached = errors.New("assistant run limit reached")
	// ErrNoActiveRun 表示会话当前没有活跃运行（映射 409）。
	ErrNoActiveRun = errors.New("assistant session has no active run")
	// ErrRunInProgress 是 model.ErrAssistantRunActive 的别名（同会话已有活跃运行，映射 409）。
	ErrRunInProgress = model.ErrAssistantRunActive
	// ErrRunStartFailed 表示 runner 装配启动失败（映射 500 或通用失败）。
	ErrRunStartFailed = errors.New("assistant run failed to start")
	// ErrSessionInvalid 表示会话模式/标题等参数校验失败（映射 400）。
	ErrSessionInvalid = errors.New("invalid assistant session")
	// ErrSessionLimitReached 表示达到每管理员 ≤200 的会话上限（映射 429）。
	ErrSessionLimitReached = errors.New("assistant session limit reached")
	// ErrTooManyStreams 表示达到每管理员 ≤2 的并发 SSE 连接上限（映射 429）。
	ErrTooManyStreams = errors.New("too many assistant streams")
	// ErrShuttingDown 表示服务正在停机，拒绝新运行（映射 503/409）。
	ErrShuttingDown = errors.New("assistant service is shutting down")
	// ErrServiceNotConfigured 表示服务缺少必要依赖。
	ErrServiceNotConfigured = errors.New("assistant service is not configured")
)

// ConfigInput 是保存助手全局配置的入参（与 model.AssistantConfigInput 一一对应）。
type ConfigInput struct {
	Enabled                bool `json:"enabled"`
	ServiceModelID         uint `json:"service_model_id"`
	ReviewerServiceModelID uint `json:"reviewer_service_model_id"`
	RiskThreshold          int  `json:"risk_threshold"`
	ApprovalTimeoutSeconds int  `json:"approval_timeout_seconds"`
	RebuildInternalKey     bool `json:"rebuild_internal_key"`
}

// InternalKeyView 是内部专用密钥状态的脱敏视图（不含密文/明文/哈希）。
type InternalKeyView struct {
	ID            uint       `json:"id"`
	Name          string     `json:"name"`
	Prefix        string     `json:"prefix"`
	OwnerID       uint       `json:"owner_id"`
	OwnerUsername string     `json:"owner_username,omitempty"`
	OwnerEnabled  bool       `json:"owner_enabled"`
	Enabled       bool       `json:"enabled"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	Status        string     `json:"status"`
	Ready         bool       `json:"ready"`
	ReadyReason   string     `json:"ready_reason,omitempty"`
}

// ConfigView 是助手配置的只读视图：包含模型名称/有效性、内部密钥状态与就绪信息。
type ConfigView struct {
	Enabled                     bool            `json:"enabled"`
	Ready                       bool            `json:"ready"`
	ReadyReason                 string          `json:"ready_reason,omitempty"`
	ServiceModelID              uint            `json:"service_model_id"`
	ServiceModelName            string          `json:"service_model_name,omitempty"`
	ServiceModelValid           bool            `json:"service_model_valid"`
	ServiceModelProblem         string          `json:"service_model_problem,omitempty"`
	ReviewerServiceModelID      uint            `json:"reviewer_service_model_id"`
	ReviewerServiceModelName    string          `json:"reviewer_service_model_name,omitempty"`
	ReviewerServiceModelValid   bool            `json:"reviewer_service_model_valid"`
	ReviewerServiceModelProblem string          `json:"reviewer_service_model_problem,omitempty"`
	RiskThreshold               int             `json:"risk_threshold"`
	ApprovalTimeoutSeconds      int             `json:"approval_timeout_seconds"`
	InternalKey                 InternalKeyView `json:"internal_key"`
	UpdatedBy                   uint            `json:"updated_by"`
	UpdatedByUsername           string          `json:"updated_by_username,omitempty"`
	UpdatedAt                   time.Time       `json:"updated_at"`
	Version                     int             `json:"version"`
}

// StartRunResult 是 StartRun 的成功返回（HTTP 202 数据）。
type StartRunResult struct {
	RunID string `json:"run_id"`
	Mode  string `json:"mode"`
}

// SessionList 是当前管理员会话的分页列表：Items 为当前页，Total 为未软删会话总数。
type SessionList struct {
	Items     []model.AssistantSession  `json:"items"`
	Total     int64                     `json:"total"`
	Summaries map[string]SessionSummary `json:"summaries,omitempty"`
}

// SessionSummary 是会话列表/详情的轻量摘要：最近一条 user/assistant 消息的脱敏预览
// （≤80 rune）与待管理员确认的审批数量。
type SessionSummary struct {
	LastMessagePreview   string `json:"last_message_preview"`
	PendingApprovalCount int    `json:"pending_approval_count"`
}

// AdminAuth 是当前管理员请求的认证上下文：用户名与认证头仅用于工具/卡片状态读取。
type AdminAuth struct {
	AdminUsername string
	AuthHeaders   http.Header
}

// SessionDetail 是会话详情视图：会话行、消息历史投影、审批视图/卡片、活跃运行、有序消息时间线
// 与活动 run 已持久化事件的最大序号（游标）。
// 审批视图与卡片均不含 arguments_enc/args_sha256 等内部字段或明文秘密。
type SessionDetail struct {
	Session          *model.AssistantSession `json:"session"`
	Messages         []HistoryMessage        `json:"messages"`
	Approvals        []ApprovalView          `json:"approvals"`
	Cards            []*ApprovalCard         `json:"cards"`
	ActiveRun        *model.AssistantRun     `json:"active_run,omitempty"`
	ActiveRunLastSeq int64                   `json:"active_run_last_seq"`
	Timeline         []TimelineItem          `json:"timeline"`
	Summary          SessionSummary          `json:"summary"`
}

// 运行期事件载荷（Task 15 可据此解码；Broker 会再次脱敏/持久化）。
type (
	// MessageDeltaPayload 是 message_delta 事件载荷。
	MessageDeltaPayload struct {
		Content string `json:"content"`
	}
	// ToolCallPayload 是 tool_call 事件载荷（arguments 为脱敏后的 JSON 值）。
	ToolCallPayload struct {
		ToolCallID string          `json:"tool_call_id"`
		ToolName   string          `json:"tool_name,omitempty"`
		Operation  string          `json:"operation,omitempty"`
		Arguments  json.RawMessage `json:"arguments,omitempty"`
	}
	// ToolResultPayload 是 tool_result 事件载荷（result 为脱敏后的 JSON 值，status=completed/error）。
	ToolResultPayload struct {
		ToolCallID string          `json:"tool_call_id"`
		ToolName   string          `json:"tool_name,omitempty"`
		Result     json.RawMessage `json:"result,omitempty"`
		Status     string          `json:"status"`
		Error      string          `json:"error,omitempty"`
	}
	// ErrorPayload 是 error 事件载荷（稳定 code + 脱敏消息）。
	ErrorPayload struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	// DonePayload 是 done 事件载荷（终止时的运行状态）。
	DonePayload struct {
		Status string `json:"status"`
	}
)

// ServiceDeps 是 Service 的构造依赖。Store 必需；SessionService/Broker 缺省时自动创建；
// RunnerFactory 缺省时若提供 Catalog/Executor/SessionService/Gate/Handler 则自动装配。
type ServiceDeps struct {
	Store              *model.Store
	Catalog            *Catalog
	SessionService     *SessionService
	Broker             *Broker
	Executor           *Executor
	ApprovalService    *ApprovalService
	Gate               *GatePlugin
	RunnerFactory      RunnerFactory
	Handler            http.Handler
	Sanitizer          *Sanitizer
	Clock              func() time.Time
	NewID              func() string
	Version            string
	InstanceID         string
	RunTimeout         time.Duration
	LeaseRenewInterval time.Duration
	CancelPollInterval time.Duration
}

// Service 是管理助手运行时服务。并发安全；运行注册表与 waitgroup 支持优雅关闭。
type Service struct {
	store          *model.Store
	catalog        *Catalog
	sanitizer      *Sanitizer
	sessionService *SessionService
	broker         *Broker
	executor       *Executor
	approvals      *ApprovalService
	runnerFactory  RunnerFactory
	handler        http.Handler
	clock          func() time.Time
	newID          func() string
	version        string
	instanceID     string
	runTimeout     time.Duration
	leaseRenew     time.Duration
	cancelPoll     time.Duration

	// capacityMu 串行化本实例内的运行上限 count+claim 与会话上限 count+create。
	capacityMu sync.Mutex
	// streamMu 保护 streams（每管理员当前 SSE 连接数上限）。
	streamMu sync.Mutex
	streams  map[uint]int

	mu      sync.Mutex
	runs    map[string]*activeRun
	closing bool
	wg      sync.WaitGroup
}

// activeRun 是本实例正在执行的运行：状态含取消原因，取消动作幂等。
type activeRun struct {
	state  *runState
	cancel context.CancelFunc
}

// runState 记录首个取消原因（用户取消/墙钟超时/租约丢失/停机）。
type runState struct {
	reason atomic.Int32
}

// runCancelReason 是运行取消原因枚举。
type runCancelReason int32

const (
	runCancelNone runCancelReason = iota
	runCancelUser
	runCancelTimeout
	runCancelLeaseLost
	runCancelShutdown
)

// set 仅在尚无原因时写入并返回是否成功（首个原因生效）。
func (s *runState) set(reason runCancelReason) bool {
	if s == nil {
		return false
	}
	return s.reason.CompareAndSwap(0, int32(reason))
}

// get 读取当前取消原因。
func (s *runState) get() runCancelReason {
	if s == nil {
		return runCancelNone
	}
	return runCancelReason(s.reason.Load())
}

// cancelWith 记录原因并取消运行上下文；原因已存在时不覆盖。
func (a *activeRun) cancelWith(reason runCancelReason) {
	if a == nil || a.cancel == nil {
		return
	}
	if a.state.set(reason) {
		a.cancel()
	}
}

// cancelNoReason 直接取消上下文（用于记录失败后停止 runner，不改变取消原因）。
func (a *activeRun) cancelNoReason() {
	if a != nil && a.cancel != nil {
		a.cancel()
	}
}

// NewService 构造 Service 并回填默认依赖。
func NewService(d ServiceDeps) *Service {
	s := &Service{
		store:          d.Store,
		catalog:        d.Catalog,
		sanitizer:      d.Sanitizer,
		sessionService: d.SessionService,
		broker:         d.Broker,
		executor:       d.Executor,
		approvals:      d.ApprovalService,
		runnerFactory:  d.RunnerFactory,
		handler:        d.Handler,
		clock:          d.Clock,
		newID:          d.NewID,
		version:        strings.TrimSpace(d.Version),
		instanceID:     strings.TrimSpace(d.InstanceID),
		runTimeout:     d.RunTimeout,
		leaseRenew:     d.LeaseRenewInterval,
		cancelPoll:     d.CancelPollInterval,
		streams:        make(map[uint]int),
		runs:           make(map[string]*activeRun),
	}
	if s.sanitizer == nil {
		s.sanitizer = NewSanitizer()
	}
	if s.clock == nil {
		s.clock = time.Now
	}
	if s.newID == nil {
		s.newID = randomIdentifier
	}
	if s.sessionService == nil && s.store != nil {
		s.sessionService = NewSessionService(s.store)
	}
	if s.broker == nil {
		s.broker = NewBroker(s.store)
	}
	if s.version == "" {
		s.version = version.Version
	}
	if s.instanceID == "" {
		s.instanceID = "inst_" + s.newID()
	}
	if s.runTimeout <= 0 {
		s.runTimeout = assistantDefaultRunTimeout
	}
	if s.leaseRenew <= 0 {
		s.leaseRenew = assistantDefaultLeaseRenew
	}
	if s.cancelPoll <= 0 {
		s.cancelPoll = assistantDefaultCancelPoll
	}
	if s.runnerFactory == nil && d.Gate != nil && d.Handler != nil && d.Executor != nil && d.Catalog != nil && s.sessionService != nil {
		s.runnerFactory = NewRunnerFactory(RunnerFactoryDeps{
			Catalog:        d.Catalog,
			Executor:       d.Executor,
			SessionService: s.sessionService,
			Gate:           d.Gate,
			ModelHandler:   d.Handler,
		})
	}
	return s
}

// now 返回服务时钟当前时间。
func (s *Service) now() time.Time { return s.clock() }

// ------ 配置读写与校验 ------

// modelInspection 是单个模型引用的校验结果。
type modelInspection struct {
	Name    string
	Valid   bool
	Problem string
}

// inspectConfigModel 检查服务/审查模型的启用与协议兼容性：助手模型要求 chat mode，
// 审查模型另可按决策 mode 分流。
func (s *Service) inspectConfigModel(ctx context.Context, id uint, reviewer bool) (modelInspection, error) {
	label := "service model"
	if reviewer {
		label = "reviewer service model"
	}
	if id == 0 {
		return modelInspection{Problem: label + " is not configured"}, nil
	}
	row, err := s.store.GetServiceModel(ctx, id)
	if err != nil {
		if model.IsNotFound(err) || errors.Is(err, model.ErrNotDownstreamModel) {
			return modelInspection{Problem: label + " not found"}, nil
		}
		return modelInspection{}, err
	}
	name := strings.TrimSpace(row.Name)
	if name == "" {
		name = strings.TrimSpace(row.NameKey)
	}
	if !row.Enabled {
		return modelInspection{Name: name, Problem: label + " is disabled"}, nil
	}
	protocols, err := s.store.ServiceModelProtocols(ctx, []uint{id})
	if err != nil {
		return modelInspection{}, err
	}
	list := protocols[id]
	mode := provider.ModeForProtocols(list)
	if !reviewer {
		if mode != provider.ModeChat {
			return modelInspection{Name: name, Problem: label + " does not support chat mode"}, nil
		}
		return modelInspection{Name: name, Valid: true}, nil
	}
	// 审查模型按 mode 分流：chat 沿用白名单，decisions 要求唯一决策协议，
	// 其余 mode 与助手模型口径一致。
	switch mode {
	case provider.ModeChat:
		if !reviewerProtocolsAllowed(list) {
			return modelInspection{Name: name, Problem: label + " must use the OpenAI Chat Completions protocol"}, nil
		}
	case provider.ModeDecisions:
		if _, ok := reviewerDecisionEndpoint(list); !ok {
			return modelInspection{Name: name, Problem: label + " must use exactly one decision protocol (mixed protocols are not supported)"}, nil
		}
	default:
		return modelInspection{Name: name, Problem: label + " does not support chat mode"}, nil
	}
	return modelInspection{Name: name, Valid: true}, nil
}

// buildConfigView 组装配置视图（包含内部密钥脱敏状态与就绪原因）。
func (s *Service) buildConfigView(ctx context.Context, cfg *model.AssistantConfig) (*ConfigView, error) {
	if cfg == nil {
		return nil, ErrServiceNotConfigured
	}
	keyReady, keyReason := s.store.AssistantKeyReady(ctx, cfg)
	serviceInspect, err := s.inspectConfigModel(ctx, cfg.ServiceModelID, false)
	if err != nil {
		return nil, err
	}
	reviewerID := cfg.ReviewerServiceModelID
	if reviewerID == 0 {
		reviewerID = cfg.ServiceModelID
	}
	reviewerInspect, err := s.inspectConfigModel(ctx, reviewerID, true)
	if err != nil {
		return nil, err
	}
	view := &ConfigView{
		Enabled:                     cfg.Enabled,
		ServiceModelID:              cfg.ServiceModelID,
		ServiceModelName:            serviceInspect.Name,
		ServiceModelValid:           serviceInspect.Valid,
		ServiceModelProblem:         serviceInspect.Problem,
		ReviewerServiceModelID:      cfg.ReviewerServiceModelID,
		ReviewerServiceModelName:    reviewerInspect.Name,
		ReviewerServiceModelValid:   reviewerInspect.Valid,
		ReviewerServiceModelProblem: reviewerInspect.Problem,
		RiskThreshold:               cfg.RiskThreshold,
		ApprovalTimeoutSeconds:      cfg.ApprovalTimeoutSeconds,
		UpdatedBy:                   cfg.UpdatedBy,
		UpdatedAt:                   cfg.UpdatedAt,
		Version:                     cfg.Version,
	}
	keyView := InternalKeyView{
		ID:          cfg.InternalKeyID,
		Status:      "missing",
		Ready:       keyReady,
		ReadyReason: keyReason,
	}
	if cfg.InternalKeyID != 0 {
		keyRow, err := s.store.GetAPIKeyByID(ctx, cfg.InternalKeyID)
		if err != nil {
			if !model.IsNotFound(err) {
				return nil, err
			}
			keyView.Status = "missing"
		} else {
			keyView.Name = keyRow.Name
			keyView.Prefix = keyRow.ProxyTokenPrefix
			keyView.OwnerID = keyRow.UserID
			keyView.Enabled = keyRow.Enabled
			if keyRow.ExpiresAt != nil {
				expires := *keyRow.ExpiresAt
				keyView.ExpiresAt = &expires
			}
			keyView.Status = "ready"
			if !keyRow.Enabled {
				keyView.Status = "disabled"
			} else if keyRow.ExpiresAt != nil && !s.now().Before(*keyRow.ExpiresAt) {
				keyView.Status = "expired"
			}
			if owner, err := s.store.GetUserByID(ctx, keyRow.UserID); err != nil {
				if !model.IsNotFound(err) {
					return nil, err
				}
				keyView.Status = "owner_disabled"
			} else {
				keyView.OwnerUsername = owner.Username
				keyView.OwnerEnabled = owner.Enabled
				if !owner.Enabled {
					keyView.Status = "owner_disabled"
				}
			}
			if !keyReady && keyView.Status == "ready" {
				keyView.Status = "not_ready"
			}
		}
	}
	view.InternalKey = keyView
	if cfg.UpdatedBy != 0 {
		if updatedBy, err := s.store.GetUserByID(ctx, cfg.UpdatedBy); err == nil {
			view.UpdatedByUsername = updatedBy.Username
		} else if !model.IsNotFound(err) {
			return nil, err
		}
	}
	ready := true
	reason := ""
	switch {
	case !cfg.Enabled:
		ready = false
		reason = ErrServiceDisabled.Error()
	case !keyReady:
		ready = false
		reason = keyReason
	case !serviceInspect.Valid:
		ready = false
		reason = serviceInspect.Problem
	case !reviewerInspect.Valid:
		ready = false
		reason = reviewerInspect.Problem
	case cfg.RiskThreshold < 0 || cfg.RiskThreshold > assistantConfigMaxRiskThreshold:
		ready = false
		reason = "risk threshold is out of range"
	case cfg.ApprovalTimeoutSeconds < assistantConfigMinTimeoutSeconds || cfg.ApprovalTimeoutSeconds > assistantConfigMaxTimeoutSeconds:
		ready = false
		reason = "approval timeout is out of range"
	}
	view.Ready = ready
	view.ReadyReason = reason
	return view, nil
}

// Config 读取助手配置视图。配置行缺失时使用稳定默认值（不返回错误）。
func (s *Service) Config(ctx context.Context) (*ConfigView, error) {
	if s == nil || s.store == nil {
		return nil, ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := s.store.GetAssistantConfig(ctx)
	if err != nil {
		return nil, err
	}
	return s.buildConfigView(ctx, cfg)
}

// validateConfigInput 在保存前校验配置：标量范围、服务模型存在/启用/chat 模式、
// 审查模型协议白名单。失败返回包装 ErrConfigInvalid 的错误。
func (s *Service) validateConfigInput(ctx context.Context, actorID uint, in ConfigInput) error {
	if actorID == 0 {
		return fmt.Errorf("%w: actor admin is required", ErrConfigInvalid)
	}
	if in.ServiceModelID == 0 {
		return fmt.Errorf("%w: service_model_id is required", ErrConfigInvalid)
	}
	if in.RiskThreshold < 0 || in.RiskThreshold > assistantConfigMaxRiskThreshold {
		return fmt.Errorf("%w: risk_threshold must be between 0 and 100", ErrConfigInvalid)
	}
	if in.ApprovalTimeoutSeconds < assistantConfigMinTimeoutSeconds || in.ApprovalTimeoutSeconds > assistantConfigMaxTimeoutSeconds {
		return fmt.Errorf("%w: approval_timeout_seconds must be between 30 and 1800", ErrConfigInvalid)
	}
	serviceInspect, err := s.inspectConfigModel(ctx, in.ServiceModelID, false)
	if err != nil {
		return err
	}
	if !serviceInspect.Valid {
		return fmt.Errorf("%w: %s", ErrConfigInvalid, serviceInspect.Problem)
	}
	reviewerID := in.ReviewerServiceModelID
	if reviewerID == 0 {
		reviewerID = in.ServiceModelID
	}
	reviewerInspect, err := s.inspectConfigModel(ctx, reviewerID, true)
	if err != nil {
		return err
	}
	if !reviewerInspect.Valid {
		return fmt.Errorf("%w: %s", ErrConfigInvalid, reviewerInspect.Problem)
	}
	return nil
}

// UpdateConfig 校验并保存助手配置（含内部密钥同步），返回保存后的配置视图。
// 校验失败返回 ErrConfigInvalid；并发版本冲突原样返回 model.ErrAssistantConfigConflict。
func (s *Service) UpdateConfig(ctx context.Context, actorID uint, in ConfigInput) (*ConfigView, error) {
	if s == nil || s.store == nil {
		return nil, ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.validateConfigInput(ctx, actorID, in); err != nil {
		return nil, err
	}
	saved, err := s.store.SaveAssistantConfig(ctx, model.AssistantConfigInput{
		Enabled:                in.Enabled,
		ServiceModelID:         in.ServiceModelID,
		ReviewerServiceModelID: in.ReviewerServiceModelID,
		RiskThreshold:          in.RiskThreshold,
		ApprovalTimeoutSeconds: in.ApprovalTimeoutSeconds,
		RebuildInternalKey:     in.RebuildInternalKey,
		ActorAdminID:           actorID,
	})
	if err != nil {
		if errors.Is(err, model.ErrAssistantConfigConflict) {
			return nil, err
		}
		if model.IsValidationError(err) {
			return nil, fmt.Errorf("%w: %s", ErrConfigInvalid, err.Error())
		}
		return nil, err
	}
	return s.buildConfigView(ctx, saved)
}

// ------ 会话管理 ------

// CreateSession 创建当前管理员的会话：模式为空默认 manual，标题经脱敏并截断到 191 rune，
// 每管理员未软删会话上限 200（本实例内 count+create 串行化）。
func (s *Service) CreateSession(ctx context.Context, adminID uint, title, mode string) (*model.AssistantSession, error) {
	if s == nil || s.store == nil {
		return nil, ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	modeValue, err := normalizeAssistantSessionMode(mode, true)
	if err != nil {
		return nil, err
	}
	titleValue := s.sanitizeSessionTitle(title)
	id, err := newAssistantSessionID()
	if err != nil {
		return nil, err
	}
	s.capacityMu.Lock()
	defer s.capacityMu.Unlock()
	count, err := s.store.CountAssistantSessions(ctx, adminID)
	if err != nil {
		return nil, err
	}
	if count >= model.AssistantMaxSessionsPerAdmin {
		return nil, fmt.Errorf("%w: too many sessions for this administrator", ErrSessionLimitReached)
	}
	row, err := s.store.CreateAssistantSession(ctx, adminID, titleValue, modeValue, id)
	if err != nil {
		if model.IsValidationError(err) {
			return nil, fmt.Errorf("%w: %s", ErrSessionInvalid, err.Error())
		}
		return nil, err
	}
	return row, nil
}

// ListSessions 分页列出当前管理员的未软删会话（仅本人）：limit<=0 默认 50、上限 500，
// offset<0 按 0 处理；Total 为未软删会话总数。
func (s *Service) ListSessions(ctx context.Context, adminID uint, limit, offset int) (*SessionList, error) {
	if s == nil || s.store == nil {
		return nil, ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = assistantSessionListDefaultLimit
	} else if limit > assistantSessionListMaxLimit {
		limit = assistantSessionListMaxLimit
	}
	if offset < 0 {
		offset = 0
	}
	items, err := s.store.ListAssistantSessions(ctx, adminID, limit, offset)
	if err != nil {
		return nil, err
	}
	total, err := s.store.CountAssistantSessions(ctx, adminID)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = make([]model.AssistantSession, 0)
	}
	summaries := make(map[string]SessionSummary, len(items))
	ids := make([]string, 0, len(items))
	for i := range items {
		ids = append(ids, items[i].ID)
	}
	pending, err := s.store.CountPendingAssistantApprovalsBySession(ctx, adminID, ids)
	if err != nil {
		return nil, err
	}
	previews := map[string]string{}
	if s.sessionService != nil && len(ids) > 0 {
		previews, err = s.sessionService.LastMessagePreviews(ctx, adminID, ids)
		if err != nil {
			return nil, err
		}
	}
	for i := range items {
		summaries[items[i].ID] = SessionSummary{
			LastMessagePreview:   previews[items[i].ID],
			PendingApprovalCount: pending[items[i].ID],
		}
	}
	return &SessionList{Items: items, Total: total, Summaries: summaries}, nil
}

// UpdateSession 局部更新当前管理员会话的标题/模式（nil 字段不改）：标题脱敏截断，模式
// 仅允许 manual/auto_review/full_auto；不存在/非本人返回 model.ErrAssistantNotFound。
func (s *Service) UpdateSession(ctx context.Context, adminID uint, id string, title, mode *string) (*model.AssistantSession, error) {
	if s == nil || s.store == nil {
		return nil, ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var cleanTitle *string
	if title != nil {
		value := s.sanitizeSessionTitle(*title)
		cleanTitle = &value
	}
	var validMode *string
	if mode != nil {
		value, err := normalizeAssistantSessionMode(*mode, false)
		if err != nil {
			return nil, err
		}
		validMode = &value
	}
	row, err := s.store.UpdateAssistantSession(ctx, adminID, id, cleanTitle, validMode)
	if err != nil {
		if model.IsValidationError(err) {
			return nil, fmt.Errorf("%w: %s", ErrSessionInvalid, err.Error())
		}
		return nil, err
	}
	return row, nil
}

// DeleteSession 删除当前管理员会话：先请求取消并取消本实例中已知的活跃运行，再由 Store
// 在同一事务中中止活跃运行/审批并软删会话；不存在/非本人返回 model.ErrAssistantNotFound。
func (s *Service) DeleteSession(ctx context.Context, adminID uint, id string) error {
	if s == nil || s.store == nil {
		return ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.Cancel(ctx, adminID, id); err != nil {
		return err
	}
	return s.store.DeleteAssistantSession(ctx, adminID, id)
}

// normalizeAssistantSessionMode 规范会话模式：trim 后校验 manual/auto_review/full_auto；
// allowEmpty 为 true 时空值回退 manual，否则空值也是参数错误（ErrSessionInvalid）。
func normalizeAssistantSessionMode(mode string, allowEmpty bool) (string, error) {
	trimmed := strings.TrimSpace(mode)
	if allowEmpty && trimmed == "" {
		return model.AssistantModeManual, nil
	}
	switch trimmed {
	case model.AssistantModeManual, model.AssistantModeAutoReview, model.AssistantModeFullAuto:
		return trimmed, nil
	}
	return "", fmt.Errorf("%w: mode must be manual, auto_review, or full_auto", ErrSessionInvalid)
}

// sanitizeSessionTitle 脱敏并截断会话标题到 191 rune（trim 首尾空白）。
func (s *Service) sanitizeSessionTitle(title string) string {
	sanitizer := s.sanitizer
	if sanitizer == nil {
		sanitizer = NewSanitizer()
	}
	return truncateRunes(strings.TrimSpace(sanitizer.SanitizeText(title)), assistantSessionTitleLimit)
}

// ------ 运行创建与生命周期 ------

// StartRun 校验并创建一次运行：消息内容/会话归属/配置启用与就绪/模型有效性/无活跃运行/
// 并发上限 → 生成标题（首条消息）→ 抢占运行（CAS）→ 同步启动 RunnerFactory → 后台消费
// 框架事件并维护运行终态与 done 事件。成功返回 run_id 与模式快照。
func (s *Service) StartRun(ctx context.Context, adminID uint, sessionID, content string, auth http.Header) (*StartRunResult, error) {
	if s == nil || s.store == nil || s.runnerFactory == nil {
		return nil, ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s.isClosing() {
		return nil, ErrShuttingDown
	}
	if strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("%w: message content is required", ErrMessageInvalid)
	}
	if len(content) > assistantMaxMessageBytes {
		return nil, fmt.Errorf("%w: message content exceeds 16 KiB", ErrMessageInvalid)
	}
	session, err := s.store.GetAssistantSession(ctx, adminID, sessionID)
	if err != nil {
		return nil, err
	}
	admin, err := s.store.GetUserByID(ctx, adminID)
	if err != nil {
		return nil, err
	}
	adminUsername := strings.TrimSpace(admin.Username)
	cfg, err := s.store.GetAssistantConfig(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, ErrServiceDisabled
	}
	if ready, reason := s.store.AssistantKeyReady(ctx, cfg); !ready {
		return nil, fmt.Errorf("%w: %s", ErrServiceNotReady, reason)
	}
	serviceInspect, err := s.inspectConfigModel(ctx, cfg.ServiceModelID, false)
	if err != nil {
		return nil, err
	}
	if !serviceInspect.Valid {
		return nil, fmt.Errorf("%w: %s", ErrServiceNotReady, serviceInspect.Problem)
	}
	reviewerID := cfg.ReviewerServiceModelID
	if reviewerID == 0 {
		reviewerID = cfg.ServiceModelID
	}
	reviewerInspect, err := s.inspectConfigModel(ctx, reviewerID, true)
	if err != nil {
		return nil, err
	}
	if !reviewerInspect.Valid {
		return nil, fmt.Errorf("%w: %s", ErrServiceNotReady, reviewerInspect.Problem)
	}
	if cfg.RiskThreshold < 0 || cfg.RiskThreshold > assistantConfigMaxRiskThreshold ||
		cfg.ApprovalTimeoutSeconds < assistantConfigMinTimeoutSeconds || cfg.ApprovalTimeoutSeconds > assistantConfigMaxTimeoutSeconds {
		return nil, fmt.Errorf("%w: invalid configuration values", ErrServiceNotReady)
	}
	plainKey, err := crypto.Open(cfg.InternalKeyEnc)
	if err != nil || strings.TrimSpace(plainKey) == "" {
		return nil, fmt.Errorf("%w: internal key decrypt failed", ErrServiceNotReady)
	}
	mode := strings.TrimSpace(session.Mode)
	if mode == "" {
		mode = model.AssistantModeManual
	}
	runID, err := s.reserveRun(ctx, adminID, session, mode, content)
	if err != nil {
		return nil, err
	}
	serviceName := serviceInspect.Name
	reviewerName := reviewerInspect.Name
	if reviewerID == cfg.ServiceModelID && reviewerName == "" {
		reviewerName = serviceName
	}
	authHeaders := filterAssistantAuthHeaders(auth)
	runCtx, cancel := context.WithCancel(context.Background())
	runCtx = WithRunInfo(runCtx, RunInfo{
		AdminID:       adminID,
		AdminUsername: adminUsername,
		SessionID:     sessionID,
		RunID:         runID,
		Mode:          mode,
		AuthHeaders:   authHeaders,
	})
	input := RunInput{
		AdminID:       adminID,
		AdminUsername: adminUsername,
		SessionID:     sessionID,
		RunID:         runID,
		Mode:          mode,
		Content:       content,
		AuthHeaders:   authHeaders,
		Config: RunConfig{
			ServiceModelID:           cfg.ServiceModelID,
			ServiceModelName:         serviceName,
			ReviewerServiceModelID:   cfg.ReviewerServiceModelID,
			ReviewerServiceModelName: reviewerName,
			RiskThreshold:            cfg.RiskThreshold,
			ApprovalTimeoutSeconds:   cfg.ApprovalTimeoutSeconds,
			APIKey:                   plainKey,
		},
	}
	handle, startErr := s.startRunnerSafely(runCtx, input)
	if startErr != nil || handle == nil {
		cancel()
		if handle != nil {
			handle.Cancel()
		}
		logger.Error("assistant run failed to start", "run_id", runID, "session_id", sessionID, "admin_id", adminID)
		s.finishRunWithoutLifecycle(runID, model.AssistantRunStatusFailed, "start_failed", "assistant run failed to start")
		return nil, ErrRunStartFailed
	}
	state := &runState{}
	ar := &activeRun{state: state, cancel: cancel}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		ar.cancelWith(runCancelShutdown)
		handle.Cancel()
		s.finishRunWithoutLifecycle(runID, model.AssistantRunStatusAborted, "server_shutdown", "server is shutting down")
		return nil, ErrShuttingDown
	}
	s.runs[runID] = ar
	s.wg.Add(1)
	s.mu.Unlock()
	timer := time.AfterFunc(s.runTimeout, func() { ar.cancelWith(runCancelTimeout) })
	go s.runLifecycle(input, ar, handle, runCtx, timer)
	return &StartRunResult{RunID: runID, Mode: mode}, nil
}

// reserveRun 在本实例 capacityMu 内串行执行运行上限 count+claim：先检查同会话活跃运行，
// 再统计每管理员/全站上限，最后生成首条消息标题并 CAS 抢占。跨实例仍依赖 ClaimAssistantRun
// 的会话 CAS 与运行计数（上限为软校验；数据库原子上限未实现）。
func (s *Service) reserveRun(ctx context.Context, adminID uint, session *model.AssistantSession, mode, content string) (string, error) {
	s.capacityMu.Lock()
	defer s.capacityMu.Unlock()
	sessionID := session.ID
	now := s.now().UTC()
	if active, activeErr := s.store.GetActiveAssistantRun(ctx, adminID, sessionID); activeErr == nil && active != nil {
		if active.LeaseUntil != nil && active.LeaseUntil.After(now) {
			return "", model.ErrAssistantRunActive
		}
	} else if activeErr != nil && !errors.Is(activeErr, model.ErrAssistantNotFound) {
		return "", activeErr
	}
	counts, err := s.store.CountActiveAssistantRuns(ctx, adminID, now)
	if err != nil {
		return "", err
	}
	if counts.Admin >= model.AssistantMaxActiveRunsPerAdmin {
		return "", fmt.Errorf("%w: too many active assistant runs for this administrator", ErrRunLimitReached)
	}
	if counts.Global >= model.AssistantMaxActiveRunsGlobal {
		return "", fmt.Errorf("%w: too many active assistant runs", ErrRunLimitReached)
	}
	if strings.TrimSpace(session.Title) == "" {
		title := generateAssistantSessionTitle(s.sanitizer, content)
		if title != "" {
			if _, err := s.store.UpdateAssistantSession(ctx, adminID, sessionID, &title, nil); err != nil {
				return "", err
			}
		}
	}
	runID := truncateRunes("run_"+s.newID(), 64)
	if _, err := s.store.ClaimAssistantRun(ctx, sessionID, adminID, runID, mode, s.instanceID, now); err != nil {
		return "", err
	}
	return runID, nil
}

// startRunnerSafely 调用 RunnerFactory.Start 并捕获 panic：只记录固定元数据（不输出 panic
// 值/参数/密钥），转换为 ErrRunStartFailed。
func (s *Service) startRunnerSafely(ctx context.Context, input RunInput) (handle RunHandle, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Error("assistant runner start panicked",
				"run_id", input.RunID, "session_id", input.SessionID, "admin_id", input.AdminID)
			handle = nil
			err = ErrRunStartFailed
		}
	}()
	return s.runnerFactory.Start(ctx, input)
}

// finishRunWithoutLifecycle 在运行尚未进入生命周期 goroutine 时收尾（启动失败/停机竞态）。
func (s *Service) finishRunWithoutLifecycle(runID, status, code, message string) {
	ctx, cancel := context.WithTimeout(context.Background(), assistantBackgroundTimeout)
	defer cancel()
	_ = s.store.CancelRunApprovals(ctx, runID, s.now())
	if err := s.store.FinishAssistantRun(ctx, runID, status, code, message); err != nil {
		logger.Warn("assistant run finish failed", "run_id", runID)
	}
	s.publishRunEvent(runID, EventTypeError, ErrorPayload{Code: code, Message: message})
	s.publishRunEvent(runID, EventTypeDone, DonePayload{Status: status})
}

// runFailure 是一次运行失败的安全摘要（稳定 code + 脱敏消息）。
type runFailure struct {
	code    string
	message string
}

// eventMapper 把框架事件白名单映射为 UI 事件（同一次运行内去重工具调用/结果）。
type eventMapper struct {
	service         *Service
	runID           string
	seenToolCalls   map[string]struct{}
	seenToolResults map[string]struct{}
}

// newEventMapper 构造一次运行的事件映射器。
func newEventMapper(s *Service, runID string) *eventMapper {
	return &eventMapper{
		service:         s,
		runID:           runID,
		seenToolCalls:   make(map[string]struct{}),
		seenToolResults: make(map[string]struct{}),
	}
}

// publish 序列化载荷并经 Broker 发布（Broker 统一脱敏/持久化；要确保持久化不随 run ctx 取消）。
func (m *eventMapper) publish(eventType string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		logger.Warn("assistant run event encode failed", "run_id", m.runID, "event_type", eventType)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), assistantEventPublishTimeout)
	defer cancel()
	m.service.broker.Publish(ctx, m.runID, Event{Type: eventType, Payload: raw})
}

// mapFrameworkEvent 映射单条框架事件：流式增量→message_delta；最终 chat.completion 的
// tool_calls→tool_call（每个调用一次）；tool.response（非 partial）→tool_result；其余过滤。
func (m *eventMapper) mapFrameworkEvent(ev *trpcevent.Event) {
	if ev == nil || ev.Response == nil {
		return
	}
	rsp := ev.Response
	sanitizer := m.service.sanitizer
	if rsp.IsPartial {
		if rsp.Object != "" && rsp.Object != trpcmodel.ObjectTypeChatCompletionChunk {
			return
		}
		for _, choice := range rsp.Choices {
			content := choice.Delta.Content
			if content == "" {
				content = choice.Message.Content
			}
			if content == "" {
				continue
			}
			clean := sanitizer.SanitizeText(content)
			if clean == "" {
				continue
			}
			m.publish(EventTypeMessageDelta, MessageDeltaPayload{Content: clean})
		}
		return
	}
	switch rsp.Object {
	case "", trpcmodel.ObjectTypeChatCompletion:
		// 最终消息只取 tool_calls；文本已由流式增量送达，避免重复完整消息。
		for _, choice := range rsp.Choices {
			calls := choice.Message.ToolCalls
			if len(calls) == 0 {
				calls = choice.Delta.ToolCalls
			}
			for i, tc := range calls {
				m.publishToolCall(tc, i)
			}
		}
	case trpcmodel.ObjectTypeToolResponse:
		for _, choice := range rsp.Choices {
			m.publishToolResult(choice)
		}
	default:
		// preprocessing.* / state.update / runner.completion 等不映射（done 由生命周期统一发布）。
	}
}

// publishToolCall 发布一次工具调用事件（同 tool_call_id 只发一次；操作 ID 可从参数解析）。
func (m *eventMapper) publishToolCall(tc trpcmodel.ToolCall, index int) {
	id := truncateRunes(strings.TrimSpace(tc.ID), 128)
	name := truncateRunes(strings.TrimSpace(tc.Function.Name), 128)
	key := id
	if key == "" {
		key = name + "#" + strconv.Itoa(index)
	}
	if key == "" {
		return
	}
	if _, seen := m.seenToolCalls[key]; seen {
		return
	}
	m.seenToolCalls[key] = struct{}{}
	arguments := sanitizeEventJSONField(m.service.sanitizer, tc.Function.Arguments)
	operation := ""
	if len(arguments) > 0 {
		var root map[string]any
		if err := json.Unmarshal(arguments, &root); err == nil {
			if op, ok := root["operation"].(string); ok {
				operation = truncateRunes(strings.TrimSpace(m.service.sanitizer.SanitizeText(op)), 128)
			}
		}
	}
	m.publish(EventTypeToolCall, ToolCallPayload{
		ToolCallID: id,
		ToolName:   m.service.sanitizer.SanitizeText(name),
		Operation:  operation,
		Arguments:  arguments,
	})
}

// publishToolResult 发布一次工具结果事件（同 tool_call_id 只发一次；结果先脱敏）。
func (m *eventMapper) publishToolResult(choice trpcmodel.Choice) {
	msg := choice.Message
	if msg.ToolID == "" && choice.Delta.ToolID != "" {
		msg.ToolID = choice.Delta.ToolID
	}
	if msg.ToolName == "" && choice.Delta.ToolName != "" {
		msg.ToolName = choice.Delta.ToolName
	}
	content := msg.Content
	if content == "" {
		content = choice.Delta.Content
	}
	id := truncateRunes(strings.TrimSpace(msg.ToolID), 128)
	if id == "" {
		return
	}
	if _, seen := m.seenToolResults[id]; seen {
		return
	}
	m.seenToolResults[id] = struct{}{}
	result := sanitizeEventJSONField(m.service.sanitizer, []byte(content))
	// 与历史重建共用同一错误信封判定：仅完整错误信封（ok:false 且带 error/status）才算 error。
	status, errText := timelineToolResultStatus(result)
	if errText != "" {
		errText = truncateRunes(m.service.sanitizer.SanitizeText(errText), 512)
	}
	name := strings.TrimSpace(msg.ToolName)
	if name != "" {
		name = truncateRunes(m.service.sanitizer.SanitizeText(name), 128)
	}
	m.publish(EventTypeToolResult, ToolResultPayload{
		ToolCallID: id,
		ToolName:   name,
		Result:     result,
		Status:     status,
		Error:      errText,
	})
}

// sanitizeEventJSONField 把字符串/JSON 字段脱敏后编码为合法 JSON 值（非法 JSON 作为脱敏字符串）。
func sanitizeEventJSONField(sanitizer *Sanitizer, raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	if json.Valid(raw) {
		if sanitized, err := sanitizer.SanitizeJSON(raw); err == nil {
			return json.RawMessage(sanitized)
		}
	}
	encoded, err := json.Marshal(sanitizer.SanitizeText(string(raw)))
	if err != nil {
		return nil
	}
	return json.RawMessage(encoded)
}

// classifyRunResponseError 把框架响应错误映射为稳定 code 与脱敏消息（不泄露内部细节/密钥）。
func classifyRunResponseError(sanitizer *Sanitizer, rspErr *trpcmodel.ResponseError) runFailure {
	if rspErr == nil {
		return runFailure{code: "model_error", message: "model request failed"}
	}
	raw := strings.TrimSpace(rspErr.Message)
	codeText := ""
	if rspErr.Code != nil {
		codeText = *rspErr.Code
	}
	haystack := strings.ToLower(raw + " " + rspErr.Type + " " + codeText)
	message := truncateRunes(sanitizer.SanitizeText(raw), 512)
	if message == "" {
		message = "model request failed"
	}
	code := "model_error"
	switch {
	case strings.Contains(haystack, "quota"):
		code = "quota_exceeded"
	case strings.Contains(haystack, "rate limit"), strings.Contains(haystack, "rate_limit"),
		strings.Contains(haystack, "too many requests"), strings.Contains(haystack, "429"):
		code = "rate_limited"
	case strings.Contains(haystack, "401"), strings.Contains(haystack, "403"), strings.Contains(haystack, "unauthorized"),
		strings.Contains(haystack, "authentication"), strings.Contains(haystack, "forbidden"):
		code = "model_auth_error"
	case rspErr.Type == trpcmodel.ErrorTypeFlowError || rspErr.Type == trpcmodel.ErrorTypeRunError:
		code = "runner_error"
	}
	return runFailure{code: code, message: message}
}

// runLifecycle 消费框架事件、续租、轮询取消/停机并管理运行终态与事件发布。
func (s *Service) runLifecycle(input RunInput, ar *activeRun, handle RunHandle, runCtx context.Context, timer *time.Timer) {
	var finalizeOnce sync.Once
	finalize := func(status, code, message string, emitError bool) {
		finalizeOnce.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), assistantBackgroundTimeout)
			if err := s.store.CancelRunApprovals(ctx, input.RunID, s.now()); err != nil {
				logger.Warn("assistant run approval cancellation failed", "run_id", input.RunID)
			}
			if err := s.store.FinishAssistantRun(ctx, input.RunID, status, code, message); err != nil {
				logger.Warn("assistant run finish failed", "run_id", input.RunID)
			}
			cancel()
			if emitError {
				s.publishRunEvent(input.RunID, EventTypeError, ErrorPayload{Code: code, Message: message})
			}
			s.publishRunEvent(input.RunID, EventTypeDone, DonePayload{Status: status})
		})
	}
	defer s.wg.Done()
	// 捕获后台生命周期 panic：只记录固定元数据（不输出 panic 值），按失败收尾并发布 error/done。
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.Error("assistant run lifecycle panicked", "run_id", input.RunID, "session_id", input.SessionID)
			finalize(model.AssistantRunStatusFailed, "runner_error", "assistant run failed unexpectedly", true)
		}
	}()
	defer timer.Stop()
	defer func() {
		s.mu.Lock()
		if cur, ok := s.runs[input.RunID]; ok && cur == ar {
			delete(s.runs, input.RunID)
		}
		s.mu.Unlock()
	}()
	defer handle.Cancel()

	events := handle.Events()
	mapper := newEventMapper(s, input.RunID)
	var failure *runFailure
	var completed bool
	leaseTicker := time.NewTicker(s.leaseRenew)
	defer leaseTicker.Stop()
	cancelTicker := time.NewTicker(s.cancelPoll)
	defer cancelTicker.Stop()

loop:
	for {
		select {
		case <-runCtx.Done():
			break loop
		case ev, ok := <-events:
			if !ok {
				break loop
			}
			if ev == nil {
				continue
			}
			if ev.Response != nil && ev.Response.Error != nil {
				if ar.state.get() == runCancelNone {
					if failure == nil {
						classified := classifyRunResponseError(s.sanitizer, ev.Response.Error)
						failure = &classified
					}
					ar.cancelNoReason()
				}
				continue
			}
			if ev.IsRunnerCompletion() {
				completed = true
				break loop
			}
			mapper.mapFrameworkEvent(ev)
		case <-leaseTicker.C:
			if ar.state.get() != runCancelNone {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), assistantBackgroundTimeout)
			err := s.store.RenewAssistantRunLease(ctx, input.RunID, s.now().Add(model.AssistantRunLease))
			cancel()
			if err != nil {
				logger.Warn("assistant run lease renewal failed", "run_id", input.RunID, "session_id", input.SessionID)
				ar.cancelWith(runCancelLeaseLost)
			}
		case <-cancelTicker.C:
			if ar.state.get() != runCancelNone {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), assistantBackgroundTimeout)
			requested, err := s.store.GetAssistantRunCancelRequested(ctx, input.RunID)
			cancel()
			if err != nil {
				if errors.Is(err, model.ErrAssistantNotFound) {
					ar.cancelWith(runCancelLeaseLost)
				}
				continue
			}
			if requested {
				ar.cancelWith(runCancelUser)
			}
		}
	}

	status, code, message, emitError := s.resolveRunOutcome(ar.state.get(), failure, completed)
	finalize(status, code, message, emitError)
}

// resolveRunOutcome 根据取消原因/失败信息/是否完成计算终态、错误码与消息。
func (s *Service) resolveRunOutcome(reason runCancelReason, failure *runFailure, completed bool) (status, code, message string, emitError bool) {
	if failure != nil {
		return model.AssistantRunStatusFailed, failure.code, failure.message, true
	}
	switch reason {
	case runCancelUser:
		return model.AssistantRunStatusCancelled, "", "", false
	case runCancelTimeout:
		return model.AssistantRunStatusFailed, "run_timeout", "run exceeded the maximum duration", true
	case runCancelLeaseLost:
		return model.AssistantRunStatusAborted, "lease_expired", "run lease was lost", true
	case runCancelShutdown:
		return model.AssistantRunStatusAborted, "server_shutdown", "server is shutting down", true
	}
	if completed {
		return model.AssistantRunStatusCompleted, "", "", false
	}
	// 事件通道提前关闭/reason 无解释且未见 runner completion：按失败收尾，绝不误报完成。
	return model.AssistantRunStatusFailed, "runner_error", "assistant run ended before completion", true
}

// publishRunEvent 以背景上下文发布一条运行事件（确保持久化不随运行上下文取消）。
func (s *Service) publishRunEvent(runID, eventType string, payload any) {
	if s == nil || s.broker == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		logger.Warn("assistant run event encode failed", "run_id", runID, "event_type", eventType)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), assistantEventPublishTimeout)
	defer cancel()
	s.broker.Publish(ctx, runID, Event{Type: eventType, Payload: raw})
}

// isClosing 报告服务是否正在停机。
func (s *Service) isClosing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closing
}

// lookupActiveRun 按 runID 查找本实例注册的运行。
func (s *Service) lookupActiveRun(runID string) *activeRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs[runID]
}

// generateAssistantSessionTitle 从首条消息生成脱敏且 ≤40 字符的标题（空白折叠）。
func generateAssistantSessionTitle(sanitizer *Sanitizer, content string) string {
	if sanitizer == nil {
		sanitizer = NewSanitizer()
	}
	clean := sanitizer.SanitizeText(content)
	clean = strings.Join(strings.Fields(clean), " ")
	clean = strings.TrimSpace(clean)
	return truncateRunes(clean, assistantSessionTitleMaxRunes)
}

// assistantAllowedAuthHeaders 是 Service 入口允许转发的认证头白名单（大小写不敏感，按规范键保存）。
var assistantAllowedAuthHeaders = map[string]struct{}{
	http.CanonicalHeaderKey("Authorization"): {},
	http.CanonicalHeaderKey("Cookie"):        {},
	http.CanonicalHeaderKey("X-CSRF-Token"):  {},
}

// filterAssistantAuthHeaders 只保留认证所需请求头（Authorization/Cookie/X-CSRF-Token）并
// 深拷贝值；其余请求头在 Service 入口丢弃，nil 安全。
func filterAssistantAuthHeaders(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(assistantAllowedAuthHeaders))
	for key, values := range h {
		canonical := http.CanonicalHeaderKey(key)
		if _, ok := assistantAllowedAuthHeaders[canonical]; !ok {
			continue
		}
		if len(values) == 0 {
			out[canonical] = nil
			continue
		}
		out[canonical] = append([]string(nil), values...)
	}
	return out
}

// ------ 会话详情、SSE、取消与审批 ------

// ActiveRun 返回会话当前的活跃运行；会话不存在/非本人返回 model.ErrAssistantNotFound，
// 无活跃运行返回 ErrNoActiveRun。
func (s *Service) ActiveRun(ctx context.Context, adminID uint, sessionID string) (*model.AssistantRun, error) {
	if s == nil || s.store == nil {
		return nil, ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := s.store.GetAssistantSession(ctx, adminID, sessionID); err != nil {
		return nil, err
	}
	run, err := s.store.GetActiveAssistantRun(ctx, adminID, sessionID)
	if err != nil {
		if errors.Is(err, model.ErrAssistantNotFound) {
			return nil, ErrNoActiveRun
		}
		return nil, err
	}
	return run, nil
}

// SessionDetail 返回会话详情：历史消息、审批视图、审批卡片与活跃运行。
// 认证头用于生成待审批卡片时的当前状态读取（GET）；缺失时卡片退化为仅展示新值。
func (s *Service) SessionDetail(ctx context.Context, adminID uint, sessionID string, auth AdminAuth) (*SessionDetail, error) {
	if s == nil || s.store == nil {
		return nil, ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	session, err := s.store.GetAssistantSession(ctx, adminID, sessionID)
	if err != nil {
		return nil, err
	}
	// 必须先读活动 run 的 run 事件、再读审批视图：审批行总是先于 approval_required 事件落库，
	// 因此时间线快照中已有的审批事件，其审批行必能被随后的会话历史/审批读取看到。
	// 解码失败的已落库事件跳过并告警（仅记 run_id/seq），游标仍取已持久化事件的最大 seq。
	active, err := s.store.GetActiveAssistantRun(ctx, adminID, sessionID)
	if err != nil {
		if errors.Is(err, model.ErrAssistantNotFound) {
			active = nil
		} else {
			return nil, err
		}
	}
	activeLastSeq := int64(0)
	activeRunEvents := make([]Event, 0)
	if active != nil {
		rows, err := s.store.ListAssistantRunEvents(ctx, active.ID, 0)
		if err != nil {
			return nil, err
		}
		activeRunEvents = make([]Event, 0, len(rows))
		for i := range rows {
			if rows[i].Seq > activeLastSeq {
				activeLastSeq = rows[i].Seq
			}
			ev, decodeErr := decodeRunEvent(rows[i])
			if decodeErr != nil {
				logger.Warn("skip corrupt assistant run event", "run_id", rows[i].RunID, "seq", rows[i].Seq)
				continue
			}
			activeRunEvents = append(activeRunEvents, ev)
		}
	}
	messages := make([]HistoryMessage, 0)
	views := make([]ApprovalView, 0)
	if s.sessionService != nil {
		messages, views, err = s.sessionService.History(ctx, adminID, sessionID)
		if err != nil {
			return nil, err
		}
		if messages == nil {
			messages = make([]HistoryMessage, 0)
		}
		if views == nil {
			views = make([]ApprovalView, 0)
		}
	}
	cards := make([]*ApprovalCard, 0)
	if s.approvals != nil {
		rows, err := s.store.ListAssistantSessionApprovals(ctx, adminID, sessionID)
		if err != nil {
			return nil, err
		}
		header := filterAssistantAuthHeaders(auth.AuthHeaders)
		for i := range rows {
			row := rows[i]
			cardCtx := WithRunInfo(ctx, RunInfo{
				AdminID:       adminID,
				AdminUsername: auth.AdminUsername,
				SessionID:     sessionID,
				RunID:         row.RunID,
				Mode:          row.ModeSnapshot,
				AuthHeaders:   header,
			})
			card, cardErr := s.approvals.CardForApproval(cardCtx, &row)
			if cardErr != nil {
				card = s.approvals.metadataApprovalCard(&row)
			}
			cards = append(cards, card)
		}
	}
	approvalCards := make(map[string]*ApprovalCard, len(cards))
	for i := range cards {
		if cards[i] == nil || cards[i].ApprovalID == "" {
			continue
		}
		approvalCards[cards[i].ApprovalID] = cards[i]
	}
	runs, err := s.store.ListAssistantSessionRuns(ctx, adminID, sessionID)
	if err != nil {
		return nil, err
	}
	sessionEvents, err := s.store.ListAssistantSessionEvents(ctx, adminID, sessionID, 0)
	if err != nil {
		return nil, err
	}
	activeRunID := ""
	if active != nil {
		activeRunID = active.ID
	}
	timeline := buildTimeline(timelineInput{
		runs:            runs,
		activeRunID:     activeRunID,
		sessionEvents:   sessionEvents,
		approvals:       views,
		approvalCards:   approvalCards,
		activeRunEvents: activeRunEvents,
	})
	summary := SessionSummary{
		LastMessagePreview:   assistantLastMessagePreview(messages),
		PendingApprovalCount: 0,
	}
	for i := range views {
		if views[i].Status == model.AssistantApprovalStatusPending {
			summary.PendingApprovalCount++
		}
	}
	return &SessionDetail{
		Session:          session,
		Messages:         messages,
		Approvals:        views,
		Cards:            cards,
		ActiveRun:        active,
		ActiveRunLastSeq: activeLastSeq,
		Timeline:         timeline,
		Summary:          summary,
	}, nil
}

// ApprovalCard 返回单个审批的卡片视图（按当前管理员 owner 校验；含状态读取 best-effort）。
// 不存在/非本人返回 model.ErrAssistantNotFound；未配置审批服务返回 ErrApprovalNotConfigured。
func (s *Service) ApprovalCard(ctx context.Context, adminID uint, id string, auth AdminAuth) (*ApprovalCard, error) {
	if s == nil || s.store == nil {
		return nil, ErrServiceNotConfigured
	}
	if s.approvals == nil {
		return nil, ErrApprovalNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	row, err := s.store.GetAssistantApproval(ctx, adminID, id)
	if err != nil {
		return nil, err
	}
	cardCtx := WithRunInfo(ctx, RunInfo{
		AdminID:       adminID,
		AdminUsername: auth.AdminUsername,
		SessionID:     row.SessionID,
		RunID:         row.RunID,
		Mode:          row.ModeSnapshot,
		AuthHeaders:   filterAssistantAuthHeaders(auth.AuthHeaders),
	})
	return s.approvals.CardForApproval(cardCtx, row)
}

// DecideApproval 委托审批服务决策（批准/拒绝 + 可选秘密），错误原样上抛供 Task 13 映射。
func (s *Service) DecideApproval(ctx context.Context, adminID uint, id string, approve bool, reason string, secrets map[string]string) (*model.AssistantApproval, error) {
	if s == nil || s.approvals == nil {
		return nil, ErrApprovalNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.approvals.Decide(ctx, adminID, id, approve, reason, secrets)
}

// ServeStream 校验会话归属与活跃运行后委托 ServeEventStream；无活跃运行返回 ErrNoActiveRun
// （handler 须在写 SSE 响应头前映射 409）；每管理员并发 SSE 连接上限 2，超出返回
// ErrTooManyStreams，连接退出（含取消/错误）时释放名额。
func (s *Service) ServeStream(ctx context.Context, w http.ResponseWriter, r *http.Request, adminID uint, sessionID string) error {
	if s == nil || s.store == nil || s.broker == nil {
		return ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := s.store.GetAssistantSession(ctx, adminID, sessionID); err != nil {
		return err
	}
	run, err := s.store.GetActiveAssistantRun(ctx, adminID, sessionID)
	if err != nil {
		if errors.Is(err, model.ErrAssistantNotFound) {
			return ErrNoActiveRun
		}
		return err
	}
	if !s.acquireStream(adminID) {
		return ErrTooManyStreams
	}
	defer s.releaseStream(adminID)
	return ServeEventStream(ctx, w, r, s.broker, run.ID, StreamOptions{Heartbeat: defaultStreamHeartbeat})
}

// acquireStream 为管理员占用一个 SSE 连接名额；已达上限时返回 false。
func (s *Service) acquireStream(adminID uint) bool {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if s.streams == nil {
		s.streams = make(map[uint]int)
	}
	if s.streams[adminID] >= assistantMaxStreamsPerAdmin {
		return false
	}
	s.streams[adminID]++
	return true
}

// releaseStream 释放管理员的 SSE 连接名额（计数归零时清理 map 项）。
func (s *Service) releaseStream(adminID uint) {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if s.streams == nil {
		return
	}
	if s.streams[adminID] <= 1 {
		delete(s.streams, adminID)
		return
	}
	s.streams[adminID]--
}

// Cancel 请求取消当前管理员会话的活跃运行：写 cancel_requested 标记；本实例持有则立即取消
// 上下文；无活跃运行幂等返回 nil；会话不存在/非 owner 返回 model.ErrAssistantNotFound。
func (s *Service) Cancel(ctx context.Context, adminID uint, sessionID string) error {
	if s == nil || s.store == nil {
		return ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runID, err := s.store.RequestAssistantRunCancel(ctx, adminID, sessionID)
	if err != nil {
		return err
	}
	if runID == "" {
		return nil
	}
	if active := s.lookupActiveRun(runID); active != nil {
		active.cancelWith(runCancelUser)
	}
	if err := s.store.CancelRunApprovals(ctx, runID, s.now()); err != nil {
		logger.Warn("assistant run approval cancellation failed", "run_id", runID)
		return err
	}
	return nil
}

// CleanupTick 执行一次后台清理（过期审批/死运行/软删会话/保留期数据）。
func (s *Service) CleanupTick(ctx context.Context) error {
	if s == nil || s.store == nil {
		return ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.store.CleanupAssistant(ctx, s.now())
}

// RecoverStale 启动恢复：回收租约过期的活跃运行/审批并执行一次清理（幂等，不自动执行审批）。
func (s *Service) RecoverStale(ctx context.Context) error {
	if s == nil || s.store == nil {
		return ErrServiceNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.now()
	aborted, err := s.store.AbortStaleAssistantRuns(ctx, now)
	if err != nil {
		return err
	}
	if aborted > 0 {
		logger.Warn("assistant stale runs aborted", "count", aborted)
	}
	return s.store.CleanupAssistant(ctx, now)
}

// Shutdown 停机：拒绝新运行、取消本实例全部活跃运行、等待其生命周期收尾（受 ctx 超时约束）。
func (s *Service) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	s.closing = true
	active := make([]*activeRun, 0, len(s.runs))
	for _, run := range s.runs {
		active = append(active, run)
	}
	s.mu.Unlock()
	for _, run := range active {
		run.cancelWith(runCancelShutdown)
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ------ 审批服务注入与 Runtime 装配 ------

// executorStateReader 用执行器执行非敏感 GET 读取当前资源状态（审批卡片 from 字段）。
type executorStateReader struct {
	catalog   *Catalog
	executor  *Executor
	sanitizer *Sanitizer
}

// ReadState 校验 opID 为目录中的非敏感 GET（ReadOnly && !SensitiveRead && !FileOutput），
// 以 {"operation":opID,"arguments":args} 构建调用并经 Executor 执行；要求 2xx 且正文为合法
// JSON，返回脱敏后的 JSON。任何失败仅返回安全错误（细节不透出给模型）。
func (r *executorStateReader) ReadState(ctx context.Context, opID string, args json.RawMessage) (json.RawMessage, error) {
	if r == nil || r.catalog == nil || r.executor == nil {
		return nil, errors.New("state reader is not configured")
	}
	opID = strings.TrimSpace(opID)
	meta, ok := r.catalog.Ops[opID]
	if !ok {
		return nil, errors.New("state reader operation is unknown")
	}
	if !meta.ReadOnly || meta.SensitiveRead || meta.FileOutput || !strings.EqualFold(meta.Method, "get") {
		return nil, errors.New("state reader operation is not permitted")
	}
	if _, ok := RunInfoFrom(ctx); !ok {
		return nil, errors.New("state reader run context is unavailable")
	}
	args = json.RawMessage(strings.TrimSpace(string(args)))
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	var parsed any
	if err := json.Unmarshal(args, &parsed); err != nil {
		return nil, errors.New("state reader arguments are invalid")
	}
	if _, ok := parsed.(map[string]any); !ok {
		return nil, errors.New("state reader arguments are invalid")
	}
	wrapped, err := json.Marshal(map[string]any{"operation": opID, "arguments": json.RawMessage(args)})
	if err != nil {
		return nil, errors.New("state reader arguments are invalid")
	}
	inv, err := BuildInvocation(r.catalog, wrapped)
	if err != nil {
		return nil, errors.New("state reader invocation is invalid")
	}
	result := r.executor.Execute(ctx, inv)
	if result.StatusCode < 200 || result.StatusCode >= 300 {
		return nil, errors.New("state reader request failed")
	}
	if len(result.Body) == 0 || !json.Valid(result.Body) {
		return nil, errors.New("state reader response is invalid")
	}
	sanitizer := r.sanitizer
	if sanitizer == nil {
		sanitizer = NewSanitizer()
	}
	safe, err := sanitizer.SanitizeJSON(result.Body)
	if err != nil {
		return nil, errors.New("state reader response is unsafe")
	}
	return json.RawMessage(safe), nil
}

// RuntimeDeps 是完整助手运行时的装配依赖：模型内层根 mux（ModelHandler）与受限工具 mux
// （ToolHandler）分别用于进程内模型调用与工具执行；RunnerFactory 可注入（测试用 fake）。
type RuntimeDeps struct {
	Store                *model.Store
	Catalog              *Catalog
	ModelHandler         http.Handler
	ToolHandler          http.Handler
	SessionService       *SessionService
	Broker               *Broker
	Sanitizer            *Sanitizer
	Clock                func() time.Time
	NewID                func() string
	Version              string
	InstanceID           string
	RunTimeout           time.Duration
	LeaseRenewInterval   time.Duration
	CancelPollInterval   time.Duration
	ApprovalPollInterval time.Duration
	ReviewerTimeout      time.Duration
	RunnerFactory        RunnerFactory
}

// Runtime 是装配完成的一组助手组件，供 HTTP 层/cmd 使用。
type Runtime struct {
	Store          *model.Store
	Catalog        *Catalog
	Sanitizer      *Sanitizer
	SessionService *SessionService
	Broker         *Broker
	Executor       *Executor
	Approvals      *ApprovalService
	Gate           *GatePlugin
	RunnerFactory  RunnerFactory
	Service        *Service
}

// NewRuntime 按正确顺序装配 Executor/ApprovalService/Gate/ReviewerFactory/RunnerFactory/Service，
// 解除 Executor ↔ ApprovalService 的构造环并注入 TranscriptProvider、StateReader、风险阈值与
// 审批超时读取闭包。Store/Catalog/ModelHandler/ToolHandler 必需。
func NewRuntime(d RuntimeDeps) (*Runtime, error) {
	if d.Store == nil || d.Catalog == nil || d.ModelHandler == nil || d.ToolHandler == nil {
		return nil, errors.New("assistant runtime is not configured")
	}
	sanitizer := d.Sanitizer
	if sanitizer == nil {
		sanitizer = NewSanitizer()
	}
	clock := d.Clock
	if clock == nil {
		clock = time.Now
	}
	newID := d.NewID
	if newID == nil {
		newID = randomIdentifier
	}
	versionStr := strings.TrimSpace(d.Version)
	if versionStr == "" {
		versionStr = version.Version
	}
	sessionService := d.SessionService
	if sessionService == nil {
		sessionService = NewSessionService(d.Store)
	}
	broker := d.Broker
	if broker == nil {
		broker = NewBroker(d.Store)
	}
	stateReader := &executorStateReader{catalog: d.Catalog, sanitizer: sanitizer}
	transcriptProvider := func(ctx context.Context) []ReviewTranscriptEntry {
		info, ok := RunInfoFrom(ctx)
		if !ok || info.AdminID == 0 || strings.TrimSpace(info.SessionID) == "" {
			return nil
		}
		messages, _, err := sessionService.History(ctx, info.AdminID, info.SessionID)
		if err != nil {
			return nil
		}
		entries := make([]ReviewTranscriptEntry, 0, assistantTranscriptMaxEntries)
		for i := len(messages) - 1; i >= 0 && len(entries) < assistantTranscriptMaxEntries; i-- {
			msg := messages[i]
			role := strings.ToLower(strings.TrimSpace(msg.Role))
			if role != "user" && role != "assistant" {
				continue
			}
			content := strings.TrimSpace(msg.Content)
			if content == "" {
				continue
			}
			entries = append(entries, ReviewTranscriptEntry{Role: role, Content: content})
		}
		for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
			entries[i], entries[j] = entries[j], entries[i]
		}
		return entries
	}
	riskThreshold := func() int {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cfg, err := d.Store.GetAssistantConfig(ctx)
		if err != nil || cfg.RiskThreshold < 0 || cfg.RiskThreshold > assistantConfigMaxRiskThreshold {
			return 80
		}
		return cfg.RiskThreshold
	}
	approvalTimeout := func() time.Duration {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cfg, err := d.Store.GetAssistantConfig(ctx)
		if err != nil {
			return model.AssistantApprovalDefaultTimeout
		}
		seconds := cfg.ApprovalTimeoutSeconds
		if seconds < assistantConfigMinTimeoutSeconds || seconds > assistantConfigMaxTimeoutSeconds {
			return model.AssistantApprovalDefaultTimeout
		}
		return time.Duration(seconds) * time.Second
	}
	reviewerFactory := NewGuardianReviewerFactory(ReviewerFactoryDeps{
		Store:        d.Store,
		ModelHandler: d.ModelHandler,
		NewID:        newID,
	})
	approvals := NewApprovalService(ApprovalDeps{
		Store:              d.Store,
		Catalog:            d.Catalog,
		Sanitizer:          sanitizer,
		Events:             broker,
		StateReader:        stateReader,
		ReviewerFactory:    reviewerFactory,
		RiskThreshold:      riskThreshold,
		ApprovalTimeout:    approvalTimeout,
		Clock:              clock,
		PollInterval:       d.ApprovalPollInterval,
		ReviewerTimeout:    d.ReviewerTimeout,
		TranscriptProvider: transcriptProvider,
	})
	executor := NewExecutor(ExecDeps{
		Mux:       d.ToolHandler,
		Store:     d.Store,
		Sanitizer: sanitizer,
		Events:    broker,
		Approvals: approvals,
		Clock:     clock,
		Catalog:   d.Catalog,
	})
	approvals.BindExecutor(executor)
	stateReader.executor = executor
	gate := NewGatePlugin(GateDeps{Catalog: d.Catalog, Approvals: approvals, Executor: executor, Sanitizer: sanitizer})
	runnerFactory := d.RunnerFactory
	if runnerFactory == nil {
		runnerFactory = NewRunnerFactory(RunnerFactoryDeps{
			Catalog:        d.Catalog,
			Executor:       executor,
			SessionService: sessionService,
			Gate:           gate,
			ModelHandler:   d.ModelHandler,
		})
	}
	service := NewService(ServiceDeps{
		Store:              d.Store,
		Catalog:            d.Catalog,
		SessionService:     sessionService,
		Broker:             broker,
		Executor:           executor,
		ApprovalService:    approvals,
		Gate:               gate,
		RunnerFactory:      runnerFactory,
		Handler:            d.ModelHandler,
		Sanitizer:          sanitizer,
		Clock:              clock,
		NewID:              newID,
		Version:            versionStr,
		InstanceID:         d.InstanceID,
		RunTimeout:         d.RunTimeout,
		LeaseRenewInterval: d.LeaseRenewInterval,
		CancelPollInterval: d.CancelPollInterval,
	})
	return &Runtime{
		Store:          d.Store,
		Catalog:        d.Catalog,
		Sanitizer:      sanitizer,
		SessionService: sessionService,
		Broker:         broker,
		Executor:       executor,
		Approvals:      approvals,
		Gate:           gate,
		RunnerFactory:  runnerFactory,
		Service:        service,
	}, nil
}
