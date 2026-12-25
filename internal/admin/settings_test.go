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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aigate/internal/model"
)

// settingsQuotaUnitResp 在既有 settingsResp 上补充 quota_unit 字段。
type settingsQuotaUnitResp struct {
	settingsResp
	QuotaUnit string `json:"quota_unit"`
}

// readSettingsQuotaUnit 读取 GET /admin/settings 并解码含 quota_unit 的响应。
func readSettingsQuotaUnit(t *testing.T, srv *httptest.Server, adminToken string) settingsQuotaUnitResp {
	t.Helper()
	status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	return mustDecode[settingsQuotaUnitResp](t, body)
}

// TestGetSettings_Defaults 覆盖首次读取返回默认值并落库单例。
func TestGetSettings_Defaults(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)

	status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[settingsQuotaUnitResp](t, body)
	if got.QuotaUnit != "token" {
		t.Errorf("quota_unit default want token, got %q", got.QuotaUnit)
	}
	if got.DefaultTokenQuotaRules != "[]" {
		t.Errorf("default_token_quota_rules default want [], got %q", got.DefaultTokenQuotaRules)
	}
	if got.GlobalTokenQuotaRules != "[]" {
		t.Errorf("global_token_quota_rules default want [], got %q", got.GlobalTokenQuotaRules)
	}
	if got.GlobalQuotaScope != "site" {
		t.Errorf("global_quota_scope default want site, got %q", got.GlobalQuotaScope)
	}
	if got.GlobalRPMLimit != 0 || got.GlobalTPMLimit != 0 || got.GlobalMaxParallelRequests != 0 {
		t.Errorf("global limits default want 0/0/0, got %d/%d/%d",
			got.GlobalRPMLimit, got.GlobalTPMLimit, got.GlobalMaxParallelRequests)
	}
}

// TestSettingsQuotaUnit 覆盖 quota_unit 的读取、切换守卫、同请求校验与审计记录。
func TestSettingsQuotaUnit(t *testing.T) {
	const (
		tokenRule = `[{"mode":"day","limit":10}]`
		costRule  = `[{"mode":"day","limit":100,"unit":"cost"}]`
	)

	t.Run("invalid unit rejected", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)

		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit": "money",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; msg != "quota_unit must be token or cost" {
			t.Errorf("error message = %q, want %q", msg, "quota_unit must be token or cost")
		}
		if got := readSettingsQuotaUnit(t, srv, adminToken).QuotaUnit; got != "token" {
			t.Errorf("quota_unit after rejected update want token, got %q", got)
		}
	})

	t.Run("switch without rules and back", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)

		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit": "cost",
		})
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[settingsQuotaUnitResp](t, body); got.QuotaUnit != "cost" {
			t.Errorf("update response quota_unit want cost, got %q", got.QuotaUnit)
		}
		if got := readSettingsQuotaUnit(t, srv, adminToken).QuotaUnit; got != "cost" {
			t.Errorf("read-back quota_unit want cost, got %q", got)
		}

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit": "token",
		})
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[settingsQuotaUnitResp](t, body); got.QuotaUnit != "token" {
			t.Errorf("update response quota_unit want token, got %q", got.QuotaUnit)
		}
	})

	t.Run("blocked by user rules", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username":          "quota-user",
			"token_quota_rules": tokenRule,
			"email":             "quota-user@example.com",
			"password":          "secret123",
		})
		assertStatus(t, status, http.StatusCreated, body)

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit": "cost",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		const want = "quota_unit cannot be changed while quota rules exist in users.token_quota_rules"
		if msg := decodeError(t, body).Error.Message; msg != want {
			t.Errorf("error message = %q, want %q", msg, want)
		}
		got := readSettingsQuotaUnit(t, srv, adminToken)
		if got.QuotaUnit != "token" {
			t.Errorf("quota_unit after blocked switch want token, got %q", got.QuotaUnit)
		}
	})

	t.Run("blocked by limit -1 rule", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username":          "unlimited-user",
			"token_quota_rules": `[{"mode":"day","limit":-1}]`,
			"email":             "unlimited-user@example.com",
			"password":          "secret123",
		})
		assertStatus(t, status, http.StatusCreated, body)

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit": "cost",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		const want = "quota_unit cannot be changed while quota rules exist in users.token_quota_rules"
		if msg := decodeError(t, body).Error.Message; msg != want {
			t.Errorf("error message = %q, want %q", msg, want)
		}
		if got := readSettingsQuotaUnit(t, srv, adminToken).QuotaUnit; got != "token" {
			t.Errorf("quota_unit after blocked switch want token, got %q", got)
		}
	})

	t.Run("blocked scopes sorted and joined", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPost, "/admin/user-groups", adminToken, map[string]any{
			"name":              "quota-group",
			"token_quota_rules": tokenRule,
		})
		assertStatus(t, status, http.StatusCreated, body)
		status, body = doRequest(t, srv, http.MethodPost, "/admin/users", adminToken, map[string]any{
			"username":          "quota-user-two",
			"token_quota_rules": tokenRule,
			"email":             "quota-user-two@example.com",
			"password":          "secret123",
		})
		assertStatus(t, status, http.StatusCreated, body)

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit": "cost",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		const want = "quota_unit cannot be changed while quota rules exist in user_groups.token_quota_rules, users.token_quota_rules"
		if msg := decodeError(t, body).Error.Message; msg != want {
			t.Errorf("error message = %q, want %q", msg, want)
		}
	})

	t.Run("no quota_unit does not trigger guard", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"default_token_quota_rules": tokenRule,
		})
		assertStatus(t, status, http.StatusOK, body)

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"user_key_limit": 3,
		})
		assertStatus(t, status, http.StatusOK, body)
		got := readSettingsQuotaUnit(t, srv, adminToken)
		if got.QuotaUnit != "token" {
			t.Errorf("quota_unit want token, got %q", got.QuotaUnit)
		}
		if got.DefaultTokenQuotaRules != tokenRule {
			t.Errorf("default_token_quota_rules want %q, got %q", tokenRule, got.DefaultTokenQuotaRules)
		}
	})

	t.Run("legacy empty unit without quota_unit does not trigger guard", func(t *testing.T) {
		srv, store, adminToken := newAdminServer(t)
		if _, err := store.GetSettings(context.Background()); err != nil {
			t.Fatalf("ensure settings row: %v", err)
		}
		if _, err := store.UpdateSettings(context.Background(), map[string]any{"quota_unit": ""}); err != nil {
			t.Fatalf("reset quota_unit to empty: %v", err)
		}
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"default_token_quota_rules": tokenRule,
		})
		assertStatus(t, status, http.StatusOK, body)

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"user_key_limit": 3,
		})
		assertStatus(t, status, http.StatusOK, body)
		if got := readSettingsQuotaUnit(t, srv, adminToken).QuotaUnit; got != "token" {
			t.Errorf("quota_unit fallback want token, got %q", got)
		}
	})

	t.Run("same request clears settings rules and switches", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"default_token_quota_rules": tokenRule,
		})
		assertStatus(t, status, http.StatusOK, body)

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit":                "cost",
			"default_token_quota_rules": "[]",
		})
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[settingsQuotaUnitResp](t, body)
		if got.QuotaUnit != "cost" || got.DefaultTokenQuotaRules != "[]" {
			t.Errorf("want quota_unit cost and default rules [], got %q / %q", got.QuotaUnit, got.DefaultTokenQuotaRules)
		}
		if back := readSettingsQuotaUnit(t, srv, adminToken); back.QuotaUnit != "cost" || back.DefaultTokenQuotaRules != "[]" {
			t.Errorf("read-back want quota_unit cost and default rules [], got %q / %q", back.QuotaUnit, back.DefaultTokenQuotaRules)
		}
	})

	t.Run("same request switch and new cost rules", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit":               "cost",
			"global_token_quota_rules": costRule,
		})
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[settingsQuotaUnitResp](t, body)
		if got.QuotaUnit != "cost" || got.GlobalTokenQuotaRules != costRule {
			t.Errorf("want quota_unit cost and global cost rules %q, got %q / %q", costRule, got.QuotaUnit, got.GlobalTokenQuotaRules)
		}
		back := readSettingsQuotaUnit(t, srv, adminToken)
		if back.QuotaUnit != "cost" || back.GlobalTokenQuotaRules != costRule {
			t.Errorf("read-back want quota_unit cost and global cost rules %q, got %q / %q", costRule, back.QuotaUnit, back.GlobalTokenQuotaRules)
		}
	})

	t.Run("same request switch with old unit rules rejected", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit":                "cost",
			"default_token_quota_rules": tokenRule,
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, "does not match quota_unit") {
			t.Errorf("error message = %q, want containing %q", msg, "does not match quota_unit")
		}
		back := readSettingsQuotaUnit(t, srv, adminToken)
		if back.QuotaUnit != "token" || back.DefaultTokenQuotaRules != "[]" {
			t.Errorf("rejected switch should not update anything, got quota_unit %q / rules %q", back.QuotaUnit, back.DefaultTokenQuotaRules)
		}
	})

	t.Run("cost set rejects token rules without quota_unit", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit": "cost",
		})
		assertStatus(t, status, http.StatusOK, body)

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"default_token_quota_rules": tokenRule,
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		back := readSettingsQuotaUnit(t, srv, adminToken)
		if back.QuotaUnit != "cost" || back.DefaultTokenQuotaRules != "[]" {
			t.Errorf("rejected token rules should not update anything, got quota_unit %q / rules %q", back.QuotaUnit, back.DefaultTokenQuotaRules)
		}
	})

	t.Run("provided settings rules are ignored but unprovided existing rules block", func(t *testing.T) {
		srv, _, adminToken := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"default_token_quota_rules": tokenRule,
		})
		assertStatus(t, status, http.StatusOK, body)
		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"global_token_quota_rules": tokenRule,
		})
		assertStatus(t, status, http.StatusOK, body)

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit":                "cost",
			"default_token_quota_rules": "[]",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		const want = "quota_unit cannot be changed while quota rules exist in settings.global_token_quota_rules"
		if msg := decodeError(t, body).Error.Message; msg != want {
			t.Errorf("error message = %q, want %q", msg, want)
		}
		back := readSettingsQuotaUnit(t, srv, adminToken)
		if back.QuotaUnit != "token" || back.DefaultTokenQuotaRules != tokenRule || back.GlobalTokenQuotaRules != tokenRule {
			t.Errorf("blocked switch should not update anything, got %+v", back)
		}

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit":                "cost",
			"default_token_quota_rules": "[]",
			"global_token_quota_rules":  "[]",
		})
		assertStatus(t, status, http.StatusOK, body)
		back = readSettingsQuotaUnit(t, srv, adminToken)
		if back.QuotaUnit != "cost" || back.DefaultTokenQuotaRules != "[]" || back.GlobalTokenQuotaRules != "[]" {
			t.Errorf("want quota_unit cost and both rules cleared, got %+v", back)
		}
	})

	t.Run("audit records quota_unit change", func(t *testing.T) {
		srv, store, adminToken := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"quota_unit": "cost",
		})
		assertStatus(t, status, http.StatusOK, body)

		rows := loadAuditRows(t, store, model.AdminAuditLogFilter{
			Action:       "update",
			ResourceType: "settings",
		})
		if len(rows) == 0 {
			t.Fatalf("missing settings audit row")
		}
		change := auditChangeByField(t, decodeAuditChanges(t, rows[0]), "quota_unit")
		if change["before"] != "token" || change["after"] != "cost" {
			t.Errorf("quota_unit audit change = %+v, want before=token after=cost", change)
		}
	})
}

// TestUpdateSettings_HierarchyLimits 覆盖全站 RPM/TPM/并发上限的更新回显、回读、清零与负值拒绝。
func TestUpdateSettings_HierarchyLimits(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)

	status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
		"global_rpm_limit":             60,
		"global_tpm_limit":             60000,
		"global_max_parallel_requests": 8,
	})
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[settingsResp](t, body)
	if got.GlobalRPMLimit != 60 || got.GlobalTPMLimit != 60000 || got.GlobalMaxParallelRequests != 8 {
		t.Fatalf("update response want (60, 60000, 8), got (%d, %d, %d)",
			got.GlobalRPMLimit, got.GlobalTPMLimit, got.GlobalMaxParallelRequests)
	}

	status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	got = mustDecode[settingsResp](t, body)
	if got.GlobalRPMLimit != 60 || got.GlobalTPMLimit != 60000 || got.GlobalMaxParallelRequests != 8 {
		t.Fatalf("read-back want (60, 60000, 8), got (%d, %d, %d)",
			got.GlobalRPMLimit, got.GlobalTPMLimit, got.GlobalMaxParallelRequests)
	}
	if got.GlobalQuotaScope != "site" {
		t.Errorf("read-back global_quota_scope want site, got %q", got.GlobalQuotaScope)
	}

	t.Run("zero means unlimited", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"global_rpm_limit":             0,
			"global_tpm_limit":             0,
			"global_max_parallel_requests": 0,
		})
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[settingsResp](t, body)
		if got.GlobalRPMLimit != 0 || got.GlobalTPMLimit != 0 || got.GlobalMaxParallelRequests != 0 {
			t.Fatalf("zero update want 0/0/0, got %d/%d/%d",
				got.GlobalRPMLimit, got.GlobalTPMLimit, got.GlobalMaxParallelRequests)
		}
	})

	for _, field := range []string{
		"global_rpm_limit",
		"global_tpm_limit",
		"global_max_parallel_requests",
	} {
		t.Run("negative "+field, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
				field: -1,
			})
			assertStatus(t, status, http.StatusBadRequest, body)
			if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, field) {
				t.Errorf("error = %q, want containing %q", msg, field)
			}
		})
	}
}

// TestUpdateSettings_Partial 覆盖局部更新：只改传入字段，其余保持。
func TestUpdateSettings_Partial(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)
	const rules = `[{"mode":"day","limit":2000000}]`

	status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
		"default_token_quota_rules": rules,
	})
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[settingsResp](t, body)
	if got.DefaultTokenQuotaRules != rules {
		t.Errorf("default_token_quota_rules want %q, got %q", rules, got.DefaultTokenQuotaRules)
	}
	if got.GlobalTokenQuotaRules != "[]" || got.GlobalQuotaScope != "site" {
		t.Errorf("unset fields should not change, got %+v", got)
	}

	t.Run("switch scope", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"global_quota_scope": "group",
		})
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[settingsResp](t, body); got.GlobalQuotaScope != "group" {
			t.Errorf("global_quota_scope want group, got %q", got.GlobalQuotaScope)
		}
	})

	t.Run("read back persisted value", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[settingsResp](t, body)
		if got.DefaultTokenQuotaRules != rules {
			t.Errorf("read-back default_token_quota_rules want %q, got %q", rules, got.DefaultTokenQuotaRules)
		}
		if got.GlobalQuotaScope != "group" {
			t.Errorf("read-back global_quota_scope want group, got %q", got.GlobalQuotaScope)
		}
	})
}

// TestUpdateSettings_Validation 覆盖配额规则格式轻校验与作用域枚举校验。
func TestUpdateSettings_Validation(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)

	invalidRules := []string{"not-json", "{}", "null", `""`, ""}
	for _, raw := range invalidRules {
		t.Run("invalid rule "+raw, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
				"default_token_quota_rules": raw,
			})
			assertStatus(t, status, http.StatusBadRequest, body)
		})
	}

	t.Run("invalid scope", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"global_quota_scope": "global",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
	})

	t.Run("empty object does not error", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{})
		assertStatus(t, status, http.StatusOK, body)
	})
}

// TestUpdateSettings_RuleValidation 覆盖配额规则深度校验与规范化：
// 重复 mode / limit<-1 / 非法 mode / 非法 refresh → 400；custom 缺 start 自动填充锚点后落库。
func TestUpdateSettings_RuleValidation(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)

	invalid := []string{
		`[{"mode":"day","limit":1},{"mode":"day","limit":2}]`,
		`[{"mode":"day","limit":-2}]`,
		`[{"mode":"week","limit":1}]`,
		`[{"mode":"custom","limit":1,"refresh":"hourly"}]`,
		`[{"mode":"custom","limit":1,"start":200,"end":100}]`,
	}
	for _, raw := range invalid {
		t.Run("invalid rule "+raw, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
				"default_token_quota_rules": raw,
			})
			assertStatus(t, status, http.StatusBadRequest, body)
		})
	}

	t.Run("custom anchor auto-filled and normalized", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"default_token_quota_rules": `[{"mode":"custom","limit":100}]`,
		})
		assertStatus(t, status, http.StatusOK, body)

		var rules []struct {
			Mode    string `json:"mode"`
			Limit   int    `json:"limit"`
			Start   *int64 `json:"start"`
			Refresh string `json:"refresh"`
		}
		got := mustDecode[settingsResp](t, body)
		if err := json.Unmarshal([]byte(got.DefaultTokenQuotaRules), &rules); err != nil {
			t.Fatalf("decode persisted rules: %v, rules: %s", err, got.DefaultTokenQuotaRules)
		}
		if len(rules) != 1 || rules[0].Mode != "custom" || rules[0].Limit != 100 ||
			rules[0].Start == nil || rules[0].Refresh != "none" {
			t.Errorf("custom rule should fill in start and refresh=none, got %s", got.DefaultTokenQuotaRules)
		}
	})

	t.Run("global rules empty array means explicitly unlimited", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"global_token_quota_rules": "[]",
		})
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[settingsResp](t, body); got.GlobalTokenQuotaRules != "[]" {
			t.Errorf("global_token_quota_rules want [], got %q", got.GlobalTokenQuotaRules)
		}
	})

	t.Run("empty string explicitly rejected", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", adminToken, map[string]any{
			"global_token_quota_rules": "",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
	})
}
