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

package admin_test

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/tencentcloud/aigate/internal/admin"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/notify"
	"github.com/tencentcloud/aigate/internal/provider"
)

// providerSetAllowPrivateUpstreams 放开回环上游并确保用例结束后恢复严格模式。
func providerSetAllowPrivateUpstreams(t *testing.T) {
	t.Helper()
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(false) })
}

// fakeSMTPServer 是测试内的最小 SMTP 服务：仅支持 EHLO/HELO/MAIL/RCPT/DATA/QUIT，
// 监听 127.0.0.1 随机端口并记录收到的 DATA 内容（用于断言测试邮件真的发出）。
type fakeSMTPServer struct {
	addr string
	mu   sync.Mutex
	msgs []string
}

func startFakeSMTP(t *testing.T) *fakeSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake smtp listen: %v", err)
	}
	f := &fakeSMTPServer{addr: ln.Addr().String()}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serveConn(conn)
		}
	}()
	return f
}

func (f *fakeSMTPServer) port(t *testing.T) int {
	t.Helper()
	_, p, err := net.SplitHostPort(f.addr)
	if err != nil {
		t.Fatalf("split fake smtp addr %q: %v", f.addr, err)
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		t.Fatalf("parse fake smtp port %q: %v", p, err)
	}
	return port
}

func (f *fakeSMTPServer) messages() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.msgs))
	copy(out, f.msgs)
	return out
}

func (f *fakeSMTPServer) serveConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	write := func(s string) bool {
		_, err := conn.Write([]byte(s))
		return err == nil
	}
	if !write("220 localhost fake ESMTP\r\n") {
		return
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.ToUpper(strings.TrimRight(line, "\r\n"))
		switch {
		case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
			if !write("250 localhost\r\n") {
				return
			}
		case strings.HasPrefix(cmd, "MAIL FROM:"), strings.HasPrefix(cmd, "RCPT TO:"):
			if !write("250 OK\r\n") {
				return
			}
		case cmd == "DATA":
			if !write("354 End data with <CR><LF>.<CR><LF>\r\n") {
				return
			}
			var b strings.Builder
			for {
				dataLine, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if dataLine == ".\r\n" || dataLine == ".\n" {
					break
				}
				b.WriteString(dataLine)
			}
			f.mu.Lock()
			f.msgs = append(f.msgs, b.String())
			f.mu.Unlock()
			if !write("250 queued\r\n") {
				return
			}
		case cmd == "QUIT":
			_ = write("250 bye\r\n")
			return
		default:
			if !write("502 command not implemented\r\n") {
				return
			}
		}
	}
}

// TestTestEmailEndpoint 覆盖测试邮件接口的未配置、非法收件人、成功发送、
// 不写通知表、发送失败 502 与非 admin 403。
func TestTestEmailEndpoint(t *testing.T) {
	t.Run("not configured", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPost, "/admin/settings/test-email", token,
			map[string]any{"to": "x@example.com"})
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; msg != "smtp is not configured" {
			t.Errorf("error = %q, want smtp is not configured", msg)
		}
	})

	t.Run("invalid recipient", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		for _, to := range []string{"", "not-an-address", "x@example.com\r\nBcc: evil@example.com"} {
			status, body := doRequest(t, srv, http.MethodPost, "/admin/settings/test-email", token,
				map[string]any{"to": to})
			assertStatus(t, status, http.StatusBadRequest, body)
			if msg := decodeError(t, body).Error.Message; msg != "invalid email address" {
				t.Errorf("to=%q error = %q, want invalid email address", to, msg)
			}
		}
	})

	t.Run("sends email without writing notification", func(t *testing.T) {
		providerSetAllowPrivateUpstreams(t)
		fake := startFakeSMTP(t)
		srv, store, token := newAdminServerWithOpts(t, admin.WithSMTP(notify.SMTPConfig{
			Host: "localhost", Port: fake.port(t), From: "a@example.com", Security: "none",
		}))
		ctx := context.Background()

		status, body := doRequest(t, srv, http.MethodPost, "/admin/settings/test-email", token,
			map[string]any{"to": "x@example.com"})
		assertStatus(t, status, http.StatusOK, body)
		resp := mustDecode[map[string]bool](t, body)
		if !resp["ok"] {
			t.Errorf("response want {\"ok\":true}, got %s", body)
		}
		if msgs := fake.messages(); len(msgs) != 1 {
			t.Fatalf("fake smtp received %d messages, want 1", len(msgs))
		}

		admins, err := store.ListEnabledUsersByRole(ctx, model.RoleAdmin)
		if err != nil {
			t.Fatalf("ListEnabledUsersByRole: %v", err)
		}
		if len(admins) == 0 {
			t.Fatalf("no enabled admin user")
		}
		for _, u := range admins {
			rows, err := store.ListNotifications(ctx, u.ID, false, 10, 0)
			if err != nil {
				t.Fatalf("ListNotifications: %v", err)
			}
			if len(rows) != 0 {
				t.Errorf("test email must not write notifications, admin %d has %d rows", u.ID, len(rows))
			}
		}
	})

	t.Run("failed send returns 502", func(t *testing.T) {
		providerSetAllowPrivateUpstreams(t)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen closed port: %v", err)
		}
		closedPort := ln.Addr().(*net.TCPAddr).Port
		if err := ln.Close(); err != nil {
			t.Fatalf("close listener: %v", err)
		}

		srv, _, token := newAdminServerWithOpts(t, admin.WithSMTP(notify.SMTPConfig{
			Host: "localhost", Port: closedPort, From: "a@example.com", Security: "none",
		}))
		status, body := doRequest(t, srv, http.MethodPost, "/admin/settings/test-email", token,
			map[string]any{"to": "x@example.com"})
		assertStatus(t, status, http.StatusBadGateway, body)
		if msg := decodeError(t, body).Error.Message; msg != "failed to send test email" {
			t.Errorf("error = %q, want failed to send test email", msg)
		}
	})

	t.Run("non admin forbidden", func(t *testing.T) {
		srv, store, _ := newAdminServer(t)
		_, groupToken := seedUser(t, store, "group-admin", model.RoleGroupAdmin, true)
		status, body := doRequest(t, srv, http.MethodPost, "/admin/settings/test-email", groupToken,
			map[string]any{"to": "x@example.com"})
		assertStatus(t, status, http.StatusForbidden, body)
	})
}
