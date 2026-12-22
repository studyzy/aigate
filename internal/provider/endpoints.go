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

package provider

import (
	"strings"

	"aigate/internal/protocol"
)

// 三种对话协议共用的上游端点路径（base 已去掉尾 / 与末尾 /v1 段）。
const (
	chatCompletionsPath = "/v1/chat/completions"
	chatResponsesPath   = "/v1/responses"
	chatMessagesPath    = "/v1/messages"
)

// NormalizeChatBaseURL 归一三种对话协议的共享 base URL：
// 去掉尾 / 与末尾 /v1 段（例如 https://host/v1/ → https://host）。
// 上游可能把 /v1 配进 BaseUrl 也可能只配 host，归一后由 ChatEndpoint 统一补齐。
func NormalizeChatBaseURL(raw string) string {
	return strings.TrimSuffix(strings.TrimRight(raw, "/"), "/v1")
}

// ChatEndpoint 按协议返回对话上游端点：
//   - openai-completions → <base>/v1/chat/completions
//   - openai-responses   → <base>/v1/responses
//   - anthropic-messages → <base>/v1/messages
//
// 未知协议返回空串，调用方需自行兜底，避免拼出相对 URL 发往上游。
func ChatEndpoint(rawBaseURL, protocolType string) string {
	base := NormalizeChatBaseURL(rawBaseURL)
	switch protocolType {
	case protocol.TypeOpenAICompletions:
		return base + chatCompletionsPath
	case protocol.TypeOpenAIResponses:
		return base + chatResponsesPath
	case protocol.TypeAnthropicMessages:
		return base + chatMessagesPath
	default:
		return ""
	}
}
