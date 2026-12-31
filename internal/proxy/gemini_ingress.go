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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tencentcloud/aigate/internal/callback"
	"github.com/tencentcloud/aigate/internal/event"
	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/requestlog"
	"github.com/tencentcloud/aigate/internal/routemetrics"
)

// 本文件实现 Gemini 原生入口（/v1beta/models...）：
//   - 鉴权与错误信封：x-goog-api-key 优先、Bearer 兜底，错误恒为 Gemini 官方格式；
//   - 模型发现：GET /v1beta/models 与 GET /v1beta/models/{name...}；
//   - 生成主管线（:generateContent / :streamGenerateContent）在本文件基础上扩展。

const geminiRouteBase = "/v1beta/models"

// --- 错误信封与鉴权 ---

// geminiStatusForHTTP 把 HTTP 状态码映射为 Gemini 官方 error.status 字符串。
func geminiStatusForHTTP(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusRequestEntityTooLarge:
		return "INVALID_ARGUMENT"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusInternalServerError:
		return "INTERNAL"
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	default:
		if status >= 500 {
			return "INTERNAL"
		}
		return "INVALID_ARGUMENT"
	}
}

// writeGeminiError 输出 Gemini 官方错误信封 {"error":{"code":...,"message":...,"status":...}}。
func writeGeminiError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":    status,
			"message": message,
			"status":  geminiStatusForHTTP(status),
		},
	})
}

// writeGeminiErrorAfterAbort 在护栏 sink Abort 后写出 Gemini 错误信封：
// 仅对已中止的 sink 丢弃并清空 StreamRewriter，避免非 SSE 错误 JSON 被当成未闭合 SSE 帧缓存吞掉。
func writeGeminiErrorAfterAbort(w http.ResponseWriter, err error, status int, message string) {
	abortGuardrailSink(w, err)
	if s, ok := w.(*guardrailSink); ok && s.aborted && s.rewriter != nil {
		s.rewriter.Discard()
		s.rewriter = nil
	}
	writeGeminiError(w, status, message)
}

// authKeyGemini 优先 x-goog-api-key，其次 Authorization: Bearer；失败写 Gemini 401。
// 不读取 ?key= 查询参数；已过期密钥按无效凭据拒绝（不暴露过期状态）。
func (h *Handler) authKeyGemini(w http.ResponseWriter, r *http.Request) *model.APIKey {
	token := strings.TrimSpace(r.Header.Get("x-goog-api-key"))
	if token == "" {
		token = extractBearerToken(r)
	}
	if token == "" {
		writeGeminiError(w, http.StatusUnauthorized, msgMissingAPIKey)
		return nil
	}
	key, err := h.store.GetAPIKeyByTokenHash(r.Context(), model.HashToken(token))
	if err != nil || !key.Enabled {
		writeGeminiError(w, http.StatusUnauthorized, msgInvalidAPIKey)
		return nil
	}
	if rejectExpiredKey(r.Context(), h.store, key, time.Now()) {
		writeGeminiError(w, http.StatusUnauthorized, msgInvalidAPIKey)
		return nil
	}
	return key
}

// --- 模型发现 ---

// geminiVisibleModels 返回当前密钥可见且候选包含 chat 协议族的下游服务模型列表（可见性口径同 handleModels）。
func (h *Handler) geminiVisibleModels(ctx context.Context, key *model.APIKey) ([]model.AIModel, error) {
	infos, protocols, err := h.listVisibleServiceModels(ctx, key)
	if err != nil {
		return nil, err
	}
	out := make([]model.AIModel, 0, len(infos))
	for _, m := range infos {
		if m.Name != "" && provider.HasProtocolFamily(protocols[m.ID], provider.FamilyChat) {
			out = append(out, m)
		}
	}
	return out, nil
}

// geminiModelEntryJSON 组装 Gemini Model 资源的基础字段。
func geminiModelEntryJSON(name string) map[string]any {
	return map[string]any{
		"name":                       "models/" + name,
		"displayName":                name,
		"supportedGenerationMethods": []string{"generateContent", "streamGenerateContent"},
	}
}

func (h *Handler) handleGeminiModelsList(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(withEndpoint(r.Context(), geminiRouteBase))
	key := h.authKeyGemini(w, r)
	if key == nil {
		return
	}
	infos, err := h.geminiVisibleModels(r.Context(), key)
	if err != nil {
		writeGeminiError(w, http.StatusInternalServerError, msgInternalError)
		return
	}
	models := make([]map[string]any, 0, len(infos))
	for _, m := range infos {
		models = append(models, geminiModelEntryJSON(m.Name))
		// 别名作为独立模型项下发，name/displayName 取别名原文，与 handleModels 的展开口径一致。
		for _, alias := range model.ParseServiceModelAliases(m.Aliases) {
			models = append(models, geminiModelEntryJSON(alias))
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (h *Handler) handleGeminiModelGet(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(withEndpoint(r.Context(), geminiRouteBase))
	key := h.authKeyGemini(w, r)
	if key == nil {
		return
	}
	name := r.PathValue("name")
	if name == "" {
		name = strings.TrimPrefix(r.URL.Path, geminiRouteBase+"/")
	}
	name = strings.TrimPrefix(strings.TrimSpace(name), "models/")
	want := model.NormalizeServiceModelName(name)
	infos, err := h.geminiVisibleModels(r.Context(), key)
	if err != nil {
		writeGeminiError(w, http.StatusInternalServerError, msgInternalError)
		return
	}
	// 优先匹配规范名，再匹配别名；命中别名时返回与列表一致的别名原文条目。
	for _, m := range infos {
		if model.NormalizeServiceModelName(m.Name) == want {
			httpx.WriteJSON(w, http.StatusOK, geminiModelEntryJSON(m.Name))
			return
		}
	}
	for _, m := range infos {
		for _, alias := range model.ParseServiceModelAliases(m.Aliases) {
			if model.NormalizeServiceModelName(alias) == want {
				httpx.WriteJSON(w, http.StatusOK, geminiModelEntryJSON(alias))
				return
			}
		}
	}
	writeGeminiError(w, http.StatusNotFound, "model not found")
}

// --- 生成主管线（:generateContent / :streamGenerateContent） ---

// parseGeminiModelAction 从 /v1beta/models/{model}:{action} 解析下游模型名与是否流式。
func parseGeminiModelAction(r *http.Request) (modelName string, isStream bool, status int, errMsg string) {
	p := r.PathValue("path")
	if p == "" {
		p = strings.TrimPrefix(r.URL.Path, geminiRouteBase+"/")
	}
	idx := strings.LastIndex(p, ":")
	if idx < 0 {
		return "", false, http.StatusBadRequest, "model action is required, expected <model>:generateContent or <model>:streamGenerateContent"
	}
	name := strings.TrimPrefix(strings.TrimSpace(p[:idx]), "models/")
	if name == "" {
		return "", false, http.StatusBadRequest, "model name is required"
	}
	action := p[idx+1:]
	switch action {
	case "generateContent":
		return name, false, 0, ""
	case "streamGenerateContent":
		return name, true, 0, ""
	default:
		return "", false, http.StatusNotFound, "unsupported action: " + action
	}
}

// handleGeminiModels 是 Gemini 生成入口（POST /v1beta/models/{model}:{action}）主管线。
func (h *Handler) handleGeminiModels(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(withEndpoint(r.Context(), geminiRouteBase))
	start := time.Now()

	modelName, isStream, stCode, errMsg := parseGeminiModelAction(r)
	if errMsg != "" {
		writeGeminiError(w, stCode, errMsg)
		return
	}

	// 非 alt=sse 的流式请求在最外层包 SSE → JSON 数组适配器；必须在尾帧门之下、
	// 且只在 forward 正常汇合后显式 Finish（不 defer，避免提前闭合或给错误体补括号）。
	altSSE := !isStream || r.URL.Query().Get("alt") == "sse"
	var arrW *sseToJSONArrayWriter
	if !altSSE {
		arrW = newSSEToJSONArrayWriter(w)
		w = arrW
	}
	w, r = withTerminalGate(w, r)

	key := h.authKeyGemini(w, r)
	if key == nil {
		return
	}

	rawBody, err := h.readRequestBody(r)
	if err != nil {
		if errors.Is(err, httpx.ErrBodyTooLarge) {
			writeGeminiError(w, http.StatusRequestEntityTooLarge, msgBodyTooLarge)
			return
		}
		writeGeminiError(w, http.StatusBadRequest, msgReadRequestBody)
		return
	}
	var reqMap map[string]any
	if err := json.Unmarshal(rawBody, &reqMap); err != nil || reqMap == nil {
		writeGeminiError(w, http.StatusBadRequest, msgInvalidJSON)
		return
	}
	// 前置仅做模型解析/配额估算与轮次统计：用宽松转换接受多候选或纯非文本媒体 part，
	// 绝不改变直通 rawBody；真正走桥接时在 geminiOpenAIConversionAttempt 内再做严格校验。
	openAIBody, err := geminiRequestToOpenAIWithOptions(modelName, rawBody, false)
	if err != nil {
		writeGeminiError(w, http.StatusBadRequest, err.Error())
		return
	}
	openAIBody["stream"] = isStream
	// 轮次判定传 OpenAI 形状 body（extractUserText 只识别 messages 格式）。
	recordTurnInfo(r.Context(), r, key.ID, KindChat, openAIBody)

	resolved, rewrittenBody, ok := h.prepareForward(w, r, key, openAIBody, KindChat, model.ModelTypeGemini)
	if !ok {
		return
	}
	var resolvedOpenAIBody map[string]any
	if err := json.Unmarshal(rewrittenBody, &resolvedOpenAIBody); err != nil || resolvedOpenAIBody == nil {
		writeGeminiError(w, http.StatusInternalServerError, msgInternalError)
		return
	}
	resolvedOpenAIBody["stream"] = isStream

	qst, ok := h.admitQuota(w, r, key, resolved, resolvedOpenAIBody, KindChat)
	if !ok {
		return
	}
	r = r.WithContext(withQuotaState(r.Context(), qst))
	defer qst.refundUnsettled()

	st, ok := h.admitKeyRateLimit(w, r, key, resolved, resolvedOpenAIBody, KindChat)
	if !ok {
		return
	}
	r = r.WithContext(withRateLimitState(r.Context(), st))
	defer st.refundUnsettled()

	// 12. 护栏 pre_call：mask 或控制键剥离后重建 rawBody 与桥接 openAIBody。
	pre, ok := h.runGeminiPreCall(w, r, key, resolved, reqMap, rawBody, resolvedOpenAIBody, modelName, isStream)
	if !ok {
		return
	}

	// 13. 分派与 guardrailSink：sink 挂在已包好的 writer（terminalGate）之外，
	// Commit 完成 post_call、延迟记账与终态门释放后才允许 arrW.Finish 闭合 JSON 数组。
	finishJSONArray := func(ok bool) {
		if arrW == nil {
			return
		}
		// 只有正常完成、2xx 且未发生任何尾帧门/数组写出异常时才补闭合 "]"；异常一律不伪造完整数组。
		if ok && arrW.statusCode >= http.StatusOK && arrW.statusCode < http.StatusMultipleChoices &&
			!geminiTerminalGateAborted(r.Context()) && arrW.writeErr == nil {
			arrW.Finish()
		} else {
			arrW.Abort()
		}
	}
	if h.guardrails == nil {
		ok := h.forwardGeminiWithFallback(w, r, key, resolved, pre.rawBody, pre.openAIBody, modelName, isStream, start)
		finishJSONArray(ok)
		return
	}
	sink := newGuardrailSink(w, h.guardrails, pre.meta)
	sink.ctx = r.Context()
	sink.SetDetokenizer(h.guardrails.DetokenizerFor(r.Context(), pre.meta, pre.producedTokens))
	sink.writeError = writeGeminiGuardrailError
	forwardOK := h.forwardGeminiWithFallback(sink, r, key, resolved, pre.rawBody, pre.openAIBody, modelName, isStream, start)
	if !forwardOK && isStream && sink.aborted {
		// 流式中途异常已 Abort 时，commitStream 直接按 statusOr() 提交推迟记账并 release：
		// 二次 Abort 会把 buffer 的 statusCode 清零（statusOr() 回落 200），已下发的直通流也可能仍是 200。
		if !sink.headerSent {
			// 客户端尚未收到任何字节：清 rewriter 后补写 502 Gemini 错误信封，
			// 使 sink.statusCode 与 sink.statusOr() 固定为 502，Commit 落账与下发状态一致。
			writeGeminiErrorAfterAbort(sink, nil, http.StatusBadGateway, msgUpstreamStreamReadError)
		} else if isSuccessStatus(sink.statusOr()) {
			// 客户端已收到流头/字节：不补写 JSON 污染流，只把状态码拨正为 502 供 Commit 落账。
			sink.statusCode = http.StatusBadGateway
		}
	}
	commitErr := sink.Commit(newGeminiResponseSurface)
	if commitErr != nil && errors.Is(commitErr, errQuotaUnavailable) {
		if isStream {
			logger.Warn("deferred usage accounting failed on stream", "error", commitErr)
		} else {
			h.writeUsageRecordError(w, r, commitErr)
		}
	}
	status := sink.statusOr()
	finishJSONArray(forwardOK && commitErr == nil && !sink.aborted &&
		status >= http.StatusOK && status < http.StatusMultipleChoices)
}

// geminiRequestToOpenAIWithOptions 在严格桥接转换之外提供前置估算专用的宽松模式：
// strictBridge=false 要求 contents 为非空数组，忽略 candidateCount 限制；当内容全是桥接不支持的非文本 part
// 导致非 system 消息为空时，补一条仅供 token 估算与轮次统计的占位 user 消息，不影响上游直通 body。
func geminiRequestToOpenAIWithOptions(modelName string, rawBody []byte, strictBridge bool) (map[string]any, error) {
	if strictBridge {
		return geminiRequestToOpenAI(modelName, rawBody)
	}
	var req map[string]any
	if err := json.Unmarshal(rawBody, &req); err != nil || req == nil {
		return geminiRequestToOpenAI(modelName, rawBody)
	}
	contents, ok := req["contents"].([]any)
	if !ok {
		return nil, errors.New("contents is required")
	}
	if len(contents) == 0 {
		return nil, errors.New("contents must not be empty")
	}
	if gc, ok := req["generationConfig"].(map[string]any); ok && gc != nil {
		gcCopy := make(map[string]any, len(gc))
		for k, v := range gc {
			gcCopy[k] = v
		}
		delete(gcCopy, "candidateCount")
		req["generationConfig"] = gcCopy
	}
	relaxedRaw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal relaxed gemini request: %w", err)
	}
	out, err := geminiRequestToOpenAI(modelName, relaxedRaw)
	if err == nil {
		return out, nil
	}
	if err.Error() != "contents must not be empty" {
		return nil, err
	}
	relaxedContents := make([]any, 0, len(contents)+1)
	relaxedContents = append(relaxedContents, contents...)
	relaxedContents = append(relaxedContents, map[string]any{
		"role":  "user",
		"parts": []any{map[string]any{"text": "[non-text gemini content]"}},
	})
	req["contents"] = relaxedContents
	placeholderRaw, mErr := json.Marshal(req)
	if mErr != nil {
		return nil, fmt.Errorf("marshal placeholder gemini request: %w", mErr)
	}
	return geminiRequestToOpenAI(modelName, placeholderRaw)
}

// geminiTerminalGateAborted 报告请求上下文上的尾帧门是否执行过 Abort。
func geminiTerminalGateAborted(ctx context.Context) bool {
	g := terminalGateFromContext(ctx)
	return g != nil && g.aborted
}

// geminiPreCallResult 是 pre_call 之后的转发材料与响应侧复用的 Meta。
type geminiPreCallResult struct {
	rawBody        []byte
	openAIBody     map[string]any
	meta           guardrail.Meta
	producedTokens int
}

// runGeminiPreCall 在 prepareForward、配额与限流准入之后、forwardGeminiWithFallback 之前执行。
// ok=false 表示已写出 Gemini 错误响应，调用方必须直接 return（不得调用 arrW.Finish）。
func (h *Handler) runGeminiPreCall(
	w http.ResponseWriter,
	r *http.Request,
	key *model.APIKey,
	primary *model.Resolved,
	reqBody map[string]any,
	rawBody []byte,
	resolvedOpenAIBody map[string]any,
	modelName string,
	isStream bool,
) (geminiPreCallResult, bool) {
	out := geminiPreCallResult{rawBody: rawBody, openAIBody: resolvedOpenAIBody}
	if h.guardrails == nil {
		return out, true
	}

	sessionID := sessionIDFrom(r, reqBody)
	if s, ok := reqBody["sessionId"].(string); ok && s != "" {
		sessionID = s
	}
	meta := guardrail.Meta{
		RequestID:        guardrailRequestID(w),
		Route:            "gemini.generate",
		Event:            guardrail.EventPreCall,
		InputType:        "request",
		Stream:           isStream,
		APIKeyID:         key.ID,
		UserID:           key.UserID,
		GroupID:          key.GroupID,
		Model:            primary.ModelID,
		ServiceModelName: primary.ServiceModelName,
		ServiceModelID:   primary.ServiceModelID,
		Guardrails:       namedGuardrailsFromBody(reqBody),
		SessionID:        sessionID,
	}
	out.meta = meta

	// 剥离控制键只改 reqBody map，不改入站 rawBody 字节；必须与 mask 结果一起重建。
	stripped := guardrail.StripGuardrailMetadata(reqBody)
	if guardrail.StripSessionIDMetadata(reqBody) {
		stripped = true
	}
	surface := guardrail.NewGeminiRequestSurface(reqBody)
	defer submitGuardrailRequestLogCopy(h.guardrails, meta, reqBody)

	dec, err := h.guardrails.Before(r.Context(), surface, meta)
	if err != nil {
		status, _, message := guardrailErrorResponse(err)
		logger.Warn("guardrail pre_call failed",
			"error", err, "request_id", meta.RequestID, "route", meta.Route, "status", status)
		emitGuardrailEngineError(meta, err)
		if !isStream {
			setGuardrailOutcomeHeader(w.Header(), guardrail.ActionError)
		}
		writeGeminiError(w, status, message)
		return geminiPreCallResult{}, false
	}

	setGuardrailNamesHeader(w.Header(), dec)
	emitGuardrailDecisionEvents(meta, dec)
	if !isStream && dec != nil {
		setGuardrailOutcomeHeader(w.Header(), dec.Action)
	}

	if dec != nil && dec.Action == guardrail.ActionBlock {
		writeGeminiError(w, http.StatusBadRequest, guardrailBlockedMessage(dec))
		return geminiPreCallResult{}, false
	}
	if dec != nil && dec.Action == guardrail.ActionError {
		logger.Warn("guardrail pre_call unavailable, failing closed",
			"request_id", meta.RequestID, "route", meta.Route,
			"guardrail", firstGuardrailName(dec))
		emitGuardrailEvent(event.TypeGuardrailError, guardrailEventFields{
			requestID:     meta.RequestID,
			guardrailName: firstGuardrailName(dec),
			kind:          firstGuardrailKind(dec),
			stage:         string(guardrail.EventPreCall),
			model:         meta.Model,
			errorType:     errorTypeEvaluateFailed,
		})
		if !isStream {
			setGuardrailOutcomeHeader(w.Header(), guardrail.ActionError)
		}
		writeGeminiError(w, http.StatusServiceUnavailable,
			fmt.Sprintf("%s: %s", msgGuardrailUnavailable, firstGuardrailName(dec)))
		return geminiPreCallResult{}, false
	}

	masked := dec != nil && dec.Action == guardrail.ActionMask
	if masked {
		if err := guardrail.ApplyDecision(surface, dec); err != nil {
			logger.Error("guardrail pre_call rewrite rejected",
				"error", err, "request_id", meta.RequestID)
			emitGuardrailEvent(event.TypeGuardrailError, guardrailEventFields{
				requestID: meta.RequestID, stage: string(guardrail.EventPreCall),
				model: meta.Model, errorType: errorTypeRewriteFailed,
			})
			if !isStream {
				setGuardrailOutcomeHeader(w.Header(), guardrail.ActionError)
			}
			writeGeminiError(w, http.StatusBadRequest, msgGuardrailRewriteError)
			return geminiPreCallResult{}, false
		}
	}

	if masked || stripped {
		newRaw, err := surface.Bytes()
		var rb map[string]any
		if err == nil && len(newRaw) > 0 {
			rb, err = geminiRequestToOpenAIWithOptions(modelName, newRaw, false)
		}
		// 安全红线：mask/strip 后重转失败绝不回退未脱敏的 resolvedOpenAIBody（防 PII 泄漏）。
		if err != nil || rb == nil {
			if err == nil {
				err = errors.New("guardrail gemini conversion produced no body")
			}
			logger.Error("guardrail gemini body rebuild rejected",
				"error", err, "request_id", meta.RequestID)
			emitGuardrailEvent(event.TypeGuardrailError, guardrailEventFields{
				requestID: meta.RequestID, stage: string(guardrail.EventPreCall),
				model: meta.Model, errorType: errorTypeRewriteFailed,
			})
			if !isStream {
				setGuardrailOutcomeHeader(w.Header(), guardrail.ActionError)
			}
			writeGeminiError(w, http.StatusBadRequest, msgGuardrailRewriteError)
			return geminiPreCallResult{}, false
		}
		rb["stream"] = isStream
		enforceMaxTokens(rb, key.MaxTokens)
		capOutputBudgetByModel(rb, primary)
		rb["model"] = primary.ModelID
		out.rawBody = newRaw
		out.openAIBody = rb
	}

	out.producedTokens = decisionProducedTokens(dec)
	return out, true
}

// newGeminiResponseSurface 是 Gemini 非流式响应侧 Surface 的构造器。
// 非 JSON、非对象或无 candidates 数组一律返回 (nil, nil)，由 sink 原样放行而不误报 500。
func newGeminiResponseSurface(b []byte) (guardrail.Surface, error) {
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m == nil {
		return nil, nil
	}
	if _, ok := m["candidates"].([]any); !ok {
		return nil, nil
	}
	return guardrail.NewGeminiResponseSurface(m), nil
}

// writeGeminiGuardrailError 把 sink 的 post_call 阻断/失败响应写成 Gemini 官方错误信封。
func writeGeminiGuardrailError(w http.ResponseWriter, status int, d guardrailErrorDetail) {
	writeGeminiError(w, status, d.Message)
}

// forwardGeminiWithFallback 在 Gemini 入口按 L1 重试 → L3 fallback 的顺序尝试候选模型。
// 返回 completedOK=true 表示最终交付给客户端的结果正常完成且未以错误收尾。
//
// 不变式：只要已经向客户端写出过字节，就绝不换模型（流式换模型会产生两个起始事件）。
func (h *Handler) forwardGeminiWithFallback(
	w http.ResponseWriter,
	r *http.Request,
	key *model.APIKey,
	primary *model.Resolved,
	rawBody []byte,
	openAIBody map[string]any,
	modelName string,
	isStream bool,
	start time.Time,
) bool {
	ctx := r.Context()
	chain, ferr := h.fallbackChainFor(ctx, key, primary, openAIBody, KindChat, model.ModelTypeGemini)
	if ferr != nil {
		h.writeUsageRecordError(w, r, ferr)
		return false
	}
	tried := map[uint]bool{}
	sel := &fallbackSelection{}
	st := rateLimitStateFromContext(ctx)
	reserved := int64(0)
	if st != nil {
		reserved = st.reserve()
	}
	quotaTarget := attemptQuotaTarget{primary: primary, estimate: reserveTokenEstimateFor(KindChat, openAIBody)}

	for attempt := 0; ; attempt++ {
		target, quotaErr := h.nextAttemptTarget(ctx, chain, tried, sel, reserved, quotaTarget)
		if quotaErr != nil {
			h.writeUsageRecordError(w, r, quotaErr)
			return false
		}
		if target == nil {
			if !sel.attempted && sel.quotaSkipped {
				h.writeIngressQuotaExceeded(w, r, key, primary, sel.quotaStatus)
				return false
			}
			if !sel.attempted && sel.rateLimited {
				h.writeRateLimitExceeded(w, r, msgUpstreamRateLimit, sel.effectiveRetryAfter())
				return false
			}
			writeGeminiErrorAfterAbort(w, nil, http.StatusBadGateway, msgUpstreamConnect)
			return false
		}
		sel.attempted = true
		callback.ObserveAttempt(ctx)
		requestlog.RecordProviderModel(ctx, target.ProviderModelID)
		setFallbackHeader(w, primary, target)
		canFallback := h.nextFallbackWritable(chain, tried)

		attemptCtx := provider.WithRetryBudget(ctx, target.Compat.MaxRetries)
		if fallbackEnabled(target) || breakerEnabled(target) {
			attemptCtx = provider.WithDeferredUpstreamError(attemptCtx)
		}

		var outcome attemptOutcome
		attemptOK := false
		if target.ModelType == model.ModelTypeGemini {
			outcome, attemptOK = h.geminiPassthroughAttempt(w, r, attemptCtx, key, target, rawBody, openAIBody,
				primary.ServiceModelName, isStream, start, canFallback)
		} else {
			// 浅拷贝避免原地污染共享 openAIBody（供后续尝试或限流/配额上下文复用）。
			bodyMap := make(map[string]any, len(openAIBody))
			for k, v := range openAIBody {
				bodyMap[k] = v
			}
			// 换模型时按目标模型重新收敛输出预算：不同模型的窗口与上限不同。
			if isFallbackTarget(primary, target) {
				rewritten := h.rewriteBodyForTarget(bodyMap, key, target)
				if rewritten == nil {
					logger.Error("gemini fallback body rewrite failed",
						"error", "rewrite returned nil", "model", target.ModelID)
					writeGeminiErrorAfterAbort(w, nil, http.StatusInternalServerError, msgInternalError)
					return false
				}
				bodyMap = nil
				if err := json.Unmarshal(rewritten, &bodyMap); err != nil || bodyMap == nil {
					logger.Error("gemini fallback body unmarshal failed",
						"error", err, "model", target.ModelID)
					writeGeminiErrorAfterAbort(w, nil, http.StatusInternalServerError, msgInternalError)
					return false
				}
			}
			bodyMap["stream"] = isStream
			bodyBytes, mErr := json.Marshal(bodyMap)
			if mErr != nil {
				logger.Error("gemini bridge body marshal failed", "error", mErr, "model", target.ModelID)
				writeGeminiErrorAfterAbort(w, nil, http.StatusInternalServerError, msgInternalError)
				return false
			}
			outcome, attemptOK = h.geminiOpenAIConversionAttempt(w, r, attemptCtx, key, target, rawBody, bodyBytes,
				primary.ServiceModelName, isStream, start, canFallback)
		}

		h.observeAttempt(target, outcome)
		if outcome.shouldFallback() && canFallback {
			logger.Warn("gemini upstream unavailable, falling back",
				"model", target.ModelID, "status", outcome.failure.status,
				"error", outcome.failure.err, "attempt", attempt)
			if st != nil {
				st.refundUpstream()
			}
			continue
		}
		if outcome.err != nil && !outcome.committed {
			writeGeminiErrorAfterAbort(w, outcome.err, http.StatusBadGateway, msgUpstreamConnect)
		} else if outcome.failure != nil && !outcome.committed {
			status := outcome.failure.status
			if status == 0 {
				status = http.StatusBadGateway
			}
			writeGeminiErrorAfterAbort(w, outcome.failure.err, status, upstreamStatusMessageForFallback(outcome.failure.status))
		}
		if outcome.err != nil && outcome.committed {
			abortGuardrailSink(w, outcome.err)
		}
		return attemptOK && outcome.err == nil && outcome.failure == nil
	}
}

const (
	geminiPassthroughTimeout       = 5 * time.Minute
	geminiPassthroughStreamTimeout = 30 * time.Minute
	geminiStreamCopyBuffer         = 32 * 1024
)

// buildGeminiPassthroughBody 在原生直通 body 上只收敛 generationConfig.maxOutputTokens（只压不增，兼容 max_output_tokens 别名），
// 其余字段（contents / systemInstruction / tools / toolConfig / sessionId / thoughtSignature / 未知字段）原样保留。
// 不注入 model 或 stream：上游模型由 URL 路径决定，流式由 action 与 ?alt=sse 决定。
func buildGeminiPassthroughBody(inboundBody []byte, keyMaxTokens int, target *model.Resolved, openAIBody map[string]any) ([]byte, error) {
	var req map[string]any
	if err := json.Unmarshal(inboundBody, &req); err != nil {
		return nil, fmt.Errorf("parse gemini passthrough body: %w", err)
	}
	if req == nil {
		return nil, errors.New("gemini passthrough body must be a JSON object")
	}

	gc, _ := req["generationConfig"].(map[string]any)
	var orig float64
	if v, ok := gc["maxOutputTokens"].(float64); ok && v > 0 {
		orig = v
	} else if v, ok := gc["max_output_tokens"].(float64); ok && v > 0 {
		orig = v
	}

	limit := 0
	if keyMaxTokens > 0 {
		limit = keyMaxTokens
	}
	// 客户端提供了有效 orig 时才叠加模型输出上限；未提供 orig 时不因模型 MaxOutputTokens 主动补齐。
	if orig > 0 && target != nil && target.MaxOutputTokens > 0 {
		if ml := target.MaxOutputTokens; limit == 0 || ml < limit {
			limit = ml
		}
	}
	if limit > 0 && (orig <= 0 || orig > float64(limit)) {
		if gc == nil {
			gc = make(map[string]any, 1)
			req["generationConfig"] = gc
		}
		delete(gc, "max_output_tokens")
		gc["maxOutputTokens"] = limit
	}
	return json.Marshal(req)
}

// geminiUsageFromBody 从 Gemini 非流式响应体或 SSE data 载荷的顶层 usageMetadata 折算 provider.Usage。
func geminiUsageFromBody(body []byte) *provider.Usage {
	var parsed struct {
		Usage *struct {
			PromptTokenCount        int `json:"promptTokenCount"`
			CandidatesTokenCount    int `json:"candidatesTokenCount"`
			ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
			CachedContentTokenCount int `json:"cachedContentTokenCount"`
			TotalTokenCount         int `json:"totalTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.Usage == nil {
		return nil
	}
	return provider.NewGeminiUsage(
		parsed.Usage.PromptTokenCount,
		parsed.Usage.CandidatesTokenCount,
		parsed.Usage.ThoughtsTokenCount,
		parsed.Usage.CachedContentTokenCount,
		parsed.Usage.TotalTokenCount,
	)
}

// geminiStreamUsageObserver 旁路扫描上游 SSE 字节流里的 data: 行，持续记录最新非空 usageMetadata。
type geminiStreamUsageObserver struct {
	buf   []byte
	usage *provider.Usage
}

func (obs *geminiStreamUsageObserver) observe(p []byte) {
	obs.buf = append(obs.buf, p...)
	for {
		idx := bytes.IndexByte(obs.buf, '\n')
		if idx < 0 {
			return
		}
		line := strings.TrimSpace(strings.TrimSuffix(string(obs.buf[:idx]), "\r"))
		obs.buf = obs.buf[idx+1:]
		rest, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data := strings.TrimSpace(rest)
		if data == "" || data == "[DONE]" {
			continue
		}
		if u := geminiUsageFromBody([]byte(data)); u != nil {
			obs.usage = u
		}
	}
}

// writeGeminiUpstreamError 非 2xx 响应写出：严格判定为标准 Gemini 错误信封时原样透传，
// 其余一律包装成 Gemini 官方错误信封，避免 OpenAI/Anthropic 错误结构或 HTML 直接漏给客户端。
func writeGeminiUpstreamError(w http.ResponseWriter, status int, body []byte) {
	var top map[string]any
	_ = json.Unmarshal(body, &top)

	if top != nil {
		if errObj, ok := top["error"].(map[string]any); ok && errObj != nil {
			_, hasType := errObj["type"]
			_, okStatus := errObj["status"].(string)
			okCode := false
			switch errObj["code"].(type) {
			case float64, json.Number:
				okCode = true
			}
			if !hasType && okStatus && okCode {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write(body)
				return
			}
		}
	}

	msg := ""
	if top != nil {
		if errObj, ok := top["error"].(map[string]any); ok {
			if m, ok := errObj["message"].(string); ok {
				msg = m
			}
		}
		if msg == "" {
			if m, ok := top["message"].(string); ok {
				msg = m
			}
		}
	}
	if msg == "" {
		msg = fmt.Sprintf("upstream request failed with status %d", status)
	}
	if runes := []rune(msg); len(runes) > 1024 {
		msg = string(runes[:1024])
	}
	writeGeminiError(w, status, msg)
}

// geminiPassthroughAttempt 发起一次「Gemini 入口 × Gemini 原生上游」的同协议直通尝试。
// 返回的 bool 仅在正常完成且状态为 2xx、流式读写与用量记账均未出错时为 true。
func (h *Handler) geminiPassthroughAttempt(
	w http.ResponseWriter,
	r *http.Request,
	ctx context.Context,
	key *model.APIKey,
	target *model.Resolved,
	rawBody []byte,
	openAIBody map[string]any,
	downstreamName string,
	isStream bool,
	start time.Time,
	canFallback bool,
) (attemptOutcome, bool) {
	outBody, err := buildGeminiPassthroughBody(rawBody, key.MaxTokens, target, openAIBody)
	if err != nil {
		logger.Error("gemini passthrough body rewrite failed", "error", err, "model", target.ModelID, "downstream", downstreamName)
		writeGeminiError(w, http.StatusInternalServerError, msgInternalError)
		return attemptOutcome{committed: true}, false
	}

	url := provider.GeminiGenerateContentURL(target.URL, target.ModelID, isStream)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(outBody))
	if err != nil {
		logger.Error("build gemini passthrough request failed", "error", err, "model", target.ModelID)
		writeGeminiError(w, http.StatusBadGateway, msgUpstreamConnect)
		return attemptOutcome{committed: true}, false
	}
	req.Header.Set("Content-Type", "application/json")
	if isStream {
		req.Header.Set("Accept", "text/event-stream")
	}
	// 凭据头规则对齐 geminiAuthHeaders：仅在有密钥时写 x-goog-api-key，删除 Authorization，
	// 且不复制客户端入站的 x-goog-api-key / Authorization / Cookie；最后应用管理员自定义头。
	if target.APIKey != "" {
		req.Header.Set("x-goog-api-key", target.APIKey)
	}
	req.Header.Del("Authorization")
	provider.ApplyCustomHeaders(req, target.Compat.UpstreamHeaders)

	timeout := geminiPassthroughTimeout
	if isStream {
		timeout = geminiPassthroughStreamTimeout
	}
	am := h.beginAttemptMetrics(ctx, target, isStream)
	outcome := routemetrics.OutcomeFailure
	defer func() { am.finish(outcome) }()

	resp, err := provider.DoSSRFProtectedRequestWithRetry(req, timeout)
	if err != nil {
		outcome = attemptHealthOutcome(0, err, false, ctx)
		// 错误细节只进日志，不回显给调用方（避免泄漏内网地址/拓扑）。
		logger.Error("gemini upstream request error", "error", err, "model", target.ModelID)
		failure := classifyUpstreamError(ctx, 0, err)
		return attemptOutcome{failure: &failure, err: err}, false
	}
	defer resp.Body.Close()

	if resp.StatusCode >= http.StatusBadRequest && provider.IsRetryableStatus(resp.StatusCode) {
		// 可用性问题（429/5xx）：读出 body，canFallback 时交给外层换候选；否则记账后按 Gemini 错误信封写出。
		body, readErr := provider.ReadUpstreamBody(resp.Body)
		outcome = attemptHealthOutcome(resp.StatusCode, readErr, readErr == nil, ctx)
		failure := upstreamFailure{retryable: true, status: resp.StatusCode, err: readErr}
		if canFallback {
			return attemptOutcome{failure: &failure}, false
		}
		if readErr != nil {
			logger.Error("read gemini upstream error body failed", "error", readErr, "model", target.ModelID)
			writeGeminiError(w, http.StatusBadGateway, msgInvalidUpstreamResponse)
			return attemptOutcome{committed: true, failure: &failure}, false
		}
		if !h.respondAfterUsage(ctx, w, r, key, target, geminiUsageFromBody(body), resp.StatusCode, start, func() {
			writeGeminiUpstreamError(w, resp.StatusCode, body)
		}) {
			return attemptOutcome{committed: true, failure: &failure}, false
		}
		return attemptOutcome{committed: true, failure: &failure}, false
	}

	// 非流式（或流式请求遇到上游非 2xx）：非 2xx 归一化为 Gemini 错误信封，2xx 原样回传字节。
	if !isStream || resp.StatusCode >= http.StatusBadRequest {
		respBody, readErr := provider.ReadUpstreamBody(resp.Body)
		outcome = attemptHealthOutcome(resp.StatusCode, readErr, readErr == nil, ctx)
		if readErr != nil {
			logger.Error("read gemini upstream response failed", "error", readErr, "model", target.ModelID)
			writeGeminiError(w, http.StatusBadGateway, msgInvalidUpstreamResponse)
			return attemptOutcome{committed: true}, false
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			if !h.respondAfterUsage(ctx, w, r, key, target, geminiUsageFromBody(respBody), resp.StatusCode, start, func() {
				writeGeminiUpstreamError(w, resp.StatusCode, respBody)
			}) {
				return attemptOutcome{committed: true}, false
			}
			return attemptOutcome{committed: true}, false
		}
		// 非流式 2xx：先记账成功再写响应状态与原始响应体（不改 modelVersion，不塞 model）。
		var writeErr error
		if !h.respondAfterUsage(ctx, w, r, key, target, geminiUsageFromBody(respBody), http.StatusOK, start, func() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			var n int
			n, writeErr = w.Write(respBody)
			if writeErr == nil && n != len(respBody) {
				writeErr = io.ErrShortWrite
			}
		}) {
			return attemptOutcome{committed: true}, false
		}
		if writeErr != nil {
			return attemptOutcome{committed: true, err: writeErr}, false
		}
		return attemptOutcome{committed: true}, true
	}

	// 流式 2xx：先写 SSE 头与状态码（供 terminalGate 与外层 sseToJSONArrayWriter 识别 SSE 模式），
	// 逐块转发直到 EOF（不因 finishReason 提前 break，保留尾随元数据帧），同时旁路累积 usage。
	flusher, ok := w.(http.Flusher)
	if !ok {
		// 网关侧不支持流式，不归咎上游健康度。
		outcome = routemetrics.OutcomeNeutral
		writeGeminiError(w, http.StatusInternalServerError, msgStreamNotSupported)
		return attemptOutcome{committed: true}, false
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(resp.StatusCode)

	out := observeFirstWrite(w, am)
	obs := &geminiStreamUsageObserver{}
	buf := make([]byte, geminiStreamCopyBuffer)
	var streamErr error
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if _, writeErr := out.Write(chunk); writeErr != nil {
				streamErr = writeErr
				break
			}
			flusher.Flush()
			obs.observe(chunk)
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				streamErr = readErr
			}
			break
		}
	}
	outcome = attemptHealthOutcome(resp.StatusCode, streamErr, streamErr == nil, ctx)
	if streamErr != nil {
		// 上游非 EOF 提前断流或向下游写失败：先丢弃尾帧门扣住的成功尾帧与 sink 缓冲，
		// 确保后续记账/Release 不会放出尾帧或触发成功回调，再按 502 失败状态记账与结算限流。
		// 流式可能已下发部分数据，这里只中止并记账，不补写 JSON 错误体。
		abortGuardrailSink(w, streamErr)
		if g := terminalGateFromContext(ctx); g != nil {
			g.Abort()
		}
		if s, ok := w.(*guardrailSink); ok {
			// Commit 按 sink.statusOr() 提交推迟记账：显式置失败状态码避免仍按 200 落账。
			s.statusCode = http.StatusBadGateway
		}
		h.logUsageDeferred(ctx, w, key, target, obs.usage, http.StatusBadGateway, start)
		// 如实记录 failure/err，通知外层丢弃缓冲且不闭合数组。
		failure := classifyUpstreamError(ctx, 0, streamErr)
		return attemptOutcome{committed: true, failure: &failure, err: streamErr}, false
	}
	usageErr := h.logUsageDeferred(ctx, w, key, target, obs.usage, resp.StatusCode, start)
	if usageErr != nil || geminiTerminalGateAborted(ctx) {
		return attemptOutcome{committed: true}, false
	}
	return attemptOutcome{committed: true}, true
}

// geminiOpenAIConversionAttempt 发起一次「Gemini 入口 × OpenAI 兼容上游」的桥接尝试。
// 桥接前先按原始 Gemini rawBody 做严格校验（candidateCount<=1 且存在可转换的非 system 消息），
// 防止前置宽松估算结果把多候选或非文本媒体静默降级。
func (h *Handler) geminiOpenAIConversionAttempt(
	w http.ResponseWriter,
	r *http.Request,
	ctx context.Context,
	key *model.APIKey,
	target *model.Resolved,
	rawGeminiBody []byte,
	openAIBodyBytes []byte,
	downstreamName string,
	isStream bool,
	start time.Time,
	canFallback bool,
) (attemptOutcome, bool) {
	if _, err := geminiRequestToOpenAIWithOptions(target.ModelID, rawGeminiBody, true); err != nil {
		writeGeminiError(w, http.StatusBadRequest, err.Error())
		return attemptOutcome{committed: true}, false
	}
	p := provider.GetProvider(target.ModelType)
	customHeaders := target.Compat.UpstreamHeaders

	if isStream {
		if _, ok := w.(http.Flusher); !ok {
			writeGeminiError(w, http.StatusInternalServerError, msgStreamNotSupported)
			return attemptOutcome{committed: true}, false
		}
		bw := newGeminiBridgeStreamWriter(w)
		am := h.beginAttemptMetrics(ctx, target, true)
		outcome := routemetrics.OutcomeFailure
		defer func() { am.finish(outcome) }()
		result, statusCode, err := p.ChatCompletionStream(
			ctx, target.APIKey, target.URL, target.ModelID, openAIBodyBytes, observeFirstWrite(bw, am), bw, customHeaders,
		)
		outcome = attemptHealthOutcome(statusCode, err, err == nil, ctx)
		if err != nil {
			failure := classifyUpstreamError(ctx, statusCode, err)
			if bw.Wrote() {
				logger.Error("gemini upstream stream error after output", "error", err, "model", target.ModelID)
				if !clientStreamStarted(w) {
					// buffer sink 尚未向客户端下发头：Abort 后可补写 502。
					writeGeminiErrorAfterAbort(w, err, http.StatusBadGateway, msgUpstreamConnect)
					h.logUsageDeferred(ctx, w, key, target, streamResultUsage(result), http.StatusBadGateway, start)
					return attemptOutcome{committed: true, failure: &failure}, false
				}
				// 客户端已看到部分事件：只 abort 与记账，不补发错误信封。
				abortGuardrailSink(w, err)
				h.logUsageDeferred(ctx, w, key, target, streamResultUsage(result), http.StatusBadGateway, start)
				return attemptOutcome{committed: true, failure: &failure}, false
			}
			if statusErr := deferredClientStatusError(err); statusErr != nil {
				h.logUsageDeferred(ctx, w, key, target, nil, statusErr.StatusCode, start)
				writeGeminiErrorAfterAbort(w, err, statusErr.StatusCode,
					geminiUpstreamErrorMessage(statusErr.Body, statusErr.StatusCode))
				return attemptOutcome{committed: true, failure: &failure}, false
			}
			logger.Error("gemini upstream stream error", "error", err, "model", target.ModelID)
			return attemptOutcome{failure: &failure, err: err}, false
		}
		if statusCode >= http.StatusBadRequest && !bw.Wrote() {
			failure := upstreamFailure{retryable: provider.IsRetryableStatus(statusCode), status: statusCode}
			if failure.retryable && canFallback {
				return attemptOutcome{failure: &failure}, false
			}
			h.logUsageDeferred(ctx, w, key, target, streamResultUsage(result), statusCode, start)
			writeGeminiError(w, statusCode, geminiUpstreamErrorMessage(bw.errBody, statusCode))
			return attemptOutcome{committed: true, failure: &failure}, false
		}
		bw.Finish()
		usageErr := h.logUsageDeferred(ctx, w, key, target, streamResultUsage(result), statusCode, start)
		if bw.writeErr != nil {
			return attemptOutcome{committed: true, err: bw.writeErr}, false
		}
		if usageErr != nil || geminiTerminalGateAborted(ctx) ||
			statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
			return attemptOutcome{committed: true}, false
		}
		return attemptOutcome{committed: true}, true
	}

	am := h.beginAttemptMetrics(ctx, target, false)
	outcome := routemetrics.OutcomeFailure
	defer func() { am.finish(outcome) }()
	result, statusCode, err := p.ChatCompletion(
		ctx, target.APIKey, target.URL, target.ModelID, openAIBodyBytes, customHeaders,
	)
	outcome = attemptHealthOutcome(statusCode, err, err == nil, ctx)
	if err != nil {
		failure := classifyUpstreamError(ctx, statusCode, err)
		logger.Error("gemini upstream request error", "error", err, "model", target.ModelID)
		return attemptOutcome{failure: &failure, err: err}, false
	}
	if statusCode != http.StatusOK {
		failure := upstreamFailure{retryable: provider.IsRetryableStatus(statusCode), status: statusCode}
		if failure.retryable && canFallback {
			return attemptOutcome{failure: &failure}, false
		}
		var errBody []byte
		if result != nil {
			errBody = result.Body
		}
		if !h.respondAfterUsage(ctx, w, r, key, target, completionResultUsage(result), statusCode, start, func() {
			writeGeminiError(w, statusCode, geminiUpstreamErrorMessage(errBody, statusCode))
		}) {
			return attemptOutcome{committed: true, failure: &failure}, false
		}
		return attemptOutcome{committed: true, failure: &failure}, false
	}
	body, convErr := openAIToGeminiResponse(result.Body)
	if convErr != nil {
		if !h.respondAfterUsage(ctx, w, r, key, target, completionResultUsage(result), http.StatusBadGateway, start, func() {
			writeGeminiError(w, http.StatusBadGateway, msgInvalidUpstreamResponse)
		}) {
			return attemptOutcome{committed: true}, false
		}
		return attemptOutcome{committed: true}, false
	}

	var writeErr error
	if !h.respondAfterUsage(ctx, w, r, key, target, completionResultUsage(result), http.StatusOK, start, func() {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		var n int
		n, writeErr = w.Write(body)
		if writeErr == nil && n != len(body) {
			writeErr = io.ErrShortWrite
		}
	}) {
		return attemptOutcome{committed: true}, false
	}
	if writeErr != nil {
		return attemptOutcome{committed: true, err: writeErr}, false
	}
	return attemptOutcome{committed: true}, true
}

// geminiUpstreamErrorMessage 从上游错误体提取 error.message（其次顶层 message），
// 提取不到回退 upstreamStatusMessage(statusCode) 英文文案；message 截断至 1024 字符防超长。
func geminiUpstreamErrorMessage(body []byte, statusCode int) string {
	if len(body) > 0 {
		var parsed struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &parsed); err == nil {
			msg := ""
			if parsed.Error != nil && parsed.Error.Message != "" {
				msg = parsed.Error.Message
			} else if parsed.Message != "" {
				msg = parsed.Message
			}
			if msg != "" {
				runes := []rune(msg)
				if len(runes) > 1024 {
					msg = string(runes[:1024])
				}
				return msg
			}
		}
	}
	return upstreamStatusMessage(statusCode)
}
