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
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Turn 是轮次实体表：以 64 位十六进制的 turn_key 为主键，保存轮次来源（header/inferred）、
// 请求头原始 turn_id、归属快照（session_key/api_key_id/user_id/group_id）、Agent 与首末活动时间。
// 轮次在首次写入用量账本时创建（与用量行同事务），非空元数据首次写入即固定，空字段只补不改。
// 本轮只写不读，不回填历史行。
type Turn struct {
	TurnKey    string    `gorm:"size:64;primaryKey"`
	TurnSource string    `gorm:"size:16;not null;default:''"`
	TurnID     string    `gorm:"size:191;not null;default:''"`
	SessionKey string    `gorm:"size:64;not null;default:'';index"`
	APIKeyID   uint      `gorm:"not null;default:0;index"`
	UserID     uint      `gorm:"not null;default:0;index"`
	GroupID    uint      `gorm:"not null;default:0;index"`
	Agent      string    `gorm:"size:64;not null;default:''"`
	CreatedAt  time.Time `gorm:"not null"`
	LastSeenAt time.Time `gorm:"not null;index"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (Turn) TableName() string { return "turns" }

// GetTurn 按 turn_key 读取轮次实体；不存在返回 false, nil。
func (s *Store) GetTurn(ctx context.Context, turnKey string) (Turn, bool, error) {
	var row Turn
	err := s.db.WithContext(ctx).Where("turn_key = ?", turnKey).First(&row).Error
	if err == nil {
		return row, true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Turn{}, false, nil
	}
	return Turn{}, false, fmt.Errorf("get turn: %w", err)
}

// UpsertTurnFromUsage 以一条用量行幂等创建/更新轮次实体（在同一事务内调用）。
// 存在时只补空字段，created_at 取更早值、last_seen_at 取更晚值。
func (s *Store) UpsertTurnFromUsage(ctx context.Context, entry *LLMUsageLog) error {
	if entry == nil || entry.TurnKey == "" {
		return nil
	}
	now := time.Now().UTC()
	created := entry.CreatedAt
	if created.IsZero() {
		created = now
	}
	lastSeen := entry.CreatedAt
	if lastSeen.IsZero() {
		lastSeen = now
	}
	row := Turn{
		TurnKey:    entry.TurnKey,
		TurnSource: entry.TurnSource,
		TurnID:     entry.TurnID,
		SessionKey: entry.SessionKey,
		APIKeyID:   entry.APIKeyID,
		UserID:     entry.UserID,
		GroupID:    entry.GroupID,
		Agent:      entry.Agent,
		CreatedAt:  created,
		LastSeenAt: lastSeen,
	}
	row.CreatedAt = s.pgTime(row.CreatedAt)
	row.LastSeenAt = s.pgTime(row.LastSeenAt)
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "turn_key"}},
		DoUpdates: clause.Assignments(map[string]any{
			// ON CONFLICT DO UPDATE 的目标列在 PostgreSQL 上必须带表名限定，否则与 excluded 歧义。
			"turn_source":  gorm.Expr("CASE WHEN turns.turn_source = '' THEN ? ELSE turns.turn_source END", row.TurnSource),
			"turn_id":      gorm.Expr("CASE WHEN turns.turn_id = '' THEN ? ELSE turns.turn_id END", row.TurnID),
			"session_key":  gorm.Expr("CASE WHEN turns.session_key = '' THEN ? ELSE turns.session_key END", row.SessionKey),
			"api_key_id":   gorm.Expr("CASE WHEN turns.api_key_id = 0 THEN ? ELSE turns.api_key_id END", row.APIKeyID),
			"user_id":      gorm.Expr("CASE WHEN turns.user_id = 0 THEN ? ELSE turns.user_id END", row.UserID),
			"group_id":     gorm.Expr("CASE WHEN turns.group_id = 0 THEN ? ELSE turns.group_id END", row.GroupID),
			"agent":        gorm.Expr("CASE WHEN turns.agent = '' THEN ? ELSE turns.agent END", row.Agent),
			"created_at":   gorm.Expr("CASE WHEN turns.created_at > ? THEN ? ELSE turns.created_at END", row.CreatedAt, row.CreatedAt),
			"last_seen_at": gorm.Expr("CASE WHEN turns.last_seen_at < ? THEN ? ELSE turns.last_seen_at END", row.LastSeenAt, row.LastSeenAt),
		}),
	}).Create(&row).Error
	if err != nil {
		return fmt.Errorf("upsert turn: %w", err)
	}
	return nil
}
