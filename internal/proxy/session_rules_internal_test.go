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
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/agentua"
)

func proxySessionTestRequest(agent string, resolver sessionResolver, headers map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	ctx := withAgent(r.Context(), agent)
	if resolver != nil {
		ctx = withSessionResolver(ctx, resolver)
	}
	return r.WithContext(ctx)
}

// TestDefaultSessionRulesResolveOpencodeSessions 钉住 opencode 默认会话规则与优先级；
// 无会话头时显式会话为空并由首条真人提问派生会话。
func TestDefaultSessionRulesResolveOpencodeSessions(t *testing.T) {
	ua := "opencode/1.19.6 ai-sdk/provider-utils/4.0.23 runtime/bun/1.4.4"
	body := sessionTestUserBody("hello")
	cases := []struct {
		name        string
		agent       string
		headers     map[string]string
		want        string
		wantDerived bool
	}{
		{"x-opencode-session-id wins", "opencode", map[string]string{"x-opencode-session-id": "ses_child", "x-session-affinity": "ses_parent"}, "ses_child", false},
		{"affinity fallback", "opencode", map[string]string{"x-session-affinity": "ses_parent"}, "ses_parent", false},
		{"x-session-id fallback", "opencode", map[string]string{"X-Session-Id": "ses_sid"}, "ses_sid", false},
		{"x-opencode-session fallback", "opencode", map[string]string{"x-opencode-session": "ses_parent"}, "ses_parent", false},
		{"global conversation header wins", "opencode", map[string]string{"X-Conversation-ID": "conv-1", "x-opencode-session-id": "ses_child"}, "conv-1", false},
		{"no session header", "opencode", map[string]string{}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers := map[string]string{"User-Agent": ua}
			for k, v := range tc.headers {
				headers[k] = v
			}
			r := proxySessionTestRequest(tc.agent, nil, headers)
			got := computeTurnInfo(r, 7, KindChat, body)
			if tc.wantDerived {
				want := deriveAutoSessionID(tc.agent, "hello")
				if got.SessionID != want {
					t.Fatalf("SessionID = %q, want derived %q", got.SessionID, want)
				}
				if len(got.SessionKey) != 64 {
					t.Fatalf("SessionKey = %q, want 64-char hex for derived session", got.SessionKey)
				}
				return
			}
			if got.SessionID != tc.want {
				t.Fatalf("SessionID = %q, want %q", got.SessionID, tc.want)
			}
			if len(got.SessionKey) != 64 {
				t.Fatalf("SessionKey = %q, want 64-char hex", got.SessionKey)
			}
		})
	}
}

// TestConfiguredSessionRulesAgentScopeAndOrder 钉住自定义规则的 Agent 作用域、全局规则与顺序；
// 未命中任何规则时显式会话为空并由首条真人提问派生会话。
func TestConfiguredSessionRulesAgentScopeAndOrder(t *testing.T) {
	rules, err := agentua.DecodeSessionRules([]byte(`[
		{"agent":"mycli","header":"X-My-Session"},
		{"header":"X-Global-Session"}
	]`))
	if err != nil {
		t.Fatalf("DecodeSessionRules: %v", err)
	}
	compiled, err := agentua.CompileSessionRules(rules)
	if err != nil {
		t.Fatalf("CompileSessionRules: %v", err)
	}
	body := sessionTestUserBody("hello")
	got := computeTurnInfo(proxySessionTestRequest("mycli", compiled, map[string]string{"X-My-Session": "my-1", "X-Global-Session": "g"}), 7, KindChat, body)
	if got.SessionID != "my-1" {
		t.Fatalf("agent-scoped rule should win in order: got %q", got.SessionID)
	}
	got = computeTurnInfo(proxySessionTestRequest("other", compiled, map[string]string{"X-My-Session": "my-1"}), 7, KindChat, body)
	if got.SessionID != deriveAutoSessionID("other", "hello") || got.SessionID == "my-1" {
		t.Fatalf("agent-scoped rule must not match other agent (derives from first ask): got %q", got.SessionID)
	}
	got = computeTurnInfo(proxySessionTestRequest("other", compiled, map[string]string{"X-My-Session": "my-1", "X-Global-Session": "g"}), 7, KindChat, body)
	if got.SessionID != "g" {
		t.Fatalf("global rule should apply to other agent: got %q", got.SessionID)
	}
	got = computeTurnInfo(proxySessionTestRequest("mycli", compiled, map[string]string{"X-My-Session": "", "X-Global-Session": "g"}), 7, KindChat, body)
	if got.SessionID != "g" {
		t.Fatalf("empty header value must fall through: got %q", got.SessionID)
	}
}

// TestEmptySessionRulesKeepBodyFallback 钉住显式清空会话规则后 header 不再生效、请求体兜底仍生效；
// 既无 header 也无 body 会话来源时显式会话为空，并由首条真人提问派生 aigate-auto: 会话。
func TestEmptySessionRulesKeepBodyFallback(t *testing.T) {
	compiled, err := agentua.CompileSessionRules([]agentua.SessionRule{})
	if err != nil {
		t.Fatalf("CompileSessionRules: %v", err)
	}
	claudeBody := map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"metadata": map[string]any{"session_id": "claude-body"},
	}
	r := proxySessionTestRequest("claude-cli", compiled, map[string]string{"x-claude-code-session-id": "claude-header"})
	r.Header.Set("User-Agent", sessionTestClaudeUA)
	if got := computeTurnInfo(r, 7, KindChat, sessionTestUserBody("hi")); !strings.HasPrefix(got.SessionID, "aigate-auto:") ||
		got.SessionID == "claude-header" || got.SessionID != deriveAutoSessionID("claude-cli", "hi") {
		t.Fatalf("empty rules must ignore header and derive from the first ask: got %q", got.SessionID)
	}
	if got := computeTurnInfo(r, 7, KindChat, claudeBody); got.SessionID != "claude-body" {
		t.Fatalf("empty rules must use body fallback, not header: got %q", got.SessionID)
	}
	r = proxySessionTestRequest("claude-cli", compiled, map[string]string{"User-Agent": sessionTestClaudeUA})
	if got := computeTurnInfo(r, 7, KindChat, claudeBody); got.SessionID != "claude-body" {
		t.Fatalf("body fallback must stay available: got %q", got.SessionID)
	}
	codexBody := map[string]any{"client_metadata": map[string]any{"thread_id": "th-body"}, "input": "hi"}
	r = proxySessionTestRequest("codex", compiled, map[string]string{"User-Agent": sessionTestCodexUA})
	if got := computeTurnInfo(r, 7, KindChat, codexBody); got.SessionID != "th-body" {
		t.Fatalf("codex body fallback: got %q", got.SessionID)
	}
}

// TestSessionRuleInvalidHeaderDoesNotFallBackToBody 钉住 header 命中但值非法时按缺失处理、不回退请求体；
// 显式会话为空后由首条真人提问派生 aigate-auto: 会话（不采用请求体 metadata 标识）。
func TestSessionRuleInvalidHeaderDoesNotFallBackToBody(t *testing.T) {
	body := map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"metadata": map[string]any{"session_id": "claude-body"},
	}
	r := proxySessionTestRequest("claude-cli", nil, map[string]string{
		"User-Agent":               sessionTestClaudeUA,
		"x-claude-code-session-id": strings.Repeat("a", maxSessionIDLen+1),
	})
	if got := computeTurnInfo(r, 7, KindChat, body); !strings.HasPrefix(got.SessionID, "aigate-auto:") ||
		got.SessionID == "claude-body" || got.SessionID != deriveAutoSessionID("claude-cli", "hi") {
		t.Fatalf("invalid configured header value must not fall back to body (derives from first ask): got %q", got.SessionID)
	}
}

// TestDefaultSessionRulesGatewayHeaderAndClaudeSubagent 钉住网关头优先于 Claude 会话头，
// 且 Claude 子代理与主会话共享根会话、不产生父会话。
func TestDefaultSessionRulesGatewayHeaderAndClaudeSubagent(t *testing.T) {
	body := sessionTestUserBody("hello")
	r := proxySessionTestRequest("claude-cli", nil, map[string]string{
		"X-Aigate-Session-Id":      "gw-1",
		"X-Conversation-ID":        "conv-1",
		"X-Claude-Code-Session-Id": "root-1",
		"X-Claude-Code-Agent-Id":   "agent-1",
	})
	if got := computeTurnInfo(r, 7, KindChat, body); got.SessionID != "gw-1" || got.ParentSessionID != "" {
		t.Fatalf("gateway header session/parent = %q/%q, want gw-1/empty", got.SessionID, got.ParentSessionID)
	}
	r = proxySessionTestRequest("claude-cli", nil, map[string]string{
		"X-Claude-Code-Session-Id":      "root-1",
		"X-Claude-Code-Agent-Id":        "agent-1",
		"X-Claude-Code-Parent-Agent-Id": "agent-parent",
	})
	if got := computeTurnInfo(r, 7, KindChat, body); got.SessionID != "root-1" || got.ParentSessionID != "" {
		t.Fatalf("claude subagent session/parent = %q/%q, want root-1/empty", got.SessionID, got.ParentSessionID)
	}
}
