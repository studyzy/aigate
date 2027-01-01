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

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/httpx"
)

// TestSessionIDFromCandidateChain 钉住可逆令牌化的会话来源口径：与记忆读侧、回调共用
// httpx.SessionID 的完整候选链，避免只认网关控制头时退化成每请求随机令牌，
// 打断上游前缀缓存。
func TestSessionIDFromCandidateChain(t *testing.T) {
	tests := []struct {
		name    string
		headers map[string]string
		body    map[string]any
		want    string
	}{
		{
			name:    "gateway control header wins",
			headers: map[string]string{httpx.SessionIDHeader: "ctl", "Session-Id": "harness"},
			body:    map[string]any{"metadata": map[string]any{"session_id": "meta"}},
			want:    "ctl",
		},
		{
			name:    "metadata session id",
			headers: map[string]string{"Session-Id": "harness"},
			body:    map[string]any{"metadata": map[string]any{"session_id": "meta"}},
			want:    "meta",
		},
		{
			name:    "harness session header",
			headers: map[string]string{"Session-Id": "harness"},
			want:    "harness",
		},
		{
			name: "prompt cache key fallback",
			body: map[string]any{"prompt_cache_key": "cache-key"},
			want: "cache-key",
		},
		{
			name:    "langfuse header fallback",
			headers: map[string]string{"X-Langfuse-Session-Id": "lf"},
			want:    "lf",
		},
		{
			name:    "oversized candidate is unusable",
			headers: map[string]string{"Session-Id": strings.Repeat("x", maxSessionIDLen+1)},
			body:    map[string]any{"prompt_cache_key": "cache-key"},
			want:    "",
		},
		{
			name: "no candidate falls back to request scope",
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			if got := sessionIDFrom(req, tt.body); got != tt.want {
				t.Fatalf("sessionIDFrom() = %q, want %q", got, tt.want)
			}
		})
	}
}
