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

package httpx_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/httpx"
)

func TestCleanSessionID(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"trims whitespace", "  sess-1  ", "sess-1"},
		{"empty", "   ", ""},
		{"128 bytes accepted", strings.Repeat("a", 128), strings.Repeat("a", 128)},
		{"129 bytes rejected", strings.Repeat("a", 129), ""},
		{"utf8 42 cjk chars (126 bytes) accepted", strings.Repeat("中", 42), strings.Repeat("中", 42)},
		{"utf8 43 cjk chars (129 bytes) rejected", strings.Repeat("中", 43), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httpx.CleanSessionID(tc.raw); got != tc.want {
				t.Errorf("CleanSessionID(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

// TestSessionIDPriority 覆盖完整会话来源优先级链：
// X-AIGate-Session-Id → metadata.session_id → X-Conversation-ID → x-deepseek-harness-session-id →
// session-id → session_id → x-client-request-id → x-session-id → prompt_cache_key →
// X-Langfuse-Session-Id（allowLangfuse=true 时）。
func TestSessionIDPriority(t *testing.T) {
	allHeaders := map[string]string{
		httpx.SessionIDHeader:           "aigate-header",
		"X-Conversation-ID":             "conv-header",
		"x-deepseek-harness-session-id": "harness-header",
		"session-id":                    "session-id-header",
		"session_id":                    "session_id-header",
		"x-client-request-id":           "client-request-header",
		"x-session-id":                  "x-session-header",
		"X-Langfuse-Session-Id":         "langfuse-header",
		"X-Langfuse-Trace-Id":           "trace",
		"X-Unrelated-Header":            "ignored",
		"X-AIGate-Request-Id":           "req",
	}
	cases := []struct {
		name          string
		headers       map[string]string
		metadata      string
		promptCache   string
		allowLangfuse bool
		want          string
	}{
		{
			name:          "aigate header wins over all",
			headers:       allHeaders,
			metadata:      "meta-session",
			promptCache:   "prompt-session",
			allowLangfuse: true,
			want:          "aigate-header",
		},
		{
			name: "metadata beats conversation header",
			headers: map[string]string{
				"X-Conversation-ID":             "conv-header",
				"x-deepseek-harness-session-id": "harness-header",
				langfuseHeader:                  "langfuse-header",
			},
			metadata:      "meta-session",
			allowLangfuse: true,
			want:          "meta-session",
		},
		{
			name: "conversation header beats harness header",
			headers: map[string]string{
				"X-Conversation-ID":             "conv-header",
				"x-deepseek-harness-session-id": "harness-header",
				"session-id":                    "session-id-header",
				langfuseHeader:                  "langfuse-header",
			},
			promptCache:   "prompt-session",
			allowLangfuse: true,
			want:          "conv-header",
		},
		{
			name: "harness header beats session-id header",
			headers: map[string]string{
				"x-deepseek-harness-session-id": "harness-header",
				"session-id":                    "session-id-header",
				"session_id":                    "session_id-header",
				langfuseHeader:                  "langfuse-header",
			},
			promptCache:   "prompt-session",
			allowLangfuse: true,
			want:          "harness-header",
		},
		{
			name: "session-id header beats session_id header",
			headers: map[string]string{
				"session-id":          "session-id-header",
				"session_id":          "session_id-header",
				"x-client-request-id": "client-request-header",
				"x-session-id":        "x-session-header",
				langfuseHeader:        "langfuse-header",
			},
			promptCache:   "prompt-session",
			allowLangfuse: true,
			want:          "session-id-header",
		},
		{
			name: "session_id header beats x-client-request-id",
			headers: map[string]string{
				"session_id":          "session_id-header",
				"x-client-request-id": "client-request-header",
				"x-session-id":        "x-session-header",
				langfuseHeader:        "langfuse-header",
			},
			promptCache:   "prompt-session",
			allowLangfuse: true,
			want:          "session_id-header",
		},
		{
			name: "x-client-request-id beats x-session-id",
			headers: map[string]string{
				"x-client-request-id": "client-request-header",
				"x-session-id":        "x-session-header",
				langfuseHeader:        "langfuse-header",
			},
			promptCache:   "prompt-session",
			allowLangfuse: true,
			want:          "client-request-header",
		},
		{
			name: "x-session-id beats prompt cache key",
			headers: map[string]string{
				"x-session-id": "x-session-header",
				langfuseHeader: "langfuse-header",
			},
			promptCache:   "prompt-session",
			allowLangfuse: true,
			want:          "x-session-header",
		},
		{
			name:          "prompt cache key beats langfuse",
			headers:       map[string]string{langfuseHeader: "langfuse-header"},
			promptCache:   "prompt-session",
			allowLangfuse: true,
			want:          "prompt-session",
		},
		{
			name:          "langfuse fallback when allowed",
			headers:       map[string]string{langfuseHeader: "langfuse-header"},
			allowLangfuse: true,
			want:          "langfuse-header",
		},
		{
			name:          "langfuse ignored when not allowed",
			headers:       map[string]string{langfuseHeader: "langfuse-header"},
			allowLangfuse: false,
			want:          "",
		},
		{
			name: "trims whitespace and skips blank candidates",
			headers: map[string]string{
				httpx.SessionIDHeader: "   ",
				"X-Conversation-ID":   "  conv-header  ",
			},
			metadata: "   ",
			want:     "conv-header",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for k, v := range tc.headers {
				h.Set(k, v)
			}
			got := httpx.SessionID(h, tc.metadata, tc.promptCache, tc.allowLangfuse)
			if got != tc.want {
				t.Errorf("SessionID() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSessionIDOverlongCandidateReturnsEmpty：第一个非空候选超过 128 字节时直接返回空，
// 不再尝试后续候选（即使后续有合法值）。
func TestSessionIDOverlongCandidateReturnsEmpty(t *testing.T) {
	t.Run("aigate header too long blocks later metadata", func(t *testing.T) {
		h := http.Header{}
		h.Set(httpx.SessionIDHeader, strings.Repeat("a", 129))
		got := httpx.SessionID(h, "meta-session", "prompt-session", true)
		if got != "" {
			t.Errorf("SessionID() = %q, want empty", got)
		}
	})
	t.Run("metadata too long blocks prompt cache", func(t *testing.T) {
		h := http.Header{}
		h.Set(langfuseHeader, "langfuse-session")
		got := httpx.SessionID(h, strings.Repeat("b", 129), "prompt-session", true)
		if got != "" {
			t.Errorf("SessionID() = %q, want empty", got)
		}
	})
	t.Run("prompt cache too long blocks langfuse", func(t *testing.T) {
		h := http.Header{}
		h.Set(langfuseHeader, "langfuse-session")
		got := httpx.SessionID(h, "", strings.Repeat("c", 129), true)
		if got != "" {
			t.Errorf("SessionID() = %q, want empty", got)
		}
	})
	t.Run("exactly 128 bytes accepted", func(t *testing.T) {
		h := http.Header{}
		value := strings.Repeat("d", 128)
		h.Set("X-Conversation-ID", value)
		if got := httpx.SessionID(h, "", "", false); got != value {
			t.Errorf("SessionID() = %q, want %q", got, value)
		}
	})
	t.Run("utf8 byte length over limit rejected", func(t *testing.T) {
		h := http.Header{}
		h.Set("X-Conversation-ID", strings.Repeat("中", 43))
		if got := httpx.SessionID(h, "", "prompt-session", false); got != "" {
			t.Errorf("SessionID() = %q, want empty", got)
		}
	})
}

// langfuseHeader 是 Langfuse 会话头名的本地别名，避免测试里重复字面量。
const langfuseHeader = "X-Langfuse-Session-Id"
