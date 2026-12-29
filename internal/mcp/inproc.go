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

// 内置 OpenAPI 服务器的进程内 HTTP 派发：把已组装的请求直接交给根 handler，
// 不发起任何真实网络请求；响应头在 handler 首次写出时对调用方可见，响应体经 io.Pipe 流式返回。
package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
)

// inProcHost 是内置 OpenAPI 服务器进程内调用的固定基址：请求不离开进程，
// 仅用于构造路径/查询并满足 http.Request 的 URL 形状。
const inProcHost = "http://aigate.internal"

// inProcHandlerSnapshot 取当前注入的进程内 handler；未注入或已被清除时返回 nil。
func (g *Gateway) inProcHandlerSnapshot() http.Handler {
	g.inProcMu.RLock()
	defer g.inProcMu.RUnlock()
	return g.inProcHandler
}

// inProcServe 在进程内执行 handler 并把响应流式转给调用方。
// 请求 context 已含调用方身份；ctx 取消或响应 Body 关闭会取消内层请求上下文；
// handler panic 转成错误而非崩溃。
func inProcServe(ctx context.Context, handler http.Handler, req *http.Request) (*http.Response, error) {
	if handler == nil {
		return nil, errors.New("in-process handler is nil")
	}
	if req == nil || req.URL == nil {
		return nil, errors.New("in-process request is invalid")
	}
	if ctx == nil {
		ctx = req.Context()
	}
	var closeBodyOnce sync.Once
	closeRequestBody := func() {
		if req.Body == nil {
			return
		}
		closeBodyOnce.Do(func() { _ = req.Body.Close() })
	}
	handlerCtx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	rw := newInProcResponseWriter(pw)
	handlerReq := req.Clone(handlerCtx)
	if handlerReq.Body == nil {
		handlerReq.Body = http.NoBody
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer closeRequestBody()
		defer func() {
			if recovered := recover(); recovered != nil {
				// 不把 panic 值/请求内容透出：固定错误并关闭管道。
				rw.fail(errors.New("in-process handler panicked"))
			}
			rw.finish()
		}()
		handler.ServeHTTP(rw, handlerReq)
	}()
	// 请求上下文取消（或响应 Body Close 触发 cancel）时关闭写端并让 handler 观察到取消。
	go func() {
		select {
		case <-handlerCtx.Done():
			rw.fail(handlerCtx.Err())
		case <-done:
		}
	}()

	select {
	case <-rw.committed:
	case <-ctx.Done():
		cancel()
		closeRequestBody()
		_ = pr.Close()
		return nil, ctx.Err()
	}
	select {
	case <-ctx.Done():
		cancel()
		closeRequestBody()
		_ = pr.Close()
		return nil, ctx.Err()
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
		_ = pr.Close()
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
		Body:          &inProcPipeBody{pr: pr, cancel: cancel},
		ContentLength: -1,
		Request:       req,
	}
	return resp, nil
}

// inProcResponseWriter 是进程内 handler 的 ResponseWriter：首次 WriteHeader/Write/Flush
// 冻结并提交响应头与状态码（默认 200），之后数据直接写入无缓冲 pipe 供调用方流式读取。
type inProcResponseWriter struct {
	pw     *io.PipeWriter
	header http.Header

	mu             sync.Mutex
	wroteHeader    bool
	status         int
	headerSnapshot http.Header
	failed         error

	committed chan struct{}
	signal    sync.Once
	closeOnce sync.Once
}

func newInProcResponseWriter(pw *io.PipeWriter) *inProcResponseWriter {
	return &inProcResponseWriter{
		pw:        pw,
		header:    make(http.Header),
		committed: make(chan struct{}),
	}
}

// Header 返回可写的响应头 map（只有首次提交前生效）。
func (w *inProcResponseWriter) Header() http.Header {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

// WriteHeader 记录状态码并提交响应头；重复调用被忽略（与 net/http 语义一致）。
func (w *inProcResponseWriter) WriteHeader(statusCode int) {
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
func (w *inProcResponseWriter) Write(p []byte) (int, error) {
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
func (w *inProcResponseWriter) Flush() {
	w.mu.Lock()
	committed := w.wroteHeader
	w.mu.Unlock()
	if !committed {
		w.WriteHeader(http.StatusOK)
	}
}

// Unwrap 返回底层 ResponseWriter（本实现无底层写入器，返回 nil 终止 ResponseController 解包）。
func (w *inProcResponseWriter) Unwrap() http.ResponseWriter { return nil }

// markCommitted 关闭 committed 通道（仅一次）。
func (w *inProcResponseWriter) markCommitted() {
	w.signal.Do(func() { close(w.committed) })
}

// finish 在 Handler 正常返回时调用：未提交则默认 200 快照响应头，随后以 EOF 关闭写端。
func (w *inProcResponseWriter) finish() {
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

// fail 记录失败并关闭写端：响应未提交时上层返回错误；已提交时响应体读取返回错误。
func (w *inProcResponseWriter) fail(err error) {
	if err == nil {
		err = errors.New("in-process handler failed")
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
func (w *inProcResponseWriter) closeWriter(err error) {
	w.closeOnce.Do(func() {
		if err != nil {
			_ = w.pw.CloseWithError(err)
			return
		}
		_ = w.pw.Close()
	})
}

// inProcPipeBody 是返回给 localCall 的流式响应体；Close 会取消 handler 上下文。
type inProcPipeBody struct {
	pr        *io.PipeReader
	cancel    context.CancelFunc
	closeOnce sync.Once
}

// Read 从 pipe 读端读取流式响应数据。
func (b *inProcPipeBody) Read(p []byte) (int, error) {
	n, err := b.pr.Read(p)
	if errors.Is(err, io.EOF) && b.cancel != nil {
		// 读端结束即释放 Handler 上下文（唯一一次，可在 Close 前安全调用）。
		b.cancel()
	}
	return n, err
}

// Close 关闭读端并取消 handler 上下文，使 handler 观察到调用方关闭响应。
func (b *inProcPipeBody) Close() error {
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
