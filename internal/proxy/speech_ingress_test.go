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

// 本文件钉住语音合成入口 /v1/audio/speech（及别名 /audio/speech）：转发与字节透传、
// 逐 attempt 注入 stream_format SSE、字符/token 计价用量口径、fallback 跨价目重算、
// 协议族隔离、请求体错误与记账失败路径。

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/accounting"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/proxy"
)

// speechTestSSE 按 data 事件组装 SSE 响应体。
func speechTestSSE(events ...string) string {
	var b strings.Builder
	for _, ev := range events {
		b.WriteString("data: ")
		b.WriteString(ev)
		b.WriteString("\n\n")
	}
	return b.String()
}

// speechModel 返回一个 openai-speech 协议的上游模型（未入库）。
// Provider 设为 openai：其字符计数含空白，与设计中的按 provider 计数规则一致。
func speechModel(modelID, upstreamURL string) *model.AIModel {
	m := newProviderModel(modelID, upstreamURL)
	m.Protocols = []string{model.ModelTypeSpeech}
	m.Provider = "openai"
	m.BillingMode = model.BillingModePerToken
	return m
}

// mustCreateSpeechPrice 为上游模型追加一份过去生效的 token 计价价目快照。
func mustCreateSpeechPrice(t *testing.T, store *model.Store, providerModelID uint, configure func(*model.AIModelPrice)) {
	t.Helper()
	p := &model.AIModelPrice{
		ProviderModelID: providerModelID,
		Currency:        "CNY",
		EffectiveAt:     time.Now().Add(-time.Hour).UTC(),
		PeakHours:       "{}",
	}
	configure(p)
	if err := store.CreateProviderModelPrice(ctx(), p, nil); err != nil {
		t.Fatalf("create speech price: %v", err)
	}
}

// newSpeechBillingEnv 装配真实计价引擎（价源为 store）的记账入口。
func newSpeechBillingEnv(t *testing.T, respond func(http.ResponseWriter, *http.Request)) *env {
	t.Helper()
	return newEnvWithBuilder(t, respond, envBuilder{
		usage: func(store *model.Store) proxy.UsageRecorder {
			return accounting.NewRecorder(store, billing.NewEngine(billing.NewStoreSource(store), time.UTC))
		},
	})
}

// bindSpeechRoute 入库上游模型、下游服务名与绑定密钥。
func bindSpeechRoute(t *testing.T, e *env, serviceName string, pm *model.AIModel) (*model.APIKey, string, *model.AIModel) {
	t.Helper()
	created := mustCreateProviderModel(t, e.store, pm)
	svc := mustAddCandidateService(t, e.store, serviceName, created)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)
	return key, token, created
}

// postSpeech 向被测网关发出一次语音合成请求。
func postSpeech(t *testing.T, e *env, path, token, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build speech request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do speech request: %v", err)
	}
	return resp
}

// TestSpeech_BasicForwardAndUsage 验证 token 价目下注入 stream_format=sse、解码 PCM 音频并记录用量与成本。
func TestSpeech_BasicForwardAndUsage(t *testing.T) {
	t.Parallel()

	pcm := bytes.Repeat([]byte{1, 2, 3, 4}, 12000) // 48000 字节 = 1 秒
	b64 := base64.StdEncoding.EncodeToString(pcm)
	sse := speechTestSSE(
		`{"type":"speech.audio.delta","audio":"`+b64+`"}`,
		`{"type":"speech.audio.done","usage":{"input_tokens":2}}`,
		"[DONE]",
	)
	e := newSpeechBillingEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, sse)
	})
	_, token, pm := bindSpeechRoute(t, e, "svc-tts", speechModel("up-tts", e.upstream.URL))
	mustCreateSpeechPrice(t, e.store, pm.ID, func(p *model.AIModelPrice) {
		p.BaseInputNanos = 1_000_000
		p.BaseOutputAudioNanos = 12_000_000
	})

	body := `{"model":"svc-tts","input":"hello world","voice":"alloy","response_format":"pcm"}`
	resp := postSpeech(t, e, "/v1/audio/speech", token, body)
	assertStatus(t, resp, http.StatusOK)
	gotBody := readBody(t, resp)
	if !bytes.Equal([]byte(gotBody), pcm) {
		t.Fatalf("client bytes = %d, want 48000 decoded pcm bytes", len(gotBody))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/pcm" {
		t.Fatalf("Content-Type = %q, want audio/pcm", ct)
	}
	if got := e.rec.Path(); got != "/audio/speech" {
		t.Fatalf("upstream path = %q, want /audio/speech", got)
	}
	if got := e.rec.Body()["model"]; got != "up-tts" {
		t.Fatalf("upstream model = %v, want up-tts", got)
	}
	if got := e.rec.Body()["stream_format"]; got != "sse" {
		t.Fatalf("upstream stream_format = %v, want sse", got)
	}
	if got := e.rec.Header("Accept-Encoding"); got != "identity" {
		t.Fatalf("Accept-Encoding = %q, want identity", got)
	}

	read := waitUsageLogRows(t, e.dsn, 1)
	row := latestUsageLog(t, read)
	if row.PromptTokens != 2 || row.CompletionAudioTokens != 20 || row.CompletionTokens != 20 || row.TotalTokens != 22 {
		t.Fatalf("token usage = prompt %d audio %d completion %d total %d, want 2/20/20/22",
			row.PromptTokens, row.CompletionAudioTokens, row.CompletionTokens, row.TotalTokens)
	}
	if row.InputCharacters != 11 {
		t.Fatalf("InputCharacters = %d, want 11", row.InputCharacters)
	}
	if row.CostVendorNanos != 242 {
		t.Fatalf("CostVendorNanos = %d, want 242", row.CostVendorNanos)
	}
}

// TestSpeech_AliasRouteAndCharPricing 验证别名路由、字符价目不注入 SSE、字符计数与成本。
func TestSpeech_AliasRouteAndCharPricing(t *testing.T) {
	t.Parallel()

	const audioBytes = "ID3-fake-mp3-audio-bytes"
	e := newSpeechBillingEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, audioBytes)
	})
	_, token, pm := bindSpeechRoute(t, e, "svc-tts", speechModel("up-char", e.upstream.URL))
	mustCreateSpeechPrice(t, e.store, pm.ID, func(p *model.AIModelPrice) {
		p.BaseInputCharacterNanos = 10_000
	})

	const body = `{"model":"svc-tts","input":"hello world","voice":"alloy"}`
	resp := postSpeech(t, e, "/audio/speech", token, body)
	assertStatus(t, resp, http.StatusOK)
	if got := readBody(t, resp); got != audioBytes {
		t.Fatalf("response body = %q, want %q", got, audioBytes)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/mpeg" {
		t.Fatalf("Content-Type = %q, want audio/mpeg", ct)
	}
	if got := string(e.rec.RawBody()); got != withJSONModel(t, body, "up-char") {
		t.Fatalf("upstream raw body = %s, want model rewrite only", got)
	}
	if _, ok := e.rec.Body()["stream_format"]; ok {
		t.Fatalf("upstream body must not contain stream_format: %s", e.rec.RawBody())
	}

	read := waitUsageLogRows(t, e.dsn, 1)
	row := latestUsageLog(t, read)
	if row.InputCharacters != 11 {
		t.Fatalf("InputCharacters = %d, want 11", row.InputCharacters)
	}
	if row.CostVendorNanos != 110_000 {
		t.Fatalf("CostVendorNanos = %d, want 110000", row.CostVendorNanos)
	}
	if row.Endpoint != "/v1/audio/speech" {
		t.Fatalf("Endpoint = %q, want /v1/audio/speech", row.Endpoint)
	}
}

// TestSpeech_CallerSpecifiedStreamFormatNoInject 验证调用方显式指定 stream_format 时原样透传、不注入、不强制 identity。
func TestSpeech_CallerSpecifiedStreamFormatNoInject(t *testing.T) {
	t.Parallel()

	sse := speechTestSSE(
		`{"type":"speech.audio.delta","audio":"AAAA"}`,
		`{"type":"speech.audio.done","usage":{"input_tokens":2,"output_tokens":3}}`,
		"[DONE]",
	)
	e := newEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, sse)
	})
	_, token, _ := bindSpeechRoute(t, e, "svc-tts", speechModel("up-sse", e.upstream.URL))

	const body = `{"model":"svc-tts","input":"hi","stream_format":"sse","response_format":"pcm"}`
	resp := postSpeech(t, e, "/v1/audio/speech", token, body)
	assertStatus(t, resp, http.StatusOK)
	if got := readBody(t, resp); got != sse {
		t.Fatalf("client SSE bytes mismatch: got %q want %q", got, sse)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	raw := string(e.rec.RawBody())
	if strings.Count(raw, `"stream_format"`) != 1 {
		t.Fatalf("stream_format must not be duplicated: %s", raw)
	}
	if got := e.rec.Body()["stream_format"]; got != "sse" {
		t.Fatalf("upstream stream_format = %v, want sse", got)
	}
	if got := e.rec.Body()["model"]; got != "up-sse" {
		t.Fatalf("upstream model = %v, want up-sse", got)
	}
	if got := e.rec.Header("Accept-Encoding"); got == "identity" {
		t.Fatalf("Accept-Encoding = identity without ForceUsageSSE")
	}
}

// TestSpeech_Non2xxPassthroughAndFallback 验证 5xx 可 fallback 且只记备候选、4xx 原样透传并记 400。
func TestSpeech_Non2xxPassthroughAndFallback(t *testing.T) {
	t.Parallel()

	t.Run("5xx falls back and records backup only", func(t *testing.T) {
		backupAudio := "backup-audio-bytes"
		primary := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":{"message":"primary down"}}`)
		})
		backup := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
			w.Header().Set("Content-Type", "audio/mpeg")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, backupAudio)
		})
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{}`))

		primaryPM := withCompat(speechModel("spk-primary", primary.URL()),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn}))
		primaryPM = mustCreateProviderModel(t, e.store, primaryPM)
		backupPM := mustCreateProviderModel(t, e.store, speechModel("spk-backup", backup.URL()))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0)
		seedCandidateChain(t, e.store, key, "svc-fallback", primaryPM, backupPM)

		resp := postSpeech(t, e, "/v1/audio/speech", token, `{"model":"svc-fallback","input":"hi"}`)
		assertStatus(t, resp, http.StatusOK)
		if got := readBody(t, resp); got != backupAudio {
			t.Fatalf("response body = %q, want %q", got, backupAudio)
		}
		if primary.Calls() != 1 || backup.Calls() != 1 {
			t.Fatalf("calls = primary %d backup %d, want 1/1", primary.Calls(), backup.Calls())
		}
		read := waitUsageLogRows(t, e.dsn, 1)
		row := latestUsageLog(t, read)
		if row.ProviderModelID != backupPM.ID || row.StatusCode != http.StatusOK {
			t.Fatalf("usage row = provider %d status %d, want backup %d status 200",
				row.ProviderModelID, row.StatusCode, backupPM.ID)
		}
	})

	t.Run("4xx passes through without fallback", func(t *testing.T) {
		const upstreamErr = `{"error":{"message":"bad model","type":"invalid_request_error"}}`
		primary := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, upstreamErr)
		})
		backup := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
			w.Header().Set("Content-Type", "audio/mpeg")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "unexpected")
		})
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{}`))

		primaryPM := withCompat(speechModel("spk-bad", primary.URL()),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn}))
		primaryPM = mustCreateProviderModel(t, e.store, primaryPM)
		backupPM := mustCreateProviderModel(t, e.store, speechModel("spk-unused", backup.URL()))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0)
		seedCandidateChain(t, e.store, key, "svc-bad", primaryPM, backupPM)

		resp := postSpeech(t, e, "/v1/audio/speech", token, `{"model":"svc-bad","input":"hi"}`)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json", ct)
		}
		if got := readBody(t, resp); got != upstreamErr {
			t.Fatalf("error body = %q, want %q", got, upstreamErr)
		}
		if backup.Calls() != 0 {
			t.Fatalf("backup calls = %d, want 0 for non-retryable 400", backup.Calls())
		}
		read := waitUsageLogRows(t, e.dsn, 1)
		row := latestUsageLog(t, read)
		if row.StatusCode != http.StatusBadRequest || row.ProviderModelID != primaryPM.ID {
			t.Fatalf("usage row = provider %d status %d, want primary %d status 400",
				row.ProviderModelID, row.StatusCode, primaryPM.ID)
		}
	})
}

// TestSpeech_FallbackRecomputesOptionsPerTarget 验证 fallback 按备候选价目重算 SSE 注入并按其计价。
func TestSpeech_FallbackRecomputesOptionsPerTarget(t *testing.T) {
	t.Parallel()

	pcm := bytes.Repeat([]byte{7}, 48000)
	b64 := base64.StdEncoding.EncodeToString(pcm)
	sse := speechTestSSE(
		`{"type":"speech.audio.delta","audio":"`+b64+`"}`,
		`{"type":"speech.audio.done","usage":{"input_tokens":2}}`,
		"[DONE]",
	)
	primary := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"primary down"}}`)
	})
	backup := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, sse)
	})
	e := newSpeechBillingEnv(t, respondConstantJSON(http.StatusOK, `{}`))

	primaryPM := withCompat(speechModel("spk-char", primary.URL()),
		compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn}))
	primaryPM = mustCreateProviderModel(t, e.store, primaryPM)
	backupPM := mustCreateProviderModel(t, e.store, speechModel("spk-tok", backup.URL()))
	mustCreateSpeechPrice(t, e.store, primaryPM.ID, func(p *model.AIModelPrice) {
		p.BaseInputCharacterNanos = 10_000
	})
	mustCreateSpeechPrice(t, e.store, backupPM.ID, func(p *model.AIModelPrice) {
		p.BaseInputNanos = 1_000_000
		p.BaseOutputAudioNanos = 12_000_000
	})
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	seedCandidateChain(t, e.store, key, "svc-mixed", primaryPM, backupPM)

	body := `{"model":"svc-mixed","input":"hello world","voice":"alloy","response_format":"pcm"}`
	resp := postSpeech(t, e, "/v1/audio/speech", token, body)
	assertStatus(t, resp, http.StatusOK)
	if got := readBody(t, resp); !bytes.Equal([]byte(got), pcm) {
		t.Fatalf("client bytes = %d, want 48000 decoded pcm bytes", len(got))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/pcm" {
		t.Fatalf("Content-Type = %q, want audio/pcm", ct)
	}
	if _, ok := primary.Body()["stream_format"]; ok {
		t.Fatalf("character-priced primary must not get stream_format injected: %v", primary.Body())
	}
	if got := backup.Body()["stream_format"]; got != "sse" {
		t.Fatalf("token-priced backup stream_format = %v, want sse", got)
	}
	if got := backup.Body()["model"]; got != "spk-tok" {
		t.Fatalf("backup model = %v, want spk-tok", got)
	}

	read := waitUsageLogRows(t, e.dsn, 1)
	row := latestUsageLog(t, read)
	if row.ProviderModelID != backupPM.ID || row.StatusCode != http.StatusOK {
		t.Fatalf("usage row = provider %d status %d, want backup %d status 200",
			row.ProviderModelID, row.StatusCode, backupPM.ID)
	}
	if row.PromptTokens != 2 || row.CompletionAudioTokens != 20 || row.CompletionTokens != 20 || row.TotalTokens != 22 {
		t.Fatalf("token usage = %+v, want prompt=2 completion=20 audio=20 total=22", row)
	}
	if row.InputCharacters != 11 || row.CostVendorNanos != 242 {
		t.Fatalf("char/cost = %d/%d, want 11/242", row.InputCharacters, row.CostVendorNanos)
	}
}

// TestSpeech_CrossFamilyGuard 验证跨协议族调用被拒且不发出上游请求。
// 协议守卫（msgNotSpeechModel / msgDecisionOnChatRoute）是候选过滤之后的第二道防线，
// 文本断言在 speech_ingress_internal_test.go 白盒钉住；黑盒口径与生图/嵌入守卫一致。
func TestSpeech_CrossFamilyGuard(t *testing.T) {
	t.Parallel()

	t.Run("speech entry with chat model", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		m := mustCreateProviderModel(t, e.store, newProviderModel("chat-up", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := postSpeech(t, e, "/v1/audio/speech", token, `{"model":"chat-up","input":"hi"}`)
		assertStatus(t, resp, http.StatusBadRequest)
		if out := readBody(t, resp); !strings.Contains(out, "no available upstream model") {
			t.Fatalf("body = %s, want no usable target message", out)
		}
		if e.rec.Calls() != 0 {
			t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
		}
	})

	t.Run("chat entry with speech model", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		m := mustCreateProviderModel(t, e.store, speechModel("tts-up", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postChat(t, token, reqWithModel("tts-up"), nil)
		assertStatus(t, resp, http.StatusBadRequest)
		if out := readBody(t, resp); !strings.Contains(out, "no available upstream model") {
			t.Fatalf("body = %s, want no usable target message", out)
		}
		if e.rec.Calls() != 0 {
			t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
		}
	})
}

// TestSpeech_BodyErrors 验证非法 JSON、超限与缺 model 的请求体错误处理。
func TestSpeech_BodyErrors(t *testing.T) {
	t.Parallel()

	t.Run("invalid json", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{}`))
		m := mustCreateProviderModel(t, e.store, speechModel("up-tts", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := postSpeech(t, e, "/v1/audio/speech", token, "{")
		assertStatus(t, resp, http.StatusBadRequest)
		if out := readBody(t, resp); !strings.Contains(out, "invalid json body") {
			t.Fatalf("body = %s, want invalid json message", out)
		}
	})

	t.Run("missing model", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{}`))
		m := mustCreateProviderModel(t, e.store, speechModel("up-tts", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := postSpeech(t, e, "/v1/audio/speech", token, `{"input":"hi"}`)
		assertStatus(t, resp, http.StatusBadRequest)
		if out := readBody(t, resp); !strings.Contains(out, "model is required") {
			t.Fatalf("body = %s, want model required message", out)
		}
	})

	t.Run("body too large", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{}`))
		m := mustCreateProviderModel(t, e.store, speechModel("up-tts", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		e.handler.SetMaxRequestBodyBytes(8)

		resp := postSpeech(t, e, "/v1/audio/speech", token, `{"model":"up-tts","input":"hello"}`)
		assertStatus(t, resp, http.StatusRequestEntityTooLarge)
		if out := readBody(t, resp); !strings.Contains(out, "request body too large") {
			t.Fatalf("body = %s, want body too large message", out)
		}
	})
}

// TestSpeech_AccountingFailurePaths 验证已写响应后的记账失败告警与 SSE 尾帧门语义。
func TestSpeech_AccountingFailurePaths(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	t.Run("binary stream logs usage loss alert", func(t *testing.T) {
		const audioBytes = "binary-audio-bytes"
		rec := &fakeUsageRecorder{err: errors.New("ledger unavailable")}
		e := newEnvWithUsageRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "audio/mpeg")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, audioBytes)
		}, rec)
		m := mustCreateProviderModel(t, e.store, speechModel("up-bin", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := postSpeech(t, e, "/v1/audio/speech", token, `{"model":"up-bin","input":"hi"}`)
		assertStatus(t, resp, http.StatusOK)
		if got := readBody(t, resp); got != audioBytes {
			t.Fatalf("response body = %q, want already-streamed %q", got, audioBytes)
		}
		if got := logs.String(); !strings.Contains(got, "audio_usage_record_failed") {
			t.Fatalf("logs = %q, want audio_usage_record_failed alert", got)
		}
		calls, entries := rec.snapshot()
		if calls != 1 || len(entries) != 1 || entries[0].StatusCode != http.StatusOK {
			t.Fatalf("Record calls/entries = %d/%+v, want one 200 accounting attempt", calls, entries)
		}
	})

	t.Run("caller SSE drops terminal event on accounting failure", func(t *testing.T) {
		sse := speechTestSSE(
			`{"type":"speech.audio.delta","audio":"AAAA"}`,
			`{"type":"speech.audio.done","usage":{"input_tokens":2,"output_tokens":3}}`,
			"[DONE]",
		)
		rec := &fakeUsageRecorder{err: errors.New("ledger unavailable")}
		e := newEnvWithUsageRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, sse)
		}, rec)
		m := mustCreateProviderModel(t, e.store, speechModel("up-sse-fail", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := postSpeech(t, e, "/v1/audio/speech", token,
			`{"model":"up-sse-fail","input":"hi","stream_format":"sse","response_format":"pcm"}`)
		assertStatus(t, resp, http.StatusOK)
		out := readBody(t, resp)
		if strings.Contains(out, "[DONE]") {
			t.Fatalf("accounting failure must drop terminal event: %s", out)
		}
		if !strings.Contains(out, "speech.audio.done") {
			t.Fatalf("completed earlier events must reach client: %s", out)
		}
		calls, entries := rec.snapshot()
		if calls != 1 || len(entries) != 1 || entries[0].StatusCode != http.StatusOK {
			t.Fatalf("Record calls/entries = %d/%+v, want one 200 accounting attempt", calls, entries)
		}
	})
}
