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

package proxy_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestUsageTurns_ClaudeCodeInferredGrouping：/v1/messages 的 Claude Code 请求按请求体
// metadata.user_id.session_id 识别会话；本地命令/工具续跑归入同一 inferred 轮次，新真人提问
// 开启新轮，标题生成辅助请求落为单条。
func TestUsageTurns_ClaudeCodeInferredGrouping(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okOpenAIChatForAnthropic))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-gpt", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
	headers := map[string]string{
		"x-api-key":  token,
		"User-Agent": "claude-cli/2.1.311 (external, cli)",
	}
	bodyFor := func(system []any, msgs []map[string]any) string {
		b, err := json.Marshal(map[string]any{
			"model":      "mock-gpt",
			"max_tokens": 64,
			"system":     system,
			"messages":   msgs,
			"metadata": map[string]any{
				"user_id": `{"device_id":"test","account_uuid":"","session_id":"claude-session-persist"}`,
			},
		})
		if err != nil {
			t.Fatalf("marshal claude body: %v", err)
		}
		return string(b)
	}
	text := func(s string) map[string]any { return map[string]any{"type": "text", "text": s} }
	mainSystem := []any{
		map[string]any{"type": "text", "text": "x-anthropic-billing-header: cc_version=2.1.311 (external, cli);"},
		map[string]any{"type": "text", "text": "You are Claude Code, Anthropic's official CLI for Claude."},
	}
	msgs := []map[string]any{{
		"role": "user",
		"content": []any{
			text("<system-reminder>\nrepo context\n</system-reminder>"),
			text("<local-command-caveat>local command</local-command-caveat>"),
			text("解析一下当前项目"),
		},
	}}
	resp := e.postMessages(t, bodyFor(mainSystem, msgs), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t1", "name": "lookup", "input": map[string]any{}},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok"},
			text("Tool loaded."),
		}},
	)
	resp = e.postMessages(t, bodyFor(mainSystem, msgs), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "done"},
		map[string]any{"role": "user", "content": "第二个问题"},
	)
	resp = e.postMessages(t, bodyFor(mainSystem, msgs), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	titleSystem := []any{
		map[string]any{"type": "text", "text": "x-anthropic-billing-header: cc_version=2.1.311 (external, cli);"},
		map[string]any{"type": "text", "text": "You are naming a coding session so the user can pick it out of a long list of sessions."},
	}
	resp = e.postMessages(t, bodyFor(titleSystem, []map[string]any{{
		"role":    "user",
		"content": "<session>\n解析一下当前项目\n</session>\n\nWrite the title in the predominant language of the session.",
	}}), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	e.stopUsage()

	rows := usageRowsByID(t, e)
	if len(rows) != 4 {
		t.Fatalf("usage rows = %d, want 4", len(rows))
	}
	for i := 0; i < 3; i++ {
		if rows[i].TurnSource != "inferred" || rows[i].TurnID != "" || len(rows[i].TurnKey) != 64 {
			t.Fatalf("rows[%d] = %+v, want inferred with 64-char key", i, rows[i])
		}
	}
	if rows[0].TurnKey != rows[1].TurnKey {
		t.Fatalf("Claude tool loop changed TurnKey: %q -> %q", rows[0].TurnKey, rows[1].TurnKey)
	}
	if rows[1].TurnKey == rows[2].TurnKey {
		t.Fatalf("second Claude human ask kept TurnKey %q", rows[1].TurnKey)
	}
	if rows[3].TurnSource != "" || rows[3].TurnID != "" || len(rows[3].TurnKey) != 64 {
		t.Fatalf("title request = %+v, want single", rows[3])
	}
}
