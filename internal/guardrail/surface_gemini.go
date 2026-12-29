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

// 本文件实现 gemini.generate 入口的非流式 Surface：请求侧扫描 systemInstruction、
// contents 中的普通文本 part、functionCall.args 与 functionResponse.response；
// 响应侧扫描 candidates[*].content.parts 中的对应部分。
//
// thought == true 的思考 part 不扫描也不改写；回写只触碰对应文本或 args/response
// 字段，绝不改动 part 上的 thoughtSignature、functionCall.name/id 等字段。
// 结构化对象（args 或整体 response map）在 ApplyMask 中先全量预校验为 JSON 对象，
// 再解析回 map[string]any 写回，避免把字符串形态的 JSON 发给上游。
// 两条回写通道（ApplyMask / ApplyMessages）原地改写 body 且互斥。

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// routeGeminiGenerate 是 Gemini 生成入口的路由标识。
const routeGeminiGenerate = "gemini.generate"

// gemUnitKind 区分一个文本 unit 的回写值形态。
type gemUnitKind int

const (
	// gemUnitString 表示 owner[key] 是字符串（text / response.output / response.content）。
	gemUnitString gemUnitKind = iota
	// gemUnitJSONMap 表示 owner[key] 是 map（functionCall.args 或 response 整体），unit.text 为其 JSON。
	gemUnitJSONMap
)

// geminiUnit 是一个扫描到的文本片段，持有回写所需的容器引用。
type geminiUnit struct {
	path  string
	role  string
	text  string
	kind  gemUnitKind
	owner map[string]any
	key   string
}

// geminiMessageRow 是 Messages() 的一行及其覆盖的 unit 下标。
type geminiMessageRow struct {
	msg         Message
	unitIndices []int
}

// geminiSurface 是一次 Gemini 请求或响应的可扫描视图。
type geminiSurface struct {
	body         map[string]any
	wroteChannel MaskedView
	isRequest    bool
	units        []geminiUnit
	rows         []geminiMessageRow
}

var _ Surface = (*geminiSurface)(nil)

// NewGeminiRequestSurface 构造请求侧 Surface。body 为 nil 时返回空 Surface。
func NewGeminiRequestSurface(body map[string]any) Surface {
	s := &geminiSurface{body: body, isRequest: true}
	s.rescan()
	return s
}

// NewGeminiResponseSurface 构造响应侧 Surface。body 为 nil 时返回空 Surface。
func NewGeminiResponseSurface(body map[string]any) Surface {
	s := &geminiSurface{body: body}
	s.rescan()
	return s
}

// Route 见 Surface。
func (*geminiSurface) Route() string { return routeGeminiGenerate }

// Units 见 Surface。返回副本：调用方修改结果不影响 Surface 内部状态。
func (s *geminiSurface) Units() []TextUnit {
	out := make([]TextUnit, len(s.units))
	for i, u := range s.units {
		out[i] = TextUnit{Path: u.path, Text: u.text, Role: u.role, Kind: u.unitKind()}
	}
	return out
}

// Messages 见 Surface。返回副本。
func (s *geminiSurface) Messages() []Message {
	if len(s.rows) == 0 {
		return nil
	}
	out := make([]Message, len(s.rows))
	for i, r := range s.rows {
		out[i] = r.msg
	}
	return out
}

// Bytes 见 Surface：把（可能已回写的）body 重新序列化。
func (s *geminiSurface) Bytes() ([]byte, error) { return json.Marshal(s.body) }

// ApplyMask 见 Surface：按 Units 顺序原地写回文本，先全量预校验再写入。
func (s *geminiSurface) ApplyMask(masked []string) error {
	if s.wroteChannel == MaskedMessages {
		return fmt.Errorf("%w: gemini surface already wrote the messages channel", ErrInvalidConfig)
	}
	if len(masked) != len(s.units) {
		return fmt.Errorf("%w: gemini surface has %d text units, got %d masked texts",
			ErrInvalidConfig, len(s.units), len(masked))
	}
	for i, u := range s.units {
		if err := u.checkWritable(); err != nil {
			return err
		}
		if err := u.checkRewrite(masked[i]); err != nil {
			return err
		}
	}
	for i, u := range s.units {
		if err := u.writeText(masked[i]); err != nil {
			return err
		}
	}
	s.wroteChannel = MaskedUnits
	s.rescan()
	return nil
}

// ApplyMessages 见 Surface：按 Messages 顺序原地写回 role 结构化行。
// 内容变化的普通文本行把新内容写入该行首个文本 unit，其余文本 unit 置空；
// functionResponse 行一行只含一个 unit，独立回写不清空其它工具结果。
func (s *geminiSurface) ApplyMessages(rows []Message) error {
	if s.wroteChannel == MaskedUnits {
		return fmt.Errorf("%w: gemini surface already wrote the units channel", ErrInvalidConfig)
	}
	if len(rows) != len(s.rows) {
		return fmt.Errorf("%w: gemini surface has %d messages, got %d masked rows",
			ErrInvalidConfig, len(s.rows), len(rows))
	}
	for i, row := range rows {
		if row.Role != s.rows[i].msg.Role {
			return fmt.Errorf("%w: masked row %d has role %q, want %q",
				ErrInvalidConfig, i, row.Role, s.rows[i].msg.Role)
		}
	}
	for i, row := range rows {
		if row.Content == s.rows[i].msg.Content {
			continue
		}
		indices := s.rows[i].unitIndices
		if len(indices) == 0 {
			return fmt.Errorf("%w: gemini surface lost content units before write-back", ErrInvalidConfig)
		}
		for _, idx := range indices {
			if idx < 0 || idx >= len(s.units) || s.units[idx].owner == nil || s.units[idx].kind != gemUnitString {
				return fmt.Errorf("%w: gemini surface lost writable text unit before write-back", ErrInvalidConfig)
			}
		}
	}
	for i, row := range rows {
		if row.Content == s.rows[i].msg.Content {
			continue
		}
		indices := s.rows[i].unitIndices
		first := s.units[indices[0]]
		first.owner[first.key] = row.Content
		for _, idx := range indices[1:] {
			u := s.units[idx]
			u.owner[u.key] = ""
		}
	}
	s.wroteChannel = MaskedMessages
	s.rescan()
	return nil
}

// unitKind 返回对外的单元种类；JSON 对象文本按工具参数单元处理（不进结构化文本行）。
func (u geminiUnit) unitKind() UnitKind {
	if u.kind == gemUnitJSONMap {
		return UnitKindToolArguments
	}
	return UnitKindText
}

// checkWritable 确认该 unit 的写入点仍然存在且类型未变。
func (u geminiUnit) checkWritable() error {
	if u.owner == nil {
		return fmt.Errorf("%w: gemini surface lost owner of %q before write-back", ErrInvalidConfig, u.path)
	}
	v, exists := u.owner[u.key]
	if !exists {
		return fmt.Errorf("%w: gemini surface lost %q before write-back", ErrInvalidConfig, u.path)
	}
	if u.kind == gemUnitJSONMap {
		if _, ok := v.(map[string]any); !ok {
			return fmt.Errorf("%w: gemini surface %q is not an object", ErrInvalidConfig, u.path)
		}
	} else if _, ok := v.(string); !ok {
		return fmt.Errorf("%w: gemini surface %q is no longer a string", ErrInvalidConfig, u.path)
	}
	return nil
}

// checkRewrite 预检一段脱敏文本能否写回（JSON 对象形态必须是合法 JSON object）。
func (u geminiUnit) checkRewrite(text string) error {
	if u.kind != gemUnitJSONMap {
		return nil
	}
	_, err := u.decodeObject(text)
	return err
}

// decodeObject 把脱敏后的 JSON 文本解析为 JSON 对象；非对象或 null 一律拒绝。
func (u geminiUnit) decodeObject(text string) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil || m == nil {
		return nil, fmt.Errorf("%w: gemini surface field %q must be a JSON object after rewrite", ErrInvalidConfig, u.path)
	}
	return m, nil
}

// writeText 把一段脱敏文本写回它所属的位置。
func (u geminiUnit) writeText(text string) error {
	if u.kind != gemUnitJSONMap {
		u.owner[u.key] = text
		return nil
	}
	obj, err := u.decodeObject(text)
	if err != nil {
		return err
	}
	u.owner[u.key] = obj
	return nil
}

// rescan 从 body 重新派生 Units 与 Messages 两条视图。
func (s *geminiSurface) rescan() {
	s.units, s.rows = nil, nil
	if s.body == nil {
		return
	}
	if s.isRequest {
		if sys, ok := s.body["systemInstruction"].(map[string]any); ok && sys != nil {
			if parts, ok := sys["parts"].([]any); ok {
				textIdx, _ := s.scanParts(parts, "system", "systemInstruction")
				s.addRow("system", textIdx, "")
			}
		}
		if contents, ok := s.body["contents"].([]any); ok {
			for i, raw := range contents {
				m, ok := raw.(map[string]any)
				if !ok || m == nil {
					continue
				}
				role := "user"
				if r, ok := m["role"].(string); ok && r == "model" {
					role = "assistant"
				}
				parts, ok := m["parts"].([]any)
				if !ok {
					continue
				}
				textIdx, frIdx := s.scanParts(parts, role, fmt.Sprintf("contents.%d", i))
				s.addRow(role, textIdx, "")
				for _, idx := range frIdx {
					s.addRow(role, []int{idx}, "")
				}
			}
		}
		return
	}
	if candidates, ok := s.body["candidates"].([]any); ok {
		for i, raw := range candidates {
			cand, ok := raw.(map[string]any)
			if !ok || cand == nil {
				continue
			}
			content, ok := cand["content"].(map[string]any)
			if !ok || content == nil {
				continue
			}
			parts, ok := content["parts"].([]any)
			if !ok {
				continue
			}
			textIdx, frIdx := s.scanParts(parts, "assistant", fmt.Sprintf("candidates.%d.content", i))
			s.addRow("assistant", textIdx, "")
			for _, idx := range frIdx {
				s.addRow("assistant", []int{idx}, "")
			}
		}
	}
}

// addUnit 追加一个 unit 并返回它的下标。
func (s *geminiSurface) addUnit(u geminiUnit) int {
	s.units = append(s.units, u)
	return len(s.units) - 1
}

// addRow 按给定 unit 下标追加一条结构化行；没有 unit 时不生成空行。
func (s *geminiSurface) addRow(role string, indices []int, toolCallID string) {
	if len(indices) == 0 {
		return
	}
	texts := make([]string, len(indices))
	for i, idx := range indices {
		texts[i] = s.units[idx].text
	}
	s.rows = append(s.rows, geminiMessageRow{
		msg:         Message{Role: role, Content: joinTexts(texts), ToolCallID: toolCallID},
		unitIndices: append([]int(nil), indices...),
	})
}

// scanParts 扫描一个 parts 数组，返回（普通文本 unit 下标，functionResponse 字符串 unit 下标）。
// functionCall.args 与整体 JSON 形式的 functionResponse.response 只进 Units，不进结构化行下标。
// functionResponse 的 unit role 取所属 content 的归一化 role，绝不使用 "tool"（避免缺 tool_call_id）。
func (s *geminiSurface) scanParts(parts []any, role, prefix string) (textIdx, frIdx []int) {
	for i, raw := range parts {
		p, ok := raw.(map[string]any)
		if !ok || p == nil {
			continue
		}
		if thought, _ := p["thought"].(bool); thought {
			continue
		}
		pPath := prefix + "." + strconv.Itoa(i)
		if fc, ok := p["functionCall"].(map[string]any); ok {
			if args, ok := fc["args"].(map[string]any); ok {
				if b, err := json.Marshal(args); err == nil {
					s.addUnit(geminiUnit{path: pPath + ".functionCall.args", role: role, text: string(b), kind: gemUnitJSONMap, owner: fc, key: "args"})
				}
			}
			continue
		}
		if fr, ok := p["functionResponse"].(map[string]any); ok {
			if resp, ok := fr["response"].(map[string]any); ok && resp != nil {
				if out, ok := resp["output"].(string); ok {
					idx := s.addUnit(geminiUnit{path: pPath + ".functionResponse.response.output", role: role, text: out, kind: gemUnitString, owner: resp, key: "output"})
					frIdx = append(frIdx, idx)
				} else if ct, ok := resp["content"].(string); ok {
					idx := s.addUnit(geminiUnit{path: pPath + ".functionResponse.response.content", role: role, text: ct, kind: gemUnitString, owner: resp, key: "content"})
					frIdx = append(frIdx, idx)
				} else if b, err := json.Marshal(resp); err == nil {
					s.addUnit(geminiUnit{path: pPath + ".functionResponse.response", role: role, text: string(b), kind: gemUnitJSONMap, owner: fr, key: "response"})
				}
			}
			continue
		}
		if txt, ok := p["text"].(string); ok && txt != "" {
			idx := s.addUnit(geminiUnit{path: pPath + ".text", role: role, text: txt, kind: gemUnitString, owner: p, key: "text"})
			textIdx = append(textIdx, idx)
		}
	}
	return textIdx, frIdx
}
