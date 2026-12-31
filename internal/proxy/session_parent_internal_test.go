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
	"testing"

	"github.com/tencentcloud/aigate/internal/agentua"
)

// TestDefaultSessionRulesResolveParentSession 钉住各客户端默认父会话来源、优先级与自环过滤。
func TestDefaultSessionRulesResolveParentSession(t *testing.T) {
	body := sessionTestUserBody("hello")
	cases := []struct {
		name        string
		agent       string
		headers     map[string]string
		body        map[string]any
		wantSession string
		wantParent  string
	}{
		{"opencode subagent", "opencode", map[string]string{
			"x-opencode-session-id":        "ses_child",
			"x-opencode-parent-session-id": "ses_parent",
		}, body, "ses_child", "ses_parent"},
		{"opencode generic parent fallback", "opencode", map[string]string{
			"x-opencode-session-id": "ses_child",
			"x-parent-session-id":   "ses_parent_generic",
		}, body, "ses_child", "ses_parent_generic"},
		{"dsh subagent", "dsh", map[string]string{
			"x-deepseek-harness-session-id":                 "dsh_child",
			"x-deepseek-harness-subagent-parent-session-id": "dsh_parent",
		}, body, "dsh_child", "dsh_parent"},
		{"claude subagent", "claude-cli", map[string]string{
			"x-claude-code-agent-id":   "agent-1",
			"x-claude-code-session-id": "root-1",
		}, body, "agent-1", "root-1"},
		{"claude nested subagent", "claude-cli", map[string]string{
			"x-claude-code-agent-id":        "agent-2",
			"x-claude-code-parent-agent-id": "agent-1",
			"x-claude-code-session-id":      "root-1",
		}, body, "agent-2", "agent-1"},
		{"claude main session", "claude-cli", map[string]string{
			"x-claude-code-session-id": "root-1",
		}, body, "root-1", ""},
		{"codex metadata parent", "codex", map[string]string{"User-Agent": sessionTestCodexUA}, map[string]any{
			"input": "hi",
			"client_metadata": map[string]any{
				"thread_id":        "th-child",
				"parent_thread_id": "th-parent",
				"thread_source":    "subagent",
			},
		}, "th-child", "th-parent"},
		{"codex subagent falls back to root session", "codex", map[string]string{"User-Agent": sessionTestCodexUA}, map[string]any{
			"input": "hi",
			"client_metadata": map[string]any{
				"thread_id":     "th-child",
				"session_id":    "th-root",
				"thread_source": "subagent",
			},
		}, "th-child", "th-root"},
		{"codex main has no parent", "codex", map[string]string{"User-Agent": sessionTestCodexUA}, map[string]any{
			"input": "hi",
			"client_metadata": map[string]any{
				"thread_id":  "th-main",
				"session_id": "th-main",
			},
		}, "th-main", ""},
		{"parent equal to own is ignored", "codex", map[string]string{"User-Agent": sessionTestCodexUA}, map[string]any{
			"input": "hi",
			"client_metadata": map[string]any{
				"thread_id":        "th-same",
				"parent_thread_id": "th-same",
				"thread_source":    "subagent",
			},
		}, "th-same", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := proxySessionTestRequest(tc.agent, nil, tc.headers)
			got := computeTurnInfo(r, 7, KindChat, tc.body)
			if got.SessionID != tc.wantSession || got.ParentSessionID != tc.wantParent {
				t.Fatalf("SessionID/ParentSessionID = %q/%q, want %q/%q", got.SessionID, got.ParentSessionID, tc.wantSession, tc.wantParent)
			}
		})
	}
}

// TestConfiguredParentRulesScopeAndInvalidNoFallback 钉住自定义 parent_header 的 Agent 作用域、
// 自环过滤，以及父会话头命中但非法时不回退请求体。
func TestConfiguredParentRulesScopeAndInvalidNoFallback(t *testing.T) {
	rules, err := agentua.DecodeSessionRules([]byte(`[
		{"header":"X-My-Session"},
		{"agent":"mycli","parent_header":"X-My-Parent"},
		{"agent":"codex","parent_header":"X-Bad-Parent"}
	]`))
	if err != nil {
		t.Fatalf("DecodeSessionRules: %v", err)
	}
	compiled, err := agentua.CompileSessionRules(rules)
	if err != nil {
		t.Fatalf("CompileSessionRules: %v", err)
	}
	body := sessionTestUserBody("hi")
	got := computeTurnInfo(proxySessionTestRequest("mycli", compiled, map[string]string{
		"X-My-Session": "my-child",
		"X-My-Parent":  "my-parent",
	}), 7, KindChat, body)
	if got.SessionID != "my-child" || got.ParentSessionID != "my-parent" {
		t.Fatalf("agent-scoped parent = %q/%q, want my-child/my-parent", got.SessionID, got.ParentSessionID)
	}
	got = computeTurnInfo(proxySessionTestRequest("other", compiled, map[string]string{
		"X-My-Session": "other-child",
		"X-My-Parent":  "my-parent",
	}), 7, KindChat, body)
	if got.SessionID != "other-child" || got.ParentSessionID != "" {
		t.Fatalf("other agent parent = %q/%q, want other-child/empty", got.SessionID, got.ParentSessionID)
	}
	got = computeTurnInfo(proxySessionTestRequest("mycli", compiled, map[string]string{
		"X-My-Session": "same",
		"X-My-Parent":  "same",
	}), 7, KindChat, body)
	if got.ParentSessionID != "" {
		t.Fatalf("self parent must be ignored: got %q", got.ParentSessionID)
	}
	codexBody := map[string]any{
		"input": "hi",
		"client_metadata": map[string]any{
			"thread_id":        "th-child",
			"parent_thread_id": "th-body-parent",
		},
	}
	r := proxySessionTestRequest("codex", compiled, map[string]string{
		"User-Agent":   sessionTestCodexUA,
		"X-My-Session": "th-child",
		"X-Bad-Parent": "bad\x01parent",
	})
	got = computeTurnInfo(r, 7, KindChat, codexBody)
	if got.ParentSessionID != "" {
		t.Fatalf("invalid parent header must not fall back to body: got %q", got.ParentSessionID)
	}
	r = proxySessionTestRequest("codex", compiled, map[string]string{
		"User-Agent":   sessionTestCodexUA,
		"X-My-Session": "th-child",
	})
	if got := resolveParentSessionID(r, KindEmbedding, codexBody); got != "" {
		t.Fatalf("non-chat ingress must not read body parent fallback: got %q", got)
	}
	if got := resolveParentSessionID(r, KindChat, codexBody); got != "th-body-parent" {
		t.Fatalf("codex body parent fallback = %q, want th-body-parent", got)
	}
}
