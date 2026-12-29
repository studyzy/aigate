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

	"gorm.io/gorm/clause"
)

// AgentProfile 一个规范 Agent 名的图标配置；物理删除、全量替换，不做软删。
type AgentProfile struct {
	Name      string    `gorm:"size:64;primaryKey"` // 规范 agent 名（小写 token）
	Icon      string    `gorm:"type:text;not null"` // "" / builtin:<key> / data:image/png;base64,...
	UpdatedAt time.Time `gorm:"not null"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (AgentProfile) TableName() string { return "agent_profiles" }

// ListAgentProfiles 按 name 升序返回全部图标配置（空表返回非 nil 空切片）。
func (s *Store) ListAgentProfiles(ctx context.Context) ([]AgentProfile, error) {
	rows := make([]AgentProfile, 0)
	err := s.db.WithContext(ctx).Order("name asc").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list agent profiles: %w", err)
	}
	return rows, nil
}

// ReplaceAgentProfiles 在单个事务内全量替换图标配置：upsert 传入项、删除未传入的旧项。
func (s *Store) ReplaceAgentProfiles(ctx context.Context, items []AgentProfile) error {
	return s.WithTx(ctx, func(tx *Store) error {
		var existing []string
		if err := tx.db.Model(&AgentProfile{}).Pluck("name", &existing).Error; err != nil {
			return fmt.Errorf("list agent profile names: %w", err)
		}

		if len(items) > 0 {
			rows := make([]AgentProfile, len(items))
			copy(rows, items)
			now := time.Now().UTC()
			for i := range rows {
				rows[i].UpdatedAt = now
			}
			if err := tx.db.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "name"}},
				DoUpdates: clause.AssignmentColumns([]string{"icon", "updated_at"}),
			}).Create(&rows).Error; err != nil {
				return fmt.Errorf("upsert agent profiles: %w", err)
			}
		}

		keep := make(map[string]struct{}, len(items))
		for _, item := range items {
			keep[item.Name] = struct{}{}
		}
		var stale []string
		for _, name := range existing {
			if _, ok := keep[name]; !ok {
				stale = append(stale, name)
			}
		}
		if len(stale) > 0 {
			if err := tx.db.Where("name IN ?", stale).Delete(&AgentProfile{}).Error; err != nil {
				return fmt.Errorf("delete stale agent profiles: %w", err)
			}
		}
		return nil
	})
}
