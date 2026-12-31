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

// 管理助手存储层黑盒测试：会话/运行/事件/审批的 CAS 状态机、owner 条件与清理。
//
// 每个测试使用独立临时 SQLite（newTestStore），并发场景用 goroutine + WaitGroup，
// 需在 -race 下通过；表侧断言通过 openReadDB 另开连接直读落库结果。

package model_test

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/tencentcloud/aigate/internal/model"
)

// assistantStoreT0 是测试用的基准时间（UTC）。
var assistantStoreT0 = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

// assistantStoreNewSession 创建一条归属 adminID 的会话并返回实体。
func assistantStoreNewSession(t *testing.T, store *model.Store, adminID uint, id string) *model.AssistantSession {
	t.Helper()
	sess, err := store.CreateAssistantSession(testCtx(), adminID, "会话 "+id, model.AssistantModeManual, id)
	if err != nil {
		t.Fatalf("create assistant session %q: %v", id, err)
	}
	return sess
}

// assistantStoreClaim 以固定时间抢占会话的运行，并断言成功。
func assistantStoreClaim(t *testing.T, store *model.Store, adminID uint, sessionID, runID string, now time.Time) *model.AssistantRun {
	t.Helper()
	run, err := store.ClaimAssistantRun(testCtx(), sessionID, adminID, runID, model.AssistantModeManual, "instance-1", now)
	if err != nil {
		t.Fatalf("claim assistant run %q: %v", runID, err)
	}
	return run
}

// assistantStoreApproval 构造并落一条审批记录（默认 pending、T0 创建、T0+10m 过期）。
func assistantStoreApproval(t *testing.T, store *model.Store, a *model.AssistantApproval) *model.AssistantApproval {
	t.Helper()
	if a.Status == "" {
		a.Status = model.AssistantApprovalStatusPending
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = assistantStoreT0
	}
	if a.ExpiresAt.IsZero() {
		a.ExpiresAt = assistantStoreT0.Add(10 * time.Minute)
	}
	if a.ArgumentsEnc == "" {
		a.ArgumentsEnc = "cipher-default"
	}
	if err := store.CreateAssistantApproval(testCtx(), a); err != nil {
		t.Fatalf("create assistant approval %q: %v", a.ID, err)
	}
	return a
}

// assistantStoreApprovalWithStatus 构造一条指定状态（含终态/执行中）的审批记录。
func assistantStoreApprovalWithStatus(t *testing.T, store *model.Store, id string, adminID uint, sessionID, runID, status string, enc string) *model.AssistantApproval {
	t.Helper()
	now := assistantStoreT0
	return assistantStoreApproval(t, store, &model.AssistantApproval{
		ID:           id,
		AdminUserID:  adminID,
		SessionID:    sessionID,
		RunID:        runID,
		Status:       status,
		ArgumentsEnc: enc,
		DecidedAt:    &now,
	})
}

// assistantStoreApprovalRow 按 owner 读取审批行并在失败时终止测试。
func assistantStoreApprovalRow(t *testing.T, store *model.Store, adminID uint, id string) *model.AssistantApproval {
	t.Helper()
	row, err := store.GetAssistantApproval(testCtx(), adminID, id)
	if err != nil {
		t.Fatalf("get assistant approval %q: %v", id, err)
	}
	return row
}

// assistantStoreStrPtr 返回字符串指针，便于传可选更新字段。
func assistantStoreStrPtr(s string) *string { return &s }

func TestAssistantStoreSessionLifecycle(t *testing.T) {

	store := newTestStore(t)
	ctx := testCtx()

	sess, err := store.CreateAssistantSession(ctx, 7, "第一个会话", model.AssistantModeManual, "sess-1")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if sess.AdminUserID != 7 || sess.ID != "sess-1" || sess.Mode != model.AssistantModeManual {
		t.Fatalf("unexpected session: %+v", sess)
	}
	if sess.State != "{}" || sess.ActiveRunID != "" {
		t.Fatalf("expected default state {} and empty active run, got state=%q active=%q", sess.State, sess.ActiveRunID)
	}
	if sess.CreatedAt.IsZero() || sess.UpdatedAt.IsZero() {
		t.Fatalf("expected timestamps set: %+v", sess)
	}

	if _, err := store.CreateAssistantSession(ctx, 7, "第二个会话", model.AssistantModeAutoReview, "sess-2"); err != nil {
		t.Fatalf("create second session: %v", err)
	}
	// 重复主键映射为冲突。
	if _, err := store.CreateAssistantSession(ctx, 7, "重复", model.AssistantModeManual, "sess-1"); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("duplicate session create error = %v, want ErrAssistantConflict", err)
	}
	// 非法模式拒绝。
	if _, err := store.CreateAssistantSession(ctx, 7, "坏模式", "unknown", "sess-bad"); !model.IsValidationError(err) {
		t.Fatalf("invalid mode create error = %v, want validation error", err)
	}

	// 更新 sess-1 后它应排到列表首位。
	time.Sleep(2 * time.Millisecond)
	title := "改名后的会话"
	mode := model.AssistantModeFullAuto
	updated, err := store.UpdateAssistantSession(ctx, 7, "sess-1", &title, &mode)
	if err != nil {
		t.Fatalf("update session: %v", err)
	}
	if updated.Title != title || updated.Mode != mode {
		t.Fatalf("update not applied: %+v", updated)
	}
	if _, err := store.UpdateAssistantSession(ctx, 7, "sess-1", nil, nil); err != nil {
		t.Fatalf("touch update session: %v", err)
	}
	if got, err := store.GetAssistantSession(ctx, 7, "sess-1"); err != nil || got.Title != title {
		t.Fatalf("get updated session = %+v, err=%v", got, err)
	}
	if _, err := store.UpdateAssistantSession(ctx, 7, "sess-1", nil, assistantStoreStrPtr("nope")); !model.IsValidationError(err) {
		t.Fatalf("invalid mode update error = %v, want validation error", err)
	}

	// 列表按 updated_at 倒序。
	rows, err := store.ListAssistantSessions(ctx, 7, 10, 0)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != "sess-1" || rows[1].ID != "sess-2" {
		t.Fatalf("unexpected session list order: %+v", rows)
	}
	page, err := store.ListAssistantSessions(ctx, 7, 1, 1)
	if err != nil {
		t.Fatalf("list sessions page: %v", err)
	}
	if len(page) != 1 || page[0].ID != "sess-2" {
		t.Fatalf("unexpected paged sessions: %+v", page)
	}
	empty, err := store.ListAssistantSessions(ctx, 99, 10, 0)
	if err != nil {
		t.Fatalf("list other admin sessions: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v", empty)
	}

	// 会话状态更新。
	if err := store.UpdateAssistantSessionState(ctx, 7, "sess-1", []byte(`{"step":2}`)); err != nil {
		t.Fatalf("update session state: %v", err)
	}
	got, err := store.GetAssistantSession(ctx, 7, "sess-1")
	if err != nil {
		t.Fatalf("get session after state update: %v", err)
	}
	if got.State != `{"step":2}` {
		t.Fatalf("state = %q, want {\"step\":2}", got.State)
	}

	if _, err := store.GetAssistantSession(ctx, 7, "missing"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("get missing session error = %v, want ErrAssistantNotFound", err)
	}

	// 软删除：读不到且列表不再包含。
	if err := store.DeleteAssistantSession(ctx, 7, "sess-2"); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	if _, err := store.GetAssistantSession(ctx, 7, "sess-2"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("get deleted session error = %v, want ErrAssistantNotFound", err)
	}
	if err := store.DeleteAssistantSession(ctx, 7, "sess-2"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("delete deleted session error = %v, want ErrAssistantNotFound", err)
	}
	rows, err = store.ListAssistantSessions(ctx, 7, 10, 0)
	if err != nil {
		t.Fatalf("list after delete: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != "sess-1" {
		t.Fatalf("unexpected list after delete: %+v", rows)
	}
}

func TestAssistantStoreSessionOwnerIsolation(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	assistantStoreNewSession(t, store, 7, "sess-owner")

	// 他人会话一律按不存在处理。
	if _, err := store.GetAssistantSession(ctx, 8, "sess-owner"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin get session error = %v, want ErrAssistantNotFound", err)
	}
	title := "越权改名"
	if _, err := store.UpdateAssistantSession(ctx, 8, "sess-7-other", &title, nil); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin update session error = %v, want ErrAssistantNotFound", err)
	}
	if _, err := store.UpdateAssistantSession(ctx, 8, "sess-owner", &title, nil); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin update session error = %v, want ErrAssistantNotFound", err)
	}
	if err := store.UpdateAssistantSessionState(ctx, 8, "sess-owner", []byte(`{"hack":true}`)); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin update state error = %v, want ErrAssistantNotFound", err)
	}
	if err := store.DeleteAssistantSession(ctx, 8, "sess-owner"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin delete session error = %v, want ErrAssistantNotFound", err)
	}
	got, err := store.GetAssistantSession(ctx, 7, "sess-owner")
	if err != nil {
		t.Fatalf("owner session should remain: %v", err)
	}
	if got.Title != "会话 sess-owner" || got.State != "{}" {
		t.Fatalf("owner session was mutated: %+v", got)
	}
}

func TestAssistantStoreDeleteSessionAbortsRun(t *testing.T) {
	t.Parallel()

	store, dsn := newTestStoreAt(t)
	ctx := testCtx()
	assistantStoreNewSession(t, store, 7, "sess-del")
	assistantStoreClaim(t, store, 7, "sess-del", "run-del", assistantStoreT0)
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-del-pending", AdminUserID: 7, SessionID: "sess-del", RunID: "run-del",
	})
	assistantStoreApprovalWithStatus(t, store, "app-del-executing", 7, "sess-del", "run-del", model.AssistantApprovalStatusExecuting, "cipher-exec")

	if err := store.DeleteAssistantSession(ctx, 7, "sess-del"); err != nil {
		t.Fatalf("delete session with active run: %v", err)
	}
	if _, err := store.GetAssistantSession(ctx, 7, "sess-del"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("deleted session should not be readable: %v", err)
	}

	db := openReadDB(t, dsn)
	var run model.AssistantRun
	if err := db.Where("id = ? AND session_id = ?", "run-del", "sess-del").First(&run).Error; err != nil {
		t.Fatalf("load run row: %v", err)
	}
	if run.Status != model.AssistantRunStatusAborted || run.EndedAt == nil {
		t.Fatalf("active run not aborted on session delete: %+v", run)
	}
	if run.ErrorCode != model.AssistantErrorCodeSessionDeleted {
		t.Fatalf("run error code = %q, want %q", run.ErrorCode, model.AssistantErrorCodeSessionDeleted)
	}
	// pending 审批转 cancelled 并清密文；executing 留给执行路径完成。
	pending := assistantStoreApprovalRow(t, store, 7, "app-del-pending")
	if pending.Status != model.AssistantApprovalStatusCancelled || pending.ArgumentsEnc != "" {
		t.Fatalf("pending approval not cancelled/cleared: %+v", pending)
	}
	executing := assistantStoreApprovalRow(t, store, 7, "app-del-executing")
	if executing.Status != model.AssistantApprovalStatusExecuting || executing.ArgumentsEnc != "cipher-exec" {
		t.Fatalf("executing approval should be untouched: %+v", executing)
	}
	// 会话行只是软删，仍留在表中。
	if n := countRows(t, db.Unscoped(), &model.AssistantSession{}, "id = ? AND deleted_at <> '1970-01-01 00:00:00'", "sess-del"); n != 1 {
		t.Fatalf("soft-deleted session rows = %d, want 1", n)
	}
}

func TestAssistantStoreClaimRunConcurrent(t *testing.T) {
	store := newTestStore(t)
	ctx := testCtx()
	assistantStoreNewSession(t, store, 7, "sess-race")

	const workers = 2
	runIDs := []string{"run-a", "run-b"}
	start := make(chan struct{})
	type result struct {
		runID string
		err   error
	}
	results := make(chan result, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(runID string) {
			defer wg.Done()
			<-start
			_, err := store.ClaimAssistantRun(ctx, "sess-race", 7, runID, model.AssistantModeManual, "instance-1", assistantStoreT0)
			results <- result{runID: runID, err: err}
		}(runIDs[i])
	}
	close(start)
	wg.Wait()
	close(results)

	winners := 0
	winnerID := ""
	for res := range results {
		if res.err == nil {
			winners++
			winnerID = res.runID
			continue
		}
		if !errors.Is(res.err, model.ErrAssistantRunActive) {
			t.Fatalf("losing claim error = %v, want ErrAssistantRunActive", res.err)
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent claims succeeded %d times, want exactly 1", winners)
	}
	sess, err := store.GetAssistantSession(ctx, 7, "sess-race")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if sess.ActiveRunID != winnerID {
		t.Fatalf("active_run_id = %q, want winner %q", sess.ActiveRunID, winnerID)
	}
	active, err := store.GetActiveAssistantRun(ctx, 7, "sess-race")
	if err != nil {
		t.Fatalf("get active run: %v", err)
	}
	if active.ID != winnerID || active.Status != model.AssistantRunStatusRunning || active.RequestID != winnerID {
		t.Fatalf("unexpected active run: %+v", active)
	}
}

func TestAssistantStoreStaleRunReclaimAndAbort(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	t0 := assistantStoreT0

	// 场景一：活跃运行在租约内拒绝抢占；租约过期后可抢占并中止旧运行。
	assistantStoreNewSession(t, store, 7, "sess-stale")
	assistantStoreClaim(t, store, 7, "sess-stale", "run-old", t0)
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-old", AdminUserID: 7, SessionID: "sess-stale", RunID: "run-old",
	})
	if _, err := store.ClaimAssistantRun(ctx, "sess-stale", 7, "run-rejected", model.AssistantModeManual, "instance-2", t0.Add(30*time.Second)); !errors.Is(err, model.ErrAssistantRunActive) {
		t.Fatalf("claim during live lease error = %v, want ErrAssistantRunActive", err)
	}
	runNew := assistantStoreClaim(t, store, 7, "sess-stale", "run-new", t0.Add(61*time.Second))
	if runNew.LeaseUntil == nil || !runNew.LeaseUntil.Equal(t0.Add(61*time.Second+model.AssistantRunLease)) {
		t.Fatalf("lease_until = %v, want now+lease", runNew.LeaseUntil)
	}
	if got, err := store.GetAssistantSession(ctx, 7, "sess-stale"); err != nil || got.ActiveRunID != "run-new" {
		t.Fatalf("session active run after reclaim = %+v, err=%v", got, err)
	}
	active, err := store.GetActiveAssistantRun(ctx, 7, "sess-stale")
	if err != nil || active.ID != "run-new" {
		t.Fatalf("active run after reclaim = %+v, err=%v", active, err)
	}
	// 旧运行转 aborted、释放其 pending 审批并清密文。
	oldApproval := assistantStoreApprovalRow(t, store, 7, "app-old")
	if oldApproval.Status != model.AssistantApprovalStatusCancelled || oldApproval.ArgumentsEnc != "" {
		t.Fatalf("old run approval not cancelled/cleared: %+v", oldApproval)
	}

	// 场景二：AbortStaleAssistantRuns 回收死运行、释放 active_run_id 与审批。
	assistantStoreNewSession(t, store, 7, "sess-abort")
	assistantStoreClaim(t, store, 7, "sess-abort", "run-dead", t0)
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-dead", AdminUserID: 7, SessionID: "sess-abort", RunID: "run-dead",
	})
	if n, err := store.AbortStaleAssistantRuns(ctx, t0.Add(30*time.Second)); err != nil || n != 0 {
		t.Fatalf("abort before lease expiry = (%d, %v), want (0, nil)", n, err)
	}
	n, err := store.AbortStaleAssistantRuns(ctx, t0.Add(61*time.Second))
	if err != nil || n != 1 {
		t.Fatalf("abort after lease expiry = (%d, %v), want (1, nil)", n, err)
	}
	if n, err := store.AbortStaleAssistantRuns(ctx, t0.Add(120*time.Second)); err != nil || n != 0 {
		t.Fatalf("idempotent abort = (%d, %v), want (0, nil)", n, err)
	}
	got, err := store.GetAssistantSession(ctx, 7, "sess-abort")
	if err != nil {
		t.Fatalf("get aborted session: %v", err)
	}
	if got.ActiveRunID != "" {
		t.Fatalf("active_run_id not released: %q", got.ActiveRunID)
	}
	if _, err := store.GetActiveAssistantRun(ctx, 7, "sess-abort"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("active run after abort error = %v, want ErrAssistantNotFound", err)
	}
	deadApproval := assistantStoreApprovalRow(t, store, 7, "app-dead")
	if deadApproval.Status != model.AssistantApprovalStatusCancelled || deadApproval.ArgumentsEnc != "" {
		t.Fatalf("dead run approval not cancelled/cleared: %+v", deadApproval)
	}

	// 场景三：续租后过期时间顺延，不能被回收；超过新租约后可以抢占。
	assistantStoreNewSession(t, store, 7, "sess-renew")
	assistantStoreClaim(t, store, 7, "sess-renew", "run-renew", t0)
	if err := store.RenewAssistantRunLease(ctx, "run-renew", t0.Add(120*time.Second)); err != nil {
		t.Fatalf("renew lease: %v", err)
	}
	if n, err := store.AbortStaleAssistantRuns(ctx, t0.Add(61*time.Second)); err != nil || n != 0 {
		t.Fatalf("abort after renew = (%d, %v), want (0, nil)", n, err)
	}
	if _, err := store.ClaimAssistantRun(ctx, "sess-renew", 7, "run-renew-2", model.AssistantModeManual, "instance-2", t0.Add(61*time.Second)); !errors.Is(err, model.ErrAssistantRunActive) {
		t.Fatalf("claim after renew error = %v, want ErrAssistantRunActive", err)
	}
	if _, err := store.ClaimAssistantRun(ctx, "sess-renew", 7, "run-renew-2", model.AssistantModeManual, "instance-2", t0.Add(121*time.Second)); err != nil {
		t.Fatalf("claim after renewed lease expiry: %v", err)
	}
	if err := store.RenewAssistantRunLease(ctx, "missing-run", t0); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("renew missing run error = %v, want ErrAssistantNotFound", err)
	}
}

func TestAssistantStoreRunFinishAndCancel(t *testing.T) {
	t.Parallel()

	store, dsn := newTestStoreAt(t)
	ctx := testCtx()
	t0 := assistantStoreT0

	assistantStoreNewSession(t, store, 7, "sess-finish")
	assistantStoreClaim(t, store, 7, "sess-finish", "run-finish", t0)
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-finish-pending", AdminUserID: 7, SessionID: "sess-finish", RunID: "run-finish",
	})
	approved := assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-finish-approved", AdminUserID: 7, SessionID: "sess-finish", RunID: "run-finish",
	})
	if _, err := store.DecideAssistantApproval(ctx, approved.ID, 7, true, "", nil, t0); err != nil {
		t.Fatalf("approve for finish test: %v", err)
	}

	// 取消请求：owner 条件与标记位。
	gotRunID, err := store.RequestAssistantRunCancel(ctx, 7, "sess-finish")
	if err != nil || gotRunID != "run-finish" {
		t.Fatalf("request cancel = (%q, %v), want (run-finish, nil)", gotRunID, err)
	}
	if requested, err := store.GetAssistantRunCancelRequested(ctx, "run-finish"); err != nil || !requested {
		t.Fatalf("cancel requested = (%v, %v), want (true, nil)", requested, err)
	}
	if _, err := store.GetAssistantRunCancelRequested(ctx, "missing-run"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("cancel requested missing run error = %v, want ErrAssistantNotFound", err)
	}
	if _, err := store.RequestAssistantRunCancel(ctx, 8, "sess-finish"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin request cancel error = %v, want ErrAssistantNotFound", err)
	}
	if runID, err := store.RequestAssistantRunCancel(ctx, 7, "sess-no-run"); !errors.Is(err, model.ErrAssistantNotFound) || runID != "" {
		t.Fatalf("request cancel on missing session = (%q, %v), want (\"\", ErrAssistantNotFound)", runID, err)
	}

	// 非法终态：拒绝。
	if err := store.FinishAssistantRun(ctx, "run-finish", model.AssistantRunStatusRunning, "", ""); !model.IsValidationError(err) {
		t.Fatalf("finish with non-terminal status error = %v, want validation error", err)
	}

	if err := store.FinishAssistantRun(ctx, "run-finish", model.AssistantRunStatusFailed, "upstream_error", "upstream failed"); err != nil {
		t.Fatalf("finish run: %v", err)
	}
	sess, err := store.GetAssistantSession(ctx, 7, "sess-finish")
	if err != nil {
		t.Fatalf("get session after finish: %v", err)
	}
	if sess.ActiveRunID != "" {
		t.Fatalf("active_run_id not released on finish: %q", sess.ActiveRunID)
	}
	if _, err := store.GetActiveAssistantRun(ctx, 7, "sess-finish"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("active run after finish error = %v, want ErrAssistantNotFound", err)
	}
	// 结束运行会终止其审批并清密文。
	pending := assistantStoreApprovalRow(t, store, 7, "app-finish-pending")
	if pending.Status != model.AssistantApprovalStatusCancelled || pending.ArgumentsEnc != "" {
		t.Fatalf("pending approval not cancelled on finish: %+v", pending)
	}
	approvedRow := assistantStoreApprovalRow(t, store, 7, "app-finish-approved")
	if approvedRow.Status != model.AssistantApprovalStatusAborted || approvedRow.ArgumentsEnc != "" {
		t.Fatalf("approved approval not aborted on finish: %+v", approvedRow)
	}
	db := openReadDB(t, dsn)
	var run model.AssistantRun
	if err := db.Where("id = ?", "run-finish").First(&run).Error; err != nil {
		t.Fatalf("load finished run: %v", err)
	}
	if run.Status != model.AssistantRunStatusFailed || run.ErrorCode != "upstream_error" || run.ErrorMessage != "upstream failed" {
		t.Fatalf("finished run fields not persisted: %+v", run)
	}
	if run.EndedAt == nil {
		t.Fatalf("ended_at not set: %+v", run)
	}
	if !run.CancelRequested {
		t.Fatalf("cancel_requested lost: %+v", run)
	}
	// 幂等：重复相同终态返回 nil；不同终态冲突；不存在返回 NotFound。
	if err := store.FinishAssistantRun(ctx, "run-finish", model.AssistantRunStatusFailed, "upstream_error", "upstream failed"); err != nil {
		t.Fatalf("idempotent finish: %v", err)
	}
	if err := store.FinishAssistantRun(ctx, "run-finish", model.AssistantRunStatusCompleted, "", ""); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("finish after terminal error = %v, want ErrAssistantConflict", err)
	}
	if err := store.FinishAssistantRun(ctx, "missing-run", model.AssistantRunStatusCompleted, "", ""); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("finish missing run error = %v, want ErrAssistantNotFound", err)
	}
	// 无活跃运行时取消请求是幂等空操作。
	assistantStoreNewSession(t, store, 7, "sess-idle")
	if runID, err := store.RequestAssistantRunCancel(ctx, 7, "sess-idle"); err != nil || runID != "" {
		t.Fatalf("request cancel without run = (%q, %v), want (\"\", nil)", runID, err)
	}
}

func TestAssistantStoreGetActiveRunOwnerIsolation(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	assistantStoreNewSession(t, store, 7, "sess-active")
	if _, err := store.GetActiveAssistantRun(ctx, 7, "sess-active"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("no active run error = %v, want ErrAssistantNotFound", err)
	}
	assistantStoreClaim(t, store, 7, "sess-active", "run-active", assistantStoreT0)
	if run, err := store.GetActiveAssistantRun(ctx, 7, "sess-active"); err != nil || run.ID != "run-active" {
		t.Fatalf("owner get active run = (%+v, %v)", run, err)
	}
	if _, err := store.GetActiveAssistantRun(ctx, 8, "sess-active"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin get active run error = %v, want ErrAssistantNotFound", err)
	}
	if _, err := store.GetActiveAssistantRun(ctx, 7, "missing-session"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("missing session get active run error = %v, want ErrAssistantNotFound", err)
	}
}

func TestAssistantStoreSessionEvents(t *testing.T) {
	t.Parallel()

	store, dsn := newTestStoreAt(t)
	ctx := testCtx()
	assistantStoreNewSession(t, store, 7, "sess-ev")

	payloads := []string{`{"n":1}`, `{"n":2}`, `{"n":3}`}
	for _, ev := range payloads {
		if err := store.AppendAssistantSessionEvent(ctx, "sess-ev", []byte(ev)); err != nil {
			t.Fatalf("append session event: %v", err)
		}
	}
	all, err := store.ListAssistantSessionEvents(ctx, 7, "sess-ev", 100)
	if err != nil {
		t.Fatalf("list session events: %v", err)
	}
	if len(all) != 3 || all[0].Event != payloads[0] || all[2].Event != payloads[2] {
		t.Fatalf("unexpected session events: %+v", all)
	}
	for i := 1; i < len(all); i++ {
		if all[i].ID <= all[i-1].ID {
			t.Fatalf("session events not ascending by id: %+v", all)
		}
	}
	// limit 取最近 N 条，返回时仍按时间正序。
	last, err := store.ListAssistantSessionEvents(ctx, 7, "sess-ev", 2)
	if err != nil {
		t.Fatalf("list session events limited: %v", err)
	}
	if len(last) != 2 || last[0].Event != payloads[1] || last[1].Event != payloads[2] {
		t.Fatalf("unexpected limited session events: %+v", last)
	}
	// 他人或不存在会话一律 NotFound。
	if _, err := store.ListAssistantSessionEvents(ctx, 8, "sess-ev", 10); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin list session events error = %v, want ErrAssistantNotFound", err)
	}
	if _, err := store.ListAssistantSessionEvents(ctx, 7, "missing", 10); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("missing session list session events error = %v, want ErrAssistantNotFound", err)
	}

	// 超限裁剪：预置上限条事件后追加 1 条，应只保留最近 AssistantSessionEventLimit 条。
	assistantStoreNewSession(t, store, 7, "sess-ev-trim")
	db := openReadDB(t, dsn)
	// 注意：openReadDB 打开的连接也会用到同一 SQLite 文件，批量写入一次事务完成。
	now := time.Now().UTC()
	seed := make([]model.AssistantSessionEvent, 0, model.AssistantSessionEventLimit)
	for i := 0; i < model.AssistantSessionEventLimit; i++ {
		seed = append(seed, model.AssistantSessionEvent{
			SessionID: "sess-ev-trim",
			Event:     `{"i":` + itoaTest(i) + `}`,
			CreatedAt: now,
		})
	}
	if err := db.Create(&seed).Error; err != nil {
		t.Fatalf("seed session events: %v", err)
	}
	total := model.AssistantSessionEventLimit + 1
	if err := store.AppendAssistantSessionEvent(ctx, "sess-ev-trim", []byte(`{"i":`+itoaTest(total-1)+`}`)); err != nil {
		t.Fatalf("append trim event: %v", err)
	}
	trimmed, err := store.ListAssistantSessionEvents(ctx, 7, "sess-ev-trim", 1<<30)
	if err != nil {
		t.Fatalf("list trimmed events: %v", err)
	}
	if len(trimmed) != model.AssistantSessionEventLimit {
		t.Fatalf("trimmed events = %d, want %d", len(trimmed), model.AssistantSessionEventLimit)
	}
	if want := `{"i":1}`; trimmed[0].Event != want {
		t.Fatalf("oldest retained event = %q, want %q", trimmed[0].Event, want)
	}
	if want := `{"i":` + itoaTest(total-1) + `}`; trimmed[len(trimmed)-1].Event != want {
		t.Fatalf("newest retained event = %q, want %q", trimmed[len(trimmed)-1].Event, want)
	}
}

// itoaTest 将小整数格式化为十进制字符串（避免测试引入 strconv 以外依赖）。
func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func TestAssistantStoreRunEvents(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	for _, seq := range []int64{1, 3, 2} {
		if err := store.AppendAssistantRunEvent(ctx, "run-ev", seq, []byte(`{"seq":`+itoaTest(int(seq))+`}`)); err != nil {
			t.Fatalf("append run event seq %d: %v", seq, err)
		}
	}
	// 重复 (run_id, seq) 必须失败。
	if err := store.AppendAssistantRunEvent(ctx, "run-ev", 2, []byte(`{"dup":true}`)); err == nil {
		t.Fatal("duplicate run event seq should fail")
	}
	all, err := store.ListAssistantRunEvents(ctx, "run-ev", 0)
	if err != nil {
		t.Fatalf("list run events: %v", err)
	}
	if len(all) != 3 || all[0].Seq != 1 || all[1].Seq != 2 || all[2].Seq != 3 {
		t.Fatalf("run events not ordered by seq: %+v", all)
	}
	after, err := store.ListAssistantRunEvents(ctx, "run-ev", 1)
	if err != nil {
		t.Fatalf("list run events after 1: %v", err)
	}
	if len(after) != 2 || after[0].Seq != 2 || after[1].Seq != 3 {
		t.Fatalf("unexpected run events after seq: %+v", after)
	}
	empty, err := store.ListAssistantRunEvents(ctx, "run-missing", 0)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("missing run events = (%#v, %v), want empty non-nil slice", empty, err)
	}
}

func TestAssistantStoreApprovalCreateAndGet(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()

	a := assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-1", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		Reason: "模型自述意图",
	})
	got, err := store.GetAssistantApproval(ctx, 7, a.ID)
	if err != nil {
		t.Fatalf("get approval: %v", err)
	}
	if got.ID != "app-1" || got.ArgumentsEnc != "cipher-default" || got.Reason != "模型自述意图" {
		t.Fatalf("unexpected approval: %+v", got)
	}
	if _, err := store.GetAssistantApproval(ctx, 8, a.ID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin get approval error = %v, want ErrAssistantNotFound", err)
	}
	if _, err := store.GetAssistantApproval(ctx, 7, "missing"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("missing approval get error = %v, want ErrAssistantNotFound", err)
	}

	// 列表按 owner 过滤并按创建顺序返回。
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-2", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		CreatedAt: assistantStoreT0.Add(time.Second),
	})
	rows, err := store.ListAssistantSessionApprovals(ctx, 7, "sess-1")
	if err != nil {
		t.Fatalf("list session approvals: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != "app-1" || rows[1].ID != "app-2" {
		t.Fatalf("unexpected session approvals: %+v", rows)
	}
	if other, err := store.ListAssistantSessionApprovals(ctx, 8, "sess-1"); err != nil || len(other) != 0 {
		t.Fatalf("other admin session approvals = (%#v, %v), want empty", other, err)
	}
	none, err := store.ListAssistantSessionApprovals(ctx, 7, "sess-none")
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("empty session approvals = (%#v, %v), want empty non-nil", none, err)
	}

	// 默认值：状态 pending、时间回填、过期时间晚于创建时间。
	def := &model.AssistantApproval{ID: "app-default", AdminUserID: 7, ArgumentsEnc: "cipher"}
	if err := store.CreateAssistantApproval(ctx, def); err != nil {
		t.Fatalf("create approval with defaults: %v", err)
	}
	gotDef, err := store.GetAssistantApproval(ctx, 7, def.ID)
	if err != nil {
		t.Fatalf("get default approval: %v", err)
	}
	if gotDef.Status != model.AssistantApprovalStatusPending || gotDef.CreatedAt.IsZero() || !gotDef.ExpiresAt.After(gotDef.CreatedAt) {
		t.Fatalf("unexpected default approval: %+v", gotDef)
	}

	// 终态创建时密文立即清空；空 ID/非法状态拒绝；重复主键冲突。
	terminal := &model.AssistantApproval{
		ID: "app-terminal", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		Status: model.AssistantApprovalStatusDenied, ArgumentsEnc: "cipher-terminal",
		CreatedAt: assistantStoreT0, ExpiresAt: assistantStoreT0.Add(time.Minute),
	}
	if err := store.CreateAssistantApproval(ctx, terminal); err != nil {
		t.Fatalf("create terminal approval: %v", err)
	}
	gotTerminal := assistantStoreApprovalRow(t, store, 7, "app-terminal")
	if gotTerminal.ArgumentsEnc != "" {
		t.Fatalf("terminal approval cipher not cleared: %+v", gotTerminal)
	}
	if err := store.CreateAssistantApproval(ctx, &model.AssistantApproval{AdminUserID: 7}); !model.IsValidationError(err) {
		t.Fatalf("create approval without id error = %v, want validation error", err)
	}
	if err := store.CreateAssistantApproval(ctx, &model.AssistantApproval{ID: "app-bad", AdminUserID: 7, Status: "bogus"}); !model.IsValidationError(err) {
		t.Fatalf("create approval with bad status error = %v, want validation error", err)
	}
	if err := store.CreateAssistantApproval(ctx, &model.AssistantApproval{ID: "app-1", AdminUserID: 7}); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("duplicate approval create error = %v, want ErrAssistantConflict", err)
	}
}

func TestAssistantStoreDecideApprovalConcurrent(t *testing.T) {
	store := newTestStore(t)
	ctx := testCtx()
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-race", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1", Reason: "orig",
	})

	start := make(chan struct{})
	type result struct {
		enc string
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for _, suffix := range []string{"a", "b"} {
		wg.Add(1)
		go func(enc string) {
			defer wg.Done()
			<-start
			_, err := store.DecideAssistantApproval(ctx, "app-race", 7, true, "reason-"+enc, []byte(enc), assistantStoreT0)
			results <- result{enc: enc, err: err}
		}("enc-" + suffix)
	}
	close(start)
	wg.Wait()
	close(results)

	winners := 0
	winnerEnc := ""
	for res := range results {
		if res.err == nil {
			winners++
			winnerEnc = res.enc
			continue
		}
		if !errors.Is(res.err, model.ErrAssistantConflict) {
			t.Fatalf("losing decide error = %v, want ErrAssistantConflict", res.err)
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent decisions succeeded %d times, want exactly 1", winners)
	}
	row := assistantStoreApprovalRow(t, store, 7, "app-race")
	if row.Status != model.AssistantApprovalStatusApproved {
		t.Fatalf("status = %q, want approved", row.Status)
	}
	if row.ArgumentsEnc != winnerEnc {
		t.Fatalf("arguments_enc = %q, want winner %q", row.ArgumentsEnc, winnerEnc)
	}
	if row.DecidedBy != model.AssistantDecidedByAdminPrefix+"7" {
		t.Fatalf("decided_by = %q, want admin:7", row.DecidedBy)
	}
	if row.DecidedAt == nil || !row.DecidedAt.Equal(assistantStoreT0) {
		t.Fatalf("decided_at = %v, want %v", row.DecidedAt, assistantStoreT0)
	}
	if row.Reason != "reason-"+winnerEnc {
		t.Fatalf("reason = %q, want winner reason", row.Reason)
	}
}

func TestAssistantStoreDecideApprovalExpiredAndOwner(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	t0 := assistantStoreT0

	// 过期决定：返回冲突并顺带把 pending 置 expired 清密文。
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-expired", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		ExpiresAt: t0,
	})
	_, err := store.DecideAssistantApproval(ctx, "app-expired", 7, true, "late", nil, t0.Add(time.Second))
	if !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("expired decision error = %v, want ErrAssistantConflict", err)
	}
	row := assistantStoreApprovalRow(t, store, 7, "app-expired")
	if row.Status != model.AssistantApprovalStatusExpired || row.ArgumentsEnc != "" {
		t.Fatalf("expired approval not marked expired/cleared: %+v", row)
	}
	if row.DecidedBy != model.AssistantDecidedBySystem || row.DecidedAt == nil {
		t.Fatalf("expired approval decider fields wrong: %+v", row)
	}

	// 非本人决定：NotFound，行保持不变。
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-owner", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
	})
	if _, err := store.DecideAssistantApproval(ctx, "app-owner", 8, false, "hijack", nil, t0); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin decide error = %v, want ErrAssistantNotFound", err)
	}
	ownerRow := assistantStoreApprovalRow(t, store, 7, "app-owner")
	if ownerRow.Status != model.AssistantApprovalStatusPending || ownerRow.ArgumentsEnc != "cipher-default" {
		t.Fatalf("owner approval mutated by other admin: %+v", ownerRow)
	}
	if _, err := store.DecideAssistantApproval(ctx, "missing", 7, true, "", nil, t0); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("decide missing approval error = %v, want ErrAssistantNotFound", err)
	}

	// 已决定后再次决定：冲突。
	approved, err := store.DecideAssistantApproval(ctx, "app-owner", 7, true, "", nil, t0)
	if err != nil {
		t.Fatalf("decide owner approval: %v", err)
	}
	if approved.Status != model.AssistantApprovalStatusApproved {
		t.Fatalf("approved status = %q", approved.Status)
	}
	if _, err := store.DecideAssistantApproval(ctx, "app-owner", 7, false, "", nil, t0); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("second decide error = %v, want ErrAssistantConflict", err)
	}
}

func TestAssistantStoreDecideApprovalApproveDenyCipher(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	t0 := assistantStoreT0

	// 批准且不更新密文/原因：保留原值。
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-keep", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		ArgumentsEnc: "cipher-orig", Reason: "model reason",
	})
	kept, err := store.DecideAssistantApproval(ctx, "app-keep", 7, true, "", nil, t0.Add(time.Minute))
	if err != nil {
		t.Fatalf("approve keep: %v", err)
	}
	if kept.Status != model.AssistantApprovalStatusApproved || kept.ArgumentsEnc != "cipher-orig" || kept.Reason != "model reason" {
		t.Fatalf("approve without secrets mutated record: %+v", kept)
	}
	if kept.DecidedBy != model.AssistantDecidedByAdminPrefix+"7" || kept.DecidedAt == nil || !kept.DecidedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("approve decider fields wrong: %+v", kept)
	}

	// 拒绝：清密文并写入原因，忽略传入的密文。
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-deny", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		ArgumentsEnc: "cipher-orig",
	})
	denied, err := store.DecideAssistantApproval(ctx, "app-deny", 7, false, "too risky", []byte("must-ignore"), t0)
	if err != nil {
		t.Fatalf("deny: %v", err)
	}
	if denied.Status != model.AssistantApprovalStatusDenied || denied.ArgumentsEnc != "" || denied.Reason != "too risky" {
		t.Fatalf("deny result wrong: %+v", denied)
	}

	// 批准且合并了管理员秘密：替换密文并写原因；原因超长按 512 字符截断。
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-merge", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		ArgumentsEnc: "cipher-orig",
	})
	longReason := make([]rune, 600)
	for i := range longReason {
		longReason[i] = '理'
	}
	merged, err := store.DecideAssistantApproval(ctx, "app-merge", 7, true, string(longReason), []byte("cipher-merged"), t0)
	if err != nil {
		t.Fatalf("approve merge: %v", err)
	}
	if merged.ArgumentsEnc != "cipher-merged" {
		t.Fatalf("arguments_enc = %q, want cipher-merged", merged.ArgumentsEnc)
	}
	if got := len([]rune(merged.Reason)); got != 512 {
		t.Fatalf("reason runes = %d, want 512", got)
	}
}

func TestAssistantStoreClaimFinishApproval(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	t0 := assistantStoreT0

	// 未批准的审批不可认领。
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-pending", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
	})
	if _, err := store.ClaimAssistantApproval(ctx, "app-pending", "run-1", t0); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("claim pending approval error = %v, want ErrAssistantConflict", err)
	}

	// 批准后认领恰一次；密文保留到完成时清除。
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-claim", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
	})
	if _, err := store.DecideAssistantApproval(ctx, "app-claim", 7, true, "", []byte("cipher-secret"), t0); err != nil {
		t.Fatalf("approve for claim: %v", err)
	}
	claimed, err := store.ClaimAssistantApproval(ctx, "app-claim", "run-1", t0.Add(time.Minute))
	if err != nil {
		t.Fatalf("claim approved approval: %v", err)
	}
	if claimed.Status != model.AssistantApprovalStatusExecuting || claimed.ArgumentsEnc != "cipher-secret" {
		t.Fatalf("claimed approval wrong: %+v", claimed)
	}
	if _, err := store.ClaimAssistantApproval(ctx, "app-claim", "run-1", t0.Add(2*time.Minute)); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("second claim error = %v, want ErrAssistantConflict", err)
	}
	if _, err := store.ClaimAssistantApproval(ctx, "missing", "run-1", t0); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("claim missing approval error = %v, want ErrAssistantNotFound", err)
	}

	// runID 不匹配不可认领。
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-run", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
	})
	if _, err := store.DecideAssistantApproval(ctx, "app-run", 7, true, "", []byte("cipher-run"), t0); err != nil {
		t.Fatalf("approve for run check: %v", err)
	}
	if _, err := store.ClaimAssistantApproval(ctx, "app-run", "run-other", t0); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("claim wrong run error = %v, want ErrAssistantConflict", err)
	}
	if row := assistantStoreApprovalRow(t, store, 7, "app-run"); row.Status != model.AssistantApprovalStatusApproved || row.ArgumentsEnc != "cipher-run" {
		t.Fatalf("wrong-run claim mutated row: %+v", row)
	}

	// 过期未认领的 approved 转 aborted 并清密文。
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-late", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		ExpiresAt: t0.Add(time.Minute),
	})
	if _, err := store.DecideAssistantApproval(ctx, "app-late", 7, true, "", []byte("cipher-late"), t0); err != nil {
		t.Fatalf("approve late: %v", err)
	}
	if _, err := store.ClaimAssistantApproval(ctx, "app-late", "run-1", t0.Add(2*time.Minute)); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("claim expired approved error = %v, want ErrAssistantConflict", err)
	}
	late := assistantStoreApprovalRow(t, store, 7, "app-late")
	if late.Status != model.AssistantApprovalStatusAborted || late.ArgumentsEnc != "" {
		t.Fatalf("expired approved not aborted/cleared: %+v", late)
	}

	// 执行完成：记录结果并清密文；重复完成冲突。
	if err := store.FinishAssistantApproval(ctx, "app-claim", true, 204, t0.Add(3*time.Minute)); err != nil {
		t.Fatalf("finish approval: %v", err)
	}
	done := assistantStoreApprovalRow(t, store, 7, "app-claim")
	if done.Status != model.AssistantApprovalStatusExecuted || done.HTTPStatus != 204 || done.ArgumentsEnc != "" {
		t.Fatalf("finished approval wrong: %+v", done)
	}
	if done.ExecutedAt == nil || !done.ExecutedAt.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("executed_at = %v, want %v", done.ExecutedAt, t0.Add(3*time.Minute))
	}
	if err := store.FinishAssistantApproval(ctx, "app-claim", true, 204, t0.Add(4*time.Minute)); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("finish twice error = %v, want ErrAssistantConflict", err)
	}
	if err := store.FinishAssistantApproval(ctx, "missing", true, 200, t0); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("finish missing error = %v, want ErrAssistantNotFound", err)
	}
	// 执行失败记录 failed。
	if _, err := store.ClaimAssistantApproval(ctx, "app-run", "run-1", t0.Add(time.Minute)); err != nil {
		t.Fatalf("claim app-run: %v", err)
	}
	if err := store.FinishAssistantApproval(ctx, "app-run", false, 500, t0.Add(2*time.Minute)); err != nil {
		t.Fatalf("finish failed approval: %v", err)
	}
	failed := assistantStoreApprovalRow(t, store, 7, "app-run")
	if failed.Status != model.AssistantApprovalStatusFailed || failed.HTTPStatus != 500 || failed.ArgumentsEnc != "" {
		t.Fatalf("failed approval wrong: %+v", failed)
	}
}

func TestAssistantStoreCancelRunApprovals(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	t0 := assistantStoreT0

	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-c-pending", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
	})
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-c-approved", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
	})
	if _, err := store.DecideAssistantApproval(ctx, "app-c-approved", 7, true, "", []byte("cipher-approved"), t0); err != nil {
		t.Fatalf("approve for cancel: %v", err)
	}
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-c-executing", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
	})
	if _, err := store.DecideAssistantApproval(ctx, "app-c-executing", 7, true, "", []byte("cipher-exec"), t0); err != nil {
		t.Fatalf("approve for executing: %v", err)
	}
	if _, err := store.ClaimAssistantApproval(ctx, "app-c-executing", "run-1", t0); err != nil {
		t.Fatalf("claim for executing: %v", err)
	}
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-other-run", AdminUserID: 7, SessionID: "sess-2", RunID: "run-2",
	})

	if err := store.CancelRunApprovals(ctx, "run-1", t0.Add(time.Minute)); err != nil {
		t.Fatalf("cancel run approvals: %v", err)
	}
	pending := assistantStoreApprovalRow(t, store, 7, "app-c-pending")
	if pending.Status != model.AssistantApprovalStatusCancelled || pending.ArgumentsEnc != "" || pending.DecidedBy != model.AssistantDecidedBySystem || pending.DecidedAt == nil {
		t.Fatalf("pending approval not cancelled: %+v", pending)
	}
	approved := assistantStoreApprovalRow(t, store, 7, "app-c-approved")
	if approved.Status != model.AssistantApprovalStatusAborted || approved.ArgumentsEnc != "" {
		t.Fatalf("approved approval not aborted/cleared: %+v", approved)
	}
	executing := assistantStoreApprovalRow(t, store, 7, "app-c-executing")
	if executing.Status != model.AssistantApprovalStatusExecuting || executing.ArgumentsEnc != "cipher-exec" {
		t.Fatalf("executing approval should be untouched: %+v", executing)
	}
	other := assistantStoreApprovalRow(t, store, 7, "app-other-run")
	if other.Status != model.AssistantApprovalStatusPending || other.ArgumentsEnc != "cipher-default" {
		t.Fatalf("other run approval mutated: %+v", other)
	}
	if err := store.CancelRunApprovals(ctx, "run-none", t0); err != nil {
		t.Fatalf("cancel no approvals: %v", err)
	}
}

func TestAssistantStoreExpireApprovals(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	t0 := assistantStoreT0

	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-e-pending", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		ExpiresAt: t0,
	})
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-e-pending-future", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		ExpiresAt: t0.Add(10 * time.Minute),
	})
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-e-approved", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		ExpiresAt: t0.Add(10 * time.Minute),
	})
	if _, err := store.DecideAssistantApproval(ctx, "app-e-approved", 7, true, "", []byte("cipher-e"), t0); err != nil {
		t.Fatalf("approve expiring: %v", err)
	}
	assistantStoreApproval(t, store, &model.AssistantApproval{
		ID: "app-e-approved-expired", AdminUserID: 7, SessionID: "sess-1", RunID: "run-1",
		ExpiresAt: t0.Add(2 * time.Minute),
	})
	if _, err := store.DecideAssistantApproval(ctx, "app-e-approved-expired", 7, true, "", []byte("cipher-exp"), t0.Add(time.Minute)); err != nil {
		t.Fatalf("approve expiring 2: %v", err)
	}

	if err := store.ExpireAssistantApprovals(ctx, t0.Add(3*time.Minute)); err != nil {
		t.Fatalf("expire approvals: %v", err)
	}
	pending := assistantStoreApprovalRow(t, store, 7, "app-e-pending")
	if pending.Status != model.AssistantApprovalStatusExpired || pending.ArgumentsEnc != "" || pending.DecidedBy != model.AssistantDecidedBySystem {
		t.Fatalf("expired pending wrong: %+v", pending)
	}
	pendingFuture := assistantStoreApprovalRow(t, store, 7, "app-e-pending-future")
	if pendingFuture.Status != model.AssistantApprovalStatusPending || pendingFuture.ArgumentsEnc != "cipher-default" {
		t.Fatalf("future pending mutated: %+v", pendingFuture)
	}
	approved := assistantStoreApprovalRow(t, store, 7, "app-e-approved")
	if approved.Status != model.AssistantApprovalStatusApproved || approved.ArgumentsEnc != "cipher-e" {
		t.Fatalf("unexpired approved mutated: %+v", approved)
	}
	approvedExpired := assistantStoreApprovalRow(t, store, 7, "app-e-approved-expired")
	if approvedExpired.Status != model.AssistantApprovalStatusAborted || approvedExpired.ArgumentsEnc != "" {
		t.Fatalf("expired approved not aborted/cleared: %+v", approvedExpired)
	}
}

func TestAssistantStoreCleanupDeadRunsAndApprovals(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	now := time.Now().UTC()

	assistantStoreNewSession(t, store, 7, "sess-live")
	assistantStoreClaim(t, store, 7, "sess-live", "run-live", now)
	assistantStoreNewSession(t, store, 7, "sess-dead")
	assistantStoreClaim(t, store, 7, "sess-dead", "run-dead", now)
	if err := store.FinishAssistantRun(ctx, "run-dead", model.AssistantRunStatusCompleted, "", ""); err != nil {
		t.Fatalf("finish dead run: %v", err)
	}

	mk := func(id, runID, status string, expires time.Time) {
		assistantStoreApproval(t, store, &model.AssistantApproval{
			ID: id, AdminUserID: 7, SessionID: "sess-live", RunID: runID,
			Status: status, ArgumentsEnc: "cipher-" + id, ExpiresAt: expires, CreatedAt: now,
		})
	}
	mk("app-live-pending", "run-live", model.AssistantApprovalStatusPending, now.Add(10*time.Minute))
	mk("app-live-expired", "run-live", model.AssistantApprovalStatusPending, now.Add(-time.Second))
	mk("app-dead-pending", "run-dead", model.AssistantApprovalStatusPending, now.Add(10*time.Minute))
	mk("app-dead-approved", "run-dead", model.AssistantApprovalStatusApproved, now.Add(10*time.Minute))
	mk("app-dead-executing", "run-dead", model.AssistantApprovalStatusExecuting, now.Add(10*time.Minute))
	mk("app-live-approved", "run-live", model.AssistantApprovalStatusApproved, now.Add(10*time.Minute))

	if err := store.CleanupAssistant(ctx, now); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	check := func(id string, wantStatus string, wantEnc string) *model.AssistantApproval {
		row := assistantStoreApprovalRow(t, store, 7, id)
		if row.Status != wantStatus || row.ArgumentsEnc != wantEnc {
			t.Errorf("approval %s = (status=%q, enc=%q), want (%q, %q)", id, row.Status, row.ArgumentsEnc, wantStatus, wantEnc)
		}
		return row
	}
	check("app-live-pending", model.AssistantApprovalStatusPending, "cipher-app-live-pending")
	check("app-live-expired", model.AssistantApprovalStatusExpired, "")
	check("app-dead-pending", model.AssistantApprovalStatusCancelled, "")
	check("app-dead-approved", model.AssistantApprovalStatusAborted, "")
	executing := check("app-dead-executing", model.AssistantApprovalStatusFailed, "")
	if executing.ExecutedAt == nil {
		t.Errorf("executing approval failed by cleanup missing executed_at: %+v", executing)
	}
	check("app-live-approved", model.AssistantApprovalStatusApproved, "cipher-app-live-approved")

	// 活跃运行不受清理影响。
	run, err := store.GetActiveAssistantRun(ctx, 7, "sess-live")
	if err != nil || run.ID != "run-live" {
		t.Fatalf("live run affected by cleanup: run=%+v err=%v", run, err)
	}
}

func TestAssistantStoreCleanupSoftDeletedSessions(t *testing.T) {
	t.Parallel()

	store, dsn := newTestStoreAt(t)
	ctx := testCtx()
	now := time.Now().UTC()

	assistantStoreNewSession(t, store, 7, "sess-keep")
	// 旧软删会话：带运行、运行事件、会话事件与审批。
	assistantStoreNewSession(t, store, 7, "sess-old")
	assistantStoreClaim(t, store, 7, "sess-old", "run-old", now)
	if err := store.AppendAssistantRunEvent(ctx, "run-old", 1, []byte(`{"e":"old"}`)); err != nil {
		t.Fatalf("append old run event: %v", err)
	}
	if err := store.AppendAssistantSessionEvent(ctx, "sess-old", []byte(`{"e":"old"}`)); err != nil {
		t.Fatalf("append old session event: %v", err)
	}
	assistantStoreApprovalWithStatus(t, store, "app-old", 7, "sess-old", "run-old", model.AssistantApprovalStatusExpired, "")
	if err := store.FinishAssistantRun(ctx, "run-old", model.AssistantRunStatusCompleted, "", ""); err != nil {
		t.Fatalf("finish old run: %v", err)
	}
	if err := store.DeleteAssistantSession(ctx, 7, "sess-old"); err != nil {
		t.Fatalf("delete old session: %v", err)
	}
	// 新软删会话：保留窗口内。
	assistantStoreNewSession(t, store, 7, "sess-recent")
	if err := store.DeleteAssistantSession(ctx, 7, "sess-recent"); err != nil {
		t.Fatalf("delete recent session: %v", err)
	}

	db := openReadDB(t, dsn)
	oldDeleted := now.Add(-31 * 24 * time.Hour)
	if err := db.Model(&model.AssistantSession{}).Unscoped().Where("id = ?", "sess-old").
		Update("deleted_at", oldDeleted).Error; err != nil {
		t.Fatalf("age session soft delete: %v", err)
	}

	if err := store.CleanupAssistant(ctx, now); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	// 旧软删会话及其级联数据被物理删除。
	if n := countRows(t, db.Unscoped(), &model.AssistantSession{}, "id = ?", "sess-old"); n != 0 {
		t.Errorf("old soft-deleted session rows = %d, want 0", n)
	}
	if n := countRows(t, db, &model.AssistantRun{}, "session_id = ?", "sess-old"); n != 0 {
		t.Errorf("old session run rows = %d, want 0", n)
	}
	if n := countRows(t, db, &model.AssistantRunEvent{}, "run_id = ?", "run-old"); n != 0 {
		t.Errorf("old run event rows = %d, want 0", n)
	}
	if n := countRows(t, db, &model.AssistantSessionEvent{}, "session_id = ?", "sess-old"); n != 0 {
		t.Errorf("old session event rows = %d, want 0", n)
	}
	if n := countRows(t, db, &model.AssistantApproval{}, "session_id = ?", "sess-old"); n != 0 {
		t.Errorf("old approval rows = %d, want 0", n)
	}
	// 保留窗口内的软删会话与活跃会话仍在。
	if n := countRows(t, db.Unscoped(), &model.AssistantSession{}, "id = ?", "sess-recent"); n != 1 {
		t.Errorf("recent soft-deleted session rows = %d, want 1", n)
	}
	if n := countRows(t, db, &model.AssistantSession{}, "id = ?", "sess-keep"); n != 1 {
		t.Errorf("live session rows = %d, want 1", n)
	}
}

func TestAssistantStoreCleanupRetention(t *testing.T) {
	t.Parallel()

	store, dsn := newTestStoreAt(t)
	ctx := testCtx()
	now := time.Now().UTC()
	t0 := now.Add(-100 * 24 * time.Hour)

	// 审批保留期：终态超过 90 天删除；以终态时间（executed_at/decided_at/created_at）为准。
	oldTime := now.Add(-100 * 24 * time.Hour)
	recentTime := now.Add(-24 * time.Hour)
	oldApproval := &model.AssistantApproval{
		ID: "app-old-terminal", AdminUserID: 7, SessionID: "sess-x", RunID: "run-x",
		Status: model.AssistantApprovalStatusExecuted, CreatedAt: oldTime,
		DecidedAt: &oldTime, ExecutedAt: &oldTime,
		ExpiresAt: oldTime.Add(time.Minute),
	}
	if err := store.CreateAssistantApproval(ctx, oldApproval); err != nil {
		t.Fatalf("create old terminal approval: %v", err)
	}
	recentExecuted := &model.AssistantApproval{
		ID: "app-old-created-recent-run", AdminUserID: 7, SessionID: "sess-x", RunID: "run-x",
		Status: model.AssistantApprovalStatusExecuted, CreatedAt: t0,
		DecidedAt: &oldTime, ExecutedAt: &recentTime,
		ExpiresAt: oldTime.Add(time.Hour),
	}
	if err := store.CreateAssistantApproval(ctx, recentExecuted); err != nil {
		t.Fatalf("create recent executed approval: %v", err)
	}
	freshDenied := &model.AssistantApproval{
		ID: "app-fresh-terminal", AdminUserID: 7, SessionID: "sess-x", RunID: "run-x",
		Status: model.AssistantApprovalStatusDenied, CreatedAt: recentTime,
		DecidedAt: &recentTime, ExpiresAt: recentTime.Add(time.Hour),
	}
	if err := store.CreateAssistantApproval(ctx, freshDenied); err != nil {
		t.Fatalf("create fresh terminal approval: %v", err)
	}
	// 待决策审批挂在真实活跃运行上（否则清理循环会按「运行已死」取消它）。
	assistantStoreNewSession(t, store, 7, "sess-x-run")
	assistantStoreClaim(t, store, 7, "sess-x-run", "run-x-live", now)
	pending := &model.AssistantApproval{
		ID: "app-old-pending", AdminUserID: 7, SessionID: "sess-x-run", RunID: "run-x-live",
		Status: model.AssistantApprovalStatusPending, CreatedAt: t0, ExpiresAt: now.Add(10 * time.Minute),
		ArgumentsEnc: "cipher-old-pending",
	}
	if err := store.CreateAssistantApproval(ctx, pending); err != nil {
		t.Fatalf("create old pending approval: %v", err)
	}

	// 运行事件宽限期：终态运行的旧事件删除，近期终态与活跃运行保留。
	assistantStoreNewSession(t, store, 7, "sess-ret")
	assistantStoreClaim(t, store, 7, "sess-ret", "run-old-ev", now)
	if err := store.AppendAssistantRunEvent(ctx, "run-old-ev", 1, []byte(`{"e":"old"}`)); err != nil {
		t.Fatalf("append old run event: %v", err)
	}
	if err := store.FinishAssistantRun(ctx, "run-old-ev", model.AssistantRunStatusCompleted, "", ""); err != nil {
		t.Fatalf("finish old-ev run: %v", err)
	}
	assistantStoreClaim(t, store, 7, "sess-ret", "run-recent-ev", now)
	if err := store.AppendAssistantRunEvent(ctx, "run-recent-ev", 1, []byte(`{"e":"recent"}`)); err != nil {
		t.Fatalf("append recent run event: %v", err)
	}
	if err := store.FinishAssistantRun(ctx, "run-recent-ev", model.AssistantRunStatusCompleted, "", ""); err != nil {
		t.Fatalf("finish recent-ev run: %v", err)
	}
	assistantStoreClaim(t, store, 7, "sess-ret", "run-active-ev", now)
	if err := store.AppendAssistantRunEvent(ctx, "run-active-ev", 1, []byte(`{"e":"active"}`)); err != nil {
		t.Fatalf("append active run event: %v", err)
	}

	db := openReadDB(t, dsn)
	oldEnded := now.Add(-2 * model.AssistantRunEventGrace)
	if err := db.Model(&model.AssistantRun{}).Where("id = ?", "run-old-ev").Update("ended_at", oldEnded).Error; err != nil {
		t.Fatalf("age run ended_at: %v", err)
	}

	if err := store.CleanupAssistant(ctx, now); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	if n := countRows(t, db, &model.AssistantApproval{}, "id = ?", "app-old-terminal"); n != 0 {
		t.Errorf("old terminal approval rows = %d, want 0", n)
	}
	if n := countRows(t, db, &model.AssistantApproval{}, "id = ?", "app-old-created-recent-run"); n != 1 {
		t.Errorf("recently executed approval rows = %d, want 1", n)
	}
	if n := countRows(t, db, &model.AssistantApproval{}, "id = ?", "app-fresh-terminal"); n != 1 {
		t.Errorf("fresh terminal approval rows = %d, want 1", n)
	}
	keptPending := assistantStoreApprovalRow(t, store, 7, "app-old-pending")
	if keptPending.Status != model.AssistantApprovalStatusPending || keptPending.ArgumentsEnc != "cipher-old-pending" {
		t.Errorf("pending approval should be kept: %+v", keptPending)
	}

	if n := countRows(t, db, &model.AssistantRunEvent{}, "run_id = ?", "run-old-ev"); n != 0 {
		t.Errorf("old run event rows = %d, want 0", n)
	}
	if n := countRows(t, db, &model.AssistantRunEvent{}, "run_id = ?", "run-recent-ev"); n != 1 {
		t.Errorf("recent run event rows = %d, want 1", n)
	}
	if n := countRows(t, db, &model.AssistantRunEvent{}, "run_id = ?", "run-active-ev"); n != 1 {
		t.Errorf("active run event rows = %d, want 1", n)
	}
}

func TestAssistantStoreCountPendingApprovalsBySession(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	assistantStoreNewSession(t, store, 7, "sess-count-1")
	assistantStoreNewSession(t, store, 7, "sess-count-2")
	assistantStoreNewSession(t, store, 8, "sess-count-other")

	assistantStoreApproval(t, store, &model.AssistantApproval{ID: "app-count-1", AdminUserID: 7, SessionID: "sess-count-1", RunID: "run-1"})
	assistantStoreApproval(t, store, &model.AssistantApproval{ID: "app-count-2", AdminUserID: 7, SessionID: "sess-count-1", RunID: "run-1"})
	assistantStoreApprovalWithStatus(t, store, "app-count-approved", 7, "sess-count-1", "run-1", model.AssistantApprovalStatusApproved, "cipher")
	assistantStoreApproval(t, store, &model.AssistantApproval{ID: "app-count-3", AdminUserID: 7, SessionID: "sess-count-2", RunID: "run-1"})
	assistantStoreApproval(t, store, &model.AssistantApproval{ID: "app-count-4", AdminUserID: 8, SessionID: "sess-count-other", RunID: "run-1"})

	got, err := store.CountPendingAssistantApprovalsBySession(ctx, 7, []string{"sess-count-1", "sess-count-2", "sess-count-other"})
	if err != nil {
		t.Fatalf("CountPendingAssistantApprovalsBySession: %v", err)
	}
	if len(got) != 2 || got["sess-count-1"] != 2 || got["sess-count-2"] != 1 {
		t.Fatalf("pending counts = %#v, want sess-count-1:2 sess-count-2:1", got)
	}
	empty, err := store.CountPendingAssistantApprovalsBySession(ctx, 7, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty session ids = %v, %v; want empty map, nil", empty, err)
	}
	other, err := store.CountPendingAssistantApprovalsBySession(ctx, 9, []string{"sess-count-1"})
	if err != nil || len(other) != 0 {
		t.Fatalf("other admin counts = %v, %v; want empty map, nil", other, err)
	}
}

func TestAssistantStoreListRecentSessionEventsBySession(t *testing.T) {

	store := newTestStore(t)
	ctx := testCtx()
	s1 := assistantStoreNewSession(t, store, 7, "sess-batch-1")
	s2 := assistantStoreNewSession(t, store, 7, "sess-batch-2")
	other := assistantStoreNewSession(t, store, 8, "sess-batch-other")
	deleted := assistantStoreNewSession(t, store, 7, "sess-batch-deleted")
	appendEvent := func(sessionID, payload string) {
		t.Helper()
		if err := store.AppendAssistantSessionEvent(ctx, sessionID, []byte(payload)); err != nil {
			t.Fatalf("append event %s/%s: %v", sessionID, payload, err)
		}
	}
	appendEvent(s1.ID, `{"v":"s1-1"}`)
	appendEvent(s1.ID, `{"v":"s1-2"}`)
	appendEvent(s1.ID, `{"v":"s1-3"}`)
	appendEvent(s2.ID, `{"v":"s2-1"}`)
	appendEvent(s2.ID, `{"v":"s2-2"}`)
	appendEvent(other.ID, `{"v":"other-1"}`)
	appendEvent(deleted.ID, `{"v":"deleted-1"}`)
	if err := store.DeleteAssistantSession(ctx, 7, deleted.ID); err != nil {
		t.Fatalf("delete session: %v", err)
	}

	var queryCount int32
	const callbackName = "test:count-batch-session-events"
	queryCallbacks := store.UnscopedDB().Callback().Row()
	if err := queryCallbacks.Before("gorm:row").Register(callbackName, func(*gorm.DB) {
		atomic.AddInt32(&queryCount, 1)
	}); err != nil {
		t.Fatalf("register row query counter: %v", err)
	}
	t.Cleanup(func() {
		_ = store.UnscopedDB().Callback().Row().Before("gorm:row").Remove(callbackName)
	})

	got, err := store.ListRecentAssistantSessionEventsBySession(
		ctx, 7, []string{s1.ID, s2.ID, other.ID, deleted.ID, s1.ID, ""}, 2,
	)
	if err != nil {
		t.Fatalf("ListRecentAssistantSessionEventsBySession: %v", err)
	}
	if gotCount := atomic.LoadInt32(&queryCount); gotCount != 1 {
		t.Fatalf("batch preview query count = %d, want 1", gotCount)
	}
	if len(got) != 2 {
		t.Fatalf("batch sessions = %#v, want only owned active sessions", got)
	}
	if len(got[s1.ID]) != 2 || got[s1.ID][0].Event != `{"v":"s1-2"}` || got[s1.ID][1].Event != `{"v":"s1-3"}` {
		t.Fatalf("s1 recent events = %#v", got[s1.ID])
	}
	if len(got[s2.ID]) != 2 || got[s2.ID][0].Event != `{"v":"s2-1"}` || got[s2.ID][1].Event != `{"v":"s2-2"}` {
		t.Fatalf("s2 recent events = %#v", got[s2.ID])
	}
	if _, ok := got[other.ID]; ok {
		t.Fatalf("other admin session leaked: %#v", got[other.ID])
	}
	if _, ok := got[deleted.ID]; ok {
		t.Fatalf("soft-deleted session leaked: %#v", got[deleted.ID])
	}

	isolated, err := store.ListRecentAssistantSessionEventsBySession(ctx, 8, []string{s1.ID}, 2)
	if err != nil {
		t.Fatalf("other admin batch: %v", err)
	}
	if len(isolated) != 0 {
		t.Fatalf("other admin batch = %#v, want empty", isolated)
	}
	empty, err := store.ListRecentAssistantSessionEventsBySession(ctx, 7, nil, 2)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty batch = %#v, %v; want empty map, nil", empty, err)
	}
}

// TestAssistantListSessionRunsOrderAndOwner 校验会话运行列表按 started_at、id 正序返回，
// 无运行返回非 nil 空切片，非本人与不存在会话均返回 ErrAssistantNotFound。
func TestAssistantListSessionRunsOrderAndOwner(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	t0 := assistantStoreT0

	assistantStoreNewSession(t, store, 7, "sess-runs")
	assistantStoreClaim(t, store, 7, "sess-runs", "run-a", t0)
	if err := store.FinishAssistantRun(ctx, "run-a", model.AssistantRunStatusCompleted, "", ""); err != nil {
		t.Fatalf("finish run-a: %v", err)
	}
	assistantStoreClaim(t, store, 7, "sess-runs", "run-b", t0.Add(time.Minute))

	runs, err := store.ListAssistantSessionRuns(ctx, 7, "sess-runs")
	if err != nil {
		t.Fatalf("list session runs: %v", err)
	}
	if len(runs) != 2 || runs[0].ID != "run-a" || runs[1].ID != "run-b" {
		t.Fatalf("unexpected session runs: %+v", runs)
	}

	assistantStoreNewSession(t, store, 7, "sess-empty")
	empty, err := store.ListAssistantSessionRuns(ctx, 7, "sess-empty")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty session runs = (%#v, %v), want empty non-nil", empty, err)
	}

	if _, err := store.ListAssistantSessionRuns(ctx, 8, "sess-runs"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin list session runs error = %v, want ErrAssistantNotFound", err)
	}
	if _, err := store.ListAssistantSessionRuns(ctx, 7, "sess-missing"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("missing session runs error = %v, want ErrAssistantNotFound", err)
	}
}
