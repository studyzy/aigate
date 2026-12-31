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

package assistant_test

import (
	"context"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/model"
)

// TestDefaultCatalogBuildsEmbeddedSnapshot 断言启动期默认工具目录可从内嵌快照构建。
func TestDefaultCatalogBuildsEmbeddedSnapshot(t *testing.T) {
	catalog, err := assistant.DefaultCatalog()
	if err != nil {
		t.Fatalf("DefaultCatalog: %v", err)
	}
	if catalog == nil || len(catalog.Ops) == 0 || len(catalog.Groups) == 0 {
		t.Fatalf("catalog = %+v, want non-empty ops/groups", catalog)
	}
	for id, op := range catalog.Ops {
		if op.ID != id {
			t.Errorf("catalog op key %q != ID %q", id, op.ID)
		}
	}
}

// TestStartCleanupLoopTicksAndStops 断言清理循环按周期执行 CleanupTick，停止幂等且之后不再清理。
func TestStartCleanupLoopTicksAndStops(t *testing.T) {
	store := newSessionTestStore(t)
	ctx := context.Background()
	svc := assistant.NewService(assistant.ServiceDeps{Store: store})

	createExpired := func(id string) {
		t.Helper()
		row := &model.AssistantApproval{
			ID: id, SessionID: "cleanup-session", RunID: "cleanup-run", AdminUserID: 1,
			ToolCallID: "call-" + id, ToolName: "assistant_items", Operation: "PUT /admin/items/1",
			Status:    model.AssistantApprovalStatusPending,
			CreatedAt: time.Now().UTC().Add(-time.Hour),
			ExpiresAt: time.Now().UTC().Add(-time.Minute),
		}
		if err := store.CreateAssistantApproval(ctx, row); err != nil {
			t.Fatalf("create expired approval %s: %v", id, err)
		}
	}
	statusOf := func(id string) model.AssistantApproval {
		t.Helper()
		row, err := store.GetAssistantApproval(ctx, 1, id)
		if err != nil {
			t.Fatalf("get approval %s: %v", id, err)
		}
		return *row
	}

	createExpired("cleanup-approval-1")
	stop := assistant.StartCleanupLoop(ctx, svc, 10*time.Millisecond)
	deadline := time.Now().Add(3 * time.Second)
	for statusOf("cleanup-approval-1").Status != model.AssistantApprovalStatusExpired {
		if time.Now().After(deadline) {
			t.Fatalf("cleanup loop did not expire approval in time: %+v", statusOf("cleanup-approval-1"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	stop() // 幂等。

	// 停止后不再清理。
	createExpired("cleanup-approval-2")
	time.Sleep(80 * time.Millisecond)
	if got := statusOf("cleanup-approval-2").Status; got != model.AssistantApprovalStatusPending {
		t.Fatalf("cleanup loop kept running after stop: status = %q", got)
	}
}

// TestStartCleanupLoopNilServiceNoop 断言 nil 服务时启动/停止均安全。
func TestStartCleanupLoopNilServiceNoop(t *testing.T) {
	stop := assistant.StartCleanupLoop(context.Background(), nil, time.Millisecond)
	if stop == nil {
		t.Fatal("StartCleanupLoop returned nil stop func")
	}
	stop()
	stop()
}
