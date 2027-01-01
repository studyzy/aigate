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
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// MemoryUserMappingPending 表示映射处于待开通/退避中状态。
	MemoryUserMappingPending = "pending"
	// MemoryUserMappingActive 表示映射已开通完成并可用于数据面注入/回流。
	MemoryUserMappingActive = "active"
	// MemoryUserMappingFailed 表示映射开通遇到 4xx 等永久失败，按退避时间低频重试。
	MemoryUserMappingFailed = "failed"
)

// MemoryUserMapping 是 AIGate 用户到 Memory Core 个人身份的映射，同时承载跨实例开通租约。
//
// UserID 对应 users.id（不可变），与软删哨兵 DeletedAt 组成联合唯一键，软删后可重建。
// MemoryUserID 在 pending 占位行初始为空串，因此刻意不加唯一索引，避免多个占位行互相冲突。
// LeaseUntil / NextRetryAt 的比较值一律由调用方传 UTC 时间，不与 SQL NOW() 混用。
type MemoryUserMapping struct {
	ID           uint   `gorm:"primaryKey"`
	UserID       uint   `gorm:"not null;uniqueIndex:uk_memory_user_mappings_user,priority:1"`
	MemoryUserID string `gorm:"size:128;not null;default:''"`
	TeamID       string `gorm:"size:128;not null;default:''"`
	AgentID      string `gorm:"size:128;not null;default:''"`
	UserKeyEnc   string `gorm:"type:text;not null"`
	Status       string `gorm:"size:16;not null;default:'pending';index"`
	LeaseUntil   *time.Time
	LeaseToken   string `gorm:"size:64;not null;default:''"`
	NextRetryAt  *time.Time
	LastError    string         `gorm:"size:512;not null;default:''"`
	RetryCount   int            `gorm:"not null;default:0"`
	CreatedAt    time.Time      `gorm:"not null"`
	UpdatedAt    time.Time      `gorm:"not null"`
	DeletedAt    gorm.DeletedAt `gorm:"not null;default:'1970-01-01 00:00:00';zerovalue:1970-01-01 00:00:00;uniqueIndex:uk_memory_user_mappings_user,priority:2"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (MemoryUserMapping) TableName() string { return "memory_user_mappings" }

// GetMemoryUserMappingByUserID 按 AIGate user_id 查询未软删映射（不存在时返回 gorm.ErrRecordNotFound）。
func (s *Store) GetMemoryUserMappingByUserID(ctx context.Context, userID uint) (*MemoryUserMapping, error) {
	var row MemoryUserMapping
	if err := s.db.WithContext(ctx).Where("user_id = ?", userID).First(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

// AcquireMemoryUserMappingLease 原子抢占指定用户的开通租约，返回是否抢到。
//
// 先以 OnConflict DoNothing 插入 pending 占位行（RowsAffected==1 即抢到）；
// 行已存在时执行一次条件 UPDATE：要求未软删、status != 'active'、退避时间已到且租约已过期。
// now 取 Go 侧 UTC 时间，用于比较 lease_until / next_retry_at 与写入 updated_at，不使用 SQL NOW()。
func (s *Store) AcquireMemoryUserMappingLease(ctx context.Context, userID uint, token string, leaseUntil time.Time, nextRetry *time.Time) (bool, error) {
	now := time.Now().UTC()
	row := MemoryUserMapping{
		UserID:      userID,
		Status:      MemoryUserMappingPending,
		LeaseUntil:  &leaseUntil,
		NextRetryAt: nextRetry,
		LeaseToken:  token,
	}
	insertRes := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if insertRes.Error != nil {
		return false, fmt.Errorf("insert memory user mapping lease: %w", insertRes.Error)
	}
	if insertRes.RowsAffected == 1 {
		return true, nil
	}

	res := s.db.WithContext(ctx).Model(&MemoryUserMapping{}).
		Where("user_id = ? AND deleted_at = ? AND status <> ?", userID, deletedAtSentinel, MemoryUserMappingActive).
		Where("(next_retry_at IS NULL OR next_retry_at <= ?)", now).
		Where("(lease_until IS NULL OR lease_until < ?)", now).
		Updates(map[string]any{
			"lease_token": token,
			"lease_until": leaseUntil,
			"updated_at":  now,
		})
	if res.Error != nil {
		return false, fmt.Errorf("acquire memory user mapping lease: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// UpdateMemoryUserMappingByLease 以 lease_token fencing 局部更新映射：
// 仅当行未软删、lease_token 匹配且 status != 'active' 时写入 fields（snake_case 列名 map，可写零值/NULL），
// 自动刷新 updated_at，返回是否实际更新到行。
func (s *Store) UpdateMemoryUserMappingByLease(ctx context.Context, userID uint, leaseToken string, fields map[string]any) (bool, error) {
	updates := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		updates[k] = v
	}
	updates["updated_at"] = time.Now().UTC()

	res := s.db.WithContext(ctx).Model(&MemoryUserMapping{}).
		Where("user_id = ? AND lease_token = ? AND status <> ? AND deleted_at = ?",
			userID, leaseToken, MemoryUserMappingActive, deletedAtSentinel).
		Updates(updates)
	if res.Error != nil {
		return false, fmt.Errorf("update memory user mapping by lease: %w", res.Error)
	}
	return res.RowsAffected > 0, nil
}

// ListActiveMemoryUserMappings 列出可参与数据面注入/回流的映射：
// status='active'、team_id/agent_id 非空，且属主 users 行未软删且 enabled=true（按 ID 升序）。
func (s *Store) ListActiveMemoryUserMappings(ctx context.Context) ([]MemoryUserMapping, error) {
	var rows []MemoryUserMapping
	owners := s.db.Model(&User{}).Select("id").
		Where("enabled = ? AND deleted_at = ?", true, deletedAtSentinel)
	if err := s.db.WithContext(ctx).
		Where("status = ? AND team_id <> '' AND agent_id <> ''", MemoryUserMappingActive).
		Where("user_id IN (?)", owners).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list active memory user mappings: %w", err)
	}
	return rows, nil
}

// ListDueMemoryUserMappingUserIDs 列出未软删且到达重试时间的用户 ID：
// status 为 pending/failed，next_retry_at 为空（开通中崩溃遗留占位行）或 <= now，
// 且未持有未过期租约（lease_until 为空或 < now）；
// 按 next_retry_at 升序（NULL 在前）、同值按 id 升序排列，最多返回 limit 条；now 由调用方传入 UTC 时间。
func (s *Store) ListDueMemoryUserMappingUserIDs(ctx context.Context, now time.Time, limit int) ([]uint, error) {
	if limit <= 0 {
		return nil, nil
	}
	ids := make([]uint, 0)
	if err := s.db.WithContext(ctx).Model(&MemoryUserMapping{}).
		Where("deleted_at = ? AND status IN ?",
			deletedAtSentinel, []string{MemoryUserMappingPending, MemoryUserMappingFailed}).
		Where("(next_retry_at IS NULL OR next_retry_at <= ?)", now).
		Where("(lease_until IS NULL OR lease_until < ?)", now).
		Order("next_retry_at ASC").
		Order("id ASC").
		Limit(limit).
		Pluck("user_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list due memory user mapping user IDs: %w", err)
	}
	return ids, nil
}
