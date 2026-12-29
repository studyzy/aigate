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

package userapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aigate/internal/auth"
	"aigate/internal/crypto"
	"aigate/internal/httpx"
	"aigate/internal/model"
	"aigate/internal/provider"
	"aigate/internal/ratelimit"
)

// ---------------------------------------------------------------------------
// 夹具：OIDC 公开路由
// ---------------------------------------------------------------------------

// providerSetAllowPrivateUpstreams 放行私网 / 回环上游（mock IdP 落在 127.0.0.1）；
// 用例结束还原为默认严格模式，保证用例间隔离。
// 注意：该开关是包级全局量，本包用例不得使用 t.Parallel。
func providerSetAllowPrivateUpstreams(t *testing.T) {
	t.Helper()
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(false) })
}

// mockOIDP 是测试用的最小 OIDC IdP：仅提供 discovery 文档，后续任务在其上扩展 token/JWKS。
type mockOIDP struct {
	srv           *httptest.Server
	issuer        string
	authEndpoint  string
	tokenEndpoint string
	jwksURI       string
}

// startMockOIDP 起一个 http loopback 的 mock IdP，返回 discovery 指向自身的地址信息。
func startMockOIDP(t *testing.T) *mockOIDP {
	t.Helper()
	providerSetAllowPrivateUpstreams(t)
	idp := &mockOIDP{}
	idp.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 idp.issuer,
			"authorization_endpoint": idp.issuer + "/authorize",
			"token_endpoint":         idp.issuer + "/token",
			"jwks_uri":               idp.issuer + "/jwks",
		}); err != nil {
			t.Errorf("encode discovery document: %v", err)
		}
	}))
	t.Cleanup(idp.srv.Close)
	idp.issuer = idp.srv.URL
	idp.authEndpoint = idp.issuer + "/authorize"
	idp.tokenEndpoint = idp.issuer + "/token"
	idp.jwksURI = idp.issuer + "/jwks"
	return idp
}

// enableOIDC 经设置写入启用 OIDC 所需的全部字段（测试未配置主密钥，secret 明文即合法存储）。
func enableOIDC(t *testing.T, store *model.Store, issuer string) {
	t.Helper()
	if _, err := store.UpdateSettings(context.Background(), map[string]any{
		"oidc_enabled":       true,
		"oidc_issuer_url":    issuer,
		"oidc_client_id":     "cid",
		"oidc_client_secret": "sec",
		"oidc_display_name":  "Corp SSO",
		"public_base_url":    "https://aigate.example.com",
	}); err != nil {
		t.Fatalf("enable OIDC settings: %v", err)
	}
}

// getNoRedirect 发送 GET 且不跟随重定向（保留 302 与 Set-Cookie 供断言）；调用方负责关闭 Body。
func getNoRedirect(t *testing.T, url string, cookies ...*http.Cookie) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("build request GET %s: %v", url, err)
	}
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return client.Do(req)
}

// findCookie 按名称在响应 Cookie 列表中查找，未命中返回 nil。
func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// startOIDC 发起一次 start 请求（不跟随重定向），返回授权 URL query 中的 state 与绑定 Cookie。
func startOIDC(t *testing.T, baseURL string) (string, *http.Cookie) {
	t.Helper()
	resp, err := getNoRedirect(t, baseURL+"/api/auth/oidc/start")
	if err != nil {
		t.Fatalf("GET /api/auth/oidc/start: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("start status: want %d, got %d", http.StatusFound, resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse start redirect location: %v", err)
	}
	state := loc.Query().Get("state")
	if state == "" {
		t.Fatal("start redirect missing state query")
	}
	cookie := findCookie(resp.Cookies(), auth.OIDCStateCookieName)
	if cookie == nil {
		t.Fatal("start response missing state binding cookie")
	}
	return state, cookie
}

// oidcProvidersResp 是 /api/auth/providers 的响应结构（仅测试使用）。
type oidcProvidersResp struct {
	OIDC struct {
		Enabled     bool   `json:"enabled"`
		DisplayName string `json:"display_name"`
	} `json:"oidc"`
}

// ---------------------------------------------------------------------------
// 测试
// ---------------------------------------------------------------------------

func TestOIDCProviders(t *testing.T) {
	srv, store := newTestServer(t)

	status, body := doRequest(t, srv, http.MethodGet, "/api/auth/providers", "", nil)
	assertStatus(t, status, http.StatusOK, body)
	const wantDisabled = `{"oidc":{"enabled":false,"display_name":""}}`
	if got := strings.TrimSpace(string(body)); got != wantDisabled {
		t.Fatalf("providers disabled response: want %s, got %s", wantDisabled, got)
	}

	enableOIDC(t, store, "https://idp.example.com")
	status, body = doRequest(t, srv, http.MethodGet, "/api/auth/providers", "", nil)
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[oidcProvidersResp](t, body)
	if !got.OIDC.Enabled {
		t.Errorf("providers enabled: want enabled true, got false")
	}
	if got.OIDC.DisplayName != "Corp SSO" {
		t.Errorf("providers display_name: want %q, got %q", "Corp SSO", got.OIDC.DisplayName)
	}
}

func TestOIDCStartRedirectsWithBindingCookieAndState(t *testing.T) {
	srv, store := newTestServer(t)
	idp := startMockOIDP(t)
	enableOIDC(t, store, idp.issuer)

	resp, err := getNoRedirect(t, srv.URL+"/api/auth/oidc/start")
	if err != nil {
		t.Fatalf("GET /api/auth/oidc/start: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("start status: want %d, got %d", http.StatusFound, resp.StatusCode)
	}
	location := resp.Header.Get("Location")
	if !strings.HasPrefix(location, idp.authEndpoint+"?") {
		t.Fatalf("start Location %q must start with %q", location, idp.authEndpoint+"?")
	}
	loc, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse start Location: %v", err)
	}
	q := loc.Query()
	if got := q.Get("code_challenge_method"); got != "S256" {
		t.Errorf("code_challenge_method = %q, want S256", got)
	}
	if got := q.Get("scope"); got != "openid email profile" {
		t.Errorf("scope = %q, want %q", got, "openid email profile")
	}
	if got := q.Get("client_id"); got != "cid" {
		t.Errorf("client_id = %q, want cid", got)
	}
	const wantRedirectURI = "https://aigate.example.com/api/auth/oidc/callback"
	if got := q.Get("redirect_uri"); got != wantRedirectURI {
		t.Errorf("redirect_uri = %q, want %q", got, wantRedirectURI)
	}
	state := q.Get("state")
	if state == "" {
		t.Fatal("state query must be non-empty")
	}
	if got := q.Get("nonce"); got == "" {
		t.Fatal("nonce query must be non-empty")
	}
	challenge := q.Get("code_challenge")
	if challenge == "" {
		t.Fatal("code_challenge query must be non-empty")
	}

	cookie := findCookie(resp.Cookies(), auth.OIDCStateCookieName)
	if cookie == nil {
		t.Fatalf("response missing %s cookie", auth.OIDCStateCookieName)
	}
	if cookie.Value != state {
		t.Errorf("binding cookie value = %q, want query state %q", cookie.Value, state)
	}
	if cookie.Path != "/api/auth/oidc" {
		t.Errorf("binding cookie path = %q, want /api/auth/oidc", cookie.Path)
	}
	if !cookie.HttpOnly {
		t.Error("binding cookie must be HttpOnly")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("binding cookie SameSite = %v, want Lax", cookie.SameSite)
	}
	if cookie.MaxAge != 600 {
		t.Errorf("binding cookie MaxAge = %d, want 600", cookie.MaxAge)
	}

	ctx := context.Background()
	now := time.Now()
	row, err := store.ConsumeOIDCLoginState(ctx, auth.HashSessionToken(state), now)
	if err != nil {
		t.Fatalf("consume state by hash: %v", err)
	}
	if row.Nonce != q.Get("nonce") {
		t.Errorf("stored nonce = %q, want query nonce %q", row.Nonce, q.Get("nonce"))
	}
	verifier, err := crypto.Open(row.CodeVerifier)
	if err != nil {
		t.Fatalf("open stored code_verifier: %v", err)
	}
	sum := sha256.Sum256([]byte(verifier))
	if got := base64.RawURLEncoding.EncodeToString(sum[:]); got != challenge {
		t.Errorf("PKCE challenge of stored verifier = %q, want query code_challenge %q", got, challenge)
	}
	if _, err := store.ConsumeOIDCLoginState(ctx, state, now); !model.IsNotFound(err) {
		t.Fatalf("plaintext state must not be stored: want not found, got %v", err)
	}
}

func TestOIDCStartDisabled404(t *testing.T) {
	srv, _ := newTestServer(t)

	resp, err := getNoRedirect(t, srv.URL+"/api/auth/oidc/start")
	if err != nil {
		t.Fatalf("GET /api/auth/oidc/start: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read start response: %v", err)
	}
	assertStatus(t, resp.StatusCode, http.StatusNotFound, body)
	errBody := mustDecode[httpx.ErrorBody](t, body)
	if errBody.Error.Message != "oidc login is not enabled" {
		t.Errorf("error message = %q, want %q", errBody.Error.Message, "oidc login is not enabled")
	}
}

func TestOIDCStartRateLimited(t *testing.T) {
	srv, store := newTestServerWithLimiter(t, ratelimit.NewMemory())
	idp := startMockOIDP(t)
	enableOIDC(t, store, idp.issuer)

	for i := 0; i < 60; i++ {
		resp, err := getNoRedirect(t, srv.URL+"/api/auth/oidc/start")
		if err != nil {
			t.Fatalf("start #%d: %v", i+1, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("start #%d: status want %d, got %d", i+1, http.StatusFound, resp.StatusCode)
		}
	}

	resp, err := getNoRedirect(t, srv.URL+"/api/auth/oidc/start")
	if err != nil {
		t.Fatalf("start #61: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("start #61: status want %d, got %d", http.StatusTooManyRequests, resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("429 response must include Retry-After header")
	}
}

func TestOIDCStartDiscoveryFailureRedirects(t *testing.T) {
	providerSetAllowPrivateUpstreams(t)
	srv, store := newTestServer(t)
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	enableOIDC(t, store, failing.URL)

	resp, err := getNoRedirect(t, srv.URL+"/api/auth/oidc/start")
	if err != nil {
		t.Fatalf("GET /api/auth/oidc/start: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("discovery failure status: want %d, got %d", http.StatusFound, resp.StatusCode)
	}
	if got, want := resp.Header.Get("Location"), "/ui/login?sso_error=1"; got != want {
		t.Fatalf("discovery failure Location = %q, want %q", got, want)
	}
	if c := findCookie(resp.Cookies(), auth.OIDCStateCookieName); c != nil {
		t.Fatalf("discovery failure must not set state cookie: %+v", c)
	}
}

func TestOIDCStartSecureCookieBehindProxy(t *testing.T) {
	srv, store := newTestServer(t)
	idp := startMockOIDP(t)
	enableOIDC(t, store, idp.issuer)

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/auth/oidc/start", nil)
	if err != nil {
		t.Fatalf("build start request: %v", err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/auth/oidc/start: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("start status: want %d, got %d", http.StatusFound, resp.StatusCode)
	}
	cookie := findCookie(resp.Cookies(), auth.OIDCStateCookieName)
	if cookie == nil {
		t.Fatal("start response missing state binding cookie")
	}
	if !cookie.Secure {
		t.Error("X-Forwarded-Proto=https binding cookie must be Secure")
	}
	if got := resp.Header.Get("Set-Cookie"); !strings.Contains(got, "Secure") {
		t.Errorf("X-Forwarded-Proto=https Set-Cookie must contain Secure: %q", got)
	}
}

func TestOIDCStartSecondStartOverwritesCookie(t *testing.T) {
	srv, store := newTestServer(t)
	idp := startMockOIDP(t)
	enableOIDC(t, store, idp.issuer)

	state1, cookie1 := startOIDC(t, srv.URL)
	state2, cookie2 := startOIDC(t, srv.URL)

	if state1 == state2 {
		t.Fatalf("two starts must yield distinct state values, both %q", state1)
	}
	if cookie1.Value != state1 {
		t.Errorf("first binding cookie = %q, want state %q", cookie1.Value, state1)
	}
	if cookie2.Value != state2 {
		t.Errorf("second binding cookie = %q, want state %q", cookie2.Value, state2)
	}
	if cookie2.Value == cookie1.Value {
		t.Errorf("second binding cookie must overwrite the first, both %q", cookie2.Value)
	}

	var n int64
	err := store.UnscopedDB().Model(&model.OIDCLoginState{}).
		Where("state_hash IN ?", []string{auth.HashSessionToken(state1), auth.HashSessionToken(state2)}).
		Count(&n).Error
	if err != nil {
		t.Fatalf("count state rows: %v", err)
	}
	if n != 2 {
		t.Fatalf("want 2 persisted state rows, got %d", n)
	}
}

func TestOIDCStartCleansExpiredStates(t *testing.T) {
	srv, store := newTestServer(t)
	idp := startMockOIDP(t)
	enableOIDC(t, store, idp.issuer)

	ctx := context.Background()
	now := time.Now()
	if err := store.CreateOIDCLoginState(ctx, &model.OIDCLoginState{
		StateHash:    "expired-state-hash",
		Nonce:        "expired-nonce",
		CodeVerifier: "expired-verifier",
		ExpiresAt:    now.Add(-time.Minute),
		CreatedAt:    now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("seed expired state: %v", err)
	}

	startOIDC(t, srv.URL)

	var n int64
	if err := store.UnscopedDB().Model(&model.OIDCLoginState{}).
		Where("expires_at <= ?", time.Now()).
		Count(&n).Error; err != nil {
		t.Fatalf("count expired state rows: %v", err)
	}
	if n != 0 {
		t.Fatalf("expired state rows must be cleaned, remaining %d", n)
	}
}
