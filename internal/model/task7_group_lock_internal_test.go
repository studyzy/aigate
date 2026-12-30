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

// 白盒单测：模型组写路径的串行化口径——四条组级写操作必须取组锁；回填必须在锁内
// 重新当前读组内行；级联删除自动实例的两处空边计数也必须是当前读。
// MySQL 的行锁/可重复读行为在 SQLite 夹具里不可直接复现，因此用 SQL/子句捕获钉住语句形态，
// 并用查询回调注入并发变体/目标边，从行为上钉住「锁后重载」与「入边保护」两半边。

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// task7SeedGroup 入库一条 up 行并返回其 ID。
func task7SeedGroup(t *testing.T, store *Store, provider, modelID string) uint {
	t.Helper()
	m := &AIModel{
		Provider: provider, ModelID: modelID, ModelName: modelID, URL: "https://u/v1",
		Protocols: []string{ModelTypeOpenAI}, QuotaDay: -1, Enabled: true,
	}
	if err := store.CreateProviderModel(context.Background(), m); err != nil {
		t.Fatalf("create provider model: %v", err)
	}
	return m.ID
}

// task7HasLockSQL 报告捕获到的 SQL 里是否存在组级无副作用锁 UPDATE。
func task7HasLockSQL(rec *lockSQLRecorder) bool {
	for _, s := range rec.all() {
		if isLockUpdate(s) {
			return true
		}
	}
	return false
}

// TestGroupWritePathsAcquireGroupLock 逐条断言四个组级写方法在事务内取组锁：
// 组锁是「锁后重新当前读」的前提，缺锁时并发变体可在快照之后提交而漏删/漏价目。
func TestGroupWritePathsAcquireGroupLock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Millisecond)

	cases := []struct {
		name string
		run  func(t *testing.T, store *Store, repID uint)
	}{
		{"UpdateProviderModelGroup", func(t *testing.T, store *Store, repID uint) {
			if _, err := store.UpdateProviderModelGroup(ctx, repID, map[string]any{"enabled": false}); err != nil {
				t.Fatalf("UpdateProviderModelGroup: %v", err)
			}
		}},
		{"CreateProviderModelPriceGroup", func(t *testing.T, store *Store, repID uint) {
			p := AIModelPrice{Currency: "CNY", EffectiveAt: at, PeakHours: "{}", BaseOutputNanos: 10}
			if _, err := store.CreateProviderModelPriceGroup(ctx, repID, p, nil); err != nil {
				t.Fatalf("CreateProviderModelPriceGroup: %v", err)
			}
		}},
		{"DeleteProviderModelPriceGroup", func(t *testing.T, store *Store, repID uint) {
			p := &AIModelPrice{ProviderModelID: repID, Currency: "CNY", EffectiveAt: at, PeakHours: "{}"}
			if err := store.CreateProviderModelPrice(ctx, p, nil); err != nil {
				t.Fatalf("CreateProviderModelPrice: %v", err)
			}
			if _, err := store.DeleteProviderModelPriceGroup(ctx, repID, p.ID); err != nil {
				t.Fatalf("DeleteProviderModelPriceGroup: %v", err)
			}
		}},
		{"DeleteProviderModelGroup", func(t *testing.T, store *Store, repID uint) {
			if _, err := store.DeleteProviderModelGroup(ctx, repID); err != nil {
				t.Fatalf("DeleteProviderModelGroup: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, rec := newLockCapturingStore(t)
			repID := task7SeedGroup(t, store, "p", tc.name)
			rec.reset()
			tc.run(t, store, repID)
			if !task7HasLockSQL(rec) {
				t.Fatalf("%s emitted no group lock UPDATE; sqls=%v", tc.name, rec.all())
			}
		})
	}
}

// task7InjectVariantOnGroupLock 在组级无副作用锁 UPDATE 刚发出之后（即锁后当前读重载之前）
// 注入同组的新变体（可选同一生效时刻的价目），模拟并发刚提交的 AddProviderModelVariant。
// 注入点在锁之后，因此「锁前已读好旧 rows、锁后不重载」的实现必然看不到新行。
// 返回注入行与是否成功注入的标记；四条路径用它们断言新行被纳入或不残留。
func task7InjectVariantOnGroupLock(
	t *testing.T, store *Store, provider, modelID string, priceAt *time.Time,
) (*AIModel, *bool) {
	t.Helper()
	injected := &AIModel{}
	fired := new(bool)
	err := store.db.Callback().Update().After("gorm:update").Register("task7_inject_group_variant", func(tx *gorm.DB) {
		if *fired || !isLockUpdate(tx.Statement.SQL.String()) {
			return
		}
		*fired = true
		fresh := tx.Session(&gorm.Session{NewDB: true})
		row := &AIModel{
			Provider: provider, ModelID: modelID, ModelName: modelID, URL: "https://u/v1",
			ModelType: AIModelKindUp, Protocols: []string{ModelTypeOpenAI}, QuotaDay: -1, Enabled: true,
		}
		if err := fresh.Create(row).Error; err != nil {
			tx.AddError(err)
			return
		}
		*injected = *row
		if priceAt != nil {
			p := &AIModelPrice{
				ProviderModelID: row.ID, Currency: "CNY", EffectiveAt: *priceAt,
				PeakHours: "{}", BaseOutputNanos: 10,
			}
			if err := fresh.Create(p).Error; err != nil {
				tx.AddError(err)
			}
		}
	})
	if err != nil {
		t.Fatalf("register variant injection callback: %v", err)
	}
	return injected, fired
}

// TestGroupWritePathsReloadGroupRowsUnderLock 在「读代表行 → 组锁 → 当前读重载」之间注入
// 同组新变体，断言四条组级写路径都基于重载后的组内行工作：更新与建价目纳入新行，
// 删组与删价目不残留新行及其价目。若实现只取锁却复用旧 rows，这些断言会失败。
func TestGroupWritePathsReloadGroupRowsUnderLock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const provider = "p"
	at := time.Now().UTC().Truncate(time.Millisecond)
	setup := func(t *testing.T, modelID string) (*Store, uint) {
		t.Helper()
		store := newInternalTestStore(t)
		return store, task7SeedGroup(t, store, provider, modelID)
	}
	assertFresh := func(t *testing.T, fired *bool, injected *AIModel) {
		t.Helper()
		if !*fired || injected.ID == 0 {
			t.Fatal("test fixture did not inject a concurrent variant")
		}
	}

	t.Run("UpdateProviderModelGroup", func(t *testing.T) {
		store, repID := setup(t, "lock-reload-update")
		injected, fired := task7InjectVariantOnGroupLock(t, store, provider, "lock-reload-update", nil)
		out, err := store.UpdateProviderModelGroup(ctx, repID, map[string]any{"enabled": false})
		if err != nil {
			t.Fatalf("UpdateProviderModelGroup: %v", err)
		}
		assertFresh(t, fired, injected)
		if len(out) != 2 {
			t.Fatalf("updated group rows = %d, want 2 (fresh reload must include the new variant)", len(out))
		}
		for _, row := range out {
			if row.Enabled {
				t.Fatalf("row %d still enabled: %+v", row.ID, row)
			}
			if row.ID != repID && row.ID != injected.ID {
				t.Fatalf("unexpected row in group: %+v", row)
			}
		}
	})

	t.Run("CreateProviderModelPriceGroup", func(t *testing.T) {
		store, repID := setup(t, "lock-reload-price-create")
		injected, fired := task7InjectVariantOnGroupLock(t, store, provider, "lock-reload-price-create", nil)
		price := AIModelPrice{Currency: "CNY", EffectiveAt: at, PeakHours: "{}", BaseOutputNanos: 10}
		out, err := store.CreateProviderModelPriceGroup(ctx, repID, price, nil)
		if err != nil {
			t.Fatalf("CreateProviderModelPriceGroup: %v", err)
		}
		assertFresh(t, fired, injected)
		if len(out) != 2 {
			t.Fatalf("reloaded group rows = %d, want 2", len(out))
		}
		var prices []AIModelPrice
		if err := store.db.Where("provider_model_id IN ?", []uint{repID, injected.ID}).Find(&prices).Error; err != nil {
			t.Fatalf("read group prices: %v", err)
		}
		if len(prices) != 2 {
			t.Fatalf("group prices = %d, want one per group row (2)", len(prices))
		}
		seen := map[uint]bool{}
		for _, p := range prices {
			seen[p.ProviderModelID] = true
		}
		if !seen[injected.ID] {
			t.Fatalf("new variant got no price snapshot: %+v", prices)
		}
	})

	t.Run("DeleteProviderModelPriceGroup", func(t *testing.T) {
		store, repID := setup(t, "lock-reload-price-delete")
		repPrice := &AIModelPrice{ProviderModelID: repID, Currency: "CNY", EffectiveAt: at, PeakHours: "{}"}
		if err := store.CreateProviderModelPrice(ctx, repPrice, nil); err != nil {
			t.Fatalf("CreateProviderModelPrice: %v", err)
		}
		injected, fired := task7InjectVariantOnGroupLock(t, store, provider, "lock-reload-price-delete", &at)
		groupIDs, err := store.DeleteProviderModelPriceGroup(ctx, repID, repPrice.ID)
		if err != nil {
			t.Fatalf("DeleteProviderModelPriceGroup: %v", err)
		}
		assertFresh(t, fired, injected)
		if len(groupIDs) != 2 || (groupIDs[0] != injected.ID && groupIDs[1] != injected.ID) {
			t.Fatalf("group ids = %v, want both rows including injected %d", groupIDs, injected.ID)
		}
		var prices []AIModelPrice
		if err := store.db.Where("provider_model_id IN ?", []uint{repID, injected.ID}).Find(&prices).Error; err != nil {
			t.Fatalf("read remaining prices: %v", err)
		}
		if len(prices) != 0 {
			t.Fatalf("price snapshots left behind after group delete: %+v", prices)
		}
	})

	t.Run("DeleteProviderModelGroup", func(t *testing.T) {
		store, repID := setup(t, "lock-reload-delete")
		injected, fired := task7InjectVariantOnGroupLock(t, store, provider, "lock-reload-delete", nil)
		out, err := store.DeleteProviderModelGroup(ctx, repID)
		if err != nil {
			t.Fatalf("DeleteProviderModelGroup: %v", err)
		}
		assertFresh(t, fired, injected)
		if len(out.ProviderModelIDs) != 2 {
			t.Fatalf("deleted ids = %v, want 2 (including the concurrent variant)", out.ProviderModelIDs)
		}
		found := false
		for _, id := range out.ProviderModelIDs {
			if id == injected.ID {
				found = true
			}
		}
		if !found {
			t.Fatalf("deleted ids = %v, missing injected variant %d", out.ProviderModelIDs, injected.ID)
		}
		var n int64
		if err := store.db.Model(&AIModel{}).
			Where("provider = ? AND model_id = ? AND model_type = ?", provider, "lock-reload-delete", AIModelKindUp).
			Count(&n).Error; err != nil {
			t.Fatalf("count remaining group rows: %v", err)
		}
		if n != 0 {
			t.Fatalf("%d group rows left behind, want 0 (concurrent variant must be deleted too)", n)
		}
	})
}

// TestBackfillUsesFreshGroupRows 在事务外枚举与写事务之间注入并发改写：
// 一个组被删光、另一个组新增一条变体。回填必须按锁内当前读重新加载，
// 不得给已删的组建自动实例，也不得漏掉新变体的自动候选边。
func TestBackfillUsesFreshGroupRows(t *testing.T) {

	store, rec := newLockCapturingStore(t)
	ctx := context.Background()
	task7SeedGroup(t, store, "p", "stay")
	task7SeedGroup(t, store, "p", "gone")

	once := false
	if err := store.db.Callback().Query().After("gorm:query").Register("backfill_concurrent_change", func(tx *gorm.DB) {
		if once || tx.Statement.Table != "ai_model" || len(tx.Statement.Selects) != 2 {
			return
		}
		if tx.Statement.Selects[0] != "provider" || tx.Statement.Selects[1] != "model_id" {
			return
		}
		once = true
		fresh := tx.Session(&gorm.Session{NewDB: true})
		if err := fresh.Exec("DELETE FROM ai_model WHERE provider = ? AND model_id = ?", "p", "gone").Error; err != nil {
			tx.AddError(err)
			return
		}
		if err := fresh.Create(&AIModel{
			Provider: "p", ModelID: "stay", ModelName: "stay", URL: "https://u/v1",
			ModelType: AIModelKindUp, Protocols: []string{ModelTypeOpenAI}, QuotaDay: -1, Enabled: true,
		}).Error; err != nil {
			tx.AddError(err)
		}
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}
	rec.reset()

	if _, err := store.BackfillAutoServiceModels(ctx); err != nil {
		t.Fatalf("BackfillAutoServiceModels: %v", err)
	}
	if !once {
		t.Fatal("test fixture did not inject the concurrent group change")
	}
	if !task7HasLockSQL(rec) {
		t.Fatalf("backfill emitted no group lock UPDATE; sqls=%v", rec.all())
	}

	var goneCount int64
	if err := store.db.Model(&AIModel{}).
		Where("auto_key = ?", AutoServiceModelKey("p", "gone")).Count(&goneCount).Error; err != nil {
		t.Fatalf("count gone auto models: %v", err)
	}
	if goneCount != 0 {
		t.Fatalf("backfill recreated auto model for deleted group: %d rows", goneCount)
	}
	var stay AIModel
	if err := store.db.Where("auto_key = ?", AutoServiceModelKey("p", "stay")).First(&stay).Error; err != nil {
		t.Fatalf("read stay auto model: %v", err)
	}
	targets, err := store.ListAIModelTargets(ctx, stay.ID)
	if err != nil {
		t.Fatalf("ListAIModelTargets: %v", err)
	}
	if len(targets) != 2 {
		t.Fatalf("stay auto targets = %d, want 2 (stale snapshot must not be used)", len(targets))
	}
}

// task7MySQLNamedDialector 让 SQLite 夹具报告 MySQL 方言，以便捕获 currentRead 的锁定读子句。
type task7MySQLNamedDialector struct{ gorm.Dialector }

func (task7MySQLNamedDialector) Name() string { return "mysql" }

// TestDeleteEmptyAutoServiceModelTx_CountsUseCurrentRead 断言级联删除前的出边与入边
// 计数都走当前读（MySQL 下 SELECT ... FOR UPDATE），避免快照读漏掉并发提交的目标边。
func TestDeleteEmptyAutoServiceModelTx_CountsUseCurrentRead(t *testing.T) {
	t.Parallel()

	store := newInternalTestStore(t)
	ctx := context.Background()

	svc := &AIModel{Name: "auto-empty", Enabled: true, RoutingStrategy: AutoServiceModelStrategy,
		RoutingStrategyArgs: AutoServiceModelStrategyArgs}
	key := AutoServiceModelKey("p", "m")
	svc.AutoKey = &key
	if err := store.CreateServiceModel(ctx, svc); err != nil {
		t.Fatalf("create service model: %v", err)
	}
	var locked []string
	db := store.db.Session(&gorm.Session{})
	db.Dialector = task7MySQLNamedDialector{db.Dialector}
	// 覆盖 FOR 子句的渲染：SQLite 无法执行 MySQL 的 FOR UPDATE，但可计数并观察 SQL 形态。
	db.ClauseBuilders["FOR"] = func(_ clause.Clause, builder clause.Builder) {
		if stmt, ok := builder.(*gorm.Statement); ok {
			locked = append(locked, stmt.SQL.String())
		}
	}

	deleted, err := deleteEmptyAutoServiceModelTx(db, []uint{svc.ID})
	if err != nil {
		t.Fatalf("deleteEmptyAutoServiceModelTx: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != svc.ID {
		t.Fatalf("deleted = %v, want [%d]", deleted, svc.ID)
	}
	countLocks := 0
	for _, sql := range locked {
		if strings.Contains(sql, "count(*)") && strings.Contains(sql, "ai_model_targets") {
			countLocks++
			if !strings.Contains(sql, "router_id") && !strings.Contains(sql, "upstream_id") {
				t.Fatalf("unexpected locked count SQL: %s", sql)
			}
		}
	}
	if countLocks < 2 {
		t.Fatalf("locked target counts = %d, want >= 2 (outgoing and incoming); locked SQL = %v", countLocks, locked)
	}
}

// TestDeleteEmptyAutoServiceModelTx_ConcurrentIncomingEdgePreventsCascade 在出边计数之后
// 注入另一台路由指向该自动实例的入边，断言入边计数看到并发目标边，级联删除被跳过。
// 这钉住 7.11 的行为半边：活跃引用存在时绝不删掉自动实例及其绑定。
func TestDeleteEmptyAutoServiceModelTx_ConcurrentIncomingEdgePreventsCascade(t *testing.T) {
	store := newInternalTestStore(t)
	ctx := context.Background()

	svc := &AIModel{Name: "auto-race", Enabled: true, RoutingStrategy: AutoServiceModelStrategy,
		RoutingStrategyArgs: AutoServiceModelStrategyArgs}
	key := AutoServiceModelKey("p", "race")
	svc.AutoKey = &key
	if err := store.CreateServiceModel(ctx, svc); err != nil {
		t.Fatalf("create auto service model: %v", err)
	}
	other := &AIModel{Name: "race-router", Enabled: true, RoutingStrategy: "decision", RoutingStrategyArgs: "{}"}
	if err := store.CreateServiceModel(ctx, other); err != nil {
		t.Fatalf("create other router: %v", err)
	}

	once := false
	if err := store.db.Callback().Query().After("gorm:query").Register("task7_inject_incoming_edge", func(tx *gorm.DB) {
		if once || tx.Statement.Table != "ai_model_targets" {
			return
		}
		sql := tx.Statement.SQL.String()
		if !strings.Contains(sql, "count(*)") || !strings.Contains(sql, "router_id") {
			return
		}
		once = true
		if err := tx.Session(&gorm.Session{NewDB: true}).Create(&AIModelTarget{
			RouterID: other.ID, UpstreamID: svc.ID, Enabled: true,
		}).Error; err != nil {
			tx.AddError(err)
		}
	}); err != nil {
		t.Fatalf("register edge injection callback: %v", err)
	}

	deleted, err := deleteEmptyAutoServiceModelTx(store.db.WithContext(ctx), []uint{svc.ID})
	if err != nil {
		t.Fatalf("deleteEmptyAutoServiceModelTx: %v", err)
	}
	if !once {
		t.Fatal("test fixture did not inject the concurrent incoming edge")
	}
	if len(deleted) != 0 {
		t.Fatalf("deleted = %v, want empty (active incoming edge must prevent cascade)", deleted)
	}
	var n int64
	if err := store.db.Model(&AIModel{}).Where("id = ?", svc.ID).Count(&n).Error; err != nil {
		t.Fatalf("count service model: %v", err)
	}
	if n != 1 {
		t.Fatalf("service model rows = %d, want 1 (must not be deleted)", n)
	}
	var incoming int64
	if err := store.db.Model(&AIModelTarget{}).Where("upstream_id = ?", svc.ID).Count(&incoming).Error; err != nil {
		t.Fatalf("count incoming edges: %v", err)
	}
	if incoming != 1 {
		t.Fatalf("incoming edges = %d, want 1", incoming)
	}
}
