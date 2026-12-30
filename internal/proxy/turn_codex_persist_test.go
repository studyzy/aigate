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

// TestUsageTurns_CodexResponsesGrouping：Codex /v1/responses（store=false、携带 client_metadata）
// 同一 turn_id 的工具续跑与模型切换落库为同一 inferred 轮次，新 turn_id 开启新一轮。
func TestUsageTurns_CodexResponsesGrouping(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, responsesOKChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
	headers := map[string]string{
		"User-Agent":            "Codex Desktop/0.176.0-alpha.10 (Mac OS 27.2.1; arm64) unknown (Codex Desktop; 26.1204.51411)",
		"session-id":            "01a2bc20-7b7b-7b32-b556-85e841148825",
		"thread-id":             "01a2bc20-7b7b-7b32-b556-85e841148825",
		"x-codex-turn-metadata": "{\"request_kind\":\"turn\",\"thread_id\":\"01a2bc20-7b7b-7b32-b556-85e841148825\",\"turn_id\":\"01a2bc20-7c07-7cb2-add9-4271df9fad15\",\"thread_source\":\"user\"}",
	}
	threadID := "01a2bc20-7b7b-7b32-b556-85e841148825"
	turn1ID := "01a2bc20-7c07-7cb2-add9-4271df9fad15"
	turn2ID := "01a2bc20-8000-7cb2-add9-000000000000"

	userMsg := func(text string) map[string]any {
		return map[string]any{"type": "message", "role": "user", "content": []any{
			map[string]any{"type": "input_text", "text": text},
		}}
	}
	bodyFor := func(modelID, turnID string, items []any) string {
		b, err := json.Marshal(map[string]any{
			"model":            modelID,
			"store":            false,
			"stream":           false,
			"prompt_cache_key": threadID,
			"client_metadata": map[string]any{
				"thread_id":             threadID,
				"session_id":            threadID,
				"turn_id":               turnID,
				"root_turn_id":          turnID,
				"x-codex-turn-metadata": "{\"request_kind\":\"turn\",\"thread_id\":\"" + threadID + "\",\"turn_id\":\"" + turnID + "\"}",
			},
			"input": items,
		})
		if err != nil {
			t.Fatalf("marshal codex body: %v", err)
		}
		return string(b)
	}

	items := []any{
		userMsg("# AGENTS.md instructions for /Users/devin/AIGate\n\n<INSTRUCTIONS>\nrules\n</INSTRUCTIONS>"),
		userMsg("总结一下当前项目的架构"),
	}
	resp := postResponsesWithHeaders(t, e, token, bodyFor("mock-a", turn1ID, items), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	// 同一 turn_id 的第二次模型调用（工具结果回传后续跑）。
	items = append(items,
		map[string]any{"type": "function_call", "call_id": "c1", "name": "shell", "arguments": "{\"cmd\":\"ls\"}"},
		map[string]any{"type": "function_call_output", "call_id": "c1", "output": "a.go"},
	)
	resp = postResponsesWithHeaders(t, e, token, bodyFor("mock-a", turn1ID, items), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	// 下一次真人提问：thread_id 不变，turn_id 变化。
	items = append(items,
		map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "架构如下"}}},
		userMsg("再总结一下风险点"),
	)
	// 请求头里的 x-codex-turn-metadata 仍是旧值时，请求体 canonical blob 优先，必须开启新轮。
	resp = postResponsesWithHeaders(t, e, token, bodyFor("mock-a", turn2ID, items), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	e.stopUsage()
	rows := usageRowsByID(t, e)
	if len(rows) != 3 {
		t.Fatalf("usage rows = %d, want 3", len(rows))
	}
	for i, row := range rows {
		if row.TurnSource != "inferred" || row.TurnID != "" || len(row.TurnKey) != 64 {
			t.Fatalf("rows[%d] = %+v, want inferred with 64-char turn_key and empty turn_id", i, row)
		}
	}
	if rows[0].TurnKey != rows[1].TurnKey {
		t.Fatalf("Codex tool-loop calls split into different turns: %q vs %q", rows[0].TurnKey, rows[1].TurnKey)
	}
	if rows[1].TurnKey == rows[2].TurnKey {
		t.Fatalf("Codex new turn_id kept previous turn key %q", rows[1].TurnKey)
	}
}
