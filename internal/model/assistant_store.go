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

// 管理助手存储层：会话/运行/事件/审批的 CAS 状态机与清理循环。
//
// 状态迁移一律使用条件 UPDATE（owner 条件写在 SQL WHERE 中）并以 RowsAffected 判定成败，
// 返回稳定哨兵（ErrAssistantNotFound / ErrAssistantConflict / ErrAssistantRunActive），
// 供 HTTP 层映射 404/409；时间统一按 UTC 写入与比较，SQL 写法保持 SQLite/MySQL 一致。
//
// owner 过滤约定：仅带 adminID 参数的方法在 SQL 中按 admin_user_id 做行级过滤，越权与
// 不存在同样返回 ErrAssistantNotFound（会话 CRUD/列表与状态更新、GetActiveAssistantRun、
// RequestAssistantRunCancel、ListAssistantSessionEvents、ListAssistantSessionRuns、GetAssistantApproval、
// ListAssistantSessionApprovals、DecideAssistantApproval）。
// 其余方法不含 adminID 参数，不做 owner 过滤，按其作用域分为三类：
//   - runID/sessionID 维度的运行/事件/审批方法（RenewAssistantRunLease、FinishAssistantRun、
//     GetAssistantRunCancelRequested、AppendAssistantSessionEvent、AppendAssistantRunEvent、
//     ListAssistantRunEvents、ClaimAssistantApproval、FinishAssistantApproval、
//     CancelRunApprovals）：由调用方（service 层、运行持有实例或执行器）在调用前完成 owner
//     校验与归属确认，数据层只保证按 runID/sessionID 的状态机不变量；
//   - CreateAssistantApproval：owner 取自记录本身的 AdminUserID 字段，调用方负责填入正确的归属；
//   - AbortStaleAssistantRuns、ExpireAssistantApprovals、CleanupAssistant：全站后台清理，
//     按租约过期/过期时间/保留期跨管理员操作，不按 owner 过滤。

package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 管理助手存储层哨兵错误（errors.Is 判定）。
var (
	// ErrAssistantNotFound 表示助手资源不存在或不属于当前管理员（调用方映射 404）。
	ErrAssistantNotFound = errors.New("assistant resource not found")
	// ErrAssistantConflict 表示 CAS 状态迁移未命中（已非等待状态/已过期/重复 ID），调用方映射 409。
	ErrAssistantConflict = errors.New("assistant state conflict")
	// ErrAssistantRunActive 表示同一会话已有活跃运行（租约未过期），调用方映射 409。
	ErrAssistantRunActive = errors.New("assistant run already active")
	// ErrRunActive 是简报中的短名别名，等价于 ErrAssistantRunActive（保留以兼容消费方命名）。
	ErrRunActive = ErrAssistantRunActive
)

// CreateAssistantSession 创建会话：ID 由调用方生成（随机），状态默认 "{}"，
// 标题按列宽截断（≤191 字符），模式必须为 manual/auto_review/full_auto（空串按 manual）。
// 主键冲突映射为 ErrAssistantConflict。
func (s *Store) CreateAssistantSession(ctx context.Context, adminID uint, title, mode, id string) (*AssistantSession, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, invalidInput("assistant session id is required")
	}
	if adminID == 0 {
		return nil, invalidInput("assistant session admin user id is required")
	}
	if mode == "" {
		mode = AssistantModeManual
	}
	if _, ok := assistantSessionModes[mode]; !ok {
		return nil, invalidInput("invalid assistant session mode %q", mode)
	}
	now := time.Now().UTC()
	row := &AssistantSession{
		ID:          id,
		AdminUserID: adminID,
		Title:       truncateNotificationRunes(title, 191),
		Mode:        mode,
		State:       "{}",
		ActiveRunID: "",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.db.WithContext(ctx).Create(row).Error; err != nil {
		if IsDuplicated(err) {
			return nil, fmt.Errorf("create assistant session: %w: %w", ErrAssistantConflict, err)
		}
		return nil, fmt.Errorf("create assistant session: %w", err)
	}
	return row, nil
}

// GetAssistantSession 读取当前管理员的未软删会话；不存在或属于他人返回 ErrAssistantNotFound。
func (s *Store) GetAssistantSession(ctx context.Context, adminID uint, id string) (*AssistantSession, error) {
	var row AssistantSession
	if err := s.db.WithContext(ctx).
		Where("id = ? AND admin_user_id = ?", id, adminID).
		First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrAssistantNotFound
		}
		return nil, fmt.Errorf("get assistant session: %w", err)
	}
	return &row, nil
}

// ListAssistantSessions 按 updated_at 倒序分页列出当前管理员的未软删会话。
// limit<=0 按 50 处理，上限 500；offset<0 按 0 处理；无数据返回空切片。
func (s *Store) ListAssistantSessions(ctx context.Context, adminID uint, limit, offset int) ([]AssistantSession, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	rows := make([]AssistantSession, 0)
	if err := s.db.WithContext(ctx).
		Where("admin_user_id = ?", adminID).
		Order("updated_at DESC, id ASC").
		Limit(limit).Offset(offset).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list assistant sessions: %w", err)
	}
	return rows, nil
}

// CountAssistantSessions 统计当前管理员未软删的会话数（不含已软删记录）。
func (s *Store) CountAssistantSessions(ctx context.Context, adminID uint) (int64, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("count assistant sessions: store is nil")
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&AssistantSession{}).
		Where("admin_user_id = ?", adminID).
		Count(&count).Error; err != nil {
		return 0, fmt.Errorf("count assistant sessions: %w", err)
	}
	return count, nil
}

// UpdateAssistantSession 按 owner 局部更新标题/模式（nil 字段不改）并刷新 updated_at，
// 返回更新后的会话；不存在/非本人返回 ErrAssistantNotFound，非法模式返回校验错误。
func (s *Store) UpdateAssistantSession(ctx context.Context, adminID uint, id string, title, mode *string) (*AssistantSession, error) {
	updates := map[string]any{"updated_at": time.Now().UTC()}
	if title != nil {
		updates["title"] = truncateNotificationRunes(*title, 191)
	}
	if mode != nil {
		if _, ok := assistantSessionModes[*mode]; !ok {
			return nil, invalidInput("invalid assistant session mode %q", *mode)
		}
		updates["mode"] = *mode
	}
	if err := s.db.WithContext(ctx).Model(&AssistantSession{}).
		Where("id = ? AND admin_user_id = ?", id, adminID).
		Updates(updates).Error; err != nil {
		return nil, fmt.Errorf("update assistant session: %w", err)
	}
	return s.GetAssistantSession(ctx, adminID, id)
}

// UpdateAssistantSessionState 按 owner 写入脱敏后的会话状态 JSON 并刷新 updated_at；
// 空状态按 "{}" 落库（列非空）。不存在/非本人返回 ErrAssistantNotFound。
func (s *Store) UpdateAssistantSessionState(ctx context.Context, adminID uint, id string, state []byte) error {
	value := string(state)
	if value == "" {
		value = "{}"
	}
	res := s.db.WithContext(ctx).Model(&AssistantSession{}).
		Where("id = ? AND admin_user_id = ?", id, adminID).
		Updates(map[string]any{"state": value, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return fmt.Errorf("update assistant session state: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		// MySQL 相同值更新可能报告 0 行，需用 owner 查询确认是否存在。
		if _, err := s.GetAssistantSession(ctx, adminID, id); err != nil {
			return err
		}
	}
	return nil
}

// DeleteAssistantSession 删除会话：在同一事务内中止活跃运行、取消其待执行审批、清空
// active_run_id 并对会话置软删；不存在/非本人返回 ErrAssistantNotFound。
func (s *Store) DeleteAssistantSession(ctx context.Context, adminID uint, id string) error {
	now := time.Now().UTC()
	return s.WithTx(ctx, func(tx *Store) error {
		q := tx.db.WithContext(ctx)
		var sess AssistantSession
		if err := currentRead(q).
			Where("id = ? AND admin_user_id = ?", id, adminID).
			First(&sess).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrAssistantNotFound
			}
			return fmt.Errorf("delete assistant session: load session: %w", err)
		}
		if sess.ActiveRunID != "" {
			if _, err := abortRunTx(q, sess.ActiveRunID, now, AssistantErrorCodeSessionDeleted, "session deleted"); err != nil {
				return err
			}
			if err := abortRunApprovalsTx(q, sess.ActiveRunID, now, false); err != nil {
				return err
			}
		}
		if err := q.Model(&AssistantSession{}).
			Where("id = ? AND admin_user_id = ?", id, adminID).
			Updates(map[string]any{"active_run_id": "", "updated_at": now}).Error; err != nil {
			return fmt.Errorf("delete assistant session: release active run: %w", err)
		}
		res := q.Where("id = ? AND admin_user_id = ?", id, adminID).Delete(&AssistantSession{})
		if res.Error != nil {
			return fmt.Errorf("delete assistant session: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return ErrAssistantNotFound
		}
		return nil
	})
}

// ClaimAssistantRun 原子抢占会话的活跃运行：事务内锁会话行，校验旧运行是否仍持有有效租约
// （租约未过期返回 ErrAssistantRunActive），以条件 UPDATE（active_run_id 仍为旧值）写入新
// active_run_id 并创建 run 行；旧运行若已死（租约过期）先置 aborted 并清理其审批。
// 该实现等价于「active_run_id 为空或租约过期则抢占」，在 SQLite/MySQL 上语义一致。
func (s *Store) ClaimAssistantRun(ctx context.Context, sessionID string, adminID uint, runID, mode, instanceID string, now time.Time) (*AssistantRun, error) {
	now = now.UTC()
	sessionID = strings.TrimSpace(sessionID)
	runID = strings.TrimSpace(runID)
	if sessionID == "" || runID == "" {
		return nil, invalidInput("assistant run id and session id are required")
	}
	if mode == "" {
		mode = AssistantModeManual
	}
	if _, ok := assistantSessionModes[mode]; !ok {
		return nil, invalidInput("invalid assistant run mode %q", mode)
	}
	var claimed *AssistantRun
	err := s.WithTx(ctx, func(tx *Store) error {
		q := tx.db.WithContext(ctx)
		var sess AssistantSession
		if err := currentRead(q).
			Where("id = ? AND admin_user_id = ?", sessionID, adminID).
			First(&sess).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrAssistantNotFound
			}
			return fmt.Errorf("claim assistant run: load session: %w", err)
		}
		oldRunID := sess.ActiveRunID
		if oldRunID != "" {
			var old AssistantRun
			oldErr := q.Where("id = ?", oldRunID).First(&old).Error
			if oldErr != nil && !errors.Is(oldErr, gorm.ErrRecordNotFound) {
				return fmt.Errorf("claim assistant run: load active run: %w", oldErr)
			}
			if oldErr == nil && assistantRunIsActive(&old) {
				if old.LeaseUntil != nil && old.LeaseUntil.After(now) {
					return ErrAssistantRunActive
				}
				// 旧运行租约已过期：先按租约条件中止旧运行，后续覆盖 active_run_id。
				// 若并发续租使租约重新有效，则本次抢占仍视为失败，避免两个运行同时活跃。
				updated, err := abortStaleRunTx(q, old.ID, now)
				if err != nil {
					return err
				}
				if !updated {
					var cur AssistantRun
					if err := q.Where("id = ?", old.ID).First(&cur).Error; err != nil {
						if !errors.Is(err, gorm.ErrRecordNotFound) {
							return fmt.Errorf("claim assistant run: reload active run: %w", err)
						}
					} else if assistantRunIsActive(&cur) {
						return ErrAssistantRunActive
					}
				}
			}
			// 旧运行的遗留审批（pending/approved/executing）不得再执行。
			if err := abortRunApprovalsTx(q, oldRunID, now, true); err != nil {
				return err
			}
		}
		res := q.Model(&AssistantSession{}).
			Where("id = ? AND admin_user_id = ? AND active_run_id = ?", sessionID, adminID, oldRunID).
			Updates(map[string]any{"active_run_id": runID, "updated_at": now})
		if res.Error != nil {
			return fmt.Errorf("claim assistant run: update session: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return ErrAssistantRunActive
		}
		lease := now.Add(AssistantRunLease)
		run := &AssistantRun{
			ID:           runID,
			SessionID:    sessionID,
			AdminUserID:  adminID,
			ModeSnapshot: mode,
			RequestID:    runID,
			Status:       AssistantRunStatusRunning,
			InstanceID:   instanceID,
			LeaseUntil:   &lease,
			StartedAt:    now,
		}
		if err := q.Create(run).Error; err != nil {
			if IsDuplicated(err) {
				return fmt.Errorf("claim assistant run: create run: %w: %w", ErrAssistantConflict, err)
			}
			return fmt.Errorf("claim assistant run: create run: %w", err)
		}
		claimed = run
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// GetActiveAssistantRun 读取当前管理员会话的活跃运行（session.active_run_id 指向且状态活跃）。
// 会话不存在/非本人、无活跃运行或运行已终态均返回 ErrAssistantNotFound。
func (s *Store) GetActiveAssistantRun(ctx context.Context, adminID uint, sessionID string) (*AssistantRun, error) {
	var sess AssistantSession
	if err := s.db.WithContext(ctx).
		Where("id = ? AND admin_user_id = ?", sessionID, adminID).
		First(&sess).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrAssistantNotFound
		}
		return nil, fmt.Errorf("get active assistant run: load session: %w", err)
	}
	if sess.ActiveRunID == "" {
		return nil, ErrAssistantNotFound
	}
	var run AssistantRun
	if err := s.db.WithContext(ctx).
		Where("id = ? AND session_id = ? AND admin_user_id = ? AND status IN ?", sess.ActiveRunID, sessionID, adminID, assistantActiveRunStatuses).
		First(&run).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrAssistantNotFound
		}
		return nil, fmt.Errorf("get active assistant run: %w", err)
	}
	return &run, nil
}

// RenewAssistantRunLease 续租活跃运行的 lease_until（仅活跃状态可续）。
// 运行不存在返回 ErrAssistantNotFound；已终态或 CAS 未命中返回 ErrAssistantConflict。
// owner 校验：本方法无 adminID 参数，调用方（持有该运行的实例）须先确认运行归属。
func (s *Store) RenewAssistantRunLease(ctx context.Context, runID string, leaseUntil time.Time) error {
	if strings.TrimSpace(runID) == "" {
		return invalidInput("assistant run id is required")
	}
	leaseUntil = leaseUntil.UTC()
	res := s.db.WithContext(ctx).Model(&AssistantRun{}).
		Where("id = ? AND status IN ?", runID, assistantActiveRunStatuses).
		Updates(map[string]any{"lease_until": leaseUntil})
	if res.Error != nil {
		return fmt.Errorf("renew assistant run lease: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		var run AssistantRun
		if err := s.db.WithContext(ctx).Where("id = ?", runID).First(&run).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrAssistantNotFound
			}
			return fmt.Errorf("renew assistant run lease: load run: %w", err)
		}
		if assistantRunIsActive(&run) && run.LeaseUntil != nil && run.LeaseUntil.Equal(leaseUntil) {
			return nil
		}
		return ErrAssistantConflict
	}
	return nil
}

// FinishAssistantRun 结束运行并迁移到终态（仅 completed/failed/cancelled/aborted）：
// 条件更新运行（活跃→终态），释放指向该运行的 active_run_id，并终止其审批（pending→cancelled、
// approved→aborted、executing→failed，均清密文）。重复相同终态幂等返回 nil，不同终态返回
// ErrAssistantConflict，运行不存在返回 ErrAssistantNotFound。
// owner 校验：本方法无 adminID 参数，调用方（运行持有实例/服务层）须先确认运行归属。
func (s *Store) FinishAssistantRun(ctx context.Context, runID, status, code, message string) error {
	status = strings.TrimSpace(status)
	if !assistantRunIsTerminal(status) {
		return invalidInput("invalid assistant run terminal status %q", status)
	}
	now := time.Now().UTC()
	code = truncateNotificationRunes(code, 64)
	message = truncateNotificationRunes(message, 512)
	return s.WithTx(ctx, func(tx *Store) error {
		q := tx.db.WithContext(ctx)
		res := q.Model(&AssistantRun{}).
			Where("id = ? AND status IN ?", runID, assistantActiveRunStatuses).
			Updates(map[string]any{
				"status":        status,
				"error_code":    code,
				"error_message": message,
				"ended_at":      now,
			})
		if res.Error != nil {
			return fmt.Errorf("finish assistant run: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			var run AssistantRun
			if err := q.Where("id = ?", runID).First(&run).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrAssistantNotFound
				}
				return fmt.Errorf("finish assistant run: load run: %w", err)
			}
			if run.Status != status {
				return ErrAssistantConflict
			}
		}
		if err := q.Model(&AssistantSession{}).Unscoped().
			Where("active_run_id = ?", runID).
			Updates(map[string]any{"active_run_id": "", "updated_at": now}).Error; err != nil {
			return fmt.Errorf("finish assistant run: release active run: %w", err)
		}
		return abortRunApprovalsTx(q, runID, now, true)
	})
}

// RequestAssistantRunCancel 请求取消当前管理员会话的活跃运行：条件置 cancel_requested=true，
// 返回运行 ID；无活跃运行返回 ("", nil)（幂等空操作），会话不存在/非本人返回
// ErrAssistantNotFound。审批终止由调用方调用 CancelRunApprovals 完成。
func (s *Store) RequestAssistantRunCancel(ctx context.Context, adminID uint, sessionID string) (string, error) {
	var runID string
	err := s.WithTx(ctx, func(tx *Store) error {
		q := tx.db.WithContext(ctx)
		var sess AssistantSession
		if err := currentRead(q).
			Where("id = ? AND admin_user_id = ?", sessionID, adminID).
			First(&sess).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrAssistantNotFound
			}
			return fmt.Errorf("request assistant run cancel: load session: %w", err)
		}
		if sess.ActiveRunID == "" {
			return nil
		}
		res := q.Model(&AssistantRun{}).
			Where("id = ? AND session_id = ? AND admin_user_id = ? AND status IN ?",
				sess.ActiveRunID, sessionID, adminID, assistantActiveRunStatuses).
			Update("cancel_requested", true)
		if res.Error != nil {
			return fmt.Errorf("request assistant run cancel: %w", res.Error)
		}
		if res.RowsAffected > 0 {
			runID = sess.ActiveRunID
			return nil
		}
		// MySQL 相同值更新可能报告 0 行：确认该运行仍活跃时视为已请求。
		var run AssistantRun
		if err := q.Select("id, status").Where("id = ? AND session_id = ? AND admin_user_id = ?", sess.ActiveRunID, sessionID, adminID).
			First(&run).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return fmt.Errorf("request assistant run cancel: load run: %w", err)
		}
		if assistantRunIsActive(&run) {
			runID = sess.ActiveRunID
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return runID, nil
}

// GetAssistantRunCancelRequested 读取运行的取消请求标记；运行不存在返回 ErrAssistantNotFound。
// owner 校验：本方法无 adminID 参数，调用方（运行持有实例/服务层）须先确认运行归属。
func (s *Store) GetAssistantRunCancelRequested(ctx context.Context, runID string) (bool, error) {
	var run AssistantRun
	if err := s.db.WithContext(ctx).
		Select("id, cancel_requested").
		Where("id = ?", runID).
		First(&run).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, ErrAssistantNotFound
		}
		return false, fmt.Errorf("get assistant run cancel requested: %w", err)
	}
	return run.CancelRequested, nil
}

// AbortStaleAssistantRuns 回收租约过期的活跃运行：置 aborted（error_code=lease_expired）、
// 释放指向它们的 active_run_id、终止其审批（pending→cancelled、approved→aborted、
// executing→failed，均清密文）；返回本次迁移的运行数。幂等且并发安全。
func (s *Store) AbortStaleAssistantRuns(ctx context.Context, now time.Time) (int, error) {
	now = now.UTC()
	aborted := 0
	err := s.WithTx(ctx, func(tx *Store) error {
		n, err := abortStaleRunsTx(tx.db.WithContext(ctx), now)
		aborted = n
		return err
	})
	if err != nil {
		return 0, err
	}
	return aborted, nil
}

// AppendAssistantSessionEvent 追加一条会话事件，并在同一事务内把该会话事件裁剪到最近
// AssistantSessionEventLimit 条（按自增 ID 删最旧行）。事件由上层脱敏后传入。
// owner 校验：本方法仅按 sessionID 操作且无 adminID 参数，服务层须先校验会话归属再调用。
func (s *Store) AppendAssistantSessionEvent(ctx context.Context, sessionID string, ev []byte) error {
	now := time.Now().UTC()
	return s.WithTx(ctx, func(tx *Store) error {
		q := tx.db.WithContext(ctx)
		row := &AssistantSessionEvent{SessionID: sessionID, Event: string(ev), CreatedAt: now}
		if err := q.Create(row).Error; err != nil {
			return fmt.Errorf("append assistant session event: %w", err)
		}
		// 找到倒数第 AssistantSessionEventLimit 条（含）的 ID，删除更旧行。
		var cutoff []uint
		if err := q.Model(&AssistantSessionEvent{}).
			Where("session_id = ?", sessionID).
			Order("id DESC").Limit(1).Offset(AssistantSessionEventLimit-1).
			Pluck("id", &cutoff).Error; err != nil {
			return fmt.Errorf("append assistant session event: trim select: %w", err)
		}
		if len(cutoff) == 1 {
			if err := q.Where("session_id = ? AND id < ?", sessionID, cutoff[0]).
				Delete(&AssistantSessionEvent{}).Error; err != nil {
				return fmt.Errorf("append assistant session event: trim: %w", err)
			}
		}
		return nil
	})
}

// ListAssistantSessionEvents 按 owner 校验会话后返回最近 limit 条事件（时间正序）。
// limit<=0 按 AssistantSessionEventLimit 处理并封顶为该上限；会话不存在/非本人返回
// ErrAssistantNotFound。
func (s *Store) ListAssistantSessionEvents(ctx context.Context, adminID uint, sessionID string, limit int) ([]AssistantSessionEvent, error) {
	if _, err := s.GetAssistantSession(ctx, adminID, sessionID); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > AssistantSessionEventLimit {
		limit = AssistantSessionEventLimit
	}
	rows := make([]AssistantSessionEvent, 0, limit)
	if err := s.db.WithContext(ctx).
		Where("session_id = ?", sessionID).
		Order("id DESC").Limit(limit).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list assistant session events: %w", err)
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, nil
}

// ListAssistantSessionRuns 按 owner 校验会话后返回该会话的全部运行（started_at、id 正序），
// 用于时间线构建；无运行返回非 nil 空切片，会话不存在/非本人返回 ErrAssistantNotFound。
func (s *Store) ListAssistantSessionRuns(ctx context.Context, adminID uint, sessionID string) ([]AssistantRun, error) {
	if _, err := s.GetAssistantSession(ctx, adminID, sessionID); err != nil {
		return nil, err
	}
	rows := make([]AssistantRun, 0)
	if err := s.db.WithContext(ctx).
		Where("session_id = ?", sessionID).
		Order("started_at ASC, id ASC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list assistant session runs: %w", err)
	}
	return rows, nil
}

// assistantSessionEventsBatchSQL 按方言生成批量会话事件查询 SQL：一次取回多个会话各自最近的
// limit 条事件（每会话按 id 升序返回）。用 ROW_NUMBER() 窗口函数按会话分区，SQLite、MySQL 8
// 与 PostgreSQL 族均支持；JOIN 会话表同时完成 owner 隔离，调用方无需逐会话复核归属。
// 列名 event 在 MySQL 是保留字、在 PostgreSQL 族需用双引号，故按方言引用标识符。
func assistantSessionEventsBatchSQL(d Dialect) string {
	return `
WITH ranked_session_events AS (
	SELECT e.id AS event_id,
		e.session_id AS event_session_id,
		e.` + quoteIdentifierForDialect(d, "event") + ` AS event_body,
		ROW_NUMBER() OVER (PARTITION BY e.session_id ORDER BY e.id DESC) AS row_rank
	FROM assistant_session_events e
	JOIN assistant_sessions s ON s.id = e.session_id
	WHERE s.admin_user_id = ? AND s.deleted_at = ? AND e.session_id IN ?
)
SELECT event_id, event_session_id, event_body
FROM ranked_session_events
WHERE row_rank <= ?
ORDER BY event_session_id ASC, event_id ASC`
}

// ListRecentAssistantSessionEventsBySession 按 owner 批量返回多个会话各自最近 limit 条事件
// （会话内按 id 升序），用于会话列表预览（单次查询，避免逐会话 owner 校验与事件查询）。
// limit<=0 或超过 AssistantSessionEventLimit 时按该上限处理；无数据的会话不出现在 map 中。
func (s *Store) ListRecentAssistantSessionEventsBySession(ctx context.Context, adminID uint, sessionIDs []string, limit int) (map[string][]AssistantSessionEvent, error) {
	out := make(map[string][]AssistantSessionEvent, len(sessionIDs))
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("list recent assistant session events: store is nil")
	}
	if adminID == 0 || len(sessionIDs) == 0 {
		return out, nil
	}
	if limit <= 0 || limit > AssistantSessionEventLimit {
		limit = AssistantSessionEventLimit
	}
	ids := make([]string, 0, len(sessionIDs))
	seen := make(map[string]struct{}, len(sessionIDs))
	for _, id := range sessionIDs {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return out, nil
	}
	var rows []struct {
		EventID        uint
		EventSessionID string
		EventBody      string
	}
	if err := s.db.WithContext(ctx).
		Raw(assistantSessionEventsBatchSQL(s.dialect), adminID, assistantSessionDeletedAtSentinel, ids, limit).
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("list recent assistant session events: %w", err)
	}
	for _, row := range rows {
		out[row.EventSessionID] = append(out[row.EventSessionID], AssistantSessionEvent{
			ID:        row.EventID,
			SessionID: row.EventSessionID,
			Event:     row.EventBody,
		})
	}
	return out, nil
}

// AppendAssistantRunEvent 追加一条运行期 UI 事件；唯一键 (run_id, seq) 冲突时返回错误
// （调用方可用 IsDuplicated 判定重试/冲突）。payload 由上层脱敏后传入。
// owner 校验：本方法仅按 runID 操作且无 adminID 参数，事件桥/服务层须先校验运行归属再调用。
func (s *Store) AppendAssistantRunEvent(ctx context.Context, runID string, seq int64, payload []byte) error {
	row := &AssistantRunEvent{
		RunID:     runID,
		Seq:       seq,
		Payload:   string(payload),
		CreatedAt: time.Now().UTC(),
	}
	if err := s.db.WithContext(ctx).Create(row).Error; err != nil {
		return fmt.Errorf("append assistant run event: %w", err)
	}
	return nil
}

// ListAssistantRunEvents 按 seq 升序返回运行在 afterSeq 之后的事件（用于 SSE 重连回放）。
// 无数据返回非 nil 空切片。
// owner 校验：本方法仅按 runID 操作且无 adminID 参数，SSE/服务层须先校验会话与运行归属。
func (s *Store) ListAssistantRunEvents(ctx context.Context, runID string, afterSeq int64) ([]AssistantRunEvent, error) {
	rows := make([]AssistantRunEvent, 0)
	if err := s.db.WithContext(ctx).
		Where("run_id = ? AND seq > ?", runID, afterSeq).
		Order("seq ASC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list assistant run events: %w", err)
	}
	return rows, nil
}

// CreateAssistantApproval 新建审批记录：校验 ID 与状态、补齐 CreatedAt/ExpiresAt 默认值并统一
// UTC；终态审批的 arguments_enc 立即清空（密文仅保留在待决策/待执行状态）。
// 主键冲突映射为 ErrAssistantConflict。
func (s *Store) CreateAssistantApproval(ctx context.Context, a *AssistantApproval) error {
	if strings.TrimSpace(a.ID) == "" {
		return invalidInput("assistant approval id is required")
	}
	if a.AdminUserID == 0 {
		return invalidInput("assistant approval admin user id is required")
	}
	if a.Status == "" {
		a.Status = AssistantApprovalStatusPending
	}
	if _, ok := assistantApprovalStatuses[a.Status]; !ok {
		return invalidInput("invalid assistant approval status %q", a.Status)
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	} else {
		a.CreatedAt = a.CreatedAt.UTC()
	}
	if a.ExpiresAt.IsZero() {
		a.ExpiresAt = a.CreatedAt.Add(AssistantApprovalDefaultTimeout)
	} else {
		a.ExpiresAt = a.ExpiresAt.UTC()
	}
	if a.DecidedAt != nil {
		t := a.DecidedAt.UTC()
		a.DecidedAt = &t
	}
	if a.ExecutedAt != nil {
		t := a.ExecutedAt.UTC()
		a.ExecutedAt = &t
	}
	if assistantApprovalIsTerminal(a.Status) {
		a.ArgumentsEnc = ""
	}
	if err := s.db.WithContext(ctx).Create(a).Error; err != nil {
		if IsDuplicated(err) {
			return fmt.Errorf("create assistant approval: %w: %w", ErrAssistantConflict, err)
		}
		return fmt.Errorf("create assistant approval: %w", err)
	}
	return nil
}

// GetAssistantApproval 按 owner 读取审批；不存在或非本人返回 ErrAssistantNotFound。
func (s *Store) GetAssistantApproval(ctx context.Context, adminID uint, id string) (*AssistantApproval, error) {
	var a AssistantApproval
	if err := s.db.WithContext(ctx).
		Where("id = ? AND admin_user_id = ?", id, adminID).
		First(&a).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrAssistantNotFound
		}
		return nil, fmt.Errorf("get assistant approval: %w", err)
	}
	return &a, nil
}

// ListAssistantSessionApprovals 按 owner 返回会话下全部审批（created_at 正序），
// 用于历史投影；无数据返回非 nil 空切片。
func (s *Store) ListAssistantSessionApprovals(ctx context.Context, adminID uint, sessionID string) ([]AssistantApproval, error) {
	rows := make([]AssistantApproval, 0)
	if err := s.db.WithContext(ctx).
		Where("admin_user_id = ? AND session_id = ?", adminID, sessionID).
		Order("created_at ASC, id ASC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list assistant session approvals: %w", err)
	}
	return rows, nil
}

// CountPendingAssistantApprovalsBySession 按 owner 批量统计会话下 status=pending 的审批数，
// 用于会话列表的待确认角标（单次 GROUP BY 查询，避免逐会话聚合）。无 pending 的会话不出现在
// 返回 map 中（调用方按 0 处理）；sessionIDs 为空时返回空 map。
func (s *Store) CountPendingAssistantApprovalsBySession(ctx context.Context, adminID uint, sessionIDs []string) (map[string]int, error) {
	out := make(map[string]int, len(sessionIDs))
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("count assistant pending approvals: store is nil")
	}
	if adminID == 0 || len(sessionIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		SessionID string
		Count     int
	}
	if err := s.db.WithContext(ctx).
		Model(&AssistantApproval{}).
		Select("session_id, count(*) AS count").
		Where("admin_user_id = ? AND status = ? AND session_id IN ?", adminID, AssistantApprovalStatusPending, sessionIDs).
		Group("session_id").
		Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("count assistant pending approvals: %w", err)
	}
	for _, row := range rows {
		out[row.SessionID] = row.Count
	}
	return out, nil
}

// DecideAssistantApproval 管理员决策审批（CAS：owner、status=pending、expires_at>now）：
// 批准 → approved（encryptedArgs 非 nil 时替换密文，nil 保留原有密文）；拒绝 → denied 并清密文。
// decided_by 记录为 "admin:<id>"，decided_at 记录决策时间；非空 reason 覆盖原原因（>512 截断），
// 空 reason 保留创建时的原因。未命中时：不存在/非本人 → ErrAssistantNotFound；本人但已非
// pending → ErrAssistantConflict；本人且 pending 但已过期 → 顺带置 expired 清密文并返回
// ErrAssistantConflict。
//
// 与简报的差异：入参为 encryptedArgs []byte 而非 secrets map[string]string。管理员填写的秘密
// 需由上层合并进规范化请求快照并以 internal/crypto 重新加密后再传入（数据层不承担快照格式
// 与加解密职责），避免数据层与助手层耦合，API 保持确定性、可测试。
func (s *Store) DecideAssistantApproval(ctx context.Context, id string, adminID uint, approve bool, reason string, encryptedArgs []byte, now time.Time) (*AssistantApproval, error) {
	now = now.UTC()
	updates := map[string]any{
		"decided_by": fmt.Sprintf("%s%d", AssistantDecidedByAdminPrefix, adminID),
		"decided_at": now,
	}
	if strings.TrimSpace(reason) != "" {
		updates["reason"] = truncateNotificationRunes(reason, 512)
	}
	if approve {
		updates["status"] = AssistantApprovalStatusApproved
		if encryptedArgs != nil {
			updates["arguments_enc"] = string(encryptedArgs)
		}
	} else {
		updates["status"] = AssistantApprovalStatusDenied
		updates["arguments_enc"] = ""
	}
	res := s.db.WithContext(ctx).Model(&AssistantApproval{}).
		Where("id = ? AND admin_user_id = ? AND status = ? AND expires_at > ?",
			id, adminID, AssistantApprovalStatusPending, now).
		Updates(updates)
	if res.Error != nil {
		return nil, fmt.Errorf("decide assistant approval: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		row, err := s.GetAssistantApproval(ctx, adminID, id)
		if err != nil {
			return nil, err
		}
		if row.Status == AssistantApprovalStatusPending && !row.ExpiresAt.After(now) {
			res := s.db.WithContext(ctx).Model(&AssistantApproval{}).
				Where("id = ? AND admin_user_id = ? AND status = ? AND expires_at <= ?",
					id, adminID, AssistantApprovalStatusPending, now).
				Updates(map[string]any{
					"status":        AssistantApprovalStatusExpired,
					"arguments_enc": "",
					"decided_by":    AssistantDecidedBySystem,
					"decided_at":    now,
				})
			if res.Error != nil {
				return nil, fmt.Errorf("decide assistant approval: expire pending: %w", res.Error)
			}
		}
		return nil, ErrAssistantConflict
	}
	return s.GetAssistantApproval(ctx, adminID, id)
}

// ClaimAssistantApproval 由等待运行 claim 已批准的审批（CAS：id、run_id、status=approved、
// expires_at>now）→ executing 且仅命中一次，保留密文供执行器使用。
// 未命中时：不存在 → ErrAssistantNotFound；参数不匹配或已非 approved → ErrAssistantConflict；
// approved 但已过期 → 条件转 aborted 清密文并返回 ErrAssistantConflict。
// args_sha256 与运行活跃性校验由上层执行。
// owner 校验：本方法无 adminID 参数，调用方（执行器/审批服务）须先确认审批连同 runID 的归属。
func (s *Store) ClaimAssistantApproval(ctx context.Context, id string, runID string, now time.Time) (*AssistantApproval, error) {
	now = now.UTC()
	res := s.db.WithContext(ctx).Model(&AssistantApproval{}).
		Where("id = ? AND run_id = ? AND status = ? AND expires_at > ?",
			id, runID, AssistantApprovalStatusApproved, now).
		Updates(map[string]any{"status": AssistantApprovalStatusExecuting})
	if res.Error != nil {
		return nil, fmt.Errorf("claim assistant approval: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		row, err := getAssistantApprovalByID(s.db.WithContext(ctx), id)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, ErrAssistantNotFound
			}
			return nil, fmt.Errorf("claim assistant approval: load: %w", err)
		}
		if row.Status == AssistantApprovalStatusApproved && !row.ExpiresAt.After(now) {
			upd := s.db.WithContext(ctx).Model(&AssistantApproval{}).
				Where("id = ? AND status = ? AND expires_at <= ?", id, AssistantApprovalStatusApproved, now).
				Updates(map[string]any{
					"status":        AssistantApprovalStatusAborted,
					"arguments_enc": "",
				})
			if upd.Error != nil {
				return nil, fmt.Errorf("claim assistant approval: abort expired: %w", upd.Error)
			}
		}
		return nil, ErrAssistantConflict
	}
	row, err := getAssistantApprovalByID(s.db.WithContext(ctx), id)
	if err != nil {
		return nil, fmt.Errorf("claim assistant approval: load: %w", err)
	}
	return row, nil
}

// FinishAssistantApproval 记录执行结果（CAS：status=executing）：
// executed 为 true → executed，否则 failed；写入 http_status/executed_at 并清空密文。
// 未命中时：不存在 → ErrAssistantNotFound；已非 executing → ErrAssistantConflict。
// owner 校验：本方法无 adminID 参数，调用方（执行器/审批服务）须先确认审批归属。
func (s *Store) FinishAssistantApproval(ctx context.Context, id string, executed bool, httpStatus int, now time.Time) error {
	now = now.UTC()
	status := AssistantApprovalStatusFailed
	if executed {
		status = AssistantApprovalStatusExecuted
	}
	res := s.db.WithContext(ctx).Model(&AssistantApproval{}).
		Where("id = ? AND status = ?", id, AssistantApprovalStatusExecuting).
		Updates(map[string]any{
			"status":        status,
			"http_status":   httpStatus,
			"executed_at":   now,
			"arguments_enc": "",
		})
	if res.Error != nil {
		return fmt.Errorf("finish assistant approval: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		if _, err := getAssistantApprovalByID(s.db.WithContext(ctx), id); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrAssistantNotFound
			}
			return fmt.Errorf("finish assistant approval: %w", err)
		}
		return ErrAssistantConflict
	}
	return nil
}

// CancelRunApprovals 终止某运行的待执行审批：pending → cancelled（decided_by=system，
// 记 decided_at）并清密文；approved → aborted 并清密文；executing 留给执行路径收尾，
// 由 CleanupAssistant 对死运行统一置 failed。
// owner 校验：本方法无 adminID 参数，调用方（服务层取消路径）须先确认运行归属。
func (s *Store) CancelRunApprovals(ctx context.Context, runID string, now time.Time) error {
	now = now.UTC()
	return s.WithTx(ctx, func(tx *Store) error {
		return abortRunApprovalsTx(tx.db.WithContext(ctx), runID, now, false)
	})
}

// ExpireAssistantApprovals 按时间清理审批：过期 pending → expired（decided_by=system，清密文）；
// 过期已批准未 claim 的 approval → aborted（清密文）。executing 不按过期处理（由运行存活决定）。
func (s *Store) ExpireAssistantApprovals(ctx context.Context, now time.Time) error {
	now = now.UTC()
	return s.WithTx(ctx, func(tx *Store) error {
		return expireApprovalsTx(tx.db.WithContext(ctx), now)
	})
}

// CleanupAssistant 执行一次完整清理（幂等，单事务）：
//  1. 过期 pending → expired、过期 approved → aborted（清密文）；
//  2. 租约过期的活跃运行 → aborted（释放 active_run_id、终止审批）；
//  3. 死运行/已终态运行的遗留审批 → pending cancelled / approved aborted / executing failed（清密文）；
//  4. 软删超过 AssistantDeletedSessionRetention 的会话物理删除并级联清理事件/运行/运行事件/审批；
//  5. 终态超过 AssistantApprovalRetention 的审批物理删除（以 executed_at/decided_at/created_at 计）；
//  6. 终态运行超过 AssistantRunEventGrace 的运行事件物理删除（活跃与近期终态运行保留）。
func (s *Store) CleanupAssistant(ctx context.Context, now time.Time) error {
	now = now.UTC()
	return s.WithTx(ctx, func(tx *Store) error {
		q := tx.db.WithContext(ctx)
		if err := expireApprovalsTx(q, now); err != nil {
			return err
		}
		if _, err := abortStaleRunsTx(q, now); err != nil {
			return err
		}
		if err := abortDeadRunApprovalsTx(q, now); err != nil {
			return err
		}
		if err := purgeDeletedSessionsTx(q, now); err != nil {
			return err
		}
		if err := purgeTerminalApprovalsTx(q, now); err != nil {
			return err
		}
		return purgeRunEventsTx(q, now)
	})
}

// assistantRunIsActive 判断运行是否处于活跃状态。
func assistantRunIsActive(run *AssistantRun) bool {
	return run.Status == AssistantRunStatusRunning || run.Status == AssistantRunStatusWaitingApproval
}

// assistantRunIsTerminal 判断状态是否为合法运行终态。
func assistantRunIsTerminal(status string) bool {
	switch status {
	case AssistantRunStatusCompleted, AssistantRunStatusFailed, AssistantRunStatusCancelled, AssistantRunStatusAborted:
		return true
	}
	return false
}

// assistantApprovalIsTerminal 判断审批状态是否为终态（终态不应持有密文）。
func assistantApprovalIsTerminal(status string) bool {
	for _, s := range assistantApprovalTerminalStatuses {
		if status == s {
			return true
		}
	}
	return false
}

// getAssistantApprovalByID 按主键读取审批（不加 owner 过滤，仅供 claim/finish 等内部 CAS 读取用）。
func getAssistantApprovalByID(q *gorm.DB, id string) (*AssistantApproval, error) {
	var a AssistantApproval
	if err := q.Where("id = ?", id).First(&a).Error; err != nil {
		return nil, err
	}
	return &a, nil
}

// abortRunTx 条件中止单个活跃运行（活跃 → aborted），返回是否实际迁移；
// 不触碰 active_run_id（由调用方按各自语义覆盖或释放）。
func abortRunTx(q *gorm.DB, runID string, now time.Time, code, message string) (bool, error) {
	res := q.Model(&AssistantRun{}).
		Where("id = ? AND status IN ?", runID, assistantActiveRunStatuses).
		Updates(map[string]any{
			"status":        AssistantRunStatusAborted,
			"ended_at":      now,
			"error_code":    truncateNotificationRunes(code, 64),
			"error_message": truncateNotificationRunes(message, 512),
		})
	if res.Error != nil {
		return false, fmt.Errorf("abort assistant run: %w", res.Error)
	}
	return res.RowsAffected > 0, nil
}

// abortStaleRunTx 条件中止租约已过期的活跃运行：仅当 status 活跃且租约已过期时才迁移，
// 避免并发续租刚把租约顺延的运行被误判为死运行。
func abortStaleRunTx(q *gorm.DB, runID string, now time.Time) (bool, error) {
	res := q.Model(&AssistantRun{}).
		Where("id = ? AND status IN ? AND (lease_until IS NULL OR lease_until <= ?)",
			runID, assistantActiveRunStatuses, now).
		Updates(map[string]any{
			"status":        AssistantRunStatusAborted,
			"ended_at":      now,
			"error_code":    AssistantErrorCodeLeaseExpired,
			"error_message": "run lease expired",
		})
	if res.Error != nil {
		return false, fmt.Errorf("abort stale assistant run: %w", res.Error)
	}
	return res.RowsAffected > 0, nil
}

// abortRunApprovalsTx 终止某运行的待执行审批并清密文：
// pending → cancelled（decided_by=system，decided_at=now）；approved → aborted；
// includeExecuting 为 true 时 executing → failed（记 executed_at）。
func abortRunApprovalsTx(q *gorm.DB, runID string, now time.Time, includeExecuting bool) error {
	if strings.TrimSpace(runID) == "" {
		return nil
	}
	if res := q.Model(&AssistantApproval{}).
		Where("run_id = ? AND status = ?", runID, AssistantApprovalStatusPending).
		Updates(map[string]any{
			"status":        AssistantApprovalStatusCancelled,
			"arguments_enc": "",
			"decided_by":    AssistantDecidedBySystem,
			"decided_at":    now,
		}); res.Error != nil {
		return fmt.Errorf("terminate run approvals: pending: %w", res.Error)
	}
	if res := q.Model(&AssistantApproval{}).
		Where("run_id = ? AND status = ?", runID, AssistantApprovalStatusApproved).
		Updates(map[string]any{
			"status":        AssistantApprovalStatusAborted,
			"arguments_enc": "",
		}); res.Error != nil {
		return fmt.Errorf("terminate run approvals: approved: %w", res.Error)
	}
	if includeExecuting {
		if res := q.Model(&AssistantApproval{}).
			Where("run_id = ? AND status = ?", runID, AssistantApprovalStatusExecuting).
			Updates(map[string]any{
				"status":        AssistantApprovalStatusFailed,
				"arguments_enc": "",
				"executed_at":   now,
			}); res.Error != nil {
			return fmt.Errorf("terminate run approvals: executing: %w", res.Error)
		}
	}
	return nil
}

// expireApprovalsTx 在给定事务/连接上执行按时间的审批过期迁移。
func expireApprovalsTx(q *gorm.DB, now time.Time) error {
	if res := q.Model(&AssistantApproval{}).
		Where("status = ? AND expires_at <= ?", AssistantApprovalStatusPending, now).
		Updates(map[string]any{
			"status":        AssistantApprovalStatusExpired,
			"arguments_enc": "",
			"decided_by":    AssistantDecidedBySystem,
			"decided_at":    now,
		}); res.Error != nil {
		return fmt.Errorf("expire assistant approvals: pending: %w", res.Error)
	}
	if res := q.Model(&AssistantApproval{}).
		Where("status = ? AND expires_at <= ?", AssistantApprovalStatusApproved, now).
		Updates(map[string]any{
			"status":        AssistantApprovalStatusAborted,
			"arguments_enc": "",
		}); res.Error != nil {
		return fmt.Errorf("expire assistant approvals: approved: %w", res.Error)
	}
	return nil
}

// abortStaleRunsTx 回收租约过期的活跃运行并释放 active_run_id、终止其审批，返回迁移数量。
func abortStaleRunsTx(q *gorm.DB, now time.Time) (int, error) {
	var stale []AssistantRun
	if err := q.Select("id").
		Where("status IN ? AND (lease_until IS NULL OR lease_until <= ?)", assistantActiveRunStatuses, now).
		Order("id ASC").
		Find(&stale).Error; err != nil {
		return 0, fmt.Errorf("abort stale assistant runs: select: %w", err)
	}
	aborted := 0
	for i := range stale {
		updated, err := abortStaleRunTx(q, stale[i].ID, now)
		if err != nil {
			return aborted, err
		}
		if !updated {
			continue
		}
		aborted++
		if err := q.Model(&AssistantSession{}).Unscoped().
			Where("active_run_id = ?", stale[i].ID).
			Updates(map[string]any{"active_run_id": "", "updated_at": now}).Error; err != nil {
			return aborted, fmt.Errorf("abort stale assistant runs: release session: %w", err)
		}
		if err := abortRunApprovalsTx(q, stale[i].ID, now, true); err != nil {
			return aborted, err
		}
	}
	return aborted, nil
}

// abortDeadRunApprovalsTx 把运行已死（不存在或非活跃/已终态）的遗留审批转终态并清密文：
// pending → cancelled、approved → aborted、executing → failed。
func abortDeadRunApprovalsTx(q *gorm.DB, now time.Time) error {
	const deadRun = "NOT EXISTS (SELECT 1 FROM assistant_runs r WHERE r.id = assistant_approvals.run_id AND r.status IN ?)"
	if res := q.Model(&AssistantApproval{}).
		Where("status = ? AND "+deadRun, AssistantApprovalStatusPending, assistantActiveRunStatuses).
		Updates(map[string]any{
			"status":        AssistantApprovalStatusCancelled,
			"arguments_enc": "",
			"decided_by":    AssistantDecidedBySystem,
			"decided_at":    now,
		}); res.Error != nil {
		return fmt.Errorf("cleanup dead run approvals: pending: %w", res.Error)
	}
	if res := q.Model(&AssistantApproval{}).
		Where("status = ? AND "+deadRun, AssistantApprovalStatusApproved, assistantActiveRunStatuses).
		Updates(map[string]any{
			"status":        AssistantApprovalStatusAborted,
			"arguments_enc": "",
		}); res.Error != nil {
		return fmt.Errorf("cleanup dead run approvals: approved: %w", res.Error)
	}
	if res := q.Model(&AssistantApproval{}).
		Where("status = ? AND "+deadRun, AssistantApprovalStatusExecuting, assistantActiveRunStatuses).
		Updates(map[string]any{
			"status":        AssistantApprovalStatusFailed,
			"arguments_enc": "",
			"executed_at":   now,
		}); res.Error != nil {
		return fmt.Errorf("cleanup dead run approvals: executing: %w", res.Error)
	}
	return nil
}

// purgeDeletedSessionsTx 物理删除软删超过保留期的会话，并级联删除其会话事件、运行事件、
// 运行与审批。软删时间在 Go 侧比较，避免 SQLite 文本时区偏移导致的时间比较错位。
func purgeDeletedSessionsTx(q *gorm.DB, now time.Time) error {
	cutoff := now.Add(-AssistantDeletedSessionRetention)
	var sessions []AssistantSession
	if err := q.Unscoped().Select("id, deleted_at").
		Where("deleted_at <> ?", assistantSessionDeletedAtSentinel).
		Find(&sessions).Error; err != nil {
		return fmt.Errorf("purge deleted assistant sessions: select: %w", err)
	}
	ids := make([]string, 0, len(sessions))
	for i := range sessions {
		del := sessions[i].DeletedAt
		if !del.Valid || del.Time.IsZero() {
			continue
		}
		if del.Time.Before(cutoff) {
			ids = append(ids, sessions[i].ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var runIDs []string
	if err := q.Model(&AssistantRun{}).Where("session_id IN ?", ids).Pluck("id", &runIDs).Error; err != nil {
		return fmt.Errorf("purge deleted assistant sessions: select runs: %w", err)
	}
	if len(runIDs) > 0 {
		if err := q.Where("run_id IN ?", runIDs).Delete(&AssistantRunEvent{}).Error; err != nil {
			return fmt.Errorf("purge deleted assistant sessions: delete run events: %w", err)
		}
		if err := q.Where("session_id IN ? OR run_id IN ?", ids, runIDs).Delete(&AssistantApproval{}).Error; err != nil {
			return fmt.Errorf("purge deleted assistant sessions: delete approvals: %w", err)
		}
	} else if err := q.Where("session_id IN ?", ids).Delete(&AssistantApproval{}).Error; err != nil {
		return fmt.Errorf("purge deleted assistant sessions: delete approvals: %w", err)
	}
	if err := q.Where("session_id IN ?", ids).Delete(&AssistantRun{}).Error; err != nil {
		return fmt.Errorf("purge deleted assistant sessions: delete runs: %w", err)
	}
	if err := q.Where("session_id IN ?", ids).Delete(&AssistantSessionEvent{}).Error; err != nil {
		return fmt.Errorf("purge deleted assistant sessions: delete session events: %w", err)
	}
	if err := q.Unscoped().Where("id IN ?", ids).Delete(&AssistantSession{}).Error; err != nil {
		return fmt.Errorf("purge deleted assistant sessions: delete sessions: %w", err)
	}
	return nil
}

// purgeTerminalApprovalsTx 删除终态且终态时间超过保留期的审批行。
func purgeTerminalApprovalsTx(q *gorm.DB, now time.Time) error {
	cutoff := now.Add(-AssistantApprovalRetention)
	if err := q.Where("status IN ? AND COALESCE(executed_at, decided_at, created_at) < ?",
		assistantApprovalTerminalStatuses, cutoff).
		Delete(&AssistantApproval{}).Error; err != nil {
		return fmt.Errorf("purge terminal assistant approvals: %w", err)
	}
	return nil
}

// purgeRunEventsTx 删除终态运行在宽限期之前的运行事件（活跃/近期终态运行的保留）。
func purgeRunEventsTx(q *gorm.DB, now time.Time) error {
	cutoff := now.Add(-AssistantRunEventGrace)
	if err := q.Where("run_id IN (SELECT id FROM assistant_runs WHERE status IN ? AND COALESCE(ended_at, started_at) < ?)",
		assistantTerminalRunStatuses, cutoff).
		Delete(&AssistantRunEvent{}).Error; err != nil {
		return fmt.Errorf("purge assistant run events: %w", err)
	}
	return nil
}
