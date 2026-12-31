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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

const codexDesktopTestUA = "Codex Desktop/0.176.0-alpha.10 (Mac OS 27.2.1; arm64) unknown (Codex Desktop; 26.1204.51411)"

func codexTestUser(text string) map[string]any {
	return map[string]any{"type": "message", "role": "user", "content": []any{
		map[string]any{"type": "input_text", "text": text},
	}}
}

func codexTestMetaJSON(fields map[string]any) string {
	b, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// codexTestBody 按 Codex 真实形态构造 Responses 请求体：扁平 client_metadata +
// client_metadata["x-codex-turn-metadata"] JSON 字符串 + prompt_cache_key + 完整 input。
func codexTestBody(threadID, turnID string, input []any) map[string]any {
	cm := map[string]any{
		"thread_id":    threadID,
		"session_id":   threadID,
		"turn_id":      turnID,
		"root_turn_id": turnID,
		"x-codex-turn-metadata": codexTestMetaJSON(map[string]any{
			"request_kind":  "turn",
			"thread_id":     threadID,
			"session_id":    threadID,
			"turn_id":       turnID,
			"root_turn_id":  turnID,
			"agent_name":    "/root",
			"thread_source": "user",
		}),
	}
	return map[string]any{
		"model":            "auto",
		"store":            false,
		"stream":           true,
		"prompt_cache_key": threadID,
		"client_metadata":  cm,
		"input":            input,
	}
}

func setCodexTurnID(body map[string]any, turnID string) {
	cm := body["client_metadata"].(map[string]any)
	cm["turn_id"] = turnID
	cm["root_turn_id"] = turnID
	blob := map[string]any{}
	_ = json.Unmarshal([]byte(cm["x-codex-turn-metadata"].(string)), &blob)
	blob["turn_id"] = turnID
	blob["root_turn_id"] = turnID
	cm["x-codex-turn-metadata"] = codexTestMetaJSON(blob)
}

// TestComputeTurnInfo_CodexTurnIDGrouping：Codex 同一会话同一 turn_id 的工具循环 / auto 模型切换
// 归到同一轮（inferred）；即使提问文本完全相同，新的 turn_id 也必须开启新轮；子代理轮次
// （不同 thread_id + 不同 turn_id、相同 root_turn_id）不并入主代理轮次。
func TestComputeTurnInfo_CodexTurnIDGrouping(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	r.Header.Set("User-Agent", codexDesktopTestUA)
	baseInput := []any{
		codexTestUser("# AGENTS.md instructions for /tmp\n\n<INSTRUCTIONS>\nrules\n</INSTRUCTIONS>"),
		codexTestUser("总结一下当前项目的架构"),
	}
	body := codexTestBody("thread-1", "turn-uuid-1", baseInput)
	got := computeTurnInfo(r, 7, KindChat, body)
	if got.Source != "inferred" || got.TurnID != "" || len(got.Key) != 64 {
		t.Fatalf("got %+v, want inferred with 64-char key and empty TurnID", got)
	}

	loopInput := append(append([]any{}, baseInput...),
		map[string]any{"type": "function_call", "call_id": "c1", "name": "exec_command", "arguments": "{}"},
		map[string]any{"type": "function_call_output", "call_id": "c1", "output": "ok"},
	)
	loopBody := codexTestBody("thread-1", "turn-uuid-1", loopInput)
	loopBody["model"] = "deepseek-flash"
	if loop := computeTurnInfo(r, 7, KindChat, loopBody); loop.Key != got.Key || loop.Source != "inferred" {
		t.Fatalf("tool loop changed key: %+v, want key %q", loop, got.Key)
	}
	if again := computeTurnInfo(r, 7, KindChat, codexTestBody("thread-1", "turn-uuid-1", baseInput)); again.Key != got.Key {
		t.Fatal("same Codex turn_id must keep its key")
	}

	// 同一用户再次发送相同文本、但 Codex 分配了新 turn_id：必须视为新一轮。
	retryBody := codexTestBody("thread-1", "turn-uuid-2", baseInput)
	if next := computeTurnInfo(r, 7, KindChat, retryBody); next.Key == got.Key || next.Source != "inferred" {
		t.Fatalf("new turn_id with same prompt text must open a new turn: %+v vs %q", next, got.Key)
	}

	// 不同 API key 作用域隔离。
	if other := computeTurnInfo(r, 8, KindChat, body); other.Key == got.Key {
		t.Fatal("api key must scope Codex turn key")
	}

	// 子代理拥有独立 thread_id / turn_id 与相同 root_turn_id：按各自轮次归集，不并入主轮。
	subBody := codexTestBody("thread-child", "turn-child-1", []any{codexTestUser("子任务：检查目录")})
	subCM := subBody["client_metadata"].(map[string]any)
	subCM["root_turn_id"] = "turn-uuid-1"
	blob := map[string]any{}
	_ = json.Unmarshal([]byte(subCM["x-codex-turn-metadata"].(string)), &blob)
	blob["root_turn_id"] = "turn-uuid-1"
	blob["agent_name"] = "/worker"
	blob["thread_source"] = "subagent"
	subCM["x-codex-turn-metadata"] = codexTestMetaJSON(blob)
	subGot := computeTurnInfo(r, 7, KindChat, subBody)
	if subGot.Source != "inferred" || subGot.Key == got.Key {
		t.Fatalf("subagent turn must get its own inferred key, got %+v (root key %q)", subGot, got.Key)
	}
}

// TestComputeTurnInfo_CodexDetectionAndMetadataSources：Codex 可通过 UA、originator 头或
// x-codex-turn-metadata 头识别；turn_id 可从扁平 client_metadata、x-codex-turn-metadata 头
// 或请求体 blob 解析，请求体 canonical blob 优先于兼容投影；X-Conversation-Request-ID 仍最优先。
func TestComputeTurnInfo_CodexDetectionAndMetadataSources(t *testing.T) {
	t.Parallel()

	input := []any{codexTestUser("hello")}

	// 仅扁平 client_metadata（无 blob）+ Codex UA：仍能按 turn_id 分组。
	flatBody := map[string]any{
		"input":           input,
		"client_metadata": map[string]any{"turn_id": "turn-flat-1", "thread_id": "th-1"},
	}
	rUA := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	rUA.Header.Set("User-Agent", codexDesktopTestUA)
	flatGot := computeTurnInfo(rUA, 7, KindChat, flatBody)
	if flatGot.Source != "inferred" || flatGot.Key == computeTurnInfo(rUA, 7, KindChat, map[string]any{
		"input":           input,
		"client_metadata": map[string]any{"turn_id": "turn-flat-2", "thread_id": "th-1"},
	}).Key {
		t.Fatalf("flat client_metadata turn_id must group distinct turns: %+v", flatGot)
	}

	// 仅 originator 头 + 扁平 client_metadata。
	rOrig := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	rOrig.Header.Set("originator", "codex_exec")
	if got := computeTurnInfo(rOrig, 7, KindChat, flatBody); got.Source != "inferred" || got.Key != flatGot.Key {
		t.Fatalf("originator detection mismatch: %+v, want key %q", got, flatGot.Key)
	}

	// 仅 HTTP x-codex-turn-metadata 头（无 body client_metadata）+ thread-id 头。
	rHdr := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	rHdr.Header.Set("User-Agent", "codex_cli_rs/0.176.0 (Mac OS; arm64)")
	rHdr.Header.Set("x-codex-turn-metadata", codexTestMetaJSON(map[string]any{
		"request_kind": "turn", "turn_id": "turn-flat-1", "thread_id": "th-1",
	}))
	rHdr.Header.Set("thread-id", "th-1")
	if got := computeTurnInfo(rHdr, 7, KindChat, map[string]any{"input": input}); got.Source != "inferred" || got.Key != flatGot.Key {
		t.Fatalf("header x-codex-turn-metadata must match flat client_metadata key: %+v, want %q", got, flatGot.Key)
	}

	// canonical 请求体 blob 优先于扁平 client_metadata 与 HTTP 头投影。
	body := codexTestBody("th-1", "turn-blob-1", input)
	cm := body["client_metadata"].(map[string]any)
	cm["turn_id"] = "turn-flat-wrong"
	rMix := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	rMix.Header.Set("User-Agent", codexDesktopTestUA)
	rMix.Header.Set("x-codex-turn-metadata", codexTestMetaJSON(map[string]any{
		"request_kind": "turn", "turn_id": "turn-hdr-wrong", "thread_id": "th-1",
	}))
	mixGot := computeTurnInfo(rMix, 7, KindChat, body)
	wantBodyBlob := computeTurnInfo(rUA, 7, KindChat, codexTestBody("th-1", "turn-blob-1", input))
	if mixGot.Key != wantBodyBlob.Key {
		t.Fatalf("body canonical x-codex-turn-metadata must win: got key %q, want %q", mixGot.Key, wantBodyBlob.Key)
	}

	// 显式 X-Conversation-Request-ID 仍优先于 Codex turn_id。
	rMix.Header.Set("X-Conversation-Request-ID", "explicit-turn")
	if got := computeTurnInfo(rMix, 7, KindChat, body); got.Source != "header" || got.TurnID != "explicit-turn" {
		t.Fatalf("X-Conversation-Request-ID must stay highest priority: %+v", got)
	}

	// 非 Codex 客户端的 client_metadata 不误判：不按 turn_id/thread_id 归组，但有真人提问时按通用
	// 规则推断并派生会话。
	rPlain := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	if got := computeTurnInfo(rPlain, 7, KindChat, flatBody); got.Source != "inferred" ||
		got.SessionID != deriveAutoSessionID("", "hello") || got.Key == flatGot.Key {
		t.Fatalf("non-Codex client_metadata must not trigger Codex grouping (generic derived inference): %+v", got)
	}
}

// TestComputeTurnInfo_CodexStatefulContinuationWithTurnID：Codex 带显式 turn_id 时，即使请求
// 使用 previous_response_id / conversation 续接，也按 turn_id 精确归轮而不是退化为单条。
func TestComputeTurnInfo_CodexStatefulContinuationWithTurnID(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	r.Header.Set("User-Agent", codexDesktopTestUA)
	b1 := codexTestBody("thread-1", "turn-1", []any{codexTestUser("继续")})
	b1["previous_response_id"] = "resp_123"
	b2 := codexTestBody("thread-1", "turn-1", []any{codexTestUser("继续")})
	b2["conversation"] = map[string]any{"id": "conv_1"}
	g1 := computeTurnInfo(r, 7, KindChat, b1)
	g2 := computeTurnInfo(r, 7, KindChat, b2)
	if g1.Source != "inferred" || g2.Source != "inferred" || g1.Key != g2.Key {
		t.Fatalf("Codex turn_id on stateful Responses must still group: %+v / %+v", g1, g2)
	}
}

// TestComputeTurnInfo_CodexAuxiliaryRequestsAreSingle：prewarm / compaction / memory 请求以及
// thread_title 起标题请求按单条处理，不并入用户轮次（即使携带相同的 turn_id）。
func TestComputeTurnInfo_CodexAuxiliaryRequestsAreSingle(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	r.Header.Set("User-Agent", codexDesktopTestUA)
	cases := []map[string]any{
		{"request_kind": "prewarm", "thread_id": "thread-1", "turn_id": "turn-1"},
		{"request_kind": "compaction", "thread_id": "thread-1", "turn_id": "turn-1"},
		{"request_kind": "memory", "turn_id": "turn-mem"},
		{"request_kind": "turn", "thread_id": "thread-title", "turn_id": "turn-t", "thread_source": "thread_title", "turn_trigger": "thread_title"},
	}
	for i, fields := range cases {
		body := map[string]any{
			"prompt_cache_key": "thread-1",
			"client_metadata": map[string]any{
				"thread_id":             "thread-1",
				"turn_id":               "turn-1",
				"x-codex-turn-metadata": codexTestMetaJSON(fields),
			},
			"input": []any{codexTestUser("总结一下当前项目的架构")},
		}
		first := computeTurnInfo(r, 7, KindChat, body)
		second := computeTurnInfo(r, 7, KindChat, body)
		if first.Source != "" || first.TurnID != "" || len(first.Key) != 64 || first.Key == second.Key {
			t.Fatalf("aux case %d (%v) = %+v / %+v, want independent single keys", i, fields, first, second)
		}
	}
}

// TestComputeTurnInfo_CodexFallbackWithoutTurnID：无 turn_id 的老形态 Codex 请求，在会话标识
// （prompt_cache_key / session-id / thread-id 头）下忽略 AGENTS.md、environment_context 等
// 注入的 user 消息，按最新真人提问归轮；无会话标识时由首条真人提问派生会话；
// ## Referenced chats with Codex 属于真人提问包装不过滤。
func TestComputeTurnInfo_CodexFallbackWithoutTurnID(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	r.Header.Set("User-Agent", "codex_cli_rs/0.120.0 (Ubuntu 24.04; x86_64)")

	injected := []any{
		codexTestUser("# AGENTS.md instructions for /tmp\n\n<INSTRUCTIONS>\nbe brief\n</INSTRUCTIONS>"),
		codexTestUser("<environment_context>\n<cwd>/tmp</cwd>\n</environment_context>"),
	}
	items := append(append([]any{}, injected...), codexTestUser("第一次提问"))
	got := computeTurnInfo(r, 7, KindChat, map[string]any{"prompt_cache_key": "pc-sess-1", "input": items})
	if got.Source != "inferred" || got.TurnID != "" || len(got.Key) != 64 {
		t.Fatalf("fallback: got %+v, want inferred", got)
	}

	// 工具续跑与 turn_aborted 注入都不改变轮次。
	loopItems := append(append([]any{}, items...),
		map[string]any{"type": "function_call", "call_id": "c1", "name": "exec_command"},
		map[string]any{"type": "function_call_output", "call_id": "c1", "output": "ok"},
		codexTestUser("<turn_aborted>\nThe user interrupted the previous turn.\n</turn_aborted>"),
	)
	if loop := computeTurnInfo(r, 7, KindChat, map[string]any{"prompt_cache_key": "pc-sess-1", "input": loopItems}); loop.Key != got.Key {
		t.Fatalf("injected user wrapper changed fallback turn key: %q vs %q", loop.Key, got.Key)
	}

	// 新的真人提问开启新轮（注入消息不计入提问序号，此处只需验证键变化且同输入稳定）。
	nextItems := append(append([]any{}, loopItems...), codexTestUser("第二次提问"))
	nextBody := map[string]any{"prompt_cache_key": "pc-sess-1", "input": nextItems}
	next := computeTurnInfo(r, 7, KindChat, nextBody)
	if next.Source != "inferred" || next.Key == got.Key {
		t.Fatalf("second human ask must open new turn: %+v vs %q", next, got.Key)
	}
	if again := computeTurnInfo(r, 7, KindChat, nextBody); again.Key != next.Key {
		t.Fatal("same fallback input must be stable")
	}

	// 相同会话 + 引用聊天包装的用户提问保持可识别。
	refText := "## Referenced chats with Codex:\nThese are live references to Codex tasks, not task contents.\n## My request:\n阅读引用的聊天"
	refReq := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	refReq.Header.Set("User-Agent", "codex_cli_rs/0.120.0 (Ubuntu 24.04; x86_64)")
	refReq.Header.Set("session-id", "sess-hdr-codex")
	ref1 := computeTurnInfo(refReq, 7, KindChat, map[string]any{
		"input": []any{injected[0], codexTestUser(refText)},
	})
	if ref1.Source != "inferred" {
		t.Fatalf("session-id header fallback: got %+v, want inferred", ref1)
	}

	// 仅有 user 注入包装、没有真人提问的纯注入请求按单条。
	pureInj := map[string]any{"prompt_cache_key": "pc-sess-1", "input": injected}
	if pure := computeTurnInfo(r, 7, KindChat, pureInj); pure.Source != "" {
		t.Fatalf("injected-only Codex request must be single: %+v", pure)
	}

	// 无会话标识（无头也无 prompt_cache_key 与 client_metadata）时按首条真人提问派生会话并推断。
	bare := computeTurnInfo(r, 7, KindChat, map[string]any{"input": []any{codexTestUser("hi")}})
	if bare.Source != "inferred" || bare.SessionID != deriveAutoSessionID("codex", "hi") || len(bare.SessionKey) != 64 || len(bare.Key) != 64 {
		t.Fatalf("Codex without session and turn_id must derive generic inference: %+v", bare)
	}
}
