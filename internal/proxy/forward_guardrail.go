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

// 本文件是 Agent HTTPS 透明代理 inspect 会话的护栏胶水（设计 §4.7 / §4.7.1）：
//   - 识别四类需要读取 body、跑护栏的 POST 推理路径；
//   - 按协议原生错误信封写错误响应（chat/responses、anthropic、gemini 与框架通用错误）；
//   - 在转发前执行请求侧 pre_call 护栏，按裁决 block / mask / fail_closed，不读取也不剥离
//     metadata.guardrails / metadata.session_id，不投递 logging_only 副本。
//
// 生效范围只有站点级与密钥级绑定：Meta.ServiceModelID 恒为 0，模型级绑定不命中。

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tencentcloud/aigate/internal/event"
	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
)

// forwardGeminiRoute 是 Gemini 生成入口的护栏路由标识。
const forwardGeminiRoute = "gemini.generate"

// forwardGeminiModelsPrefix 是 Gemini 生成路径前缀。
const forwardGeminiModelsPrefix = "/v1beta/models/"

// forwardIdentity 是 CONNECT 阶段确认的调用方身份，用于构造护栏 Meta。
type forwardIdentity struct {
	APIKeyID uint
	UserID   uint
	GroupID  uint
	KeyHash  string
}

// forwardErrorSpec 是一类错误在三种协议信封里的字段取值（状态码由调用方单独传入）。
type forwardErrorSpec struct {
	chatType      string
	chatCode      string
	anthropicType string
	geminiStatus  string
}

// 各类转发 / 护栏错误的协议字段（设计 §4.7.1 的状态码表）。
var (
	forwardErrGuardrailBlock = forwardErrorSpec{
		chatType: "guardrail_violation", chatCode: "guardrail_violation",
		anthropicType: "invalid_request_error", geminiStatus: "INVALID_ARGUMENT",
	}
	forwardErrBodyTooLarge = forwardErrorSpec{
		chatType: "invalid_request_error", chatCode: "request_body_too_large",
		anthropicType: "invalid_request_error", geminiStatus: "INVALID_ARGUMENT",
	}
	forwardErrUnsupportedEncoding = forwardErrorSpec{
		chatType: "invalid_request_error", chatCode: "unsupported_content_encoding",
		anthropicType: "invalid_request_error", geminiStatus: "INVALID_ARGUMENT",
	}
	forwardErrGuardrailUnavailable = forwardErrorSpec{
		chatType: "guardrail_unavailable", chatCode: "guardrail_unavailable",
		anthropicType: "api_error", geminiStatus: "UNAVAILABLE",
	}
	forwardErrGuardrailRewrite = forwardErrorSpec{
		chatType: "server_error", chatCode: "guardrail_rewrite_failed",
		anthropicType: "api_error", geminiStatus: "INTERNAL",
	}
	forwardErrInternal = forwardErrorSpec{
		chatType: "server_error", chatCode: "internal_error",
		anthropicType: "api_error", geminiStatus: "INTERNAL",
	}
	forwardErrUpstream = forwardErrorSpec{
		chatType: "server_error", chatCode: "upstream_error",
		anthropicType: "api_error", geminiStatus: "UNAVAILABLE",
	}
)

// forwardCleanPath 去掉 query，只保留 URL path（设计 §4.7：路径识别忽略 query）。
func forwardCleanPath(path string) string {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		return path[:i]
	}
	return path
}

// forwardGeminiModelFromPath 从 /v1beta/models/{model}:{action} 提取模型名；非生成路径返回空串。
func forwardGeminiModelFromPath(path string) string {
	p := forwardCleanPath(path)
	if !strings.HasPrefix(p, forwardGeminiModelsPrefix) {
		return ""
	}
	rest := strings.TrimSuffix(p, ":streamGenerateContent")
	if rest == p {
		rest = strings.TrimSuffix(p, ":generateContent")
	}
	if rest == p {
		return ""
	}
	rest = strings.TrimPrefix(rest, forwardGeminiModelsPrefix)
	return strings.TrimPrefix(rest, "models/")
}

// forwardGuardrailRoute 识别需要读取 body 并执行护栏的 POST 推理路径（设计 §4.7 表）。
func forwardGuardrailRoute(method, path string) (string, bool) {
	if method != http.MethodPost {
		return "", false
	}
	p := forwardCleanPath(path)
	switch p {
	case "/v1/messages":
		return guardrailAnthropicRoute, true
	case "/v1/chat/completions":
		return chatRoute, true
	case "/v1/responses":
		return responsesRoute, true
	}
	if forwardGeminiModelFromPath(p) != "" {
		return forwardGeminiRoute, true
	}
	return "", false
}

// writeForwardGenericError 写框架级统一错误信封（httpx 约定）。
func writeForwardGenericError(w http.ResponseWriter, status int, message string) {
	httpx.WriteError(w, status, message)
}

// writeForwardProtocolError 按 route 写协议原生错误体；未识别 route 退化为通用错误信封。
func writeForwardProtocolError(w http.ResponseWriter, route string, status int, spec forwardErrorSpec, message string) {
	switch route {
	case chatRoute, responsesRoute:
		httpx.WriteJSON(w, status, map[string]any{
			"error": map[string]any{
				"message": message,
				"type":    spec.chatType,
				"param":   nil,
				"code":    spec.chatCode,
			},
		})
	case guardrailAnthropicRoute:
		httpx.WriteJSON(w, status, map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    spec.anthropicType,
				"message": message,
			},
		})
	case forwardGeminiRoute:
		httpx.WriteJSON(w, status, map[string]any{
			"error": map[string]any{
				"code":    status,
				"message": message,
				"status":  spec.geminiStatus,
			},
		})
	default:
		writeForwardGenericError(w, status, message)
	}
}

// applyForwardGuardrails 在转发前执行请求侧 pre_call 护栏（设计 §4.7）。
//
// 返回 (body, true) 表示可以继续转发（可能被 mask 改写，未改则原样返回原字节）；
// 返回 (nil, false) 表示已按 §4.7.1 写出错误响应，调用方必须停止转发。
// 引擎为 nil 或 body 不是 JSON 对象时原样放行。
func applyForwardGuardrails(
	w http.ResponseWriter,
	r *http.Request,
	eng *guardrail.Engine,
	id forwardIdentity,
	route string,
	body []byte,
) ([]byte, bool) {
	if eng == nil {
		return body, true
	}
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil || parsed == nil {
		return body, true
	}
	var surface guardrail.Surface
	switch route {
	case chatRoute:
		surface = guardrail.NewChatRequestSurface(parsed)
	case guardrailAnthropicRoute:
		surface = guardrail.NewAnthropicRequestSurface(parsed)
	case responsesRoute:
		surface = guardrail.NewResponsesRequestSurface(parsed)
	case forwardGeminiRoute:
		surface = guardrail.NewGeminiRequestSurface(parsed)
	default:
		return body, true
	}

	path := r.URL.Path
	modelName, _ := parsed["model"].(string)
	stream := false
	if route == forwardGeminiRoute {
		stream = strings.HasSuffix(forwardCleanPath(path), ":streamGenerateContent")
		if m := forwardGeminiModelFromPath(path); m != "" {
			modelName = m
		}
	} else {
		stream, _ = parsed["stream"].(bool)
	}

	meta := guardrail.Meta{
		RequestID:  guardrailRequestID(w),
		Route:      route,
		Event:      guardrail.EventPreCall,
		InputType:  "request",
		Stream:     stream,
		APIKeyID:   id.APIKeyID,
		UserID:     id.UserID,
		GroupID:    id.GroupID,
		Model:      modelName,
		Guardrails: nil,
		SessionID:  "",
	}
	dec, err := eng.Before(r.Context(), surface, meta)
	if err != nil {
		status, _, message := guardrailErrorResponse(err)
		logger.Warn("forward guardrail pre_call failed",
			"error", err, "request_id", meta.RequestID, "route", meta.Route, "status", status)
		emitGuardrailEngineError(meta, err)
		setGuardrailOutcomeHeader(w.Header(), guardrail.ActionError)
		spec := forwardErrInternal
		switch status {
		case http.StatusServiceUnavailable:
			spec = forwardErrGuardrailUnavailable
		case http.StatusBadRequest:
			// 代理不点名护栏，ErrUnknownGuardrail 路径不可达；若出现仍按 4xx 协议信封输出。
			spec = forwardErrorSpec{
				chatType: "invalid_request_error", chatCode: "unknown_guardrail",
				anthropicType: "invalid_request_error", geminiStatus: "INVALID_ARGUMENT",
			}
		}
		writeForwardProtocolError(w, route, status, spec, message)
		return nil, false
	}

	setGuardrailNamesHeader(w.Header(), dec)
	emitGuardrailDecisionEvents(meta, dec)
	if dec == nil {
		return body, true
	}
	setGuardrailOutcomeHeader(w.Header(), dec.Action)
	switch dec.Action {
	case guardrail.ActionBlock:
		writeForwardProtocolError(w, route, http.StatusBadRequest, forwardErrGuardrailBlock, guardrailBlockedMessage(dec))
		return nil, false
	case guardrail.ActionError:
		logger.Warn("forward guardrail pre_call unavailable, failing closed",
			"request_id", meta.RequestID, "route", meta.Route,
			"guardrail", firstGuardrailName(dec))
		emitGuardrailEvent(event.TypeGuardrailError, guardrailEventFields{
			requestID:     meta.RequestID,
			guardrailName: firstGuardrailName(dec),
			kind:          firstGuardrailKind(dec),
			stage:         string(guardrail.EventPreCall),
			model:         guardrailEventModel(meta),
			errorType:     errorTypeEvaluateFailed,
		})
		writeForwardProtocolError(w, route, http.StatusServiceUnavailable, forwardErrGuardrailUnavailable, msgGuardrailUnavailable)
		return nil, false
	case guardrail.ActionMask:
		if err := guardrail.ApplyDecision(surface, dec); err != nil {
			logger.Error("forward guardrail pre_call rewrite rejected",
				"error", err, "request_id", meta.RequestID)
			emitGuardrailEvent(event.TypeGuardrailError, guardrailEventFields{
				requestID: meta.RequestID, stage: string(guardrail.EventPreCall),
				model: guardrailEventModel(meta), errorType: errorTypeRewriteFailed,
			})
			setGuardrailOutcomeHeader(w.Header(), guardrail.ActionError)
			writeForwardProtocolError(w, route, http.StatusInternalServerError, forwardErrGuardrailRewrite, msgGuardrailRewriteError)
			return nil, false
		}
		rewritten, err := json.Marshal(parsed)
		if err != nil {
			logger.Error("forward guardrail pre_call body marshal failed",
				"error", err, "request_id", meta.RequestID)
			emitGuardrailEvent(event.TypeGuardrailError, guardrailEventFields{
				requestID: meta.RequestID, stage: string(guardrail.EventPreCall),
				model: guardrailEventModel(meta), errorType: errorTypeRewriteFailed,
			})
			setGuardrailOutcomeHeader(w.Header(), guardrail.ActionError)
			writeForwardProtocolError(w, route, http.StatusInternalServerError, forwardErrGuardrailRewrite, msgGuardrailRewriteError)
			return nil, false
		}
		return rewritten, true
	}
	return body, true
}
