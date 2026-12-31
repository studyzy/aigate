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

// 黑盒单测：Memory 身份绑定表（memory_bindings）的 Store 方法与密钥删除级联。

import (
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// mustCreateMemoryBinding 入库一条启用状态的绑定并返回实体（含回填的 ID）。
func mustCreateMemoryBinding(t *testing.T, store *model.Store, apiKeyID uint) *model.MemoryBinding {
	t.Helper()
	row := &model.MemoryBinding{
		APIKeyID:     apiKeyID,
		MemoryUserID: "mem-user",
		TeamID:       "team-1",
		AgentID:      "agent-1",
		Enabled:      true,
	}
	if err := store.CreateMemoryBinding(testCtx(), row); err != nil {
		t.Fatalf("CreateMemoryBinding(api_key_id=%d): %v", apiKeyID, err)
	}
	return row
}

// TestMemoryBindingUniqueAPIKeyID 覆盖同一 api_key_id 的活动绑定唯一（与软删哨兵组合），
// 以及软删除后可重建同一 api_key_id。
func TestMemoryBindingUniqueAPIKeyID(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	owner := mustCreateUser(t, store, "binding-owner")
	key1, _ := mustCreateAPIKey(t, store, owner.ID)
	key2, _ := mustCreateAPIKey(t, store, owner.ID)

	first := mustCreateMemoryBinding(t, store, key1.ID)
	if first.ID == 0 {
		t.Fatal("CreateMemoryBinding: ID 未回填")
	}

	dup := &model.MemoryBinding{
		APIKeyID: key1.ID, MemoryUserID: "u2", TeamID: "t2", AgentID: "a2", Enabled: true,
	}
	if err := store.CreateMemoryBinding(ctx, dup); !model.IsDuplicated(err) {
		t.Fatalf("同一 api_key_id 的重复活动绑定应返回 IsDuplicated，实得 %v", err)
	}

	// 另一把密钥的绑定不受唯一键影响。
	mustCreateMemoryBinding(t, store, key2.ID)

	// 软删除后同一 api_key_id 可重建。
	if err := store.DeleteMemoryBinding(ctx, first.ID); err != nil {
		t.Fatalf("DeleteMemoryBinding: %v", err)
	}
	recreated := &model.MemoryBinding{
		APIKeyID: key1.ID, MemoryUserID: "u3", TeamID: "t3", AgentID: "a3", Enabled: true,
	}
	if err := store.CreateMemoryBinding(ctx, recreated); err != nil {
		t.Fatalf("软删后重建同一 api_key_id 失败: %v", err)
	}
	if recreated.ID == 0 || recreated.ID == first.ID {
		t.Fatalf("重建绑定 ID = %d, want non-zero and distinct from %d", recreated.ID, first.ID)
	}
}

// TestMemoryBindingCRUD 覆盖创建回填 ID、字段往返（含 enabled=false 与 task_id）、
// 列表按 ID 升序、局部更新、按 ID 查询缺失与更新缺失。
func TestMemoryBindingCRUD(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	owner := mustCreateUser(t, store, "crud-owner")
	key1, _ := mustCreateAPIKey(t, store, owner.ID)
	key2, _ := mustCreateAPIKey(t, store, owner.ID)

	first := &model.MemoryBinding{
		APIKeyID:     key1.ID,
		MemoryUserID: "mem-user-1",
		TeamID:       "team-1",
		AgentID:      "agent-1",
		TaskID:       "task-1",
		Enabled:      false,
	}
	if err := store.CreateMemoryBinding(ctx, first); err != nil {
		t.Fatalf("CreateMemoryBinding: %v", err)
	}
	if first.ID == 0 {
		t.Fatal("CreateMemoryBinding: ID 未回填")
	}

	// enabled=false 与 task_id 必须原样落库并读回。
	got, err := store.GetMemoryBinding(ctx, first.ID)
	if err != nil {
		t.Fatalf("GetMemoryBinding: %v", err)
	}
	if got.APIKeyID != key1.ID || got.MemoryUserID != "mem-user-1" || got.TeamID != "team-1" ||
		got.AgentID != "agent-1" || got.TaskID != "task-1" || got.Enabled {
		t.Fatalf("GetMemoryBinding = %+v, want 原样往返且 enabled=false", got)
	}

	second := mustCreateMemoryBinding(t, store, key2.ID)

	rows, err := store.ListMemoryBindings(ctx)
	if err != nil {
		t.Fatalf("ListMemoryBindings: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != first.ID || rows[1].ID != second.ID {
		t.Fatalf("ListMemoryBindings = %+v, want IDs [%d %d]", rows, first.ID, second.ID)
	}

	// 局部更新：enabled=true 与清空 task_id 都要生效，未列字段保持不变。
	updated, err := store.UpdateMemoryBinding(ctx, first.ID, map[string]any{
		"enabled": true,
		"task_id": "",
	})
	if err != nil {
		t.Fatalf("UpdateMemoryBinding: %v", err)
	}
	if !updated.Enabled || updated.TaskID != "" || updated.MemoryUserID != "mem-user-1" ||
		updated.TeamID != "team-1" || updated.AgentID != "agent-1" || updated.APIKeyID != key1.ID {
		t.Fatalf("UpdateMemoryBinding = %+v, want enabled=true task_id=\"\" 其余不变", updated)
	}

	// 缺失 ID：查询与更新都必须返回 IsNotFound。
	if _, err := store.GetMemoryBinding(ctx, 999999); !model.IsNotFound(err) {
		t.Fatalf("GetMemoryBinding(999999) = %v, want IsNotFound", err)
	}
	if _, err := store.UpdateMemoryBinding(ctx, 999999, map[string]any{"enabled": false}); !model.IsNotFound(err) {
		t.Fatalf("UpdateMemoryBinding(999999) = %v, want IsNotFound", err)
	}
}

// TestMemoryBindingSoftDelete 覆盖 DeleteMemoryBinding 是 GORM 软删：行保留、只读查询看不到。
func TestMemoryBindingSoftDelete(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	owner := mustCreateUser(t, store, "softdelete-owner")
	key, _ := mustCreateAPIKey(t, store, owner.ID)
	row := mustCreateMemoryBinding(t, store, key.ID)

	if err := store.DeleteMemoryBinding(ctx, row.ID); err != nil {
		t.Fatalf("DeleteMemoryBinding: %v", err)
	}
	if _, err := store.GetMemoryBinding(ctx, row.ID); !model.IsNotFound(err) {
		t.Fatalf("删除后 GetMemoryBinding = %v, want IsNotFound", err)
	}
	rows, err := store.ListMemoryBindings(ctx)
	if err != nil {
		t.Fatalf("ListMemoryBindings: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("删除后 ListMemoryBindings = %+v, want none", rows)
	}

	// 行仍保留在表中（软删而非物理删除）。
	var total int64
	if err := store.UnscopedDB().Model(&model.MemoryBinding{}).Where("id = ?", row.ID).Count(&total).Error; err != nil {
		t.Fatalf("count unscoped memory bindings: %v", err)
	}
	if total != 1 {
		t.Fatalf("软删后表内总行数 = %d, want 1", total)
	}
}

// TestDeleteAPIKeyCascadesMemoryBinding 覆盖删除密钥时同事务软删其绑定，且不影响其他密钥的绑定。
func TestDeleteAPIKeyCascadesMemoryBinding(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	owner := mustCreateUser(t, store, "cascade-owner")
	deletedKey, _ := mustCreateAPIKey(t, store, owner.ID)
	keptKey, _ := mustCreateAPIKey(t, store, owner.ID)
	deletedBinding := mustCreateMemoryBinding(t, store, deletedKey.ID)
	mustCreateMemoryBinding(t, store, keptKey.ID)

	if err := store.DeleteAPIKey(ctx, deletedKey.ID); err != nil {
		t.Fatalf("DeleteAPIKey: %v", err)
	}
	if _, err := store.GetMemoryBinding(ctx, deletedBinding.ID); !model.IsNotFound(err) {
		t.Fatalf("被删密钥的绑定仍可读: err = %v", err)
	}
	rows, err := store.ListMemoryBindings(ctx)
	if err != nil {
		t.Fatalf("ListMemoryBindings: %v", err)
	}
	if len(rows) != 1 || rows[0].APIKeyID != keptKey.ID {
		t.Fatalf("删除后的绑定列表 = %+v, want 只保留密钥 %d 的绑定", rows, keptKey.ID)
	}
	// 级联是软删：被删密钥的绑定行仍在表中。
	var total int64
	if err := store.UnscopedDB().Model(&model.MemoryBinding{}).Where("id = ?", deletedBinding.ID).Count(&total).Error; err != nil {
		t.Fatalf("count unscoped memory bindings: %v", err)
	}
	if total != 1 {
		t.Fatalf("级联软删后表内总行数 = %d, want 1", total)
	}
}
