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

// 本文件实现图片编辑入口 POST /v1/images/edits：鉴权 → 读取原始 multipart body 并抽取
// 少量文本元数据 → 模型解析 → 配额准入 → 协议守卫 → 限流准入 → 上游转发 → 记账。
// 与生图入口同构，非流式；原始 body 与原始 Content-Type 交给 provider 重组，
// 只替换 model 表单字段；响应体原样写回。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tencentcloud/aigate/internal/callback"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/routemetrics"
)

// parseImageEditForm 顺序遍历 multipart part，只抽取 model / prompt / n / stream 的文本值
// 组成最小 reqBody 供解析链、配额与限流估算使用；文件 part 与无关 part 由 NextPart 自动
// 丢弃剩余内容，不缓存字节副本。返回非 0 status 表示入站校验失败。
func parseImageEditForm(body []byte, contentType string) (map[string]any, int, string) {
	mediatype, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediatype != "multipart/form-data" {
		return nil, http.StatusUnsupportedMediaType, msgUnsupportedMediaType
	}
	boundary := params["boundary"]
	if boundary == "" || !hasClosingImageEditBoundary(body, boundary) {
		return nil, http.StatusBadRequest, msgInvalidMultipart
	}
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	reqBody := map[string]any{}
	modelSeen := 0
	modelValue := ""
	promptSeen := false
	for {
		part, err := reader.NextPart()
		// 只把裸 io.EOF 当作正常结束：multipart 包装的 EOF 表示截断（如非收尾 boundary 后无内容）。
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, http.StatusBadRequest, msgInvalidMultipart
		}
		name := part.FormName()
		switch name {
		case "model":
			modelSeen++
			if part.FileName() != "" {
				return nil, http.StatusBadRequest, msgImageEditModelRequired
			}
			v, err := io.ReadAll(part)
			if err != nil {
				return nil, http.StatusBadRequest, msgInvalidMultipart
			}
			modelValue = strings.TrimSpace(string(v))
		case "prompt", "n", "stream":
			if part.FileName() != "" {
				continue
			}
			v, err := io.ReadAll(part)
			if err != nil {
				return nil, http.StatusBadRequest, msgInvalidMultipart
			}
			text := string(v)
			switch name {
			case "prompt":
				if !promptSeen {
					reqBody["prompt"] = text
					promptSeen = true
				}
			case "n":
				// 仅供通用逻辑读取（当前 KindImage 配额/限流估算只看 prompt，不按张数估算）；
				// float64 与 encoding/json 把 JSON number 解到 map[string]any 的类型一致。
				if f, err := strconv.ParseFloat(strings.TrimSpace(text), 64); err == nil {
					reqBody["n"] = f
				}
			case "stream":
				switch strings.ToLower(strings.TrimSpace(text)) {
				case "true", "1", "t":
					return nil, http.StatusBadRequest, msgImageEditStreamNotSupported
				}
			}
		}
	}
	if modelSeen != 1 || modelValue == "" {
		return nil, http.StatusBadRequest, msgImageEditModelRequired
	}
	reqBody["model"] = modelValue
	return reqBody, 0, ""
}

// hasClosingImageEditBoundary 在遍历前校验原始 body 存在收尾定界行 `--<boundary>--`
// （允许其后的 CRLF/LWSP 尾部空白，其前必须是换行或 body 起点；零拷贝切片，不转 string）。
// 满足此条件后，即便循环内遇到裸 io.EOF 也不可能把截断的非收尾 boundary 行当合法结束。
func hasClosingImageEditBoundary(body []byte, boundary string) bool {
	delimiter := []byte("--" + boundary + "--")
	trimmed := bytes.TrimRight(body, " \t\r\n")
	if len(trimmed) < len(delimiter) || !bytes.HasSuffix(trimmed, delimiter) {
		return false
	}
	rest := trimmed[:len(trimmed)-len(delimiter)]
	return len(rest) == 0 || rest[len(rest)-1] == '\n'
}

// handleImageEdits 处理 POST /v1/images/edits。
func (h *Handler) handleImageEdits(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(withEndpoint(r.Context(), "/v1/images/edits"))
	start := time.Now()

	// 1. 密钥鉴权。
	key := h.authKey(w, r)
	if key == nil {
		return
	}

	// 2. 读取原始请求体（不 JSON 反序列化）。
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
	reqBody, status, msg := parseImageEditForm(body, contentType)
	if status != 0 {
		httpx.WriteError(w, status, msg)
		return
	}

	// 4. 模型解析（内部写 X-AIGate-Routed-Model）。
	resolved, ok := h.resolveAndCheckQuota(w, r, key, reqBody, KindImage, model.ModelTypeImages)
	if !ok {
		return
	}

	// 5. 协议守卫：图片编辑入口只接受生图协议的上游模型。
	if !provider.IsImageModelType(resolved.ModelType) {
		httpx.WriteError(w, http.StatusBadRequest, fmt.Sprintf(msgNotImageModel, resolved.ModelType))
		return
	}

	// 配额准入（预占）：body 定型之后、限流准入之前。
	qst, ok := h.admitQuota(w, r, key, resolved, reqBody, KindImage)
	if !ok {
		return
	}
	r = r.WithContext(withQuotaState(r.Context(), qst))
	defer qst.refundUnsettled(r.Context())

	// 6. 限流准入。
	st, ok := h.admitKeyRateLimit(w, r, key, resolved, reqBody, KindImage)
	if !ok {
		return
	}
	r = r.WithContext(withRateLimitState(r.Context(), st))
	defer st.refundUnsettled(r.Context())

	// 7. 上游转发（fallback + 熔断 + 上游桶）。
	h.forwardImageEdits(w, r, key, resolved, reqBody, body, contentType, start, model.ModelTypeImages)
}

// forwardImageEdits 在图片编辑入口按 L1 重试 → L3 fallback 的顺序尝试候选（非流式、无护栏）。
func (h *Handler) forwardImageEdits(
	w http.ResponseWriter,
	r *http.Request,
	key *model.APIKey,
	primary *model.Resolved,
	reqBody map[string]any,
	body []byte,
	contentType string,
	start time.Time,
	desiredProtocol string,
) {
	ctx := r.Context()
	chain, ferr := h.fallbackChainFor(ctx, key, primary, reqBody, KindImage, desiredProtocol)
	if ferr != nil {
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
	quotaTarget := attemptQuotaTarget{primary: primary, estimate: reserveTokenEstimateFor(KindImage, reqBody)}

	for attempt := 0; ; attempt++ {
		target, quotaErr := h.nextAttemptTarget(ctx, chain, tried, sel, reserved, quotaTarget)
		if quotaErr != nil {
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

		outcome, result, statusCode := h.imageEditsAttempt(attemptCtx, target, p, body, contentType, customHeaders)
		if outcome.shouldFallback() && h.nextFallbackTarget(chain, tried) != nil {
			h.observeAttempt(target, outcome)
			logger.Warn("image edit upstream unavailable, falling back",
				"model", target.ModelID, "status", outcome.failure.status,
				"error", outcome.failure.err, "attempt", attempt)
			if st != nil {
				st.refundUpstream(r.Context())
			}
			continue
		}
		h.observeAttempt(target, outcome)
		if outcome.err != nil {
			if errors.Is(outcome.err, provider.ErrInvalidImageEditBody) {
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
		usage := result.Usage
		if statusCode >= http.StatusOK && statusCode < http.StatusMultipleChoices && usage != nil {
			// 图片编辑没有输出 token：completion 恒 0、total 等于 prompt。
			usage.CompletionTokens = 0
			usage.TotalTokens = usage.PromptTokens
		}
		// 非流式：先同步记账成功再写响应状态与响应体。
		if lerr := h.logUsage(ctx, key, target, usage, statusCode, start); lerr != nil {
			h.writeUsageRecordError(w, r, lerr)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		_, _ = w.Write(result.Body)
		return
	}
}

// imageEditsAttempt 发起一次图片编辑上游尝试（每次都用原始 body 与原始 Content-Type
// 重新按 target.ModelID 重组，保证 fallback 后 model 与文件字节正确）。
func (h *Handler) imageEditsAttempt(
	ctx context.Context,
	target *model.Resolved,
	p provider.Provider,
	body []byte,
	contentType string,
	customHeaders map[string]string,
) (attemptOutcome, *provider.CompletionResult, int) {
	am := h.beginAttemptMetrics(ctx, target, false)
	outcome := routemetrics.OutcomeFailure
	defer func() { am.finish(outcome) }()

	result, statusCode, err := p.ImageEdits(
		ctx, target.APIKey, target.URL, target.ModelID, body, contentType, customHeaders,
	)
	outcome = attemptHealthOutcome(statusCode, err, err == nil, ctx)
	if err != nil {
		failure := classifyUpstreamError(ctx, statusCode, err)
		return attemptOutcome{failure: &failure, err: err}, nil, statusCode
	}
	if provider.IsRetryableStatus(statusCode) {
		failure := upstreamFailure{retryable: true, status: statusCode}
		return attemptOutcome{failure: &failure}, result, statusCode
	}
	return attemptOutcome{}, result, statusCode
}
