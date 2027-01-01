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

package quota_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/quota"
	"gorm.io/gorm"
)

// TestSettleReservations_IdempotentAndSQLBudget 验证 SettleReservations 批量结算 SQL 预算公式（B+3+D）
// 与重复回调幂等性（tokens/cost 分别写入对应计量单位的桶）。
func TestSettleReservations_IdempotentAndSQLBudget(t *testing.T) {
	store := newTestStore(t)
	mustSetSettings(t, store, "[]", "[]", "site")
	now := localTime(t, "2026-04-03 14:00:00")
	key := mustCreateKeyWithRules(t, store, 0, 0, []quota.Rule{
		{Mode: quota.ModeDay, Limit: 1000},
		{Mode: quota.ModeMonth, Limit: 1000000, Unit: quota.UnitCost},
	})
	resolved := &model.Resolved{ProviderModelID: 42, QuotaDay: -1}
	estimator := &fakeCostEstimator{nanos: 250_000_000}

	general, _, status, _, err := quota.ReserveRequest(testCtx(), store, estimator, key, resolved, billing.Tokens{Input: 5, Output: 7}, now)
	if err != nil || status.Exceeded || general == nil {
		t.Fatalf("ReserveRequest = (%v, %+v, %v)", general, status, err)
	}

	// 统计参与结算的去重桶数 B。
	seenBucket := map[model.QuotaBucketKey]bool{}
	for _, item := range general.Items {
		seenBucket[item.Bucket] = true
	}
	buckets := len(seenBucket)

	var mu sync.Mutex
	var sqls []string
	capture := func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		mu.Lock()
		sqls = append(sqls, tx.Statement.SQL.String())
		mu.Unlock()
	}
	const cbQuery = "test:settle-batch-count-query"
	const cbUpdate = "test:settle-batch-count-update"
	if err := store.UnscopedDB().Callback().Query().After("gorm:query").Register(cbQuery, capture); err != nil {
		t.Fatalf("register query callback: %v", err)
	}
	if err := store.UnscopedDB().Callback().Update().After("gorm:update").Register(cbUpdate, capture); err != nil {
		t.Fatalf("register update callback: %v", err)
	}
	t.Cleanup(func() {
		_ = store.UnscopedDB().Callback().Query().Remove(cbQuery)
		_ = store.UnscopedDB().Callback().Update().Remove(cbUpdate)
	})
	resetSQLs := func() {
		mu.Lock()
		sqls = nil
		mu.Unlock()
	}
	snapshotSQLs := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sqls...)
	}

	const tokens, cost int64 = 7, 123_000_000
	resetSQLs()
	if err := store.WithTx(testCtx(), func(tx *model.Store) error {
		return quota.SettleReservations(context.Background(), tx, []*quota.Reservation{nil, general}, "usage-batch-1", tokens, cost, now)
	}); err != nil {
		t.Fatalf("SettleReservations: %v", err)
	}
	gotSQLs := snapshotSQLs()
	// tokens=7 与 cost=123000000 两个不同值 → D=2。
	distinctD := 2
	if len(gotSQLs) != buckets+3+distinctD {
		t.Fatalf("SettleReservations SQL count = %d, want B+3+D = %d (B=%d): %v", len(gotSQLs), buckets+3+distinctD, buckets, gotSQLs)
	}
	itemUpdates := 0
	for _, s := range gotSQLs {
		if strings.Contains(strings.ToUpper(s), "UPDATE") && strings.Contains(s, "quota_reservation_items") {
			itemUpdates++
		}
	}
	if itemUpdates != distinctD {
		t.Fatalf("item UPDATE count = %d, want %d (sqls=%v)", itemUpdates, distinctD, gotSQLs)
	}

	row := reservationRow(t, store, general.ID)
	if row.Status != model.QuotaReservationSettled || row.UsageID == nil || *row.UsageID != "usage-batch-1" {
		t.Fatalf("settled row = %+v", row)
	}
	actuals := map[string]int64{}
	for _, it := range reservationItems(t, store, general.ID) {
		actuals[it.Unit] = it.ActualAmount
	}
	if actuals[model.QuotaUnitToken] != tokens || actuals[model.QuotaUnitCost] != cost {
		t.Fatalf("actuals = %v, want token=%d cost=%d", actuals, tokens, cost)
	}

	// 重复结算（模拟重复回调）：幂等忽略，不改 usage_id 与 actual_amount。
	if err := store.WithTx(testCtx(), func(tx *model.Store) error {
		return quota.SettleReservations(context.Background(), tx, []*quota.Reservation{general}, "usage-batch-2", 99, 999_000_000, now)
	}); err != nil {
		t.Fatalf("second SettleReservations: %v", err)
	}
	row = reservationRow(t, store, general.ID)
	if row.UsageID == nil || *row.UsageID != "usage-batch-1" {
		t.Fatalf("second settle changed usage_id: %+v", row)
	}
	actuals = map[string]int64{}
	for _, it := range reservationItems(t, store, general.ID) {
		actuals[it.Unit] = it.ActualAmount
	}
	if actuals[model.QuotaUnitToken] != tokens || actuals[model.QuotaUnitCost] != cost {
		t.Fatalf("second settle changed actuals = %v", actuals)
	}
}
