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

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"aigate/internal/model"
	"aigate/internal/proxy"
)

// gemClosedUpstreamURL 返回一个刚释放监听的本地端口地址，连接它会立即被拒绝。
func gemClosedUpstreamURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen temp port: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close temp listener: %v", err)
	}
	return "http://" + addr
}

// TestGeminiReviewFixTokenizeAbortErrorEnvelope 验证 tokenize 产生 StreamRewriter 后，
// 流式请求中止再写 Gemini 错误 JSON 时客户端仍能收到完整错误信封而非空 body。
func TestGeminiReviewFixTokenizeAbortErrorEnvelope(t *testing.T) {
	e, _ := tokenizeFixture(t, respondConstantJSON(http.StatusOK, okChatBody))
	e.client.Timeout = 15 * time.Second
	piiBody := gemGuardRequestBody("my card is 4111111111111111", nil)

	t.Run("bridge_connect_refused_502", func(t *testing.T) {
		pm := mustCreateProviderModel(t, e.store, newProviderModel("gem-tok-bridge-dead", gemClosedUpstreamURL(t)+"/v1"))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent?alt=sse", piiBody, map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502, body=%s", resp.StatusCode, out)
		}
		if out == "" {
			t.Error("tokenize 流中止后 502 错误体为空")
		}
		var decoded any
		if err := json.Unmarshal([]byte(out), &decoded); err != nil {
			t.Errorf("502 响应非合法 JSON: %v body=%s", err, out)
		}
		if out != "" {
			assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, http.StatusBadGateway)
		}
	})

	t.Run("bridge_deferred_non_retryable_400", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"bad card param","type":"invalid_request_error"}}`)
		}))
		t.Cleanup(up.Close)

		pm := withCompat(newProviderModel("gem-tok-bridge-400", up.URL+"/v1"), compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn}))
		pm = mustCreateProviderModel(t, e.store, pm)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent?alt=sse", piiBody, map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400, body=%s", resp.StatusCode, out)
		}
		if out == "" {
			t.Error("tokenize 流 deferred 4xx 后错误体为空")
		}
		var decoded any
		if err := json.Unmarshal([]byte(out), &decoded); err != nil {
			t.Errorf("400 响应非合法 JSON: %v body=%s", err, out)
		}
		if out != "" {
			assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, http.StatusBadRequest)
		}
		if !strings.Contains(out, "bad card param") {
			t.Errorf("deferred 400 未保留上游错误信息: %s", out)
		}
	})

	t.Run("passthrough_connect_refused_502", func(t *testing.T) {
		pm, token := gemGuardBindGemini(t, e, "gem-tok-native-dead", gemClosedUpstreamURL(t), 0)

		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent?alt=sse", piiBody, map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502, body=%s", resp.StatusCode, out)
		}
		if out == "" {
			t.Error("原生直通不可达上游 502 错误体为空")
		}
		var decoded any
		if err := json.Unmarshal([]byte(out), &decoded); err != nil {
			t.Errorf("502 响应非合法 JSON: %v body=%s", err, out)
		}
		if out != "" {
			assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, http.StatusBadGateway)
		}
	})
}

// gemReviewTruncatedStopSSE 上游先写一个普通增量帧和一个带 finishReason=STOP 的终止帧，
// 再写半截第三帧并按偏大的 Content-Length 提前断开（触发 io.ErrUnexpectedEOF）。
func gemReviewTruncatedStopSSE(w http.ResponseWriter, r *http.Request) {
	frame1 := gemFix14SSEFrame("leading-chunk", "")
	frame2Obj := map[string]any{
		"candidates": []any{map[string]any{
			"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "final-chunk"}}},
			"finishReason": "STOP",
		}},
		"usageMetadata": map[string]any{"promptTokenCount": 7, "candidatesTokenCount": 3, "totalTokenCount": 10},
	}
	b, err := json.Marshal(frame2Obj)
	if err != nil {
		panic(err)
	}
	frame2 := "data: " + string(b) + "\n\n"
	halfFrame := `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"half`
	payload := frame1 + frame2 + halfFrame

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)+4096))
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, payload)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// TestGeminiReviewFixPassthroughStreamAbortAccounting 验证原生直通 alt=sse 流中途断连：
// 不放出被扣住的终止帧、不触发成功回调放出尾帧，并按非 200 失败状态记账。
func TestGeminiReviewFixPassthroughStreamAbortAccounting(t *testing.T) {
	for _, tc := range []struct {
		name          string
		withGuardrail bool
	}{
		{name: "alt_sse_no_guardrail", withGuardrail: false},
		{name: "alt_sse_with_guardrail_sink", withGuardrail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var e *env
			if tc.withGuardrail {
				ge, eng := newGuardrailEnv(t, gemReviewTruncatedStopSSE)
				proxy.CreateKeywordGuardrailForTest(t, ge.store, proxy.KeywordGuardrailSpec{
					Name: "gem-review-observe", Hooks: `["post_call"]`,
					Config: `{"words":[{"value":"never-match-word","action":"block"}]}`, BindSite: true,
				})
				proxy.ReloadGuardrailEngineForTest(t, eng)
				e = ge
			} else {
				e = newEnv(t, gemReviewTruncatedStopSSE)
			}
			e.client.Timeout = 10 * time.Second
			pm, token := gemGuardBindGemini(t, e, "gem-review-cut-stop", e.upstream.URL+"/v1beta", 0)

			resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent?alt=sse", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
			out := readAll(t, resp)

			if !strings.Contains(out, "leading-chunk") {
				t.Errorf("首帧增量应先于断流送达客户端: status=%d body=%q", resp.StatusCode, out)
			}
			if strings.Contains(out, "finishReason") || strings.Contains(out, "final-chunk") || strings.Contains(out, "half") {
				t.Errorf("流中途失败不得放出尾帧门扣住的终止帧或半截尾帧: body=%q", out)
			}

			db := openReadDB(t, e.dsn)
			row := latestUsageLog(t, db)
			if row.StatusCode == http.StatusOK || row.StatusCode != http.StatusBadGateway {
				t.Errorf("断流用量记录 StatusCode = %d, want 502（非 200 成功账）", row.StatusCode)
			}
			if row.PromptTokens != 7 || row.CompletionTokens != 3 {
				t.Errorf("断流前已观测 token 仍应如实记账: got prompt=%d completion=%d, want 7/3", row.PromptTokens, row.CompletionTokens)
			}
		})
	}
}
