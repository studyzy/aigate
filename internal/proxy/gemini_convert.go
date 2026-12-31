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

// 本文件实现 Gemini 下游入口跨协议桥接时的 Gemini ↔ OpenAI chat 双向转换，
// 与 provider 内 Gemini 上游转换职责分离：
//   - geminiRequestToOpenAI：Gemini generateContent 请求 → OpenAI chat completions 请求；
//   - 响应与流式回译在同一文件按桥接方向扩展，不复用上游适配器的出站清洗逻辑。

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/tencentcloud/aigate/internal/logger"
)

// bridgeFrag 是消息重排前的中间片段；origSeq 为片段在原始列表中的序号。
type bridgeFrag struct {
	msg      map[string]any
	toolName string
	isTool   bool
	origSeq  int
}

// bridgeToolResult 暂存单个 functionResponse 归并出的工具结果字段。
type bridgeToolResult struct {
	id      string
	name    string
	content string
}

// bridgeTextSeg 记录普通 text 与 thought text 的出现顺序与类型。
type bridgeTextSeg struct {
	text    string
	thought bool
}

// geminiRequestToOpenAI 把 Gemini 下游入口请求体转换为 OpenAI chat completions 请求体（纯函数）。
// 模型名固定取 URL 解析出的 modelName；未知顶层字段（sessionId 等）与 thoughtSignature 忽略。
func geminiRequestToOpenAI(modelName string, rawBody []byte) (map[string]any, error) {
	var decoded any
	if err := json.Unmarshal(rawBody, &decoded); err != nil {
		return nil, fmt.Errorf("invalid request JSON: %w", err)
	}
	req, ok := decoded.(map[string]any)
	if !ok || req == nil {
		return nil, errors.New("request body must be a JSON object")
	}

	gen, _ := req["generationConfig"].(map[string]any)
	if n, ok := gemBridgeNumber(gemBridgeFirst(gen, "candidateCount")); ok && n > 1 {
		return nil, errors.New("candidateCount > 1 is not supported")
	}
	contents, ok := req["contents"].([]any)
	if !ok {
		return nil, errors.New("contents is required")
	}

	systemText := gemBridgeSystemText(req["systemInstruction"])
	frags := make([]bridgeFrag, 0, len(contents))
	origSeq := 0
	callSeq := 0
	appendFrag := func(msg map[string]any, toolName string, isTool bool) {
		frags = append(frags, bridgeFrag{msg: msg, toolName: toolName, isTool: isTool, origSeq: origSeq})
		origSeq++
	}

	var pendingThoughts []string
	for _, item := range contents {
		cm, ok := item.(map[string]any)
		if !ok {
			logger.Debug("gemini bridge: skipping non-object content item")
			continue
		}
		role := "user"
		if r, _ := cm["role"].(string); r == "model" {
			role = "assistant"
		}
		parts, _ := cm["parts"].([]any)
		fcCalls := make([]map[string]any, 0)
		frItems := make([]bridgeToolResult, 0)
		segs := make([]bridgeTextSeg, 0)
		mediaParts := make([]map[string]any, 0)

		for _, pv := range parts {
			p, ok := pv.(map[string]any)
			if !ok {
				continue
			}
			if fc, ok := p["functionCall"].(map[string]any); ok {
				id, _ := fc["id"].(string)
				if id == "" {
					callSeq++
					id = fmt.Sprintf("call_gemini_%d", callSeq)
				}
				name, _ := fc["name"].(string)
				argsStr, err := gemBridgeArgsString(fc["args"])
				if err != nil {
					return nil, err
				}
				fcCalls = append(fcCalls, map[string]any{
					"id":   id,
					"type": "function",
					"function": map[string]any{
						"name":      name,
						"arguments": argsStr,
					},
				})
				continue
			}
			if fr, ok := p["functionResponse"].(map[string]any); ok {
				id, _ := fr["id"].(string)
				name, _ := fr["name"].(string)
				frItems = append(frItems, bridgeToolResult{id: id, name: name, content: gemBridgeResponseContent(fr["response"])})
				continue
			}

			thought, _ := p["thought"].(bool)
			if text, ok := p["text"].(string); ok && text != "" {
				segs = append(segs, bridgeTextSeg{text: text, thought: thought})
			}
			if in, ok := gemBridgeFirstMap(p, "inlineData", "inline_data"); ok {
				mime := gemBridgeMIME(in)
				data, _ := in["data"].(string)
				if strings.HasPrefix(mime, "image/") && data != "" {
					mediaParts = append(mediaParts, gemBridgeImageURLPart("data:"+mime+";base64,"+data))
				} else {
					logger.Warn("gemini bridge: skipping non-image or empty inlineData part", "mime_type", mime)
				}
			}
			if fd, ok := gemBridgeFirstMap(p, "fileData", "file_data"); ok {
				uri := gemBridgeString(gemBridgeFirst(fd, "fileUri", "file_uri"))
				mime := gemBridgeMIME(fd)
				isHTTP := strings.HasPrefix(uri, "https://") || strings.HasPrefix(uri, "http://")
				if isHTTP && (mime == "" || strings.HasPrefix(mime, "image/")) {
					// 直接透传图片 URL，绝不主动下载远端内容。
					mediaParts = append(mediaParts, gemBridgeImageURLPart(uri))
				} else {
					logger.Warn("gemini bridge: skipping unsupported fileData part", "mime_type", mime)
				}
			}
		}

		var texts, thoughts []string
		for _, s := range segs {
			// 无 functionCall 且归一化为 user 的 thought 按普通文本处理。
			if s.thought && (len(fcCalls) > 0 || role == "assistant") {
				thoughts = append(thoughts, s.text)
			} else {
				texts = append(texts, s.text)
			}
		}
		textContent := strings.Join(texts, "")

		// model 纯 thought content 暂存到 pendingThoughts，待下一条 assistant 消息并入 reasoning_content。
		if role == "assistant" && len(thoughts) > 0 && len(texts) == 0 && len(mediaParts) == 0 && len(fcCalls) == 0 && len(frItems) == 0 {
			pendingThoughts = append(pendingThoughts, thoughts...)
			continue
		}
		mergedReasoning := func() string {
			if len(pendingThoughts) == 0 && len(thoughts) == 0 {
				return ""
			}
			all := make([]string, 0, len(pendingThoughts)+len(thoughts))
			all = append(all, pendingThoughts...)
			all = append(all, thoughts...)
			return strings.Join(all, "\n")
		}

		// tool 片段在前；其余片段在后，避免同一 content 内把文本放到 tool 消息之前。
		for _, fr := range frItems {
			appendFrag(map[string]any{"role": "tool", "tool_call_id": fr.id, "content": fr.content}, fr.name, true)
		}
		if len(fcCalls) > 0 {
			m := map[string]any{
				"role":       "assistant",
				"content":    textContent,
				"tool_calls": fcCalls,
			}
			if reasoning := mergedReasoning(); reasoning != "" {
				m["reasoning_content"] = reasoning
			}
			pendingThoughts = nil
			appendFrag(m, "", false)
			if len(mediaParts) > 0 {
				// 文本已并入上面的 assistant，媒体单独成消息且不重复文本。
				extraRole := role
				if len(frItems) > 0 {
					extraRole = "user"
				}
				appendFrag(map[string]any{"role": extraRole, "content": gemBridgePartsContent("", mediaParts)}, "", false)
			}
		} else if len(texts) > 0 || len(mediaParts) > 0 {
			msgRole := role
			if len(frItems) > 0 {
				// functionResponse 混入的普通文本固定作为随后的 user 消息，不转成 assistant 文本。
				msgRole = "user"
			}
			m := map[string]any{"role": msgRole, "content": gemBridgePartsContent(textContent, mediaParts)}
			if msgRole == "assistant" {
				if reasoning := mergedReasoning(); reasoning != "" {
					m["reasoning_content"] = reasoning
				}
				pendingThoughts = nil
			}
			appendFrag(m, "", false)
		} else {
			logger.Debug("gemini bridge: skipping content with no convertible parts", "role", role)
		}
	}

	// 直到遍历结束都没有后续 assistant 消费暂存 thought 时，单独输出一条带 reasoning_content 的 assistant 消息。
	if len(pendingThoughts) > 0 {
		appendFrag(map[string]any{
			"role":              "assistant",
			"content":           "",
			"reasoning_content": strings.Join(pendingThoughts, "\n"),
		}, "", false)
	}

	gemBridgeResolveToolFrags(frags)
	placed := gemBridgePlaceToolFrags(frags)

	msgs := make([]map[string]any, 0, len(placed)+1)
	if systemText != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": systemText})
	}
	nonSystem := 0
	for _, f := range placed {
		msgs = append(msgs, f.msg)
		if f.msg["role"] != "system" {
			nonSystem++
		}
	}
	if nonSystem == 0 {
		return nil, errors.New("contents must not be empty")
	}
	gemBridgeWarnUnpairedCalls(msgs)

	out := map[string]any{
		"model":    modelName,
		"messages": msgs,
	}
	if tools := gemBridgeTools(req["tools"]); len(tools) > 0 {
		out["tools"] = tools
		out["tool_choice"] = gemBridgeToolChoice(req["toolConfig"])
	}
	gemBridgeApplyGenerationConfig(gen, out)
	return out, nil
}

// gemBridgeSystemText 提取 systemInstruction.parts 中所有非空 text，用两个换行拼接。
func gemBridgeSystemText(v any) string {
	sm, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	parts, _ := sm["parts"].([]any)
	texts := make([]string, 0, len(parts))
	for _, pv := range parts {
		p, ok := pv.(map[string]any)
		if !ok {
			continue
		}
		if t, ok := p["text"].(string); ok && t != "" {
			texts = append(texts, t)
		}
	}
	return strings.Join(texts, "\n\n")
}

// gemBridgeArgsString 把 functionCall.args 序列化为 JSON 字符串。
func gemBridgeArgsString(args any) (string, error) {
	if args == nil {
		return "{}", nil
	}
	v := args
	if _, ok := args.(map[string]any); !ok {
		v = map[string]any{"value": args}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("marshal functionCall args: %w", err)
	}
	return string(b), nil
}

// gemBridgeResponseContent 提取 functionResponse.response 的文本内容，未匹配字符串时序列化原值。
func gemBridgeResponseContent(resp any) string {
	switch r := resp.(type) {
	case map[string]any:
		if s, ok := r["output"].(string); ok {
			return s
		}
		if s, ok := r["content"].(string); ok {
			return s
		}
		if len(r) == 0 {
			return "{}"
		}
		b, err := json.Marshal(r)
		if err != nil {
			return "{}"
		}
		return string(b)
	case string:
		return r
	case nil:
		return "{}"
	default:
		b, err := json.Marshal(r)
		if err != nil {
			return "{}"
		}
		return string(b)
	}
}

// gemBridgePartsContent 组装普通消息 content：无图片用字符串，有图片用 part 数组。
func gemBridgePartsContent(text string, media []map[string]any) any {
	if len(media) == 0 {
		return text
	}
	out := make([]map[string]any, 0, len(media)+1)
	if text != "" {
		out = append(out, map[string]any{"type": "text", "text": text})
	}
	out = append(out, media...)
	return out
}

func gemBridgeImageURLPart(url string) map[string]any {
	return map[string]any{
		"type":      "image_url",
		"image_url": map[string]any{"url": url},
	}
}

// gemBridgeResolveToolFrags 解析每个 functionResponse 对应的 tool_call.id：
//   - 显式 id 非空：归属到包含该 id 的前序 assistant；若不在任何前序 tool_calls 中（或已被前序响应占用），按孤儿处理；
//   - id 为空：从最近的前序带 tool_calls 的 assistant 起按同名未消费项继续向更早 assistant 查找，命中则填入真实 id 并标记已消费；
//   - 真孤儿不生成 role:"tool" 消息，改写为普通 user 文本片段保留信息，避免 OpenAI 报 400。
func gemBridgeResolveToolFrags(frags []bridgeFrag) {
	// 先占位显式 id，防止空 id 响应抢走后续显式响应要引用的 call id。
	reserved := map[string]bool{}
	for _, f := range frags {
		if !f.isTool {
			continue
		}
		if id, _ := f.msg["tool_call_id"].(string); id != "" {
			reserved[id] = true
		}
	}

	toUserText := func(f *bridgeFrag) {
		content, _ := f.msg["content"].(string)
		f.msg = map[string]any{
			"role":    "user",
			"content": fmt.Sprintf("[tool response from %s]: %s", f.toolName, content),
		}
		f.isTool = false
		f.toolName = ""
	}

	consumed := map[string]bool{}
	for i := range frags {
		f := &frags[i]
		if !f.isTool {
			continue
		}
		if id, _ := f.msg["tool_call_id"].(string); id != "" {
			if consumed[id] || !gemBridgePrecedingAssistantsHaveCall(frags, i, id) {
				logger.Debug("gemini bridge: converting orphan functionResponse to user text", "tool_call_id", id, "tool_name", f.toolName)
				toUserText(f)
				continue
			}
			consumed[id] = true
			continue
		}

		found := ""
		for j := i - 1; j >= 0 && found == ""; j-- {
			if frags[j].isTool {
				continue
			}
			calls := gemBridgeToolCallsOf(frags[j].msg)
			if len(calls) == 0 {
				continue
			}
			for _, c := range calls {
				cid, _ := c["id"].(string)
				if cid == "" || consumed[cid] || reserved[cid] {
					continue
				}
				fn, _ := c["function"].(map[string]any)
				name, _ := fn["name"].(string)
				if name == f.toolName {
					found = cid
					break
				}
			}
		}
		if found == "" {
			logger.Debug("gemini bridge: converting unmatched functionResponse to user text", "tool_name", f.toolName)
			toUserText(f)
			continue
		}
		f.msg["tool_call_id"] = found
		consumed[found] = true
	}
}

// gemBridgePrecedingAssistantsHaveCall 判断下标 i 之前是否有 assistant 的 tool_calls 包含指定 id。
func gemBridgePrecedingAssistantsHaveCall(frags []bridgeFrag, i int, id string) bool {
	for j := i - 1; j >= 0; j-- {
		if frags[j].isTool {
			continue
		}
		for _, c := range gemBridgeToolCallsOf(frags[j].msg) {
			if cid, _ := c["id"].(string); cid == id {
				return true
			}
		}
	}
	return false
}

// gemBridgePlaceToolFrags 把 tool 片段稳定归位到包含其 tool_call_id 的 assistant 正后方已有 tool 块末尾。
func gemBridgePlaceToolFrags(frags []bridgeFrag) []bridgeFrag {
	ownersOfCall := map[string][]int{}
	for _, f := range frags {
		if f.isTool {
			continue
		}
		for _, c := range gemBridgeToolCallsOf(f.msg) {
			if id, _ := c["id"].(string); id != "" {
				ownersOfCall[id] = append(ownersOfCall[id], f.origSeq)
			}
		}
	}
	placed := make([]bridgeFrag, 0, len(frags))

	ownerFor := func(f bridgeFrag) (int, bool) {
		id, _ := f.msg["tool_call_id"].(string)
		best := -1
		for _, o := range ownersOfCall[id] {
			if o < f.origSeq && o > best {
				best = o
			}
		}
		return best, best >= 0
	}

	for i := 0; i < len(frags); {
		if !frags[i].isTool {
			placed = append(placed, frags[i])
			i++
			continue
		}
		j := i
		for j < len(frags) && frags[j].isTool {
			j++
		}
		// 相邻 tool 片段按归属 assistant 切分子组，各自紧跟包含该 id 的所属 assistant。
		for k := i; k < j; {
			ownerOrig, ok := ownerFor(frags[k])
			e := k + 1
			for e < j {
				nextOrig, nextOK := ownerFor(frags[e])
				if nextOK != ok || (ok && nextOrig != ownerOrig) {
					break
				}
				e++
			}
			group := frags[k:e]
			ai := -1
			if ok {
				for idx := len(placed) - 1; idx >= 0; idx-- {
					if !placed[idx].isTool && placed[idx].origSeq == ownerOrig {
						ai = idx
						break
					}
				}
			}
			if ai < 0 {
				// 前置解析已保证 tool 片段必有前序归属 assistant；兜底转 user 文本避免产生非法 tool 块。
				for _, g := range group {
					content, _ := g.msg["content"].(string)
					placed = append(placed, bridgeFrag{
						msg:     map[string]any{"role": "user", "content": fmt.Sprintf("[tool response from %s]: %s", g.toolName, content)},
						origSeq: g.origSeq,
					})
				}
				k = e
				continue
			}
			pos := ai + 1
			for pos < len(placed) && placed[pos].isTool {
				pos++
			}
			n := len(group)
			placed = append(placed, make([]bridgeFrag, n)...)
			copy(placed[pos+n:], placed[pos:])
			copy(placed[pos:pos+n], group)
			k = e
		}
		i = j
	}
	return placed
}

func gemBridgeToolCallsOf(msg map[string]any) []map[string]any {
	calls, _ := msg["tool_calls"].([]map[string]any)
	return calls
}

// gemBridgeWarnUnpairedCalls 对没有任何对应 tool 结果的 tool_call.id 记 warn，不伪造工具结果。
func gemBridgeWarnUnpairedCalls(msgs []map[string]any) {
	for i, m := range msgs {
		if m["role"] != "assistant" {
			continue
		}
		calls := gemBridgeToolCallsOf(m)
		if len(calls) == 0 {
			continue
		}
		present := map[string]bool{}
		for j := i + 1; j < len(msgs) && msgs[j]["role"] == "tool"; j++ {
			if id, _ := msgs[j]["tool_call_id"].(string); id != "" {
				present[id] = true
			}
		}
		for _, c := range calls {
			id, _ := c["id"].(string)
			if id != "" && !present[id] {
				logger.Warn("gemini bridge: tool_call has no matching tool result message", "tool_call_id", id)
			}
		}
	}
}

// gemSchemaInt64Keys 是 Gemini Schema 中 protojson 编码为十进制字符串的 int64 约束字段。
var gemSchemaInt64Keys = map[string]bool{
	"maxItems": true, "minItems": true,
	"maxProperties": true, "minProperties": true,
	"maxLength": true, "minLength": true,
}

// gemBridgeNormalizeSchemaInts 原地修正 protojson 把 int64 编成字符串的值（如 "maxItems":"12"），
// 避免桥接到 OpenAI / vLLM 上游时因 JSON Schema 元校验失败被拒；仅处理字段名匹配项，不动 enum 等字符串值。
func gemBridgeNormalizeSchemaInts(v any) {
	switch node := v.(type) {
	case map[string]any:
		for k, val := range node {
			if gemSchemaInt64Keys[k] {
				if s, ok := val.(string); ok {
					if n, err := strconv.ParseInt(s, 10, 64); err == nil {
						node[k] = n
					}
				}
				continue
			}
			gemBridgeNormalizeSchemaInts(val)
		}
	case []any:
		for _, item := range node {
			gemBridgeNormalizeSchemaInts(item)
		}
	}
}

// gemBridgeTools 只转换 functionDeclarations；parametersJsonSchema 原样保留，parameters 仅归一化 int64 字符串约束。
func gemBridgeTools(v any) []map[string]any {
	arr, _ := v.([]any)
	tools := make([]map[string]any, 0)
	for _, item := range arr {
		tm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		decls, ok := tm["functionDeclarations"].([]any)
		if !ok {
			if len(tm) > 0 {
				logger.Debug("gemini bridge: ignoring non-functionDeclarations builtin tool entry")
			}
			continue
		}
		for _, dv := range decls {
			d, ok := dv.(map[string]any)
			if !ok {
				continue
			}
			name, _ := d["name"].(string)
			fn := map[string]any{"name": name}
			if desc, ok := d["description"].(string); ok && desc != "" {
				fn["description"] = desc
			}
			params := map[string]any{"type": "object", "properties": map[string]any{}}
			if p, ok := gemBridgeFirstMap(d, "parametersJsonSchema", "parameters_json_schema"); ok {
				params = p
			} else if p, ok := gemBridgeFirstMap(d, "parameters"); ok {
				gemBridgeNormalizeSchemaInts(p)
				params = p
			}
			fn["parameters"] = params
			tools = append(tools, map[string]any{"type": "function", "function": fn})
		}
	}
	return tools
}

func gemBridgeToolChoice(v any) any {
	cfg, _ := v.(map[string]any)
	fc, _ := cfg["functionCallingConfig"].(map[string]any)
	mode, _ := fc["mode"].(string)
	switch mode {
	case "NONE":
		return "none"
	case "ANY":
		names := gemBridgeStringList(fc["allowedFunctionNames"])
		if len(names) == 1 {
			return map[string]any{"type": "function", "function": map[string]any{"name": names[0]}}
		}
		return "required"
	default:
		return "auto"
	}
}

func gemBridgeApplyGenerationConfig(gen map[string]any, out map[string]any) {
	if gen == nil {
		return
	}
	if n, ok := gemBridgeNumber(gemBridgeFirst(gen, "maxOutputTokens", "max_output_tokens")); ok && n > 0 {
		out["max_tokens"] = int(n)
	}
	gemBridgeCopyNumber(gen, out, "temperature", "temperature")
	gemBridgeCopyNumber(gen, out, "top_p", "topP", "top_p")
	gemBridgeCopyNumber(gen, out, "presence_penalty", "presencePenalty", "presence_penalty")
	gemBridgeCopyNumber(gen, out, "frequency_penalty", "frequencyPenalty", "frequency_penalty")
	gemBridgeCopyNumber(gen, out, "seed", "seed")

	if stop, exists := gen["stopSequences"]; exists && stop != nil {
		if arr, ok := stop.([]any); !ok || len(arr) > 0 {
			out["stop"] = stop
		}
	}

	mime, _ := gemBridgeFirst(gen, "responseMimeType", "response_mime_type").(string)
	if mime == "application/json" {
		if schema := gemBridgeFirst(gen, "responseJsonSchema", "responseSchema", "response_schema"); schema != nil {
			out["response_format"] = map[string]any{
				"type": "json_schema",
				"json_schema": map[string]any{
					"name":   "response",
					"schema": schema,
				},
			}
		} else {
			out["response_format"] = map[string]any{"type": "json_object"}
		}
	}

	if tc, ok := gen["thinkingConfig"].(map[string]any); ok {
		if level, _ := tc["thinkingLevel"].(string); level != "" {
			level = strings.ToLower(strings.TrimSpace(level))
			switch level {
			case "minimal", "low", "medium", "high":
				out["reasoning_effort"] = level
			}
		}
	}
}

func gemBridgeCopyNumber(gen map[string]any, out map[string]any, dst string, keys ...string) {
	if n, ok := gemBridgeNumber(gemBridgeFirst(gen, keys...)); ok {
		out[dst] = n
	}
}

func gemBridgeMIME(m map[string]any) string {
	s, _ := gemBridgeFirst(m, "mimeType", "mime_type").(string)
	return s
}

func gemBridgeString(v any) string {
	s, _ := v.(string)
	return s
}

func gemBridgeStringList(v any) []string {
	switch arr := v.(type) {
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return arr
	default:
		return nil
	}
}

func gemBridgeNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func gemBridgeFirst(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func gemBridgeFirstMap(m map[string]any, keys ...string) (map[string]any, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if vm, ok := v.(map[string]any); ok {
				return vm, true
			}
		}
	}
	return nil, false
}

// geminiAsInt 把 OpenAI JSON 数值字段转换为 int，兼容常见整数与浮点表示。
func geminiAsInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case int32:
		return int(n)
	case float64:
		return int(n)
	case float32:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
		if f, err := n.Float64(); err == nil {
			return int(f)
		}
	}
	return 0
}

// geminiUsageFromOpenAIUsage 把 OpenAI usage 折算为 Gemini usageMetadata。
// candidatesTokenCount 不包含 thought token；reasoning 超过 completion 时回退到 completion 并清零 reasoning。
func geminiUsageFromOpenAIUsage(u map[string]any) map[string]any {
	if u == nil {
		return nil
	}
	prompt := geminiAsInt(u["prompt_tokens"])
	completion := geminiAsInt(u["completion_tokens"])
	reasoning := 0
	if details, ok := u["completion_tokens_details"].(map[string]any); ok {
		if r := geminiAsInt(details["reasoning_tokens"]); r > 0 {
			reasoning = r
		}
	}
	candidates := completion - reasoning
	if candidates < 0 {
		candidates = completion
		reasoning = 0
	}
	total := prompt + completion
	if v, ok := u["total_tokens"]; ok && v != nil {
		total = geminiAsInt(v)
	}
	out := map[string]any{
		"promptTokenCount":     prompt,
		"candidatesTokenCount": candidates,
		"totalTokenCount":      total,
	}
	if reasoning > 0 {
		out["thoughtsTokenCount"] = reasoning
	}
	if details, ok := u["prompt_tokens_details"].(map[string]any); ok {
		if cached := geminiAsInt(details["cached_tokens"]); cached > 0 {
			out["cachedContentTokenCount"] = cached
		}
	}
	return out
}

// geminiFinishReasonOpenAIToNative 把 OpenAI finish_reason 映射为 Gemini finishReason。
func geminiFinishReasonOpenAIToNative(fr string) string {
	switch strings.TrimSpace(fr) {
	case "length":
		return "MAX_TOKENS"
	case "content_filter":
		return "SAFETY"
	default:
		return "STOP"
	}
}

// geminiOpenAIContentText 提取 OpenAI content（字符串或 text part 数组）中的文本并拼接。
func geminiOpenAIContentText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				if s, ok := m["text"].(string); ok {
					b.WriteString(s)
				}
			}
		}
		return b.String()
	default:
		return ""
	}
}

// geminiArgsObject 把 function.arguments JSON 字符串解析为 JSON object；空、非法或非 object 时回退为空 map。
func geminiArgsObject(raw string) (map[string]any, bool) {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}, false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		return map[string]any{}, false
	}
	return m, true
}

// openAIToGeminiResponse 把 OpenAI 非流式 chat 响应转换为 Gemini generateContent 响应。
func openAIToGeminiResponse(body []byte) ([]byte, error) {
	var resp struct {
		ID      string `json:"id"`
		Choices []struct {
			Message struct {
				Content          any    `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("invalid upstream response JSON: %w", err)
	}
	if len(resp.Choices) == 0 {
		return nil, errors.New("upstream response has no choices")
	}

	choice := resp.Choices[0]
	msg := choice.Message
	parts := make([]map[string]any, 0, 2+len(msg.ToolCalls))
	if msg.ReasoningContent != "" {
		parts = append(parts, map[string]any{"text": msg.ReasoningContent, "thought": true})
	}
	if text := geminiOpenAIContentText(msg.Content); text != "" {
		parts = append(parts, map[string]any{"text": text})
	}
	for _, tc := range msg.ToolCalls {
		args, _ := geminiArgsObject(tc.Function.Arguments)
		fc := map[string]any{
			"name": tc.Function.Name,
			"args": args,
		}
		if tc.ID != "" {
			fc["id"] = tc.ID
		}
		parts = append(parts, map[string]any{"functionCall": fc})
	}
	if len(parts) == 0 {
		parts = append(parts, map[string]any{"text": ""})
	}

	candidate := map[string]any{
		"index":        0,
		"content":      map[string]any{"role": "model", "parts": parts},
		"finishReason": geminiFinishReasonOpenAIToNative(choice.FinishReason),
	}
	out := map[string]any{
		"candidates": []map[string]any{candidate},
	}
	if resp.Usage != nil {
		out["usageMetadata"] = geminiUsageFromOpenAIUsage(resp.Usage)
	}
	if resp.ID != "" {
		out["responseId"] = resp.ID
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("marshal Gemini response: %w", err)
	}
	return b, nil
}
