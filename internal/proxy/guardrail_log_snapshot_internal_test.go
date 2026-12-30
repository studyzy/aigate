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

// 本文件是 chat 入口 logging_only 日志副本的白盒用例：副本必须与 pre_call /
// post_call 的 Surface 覆盖面一致，不能漏掉内容块文本与 tool_calls.arguments。

import (
	"testing"
)

func TestChatRequestLogSnapshotUsesChatSurface(t *testing.T) {
	t.Parallel()

	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "block-one"},
				map[string]any{"type": "text", "text": "block-two"},
			}},
			map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
				map[string]any{"id": "call_1", "type": "function", "function": map[string]any{
					"name": "lookup", "arguments": `{"q":"secret"}`,
				}},
			}},
		},
		"tools": []any{map[string]any{"type": "function", "function": map[string]any{
			"name": "lookup", "description": "find things",
		}}},
	}
	snap := chatRequestLogSnapshot(body)
	for _, want := range []string{"block-one", "block-two", `{"q":"secret"}`} {
		if !containsText(snap.Texts, want) {
			t.Fatalf("Texts = %q, want %q included", snap.Texts, want)
		}
	}
	found := false
	for _, m := range snap.Messages {
		if m.Role == "user" && m.Content == "block-one\nblock-two" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Messages = %+v, want the joined user content-block message", snap.Messages)
	}
	if len(snap.Tools) != 1 || snap.Tools[0] != "lookup: find things" {
		t.Fatalf("Tools = %q, want tools metadata preserved", snap.Tools)
	}
	// 同一入口的通用快照入口必须走上面的 chat Surface。
	viaRoute := guardrailRequestLogSnapshot(chatRoute, body)
	if len(viaRoute.Texts) != len(snap.Texts) || len(viaRoute.Messages) != len(snap.Messages) {
		t.Fatalf("guardrailRequestLogSnapshot = %+v, want %+v", viaRoute, snap)
	}
}

func TestChatResponseLogTextsUsesChatSurface(t *testing.T) {
	t.Parallel()

	body := []byte(`{"choices":[{"message":{"role":"assistant",` +
		`"content":[{"type":"text","text":"reply-one"}],` +
		`"tool_calls":[{"function":{"arguments":"{\"a\":1}"}}]}}]}`)
	texts := responseLogTexts(chatRoute, body)
	for _, want := range []string{"reply-one", `{"a":1}`} {
		if !containsText(texts, want) {
			t.Fatalf("responseLogTexts = %q, want %q included", texts, want)
		}
	}
}

func containsText(texts []string, want string) bool {
	for _, text := range texts {
		if text == want {
			return true
		}
	}
	return false
}
