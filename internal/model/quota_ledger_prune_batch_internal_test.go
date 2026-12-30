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

// 白盒单测：PruneQuotaLedger 面对大量终态预占时的分批语义。
// 删除语句的 IN 变量数与单批 FOR UPDATE 的锁集合都只能通过 GORM 回调观测，
// 因此放在同包；行为断言（明细与主表一致、近期终态保留）用真实 SQLite 库。

import (
	"context"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

// TestPruneQuotaLedger_BatchesWithinVariableLimit 造出两批以上的终态预占，
// 断言每批 DELETE 的变量数有界且低于 SQLite 999 变量上限、清理确实分了多批，
// 并且删除后明细与主表一致（无孤儿明细、近期终态预占保留）。
func TestPruneQuotaLedger_BatchesWithinVariableLimit(t *testing.T) {

	store := newInternalTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	old := now.Add(-48 * time.Hour)
	before := now.Add(-24 * time.Hour)

	total := 2*quotaPruneBatchSize + 37
	rows := make([]QuotaReservation, 0, total)
	for i := 0; i < total; i++ {
		rows = append(rows, QuotaReservation{
			Status: QuotaReservationSettled, AdmittedAt: old, ExpiresAt: old.Add(time.Hour),
			CreatedAt: old, UpdatedAt: old,
		})
	}
	if err := store.db.CreateInBatches(rows, 100).Error; err != nil {
		t.Fatalf("insert terminal reservations: %v", err)
	}
	items := make([]QuotaReservationItem, 0, total)
	for i := range rows {
		items = append(items, QuotaReservationItem{
			ReservationID: rows[i].ID, Scope: QuotaScopeGlobal, Unit: QuotaUnitToken,
			WindowStart: 1, WindowEnd: 2, ReservedAmount: 10,
		})
	}
	if err := store.db.CreateInBatches(items, 100).Error; err != nil {
		t.Fatalf("insert reservation items: %v", err)
	}
	fresh := QuotaReservation{
		Status: QuotaReservationReleased, AdmittedAt: now, ExpiresAt: now.Add(time.Hour),
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.db.Create(&fresh).Error; err != nil {
		t.Fatalf("insert fresh reservation: %v", err)
	}
	if err := store.db.Create(&QuotaReservationItem{
		ReservationID: fresh.ID, Scope: QuotaScopeGlobal, Unit: QuotaUnitToken,
		WindowStart: 1, WindowEnd: 2, ReservedAmount: 20,
	}).Error; err != nil {
		t.Fatalf("insert fresh item: %v", err)
	}

	var mu sync.Mutex
	var maxVars int
	var mainDeletes int
	if err := store.db.Callback().Delete().After("gorm:delete").Register("prune_batch_probe", func(tx *gorm.DB) {
		if tx.Statement.Table != "quota_reservations" && tx.Statement.Table != "quota_reservation_items" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if n := len(tx.Statement.Vars); n > maxVars {
			maxVars = n
		}
		if tx.Statement.Table == "quota_reservations" {
			mainDeletes++
		}
	}); err != nil {
		t.Fatalf("register delete callback: %v", err)
	}

	if err := store.PruneQuotaLedger(ctx, before, before); err != nil {
		t.Fatalf("PruneQuotaLedger: %v", err)
	}
	mu.Lock()
	gotMaxVars, gotMainDeletes := maxVars, mainDeletes
	mu.Unlock()
	if gotMaxVars == 0 || gotMaxVars > quotaPruneBatchSize || gotMaxVars > 999 {
		t.Fatalf("max DELETE variables = %d, want 0 < n <= %d (and <= 999)", gotMaxVars, quotaPruneBatchSize)
	}
	if gotMainDeletes != 3 {
		t.Fatalf("main-table DELETE batches = %d, want 3 (two full batches + remaining %d)",
			gotMainDeletes, total%quotaPruneBatchSize)
	}

	var reservations, remainingItems int64
	if err := store.db.Model(&QuotaReservation{}).Count(&reservations).Error; err != nil {
		t.Fatalf("count reservations: %v", err)
	}
	if err := store.db.Model(&QuotaReservationItem{}).Count(&remainingItems).Error; err != nil {
		t.Fatalf("count items: %v", err)
	}
	if reservations != 1 || remainingItems != 1 {
		t.Fatalf("after prune: reservations=%d items=%d, want 1/1 (fresh terminal reservation kept, no orphan items)",
			reservations, remainingItems)
	}
}
