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
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 配额桶与预占的存储原语：桶行锁、活跃预占求和、预占生命周期迁移与保留期清理。
// 生产调用方（配额预占引擎、记账与维护任务）在 WithTx 事务内使用这些方法；
// 所有涉及多桶的加锁都按 (scope, scope_id, unit, window_start, window_end) 升序读取，
// 保证并发准入按全局统一顺序加锁（MySQL 行锁不下相互死锁，SQLite 忽略锁子句）。

// quotaPruneBatchSize 是单批清理的终态预占 ID 上限：两条 IN 删除各最多带这么多个变量，
// 远低于 SQLite 999 / MySQL 单包限制；单批 FOR UPDATE 的锁集合同样有界。
const quotaPruneBatchSize = 500

// normalizeQuotaBucketKeys 对桶键去重并按 (scope, scope_id, unit, window_start, window_end) 升序排序。
func normalizeQuotaBucketKeys(keys []QuotaBucketKey) []QuotaBucketKey {
	if len(keys) == 0 {
		return nil
	}
	seen := make(map[QuotaBucketKey]struct{}, len(keys))
	out := make([]QuotaBucketKey, 0, len(keys))
	for _, k := range keys {
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Scope != b.Scope {
			return a.Scope < b.Scope
		}
		if a.ScopeID != b.ScopeID {
			return a.ScopeID < b.ScopeID
		}
		if a.Unit != b.Unit {
			return a.Unit < b.Unit
		}
		if a.WindowStart != b.WindowStart {
			return a.WindowStart < b.WindowStart
		}
		return a.WindowEnd < b.WindowEnd
	})
	return out
}

// lockQuotaBucketKeys 按归一化后的升序逐个以 SELECT ... FOR UPDATE 锁桶行
// （SQLite 方言忽略 FOR UPDATE，依赖单写事务串行化）。
func (s *Store) lockQuotaBucketKeys(ctx context.Context, ordered []QuotaBucketKey) error {
	for _, k := range ordered {
		var rows []QuotaBucket
		if err := s.db.WithContext(ctx).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("scope = ? AND scope_id = ? AND unit = ? AND window_start = ? AND window_end = ?",
				k.Scope, k.ScopeID, k.Unit, k.WindowStart, k.WindowEnd).
			Order("scope ASC, scope_id ASC, unit ASC, window_start ASC, window_end ASC").
			Find(&rows).Error; err != nil {
			return fmt.Errorf("lock quota buckets: %w", err)
		}
	}
	return nil
}

// EnsureQuotaBuckets 幂等创建桶行并存锁：先以 ON CONFLICT DO NOTHING 插入缺失的桶，
// 再按全局统一键序对全部桶行加行锁。调用方应在事务内调用后判定准入。
func (s *Store) EnsureQuotaBuckets(ctx context.Context, keys []QuotaBucketKey) error {
	ordered := normalizeQuotaBucketKeys(keys)
	if len(ordered) == 0 {
		return nil
	}
	now := time.Now().UTC()
	rows := make([]QuotaBucket, 0, len(ordered))
	for _, k := range ordered {
		rows = append(rows, QuotaBucket{
			Scope:       k.Scope,
			ScopeID:     k.ScopeID,
			Unit:        k.Unit,
			WindowStart: k.WindowStart,
			WindowEnd:   k.WindowEnd,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
	}
	if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
		return fmt.Errorf("ensure quota buckets: %w", err)
	}
	return s.lockQuotaBucketKeys(ctx, ordered)
}

// LockQuotaBuckets 按全局统一键序对已存在的桶行加行锁（不创建桶）；
// 结算/退回批量操作在重构桶集合前先锁住这些桶。
func (s *Store) LockQuotaBuckets(ctx context.Context, keys []QuotaBucketKey) error {
	ordered := normalizeQuotaBucketKeys(keys)
	if len(ordered) == 0 {
		return nil
	}
	return s.lockQuotaBucketKeys(ctx, ordered)
}

// SumActiveQuotaReserved 返回某桶上仍有效的在途预占之和：
// 只统计 active 且 expires_at > now 的预占项，过期未扫描的预占不再计入。
func (s *Store) SumActiveQuotaReserved(ctx context.Context, key QuotaBucketKey, now time.Time) (int64, error) {
	var total int64
	if err := s.db.WithContext(ctx).
		Table("quota_reservation_items AS qri").
		Select("COALESCE(SUM(qri.reserved_amount), 0)").
		Joins("JOIN quota_reservations AS qr ON qr.id = qri.reservation_id").
		Where("qri.scope = ? AND qri.scope_id = ? AND qri.unit = ? AND qri.window_start = ? AND qri.window_end = ?",
			key.Scope, key.ScopeID, key.Unit, key.WindowStart, key.WindowEnd).
		Where("qr.status = ? AND qr.expires_at > ?", QuotaReservationActive, now.UTC()).
		Scan(&total).Error; err != nil {
		return 0, fmt.Errorf("sum active quota reserved: %w", err)
	}
	return total, nil
}

// SumActiveQuotaReservedBatch 批量返回各桶仍有效的在途预占之和（口径同 SumActiveQuotaReserved）：
// 每个去重桶键都在返回 map 中有条目（无匹配行时为 0）；空 keys 不执行 SQL 并返回非 nil 空 map。
// 使用行值 IN + GROUP BY，避免裸 GROUP BY 导致优化器放弃桶五元组过滤。
func (s *Store) SumActiveQuotaReservedBatch(ctx context.Context, keys []QuotaBucketKey, now time.Time) (map[QuotaBucketKey]int64, error) {
	ordered := normalizeQuotaBucketKeys(keys)
	out := make(map[QuotaBucketKey]int64, len(ordered))
	for _, k := range ordered {
		out[k] = 0
	}
	if len(ordered) == 0 {
		return out, nil
	}
	var sb strings.Builder
	args := make([]any, 0, len(ordered)*5+2)
	for i, k := range ordered {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString("(?,?,?,?,?)")
		args = append(args, k.Scope, k.ScopeID, k.Unit, k.WindowStart, k.WindowEnd)
	}
	args = append(args, QuotaReservationActive, now.UTC())
	var rows []struct {
		Scope       string
		ScopeID     uint
		Unit        string
		WindowStart int64
		WindowEnd   int64
		Total       int64
	}
	sqlStr := "SELECT qri.scope, qri.scope_id, qri.unit, qri.window_start, qri.window_end, COALESCE(SUM(qri.reserved_amount), 0) AS total " +
		"FROM quota_reservation_items AS qri JOIN quota_reservations AS qr ON qr.id = qri.reservation_id " +
		"WHERE (qri.scope, qri.scope_id, qri.unit, qri.window_start, qri.window_end) IN (" + sb.String() + ") " +
		"AND qr.status = ? AND qr.expires_at > ? " +
		"GROUP BY qri.scope, qri.scope_id, qri.unit, qri.window_start, qri.window_end"
	if err := s.db.WithContext(ctx).Raw(sqlStr, args...).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("sum active quota reserved batch: %w", err)
	}
	for _, r := range rows {
		out[QuotaBucketKey{
			Scope:       r.Scope,
			ScopeID:     r.ScopeID,
			Unit:        r.Unit,
			WindowStart: r.WindowStart,
			WindowEnd:   r.WindowEnd,
		}] = r.Total
	}
	return out, nil
}

// CreateQuotaReservation 写入预占主表并批量写入各桶明细；调用方负责事务边界。
func (s *Store) CreateQuotaReservation(ctx context.Context, res *QuotaReservation, items []QuotaReservationItem) error {
	if res == nil {
		return errors.New("create quota reservation: reservation must not be nil")
	}
	now := time.Now().UTC()
	if res.CreatedAt.IsZero() {
		res.CreatedAt = now
	}
	if res.UpdatedAt.IsZero() {
		res.UpdatedAt = res.CreatedAt
	}
	if !res.AdmittedAt.IsZero() {
		res.AdmittedAt = res.AdmittedAt.UTC()
	}
	if !res.ExpiresAt.IsZero() {
		res.ExpiresAt = res.ExpiresAt.UTC()
	}
	if err := s.db.WithContext(ctx).Create(res).Error; err != nil {
		return fmt.Errorf("create quota reservation: %w", err)
	}
	if len(items) == 0 {
		return nil
	}
	for i := range items {
		items[i].ReservationID = res.ID
	}
	if err := s.db.WithContext(ctx).Create(&items).Error; err != nil {
		return fmt.Errorf("create quota reservation items: %w", err)
	}
	return nil
}

// SettleQuotaReservation 把 active/expired 的预占结算为 settled，并写入 usage_id、settled_at，
// 再按桶键把 actual 写入各明细的 actual_amount（map 未给出的桶记 0）。
// 返回 false 表示该预占已处于 settled/released（或不存在），不做任何变更。
func (s *Store) SettleQuotaReservation(ctx context.Context, id uint, usageID string, actual map[QuotaBucketKey]int64, now time.Time) (bool, error) {
	now = now.UTC()
	res := s.db.WithContext(ctx).Model(&QuotaReservation{}).
		Where("id = ? AND status IN ?", id, []string{QuotaReservationActive, QuotaReservationExpired}).
		Updates(map[string]any{
			"status":     QuotaReservationSettled,
			"usage_id":   usageID,
			"settled_at": now,
			"updated_at": now,
		})
	if res.Error != nil {
		return false, fmt.Errorf("settle quota reservation: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	var items []QuotaReservationItem
	if err := s.db.WithContext(ctx).Where("reservation_id = ?", id).Find(&items).Error; err != nil {
		return false, fmt.Errorf("settle quota reservation: load items: %w", err)
	}
	for _, item := range items {
		if err := s.db.WithContext(ctx).Model(&QuotaReservationItem{}).
			Where("id = ?", item.ID).
			Update("actual_amount", actual[item.BucketKey()]).Error; err != nil {
			return false, fmt.Errorf("settle quota reservation item %d: %w", item.ID, err)
		}
	}
	return true, nil
}

// ReservationActuals 描述单个预占按桶结算的实际用量。
type ReservationActuals struct {
	ID     uint
	Actual map[QuotaBucketKey]int64
}

// SettleQuotaReservationsBatch 在调用方事务内批量结算预占：先以 SELECT ... FOR UPDATE 锁住并筛出
// active/expired 的预占 ID，再一条 UPDATE 迁移主表状态，最后按 actualAmount 值分组批量写入明细。
// 已 settled/released 或不存在的预占既不修改主表也不修改明细，且不出现在返回 map 中。
func (s *Store) SettleQuotaReservationsBatch(ctx context.Context, items []ReservationActuals, usageID string, now time.Time) (map[uint]bool, error) {
	out := make(map[uint]bool)
	actualByID := make(map[uint]map[QuotaBucketKey]int64, len(items))
	idList := make([]uint, 0, len(items))
	for _, item := range items {
		if item.ID == 0 {
			continue
		}
		if _, seen := actualByID[item.ID]; !seen {
			idList = append(idList, item.ID)
		}
		actualByID[item.ID] = item.Actual
	}
	if len(idList) == 0 {
		return out, nil
	}

	db := s.db.WithContext(ctx)
	var rows []QuotaReservation
	if err := db.Model(&QuotaReservation{}).Select("id, status").
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id IN ?", idList).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("lock quota reservations for settle: %w", err)
	}
	eligibleIDs := make([]uint, 0, len(rows))
	for _, r := range rows {
		if r.Status == QuotaReservationActive || r.Status == QuotaReservationExpired {
			eligibleIDs = append(eligibleIDs, r.ID)
		}
	}
	if len(eligibleIDs) == 0 {
		return out, nil
	}

	now = now.UTC()
	if err := db.Model(&QuotaReservation{}).
		Where("id IN ? AND status IN ?", eligibleIDs, []string{QuotaReservationActive, QuotaReservationExpired}).
		Updates(map[string]any{
			"status":     QuotaReservationSettled,
			"usage_id":   usageID,
			"settled_at": now,
			"updated_at": now,
		}).Error; err != nil {
		return nil, fmt.Errorf("settle quota reservations batch: %w", err)
	}
	for _, id := range eligibleIDs {
		out[id] = true
	}

	var itemRows []QuotaReservationItem
	if err := db.Where("reservation_id IN ?", eligibleIDs).Find(&itemRows).Error; err != nil {
		return nil, fmt.Errorf("settle quota reservations batch: load items: %w", err)
	}
	groups := make(map[int64][]uint)
	for _, itemRow := range itemRows {
		amount := actualByID[itemRow.ReservationID][itemRow.BucketKey()]
		groups[amount] = append(groups[amount], itemRow.ID)
	}
	amounts := make([]int64, 0, len(groups))
	for amount := range groups {
		amounts = append(amounts, amount)
	}
	sort.Slice(amounts, func(i, j int) bool { return amounts[i] < amounts[j] })
	for _, amount := range amounts {
		if err := db.Model(&QuotaReservationItem{}).
			Where("reservation_id IN ?", eligibleIDs).
			Where("id IN ?", groups[amount]).
			Update("actual_amount", amount).Error; err != nil {
			return nil, fmt.Errorf("update quota reservation items amount %d: %w", amount, err)
		}
	}
	return out, nil
}

// ReleaseQuotaReservation 把 active 预占退回为 released；非 active 或不存在返回 false。
func (s *Store) ReleaseQuotaReservation(ctx context.Context, id uint, now time.Time) (bool, error) {
	now = now.UTC()
	res := s.db.WithContext(ctx).Model(&QuotaReservation{}).
		Where("id = ? AND status = ?", id, QuotaReservationActive).
		Updates(map[string]any{
			"status":     QuotaReservationReleased,
			"updated_at": now,
		})
	if res.Error != nil {
		return false, fmt.Errorf("release quota reservation: %w", res.Error)
	}
	return res.RowsAffected > 0, nil
}

// RenewQuotaReservation 延长 active 预占的过期时间；非 active 或不存在返回 false。
func (s *Store) RenewQuotaReservation(ctx context.Context, id uint, expiresAt time.Time) (bool, error) {
	res := s.db.WithContext(ctx).Model(&QuotaReservation{}).
		Where("id = ? AND status = ?", id, QuotaReservationActive).
		Updates(map[string]any{
			"expires_at": expiresAt.UTC(),
			"updated_at": time.Now().UTC(),
		})
	if res.Error != nil {
		return false, fmt.Errorf("renew quota reservation: %w", res.Error)
	}
	return res.RowsAffected > 0, nil
}

// ExpireQuotaReservations 把 active 且 expires_at <= now 的预占扫描为 expired，返回迁移行数。
func (s *Store) ExpireQuotaReservations(ctx context.Context, now time.Time) (int64, error) {
	now = now.UTC()
	res := s.db.WithContext(ctx).Model(&QuotaReservation{}).
		Where("status = ? AND expires_at <= ?", QuotaReservationActive, now).
		Updates(map[string]any{
			"status":     QuotaReservationExpired,
			"updated_at": now,
		})
	if res.Error != nil {
		return 0, fmt.Errorf("expire quota reservations: %w", res.Error)
	}
	return res.RowsAffected, nil
}

// PruneQuotaLedger 清理保留期外的配额账本数据：
// 删除 window_end>0 且 window_end < bucketBefore（Unix 秒）的封闭窗口桶（开区间桶 window_end=0 保留）；
// 删除 updated_at < reservationBefore 的终态（settled/released/expired）预占及其全部明细。
// 终态预占按 quotaPruneBatchSize 分批，每批一个事务：既不拼无界 IN 变量列表，
// 也不让一条当前读锁住整周终态预占。
func (s *Store) PruneQuotaLedger(ctx context.Context, bucketBefore, reservationBefore time.Time) error {
	if err := s.db.WithContext(ctx).
		Where("window_end > 0 AND window_end < ?", bucketBefore.Unix()).
		Delete(&QuotaBucket{}).Error; err != nil {
		return fmt.Errorf("prune quota buckets: %w", err)
	}
	terminal := []string{QuotaReservationSettled, QuotaReservationReleased, QuotaReservationExpired}
	before := reservationBefore.UTC()
	for {
		batchDone := false
		if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// 当前读带 LIMIT，只锁本批主表行（MySQL 为 SELECT ... FOR UPDATE）：
			// 明细与主表按同一批 ID 删除，避免两步各自重新求值让并发的迟来结算把主表
			// 改成近期 updated_at 后留下「明细已删、主表仍存活」的不一致状态。
			var ids []uint
			if err := currentRead(tx.Model(&QuotaReservation{}).
				Where("status IN ? AND updated_at < ?", terminal, before).
				Order("id ASC").Limit(quotaPruneBatchSize)).
				Pluck("id", &ids).Error; err != nil {
				return fmt.Errorf("collect quota reservations to prune: %w", err)
			}
			if len(ids) == 0 {
				return nil
			}
			batchDone = true
			if err := tx.Where("reservation_id IN ?", ids).Delete(&QuotaReservationItem{}).Error; err != nil {
				return fmt.Errorf("prune quota reservation items: %w", err)
			}
			if err := tx.Where("id IN ?", ids).Delete(&QuotaReservation{}).Error; err != nil {
				return fmt.Errorf("prune quota reservations: %w", err)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("prune quota ledger: %w", err)
		}
		if !batchDone {
			return nil
		}
	}
}

// SumProviderModelTokensInWindow 统计某上游模型在 [from, to) 窗口中计入配额的 token 总量
// （to 为 nil 表示无上界）；用于模型日配额准入时累加已入账用量。
func (s *Store) SumProviderModelTokensInWindow(ctx context.Context, providerModelID uint, from time.Time, to *time.Time) (int64, error) {
	q := s.db.WithContext(ctx).Model(&LLMUsageLog{}).
		Where("provider_model_id = ?", providerModelID).
		Where("count_toward_quota = ?", true).
		Where("created_at >= ?", from.UTC())
	if to != nil {
		q = q.Where("created_at < ?", to.UTC())
	}
	var total int64
	if err := q.Select("COALESCE(SUM(total_tokens), 0)").Scan(&total).Error; err != nil {
		return 0, fmt.Errorf("sum provider model tokens in window: %w", err)
	}
	return total, nil
}
