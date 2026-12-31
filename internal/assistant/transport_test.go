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

package assistant_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/version"
)

// transportTestTool 是仅用于工具 schema 的测试工具声明。
type transportTestTool struct{}

// transportTrackingBody 记录测试请求 Body 是否被关闭。
type transportTrackingBody struct {
	r      *strings.Reader
	closed atomic.Bool
}

func (b *transportTrackingBody) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b *transportTrackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

func (transportTestTool) Declaration() *tool.Declaration {
	return &tool.Declaration{
		Name:        "aigate_items",
		Description: "items operations",
		InputSchema: &tool.Schema{
			Type:     "object",
			Required: []string{"operation"},
			Properties: map[string]*tool.Schema{
				"operation": {Type: "string", Enum: []any{"get_item"}},
				"arguments": {Type: "object"},
			},
		},
	}
}

func TestInProcTransportStreamsFirstChunkBeforeHandlerEnds(t *testing.T) {
	firstWritten := make(chan struct{})
	release := make(chan struct{})
	handlerDone := make(chan struct{})
	handlerFunc := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Test", "yes")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "first\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(firstWritten)
		<-release
		_, _ = io.WriteString(w, "second\n")
	})
	rt := &assistant.InProcTransport{Handler: handlerFunc}
	client := &http.Client{Transport: rt}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://inproc/v1/chat/completions", strings.NewReader("request-body"))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Test"); got != "yes" {
		t.Fatalf("X-Test header = %q", got)
	}
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read first chunk before handler finished: %v", err)
	}
	if line != "first\n" {
		t.Fatalf("first line = %q", line)
	}
	select {
	case <-handlerDone:
		t.Fatal("handler ended before release; stream test is not meaningful")
	default:
	}
	<-firstWritten
	close(release)
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read remaining body: %v", err)
	}
	if string(rest) != "second\n" {
		t.Fatalf("remaining body = %q", rest)
	}
	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not finish")
	}
}

func TestInProcTransportFlushCommitsHeaders(t *testing.T) {
	release := make(chan struct{})
	handlerDone := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		w.Header().Set("X-Stream", "1")
		w.WriteHeader(http.StatusCreated)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		} else {
			t.Errorf("pipeResponseWriter does not implement http.Flusher")
		}
		<-release
		_, _ = io.WriteString(w, "body")
	})
	client := &http.Client{Transport: &assistant.InProcTransport{Handler: handler}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://inproc/v1/chat/completions", strings.NewReader("{}"))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want 201", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Stream"); got != "1" {
		t.Fatalf("X-Stream = %q", got)
	}
	close(release)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	_ = resp.Body.Close()
	if string(body) != "body" {
		t.Fatalf("body = %q", body)
	}
	<-handlerDone
}

func TestInProcTransportLargeChunkFlush(t *testing.T) {
	payload := bytes.Repeat([]byte("abcdefgh"), 16*1024)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if n, err := w.Write(payload); err != nil || n != len(payload) {
			t.Errorf("handler write = %d, %v", n, err)
		}
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	})
	client := &http.Client{Transport: &assistant.InProcTransport{Handler: handler}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://inproc/v1/chat/completions", strings.NewReader("{}"))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read large body: %v", err)
	}
	if len(got) != len(payload) {
		t.Fatalf("body len = %d, want %d", len(got), len(payload))
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("large body content mismatch")
	}
}

func TestInProcTransportRequestCancellationClosesPipeAndCancelsHandler(t *testing.T) {
	handlerStarted := make(chan struct{})
	handlerCanceled := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(handlerStarted)
		<-r.Context().Done()
		close(handlerCanceled)
	})
	client := &http.Client{Transport: &assistant.InProcTransport{Handler: handler}}
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://inproc/v1/chat/completions", strings.NewReader("{}"))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	defer resp.Body.Close()
	<-handlerStarted
	cancel()
	select {
	case <-handlerCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not observe request cancellation")
	}
	if _, err := resp.Body.Read(make([]byte, 16)); err == nil {
		t.Fatal("expected body read error after cancellation")
	}
}

func TestInProcTransportCancelBeforeHeadersReturnsError(t *testing.T) {
	handlerStarted := make(chan struct{})
	handlerCanceled := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(handlerStarted)
		<-r.Context().Done()
		close(handlerCanceled)
	})
	client := &http.Client{Transport: &assistant.InProcTransport{Handler: handler}}
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://inproc/v1/chat/completions", strings.NewReader("{}"))
	errCh := make(chan error, 1)
	go func() {
		_, err := client.Do(req)
		errCh <- err
	}()
	<-handlerStarted
	cancel()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected error when request canceled before handler headers")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("client.Do did not return after cancellation")
	}
	select {
	case <-handlerCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not observe cancellation before headers")
	}
}

func TestInProcTransportBodyCloseCancelsHandler(t *testing.T) {
	handlerStarted := make(chan struct{})
	handlerCanceled := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(handlerStarted)
		<-r.Context().Done()
		close(handlerCanceled)
	})
	client := &http.Client{Transport: &assistant.InProcTransport{Handler: handler}}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://inproc/v1/chat/completions", strings.NewReader("{}"))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}
	<-handlerStarted
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close body: %v", err)
	}
	select {
	case <-handlerCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not observe body close cancellation")
	}
}

func TestInProcTransportGuardsHandlerAndPanic(t *testing.T) {
	if _, err := (&assistant.InProcTransport{}).RoundTrip(httptest.NewRequest(http.MethodGet, "http://inproc/v1/chat/completions", nil)); err == nil {
		t.Fatal("nil handler should return an error")
	}
	if _, err := (&assistant.InProcTransport{Handler: http.NotFoundHandler()}).RoundTrip(nil); err == nil {
		t.Fatal("nil request should return an error")
	}
	panicHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("secret panic payload")
	})
	client := &http.Client{Transport: &assistant.InProcTransport{Handler: panicHandler}}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://inproc/v1/chat/completions", strings.NewReader("{}"))
	_, err := client.Do(req)
	if err == nil {
		t.Fatal("expected panic handler to return an error")
	}
	if strings.Contains(err.Error(), "secret panic payload") {
		t.Fatalf("panic value leaked into error: %v", err)
	}
}

func TestInProcTransportOpenAIRequestContractAndNoOtherRoutes(t *testing.T) {
	const internalKey = "sk-test-internal-key-not-real"
	var hits atomic.Int32
	var gotPath, gotMethod, gotAuth, gotUA string
	var gotBody map[string]any
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotPath = r.URL.Path
		gotMethod = r.Method
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Errorf("decode request body: %v (raw=%s)", err, raw)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"svc-model","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"svc-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	rt := &assistant.InProcTransport{Handler: handler}
	chatModel := assistant.NewChatModel("svc-model", internalKey, rt)
	req := &trpcmodel.Request{
		Messages:         []trpcmodel.Message{trpcmodel.NewUserMessage("hello")},
		GenerationConfig: trpcmodel.GenerationConfig{Stream: true},
		Tools:            map[string]tool.Tool{"aigate_items": transportTestTool{}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	respCh, err := chatModel.GenerateContent(ctx, req)
	if err != nil {
		t.Fatalf("GenerateContent: %v", err)
	}
	var gotContent string
	for resp := range respCh {
		if resp == nil {
			continue
		}
		if resp.Error != nil {
			t.Fatalf("model response error: %v", resp.Error)
		}
		for _, choice := range resp.Choices {
			if resp.IsPartial && choice.Delta.Content != "" {
				gotContent += choice.Delta.Content
			}
		}
	}
	if gotContent != "hi" {
		t.Fatalf("streamed content = %q, want hi", gotContent)
	}
	if hits.Load() != 1 {
		t.Fatalf("handler hits = %d, want 1", hits.Load())
	}
	if gotPath != "/v1/chat/completions" || gotMethod != http.MethodPost {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotAuth != "Bearer "+internalKey {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	wantUA := "AIGate-Assistant/" + version.Version
	if gotUA != wantUA {
		t.Fatalf("User-Agent = %q, want %q", gotUA, wantUA)
	}
	if gotBody["stream"] != true {
		t.Fatalf("request stream = %v, want true", gotBody["stream"])
	}
	if gotBody["model"] != "svc-model" {
		t.Fatalf("request model = %v", gotBody["model"])
	}
	tools, ok := gotBody["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %#v", gotBody["tools"])
	}
	fn, ok := tools[0].(map[string]any)["function"].(map[string]any)
	if !ok || fn["name"] != "aigate_items" {
		t.Fatalf("tool function = %#v", tools[0])
	}
	params, ok := fn["parameters"].(map[string]any)
	if !ok {
		t.Fatalf("tool parameters = %#v", fn["parameters"])
	}
	props, ok := params["properties"].(map[string]any)
	if !ok || props["operation"] == nil || props["arguments"] == nil {
		t.Fatalf("tool schema properties = %#v", params["properties"])
	}
}

func TestNewChatModelNilTransportNeverFallsBackToNetwork(t *testing.T) {
	chatModel := assistant.NewChatModel("svc", "key", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ch, err := chatModel.GenerateContent(ctx, &trpcmodel.Request{
		Messages:         []trpcmodel.Message{trpcmodel.NewUserMessage("hello")},
		GenerationConfig: trpcmodel.GenerationConfig{Stream: true},
	})
	var failures []string
	if err == nil {
		for resp := range ch {
			if resp != nil && resp.Error != nil {
				failures = append(failures, resp.Error.Message)
			}
		}
	}
	if err != nil {
		failures = append(failures, err.Error())
	}
	if len(failures) == 0 {
		t.Fatal("nil transport should fail through in-process transport, not reach a network")
	}
}

func TestInProcTransportClosesRequestBodyOnAllPaths(t *testing.T) {
	waitClosed := func(t *testing.T, body *transportTrackingBody, path string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for !body.closed.Load() {
			if time.Now().After(deadline) {
				t.Fatalf("request body was not closed on path %s", path)
			}
			time.Sleep(time.Millisecond)
		}
	}

	// 成功路径：Handler 正常返回后异步关闭请求 Body。
	body := &transportTrackingBody{r: strings.NewReader("payload")}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("handler read body: %v", err)
		}
		_, _ = w.Write(raw)
	})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://inproc/v1/echo", body)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	rt := &assistant.InProcTransport{Handler: handler}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip success path: %v", err)
	}
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	_ = resp.Body.Close()
	if string(got) != "payload" {
		t.Fatalf("echoed body = %q, want payload", got)
	}
	waitClosed(t, body, "success")

	// 校验失败路径（nil handler）：同步关闭请求 Body。
	nilHandlerBody := &transportTrackingBody{r: strings.NewReader("payload")}
	nilHandlerReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://inproc/v1/echo", nilHandlerBody)
	if err != nil {
		t.Fatalf("NewRequest nil handler: %v", err)
	}
	if _, err := (&assistant.InProcTransport{}).RoundTrip(nilHandlerReq); err == nil {
		t.Fatal("nil handler should fail")
	}
	if !nilHandlerBody.closed.Load() {
		t.Fatal("request body was not closed on nil-handler error path")
	}

	// Handler panic 路径：错误返回后异步关闭请求 Body。
	panicBody := &transportTrackingBody{r: strings.NewReader("payload")}
	panicReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://inproc/v1/echo", panicBody)
	if err != nil {
		t.Fatalf("NewRequest panic handler: %v", err)
	}
	panicTransport := &assistant.InProcTransport{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("secret panic payload")
	})}
	if _, err := panicTransport.RoundTrip(panicReq); err == nil {
		t.Fatal("panic handler should fail")
	}
	waitClosed(t, panicBody, "handler panic")
}

func TestInProcTransportResolvesRelativeRequestBaseURL(t *testing.T) {
	cases := []struct {
		name     string
		baseURL  string
		wantHost string
	}{
		{name: "custom", baseURL: "http://custom.inproc/v1", wantHost: "custom.inproc"},
		{name: "default", baseURL: "", wantHost: "inproc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotScheme, gotHost string
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotScheme = r.URL.Scheme
				gotHost = r.URL.Host
				w.WriteHeader(http.StatusNoContent)
			})
			rt := &assistant.InProcTransport{Handler: handler, BaseURL: tc.baseURL}
			req := &http.Request{
				Method: http.MethodGet,
				URL:    &url.URL{Path: "/v1/models"},
				Header: make(http.Header),
				Body:   http.NoBody,
			}
			resp, err := rt.RoundTrip(req)
			if err != nil {
				t.Fatalf("RoundTrip: %v", err)
			}
			_ = resp.Body.Close()
			if gotScheme != "http" || gotHost != tc.wantHost {
				t.Fatalf("handler URL = %s://%s, want http://%s", gotScheme, gotHost, tc.wantHost)
			}
		})
	}
}
