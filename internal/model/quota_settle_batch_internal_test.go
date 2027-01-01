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
	"strings"
	"testing"
	"time"
)

// TestSettleQuotaReservationsBatch_GuardsAndGroups 验证批量结算的状态守卫（released/settled 不改主表与明细）
// 与按 actual_amount 值分组的 SQL 条数公式（3 + D）。
func TestSettleQuotaReservationsBatch_GuardsAndGroups(t *testing.T) {
	store, rec := newLockCapturingStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	t1 := QuotaBucketKey{Scope: QuotaScopeKey, ScopeID: 1, Unit: QuotaUnitToken, WindowStart: 1000, WindowEnd: 2000}
	t2 := QuotaBucketKey{Scope: QuotaScopeKey, ScopeID: 2, Unit: QuotaUnitToken, WindowStart: 1000, WindowEnd: 2000}
	t3 := QuotaBucketKey{Scope: QuotaScopeKey, ScopeID: 3, Unit: QuotaUnitToken, WindowStart: 1000, WindowEnd: 2000}
	c1 := QuotaBucketKey{Scope: QuotaScopeKey, ScopeID: 1, Unit: QuotaUnitCost, WindowStart: 1000, WindowEnd: 2000}
	if err := store.EnsureQuotaBuckets(ctx, []QuotaBucketKey{t1, t2, t3, c1}); err != nil {
		t.Fatalf("EnsureQuotaBuckets: %v", err)
	}

	toItem := func(k QuotaBucketKey, reserved int64) QuotaReservationItem {
		return QuotaReservationItem{
			Scope: k.Scope, ScopeID: k.ScopeID, Unit: k.Unit,
			WindowStart: k.WindowStart, WindowEnd: k.WindowEnd, ReservedAmount: reserved,
		}
	}
	createRes := func(keys []QuotaBucketKey) uint {
		res := &QuotaReservation{Status: QuotaReservationActive, AdmittedAt: now, ExpiresAt: now.Add(time.Minute)}
		items := make([]QuotaReservationItem, 0, len(keys))
		for _, k := range keys {
			items = append(items, toItem(k, 100))
		}
		if err := store.CreateQuotaReservation(ctx, res, items); err != nil {
			t.Fatalf("CreateQuotaReservation: %v", err)
		}
		return res.ID
	}

	r1ID := createRes([]QuotaBucketKey{t1, t2, c1})
	r2ID := createRes([]QuotaBucketKey{t1, t2, c1})
	r3ID := createRes([]QuotaBucketKey{t1, t3})
	if ok, err := store.ReleaseQuotaReservation(ctx, r2ID, now); err != nil || !ok {
		t.Fatalf("ReleaseQuotaReservation(R2) = (%v, %v)", ok, err)
	}
	if err := store.db.Model(&QuotaReservation{}).Where("id = ?", r3ID).
		Update("status", QuotaReservationExpired).Error; err != nil {
		t.Fatalf("set R3 expired: %v", err)
	}

	actuals := []ReservationActuals{
		{ID: r3ID, Actual: map[QuotaBucketKey]int64{t1: 100, t3: 100}},
		{ID: 0, Actual: map[QuotaBucketKey]int64{t1: 777}},
		{ID: r2ID, Actual: map[QuotaBucketKey]int64{t1: 100, t2: 100, c1: 50000}},
		{ID: r1ID, Actual: map[QuotaBucketKey]int64{t1: 100, t2: 100, c1: 50000}},
		{ID: r1ID, Actual: map[QuotaBucketKey]int64{t1: 100, t2: 100, c1: 50000}},
	}

	rec.reset()
	var settled map[uint]bool
	if err := store.WithTx(ctx, func(tx *Store) error {
		var err error
		settled, err = tx.SettleQuotaReservationsBatch(ctx, actuals, "u-batch-1", now)
		return err
	}); err != nil {
		t.Fatalf("SettleQuotaReservationsBatch: %v", err)
	}
	sqls := rec.all()
	// SQL 明细：1 条 SELECT FOR UPDATE + 1 条主表 UPDATE + 1 条 items SELECT + D 条明细 UPDATE = 3+D。
	if len(sqls) != 5 {
		t.Fatalf("batch settle SQL count = %d, want 5 (3+D, D=2): %v", len(sqls), sqls)
	}
	itemUpdates := 0
	for _, s := range sqls {
		if strings.Contains(strings.ToUpper(s), "UPDATE") && strings.Contains(s, "quota_reservation_items") {
			itemUpdates++
		}
	}
	if itemUpdates != 2 {
		t.Fatalf("item UPDATE count = %d, want 2 (sqls=%v)", itemUpdates, sqls)
	}
	if len(settled) != 2 || !settled[r1ID] || !settled[r3ID] || settled[r2ID] {
		t.Fatalf("settled map = %v, want {%d:true, %d:true}", settled, r1ID, r3ID)
	}

	readRow := func(id uint) QuotaReservation {
		var row QuotaReservation
		if err := store.db.First(&row, id).Error; err != nil {
			t.Fatalf("read reservation %d: %v", id, err)
		}
		return row
	}
	readAmounts := func(id uint) map[QuotaBucketKey]int64 {
		var items []QuotaReservationItem
		if err := store.db.Where("reservation_id = ?", id).Find(&items).Error; err != nil {
			t.Fatalf("read items for %d: %v", id, err)
		}
		out := map[QuotaBucketKey]int64{}
		for _, it := range items {
			out[it.BucketKey()] = it.ActualAmount
		}
		return out
	}

	for _, id := range []uint{r1ID, r3ID} {
		row := readRow(id)
		if row.Status != QuotaReservationSettled || row.UsageID == nil || *row.UsageID != "u-batch-1" || row.SettledAt == nil {
			t.Fatalf("reservation %d after settle = %+v", id, row)
		}
	}
	r1Amounts := readAmounts(r1ID)
	if r1Amounts[t1] != 100 || r1Amounts[t2] != 100 || r1Amounts[c1] != 50000 {
		t.Fatalf("R1 actual_amount = %v, want t1/t2=100, c1=50000", r1Amounts)
	}
	r3Amounts := readAmounts(r3ID)
	if r3Amounts[t1] != 100 || r3Amounts[t3] != 100 {
		t.Fatalf("R3 actual_amount = %v, want t1/t3=100", r3Amounts)
	}
	r2Row := readRow(r2ID)
	if r2Row.Status != QuotaReservationReleased || r2Row.UsageID != nil {
		t.Fatalf("R2 must stay released with nil usage_id, got %+v", r2Row)
	}
	for k, v := range readAmounts(r2ID) {
		if v != 0 {
			t.Fatalf("R2 item %+v actual_amount = %d, want 0 (released items must not be touched)", k, v)
		}
	}

	// 重复调用同一批：全部已 settled/released，只执行 1 条 SELECT FOR UPDATE 后返回非 nil 空 map。
	rec.reset()
	var second map[uint]bool
	if err := store.WithTx(ctx, func(tx *Store) error {
		var err error
		second, err = tx.SettleQuotaReservationsBatch(ctx, actuals, "u-batch-2", now.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatalf("second SettleQuotaReservationsBatch: %v", err)
	}
	if second == nil || len(second) != 0 {
		t.Fatalf("second settled map = %#v, want non-nil empty", second)
	}
	// 注：SQLite 方言会省略 FOR UPDATE，这里断言仅发出 1 条 SELECT（MySQL 上的 FOR UPDATE 由实库验证覆盖）。
	if sqls := rec.all(); len(sqls) != 1 || !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(sqls[0])), "SELECT") {
		t.Fatalf("second call SQLs = %v, want single SELECT", sqls)
	}
	if got := readRow(r1ID); got.UsageID == nil || *got.UsageID != "u-batch-1" {
		t.Fatalf("second call modified settled usage_id: %+v", got)
	}

	// 空入参或全部 ID=0 时不执行任何 SQL。
	for _, in := range [][]ReservationActuals{nil, {{ID: 0, Actual: map[QuotaBucketKey]int64{t1: 5}}}} {
		rec.reset()
		got, err := store.SettleQuotaReservationsBatch(ctx, in, "u-empty", now)
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("empty input returned (%v, %v)", got, err)
		}
		if sqls := rec.all(); len(sqls) != 0 {
			t.Fatalf("empty input emitted SQL: %v", sqls)
		}
	}
}
