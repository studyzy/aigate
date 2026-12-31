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

// 黑盒单测：按用户维度的 Memory 映射表（memory_user_mappings）与开通租约方法。

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

// TestMemoryUserMappingTableName 钉住表名，避免与 sql/init.sql 漂移。
func TestMemoryUserMappingTableName(t *testing.T) {
	t.Parallel()
	if got := (model.MemoryUserMapping{}).TableName(); got != "memory_user_mappings" {
		t.Fatalf("TableName() = %q, want %q", got, "memory_user_mappings")
	}
}

// TestMemoryUserMappingLeaseMutualExclusion 同一 userID 并发 16 个 goroutine 抢租约，恰好 1 个成功；
// 租约未过期时其它 token 再抢返回 false。
func TestMemoryUserMappingLeaseMutualExclusion(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	u := mustCreateUser(t, store, "lease-owner")
	now := time.Now().UTC().Truncate(time.Millisecond)

	const workers = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	var wins atomic.Int32
	winToken := make([]string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			tok := fmt.Sprintf("tok-%d", i)
			ok, err := store.AcquireMemoryUserMappingLease(ctx, u.ID, tok, now.Add(time.Minute), nil)
			if err != nil {
				t.Errorf("AcquireMemoryUserMappingLease(%s): %v", tok, err)
				return
			}
			if ok {
				wins.Add(1)
				winToken[i] = tok
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if got := wins.Load(); got != 1 {
		t.Fatalf("并发抢租约成功数 = %d, want 1", got)
	}

	got, err := store.GetMemoryUserMappingByUserID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetMemoryUserMappingByUserID: %v", err)
	}
	if got.Status != model.MemoryUserMappingPending {
		t.Fatalf("初始状态 = %q, want pending", got.Status)
	}
	if got.MemoryUserID != "" {
		t.Fatalf("初始 memory_user_id = %q, want 空串", got.MemoryUserID)
	}
	if got.LeaseUntil == nil {
		t.Fatal("初始 lease_until 不应为 NULL")
	}

	// 未过期租约下，其它 token 抢租约必须失败。
	if ok, err := store.AcquireMemoryUserMappingLease(ctx, u.ID, "intruder-token", now.Add(2*time.Minute), nil); err != nil || ok {
		t.Fatalf("未过期租约被其它 token 抢到: ok=%v err=%v", ok, err)
	}
	got, err = store.GetMemoryUserMappingByUserID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetMemoryUserMappingByUserID: %v", err)
	}
	isWinner := false
	for i := 0; i < workers; i++ {
		if got.LeaseToken == winToken[i] && winToken[i] != "" {
			isWinner = true
		}
	}
	if !isWinner || got.LeaseToken == "intruder-token" {
		t.Fatalf("落库 lease_token = %q 不属于获胜者集合", got.LeaseToken)
	}
}

// TestMemoryUserMappingFencingAndPendingEmptyIDs 验证 memory_user_id 空串不加唯一索引，
// 以及旧 token 持有者在租约被抢走后无法覆盖新持有者的数据。
func TestMemoryUserMappingFencingAndPendingEmptyIDs(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	now := time.Now().UTC().Truncate(time.Millisecond)

	// 20 个不同 userID 的 pending 空 memory_user_id 行不得互相冲突。
	for i := 0; i < 20; i++ {
		ok, err := store.AcquireMemoryUserMappingLease(ctx, uint(1000+i), fmt.Sprintf("init-%d", i), now.Add(time.Minute), nil)
		if err != nil || !ok {
			t.Fatalf("第 %d 个空 memory_user_id 占位插入失败: ok=%v err=%v", i, ok, err)
		}
	}

	// fencing：租约到期后新 token 抢走租约，旧 token 的条件更新失效。
	u := mustCreateUser(t, store, "fencing-owner")
	if ok, err := store.AcquireMemoryUserMappingLease(ctx, u.ID, "old-token", now.Add(time.Minute), nil); err != nil || !ok {
		t.Fatalf("首次抢租约失败: ok=%v err=%v", ok, err)
	}
	// 把旧租约到期时间拨到过去（同时验证 map 更新写入指针时间）。
	past := now.Add(-time.Second)
	if ok, err := store.UpdateMemoryUserMappingByLease(ctx, u.ID, "old-token", map[string]any{
		"lease_until":    &past,
		"memory_user_id": "core-user-stale",
	}); err != nil || !ok {
		t.Fatalf("UpdateMemoryUserMappingByLease 释放/更新失败: ok=%v err=%v", ok, err)
	}
	// 到期前其它 token 抢不到，到期后可以抢走。
	if ok, err := store.AcquireMemoryUserMappingLease(ctx, u.ID, "new-token", now.Add(2*time.Minute), nil); err != nil || !ok {
		t.Fatalf("过期租约未被新 token 抢到: ok=%v err=%v", ok, err)
	}
	if ok, err := store.UpdateMemoryUserMappingByLease(ctx, u.ID, "old-token", map[string]any{
		"team_id": "stale-team",
	}); err != nil || ok {
		t.Fatalf("旧 token 更新应返回 false: ok=%v err=%v", ok, err)
	}
	got, err := store.GetMemoryUserMappingByUserID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetMemoryUserMappingByUserID: %v", err)
	}
	if got.LeaseToken != "new-token" || got.TeamID == "stale-team" {
		t.Fatalf("旧 token 覆盖了新持有者数据: lease_token=%q team_id=%q", got.LeaseToken, got.TeamID)
	}

	// 新 token 写入空值/NULL：把 lease_until 清空（释放租约）后可再次抢到。
	if ok, err := store.UpdateMemoryUserMappingByLease(ctx, u.ID, "new-token", map[string]any{
		"lease_until":   (*time.Time)(nil),
		"next_retry_at": nil,
	}); err != nil || !ok {
		t.Fatalf("清空 lease_until/next_retry_at 失败: ok=%v err=%v", ok, err)
	}
	got, err = store.GetMemoryUserMappingByUserID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetMemoryUserMappingByUserID: %v", err)
	}
	if got.LeaseUntil != nil || got.NextRetryAt != nil {
		t.Fatalf("释放后 lease_until=%v next_retry_at=%v, want 均为 nil", got.LeaseUntil, got.NextRetryAt)
	}
}

// TestMemoryUserMappingNextRetryGate 验证 next_retry_at 未到期时拒绝重试，到期后放行。
func TestMemoryUserMappingNextRetryGate(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	now := time.Now().UTC().Truncate(time.Millisecond)
	u := mustCreateUser(t, store, "retry-owner")

	if ok, err := store.AcquireMemoryUserMappingLease(ctx, u.ID, "tok-1", now.Add(time.Minute), nil); err != nil || !ok {
		t.Fatalf("首次抢租约失败: ok=%v err=%v", ok, err)
	}
	future := now.Add(30 * time.Minute)
	if ok, err := store.UpdateMemoryUserMappingByLease(ctx, u.ID, "tok-1", map[string]any{
		"lease_until":   (*time.Time)(nil),
		"next_retry_at": &future,
		"last_error":    "upstream timeout",
	}); err != nil || !ok {
		t.Fatalf("设置退避时间失败: ok=%v err=%v", ok, err)
	}
	if ok, err := store.AcquireMemoryUserMappingLease(ctx, u.ID, "tok-2", now.Add(2*time.Minute), nil); err != nil || ok {
		t.Fatalf("退避未到期不应抢到租约: ok=%v err=%v", ok, err)
	}

	past := now.Add(-time.Second)
	if ok, err := store.UpdateMemoryUserMappingByLease(ctx, u.ID, "tok-1", map[string]any{
		"next_retry_at": &past,
	}); err != nil || !ok {
		t.Fatalf("更新 next_retry_at 为过去时间失败: ok=%v err=%v", ok, err)
	}
	if ok, err := store.AcquireMemoryUserMappingLease(ctx, u.ID, "tok-2", now.Add(2*time.Minute), nil); err != nil || !ok {
		t.Fatalf("退避到期后应能重新抢到租约: ok=%v err=%v", ok, err)
	}
}

// TestListActiveMemoryUserMappingsFiltersOwner 验证属主状态、映射状态与 team/agent 非空过滤。
func TestListActiveMemoryUserMappingsFiltersOwner(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	now := time.Now().UTC().Truncate(time.Millisecond)

	activate := func(name string, fields map[string]any) *model.User {
		u := mustCreateUser(t, store, name)
		if ok, err := store.AcquireMemoryUserMappingLease(ctx, u.ID, "tok-"+name, now.Add(time.Minute), nil); err != nil || !ok {
			t.Fatalf("Acquire(%s): ok=%v err=%v", name, ok, err)
		}
		base := map[string]any{
			"status":         model.MemoryUserMappingActive,
			"memory_user_id": "core-" + name,
			"team_id":        "team-" + name,
			"agent_id":       "agt-" + name,
		}
		for k, v := range fields {
			base[k] = v
		}
		if ok, err := store.UpdateMemoryUserMappingByLease(ctx, u.ID, "tok-"+name, base); err != nil || !ok {
			t.Fatalf("activate(%s): ok=%v err=%v", name, ok, err)
		}
		return u
	}

	// 激活后再抢租约或更新都必须失败（status='active' 保护）。
	okUser := activate("valid-owner", nil)
	if ok, err := store.AcquireMemoryUserMappingLease(ctx, okUser.ID, "tok-after-active", now.Add(time.Minute), nil); err != nil || ok {
		t.Fatalf("active 行不应再被抢租约: ok=%v err=%v", ok, err)
	}
	if ok, err := store.UpdateMemoryUserMappingByLease(ctx, okUser.ID, "tok-after-active", map[string]any{"team_id": "hijack"}); err != nil || ok {
		t.Fatalf("active 行不应再被旧 token 更新: ok=%v err=%v", ok, err)
	}

	disabledUser := activate("disabled-owner", nil)
	if err := store.UnscopedDB().Model(&model.User{}).Where("id = ?", disabledUser.ID).Update("enabled", false).Error; err != nil {
		t.Fatalf("disable user: %v", err)
	}

	deletedUser := activate("deleted-owner", nil)
	if err := store.DeleteUser(ctx, deletedUser.ID); err != nil {
		t.Fatalf("soft delete user: %v", err)
	}

	activate("pending-owner", map[string]any{"status": model.MemoryUserMappingPending})
	activate("failed-owner", map[string]any{"status": model.MemoryUserMappingFailed})
	activate("empty-team-owner", map[string]any{"team_id": ""})
	activate("empty-agent-owner", map[string]any{"agent_id": ""})

	rows, err := store.ListActiveMemoryUserMappings(ctx)
	if err != nil {
		t.Fatalf("ListActiveMemoryUserMappings: %v", err)
	}
	if len(rows) != 1 || rows[0].UserID != okUser.ID {
		gotIDs := make([]uint, 0, len(rows))
		for _, r := range rows {
			gotIDs = append(gotIDs, r.UserID)
		}
		t.Fatalf("ListActiveMemoryUserMappings 返回 user_ids = %v, want [%d]", gotIDs, okUser.ID)
	}

	// 不存在的 user_id 查询返回 IsNotFound。
	if _, err := store.GetMemoryUserMappingByUserID(ctx, 999999); !model.IsNotFound(err) {
		t.Fatalf("不存在的 user_id 应返回 IsNotFound，实得 %v", err)
	}
}
