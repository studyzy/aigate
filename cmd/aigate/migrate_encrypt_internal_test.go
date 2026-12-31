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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// 单行加密失败（failed > 0）时 -migrate-encrypt 必须以非零错误退出，
// 否则 CI/自动化无法区分「完整迁移」与「仍有明文残留」。
func TestRunMigrateEncryptFailsOnUnsealedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "migrate.db")
	testdb.Seed(t, path)
	store, err := model.Open(model.DBTypeSQLite, testdb.DSN(path))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	cred := &model.Credential{
		Name: "legacy", SecretsJSON: `[{"key":"Authorization","value":"Bearer legacy-secret"}]`,
		Enabled: true, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := store.UnscopedDB().Create(cred).Error; err != nil {
		t.Fatalf("insert plaintext credential: %v", err)
	}
	// 只让该行的加密更新失败，ReencryptSecrets 会计 failed=1 且不返回 error。
	if err := store.UnscopedDB().Exec(
		`CREATE TRIGGER fail_migrate_update BEFORE UPDATE OF secrets_json ON credentials
		 BEGIN SELECT RAISE(ABORT, 'forced migration failure'); END;`,
	).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close test db: %v", err)
	}

	prevArgs := os.Args
	prevLoc := model.BusinessLocation()
	os.Args = []string{"aigate", "-db-type", "sqlite", "-db-dsn", path,
		"-master-key", strings.Repeat("a", 64), "-migrate-encrypt"}
	t.Cleanup(func() {
		os.Args = prevArgs
		model.SetLocation(prevLoc)
		if err := crypto.Configure("", ""); err != nil {
			t.Errorf("reset crypto: %v", err)
		}
	})

	err = run()
	if err == nil || !strings.Contains(err.Error(), "rows failed to encrypt") {
		t.Fatalf("run() = %v, want incomplete-migration error", err)
	}
	// 迁移失败后该行仍是明文，错误文案不会把它误报成成功。
	check, err := model.Open(model.DBTypeSQLite, testdb.DSN(path))
	if err != nil {
		t.Fatalf("reopen test db: %v", err)
	}
	defer func() { _ = check.Close() }()
	var got model.Credential
	if err := check.UnscopedDB().First(&got, cred.ID).Error; err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if crypto.IsSealed(got.SecretsJSON) {
		t.Fatal("row was sealed despite the forced failure")
	}
}

// 命令级验证 -crypto-provider gm 与 -migrate-encrypt 联动：存量 v2 AES 密文
// （含 oidc_login_states.code_verifier 列）迁移后转换为 v3 SM4 且可还原明文。
func TestRunMigrateEncryptConvertsLegacyCiphertextsToGM(t *testing.T) {
	masterKey := strings.Repeat("b", 64)
	path := filepath.Join(t.TempDir(), "migrate-gm.db")
	store, err := model.Open(model.DBTypeSQLite, path)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	if err := crypto.Configure(masterKey, ""); err != nil {
		t.Fatalf("configure international crypto: %v", err)
	}
	webhookPlain := "gm-webhook-secret-plain"
	sealedWebhook, err := crypto.Seal(webhookPlain)
	if err != nil {
		t.Fatalf("seal webhook secret: %v", err)
	}
	verifierPlain := "gm-pkce-code-verifier-plain"
	sealedVerifier, err := crypto.Seal(verifierPlain)
	if err != nil {
		t.Fatalf("seal code verifier: %v", err)
	}
	webhook := &model.Webhook{
		Name: "gm-migrate", URL: "https://example.com/hook", Secret: sealedWebhook,
		EventTypes: "[]", Enabled: true, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := store.UnscopedDB().Create(webhook).Error; err != nil {
		t.Fatalf("insert webhook row: %v", err)
	}
	loginState := &model.OIDCLoginState{
		StateHash: "gm-migrate-oidc-state", CodeVerifier: sealedVerifier,
		ExpiresAt: time.Now().UTC().Add(time.Hour), CreatedAt: time.Now().UTC(),
	}
	if err := store.UnscopedDB().Create(loginState).Error; err != nil {
		t.Fatalf("insert oidc login state row: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close test db: %v", err)
	}

	prevArgs := os.Args
	prevLoc := model.BusinessLocation()
	os.Args = []string{"aigate", "-db-type", "sqlite", "-db-dsn", path,
		"-master-key", masterKey, "-crypto-provider", "gm", "-migrate-encrypt"}
	t.Cleanup(func() {
		os.Args = prevArgs
		model.SetLocation(prevLoc)
		if err := crypto.Configure("", ""); err != nil {
			t.Errorf("reset crypto: %v", err)
		}
	})

	if err := run(); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	check, err := model.Open(model.DBTypeSQLite, path)
	if err != nil {
		t.Fatalf("reopen test db: %v", err)
	}
	defer func() { _ = check.Close() }()
	var gotWebhook model.Webhook
	if err := check.UnscopedDB().First(&gotWebhook, webhook.ID).Error; err != nil {
		t.Fatalf("read webhook: %v", err)
	}
	var gotState model.OIDCLoginState
	if err := check.UnscopedDB().First(&gotState, loginState.ID).Error; err != nil {
		t.Fatalf("read oidc login state: %v", err)
	}
	gmPrefix := crypto.CiphertextPrefixV3 + "sm4gcm:"
	for _, c := range []struct{ name, raw, plain string }{
		{"webhooks.secret", gotWebhook.Secret, webhookPlain},
		{"oidc_login_states.code_verifier", gotState.CodeVerifier, verifierPlain},
	} {
		if !strings.HasPrefix(c.raw, gmPrefix) {
			t.Fatalf("%s not converted to GM ciphertext: %q", c.name, c.raw)
		}
		if plain, err := crypto.Open(c.raw); err != nil || plain != c.plain {
			t.Fatalf("%s decrypts to (%q, %v), want (%q, nil)", c.name, plain, err, c.plain)
		}
	}
}

// 命令级回归：-dev 下明文落库的代理根 CA 私钥（settings.proxy_ca_key）经 -migrate-encrypt
// 按当前主密钥加密，迁移后仍可解密还原。
func TestRunMigrateEncryptSealsProxyCAKey(t *testing.T) {
	masterKey := strings.Repeat("c", 64)
	path := filepath.Join(t.TempDir(), "migrate-proxy-ca.db")
	store, err := model.Open(model.DBTypeSQLite, path)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	const plainKey = "-----BEGIN PRIVATE KEY-----\nproxy-ca-plain\n-----END PRIVATE KEY-----\n"
	if err := store.UnscopedDB().Create(&model.Setting{
		ID:          1,
		ProxyCACert: "CERTIFICATE-PEM",
		ProxyCAKey:  plainKey,
	}).Error; err != nil {
		t.Fatalf("insert settings row: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close test db: %v", err)
	}

	prevArgs := os.Args
	prevLoc := model.BusinessLocation()
	os.Args = []string{"aigate", "-db-type", "sqlite", "-db-dsn", path,
		"-master-key", masterKey, "-migrate-encrypt"}
	t.Cleanup(func() {
		os.Args = prevArgs
		model.SetLocation(prevLoc)
		if err := crypto.Configure("", ""); err != nil {
			t.Errorf("reset crypto: %v", err)
		}
	})

	if err := run(); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	check, err := model.Open(model.DBTypeSQLite, path)
	if err != nil {
		t.Fatalf("reopen test db: %v", err)
	}
	defer func() { _ = check.Close() }()
	var got model.Setting
	if err := check.UnscopedDB().First(&got, 1).Error; err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if !crypto.IsSealed(got.ProxyCAKey) {
		t.Fatalf("proxy_ca_key not sealed by -migrate-encrypt: %q", got.ProxyCAKey)
	}
	if plain, err := crypto.Open(got.ProxyCAKey); err != nil || plain != plainKey {
		t.Fatalf("proxy_ca_key decrypts to (%q, %v), want original plaintext", plain, err)
	}
}

// 初始化清理必须按启动逆序执行，并把同一个停机预算传给每个清理函数。
func TestRunCleanupExecutesInReverseOrder(t *testing.T) {
	var order []int
	var deadlines []bool
	cleanup := make([]func(context.Context), 0, 3)
	for i := 1; i <= 3; i++ {
		n := i
		cleanup = append(cleanup, func(ctx context.Context) {
			order = append(order, n)
			_, ok := ctx.Deadline()
			deadlines = append(deadlines, ok)
		})
	}
	runCleanup(cleanup)
	if len(order) != 3 || order[0] != 3 || order[1] != 2 || order[2] != 1 {
		t.Fatalf("cleanup order = %v, want [3 2 1]", order)
	}
	for i, ok := range deadlines {
		if !ok {
			t.Fatalf("cleanup[%d] ctx has no deadline", i)
		}
	}
}
