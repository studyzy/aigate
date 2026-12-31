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

// 本文件：输入 token 粗估，仅供配额预留（estimateInputTokens）；
// 模型声明的 context_window / max_output_tokens 不参与转发。
//
// 输入 token 估算只是按字节粗算，仅供配额与上游桶预留使用，不代表上游真实 tokenizer 结果。

// inputEstimateCharsPerToken 是输入 token 粗估的比值（每 2 字节按 1 token 计）。
const inputEstimateCharsPerToken = 2

// estimateInputTokens 粗略估算请求体的输入 token 数：把消息/输入里的文本按保守比例折算。
//
// Responses 形态**必须**走 input 分支：它没有 messages 字段，只看 messages 会把输入当成 0，
// 导致配额预留偏低。
func estimateInputTokens(reqBody map[string]any) int {
	chars := 0
	if items, ok := reqBody["input"].([]any); ok {
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			chars += countContentChars(item["content"])
			chars += countContentChars(item["arguments"])
			chars += countContentChars(item["output"])
		}
	} else if s, ok := reqBody["input"].(string); ok {
		chars += len(s)
	}
	switch v := reqBody["messages"].(type) {
	case []any:
		for _, raw := range v {
			msg, _ := raw.(map[string]any)
			chars += countContentChars(msg["content"])
			if calls, ok := msg["tool_calls"].([]any); ok {
				for _, c := range calls {
					call, _ := c.(map[string]any)
					fn, _ := call["function"].(map[string]any)
					chars += countContentChars(fn["arguments"])
					chars += countContentChars(fn["name"])
				}
			}
		}
	case string:
		chars += len(v)
	}
	chars += countContentChars(reqBody["instructions"])
	return chars/inputEstimateCharsPerToken + 1
}

// countContentChars 统计 content 字段的字符数（字符串或 part 数组）。
func countContentChars(v any) int {
	switch c := v.(type) {
	case string:
		return len(c)
	case []any:
		n := 0
		for _, raw := range c {
			part, _ := raw.(map[string]any)
			if s, ok := part["text"].(string); ok {
				n += len(s)
			}
			if s, ok := part["content"].(string); ok {
				n += len(s)
			}
		}
		return n
	case map[string]any:
		return countContentChars(c["text"]) + countContentChars(c["content"])
	}
	return 0
}
