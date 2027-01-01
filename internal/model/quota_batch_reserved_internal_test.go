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

package model

import (
	"context"
	"testing"
	"time"
)

// TestSumActiveQuotaReservedBatch 验证批量活跃预占求和：去重、五元组隔离、
// 排除过期与非 active 预占、缺失桶补 0，以及空输入不执行 SQL。
func TestSumActiveQuotaReservedBatch(t *testing.T) {
	store, rec := newLockCapturingStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	k1 := QuotaBucketKey{Scope: QuotaScopeKey, ScopeID: 7, Unit: QuotaUnitToken, WindowStart: 1000, WindowEnd: 2000}
	k2 := QuotaBucketKey{Scope: QuotaScopeUser, ScopeID: 3, Unit: QuotaUnitCost, WindowStart: 1000, WindowEnd: 2000}
	k3 := QuotaBucketKey{Scope: QuotaScopeGroup, ScopeID: 9, Unit: QuotaUnitToken, WindowStart: 1000, WindowEnd: 2000}
	// k4 与 k1 仅 window_end 不同，用于验证五元组边界隔离。
	k4 := QuotaBucketKey{Scope: QuotaScopeKey, ScopeID: 7, Unit: QuotaUnitToken, WindowStart: 1000, WindowEnd: 3000}

	if err := store.EnsureQuotaBuckets(ctx, []QuotaBucketKey{k1, k2, k3, k4}); err != nil {
		t.Fatalf("EnsureQuotaBuckets: %v", err)
	}

	quotaItemForKey := func(k QuotaBucketKey, amount int64) QuotaReservationItem {
		return QuotaReservationItem{
			Scope:          k.Scope,
			ScopeID:        k.ScopeID,
			Unit:           k.Unit,
			WindowStart:    k.WindowStart,
			WindowEnd:      k.WindowEnd,
			ReservedAmount: amount,
		}
	}
	createRes := func(key QuotaBucketKey, amount int64, expiresAt time.Time, status string) uint {
		res := &QuotaReservation{Status: status, AdmittedAt: now, ExpiresAt: expiresAt}
		if err := store.CreateQuotaReservation(ctx, res, []QuotaReservationItem{quotaItemForKey(key, amount)}); err != nil {
			t.Fatalf("CreateQuotaReservation: %v", err)
		}
		return res.ID
	}

	// ① k1 有效预占 100；② k2 有效预占 50；
	// ③ k1 过期 active 预占 999；④ k1 released 预占 888；⑤ k4 有效预占 777。
	createRes(k1, 100, now.Add(time.Minute), QuotaReservationActive)
	createRes(k2, 50, now.Add(time.Minute), QuotaReservationActive)
	expiredID := createRes(k1, 999, now.Add(time.Minute), QuotaReservationActive)
	if err := store.db.Model(&QuotaReservation{}).Where("id = ?", expiredID).
		Update("expires_at", now.Add(-time.Second)).Error; err != nil {
		t.Fatalf("expire reservation: %v", err)
	}
	createRes(k1, 888, now.Add(time.Minute), QuotaReservationReleased)
	createRes(k4, 777, now.Add(time.Minute), QuotaReservationActive)

	rec.reset()
	got, err := store.SumActiveQuotaReservedBatch(ctx, []QuotaBucketKey{k2, k1, k3, k1}, now)
	if err != nil {
		t.Fatalf("SumActiveQuotaReservedBatch: %v", err)
	}
	if len(rec.all()) != 1 {
		t.Fatalf("batch SUM SQL count = %d, want 1 (sqls=%v)", len(rec.all()), rec.all())
	}
	if len(got) != 3 {
		t.Fatalf("map len = %d, want 3 (got=%v)", len(got), got)
	}
	want := map[QuotaBucketKey]int64{k1: 100, k2: 50, k3: 0}
	for k, w := range want {
		if v, ok := got[k]; !ok || v != w {
			t.Fatalf("got[%+v] = %d (present=%v), want %d", k, v, ok, w)
		}
	}
	// 与逐个调用 SumActiveQuotaReserved 保持一致。
	for k, v := range got {
		single, err := store.SumActiveQuotaReserved(ctx, k, now)
		if err != nil {
			t.Fatalf("SumActiveQuotaReserved(%+v): %v", k, err)
		}
		if single != v {
			t.Fatalf("bucket %+v: batch=%d, single=%d", k, v, single)
		}
	}

	rec.reset()
	empty, err := store.SumActiveQuotaReservedBatch(ctx, nil, now)
	if err != nil {
		t.Fatalf("SumActiveQuotaReservedBatch(nil): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty result = %#v, want non-nil empty map", empty)
	}
	if len(rec.all()) != 0 {
		t.Fatalf("empty keys emitted SQL: %v", rec.all())
	}
}
