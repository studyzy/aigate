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

// 管理助手审批的非管理员决策 CAS：自动审查/完全放行/系统（超时、取消）把 pending 审批迁移到
// approved/denied/expired/cancelled，并写入风险分、风险等级、脱敏理由与决策时间。
// 状态迁移只认 pending，靠条件 UPDATE 保证并发决策最多一个成功。

package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ResolveAssistantApproval 把归属 runID 的 pending 审批条件迁移到目标状态：
//   - status 仅允许 approved / denied / expired / cancelled；
//   - decidedBy 仅允许 auto_review / full_auto / system（管理员决策走 DecideAssistantApproval）；
//   - riskScore 必须在 0–100；riskLevel 截断到 16 字符，reason 截断到 512 字符（调用方负责脱敏）；
//   - 目标状态为终态（非 approved）时清空 arguments_enc；approved 保留密文供执行器使用。
//
// 未命中时：行不存在 → ErrAssistantNotFound；行存在但 run_id 不符或已非 pending/已终止 →
// ErrAssistantConflict（条件 UPDATE 保证并发最多一个成功）。
func (s *Store) ResolveAssistantApproval(ctx context.Context, id, runID, status, decidedBy string, riskScore int, riskLevel, reason string, now time.Time) (*AssistantApproval, error) {
	id = strings.TrimSpace(id)
	runID = strings.TrimSpace(runID)
	if id == "" || runID == "" {
		return nil, invalidInput("assistant approval id and run id are required")
	}
	switch status {
	case AssistantApprovalStatusApproved, AssistantApprovalStatusDenied,
		AssistantApprovalStatusExpired, AssistantApprovalStatusCancelled:
	default:
		return nil, invalidInput("invalid assistant approval target status %q", status)
	}
	switch decidedBy {
	case AssistantDecidedByAutoReview, AssistantDecidedByFullAuto, AssistantDecidedBySystem:
	default:
		return nil, invalidInput("invalid assistant approval decided_by %q", decidedBy)
	}
	// system 只能拒绝/过期/取消，不能签发出可执行授权（approved 仅由 auto_review/full_auto 产出）。
	if status == AssistantApprovalStatusApproved && decidedBy == AssistantDecidedBySystem {
		return nil, invalidInput("assistant approval cannot be approved by system")
	}
	if riskScore < 0 || riskScore > 100 {
		return nil, invalidInput("assistant approval risk score %d out of range", riskScore)
	}
	now = now.UTC()
	updates := map[string]any{
		"status":     status,
		"decided_by": decidedBy,
		"decided_at": now,
		"risk_score": riskScore,
		"risk_level": truncateNotificationRunes(riskLevel, 16),
		"reason":     truncateNotificationRunes(reason, 512),
	}
	if status != AssistantApprovalStatusApproved {
		updates["arguments_enc"] = ""
	}
	res := s.db.WithContext(ctx).Model(&AssistantApproval{}).
		Where("id = ? AND run_id = ? AND status = ?", id, runID, AssistantApprovalStatusPending).
		Updates(updates)
	if res.Error != nil {
		return nil, fmt.Errorf("resolve assistant approval: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		if _, err := getAssistantApprovalByID(s.db.WithContext(ctx), id); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, ErrAssistantNotFound
			}
			return nil, fmt.Errorf("resolve assistant approval: load: %w", err)
		}
		return nil, ErrAssistantConflict
	}
	row, err := getAssistantApprovalByID(s.db.WithContext(ctx), id)
	if err != nil {
		return nil, fmt.Errorf("resolve assistant approval: load: %w", err)
	}
	return row, nil
}
