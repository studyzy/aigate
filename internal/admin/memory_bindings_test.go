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

package admin_test

// 黑盒测试：Memory 身份绑定管理面 4 条路由（/admin/memory/bindings*）。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tencentcloud/aigate/internal/admin"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/model"
)

// memoryBindingItem 是绑定响应项的测试侧结构。
type memoryBindingItem struct {
	ID           uint   `json:"id"`
	APIKeyID     uint   `json:"api_key_id"`
	MemoryUserID string `json:"memory_user_id"`
	TeamID       string `json:"team_id"`
	AgentID      string `json:"agent_id"`
	TaskID       string `json:"task_id"`
	Enabled      bool   `json:"enabled"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

type memoryBindingList struct {
	Items []memoryBindingItem `json:"items"`
}

// newMemoryBindingServer 装配带可选刷新回调的管理面服务并预置管理员。
func newMemoryBindingServer(t *testing.T, onBindingChanged func()) (*httptest.Server, *model.Store, string) {
	t.Helper()
	store := newTestStore(t)
	mux := http.NewServeMux()
	admin.Register(mux, store, billing.NewStoreSource(store), nil, nil, nil, nil, nil, nil,
		admin.WithMemoryBindingChanged(onBindingChanged))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, token := seedAdmin(t, store)
	return srv, store, token
}

// seedMemoryKey 为指定用户新建一把启用的数据面密钥，供绑定路由使用。
func seedMemoryKey(t *testing.T, store *model.Store, ownerName string) *model.APIKey {
	t.Helper()
	ownerID, _ := seedUser(t, store, ownerName, model.RoleUser, true)
	_, hash, prefix, err := model.GenerateToken(model.TokenPrefixKey)
	if err != nil {
		t.Fatalf("generate api key token: %v", err)
	}
	key := &model.APIKey{Name: ownerName + "-key", UserID: ownerID, ProxyTokenHash: hash, ProxyTokenPrefix: prefix}
	if err := store.CreateAPIKeyWithServiceModels(context.Background(), key, nil); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	return key
}

// memoryBindingBody 构造一份合法的绑定请求体。
func memoryBindingBody(apiKeyID uint) map[string]any {
	return map[string]any{
		"api_key_id":     apiKeyID,
		"memory_user_id": "mem-user-1",
		"team_id":        "team-1",
		"agent_id":       "agent-1",
	}
}

// TestMemoryBindingAdminAuth 断言 4 条路由要求管理员鉴权：未认证 401，普通用户 403。
func TestMemoryBindingAdminAuth(t *testing.T) {
	t.Parallel()

	srv, store, _ := newMemoryBindingServer(t, nil)
	_, userToken := seedUser(t, store, "alice", model.RoleUser, true)

	routes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/admin/memory/bindings"},
		{http.MethodPost, "/admin/memory/bindings"},
		{http.MethodPut, "/admin/memory/bindings/1"},
		{http.MethodDelete, "/admin/memory/bindings/1"},
	}
	for _, rt := range routes {
		status, body := doRequest(t, srv, rt.method, rt.path, "", nil)
		if status != http.StatusUnauthorized {
			t.Errorf("%s %s 无认证 want 401, got %d, body: %s", rt.method, rt.path, status, body)
		}
		status, body = doRequest(t, srv, rt.method, rt.path, userToken, nil)
		if status != http.StatusForbidden {
			t.Errorf("%s %s 普通用户 want 403, got %d, body: %s", rt.method, rt.path, status, body)
		}
	}
}

// TestMemoryBindingCRUDAndCallback 覆盖创建、列表、局部更新、删除的完整流程，
// 列表响应不含凭据字段，且每次写成功触发一次回调。
func TestMemoryBindingCRUDAndCallback(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	srv, store, token := newMemoryBindingServer(t, func() { calls.Add(1) })
	key := seedMemoryKey(t, store, "owner-crud")

	status, body := doRequest(t, srv, http.MethodPost, "/admin/memory/bindings", token, map[string]any{
		"api_key_id":     key.ID,
		"memory_user_id": "mem-user-1",
		"team_id":        "team-1",
		"agent_id":       "agent-1",
		"task_id":        "task-1",
	})
	assertStatus(t, status, http.StatusCreated, body)
	created := mustDecode[memoryBindingItem](t, body)
	if created.ID == 0 || created.APIKeyID != key.ID || created.MemoryUserID != "mem-user-1" ||
		created.TeamID != "team-1" || created.AgentID != "agent-1" || created.TaskID != "task-1" ||
		!created.Enabled || created.CreatedAt == "" || created.UpdatedAt == "" {
		t.Fatalf("unexpected created binding: %s", body)
	}
	if calls.Load() != 1 {
		t.Fatalf("callback after create = %d, want 1", calls.Load())
	}

	// 列表按 id 升序；每项仅包含绑定字段，不含任何凭据字段。
	status, body = doRequest(t, srv, http.MethodGet, "/admin/memory/bindings", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	list := mustDecode[memoryBindingList](t, body)
	if len(list.Items) != 1 || list.Items[0].ID != created.ID {
		t.Fatalf("list = %s, want 1 item id %d", body, created.ID)
	}
	var raw struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode raw list: %v, body: %s", err, body)
	}
	wantKeys := map[string]bool{
		"id": true, "api_key_id": true, "memory_user_id": true, "team_id": true,
		"agent_id": true, "task_id": true, "enabled": true, "created_at": true, "updated_at": true,
	}
	if len(raw.Items) != 1 {
		t.Fatalf("raw items = %d, want 1", len(raw.Items))
	}
	for k := range raw.Items[0] {
		if !wantKeys[k] {
			t.Errorf("绑定响应多出字段 %q（不得包含凭据类字段）", k)
		}
	}
	for k := range wantKeys {
		if _, ok := raw.Items[0][k]; !ok {
			t.Errorf("绑定响应缺少字段 %q", k)
		}
	}

	// 局部更新：只传 enabled 与 task_id（空串清空），其余字段保持不变。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/memory/bindings/"+itoa(created.ID), token,
		map[string]any{"enabled": false, "task_id": ""})
	assertStatus(t, status, http.StatusOK, body)
	updated := mustDecode[memoryBindingItem](t, body)
	if updated.Enabled || updated.TaskID != "" || updated.MemoryUserID != "mem-user-1" ||
		updated.TeamID != "team-1" || updated.AgentID != "agent-1" || updated.APIKeyID != key.ID {
		t.Fatalf("updated binding = %s", body)
	}
	if calls.Load() != 2 {
		t.Fatalf("callback after update = %d, want 2", calls.Load())
	}

	// 删除为软删并触发回调。
	status, body = doRequest(t, srv, http.MethodDelete, "/admin/memory/bindings/"+itoa(created.ID), token, nil)
	assertStatus(t, status, http.StatusOK, body)
	if ok := mustDecode[map[string]bool](t, body); !ok["ok"] {
		t.Fatalf("delete body = %s, want {\"ok\":true}", body)
	}
	if calls.Load() != 3 {
		t.Fatalf("callback after delete = %d, want 3", calls.Load())
	}
	status, body = doRequest(t, srv, http.MethodGet, "/admin/memory/bindings", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	if list := mustDecode[memoryBindingList](t, body); len(list.Items) != 0 {
		t.Fatalf("delete 后列表 = %s, want empty", body)
	}
	if _, err := store.GetMemoryBinding(context.Background(), created.ID); err == nil {
		t.Fatal("删除后绑定仍可读")
	}
}

// TestMemoryBindingValidation 覆盖创建/更新的字段校验与冲突（400/409）。
func TestMemoryBindingValidation(t *testing.T) {
	t.Parallel()

	srv, store, token := newMemoryBindingServer(t, nil)
	key := seedMemoryKey(t, store, "owner-validation")
	deletedKey := seedMemoryKey(t, store, "owner-deleted")
	if err := store.DeleteAPIKey(context.Background(), deletedKey.ID); err != nil {
		t.Fatalf("DeleteAPIKey: %v", err)
	}

	tooLong := strings.Repeat("a", 129)
	invalid := []struct {
		name string
		body map[string]any
	}{
		{"missing api_key_id", map[string]any{
			"memory_user_id": "u", "team_id": "t", "agent_id": "a",
		}},
		{"nonexistent api_key_id", map[string]any{
			"api_key_id": 999999, "memory_user_id": "u", "team_id": "t", "agent_id": "a",
		}},
		{"soft-deleted api_key_id", map[string]any{
			"api_key_id": deletedKey.ID, "memory_user_id": "u", "team_id": "t", "agent_id": "a",
		}},
		{"empty memory_user_id", map[string]any{
			"api_key_id": key.ID, "memory_user_id": "  ", "team_id": "t", "agent_id": "a",
		}},
		{"empty team_id", map[string]any{
			"api_key_id": key.ID, "memory_user_id": "u", "team_id": "", "agent_id": "a",
		}},
		{"empty agent_id", map[string]any{
			"api_key_id": key.ID, "memory_user_id": "u", "team_id": "t", "agent_id": "",
		}},
		{"pipe in memory_user_id", map[string]any{
			"api_key_id": key.ID, "memory_user_id": "u|1", "team_id": "t", "agent_id": "a",
		}},
		{"pipe in team_id", map[string]any{
			"api_key_id": key.ID, "memory_user_id": "u", "team_id": "t|1", "agent_id": "a",
		}},
		{"pipe in agent_id", map[string]any{
			"api_key_id": key.ID, "memory_user_id": "u", "team_id": "t", "agent_id": "a|1",
		}},
		{"pipe in task_id", map[string]any{
			"api_key_id": key.ID, "memory_user_id": "u", "team_id": "t", "agent_id": "a", "task_id": "x|1",
		}},
		{"whitespace inside team_id", map[string]any{
			"api_key_id": key.ID, "memory_user_id": "u", "team_id": "team 1", "agent_id": "a",
		}},
		{"too long team_id", map[string]any{
			"api_key_id": key.ID, "memory_user_id": "u", "team_id": tooLong, "agent_id": "a",
		}},
		{"too long task_id", map[string]any{
			"api_key_id": key.ID, "memory_user_id": "u", "team_id": "t", "agent_id": "a", "task_id": tooLong,
		}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPost, "/admin/memory/bindings", token, tc.body)
			assertStatus(t, status, http.StatusBadRequest, body)
			if decodeError(t, body).Error.Message == "" {
				t.Fatalf("错误响应缺少英文错误文案: %s", body)
			}
		})
	}

	// 首尾空白 trim 后落库；128 字节边界可通过；enabled 缺省 true。
	status, body := doRequest(t, srv, http.MethodPost, "/admin/memory/bindings", token, map[string]any{
		"api_key_id":     key.ID,
		"memory_user_id": "  mem-user  ",
		"team_id":        strings.Repeat("t", 128),
		"agent_id":       "agent-1",
	})
	assertStatus(t, status, http.StatusCreated, body)
	created := mustDecode[memoryBindingItem](t, body)
	if created.MemoryUserID != "mem-user" || len(created.TeamID) != 128 || !created.Enabled {
		t.Fatalf("created trimmed binding = %s", body)
	}

	// 同一 api_key_id 重复创建 -> 409。
	status, body = doRequest(t, srv, http.MethodPost, "/admin/memory/bindings", token, memoryBindingBody(key.ID))
	assertStatus(t, status, http.StatusConflict, body)

	// 更新为不存在的 api_key_id -> 400；更新与其他绑定冲突 -> 409。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/memory/bindings/"+itoa(created.ID), token,
		map[string]any{"api_key_id": 999999})
	assertStatus(t, status, http.StatusBadRequest, body)
	status, body = doRequest(t, srv, http.MethodPut, "/admin/memory/bindings/"+itoa(created.ID), token,
		map[string]any{"team_id": "bad team"})
	assertStatus(t, status, http.StatusBadRequest, body)

	key2 := seedMemoryKey(t, store, "owner-conflict")
	status, body = doRequest(t, srv, http.MethodPost, "/admin/memory/bindings", token, memoryBindingBody(key2.ID))
	assertStatus(t, status, http.StatusCreated, body)
	second := mustDecode[memoryBindingItem](t, body)
	status, body = doRequest(t, srv, http.MethodPut, "/admin/memory/bindings/"+itoa(second.ID), token,
		map[string]any{"api_key_id": key.ID})
	assertStatus(t, status, http.StatusConflict, body)

	// 非法 id -> 400；不存在 -> 404。
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		var reqBody any
		if method == http.MethodPut {
			reqBody = map[string]any{"enabled": true}
		}
		status, body = doRequest(t, srv, method, "/admin/memory/bindings/abc", token, reqBody)
		assertStatus(t, status, http.StatusBadRequest, body)
		status, body = doRequest(t, srv, method, "/admin/memory/bindings/999999", token, reqBody)
		assertStatus(t, status, http.StatusNotFound, body)
	}
}

// TestMemoryBindingCallbackNotCalledOnFailure 断言校验失败与冲突不会触发刷新回调。
func TestMemoryBindingCallbackNotCalledOnFailure(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	srv, store, token := newMemoryBindingServer(t, func() { calls.Add(1) })
	key := seedMemoryKey(t, store, fmt.Sprintf("owner-%d", 1))

	status, body := doRequest(t, srv, http.MethodPost, "/admin/memory/bindings", token, map[string]any{
		"api_key_id": key.ID, "memory_user_id": "", "team_id": "t", "agent_id": "a",
	})
	assertStatus(t, status, http.StatusBadRequest, body)

	status, body = doRequest(t, srv, http.MethodPost, "/admin/memory/bindings", token, memoryBindingBody(key.ID))
	assertStatus(t, status, http.StatusCreated, body)
	status, body = doRequest(t, srv, http.MethodPost, "/admin/memory/bindings", token, memoryBindingBody(key.ID))
	assertStatus(t, status, http.StatusConflict, body)

	if calls.Load() != 1 {
		t.Fatalf("callback 次数 = %d, want 1（仅成功创建）", calls.Load())
	}
}
