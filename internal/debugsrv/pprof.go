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

// Package debugsrv 提供仅绑定回环 IP 地址的 pprof 调试 HTTP 服务。
// 服务使用独立 ServeMux，只暴露 /debug/pprof/ 下的分析端点，不影响主服务路由。
package debugsrv

import (
	"context"
	"fmt"
	"net"
	"net/http"
	pprof "net/http/pprof"
	"strconv"
	"time"
)

// ValidateAddr 校验 pprof 监听地址：空串表示关闭；非空必须是回环 IP 字面量加 0..65535 端口。
func ValidateAddr(raw string) error {
	if raw == "" {
		return nil
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil {
		return fmt.Errorf("debug address %q must be in host:port form: %w", raw, err)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("debug address host %q must be an IP literal (loopback only)", host)
	}
	if !ip.IsLoopback() {
		return fmt.Errorf("debug address host %q must be a loopback IP address", host)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("debug address port %q must be an integer between 0 and 65535", portStr)
	}
	return nil
}

// Server 是独立的 pprof 调试 HTTP 服务。
type Server struct {
	srv  *http.Server
	addr string
}

// Start 在回环地址上同步监听并后台启动 pprof 服务；rawAddr 为空时返回 (nil, nil)。
func Start(rawAddr string) (*Server, error) {
	if rawAddr == "" {
		return nil, nil
	}
	if err := ValidateAddr(rawAddr); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", rawAddr)
	if err != nil {
		return nil, fmt.Errorf("listen on %q: %w", rawAddr, err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("POST /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	return &Server{srv: srv, addr: ln.Addr().String()}, nil
}

// Addr 返回实际监听地址；nil 接收者返回空串。
func (s *Server) Addr() string {
	if s == nil {
		return ""
	}
	return s.addr
}

// Shutdown 优雅关闭调试服务；nil 接收者直接返回 nil。
// 若优雅关闭因超时等原因失败（例如仍在采样或长连接未释放），回退强制关闭连接并视为正常退出，避免阻塞进程退出。
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if err := s.srv.Shutdown(ctx); err != nil {
		_ = s.srv.Close()
		return nil
	}
	return nil
}
