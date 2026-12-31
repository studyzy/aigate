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

package main

import (
	"context"
	"fmt"
	"time"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/memory"
	"github.com/tencentcloud/aigate/internal/model"
)

// internalMemoryLLMKeyName 是 Memory Core 内部管理调用专用 LLM key 的名称。
const internalMemoryLLMKeyName = "memory-core-llm"

// memoryUserDirectory 把 model.Store 的用户查询适配为 memory.UserDirectory。
type memoryUserDirectory struct{ store *model.Store }

// GetUser 按 ID 查询未软删用户；不存在返回 memory.ErrUserNotFound。
func (d memoryUserDirectory) GetUser(ctx context.Context, id uint) (memory.UserRef, error) {
	u, err := d.store.GetUserByID(ctx, id)
	if err != nil {
		if model.IsNotFound(err) {
			return memory.UserRef{}, memory.ErrUserNotFound
		}
		return memory.UserRef{}, fmt.Errorf("get user %d: %w", id, err)
	}
	if userSoftDeleted(u) {
		return memory.UserRef{}, memory.ErrUserNotFound
	}
	return toMemoryUserRef(u), nil
}

// ListEnabledUsers 返回全部未软删且启用中的用户与项目。
func (d memoryUserDirectory) ListEnabledUsers(ctx context.Context) ([]memory.UserRef, error) {
	users, err := d.store.ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	out := make([]memory.UserRef, 0, len(users))
	for i := range users {
		u := &users[i]
		if u.Enabled && !userSoftDeleted(u) {
			out = append(out, toMemoryUserRef(u))
		}
	}
	return out, nil
}

func toMemoryUserRef(u *model.User) memory.UserRef {
	return memory.UserRef{
		ID:       u.ID,
		Username: u.Username,
		Type:     u.Type,
		Enabled:  u.Enabled,
	}
}

// userSoftDeleted 按 deleted_at 哨兵时间判断用户是否已软删（与 model 包 zerovalue 约定一致）。
func userSoftDeleted(u *model.User) bool {
	if !u.DeletedAt.Valid || u.DeletedAt.Time.IsZero() {
		return false
	}
	t := u.DeletedAt.Time
	sentinel := t.Year() == 1970 && t.Month() == time.January && t.Day() == 1 &&
		t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0
	return !sentinel
}

// memoryUserMappingRepo 适配 memory.MappingRepo：内部负责 user_key 加解密与列名映射。
type memoryUserMappingRepo struct{ store *model.Store }

// GetByUserID 读取映射并解密 user_key；无记录返回 memory.ErrMappingNotFound。
func (r memoryUserMappingRepo) GetByUserID(ctx context.Context, userID uint) (*memory.MappingRecord, error) {
	row, err := r.store.GetMemoryUserMappingByUserID(ctx, userID)
	if err != nil {
		if model.IsNotFound(err) {
			return nil, memory.ErrMappingNotFound
		}
		return nil, fmt.Errorf("get memory user mapping %d: %w", userID, err)
	}
	plain := ""
	if row.UserKeyEnc != "" {
		plain, err = crypto.Open(row.UserKeyEnc)
		if err != nil {
			return nil, fmt.Errorf("decrypt memory user key for user %d: %w", userID, err)
		}
	}
	return &memory.MappingRecord{
		UserID:       row.UserID,
		MemoryUserID: row.MemoryUserID,
		TeamID:       row.TeamID,
		AgentID:      row.AgentID,
		UserKeyPlain: plain,
		Status:       row.Status,
		RetryCount:   row.RetryCount,
	}, nil
}

// Acquire 抢占开通租约；nextRetry 传 nil 使新插入占位行立即可被后续条件更新处理。
func (r memoryUserMappingRepo) Acquire(ctx context.Context, userID uint, token string, leaseUntil time.Time) (bool, error) {
	return r.store.AcquireMemoryUserMappingLease(ctx, userID, token, leaseUntil, nil)
}

// Update 将开通器传入的逻辑字段转换为 DB 列名并写入，其中 user_key_plain 先加密为 user_key_enc。
func (r memoryUserMappingRepo) Update(ctx context.Context, userID uint, leaseToken string, fields map[string]any) (bool, error) {
	cols := make(map[string]any, len(fields))
	for k, v := range fields {
		switch k {
		case "user_key_plain":
			plain, ok := v.(string)
			if !ok {
				return false, fmt.Errorf("user_key_plain must be string, got %T", v)
			}
			if plain == "" {
				cols["user_key_enc"] = ""
				continue
			}
			sealed, err := crypto.Seal(plain)
			if err != nil {
				return false, fmt.Errorf("encrypt memory user key: %w", err)
			}
			cols["user_key_enc"] = sealed
		default:
			cols[k] = v
		}
	}
	return r.store.UpdateMemoryUserMappingByLease(ctx, userID, leaseToken, cols)
}

// ListDueUserIDs 返回当前时刻已到期、需要重试开通的用户 ID 列表。
func (r memoryUserMappingRepo) ListDueUserIDs(ctx context.Context, now time.Time, limit int) ([]uint, error) {
	return r.store.ListDueMemoryUserMappingUserIDs(ctx, now, limit)
}

// memoryUserMappingStore 适配 memory.UserMappingStore，只加载可用于注入的活跃映射。
type memoryUserMappingStore struct{ store *model.Store }

// ListUserMappings 返回 status=active 且属主启用中的映射三元组。
func (s memoryUserMappingStore) ListUserMappings(ctx context.Context) ([]memory.UserMapping, error) {
	rows, err := s.store.ListActiveMemoryUserMappings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]memory.UserMapping, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		out = append(out, memory.UserMapping{
			OwnerUserID:  r.UserID,
			MemoryUserID: r.MemoryUserID,
			TeamID:       r.TeamID,
			AgentID:      r.AgentID,
		})
	}
	return out, nil
}

// listInternalMemoryLLMKeys 返回属主为 username=admin 且 name=memory-core-llm 的未软删密钥 ID。
func listInternalMemoryLLMKeys(ctx context.Context, store *model.Store) ([]uint, error) {
	admin, err := store.GetUserByUsername(ctx, "admin")
	if err != nil {
		if model.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get admin user for internal memory keys: %w", err)
	}
	keys, err := store.ListAPIKeysByOwner(ctx, admin.ID)
	if err != nil {
		return nil, fmt.Errorf("list admin api keys: %w", err)
	}
	ids := make([]uint, 0, len(keys))
	for i := range keys {
		k := &keys[i]
		if k.Name == internalMemoryLLMKeyName && !apiKeySoftDeleted(k) {
			ids = append(ids, k.ID)
		}
	}
	return ids, nil
}

func apiKeySoftDeleted(k *model.APIKey) bool {
	if !k.DeletedAt.Valid || k.DeletedAt.Time.IsZero() {
		return false
	}
	t := k.DeletedAt.Time
	sentinel := t.Year() == 1970 && t.Month() == time.January && t.Day() == 1 &&
		t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0
	return !sentinel
}

var (
	_ memory.UserDirectory    = memoryUserDirectory{}
	_ memory.MappingRepo      = memoryUserMappingRepo{}
	_ memory.UserMappingStore = memoryUserMappingStore{}
)
