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

package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tencentcloud/aigate/internal/model"
)

// scopeFromRequest 复原的 HTTP 请求必须带 handler ctx：鉴权里的 DB 查询不能脱离
// 调用方的取消/超时。取消的 ctx 会让密钥查询失败，从而返回 errScopeUnavailable。
func TestScopeFromRequestUsesHandlerContext(t *testing.T) {
	g, store, ids := newAuthTestGateway(t)
	const token = "sk-ag-scope-ctx"
	key := mustCreateAuthKey(t, store, "ctx-key", token, nil)
	mustGrantAuthServers(t, store, key.ID, ids["alpha"])
	header := http.Header{}
	header.Set("x-api-key", token)
	req := &mcp.ServerRequest[*mcp.ListToolsParams]{Extra: &mcp.RequestExtra{Header: header}}

	if _, err := g.scopeFromRequest(context.Background(), req); err != nil {
		t.Fatalf("scopeFromRequest with live ctx: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.scopeFromRequest(ctx, req); !errors.Is(err, errScopeUnavailable) {
		t.Fatalf("scopeFromRequest with canceled ctx = %v, want errScopeUnavailable", err)
	}
}

// endpoint 事件分多次 Write 到达时，只能绑定完整行里的 session id。
func TestSSESessionWriterBindsOnlyCompleteEndpointLine(t *testing.T) {
	g := NewGateway(nil)
	scope := &Scope{KeyID: 7, Servers: []*Server{{ID: 1, Name: "alpha"}}}
	w := &sseSessionWriter{ResponseWriter: httptest.NewRecorder(), gateway: g, scope: scope}

	w.capture([]byte("event: endpoint\r\ndata: /messages/?sessionid=abc"))
	if w.bound || g.sessionBound("abc") {
		t.Fatal("unterminated endpoint line must not bind a truncated session id")
	}
	w.capture([]byte("123\n"))
	if !w.bound || w.sessionID != "abc123" {
		t.Fatalf("bound=%v sessionID=%q, want true / abc123", w.bound, w.sessionID)
	}
	if !g.checkSession("abc123", scope) || g.sessionBound("abc") {
		t.Fatal("only the complete session id must be bound")
	}
}

// 缓冲区打满仍没有完整行时不能永久停止扫描，后续 endpoint 事件仍可绑定。
func TestSSESessionWriterRecoversAfterProbeBufferFull(t *testing.T) {
	g := NewGateway(nil)
	scope := &Scope{KeyID: 7}
	w := &sseSessionWriter{ResponseWriter: httptest.NewRecorder(), gateway: g, scope: scope}
	w.capture([]byte(strings.Repeat("x", maxSSEProbeBytes)))
	if len(w.buf) != 0 {
		t.Fatalf("unterminated tail = %d bytes, want discarded", len(w.buf))
	}
	w.capture([]byte("data: /messages/?sessionid=final\n"))
	if !w.bound || !g.checkSession("final", scope) {
		t.Fatal("endpoint event after a full probe buffer must still bind")
	}
}

// HTTPS 上游重定向到同名 http:// 属于协议降级，凭据不得被重新注入。
func TestSameUpstreamHostRejectsSchemeDowngrade(t *testing.T) {
	const raw = "https://upstream.example.test:8443/mcp"
	https, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !sameUpstreamHost(https, raw) {
		t.Fatal("identical scheme+host must be same origin")
	}
	if sameUpstreamHost(nil, raw) {
		t.Fatal("nil URL must not be same origin")
	}
	downgraded := *https
	downgraded.Scheme = "http"
	if sameUpstreamHost(&downgraded, raw) {
		t.Fatal("scheme downgrade must not be treated as same origin")
	}
}

// RoundTrip 在协议降级分支必须剥掉本连接注入过的头，绝不把凭据明文发到 http。
func TestRoundTripDoesNotInjectOnSchemeDowngrade(t *testing.T) {
	store := newUpstreamTestStore(t)
	credID := mustCreateUpstreamCredential(t, store, true,
		model.SecretItem{Key: "X-Token", Value: "plain-secret", Location: model.SecretLocationHeader})
	rec := &headerRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	host := strings.TrimPrefix(srv.URL, "http://")
	tr := &authTransport{
		base: http.DefaultTransport,
		srv: &Server{
			ID: 12, Transport: "http", URL: "https://" + host + "/mcp",
			AuthMode: upstreamCredentialMode, CredentialID: credID,
		},
		store: store,
	}
	// 先「注入」一次以记住头名（不真正发请求），再让降级请求带上该头。
	tr.rememberHeaders(map[string]string{"X-Token": "plain-secret"})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-Token", "plain-secret")
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip on scheme downgrade: %v", err)
	}
	_ = resp.Body.Close()
	got, hits := rec.snapshot()
	if hits != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits)
	}
	assertNoLeakedHeaders(t, got, "X-Token")
}
