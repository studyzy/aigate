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
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/agentua"
)

func TestDecodeRulesValid(t *testing.T) {
	rules, err := agentua.DecodeRules([]byte(`[{"pattern":"^(codex)"}]`))
	if err != nil {
		t.Fatalf("DecodeRules() error = %v", err)
	}
	if len(rules) != 1 || rules[0].Name != "" ||
		rules[0].Source != agentua.SourceHeader || rules[0].Header != agentua.DefaultHeaderName {
		t.Fatalf("DecodeRules() = %+v, want one normalized User-Agent capture rule", rules)
	}

	rules, err = agentua.DecodeRules([]byte(`[{"pattern":"^codex","name":"codex"}]`))
	if err != nil {
		t.Fatalf("DecodeRules() error = %v", err)
	}
	if len(rules) != 1 || rules[0].Name != "codex" ||
		rules[0].Source != agentua.SourceHeader || rules[0].Header != agentua.DefaultHeaderName {
		t.Fatalf("DecodeRules() = %+v, want one normalized User-Agent rule named codex", rules)
	}

	rules, err = agentua.DecodeRules([]byte(`[]`))
	if err != nil {
		t.Fatalf("DecodeRules([]) error = %v", err)
	}
	if rules == nil || len(rules) != 0 {
		t.Fatalf("DecodeRules([]) = %#v, want non-nil empty slice", rules)
	}
}

func TestDecodeRulesInvalid(t *testing.T) {
	cases := []struct{ name, raw, wantErr string }{
		{"not array", `{}`, "agent_ua_rules must be a JSON array"},
		{"null", `null`, "agent_ua_rules must be a JSON array"},
		{"empty pattern", `[{"pattern":""}]`, "agent_ua_rules[0].pattern must not be empty"},
		{"space pattern", `[{"pattern":"   "}]`, "agent_ua_rules[0].pattern must not be empty"},
		{"bad regex", `[{"pattern":"("}]`, "agent_ua_rules[0].pattern is not a valid regular expression"},
		{"no group", `[{"pattern":"^codex"}]`, "a rule without name must contain exactly one capture group"},
		{"two groups", `[{"pattern":"^(a)(b)"}]`, "a rule without name must contain exactly one capture group"},
		{"fixed with group", `[{"pattern":"^(codex)","name":"codex"}]`, "a rule with a fixed name must not contain capture groups"},
		{"fixed bad name", `[{"pattern":"^codex","name":"Codex"}]`, "agent_ua_rules[0].name must be a canonical agent name"},
		{"fixed overlong", `[{"pattern":"^x","name":"` + strings.Repeat("a", 65) + `"}]`, "agent_ua_rules[0].name must be a canonical agent name"},
		{"unknown field", `[{"pattern":"^(codex)","unknown":1}]`, "unknown field"},
		{"bad source", `[{"source":"body","pattern":"^(codex)"}]`, "agent_ua_rules[0].source must be header or system_prompt"},
		{"credential header", `[{"header":"Authorization","pattern":"^(codex)"}]`, "agent_ua_rules[0].header must not be a credential header"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := agentua.DecodeRules([]byte(tc.raw))
			if err == nil {
				t.Fatalf("DecodeRules(%s) error = nil, want error containing %q", tc.raw, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("DecodeRules(%s) error = %q, want error containing %q", tc.raw, err.Error(), tc.wantErr)
			}
		})
	}
}

func TestMarshalRules(t *testing.T) {
	if got := agentua.MarshalRules(nil); got != "[]" {
		t.Fatalf("MarshalRules(nil) = %q, want %q", got, "[]")
	}
	rules := []agentua.Rule{{Pattern: "^(x)"}, {Pattern: "^y", Name: "y"}}
	if got, want := agentua.MarshalRules(rules), `[{"source":"header","header":"User-Agent","pattern":"^(x)"},{"source":"header","header":"User-Agent","pattern":"^y","name":"y"}]`; got != want {
		t.Fatalf("MarshalRules() = %q, want %q", got, want)
	}
	valid := []agentua.Rule{
		{Source: "header", Header: "User-Agent", Pattern: "^(x)"},
		{Source: "header", Header: "User-Agent", Pattern: "^y", Name: "y"},
		{Source: "system_prompt", Pattern: "^You are Hermes", Name: "hermes"},
	}
	decoded, err := agentua.DecodeRules([]byte(agentua.MarshalRules(valid)))
	if err != nil {
		t.Fatalf("DecodeRules() error = %v", err)
	}
	if !reflect.DeepEqual(decoded, valid) {
		t.Fatalf("round trip = %+v, want %+v", decoded, valid)
	}
	// 非法行保留原行，不被丢弃也不被部分改写。
	mixed := []agentua.Rule{{Pattern: "^(x)"}, {Pattern: "("}}
	if got, want := agentua.MarshalRules(mixed), `[{"source":"header","header":"User-Agent","pattern":"^(x)"},{"pattern":"("}]`; got != want {
		t.Fatalf("MarshalRules(invalid item) = %q, want %q", got, want)
	}
}

func TestIdentifyRulesSourceAndHeader(t *testing.T) {
	rules, err := agentua.DecodeIdentifyRules([]byte(`[
		{"pattern":"^(ua)"},
		{"source":"header","header":"x-agent-name","pattern":"^([A-Za-z]+)$"},
		{"source":"system_prompt","pattern":"^You are Hermes","name":"hermes"}
	]`))
	if err != nil {
		t.Fatalf("DecodeIdentifyRules: %v", err)
	}
	if rules[0].Source != "header" || rules[0].Header != "User-Agent" {
		t.Fatalf("default header normalize = %+v", rules[0])
	}
	if rules[1].Header != "X-Agent-Name" {
		t.Fatalf("CanonicalHeaderKey = %q, want X-Agent-Name", rules[1].Header)
	}
	if rules[2].Header != "" {
		t.Fatalf("prompt rule header = %q, want empty", rules[2].Header)
	}
}

func TestIdentifyRulesRejectSensitiveHeadersAndLimits(t *testing.T) {
	cases := []string{
		`[{"source":"header","header":"Authorization","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"header","header":"COOKIE","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"header","header":"x-api-key","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"header","header":"x-api-token","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"bogus","pattern":"^a$","name":"a"}]`,
		`[{"source":"system_prompt","header":"X-Foo","pattern":"^a$","name":"a"}]`,
		`[{"source":"header","header":"Bad Header Name","pattern":"^a$","name":"a"}]`,
		`[{"source":"header","header":"X-Api-Key2","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"header","header":"Proxy-Authorization","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"header","header":"Set-Cookie","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"header","header":"Api-Key","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"header","header":"X-Auth-Token","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"header","header":"X-Access-Token","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"header","header":"X-Api-Secret-Key-Id","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"header","header":"X-Header:Injected","pattern":"^([A-Za-z]+)$"}]`,
		`[{"source":"system_prompt","pattern":"^a","name":"UPPER"}]`,
	}
	for _, raw := range cases {
		if _, err := agentua.DecodeIdentifyRules([]byte(raw)); err == nil {
			t.Fatalf("expected error for %s", raw)
		}
	}
	if _, err := agentua.DecodeRules([]byte("{")); err == nil || !strings.HasPrefix(err.Error(), "agent_ua_rules") {
		t.Fatalf("legacy prefix err = %v", err)
	}
	if _, err := agentua.DecodeIdentifyRules([]byte("{")); err == nil || !strings.HasPrefix(err.Error(), "agent_identify_rules") {
		t.Fatalf("identify prefix err = %v", err)
	}
	many := make([]agentua.Rule, 101)
	for i := range many {
		many[i] = agentua.Rule{Source: "system_prompt", Pattern: "^x", Name: "x"}
	}
	rawMany, _ := json.Marshal(many)
	if _, err := agentua.DecodeIdentifyRules(rawMany); err == nil || !strings.HasPrefix(err.Error(), "agent_identify_rules must contain at most 100 items") {
		t.Fatalf("expected >100 rules rejected, got %v", err)
	}
	if _, err := agentua.DecodeRules(rawMany); err == nil || !strings.HasPrefix(err.Error(), "agent_ua_rules must contain at most 100 items") {
		t.Fatalf("expected >100 legacy rules rejected with legacy label, got %v", err)
	}
	// pattern 超 512 字节拒绝
	longPat := strings.Repeat("a", 513)
	rawLong, _ := json.Marshal([]agentua.Rule{{Source: "system_prompt", Pattern: longPat, Name: "x"}})
	if _, err := agentua.DecodeIdentifyRules(rawLong); err == nil {
		t.Fatal("expected >512 byte pattern rejected")
	}
	// 512 字节整好允许
	exactPat := strings.Repeat("a", 511) + "b"
	rawExact, _ := json.Marshal([]agentua.Rule{{Source: "system_prompt", Pattern: exactPat, Name: "x"}})
	if _, err := agentua.DecodeIdentifyRules(rawExact); err != nil {
		t.Fatalf("512 byte pattern should be accepted: %v", err)
	}
}

func TestCompileRulesValidatesAndNormalizes(t *testing.T) {
	if _, err := agentua.CompileRules([]agentua.Rule{{Header: "Authorization", Pattern: "^(a)"}}); err == nil {
		t.Fatal("CompileRules should reject credential header")
	}
	if _, err := agentua.CompileRules([]agentua.Rule{{Source: "system_prompt", Pattern: "^x", Name: "x"}}); err != nil {
		t.Fatalf("CompileRules(valid prompt rule) = %v", err)
	}
}

func TestReplaceUserAgentRulesKeepsPromptBeforeCatchAll(t *testing.T) {
	current := []agentua.Rule{
		{Source: "header", Header: "User-Agent", Pattern: "^(codex)"},
		{Source: "system_prompt", Header: "", Pattern: "^You are OpenClaw", Name: "openclaw"},
		{Source: "header", Header: "X-Custom", Pattern: "^([A-Za-z]+)"},
		{Source: "header", Header: "User-Agent", Pattern: agentua.DefaultCatchAllPattern},
	}
	incoming := []agentua.Rule{
		{Source: "header", Header: "User-Agent", Pattern: "^(codex2)"},
		{Source: "header", Header: "User-Agent", Pattern: agentua.DefaultCatchAllPattern},
	}
	got := agentua.ReplaceUserAgentRules(current, incoming)
	if len(got) != 4 || got[0].Pattern != "^(codex2)" ||
		got[1].Source != "system_prompt" || got[2].Header != "X-Custom" || got[3].Pattern != agentua.DefaultCatchAllPattern {
		t.Fatalf("merged order wrong: %+v", got)
	}
	if cleared := agentua.ReplaceUserAgentRules(current, nil); len(cleared) != 0 || cleared == nil {
		t.Fatalf("expected non-nil empty list, got %#v", cleared)
	}
}

func TestCanonicalName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Codex_CLI", "codex_cli"},
		{"foo@bar baz", "foobarbaz"},
		{"my.agent/1.0", "my.agent1.0"},
		{strings.Repeat("a", 70), strings.Repeat("a", 64)},
		{"", ""},
	}
	for _, tc := range cases {
		if got := agentua.CanonicalName(tc.in); got != tc.want {
			t.Errorf("CanonicalName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func compileRules(t *testing.T, raw string) *agentua.Rules {
	t.Helper()
	rules, err := agentua.DecodeRules([]byte(raw))
	if err != nil {
		t.Fatalf("DecodeRules(%s) error = %v", raw, err)
	}
	compiled, err := agentua.CompileRules(rules)
	if err != nil {
		t.Fatalf("CompileRules(%s) error = %v", raw, err)
	}
	return compiled
}

func TestRulesParse(t *testing.T) {
	t.Run("capture rule has priority over fixed rule", func(t *testing.T) {
		rules := compileRules(t, `[{"pattern":"^(foo)"},{"pattern":"^foo","name":"fixed"}]`)
		if got := rules.Parse("foo/1"); got != "foo" {
			t.Errorf("Parse(%q) = %q, want %q", "foo/1", got, "foo")
		}
	})
	t.Run("fixed rule has priority over capture rule", func(t *testing.T) {
		rules := compileRules(t, `[{"pattern":"^foo","name":"fixed"},{"pattern":"^(foo)"}]`)
		if got := rules.Parse("foo/1"); got != "fixed" {
			t.Errorf("Parse(%q) = %q, want %q", "foo/1", got, "fixed")
		}
	})
	t.Run("empty capture continues to next rule", func(t *testing.T) {
		rules := compileRules(t, `[{"pattern":"^cli(apple)?"},{"pattern":"^([^/;]+)"}]`)
		if got := rules.Parse("cli-1.0"); got != "cli-1.0" {
			t.Errorf("Parse(%q) = %q, want %q", "cli-1.0", got, "cli-1.0")
		}
	})
	t.Run("capture is canonicalized", func(t *testing.T) {
		rules := compileRules(t, `[{"pattern":"^(.*)"}]`)
		if got := rules.Parse("  My.Agent@X/1  "); got != "my.agentx1" {
			t.Errorf("Parse(%q) = %q, want %q", "  My.Agent@X/1  ", got, "my.agentx1")
		}
		if got, want := rules.Parse(strings.Repeat("A", 70)), strings.Repeat("a", 64); got != want {
			t.Errorf("Parse(70 A) = %q, want %q", got, want)
		}
	})
	t.Run("user agent is trimmed", func(t *testing.T) {
		rules := compileRules(t, `[{"pattern":"^(codex)"}]`)
		if got := rules.Parse(" codex/1"); got != "codex" {
			t.Errorf("Parse(%q) = %q, want %q", " codex/1", got, "codex")
		}
	})
	t.Run("fixed name rule ignores case", func(t *testing.T) {
		rules := compileRules(t, `[{"pattern":"(?i)^codebuddy[-_ ]?ide","name":"codebuddy-ide"}]`)
		if got := rules.Parse("CodeBuddyIDE/2"); got != "codebuddy-ide" {
			t.Errorf("Parse(%q) = %q, want %q", "CodeBuddyIDE/2", got, "codebuddy-ide")
		}
	})
	t.Run("no match returns empty", func(t *testing.T) {
		rules := compileRules(t, `[{"pattern":"^(codex)"}]`)
		for _, ua := range []string{"curl/8.5.0", "", "   "} {
			if got := rules.Parse(ua); got != "" {
				t.Errorf("Parse(%q) = %q, want %q", ua, got, "")
			}
		}
	})
	t.Run("nil receiver returns empty", func(t *testing.T) {
		var r *agentua.Rules
		if got := r.Parse("x"); got != "" {
			t.Errorf("nil Parse(%q) = %q, want %q", "x", got, "")
		}
	})
}

// TestRulesMatch 覆盖命中结果带上规则下标与原始正则，以及未命中时的零值结果。
func TestRulesMatch(t *testing.T) {
	const codexPattern = "(?i)^(codex)(?:[-_]|[/;(\\s]|$)"
	raw := agentua.MarshalRules([]agentua.Rule{
		{Pattern: codexPattern},
		{Pattern: "^Keep/", Name: "keep"},
		{Pattern: agentua.DefaultCatchAllPattern},
	})
	rules, err := agentua.DecodeRules([]byte(raw))
	if err != nil {
		t.Fatalf("DecodeRules(%s) error = %v", raw, err)
	}
	compiled, err := agentua.CompileRules(rules)
	if err != nil {
		t.Fatalf("CompileRules(%s) error = %v", raw, err)
	}

	cases := []struct {
		name string
		ua   string
		want agentua.MatchResult
	}{
		{"capture rule", "Codex/1.0", agentua.MatchResult{Name: "codex", RuleIndex: 0, Pattern: codexPattern, Source: "header", Header: "User-Agent"}},
		{"fixed name rule", "Keep/1.0", agentua.MatchResult{Name: "keep", RuleIndex: 1, Pattern: "^Keep/", Source: "header", Header: "User-Agent"}},
		{"catch all", "Unknown/1.0 (Linux)", agentua.MatchResult{Name: "unknown", RuleIndex: 2, Pattern: agentua.DefaultCatchAllPattern, Source: "header", Header: "User-Agent"}},
		{"empty", "", agentua.MatchResult{RuleIndex: -1}},
		{"spaces only", "   ", agentua.MatchResult{RuleIndex: -1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := compiled.Match(tc.ua); got != tc.want {
				t.Errorf("Match(%q) = %+v, want %+v", tc.ua, got, tc.want)
			}
		})
	}
}

// TestRulesMatch_ParseUnchanged 覆盖：Parse 与 Match 对默认规则既有用例的结果一致。
func TestRulesMatch_ParseUnchanged(t *testing.T) {
	rules := compileDefaultRules(t)
	// 与 defaults_test.go 的 TestDefaultRulesMatchLegacyCases 相同的 User-Agent 用例。
	uas := []string{
		"codex_cli_rs/0.55.0 (Ubuntu 24.04; x86_64) codex_cli_rs",
		"codex-tui/0.55.0 (Linux; x86_64)",
		"Codex_CLI/1.0",
		"deepseek-harness/0.9.1 (+https://github.com/deepseek-ai/deepseek-harness) dsh-profile/web",
		"dsh/1.0",
		"CLI/2.189.0 CodeBuddy/2.189.0",
		"CodeBuddy/2.185.0 CLI/2.185.0",
		"CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/0.2.0",
		"CodeBuddy/2.185.0",
		"codex_exec/0.175.0 (Linux Unknown; x86_64) codebuddy/1.122.1 (codex_exec; 0.175.0)",
		"codex-tui/0.175.0 (Linux Unknown; x86_64) codebuddy/1.122.1 (codex-tui; 0.175.0)",
		"CLI/2.0 SomethingElse/1.0",
		"WorkBuddy/5.11.3 WorkBuddy/5.11.3 CLI/2.176.0",
		"WorkBuddy",
		"cursor/0.42",
		"curl/8.5.0",
		"Go-http-client/1.1",
		"OpenAI/1.2",
		"bad product/1.0",
		"foo@bar/1",
		strings.Repeat("a", 80) + "/1",
		"",
		"   ",
		"/1.0",
		"(X11)",
		"codebuddy-ide/1.0 CLI/2.0",
	}
	for _, ua := range uas {
		t.Run(ua, func(t *testing.T) {
			if got, want := rules.Match(ua).Name, rules.Parse(ua); got != want {
				t.Errorf("Match(%q).Name = %q, Parse(%q) = %q", ua, got, ua, want)
			}
		})
	}
}

func TestMatchInputLazyAndSources(t *testing.T) {
	decoded, err := agentua.DecodeIdentifyRules([]byte(`[
		{"source":"header","header":"User-Agent","pattern":"^OpenClawUA","name":"oc-ua"},
		{"source":"system_prompt","pattern":"^You are OpenClaw","name":"openclaw"},
		{"source":"system_prompt","pattern":"^You are","name":"hermes"},
		{"source":"header","header":"X-Agent","pattern":"^([A-Za-z]+)$"}
	]`))
	if err != nil {
		t.Fatalf("DecodeIdentifyRules: %v", err)
	}
	compiled, err := agentua.CompileRules(decoded)
	if err != nil {
		t.Fatalf("CompileRules: %v", err)
	}

	t.Run("header 先命中不调闭包", func(t *testing.T) {
		counter := 0
		got := compiled.MatchInput(agentua.Input{
			HeaderValue: func(name string) string {
				if name == "User-Agent" {
					return "OpenClawUA/1.0"
				}
				return ""
			},
			SystemPrompt: func() string {
				counter++
				return "You are OpenClaw"
			},
		})
		want := agentua.MatchResult{Name: "oc-ua", RuleIndex: 0, Pattern: "^OpenClawUA", Source: "header", Header: "User-Agent"}
		if got != want || counter != 0 {
			t.Fatalf("MatchInput = %+v, counter = %d, want %+v, 0", got, counter, want)
		}
	})

	t.Run("prompt 多条检查只调一次闭包", func(t *testing.T) {
		counter := 0
		got := compiled.MatchInput(agentua.Input{
			HeaderValue: func(name string) string {
				if name == "User-Agent" {
					return "OpenAI/JS 7.68.0"
				}
				return ""
			},
			SystemPrompt: func() string {
				counter++
				return "You are OpenClaw."
			},
		})
		want := agentua.MatchResult{Name: "openclaw", RuleIndex: 1, Pattern: "^You are OpenClaw", Source: "system_prompt", Header: ""}
		if got != want || counter != 1 {
			t.Fatalf("MatchInput = %+v, counter = %d, want %+v, 1", got, counter, want)
		}
	})

	t.Run("匹配串限定前 8192 字节", func(t *testing.T) {
		promptRules, err := agentua.DecodeIdentifyRules([]byte(`[{"source":"system_prompt","pattern":"MAGIC","name":"magic"}]`))
		if err != nil {
			t.Fatalf("DecodeIdentifyRules: %v", err)
		}
		promptCompiled, err := agentua.CompileRules(promptRules)
		if err != nil {
			t.Fatalf("CompileRules: %v", err)
		}
		if got := promptCompiled.MatchInput(agentua.Input{
			SystemPrompt: func() string { return strings.Repeat("x", 8192) + "MAGIC" },
		}); got.RuleIndex != -1 {
			t.Fatalf("MAGIC beyond 8192 bytes matched: %+v", got)
		}
		if got := promptCompiled.MatchInput(agentua.Input{
			SystemPrompt: func() string { return "MAGIC" + strings.Repeat("x", 8192) },
		}); got.RuleIndex != 0 || got.Name != "magic" || got.Source != "system_prompt" {
			t.Fatalf("MAGIC within first 10 bytes did not match: %+v", got)
		}
	})

	t.Run("捕获组转小写与未命中", func(t *testing.T) {
		got := compiled.MatchInput(agentua.Input{
			HeaderValue: func(name string) string {
				if name == "X-Agent" {
					return "Hermes"
				}
				return ""
			},
			SystemPrompt: func() string { return "unknown prompt" },
		})
		want := agentua.MatchResult{Name: "hermes", RuleIndex: 3, Pattern: "^([A-Za-z]+)$", Source: "header", Header: "X-Agent"}
		if got != want {
			t.Fatalf("MatchInput = %+v, want %+v", got, want)
		}

		miss := compiled.MatchInput(agentua.Input{
			HeaderValue:  func(name string) string { return "" },
			SystemPrompt: func() string { return "" },
		})
		if miss.RuleIndex != -1 || miss.Source != "" || miss.Header != "" {
			t.Fatalf("expected miss, got %+v", miss)
		}

		nilFuncs := compiled.MatchInput(agentua.Input{})
		if nilFuncs.RuleIndex != -1 || nilFuncs.Source != "" {
			t.Fatalf("nil closures expected miss, got %+v", nilFuncs)
		}
	})
}
