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

// 本文件实现 Tools API 的流式“有结果”判定器：只消费响应字节流，
// 以增量方式判断顶层 results（搜索）或 content（抓取）是否产生可计费内容。
// 不持有完整响应体，也不引入第三方 JSON 库。

import (
	"mime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// toolsResultKind 表示 Tools API 响应类型。
type toolsResultKind int

const (
	// toolsResultSearch 为搜索响应，可计费条件为顶层 results 为非空数组。
	toolsResultSearch toolsResultKind = iota
	// toolsResultFetch 为抓取响应，可计费条件为顶层 content 字符串含非空白字符。
	toolsResultFetch
)

// toolsParseState 为增量扫描状态机的当前状态。
type toolsParseState int

const (
	toolsStateRoot           toolsParseState = iota // 等待顶层对象起始 '{'
	toolsStateKeyOrEnd                              // 顶层对象内等待下一个键或 '}'
	toolsStateKey                                   // 读取顶层键名字符串
	toolsStateColon                                 // 等待键值分隔 ':'
	toolsStateValue                                 // 读取顶层值起始
	toolsStateSearchArray                           // 已读到顶层 results 的 '['
	toolsStateContent                               // 读取顶层 content 字符串正文
	toolsStateContentEscape                         // 读取 content 字符串转义字符
	toolsStateContentUnicode                        // 读取 content 字符串 \uXXXX 的剩余十六进制位
	toolsStateSkip                                  // 跳过非目标顶层值（含嵌套结构）
	toolsStateAfterValue                            // 顶层值结束，等待 ',' 或 '}'
	toolsStateDone                                  // 顶层对象结束或结构非法，不再解析
)

// toolsBillableParser 是增量 JSON 扫描器，只跟踪顶层对象的目标字段：
// toolsResultSearch 关心 results 是否为非空数组，toolsResultFetch 关心 content 是否为含非空白字符的字符串。
// 扫描逐字节推进、可跨任意分片边界；Billable 一旦为 true 即保持，不会回退。
type toolsBillableParser struct {
	kind     toolsResultKind
	billable bool
	state    toolsParseState

	// 顶层键名流式匹配目标键，避免为长键名分配内存。
	keyMatch    bool
	keyLen      int
	keyEscape   bool
	keyIsTarget bool

	// content 字符串解码状态：\uXXXX 与跨分片的 UTF-8 字节。
	unicodeDigits int
	unicodeVal    rune
	utf8Buf       [utf8.UTFMax]byte
	utf8Len       int

	// 通用值跳过状态。
	skipDepth    int
	skipInString bool
	skipEscape   bool
}

// toolsJSONContentType 判断响应 Content-Type 是否为 JSON（application/json 或 application/*+json 后缀）。
func toolsJSONContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	mediaType = strings.ToLower(mediaType)
	return mediaType == "application/json" ||
		(strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json"))
}

// newToolsBillableParser 按响应类型创建流式判定器。
func newToolsBillableParser(kind toolsResultKind) *toolsBillableParser {
	return &toolsBillableParser{kind: kind, state: toolsStateRoot}
}

// Feed 投递响应体的下一段字节；任意切分边界均可，确认可计费或结构结束后直接忽略后续内容。
func (p *toolsBillableParser) Feed(chunk []byte) {
	for i := 0; i < len(chunk); {
		if p.billable || p.state == toolsStateDone {
			return
		}
		if p.step(chunk[i]) {
			i++
		}
	}
}

// Billable 返回响应是否已确认产生可计费结果。
func (p *toolsBillableParser) Billable() bool {
	return p.billable
}

// targetKey 返回当前响应类型关注的顶层字段名。
func (p *toolsBillableParser) targetKey() string {
	if p.kind == toolsResultFetch {
		return "content"
	}
	return "results"
}

// step 消费一个字节；返回 false 表示该字节需交由新状态重新处理。
func (p *toolsBillableParser) step(b byte) bool {
	switch p.state {
	case toolsStateRoot:
		if toolsJSONSpace(b) {
			return true
		}
		if b == '{' {
			p.state = toolsStateKeyOrEnd
			return true
		}
		p.state = toolsStateDone
		return true
	case toolsStateKeyOrEnd:
		if toolsJSONSpace(b) {
			return true
		}
		switch b {
		case '"':
			p.keyMatch = true
			p.keyLen = 0
			p.keyEscape = false
			p.state = toolsStateKey
		case '}':
			p.state = toolsStateDone
		default:
			p.state = toolsStateDone
		}
		return true
	case toolsStateKey:
		if p.keyEscape {
			p.keyEscape = false
			return true
		}
		if b == '\\' {
			p.keyMatch = false
			p.keyEscape = true
			return true
		}
		if b == '"' {
			p.keyIsTarget = p.keyMatch && p.keyLen == len(p.targetKey())
			p.state = toolsStateColon
			return true
		}
		if p.keyMatch {
			target := p.targetKey()
			if p.keyLen < len(target) && b == target[p.keyLen] {
				p.keyLen++
			} else {
				p.keyMatch = false
			}
		}
		return true
	case toolsStateColon:
		if toolsJSONSpace(b) {
			return true
		}
		if b == ':' {
			p.state = toolsStateValue
			return true
		}
		p.state = toolsStateDone
		return true
	case toolsStateValue:
		if toolsJSONSpace(b) {
			return true
		}
		if p.keyIsTarget {
			switch p.kind {
			case toolsResultSearch:
				if b == '[' {
					p.state = toolsStateSearchArray
					return true
				}
			case toolsResultFetch:
				if b == '"' {
					p.unicodeDigits = 0
					p.unicodeVal = 0
					p.utf8Len = 0
					p.state = toolsStateContent
					return true
				}
			}
		}
		p.startSkip(b)
		return true
	case toolsStateSearchArray:
		if toolsJSONSpace(b) {
			return true
		}
		if b == ']' {
			p.state = toolsStateAfterValue
			return true
		}
		p.billable = true
		return true
	case toolsStateContent:
		return p.stepContent(b)
	case toolsStateContentEscape:
		return p.stepContentEscape(b)
	case toolsStateContentUnicode:
		return p.stepContentUnicode(b)
	case toolsStateSkip:
		return p.stepSkip(b)
	case toolsStateAfterValue:
		if toolsJSONSpace(b) {
			return true
		}
		switch b {
		case ',':
			p.state = toolsStateKeyOrEnd
		default:
			p.state = toolsStateDone
		}
		return true
	default:
		p.state = toolsStateDone
		return true
	}
}

// stepContent 消费 content 字符串正文字节，支持跨分片 UTF-8 与转义。
func (p *toolsBillableParser) stepContent(b byte) bool {
	if p.utf8Len > 0 {
		p.utf8Buf[p.utf8Len] = b
		p.utf8Len++
		if !utf8.FullRune(p.utf8Buf[:p.utf8Len]) && p.utf8Len < len(p.utf8Buf) {
			return true
		}
		r, size := utf8.DecodeRune(p.utf8Buf[:p.utf8Len])
		p.utf8Len = 0
		if r == utf8.RuneError && size == 1 {
			p.state = toolsStateDone
			return true
		}
		p.checkContentRune(r)
		return true
	}
	switch {
	case b == '"':
		p.state = toolsStateAfterValue
	case b == '\\':
		p.state = toolsStateContentEscape
	case b < utf8.RuneSelf:
		p.checkContentRune(rune(b))
	default:
		p.utf8Buf[0] = b
		p.utf8Len = 1
	}
	return true
}

// stepContentEscape 处理 content 字符串中单个反斜杠后的转义字符。
func (p *toolsBillableParser) stepContentEscape(b byte) bool {
	var r rune
	switch b {
	case '"', '\\', '/':
		r = rune(b)
	case 'b':
		r = '\b'
	case 'f':
		r = '\f'
	case 'n':
		r = '\n'
	case 'r':
		r = '\r'
	case 't':
		r = '\t'
	case 'u':
		p.unicodeDigits = 4
		p.unicodeVal = 0
		p.state = toolsStateContentUnicode
		return true
	default:
		p.state = toolsStateDone
		return true
	}
	p.checkContentRune(r)
	return true
}

// stepContentUnicode 读取 \uXXXX 的剩余十六进制位并判定码点。
func (p *toolsBillableParser) stepContentUnicode(b byte) bool {
	v, ok := toolsHexValue(b)
	if !ok {
		p.state = toolsStateDone
		return true
	}
	p.unicodeVal = p.unicodeVal<<4 | rune(v)
	p.unicodeDigits--
	if p.unicodeDigits == 0 {
		p.checkContentRune(p.unicodeVal)
	}
	return true
}

// checkContentRune 判定解码后的字符：任意非空白字符即置为可计费，空白则继续读取字符串。
func (p *toolsBillableParser) checkContentRune(r rune) {
	if unicode.IsSpace(r) {
		p.state = toolsStateContent
		return
	}
	p.billable = true
}

// startSkip 以顶层值首字节初始化通用跳过状态；非法首字节直接结束解析。
func (p *toolsBillableParser) startSkip(b byte) {
	p.skipDepth = 0
	p.skipInString = false
	p.skipEscape = false
	switch {
	case b == '{' || b == '[':
		p.skipDepth = 1
		p.state = toolsStateSkip
	case b == '"':
		p.skipInString = true
		p.state = toolsStateSkip
	case b == '-' || (b >= '0' && b <= '9') || b == 't' || b == 'f' || b == 'n':
		p.state = toolsStateSkip
	default:
		p.state = toolsStateDone
	}
}

// stepSkip 跳过非目标顶层值；嵌套对象的同名键不会被当作顶层字段。
func (p *toolsBillableParser) stepSkip(b byte) bool {
	if p.skipInString {
		if p.skipEscape {
			p.skipEscape = false
			return true
		}
		switch b {
		case '\\':
			p.skipEscape = true
		case '"':
			p.skipInString = false
			if p.skipDepth == 0 {
				p.state = toolsStateAfterValue
			}
		}
		return true
	}
	if p.skipDepth > 0 {
		switch b {
		case '"':
			p.skipInString = true
		case '{', '[':
			p.skipDepth++
		case '}', ']':
			p.skipDepth--
			if p.skipDepth == 0 {
				p.state = toolsStateAfterValue
			}
		}
		return true
	}
	// 顶层原始类型（数字、true/false/null）遇到分隔符即结束，交由 afterValue 重新处理该字节。
	if toolsJSONSpace(b) || b == ',' || b == '}' || b == ']' || b == '{' || b == '[' || b == '"' {
		p.state = toolsStateAfterValue
		return false
	}
	return true
}

func toolsJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func toolsHexValue(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}
