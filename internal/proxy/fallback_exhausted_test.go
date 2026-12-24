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

// 本文件回归「fallback 启用但候选链已耗尽」时不得静默返回空 200：
//   - 单候选、fallback=on：上游 429/5xx 必须回写给客户端；
//   - 多候选但后续候选熔断打开：同样必须回写当前失败，而不是空响应。

import (
	"net/http"
	"strings"
	"testing"

	"aigate/internal/model"
)

// TestFallbackExhausted_ReturnsUpstreamError 覆盖各入口在单候选 fallback=on 时
// 上游 503 不得变成空 200。
func TestFallbackExhausted_ReturnsUpstreamError(t *testing.T) {
	const upstreamErr = `{"error":{"message":"primary down"}}`

	t.Run("chat_openai", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusServiceUnavailable, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newProviderModel("mock-a", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postChat(t, token, reqWithModel("mock-a"), nil)
		assertStatus(t, resp, http.StatusServiceUnavailable)
		if body := readBody(t, resp); !strings.Contains(body, "primary down") {
			t.Fatalf("body = %s, want upstream failure body", body)
		}
	})

	t.Run("messages_chat_conversion", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusServiceUnavailable, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newProviderModel("mock-a", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postMessagesBearer(t, token, anthropicReq("mock-a", 64))
		assertStatus(t, resp, http.StatusServiceUnavailable)
		if body := readBody(t, resp); !strings.Contains(body, `"type":"error"`) {
			t.Fatalf("body = %s, want anthropic error envelope", body)
		}
	})

	t.Run("messages_anthropic_passthrough", func(t *testing.T) {
		const anthropicErr = `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`
		e := newEnv(t, respondConstantJSON(http.StatusServiceUnavailable, anthropicErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newAnthropicProviderModel("mock-claude", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postMessagesBearer(t, token, anthropicReq("mock-claude", 64))
		assertStatus(t, resp, http.StatusServiceUnavailable)
		if body := readBody(t, resp); !strings.Contains(body, "busy") {
			t.Fatalf("body = %s, want upstream failure body", body)
		}
	})

	t.Run("responses_chat_conversion", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusServiceUnavailable, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newProviderModel("mock-a", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postResponses(t, token, `{"model":"mock-a","input":"hi"}`)
		assertStatus(t, resp, http.StatusServiceUnavailable)
		if body := readBody(t, resp); !strings.Contains(body, "primary down") {
			t.Fatalf("body = %s, want upstream failure body", body)
		}
	})

	t.Run("responses_messages_route", func(t *testing.T) {
		const anthropicErr = `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`
		e := newEnv(t, respondConstantJSON(http.StatusServiceUnavailable, anthropicErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newAnthropicProviderModel("mock-claude", e.upstream.URL),
			compatJSON(t, model.CompatOptions{
				Fallback:       model.FallbackOn,
				ResponsesRoute: model.ResponsesRouteMessages,
			})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postResponses(t, token, `{"model":"mock-claude","input":"hi"}`)
		assertStatus(t, resp, http.StatusServiceUnavailable)
		if body := readBody(t, resp); !strings.Contains(body, "busy") {
			t.Fatalf("body = %s, want upstream failure body", body)
		}
	})

	t.Run("responses_passthrough", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusServiceUnavailable, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newResponsesProviderModel("mock-responses", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postResponses(t, token, `{"model":"mock-responses","input":"hi"}`)
		assertStatus(t, resp, http.StatusServiceUnavailable)
		if body := readBody(t, resp); !strings.Contains(body, "primary down") {
			t.Fatalf("body = %s, want upstream failure body", body)
		}
	})
}

// TestFallbackExhausted_AllFallbackCandidatesOpen 验证链上后续候选熔断打开时，
// 当前失败的响应仍被回写，而不是静默返回空 200。
func TestFallbackExhausted_AllFallbackCandidatesOpen(t *testing.T) {
	e, upA, upB := newResilienceEnv(t,
		failAll(http.StatusServiceUnavailable, "primary down"),
		failAll(http.StatusServiceUnavailable, "backup down"))
	pm := mustCreateProviderModel(t, e.store, withCompat(
		newProviderModel("mock-a", upA.URL()),
		compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
	bm := mustCreateProviderModel(t, e.store, withCompat(
		newProviderModel("mock-b", upB.URL()),
		compatJSON(t, model.CompatOptions{BreakerThreshold: 1})))
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	seedCandidateChain(t, e.store, key, "mock-a", pm, bm)

	first := e.postResponses(t, token, `{"model":"mock-a","input":"hi"}`)
	assertStatus(t, first, http.StatusServiceUnavailable)
	if body := readBody(t, first); !strings.Contains(body, "backup down") {
		t.Fatalf("first body = %s, want backup failure", body)
	}
	if got := upB.CallsFor("mock-b"); got != 1 {
		t.Fatalf("backup calls = %d, want 1 (trial opened the breaker)", got)
	}

	second := e.postResponses(t, token, `{"model":"mock-a","input":"hi"}`)
	assertStatus(t, second, http.StatusServiceUnavailable)
	if body := readBody(t, second); !strings.Contains(body, "primary down") {
		t.Fatalf("second body = %s, want primary failure (not empty 200)", body)
	}
	if got := upB.CallsFor("mock-b"); got != 1 {
		t.Fatalf("backup calls = %d, want 1 (open breaker must be skipped)", got)
	}
	if got := upA.CallsFor("mock-a"); got != 2 {
		t.Fatalf("primary calls = %d, want 2", got)
	}
}

// TestFallbackExhausted_StreamingReturnsUpstreamError 覆盖各流式入口在单候选
// fallback=on 时，上游 429/5xx 必须回写错误状态与非空错误体，不能变成空 200。
func TestFallbackExhausted_StreamingReturnsUpstreamError(t *testing.T) {
	const upstreamErr = `{"error":{"message":"primary down"}}`
	const anthropicErr = `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`

	assertErrorResponse := func(t *testing.T, resp *http.Response) {
		t.Helper()
		if resp.StatusCode < http.StatusBadRequest {
			t.Fatalf("status = %d, want error status (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		if body := strings.TrimSpace(readBody(t, resp)); body == "" {
			t.Fatalf("status = %d returned empty body", resp.StatusCode)
		}
	}

	t.Run("chat_openai", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusTooManyRequests, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newProviderModel("mock-a", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postChat(t, token,
			`{"model":"mock-a","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
		assertErrorResponse(t, resp)
	})

	t.Run("messages_chat_conversion", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusServiceUnavailable, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newProviderModel("mock-a", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postMessagesBearer(t, token,
			`{"model":"mock-a","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		assertErrorResponse(t, resp)
	})

	t.Run("messages_anthropic_passthrough", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusTooManyRequests, anthropicErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newAnthropicProviderModel("mock-claude", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postMessagesBearer(t, token,
			`{"model":"mock-claude","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		assertErrorResponse(t, resp)
	})

	t.Run("responses_chat_conversion", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusServiceUnavailable, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newProviderModel("mock-a", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postResponses(t, token, `{"model":"mock-a","input":"hi","stream":true}`)
		assertErrorResponse(t, resp)
	})

	t.Run("responses_messages_route", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusServiceUnavailable, anthropicErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newAnthropicProviderModel("mock-claude", e.upstream.URL),
			compatJSON(t, model.CompatOptions{
				Fallback:       model.FallbackOn,
				ResponsesRoute: model.ResponsesRouteMessages,
			})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postResponses(t, token, `{"model":"mock-claude","input":"hi","stream":true}`)
		assertErrorResponse(t, resp)
	})

	t.Run("responses_passthrough", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusServiceUnavailable, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newResponsesProviderModel("mock-responses", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postResponses(t, token, `{"model":"mock-responses","input":"hi","stream":true}`)
		assertErrorResponse(t, resp)
	})
}

// TestFallbackEnabled_StreamingClientErrorPreserved 回归「开启 fallback/breaker 时，
// 流式请求遇到不可重试的上游 4xx 不得被改写成 502」：状态码与错误体按各路线
// 未启用 fallback 时的形态保留（chat/responses 透传上游 JSON，Anthropic 转换路线回 Anthropic 信封）。
func TestFallbackEnabled_StreamingClientErrorPreserved(t *testing.T) {
	const upstreamErr = `{"error":{"message":"bad request detail","type":"invalid_request_error"}}`

	assertPreserved := func(t *testing.T, resp *http.Response) {
		t.Helper()
		assertStatus(t, resp, http.StatusBadRequest)
		if body := readBody(t, resp); body != upstreamErr {
			t.Fatalf("body = %q, want upstream 4xx body %q", body, upstreamErr)
		}
	}

	t.Run("chat_fallback", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusBadRequest, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newProviderModel("mock-a", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postChat(t, token,
			`{"model":"mock-a","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
		assertPreserved(t, resp)
	})

	t.Run("chat_breaker", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusBadRequest, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newProviderModel("mock-a", e.upstream.URL),
			compatJSON(t, model.CompatOptions{BreakerThreshold: 1})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postChat(t, token,
			`{"model":"mock-a","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
		assertPreserved(t, resp)
	})

	t.Run("messages_conversion", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusBadRequest, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newProviderModel("mock-gpt", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postMessagesBearer(t, token,
			`{"model":"mock-gpt","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		assertStatus(t, resp, http.StatusBadRequest)
		if body := readBody(t, resp); !strings.Contains(body, `"type":"error"`) ||
			!strings.Contains(body, "upstream returned status 400") {
			t.Fatalf("body = %q, want anthropic error envelope preserving upstream 400", body)
		}
	})

	t.Run("responses_conversion", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusBadRequest, upstreamErr))
		m := mustCreateProviderModel(t, e.store, withCompat(
			newProviderModel("mock-a", e.upstream.URL),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postResponses(t, token, `{"model":"mock-a","input":"hi","stream":true}`)
		assertPreserved(t, resp)
	})
}
