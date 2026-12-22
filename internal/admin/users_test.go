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

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"aigate/internal/model"
)

// TestCreateUser_RolesAndToken 覆盖创建返回一次性明文（gk- 前缀）、角色默认与显式取值、非法角色 400。
func TestCreateUser_RolesAndToken(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)

	t.Run("default role is user and token is one-time", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "alice",
		})
		assertStatus(t, status, http.StatusCreated, body)
		got := mustDecode[userResp](t, body)
		if got.ID == 0 {
			t.Fatalf("create response missing id, body: %s", body)
		}
		if got.Role != model.RoleUser {
			t.Errorf("default role want %q, got %q", model.RoleUser, got.Role)
		}
		if !got.Enabled {
			t.Error("enabled default want true")
		}
		if !strings.HasPrefix(got.Token, model.TokenPrefixAccess) {
			t.Errorf("token should start with %q, got %q", model.TokenPrefixAccess, got.Token)
		}
		if got.APITokenPrefix == "" {
			t.Error("create response missing api_token_prefix")
		}
	})

	t.Run("explicit admin creation", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "carol",
			"role":     model.RoleAdmin,
		})
		assertStatus(t, status, http.StatusCreated, body)
		if got := mustDecode[userResp](t, body); got.Role != model.RoleAdmin {
			t.Errorf("role want %q, got %q", model.RoleAdmin, got.Role)
		}
	})

	t.Run("explicitly disabled", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "dave",
			"role":     model.RoleUser,
			"enabled":  false,
		})
		assertStatus(t, status, http.StatusCreated, body)
		if got := mustDecode[userResp](t, body); got.Enabled {
			t.Error("enabled want false")
		}
	})

	t.Run("invalid role 400", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "eve",
			"role":     "root",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
	})
}

// TestListUsers_NoTokenHash 覆盖列表包装体且响应不含 token 哈希。
func TestListUsers_NoTokenHash(t *testing.T) {
	srv, store, adminToken := newAdminServer(t)
	seedUser(t, store, "alice", model.RoleUser, true)

	status, body := doRequest(t, srv, http.MethodGet, "/admin/users", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if bytes.Contains(body, []byte("api_token_hash")) {
		t.Errorf("user list should not contain api_token_hash field, body: %s", body)
	}
	list := mustDecode[userListResp](t, body)
	if len(list.Users) != 2 {
		t.Fatalf("user list want 2 entries (including admin), got %d", len(list.Users))
	}
}

// TestUpdateUser_PartialAndRoleValidation 覆盖局部更新与角色校验。
func TestUpdateUser_PartialAndRoleValidation(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
		"username": "alice",
		"role":     model.RoleUser,
	})
	assertStatus(t, status, http.StatusCreated, body)
	id := mustDecode[userResp](t, body).ID

	t.Run("rename and promote", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(id), adminToken, map[string]any{
			"username": "alice-renamed",
			"role":     model.RoleAdmin,
		})
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[userResp](t, body)
		if got.Username != "alice-renamed" || got.Role != model.RoleAdmin {
			t.Errorf("update result mismatch: %+v", got)
		}
	})

	t.Run("invalid role 400", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(id), adminToken, map[string]any{
			"role": "root",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
	})

	t.Run("zero value enabled=false can be written", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(id), adminToken, map[string]any{
			"enabled": false,
		})
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[userResp](t, body); got.Enabled {
			t.Error("enabled want false")
		}
	})

	t.Run("unknown id 404", func(t *testing.T) {
		status, body := doRequest(
			t,
			srv,
			http.MethodPut,
			"/admin/users/999999",
			adminToken,
			map[string]any{"username": "nope"},
		)
		assertStatus(t, status, http.StatusNotFound, body)
	})
}

// TestRotateUser_InvalidatesOldToken 覆盖 rotate 换取新 token 且旧 token 立即失效。
func TestRotateUser_InvalidatesOldToken(t *testing.T) {
	srv, store, adminToken := newAdminServer(t)
	targetID, oldToken := seedUser(t, store, "alice", model.RoleUser, true)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/users/"+itoa(targetID)+"/rotate", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	rotated := mustDecode[userResp](t, body)

	if !strings.HasPrefix(rotated.Token, model.TokenPrefixAccess) {
		t.Fatalf("rotated token should start with %q, got %q", model.TokenPrefixAccess, rotated.Token)
	}
	if rotated.Token == oldToken {
		t.Fatal("plaintext after rotate should differ from old plaintext")
	}

	if _, err := store.GetUserByTokenHash(context.Background(), model.HashToken(oldToken)); !model.IsNotFound(err) {
		t.Errorf("old token should be invalidated (want not found), got err=%v", err)
	}
	u, err := store.GetUserByTokenHash(context.Background(), model.HashToken(rotated.Token))
	if err != nil {
		t.Fatalf("new token should resolve, got err=%v", err)
	}
	if u.ID != targetID {
		t.Errorf("new token should resolve to user %d, got %d", targetID, u.ID)
	}
}

// TestDeleteUser_CascadesKeys 覆盖删除用户级联清理其名下密钥，并返回 404 于重复删除。
func TestDeleteUser_CascadesKeys(t *testing.T) {
	srv, store, adminToken := newAdminServer(t)
	ownerID, _ := seedUser(t, store, "victim", model.RoleUser, true)
	upstreamID := createModel(t, srv, adminToken, "gpt-cascade-user", model.ModelTypeOpenAI)
	svc := createServiceModel(t, srv, adminToken, "Downstream-User", upstreamID)
	created := createKey(t, srv, adminToken, ownerID, []map[string]any{
		{"service_model_id": svc.ID},
	})

	status, body := doRequest(t, srv, http.MethodDelete, "/admin/users/"+itoa(ownerID), adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if !mustDecode[okResp](t, body).OK {
		t.Errorf("delete response want ok=true, body: %s", body)
	}

	status, body = doRequest(t, srv, http.MethodGet, "/admin/keys/"+itoa(created.ID), adminToken, nil)
	assertStatus(t, status, http.StatusNotFound, body)
	if _, err := store.GetAPIKeyByID(context.Background(), created.ID); !model.IsNotFound(err) {
		t.Errorf("key should not exist after cascade delete, got err=%v", err)
	}

	status, body = doRequest(t, srv, http.MethodDelete, "/admin/users/"+itoa(ownerID), adminToken, nil)
	assertStatus(t, status, http.StatusNotFound, body)
}

// TestUser_LastEnabledAdminGuard 覆盖「最后一个启用中的管理员」保护：
// 删除 / 降级 / 禁用都会被 409 拒绝；存在第二个启用管理员时放行。
func TestUser_LastEnabledAdminGuard(t *testing.T) {
	srv, store := newTestServer(t)
	adminID, adminToken := seedAdmin(t, store)

	t.Run("demote last admin rejected", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, fmt.Sprintf("/admin/users/%d", adminID), adminToken,
			map[string]any{"role": model.RoleUser})
		assertStatus(t, status, http.StatusConflict, body)
		if got := decodeError(t, body); !strings.Contains(got.Error.Message, "last enabled admin") {
			t.Fatalf("error message = %q, want last-enabled-admin hint", got.Error.Message)
		}
	})

	t.Run("disable last admin rejected", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, fmt.Sprintf("/admin/users/%d", adminID), adminToken,
			map[string]any{"enabled": false})
		assertStatus(t, status, http.StatusConflict, body)
	})

	t.Run("delete last admin rejected", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodDelete, fmt.Sprintf("/admin/users/%d", adminID), adminToken, nil)
		assertStatus(t, status, http.StatusConflict, body)
	})

	t.Run("with a second enabled admin operations are allowed", func(t *testing.T) {
		secondID, secondToken := seedUser(t, store, "admin2", model.RoleAdmin, true)
		// 降级第一个管理员：现在允许（还剩 admin2）。此后原 token 已不是管理员。
		status, body := doRequest(t, srv, http.MethodPut, fmt.Sprintf("/admin/users/%d", adminID), adminToken,
			map[string]any{"role": model.RoleUser})
		assertStatus(t, status, http.StatusOK, body)
		// 删除第二个（仍是最后一个启用管理员）→ 拒绝；先创建第三个再删除第二个 → 允许。
		status, body = doRequest(t, srv, http.MethodDelete, fmt.Sprintf("/admin/users/%d", secondID), secondToken, nil)
		assertStatus(t, status, http.StatusConflict, body)
		seedUser(t, store, "admin3", model.RoleAdmin, true)
		status, body = doRequest(t, srv, http.MethodDelete, fmt.Sprintf("/admin/users/%d", secondID), secondToken, nil)
		assertStatus(t, status, http.StatusOK, body)
	})
}

// TestCreateUser_TypeAndHierarchyBudgets 覆盖 type 默认/显式值、project 不发放明文 token、
// token_quota_rules 的规范化校验与三个限流/并发字段。
func TestCreateUser_TypeAndHierarchyBudgets(t *testing.T) {
	srv, store, adminToken := newAdminServer(t)

	t.Run("default type is user", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "alice",
		})
		assertStatus(t, status, http.StatusCreated, body)
		got := mustDecode[userResp](t, body)
		if got.Type != model.UserTypeUser {
			t.Errorf("default type want %q, got %q", model.UserTypeUser, got.Type)
		}
		if got.TokenQuotaRules != "" {
			t.Errorf("default token_quota_rules want empty, got %q", got.TokenQuotaRules)
		}
		if got.RPMLimit != 0 || got.TPMLimit != 0 || got.MaxParallelRequests != 0 {
			t.Errorf("default limits want 0/0/0, got (%d, %d, %d)",
				got.RPMLimit, got.TPMLimit, got.MaxParallelRequests)
		}
	})

	t.Run("project user has no usable token", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "proj-a",
			"type":     model.UserTypeProject,
		})
		assertStatus(t, status, http.StatusCreated, body)
		got := mustDecode[userResp](t, body)
		if got.Type != model.UserTypeProject {
			t.Errorf("type want %q, got %q", model.UserTypeProject, got.Type)
		}
		if got.Token != "" {
			t.Errorf("project response should not contain plaintext token, got %q", got.Token)
		}
		if got.APITokenPrefix != "" {
			t.Errorf("project response api_token_prefix want empty, got %q", got.APITokenPrefix)
		}
		if got.Role != model.RoleUser {
			t.Errorf("project default role want %q, got %q", model.RoleUser, got.Role)
		}
		// 内部仍需落库非空随机哈希以满足 (api_token_hash, deleted_at) 唯一索引。
		users, err := store.ListUsers(context.Background())
		if err != nil {
			t.Fatalf("ListUsers: %v", err)
		}
		var stored *model.User
		for i := range users {
			if users[i].ID == got.ID {
				stored = &users[i]
				break
			}
		}
		if stored == nil {
			t.Fatalf("project user %d missing from store", got.ID)
		}
		if stored.Type != model.UserTypeProject {
			t.Errorf("stored type want %q, got %q", model.UserTypeProject, stored.Type)
		}
		if stored.APITokenHash == "" {
			t.Error("stored project user missing api_token_hash")
		}
		if stored.APITokenPrefix != "" {
			t.Errorf("stored project user api_token_prefix want empty, got %q", stored.APITokenPrefix)
		}
	})

	t.Run("multiple projects share no unique-index collision", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "proj-b",
			"type":     model.UserTypeProject,
		})
		assertStatus(t, status, http.StatusCreated, body)
	})

	t.Run("invalid type 400", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "bob",
			"type":     "team",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
	})

	t.Run("token_quota_rules normalized", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username":              "carol",
			"token_quota_rules":     `[{"limit":10,"mode":"day"}]`,
			"rpm_limit":             5,
			"tpm_limit":             500,
			"max_parallel_requests": 2,
		})
		assertStatus(t, status, http.StatusCreated, body)
		got := mustDecode[userResp](t, body)
		if got.TokenQuotaRules != `[{"mode":"day","limit":10}]` {
			t.Errorf("token_quota_rules want normalized %q, got %q", `[{"mode":"day","limit":10}]`, got.TokenQuotaRules)
		}
		if got.RPMLimit != 5 || got.TPMLimit != 500 || got.MaxParallelRequests != 2 {
			t.Errorf("limits want (5, 500, 2), got (%d, %d, %d)",
				got.RPMLimit, got.TPMLimit, got.MaxParallelRequests)
		}
	})

	t.Run("empty token_quota_rules stays unset", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username":          "dave",
			"token_quota_rules": "",
		})
		assertStatus(t, status, http.StatusCreated, body)
		if got := mustDecode[userResp](t, body); got.TokenQuotaRules != "" {
			t.Errorf("empty rules want empty, got %q", got.TokenQuotaRules)
		}
	})

	for _, raw := range []string{
		"not-json",
		"{}",
		"null",
		`[{"mode":"day","limit":1},{"mode":"day","limit":2}]`,
		`[{"mode":"week","limit":1}]`,
	} {
		t.Run("invalid token_quota_rules "+raw, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
				"username":          "bad-rules",
				"token_quota_rules": raw,
			})
			assertStatus(t, status, http.StatusBadRequest, body)
		})
	}

	for _, field := range []string{"rpm_limit", "tpm_limit", "max_parallel_requests"} {
		t.Run("create negative "+field, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
				"username": "neg-" + field,
				field:      -1,
			})
			assertStatus(t, status, http.StatusBadRequest, body)
			if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, field) {
				t.Errorf("error = %q, want containing %q", msg, field)
			}
		})
	}
}

// TestUpdateUser_HierarchyBudgetsAndTypeImmutable 覆盖更新写入配额/限流字段，且 type 不可通过更新改变。
func TestUpdateUser_HierarchyBudgetsAndTypeImmutable(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
		"username": "alice",
	})
	assertStatus(t, status, http.StatusCreated, body)
	id := mustDecode[userResp](t, body).ID

	t.Run("type cannot be changed from user to project", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(id), adminToken, map[string]any{
			"type":                  model.UserTypeProject,
			"token_quota_rules":     `[{"limit":50,"mode":"month"}]`,
			"rpm_limit":             7,
			"tpm_limit":             700,
			"max_parallel_requests": 3,
		})
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[userResp](t, body)
		if got.Type != model.UserTypeUser {
			t.Errorf("type should stay %q after update, got %q", model.UserTypeUser, got.Type)
		}
		if got.TokenQuotaRules != `[{"mode":"month","limit":50}]` {
			t.Errorf("token_quota_rules want normalized rule, got %q", got.TokenQuotaRules)
		}
		if got.RPMLimit != 7 || got.TPMLimit != 700 || got.MaxParallelRequests != 3 {
			t.Errorf("limits want (7, 700, 3), got (%d, %d, %d)",
				got.RPMLimit, got.TPMLimit, got.MaxParallelRequests)
		}
	})

	t.Run("type cannot be changed from project to user", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "proj",
			"type":     model.UserTypeProject,
		})
		assertStatus(t, status, http.StatusCreated, body)
		projID := mustDecode[userResp](t, body).ID

		status, body = doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(projID), adminToken, map[string]any{
			"type": model.UserTypeUser,
		})
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[userResp](t, body); got.Type != model.UserTypeProject {
			t.Errorf("type should stay %q after update, got %q", model.UserTypeProject, got.Type)
		}
	})

	t.Run("list echoes type and limits", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/users", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		found := false
		for _, u := range mustDecode[userListResp](t, body).Users {
			if u.ID == id {
				found = true
				if u.Type != model.UserTypeUser || u.RPMLimit != 7 || u.TPMLimit != 700 ||
					u.MaxParallelRequests != 3 {
					t.Errorf("list user mismatch: %+v", u)
				}
			}
		}
		if !found {
			t.Error("list missing updated user")
		}
	})

	t.Run("empty token_quota_rules clears", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(id), adminToken, map[string]any{
			"token_quota_rules": "",
		})
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[userResp](t, body); got.TokenQuotaRules != "" {
			t.Errorf("token_quota_rules after clear want empty, got %q", got.TokenQuotaRules)
		}
	})

	for _, field := range []string{"rpm_limit", "tpm_limit", "max_parallel_requests"} {
		t.Run("update negative "+field, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(id), adminToken, map[string]any{
				field: -1,
			})
			assertStatus(t, status, http.StatusBadRequest, body)
			if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, field) {
				t.Errorf("error = %q, want containing %q", msg, field)
			}
		})
	}

	t.Run("invalid token_quota_rules update 400", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(id), adminToken, map[string]any{
			"token_quota_rules": "not-json",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
	})
}

// TestRotateUser_ProjectRejected 断言 project 用户不支持 rotate，正常用户仍可 rotate。
func TestRotateUser_ProjectRejected(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
		"username": "proj-rotate",
		"type":     model.UserTypeProject,
	})
	assertStatus(t, status, http.StatusCreated, body)
	id := mustDecode[userResp](t, body).ID

	status, body = doRequest(t, srv, http.MethodPost, "/admin/users/"+itoa(id)+"/rotate", adminToken, nil)
	assertStatus(t, status, http.StatusBadRequest, body)
	if got := decodeError(t, body).Error.Message; got != "project does not support token rotation" {
		t.Errorf("error message = %q, want %q", got, "project does not support token rotation")
	}
}

// TestUser_ProjectCannotBeAdmin 断言 project 类型用户不能拥有 admin 角色：
// 创建时拒绝，更新已有 project 用户角色为 admin 时拒绝，普通用户仍可提升为 admin。
func TestUser_ProjectCannotBeAdmin(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)

	t.Run("create project admin rejected", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "proj-admin",
			"type":     model.UserTypeProject,
			"role":     model.RoleAdmin,
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		if got := decodeError(t, body).Error.Message; got != "project user cannot have admin role" {
			t.Errorf("error message = %q, want %q", got, "project user cannot have admin role")
		}

		status, body = doRequest(t, srv, http.MethodGet, "/admin/users", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		for _, u := range mustDecode[userListResp](t, body).Users {
			if u.Username == "proj-admin" {
				t.Errorf("rejected project admin should not be persisted, got %+v", u)
			}
		}
	})

	t.Run("update project role to admin rejected", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "proj-user",
			"type":     model.UserTypeProject,
		})
		assertStatus(t, status, http.StatusCreated, body)
		id := mustDecode[userResp](t, body).ID

		status, body = doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(id), adminToken, map[string]any{
			"role": model.RoleAdmin,
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		if got := decodeError(t, body).Error.Message; got != "project user cannot have admin role" {
			t.Errorf("error message = %q, want %q", got, "project user cannot have admin role")
		}

		status, body = doRequest(t, srv, http.MethodGet, "/admin/users", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		for _, u := range mustDecode[userListResp](t, body).Users {
			if u.ID == id && u.Role != model.RoleUser {
				t.Errorf("project user role should stay %q, got %q", model.RoleUser, u.Role)
			}
		}
	})

	t.Run("regular user can be promoted to admin", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username": "promote-me",
		})
		assertStatus(t, status, http.StatusCreated, body)
		id := mustDecode[userResp](t, body).ID

		status, body = doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(id), adminToken, map[string]any{
			"role": model.RoleAdmin,
		})
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[userResp](t, body); got.Role != model.RoleAdmin {
			t.Errorf("role after promote want %q, got %q", model.RoleAdmin, got.Role)
		}
	})
}
