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

// 本文件钉住 OpenAI 兼容音频转写上游调用：multipart 重组只替换 model 表单字段、
// 保留 part 顺序/文件名/Content-Type 与二进制字节；非流式响应体逐字节原样返回并解析
// usage/duration；SSE 透传原样字节并解析 transcript.text.done 用量；非 2xx 只缓冲不写；
// 非法 multipart 统一返回 ErrInvalidMultipartBody。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
)

// transcriptionUpstreamRequest 记录 mock 上游收到的一次转写请求。
type transcriptionUpstreamRequest struct {
	method      string
	path        string
	auth        string
	custom      string
	contentType string
	body        []byte
}

// transcriptionUpstream 线程安全地保存 mock 上游最近一次收到的请求。
type transcriptionUpstream struct {
	mu  sync.Mutex
	req transcriptionUpstreamRequest
	hit bool
}

func (u *transcriptionUpstream) snapshot() (transcriptionUpstreamRequest, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.req, u.hit
}

// startTranscriptionUpstream 起一个回固定状态码、Content-Type 与响应体的 mock 上游。
func startTranscriptionUpstream(
	t *testing.T,
	status int,
	contentType string,
	respBody []byte,
) (*httptest.Server, *transcriptionUpstream) {
	t.Helper()
	allowPrivateForTest(t)
	got := &transcriptionUpstream{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got.mu.Lock()
		got.req = transcriptionUpstreamRequest{
			method:      r.Method,
			path:        r.URL.Path,
			auth:        r.Header.Get("Authorization"),
			custom:      r.Header.Get("X-Transcribe-Custom"),
			contentType: r.Header.Get("Content-Type"),
			body:        body,
		}
		got.hit = true
		got.mu.Unlock()
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write(respBody)
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

// transcriptionForm 构造只含 model 字段的最小 multipart 表单。
func transcriptionForm(t *testing.T) ([]byte, string) {
	t.Helper()
	return imageEditBody(t, imageEditTestField{name: "model", value: "downstream-alias"})
}

func TestTranscriptions_MultipartModelRewritePreservesFile(t *testing.T) {
	up, got := startTranscriptionUpstream(t, http.StatusOK, "application/json", []byte(`{"text":"ok"}`))
	fileBytes := []byte("RIFF\x00\xff\nline-two\r\nline-three\x00\xff")
	body, ct := imageEditBody(t,
		imageEditTestField{name: "model", value: "downstream-alias"},
		imageEditTestField{name: "response_format", value: "verbose_json"},
		imageEditTestField{name: "stream", value: "true"},
		imageEditTestField{name: "file", value: string(fileBytes), filename: "audio.wav", contentType: "audio/wav"},
	)
	p := provider.GetProvider(protocol.TypeOpenAITranscriptions)
	res, status, err := p.Transcriptions(context.Background(), "sk-test", up.URL+"/v1",
		"upstream-transcription-1", body, ct, map[string]string{"X-Transcribe-Custom": "yes"})
	if err != nil || status != http.StatusOK {
		t.Fatalf("Transcriptions = (%+v, %d, %v)", res, status, err)
	}
	req, hit := got.snapshot()
	if !hit {
		t.Fatal("upstream received no request")
	}
	if req.method != http.MethodPost || req.path != "/v1/audio/transcriptions" {
		t.Fatalf("upstream request = %s %q, want POST /v1/audio/transcriptions", req.method, req.path)
	}
	if req.auth != "Bearer sk-test" || req.custom != "yes" {
		t.Fatalf("upstream headers: auth=%q custom=%q", req.auth, req.custom)
	}
	if mt, params, err := mime.ParseMediaType(req.contentType); err != nil || mt != "multipart/form-data" || params["boundary"] == "" {
		t.Fatalf("upstream Content-Type = %q, want multipart/form-data with boundary", req.contentType)
	}
	parts := parseImageEditBody(t, req.contentType, req.body)
	want := []imageEditObservedPart{
		{name: "model", value: "upstream-transcription-1"},
		{name: "response_format", value: "verbose_json"},
		{name: "stream", value: "true"},
		{name: "file", filename: "audio.wav", contentType: "audio/wav", value: string(fileBytes)},
	}
	if len(parts) != len(want) {
		t.Fatalf("upstream parts = %+v, want %+v", parts, want)
	}
	for i := range want {
		if parts[i] != want[i] {
			t.Fatalf("part[%d] = %+v, want %+v", i, parts[i], want[i])
		}
	}
}

func TestTranscriptions_NonStreamJSONUsage(t *testing.T) {
	respBody := []byte(`{"text":"hi","duration":3.5,"usage":{"type":"tokens","input_tokens":40,"output_tokens":5,"total_tokens":45,"input_token_details":{"audio_tokens":30,"text_tokens":10},"cost":0.01}}`)
	up, _ := startTranscriptionUpstream(t, http.StatusOK, "application/json", respBody)
	body, ct := transcriptionForm(t)
	p := provider.GetProvider(protocol.TypeOpenAITranscriptions)
	res, status, err := p.Transcriptions(context.Background(), "sk-test", up.URL+"/v1", "up-model", body, ct, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("Transcriptions = (%+v, %d, %v)", res, status, err)
	}
	if res == nil {
		t.Fatal("result = nil")
	}
	if !bytes.Equal(res.Body, respBody) {
		t.Fatalf("body = %s, want %s", res.Body, respBody)
	}
	if res.ContentType != "application/json" {
		t.Fatalf("ContentType = %q, want application/json", res.ContentType)
	}
	if res.Streamed {
		t.Fatal("Streamed = true, want false")
	}
	u := res.Usage
	if u == nil {
		t.Fatal("Usage = nil")
	}
	if u.PromptTokens != 40 || u.CompletionTokens != 5 || u.TotalTokens != 45 || u.PromptAudioTokens != 30 {
		t.Fatalf("usage = %+v, want prompt=40 completion=5 total=45 audio=30", u)
	}
	if u.InputAudioSeconds != 3.5 {
		t.Fatalf("InputAudioSeconds = %v, want 3.5", u.InputAudioSeconds)
	}
	if u.ReportedCost == nil || *u.ReportedCost != 0.01 {
		t.Fatalf("ReportedCost = %v, want 0.01", u.ReportedCost)
	}
}

func TestTranscriptions_DurationPrecedence(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        string
		want        float64
	}{
		{
			name:        "usage duration beats top-level duration",
			contentType: "application/json",
			body:        `{"text":"hi","duration":9.9,"usage":{"type":"duration","seconds":4.2}}`,
			want:        4.2,
		},
		{
			name:        "top-level duration",
			contentType: "application/json",
			body:        `{"text":"hi","duration":2.25}`,
			want:        2.25,
		},
		{
			name:        "srt max timestamp",
			contentType: "text/plain",
			body:        "1\n00:00:01,000 --> 00:00:07,500\nhello\n",
			want:        7.5,
		},
		{
			name:        "no duration fields",
			contentType: "application/json",
			body:        `{"text":"hi"}`,
			want:        0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, _ := startTranscriptionUpstream(t, http.StatusOK, tc.contentType, []byte(tc.body))
			body, ct := transcriptionForm(t)
			p := provider.GetProvider(protocol.TypeOpenAITranscriptions)
			res, status, err := p.Transcriptions(context.Background(), "", up.URL+"/v1", "up-model", body, ct, nil)
			if err != nil || status != http.StatusOK {
				t.Fatalf("Transcriptions = (%+v, %d, %v)", res, status, err)
			}
			if res == nil || res.Usage == nil {
				t.Fatalf("result = %+v, want Usage", res)
			}
			if res.Usage.InputAudioSeconds != tc.want {
				t.Fatalf("InputAudioSeconds = %v, want %v", res.Usage.InputAudioSeconds, tc.want)
			}
		})
	}
}

func TestTranscriptions_UsageTotalDefaultsToSumAndZeroCostIgnored(t *testing.T) {
	respBody := []byte(`{"text":"hi","usage":{"type":"tokens","input_tokens":40,"output_tokens":5,"cost":0}}`)
	up, _ := startTranscriptionUpstream(t, http.StatusOK, "application/json", respBody)
	body, ct := transcriptionForm(t)
	p := provider.GetProvider(protocol.TypeOpenAITranscriptions)
	res, status, err := p.Transcriptions(context.Background(), "", up.URL+"/v1", "up-model", body, ct, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("Transcriptions = (%+v, %d, %v)", res, status, err)
	}
	if res == nil || res.Usage == nil {
		t.Fatalf("result = %+v, want Usage", res)
	}
	if res.Usage.PromptTokens != 40 || res.Usage.CompletionTokens != 5 || res.Usage.TotalTokens != 45 {
		t.Fatalf("usage = %+v, want total_tokens defaulted to 45", res.Usage)
	}
	if res.Usage.PromptAudioTokens != 0 {
		t.Fatalf("PromptAudioTokens = %d, want 0", res.Usage.PromptAudioTokens)
	}
	if res.Usage.ReportedCost != nil {
		t.Fatalf("ReportedCost = %v, want nil for cost 0", *res.Usage.ReportedCost)
	}
}

func TestTranscriptions_Non2xxBuffered(t *testing.T) {
	errBody := []byte(`{"error":{"message":"bad audio"}}`)
	p := provider.GetProvider(protocol.TypeOpenAITranscriptions)

	t.Run("non-stream", func(t *testing.T) {
		up, _ := startTranscriptionUpstream(t, http.StatusBadRequest, "application/json", errBody)
		body, ct := transcriptionForm(t)
		res, status, err := p.Transcriptions(context.Background(), "", up.URL+"/v1", "up-model", body, ct, nil)
		if err != nil || status != http.StatusBadRequest {
			t.Fatalf("Transcriptions = (%+v, %d, %v), want status 400", res, status, err)
		}
		if res == nil || !bytes.Equal(res.Body, errBody) || res.ContentType != "application/json" {
			t.Fatalf("result = %+v, want buffered error body", res)
		}
		if res.Streamed || res.Usage != nil {
			t.Fatalf("result = %+v, want Streamed=false Usage=nil", res)
		}
	})

	t.Run("stream not written", func(t *testing.T) {
		up, _ := startTranscriptionUpstream(t, http.StatusBadRequest, "application/json", errBody)
		body, ct := transcriptionForm(t)
		rec := httptest.NewRecorder()
		res, status, err := p.TranscriptionsStream(context.Background(), "", up.URL+"/v1", "up-model", body, ct, rec, rec, nil)
		if err != nil || status != http.StatusBadRequest {
			t.Fatalf("TranscriptionsStream = (%+v, %d, %v), want status 400", res, status, err)
		}
		if res == nil || !bytes.Equal(res.Body, errBody) || res.ContentType != "application/json" {
			t.Fatalf("result = %+v, want buffered error body", res)
		}
		if res.Streamed || res.Usage != nil {
			t.Fatalf("result = %+v, want Streamed=false Usage=nil", res)
		}
		if rec.Body.Len() != 0 || rec.Flushed || rec.Header().Get("Content-Type") != "" {
			t.Fatalf("client was written: body=%q flushed=%v ct=%q", rec.Body.Bytes(), rec.Flushed, rec.Header().Get("Content-Type"))
		}
	})
}

func TestTranscriptionsStream_SSEPassthroughAndUsage(t *testing.T) {
	p := provider.GetProvider(protocol.TypeOpenAITranscriptions)

	t.Run("sse passthrough", func(t *testing.T) {
		sse := []byte("data: {\"type\":\"transcript.text.delta\",\"delta\":\"hel\"}\n\n" +
			"data: {\"type\":\"transcript.text.done\",\"text\":\"hello\",\"usage\":{\"type\":\"tokens\",\"input_tokens\":10,\"output_tokens\":2,\"total_tokens\":12}}\n\n" +
			"data: [DONE]\n\n")
		up, _ := startTranscriptionUpstream(t, http.StatusOK, "text/event-stream", sse)
		body, ct := transcriptionForm(t)
		rec := httptest.NewRecorder()
		res, status, err := p.TranscriptionsStream(context.Background(), "", up.URL+"/v1", "up-model", body, ct, rec, rec, nil)
		if err != nil || status != http.StatusOK {
			t.Fatalf("TranscriptionsStream = (%+v, %d, %v)", res, status, err)
		}
		if !bytes.Equal(rec.Body.Bytes(), sse) {
			t.Fatalf("client SSE = %q, want upstream bytes %q", rec.Body.Bytes(), sse)
		}
		if gotCT := rec.Header().Get("Content-Type"); gotCT != "text/event-stream" {
			t.Fatalf("client Content-Type = %q, want text/event-stream", gotCT)
		}
		if res == nil || !res.Streamed || res.ContentType != "text/event-stream" {
			t.Fatalf("result = %+v, want Streamed=true ContentType=text/event-stream", res)
		}
		u := res.Usage
		if u == nil {
			t.Fatal("Usage = nil")
		}
		if u.PromptTokens != 10 || u.CompletionTokens != 2 || u.TotalTokens != 12 {
			t.Fatalf("usage = %+v, want prompt=10 completion=2 total=12", u)
		}
		if u.PromptAudioTokens != 0 || u.InputAudioSeconds != 0 || u.ReportedCost != nil {
			t.Fatalf("usage = %+v, want no audio tokens/duration/cost", u)
		}
	})

	t.Run("non-sse 200 buffered", func(t *testing.T) {
		jsonBody := []byte(`{"text":"hi","usage":{"type":"tokens","input_tokens":3,"output_tokens":1,"total_tokens":4}}`)
		up, _ := startTranscriptionUpstream(t, http.StatusOK, "application/json", jsonBody)
		body, ct := transcriptionForm(t)
		rec := httptest.NewRecorder()
		res, status, err := p.TranscriptionsStream(context.Background(), "", up.URL+"/v1", "up-model", body, ct, rec, rec, nil)
		if err != nil || status != http.StatusOK {
			t.Fatalf("TranscriptionsStream = (%+v, %d, %v)", res, status, err)
		}
		if res == nil || res.Streamed || !bytes.Equal(res.Body, jsonBody) || res.ContentType != "application/json" {
			t.Fatalf("result = %+v, want buffered non-stream body", res)
		}
		if res.Usage == nil || res.Usage.PromptTokens != 3 || res.Usage.CompletionTokens != 1 || res.Usage.TotalTokens != 4 {
			t.Fatalf("usage = %+v, want prompt=3 completion=1 total=4", res.Usage)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("client was written: %q", rec.Body.Bytes())
		}
	})

	t.Run("sse done duration and cost", func(t *testing.T) {
		sse := []byte("data: {\"type\":\"transcript.text.done\",\"text\":\"hi\",\"usage\":{\"type\":\"duration\",\"seconds\":2.5,\"cost\":0.05}}\n\ndata: [DONE]\n\n")
		up, _ := startTranscriptionUpstream(t, http.StatusOK, "text/event-stream", sse)
		body, ct := transcriptionForm(t)
		rec := httptest.NewRecorder()
		res, status, err := p.TranscriptionsStream(context.Background(), "", up.URL+"/v1", "up-model", body, ct, rec, rec, nil)
		if err != nil || status != http.StatusOK {
			t.Fatalf("TranscriptionsStream = (%+v, %d, %v)", res, status, err)
		}
		if !bytes.Equal(rec.Body.Bytes(), sse) {
			t.Fatalf("client SSE = %q, want upstream bytes %q", rec.Body.Bytes(), sse)
		}
		if res == nil || res.Usage == nil {
			t.Fatalf("result = %+v, want Usage", res)
		}
		if res.Usage.InputAudioSeconds != 2.5 {
			t.Fatalf("InputAudioSeconds = %v, want 2.5", res.Usage.InputAudioSeconds)
		}
		if res.Usage.ReportedCost == nil || *res.Usage.ReportedCost != 0.05 {
			t.Fatalf("ReportedCost = %v, want 0.05", res.Usage.ReportedCost)
		}
	})

	t.Run("sse done without trailing newline", func(t *testing.T) {
		sse := []byte("data: {\"type\":\"transcript.text.delta\",\"delta\":\"hi\"}\n\ndata: [DONE]")
		up, _ := startTranscriptionUpstream(t, http.StatusOK, "text/event-stream", sse)
		body, ct := transcriptionForm(t)
		rec := httptest.NewRecorder()
		res, status, err := p.TranscriptionsStream(context.Background(), "", up.URL+"/v1", "up-model", body, ct, rec, rec, nil)
		if err != nil || status != http.StatusOK {
			t.Fatalf("TranscriptionsStream = (%+v, %d, %v)", res, status, err)
		}
		want := append(append([]byte{}, sse...), []byte("\n\n")...)
		if !bytes.Equal(rec.Body.Bytes(), want) {
			t.Fatalf("client SSE = %q, want %q (terminate [DONE] event with blank line)", rec.Body.Bytes(), want)
		}
		if res == nil || !res.Streamed || res.ContentType != "text/event-stream" {
			t.Fatalf("result = %+v, want Streamed=true text/event-stream", res)
		}
	})
}

func TestTranscriptions_InvalidMultipartRejected(t *testing.T) {
	up, got := startTranscriptionUpstream(t, http.StatusOK, "application/json", []byte(`{"text":"ok"}`))
	p := provider.GetProvider(protocol.TypeOpenAITranscriptions)
	validBody, validCT := imageEditBody(t, imageEditTestField{name: "model", value: "m"})
	boundary := ctBoundary(t, validCT)
	closeIdx := bytes.LastIndex(validBody, []byte("--"+boundary+"--"))
	if closeIdx < 0 {
		t.Fatalf("valid multipart body missing closing boundary: %q", validBody)
	}
	dupBody, dupCT := imageEditBody(t,
		imageEditTestField{name: "model", value: "m1"},
		imageEditTestField{name: "model", value: "m2"},
	)
	fileModelBody, fileModelCT := imageEditBody(t,
		imageEditTestField{name: "model", value: "m", filename: "m.wav", contentType: "audio/wav"},
	)
	cases := []struct {
		name string
		body []byte
		ct   string
	}{
		{name: "missing boundary", body: []byte("x"), ct: "multipart/form-data"},
		{name: "empty body", body: nil, ct: "multipart/form-data; boundary=" + boundary},
		{name: "truncated before closing delimiter", body: validBody[:closeIdx], ct: validCT},
		{name: "missing closing boundary", body: []byte(imageEditModelPartRaw(boundary, "m")), ct: "multipart/form-data; boundary=" + boundary},
		{name: "model as file part", body: fileModelBody, ct: fileModelCT},
		{name: "duplicate model", body: dupBody, ct: dupCT},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := p.Transcriptions(context.Background(), "", up.URL+"/v1", "up-model", tc.body, tc.ct, nil)
			if !errors.Is(err, provider.ErrInvalidMultipartBody) {
				t.Fatalf("Transcriptions err = %v, want ErrInvalidMultipartBody", err)
			}
			_, _, err = p.TranscriptionsStream(context.Background(), "", up.URL+"/v1", "up-model", tc.body, tc.ct, httptest.NewRecorder(), nil, nil)
			if !errors.Is(err, provider.ErrInvalidMultipartBody) {
				t.Fatalf("TranscriptionsStream err = %v, want ErrInvalidMultipartBody", err)
			}
		})
	}
	if _, hit := got.snapshot(); hit {
		t.Fatal("upstream received a request for invalid multipart body")
	}
}

// TestTranscriptions_Non2xxLargeErrorBodyNotTruncated 证明非 2xx 错误体走 ReadUpstreamBody
// （64 MiB 上限）而非 1 MiB 截断：1.5 MiB 错误体必须完整回传。
func TestTranscriptions_Non2xxLargeErrorBodyNotTruncated(t *testing.T) {
	bigBody := bytes.Repeat([]byte("E"), (1<<20)+(1<<19)) // 1.5 MiB
	p := provider.GetProvider(protocol.TypeOpenAITranscriptions)

	t.Run("non-stream", func(t *testing.T) {
		up, _ := startTranscriptionUpstream(t, http.StatusBadRequest, "application/json", bigBody)
		body, ct := transcriptionForm(t)
		res, status, err := p.Transcriptions(context.Background(), "", up.URL+"/v1", "up-model", body, ct, nil)
		if err != nil || status != http.StatusBadRequest {
			t.Fatalf("Transcriptions = (%+v, %d, %v), want status 400", res, status, err)
		}
		if res == nil || !bytes.Equal(res.Body, bigBody) {
			gotLen := 0
			if res != nil {
				gotLen = len(res.Body)
			}
			t.Fatalf("body len = %d, want %d (must not truncate at 1 MiB)", gotLen, len(bigBody))
		}
		if res.Streamed || res.Usage != nil {
			t.Fatalf("result = %+v, want Streamed=false Usage=nil", res)
		}
	})

	t.Run("stream not written", func(t *testing.T) {
		up, _ := startTranscriptionUpstream(t, http.StatusBadRequest, "application/json", bigBody)
		body, ct := transcriptionForm(t)
		rec := httptest.NewRecorder()
		res, status, err := p.TranscriptionsStream(context.Background(), "", up.URL+"/v1", "up-model", body, ct, rec, rec, nil)
		if err != nil || status != http.StatusBadRequest {
			t.Fatalf("TranscriptionsStream = (%+v, %d, %v), want status 400", res, status, err)
		}
		if res == nil || !bytes.Equal(res.Body, bigBody) {
			gotLen := 0
			if res != nil {
				gotLen = len(res.Body)
			}
			t.Fatalf("body len = %d, want %d (must not truncate at 1 MiB)", gotLen, len(bigBody))
		}
		if res.Streamed || res.Usage != nil {
			t.Fatalf("result = %+v, want Streamed=false Usage=nil", res)
		}
		if rec.Body.Len() != 0 || rec.Flushed || rec.Header().Get("Content-Type") != "" {
			t.Fatalf("client was written: body len=%d flushed=%v ct=%q", rec.Body.Len(), rec.Flushed, rec.Header().Get("Content-Type"))
		}
	})
}

// TestTranscriptions_Non2xxReadErrorPropagated 用 Content-Length 大于实际写入字节的 mock 上游
// 稳定触发响应体读取 unexpected EOF：非 2xx 读取失败必须作为 error 返回，不返回截断体、不写 w。
func TestTranscriptions_Non2xxReadErrorPropagated(t *testing.T) {
	allowPrivateForTest(t)
	p := provider.GetProvider(protocol.TypeOpenAITranscriptions)
	newTruncatedUpstream := func(t *testing.T) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":`)
			// 返回时响应体不足 Content-Length，服务端关闭连接，客户端读取得到 unexpected EOF。
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	t.Run("non-stream", func(t *testing.T) {
		up := newTruncatedUpstream(t)
		body, ct := transcriptionForm(t)
		res, status, err := p.Transcriptions(context.Background(), "", up.URL+"/v1", "up-model", body, ct, nil)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("Transcriptions err = %v, want wrapped io.ErrUnexpectedEOF", err)
		}
		if res != nil || status != 0 {
			t.Fatalf("result = (%+v, %d), want (nil, 0)", res, status)
		}
	})

	t.Run("stream not written", func(t *testing.T) {
		up := newTruncatedUpstream(t)
		body, ct := transcriptionForm(t)
		rec := httptest.NewRecorder()
		res, status, err := p.TranscriptionsStream(context.Background(), "", up.URL+"/v1", "up-model", body, ct, rec, rec, nil)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("TranscriptionsStream err = %v, want wrapped io.ErrUnexpectedEOF", err)
		}
		if res != nil || status != 0 {
			t.Fatalf("result = (%+v, %d), want (nil, 0)", res, status)
		}
		if rec.Body.Len() != 0 || rec.Flushed || rec.Header().Get("Content-Type") != "" {
			t.Fatalf("client was written: body len=%d flushed=%v ct=%q", rec.Body.Len(), rec.Flushed, rec.Header().Get("Content-Type"))
		}
	})
}

// TestTranscriptions_Non200SuccessNotParsed 证明仅 200 解析 usage/duration；
// 201/204 等其它 2xx 不产出 Usage（nil）、响应体原样返回、不写 w、Streamed=false。
func TestTranscriptions_Non200SuccessNotParsed(t *testing.T) {
	p := provider.GetProvider(protocol.TypeOpenAITranscriptions)
	usageBody := []byte(`{"text":"hi","duration":3.5,"usage":{"type":"tokens","input_tokens":7,"output_tokens":2,"total_tokens":9}}`)

	t.Run("non-stream 201", func(t *testing.T) {
		up, _ := startTranscriptionUpstream(t, http.StatusCreated, "application/json", usageBody)
		body, ct := transcriptionForm(t)
		res, status, err := p.Transcriptions(context.Background(), "", up.URL+"/v1", "up-model", body, ct, nil)
		if err != nil || status != http.StatusCreated {
			t.Fatalf("Transcriptions = (%+v, %d, %v), want status 201", res, status, err)
		}
		if res == nil || res.Usage != nil || res.Streamed || !bytes.Equal(res.Body, usageBody) || res.ContentType != "application/json" {
			t.Fatalf("result = %+v, want Usage=nil Streamed=false body preserved ContentType=application/json", res)
		}
	})

	t.Run("non-stream 204", func(t *testing.T) {
		up, _ := startTranscriptionUpstream(t, http.StatusNoContent, "application/json", nil)
		body, ct := transcriptionForm(t)
		res, status, err := p.Transcriptions(context.Background(), "", up.URL+"/v1", "up-model", body, ct, nil)
		if err != nil || status != http.StatusNoContent {
			t.Fatalf("Transcriptions = (%+v, %d, %v), want status 204", res, status, err)
		}
		if res == nil || res.Usage != nil || res.Streamed || len(res.Body) != 0 {
			t.Fatalf("result = %+v, want Usage=nil Streamed=false empty body", res)
		}
	})

	t.Run("stream 201 non-sse", func(t *testing.T) {
		up, _ := startTranscriptionUpstream(t, http.StatusCreated, "application/json", usageBody)
		body, ct := transcriptionForm(t)
		rec := httptest.NewRecorder()
		res, status, err := p.TranscriptionsStream(context.Background(), "", up.URL+"/v1", "up-model", body, ct, rec, rec, nil)
		if err != nil || status != http.StatusCreated {
			t.Fatalf("TranscriptionsStream = (%+v, %d, %v), want status 201", res, status, err)
		}
		if res == nil || res.Usage != nil || res.Streamed || !bytes.Equal(res.Body, usageBody) {
			t.Fatalf("result = %+v, want Usage=nil Streamed=false body preserved", res)
		}
		if rec.Body.Len() != 0 || rec.Flushed || rec.Header().Get("Content-Type") != "" {
			t.Fatalf("client was written: body len=%d flushed=%v ct=%q", rec.Body.Len(), rec.Flushed, rec.Header().Get("Content-Type"))
		}
	})

	t.Run("stream 201 sse buffered", func(t *testing.T) {
		sse := []byte("data: {\"type\":\"transcript.text.done\",\"text\":\"hi\",\"usage\":{\"type\":\"tokens\",\"input_tokens\":5,\"output_tokens\":1,\"total_tokens\":6}}\n\ndata: [DONE]\n\n")
		up, _ := startTranscriptionUpstream(t, http.StatusCreated, "text/event-stream", sse)
		body, ct := transcriptionForm(t)
		rec := httptest.NewRecorder()
		res, status, err := p.TranscriptionsStream(context.Background(), "", up.URL+"/v1", "up-model", body, ct, rec, rec, nil)
		if err != nil || status != http.StatusCreated {
			t.Fatalf("TranscriptionsStream = (%+v, %d, %v), want status 201", res, status, err)
		}
		if res == nil || res.Usage != nil || res.Streamed || !bytes.Equal(res.Body, sse) || res.ContentType != "text/event-stream" {
			t.Fatalf("result = %+v, want Usage=nil Streamed=false SSE body preserved", res)
		}
		if rec.Body.Len() != 0 || rec.Flushed || rec.Header().Get("Content-Type") != "" {
			t.Fatalf("client was written: body len=%d flushed=%v ct=%q", rec.Body.Len(), rec.Flushed, rec.Header().Get("Content-Type"))
		}
	})
}
