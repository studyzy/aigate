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

// 黑盒单测：OIDC 客户端密钥（settings.oidc_client_secret）纳入明文迁移、主密钥轮换
// 与逐列密文分类计数。

import (
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/model"
)

// insertOIDCSecretRow 直接写入设置行的 oidc_client_secret 原始列值（绕过应用层加密）。
func insertOIDCSecretRow(t *testing.T, db *gorm.DB, value string) uint {
	t.Helper()
	row := &model.Setting{OIDCClientSecret: value}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("insert settings oidc row: %v", err)
	}
	return row.ID
}

// readOIDCSecretValue 从表侧直读设置行的 oidc_client_secret 原值。
func readOIDCSecretValue(t *testing.T, db *gorm.DB, id uint) string {
	t.Helper()
	var row model.Setting
	if err := db.First(&row, id).Error; err != nil {
		t.Fatalf("read settings row %d: %v", id, err)
	}
	return row.OIDCClientSecret
}

// TestOIDCSecretReencryptAndRotate 覆盖：
// 明文 oidc_client_secret 经 ReencryptSecrets 就地加密（已封存的旧钥行跳过）；
// 切换主密钥后 RotateSecrets 把旧钥密文轮换为当前钥密文，去掉旧钥仍可解；
// CountSecretRows 返回该列（索引 5）且计数正确。
func TestOIDCSecretReencryptAndRotate(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	store, dsn := newTestStoreAt(t)
	db := openReadDB(t, dsn)
	ctx := testCtx()

	// 旧密钥 A 封存的旧钥密文行（轮换前不动它）。
	if err := crypto.Configure(testMasterKey, ""); err != nil {
		t.Fatalf("configure legacy master key: %v", err)
	}
	oldCipher, err := crypto.Seal("oidc-legacy-v2")
	if err != nil {
		t.Fatalf("seal legacy oidc secret: %v", err)
	}
	oldID := insertOIDCSecretRow(t, db, oldCipher)
	plainID := insertOIDCSecretRow(t, db, "oidc-plain-secret")

	// 明文 → 密文迁移：明文行被加密，已封存行与空 smtp 列计入 skipped。
	migrated, skipped, failed, err := model.ReencryptSecrets(ctx, store)
	if err != nil {
		t.Fatalf("ReencryptSecrets: %v", err)
	}
	if migrated != 1 || skipped != 5 || failed != 0 {
		t.Fatalf("ReencryptSecrets = (migrated=%d skipped=%d failed=%d), want (1,5,0)", migrated, skipped, failed)
	}
	rawPlain := readOIDCSecretValue(t, db, plainID)
	if !crypto.IsSealed(rawPlain) {
		t.Fatalf("oidc_client_secret not sealed after migration: %q", rawPlain)
	}
	if plain, err := crypto.Open(rawPlain); err != nil || plain != "oidc-plain-secret" {
		t.Fatalf("migrated oidc secret decrypts to (%q, %v), want (oidc-plain-secret, nil)", plain, err)
	}
	if got := readOIDCSecretValue(t, db, oldID); got != oldCipher {
		t.Fatalf("ReencryptSecrets rewrote an already sealed oidc row: %q -> %q", oldCipher, got)
	}

	// 双密钥窗口：current=B, previous=A。两行旧钥密文都轮换为当前密钥。
	if err := crypto.Configure(otherMasterKey, testMasterKey); err != nil {
		t.Fatalf("configure rotation keys: %v", err)
	}
	result, err := model.RotateSecrets(ctx, store)
	if err != nil {
		t.Fatalf("RotateSecrets: %v", err)
	}
	if result.Migrated != 2 || result.Skipped != 0 || result.Unrecoverable != 0 || result.Failed != 0 {
		t.Fatalf("RotateSecrets = %+v, want migrated=2 skipped=0 unrecoverable=0 failed=0", result)
	}

	currentPrefix := crypto.CiphertextPrefixV2 + crypto.KeyID() + ":"
	for _, want := range []struct {
		id    uint
		plain string
	}{{plainID, "oidc-plain-secret"}, {oldID, "oidc-legacy-v2"}} {
		raw := readOIDCSecretValue(t, db, want.id)
		if !strings.HasPrefix(raw, currentPrefix) {
			t.Fatalf("settings row %d not rotated to current key ciphertext: %q", want.id, raw)
		}
	}

	// 去掉旧密钥 A 后仍可解，且两行都是当前密钥 B 的 enc:v2 密文。
	if err := crypto.Configure(otherMasterKey, ""); err != nil {
		t.Fatalf("drop previous master key: %v", err)
	}
	for _, want := range []struct {
		id    uint
		plain string
	}{{plainID, "oidc-plain-secret"}, {oldID, "oidc-legacy-v2"}} {
		raw := readOIDCSecretValue(t, db, want.id)
		if plain, err := crypto.Open(raw); err != nil || plain != want.plain {
			t.Fatalf("settings row %d unreadable after dropping previous key: (%q, %v)", want.id, plain, err)
		}
	}

	counts, err := model.CountSecretRows(ctx, store)
	if err != nil {
		t.Fatalf("CountSecretRows: %v", err)
	}
	if len(counts) != 8 {
		t.Fatalf("CountSecretRows len = %d, want 8", len(counts))
	}
	got := counts[5]
	want := model.SecretColumnCounts{Table: "settings", Column: "oidc_client_secret", CurrentKey: 2}
	if got != want {
		t.Fatalf("CountSecretRows[5] = %+v, want %+v", got, want)
	}
}
