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

// 本文件实现自定义 API 透传入口（/custom/{name} 与 /custom/{name}/{rest...}）：
// 鉴权（内部身份 / x-api-key / Bearer）→ 路由名解析与候选过滤（仅 custom 叶子）→
// 配额与密钥限流准入 → 价目预检与凭据解析 → 流式透传（出站经 SSRF 防护、不跟随重定向、
// 请求体与响应体都不落地内存）→ 按快照计价模式记账（仅上游 2xx：per_call 记数量 1，
// field 从响应字段提取数量并聚合）。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/tencentcloud/aigate/internal/auth"
	"github.com/tencentcloud/aigate/internal/customusage"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/quota"
)

// 自定义透传入口的对外错误文案（恒英文，不做 i18n）。
const (
	msgCustomPricingUnavailable      = "custom route pricing is not configured"
	msgUpstreamCredentialUnavailable = "upstream credential unavailable"
	msgCustomUpstreamRequestFailed   = "upstream request failed"
)

// customRouteNamePattern 限定 /custom/ 后的首段路由名：小写字母/数字开头，只含小写字母、
// 数字、点、下划线与连字符，最长 128 字符；避免把任意路径段当成配置键。
var customRouteNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

// customHopByHopHeaders 是逐跳头集合（小写）：请求与响应双向复制时一律剔除。
var customHopByHopHeaders = map[string]struct{}{
	"connection":          {},
	"proxy-connection":    {},
	"keep-alive":          {},
	"proxy-authenticate":  {},
	"proxy-authorization": {},
	"te":                  {},
	"trailer":             {},
	"transfer-encoding":   {},
	"upgrade":             {},
}

// customConnectionTokens 解析 Connection 头列出的自定义逐跳头名（小写）。
func customConnectionTokens(h http.Header) map[string]struct{} {
	tokens := make(map[string]struct{})
	for _, value := range h.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			token = strings.ToLower(strings.TrimSpace(token))
			if token != "" {
				tokens[token] = struct{}{}
			}
		}
	}
	return tokens
}

// customIsHopByHop 判定头名是否为逐跳头（静态集合或 Connection 列出的头名）。
func customIsHopByHop(name string, connectionTokens map[string]struct{}) bool {
	lower := strings.ToLower(name)
	if _, ok := customHopByHopHeaders[lower]; ok {
		return true
	}
	_, ok := connectionTokens[lower]
	return ok
}

// copyCustomRequestHeaders 把入站请求头复制到上游请求：剔除逐跳头、鉴权头（Authorization /
// X-Api-Key）、Accept-Encoding 与 Host；其余（含自定义头与 Cookie）逐项复制。
func copyCustomRequestHeaders(dst, src http.Header) {
	connectionTokens := customConnectionTokens(src)
	for name, values := range src {
		if customIsHopByHop(name, connectionTokens) {
			continue
		}
		switch strings.ToLower(name) {
		case "authorization", "x-api-key", "accept-encoding", "host":
			continue
		}
		for _, value := range values {
			dst.Add(name, value)
		}
	}
}

// copyCustomResponseHeaders 把上游响应头复制给客户端：剔除逐跳头与 Content-Length，
// 其余逐项复制（保留多条 Set-Cookie 等多值头）。
func copyCustomResponseHeaders(dst, src http.Header) {
	connectionTokens := customConnectionTokens(src)
	for name, values := range src {
		if strings.EqualFold(name, "Content-Length") || customIsHopByHop(name, connectionTokens) {
			continue
		}
		for _, value := range values {
			dst.Add(name, value)
		}
	}
}

// authCustomKey 解析自定义透传入口的密钥：进程内身份优先，其次 x-api-key，最后
// Authorization: Bearer；启用状态与有效期校验与 authKey 一致，失败写出 401。
func (h *Handler) authCustomKey(w http.ResponseWriter, r *http.Request) *model.APIKey {
	key, ok := auth.InternalAPIKeyFromContext(r.Context())
	if !ok {
		token := strings.TrimSpace(r.Header.Get("x-api-key"))
		if token == "" {
			token = extractBearerToken(r)
		}
		if token == "" {
			h.writeIngressError(w, r, http.StatusUnauthorized, msgMissingAPIKey)
			return nil
		}
		var err error
		key, err = h.store.GetAPIKeyByTokenHash(r.Context(), model.HashToken(token))
		if err != nil {
			h.writeIngressError(w, r, http.StatusUnauthorized, msgInvalidAPIKey)
			return nil
		}
	}
	if key == nil || !key.Enabled {
		h.writeIngressError(w, r, http.StatusUnauthorized, msgInvalidAPIKey)
		return nil
	}
	if rejectExpiredKey(r.Context(), h.store, key, time.Now()) {
		h.writeIngressError(w, r, http.StatusUnauthorized, msgInvalidAPIKey)
		return nil
	}
	return key
}

// parseCustomRoutePath 从原始转义路径拆出路由名与剩余子路径：首段 unescape 后必须匹配
// customRouteNamePattern 且不是 . / ..；rest 保留原始转义形式（以 / 开头或为空）。
func parseCustomRoutePath(r *http.Request) (name, rest string, ok bool) {
	escaped := r.URL.EscapedPath()
	const prefix = "/custom/"
	if !strings.HasPrefix(escaped, prefix) {
		return "", "", false
	}
	tail := escaped[len(prefix):]
	nameRaw := tail
	rest = ""
	if idx := strings.IndexByte(tail, '/'); idx >= 0 {
		nameRaw = tail[:idx]
		rest = tail[idx:]
	}
	if nameRaw == "" {
		return "", "", false
	}
	name, err := url.PathUnescape(nameRaw)
	if err != nil || name == "." || name == ".." || !customRouteNamePattern.MatchString(name) {
		return "", "", false
	}
	return name, rest, true
}

// lookupCustomServiceModel 按下游名查询服务模型并映射错误：
// 未知 / 不允许 / 无可用目标 400，其余 500。
func (h *Handler) lookupCustomServiceModel(
	w http.ResponseWriter, r *http.Request, key *model.APIKey, name string,
) (*model.AIModel, []model.Candidate, bool) {
	svc, candidates, err := h.store.LookupServiceModel(r.Context(), key, name)
	if err != nil {
		switch {
		case errors.Is(err, model.ErrModelRequired):
			h.writeIngressError(w, r, http.StatusBadRequest, msgModelRequired)
		case errors.Is(err, model.ErrUnknownModel):
			h.writeIngressError(w, r, http.StatusBadRequest, msgUnknownModel)
		case errors.Is(err, model.ErrModelNotAllowed):
			h.writeIngressError(w, r, http.StatusBadRequest, msgModelNotAllowed)
		case errors.Is(err, model.ErrNoUsableTarget):
			h.writeIngressError(w, r, http.StatusBadRequest, msgNoUsableTarget)
		default:
			logger.Error("custom passthrough lookup service model failed",
				"error", err, "key_id", key.ID, "route", name)
			h.writeIngressError(w, r, http.StatusInternalServerError, msgInternalError)
		}
		return nil, nil, false
	}
	return svc, candidates, true
}

// customPricingSnapshot 取当前生效的最新价目快照（EffectiveAt <= now 的首条，列表按
// effective_at 倒序）。无生效快照返回 ok=false；数据库错误返回 error。
func (h *Handler) customPricingSnapshot(ctx context.Context, providerModelID uint) (model.AIModelPrice, bool, error) {
	snapshots, err := h.store.ListProviderModelPriceSnapshots(ctx, providerModelID)
	if err != nil {
		return model.AIModelPrice{}, false, err
	}
	now := time.Now()
	for _, snap := range snapshots {
		if !snap.Price.EffectiveAt.After(now) {
			return snap.Price, true, nil
		}
	}
	return model.AIModelPrice{}, false, nil
}

// customCredentialHeaders 实时解析上游凭据的请求头项：CredentialID=0 表示无需鉴权；
// 不存在 / 禁用 / 解密失败 / 无有效 header 项（key 或 value 为空）返回 ok=false。
func (h *Handler) customCredentialHeaders(ctx context.Context, credentialID uint) (map[string]string, bool) {
	if credentialID == 0 {
		return nil, true
	}
	cred, err := h.store.GetCredentialByID(ctx, credentialID)
	if err != nil {
		logger.Warn("load custom passthrough credential failed",
			"error", err, "credential_id", credentialID)
		return nil, false
	}
	if !cred.Enabled {
		return nil, false
	}
	items, err := cred.GetSecrets()
	if err != nil {
		logger.Warn("decrypt custom passthrough credential failed",
			"error", err, "credential_id", credentialID)
		return nil, false
	}
	headers := make(map[string]string)
	for _, item := range items {
		loc := strings.ToLower(strings.TrimSpace(item.Location))
		if loc != "" && loc != model.SecretLocationHeader {
			continue
		}
		key := strings.TrimSpace(item.Key)
		if key == "" || item.Value == "" {
			continue
		}
		headers[key] = item.Value
	}
	if len(headers) == 0 {
		return nil, false
	}
	return headers, true
}

// buildCustomTargetURL 拼出上游目标 URL：基址剥离 userinfo / query / fragment，
// 原始转义路径追加 rest，再保留客户端原始 query。
func buildCustomTargetURL(upURL, rest, rawQuery string) (string, error) {
	base, err := url.Parse(upURL)
	if err != nil {
		return "", err
	}
	base.User = nil
	base.RawQuery = ""
	base.ForceQuery = false
	base.Fragment = ""
	escapedPath := strings.TrimRight(base.EscapedPath(), "/") + rest
	base.RawPath = escapedPath
	base.Path, err = url.PathUnescape(escapedPath)
	if err != nil {
		return "", err
	}
	base.RawQuery = rawQuery
	return base.String(), nil
}

// handleCustomPassthrough 处理 /custom/{name}[/{rest...}] 自定义 API 透传请求。
func (h *Handler) handleCustomPassthrough(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	key := h.authCustomKey(w, r)
	if key == nil {
		return
	}

	name, rest, ok := parseCustomRoutePath(r)
	if !ok {
		h.writeIngressError(w, r, http.StatusBadRequest, msgUnknownModel)
		return
	}
	svc, candidates, ok := h.lookupCustomServiceModel(w, r, key, name)
	if !ok {
		return
	}
	picked := candidatesForKind(candidates, KindCustom)
	if len(picked) == 0 {
		h.writeIngressError(w, r, http.StatusBadRequest, msgNoUsableTarget)
		return
	}
	up, err := h.store.GetProviderModel(r.Context(), picked[0].ProviderModelID)
	if err != nil {
		logger.Error("custom passthrough load provider model failed",
			"error", err, "provider_model_id", picked[0].ProviderModelID, "key_id", key.ID)
		h.writeIngressError(w, r, http.StatusInternalServerError, msgInternalError)
		return
	}
	resolved := &model.Resolved{
		ProviderModelID:  up.ID,
		ServiceModelID:   svc.ID,
		ServiceModelName: svc.Name,
		ModelID:          up.ModelID,
		ModelName:        up.ModelName,
		Provider:         up.Provider,
		ModelType:        protocol.TypeCustomPassthrough,
		URL:              up.URL,
		QuotaDay:         up.QuotaDay,
		Candidates:       picked,
		RoutePath:        []uint{svc.ID},
	}

	qs, ok := h.admitQuota(w, r, key, resolved, map[string]any{}, KindCustom)
	if !ok {
		return
	}
	r = r.WithContext(withQuotaState(r.Context(), qs))
	defer qs.refundUnsettled(r.Context())

	rst, ok := h.admitKeyRateLimit(w, r, key, resolved, map[string]any{}, KindCustom)
	if !ok {
		return
	}
	r = r.WithContext(withRateLimitState(r.Context(), rst))
	defer rst.refundUnsettled(r.Context())

	price, ok, err := h.customPricingSnapshot(r.Context(), up.ID)
	if err != nil {
		logger.Error("custom passthrough load pricing failed",
			"error", err, "provider_model_id", up.ID, "key_id", key.ID)
		h.writeIngressError(w, r, http.StatusInternalServerError, msgInternalError)
		return
	}
	if !ok || price.PricingMode == "" {
		h.writeIngressError(w, r, http.StatusServiceUnavailable, msgCustomPricingUnavailable)
		return
	}

	credHeaders, ok := h.customCredentialHeaders(r.Context(), up.CredentialID)
	if !ok {
		logger.Warn("custom passthrough upstream credential unavailable",
			"provider_model_id", up.ID, "credential_id", up.CredentialID)
		h.writeIngressError(w, r, http.StatusBadGateway, msgUpstreamCredentialUnavailable)
		return
	}

	target, err := buildCustomTargetURL(up.URL, rest, r.URL.RawQuery)
	if err != nil {
		logger.Error("custom passthrough build target url failed",
			"error", err, "provider_model_id", up.ID)
		// 上游 base URL 无法解析属于上游配置错误，按错误契约映射 502 而非 500。
		h.writeIngressError(w, r, http.StatusBadGateway, msgCustomUpstreamRequestFailed)
		return
	}
	// 请求体直接流式使用 r.Body：不读取、不套 max-request-body-mb 限制；ContentLength 原样透传
	// （-1 保持 chunked）。
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, r.Body)
	if err != nil {
		logger.Error("custom passthrough build upstream request failed",
			"error", err, "provider_model_id", up.ID)
		h.writeIngressError(w, r, http.StatusBadGateway, msgCustomUpstreamRequestFailed)
		return
	}
	req.ContentLength = r.ContentLength
	copyCustomRequestHeaders(req.Header, r.Header)
	for k, v := range credHeaders {
		req.Header.Set(k, v)
	}

	resp, err := provider.DoSSRFProtectedRequestNoRedirect(req, 0)
	if err != nil {
		logger.Error("custom passthrough upstream request failed",
			"error", err, "provider_model_id", up.ID, "method", r.Method)
		// 尚未写出任何响应字节：502 返回固定错误体。
		h.writeIngressError(w, r, http.StatusBadGateway, msgCustomUpstreamRequestFailed)
		return
	}
	defer resp.Body.Close()

	var usageParser *customusage.Parser
	if price.PricingMode == model.PricingModeField && isSuccessStatus(resp.StatusCode) {
		usageParser = customusage.NewParser(resp.Header.Get("Content-Type"), price.UsageField, price.UsageAggregate)
	}

	copyCustomResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			// 先投递解析器再写客户端：写客户端失败或中断时，已读到的数量仍能入账。
			if usageParser != nil {
				usageParser.Feed(buf[:n])
			}
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				logger.Warn("custom passthrough response write failed",
					"error", writeErr, "provider_model_id", up.ID, "status", resp.StatusCode)
				break
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				logger.Warn("custom passthrough upstream response read failed",
					"error", readErr, "provider_model_id", up.ID, "status", resp.StatusCode)
			}
			break
		}
	}

	var usageQuantity int64
	if isSuccessStatus(resp.StatusCode) {
		switch price.PricingMode {
		case model.PricingModePerCall:
			usageQuantity = 1
		case model.PricingModeField:
			qty, found := usageParser.Finish()
			if found {
				usageQuantity = qty
			} else {
				logger.Warn("custom usage field not found",
					"route", name, "status", resp.StatusCode,
					"content_type", resp.Header.Get("Content-Type"))
			}
		}
	}

	h.recordCustomPassthroughUsage(r.Context(), key, resolved, resp.StatusCode, usageQuantity, start)
}

// recordCustomPassthroughUsage 记录自定义透传用量：quantity 由调用方按快照计价模式算出
// （仅上游 2xx：per_call 为 1、field 为提取数量，其余为 0）；结算限流租约并把配额预占
// 交给同步记账入口（脱离请求取消，独立超时）。
func (h *Handler) recordCustomPassthroughUsage(
	ctx context.Context,
	key *model.APIKey,
	resolved *model.Resolved,
	statusCode int,
	quantity int64,
	start time.Time,
) {
	if st := rateLimitStateFromContext(ctx); st != nil {
		st.settle(ctx, resolved.ProviderModelID, 0)
	}
	if h.usage == nil {
		return
	}
	entry := model.LLMUsageLog{
		APIKeyID:        key.ID,
		UserID:          key.UserID,
		GroupID:         key.GroupID,
		ProviderModelID: resolved.ProviderModelID,
		ServiceModelID:  resolved.ServiceModelID,
		Model:           resolved.ModelID,
		Provider:        resolved.Provider,
		Endpoint:        "/custom",
		StatusCode:      statusCode,
		Latency:         int(time.Since(start).Milliseconds()),
		CreatedAt:       start.UTC(),
		UsageQuantity:   quantity,
	}
	entry.SetCountTowardQuota(true)
	qs := quotaStateFromContext(ctx)
	var reservations []*quota.Reservation
	if qs != nil {
		reservations = qs.allReservations()
	}
	recordCtx, cancelRecord := context.WithTimeout(context.WithoutCancel(ctx), usageRecordTimeout)
	err := h.usage.Record(recordCtx, &entry, reservations)
	cancelRecord()
	if err != nil {
		logger.Error("custom passthrough record usage failed",
			"error", err, "provider_model_id", resolved.ProviderModelID,
			"api_key_id", key.ID, "status", statusCode)
		return
	}
	if qs != nil {
		qs.markSettled()
	}
}
