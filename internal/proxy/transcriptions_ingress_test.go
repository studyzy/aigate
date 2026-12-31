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

package proxy_test

// 本文件钉住语音转写入口 /v1/audio/transcriptions（及别名 /audio/transcriptions）：
// multipart 校验、model 表单改写与文件字节透传、上传文件时长估算、token/秒价用量记账、
// SSE 透传与尾帧门、非 2xx 透传与 fallback、协议族隔离与成本配额估算。

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/model"
)

// transcriptionFormField 复用图片编辑入口测试的 multipart 字段描述（同一包内复用）。
type transcriptionFormField = imageEditIngressField

// transcriptionPart 复用图片编辑入口测试的 part 解析结果。
type transcriptionPart = imageEditIngressPart

// transcriptionModel 返回一个 openai-transcriptions 协议的上游模型（未入库）。
func transcriptionModel(modelID, upstreamURL string) *model.AIModel {
	m := newProviderModel(modelID, upstreamURL)
	m.Protocols = []string{model.ModelTypeTranscriptions}
	m.Provider = "openai"
	m.BillingMode = model.BillingModePerToken
	return m
}

// transcriptionWAV 构造标准 44 字节头的 PCM WAV（单声道、8000Hz、16 位、byteRate=16000），
// 数据长度按 1 秒 = 16000 字节，供时长嗅探得到整数秒。
func transcriptionWAV(seconds int) []byte {
	const byteRate = 16000
	data := make([]byte, byteRate*seconds)
	out := make([]byte, 0, 44+len(data))
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(36+len(data)))
	out = append(out, "WAVE"...)
	out = append(out, "fmt "...)
	out = binary.LittleEndian.AppendUint32(out, 16)
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = binary.LittleEndian.AppendUint32(out, 8000)
	out = binary.LittleEndian.AppendUint32(out, byteRate)
	out = binary.LittleEndian.AppendUint16(out, 2)
	out = binary.LittleEndian.AppendUint16(out, 16)
	out = append(out, "data"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	out = append(out, data...)
	return out
}

// buildTranscriptionForm 复用图片编辑入口测试的 multipart 构造器。
func buildTranscriptionForm(t *testing.T, fields ...transcriptionFormField) ([]byte, string) {
	t.Helper()
	return buildImageEditIngressBody(t, fields...)
}

// parseTranscriptionParts 解析 mock 上游收到的 multipart 请求。
func parseTranscriptionParts(t *testing.T, contentType string, body []byte) []transcriptionPart {
	t.Helper()
	return parseImageEditIngressBody(t, contentType, body)
}

// postTranscriptions 向被测网关发出一次转写请求。
func postTranscriptions(
	t *testing.T,
	e *env,
	path, token string,
	body []byte,
	contentType string,
) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.server.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build transcription request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do transcription request: %v", err)
	}
	return resp
}

// transcriptionTestSSE 按 data 事件组装 SSE 响应体。
func transcriptionTestSSE(events ...string) string {
	var b strings.Builder
	for _, ev := range events {
		b.WriteString("data: ")
		b.WriteString(ev)
		b.WriteString("\n\n")
	}
	return b.String()
}

// findTranscriptionPart 返回指定 name 的第一个 part 与是否存在。
func findTranscriptionPart(parts []transcriptionPart, name string) (transcriptionPart, bool) {
	for _, p := range parts {
		if p.name == name {
			return p, true
		}
	}
	return transcriptionPart{}, false
}

// TestTranscriptions_NonStreamForwardAndUsage 验证非流式转写：mock 上游路径、model 改写、
// 文件字节不变、Content-Type 带 boundary、响应逐字节透传与 token 用量记账。
func TestTranscriptions_NonStreamForwardAndUsage(t *testing.T) {
	t.Parallel()

	const reply = `{"text":"hello world","usage":{"type":"tokens","input_tokens":10,"output_tokens":2,"total_tokens":12,"input_token_details":{"audio_tokens":4}}}`
	e := newSpeechBillingEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, reply)
	})
	_, token, pm := bindSpeechRoute(t, e, "svc-stt", transcriptionModel("up-stt", e.upstream.URL))
	mustCreateSpeechPrice(t, e.store, pm.ID, func(p *model.AIModelPrice) {
		p.BaseInputNanos = 1_000_000
		p.BaseOutputNanos = 2_000_000
		p.BaseInputAudioNanos = 3_000_000
	})

	wav := transcriptionWAV(1)
	body, ct := buildTranscriptionForm(t,
		transcriptionFormField{name: "model", value: "svc-stt"},
		transcriptionFormField{name: "response_format", value: "json"},
		transcriptionFormField{name: "stream", value: "false"},
		transcriptionFormField{name: "file", value: string(wav), filename: "audio.wav", contentType: "audio/wav"},
	)
	resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
	assertStatus(t, resp, http.StatusOK)
	if got := resp.Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want upstream value", got)
	}
	if got := readBody(t, resp); got != reply {
		t.Fatalf("response body = %s, want byte-for-byte %s", got, reply)
	}
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
	if got := e.rec.Path(); got != "/audio/transcriptions" {
		t.Fatalf("upstream path = %q, want /audio/transcriptions", got)
	}
	upCT := e.rec.Header("Content-Type")
	if !strings.HasPrefix(upCT, "multipart/form-data; boundary=") {
		t.Fatalf("upstream Content-Type = %q, want multipart/form-data with boundary", upCT)
	}
	parts := parseTranscriptionParts(t, upCT, e.rec.RawBody())
	modelPart, ok := findTranscriptionPart(parts, "model")
	if !ok || modelPart.value != "up-stt" {
		t.Fatalf("upstream model part = %+v, want up-stt", modelPart)
	}
	filePart, ok := findTranscriptionPart(parts, "file")
	if !ok {
		t.Fatalf("upstream parts missing file: %+v", parts)
	}
	if filePart.filename != "audio.wav" || filePart.contentType != "audio/wav" {
		t.Fatalf("upstream file meta = %+v, want audio.wav audio/wav", filePart)
	}
	if filePart.value != string(wav) {
		t.Fatalf("upstream file bytes changed: got %d bytes, want %d", len(filePart.value), len(wav))
	}
	if strings.Contains(string(e.rec.RawBody()), "__aigate_audio_seconds") {
		t.Fatalf("internal audio seconds key leaked into upstream form: %s", e.rec.RawBody())
	}

	read := waitUsageLogRows(t, e.dsn, 1)
	row := latestUsageLog(t, read)
	if row.Endpoint != "/v1/audio/transcriptions" {
		t.Fatalf("Endpoint = %q, want /v1/audio/transcriptions", row.Endpoint)
	}
	if row.ProviderModelID != pm.ID || row.StatusCode != http.StatusOK {
		t.Fatalf("usage row = provider %d status %d, want %d/200", row.ProviderModelID, row.StatusCode, pm.ID)
	}
	if row.PromptTokens != 10 || row.CompletionTokens != 2 || row.TotalTokens != 12 || row.PromptAudioTokens != 4 {
		t.Fatalf("token usage = prompt %d completion %d total %d prompt_audio %d, want 10/2/12/4",
			row.PromptTokens, row.CompletionTokens, row.TotalTokens, row.PromptAudioTokens)
	}
	if row.InputAudioSeconds != 1.0 {
		t.Fatalf("InputAudioSeconds = %v, want uploaded 1.0", row.InputAudioSeconds)
	}
	if row.CostVendorNanos != 22 {
		t.Fatalf("CostVendorNanos = %d, want 22", row.CostVendorNanos)
	}
}

// TestTranscriptions_AliasRouteAndPerSecondFromFileDuration 验证别名路由与秒价计价：
// 上游返回无时长 JSON 时用上传文件秒数补 InputAudioSeconds，成本按秒价计算，响应体不改写。
func TestTranscriptions_AliasRouteAndPerSecondFromFileDuration(t *testing.T) {
	t.Parallel()

	const reply = `{"text":"hi"}`
	e := newSpeechBillingEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, reply)
	})
	_, token, pm := bindSpeechRoute(t, e, "svc-stt", transcriptionModel("up-stt", e.upstream.URL))
	mustCreateSpeechPrice(t, e.store, pm.ID, func(p *model.AIModelPrice) {
		p.BaseOutputSecondNanos = 1_000_000_000
	})

	body, ct := buildTranscriptionForm(t,
		transcriptionFormField{name: "model", value: "svc-stt"},
		transcriptionFormField{name: "response_format", value: "json"},
		transcriptionFormField{name: "file", value: string(transcriptionWAV(1)), filename: "audio.wav", contentType: "audio/wav"},
	)
	resp := postTranscriptions(t, e, "/audio/transcriptions", token, body, ct)
	assertStatus(t, resp, http.StatusOK)
	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if got := readBody(t, resp); got != reply {
		t.Fatalf("response body = %s, want original reply without synthesized usage", got)
	}
	if strings.Contains(reply, "usage") {
		t.Fatalf("test fixture reply should not contain usage: %s", reply)
	}

	read := waitUsageLogRows(t, e.dsn, 1)
	row := latestUsageLog(t, read)
	if row.InputAudioSeconds != 1.0 {
		t.Fatalf("InputAudioSeconds = %v, want 1.0", row.InputAudioSeconds)
	}
	if row.CostVendorNanos != 1_000_000_000 {
		t.Fatalf("CostVendorNanos = %d, want 1000000000 (per-second price)", row.CostVendorNanos)
	}
	if row.Endpoint != "/v1/audio/transcriptions" {
		t.Fatalf("Endpoint = %q, want /v1/audio/transcriptions", row.Endpoint)
	}
	if row.ProviderModelID != pm.ID || row.StatusCode != http.StatusOK {
		t.Fatalf("usage row = provider %d status %d, want %d/200", row.ProviderModelID, row.StatusCode, pm.ID)
	}
}

// TestTranscriptions_StreamSSEAndAccounting 验证流式转写：SSE 逐字节透传与用量记账、
// 记账失败时尾帧门丢弃末事件并告警、stream=true 的上游非 SSE 响应走缓冲记账。
func TestTranscriptions_StreamSSEAndAccounting(t *testing.T) {
	t.Run("sse stream and usage", func(t *testing.T) {
		sse := transcriptionTestSSE(
			`{"type":"transcript.text.delta","delta":"hi"}`,
			`{"type":"transcript.text.done","usage":{"type":"tokens","input_tokens":10,"output_tokens":5,"total_tokens":15,"input_token_details":{"audio_tokens":6}}}`,
			"[DONE]",
		)
		e := newSpeechBillingEnv(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, sse)
		})
		_, token, pm := bindSpeechRoute(t, e, "svc-stt", transcriptionModel("up-stt", e.upstream.URL))
		mustCreateSpeechPrice(t, e.store, pm.ID, func(p *model.AIModelPrice) {
			p.BaseInputNanos = 1_000_000
			p.BaseOutputNanos = 2_000_000
			p.BaseInputAudioNanos = 3_000_000
		})

		body, ct := buildTranscriptionForm(t,
			transcriptionFormField{name: "model", value: "svc-stt"},
			transcriptionFormField{name: "stream", value: "true"},
			transcriptionFormField{name: "file", value: string(transcriptionWAV(1)), filename: "audio.wav", contentType: "audio/wav"},
		)
		resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
		assertStatus(t, resp, http.StatusOK)
		if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
			t.Fatalf("Content-Type = %q, want text/event-stream", got)
		}
		if got := readBody(t, resp); got != sse {
			t.Fatalf("client SSE = %q, want %q", got, sse)
		}
		if got := e.rec.Path(); got != "/audio/transcriptions" {
			t.Fatalf("upstream path = %q, want /audio/transcriptions", got)
		}
		parts := parseTranscriptionParts(t, e.rec.Header("Content-Type"), e.rec.RawBody())
		if p, ok := findTranscriptionPart(parts, "model"); !ok || p.value != "up-stt" {
			t.Fatalf("upstream model part = %+v, want up-stt", p)
		}
		if p, ok := findTranscriptionPart(parts, "stream"); !ok || p.value != "true" {
			t.Fatalf("upstream stream part = %+v, want true", p)
		}

		read := waitUsageLogRows(t, e.dsn, 1)
		row := latestUsageLog(t, read)
		if row.PromptTokens != 10 || row.CompletionTokens != 5 || row.TotalTokens != 15 || row.PromptAudioTokens != 6 {
			t.Fatalf("token usage = prompt %d completion %d total %d prompt_audio %d, want 10/5/15/6",
				row.PromptTokens, row.CompletionTokens, row.TotalTokens, row.PromptAudioTokens)
		}
		if row.InputAudioSeconds != 1.0 {
			t.Fatalf("InputAudioSeconds = %v, want uploaded fallback 1.0", row.InputAudioSeconds)
		}
		if row.CostVendorNanos != 32 {
			t.Fatalf("CostVendorNanos = %d, want 32", row.CostVendorNanos)
		}
		if row.Endpoint != "/v1/audio/transcriptions" || row.StatusCode != http.StatusOK {
			t.Fatalf("usage row endpoint/status = %q/%d, want /v1/audio/transcriptions/200",
				row.Endpoint, row.StatusCode)
		}
	})

	t.Run("sse terminal event dropped on accounting failure", func(t *testing.T) {
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
		t.Cleanup(func() { slog.SetDefault(previous) })

		sse := transcriptionTestSSE(
			`{"type":"transcript.text.delta","delta":"hi"}`,
			`{"type":"transcript.text.done","usage":{"type":"tokens","input_tokens":10,"output_tokens":5,"total_tokens":15}}`,
			"[DONE]",
		)
		rec := &fakeUsageRecorder{err: errors.New("ledger unavailable")}
		e := newEnvWithUsageRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, sse)
		}, rec)
		_, token, _ := bindSpeechRoute(t, e, "svc-stt", transcriptionModel("up-stt", e.upstream.URL))

		body, ct := buildTranscriptionForm(t,
			transcriptionFormField{name: "model", value: "svc-stt"},
			transcriptionFormField{name: "stream", value: "true"},
			transcriptionFormField{name: "file", value: string(transcriptionWAV(1)), filename: "audio.wav", contentType: "audio/wav"},
		)
		resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
		assertStatus(t, resp, http.StatusOK)
		out := readBody(t, resp)
		if strings.Contains(out, "[DONE]") {
			t.Fatalf("accounting failure must drop terminal event: %s", out)
		}
		if !strings.Contains(out, "transcript.text.done") {
			t.Fatalf("completed earlier events must reach client: %s", out)
		}
		if got := logs.String(); !strings.Contains(got, "audio_usage_record_failed") {
			t.Fatalf("logs = %q, want audio_usage_record_failed alert", got)
		}
		calls, entries := rec.snapshot()
		if calls != 1 || len(entries) != 1 || entries[0].StatusCode != http.StatusOK {
			t.Fatalf("Record calls/entries = %d/%+v, want one 200 accounting attempt", calls, entries)
		}
		if entries[0].InputAudioSeconds != 1.0 {
			t.Fatalf("recorded InputAudioSeconds = %v, want uploaded fallback 1.0", entries[0].InputAudioSeconds)
		}
	})

	t.Run("stream request with non-SSE upstream buffers", func(t *testing.T) {
		const reply = `{"text":"buffered reply"}`
		e := newSpeechBillingEnv(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, reply)
		})
		_, token, pm := bindSpeechRoute(t, e, "svc-stt", transcriptionModel("up-stt", e.upstream.URL))
		mustCreateSpeechPrice(t, e.store, pm.ID, func(p *model.AIModelPrice) {
			p.BaseOutputSecondNanos = 1_000_000_000
		})

		body, ct := buildTranscriptionForm(t,
			transcriptionFormField{name: "model", value: "svc-stt"},
			transcriptionFormField{name: "stream", value: "true"},
			transcriptionFormField{name: "file", value: string(transcriptionWAV(1)), filename: "audio.wav", contentType: "audio/wav"},
		)
		resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
		assertStatus(t, resp, http.StatusOK)
		if got := resp.Header.Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json", got)
		}
		if got := readBody(t, resp); got != reply {
			t.Fatalf("response body = %s, want buffered %s", got, reply)
		}
		read := waitUsageLogRows(t, e.dsn, 1)
		row := latestUsageLog(t, read)
		if row.StatusCode != http.StatusOK || row.InputAudioSeconds != 1.0 || row.CostVendorNanos != 1_000_000_000 {
			t.Fatalf("usage row = status %d seconds %v cost %d, want 200/1.0/1000000000",
				row.StatusCode, row.InputAudioSeconds, row.CostVendorNanos)
		}
	})
}

// TestTranscriptions_MultipartErrors 验证入站 multipart 校验：非 multipart 415、
// 缺 boundary/截断/重复 model/file 型 model 400、超限 413，且均不触达上游。
func TestTranscriptions_MultipartErrors(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, `{"text":"ok"}`))
	_, token, _ := bindSpeechRoute(t, e, "svc-stt", transcriptionModel("up-stt", e.upstream.URL))

	rawCases := []struct {
		name        string
		body        []byte
		contentType string
		want        int
		wantMsg     string
	}{
		{
			name:        "json content type",
			body:        []byte("{}"),
			contentType: "application/json",
			want:        http.StatusUnsupportedMediaType,
			wantMsg:     "unsupported media type",
		},
		{
			name:        "no content type",
			body:        []byte("--x--"),
			contentType: "",
			want:        http.StatusUnsupportedMediaType,
			wantMsg:     "unsupported media type",
		},
		{
			name:        "missing boundary",
			body:        []byte("--x--"),
			contentType: "multipart/form-data",
			want:        http.StatusBadRequest,
			wantMsg:     "invalid multipart form body",
		},
		{
			name:        "malformed multipart",
			body:        []byte("garbage"),
			contentType: "multipart/form-data; boundary=x",
			want:        http.StatusBadRequest,
			wantMsg:     "invalid multipart form body",
		},
	}
	for _, tt := range rawCases {
		t.Run(tt.name, func(t *testing.T) {
			resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, tt.body, tt.contentType)
			assertStatus(t, resp, tt.want)
			if out := readBody(t, resp); !strings.Contains(out, tt.wantMsg) {
				t.Fatalf("body = %s, want message %q", out, tt.wantMsg)
			}
		})
	}

	formCases := []struct {
		name   string
		fields []transcriptionFormField
	}{
		{
			name: "missing model",
			fields: []transcriptionFormField{
				{name: "file", value: "data", filename: "audio.wav", contentType: "audio/wav"},
			},
		},
		{
			name: "empty model",
			fields: []transcriptionFormField{
				{name: "model", value: "  "},
				{name: "file", value: "data", filename: "audio.wav", contentType: "audio/wav"},
			},
		},
		{
			name: "duplicate model",
			fields: []transcriptionFormField{
				{name: "model", value: "svc-stt"},
				{name: "model", value: "svc-stt"},
				{name: "file", value: "data", filename: "audio.wav", contentType: "audio/wav"},
			},
		},
		{
			name: "model as file",
			fields: []transcriptionFormField{
				{name: "model", value: "svc-stt", filename: "m.wav", contentType: "audio/wav"},
				{name: "file", value: "data", filename: "audio.wav", contentType: "audio/wav"},
			},
		},
	}
	for _, tt := range formCases {
		t.Run(tt.name, func(t *testing.T) {
			body, ct := buildTranscriptionForm(t, tt.fields...)
			resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
			assertStatus(t, resp, http.StatusBadRequest)
			if out := readBody(t, resp); !strings.Contains(out, "model is required") {
				t.Fatalf("body = %s, want model required message", out)
			}
		})
	}

	const b = "aigate-boundary-test"
	rawModel := "--" + b + "\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nsvc-stt\r\n"
	truncatedCases := []struct {
		name string
		body []byte
	}{
		{name: "missing closing delimiter", body: []byte(rawModel)},
		{name: "trailing bare boundary", body: append([]byte(rawModel), []byte("--"+b)...)},
	}
	for _, tt := range truncatedCases {
		t.Run(tt.name, func(t *testing.T) {
			resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, tt.body, "multipart/form-data; boundary="+b)
			assertStatus(t, resp, http.StatusBadRequest)
			if out := readBody(t, resp); !strings.Contains(out, "invalid multipart form body") {
				t.Fatalf("body = %s, want invalid multipart message", out)
			}
		})
	}

	t.Run("body too large", func(t *testing.T) {
		e.handler.SetMaxRequestBodyBytes(64)
		body, ct := buildTranscriptionForm(t,
			transcriptionFormField{name: "model", value: "svc-stt"},
			transcriptionFormField{name: "file", value: strings.Repeat("x", 512), filename: "audio.wav", contentType: "audio/wav"},
		)
		resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
		assertStatus(t, resp, http.StatusRequestEntityTooLarge)
		if out := readBody(t, resp); !strings.Contains(out, "request body too large") {
			t.Fatalf("body = %s, want request body too large message", out)
		}
	})

	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0 for all invalid requests", got)
	}
}

// TestTranscriptions_Non2xxAndFallback 验证 503 fallback 到备候选（两者 model 各自改写）
// 与 400 原样透传错误体/状态/Content-Type 并只记录一行用量。
func TestTranscriptions_Non2xxAndFallback(t *testing.T) {
	t.Parallel()

	t.Run("5xx falls back and records backup only", func(t *testing.T) {
		var primaryRec, backupRec uploadRecorder
		primarySrv := startUploadUpstream(t, &primaryRec, http.StatusServiceUnavailable,
			`{"error":{"message":"primary down"}}`)
		backupSrv := startUploadUpstream(t, &backupRec, http.StatusOK, `{"text":"from backup"}`)
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{}`))

		primaryPM := withCompat(transcriptionModel("stt-primary", primarySrv.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn}))
		primaryPM = mustCreateProviderModel(t, e.store, primaryPM)
		backupPM := mustCreateProviderModel(t, e.store, transcriptionModel("stt-backup", backupSrv.URL))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0)
		seedCandidateChain(t, e.store, key, "svc-fallback", primaryPM, backupPM)

		const wavBytes = "FILE-BYTES-FALLBACK"
		body, ct := buildTranscriptionForm(t,
			transcriptionFormField{name: "model", value: "svc-fallback"},
			transcriptionFormField{name: "file", value: wavBytes, filename: "audio.wav", contentType: "audio/wav"},
		)
		resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
		assertStatus(t, resp, http.StatusOK)
		if got := resp.Header.Get("X-AIGate-Fallback-Model"); got != "stt-backup" {
			t.Fatalf("X-AIGate-Fallback-Model = %q, want stt-backup", got)
		}
		if got := readBody(t, resp); got != `{"text":"from backup"}` {
			t.Fatalf("response body = %s, want backup reply", got)
		}

		primaryCalls := primaryRec.snapshot()
		if len(primaryCalls) != 1 {
			t.Fatalf("primary calls = %d, want 1", len(primaryCalls))
		}
		backupCalls := backupRec.snapshot()
		if len(backupCalls) != 1 {
			t.Fatalf("backup calls = %d, want 1", len(backupCalls))
		}
		if primaryCalls[0].path != "/audio/transcriptions" || backupCalls[0].path != "/audio/transcriptions" {
			t.Fatalf("upstream paths = %q/%q, want /audio/transcriptions", primaryCalls[0].path, backupCalls[0].path)
		}
		primaryParts := parseTranscriptionParts(t, primaryCalls[0].contentType, primaryCalls[0].body)
		if p, ok := findTranscriptionPart(primaryParts, "model"); !ok || p.value != "stt-primary" {
			t.Fatalf("primary model part = %+v, want stt-primary", p)
		}
		backupParts := parseTranscriptionParts(t, backupCalls[0].contentType, backupCalls[0].body)
		if p, ok := findTranscriptionPart(backupParts, "model"); !ok || p.value != "stt-backup" {
			t.Fatalf("backup model part = %+v, want stt-backup", p)
		}
		if p, ok := findTranscriptionPart(backupParts, "file"); !ok || p.value != wavBytes {
			t.Fatalf("backup file part = %+v, want %q", p, wavBytes)
		}

		read := waitUsageLogRows(t, e.dsn, 1)
		row := latestUsageLog(t, read)
		if row.ProviderModelID != backupPM.ID || row.StatusCode != http.StatusOK {
			t.Fatalf("usage row = provider %d status %d, want backup %d/200",
				row.ProviderModelID, row.StatusCode, backupPM.ID)
		}
		if n := countRows(t, read, &model.LLMUsageLog{}); n != 1 {
			t.Fatalf("usage rows = %d, want exactly 1 (only final candidate)", n)
		}
	})

	t.Run("4xx passes through without fallback", func(t *testing.T) {
		const upstreamErr = `{"error":{"message":"bad audio","type":"invalid_request_error"}}`
		var primaryRec, backupRec uploadRecorder
		primarySrv := startUploadUpstream(t, &primaryRec, http.StatusBadRequest, upstreamErr)
		backupSrv := startUploadUpstream(t, &backupRec, http.StatusOK, `{"text":"unexpected"}`)
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{}`))

		primaryPM := withCompat(transcriptionModel("stt-bad", primarySrv.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn}))
		primaryPM = mustCreateProviderModel(t, e.store, primaryPM)
		backupPM := mustCreateProviderModel(t, e.store, transcriptionModel("stt-unused", backupSrv.URL))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0)
		seedCandidateChain(t, e.store, key, "svc-bad", primaryPM, backupPM)

		body, ct := buildTranscriptionForm(t,
			transcriptionFormField{name: "model", value: "svc-bad"},
			transcriptionFormField{name: "file", value: "data", filename: "audio.wav", contentType: "audio/wav"},
		)
		resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
		assertStatus(t, resp, http.StatusBadRequest)
		if got := resp.Header.Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json", got)
		}
		if got := readBody(t, resp); got != upstreamErr {
			t.Fatalf("error body = %s, want passthrough %s", got, upstreamErr)
		}
		if got := len(backupRec.snapshot()); got != 0 {
			t.Fatalf("backup calls = %d, want 0 for non-retryable 400", got)
		}
		read := waitUsageLogRows(t, e.dsn, 1)
		row := latestUsageLog(t, read)
		if row.ProviderModelID != primaryPM.ID || row.StatusCode != http.StatusBadRequest {
			t.Fatalf("usage row = provider %d status %d, want primary %d/400",
				row.ProviderModelID, row.StatusCode, primaryPM.ID)
		}
		if n := countRows(t, read, &model.LLMUsageLog{}); n != 1 {
			t.Fatalf("usage rows = %d, want exactly 1", n)
		}
	})
}

// TestTranscriptions_RequestFieldsAndEstimate 验证内部上传秒数字段不进入上游表单，
// 且成本配额预占估算包含秒价成本。
func TestTranscriptions_RequestFieldsAndEstimate(t *testing.T) {
	t.Parallel()

	t.Run("uploaded seconds kept internal and not forwarded", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{"text":"ok"}`))
		_, token, _ := bindSpeechRoute(t, e, "svc-stt", transcriptionModel("up-stt", e.upstream.URL))
		wav := transcriptionWAV(1)
		body, ct := buildTranscriptionForm(t,
			transcriptionFormField{name: "model", value: "svc-stt"},
			transcriptionFormField{name: "file", value: string(wav), filename: "audio.wav", contentType: "audio/wav"},
		)
		resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		parts := parseTranscriptionParts(t, e.rec.Header("Content-Type"), e.rec.RawBody())
		for _, p := range parts {
			if p.name == "__aigate_audio_seconds" || strings.Contains(p.value, "__aigate_audio_seconds") {
				t.Fatalf("internal seconds field leaked into upstream part %+v", p)
			}
		}
		if strings.Contains(string(e.rec.RawBody()), "__aigate_audio_seconds") {
			t.Fatalf("internal seconds field leaked into upstream raw body")
		}
		if p, ok := findTranscriptionPart(parts, "model"); !ok || p.value != "up-stt" {
			t.Fatalf("upstream model part = %+v, want up-stt", p)
		}
	})

	t.Run("quota cost estimate includes per-second price", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{"text":"ok"}`))
		key, token, pm := bindSpeechRoute(t, e, "svc-cost", transcriptionModel("up-cost", e.upstream.URL))
		mustCreateSpeechPrice(t, e.store, pm.ID, func(p *model.AIModelPrice) {
			p.BaseOutputSecondNanos = 2_000_000_000
		})
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
			"token_quota_rules": `[{"mode":"day","limit":1,"unit":"cost"}]`,
		}); err != nil {
			t.Fatalf("update key rules: %v", err)
		}
		e.handler.SetQuotaCostEstimator(billing.NewEngine(billing.NewStoreSource(e.store), time.UTC))

		body, ct := buildTranscriptionForm(t,
			transcriptionFormField{name: "model", value: "svc-cost"},
			transcriptionFormField{name: "file", value: string(transcriptionWAV(1)), filename: "audio.wav", contentType: "audio/wav"},
		)
		resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
		assertQuotaExceededUnit(t, resp, "cost", model.DefaultPlatformCurrency)
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("quota-exceeded request must not reach upstream, got %d calls", got)
		}
	})
}

// TestTranscriptions_RejectsOtherFamily 验证转写入口与其它协议族的双向隔离：
// 候选过滤阶段按既有一致口径返回 400 no available upstream model，且不发出上游请求。
func TestTranscriptions_RejectsOtherFamily(t *testing.T) {
	t.Parallel()

	t.Run("transcription entry with chat model", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		m := mustCreateProviderModel(t, e.store, newProviderModel("chat-up", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		body, ct := buildTranscriptionForm(t,
			transcriptionFormField{name: "model", value: "chat-up"},
			transcriptionFormField{name: "file", value: "data", filename: "audio.wav", contentType: "audio/wav"},
		)
		resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
		assertStatus(t, resp, http.StatusBadRequest)
		if out := readBody(t, resp); !strings.Contains(out, "no available upstream model") {
			t.Fatalf("body = %s, want no available upstream model", out)
		}
		if e.rec.Calls() != 0 {
			t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
		}
	})

	t.Run("chat entry with transcription model", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		m := mustCreateProviderModel(t, e.store, transcriptionModel("stt-up", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		resp := e.postChat(t, token, reqWithModel("stt-up"), nil)
		assertStatus(t, resp, http.StatusBadRequest)
		if out := readBody(t, resp); !strings.Contains(out, "no available upstream model") {
			t.Fatalf("body = %s, want no available upstream model", out)
		}
		if e.rec.Calls() != 0 {
			t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
		}
	})
}

// TestTranscriptions_DefaultContentType 验证上游未给 Content-Type 时按 response_format 映射默认值。
func TestTranscriptions_DefaultContentType(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		responseFormat string
		reply          string
		wantCT         string
	}{
		{name: "text maps to text/plain", responseFormat: "text", reply: "hello stt", wantCT: "text/plain"},
		{name: "srt maps to text/plain", responseFormat: "srt", reply: "1\n00:00:00,000 --> 00:00:01,000\nhi\n", wantCT: "text/plain"},
		{name: "json maps to application/json", responseFormat: "json", reply: `{"text":"hi"}`, wantCT: "application/json"},
		{name: "empty maps to application/json", responseFormat: "", reply: `{"text":"hi"}`, wantCT: "application/json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header()["Content-Type"] = nil
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.reply)
			})
			_, token, _ := bindSpeechRoute(t, e, "svc-stt", transcriptionModel("up-stt", e.upstream.URL))
			fields := []transcriptionFormField{
				{name: "model", value: "svc-stt"},
				{name: "file", value: "data", filename: "audio.wav", contentType: "audio/wav"},
			}
			if tc.responseFormat != "" {
				fields = append(fields, transcriptionFormField{name: "response_format", value: tc.responseFormat})
			}
			body, ct := buildTranscriptionForm(t, fields...)
			resp := postTranscriptions(t, e, "/v1/audio/transcriptions", token, body, ct)
			assertStatus(t, resp, http.StatusOK)
			if got := resp.Header.Get("Content-Type"); got != tc.wantCT {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantCT)
			}
			if got := readBody(t, resp); got != tc.reply {
				t.Fatalf("response body = %q, want %q", got, tc.reply)
			}
		})
	}
}
