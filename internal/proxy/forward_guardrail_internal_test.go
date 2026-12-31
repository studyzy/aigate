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

// 本文件是代理护栏胶水与协议错误契约的白盒用例（设计 §4.7 / §4.7.1）：
//   - 路由识别只接受四类 POST 推理路径，忽略 query，不识别计数/模型列表等路径；
//   - 四类 route 的协议原生错误信封字段与状态码逐项对齐 §4.7.1；
//   - 站点级 / 密钥级绑定生效、模型级绑定因 ServiceModelID=0 不命中，block/mask/fail_closed
//     行为与现有 pre_call 一致，且不读取/剥离 metadata.guardrails 与 session_id。

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/model"
)

func TestForwardGuardrailRoute(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		method    string
		path      string
		wantRoute string
		wantOK    bool
	}{
		{"messages", http.MethodPost, "/v1/messages", guardrailAnthropicRoute, true},
		{"messages with query", http.MethodPost, "/v1/messages?beta=true", guardrailAnthropicRoute, true},
		{"chat", http.MethodPost, "/v1/chat/completions", chatRoute, true},
		{"chat with query", http.MethodPost, "/v1/chat/completions?api-version=1", chatRoute, true},
		{"responses", http.MethodPost, "/v1/responses", responsesRoute, true},
		{"responses with query", http.MethodPost, "/v1/responses?store=false", responsesRoute, true},
		{"gemini generate", http.MethodPost, "/v1beta/models/gemini-2.0-flash:generateContent", forwardGeminiRoute, true},
		{"gemini generate with query", http.MethodPost, "/v1beta/models/gemini-2.0-flash:generateContent?key=x", forwardGeminiRoute, true},
		{"gemini stream", http.MethodPost, "/v1beta/models/gemini-2.0-flash:streamGenerateContent", forwardGeminiRoute, true},
		{"gemini stream with query", http.MethodPost, "/v1beta/models/gemini-2.0-flash:streamGenerateContent?alt=sse", forwardGeminiRoute, true},
		{"GET messages", http.MethodGet, "/v1/messages", "", false},
		{"GET chat", http.MethodGet, "/v1/chat/completions", "", false},
		{"GET models", http.MethodGet, "/v1/models", "", false},
		{"messages count tokens", http.MethodPost, "/v1/messages/count_tokens", "", false},
		{"responses input tokens", http.MethodPost, "/v1/responses/input_tokens", "", false},
		{"embeddings", http.MethodPost, "/v1/embeddings", "", false},
		{"gemini embed", http.MethodPost, "/v1beta/models/text-embedding-004:embedContent", "", false},
		{"gemini count tokens", http.MethodPost, "/v1beta/models/gemini-2.0-flash:countTokens", "", false},
		{"gemini missing model", http.MethodPost, "/v1beta/models/:generateContent", "", false},
		{"gemini extra suffix", http.MethodPost, "/v1beta/models/gemini-2.0-flash:generateContent/extra", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			route, ok := forwardGuardrailRoute(tc.method, tc.path)
			if ok != tc.wantOK || route != tc.wantRoute {
				t.Fatalf("forwardGuardrailRoute(%q, %q) = (%q, %v), want (%q, %v)",
					tc.method, tc.path, route, ok, tc.wantRoute, tc.wantOK)
			}
		})
	}
}

func TestWriteForwardProtocolErrorContract(t *testing.T) {
	t.Parallel()

	specCases := []struct {
		name    string
		status  int
		spec    forwardErrorSpec
		message string
	}{
		{"guardrail block", http.StatusBadRequest, forwardErrGuardrailBlock, "request blocked by guardrail"},
		{"body too large", http.StatusRequestEntityTooLarge, forwardErrBodyTooLarge, "request body too large"},
		{"unsupported encoding", http.StatusUnsupportedMediaType, forwardErrUnsupportedEncoding, "unsupported content encoding"},
		{"guardrail unavailable", http.StatusServiceUnavailable, forwardErrGuardrailUnavailable, "guardrail unavailable"},
		{"guardrail rewrite", http.StatusInternalServerError, forwardErrGuardrailRewrite, "failed to apply guardrail rewrite"},
		{"internal", http.StatusInternalServerError, forwardErrInternal, "internal server error"},
		{"upstream", http.StatusBadGateway, forwardErrUpstream, "upstream request failed"},
	}
	routes := []string{chatRoute, responsesRoute, guardrailAnthropicRoute, forwardGeminiRoute}

	for _, sc := range specCases {
		for _, route := range routes {
			t.Run(sc.name+"/"+route, func(t *testing.T) {
				rec := httptest.NewRecorder()
				writeForwardProtocolError(rec, route, sc.status, sc.spec, sc.message)
				if rec.Code != sc.status {
					t.Fatalf("status = %d, want %d", rec.Code, sc.status)
				}
				got := decodeForwardJSON(t, rec.Body.Bytes())
				var want map[string]any
				switch route {
				case chatRoute, responsesRoute:
					want = map[string]any{"error": map[string]any{
						"message": sc.message,
						"type":    sc.spec.chatType,
						"param":   nil,
						"code":    sc.spec.chatCode,
					}}
				case guardrailAnthropicRoute:
					want = map[string]any{
						"type": "error",
						"error": map[string]any{
							"type":    sc.spec.anthropicType,
							"message": sc.message,
						},
					}
				case forwardGeminiRoute:
					want = map[string]any{"error": map[string]any{
						"code":    float64(sc.status),
						"message": sc.message,
						"status":  sc.spec.geminiStatus,
					}}
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("body = %#v, want %#v", got, want)
				}
			})
		}
	}

	t.Run("unknown route falls back to generic error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writeForwardProtocolError(rec, "unknown.route", http.StatusBadGateway, forwardErrUpstream, "upstream request failed")
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
		got := decodeForwardJSON(t, rec.Body.Bytes())
		want := map[string]any{"error": map[string]any{
			"message": "upstream request failed",
			"type":    "error",
			"code":    float64(http.StatusBadGateway),
		}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("body = %#v, want %#v", got, want)
		}
	})

	t.Run("generic error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writeForwardGenericError(rec, http.StatusMethodNotAllowed, "method not allowed")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
		got := decodeForwardJSON(t, rec.Body.Bytes())
		want := map[string]any{"error": map[string]any{
			"message": "method not allowed",
			"type":    "error",
			"code":    float64(http.StatusMethodNotAllowed),
		}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("body = %#v, want %#v", got, want)
		}
	})
}

func TestApplyForwardGuardrails(t *testing.T) {
	// 不用 t.Parallel：引擎装配与守卫注册共享进程级状态。

	const forbiddenChat = `{"model":"mock-a","messages":[{"role":"user","content":"this is forbidden content"}]}`

	blockCases := []struct {
		name  string
		route string
		path  string
		body  string
		guard string
	}{
		{"chat block", chatRoute, "/v1/chat/completions", forbiddenChat, "fwd-block-chat"},
		{"anthropic block", guardrailAnthropicRoute, "/v1/messages",
			`{"model":"claude-x","max_tokens":16,"messages":[{"role":"user","content":"forbidden"}]}`, "fwd-block-anthropic"},
		{"responses block", responsesRoute, "/v1/responses",
			`{"model":"mock-a","input":"forbidden"}`, "fwd-block-responses"},
		{"gemini stream block", forwardGeminiRoute, "/v1beta/models/gemini-x:streamGenerateContent?alt=sse",
			`{"contents":[{"parts":[{"text":"forbidden"}]}]}`, "fwd-block-gemini"},
	}
	for _, tc := range blockCases {
		t.Run(tc.name, func(t *testing.T) {
			store := newGuardrailTestStore(t)
			CreateKeywordGuardrailForTest(t, store, KeywordGuardrailSpec{
				Name:     tc.guard,
				Hooks:    `["pre_call"]`,
				Config:   `{"words":[{"value":"forbidden","action":"block"}]}`,
				BindSite: true,
			})
			eng := StartGuardrailEngineForTest(t, store)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			body := []byte(tc.body)
			got, ok := applyForwardGuardrails(rec, req, eng, forwardIdentity{APIKeyID: 7, UserID: 8, GroupID: 9, KeyHash: "hash"}, tc.route, body)
			if ok {
				t.Fatalf("applyForwardGuardrails ok = true, want false on block")
			}
			if got != nil {
				t.Fatalf("rewritten body = %q, want nil on block", got)
			}
			assertForwardBlockResponse(t, rec, tc.route, tc.guard)
		})
	}

	t.Run("mask rewrites body and keeps metadata untouched", func(t *testing.T) {
		store := newGuardrailTestStore(t)
		CreateKeywordGuardrailForTest(t, store, KeywordGuardrailSpec{
			Name:     "fwd-mask",
			Hooks:    `["pre_call"]`,
			Config:   `{"mask_tag":"[MASKED]","words":[{"value":"topsecret","action":"mask"}]}`,
			BindSite: true,
		})
		eng := StartGuardrailEngineForTest(t, store)

		body := []byte(`{"model":"mock-a","messages":[{"role":"user","content":"key is topsecret ok"}],"metadata":{"guardrails":["ignored"],"session_id":"sess-1"}}`)
		original := string(body)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		got, ok := applyForwardGuardrails(rec, req, eng, forwardIdentity{APIKeyID: 7, UserID: 8, GroupID: 9}, chatRoute, body)
		if !ok {
			t.Fatalf("applyForwardGuardrails ok = false, want true on mask")
		}
		if string(body) != original {
			t.Fatalf("original body mutated: %q, want %q", string(body), original)
		}
		if string(got) == original {
			t.Fatalf("rewritten body equals original, want mask applied")
		}
		rewritten := decodeForwardJSON(t, got)
		msgs, _ := rewritten["messages"].([]any)
		if len(msgs) == 0 {
			t.Fatalf("rewritten messages = %#v", rewritten["messages"])
		}
		first, _ := msgs[0].(map[string]any)
		content, _ := first["content"].(string)
		if strings.Contains(content, "topsecret") {
			t.Fatalf("rewritten content = %q, want masked", content)
		}
		if !strings.Contains(content, "[MASKED]") {
			t.Fatalf("rewritten content = %q, want mask tag", content)
		}
		// 代理不读取也不剥离 metadata.guardrails / metadata.session_id。
		md, ok := rewritten["metadata"].(map[string]any)
		if !ok {
			t.Fatalf("rewritten metadata = %#v, want preserved object", rewritten["metadata"])
		}
		if _, exists := md["guardrails"]; !exists {
			t.Fatalf("metadata.guardrails stripped, want preserved: %#v", md)
		}
		if md["session_id"] != "sess-1" {
			t.Fatalf("metadata.session_id = %#v, want sess-1", md["session_id"])
		}
		if got := rec.Header().Get(guardrailNamesHeader); got != "fwd-mask" {
			t.Fatalf("%s = %q, want fwd-mask", guardrailNamesHeader, got)
		}
		if got := rec.Header().Get(guardrailOutcomeHeader); got != string(guardrail.ActionMask) {
			t.Fatalf("%s = %q, want mask", guardrailOutcomeHeader, got)
		}
	})

	t.Run("nil engine returns original body", func(t *testing.T) {
		body := []byte(forbiddenChat)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		got, ok := applyForwardGuardrails(rec, req, nil, forwardIdentity{}, chatRoute, body)
		if !ok || string(got) != string(body) {
			t.Fatalf("applyForwardGuardrails = (%q, %v), want original body and true", got, ok)
		}
		if rec.Header().Get(guardrailOutcomeHeader) != "" {
			t.Fatalf("unexpected outcome header %q", rec.Header().Get(guardrailOutcomeHeader))
		}
	})

	t.Run("non-object JSON returns original body", func(t *testing.T) {
		store := newGuardrailTestStore(t)
		eng := StartGuardrailEngineForTest(t, store)
		for _, body := range []string{"not json", "[]", "null", `"text"`} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			got, ok := applyForwardGuardrails(rec, req, eng, forwardIdentity{}, chatRoute, []byte(body))
			if !ok || string(got) != body {
				t.Fatalf("body %q: applyForwardGuardrails = (%q, %v), want original body and true", body, got, ok)
			}
		}
	})

	t.Run("key scope binding applies", func(t *testing.T) {
		store := newGuardrailTestStore(t)
		ownerID := forwardTestUser(t, store, "fwd-key-owner")
		keyID := forwardTestKey(t, store, ownerID, "fwd-key")
		gid := CreateKeywordGuardrailForTest(t, store, KeywordGuardrailSpec{
			Name:   "fwd-key-block",
			Hooks:  `["pre_call"]`,
			Config: `{"words":[{"value":"forbidden","action":"block"}]}`,
		})
		if err := store.ReplaceGuardrailBindings(context.Background(), gid, []model.GuardrailBinding{{
			Scope: model.GuardrailScopeKey, TargetID: keyID, Enabled: true,
		}}); err != nil {
			t.Fatalf("bind key guardrail: %v", err)
		}
		eng := StartGuardrailEngineForTest(t, store)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(forbiddenChat))
		got, ok := applyForwardGuardrails(rec, req, eng, forwardIdentity{APIKeyID: keyID, UserID: ownerID}, chatRoute, []byte(forbiddenChat))
		if ok || got != nil {
			t.Fatalf("key-bound request = (%q, %v), want blocked", got, ok)
		}
		assertForwardBlockResponse(t, rec, chatRoute, "fwd-key-block")

		otherRec := httptest.NewRecorder()
		otherReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(forbiddenChat))
		otherGot, otherOK := applyForwardGuardrails(otherRec, otherReq, eng, forwardIdentity{APIKeyID: keyID + 100, UserID: ownerID}, chatRoute, []byte(forbiddenChat))
		if !otherOK || string(otherGot) != forbiddenChat {
			t.Fatalf("other key request = (%q, %v), want original body allowed", otherGot, otherOK)
		}
	})

	t.Run("model scope binding does not apply", func(t *testing.T) {
		store := newGuardrailTestStore(t)
		svcID := forwardTestServiceModel(t, store, "fwd-svc")
		gid := CreateKeywordGuardrailForTest(t, store, KeywordGuardrailSpec{
			Name:   "fwd-model-block",
			Hooks:  `["pre_call"]`,
			Config: `{"words":[{"value":"forbidden","action":"block"}]}`,
		})
		if err := store.ReplaceGuardrailBindings(context.Background(), gid, []model.GuardrailBinding{{
			Scope: model.GuardrailScopeModel, TargetID: svcID, Enabled: true,
		}}); err != nil {
			t.Fatalf("bind model guardrail: %v", err)
		}
		eng := StartGuardrailEngineForTest(t, store)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(forbiddenChat))
		got, ok := applyForwardGuardrails(rec, req, eng, forwardIdentity{APIKeyID: 7}, chatRoute, []byte(forbiddenChat))
		if !ok || string(got) != forbiddenChat {
			t.Fatalf("model-bound request = (%q, %v), want original body allowed (ServiceModelID=0)", got, ok)
		}
		if rec.Code == http.StatusBadRequest {
			t.Fatalf("status = 400, want model binding ignored with ServiceModelID=0")
		}
	})

	t.Run("fail closed maps to 503", func(t *testing.T) {
		store := newGuardrailTestStore(t)
		CreateFailingGuardrailForTest(t, store, "fwd-failing", `["pre_call"]`)
		eng := StartGuardrailEngineForTest(t, store)

		rec := httptest.NewRecorder()
		body := []byte(`{"model":"mock-a","messages":[{"role":"user","content":"hi"}]}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		got, ok := applyForwardGuardrails(rec, req, eng, forwardIdentity{APIKeyID: 7}, chatRoute, body)
		if ok || got != nil {
			t.Fatalf("fail-closed request = (%q, %v), want blocked", got, ok)
		}
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		if got := rec.Header().Get(guardrailOutcomeHeader); got != string(guardrail.ActionError) {
			t.Fatalf("%s = %q, want error", guardrailOutcomeHeader, got)
		}
		parsed := decodeForwardJSON(t, rec.Body.Bytes())
		errObj := forwardErrorObject(t, parsed)
		if errObj["type"] != "guardrail_unavailable" || errObj["code"] != "guardrail_unavailable" {
			t.Fatalf("error = %#v, want guardrail_unavailable/guardrail_unavailable", errObj)
		}
		if errObj["message"] != msgGuardrailUnavailable {
			t.Fatalf("message = %#v, want %q", errObj["message"], msgGuardrailUnavailable)
		}
	})

	t.Run("engine error maps to 503", func(t *testing.T) {
		store := newGuardrailTestStore(t)
		CreateKeywordGuardrailForTest(t, store, KeywordGuardrailSpec{
			Name:     "fwd-invalid-config",
			Hooks:    `["pre_call"]`,
			Config:   `{"words":[`,
			BindSite: true,
		})
		eng := StartGuardrailEngineForTest(t, store)

		rec := httptest.NewRecorder()
		body := []byte(forbiddenChat)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		got, ok := applyForwardGuardrails(rec, req, eng, forwardIdentity{APIKeyID: 7}, chatRoute, body)
		if ok || got != nil {
			t.Fatalf("engine-error request = (%q, %v), want blocked", got, ok)
		}
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		parsed := decodeForwardJSON(t, rec.Body.Bytes())
		errObj := forwardErrorObject(t, parsed)
		if errObj["type"] != "guardrail_unavailable" || errObj["code"] != "guardrail_unavailable" || errObj["message"] != msgGuardrailUnavailable {
			t.Fatalf("error = %#v, want 503 guardrail_unavailable contract", errObj)
		}
	})
}

// decodeForwardJSON 解析 JSON 对象响应体（测试辅助）。
func decodeForwardJSON(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode JSON %q: %v", raw, err)
	}
	return got
}

// forwardErrorObject 取出错误信封里的 error 对象（测试辅助）。
func forwardErrorObject(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	obj, ok := body["error"].(map[string]any)
	if !ok {
		t.Fatalf("error field = %#v, want object", body["error"])
	}
	return obj
}

// assertForwardBlockResponse 断言护栏 block 的协议原生 400 响应与护栏头（测试辅助）。
func assertForwardBlockResponse(t *testing.T, rec *httptest.ResponseRecorder, route, guardrailName string) {
	t.Helper()
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(guardrailNamesHeader); got != guardrailName {
		t.Fatalf("%s = %q, want %q", guardrailNamesHeader, got, guardrailName)
	}
	if got := rec.Header().Get(guardrailOutcomeHeader); got != string(guardrail.ActionBlock) {
		t.Fatalf("%s = %q, want block", guardrailOutcomeHeader, got)
	}
	wantMsg := msgGuardrailBlocked + ": " + guardrailName
	parsed := decodeForwardJSON(t, rec.Body.Bytes())
	switch route {
	case chatRoute, responsesRoute:
		errObj := forwardErrorObject(t, parsed)
		if errObj["message"] != wantMsg {
			t.Fatalf("error.message = %#v, want %q", errObj["message"], wantMsg)
		}
		if errObj["type"] != "guardrail_violation" || errObj["code"] != "guardrail_violation" {
			t.Fatalf("error type/code = %#v/%#v, want guardrail_violation/guardrail_violation", errObj["type"], errObj["code"])
		}
		if param, exists := errObj["param"]; !exists || param != nil {
			t.Fatalf("error.param = (%#v, %v), want explicit null", param, exists)
		}
	case guardrailAnthropicRoute:
		if parsed["type"] != "error" {
			t.Fatalf("body.type = %#v, want error", parsed["type"])
		}
		errObj := forwardErrorObject(t, parsed)
		if errObj["type"] != "invalid_request_error" || errObj["message"] != wantMsg {
			t.Fatalf("anthropic error = %#v, want invalid_request_error/%q", errObj, wantMsg)
		}
	case forwardGeminiRoute:
		errObj := forwardErrorObject(t, parsed)
		if errObj["code"] != float64(http.StatusBadRequest) || errObj["status"] != "INVALID_ARGUMENT" || errObj["message"] != wantMsg {
			t.Fatalf("gemini error = %#v, want 400/INVALID_ARGUMENT/%q", errObj, wantMsg)
		}
	default:
		t.Fatalf("unexpected route %q", route)
	}
}

// forwardTestUser 入库一个测试用户并返回 ID。
func forwardTestUser(t *testing.T, store *model.Store, name string) uint {
	t.Helper()
	_, hash, _, err := model.GenerateToken(model.TokenPrefixAccess)
	if err != nil {
		t.Fatalf("generate user token: %v", err)
	}
	u := &model.User{Username: name, APITokenHash: hash}
	if err := store.CreateUser(context.Background(), u); err != nil {
		t.Fatalf("create user %q: %v", name, err)
	}
	return u.ID
}

// forwardTestKey 入库一个属于 ownerID 的测试密钥并返回 ID。
func forwardTestKey(t *testing.T, store *model.Store, ownerID uint, name string) uint {
	t.Helper()
	_, hash, prefix, err := model.GenerateToken(model.TokenPrefixKey)
	if err != nil {
		t.Fatalf("generate key token: %v", err)
	}
	k := &model.APIKey{Name: name, UserID: ownerID, ProxyTokenHash: hash, ProxyTokenPrefix: prefix}
	if err := store.CreateAPIKeyWithServiceModels(context.Background(), k, nil); err != nil {
		t.Fatalf("create key %q: %v", name, err)
	}
	return k.ID
}

// forwardTestServiceModel 入库一个下游模型并返回 ID（scope=model 的绑定目标）。
func forwardTestServiceModel(t *testing.T, store *model.Store, name string) uint {
	t.Helper()
	svc := &model.AIModel{Name: name, Enabled: true}
	if err := store.CreateServiceModel(context.Background(), svc); err != nil {
		t.Fatalf("create service model %q: %v", name, err)
	}
	return svc.ID
}
