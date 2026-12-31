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

package memory_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tencentcloud/aigate/internal/callback"
	"github.com/tencentcloud/aigate/internal/memory"
)

// replyEvent 构造一个 200 成功事件的便捷入口（各路径测试自行传 Input/Output）。
func replyEvent(path, input, output string) callback.Event {
	return callback.Event{
		Path:              path,
		RequestID:         "req-1",
		SessionID:         "sess-1",
		APIKeyID:          7,
		StatusCode:        http.StatusOK,
		BillingStatusCode: http.StatusOK,
		Input:             []byte(input),
		Output:            []byte(output),
	}
}

// chatInput 把 messages 编码成 chat/Anthropic 请求体。
func chatInput(t *testing.T, messages ...map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"messages": messages})
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	return string(raw)
}

// requireTurn 断言事件可提取出一轮对话。
func requireTurn(t *testing.T, event callback.Event) memory.Turn {
	t.Helper()
	turn, ok := memory.TurnFromEvent(event, memory.Identity{})
	if !ok {
		t.Fatalf("TurnFromEvent = false, want true (path=%s input=%s output=%s)",
			event.Path, event.Input, event.Output)
	}
	return turn
}

// requireNoTurn 断言事件不应回流。
func requireNoTurn(t *testing.T, event callback.Event) {
	t.Helper()
	if turn, ok := memory.TurnFromEvent(event, memory.Identity{}); ok {
		t.Fatalf("TurnFromEvent = true (%+v), want false", turn)
	}
}

// assertMessages 断言 Turn.Messages 与期望完全一致。
func assertMessages(t *testing.T, turn memory.Turn, want ...memory.Message) {
	t.Helper()
	if !reflect.DeepEqual(turn.Messages, want) {
		t.Fatalf("messages = %+v, want %+v", turn.Messages, want)
	}
}

// TestTurnFromEventChat：chat 入口取最后一条真实 user 与 assistant 文本（message 对象与完整响应都兼容）。
func TestTurnFromEventChat(t *testing.T) {
	input := chatInput(t,
		map[string]any{"role": "system", "content": "system prompt"},
		map[string]any{"role": "user", "content": "earlier question"},
		map[string]any{"role": "assistant", "content": "earlier answer"},
		map[string]any{"role": "user", "content": "Hello"},
	)
	cases := []struct {
		name   string
		output string
	}{
		{"assistant message object", `{"role":"assistant","content":"Hi there"}`},
		{"full chat response", `{"choices":[{"message":{"role":"assistant","content":"Hi there"}}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			turn := requireTurn(t, replyEvent("/v1/chat/completions", input, tc.output))
			assertMessages(t, turn,
				memory.Message{Role: "user", Content: "Hello"},
				memory.Message{Role: "assistant", Content: "Hi there"},
			)
		})
	}
}

// TestTurnFromEventAnthropic：Anthropic 完整响应与重建 {role, content} 都能提取文本块。
func TestTurnFromEventAnthropic(t *testing.T) {
	input := chatInput(t,
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "Hello"},
			map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": "http://x"}},
		}},
	)
	cases := []struct {
		name   string
		output string
	}{
		{
			name:   "full anthropic response",
			output: `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"Hi there"}],"stop_reason":"end_turn"}`,
		},
		{
			name:   "reconstructed role content",
			output: `{"role":"assistant","content":[{"type":"text","text":"Hi there"}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			turn := requireTurn(t, replyEvent("/v1/messages", input, tc.output))
			assertMessages(t, turn,
				memory.Message{Role: "user", Content: "Hello"},
				memory.Message{Role: "assistant", Content: "Hi there"},
			)
		})
	}
}

// TestTurnFromEventResponses：Responses 从 input item 数组取 user、从 output 取 assistant 文本，
// 兼容完整 response 与增量重建出的 output 对象。
func TestTurnFromEventResponses(t *testing.T) {
	input := `{"input":[` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"old"}]},` +
		`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"old answer"}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"Hello"}]}` +
		`]}`
	cases := []struct {
		name   string
		output string
	}{
		{
			name:   "full response object",
			output: `{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi there"}]}]}`,
		},
		{
			name:   "reconstructed delta output",
			output: `{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi there"}]}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			turn := requireTurn(t, replyEvent("/v1/responses", input, tc.output))
			assertMessages(t, turn,
				memory.Message{Role: "user", Content: "Hello"},
				memory.Message{Role: "assistant", Content: "Hi there"},
			)
		})
	}
}

// TestTurnFromEventResponsesStringInput：Responses 的 input 为字符串时直接作为 user 消息。
func TestTurnFromEventResponsesStringInput(t *testing.T) {
	turn := requireTurn(t, replyEvent(
		"/v1/responses",
		`{"input":"Hello via string"}`,
		`{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi"}]}]}`,
	))
	assertMessages(t, turn,
		memory.Message{Role: "user", Content: "Hello via string"},
		memory.Message{Role: "assistant", Content: "Hi"},
	)
}

// TestTurnFromEventResponsesInputTextItem：input 数组中的 input_text 项也可作为 user 候选。
func TestTurnFromEventResponsesInputTextItem(t *testing.T) {
	turn := requireTurn(t, replyEvent(
		"/v1/responses",
		`{"input":[{"type":"input_text","text":"Hello item"}]}`,
		`{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi"}]}]}`,
	))
	assertMessages(t, turn,
		memory.Message{Role: "user", Content: "Hello item"},
		memory.Message{Role: "assistant", Content: "Hi"},
	)
}

// TestTurnFromEventIncomplete：缺任一侧文本都返回 false。
func TestTurnFromEventIncomplete(t *testing.T) {
	validOutput := `{"role":"assistant","content":"Hi"}`
	validInput := chatInput(t, map[string]any{"role": "user", "content": "Hello"})
	cases := []struct {
		name   string
		input  string
		output string
	}{
		{"missing input", "", validOutput},
		{"missing output", validInput, ""},
		{"missing user message", `{"messages":[{"role":"system","content":"sys"}]}`, validOutput},
		{"empty user text", chatInput(t, map[string]any{"role": "user", "content": "   "}), validOutput},
		{"empty assistant text", validInput, `{"role":"assistant","content":"   "}`},
		{"assistant content null", validInput, `{"role":"assistant","content":null}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireNoTurn(t, replyEvent("/v1/chat/completions", tc.input, tc.output))
		})
	}
}

// TestTurnFromEventTruncated：Truncated=true 不回流。
func TestTurnFromEventTruncated(t *testing.T) {
	event := replyEvent("/v1/chat/completions",
		`{"messages":[{"role":"user","content":"Hello"}]}`,
		`{"role":"assistant","content":"Hi"}`,
	)
	event.Truncated = true
	requireNoTurn(t, event)
}

// TestTurnFromEventNon2xx：客户端可见状态码非 2xx 不回流。
func TestTurnFromEventNon2xx(t *testing.T) {
	base := replyEvent("/v1/chat/completions",
		`{"messages":[{"role":"user","content":"Hello"}]}`,
		`{"role":"assistant","content":"Hi"}`,
	)
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusBadRequest, http.StatusFound} {
		event := base
		event.StatusCode = status
		requireNoTurn(t, event)
	}
}

// TestTurnFromEventErrorStatus：Error 非空、BillingStatusCode 非 2xx 均跳过；0 视为未设置。
func TestTurnFromEventErrorStatus(t *testing.T) {
	base := replyEvent("/v1/chat/completions",
		`{"messages":[{"role":"user","content":"Hello"}]}`,
		`{"role":"assistant","content":"Hi"}`,
	)
	t.Run("error message", func(t *testing.T) {
		event := base
		event.Error = "upstream failed"
		requireNoTurn(t, event)
	})
	t.Run("billing status 502", func(t *testing.T) {
		event := base
		event.BillingStatusCode = http.StatusBadGateway
		requireNoTurn(t, event)
	})
	t.Run("billing status 0 treated as unset", func(t *testing.T) {
		event := base
		event.BillingStatusCode = 0
		requireTurn(t, event)
	})
	t.Run("billing status 200 accepted", func(t *testing.T) {
		event := base
		event.BillingStatusCode = http.StatusOK
		requireTurn(t, event)
	})
}

// TestTurnFromEventSkipsToolCalls：工具调用中间态（chat tool_calls/function_call、
// Anthropic tool_use/stop_reason、Responses 非 message/reasoning 项）均不回流。
func TestTurnFromEventSkipsToolCalls(t *testing.T) {
	chatInputBody := `{"messages":[{"role":"user","content":"Hello"}]}`
	anthropicInputBody := `{"messages":[{"role":"user","content":[{"type":"text","text":"Hello"}]}]}`
	responsesInputBody := `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Hello"}]}]}`
	cases := []struct {
		name   string
		path   string
		input  string
		output string
	}{
		{
			name:   "chat tool_calls",
			path:   "/v1/chat/completions",
			input:  chatInputBody,
			output: `{"role":"assistant","content":"checking","tool_calls":[{"id":"c1","type":"function","function":{"name":"x","arguments":"{}"}}]}`,
		},
		{
			name:   "chat function_call",
			path:   "/v1/chat/completions",
			input:  chatInputBody,
			output: `{"role":"assistant","content":"checking","function_call":{"name":"x","arguments":"{}"}}`,
		},
		{
			name:   "anthropic tool_use block",
			path:   "/v1/messages",
			input:  anthropicInputBody,
			output: `{"role":"assistant","content":[{"type":"text","text":"checking"},{"type":"tool_use","id":"t1","name":"x","input":{}}]}`,
		},
		{
			name:   "anthropic stop_reason tool_use",
			path:   "/v1/messages",
			input:  anthropicInputBody,
			output: `{"content":[{"type":"text","text":"checking"}],"stop_reason":"tool_use"}`,
		},
		{
			name:  "responses function_call",
			path:  "/v1/responses",
			input: responsesInputBody,
			output: `{"output":[` +
				`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"checking"}]},` +
				`{"type":"function_call","call_id":"c1","name":"x","arguments":"{}"}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireNoTurn(t, replyEvent(tc.path, tc.input, tc.output))
		})
	}
}

// TestTurnFromEventUserCleanup：<user_query> 优先、harness 包裹剥离、运行时上下文与
// CC 内部提示模式回退上一条真实 user 消息。
func TestTurnFromEventUserCleanup(t *testing.T) {
	output := `{"role":"assistant","content":"Hi"}`
	cases := []struct {
		name   string
		input  string
		want   string
		wantOK bool
	}{
		{
			name: "user_query block preferred",
			input: chatInput(t, map[string]any{
				"role":    "user",
				"content": `<system-reminder>noise</system-reminder><user_query>real question</user_query>`,
			}),
			want:   "real question",
			wantOK: true,
		},
		{
			name: "harness wrappers stripped",
			input: chatInput(t, map[string]any{
				"role": "user",
				"content": `<system-reminder>ignore</system-reminder>` +
					`<additional_data>meta</additional_data>` +
					`<user_info>info</user_info>` +
					`<session>sess</session>` +
					`<persisted-output>out</persisted-output>` +
					`<tool_use_error>err</tool_use_error>` +
					`<tool_result>res</tool_result>` +
					`<open_and_recently_viewed_files>files</open_and_recently_viewed_files>` +
					`<question_answer>qa</question_answer>` +
					"\nPlease fix the bug",
			}),
			want:   "Please fix the bug",
			wantOK: true,
		},
		{
			name: "runtime context falls back to previous user",
			input: chatInput(t,
				map[string]any{"role": "user", "content": "real question"},
				map[string]any{"role": "user", "content": "Current runtime context. This snapshot supersedes earlier runtime-context snapshots."},
			),
			want:   "real question",
			wantOK: true,
		},
		{
			name: "cc mode prompt falls back to previous user",
			input: chatInput(t,
				map[string]any{"role": "user", "content": "real question"},
				map[string]any{"role": "user", "content": "[PLAN MODE] think about it"},
			),
			want:   "real question",
			wantOK: true,
		},
		{
			name: "questions answered prompt falls back",
			input: chatInput(t,
				map[string]any{"role": "user", "content": "real question"},
				map[string]any{"role": "user", "content": "Your questions have been answered: yes"},
			),
			want:   "real question",
			wantOK: true,
		},
		{
			name: "user stepped away prompt falls back",
			input: chatInput(t,
				map[string]any{"role": "user", "content": "real question"},
				map[string]any{"role": "user", "content": "The user stepped away and is back."},
			),
			want:   "real question",
			wantOK: true,
		},
		{
			name: "tool_result only message falls back",
			input: chatInput(t,
				map[string]any{"role": "user", "content": "real question"},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "result"},
				}},
			),
			want:   "real question",
			wantOK: true,
		},
		{
			name: "only noise yields no user text",
			input: chatInput(t, map[string]any{
				"role":    "user",
				"content": `<system-reminder>noise</system-reminder>`,
			}),
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			event := replyEvent("/v1/chat/completions", tc.input, output)
			if !tc.wantOK {
				requireNoTurn(t, event)
				return
			}
			turn := requireTurn(t, event)
			assertMessages(t, turn,
				memory.Message{Role: "user", Content: tc.want},
				memory.Message{Role: "assistant", Content: "Hi"},
			)
		})
	}
}

// utf16Units 按 JS string.length 口径统计 UTF-16 code unit 数。
func utf16Units(s string) int {
	units := 0
	for _, r := range s {
		if r > 0xFFFF {
			units += 2
		} else {
			units++
		}
	}
	return units
}

// TestChunk8192UTF16：按 8192 UTF-16 unit 切块（不劈开代理对）、L0 按 100 条分批、
// Skill 一次（≤500 条）且带 space_id；L0 多批中有一批失败后不再调用 Skill。
func TestChunk8192UTF16(t *testing.T) {
	t.Run("surrogate pair not split across chunks", func(t *testing.T) {
		userText := strings.Repeat("😀", 4097) // 4096 emoji = 8192 UTF-16 units
		event := replyEvent(
			"/v1/chat/completions",
			chatInput(t, map[string]any{"role": "user", "content": userText}),
			`{"role":"assistant","content":"ok"}`,
		)
		turn := requireTurn(t, event)
		if len(turn.Messages) != 3 {
			t.Fatalf("messages = %d，want 3（2 user chunks + 1 assistant）", len(turn.Messages))
		}
		if turn.Messages[0].Role != "user" || turn.Messages[1].Role != "user" || turn.Messages[2].Role != "assistant" {
			t.Fatalf("roles = %s,%s,%s", turn.Messages[0].Role, turn.Messages[1].Role, turn.Messages[2].Role)
		}
		var joined strings.Builder
		for i, msg := range turn.Messages[:2] {
			if !utf8.ValidString(msg.Content) {
				t.Errorf("chunk %d 不是合法 UTF-8", i)
			}
			if units := utf16Units(msg.Content); units > 8192 {
				t.Errorf("chunk %d UTF-16 units = %d，want <= 8192", i, units)
			}
			joined.WriteString(msg.Content)
		}
		if joined.String() != userText {
			t.Errorf("user chunks 拼接后与原文本不一致")
		}
		if utf16Units(turn.Messages[0].Content) != 8192 {
			t.Errorf("first chunk units = %d，want 8192", utf16Units(turn.Messages[0].Content))
		}
		if utf16Units(turn.Messages[1].Content) != 2 {
			t.Errorf("second chunk units = %d，want 2", utf16Units(turn.Messages[1].Content))
		}
	})

	largeChunks := 101
	largeUserText := strings.Repeat("a", largeChunks*8192)

	t.Run("L0 batches of 100 and skill batches of 500", func(t *testing.T) {
		server, rec := newTestCoreOK(t)
		plugin := newTestPlugin(t, server.URL, []memory.Binding{testBinding(7)}, nil)
		event := newEventFor(7)
		event.Input = []byte(chatInput(t, map[string]any{"role": "user", "content": largeUserText}))
		event.Output = []byte(`{"role":"assistant","content":"ok"}`)
		if err := plugin.Deliver(context.Background(), []callback.Event{event}); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		if rec.len() != 3 {
			t.Fatalf("Core 请求数 = %d，want 3（2 个 L0 批次 + 1 个 Skill 批次）", rec.len())
		}
		if rec.at(0).Path != "/v3/conversation/add" || rec.at(1).Path != "/v3/conversation/add" ||
			rec.at(2).Path != "/v3/skill/conversation/add" {
			t.Fatalf("请求路径 = %s, %s, %s", rec.at(0).Path, rec.at(1).Path, rec.at(2).Path)
		}
		wantL0Counts := []int{100, 2}
		for i, want := range wantL0Counts {
			msgs := messageContents(t, rec.at(i).Body)
			if len(msgs) != want {
				t.Errorf("L0 batch %d 条数 = %d，want %d", i, len(msgs), want)
			}
			for _, msg := range msgs {
				if utf16Units(msg.Content) > 8192 {
					t.Errorf("L0 batch %d 存在超 8192 UTF-16 unit 的消息", i)
				}
			}
		}
		skillMsgs := messageContents(t, rec.at(2).Body)
		if len(skillMsgs) != largeChunks+1 {
			t.Errorf("Skill 条数 = %d，want %d", len(skillMsgs), largeChunks+1)
		}
		if rec.at(2).Body["space_id"] != "aigate" {
			t.Errorf("Skill space_id = %v，want aigate", rec.at(2).Body["space_id"])
		}
	})

	t.Run("L0 multi-batch failure skips skill", func(t *testing.T) {
		server, rec := newTestCoreWithHandler(t, func(path string, _ map[string]any, callIndex int) (int, string) {
			if path == "/v3/conversation/add" && callIndex >= 2 {
				return http.StatusInternalServerError, `{"error":"boom"}`
			}
			return http.StatusOK, ""
		})
		plugin := newTestPlugin(t, server.URL, []memory.Binding{testBinding(7)}, nil)
		event := newEventFor(7)
		event.Input = []byte(chatInput(t, map[string]any{"role": "user", "content": largeUserText}))
		event.Output = []byte(`{"role":"assistant","content":"ok"}`)
		if err := plugin.Deliver(context.Background(), []callback.Event{event}); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		if rec.len() != 2 {
			t.Fatalf("Core 请求数 = %d，want 2（第二个 L0 批次失败后不调用 Skill）", rec.len())
		}
		if rec.at(1).Path != "/v3/conversation/add" {
			t.Errorf("第 2 个请求 = %s，不应调用 Skill", rec.at(1).Path)
		}
	})
}
