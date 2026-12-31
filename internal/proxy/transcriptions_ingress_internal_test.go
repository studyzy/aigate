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

// 白盒单测：转写入口的 multipart 解析、上传秒数估算、成本预估口径、
// 默认媒体类型映射与协议族守卫文案常量。

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"testing"

	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
)

// proxyTranscriptionFormPart 描述一个测试用 multipart 字段。
type proxyTranscriptionFormPart struct {
	name, value, filename string
}

// buildProxyTranscriptionForm 按给定顺序构造 multipart 请求。
func buildProxyTranscriptionForm(t *testing.T, parts ...proxyTranscriptionFormPart) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range parts {
		if p.filename != "" {
			h := make(textproto.MIMEHeader)
			h.Set("Content-Disposition",
				fmt.Sprintf(`form-data; name="%s"; filename="%s"`, p.name, p.filename))
			h.Set("Content-Type", "audio/wav")
			part, err := w.CreatePart(h)
			if err != nil {
				t.Fatalf("CreatePart: %v", err)
			}
			if _, err := io.WriteString(part, p.value); err != nil {
				t.Fatalf("write file part: %v", err)
			}
			continue
		}
		if err := w.WriteField(p.name, p.value); err != nil {
			t.Fatalf("WriteField: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return buf.Bytes(), w.FormDataContentType()
}

// proxyTranscriptionWAV 构造 byteRate=16000 的 1 秒标准 WAV。
func proxyTranscriptionWAV(seconds int) []byte {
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

func TestParseTranscriptionForm_FieldsAndDuration(t *testing.T) {
	t.Parallel()

	wav := proxyTranscriptionWAV(1)
	body, ct := buildProxyTranscriptionForm(t,
		proxyTranscriptionFormPart{name: "model", value: "svc-stt"},
		proxyTranscriptionFormPart{name: "response_format", value: "srt"},
		proxyTranscriptionFormPart{name: "stream", value: "1"},
		proxyTranscriptionFormPart{name: "file", value: string(wav), filename: "audio.wav"},
		proxyTranscriptionFormPart{name: "prompt", value: "ignore me"},
	)
	reqBody, responseFormat, stream, status, msg := parseTranscriptionForm(body, ct)
	if status != 0 || msg != "" {
		t.Fatalf("parse status/msg = %d/%q, want 0/empty", status, msg)
	}
	if !stream {
		t.Fatalf("stream = false, want true for form value 1")
	}
	if responseFormat != "srt" {
		t.Fatalf("responseFormat = %q, want srt", responseFormat)
	}
	if got := reqBody["model"]; got != "svc-stt" {
		t.Fatalf("reqBody[model] = %v, want svc-stt", got)
	}
	secs, ok := reqBody["__aigate_audio_seconds"].(float64)
	if !ok || secs != 1.0 {
		t.Fatalf("reqBody[__aigate_audio_seconds] = %#v, want float64 1.0", reqBody["__aigate_audio_seconds"])
	}
	if len(reqBody) != 2 {
		t.Fatalf("reqBody = %#v, want only model and internal seconds keys", reqBody)
	}

	bodyTrue, ctTrue := buildProxyTranscriptionForm(t,
		proxyTranscriptionFormPart{name: "model", value: "svc-stt"},
		proxyTranscriptionFormPart{name: "stream", value: "true"},
		proxyTranscriptionFormPart{name: "response_format", value: "text"},
		proxyTranscriptionFormPart{name: "file", value: string(wav), filename: "audio.wav"},
	)
	reqBody, responseFormat, stream, status, msg = parseTranscriptionForm(bodyTrue, ctTrue)
	if status != 0 || msg != "" || !stream || responseFormat != "text" {
		t.Fatalf("stream=true parse = status %d msg %q stream %v format %q", status, msg, stream, responseFormat)
	}
	if secs, ok := reqBody["__aigate_audio_seconds"].(float64); !ok || secs != 1.0 {
		t.Fatalf("stream=true parse seconds = %#v, want 1.0", reqBody["__aigate_audio_seconds"])
	}

	bodyFalse, ctFalse := buildProxyTranscriptionForm(t,
		proxyTranscriptionFormPart{name: "model", value: "svc-stt"},
		proxyTranscriptionFormPart{name: "stream", value: "false"},
		proxyTranscriptionFormPart{name: "file", value: "not-audio", filename: "audio.bin"},
	)
	reqBody, _, stream, status, msg = parseTranscriptionForm(bodyFalse, ctFalse)
	if status != 0 || msg != "" || stream {
		t.Fatalf("stream=false parse = status %d msg %q stream %v", status, msg, stream)
	}
	if _, exists := reqBody["__aigate_audio_seconds"]; exists {
		t.Fatalf("unknown audio duration must not set internal seconds key: %#v", reqBody)
	}
}

func TestParseTranscriptionForm_Errors(t *testing.T) {
	t.Parallel()

	const b = "aigate-internal-boundary"
	rawModel := "--" + b + "\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nsvc-stt\r\n"

	cases := []struct {
		name        string
		body        []byte
		contentType string
		wantStatus  int
		wantMsg     string
	}{
		{
			name:        "json media type",
			body:        []byte("{}"),
			contentType: "application/json",
			wantStatus:  http.StatusUnsupportedMediaType,
			wantMsg:     msgUnsupportedMediaType,
		},
		{
			name:        "empty media type",
			body:        []byte("--x--"),
			contentType: "",
			wantStatus:  http.StatusUnsupportedMediaType,
			wantMsg:     msgUnsupportedMediaType,
		},
		{
			name:        "missing boundary",
			body:        []byte(rawModel),
			contentType: "multipart/form-data",
			wantStatus:  http.StatusBadRequest,
			wantMsg:     msgInvalidMultipart,
		},
		{
			name:        "missing closing delimiter",
			body:        []byte(rawModel),
			contentType: "multipart/form-data; boundary=" + b,
			wantStatus:  http.StatusBadRequest,
			wantMsg:     msgInvalidMultipart,
		},
		{
			name:        "malformed body",
			body:        []byte("garbage"),
			contentType: "multipart/form-data; boundary=x",
			wantStatus:  http.StatusBadRequest,
			wantMsg:     msgInvalidMultipart,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, _, _, status, msg := parseTranscriptionForm(tt.body, tt.contentType)
			if status != tt.wantStatus || msg != tt.wantMsg {
				t.Fatalf("parse = status %d msg %q, want %d %q", status, msg, tt.wantStatus, tt.wantMsg)
			}
		})
	}

	formCases := []struct {
		name    string
		parts   []proxyTranscriptionFormPart
		wantMsg string
	}{
		{
			name: "missing model",
			parts: []proxyTranscriptionFormPart{
				{name: "file", value: "data", filename: "audio.wav"},
			},
			wantMsg: msgTranscriptionModelRequired,
		},
		{
			name: "empty model",
			parts: []proxyTranscriptionFormPart{
				{name: "model", value: "   "},
				{name: "file", value: "data", filename: "audio.wav"},
			},
			wantMsg: msgTranscriptionModelRequired,
		},
		{
			name: "duplicate model",
			parts: []proxyTranscriptionFormPart{
				{name: "model", value: "svc-stt"},
				{name: "model", value: "svc-stt"},
				{name: "file", value: "data", filename: "audio.wav"},
			},
			wantMsg: msgTranscriptionModelRequired,
		},
		{
			name: "model as file",
			parts: []proxyTranscriptionFormPart{
				{name: "model", value: "svc-stt", filename: "m.wav"},
				{name: "file", value: "data", filename: "audio.wav"},
			},
			wantMsg: msgTranscriptionModelRequired,
		},
	}
	for _, tt := range formCases {
		t.Run(tt.name, func(t *testing.T) {
			body, ct := buildProxyTranscriptionForm(t, tt.parts...)
			_, _, _, status, msg := parseTranscriptionForm(body, ct)
			if status != http.StatusBadRequest || msg != tt.wantMsg {
				t.Fatalf("parse = status %d msg %q, want 400 %q", status, msg, tt.wantMsg)
			}
		})
	}
}

func TestTranscriptionDefaultContentType(t *testing.T) {
	t.Parallel()

	cases := []struct {
		format string
		want   string
	}{
		{"", "application/json"},
		{"json", "application/json"},
		{"verbose_json", "application/json"},
		{"text", "text/plain"},
		{"TEXT", "text/plain"},
		{"srt", "text/plain"},
		{"vtt", "text/plain"},
		{" vtt ", "text/plain"},
	}
	for _, tc := range cases {
		if got := transcriptionDefaultContentType(tc.format); got != tc.want {
			t.Fatalf("transcriptionDefaultContentType(%q) = %q, want %q", tc.format, got, tc.want)
		}
	}
}

func TestTranscriptionGuard_ProtocolFamilyRejection(t *testing.T) {
	t.Parallel()

	if !provider.IsTranscriptionModelType(model.ModelTypeTranscriptions) {
		t.Fatalf("IsTranscriptionModelType(%q) = false", model.ModelTypeTranscriptions)
	}
	if provider.IsTranscriptionModelType(model.ModelTypeOpenAI) {
		t.Fatalf("IsTranscriptionModelType(%q) = true, want false", model.ModelTypeOpenAI)
	}
	if got := fmt.Sprintf(msgNotTranscriptionModel, model.ModelTypeTranscriptions); got != "model type openai-transcriptions does not support audio transcription" {
		t.Fatalf("transcription-route guard message = %q", got)
	}
}

func TestReserveTokenEstimateForTranscription(t *testing.T) {
	t.Parallel()

	got := reserveTokenEstimateFor(KindTranscription, map[string]any{"__aigate_audio_seconds": 1.5})
	want := billing.Tokens{Input: 1, InputAudioSeconds: 1.5}
	if got != want {
		t.Fatalf("reserveTokenEstimateFor(KindTranscription) = %+v, want %+v", got, want)
	}
	if got := reserveTokenEstimateFor(KindTranscription, map[string]any{}); got != (billing.Tokens{Input: 1}) {
		t.Fatalf("reserveTokenEstimateFor(KindTranscription, empty) = %+v, want Input=1 only", got)
	}

	edge := []struct {
		name string
		raw  any
		want float64
	}{
		{"int value ignored", 2, 0},
		{"string value ignored", "2.5", 0},
		{"negative ignored", -1.0, 0},
		{"zero", 0.0, 0},
		{"nan ignored", math.NaN(), 0},
		{"inf ignored", math.Inf(1), 0},
		{"valid", 2.25, 2.25},
	}
	for _, tc := range edge {
		body := map[string]any{"__aigate_audio_seconds": tc.raw}
		if got := estimateUploadedAudioSeconds(body); got != tc.want {
			t.Fatalf("%s: estimateUploadedAudioSeconds = %v, want %v", tc.name, got, tc.want)
		}
	}
	if got := estimateUploadedAudioSeconds(nil); got != 0 {
		t.Fatalf("estimateUploadedAudioSeconds(nil) = %v, want 0", got)
	}
}
