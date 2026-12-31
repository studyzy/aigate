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

// 白盒单测：三步并发/失败路径的原子性——
//  1) CreateAgent 的 enabled=false 补写失败时不能留下已提交的行；
//  2) PruneQuotaLedger 的明细删除与主表删除不能因迟来结算而错开；
//  3) 重加密迁移在扫描后遇到并发改写时不能覆盖新值。
// 这些窗口只能通过在 GORM 回调中注入失败/并发写、或直接驱动内部 helper 来复现；
// 另有一条 SQL 形态断言，钉住轮次归属查询不再做派生轮次键表达式的相关子查询。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/tencentcloud/aigate/internal/crypto"
)

// TestCreateAgent_DisabledFixupFailureRollsBack 注入 enabled 补写失败：
// 事务版实现必须把 INSERT 一起回滚，不能留下 enabled=true 的半成品登记项。
func TestCreateAgent_DisabledFixupFailureRollsBack(t *testing.T) {

	store := newInternalTestStore(t)
	ctx := context.Background()
	injected := errors.New("injected disabled update failure")
	armed := true
	if err := store.db.Callback().Update().Before("gorm:update").Register("fail_enabled_false", func(tx *gorm.DB) {
		if !armed {
			return
		}
		dest, ok := tx.Statement.Dest.(map[string]interface{})
		if !ok {
			return
		}
		if v, present := dest["enabled"]; present && v == false {
			tx.AddError(injected)
		}
	}); err != nil {
		t.Fatalf("register update callback: %v", err)
	}

	err := store.CreateAgent(ctx, &Agent{Name: "disabled-agent", Enabled: false})
	if !errors.Is(err, injected) {
		t.Fatalf("CreateAgent err = %v, want injected failure", err)
	}
	var n int64
	if err := store.db.Unscoped().Model(&Agent{}).Where("name = ?", "disabled-agent").Count(&n).Error; err != nil {
		t.Fatalf("count agents: %v", err)
	}
	if n != 0 {
		t.Fatalf("disabled agent left %d rows after failed creation, want 0", n)
	}

	armed = false
	if err := store.CreateAgent(ctx, &Agent{Name: "disabled-agent-2", Enabled: false}); err != nil {
		t.Fatalf("CreateAgent (normal): %v", err)
	}
	got, err := store.GetAgentByName(ctx, "disabled-agent-2")
	if err != nil {
		t.Fatalf("GetAgentByName: %v", err)
	}
	if got.Enabled {
		t.Fatal("enabled=false was not persisted in the same transaction")
	}
}

// TestPruneQuotaLedger_LateSettlementLeavesNoOrphanItems 在「删明细」与「删主表」
// 之间注入一次迟来结算（把 updated_at 刷成近期），断言不会留下明细已删而主表仍存活的预占。
func TestPruneQuotaLedger_LateSettlementLeavesNoOrphanItems(t *testing.T) {

	store := newInternalTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	before := now.Add(-24 * time.Hour)
	old := now.Add(-48 * time.Hour)

	res := &QuotaReservation{
		Status: QuotaReservationExpired, AdmittedAt: old, ExpiresAt: old.Add(time.Hour),
		CreatedAt: old, UpdatedAt: old,
	}
	item := QuotaReservationItem{
		Scope: QuotaScopeGlobal, Unit: QuotaUnitToken,
		WindowStart: 1, WindowEnd: 2, ReservedAmount: 10,
	}
	if err := store.CreateQuotaReservation(ctx, res, []QuotaReservationItem{item}); err != nil {
		t.Fatalf("CreateQuotaReservation: %v", err)
	}

	once := false
	if err := store.db.Callback().Delete().After("gorm:delete").Register("late_settlement", func(tx *gorm.DB) {
		if once || tx.Statement.Table != "quota_reservation_items" {
			return
		}
		once = true
		if err := tx.Session(&gorm.Session{NewDB: true}).
			Exec("UPDATE quota_reservations SET status = ?, updated_at = ? WHERE id = ?",
				QuotaReservationSettled, now, res.ID).Error; err != nil {
			tx.AddError(err)
		}
	}); err != nil {
		t.Fatalf("register delete callback: %v", err)
	}
	if err := store.PruneQuotaLedger(ctx, before, before); err != nil {
		t.Fatalf("PruneQuotaLedger: %v", err)
	}
	if !once {
		t.Fatal("test fixture did not inject the late settlement")
	}
	var reservations int64
	if err := store.db.Model(&QuotaReservation{}).Where("id = ?", res.ID).Count(&reservations).Error; err != nil {
		t.Fatalf("count reservations: %v", err)
	}
	var items int64
	if err := store.db.Model(&QuotaReservationItem{}).Where("reservation_id = ?", res.ID).Count(&items).Error; err != nil {
		t.Fatalf("count items: %v", err)
	}
	if reservations != 0 || items != 0 {
		t.Fatalf("after prune: reservations=%d items=%d, want 0/0 (no orphan state)", reservations, items)
	}
}

// TestReencryptColumn_ConcurrentWriteNotOverwritten 让 valueOf 在扫描后模拟一次并发改写：
// 条件更新按「id + 原值」不匹配应计入 skipped，绝不把旧明文派生出的密文盖回新值。
func TestReencryptColumn_ConcurrentWriteNotOverwritten(t *testing.T) {
	const masterKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if err := crypto.Configure(masterKey, ""); err != nil {
		t.Fatalf("configure master key: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Configure("", "") })

	store := newInternalTestStore(t)
	ctx := context.Background()
	hook := &Webhook{Name: "cond", URL: "https://example.invalid/hook", Secret: "old-secret", EventTypes: "[]", Enabled: true}
	if err := store.db.WithContext(ctx).Create(hook).Error; err != nil {
		t.Fatalf("create webhook: %v", err)
	}
	readSecret := func() string {
		t.Helper()
		var row Webhook
		if err := store.db.WithContext(ctx).First(&row, hook.ID).Error; err != nil {
			t.Fatalf("read webhook: %v", err)
		}
		return row.Secret
	}

	idOf := func(w *Webhook) uint { return w.ID }
	concurrentWrite := false
	valueOf := func(w *Webhook) string {
		if !concurrentWrite {
			concurrentWrite = true
			if err := store.db.WithContext(ctx).Model(&Webhook{}).
				Where("id = ?", hook.ID).Update("secret", "new-secret").Error; err != nil {
				t.Fatalf("simulate concurrent write: %v", err)
			}
		}
		return w.Secret
	}
	migrated, skipped, failed, err := reencryptColumn(ctx, store, "webhooks", "secret", idOf, valueOf)
	if err != nil {
		t.Fatalf("reencryptColumn: %v", err)
	}
	if migrated != 0 || skipped != 1 || failed != 0 {
		t.Fatalf("concurrent-write run = (migrated=%d skipped=%d failed=%d), want (0,1,0)", migrated, skipped, failed)
	}
	if got := readSecret(); got != "new-secret" {
		t.Fatalf("secret after concurrent write = %q, want new-secret (not overwritten by stale ciphertext)", got)
	}

	// 下一次迁移应加密最新的明文值。
	migrated, skipped, failed, err = reencryptColumn(ctx, store, "webhooks", "secret", idOf,
		func(w *Webhook) string { return w.Secret })
	if err != nil {
		t.Fatalf("reencryptColumn (second): %v", err)
	}
	if migrated != 1 || skipped != 0 || failed != 0 {
		t.Fatalf("second run = (migrated=%d skipped=%d failed=%d), want (1,0,0)", migrated, skipped, failed)
	}
	if got := readSecret(); !strings.HasPrefix(got, crypto.CiphertextPrefixV2) {
		t.Fatalf("secret after second run = %q, want v2 ciphertext", got)
	}
}

// TestUsageTurnOwnerKeys_UsesTurnKeyIndexShape 断言轮次归属子查询用 o2.turn_key = o.turn_key
// （可命中 turn_key 索引）而不是两侧都套派生轮次键 CASE 表达式；历史空键行自身即归属调用。
func TestUsageTurnOwnerKeys_UsesTurnKeyIndexShape(t *testing.T) {
	t.Parallel()

	store, rec := newLockCapturingStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	for _, entry := range []*LLMUsageLog{
		{TurnKey: "tk", APIKeyID: 7, UserID: 1, TotalTokens: 10, CreatedAt: now},
		{APIKeyID: 8, UserID: 2, TotalTokens: 10, CreatedAt: now.Add(time.Second)},
	} {
		if err := store.db.WithContext(ctx).Create(entry).Error; err != nil {
			t.Fatalf("insert usage log: %v", err)
		}
	}
	rec.reset()
	if _, _, err := store.ListUsageTurns(ctx, UsageFilter{UserID: 1}, 1, 20); err != nil {
		t.Fatalf("ListUsageTurns: %v", err)
	}
	var ownerSQL string
	for _, sql := range rec.all() {
		if strings.Contains(sql, "llm_usage_logs AS o") && strings.Contains(sql, "AS round_key") {
			ownerSQL = sql
			break
		}
	}
	if ownerSQL == "" {
		t.Fatalf("no owner-key subquery found; sqls=%v", rec.all())
	}
	if !strings.Contains(ownerSQL, "o2.turn_key = o.turn_key") {
		t.Fatalf("owner subquery does not join on turn_key: %s", ownerSQL)
	}
	if strings.Contains(ownerSQL, "o2.turn_key = CASE") || strings.Contains(ownerSQL, "CASE WHEN o2.turn_key") {
		t.Fatalf("owner subquery still derives the turn key per row: %s", ownerSQL)
	}
	if !strings.Contains(ownerSQL, "o.turn_key = ''") {
		t.Fatalf("legacy branch missing from owner subquery: %s", ownerSQL)
	}
}
