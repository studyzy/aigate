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

// 管理助手的对外结构：配置/会话/运行/审批/事件 DTO 与入参结构。
// 所有响应只暴露脱敏后的安全字段：绝不序列化内部密钥明文/密文/哈希、
// 审批 arguments_enc / args_sha256 / admin_user_id 等内部校验列，也不回显审批密码。

package dto

import (
	"encoding/json"
	"time"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/model"
)

// AssistantInternalKeyDTO 是助手内部专用密钥的脱敏摘要（不含明文、密文与哈希）。
type AssistantInternalKeyDTO struct {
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

// AssistantConfigDTO 是 `GET/PUT /admin/assistant/config` 的响应：配置字段、模型有效性、
// 就绪原因、内部密钥摘要与乐观锁版本。
type AssistantConfigDTO struct {
	Enabled                     bool                    `json:"enabled"`
	Ready                       bool                    `json:"ready"`
	ReadyReason                 string                  `json:"ready_reason,omitempty"`
	ServiceModelID              uint                    `json:"service_model_id"`
	ServiceModelName            string                  `json:"service_model_name,omitempty"`
	ServiceModelValid           bool                    `json:"service_model_valid"`
	ServiceModelProblem         string                  `json:"service_model_problem,omitempty"`
	ReviewerServiceModelID      uint                    `json:"reviewer_service_model_id"`
	ReviewerServiceModelName    string                  `json:"reviewer_service_model_name,omitempty"`
	ReviewerServiceModelValid   bool                    `json:"reviewer_service_model_valid"`
	ReviewerServiceModelProblem string                  `json:"reviewer_service_model_problem,omitempty"`
	RiskThreshold               int                     `json:"risk_threshold"`
	ApprovalTimeoutSeconds      int                     `json:"approval_timeout_seconds"`
	InternalKey                 AssistantInternalKeyDTO `json:"internal_key"`
	UpdatedBy                   uint                    `json:"updated_by"`
	UpdatedByUsername           string                  `json:"updated_by_username,omitempty"`
	UpdatedAt                   time.Time               `json:"updated_at"`
	Version                     int                     `json:"version"`
}

// AssistantConfigInput 是 `PUT /admin/assistant/config` 的请求体。
type AssistantConfigInput struct {
	Enabled                bool `json:"enabled"`
	ServiceModelID         uint `json:"service_model_id"`
	ReviewerServiceModelID uint `json:"reviewer_service_model_id"`
	RiskThreshold          int  `json:"risk_threshold"`
	ApprovalTimeoutSeconds int  `json:"approval_timeout_seconds"`
	RebuildInternalKey     bool `json:"rebuild_internal_key"`
}

// AssistantSessionDTO 是会话列表/创建/更新/详情内嵌的会话对外表示。
// 不暴露 admin_user_id 与 state；active_run_id 仅在存在活跃运行时输出。
type AssistantSessionDTO struct {
	ID                   string    `json:"id"`
	Title                string    `json:"title"`
	Mode                 string    `json:"mode"`
	ActiveRunID          string    `json:"active_run_id,omitempty"`
	LastMessagePreview   string    `json:"last_message_preview"`
	PendingApprovalCount int       `json:"pending_approval_count"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// AssistantSessionListDTO 是 `GET /admin/assistant/sessions` 的分页响应。
type AssistantSessionListDTO struct {
	Sessions []AssistantSessionDTO `json:"sessions"`
	Total    int64                 `json:"total"`
	Page     int                   `json:"page"`
	PageSize int                   `json:"page_size"`
}

// AssistantRunDTO 是会话详情内嵌的活跃运行对外表示（不含租约/实例等内部调度字段）；
// last_event_seq 为活动 run 已持久化事件的最大序号（SSE 重连游标）。
type AssistantRunDTO struct {
	ID              string     `json:"id"`
	SessionID       string     `json:"session_id"`
	ModeSnapshot    string     `json:"mode_snapshot"`
	Status          string     `json:"status"`
	CancelRequested bool       `json:"cancel_requested"`
	ErrorCode       string     `json:"error_code,omitempty"`
	ErrorMessage    string     `json:"error_message,omitempty"`
	StartedAt       time.Time  `json:"started_at"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
	LastEventSeq    int64      `json:"last_event_seq"`
}

// AssistantSessionDetailDTO 是 `GET /admin/assistant/sessions/{id}` 的响应：
// 会话、消息历史投影、审批视图、审批卡片、活跃运行与有序消息时间线。
type AssistantSessionDetailDTO struct {
	Session   AssistantSessionDTO        `json:"session"`
	Messages  []assistant.HistoryMessage `json:"messages"`
	Approvals []assistant.ApprovalView   `json:"approvals"`
	Cards     []*assistant.ApprovalCard  `json:"cards"`
	ActiveRun *AssistantRunDTO           `json:"active_run,omitempty"`
	Timeline  []assistant.TimelineItem   `json:"timeline"`
}

// ApprovalDTO 是审批决策响应：仅含界面/状态机需要且已脱敏的字段，
// 不含 arguments_enc、args_sha256、admin_user_id 与任何审批密码。
type ApprovalDTO struct {
	ID           string     `json:"id"`
	SessionID    string     `json:"session_id"`
	RunID        string     `json:"run_id"`
	ToolCallID   string     `json:"tool_call_id"`
	ToolName     string     `json:"tool_name"`
	Operation    string     `json:"operation"`
	ModeSnapshot string     `json:"mode_snapshot"`
	Status       string     `json:"status"`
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

// StartRunDTO 是 `POST /admin/assistant/sessions/{id}/messages` 的 202 响应体。
type StartRunDTO struct {
	RunID string `json:"run_id"`
	Mode  string `json:"mode"`
}

// AssistantEventDTO 记录 SSE data 段的事件 JSON 形状（Task 11 的 SSE 直接写完整 Event JSON）。
type AssistantEventDTO struct {
	ID      int64           `json:"id"`
	RunID   string          `json:"run_id,omitempty"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// AssistantSessionCreateInput 是 `POST /admin/assistant/sessions` 的请求体。
type AssistantSessionCreateInput struct {
	Title string `json:"title"`
	Mode  string `json:"mode"`
}

// AssistantSessionUpdateInput 是 `PUT /admin/assistant/sessions/{id}` 的请求体；
// 指针字段区分「未传」与「空值」。
type AssistantSessionUpdateInput struct {
	Title *string `json:"title"`
	Mode  *string `json:"mode"`
}

// AssistantMessageInput 是 `POST /admin/assistant/sessions/{id}/messages` 的请求体。
type AssistantMessageInput struct {
	Content string `json:"content"`
}

// AssistantApprovalDecisionInput 是 `POST /admin/assistant/approvals/{id}/decision` 的请求体；
// Approve 必须显式提供（nil 视为缺失），Secrets 只用于批准时补齐秘密字段。
type AssistantApprovalDecisionInput struct {
	Approve *bool             `json:"approve"`
	Reason  string            `json:"reason"`
	Secrets map[string]string `json:"secrets"`
}

// NewAssistantConfigDTO 把服务层配置视图映射为对外 DTO。
func NewAssistantConfigDTO(view *assistant.ConfigView) AssistantConfigDTO {
	if view == nil {
		return AssistantConfigDTO{}
	}
	out := AssistantConfigDTO{
		Enabled:                     view.Enabled,
		Ready:                       view.Ready,
		ReadyReason:                 view.ReadyReason,
		ServiceModelID:              view.ServiceModelID,
		ServiceModelName:            view.ServiceModelName,
		ServiceModelValid:           view.ServiceModelValid,
		ServiceModelProblem:         view.ServiceModelProblem,
		ReviewerServiceModelID:      view.ReviewerServiceModelID,
		ReviewerServiceModelName:    view.ReviewerServiceModelName,
		ReviewerServiceModelValid:   view.ReviewerServiceModelValid,
		ReviewerServiceModelProblem: view.ReviewerServiceModelProblem,
		RiskThreshold:               view.RiskThreshold,
		ApprovalTimeoutSeconds:      view.ApprovalTimeoutSeconds,
		InternalKey: AssistantInternalKeyDTO{
			ID:            view.InternalKey.ID,
			Name:          view.InternalKey.Name,
			Prefix:        view.InternalKey.Prefix,
			OwnerID:       view.InternalKey.OwnerID,
			OwnerUsername: view.InternalKey.OwnerUsername,
			OwnerEnabled:  view.InternalKey.OwnerEnabled,
			Enabled:       view.InternalKey.Enabled,
			ExpiresAt:     utcTimePtr(view.InternalKey.ExpiresAt),
			Status:        view.InternalKey.Status,
			Ready:         view.InternalKey.Ready,
			ReadyReason:   view.InternalKey.ReadyReason,
		},
		UpdatedBy:         view.UpdatedBy,
		UpdatedByUsername: view.UpdatedByUsername,
		UpdatedAt:         view.UpdatedAt.UTC(),
		Version:           view.Version,
	}
	return out
}

// NewAssistantSessionDTO 把会话实体映射为对外 DTO。
func NewAssistantSessionDTO(row *model.AssistantSession) AssistantSessionDTO {
	if row == nil {
		return AssistantSessionDTO{}
	}
	return AssistantSessionDTO{
		ID:          row.ID,
		Title:       row.Title,
		Mode:        row.Mode,
		ActiveRunID: row.ActiveRunID,
		CreatedAt:   row.CreatedAt.UTC(),
		UpdatedAt:   row.UpdatedAt.UTC(),
	}
}

// NewAssistantSessionDTOWithSummary 在会话 DTO 上附加最近消息预览与待确认审批数。
func NewAssistantSessionDTOWithSummary(row *model.AssistantSession, summary assistant.SessionSummary) AssistantSessionDTO {
	out := NewAssistantSessionDTO(row)
	out.LastMessagePreview = summary.LastMessagePreview
	out.PendingApprovalCount = summary.PendingApprovalCount
	return out
}

// NewAssistantSessionListDTO 组装分页会话列表；Sessions 恒为非 nil 切片。
func NewAssistantSessionListDTO(list *assistant.SessionList, page, pageSize int) AssistantSessionListDTO {
	sessions := make([]AssistantSessionDTO, 0)
	var total int64
	if list != nil {
		total = list.Total
		sessions = make([]AssistantSessionDTO, 0, len(list.Items))
		for i := range list.Items {
			sessions = append(sessions, NewAssistantSessionDTOWithSummary(&list.Items[i], list.Summaries[list.Items[i].ID]))
		}
	}
	return AssistantSessionListDTO{Sessions: sessions, Total: total, Page: page, PageSize: pageSize}
}

// NewAssistantRunDTO 把运行实体映射为对外 DTO；nil 返回 nil。
func NewAssistantRunDTO(row *model.AssistantRun, lastEventSeq int64) *AssistantRunDTO {
	if row == nil {
		return nil
	}
	return &AssistantRunDTO{
		ID:              row.ID,
		SessionID:       row.SessionID,
		ModeSnapshot:    row.ModeSnapshot,
		Status:          row.Status,
		CancelRequested: row.CancelRequested,
		ErrorCode:       row.ErrorCode,
		ErrorMessage:    row.ErrorMessage,
		StartedAt:       row.StartedAt.UTC(),
		EndedAt:         utcTimePtr(row.EndedAt),
		LastEventSeq:    lastEventSeq,
	}
}

// NewAssistantSessionDetailDTO 组装会话详情；消息/审批/卡片/时间线恒为非 nil 切片。
func NewAssistantSessionDetailDTO(detail *assistant.SessionDetail) AssistantSessionDetailDTO {
	out := AssistantSessionDetailDTO{
		Messages:  make([]assistant.HistoryMessage, 0),
		Approvals: make([]assistant.ApprovalView, 0),
		Cards:     make([]*assistant.ApprovalCard, 0),
		Timeline:  make([]assistant.TimelineItem, 0),
	}
	if detail == nil {
		return out
	}
	if detail.Session != nil {
		out.Session = NewAssistantSessionDTOWithSummary(detail.Session, detail.Summary)
	}
	if detail.Messages != nil {
		out.Messages = detail.Messages
	}
	if detail.Approvals != nil {
		out.Approvals = detail.Approvals
	}
	if detail.Cards != nil {
		out.Cards = detail.Cards
	}
	if detail.Timeline != nil {
		out.Timeline = detail.Timeline
	}
	out.ActiveRun = NewAssistantRunDTO(detail.ActiveRun, detail.ActiveRunLastSeq)
	return out
}

// NewApprovalDTO 把审批实体映射为安全的对外 DTO（绝不含内部校验列或密文）。
func NewApprovalDTO(row *model.AssistantApproval) ApprovalDTO {
	if row == nil {
		return ApprovalDTO{}
	}
	return ApprovalDTO{
		ID:           row.ID,
		SessionID:    row.SessionID,
		RunID:        row.RunID,
		ToolCallID:   row.ToolCallID,
		ToolName:     row.ToolName,
		Operation:    row.Operation,
		ModeSnapshot: row.ModeSnapshot,
		Status:       row.Status,
		RiskScore:    row.RiskScore,
		RiskLevel:    row.RiskLevel,
		Reason:       row.Reason,
		DecidedBy:    row.DecidedBy,
		HTTPStatus:   row.HTTPStatus,
		CreatedAt:    row.CreatedAt.UTC(),
		DecidedAt:    utcTimePtr(row.DecidedAt),
		ExecutedAt:   utcTimePtr(row.ExecutedAt),
		ExpiresAt:    row.ExpiresAt.UTC(),
	}
}

// NewStartRunDTO 把 StartRun 结果映射为 202 响应体。
func NewStartRunDTO(result *assistant.StartRunResult) StartRunDTO {
	if result == nil {
		return StartRunDTO{}
	}
	return StartRunDTO{RunID: result.RunID, Mode: result.Mode}
}

// utcTimePtr 把可选时间转换为 UTC 副本；nil 保持 nil。
func utcTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}
