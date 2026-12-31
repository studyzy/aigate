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

// 本文件钉住通用推断与派生会话口径：未命中声明表的客户端（如 opencode）与裸请求按
// 真人提问序列推断并派生 aigate-auto: 会话；辅助请求与纯子代理请求仍各有独立处理。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestComputeTurnInfo_OpencodeGenericInference：opencode 未命中声明表时走通用推断：首问与工具续跑
// 同键同派生会话，追加真人提问后同派生会话但换键；标题辅助请求仍单条；子代理请求得到自己的
// 派生会话与轮次。
func TestComputeTurnInfo_OpencodeGenericInference(t *testing.T) {
	opencodeUA := "opencode/1.19.6 ai-sdk/provider-utils/4.0.23 runtime/bun/1.4.4"
	req := func(body map[string]any) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("User-Agent", opencodeUA)
		return r
	}
	first := map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "You are opencode, an interactive CLI tool."},
		map[string]any{"role": "user", "content": "介绍一下本项目的架构"},
	}}
	a := computeTurnInfo(req(first), 7, KindChat, first)
	if a.Source != "inferred" || len(a.Key) != 64 || !strings.HasPrefix(a.SessionID, "aigate-auto:") || len(a.SessionID) != len("aigate-auto:")+32 || len(a.SessionKey) != 64 {
		t.Fatalf("first opencode = %+v", a)
	}
	loop := map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "You are opencode, an interactive CLI tool."},
		map[string]any{"role": "user", "content": "介绍一下本项目的架构"},
		map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "bash"}}}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "ok"},
	}}
	if b := computeTurnInfo(req(loop), 7, KindChat, loop); b.Key != a.Key || b.SessionID != a.SessionID {
		t.Fatalf("opencode tool loop = %+v, want same turn %+v", b, a)
	}
	next := map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "You are opencode, an interactive CLI tool."},
		map[string]any{"role": "user", "content": "介绍一下本项目的架构"},
		map[string]any{"role": "assistant", "content": "done"},
		map[string]any{"role": "user", "content": "代码与文件说的一致吗?"},
	}}
	if c := computeTurnInfo(req(next), 7, KindChat, next); c.Source != "inferred" || c.Key == a.Key || c.SessionID != a.SessionID {
		t.Fatalf("second opencode ask = %+v, want new turn same session %q", c, a.SessionID)
	}
	title := map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "You are a title generator. You output ONLY a thread title."},
		map[string]any{"role": "user", "content": "Generate a title for this conversation:"},
	}}
	if got := computeTurnInfo(req(title), 7, KindChat, title); got.Source != "" || got.SessionID != "" {
		t.Fatalf("title request must be single and no derived session: %+v", got)
	}
	sub := map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "You are a file search specialist."},
		map[string]any{"role": "user", "content": "这是研究任务，不要写代码。"},
	}}
	if got := computeTurnInfo(req(sub), 7, KindChat, sub); got.Source != "inferred" || got.SessionID == a.SessionID || got.Key == a.Key {
		t.Fatalf("subagent must get its own session/turn: %+v", got)
	}
}

// TestComputeTurnInfo_BareRequestsShareDerivedSession：无任何会话来源的裸请求按首条真人提问派生
// 会话并稳定归轮；派生会话标识不按 API Key 作用域，会话键与轮次键按 API Key 作用域；显式会话头
// 优先且不派生。
func TestComputeTurnInfo_BareRequestsShareDerivedSession(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	a := computeTurnInfo(r, 7, KindChat, body)
	b := computeTurnInfo(r, 7, KindChat, body)
	if a.Source != "inferred" || a.Key != b.Key || a.SessionID == "" || a.SessionID != b.SessionID {
		t.Fatalf("bare requests = %+v / %+v, want stable derived session/turn", a, b)
	}
	if a.SessionID != deriveAutoSessionID("", "hi") {
		t.Fatalf("derived session = %q, want %q", a.SessionID, deriveAutoSessionID("", "hi"))
	}
	// 同 API Key 同 Agent 的完全相同用户消息序列的碰撞按已知限制合并；不同 key 作用域不同。
	otherKey := computeTurnInfo(r, 8, KindChat, body)
	if otherKey.Key == a.Key || otherKey.SessionID != a.SessionID || otherKey.SessionKey == a.SessionKey {
		t.Fatalf("api key must scope derived turn/session keys: %+v vs %+v", otherKey, a)
	}
	// 显式会话头优先且不派生。
	r2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r2.Header.Set("X-Conversation-ID", "explicit-sess")
	exp := computeTurnInfo(r2, 7, KindChat, body)
	if exp.SessionID != "explicit-sess" || strings.HasPrefix(exp.SessionID, "aigate-auto:") {
		t.Fatalf("explicit session must win: %+v", exp)
	}
}

// TestComputeTurnInfo_AnthropicAndResponsesShapes：Anthropic messages 的 user 块含 tool_result +
// 文本时不双计；首问与 tool_result 续跑同轮，追加真人提问换键但同派生会话；Responses 字符串
// input 与 item 数组都能推导，function_call_output 不计入人类消息。
func TestComputeTurnInfo_AnthropicAndResponsesShapes(t *testing.T) {
	// Anthropic messages：user 块含 tool_result + 文本，不双计；tool loop 同轮；初/二轮不同键。
	ant := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	first := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t0", "content": "old"},
			map[string]any{"type": "text", "text": "介绍一下本项目的架构"},
		}},
	}}
	got := computeTurnInfo(ant, 7, KindChat, first)
	if got.Source != "inferred" || len(got.Key) != 64 || got.SessionID != deriveAutoSessionID("", "介绍一下本项目的架构") || len(got.SessionKey) != 64 {
		t.Fatalf("anthropic first ask = %+v", got)
	}
	loop := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t0", "content": "old"},
			map[string]any{"type": "text", "text": "介绍一下本项目的架构"},
		}},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t1", "name": "read", "input": map[string]any{}},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok"},
		}},
	}}
	if tool := computeTurnInfo(ant, 7, KindChat, loop); tool.Key != got.Key || tool.SessionID != got.SessionID {
		t.Fatalf("anthropic tool loop = %+v, want same turn %+v", tool, got)
	}
	next := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t0", "content": "old"},
			map[string]any{"type": "text", "text": "介绍一下本项目的架构"},
		}},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t1", "name": "read", "input": map[string]any{}},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "ok"},
		}},
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "done"},
		}},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "代码与文件说的一致吗?"},
		}},
	}}
	if sec := computeTurnInfo(ant, 7, KindChat, next); sec.Source != "inferred" || sec.Key == got.Key || sec.SessionID != got.SessionID {
		t.Fatalf("anthropic second ask = %+v, want new turn same session %q", sec, got.SessionID)
	}
	// Responses input 字符串与 item 数组都能推导；function_call_output 不计入人类消息。
	respReq := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	str := map[string]any{"input": "hi"}
	if fromStr := computeTurnInfo(respReq, 7, KindChat, str); fromStr.Source != "inferred" || fromStr.SessionID != deriveAutoSessionID("", "hi") || len(fromStr.SessionKey) != 64 {
		t.Fatalf("responses string input = %+v", fromStr)
	}
	items := map[string]any{"input": []any{
		map[string]any{"type": "message", "role": "user", "content": []any{
			map[string]any{"type": "input_text", "text": "hi"},
		}},
		map[string]any{"type": "function_call_output", "call_id": "c1", "output": "ok"},
	}}
	if fromItems := computeTurnInfo(respReq, 7, KindChat, items); fromItems.Source != "inferred" || fromItems.SessionID != deriveAutoSessionID("", "hi") || fromItems.Key != computeTurnInfo(respReq, 7, KindChat, str).Key {
		t.Fatalf("responses item input = %+v", fromItems)
	}
}

// TestDeriveAutoSessionID：派生会话标识带固定前缀、32 位十六进制摘要且确定性稳定；Agent 参与派生，
// 同首问不同 Agent 不得共享摘要。
func TestDeriveAutoSessionID(t *testing.T) {
	const prefix = "aigate-auto:"
	got := deriveAutoSessionID("codex", "hi")
	if !strings.HasPrefix(got, prefix) || len(got) != len(prefix)+32 {
		t.Fatalf("deriveAutoSessionID = %q, want prefix %q with 32 hex chars", got, prefix)
	}
	if again := deriveAutoSessionID("codex", "hi"); again != got {
		t.Fatalf("deriveAutoSessionID not stable: %q vs %q", got, again)
	}
	if other := deriveAutoSessionID("codex", "hello"); other == got {
		t.Fatalf("different first message shared derived session %q", got)
	}
	if otherAgent := deriveAutoSessionID("pi", "hi"); otherAgent == got {
		t.Fatalf("different agent shared derived session %q", got)
	}
	if emptyAgent := deriveAutoSessionID("", "hi"); emptyAgent == got {
		t.Fatalf("empty agent shared derived session with codex: %q", got)
	}
}

// TestComputeTurnInfo_DerivedIdentityScopedByAgent：无显式会话标识时，不同 Agent 用同一首问（含一个
// 带 system-reminder 包装、一个纯文本）必须派生出不同会话与轮次键，不再被合并到同一轮；同 Agent 相同
// 用户消息序列仍稳定复用同一会话与轮次。
func TestComputeTurnInfo_DerivedIdentityScopedByAgent(t *testing.T) {
	qwenBody := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "<system-reminder>\nThe following skills are available.\n</system-reminder>\n探索总结一下当前项目"}}}
	piBody := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "探索总结一下当前项目"}}}
	withAgentCtx := func(r *http.Request, agent, ua string) *http.Request {
		r.Header.Set("User-Agent", ua)
		return r.WithContext(withAgent(r.Context(), agent))
	}
	qwenReq := withAgentCtx(httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil), "qwencode", "QwenCode/3.4.0 (linux; x64)")
	piReq := withAgentCtx(httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil), "pi", "pi/1.12.0 (linux; x64)")
	qwen := computeTurnInfo(qwenReq, 7, KindChat, qwenBody)
	pi := computeTurnInfo(piReq, 7, KindChat, piBody)
	if qwen.Source != "inferred" || pi.Source != "inferred" || !strings.HasPrefix(qwen.SessionID, "aigate-auto:") || !strings.HasPrefix(pi.SessionID, "aigate-auto:") {
		t.Fatalf("derived inference = %+v / %+v, want inferred derived sessions", qwen, pi)
	}
	if qwen.SessionID == pi.SessionID || qwen.SessionKey == pi.SessionKey || qwen.Key == pi.Key {
		t.Fatalf("different agents with same first prompt merged: qwen=%+v pi=%+v", qwen, pi)
	}
	qwenAgain := computeTurnInfo(qwenReq, 7, KindChat, qwenBody)
	if qwenAgain.SessionID != qwen.SessionID || qwenAgain.Key != qwen.Key {
		t.Fatalf("same agent request not stable: %+v vs %+v", qwenAgain, qwen)
	}
	if qwen.SessionID != deriveAutoSessionID("qwencode", "探索总结一下当前项目") || pi.SessionID != deriveAutoSessionID("pi", "探索总结一下当前项目") {
		t.Fatalf("derived session /= agent-scoped hash: qwen=%q pi=%q", qwen.SessionID, pi.SessionID)
	}
}

// TestExtractTurnUserMessages_ResponsesInputAcrossProfiles：声明表命中 pi/claude/kilo 时同样支持
// Responses input 形状（通用能力保留），function_call_output 不计入人类消息。
func TestExtractTurnUserMessages_ResponsesInputAcrossProfiles(t *testing.T) {
	body := map[string]any{"prompt_cache_key": "s", "input": []any{
		map[string]any{"type": "message", "role": "user", "content": []any{
			map[string]any{"type": "input_text", "text": "介绍一下"},
		}},
		map[string]any{"type": "function_call_output", "call_id": "c1", "output": "ok"},
	}}
	for _, ua := range []string{piTestUA, claudeTestUA, kiloTestUA} {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("User-Agent", ua)
		p := matchClientProfile(r, body)
		if p == nil {
			t.Fatalf("%s: no profile matched", ua)
		}
		texts, single := extractTurnUserMessages(body, KindChat, p)
		if single || len(texts) != 1 || texts[0] != "介绍一下" {
			t.Fatalf("%s: texts=%q single=%v, want [介绍一下]", ua, texts, single)
		}
	}
}

// TestProfileIDValueSkipsOversizedCandidate：来源链中空、超长候选跳过并继续下一来源。
func TestProfileIDValueSkipsOversizedCandidate(t *testing.T) {
	sources := []idSource{
		{kind: idSourceBodyString, path: []string{"oversized"}},
		{kind: idSourceBodyString, path: []string{"empty"}},
		{kind: idSourceBodyString, path: []string{"valid"}},
	}
	body := map[string]any{
		"oversized": strings.Repeat("a", maxSessionIDLen+1),
		"empty":     "  ",
		"valid":     "ok-id",
	}
	if got := profileIDValue(nil, body, sources, nil); got != "ok-id" {
		t.Fatalf("profileIDValue = %q, want ok-id (oversized and empty candidates must be skipped)", got)
	}
}
