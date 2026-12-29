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

// 管理助手资源上限与活跃运行计数：按租约未过期的活跃状态（running/waiting_approval）统计
// 每管理员与全站并发运行数，供运行时执行「每管理员 ≤2、全站 ≤16 运行、每管理员 ≤200 会话」。

package model

import (
	"context"
	"fmt"
	"time"
)

// 管理助手并发运行上限（设计 §6.10）。
const (
	// AssistantMaxActiveRunsPerAdmin 是每管理员同时活跃运行上限。
	AssistantMaxActiveRunsPerAdmin int64 = 2
	// AssistantMaxActiveRunsGlobal 是全站同时活跃运行上限。
	AssistantMaxActiveRunsGlobal int64 = 16
	// AssistantMaxSessionsPerAdmin 是每管理员未软删会话上限。
	AssistantMaxSessionsPerAdmin int64 = 200
)

// AssistantActiveRunCounts 是一次活跃运行统计结果。
type AssistantActiveRunCounts struct {
	Admin  int64
	Global int64
}

// CountActiveAssistantRuns 统计当前活跃（running/waiting_approval）且租约尚未过期的运行数：
// Admin 为指定管理员的运行数，Global 为全站运行数。租约已过期的死运行不计入（等待回收）。
func (s *Store) CountActiveAssistantRuns(ctx context.Context, adminID uint, now time.Time) (AssistantActiveRunCounts, error) {
	if s == nil || s.db == nil {
		return AssistantActiveRunCounts{}, fmt.Errorf("count active assistant runs: store is nil")
	}
	now = now.UTC()
	var counts AssistantActiveRunCounts
	if err := s.db.WithContext(ctx).Model(&AssistantRun{}).
		Where("status IN ? AND lease_until IS NOT NULL AND lease_until > ?", assistantActiveRunStatuses, now).
		Count(&counts.Global).Error; err != nil {
		return AssistantActiveRunCounts{}, fmt.Errorf("count global active assistant runs: %w", err)
	}
	if err := s.db.WithContext(ctx).Model(&AssistantRun{}).
		Where("admin_user_id = ? AND status IN ? AND lease_until IS NOT NULL AND lease_until > ?", adminID, assistantActiveRunStatuses, now).
		Count(&counts.Admin).Error; err != nil {
		return AssistantActiveRunCounts{}, fmt.Errorf("count admin active assistant runs: %w", err)
	}
	return counts, nil
}
