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
// 只替换日志行的身份哈希与 Path 前缀，不改变采集条件、掩码、头过滤与请求 ID 行为。

import "net/http"

// ProxyMeta 是代理采集中间件从 CONNECT 会话带入的身份与目标主机信息。
type ProxyMeta struct {
	// APIKeyHash 是代理凭据对应的 AIGate 密钥哈希，不从内部请求头提取。
	APIKeyHash string
	// Host 是 CONNECT 目标主机，用于给日志行 Path 拼出 https://<host><path>。
	Host string
}

// ProxyMiddleware 包装代理 inspect 会话内的内部请求：行为与 Middleware 一致，
// 差异是 APIKeyHash 直接使用 meta.APIKeyHash，日志行的 Path 写作
// https://<meta.Host><r.URL.Path>；仍只在 shouldCapture(r) 命中时采集。
func ProxyMiddleware(next http.Handler, sink Sink, maxRequestBodyBytes int64, meta ProxyMeta) http.Handler {
	return captureMiddleware(next, sink, maxRequestBodyBytes, &captureOverride{
		apiKeyHash: meta.APIKeyHash,
		host:       meta.Host,
	})
}
