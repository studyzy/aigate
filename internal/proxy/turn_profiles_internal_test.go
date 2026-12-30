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
	"slices"
	"strings"
	"testing"
)

// reqUA 构造只带 User-Agent 的测试请求。
func reqUA(ua string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	if ua != "" {
		r.Header.Set("User-Agent", ua)
	}
	return r
}

// reqHdr 构造只带指定请求头的测试请求。
func reqHdr(k, v string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	if k != "" {
		r.Header.Set(k, v)
	}
	return r
}

func TestClientProfileMatching(t *testing.T) {
	cases := []struct {
		name string
		req  *http.Request
		body map[string]any
		want string
	}{
		{"codex UA", reqUA("codex_cli_rs/1.0"), nil, "codex"},
		{"omp UA", reqUA("omp/1.2"), nil, "omp"},
		{"dsh UA", reqUA("deepseek-harness/1.0"), nil, "dsh"},
		{"dsh UA token", reqUA("dsh/1.0"), nil, "dsh"},
		{"claude UA", reqUA("claude-cli/2.1.311"), nil, "claude-cli"},
		{"pi UA", reqUA("pi/0.5"), nil, "pi"},
		{"kilo UA", reqUA("kilo-code/4.0"), nil, "kilo-code"},
		{"codex originator header", reqUA("curl/8"), map[string]any{"client_metadata": map[string]any{"originator": "codex_cli"}}, "codex"},
		{"codex turn metadata header", reqHdr("x-codex-turn-metadata", "{}"), nil, "codex"},
		{"generic", reqUA("opencode/1.2"), nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := matchClientProfile(tc.req, tc.body)
			got := ""
			if p != nil {
				got = p.name
			}
			if got != tc.want {
				t.Fatalf("matched %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProfileMetaMergeOrder(t *testing.T) {
	p := matchClientProfile(reqUA("codex_cli/1.0"), nil)
	body := map[string]any{
		"client_metadata": map[string]any{
			"thread_id": "flat", "turn_id": "t-flat", "request_kind": "prewarm", "n": 1,
			"x-codex-turn-metadata": `{"thread_id":"nested","turn_id":"t-nested","request_kind":""}`,
		},
	}
	req := reqHdr("x-codex-turn-metadata", `{"thread_id":"hdr"}`)
	meta := profileMeta(req, body, p)
	if meta["thread_id"] != "nested" || meta["turn_id"] != "t-nested" || meta["request_kind"] != "prewarm" {
		t.Fatalf("meta = %v", meta)
	}
}

func TestProfileBodySessionSourcesAndParent(t *testing.T) {
	codex := matchClientProfile(reqUA("codex_cli/1.0"), nil)
	bodyTh := map[string]any{"session_id": "s1"}
	bodyTh["client_metadata"] = map[string]any{"thread_id": "th", "session_id": "s1"}
	if got := profileIDValue(nil, bodyTh, codex.bodySession, profileMeta(nil, bodyTh, codex)); got != "th" {
		t.Fatalf("codex thread_id fallback = %q, want th", got)
	}
	body := map[string]any{"client_metadata": map[string]any{"thread_source": "subagent", "session_id": "root"}}
	if got := profileIDValue(nil, body, codex.bodyParent, profileMeta(nil, body, codex)); got != "root" {
		t.Fatalf("codex subagent parent fallback = %q, want root", got)
	}
}

func TestExtractTurnUserMessagesTableRules(t *testing.T) {
	dshNotice := "Background subagent child finished and will do nothing more."
	cases := []struct {
		name       string
		ua         string
		kind       IngressKind
		body       map[string]any
		want       []string
		wantSingle bool
	}{
		{
			name: "generic messages strip reminder and skip tool_result",
			ua:   "opencode/1.2",
			kind: KindChat,
			body: map[string]any{"messages": []any{
				map[string]any{"role": "system", "content": "sys"},
				map[string]any{"role": "user", "content": "<system-reminder>ctx</system-reminder>第一问"},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok"},
				}},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "text", "text": "<system-reminder>r</system-reminder>"},
					map[string]any{"type": "input_text", "text": "第二问"},
				}},
			}},
			want: []string{"第一问", "第二问"},
		},
		{
			name: "generic responses string input",
			ua:   "opencode/1.2",
			kind: KindChat,
			body: map[string]any{"input": "你好"},
			want: []string{"你好"},
		},
		{
			name: "generic responses items",
			ua:   "opencode/1.2",
			kind: KindChat,
			body: map[string]any{"input": []any{
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "a"}}},
				map[string]any{"type": "function_call", "call_id": "c1", "name": "tool"},
				map[string]any{"type": "function_call_output", "call_id": "c1"},
				map[string]any{"type": "message", "role": "assistant", "content": "working"},
				map[string]any{"role": "user", "content": "b"},
			}},
			want: []string{"a", "b"},
		},
		{
			name: "non-chat kind reads messages but not input",
			ua:   "opencode/1.2",
			kind: KindEmbedding,
			body: map[string]any{
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
				"input":    "ignored",
			},
			want: []string{"hi"},
		},
		{
			name: "non-chat kind ignores input only body",
			ua:   "opencode/1.2",
			kind: KindEmbedding,
			body: map[string]any{"input": "ignored"},
			want: nil,
		},
		{
			name: "claude block scope filters injected caveat",
			ua:   "claude-cli/2.1.311",
			kind: KindChat,
			body: map[string]any{"messages": []any{map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "<local-command-caveat>x</local-command-caveat>"},
				map[string]any{"type": "text", "text": "解析一下当前项目"},
			}}}},
			want: []string{"解析一下当前项目"},
		},
		{
			name: "kilo block scope strips environment details and injected prefixes",
			ua:   "Kilo-Code/7.11.3",
			kind: KindChat,
			body: map[string]any{"messages": []any{
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "text", "text": "探索并介绍一下本项目"},
					map[string]any{"type": "text", "text": "\n\n<environment_details>\nWorking directory: /work\n</environment_details>"},
					map[string]any{"type": "text", "text": "CRITICAL - MAXIMUM STEPS REACHED\n\nRespond with text only."},
				}},
				map[string]any{"role": "user", "content": "<environment_details>\nMessage time: x\n</environment_details>\n第二个问题"},
			}},
			want: []string{"探索并介绍一下本项目", "第二个问题"},
		},
		{
			name: "omp keepContains system notice interjection",
			ua:   "omp/19.7.1",
			kind: KindChat,
			body: map[string]any{"messages": []any{
				map[string]any{"role": "user", "content": "<system-notice>\nUser interjection during work: priority; ensure current work reflects user intent.\n</system-notice>\n先停一下"},
				map[string]any{"role": "user", "content": "<system-notice>\nBackground job job-1 has completed.\n</system-notice>"},
				map[string]any{"role": "user", "content": "Tool call failed: malformed tool-call markup."},
				map[string]any{"role": "user", "content": "<system-reminder>\nToday\n</system-reminder>\n你好"},
			}},
			want: []string{"<system-notice>\nUser interjection during work: priority; ensure current work reflects user intent.\n</system-notice>\n先停一下", "你好"},
		},
		{
			name: "dsh notice conditional and dynamic notices",
			ua:   "deepseek-harness/0.4.0",
			kind: KindChat,
			body: map[string]any{"messages": []any{
				map[string]any{"role": "user", "content": "你好"},
				map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{
					map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "tool"}},
				}},
				map[string]any{"role": "tool", "tool_call_id": "c1", "content": "ok"},
				map[string]any{"role": "user", "content": dshNotice},
				map[string]any{"role": "user", "content": "Agent review sent a message: done"},
				map[string]any{"role": "user", "content": "The working directory /work is unavailable. The working directory is now /tmp"},
				map[string]any{"role": "user", "content": "<skill_content name=\"skill\">body</skill_content>"},
				map[string]any{"role": "user", "content": "Generate the session title from this JSON array of human messages: []"},
				map[string]any{"role": "assistant", "content": "done"},
				map[string]any{"role": "user", "content": "Background subagent child2 finished and will do nothing more unless you send it more."},
			}},
			want: []string{"你好", "Background subagent child2 finished and will do nothing more unless you send it more."},
		},
		{
			name: "dsh notice before assistant counts",
			ua:   "deepseek-harness/0.4.0",
			kind: KindChat,
			body: map[string]any{"messages": []any{
				map[string]any{"role": "user", "content": "Agent lead sent a message: task"},
				map[string]any{"role": "user", "content": "hello"},
			}},
			want: []string{"Agent lead sent a message: task", "hello"},
		},
		{
			name: "dsh noticeWithin beyond offset is not a notice",
			ua:   "deepseek-harness/0.4.0",
			kind: KindChat,
			body: map[string]any{"messages": []any{
				map[string]any{"role": "assistant", "content": "done"},
				map[string]any{"role": "user", "content": "Agent " + strings.Repeat("x", 129) + " sent a message: done"},
			}},
			want: []string{"Agent " + strings.Repeat("x", 129) + " sent a message: done"},
		},
		{
			name: "dsh responses input tracks assistant and tool state",
			ua:   "deepseek-harness/0.4.0",
			kind: KindChat,
			body: map[string]any{"input": []any{
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "Agent lead sent a message: task"}}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "working"}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "hello"}}},
				map[string]any{"type": "function_call", "call_id": "c1", "name": "tool"},
				map[string]any{"type": "function_call_output", "call_id": "c1"},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": dshNotice}}},
			}},
			want: []string{"Agent lead sent a message: task", "hello"},
		},
		{
			name: "dsh compaction requestSingle",
			ua:   "deepseek-harness/0.4.0",
			kind: KindChat,
			body: map[string]any{"messages": []any{
				map[string]any{"role": "user", "content": "hello"},
				map[string]any{"role": "user", "content": "You are performing a CONTEXT CHECKPOINT COMPACTION. Create a handoff summary for another LLM."},
			}},
			want:       []string{"hello"},
			wantSingle: true,
		},
		{
			name: "pi carried context tail extraction",
			ua:   "pi/0.5",
			kind: KindChat,
			body: map[string]any{"messages": []any{
				map[string]any{"role": "user", "content": piPriorContextPrefix + " history " + piPriorContextEndPrefix + "]\n\n当前代码架构是怎么样的？"},
				map[string]any{"role": "user", "content": "<hindsight_pages>\nInjected context."},
				map[string]any{"role": "user", "content": "[Conversation context carried over from an earlier agent in this chat.]\n\n[assistant] old"},
			}},
			want: []string{"当前代码架构是怎么样的？"},
		},
		{
			name: "codex injected prefixes",
			ua:   "codex_cli_rs/1.0",
			kind: KindChat,
			body: map[string]any{"messages": []any{
				map[string]any{"role": "user", "content": "# AGENTS.md instructions for /tmp\n\n<INSTRUCTIONS>rules</INSTRUCTIONS>"},
				map[string]any{"role": "user", "content": "总结一下当前项目"},
				map[string]any{"role": "user", "content": "<environment_context>repo</environment_context>"},
			}},
			want: []string{"总结一下当前项目"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := matchClientProfile(reqUA(tc.ua), tc.body)
			texts, single := extractTurnUserMessages(tc.body, tc.kind, p)
			if !slices.Equal(texts, tc.want) || single != tc.wantSingle {
				t.Fatalf("texts = %#v single = %v, want %#v single = %v", texts, single, tc.want, tc.wantSingle)
			}
		})
	}
}

func TestGlobalAuxiliarySystemRequest(t *testing.T) {
	cases := []struct {
		name string
		body map[string]any
		want bool
	}{
		{"title generator top-level system", map[string]any{
			"system": "You are a title generator. You output ONLY a thread title.",
		}, true},
		{"plain top-level system", map[string]any{
			"system": "You are a helpful assistant.",
		}, false},
		{"title generator system message", map[string]any{
			"messages": []any{map[string]any{"role": "system", "content": "You are a title generator. You output ONLY a thread title."}},
		}, true},
		{"plain system message", map[string]any{
			"messages": []any{map[string]any{"role": "system", "content": "You are a helpful assistant."}},
		}, false},
		{"developer text block", map[string]any{
			"messages": []any{map[string]any{"role": "developer", "content": []any{
				map[string]any{"type": "text", "text": "You are naming a coding session"},
			}}},
		}, true},
		{"pi context summarization prefix", map[string]any{
			"system": "You are a context summarization assistant.",
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := globalAuxiliarySystemRequest(tc.body); got != tc.want {
				t.Fatalf("globalAuxiliarySystemRequest = %v, want %v", got, tc.want)
			}
		})
	}
}
