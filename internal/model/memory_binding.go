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
)

// MemoryBinding 是一条 AIGate API Key 到 Memory Core 身份的映射：MemoryUserID 对应 Core 的
// user_id，TeamID/AgentID/TaskID 对应同名隔离标识，TaskID 可空；Enabled 为 false 时该 key
// 不注入、不回流。
//
// APIKeyID 是业务唯一键，且唯一索引包含软删哨兵列，软删除后可重新创建同一 API Key 的绑定。
//
// Enabled 字段刻意不给 gorm default 标签：带 default 的零值会被 GORM 的 INSERT 替换成
// 列默认值，显式 enabled=false 会被静默改回 true（同 AgentContextPolicy）。
type MemoryBinding struct {
	ID           uint           `gorm:"primaryKey"`
	APIKeyID     uint           `gorm:"not null;uniqueIndex:uk_memory_bindings_api_key,priority:1"`
	MemoryUserID string         `gorm:"size:128;not null;default:''"`
	TeamID       string         `gorm:"size:128;not null;default:''"`
	AgentID      string         `gorm:"size:128;not null;default:''"`
	TaskID       string         `gorm:"size:128;not null;default:''"`
	Enabled      bool           `gorm:"not null"`
	CreatedAt    time.Time      `gorm:"not null"`
	UpdatedAt    time.Time      `gorm:"not null"`
	DeletedAt    gorm.DeletedAt `gorm:"not null;default:'1970-01-01 00:00:00';zerovalue:1970-01-01 00:00:00;uniqueIndex:uk_memory_bindings_api_key,priority:2"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (MemoryBinding) TableName() string { return "memory_bindings" }

// CreateMemoryBinding 创建绑定（同一 api_key_id 的活动行重复时返回唯一键冲突，调用方用 IsDuplicated 判定）。
func (s *Store) CreateMemoryBinding(ctx context.Context, row *MemoryBinding) error {
	if err := s.db.WithContext(ctx).Create(row).Error; err != nil {
		return fmt.Errorf("create memory binding: %w", err)
	}
	return nil
}

// GetMemoryBinding 按 ID 查询绑定（不存在或已软删时返回 gorm.ErrRecordNotFound，可用 IsNotFound 判定）。
func (s *Store) GetMemoryBinding(ctx context.Context, id uint) (*MemoryBinding, error) {
	var row MemoryBinding
	if err := s.db.WithContext(ctx).First(&row, id).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

// ListMemoryBindings 列出全部未软删绑定（按 ID 升序）；无数据时返回空切片。
func (s *Store) ListMemoryBindings(ctx context.Context) ([]MemoryBinding, error) {
	var rows []MemoryBinding
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list memory bindings: %w", err)
	}
	return rows, nil
}

// UpdateMemoryBinding 按字段局部更新绑定并返回更新后的实体。
// 走 map 更新，显式零值（enabled=false）不会被当作「未设置」。
func (s *Store) UpdateMemoryBinding(ctx context.Context, id uint, fields map[string]any) (*MemoryBinding, error) {
	if len(fields) > 0 {
		if err := s.db.WithContext(ctx).Model(&MemoryBinding{}).Where("id = ?", id).Updates(fields).Error; err != nil {
			return nil, fmt.Errorf("update memory binding: %w", err)
		}
	}
	return s.GetMemoryBinding(ctx, id)
}

// DeleteMemoryBinding 软删绑定（唯一键含 deleted_at，软删后可重新创建同一 api_key_id 的绑定）。
func (s *Store) DeleteMemoryBinding(ctx context.Context, id uint) error {
	if err := s.db.WithContext(ctx).Delete(&MemoryBinding{}, id).Error; err != nil {
		return fmt.Errorf("delete memory binding: %w", err)
	}
	return nil
}
