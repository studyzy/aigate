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

// Package oidc 提供纯出站的 OIDC 客户端：发现（discovery）、授权 URL 构造、
// authorization code 换 token 与 ID Token 校验（见 idtoken.go）。
// 本包不访问数据库、不注册路由。
package oidc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tencentcloud/aigate/internal/provider"
)

const (
	// httpTimeout 是默认出站（经 SSRF 防护）请求的单次超时。
	httpTimeout = 10 * time.Second
	// maxResponseBytes 是 discovery / token / JWKS 响应的体积上限（1 MiB）。
	maxResponseBytes = 1 << 20
)

// Config 是 OIDC 客户端配置。
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURI  string
	// HTTPClient 供测试注入；为 nil 时走 provider 的 SSRF 防护出站。
	HTTPClient *http.Client
	// Now 供 ID Token 校验注入时钟。
	Now func() time.Time
}

// ProviderMetadata 是从 discovery 文档解析出的 IdP 端点与认证方式。
type ProviderMetadata struct {
	Issuer                string
	AuthorizationEndpoint string
	TokenEndpoint         string
	JWKSURI               string
	TokenAuthMethods      []string
}

// discoveryDocument 是 discovery 接口的 JSON 形态。
type discoveryDocument struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	TokenAuthMethods      []string `json:"token_endpoint_auth_methods_supported"`
}

// Discover 拉取并校验 OIDC discovery 文档。
//
// issuer 必须与文档中的 issuer 完全一致；各端点必须是绝对 https URL
// （仅 localhost / 127.0.0.1 允许 http），且不得带 userinfo、query 或 fragment。
func Discover(ctx context.Context, cfg Config) (*ProviderMetadata, error) {
	if err := validateEndpointURL(cfg.Issuer); err != nil {
		return nil, fmt.Errorf("oidc: invalid issuer: %w", err)
	}
	discoveryURL := strings.TrimRight(cfg.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discoveryURL, nil)
	if err != nil {
		return nil, fmt.Errorf("oidc: build discovery request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := cfg.do(req)
	if err != nil {
		return nil, fmt.Errorf("oidc: discovery request failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("oidc: discovery returned status %d", resp.StatusCode)
	}
	body, err := readBody(resp)
	if err != nil {
		return nil, err
	}
	var doc discoveryDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, errors.New("oidc: discovery response is not valid JSON")
	}
	if doc.Issuer != cfg.Issuer {
		return nil, errors.New("oidc: discovery issuer mismatch")
	}
	if err := validateEndpointURL(doc.AuthorizationEndpoint); err != nil {
		return nil, fmt.Errorf("oidc: invalid authorization_endpoint: %w", err)
	}
	if err := validateEndpointURL(doc.TokenEndpoint); err != nil {
		return nil, fmt.Errorf("oidc: invalid token_endpoint: %w", err)
	}
	if err := validateEndpointURL(doc.JWKSURI); err != nil {
		return nil, fmt.Errorf("oidc: invalid jwks_uri: %w", err)
	}
	return &ProviderMetadata{
		Issuer:                doc.Issuer,
		AuthorizationEndpoint: doc.AuthorizationEndpoint,
		TokenEndpoint:         doc.TokenEndpoint,
		JWKSURI:               doc.JWKSURI,
		TokenAuthMethods:      doc.TokenAuthMethods,
	}, nil
}

// AuthCodeURL 按授权码 + PKCE 流程构造授权端点 URL。
func (cfg Config) AuthCodeURL(meta *ProviderMetadata, state, nonce, codeChallenge string) string {
	values := url.Values{}
	values.Set("response_type", "code")
	values.Set("client_id", cfg.ClientID)
	values.Set("redirect_uri", cfg.RedirectURI)
	values.Set("scope", "openid email profile")
	values.Set("state", state)
	values.Set("nonce", nonce)
	values.Set("code_challenge", codeChallenge)
	values.Set("code_challenge_method", "S256")
	return meta.AuthorizationEndpoint + "?" + values.Encode()
}

// ExchangeCode 用授权码与 PKCE verifier 换取 IdP 的 ID Token。
//
// client 认证方式遵循 discovery 的 token_endpoint_auth_methods_supported：
// 该列表非空且不含 client_secret_basic 时用 client_secret_post，否则用 Basic。
// 错误文案不回显响应原文、授权码、client_secret 等敏感信息。
func ExchangeCode(ctx context.Context, cfg Config, meta *ProviderMetadata, code, codeVerifier string) (string, error) {
	if meta == nil {
		return "", errors.New("oidc: missing provider metadata")
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", cfg.RedirectURI)
	form.Set("code_verifier", codeVerifier)
	usePostAuth := len(meta.TokenAuthMethods) > 0 && !containsString(meta.TokenAuthMethods, "client_secret_basic")
	if usePostAuth {
		form.Set("client_id", cfg.ClientID)
		form.Set("client_secret", cfg.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, meta.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("oidc: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if !usePostAuth {
		// OIDC Basic 认证要求对 client_id / client_secret 各自 URI 转义后再拼接，
		// 与 Go 默认 SetBasicAuth 的原始拼接语义不同，故手工构造。
		credentials := url.QueryEscape(cfg.ClientID) + ":" + url.QueryEscape(cfg.ClientSecret)
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(credentials)))
	}
	resp, err := cfg.do(req)
	if err != nil {
		return "", fmt.Errorf("oidc: token request failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return "", fmt.Errorf("oidc: token endpoint returned status %d", resp.StatusCode)
	}
	body, err := readBody(resp)
	if err != nil {
		return "", err
	}
	var tokenResp struct {
		IDToken string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return "", errors.New("oidc: token response is not valid JSON")
	}
	if tokenResp.IDToken == "" {
		return "", errors.New("oidc: token response missing id_token")
	}
	return tokenResp.IDToken, nil
}

// do 统一出站路径：注入测试 client 时直接使用；否则走 provider 的 SSRF 防护请求
// （URL 校验、拨号重解析与重定向校验）。同包拉取 JWKS 复用同一路径。
func (cfg Config) do(req *http.Request) (*http.Response, error) {
	if cfg.HTTPClient != nil {
		return cfg.HTTPClient.Do(req)
	}
	return provider.DoSSRFProtectedRequest(req, httpTimeout)
}

// readBody 读取受限长度的响应体并关闭，超过 1 MiB 返回错误。
func readBody(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("oidc: read response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return nil, errors.New("oidc: response body exceeds size limit")
	}
	return body, nil
}

// validateEndpointURL 校验端点 URL：绝对 URL，scheme 为 https，仅当 host 为
// localhost / 127.0.0.1 时允许 http；不得含 userinfo、query 或 fragment。
func validateEndpointURL(raw string) error {
	if raw == "" {
		return errors.New("empty url")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("malformed url")
	}
	if !u.IsAbs() || u.Host == "" {
		return errors.New("url must be absolute")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("url must not contain userinfo, query or fragment")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		host := strings.ToLower(u.Hostname())
		if host == "localhost" || host == "127.0.0.1" {
			return nil
		}
		return errors.New("http url allowed only for localhost")
	default:
		return errors.New("url scheme must be https")
	}
}

// containsString 报告切片中是否包含目标字符串。
func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}
