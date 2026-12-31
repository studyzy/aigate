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

package callback

// 边缘采集中间件的安全边界白盒测试：读截止时间、请求体读错误回放、响应先掩码后截断。

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/piimask"
)

// deadlineWriter 记录底层连接读截止时间的设置/清除序列。
type deadlineWriter struct {
	*httptest.ResponseRecorder
	mu        sync.Mutex
	deadlines []time.Time
}

func (w *deadlineWriter) SetReadDeadline(t time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadlines = append(w.deadlines, t)
	return nil
}

func (w *deadlineWriter) snapshot() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Time(nil), w.deadlines...)
}

// observingBody 在第一次 Read 时回调，用于确认截止时间先于正文读取生效。
type observingBody struct {
	*strings.Reader
	onRead func()
}

func (b *observingBody) Read(p []byte) (int, error) {
	if b.onRead != nil {
		b.onRead()
		b.onRead = nil
	}
	return b.Reader.Read(p)
}

func (*observingBody) Close() error { return nil }

// TestMiddlewareBoundsCaptureReadDeadline：采集发生在鉴权/限流之前，必须给这次读加
// 截止时间，读完立即清除，不能让未鉴权客户端靠滴灌正文无限期占用请求 goroutine。
func TestMiddlewareBoundsCaptureReadDeadline(t *testing.T) {
	var readDeadlineSeen bool
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	body := &observingBody{Reader: strings.NewReader(`{"model":"m"}`)}
	body.onRead = func() {
		ds := w.snapshot()
		readDeadlineSeen = len(ds) == 1 && !ds[0].IsZero() && ds[0].Before(time.Now().Add(captureReadTimeout+time.Second))
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Body = body
	var deadlineAtHandler []time.Time
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		deadlineAtHandler = w.snapshot()
		_, _ = io.ReadAll(r.Body)
		Observe(r.Context(), Facts{APIKeyID: 1})
	})

	Middleware(next, &captureSink{}).ServeHTTP(w, req)

	if !readDeadlineSeen {
		t.Fatal("读取请求体前缀之前应设置读截止时间")
	}
	if len(deadlineAtHandler) != 2 || !deadlineAtHandler[1].IsZero() {
		t.Fatalf("next 执行前应已清除读截止时间，实得 %v", deadlineAtHandler)
	}
	if got := w.snapshot(); len(got) != 2 || got[0].IsZero() || !got[1].IsZero() {
		t.Errorf("截止时间序列 = %v，want [未来的截止时间, 零值]", got)
	}
}

// errorBody 在第一次 Read 返回部分字节与错误，随后按 net/http 的 sawEOF 语义
// 返回 io.EOF：正是「错误被吞掉后下游会看到干净 EOF」的场景。
type errorBody struct {
	data []byte
	err  error
	sent bool
}

func (b *errorBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, b.data), b.err
	}
	return 0, io.EOF
}

func (*errorBody) Close() error { return nil }

// TestMiddlewareReplaysBodyReadError：采集阶段读错误必须原样出现在拼回的 body 末尾，
// 不能让下游把「截断 + 错误」当成干净的 EOF。
func TestMiddlewareReplaysBodyReadError(t *testing.T) {
	errBoom := errors.New("injected body read failure")
	payload := []byte(`{"model":"m","messages":[]}`)
	var (
		got     []byte
		readErr error
	)
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, readErr = io.ReadAll(r.Body)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Body = &errorBody{data: payload, err: errBoom}

	Middleware(next, &captureSink{}).ServeHTTP(httptest.NewRecorder(), req)

	if !errors.Is(readErr, errBoom) {
		t.Fatalf("下游读错误 = %v，want %v（错误不得被吞掉）", readErr, errBoom)
	}
	if string(got) != string(payload) {
		t.Errorf("下游读到的前缀 = %q，want %q", got, payload)
	}
}

// TestReplayCapturedBodyPropagatesReadError：原始 body 在采集错误后已标 sawEOF 时，
// 拼回的字节流必须在末尾重现该错误，而不是干净的 io.EOF。
func TestReplayCapturedBodyPropagatesReadError(t *testing.T) {
	errBoom := errors.New("injected body read failure")
	body := replayCapturedBody([]byte("pre"), io.NopCloser(strings.NewReader("tail")), errBoom)
	got, err := io.ReadAll(body)
	if !errors.Is(err, errBoom) {
		t.Fatalf("拼回 body 读错误 = %v, want %v", err, errBoom)
	}
	if string(got) != "pretail" {
		t.Errorf("拼回 body = %q, want %q", got, "pretail")
	}
}

// TestMiddlewareMasksPIIStraddlingResponseCap：响应先按上限+余量采集再统一掩码，
// 跨在 1 MiB 边界上的原文不得留下未掩码的前缀。
func TestMiddlewareMasksPIIStraddlingResponseCap(t *testing.T) {
	const secret = "PPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPPP"
	const lineHead = `data: {"choices":[{"index":0,"delta":{"content":"`
	const lineTail = `"}}]}` + "\n\n" + "data: [DONE]\n\n"
	// 原文起点落在上限前 40 字节：旧实现在此截断，Apply 只能看到不完整的前缀。
	body := lineHead + strings.Repeat("f", MaxCapturedBodyBytes-40-len(lineHead)) + secret + lineTail
	sink := &captureSink{}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rec := piimask.RecorderFrom(r.Context()); rec != nil {
			rec.Record(secret)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(body))
		Observe(r.Context(), Facts{APIKeyID: 1})
	})
	srv := httptest.NewServer(Middleware(next, sink))
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"stream":true}`))
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	e := sink.last(t)
	out := string(e.Output)
	if out == "" {
		t.Fatal("output 应能重建流式响应")
	}
	if strings.Contains(out, strings.Repeat("P", 40)) {
		t.Errorf("output 含跨边界原文的未掩码前缀：%.120s", out[max(0, len(out)-200):])
	}
	if !strings.Contains(out, piimask.Mask) {
		t.Errorf("output 应含掩码串，实得尾部 %.120s", out[max(0, len(out)-120):])
	}
	if !e.Truncated {
		t.Error("超限响应应标记 Truncated")
	}
}
