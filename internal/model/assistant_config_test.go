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

package model_test

// 管理助手模型层单测：配置读写、内部专用密钥生命周期（创建/沿用/重建/同步绑定/就绪判定）
// 以及新加密列纳入 ReencryptSecrets / RotateSecrets。

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
)

// assistantConfigFixture 是一组助手配置测试夹具：一个主管理员与一个备用管理员分属不同分组，
// 以及一个助手模型与一个审查模型。
type assistantConfigFixture struct {
	store    *model.Store
	dsn      string
	group    *model.Group
	group2   *model.Group
	admin    *model.User
	admin2   *model.User
	service  *model.AIModel
	reviewer *model.AIModel
}

// newAssistantConfigFixture 创建隔离的 SQLite Store 与助手配置测试夹具。
func newAssistantConfigFixture(t *testing.T) *assistantConfigFixture {
	t.Helper()
	store, dsn := newTestStoreAt(t)
	group := mustCreateGroup(t, store, &model.Group{Name: "assistant-config-group"})
	group2 := mustCreateGroup(t, store, &model.Group{Name: "assistant-config-group-2"})
	admin := &model.User{
		Username: "assistant-config-admin",
		Role:     model.RoleAdmin,
		GroupID:  group.ID,
		Enabled:  true,
	}
	if err := store.CreateUser(testCtx(), admin); err != nil {
		t.Fatalf("create assistant config admin: %v", err)
	}
	admin2 := &model.User{
		Username: "assistant-config-admin-2",
		Role:     model.RoleAdmin,
		GroupID:  group2.ID,
		Enabled:  true,
	}
	if err := store.CreateUser(testCtx(), admin2); err != nil {
		t.Fatalf("create second assistant config admin: %v", err)
	}
	return &assistantConfigFixture{
		store:    store,
		dsn:      dsn,
		group:    group,
		group2:   group2,
		admin:    admin,
		admin2:   admin2,
		service:  mustCreateServiceModel(t, store, "assistant-config-service"),
		reviewer: mustCreateServiceModel(t, store, "assistant-config-reviewer"),
	}
}

// assistantConfigEnableInput 构造启用助手配置并绑定助手与审查模型的保存输入。
func assistantConfigEnableInput(f *assistantConfigFixture, actorID uint) model.AssistantConfigInput {
	return model.AssistantConfigInput{
		Enabled:                true,
		ServiceModelID:         f.service.ID,
		ReviewerServiceModelID: f.reviewer.ID,
		RiskThreshold:          70,
		ApprovalTimeoutSeconds: 300,
		ActorAdminID:           actorID,
	}
}

// assistantConfigDecisionReviewer 创建一个单一决策协议叶子的 mode=decisions 服务模型。
func assistantConfigDecisionReviewer(t *testing.T, store *model.Store) uint {
	t.Helper()
	up := &model.AIModel{
		Provider:  "test-provider",
		ModelID:   "assistant-config-decision-up",
		ModelName: "assistant-config-decision-up",
		URL:       "https://upstream.test/v1",
		Protocols: []string{protocol.TypeOpenAIDecisions},
		Enabled:   true,
		QuotaDay:  -1,
	}
	if err := store.CreateProviderModel(testCtx(), up); err != nil {
		t.Fatalf("create decision upstream: %v", err)
	}
	svc := mustCreateServiceModel(t, store, "assistant-config-decision-reviewer")
	if err := store.CreateAIModelTarget(testCtx(), &model.AIModelTarget{
		RouterID: svc.ID, UpstreamID: up.ID, Enabled: true,
	}); err != nil {
		t.Fatalf("create decision target: %v", err)
	}
	protocols, err := store.ServiceModelProtocols(testCtx(), []uint{svc.ID})
	if err != nil {
		t.Fatalf("ServiceModelProtocols: %v", err)
	}
	if list := protocols[svc.ID]; len(list) != 1 || list[0] != protocol.TypeOpenAIDecisions {
		t.Fatalf("decision reviewer protocols = %v, want [%s]", list, protocol.TypeOpenAIDecisions)
	}
	return svc.ID
}

// assistantConfigBindingSet 通过助手密钥的下游模型列表构造绑定集合。
func assistantConfigBindingSet(t *testing.T, store *model.Store, keyID uint) map[uint]bool {
	t.Helper()
	rows, err := store.ListKeyServiceModels(testCtx(), keyID, false)
	if err != nil {
		t.Fatalf("ListKeyServiceModels(%d): %v", keyID, err)
	}
	set := make(map[uint]bool, len(rows))
	for _, row := range rows {
		set[row.ID] = true
	}
	return set
}

// assistantConfigKeyPlain 解密配置中保存的内部密钥密文并返回明文。
func assistantConfigKeyPlain(t *testing.T, cfg *model.AssistantConfig) string {
	t.Helper()
	plain, err := crypto.Open(cfg.InternalKeyEnc)
	if err != nil {
		t.Fatalf("decrypt internal key ciphertext: %v", err)
	}
	return plain
}

// assistantConfigInsertApproval 直接写入一条待审批记录（用于覆盖 arguments_enc 迁移/轮换）。
func assistantConfigInsertApproval(t *testing.T, db *gorm.DB, id, argumentsEnc string) {
	t.Helper()
	row := &model.AssistantApproval{
		ID:           id,
		SessionID:    "assistant-config-session",
		RunID:        "assistant-config-run",
		ToolCallID:   "assistant-config-call",
		ToolName:     "aigate_keys",
		Operation:    "GET /admin/keys",
		ArgsSHA256:   strings.Repeat("a", 64),
		ArgumentsEnc: argumentsEnc,
		ModeSnapshot: "manual",
		Status:       "pending",
		ExpiresAt:    time.Now().Add(time.Hour),
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("insert assistant approval row: %v", err)
	}
}

// assistantConfigApprovalEnc 从表侧直读待审批记录的密文列。
func assistantConfigApprovalEnc(t *testing.T, db *gorm.DB, id string) string {
	t.Helper()
	var row model.AssistantApproval
	if err := db.First(&row, "id = ?", id).Error; err != nil {
		t.Fatalf("read assistant approval row %q: %v", id, err)
	}
	return row.ArgumentsEnc
}

// TestAssistantConfigEnableCreatesInternalKey 覆盖默认行、首次启用创建专用密钥：
// 密钥行落库且属主/分组/启用状态/名称/绑定正确，密文可解且哈希一致，就绪判定通过。
func TestAssistantConfigEnableCreatesInternalKey(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	if err := crypto.Configure(testMasterKey, ""); err != nil {
		t.Fatalf("configure master key: %v", err)
	}
	f := newAssistantConfigFixture(t)
	ctx := testCtx()

	before, err := f.store.GetAssistantConfig(ctx)
	if err != nil {
		t.Fatalf("GetAssistantConfig: %v", err)
	}
	if before.Enabled || before.RiskThreshold != 80 || before.ApprovalTimeoutSeconds != 600 || before.Version != 0 {
		t.Fatalf("default assistant config = %+v, want disabled defaults 80/600/version 0", before)
	}

	saved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
	if err != nil {
		t.Fatalf("SaveAssistantConfig: %v", err)
	}
	if !saved.Enabled || saved.ServiceModelID != f.service.ID || saved.ReviewerServiceModelID != f.reviewer.ID ||
		saved.RiskThreshold != 70 || saved.ApprovalTimeoutSeconds != 300 || saved.UpdatedBy != f.admin.ID ||
		saved.Version != 1 {
		t.Fatalf("saved assistant config = %+v", saved)
	}
	if saved.InternalKeyID == 0 || !strings.HasPrefix(saved.InternalKeyEnc, crypto.CiphertextPrefixV2) {
		t.Fatalf("internal key fields = (%d, %q), want id and v2 ciphertext", saved.InternalKeyID, saved.InternalKeyEnc)
	}

	key, err := f.store.GetAPIKeyByID(ctx, saved.InternalKeyID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID: %v", err)
	}
	if key.UserID != f.admin.ID || key.GroupID != f.group.ID || !key.Enabled || key.Name != "管理助手（自动创建）" {
		t.Fatalf("internal key = %+v, want owner %d group %d enabled with default name", key, f.admin.ID, f.group.ID)
	}
	if key.ExpiresAt != nil {
		t.Fatalf("internal key expires_at = %v, want nil", key.ExpiresAt)
	}
	plain := assistantConfigKeyPlain(t, saved)
	if !strings.HasPrefix(plain, model.TokenPrefixKey) {
		t.Fatalf("internal key plaintext = %q, want sk-ag- prefix", plain)
	}
	if model.HashToken(plain) != key.ProxyTokenHash {
		t.Fatalf("internal key hash mismatch: HashToken(plain) != proxy_token_hash")
	}

	// keys 表确有该行（表侧确认一次落库）。
	db := openReadDB(t, f.dsn)
	if n := countRows(t, db, &model.APIKey{}, "id = ?", key.ID); n != 1 {
		t.Fatalf("keys rows for id %d = %d, want 1", key.ID, n)
	}
	if n := countRows(t, db, &model.AssistantConfig{}, "id = ?", 1); n != 1 {
		t.Fatalf("assistant_config rows = %d, want 1", n)
	}

	if got := assistantConfigBindingSet(t, f.store, key.ID); !got[f.service.ID] || !got[f.reviewer.ID] || len(got) != 2 {
		t.Fatalf("internal key bindings = %v, want {%d, %d}", got, f.service.ID, f.reviewer.ID)
	}
	ready, reason := f.store.AssistantKeyReady(ctx, saved)
	if !ready || reason != "" {
		t.Fatalf("AssistantKeyReady = (%v, %q), want (true, \"\")", ready, reason)
	}
}

// TestAssistantConfigResaveKeepsReadyKey 覆盖已有就绪密钥再次保存：不重复创建、不改属主与密钥，
// 仅更新标量配置与 UpdatedBy，Version 递增。
func TestAssistantConfigResaveKeepsReadyKey(t *testing.T) {
	t.Parallel()

	f := newAssistantConfigFixture(t)
	ctx := testCtx()

	first, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
	if err != nil {
		t.Fatalf("SaveAssistantConfig(first): %v", err)
	}
	firstKey, err := f.store.GetAPIKeyByID(ctx, first.InternalKeyID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID(first): %v", err)
	}

	in := assistantConfigEnableInput(f, f.admin2.ID)
	in.RiskThreshold = 80
	in.ApprovalTimeoutSeconds = 600
	second, err := f.store.SaveAssistantConfig(ctx, in)
	if err != nil {
		t.Fatalf("SaveAssistantConfig(second): %v", err)
	}
	if second.InternalKeyID != first.InternalKeyID || second.InternalKeyEnc != first.InternalKeyEnc {
		t.Fatalf("resave changed internal key: (%d, enc changed=%v), want reuse %d",
			second.InternalKeyID, second.InternalKeyEnc != first.InternalKeyEnc, first.InternalKeyID)
	}
	if second.UpdatedBy != f.admin2.ID || second.Version != first.Version+1 {
		t.Fatalf("second config updated_by/version = (%d, %d), want (%d, %d)",
			second.UpdatedBy, second.Version, f.admin2.ID, first.Version+1)
	}
	key, err := f.store.GetAPIKeyByID(ctx, second.InternalKeyID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID(second): %v", err)
	}
	if key.UserID != f.admin.ID || key.ProxyTokenHash != firstKey.ProxyTokenHash {
		t.Fatalf("resave changed owner or token hash: %+v vs %+v", key, firstKey)
	}
	db := openReadDB(t, f.dsn)
	if n := countRows(t, db, &model.APIKey{}, ""); n != 1 {
		t.Fatalf("keys rows = %d, want 1 (no duplicate key)", n)
	}
	if ready, reason := f.store.AssistantKeyReady(ctx, second); !ready || reason != "" {
		t.Fatalf("AssistantKeyReady after resave = (%v, %q), want (true, \"\")", ready, reason)
	}
}

// TestAssistantConfigRebuildReplacesKey 覆盖显式 RebuildInternalKey：原子更换哈希/密文/属主，
// 旧 token 失效、新明文与哈希一致、绑定归到当前管理员分组且配置版本递增。
func TestAssistantConfigRebuildReplacesKey(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	if err := crypto.Configure(testMasterKey, ""); err != nil {
		t.Fatalf("configure master key: %v", err)
	}
	f := newAssistantConfigFixture(t)
	ctx := testCtx()

	first, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
	if err != nil {
		t.Fatalf("SaveAssistantConfig(first): %v", err)
	}
	oldKey, err := f.store.GetAPIKeyByID(ctx, first.InternalKeyID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID(first): %v", err)
	}
	oldPlain := assistantConfigKeyPlain(t, first)

	in := assistantConfigEnableInput(f, f.admin2.ID)
	in.RebuildInternalKey = true
	rebuilt, err := f.store.SaveAssistantConfig(ctx, in)
	if err != nil {
		t.Fatalf("SaveAssistantConfig(rebuild): %v", err)
	}
	if rebuilt.Version != first.Version+1 {
		t.Fatalf("rebuilt version = %d, want %d", rebuilt.Version, first.Version+1)
	}
	key, err := f.store.GetAPIKeyByID(ctx, rebuilt.InternalKeyID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID(rebuild): %v", err)
	}
	if key.ID != oldKey.ID {
		t.Fatalf("rebuild key id = %d, want reuse existing key row %d", key.ID, oldKey.ID)
	}
	if key.UserID != f.admin2.ID || key.GroupID != f.group2.ID {
		t.Fatalf("rebuilt key owner/group = (%d, %d), want (%d, %d)",
			key.UserID, key.GroupID, f.admin2.ID, f.group2.ID)
	}
	if key.ProxyTokenHash == oldKey.ProxyTokenHash {
		t.Fatal("rebuild kept old token hash, want new hash")
	}
	newPlain := assistantConfigKeyPlain(t, rebuilt)
	if newPlain == oldPlain {
		t.Fatal("rebuild kept old plaintext token, want new token")
	}
	if model.HashToken(newPlain) != key.ProxyTokenHash {
		t.Fatal("rebuilt internal key plaintext hash mismatch")
	}
	if !strings.HasPrefix(rebuilt.InternalKeyEnc, crypto.CiphertextPrefixV2) {
		t.Fatalf("rebuilt ciphertext = %q, want sealed", rebuilt.InternalKeyEnc)
	}
	if _, err := f.store.GetAPIKeyByTokenHash(ctx, oldKey.ProxyTokenHash); !model.IsNotFound(err) {
		t.Fatalf("old token hash lookup = %v, want IsNotFound (old token invalidated)", err)
	}
	if found, err := f.store.GetAPIKeyByTokenHash(ctx, key.ProxyTokenHash); err != nil || found.ID != key.ID {
		t.Fatalf("new token hash lookup = (%+v, %v), want key %d", found, err, key.ID)
	}
	if ready, reason := f.store.AssistantKeyReady(ctx, rebuilt); !ready || reason != "" {
		t.Fatalf("AssistantKeyReady after rebuild = (%v, %q), want (true, \"\")", ready, reason)
	}
}

// TestAssistantConfigModelChangeSyncsBindings 覆盖模型变更自动同步绑定：密钥沿用，
// 新模型自动补入绑定；审查模型与助手模型相同时绑定去重。
func TestAssistantConfigModelChangeSyncsBindings(t *testing.T) {
	t.Parallel()

	f := newAssistantConfigFixture(t)
	ctx := testCtx()
	nextService := mustCreateServiceModel(t, f.store, "assistant-config-service-next")

	in := assistantConfigEnableInput(f, f.admin.ID)
	in.ReviewerServiceModelID = 0
	first, err := f.store.SaveAssistantConfig(ctx, in)
	if err != nil {
		t.Fatalf("SaveAssistantConfig(first): %v", err)
	}

	changed := in
	changed.ServiceModelID = nextService.ID
	changed.ReviewerServiceModelID = nextService.ID
	saved, err := f.store.SaveAssistantConfig(ctx, changed)
	if err != nil {
		t.Fatalf("SaveAssistantConfig(changed): %v", err)
	}
	if saved.InternalKeyID != first.InternalKeyID {
		t.Fatalf("model change replaced internal key: %d -> %d", first.InternalKeyID, saved.InternalKeyID)
	}
	bindings := assistantConfigBindingSet(t, f.store, saved.InternalKeyID)
	if !bindings[nextService.ID] {
		t.Fatalf("bindings = %v, want new model %d", bindings, nextService.ID)
	}
	if ready, reason := f.store.AssistantKeyReady(ctx, saved); !ready || reason != "" {
		t.Fatalf("AssistantKeyReady after model change = (%v, %q), want (true, \"\")", ready, reason)
	}
	db := openReadDB(t, f.dsn)
	if n := countRows(t, db, &model.APIKeyServiceModel{},
		"api_key_id = ? AND model_id = ?", saved.InternalKeyID, nextService.ID); n != 1 {
		t.Fatalf("deduped binding rows for model %d = %d, want 1", nextService.ID, n)
	}
}

// TestAssistantConfigRejectsModelOutsideOwnerScope 覆盖保存时复用密钥可见性校验：
// 属主允许模型集合不包含目标模型时拒绝且整体回滚、不创建密钥。
func TestAssistantConfigRejectsModelOutsideOwnerScope(t *testing.T) {
	t.Parallel()

	f := newAssistantConfigFixture(t)
	ctx := testCtx()
	restricted := &model.User{
		Username:        "assistant-config-restricted-admin",
		Role:            model.RoleAdmin,
		GroupID:         f.group.ID,
		Enabled:         true,
		AllowedModelIDs: model.ModelIDList{f.service.ID},
	}
	if err := f.store.CreateUser(ctx, restricted); err != nil {
		t.Fatalf("create restricted admin: %v", err)
	}

	in := assistantConfigEnableInput(f, restricted.ID)
	in.ServiceModelID = f.reviewer.ID
	in.ReviewerServiceModelID = 0
	if _, err := f.store.SaveAssistantConfig(ctx, in); err == nil {
		t.Fatal("SaveAssistantConfig(out-of-scope model) succeeded, want validation error")
	} else if !model.IsValidationError(err) || !strings.Contains(err.Error(), "not available for this user") {
		t.Fatalf("SaveAssistantConfig(out-of-scope model) err = %v, want validation error about model scope", err)
	}
	cfg, err := f.store.GetAssistantConfig(ctx)
	if err != nil {
		t.Fatalf("GetAssistantConfig after failed save: %v", err)
	}
	if cfg.Enabled || cfg.Version != 0 {
		t.Fatalf("failed save persisted config: %+v", cfg)
	}
	db := openReadDB(t, f.dsn)
	if n := countRows(t, db, &model.APIKey{}, ""); n != 0 {
		t.Fatalf("keys rows after failed save = %d, want 0", n)
	}

	in.ServiceModelID = f.service.ID
	saved, err := f.store.SaveAssistantConfig(ctx, in)
	if err != nil {
		t.Fatalf("SaveAssistantConfig(in-scope model): %v", err)
	}
	if ready, reason := f.store.AssistantKeyReady(ctx, saved); !ready || reason != "" {
		t.Fatalf("AssistantKeyReady = (%v, %q), want (true, \"\")", ready, reason)
	}
}

// TestAssistantConfigKeyReadinessReasons 覆盖内部密钥失活/被改动后的未就绪判定与原因，
// 以及重新保存自动修复（删除/停用/过期/轮换/绑定缺失/属主停用/解密失败）。
func TestAssistantConfigKeyReadinessReasons(t *testing.T) {
	ctx := testCtx()
	t.Cleanup(func() { _ = crypto.Configure("", "") })

	t.Run("deleted key then resave rebuilds", func(t *testing.T) {
		f := newAssistantConfigFixture(t)
		saved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig: %v", err)
		}
		oldID := saved.InternalKeyID
		if err := f.store.DeleteAPIKey(ctx, oldID); err != nil {
			t.Fatalf("DeleteAPIKey: %v", err)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, saved); ready || reason != "internal key missing" {
			t.Fatalf("AssistantKeyReady(deleted) = (%v, %q), want (false, \"internal key missing\")", ready, reason)
		}
		rebuilt, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig(after delete): %v", err)
		}
		if rebuilt.InternalKeyID == 0 || rebuilt.InternalKeyID == oldID {
			t.Fatalf("rebuilt internal key id = %d, want a new key row (old %d deleted)", rebuilt.InternalKeyID, oldID)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, rebuilt); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(rebuilt) = (%v, %q), want (true, \"\")", ready, reason)
		}
	})

	t.Run("disabled key then resave re-enables", func(t *testing.T) {
		f := newAssistantConfigFixture(t)
		saved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig: %v", err)
		}
		if _, err := f.store.UpdateAPIKey(ctx, saved.InternalKeyID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable internal key: %v", err)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, saved); ready || reason != "internal key disabled" {
			t.Fatalf("AssistantKeyReady(disabled) = (%v, %q), want (false, \"internal key disabled\")", ready, reason)
		}
		resaved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig(after disable): %v", err)
		}
		key, err := f.store.GetAPIKeyByID(ctx, resaved.InternalKeyID)
		if err != nil {
			t.Fatalf("GetAPIKeyByID: %v", err)
		}
		if !key.Enabled {
			t.Fatal("resave did not re-enable unusable internal key")
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, resaved); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(re-enabled) = (%v, %q), want (true, \"\")", ready, reason)
		}
	})

	t.Run("expired key then resave clears expiry", func(t *testing.T) {
		f := newAssistantConfigFixture(t)
		saved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig: %v", err)
		}
		past := time.Now().Add(-time.Hour)
		if _, err := f.store.UpdateAPIKey(ctx, saved.InternalKeyID, map[string]any{"expires_at": past}); err != nil {
			t.Fatalf("expire internal key: %v", err)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, saved); ready || reason != "internal key expired" {
			t.Fatalf("AssistantKeyReady(expired) = (%v, %q), want (false, \"internal key expired\")", ready, reason)
		}
		resaved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig(after expiry): %v", err)
		}
		key, err := f.store.GetAPIKeyByID(ctx, resaved.InternalKeyID)
		if err != nil {
			t.Fatalf("GetAPIKeyByID: %v", err)
		}
		if key.ExpiresAt != nil {
			t.Fatalf("resave kept expires_at = %v, want cleared", key.ExpiresAt)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, resaved); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(rebuilt) = (%v, %q), want (true, \"\")", ready, reason)
		}
	})

	t.Run("rotated key hash mismatch then resave fixes", func(t *testing.T) {
		f := newAssistantConfigFixture(t)
		saved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig: %v", err)
		}
		if _, _, err := f.store.RotateAPIKey(ctx, saved.InternalKeyID); err != nil {
			t.Fatalf("RotateAPIKey: %v", err)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, saved); ready || reason != "internal key mismatch" {
			t.Fatalf("AssistantKeyReady(rotated) = (%v, %q), want (false, \"internal key mismatch\")", ready, reason)
		}
		resaved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig(after rotate): %v", err)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, resaved); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(fixed) = (%v, %q), want (true, \"\")", ready, reason)
		}
	})

	t.Run("missing binding then resave restores without dropping others", func(t *testing.T) {
		f := newAssistantConfigFixture(t)
		extra := mustCreateServiceModel(t, f.store, "assistant-config-extra")
		saved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig: %v", err)
		}
		if err := f.store.ReplaceKeyServiceModels(ctx, saved.InternalKeyID, []uint{extra.ID}); err != nil {
			t.Fatalf("ReplaceKeyServiceModels: %v", err)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, saved); ready || reason != "internal key binding missing" {
			t.Fatalf("AssistantKeyReady(missing binding) = (%v, %q), want (false, \"internal key binding missing\")", ready, reason)
		}
		resaved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig(after missing binding): %v", err)
		}
		bindings := assistantConfigBindingSet(t, f.store, resaved.InternalKeyID)
		for _, want := range []uint{extra.ID, f.service.ID, f.reviewer.ID} {
			if !bindings[want] {
				t.Fatalf("bindings = %v, want model %d preserved/restored", bindings, want)
			}
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, resaved); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(restored) = (%v, %q), want (true, \"\")", ready, reason)
		}
	})

	t.Run("owner disabled then resave rebuilds under actor", func(t *testing.T) {
		f := newAssistantConfigFixture(t)
		saved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig: %v", err)
		}
		if _, err := f.store.UpdateUser(ctx, f.admin.ID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable owner: %v", err)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, saved); ready || reason != "internal key owner disabled" {
			t.Fatalf("AssistantKeyReady(owner disabled) = (%v, %q), want (false, \"internal key owner disabled\")", ready, reason)
		}
		resaved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin2.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig(after owner disable): %v", err)
		}
		key, err := f.store.GetAPIKeyByID(ctx, resaved.InternalKeyID)
		if err != nil {
			t.Fatalf("GetAPIKeyByID: %v", err)
		}
		if key.UserID != f.admin2.ID || key.GroupID != f.group2.ID {
			t.Fatalf("rebuild owner/group = (%d, %d), want (%d, %d)", key.UserID, key.GroupID, f.admin2.ID, f.group2.ID)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, resaved); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(rebuilt) = (%v, %q), want (true, \"\")", ready, reason)
		}
	})

	t.Run("decrypt failure", func(t *testing.T) {
		t.Cleanup(func() { _ = crypto.Configure("", "") })
		if err := crypto.Configure(testMasterKey, ""); err != nil {
			t.Fatalf("configure master key: %v", err)
		}
		f := newAssistantConfigFixture(t)
		saved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig: %v", err)
		}
		db := openReadDB(t, f.dsn)
		corrupt := crypto.CiphertextPrefixV2 + rotateUnknownKeyID + ":AAAA"
		if err := db.Exec("UPDATE assistant_config SET internal_key_enc = ? WHERE id = 1", corrupt).Error; err != nil {
			t.Fatalf("corrupt internal_key_enc: %v", err)
		}
		cfg, err := f.store.GetAssistantConfig(ctx)
		if err != nil {
			t.Fatalf("GetAssistantConfig: %v", err)
		}
		if cfg.InternalKeyID != saved.InternalKeyID || cfg.InternalKeyEnc != corrupt {
			t.Fatalf("config after corrupt update = %+v, want preserved id and corrupt ciphertext", cfg)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, cfg); ready || reason != "internal key decrypt failed" {
			t.Fatalf("AssistantKeyReady(corrupt) = (%v, %q), want (false, \"internal key decrypt failed\")", ready, reason)
		}
	})
}

// TestAssistantKeyReadyWithDecisionReviewer 断言决策审查模型绑定与 chat 审查模型同口径：
// 绑定集合去重、0 通配绑定视为包含、缺失绑定原因与重存修复均一致。
func TestAssistantKeyReadyWithDecisionReviewer(t *testing.T) {
	t.Parallel()

	ctx := testCtx()

	t.Run("decision reviewer binding matches chat reviewer", func(t *testing.T) {
		f := newAssistantConfigFixture(t)
		decision := assistantConfigDecisionReviewer(t, f.store)
		in := assistantConfigEnableInput(f, f.admin.ID)
		in.ReviewerServiceModelID = decision
		saved, err := f.store.SaveAssistantConfig(ctx, in)
		if err != nil {
			t.Fatalf("SaveAssistantConfig(decision reviewer): %v", err)
		}
		if got := assistantConfigBindingSet(t, f.store, saved.InternalKeyID); len(got) != 2 ||
			!got[f.service.ID] || !got[decision] {
			t.Fatalf("decision reviewer bindings = %v, want {%d, %d}", got, f.service.ID, decision)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, saved); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(decision reviewer) = (%v, %q), want (true, \"\")", ready, reason)
		}
		db := openReadDB(t, f.dsn)
		if n := countRows(t, db, &model.APIKeyServiceModel{},
			"api_key_id = ? AND model_id = ?", saved.InternalKeyID, decision); n != 1 {
			t.Fatalf("decision reviewer binding rows = %d, want 1 (deduped)", n)
		}
		// chat 审查模型同样就绪，口径一致。
		chatFixture := newAssistantConfigFixture(t)
		chatSaved, err := chatFixture.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(chatFixture, chatFixture.admin.ID))
		if err != nil {
			t.Fatalf("SaveAssistantConfig(chat reviewer): %v", err)
		}
		if ready, reason := chatFixture.store.AssistantKeyReady(ctx, chatSaved); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(chat reviewer) = (%v, %q), want (true, \"\")", ready, reason)
		}
	})

	t.Run("reviewer 0 dedups to assistant model", func(t *testing.T) {
		f := newAssistantConfigFixture(t)
		// 库内另有决策服务模型，0 仍只绑定助手模型本身。
		assistantConfigDecisionReviewer(t, f.store)
		in := assistantConfigEnableInput(f, f.admin.ID)
		in.ReviewerServiceModelID = 0
		saved, err := f.store.SaveAssistantConfig(ctx, in)
		if err != nil {
			t.Fatalf("SaveAssistantConfig(reviewer=0): %v", err)
		}
		if got := assistantConfigBindingSet(t, f.store, saved.InternalKeyID); len(got) != 1 || !got[f.service.ID] {
			t.Fatalf("bindings with reviewer=0 = %v, want {%d}", got, f.service.ID)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, saved); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(reviewer=0) = (%v, %q), want (true, \"\")", ready, reason)
		}
	})

	t.Run("wildcard binding covers decision reviewer", func(t *testing.T) {
		f := newAssistantConfigFixture(t)
		decision := assistantConfigDecisionReviewer(t, f.store)
		in := assistantConfigEnableInput(f, f.admin.ID)
		in.ReviewerServiceModelID = decision
		saved, err := f.store.SaveAssistantConfig(ctx, in)
		if err != nil {
			t.Fatalf("SaveAssistantConfig: %v", err)
		}
		if err := f.store.ReplaceKeyServiceModels(ctx, saved.InternalKeyID, []uint{0}); err != nil {
			t.Fatalf("ReplaceKeyServiceModels(wildcard): %v", err)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, saved); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(wildcard) = (%v, %q), want (true, \"\")", ready, reason)
		}
	})

	t.Run("missing decision binding then resave restores", func(t *testing.T) {
		f := newAssistantConfigFixture(t)
		decision := assistantConfigDecisionReviewer(t, f.store)
		in := assistantConfigEnableInput(f, f.admin.ID)
		in.ReviewerServiceModelID = decision
		saved, err := f.store.SaveAssistantConfig(ctx, in)
		if err != nil {
			t.Fatalf("SaveAssistantConfig: %v", err)
		}
		if err := f.store.ReplaceKeyServiceModels(ctx, saved.InternalKeyID, []uint{f.service.ID}); err != nil {
			t.Fatalf("ReplaceKeyServiceModels(without decision): %v", err)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, saved); ready || reason != "internal key binding missing" {
			t.Fatalf("AssistantKeyReady(missing decision binding) = (%v, %q), want (false, \"internal key binding missing\")", ready, reason)
		}
		resaved, err := f.store.SaveAssistantConfig(ctx, in)
		if err != nil {
			t.Fatalf("SaveAssistantConfig(resave): %v", err)
		}
		if got := assistantConfigBindingSet(t, f.store, resaved.InternalKeyID); !got[f.service.ID] || !got[decision] {
			t.Fatalf("bindings after resave = %v, want {%d, %d}", got, f.service.ID, decision)
		}
		if ready, reason := f.store.AssistantKeyReady(ctx, resaved); !ready || reason != "" {
			t.Fatalf("AssistantKeyReady(resaved) = (%v, %q), want (true, \"\")", ready, reason)
		}
	})
}

// TestAssistantConfigConcurrentSaveVersioning 覆盖并发保存的版本乐观锁：
// 两个并发保存要么恰好一个成功、另一个版本冲突，要么顺序成功且版本各递增一次；
// 不得出现两份内部密钥或重复绑定。
func TestAssistantConfigConcurrentSaveVersioning(t *testing.T) {
	f := newAssistantConfigFixture(t)
	ctx := testCtx()
	first, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
	if err != nil {
		t.Fatalf("SaveAssistantConfig(initial): %v", err)
	}
	baseVersion := first.Version

	inputs := [2]model.AssistantConfigInput{
		assistantConfigEnableInput(f, f.admin.ID),
		assistantConfigEnableInput(f, f.admin.ID),
	}
	inputs[0].RiskThreshold = 40
	inputs[1].RiskThreshold = 60

	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]*model.AssistantConfig, len(inputs))
	errs := make([]error, len(inputs))
	wg.Add(len(inputs))
	for i := range inputs {
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = f.store.SaveAssistantConfig(ctx, inputs[i])
		}(i)
	}
	close(start)
	wg.Wait()

	successes := 0
	for i := range inputs {
		switch {
		case errs[i] == nil:
			successes++
			if results[i] == nil || results[i].Version <= baseVersion {
				t.Fatalf("save[%d] succeeded with version %+v, want > %d", i, results[i], baseVersion)
			}
		case errors.Is(errs[i], model.ErrAssistantConfigConflict):
			// 版本冲突：调用方可重读后重试。
		default:
			t.Fatalf("save[%d] unexpected error: %v", i, errs[i])
		}
	}
	if successes == 0 {
		t.Fatal("both concurrent saves failed, want at least one success")
	}
	final, err := f.store.GetAssistantConfig(ctx)
	if err != nil {
		t.Fatalf("GetAssistantConfig(final): %v", err)
	}
	if final.Version != baseVersion+successes {
		t.Fatalf("final version = %d, want %d (base %d + successes %d)",
			final.Version, baseVersion+successes, baseVersion, successes)
	}
	if final.RiskThreshold != 40 && final.RiskThreshold != 60 {
		t.Fatalf("final risk_threshold = %d, want one of the concurrent values", final.RiskThreshold)
	}
	db := openReadDB(t, f.dsn)
	if n := countRows(t, db, &model.APIKey{}, ""); n != 1 {
		t.Fatalf("keys rows after concurrent saves = %d, want 1", n)
	}
	if n := countRows(t, db, &model.APIKeyServiceModel{}, ""); n != 2 {
		t.Fatalf("key binding rows after concurrent saves = %d, want 2", n)
	}
	if ready, reason := f.store.AssistantKeyReady(ctx, final); !ready || reason != "" {
		t.Fatalf("AssistantKeyReady(final) = (%v, %q), want (true, \"\")", ready, reason)
	}
}

// TestAssistantConfigRotateSecretsCoversInternalKeyAndApproval 覆盖主密钥轮换包含
// assistant_config.internal_key_enc 与 assistant_approvals.arguments_enc：
// 轮换完成并移除旧主密钥后，内部密钥仍可解且就绪、待审批密文仍可解密回原明文。
func TestAssistantConfigRotateSecretsCoversInternalKeyAndApproval(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	ctx := testCtx()
	f := newAssistantConfigFixture(t)
	if err := crypto.Configure(testMasterKey, ""); err != nil {
		t.Fatalf("configure legacy master key: %v", err)
	}
	saved, err := f.store.SaveAssistantConfig(ctx, assistantConfigEnableInput(f, f.admin.ID))
	if err != nil {
		t.Fatalf("SaveAssistantConfig: %v", err)
	}
	approvalPlain := `{"request":{"method":"PUT","path":"/admin/keys/1"},"secrets":{"token":"value"}}`
	approvalEnc, err := crypto.Seal(approvalPlain)
	if err != nil {
		t.Fatalf("seal approval arguments: %v", err)
	}
	db := openReadDB(t, f.dsn)
	assistantConfigInsertApproval(t, db, "approval-rotate-1", approvalEnc)

	// 双密钥窗口：current=B，previous=A。
	if err := crypto.Configure(otherMasterKey, testMasterKey); err != nil {
		t.Fatalf("configure rotation keys: %v", err)
	}
	first, err := model.RotateSecrets(ctx, f.store)
	if err != nil {
		t.Fatalf("RotateSecrets: %v", err)
	}
	if first.Migrated != 2 || first.Skipped != 0 || first.Unrecoverable != 0 || first.Failed != 0 {
		t.Fatalf("RotateSecrets = %+v, want migrated=2 skipped=0 unrecoverable=0 failed=0", first)
	}

	// 移除旧主密钥后内部密钥与待审批密文仍可读。
	if err := crypto.Configure(otherMasterKey, ""); err != nil {
		t.Fatalf("drop previous master key: %v", err)
	}
	currentKeyPrefix := crypto.CiphertextPrefixV2 + crypto.KeyID() + ":"
	cfg, err := f.store.GetAssistantConfig(ctx)
	if err != nil {
		t.Fatalf("GetAssistantConfig after rotation: %v", err)
	}
	if cfg.InternalKeyID != saved.InternalKeyID {
		t.Fatalf("internal key id after rotation = %d, want %d", cfg.InternalKeyID, saved.InternalKeyID)
	}
	if !strings.HasPrefix(cfg.InternalKeyEnc, currentKeyPrefix) {
		t.Fatalf("internal_key_enc after rotation = %q, want prefix %q", cfg.InternalKeyEnc, currentKeyPrefix)
	}
	if ready, reason := f.store.AssistantKeyReady(ctx, cfg); !ready || reason != "" {
		t.Fatalf("AssistantKeyReady after dropping previous key = (%v, %q), want (true, \"\")", ready, reason)
	}
	rawApproval := assistantConfigApprovalEnc(t, db, "approval-rotate-1")
	if !strings.HasPrefix(rawApproval, currentKeyPrefix) {
		t.Fatalf("arguments_enc after rotation = %q, want prefix %q", rawApproval, currentKeyPrefix)
	}
	if plain, err := crypto.Open(rawApproval); err != nil || plain != approvalPlain {
		t.Fatalf("arguments_enc after rotation decrypts to (%q, %v), want (%q, nil)", plain, err, approvalPlain)
	}

	second, err := model.RotateSecrets(ctx, f.store)
	if err != nil {
		t.Fatalf("RotateSecrets (second run): %v", err)
	}
	if second.Migrated != 0 || second.Skipped != 2 || second.Unrecoverable != 0 || second.Failed != 0 {
		t.Fatalf("second RotateSecrets = %+v, want migrated=0 skipped=2", second)
	}
}

// TestAssistantConfigReencryptSecretsCoversInternalKeyAndApproval 覆盖明文→密文迁移包含
// 两列助手密文：明文行被就地加密且幂等。
func TestAssistantConfigReencryptSecretsCoversInternalKeyAndApproval(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	ctx := testCtx()
	f := newAssistantConfigFixture(t)
	if err := crypto.Configure(testMasterKey, ""); err != nil {
		t.Fatalf("configure master key: %v", err)
	}
	db := openReadDB(t, f.dsn)

	internalKeyPlain := "sk-ag-plaintext-assistant-internal-key"
	cfgRow := &model.AssistantConfig{
		ID:                     1,
		ServiceModelID:         f.service.ID,
		ReviewerServiceModelID: f.reviewer.ID,
		RiskThreshold:          80,
		ApprovalTimeoutSeconds: 600,
		InternalKeyEnc:         internalKeyPlain,
	}
	if err := db.Create(cfgRow).Error; err != nil {
		t.Fatalf("insert plaintext assistant config row: %v", err)
	}
	approvalPlain := `{"request":{"method":"PUT","path":"/admin/keys/1"}}`
	assistantConfigInsertApproval(t, db, "approval-reencrypt-1", approvalPlain)

	first, skipped, failed, err := model.ReencryptSecrets(ctx, f.store)
	if err != nil {
		t.Fatalf("ReencryptSecrets: %v", err)
	}
	if first != 2 || skipped != 0 || failed != 0 {
		t.Fatalf("ReencryptSecrets = (migrated=%d skipped=%d failed=%d), want (2, 0, 0)", first, skipped, failed)
	}
	cfg, err := f.store.GetAssistantConfig(ctx)
	if err != nil {
		t.Fatalf("GetAssistantConfig: %v", err)
	}
	if !strings.HasPrefix(cfg.InternalKeyEnc, crypto.CiphertextPrefixV2) {
		t.Fatalf("internal_key_enc = %q, want encrypted", cfg.InternalKeyEnc)
	}
	if plain, err := crypto.Open(cfg.InternalKeyEnc); err != nil || plain != internalKeyPlain {
		t.Fatalf("internal_key_enc decrypts to (%q, %v), want (%q, nil)", plain, err, internalKeyPlain)
	}
	rawApproval := assistantConfigApprovalEnc(t, db, "approval-reencrypt-1")
	if !strings.HasPrefix(rawApproval, crypto.CiphertextPrefixV2) {
		t.Fatalf("arguments_enc = %q, want encrypted", rawApproval)
	}
	if plain, err := crypto.Open(rawApproval); err != nil || plain != approvalPlain {
		t.Fatalf("arguments_enc decrypts to (%q, %v), want (%q, nil)", plain, err, approvalPlain)
	}

	second, skipped, failed, err := model.ReencryptSecrets(ctx, f.store)
	if err != nil {
		t.Fatalf("ReencryptSecrets (second run): %v", err)
	}
	if second != 0 || skipped != 2 || failed != 0 {
		t.Fatalf("second ReencryptSecrets = (%d, %d, %d), want (0, 2, 0)", second, skipped, failed)
	}
}
