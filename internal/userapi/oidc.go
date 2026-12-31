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
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tencentcloud/aigate/internal/auth"
	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/oidc"
	"github.com/tencentcloud/aigate/internal/ratelimit"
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

// OIDCConfig 是启动配置注入的 OIDC 单点登录配置。
// 与站点公开地址一起在启动时由 config 校验；handler 侧仍按需校验 public_base_url 形态。
type OIDCConfig struct {
	Enabled       bool
	IssuerURL     string
	ClientID      string
	ClientSecret  string
	DisplayName   string
	PublicBaseURL string
}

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
func handleOIDCProviders(cfg OIDCConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, oidcProvidersResponse{OIDC: oidcProviderInfo{
			Enabled:     cfg.Enabled,
			DisplayName: cfg.DisplayName,
		}})
	}
}

// handleOIDCStart 实现 GET /api/auth/oidc/start：按启动配置发起一次授权码 + PKCE 登录流程。
// 未启用返回 404；内部错误或发现失败只跳转登录页错误提示，不泄露任何敏感值。
func handleOIDCStart(store *model.Store, limiter ratelimit.Limiter, oidcCfg OIDCConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if !oidcCfg.Enabled {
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
				logger.Warn("oidc start rate limit check failed", "error", err)
			} else if !decision.Allowed {
				w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(decision.RetryAfter)))
				httpx.WriteError(w, http.StatusTooManyRequests, "too many requests")
				return
			}
		}
		if !oidcPublicBaseURLOK(oidcCfg.PublicBaseURL) {
			logger.Warn("oidc start failed", "stage", "validate config", "error", "public base url is missing or not a bare origin")
			oidcFailureRedirectHandler(w, r)
			return
		}

		cfg := oidc.Config{
			Issuer:       oidcCfg.IssuerURL,
			ClientID:     oidcCfg.ClientID,
			ClientSecret: oidcCfg.ClientSecret,
			RedirectURI:  oidcRedirectURI(oidcCfg.PublicBaseURL),
		}
		meta, err := oidc.Discover(ctx, cfg)
		if err != nil {
			logger.Warn("oidc start failed", "stage", "discover", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		state, err := randomOIDCSecret()
		if err != nil {
			logger.Warn("oidc start failed", "stage", "generate state", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		nonce, err := randomOIDCSecret()
		if err != nil {
			logger.Warn("oidc start failed", "stage", "generate nonce", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		verifier, err := randomOIDCSecret()
		if err != nil {
			logger.Warn("oidc start failed", "stage", "generate verifier", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		sealedVerifier, err := crypto.Seal(verifier)
		if err != nil {
			logger.Warn("oidc start failed", "stage", "seal verifier", "error", err)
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
			logger.Warn("oidc start failed", "stage", "create login state", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		if err := store.DeleteExpiredOIDCLoginStates(ctx, now); err != nil {
			// 过期状态清理是尽力而为，失败不阻塞登录。
			logger.Warn("delete expired oidc login states failed", "error", err)
		}

		auth.SetOIDCStateCookie(w, r, state)
		http.Redirect(w, r, cfg.AuthCodeURL(meta, state, nonce, pkceChallenge(verifier)), http.StatusFound)
	}
}

// handleOIDCCallback 实现 GET /api/auth/oidc/callback：浏览器绑定校验、状态行一次性消费、
// 授权码换 token、ID Token 校验、自动建号与会话下发。
// 任何失败都只把浏览器重建到登录页错误提示；失败阶段与错误原因以 logger 记录，
// 绝不记录或返回 state、nonce、code、code_verifier、token、client_secret 等敏感值。
func handleOIDCCallback(store *model.Store, oidcCfg OIDCConfig, onUserCreated func(uint)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		query := r.URL.Query()
		state := query.Get("state")

		// ① 浏览器绑定校验：Cookie 缺失或与 query state 不等时不消费状态行。
		binding, cookieErr := r.Cookie(auth.OIDCStateCookieName)
		if cookieErr != nil || state == "" || binding.Value == "" ||
			subtle.ConstantTimeCompare([]byte(binding.Value), []byte(state)) != 1 {
			logger.Warn("oidc callback failed", "stage", "browser state binding")
			auth.ClearOIDCStateCookie(w, r)
			oidcFailureRedirectHandler(w, r)
			return
		}
		// ② 绑定校验通过后立即清除绑定 Cookie（一次性浏览器凭据）。
		auth.ClearOIDCStateCookie(w, r)

		// ③ 原子消费状态行：不存在、已过期或已消费均按失败处理（防重放）。
		row, err := store.ConsumeOIDCLoginState(ctx, auth.HashSessionToken(state), time.Now())
		if err != nil {
			logger.Warn("oidc callback failed", "stage", "consume login state", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}

		// ④ IdP 返回错误或缺少授权码：状态行已消费，不再继续。
		if query.Has("error") || query.Has("error_description") || query.Get("code") == "" {
			logger.Warn("oidc callback failed", "stage", "provider response")
			oidcFailureRedirectHandler(w, r)
			return
		}

		// ⑤ 还原 PKCE verifier，按当前设置换 token 并校验 ID Token。
		verifier, err := crypto.Open(row.CodeVerifier)
		if err != nil {
			logger.Warn("oidc callback failed", "stage", "open code verifier", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		cfg, meta, ok := oidcCallbackConfig(ctx, store, oidcCfg)
		if !ok {
			oidcFailureRedirectHandler(w, r)
			return
		}
		idToken, err := oidc.ExchangeCode(ctx, cfg, meta, query.Get("code"), verifier)
		if err != nil {
			logger.Warn("oidc callback failed", "stage", "token exchange", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		claims, err := oidc.VerifyIDToken(ctx, cfg, meta, idToken, row.Nonce)
		if err != nil {
			logger.Warn("oidc callback failed", "stage", "verify id_token", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}

		// ⑥ 声明校验：邮箱必须规范化合法；显式声明未验证的邮箱一律拒绝。
		email, err := auth.NormalizeEmail(claims.Email)
		if err != nil {
			logger.Warn("oidc callback failed", "stage", "normalize email", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		if claims.EmailVerified != nil && !*claims.EmailVerified {
			logger.Warn("oidc callback failed", "stage", "email not verified")
			oidcFailureRedirectHandler(w, r)
			return
		}

		// ⑦ 复用既有账号或自动创建普通用户。
		user, err := ensureOIDCUser(ctx, store, claims, email)
		if err != nil {
			logger.Warn("oidc callback failed", "stage", "ensure user", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}
		// Enqueue 幂等：复用既有用户时调用同样安全，可用于补偿尚未开通的映射。
		if onUserCreated != nil && user != nil {
			onUserCreated(user.ID)
		}

		// ⑧ 下发与密码登录一致的会话。
		if _, err := issueUserSession(w, r, store, user); err != nil {
			logger.Warn("oidc callback failed", "stage", "issue session", "error", err)
			oidcFailureRedirectHandler(w, r)
			return
		}

		// ⑨ 成功跳转 Web UI 首页。
		http.Redirect(w, r, "/ui/", http.StatusFound)
	}
}

// oidcCallbackConfig 按启动配置构造回调使用的 OIDC 配置并拉取 discovery 文档。
// 未启用、配置项缺失或 discovery 失败时记录阶段日志并返回 ok=false。
func oidcCallbackConfig(ctx context.Context, store *model.Store, oidcCfg OIDCConfig) (oidc.Config, *oidc.ProviderMetadata, bool) {
	if !oidcCfg.Enabled || strings.TrimSpace(oidcCfg.IssuerURL) == "" || strings.TrimSpace(oidcCfg.ClientID) == "" {
		logger.Warn("oidc callback failed", "stage", "load settings", "error", "oidc login is not configured")
		return oidc.Config{}, nil, false
	}
	if !oidcPublicBaseURLOK(oidcCfg.PublicBaseURL) {
		logger.Warn("oidc callback failed", "stage", "validate config", "error", "public base url is missing or not a bare origin")
		return oidc.Config{}, nil, false
	}
	cfg := oidc.Config{
		Issuer:       oidcCfg.IssuerURL,
		ClientID:     oidcCfg.ClientID,
		ClientSecret: oidcCfg.ClientSecret,
		RedirectURI:  oidcRedirectURI(oidcCfg.PublicBaseURL),
	}
	meta, err := oidc.Discover(ctx, cfg)
	if err != nil {
		logger.Warn("oidc callback failed", "stage", "discover", "error", err)
		return oidc.Config{}, nil, false
	}
	return cfg, meta, true
}

// ensureOIDCUser 按规范化邮箱复用或自动创建普通用户。
// 既有账号仅在启用且为普通用户（type=user）时直接复用，绝不修改其角色、分组、配额等任何字段；
// 既有账号被禁用或为项目类型时返回英文错误。新建用户不设置密码与 API token 哈希，分组为 0。
func ensureOIDCUser(ctx context.Context, store *model.Store, claims *oidc.Claims, email string) (*model.User, error) {
	existing, err := store.GetUserByEmail(ctx, email)
	if err == nil {
		return oidcReusableUser(existing)
	}
	if !model.IsNotFound(err) {
		return nil, fmt.Errorf("lookup user by email: %w", err)
	}

	base := oidcUsernameBase(email)
	displayName := oidcDisplayName(claims, email)
	for i := 0; i < 50; i++ {
		suffix := ""
		if i > 0 {
			suffix = fmt.Sprintf("-%d", i+1)
		}
		// 后缀计入用户名 128 字节上限：先按后缀长度收紧基础名再拼接，避免最终候选超长。
		username := truncateUTF8(base, 128-len(suffix)) + suffix
		_, lookupErr := store.GetUserByUsername(ctx, username)
		if lookupErr == nil {
			continue
		}
		if !model.IsNotFound(lookupErr) {
			return nil, fmt.Errorf("lookup user by username: %w", lookupErr)
		}
		u := &model.User{
			Username:    username,
			DisplayName: displayName,
			Email:       &email,
			Role:        model.RoleUser,
			Type:        model.UserTypeUser,
			Enabled:     true,
		}
		if err := store.CreateUser(ctx, u); err != nil {
			if !model.IsDuplicated(err) {
				return nil, fmt.Errorf("create user: %w", err)
			}
			// 唯一键冲突：并发首登可能已用同一邮箱建号，复用已落库账号；
			// 否则视为用户名被并发占用，继续尝试下一个后缀。
			concurrent, getErr := store.GetUserByEmail(ctx, email)
			if getErr == nil {
				return oidcReusableUser(concurrent)
			}
			if !model.IsNotFound(getErr) {
				return nil, fmt.Errorf("lookup user by email: %w", getErr)
			}
			continue
		}
		return u, nil
	}
	return nil, errors.New("no available username for sso user")
}

// oidcReusableUser 校验既有账号能否被 OIDC 登录复用：仅启用且为普通用户的账号可复用。
func oidcReusableUser(user *model.User) (*model.User, error) {
	if user.Enabled && user.Type == model.UserTypeUser {
		return user, nil
	}
	return nil, errors.New("sso user is disabled or not a person account")
}

// oidcUsernameBase 取规范化邮箱的本地部分作为用户名基础；本地部分为空时退回完整邮箱，
// 并按 UTF-8 字符边界截断到 128 字节。
func oidcUsernameBase(email string) string {
	local := strings.TrimSpace(strings.SplitN(email, "@", 2)[0])
	if local == "" {
		local = strings.TrimSpace(email)
	}
	return truncateUTF8(local, 128)
}

// oidcDisplayName 按 name → preferred_username → 邮箱本地部分的顺序取显示名，截断到 128 字节。
func oidcDisplayName(claims *oidc.Claims, email string) string {
	for _, raw := range []string{claims.Name, claims.PreferredUsername} {
		if name := truncateUTF8(strings.TrimSpace(raw), 128); name != "" {
			return name
		}
	}
	return oidcUsernameBase(email)
}

// truncateUTF8 按字节上限截断字符串，只在 UTF-8 字符边界处截断，不产生非法字节序列。
func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	used := 0
	for used < len(s) {
		_, size := utf8.DecodeRuneInString(s[used:])
		if size <= 0 {
			size = 1
		}
		if used+size > maxBytes {
			break
		}
		used += size
	}
	return s[:used]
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

// oidcPublicBaseURLOK 报告 public_base_url 是否可用于拼装 redirect_uri：
// 必须非空、可解析，且路径为空或仅为根路径 "/"（不允许带子路径）。
func oidcPublicBaseURLOK(publicBaseURL string) bool {
	if publicBaseURL == "" {
		return false
	}
	u, err := url.Parse(publicBaseURL)
	if err != nil {
		return false
	}
	return u.Path == "" || u.Path == "/"
}

// oidcFailureRedirectHandler 统一处理 OIDC 登录失败：只把浏览器重建到登录页并标记 sso_error；
// 失败阶段与错误原因由各调用点以 logger 记录（不含 state / nonce / verifier / token 等敏感值）。
func oidcFailureRedirectHandler(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, oidcFailureRedirect, http.StatusFound)
}
