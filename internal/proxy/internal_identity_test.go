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

// 数据面进程内密钥身份测试：context 携带内部 APIKey 时，两个入站口在不带鉴权头的情况下
// 仍按既有启用/过期检查放行，并按该密钥算模型可见性与用量归属。
package proxy_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/auth"
	"github.com/tencentcloud/aigate/internal/model"
)

// injectInternalKey 返回一个中间件：把 *internalKey 指向的密钥作为进程内身份写入请求 context。
// nil 指针表示本用例不注入内部身份（保持外部 header 鉴权路径）。
func injectInternalKey(internalKey **model.APIKey) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if k := *internalKey; k != nil {
				r = r.WithContext(auth.WithInternalIdentity(r.Context(), nil, k))
			}
			next.ServeHTTP(w, r)
		})
	}
}

// internalModelsIDs 不带 Authorization 头发起 /v1/models 并返回可见模型 id 集合。
func internalModelsIDs(t *testing.T, e *env) map[string]bool {
	t.Helper()
	resp := e.getModels(t, "")
	assertStatus(t, resp, http.StatusOK)
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(readBody(t, resp)), &payload); err != nil {
		t.Fatalf("decode models payload: %v", err)
	}
	out := make(map[string]bool, len(payload.Data))
	for _, entry := range payload.Data {
		id, _ := entry["id"].(string)
		out[id] = true
	}
	return out
}

// refreshKey 从库中重新读取密钥（用于把「改停用/改过期」后的状态交给 context）。
func refreshKey(t *testing.T, store *model.Store, keyID uint) *model.APIKey {
	t.Helper()
	updated, err := store.GetAPIKeyByID(ctx(), keyID)
	if err != nil {
		t.Fatalf("reload api key %d: %v", keyID, err)
	}
	return updated
}

// TestInternalKeyIdentity_ProxyIngress 覆盖 OpenAI 入口的模型列表/对话、内部密钥优先于 header、
// 停用与过期仍 401，以及无内部身份时 header 路径不变。
func TestInternalKeyIdentity_ProxyIngress(t *testing.T) {
	t.Parallel()

	var internalKey *model.APIKey
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody), injectInternalKey(&internalKey))
	mine := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	other := mustCreateProviderModel(t, e.store, newProviderModel("mock-b", e.upstream.URL))

	key, _ := mustCreateKey(t, e.store, e.user.ID, 0, primary(mine.ID, 0))
	_, otherToken := mustCreateKey(t, e.store, e.user.ID, 0, primary(other.ID, 0))

	t.Run("无鉴权头按内部密钥放行", func(t *testing.T) {
		internalKey = key
		ids := internalModelsIDs(t, e)
		if !ids["mock-a"] || ids["mock-b"] {
			t.Fatalf("模型列表 = %v, want 仅内部密钥绑定的 mock-a", ids)
		}

		resp := e.postChat(t, "", reqWithModel("mock-a"), nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		if e.rec.Calls() == 0 {
			t.Fatal("内部密钥请求应到达上游")
		}
		log := latestUsageLog(t, openReadDB(t, e.dsn))
		if log.APIKeyID != key.ID || log.UserID != key.UserID {
			t.Fatalf("用量归属 = {key:%d user:%d}, want {%d %d}", log.APIKeyID, log.UserID, key.ID, key.UserID)
		}
	})

	t.Run("内部密钥优先于 Authorization 头", func(t *testing.T) {
		internalKey = key
		req, err := http.NewRequest(http.MethodGet, e.server.URL+"/v1/models", nil)
		if err != nil {
			t.Fatalf("build models request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+otherToken)
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatalf("do models request: %v", err)
		}
		assertStatus(t, resp, http.StatusOK)
		var payload struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(readBody(t, resp)), &payload); err != nil {
			t.Fatalf("decode models payload: %v", err)
		}
		ids := map[string]bool{}
		for _, entry := range payload.Data {
			id, _ := entry["id"].(string)
			ids[id] = true
		}
		if !ids["mock-a"] || ids["mock-b"] {
			t.Fatalf("模型列表 = %v, want 按内部密钥而非 header 密钥", ids)
		}
	})

	t.Run("停用的内部密钥 401", func(t *testing.T) {
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable key: %v", err)
		}
		internalKey = refreshKey(t, e.store, key.ID)
		resp := e.getModels(t, "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "invalid API key") {
			t.Fatalf("停用内部密钥应得 invalid API key 401, status=%d body=%s", resp.StatusCode, body)
		}
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{"enabled": true}); err != nil {
			t.Fatalf("re-enable key: %v", err)
		}
		internalKey = refreshKey(t, e.store, key.ID)
	})

	t.Run("过期的内部密钥 401 且记录首次观测", func(t *testing.T) {
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
			"expires_at": time.Now().Add(-time.Minute).UTC(),
		}); err != nil {
			t.Fatalf("set expires_at: %v", err)
		}
		internalKey = refreshKey(t, e.store, key.ID)
		resp := e.getModels(t, "")
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "invalid API key") {
			t.Fatalf("过期内部密钥应得 invalid API key 401, status=%d body=%s", resp.StatusCode, body)
		}
		stored, err := e.store.GetAPIKeyByID(ctx(), key.ID)
		if err != nil || stored.ExpiredAt == nil {
			t.Fatalf("expired_at not recorded: key=%+v err=%v", stored, err)
		}
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{"expires_at": nil}); err != nil {
			t.Fatalf("clear expires_at: %v", err)
		}
		internalKey = refreshKey(t, e.store, key.ID)
	})

	t.Run("无内部身份时 header 路径不变", func(t *testing.T) {
		internalKey = nil
		resp := e.getModels(t, "")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("无凭据 status = %d, want 401", resp.StatusCode)
		}
		if body := readBody(t, resp); !strings.Contains(body, "missing API key") {
			t.Fatalf("无凭据文案应为 missing API key: %s", body)
		}
		ids := func() map[string]bool {
			resp := e.getModels(t, otherToken)
			assertStatus(t, resp, http.StatusOK)
			var payload struct {
				Data []map[string]any `json:"data"`
			}
			if err := json.Unmarshal([]byte(readBody(t, resp)), &payload); err != nil {
				t.Fatalf("decode models payload: %v", err)
			}
			out := map[string]bool{}
			for _, entry := range payload.Data {
				id, _ := entry["id"].(string)
				out[id] = true
			}
			return out
		}()
		if !ids["mock-b"] || ids["mock-a"] {
			t.Fatalf("模型列表 = %v, want 仅 header 密钥绑定的 mock-b", ids)
		}
	})
}

// TestInternalKeyIdentity_AnthropicIngress 覆盖 /v1/messages 不带 x-api-key 时按内部密钥放行，
// 停用/过期内部密钥仍按 Anthropic 错误体返回 401。
func TestInternalKeyIdentity_AnthropicIngress(t *testing.T) {
	t.Parallel()

	var internalKey *model.APIKey
	e := newEnv(t, respondConstantJSON(http.StatusOK, okAnthropicMessage), injectInternalKey(&internalKey))
	m := mustCreateProviderModel(t, e.store, newAnthropicProviderModel("mock-claude", e.upstream.URL))
	key, _ := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
	internalKey = key

	resp := e.postMessages(t, anthropicReq("mock-claude", 64), nil)
	assertStatus(t, resp, http.StatusOK)
	if got := readBody(t, resp); got != okAnthropicMessage {
		t.Fatalf("passthrough response = %q, want %q", got, okAnthropicMessage)
	}

	if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable key: %v", err)
	}
	internalKey = refreshKey(t, e.store, key.ID)
	resp = e.postMessages(t, anthropicReq("mock-claude", 64), nil)
	if msg := assertAnthropicError(t, resp, http.StatusUnauthorized, "authentication_error"); msg != "invalid API key" {
		t.Fatalf("停用内部密钥文案 = %q, want invalid API key", msg)
	}

	if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
		"enabled": true, "expires_at": time.Now().Add(-time.Minute).UTC(),
	}); err != nil {
		t.Fatalf("expire key: %v", err)
	}
	internalKey = refreshKey(t, e.store, key.ID)
	resp = e.postMessages(t, anthropicReq("mock-claude", 64), nil)
	if msg := assertAnthropicError(t, resp, http.StatusUnauthorized, "authentication_error"); msg != "invalid API key" {
		t.Fatalf("过期内部密钥文案 = %q, want invalid API key", msg)
	}
}
