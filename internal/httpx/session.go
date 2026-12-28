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

package httpx

import (
	"net/http"
	"strings"
)

const (
	// SessionIDHeader 是网关控制头，优先级最高的会话标识来源。
	SessionIDHeader = "X-AIGate-Session-Id"
	// maxSessionIDBytes 是会话标识的最大字节数；超过上限的候选直接视为无效。
	maxSessionIDBytes = 128
)

// CleanSessionID 按统一口径规范化会话标识：去首尾空白；为空或超过 128 字节时返回空串。
// 返回空串表示该候选不可用（guardrail 等单来源调用方据此回退）。
func CleanSessionID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxSessionIDBytes {
		return ""
	}
	return s
}

// SessionID 按完整优先级链解析会话标识，供记忆读写侧与回调共用：
// X-AIGate-Session-Id → 请求体 metadata.session_id → X-Conversation-ID →
// x-deepseek-harness-session-id → session-id → session_id → x-client-request-id →
// x-session-id → 请求体 prompt_cache_key →（allowLangfuse=true 时）X-Langfuse-Session-Id。
// 候选 trim 后为空则跳过；第一个非空候选超过 128 字节时直接返回空串，不再尝试后续候选。
func SessionID(h http.Header, metadataSessionID, promptCacheKey string, allowLangfuse bool) string {
	var langfuse string
	if allowLangfuse {
		langfuse = headerValue(h, "X-Langfuse-Session-Id")
	}
	return firstSessionCandidate(
		headerValue(h, SessionIDHeader),
		metadataSessionID,
		headerValue(h, "X-Conversation-ID"),
		headerValue(h, "x-deepseek-harness-session-id"),
		headerValue(h, "session-id"),
		headerValue(h, "session_id"),
		headerValue(h, "x-client-request-id"),
		headerValue(h, "x-session-id"),
		promptCacheKey,
		langfuse,
	)
}

// SessionIDFields 从已解析的请求体提取 metadata.session_id 与 prompt_cache_key 两个会话候选；
// 字段缺失或类型不符时返回空串。读侧注入与 callback 前缀解析共用该字段口径。
func SessionIDFields(body map[string]any) (metadataSessionID, promptCacheKey string) {
	if body == nil {
		return "", ""
	}
	if metadata, ok := body["metadata"].(map[string]any); ok {
		if v, ok := metadata["session_id"].(string); ok {
			metadataSessionID = v
		}
	}
	if v, ok := body["prompt_cache_key"].(string); ok {
		promptCacheKey = v
	}
	return metadataSessionID, promptCacheKey
}

// headerValue 安全读取请求头（h 为 nil 时返回空串）。
func headerValue(h http.Header, key string) string {
	if h == nil {
		return ""
	}
	return h.Get(key)
}

// firstSessionCandidate 依次检查候选：空候选跳过，超长候选直接判空，否则返回首个有效值。
func firstSessionCandidate(candidates ...string) string {
	for _, candidate := range candidates {
		s := strings.TrimSpace(candidate)
		if s == "" {
			continue
		}
		if len(s) > maxSessionIDBytes {
			return ""
		}
		return s
	}
	return ""
}
