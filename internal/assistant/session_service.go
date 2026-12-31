//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

// 管理助手的 GORM 会话服务：实现框架 session.Service，按管理员归属隔离会话与事件。
//
// 关键语义：
//   - AppName 固定为 AssistantAppName；框架 key.UserID 是管理员 id 的十进制文本；
//     所有读写先校验会话行 admin_user_id 与 key.UserID 一致，越权与不存在统一返回
//     model.ErrAssistantNotFound（GetSession 例外：返回 (nil, nil)）。
//   - 会话状态以脱敏后的 JSON 对象落库：键为状态名，值为脱敏后的原始状态文本（保留
//     合法 JSON 结构；非 JSON 文本按文本脱敏）。读回时还原为框架 StateMap。
//   - AppendEvent 先调用框架 UpdateUserSession 更新传入会话，再只持久化完整有效事件
//     （Response != nil && !IsPartial && IsValidContent），事件/状态均在落库前经脱敏器处理。
//   - Summary 方法与 app/user 状态按最小语义实现：不持久化、不访问存储、返回空。

package assistant

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/event"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/session"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
)

// AssistantAppName 是管理助手在框架 session.Service 中使用的固定 appName。
const AssistantAppName = "aigate-assistant"

// 会话 ID 长度上限（与 assistant_sessions.id varchar(64) 一致）。
const assistantSessionIDMaxLen = 64

// SessionService 是管理助手的会话服务，数据全部落在 assistant_sessions /
// assistant_session_events 表；一个进程装配一个实例并共享给框架运行器。
type SessionService struct {
	Store *model.Store
}

var _ session.Service = (*SessionService)(nil)

// NewSessionService 构造会话服务。
func NewSessionService(store *model.Store) *SessionService {
	return &SessionService{Store: store}
}

// CreateSession 创建会话：SessionID 为空时生成 128-bit 随机 hex ID；初始 state 经脱敏后持久化。
func (s *SessionService) CreateSession(ctx context.Context, key session.Key, state session.StateMap, opts ...session.Option) (*session.Session, error) {
	if err := key.CheckUserKey(); err != nil {
		return nil, err
	}
	if err := checkAssistantAppName(key.AppName); err != nil {
		return nil, err
	}
	adminID, err := parseAssistantUserID(key.UserID)
	if err != nil {
		return nil, err
	}
	if key.SessionID == "" {
		id, err := newAssistantSessionID()
		if err != nil {
			return nil, err
		}
		key.SessionID = id
	}
	if len(key.SessionID) > assistantSessionIDMaxLen {
		return nil, fmt.Errorf("assistant session id is too long")
	}
	encodedState, _, err := encodeAssistantSessionState(NewSanitizer(), state)
	if err != nil {
		return nil, err
	}
	row, err := s.Store.CreateAssistantSession(ctx, adminID, "", model.AssistantModeManual, key.SessionID)
	if err != nil {
		return nil, err
	}
	if len(state) > 0 {
		if err := s.Store.UpdateAssistantSessionState(ctx, adminID, row.ID, encodedState); err != nil {
			return nil, err
		}
		row, err = s.Store.GetAssistantSession(ctx, adminID, row.ID)
		if err != nil {
			return nil, err
		}
	}
	return s.buildSession(ctx, adminID, row, false)
}

// GetSession 读取会话并恢复状态与事件；不存在或不属于 key.UserID 的管理员时返回 (nil, nil)。
func (s *SessionService) GetSession(ctx context.Context, key session.Key, opts ...session.Option) (*session.Session, error) {
	if err := key.CheckSessionKey(); err != nil {
		return nil, err
	}
	if err := checkAssistantAppName(key.AppName); err != nil {
		return nil, err
	}
	adminID, err := parseAssistantUserID(key.UserID)
	if err != nil {
		return nil, err
	}
	opt := collectSessionOptions(opts)
	if err := session.ValidateGetSessionOptions(opt, false); err != nil {
		return nil, err
	}
	row, err := s.Store.GetAssistantSession(ctx, adminID, key.SessionID)
	if errors.Is(err, model.ErrAssistantNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sess, err := s.buildSession(ctx, adminID, row, true)
	if err != nil {
		return nil, err
	}
	sess.ApplyEventFiltering(session.WithEventNum(opt.EventNum), session.WithEventTime(opt.EventTime))
	return sess, nil
}

// ListSessions 按 userKey 列出当前管理员会话（updated_at 倒序）；未指定分页时最多返回 500 条。
// WithListSessionOnlyMeta 时不加载事件，其余选项按框架语义过滤事件。
func (s *SessionService) ListSessions(ctx context.Context, userKey session.UserKey, opts ...session.Option) ([]*session.Session, error) {
	if err := userKey.CheckUserKey(); err != nil {
		return nil, err
	}
	if err := checkAssistantAppName(userKey.AppName); err != nil {
		return nil, err
	}
	adminID, err := parseAssistantUserID(userKey.UserID)
	if err != nil {
		return nil, err
	}
	opt := collectSessionOptions(opts)
	if err := session.ValidateListSessionsOptions(opt); err != nil {
		return nil, err
	}
	limit, offset := 500, 0
	if opt.ListSessionPage != nil {
		limit, offset = opt.ListSessionPage.Limit, opt.ListSessionPage.Offset
	}
	rows, err := s.Store.ListAssistantSessions(ctx, adminID, limit, offset)
	if err != nil {
		return nil, err
	}
	sessions := make([]*session.Session, 0, len(rows))
	for i := range rows {
		sess, err := s.buildSession(ctx, adminID, &rows[i], !opt.ListSessionOnlyMeta)
		if err != nil {
			return nil, err
		}
		if !opt.ListSessionOnlyMeta {
			sess.ApplyEventFiltering(opts...)
		}
		sessions = append(sessions, sess)
	}
	return sessions, nil
}

// DeleteSession 软删当前管理员会话（同时中止活跃运行、终止审批）；不存在/越权返回
// model.ErrAssistantNotFound。
func (s *SessionService) DeleteSession(ctx context.Context, key session.Key, opts ...session.Option) error {
	if err := key.CheckSessionKey(); err != nil {
		return err
	}
	if err := checkAssistantAppName(key.AppName); err != nil {
		return err
	}
	adminID, err := parseAssistantUserID(key.UserID)
	if err != nil {
		return err
	}
	return s.Store.DeleteAssistantSession(ctx, adminID, key.SessionID)
}

// UpdateAppState 最小语义：不持久化 app 状态，仅校验固定 appName。
func (s *SessionService) UpdateAppState(ctx context.Context, appName string, state session.StateMap) error {
	return checkAssistantAppName(appName)
}

// DeleteAppState 最小语义：不持久化 app 状态，仅校验固定 appName。
func (s *SessionService) DeleteAppState(ctx context.Context, appName string, key string) error {
	return checkAssistantAppName(appName)
}

// ListAppStates 最小语义：不持久化 app 状态，返回空非 nil 状态。
func (s *SessionService) ListAppStates(ctx context.Context, appName string) (session.StateMap, error) {
	if err := checkAssistantAppName(appName); err != nil {
		return nil, err
	}
	return make(session.StateMap), nil
}

// UpdateUserState 最小语义：不持久化 user 状态；拒绝 app:/temp: 前缀（与框架内存实现一致）。
func (s *SessionService) UpdateUserState(ctx context.Context, userKey session.UserKey, state session.StateMap) error {
	if _, err := validateAssistantUserKey(userKey); err != nil {
		return err
	}
	for key := range state {
		if strings.HasPrefix(key, session.StateAppPrefix) || strings.HasPrefix(key, session.StateTempPrefix) {
			return fmt.Errorf("update assistant user state: %s is not allowed", key)
		}
	}
	return nil
}

// DeleteUserState 最小语义：不持久化 user 状态。
func (s *SessionService) DeleteUserState(ctx context.Context, userKey session.UserKey, key string) error {
	_, err := validateAssistantUserKey(userKey)
	return err
}

// ListUserStates 最小语义：不持久化 user 状态，返回空非 nil 状态。
func (s *SessionService) ListUserStates(ctx context.Context, userKey session.UserKey) (session.StateMap, error) {
	if _, err := validateAssistantUserKey(userKey); err != nil {
		return nil, err
	}
	return make(session.StateMap), nil
}

// UpdateSessionState 直接更新会话级状态（不允许 app:/user: 前缀），脱敏后持久化；
// 会话不存在/越权返回 model.ErrAssistantNotFound。
func (s *SessionService) UpdateSessionState(ctx context.Context, key session.Key, state session.StateMap) error {
	if err := key.CheckSessionKey(); err != nil {
		return err
	}
	if err := checkAssistantAppName(key.AppName); err != nil {
		return err
	}
	adminID, err := parseAssistantUserID(key.UserID)
	if err != nil {
		return err
	}
	for stateKey := range state {
		if strings.HasPrefix(stateKey, session.StateAppPrefix) {
			return fmt.Errorf("update assistant session state: %s is not allowed, use UpdateAppState instead", stateKey)
		}
		if strings.HasPrefix(stateKey, session.StateUserPrefix) {
			return fmt.Errorf("update assistant session state: %s is not allowed, use UpdateUserState instead", stateKey)
		}
	}
	row, err := s.Store.GetAssistantSession(ctx, adminID, key.SessionID)
	if err != nil {
		return err
	}
	current, err := decodeAssistantSessionState([]byte(row.State))
	if err != nil {
		return err
	}
	for stateKey, value := range state {
		if value == nil {
			current[stateKey] = nil
			continue
		}
		current[stateKey] = append([]byte(nil), value...)
	}
	encoded, _, err := encodeAssistantSessionState(NewSanitizer(), current)
	if err != nil {
		return err
	}
	return s.Store.UpdateAssistantSessionState(ctx, adminID, key.SessionID, encoded)
}

// AppendEvent 先更新传入会话（框架 UpdateUserSession），再脱敏并持久化完整有效事件，
// 同时持久化会话状态（含事件 StateDelta）。部分/无效事件只反映到会话状态，不入事件表。
func (s *SessionService) AppendEvent(ctx context.Context, sess *session.Session, evt *event.Event, opts ...session.Option) error {
	if sess == nil {
		return session.ErrNilSession
	}
	if evt == nil {
		return fmt.Errorf("append assistant session event: event is nil")
	}
	key := session.Key{AppName: sess.AppName, UserID: sess.UserID, SessionID: sess.ID}
	if err := key.CheckSessionKey(); err != nil {
		return err
	}
	if err := checkAssistantAppName(key.AppName); err != nil {
		return err
	}
	adminID, err := parseAssistantUserID(key.UserID)
	if err != nil {
		return err
	}
	if _, err := s.Store.GetAssistantSession(ctx, adminID, key.SessionID); err != nil {
		return err
	}
	sess.UpdateUserSession(evt, opts...)
	sanitizer := NewSanitizer()
	if evt.Response != nil && !evt.IsPartial && evt.IsValidContent() {
		raw, err := sanitizeAssistantSessionEvent(sanitizer, evt)
		if err != nil {
			return err
		}
		if err := s.Store.AppendAssistantSessionEvent(ctx, key.SessionID, raw); err != nil {
			return err
		}
	}
	encodedState, _, err := encodeAssistantSessionState(sanitizer, sess.SnapshotState())
	if err != nil {
		return err
	}
	return s.Store.UpdateAssistantSessionState(ctx, adminID, key.SessionID, encodedState)
}

// CreateSessionSummary 最小语义：不生成/持久化摘要（no-op，但校验会话参数）。
func (s *SessionService) CreateSessionSummary(ctx context.Context, sess *session.Session, filterKey string, force bool) error {
	if sess == nil {
		return session.ErrNilSession
	}
	key := session.Key{AppName: sess.AppName, UserID: sess.UserID, SessionID: sess.ID}
	if err := key.CheckSessionKey(); err != nil {
		return fmt.Errorf("check session key failed: %w", err)
	}
	if err := checkAssistantAppName(key.AppName); err != nil {
		return err
	}
	_, err := parseAssistantUserID(key.UserID)
	return err
}

// EnqueueSummaryJob 最小语义：不排队摘要任务（no-op，但校验会话参数）。
func (s *SessionService) EnqueueSummaryJob(ctx context.Context, sess *session.Session, filterKey string, force bool) error {
	if sess == nil {
		return session.ErrNilSession
	}
	key := session.Key{AppName: sess.AppName, UserID: sess.UserID, SessionID: sess.ID}
	if err := key.CheckSessionKey(); err != nil {
		return fmt.Errorf("check session key failed: %w", err)
	}
	if err := checkAssistantAppName(key.AppName); err != nil {
		return err
	}
	_, err := parseAssistantUserID(key.UserID)
	return err
}

// GetSessionSummaryText 最小语义：不存储摘要，恒返回 ("", false)。
func (s *SessionService) GetSessionSummaryText(ctx context.Context, sess *session.Session, opts ...session.SummaryOption) (string, bool) {
	return "", false
}

// Close 释放资源；当前实现没有后台 goroutine 或额外连接，仅返回 nil（幂等）。
func (s *SessionService) Close() error {
	return nil
}

// HistoryMessage 是历史投影中的一条 UI 消息。
type HistoryMessage struct {
	Role      string            `json:"role"`
	Content   string            `json:"content,omitempty"`
	ToolCalls []HistoryToolCall `json:"tool_calls,omitempty"`
}

// HistoryToolCall 是历史投影中的一次工具调用：Arguments/Result 为合法 JSON 值（无法解析的
// 文本会编码为 JSON 字符串）；Status 为 requested（尚无结果）或 completed（已收到工具结果）。
type HistoryToolCall struct {
	ToolCallID string          `json:"tool_call_id"`
	ToolName   string          `json:"tool_name,omitempty"`
	Operation  string          `json:"operation,omitempty"`
	Arguments  json.RawMessage `json:"arguments,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Status     string          `json:"status"`
}

// ApprovalView 是历史投影对外暴露的审批视图：只含界面/状态机需要的字段，
// 绝不包含 arguments_enc 密文与 args_sha256 等内部校验字段。
type ApprovalView struct {
	ID           string     `json:"id"`
	SessionID    string     `json:"session_id"`
	RunID        string     `json:"run_id"`
	ToolCallID   string     `json:"tool_call_id"`
	ToolName     string     `json:"tool_name"`
	Operation    string     `json:"operation"`
	Status       string     `json:"status"`
	ModeSnapshot string     `json:"mode_snapshot"`
	RiskScore    int        `json:"risk_score"`
	RiskLevel    string     `json:"risk_level"`
	Reason       string     `json:"reason"`
	DecidedBy    string     `json:"decided_by"`
	HTTPStatus   int        `json:"http_status"`
	CreatedAt    time.Time  `json:"created_at"`
	DecidedAt    *time.Time `json:"decided_at,omitempty"`
	ExecutedAt   *time.Time `json:"executed_at,omitempty"`
	ExpiresAt    time.Time  `json:"expires_at"`
}

// History 从持久化会话事件投影 UI 历史消息，并返回该会话的审批列表（按 owner 校验）。
// 只投影 user/assistant/tool 消息；system 消息与 runner.completion 事件被忽略；
// tool 结果回填到最近一次同 tool_call_id 的调用上，孤立结果成为 role=tool 消息。
func (s *SessionService) History(ctx context.Context, adminID uint, sessionID string) ([]HistoryMessage, []ApprovalView, error) {
	if _, err := s.Store.GetAssistantSession(ctx, adminID, sessionID); err != nil {
		return nil, nil, err
	}
	rows, err := s.Store.ListAssistantSessionEvents(ctx, adminID, sessionID, 0)
	if err != nil {
		return nil, nil, err
	}
	messages, err := assistantHistoryMessages(rows, false)
	if err != nil {
		return nil, nil, err
	}
	approvals, err := s.Store.ListAssistantSessionApprovals(ctx, adminID, sessionID)
	if err != nil {
		return nil, nil, err
	}
	views := make([]ApprovalView, 0, len(approvals))
	for _, approval := range approvals {
		views = append(views, approvalViewOf(approval))
	}
	return messages, views, nil
}

// assistantHistoryMessages 从持久化会话事件解析 UI 历史消息（user/assistant/tool 投影）。
// lenient=true 时跳过损坏事件（仅记录会话/事件元数据，不输出载荷），供列表预览降级使用；
// 历史接口仍保持严格解析。
func assistantHistoryMessages(rows []model.AssistantSessionEvent, lenient bool) ([]HistoryMessage, error) {
	messages := make([]HistoryMessage, 0)
	for _, row := range rows {
		var evt event.Event
		if err := json.Unmarshal([]byte(row.Event), &evt); err != nil {
			if lenient {
				logger.Warn("skip corrupt assistant session event for preview",
					"session_id", row.SessionID, "event_id", row.ID)
				continue
			}
			return nil, fmt.Errorf("decode assistant session event %d: %w", row.ID, err)
		}
		if evt.Response == nil {
			continue
		}
		if evt.Response.Object == "runner.completion" {
			continue
		}
		for _, choice := range evt.Response.Choices {
			msg := choice.Message
			if msg.Role == "" && msg.Content == "" && msg.ToolID == "" && len(msg.ToolCalls) == 0 {
				msg = choice.Delta
			}
			switch string(msg.Role) {
			case "user":
				if msg.Content == "" {
					continue
				}
				messages = append(messages, HistoryMessage{Role: "user", Content: msg.Content})
			case "assistant":
				toolCalls := make([]HistoryToolCall, 0, len(msg.ToolCalls))
				for _, tc := range msg.ToolCalls {
					args := historyRawValue(tc.Function.Arguments)
					toolCalls = append(toolCalls, HistoryToolCall{
						ToolCallID: tc.ID,
						ToolName:   tc.Function.Name,
						Operation:  historyOperation(args),
						Arguments:  args,
						Status:     "requested",
					})
				}
				if msg.Content == "" && len(toolCalls) == 0 {
					continue
				}
				messages = append(messages, HistoryMessage{
					Role:      "assistant",
					Content:   msg.Content,
					ToolCalls: toolCalls,
				})
			case "tool":
				result := historyRawValue([]byte(msg.Content))
				if !attachHistoryToolResult(messages, msg.ToolID, result) && msg.Content != "" {
					messages = append(messages, HistoryMessage{Role: "tool", Content: msg.Content})
				}
			}
		}
	}
	return messages, nil
}

// LastMessagePreview 返回会话最近一条 user/assistant 消息的脱敏预览（≤80 rune），
// 只回看最近 assistantPreviewLookback 条事件；供会话列表摘要使用。
func (s *SessionService) LastMessagePreview(ctx context.Context, adminID uint, sessionID string) (string, error) {
	rows, err := s.Store.ListAssistantSessionEvents(ctx, adminID, sessionID, assistantPreviewLookback)
	if err != nil {
		return "", err
	}
	messages, err := assistantHistoryMessages(rows, true)
	if err != nil {
		return "", err
	}
	return assistantLastMessagePreview(messages), nil
}

// LastMessagePreviews 批量返回多个会话的脱敏预览（≤80 rune）；单次查询取回每个会话最近
// assistantPreviewLookback 条事件，损坏事件逐个跳过，不影响其他会话。
func (s *SessionService) LastMessagePreviews(ctx context.Context, adminID uint, sessionIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(sessionIDs))
	if len(sessionIDs) == 0 {
		return out, nil
	}
	rowsBySession, err := s.Store.ListRecentAssistantSessionEventsBySession(ctx, adminID, sessionIDs, assistantPreviewLookback)
	if err != nil {
		return nil, err
	}
	for sessionID, rows := range rowsBySession {
		messages, err := assistantHistoryMessages(rows, true)
		if err != nil {
			return nil, err
		}
		out[sessionID] = assistantLastMessagePreview(messages)
	}
	return out, nil
}

// assistantPreviewLookback 是摘要回看的事件条数上限（最近消息通常在最后几条事件内）。
const assistantPreviewLookback = 50

// assistantPreviewMaxRunes 是会话列表最后消息预览的最大 rune 数。
const assistantPreviewMaxRunes = 80

// assistantLastMessagePreview 从历史消息中取最近一条 user/assistant 的非空 content，
// 经脱敏器清洗、折叠空白并截断到 ≤80 rune。
func assistantLastMessagePreview(messages []HistoryMessage) string {
	sanitizer := NewSanitizer()
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message.Role != "user" && message.Role != "assistant" {
			continue
		}
		content := strings.TrimSpace(message.Content)
		if content == "" {
			continue
		}
		text := strings.Join(strings.Fields(sanitizer.SanitizeText(content)), " ")
		return truncateRunes(text, assistantPreviewMaxRunes)
	}
	return ""
}

// approvalViewOf 把存储层审批记录投影为不含密文的 ApprovalView。
func approvalViewOf(a model.AssistantApproval) ApprovalView {
	view := ApprovalView{
		ID:           a.ID,
		SessionID:    a.SessionID,
		RunID:        a.RunID,
		ToolCallID:   a.ToolCallID,
		ToolName:     a.ToolName,
		Operation:    a.Operation,
		Status:       a.Status,
		ModeSnapshot: a.ModeSnapshot,
		RiskScore:    a.RiskScore,
		RiskLevel:    a.RiskLevel,
		Reason:       a.Reason,
		DecidedBy:    a.DecidedBy,
		HTTPStatus:   a.HTTPStatus,
		CreatedAt:    a.CreatedAt,
		ExpiresAt:    a.ExpiresAt,
	}
	if a.DecidedAt != nil {
		decidedAt := *a.DecidedAt
		view.DecidedAt = &decidedAt
	}
	if a.ExecutedAt != nil {
		executedAt := *a.ExecutedAt
		view.ExecutedAt = &executedAt
	}
	return view
}

// buildSession 从会话行与事件表重建框架会话（Hash/状态/时间戳由框架构造器计算）。
func (s *SessionService) buildSession(ctx context.Context, adminID uint, row *model.AssistantSession, includeEvents bool) (*session.Session, error) {
	state, err := decodeAssistantSessionState([]byte(row.State))
	if err != nil {
		return nil, err
	}
	events := make([]event.Event, 0)
	if includeEvents {
		rows, err := s.Store.ListAssistantSessionEvents(ctx, adminID, row.ID, 0)
		if err != nil {
			return nil, err
		}
		events = make([]event.Event, 0, len(rows))
		for _, erow := range rows {
			var evt event.Event
			if err := json.Unmarshal([]byte(erow.Event), &evt); err != nil {
				return nil, fmt.Errorf("decode assistant session event %d: %w", erow.ID, err)
			}
			events = append(events, evt)
		}
	}
	return session.NewSession(
		AssistantAppName,
		strconv.FormatUint(uint64(row.AdminUserID), 10),
		row.ID,
		session.WithSessionState(state),
		session.WithSessionEvents(events),
		session.WithSessionCreatedAt(row.CreatedAt),
		session.WithSessionUpdatedAt(row.UpdatedAt),
	), nil
}

// sanitizeAssistantSessionEvent 生成可持久化的脱敏事件 JSON：
//   - 工具调用参数（Message/Delta 的 ToolCalls）先按 JSON 递归脱敏（非法 JSON 按文本脱敏）；
//   - StateDelta 单独按字节值脱敏后以 base64 重新拼回，避免整体脱敏把敏感键的
//     base64 值替换成非 base64 文本导致后续 json.Unmarshal 失败；
//   - 其余事件字段整体经脱敏器处理。
func sanitizeAssistantSessionEvent(sanitizer *Sanitizer, evt *event.Event) ([]byte, error) {
	stored := *evt
	if evt.Response != nil {
		resp := evt.Response.Clone()
		for i := range resp.Choices {
			if len(resp.Choices[i].Message.ToolCalls) > 0 {
				resp.Choices[i].Message.ToolCalls = sanitizeAssistantToolCalls(sanitizer, resp.Choices[i].Message.ToolCalls)
			}
			if len(resp.Choices[i].Delta.ToolCalls) > 0 {
				resp.Choices[i].Delta.ToolCalls = sanitizeAssistantToolCalls(sanitizer, resp.Choices[i].Delta.ToolCalls)
			}
		}
		stored.Response = resp
	}
	sanitizedDelta := make(map[string][]byte, len(evt.StateDelta))
	for key, value := range evt.StateDelta {
		if value == nil {
			sanitizedDelta[key] = nil
			continue
		}
		sanitizedDelta[key] = []byte(sanitizeAssistantStateEntry(sanitizer, key, value))
	}
	// 整体脱敏时排除 stateDelta：其值在 Event JSON 中是 base64 字符串，按敏感键替换后
	// 不再是合法 base64，会导致反序列化 StateDelta 永久失败。稍后按字节重新拼回。
	stored.StateDelta = nil
	raw, err := json.Marshal(&stored)
	if err != nil {
		return nil, fmt.Errorf("marshal assistant session event: %w", err)
	}
	clean, err := sanitizer.SanitizeJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("sanitize assistant session event: %w", err)
	}
	if len(evt.StateDelta) == 0 {
		return clean, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(clean, &fields); err != nil {
		return nil, fmt.Errorf("decode sanitized assistant session event: %w", err)
	}
	encodedDelta := make(map[string]*string, len(sanitizedDelta))
	for key, value := range sanitizedDelta {
		if value == nil {
			encodedDelta[key] = nil
			continue
		}
		encoded := base64.StdEncoding.EncodeToString(value)
		encodedDelta[key] = &encoded
	}
	rawDelta, err := json.Marshal(encodedDelta)
	if err != nil {
		return nil, fmt.Errorf("marshal assistant session event stateDelta: %w", err)
	}
	fields["stateDelta"] = rawDelta
	out, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("marshal sanitized assistant session event: %w", err)
	}
	return out, nil
}

// sanitizeAssistantToolCalls 深拷贝工具调用并脱敏 Function.Arguments：
// 合法 JSON 经脱敏器递归处理并保持 JSON；非法 JSON 按文本脱敏。
func sanitizeAssistantToolCalls(sanitizer *Sanitizer, calls []trpcmodel.ToolCall) []trpcmodel.ToolCall {
	out := make([]trpcmodel.ToolCall, len(calls))
	for i, call := range calls {
		out[i] = call
		args := call.Function.Arguments
		if len(args) == 0 {
			continue
		}
		if clean, err := sanitizer.SanitizeJSON(args); err == nil {
			out[i].Function.Arguments = clean
			continue
		}
		out[i].Function.Arguments = []byte(sanitizer.SanitizeText(string(args)))
	}
	return out
}

// encodeAssistantSessionState 把状态编码为脱敏后的 JSON 对象（键 -> 状态文本），并返回
// 对应的脱敏 StateMap。合法 JSON 值保留 JSON 文本，其余按文本脱敏；敏感键整体替换。
func encodeAssistantSessionState(sanitizer *Sanitizer, state session.StateMap) ([]byte, session.StateMap, error) {
	encoded := make(map[string]*string, len(state))
	clean := make(session.StateMap, len(state))
	for key, value := range state {
		if value == nil {
			encoded[key] = nil
			clean[key] = nil
			continue
		}
		sanitized := sanitizeAssistantStateEntry(sanitizer, key, value)
		encoded[key] = &sanitized
		clean[key] = []byte(sanitized)
	}
	raw, err := json.Marshal(encoded)
	if err != nil {
		return nil, nil, fmt.Errorf("encode assistant session state: %w", err)
	}
	return raw, clean, nil
}

// decodeAssistantSessionState 还原状态 JSON；空对象/空字节返回空非 nil 状态。
func decodeAssistantSessionState(raw []byte) (session.StateMap, error) {
	state := make(session.StateMap)
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "{}" {
		return state, nil
	}
	var encoded map[string]*string
	if err := json.Unmarshal(raw, &encoded); err != nil {
		return nil, fmt.Errorf("decode assistant session state: %w", err)
	}
	for key, value := range encoded {
		if value == nil {
			state[key] = nil
			continue
		}
		state[key] = []byte(*value)
	}
	return state, nil
}

// sanitizeAssistantStateEntry 脱敏单个状态/事件状态值：敏感键整体替换；合法 JSON 经
// 脱敏器递归处理并保持 JSON 文本；其他文本按文本策略脱敏。
func sanitizeAssistantStateEntry(sanitizer *Sanitizer, key string, raw []byte) string {
	if assistantStateKeyIsSecret(key) {
		return sanitizeMarker
	}
	if clean, err := sanitizer.SanitizeJSON(raw); err == nil {
		return string(clean)
	}
	return sanitizer.SanitizeText(string(raw))
}

// assistantStateKeyIsSecret 去掉框架状态作用域前缀（temp:/app:/user:）后按脱敏器字段规则
// 判断敏感键，避免 temp:password 之类前缀键绕过敏感键脱敏。
func assistantStateKeyIsSecret(key string) bool {
	trimmed := key
	for {
		before := trimmed
		trimmed = strings.TrimPrefix(trimmed, session.StateTempPrefix)
		trimmed = strings.TrimPrefix(trimmed, session.StateAppPrefix)
		trimmed = strings.TrimPrefix(trimmed, session.StateUserPrefix)
		if trimmed == before {
			break
		}
	}
	return IsSecretField(trimmed)
}

// checkAssistantAppName 校验框架 appName 必须为空错误或固定的 AssistantAppName。
func checkAssistantAppName(appName string) error {
	if appName == "" {
		return session.ErrAppNameRequired
	}
	if appName != AssistantAppName {
		return fmt.Errorf("unsupported assistant app name %q", appName)
	}
	return nil
}

// parseAssistantUserID 把框架 UserID（管理员 id 十进制文本）解析为管理员 id。
func parseAssistantUserID(userID string) (uint, error) {
	id, err := strconv.ParseUint(userID, 10, strconv.IntSize)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("invalid assistant user id %q", userID)
	}
	return uint(id), nil
}

// validateAssistantUserKey 校验 userKey 并返回管理员 id。
func validateAssistantUserKey(userKey session.UserKey) (uint, error) {
	if err := userKey.CheckUserKey(); err != nil {
		return 0, err
	}
	if err := checkAssistantAppName(userKey.AppName); err != nil {
		return 0, err
	}
	return parseAssistantUserID(userKey.UserID)
}

// collectSessionOptions 折叠框架会话选项。
func collectSessionOptions(opts []session.Option) *session.Options {
	out := &session.Options{}
	for _, opt := range opts {
		if opt != nil {
			opt(out)
		}
	}
	return out
}

// newAssistantSessionID 生成 128-bit 随机 hex 会话 ID。
func newAssistantSessionID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate assistant session id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// historyRawValue 把原始字节转为合法 JSON 值：合法 JSON 原样复制，否则编码为 JSON 字符串。
func historyRawValue(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	if json.Valid(raw) {
		out := make(json.RawMessage, len(raw))
		copy(out, raw)
		return out
	}
	out, err := json.Marshal(string(raw))
	if err != nil {
		return nil
	}
	return out
}

// historyOperation 从工具调用参数中提取 operation 字段（非对象/无该字段返回空）。
func historyOperation(args json.RawMessage) string {
	if len(args) == 0 {
		return ""
	}
	var parsed struct {
		Operation string `json:"operation"`
	}
	if err := json.Unmarshal(args, &parsed); err != nil {
		return ""
	}
	return parsed.Operation
}

// attachHistoryToolResult 把工具结果回填到最近一次匹配的 tool call；找不到返回 false。
func attachHistoryToolResult(messages []HistoryMessage, toolCallID string, result json.RawMessage) bool {
	if toolCallID == "" {
		return false
	}
	for i := len(messages) - 1; i >= 0; i-- {
		for j := range messages[i].ToolCalls {
			if messages[i].ToolCalls[j].ToolCallID == toolCallID {
				messages[i].ToolCalls[j].Result = result
				messages[i].ToolCalls[j].Status = "completed"
				return true
			}
		}
	}
	return false
}
