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

// 黑盒单测：八列存量密文在国际/国密算法间的迁移、轮换与分类计数。
// 覆盖 ReencryptSecrets 双向转换（AES v2 ↔ SM4 v3）与 oidc_login_states.code_verifier 列、
// RotateSecrets 在 gm provider 下把历史 v2 AES 密文转换为 v3 SM4，以及 gm 模式下历史 AES
// 密文计入 UnknownKey。

import (
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/model"
)

// readOIDCLoginStateVerifier 从表侧直读 OIDC 登录状态行的 code_verifier 原值。
func readOIDCLoginStateVerifier(t *testing.T, db *gorm.DB, id uint) string {
	t.Helper()
	var row model.OIDCLoginState
	if err := db.First(&row, id).Error; err != nil {
		t.Fatalf("read oidc login state row %d: %v", id, err)
	}
	return row.CodeVerifier
}

// TestReencryptSecretsConvertsAESToGMAndOIDCLoginState 覆盖 ReencryptSecrets 在国际与国密
// provider 间双向重加密 webhooks.secret 与 oidc_login_states.code_verifier：
// 国际 v2 AES 转换为国密 v3 SM4，幂等重跑跳过；切回国际后 v3 SM4 转换回 v2 AES。
func TestReencryptSecretsConvertsAESToGMAndOIDCLoginState(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	store, dsn := newTestStoreAt(t)
	db := openReadDB(t, dsn)
	ctx := testCtx()

	if err := crypto.Configure(testMasterKey, ""); err != nil {
		t.Fatalf("configure international master key: %v", err)
	}
	webhookPlain := "webhook-secret-plain"
	sealedWebhook, err := crypto.Seal(webhookPlain)
	if err != nil {
		t.Fatalf("seal webhook secret: %v", err)
	}
	webhookID := insertSecretRow(t, db, "webhooks", sealedWebhook)

	verifierPlain := "pkce-code-verifier-plain"
	sealedVerifier, err := crypto.Seal(verifierPlain)
	if err != nil {
		t.Fatalf("seal code verifier: %v", err)
	}
	verifierID := insertOIDCLoginStateRow(t, db, sealedVerifier)

	if err := crypto.Configure(testMasterKey, "", crypto.ProviderGM); err != nil {
		t.Fatalf("configure gm master key: %v", err)
	}
	migrated, skipped, failed, err := model.ReencryptSecrets(ctx, store)
	if err != nil {
		t.Fatalf("ReencryptSecrets (gm): %v", err)
	}
	if migrated != 2 || skipped != 0 || failed != 0 {
		t.Fatalf("ReencryptSecrets (gm) = (migrated=%d skipped=%d failed=%d), want (2, 0, 0)", migrated, skipped, failed)
	}
	gmWebhook := readSecretValue(t, db, "webhooks", webhookID)
	gmVerifier := readOIDCLoginStateVerifier(t, db, verifierID)
	gmPrefix := crypto.CiphertextPrefixV3 + "sm4gcm:"
	for _, c := range []struct{ name, raw, plain string }{
		{"webhooks.secret", gmWebhook, webhookPlain},
		{"oidc_login_states.code_verifier", gmVerifier, verifierPlain},
	} {
		if !strings.HasPrefix(c.raw, gmPrefix) {
			t.Fatalf("%s not converted to GM ciphertext: %q", c.name, c.raw)
		}
		if plain, err := crypto.Open(c.raw); err != nil || plain != c.plain {
			t.Fatalf("%s decrypts to (%q, %v), want (%q, nil)", c.name, plain, err, c.plain)
		}
	}

	second, skipped, failed, err := model.ReencryptSecrets(ctx, store)
	if err != nil {
		t.Fatalf("ReencryptSecrets (gm second run): %v", err)
	}
	if second != 0 || skipped != 2 || failed != 0 {
		t.Fatalf("ReencryptSecrets (gm second run) = (migrated=%d skipped=%d failed=%d), want (0, 2, 0)", second, skipped, failed)
	}

	if err := crypto.Configure(testMasterKey, ""); err != nil {
		t.Fatalf("configure international master key again: %v", err)
	}
	migrated, skipped, failed, err = model.ReencryptSecrets(ctx, store)
	if err != nil {
		t.Fatalf("ReencryptSecrets (international): %v", err)
	}
	if migrated != 2 || skipped != 0 || failed != 0 {
		t.Fatalf("ReencryptSecrets (international) = (migrated=%d skipped=%d failed=%d), want (2, 0, 0)", migrated, skipped, failed)
	}
	aesWebhook := readSecretValue(t, db, "webhooks", webhookID)
	aesVerifier := readOIDCLoginStateVerifier(t, db, verifierID)
	for _, c := range []struct{ name, raw, plain string }{
		{"webhooks.secret", aesWebhook, webhookPlain},
		{"oidc_login_states.code_verifier", aesVerifier, verifierPlain},
	} {
		if !strings.HasPrefix(c.raw, crypto.CiphertextPrefixV2) {
			t.Fatalf("%s not converted back to AES ciphertext: %q", c.name, c.raw)
		}
		if plain, err := crypto.Open(c.raw); err != nil || plain != c.plain {
			t.Fatalf("%s (AES) decrypts to (%q, %v), want (%q, nil)", c.name, plain, err, c.plain)
		}
	}
}

// TestRotateSecretsConvertsGMToV3AndOIDCLoginState 覆盖 RotateSecrets 在 gm provider 下把
// 历史 v2 AES 密文的 webhooks.secret 与 oidc_login_states.code_verifier 轮换为 v3 SM4，
// 幂等重跑跳过。
func TestRotateSecretsConvertsGMToV3AndOIDCLoginState(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	store, dsn := newTestStoreAt(t)
	db := openReadDB(t, dsn)
	ctx := testCtx()

	if err := crypto.Configure(testMasterKey, ""); err != nil {
		t.Fatalf("configure international master key: %v", err)
	}
	webhookPlain := "rotate-webhook-plain"
	sealedWebhook, err := crypto.Seal(webhookPlain)
	if err != nil {
		t.Fatalf("seal webhook secret: %v", err)
	}
	webhookID := insertSecretRow(t, db, "webhooks", sealedWebhook)

	verifierPlain := "rotate-code-verifier-plain"
	sealedVerifier, err := crypto.Seal(verifierPlain)
	if err != nil {
		t.Fatalf("seal code verifier: %v", err)
	}
	verifierID := insertOIDCLoginStateRow(t, db, sealedVerifier)

	if err := crypto.Configure(testMasterKey, "", crypto.ProviderGM); err != nil {
		t.Fatalf("configure gm master key: %v", err)
	}
	first, err := model.RotateSecrets(ctx, store)
	if err != nil {
		t.Fatalf("RotateSecrets: %v", err)
	}
	if first.Migrated != 2 || first.Skipped != 0 || first.Unrecoverable != 0 || first.Failed != 0 {
		t.Fatalf("RotateSecrets = %+v, want migrated=2 skipped=0 unrecoverable=0 failed=0", first)
	}
	gmPrefix := crypto.CiphertextPrefixV3 + "sm4gcm:"
	gmWebhook := readSecretValue(t, db, "webhooks", webhookID)
	gmVerifier := readOIDCLoginStateVerifier(t, db, verifierID)
	for _, c := range []struct{ name, raw, plain string }{
		{"webhooks.secret", gmWebhook, webhookPlain},
		{"oidc_login_states.code_verifier", gmVerifier, verifierPlain},
	} {
		if !strings.HasPrefix(c.raw, gmPrefix) {
			t.Fatalf("%s not rotated to GM ciphertext: %q", c.name, c.raw)
		}
		if plain, err := crypto.Open(c.raw); err != nil || plain != c.plain {
			t.Fatalf("%s decrypts to (%q, %v), want (%q, nil)", c.name, plain, err, c.plain)
		}
	}

	second, err := model.RotateSecrets(ctx, store)
	if err != nil {
		t.Fatalf("RotateSecrets (second run): %v", err)
	}
	if second.Migrated != 0 || second.Skipped != 2 || second.Unrecoverable != 0 || second.Failed != 0 {
		t.Fatalf("second RotateSecrets = %+v, want migrated=0 skipped=2 unrecoverable=0 failed=0", second)
	}
}

// TestCountSecretRowsGMClassifiesLegacyAESAsUnknown 覆盖 gm 模式下的分类口径：
// 当前 gm provider 封存的 v3 SM4 计入 CurrentKey，v1 恒计入 LegacyV1，
// 国际模式封存的 v2 AES 与未知 key-id 计入 UnknownKey，明文计入 Plaintext。
func TestCountSecretRowsGMClassifiesLegacyAESAsUnknown(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	store, dsn := newTestStoreAt(t)
	db := openReadDB(t, dsn)
	ctx := testCtx()

	if err := crypto.Configure(testMasterKey, ""); err != nil {
		t.Fatalf("configure international master key: %v", err)
	}
	aesV2, err := crypto.Seal("aes-v2-value")
	if err != nil {
		t.Fatalf("seal international ciphertext: %v", err)
	}
	legacyV1 := legacyV1Ciphertext(t, testMasterKey, "legacy-v1-value")

	if err := crypto.Configure(testMasterKey, "", crypto.ProviderGM); err != nil {
		t.Fatalf("configure gm master key: %v", err)
	}
	gmV3, err := crypto.Seal("gm-v3-value")
	if err != nil {
		t.Fatalf("seal gm ciphertext: %v", err)
	}
	unknown := crypto.CiphertextPrefixV2 + rotateUnknownKeyID + ":AAAA"
	for _, value := range []string{"plain-value", aesV2, legacyV1, gmV3, unknown} {
		insertSecretRow(t, db, "credentials", value)
	}

	counts, err := model.CountSecretRows(ctx, store)
	if err != nil {
		t.Fatalf("CountSecretRows: %v", err)
	}
	if len(counts) == 0 || counts[0].Table != "credentials" || counts[0].Column != "secrets_json" {
		t.Fatalf("CountSecretRows first item = %+v, want credentials.secrets_json", counts)
	}
	got := counts[0]
	if got.Plaintext != 1 || got.CurrentKey != 1 || got.LegacyV1 != 1 || got.UnknownKey != 2 {
		t.Fatalf("credentials classification in gm = %+v, want plaintext=1 currentKey=1 legacyV1=1 unknownKey=2", got)
	}
}

// TestCountSecretRowsGMRejectsMalformedAndUnknownAlgV3WithCurrentKeyID 覆盖 gm 分类与
// crypto.IsTargetCiphertext 共用判定：带当前 SM4 key-id 但算法未知或结构畸形的 v3 密文
// 不是当前目标密文，计入 UnknownKey 而非 CurrentKey。
func TestCountSecretRowsGMRejectsMalformedAndUnknownAlgV3WithCurrentKeyID(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	store, dsn := newTestStoreAt(t)
	db := openReadDB(t, dsn)
	ctx := testCtx()

	if err := crypto.Configure(testMasterKey, "", crypto.ProviderGM); err != nil {
		t.Fatalf("configure gm master key: %v", err)
	}
	valid, err := crypto.Seal("gm-valid")
	if err != nil {
		t.Fatalf("seal gm ciphertext: %v", err)
	}
	id := crypto.KeyID()
	if id == "" {
		t.Fatal("gm KeyID is empty")
	}
	parts := strings.SplitN(valid, ":", 5)
	if len(parts) != 5 {
		t.Fatalf("sealed = %q, want 5 segments", valid)
	}
	payload := parts[4]
	unknownAlg := "enc:v3:unknown:" + id + ":" + payload
	malformed := "enc:v3:sm4gcm:" + id
	for _, value := range []string{valid, unknownAlg, malformed} {
		insertSecretRow(t, db, "credentials", value)
	}
	counts, err := model.CountSecretRows(ctx, store)
	if err != nil {
		t.Fatalf("CountSecretRows: %v", err)
	}
	got := counts[0]
	if got.CurrentKey != 1 || got.UnknownKey != 2 || got.Plaintext != 0 || got.LegacyV1 != 0 {
		t.Fatalf("credentials classification in gm = %+v, want currentKey=1 unknownKey=2 plaintext=0 legacyV1=0", got)
	}
}

// TestReencryptSecretsUndecryptableRowsFailWithoutBlocking 覆盖不可解密行（未知 key-id 与损坏
// v1 密文）计入 failed 且原值不变，同列其他健康行（明文与旧密钥 v2）仍照常迁移。
func TestReencryptSecretsUndecryptableRowsFailWithoutBlocking(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	store, dsn := newTestStoreAt(t)
	db := openReadDB(t, dsn)
	ctx := testCtx()

	if err := crypto.Configure(testMasterKey, ""); err != nil {
		t.Fatalf("configure previous master key: %v", err)
	}
	oldSealed, err := crypto.Seal("old-key-value")
	if err != nil {
		t.Fatalf("seal with previous key: %v", err)
	}
	if err := crypto.Configure(otherMasterKey, testMasterKey); err != nil {
		t.Fatalf("configure current+previous keys: %v", err)
	}
	corrupt := crypto.CiphertextPrefix + "AAAA"
	unknown := crypto.CiphertextPrefixV2 + rotateUnknownKeyID + ":AAAA"
	corruptID := insertSecretRow(t, db, "webhooks", corrupt)
	unknownID := insertSecretRow(t, db, "webhooks", unknown)
	oldID := insertSecretRow(t, db, "webhooks", oldSealed)
	plainID := insertSecretRow(t, db, "credentials", "plain-value")

	migrated, skipped, failed, err := model.ReencryptSecrets(ctx, store)
	if err != nil {
		t.Fatalf("ReencryptSecrets: %v", err)
	}
	if migrated != 2 || skipped != 0 || failed != 2 {
		t.Fatalf("ReencryptSecrets = (migrated=%d skipped=%d failed=%d), want (2, 0, 2)", migrated, skipped, failed)
	}
	if got := readSecretValue(t, db, "webhooks", corruptID); got != corrupt {
		t.Fatalf("corrupt row changed: got %q, want %q", got, corrupt)
	}
	if got := readSecretValue(t, db, "webhooks", unknownID); got != unknown {
		t.Fatalf("unknown-key row changed: got %q, want %q", got, unknown)
	}
	wantPrefix := crypto.CiphertextPrefixV2 + crypto.KeyID() + ":"
	newOld := readSecretValue(t, db, "webhooks", oldID)
	if !strings.HasPrefix(newOld, wantPrefix) {
		t.Fatalf("old-key row not migrated to current key: %q, want prefix %q", newOld, wantPrefix)
	}
	if plain, err := crypto.Open(newOld); err != nil || plain != "old-key-value" {
		t.Fatalf("old-key row decrypts to (%q, %v), want old-key-value", plain, err)
	}
	newPlain := readSecretValue(t, db, "credentials", plainID)
	if !strings.HasPrefix(newPlain, wantPrefix) {
		t.Fatalf("plaintext row not sealed: %q, want prefix %q", newPlain, wantPrefix)
	}
	if plain, err := crypto.Open(newPlain); err != nil || plain != "plain-value" {
		t.Fatalf("plaintext row decrypts to (%q, %v), want plain-value", plain, err)
	}
}
