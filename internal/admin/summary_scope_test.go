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
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

// summaryScopeFixture 是部门作用域 Summary 页用例的公共数据。
type summaryScopeFixture struct {
	root, child, removed, sibling         groupResp
	gaToken, userToken, projectAdminToken string
}

// newSummaryScopeFixture 装配服务、分组树、各角色 token 与四组用量：
// root=10、child=20、removed（软删除）=30、sibling=40；group_admin 绑定 root，
// 因此其部门作用域为 {root, child}（软删除后代不授予作用域）。
func newSummaryScopeFixture(t *testing.T) (*httptest.Server, *model.Store, string, summaryScopeFixture) {
	t.Helper()
	srv, store, adminToken := newAdminServer(t)
	fx := summaryScopeFixture{
		root:    createGroup(t, srv, adminToken, "scope-root", nil),
		sibling: createGroup(t, srv, adminToken, "scope-sibling", nil),
	}
	fx.child = createGroupUnder(t, srv, adminToken, "scope-child", fx.root.ID)
	fx.removed = createGroupUnder(t, srv, adminToken, "scope-removed", fx.root.ID)

	gaID, gaToken := seedUser(t, store, "scope-dept-admin", model.RoleGroupAdmin, true)
	fx.gaToken = gaToken
	status, body := doRequest(t, srv, http.MethodPut,
		"/admin/user-groups/"+itoa(fx.root.ID)+"/admins", adminToken,
		map[string]any{"user_ids": []uint{gaID}})
	assertStatus(t, status, http.StatusOK, body)
	_, fx.userToken = seedUser(t, store, "scope-user", model.RoleUser, true)
	_, fx.projectAdminToken = seedUser(t, store, "scope-project-admin", model.RoleProjectAdmin, true)

	now := time.Now().UTC()
	seedUsage(t, store, 1, 11, fx.root.ID, 31, 10, now)
	seedUsage(t, store, 1, 12, fx.child.ID, 32, 20, now)
	seedUsage(t, store, 1, 13, fx.removed.ID, 33, 30, now)
	seedUsage(t, store, 1, 14, fx.sibling.ID, 34, 40, now)
	if err := store.DeleteGroup(context.Background(), fx.removed.ID); err != nil {
		t.Fatalf("delete group: %v", err)
	}
	return srv, store, adminToken, fx
}

// assertForbiddenMessage 断言 403 与对外的英文错误文案。
func assertForbiddenMessage(t *testing.T, status int, body []byte, want string) {
	t.Helper()
	assertStatus(t, status, http.StatusForbidden, body)
	if got := decodeError(t, body).Error.Message; got != want {
		t.Errorf("error message = %q, want %q", got, want)
	}
}

// TestScopedUsageSummary 覆盖 GET /admin/usage/summary 的部门作用域硬校验：
// 受限角色必须按作用域内分组查询、不得按用户/密钥过滤，子树展开只含作用域内后代；
// 系统管理员的既有行为（全局聚合、400 校验、软删除后代纳入子树）不变。
func TestScopedUsageSummary(t *testing.T) {
	t.Parallel()

	srv, _, adminToken, fx := newSummaryScopeFixture(t)

	t.Run("group_admin in-scope group", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			query string
			want  int64
		}{
			{name: "bound root", query: "group_id=" + itoa(fx.root.ID), want: 10},
			{name: "descendant child", query: "group_id=" + itoa(fx.child.ID), want: 20},
			{name: "explicit zero user and key", query: "group_id=" + itoa(fx.root.ID) + "&user_id=0&api_key_id=0", want: 10},
		} {
			t.Run(tc.name, func(t *testing.T) {
				status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/summary?"+tc.query, fx.gaToken, nil)
				assertStatus(t, status, http.StatusOK, body)
				got := mustDecode[usageSummaryResp](t, body)
				if got.GroupBy != "date" || got.PlatformCurrency != "CNY" {
					t.Errorf("response envelope = %+v, want date/CNY", got)
				}
				if sum := sumTotals(got.Rows); sum != tc.want {
					t.Errorf("total_tokens = %d, want %d (body: %s)", sum, tc.want, body)
				}
			})
		}
	})

	t.Run("group_admin out-of-scope group", func(t *testing.T) {
		for _, id := range []uint{fx.sibling.ID, fx.removed.ID} {
			status, body := doRequest(t, srv, http.MethodGet,
				"/admin/usage/summary?group_id="+itoa(id), fx.gaToken, nil)
			assertForbiddenMessage(t, status, body, "group must be within your scope")
		}
	})

	t.Run("group_admin without group_id", func(t *testing.T) {
		for _, path := range []string{
			"/admin/usage/summary",
			"/admin/usage/summary?group_by=group",
			"/admin/usage/summary?include_descendants=true",
		} {
			status, body := doRequest(t, srv, http.MethodGet, path, fx.gaToken, nil)
			assertForbiddenMessage(t, status, body, "group must be within your scope")
		}
	})

	t.Run("group_admin user_id or api_key_id", func(t *testing.T) {
		for _, query := range []string{"user_id=1", "api_key_id=11", "user_id=1&api_key_id=11"} {
			status, body := doRequest(t, srv, http.MethodGet,
				"/admin/usage/summary?group_id="+itoa(fx.root.ID)+"&"+query, fx.gaToken, nil)
			assertForbiddenMessage(t, status, body, "insufficient permission")
		}
	})

	t.Run("group_admin group_by user or group", func(t *testing.T) {
		for _, groupBy := range []string{"user", "group"} {
			status, body := doRequest(t, srv, http.MethodGet,
				"/admin/usage/summary?group_id="+itoa(fx.root.ID)+"&group_by="+groupBy, fx.gaToken, nil)
			assertForbiddenMessage(t, status, body, "insufficient permission")
		}
	})

	t.Run("group_admin include_descendants covers only scoped descendants", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet,
			"/admin/usage/summary?group_id="+itoa(fx.root.ID)+"&include_descendants=true", fx.gaToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[usageSummaryResp](t, body); sumTotals(got.Rows) != 30 {
			t.Errorf("subtree total_tokens = %d, want 30 (root+child only), body: %s", sumTotals(got.Rows), body)
		}
		// 按分组维度拆分对受限角色禁用；admin 仍可用它核对整棵子树含软删除后代。
		status, body = doRequest(t, srv, http.MethodGet,
			"/admin/usage/summary?group_id="+itoa(fx.root.ID)+"&include_descendants=true&group_by=group", fx.gaToken, nil)
		assertForbiddenMessage(t, status, body, "insufficient permission")
		status, body = doRequest(t, srv, http.MethodGet,
			"/admin/usage/summary?group_id="+itoa(fx.root.ID)+"&include_descendants=true&group_by=group", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		rows := mustDecode[usageSummaryResp](t, body).Rows
		if len(rows) != 3 {
			t.Fatalf("rows = %+v, want 3 groups (incl. soft-deleted), body: %s", rows, body)
		}
		seen := make(map[uint]int64, len(rows))
		for _, row := range rows {
			seen[row.GroupID] = row.TotalTokens
		}
		if seen[fx.root.ID] != 10 || seen[fx.child.ID] != 20 || seen[fx.removed.ID] != 30 {
			t.Errorf("admin rows = %v, want {%d:10, %d:20, %d:30}", seen, fx.root.ID, fx.child.ID, fx.removed.ID)
		}
	})

	t.Run("non scoped roles rejected", func(t *testing.T) {
		for _, token := range []string{fx.userToken, fx.projectAdminToken} {
			status, body := doRequest(t, srv, http.MethodGet,
				"/admin/usage/summary?group_id="+itoa(fx.root.ID), token, nil)
			assertForbiddenMessage(t, status, body, "insufficient role")
		}
	})

	t.Run("admin behavior unchanged", func(t *testing.T) {
		// 不带 group_id 的全局聚合（总览页口径）仍仅 admin 可用。
		status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/summary", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[usageSummaryResp](t, body)
		if got.GroupBy != "date" || got.PlatformCurrency != "CNY" || got.TotalCostPlatformNanos != "0" ||
			sumTotals(got.Rows) != 100 {
			t.Errorf("admin summary = %+v, want date/CNY/0/100", got)
		}
		// include_descendants requires group_id 的 400 与其它参数校验不变。
		status, body = doRequest(t, srv, http.MethodGet, "/admin/usage/summary?include_descendants=true", adminToken, nil)
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; msg != "include_descendants requires group_id" {
			t.Errorf("error message = %q, want include_descendants requires group_id", msg)
		}
		status, body = doRequest(t, srv, http.MethodGet, "/admin/usage/summary?group_by=week", adminToken, nil)
		assertStatus(t, status, http.StatusBadRequest, body)
		// admin 子树展开仍包含软删除后代，且按他人密钥过滤不受限。
		status, body = doRequest(t, srv, http.MethodGet,
			"/admin/usage/summary?group_id="+itoa(fx.root.ID)+"&include_descendants=true", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if sum := sumTotals(mustDecode[usageSummaryResp](t, body).Rows); sum != 60 {
			t.Errorf("admin subtree total_tokens = %d, want 60 (includes soft-deleted descendant)", sum)
		}
		status, body = doRequest(t, srv, http.MethodGet, "/admin/usage/summary?api_key_id=11", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if sum := sumTotals(mustDecode[usageSummaryResp](t, body).Rows); sum != 10 {
			t.Errorf("admin api_key_id filter total_tokens = %d, want 10", sum)
		}
	})
}

// TestScopedSettings 覆盖 GET /admin/settings 的部门作用域字段裁剪：
// group_admin 只拿到 3 个展示字段；其它角色 403；admin 仍拿完整设置；
// PUT /admin/settings 仍为 admin-only。
func TestScopedSettings(t *testing.T) {
	t.Parallel()

	srv, store, adminToken, fx := newSummaryScopeFixture(t)

	// 造含敏感全局配置的设置行：空 quota_unit 模拟存量数据，规则/币种取非默认值。
	// 设置行由 GetSettings 首次读取时创建，必须先触发初始化再定向更新。
	if _, err := store.GetSettings(context.Background()); err != nil {
		t.Fatalf("init settings: %v", err)
	}
	if _, err := store.UpdateSettings(context.Background(), map[string]any{
		"default_token_quota_rules": `[{"mode":"day","limit":100}]`,
		"quota_unit":                "",
		"platform_currency":         "USD",
		"smtp_host":                 "smtp.internal.example",
		"smtp_username":             "secret-user",
		"public_base_url":           "https://aigate.internal.example",
	}); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	t.Run("group_admin sees only three display fields", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", fx.gaToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[map[string]any](t, body)
		if len(got) != 3 {
			t.Fatalf("scoped settings keys = %v, want exactly 3 fields, body: %s", got, body)
		}
		if got["default_token_quota_rules"] != `[{"mode":"day","limit":100}]` ||
			got["quota_unit"] != "token" || got["platform_currency"] != "USD" {
			t.Errorf("scoped settings = %v, want default rules/token/USD", got)
		}
		for _, leaked := range []string{"smtp_host", "smtp_username", "agent_ua_rules", "public_base_url"} {
			if _, ok := got[leaked]; ok {
				t.Errorf("scoped settings leaked %q: %s", leaked, body)
			}
		}
	})

	t.Run("user and project_admin rejected", func(t *testing.T) {
		for _, token := range []string{fx.userToken, fx.projectAdminToken} {
			status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
			assertForbiddenMessage(t, status, body, "insufficient role")
		}
	})

	t.Run("admin still gets full settings", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[map[string]any](t, body)
		if len(got) <= 3 {
			t.Fatalf("admin settings looks truncated: %s", body)
		}
		if got["smtp_host"] != "smtp.internal.example" || got["smtp_username"] != "secret-user" ||
			got["public_base_url"] != "https://aigate.internal.example" {
			t.Errorf("admin settings lost global fields: %v", got)
		}
		if _, ok := got["agent_ua_rules"]; !ok {
			t.Errorf("admin settings lacks agent_ua_rules: %s", body)
		}
		if got["quota_unit"] != "token" || got["platform_currency"] != "USD" ||
			got["default_token_quota_rules"] != `[{"mode":"day","limit":100}]` {
			t.Errorf("admin display fields mismatch: %v", got)
		}
	})

	t.Run("PUT settings stays admin-only", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", fx.gaToken,
			map[string]any{"user_key_limit": 9})
		assertForbiddenMessage(t, status, body, "insufficient role")
		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[map[string]any](t, body); got["smtp_host"] != "smtp.internal.example" {
			t.Errorf("settings changed by forbidden PUT: %s", body)
		}
	})
}
