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
	"net/http"
	"strings"

	"github.com/tencentcloud/aigate/internal/logger"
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
			logger.Warn("gemini bridge: incomplete or non-object tool arguments, fallback to empty args", "tool_name", pt.name)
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

// geminiBridgeErrBodyMaxBytes 是非 2xx 上游错误体的最大缓存字节数（仅供提取 error.message）。
const geminiBridgeErrBodyMaxBytes = 8 * 1024

// geminiBridgeStreamWriter 把 Provider 输出的 OpenAI chat SSE 桥接为 Gemini SSE 写给内层管线。
// 非 2xx（>=400）错误响应不直写内层 w（仅缓存错误体供外层提取 message），由外层 attempt
// 统一写出干净的 Gemini 错误信封；正常流式在首个 Gemini 事件产生时才下发 SSE 头。
type geminiBridgeStreamWriter struct {
	w          http.ResponseWriter
	flusher    http.Flusher
	tr         *geminiIngressStreamTranslator
	statusCode int
	headerSent bool
	wrote      bool
	errBody    []byte
	writeErr   error
}

var (
	_ http.ResponseWriter = (*geminiBridgeStreamWriter)(nil)
	_ http.Flusher        = (*geminiBridgeStreamWriter)(nil)
)

// newGeminiBridgeStreamWriter 创建桥接流 writer；w 为内层管线 writer（如 guardrailSink / terminalGate）。
func newGeminiBridgeStreamWriter(w http.ResponseWriter) *geminiBridgeStreamWriter {
	bw := &geminiBridgeStreamWriter{w: w}
	if f, ok := w.(http.Flusher); ok {
		bw.flusher = f
	}
	bw.tr = newGeminiIngressStreamTranslator(func(payload []byte) {
		bw.ensureHeader()
		bw.wrote = true
		if bw.writeErr == nil {
			_, bw.writeErr = bw.w.Write([]byte("data: " + string(payload) + "\n\n"))
		}
		if bw.flusher != nil && bw.writeErr == nil {
			bw.flusher.Flush()
		}
	})
	bw.w.Header().Set("Content-Type", "text/event-stream")
	bw.w.Header().Set("Cache-Control", "no-cache")
	return bw
}

// Header 返回底层 writer 的 Header map。
func (bw *geminiBridgeStreamWriter) Header() http.Header { return bw.w.Header() }

// WriteHeader 记录状态码；>=400 仅记录不触达底层 writer，2xx 延迟到首次事件输出。
func (bw *geminiBridgeStreamWriter) WriteHeader(code int) {
	if bw.headerSent || bw.statusCode >= http.StatusBadRequest {
		return
	}
	bw.statusCode = code
}

// ensureHeader 首次输出 Gemini SSE 帧前下发 SSE 响应头。
func (bw *geminiBridgeStreamWriter) ensureHeader() {
	if bw.headerSent {
		return
	}
	bw.headerSent = true
	h := bw.w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	bw.w.WriteHeader(http.StatusOK)
}

// Write 处理上游 OpenAI SSE 字节：非 2xx 只缓存到 errBody（最多 8KB）不直写底层，正常流喂给回译器。
func (bw *geminiBridgeStreamWriter) Write(p []byte) (int, error) {
	if bw.statusCode >= http.StatusBadRequest {
		remain := geminiBridgeErrBodyMaxBytes - len(bw.errBody)
		if remain > 0 {
			if len(p) < remain {
				remain = len(p)
			}
			bw.errBody = append(bw.errBody, p[:remain]...)
		}
		return len(p), nil
	}
	if err := bw.tr.writeBytes(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Flush 透传到底层 Flusher（若有）；非 2xx 尚未向底层写任何字节，不提前冲刷响应头。
func (bw *geminiBridgeStreamWriter) Flush() {
	if bw.statusCode >= http.StatusBadRequest {
		return
	}
	if bw.flusher != nil {
		bw.flusher.Flush()
	}
}

// Wrote 返回是否已向底层真正写出过 Gemini SSE 字节。
func (bw *geminiBridgeStreamWriter) Wrote() bool { return bw.wrote }

// Finish 收尾回译器（幂等）；错误直通路径不追加任何流事件。
func (bw *geminiBridgeStreamWriter) Finish() {
	if bw.statusCode >= http.StatusBadRequest {
		return
	}
	bw.tr.Finish()
}

// sseToJSONArrayWriter 是最外层 SSE → JSON 数组流出口适配器（位于 terminalGate 之下）。
// 仅当状态码为 2xx 且 Content-Type 含 text/event-stream 时转换为 JSON 数组流，
// 其余响应（非 2xx 或非 SSE）原样直通，Finish 绝不追加方括号。
type sseToJSONArrayWriter struct {
	w           http.ResponseWriter
	inner       []byte
	dataLines   []string
	modeSet     bool
	passthrough bool
	started     bool
	headerOut   bool
	statusCode  int
	closed      bool
	writeErr    error
}

var (
	_ http.ResponseWriter                       = (*sseToJSONArrayWriter)(nil)
	_ http.Flusher                              = (*sseToJSONArrayWriter)(nil)
	_ interface{ Unwrap() http.ResponseWriter } = (*sseToJSONArrayWriter)(nil)
)

// newSSEToJSONArrayWriter 创建最外层 SSE → JSON 数组流适配器。
func newSSEToJSONArrayWriter(w http.ResponseWriter) *sseToJSONArrayWriter {
	return &sseToJSONArrayWriter{w: w}
}

// Header 直接返回底层真实 Header map（与内层共享同一张 map，供 terminalGate 判定 SSE）。
func (w *sseToJSONArrayWriter) Header() http.Header { return w.w.Header() }

// Unwrap 返回底层 ResponseWriter，供 http.ResponseController 穿透。
func (w *sseToJSONArrayWriter) Unwrap() http.ResponseWriter { return w.w }

// decideMode 首次执行时按状态码与 Content-Type 决定转换或直通模式。
func (w *sseToJSONArrayWriter) decideMode() {
	if w.modeSet {
		return
	}
	w.modeSet = true
	if w.statusCode == 0 {
		w.statusCode = http.StatusOK
	}
	code := w.statusCode
	if code < http.StatusOK || code >= http.StatusMultipleChoices {
		w.passthrough = true
		return
	}
	if strings.Contains(strings.ToLower(w.w.Header().Get("Content-Type")), "text/event-stream") {
		w.w.Header().Set("Content-Type", "application/json")
		return
	}
	w.passthrough = true
}

// WriteHeader 透传状态码；转换模式下 Header 中的 Content-Type 已改为 application/json。
func (w *sseToJSONArrayWriter) WriteHeader(code int) {
	if w.headerOut {
		return
	}
	w.statusCode = code
	w.decideMode()
	w.headerOut = true
	w.w.WriteHeader(code)
}

// Write 处理内层字节：直通模式原样转发；转换模式按行缓冲 SSE，遇空行派发完整事件。
func (w *sseToJSONArrayWriter) Write(p []byte) (int, error) {
	if w.closed {
		return len(p), nil
	}
	if !w.modeSet {
		if w.statusCode == 0 {
			w.statusCode = http.StatusOK
		}
		w.decideMode()
	}
	if w.passthrough {
		if !w.headerOut {
			w.WriteHeader(w.statusCode)
		}
		n, err := w.w.Write(p)
		if err != nil && w.writeErr == nil {
			w.writeErr = err
		}
		return n, err
	}

	w.inner = append(w.inner, p...)
	pos := 0
	for {
		idx := bytes.IndexByte(w.inner[pos:], '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimSuffix(string(w.inner[pos:pos+idx]), "\r")
		pos += idx + 1
		w.consumeLine(line)
	}
	if pos > 0 {
		n := copy(w.inner, w.inner[pos:])
		w.inner = w.inner[:n]
	}
	if w.writeErr != nil {
		return len(p), w.writeErr
	}
	return len(p), nil
}

// consumeLine 消费一行完整 SSE（已去掉换行符）：空行触发事件派发，非 data: 字段忽略。
func (w *sseToJSONArrayWriter) consumeLine(line string) {
	if line == "" {
		w.flushEvent()
		return
	}
	if strings.HasPrefix(line, "data:") {
		w.dataLines = append(w.dataLines, strings.TrimSpace(line[len("data:"):]))
	}
}

// flushEvent 把当前累积的多行 data 合并为一个事件并追加到 JSON 数组流。
func (w *sseToJSONArrayWriter) flushEvent() {
	if len(w.dataLines) == 0 {
		return
	}
	dataStr := strings.Join(w.dataLines, "\n")
	w.dataLines = w.dataLines[:0]
	if dataStr == "" || dataStr == "[DONE]" {
		return
	}
	if !json.Valid([]byte(dataStr)) {
		logger.Warn("gemini ingress: skip non-JSON SSE data frame when converting to JSON array", "bytes", len(dataStr))
		return
	}
	if !w.headerOut {
		w.w.Header().Set("Content-Type", "application/json")
		w.headerOut = true
		w.w.WriteHeader(w.statusCode)
	}
	prefix := ",\n"
	if !w.started {
		prefix = "[\n"
		w.started = true
	}
	if _, err := w.w.Write([]byte(prefix + dataStr)); err != nil && w.writeErr == nil {
		w.writeErr = err
	}
	w.flushUnderlying()
}

// flushUnderlying 透传 Flush 到真实底层 Flusher（若有）。
func (w *sseToJSONArrayWriter) flushUnderlying() {
	if f, ok := w.w.(http.Flusher); ok {
		f.Flush()
	}
}

// Flush 实现 http.Flusher；转换模式尚未下发 application/json 头前不提前冲刷底层，
// 避免把共享 Header map 中的 text/event-stream 提前发给客户端。
func (w *sseToJSONArrayWriter) Flush() {
	if !w.modeSet {
		w.decideMode()
	}
	if w.passthrough || w.headerOut {
		w.flushUnderlying()
	}
}

// Finish 幂等收尾：直通模式只补发未发出的状态头；转换模式闭合 JSON 数组（空流输出 "[\n]\n"）。
func (w *sseToJSONArrayWriter) Finish() {
	if w.closed {
		return
	}
	w.closed = true
	if !w.modeSet {
		if w.statusCode == 0 {
			w.statusCode = http.StatusOK
		}
		w.decideMode()
	}
	if w.passthrough {
		if !w.headerOut {
			w.WriteHeader(w.statusCode)
		}
		return
	}
	if !w.headerOut {
		w.w.Header().Set("Content-Type", "application/json")
		w.headerOut = true
		w.w.WriteHeader(w.statusCode)
	}
	if w.started {
		_, _ = w.w.Write([]byte("\n]\n"))
	} else {
		_, _ = w.w.Write([]byte("[\n]\n"))
	}
	w.flushUnderlying()
}

// Abort 异常中止数组流（幂等）：丢弃未派发的 SSE 残余并关闭后续写入，绝不补写闭合括号。
func (w *sseToJSONArrayWriter) Abort() {
	if w.closed {
		return
	}
	w.inner = nil
	w.dataLines = nil
	w.closed = true
}
