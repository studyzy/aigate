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

// 本文件实现 Tools API 代理（/v1/tools/search 与 /v1/tools/fetch）的公共骨架：
// 鉴权 → 按供应商名取首条启用且支持 custom-passthrough 的代表行 → 按次价目预检 →
// 配额与密钥限流准入 → 实时解析凭据 → 构造出站请求 → 流式原样透传响应，并按流式判定
// 结果按次记账。不解析请求体。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/quota"
)

// Tools 入口的对外错误文案（恒英文）。
const (
	msgToolsUnknownProvider       = "provider not configured or does not support tools"
	msgToolsPricingUnavailable    = "tools pricing is not configured"
	msgToolsUpstreamRequestFailed = "upstream request failed"
)

// toolsDefaultProvider 是不带前缀的 /v1/tools/{search,fetch} 恒定使用的供应商名。
const toolsDefaultProvider = "deepseek"

// toolsEndpoint 描述一条 Tools 端点的规范路径、上游子路径与响应判定类型。
type toolsEndpoint struct {
	endpoint, path string
	kind           toolsResultKind
}

var (
	// toolsSearchEndpoint 是搜索端点。
	toolsSearchEndpoint = toolsEndpoint{endpoint: "/v1/tools/search", path: "/tools/search", kind: toolsResultSearch}
	// toolsFetchEndpoint 是抓取端点。
	toolsFetchEndpoint = toolsEndpoint{endpoint: "/v1/tools/fetch", path: "/tools/fetch", kind: toolsResultFetch}
)

// toolsUpstream 是本次请求选中的代表行与归一化后的上游基址。
type toolsUpstream struct {
	row     model.AIModel
	baseURL string
}

// toolsProviderFromRequest 只从路由前缀取供应商名；空值表示规范路径，使用默认供应商。
func toolsProviderFromRequest(r *http.Request) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(r.PathValue("provider")))
	if name == "" {
		return toolsDefaultProvider, true
	}
	if !filesProviderPattern.MatchString(name) {
		return "", false
	}
	return name, true
}

// toolsTargetURL 拼出目标 URL：归一化基址 + 端点子路径 + 可选原始查询串。
func toolsTargetURL(up toolsUpstream, path, rawQuery string) string {
	target := up.baseURL + path
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	return target
}

// resolveToolsUpstream 选出支持 custom-passthrough 的首个启用代表行（id 升序）、
// 归一化基址并完成按次价目预检。
func (h *Handler) resolveToolsUpstream(w http.ResponseWriter, r *http.Request) (toolsUpstream, bool) {
	providerName, ok := toolsProviderFromRequest(r)
	if !ok {
		h.writeIngressError(w, r, http.StatusBadRequest, msgToolsUnknownProvider)
		return toolsUpstream{}, false
	}
	rows, err := h.store.ListEnabledUpModelsByProvider(r.Context(), providerName)
	if err != nil {
		logger.Error("tools upstream lookup failed", "error", err, "provider", providerName)
		h.writeIngressError(w, r, http.StatusInternalServerError, msgInternalError)
		return toolsUpstream{}, false
	}
	var rep *model.AIModel
	for i := range rows {
		if rows[i].Protocols.Contains(protocol.TypeCustomPassthrough) {
			rep = &rows[i]
			break
		}
	}
	if rep == nil {
		h.writeIngressError(w, r, http.StatusBadRequest, msgToolsUnknownProvider)
		return toolsUpstream{}, false
	}
	parsed, err := url.Parse(provider.NormalizeChatBaseURL(rep.URL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		logger.Warn("tools upstream base url invalid", "error", err, "provider", providerName)
		h.writeIngressError(w, r, http.StatusBadRequest, msgToolsUnknownProvider)
		return toolsUpstream{}, false
	}
	// 只保留 scheme/host/path：userinfo、query、fragment 来自配置，不允许混进出站目标。
	baseURL := (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: parsed.Path, RawPath: parsed.RawPath}).String()
	price, hasPrice, priceErr := h.customPricingSnapshot(r.Context(), rep.ID)
	if priceErr != nil {
		logger.Error("tools load pricing failed", "error", priceErr, "provider_model_id", rep.ID)
		h.writeIngressError(w, r, http.StatusInternalServerError, msgInternalError)
		return toolsUpstream{}, false
	}
	if !hasPrice || price.PricingMode != model.PricingModePerCall {
		h.writeIngressError(w, r, http.StatusServiceUnavailable, msgToolsPricingUnavailable)
		return toolsUpstream{}, false
	}
	return toolsUpstream{row: *rep, baseURL: baseURL}, true
}

// handleToolsSearch 处理 POST /v1/tools/search（及其前缀镜像）。
func (h *Handler) handleToolsSearch(w http.ResponseWriter, r *http.Request) {
	h.handleTools(w, r, toolsSearchEndpoint)
}

// handleToolsFetch 处理 POST /v1/tools/fetch（及其前缀镜像）。
func (h *Handler) handleToolsFetch(w http.ResponseWriter, r *http.Request) {
	h.handleTools(w, r, toolsFetchEndpoint)
}

// handleTools 串起 Tools 请求的鉴权、代表行与价目预检、配额与密钥限流准入、凭据注入与流式透传。
// 出站走 SSRF 防护且不跟随重定向；请求体直接流式使用 r.Body、不读入内存、不套
// -max-request-body-mb 限制；响应体原样流式转发，仅旁路投递判定器做有结果判定、不改写。
func (h *Handler) handleTools(w http.ResponseWriter, r *http.Request, ep toolsEndpoint) {
	start := time.Now()

	key := h.authKey(w, r)
	if key == nil {
		return
	}
	up, ok := h.resolveToolsUpstream(w, r)
	if !ok {
		return
	}
	resolved := &model.Resolved{
		ProviderModelID: up.row.ID,
		ServiceModelID:  0,
		ModelID:         up.row.ModelID,
		ModelName:       up.row.ModelName,
		Provider:        up.row.Provider,
		ModelType:       protocol.TypeCustomPassthrough,
		URL:             up.baseURL,
		QuotaDay:        up.row.QuotaDay,
		RPMLimit:        up.row.RPMLimit,
		TPMLimit:        up.row.TPMLimit,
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
	credHeaders, ok := h.customCredentialHeaders(r.Context(), up.row.CredentialID)
	if !ok {
		logger.Warn("tools upstream credential unavailable",
			"provider_model_id", up.row.ID, "credential_id", up.row.CredentialID)
		h.writeIngressError(w, r, http.StatusBadGateway, msgUpstreamCredentialUnavailable)
		return
	}
	target := toolsTargetURL(up, ep.path, r.URL.RawQuery)
	// 请求体直接流式使用 r.Body：不读取、不套 max-request-body-mb 限制；ContentLength 原样透传
	// （-1 保持 chunked）。
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, r.Body)
	if err != nil {
		logger.Error("tools upstream request build failed", "error", err, "provider_model_id", up.row.ID)
		h.writeIngressError(w, r, http.StatusBadGateway, msgToolsUpstreamRequestFailed)
		return
	}
	req.ContentLength = r.ContentLength
	copyCustomRequestHeaders(req.Header, r.Header)
	req.Header.Del("Cookie")
	for k, v := range credHeaders {
		req.Header.Set(k, v)
	}
	resp, err := provider.DoSSRFProtectedRequestNoRedirect(req, 0)
	if err != nil {
		logger.Error("tools upstream request failed", "error", err, "provider_model_id", up.row.ID)
		h.writeIngressError(w, r, http.StatusBadGateway, msgToolsUpstreamRequestFailed)
		return
	}
	defer resp.Body.Close()

	// 仅 200 且 JSON 响应才做“有结果”判定；其余状态与类型一律按数量 0 记账。
	var parser *toolsBillableParser
	if resp.StatusCode == http.StatusOK && toolsJSONContentType(resp.Header.Get("Content-Type")) {
		parser = newToolsBillableParser(ep.kind)
	}

	copyCustomResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			// 先投递判定器再写客户端：写客户端失败或中断时，已读到的结果仍能入账。
			if parser != nil {
				parser.Feed(buf[:n])
			}
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				logger.Warn("tools response write failed",
					"error", writeErr, "provider_model_id", up.row.ID, "status", resp.StatusCode,
					"elapsed_ms", time.Since(start).Milliseconds())
				break
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				logger.Warn("tools upstream response read failed",
					"error", readErr, "provider_model_id", up.row.ID, "status", resp.StatusCode,
					"elapsed_ms", time.Since(start).Milliseconds())
			}
			break
		}
	}

	var quantity int64
	if parser != nil && parser.Billable() {
		quantity = 1
	}
	h.recordToolsUsage(r.Context(), key, resolved, ep, resp.StatusCode, quantity, start)
}

// recordToolsUsage 记录 Tools 请求用量：quantity 为 1 表示判定到可计费结果，否则 0；
// 结算限流租约并把配额预占交给同步记账入口（脱离请求取消，独立超时）。
func (h *Handler) recordToolsUsage(
	ctx context.Context,
	key *model.APIKey,
	resolved *model.Resolved,
	ep toolsEndpoint,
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
		Endpoint:        ep.endpoint,
		StatusCode:      statusCode,
		UsageQuantity:   quantity,
		Latency:         int(time.Since(start).Milliseconds()),
		CreatedAt:       start.UTC(),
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
		logger.Error("tools usage record failed",
			"error", err, "provider_model_id", resolved.ProviderModelID,
			"api_key_id", key.ID, "status", statusCode)
		return
	}
	if qs != nil {
		qs.markSettled()
	}
}

// HandleToolsPrefixed 供根兜底 handler 在 http.NotFound 之前调用，分派
// /{provider}/v1/tools/search 与 /{provider}/v1/tools/fetch。
// 命中并写出响应时返回 true；不匹配时返回 false 且不写响应。
//
// 与 HandleFilesPrefixed 同理：首段通配模式无法与 /admin/ 等子树模式注册在同一 ServeMux，
// 故按转义路径分段还原（与 ServeMux 通配段语义一致），补齐 PathValue 与 r.Pattern 后复用规范 handler。
func (h *Handler) HandleToolsPrefixed(w http.ResponseWriter, r *http.Request) bool {
	escaped := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	segs := strings.Split(escaped, "/")
	if r.Method != http.MethodPost || len(segs) != 4 || segs[1] != "v1" || segs[2] != "tools" {
		return false
	}
	rawProvider, err := url.PathUnescape(segs[0])
	if err != nil {
		return false
	}
	// 与 toolsProviderFromRequest 同口径：小写归一后限定 [a-z0-9_-]{1,64}。
	providerName := strings.ToLower(strings.TrimSpace(rawProvider))
	if !filesProviderPattern.MatchString(providerName) {
		return false
	}
	var next http.HandlerFunc
	pattern := ""
	switch segs[3] {
	case "search":
		next, pattern = h.handleToolsSearch, "POST /{provider}/v1/tools/search"
	case "fetch":
		next, pattern = h.handleToolsFetch, "POST /{provider}/v1/tools/fetch"
	default:
		return false
	}
	r2 := r.Clone(r.Context())
	r2.SetPathValue("provider", providerName)
	r2.Pattern = pattern
	h.withGroupTreeCache(next)(w, r2)
	return true
}
