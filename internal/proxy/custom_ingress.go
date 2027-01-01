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
)

// 自定义透传入口的对外错误文案（恒英文，不做 i18n）。
const msgCustomPricingUnavailable = "custom route pricing is not configured"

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

	// 价目快照在准入后读取（与既有数据面顺序一致），供记账与计量构造使用。
	var price model.AIModelPrice
	spec := passthroughSpec{
		kind:         KindCustom,
		logName:      "custom passthrough",
		endpoint:     "/custom",
		method:       r.Method,
		credentialID: up.CredentialID,
		afterAdmission: func(w http.ResponseWriter, r *http.Request, key *model.APIKey, resolved *model.Resolved) bool {
			p, ok, err := h.customPricingSnapshot(r.Context(), up.ID)
			if err != nil {
				logger.Error("custom passthrough load pricing failed",
					"error", err, "provider_model_id", up.ID, "key_id", key.ID)
				h.writeIngressError(w, r, http.StatusInternalServerError, msgInternalError)
				return false
			}
			if !ok || p.PricingMode == "" {
				h.writeIngressError(w, r, http.StatusServiceUnavailable, msgCustomPricingUnavailable)
				return false
			}
			price = p
			return true
		},
		buildTarget: func(r *http.Request) (string, error) {
			return buildCustomTargetURL(up.URL, rest, r.URL.RawQuery)
		},
		newMeter: func(resp *http.Response) passthroughMeter {
			if !isSuccessStatus(resp.StatusCode) {
				return nil
			}
			switch price.PricingMode {
			case model.PricingModePerCall:
				return perCallMeter{}
			case model.PricingModeField:
				return &customFieldMeter{
					parser: customusage.NewParser(resp.Header.Get("Content-Type"), price.UsageField, price.UsageAggregate),
					route:  name, contentType: resp.Header.Get("Content-Type"),
				}
			}
			return nil
		},
	}
	h.runPassthrough(w, r, key, resolved, spec, start)
}
