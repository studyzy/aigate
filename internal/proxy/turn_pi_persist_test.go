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

// TestUsageTurns_PiInferredGrouping：/v1/chat/completions 的 pi 请求按 prompt_cache_key 识别
// 会话；Hindsight 注入与工具续跑归入同一 inferred 轮次，新真人提问开启新轮，下一条指令预测
// 辅助请求落为单条。
func TestUsageTurns_PiInferredGrouping(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
	headers := map[string]string{
		"User-Agent": "pi/1.10.0 (darwin; node/v22.23.4; arm64) pi-coding-agent",
	}
	bodyFor := func(system, text string) string {
		b, err := json.Marshal(map[string]any{
			"model":            "mock-a",
			"stream":           false,
			"prompt_cache_key": "pi-session-persist",
			"messages": []map[string]any{
				{"role": "system", "content": system},
				{"role": "user", "content": text},
			},
		})
		if err != nil {
			t.Fatalf("marshal pi body: %v", err)
		}
		return string(b)
	}
	mainSystem := "You are a coding assistant running inside pi, a coding agent harness. Help users inspect files, run commands, and modify code."

	resp := e.postChat(t, token, bodyFor(mainSystem, "你好，介绍一下这个项目"), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	resp = e.postChat(t, token, bodyFor(mainSystem, "深度探索一下这个项目"), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	resp = e.postChat(t, token, bodyFor("You predict the user's single most logical next instruction to a coding agent, given the transcript.", "Assistant: done"), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	e.stopUsage()

	rows := usageRowsByID(t, e)
	if len(rows) != 3 {
		t.Fatalf("usage rows = %d, want 3", len(rows))
	}
	for i := 0; i < 2; i++ {
		row := rows[i]
		if row.TurnSource != "inferred" || row.TurnID != "" || len(row.TurnKey) != 64 {
			t.Fatalf("rows[%d] = %+v, want inferred with 64-char key", i, row)
		}
	}
	if rows[0].TurnKey == rows[1].TurnKey {
		t.Fatalf("second pi human ask kept TurnKey %q", rows[0].TurnKey)
	}
	if rows[2].TurnSource != "" || rows[2].TurnID != "" || len(rows[2].TurnKey) != 64 {
		t.Fatalf("pi prediction request = %+v, want single", rows[2])
	}
	if rows[2].TurnKey == rows[1].TurnKey {
		t.Fatalf("pi prediction request reused human turn key %q", rows[2].TurnKey)
	}
}
