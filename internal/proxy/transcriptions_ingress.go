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

// 本文件实现语音转写入口 POST /v1/audio/transcriptions 与无版本别名 POST /audio/transcriptions：
// 鉴权 → 读取原始 multipart body 并解析少量字段（model/response_format/stream）与上传音频时长 →
// 模型解析 → 协议守卫（只接受 openai-transcriptions）→ 配额准入 → 限流准入 →
// 上游转发（原始 multipart 由 provider 按目标模型重组，仅替换 model）→ 记账。
// 响应体原样写回（绝不写回合成 usage）；SSE 沿用尾帧门，记账成功后才放行尾事件。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/tencentcloud/aigate/internal/logger"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"github.com/tencentcloud/aigate/internal/audiodur"
	"github.com/tencentcloud/aigate/internal/callback"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/routemetrics"
)

// transcriptionEndpoint 是语音转写入口的用量行 Endpoint 标签（别名路由共用规范路径）。
const transcriptionEndpoint = "/v1/audio/transcriptions"

// parseTranscriptionForm 校验并解析入站转写 multipart 请求体：
//   - 非 multipart/form-data 返回 415；缺 boundary/缺收尾/截断返回 400；
//   - 顺序遍历 part：model 只接受单个文本表单字段（文件型/重复/缺失/空值 400），
//     抽取 response_format 与 stream（true/1 视为流式），file 用时长嗅探器边读边喂
//     （不缓存独立副本），其余 part 直接丢弃；
//   - 不确定任何音频时长时返回零值 reqBody（无 __aigate_audio_seconds 键）。
//
// 返回的 reqBody 仅用于模型解析、配额与限流估算；原始 body 与 Content-Type 交 provider 重组。
func parseTranscriptionForm(
	body []byte,
	contentType string,
) (reqBody map[string]any, responseFormat string, stream bool, status int, msg string) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" {
		return nil, "", false, http.StatusUnsupportedMediaType, msgUnsupportedMediaType
	}
	boundary := params["boundary"]
	// 收尾定界校验复用图片编辑入口的同一零拷贝实现（语义与 provider 侧一致）。
	if boundary == "" || !hasClosingImageEditBoundary(body, boundary) {
		return nil, "", false, http.StatusBadRequest, msgInvalidMultipart
	}
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	reqBody = map[string]any{}
	tracker := audiodur.NewSniffer()
	modelSeen := 0
	modelValue := ""
	for {
		part, err := reader.NextPart()
		// 只把裸 io.EOF 当作正常结束：multipart 包装的 EOF 表示截断。
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", false, http.StatusBadRequest, msgInvalidMultipart
		}
		name := part.FormName()
		switch name {
		case "model":
			modelSeen++
			if modelSeen > 1 || part.FileName() != "" {
				return nil, "", false, http.StatusBadRequest, msgTranscriptionModelRequired
			}
			v, err := io.ReadAll(part)
			if err != nil {
				return nil, "", false, http.StatusBadRequest, msgInvalidMultipart
			}
			modelValue = strings.TrimSpace(string(v))
		case "response_format":
			if part.FileName() != "" {
				if _, err := io.Copy(io.Discard, part); err != nil {
					return nil, "", false, http.StatusBadRequest, msgInvalidMultipart
				}
				continue
			}
			v, err := io.ReadAll(part)
			if err != nil {
				return nil, "", false, http.StatusBadRequest, msgInvalidMultipart
			}
			responseFormat = strings.TrimSpace(string(v))
		case "stream":
			if part.FileName() != "" {
				if _, err := io.Copy(io.Discard, part); err != nil {
					return nil, "", false, http.StatusBadRequest, msgInvalidMultipart
				}
				continue
			}
			v, err := io.ReadAll(part)
			if err != nil {
				return nil, "", false, http.StatusBadRequest, msgInvalidMultipart
			}
			switch strings.ToLower(strings.TrimSpace(string(v))) {
			case "true", "1":
				stream = true
			}
		case "file":
			if _, err := io.Copy(tracker, part); err != nil {
				return nil, "", false, http.StatusBadRequest, msgInvalidMultipart
			}
		default:
			if _, err := io.Copy(io.Discard, part); err != nil {
				return nil, "", false, http.StatusBadRequest, msgInvalidMultipart
			}
		}
	}
	if modelSeen != 1 || modelValue == "" {
		return nil, "", false, http.StatusBadRequest, msgTranscriptionModelRequired
	}
	reqBody["model"] = modelValue
	if secs, ok := tracker.Seconds(); ok && secs > 0 {
		reqBody["__aigate_audio_seconds"] = secs
	}
	return reqBody, responseFormat, stream, 0, ""
}

// transcriptionDefaultContentType 把 response_format 映射为默认媒体类型：
// text/srt/vtt 为 text/plain，其余（含缺省）为 application/json。
func transcriptionDefaultContentType(responseFormat string) string {
	switch strings.ToLower(strings.TrimSpace(responseFormat)) {
	case "text", "srt", "vtt":
		return "text/plain"
	default:
		return "application/json"
	}
}

// handleTranscriptions 处理 POST /v1/audio/transcriptions 与 POST /audio/transcriptions。
func (h *Handler) handleTranscriptions(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(withEndpoint(r.Context(), transcriptionEndpoint))
	start := time.Now()

	// 1. 密钥鉴权。
	key := h.authKey(w, r)
	if key == nil {
		return
	}

	// 2. 读取原始请求体（multipart 不 JSON 反序列化）。
	body, err := h.readRequestBody(r)
	if err != nil {
		if errors.Is(err, httpx.ErrBodyTooLarge) {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, msgBodyTooLarge)
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, msgReadRequestBody)
		return
	}

	// 3. Content-Type 与入站校验；contentType 原样透传到每次 attempt。
	contentType := r.Header.Get("Content-Type")
	reqBody, responseFormat, stream, status, msg := parseTranscriptionForm(body, contentType)
	if status != 0 {
		httpx.WriteError(w, status, msg)
		return
	}

	// 4. 模型解析（转写入口只认 openai-transcriptions 候选）。
	resolved, ok := h.resolveAndCheckQuota(w, r, key, reqBody, KindTranscription, protocol.TypeOpenAITranscriptions)
	if !ok {
		return
	}

	// 5. 协议守卫：转写入口只接受转写协议族的上游模型（候选过滤之外的第二道防线）。
	if !provider.IsTranscriptionModelType(resolved.ModelType) {
		httpx.WriteError(w, http.StatusBadRequest, fmt.Sprintf(msgNotTranscriptionModel, resolved.ModelType))
		return
	}

	// 6. 配额准入（预占）：body 定型之后、限流准入之前。
	qst, ok := h.admitQuota(w, r, key, resolved, reqBody, KindTranscription)
	if !ok {
		return
	}
	r = r.WithContext(withQuotaState(r.Context(), qst))
	defer qst.refundUnsettled(r.Context())

	// 7. 限流准入。
	st, ok := h.admitKeyRateLimit(w, r, key, resolved, reqBody, KindTranscription)
	if !ok {
		return
	}
	r = r.WithContext(withRateLimitState(r.Context(), st))
	defer st.refundUnsettled(r.Context())

	// 8. 尾帧门：SSE 扣住最后一个完整事件直到记账成功；缓冲响应直通。
	w, r = withTerminalGate(w, r)
	h.forwardTranscriptions(w, r, key, resolved, reqBody, body, contentType, responseFormat, stream, start)
}

// forwardTranscriptions 在语音转写入口按 L1 重试 → L3 fallback 的顺序尝试候选。
func (h *Handler) forwardTranscriptions(
	w http.ResponseWriter,
	r *http.Request,
	key *model.APIKey,
	primary *model.Resolved,
	reqBody map[string]any,
	body []byte,
	contentType, responseFormat string,
	stream bool,
	start time.Time,
) {
	ctx := r.Context()
	chain, ferr := h.fallbackChainFor(ctx, key, primary, reqBody, KindTranscription, protocol.TypeOpenAITranscriptions)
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
	quotaTarget := attemptQuotaTarget{primary: primary, estimate: reserveTokenEstimateFor(KindTranscription, reqBody)}
	uploadedSeconds := estimateUploadedAudioSeconds(reqBody)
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

		outcome, result, statusCode := h.transcriptionAttempt(
			attemptCtx, target, p, body, contentType, customHeaders, w, flusher, stream,
		)
		if outcome.shouldFallback() && h.nextFallbackTarget(chain, tried) != nil {
			h.observeAttempt(target, outcome)
			logger.Warn("transcription upstream unavailable, falling back",
				"model", target.ModelID, "status", outcome.failure.status,
				"error", outcome.failure.err, "attempt", attempt)
			if st != nil {
				st.refundUpstream(r.Context())
			}
			continue
		}
		h.observeAttempt(target, outcome)

		// 已向客户端写出响应（SSE）：不再允许 fallback；记账失败只告警，由尾帧门丢弃尾事件。
		if result != nil && result.Streamed {
			h.finishStreamedTranscription(ctx, key, target, result, outcome.err, uploadedSeconds, start)
			return
		}
		if outcome.err != nil {
			if errors.Is(outcome.err, provider.ErrInvalidMultipartBody) {
				httpx.WriteError(w, http.StatusBadRequest, msgInvalidMultipart)
				return
			}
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
		usage := result.Usage
		if statusCode >= http.StatusOK && statusCode < http.StatusMultipleChoices {
			// 2xx 缓冲结果：上游未给用量时按上传秒数建 usage；给了但缺时长则补上传秒数。
			usage = applyUploadedAudioSeconds(usage, uploadedSeconds)
		}
		// 缓冲结果（成功响应或非 2xx 错误体）：先同步记账成功再写响应状态、Content-Type 与响应体。
		if lerr := h.logUsage(ctx, key, target, usage, statusCode, start); lerr != nil {
			h.writeUsageRecordError(w, r, lerr)
			return
		}
		ct := result.ContentType
		if ct == "" {
			ct = transcriptionDefaultContentType(responseFormat)
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(statusCode)
		_, _ = w.Write(result.Body)
		return
	}
}

// applyUploadedAudioSeconds 把上传文件嗅探出的秒数补进 2xx 用量：
// 上传秒数未知（<=0）时不新建 usage；usage 已有正时长时保留上游值。
func applyUploadedAudioSeconds(usage *provider.Usage, uploadedSeconds float64) *provider.Usage {
	if uploadedSeconds <= 0 {
		return usage
	}
	if usage == nil {
		return &provider.Usage{InputAudioSeconds: uploadedSeconds}
	}
	if usage.InputAudioSeconds == 0 {
		usage.InputAudioSeconds = uploadedSeconds
	}
	return usage
}

// finishStreamedTranscription 处理已向客户端写出响应的流式结果：usage 为 nil 时新建，
// 缺时长时补上传秒数后记账；记账失败无法改写已发出的响应，记一条独立告警
// （SSE 情形由尾帧门按既有语义丢弃末事件）。
func (h *Handler) finishStreamedTranscription(
	ctx context.Context,
	key *model.APIKey,
	target *model.Resolved,
	result *provider.TranscriptionResult,
	streamErr error,
	uploadedSeconds float64,
	start time.Time,
) {
	usage := result.Usage
	if usage == nil {
		usage = &provider.Usage{}
	}
	usage = applyUploadedAudioSeconds(usage, uploadedSeconds)
	if streamErr != nil {
		logger.Error("upstream transcription stream error after output",
			"error", streamErr, "model", target.ModelID)
	}
	if lerr := h.logUsage(ctx, key, target, usage, http.StatusOK, start); lerr != nil {
		// 已发出 200 响应无法返回 503：按实时会话同类显式偏差记独立告警，供运维对账。
		logger.Error("audio usage loss alert",
			"error_category", "audio_usage_record_failed",
			"alert", "audio_usage_loss",
			"provider_model_id", target.ProviderModelID,
			"key_id", keyLogID(key),
			"status_code", http.StatusOK,
			"input_audio_seconds", usage.InputAudioSeconds,
			"prompt_tokens", usage.PromptTokens,
			"completion_tokens", usage.CompletionTokens,
			"prompt_audio_tokens", usage.PromptAudioTokens,
			"completion_audio_tokens", usage.CompletionAudioTokens,
			"total_tokens", usage.TotalTokens,
			"error", lerr)
	}
}

// transcriptionAttempt 发起一次音频转写上游尝试：请求 stream 为真走 TranscriptionsStream
// （仅 200 SSE 透传；非 SSE 缓冲返回），否则走 Transcriptions 缓冲路径。
func (h *Handler) transcriptionAttempt(
	ctx context.Context,
	target *model.Resolved,
	p provider.Provider,
	body []byte,
	contentType string,
	customHeaders map[string]string,
	w http.ResponseWriter,
	flusher http.Flusher,
	stream bool,
) (attemptOutcome, *provider.TranscriptionResult, int) {
	am := h.beginAttemptMetrics(ctx, target, false)
	outcome := routemetrics.OutcomeFailure
	defer func() { am.finish(outcome) }()

	var result *provider.TranscriptionResult
	var statusCode int
	var err error
	if stream {
		result, statusCode, err = p.TranscriptionsStream(
			ctx, target.APIKey, target.URL, target.ModelID, body, contentType, w, flusher, customHeaders,
		)
	} else {
		result, statusCode, err = p.Transcriptions(
			ctx, target.APIKey, target.URL, target.ModelID, body, contentType, customHeaders,
		)
	}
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
	// 可重试状态码（429/5xx）不返回给调用方，转为可 fallback 的失败。
	if provider.IsRetryableStatus(statusCode) {
		failure := upstreamFailure{retryable: true, status: statusCode}
		return attemptOutcome{failure: &failure}, result, statusCode
	}
	return attemptOutcome{}, result, statusCode
}
