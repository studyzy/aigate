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
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/tencentcloud/aigate/internal/protocol"
)

// 三种对话协议在归一 base 后的协议尾路径。
const (
	chatCompletionsPath = "/chat/completions"
	chatResponsesPath   = "/responses"
	chatMessagesPath    = "/messages"
	// batchesPath 是 OpenAI 兼容批次接口归一版本段后的尾路径。
	batchesPath = "/batches"
	// realtimeOpenAIPath 是 openai-realtime 归一版本段后的尾路径。
	realtimeOpenAIPath = "/realtime"
	// geminiLivePath 是 gemini-live 的 BidiGenerateContent WebSocket 尾路径。
	geminiLivePath = "/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"
	// geminiLiveVersionSegment 是 gemini-live base 末尾需要去掉的版本段。
	geminiLiveVersionSegment = "/v1beta"
)

// NormalizeChatBaseURL 归一三种对话协议的共享 base URL：
// 去掉尾 /；若路径以版本段 /v<数字> 结尾（如 /v1、/v4）则保留该版本段，
// 否则补上 /v1。返回的 base 可直接拼接协议尾路径。
func NormalizeChatBaseURL(raw string) string {
	base := strings.TrimRight(raw, "/")
	if hasVersionSegment(base) {
		return base
	}
	return base + "/v1"
}

// hasVersionSegment 报告 raw 的路径是否以 /v<数字> 结尾。
func hasVersionSegment(raw string) bool {
	path := raw
	if parsed, err := url.Parse(raw); err == nil {
		path = parsed.Path
	}
	idx := strings.LastIndex(path, "/")
	if idx < 0 {
		return false
	}
	segment := path[idx+1:]
	if len(segment) < 2 || segment[0] != 'v' {
		return false
	}
	for _, r := range segment[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ChatEndpoint 按协议返回对话上游端点：
//   - openai-completions → <base>/chat/completions
//   - openai-responses   → <base>/responses
//   - anthropic-messages → <base>/messages
//
// <base> 经 NormalizeChatBaseURL 归一：裸 host 或无版本前缀会补 /v1，
// 已带 /v<数字> 版本段则直接沿用。未知协议返回空串，调用方需自行兜底，
// 避免拼出相对 URL 发往上游。
func ChatEndpoint(rawBaseURL, protocolType string) string {
	var tail string
	switch protocolType {
	case protocol.TypeOpenAICompletions:
		tail = chatCompletionsPath
	case protocol.TypeOpenAIResponses:
		tail = chatResponsesPath
	case protocol.TypeAnthropicMessages:
		tail = chatMessagesPath
	default:
		return ""
	}
	return NormalizeChatBaseURL(rawBaseURL) + tail
}

// BatchEndpoint 返回批次接口的上游端点 <base>/batches。
// <base> 与 ChatEndpoint 共用 NormalizeChatBaseURL 的版本段归一：裸 host 或无版本
// 前缀补 /v1，已带 /v<数字> 版本段则直接沿用。
func BatchEndpoint(rawBaseURL string) string {
	return NormalizeChatBaseURL(rawBaseURL) + batchesPath
}

// RealtimeEndpoint 推导实时协议的上游 WebSocket URL 与供 ValidateOutboundURL 使用的
// http/https 形态 URL（后者只认 http/https）。两者同主机、同路径、同 query，且都不含凭据：
// base 自带的 userinfo、fragment 与 query 一律剥离，避免密钥或多余参数进入握手 URL。
//
//   - openai-realtime：base 按对话协议同款版本段归一（无 /v<n> 补 /v1），拼
//     /realtime?model=<QueryEscape(ModelID)>；query 由 url.Values 构造，base 自带 query 不干扰。
//   - gemini-live：去掉尾斜杠与末尾 /v1beta，拼 /ws/...BidiGenerateContent；保留路径前缀。
//
// base 允许 http(s):// 与 ws(s)://；http→ws、https→wss，validateURL 恒为对应的 http/https 形态。
// 未知协议、非法/不支持的 scheme 或空主机返回英文错误与空 URL，调用方须先判错再拨号。
func RealtimeEndpoint(baseURL, protocolType, modelID string) (wsURL string, validateURL string, err error) {
	switch protocolType {
	case protocol.TypeOpenAIRealtime, protocol.TypeGeminiLive:
	default:
		return "", "", fmt.Errorf("realtime endpoint: unsupported protocol %q", protocolType)
	}
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return "", "", fmt.Errorf("realtime endpoint: parse base url: %w", err)
	}
	var httpScheme, wsScheme string
	switch strings.ToLower(u.Scheme) {
	case "http", "ws":
		httpScheme, wsScheme = "http", "ws"
	case "https", "wss":
		httpScheme, wsScheme = "https", "wss"
	default:
		return "", "", fmt.Errorf("realtime endpoint: unsupported base url scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return "", "", errors.New("realtime endpoint: empty host")
	}
	// 凭据与 base 自有 query/fragment 不得进入任何出站 URL。
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	u.RawPath = ""
	path := strings.TrimRight(u.Path, "/")
	if protocolType == protocol.TypeOpenAIRealtime {
		if !hasVersionSegment(path) {
			path += "/v1"
		}
		path += realtimeOpenAIPath
		query := url.Values{}
		query.Set("model", modelID)
		u.RawQuery = query.Encode()
	} else {
		path = strings.TrimSuffix(path, geminiLiveVersionSegment)
		path += geminiLivePath
	}
	u.Path = path
	u.Scheme = wsScheme
	wsURL = u.String()
	u.Scheme = httpScheme
	validateURL = u.String()
	return wsURL, validateURL, nil
}
