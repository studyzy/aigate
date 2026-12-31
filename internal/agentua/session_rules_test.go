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

package agentua_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/agentua"
)

func TestDecodeSessionRulesValidation(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"non array", `{}`, "session_identify_rules must be a JSON array"},
		{"null", `null`, "session_identify_rules must be a JSON array"},
		{"unknown field", `[{"header":"x-session-id","bogus":1}]`, "session_identify_rules[0]:"},
		{"missing header", `[{"agent":"opencode"}]`, "session_identify_rules[0].header or .parent_header must be set"},
		{"invalid header", `[{"header":"bad header"}]`, "session_identify_rules[0].header must be a valid HTTP header name"},
		{"invalid parent header", `[{"parent_header":"bad header"}]`, "session_identify_rules[0].parent_header must be a valid HTTP header name"},
		{"credential authorization", `[{"header":"Authorization"}]`, "session_identify_rules[0].header must not be a credential header"},
		{"credential parent header", `[{"parent_header":"Authorization"}]`, "session_identify_rules[0].parent_header must not be a credential header"},
		{"credential api key", `[{"header":"x-api-key"}]`, "session_identify_rules[0].header must not be a credential header"},
		{"credential secret suffix", `[{"header":"X-Client-Secret"}]`, "session_identify_rules[0].header must not be a credential header"},
		{"credential token suffix", `[{"header":"x-auth-token"}]`, "session_identify_rules[0].header must not be a credential header"},
		{"non canonical agent", `[{"agent":"OpenCode","header":"x-opencode-session-id"}]`, "session_identify_rules[0].agent must be a canonical agent name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := agentua.DecodeSessionRules([]byte(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("DecodeSessionRules(%s) error = %v, want contains %q", tc.raw, err, tc.wantErr)
			}
		})
	}
	tooMany := make([]string, 0, 101)
	for i := 0; i < 101; i++ {
		tooMany = append(tooMany, `{"header":"x-session-id"}`)
	}
	if _, err := agentua.DecodeSessionRules([]byte("[" + strings.Join(tooMany, ",") + "]")); err == nil || !strings.Contains(err.Error(), "must contain at most 100 items") {
		t.Fatalf("101 rules error = %v, want max items error", err)
	}
}

func TestDecodeSessionRulesNormalizesHeaders(t *testing.T) {
	rules, err := agentua.DecodeSessionRules([]byte(`[{"agent":"opencode","header":"x-opencode-session-id"},{"header":"X-Conversation-ID"}]`))
	if err != nil {
		t.Fatalf("DecodeSessionRules: %v", err)
	}
	if rules[0].Header != "X-Opencode-Session-Id" || rules[1].Header != "X-Conversation-Id" {
		t.Fatalf("normalized headers = %+v", rules)
	}
	if rules[0].Agent != "opencode" || rules[1].Agent != "" {
		t.Fatalf("agents = %+v, want opencode and empty", rules)
	}
}

func TestDecodeSessionRulesAcceptsParentOnlyAndNormalizes(t *testing.T) {
	rules, err := agentua.DecodeSessionRules([]byte(`[{"agent":"opencode","parent_header":"x-opencode-parent-session-id"}]`))
	if err != nil {
		t.Fatalf("DecodeSessionRules: %v", err)
	}
	if rules[0].Header != "" || rules[0].ParentHeader != "X-Opencode-Parent-Session-Id" {
		t.Fatalf("rules = %+v, want empty header and normalized parent header", rules)
	}
}

func TestSessionRulesResolveScopeOrderAndEmptySkip(t *testing.T) {
	rules, err := agentua.DecodeSessionRules([]byte(`[
		{"header":"X-Conversation-Id"},
		{"agent":"opencode","header":"x-opencode-session-id"},
		{"agent":"opencode","header":"x-session-affinity"},
		{"agent":"kilo-code","header":"x-session-id"},
		{"agent":"opencode","header":"x-session-id"},
		{"header":"x-fallback"}
	]`))
	if err != nil {
		t.Fatalf("DecodeSessionRules: %v", err)
	}
	compiled, err := agentua.CompileSessionRules(rules)
	if err != nil {
		t.Fatalf("CompileSessionRules: %v", err)
	}
	header := func(values map[string]string) func(string) string {
		return func(name string) string { return values[strings.ToLower(name)] }
	}
	if got := compiled.ResolveSessionID("opencode", header(map[string]string{"x-conversation-id": "conv", "x-opencode-session-id": "op"})); got != "conv" {
		t.Fatalf("global rule must win: got %q, want conv", got)
	}
	if got := compiled.ResolveSessionID("opencode", header(map[string]string{"x-opencode-session-id": "", "x-session-affinity": "aff"})); got != "aff" {
		t.Fatalf("empty value must fall through: got %q, want aff", got)
	}
	if got := compiled.ResolveSessionID("opencode", header(map[string]string{"x-opencode-session-id": "  ses_1  "})); got != "ses_1" {
		t.Fatalf("trim value: got %q, want ses_1", got)
	}
	if got := compiled.ResolveSessionID("other", header(map[string]string{"x-opencode-session-id": "op"})); got != "" {
		t.Fatalf("agent-scoped rule must not match other agent: got %q", got)
	}
	if got := compiled.ResolveSessionID("kilo-code", header(map[string]string{"x-opencode-session-id": "op", "x-session-id": "kilo"})); got != "kilo" {
		t.Fatalf("agent-scoped rule should match its agent: got %q, want kilo", got)
	}
	if got := compiled.ResolveSessionID("other", header(map[string]string{"x-opencode-session-id": "op", "x-fallback": "fb"})); got != "fb" {
		t.Fatalf("global fallback rule: got %q, want fb", got)
	}
	if got := compiled.ResolveSessionID("", header(map[string]string{"x-conversation-id": "c"})); got != "c" {
		t.Fatalf("empty agent should match global rules: got %q, want c", got)
	}
}

func TestSessionRulesResolveParentScopeOrder(t *testing.T) {
	rules, err := agentua.DecodeSessionRules([]byte(`[
		{"header":"x-session-id"},
		{"agent":"opencode","parent_header":"x-opencode-parent-session-id"},
		{"agent":"opencode","parent_header":"x-parent-session-id"},
		{"parent_header":"x-parent-session-id"}
	]`))
	if err != nil {
		t.Fatalf("DecodeSessionRules: %v", err)
	}
	compiled, err := agentua.CompileSessionRules(rules)
	if err != nil {
		t.Fatalf("CompileSessionRules: %v", err)
	}
	header := func(values map[string]string) func(string) string {
		return func(name string) string { return values[strings.ToLower(name)] }
	}
	if got := compiled.ResolveParentSessionID("opencode", header(map[string]string{
		"x-opencode-parent-session-id": "parent-op",
		"x-parent-session-id":          "parent-generic",
	})); got != "parent-op" {
		t.Fatalf("parent order = %q, want parent-op", got)
	}
	if got := compiled.ResolveParentSessionID("codex", header(map[string]string{"x-parent-session-id": "parent-generic"})); got != "parent-generic" {
		t.Fatalf("global parent fallback = %q, want parent-generic", got)
	}
	if got := compiled.ResolveParentSessionID("opencode", header(map[string]string{"x-session-id": "self"})); got != "" {
		t.Fatalf("parent must not read session header, got %q", got)
	}
	if got := compiled.ResolveSessionID("opencode", header(map[string]string{"x-opencode-parent-session-id": "parent-only"})); got != "" {
		t.Fatalf("parent-only rule must not resolve session id, got %q", got)
	}
}

func TestDefaultSessionRulesCoverOpencodeAndExistingAgents(t *testing.T) {
	rules, err := agentua.DecodeSessionRules(agentua.DefaultSessionRulesJSON())
	if err != nil {
		t.Fatalf("DecodeSessionRules(default): %v", err)
	}
	if _, err := agentua.CompileSessionRules(rules); err != nil {
		t.Fatalf("CompileSessionRules(default): %v", err)
	}
	compiled := agentua.DefaultSessionRules()
	if compiled == nil {
		t.Fatal("DefaultSessionRules() = nil")
	}
	lookup := func(values map[string]string) func(string) string {
		return func(name string) string { return values[strings.ToLower(name)] }
	}
	cases := []struct {
		name   string
		agent  string
		values map[string]string
		want   string
	}{
		{"opencode session header", "opencode", map[string]string{"x-opencode-session-id": "ses_op", "x-session-affinity": "ses_parent"}, "ses_op"},
		{"opencode affinity fallback", "opencode", map[string]string{"x-session-affinity": "ses_parent"}, "ses_parent"},
		{"opencode session-id fallback", "opencode", map[string]string{"x-session-id": "ses_sid"}, "ses_sid"},
		{"opencode session fallback", "opencode", map[string]string{"x-opencode-session": "ses_parent"}, "ses_parent"},
		{"global conversation header", "opencode", map[string]string{"x-conversation-id": "conv-1"}, "conv-1"},
		{"global dsh header", "dsh", map[string]string{"x-deepseek-harness-session-id": "dsh-1"}, "dsh-1"},
		{"claude header", "claude-cli", map[string]string{"x-claude-code-session-id": "claude-1"}, "claude-1"},
		{"kilo header", "kilo-code", map[string]string{"x-session-id": "kilo-1"}, "kilo-1"},
		{"codex thread-id", "codex", map[string]string{"thread-id": "thread-1"}, "thread-1"},
		{"omp litellm header", "omp", map[string]string{"x-litellm-session-id": "omp-1"}, "omp-1"},
		{"unknown agent uses global only", "", map[string]string{"x-opencode-session-id": "op"}, ""},
		{"opencode affinity before global session id", "opencode", map[string]string{"x-session-affinity": "ses_aff", "x-session-id": "ses_id"}, "ses_aff"},
		{"unknown agent generic fallback", "other", map[string]string{"x-session-id": "generic-1"}, "generic-1"},
		{"gateway header wins", "claude-cli", map[string]string{"x-aigate-session-id": "gw-1", "x-conversation-id": "conv-1", "x-claude-code-session-id": "root-1"}, "gw-1"},
		{"harness header only for dsh", "codex", map[string]string{"x-deepseek-harness-session-id": "dsh-1"}, ""},
		{"claude agent id is not a session", "claude-cli", map[string]string{"x-claude-code-agent-id": "agent-1", "x-claude-code-session-id": "root-1"}, "root-1"},
		{"generic fallback x-session-id before session-id", "dsh", map[string]string{"session-id": "s1", "x-session-id": "x1"}, "x1"},
		{"generic fallback session-id before affinity", "kilo-code", map[string]string{"session-id": "s1", "x-session-affinity": "aff"}, "s1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := compiled.ResolveSessionID(tc.agent, lookup(tc.values)); got != tc.want {
				t.Fatalf("ResolveSessionID(%q) = %q, want %q", tc.agent, got, tc.want)
			}
		})
	}
}

func TestEngineSeedsAndResolvesSessionRules(t *testing.T) {
	store := newEngineStore(t)
	engine := agentua.NewEngine(store)
	if err := engine.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()
	st, err := store.GetSettings(context.Background())
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if st.SessionIdentifyRules != string(agentua.DefaultSessionRulesJSON()) {
		t.Fatalf("SessionIdentifyRules = %q, want seeded default", st.SessionIdentifyRules)
	}
	if got := engine.ResolveSessionID("opencode", func(name string) string {
		if strings.EqualFold(name, "x-opencode-session-id") {
			return "ses_from_engine"
		}
		if strings.EqualFold(name, "x-opencode-parent-session-id") {
			return "ses_parent_engine"
		}
		return ""
	}); got != "ses_from_engine" {
		t.Fatalf("engine.ResolveSessionID = %q, want ses_from_engine", got)
	}
	if got := engine.ResolveParentSessionID("opencode", func(name string) string {
		if strings.EqualFold(name, "x-opencode-parent-session-id") {
			return "ses_parent_engine"
		}
		return ""
	}); got != "ses_parent_engine" {
		t.Fatalf("engine.ResolveParentSessionID = %q, want ses_parent_engine", got)
	}
	if _, err := store.UpdateSettings(context.Background(), map[string]any{"session_identify_rules": "[]"}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if err := engine.Reload(context.Background()); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := engine.ResolveSessionID("opencode", func(string) string { return "ses_any" }); got != "" {
		t.Fatalf("explicit empty rules must disable header resolution, got %q", got)
	}
	if got := engine.ResolveParentSessionID("opencode", func(string) string { return "ses_parent_any" }); got != "" {
		t.Fatalf("explicit empty rules must disable parent resolution, got %q", got)
	}
	if ok, err := store.SeedSessionIdentifyRules(context.Background(), string(agentua.DefaultSessionRulesJSON())); err != nil || ok {
		t.Fatalf("SeedSessionIdentifyRules after explicit empty = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestDefaultSessionRulesCoverParentHeaders(t *testing.T) {
	compiled := agentua.DefaultSessionRules()
	lookup := func(values map[string]string) func(string) string {
		return func(name string) string { return values[strings.ToLower(name)] }
	}
	sessionCases := []struct {
		name   string
		agent  string
		values map[string]string
		want   string
	}{
		{"claude subagent shares root session", "claude-cli", map[string]string{
			"x-claude-code-agent-id":   "agent-1",
			"x-claude-code-session-id": "root-1",
		}, "root-1"},
		{"claude main session id", "claude-cli", map[string]string{
			"x-claude-code-session-id": "root-1",
		}, "root-1"},
	}
	for _, tc := range sessionCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := compiled.ResolveSessionID(tc.agent, lookup(tc.values)); got != tc.want {
				t.Fatalf("ResolveSessionID = %q, want %q", got, tc.want)
			}
		})
	}
	parentCases := []struct {
		name   string
		agent  string
		values map[string]string
		want   string
	}{
		{"dsh subagent parent", "dsh", map[string]string{
			"x-deepseek-harness-subagent-parent-session-id": "dsh-parent",
		}, "dsh-parent"},
		{"opencode parent", "opencode", map[string]string{
			"x-opencode-parent-session-id": "op-parent",
		}, "op-parent"},
		{"claude subagent parent header ignored", "claude-cli", map[string]string{
			"x-claude-code-agent-id":        "agent-2",
			"x-claude-code-parent-agent-id": "agent-1",
			"x-claude-code-session-id":      "root-1",
		}, ""},
		{"generic parent header ignored", "codex", map[string]string{
			"x-parent-session-id": "generic-parent",
		}, ""},
	}
	for _, tc := range parentCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := compiled.ResolveParentSessionID(tc.agent, lookup(tc.values)); got != tc.want {
				t.Fatalf("ResolveParentSessionID = %q, want %q", got, tc.want)
			}
		})
	}
}

// reorderedLegacyJSON 返回把旧默认最后一条父会话规则移到首位后的原始 JSON 数组（不经规则规范化）。
func reorderedLegacyJSON(t *testing.T) string {
	t.Helper()
	var items []map[string]any
	if err := json.Unmarshal(agentua.LegacyDefaultSessionRulesJSON(), &items); err != nil {
		t.Fatalf("Unmarshal(legacy): %v", err)
	}
	if len(items) == 0 {
		t.Fatal("legacy default session rules is empty")
	}
	last := items[len(items)-1]
	if last["parent_header"] != "x-parent-session-id" {
		t.Fatalf("last legacy rule = %v, want parent_header x-parent-session-id", last)
	}
	reordered := append([]map[string]any{last}, items[:len(items)-1]...)
	raw, err := json.Marshal(reordered)
	if err != nil {
		t.Fatalf("Marshal(reordered): %v", err)
	}
	return string(raw)
}

func TestEngineMigratesOnlyLegacyDefaultSessionRules(t *testing.T) {
	legacy := string(agentua.LegacyDefaultSessionRulesJSON())
	legacyRules, err := agentua.DecodeSessionRules([]byte(legacy))
	if err != nil {
		t.Fatalf("DecodeSessionRules(legacy): %v", err)
	}
	canonicalLegacy := agentua.MarshalSessionRules(legacyRules)
	newDefault := string(agentua.DefaultSessionRulesJSON())
	modifiedLegacy := strings.Replace(legacy, "x-parent-session-id", "x-other-parent", 1)
	reorderedLegacy := reorderedLegacyJSON(t)
	cases := []struct{ name, raw, want string }{
		{"raw legacy replaced", legacy, newDefault},
		{"canonicalized legacy replaced", canonicalLegacy, newDefault},
		{"custom unchanged", `[{"header":"X-My-Session"}]`, `[{"header":"X-My-Session"}]`},
		{"modified legacy unchanged", modifiedLegacy, modifiedLegacy},
		{"reordered legacy unchanged", reorderedLegacy, reorderedLegacy},
		{"explicit empty unchanged", "[]", "[]"},
		{"new default unchanged", newDefault, newDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newEngineStore(t)
			if _, err := store.UpdateSettings(context.Background(), map[string]any{"session_identify_rules": tc.raw}); err != nil {
				t.Fatalf("UpdateSettings: %v", err)
			}
			engine := agentua.NewEngine(store)
			if err := engine.Start(context.Background()); err != nil {
				t.Fatalf("Start: %v", err)
			}
			engine.Stop()
			st, err := store.GetSettings(context.Background())
			if err != nil {
				t.Fatalf("GetSettings: %v", err)
			}
			if st.SessionIdentifyRules != tc.want {
				t.Fatalf("stored rules = %q, want %q", st.SessionIdentifyRules, tc.want)
			}
		})
	}
}
