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

package requestlog

// 本文件是代理采集中间件（ProxyMiddleware）的同包白盒测试：验证代理日志行的
// Path 带 https://<host> 前缀、APIKeyHash 直接取代理身份、供应商凭据头不入库，
// 并防止重构后数据面 Middleware 的原有身份提取行为回归。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// TestProxyMiddleware_Capture：代理采集行使用 CONNECT 主机拼出的完整 URL 路径与传入的
// AIGate 密钥哈希，同时沿用头黑名单、响应采集与请求 ID 注入。
func TestProxyMiddleware_Capture(t *testing.T) {
	var sink recordingSink
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Custom-Response", "resp-keep")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"msg_1"}`))
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer provider-key")
	req.Header.Set("Proxy-Authorization", "Basic x")
	req.Header.Set("X-Api-Key", "provider-key2")
	req.Header.Set("X-Custom", "keep")
	rec := httptest.NewRecorder()

	meta := ProxyMeta{APIKeyHash: "aig-key-hash", Host: "api.anthropic.com"}
	ProxyMiddleware(next, &sink, testMaxRequestBodyBytes, meta).ServeHTTP(rec, req)

	e := singleEntry(t, &sink)
	if want := "https://api.anthropic.com/v1/messages"; e.Path != want {
		t.Errorf("Path = %q, want %q", e.Path, want)
	}
	if e.APIKeyHash != "aig-key-hash" {
		t.Errorf("APIKeyHash = %q, want %q", e.APIKeyHash, "aig-key-hash")
	}
	reqHeaders := strings.ToLower(e.RequestHeaders)
	if !strings.Contains(reqHeaders, "x-custom") || !strings.Contains(reqHeaders, "keep") {
		t.Errorf("X-Custom 应保留在 RequestHeaders：%s", e.RequestHeaders)
	}
	for _, bad := range []string{"authorization", "proxy-authorization", "x-api-key", "provider-key", "provider-key2", "basic x"} {
		if strings.Contains(reqHeaders, bad) {
			t.Errorf("凭据头或值 %q 不应出现在 RequestHeaders：%s", bad, e.RequestHeaders)
		}
	}
	respHeaders := strings.ToLower(e.ResponseHeaders)
	if !strings.Contains(respHeaders, "x-custom-response") || !strings.Contains(respHeaders, "resp-keep") {
		t.Errorf("自定义响应头应保留在 ResponseHeaders：%s", e.ResponseHeaders)
	}
	if e.ResponseBody != `{"id":"msg_1"}` {
		t.Errorf("ResponseBody = %q, want JSON 响应", e.ResponseBody)
	}
	if got := rec.Header().Get(RequestIDHeader); got == "" || got != e.ID {
		t.Errorf("响应头 %s = %q，Entry.ID = %q，应非空且一致", RequestIDHeader, got, e.ID)
	}
	if e.StatusCode != http.StatusOK {
		t.Errorf("StatusCode = %d, want 200", e.StatusCode)
	}
	if e.Model != "claude-sonnet-4" {
		t.Errorf("Model = %q, want %q", e.Model, "claude-sonnet-4")
	}
}

// TestProxyMiddleware_CaptureRoutes：设计 §4.7 的四类 POST 推理路由都应采集，query 不影响路由判定。
func TestProxyMiddleware_CaptureRoutes(t *testing.T) {
	cases := []struct {
		name, path, wantPath string
	}{
		{"messages", "/v1/messages", "https://api.anthropic.com/v1/messages"},
		{"messages with query", "/v1/messages?beta=true", "https://api.anthropic.com/v1/messages"},
		{"chat", "/v1/chat/completions", "https://api.anthropic.com/v1/chat/completions"},
		{"responses", "/v1/responses", "https://api.anthropic.com/v1/responses"},
		{"gemini generate", "/v1beta/models/gemini-2.0-flash:generateContent", "https://api.anthropic.com/v1beta/models/gemini-2.0-flash:generateContent"},
		{"gemini stream with query", "/v1beta/models/gemini-2.0-flash:streamGenerateContent?alt=sse", "https://api.anthropic.com/v1beta/models/gemini-2.0-flash:streamGenerateContent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sink recordingSink
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"ok":true}`))
			})
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"model":"m"}`))
			meta := ProxyMeta{APIKeyHash: "aig-key-hash", Host: "api.anthropic.com"}
			ProxyMiddleware(next, &sink, testMaxRequestBodyBytes, meta).ServeHTTP(httptest.NewRecorder(), req)

			e := singleEntry(t, &sink)
			if e.Path != tc.wantPath {
				t.Errorf("Path = %q, want %q", e.Path, tc.wantPath)
			}
			if e.APIKeyHash != "aig-key-hash" {
				t.Errorf("APIKeyHash = %q, want %q", e.APIKeyHash, "aig-key-hash")
			}
		})
	}
}

// TestProxyMiddleware_NonEligiblePath：代理只采集设计 §4.7 的四类推理路由；数据面决策/系统路由、
// 空模型 Gemini 路径、模型列表与非 POST 一律不采集，next 仍被调用且不投递 Entry。
func TestProxyMiddleware_NonEligiblePath(t *testing.T) {
	cases := []struct {
		method, path string
	}{
		{http.MethodGet, "/v1/models"},
		{http.MethodPost, "/v1/models"},
		{http.MethodPost, "/v1/decisions"},
		{http.MethodPost, "/decisions"},
		{http.MethodPost, "/v1/systemone"},
		{http.MethodPost, "/systemone"},
		{http.MethodPost, "/v1beta/models/:generateContent"},
		{http.MethodPost, "/v1beta/models/:streamGenerateContent"},
		{http.MethodPost, "/v1beta/models/gemini-2.0-flash:embedContent"},
		{http.MethodPost, "/v1beta/models/gemini-2.0-flash:generateContent/extra"},
		{http.MethodGet, "/v1/messages"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			var sink recordingSink
			called := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"data":[]}`))
			})
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
			meta := ProxyMeta{APIKeyHash: "aig-key-hash", Host: "api.anthropic.com"}
			ProxyMiddleware(next, &sink, testMaxRequestBodyBytes, meta).ServeHTTP(httptest.NewRecorder(), req)

			if !called {
				t.Fatal("非采集路径仍应调用 next")
			}
			if len(sink.entries) != 0 {
				t.Errorf("非采集路径不应投递 Entry，实得 %d 条", len(sink.entries))
			}
		})
	}
}

// TestMiddleware_CredentialHashUnchanged：重构后数据面 Middleware 仍从请求头提取凭据哈希，
// Path 保持原样且不附加代理主机前缀。
func TestMiddleware_CredentialHashUnchanged(t *testing.T) {
	var sink recordingSink
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer bearer-key")
	req.Header.Set("x-api-key", "sk-original")
	req.Header.Set("Proxy-Authorization", "Basic x")
	Middleware(next, &sink, testMaxRequestBodyBytes).ServeHTTP(httptest.NewRecorder(), req)

	e := singleEntry(t, &sink)
	if want := model.HashToken("sk-original"); e.APIKeyHash != want {
		t.Errorf("数据面仍应优先取 x-api-key 的哈希：APIKeyHash = %q, want %q", e.APIKeyHash, want)
	}
	if e.Path != "/v1/messages" {
		t.Errorf("数据面 Path 不应变化，实得 %q", e.Path)
	}
}
