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

package provider

import (
	"fmt"
	"testing"
)

// assertRealtimeUsage 逐字段比对用量（ReportedCost 不属于上游实时帧口径）。
func assertRealtimeUsage(t *testing.T, label string, got, want Usage) {
	t.Helper()
	if got.PromptTokens != want.PromptTokens ||
		got.CompletionTokens != want.CompletionTokens ||
		got.TotalTokens != want.TotalTokens ||
		got.PromptCacheReadTokens != want.PromptCacheReadTokens ||
		got.PromptCacheWriteTokens != want.PromptCacheWriteTokens {
		t.Fatalf("%s = %+v, want %+v", label, got, want)
	}
}

// geminiUsageFrame 构造带 usageMetadata 的上游帧；fields 为追加的顶层字段。
func geminiUsageFrame(prompt, completion, total, cached int, fields string) []byte {
	if fields != "" {
		fields = "," + fields
	}
	return []byte(fmt.Sprintf(
		`{"usageMetadata":{"promptTokenCount":%d,"responseTokenCount":%d,"totalTokenCount":%d,"cachedContentTokenCount":%d}%s}`,
		prompt, completion, total, cached, fields,
	))
}

const (
	geminiInProgress = `"serverContent":{"turnComplete":false,"modelTurn":{"parts":[{"text":"partial"}]}}`
	geminiTurnDone   = `"serverContent":{"turnComplete":true}`
)

// TestRealtimeUsageAccumulator_OpenAI 校验 response.done 单次用量累加与解析失败不阻断。
func TestRealtimeUsageAccumulator_OpenAI(t *testing.T) {
	a := NewRealtimeUsageAccumulator(RealtimeUsageCumulative)
	assertRealtimeUsage(t, "empty session", a.Session(), Usage{})

	// 非 response.done、缺 usage 与非法 JSON 一律按 0 且不阻断后续帧。
	for _, frame := range []string{
		`not-json`,
		`{"type":"response.output_text.delta","delta":"x"}`,
		`{"type":"response.done","response":{}}`,
	} {
		a.ObserveOpenAI([]byte(frame))
		assertRealtimeUsage(t, "ignored frame session", a.Session(), Usage{})
		assertRealtimeUsage(t, "ignored frame delta", a.ResponseDelta(), Usage{})
	}

	a.ObserveOpenAI([]byte(`{"type":"response.done","response":{"usage":{"input_tokens":10,"output_tokens":4,"total_tokens":14,"input_token_details":{"cached_tokens":3}}}}`))
	a.ObserveOpenAI([]byte(`{"type":"response.done","response":{"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9,"input_token_details":{"cached_tokens":1}}}}`))
	assertRealtimeUsage(t, "two responses", a.Session(), Usage{PromptTokens: 17, CompletionTokens: 6, TotalTokens: 23, PromptCacheReadTokens: 4})
	// 未取走的多次响应用量合并暂存，取走一次后清空。
	assertRealtimeUsage(t, "stashed deltas", a.ResponseDelta(), Usage{PromptTokens: 17, CompletionTokens: 6, TotalTokens: 23, PromptCacheReadTokens: 4})
	assertRealtimeUsage(t, "consumed delta", a.ResponseDelta(), Usage{})

	// 缺 total_tokens 时按输入 + 输出推导，仍不阻断累加。
	a.ObserveOpenAI([]byte(`{"type":"response.done","response":{"usage":{"input_tokens":3,"output_tokens":1}}}`))
	assertRealtimeUsage(t, "derived total", a.Session(), Usage{PromptTokens: 20, CompletionTokens: 7, TotalTokens: 27, PromptCacheReadTokens: 4})
	assertRealtimeUsage(t, "derived total delta", a.ResponseDelta(), Usage{PromptTokens: 3, CompletionTokens: 1, TotalTokens: 4})
}

// TestRealtimeUsageAccumulator_GeminiCumulative 校验累计口径：会话取最后非空累计值，
// ResponseDelta 为相邻累计快照差值；无 usage 会话为 0。
func TestRealtimeUsageAccumulator_GeminiCumulative(t *testing.T) {
	a := NewRealtimeUsageAccumulator(RealtimeUsageCumulative)
	if a.Mode != RealtimeUsageCumulative {
		t.Fatalf("Mode = %v, want RealtimeUsageCumulative", a.Mode)
	}
	assertRealtimeUsage(t, "no usage session", a.Session(), Usage{})
	assertRealtimeUsage(t, "no usage delta", a.ResponseDelta(), Usage{})

	a.ObserveGemini(geminiUsageFrame(10, 5, 15, 2, ""))
	assertRealtimeUsage(t, "first snapshot session", a.Session(), Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15, PromptCacheReadTokens: 2})
	assertRealtimeUsage(t, "first snapshot delta", a.ResponseDelta(), Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15, PromptCacheReadTokens: 2})

	a.ObserveGemini([]byte(`{"serverContent":{"turnComplete":true}}`))
	assertRealtimeUsage(t, "boundary without usage delta", a.ResponseDelta(), Usage{})

	a.ObserveGemini(geminiUsageFrame(18, 11, 29, 4, `"setupComplete":{}`))
	// usageMetadata 常先于响应边界独立到达：差值须暂存到边界后仍可取走。
	a.ObserveGemini([]byte(`{"serverContent":{"turnComplete":true}}`))
	assertRealtimeUsage(t, "last cumulative session", a.Session(), Usage{PromptTokens: 18, CompletionTokens: 11, TotalTokens: 29, PromptCacheReadTokens: 4})
	assertRealtimeUsage(t, "adjacent snapshot delta", a.ResponseDelta(), Usage{PromptTokens: 8, CompletionTokens: 6, TotalTokens: 14, PromptCacheReadTokens: 2})
	assertRealtimeUsage(t, "delta consumed once", a.ResponseDelta(), Usage{})

	// 空累计值、非法 JSON 不改变「最后非空累计值」。
	a.ObserveGemini([]byte(`{"usageMetadata":{}}`))
	a.ObserveGemini([]byte(`{`))
	assertRealtimeUsage(t, "empty usage session", a.Session(), Usage{PromptTokens: 18, CompletionTokens: 11, TotalTokens: 29, PromptCacheReadTokens: 4})
	assertRealtimeUsage(t, "empty usage delta", a.ResponseDelta(), Usage{})
}

// TestRealtimeUsageAccumulator_GeminiSnapshot 校验快照口径逐帧累加与 IN_PROGRESS carry 不重复计数。
func TestRealtimeUsageAccumulator_GeminiSnapshot(t *testing.T) {
	a := NewRealtimeUsageAccumulator(RealtimeUsageSnapshot)
	if a.Mode != RealtimeUsageSnapshot {
		t.Fatalf("Mode = %v, want RealtimeUsageSnapshot", a.Mode)
	}
	assertRealtimeUsage(t, "no usage session", a.Session(), Usage{})

	first := Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15, PromptCacheReadTokens: 2}
	// IN_PROGRESS 帧首次携带快照、随后同一响应重复携带（carry）、最后边界帧再携带一次：
	// 桥接只在 response.done 边界取一次 ResponseDelta，三帧合计只能得到一次 first。
	a.ObserveGemini(geminiUsageFrame(10, 5, 15, 2, geminiInProgress))
	assertRealtimeUsage(t, "in-progress session", a.Session(), first)
	a.ObserveGemini(geminiUsageFrame(10, 5, 15, 2, geminiInProgress))
	assertRealtimeUsage(t, "carry session", a.Session(), first)
	a.ObserveGemini(geminiUsageFrame(10, 5, 15, 2, geminiTurnDone))
	assertRealtimeUsage(t, "boundary session", a.Session(), first)
	assertRealtimeUsage(t, "boundary delta once", a.ResponseDelta(), first)
	assertRealtimeUsage(t, "delta consumed", a.ResponseDelta(), Usage{})

	// 新响应的不同快照逐帧累加。
	second := Usage{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10, PromptCacheReadTokens: 1}
	a.ObserveGemini(geminiUsageFrame(7, 3, 10, 1, geminiTurnDone))
	assertRealtimeUsage(t, "two snapshots delta", a.ResponseDelta(), second)
	assertRealtimeUsage(t, "two snapshots session", a.Session(),
		Usage{PromptTokens: 17, CompletionTokens: 8, TotalTokens: 25, PromptCacheReadTokens: 3})

	a.ObserveGemini([]byte(`{"serverContent":{"turnComplete":true}}`))
	assertRealtimeUsage(t, "boundary without usage delta", a.ResponseDelta(), Usage{})
	assertRealtimeUsage(t, "boundary without usage session", a.Session(),
		Usage{PromptTokens: 17, CompletionTokens: 8, TotalTokens: 25, PromptCacheReadTokens: 3})

	// 无边界的 usage 帧也按帧累加；非法 JSON 不阻断。
	a.ObserveGemini(geminiUsageFrame(2, 1, 3, 0, ""))
	assertRealtimeUsage(t, "usage-only delta", a.ResponseDelta(), Usage{PromptTokens: 2, CompletionTokens: 1, TotalTokens: 3})
	assertRealtimeUsage(t, "usage-only session", a.Session(),
		Usage{PromptTokens: 19, CompletionTokens: 9, TotalTokens: 28, PromptCacheReadTokens: 3})
	a.ObserveGemini([]byte(`{`))
	assertRealtimeUsage(t, "invalid frame delta", a.ResponseDelta(), Usage{})
	assertRealtimeUsage(t, "invalid frame session", a.Session(),
		Usage{PromptTokens: 19, CompletionTokens: 9, TotalTokens: 28, PromptCacheReadTokens: 3})
}

// TestRealtimeUsageAccumulator_GeminiSnapshot_BridgeConsumption 按桥接真实消费模式
// （只在 response.done 边界取一次 ResponseDelta）核对取出的差值合计等于会话用量，
// 覆盖 IN_PROGRESS carry 与「usage 先独立到达、边界帧无 usage」两种归属。
func TestRealtimeUsageAccumulator_GeminiSnapshot_BridgeConsumption(t *testing.T) {
	a := NewRealtimeUsageAccumulator(RealtimeUsageSnapshot)
	first := Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15, PromptCacheReadTokens: 2}
	second := Usage{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10, PromptCacheReadTokens: 1}
	var sum Usage

	// 响应 1：首次携带 / carry / 边界再携带同一快照，只在边界取一次。
	a.ObserveGemini(geminiUsageFrame(10, 5, 15, 2, geminiInProgress))
	a.ObserveGemini(geminiUsageFrame(10, 5, 15, 2, geminiInProgress))
	a.ObserveGemini(geminiUsageFrame(10, 5, 15, 2, geminiTurnDone))
	d := a.ResponseDelta()
	assertRealtimeUsage(t, "response 1 delta", d, first)
	sum = addRealtimeUsage(sum, d)

	// 响应 2：usage 独立到达，随后边界帧无 usage。
	a.ObserveGemini(geminiUsageFrame(7, 3, 10, 1, ""))
	a.ObserveGemini([]byte(`{"serverContent":{"turnComplete":true}}`))
	d = a.ResponseDelta()
	assertRealtimeUsage(t, "response 2 delta", d, second)
	sum = addRealtimeUsage(sum, d)

	assertRealtimeUsage(t, "deltas equal session", sum, a.Session())
	assertRealtimeUsage(t, "nothing left stashed", a.ResponseDelta(), Usage{})
}
