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

// 本文件覆盖优雅停机时关闭 hijack 连接的语义：
//   - Close 终止在途 tunnel（客户端与上游连接）与 inspect 会话，且可重复调用；
//   - http.Server.Shutdown 经 RegisterOnShutdown 回调关闭 hijacked 连接；
//   - 正常结束的 tunnel/inspect 会话会注销连接，不遗留登记。

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// forwardTrackedConnCount 读取代理当前登记的在途连接数（白盒断言）。
func forwardTrackedConnCount(fp *ForwardProxy) int {
	fp.connsMu.Lock()
	defer fp.connsMu.Unlock()
	return len(fp.conns)
}

// waitForwardTrackedConnCount 等待在途连接数达到预期。
func waitForwardTrackedConnCount(t *testing.T, fp *ForwardProxy, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		got := forwardTrackedConnCount(fp)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("tracked connections = %d, want %d", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// newForwardEchoListener 启动 TCP echo 监听，供 tunnel 用例作为上游。
func newForwardEchoListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(c)
		}
	}()
	return ln
}

// newForwardTunnelEnv 创建把 tunnel 拨号指向 echo 监听的夹具。
func newForwardTunnelEnv(t *testing.T, echoAddr string) *forwardProxyEnv {
	t.Helper()
	return newForwardProxyEnvWithSetup(t, nil, nil, 0, func(fp *ForwardProxy) {
		fp.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return net.DialTimeout("tcp", echoAddr, 2*time.Second)
		}
	})
}

// assertForwardTunnelEcho 经已建立的 tunnel 写入并读回载荷，确认隧道可用。
func assertForwardTunnelEcho(t *testing.T, rc *forwardRawConn) {
	t.Helper()
	if _, err := rc.conn.Write([]byte("ping-through-tunnel")); err != nil {
		t.Fatalf("write tunnel payload: %v", err)
	}
	_ = rc.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len("ping-through-tunnel"))
	if _, err := io.ReadFull(rc.br, got); err != nil {
		t.Fatalf("read echo payload: %v", err)
	}
	if string(got) != "ping-through-tunnel" {
		t.Fatalf("echo payload = %q, want ping-through-tunnel", got)
	}
}

// tlsConnForForwardInspect 在已回 200 的 CONNECT 连接上完成内层 TLS 握手。
func tlsConnForForwardInspect(t *testing.T, rc *forwardRawConn, host string) *tls.Conn {
	t.Helper()
	tlsConn := tls.Client(&rawBufferedConn{Conn: rc.conn, br: rc.br}, &tls.Config{
		InsecureSkipVerify: true,
		ServerName:         host,
		MinVersion:         tls.VersionTLS12,
		NextProtos:         []string{"http/1.1"},
	})
	t.Cleanup(func() { _ = tlsConn.Close() })
	_ = tlsConn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("inner TLS handshake: %v", err)
	}
	return tlsConn
}

// assertForwardConnectionClosed 断言客户端连接在超时前观察到关闭，而不是继续存活。
func assertForwardConnectionClosed(t *testing.T, conn net.Conn, read func([]byte) (int, error)) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var buf [1]byte
	if _, err := read(buf[:]); err == nil {
		t.Fatal("connection still open after proxy Close")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("timed out waiting for connection to close after proxy Close")
	}
}

func TestForwardProxy_CloseTerminatesTunnel(t *testing.T) {
	echoLn := newForwardEchoListener(t)
	env := newForwardTunnelEnv(t, echoLn.Addr().String())

	rc := dialProxyRaw(t, env.proxyAddr)
	resp := rc.sendConnect(t, "tunnel.test:443", forwardBasicAuth("alice", env.token))
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("CONNECT tunnel status = %d, want 200 (body=%s)", resp.StatusCode, body)
	}
	assertForwardTunnelEcho(t, rc)
	waitForwardTrackedConnCount(t, env.fp, 2, 2*time.Second)

	env.fp.Close()
	env.fp.Close() // 幂等
	assertForwardConnectionClosed(t, rc.conn, rc.br.Read)
	waitForwardTrackedConnCount(t, env.fp, 0, 2*time.Second)
}

func TestForwardProxy_CloseTerminatesInspect(t *testing.T) {
	env := newForwardProxyEnv(t, nil, nil, 0)

	rc := dialProxyRaw(t, env.proxyAddr)
	resp := rc.sendConnect(t, "api.anthropic.com:443", forwardBasicAuth("alice", env.token))
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("CONNECT inspect status = %d, want 200 (body=%s)", resp.StatusCode, body)
	}
	tlsConn := tlsConnForForwardInspect(t, rc, "api.anthropic.com")
	if _, err := tlsConn.Write([]byte("GET /v1/models HTTP/1.1\r\nHost: api.anthropic.com\r\n\r\n")); err != nil {
		t.Fatalf("write inner request: %v", err)
	}
	innerResp, err := http.ReadResponse(bufio.NewReader(tlsConn), &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read inner response: %v", err)
	}
	if _, err := io.Copy(io.Discard, innerResp.Body); err != nil {
		_ = innerResp.Body.Close()
		t.Fatalf("read inner body: %v", err)
	}
	_ = innerResp.Body.Close()
	if innerResp.StatusCode != http.StatusOK {
		t.Fatalf("inner status = %d, want 200", innerResp.StatusCode)
	}
	waitForwardTrackedConnCount(t, env.fp, 1, 2*time.Second)

	env.fp.Close()
	waitForwardTrackedConnCount(t, env.fp, 0, 2*time.Second)
	assertForwardConnectionClosed(t, tlsConn, tlsConn.Read)
}

func TestForwardProxy_TracksConnectionLifecycle(t *testing.T) {
	t.Run("tunnel", func(t *testing.T) {
		echoLn := newForwardEchoListener(t)
		env := newForwardTunnelEnv(t, echoLn.Addr().String())
		rc := dialProxyRaw(t, env.proxyAddr)
		resp := rc.sendConnect(t, "tunnel.test:443", forwardBasicAuth("alice", env.token))
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("CONNECT tunnel status = %d, want 200 (body=%s)", resp.StatusCode, body)
		}
		assertForwardTunnelEcho(t, rc)
		waitForwardTrackedConnCount(t, env.fp, 2, 2*time.Second)
		_ = rc.conn.Close()
		waitForwardTrackedConnCount(t, env.fp, 0, 2*time.Second)
	})

	t.Run("inspect", func(t *testing.T) {
		env := newForwardProxyEnv(t, nil, nil, 0)
		rc := dialProxyRaw(t, env.proxyAddr)
		resp := rc.sendConnect(t, "api.anthropic.com:443", forwardBasicAuth("alice", env.token))
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("CONNECT inspect status = %d, want 200 (body=%s)", resp.StatusCode, body)
		}
		tlsConn := tlsConnForForwardInspect(t, rc, "api.anthropic.com")
		waitForwardTrackedConnCount(t, env.fp, 1, 2*time.Second)
		_ = tlsConn.Close()
		waitForwardTrackedConnCount(t, env.fp, 0, 2*time.Second)
	})
}

func TestForwardProxy_ShutdownClosesHijackedConnections(t *testing.T) {
	echoLn := newForwardEchoListener(t)
	env := newForwardTunnelEnv(t, echoLn.Addr().String())
	env.proxySrv.Config.RegisterOnShutdown(env.fp.Close)

	rc := dialProxyRaw(t, env.proxyAddr)
	resp := rc.sendConnect(t, "tunnel.test:443", forwardBasicAuth("alice", env.token))
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("CONNECT tunnel status = %d, want 200 (body=%s)", resp.StatusCode, body)
	}
	assertForwardTunnelEcho(t, rc)
	waitForwardTrackedConnCount(t, env.fp, 2, 2*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := env.proxySrv.Config.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	assertForwardConnectionClosed(t, rc.conn, rc.br.Read)
	waitForwardTrackedConnCount(t, env.fp, 0, 2*time.Second)
}
