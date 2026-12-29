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

package agentua

import (
	"strings"
	"unicode/utf8"
)

// SystemPromptForRoute 按入口协议从原始请求体提取开头系统提示词，最多 maxSystemPromptScanBytes 字节。
func SystemPromptForRoute(route string, body map[string]any) string {
	if body == nil {
		return ""
	}
	var parts []string
	switch route {
	case "chat.completions":
		parts = leadingSystemParts(body["messages"], false)
	case "anthropic.messages":
		if s := textBlocks(body["system"], false); s != "" {
			parts = append(parts, s)
		}
	case "responses":
		if s, ok := body["instructions"].(string); ok && s != "" {
			parts = append(parts, s)
		}
		parts = append(parts, leadingSystemParts(body["input"], true)...)
	default:
		return ""
	}
	joined := strings.Join(parts, "\n")
	if len(joined) > maxSystemPromptScanBytes {
		joined = joined[:maxSystemPromptScanBytes]
		for len(joined) > 0 && !utf8.ValidString(joined) {
			joined = joined[:len(joined)-1]
		}
	}
	return joined
}

// leadingSystemParts 提取消息数组开头连续的 system/developer 消息文本块。
func leadingSystemParts(raw any, allowInputText bool) []string {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	var parts []string
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			break
		}
		role, _ := m["role"].(string)
		if role != "system" && role != "developer" {
			break
		}
		if s := textBlocks(m["content"], allowInputText); s != "" {
			parts = append(parts, s)
		}
	}
	return parts
}

// textBlocks 从字符串或内容块数组提取文本；type 非 text（及允许时的 input_text）的块跳过。
func textBlocks(v any, allowInputText bool) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var parts []string
		for _, item := range t {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if typ, hasType := m["type"].(string); hasType {
				if typ != "text" && !(allowInputText && typ == "input_text") {
					continue
				}
			}
			if s, ok := m["text"].(string); ok && s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}
