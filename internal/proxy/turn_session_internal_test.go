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

// 本文件钉住会话标识解析与 turnInfo 会话字段的口径：会话解析独立于轮次分类（辅助请求、
// 有状态 Responses 续接等按单条的请求仍记录会话），会话键按 API Key 作用域，原始标识经过
// UTF-8 与控制字符清洗，且既有轮次字段不受影响。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	sessionTestDSHUA    = "deepseek-harness/0.4.0 (+https://example.invalid) dsh-profile/web"
	sessionTestClaudeUA = "claude-cli/2.1.311 (external, cli)"
	sessionTestCodexUA  = "Codex Desktop/0.176.0-alpha.10 (Mac OS; arm64)"
)

// sessionTestUserBody 构造最常见的最小 chat 请求体。
func sessionTestUserBody(text string) map[string]any {
	return map[string]any{"messages": []any{map[string]any{"role": "user", "content": text}}}
}

// withSessionAgent 把 Agent 标识写入请求 context，供按 Agent 作用域的会话识别规则命中。
func withSessionAgent(r *http.Request, agent string) *http.Request {
	return r.WithContext(withAgent(r.Context(), agent))
}

// TestComputeTurnInfo_AttachesSessionIndependently：会话字段与轮次分类相互独立；轮次仍是
// 单条（Source 为空）的请求同样记录会话，header 轮次则同时带会话标识；无会话来源的普通 chat
// 请求推断并按首条真人提问派生 aigate-auto: 会话。
func TestComputeTurnInfo_AttachesSessionIndependently(t *testing.T) {
	t.Parallel()

	dshReq := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	dshReq.Header.Set("User-Agent", sessionTestDSHUA)
	dshReq = withSessionAgent(dshReq, "dsh")
	dshBody := map[string]any{
		"prompt_cache_key":     "sess-stateful",
		"previous_response_id": "resp_1",
		"input":                "继续",
	}

	claudeReq := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	claudeReq.Header.Set("User-Agent", sessionTestClaudeUA)
	claudeReq.Header.Set("x-claude-code-session-id", "claude-sess")
	claudeReq = withSessionAgent(claudeReq, "claude-cli")
	// 标题生成辅助请求：轮次按单条，但会话仍然记录。
	claudeBody := map[string]any{
		"system": []any{
			map[string]any{"type": "text", "text": "You are naming a coding session so the user can pick it out of a long list of sessions."},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": "<session>\n总结\n</session>\n\nWrite the title in the predominant language of the session."},
		},
		"metadata": map[string]any{"user_id": `{"device_id":"test","session_id":"claude-sess"}`},
	}

	codexReq := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	codexReq.Header.Set("User-Agent", sessionTestCodexUA)
	codexReq = withSessionAgent(codexReq, "codex")
	// prewarm 辅助请求：轮次按单条，但会话标识取 client_metadata 的 thread_id。
	codexBody := map[string]any{
		"prompt_cache_key": "thread-1",
		"client_metadata": map[string]any{
			"thread_id":             "thread-1",
			"turn_id":               "turn-1",
			"x-codex-turn-metadata": `{"request_kind":"prewarm","thread_id":"thread-1","turn_id":"turn-1"}`,
		},
		"input": []any{map[string]any{"type": "message", "role": "user", "content": []any{
			map[string]any{"type": "input_text", "text": "总结一下当前项目的架构"},
		}}},
	}

	headerReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	headerReq.Header.Set("X-Conversation-Request-ID", "turn-1")
	headerReq.Header.Set("X-Conversation-ID", "sess-1")

	plainReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	plainReq.Header.Set("User-Agent", "curl/8.5.0")

	cases := []struct {
		name              string
		req               *http.Request
		body              map[string]any
		wantSource        string
		wantTurnID        string
		wantSessionID     string
		wantSessionKey    bool
		wantSessionPrefix string
	}{
		{"dsh stateful responses", dshReq, dshBody, "", "", "sess-stateful", true, ""},
		{"claude auxiliary", claudeReq, claudeBody, "", "", "claude-sess", true, ""},
		{"codex auxiliary", codexReq, codexBody, "", "", "thread-1", true, ""},
		{"header turn with session", headerReq, sessionTestUserBody("hello"), turnSourceHeader, "turn-1", "sess-1", true, ""},
		{"no session source", plainReq, sessionTestUserBody("hello"), turnSourceInferred, "", "", true, "aigate-auto:"},
	}
	for _, tc := range cases {
		got := computeTurnInfo(tc.req, 7, KindChat, tc.body)
		if got.Source != tc.wantSource || got.TurnID != tc.wantTurnID {
			t.Run(tc.name, func(t *testing.T) {
				t.Fatalf("turn = %+v, want source %q turnID %q", got, tc.wantSource, tc.wantTurnID)
			})
			continue
		}
		if tc.wantSessionPrefix != "" {
			if !strings.HasPrefix(got.SessionID, tc.wantSessionPrefix) {
				t.Run(tc.name, func(t *testing.T) {
					t.Fatalf("SessionID = %q, want prefix %q", got.SessionID, tc.wantSessionPrefix)
				})
				continue
			}
		} else if got.SessionID != tc.wantSessionID {
			t.Run(tc.name, func(t *testing.T) {
				t.Fatalf("SessionID = %q, want %q", got.SessionID, tc.wantSessionID)
			})
			continue
		}
		if tc.wantSessionKey {
			if len(got.SessionKey) != 64 {
				t.Run(tc.name, func(t *testing.T) {
					t.Fatalf("SessionKey = %q, want 64-char hex", got.SessionKey)
				})
				continue
			}
		} else if got.SessionKey != "" {
			t.Run(tc.name, func(t *testing.T) {
				t.Fatalf("SessionKey = %q, want empty", got.SessionKey)
			})
			continue
		}
		if len(got.Key) != 64 {
			t.Run(tc.name, func(t *testing.T) {
				t.Fatalf("turn Key = %q, want 64-char hex", got.Key)
			})
			continue
		}
	}
}

// TestComputeTurnInfo_SessionKeyScopedByAPIKey：同一会话在不同 API Key 下得到不同会话键，
// 同一 API Key 重复调用稳定。
func TestComputeTurnInfo_SessionKeyScopedByAPIKey(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("X-Conversation-ID", "sess-scope")
	body := sessionTestUserBody("hello")

	a := computeTurnInfo(r, 7, KindChat, body)
	b := computeTurnInfo(r, 8, KindChat, body)
	if len(a.SessionKey) != 64 || len(b.SessionKey) != 64 {
		t.Fatalf("session keys must be 64-char hex: %q / %q", a.SessionKey, b.SessionKey)
	}
	if a.SessionKey == b.SessionKey {
		t.Fatalf("api key must scope the session key: %q", a.SessionKey)
	}
	if again := computeTurnInfo(r, 7, KindChat, body); again.SessionKey != a.SessionKey {
		t.Fatalf("same api key + session must keep key: %q vs %q", again.SessionKey, a.SessionKey)
	}
}

// TestResolveSessionID_SanitizationAndSources：不合法（非 UTF-8、控制字符、超长）标识按缺失
// 处理；各客户端在通用会话头缺失时按其既有来源回退；非 chat 入口只认通用路由会话头。
func TestResolveSessionID_SanitizationAndSources(t *testing.T) {
	t.Parallel()

	body := sessionTestUserBody("hi")

	invalid := []struct {
		name   string
		header string
	}{
		{"non utf-8", "\xffsess"},
		{"control char", "sess\x01"},
		{"too long", strings.Repeat("a", maxSessionIDLen+1)},
	}
	for _, tc := range invalid {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("X-Conversation-ID", tc.header)
		if got := resolveSessionID(r, KindChat, body); got != "" {
			t.Fatalf("%s: resolveSessionID = %q, want empty", tc.name, got)
		}
	}

	dshReq := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	dshReq.Header.Set("User-Agent", sessionTestDSHUA)
	dshReq.Header.Set("session-id", "dsh-sess")
	dshReq = withSessionAgent(dshReq, "dsh")
	if got := resolveSessionID(dshReq, KindChat, body); got != "dsh-sess" {
		t.Fatalf("dsh session-id fallback = %q, want dsh-sess", got)
	}

	claudeReq := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	claudeReq.Header.Set("User-Agent", sessionTestClaudeUA)
	claudeReq = withSessionAgent(claudeReq, "claude-cli")
	claudeBody := map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"metadata": map[string]any{"session_id": "claude-body-sess"},
	}
	if got := resolveSessionID(claudeReq, KindChat, claudeBody); got != "claude-body-sess" {
		t.Fatalf("claude metadata.session_id fallback = %q, want claude-body-sess", got)
	}

	codexReq := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	codexReq.Header.Set("User-Agent", sessionTestCodexUA)
	codexReq = withSessionAgent(codexReq, "codex")
	codexBody := map[string]any{
		"client_metadata": map[string]any{"thread_id": "th-sess"},
		"input":           "hi",
	}
	if got := resolveSessionID(codexReq, KindChat, codexBody); got != "th-sess" {
		t.Fatalf("codex thread_id fallback = %q, want th-sess", got)
	}

	// 非 chat 入口同样按配置规则识别会话头，但不读取请求体兜底。
	if got := resolveSessionID(dshReq, KindEmbedding, body); got != "dsh-sess" {
		t.Fatalf("non-chat ingress should resolve configured header rule: %q", got)
	}
	generic := httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil)
	generic.Header.Set("X-Conversation-ID", "embed-sess")
	if got := resolveSessionID(generic, KindEmbedding, body); got != "embed-sess" {
		t.Fatalf("non-chat ingress route session = %q, want embed-sess", got)
	}
	bodyOnly := withSessionAgent(httptest.NewRequest(http.MethodPost, "/v1/messages", nil), "claude-cli")
	if got := resolveSessionID(bodyOnly, KindEmbedding, claudeBody); got != "" {
		t.Fatalf("non-chat ingress must not read body session fallback: %q", got)
	}
}
