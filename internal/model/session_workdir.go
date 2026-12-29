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

// SessionWorkdir 会话级工作目录记忆：以 session_key 为主键，首次抽到的目录即固定。
type SessionWorkdir struct {
	SessionKey string    `gorm:"size:64;primaryKey"`
	WorkDir    string    `gorm:"size:512;not null;default:''"`
	Agent      string    `gorm:"size:64;not null;default:''"`
	CreatedAt  time.Time `gorm:"not null"`
	UpdatedAt  time.Time `gorm:"not null"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (SessionWorkdir) TableName() string { return "session_workdirs" }

// GetSessionWorkdir 按 session_key 读取会话工作目录；不存在返回 false, nil。
func (s *Store) GetSessionWorkdir(ctx context.Context, sessionKey string) (SessionWorkdir, bool, error) {
	var row SessionWorkdir
	err := s.db.WithContext(ctx).Where("session_key = ?", sessionKey).First(&row).Error
	if err == nil {
		return row, true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return SessionWorkdir{}, false, nil
	}
	return SessionWorkdir{}, false, fmt.Errorf("get session workdir: %w", err)
}

// CreateSessionWorkdirIfAbsent 幂等写入会话工作目录（主键冲突时静默跳过），返回本次是否新建；
// sessionKey 或 workDir 为空时不写入，返回 false, nil。
func (s *Store) CreateSessionWorkdirIfAbsent(ctx context.Context, row SessionWorkdir) (bool, error) {
	if row.SessionKey == "" || row.WorkDir == "" {
		return false, nil
	}
	now := time.Now().UTC()
	if row.CreatedAt.IsZero() {
		row.CreatedAt = now
	}
	if row.UpdatedAt.IsZero() {
		row.UpdatedAt = now
	}
	res := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if res.Error != nil {
		return false, fmt.Errorf("create session workdir: %w", res.Error)
	}
	return res.RowsAffected > 0, nil
}

// BackfillUsageWorkDir 把指定会话此前 work_dir 为空的用量行回填为该目录；其它会话与已有目录的行不变。
func (s *Store) BackfillUsageWorkDir(ctx context.Context, sessionKey, workDir string) error {
	if sessionKey == "" || workDir == "" {
		return nil
	}
	err := s.db.WithContext(ctx).Model(&LLMUsageLog{}).
		Where("session_key = ? AND work_dir = ?", sessionKey, "").
		Update("work_dir", workDir).Error
	if err != nil {
		return fmt.Errorf("backfill usage work_dir: %w", err)
	}
	return nil
}
