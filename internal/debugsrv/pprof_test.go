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

package debugsrv_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/debugsrv"
)

// TestValidateAddr 校验 pprof 监听地址只接受回环 IP 字面量，拒绝通配、域名与非法端口。
func TestValidateAddr(t *testing.T) {
	bad := []string{
		":6060", "0.0.0.0:6060", "[::]:6060", "localhost:6060", "192.168.1.5:6060",
		"127.0.0.1", "127.0.0.1:-1", "127.0.0.1:65536", "127.0.0.1:http", "not-an-addr",
	}
	for _, s := range bad {
		if err := debugsrv.ValidateAddr(s); err == nil {
			t.Errorf("ValidateAddr(%q) = nil, want error", s)
		}
	}
	for _, s := range []string{"", "127.0.0.1:0", "127.0.0.1:6060", "127.0.0.2:12345", "[::1]:6060"} {
		if err := debugsrv.ValidateAddr(s); err != nil {
			t.Errorf("ValidateAddr(%q) err = %v, want nil", s, err)
		}
	}
}

// TestServerServesPprofOnlyOnLoopback 验证 pprof 服务只挂载 /debug/pprof/ 路由且可优雅关闭。
func TestServerServesPprofOnlyOnLoopback(t *testing.T) {
	srv, err := debugsrv.Start("127.0.0.1:0")
	if err != nil {
		t.Fatalf("Start(127.0.0.1:0) err = %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	if srv.Addr() == "" {
		t.Fatal("srv.Addr() is empty, want allocated loopback address")
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + srv.Addr() + "/debug/pprof/cmdline")
	if err != nil {
		t.Fatalf("GET /debug/pprof/cmdline err = %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /debug/pprof/cmdline status = %d, want 200", resp.StatusCode)
	}

	resp, err = client.Get("http://" + srv.Addr() + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz err = %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /healthz status = %d, want 404", resp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown err = %v, want nil", err)
	}
	if _, err := client.Get(fmt.Sprintf("http://%s/debug/pprof/cmdline", srv.Addr())); err == nil {
		t.Fatal("GET after Shutdown succeeded, want connection error")
	}

	if err := (*debugsrv.Server)(nil).Shutdown(ctx); err != nil {
		t.Fatalf("nil Server.Shutdown err = %v, want nil", err)
	}
	if varSrv, err := debugsrv.Start(""); varSrv != nil || err != nil {
		t.Fatalf("Start(%q) = (%v, %v), want (nil, nil)", "", varSrv, err)
	}
}

// TestServerShutdownFallsBackToClose 验证存在未完成请求的连接时，Shutdown 超时后回退强制关闭并返回 nil。
func TestServerShutdownFallsBackToClose(t *testing.T) {
	srv, err := debugsrv.Start("127.0.0.1:0")
	if err != nil {
		t.Fatalf("Start(127.0.0.1:0) err = %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	// 发送不完整请求头，使连接一直处于活跃状态，优雅关闭在超时内无法完成。
	conn, err := net.Dial("tcp", srv.Addr())
	if err != nil {
		t.Fatalf("net.Dial err = %v", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("GET /debug/pprof/profile?seconds=5 HTTP/1.1\r\nHost: partial")); err != nil {
		t.Fatalf("conn.Write err = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown err = %v, want nil", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Shutdown took %v, want < 2s", elapsed)
	}

	client := &http.Client{Timeout: time.Second}
	if resp, err := client.Get("http://" + srv.Addr() + "/debug/pprof/cmdline"); err == nil {
		resp.Body.Close()
		t.Fatal("GET after Shutdown succeeded, want connection error")
	}
}
