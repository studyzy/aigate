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

// 本文件实现语音合成入口 POST /v1/audio/speech 与无版本别名 POST /audio/speech：
// 鉴权 → 读取解析请求体 → 模型解析 → 协议守卫（只接受 openai-speech）→ 配额准入 →
// 限流准入 → 上游转发 → 记账。转发按每次 attempt 的 target 当前生效价目决定
// 是否强制注入 stream_format=sse 以换取用量；SSE 走尾帧门，二进制音频流失败告警。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tencentcloud/aigate/internal/logger"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tencentcloud/aigate/internal/callback"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/routemetrics"
)

// speechEndpoint 是语音合成入口的用量行 Endpoint 标签（别名路由共用规范路径）。
const speechEndpoint = "/v1/audio/speech"

// speechRequestFields 是从请求体抽取的路由与计量辅助字段；不做其它参数值校验。
type speechRequestFields struct {
	// input 是待合成文本（缺失或非字符串按空串）。
	input string
	// responseFormat 是调用方指定的 response_format（缺省空串，由 provider 归一为 mp3）。
	responseFormat string
	// speed 是语速；省略等价 1.0，显式传入但非数值或不在 [0.25, 4.0] 视为无效。
	speed      float64
	speedValid bool
	// streamFormatPresent 表示请求体顶层出现 stream_format 键（任意值均视为调用方已指定）。
	streamFormatPresent bool
}

// extractSpeechRequestFields 从已解析的请求体抽取语音合成辅助字段。
func extractSpeechRequestFields(reqBody map[string]any) speechRequestFields {
	f := speechRequestFields{speed: 1.0, speedValid: true}
	if s, ok := reqBody["input"].(string); ok {
		f.input = s
	}
	if s, ok := reqBody["response_format"].(string); ok {
		f.responseFormat = s
	}
	if raw, present := reqBody["speed"]; present {
		f.speedValid = false
		if v, ok := raw.(float64); ok && v >= 0.25 && v <= 4.0 {
			f.speed = v
			f.speedValid = true
		}
	}
	_, f.streamFormatPresent = reqBody["stream_format"]
	return f
}

// speechInputCharacters 按最终记账 target 的 provider 计数输入字符：openai 取含空白的
// Unicode 码点数；其它 provider 忽略空白后计数。
func speechInputCharacters(input, providerName string) int {
	if providerName == "openai" {
		return utf8.RuneCountInString(input)
	}
	n := 0
	for _, r := range input {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

// currentSpeechPrice 取上游模型当前生效的 token 计价价目快照（effective_at <= now 的最新一条，
// 忽略自定义计价快照，与 billing 选价口径一致）。无生效价目返回 ok=false；读取失败只告警。
func (h *Handler) currentSpeechPrice(ctx context.Context, providerModelID uint) (model.AIModelPrice, bool) {
	snapshots, err := h.store.ListProviderModelPriceSnapshots(ctx, providerModelID)
	if err != nil {
		logger.Warn("load speech price snapshot failed",
			"error", err, "provider_model_id", providerModelID)
		return model.AIModelPrice{}, false
	}
	now := time.Now()
	for _, snap := range snapshots {
		p := snap.Price
		if p.PricingMode != "" {
			continue
		}
		if !p.EffectiveAt.After(now) {
			return p, true
		}
	}
	return model.AIModelPrice{}, false
}

// speechForceUsageSSE 判定是否向该 target 注入 stream_format=sse：调用方未指定 stream_format，
// 且该 target 当前价目为 token 口径（无字符价）并声明了任一 token 价。
func speechForceUsageSSE(price model.AIModelPrice, hasPrice, streamFormatPresent bool) bool {
	if !hasPrice || streamFormatPresent {
		return false
	}
	if price.BaseInputCharacterNanos != 0 {
		return false
	}
	return price.BaseInputNanos > 0 || price.BaseOutputNanos > 0 ||
		price.BaseInputAudioNanos > 0 || price.BaseOutputAudioNanos > 0
}

// speechDefaultMediaType 把 response_format 映射为默认媒体类型（缺省/未知回退 audio/mpeg）。
func speechDefaultMediaType(responseFormat string) string {
	switch strings.ToLower(strings.TrimSpace(responseFormat)) {
	case "", "mp3":
		return "audio/mpeg"
	case "pcm":
		return "audio/pcm"
	case "wav":
		return "audio/wav"
	case "opus":
		return "audio/opus"
	case "flac":
		return "audio/flac"
	case "aac":
		return "audio/aac"
	default:
		return "audio/mpeg"
	}
}

// handleSpeech 处理 POST /v1/audio/speech 与 POST /audio/speech。
func (h *Handler) handleSpeech(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(withEndpoint(r.Context(), speechEndpoint))
	start := time.Now()

	// 1. 密钥鉴权。
	key := h.authKey(w, r)
	if key == nil {
		return
	}

	// 2. 读取并解析请求体。
	body, err := h.readRequestBody(r)
	if err != nil {
		if errors.Is(err, httpx.ErrBodyTooLarge) {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, msgBodyTooLarge)
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, msgReadRequestBody)
		return
	}
	var reqBody map[string]any
	if err := json.Unmarshal(body, &reqBody); err != nil || reqBody == nil {
		httpx.WriteError(w, http.StatusBadRequest, msgInvalidJSON)
		return
	}

	// 3. 模型解析（语音入口只认 openai-speech 候选）。
	resolved, ok := h.resolveAndCheckQuota(w, r, key, reqBody, KindSpeech, protocol.TypeOpenAISpeech)
	if !ok {
		return
	}

	// 4. 协议守卫：语音合成入口只接受语音合成族的上游模型（候选过滤之外的第二道防线）。
	if !provider.IsSpeechModelType(resolved.ModelType) {
		httpx.WriteError(w, http.StatusBadRequest, fmt.Sprintf(msgNotSpeechModel, resolved.ModelType))
		return
	}

	fields := extractSpeechRequestFields(reqBody)

	// 5. 配额准入（预占）：body 定型之后、限流准入之前。
	qst, ok := h.admitQuota(w, r, key, resolved, reqBody, KindSpeech)
	if !ok {
		return
	}
	r = r.WithContext(withQuotaState(r.Context(), qst))
	defer qst.refundUnsettled(r.Context())

	// 6. 限流准入。
	st, ok := h.admitKeyRateLimit(w, r, key, resolved, reqBody, KindSpeech)
	if !ok {
		return
	}
	r = r.WithContext(withRateLimitState(r.Context(), st))
	defer st.refundUnsettled(r.Context())

	// 7. 尾帧门：SSE 扣住最后一个完整事件直到记账成功；二进制音频直通。
	w, r = withTerminalGate(w, r)
	h.forwardSpeech(w, r, key, resolved, reqBody, body, fields, start)
}

// forwardSpeech 在语音合成入口按 L1 重试 → L3 fallback 的顺序尝试候选。
func (h *Handler) forwardSpeech(
	w http.ResponseWriter,
	r *http.Request,
	key *model.APIKey,
	primary *model.Resolved,
	reqBody map[string]any,
	body []byte,
	fields speechRequestFields,
	start time.Time,
) {
	ctx := r.Context()
	chain, ferr := h.fallbackChainFor(ctx, key, primary, reqBody, KindSpeech, protocol.TypeOpenAISpeech)
	if ferr != nil {
		// fallback 链解析中的路由判定记账失败：转发前按入口协议返回 503。
		h.writeUsageRecordError(w, r, ferr)
		return
	}
	tried := map[uint]bool{}
	sel := &fallbackSelection{}
	st := rateLimitStateFromContext(ctx)
	reserved := int64(0)
	if st != nil {
		reserved = st.reserve()
	}
	quotaTarget := attemptQuotaTarget{primary: primary, estimate: reserveTokenEstimateFor(KindSpeech, reqBody)}
	var flusher http.Flusher
	if f, ok := w.(http.Flusher); ok {
		flusher = f
	}

	for attempt := 0; ; attempt++ {
		target, quotaErr := h.nextAttemptTarget(ctx, chain, tried, sel, reserved, quotaTarget)
		if quotaErr != nil {
			// 降级目标的模型日预占基础设施失败：按入口协议 503 立即终止。
			h.writeUsageRecordError(w, r, quotaErr)
			return
		}
		if target == nil {
			if !sel.attempted && sel.quotaSkipped {
				h.writeIngressQuotaExceeded(w, r, key, primary, sel.quotaStatus)
				return
			}
			if !sel.attempted && sel.rateLimited {
				h.writeRateLimitExceeded(w, r, msgUpstreamRateLimit, sel.effectiveRetryAfter())
				return
			}
			httpx.WriteError(w, http.StatusBadGateway, msgUpstreamConnect)
			return
		}
		sel.attempted = true
		callback.ObserveAttempt(ctx)
		setFallbackHeader(w, primary, target)

		p := provider.GetProvider(target.ModelType)
		customHeaders := upstreamHeaders(r, target)
		attemptCtx := provider.WithRetryBudget(ctx, target.Compat.MaxRetries)
		if fallbackEnabled(target) || breakerEnabled(target) {
			attemptCtx = provider.WithDeferredUpstreamError(attemptCtx)
		}

		// 按每次 attempt 的 target 当前生效价目重算注入选项与字符数口径。
		price, hasPrice := h.currentSpeechPrice(ctx, target.ProviderModelID)
		opts := provider.SpeechOptions{
			ForceUsageSSE:  speechForceUsageSSE(price, hasPrice, fields.streamFormatPresent),
			ResponseFormat: fields.responseFormat,
			Speed:          fields.speed,
			SpeedValid:     fields.speedValid,
		}
		outcome, result, statusCode := h.speechAttempt(attemptCtx, target, p, body, customHeaders, w, flusher, opts)
		if outcome.shouldFallback() && h.nextFallbackTarget(chain, tried) != nil {
			h.observeAttempt(target, outcome)
			logger.Warn("speech upstream unavailable, falling back",
				"model", target.ModelID, "status", outcome.failure.status,
				"error", outcome.failure.err, "attempt", attempt)
			if st != nil {
				st.refundUpstream(r.Context())
			}
			continue
		}
		h.observeAttempt(target, outcome)

		if result != nil && result.Streamed {
			h.finishStreamedSpeech(ctx, key, target, result, outcome.err, fields.input, start)
			return
		}
		if outcome.err != nil {
			logger.Error("upstream request error", "error", outcome.err, "model", target.ModelID)
			if isUpstreamBodyReadError(outcome.err) {
				if lerr := h.logUsage(ctx, key, target, nil, http.StatusInternalServerError, start); lerr != nil {
					h.writeUsageRecordError(w, r, lerr)
					return
				}
			}
			httpx.WriteError(w, http.StatusBadGateway, msgUpstreamConnect)
			return
		}
		if result == nil {
			httpx.WriteError(w, http.StatusBadGateway, msgUpstreamConnect)
			return
		}
		// 缓冲结果（非 2xx 错误体等）：先同步记账成功再写响应状态、Content-Type 与响应体。
		if lerr := h.logUsage(ctx, key, target, result.Usage, statusCode, start); lerr != nil {
			h.writeUsageRecordError(w, r, lerr)
			return
		}
		contentType := result.ContentType
		if contentType == "" {
			contentType = speechDefaultMediaType(fields.responseFormat)
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(statusCode)
		_, _ = w.Write(result.Body)
		return
	}
}

// finishStreamedSpeech 处理已向客户端写出响应的流式结果：按 target 口径补输入字符数后记账；
// 记账失败无法改写已发出的响应，记一条独立告警（SSE 情形由尾帧门按既有语义丢弃末事件）。
func (h *Handler) finishStreamedSpeech(
	ctx context.Context,
	key *model.APIKey,
	target *model.Resolved,
	result *provider.SpeechResult,
	streamErr error,
	input string,
	start time.Time,
) {
	usage := result.Usage
	if usage == nil {
		usage = &provider.Usage{}
	}
	usage.InputCharacters = speechInputCharacters(input, target.Provider)
	if streamErr != nil {
		logger.Error("upstream speech stream error after output", "error", streamErr, "model", target.ModelID)
	}
	if lerr := h.logUsage(ctx, key, target, usage, http.StatusOK, start); lerr != nil {
		// 已发出 200 响应无法返回 503：按实时会话同类显式偏差记独立告警，供运维对账。
		logger.Error("audio usage loss alert",
			"error_category", "audio_usage_record_failed",
			"alert", "audio_usage_loss",
			"provider_model_id", target.ProviderModelID,
			"key_id", keyLogID(key),
			"status_code", http.StatusOK,
			"input_characters", usage.InputCharacters,
			"prompt_tokens", usage.PromptTokens,
			"completion_tokens", usage.CompletionTokens,
			"completion_audio_tokens", usage.CompletionAudioTokens,
			"total_tokens", usage.TotalTokens,
			"error", lerr)
	}
}

// speechAttempt 发起一次语音合成上游尝试。
func (h *Handler) speechAttempt(
	ctx context.Context,
	target *model.Resolved,
	p provider.Provider,
	body []byte,
	customHeaders map[string]string,
	w http.ResponseWriter,
	flusher http.Flusher,
	opts provider.SpeechOptions,
) (attemptOutcome, *provider.SpeechResult, int) {
	am := h.beginAttemptMetrics(ctx, target, false)
	outcome := routemetrics.OutcomeFailure
	defer func() { am.finish(outcome) }()

	result, statusCode, err := p.Speech(
		ctx, target.APIKey, target.URL, target.ModelID, body, w, flusher, customHeaders, opts,
	)
	streamed := result != nil && result.Streamed
	outcome = attemptHealthOutcome(statusCode, err, err == nil, ctx)
	if err != nil {
		failure := classifyUpstreamError(ctx, statusCode, err)
		return attemptOutcome{committed: streamed, failure: &failure, err: err}, result, statusCode
	}
	if streamed {
		// 已向客户端写出响应：不再允许 fallback。
		return attemptOutcome{committed: true}, result, statusCode
	}
	// 可重试状态码（429 / 5xx）不返回给调用方，转为可 fallback 的失败。
	if provider.IsRetryableStatus(statusCode) {
		failure := upstreamFailure{retryable: true, status: statusCode}
		return attemptOutcome{failure: &failure}, result, statusCode
	}
	return attemptOutcome{}, result, statusCode
}
