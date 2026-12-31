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

package provider_test

// 本文件用真实 HTTP 上游验证 Anthropic 流的终止语义：error 事件与无终态的
// 干净 EOF 都不能被当成成功（否则客户端拿到截断流、网关按成功记账）。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/provider"
)

// startClosingSSEUpstream 启动一个写完给定 chunks 就关闭连接的 SSE mock 上游。
func startClosingSSEUpstream(t *testing.T, chunks ...string) *httptest.Server {
	t.Helper()
	allowPrivateForTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		for _, chunk := range chunks {
			_, _ = w.Write([]byte(chunk))
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// [4.5] event: error 不是终态，上游随后干净关闭时必须显式报错。
func TestOCR4_5_AnthropicStreamErrorEvent(t *testing.T) {
	srv := startClosingSSEUpstream(t,
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\","+
			"\"usage\":{\"input_tokens\":3}}}\n\n",
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\","+
			"\"message\":\"Overloaded\"}}\n\n",
	)

	rec := httptest.NewRecorder()
	p := &provider.AnthropicProvider{}
	result, status, err := p.ChatCompletionStream(context.Background(), "sk", srv.URL, "claude",
		[]byte(`{"messages":[{"role":"user","content":"hi"}]}`), rec, rec, nil)
	if err == nil {
		t.Fatal("error 事件后干净关闭不得按成功返回")
	}
	if result != nil || status != 0 {
		t.Fatalf("result/status = %v/%d, want nil/0", result, status)
	}
	if !strings.Contains(err.Error(), "overloaded_error") || !strings.Contains(err.Error(), "Overloaded") {
		t.Fatalf("err = %v, want 上游错误类型与文案", err)
	}
	if strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("失败流不应写出 [DONE]: %q", rec.Body.String())
	}
}

// [4.5] 没有 message_stop 的干净 EOF 属于截断流，不能按成功返回。
func TestOCR4_5_AnthropicStreamEOFWithoutMessageStop(t *testing.T) {
	srv := startClosingSSEUpstream(t,
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\","+
			"\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n",
	)

	rec := httptest.NewRecorder()
	p := &provider.AnthropicProvider{}
	result, status, err := p.ChatCompletionStream(context.Background(), "sk", srv.URL, "claude",
		[]byte(`{"messages":[{"role":"user","content":"hi"}]}`), rec, rec, nil)
	if err == nil || !strings.Contains(err.Error(), "without message_stop") {
		t.Fatalf("err = %v, want truncated stream error", err)
	}
	if result != nil || status != 0 {
		t.Fatalf("result/status = %v/%d, want nil/0", result, status)
	}
	if strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("截断流不应写出 [DONE]: %q", rec.Body.String())
	}
}
