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

// 本文件实现 inspect 会话的 TLS 终结与内层 HTTP/1.1 转发（设计 §4.5 / §4.7 / §4.8）：
//   - 以 CONNECT host 动态签发的叶证书完成服务端 TLS 握手（TLS 1.2+、ALPN 仅 http/1.1），
//     GetCertificate 严格校验 SNI 与 CONNECT host 相等，否则拒绝握手；
//   - 握手后清 deadline，用单连接 listener 驱动一个 http.Server 在该 TLS 连接上
//     服务 Keep-Alive 请求；
//   - 仅 sink != nil 时套 requestlog.ProxyMiddleware；
//   - 内层每个请求校验 Host 与 absolute-form authority 等于 CONNECT host（否则 421 并关闭）；
//   - 四类推理入口读 body（上限、identity 编码校验）并跑 pre_call 护栏后转发；
//     其余路径流式透传且不采集/不跑护栏；
//   - 出站 URL 只由 https://<host><RequestURI> 组成，剔除逐跳头与代理头，设置 Host 与
//     Accept-Encoding: identity；不跟随重定向，响应按 64KiB 分块写回并逐块 Flush。

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/requestlog"
)

const (
	// forwardTLSHandshakeTimeout 是 inner TLS 握手 deadline（握手完成后清除）。
	forwardTLSHandshakeTimeout = 10 * time.Second
	// forwardInnerReadHeaderTimeout 是单连接内层 http.Server 的读请求头超时。
	forwardInnerReadHeaderTimeout = 30 * time.Second
	// forwardStreamChunkSize 是响应流式回写的单次读取大小。
	forwardStreamChunkSize = 64 * 1024
	// forwardALPNProtocol 是唯一协商的 ALPN 协议。
	forwardALPNProtocol = "http/1.1"
)

// serveForwardTLS 在已写 200 的 hijack 连接上终结 TLS 并服务该连接上的 HTTP/1.1 请求。
func (p *ForwardProxy) serveForwardTLS(conn net.Conn, br *bufio.Reader, host string, id forwardIdentity) {
	baseConn := &forwardBufferedConn{Conn: conn, r: br}
	tlsConn := tls.Server(baseConn, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{forwardALPNProtocol},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if hello.ServerName == "" || !strings.EqualFold(hello.ServerName, host) {
				return nil, fmt.Errorf("forward proxy sni %q does not match host %q", hello.ServerName, host)
			}
			return p.ca.leafForHost(host)
		},
	})
	if err := tlsConn.SetDeadline(time.Now().Add(forwardTLSHandshakeTimeout)); err != nil {
		logger.Warn("forward proxy set tls handshake deadline failed", "error", err, "host", host)
	}
	if err := tlsConn.Handshake(); err != nil {
		logger.Warn("forward proxy tls handshake failed", "error", err, "host", host, "user_id", id.UserID, "api_key_id", id.APIKeyID)
		_ = tlsConn.Close()
		return
	}
	if err := tlsConn.SetDeadline(time.Time{}); err != nil {
		logger.Warn("forward proxy clear tls handshake deadline failed", "error", err, "host", host)
	}

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.handleForwardInnerRequest(w, r, host, id)
	})
	var handler http.Handler = inner
	if p.sink != nil {
		handler = requestlog.ProxyMiddleware(inner, p.sink, p.maxBodyBytes, requestlog.ProxyMeta{
			APIKeyHash: id.KeyHash,
			Host:       host,
		})
	}

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: forwardInnerReadHeaderTimeout,
		ErrorLog:          logger.NewStdLogger(logger.LevelWarn),
	}
	listener := newForwardSingleConnListener(tlsConn)
	if err := srv.Serve(listener); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, http.ErrServerClosed) {
		logger.Warn("forward proxy inner server stopped", "error", err, "host", host, "user_id", id.UserID, "api_key_id", id.APIKeyID)
	}
	_ = tlsConn.Close()
}

// forwardSingleConnListener 是单连接 net.Listener：首次 Accept 返回该连接，之后再 Accept
// 会阻塞到该连接被 http.Server 关闭后返回 net.ErrClosed，从而让 Serve 随连接结束而退出。
type forwardSingleConnListener struct {
	conn     net.Conn
	done     chan struct{}
	once     sync.Once
	mu       sync.Mutex
	accepted bool
}

func newForwardSingleConnListener(conn net.Conn) *forwardSingleConnListener {
	return &forwardSingleConnListener{conn: conn, done: make(chan struct{})}
}

func (l *forwardSingleConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if !l.accepted {
		l.accepted = true
		l.mu.Unlock()
		return &forwardTrackedConn{Conn: l.conn, markDone: l.markDone}, nil
	}
	l.mu.Unlock()
	<-l.done
	return nil, net.ErrClosed
}

func (l *forwardSingleConnListener) markDone() {
	l.once.Do(func() { close(l.done) })
}

func (l *forwardSingleConnListener) Close() error {
	l.markDone()
	return nil
}

func (l *forwardSingleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

// forwardTrackedConn 在连接关闭时通知 listener 结束 Accept 阻塞。
type forwardTrackedConn struct {
	net.Conn
	markDone func()
}

func (c *forwardTrackedConn) Close() error {
	if c.markDone != nil {
		c.markDone()
	}
	return c.Conn.Close()
}

// handleForwardInnerRequest 是 inspect 会话内层 handler：校验 Host/absolute-form、
// 识别推理入口、读 body 与护栏、转发并流式回写响应。
func (p *ForwardProxy) handleForwardInnerRequest(w http.ResponseWriter, r *http.Request, host string, id forwardIdentity) {
	if !forwardRequestHostValid(r, host) {
		w.Header().Set("Connection", "close")
		writeForwardGenericError(w, http.StatusMisdirectedRequest, msgForwardHostMismatch)
		return
	}

	route, inference := forwardGuardrailRoute(r.Method, r.URL.Path)

	var bodyReader io.Reader
	var contentLen int64
	if inference {
		if !forwardRequestEncodingAllowed(r.Header) {
			writeForwardProtocolError(w, route, http.StatusUnsupportedMediaType, forwardErrUnsupportedEncoding, msgForwardUnsupportedEncoding)
			return
		}
		bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, p.maxBodyBytes+1))
		if err != nil {
			logger.Warn("forward proxy read request body failed", "error", err, "host", host, "method", r.Method, "path", r.URL.Path, "user_id", id.UserID, "api_key_id", id.APIKeyID)
			writeForwardProtocolError(w, route, http.StatusInternalServerError, forwardErrInternal, msgInternalError)
			return
		}
		if int64(len(bodyBytes)) > p.maxBodyBytes {
			writeForwardProtocolError(w, route, http.StatusRequestEntityTooLarge, forwardErrBodyTooLarge, msgBodyTooLarge)
			return
		}
		rewritten, ok := applyForwardGuardrails(w, r, p.eng, id, route, bodyBytes)
		if !ok {
			return
		}
		bodyReader = bytes.NewReader(rewritten)
	} else {
		bodyReader = r.Body
		contentLen = r.ContentLength
	}

	// 出站目标只由 CONNECT host 与已校验的 path/query 分量重建，不信任客户端给的绝对 URL；
	// 不从 RequestURI 做字符串拼接，避免 opaque 形式把 host 拼成 userinfo 或注入其他主机。
	outURL := &url.URL{
		Scheme:     "https",
		Host:       host,
		Path:       r.URL.Path,
		RawPath:    r.URL.RawPath,
		RawQuery:   r.URL.RawQuery,
		ForceQuery: r.URL.ForceQuery,
	}
	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, outURL.String(), bodyReader)
	if err != nil {
		logger.Warn("forward proxy build upstream request failed", "error", forwardSanitizeError(err), "host", host, "path", r.URL.Path, "user_id", id.UserID)
		if inference {
			writeForwardProtocolError(w, route, http.StatusInternalServerError, forwardErrInternal, msgInternalError)
		} else {
			writeForwardGenericError(w, http.StatusInternalServerError, msgInternalError)
		}
		return
	}
	outReq.Header = make(http.Header, len(r.Header))
	forwardCopyRequestHeaders(outReq.Header, r.Header)
	outReq.Host = host
	outReq.Header.Set("Accept-Encoding", "identity")
	if !inference {
		// 推理入口的 body 是最终字节（bytes.Reader），Content-Length 由 net/http 按最终 body 重算；
		// 非推理入口保留客户端声明的长度（含 chunked 的 -1 流式语义）。
		outReq.ContentLength = contentLen
	}

	resp, err := p.outbound(outReq)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		logger.Warn("forward proxy upstream request failed", "error", forwardSanitizeError(err), "host", host, "method", r.Method, "path", r.URL.Path, "user_id", id.UserID, "api_key_id", id.APIKeyID)
		if inference {
			writeForwardProtocolError(w, route, http.StatusBadGateway, forwardErrUpstream, msgForwardUpstreamFailed)
		} else {
			writeForwardGenericError(w, http.StatusBadGateway, msgForwardUpstreamFailed)
		}
		return
	}
	if resp == nil {
		logger.Warn("forward proxy upstream returned nil response", "host", host, "method", r.Method, "path", r.URL.Path, "user_id", id.UserID, "api_key_id", id.APIKeyID)
		if inference {
			writeForwardProtocolError(w, route, http.StatusBadGateway, forwardErrUpstream, msgForwardUpstreamFailed)
		} else {
			writeForwardGenericError(w, http.StatusBadGateway, msgForwardUpstreamFailed)
		}
		return
	}
	defer resp.Body.Close()

	forwardCopyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}
	p.forwardStreamResponse(w, resp.Body, flusher, host, r, id)
}

// forwardStreamResponse 按 64KiB 分块把上游响应写回客户端，每次写入后 Flush（SSE 语义）；
// 读/写中途失败只记录结构化日志（此时响应头或字节可能已写出，不再追加错误体）。
func (p *ForwardProxy) forwardStreamResponse(w http.ResponseWriter, body io.Reader, flusher http.Flusher, host string, r *http.Request, id forwardIdentity) {
	buf := make([]byte, forwardStreamChunkSize)
	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				logger.Warn("forward proxy write response failed", "error", writeErr, "host", host, "method", r.Method, "path", r.URL.Path, "user_id", id.UserID, "api_key_id", id.APIKeyID)
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				logger.Warn("forward proxy read upstream response failed", "error", readErr, "host", host, "method", r.Method, "path", r.URL.Path, "user_id", id.UserID, "api_key_id", id.APIKeyID)
			}
			return
		}
	}
}

// forwardRequestHostValid 校验 Host 为 CONNECT host 或 host:443，请求目标是规范 origin-form
// 或 authority 等于 CONNECT host 的 absolute-form（拒绝 opaque 形式与非 "/" 开头路径），
// 任一不符返回 false（421 并关闭连接）。
func forwardRequestHostValid(r *http.Request, host string) bool {
	requestHost := strings.ToLower(strings.TrimSpace(r.Host))
	if requestHost != host && requestHost != host+":"+forwardConnectPort {
		return false
	}
	if r.URL == nil || r.URL.Opaque != "" || !strings.HasPrefix(r.URL.Path, "/") {
		return false
	}
	if r.URL.Host != "" {
		if strings.ToLower(strings.TrimSpace(r.URL.Host)) != host {
			return false
		}
	}
	return true
}

// forwardRequestEncodingAllowed 检查所有 Content-Encoding 头值的全部逗号分隔 token：
// 只要出现任一非空且非 identity 的 token 就拒绝，避免重复头或多 token 绕过 415 压缩防护。
func forwardRequestEncodingAllowed(header http.Header) bool {
	for _, value := range header.Values("Content-Encoding") {
		for _, token := range strings.Split(value, ",") {
			token = strings.ToLower(strings.TrimSpace(token))
			if token != "" && token != "identity" {
				return false
			}
		}
	}
	return true
}

// forwardSanitizeError 剥离 *url.Error 携带的完整请求 URL（其中 query 可能含凭据，如 Gemini
// 的 key=...），只保留底层错误用于结构化日志；不改变返回给客户端的错误文案。
func forwardSanitizeError(err error) error {
	for err != nil {
		var urlErr *url.Error
		if !errors.As(err, &urlErr) {
			return err
		}
		if urlErr.Err == nil {
			return errors.New(urlErr.Op)
		}
		err = urlErr.Err
	}
	return nil
}

// forwardRequestHopHeaders 是请求方向不转发的逐跳头与代理头（RFC 7230 静态集合 +
// Proxy-Authorization/Proxy-Authenticate + 由调用方设置的 Host/Content-Length）。
var forwardRequestHopHeaders = map[string]struct{}{
	"connection":          {},
	"keep-alive":          {},
	"proxy-connection":    {},
	"transfer-encoding":   {},
	"te":                  {},
	"trailer":             {},
	"upgrade":             {},
	"proxy-authorization": {},
	"proxy-authenticate":  {},
	"host":                {},
	"content-length":      {},
}

// forwardResponseHopHeaders 是响应方向不转发的逐跳头与代理头。
var forwardResponseHopHeaders = map[string]struct{}{
	"connection":          {},
	"keep-alive":          {},
	"proxy-connection":    {},
	"transfer-encoding":   {},
	"te":                  {},
	"trailer":             {},
	"upgrade":             {},
	"proxy-authenticate":  {},
	"proxy-authorization": {},
}

// forwardConnectionTokens 解析 Connection 头列出的逐跳字段名（小写）。
func forwardConnectionTokens(header http.Header) map[string]struct{} {
	tokens := make(map[string]struct{})
	for _, value := range header.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			token = strings.ToLower(strings.TrimSpace(token))
			if token != "" {
				tokens[token] = struct{}{}
			}
		}
	}
	return tokens
}

// forwardCopyRequestHeaders 复制除逐跳头、Connection 列出的 token、Proxy-Authorization、
// Proxy-Authenticate、Host 与 Content-Length 外的全部请求头。
func forwardCopyRequestHeaders(dst, src http.Header) {
	connectionTokens := forwardConnectionTokens(src)
	for key, values := range src {
		lower := strings.ToLower(key)
		if _, ok := forwardRequestHopHeaders[lower]; ok {
			continue
		}
		if _, ok := connectionTokens[lower]; ok {
			continue
		}
		dst[http.CanonicalHeaderKey(key)] = append([]string(nil), values...)
	}
}

// forwardCopyResponseHeaders 复制除逐跳头外的响应头，且不覆盖响应头里已有的条目
// （保留网关此前写入的护栏响应头与请求 ID）。
func forwardCopyResponseHeaders(dst, src http.Header) {
	connectionTokens := forwardConnectionTokens(src)
	for key, values := range src {
		lower := strings.ToLower(key)
		if _, ok := forwardResponseHopHeaders[lower]; ok {
			continue
		}
		if _, ok := connectionTokens[lower]; ok {
			continue
		}
		canonical := http.CanonicalHeaderKey(key)
		if _, exists := dst[canonical]; exists {
			continue
		}
		dst[canonical] = append([]string(nil), values...)
	}
}
