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

// 白盒单测：路由分类频率的请求键解析纯函数（route_frequency.go）；轮次判定由 turn.go 覆盖。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRouteSessionKey(t *testing.T) {
	t.Parallel()

	t.Run("prefers conversation id", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("X-Conversation-ID", "conv-1")
		r.Header.Set("x-deepseek-harness-session-id", "sess-2")
		if got := routeSessionKey(r); got != "conv-1" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("falls back to harness session id", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("x-deepseek-harness-session-id", "sess-2")
		if got := routeSessionKey(r); got != "sess-2" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("trims surrounding spaces", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("X-Conversation-ID", "  conv-1  ")
		if got := routeSessionKey(r); got != "conv-1" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("empty when absent", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		if got := routeSessionKey(r); got != "" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("blank conversation id falls back to harness session id", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("X-Conversation-ID", "   ")
		r.Header.Set("x-deepseek-harness-session-id", "sess-2")
		if got := routeSessionKey(r); got != "sess-2" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("too long is ignored", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("X-Conversation-ID", strings.Repeat("a", maxSessionIDLen+1))
		if got := routeSessionKey(r); got != "" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("exactly max length is kept", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("X-Conversation-ID", strings.Repeat("a", maxSessionIDLen))
		if got := routeSessionKey(r); got != strings.Repeat("a", maxSessionIDLen) {
			t.Fatalf("got %q", got)
		}
	})
}

func TestRouteTurnRequestID(t *testing.T) {
	t.Parallel()

	t.Run("returns header value", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("X-Conversation-Request-ID", "req-1")
		if got := routeTurnRequestID(r); got != "req-1" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("trims surrounding spaces", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("X-Conversation-Request-ID", "  req-1  ")
		if got := routeTurnRequestID(r); got != "req-1" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("empty when absent", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		if got := routeTurnRequestID(r); got != "" {
			t.Fatalf("got %q", got)
		}
	})
}
