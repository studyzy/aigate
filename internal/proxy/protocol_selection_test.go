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
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
)

// 本文件钉住多协议上游按下游入口协议选择协议的行为：
//   - 期望协议命中时用期望协议；
//   - 未命中时多元素集合按 Responses > Messages > Chat 优先级选择；
//   - 单元素集合保持原行为（回归）；
//   - 主候选不可用时 fallback 目标沿用同一入口期望协议。

// respondByPath 按请求路径返回对应的最小合法上游响应。
func respondByPath(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/v1/chat/completions":
		_, _ = io.WriteString(w, okChatBody)
	case "/v1/messages":
		_, _ = io.WriteString(w, okAnthropicMessage)
	case "/v1/responses":
		_, _ = io.WriteString(w, okResponsesBody)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// TestProtocolSelection_MultiProtocolRoutesByEntry：多协议上游 [responses, anthropic, completions]
// 上，三种入口分别命中各自期望的协议端点，且客户端拿到对应形态的响应。
func TestProtocolSelection_MultiProtocolRoutesByEntry(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondByPath)
	m := newProviderModel("multi", e.upstream.URL+"/v1")
	m.Protocols = []string{model.ModelTypeResponses, model.ModelTypeAnthropic, model.ModelTypeOpenAI}
	mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	t.Run("chat completions entry hits chat endpoint", func(t *testing.T) {
		resp := e.postChat(t, token, reqWithModel("multi"), nil)
		assertStatus(t, resp, http.StatusOK)
		if body := readBody(t, resp); body != withJSONModel(t, okChatBody, "multi") {
			t.Fatalf("body = %q, want chat completion body", body)
		}
		if got := e.rec.Path(); got != "/v1/chat/completions" {
			t.Fatalf("upstream path = %q, want /v1/chat/completions", got)
		}
	})

	t.Run("anthropic messages entry hits messages endpoint", func(t *testing.T) {
		resp := e.postMessagesAPIKey(t, token, anthropicReq("multi", 64))
		assertStatus(t, resp, http.StatusOK)
		if body := readBody(t, resp); body != withJSONModel(t, okAnthropicMessage, "multi") {
			t.Fatalf("body = %q, want anthropic message body", body)
		}
		if got := e.rec.Path(); got != "/v1/messages" {
			t.Fatalf("upstream path = %q, want /v1/messages", got)
		}
	})

	t.Run("responses entry hits responses endpoint", func(t *testing.T) {
		resp := e.postResponses(t, token, `{"model":"multi","input":"hi"}`)
		assertStatus(t, resp, http.StatusOK)
		if body := readBody(t, resp); !strings.Contains(body, `"native answer"`) {
			t.Fatalf("body = %q, want responses body", body)
		}
		if got := e.rec.Path(); got != "/v1/responses" {
			t.Fatalf("upstream path = %q, want /v1/responses", got)
		}
	})
}

// TestProtocolSelection_AnthropicEntryFallsBackToPreferredProtocol：上游只有 [responses, completions]
// 时，/v1/messages 未命中期望协议，按优先级走 openai-responses 的转换路径。
func TestProtocolSelection_AnthropicEntryFallsBackToPreferredProtocol(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondByPath)
	m := newProviderModel("combo", e.upstream.URL+"/v1")
	m.Protocols = []string{model.ModelTypeResponses, model.ModelTypeOpenAI}
	mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	resp := e.postMessagesAPIKey(t, token, anthropicReq("combo", 64))
	assertStatus(t, resp, http.StatusOK)
	body := readBody(t, resp)
	if !strings.Contains(body, `"type":"message"`) || !strings.Contains(body, `"native answer"`) {
		t.Fatalf("body = %q, want anthropic message converted from responses", body)
	}
	if got := e.rec.Path(); got != "/v1/responses" {
		t.Fatalf("upstream path = %q, want /v1/responses", got)
	}
}

// TestProtocolSelection_AnthropicEntryChatOnlyUpstream：仅 [openai-completions] 的上游
// 收到 /v1/messages 请求时仍走 chat 转换路径（回归）。
func TestProtocolSelection_AnthropicEntryChatOnlyUpstream(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondByPath)
	m := newProviderModel("chat-only", e.upstream.URL+"/v1")
	m.Protocols = []string{model.ModelTypeOpenAI}
	mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	resp := e.postMessagesAPIKey(t, token, anthropicReq("chat-only", 64))
	assertStatus(t, resp, http.StatusOK)
	body := readBody(t, resp)
	if !strings.Contains(body, `"type":"message"`) || !strings.Contains(body, `"hi"`) {
		t.Fatalf("body = %q, want anthropic message converted from chat", body)
	}
	if got := e.rec.Path(); got != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q, want /v1/chat/completions", got)
	}
}

// TestProtocolSelection_FallbackKeepsEntryProtocol：主候选返回 500 后切到多协议候选，
// fallback 目标仍按入口期望协议（anthropic-messages）选择端点。
func TestProtocolSelection_FallbackKeepsEntryProtocol(t *testing.T) {
	t.Parallel()

	primaryUpstream := newCountingUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"primary unavailable"}}`)
	})
	e := newEnv(t, respondConstantJSON(http.StatusOK, okAnthropicMessage))
	pm := mustCreateProviderModel(t, e.store, withCompat(newProviderModel("mock-a", primaryUpstream.URL()),
		compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
	bm := newProviderModel("mock-b", e.upstream.URL+"/v1")
	bm.Protocols = []string{model.ModelTypeResponses, model.ModelTypeAnthropic, model.ModelTypeOpenAI}
	mustCreateProviderModel(t, e.store, bm)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	seedCandidateChain(t, e.store, key, "mock-a", pm, bm)

	resp := e.postMessagesAPIKey(t, token, anthropicReq("mock-a", 64))
	assertStatus(t, resp, http.StatusOK)
	if body := readBody(t, resp); body != withJSONModel(t, okAnthropicMessage, "mock-a") {
		t.Fatalf("body = %q, want anthropic message body from fallback", body)
	}
	if got := e.rec.Path(); got != "/v1/messages" {
		t.Fatalf("fallback upstream path = %q, want /v1/messages", got)
	}
}

// TestProtocolSelection_ChatEntryRejectsRealtimeModel：实时协议上游不会进入 chat 入口候选集，
// 解析阶段按「无可用目标」返回 400，且不向任何上游发出 HTTP 请求。
func TestProtocolSelection_ChatEntryRejectsRealtimeModel(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondByPath)
	m := newProviderModel("realtime-only", e.upstream.URL+"/v1")
	m.Protocols = []string{protocol.TypeOpenAIRealtime}
	mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	resp := e.postChat(t, token, reqWithModel("realtime-only"), nil)
	assertStatus(t, resp, http.StatusBadRequest)
	if body := readBody(t, resp); !strings.Contains(body, "no available upstream model for this model") {
		t.Fatalf("body = %q, want no usable target message", body)
	}
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0 (realtime model must not be sent as chat)", got)
	}
}
