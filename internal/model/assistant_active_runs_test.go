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

	"aigate/internal/model"
)

func TestCountActiveAssistantRuns(t *testing.T) {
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
