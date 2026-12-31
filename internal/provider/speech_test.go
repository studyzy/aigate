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

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/provider"
)

type capturedSpeechRequest struct {
	method         string
	path           string
	auth           string
	custom         string
	acceptEncoding string
	body           []byte
}

// startSpeechServer 起一个响应一次 /audio/speech 请求的 mock 上游，并把收到的请求送入 channel。
func startSpeechServer(
	t *testing.T,
	status int,
	contentType string,
	response []byte,
) (*httptest.Server, <-chan capturedSpeechRequest) {
	t.Helper()
	got := make(chan capturedSpeechRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- capturedSpeechRequest{
			method:         r.Method,
			path:           r.URL.Path,
			auth:           r.Header.Get("Authorization"),
			custom:         r.Header.Get("X-Test"),
			acceptEncoding: r.Header.Get("Accept-Encoding"),
			body:           body,
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write(response)
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

// speechSSEStream 按 data 事件组装 SSE 响应体。
func speechSSEStream(events ...string) []byte {
	var b strings.Builder
	for _, ev := range events {
		b.WriteString("data: ")
		b.WriteString(ev)
		b.WriteString("\n\n")
	}
	return []byte(b.String())
}

// makeWAV1s 构造 1 秒 48kHz 16-bit 单声道 WAV（byteRate=48000，data=48000 字节）。
func makeWAV1s() []byte {
	const dataLen = 48000
	buf := make([]byte, 44+dataLen)
	copy(buf[0:], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:], uint32(36+dataLen))
	copy(buf[8:], "WAVE")
	copy(buf[12:], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:], 16)
	binary.LittleEndian.PutUint16(buf[20:], 1)
	binary.LittleEndian.PutUint16(buf[22:], 1)
	binary.LittleEndian.PutUint32(buf[24:], 48000)
	binary.LittleEndian.PutUint32(buf[28:], 48000)
	binary.LittleEndian.PutUint16(buf[32:], 2)
	binary.LittleEndian.PutUint16(buf[34:], 16)
	copy(buf[36:], "data")
	binary.LittleEndian.PutUint32(buf[40:], uint32(dataLen))
	return buf
}

func speechProvider() provider.Provider {
	return provider.GetProvider("openai-speech")
}

// makeMP3Frames 构造 n 个 MPEG-1 Layer III 128kbps/44.1kHz 帧（每帧 417 字节、1152 采样）。
// 39 帧时长 ≈ 1.019 秒，按 floor(sec*speed*20) 在 speed=1 时为 20。
func makeMP3Frames(n int) []byte {
	const frameLen = 417
	buf := make([]byte, n*frameLen)
	for i := 0; i < n; i++ {
		off := i * frameLen
		buf[off] = 0xFF
		buf[off+1] = 0xFB
		buf[off+2] = 0x90
	}
	return buf
}

// TestSpeech_PathAuthModelRewrite 验证上游路径、鉴权、自定义头、model 改写与非注入请求形状。
func TestSpeech_PathAuthModelRewrite(t *testing.T) {
	allowPrivateForTest(t)

	respBody := []byte("ID3fake-mp3-bytes")
	srv, got := startSpeechServer(t, http.StatusOK, "audio/mpeg", respBody)
	reqBody := `{"model":"old","input":"hi","voice":"alloy","seed":9007199254740993,"big":12345678901234567890}`
	rec := httptest.NewRecorder()
	res, status, err := speechProvider().Speech(
		context.Background(), "sk-test", srv.URL+"/v1", "up-m", []byte(reqBody),
		rec, rec, map[string]string{"X-Test": "1"},
		provider.SpeechOptions{ResponseFormat: "mp3", Speed: 1, SpeedValid: true},
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("Speech = (%+v, %d, %v)", res, status, err)
	}
	capReq := <-got
	if capReq.method != http.MethodPost || capReq.path != "/v1/audio/speech" {
		t.Fatalf("request = %s %s, want POST /v1/audio/speech", capReq.method, capReq.path)
	}
	if capReq.auth != "Bearer sk-test" {
		t.Fatalf("Authorization = %q, want Bearer sk-test", capReq.auth)
	}
	if capReq.custom != "1" {
		t.Fatalf("X-Test = %q, want 1", capReq.custom)
	}
	wantReqBody := `{"model":"up-m","input":"hi","voice":"alloy","seed":9007199254740993,"big":12345678901234567890}`
	if string(capReq.body) != wantReqBody {
		t.Fatalf("upstream body = %s, want %s", capReq.body, wantReqBody)
	}
	if capReq.acceptEncoding == "identity" {
		t.Fatalf("Accept-Encoding = identity without ForceUsageSSE")
	}
	if !res.Streamed || res.ContentType != "audio/mpeg" {
		t.Fatalf("result = %+v", res)
	}
	if !bytes.Equal(rec.Body.Bytes(), respBody) {
		t.Fatalf("client body = %q, want %q", rec.Body.Bytes(), respBody)
	}
	if gotCT := rec.Header().Get("Content-Type"); gotCT != "audio/mpeg" {
		t.Fatalf("client Content-Type = %q, want audio/mpeg", gotCT)
	}
}

// TestSpeech_ForceUsageSSEDecodesToAudio 验证强制 SSE 注入、音频解码与时长计费 tokens。
func TestSpeech_ForceUsageSSEDecodesToAudio(t *testing.T) {
	allowPrivateForTest(t)

	pcm := bytes.Repeat([]byte{1, 2, 3, 4}, 12000) // 48000 字节 = 1 秒
	b64 := base64.StdEncoding.EncodeToString(pcm)
	sse := speechSSEStream(
		`{"type":"speech.audio.delta","audio":"`+b64+`"}`,
		`{"type":"speech.audio.done","usage":{"input_tokens":7,"output_tokens":999}}`,
		"[DONE]",
	)
	srv, got := startSpeechServer(t, http.StatusOK, "text/event-stream", sse)
	rec := httptest.NewRecorder()
	res, status, err := speechProvider().Speech(
		context.Background(), "sk-test", srv.URL+"/v1", "up-m",
		[]byte(`{"model":"old","input":"hi"}`),
		rec, rec, nil,
		provider.SpeechOptions{ForceUsageSSE: true, ResponseFormat: "pcm", Speed: 1, SpeedValid: true},
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("Speech = (%+v, %d, %v)", res, status, err)
	}
	capReq := <-got
	wantReqBody := `{"model":"up-m","input":"hi","stream_format":"sse"}`
	if string(capReq.body) != wantReqBody {
		t.Fatalf("upstream body = %s, want %s", capReq.body, wantReqBody)
	}
	if capReq.acceptEncoding != "identity" {
		t.Fatalf("Accept-Encoding = %q, want identity", capReq.acceptEncoding)
	}
	if !bytes.Equal(rec.Body.Bytes(), pcm) {
		t.Fatalf("client bytes = %d, want 48000 decoded pcm bytes", rec.Body.Len())
	}
	if gotCT := rec.Header().Get("Content-Type"); gotCT != "audio/pcm" {
		t.Fatalf("client Content-Type = %q, want audio/pcm", gotCT)
	}
	if !res.Streamed || res.ContentType != "audio/pcm" {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage == nil ||
		res.Usage.PromptTokens != 7 ||
		res.Usage.CompletionTokens != 20 ||
		res.Usage.CompletionAudioTokens != 20 ||
		res.Usage.TotalTokens != 27 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

// TestSpeech_CallerSpecifiedSSEPassthroughParsesUsage 验证调用方指定 SSE 时原样透传并解析 usage。
func TestSpeech_CallerSpecifiedSSEPassthroughParsesUsage(t *testing.T) {
	allowPrivateForTest(t)

	pcm := bytes.Repeat([]byte{9}, 48000)
	b64 := base64.StdEncoding.EncodeToString(pcm)
	sse := speechSSEStream(
		`{"type":"speech.audio.delta","audio":"`+b64+`"}`,
		`{"type":"speech.audio.done","usage":{"input_tokens":3,"output_tokens":9}}`,
		"[DONE]",
	)
	srv, got := startSpeechServer(t, http.StatusOK, "text/event-stream", sse)
	reqBody := `{"model":"old","input":"hi","stream_format":"sse","response_format":"pcm"}`
	rec := httptest.NewRecorder()
	res, status, err := speechProvider().Speech(
		context.Background(), "sk-test", srv.URL+"/v1", "up-m", []byte(reqBody),
		rec, rec, nil,
		provider.SpeechOptions{ForceUsageSSE: false, ResponseFormat: "pcm", Speed: 1, SpeedValid: true},
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("Speech = (%+v, %d, %v)", res, status, err)
	}
	capReq := <-got
	wantReqBody := `{"model":"up-m","input":"hi","stream_format":"sse","response_format":"pcm"}`
	if string(capReq.body) != wantReqBody {
		t.Fatalf("upstream body = %s, want %s", capReq.body, wantReqBody)
	}
	if capReq.acceptEncoding == "identity" {
		t.Fatalf("Accept-Encoding = identity without ForceUsageSSE")
	}
	if !bytes.Equal(rec.Body.Bytes(), sse) {
		t.Fatalf("client SSE bytes mismatch: %q", rec.Body.Bytes())
	}
	if gotCT := rec.Header().Get("Content-Type"); gotCT != "text/event-stream" {
		t.Fatalf("client Content-Type = %q, want text/event-stream", gotCT)
	}
	if !res.Streamed || res.ContentType != "text/event-stream" {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage == nil ||
		res.Usage.PromptTokens != 3 ||
		res.Usage.CompletionTokens != 9 ||
		res.Usage.CompletionAudioTokens != 9 ||
		res.Usage.TotalTokens != 12 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

// TestSpeech_AudioStreamDurationFallback 验证二进制音频流按时长与语速结算 tokens。
func TestSpeech_AudioStreamDurationFallback(t *testing.T) {
	allowPrivateForTest(t)

	wav := makeWAV1s()
	srv, _ := startSpeechServer(t, http.StatusOK, "audio/wav", wav)
	rec := httptest.NewRecorder()
	res, status, err := speechProvider().Speech(
		context.Background(), "sk-test", srv.URL+"/v1", "up-m",
		[]byte(`{"model":"old","input":"hi"}`),
		rec, rec, nil,
		provider.SpeechOptions{ForceUsageSSE: false, ResponseFormat: "wav", Speed: 2.0, SpeedValid: true},
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("Speech = (%+v, %d, %v)", res, status, err)
	}
	if !bytes.Equal(rec.Body.Bytes(), wav) {
		t.Fatalf("client body mismatch: got %d bytes, want %d", rec.Body.Len(), len(wav))
	}
	if gotCT := rec.Header().Get("Content-Type"); gotCT != "audio/wav" {
		t.Fatalf("client Content-Type = %q, want audio/wav", gotCT)
	}
	if !res.Streamed || res.ContentType != "audio/wav" {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage == nil ||
		res.Usage.PromptTokens != 0 ||
		res.Usage.CompletionTokens != 40 ||
		res.Usage.CompletionAudioTokens != 40 ||
		res.Usage.TotalTokens != 40 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

// TestSpeech_DefaultAndInvalidSpeed 验证 speed=1 走时长公式，SpeedValid=false 时按回退口径结算。
func TestSpeech_DefaultAndInvalidSpeed(t *testing.T) {
	allowPrivateForTest(t)

	t.Run("speed 1 uses duration formula", func(t *testing.T) {
		pcm := bytes.Repeat([]byte{1}, 48000)
		sse := speechSSEStream(
			`{"type":"speech.audio.delta","audio":"`+base64.StdEncoding.EncodeToString(pcm)+`"}`,
			`{"type":"speech.audio.done","usage":{"input_tokens":2,"output_tokens":999}}`,
		)
		srv, _ := startSpeechServer(t, http.StatusOK, "text/event-stream", sse)
		rec := httptest.NewRecorder()
		res, _, err := speechProvider().Speech(
			context.Background(), "", srv.URL+"/v1", "up-m",
			[]byte(`{"model":"old"}`), rec, rec, nil,
			provider.SpeechOptions{ForceUsageSSE: true, ResponseFormat: "pcm", Speed: 1, SpeedValid: true},
		)
		if err != nil {
			t.Fatalf("Speech err = %v", err)
		}
		if res.Usage == nil || res.Usage.CompletionAudioTokens != 20 || res.Usage.CompletionTokens != 20 || res.Usage.TotalTokens != 22 {
			t.Fatalf("usage = %+v", res.Usage)
		}
	})

	t.Run("invalid speed SSE falls back to output tokens", func(t *testing.T) {
		pcm := bytes.Repeat([]byte{1}, 48000)
		sse := speechSSEStream(
			`{"type":"speech.audio.delta","audio":"`+base64.StdEncoding.EncodeToString(pcm)+`"}`,
			`{"type":"speech.audio.done","usage":{"input_tokens":2,"output_tokens":9}}`,
		)
		srv, _ := startSpeechServer(t, http.StatusOK, "text/event-stream", sse)
		rec := httptest.NewRecorder()
		res, _, err := speechProvider().Speech(
			context.Background(), "", srv.URL+"/v1", "up-m",
			[]byte(`{"model":"old"}`), rec, rec, nil,
			provider.SpeechOptions{ForceUsageSSE: true, ResponseFormat: "pcm", Speed: 1, SpeedValid: false},
		)
		if err != nil {
			t.Fatalf("Speech err = %v", err)
		}
		if res.Usage == nil || res.Usage.CompletionAudioTokens != 9 || res.Usage.CompletionTokens != 9 || res.Usage.TotalTokens != 11 {
			t.Fatalf("usage = %+v", res.Usage)
		}
	})

	t.Run("invalid speed binary stream yields zero completion", func(t *testing.T) {
		wav := makeWAV1s()
		srv, _ := startSpeechServer(t, http.StatusOK, "audio/wav", wav)
		rec := httptest.NewRecorder()
		res, _, err := speechProvider().Speech(
			context.Background(), "", srv.URL+"/v1", "up-m",
			[]byte(`{"model":"old"}`), rec, rec, nil,
			provider.SpeechOptions{ForceUsageSSE: false, ResponseFormat: "wav", Speed: 1, SpeedValid: false},
		)
		if err != nil {
			t.Fatalf("Speech err = %v", err)
		}
		if res.Usage != nil && (res.Usage.CompletionAudioTokens != 0 || res.Usage.CompletionTokens != 0) {
			t.Fatalf("usage = %+v, want zero completion", res.Usage)
		}
	})
}

// TestSpeech_MediaTypeMapping 验证响应 Content-Type 的沿用与兜底映射规则。
func TestSpeech_MediaTypeMapping(t *testing.T) {
	allowPrivateForTest(t)

	cases := []struct {
		name        string
		upstreamCT  string
		responseFmt string
		wantCT      string
	}{
		{name: "upstream audio preserved", upstreamCT: "audio/ogg", responseFmt: "mp3", wantCT: "audio/ogg"},
		{name: "non audio maps wav", upstreamCT: "application/octet-stream", responseFmt: "wav", wantCT: "audio/wav"},
		{name: "non audio maps pcm", upstreamCT: "application/json", responseFmt: "pcm", wantCT: "audio/pcm"},
		{name: "empty content type and format defaults mp3", upstreamCT: "", responseFmt: "", wantCT: "audio/mpeg"},
		{name: "empty content type maps mp3", upstreamCT: "", responseFmt: "mp3", wantCT: "audio/mpeg"},
		{name: "empty content type maps opus", upstreamCT: "", responseFmt: "opus", wantCT: "audio/opus"},
		{name: "unknown format defaults mp3", upstreamCT: "text/plain", responseFmt: "amr", wantCT: "audio/mpeg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			respBody := []byte{1, 2, 3}
			srv, _ := startSpeechServer(t, http.StatusOK, tc.upstreamCT, respBody)
			rec := httptest.NewRecorder()
			res, _, err := speechProvider().Speech(
				context.Background(), "", srv.URL+"/v1", "up-m",
				[]byte(`{"model":"old"}`), rec, rec, nil,
				provider.SpeechOptions{ResponseFormat: tc.responseFmt, Speed: 1, SpeedValid: true},
			)
			if err != nil {
				t.Fatalf("Speech err = %v", err)
			}
			if got := rec.Header().Get("Content-Type"); got != tc.wantCT {
				t.Fatalf("client Content-Type = %q, want %q", got, tc.wantCT)
			}
			if res.ContentType != tc.wantCT {
				t.Fatalf("result.ContentType = %q, want %q", res.ContentType, tc.wantCT)
			}
			if !bytes.Equal(rec.Body.Bytes(), respBody) {
				t.Fatalf("client body = %q, want %q", rec.Body.Bytes(), respBody)
			}
		})
	}
}

// TestSpeech_EmptyResponseFormatDefaultsToMP3 验证 response_format 缺省时按 mp3 归一，
// 二进制流与注入 SSE 都能解析 mp3 容器时长并按时长公式结算 tokens。
func TestSpeech_EmptyResponseFormatDefaultsToMP3(t *testing.T) {
	allowPrivateForTest(t)

	mp3 := makeMP3Frames(39)

	t.Run("binary stream", func(t *testing.T) {
		srv, _ := startSpeechServer(t, http.StatusOK, "audio/mpeg", mp3)
		rec := httptest.NewRecorder()
		res, status, err := speechProvider().Speech(
			context.Background(), "sk-test", srv.URL+"/v1", "up-m",
			[]byte(`{"model":"old"}`), rec, rec, nil,
			provider.SpeechOptions{ResponseFormat: "", Speed: 1, SpeedValid: true},
		)
		if err != nil || status != http.StatusOK {
			t.Fatalf("Speech = (%+v, %d, %v)", res, status, err)
		}
		if gotCT := rec.Header().Get("Content-Type"); gotCT != "audio/mpeg" {
			t.Fatalf("client Content-Type = %q, want audio/mpeg", gotCT)
		}
		if res.ContentType != "audio/mpeg" || !res.Streamed {
			t.Fatalf("result = %+v", res)
		}
		if !bytes.Equal(rec.Body.Bytes(), mp3) {
			t.Fatalf("client body mismatch: got %d bytes, want %d", rec.Body.Len(), len(mp3))
		}
		if res.Usage == nil ||
			res.Usage.PromptTokens != 0 ||
			res.Usage.CompletionTokens != 20 ||
			res.Usage.CompletionAudioTokens != 20 ||
			res.Usage.TotalTokens != 20 {
			t.Fatalf("usage = %+v, want duration-derived 20 tokens", res.Usage)
		}
	})

	t.Run("forced usage SSE", func(t *testing.T) {
		sse := speechSSEStream(
			`{"type":"speech.audio.delta","audio":"`+base64.StdEncoding.EncodeToString(mp3)+`"}`,
			`{"type":"speech.audio.done","usage":{"input_tokens":4,"output_tokens":999}}`,
		)
		srv, got := startSpeechServer(t, http.StatusOK, "text/event-stream", sse)
		rec := httptest.NewRecorder()
		res, status, err := speechProvider().Speech(
			context.Background(), "sk-test", srv.URL+"/v1", "up-m",
			[]byte(`{"model":"old","input":"hi"}`), rec, rec, nil,
			provider.SpeechOptions{ForceUsageSSE: true, ResponseFormat: "", Speed: 1, SpeedValid: true},
		)
		if err != nil || status != http.StatusOK {
			t.Fatalf("Speech = (%+v, %d, %v)", res, status, err)
		}
		capReq := <-got
		wantReqBody := `{"model":"up-m","input":"hi","stream_format":"sse"}`
		if string(capReq.body) != wantReqBody {
			t.Fatalf("upstream body = %s, want %s", capReq.body, wantReqBody)
		}
		if gotCT := rec.Header().Get("Content-Type"); gotCT != "audio/mpeg" {
			t.Fatalf("client Content-Type = %q, want audio/mpeg", gotCT)
		}
		if res.ContentType != "audio/mpeg" || !res.Streamed {
			t.Fatalf("result = %+v", res)
		}
		if !bytes.Equal(rec.Body.Bytes(), mp3) {
			t.Fatalf("client body mismatch: got %d bytes, want %d", rec.Body.Len(), len(mp3))
		}
		if res.Usage == nil ||
			res.Usage.PromptTokens != 4 ||
			res.Usage.CompletionTokens != 20 ||
			res.Usage.CompletionAudioTokens != 20 ||
			res.Usage.TotalTokens != 24 {
			t.Fatalf("usage = %+v, want duration-derived 20 completion tokens", res.Usage)
		}
	})
}

// TestSpeech_Non2xxBufferedNoWrite 验证非 2xx 只缓冲错误体、不写客户端响应。
func TestSpeech_Non2xxBufferedNoWrite(t *testing.T) {
	allowPrivateForTest(t)

	errBody := []byte(`{"error":{"message":"slow down"}}`)
	srv, _ := startSpeechServer(t, http.StatusTooManyRequests, "application/json", errBody)
	rec := httptest.NewRecorder()
	res, status, err := speechProvider().Speech(
		context.Background(), "sk-test", srv.URL+"/v1", "up-m",
		[]byte(`{"model":"old","input":"hi"}`), rec, rec, nil,
		provider.SpeechOptions{ResponseFormat: "mp3", Speed: 1, SpeedValid: true},
	)
	if err != nil || status != http.StatusTooManyRequests {
		t.Fatalf("Speech = (%+v, %d, %v), want status 429", res, status, err)
	}
	if res == nil || !bytes.Equal(res.Body, errBody) || res.Streamed || res.ContentType != "application/json" {
		t.Fatalf("result = %+v", res)
	}
	if res.Usage != nil {
		t.Fatalf("usage = %+v, want nil", res.Usage)
	}
	if rec.Body.Len() != 0 || rec.Flushed || rec.Header().Get("Content-Type") != "" {
		t.Fatalf("client was written: body=%q flushed=%v ct=%q", rec.Body.Bytes(), rec.Flushed, rec.Header().Get("Content-Type"))
	}
}

// TestSpeech_ReportedCostParsed 验证 done 事件 usage.cost 解析为 ReportedCost。
func TestSpeech_ReportedCostParsed(t *testing.T) {
	allowPrivateForTest(t)

	pcm := bytes.Repeat([]byte{5}, 48000)
	sse := speechSSEStream(
		`{"type":"speech.audio.delta","audio":"`+base64.StdEncoding.EncodeToString(pcm)+`"}`,
		`{"type":"speech.audio.done","usage":{"input_tokens":5,"output_tokens":0,"cost":0.02}}`,
	)
	srv, _ := startSpeechServer(t, http.StatusOK, "text/event-stream", sse)
	rec := httptest.NewRecorder()
	res, _, err := speechProvider().Speech(
		context.Background(), "sk-test", srv.URL+"/v1", "up-m",
		[]byte(`{"model":"old"}`), rec, rec, nil,
		provider.SpeechOptions{ForceUsageSSE: true, ResponseFormat: "pcm", Speed: 1, SpeedValid: true},
	)
	if err != nil {
		t.Fatalf("Speech err = %v", err)
	}
	if res.Usage == nil || res.Usage.ReportedCost == nil || *res.Usage.ReportedCost != 0.02 {
		t.Fatalf("usage = %+v, want ReportedCost 0.02", res.Usage)
	}
	if res.Usage.PromptTokens != 5 || res.Usage.CompletionAudioTokens != 20 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}
