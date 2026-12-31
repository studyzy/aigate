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
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/proxy"
	"github.com/tencentcloud/aigate/internal/requestlog"
	"github.com/tencentcloud/aigate/internal/tokenvault"
)

func gemGuardJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	return string(b)
}

func gemGuardGeminiReply(text string) string {
	return gemGuardMarshalMap(map[string]any{
		"candidates": []any{map[string]any{
			"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": text}}},
			"finishReason": "STOP",
		}},
		"usageMetadata": map[string]any{
			"promptTokenCount": 5, "candidatesTokenCount": 3, "totalTokenCount": 8,
		},
	})
}

func gemGuardMarshalMap(m map[string]any) string {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func gemGuardRequestBody(text string, extra map[string]any) string {
	m := map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": text}}}},
	}
	for k, v := range extra {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func gemGuardBindGemini(t *testing.T, e *env, modelID, baseURL string, maxTokens int) (*model.AIModel, string) {
	t.Helper()
	pm := newProviderModel(modelID, baseURL)
	pm.Protocols = []string{model.ModelTypeGemini}
	pm = mustCreateProviderModel(t, e.store, pm)
	_, token := mustCreateKey(t, e.store, e.user.ID, maxTokens, pm.ID)
	return pm, token
}

func gemGuardLastGeminiUserText(body map[string]any) string {
	contents, _ := body["contents"].([]any)
	for i := len(contents) - 1; i >= 0; i-- {
		cm, ok := contents[i].(map[string]any)
		if !ok {
			continue
		}
		parts, _ := cm["parts"].([]any)
		var sb strings.Builder
		for _, pv := range parts {
			if pm, ok := pv.(map[string]any); ok {
				if s, ok := pm["text"].(string); ok {
					sb.WriteString(s)
				}
			}
		}
		if sb.Len() > 0 {
			return sb.String()
		}
	}
	return ""
}

func gemGuardGeminiResponseText(m map[string]any) string {
	cands, _ := m["candidates"].([]any)
	var sb strings.Builder
	for _, cv := range cands {
		cm, ok := cv.(map[string]any)
		if !ok {
			continue
		}
		content, _ := cm["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, pv := range parts {
			if pm, ok := pv.(map[string]any); ok {
				if s, ok := pm["text"].(string); ok {
					sb.WriteString(s)
				}
			}
		}
	}
	return sb.String()
}

func gemGuardWriteGeminiSSE(w http.ResponseWriter, frames ...map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, f := range frames {
		_, _ = io.WriteString(w, "data: "+gemGuardMarshalMap(f)+"\n\n")
	}
}

func gemGuardSSEGeminiText(t *testing.T, raw string) string {
	t.Helper()
	var sb strings.Builder
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			t.Fatalf("SSE data 非 JSON: %v data=%s", err, data)
		}
		sb.WriteString(gemGuardGeminiResponseText(m))
	}
	return sb.String()
}

func TestGeminiIngressGuardrailPreCallMaskBothPaths(t *testing.T) {
	t.Parallel()

	newRule := func(t *testing.T, e *env, eng *guardrail.Engine) {
		t.Helper()
		proxy.CreateKeywordGuardrailForTest(t, e.store, proxy.KeywordGuardrailSpec{
			Name:     "gem-mask",
			Hooks:    `["pre_call"]`,
			Config:   `{"mask_tag":"[MASKED]","words":[{"value":"topsecretvalue","action":"mask"}]}`,
			BindSite: true,
		})
		proxy.ReloadGuardrailEngineForTest(t, eng)
	}
	reqBody := gemGuardRequestBody("please keep topsecretvalue safe", map[string]any{
		"guardrails":                []any{"gem-mask"},
		"disable_global_guardrails": true,
	})
	assertUpstreamMasked := func(t *testing.T, raw string) {
		t.Helper()
		if strings.Contains(raw, "topsecretvalue") {
			t.Fatalf("上游收到未脱敏原文: %s", raw)
		}
		if !strings.Contains(raw, "[MASKED]") {
			t.Fatalf("上游未收到 [MASKED]: %s", raw)
		}
		if strings.Contains(raw, "\"guardrails\"") || strings.Contains(raw, "disable_global_guardrails") {
			t.Fatalf("上游收到未剥离的护栏控制键: %s", raw)
		}
	}

	t.Run("passthrough", func(t *testing.T) {
		e, eng := newGuardrailEnv(t, respondConstantJSON(http.StatusOK, gemGuardGeminiReply("native ok")))
		newRule(t, e, eng)
		pm, token := gemGuardBindGemini(t, e, "gem-mask-native-up", e.upstream.URL+"/v1beta", 0)

		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":generateContent", reqBody, map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200, body=%s", resp.StatusCode, out)
		}
		assertUpstreamMasked(t, string(e.rec.RawBody()))
		if h := resp.Header.Get("X-AIGate-Guardrails"); !strings.Contains(h, "gem-mask") {
			t.Fatalf("X-AIGate-Guardrails = %q, want 包含 gem-mask", h)
		}
	})

	t.Run("bridge", func(t *testing.T) {
		e, eng := newGuardrailEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		newRule(t, e, eng)
		pm := mustCreateProviderModel(t, e.store, newProviderModel("gem-mask-openai-up", e.upstream.URL+"/v1"))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":generateContent", reqBody, map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200, body=%s", resp.StatusCode, out)
		}
		assertUpstreamMasked(t, string(e.rec.RawBody()))
		if h := resp.Header.Get("X-AIGate-Guardrails"); !strings.Contains(h, "gem-mask") {
			t.Fatalf("X-AIGate-Guardrails = %q, want 包含 gem-mask", h)
		}
	})
}

func TestGeminiIngressGuardrailStripOnlyRebuildsPassthrough(t *testing.T) {
	t.Parallel()

	e, eng := newGuardrailEnv(t, respondConstantJSON(http.StatusOK, gemGuardGeminiReply("clean ok")))
	proxy.CreateKeywordGuardrailForTest(t, e.store, proxy.KeywordGuardrailSpec{
		Name:     "gem-strip-only",
		Hooks:    `["pre_call"]`,
		Config:   `{"mask_tag":"[MASKED]","words":[{"value":"zzz_no_such_word_zzz","action":"mask"}]}`,
		BindSite: true,
	})
	proxy.ReloadGuardrailEngineForTest(t, eng)
	pm, token := gemGuardBindGemini(t, e, "gem-strip-native-up", e.upstream.URL+"/v1beta", 0)

	reqBody := gemGuardRequestBody("hello clean world", map[string]any{
		"guardrails":                []any{"gem-strip-only"},
		"guardrail_config":          map[string]any{"disable": true},
		"disable_global_guardrails": true,
	})
	resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":generateContent", reqBody, map[string]string{"x-goog-api-key": token})
	out := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200, body=%s", resp.StatusCode, out)
	}
	upRaw := string(e.rec.RawBody())
	for _, key := range []string{"\"guardrails\"", "\"guardrail_config\"", "\"disable_global_guardrails\""} {
		if strings.Contains(upRaw, key) {
			t.Fatalf("仅剥离控制键时上游仍收到 %s: %s", key, upRaw)
		}
	}
	if !strings.Contains(upRaw, "hello clean world") {
		t.Fatalf("重建后用户正文丢失: %s", upRaw)
	}
}

func TestGeminiIngressGuardrailPostCallStreamBufferBlock(t *testing.T) {
	t.Parallel()

	const sensitiveReply = "leakedresponseword"
	var e *env
	var mu sync.Mutex
	var judgeBodies []string
	respond := func(w http.ResponseWriter, r *http.Request) {
		raw := append([]byte(nil), e.rec.RawBody()...)
		if strings.Contains(r.URL.Path, ":streamGenerateContent") {
			gemGuardWriteGeminiSSE(w,
				map[string]any{"candidates": []any{map[string]any{
					"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": sensitiveReply}}},
				}}},
				map[string]any{"candidates": []any{map[string]any{
					"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": ""}}},
					"finishReason": "STOP",
				}}, "usageMetadata": map[string]any{"promptTokenCount": 3, "candidatesTokenCount": 2, "totalTokenCount": 5}},
			)
			return
		}
		mu.Lock()
		judgeBodies = append(judgeBodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, judgeChatResponse(0))
	}
	var eng *guardrail.Engine
	e, eng = newGuardrailEnv(t, respond)
	// keyword+stream_mode=buffer 会按引擎白名单降级为 observe；llm_judge+buffer 才保留流式 buffer。
	installBufferJudge(t, e, eng)
	pm, token := gemGuardBindGemini(t, e, "gem-post-native-up", e.upstream.URL+"/v1beta", 0)

	t.Run("alt_sse", func(t *testing.T) {
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent?alt=sse", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, resp.StatusCode)
		} else {
			t.Fatalf("post_call 流式 buffer 应阻断为非 2xx, got %d body=%s", resp.StatusCode, out)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", resp.StatusCode)
		}
		if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.Contains(ct, "text/event-stream") {
			t.Fatalf("阻断响应不得为 SSE Content-Type: %s", ct)
		}
	})

	t.Run("json_array_envelope", func(t *testing.T) {
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400, body=%s", resp.StatusCode, out)
		}
		if ct := strings.ToLower(resp.Header.Get("Content-Type")); !strings.Contains(ct, "application/json") || strings.Contains(ct, "text/event-stream") {
			t.Fatalf("Content-Type = %q, want application/json 非 SSE", ct)
		}
		var decoded any
		if err := json.Unmarshal([]byte(out), &decoded); err != nil {
			t.Fatalf("响应非合法 JSON: %v body=%s", err, out)
		}
		if _, ok := decoded.(map[string]any); !ok {
			t.Fatalf("响应必须是单个 JSON 对象而非数组: %T %s", decoded, out)
		}
		assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, http.StatusBadRequest)
	})

	mu.Lock()
	gotJudge := strings.Join(judgeBodies, "\n")
	judgeCalls := len(judgeBodies)
	mu.Unlock()
	if judgeCalls < 2 || !strings.Contains(gotJudge, sensitiveReply) {
		t.Fatalf("裁判未收到 Gemini 流式累积文本（calls=%d）: %s", judgeCalls, gotJudge)
	}
}

func TestGeminiIngressGuardrailNonJSON200Passthrough(t *testing.T) {
	t.Parallel()

	const nonJSONBody = "plain upstream text that is not json {"
	e, _ := newGuardrailEnv(t, respondConstantJSON(http.StatusOK, nonJSONBody))
	pm, token := gemGuardBindGemini(t, e, "gem-nonjson-up", e.upstream.URL+"/v1beta", 0)

	resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":generateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
	out := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("非 JSON 200 响应不应被护栏误杀: status=%d body=%s", resp.StatusCode, out)
	}
	if out != nonJSONBody {
		t.Fatalf("非 JSON 响应体未逐字透传: got %q want %q", out, nonJSONBody)
	}
}

func TestGeminiIngressGuardrailTokenizeRoundTrip(t *testing.T) {
	if err := crypto.Configure(tokenizeTestKey, ""); err != nil {
		t.Fatalf("crypto.Configure: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Configure("", "") })

	const pii = "4111111111111111"
	var e *env
	respond := func(w http.ResponseWriter, r *http.Request) {
		echo := "echo " + gemGuardLastGeminiUserText(e.rec.Body())
		if strings.Contains(r.URL.Path, ":streamGenerateContent") {
			gemGuardWriteGeminiSSE(w,
				map[string]any{"candidates": []any{map[string]any{
					"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": echo}}},
				}}},
				map[string]any{"candidates": []any{map[string]any{
					"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": ""}}},
					"finishReason": "STOP",
				}}, "usageMetadata": map[string]any{"promptTokenCount": 4, "candidatesTokenCount": 6, "totalTokenCount": 10}},
			)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, gemGuardGeminiReply(echo))
	}
	var eng *guardrail.Engine
	e, eng = newGuardrailEnv(t, respond)
	vault := tokenvault.NewWithClient(nil)
	if vault == nil {
		t.Fatal("vault 为 nil")
	}
	t.Cleanup(func() { _ = vault.Close() })
	eng.SetTokenVault(vault)
	proxy.CreateKeywordGuardrailForTest(t, e.store, proxy.KeywordGuardrailSpec{
		Name:     "gem-pii-tokenize",
		Hooks:    `["pre_call"]`,
		Config:   `{"patterns":[{"preset":"credit_card","action":"tokenize"}]}`,
		BindSite: true,
	})
	proxy.ReloadGuardrailEngineForTest(t, eng)
	pm, token := gemGuardBindGemini(t, e, "gem-tok-native-up", e.upstream.URL+"/v1beta", 0)
	reqBody := gemGuardRequestBody("my card is "+pii, nil)

	assertUpstreamTokenized := func(t *testing.T) {
		t.Helper()
		upRaw := string(e.rec.RawBody())
		if !strings.Contains(upRaw, "[[AIGATE_PII:") || strings.Contains(upRaw, pii) {
			t.Fatalf("上游收到的应是令牌而非 PII: %s", upRaw)
		}
	}

	t.Run("non_stream", func(t *testing.T) {
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":generateContent", reqBody, map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, body=%s", resp.StatusCode, out)
		}
		assertUpstreamTokenized(t)
		var m map[string]any
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatalf("非流式响应非 JSON: %v body=%s", err, out)
		}
		text := gemGuardGeminiResponseText(m)
		if !strings.Contains(text, pii) || strings.Contains(text, "[[AIGATE_PII:") {
			t.Fatalf("非流式响应未还原 PII: %q", text)
		}
	})

	t.Run("stream_alt_sse", func(t *testing.T) {
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent?alt=sse", reqBody, map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, body=%s", resp.StatusCode, out)
		}
		assertUpstreamTokenized(t)
		if strings.Contains(out, "[[AIGATE_PII:") {
			t.Fatalf("流式 SSE 仍含未还原令牌: %s", out)
		}
		if text := gemGuardSSEGeminiText(t, out); !strings.Contains(text, pii) {
			t.Fatalf("流式 SSE 未还原 PII: text=%q raw=%s", text, out)
		}
	})

	t.Run("stream_json_array", func(t *testing.T) {
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent", reqBody, map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, body=%s", resp.StatusCode, out)
		}
		assertUpstreamTokenized(t)
		if ct := strings.ToLower(resp.Header.Get("Content-Type")); !strings.Contains(ct, "application/json") || strings.Contains(ct, "text/event-stream") {
			t.Fatalf("非 alt=sse Content-Type = %q, want application/json", ct)
		}
		if strings.Contains(out, "[[AIGATE_PII:") {
			t.Fatalf("JSON 数组流仍含未还原令牌: %s", out)
		}
		var arr []map[string]any
		if err := json.Unmarshal([]byte(out), &arr); err != nil || len(arr) == 0 {
			t.Fatalf("响应应为非空 JSON 对象数组: err=%v body=%s", err, out)
		}
		var sb strings.Builder
		for _, m := range arr {
			sb.WriteString(gemGuardGeminiResponseText(m))
		}
		if !strings.Contains(sb.String(), pii) {
			t.Fatalf("JSON 数组流未还原 PII: text=%q raw=%s", sb.String(), out)
		}
	})
}

func TestGeminiIngressGuardrailTokenizeBridgeRoundTrip(t *testing.T) {
	if err := crypto.Configure(tokenizeTestKey, ""); err != nil {
		t.Fatalf("crypto.Configure: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Configure("", "") })

	const pii = "4111111111111111"
	var mu sync.Mutex
	var upstreamBodies []string
	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read OpenAI upstream body: %v", err)
			http.Error(w, "read body failed", http.StatusInternalServerError)
			return
		}
		mu.Lock()
		upstreamBodies = append(upstreamBodies, string(raw))
		mu.Unlock()

		var req struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("unmarshal OpenAI upstream request: %v", err)
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		echo := ""
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" {
				echo = req.Messages[i].Content
				break
			}
		}

		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			chunks := []map[string]any{
				{
					"id": "chatcmpl-gem-tok", "object": "chat.completion.chunk", "model": "mock-openai",
					"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": echo}, "finish_reason": nil}},
				},
				{
					"id": "chatcmpl-gem-tok", "object": "chat.completion.chunk", "model": "mock-openai",
					"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
					"usage":   map[string]any{"prompt_tokens": 4, "completion_tokens": 6, "total_tokens": 10},
				},
			}
			for _, c := range chunks {
				_, _ = io.WriteString(w, "data: "+gemGuardMarshalMap(c)+"\n\n")
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, gemGuardMarshalMap(map[string]any{
			"id": "chatcmpl-gem-tok", "object": "chat.completion", "model": "mock-openai",
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": echo},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 4, "completion_tokens": 6, "total_tokens": 10},
		}))
	}))
	t.Cleanup(openaiSrv.Close)

	e, eng := newGuardrailEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	vault := tokenvault.NewWithClient(nil)
	if vault == nil {
		t.Fatal("vault 为 nil")
	}
	t.Cleanup(func() { _ = vault.Close() })
	eng.SetTokenVault(vault)
	proxy.CreateKeywordGuardrailForTest(t, e.store, proxy.KeywordGuardrailSpec{
		Name:     "gem-pii-tokenize-bridge",
		Hooks:    `["pre_call"]`,
		Config:   `{"patterns":[{"preset":"credit_card","action":"tokenize"}]}`,
		BindSite: true,
	})
	proxy.ReloadGuardrailEngineForTest(t, eng)
	pm := mustCreateProviderModel(t, e.store, newProviderModel("gem-tok-bridge-up", openaiSrv.URL+"/v1"))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)
	reqBody := gemGuardRequestBody("my card is "+pii, nil)

	assertUpstreamTokenized := func(t *testing.T) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(upstreamBodies) == 0 {
			t.Fatal("OpenAI 上游未收到请求")
		}
		upRaw := upstreamBodies[len(upstreamBodies)-1]
		if !strings.Contains(upRaw, "[[AIGATE_PII:") || strings.Contains(upRaw, pii) {
			t.Fatalf("上游收到的应是令牌而非 PII: %s", upRaw)
		}
	}

	t.Run("non_stream", func(t *testing.T) {
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":generateContent", reqBody, map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, body=%s", resp.StatusCode, out)
		}
		assertUpstreamTokenized(t)
		var m map[string]any
		if err := json.Unmarshal([]byte(out), &m); err != nil {
			t.Fatalf("非流式响应非 JSON: %v body=%s", err, out)
		}
		text := gemGuardGeminiResponseText(m)
		if !strings.Contains(text, pii) || strings.Contains(text, "[[AIGATE_PII:") {
			t.Fatalf("桥接非流式响应未还原 PII: %q", text)
		}
	})

	t.Run("stream_alt_sse", func(t *testing.T) {
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent?alt=sse", reqBody, map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, body=%s", resp.StatusCode, out)
		}
		assertUpstreamTokenized(t)
		if strings.Contains(out, "[[AIGATE_PII:") {
			t.Fatalf("桥接流式 SSE 仍含未还原令牌: %s", out)
		}
		if text := gemGuardSSEGeminiText(t, out); !strings.Contains(text, pii) {
			t.Fatalf("桥接流式 SSE 未还原 PII: text=%q raw=%s", text, out)
		}
	})
}

type gemGuardLogSink struct {
	mu      sync.Mutex
	entries []requestlog.Entry
}

func (s *gemGuardLogSink) Submit(e requestlog.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, e)
}

func (s *gemGuardLogSink) snapshot() []requestlog.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]requestlog.Entry(nil), s.entries...)
}

func TestGeminiIngressRequestlogIntegration(t *testing.T) {
	t.Parallel()

	respond := func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			gemGuardWriteGeminiSSE(w,
				map[string]any{"candidates": []any{map[string]any{
					"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "log stream"}}},
				}}},
				map[string]any{"candidates": []any{map[string]any{
					"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": ""}}},
					"finishReason": "STOP",
				}}, "usageMetadata": map[string]any{"promptTokenCount": 3, "candidatesTokenCount": 2, "totalTokenCount": 5}},
			)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, gemGuardGeminiReply("log ok"))
	}
	sink := &gemGuardLogSink{}
	e := newEnv(t, respond, func(next http.Handler) http.Handler {
		return requestlog.Middleware(next, sink, 1<<20)
	})
	pm, token := gemGuardBindGemini(t, e, "gem-log-up", e.upstream.URL+"/v1beta", 0)

	cases := []struct {
		suffix     string
		wantStream bool
	}{
		{suffix: ":generateContent", wantStream: false},
		{suffix: ":streamGenerateContent?alt=sse", wantStream: true},
		{suffix: ":streamGenerateContent", wantStream: true},
	}
	reqIDs := make([]string, 0, len(cases))
	for _, tc := range cases {
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+tc.suffix, gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d, body=%s", tc.suffix, resp.StatusCode, out)
		}
		id := resp.Header.Get(requestlog.RequestIDHeader)
		b, err := hex.DecodeString(id)
		if err != nil || len(b) != 16 {
			t.Fatalf("%s X-AIGate-Request-Id 非 32 位 hex: %q err=%v", tc.suffix, id, err)
		}
		reqIDs = append(reqIDs, id)
	}

	entries := sink.snapshot()
	if len(entries) != len(cases) {
		t.Fatalf("requestlog 条数 = %d, want %d", len(entries), len(cases))
	}
	for i, entry := range entries {
		if entry.ID != reqIDs[i] {
			t.Fatalf("[%d] Entry.ID = %q, want 响应头 %q", i, entry.ID, reqIDs[i])
		}
		if entry.Model != pm.ModelID {
			t.Fatalf("[%d] Entry.Model = %q, want URL 模型名 %q", i, entry.Model, pm.ModelID)
		}
		if entry.Stream != cases[i].wantStream {
			t.Fatalf("[%d] Entry.Stream = %v, want %v", i, entry.Stream, cases[i].wantStream)
		}
		if entry.APIKeyHash == "" || entry.APIKeyHash == token || entry.APIKeyHash != model.HashToken(token) {
			t.Fatalf("[%d] APIKeyHash 异常: %q", i, entry.APIKeyHash)
		}
		encoded := gemGuardJSON(t, entry)
		if strings.Contains(encoded, token) {
			t.Fatalf("[%d] 请求日志记录了完整密钥: %s", i, encoded)
		}
		if strings.Contains(strings.ToLower(entry.RequestHeaders), "x-goog-api-key") {
			t.Fatalf("[%d] 请求日志记录了凭据请求头: %s", i, entry.RequestHeaders)
		}
	}
}

func TestGeminiPassthroughMaxOutputTokensSnakeAlias(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, gemGuardGeminiReply("ok")))
	pm, token := gemGuardBindGemini(t, e, "gem-snake-budget-up", e.upstream.URL+"/v1beta", 128)

	reqBody := gemGuardRequestBody("budget check", map[string]any{
		"generationConfig": map[string]any{"max_output_tokens": 500},
	})
	resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":generateContent", reqBody, map[string]string{"x-goog-api-key": token})
	out := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body=%s", resp.StatusCode, out)
	}
	var up map[string]any
	if err := json.Unmarshal(e.rec.RawBody(), &up); err != nil {
		t.Fatalf("上游请求非 JSON: %v", err)
	}
	gc, ok := up["generationConfig"].(map[string]any)
	if !ok {
		t.Fatalf("缺 generationConfig: %v", up)
	}
	if got, ok := gc["maxOutputTokens"].(float64); !ok || got != 128 {
		t.Fatalf("maxOutputTokens = %#v, want 128", gc["maxOutputTokens"])
	}
	if _, exists := gc["max_output_tokens"]; exists {
		t.Fatalf("上游仍收到蛇形 max_output_tokens，存在 protojson 重复字段风险: %v", gc)
	}
}
