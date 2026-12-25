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

	"aigate/internal/admin"
	"aigate/internal/agentua"
	"aigate/internal/billing"
	"aigate/internal/model"
)

// newAgentUAServer 装配带真实 User-Agent 规范化规则引擎的管理面服务：
// 引擎在构造时同步 Start（写入初始规则并启动后台 TTL 刷新），并预置管理员。
func newAgentUAServer(t *testing.T) (*httptest.Server, *model.Store, string, *agentua.Engine) {
	t.Helper()
	store := newTestStore(t)
	eng := agentua.NewEngine(store)
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("start agent ua engine: %v", err)
	}
	t.Cleanup(eng.Stop)
	mux := http.NewServeMux()
	admin.Register(mux, store, billing.NewStoreSource(store), nil, nil, nil, nil, nil, eng)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, token := seedAdmin(t, store)
	return srv, store, token, eng
}

// TestGetSettings_Defaults 覆盖首次读取返回默认值并落库单例。
func TestGetSettings_Defaults(t *testing.T) {
	srv, _, adminToken := newAdminServer(t)

	status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[settingsResp](t, body)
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
	if got.AgentUARules == nil || len(got.AgentUARules) != 0 {
		t.Errorf("agent_ua_rules default want empty array, got %+v", got.AgentUARules)
	}
	if !strings.Contains(string(body), `"agent_ua_rules":[]`) {
		t.Errorf("agent_ua_rules must encode as empty array, body: %s", body)
	}
}

// TestSettingsAgentUARulesValidation 覆盖规则字段的严格校验：
// 非数组、非法正则、捕获组与固定名约束、非规范名、未知字段全部 400，且失败不部分落库。
func TestSettingsAgentUARulesValidation(t *testing.T) {
	srv, _, token, _ := newAgentUAServer(t)

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"object is not an array", `{"agent_ua_rules":{}}`, "agent_ua_rules must be a JSON array"},
		{"null is not an array", `{"agent_ua_rules":null}`, "agent_ua_rules must be a JSON array"},
		{"invalid regexp", `{"agent_ua_rules":[{"pattern":"("}]}`, "agent_ua_rules[0].pattern is not a valid regular expression"},
		{"capture rule without capture", `{"agent_ua_rules":[{"pattern":"^a"}]}`, "a rule without name must contain exactly one capture group"},
		{"fixed name with capture", `{"agent_ua_rules":[{"pattern":"^(a)","name":"x"}]}`, "a rule with a fixed name must not contain capture groups"},
		{"non-canonical name", `{"agent_ua_rules":[{"pattern":"^a","name":"X"}]}`, "agent_ua_rules[0].name must be a canonical agent name"},
		{"unknown field", `{"agent_ua_rules":[{"pattern":"^(a)","bogus":1}]}`, "unknown field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := doRawRequest(t, srv, http.MethodPut, "/admin/settings", token, tc.raw)
			assertStatus(t, status, http.StatusBadRequest, body)
			if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, tc.want) {
				t.Errorf("error = %q, want containing %q", msg, tc.want)
			}
		})
	}

	t.Run("invalid update does not partially persist", func(t *testing.T) {
		status, body := doRawRequest(t, srv, http.MethodPut, "/admin/settings", token,
			`{"agent_ua_rules":[{"pattern":"^Keep/","name":"keep-me"}]}`)
		assertStatus(t, status, http.StatusOK, body)
		status, body = doRawRequest(t, srv, http.MethodPut, "/admin/settings", token, `{"agent_ua_rules":{}}`)
		assertStatus(t, status, http.StatusBadRequest, body)

		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[settingsResp](t, body)
		if len(got.AgentUARules) != 1 ||
			got.AgentUARules[0] != (agentua.Rule{Pattern: "^Keep/", Name: "keep-me"}) {
			t.Errorf("agent_ua_rules after rejected update want previous set, got %+v", got.AgentUARules)
		}
	})
}

// TestSettingsAgentUARulesRoundTripAndReload 覆盖规则初始化、写入回显、写后同步重载，
// 其他字段局部更新不影响规则，以及显式清空后规则不再命中。
func TestSettingsAgentUARulesRoundTripAndReload(t *testing.T) {
	srv, _, token, eng := newAgentUAServer(t)

	status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	initial := mustDecode[settingsResp](t, body)
	if len(initial.AgentUARules) == 0 {
		t.Fatalf("initial agent_ua_rules must be seeded, got %+v", initial.AgentUARules)
	}
	foundCodex := false
	for _, rule := range initial.AgentUARules {
		if rule.Name == "" && strings.Contains(strings.ToLower(rule.Pattern), "codex") {
			foundCodex = true
			break
		}
	}
	if !foundCodex {
		t.Fatalf("initial agent_ua_rules must contain a codex capture rule, got %+v", initial.AgentUARules)
	}

	status, body = doRawRequest(t, srv, http.MethodPut, "/admin/settings", token,
		`{"agent_ua_rules":[{"pattern":"^MyTool/","name":"my-tool"},{"pattern":"^(codex)"}]}`)
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[settingsResp](t, body)
	if len(got.AgentUARules) != 2 ||
		got.AgentUARules[0] != (agentua.Rule{Pattern: "^MyTool/", Name: "my-tool"}) ||
		got.AgentUARules[1] != (agentua.Rule{Pattern: "^(codex)"}) {
		t.Fatalf("agent_ua_rules response = %+v", got.AgentUARules)
	}
	if name := eng.Parse("MyTool/1.0"); name != "my-tool" {
		t.Errorf("Parse(MyTool/1.0) = %q, want my-tool", name)
	}
	if name := eng.Parse("codex_cli/1"); name != "codex" {
		t.Errorf("Parse(codex_cli/1) = %q, want codex", name)
	}

	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"user_key_limit": 7,
	})
	assertStatus(t, status, http.StatusOK, body)
	got = mustDecode[settingsResp](t, body)
	if len(got.AgentUARules) != 2 || got.AgentUARules[0].Name != "my-tool" {
		t.Errorf("unrelated update must keep agent_ua_rules, got %+v", got.AgentUARules)
	}

	status, body = doRawRequest(t, srv, http.MethodPut, "/admin/settings", token, `{"agent_ua_rules":[]}`)
	assertStatus(t, status, http.StatusOK, body)
	got = mustDecode[settingsResp](t, body)
	if got.AgentUARules == nil || len(got.AgentUARules) != 0 {
		t.Errorf("explicit empty rules want [], got %+v", got.AgentUARules)
	}
	if !strings.Contains(string(body), `"agent_ua_rules":[]`) {
		t.Errorf("empty agent_ua_rules must encode as [], body: %s", body)
	}
	if name := eng.Parse("codex_cli/1"); name != "" {
		t.Errorf("Parse(codex_cli/1) after clearing rules = %q, want empty", name)
	}
}

// TestSettingsAgentUARulesAudit 覆盖更新规则时审计记录包含 agent_ua_rules 字段差异。
func TestSettingsAgentUARulesAudit(t *testing.T) {
	srv, _, token, _ := newAgentUAServer(t)

	status, body := doRawRequest(t, srv, http.MethodPut, "/admin/settings", token,
		`{"agent_ua_rules":[{"pattern":"^AuditTool/","name":"audit-tool"}]}`)
	assertStatus(t, status, http.StatusOK, body)

	status, body = doRequest(t, srv, http.MethodGet,
		"/admin/audit-logs?resource_type=settings&action=update&page_size=10", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	resp := mustDecode[auditLogListResp](t, body)
	if len(resp.Logs) == 0 {
		t.Fatalf("no settings audit log found, body: %s", body)
	}
	for _, change := range resp.Logs[0].Changes {
		if change["field"] == "agent_ua_rules" {
			return
		}
	}
	t.Fatalf("agent_ua_rules change not found in logs[0].changes: %+v", resp.Logs[0].Changes)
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
