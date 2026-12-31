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
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// TestSettingsWorkdirRulesRoundTrip 覆盖 agent_workdir_rules 的读取、部分更新、显式清空、
// 非法输入拒绝、审计与受限视图排除。
func TestSettingsWorkdirRulesRoundTrip(t *testing.T) {
	t.Parallel()

	srv, store, token, eng := newAgentUAServer(t)
	ctx := context.Background()

	getSettings := func() map[string]any {
		t.Helper()
		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		return mustDecode[map[string]any](t, body)
	}
	workdirRulesOf := func(m map[string]any) []any {
		t.Helper()
		raw, ok := m["agent_workdir_rules"].([]any)
		if !ok {
			t.Fatalf("agent_workdir_rules is not an array: %T", m["agent_workdir_rules"])
		}
		return raw
	}

	// 1. 初始为引擎种子写入的 3 条默认规则（codex/kilo-code/dsh）。
	initial := getSettings()
	initialRules := workdirRulesOf(initial)
	if len(initialRules) != 3 {
		t.Fatalf("initial agent_workdir_rules length = %d, want 3: %+v", len(initialRules), initialRules)
	}
	wantAgents := []string{"codex", "kilo-code", "dsh"}
	for i, want := range wantAgents {
		item, ok := initialRules[i].(map[string]any)
		if !ok {
			t.Fatalf("initial agent_workdir_rules[%d] is not an object: %T", i, initialRules[i])
		}
		if item["agent"] != want {
			t.Errorf("initial agent_workdir_rules[%d].agent = %v, want %q", i, item["agent"], want)
		}
		if pattern, _ := item["pattern"].(string); pattern == "" {
			t.Errorf("initial agent_workdir_rules[%d].pattern is empty", i)
		}
	}

	// 其它字段若有 baseline 值，更新工作目录规则时不得被改动。
	status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"platform_currency": "EUR",
	})
	assertStatus(t, status, http.StatusOK, body)
	if got := getSettings()["platform_currency"]; got != "EUR" {
		t.Fatalf("precondition: platform_currency = %v, want EUR", got)
	}

	// 2. PUT 单条规则：响应与随后 GET 均为该单条，其它字段保持原值。
	const customPattern = `<cwd>([^<]+)</cwd>`
	single := map[string]any{"agent": "codex", "pattern": customPattern}
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"agent_workdir_rules": []any{single},
	})
	assertStatus(t, status, http.StatusOK, body)
	assertSingleRule := func(step string, rules []any) {
		t.Helper()
		if len(rules) != 1 {
			t.Fatalf("%s: agent_workdir_rules length = %d, want 1: %+v", step, len(rules), rules)
		}
		item, ok := rules[0].(map[string]any)
		if !ok {
			t.Fatalf("%s: agent_workdir_rules[0] is not an object: %T", step, rules[0])
		}
		if item["agent"] != "codex" || item["pattern"] != customPattern {
			t.Errorf("%s: agent_workdir_rules[0] = %+v, want agent=codex pattern=%q", step, item, customPattern)
		}
	}
	putResp := mustDecode[map[string]any](t, body)
	assertSingleRule("PUT response", workdirRulesOf(putResp))
	if got := putResp["platform_currency"]; got != "EUR" {
		t.Errorf("PUT response platform_currency = %v, want EUR preserved", got)
	}
	afterSingle := getSettings()
	assertSingleRule("GET after PUT", workdirRulesOf(afterSingle))
	if got := afterSingle["platform_currency"]; got != "EUR" {
		t.Errorf("GET platform_currency = %v, want EUR preserved", got)
	}
	// Reload 已生效：新规则可被引擎用于抽取。
	if got := eng.ExtractWorkdir("codex", "<cwd>/tmp</cwd>"); got != "/tmp" {
		t.Errorf("ExtractWorkdir(codex, <cwd>/tmp</cwd>) = %q, want /tmp", got)
	}

	// 3. 只 PUT 其它字段时工作目录规则保持不变。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"quota_unit": "token",
	})
	assertStatus(t, status, http.StatusOK, body)
	assertSingleRule("GET after unrelated PUT", workdirRulesOf(getSettings()))

	// 4. 非法输入全部 400，错误前缀 agent_workdir_rules，且库中规则未被改写。
	stBefore, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if stBefore.AgentWorkdirRules == "" {
		t.Fatal("precondition: stored agent_workdir_rules is empty, want single rule persisted")
	}
	invalidCases := []struct {
		name string
		raw  string
	}{
		{"explicit null", `{"agent_workdir_rules":null}`},
		{"non-array object", `{"agent_workdir_rules":{}}`},
		{"unknown field", `{"agent_workdir_rules":[{"agent":"codex","pattern":"(x)","bogus":1}]}`},
		{"non-canonical agent", `{"agent_workdir_rules":[{"agent":"Codex","pattern":"(x)"}]}`},
		{"pattern without capture group", `{"agent_workdir_rules":[{"agent":"codex","pattern":"[^x]+"}]}`},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := doRawRequest(t, srv, http.MethodPut, "/admin/settings", token, tc.raw)
			assertStatus(t, status, http.StatusBadRequest, body)
			if msg := decodeError(t, body).Error.Message; !strings.HasPrefix(msg, "agent_workdir_rules") {
				t.Errorf("error message = %q, want prefix agent_workdir_rules", msg)
			}
			stAfter, err := store.GetSettings(ctx)
			if err != nil {
				t.Fatalf("GetSettings: %v", err)
			}
			if stAfter.AgentWorkdirRules != stBefore.AgentWorkdirRules {
				t.Errorf("rejected update rewrote stored rules: got %q, want %q",
					stAfter.AgentWorkdirRules, stBefore.AgentWorkdirRules)
			}
			assertSingleRule("GET after rejected PUT", workdirRulesOf(getSettings()))
		})
	}

	// 5. 直接写 Store 设置，再经 PUT 改写：审计列表中出现 agent_workdir_rules 字段差异。
	const directRaw = `[{"agent":"dsh","pattern":"DSH: ([^ ]+)"}]`
	if _, err := store.UpdateSettings(ctx, map[string]any{"agent_workdir_rules": directRaw}); err != nil {
		t.Fatalf("direct UpdateSettings: %v", err)
	}
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"agent_workdir_rules": []any{single},
	})
	assertStatus(t, status, http.StatusOK, body)
	rows := loadAuditRows(t, store, model.AdminAuditLogFilter{Action: "update", ResourceType: "settings"})
	if len(rows) == 0 {
		t.Fatal("expected settings audit rows after agent_workdir_rules update")
	}
	change := auditChangeByField(t, decodeAuditChanges(t, rows[0]), "agent_workdir_rules")
	beforeStr, _ := change["before"].(string)
	afterStr, _ := change["after"].(string)
	if !strings.Contains(beforeStr, `"dsh"`) {
		t.Errorf("audit before = %q, want direct-written dsh rules", beforeStr)
	}
	if !strings.Contains(afterStr, `"codex"`) {
		t.Errorf("audit after = %q, want updated codex rules", afterStr)
	}

	// 6. PUT 空数组显式清空：GET 为 [] 且引擎不再抽到目录。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"agent_workdir_rules": []any{},
	})
	assertStatus(t, status, http.StatusOK, body)
	if resp := mustDecode[map[string]any](t, body); len(workdirRulesOf(resp)) != 0 {
		t.Errorf("PUT [] response agent_workdir_rules = %+v, want empty array", resp["agent_workdir_rules"])
	}
	cleared := getSettings()
	if rules := workdirRulesOf(cleared); len(rules) != 0 {
		t.Errorf("GET after clear agent_workdir_rules = %+v, want empty array", rules)
	}
	if got := eng.ExtractWorkdir("codex", "<cwd>/x</cwd>"); got != "" {
		t.Errorf("ExtractWorkdir after clear = %q, want empty", got)
	}

	// 7. group_admin 受限视图不含 agent_workdir_rules。
	_, gaToken := seedUser(t, store, "ga", model.RoleGroupAdmin, true)
	status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", gaToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	var scoped map[string]json.RawMessage
	if err := json.Unmarshal(body, &scoped); err != nil {
		t.Fatalf("decode scoped settings: %v", err)
	}
	if _, ok := scoped["agent_workdir_rules"]; ok {
		t.Errorf("group_admin scoped settings must not expose agent_workdir_rules: %s", body)
	}
}
