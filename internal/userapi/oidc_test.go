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
	stdcrypto "crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/auth"
	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/ratelimit"
	"github.com/tencentcloud/aigate/internal/userapi"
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

// mockOIDPKeyID 是 mock IdP 公布并签入 ID Token 头部的唯一密钥 ID。
const mockOIDPKeyID = "k1"

// mockOIDPCallbackRedirectURI 是 enableOIDC 配置的 public_base_url 推导出的回调地址。
const mockOIDPCallbackRedirectURI = "https://aigate.example.com/api/auth/oidc/callback"

// mockOIDP 是测试用的最小 OIDC IdP：提供 discovery、token 与 JWKS 端点。
// 授权步骤不发生真实网络跳转：beginOIDCLogin 从 start 跳转中取出 nonce 与 PKCE 挑战回填到 idp，
// doCallback 再把授权码直接送回回调，token 端点据此校验 PKCE 并签发带正确 nonce 的 ID Token。
type mockOIDP struct {
	srv           *httptest.Server
	issuer        string
	authEndpoint  string
	tokenEndpoint string
	jwksURI       string

	// key 是 JWKS 公布的 RSA 签名密钥。
	key *rsa.PrivateKey

	// mu 保护可在测试用例之间替换的字段（handler 在独立 goroutine 中读取）。
	mu sync.Mutex
	// signKey 非空时代替 key 签 ID Token（构造签名错误的用例）。
	signKey *rsa.PrivateKey
	// claims 是本次签发 ID Token 的自定义声明；iss/aud/nonce/exp/iat/sub 默认值由 mock 填充。
	claims map[string]any
	// tokenStatus 非零时 token 端点直接返回该状态码。
	tokenStatus int
	// nonce / codeChallenge 来自最近一次 start 跳转，供 token 端点签 nonce 与校验 PKCE。
	nonce         string
	codeChallenge string
}

// startMockOIDP 起一个 http loopback 的 mock IdP，返回 discovery 指向自身的地址信息。
func startMockOIDP(t *testing.T) *mockOIDP {
	t.Helper()
	providerSetAllowPrivateUpstreams(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate mock idp rsa key: %v", err)
	}
	idp := &mockOIDP{
		key:    key,
		claims: map[string]any{"email": "alice@example.com", "email_verified": true, "name": "Alice"},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 idp.issuer,
			"authorization_endpoint": idp.issuer + "/authorize",
			"token_endpoint":         idp.issuer + "/token",
			"jwks_uri":               idp.issuer + "/jwks",
		}); err != nil {
			t.Errorf("encode discovery document: %v", err)
		}
	})
	mux.HandleFunc("/token", idp.tokenHandler(t))
	mux.HandleFunc("/jwks", idp.jwksHandler(t))
	idp.srv = httptest.NewServer(mux)
	t.Cleanup(idp.srv.Close)
	idp.issuer = idp.srv.URL
	idp.authEndpoint = idp.issuer + "/authorize"
	idp.tokenEndpoint = idp.issuer + "/token"
	idp.jwksURI = idp.issuer + "/jwks"
	return idp
}

// setClaims 替换后续签发的 ID Token 自定义声明。
func (idp *mockOIDP) setClaims(claims map[string]any) {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	idp.claims = claims
}

// setSignKey 指定后续签发 ID Token 使用的私钥；nil 表示恢复 JWKS 公布的密钥。
func (idp *mockOIDP) setSignKey(key *rsa.PrivateKey) {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	idp.signKey = key
}

// setTokenStatus 指定 token 端点直接返回的状态码；0 表示正常签发。
func (idp *mockOIDP) setTokenStatus(status int) {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	idp.tokenStatus = status
}

// setAuthorization 登记最近一次 start 跳转中的 nonce 与 PKCE 挑战。
func (idp *mockOIDP) setAuthorization(nonce, challenge string) {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	idp.nonce = nonce
	idp.codeChallenge = challenge
}

// jwksHandler 返回带 kid=k1 的测试 RSA 公钥 JWKS 文档。
func (idp *mockOIDP) jwksHandler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pub := idp.key.PublicKey
		doc := map[string]any{"keys": []any{map[string]string{
			"kty": "RSA",
			"kid": mockOIDPKeyID,
			"alg": "RS256",
			"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		}}}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(doc); err != nil {
			t.Errorf("encode jwks document: %v", err)
		}
	}
}

// tokenHandler 处理 /token：校验表单 code / code_verifier（PKCE S256）/ redirect_uri，
// 按当前 claims 与登记的 nonce 签发 ID Token；tokenStatus 非零时直接返回该状态码。
func (idp *mockOIDP) tokenHandler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "malformed token request", http.StatusBadRequest)
			return
		}
		code := r.PostForm.Get("code")
		verifier := r.PostForm.Get("code_verifier")
		redirectURI := r.PostForm.Get("redirect_uri")
		if code == "" || verifier == "" || redirectURI != mockOIDPCallbackRedirectURI {
			http.Error(w, "invalid token request", http.StatusBadRequest)
			return
		}
		idp.mu.Lock()
		challenge := idp.codeChallenge
		nonce := idp.nonce
		status := idp.tokenStatus
		signKey := idp.signKey
		claims := make(map[string]any, len(idp.claims))
		for k, v := range idp.claims {
			claims[k] = v
		}
		idp.mu.Unlock()
		if signKey == nil {
			signKey = idp.key
		}
		if challenge == "" || testPKCEChallenge(verifier) != challenge {
			http.Error(w, "invalid pkce verifier", http.StatusBadRequest)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		now := time.Now()
		claims["iss"] = idp.issuer
		claims["aud"] = "cid"
		claims["nonce"] = nonce
		claims["iat"] = now.Unix()
		claims["exp"] = now.Add(5 * time.Minute).Unix()
		if _, ok := claims["sub"]; !ok {
			claims["sub"] = "mock-subject"
		}
		raw, err := signIDTokenRaw(signKey, claims)
		if err != nil {
			t.Errorf("sign id token in mock token endpoint: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]string{"id_token": raw}); err != nil {
			t.Errorf("encode token response: %v", err)
		}
	}
}

// testPKCEChallenge 计算 PKCE S256 挑战（与生产实现一致，供 mock token 端点校验 code_verifier）。
func testPKCEChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// signIDToken 用指定 RSA 私钥按 RS256 签发测试 ID Token（头部 alg=RS256、kid=k1）。
func signIDToken(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	raw, err := signIDTokenRaw(key, claims)
	if err != nil {
		t.Fatalf("sign mock id token: %v", err)
	}
	return raw
}

// signIDTokenRaw 是 signIDToken 的无 testing 版本，供 mock IdP 的 HTTP handler 调用。
func signIDTokenRaw(key *rsa.PrivateKey, claims map[string]any) (string, error) {
	headerJSON, err := json.Marshal(map[string]string{"alg": "RS256", "kid": mockOIDPKeyID})
	if err != nil {
		return "", err
	}
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, stdcrypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// enableOIDC 构造启用 OIDC 所需的最小启动配置（不再写入数据库）。
func enableOIDC(t *testing.T, issuer string) userapi.OIDCConfig {
	t.Helper()
	return userapi.OIDCConfig{
		Enabled:       true,
		IssuerURL:     issuer,
		ClientID:      "cid",
		ClientSecret:  "sec",
		DisplayName:   "Corp SSO",
		PublicBaseURL: "https://aigate.example.com",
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

// startOIDCRequest 发起一次 start 请求（不跟随重定向），返回授权 URL 中的
// state / nonce / code_challenge 与浏览器绑定 Cookie。
func startOIDCRequest(t *testing.T, baseURL string) (state, nonce, challenge string, cookie *http.Cookie) {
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
	q := loc.Query()
	state = q.Get("state")
	if state == "" {
		t.Fatal("start redirect missing state query")
	}
	cookie = findCookie(resp.Cookies(), auth.OIDCStateCookieName)
	if cookie == nil {
		t.Fatal("start response missing state binding cookie")
	}
	return state, q.Get("nonce"), q.Get("code_challenge"), cookie
}

// startOIDC 发起一次 start 请求，返回授权 URL 查询中的 state 与绑定 Cookie。
func startOIDC(t *testing.T, baseURL string) (string, *http.Cookie) {
	t.Helper()
	state, _, _, cookie := startOIDCRequest(t, baseURL)
	return state, cookie
}

// beginOIDCLogin 发起登录 start 并把授权跳转中的 nonce 与 PKCE 挑战登记到 mock IdP，
// 返回 state 与浏览器绑定 Cookie，供 doCallback 模拟 IdP 回跳。
func beginOIDCLogin(t *testing.T, srv *httptest.Server, idp *mockOIDP) (string, *http.Cookie) {
	t.Helper()
	state, nonce, challenge, cookie := startOIDCRequest(t, srv.URL)
	if nonce == "" || challenge == "" {
		t.Fatalf("start redirect missing nonce (%q) or code_challenge (%q)", nonce, challenge)
	}
	idp.setAuthorization(nonce, challenge)
	return state, cookie
}

// doCallback 直接请求回调地址（不跟随重定向），模拟 IdP 携带 state 与授权码回跳。
// 调用方负责关闭响应 Body。
func doCallback(t *testing.T, srv *httptest.Server, state, code string, cookie *http.Cookie) *http.Response {
	t.Helper()
	values := url.Values{}
	if state != "" {
		values.Set("state", state)
	}
	if code != "" {
		values.Set("code", code)
	}
	resp, err := getNoRedirect(t, srv.URL+"/api/auth/oidc/callback?"+values.Encode(), cookie)
	if err != nil {
		t.Fatalf("GET /api/auth/oidc/callback: %v", err)
	}
	return resp
}

// assertOIDCSuccess 断言回调成功：302 到 /ui/、下发会话 Cookie 且清除 OIDC 绑定 Cookie。
// 返回会话 Cookie，并关闭响应 Body。
func assertOIDCSuccess(t *testing.T, resp *http.Response) *http.Cookie {
	t.Helper()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("callback success status: want %d, got %d", http.StatusFound, resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != "/ui/" {
		t.Fatalf("callback success Location = %q, want %q", got, "/ui/")
	}
	session := findCookie(resp.Cookies(), auth.SessionCookieName)
	if session == nil || session.Value == "" {
		t.Fatalf("callback success missing %s cookie: %v", auth.SessionCookieName, resp.Header.Values("Set-Cookie"))
	}
	assertOIDCStateCookieCleared(t, resp)
	return session
}

// assertOIDCFailure 断言回调失败：302 到登录页错误提示、清除绑定 Cookie、不下发会话 Cookie，
// 并关闭响应 Body。
func assertOIDCFailure(t *testing.T, resp *http.Response) {
	t.Helper()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("callback failure status: want %d, got %d", http.StatusFound, resp.StatusCode)
	}
	if got, want := resp.Header.Get("Location"), "/ui/login?sso_error=1"; got != want {
		t.Fatalf("callback failure Location = %q, want %q", got, want)
	}
	if c := findCookie(resp.Cookies(), auth.SessionCookieName); c != nil {
		t.Fatalf("callback failure must not set %s cookie: %+v", auth.SessionCookieName, c)
	}
	assertOIDCStateCookieCleared(t, resp)
}

// assertOIDCStateCookieCleared 断言响应清除了 OIDC 登录绑定 Cookie。
func assertOIDCStateCookieCleared(t *testing.T, resp *http.Response) {
	t.Helper()
	c := findCookie(resp.Cookies(), auth.OIDCStateCookieName)
	if c == nil {
		t.Fatalf("response must clear %s cookie: %v", auth.OIDCStateCookieName, resp.Header.Values("Set-Cookie"))
	}
	if c.Value != "" || c.MaxAge >= 0 {
		t.Fatalf("response must clear %s cookie, got value=%q max-age=%d", auth.OIDCStateCookieName, c.Value, c.MaxAge)
	}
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
	t.Parallel()

	srvDisabled, _ := newOIDCServer(t, userapi.OIDCConfig{})

	status, body := doRequest(t, srvDisabled, http.MethodGet, "/api/auth/providers", "", nil)
	assertStatus(t, status, http.StatusOK, body)
	const wantDisabled = `{"oidc":{"enabled":false,"display_name":""}}`
	if got := strings.TrimSpace(string(body)); got != wantDisabled {
		t.Fatalf("providers disabled response: want %s, got %s", wantDisabled, got)
	}

	srvEnabled, _ := newOIDCServer(t, userapi.OIDCConfig{Enabled: true, DisplayName: "Corp SSO"})
	status, body = doRequest(t, srvEnabled, http.MethodGet, "/api/auth/providers", "", nil)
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
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))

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
	t.Parallel()

	srv, _ := newOIDCServer(t, userapi.OIDCConfig{})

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

	status, providersBody := doRequest(t, srv, http.MethodGet, "/api/auth/providers", "", nil)
	assertStatus(t, status, http.StatusOK, providersBody)
	got := mustDecode[oidcProvidersResp](t, providersBody)
	if got.OIDC.Enabled || got.OIDC.DisplayName != "" {
		t.Errorf("providers disabled = %+v, want disabled with empty display_name", got.OIDC)
	}
}

func TestOIDCStartRequiresBarePublicBaseURL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		publicBaseURL string
	}{
		{name: "empty", publicBaseURL: ""},
		{name: "with path", publicBaseURL: "https://aigate.example.com/ui"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := userapi.OIDCConfig{
				Enabled:       true,
				IssuerURL:     "https://idp.example.com",
				ClientID:      "cid",
				ClientSecret:  "sec",
				DisplayName:   "Corp SSO",
				PublicBaseURL: tc.publicBaseURL,
			}
			srv, _ := newOIDCServer(t, cfg)

			resp, err := getNoRedirect(t, srv.URL+"/api/auth/oidc/start")
			if err != nil {
				t.Fatalf("GET /api/auth/oidc/start: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("start status: want %d, got %d", http.StatusFound, resp.StatusCode)
			}
			if got, want := resp.Header.Get("Location"), "/ui/login?sso_error=1"; got != want {
				t.Fatalf("start Location = %q, want %q", got, want)
			}
			if c := findCookie(resp.Cookies(), auth.OIDCStateCookieName); c != nil {
				t.Fatalf("invalid public_base_url must not set state cookie: %+v", c)
			}

			status, body := doRequest(t, srv, http.MethodGet, "/api/auth/providers", "", nil)
			assertStatus(t, status, http.StatusOK, body)
			got := mustDecode[oidcProvidersResp](t, body)
			if !got.OIDC.Enabled {
				t.Errorf("providers enabled: want enabled true, got false")
			}
			if got.OIDC.DisplayName != "Corp SSO" {
				t.Errorf("providers display_name: want %q, got %q", "Corp SSO", got.OIDC.DisplayName)
			}
		})
	}
}

func TestOIDCCallbackRejectsInvalidPublicBaseURL(t *testing.T) {
	cases := []struct {
		name          string
		publicBaseURL string
	}{
		{name: "empty", publicBaseURL: ""},
		{name: "with path", publicBaseURL: "https://aigate.example.com/ui"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			idp := startMockOIDP(t)
			good := enableOIDC(t, idp.issuer)
			srvGood, store := newOIDCServer(t, good)
			state, cookie := beginOIDCLogin(t, srvGood, idp)

			bad := good
			bad.PublicBaseURL = tc.publicBaseURL
			srvBad := newOIDCServerOn(t, store, nil, bad)
			assertOIDCFailure(t, doCallback(t, srvBad, state, "good-code", cookie))
		})
	}
}

func TestOIDCStartRateLimited(t *testing.T) {
	idp := startMockOIDP(t)
	srv, _ := newOIDCServerWithLimiter(t, ratelimit.NewMemory(), enableOIDC(t, idp.issuer))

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
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	srv, _ := newOIDCServer(t, enableOIDC(t, failing.URL))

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
	idp := startMockOIDP(t)
	srv, _ := newOIDCServer(t, enableOIDC(t, idp.issuer))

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
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))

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
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))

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

// ---------------------------------------------------------------------------
// 测试：OIDC 回调、自动建号与会话下发
// ---------------------------------------------------------------------------

func TestOIDCCallbackCreatesUserAndSession(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	idp.setClaims(map[string]any{
		"email":          "alice@example.com",
		"email_verified": true,
		"name":           "Alice",
	})

	state, cookie := beginOIDCLogin(t, srv, idp)
	session := assertOIDCSuccess(t, doCallback(t, srv, state, "good-code", cookie))

	ctx := context.Background()
	user, err := store.GetUserByEmail(ctx, "alice@example.com")
	if err != nil {
		t.Fatalf("created sso user not found by email: %v", err)
	}
	if user.Role != model.RoleUser {
		t.Errorf("created sso user role = %q, want %q", user.Role, model.RoleUser)
	}
	if user.Type != model.UserTypeUser {
		t.Errorf("created sso user type = %q, want %q", user.Type, model.UserTypeUser)
	}
	if !user.Enabled {
		t.Error("created sso user must be enabled")
	}
	if user.Username != "alice" {
		t.Errorf("created sso user username = %q, want alice", user.Username)
	}
	if user.DisplayName != "Alice" {
		t.Errorf("created sso user display_name = %q, want Alice", user.DisplayName)
	}
	if user.PasswordHash != "" {
		t.Errorf("created sso user password_hash = %q, want empty", user.PasswordHash)
	}
	if user.APITokenHash != "" {
		t.Errorf("created sso user api_token_hash = %q, want empty", user.APITokenHash)
	}

	resp, body := doSessionRequest(t, srv, http.MethodGet, "/api/user/me", session, "", nil)
	assertStatus(t, resp.StatusCode, http.StatusOK, body)
	me := mustDecode[meResp](t, body)
	if me.Role != model.RoleUser {
		t.Errorf("me role = %q, want %q", me.Role, model.RoleUser)
	}
}

func TestOIDCCallbackMatchesExistingAdminAndKeepsRole(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	adminID, _ := seedLoginUser(t, store, "admin", model.RoleAdmin, "admin@corp.test", "pw123456", true)
	idp.setClaims(map[string]any{
		"email":          "Admin@Corp.Test ",
		"email_verified": true,
		"name":           "IdP Admin",
	})

	state, cookie := beginOIDCLogin(t, srv, idp)
	assertOIDCSuccess(t, doCallback(t, srv, state, "good-code", cookie))

	ctx := context.Background()
	user, err := store.GetUserByID(ctx, adminID)
	if err != nil {
		t.Fatalf("get existing admin: %v", err)
	}
	if user.Role != model.RoleAdmin {
		t.Errorf("existing admin role = %q, want %q", user.Role, model.RoleAdmin)
	}
	if user.Username != "admin" {
		t.Errorf("existing admin username = %q, want admin", user.Username)
	}
	if user.DisplayName != "" {
		t.Errorf("existing admin display_name must not be overwritten, got %q", user.DisplayName)
	}
	if user.PasswordHash == "" {
		t.Error("existing admin password_hash must not be cleared")
	}
	if user.APITokenHash == "" {
		t.Error("existing admin api_token_hash must not be cleared")
	}
	users, err := store.ListUsers(ctx)
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("existing admin match must not create users, got %d users", len(users))
	}
}

func TestOIDCCallbackUsernameCollisionUsesSuffix(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	_, _ = seedLoginUser(t, store, "alice", model.RoleUser, "other@example.com", "", true)
	idp.setClaims(map[string]any{
		"email":          "alice@corp.test",
		"email_verified": true,
		"name":           "Alice",
	})

	state, cookie := beginOIDCLogin(t, srv, idp)
	assertOIDCSuccess(t, doCallback(t, srv, state, "good-code", cookie))

	user, err := store.GetUserByEmail(context.Background(), "alice@corp.test")
	if err != nil {
		t.Fatalf("created sso user not found by email: %v", err)
	}
	if user.Username != "alice-2" {
		t.Errorf("collided username = %q, want %q", user.Username, "alice-2")
	}
}

func TestOIDCCallbackLongUsernameCollisionKeepsSuffixWithinLimit(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	// 本地部分超过 128 字节，截断后的 128 字节用户名先被占用，触发 -2 后缀。
	truncatedBase := strings.Repeat("a", 128)
	_, _ = seedLoginUser(t, store, truncatedBase, model.RoleUser, "other@example.com", "", true)
	longEmail := strings.Repeat("a", 140) + "@example.com"
	idp.setClaims(map[string]any{
		"email":          longEmail,
		"email_verified": true,
		"name":           "Long",
	})

	state, cookie := beginOIDCLogin(t, srv, idp)
	assertOIDCSuccess(t, doCallback(t, srv, state, "good-code", cookie))

	user, err := store.GetUserByEmail(context.Background(), longEmail)
	if err != nil {
		t.Fatalf("created long local-part sso user not found: %v", err)
	}
	if len(user.Username) > 128 {
		t.Errorf("collided long username length = %d, want <= 128", len(user.Username))
	}
	if !strings.HasSuffix(user.Username, "-2") {
		t.Errorf("collided long username = %q, want -2 suffix", user.Username)
	}
}

func TestOIDCCallbackUserFieldsFallback(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	ctx := context.Background()

	loginWithClaims := func(claims map[string]any) {
		t.Helper()
		idp.setClaims(claims)
		state, cookie := beginOIDCLogin(t, srv, idp)
		assertOIDCSuccess(t, doCallback(t, srv, state, "good-code", cookie))
	}

	// 无 name 声明时 DisplayName 退到 preferred_username。
	loginWithClaims(map[string]any{
		"email":              "pref@example.com",
		"email_verified":     true,
		"preferred_username": "alice.p",
	})
	pref, err := store.GetUserByEmail(ctx, "pref@example.com")
	if err != nil {
		t.Fatalf("created preferred_username user not found: %v", err)
	}
	if pref.DisplayName != "alice.p" {
		t.Errorf("display_name with preferred_username = %q, want alice.p", pref.DisplayName)
	}

	// name 与 preferred_username 都缺时 DisplayName 退到邮箱本地部分。
	loginWithClaims(map[string]any{
		"email":          "bob@example.com",
		"email_verified": true,
	})
	bob, err := store.GetUserByEmail(ctx, "bob@example.com")
	if err != nil {
		t.Fatalf("created local-part user not found: %v", err)
	}
	if bob.DisplayName != "bob" {
		t.Errorf("display_name local-part fallback = %q, want bob", bob.DisplayName)
	}

	// 超长本地部分按 UTF-8 安全截断到 128 字节且仍能登录成功。
	longEmail := strings.Repeat("a", 140) + "@example.com"
	loginWithClaims(map[string]any{
		"email":          longEmail,
		"email_verified": true,
	})
	long, err := store.GetUserByEmail(ctx, longEmail)
	if err != nil {
		t.Fatalf("created long local-part user not found: %v", err)
	}
	if len(long.Username) == 0 || len(long.Username) > 128 {
		t.Errorf("truncated username length = %d, want 1..128", len(long.Username))
	}
	if len(long.DisplayName) > 128 {
		t.Errorf("truncated display_name length = %d, want <= 128", len(long.DisplayName))
	}
}

func TestOIDCCallbackRejectsDisabledUser(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	id, _ := seedLoginUser(t, store, "alice", model.RoleUser, "alice@example.com", "secret123", false)
	ctx := context.Background()
	before, err := store.GetUserByID(ctx, id)
	if err != nil {
		t.Fatalf("get disabled user: %v", err)
	}

	state, cookie := beginOIDCLogin(t, srv, idp)
	assertOIDCFailure(t, doCallback(t, srv, state, "good-code", cookie))

	after, err := store.GetUserByID(ctx, id)
	if err != nil {
		t.Fatalf("re-read disabled user: %v", err)
	}
	if !reflect.DeepEqual(*before, *after) {
		t.Errorf("disabled user must not be modified:\nbefore=%+v\nafter=%+v", before, after)
	}
}

func TestOIDCCallbackRejectsProjectType(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	id, _ := seedLoginUser(t, store, "project-account", model.RoleUser, "proj@corp.test", "", true)
	ctx := context.Background()
	if _, err := store.UpdateUser(ctx, id, map[string]any{"type": model.UserTypeProject}); err != nil {
		t.Fatalf("mark user as project type: %v", err)
	}
	before, err := store.GetUserByID(ctx, id)
	if err != nil {
		t.Fatalf("get project-type user: %v", err)
	}
	idp.setClaims(map[string]any{
		"email":          "proj@corp.test",
		"email_verified": true,
		"name":           "Project",
	})

	state, cookie := beginOIDCLogin(t, srv, idp)
	assertOIDCFailure(t, doCallback(t, srv, state, "good-code", cookie))

	after, err := store.GetUserByID(ctx, id)
	if err != nil {
		t.Fatalf("re-read project-type user: %v", err)
	}
	if !reflect.DeepEqual(*before, *after) {
		t.Errorf("project-type user must not be modified:\nbefore=%+v\nafter=%+v", before, after)
	}
	users, err := store.ListUsers(ctx)
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("project-type email match must not create users, got %d users", len(users))
	}
}

func TestOIDCCallbackRejectsMissingOrUnverifiedEmail(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	ctx := context.Background()

	cases := []struct {
		name   string
		claims map[string]any
	}{
		{name: "missing email", claims: map[string]any{"email_verified": true, "name": "Alice"}},
		{name: "invalid email", claims: map[string]any{"email": "not-an-email", "email_verified": true, "name": "Alice"}},
		{name: "unverified email", claims: map[string]any{"email": "alice@example.com", "email_verified": false, "name": "Alice"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			idp.setClaims(tc.claims)
			state, cookie := beginOIDCLogin(t, srv, idp)
			assertOIDCFailure(t, doCallback(t, srv, state, "good-code", cookie))
		})
	}
	users, err := store.ListUsers(ctx)
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	if len(users) != 0 {
		t.Fatalf("rejected email claims must not create users, got %d users", len(users))
	}
}

func TestOIDCCallbackRejectsMissingOrMismatchedCookie(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	ctx := context.Background()

	// 无 Cookie：绑定校验失败且状态行不得被消费。
	state, _ := beginOIDCLogin(t, srv, idp)
	assertOIDCFailure(t, doCallback(t, srv, state, "good-code", nil))
	if _, err := store.ConsumeOIDCLoginState(ctx, auth.HashSessionToken(state), time.Now()); err != nil {
		t.Fatalf("missing binding cookie must not consume state row: %v", err)
	}

	// Cookie 与 query state 不一致：绑定校验失败且状态行不得被消费。
	state2, cookie2 := beginOIDCLogin(t, srv, idp)
	tampered := &http.Cookie{Name: auth.OIDCStateCookieName, Value: cookie2.Value + "x"}
	assertOIDCFailure(t, doCallback(t, srv, state2, "good-code", tampered))
	if _, err := store.ConsumeOIDCLoginState(ctx, auth.HashSessionToken(state2), time.Now()); err != nil {
		t.Fatalf("mismatched binding cookie must not consume state row: %v", err)
	}
}

func TestOIDCCallbackRejectsReplayedState(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))

	state, cookie := beginOIDCLogin(t, srv, idp)
	assertOIDCSuccess(t, doCallback(t, srv, state, "good-code", cookie))

	assertOIDCFailure(t, doCallback(t, srv, state, "good-code", cookie))
	users, err := store.ListUsers(context.Background())
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("replayed state callback must not create users, got %d users", len(users))
	}
}

func TestOIDCCallbackRejectsExpiredStateAndProviderError(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	ctx := context.Background()
	now := time.Now()

	// 过期状态行：Cookie 与 state 匹配但状态已过期。
	const expiredState = "expired-state-plaintext"
	if err := store.CreateOIDCLoginState(ctx, &model.OIDCLoginState{
		StateHash:    auth.HashSessionToken(expiredState),
		Nonce:        "expired-nonce",
		CodeVerifier: "expired-verifier",
		ExpiresAt:    now.Add(-time.Minute),
		CreatedAt:    now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("seed expired callback state: %v", err)
	}
	expiredCookie := &http.Cookie{Name: auth.OIDCStateCookieName, Value: expiredState}
	assertOIDCFailure(t, doCallback(t, srv, expiredState, "good-code", expiredCookie))

	// 合法 state 但 IdP 返回 error：状态行已被消费，不得再次可用。
	state, cookie := beginOIDCLogin(t, srv, idp)
	values := url.Values{}
	values.Set("state", state)
	values.Set("error", "access_denied")
	resp, err := getNoRedirect(t, srv.URL+"/api/auth/oidc/callback?"+values.Encode(), cookie)
	if err != nil {
		t.Fatalf("callback with provider error: %v", err)
	}
	assertOIDCFailure(t, resp)
	if _, err := store.ConsumeOIDCLoginState(ctx, auth.HashSessionToken(state), time.Now()); !model.IsNotFound(err) {
		t.Fatalf("provider error callback must leave state consumed: want not found, got %v", err)
	}
}

func TestOIDCCallbackRejectsInvalidIDToken(t *testing.T) {
	idp := startMockOIDP(t)
	srv, store := newOIDCServer(t, enableOIDC(t, idp.issuer))
	ctx := context.Background()

	// IdP 用 JWKS 之外的密钥签 ID Token。
	wrongKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate wrong signing key: %v", err)
	}
	idp.setSignKey(wrongKey)
	state, cookie := beginOIDCLogin(t, srv, idp)
	assertOIDCFailure(t, doCallback(t, srv, state, "good-code", cookie))

	// token 端点返回 500。
	idp.setSignKey(nil)
	idp.setTokenStatus(http.StatusInternalServerError)
	state2, cookie2 := beginOIDCLogin(t, srv, idp)
	assertOIDCFailure(t, doCallback(t, srv, state2, "good-code", cookie2))

	users, err := store.ListUsers(ctx)
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	if len(users) != 0 {
		t.Fatalf("invalid id_token or token endpoint failure must not create users, got %d users", len(users))
	}
}
