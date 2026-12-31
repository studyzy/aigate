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
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/model"
)

// compileWorkdirTestRules 编译测试用工作目录规则。
func compileWorkdirTestRules(t *testing.T, rules []agentua.WorkdirRule) *agentua.WorkdirRules {
	t.Helper()
	compiled, err := agentua.CompileWorkdirRules(rules)
	if err != nil {
		t.Fatalf("CompileWorkdirRules: %v", err)
	}
	return compiled
}

// workdirRulesJSONCount 生成指定条数的合法规则 JSON 数组。
func workdirRulesJSONCount(n int) string {
	items := make([]string, n)
	for i := range items {
		items[i] = `{"agent":"codex","pattern":"(x)"}`
	}
	return "[" + strings.Join(items, ",") + "]"
}

// TestDecodeWorkdirRulesValidation 覆盖工作目录规则的解码与校验口径。
func TestDecodeWorkdirRulesValidation(t *testing.T) {
	rules, err := agentua.DecodeWorkdirRules([]byte(`[{"agent":"codex","pattern":"<cwd>([^<]+)</cwd>"}]`))
	if err != nil {
		t.Fatalf("DecodeWorkdirRules(valid): %v", err)
	}
	if len(rules) != 1 || rules[0].Agent != "codex" || rules[0].Pattern != "<cwd>([^<]+)</cwd>" {
		t.Fatalf("DecodeWorkdirRules(valid) = %+v, want one codex rule", rules)
	}

	badCases := []struct {
		name string
		raw  string
	}{
		{name: "null", raw: "null"},
		{name: "object", raw: "{}"},
		{name: "invalid json", raw: "{"},
		{name: "unknown field", raw: `[{"agent":"codex","pattern":"(x)","extra":true}]`},
		{name: "empty agent", raw: `[{"agent":"","pattern":"(x)"}]`},
		{name: "non-canonical agent", raw: `[{"agent":"Codex","pattern":"(x)"}]`},
		{name: "empty pattern", raw: `[{"agent":"codex","pattern":""}]`},
		{name: "whitespace pattern", raw: `[{"agent":"codex","pattern":"   "}]`},
		{name: "invalid regex", raw: `[{"agent":"codex","pattern":"("}]`},
		{name: "zero groups", raw: `[{"agent":"codex","pattern":"abc"}]`},
		{name: "two groups", raw: `[{"agent":"codex","pattern":"(a)(b)"}]`},
		{name: "101 rules", raw: workdirRulesJSONCount(101)},
		{name: "pattern 513 bytes", raw: `[{"agent":"codex","pattern":"(` + strings.Repeat("a", 511) + `)"}]`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := agentua.DecodeWorkdirRules([]byte(tc.raw)); err == nil {
				t.Fatalf("DecodeWorkdirRules(%q) = nil, want error", tc.raw)
			} else if !strings.HasPrefix(err.Error(), "agent_workdir_rules") {
				t.Fatalf("DecodeWorkdirRules(%q) err = %q, want prefix agent_workdir_rules", tc.raw, err.Error())
			}
		})
	}

	for _, raw := range []string{`[{"agent":"codex","pattern":"abc"}]`, `[{"agent":"codex","pattern":"(a)(b)"}]`} {
		_, err := agentua.DecodeWorkdirRules([]byte(raw))
		if err == nil || !strings.Contains(err.Error(), "must contain exactly one capture group") {
			t.Fatalf("DecodeWorkdirRules(%q) err = %v, want exactly-one-capture-group error", raw, err)
		}
	}
	if _, err := agentua.DecodeWorkdirRules([]byte(`[{"agent":"codex","pattern":"(` + strings.Repeat("a", 511) + `)"}]`)); err == nil || !strings.Contains(err.Error(), "at most 512 bytes") {
		t.Fatalf("pattern 513 bytes err = %v, want at-most-512-bytes error", err)
	}

	defaultRules, err := agentua.DecodeWorkdirRules(agentua.DefaultWorkdirRulesJSON())
	if err != nil {
		t.Fatalf("DecodeWorkdirRules(DefaultWorkdirRulesJSON()): %v", err)
	}
	wantAgents := []string{"codex", "kilo-code", "dsh"}
	if len(defaultRules) != len(wantAgents) {
		t.Fatalf("default workdir rules = %d, want %d", len(defaultRules), len(wantAgents))
	}
	for i, want := range wantAgents {
		if defaultRules[i].Agent != want {
			t.Fatalf("default workdir rule[%d].agent = %q, want %q", i, defaultRules[i].Agent, want)
		}
	}
	if _, err := agentua.CompileWorkdirRules(defaultRules); err != nil {
		t.Fatalf("CompileWorkdirRules(default): %v", err)
	}
}

// TestWorkdirRulesExtract 覆盖按 Agent 精确匹配、默认规则样例、捕获合法性过滤与规则顺序。
func TestWorkdirRulesExtract(t *testing.T) {
	rules := compileWorkdirTestRules(t, []agentua.WorkdirRule{
		{Agent: "codex", Pattern: `<cwd>([^<\r\n]+)</cwd>`},
		{Agent: "kilo-code", Pattern: `(?m)^Working directory: ([^\r\n]+)$`},
		{Agent: "dsh", Pattern: `Current working directory: "?([^"\r\n]+)"?`},
	})

	if got := rules.Extract("codex", "<environment_context>\n<cwd>/tmp</cwd>\n</environment_context>"); got != "/tmp" {
		t.Fatalf("Extract(codex) = %q, want /tmp", got)
	}
	if got := rules.Extract("kilo-code", "<environment_details>\nWorking directory: /work\nWorkspace root folder: /work\n</environment_details>"); got != "/work" {
		t.Fatalf("Extract(kilo-code) = %q, want /work", got)
	}
	if got := rules.Extract("dsh", `Current working directory: "/code/woa.com/cvm-openclaw/AIGate".`); got != "/code/woa.com/cvm-openclaw/AIGate" {
		t.Fatalf("Extract(dsh) = %q, want /code/woa.com/cvm-openclaw/AIGate", got)
	}
	if got := rules.Extract("kilo-code", "<environment_context>\n<cwd>/tmp</cwd>\n</environment_context>"); got != "" {
		t.Fatalf("Extract(kilo-code, codex prompt) = %q, want empty", got)
	}
	if got := rules.Extract("", "<cwd>/tmp</cwd>"); got != "" {
		t.Fatalf("Extract(empty agent) = %q, want empty", got)
	}
	if got := rules.Extract("codex", ""); got != "" {
		t.Fatalf("Extract(empty prompt) = %q, want empty", got)
	}
	var nilRules *agentua.WorkdirRules
	if got := nilRules.Extract("codex", "<cwd>/tmp</cwd>"); got != "" {
		t.Fatalf("nil Extract = %q, want empty", got)
	}
	if got := rules.Extract("codex", "<cwd>  /项目/目录  </cwd>"); got != "/项目/目录" {
		t.Fatalf("Extract(trim/UTF-8) = %q, want /项目/目录", got)
	}

	skipRules := compileWorkdirTestRules(t, []agentua.WorkdirRule{
		{Agent: "a", Pattern: `bad=([^\n]*)`},
		{Agent: "a", Pattern: `good=([^\n]+)`},
	})
	skipCases := []struct {
		name   string
		prompt string
	}{
		{name: "empty capture", prompt: "bad=\ngood=/ok"},
		{name: "whitespace capture", prompt: "bad=   \ngood=/ok"},
		{name: "over 512 bytes", prompt: "bad=" + strings.Repeat("a", 600) + "\ngood=/ok"},
		{name: "contains NUL", prompt: "bad=/x\x00y\ngood=/ok"},
	}
	for _, tc := range skipCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := skipRules.Extract("a", tc.prompt); got != "/ok" {
				t.Fatalf("Extract(a, %q) = %q, want /ok (skip invalid capture)", tc.prompt, got)
			}
		})
	}

	orderRules := compileWorkdirTestRules(t, []agentua.WorkdirRule{
		{Agent: "seq", Pattern: `first=([^\n]+)`},
		{Agent: "seq", Pattern: `second=([^\n]+)`},
	})
	if got := orderRules.Extract("seq", "second=/two\nfirst=/one"); got != "/one" {
		t.Fatalf("Extract(seq, order) = %q, want /one (rule order wins)", got)
	}
	if got := orderRules.Extract("seq", "first=/one\nfirst=/other"); got != "/one" {
		t.Fatalf("Extract(seq, first match) = %q, want /one (first match wins)", got)
	}
}

// TestPromptTextForRoute 覆盖三个入口协议的 Prompt 文本拼接、单部分头尾限额与 32 KiB 总上限。
func TestPromptTextForRoute(t *testing.T) {
	t.Run("chat", func(t *testing.T) {
		body := map[string]any{
			"messages": []any{
				map[string]any{"role": "system", "content": "SYS"},
				map[string]any{"role": "user", "content": "first"},
				map[string]any{"role": "assistant", "content": "ASSISTANT_TEXT"},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "text", "text": "second"},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
					map[string]any{"type": "input_text", "text": "third"},
				}},
				map[string]any{"role": "tool", "content": "TOOL_TEXT"},
			},
		}
		got := agentua.PromptTextForRoute("chat.completions", body)
		if want := "SYS\nfirst\nsecond\nthird"; got != want {
			t.Fatalf("PromptTextForRoute(chat) = %q, want %q", got, want)
		}
		if strings.Contains(got, "ASSISTANT_TEXT") || strings.Contains(got, "TOOL_TEXT") {
			t.Fatalf("PromptTextForRoute(chat) includes assistant/tool content: %q", got)
		}
	})

	t.Run("anthropic system blocks", func(t *testing.T) {
		body := map[string]any{
			"system": []any{
				map[string]any{"type": "text", "text": "SYS A"},
				map[string]any{"type": "text", "text": "SYS B"},
			},
			"messages": []any{
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "text", "text": "hello"},
					map[string]any{"type": "tool_result", "content": "TOOL_RESULT"},
				}},
				map[string]any{"role": "assistant", "content": "ASSISTANT_TEXT"},
				map[string]any{"role": "user", "content": "plain"},
			},
		}
		got := agentua.PromptTextForRoute("anthropic.messages", body)
		if want := "SYS A\nSYS B\nhello\nplain"; got != want {
			t.Fatalf("PromptTextForRoute(anthropic) = %q, want %q", got, want)
		}
		if strings.Contains(got, "TOOL_RESULT") || strings.Contains(got, "ASSISTANT_TEXT") {
			t.Fatalf("PromptTextForRoute(anthropic) includes tool/assistant content: %q", got)
		}
	})

	t.Run("anthropic system string", func(t *testing.T) {
		body := map[string]any{
			"system": "SYS",
			"messages": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		}
		if got := agentua.PromptTextForRoute("anthropic.messages", body); got != "SYS\nhi" {
			t.Fatalf("PromptTextForRoute(anthropic string system) = %q, want %q", got, "SYS\nhi")
		}
	})

	t.Run("responses string input", func(t *testing.T) {
		body := map[string]any{"instructions": "INS", "input": "USER INPUT"}
		if got := agentua.PromptTextForRoute("responses", body); got != "INS\nUSER INPUT" {
			t.Fatalf("PromptTextForRoute(responses string input) = %q, want %q", got, "INS\nUSER INPUT")
		}
	})

	t.Run("responses item array", func(t *testing.T) {
		body := map[string]any{
			"instructions": "INS",
			"input": []any{
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "U1"}}},
				map[string]any{"type": "function_call_output", "call_id": "c1", "output": "TOOL_OUT"},
				map[string]any{"role": "developer", "content": "D1"},
				map[string]any{"role": "assistant", "content": "ASSISTANT_TEXT"},
				map[string]any{"role": "system", "content": []any{map[string]any{"type": "input_text", "text": "S1"}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "U2"}}},
			},
		}
		got := agentua.PromptTextForRoute("responses", body)
		if want := "INS\nU1\nD1\nS1\nU2"; got != want {
			t.Fatalf("PromptTextForRoute(responses items) = %q, want %q", got, want)
		}
		if strings.Contains(got, "TOOL_OUT") || strings.Contains(got, "ASSISTANT_TEXT") {
			t.Fatalf("PromptTextForRoute(responses items) includes non-message content: %q", got)
		}
	})

	t.Run("huge system prompt still extracts user cwd", func(t *testing.T) {
		body := map[string]any{
			"messages": []any{
				map[string]any{"role": "system", "content": strings.Repeat("s", 40*1024)},
				map[string]any{"role": "user", "content": "<environment_context>\n<cwd>/tmp</cwd>\n</environment_context>"},
			},
		}
		prompt := agentua.PromptTextForRoute("chat.completions", body)
		rules, err := agentua.DecodeWorkdirRules(agentua.DefaultWorkdirRulesJSON())
		if err != nil {
			t.Fatalf("DecodeWorkdirRules(default): %v", err)
		}
		if got := compileWorkdirTestRules(t, rules).Extract("codex", prompt); got != "/tmp" {
			t.Fatalf("Extract(codex, huge system prompt) = %q, want /tmp", got)
		}
		if !utf8.ValidString(prompt) {
			t.Fatal("PromptTextForRoute(huge system) is not valid UTF-8")
		}
	})

	t.Run("long user message keeps tail environment_details", func(t *testing.T) {
		body := map[string]any{
			"messages": []any{
				map[string]any{"role": "system", "content": "short system prompt"},
				map[string]any{"role": "user", "content": strings.Repeat("x", 9000) +
					"\n\n<environment_details>\nWorking directory: /work\nWorkspace root folder: /work\n</environment_details>"},
			},
		}
		prompt := agentua.PromptTextForRoute("chat.completions", body)
		rules, err := agentua.DecodeWorkdirRules(agentua.DefaultWorkdirRulesJSON())
		if err != nil {
			t.Fatalf("DecodeWorkdirRules(default): %v", err)
		}
		if got := compileWorkdirTestRules(t, rules).Extract("kilo-code", prompt); got != "/work" {
			t.Fatalf("Extract(kilo-code, long user message) = %q, want /work", got)
		}
		if !utf8.ValidString(prompt) {
			t.Fatal("PromptTextForRoute(long user) is not valid UTF-8")
		}
	})

	t.Run("total cap 32 KiB", func(t *testing.T) {
		messages := make([]any, 0, 5)
		for i := 0; i < 5; i++ {
			messages = append(messages, map[string]any{"role": "user", "content": strings.Repeat("汉", 6000)})
		}
		body := map[string]any{"messages": messages}
		got := agentua.PromptTextForRoute("chat.completions", body)
		if len(got) > 32768 {
			t.Fatalf("len(PromptTextForRoute) = %d, want <= 32768", len(got))
		}
		if len(got) < 32768-1024 {
			t.Fatalf("len(PromptTextForRoute) = %d, want near the 32 KiB cap", len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatal("PromptTextForRoute capped text is not valid UTF-8")
		}
	})

	if got := agentua.PromptTextForRoute("embeddings", map[string]any{"messages": []any{}}); got != "" {
		t.Fatalf("PromptTextForRoute(unknown route) = %q, want empty", got)
	}
	if got := agentua.PromptTextForRoute("chat.completions", nil); got != "" {
		t.Fatalf("PromptTextForRoute(nil body) = %q, want empty", got)
	}
}

// setEngineWorkdirRules 把 agent_workdir_rules 设置写成指定原始文本。
func setEngineWorkdirRules(t *testing.T, store *model.Store, raw string) {
	t.Helper()
	if _, err := store.UpdateSettings(context.Background(), map[string]any{"agent_workdir_rules": raw}); err != nil {
		t.Fatalf("update agent_workdir_rules: %v", err)
	}
}

// TestEngineWorkdirRulesSeedAndReload 覆盖默认种子、Reload 生效、非法配置保留旧快照与显式清空。
func TestEngineWorkdirRulesSeedAndReload(t *testing.T) {
	ctx := context.Background()
	store := newEngineStore(t)
	engine := agentua.NewEngine(store)
	if err := engine.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	st, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if st.AgentWorkdirRules != string(agentua.DefaultWorkdirRulesJSON()) {
		t.Fatalf("AgentWorkdirRules = %q, want DefaultWorkdirRulesJSON", st.AgentWorkdirRules)
	}
	if got := engine.ExtractWorkdir("codex", "<cwd>/tmp</cwd>"); got != "/tmp" {
		t.Fatalf("ExtractWorkdir(codex) = %q, want /tmp", got)
	}
	if !engine.HasWorkdirRules("codex") {
		t.Fatal("HasWorkdirRules(codex) = false, want true")
	}
	if engine.HasWorkdirRules("unknown") {
		t.Fatal("HasWorkdirRules(unknown) = true, want false")
	}

	dshRules := `[{"agent":"dsh","pattern":"Current working directory: \"?([^\"\\r\\n]+)\"?"}]`
	setEngineWorkdirRules(t, store, dshRules)
	if err := engine.Reload(ctx); err != nil {
		t.Fatalf("Reload(dsh only): %v", err)
	}
	if got := engine.ExtractWorkdir("codex", "<cwd>/tmp</cwd>"); got != "" {
		t.Fatalf("ExtractWorkdir(codex) after Reload = %q, want empty", got)
	}
	if got := engine.ExtractWorkdir("dsh", `Current working directory: "/work".`); got != "/work" {
		t.Fatalf("ExtractWorkdir(dsh) after Reload = %q, want /work", got)
	}
	if !engine.HasWorkdirRules("dsh") || engine.HasWorkdirRules("codex") {
		t.Fatalf("HasWorkdirRules after Reload: dsh=%v codex=%v, want true/false", engine.HasWorkdirRules("dsh"), engine.HasWorkdirRules("codex"))
	}

	setEngineWorkdirRules(t, store, "{")
	if err := engine.Reload(ctx); err == nil {
		t.Fatal("Reload(invalid workdir rules) = nil, want error")
	}
	if got := engine.ExtractWorkdir("dsh", `Current working directory: "/work".`); got != "/work" {
		t.Fatalf("ExtractWorkdir(dsh) after invalid Reload = %q, want old snapshot /work", got)
	}

	setEngineWorkdirRules(t, store, "[]")
	if err := engine.Reload(ctx); err != nil {
		t.Fatalf("Reload([]): %v", err)
	}
	if engine.HasWorkdirRules("dsh") {
		t.Fatal("HasWorkdirRules(dsh) after Reload([]) = true, want false")
	}
	if got := engine.ExtractWorkdir("dsh", `Current working directory: "/work".`); got != "" {
		t.Fatalf("ExtractWorkdir(dsh) after Reload([]) = %q, want empty", got)
	}
	st, err = store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings after Reload([]): %v", err)
	}
	if st.AgentWorkdirRules != "[]" {
		t.Fatalf("AgentWorkdirRules = %q, want \"[]\"", st.AgentWorkdirRules)
	}

	fresh := agentua.NewEngine(store)
	if err := fresh.Start(ctx); err != nil {
		t.Fatalf("Start after explicit []: %v", err)
	}
	defer fresh.Stop()
	st, err = store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings after restart: %v", err)
	}
	if st.AgentWorkdirRules != "[]" {
		t.Fatalf("AgentWorkdirRules after restart = %q, want \"[]\" (must not reseed)", st.AgentWorkdirRules)
	}
	if fresh.HasWorkdirRules("codex") || fresh.HasWorkdirRules("dsh") {
		t.Fatal("restarted engine has workdir rules after explicit \"[]\"")
	}
}

// TestEngineWorkdirRulesReloadOnUninitializedFails 覆盖：识别规则有效但工作目录规则为空串时
// Reload 返回未初始化错误且不产生可用工作目录规则。
func TestEngineWorkdirRulesReloadOnUninitializedFails(t *testing.T) {
	ctx := context.Background()
	store := newEngineStore(t)
	if _, err := store.GetSettings(ctx); err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	setEngineRules(t, store, "[]")
	engine := agentua.NewEngine(store)
	err := engine.Reload(ctx)
	if err == nil || !strings.Contains(err.Error(), "agent_workdir_rules is not initialized") {
		t.Fatalf("Reload = %v, want agent_workdir_rules is not initialized", err)
	}
	if got := engine.ExtractWorkdir("codex", "<cwd>/tmp</cwd>"); got != "" {
		t.Fatalf("ExtractWorkdir after failed Reload = %q, want empty", got)
	}
	if engine.HasWorkdirRules("codex") {
		t.Fatal("HasWorkdirRules after failed Reload = true, want false")
	}
}

// TestEngineWorkdirNilAndBeforeStart 覆盖 nil 引擎与未启动引擎的方法安全返回空结果。
func TestEngineWorkdirNilAndBeforeStart(t *testing.T) {
	var nilEngine *agentua.Engine
	if got := nilEngine.ExtractWorkdir("codex", "<cwd>/tmp</cwd>"); got != "" {
		t.Fatalf("nil ExtractWorkdir = %q, want empty", got)
	}
	if nilEngine.HasWorkdirRules("codex") {
		t.Fatal("nil HasWorkdirRules = true, want false")
	}

	store := newEngineStore(t)
	engine := agentua.NewEngine(store)
	if got := engine.ExtractWorkdir("codex", "<cwd>/tmp</cwd>"); got != "" {
		t.Fatalf("ExtractWorkdir before Start = %q, want empty", got)
	}
	if engine.HasWorkdirRules("codex") {
		t.Fatal("HasWorkdirRules before Start = true, want false")
	}
}
