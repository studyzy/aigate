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
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

func TestCountActiveAssistantRuns(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	admin1 := mustCreateUser(t, store, "active-run-admin-1")
	admin2 := mustCreateUser(t, store, "active-run-admin-2")
	now := time.Now().UTC()
	claim := func(adminID uint, sessionID, runID string, at time.Time) {
		t.Helper()
		if _, err := store.CreateAssistantSession(ctx, adminID, "", "manual", sessionID); err != nil {
			t.Fatalf("create session %s: %v", sessionID, err)
		}
		if _, err := store.ClaimAssistantRun(ctx, sessionID, adminID, runID, "manual", "test-instance", at); err != nil {
			t.Fatalf("claim run %s: %v", runID, err)
		}
	}
	claim(admin1.ID, "active-session-1", "active-run-1", now)
	claim(admin1.ID, "active-session-2", "active-run-2", now)
	claim(admin2.ID, "active-session-3", "active-run-3", now)
	// 租约已过期（2 分钟前抢占 → 租约 1 分钟前过期）的运行不计入活跃数。
	claim(admin1.ID, "active-session-4", "active-run-4", now.Add(-2*time.Minute))

	counts, err := store.CountActiveAssistantRuns(ctx, admin1.ID, now)
	if err != nil {
		t.Fatalf("CountActiveAssistantRuns: %v", err)
	}
	if counts.Admin != 2 || counts.Global != 3 {
		t.Fatalf("counts = %+v, want Admin=2 Global=3", counts)
	}
	expired, err := store.CountActiveAssistantRuns(ctx, admin1.ID, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("CountActiveAssistantRuns(expired): %v", err)
	}
	if expired.Admin != 0 || expired.Global != 0 {
		t.Fatalf("expired counts = %+v, want zero", expired)
	}
	if err := store.FinishAssistantRun(ctx, "active-run-1", model.AssistantRunStatusCompleted, "", ""); err != nil {
		t.Fatalf("FinishAssistantRun: %v", err)
	}
	afterFinish, err := store.CountActiveAssistantRuns(ctx, admin1.ID, now)
	if err != nil {
		t.Fatalf("CountActiveAssistantRuns(after finish): %v", err)
	}
	if afterFinish.Admin != 1 || afterFinish.Global != 2 {
		t.Fatalf("after finish counts = %+v, want Admin=1 Global=2", afterFinish)
	}
	if model.AssistantMaxActiveRunsPerAdmin != 2 || model.AssistantMaxActiveRunsGlobal != 16 {
		t.Fatalf("run limit constants = %d/%d", model.AssistantMaxActiveRunsPerAdmin, model.AssistantMaxActiveRunsGlobal)
	}
}

func TestCountAssistantSessionsExcludesSoftDeleted(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	admin1 := mustCreateUser(t, store, "session-count-admin-1")
	admin2 := mustCreateUser(t, store, "session-count-admin-2")
	for i, id := range []string{"count-session-1", "count-session-2", "count-session-3"} {
		if _, err := store.CreateAssistantSession(ctx, admin1.ID, "", "manual", id); err != nil {
			t.Fatalf("create session %d: %v", i, err)
		}
	}
	if _, err := store.CreateAssistantSession(ctx, admin2.ID, "", "manual", "count-session-other"); err != nil {
		t.Fatalf("create other admin session: %v", err)
	}
	count, err := store.CountAssistantSessions(ctx, admin1.ID)
	if err != nil {
		t.Fatalf("CountAssistantSessions: %v", err)
	}
	if count != 3 {
		t.Fatalf("count = %d, want 3", count)
	}
	if err := store.DeleteAssistantSession(ctx, admin1.ID, "count-session-2"); err != nil {
		t.Fatalf("DeleteAssistantSession: %v", err)
	}
	count, err = store.CountAssistantSessions(ctx, admin1.ID)
	if err != nil {
		t.Fatalf("CountAssistantSessions(after delete): %v", err)
	}
	if count != 2 {
		t.Fatalf("count after soft delete = %d, want 2", count)
	}
	otherCount, err := store.CountAssistantSessions(ctx, admin2.ID)
	if err != nil || otherCount != 1 {
		t.Fatalf("other admin count = %d, %v; want 1", otherCount, err)
	}
	if model.AssistantMaxSessionsPerAdmin != 200 {
		t.Fatalf("session limit constant = %d, want 200", model.AssistantMaxSessionsPerAdmin)
	}
}
