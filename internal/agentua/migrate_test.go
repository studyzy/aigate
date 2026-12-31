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
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/agentua"
)

func matchWith(ua, sysPrompt string, compiled *agentua.Rules) agentua.MatchResult {
	return compiled.MatchInput(agentua.Input{
		HeaderValue: func(name string) string {
			if strings.EqualFold(name, agentua.DefaultHeaderName) {
				return ua
			}
			return ""
		},
		SystemPrompt: func() string { return sysPrompt },
	})
}

func TestMigrateDefaultMatchesFreshSeed(t *testing.T) {
	fresh, err := agentua.DecodeIdentifyRules(agentua.DefaultIdentifyRulesJSON())
	if err != nil {
		t.Fatalf("DecodeIdentifyRules(DefaultIdentifyRulesJSON()) error = %v", err)
	}
	migratedRaw, err := agentua.MigrateIdentifyRules(string(agentua.DefaultRulesJSON()))
	if err != nil {
		t.Fatalf("MigrateIdentifyRules(DefaultRulesJSON()) error = %v", err)
	}
	migrated, err := agentua.DecodeIdentifyRules([]byte(migratedRaw))
	if err != nil {
		t.Fatalf("DecodeIdentifyRules(migrated) error = %v", err)
	}
	if !reflect.DeepEqual(fresh, migrated) {
		t.Fatalf("fresh seed != migrated default:\nfresh=%+v\nmigrated=%+v", fresh, migrated)
	}
	if len(migrated) != 11 {
		t.Fatalf("len(migrated) = %d, want 11", len(migrated))
	}

	wantOpenClaw := agentua.Rule{
		Source:  agentua.SourceSystemPrompt,
		Pattern: "^You are a personal assistant running inside OpenClaw",
		Name:    "openclaw",
	}
	if migrated[8] != wantOpenClaw {
		t.Errorf("migrated[8] = %+v, want %+v", migrated[8], wantOpenClaw)
	}
	wantHermes := agentua.Rule{
		Source:  agentua.SourceSystemPrompt,
		Pattern: "^You are Hermes Agent, built by Nous Research",
		Name:    "hermes",
	}
	if migrated[9] != wantHermes {
		t.Errorf("migrated[9] = %+v, want %+v", migrated[9], wantHermes)
	}
	if migrated[10].Pattern != agentua.DefaultCatchAllPattern {
		t.Errorf("migrated[10].Pattern = %q, want %q", migrated[10].Pattern, agentua.DefaultCatchAllPattern)
	}

	compiled, err := agentua.CompileRules(migrated)
	if err != nil {
		t.Fatalf("CompileRules(migrated) error = %v", err)
	}

	got := matchWith("OpenAI/JS 7.68.0", "You are a personal assistant running inside OpenClaw. Match the user's technical level.", compiled)
	if got.Name != "openclaw" || got.RuleIndex != 8 {
		t.Errorf("openclaw match = %+v, want Name=openclaw RuleIndex=8", got)
	}

	got = matchWith("OpenAI/JS 7.68.0", "You are Hermes Agent, built by Nous Research. Be direct...", compiled)
	if got.Name != "hermes" || got.RuleIndex != 9 {
		t.Errorf("hermes match = %+v, want Name=hermes RuleIndex=9", got)
	}

	got = matchWith("OpenAI/Python 2.20.0", "Act as an expert software developer.", compiled)
	if got.Name != "openai" || got.RuleIndex != 10 {
		t.Errorf("fallback match = %+v, want Name=openai RuleIndex=10", got)
	}
}

func TestMigratePreservesCustomLegacyRules(t *testing.T) {
	t.Run("custom without catch-all", func(t *testing.T) {
		raw, err := agentua.MigrateIdentifyRules(`[{"pattern":"^mybot/","name":"mybot"}]`)
		if err != nil {
			t.Fatalf("MigrateIdentifyRules error = %v", err)
		}
		rules, err := agentua.DecodeIdentifyRules([]byte(raw))
		if err != nil {
			t.Fatalf("DecodeIdentifyRules error = %v", err)
		}
		if len(rules) != 3 {
			t.Fatalf("len(rules) = %d, want 3: %+v", len(rules), rules)
		}
		if rules[0].Name != "mybot" || rules[0].Pattern != "^mybot/" {
			t.Errorf("rules[0] = %+v, want custom mybot", rules[0])
		}
		if rules[1].Name != "openclaw" || rules[1].Source != agentua.SourceSystemPrompt {
			t.Errorf("rules[1] = %+v, want openclaw system_prompt", rules[1])
		}
		if rules[2].Name != "hermes" || rules[2].Source != agentua.SourceSystemPrompt {
			t.Errorf("rules[2] = %+v, want hermes system_prompt", rules[2])
		}
	})

	t.Run("insert before User-Agent catch-all", func(t *testing.T) {
		legacyBytes, err := json.Marshal([]agentua.Rule{
			{Pattern: "^mybot/", Name: "mybot"},
			{Pattern: agentua.DefaultCatchAllPattern},
		})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := agentua.MigrateIdentifyRules(string(legacyBytes))
		if err != nil {
			t.Fatalf("MigrateIdentifyRules error = %v", err)
		}
		rules, err := agentua.DecodeIdentifyRules([]byte(raw))
		if err != nil {
			t.Fatalf("DecodeIdentifyRules error = %v", err)
		}
		if len(rules) != 4 {
			t.Fatalf("len(rules) = %d, want 4: %+v", len(rules), rules)
		}
		if rules[0].Name != "mybot" {
			t.Errorf("rules[0] = %+v, want mybot", rules[0])
		}
		if rules[1].Name != "openclaw" || rules[2].Name != "hermes" {
			t.Errorf("rules[1..2] = %+v, want openclaw then hermes", rules[1:3])
		}
		if rules[3].Pattern != agentua.DefaultCatchAllPattern {
			t.Errorf("rules[3].Pattern = %q, want DefaultCatchAllPattern", rules[3].Pattern)
		}
	})

	t.Run("dedup existing system_prompt by name or pattern", func(t *testing.T) {
		legacy := `[
			{"source":"system_prompt","pattern":"^Custom OpenClaw prompt","name":"openclaw"},
			{"source":"system_prompt","pattern":"^You are Hermes Agent, built by Nous Research","name":"custom-hermes"},
			{"source":"header","header":"X-Agent","pattern":"^([^/;(\\s]+)"}
		]`
		raw, err := agentua.MigrateIdentifyRules(legacy)
		if err != nil {
			t.Fatalf("MigrateIdentifyRules error = %v", err)
		}
		rules, err := agentua.DecodeIdentifyRules([]byte(raw))
		if err != nil {
			t.Fatalf("DecodeIdentifyRules error = %v", err)
		}
		if len(rules) != 3 {
			t.Fatalf("len(rules) = %d, want 3: %+v", len(rules), rules)
		}
		if rules[2].Header != "X-Agent" {
			t.Errorf("rules[2].Header = %q, want X-Agent (non-UA catch-all must not be anchor)", rules[2].Header)
		}
	})
}

// makeLegacyUARulesJSON 构造 count 条合法旧 UA 规则：前 count-1 条为固定名称规则，
// 最后一条为默认 User-Agent 兜底规则。
func makeLegacyUARulesJSON(t *testing.T, count int) string {
	t.Helper()
	rules := make([]agentua.Rule, 0, count)
	for i := 0; i < count-1; i++ {
		rules = append(rules, agentua.Rule{
			Pattern: fmt.Sprintf("^legacytool%d/", i),
			Name:    fmt.Sprintf("legacytool%d", i),
		})
	}
	rules = append(rules, agentua.Rule{Pattern: agentua.DefaultCatchAllPattern})
	raw, err := json.Marshal(rules)
	if err != nil {
		t.Fatalf("marshal legacy rules: %v", err)
	}
	return string(raw)
}

func TestMigrateIdentifyRulesNearMaxRules(t *testing.T) {
	t.Run("99 legacy rules insert only available builtins and keep all user rules", func(t *testing.T) {
		legacyRaw := makeLegacyUARulesJSON(t, 99)
		legacy, err := agentua.DecodeRules([]byte(legacyRaw))
		if err != nil {
			t.Fatalf("DecodeRules(legacy): %v", err)
		}
		raw, err := agentua.MigrateIdentifyRules(legacyRaw)
		if err != nil {
			t.Fatalf("MigrateIdentifyRules: %v", err)
		}
		rules, err := agentua.DecodeIdentifyRules([]byte(raw))
		if err != nil {
			t.Fatalf("DecodeIdentifyRules(migrated): %v", err)
		}
		if len(rules) != 100 {
			t.Fatalf("len(rules) = %d, want 100 (99 user + 1 builtin)", len(rules))
		}
		for i := 0; i < 98; i++ {
			if rules[i].Pattern != legacy[i].Pattern || rules[i].Name != legacy[i].Name {
				t.Fatalf("rules[%d] = %+v, want preserved legacy rule %+v", i, rules[i], legacy[i])
			}
		}
		if rules[98].Name != "openclaw" || rules[98].Source != agentua.SourceSystemPrompt {
			t.Errorf("rules[98] = %+v, want builtin openclaw system_prompt rule", rules[98])
		}
		if rules[99].Pattern != agentua.DefaultCatchAllPattern {
			t.Errorf("rules[99].Pattern = %q, want catch-all still last", rules[99].Pattern)
		}
	})

	t.Run("100 legacy rules insert zero builtins and keep all user rules", func(t *testing.T) {
		legacyRaw := makeLegacyUARulesJSON(t, 100)
		legacy, err := agentua.DecodeRules([]byte(legacyRaw))
		if err != nil {
			t.Fatalf("DecodeRules(legacy): %v", err)
		}
		raw, err := agentua.MigrateIdentifyRules(legacyRaw)
		if err != nil {
			t.Fatalf("MigrateIdentifyRules: %v", err)
		}
		rules, err := agentua.DecodeIdentifyRules([]byte(raw))
		if err != nil {
			t.Fatalf("DecodeIdentifyRules(migrated): %v", err)
		}
		if len(rules) != 100 {
			t.Fatalf("len(rules) = %d, want 100", len(rules))
		}
		for i := range rules {
			if rules[i].Pattern != legacy[i].Pattern || rules[i].Name != legacy[i].Name {
				t.Fatalf("rules[%d] = %+v, want unchanged legacy rule %+v", i, rules[i], legacy[i])
			}
			if rules[i].Source == agentua.SourceSystemPrompt {
				t.Fatalf("rules[%d] unexpectedly contains builtin prompt rule when full", i)
			}
		}
	})
}

func TestMigrateFailsOnCorruptLegacy(t *testing.T) {
	got, err := agentua.MigrateIdentifyRules("{")
	if err == nil {
		t.Fatalf("MigrateIdentifyRules({) expected error, got %q", got)
	}

	got, err = agentua.MigrateIdentifyRules("")
	if err != nil {
		t.Fatalf("MigrateIdentifyRules(\"\") error = %v", err)
	}
	if got != string(agentua.DefaultIdentifyRulesJSON()) {
		t.Errorf("MigrateIdentifyRules(\"\") = %q, want DefaultIdentifyRulesJSON()", got)
	}
}
