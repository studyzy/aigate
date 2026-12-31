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
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

// resolveApproval 构造一条归属 adminID/runID 的 pending 审批。
func resolveApproval(t *testing.T, store *model.Store, id, adminID, sessionID, runID string) *model.AssistantApproval {
	t.Helper()
	a := &model.AssistantApproval{
		ID:           id,
		SessionID:    sessionID,
		RunID:        runID,
		AdminUserID:  adminIDUint(adminID),
		Operation:    "POST /admin/items",
		ArgsSHA256:   strings.Repeat("a", 64),
		ArgumentsEnc: "cipher-" + id,
		ModeSnapshot: model.AssistantModeAutoReview,
		Status:       model.AssistantApprovalStatusPending,
		CreatedAt:    assistantStoreT0,
		ExpiresAt:    assistantStoreT0.Add(10 * time.Minute),
	}
	if err := store.CreateAssistantApproval(testCtx(), a); err != nil {
		t.Fatalf("create approval: %v", err)
	}
	return a
}

func adminIDUint(s string) uint {
	var n uint
	for _, r := range s {
		if r < '0' || r > '9' {
			return 7
		}
		n = n*10 + uint(r-'0')
	}
	if n == 0 {
		return 7
	}
	return n
}

func TestResolveAssistantApprovalApprovedKeepsCipherAndSetsFields(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	resolveApproval(t, store, "apr-1", "7", "sess-r", "run-r")
	now := assistantStoreT0.Add(time.Minute)
	row, err := store.ResolveAssistantApproval(testCtx(), "apr-1", "run-r",
		model.AssistantApprovalStatusApproved, model.AssistantDecidedByAutoReview,
		12, "low", "scoped change", now)
	if err != nil {
		t.Fatalf("resolve approved: %v", err)
	}
	if row.Status != model.AssistantApprovalStatusApproved || row.DecidedBy != model.AssistantDecidedByAutoReview {
		t.Fatalf("unexpected resolved row: %+v", row)
	}
	if row.RiskScore != 12 || row.RiskLevel != "low" || row.Reason != "scoped change" {
		t.Fatalf("risk/reason not stored: %+v", row)
	}
	if row.DecidedAt == nil || !row.DecidedAt.Equal(now.UTC()) {
		t.Fatalf("decided_at not set: %+v", row.DecidedAt)
	}
	if row.ArgumentsEnc != "cipher-apr-1" {
		t.Fatalf("approved approval must keep cipher, got %q", row.ArgumentsEnc)
	}
}

func TestResolveAssistantApprovalDeniedClearsCipherAndTruncates(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	resolveApproval(t, store, "apr-2", "7", "sess-r", "run-r")
	longReason := strings.Repeat("理", 600)
	longLevel := strings.Repeat("L", 40)
	row, err := store.ResolveAssistantApproval(testCtx(), "apr-2", "run-r",
		model.AssistantApprovalStatusDenied, model.AssistantDecidedByAutoReview, 95, longLevel, longReason, assistantStoreT0)
	if err != nil {
		t.Fatalf("resolve denied: %v", err)
	}
	if row.Status != model.AssistantApprovalStatusDenied {
		t.Fatalf("status = %q", row.Status)
	}
	if row.ArgumentsEnc != "" {
		t.Fatalf("denied approval must clear cipher, got %q", row.ArgumentsEnc)
	}
	if len([]rune(row.Reason)) != 512 {
		t.Fatalf("reason length = %d, want 512", len([]rune(row.Reason)))
	}
	if len([]rune(row.RiskLevel)) != 16 {
		t.Fatalf("risk level length = %d, want 16", len([]rune(row.RiskLevel)))
	}
}

func TestResolveAssistantApprovalExpiredCancelledFullAutoAllowed(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	for i, tc := range []struct {
		status    string
		decidedBy string
	}{
		{model.AssistantApprovalStatusExpired, model.AssistantDecidedBySystem},
		{model.AssistantApprovalStatusCancelled, model.AssistantDecidedBySystem},
		{model.AssistantApprovalStatusApproved, model.AssistantDecidedByFullAuto},
	} {
		id := fmt.Sprintf("apr-t-%d", i)
		resolveApproval(t, store, id, "7", "sess-r", "run-r")
		row, err := store.ResolveAssistantApproval(testCtx(), id, "run-r", tc.status, tc.decidedBy, 0, "", "", assistantStoreT0)
		if err != nil {
			t.Fatalf("resolve %s/%s: %v", tc.status, tc.decidedBy, err)
		}
		if row.Status != tc.status || row.DecidedBy != tc.decidedBy {
			t.Fatalf("unexpected row: %+v", row)
		}
	}
}

func TestResolveAssistantApprovalValidation(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	resolveApproval(t, store, "apr-v", "7", "sess-r", "run-r")
	bad := []struct {
		name      string
		status    string
		decidedBy string
		score     int
	}{
		{"pending target", model.AssistantApprovalStatusPending, model.AssistantDecidedByAutoReview, 0},
		{"executing target", model.AssistantApprovalStatusExecuting, model.AssistantDecidedByAutoReview, 0},
		{"executed target", model.AssistantApprovalStatusExecuted, model.AssistantDecidedByAutoReview, 0},
		{"system decided status approved", model.AssistantApprovalStatusApproved, model.AssistantDecidedBySystem, 0},
		{"admin decided_by", model.AssistantApprovalStatusApproved, "admin:7", 0},
		{"empty decided_by", model.AssistantApprovalStatusDenied, "", 0},
		{"score too high", model.AssistantApprovalStatusDenied, model.AssistantDecidedByAutoReview, 101},
		{"score negative", model.AssistantApprovalStatusDenied, model.AssistantDecidedByAutoReview, -1},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.ResolveAssistantApproval(testCtx(), "apr-v", "run-r", tc.status, tc.decidedBy, tc.score, "low", "r", assistantStoreT0); err == nil {
				t.Fatalf("expected validation error")
			}
		})
	}
	row, err := store.GetAssistantApproval(testCtx(), 7, "apr-v")
	if err != nil {
		t.Fatalf("get approval: %v", err)
	}
	if row.Status != model.AssistantApprovalStatusPending || row.ArgumentsEnc != "cipher-apr-v" {
		t.Fatalf("validation failures must not mutate row: %+v", row)
	}
}

func TestResolveAssistantApprovalNotFoundConflictAndWrongRun(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	if _, err := store.ResolveAssistantApproval(testCtx(), "missing", "run-r", model.AssistantApprovalStatusDenied, model.AssistantDecidedByAutoReview, 1, "low", "", assistantStoreT0); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("missing row err = %v, want ErrAssistantNotFound", err)
	}
	resolveApproval(t, store, "apr-c", "7", "sess-r", "run-r")
	if _, err := store.ResolveAssistantApproval(testCtx(), "apr-c", "other-run", model.AssistantApprovalStatusDenied, model.AssistantDecidedByAutoReview, 1, "low", "", assistantStoreT0); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("wrong run err = %v, want ErrAssistantConflict", err)
	}
	if _, err := store.ResolveAssistantApproval(testCtx(), "apr-c", "run-r", model.AssistantApprovalStatusDenied, model.AssistantDecidedByAutoReview, 1, "low", "first", assistantStoreT0); err != nil {
		t.Fatalf("first resolve: %v", err)
	}
	if _, err := store.ResolveAssistantApproval(testCtx(), "apr-c", "run-r", model.AssistantApprovalStatusDenied, model.AssistantDecidedByAutoReview, 1, "low", "second", assistantStoreT0); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("second resolve err = %v, want ErrAssistantConflict", err)
	}
}

func TestResolveAssistantApprovalConcurrentExactlyOne(t *testing.T) {
	store := newTestStore(t)
	resolveApproval(t, store, "apr-race", "7", "sess-r", "run-r")
	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := store.ResolveAssistantApproval(testCtx(), "apr-race", "run-r",
				model.AssistantApprovalStatusDenied, model.AssistantDecidedByAutoReview, i, "low", "r", assistantStoreT0)
			if err == nil {
				mu.Lock()
				success++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if success != 1 {
		t.Fatalf("concurrent resolve successes = %d, want 1", success)
	}
}
