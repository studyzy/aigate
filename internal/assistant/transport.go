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

// 进程内模型传输：把 trpc-agent-go 的 openai 客户端请求直接路由到网关内层根 mux，
// 不经任何真实网络/回环地址。用 io.Pipe 把 ServeHTTP 的输出流式转给客户端，
// 自定义 ResponseWriter 支持 Header/WriteHeader/Write/Flush/Unwrap，逐 chunk 到达。

package assistant

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/model/openai"

	"github.com/tencentcloud/aigate/internal/version"
)

// defaultInProcBaseURL 是进程内模型请求的固定 BaseURL（带 /v1，openai 客户端拼 /chat/completions）。
const defaultInProcBaseURL = "http://inproc/v1"

// InProcTransport 实现 http.RoundTripper：把请求交给进程内 Handler（网关内层根 mux），
// 响应体经 io.Pipe 流式返回。BaseURL 用于补全相对请求 URL 的 scheme/host（为空时默认
// http://inproc/v1）；显式绝对 URL 不被改写，不发起任何网络连接。
type InProcTransport struct {
	Handler http.Handler
	BaseURL string
}

// RoundTrip 构造进程内请求并立即返回流式响应：Handler 一旦写出响应头/首块数据即可返回
// http.Response；后续 chunk 直接写入 pipe 供客户端读取；请求 ctx 取消或响应 Body 关闭会
// 取消 Handler 的请求上下文并关闭 pipe。
func (t *InProcTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("in-process transport: request is nil")
	}
	// RoundTripper 契约：无论成功/错误都必须关闭请求 Body（可在返回后异步关闭）。
	var closeBodyOnce sync.Once
	closeRequestBody := func() {
		if req.Body == nil {
			return
		}
		closeBodyOnce.Do(func() { _ = req.Body.Close() })
	}
	if t == nil || t.Handler == nil {
		closeRequestBody()
		return nil, errors.New("in-process transport: handler is nil")
	}
	if req.URL == nil {
		closeRequestBody()
		return nil, errors.New("in-process transport: request URL is nil")
	}
	reqCtx := req.Context()
	handlerCtx, cancel := context.WithCancel(reqCtx)
	pr, pw := io.Pipe()
	rw := newPipeResponseWriter(handlerCtx, pw)
	handlerReq := req.Clone(handlerCtx)
	if base := t.resolvedBaseURL(); base != nil {
		if handlerReq.URL.Scheme == "" {
			handlerReq.URL.Scheme = base.Scheme
		}
		if handlerReq.URL.Host == "" {
			handlerReq.URL.Host = base.Host
		}
	}
	if handlerReq.Body == nil {
		handlerReq.Body = http.NoBody
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer closeRequestBody()
		defer func() {
			if recovered := recover(); recovered != nil {
				// 禁止把 panic 值/请求参数透出：仅返回固定错误并关闭 pipe。
				rw.fail(errors.New("in-process transport: handler panicked"))
			}
			rw.finish()
		}()
		t.Handler.ServeHTTP(rw, handlerReq)
	}()
	// 请求上下文取消（或响应 Body Close 触发 cancel）时关闭写端并让 Handler 观察到取消。
	go func() {
		select {
		case <-handlerCtx.Done():
			rw.fail(handlerCtx.Err())
		case <-done:
		}
	}()

	select {
	case <-rw.committed:
	case <-reqCtx.Done():
		cancel()
		closeRequestBody()
		return nil, reqCtx.Err()
	}
	select {
	case <-reqCtx.Done():
		cancel()
		closeRequestBody()
		return nil, reqCtx.Err()
	default:
	}
	rw.mu.Lock()
	failed := rw.failed
	status := rw.status
	header := rw.headerSnapshot.Clone()
	rw.mu.Unlock()
	if failed != nil {
		cancel()
		closeRequestBody()
		return nil, failed
	}
	if status == 0 {
		status = http.StatusOK
	}
	resp := &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          &pipeBody{pr: pr, cancel: cancel},
		ContentLength: -1,
		Request:       req,
	}
	return resp, nil
}

// resolvedBaseURL 返回用于补全相对请求 URL 的进程内基地址；为空或非法时回退默认值。
func (t *InProcTransport) resolvedBaseURL() *url.URL {
	raw := strings.TrimSpace(t.BaseURL)
	if raw == "" {
		raw = defaultInProcBaseURL
	}
	base, err := url.Parse(raw)
	if err != nil || base.Scheme == "" || base.Host == "" {
		base, err = url.Parse(defaultInProcBaseURL)
		if err != nil {
			return nil
		}
	}
	return base
}

// pipeResponseWriter 是进程内 Handler 的 ResponseWriter：Header/WriteHeader/Write/Flush/Unwrap。
// 首次 WriteHeader/Write/Flush 或 Handler 正常返回时冻结响应头与状态码（默认 200）。
type pipeResponseWriter struct {
	ctx context.Context
	pw  *io.PipeWriter

	header http.Header
	mu     sync.Mutex

	wroteHeader    bool
	status         int
	headerSnapshot http.Header
	failed         error

	committed chan struct{}
	signal    sync.Once
	closeOnce sync.Once
}

// newPipeResponseWriter 构造管道响应写入器。
func newPipeResponseWriter(ctx context.Context, pw *io.PipeWriter) *pipeResponseWriter {
	return &pipeResponseWriter{
		ctx:       ctx,
		pw:        pw,
		header:    make(http.Header),
		committed: make(chan struct{}),
	}
}

// Header 返回可写的响应头 map（只有首次提交前生效）。
func (w *pipeResponseWriter) Header() http.Header {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

// WriteHeader 记录状态码并提交响应头；重复调用被忽略（与 net/http 语义一致）。
func (w *pipeResponseWriter) WriteHeader(statusCode int) {
	if statusCode < 100 || statusCode > 999 {
		statusCode = http.StatusInternalServerError
	}
	w.mu.Lock()
	if w.wroteHeader {
		w.mu.Unlock()
		return
	}
	w.wroteHeader = true
	w.status = statusCode
	w.headerSnapshot = w.header.Clone()
	w.mu.Unlock()
	w.markCommitted()
}

// Write 隐式提交 200 后把数据直接写入 pipe（无缓冲，立即被客户端读取或阻塞等待读取）。
func (w *pipeResponseWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	committed := w.wroteHeader
	w.mu.Unlock()
	if !committed {
		w.WriteHeader(http.StatusOK)
	}
	if len(p) == 0 {
		return 0, nil
	}
	return w.pw.Write(p)
}

// Flush 立即提交响应头；数据本身经无缓冲 pipe 逐块送达，无额外缓冲可刷。
func (w *pipeResponseWriter) Flush() {
	w.mu.Lock()
	committed := w.wroteHeader
	w.mu.Unlock()
	if !committed {
		w.WriteHeader(http.StatusOK)
	}
}

// Unwrap 返回底层 ResponseWriter（本实现无底层写入器，返回 nil 终止 ResponseController 解包）。
func (w *pipeResponseWriter) Unwrap() http.ResponseWriter { return nil }

// markCommitted 关闭 committed 通道（仅一次）。
func (w *pipeResponseWriter) markCommitted() {
	w.signal.Do(func() { close(w.committed) })
}

// finish 在 Handler 正常返回时调用：未提交则默认 200 快照响应头，随后以 EOF 关闭写端。
func (w *pipeResponseWriter) finish() {
	w.mu.Lock()
	if !w.wroteHeader && w.failed == nil {
		w.wroteHeader = true
		w.status = http.StatusOK
		w.headerSnapshot = w.header.Clone()
	}
	w.mu.Unlock()
	w.markCommitted()
	w.closeWriter(nil)
}

// fail 记录失败并关闭写端：响应未提交时 RoundTrip 返回错误；已提交时响应体读取返回错误。
func (w *pipeResponseWriter) fail(err error) {
	if err == nil {
		err = errors.New("in-process transport: handler failed")
	}
	w.mu.Lock()
	if !w.wroteHeader && w.failed == nil {
		w.failed = err
	}
	w.mu.Unlock()
	w.markCommitted()
	w.closeWriter(err)
}

// closeWriter 以给定错误（nil 表示 EOF）关闭 pipe 写端（仅一次）。
func (w *pipeResponseWriter) closeWriter(err error) {
	w.closeOnce.Do(func() {
		if err != nil {
			_ = w.pw.CloseWithError(err)
			return
		}
		_ = w.pw.Close()
	})
}

// pipeBody 是返回给 http.Client 的流式响应体；Close 会取消 Handler 上下文。
type pipeBody struct {
	pr        *io.PipeReader
	cancel    context.CancelFunc
	closeOnce sync.Once
}

// Read 从 pipe 读端读取流式响应数据。
func (b *pipeBody) Read(p []byte) (int, error) {
	n, err := b.pr.Read(p)
	if errors.Is(err, io.EOF) && b.cancel != nil {
		// 读端结束即释放 Handler 上下文（幂等，可在 Close 前安全调用）。
		b.cancel()
	}
	return n, err
}

// Close 关闭读端并取消 Handler 上下文，使 Handler 观察到客户端关闭连接/请求取消。
func (b *pipeBody) Close() error {
	var err error
	b.closeOnce.Do(func() {
		if b.cancel != nil {
			b.cancel()
		}
		if b.pr != nil {
			err = b.pr.Close()
		}
	})
	return err
}

// NewChatModel 构造经进程内 Transport 调用网关的 OpenAI 兼容对话模型：
// BaseURL 固定 http://inproc/v1、APIKey 为内部专用密钥明文、固定 User-Agent
// AIGate-Assistant/<version>。rt 为 nil 时使用空 Handler 的进程内 Transport（恒失败，
// 绝不回退到真实网络/loopback）。
func NewChatModel(modelName, apiKey string, rt http.RoundTripper) model.Model {
	if rt == nil {
		rt = &InProcTransport{BaseURL: defaultInProcBaseURL}
	}
	return openai.New(
		modelName,
		openai.WithBaseURL(defaultInProcBaseURL),
		openai.WithAPIKey(apiKey),
		openai.WithHeaders(map[string]string{"User-Agent": assistantUserAgent()}),
		openai.WithHTTPClientOptions(openai.WithHTTPClientTransport(rt)),
	)
}

// assistantUserAgent 返回助手模型请求的固定 User-Agent 值。
func assistantUserAgent() string {
	v := strings.TrimSpace(version.Version)
	if v == "" {
		v = "0.0.0"
	}
	return "AIGate-Assistant/" + v
}
