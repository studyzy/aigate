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

// 管理助手管理面：配置、会话、消息/运行、SSE 流、取消与审批决策的 11 条路由。
// 全部注册在管理面内层 mux（继承 auth.RequireAdmin + withAudit），仅 admin 可访问；
// handler 只做协议编解码、鉴权编排、参数校验与审计埋点，业务下沉到 assistant.Service。
// 会话/审批一律按当前管理员归属隔离：越权由服务层按「不存在」返回 404。

package admin

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"aigate/internal/assistant"
	"aigate/internal/auth"
	"aigate/internal/dto"
	"aigate/internal/httpx"
	"aigate/internal/model"
	"aigate/internal/queryparams"
)

// registerAssistantRoutes 在管理面内层 mux 上注册 11 条助手路由。
// 读接口不审计；配置保存、会话增删改与审批决策由 handler 调 setAudit 记录语义；
// 消息提交、SSE 流与取消属于流式/幂等动作，注册时以 withoutAudit 明确跳过兜底审计。
func registerAssistantRoutes(m *http.ServeMux, svc *assistant.Service) {
	m.HandleFunc("GET /admin/assistant/config", handleAssistantConfigGet(svc))
	m.HandleFunc("PUT /admin/assistant/config", handleAssistantConfigPut(svc))
	m.HandleFunc("GET /admin/assistant/sessions", handleAssistantSessionsList(svc))
	m.HandleFunc("POST /admin/assistant/sessions", handleAssistantSessionCreate(svc))
	m.HandleFunc("GET /admin/assistant/sessions/{id}", handleAssistantSessionGet(svc))
	m.HandleFunc("PUT /admin/assistant/sessions/{id}", handleAssistantSessionUpdate(svc))
	m.HandleFunc("DELETE /admin/assistant/sessions/{id}", handleAssistantSessionDelete(svc))
	m.HandleFunc("POST /admin/assistant/sessions/{id}/messages", withoutAudit(handleAssistantSessionMessages(svc)))
	m.HandleFunc("GET /admin/assistant/sessions/{id}/stream", withoutAudit(handleAssistantSessionStream(svc)))
	m.HandleFunc("POST /admin/assistant/sessions/{id}/cancel", withoutAudit(handleAssistantSessionCancel(svc)))
	m.HandleFunc("POST /admin/assistant/approvals/{id}/decision", handleAssistantApprovalDecision(svc))
}

// assistantActor 取出鉴权中间件注入的当前管理员；缺失按 401 处理（防御性分支）。
func assistantActor(w http.ResponseWriter, r *http.Request) (*model.User, bool) {
	actor, ok := auth.UserFromContext(r.Context())
	if !ok || actor == nil {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
		return nil, false
	}
	return actor, true
}

// writeAssistantError 把 assistant 服务哨兵错误映射为统一英文错误响应：
// 400 参数/秘密校验；404 不存在或越权；409 禁用/未就绪/状态冲突/活跃运行；429 配额/并发上限；
// 503 停机；其余（含内部错误与启动失败）只回通用文案并记录日志，不泄露内部细节。
func writeAssistantError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, assistant.ErrConfigInvalid),
		errors.Is(err, assistant.ErrMessageInvalid),
		errors.Is(err, assistant.ErrSessionInvalid),
		errors.Is(err, assistant.ErrApprovalSecrets),
		errors.Is(err, assistant.ErrApprovalTooLarge),
		model.IsValidationError(err):
		httpx.WriteError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, model.ErrAssistantNotFound):
		httpx.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, model.ErrAssistantConflict),
		errors.Is(err, assistant.ErrRunInProgress),
		errors.Is(err, assistant.ErrServiceDisabled),
		errors.Is(err, assistant.ErrServiceNotReady),
		errors.Is(err, assistant.ErrNoActiveRun),
		errors.Is(err, model.ErrAssistantConfigConflict):
		httpx.WriteError(w, http.StatusConflict, err.Error())
	case errors.Is(err, assistant.ErrRunLimitReached),
		errors.Is(err, assistant.ErrSessionLimitReached),
		errors.Is(err, assistant.ErrTooManyStreams):
		httpx.WriteError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, assistant.ErrShuttingDown):
		httpx.WriteError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, assistant.ErrRunStartFailed):
		httpx.WriteError(w, http.StatusInternalServerError, "assistant run failed to start")
	default:
		writeInternalError(w, err)
	}
}

// handleAssistantConfigGet 实现 `GET /admin/assistant/config`：配置缺失时返回稳定默认值，
// 永远 200（仅在底层存储错误时 500）。
func handleAssistantConfigGet(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		view, err := svc.Config(r.Context())
		if err != nil {
			writeAssistantError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, dto.NewAssistantConfigDTO(view))
	}
}

// handleAssistantConfigPut 实现 `PUT /admin/assistant/config`：校验并保存配置，记录字段差异
// （不记录密钥材料）。并发版本冲突映射 409。
func handleAssistantConfigPut(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := assistantActor(w, r)
		if !ok {
			return
		}
		var req dto.AssistantConfigInput
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		before, err := svc.Config(r.Context())
		if err != nil {
			writeAssistantError(w, err)
			return
		}
		after, err := svc.UpdateConfig(r.Context(), actor.ID, assistant.ConfigInput{
			Enabled:                req.Enabled,
			ServiceModelID:         req.ServiceModelID,
			ReviewerServiceModelID: req.ReviewerServiceModelID,
			RiskThreshold:          req.RiskThreshold,
			ApprovalTimeoutSeconds: req.ApprovalTimeoutSeconds,
			RebuildInternalKey:     req.RebuildInternalKey,
		})
		if err != nil {
			writeAssistantError(w, err)
			return
		}
		setAudit(r, auditActionUpdate, model.AuditResourceAssistantConfig, 0, "assistant_config",
			assistantConfigAuditChanges(before, after)...)
		httpx.WriteJSON(w, http.StatusOK, dto.NewAssistantConfigDTO(after))
	}
}

// assistantConfigAuditChanges 仅记录发生变化的非敏感配置字段差异（不含密钥密文/哈希）。
func assistantConfigAuditChanges(before, after *assistant.ConfigView) []auditChange {
	if before == nil || after == nil {
		return nil
	}
	changes := make([]auditChange, 0, 6)
	add := func(field string, beforeValue, afterValue any) {
		if beforeValue != afterValue {
			changes = append(changes, auditChange{Field: field, Before: beforeValue, After: afterValue})
		}
	}
	add("enabled", before.Enabled, after.Enabled)
	add("service_model_id", before.ServiceModelID, after.ServiceModelID)
	add("reviewer_service_model_id", before.ReviewerServiceModelID, after.ReviewerServiceModelID)
	add("risk_threshold", before.RiskThreshold, after.RiskThreshold)
	add("approval_timeout_seconds", before.ApprovalTimeoutSeconds, after.ApprovalTimeoutSeconds)
	add("internal_key_id", before.InternalKey.ID, after.InternalKey.ID)
	return changes
}

// handleAssistantSessionsList 实现 `GET /admin/assistant/sessions`：按当前管理员列出本人会话，
// 分页沿用 page/page_size（默认 1/50，page_size 上限 500，非法值 400）。
func handleAssistantSessionsList(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := assistantActor(w, r)
		if !ok {
			return
		}
		page, pageSize, err := queryparams.ParsePagination(r)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		offset := (page - 1) * pageSize
		list, err := svc.ListSessions(r.Context(), actor.ID, pageSize, offset)
		if err != nil {
			writeAssistantError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, dto.NewAssistantSessionListDTO(list, page, pageSize))
	}
}

// handleAssistantSessionCreate 实现 `POST /admin/assistant/sessions`：新建本人会话（模式缺省 manual）。
func handleAssistantSessionCreate(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := auth.UserFromContext(r.Context())
		if !ok || actor == nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req dto.AssistantSessionCreateInput
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		row, err := svc.CreateSession(r.Context(), actor.ID, req.Title, req.Mode)
		if err != nil {
			writeAssistantError(w, err)
			return
		}
		setAudit(r, auditActionCreate, model.AuditResourceAssistantSession, 0, row.ID,
			auditChange{Field: "title", After: row.Title},
			auditChange{Field: "mode", After: row.Mode},
		)
		httpx.WriteJSON(w, http.StatusCreated, dto.NewAssistantSessionDTO(row))
	}
}

// handleAssistantSessionGet 实现 `GET /admin/assistant/sessions/{id}`：返回会话详情、
// 消息投影、审批视图/卡片与活跃运行；认证头透传给卡片状态读取（服务层过滤保留的认证头）。
func handleAssistantSessionGet(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := auth.UserFromContext(r.Context())
		if !ok || actor == nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		id := r.PathValue("id")
		detail, err := svc.SessionDetail(r.Context(), actor.ID, id, assistant.AdminAuth{
			AdminUsername: actor.Username,
			AuthHeaders:   r.Header,
		})
		if err != nil {
			writeAssistantError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, dto.NewAssistantSessionDetailDTO(detail))
	}
}

// handleAssistantSessionUpdate 实现 `PUT /admin/assistant/sessions/{id}`：改名与切换审批模式
// （下一运行生效）；仅记录请求中给出的字段，非法模式 400，不存在/越权 404。
func handleAssistantSessionUpdate(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := auth.UserFromContext(r.Context())
		if !ok || actor == nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req dto.AssistantSessionUpdateInput
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		id := r.PathValue("id")
		row, err := svc.UpdateSession(r.Context(), actor.ID, id, req.Title, req.Mode)
		if err != nil {
			writeAssistantError(w, err)
			return
		}
		changes := make([]auditChange, 0, 2)
		if req.Title != nil {
			changes = append(changes, auditChange{Field: "title", After: row.Title})
		}
		if req.Mode != nil {
			changes = append(changes, auditChange{Field: "mode", After: row.Mode})
		}
		setAudit(r, auditActionUpdate, model.AuditResourceAssistantSession, 0, row.ID, changes...)
		httpx.WriteJSON(w, http.StatusOK, dto.NewAssistantSessionDTO(row))
	}
}

// handleAssistantSessionDelete 实现 `DELETE /admin/assistant/sessions/{id}`：
// 先取消活跃运行再软删；不存在/越权 404。
func handleAssistantSessionDelete(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := auth.UserFromContext(r.Context())
		if !ok || actor == nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		id := r.PathValue("id")
		if err := svc.DeleteSession(r.Context(), actor.ID, id); err != nil {
			writeAssistantError(w, err)
			return
		}
		setAudit(r, auditActionDelete, model.AuditResourceAssistantSession, 0, id)
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// handleAssistantSessionMessages 实现 `POST /admin/assistant/sessions/{id}/messages`：
// 提交消息并创建运行（202 {run_id, mode}）；认证头随运行放内存用于工具调用。
func handleAssistantSessionMessages(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := auth.UserFromContext(r.Context())
		if !ok || actor == nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req dto.AssistantMessageInput
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		id := r.PathValue("id")
		result, err := svc.StartRun(r.Context(), actor.ID, id, req.Content, r.Header)
		if err != nil {
			writeAssistantError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusAccepted, dto.NewStartRunDTO(result))
	}
}

// validateAssistantStreamCursor 与 Service 的游标优先级一致：after 查询参数优先于
// Last-Event-ID 请求头；只有在被采用的游标非法时返回错误（在写 SSE 头前映射 400）。
func validateAssistantStreamCursor(r *http.Request) error {
	if raw := strings.TrimSpace(r.URL.Query().Get("after")); raw != "" {
		if _, err := strconv.ParseInt(raw, 10, 64); err != nil {
			return errors.New("invalid after query parameter")
		}
		return nil
	}
	if raw := strings.TrimSpace(r.Header.Get("Last-Event-ID")); raw != "" {
		if _, err := strconv.ParseInt(raw, 10, 64); err != nil {
			return errors.New("invalid Last-Event-ID header")
		}
	}
	return nil
}

// handleAssistantSessionStream 实现 `GET /admin/assistant/sessions/{id}/stream`：
// 写 SSE 头之前的错误（404/409/429/400）按统一 JSON 错误返回；SSE 开始后由事件流自身
// 写出 error/done 事件并关闭，本函数不再补写 JSON（避免污染已开始的响应）。
func handleAssistantSessionStream(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := auth.UserFromContext(r.Context())
		if !ok || actor == nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if err := validateAssistantStreamCursor(r); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		id := r.PathValue("id")
		if err := svc.ServeStream(r.Context(), w, r, actor.ID, id); err != nil {
			if strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
				slog.Warn("assistant SSE stream ended with error", "session_id", id, "error", err)
				return
			}
			writeAssistantError(w, err)
		}
	}
}

// handleAssistantSessionCancel 实现 `POST /admin/assistant/sessions/{id}/cancel`：
// 取消活跃运行（无运行幂等 200）；不存在/越权 404。
func handleAssistantSessionCancel(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := auth.UserFromContext(r.Context())
		if !ok || actor == nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		id := r.PathValue("id")
		if err := svc.Cancel(r.Context(), actor.ID, id); err != nil {
			writeAssistantError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// handleAssistantApprovalDecision 实现 `POST /admin/assistant/approvals/{id}/decision`：
// approve 必填；reason 可选；secrets 仅在批准含秘密字段的操作时使用。成功返回安全审批
// DTO（不回显秘密），并在审计中只记录 approval_id/approve/status（不记 reason 与 secrets）。
func handleAssistantApprovalDecision(svc *assistant.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := auth.UserFromContext(r.Context())
		if !ok || actor == nil {
			httpx.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req dto.AssistantApprovalDecisionInput
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.Approve == nil {
			httpx.WriteError(w, http.StatusBadRequest, "approve is required")
			return
		}
		id := r.PathValue("id")
		row, err := svc.DecideApproval(r.Context(), actor.ID, id, *req.Approve, req.Reason, req.Secrets)
		if err != nil {
			writeAssistantError(w, err)
			return
		}
		setAudit(r, auditActionUpdate, model.AuditResourceAssistantApproval, 0, row.ID,
			auditChange{Field: "approval_id", After: row.ID},
			auditChange{Field: "approve", After: *req.Approve},
			auditChange{Field: "status", After: row.Status},
		)
		httpx.WriteJSON(w, http.StatusOK, dto.NewApprovalDTO(row))
	}
}
