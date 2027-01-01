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

// 本文件实现 Agent HTTPS 透明代理的 CONNECT 入口（设计 §4.4 / §4.5 / §4.11）：
//   - 只接受 CONNECT 方法，其余 405 通用错误；
//   - 认证复用 sk-ag- 密钥：Basic 密码作为 token，校验存在、启用、未过期，
//     失败一律 407 并附带认证挑战头（不区分原因、不拨号）；
//   - authority 必须恰好是 host:443（去空白、小写化、无 userinfo、合法 DNS 名），否则 400；
//   - 每次 CONNECT 读取 Setting.ProxyHosts 并解析，读取或解析失败按空名单拒绝（403），
//     绝不 fail open；
//   - 命中 tunnel 先 SSRF 安全拨号，成功后才回 200 并双向拷贝（保留已缓冲字节）；
//     命中 inspect 回 200 后进入 TLS 终结服务（forward_mitm.go）。
//
// 构造时默认 dial 先做 URL 级 SSRF 校验再复用 provider.SSRFSafeDialContext；
// 默认 outbound 调用不跟随重定向的 SSRF 安全出站函数。

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tencentcloud/aigate/internal/dto"
	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/requestlog"
)

// 代理对外错误文案（恒英文）与内部常量。
const (
	msgForwardAuthRequired        = "proxy authentication required"
	msgForwardMethodNotAllowed    = "method not allowed"
	msgForwardInvalidTarget       = "invalid proxy target"
	msgForwardHostNotAllowed      = "host not allowed"
	msgForwardHostMismatch        = "host mismatch"
	msgForwardUnsupportedEncoding = "unsupported content encoding"
	msgForwardUpstreamFailed      = "upstream request failed"

	// forwardProxyAuthChallenge 是 407 的代理认证挑战值。
	forwardProxyAuthChallenge = "Basic realm=\"AIGate\""
	// forwardConnectPort 是唯一允许的 CONNECT 目标端口。
	forwardConnectPort = "443"
	// forwardDefaultMaxBodyBytes 是 maxBodyBytes <= 0 时的回退值。
	forwardDefaultMaxBodyBytes = 1 << 20
)

// ForwardProxy 是 Agent HTTPS 透明代理入口（设计 §4.2）：
// 接受 CONNECT，认证后按主机策略走 tunnel（TCP 盲转发）或 inspect（TLS 终结 + 转发）。
type ForwardProxy struct {
	store        *model.Store
	eng          *guardrail.Engine
	sink         requestlog.Sink
	maxBodyBytes int64
	ca           *forwardCA
	now          func() time.Time
	dial         func(ctx context.Context, network, addr string) (net.Conn, error)
	outbound     func(*http.Request) (*http.Response, error)
	connsMu      sync.Mutex
	conns        map[net.Conn]struct{}
	closing      bool
}

// NewForwardProxy 构造 ForwardProxy：确保根 CA 已加载或生成，并装配默认拨号与出站实现。
// maxBodyBytes <= 0 时回退 1 MiB；sink == nil 表示不采集请求日志。
func NewForwardProxy(store *model.Store, eng *guardrail.Engine, sink requestlog.Sink, maxBodyBytes int64) (*ForwardProxy, error) {
	if store == nil {
		return nil, errors.New("forward proxy store is nil")
	}
	if maxBodyBytes <= 0 {
		maxBodyBytes = forwardDefaultMaxBodyBytes
	}
	p := &ForwardProxy{
		store:        store,
		eng:          eng,
		sink:         sink,
		maxBodyBytes: maxBodyBytes,
		now:          time.Now,
	}
	ca, err := loadOrCreateForwardCA(context.Background(), store, p.now)
	if err != nil {
		return nil, fmt.Errorf("initialize forward proxy ca: %w", err)
	}
	p.ca = ca
	p.dial = forwardDefaultDial
	p.outbound = func(req *http.Request) (*http.Response, error) {
		return provider.DoSSRFProtectedRequestNoRedirect(req, 0)
	}
	return p, nil
}

// trackConn 登记一条由代理 hijack 后接管、需要随 Close 一并关闭的连接。
// 若 Close 已执行则立即关闭该连接并返回 ok=false，避免关闭后新登记的连接泄漏；
// 返回的 release 供连接正常结束时注销。
func (p *ForwardProxy) trackConn(c net.Conn) (release func(), ok bool) {
	p.connsMu.Lock()
	if p.closing {
		p.connsMu.Unlock()
		_ = c.Close()
		return func() {}, false
	}
	if p.conns == nil {
		p.conns = make(map[net.Conn]struct{})
	}
	p.conns[c] = struct{}{}
	p.connsMu.Unlock()
	return func() {
		p.connsMu.Lock()
		delete(p.conns, c)
		p.connsMu.Unlock()
	}, true
}

// Close 关闭所有已登记的在途连接（tunnel 的客户端与上游连接、inspect 会话的 TLS 客户端连接），
// 使在途 CONNECT 会话在优雅停机时立即结束；可重复调用，且不会阻塞后续登记。
func (p *ForwardProxy) Close() {
	p.connsMu.Lock()
	p.closing = true
	conns := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		conns = append(conns, c)
	}
	p.conns = make(map[net.Conn]struct{})
	p.connsMu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// forwardDefaultDial 是默认的 tunnel/出站拨号：先对目标 https://host:443 做 URL 级 SSRF 校验，
// 再交给 provider.SSRFSafeDialContext 做 DNS 重解析与 IP 校验。
func forwardDefaultDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("parse dial address %q: %w", addr, err)
	}
	if port != forwardConnectPort {
		return nil, fmt.Errorf("dial port %q is not allowed", port)
	}
	target := &url.URL{Scheme: "https", Host: net.JoinHostPort(host, forwardConnectPort)}
	if err := provider.ValidateOutboundURL(target); err != nil {
		return nil, err
	}
	return provider.SSRFSafeDialContext(ctx, network, addr)
}

// ServeHTTP 处理代理监听上的请求：只接受 CONNECT，按固定顺序认证、校验 authority 与主机策略。
func (p *ForwardProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		writeForwardGenericError(w, http.StatusMethodNotAllowed, msgForwardMethodNotAllowed)
		return
	}

	key, ok := p.authenticate(r)
	if !ok {
		// 按设计文档 §4.4/§4.7.1，407 只附带标准 Proxy-Authenticate 挑战头。
		w.Header().Set("Proxy-Authenticate", forwardProxyAuthChallenge)
		w.Header().Set("Connection", "close")
		writeForwardGenericError(w, http.StatusProxyAuthRequired, msgForwardAuthRequired)
		return
	}

	authority := strings.TrimSpace(r.Host)
	if authority == "" && r.URL != nil {
		authority = strings.TrimSpace(r.URL.Host)
	}
	host, ok := parseForwardConnectHost(authority)
	if ok && r.URL != nil && r.URL.User != nil {
		// Go 的请求行解析会把 authority 里的 userinfo 放到 URL.User 并从 r.Host 去掉，
		// 这里显式拒绝含 userinfo 的 CONNECT 目标。
		ok = false
	}
	if !ok {
		logger.Info("forward proxy connect denied", "reason", "invalid_target", "user_id", key.UserID, "api_key_id", key.ID)
		w.Header().Set("Connection", "close")
		writeForwardGenericError(w, http.StatusBadRequest, msgForwardInvalidTarget)
		return
	}

	action, ok := p.lookupForwardHostPolicy(r.Context(), host)
	if !ok {
		logger.Info("forward proxy connect denied", "reason", "host_not_allowed", "host", host, "user_id", key.UserID, "api_key_id", key.ID)
		w.Header().Set("Connection", "close")
		writeForwardGenericError(w, http.StatusForbidden, msgForwardHostNotAllowed)
		return
	}

	id := forwardIdentity{
		APIKeyID: key.ID,
		UserID:   key.UserID,
		GroupID:  key.GroupID,
		KeyHash:  key.ProxyTokenHash,
	}
	logger.Info("forward proxy connect allowed", "host", host, "action", action, "user_id", key.UserID, "api_key_id", key.ID)

	switch action {
	case dto.ProxyActionTunnel:
		p.serveForwardTunnel(w, r, host, id)
	case dto.ProxyActionInspect:
		p.serveForwardInspect(w, host, id)
	default:
		// DecodeProxyHosts 已保证 action 合法；这里防御性拒绝，绝不 fail open。
		w.Header().Set("Connection", "close")
		writeForwardGenericError(w, http.StatusForbidden, msgForwardHostNotAllowed)
	}
}

// authenticate 校验 Proxy-Authorization 并从密钥库解析调用方密钥。
// 只有密钥存在、启用且未过期才通过；任何失败都不记录凭据本身。
func (p *ForwardProxy) authenticate(r *http.Request) (*model.APIKey, bool) {
	token, ok := parseForwardProxyToken(r.Header.Get("Proxy-Authorization"))
	if !ok {
		logger.Info("forward proxy connect denied", "reason", "proxy_auth_missing_or_invalid")
		return nil, false
	}
	ctx := r.Context()
	key, err := p.store.GetAPIKeyByTokenHash(ctx, model.HashToken(token))
	if err != nil {
		logger.Info("forward proxy connect denied", "reason", "proxy_key_not_found")
		return nil, false
	}
	if !key.Enabled {
		logger.Info("forward proxy connect denied", "reason", "proxy_key_disabled", "api_key_id", key.ID, "user_id", key.UserID)
		return nil, false
	}
	if rejectExpiredKey(ctx, p.store, key, p.now()) {
		logger.Info("forward proxy connect denied", "reason", "proxy_key_expired", "api_key_id", key.ID, "user_id", key.UserID)
		return nil, false
	}
	return key, true
}

// parseForwardProxyToken 从 Proxy-Authorization: Basic base64("user:token") 提取密码作为 token。
// 用户名任意且不参与身份判定；密码为空、base64 非法、缺少冒号或非 Basic 方案均判为非法。
func parseForwardProxyToken(header string) (string, bool) {
	header = strings.TrimSpace(header)
	const scheme = "Basic "
	if len(header) <= len(scheme) || !strings.EqualFold(header[:len(scheme)], scheme) {
		return "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(header[len(scheme):]))
	if err != nil {
		return "", false
	}
	sep := strings.IndexByte(string(decoded), ':')
	if sep < 0 {
		return "", false
	}
	token := string(decoded[sep+1:])
	if token == "" {
		return "", false
	}
	return token, true
}

// parseForwardConnectHost 解析并校验 CONNECT authority：必须恰好是 host:443，
// 无 userinfo、端口必须为 443、host 去空白并小写化且为合法 DNS 域名。
func parseForwardConnectHost(authority string) (string, bool) {
	authority = strings.TrimSpace(authority)
	if authority == "" || strings.Contains(authority, "@") {
		return "", false
	}
	host, port, err := net.SplitHostPort(authority)
	if err != nil || port != forwardConnectPort {
		return "", false
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return "", false
	}
	// 复用主机规则校验：拒绝 IP 字面量、通配符、端口、路径与非法 DNS 标签。
	if _, err := dto.NormalizeProxyHosts([]dto.ProxyHostRule{{Host: host, Action: dto.ProxyActionInspect}}); err != nil {
		return "", false
	}
	return host, true
}

// lookupForwardHostPolicy 每次 CONNECT 从 Setting 读取主机策略；读取或解析失败按空名单处理
// 并记 error 日志，返回 false（调用方回 403，绝不 fail open）。
func (p *ForwardProxy) lookupForwardHostPolicy(ctx context.Context, host string) (string, bool) {
	st, err := p.store.GetSettings(ctx)
	if err != nil {
		logger.Error("forward proxy load host policy failed", "error", err, "host", host)
		return "", false
	}
	rules, err := dto.DecodeProxyHosts(st.ProxyHosts)
	if err != nil {
		logger.Error("forward proxy decode host policy failed", "error", err, "host", host)
		return "", false
	}
	for _, rule := range rules {
		if rule.Host == host {
			return rule.Action, true
		}
	}
	return "", false
}

// serveForwardTunnel 执行 tunnel 分支：先拨号成功再回 200，随后双向拷贝。
// 先拨号保证失败时还能用普通 HTTP 响应写 502 JSON 错误信封并关闭连接。
func (p *ForwardProxy) serveForwardTunnel(w http.ResponseWriter, r *http.Request, host string, id forwardIdentity) {
	upstream, err := p.dial(r.Context(), "tcp", net.JoinHostPort(host, forwardConnectPort))
	if err != nil {
		logger.Warn("forward proxy tunnel dial failed", "error", err, "host", host, "user_id", id.UserID, "api_key_id", id.APIKeyID)
		w.Header().Set("Connection", "close")
		writeForwardGenericError(w, http.StatusBadGateway, msgForwardUpstreamFailed)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		writeForwardGenericError(w, http.StatusInternalServerError, msgInternalError)
		return
	}
	clientConn, bufrw, err := hijacker.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	releaseClient, ok := p.trackConn(clientConn)
	if !ok {
		_ = upstream.Close()
		return
	}
	defer releaseClient()
	releaseUpstream, ok := p.trackConn(upstream)
	if !ok {
		_ = clientConn.Close()
		return
	}
	defer releaseUpstream()
	if _, err := bufrw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = upstream.Close()
		_ = clientConn.Close()
		return
	}
	if err := bufrw.Flush(); err != nil {
		_ = upstream.Close()
		_ = clientConn.Close()
		return
	}

	errc := make(chan error, 2)
	go func() {
		// 先消费 hijack 的 bufio.Reader 已缓冲字节，避免丢弃客户端提前发送的数据。
		_, copyErr := copyWithPooledBuffer(upstream, bufrw.Reader)
		errc <- copyErr
	}()
	go func() {
		_, copyErr := copyWithPooledBuffer(clientConn, upstream)
		errc <- copyErr
	}()
	<-errc
	_ = upstream.Close()
	_ = clientConn.Close()
	<-errc
	logger.Info("forward proxy tunnel closed", "host", host, "user_id", id.UserID, "api_key_id", id.APIKeyID)
}

// serveForwardInspect 执行 inspect 分支：hijack 后回 200，再交给 TLS 终结服务。
func (p *ForwardProxy) serveForwardInspect(w http.ResponseWriter, host string, id forwardIdentity) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		writeForwardGenericError(w, http.StatusInternalServerError, msgInternalError)
		return
	}
	conn, bufrw, err := hijacker.Hijack()
	if err != nil {
		return
	}
	release, ok := p.trackConn(conn)
	if !ok {
		return
	}
	defer release()
	if _, err := bufrw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = conn.Close()
		return
	}
	if err := bufrw.Flush(); err != nil {
		_ = conn.Close()
		return
	}
	p.serveForwardTLS(conn, bufrw.Reader, host, id)
}

// forwardBufferedConn 让 TLS 握手先读取 hijack 的 bufio.Reader 已缓冲字节（如提前到达的 ClientHello）。
type forwardBufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *forwardBufferedConn) Read(b []byte) (int, error) { return c.r.Read(b) }
