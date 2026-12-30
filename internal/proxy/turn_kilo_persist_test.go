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

// TestUsageTurns_KiloCodeInferredGrouping：/v1/chat/completions 的 Kilo Code 请求按
// X-Session-Id 会话头识别会话；工具续跑归入同一 inferred 轮次，新真人提问开启新轮，
// 标题生成辅助请求落为单条。
func TestUsageTurns_KiloCodeInferredGrouping(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
	headers := map[string]string{
		"User-Agent":   "Kilo-Code/7.11.3 ai-sdk/provider-utils/0.1.0 runtime/bun/1.4.4",
		"X-Session-Id": "kilo-session-persist",
	}
	user := func(ask string) map[string]any {
		return map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": ask},
				map[string]any{"type": "text", "text": "\n\n<environment_details>\nMessage time: 2026-12-29T01:51:51Z\nWorking directory: /data/workspace\nWorkspace root folder: /data/workspace\n</environment_details>"},
			},
		}
	}
	bodyFor := func(system string, msgs []map[string]any) string {
		b, err := json.Marshal(map[string]any{
			"model":    "mock-a",
			"stream":   false,
			"messages": append([]map[string]any{{"role": "system", "content": system}}, msgs...),
		})
		if err != nil {
			t.Fatalf("marshal kilo body: %v", err)
		}
		return string(b)
	}
	mainSystem := "You are Kilo, a highly skilled software engineer with extensive knowledge in many programming languages, frameworks, design patterns, and best practices."
	msgs := []map[string]any{user("探索并介绍一下本项目")}

	resp := e.postChat(t, token, bodyFor(mainSystem, msgs), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "read"}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "fragment"},
	)
	resp = e.postChat(t, token, bodyFor(mainSystem, msgs), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "done"},
		user("第二个问题"),
	)
	resp = e.postChat(t, token, bodyFor(mainSystem, msgs), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	resp = e.postChat(t, token, bodyFor(
		"You are a title generator. You output ONLY a thread title. Nothing else.",
		[]map[string]any{{"role": "user", "content": "Generate a title for this conversation:\n\n1. 探索并介绍一下本项目"}},
	), headers)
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
		t.Fatalf("Kilo tool loop changed TurnKey: %q -> %q", rows[0].TurnKey, rows[1].TurnKey)
	}
	if rows[1].TurnKey == rows[2].TurnKey {
		t.Fatalf("second Kilo human ask kept TurnKey %q", rows[1].TurnKey)
	}
	if rows[3].TurnSource != "" || rows[3].TurnID != "" || len(rows[3].TurnKey) != 64 {
		t.Fatalf("title request = %+v, want single", rows[3])
	}
}
