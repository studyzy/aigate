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

// 本文件是「Anthropic 入口 × OpenAI 兼容上游」流式转换在写出部分事件后中断的白盒用例：
// buffer 型 guardrailSink 尚未向客户端下发字节时，Abort 会清空缓冲，
// 内层必须自己写出错误状态，不能让 Commit 合成空 200。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
)

// newAnthropicAbortFixture 构造一个「先发一个有效增量、再让 provider 的 SSE 扫描器
// 因单行超 1 MiB 而报错」的 mock 上游，以及一个指定写出模式的 guardrailSink。
func newAnthropicAbortFixture(t *testing.T, mode string) (*guardrailSink, *sinkRecorder, *model.Resolved) {
	t.Helper()
	store := newGuardrailTestStore(t)
	eng := StartGuardrailEngineForTest(t, store)
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(true) })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			return
		}
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"hello"}}]}`+"\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: "+strings.Repeat("x", (1<<20)+1)+"\n")
		flusher.Flush()
	}))
	t.Cleanup(upstream.Close)

	rec := newSinkRecorder()
	meta := guardrail.Meta{
		RequestID: "req-abort", Route: guardrailAnthropicRoute, Stream: true, Model: "mock-a",
	}
	sink := newGuardrailSink(&anthropicGuardrailErrorWriter{w: rec}, eng, meta)
	sink.setStreamMode(mode)
	sink.ctx = context.Background()
	target := &model.Resolved{
		ProviderModelID: 1, ModelID: "mock-a", ModelType: model.ModelTypeOpenAI,
		APIKey: "test-key", URL: upstream.URL + "/v1",
	}
	return sink, rec, target
}

// runAnthropicAbortAttempt 跑一次转换尝试并按入口层语义收尾（Commit）。
func runAnthropicAbortAttempt(t *testing.T, sink *guardrailSink, target *model.Resolved) attemptOutcome {
	t.Helper()
	h := &Handler{}
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	outcome := h.openAIConversionAttempt(sink, r, context.Background(), &model.APIKey{}, target,
		[]byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`),
		"mock-a", true, time.Now(), false)
	if !outcome.committed {
		t.Fatalf("outcome = %+v, want committed after partial stream output", outcome)
	}
	if err := sink.Commit(newAnthropicResponseSurface); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return outcome
}

func TestAnthropicConversionBufferedStreamErrorReturns502(t *testing.T) {
	sink, rec, target := newAnthropicAbortFixture(t, guardrail.StreamModeBuffer)
	runAnthropicAbortAttempt(t, sink, target)
	if rec.status() != http.StatusBadGateway {
		t.Fatalf("status = %d body = %q, want 502 instead of a fabricated empty 200",
			rec.status(), rec.body.String())
	}
	body := rec.body.String()
	if !strings.Contains(body, `"api_error"`) {
		t.Fatalf("body = %q, want Anthropic error envelope", body)
	}
	if strings.Contains(body, "hello") || strings.Contains(body, "data:") {
		t.Fatalf("buffered stream content must be discarded: %q", body)
	}
}

func TestAnthropicConversionPassthroughStreamErrorKeepsCommittedStream(t *testing.T) {
	sink, rec, target := newAnthropicAbortFixture(t, guardrail.StreamModeObserve)
	runAnthropicAbortAttempt(t, sink, target)
	// 客户端已经看到首字节：状态码无法再改，按既有语义保留不完整的流。
	if rec.status() != http.StatusOK {
		t.Fatalf("status = %d, want 200 for an already started stream", rec.status())
	}
	if !strings.Contains(rec.body.String(), "hello") {
		t.Fatalf("client-visible stream content was lost: %q", rec.body.String())
	}
	if strings.Contains(rec.body.String(), `"api_error"`) {
		t.Fatalf("must not append an error envelope to a started stream: %q", rec.body.String())
	}
}
