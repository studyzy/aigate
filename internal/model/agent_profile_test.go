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

	"github.com/tencentcloud/aigate/internal/model"
)

// TestAgentProfilesCRUD 断言图标配置的全量替换语义：upsert + 删除差集 + 按 name 升序返回。
func TestAgentProfilesCRUD(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()

	initial, err := store.ListAgentProfiles(ctx)
	if err != nil {
		t.Fatalf("initial ListAgentProfiles: %v", err)
	}
	if initial == nil {
		t.Fatal("initial ListAgentProfiles 返回 nil 切片，期望非 nil 空切片")
	}
	if len(initial) != 0 {
		t.Fatalf("initial ListAgentProfiles len = %d, want 0", len(initial))
	}

	input := []model.AgentProfile{
		{Name: "b", Icon: "builtin:b"},
		{Name: "a", Icon: "builtin:a"},
		{Name: "c", Icon: "data:image/png;base64,ccc"},
	}
	if err := store.ReplaceAgentProfiles(ctx, input); err != nil {
		t.Fatalf("first ReplaceAgentProfiles: %v", err)
	}
	rows, err := store.ListAgentProfiles(ctx)
	if err != nil {
		t.Fatalf("ListAgentProfiles after first replace: %v", err)
	}
	wantNames := []string{"a", "b", "c"}
	wantIcons := map[string]string{"a": "builtin:a", "b": "builtin:b", "c": "data:image/png;base64,ccc"}
	if len(rows) != len(wantNames) {
		t.Fatalf("ListAgentProfiles len = %d, want %d (%+v)", len(rows), len(wantNames), rows)
	}
	for i, name := range wantNames {
		if rows[i].Name != name {
			t.Errorf("rows[%d].Name = %q, want %q（应按 name 升序）", i, rows[i].Name, name)
		}
		if rows[i].Icon != wantIcons[name] {
			t.Errorf("rows[%d].Icon = %q, want %q", i, rows[i].Icon, wantIcons[name])
		}
		if rows[i].UpdatedAt.IsZero() {
			t.Errorf("rows[%d] (%s).UpdatedAt 为零值，期望已写入", i, name)
		}
	}

	if err := store.ReplaceAgentProfiles(ctx, []model.AgentProfile{
		{Name: "a", Icon: "builtin:a2"},
		{Name: "d", Icon: "data:image/png;base64,ddd"},
	}); err != nil {
		t.Fatalf("second ReplaceAgentProfiles: %v", err)
	}
	rows, err = store.ListAgentProfiles(ctx)
	if err != nil {
		t.Fatalf("ListAgentProfiles after second replace: %v", err)
	}
	if len(rows) != 2 || rows[0].Name != "a" || rows[1].Name != "d" {
		t.Fatalf("second replace 后 ListAgentProfiles = %+v, want 仅 a, d", rows)
	}
	if rows[0].Icon != "builtin:a2" || rows[1].Icon != "data:image/png;base64,ddd" {
		t.Fatalf("second replace 后 icon 不符: %+v", rows)
	}

	if err := store.ReplaceAgentProfiles(ctx, []model.AgentProfile{}); err != nil {
		t.Fatalf("empty ReplaceAgentProfiles: %v", err)
	}
	rows, err = store.ListAgentProfiles(ctx)
	if err != nil {
		t.Fatalf("ListAgentProfiles after clear: %v", err)
	}
	if rows == nil || len(rows) != 0 {
		t.Fatalf("清空后 ListAgentProfiles = %+v, want 非 nil 空切片", rows)
	}
}

// TestSeedAgentIdentifyRulesOnlyWhenEmpty 断言种子写入是空串 CAS：只在未初始化时写入一次。
func TestSeedAgentIdentifyRulesOnlyWhenEmpty(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()

	st, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if st.AgentIdentifyRules != "" {
		t.Fatalf("new settings AgentIdentifyRules = %q, want empty", st.AgentIdentifyRules)
	}

	const seeded = `[{"source":"header","header":"User-Agent","pattern":"^(x)","name":"x"}]`
	ok, err := store.SeedAgentIdentifyRules(ctx, seeded)
	if err != nil {
		t.Fatalf("SeedAgentIdentifyRules: %v", err)
	}
	if !ok {
		t.Fatal("首次 SeedAgentIdentifyRules = false, want true")
	}
	got, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings(after seed): %v", err)
	}
	if got.AgentIdentifyRules != seeded {
		t.Fatalf("seed 后 AgentIdentifyRules = %q, want %q", got.AgentIdentifyRules, seeded)
	}

	ok, err = store.SeedAgentIdentifyRules(ctx, `[{"source":"header","pattern":"^(y)"}]`)
	if err != nil {
		t.Fatalf("SeedAgentIdentifyRules(second): %v", err)
	}
	if ok {
		t.Fatal("二次 SeedAgentIdentifyRules = true, want false（已有值不覆盖）")
	}
	got, err = store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings(after second seed): %v", err)
	}
	if got.AgentIdentifyRules != seeded {
		t.Fatalf("二次 seed 后 AgentIdentifyRules = %q, want 保持 %q", got.AgentIdentifyRules, seeded)
	}

	if _, err := store.UpdateSettings(ctx, map[string]any{"agent_identify_rules": "[]"}); err != nil {
		t.Fatalf("UpdateSettings(explicit empty): %v", err)
	}
	ok, err = store.SeedAgentIdentifyRules(ctx, seeded)
	if err != nil {
		t.Fatalf("SeedAgentIdentifyRules(after explicit clear): %v", err)
	}
	if ok {
		t.Fatal("显式清空为 [] 后 SeedAgentIdentifyRules = true, want false")
	}
	got, err = store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings(after explicit clear): %v", err)
	}
	if got.AgentIdentifyRules != "[]" {
		t.Fatalf("显式清空 seed 后 AgentIdentifyRules = %q, want %q", got.AgentIdentifyRules, "[]")
	}
}
