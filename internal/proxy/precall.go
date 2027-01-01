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

package proxy

import (
	"fmt"
	"net/http"

	"github.com/tencentcloud/aigate/internal/event"
	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
)

// preCallAdapter 描述一条入口在执行 pre_call 护栏时与协议相关的差异。
// 共享的 runPreCall 负责点名/会话提取、剥离控制键、Before、头部与事件、裁决分支；
// 适配器只提供协议错误信封与少数入口特有行为（chat 的 strip 后重建、writeOutcome 判定）。
type preCallAdapter struct {
	// route 是 guardrail.Meta.Route 的入口标识。
	route string
	// newSurface 按当前 reqBody 构造该入口的请求 Surface。
	newSurface func(map[string]any) guardrail.Surface
	// extract 在剥离控制键之前读取点名护栏名与会话标识。
	extract func(r *http.Request, body map[string]any) (named []string, sessionID string)
	// writeOutcome 报告结论确定时是否写 X-AIGate-Guardrail-Outcome。
	writeOutcome func(eng *guardrail.Engine, meta guardrail.Meta, isStream bool) bool
	// eventModel 取事件字段 model 的值（chat 用 guardrailEventModel，其余用 meta.Model）。
	eventModel func(guardrail.Meta) string
	// afterStrip 在剥离控制键后、Before 之前执行；chat 用它重建剥离后的 body。
	// 返回 false 表示已写出响应（chat 的剥离重建失败用通用 500 信封）。
	afterStrip func(w http.ResponseWriter, stripped bool) bool
	// engineError 写引擎返回 error（契约违约）时的协议错误。
	engineError func(w http.ResponseWriter, status int, typ, message string)
	// blockError 写 block 裁决的协议错误（状态码固定 400）。
	blockError func(w http.ResponseWriter, dec *guardrail.Decision)
	// unavailableError 写 fail_closed 的 ActionError 协议错误（状态码固定 503）。
	unavailableError func(w http.ResponseWriter, dec *guardrail.Decision)
	// rewriteError 写 mask 应用失败或重建失败时的协议错误。
	rewriteError func(w http.ResponseWriter, status int)
	// rewriteStatus 是 mask 应用失败时使用的状态码（chat/responses 500，anthropic/gemini 400）。
	rewriteStatus int
}

// buildPreCallMeta 构造 pre_call 的护栏身份；各入口除 route 外字段一致。
func buildPreCallMeta(
	w http.ResponseWriter, route string, key *model.APIKey, resolved *model.Resolved,
	named []string, sessionID string, isStream bool,
) guardrail.Meta {
	return guardrail.Meta{
		RequestID:        guardrailRequestID(w),
		Route:            route,
		Event:            guardrail.EventPreCall,
		InputType:        "request",
		Stream:           isStream,
		APIKeyID:         key.ID,
		UserID:           key.UserID,
		GroupID:          key.GroupID,
		Model:            resolved.ModelID,
		ServiceModelName: resolved.ServiceModelName,
		ServiceModelID:   resolved.ServiceModelID,
		Guardrails:       named,
		SessionID:        sessionID,
	}
}

// runPreCall 执行一次 pre_call 护栏的共享流程。语义要点：
//   - 先读取点名护栏与会话标识，再剥离 metadata 控制键（剥离后才构造 Surface）；
//   - Before(err) 走 engineError；ActionBlock / ActionError / ActionMask 按入口适配器写错误；
//   - 头部、事件、失败对称性与写 Outcome 判定只在这里维护一份；
//   - ActionError 绝不落到 allow（fail_closed 语义）。
//
// 成功返回 meta、裁决、是否发生剥离、Surface；调用方按自身协议做 mask 后的 body 重建。
func (h *Handler) runPreCall(
	w http.ResponseWriter, r *http.Request,
	key *model.APIKey, resolved *model.Resolved,
	reqBody map[string]any, isStream bool, adapter preCallAdapter,
) (guardrail.Meta, *guardrail.Decision, bool, guardrail.Surface, bool) {
	named, sessionID := adapter.extract(r, reqBody)
	stripped := guardrail.StripGuardrailMetadata(reqBody)
	if guardrail.StripSessionIDMetadata(reqBody) {
		stripped = true
	}
	if adapter.afterStrip != nil && !adapter.afterStrip(w, stripped) {
		return guardrail.Meta{}, nil, stripped, nil, false
	}

	meta := buildPreCallMeta(w, adapter.route, key, resolved, named, sessionID, isStream)
	surface := adapter.newSurface(reqBody)
	// logging_only 的请求副本在 pre_call 之后投递：defer 覆盖 block/error 等全部提前返回；
	// 副本只含字符串，不持有 Surface 引用。
	defer submitGuardrailRequestLogCopy(h.guardrails, meta, reqBody)
	writeOutcome := adapter.writeOutcome(h.guardrails, meta, isStream)
	dec, err := h.guardrails.Before(r.Context(), surface, meta)
	if err != nil {
		status, typ, message := guardrailErrorResponse(err)
		logger.Warn("guardrail pre_call failed",
			"error", err, "request_id", meta.RequestID, "route", meta.Route, "status", status)
		emitGuardrailEngineError(meta, err)
		if writeOutcome {
			setGuardrailOutcomeHeader(w.Header(), guardrail.ActionError)
		}
		adapter.engineError(w, status, typ, message)
		return meta, nil, stripped, surface, false
	}

	setGuardrailNamesHeader(w.Header(), dec)
	emitGuardrailDecisionEvents(meta, dec)
	if writeOutcome && dec != nil {
		setGuardrailOutcomeHeader(w.Header(), dec.Action)
	}

	if dec != nil && dec.Action == guardrail.ActionBlock {
		adapter.blockError(w, dec)
		return meta, dec, stripped, surface, false
	}
	// 护栏自身失败且 fail_closed：引擎把它聚合成 ActionError（不是 error 返回）。
	// 必须回 503 guardrail_unavailable，绝不能落到末尾按 allow 放行；
	// 这一支与 post_call 侧 ActionError 分支必须对称。
	if dec != nil && dec.Action == guardrail.ActionError {
		logger.Warn("guardrail pre_call unavailable, failing closed",
			"request_id", meta.RequestID, "route", meta.Route,
			"guardrail", firstGuardrailName(dec))
		emitGuardrailEvent(event.TypeGuardrailError, guardrailEventFields{
			requestID:     meta.RequestID,
			guardrailName: firstGuardrailName(dec),
			kind:          firstGuardrailKind(dec),
			stage:         string(guardrail.EventPreCall),
			model:         adapter.eventModel(meta),
			errorType:     errorTypeEvaluateFailed,
		})
		adapter.unavailableError(w, dec)
		return meta, dec, stripped, surface, false
	}

	if dec != nil && dec.Action == guardrail.ActionMask {
		if err := guardrail.ApplyDecision(surface, dec); err != nil {
			logger.Error("guardrail pre_call rewrite rejected",
				"error", err, "request_id", meta.RequestID)
			emitGuardrailEvent(event.TypeGuardrailError, guardrailEventFields{
				requestID: meta.RequestID, stage: string(guardrail.EventPreCall),
				model: adapter.eventModel(meta), errorType: errorTypeRewriteFailed,
			})
			if writeOutcome {
				setGuardrailOutcomeHeader(w.Header(), guardrail.ActionError)
			}
			adapter.rewriteError(w, adapter.rewriteStatus)
			return meta, dec, stripped, surface, false
		}
	}
	return meta, dec, stripped, surface, true
}

// emitGuardrailRewriteFailedEvent 发出一致的一条 pre_call 重建失败事件。
func emitGuardrailRewriteFailedEvent(meta guardrail.Meta, model string) {
	emitGuardrailEvent(event.TypeGuardrailError, guardrailEventFields{
		requestID: meta.RequestID, stage: string(guardrail.EventPreCall),
		model: model, errorType: errorTypeRewriteFailed,
	})
}

// chatPreCallAdapter 返回 chat 入口的 pre_call 适配器；afterStrip 允许 chat 在剥离后重建 body。
func chatPreCallAdapter(afterStrip func(w http.ResponseWriter, stripped bool) bool) preCallAdapter {
	return preCallAdapter{
		route: chatRoute,
		newSurface: func(body map[string]any) guardrail.Surface {
			return guardrail.NewChatRequestSurface(body)
		},
		extract: func(r *http.Request, body map[string]any) ([]string, string) {
			return namedGuardrailsFromBody(body), sessionIDFrom(r, body)
		},
		writeOutcome: func(eng *guardrail.Engine, meta guardrail.Meta, isStream bool) bool {
			return !isStream || eng.StreamModeFor(meta) == guardrail.StreamModeBuffer
		},
		eventModel: guardrailEventModel,
		afterStrip: afterStrip,
		engineError: func(w http.ResponseWriter, status int, typ, message string) {
			writeGuardrailError(w, status, guardrailErrorDetail{
				Type: typ, Message: message, Stage: string(guardrail.EventPreCall),
			})
		},
		blockError: func(w http.ResponseWriter, dec *guardrail.Decision) {
			writeGuardrailError(w, http.StatusBadRequest, guardrailErrorDetail{
				Type:          guardrailViolationType,
				Message:       guardrailBlockedMessage(dec),
				GuardrailName: firstGuardrailName(dec),
				GuardrailKind: firstGuardrailKind(dec),
				Stage:         string(guardrail.EventPreCall),
				Categories:    decisionCategories(dec),
			})
		},
		unavailableError: func(w http.ResponseWriter, dec *guardrail.Decision) {
			writeGuardrailError(w, http.StatusServiceUnavailable, guardrailErrorDetail{
				Type:          guardrailUnavailableType,
				Message:       msgGuardrailUnavailable,
				GuardrailName: firstGuardrailName(dec),
				GuardrailKind: firstGuardrailKind(dec),
				Stage:         string(guardrail.EventPreCall),
			})
		},
		rewriteError: func(w http.ResponseWriter, status int) {
			writeGuardrailError(w, status, guardrailErrorDetail{
				Type: "error", Message: msgGuardrailRewriteError, Stage: string(guardrail.EventPreCall),
			})
		},
		rewriteStatus: http.StatusInternalServerError,
	}
}

// responsesPreCallAdapter 返回 Responses 入口的 pre_call 适配器。
func responsesPreCallAdapter() preCallAdapter {
	return preCallAdapter{
		route: responsesRoute,
		newSurface: func(body map[string]any) guardrail.Surface {
			return guardrail.NewResponsesRequestSurface(body)
		},
		extract: func(r *http.Request, body map[string]any) ([]string, string) {
			return namedGuardrailsFromBody(body), sessionIDFrom(r, body)
		},
		writeOutcome: func(_ *guardrail.Engine, _ guardrail.Meta, isStream bool) bool {
			return !isStream
		},
		eventModel: func(meta guardrail.Meta) string { return meta.Model },
		engineError: func(w http.ResponseWriter, status int, typ, message string) {
			writeResponsesGuardrailError(w, status, guardrailErrorDetail{
				Type: typ, Message: message, Stage: string(guardrail.EventPreCall),
			})
		},
		blockError: func(w http.ResponseWriter, dec *guardrail.Decision) {
			writeResponsesGuardrailError(w, http.StatusBadRequest, guardrailErrorDetail{
				Type:          guardrailViolationType,
				Message:       guardrailBlockedMessage(dec),
				GuardrailName: firstGuardrailName(dec),
				GuardrailKind: firstGuardrailKind(dec),
				Stage:         string(guardrail.EventPreCall),
				Categories:    decisionCategories(dec),
			})
		},
		unavailableError: func(w http.ResponseWriter, dec *guardrail.Decision) {
			writeResponsesGuardrailError(w, http.StatusServiceUnavailable, guardrailErrorDetail{
				Type:          guardrailUnavailableType,
				Message:       msgGuardrailUnavailable,
				GuardrailName: firstGuardrailName(dec),
				GuardrailKind: firstGuardrailKind(dec),
				Stage:         string(guardrail.EventPreCall),
			})
		},
		rewriteError: func(w http.ResponseWriter, status int) {
			writeResponsesGuardrailError(w, status, guardrailErrorDetail{
				Type: "error", Message: msgGuardrailRewriteError, Stage: string(guardrail.EventPreCall),
			})
		},
		rewriteStatus: http.StatusInternalServerError,
	}
}

// anthropicPreCallAdapter 返回 Anthropic 入口的 pre_call 适配器。
func anthropicPreCallAdapter() preCallAdapter {
	return preCallAdapter{
		route: guardrailAnthropicRoute,
		newSurface: func(body map[string]any) guardrail.Surface {
			return guardrail.NewAnthropicRequestSurface(body)
		},
		extract: func(r *http.Request, body map[string]any) ([]string, string) {
			return namedGuardrailsFromBody(body), sessionIDFrom(r, body)
		},
		writeOutcome: func(_ *guardrail.Engine, _ guardrail.Meta, isStream bool) bool {
			return !isStream
		},
		eventModel: func(meta guardrail.Meta) string { return meta.Model },
		engineError: func(w http.ResponseWriter, status int, _, message string) {
			writeAnthropicError(w, status, anthropicErrorKindForStatus(status), message)
		},
		blockError: func(w http.ResponseWriter, dec *guardrail.Decision) {
			writeAnthropicError(w, http.StatusBadRequest, kindInvalidRequestError, guardrailBlockedMessage(dec))
		},
		unavailableError: func(w http.ResponseWriter, dec *guardrail.Decision) {
			writeAnthropicError(w, http.StatusServiceUnavailable,
				anthropicErrorKindForStatus(http.StatusServiceUnavailable),
				fmt.Sprintf("%s: %s", msgGuardrailUnavailable, firstGuardrailName(dec)))
		},
		rewriteError: func(w http.ResponseWriter, status int) {
			writeAnthropicError(w, status, anthropicErrorKindForStatus(status), msgGuardrailRewriteError)
		},
		rewriteStatus: http.StatusBadRequest,
	}
}

// geminiPreCallAdapter 返回 Gemini 入口的 pre_call 适配器。
func geminiPreCallAdapter() preCallAdapter {
	return preCallAdapter{
		route: forwardGeminiRoute,
		newSurface: func(body map[string]any) guardrail.Surface {
			return guardrail.NewGeminiRequestSurface(body)
		},
		extract: func(r *http.Request, body map[string]any) ([]string, string) {
			sessionID := sessionIDFrom(r, body)
			if s, ok := body["sessionId"].(string); ok && s != "" {
				sessionID = s
			}
			return namedGuardrailsFromBody(body), sessionID
		},
		writeOutcome: func(_ *guardrail.Engine, _ guardrail.Meta, isStream bool) bool {
			return !isStream
		},
		eventModel: func(meta guardrail.Meta) string { return meta.Model },
		engineError: func(w http.ResponseWriter, status int, _, message string) {
			writeGeminiError(w, status, message)
		},
		blockError: func(w http.ResponseWriter, dec *guardrail.Decision) {
			writeGeminiError(w, http.StatusBadRequest, guardrailBlockedMessage(dec))
		},
		unavailableError: func(w http.ResponseWriter, dec *guardrail.Decision) {
			writeGeminiError(w, http.StatusServiceUnavailable,
				fmt.Sprintf("%s: %s", msgGuardrailUnavailable, firstGuardrailName(dec)))
		},
		rewriteError: func(w http.ResponseWriter, status int) {
			writeGeminiError(w, status, msgGuardrailRewriteError)
		},
		rewriteStatus: http.StatusBadRequest,
	}
}
