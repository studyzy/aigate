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

import "github.com/tencentcloud/aigate/internal/model"

// 本文件：把「模型配置里声明的输出上限」变成真实的转发约束。
//
// 背景：ai_model.max_output_tokens 原先只是展示字段，不参与转发；
// 客户端（如 Codex）会按模型能力自报 max_output_tokens，一旦管理端把它配成远超上游
// 实际能力的值（例如 1024000），上游就会直接 400（max_tokens 超限），
// 而网关只会看到一个笼统的 400。这里在转发前把输出上限收敛到模型声明的 MaxOutputTokens。
//
// 注意：刻意不按 ContextWindow - estimateInputTokens 动态收缩输出预算。输入 token 估算
// 只是按字节粗算，长会话下会显著高估输入占用（实测真实 28 万输入 token 被估成 50 万），
// 在窗口余量充足时把输出预算压到地板值，造成回答被无故截断。输入+输出是否超窗口由上游
// 按真实 tokenizer 判定并返回明确错误，比网关估算后静默砍输出更可靠。

// outputBudgetCharsPerToken 是输入 token 粗估的比值（每 2 字节按 1 token 计），供输入侧估算使用。
const outputBudgetCharsPerToken = 2

// capOutputBudgetByModel 按模型的声明能力收敛请求里的输出上限（Responses 形态与 chat 形态都适用）。
//
// 该函数只收紧、不放大：调用方已有的更严上限（密钥级）仍然生效。
func capOutputBudgetByModel(reqBody map[string]any, resolved *model.Resolved) {
	if resolved == nil || resolved.MaxOutputTokens <= 0 {
		return
	}
	limit := resolved.MaxOutputTokens
	// Responses 形态以「无 messages 且带 input」为准：缺 max_output_tokens 时先补齐，
	// 否则 isResponsesShaped 判为假，enforceMaxTokens 会注入 chat 专有的 max_tokens，
	// 既污染 Responses 上游请求体，又让转换路径丢掉模型级上限。
	if _, isChat := reqBody["messages"]; !isChat {
		if _, hasInput := reqBody["input"]; hasInput {
			if _, has := reqBody["max_output_tokens"]; !has {
				reqBody["max_output_tokens"] = float64(limit)
			}
		}
	}
	enforceMaxTokens(reqBody, limit)
}

// capResponsesOutputBudgetByModel 在 Responses 入口按模型声明收敛客户端已给出的
// max_output_tokens。
//
// 不能复用 capOutputBudgetByModel：后者依赖 isResponsesShaped 从字段猜协议，而合法
// Responses 请求（例如 Codex）可以既没有 max_output_tokens 也没有 max_tokens。按字段猜
// 会把这类请求当 chat，往顶层注入非法的 max_tokens；同时模型声明来自管理端配置，
// 可能远高于上游真实能力，客户端未给预算时绝不能主动新增 max_output_tokens。
func capResponsesOutputBudgetByModel(reqBody map[string]any, resolved *model.Resolved) {
	if resolved == nil || reqBody == nil || resolved.MaxOutputTokens <= 0 {
		return
	}
	v, ok := reqBody["max_output_tokens"].(float64)
	if !ok || v <= 0 || v <= float64(resolved.MaxOutputTokens) {
		return
	}
	reqBody["max_output_tokens"] = float64(resolved.MaxOutputTokens)
}

// estimateInputTokens 粗略估算请求体的输入 token 数：把消息/输入里的文本按保守比例折算。
//
// Responses 形态**必须**走 input 分支：它没有 messages 字段，只看 messages 会把输入当成 0，
// 于是输出预算按整个窗口下发——正是要修的那种「看起来合规、上游照样 400」。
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
	return chars/outputBudgetCharsPerToken + 1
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
