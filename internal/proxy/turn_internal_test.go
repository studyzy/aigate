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

// 本文件钉住轮次判定的纯函数口径：请求头优先、会话 + 最新真人提问推断（含提问序号）、
// 单条请求随机键，以及上下文持有器的读写。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestComputeTurnInfo_HeaderWins：X-Conversation-Request-ID 优先，去空白、按 API key 作用域，
// 超长忽略并退回推断/单条。
func TestComputeTurnInfo_HeaderWins(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("X-Conversation-Request-ID", "  turn-1  ")
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hello"}}}
	got := computeTurnInfo(r, 7, KindChat, body)
	if got.Source != "header" || got.TurnID != "turn-1" || len(got.Key) != 64 {
		t.Fatalf("got %+v", got)
	}
	if again := computeTurnInfo(r, 7, KindChat, body); again.Key != got.Key {
		t.Fatal("same header must be stable")
	}
	if other := computeTurnInfo(r, 8, KindChat, body); other.Key == got.Key {
		t.Fatal("api key must scope the key")
	}
	r.Header.Set("X-Conversation-Request-ID", strings.Repeat("a", maxSessionIDLen+1))
	if over := computeTurnInfo(r, 7, KindChat, body); over.Source == "header" {
		t.Fatal("oversized header must be ignored")
	}
}

// TestComputeTurnInfo_MessagesInferenceStableAcrossToolLoop：会话 + 最新真人提问推断在同一条
// 提问的续跑（工具调用、tool_result、reminder-only 消息）中键稳定；出现第二条真人提问或换会话后键变化。
func TestComputeTurnInfo_MessagesInferenceStableAcrossToolLoop(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("x-deepseek-harness-session-id", "sess-1")
	msgs := []any{
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": "hello"},
	}
	body := map[string]any{"messages": msgs}
	got := computeTurnInfo(r, 7, KindChat, body)
	if got.Source != "inferred" || got.TurnID != "" || len(got.Key) != 64 {
		t.Fatalf("got %+v", got)
	}
	if again := computeTurnInfo(r, 7, KindChat, body); again.Key != got.Key {
		t.Fatal("same conversation must be stable")
	}

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t1", "name": "lookup", "input": map[string]any{}},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok"},
		}},
	)
	body = map[string]any{"messages": msgs}
	if tool := computeTurnInfo(r, 7, KindChat, body); tool.Key != got.Key {
		t.Fatalf("tool result loop changed the key: %+v, want key %q", tool, got.Key)
	}

	msgs = append(msgs, map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "<system-reminder>ctx</system-reminder>"},
	}})
	body = map[string]any{"messages": msgs}
	if reminder := computeTurnInfo(r, 7, KindChat, body); reminder.Key != got.Key {
		t.Fatalf("reminder-only message changed the key: %+v, want key %q", reminder, got.Key)
	}

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "sure"},
		map[string]any{"role": "user", "content": "hello"},
	)
	body = map[string]any{"messages": msgs}
	if next := computeTurnInfo(r, 7, KindChat, body); next.Key == got.Key {
		t.Fatal("a second human ask must change the turn key")
	}

	other := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	other.Header.Set("x-deepseek-harness-session-id", "sess-2")
	if switched := computeTurnInfo(other, 7, KindChat, body); switched.Key == got.Key {
		t.Fatal("session change must change the turn key")
	}
}

// TestComputeTurnInfo_ResponsesInputInference：Responses 原生 input（数组/字符串）在 KindChat +
// 会话头下推断；无会话头或无人类输入时退化为单条且每次随机。
func TestComputeTurnInfo_ResponsesInputInference(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	r.Header.Set("x-deepseek-harness-session-id", "sess-1")
	items := map[string]any{"input": []any{
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "input_text", "text": "hi"},
		}},
		map[string]any{"type": "function_call_output", "call_id": "c1", "output": "ok"},
	}}
	got := computeTurnInfo(r, 7, KindChat, items)
	if got.Source != "inferred" || got.TurnID != "" || len(got.Key) != 64 {
		t.Fatalf("items input: got %+v", got)
	}
	if again := computeTurnInfo(r, 7, KindChat, items); again.Key != got.Key {
		t.Fatal("items input must be stable")
	}
	str := map[string]any{"input": "hi"}
	if fromStr := computeTurnInfo(r, 7, KindChat, str); fromStr.Source != "inferred" || fromStr.TurnID != "" {
		t.Fatalf("string input: got %+v", fromStr)
	}

	bare := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	first := computeTurnInfo(bare, 7, KindChat, str)
	second := computeTurnInfo(bare, 7, KindChat, str)
	if first.Source != "" || first.TurnID != "" || len(first.Key) != 64 {
		t.Fatalf("bare request: got %+v", first)
	}
	if first.Key == second.Key {
		t.Fatal("bare requests must each get a random single-turn key")
	}

	if emb := computeTurnInfo(r, 7, KindEmbedding, str); emb.Source != "" {
		t.Fatalf("embedding input must not infer a turn: got %+v", emb)
	}
}

// TestLatestHumanAskWithOrdinal：messages 与 Responses 两种形状都跳过 reminder-only 与
// tool_result 类消息，返回最新真人提问与其提问序号；非 chat 的 input 不抽取。
func TestLatestHumanAskWithOrdinal(t *testing.T) {
	messages := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "old ask"},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "<system-reminder>r</system-reminder>"},
		}},
		map[string]any{"role": "assistant", "content": "ok"},
		map[string]any{"role": "user", "content": "refund please"},
	}}
	if text, ordinal := latestHumanAskWithOrdinal(messages, KindChat); text != "refund please" || ordinal != 2 {
		t.Fatalf("messages: got (%q, %d), want (%q, %d)", text, ordinal, "refund please", 2)
	}

	inputItems := map[string]any{"input": []any{
		map[string]any{"role": "user", "content": "old ask"},
		map[string]any{"type": "message", "role": "user", "content": []any{
			map[string]any{"type": "input_text", "text": "<system-reminder>r</system-reminder>"},
		}},
		map[string]any{"type": "message", "role": "assistant", "content": []any{
			map[string]any{"type": "output_text", "text": "ok"},
		}},
		map[string]any{"type": "message", "role": "user", "content": []any{
			map[string]any{"type": "input_text", "text": "refund please"},
		}},
	}}
	if text, ordinal := latestHumanAskWithOrdinal(inputItems, KindChat); text != "refund please" || ordinal != 2 {
		t.Fatalf("input items: got (%q, %d), want (%q, %d)", text, ordinal, "refund please", 2)
	}

	if text, ordinal := latestHumanAskWithOrdinal(map[string]any{"input": "hi"}, KindChat); text != "hi" || ordinal != 1 {
		t.Fatalf("string input: got (%q, %d), want (%q, %d)", text, ordinal, "hi", 1)
	}

	if text, ordinal := latestHumanAskWithOrdinal(map[string]any{"input": "hi"}, KindEmbedding); text != "" || ordinal != 0 {
		t.Fatalf("embedding input: got (%q, %d), want (%q, %d)", text, ordinal, "", 0)
	}
}

// TestTurnInfoContext：上下文持有器记录并读回轮次信息；withTurnInfo 的固定值可读回；
// 未挂载时为零值。
func TestTurnInfoContext(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("X-Conversation-Request-ID", "turn-1")
	body := map[string]any{}
	ctx := withTurnRecorder(context.Background(), &turnRecorder{})
	recordTurnInfo(ctx, r, 7, KindChat, body)
	got := turnInfoFromContext(ctx)
	want := computeTurnInfo(r, 7, KindChat, body)
	if got != want {
		t.Fatalf("recorded turn info = %+v, want %+v", got, want)
	}
	if got.Source != "header" || got.TurnID != "turn-1" {
		t.Fatalf("recorded turn info = %+v, want header turn-1", got)
	}

	fixed := turnInfo{Key: "k", Source: "header", TurnID: "t"}
	ctx = withTurnInfo(context.Background(), fixed)
	if got := turnInfoFromContext(ctx); got != fixed {
		t.Fatalf("withTurnInfo = %+v, want %+v", got, fixed)
	}
	if got := turnInfoFromContext(context.Background()); got != (turnInfo{}) {
		t.Fatalf("background turn info = %+v, want zero value", got)
	}
}

// TestComputeTurnInfo_StatefulResponsesSingle：仅凭 previous_response_id / conversation 续接的
// Responses 请求无轮次头时一律单条（每次随机），不从请求体或服务端合并历史推断；轮次头仍优先。
func TestComputeTurnInfo_StatefulResponsesSingle(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	r.Header.Set("x-deepseek-harness-session-id", "sess-1")
	bodies := []map[string]any{
		{"input": "hi", "previous_response_id": "resp_1"},
		{"input": "hi", "conversation": "conv_1"},
		{"input": []any{map[string]any{"role": "user", "content": "hi"}},
			"conversation": map[string]any{"id": "conv_1"}},
	}
	for i, body := range bodies {
		first := computeTurnInfo(r, 7, KindChat, body)
		second := computeTurnInfo(r, 7, KindChat, body)
		if first.Source != "" || first.TurnID != "" || len(first.Key) != 64 {
			t.Fatalf("body[%d]: got %+v, want single", i, first)
		}
		if first.Key == second.Key {
			t.Fatalf("body[%d]: stateful request must be single, got stable key %q", i, first.Key)
		}
	}
	r.Header.Set("X-Conversation-Request-ID", "turn-1")
	got := computeTurnInfo(r, 7, KindChat, bodies[0])
	if got.Source != "header" || got.TurnID != "turn-1" {
		t.Fatalf("header with stateful body: got %+v, want header turn-1", got)
	}
}

// TestRecordTurnInfo_FirstWriteWins：原始请求体阶段先记录的结果不会被 resolve 阶段用改写后的
// body 覆盖；非 chat 入口未提前记录时仍由 resolve 阶段记录。
func TestRecordTurnInfo_FirstWriteWins(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("x-deepseek-harness-session-id", "sess-1")
	original := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "first"},
	}}
	rewritten := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "first"},
		map[string]any{"role": "user", "content": "synthetic suffix"},
	}}
	ctx := withTurnRecorder(context.Background(), &turnRecorder{})
	recordTurnInfo(ctx, r, 7, KindChat, original)
	first := turnInfoFromContext(ctx)
	if first.Source != "inferred" || len(first.Key) != 64 {
		t.Fatalf("first record = %+v, want inferred", first)
	}
	recordTurnInfo(ctx, r, 7, KindChat, rewritten)
	if got := turnInfoFromContext(ctx); got != first {
		t.Fatalf("later record overwrote turn info: %+v -> %+v", first, got)
	}

	emb := httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil)
	emb.Header.Set("X-Conversation-Request-ID", "turn-emb")
	ctx2 := withTurnRecorder(context.Background(), &turnRecorder{})
	recordTurnInfo(ctx2, emb, 7, KindEmbedding, map[string]any{"input": "x"})
	if got := turnInfoFromContext(ctx2); got.Source != "header" || got.TurnID != "turn-emb" {
		t.Fatalf("non-chat resolve-time record = %+v, want header turn-emb", got)
	}
}
