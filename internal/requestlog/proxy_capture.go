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

package requestlog

// 本文件实现 Agent HTTPS 代理 inspect 会话内的请求日志采集入口：复用数据面采集实现，
// 替换日志行的身份哈希与 Path 前缀，并把采集范围收窄为设计 §4.7 的四类代理推理路由，
// 不改变掩码、头过滤与请求 ID 行为。

import (
	"net/http"
	"strings"
)

// proxyGeminiModelsPrefix 是代理 Gemini 生成路径前缀，与 internal/proxy 的
// forwardGeminiModelsPrefix 保持一致。
const proxyGeminiModelsPrefix = "/v1beta/models/"

// proxyCapturePaths 是代理 inspect 会话中唯一会被采集的固定推理入口（设计 §4.7 四类路由）。
// 不含数据面的 /v1/decisions、/v1/systemone、/decisions、/systemone：非推理路径在 inspect
// 主机上不做请求日志采集。修改时须与 internal/proxy 的 forwardGuardrailRoute 保持一致。
var proxyCapturePaths = map[string]struct{}{
	"/v1/messages":         {},
	"/v1/chat/completions": {},
	"/v1/responses":        {},
}

// ProxyMeta 是代理采集中间件从 CONNECT 会话带入的身份与目标主机信息。
type ProxyMeta struct {
	// APIKeyHash 是代理凭据对应的 AIGate 密钥哈希，不从内部请求头提取。
	APIKeyHash string
	// Host 是 CONNECT 目标主机，用于给日志行 Path 拼出 https://<host><path>。
	Host string
}

// ProxyMiddleware 包装代理 inspect 会话内的内部请求：复用 Middleware 的采集行为，差异是
// APIKeyHash 直接使用 meta.APIKeyHash、日志行 Path 写作 https://<meta.Host><r.URL.Path>，
// 且只对设计 §4.7 的四类 POST 推理路由采集（/v1/messages、/v1/chat/completions、
// /v1/responses 与 Gemini generateContent/streamGenerateContent），不采集决策/系统路由。
func ProxyMiddleware(next http.Handler, sink Sink, maxRequestBodyBytes int64, meta ProxyMeta) http.Handler {
	return captureMiddleware(next, sink, maxRequestBodyBytes, &captureOverride{
		apiKeyHash: meta.APIKeyHash,
		host:       meta.Host,
	})
}

// shouldCaptureProxy 判断代理 inspect 会话内的请求是否属于可采集的四类推理路由。
// 语义必须与 internal/proxy 的 forwardGuardrailRoute 保持一致（本包不能 import internal/proxy）：
// POST + 三个固定推理路径，或 Gemini 的 generateContent / streamGenerateContent 路径。
func shouldCaptureProxy(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	if _, ok := proxyCapturePaths[r.URL.Path]; ok {
		return true
	}
	return isProxyGeminiGeneratePath(r.URL.Path)
}

// isProxyGeminiGeneratePath 判断代理侧 Gemini 生成路径：/v1beta/models/ 前缀 + 非空模型 +
// :generateContent / :streamGenerateContent 后缀；空模型（/v1beta/models/:generateContent）
// 不命中。与 internal/proxy 的 forwardGeminiModelFromPath 对齐（含合法 models/ 前缀剥离）。
func isProxyGeminiGeneratePath(path string) bool {
	if !strings.HasPrefix(path, proxyGeminiModelsPrefix) {
		return false
	}
	rest := strings.TrimSuffix(path, ":streamGenerateContent")
	if rest == path {
		rest = strings.TrimSuffix(path, ":generateContent")
	}
	if rest == path {
		return false
	}
	rest = strings.TrimPrefix(rest, proxyGeminiModelsPrefix)
	return strings.TrimPrefix(rest, "models/") != ""
}
