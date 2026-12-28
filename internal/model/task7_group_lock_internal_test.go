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
// MySQL 的行锁/可重复读行为在 SQLite 夹具里不可直接复现，因此用 SQL/子句捕获钉住语句形态。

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
