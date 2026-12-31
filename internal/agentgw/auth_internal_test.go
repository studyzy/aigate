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

// 下游 sk- 鉴权的进程内密钥身份白盒测试：直接调用未导出的 authorize。
package agentgw

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/auth"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/model"
)

// mustCreateAuthTestKey 入库一把属主为 ID 7 的密钥并返回实体。
func mustCreateAuthTestKey(t *testing.T, store *model.Store, name, token string, expiresAt *time.Time) *model.APIKey {
	t.Helper()
	if _, err := store.GetUserByID(context.Background(), 7); err != nil {
		if !model.IsNotFound(err) {
			t.Fatalf("GetUserByID(7): %v", err)
		}
		u := &model.User{ID: 7, Username: "owner"}
		if err := store.CreateUser(context.Background(), u); err != nil {
			t.Fatalf("CreateUser(7): %v", err)
		}
	}
	key := &model.APIKey{
		Name: name, UserID: 7, GroupID: 3,
		ProxyTokenHash: model.HashToken(token), ProxyTokenPrefix: token[:min(6, len(token))],
		Enabled: true, ExpiresAt: expiresAt,
	}
	if err := store.CreateAPIKeyWithServiceModels(context.Background(), key, nil); err != nil {
		t.Fatalf("CreateAPIKey(%q): %v", name, err)
	}
	return key
}

// reloadAuthTestKey 从库中重读密钥，供改停用/改过期后交给内部身份使用。
func reloadAuthTestKey(t *testing.T, store *model.Store, keyID uint) *model.APIKey {
	t.Helper()
	key, err := store.GetAPIKeyByID(context.Background(), keyID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID(%d): %v", keyID, err)
	}
	return key
}

// authTestReqWithKey 构造带进程内密钥身份的请求；key 为 nil 时仍写入身份（用于验证 nil 视为无效）。
func authTestReqWithKey(key *model.APIKey, headers map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/a2a/weather", nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r.WithContext(auth.WithInternalIdentity(r.Context(), nil, key))
}

// assertAuthorizeError 断言统一错误体与状态码，返回错误消息。
func assertAuthorizeError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) string {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d (body=%s)", rec.Code, wantStatus, rec.Body.String())
	}
	var body httpx.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v (body=%s)", err, rec.Body.String())
	}
	if body.Error.Code != wantStatus {
		t.Fatalf("error.code = %d, want %d (body=%s)", body.Error.Code, wantStatus, rec.Body.String())
	}
	return body.Error.Message
}

// TestAuthorizeInternalKey 覆盖内部 APIKey 在无凭据头时通过鉴权，保留启用/过期/Agent 授权校验。
func TestAuthorizeInternalKey(t *testing.T) {
	store := newRefreshTestStore(t)
	ctx := context.Background()
	agent := mustCreateRefreshTestAgent(t, store, "weather")
	disabledAgent := mustCreateRefreshTestAgent(t, store, "disabled")
	if _, err := store.UpdateAgent(ctx, disabledAgent.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable agent: %v", err)
	}
	g := NewGateway(store)
	if err := g.ReloadRegistry(ctx); err != nil {
		t.Fatalf("ReloadRegistry: %v", err)
	}

	valid := mustCreateAuthTestKey(t, store, "internal", "sk-internal", nil)
	if err := store.ReplaceKeyAgents(ctx, valid.ID, []model.APIKeyAgent{{AgentID: agent.ID}}); err != nil {
		t.Fatalf("ReplaceKeyAgents: %v", err)
	}
	ungranted := mustCreateAuthTestKey(t, store, "ungranted", "sk-ungranted", nil)
	disabled := mustCreateAuthTestKey(t, store, "disabled", "sk-disabled", nil)
	if err := store.ReplaceKeyAgents(ctx, disabled.ID, []model.APIKeyAgent{{AgentID: agent.ID}}); err != nil {
		t.Fatalf("ReplaceKeyAgents(disabled): %v", err)
	}
	if _, err := store.UpdateAPIKey(ctx, disabled.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable key: %v", err)
	}
	disabled = reloadAuthTestKey(t, store, disabled.ID)
	expiredAt := time.Now().Add(-time.Hour).UTC()
	expired := mustCreateAuthTestKey(t, store, "expired", "sk-expired", &expiredAt)
	if err := store.ReplaceKeyAgents(ctx, expired.ID, []model.APIKeyAgent{{AgentID: agent.ID}}); err != nil {
		t.Fatalf("ReplaceKeyAgents(expired): %v", err)
	}

	t.Run("无凭据头按内部密钥放行", func(t *testing.T) {
		rec := httptest.NewRecorder()
		gotAgent, gotKey, ok := g.authorize(rec, authTestReqWithKey(valid, nil), "weather", false)
		if !ok || gotAgent == nil || gotAgent.ID != agent.ID || gotKey == nil || gotKey.ID != valid.ID {
			t.Fatalf("内部密钥应准入: ok=%v agent=%+v key=%+v body=%s", ok, gotAgent, gotKey, rec.Body.String())
		}
		if rec.Code != http.StatusOK {
			t.Errorf("准入不应写出响应，实得 status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("内部密钥优先于无效凭据头", func(t *testing.T) {
		rec := httptest.NewRecorder()
		gotAgent, gotKey, ok := g.authorize(rec,
			authTestReqWithKey(valid, map[string]string{"x-api-key": "sk-unknown"}), "weather", false)
		if !ok || gotAgent == nil || gotKey == nil || gotKey.ID != valid.ID {
			t.Fatalf("内部密钥应优先: ok=%v body=%s", ok, rec.Body.String())
		}
	})

	t.Run("未授权 Agent 仍 403", func(t *testing.T) {
		rec := httptest.NewRecorder()
		gotAgent, gotKey, ok := g.authorize(rec, authTestReqWithKey(ungranted, nil), "weather", false)
		if ok || gotAgent != nil || gotKey != nil {
			t.Fatalf("未授权 Agent 不应准入: ok=%v agent=%+v key=%+v", ok, gotAgent, gotKey)
		}
		if msg := assertAuthorizeError(t, rec, http.StatusForbidden); msg != msgAgentForbidden {
			t.Fatalf("错误文案 = %q, want %q", msg, msgAgentForbidden)
		}
	})

	t.Run("停用的内部密钥仍 401", func(t *testing.T) {
		rec := httptest.NewRecorder()
		gotAgent, gotKey, ok := g.authorize(rec, authTestReqWithKey(disabled, nil), "weather", false)
		if ok || gotAgent != nil || gotKey != nil {
			t.Fatalf("停用内部密钥不应准入: ok=%v agent=%+v key=%+v", ok, gotAgent, gotKey)
		}
		if msg := assertAuthorizeError(t, rec, http.StatusUnauthorized); msg != msgInvalidAPIKey {
			t.Fatalf("错误文案 = %q, want %q", msg, msgInvalidAPIKey)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
			t.Errorf("401 应带 WWW-Authenticate: Bearer, got %q", got)
		}
	})

	t.Run("过期的内部密钥仍 401 且记录首次观测", func(t *testing.T) {
		rec := httptest.NewRecorder()
		gotAgent, gotKey, ok := g.authorize(rec, authTestReqWithKey(expired, nil), "weather", false)
		if ok || gotAgent != nil || gotKey != nil {
			t.Fatalf("过期内部密钥不应准入: ok=%v agent=%+v key=%+v", ok, gotAgent, gotKey)
		}
		if msg := assertAuthorizeError(t, rec, http.StatusUnauthorized); msg != msgInvalidAPIKey {
			t.Fatalf("错误文案 = %q, want %q", msg, msgInvalidAPIKey)
		}
		stored, err := store.GetAPIKeyByID(ctx, expired.ID)
		if err != nil {
			t.Fatalf("GetAPIKeyByID: %v", err)
		}
		if stored.ExpiredAt == nil {
			t.Error("过期内部密钥应记录 ExpiredAt 首次观测时间")
		}
	})

	t.Run("停用 Agent 仍 404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		gotAgent, gotKey, ok := g.authorize(rec, authTestReqWithKey(valid, nil), "disabled", false)
		if ok || gotAgent != nil || gotKey != nil {
			t.Fatalf("停用 Agent 不应准入: ok=%v agent=%+v key=%+v", ok, gotAgent, gotKey)
		}
		if msg := assertAuthorizeError(t, rec, http.StatusNotFound); msg != msgAgentNotFound {
			t.Fatalf("错误文案 = %q, want %q", msg, msgAgentNotFound)
		}
	})

	t.Run("内部身份但密钥为 nil 视为无效", func(t *testing.T) {
		rec := httptest.NewRecorder()
		gotAgent, gotKey, ok := g.authorize(rec,
			authTestReqWithKey(nil, map[string]string{"x-api-key": "sk-internal"}), "weather", false)
		if ok || gotAgent != nil || gotKey != nil {
			t.Fatalf("nil 内部密钥不应准入: ok=%v agent=%+v key=%+v", ok, gotAgent, gotKey)
		}
		if msg := assertAuthorizeError(t, rec, http.StatusUnauthorized); msg != msgInvalidAPIKey {
			t.Fatalf("错误文案 = %q, want %q", msg, msgInvalidAPIKey)
		}
	})

	// 外部 header 路径不变：无内部身份时仍按 x-api-key 鉴权，无凭据得 missing。
	t.Run("无内部身份时 header 路径不变", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/a2a/weather", nil)
		req.Header.Set("x-api-key", "sk-unknown")
		rec := httptest.NewRecorder()
		_, _, ok := g.authorize(rec, req, "weather", false)
		if ok {
			t.Fatal("未知 header 密钥不应准入")
		}
		if msg := assertAuthorizeError(t, rec, http.StatusUnauthorized); msg != msgInvalidAPIKey {
			t.Fatalf("错误文案 = %q, want %q", msg, msgInvalidAPIKey)
		}
		bare := httptest.NewRequest(http.MethodPost, "/a2a/weather", nil)
		rec = httptest.NewRecorder()
		_, _, ok = g.authorize(rec, bare, "weather", false)
		if ok {
			t.Fatal("无凭据不应准入")
		}
		if msg := assertAuthorizeError(t, rec, http.StatusUnauthorized); msg != msgMissingAPIKey {
			t.Fatalf("错误文案 = %q, want %q", msg, msgMissingAPIKey)
		}
	})
}
