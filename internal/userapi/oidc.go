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

package userapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aigate/internal/auth"
	"aigate/internal/crypto"
	"aigate/internal/httpx"
	"aigate/internal/model"
	"aigate/internal/oidc"
	"aigate/internal/ratelimit"
)

// OIDC 登录公开路由的限流与路径约束。
const (
	// oidcStartIPLimit 是同一 IP 每分钟允许发起 OIDC 登录流程的次数。
	oidcStartIPLimit = 60
	// oidcCallbackPath 是 OIDC 回调路径，用于拼装 redirect_uri（需与回调路由保持一致）。
	oidcCallbackPath = "/api/auth/oidc/callback"
	// oidcFailureRedirect 是 OIDC 登录失败时重建到登录页的错误提示地址。
	oidcFailureRedirect = "/ui/login?sso_error=1"
)

// oidcProviderInfo 是登录页可见的 OIDC 公开信息（不含 issuer 与任何密钥）。
type oidcProviderInfo struct {
	Enabled     bool   `json:"enabled"`
	DisplayName string `json:"display_name"`
}

// oidcProvidersResponse 是 GET /api/auth/providers 的响应体。
type oidcProvidersResponse struct {
	OIDC oidcProviderInfo `json:"oidc"`
}

// handleOIDCProviders 实现 GET /api/auth/providers：返回登录页是否需要展示 SSO 入口与展示名。
func handleOIDCProviders(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, oidcProvidersResponse{OIDC: oidcProviderInfo{
			Enabled:     st.OIDCEnabled,
			DisplayName: st.OIDCDisplayName,
		}})
	}
}

// handleOIDCStart 实现 GET /api/auth/oidc/start：按当前设置发起一次授权码 + PKCE 登录流程。
// 未启用返回 404；内部错误或发现失败只跳转登录页错误提示，不泄露任何敏感值。
func handleOIDCStart(store *model.Store, limiter ratelimit.Limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		st, err := store.GetOIDCSettings(ctx)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		if !st.Enabled {
			httpx.WriteError(w, http.StatusNotFound, "oidc login is not enabled")
			return
		}
		if limiter != nil {
			scopes := []ratelimit.Scope{{
				Kind:  ratelimit.RPM,
				Key:   "oidc:start:ip:" + clientIP(r),
				Limit: oidcStartIPLimit,
				Class: "oidc_start_ip",
			}}
			decision, err := limiter.Reserve(ctx, scopes, 0, time.Now())
			if err != nil {
				// 限流后端异常时放行（fail-open），不阻塞登录入口。
				slog.Warn("oidc start rate limit check failed", "error", err)
			} else if !decision.Allowed {
				w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(decision.RetryAfter)))
				httpx.WriteError(w, http.StatusTooManyRequests, "too many requests")
				return
			}
		}

		cfg := oidc.Config{
			Issuer:       st.IssuerURL,
			ClientID:     st.ClientID,
			ClientSecret: st.ClientSecret,
			RedirectURI:  oidcRedirectURI(st.PublicBaseURL),
		}
		meta, err := oidc.Discover(ctx, cfg)
		if err != nil {
			slog.Warn("oidc start failed", "stage", "discover", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		state, err := randomOIDCSecret()
		if err != nil {
			slog.Warn("oidc start failed", "stage", "generate state", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		nonce, err := randomOIDCSecret()
		if err != nil {
			slog.Warn("oidc start failed", "stage", "generate nonce", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		verifier, err := randomOIDCSecret()
		if err != nil {
			slog.Warn("oidc start failed", "stage", "generate verifier", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		sealedVerifier, err := crypto.Seal(verifier)
		if err != nil {
			slog.Warn("oidc start failed", "stage", "seal verifier", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		now := time.Now()
		if err := store.CreateOIDCLoginState(ctx, &model.OIDCLoginState{
			StateHash:    auth.HashSessionToken(state),
			Nonce:        nonce,
			CodeVerifier: sealedVerifier,
			ExpiresAt:    now.Add(auth.OIDCStateTTL),
			CreatedAt:    now,
		}); err != nil {
			slog.Warn("oidc start failed", "stage", "create login state", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		if err := store.DeleteExpiredOIDCLoginStates(ctx, now); err != nil {
			// 过期状态清理是尽力而为，失败不阻塞登录。
			slog.Warn("delete expired oidc login states failed", "error", err)
		}

		auth.SetOIDCStateCookie(w, r, state)
		http.Redirect(w, r, cfg.AuthCodeURL(meta, state, nonce, pkceChallenge(verifier)), http.StatusFound)
	}
}

// randomOIDCSecret 生成 32 字节随机数的无填充 URL-safe base64 编码（state / nonce / PKCE verifier）。
func randomOIDCSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// pkceChallenge 计算 PKCE S256 挑战：code_verifier 的 SHA-256 的无填充 URL-safe base64。
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// oidcRedirectURI 把站点公开地址与回调路径拼成 redirect_uri。
func oidcRedirectURI(publicBaseURL string) string {
	return strings.TrimRight(publicBaseURL, "/") + oidcCallbackPath
}

// oidcFailureRedirectHandler 统一处理 OIDC 登录失败：只把浏览器重建到登录页并标记 sso_error；
// 失败阶段与错误原因由各调用点以 slog 记录（不含 state / nonce / verifier / token 等敏感值）。
func oidcFailureRedirectHandler(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, oidcFailureRedirect, http.StatusFound)
}
