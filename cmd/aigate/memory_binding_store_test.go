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

package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// TestMemoryBindingStoreListBindings 钉死生产适配器把未软删的 model.MemoryBinding 逐字段
// 转换为 memory.Binding，软删行不进入快照引擎。
func TestMemoryBindingStoreListBindings(t *testing.T) {
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "memory-adapter.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()

	active := &model.MemoryBinding{
		APIKeyID:     7,
		MemoryUserID: "mem-user-7",
		TeamID:       "team-7",
		AgentID:      "agent-7",
		TaskID:       "task-7",
		Enabled:      true,
	}
	if err := store.CreateMemoryBinding(ctx, active); err != nil {
		t.Fatalf("create active binding: %v", err)
	}
	deleted := &model.MemoryBinding{
		APIKeyID:     8,
		MemoryUserID: "mem-user-8",
		TeamID:       "team-8",
		AgentID:      "agent-8",
		Enabled:      false,
	}
	if err := store.CreateMemoryBinding(ctx, deleted); err != nil {
		t.Fatalf("create deleted binding: %v", err)
	}
	if err := store.DeleteMemoryBinding(ctx, deleted.ID); err != nil {
		t.Fatalf("delete binding: %v", err)
	}

	bindings, err := (memoryBindingStore{store: store}).ListBindings(ctx)
	if err != nil {
		t.Fatalf("ListBindings: %v", err)
	}
	if len(bindings) != 1 {
		t.Fatalf("ListBindings len = %d, want 1 (soft deleted rows excluded)", len(bindings))
	}
	got := bindings[0]
	if got.APIKeyID != 7 || got.MemoryUserID != "mem-user-7" || got.TeamID != "team-7" ||
		got.AgentID != "agent-7" || got.TaskID != "task-7" || !got.Enabled {
		t.Fatalf("ListBindings[0] = %+v, want active binding fields copied verbatim", got)
	}
}
