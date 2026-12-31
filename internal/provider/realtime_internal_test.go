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
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
)

// realtimeHandshake 是假上游观察到的一次握手请求（不含任何帧体）。
type realtimeHandshake struct {
	Header http.Header
	URL    string
}

// startRealtimeWSServer 启动假 WebSocket 上游并把握手请求推入 handshakes。
// onConn 非空时由用例接管升级后的连接；否则保持连接直到用例结束。
func startRealtimeWSServer(t *testing.T, handshakes chan<- realtimeHandshake, onConn func(*websocket.Conn)) string {
	t.Helper()
	done := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case handshakes <- realtimeHandshake{Header: r.Header.Clone(), URL: r.URL.String()}:
		default:
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		if onConn != nil {
			onConn(conn)
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-done
			cancel()
		}()
		_, _, _ = conn.Read(ctx)
		_ = conn.CloseNow()
	}))
	t.Cleanup(func() {
		once.Do(func() { close(done) })
		srv.Close()
	})
	return srv.URL
}

// realtimeResolved 构造实时拨号所需的最小路由结果。
func realtimeResolved(baseURL, modelID, apiKey string, custom map[string]string) *model.Resolved {
	return &model.Resolved{URL: baseURL, ModelID: modelID, APIKey: apiKey, CustomHTTPHeaders: custom}
}

// TestDialRealtime_AuthHeaders 校验两种上游协议的鉴权载体、自定义头优先级与密钥不入 URL。
func TestDialRealtime_AuthHeaders(t *testing.T) {
	withAllowPrivateUpstreams(t)
	handshakes := make(chan realtimeHandshake, 8)
	base := startRealtimeWSServer(t, handshakes, nil)

	cases := []struct {
		name        string
		protocol    string
		modelID     string
		wantAuth    string
		wantGoogle  string
		wantPathHas string
	}{
		{
			name:        "openai-realtime",
			protocol:    protocol.TypeOpenAIRealtime,
			modelID:     "gpt-realtime",
			wantAuth:    "Bearer upstream-secret",
			wantPathHas: "model=gpt-realtime",
		},
		{
			name:        "gemini-live",
			protocol:    protocol.TypeGeminiLive,
			modelID:     "models/gemini-live",
			wantGoogle:  "upstream-secret",
			wantPathHas: "BidiGenerateContent",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// 模拟下游同名鉴权头误入自定义头集合：不得转发到上游，也不得覆盖供应商凭据。
			custom := map[string]string{
				"Authorization":   "Bearer sk-ag-client",
				"X-Goog-Api-Key":  "client-google-key",
				"X-Custom-Header": "custom-value",
			}
			conn, err := DialRealtime(context.Background(), realtimeResolved(base, c.modelID, "upstream-secret", custom), c.protocol)
			if err != nil {
				t.Fatalf("DialRealtime() error = %v", err)
			}
			t.Cleanup(func() { _ = conn.CloseNow() })

			h := <-handshakes
			if got := h.Header.Get("Authorization"); got != c.wantAuth {
				t.Errorf("Authorization = %q, want %q", got, c.wantAuth)
			}
			if got := h.Header.Get("X-Goog-Api-Key"); got != c.wantGoogle {
				t.Errorf("X-Goog-Api-Key = %q, want %q", got, c.wantGoogle)
			}
			if got := h.Header.Get("X-Custom-Header"); got != "custom-value" {
				t.Errorf("X-Custom-Header = %q, want custom-value", got)
			}
			if !strings.Contains(h.URL, c.wantPathHas) {
				t.Errorf("handshake URL = %q, want contains %q", h.URL, c.wantPathHas)
			}
			for _, secret := range []string{"upstream-secret", "sk-ag-client", "client-google-key"} {
				if strings.Contains(h.URL, secret) {
					t.Errorf("handshake URL %q leaked secret %q", h.URL, secret)
				}
			}
		})
	}
}

// TestDialRealtime_SSRFPolicy 校验 URL 级校验、拨号层放行开关、永久拒绝集与重定向不跟随。
func TestDialRealtime_SSRFPolicy(t *testing.T) {
	SetAllowPrivateUpstreams(false)
	t.Cleanup(func() { SetAllowPrivateUpstreams(false) })

	handshakes := make(chan realtimeHandshake, 8)
	base := startRealtimeWSServer(t, handshakes, nil)

	// 严格模式：回环目标在 URL 级校验即被拒绝。
	_, err := DialRealtime(context.Background(), realtimeResolved(base, "m", "key", nil), protocol.TypeOpenAIRealtime)
	if err == nil || !errors.Is(err, errSSRFBlocked) {
		t.Fatalf("strict dial error = %v, want errSSRFBlocked", err)
	}

	// 放行私网：假上游可完成握手。
	withAllowPrivateUpstreams(t)
	conn, err := DialRealtime(context.Background(), realtimeResolved(base, "m", "key", nil), protocol.TypeOpenAIRealtime)
	if err != nil {
		t.Fatalf("allowed dial error = %v", err)
	}
	_ = conn.CloseNow()
	<-handshakes

	// 永久拒绝集：放行私网后仍拒绝云元数据地址。
	shortCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, host := range []string{"169.254.169.254", "100.100.100.200"} {
		_, err = DialRealtime(shortCtx, realtimeResolved("http://"+host, "m", "key", nil), protocol.TypeGeminiLive)
		if err == nil || !errors.Is(err, errSSRFBlocked) {
			t.Fatalf("metadata dial (%s) error = %v, want errSSRFBlocked", host, err)
		}
	}

	// 重定向不跟随：302 应作为握手失败（ErrBadStatus），且不得请求跳转目标。
	var redirectTarget string
	var targetHits atomic.Int32
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			targetHits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, redirectTarget+"/next", http.StatusFound)
	}))
	defer redirect.Close()
	redirectTarget = redirect.URL
	_, err = DialRealtime(shortCtx, realtimeResolved(redirect.URL, "m", "key", nil), protocol.TypeOpenAIRealtime)
	if !errors.Is(err, websocket.ErrBadStatus) {
		t.Fatalf("redirect dial error = %v, want websocket.ErrBadStatus", err)
	}
	if got := targetHits.Load(); got != 0 {
		t.Fatalf("redirect target hit %d times, want 0", got)
	}
}

// TestDialRealtime_ValidateOutboundURL 覆盖评审交接项：URL 级校验只认 http/https
// 形态的 validateURL，且对实时端点的永久拒绝集 / 回环策略与 HTTP 出站一致。
func TestDialRealtime_ValidateOutboundURL(t *testing.T) {
	SetAllowPrivateUpstreams(false)
	t.Cleanup(func() { SetAllowPrivateUpstreams(false) })

	wsURL, validateURL, err := RealtimeEndpoint("wss://93.184.216.34/v1", protocol.TypeOpenAIRealtime, "gpt-realtime")
	if err != nil {
		t.Fatalf("RealtimeEndpoint(): %v", err)
	}
	validate, err := url.Parse(validateURL)
	if err != nil {
		t.Fatalf("parse validateURL: %v", err)
	}
	if validate.Scheme != "https" {
		t.Fatalf("validateURL scheme = %q, want https", validate.Scheme)
	}
	if err := ValidateOutboundURL(validate); err != nil {
		t.Fatalf("ValidateOutboundURL(validateURL): %v", err)
	}
	ws, err := url.Parse(wsURL)
	if err != nil {
		t.Fatalf("parse wsURL: %v", err)
	}
	if err := ValidateOutboundURL(ws); !errors.Is(err, errSSRFBlocked) {
		t.Fatalf("ValidateOutboundURL(wsURL) = %v, want errSSRFBlocked", err)
	}

	_, metaValidate, err := RealtimeEndpoint("http://169.254.169.254", protocol.TypeGeminiLive, "m")
	if err != nil {
		t.Fatalf("RealtimeEndpoint(): %v", err)
	}
	meta, err := url.Parse(metaValidate)
	if err != nil {
		t.Fatalf("parse metadata validateURL: %v", err)
	}
	withAllowPrivateUpstreams(t)
	if err := ValidateOutboundURL(meta); !errors.Is(err, errSSRFBlocked) {
		t.Fatalf("ValidateOutboundURL(metadata) = %v, want errSSRFBlocked under allow-private", err)
	}
	_, loopValidate, err := RealtimeEndpoint("http://127.0.0.1:1234", protocol.TypeOpenAIRealtime, "m")
	if err != nil {
		t.Fatalf("RealtimeEndpoint(): %v", err)
	}
	loop, err := url.Parse(loopValidate)
	if err != nil {
		t.Fatalf("parse loopback validateURL: %v", err)
	}
	if err := ValidateOutboundURL(loop); err != nil {
		t.Fatalf("ValidateOutboundURL(loopback) under allow-private: %v", err)
	}
}

// TestDialRealtime_SSRFSafeDialContext 覆盖评审交接项：实时端点主机在拨号层
// 重解析后的策略（严格拒绝回环、放行后可连、永久拒绝集恒拦截）。
func TestDialRealtime_SSRFSafeDialContext(t *testing.T) {
	SetAllowPrivateUpstreams(false)
	t.Cleanup(func() { SetAllowPrivateUpstreams(false) })

	handshakes := make(chan realtimeHandshake, 4)
	base := startRealtimeWSServer(t, handshakes, nil)
	_, validateURL, err := RealtimeEndpoint(base, protocol.TypeOpenAIRealtime, "m")
	if err != nil {
		t.Fatalf("RealtimeEndpoint(): %v", err)
	}
	u, err := url.Parse(validateURL)
	if err != nil {
		t.Fatalf("parse validateURL: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := SSRFSafeDialContext(ctx, "tcp", u.Host)
	if conn != nil {
		_ = conn.Close()
	}
	if err == nil || !errors.Is(err, errSSRFBlocked) {
		t.Fatalf("strict dial error = %v, want errSSRFBlocked", err)
	}

	withAllowPrivateUpstreams(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	conn, err = SSRFSafeDialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("allowed dial: %v", err)
	}
	_ = conn.Close()

	conn, err = SSRFSafeDialContext(ctx, "tcp", "169.254.169.254:80")
	if conn != nil {
		_ = conn.Close()
	}
	if err == nil || !errors.Is(err, errSSRFBlocked) {
		t.Fatalf("metadata dial error = %v, want errSSRFBlocked", err)
	}
}

// TestDialRealtime_ReadLimit 校验拨号选项（Timeout 0 / ErrUseLastResponse / SSRF Transport）
// 与两侧显式读限制生效。
func TestDialRealtime_ReadLimit(t *testing.T) {
	withAllowPrivateUpstreams(t)
	oldLimit := RealtimeMaxMessageBytes
	RealtimeMaxMessageBytes = 1024
	t.Cleanup(func() { RealtimeMaxMessageBytes = oldLimit })

	opts := realtimeDialOptions(http.Header{})
	if opts.HTTPClient.Timeout != 0 {
		t.Fatalf("HTTPClient.Timeout = %v, want 0", opts.HTTPClient.Timeout)
	}
	if opts.HTTPClient.Transport != SSRFSafeTransport() {
		t.Fatal("HTTPClient.Transport is not the shared SSRF-safe transport")
	}
	if err := opts.HTTPClient.CheckRedirect(&http.Request{URL: &url.URL{Scheme: "http"}}, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect() = %v, want http.ErrUseLastResponse", err)
	}

	conns := make(chan *websocket.Conn, 4)
	handshakes := make(chan realtimeHandshake, 4)
	base := startRealtimeWSServer(t, handshakes, func(c *websocket.Conn) {
		c.SetReadLimit(RealtimeMaxMessageBytes)
		conns <- c
	})
	writeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	big := []byte(strings.Repeat("x", int(RealtimeMaxMessageBytes)+64))

	// 上游侧写入超 16 MiB 等价的帧：拨号返回的连接应因读限制报 ErrMessageTooBig。
	up, err := DialRealtime(context.Background(), realtimeResolved(base, "m", "key", nil), protocol.TypeOpenAIRealtime)
	if err != nil {
		t.Fatalf("DialRealtime(): %v", err)
	}
	t.Cleanup(func() { _ = up.CloseNow() })
	server := <-conns
	t.Cleanup(func() { _ = server.CloseNow() })
	if err := server.Write(writeCtx, websocket.MessageText, big); err != nil {
		t.Fatalf("server write: %v", err)
	}
	_, _, err = up.Read(writeCtx)
	if !errors.Is(err, websocket.ErrMessageTooBig) {
		t.Fatalf("client read error = %v, want websocket.ErrMessageTooBig", err)
	}

	// 另一侧同样设了读限制：客户端写入超限帧应被假上游以 1009 关闭。
	up2, err := DialRealtime(context.Background(), realtimeResolved(base, "m", "key", nil), protocol.TypeGeminiLive)
	if err != nil {
		t.Fatalf("DialRealtime(): %v", err)
	}
	t.Cleanup(func() { _ = up2.CloseNow() })
	server2 := <-conns
	t.Cleanup(func() { _ = server2.CloseNow() })
	if err := up2.Write(writeCtx, websocket.MessageText, big); err != nil {
		t.Fatalf("client write: %v", err)
	}
	_, _, err = server2.Read(writeCtx)
	if !errors.Is(err, websocket.ErrMessageTooBig) {
		t.Fatalf("server read error = %v, want websocket.ErrMessageTooBig", err)
	}
}

// TestDialRealtime_HandshakeContext 校验握手 ctx 从调用方 ctx 派生 15s 超时：
// 调用方取消可立即终止握手；成功返回时的 defer cancel() 不影响已升级连接，
// 会话 ctx 由调用方（后续入口/会话层）持有到会话结束。
func TestDialRealtime_HandshakeContext(t *testing.T) {
	withAllowPrivateUpstreams(t)
	oldTimeout := RealtimeUpstreamDialTimeout
	RealtimeUpstreamDialTimeout = 2 * time.Second
	t.Cleanup(func() { RealtimeUpstreamDialTimeout = oldTimeout })

	// 调用方取消：不得丢弃取消信号，握手应在 15s 握手超时前立刻结束。
	release := make(chan struct{})
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	t.Cleanup(func() {
		close(release)
		blocked.Close()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelTimer := time.AfterFunc(50*time.Millisecond, cancel)
	defer cancelTimer.Stop()
	start := time.Now()
	_, err := DialRealtime(ctx, realtimeResolved(blocked.URL, "m", "key", nil), protocol.TypeOpenAIRealtime)
	if err == nil {
		t.Fatal("DialRealtime() = nil error with cancelled caller ctx")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("dial error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("dial took %v after caller cancel, want under 1s (handshake timeout 2s)", elapsed)
	}

	// 成功后握手 ctx 已被 defer cancel()，101 升级的连接仍可读写。
	conns := make(chan *websocket.Conn, 2)
	handshakes := make(chan realtimeHandshake, 2)
	base := startRealtimeWSServer(t, handshakes, func(c *websocket.Conn) { conns <- c })
	conn, err := DialRealtime(context.Background(), realtimeResolved(base, "m", "key", nil), protocol.TypeGeminiLive)
	if err != nil {
		t.Fatalf("DialRealtime(): %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	server := <-conns
	t.Cleanup(func() { _ = server.CloseNow() })
	frameCtx, frameCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer frameCancel()
	if err := conn.Write(frameCtx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatalf("write after dial: %v", err)
	}
	_, got, err := server.Read(frameCtx)
	if err != nil {
		t.Fatalf("read after dial: %v", err)
	}
	if string(got) != "ping" {
		t.Fatalf("frame = %q, want ping", got)
	}
}
