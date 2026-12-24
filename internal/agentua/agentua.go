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

// Package agentua 从请求的 User-Agent 中解析归一化的 Agent 标识。
// 只做纯字符串处理、不依赖其他包，供用量记账按 Agent 维度聚合时调用。
package agentua

import (
	"regexp"
	"strings"
	"unicode"
)

// maxAgentLen 是归一化后 Agent 标识的最大字节数。
const maxAgentLen = 64

var (
	codebuddyCodeRe = regexp.MustCompile(`(?i)^(?:cli\b.*codebuddy(?:[/_\s-]|$)|codebuddy(?:[/_\s-]|$).*\bcli\b)`)
	codebuddyIDERe  = regexp.MustCompile(`(?i)^(?:codebuddy[-_ ]?ide\b|codebuddy(?:[/_\s-]|$))`)
	workbuddyRe     = regexp.MustCompile(`(?i)^workbuddy\b|^cli\b.*workbuddy(?:[/_\s-]|$)`)
)

// Parse 从 User-Agent 解析小写归一化的 Agent 标识。
// 先检查产品 token 是否已是规范家族标识，命中则原样返回；否则按完整 UA 识别
// CodeBuddy CLI/IDE 与 WorkBuddy 家族；其余取首个 '/'、'('、';' 或空白之前的
// 子串，只保留 RFC 9110 产品 token 字符，空串或无法解析时返回 ""，
// 结果超过 64 字节时截断。
func Parse(userAgent string) string {
	s := strings.TrimSpace(userAgent)
	if s == "" {
		return ""
	}
	token := productToken(s)
	if family := canonicalFamilyID(token); family != "" {
		return family
	}
	switch {
	case codebuddyCodeRe.MatchString(s):
		return "codebuddy-code"
	case codebuddyIDERe.MatchString(s):
		return "codebuddy-ide"
	case workbuddyRe.MatchString(s):
		return "workbuddy"
	}
	if token == "" {
		return ""
	}
	switch {
	case hasFamilyPrefix(token, "codex"):
		return "codex"
	case hasFamilyPrefix(token, "deepseek-harness"), hasFamilyPrefix(token, "dsh"):
		return "dsh"
	default:
		return token
	}
}

// productToken 取首个 '/'、'('、';' 或空白之前的子串，转为小写并只保留
// RFC 9110 产品 token 字符，超过 64 字节时截断。
func productToken(s string) string {
	end := len(s)
	for i, r := range s {
		if r == '/' || r == '(' || r == ';' || unicode.IsSpace(r) {
			end = i
			break
		}
	}
	s = s[:end]
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if isTokenChar(c) {
			b.WriteByte(c)
		}
	}
	s = b.String()
	if len(s) > maxAgentLen {
		s = s[:maxAgentLen]
	}
	return s
}

// canonicalFamilyID 返回规范家族标识本身，用于保证 Parse 幂等。
func canonicalFamilyID(token string) string {
	switch token {
	case "codex", "dsh", "codebuddy-code", "codebuddy-ide", "workbuddy":
		return token
	default:
		return ""
	}
}

// isTokenChar 判断字节是否为 RFC 9110 产品 token 字符。
func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

// hasFamilyPrefix 判断 s 是否属于以 base 为前缀的 Agent 家族，
// 允许 base 本身或 base 后紧跟 '-' / '_'。
func hasFamilyPrefix(s, base string) bool {
	return s == base || strings.HasPrefix(s, base+"-") || strings.HasPrefix(s, base+"_")
}
