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
)

const kiloTestUA = "Kilo-Code/7.11.3 ai-sdk/provider-utils/4.0.33 runtime/bun/1.4.4"

func kiloUserMessage(ask string) map[string]any {
	return map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": ask},
			map[string]any{"type": "text", "text": "\n\n<environment_details>\nMessage time: 2026-12-29T01:51:51Z\nWorking directory: /work\nWorkspace root folder: /work\n</environment_details>"},
		},
	}
}

func kiloTestBody(msgs ...any) map[string]any {
	return map[string]any{"messages": msgs}
}

func kiloTestRequest() *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("User-Agent", kiloTestUA)
	r.Header.Set("x-session-id", "kilo-session-1")
	r.Header.Set("x-session-affinity", "kilo-session-1")
	return r
}

// TestComputeTurnInfo_KiloGrouping：Kilo Code 请求按会话头识别会话，环境详情合成块不影响
// 轮次键；工具续跑保持同一轮，新真人提问开启新轮，换会话改变键。
func TestComputeTurnInfo_KiloGrouping(t *testing.T) {
	t.Parallel()

	r := kiloTestRequest()
	msgs := []any{
		map[string]any{"role": "system", "content": "You are Kilo, a highly skilled software engineer."},
		kiloUserMessage("探索并介绍一下本项目"),
	}
	body := kiloTestBody(msgs...)
	got := computeTurnInfo(r, 7, KindChat, body)
	if got.Source != "inferred" || got.TurnID != "" || len(got.Key) != 64 {
		t.Fatalf("got %+v, want inferred with 64-char key", got)
	}
	if again := computeTurnInfo(r, 7, KindChat, body); again.Key != got.Key {
		t.Fatal("same Kilo turn must keep its key")
	}

	// 续跑请求重新渲染的环境详情（时间/文件变化）不得拆分同一轮。
	changedEnv := kiloUserMessage("探索并介绍一下本项目")
	changedEnv["content"].([]any)[1].(map[string]any)["text"] = "\n\n<environment_details>\nMessage time: 2026-12-29T01:52:30Z\nWorking directory: /work\nActive file: README.md\n</environment_details>"
	msgs[1] = changedEnv
	body = kiloTestBody(msgs...)
	if envChanged := computeTurnInfo(r, 7, KindChat, body); envChanged.Key != got.Key {
		t.Fatalf("environment details changed the key: %+v, want %q", envChanged, got.Key)
	}

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "read"}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "fragment"},
	)
	body = kiloTestBody(msgs...)
	if loop := computeTurnInfo(r, 7, KindChat, body); loop.Key != got.Key {
		t.Fatalf("Kilo tool loop changed the key: %+v, want %q", loop, got.Key)
	}

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "done"},
		kiloUserMessage("第二个问题"),
	)
	body = kiloTestBody(msgs...)
	next := computeTurnInfo(r, 7, KindChat, body)
	if next.Source != "inferred" || next.Key == got.Key {
		t.Fatalf("second Kilo human ask = %+v, want a new inferred turn", next)
	}
	if again := computeTurnInfo(r, 7, KindChat, body); again.Key != next.Key {
		t.Fatal("second Kilo turn must keep its key")
	}

	other := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	other.Header.Set("User-Agent", kiloTestUA)
	other.Header.Set("x-session-id", "kilo-session-2")
	if switched := computeTurnInfo(other, 7, KindChat, body); switched.Key == next.Key {
		t.Fatal("session change must change the Kilo turn key")
	}
}

// TestComputeTurnInfo_KiloSessionSources：Kilo 会话头与请求体 prompt_cache_key 得到同一轮次键；
// 非 Kilo 请求不读取 Kilo 专属会话头；超长会话头忽略后按通用规则派生会话。
func TestComputeTurnInfo_KiloSessionSources(t *testing.T) {
	t.Parallel()

	msgs := []any{kiloUserMessage("hello")}
	rBody := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rBody.Header.Set("User-Agent", kiloTestUA)
	want := computeTurnInfo(rBody, 7, KindChat, map[string]any{
		"messages":         msgs,
		"prompt_cache_key": "kilo-session-1",
	})
	if want.Source != "inferred" || len(want.Key) != 64 {
		t.Fatalf("prompt_cache_key turn = %+v, want inferred", want)
	}

	for _, header := range []string{
		"x-session-id",
		"x-session-affinity",
		"session-id",
		"session_id",
		"x-opencode-session",
		"x-client-request-id",
		"x-kilocode-taskid",
		"X-Conversation-ID",
	} {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("User-Agent", kiloTestUA)
		r.Header.Set(header, "kilo-session-1")
		got := computeTurnInfo(r, 7, KindChat, kiloTestBody(msgs...))
		if got.Source != "inferred" || got.Key != want.Key {
			t.Fatalf("%s: got %+v, want key %q", header, got, want.Key)
		}
	}

	plain := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	plain.Header.Set("User-Agent", "curl/8.5.0")
	plain.Header.Set("x-kilocode-taskid", "kilo-session-1")
	if got := computeTurnInfo(plain, 7, KindChat, kiloTestBody(msgs...)); got.Source != "inferred" ||
		!strings.HasPrefix(got.SessionID, "aigate-auto:") || got.SessionID == "kilo-session-1" || got.Key == want.Key {
		t.Fatalf("non-Kilo request must not read Kilo-specific session headers (derives from human content): %+v", got)
	}

	over := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	over.Header.Set("User-Agent", kiloTestUA)
	over.Header.Set("x-session-id", strings.Repeat("a", maxSessionIDLen+1))
	if got := computeTurnInfo(over, 7, KindChat, kiloTestBody(msgs...)); got.Source != "inferred" ||
		!strings.HasPrefix(got.SessionID, "aigate-auto:") || got.SessionID != deriveAutoSessionID("kilo-code", "hello") || got.SessionKey == "" {
		t.Fatalf("oversized Kilo session header must derive a generic session: %+v", got)
	}
}

// TestComputeTurnInfo_KiloAuxiliaryAndInjected：标题生成、上下文压缩和对话摘要辅助请求按单条；
// 只有环境详情的请求与只有内部注入消息的请求按单条；最大步数提示不改变当前轮次。
func TestComputeTurnInfo_KiloAuxiliaryAndInjected(t *testing.T) {
	t.Parallel()

	r := kiloTestRequest()
	auxBodies := []map[string]any{
		{
			"messages": []any{
				map[string]any{"role": "system", "content": "You are a title generator. You output ONLY a thread title. Nothing else."},
				map[string]any{"role": "user", "content": "Generate a title for this conversation:\n\n1. hello"},
			},
		},
		{
			"messages": []any{
				map[string]any{"role": "system", "content": "You are a context summarization agent. You are given a conversation between a user and an AI assistant."},
				map[string]any{"role": "user", "content": "Summarize the conversation."},
			},
		},
		{
			"system": "Summarize what was done in this conversation. Write like a pull request summary.",
			"messages": []any{
				map[string]any{"role": "user", "content": "Summarize the task."},
			},
		},
	}
	for i, body := range auxBodies {
		first := computeTurnInfo(r, 7, KindChat, body)
		second := computeTurnInfo(r, 7, KindChat, body)
		if first.Source != "" || first.TurnID != "" || len(first.Key) != 64 {
			t.Fatalf("aux body[%d]: got %+v, want single", i, first)
		}
		if first.Key == second.Key {
			t.Fatalf("aux body[%d]: single request must get a fresh key each time", i)
		}
	}

	envOnly := kiloTestBody(map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "<environment_details>\nMessage time: 2026-12-29T01:51:30Z\n</environment_details>"},
	}})
	if first, second := computeTurnInfo(r, 7, KindChat, envOnly), computeTurnInfo(r, 7, KindChat, envOnly); first.Source != "" || first.Key == second.Key {
		t.Fatalf("environment-only Kilo request = %+v / %+v, want independent single keys", first, second)
	}

	base := []any{
		map[string]any{"role": "system", "content": "You are Kilo, a highly skilled software engineer."},
		kiloUserMessage("hello"),
	}
	baseKey := computeTurnInfo(r, 7, KindChat, kiloTestBody(base...)).Key
	withInjected := append(append([]any(nil), base...),
		map[string]any{"role": "assistant", "content": "working"},
		map[string]any{"role": "user", "content": "CRITICAL - MAXIMUM STEPS REACHED\n\nRespond with text only."},
		map[string]any{"role": "user", "content": "Summarize the task tool output above and continue with your task."},
	)
	if got := computeTurnInfo(r, 7, KindChat, kiloTestBody(withInjected...)); got.Key != baseKey {
		t.Fatalf("Kilo injected user messages changed key: %q, want %q", got.Key, baseKey)
	}
}
