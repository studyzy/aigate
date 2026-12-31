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

package userapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// failGrantInserts 用 SQLite 触发器只让授权行的 INSERT 失败：范围校验仍可正常读数，
// 从而模拟「密钥行/绑定已提交后，授权写入失败」的真实半更新场景。
func failGrantInserts(t *testing.T, store *model.Store) {
	t.Helper()
	if err := store.UnscopedDB().Exec(
		`CREATE TRIGGER fail_mcp_grant_insert BEFORE INSERT ON api_key_mcp_servers
		 BEGIN SELECT RAISE(ABORT, 'forced grant failure'); END;`,
	).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}
}

// 自建密钥的密钥行、绑定与 MCP 授权必须同事务：授权写入失败不留孤儿密钥。
func TestCreateUserKeyRollsBackOnGrantFailure(t *testing.T) {
	t.Parallel()

	f := newKeyMCPScopeFixture(t)
	failGrantInserts(t, f.store)

	status, body := doRequest(t, f.srv, http.MethodPost, "/api/user/keys", f.userToken,
		userKeyBody(f, []map[string]any{
			{"server_id": f.alpha.ID, "allowed_tools": []string{"read"}},
		}))
	if status < 400 {
		t.Fatalf("create with failing grant insert = %d, want error: %s", status, body)
	}
	status, body = doRequest(t, f.srv, http.MethodGet, "/api/user/keys", f.userToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if got := mustDecode[userKeyListResp](t, body).Keys; len(got) != 1 || got[0].ID != f.keyID {
		t.Fatalf("keys after failed create = %+v, want only the seeded key", got)
	}
}

// 更新密钥的绑定替换、授权替换与标量更新必须同事务：后半失败不能留下半更新。
func TestUpdateUserKeyRollsBackOnGrantFailure(t *testing.T) {
	t.Parallel()

	f := newKeyMCPScopeFixture(t)
	m2 := seedServiceModelViaAPI(t, f.srv, f.adminToken, "uk-mcp-m2")
	failGrantInserts(t, f.store)

	path := "/api/user/keys/" + itoa(f.keyID)
	status, body := doRequest(t, f.srv, http.MethodPut, path, f.userToken, map[string]any{
		"name":     "renamed",
		"bindings": []map[string]any{{"service_model_id": m2}},
		"mcp_servers": []map[string]any{
			{"server_id": f.alpha.ID, "allowed_tools": []string{"read"}},
		},
	})
	if status < 400 {
		t.Fatalf("update with failing grant insert = %d, want error: %s", status, body)
	}

	status, body = doRequest(t, f.srv, http.MethodGet, path, f.userToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[userKeyResp](t, body)
	if got.Name == "renamed" {
		t.Fatal("scalar fields were committed despite the failed grant replace")
	}
	if len(got.Bindings) != 1 || got.Bindings[0].ServiceModelID != f.modelID {
		t.Fatalf("bindings after failed update = %+v, want original model %d", got.Bindings, f.modelID)
	}
	mcp := mustDecode[userKeyMCPResp](t, body)
	assertUserKeyMCPGrants(t, mcp.MCPServers, wantAlphaGrant(f))
	rows, err := f.store.ListKeyMCPServers(context.Background(), f.keyID)
	if err != nil {
		t.Fatalf("ListKeyMCPServers: %v", err)
	}
	if len(rows) != 1 || rows[0].MCPServerID != f.alpha.ID {
		t.Fatalf("grant rows after failed update = %+v, want the original grant", rows)
	}
	var n int64
	if err := f.store.UnscopedDB().Model(&model.APIKeyMCPServer{}).Count(&n).Error; err != nil {
		t.Fatalf("count grants: %v", err)
	}
	if n != 1 {
		t.Fatalf("grant rows = %d, want 1", n)
	}
}
