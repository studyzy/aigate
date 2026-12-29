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

// 本文件实现 OpenAI Realtime 入口（/v1/realtime 与 /realtime 别名）：
// Upgrade 前自行完成握手头/Origin 检查、三种密钥载体与准入，随后接受 Upgrade 并连上游。
// 库 websocket.Accept 对握手头 / 跨源 / key / version 产生的 text/plain 仅作兜底例外。

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"

	"aigate/internal/model"
	"aigate/internal/provider"
)

const (
	// realtimeKeySubprotocolPrefix 是浏览器 / WS 客户端用子协议传递下游密钥的前缀。
	realtimeKeySubprotocolPrefix = "openai-insecure-api-key."
	// realtimeCloseWriteTimeout 约束错误事件写出，避免关闭路径被慢客户端拖住。
	realtimeCloseWriteTimeout = 2 * time.Second
)

// realtimeHandshakeFailure 在调用 websocket.Accept 前自行完成 Accept 会检查的握手前提，
// 返回按 OpenAI 错误信封写回的结构化失败；库自带的 426/403/400 text/plain 仅作兜底例外。
func realtimeHandshakeFailure(r *http.Request) *admissionFailure {
	if !realtimeHeaderToken(r.Header, "Connection", "Upgrade") ||
		!realtimeHeaderToken(r.Header, "Upgrade", "websocket") {
		return &admissionFailure{Status: http.StatusBadRequest, Message: "WebSocket upgrade required"}
	}
	if !realtimeOriginAllowed(r) {
		return &admissionFailure{Status: http.StatusForbidden, Message: "cross origin WebSocket requests are not allowed"}
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		return &admissionFailure{Status: http.StatusBadRequest, Message: "unsupported WebSocket version"}
	}
	keys := r.Header.Values("Sec-WebSocket-Key")
	if len(keys) != 1 {
		return &admissionFailure{Status: http.StatusBadRequest, Message: "invalid WebSocket key"}
	}
	if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(keys[0])); err != nil || len(b) != 16 {
		return &admissionFailure{Status: http.StatusBadRequest, Message: "invalid WebSocket key"}
	}
	return nil
}

// realtimeHeaderToken 判断逗号分隔头里是否含指定 token（大小写不敏感）。
func realtimeHeaderToken(h http.Header, key, token string) bool {
	for _, value := range h.Values(key) {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// realtimeOriginAllowed 按同源策略校验 Origin：无 Origin（服务端客户端）或与 Host 同源放行。
func realtimeOriginAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// realtimeSubprotocolTokens 逐项拆开 Sec-WebSocket-Protocol（可能多行 / 逗号分隔）。
func realtimeSubprotocolTokens(r *http.Request) []string {
	var tokens []string
	for _, value := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, part := range strings.Split(value, ",") {
			if p := strings.TrimSpace(part); p != "" {
				tokens = append(tokens, p)
			}
		}
	}
	return tokens
}

// realtimeKeySubprotocolToken 以大小写不敏感方式识别密钥子协议并返回其 token 部分。
// 库的 selectSubprotocol 用 EqualFold 协商且回显客户端给的 token，因此过滤与取值都必须
// 保持同一口径，否则大小写变体会把完整密钥写进 101 响应头。
func realtimeKeySubprotocolToken(token string) (string, bool) {
	prefixLen := len(realtimeKeySubprotocolPrefix)
	if len(token) < prefixLen || !strings.EqualFold(token[:prefixLen], realtimeKeySubprotocolPrefix) {
		return "", false
	}
	return strings.TrimSpace(token[prefixLen:]), true
}

// realtimeSubprotocols 返回可用于 Accept 协商的子协议：密钥子协议只用于取 token，
// 绝不进入 AcceptOptions.Subprotocols（否则会被回显到握手响应头）。
func realtimeSubprotocols(r *http.Request) []string {
	var out []string
	for _, token := range realtimeSubprotocolTokens(r) {
		if _, isKey := realtimeKeySubprotocolToken(token); !isKey {
			out = append(out, token)
		}
	}
	return out
}

// realtimeKeyToken 按 §6.2 顺序取密钥：Bearer → api-key → 密钥子协议首个匹配项。
// 查询参数不参与取值，?key= 等传密钥方式一律不生效。
func realtimeKeyToken(r *http.Request) string {
	if token := extractBearerToken(r); token != "" {
		return token
	}
	if token := strings.TrimSpace(r.Header.Get("api-key")); token != "" {
		return token
	}
	for _, token := range realtimeSubprotocolTokens(r) {
		if value, isKey := realtimeKeySubprotocolToken(token); isKey {
			return value
		}
	}
	return ""
}

// realtimeMapDenied 把「模型无权」按 §6.2 的 403 口径写回；其余解析失败沿用 core 的状态码。
func realtimeMapDenied(f *admissionFailure) {
	if f != nil && f.Message == msgModelNotAllowed {
		f.Status = http.StatusForbidden
	}
}

// realtimeUpstreamDialFailure 把上游握手失败归类为脱敏的英文说明：不回显响应体、密钥或 URL。
func realtimeUpstreamDialFailure(err error) *admissionFailure {
	switch {
	case errors.Is(err, websocket.ErrBadStatus):
		return &admissionFailure{Status: http.StatusBadGateway, Message: "upstream realtime handshake rejected"}
	case errors.Is(err, context.DeadlineExceeded):
		return &admissionFailure{Status: http.StatusGatewayTimeout, Message: "upstream realtime handshake timed out"}
	default:
		return &admissionFailure{Status: http.StatusBadGateway, Message: "upstream realtime connection failed"}
	}
}

// handleRealtime 是两条 OpenAI 实时入口共用的 handler：鉴权、解析、准入全在 Upgrade 前，
// Accept 后才拨号上游；会话结束由 defer 释放配额预占与限流租约（Task 8 在此接入一次性记账）。
func (h *Handler) handleRealtime(w http.ResponseWriter, r *http.Request) {
	if f := realtimeHandshakeFailure(r); f != nil {
		writeRealtimeHTTPError(w, r, f)
		return
	}
	token := realtimeKeyToken(r)
	if token == "" {
		writeRealtimeHTTPError(w, r, &admissionFailure{Status: http.StatusUnauthorized, Message: msgMissingAPIKey})
		return
	}
	key, err := h.store.GetAPIKeyByTokenHash(r.Context(), model.HashToken(token))
	if err != nil || !key.Enabled || rejectExpiredKey(r.Context(), h.store, key, time.Now()) {
		writeRealtimeHTTPError(w, r, &admissionFailure{Status: http.StatusUnauthorized, Message: msgInvalidAPIKey})
		return
	}
	// 实时入口模型只来自查询参数 model；合成最小请求体复用现有解析链。
	reqBody := map[string]any{"model": strings.TrimSpace(r.URL.Query().Get("model"))}
	resolved, f := h.resolveRealtime(r.Context(), key, reqBody, KindRealtime)
	if f != nil {
		realtimeMapDenied(f)
		writeRealtimeHTTPError(w, r, f)
		return
	}
	qst, rst, f := h.admitRealtime(r.Context(), key, resolved, reqBody, KindRealtime)
	if f != nil {
		writeRealtimeHTTPError(w, r, f)
		return
	}
	// 会话 ctx 脱离 r.Context() 的取消（Upgrade 后 handler 返回即取消），但保留全部请求级值。
	// 两个准入 state 必须先挂到 ctx 再占上游桶，否则上游模型桶占用会静默 fail-open。
	ctx := withQuotaState(withRateLimitState(context.WithoutCancel(r.Context()), rst), qst)
	defer qst.refundUnsettled()
	defer rst.refundUnsettled()
	if f := h.reserveRealtimeUpstream(ctx, key, resolved, KindRealtime); f != nil {
		writeRealtimeHTTPError(w, r, f)
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: realtimeSubprotocols(r)})
	if err != nil {
		slog.Warn("realtime websocket accept failed", "error", err, "key_id", key.ID)
		return
	}
	conn.SetReadLimit(provider.RealtimeMaxMessageBytes)

	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sess := &realtimeSession{
		ID:       newSingleTurnKey(),
		Key:      key,
		Resolved: resolved,
		Ingress:  KindRealtime,
		Endpoint: endpointFromContext(ctx),
		Start:    time.Now(),
		UsageID:  newSingleTurnKey(),
		Quota:    qst,
		Rate:     rst,
		Usage:    provider.NewRealtimeUsageAccumulator(provider.RealtimeUsageCumulative),
		Cancel:   cancel,
	}
	upstream, err := provider.DialRealtime(sessionCtx, resolved, resolved.ModelType)
	if err != nil {
		f := realtimeUpstreamDialFailure(err)
		slog.Warn("realtime upstream dial failed",
			"session_id", sess.ID, "key_id", key.ID,
			"provider_model_id", resolved.ProviderModelID, "error_category", "handshake", "error", err)
		// 上游握手失败只发 OpenAI error 事件后关闭，不换候选。
		realtimeClose(conn, KindRealtime, websocket.StatusInternalError, f)
		return
	}
	if err := h.runRealtimeSession(sessionCtx, conn, upstream, sess); err != nil {
		slog.Info("realtime session ended",
			"session_id", sess.ID, "key_id", key.ID, "endpoint", sess.Endpoint,
			"provider_model_id", resolved.ProviderModelID, "error", err)
	}
}
