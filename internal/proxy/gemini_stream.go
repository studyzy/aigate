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

// 本文件实现 Gemini 下游入口跨协议桥接时的 OpenAI SSE → Gemini 事件流回译器。

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
)

// geminiPendingTool 缓存单个 tool_calls index 的分片，参数收全后随终止帧统一发出。
type geminiPendingTool struct {
	id   string
	name string
	args strings.Builder
}

// geminiIngressStreamTranslator 把上游 OpenAI chat SSE 字节流回译为 Gemini SSE 事件负载。
// emit 回调接收的是单个 Gemini 事件 JSON（不含 "data: " 前缀与 "[DONE]"）。
type geminiIngressStreamTranslator struct {
	emit          func(payload []byte)
	buf           []byte
	tools         map[int]*geminiPendingTool
	order         []int
	usage         map[string]any
	pendingFinish string
	finishOut     bool
	closed        bool
}

// newGeminiIngressStreamTranslator 创建流式回译器。
func newGeminiIngressStreamTranslator(emit func([]byte)) *geminiIngressStreamTranslator {
	return &geminiIngressStreamTranslator{
		emit:  emit,
		tools: make(map[int]*geminiPendingTool),
	}
}

// writeBytes 追加一段上游 SSE 字节，按换行切出完整行处理，半行留待后续字节或 Finish。
func (t *geminiIngressStreamTranslator) writeBytes(p []byte) error {
	if t.closed {
		return nil
	}
	t.buf = append(t.buf, p...)
	for {
		idx := bytes.IndexByte(t.buf, '\n')
		if idx < 0 {
			break
		}
		line := string(t.buf[:idx])
		t.buf = t.buf[idx+1:]
		t.writeLine(strings.TrimSuffix(line, "\r"))
	}
	return nil
}

// writeLine 处理单行 SSE：只消费 data: 帧；收到 [DONE] 时触发收尾（绝不输出 [DONE]）。
func (t *geminiIngressStreamTranslator) writeLine(line string) {
	s := strings.TrimSpace(line)
	if s == "" || !strings.HasPrefix(s, "data:") {
		return
	}
	payload := strings.TrimSpace(s[len("data:"):])
	if payload == "[DONE]" {
		if !t.finishOut {
			t.finishWith(t.pendingFinish)
		}
		return
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(payload), &obj); err != nil || obj == nil {
		return
	}
	t.handleChunk(obj)
}

// handleChunk 处理一个 OpenAI 流式 chunk。
func (t *geminiIngressStreamTranslator) handleChunk(obj map[string]any) {
	if u, ok := obj["usage"].(map[string]any); ok && u != nil {
		t.usage = u
		if t.pendingFinish != "" && !t.finishOut {
			t.finishWith(t.pendingFinish)
		}
	}

	choices, _ := obj["choices"].([]any)
	if len(choices) == 0 {
		return
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return
	}
	delta, _ := choice["delta"].(map[string]any)

	if !t.finishOut {
		if rc, _ := delta["reasoning_content"].(string); rc != "" {
			t.emitPayload(buildGeminiStreamEvent([]map[string]any{{"text": rc, "thought": true}}, "", nil))
		}
		if text := geminiOpenAIContentText(delta["content"]); text != "" {
			t.emitPayload(buildGeminiStreamEvent([]map[string]any{{"text": text}}, "", nil))
		}
		if toolCalls, ok := delta["tool_calls"].([]any); ok {
			for _, raw := range toolCalls {
				tc, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				idx := geminiAsInt(tc["index"])
				pt, exists := t.tools[idx]
				if !exists {
					pt = &geminiPendingTool{}
					t.tools[idx] = pt
					t.order = append(t.order, idx)
				}
				if id, _ := tc["id"].(string); pt.id == "" && id != "" {
					pt.id = id
				}
				fn, _ := tc["function"].(map[string]any)
				if name, _ := fn["name"].(string); pt.name == "" && name != "" {
					pt.name = name
				}
				if args, _ := fn["arguments"].(string); args != "" {
					pt.args.WriteString(args)
				}
			}
		}
	}

	if fr, _ := choice["finish_reason"].(string); fr != "" && !t.finishOut {
		if t.usage != nil {
			t.finishWith(fr)
		} else {
			t.pendingFinish = fr
		}
	}
}

func (t *geminiIngressStreamTranslator) emitPayload(payload []byte) {
	if t.emit != nil {
		t.emit(payload)
	}
}

// buildGeminiStreamEvent 组装 Gemini 流式事件 JSON；usage 参数须为已转换好的 usageMetadata。
func buildGeminiStreamEvent(parts []map[string]any, finish string, usage map[string]any) []byte {
	candidate := map[string]any{
		"index":   0,
		"content": map[string]any{"role": "model", "parts": parts},
	}
	if finish != "" {
		candidate["finishReason"] = finish
	}
	obj := map[string]any{
		"candidates": []map[string]any{candidate},
	}
	if usage != nil {
		obj["usageMetadata"] = usage
	}
	b, _ := json.Marshal(obj)
	return b
}

// finishWith 发出唯一终止帧：包含全部缓冲工具的 functionCall、finishReason 与已知 usageMetadata。
func (t *geminiIngressStreamTranslator) finishWith(fr string) {
	if t.finishOut {
		return
	}
	if fr == "" {
		fr = "stop"
	}
	parts := make([]map[string]any, 0, len(t.order))
	for _, idx := range t.order {
		pt, ok := t.tools[idx]
		if !ok || pt == nil {
			continue
		}
		args, okArgs := geminiArgsObject(pt.args.String())
		if !okArgs {
			slog.Warn("gemini bridge: incomplete or non-object tool arguments, fallback to empty args", "tool_name", pt.name)
		}
		fc := map[string]any{
			"name": pt.name,
			"args": args,
		}
		if pt.id != "" {
			fc["id"] = pt.id
		}
		parts = append(parts, map[string]any{"functionCall": fc})
	}
	var usage map[string]any
	if t.usage != nil {
		usage = geminiUsageFromOpenAIUsage(t.usage)
	}
	t.emitPayload(buildGeminiStreamEvent(parts, geminiFinishReasonOpenAIToNative(fr), usage))
	t.finishOut = true
	t.pendingFinish = ""
}

// Finish 幂等收尾：冲刷残余半行（可能是最后一个未换行的 data 帧或 [DONE]），再兜底发出终止帧。
func (t *geminiIngressStreamTranslator) Finish() {
	if t.closed {
		return
	}
	if len(t.buf) > 0 {
		rest := strings.TrimSpace(string(t.buf))
		t.buf = nil
		if rest != "" {
			t.writeLine(rest)
		}
	}
	t.closed = true
	if !t.finishOut {
		t.finishWith(t.pendingFinish)
	}
}
