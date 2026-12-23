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

// Package agentgw 实现 A2A Agent 网关：上游卡片发现与改写、注册表快照、卡片端点与 JSON-RPC 转发。
package agentgw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"aigate/internal/model"
	"aigate/internal/provider"
)

const (
	// defaultDiscoverTimeout 是未显式配置超时时的卡片发现整请求超时。
	defaultDiscoverTimeout = 60 * time.Second
	// maxCardBytes 是卡片响应体的大小上限（1 MiB）。
	maxCardBytes = 1 << 20
	// wellKnownCardPath 与 legacyWellKnownPath 是 card_url 仅为基地址时依次尝试的发现路径。
	wellKnownCardPath   = "/.well-known/agent-card.json"
	legacyWellKnownPath = "/.well-known/agent.json"
)

// DiscoveredCard 是一次卡片发现的产物：上游卡片原始快照与算出的 JSON-RPC 运行时视图。
type DiscoveredCard struct {
	Card            json.RawMessage
	JSONRPCURL      string
	ProtocolVersion string
}

// cardInterface 是卡片接口条目，兼容 v1 supportedInterfaces 与 v0.3 additionalInterfaces。
type cardInterface struct {
	URL             string `json:"url"`
	ProtocolBinding string `json:"protocolBinding"`
	ProtocolVersion string `json:"protocolVersion"`
	Transport       string `json:"transport"`
}

// cardDocument 只解析接口选择所需的字段，其余业务字段不参与。
type cardDocument struct {
	URL                  string           `json:"url"`
	PreferredTransport   string           `json:"preferredTransport"`
	ProtocolVersion      string           `json:"protocolVersion"`
	SupportedInterfaces  *[]cardInterface `json:"supportedInterfaces"`
	AdditionalInterfaces []cardInterface  `json:"additionalInterfaces"`
}

// rewrittenInterface 是 v1 形状下游卡片的唯一接口条目。
type rewrittenInterface struct {
	URL             string `json:"url"`
	ProtocolBinding string `json:"protocolBinding"`
	ProtocolVersion string `json:"protocolVersion"`
}

// rewrittenAdditionalInterface 是 v0.3 形状下游卡片的唯一附加接口条目。
type rewrittenAdditionalInterface struct {
	URL       string `json:"url"`
	Transport string `json:"transport"`
}

// DiscoverCard 拉取上游卡片并选出 JSON-RPC 接口。
//
// authMode=credential 时要求 credentialID 非零且凭据可用，发现请求与重定向都只向
// card_url 同源发起；选定的 JSON-RPC 接口若与 card_url 不同源则拒绝。
// authMode=none 时忽略凭据并允许接口跨源。其余 authMode 直接报错。
func DiscoverCard(ctx context.Context, store *model.Store, cardURL, authMode string, credentialID uint, timeout time.Duration) (*DiscoveredCard, error) {
	base, err := parseCardBaseURL(cardURL)
	if err != nil {
		return nil, err
	}

	var headers map[string]string
	switch authMode {
	case model.AgentAuthModeNone:
		// 无鉴权：忽略 credentialID，允许接口跨源。
	case model.AgentAuthModeCredential:
		if credentialID == 0 {
			return nil, errors.New("credential id is required when auth mode is credential")
		}
		headers, err = credentialHeaders(ctx, store, credentialID)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported auth mode %q", authMode)
	}

	if timeout <= 0 {
		timeout = defaultDiscoverTimeout
	}
	client := &http.Client{
		Timeout:   timeout,
		Transport: provider.SSRFSafeTransport(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			origin := base
			if len(via) > 0 {
				origin = via[0].URL
			}
			if !sameOrigin(origin, req.URL) {
				return errors.New("cross-origin redirect is not allowed")
			}
			return nil
		},
	}

	candidates := cardCandidates(base)
	var lastErr error
	for _, candidate := range candidates {
		body, err := fetchCardBody(ctx, client, candidate, headers)
		if err != nil {
			lastErr = err
			continue
		}
		doc, err := decodeCardDocument(body)
		if err != nil {
			return nil, err
		}
		rpcURL, version, err := selectJSONRPCInterface(doc)
		if err != nil {
			return nil, err
		}
		if authMode == model.AgentAuthModeCredential {
			parsed, parseErr := url.Parse(rpcURL)
			if parseErr != nil || !sameOrigin(base, parsed) {
				return nil, fmt.Errorf("agent JSON-RPC interface %q has different origin than card_url", rpcURL)
			}
		}
		return &DiscoveredCard{Card: body, JSONRPCURL: rpcURL, ProtocolVersion: version}, nil
	}
	if lastErr == nil {
		lastErr = errors.New("agent card discovery failed")
	}
	return nil, lastErr
}

// parseCardBaseURL 校验 card_url：必须是绝对 http/https 且不含 userinfo。
func parseCardBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid card_url: %w", err)
	}
	if !isHTTPURL(u) {
		return nil, errors.New("invalid card_url: must be an absolute http or https URL")
	}
	if u.User != nil {
		return nil, errors.New("invalid card_url: userinfo is not allowed")
	}
	return u, nil
}

// cardCandidates 返回待请求的卡片地址：基地址依次走两个 well-known 路径，否则只请求原地址。
func cardCandidates(base *url.URL) []*url.URL {
	if base.Path != "" && base.Path != "/" {
		return []*url.URL{base}
	}
	modern := *base
	modern.Path = wellKnownCardPath
	modern.RawPath = ""
	modern.RawQuery = ""
	modern.ForceQuery = false
	modern.Fragment = ""
	legacy := modern
	legacy.Path = legacyWellKnownPath
	return []*url.URL{&modern, &legacy}
}

// fetchCardBody 发起一次 GET 并读取不超过 maxCardBytes 的响应体。
func fetchCardBody(ctx context.Context, client *http.Client, target *url.URL, headers map[string]string) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("build agent card request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch agent card %s: %w", target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("fetch agent card %s: unexpected status %d", target, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCardBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read agent card %s: %w", target, err)
	}
	if len(body) > maxCardBytes {
		return nil, fmt.Errorf("fetch agent card %s: body exceeds %d bytes", target, maxCardBytes)
	}
	return json.RawMessage(body), nil
}

// decodeCardDocument 解析响应体并确认其为 JSON 对象。
func decodeCardDocument(body json.RawMessage) (*cardDocument, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("agent card is not a JSON object")
	}
	var doc cardDocument
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("decode agent card: %w", err)
	}
	return &doc, nil
}

// selectJSONRPCInterface 按 v1 优先、v0.3 回退的规则选出 JSON-RPC 接口与协议版本。
func selectJSONRPCInterface(doc *cardDocument) (string, string, error) {
	if doc.SupportedInterfaces != nil {
		for _, item := range *doc.SupportedInterfaces {
			if !strings.EqualFold(strings.TrimSpace(item.ProtocolBinding), "JSONRPC") {
				continue
			}
			if u, ok := absoluteHTTPURL(item.URL); ok {
				return u, versionOrFallback(item.ProtocolVersion, doc.ProtocolVersion), nil
			}
		}
		return "", "", errors.New("agent has no JSON-RPC interface")
	}

	if u, ok := absoluteHTTPURL(doc.URL); ok {
		if transport := strings.TrimSpace(doc.PreferredTransport); transport == "" || strings.EqualFold(transport, "JSONRPC") {
			return u, strings.TrimSpace(doc.ProtocolVersion), nil
		}
	}
	for _, item := range doc.AdditionalInterfaces {
		if !strings.EqualFold(strings.TrimSpace(item.Transport), "JSONRPC") {
			continue
		}
		if u, ok := absoluteHTTPURL(item.URL); ok {
			return u, versionOrFallback(item.ProtocolVersion, doc.ProtocolVersion), nil
		}
	}
	return "", "", errors.New("agent has no JSON-RPC interface")
}

// versionOrFallback 在接口未声明协议版本时回落到卡片顶层版本。
func versionOrFallback(version, fallback string) string {
	if v := strings.TrimSpace(version); v != "" {
		return v
	}
	return strings.TrimSpace(fallback)
}

// absoluteHTTPURL 校验并返回绝对 http(s) URL；不合法时返回 false。
func absoluteHTTPURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || !isHTTPURL(u) {
		return "", false
	}
	return trimmed, true
}

// isHTTPURL 判断 URL 是否为带 host 的绝对 http/https 地址。
func isHTTPURL(u *url.URL) bool {
	if u == nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}

// sameOrigin 判断两个 URL 是否同源：scheme 大小写不敏感相等且 host（含端口）相等。
func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// RewriteCard 把上游卡片改写为面向下游的卡片：接口指向网关、认证换成网关密钥，
// 同时保留上游业务元数据并移除上游发现/签名信息。
func RewriteCard(card json.RawMessage, gatewayBase, name, description, protocolVersion string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(card, &fields); err != nil {
		return nil, fmt.Errorf("invalid agent card: %w", err)
	}
	if fields == nil {
		return nil, errors.New("invalid agent card: not a JSON object")
	}

	gatewayURL := strings.TrimRight(gatewayBase, "/") + "/a2a/" + name

	if hasJSONValue(fields["supportedInterfaces"]) {
		ifaces, err := json.Marshal([]rewrittenInterface{{
			URL:             gatewayURL,
			ProtocolBinding: "JSONRPC",
			ProtocolVersion: protocolVersion,
		}})
		if err != nil {
			return nil, fmt.Errorf("encode agent card interfaces: %w", err)
		}
		fields["supportedInterfaces"] = ifaces
		delete(fields, "url")
		delete(fields, "preferredTransport")
		delete(fields, "additionalInterfaces")
	} else {
		urlRaw, err := json.Marshal(gatewayURL)
		if err != nil {
			return nil, fmt.Errorf("encode agent card url: %w", err)
		}
		fields["url"] = urlRaw
		fields["preferredTransport"] = json.RawMessage(`"JSONRPC"`)
		if _, ok := fields["additionalInterfaces"]; ok {
			ifaces, err := json.Marshal([]rewrittenAdditionalInterface{{
				URL:       gatewayURL,
				Transport: "JSONRPC",
			}})
			if err != nil {
				return nil, fmt.Errorf("encode agent card additional interfaces: %w", err)
			}
			fields["additionalInterfaces"] = ifaces
		}
	}

	if strings.TrimSpace(description) != "" {
		descRaw, err := json.Marshal(description)
		if err != nil {
			return nil, fmt.Errorf("encode agent card description: %w", err)
		}
		fields["description"] = descRaw
	}
	delete(fields, "signatures")
	if _, ok := fields["supportsAuthenticatedExtendedCard"]; ok {
		fields["supportsAuthenticatedExtendedCard"] = json.RawMessage("false")
	}
	fields["securitySchemes"] = json.RawMessage(`{"AIGateApiKey":{"type":"http","scheme":"bearer"}}`)
	fields["security"] = json.RawMessage(`[{"AIGateApiKey":[]}]`)

	out, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("encode agent card: %w", err)
	}
	return out, nil
}

// hasJSONValue 判断 raw 是否存在且不为 JSON null。
func hasJSONValue(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// BaseURL 由当前请求构造下游可见的网关基地址：scheme 取 r.TLS，host 取 r.Host，不信任 X-Forwarded-*。
func BaseURL(r *http.Request) string {
	if r == nil {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
