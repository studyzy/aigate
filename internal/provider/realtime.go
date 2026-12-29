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

// 实时语音协议的上游 WebSocket 拨号：URL 推导后的 SSRF 接线、鉴权头构造与帧上限。
// 本文件只负责建立上游连接，不参与入口握手、会话循环与用量记账。
package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"

	"aigate/internal/model"
	"aigate/internal/protocol"
)

// 实时会话的包内可调常量（不新增全局 flag / 环境变量）。
var (
	// RealtimeUpstreamDialTimeout 只约束上游连接与握手，不约束会话时长。
	RealtimeUpstreamDialTimeout = 15 * time.Second
	// RealtimeMaxMessageBytes 是单帧上限；库默认读限制为 32 KiB，两侧都要显式设置。
	RealtimeMaxMessageBytes int64 = 16 << 20
	// RealtimeBridgeBufferBytes 是桥接建立前暂存客户端帧的字节上限。
	RealtimeBridgeBufferBytes int64 = 8 << 20
	// RealtimeSetupTimeout 是桥接等待首条客户端帧以生成 setup 的截止时间。
	RealtimeSetupTimeout = 5 * time.Second
	// RealtimeGeminiSetupTimeout 是 Gemini 原生入口等待首个 setup 帧的超时。
	RealtimeGeminiSetupTimeout = 30 * time.Second
)

// DialRealtime 按路由结果与上游协议建立 SSRF 安全的 WebSocket 连接。
// 握手只使用 res 中的 URL、ModelID、供应商密钥与自定义头；客户端请求头不参与构造，
// 供应商密钥也不进入 URL。返回的连接的读限制已设为 RealtimeMaxMessageBytes。
func DialRealtime(ctx context.Context, res *model.Resolved, protocolType string) (*websocket.Conn, error) {
	if res == nil {
		return nil, errors.New("realtime dial: nil resolved model")
	}
	wsURL, validateURL, err := RealtimeEndpoint(res.URL, protocolType, res.ModelID)
	if err != nil {
		return nil, fmt.Errorf("realtime dial: %w", err)
	}
	// 握手 URL 是 ws/wss 形态；URL 级校验只认 http/https，故用同源同路径的 validateURL。
	validate, err := url.Parse(validateURL)
	if err != nil {
		return nil, fmt.Errorf("realtime dial: parse validation url: %w", err)
	}
	if err := ValidateOutboundURL(validate); err != nil {
		return nil, fmt.Errorf("realtime dial: %w", err)
	}
	header := realtimeUpstreamHeaders(res, protocolType)

	// 101 升级后的连接仍绑定握手请求的 ctx，因此握手 ctx 与会话 ctx 分离：
	// 只保留调用方的 value、去掉其取消信号，超时用定时器取消；成功后不取消该 ctx，
	// 由连接关闭时 net/http 的请求取消链回收。
	handshakeCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	timer := time.AfterFunc(RealtimeUpstreamDialTimeout, cancel)
	conn, resp, err := websocket.Dial(handshakeCtx, wsURL, realtimeDialOptions(header))
	stopped := timer.Stop()
	if err != nil {
		cancel()
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, fmt.Errorf("realtime dial: %w", err)
	}
	if !stopped || handshakeCtx.Err() != nil {
		cancel()
		_ = conn.CloseNow()
		return nil, errors.New("realtime dial: upstream handshake timed out")
	}
	conn.SetReadLimit(RealtimeMaxMessageBytes)
	return conn, nil
}

// realtimeDialOptions 装配 WebSocket 握手专用的 HTTP client：
// Transport 复用进程内唯一的 SSRF 安全 Transport（拨号层重解析与永久拒绝集），
// Timeout 必须为 0（client 级超时会截断长会话），CheckRedirect 不跟随握手重定向。
func realtimeDialOptions(header http.Header) *websocket.DialOptions {
	return &websocket.DialOptions{
		HTTPClient: &http.Client{
			Timeout:   0,
			Transport: SSRFSafeTransport(),
			// 返回 ErrUseLastResponse 让 30x 成为最终响应，由 websocket.Dial 归类为 ErrBadStatus；
			// 库的 cloneWithDefaults 会先把重定向 URL 的 ws/wss 改为 http/https 再调用本回调。
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		HTTPHeader: header,
	}
}

// realtimeUpstreamHeaders 构造上游握手头：自定义头先按不覆盖规则应用，
// 再强制设置协议要求的供应商鉴权头，显式剔除另一种协议的鉴权载体。
func realtimeUpstreamHeaders(res *model.Resolved, protocolType string) http.Header {
	header := make(http.Header)
	ApplyCustomHeaders(&http.Request{Header: header}, res.CustomHTTPHeaders)
	switch protocolType {
	case protocol.TypeOpenAIRealtime:
		header.Del("X-Goog-Api-Key")
		header.Set("Authorization", "Bearer "+res.APIKey)
	case protocol.TypeGeminiLive:
		header.Del("Authorization")
		header.Set("X-Goog-Api-Key", res.APIKey)
	}
	return header
}
