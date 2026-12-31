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

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/logger"
)

// 助手全局配置的固定行 ID 与默认值。
const (
	assistantConfigRowID                         uint = 1
	assistantConfigDefaultRiskThreshold               = 80
	assistantConfigDefaultApprovalTimeoutSeconds      = 600
	assistantInternalKeyName                          = "管理助手（自动创建）"
)

// ErrAssistantConfigConflict 表示配置版本乐观锁冲突（并发保存时另一请求已先写入）。
// 调用方应重新读取配置后再保存，绝不能覆盖较新的配置。
var ErrAssistantConfigConflict = errors.New("assistant config version conflict")

// AssistantConfigInput 是保存管理助手全局配置的入参。
// ActorAdminID 是当前操作管理员：配置的 UpdatedBy 与（创建/重建时）内部密钥的属主。
type AssistantConfigInput struct {
	Enabled                bool
	ServiceModelID         uint
	ReviewerServiceModelID uint
	RiskThreshold          int
	ApprovalTimeoutSeconds int
	RebuildInternalKey     bool
	ActorAdminID           uint
}

// defaultAssistantConfig 返回配置行尚不存在时的稳定默认值（不落库）。
func defaultAssistantConfig() *AssistantConfig {
	return &AssistantConfig{
		ID:                     assistantConfigRowID,
		Enabled:                false,
		RiskThreshold:          assistantConfigDefaultRiskThreshold,
		ApprovalTimeoutSeconds: assistantConfigDefaultApprovalTimeoutSeconds,
	}
}

// GetAssistantConfig 读取管理助手全局配置。配置行不存在时返回稳定默认值
// （Enabled=false、RiskThreshold=80、ApprovalTimeoutSeconds=600、Version=0），不创建行。
func (s *Store) GetAssistantConfig(ctx context.Context) (*AssistantConfig, error) {
	cfg, _, err := s.loadAssistantConfig(ctx)
	return cfg, err
}

// loadAssistantConfig 读取配置行并返回是否存在；不存在时返回默认值与 false。
func (s *Store) loadAssistantConfig(ctx context.Context) (*AssistantConfig, bool, error) {
	var cfg AssistantConfig
	if err := s.db.WithContext(ctx).First(&cfg, assistantConfigRowID).Error; err != nil {
		if IsNotFound(err) {
			return defaultAssistantConfig(), false, nil
		}
		return nil, false, fmt.Errorf("get assistant config: %w", err)
	}
	return &cfg, true, nil
}

// SaveAssistantConfig 在一个事务内校验并保存助手配置，同时同步内部专用密钥：
//   - Enabled=true 且无可用密钥（或 RebuildInternalKey=true）：在当前操作管理员名下创建/重建密钥
//     （属主=ActorAdminID、GroupID=属主当前分组、Enabled=true、绑定助手/审查模型并去重），旧 token 作废；
//   - Enabled=true 且已有可用密钥且未显式重建：沿用原属主与密钥，仅补入缺失的模型绑定；
//   - Enabled=false：只保存配置，不创建也不改动内部密钥。
//
// 版本号在事务开始前读取并作为乐观锁条件，失败时整体回滚（返回 ErrAssistantConfigConflict 可重试）。
func (s *Store) SaveAssistantConfig(ctx context.Context, in AssistantConfigInput) (*AssistantConfig, error) {
	if err := validateAssistantConfigInput(in); err != nil {
		return nil, err
	}
	current, exists, err := s.loadAssistantConfig(ctx)
	if err != nil {
		return nil, err
	}
	expectedVersion := current.Version
	desired := assistantConfigBindingIDs(in.ServiceModelID, in.ReviewerServiceModelID)

	var saved AssistantConfig
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		actor, err := loadAssistantConfigActorTx(tx, in.ActorAdminID)
		if err != nil {
			return err
		}
		if err := validateAssistantConfigModelsTx(tx, desired); err != nil {
			return err
		}
		now := s.pgTime(time.Now())
		next := *current
		next.Enabled = in.Enabled
		next.ServiceModelID = in.ServiceModelID
		next.ReviewerServiceModelID = in.ReviewerServiceModelID
		next.RiskThreshold = in.RiskThreshold
		next.ApprovalTimeoutSeconds = in.ApprovalTimeoutSeconds
		next.UpdatedBy = in.ActorAdminID
		next.Version = expectedVersion + 1
		next.UpdatedAt = now
		if in.Enabled {
			if err := syncAssistantInternalKeyTx(ctx, tx, &next, in, actor, desired); err != nil {
				return err
			}
		}
		if !exists {
			next.ID = assistantConfigRowID
			next.CreatedAt = now
			if err := tx.Create(&next).Error; err != nil {
				if IsDuplicated(err) {
					return ErrAssistantConfigConflict
				}
				return fmt.Errorf("create assistant config: %w", err)
			}
		} else {
			res := tx.Model(&AssistantConfig{}).
				Where("id = ? AND version = ?", assistantConfigRowID, expectedVersion).
				Updates(map[string]any{
					"enabled":                   next.Enabled,
					"service_model_id":          next.ServiceModelID,
					"reviewer_service_model_id": next.ReviewerServiceModelID,
					"risk_threshold":            next.RiskThreshold,
					"approval_timeout_seconds":  next.ApprovalTimeoutSeconds,
					"internal_key_id":           next.InternalKeyID,
					"internal_key_enc":          next.InternalKeyEnc,
					"updated_by":                next.UpdatedBy,
					"version":                   next.Version,
					"updated_at":                now,
				})
			if res.Error != nil {
				return fmt.Errorf("update assistant config: %w", res.Error)
			}
			if res.RowsAffected == 0 {
				return ErrAssistantConfigConflict
			}
		}
		saved = next
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

// validateAssistantConfigInput 校验配置标量范围与必填字段（模型存在性/启用/协议由上层校验，
// 模型绑定存在性在事务内校验）。
func validateAssistantConfigInput(in AssistantConfigInput) error {
	if in.ServiceModelID == 0 {
		return invalidInput("service_model_id is required")
	}
	if in.RiskThreshold < 0 || in.RiskThreshold > 100 {
		return invalidInput("risk_threshold must be between 0 and 100")
	}
	if in.ApprovalTimeoutSeconds < 30 || in.ApprovalTimeoutSeconds > 1800 {
		return invalidInput("approval_timeout_seconds must be between 30 and 1800")
	}
	if in.ActorAdminID == 0 {
		return invalidInput("actor_admin_id is required")
	}
	return nil
}

// loadAssistantConfigActorTx 在事务内读取当前操作管理员。
func loadAssistantConfigActorTx(tx *gorm.DB, actorID uint) (*User, error) {
	var actor User
	if err := tx.First(&actor, actorID).Error; err != nil {
		if IsNotFound(err) {
			return nil, invalidInput("actor admin %d not found", actorID)
		}
		return nil, fmt.Errorf("get assistant config actor %d: %w", actorID, err)
	}
	return &actor, nil
}

// assistantConfigBindingIDs 返回内部密钥应绑定的模型集合（助手模型 + 审查模型，去重且忽略 0）。
func assistantConfigBindingIDs(serviceModelID, reviewerServiceModelID uint) []uint {
	ids := make([]uint, 0, 2)
	if serviceModelID != 0 {
		ids = append(ids, serviceModelID)
	}
	if reviewerServiceModelID != 0 && reviewerServiceModelID != serviceModelID {
		ids = append(ids, reviewerServiceModelID)
	}
	return ids
}

// validateAssistantConfigModelsTx 校验配置引用的下游服务模型存在。
func validateAssistantConfigModelsTx(tx *gorm.DB, ids []uint) error {
	for _, id := range ids {
		if err := ensureServiceModelExists(tx, id); err != nil {
			return err
		}
	}
	return nil
}

// assistantInternalKeyState 校验内部密钥的可用状态（不检查模型绑定）：
// 密钥存在且启用、未过期、属主存在且启用、保存的密文可解且哈希与 proxy_token_hash 一致。
// 返回 (key, owner, reason, err)：reason 为空表示可用；err 仅用于存储/查询错误。
func assistantInternalKeyState(ctx context.Context, db *gorm.DB, cfg *AssistantConfig) (*APIKey, *User, string, error) {
	if cfg == nil || cfg.InternalKeyID == 0 {
		return nil, nil, "internal key missing", nil
	}
	var key APIKey
	if err := db.WithContext(ctx).First(&key, cfg.InternalKeyID).Error; err != nil {
		if IsNotFound(err) {
			return nil, nil, "internal key missing", nil
		}
		return nil, nil, "", fmt.Errorf("get assistant internal key %d: %w", cfg.InternalKeyID, err)
	}
	if !key.Enabled {
		return &key, nil, "internal key disabled", nil
	}
	if key.ExpiresAt != nil && !time.Now().Before(*key.ExpiresAt) {
		return &key, nil, "internal key expired", nil
	}
	var owner User
	if err := db.WithContext(ctx).First(&owner, key.UserID).Error; err != nil {
		if IsNotFound(err) {
			return &key, nil, "internal key owner disabled", nil
		}
		return &key, nil, "", fmt.Errorf("get assistant internal key owner %d: %w", key.UserID, err)
	}
	if !owner.Enabled {
		return &key, &owner, "internal key owner disabled", nil
	}
	plain, err := crypto.Open(cfg.InternalKeyEnc)
	if err != nil {
		return &key, &owner, "internal key decrypt failed", nil
	}
	if HashToken(plain) != key.ProxyTokenHash {
		return &key, &owner, "internal key mismatch", nil
	}
	return &key, &owner, "", nil
}

// assistantKeyBindingIDs 返回密钥当前活跃的下游模型绑定 ID。
func assistantKeyBindingIDs(ctx context.Context, db *gorm.DB, keyID uint) ([]uint, error) {
	var ids []uint
	if err := db.WithContext(ctx).Model(&APIKeyServiceModel{}).
		Where("api_key_id = ?", keyID).
		Pluck("model_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list assistant key bindings for key %d: %w", keyID, err)
	}
	return ids, nil
}

// assistantKeyHasBindings 判断密钥绑定是否包含全部必需模型；service_model_id=0 通配绑定视为全部包含。
func assistantKeyHasBindings(ctx context.Context, db *gorm.DB, keyID uint, required []uint) (bool, error) {
	if len(required) == 0 {
		return false, nil
	}
	ids, err := assistantKeyBindingIDs(ctx, db, keyID)
	if err != nil {
		return false, err
	}
	bound := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		if id == 0 {
			return true, nil
		}
		bound[id] = struct{}{}
	}
	for _, id := range required {
		if _, ok := bound[id]; !ok {
			return false, nil
		}
	}
	return true, nil
}

// AssistantKeyReady 判定配置对应的内部密钥是否就绪，返回 (就绪, 英文原因)。
// 就绪要求：密钥存在且启用、未过期、属主存在且启用、保存密文可解且哈希与 proxy_token_hash
// 一致、绑定包含当前助手与审查模型（service_model_id=0 通配绑定视为包含）。
// 配置 Enabled 开关不参与本判定（由调用方结合 enabled 决定是否可用）。
func (s *Store) AssistantKeyReady(ctx context.Context, cfg *AssistantConfig) (bool, string) {
	if cfg == nil {
		return false, "internal key missing"
	}
	_, _, reason, err := assistantInternalKeyState(ctx, s.db, cfg)
	if err != nil {
		logger.Warn("assistant internal key readiness lookup failed", "error", err)
		return false, "internal key lookup failed"
	}
	if reason != "" {
		return false, reason
	}
	if cfg.ServiceModelID == 0 {
		return false, "internal key binding missing"
	}
	required := assistantConfigBindingIDs(cfg.ServiceModelID, cfg.ReviewerServiceModelID)
	ok, err := assistantKeyHasBindings(ctx, s.db, cfg.InternalKeyID, required)
	if err != nil {
		logger.Warn("assistant internal key binding lookup failed", "error", err)
		return false, "internal key lookup failed"
	}
	if !ok {
		return false, "internal key binding missing"
	}
	return true, ""
}

// syncAssistantInternalKeyTx 在保存配置的事务内同步内部密钥：
// 可用且未要求重建时沿用原密钥只补绑定；否则以当前操作管理员为属主创建/重建密钥。
func syncAssistantInternalKeyTx(
	ctx context.Context,
	tx *gorm.DB,
	cfg *AssistantConfig,
	in AssistantConfigInput,
	actor *User,
	desired []uint,
) error {
	key, owner, reason, err := assistantInternalKeyState(ctx, tx, cfg)
	if err != nil {
		return err
	}
	if !in.RebuildInternalKey && reason == "" {
		// 已有可用密钥：沿用属主与密钥，仅补入缺失的模型绑定。
		if owner == nil {
			return fmt.Errorf("assistant internal key %d has no owner", key.ID)
		}
		if err := validateAssistantKeyBindingsForOwner(ctx, tx, owner.ID, key.GroupID, desired); err != nil {
			return err
		}
		return addAssistantKeyBindingsTx(ctx, tx, key.ID, desired)
	}
	if !actor.Enabled {
		return invalidInput("actor admin %d is disabled", actor.ID)
	}
	if err := validateAssistantKeyBindingsForOwner(ctx, tx, actor.ID, actor.GroupID, desired); err != nil {
		return err
	}
	plain, hash, prefix, err := GenerateToken(TokenPrefixKey)
	if err != nil {
		return fmt.Errorf("generate assistant internal key token: %w", err)
	}
	sealed, err := crypto.Seal(plain)
	if err != nil {
		return fmt.Errorf("seal assistant internal key token: %w", err)
	}
	if key != nil {
		// 原子更换哈希/前缀/密文并归当前操作管理员名下：旧 token 立即失效（同一行原地更新）。
		if err := tx.Model(&APIKey{}).Where("id = ?", key.ID).Updates(map[string]any{
			"proxy_token_hash":   hash,
			"proxy_token_prefix": prefix,
			"user_id":            actor.ID,
			"group_id":           actor.GroupID,
			"enabled":            true,
			"expires_at":         nil,
			"expired_at":         nil,
			"updated_at":         pgTimeForDialect(dialectOfDB(tx), time.Now()),
		}).Error; err != nil {
			return fmt.Errorf("rebuild assistant internal key %d: %w", key.ID, err)
		}
		cfg.InternalKeyID = key.ID
		cfg.InternalKeyEnc = sealed
		return replaceAssistantKeyBindingsTx(ctx, tx, key.ID, desired)
	}
	newKey := &APIKey{
		Name:             assistantInternalKeyName,
		UserID:           actor.ID,
		GroupID:          actor.GroupID,
		ProxyTokenHash:   hash,
		ProxyTokenPrefix: prefix,
		Enabled:          true,
	}
	if err := tx.Create(newKey).Error; err != nil {
		return fmt.Errorf("create assistant internal key: %w", err)
	}
	cfg.InternalKeyID = newKey.ID
	cfg.InternalKeyEnc = sealed
	return replaceAssistantKeyBindingsTx(ctx, tx, newKey.ID, desired)
}

// validateAssistantKeyBindingsForOwner 复用密钥页同一口径校验绑定不超出属主有效允许模型集合。
func validateAssistantKeyBindingsForOwner(
	ctx context.Context,
	tx *gorm.DB,
	ownerID, groupID uint,
	bindings []uint,
) error {
	msg, err := (&Store{db: tx, dialect: dialectOfDB(tx)}).ValidateKeyBindingModelScope(ctx, ownerID, groupID, bindings)
	if err != nil {
		return fmt.Errorf("validate assistant key binding scope: %w", err)
	}
	if msg != "" {
		return invalidInput("%s", msg)
	}
	return nil
}

// addAssistantKeyBindingsTx 仅补入缺失的模型绑定：保留已有绑定（含通配 0），不删除旧绑定。
func addAssistantKeyBindingsTx(ctx context.Context, tx *gorm.DB, keyID uint, desired []uint) error {
	existing, err := assistantKeyBindingIDs(ctx, tx, keyID)
	if err != nil {
		return err
	}
	bound := make(map[uint]struct{}, len(existing))
	for _, id := range existing {
		if id == 0 {
			// 通配绑定已覆盖全部下游模型，无需再添加。
			return nil
		}
		bound[id] = struct{}{}
	}
	for _, id := range desired {
		if _, ok := bound[id]; ok {
			continue
		}
		row := &APIKeyServiceModel{APIKeyID: keyID, ServiceModelID: id}
		if err := tx.Create(row).Error; err != nil {
			return fmt.Errorf("add assistant key service model %d: %w", id, err)
		}
		bound[id] = struct{}{}
	}
	return nil
}

// replaceAssistantKeyBindingsTx 整体替换密钥绑定为给定模型集合（重建密钥时使用）。
func replaceAssistantKeyBindingsTx(ctx context.Context, tx *gorm.DB, keyID uint, desired []uint) error {
	if err := tx.WithContext(ctx).Where("api_key_id = ?", keyID).Delete(&APIKeyServiceModel{}).Error; err != nil {
		return fmt.Errorf("clear assistant key service model bindings: %w", err)
	}
	for _, id := range desired {
		if id != 0 {
			if err := ensureServiceModelExists(tx, id); err != nil {
				return err
			}
		}
		row := &APIKeyServiceModel{APIKeyID: keyID, ServiceModelID: id}
		if err := tx.Create(row).Error; err != nil {
			return fmt.Errorf("create assistant key service model binding %d: %w", id, err)
		}
	}
	return nil
}
