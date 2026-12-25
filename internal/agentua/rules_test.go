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
	"reflect"
	"strings"
	"testing"

	"aigate/internal/agentua"
)

func TestDecodeRulesValid(t *testing.T) {
	rules, err := agentua.DecodeRules([]byte(`[{"pattern":"^(codex)"}]`))
	if err != nil {
		t.Fatalf("DecodeRules() error = %v", err)
	}
	if len(rules) != 1 || rules[0].Name != "" {
		t.Fatalf("DecodeRules() = %+v, want one rule with empty name", rules)
	}

	rules, err = agentua.DecodeRules([]byte(`[{"pattern":"^codex","name":"codex"}]`))
	if err != nil {
		t.Fatalf("DecodeRules() error = %v", err)
	}
	if len(rules) != 1 || rules[0].Name != "codex" {
		t.Fatalf("DecodeRules() = %+v, want one rule named codex", rules)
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
	rules := []agentua.Rule{{Pattern: "^x"}, {Pattern: "^y", Name: "y"}}
	if got, want := agentua.MarshalRules(rules), `[{"pattern":"^x"},{"pattern":"^y","name":"y"}]`; got != want {
		t.Fatalf("MarshalRules() = %q, want %q", got, want)
	}
	valid := []agentua.Rule{{Pattern: "^(x)"}, {Pattern: "^y", Name: "y"}}
	decoded, err := agentua.DecodeRules([]byte(agentua.MarshalRules(valid)))
	if err != nil {
		t.Fatalf("DecodeRules() error = %v", err)
	}
	if !reflect.DeepEqual(decoded, valid) {
		t.Fatalf("round trip = %+v, want %+v", decoded, valid)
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
