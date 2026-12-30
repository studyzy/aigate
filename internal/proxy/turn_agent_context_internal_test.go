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
	"testing"
)

// TestSessionRuleAgentContextPresence 钉住会话识别规则的 Agent 作用域回退边界：context 未挂
// Agent key 时才按声明表命中的 profile 名回退（旧调用方口径）；context 显式挂空 Agent 时严格
// 保持既有规则（仅全局规则生效），不会因 profile 命中让客户端作用域会话头额外生效。
func TestSessionRuleAgentContextPresence(t *testing.T) {
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	headers := map[string]string{"originator": "codex_exec", "thread-id": "hdr-thread"}
	newReq := func(agent *string, hdr map[string]string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		if agent != nil {
			r = r.WithContext(withAgent(r.Context(), *agent))
		}
		return r
	}

	if got := resolveSessionID(newReq(nil, headers), KindChat, body); got != "hdr-thread" {
		t.Fatalf("no agent key: resolveSessionID = %q, want profile-fallback codex header hdr-thread", got)
	}
	emptyAgent := ""
	if got := resolveSessionID(newReq(&emptyAgent, headers), KindChat, body); got != "" {
		t.Fatalf("explicit empty agent: resolveSessionID = %q, want empty (codex header must not apply)", got)
	}
	globalHeaders := map[string]string{"originator": "codex_exec", "thread-id": "hdr-thread", "X-Conversation-ID": "conv-1"}
	if got := resolveSessionID(newReq(&emptyAgent, globalHeaders), KindChat, body); got != "conv-1" {
		t.Fatalf("explicit empty agent global rule: resolveSessionID = %q, want conv-1", got)
	}
	codexAgent := "codex"
	if got := resolveSessionID(newReq(&codexAgent, headers), KindChat, body); got != "hdr-thread" {
		t.Fatalf("explicit codex agent: resolveSessionID = %q, want hdr-thread", got)
	}
}
