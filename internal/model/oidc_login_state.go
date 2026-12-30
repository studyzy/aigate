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
)

// OIDCLoginState 保存一次 OIDC 登录流程的临时状态：只存 state 的哈希，
// nonce 与 PKCE code_verifier 仅存活到回调消费或过期清理。
type OIDCLoginState struct {
	ID           uint      `gorm:"primaryKey"`
	StateHash    string    `gorm:"column:state_hash;size:64;not null;uniqueIndex:uk_oidc_login_states_state_hash"`
	Nonce        string    `gorm:"column:nonce;size:128;not null;default:''"`
	CodeVerifier string    `gorm:"column:code_verifier;size:512;not null;default:''"`
	ExpiresAt    time.Time `gorm:"not null;index:idx_oidc_login_states_expires_at"`
	CreatedAt    time.Time `gorm:"not null"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (OIDCLoginState) TableName() string { return "oidc_login_states" }

// CreateOIDCLoginState 创建 OIDC 登录状态行。
func (s *Store) CreateOIDCLoginState(ctx context.Context, st *OIDCLoginState) error {
	if !st.ExpiresAt.IsZero() {
		st.ExpiresAt = s.pgTime(st.ExpiresAt)
	}
	if !st.CreatedAt.IsZero() {
		st.CreatedAt = s.pgTime(st.CreatedAt)
	}
	if err := s.db.WithContext(ctx).Create(st).Error; err != nil {
		return fmt.Errorf("create oidc login state: %w", err)
	}
	return nil
}

// ConsumeOIDCLoginState 原子消费 state 哈希对应的登录状态（一次性）：
// 不存在、已过期或已被消费均返回包装了 gorm.ErrRecordNotFound 的错误；已过期的行同时删除。
func (s *Store) ConsumeOIDCLoginState(ctx context.Context, stateHash string, now time.Time) (*OIDCLoginState, error) {
	now = s.pgTime(now)
	var consumed *OIDCLoginState
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var st OIDCLoginState
		if err := tx.Where("state_hash = ?", stateHash).First(&st).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				// 仅在事务外报 not-found：在事务内返回错误会回滚，已过期的行就删不掉。
				return nil
			}
			return fmt.Errorf("consume oidc login state: %w", err)
		}
		if !st.ExpiresAt.After(now) {
			if err := tx.Where("id = ?", st.ID).Delete(&OIDCLoginState{}).Error; err != nil {
				return fmt.Errorf("delete expired oidc login state: %w", err)
			}
			return nil
		}
		res := tx.Where("id = ?", st.ID).Delete(&OIDCLoginState{})
		if res.Error != nil {
			return fmt.Errorf("consume oidc login state: %w", res.Error)
		}
		if res.RowsAffected == 1 {
			consumed = &st
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if consumed == nil {
		return nil, fmt.Errorf("consume oidc login state: %w", gorm.ErrRecordNotFound)
	}
	return consumed, nil
}

// DeleteExpiredOIDCLoginStates 清理 expires_at 不晚于 now 的登录状态行。
func (s *Store) DeleteExpiredOIDCLoginStates(ctx context.Context, now time.Time) error {
	if err := s.db.WithContext(ctx).Where("expires_at <= ?", s.pgTime(now)).Delete(&OIDCLoginState{}).Error; err != nil {
		return fmt.Errorf("delete expired oidc login states: %w", err)
	}
	return nil
}
