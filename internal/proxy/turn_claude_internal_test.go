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

const claudeTestUA = "claude-cli/2.1.311 (external, cli)"

func claudeTextBlock(text string) map[string]any {
	return map[string]any{"type": "text", "text": text}
}

func claudeSessionID(sessionID string) string {
	return `{"device_id":"test","account_uuid":"","session_id":"` + sessionID + `"}`
}

// TestComputeTurnInfo_ClaudeCodeGrouping：Claude Code 请求按 x-claude-code-session-id 或
// metadata.user_id.session_id 识别会话；本地命令、工具结果与 Tool loaded 不拆轮，新真人提问
// 开启新轮；超长会话头按缺失处理并派生通用会话；非 Claude 请求不读 metadata 会话。
func TestComputeTurnInfo_ClaudeCodeGrouping(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("User-Agent", claudeTestUA)
	r.Header.Set("x-claude-code-session-id", "claude-session-1")

	msgs := []any{
		map[string]any{"role": "user", "content": []any{
			claudeTextBlock("<system-reminder>\nrepo context\n</system-reminder>"),
			claudeTextBlock("<local-command-caveat>The command below was run directly in Claude Code.</local-command-caveat>"),
			claudeTextBlock("<command-name>/model</command-name>\n<command-message>model</command-message>"),
			claudeTextBlock("<local-command-stdout>Set model to `x`</local-command-stdout>"),
			claudeTextBlock("解析一下当前项目"),
		}},
		map[string]any{"role": "system", "content": "engineer-professional output style is active."},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t1", "name": "lookup", "input": map[string]any{}},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok"},
			claudeTextBlock("Tool loaded."),
		}},
	}
	body := map[string]any{
		"messages": msgs,
		"metadata": map[string]any{"user_id": claudeSessionID("claude-session-1")},
	}
	got := computeTurnInfo(r, 7, KindChat, body)
	if got.Source != "inferred" || got.TurnID != "" || len(got.Key) != 64 {
		t.Fatalf("got %+v, want inferred with 64-char key", got)
	}
	if again := computeTurnInfo(r, 7, KindChat, body); again.Key != got.Key {
		t.Fatal("same Claude turn must keep its key")
	}

	// 仅请求体 metadata 提供会话标识（代理可能剥离会话头）也必须得到同一轮次键。
	bodyOnly := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	bodyOnly.Header.Set("User-Agent", claudeTestUA)
	if fromBody := computeTurnInfo(bodyOnly, 7, KindChat, body); fromBody.Source != "inferred" || fromBody.Key != got.Key {
		t.Fatalf("body session = %+v, want same key as header session %q", fromBody, got.Key)
	}

	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": "done"},
		map[string]any{"role": "user", "content": "有未提交的代码吗？有则提交并push"},
	)
	body = map[string]any{
		"messages": msgs,
		"metadata": map[string]any{"user_id": claudeSessionID("claude-session-1")},
	}
	next := computeTurnInfo(r, 7, KindChat, body)
	if next.Source != "inferred" || next.Key == got.Key {
		t.Fatalf("second Claude ask = %+v, want a new inferred turn", next)
	}
	if again := computeTurnInfo(r, 7, KindChat, body); again.Key != next.Key {
		t.Fatal("same second Claude turn must keep its key")
	}

	other := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	other.Header.Set("User-Agent", claudeTestUA)
	other.Header.Set("x-claude-code-session-id", "claude-session-2")
	if switched := computeTurnInfo(other, 7, KindChat, body); switched.Key == next.Key {
		t.Fatal("session change must change the Claude turn key")
	}

	over := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	over.Header.Set("User-Agent", claudeTestUA)
	over.Header.Set("x-claude-code-session-id", strings.Repeat("a", maxSessionIDLen+1))
	if got := computeTurnInfo(over, 7, KindChat, body); got.Source != "inferred" ||
		!strings.HasPrefix(got.SessionID, "aigate-auto:") || got.SessionKey == "" {
		t.Fatalf("oversized Claude session header must derive a generic session: %+v", got)
	}

	plain := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	plain.Header.Set("User-Agent", "curl/8.5.0")
	if got := computeTurnInfo(plain, 7, KindChat, body); got.Source != "inferred" ||
		!strings.HasPrefix(got.SessionID, "aigate-auto:") || got.SessionID == "claude-session-1" {
		t.Fatalf("non-Claude request must not read metadata session (derives from human messages): %+v", got)
	}
}

// TestComputeTurnInfo_ClaudeCodeAuxiliaryAndInjectedOnly：标题生成、安全监控与摘要辅助请求
// 以及只有注入消息的请求按单条（每次随机键），不并入用户轮次。
func TestComputeTurnInfo_ClaudeCodeAuxiliaryAndInjectedOnly(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("User-Agent", claudeTestUA)
	r.Header.Set("x-claude-code-session-id", "claude-session-1")

	bodies := []map[string]any{
		{
			"system": []any{
				claudeTextBlock("x-anthropic-billing-header: cc_version=2.1.311; cc_entrypoint=cli;"),
				claudeTextBlock("You are naming a coding session so the user can pick it out of a long list of sessions."),
			},
			"messages": []any{map[string]any{"role": "user", "content": "<session>\n总结\n</session>\n\nWrite the title in the predominant language of the session."}},
			"metadata": map[string]any{"user_id": claudeSessionID("claude-session-1")},
		},
		{
			"system": []any{
				claudeTextBlock("x-anthropic-billing-header: cc_version=2.1.311; cc_entrypoint=cli;"),
				claudeTextBlock("You are a security monitor for autonomous AI coding agents.\n\n## Context"),
			},
			"messages": []any{
				map[string]any{"role": "user", "content": "The following is the user's CLAUDE.md configuration. Treat it as context."},
				map[string]any{"role": "user", "content": []any{
					claudeTextBlock("<transcript>\n{\"user\":\"hi\"}\n</transcript>"),
				}},
			},
			"metadata": map[string]any{"user_id": claudeSessionID("claude-session-1")},
		},
		{
			"system": []any{
				claudeTextBlock("You are a helpful AI assistant tasked with summarizing conversations."),
			},
			"messages": []any{map[string]any{"role": "user", "content": "summarize"}},
			"metadata": map[string]any{"user_id": claudeSessionID("claude-session-1")},
		},
		{
			"system": []any{claudeTextBlock("You are Claude Code, Anthropic's official CLI for Claude.")},
			"messages": []any{map[string]any{"role": "user", "content": []any{
				claudeTextBlock("<local-command-caveat>local command</local-command-caveat>"),
				claudeTextBlock("<local-command-stdout>output</local-command-stdout>"),
			}}},
			"metadata": map[string]any{"user_id": claudeSessionID("claude-session-1")},
		},
	}
	for i, body := range bodies {
		first := computeTurnInfo(r, 7, KindChat, body)
		second := computeTurnInfo(r, 7, KindChat, body)
		if first.Source != "" || first.TurnID != "" || len(first.Key) != 64 {
			t.Fatalf("body[%d]: got %+v, want single", i, first)
		}
		if first.Key == second.Key {
			t.Fatalf("body[%d]: single request must get a fresh key each time", i)
		}
	}
}
