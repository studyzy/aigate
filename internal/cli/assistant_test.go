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

package cli_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/cli"
)

// TestAssistantCommandsAndHelp 覆盖 assistant 资源的命令注册与子组帮助：
// 资源级列出 config / sessions / approvals，子组 Usage 列出各自动作；
// 缺动作或未知动作在本地退出 2 且不发请求。
func TestAssistantCommandsAndHelp(t *testing.T) {
	top := runCLI(t, "assistant", "--help")
	if top.code != 0 {
		t.Fatalf("assistant --help 退出码 = %d，期望 0 (stderr=%q)", top.code, top.stderr)
	}
	for _, name := range []string{"config", "sessions", "approvals"} {
		if !strings.Contains(top.stdout, name) {
			t.Errorf("assistant --help 缺少子命令 %q: %q", name, top.stdout)
		}
	}
	cases := []struct {
		args []string
		want []string
	}{
		{args: []string{"assistant", "config", "--help"}, want: []string{"get", "set"}},
		{args: []string{"assistant", "sessions", "--help"}, want: []string{"list", "create", "get", "update", "delete", "messages", "stream", "cancel"}},
		{args: []string{"assistant", "approvals", "--help"}, want: []string{"decision"}},
	}
	for _, tc := range cases {
		got := runCLI(t, tc.args...)
		if got.code != 0 {
			t.Fatalf("%q 退出码 = %d，期望 0 (stderr=%q)", tc.args, got.code, got.stderr)
		}
		for _, w := range tc.want {
			if !strings.Contains(got.stdout, w) {
				t.Errorf("%q 帮助缺少动作 %q: %q", tc.args, w, got.stdout)
			}
		}
	}

	srv, hits := newMockServer(t)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing action", []string{"assistant", "sessions"}, "missing assistant sessions action"},
		{"unknown action", []string{"assistant", "sessions", "bogus"}, "unknown assistant sessions action"},
		{"unknown command", []string{"assistant", "bogus"}, "unknown command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runCLI(t, append([]string{"--url", srv.URL}, tc.args...)...)
			if got.code != 2 {
				t.Fatalf("退出码 = %d，期望 2 (stdout=%q stderr=%q)", got.code, got.stdout, got.stderr)
			}
			if !strings.Contains(got.stderr, tc.want) {
				t.Fatalf("stderr = %q，期望含 %q", got.stderr, tc.want)
			}
		})
	}
	if *hits != 0 {
		t.Fatalf("本地校验失败不应发出请求，实际 %d 次", *hits)
	}
}

// TestAssistantCommandRequests 表驱动断言 config / sessions / approvals 各动作的
// 真实请求方法、路径（含任意字符串 id）、请求体、Content-Type 与管理面令牌，
// 并验证 2xx 响应体原样输出。
func TestAssistantCommandRequests(t *testing.T) {
	runCommandCases(t, []commandCase{
		{
			name:       "config get",
			args:       []string{"assistant", "config", "get"},
			wantMethod: http.MethodGet,
			wantPath:   "/admin/assistant/config",
		},
		{
			name:       "config set",
			args:       []string{"assistant", "config", "set", "--data", `{"enabled":true,"service_model_id":3}`},
			wantMethod: http.MethodPut,
			wantPath:   "/admin/assistant/config",
			wantBody:   []byte(`{"enabled":true,"service_model_id":3}`),
		},
		{
			name:       "sessions create",
			args:       []string{"assistant", "sessions", "create", "--data", `{"title":"t","mode":"manual"}`},
			wantMethod: http.MethodPost,
			wantPath:   "/admin/assistant/sessions",
			wantBody:   []byte(`{"title":"t","mode":"manual"}`),
		},
		{
			name:       "sessions get string id",
			args:       []string{"assistant", "sessions", "get", "--id", "sess-9f2a"},
			wantMethod: http.MethodGet,
			wantPath:   "/admin/assistant/sessions/sess-9f2a",
		},
		{
			name:       "sessions update string id",
			args:       []string{"assistant", "sessions", "update", "--id", "sess-9f2a", "--data", `{"title":"new"}`},
			wantMethod: http.MethodPut,
			wantPath:   "/admin/assistant/sessions/sess-9f2a",
			wantBody:   []byte(`{"title":"new"}`),
		},
		{
			name:       "sessions delete string id",
			args:       []string{"assistant", "sessions", "delete", "--id", "sess-9f2a"},
			wantMethod: http.MethodDelete,
			wantPath:   "/admin/assistant/sessions/sess-9f2a",
		},
		{
			name:       "sessions messages string id",
			args:       []string{"assistant", "sessions", "messages", "--id", "sess-9f2a", "--data", `{"content":"hello"}`},
			wantMethod: http.MethodPost,
			wantPath:   "/admin/assistant/sessions/sess-9f2a/messages",
			wantBody:   []byte(`{"content":"hello"}`),
		},
		{
			name:       "sessions stream string id",
			args:       []string{"assistant", "sessions", "stream", "--id", "sess-9f2a"},
			wantMethod: http.MethodGet,
			wantPath:   "/admin/assistant/sessions/sess-9f2a/stream",
		},
		{
			name:       "sessions cancel string id",
			args:       []string{"assistant", "sessions", "cancel", "--id", "sess-9f2a"},
			wantMethod: http.MethodPost,
			wantPath:   "/admin/assistant/sessions/sess-9f2a/cancel",
		},
		{
			name:       "approvals decision string id",
			args:       []string{"assistant", "approvals", "decision", "--id", "appr-7c1", "--data", `{"approve":true,"reason":"ok","secrets":{"password":"x"}}`},
			wantMethod: http.MethodPost,
			wantPath:   "/admin/assistant/approvals/appr-7c1/decision",
			wantBody:   []byte(`{"approve":true,"reason":"ok","secrets":{"password":"x"}}`),
		},
	})
}

// TestAssistantSessionsListQuery 覆盖 sessions list 的 --page / --page-size query
// 透传（连字符转下划线）；未知 flag 本地退出 2 且不发请求。
func TestAssistantSessionsListQuery(t *testing.T) {
	reqCh := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reqCh <- r.URL.RawQuery:
		default:
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"sessions":[],"total":0,"page":2,"page_size":20}`))
	}))
	t.Cleanup(srv.Close)

	got := runCLI(t, "--url", srv.URL, "assistant", "sessions", "list", "--page", "2", "--page-size", "20")
	if got.code != 0 {
		t.Fatalf("退出码 = %d，期望 0 (stderr=%q)", got.code, got.stderr)
	}
	select {
	case raw := <-reqCh:
		if raw != "page=2&page_size=20" {
			t.Fatalf("RawQuery = %q，期望 page=2&page_size=20", raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到 sessions list 请求")
	}

	srv2, hits := newMockServer(t)
	bad := runCLI(t, "--url", srv2.URL, "assistant", "sessions", "list", "--bogus", "1")
	if bad.code != 2 {
		t.Fatalf("未知 flag 退出码 = %d，期望 2 (stderr=%q)", bad.code, bad.stderr)
	}
	if *hits != 0 {
		t.Fatalf("未知 flag 不应发出请求，实际 %d 次", *hits)
	}
}

// TestAssistantMessagesAccepted 覆盖 messages 返回 202 时原样输出 JSON 并退出 0。
func TestAssistantMessagesAccepted(t *testing.T) {
	respBody := []byte(`{"run_id":"run_1","mode":"manual"}`)
	srv, ch := newRecordingServer(t, http.StatusAccepted, respBody)
	got := runCLI(t, "--url", srv.URL, "assistant", "sessions", "messages",
		"--id", "sess-9f2a", "--data", `{"content":"hello"}`)
	if got.code != 0 {
		t.Fatalf("退出码 = %d，期望 0 (stdout=%q stderr=%q)", got.code, got.stdout, got.stderr)
	}
	if got.stdout != string(respBody) {
		t.Fatalf("stdout = %q，期望原样 %q", got.stdout, respBody)
	}
	if got.stderr != "" {
		t.Fatalf("成功时 stderr 应为空，实际 %q", got.stderr)
	}
	rec := recvRecorded(t, ch)
	if rec.method != http.MethodPost || rec.path != "/admin/assistant/sessions/sess-9f2a/messages" {
		t.Fatalf("实际请求 = %s %s，期望 POST /admin/assistant/sessions/sess-9f2a/messages", rec.method, rec.path)
	}
	if rec.auth != adminAuth {
		t.Fatalf("Authorization = %q，期望 %q", rec.auth, adminAuth)
	}
}

// TestAssistantStreamErrorExitCodes 覆盖流式命令的非 2xx 退出码与错误信息：
// 401→3、409→4，stdout 为空、错误 message 写 stderr。
func TestAssistantStreamErrorExitCodes(t *testing.T) {
	cases := []struct {
		requestStatus int
		wantCode      int
		wantStderr    string
	}{
		{http.StatusUnauthorized, 3, "missing or invalid bearer token"},
		{http.StatusConflict, 4, "assistant session has no active run"},
	}
	for _, tc := range cases {
		respBody := []byte(`{"error":{"message":"` + tc.wantStderr + `","type":"error","code":` +
			strconv.Itoa(tc.requestStatus) + `}}`)
		srv, _ := newRecordingServer(t, tc.requestStatus, respBody)
		got := runCLI(t, "--url", srv.URL, "assistant", "sessions", "stream", "--id", "sess-9f2a")
		if got.code != tc.wantCode {
			t.Fatalf("status=%d 退出码 = %d，期望 %d (stdout=%q stderr=%q)",
				tc.requestStatus, got.code, tc.wantCode, got.stdout, got.stderr)
		}
		if got.stdout != "" {
			t.Fatalf("非 2xx stdout 应为空，实际 %q", got.stdout)
		}
		if !strings.Contains(got.stderr, tc.wantStderr) {
			t.Fatalf("stderr = %q，期望含 %q", got.stderr, tc.wantStderr)
		}
	}
}

// TestAssistantStringIDValidation 覆盖字符串路径段校验：缺 --id、含 / 的非法
// --id 在本地退出 2 且不发请求；非字符串路径段的命令仍拒绝非整数 --id。
func TestAssistantStringIDValidation(t *testing.T) {
	srv, hits := newMockServer(t)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"get missing id", []string{"assistant", "sessions", "get"}, "missing required --id"},
		{"get slash id", []string{"assistant", "sessions", "get", "--id", "a/b"}, "must be a single path segment"},
		{"messages missing id", []string{"assistant", "sessions", "messages", "--data", `{"content":"x"}`}, "missing required --id"},
		{"stream missing id", []string{"assistant", "sessions", "stream"}, "missing required --id"},
		{"decision missing id", []string{"assistant", "approvals", "decision", "--data", `{"approve":true}`}, "missing required --id"},
		{"config rejects non-integer id", []string{"assistant", "config", "set", "--id", "abc"}, "invalid --id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runCLI(t, append([]string{"--url", srv.URL}, tc.args...)...)
			if got.code != 2 {
				t.Fatalf("退出码 = %d，期望 2 (stdout=%q stderr=%q)", got.code, got.stdout, got.stderr)
			}
			if !strings.Contains(got.stderr, tc.want) {
				t.Fatalf("stderr = %q，期望含 %q", got.stderr, tc.want)
			}
		})
	}
	if *hits != 0 {
		t.Fatalf("本地校验失败不应发出请求，实际 %d 次", *hits)
	}
}

// streamWriter 记录 stdout 字节，并在累计看到两帧 message_delta 时关闭 ready，
// 供测试确认流式输出是逐块到达（而非等服务端结束后一次性输出）。
type streamWriter struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	ready chan struct{}
	once  sync.Once
}

func newStreamWriter() *streamWriter {
	return &streamWriter{ready: make(chan struct{})}
}

func (s *streamWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.buf.Write(p)
	frames := bytes.Count(s.buf.Bytes(), []byte("event: message_delta"))
	s.mu.Unlock()
	if frames >= 2 {
		s.once.Do(func() { close(s.ready) })
	}
	return len(p), nil
}

func (s *streamWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// TestAssistantStreamProgressiveAndCancel 覆盖 stream 命令：服务端持续流式输出时，
// 两帧在服务端关闭前即已逐块写到 stdout；--after 原样透传为 query；收到中断信号
// 后请求上下文取消、命令退出 0，stderr 不输出错误。
func TestAssistantStreamProgressiveAndCancel(t *testing.T) {
	frame1 := "id: 1\nevent: message_delta\ndata: {\"id\":1,\"type\":\"message_delta\",\"payload\":{\"content\":\"a\"}}\n\n"
	frame2 := "id: 2\nevent: message_delta\ndata: {\"id\":2,\"type\":\"message_delta\",\"payload\":{\"content\":\"b\"}}\n\n"
	type streamReq struct {
		path  string
		query string
		auth  string
	}
	reqCh := make(chan streamReq, 1)
	handlerDone := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCh <- streamReq{path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization")}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, frame1)
		flusher.Flush()
		_, _ = io.WriteString(w, frame2)
		flusher.Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
		close(handlerDone)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	stdout := newStreamWriter()
	var stderr bytes.Buffer
	env := defaultEnv()
	codeCh := make(chan int, 1)
	go func() {
		codeCh <- cli.Run([]string{
			"--url", srv.URL,
			"assistant", "sessions", "stream", "--id", "sess-abc", "--after", "3",
		}, strings.NewReader(""), stdout, &stderr, func(k string) string { return env[k] })
	}()

	select {
	case <-stdout.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("超时：服务端仍在流式阶段时未读到两帧输出")
	}
	select {
	case req := <-reqCh:
		if req.path != "/admin/assistant/sessions/sess-abc/stream" {
			t.Fatalf("请求路径 = %q", req.path)
		}
		if req.query != "after=3" {
			t.Fatalf("查询参数 = %q，期望 after=3", req.query)
		}
		if req.auth != adminAuth {
			t.Fatalf("Authorization = %q，期望 %q", req.auth, adminAuth)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到 stream 请求")
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatalf("发送 SIGINT 失败：%v", err)
	}
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("信号取消后退出码 = %d，期望 0 (stderr=%q)", code, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("超时：信号取消后 stream 命令未返回")
	}
	if stderr.String() != "" {
		t.Fatalf("信号取消后 stderr 应为空，实际 %q", stderr.String())
	}
	if got := stdout.String(); !strings.Contains(got, frame1) || !strings.Contains(got, frame2) {
		t.Fatalf("stdout = %q，期望包含两帧原始 SSE", got)
	}
	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("超时：服务端请求上下文未被取消")
	}
}

// TestAssistantStreamDone 覆盖服务端写完 done 后关闭连接（EOF）时命令退出 0 且输出
// 原样 SSE 内容。
func TestAssistantStreamDone(t *testing.T) {
	goOn := "id: 1\nevent: message_delta\ndata: {\"id\":1,\"type\":\"message_delta\",\"payload\":{\"content\":\"a\"}}\n\n" +
		"id: 2\nevent: done\ndata: {\"id\":2,\"type\":\"done\",\"payload\":{\"status\":\"completed\"}}\n\n"
	srv, ch := newRecordingServer(t, http.StatusOK, []byte(goOn))
	got := runCLI(t, "--url", srv.URL, "assistant", "sessions", "stream", "--id", "sess-9f2a")
	if got.code != 0 {
		t.Fatalf("退出码 = %d，期望 0 (stderr=%q)", got.code, got.stderr)
	}
	if got.stdout != goOn {
		t.Fatalf("stdout = %q，期望原样 %q", got.stdout, goOn)
	}
	rec := recvRecorded(t, ch)
	if rec.method != http.MethodGet || rec.path != "/admin/assistant/sessions/sess-9f2a/stream" {
		t.Fatalf("实际请求 = %s %s", rec.method, rec.path)
	}
}
