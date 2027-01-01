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
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/model"
)

func TestSettingsIdentifyRulesRoundTripAndUASubsetShape(t *testing.T) {
	t.Parallel()

	srv, _, token, eng := newAgentUAServer(t)

	getMap := func() map[string]any {
		t.Helper()
		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		return mustDecode[map[string]any](t, body)
	}
	uaSubsetOf := func(m map[string]any) []any {
		t.Helper()
		ua, ok := m["agent_ua_rules"].([]any)
		if !ok {
			t.Fatalf("agent_ua_rules is not an array: %T", m["agent_ua_rules"])
		}
		for i, item := range ua {
			rm, ok := item.(map[string]any)
			if !ok {
				t.Fatalf("agent_ua_rules[%d] is not an object", i)
			}
			if _, ok := rm["source"]; ok {
				t.Errorf("agent_ua_rules[%d] must not contain source key: %v", i, rm)
			}
			if _, ok := rm["header"]; ok {
				t.Errorf("agent_ua_rules[%d] must not contain header key: %v", i, rm)
			}
		}
		return ua
	}

	initial := getMap()
	identifyRaw, ok := initial["agent_identify_rules"].([]any)
	if !ok {
		t.Fatalf("agent_identify_rules is not an array: %T", initial["agent_identify_rules"])
	}
	if len(identifyRaw) != 12 {
		t.Fatalf("initial agent_identify_rules length = %d, want 12", len(identifyRaw))
	}
	if ua := uaSubsetOf(initial); len(ua) != 10 {
		t.Fatalf("initial agent_ua_rules length = %d, want 10", len(ua))
	}

	extra := map[string]any{
		"source":  "header",
		"header":  "X-Agent",
		"pattern": "^abc",
		"name":    "abc-agent",
	}
	updated := append([]any{extra}, identifyRaw...)
	status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"agent_identify_rules": updated,
	})
	assertStatus(t, status, http.StatusOK, body)

	// Parse 仅匹配 User-Agent；自定义头规则经 Identify 验证 Reload 已立即生效。
	got := eng.Identify(agentua.Input{
		HeaderValue: func(name string) string {
			if strings.EqualFold(name, "X-Agent") {
				return "abc"
			}
			return ""
		},
	})
	if got.Name != "abc-agent" || got.RuleIndex != 0 || got.Source != agentua.SourceHeader {
		t.Errorf("Identify(X-Agent: abc) = %+v, want name=abc-agent ruleIndex=0 source=header", got)
	}

	after := getMap()
	afterIdentify, ok := after["agent_identify_rules"].([]any)
	if !ok || len(afterIdentify) != 13 {
		t.Fatalf("after PUT agent_identify_rules length mismatch: %+v", after["agent_identify_rules"])
	}
	firstRule, _ := afterIdentify[0].(map[string]any)
	if firstRule["name"] != "abc-agent" || firstRule["header"] != "X-Agent" {
		t.Errorf("first agent_identify_rules rule = %+v, want name=abc-agent header=X-Agent", firstRule)
	}
	if ua := uaSubsetOf(after); len(ua) != 10 {
		t.Errorf("agent_ua_rules length after X-Agent header rule insert = %d, want 10", len(ua))
	}
}

func TestSettingsLegacyUARulesCompatibility(t *testing.T) {
	t.Parallel()

	t.Run("round trip preserves full order and indices", func(t *testing.T) {
		srv, _, token, _ := newAgentUAServer(t)
		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		before := mustDecode[map[string]any](t, body)
		uaBefore := before["agent_ua_rules"]
		if identifyBefore, ok := before["agent_identify_rules"].([]any); !ok || len(identifyBefore) != 12 {
			t.Fatalf("precondition: initial agent_identify_rules want 12 items, got %+v", before["agent_identify_rules"])
		}

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"agent_ua_rules": uaBefore,
		})
		assertStatus(t, status, http.StatusOK, body)

		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		after := mustDecode[map[string]any](t, body)
		if !reflect.DeepEqual(after["agent_identify_rules"], before["agent_identify_rules"]) {
			t.Errorf("round trip changed agent_identify_rules order/content:\nbefore=%v\nafter=%v",
				before["agent_identify_rules"], after["agent_identify_rules"])
		}
	})

	t.Run("edit one UA rule keeps prompt rules before catch-all", func(t *testing.T) {
		srv, _, token, eng := newAgentUAServer(t)
		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		before := mustDecode[map[string]any](t, body)
		ua := before["agent_ua_rules"].([]any)
		if len(ua) == 0 {
			t.Fatalf("initial agent_ua_rules must be non-empty, got %+v", before["agent_ua_rules"])
		}
		ua0 := ua[0].(map[string]any)
		ua0["pattern"] = "^customcodex"
		ua0["name"] = "customcodex"

		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"agent_ua_rules": ua,
		})
		assertStatus(t, status, http.StatusOK, body)

		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		after := mustDecode[map[string]any](t, body)
		identify := after["agent_identify_rules"].([]any)
		if len(identify) != 12 {
			t.Fatalf("agent_identify_rules length = %d, want 12", len(identify))
		}
		first := identify[0].(map[string]any)
		if first["pattern"] != "^customcodex" || first["name"] != "customcodex" {
			t.Errorf("agent_identify_rules[0] = %+v, want pattern=^customcodex name=customcodex", first)
		}

		openclawIdx, catchAllIdx := -1, -1
		for i, item := range identify {
			m := item.(map[string]any)
			if m["pattern"] == "^You are a personal assistant running inside OpenClaw" {
				openclawIdx = i
			}
			if m["pattern"] == agentua.DefaultCatchAllPattern {
				catchAllIdx = i
			}
		}
		if openclawIdx < 0 || catchAllIdx < 0 || openclawIdx >= catchAllIdx {
			t.Errorf("prompt rule index %d must be before UA catch-all index %d", openclawIdx, catchAllIdx)
		}

		if name := eng.Parse("customcodex/1.0"); name != "customcodex" {
			t.Errorf("Parse(customcodex/1.0) = %q, want customcodex", name)
		}
		res := eng.Identify(agentua.Input{
			HeaderValue: func(name string) string {
				if strings.EqualFold(name, agentua.DefaultHeaderName) {
					return "UnknownUA/1.0"
				}
				return ""
			},
			SystemPrompt: func() string {
				return "You are a personal assistant running inside OpenClaw session"
			},
		})
		if res.Name != "openclaw" {
			t.Errorf("Identify(OpenClaw prompt with unknown UA) name = %q, want openclaw", res.Name)
		}
	})

	t.Run("explicit empty UA rules clears identify rules", func(t *testing.T) {
		srv, _, token, eng := newAgentUAServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"agent_ua_rules": []any{},
		})
		assertStatus(t, status, http.StatusOK, body)

		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[map[string]any](t, body)
		identify, ok := got["agent_identify_rules"].([]any)
		if !ok || len(identify) != 0 {
			t.Errorf("agent_identify_rules after clear = %+v, want empty array", got["agent_identify_rules"])
		}
		res := eng.Identify(agentua.Input{
			SystemPrompt: func() string { return "You are a personal assistant running inside OpenClaw" },
		})
		if res.Name != "" {
			t.Errorf("Identify after clearing rules = %+v, want no match", res)
		}
	})

	t.Run("non-User-Agent rules and invalid regex rejected with legacy prefix", func(t *testing.T) {
		srv, _, token, _ := newAgentUAServer(t)
		cases := []string{
			`{"agent_ua_rules":[{"source":"system_prompt","pattern":"^foo","name":"foo"}]}`,
			`{"agent_ua_rules":[{"source":"header","header":"X-Custom","pattern":"^foo","name":"foo"}]}`,
			`{"agent_ua_rules":[{"pattern":"["}]}`,
		}
		for _, raw := range cases {
			status, body := doRawRequest(t, srv, http.MethodPut, "/admin/settings", token, raw)
			assertStatus(t, status, http.StatusBadRequest, body)
			if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, "agent_ua_rules") {
				t.Errorf("error message = %q, want containing agent_ua_rules (input %s)", msg, raw)
			}
		}

		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[map[string]any](t, body)
		if identify := got["agent_identify_rules"].([]any); len(identify) != 12 {
			t.Errorf("rejected updates must not persist, got %d identify rules", len(identify))
		}
	})

	t.Run("merged rule count exceeding limit rejected without persisting", func(t *testing.T) {
		srv, _, token, _ := newAgentUAServer(t)
		// 先经新字段写入 90 条自定义头规则（非 User-Agent，旧字段合并时会保留），再经旧字段写 15 条 UA 规则，合计 105 > 100。
		// 每条都给独立的小写规范名，避免固定 name 校验干扰条数上限测试。
		customHeaders := make([]map[string]any, 0, 90)
		for i := 0; i < 90; i++ {
			name := "h" + strings.ToLower(string(rune('a'+i%26))) + strings.ToLower(string(rune('a'+i/26)))
			customHeaders = append(customHeaders, map[string]any{
				"source": "header", "header": "X-Custom-" + name, "pattern": "^p" + name, "name": name,
			})
		}
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"agent_identify_rules": customHeaders,
		})
		assertStatus(t, status, http.StatusOK, body)

		uaRules := make([]map[string]any, 0, 15)
		for i := 0; i < 15; i++ {
			name := "u" + strings.ToLower(string(rune('a'+i)))
			uaRules = append(uaRules, map[string]any{"pattern": "^u" + name, "name": name})
		}
		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"agent_ua_rules": uaRules,
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, "agent_ua_rules") {
			t.Errorf("error message = %q, want containing agent_ua_rules", msg)
		}

		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[map[string]any](t, body)
		if identify := got["agent_identify_rules"].([]any); len(identify) != 90 {
			t.Errorf("rejected overflow must not persist, got %d identify rules, want 90", len(identify))
		}
	})

	t.Run("agent_identify_rules takes precedence when both provided", func(t *testing.T) {
		srv, _, token, _ := newAgentUAServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"agent_identify_rules": []any{},
			"agent_ua_rules":       []any{map[string]any{"pattern": "^onlyua", "name": "onlyua"}},
		})
		assertStatus(t, status, http.StatusOK, body)

		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[map[string]any](t, body)
		identify, ok := got["agent_identify_rules"].([]any)
		if !ok || len(identify) != 0 {
			t.Errorf("agent_identify_rules should win over agent_ua_rules, got %+v", got["agent_identify_rules"])
		}
	})
}

func TestSettingsLargeRulesAuditBounded(t *testing.T) {
	t.Parallel()

	srv, store, token, _ := newAgentUAServer(t)
	ctx := context.Background()

	makeLongRules := func(tag string, count int) []map[string]any {
		out := make([]map[string]any, 0, count)
		for i := 0; i < count; i++ {
			out = append(out, map[string]any{
				"pattern": "^" + tag + strings.Repeat("a", 470) + fmt.Sprintf("%03d", i),
				"name":    fmt.Sprintf("agent%d", i),
			})
		}
		return out
	}

	// 先写入 95 条长正则（序列化约 49KB），再改写为另一组 95 条长正则，
	// 使第二次 PUT 的 before 与 after 原始 JSON 都 >20KB。
	rulesV1 := makeLongRules("v1", 95)
	status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"agent_identify_rules": rulesV1,
	})
	assertStatus(t, status, http.StatusOK, body)
	st1, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if len(st1.AgentIdentifyRules) <= 20000 {
		t.Fatalf("precondition: stored identify rules length = %d, want >20000", len(st1.AgentIdentifyRules))
	}

	rulesV2 := makeLongRules("v2", 95)
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"agent_identify_rules": rulesV2,
	})
	assertStatus(t, status, http.StatusOK, body)

	assertBoundedLatestAudit := func(step string) model.AdminAuditLog {
		t.Helper()
		rows := loadAuditRows(t, store, model.AdminAuditLogFilter{
			Action:       "update",
			ResourceType: "settings",
			Page:         1,
			PageSize:     10,
		})
		if len(rows) == 0 {
			t.Fatalf("%s: no settings audit rows written", step)
		}
		row := rows[0]
		if len(row.ChangesJSON) >= 32768 || len(row.ChangesJSON) >= 65535 {
			t.Fatalf("%s: ChangesJSON len = %d, want <32768", step, len(row.ChangesJSON))
		}
		if !strings.Contains(row.ChangesJSON, "rules-summary:") ||
			!strings.Contains(row.ChangesJSON, "sha256=") ||
			!strings.Contains(row.ChangesJSON, "count=") {
			t.Fatalf("%s: ChangesJSON missing bounded summary/hash/count: %s", step, row.ChangesJSON)
		}
		// 摘要预览最多 160B，不应出现连续 300 个 'a'（即未把完整长正则塞进审计）。
		if strings.Contains(row.ChangesJSON, strings.Repeat("a", 300)) {
			t.Fatalf("%s: ChangesJSON appears to contain full long regex", step)
		}

		// 同样必须能通过管理面审计查询接口读取到。
		status, body := doRequest(t, srv, http.MethodGet,
			"/admin/audit-logs?resource_type=settings&action=update&page_size=5", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		resp := mustDecode[auditLogListResp](t, body)
		if len(resp.Logs) == 0 || resp.Logs[0].ID != row.ID {
			t.Fatalf("%s: audit API did not return latest row id=%d, got %+v", step, row.ID, resp.Logs)
		}
		return row
	}

	rowIdentify := assertBoundedLatestAudit("large agent_identify_rules update")
	for _, c := range decodeAuditChanges(t, rowIdentify) {
		if c["field"] != "agent_identify_rules" {
			continue
		}
		beforeStr, _ := c["before"].(string)
		afterStr, _ := c["after"].(string)
		if !strings.HasPrefix(beforeStr, "rules-summary:") || !strings.HasPrefix(afterStr, "rules-summary:") {
			t.Fatalf("agent_identify_rules before/after should both be summaries, got %T/%T", c["before"], c["after"])
		}
		if !strings.Contains(afterStr, "count=95") {
			t.Errorf("after summary = %q, want count=95", afterStr)
		}
	}

	// 旧 agent_ua_rules 字段触发 UA 子集 diff 时，agent_ua_rules 与 agent_identify_rules 两个 diff 都必须有界。
	uaRules := makeLongRules("ua", 90)
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"agent_ua_rules": uaRules,
	})
	assertStatus(t, status, http.StatusOK, body)
	rowUA := assertBoundedLatestAudit("large agent_ua_rules update")
	foundUAField := false
	for _, c := range decodeAuditChanges(t, rowUA) {
		if c["field"] == "agent_ua_rules" {
			foundUAField = true
			beforeStr, _ := c["before"].(string)
			afterStr, _ := c["after"].(string)
			if !strings.HasPrefix(beforeStr, "rules-summary:") || !strings.HasPrefix(afterStr, "rules-summary:") {
				t.Errorf("agent_ua_rules before/after should both be summaries, got %+v", c)
			}
		}
	}
	if !foundUAField {
		t.Errorf("expected agent_ua_rules change in UA subset audit row: %s", rowUA.ChangesJSON)
	}
}

func TestSettingsIdentifyRulesAuditAndGroupAdminScope(t *testing.T) {
	t.Parallel()

	srv, store, token, _ := newAgentUAServer(t)

	// 1. 旧字段改一条 UA 规则 → 审计产生 agent_ua_rules 字段差异。
	status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	cur := mustDecode[map[string]any](t, body)
	ua := cur["agent_ua_rules"].([]any)
	if len(ua) == 0 {
		t.Fatalf("initial agent_ua_rules must be non-empty, got %+v", cur["agent_ua_rules"])
	}
	ua0 := ua[0].(map[string]any)
	ua0["pattern"] = "^auditcodex"
	ua0["name"] = "auditcodex"
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"agent_ua_rules": ua,
	})
	assertStatus(t, status, http.StatusOK, body)

	rows := loadAuditRows(t, store, model.AdminAuditLogFilter{Action: "update", ResourceType: "settings"})
	if len(rows) == 0 {
		t.Fatalf("expected audit rows after legacy UA update")
	}
	legacyAuditID := rows[0].ID
	legacyChanges := decodeAuditChanges(t, rows[0])
	auditChangeByField(t, legacyChanges, "agent_ua_rules")

	// 2. 新字段只改 prompt 规则（UA 规则完全不动）→ 只产生 agent_identify_rules，不误报 agent_ua_rules。
	status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	cur = mustDecode[map[string]any](t, body)
	identify := cur["agent_identify_rules"].([]any)
	promptChanged := false
	for _, item := range identify {
		m := item.(map[string]any)
		if m["source"] == agentua.SourceSystemPrompt && m["name"] == "openclaw" {
			m["pattern"] = "^You are a personal assistant running inside OpenClaw Custom"
			promptChanged = true
		}
	}
	if !promptChanged {
		t.Fatalf("openclaw prompt rule not found in agent_identify_rules")
	}
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"agent_identify_rules": identify,
	})
	assertStatus(t, status, http.StatusOK, body)

	rows = loadAuditRows(t, store, model.AdminAuditLogFilter{Action: "update", ResourceType: "settings"})
	if len(rows) == 0 || rows[0].ID == legacyAuditID {
		t.Fatalf("expected a new audit row after identify rules update")
	}
	promptChanges := decodeAuditChanges(t, rows[0])
	auditChangeByField(t, promptChanges, "agent_identify_rules")
	for _, c := range promptChanges {
		if c["field"] == "agent_ua_rules" {
			t.Errorf("prompt-only update must not produce agent_ua_rules audit change: %+v", promptChanges)
		}
	}

	// 2b. 普通字段更新不得产生误报的规则审计差异。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"user_key_limit": 9,
	})
	assertStatus(t, status, http.StatusOK, body)
	rows = loadAuditRows(t, store, model.AdminAuditLogFilter{Action: "update", ResourceType: "settings"})
	if len(rows) == 0 {
		t.Fatalf("expected audit row after user_key_limit update")
	}
	for _, c := range decodeAuditChanges(t, rows[0]) {
		if c["field"] == "agent_ua_rules" || c["field"] == "agent_identify_rules" {
			t.Errorf("unrelated update must not produce rule audit diff: %+v", c)
		}
	}

	// 3. group_admin 读取精简视图，不包含两个规则字段。
	_, gaToken := seedUser(t, store, "ga", model.RoleGroupAdmin, true)
	status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", gaToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	var scoped map[string]json.RawMessage
	if err := json.Unmarshal(body, &scoped); err != nil {
		t.Fatalf("decode scoped settings: %v", err)
	}
	if _, ok := scoped["agent_identify_rules"]; ok {
		t.Errorf("group_admin scoped settings must not expose agent_identify_rules: %s", body)
	}
	if _, ok := scoped["agent_ua_rules"]; ok {
		t.Errorf("group_admin scoped settings must not expose agent_ua_rules: %s", body)
	}
}

func TestAgentUASamplesMatchSource(t *testing.T) {
	t.Parallel()

	srv, store, token, _ := newAgentUAServer(t)
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	seedAgentUASample(t, store, "OpenAI/JS 7.68.0", 3, at)
	seedAgentUASample(t, store, "/1.0", 1, at)

	status, body := doRequest(t, srv, http.MethodGet, agentUASamplesPath, token, nil)
	assertStatus(t, status, http.StatusOK, body)
	resp := mustDecode[map[string]any](t, body)
	samples, ok := resp["samples"].([]any)
	if !ok || len(samples) < 2 {
		t.Fatalf("samples = %+v, want at least 2 items", resp["samples"])
	}
	first := samples[0].(map[string]any)
	if first["user_agent"] != "OpenAI/JS 7.68.0" {
		t.Fatalf("first sample user_agent = %v, want OpenAI/JS 7.68.0", first["user_agent"])
	}
	rawSource, hasSource := first["match_source"]
	if !hasSource {
		t.Fatalf("first sample missing match_source key: %v", first)
	}
	if rawSource != "header" {
		t.Errorf("match_source = %v, want header", rawSource)
	}
	switch kind := first["match_kind"]; kind {
	case "rule", "prefix", "none":
	default:
		t.Errorf("match_kind = %v, want one of rule/prefix/none", kind)
	}

	second := samples[1].(map[string]any)
	if src, ok := second["match_source"]; !ok || src != "" {
		t.Errorf("unmatched sample match_source = %v (present=%v), want empty string", src, ok)
	}
}
