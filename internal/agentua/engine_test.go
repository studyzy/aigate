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
	"path/filepath"
	"testing"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// newEngineStore 创建隔离的 SQLite Store；AutoMigrate 会建好设置表。
func newEngineStore(t *testing.T) *model.Store {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "test.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// setEngineRules 把 agent_identify_rules 设置写成指定原始文本。
func setEngineRules(t *testing.T, store *model.Store, raw string) {
	t.Helper()
	if _, err := store.UpdateSettings(context.Background(), map[string]any{"agent_identify_rules": raw}); err != nil {
		t.Fatalf("update agent_identify_rules: %v", err)
	}
}

// hermesSystemPrompt 返回能命中内置 hermes system_prompt 规则的提示词。
func hermesSystemPrompt() string {
	return "You are Hermes Agent, built by Nous Research. Be direct"
}

// TestEngineSeedsDefaultRulesOnStart 覆盖：首次启动把默认识别规则写入新列，
// 并据此规范化 User-Agent。
func TestEngineSeedsDefaultRulesOnStart(t *testing.T) {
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
	if st.AgentIdentifyRules == "" {
		t.Fatal("AgentIdentifyRules is empty, want seeded default identify rules")
	}
	if st.AgentWorkdirRules != string(agentua.DefaultWorkdirRulesJSON()) {
		t.Fatalf("AgentWorkdirRules = %q, want seeded DefaultWorkdirRulesJSON", st.AgentWorkdirRules)
	}
	seeded, err := agentua.DecodeIdentifyRules([]byte(st.AgentIdentifyRules))
	if err != nil {
		t.Fatalf("DecodeIdentifyRules(seeded): %v", err)
	}
	if len(seeded) != 12 {
		t.Fatalf("seeded identify rules count = %d, want 11", len(seeded))
	}
	if got := engine.Parse("codex_cli_rs/1.0"); got != "codex" {
		t.Fatalf("Parse(codex_cli_rs/1.0) = %q, want codex", got)
	}
	if got := engine.Parse("curl/8.5"); got != "curl" {
		t.Fatalf("Parse(curl/8.5) = %q, want curl", got)
	}
	if got := engine.Parse(""); got != "" {
		t.Fatalf("Parse(\"\") = %q, want empty", got)
	}
}

// TestEngineExplicitEmptyRulesAreNotReseeded 覆盖：管理员显式写入 "[]" 后
// 即使旧列有自定义规则，Start/Reload 也不会迁移或回填默认规则，解析恒为空。
func TestEngineExplicitEmptyRulesAreNotReseeded(t *testing.T) {
	store := newEngineStore(t)
	ctx := context.Background()
	if _, err := store.GetSettings(ctx); err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if _, err := store.UpdateSettings(ctx, map[string]any{"agent_ua_rules": `[{"pattern":"^myua/","name":"myua"}]`}); err != nil {
		t.Fatalf("update legacy agent_ua_rules: %v", err)
	}
	setEngineRules(t, store, "[]")

	engine := agentua.NewEngine(store)
	if err := engine.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	if got := engine.Parse("codex"); got != "" {
		t.Fatalf("Parse(codex) = %q, want empty for explicit \"[]\"", got)
	}
	if got := engine.Parse("myua/1"); got != "" {
		t.Fatalf("Parse(myua/1) = %q, want empty (must not migrate legacy when new column is [])", got)
	}
	if err := engine.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := engine.Parse("codex"); got != "" {
		t.Fatalf("Parse(codex) after Reload = %q, want empty", got)
	}
	st, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if st.AgentIdentifyRules != "[]" {
		t.Fatalf("AgentIdentifyRules = %q, want \"[]\"", st.AgentIdentifyRules)
	}
}

// TestEngineReloadPicksUpSettings 覆盖：Reload 加载新规则；非法 JSON 时
// 保留旧快照并返回错误；再写入 "[]" 后 Reload 生效为空。
func TestEngineReloadPicksUpSettings(t *testing.T) {
	store := newEngineStore(t)
	engine := agentua.NewEngine(store)
	if err := engine.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	setEngineRules(t, store, `[{"pattern":"^MyTool/","name":"my-tool"}]`)
	if err := engine.Reload(context.Background()); err != nil {
		t.Fatalf("Reload(valid): %v", err)
	}
	if got := engine.Parse("MyTool/1.0"); got != "my-tool" {
		t.Fatalf("Parse(MyTool/1.0) = %q, want my-tool", got)
	}

	setEngineRules(t, store, "{")
	if err := engine.Reload(context.Background()); err == nil {
		t.Fatal("Reload(invalid) = nil, want error")
	}
	if got := engine.Parse("MyTool/1.0"); got != "my-tool" {
		t.Fatalf("Parse(MyTool/1.0) after invalid Reload = %q, want old snapshot my-tool", got)
	}

	setEngineRules(t, store, "[]")
	if err := engine.Reload(context.Background()); err != nil {
		t.Fatalf("Reload(empty): %v", err)
	}
	if got := engine.Parse("MyTool/1.0"); got != "" {
		t.Fatalf("Parse(MyTool/1.0) after empty Reload = %q, want empty", got)
	}
}

// TestEngineStartFailsOnInvalidStoredRules 覆盖：已存规则非法时启动直接报错。
func TestEngineStartFailsOnInvalidStoredRules(t *testing.T) {
	store := newEngineStore(t)
	if _, err := store.GetSettings(context.Background()); err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	setEngineRules(t, store, "{")

	engine := agentua.NewEngine(store)
	err := engine.Start(context.Background())
	if err == nil {
		engine.Stop()
		t.Fatal("Start = nil, want error for invalid stored rules")
	}
}

// TestEngineReloadOnUninitializedFails 覆盖：未初始化（设置值为空串）时
// Reload 报错且快照保持为空。
func TestEngineReloadOnUninitializedFails(t *testing.T) {
	store := newEngineStore(t)
	if _, err := store.GetSettings(context.Background()); err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	engine := agentua.NewEngine(store)
	if err := engine.Reload(context.Background()); err == nil {
		t.Fatal("Reload = nil, want error on uninitialized rules")
	}
	if got := engine.Parse("codex"); got != "" {
		t.Fatalf("Parse(codex) = %q, want empty", got)
	}
}

// TestEngineNilAndBeforeStartParseEmpty 覆盖：nil 引擎与未启动引擎解析恒为空。
func TestEngineNilAndBeforeStartParseEmpty(t *testing.T) {
	var nilEngine *agentua.Engine
	if got := nilEngine.Parse("codex"); got != "" {
		t.Fatalf("nil Parse(codex) = %q, want empty", got)
	}
	if err := nilEngine.Start(context.Background()); err != nil {
		t.Fatalf("nil Start: %v", err)
	}
	if err := nilEngine.Reload(context.Background()); err != nil {
		t.Fatalf("nil Reload: %v", err)
	}
	nilEngine.Stop()

	store := newEngineStore(t)
	engine := agentua.NewEngine(store)
	if got := engine.Parse("codex"); got != "" {
		t.Fatalf("Parse before Start = %q, want empty", got)
	}
}

// TestEngineClassify 覆盖：分类结果带命中规则信息，第二个返回值为快照规则条数，
// Identify 支持 system_prompt 来源且 Classify 只做单 User-Agent 匹配。
func TestEngineClassify(t *testing.T) {
	var nilEngine *agentua.Engine
	wantMiss := agentua.MatchResult{RuleIndex: -1}
	if got, n := nilEngine.Classify("codex"); got != wantMiss || n != 0 {
		t.Fatalf("nil Classify(codex) = %+v, %d, want %+v, 0", got, n, wantMiss)
	}

	store := newEngineStore(t)
	engine := agentua.NewEngine(store)
	if got, n := engine.Classify("codex"); got != wantMiss || n != 0 {
		t.Fatalf("Classify before Start = %+v, %d, want %+v, 0", got, n, wantMiss)
	}
	if err := engine.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	got, n := engine.Classify("codex_cli_rs/0.55.0")
	want := agentua.MatchResult{Name: "codex", RuleIndex: 0, Pattern: "(?i)^(codex)(?:[-_]|[/;(\\s]|$)", Source: "header", Header: "User-Agent"}
	if got != want || n != 12 {
		t.Fatalf("Classify(codex_cli_rs/0.55.0) = %+v, %d, want %+v, 12", got, n, want)
	}
	if got, n = engine.Classify(""); got != wantMiss || n != 12 {
		t.Fatalf("Classify(\"\") = %+v, %d, want %+v, 12", got, n, wantMiss)
	}

	// UA 为 curl（只会命中下标 11 的兜底规则）+ hermes 提示词：prompt 规则（下标 10）按序优先命中。
	identGot := engine.Identify(agentua.Input{
		HeaderValue: func(name string) string {
			if name == "User-Agent" {
				return "curl/8.5"
			}
			return ""
		},
		SystemPrompt: hermesSystemPrompt,
	})
	identWant := agentua.MatchResult{
		Name:      "hermes",
		RuleIndex: 10,
		Pattern:   "^You are Hermes Agent, built by Nous Research",
		Source:    agentua.SourceSystemPrompt,
		Header:    "",
	}
	if identGot != identWant {
		t.Fatalf("Identify(hermes prompt) = %+v, want %+v", identGot, identWant)
	}

	// Classify 只按 User-Agent 匹配，不评估 system_prompt 规则。
	if got, n := engine.Classify("You are Hermes Agent, built by Nous Research"); got.Name == "hermes" || n != 12 {
		t.Fatalf("Classify(prompt text as UA) = %+v, %d, must not match system_prompt rule", got, n)
	}
}

// TestEngineMigratesLegacyRulesOnce 覆盖：新列为空且旧列有自定义规则时，Start 迁移旧规则并
// 插入内置 system_prompt 规则；迁移后旧列再变更不影响新规则。
func TestEngineMigratesLegacyRulesOnce(t *testing.T) {
	store := newEngineStore(t)
	ctx := context.Background()
	if _, err := store.GetSettings(ctx); err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	legacyRaw := `[{"pattern":"^myua/","name":"myua"}]`
	if _, err := store.UpdateSettings(ctx, map[string]any{"agent_ua_rules": legacyRaw}); err != nil {
		t.Fatalf("update legacy agent_ua_rules: %v", err)
	}

	engine := agentua.NewEngine(store)
	if err := engine.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	if got := engine.Parse("myua/1"); got != "myua" {
		t.Fatalf("Parse(myua/1) = %q, want myua", got)
	}
	got := engine.Identify(agentua.Input{SystemPrompt: hermesSystemPrompt})
	if got.Name != "hermes" || got.Source != agentua.SourceSystemPrompt {
		t.Fatalf("Identify(hermes prompt) = %+v, want hermes from system_prompt", got)
	}
	if got := engine.Identify(agentua.Input{SystemPrompt: func() string {
		return "You are a personal assistant running inside OpenClaw"
	}}); got.Name != "openclaw" {
		t.Fatalf("Identify(openclaw prompt) = %+v, want openclaw", got)
	}
	// header-only 路径（Parse 与不带 SystemPrompt 的 Identify）不触发 prompt 规则。
	if got := engine.Parse("You are a personal assistant running inside OpenClaw"); got != "" {
		t.Fatalf("Parse(openclaw prompt text) = %q, want empty (header-only must not match prompt rules)", got)
	}
	if got := engine.Identify(agentua.Input{HeaderValue: func(string) string {
		return "You are Hermes Agent, built by Nous Research"
	}}); got.RuleIndex != -1 {
		t.Fatalf("Identify(header-only prompt text) = %+v, want miss", got)
	}
	if _, n := engine.Classify("myua/1"); n != 3 {
		t.Fatalf("Classify rule count after legacy migration = %d, want 3 (1 legacy + 2 builtin prompt)", n)
	}

	st, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings after Start: %v", err)
	}
	if st.AgentIdentifyRules == "" {
		t.Fatal("AgentIdentifyRules still empty after migration")
	}
	if st.AgentUARules != legacyRaw {
		t.Fatalf("legacy AgentUARules = %q, want unchanged %q", st.AgentUARules, legacyRaw)
	}
	migratedRaw := st.AgentIdentifyRules

	// 迁移完成后直写旧列为 "[]" 并 Reload，新规则不受影响。
	if _, err := store.UpdateSettings(ctx, map[string]any{"agent_ua_rules": "[]"}); err != nil {
		t.Fatalf("overwrite legacy agent_ua_rules: %v", err)
	}
	if err := engine.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := engine.Parse("myua/1"); got != "myua" {
		t.Fatalf("Parse(myua/1) after legacy overwrite + Reload = %q, want myua", got)
	}
	if got := engine.Identify(agentua.Input{SystemPrompt: hermesSystemPrompt}); got.Name != "hermes" {
		t.Fatalf("Identify(hermes prompt) after Reload = %+v, want hermes", got)
	}
	st, err = store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings final: %v", err)
	}
	if st.AgentIdentifyRules != migratedRaw {
		t.Fatalf("AgentIdentifyRules changed by legacy overwrite: got %q, want %q", st.AgentIdentifyRules, migratedRaw)
	}
}

// TestEngineStartFailsOnCorruptLegacyRules 覆盖：旧列损坏且新列未初始化时 Start 报错（fail-fast 不回退），
// 且不向新列写入半成品种子。
func TestEngineStartFailsOnCorruptLegacyRules(t *testing.T) {
	store := newEngineStore(t)
	ctx := context.Background()
	if _, err := store.GetSettings(ctx); err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if _, err := store.UpdateSettings(ctx, map[string]any{"agent_ua_rules": "{"}); err != nil {
		t.Fatalf("update corrupt agent_ua_rules: %v", err)
	}

	engine := agentua.NewEngine(store)
	t.Cleanup(engine.Stop)
	if err := engine.Start(ctx); err == nil {
		t.Fatal("Start = nil, want error for corrupt legacy agent_ua_rules")
	}

	st, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if st.AgentIdentifyRules != "" {
		t.Fatalf("AgentIdentifyRules = %q, want still empty after failed migration", st.AgentIdentifyRules)
	}
}

// TestEngineStartMigrationNearOrOverLimitDoesNotPoisonDB 覆盖：99/100 条旧规则迁移后不超限、
// 用户规则不丢且 Start 成功；>100 条旧规则迁移失败时不写 agent_identify_rules 列，
// 修正旧规则后下一次启动（新 Engine 实例）可正常迁移启动，不会被非空毒丸列自锁。
func TestEngineStartMigrationNearOrOverLimitDoesNotPoisonDB(t *testing.T) {
	ctx := context.Background()

	t.Run("99 legacy rules start succeeds", func(t *testing.T) {
		store := newEngineStore(t)
		if _, err := store.GetSettings(ctx); err != nil {
			t.Fatalf("GetSettings: %v", err)
		}
		legacyRaw := makeLegacyUARulesJSON(t, 99)
		if _, err := store.UpdateSettings(ctx, map[string]any{"agent_ua_rules": legacyRaw}); err != nil {
			t.Fatalf("update legacy agent_ua_rules: %v", err)
		}
		engine := agentua.NewEngine(store)
		defer engine.Stop()
		if err := engine.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		st, err := store.GetSettings(ctx)
		if err != nil {
			t.Fatalf("GetSettings after Start: %v", err)
		}
		seeded, err := agentua.DecodeIdentifyRules([]byte(st.AgentIdentifyRules))
		if err != nil || len(seeded) > 100 {
			t.Fatalf("seeded rules len=%d err=%v, want valid rules <=100", len(seeded), err)
		}
		patterns := make(map[string]bool, len(seeded))
		for _, r := range seeded {
			patterns[r.Pattern] = true
		}
		legacy, _ := agentua.DecodeRules([]byte(legacyRaw))
		for i, r := range legacy {
			if !patterns[r.Pattern] {
				t.Fatalf("user legacy rule %d (%q) dropped from seeded rules", i, r.Pattern)
			}
		}
		if got := engine.Parse("legacytool0/1.0"); got != "legacytool0" {
			t.Errorf("Parse(legacytool0/1.0) = %q, want legacytool0", got)
		}
		if got := engine.Parse("unmatchedua/1.0"); got != "unmatchedua" {
			t.Errorf("Parse(unmatchedua/1.0) = %q, want catch-all unmatchedua", got)
		}
	})

	t.Run("100 legacy rules start succeeds", func(t *testing.T) {
		store := newEngineStore(t)
		if _, err := store.GetSettings(ctx); err != nil {
			t.Fatalf("GetSettings: %v", err)
		}
		legacyRaw := makeLegacyUARulesJSON(t, 100)
		if _, err := store.UpdateSettings(ctx, map[string]any{"agent_ua_rules": legacyRaw}); err != nil {
			t.Fatalf("update legacy agent_ua_rules: %v", err)
		}
		engine := agentua.NewEngine(store)
		defer engine.Stop()
		if err := engine.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		st, err := store.GetSettings(ctx)
		if err != nil {
			t.Fatalf("GetSettings after Start: %v", err)
		}
		seeded, err := agentua.DecodeIdentifyRules([]byte(st.AgentIdentifyRules))
		if err != nil || len(seeded) != 100 {
			t.Fatalf("seeded rules len=%d err=%v, want 100", len(seeded), err)
		}
		if got := engine.Parse("legacytool0/1.0"); got != "legacytool0" {
			t.Errorf("Parse(legacytool0/1.0) = %q, want legacytool0", got)
		}
	})

	t.Run("101 legacy rules fail without poisoning column and restart after fix succeeds", func(t *testing.T) {
		store := newEngineStore(t)
		if _, err := store.GetSettings(ctx); err != nil {
			t.Fatalf("GetSettings: %v", err)
		}
		legacyRaw := makeLegacyUARulesJSON(t, 101)
		if migrated, mErr := agentua.MigrateIdentifyRules(legacyRaw); mErr == nil || migrated != "" {
			t.Fatalf("MigrateIdentifyRules(101 rules) = (%q, %v), want empty string and error", migrated, mErr)
		}
		if _, err := store.UpdateSettings(ctx, map[string]any{"agent_ua_rules": legacyRaw}); err != nil {
			t.Fatalf("update legacy agent_ua_rules: %v", err)
		}

		e1 := agentua.NewEngine(store)
		err := e1.Start(ctx)
		e1.Stop()
		if err == nil {
			t.Fatal("Start with 101 legacy rules = nil, want error")
		}
		st, gErr := store.GetSettings(ctx)
		if gErr != nil {
			t.Fatalf("GetSettings: %v", gErr)
		}
		if st.AgentIdentifyRules != "" {
			t.Fatalf("AgentIdentifyRules = %q, want still empty (must not write oversized column)", st.AgentIdentifyRules)
		}

		// 管理员修正旧列后重启进程（新 Engine）：应能正常 seed 并启动。
		fixedLegacy := agentua.MarshalRules([]agentua.Rule{
			{Pattern: "^fixedtool/", Name: "fixedtool"},
			{Pattern: agentua.DefaultCatchAllPattern},
		})
		if _, err := store.UpdateSettings(ctx, map[string]any{"agent_ua_rules": fixedLegacy}); err != nil {
			t.Fatalf("fix legacy agent_ua_rules: %v", err)
		}
		e2 := agentua.NewEngine(store)
		defer e2.Stop()
		if err := e2.Start(ctx); err != nil {
			t.Fatalf("restart Start after fixing legacy rules: %v", err)
		}
		if got := e2.Parse("fixedtool/2.0"); got != "fixedtool" {
			t.Errorf("Parse(fixedtool/2.0) after restart = %q, want fixedtool", got)
		}
		st2, err := store.GetSettings(ctx)
		if err != nil || st2.AgentIdentifyRules == "" {
			t.Fatalf("AgentIdentifyRules after restart empty, err=%v", err)
		}
		if _, err := agentua.DecodeIdentifyRules([]byte(st2.AgentIdentifyRules)); err != nil {
			t.Fatalf("DecodeIdentifyRules(seeded after restart): %v", err)
		}
	})
}

// TestEngineConcurrentStartSeedsOnce 覆盖：同一 store 上 4 个引擎并发 Start，
// 依靠 CAS 只写入一次种子，且 4 个引擎都读到一致的 11 条默认规则。
func TestEngineConcurrentStartSeedsOnce(t *testing.T) {
	store := newEngineStore(t)
	ctx := context.Background()

	type startResult struct {
		engine *agentua.Engine
		err    error
	}
	const workers = 4
	gate := make(chan struct{})
	results := make(chan startResult, workers)
	for i := 0; i < workers; i++ {
		go func() {
			<-gate
			e := agentua.NewEngine(store)
			err := e.Start(ctx)
			results <- startResult{engine: e, err: err}
		}()
	}
	close(gate)

	for i := 0; i < workers; i++ {
		res := <-results
		e := res.engine
		if res.err != nil {
			if e != nil {
				e.Stop()
			}
			t.Fatalf("concurrent Start #%d failed: %v", i, res.err)
		}
		if got, n := e.Classify("codex_cli_rs/1.0"); n != 12 || got.Name != "codex" {
			e.Stop()
			t.Fatalf("concurrent engine #%d Classify = %+v, %d, want codex, 12", i, got, n)
		}
		e.Stop()
	}

	st, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if st.AgentIdentifyRules != string(agentua.DefaultIdentifyRulesJSON()) {
		t.Fatalf("seeded AgentIdentifyRules = %q, want DefaultIdentifyRulesJSON", st.AgentIdentifyRules)
	}
}

// TestEngineProfilesSnapshotAndReload 覆盖：图标配置随规则一起进原子快照，
// Profiles 非 nil 按 Name 升序且返回副本，IconFor 规范化查询键，Reload 后整体刷新。
func TestEngineProfilesSnapshotAndReload(t *testing.T) {
	store := newEngineStore(t)
	ctx := context.Background()
	if err := store.ReplaceAgentProfiles(ctx, []model.AgentProfile{
		{Name: "hermes", Icon: "builtin:pi"},
		{Name: "alpha", Icon: "builtin:alpha"},
	}); err != nil {
		t.Fatalf("ReplaceAgentProfiles(before Start): %v", err)
	}

	engine := agentua.NewEngine(store)
	// Start 前快照未初始化，即使库里有图标也不可见。
	if got := engine.IconFor("hermes"); got != "" {
		t.Fatalf("IconFor before Start = %q, want empty", got)
	}
	if ps := engine.Profiles(); ps == nil || len(ps) != 0 {
		t.Fatalf("Profiles before Start = %#v, want non-nil empty slice", ps)
	}

	if err := engine.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	if got := engine.IconFor("hermes"); got != "builtin:pi" {
		t.Fatalf("IconFor(hermes) = %q, want builtin:pi", got)
	}
	if got := engine.IconFor("  HeRmEs  "); got != "builtin:pi" {
		t.Fatalf("IconFor(\"  HeRmEs  \") = %q, want builtin:pi", got)
	}
	if got := engine.IconFor("missing"); got != "" {
		t.Fatalf("IconFor(missing) = %q, want empty", got)
	}
	ps := engine.Profiles()
	wantInitial := []agentua.Profile{
		{Name: "alpha", Icon: "builtin:alpha"},
		{Name: "hermes", Icon: "builtin:pi"},
	}
	if len(ps) != len(wantInitial) || ps[0] != wantInitial[0] || ps[1] != wantInitial[1] {
		t.Fatalf("Profiles() = %+v, want %+v (sorted by Name)", ps, wantInitial)
	}
	// 返回的是副本：修改返回值不影响后续读取。
	ps[0].Icon = "mutated"
	if got := engine.Profiles(); got[0] != wantInitial[0] {
		t.Fatalf("Profiles() after mutating returned slice = %+v, want unchanged", got)
	}

	// 库里替换配置但未 Reload 时，旧快照保持不变。
	if err := store.ReplaceAgentProfiles(ctx, []model.AgentProfile{
		{Name: "openclaw", Icon: "builtin:claw"},
	}); err != nil {
		t.Fatalf("ReplaceAgentProfiles(openclaw): %v", err)
	}
	if got := engine.IconFor("hermes"); got != "builtin:pi" {
		t.Fatalf("IconFor(hermes) before Reload = %q, want old snapshot builtin:pi", got)
	}

	if err := engine.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := engine.IconFor("hermes"); got != "" {
		t.Fatalf("IconFor(hermes) after Reload = %q, want empty", got)
	}
	if got := engine.IconFor("openclaw"); got != "builtin:claw" {
		t.Fatalf("IconFor(openclaw) after Reload = %q, want builtin:claw", got)
	}
	if got := engine.Profiles(); len(got) != 1 || got[0] != (agentua.Profile{Name: "openclaw", Icon: "builtin:claw"}) {
		t.Fatalf("Profiles() after Reload = %+v, want only openclaw profile", got)
	}
}

// TestEngineNilAndBeforeStartIdentifyProfiles 覆盖：nil 引擎与未 Start 引擎的
// Identify / Profiles / IconFor 均安全返回空结果。
func TestEngineNilAndBeforeStartIdentifyProfiles(t *testing.T) {
	in := agentua.Input{
		HeaderValue:  func(string) string { return "codex_cli_rs/1.0" },
		SystemPrompt: hermesSystemPrompt,
	}
	wantMiss := agentua.MatchResult{RuleIndex: -1}

	var nilEngine *agentua.Engine
	if got := nilEngine.Identify(in); got != wantMiss {
		t.Fatalf("nil Identify = %+v, want %+v", got, wantMiss)
	}
	if ps := nilEngine.Profiles(); ps == nil || len(ps) != 0 {
		t.Fatalf("nil Profiles = %#v, want non-nil empty slice", ps)
	}
	if got := nilEngine.IconFor("hermes"); got != "" {
		t.Fatalf("nil IconFor = %q, want empty", got)
	}

	store := newEngineStore(t)
	ctx := context.Background()
	if err := store.ReplaceAgentProfiles(ctx, []model.AgentProfile{{Name: "hermes", Icon: "builtin:pi"}}); err != nil {
		t.Fatalf("ReplaceAgentProfiles: %v", err)
	}
	engine := agentua.NewEngine(store)
	if got := engine.Identify(in); got != wantMiss {
		t.Fatalf("Identify before Start = %+v, want %+v", got, wantMiss)
	}
	if ps := engine.Profiles(); ps == nil || len(ps) != 0 {
		t.Fatalf("Profiles before Start = %#v, want non-nil empty slice", ps)
	}
	if got := engine.IconFor("hermes"); got != "" {
		t.Fatalf("IconFor before Start = %q, want empty", got)
	}
}
