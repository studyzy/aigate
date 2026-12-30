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

// Package customusage 从上游响应中提取自定义计价的用量字段。
//
// 支持 JSON 响应（有界缓冲，流结束后一次性解析）与 SSE 响应（按行解析事件，逐事件提取），
// 按点号分隔的字段路径读取非负整数 JSON number，并按 last/sum 聚合。
// 提取失败一律视为未命中，不阻断也不改动响应透传。
package customusage

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
)

const (
	// JSONBufferCap 是 JSON 响应提取缓冲的上限（8 MiB），超出后放弃提取。
	JSONBufferCap = 8 << 20
	// SSEEventCap 是单个 SSE 事件数据的缓冲上限（1 MiB），超出后跳过该事件。
	SSEEventCap = 1 << 20
)

const (
	// maxSSELine 是单行（含 "data: " 前缀与 CR/LF）的缓冲上限，用于约束超长行占用的内存。
	maxSSELine = SSEEventCap + 8
	// maxInt64Float 是 int64 上界对应的 float64 值（2^63），浮点转换时用于排除溢出。
	maxInt64Float = 9223372036854775808.0
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

type parseMode uint8

const (
	modeNone parseMode = iota
	modeJSON
	modeSSE
)

// Parser 从响应分片中提取字段值并按聚合方式累计结果。
// Feed 与 Finish 由同一个读取响应的流程顺序调用，无需并发保护。
type Parser struct {
	mode parseMode
	path []string
	sum  bool

	jsonBuf      []byte
	jsonOverflow bool
	finished     bool

	quantity int64
	found    bool

	sseLine          []byte
	sseDiscardLine   bool
	sseEventData     []byte
	sseEventOverflow bool
	sseFirstLine     bool
}

// ValidatePath 校验字段路径：非空，点号分段且每个分段非空。
func ValidatePath(path string) error {
	if path == "" {
		return errors.New("usage field path must not be empty")
	}
	for _, segment := range strings.Split(path, ".") {
		if segment == "" {
			return errors.New("usage field path must not contain empty segment")
		}
	}
	return nil
}

// NewParser 按 Content-Type 判定解析模式（text/event-stream 为 SSE，application/json 与 +json 后缀为 JSON，
// 其它为空操作），aggregate 仅 "sum" 采用逐次饱和相加，其余按 last 取最后一次命中值。
func NewParser(contentType, path, aggregate string) *Parser {
	p := &Parser{
		sum:          aggregate == "sum",
		sseFirstLine: true,
	}
	if ValidatePath(path) == nil {
		p.path = strings.Split(path, ".")
	}
	switch classifyContentType(contentType) {
	case modeJSON:
		p.mode = modeJSON
	case modeSSE:
		p.mode = modeSSE
	}
	return p
}

func classifyContentType(contentType string) parseMode {
	mediaType := contentType
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = mediaType[:i]
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	switch {
	case mediaType == "text/event-stream":
		return modeSSE
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		return modeJSON
	default:
		return modeNone
	}
}

// Feed 投递响应体的下一段分片。
func (p *Parser) Feed(chunk []byte) {
	if p.finished || len(chunk) == 0 {
		return
	}
	switch p.mode {
	case modeJSON:
		p.feedJSON(chunk)
	case modeSSE:
		p.feedSSE(chunk)
	}
}

func (p *Parser) feedJSON(chunk []byte) {
	if p.jsonOverflow {
		return
	}
	if len(p.jsonBuf)+len(chunk) > JSONBufferCap {
		p.jsonBuf = nil
		p.jsonOverflow = true
		return
	}
	p.jsonBuf = append(p.jsonBuf, chunk...)
}

// Finish 结束提取并返回数量与是否命中过字段。
func (p *Parser) Finish() (int64, bool) {
	if p.finished {
		return p.quantity, p.found
	}
	p.finished = true
	switch p.mode {
	case modeJSON:
		p.finishJSON()
	case modeSSE:
		p.finishSSE()
	}
	return p.quantity, p.found
}

func (p *Parser) finishJSON() {
	if p.jsonOverflow || len(p.path) == 0 {
		return
	}
	root, ok := decodeJSON(p.jsonBuf)
	if !ok {
		return
	}
	p.extract(root)
}

func (p *Parser) feedSSE(chunk []byte) {
	for len(chunk) > 0 {
		nl := bytes.IndexByte(chunk, '\n')
		if nl < 0 {
			if !p.sseDiscardLine {
				if len(p.sseLine)+len(chunk) > maxSSELine {
					p.sseLine = nil
					p.sseDiscardLine = true
					p.sseEventOverflow = true
					p.sseEventData = p.sseEventData[:0]
				} else {
					p.sseLine = append(p.sseLine, chunk...)
				}
			}
			return
		}
		part := chunk[:nl]
		chunk = chunk[nl+1:]
		if p.sseDiscardLine {
			// 超长行的剩余部分被整体丢弃，直到换行符。
			p.sseDiscardLine = false
			continue
		}
		if len(p.sseLine) == 0 {
			p.sseHandleLine(part)
			continue
		}
		if len(p.sseLine)+len(part) > maxSSELine {
			p.sseLine = nil
			p.sseEventOverflow = true
			p.sseEventData = p.sseEventData[:0]
			continue
		}
		p.sseLine = append(p.sseLine, part...)
		p.sseHandleLine(p.sseLine)
		p.sseLine = p.sseLine[:0]
	}
}

func (p *Parser) sseHandleLine(line []byte) {
	if p.sseFirstLine {
		p.sseFirstLine = false
		line = bytes.TrimPrefix(line, utf8BOM)
	}
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	if len(line) == 0 {
		// 空行结束当前事件。
		if !p.sseEventOverflow {
			p.sseDispatch()
		}
		p.sseEventData = p.sseEventData[:0]
		p.sseEventOverflow = false
		return
	}
	if p.sseEventOverflow || line[0] == ':' {
		return
	}
	field := line
	value := line[len(line):]
	if i := bytes.IndexByte(line, ':'); i >= 0 {
		field = line[:i]
		value = line[i+1:]
		if len(value) > 0 && value[0] == ' ' {
			value = value[1:]
		}
	}
	if !bytes.Equal(field, []byte("data")) {
		return
	}
	need := len(value)
	if len(p.sseEventData) > 0 {
		need++
	}
	if len(p.sseEventData)+need > SSEEventCap {
		p.sseEventOverflow = true
		p.sseEventData = p.sseEventData[:0]
		return
	}
	if len(p.sseEventData) > 0 {
		p.sseEventData = append(p.sseEventData, '\n')
	}
	p.sseEventData = append(p.sseEventData, value...)
}

func (p *Parser) finishSSE() {
	if len(p.sseLine) > 0 && !p.sseDiscardLine {
		p.sseHandleLine(p.sseLine)
		p.sseLine = p.sseLine[:0]
	}
	if p.sseEventOverflow {
		p.sseEventData = p.sseEventData[:0]
		p.sseEventOverflow = false
		return
	}
	if len(p.sseEventData) > 0 {
		p.sseDispatch()
		p.sseEventData = p.sseEventData[:0]
	}
}

func (p *Parser) sseDispatch() {
	data := bytes.TrimSpace(p.sseEventData)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return
	}
	root, ok := decodeJSON(data)
	if !ok {
		return
	}
	p.extract(root)
}

func (p *Parser) extract(root any) {
	value, ok := extractPath(root, p.path)
	if !ok {
		return
	}
	p.found = true
	if p.sum {
		p.quantity = saturatingAdd(p.quantity, value)
		return
	}
	p.quantity = value
}

func decodeJSON(data []byte) (any, bool) {
	data = bytes.TrimPrefix(bytes.TrimSpace(data), utf8BOM)
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, false
	}
	// 拒绝合法值之后的尾随内容。
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return root, true
}

func extractPath(root any, path []string) (int64, bool) {
	if len(path) == 0 {
		return 0, false
	}
	node := root
	for _, segment := range path {
		switch current := node.(type) {
		case map[string]any:
			next, ok := current[segment]
			if !ok {
				return 0, false
			}
			node = next
		case []any:
			index, ok := parseArrayIndex(segment)
			if !ok || index >= len(current) {
				return 0, false
			}
			node = current[index]
		default:
			return 0, false
		}
	}
	number, ok := node.(json.Number)
	if !ok {
		return 0, false
	}
	return parseQuantity(number)
}

func parseArrayIndex(segment string) (int, bool) {
	if segment == "" {
		return 0, false
	}
	for i := 0; i < len(segment); i++ {
		if segment[i] < '0' || segment[i] > '9' {
			return 0, false
		}
	}
	index, err := strconv.Atoi(segment)
	if err != nil || index < 0 {
		return 0, false
	}
	return index, true
}

func parseQuantity(number json.Number) (int64, bool) {
	if value, err := strconv.ParseInt(string(number), 10, 64); err == nil {
		if value < 0 {
			return 0, false
		}
		return value, true
	}
	value, err := strconv.ParseFloat(string(number), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	if value < 0 || value != math.Trunc(value) || value >= maxInt64Float {
		return 0, false
	}
	return int64(value), true
}

func saturatingAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
