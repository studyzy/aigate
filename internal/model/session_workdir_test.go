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

package model_test

import (
	"testing"

	"aigate/internal/model"
)

// TestSessionWorkdirCreateIfAbsentAndBackfill 断言会话工作目录的幂等写入与用量行回填：
// 首次写入成功、重复写入保留首个目录；回填只更新该会话且 work_dir 为空的行；
// 用量行的 work_dir 列可正常持久化。
func TestSessionWorkdirCreateIfAbsentAndBackfill(t *testing.T) {
	t.Parallel()

	store, dsn := newTestStoreAt(t)
	ctx := testCtx()

	seed := []*model.LLMUsageLog{
		{UserID: 1, SessionKey: "s1"},
		{UserID: 1, SessionKey: "s1"},
		{UserID: 1, SessionKey: "s2"},
		{UserID: 1, SessionKey: "s1", WorkDir: "/preexisting"},
	}
	for i := range seed {
		if err := store.InsertUsageLog(ctx, seed[i]); err != nil {
			t.Fatalf("InsertUsageLog(%d): %v", i, err)
		}
	}

	// 会话目录不存在时返回 false, nil。
	if _, found, err := store.GetSessionWorkdir(ctx, "missing"); err != nil {
		t.Fatalf("GetSessionWorkdir(missing): %v", err)
	} else if found {
		t.Fatal("GetSessionWorkdir(missing) found = true, want false")
	}

	// sessionKey / workDir 为空时不写入，返回 false, nil。
	ok, err := store.CreateSessionWorkdirIfAbsent(ctx, model.SessionWorkdir{SessionKey: "", WorkDir: "/w", Agent: "kilo-code"})
	if err != nil {
		t.Fatalf("CreateSessionWorkdirIfAbsent(empty sessionKey): %v", err)
	}
	if ok {
		t.Fatal("CreateSessionWorkdirIfAbsent(empty sessionKey) = true, want false")
	}
	ok, err = store.CreateSessionWorkdirIfAbsent(ctx, model.SessionWorkdir{SessionKey: "s1", WorkDir: "", Agent: "kilo-code"})
	if err != nil {
		t.Fatalf("CreateSessionWorkdirIfAbsent(empty workDir): %v", err)
	}
	if ok {
		t.Fatal("CreateSessionWorkdirIfAbsent(empty workDir) = true, want false")
	}

	// 首次写入成功。
	ok, err = store.CreateSessionWorkdirIfAbsent(ctx, model.SessionWorkdir{
		SessionKey: "s1",
		WorkDir:    "/data/workspace",
		Agent:      "kilo-code",
	})
	if err != nil {
		t.Fatalf("CreateSessionWorkdirIfAbsent: %v", err)
	}
	if !ok {
		t.Fatal("首次 CreateSessionWorkdirIfAbsent = false, want true")
	}

	// 同 key 不同目录：不覆盖，返回 false。
	ok, err = store.CreateSessionWorkdirIfAbsent(ctx, model.SessionWorkdir{
		SessionKey: "s1",
		WorkDir:    "/other/workspace",
		Agent:      "codex",
	})
	if err != nil {
		t.Fatalf("CreateSessionWorkdirIfAbsent(second): %v", err)
	}
	if ok {
		t.Fatal("二次 CreateSessionWorkdirIfAbsent = true, want false（已有目录不覆盖）")
	}

	row, found, err := store.GetSessionWorkdir(ctx, "s1")
	if err != nil {
		t.Fatalf("GetSessionWorkdir(s1): %v", err)
	}
	if !found {
		t.Fatal("GetSessionWorkdir(s1) found = false, want true")
	}
	if row.WorkDir != "/data/workspace" {
		t.Errorf("GetSessionWorkdir(s1).WorkDir = %q, want %q", row.WorkDir, "/data/workspace")
	}
	if row.Agent != "kilo-code" {
		t.Errorf("GetSessionWorkdir(s1).Agent = %q, want %q", row.Agent, "kilo-code")
	}
	if row.CreatedAt.IsZero() || row.UpdatedAt.IsZero() {
		t.Errorf("GetSessionWorkdir(s1) 时间值为零：created_at=%v updated_at=%v", row.CreatedAt, row.UpdatedAt)
	}

	// 回填：只更新 s1 且 work_dir 为空的两行。
	if err := store.BackfillUsageWorkDir(ctx, "s1", "/data/workspace"); err != nil {
		t.Fatalf("BackfillUsageWorkDir: %v", err)
	}

	db := openReadDB(t, dsn)
	want := []string{"/data/workspace", "/data/workspace", "", "/preexisting"}
	for i, e := range seed {
		var got model.LLMUsageLog
		if err := db.First(&got, e.ID).Error; err != nil {
			t.Fatalf("read usage log %d (id=%d): %v", i, e.ID, err)
		}
		if got.WorkDir != want[i] {
			t.Errorf("usage log %d (session %q) work_dir = %q, want %q", i, got.SessionKey, got.WorkDir, want[i])
		}
	}

	// 新用量行的 WorkDir 持久化。
	persisted := &model.LLMUsageLog{UserID: 2, SessionKey: "s3", WorkDir: "/tmp/a"}
	if err := store.InsertUsageLog(ctx, persisted); err != nil {
		t.Fatalf("InsertUsageLog(work_dir): %v", err)
	}
	var got model.LLMUsageLog
	if err := db.First(&got, persisted.ID).Error; err != nil {
		t.Fatalf("read inserted usage log: %v", err)
	}
	if got.WorkDir != "/tmp/a" {
		t.Errorf("inserted usage log work_dir = %q, want %q", got.WorkDir, "/tmp/a")
	}
}

// TestSeedAgentWorkdirRulesOnlyWhenEmpty 断言工作目录规则种子写入是空串 CAS：
// 只在未初始化时写入一次，管理员显式写入 "[]" 后不再覆盖。
func TestSeedAgentWorkdirRulesOnlyWhenEmpty(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()

	st, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if st.AgentWorkdirRules != "" {
		t.Fatalf("new settings AgentWorkdirRules = %q, want empty", st.AgentWorkdirRules)
	}

	const seeded = `[{"agent":"codex","pattern":"<cwd>([^<]+)</cwd>"}]`
	ok, err := store.SeedAgentWorkdirRules(ctx, seeded)
	if err != nil {
		t.Fatalf("SeedAgentWorkdirRules: %v", err)
	}
	if !ok {
		t.Fatal("首次 SeedAgentWorkdirRules = false, want true")
	}
	got, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings(after seed): %v", err)
	}
	if got.AgentWorkdirRules != seeded {
		t.Fatalf("seed 后 AgentWorkdirRules = %q, want %q", got.AgentWorkdirRules, seeded)
	}

	ok, err = store.SeedAgentWorkdirRules(ctx, `[{"agent":"dsh","pattern":"(x)"}]`)
	if err != nil {
		t.Fatalf("SeedAgentWorkdirRules(second): %v", err)
	}
	if ok {
		t.Fatal("二次 SeedAgentWorkdirRules = true, want false（已有值不覆盖）")
	}
	got, err = store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings(after second seed): %v", err)
	}
	if got.AgentWorkdirRules != seeded {
		t.Fatalf("二次 seed 后 AgentWorkdirRules = %q, want 保持 %q", got.AgentWorkdirRules, seeded)
	}

	if _, err := store.UpdateSettings(ctx, map[string]any{"agent_workdir_rules": "[]"}); err != nil {
		t.Fatalf("UpdateSettings(explicit empty): %v", err)
	}
	ok, err = store.SeedAgentWorkdirRules(ctx, seeded)
	if err != nil {
		t.Fatalf("SeedAgentWorkdirRules(after explicit clear): %v", err)
	}
	if ok {
		t.Fatal("显式清空为 [] 后 SeedAgentWorkdirRules = true, want false")
	}
	got, err = store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings(after explicit clear): %v", err)
	}
	if got.AgentWorkdirRules != "[]" {
		t.Fatalf("显式清空 seed 后 AgentWorkdirRules = %q, want %q", got.AgentWorkdirRules, "[]")
	}
}
