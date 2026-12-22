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

// AdminAuditLog 是一条仅追加的管理操作审计记录。
// ActorUsername 与 ResourceName 是动作发生时的快照，后续改名或删除不影响历史记录。
// 禁止加 gorm.DeletedAt：审计行只增不删，应用层不提供更新/删除接口。
type AdminAuditLog struct {
	ID            uint      `gorm:"primaryKey"`
	CreatedAt     time.Time `gorm:"not null;index:idx_admin_audit_logs_created_at"`
	ActorID       uint      `gorm:"not null;default:0;index:idx_admin_audit_logs_actor_id"`
	ActorUsername string    `gorm:"size:191;not null;default:''"`
	Action        string    `gorm:"size:32;not null;default:''"`
	ResourceType  string    `gorm:"size:64;not null;default:'';index:idx_admin_audit_logs_resource,priority:1"`
	ResourceID    uint      `gorm:"not null;default:0;index:idx_admin_audit_logs_resource,priority:2"`
	ResourceName  string    `gorm:"size:255;not null;default:''"`
	ChangesJSON   string    `gorm:"column:changes_json;type:text;not null"`
	Method        string    `gorm:"size:16;not null;default:''"`
	Path          string    `gorm:"size:255;not null;default:''"`
	StatusCode    int       `gorm:"not null;default:0"`
	ClientIP      string    `gorm:"size:64;not null;default:''"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (AdminAuditLog) TableName() string { return "admin_audit_logs" }

// AdminAuditLogFilter 是审计记录列表的过滤与分页条件。
// 零值字段表示不过滤；Start/End 是半开区间 [Start, End)，End 不含。
type AdminAuditLogFilter struct {
	ActorID        uint
	Action         string
	ResourceType   string
	ResourceID     uint
	Start, End     *time.Time
	Page, PageSize int
}

// CreateAdminAuditLog 追加一条审计记录；CreatedAt 为零值时回填为当前 UTC 时间。
func (s *Store) CreateAdminAuditLog(ctx context.Context, log *AdminAuditLog) error {
	if log.CreatedAt.IsZero() {
		log.CreatedAt = time.Now().UTC()
	}
	if err := s.db.WithContext(ctx).Create(log).Error; err != nil {
		return fmt.Errorf("create admin audit log: %w", err)
	}
	return nil
}

// ListAdminAuditLogs 按条件分页查询审计记录（按 created_at DESC, id DESC 排序，返回总数）。
// Page<1 视为 1，PageSize<=0 视为 50，超过 500 截断为 500；无数据时返回空切片而非 nil。
func (s *Store) ListAdminAuditLogs(ctx context.Context, f AdminAuditLogFilter) ([]AdminAuditLog, int64, error) {
	page, pageSize := f.Page, f.PageSize
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 50
	} else if pageSize > 500 {
		pageSize = 500
	}

	base := s.db.WithContext(ctx).Model(&AdminAuditLog{})
	if f.ActorID != 0 {
		base = base.Where("actor_id = ?", f.ActorID)
	}
	if f.Action != "" {
		base = base.Where("action = ?", f.Action)
	}
	if f.ResourceType != "" {
		base = base.Where("resource_type = ?", f.ResourceType)
	}
	if f.ResourceID != 0 {
		base = base.Where("resource_id = ?", f.ResourceID)
	}
	if f.Start != nil {
		base = base.Where("created_at >= ?", f.Start.UTC())
	}
	if f.End != nil {
		base = base.Where("created_at < ?", f.End.UTC())
	}

	// Count 用 clone，避免改写随后 Find 所用的查询。
	var total int64
	if err := base.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count admin audit logs: %w", err)
	}
	rows := make([]AdminAuditLog, 0)
	if err := base.Order("created_at DESC, id DESC").
		Offset((page - 1) * pageSize).Limit(pageSize).
		Find(&rows).Error; err != nil {
		return nil, 0, fmt.Errorf("list admin audit logs: %w", err)
	}
	return rows, total, nil
}
