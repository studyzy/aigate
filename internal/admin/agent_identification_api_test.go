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
	"encoding/base64"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/admin"
	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/model"
)

type agentProfilesResp struct {
	Profiles []agentua.Profile `json:"profiles"`
}

type agentIdentifyTestResp struct {
	Matched          bool   `json:"matched"`
	Agent            string `json:"agent"`
	MatchedRuleIndex int    `json:"matched_rule_index"`
	RuleCount        int    `json:"rule_count"`
	Source           string `json:"source"`
	Header           string `json:"header"`
	Pattern          string `json:"pattern"`
	Icon             string `json:"icon"`
}

func TestUpdateAgentProfilesPermissionsAndValidation(t *testing.T) {
	t.Parallel()

	t.Run("admin saves filters empty icons and reloads engine", func(t *testing.T) {
		srv, store, token, eng := newAgentUAServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings/agent-profiles", token, map[string]any{
			"profiles": []map[string]any{
				{"name": "openclaw", "icon": "builtin:pi"},
				{"name": "codex", "icon": ""},
			},
		})
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[agentProfilesResp](t, body)
		if got.Profiles == nil || len(got.Profiles) != 1 || got.Profiles[0].Name != "openclaw" || got.Profiles[0].Icon != "builtin:pi" {
			t.Fatalf("profiles = %+v, want only openclaw builtin:pi", got.Profiles)
		}
		if icon := eng.IconFor("openclaw"); icon != "builtin:pi" {
			t.Fatalf("IconFor(openclaw) = %q, want builtin:pi", icon)
		}

		// 显式空数组合法：清空全部自定义图标，响应与 DB 均非 null。
		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings/agent-profiles", token, map[string]any{
			"profiles": []any{},
		})
		assertStatus(t, status, http.StatusOK, body)
		if strings.TrimSpace(string(body)) != `{"profiles":[]}` {
			t.Fatalf("clear response = %s, want {\"profiles\":[]}", body)
		}
		if icon := eng.IconFor("openclaw"); icon != "" {
			t.Fatalf("IconFor(openclaw) after clear = %q, want empty", icon)
		}
		rows, err := store.ListAgentProfiles(context.Background())
		if err != nil || len(rows) != 0 {
			t.Fatalf("ListAgentProfiles after clear = %+v, err=%v", rows, err)
		}
	})

	t.Run("group_admin, project_admin and user are forbidden", func(t *testing.T) {
		srv, store, _, _ := newAgentUAServer(t)
		_, groupToken := seedUser(t, store, "ga-profiles", model.RoleGroupAdmin, true)
		_, projectToken := seedUser(t, store, "pa-profiles", model.RoleProjectAdmin, true)
		_, userToken := seedUser(t, store, "u-profiles", model.RoleUser, true)
		for _, tc := range []struct {
			name   string
			bearer string
			want   int
		}{
			{"group_admin", groupToken, http.StatusForbidden},
			{"project_admin", projectToken, http.StatusForbidden},
			{"user", userToken, http.StatusForbidden},
			{"anonymous", "", http.StatusUnauthorized},
		} {
			status, body := doRequest(t, srv, http.MethodPut, "/admin/settings/agent-profiles", tc.bearer, map[string]any{
				"profiles": []map[string]any{{"name": "openclaw", "icon": "builtin:pi"}},
			})
			assertStatus(t, status, tc.want, body)
		}
		// 非 admin 写入不落库。
		if engIcon := engIconOfProfiles(t, store, "openclaw"); engIcon != "" {
			t.Fatalf("stored icon = %q, want empty", engIcon)
		}
	})

	t.Run("invalid payloads return 400 without audit", func(t *testing.T) {
		srv, store, token, eng := newAgentUAServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings/agent-profiles", token, map[string]any{
			"profiles": []map[string]any{{"name": "openclaw", "icon": "builtin:pi"}},
		})
		assertStatus(t, status, http.StatusOK, body)
		beforeTotal := fetchAuditTotal(t, srv, token)

		nonPNG := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("not a real png payload"))
		cases := []struct {
			name    string
			payload map[string]any
			wantMsg string
		}{
			{"missing profiles", map[string]any{}, "profiles must be a JSON array"},
			{"null profiles", map[string]any{"profiles": nil}, "profiles must be a JSON array"},
			{"object profiles", map[string]any{"profiles": map[string]any{}}, "profiles must be a JSON array"},
			{"missing icon", map[string]any{"profiles": []map[string]any{{"name": "openclaw"}}}, "agent_profiles[0].icon is required and must be a string"},
			{"null icon", map[string]any{"profiles": []map[string]any{{"name": "openclaw", "icon": nil}}}, "agent_profiles[0].icon is required and must be a string"},
			{"uppercase name", map[string]any{"profiles": []map[string]any{{"name": "OpenClaw", "icon": "builtin:pi"}}}, ""},
			{"space name", map[string]any{"profiles": []map[string]any{{"name": "my agent", "icon": "builtin:pi"}}}, ""},
			{"duplicate name", map[string]any{"profiles": []map[string]any{{"name": "openclaw", "icon": "builtin:pi"}, {"name": "openclaw", "icon": "builtin:claw"}}}, ""},
			{"https icon", map[string]any{"profiles": []map[string]any{{"name": "openclaw", "icon": "https://example.com/a.png"}}}, ""},
			{"svg data uri", map[string]any{"profiles": []map[string]any{{"name": "openclaw", "icon": "data:image/svg+xml;base64,PHN2Zz48L3N2Zz4="}}}, ""},
			{"bad png magic", map[string]any{"profiles": []map[string]any{{"name": "openclaw", "icon": nonPNG}}}, ""},
		}
		for _, tc := range cases {
			status, body := doRequest(t, srv, http.MethodPut, "/admin/settings/agent-profiles", token, tc.payload)
			assertStatus(t, status, http.StatusBadRequest, body)
			msg := decodeError(t, body).Error.Message
			if tc.wantMsg != "" && msg != tc.wantMsg {
				t.Errorf("%s: error = %q, want %q", tc.name, msg, tc.wantMsg)
			}
			if tc.wantMsg == "" && !strings.HasPrefix(msg, "agent_profiles") {
				t.Errorf("%s: error = %q, want agent_profiles prefix", tc.name, msg)
			}
		}
		if afterTotal := fetchAuditTotal(t, srv, token); afterTotal != beforeTotal {
			t.Fatalf("audit total changed on 400 payloads: before=%d after=%d", beforeTotal, afterTotal)
		}
		if got := engIconOfProfiles(t, store, "openclaw"); got != "builtin:pi" {
			t.Fatalf("stored icon after 400 payloads = %q, want builtin:pi", got)
		}
		if got := eng.IconFor("openclaw"); got != "builtin:pi" {
			t.Fatalf("engine icon after 400 payloads = %q, want builtin:pi", got)
		}
	})

	t.Run("audit summary omits base64 icon data", func(t *testing.T) {
		srv, _, token, _ := newAgentUAServer(t)
		png := make([]byte, 8, 8+4096)
		copy(png, []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
		rng := rand.New(rand.NewSource(42))
		extra := make([]byte, 4096)
		for i := range extra {
			extra[i] = byte(rng.Intn(256))
		}
		png = append(png, extra...)
		dataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
		b64 := strings.TrimPrefix(dataURI, "data:image/png;base64,")
		tail := b64[len(b64)-24:]

		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings/agent-profiles", token, map[string]any{
			"profiles": []map[string]any{{"name": "openclaw", "icon": dataURI}},
		})
		assertStatus(t, status, http.StatusOK, body)

		status, body = doRequest(t, srv, http.MethodGet, "/admin/audit-logs?resource_type=settings&page_size=100", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		raw := string(body)
		if strings.Contains(raw, tail) || strings.Contains(raw, b64) {
			t.Fatalf("audit response leaked icon base64 content")
		}
		if !strings.Contains(raw, "custom-png:") || !strings.Contains(raw, "/admin/settings/agent-profiles") {
			t.Fatalf("audit response missing agent-profiles summary: %s", raw)
		}
	})
}

func engIconOfProfiles(t *testing.T, store *model.Store, name string) string {
	t.Helper()
	rows, err := store.ListAgentProfiles(context.Background())
	if err != nil {
		t.Fatalf("ListAgentProfiles: %v", err)
	}
	for _, r := range rows {
		if r.Name == name {
			return r.Icon
		}
	}
	return ""
}

func TestUpdateAgentProfilesReloadFailureStillAudited(t *testing.T) {

	srv, store, token, _ := newAgentUAServer(t)
	ctx := context.Background()

	// 直接把 agent_identify_rules 列写成非法 JSON（绕过 handler 校验），
	// 使 ReplaceAgentProfiles 落库成功后紧随的 Reload 失败并返回 500。
	if _, err := store.UpdateSettings(ctx, map[string]any{"agent_identify_rules": "{"}); err != nil {
		t.Fatalf("corrupt agent_identify_rules: %v", err)
	}

	status, body := doRequest(t, srv, http.MethodPut, "/admin/settings/agent-profiles", token, map[string]any{
		"profiles": []map[string]any{{"name": "openclaw", "icon": "builtin:pi"}},
	})
	assertStatus(t, status, http.StatusInternalServerError, body)

	// 图标变更已提交到 DB。
	rowsDB, err := store.ListAgentProfiles(ctx)
	if err != nil || len(rowsDB) != 1 || rowsDB[0].Name != "openclaw" {
		t.Fatalf("committed agent profiles = %+v, err=%v", rowsDB, err)
	}

	// setAudit 在 Reload 前已执行，withAudit 必须把 status=500 的变更写入审计。
	auditRows := loadAuditRows(t, store, model.AdminAuditLogFilter{Action: "update", ResourceType: "settings"})
	found := false
	for _, row := range auditRows {
		if row.StatusCode != http.StatusInternalServerError {
			continue
		}
		if !strings.Contains(row.ChangesJSON, "agent_profiles") || !strings.Contains(row.ChangesJSON, "openclaw=builtin:pi") {
			continue
		}
		found = true
		if row.Path != "/admin/settings/agent-profiles" {
			t.Errorf("audit row path = %q, want /admin/settings/agent-profiles", row.Path)
		}
	}
	if !found {
		t.Fatalf("expected status=500 audit row with agent_profiles summary after Reload failure, got %+v", auditRows)
	}
}

func TestAgentIdentifyTestNilEngine(t *testing.T) {

	store := newTestStore(t)
	mux := http.NewServeMux()
	admin.Register(mux, store, billing.NewStoreSource(store), nil, nil, nil, nil, nil, nil, nil)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, token := seedAdmin(t, store)

	status, body := doRequest(t, srv, http.MethodPut, "/admin/settings/agent-profiles", token, map[string]any{
		"profiles": []map[string]any{{"name": "openclaw", "icon": "builtin:pi"}},
	})
	assertStatus(t, status, http.StatusOK, body)

	// agentUA 为 nil 时快照模式未命中且 rule_count 为 0，icon 为空。
	status, body = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, map[string]any{
		"system_prompt": "You are a personal assistant running inside OpenClaw",
	})
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[agentIdentifyTestResp](t, body)
	if got.Matched || got.MatchedRuleIndex != -1 || got.RuleCount != 0 || got.Icon != "" {
		t.Fatalf("nil engine snapshot result = %+v", got)
	}

	// 草稿模式不依赖引擎即可试算，icon 仍为空。
	status, body = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, map[string]any{
		"rules":   []map[string]any{{"pattern": "^OpenClaw", "name": "draft-oc"}},
		"headers": map[string]string{"USER-AGENT": "OpenClaw/1.0"},
	})
	assertStatus(t, status, http.StatusOK, body)
	got = mustDecode[agentIdentifyTestResp](t, body)
	if !got.Matched || got.Agent != "draft-oc" || got.RuleCount != 1 || got.Icon != "" {
		t.Fatalf("nil engine draft result = %+v", got)
	}
}

func fetchAuditTotal(t *testing.T, srv *httptest.Server, token string) int64 {
	t.Helper()
	status, body := doRequest(t, srv, http.MethodGet, "/admin/audit-logs", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	return mustDecode[auditLogListResp](t, body).Total
}

func TestAgentIdentifyTestEndpointDraftVsSnapshotAndAudit(t *testing.T) {
	t.Parallel()

	srv, store, token, _ := newAgentUAServer(t)
	_, groupToken := seedUser(t, store, "ga-identify-test", model.RoleGroupAdmin, true)
	_, projectToken := seedUser(t, store, "pa-identify-test", model.RoleProjectAdmin, true)
	_, userToken := seedUser(t, store, "u-identify-test", model.RoleUser, true)

	// 权限：group_admin / project_admin / user 均 403，无 token 401。
	for _, tc := range []struct {
		bearer string
		want   int
	}{
		{groupToken, http.StatusForbidden},
		{projectToken, http.StatusForbidden},
		{userToken, http.StatusForbidden},
		{"", http.StatusUnauthorized},
	} {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", tc.bearer, map[string]any{
			"headers": map[string]string{"user-agent": "codex/1.0"},
		})
		assertStatus(t, status, tc.want, body)
	}

	// 快照模式：小写 header 键 + OpenClaw system prompt 命中 system_prompt 规则，8 个字段全部输出。
	snapshotBody := map[string]any{
		"headers":       map[string]string{"user-agent": "curl/8.5.0"},
		"system_prompt": "You are a personal assistant running inside OpenClaw (test session).",
	}
	status, body := doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, snapshotBody)
	assertStatus(t, status, http.StatusOK, body)
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(body, &rawFields); err != nil {
		t.Fatalf("unmarshal response fields: %v", err)
	}
	for _, key := range []string{"matched", "agent", "matched_rule_index", "rule_count", "source", "header", "pattern", "icon"} {
		if _, ok := rawFields[key]; !ok {
			t.Errorf("response missing field %q: %s", key, body)
		}
	}
	got := mustDecode[agentIdentifyTestResp](t, body)
	if !got.Matched || got.Agent != "openclaw" || got.Source != "system_prompt" || got.RuleCount != 11 {
		t.Fatalf("snapshot identify = %+v, want openclaw via system_prompt with rule_count 11", got)
	}

	// header 规则经小写键命中。
	status, body = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, map[string]any{
		"headers": map[string]string{"user-agent": "codex/1.0"},
	})
	assertStatus(t, status, http.StatusOK, body)
	got = mustDecode[agentIdentifyTestResp](t, body)
	if !got.Matched || got.Agent != "codex" || got.Source != "header" || got.Header != "User-Agent" {
		t.Fatalf("header identify = %+v, want codex via User-Agent header", got)
	}

	// 图标预览来自引擎 IconFor。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/settings/agent-profiles", token, map[string]any{
		"profiles": []map[string]any{{"name": "openclaw", "icon": "builtin:pi"}},
	})
	assertStatus(t, status, http.StatusOK, body)
	status, body = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, snapshotBody)
	assertStatus(t, status, http.StatusOK, body)
	got = mustDecode[agentIdentifyTestResp](t, body)
	if got.Icon != "builtin:pi" || got.Agent != "openclaw" {
		t.Fatalf("identify icon = %+v, want icon builtin:pi", got)
	}

	// 草稿规则命中草稿名，且不污染线上快照。
	draftInput := map[string]any{
		"rules":   []map[string]any{{"pattern": "^DraftBot", "name": "draft-only-agent"}},
		"headers": map[string]string{"user-agent": "DraftBot/1.0"},
	}
	status, body = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, draftInput)
	assertStatus(t, status, http.StatusOK, body)
	got = mustDecode[agentIdentifyTestResp](t, body)
	if !got.Matched || got.Agent != "draft-only-agent" || got.RuleCount != 1 || got.MatchedRuleIndex != 0 {
		t.Fatalf("draft identify = %+v, want draft-only-agent rule_count 1", got)
	}

	liveInput := map[string]any{"headers": map[string]string{"user-agent": "DraftBot/1.0"}}
	status, body = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, liveInput)
	assertStatus(t, status, http.StatusOK, body)
	got = mustDecode[agentIdentifyTestResp](t, body)
	if got.Agent == "draft-only-agent" || got.Agent != "draftbot" || got.RuleCount != 11 {
		t.Fatalf("live snapshot polluted by draft: %+v", got)
	}

	// rules=[] 恒不命中；未命中返回 200 且 matched_rule_index=-1。
	status, body = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, map[string]any{
		"rules":   []any{},
		"headers": map[string]string{"user-agent": "codex/1.0"},
	})
	assertStatus(t, status, http.StatusOK, body)
	got = mustDecode[agentIdentifyTestResp](t, body)
	if got.Matched || got.MatchedRuleIndex != -1 || got.RuleCount != 0 || got.Agent != "" {
		t.Fatalf("empty draft rules result = %+v, want unmatched rule_count 0", got)
	}

	status, body = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, map[string]any{
		"system_prompt": "just a normal greeting",
	})
	assertStatus(t, status, http.StatusOK, body)
	got = mustDecode[agentIdentifyTestResp](t, body)
	if got.Matched || got.MatchedRuleIndex != -1 || got.RuleCount != 11 {
		t.Fatalf("unmatched snapshot result = %+v, want unmatched rule_count 11", got)
	}

	// 非法草稿（凭据头 Authorization）返回 400 且错误前缀为 agent_identify_rules。
	status, body = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, map[string]any{
		"rules": []map[string]any{{
			"source":  "header",
			"header":  "Authorization",
			"pattern": "Bearer (.+)",
		}},
	})
	assertStatus(t, status, http.StatusBadRequest, body)
	if msg := decodeError(t, body).Error.Message; !strings.HasPrefix(msg, "agent_identify_rules") {
		t.Fatalf("invalid draft error = %q, want agent_identify_rules prefix", msg)
	}

	// withoutAudit：连续调用多次（含 200 与 400）后审计总数不变，且无该路径审计行。
	beforeTotal := fetchAuditTotal(t, srv, token)
	for i := 0; i < 3; i++ {
		st, b := doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, snapshotBody)
		assertStatus(t, st, http.StatusOK, b)
		st, b = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, draftInput)
		assertStatus(t, st, http.StatusOK, b)
		st, b = doRequest(t, srv, http.MethodPost, "/admin/settings/agent-identify-test", token, map[string]any{
			"rules": []map[string]any{{"source": "header", "header": "cookie", "pattern": "x", "name": "x"}},
		})
		assertStatus(t, st, http.StatusBadRequest, b)
	}
	if afterTotal := fetchAuditTotal(t, srv, token); afterTotal != beforeTotal {
		t.Fatalf("identify-test wrote audit rows: before=%d after=%d", beforeTotal, afterTotal)
	}
	st, b := doRequest(t, srv, http.MethodGet, "/admin/audit-logs?page_size=100", token, nil)
	assertStatus(t, st, http.StatusOK, b)
	logs := mustDecode[auditLogListResp](t, b)
	for _, row := range logs.Logs {
		if row.Path == "/admin/settings/agent-identify-test" {
			t.Fatalf("unexpected audit row for identify-test: %+v", row)
		}
	}
}
