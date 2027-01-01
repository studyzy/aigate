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
	"strings"
	"testing"

	"gorm.io/gorm"
)

// TestGetAPIKeyByTokenHash_SingleQueryAndSecuritySemantics 验证按 token 哈希查密钥
// 合并为单条 JOIN，且保持原有属主/软删/密钥启用的安全边界与未命中错误语义。
func TestGetAPIKeyByTokenHash_SingleQueryAndSecuritySemantics(t *testing.T) {
	store, rec := newLockCapturingStore(t)
	ctx := context.Background()

	newUser := func(name string, enabled bool) *User {
		u := &User{Username: name, Role: RoleUser, Enabled: enabled}
		if err := store.db.Create(u).Error; err != nil {
			t.Fatalf("create user %s: %v", name, err)
		}
		if !enabled {
			if err := store.db.Model(u).Update("enabled", false).Error; err != nil {
				t.Fatalf("disable user %s: %v", name, err)
			}
		}
		return u
	}
	newKey := func(ownerID uint, hash string, enabled bool) *APIKey {
		k := &APIKey{UserID: ownerID, ProxyTokenHash: hash, Name: hash, Enabled: enabled}
		if err := store.db.Create(k).Error; err != nil {
			t.Fatalf("create key %s: %v", hash, err)
		}
		if !enabled {
			if err := store.db.Model(k).Update("enabled", false).Error; err != nil {
				t.Fatalf("disable key %s: %v", hash, err)
			}
		}
		return k
	}

	u1 := newUser("auth-hash-u1", true)
	u2 := newUser("auth-hash-u2", false)
	u3 := newUser("auth-hash-u3", true)
	u4 := newUser("auth-hash-u4", true)
	u5 := newUser("auth-hash-u5", true)
	u6 := newUser("auth-hash-u6", true)

	k1 := newKey(u1.ID, strings.Repeat("a1", 32), true)
	newKey(u2.ID, strings.Repeat("b2", 32), true)
	k3 := newKey(u3.ID, strings.Repeat("c3", 32), true)
	k4 := newKey(u4.ID, strings.Repeat("d4", 32), true)
	k5 := newKey(u5.ID, strings.Repeat("e5", 32), true)
	// 密钥自身禁用但属主启用：GetAPIKeyByTokenHash 仍返回该 key（Enabled 由上层 authKey 检查）。
	newKey(u6.ID, strings.Repeat("f6", 32), false)

	if err := store.DeleteUser(ctx, u3.ID); err != nil {
		t.Fatalf("DeleteUser u3: %v", err)
	}
	if err := store.DeleteAPIKey(ctx, k4.ID); err != nil {
		t.Fatalf("DeleteAPIKey k4: %v", err)
	}
	if err := store.DeleteUser(ctx, u5.ID); err != nil {
		t.Fatalf("DeleteUser u5: %v", err)
	}
	// DeleteUser 会级联软删密钥；恢复 k5 使其保持活跃，单独检验 users.deleted_at 条件。
	if err := store.db.Unscoped().Model(&APIKey{}).Where("id = ?", k5.ID).
		Update("deleted_at", "1970-01-01 00:00:00").Error; err != nil {
		t.Fatalf("restore key of deleted user: %v", err)
	}

	rec.reset()
	got, err := store.GetAPIKeyByTokenHash(ctx, k1.ProxyTokenHash)
	if err != nil || got.ID != k1.ID {
		t.Fatalf("GetAPIKeyByTokenHash valid = (%+v, %v), want key %d", got, err, k1.ID)
	}
	if sqls := rec.all(); len(sqls) != 1 {
		t.Fatalf("GetAPIKeyByTokenHash emitted %d SQLs, want 1: %v", len(sqls), sqls)
	} else {
		plainSQL := strings.ReplaceAll(sqls[0], "`", "")
		if !strings.Contains(plainSQL, "api_keys.deleted_at") ||
			!strings.Contains(plainSQL, "users.deleted_at") ||
			!strings.Contains(plainSQL, "users.enabled") {
			t.Fatalf("auth SQL missing required filters: %s", sqls[0])
		}
	}

	for _, tc := range []struct {
		name string
		hash string
	}{
		{"missing", "h-missing"},
		{"disabled user", strings.Repeat("b2", 32)},
		{"deleted user with active key", k5.ProxyTokenHash},
		{"deleted user and key", k3.ProxyTokenHash},
		{"deleted key", strings.Repeat("d4", 32)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec.reset()
			_, err := store.GetAPIKeyByTokenHash(ctx, tc.hash)
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("GetAPIKeyByTokenHash err = %v, want gorm.ErrRecordNotFound", err)
			}
			if len(rec.all()) != 1 {
				t.Fatalf("emitted %d SQLs, want 1: %v", len(rec.all()), rec.all())
			}
		})
	}

	rec.reset()
	disabledKey, err := store.GetAPIKeyByTokenHash(ctx, strings.Repeat("f6", 32))
	if err != nil || disabledKey.Enabled {
		t.Fatalf("disabled key with enabled owner should be returned as-is, got (%+v, %v)", disabledKey, err)
	}
	if len(rec.all()) != 1 {
		t.Fatalf("disabled key lookup emitted %d SQLs, want 1", len(rec.all()))
	}
}

// TestLookupServiceModel_BindingQueryMerged 验证 LookupServiceModel 的通配/精确绑定
// 合并为一次 api_key_service_models 存在性查询。
func TestLookupServiceModel_BindingQueryMerged(t *testing.T) {
	store, rec := newLockCapturingStore(t)
	ctx := context.Background()

	u := &User{Username: "lookup-bind-user", Role: RoleUser, Enabled: true}
	if err := store.db.Create(u).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	svc := &AIModel{Name: "svc-b", ModelType: AIModelKindDown, Enabled: true, RoutingStrategy: "decision", RoutingStrategyArgs: "{}"}
	if err := store.CreateServiceModel(ctx, svc); err != nil {
		t.Fatalf("CreateServiceModel: %v", err)
	}
	up := &AIModel{Provider: "p", ModelID: "svc-b-up", ModelName: "up", URL: "https://u/v1",
		Protocols: []string{ModelTypeOpenAI}, QuotaDay: -1, Enabled: true}
	if err := store.CreateProviderModel(ctx, up); err != nil {
		t.Fatalf("CreateProviderModel: %v", err)
	}
	if err := store.CreateAIModelTarget(ctx, &AIModelTarget{RouterID: svc.ID, UpstreamID: up.ID, Priority: 1, Enabled: true}); err != nil {
		t.Fatalf("CreateAIModelTarget: %v", err)
	}

	boundKey := &APIKey{UserID: u.ID, Name: "bound", ProxyTokenHash: strings.Repeat("11", 32), Enabled: true}
	if err := store.db.Create(boundKey).Error; err != nil {
		t.Fatalf("create bound key: %v", err)
	}
	if err := store.db.Create(&APIKeyServiceModel{APIKeyID: boundKey.ID, ServiceModelID: svc.ID}).Error; err != nil {
		t.Fatalf("create binding: %v", err)
	}

	allKey := &APIKey{UserID: u.ID, Name: "all", ProxyTokenHash: strings.Repeat("22", 32), Enabled: true}
	if err := store.db.Create(allKey).Error; err != nil {
		t.Fatalf("create all-models key: %v", err)
	}
	if err := store.db.Create(&APIKeyServiceModel{APIKeyID: allKey.ID, ServiceModelID: 0}).Error; err != nil {
		t.Fatalf("create all-models binding: %v", err)
	}

	unboundKey := &APIKey{UserID: u.ID, Name: "unbound", ProxyTokenHash: strings.Repeat("33", 32), Enabled: true}
	if err := store.db.Create(unboundKey).Error; err != nil {
		t.Fatalf("create unbound key: %v", err)
	}

	countBindingSelects := func(sqls []string) int {
		n := 0
		for _, s := range sqls {
			if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(s)), "SELECT") && strings.Contains(s, "api_key_service_models") {
				n++
			}
		}
		return n
	}

	rec.reset()
	got, _, err := store.LookupServiceModel(ctx, boundKey, svc.Name)
	if err != nil || got.ID != svc.ID {
		t.Fatalf("LookupServiceModel bound = (%+v, %v), want svc %d", got, err, svc.ID)
	}
	if n := countBindingSelects(rec.all()); n != 1 {
		t.Fatalf("LookupServiceModel(bound) ran %d api_key_service_models SELECTs, want 1: %v", n, rec.all())
	}

	rec.reset()
	if _, _, err := store.LookupServiceModel(ctx, allKey, svc.Name); err != nil {
		t.Fatalf("LookupServiceModel(all) err = %v, want nil", err)
	}
	if n := countBindingSelects(rec.all()); n != 1 {
		t.Fatalf("LookupServiceModel(all) ran %d api_key_service_models SELECTs, want 1: %v", n, rec.all())
	}

	rec.reset()
	_, _, err = store.LookupServiceModel(ctx, unboundKey, svc.Name)
	if !errors.Is(err, ErrModelNotAllowed) {
		t.Fatalf("LookupServiceModel(unbound) err = %v, want ErrModelNotAllowed", err)
	}
	if n := countBindingSelects(rec.all()); n != 1 {
		t.Fatalf("LookupServiceModel(unbound) ran %d api_key_service_models SELECTs, want 1: %v", n, rec.all())
	}
}
