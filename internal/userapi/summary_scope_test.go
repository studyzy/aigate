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

// 只读配额/用量视图的部门作用域测试：group_admin 可查看绑定分组及所有后代分组内的
// 用户/项目，范围外目标与不存在目标统一 404；其它角色与 /api/user/keys 的既有口径不变。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

const nonexistentTargetID = 999999

// summaryScopeFixture 造组树 root→child→grandchild 与旁支 outside，
// 组内普通用户/项目、作用域外用户，以及各自的用量数据。
type summaryScopeFixture struct {
	srv                                 *httptest.Server
	store                               *model.Store
	adminToken                          string
	root, child, grandchild, outside    uint
	gaID                                uint
	gaToken                             string
	rootUser, childUser, grandchildUser uint
	childUserToken                      string
	outsideUser                         uint
	projectID                           uint
	roleAccounts                        []uint
	modelID                             uint
}

// seedGroupWithParent 写入带父分组的组行。
func seedGroupWithParent(t *testing.T, store *model.Store, name string, parentID uint, rules string) uint {
	t.Helper()
	g := &model.Group{Name: name, ParentGroupID: parentID, TokenQuotaRules: rules}
	if err := store.CreateGroup(context.Background(), g); err != nil {
		t.Fatalf("create group %q: %v", name, err)
	}
	return g.ID
}

// newSummaryScopeFixture 构造夹具；boundName 为 "root" 或 "child"，决定部门管理员的绑定分组。
func newSummaryScopeFixture(t *testing.T, boundName string) summaryScopeFixture {
	t.Helper()
	srv, store := newTestServer(t)
	_, adminToken := seedUser(t, store, "root-admin", model.RoleAdmin, 0, true)
	modelID := seedServiceModelViaAPI(t, srv, adminToken, "scope-m1")

	root := seedGroupWithParent(t, store, "root", 0, `[{"mode":"day","limit":1000}]`)
	child := seedGroupWithParent(t, store, "child", root, `[{"mode":"day","limit":2000}]`)
	grandchild := seedGroupWithParent(t, store, "grandchild", child, `[{"mode":"day","limit":3000}]`)
	outside := seedGroupWithParent(t, store, "outside", 0, `[{"mode":"day","limit":4000}]`)

	boundID := root
	if boundName == "child" {
		boundID = child
	}
	gaID, gaToken := seedUser(t, store, "dept-admin", model.RoleGroupAdmin, 0, true)
	if err := store.ReplaceGroupAdmins(context.Background(), boundID, []uint{gaID}); err != nil {
		t.Fatalf("bind group admin to %s: %v", boundName, err)
	}

	rootUser, _ := seedUser(t, store, "root-user", model.RoleUser, root, true)
	childUser, childUserToken := seedUser(t, store, "child-user", model.RoleUser, child, true)
	grandchildUser, _ := seedUser(t, store, "grandchild-user", model.RoleUser, grandchild, true)
	outsideUser, _ := seedUser(t, store, "outside-user", model.RoleUser, outside, true)
	projectID := seedProject(t, store, "scope-project", child, modelID)
	// 作用域内但不属于部门管理员可管理外壳的账号：/admin/users 只列 role=user 的普通用户。
	var roleAccounts []uint
	for _, role := range []string{model.RoleAdmin, model.RoleGroupAdmin, model.RoleProjectAdmin} {
		id, _ := seedUser(t, store, "scope-"+role, role, child, true)
		roleAccounts = append(roleAccounts, id)
	}

	now := time.Now().UTC()
	seedUsage(t, store, rootUser, 11, root, modelID, 60, now)
	seedUsage(t, store, childUser, 12, child, modelID, 100, now)
	seedUsage(t, store, grandchildUser, 13, grandchild, modelID, 70, now)
	seedUsage(t, store, projectID, 14, child, modelID, 30, now)
	seedUsage(t, store, outsideUser, 15, outside, modelID, 50, now)

	return summaryScopeFixture{
		srv: srv, store: store, adminToken: adminToken,
		root: root, child: child, grandchild: grandchild, outside: outside,
		gaID: gaID, gaToken: gaToken,
		rootUser: rootUser, childUser: childUser, grandchildUser: grandchildUser,
		childUserToken: childUserToken, outsideUser: outsideUser,
		projectID: projectID, roleAccounts: roleAccounts, modelID: modelID,
	}
}

// assertResolveErrorBody 断言目标解析失败时统一对外文案（不存在与范围外不可区分）。
func assertResolveErrorBody(t *testing.T, body []byte, status int, message string) {
	t.Helper()
	got := mustDecode[errBodyResp](t, body)
	if got.Error.Message != message || got.Error.Code != status {
		t.Errorf("error body = %+v, want message %q code %d", got.Error, message, status)
	}
}

// TestGroupAdmin_QuotaScope 覆盖 /api/user/quota 的部门作用域：绑定组及后代组内的
// 用户/项目可读，祖先/旁支/不存在目标 404，非法 user_id 400，缺省查自己。
func TestGroupAdmin_QuotaScope(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		boundName string
		ancestor  bool // 绑定 child 时 root 组是祖先，应被拒绝
	}{
		{name: "bound to root", boundName: "root"},
		{name: "bound to child", boundName: "child", ancestor: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSummaryScopeFixture(t, tc.boundName)
			for _, target := range []uint{f.childUser, f.grandchildUser, f.projectID} {
				path := "/api/user/quota?user_id=" + itoa(target)
				status, body := doRequest(t, f.srv, http.MethodGet, path, f.gaToken, nil)
				assertStatus(t, status, http.StatusOK, body)
				if got := mustDecode[quotaResp](t, body); got.UserID != target {
					t.Errorf("%s: user_id want %d, got %d", path, target, got.UserID)
				}
			}

			forbidden := []uint{f.outsideUser, nonexistentTargetID}
			if tc.ancestor {
				forbidden = append(forbidden, f.rootUser)
			} else {
				// 绑定 root 时 root 组用户自然在作用域内。
				status, body := doRequest(t, f.srv, http.MethodGet, "/api/user/quota?user_id="+itoa(f.rootUser), f.gaToken, nil)
				assertStatus(t, status, http.StatusOK, body)
			}
			for _, target := range forbidden {
				path := "/api/user/quota?user_id=" + itoa(target)
				status, body := doRequest(t, f.srv, http.MethodGet, path, f.gaToken, nil)
				assertStatus(t, status, http.StatusNotFound, body)
				assertResolveErrorBody(t, body, http.StatusNotFound, "target not found")
			}

			for _, raw := range []string{"abc", "0", "-1"} {
				status, body := doRequest(t, f.srv, http.MethodGet, "/api/user/quota?user_id="+raw, f.gaToken, nil)
				assertStatus(t, status, http.StatusBadRequest, body)
				assertResolveErrorBody(t, body, http.StatusBadRequest, "invalid user_id")
			}

			status, body := doRequest(t, f.srv, http.MethodGet, "/api/user/quota", f.gaToken, nil)
			assertStatus(t, status, http.StatusOK, body)
			if got := mustDecode[quotaResp](t, body); got.UserID != f.gaID {
				t.Errorf("default target: want self %d, got %d", f.gaID, got.UserID)
			}
		})
	}
}

// assertSummaryUserScope 断言按用户维度聚合的 Summary 只包含目标用户且 token 合计符合夹具。
func assertSummaryUserScope(t *testing.T, srv *httptest.Server, path, token string, wantUserID uint, wantTokens int64) {
	t.Helper()
	status, body := doRequest(t, srv, http.MethodGet, path, token, nil)
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[usageSummaryResp](t, body)
	var total int64
	for _, row := range got.Rows {
		if row.UserID != wantUserID {
			t.Errorf("%s: row user_id = %d, want %d", path, row.UserID, wantUserID)
		}
		total += row.TotalTokens
	}
	if total != wantTokens {
		t.Errorf("%s: total tokens = %d, want %d (rows %+v)", path, total, wantTokens, got.Rows)
	}
}

// TestGroupAdmin_UsageScope 覆盖 /api/user/usage/* 的部门作用域与 forcedUserID 行级隔离：
// 作用域内用户/项目只返回自身数据，范围外/不存在目标 404，非法 user_id 400，缺省查自己。
func TestGroupAdmin_UsageScope(t *testing.T) {
	t.Parallel()

	f := newSummaryScopeFixture(t, "root")

	assertSummaryUserScope(t, f.srv,
		"/api/user/usage/summary?user_id="+itoa(f.childUser)+"&group_by=user", f.gaToken, f.childUser, 100)
	assertSummaryUserScope(t, f.srv,
		"/api/user/usage/summary?user_id="+itoa(f.grandchildUser)+"&group_by=user", f.gaToken, f.grandchildUser, 70)
	assertSummaryUserScope(t, f.srv,
		"/api/user/usage/summary?user_id="+itoa(f.projectID)+"&group_by=user", f.gaToken, f.projectID, 30)

	// 明细同样被 forcedUserID 强制到目标，不返回同作用域内其它用户的数据。
	status, body := doRequest(t, f.srv, http.MethodGet,
		"/api/user/usage/logs?user_id="+itoa(f.grandchildUser), f.gaToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if got := mustDecode[usageLogsResp](t, body); got.Total != 1 ||
		len(got.Logs) != 1 || got.Logs[0].UserID != f.grandchildUser || got.Logs[0].TotalTokens != 70 {
		t.Fatalf("usage logs mismatch: %+v", got)
	}

	for _, path := range []string{
		"/api/user/usage/summary",
		"/api/user/usage/logs",
		"/api/user/usage/by-model",
		"/api/user/usage/dashboard",
	} {
		for _, target := range []uint{f.outsideUser, nonexistentTargetID} {
			full := path + "?user_id=" + itoa(target)
			status, body := doRequest(t, f.srv, http.MethodGet, full, f.gaToken, nil)
			assertStatus(t, status, http.StatusNotFound, body)
			assertResolveErrorBody(t, body, http.StatusNotFound, "target not found")
		}
		status, body := doRequest(t, f.srv, http.MethodGet, path+"?user_id=abc", f.gaToken, nil)
		assertStatus(t, status, http.StatusBadRequest, body)
		assertResolveErrorBody(t, body, http.StatusBadRequest, "invalid user_id")
	}

	// dashboard 与另外三个视图共用同一作用域过滤；断言作用域内目标只返回其自身数据。
	status, body = doRequest(t, f.srv, http.MethodGet,
		"/api/user/usage/dashboard?user_id="+itoa(f.childUser)+"&group_by=key", f.gaToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if got := mustDecode[usageDashboardResp](t, body); len(got.Rows) != 1 ||
		got.Rows[0].APIKeyID == nil || *got.Rows[0].APIKeyID != 12 || got.Rows[0].TotalTokens != 100 {
		t.Errorf("dashboard rows = %+v, want only child user's key 12 with 100 tokens", got.Rows)
	}

	// 缺省查自己：部门管理员自身没有用量，按用户聚合为空。
	assertSummaryUserScope(t, f.srv, "/api/user/usage/summary?group_by=user", f.gaToken, f.gaID, 0)

	t.Run("scope targets must match the admin console user/project lists", func(t *testing.T) {
		for _, target := range f.roleAccounts {
			for _, path := range []string{"/api/user/quota", "/api/user/usage/summary", "/api/user/usage/logs"} {
				status, body := doRequest(t, f.srv, http.MethodGet, path+"?user_id="+itoa(target), f.gaToken, nil)
				assertStatus(t, status, http.StatusNotFound, body)
				assertResolveErrorBody(t, body, http.StatusNotFound, "target not found")
			}
		}
		// type=project 行与 role=user 普通用户仍可读。
		for _, target := range []uint{f.childUser, f.projectID} {
			status, body := doRequest(t, f.srv, http.MethodGet,
				"/api/user/quota?user_id="+itoa(target), f.gaToken, nil)
			assertStatus(t, status, http.StatusOK, body)
			if got := mustDecode[quotaResp](t, body); got.UserID != target {
				t.Errorf("quota user_id want %d, got %d", target, got.UserID)
			}
		}
	})

	t.Run("own id is always readable", func(t *testing.T) {
		status, body := doRequest(t, f.srv, http.MethodGet,
			"/api/user/quota?user_id="+itoa(f.gaID), f.gaToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[quotaResp](t, body); got.UserID != f.gaID {
			t.Errorf("own quota user_id want %d, got %d", f.gaID, got.UserID)
		}
	})

	t.Run("bound to child cannot see root group", func(t *testing.T) {
		childBound := newSummaryScopeFixture(t, "child")
		for _, path := range []string{
			"/api/user/usage/summary?user_id=" + itoa(childBound.rootUser),
			"/api/user/usage/logs?user_id=" + itoa(childBound.rootUser),
		} {
			status, body := doRequest(t, childBound.srv, http.MethodGet, path, childBound.gaToken, nil)
			assertStatus(t, status, http.StatusNotFound, body)
		}
		assertSummaryUserScope(t, childBound.srv,
			"/api/user/usage/summary?user_id="+itoa(childBound.grandchildUser)+"&group_by=user",
			childBound.gaToken, childBound.grandchildUser, 70)
	})
}

// TestSummaryScope_ExistingRolesUnchanged 回归：普通 user 仍强制自己、project_admin 的
// project_id 口径不变、admin 可查任意用户，且 /api/user/keys 未获得任何跨用户能力。
func TestSummaryScope_ExistingRolesUnchanged(t *testing.T) {
	t.Parallel()

	f := newSummaryScopeFixture(t, "root")

	t.Run("ordinary user still forced to self", func(t *testing.T) {
		status, body := doRequest(t, f.srv, http.MethodGet,
			"/api/user/quota?user_id="+itoa(f.outsideUser), f.childUserToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[quotaResp](t, body); got.UserID != f.childUser {
			t.Errorf("quota user_id: want self %d, got %d", f.childUser, got.UserID)
		}
		status, body = doRequest(t, f.srv, http.MethodGet,
			"/api/user/usage/logs?user_id="+itoa(f.outsideUser), f.childUserToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[usageLogsResp](t, body); got.Total != 1 || got.Logs[0].UserID != f.childUser {
			t.Errorf("usage logs should be self only, got %+v", got)
		}
	})

	t.Run("project_admin project_id unchanged", func(t *testing.T) {
		pmID, pmToken := seedUser(t, f.store, "pm", model.RoleProjectAdmin, 0, true)
		bindProjectAdmins(t, f.store, f.projectID, pmID)
		status, body := doRequest(t, f.srv, http.MethodGet,
			"/api/user/quota?project_id="+itoa(f.projectID), pmToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[quotaResp](t, body); got.UserID != f.projectID {
			t.Errorf("project quota user_id: want %d, got %d", f.projectID, got.UserID)
		}
		assertSummaryUserScope(t, f.srv,
			"/api/user/usage/summary?project_id="+itoa(f.projectID)+"&group_by=user", pmToken, f.projectID, 30)
		status, body = doRequest(t, f.srv, http.MethodGet, "/api/user/quota", pmToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[quotaResp](t, body); got.UserID != pmID {
			t.Errorf("personal quota user_id: want %d, got %d", pmID, got.UserID)
		}
	})

	t.Run("admin still queries any user", func(t *testing.T) {
		status, body := doRequest(t, f.srv, http.MethodGet,
			"/api/user/quota?user_id="+itoa(f.outsideUser), f.adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[quotaResp](t, body); got.UserID != f.outsideUser {
			t.Errorf("admin quota user_id: want %d, got %d", f.outsideUser, got.UserID)
		}
		status, body = doRequest(t, f.srv, http.MethodGet,
			"/api/user/usage/logs?user_id="+itoa(f.outsideUser), f.adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[usageLogsResp](t, body); got.Total != 1 || got.Logs[0].UserID != f.outsideUser {
			t.Errorf("admin usage logs mismatch: %+v", got)
		}
		status, body = doRequest(t, f.srv, http.MethodGet, "/api/user/usage/logs", f.adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[usageLogsResp](t, body); got.Total != 0 {
			t.Errorf("admin default should query self (0 logs), got %d", got.Total)
		}
		// user_id=0 在解析层等价于不过滤，admin 仍回落查自己。
		assertSummaryUserScope(t, f.srv, "/api/user/usage/summary?user_id=0&group_by=user",
			f.adminToken, 0, 0)
		// 回归：admin 查不存在的目标仍是 200 空数据，不因部门作用域目标解析变成 404。
		for _, path := range []string{
			"/api/user/usage/summary",
			"/api/user/usage/dashboard",
			"/api/user/usage/logs",
			"/api/user/usage/by-model",
		} {
			status, body := doRequest(t, f.srv, http.MethodGet,
				path+"?user_id="+itoa(nonexistentTargetID), f.adminToken, nil)
			assertStatus(t, status, http.StatusOK, body)
		}
		status, body = doRequest(t, f.srv, http.MethodGet,
			"/api/user/quota?user_id="+itoa(nonexistentTargetID), f.adminToken, nil)
		assertStatus(t, status, http.StatusNotFound, body)
		assertResolveErrorBody(t, body, http.StatusNotFound, "user not found")
		// project_id 仍优先于 user_id：非 project_admin 携带 project_id 一律 403。
		status, body = doRequest(t, f.srv, http.MethodGet,
			"/api/user/usage/summary?user_id=0&project_id="+itoa(f.projectID), f.adminToken, nil)
		assertStatus(t, status, http.StatusForbidden, body)
		assertResolveErrorBody(t, body, http.StatusForbidden, "insufficient role")
	})

	t.Run("keys still self-only for group admin", func(t *testing.T) {
		ownKey := seedAdminKeyForUser(t, f.srv, f.adminToken, f.gaID, f.modelID)
		seedAdminKeyForUser(t, f.srv, f.adminToken, f.childUser, f.modelID)
		for _, target := range []uint{f.childUser, f.outsideUser} {
			status, body := doRequest(t, f.srv, http.MethodGet,
				"/api/user/keys?user_id="+itoa(target), f.gaToken, nil)
			assertStatus(t, status, http.StatusOK, body)
			list := mustDecode[userKeyListResp](t, body)
			if len(list.Keys) != 1 || list.Keys[0].ID != ownKey.ID || list.Keys[0].UserID != f.gaID {
				t.Fatalf("keys with user_id=%d must stay self-only, got %+v", target, list.Keys)
			}
		}
		status, body := doRequest(t, f.srv, http.MethodPost,
			"/api/user/keys?user_id="+itoa(f.childUser), f.gaToken,
			map[string]any{"name": "ga-self", "bindings": []map[string]any{{"service_model_id": f.modelID}}})
		assertStatus(t, status, http.StatusCreated, body)
		if got := mustDecode[userKeyResp](t, body); got.UserID != f.gaID {
			t.Errorf("created key owner: want self %d, got %d", f.gaID, got.UserID)
		}
	})
}
