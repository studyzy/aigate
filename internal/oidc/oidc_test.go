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

package oidc_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/oidc"
)

// discoveryDoc 构造一份指向给定 issuer 与端点的 discovery JSON。
func discoveryDoc(issuer, authEndpoint, tokenEndpoint, jwksURI string) map[string]any {
	return map[string]any{
		"issuer":                                issuer,
		"authorization_endpoint":                authEndpoint,
		"token_endpoint":                        tokenEndpoint,
		"jwks_uri":                              jwksURI,
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic"},
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode discovery response: %v", err)
	}
}

func testConfig(srv *httptest.Server) oidc.Config {
	return oidc.Config{
		Issuer:       srv.URL,
		ClientID:     "client+id",
		ClientSecret: "secret/value=",
		RedirectURI:  "https://app.example.com/callback",
		HTTPClient:   srv.Client(),
	}
}

func TestDiscoverParsesMetadata(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			t.Errorf("unexpected discovery path: %s", r.URL.Path)
		}
		writeJSON(t, w, discoveryDoc(
			srv.URL,
			srv.URL+"/authorize",
			srv.URL+"/token",
			srv.URL+"/jwks",
		))
	}))
	defer srv.Close()

	meta, err := oidc.Discover(context.Background(), testConfig(srv))
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	if meta.Issuer != srv.URL {
		t.Errorf("Issuer = %q, want %q", meta.Issuer, srv.URL)
	}
	if meta.AuthorizationEndpoint != srv.URL+"/authorize" {
		t.Errorf("AuthorizationEndpoint = %q", meta.AuthorizationEndpoint)
	}
	if meta.TokenEndpoint != srv.URL+"/token" {
		t.Errorf("TokenEndpoint = %q", meta.TokenEndpoint)
	}
	if meta.JWKSURI != srv.URL+"/jwks" {
		t.Errorf("JWKSURI = %q", meta.JWKSURI)
	}
	if len(meta.TokenAuthMethods) != 1 || meta.TokenAuthMethods[0] != "client_secret_basic" {
		t.Errorf("TokenAuthMethods = %v, want [client_secret_basic]", meta.TokenAuthMethods)
	}
}

func TestDiscoverRejectsIssuerMismatch(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, discoveryDoc(
			"https://other.example.com",
			srv.URL+"/authorize",
			srv.URL+"/token",
			srv.URL+"/jwks",
		))
	}))
	defer srv.Close()

	if _, err := oidc.Discover(context.Background(), testConfig(srv)); err == nil {
		t.Fatal("Discover() expected error for issuer mismatch, got nil")
	}
}

type rejectTransport struct {
	called bool
}

func (t *rejectTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.called = true
	return nil, errors.New("unexpected request")
}

func TestDiscoverAllowsHTTPForLoopbackIssuer(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, discoveryDoc(
			srv.URL,
			srv.URL+"/authorize",
			srv.URL+"/token",
			srv.URL+"/jwks",
		))
	}))
	defer srv.Close()

	meta, err := oidc.Discover(context.Background(), testConfig(srv))
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	if meta.TokenEndpoint != srv.URL+"/token" {
		t.Errorf("TokenEndpoint = %q, want %q", meta.TokenEndpoint, srv.URL+"/token")
	}
}

func TestDiscoverRejectsNonHTTPSIssuer(t *testing.T) {
	rt := &rejectTransport{}
	cfg := oidc.Config{
		Issuer:       "http://idp.example.com",
		ClientID:     "client",
		ClientSecret: "secret",
		RedirectURI:  "https://app.example.com/callback",
		HTTPClient:   &http.Client{Transport: rt},
	}
	if _, err := oidc.Discover(context.Background(), cfg); err == nil {
		t.Fatal("Discover() expected error for non-https issuer, got nil")
	}
	if rt.called {
		t.Fatal("Discover() must not send a request for a rejected issuer")
	}
}

func TestDiscoverRejectsIncompleteMetadata(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doc := discoveryDoc(
			srv.URL,
			srv.URL+"/authorize",
			"",
			srv.URL+"/jwks",
		)
		writeJSON(t, w, doc)
	}))
	defer srv.Close()

	if _, err := oidc.Discover(context.Background(), testConfig(srv)); err == nil {
		t.Fatal("Discover() expected error for missing token_endpoint, got nil")
	}
}

func TestDiscoverRejectsNonJSONResponse(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body>not json</body></html>"))
	}))
	defer srv.Close()

	if _, err := oidc.Discover(context.Background(), testConfig(srv)); err == nil {
		t.Fatal("Discover() expected error for non-JSON response, got nil")
	}
}

func TestDiscoverRejectsOversizedResponse(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// 合法 JSON 前缀 + 超过 1 MiB 的空白，确保因体积而不是 JSON 语法被拒。
		_, _ = w.Write([]byte(`{"issuer":"` + srv.URL + `","authorization_endpoint":"` +
			srv.URL + `/authorize","token_endpoint":"` + srv.URL + `/token","jwks_uri":"` +
			srv.URL + `/jwks"}`))
		_, _ = w.Write([]byte(strings.Repeat(" ", (1<<20)+16)))
	}))
	defer srv.Close()

	if _, err := oidc.Discover(context.Background(), testConfig(srv)); err == nil {
		t.Fatal("Discover() expected error for oversized response, got nil")
	}
}

func TestAuthCodeURLIncludesPKCEAndState(t *testing.T) {
	cfg := oidc.Config{
		ClientID:    "client-1",
		RedirectURI: "https://app.example.com/callback",
	}
	meta := &oidc.ProviderMetadata{
		AuthorizationEndpoint: "https://idp.example.com/authorize",
	}
	raw := cfg.AuthCodeURL(meta, "state-1", "nonce-1", "challenge-1")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("AuthCodeURL parse error = %v", err)
	}
	if u.Scheme+"://"+u.Host+u.Path != meta.AuthorizationEndpoint {
		t.Errorf("base URL = %q, want %q", u.Scheme+"://"+u.Host+u.Path, meta.AuthorizationEndpoint)
	}
	q := u.Query()
	want := map[string]string{
		"response_type":         "code",
		"client_id":             "client-1",
		"redirect_uri":          "https://app.example.com/callback",
		"scope":                 "openid email profile",
		"state":                 "state-1",
		"nonce":                 "nonce-1",
		"code_challenge":        "challenge-1",
		"code_challenge_method": "S256",
	}
	for k, v := range want {
		if got := q.Get(k); got != v {
			t.Errorf("query %s = %q, want %q", k, got, v)
		}
	}
}

func TestExchangeCodeUsesClientSecretBasic(t *testing.T) {
	const clientID = "client+id"
	const clientSecret = "secret/value="
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" {
			t.Errorf("unexpected token path: %s", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			t.Errorf("Content-Type = %q, want application/x-www-form-urlencoded", ct)
		}
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString(
			[]byte(url.QueryEscape(clientID)+":"+url.QueryEscape(clientSecret)),
		)
		if got := r.Header.Get("Authorization"); got != wantAuth {
			t.Errorf("Authorization = %q, want %q", got, wantAuth)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		for k, want := range map[string]string{
			"grant_type":    "authorization_code",
			"code":          "code-1",
			"redirect_uri":  "https://app.example.com/callback",
			"code_verifier": "verifier-1",
		} {
			if got := r.PostFormValue(k); got != want {
				t.Errorf("form %s = %q, want %q", k, got, want)
			}
		}
		if got := r.PostFormValue("client_secret"); got != "" {
			t.Errorf("form client_secret must be absent with basic auth, got %q", got)
		}
		writeJSON(t, w, map[string]any{"id_token": "id-1"})
	}))
	defer srv.Close()

	cfg := testConfig(srv)
	cfg.ClientID = clientID
	cfg.ClientSecret = clientSecret
	meta := &oidc.ProviderMetadata{
		TokenEndpoint:    srv.URL + "/token",
		TokenAuthMethods: []string{"client_secret_basic"},
	}
	idToken, err := oidc.ExchangeCode(context.Background(), cfg, meta, "code-1", "verifier-1")
	if err != nil {
		t.Fatalf("ExchangeCode() error = %v", err)
	}
	if idToken != "id-1" {
		t.Errorf("idToken = %q, want %q", idToken, "id-1")
	}
}

func TestExchangeCodeUsesPostAuthWhenBasicUnsupported(t *testing.T) {
	const clientID = "client+id"
	const clientSecret = "secret/value="
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("Authorization = %q, want empty for post auth", got)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		for k, want := range map[string]string{
			"grant_type":    "authorization_code",
			"code":          "code-1",
			"redirect_uri":  "https://app.example.com/callback",
			"code_verifier": "verifier-1",
			"client_id":     clientID,
			"client_secret": clientSecret,
		} {
			if got := r.PostFormValue(k); got != want {
				t.Errorf("form %s = %q, want %q", k, got, want)
			}
		}
		writeJSON(t, w, map[string]any{"id_token": "id-2"})
	}))
	defer srv.Close()

	cfg := testConfig(srv)
	cfg.ClientID = clientID
	cfg.ClientSecret = clientSecret
	meta := &oidc.ProviderMetadata{
		TokenEndpoint:    srv.URL + "/token",
		TokenAuthMethods: []string{"client_secret_post"},
	}
	idToken, err := oidc.ExchangeCode(context.Background(), cfg, meta, "code-1", "verifier-1")
	if err != nil {
		t.Fatalf("ExchangeCode() error = %v", err)
	}
	if idToken != "id-2" {
		t.Errorf("idToken = %q, want %q", idToken, "id-2")
	}
}

func TestExchangeCodeRejectsErrorResponse(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":"invalid_grant","error_description":"secret-code-1"}`)
	}))
	defer srv.Close()

	cfg := testConfig(srv)
	meta := &oidc.ProviderMetadata{TokenEndpoint: srv.URL + "/token"}
	_, err := oidc.ExchangeCode(context.Background(), cfg, meta, "secret-code-1", "verifier-1")
	if err == nil {
		t.Fatal("ExchangeCode() expected error for non-200 response, got nil")
	}
	if strings.Contains(err.Error(), "secret-code-1") || strings.Contains(err.Error(), cfg.ClientSecret) {
		t.Errorf("error must not leak code or client secret: %v", err)
	}
}

func TestExchangeCodeRejectsMissingIDToken(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{"access_token": "at-1"})
	}))
	defer srv.Close()

	cfg := testConfig(srv)
	meta := &oidc.ProviderMetadata{TokenEndpoint: srv.URL + "/token"}
	if _, err := oidc.ExchangeCode(context.Background(), cfg, meta, "code-1", "verifier-1"); err == nil {
		t.Fatal("ExchangeCode() expected error for missing id_token, got nil")
	}
}
