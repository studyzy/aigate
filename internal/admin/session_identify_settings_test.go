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

// TestSettingsSessionRulesRoundTrip 覆盖 session_identify_rules 的读取、部分更新、显式清空、
// 非法输入拒绝、审计与受限视图排除。
func TestSettingsSessionRulesRoundTrip(t *testing.T) {
	srv, store, token, eng := newAgentUAServer(t)
	ctx := context.Background()

	getSettings := func() map[string]any {
		t.Helper()
		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		return mustDecode[map[string]any](t, body)
	}
	sessionRulesOf := func(m map[string]any) []any {
		t.Helper()
		raw, ok := m["session_identify_rules"].([]any)
		if !ok {
			t.Fatalf("session_identify_rules is not an array: %T", m["session_identify_rules"])
		}
		return raw
	}

	// 1. 初始为引擎种子写入的默认规则，含 opencode 会话头与父会话头。
	initialRules := sessionRulesOf(getSettings())
	if len(initialRules) == 0 {
		t.Fatal("initial session_identify_rules is empty")
	}
	tfoundSession, foundParent := false, false
	for _, raw := range initialRules {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("initial session_identify_rules item is not an object: %T", raw)
		}
		if item["agent"] == "opencode" && item["header"] == "X-Opencode-Session-Id" {
			tfoundSession = true
		}
		if item["parent_header"] == "X-Opencode-Parent-Session-Id" {
			foundParent = true
		}
	}
	if !tfoundSession || !foundParent {
		t.Fatalf("initial rules missing opencode session/parent headers: %+v", initialRules)
	}

	// 其它字段若有 baseline 值，更新会话规则时不得被改动。
	status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"platform_currency": "EUR",
	})
	assertStatus(t, status, http.StatusOK, body)
	if got := getSettings()["platform_currency"]; got != "EUR" {
		t.Fatalf("precondition: platform_currency = %v, want EUR", got)
	}

	// 2. PUT 单条规则：响应与随后 GET 均为该单条，其它字段保持原值，Reload 生效。
	const customHeader = "x-custom-session"
	const customParentHeader = "x-custom-parent"
	single := map[string]any{
		"agent":         "opencode",
		"header":        customHeader,
		"parent_header": customParentHeader,
	}
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"session_identify_rules": []any{single},
	})
	assertStatus(t, status, http.StatusOK, body)
	assertSingleRule := func(step string, rules []any) {
		t.Helper()
		if len(rules) != 1 {
			t.Fatalf("%s: session_identify_rules length = %d, want 1: %+v", step, len(rules), rules)
		}
		item, ok := rules[0].(map[string]any)
		if !ok {
			t.Fatalf("%s: session_identify_rules[0] is not an object: %T", step, rules[0])
		}
		if item["agent"] != "opencode" || item["header"] != "X-Custom-Session" || item["parent_header"] != "X-Custom-Parent" {
			t.Errorf("%s: session_identify_rules[0] = %+v, want opencode/X-Custom-Session/X-Custom-Parent", step, item)
		}
	}
	putResp := mustDecode[map[string]any](t, body)
	assertSingleRule("PUT response", sessionRulesOf(putResp))
	if got := putResp["platform_currency"]; got != "EUR" {
		t.Errorf("PUT response platform_currency = %v, want EUR preserved", got)
	}
	afterSingle := getSettings()
	assertSingleRule("GET after PUT", sessionRulesOf(afterSingle))
	if got := afterSingle["platform_currency"]; got != "EUR" {
		t.Errorf("GET platform_currency = %v, want EUR preserved", got)
	}
	headerValue := func(name string) string {
		switch strings.ToLower(name) {
		case customHeader:
			return "ses_custom"
		case customParentHeader:
			return "ses_parent"
		}
		return ""
	}
	if got := eng.ResolveSessionID("opencode", headerValue); got != "ses_custom" {
		t.Errorf("ResolveSessionID = %q, want ses_custom", got)
	}
	if got := eng.ResolveParentSessionID("opencode", headerValue); got != "ses_parent" {
		t.Errorf("ResolveParentSessionID = %q, want ses_parent", got)
	}

	// 3. 只 PUT 其它字段时会话规则保持不变。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"quota_unit": "token",
	})
	assertStatus(t, status, http.StatusOK, body)
	assertSingleRule("GET after unrelated PUT", sessionRulesOf(getSettings()))

	// 4. 非法输入全部 400，错误前缀 session_identify_rules，且库中规则未被改写。
	stBefore, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if stBefore.SessionIdentifyRules == "" {
		t.Fatal("precondition: stored session_identify_rules is empty, want single rule persisted")
	}
	invalidCases := []struct {
		name string
		raw  string
	}{
		{"explicit null", `{"session_identify_rules":null} `},
		{"non-array object", `{"session_identify_rules":{}} `},
		{"unknown field", `{"session_identify_rules":[{"header":"x-session-id","bogus":1}]} `},
		{"non-canonical agent", `{"session_identify_rules":[{"agent":"OpenCode","header":"x-session-id"}]} `},
		{"missing header and parent", `{"session_identify_rules":[{"agent":"opencode"}]} `},
		{"invalid parent header", `{"session_identify_rules":[{"parent_header":"bad header"}]} `},
		{"credential header", `{"session_identify_rules":[{"header":"Authorization"}]} `},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := doRawRequest(t, srv, http.MethodPut, "/admin/settings", token, strings.TrimSpace(tc.raw))
			assertStatus(t, status, http.StatusBadRequest, body)
			if msg := decodeError(t, body).Error.Message; !strings.HasPrefix(msg, "session_identify_rules") {
				t.Errorf("error message = %q, want prefix session_identify_rules", msg)
			}
			stAfter, err := store.GetSettings(ctx)
			if err != nil {
				t.Fatalf("GetSettings: %v", err)
			}
			if stAfter.SessionIdentifyRules != stBefore.SessionIdentifyRules {
				t.Errorf("rejected update rewrote stored rules: got %q, want %q",
					stAfter.SessionIdentifyRules, stBefore.SessionIdentifyRules)
			}
			assertSingleRule("GET after rejected PUT", sessionRulesOf(getSettings()))
		})
	}

	// 5. 直接写 Store 设置，再经 PUT 改写：审计列表中出现 session_identify_rules 字段差异。
	const directRaw = `[{"agent":"dsh","header":"x-direct-session","parent_header":"x-direct-parent"}]`
	if _, err := store.UpdateSettings(ctx, map[string]any{"session_identify_rules": directRaw}); err != nil {
		t.Fatalf("direct UpdateSettings: %v", err)
	}
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"session_identify_rules": []any{single},
	})
	assertStatus(t, status, http.StatusOK, body)
	rows := loadAuditRows(t, store, model.AdminAuditLogFilter{Action: "update", ResourceType: "settings"})
	if len(rows) == 0 {
		t.Fatal("expected settings audit rows after session_identify_rules update")
	}
	change := auditChangeByField(t, decodeAuditChanges(t, rows[0]), "session_identify_rules")
	beforeStr, _ := change["before"].(string)
	afterStr, _ := change["after"].(string)
	if !strings.Contains(beforeStr, `"dsh"`) {
		t.Errorf("audit before = %q, want direct-written dsh rules", beforeStr)
	}
	if !strings.Contains(afterStr, `"opencode"`) {
		t.Errorf("audit after = %q, want updated opencode rules", afterStr)
	}

	// 6. PUT 空数组显式清空：GET 为 [] 且引擎不再解析会话头。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"session_identify_rules": []any{},
	})
	assertStatus(t, status, http.StatusOK, body)
	if resp := mustDecode[map[string]any](t, body); len(sessionRulesOf(resp)) != 0 {
		t.Errorf("PUT [] response session_identify_rules = %+v, want empty array", resp["session_identify_rules"])
	}
	if rules := sessionRulesOf(getSettings()); len(rules) != 0 {
		t.Errorf("GET after clear session_identify_rules = %+v, want empty array", rules)
	}
	if got := eng.ResolveSessionID("opencode", headerValue); got != "" {
		t.Errorf("ResolveSessionID after clear = %q, want empty", got)
	}
	if got := eng.ResolveParentSessionID("opencode", headerValue); got != "" {
		t.Errorf("ResolveParentSessionID after clear = %q, want empty", got)
	}

	// 7. group_admin 受限视图不含 session_identify_rules。
	_, gaToken := seedUser(t, store, "ga", model.RoleGroupAdmin, true)
	status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", gaToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	var scoped map[string]json.RawMessage
	if err := json.Unmarshal(body, &scoped); err != nil {
		t.Fatalf("decode scoped settings: %v", err)
	}
	if _, ok := scoped["session_identify_rules"]; ok {
		t.Errorf("group_admin scoped settings must not expose session_identify_rules: %s", body)
	}
}
