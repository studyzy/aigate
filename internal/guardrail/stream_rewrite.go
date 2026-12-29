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

package guardrail

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// streamRewriteMaxFrameBytes 是帧级重组缓冲的硬上限，与累加器同量级。
// 超限时该帧原样直通（放弃本帧还原，绝不无限缓冲）。
const streamRewriteMaxFrameBytes = GuardrailStreamBufferMaxBytes

// frameKind 是按「文本是否可能跨帧」对 SSE 帧做的分类。
type frameKind int

const (
	// frameOther 不携带目标文本，原样透传。
	frameOther frameKind = iota
	// frameDelta 携带增量文本，可能与同一通道的下一帧拼成一个令牌。
	frameDelta
	// frameComplete 携带完整文本（收尾事件），独立整串还原。
	frameComplete
)

// textTarget 是一个待还原的文本字段：get/set 闭包指向已解析的 JSON 对象，
// channel 是拼接令牌的通道键（不同 channel 的文本绝不互相合并）。
type textTarget struct {
	channel string
	get     func() string
	set     func(string)
}

// pendingHold 是一个通道在暂缓帧里未决的文本。
type pendingHold struct {
	channel string
	target  textTarget
	// text 是该帧上该通道的完整未决文本；冲刷时走 ReplaceFinal 兜底。
	text string
}

// pendingFrame 是因「文本尾部可能是半个令牌」而暂缓下发的帧。
//
// 每个通道各自保存一份：跨通道合并会把 content 的文本写进 tool_calls arguments
// 之类的另一个字段，静默损坏模型输出。多目标 delta 帧可以让同一帧上多个通道
// 一起暂缓，但下发时仍只按原骨架重编码一次。
type pendingFrame struct {
	head  []byte
	tail  []byte
	obj   map[string]any
	holds []pendingHold
}

// StreamRewriter 在直通写出层对 SSE 字节做实时令牌还原。
//
// 设计约束：
//   - **不合成任何帧**：暂缓的帧在解析出结果后按原骨架重编码下发，不发明新帧；
//   - 非目标帧逐字节原样转发，不做「解析再序列化」；只有终止类帧（[DONE]、
//     finish_reason 非空、message_stop / message_delta / content_block_stop、
//     Responses 收尾事件）才冲刷暂缓帧，普通帧（role / usage / ping / created 等）
//     不触发冲刷；
//   - 解码用 UseNumber、编码 SetEscapeHTML(false)，避免数字精度与转义形态漂移。
type StreamRewriter struct {
	route string
	detok *Detokenizer

	buf     []byte
	pending map[string]*pendingFrame
	order   []string
}

// NewStreamRewriter 按写出路径构造重写器。
func NewStreamRewriter(route string, d *Detokenizer) *StreamRewriter {
	return &StreamRewriter{route: route, detok: d, pending: make(map[string]*pendingFrame)}
}

// Write 喂入原始 SSE 字节，返回可下发的字节（可能为空）。
func (s *StreamRewriter) Write(p []byte) []byte {
	if s == nil || s.detok == nil {
		return p
	}
	s.buf = append(s.buf, p...)
	var out []byte
	for {
		frame, rest, ok := splitSSEFrame(s.buf)
		if !ok {
			break
		}
		s.buf = rest
		out = append(out, s.handleFrame(frame)...)
	}
	if len(s.buf) > streamRewriteMaxFrameBytes {
		// 超限：把这一帧原样下发并清掉缓冲，但**不永久关闭还原**——后续正常帧照常处理。
		out = append(out, s.flushAll()...)
		out = append(out, s.buf...)
		s.buf = nil
	}
	return out
}

// Finish 冲刷帧级缓冲与暂缓帧；流结束时由 sink 调用一次。
func (s *StreamRewriter) Finish() []byte {
	if s == nil || s.detok == nil {
		return nil
	}
	var out []byte
	out = append(out, s.flushAll()...)
	if len(s.buf) > 0 {
		out = append(out, s.buf...)
		s.buf = nil
	}
	return out
}

// Discard 丢弃两层缓冲（上游中途失败时用），不合成任何内容。
func (s *StreamRewriter) Discard() {
	if s == nil {
		return
	}
	s.buf = nil
	s.pending = make(map[string]*pendingFrame)
	s.order = nil
}

// handleFrame 处理一个完整帧，返回要下发的字节。
func (s *StreamRewriter) handleFrame(frame []byte) []byte {
	head, data, tail, ok := splitFrameData(frame)
	if !ok {
		if isDoneFrame(frame) {
			// [DONE] 是终止帧：先冲刷暂缓帧再原样下发。
			return append(s.flushAll(), frame...)
		}
		return frame
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return frame // 非 JSON 帧原样透传
	}

	if isGeminiRoute(s.route) {
		return s.handleGeminiFrame(head, obj, tail, frame)
	}

	kind, targets := s.targetsOf(obj)
	switch kind {
	case frameComplete:
		out := s.flushAll()
		changed := false
		for _, t := range targets {
			orig := t.get()
			if orig == "" {
				continue
			}
			if repl, hit := s.detok.ReplaceFinal(orig); hit {
				t.set(repl)
				changed = true
			}
		}
		if !changed {
			return append(out, frame...)
		}
		return append(out, encodeFrame(head, obj, tail)...)
	case frameDelta:
		return s.handleDeltaFrame(head, obj, tail, frame, targets)
	default:
		if s.isTerminal(s.route, obj) {
			return append(s.flushAll(), frame...)
		}
		return frame
	}
}

// handleDeltaFrame 处理一个 delta 帧的全部目标。
//
// 每个目标先与自己通道的暂缓文本合并再解析：多目标帧（例如一帧里带多个
// tool_calls）也要把上一个暂缓帧里的半个令牌接上，不能先孤立冲刷暂缓帧、
// 再把当前帧各字段当成独立整串还原。跨通道绝不合并文本。
func (s *StreamRewriter) handleDeltaFrame(
	head []byte, obj map[string]any, tail, frame []byte, targets []textTarget,
) []byte {
	byChannel := make(map[string]textTarget, len(targets))
	order := make([]string, 0, len(targets))
	for _, t := range targets {
		if _, exists := byChannel[t.channel]; exists {
			continue
		}
		byChannel[t.channel] = t
		order = append(order, t.channel)
	}
	current := make(map[string]string, len(order))
	holds := make(map[string]string, len(order))
	var out []byte

	// 有暂缓帧的通道：旧帧承载已解析前缀，当前帧承载未决尾部。
	emitted := make(map[*pendingFrame]bool, len(order))
	for _, ch := range order {
		p := s.pending[ch]
		if p == nil || emitted[p] {
			continue
		}
		emitted[p] = true
		for _, h := range p.holds {
			s.dropPending(h.channel)
			t, continued := byChannel[h.channel]
			text := ""
			if continued {
				text = t.get()
			}
			combined := h.text + text
			if !continued {
				// 该通道本帧没有后续碎片：随旧帧做截断兜底后下发。
				repl, _ := s.detok.ReplaceFinal(combined)
				h.target.set(repl)
				continue
			}
			resolved, tailText, _ := s.detok.Replace(combined)
			h.target.set(resolved)
			current[h.channel] = tailText
			if tailText != "" {
				holds[h.channel] = tailText
			}
		}
		out = append(out, encodeFrame(p.head, p.obj, p.tail)...)
	}
	// 没有暂缓帧的通道：整段文本直接解析，尾部可能是半个令牌时暂缓当前帧。
	for _, ch := range order {
		if _, done := current[ch]; done {
			continue
		}
		t := byChannel[ch]
		text := t.get()
		resolved, tailText, _ := s.detok.Replace(text)
		current[ch] = resolved
		if tailText != "" {
			holds[ch] = text
		}
	}
	changed := false
	for _, ch := range order {
		t := byChannel[ch]
		if t.get() != current[ch] {
			changed = true
		}
		t.set(current[ch])
	}
	if len(holds) > 0 {
		p := &pendingFrame{head: head, tail: tail, obj: obj}
		for _, ch := range order {
			if text, ok := holds[ch]; ok {
				p.holds = append(p.holds, pendingHold{channel: ch, target: byChannel[ch], text: text})
				s.putPending(ch, p)
			}
		}
		return out
	}
	if !changed {
		return append(out, frame...)
	}
	return append(out, encodeFrame(head, obj, tail)...)
}

func (s *StreamRewriter) putPending(ch string, p *pendingFrame) {
	if s.pending == nil {
		s.pending = make(map[string]*pendingFrame)
	}
	if _, exists := s.pending[ch]; !exists {
		s.order = append(s.order, ch)
	}
	s.pending[ch] = p
}

func (s *StreamRewriter) dropPending(ch string) {
	delete(s.pending, ch)
	for i, k := range s.order {
		if k == ch {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}

// flushPending 下发某个通道所在的暂缓帧（文本走 ReplaceFinal 含截断兜底）。
// 同一帧上的其它通道一并兜底并解除暂缓，帧本身只按原骨架重编码一次。
func (s *StreamRewriter) flushPending(ch string) []byte {
	p := s.pending[ch]
	if p == nil {
		return nil
	}
	for _, h := range p.holds {
		s.dropPending(h.channel)
		// 无论是否命中都要写回：暂缓时对象里的字段只写了已解析前缀，未决尾部还在 h.text 里。
		repl, _ := s.detok.ReplaceFinal(h.text)
		h.target.set(repl)
	}
	return encodeFrame(p.head, p.obj, p.tail)
}

// flushAll 按到达顺序冲刷全部通道的暂缓帧。
func (s *StreamRewriter) flushAll() []byte {
	if len(s.order) == 0 {
		return nil
	}
	var out []byte
	order := append([]string(nil), s.order...)
	for _, ch := range order {
		out = append(out, s.flushPending(ch)...)
	}
	return out
}

// isTerminal 判断一个非目标帧是否会结束当前输出（需要先冲刷暂缓帧保序）。
func (s *StreamRewriter) isTerminal(route string, obj map[string]any) bool {
	r := strings.ToLower(strings.TrimSpace(route))
	switch {
	case strings.Contains(r, "responses"):
		// Responses 的收尾事件已归入 frameComplete；其余非目标帧（created / in_progress 等）不冲刷。
		return false
	case strings.Contains(r, "anthropic"), strings.Contains(r, "messages"):
		switch typ, _ := obj["type"].(string); typ {
		case "message_stop", "message_delta", "content_block_stop":
			return true
		}
		return false
	case strings.Contains(r, "gemini"):
		cands, _ := obj["candidates"].([]any)
		for _, raw := range cands {
			c, _ := raw.(map[string]any)
			if fr, ok := c["finishReason"].(string); ok && fr != "" && fr != "FINISH_REASON_UNSPECIFIED" {
				return true
			}
		}
		return false
	default:
		choices, _ := obj["choices"].([]any)
		for _, raw := range choices {
			choice, _ := raw.(map[string]any)
			if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
				return true
			}
		}
		return false
	}
}

// isDoneFrame 报告原始帧是否是 data: [DONE]。
func isDoneFrame(frame []byte) bool {
	for _, line := range bytes.Split(frame, []byte("\n")) {
		trimmed := bytes.TrimSpace(bytes.TrimSuffix(line, []byte("\r")))
		if bytes.Equal(trimmed, []byte("data: [DONE]")) {
			return true
		}
	}
	return false
}

// splitSSEFrame 从 buf 里切出第一个完整帧（以空行结尾），返回帧、剩余字节与是否切出。
func splitSSEFrame(buf []byte) (frame, rest []byte, ok bool) {
	for _, sep := range [][]byte{[]byte("\r\n\r\n"), []byte("\n\n"), []byte("\r\r")} {
		if i := bytes.Index(buf, sep); i >= 0 {
			end := i + len(sep)
			return buf[:end], buf[end:], true
		}
	}
	return nil, buf, false
}

// splitFrameData 在帧里定位 data: 行的 JSON 载荷，返回载荷前后的原始字节切片。
//
// 按字节偏移切而不是按行重排：head/tail 逐字保留（含 event:/id:/注释行与帧尾空行），
// 只替换载荷本身，因此帧分隔符与所有其它行都不会漂移。
func splitFrameData(frame []byte) (head, data, tail []byte, ok bool) {
	start := 0
	for start < len(frame) {
		end := bytes.IndexByte(frame[start:], '\n')
		lineEnd := len(frame)
		if end >= 0 {
			lineEnd = start + end
		}
		line := frame[start:lineEnd]
		trimmed := bytes.TrimSuffix(line, []byte("\r"))
		if bytes.HasPrefix(trimmed, []byte("data:")) {
			payloadStart := start + len("data:")
			for payloadStart < lineEnd && (frame[payloadStart] == ' ' || frame[payloadStart] == '\t') {
				payloadStart++
			}
			payloadEnd := lineEnd
			if payloadEnd > payloadStart && frame[payloadEnd-1] == '\r' {
				payloadEnd--
			}
			payload := bytes.TrimSpace(frame[payloadStart:payloadEnd])
			if len(payload) == 0 || payload[0] != '{' {
				return nil, nil, nil, false
			}
			head = frame[:payloadStart]
			data = payload
			tail = frame[payloadEnd:]
			return head, data, tail, true
		}
		if end < 0 {
			break
		}
		start = lineEnd + 1
	}
	return nil, nil, nil, false
}

// encodeFrame 按原骨架重编码：head（含 "data: " 前缀）与 tail（含换行与空行）
// 逐字保留，只替换中间的载荷。
func encodeFrame(head []byte, obj map[string]any, tail []byte) []byte {
	var payload bytes.Buffer
	enc := json.NewEncoder(&payload)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		// 编码失败时宁可下发空 data 也不产出坏帧。
		out := append([]byte{}, head...)
		out = append(out, "{}"...)
		return append(out, tail...)
	}
	encoded := bytes.TrimRight(payload.Bytes(), "\n")
	out := make([]byte, 0, len(head)+len(encoded)+len(tail))
	out = append(out, head...)
	out = append(out, encoded...)
	out = append(out, tail...)
	return out
}

// targetsOf 按写出路径返回帧种类与待还原的文本字段。
func (s *StreamRewriter) targetsOf(obj map[string]any) (frameKind, []textTarget) {
	r := strings.ToLower(strings.TrimSpace(s.route))
	switch {
	case strings.Contains(r, "responses"):
		return responsesTargets(obj)
	case strings.Contains(r, "anthropic"), strings.Contains(r, "messages"):
		return anthropicTargets(obj)
	default:
		return chatTargets(obj)
	}
}

func chatTargets(obj map[string]any) (frameKind, []textTarget) {
	choices, _ := obj["choices"].([]any)
	var targets []textTarget
	for i, raw := range choices {
		choice, _ := raw.(map[string]any)
		delta, _ := choice["delta"].(map[string]any)
		if delta == nil {
			continue
		}
		idx := i
		if n, ok := numIndex(choice["index"]); ok {
			idx = n
		}
		if _, ok := delta["content"].(string); ok {
			targets = append(targets, stringTarget(delta, "content", fmt.Sprintf("chat:%d:content", idx)))
		}
		calls, _ := delta["tool_calls"].([]any)
		for j, c := range calls {
			call, _ := c.(map[string]any)
			fn, _ := call["function"].(map[string]any)
			if fn == nil {
				continue
			}
			callIdx := j
			if n, ok := numIndex(call["index"]); ok {
				callIdx = n
			}
			if _, ok := fn["arguments"].(string); ok {
				targets = append(targets, stringTarget(fn, "arguments", fmt.Sprintf("chat:%d:tool:%d:args", idx, callIdx)))
			}
		}
	}
	if len(targets) == 0 {
		return frameOther, nil
	}
	return frameDelta, targets
}

func anthropicTargets(obj map[string]any) (frameKind, []textTarget) {
	if typ, _ := obj["type"].(string); typ != "content_block_delta" {
		return frameOther, nil
	}
	delta, _ := obj["delta"].(map[string]any)
	if delta == nil {
		return frameOther, nil
	}
	idx := 0
	if n, ok := numIndex(obj["index"]); ok {
		idx = n
	}
	var targets []textTarget
	switch sub, _ := delta["type"].(string); sub {
	case "text_delta":
		if _, ok := delta["text"].(string); ok {
			targets = append(targets, stringTarget(delta, "text", fmt.Sprintf("anth:%d:text", idx)))
		}
	case "input_json_delta":
		if _, ok := delta["partial_json"].(string); ok {
			targets = append(targets, stringTarget(delta, "partial_json", fmt.Sprintf("anth:%d:json", idx)))
		}
	}
	if len(targets) == 0 {
		return frameOther, nil
	}
	return frameDelta, targets
}

func isGeminiRoute(route string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(route)), "gemini")
}

// handleGeminiFrame 处理 Gemini 流式帧的令牌还原。
//
// 规则：
//   - 普通 text 参与 gemini_text 通道跨帧拼接（detok.Replace），未闭合尾巴继续暂缓，
//     不把半截令牌用 ReplaceFinal 截断猜测后提前发出；
//   - 非终止且无 text/functionCall 的帧（thought-only、纯签名、usage 等）原样透传，不打断 pending；
//   - 纯 functionCall 帧或终止帧先冲刷 pending 再下发当前帧；
//   - 同帧含 text 与 functionCall 时，合并还原后的前文先输出、functionCall 后输出且不整帧扣留；
//     args 原地递归还原字符串叶子，不经过 JSON 序列化往返，保留大整数精度与字符串转义。
func (s *StreamRewriter) handleGeminiFrame(head []byte, obj map[string]any, tail, frame []byte) []byte {
	const ch = "gemini_text"
	textT, hasText, fcs := geminiFrameTargets(obj)

	fcChanged := false
	for _, fc := range fcs {
		if v, ok := fc["args"]; ok {
			if nv, chg := replaceGeminiArgsValue(s.detok, v); chg {
				fc["args"] = nv
				fcChanged = true
			}
		}
	}

	terminal := s.isTerminal(s.route, obj)
	if !hasText {
		if len(fcs) > 0 || terminal {
			out := s.flushAll()
			if fcChanged {
				return append(out, encodeFrame(head, obj, tail)...)
			}
			return append(out, frame...)
		}
		return frame
	}

	curText := textT.get()
	if p := s.pending[ch]; p != nil {
		// 存在暂缓前文：与本帧正文合并后用 detok.Replace 解析，写回旧帧先下发。
		s.dropPending(ch)
		resolved, tailText := "", ""
		for _, h := range p.holds {
			combined := h.text + curText
			if terminal {
				resolved, _ = s.detok.ReplaceFinal(combined)
				tailText = ""
			} else {
				resolved, tailText, _ = s.detok.Replace(combined)
			}
			h.target.set(resolved)
			curText = tailText
		}
		out := encodeFrame(p.head, p.obj, p.tail)
		if tailText == "" || terminal {
			// 全部正文已并入旧帧 p，当前帧正文置空后照常下发其 functionCall 等其余内容。
			textT.set("")
			return append(out, encodeFrame(head, obj, tail)...)
		}
		if len(fcs) == 0 {
			textT.set(tailText)
			s.putPending(ch, &pendingFrame{
				head: head, tail: tail, obj: obj,
				holds: []pendingHold{{channel: ch, target: textT, text: tailText}},
			})
			return out
		}
		// 当前帧还有 functionCall：当前帧正文置空后立即下发（前文已由 p 输出，不重复），
		// 未闭合尾巴交给仅含文本 part 的暂缓骨架继续拼接。
		textT.set("")
		out = append(out, encodeFrame(head, obj, tail)...)
		s.putGeminiTextTail(head, tail, obj, textT, tailText)
		return out
	}

	resolved, tailText, _ := s.detok.Replace(curText)
	if terminal {
		resolved, _ = s.detok.ReplaceFinal(curText)
		tailText = ""
	}
	if tailText == "" {
		textT.set(resolved)
		if fcChanged || resolved != curText {
			return encodeFrame(head, obj, tail)
		}
		return frame
	}

	if len(fcs) == 0 {
		textT.set(resolved)
		s.putPending(ch, &pendingFrame{
			head: head, tail: tail, obj: obj,
			holds: []pendingHold{{channel: ch, target: textT, text: curText}},
		})
		return nil
	}
	// 无暂缓前文但本帧同时有未闭合尾巴与 functionCall：先发已解析正文与 functionCall，
	// 未闭合尾巴放入文本暂缓骨架，下一文本帧继续拼接，保证不丢字、不重复下发 functionCall。
	textT.set(resolved)
	out := encodeFrame(head, obj, tail)
	s.putGeminiTextTail(head, tail, obj, textT, tailText)
	return out
}

// putGeminiTextTail 把未闭合尾巴记入 gemini_text 暂缓通道；若当前帧已先行下发过
// functionCall，则从复用的暂缓骨架中剔除 functionCall 等非文本 part，避免重复下发。
func (s *StreamRewriter) putGeminiTextTail(head, tail []byte, obj map[string]any, textT textTarget, tailText string) {
	const ch = "gemini_text"
	cands, _ := obj["candidates"].([]any)
	for _, rawC := range cands {
		c, _ := rawC.(map[string]any)
		content, _ := c["content"].(map[string]any)
		if content == nil {
			continue
		}
		parts, _ := content["parts"].([]any)
		kept := make([]any, 0, len(parts))
		for _, rawP := range parts {
			p, _ := rawP.(map[string]any)
			if p == nil {
				continue
			}
			if thought, _ := p["thought"].(bool); thought {
				continue
			}
			if _, ok := p["text"].(string); ok {
				kept = append(kept, p)
			}
		}
		content["parts"] = kept
	}
	textT.set(tailText)
	s.putPending(ch, &pendingFrame{
		head: head, tail: tail, obj: obj,
		holds: []pendingHold{{channel: ch, target: textT, text: tailText}},
	})
}

// geminiFrameTargets 提取 Gemini 帧聚合后的正文 target（如有）与全部 functionCall。
func geminiFrameTargets(obj map[string]any) (textTarget, bool, []map[string]any) {
	cands, _ := obj["candidates"].([]any)
	var textParts []map[string]any
	var fcs []map[string]any
	for _, rawC := range cands {
		c, _ := rawC.(map[string]any)
		content, _ := c["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, rawP := range parts {
			p, _ := rawP.(map[string]any)
			if p == nil {
				continue
			}
			if thought, _ := p["thought"].(bool); thought {
				continue
			}
			if fc, ok := p["functionCall"].(map[string]any); ok && fc != nil {
				fcs = append(fcs, fc)
				continue
			}
			if _, ok := p["text"].(string); ok {
				textParts = append(textParts, p)
			}
		}
	}
	if len(textParts) == 0 {
		return textTarget{}, false, fcs
	}
	parts := textParts
	return textTarget{
		channel: "gemini_text",
		get: func() string {
			var sb strings.Builder
			for _, pt := range parts {
				if s, ok := pt["text"].(string); ok {
					sb.WriteString(s)
				}
			}
			return sb.String()
		},
		set: func(v string) {
			for i, pt := range parts {
				if i == 0 {
					pt["text"] = v
				} else {
					pt["text"] = ""
				}
			}
		},
	}, true, fcs
}

// replaceGeminiArgsValue 原地递归还原 args 内的字符串叶子并返回是否发生替换。
// 数字（json.Number / float64）与其它标量原样保留，不经过 JSON 序列化与反序列化往返。
func replaceGeminiArgsValue(d *Detokenizer, v any) (any, bool) {
	switch val := v.(type) {
	case string:
		repl, hit := d.ReplaceFinal(val)
		return repl, hit
	case map[string]any:
		changed := false
		for k, mv := range val {
			if nv, chg := replaceGeminiArgsValue(d, mv); chg {
				val[k] = nv
				changed = true
			}
		}
		return val, changed
	case []any:
		changed := false
		for i, ev := range val {
			if nv, chg := replaceGeminiArgsValue(d, ev); chg {
				val[i] = nv
				changed = true
			}
		}
		return val, changed
	default:
		return v, false
	}
}

// responsesDeltaEvents 是增量文本事件：delta 字段可能含令牌。
var responsesDeltaEvents = map[string]bool{
	"response.output_text.delta":             true,
	"response.refusal.delta":                 true,
	"response.function_call_arguments.delta": true,
	"response.custom_tool_call_input.delta":  true,
	"response.reasoning_summary_text.delta":  true,
}

// responsesCompleteEvents 是携带完整文本的收尾事件。
var responsesCompleteEvents = map[string]bool{
	"response.output_text.done":             true,
	"response.refusal.done":                 true,
	"response.content_part.done":            true,
	"response.output_item.done":             true,
	"response.function_call_arguments.done": true,
	"response.custom_tool_call_input.done":  true,
	"response.reasoning_summary_text.done":  true,
	"response.reasoning_summary_part.done":  true,
	"response.completed":                    true,
	"response.incomplete":                   true,
	"response.failed":                       true,
}

func responsesTargets(obj map[string]any) (frameKind, []textTarget) {
	typ, _ := obj["type"].(string)
	switch {
	case responsesDeltaEvents[typ]:
		if _, ok := obj["delta"].(string); ok {
			ch := strings.Join([]string{
				"resp", fmt.Sprint(obj["item_id"]), fmt.Sprint(obj["output_index"]),
				fmt.Sprint(obj["content_index"]), typ,
			}, ":")
			return frameDelta, []textTarget{stringTarget(obj, "delta", ch)}
		}
		return frameOther, nil
	case responsesCompleteEvents[typ]:
		targets := responsesCompleteTargets(obj)
		// 收尾事件的分类不能取决于是否找到文本字段：没有文本字段时仍须冲刷暂缓帧。
		return frameComplete, targets
	default:
		return frameOther, nil
	}
}

// responsesCompleteTargets 收集收尾事件里的全部文本字段。
func responsesCompleteTargets(obj map[string]any) []textTarget {
	var targets []textTarget
	collect := func(m map[string]any) {
		for _, key := range []string{"text", "refusal", "arguments", "input", "delta"} {
			if _, ok := m[key].(string); ok {
				targets = append(targets, stringTarget(m, key, "complete"))
			}
		}
	}
	collectBlocks := func(owner map[string]any, key string) {
		arr, ok := owner[key].([]any)
		if !ok {
			return
		}
		for _, raw := range arr {
			if block, ok := raw.(map[string]any); ok {
				collect(block)
			}
		}
	}
	collect(obj)
	if part, ok := obj["part"].(map[string]any); ok {
		collect(part)
	}
	if item, ok := obj["item"].(map[string]any); ok {
		collect(item)
		collectBlocks(item, "content")
		collectBlocks(item, "summary")
	}
	if resp, ok := obj["response"].(map[string]any); ok {
		if output, ok := resp["output"].([]any); ok {
			for _, raw := range output {
				item, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				collect(item)
				collectBlocks(item, "content")
				collectBlocks(item, "summary")
			}
		}
	}
	return targets
}

// stringTarget 返回读写 owner[key] 的闭包；调用方已确认该键是字符串。
func stringTarget(owner map[string]any, key, channel string) textTarget {
	return textTarget{
		channel: channel,
		get: func() string {
			s, _ := owner[key].(string)
			return s
		},
		set: func(v string) { owner[key] = v },
	}
}

// numIndex 把 JSON 数字（UseNumber 解码后是 json.Number）转成 int。
func numIndex(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		if err == nil {
			return int(i), true
		}
	case float64:
		return int(n), true
	}
	return 0, false
}
