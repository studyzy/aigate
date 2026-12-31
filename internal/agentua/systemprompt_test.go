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

package agentua_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tencentcloud/aigate/internal/agentua"
)

func TestSystemPromptForRoute(t *testing.T) {
	tests := []struct {
		name  string
		route string
		body  map[string]any
		want  string
		check func(t *testing.T, got string)
	}{
		{
			name:  "chat 纯字符串 system 忽略中途 system",
			route: "chat.completions",
			body: map[string]any{
				"messages": []any{
					map[string]any{"role": "system", "content": "You are OpenClaw"},
					map[string]any{"role": "user", "content": "hi"},
					map[string]any{"role": "system", "content": "LATE"},
				},
			},
			want: "You are OpenClaw",
		},
		{
			name:  "chat 开头 developer 多块 content 拼接第二条 system",
			route: "chat.completions",
			body: map[string]any{
				"messages": []any{
					map[string]any{
						"role": "developer",
						"content": []any{
							map[string]any{"type": "text", "text": "part1"},
							map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
							map[string]any{"type": "input_text", "text": "SKIP_INPUT_TEXT"},
							map[string]any{"type": "text", "text": "part2"},
						},
					},
					map[string]any{"role": "system", "content": "part3"},
					map[string]any{"role": "user", "content": "hi"},
				},
			},
			want: "part1\npart2\npart3",
		},
		{
			name:  "anthropic system 字符串原文且不读 messages",
			route: "anthropic.messages",
			body: map[string]any{
				"system": "You are Claude",
				"messages": []any{
					map[string]any{"role": "system", "content": "IGNORED_MSG"},
				},
			},
			want: "You are Claude",
		},
		{
			name:  "anthropic system text 块数组拼接",
			route: "anthropic.messages",
			body: map[string]any{
				"system": []any{
					map[string]any{"type": "text", "text": "first"},
					map[string]any{"type": "image", "source": map[string]any{}},
					map[string]any{"type": "text", "text": "second"},
				},
			},
			want: "first\nsecond",
		},
		{
			name:  "anthropic 无 system 时不读 messages",
			route: "anthropic.messages",
			body: map[string]any{
				"messages": []any{
					map[string]any{"role": "system", "content": "MSG_SYS"},
				},
			},
			want: "",
		},
		{
			name:  "responses instructions 加 input 开头 developer 的 input_text",
			route: "responses",
			body: map[string]any{
				"instructions": "inst",
				"input": []any{
					map[string]any{
						"role": "developer",
						"content": []any{
							map[string]any{"type": "input_text", "text": "dev1"},
							map[string]any{"type": "input_image", "image_url": "https://example.com/a.png"},
						},
					},
					map[string]any{
						"role":    "user",
						"content": []any{map[string]any{"type": "input_text", "text": "user1"}},
					},
					map[string]any{
						"role":    "developer",
						"content": []any{map[string]any{"type": "input_text", "text": "LATE_DEV"}},
					},
				},
			},
			want: "inst\ndev1",
		},
		{
			name:  "超长 UTF-8 截断到 8192 字节以内且有效",
			route: "chat.completions",
			body: map[string]any{
				"messages": []any{
					map[string]any{"role": "system", "content": strings.Repeat("汉", 4000)},
				},
			},
			check: func(t *testing.T, got string) {
				t.Helper()
				if len(got) > 8192 {
					t.Errorf("len(got) = %d, want <= 8192", len(got))
				}
				if len(got) <= 8180 {
					t.Errorf("len(got) = %d, want > 8180", len(got))
				}
				if !utf8.ValidString(got) {
					t.Errorf("got is not valid UTF-8")
				}
			},
		},
		{
			name:  "未知 route 返回空串",
			route: "embeddings",
			body: map[string]any{
				"messages": []any{
					map[string]any{"role": "system", "content": "SYS"},
				},
				"system": "SYS",
			},
			want: "",
		},
		{
			name:  "nil body 返回空串",
			route: "chat.completions",
			body:  nil,
			want:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := agentua.SystemPromptForRoute(tc.route, tc.body)
			if tc.check != nil {
				tc.check(t, got)
				return
			}
			if got != tc.want {
				t.Errorf("SystemPromptForRoute(%q) = %q, want %q", tc.route, got, tc.want)
			}
		})
	}
}
