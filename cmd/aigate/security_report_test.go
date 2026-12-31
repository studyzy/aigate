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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/config"
	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// 合法的 64 位 hex 主密钥（解码后 32 字节），用于加密类断言。
const (
	reportTestKey         = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	reportTestPreviousKey = "b80039844abb5eb33ff10c29a0594a47f419324e12df71f7407d2155659ea15a"
)

// configureReportCrypto 配置指定密钥环，并在用例结束时恢复为未启用状态。
func configureReportCrypto(t *testing.T, current, previous string) {
	t.Helper()
	if err := crypto.Configure(current, previous); err != nil {
		t.Fatalf("configure crypto: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Configure("", "") })
}

// emptySecretCounts 返回 CountSecretRows 的固定八列（全零计数）。
func emptySecretCounts() []model.SecretColumnCounts {
	return []model.SecretColumnCounts{
		{Table: "credentials", Column: "secrets_json"},
		{Table: "webhooks", Column: "secret"},
		{Table: "settings", Column: "smtp_password"},
		{Table: "assistant_config", Column: "internal_key_enc"},
		{Table: "assistant_approvals", Column: "arguments_enc"},
		{Table: "settings", Column: "oidc_client_secret"},
		{Table: "oidc_login_states", Column: "code_verifier"},
		{Table: "settings", Column: "proxy_ca_key"},
	}
}

// findingAttrMap 把项的有序 key/value 对转成 map；奇数个属性直接判失败。
func findingAttrMap(t *testing.T, f securityFinding) map[string]any {
	t.Helper()
	if len(f.Attrs)%2 != 0 {
		t.Fatalf("check %q has odd attrs: %v", f.Check, f.Attrs)
	}
	m := make(map[string]any, len(f.Attrs)/2)
	for i := 0; i < len(f.Attrs); i += 2 {
		k, ok := f.Attrs[i].(string)
		if !ok {
			t.Fatalf("check %q attr key %d is not string: %v", f.Check, i, f.Attrs[i])
		}
		m[k] = f.Attrs[i+1]
	}
	return m
}

// assertFindingChecks 断言自检项名称与固定顺序。
func assertFindingChecks(t *testing.T, findings []securityFinding, want []string) {
	t.Helper()
	if len(findings) != len(want) {
		t.Fatalf("findings = %d (%v), want %d (%v)",
			len(findings), findingChecks(findings), len(want), want)
	}
	for i := range want {
		if findings[i].Check != want[i] {
			t.Errorf("findings[%d].Check = %q, want %q", i, findings[i].Check, want[i])
		}
	}
}

// findingChecks 仅用于失败信息展示。
func findingChecks(findings []securityFinding) []string {
	out := make([]string, len(findings))
	for i, f := range findings {
		out[i] = f.Check
	}
	return out
}

// TestBuildSecurityFindingsWarnings 逐项断言启动自检的告警判定与属性。
func TestBuildSecurityFindingsWarnings(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })

	t.Run("defaults without master key", func(t *testing.T) {
		configureReportCrypto(t, "", "")
		cfg := &config.Config{AllowPrivateUpstreamsSource: config.AllowPrivateSourceDefault}
		findings := buildSecurityFindings(cfg, bootstrapExisting, emptySecretCounts(), nil)
		assertFindingChecks(t, findings, []string{
			"mode", "encryption", "ssrf", "admin_bootstrap",
			"secret_rows", "secret_rows", "secret_rows", "secret_rows", "secret_rows", "secret_rows", "secret_rows", "secret_rows",
			"risky_flags",
		})

		if findings[0].Warn {
			t.Error("mode must never warn")
		}
		if got := findingAttrMap(t, findings[0])["dev"]; got != false {
			t.Errorf("mode.dev = %v, want false", got)
		}

		enc := findings[1]
		if !enc.Warn {
			t.Error("encryption must warn when no master key is configured")
		}
		em := findingAttrMap(t, enc)
		if em["enabled"] != false {
			t.Errorf("encryption.enabled = %v, want false", em["enabled"])
		}
		if em["key_id"] != "" {
			t.Errorf("encryption.key_id = %v, want empty", em["key_id"])
		}
		if em["previous_key_id"] != "" {
			t.Errorf("encryption.previous_key_id = %v, want empty", em["previous_key_id"])
		}
		if _, ok := em["rotation"]; ok {
			t.Errorf("encryption.rotation = %v, want absent without previous key", em["rotation"])
		}

		ssrf := findings[2]
		if ssrf.Warn {
			t.Error("ssrf must not warn when private upstreams are denied")
		}
		sm := findingAttrMap(t, ssrf)
		if sm["allow_private_upstreams"] != false {
			t.Errorf("ssrf.allow_private_upstreams = %v, want false", sm["allow_private_upstreams"])
		}
		if sm["source"] != config.AllowPrivateSourceDefault {
			t.Errorf("ssrf.source = %v, want %q", sm["source"], config.AllowPrivateSourceDefault)
		}

		admin := findings[3]
		if admin.Warn {
			t.Error("admin_bootstrap must not warn")
		}
		if got := findingAttrMap(t, admin)["outcome"]; got != string(bootstrapExisting) {
			t.Errorf("admin_bootstrap.outcome = %v, want %q", got, bootstrapExisting)
		}
		if _, ok := findingAttrMap(t, admin)["token"]; ok {
			t.Error("admin_bootstrap.token must be absent unless a token was generated")
		}

		for i, want := range emptySecretCounts() {
			f := findings[4+i]
			if f.Warn {
				t.Errorf("secret_rows[%s.%s] must not warn on empty counts", want.Table, want.Column)
			}
			m := findingAttrMap(t, f)
			if m["table"] != want.Table || m["column"] != want.Column {
				t.Errorf("secret_rows table/column = %v.%v, want %s.%s",
					m["table"], m["column"], want.Table, want.Column)
			}
			for _, key := range []string{"plaintext", "current_key", "legacy_v1", "unknown_key"} {
				if v, ok := m[key].(int); !ok || v != 0 {
					t.Errorf("secret_rows[%s.%s].%s = %v, want 0", want.Table, want.Column, key, m[key])
				}
			}
			if _, ok := m["action"]; ok {
				t.Errorf("secret_rows[%s.%s].action = %v, want absent without plaintext rows",
					want.Table, want.Column, m["action"])
			}
		}

		risky := findings[12]
		if risky.Warn {
			t.Error("risky_flags must not warn with default flags")
		}
		if got := findingAttrMap(t, risky)["metrics_public"]; got != false {
			t.Errorf("risky_flags.metrics_public = %v, want false", got)
		}
	})

	t.Run("enabled with current ciphertext only", func(t *testing.T) {
		configureReportCrypto(t, reportTestKey, reportTestPreviousKey)
		cfg := &config.Config{
			AllowPrivateUpstreams:       false,
			AllowPrivateUpstreamsSource: config.AllowPrivateSourceFlag,
			MetricsPublic:               true,
		}
		counts := emptySecretCounts()
		for i := range counts {
			counts[i].CurrentKey = 2
		}
		findings := buildSecurityFindings(cfg, bootstrapGenerated, counts, nil)
		assertFindingChecks(t, findings, []string{
			"mode", "encryption", "ssrf", "admin_bootstrap",
			"secret_rows", "secret_rows", "secret_rows", "secret_rows", "secret_rows", "secret_rows", "secret_rows", "secret_rows",
			"risky_flags",
		})

		enc := findings[1]
		if enc.Warn {
			t.Error("encryption must not warn when master key is configured")
		}
		em := findingAttrMap(t, enc)
		if em["enabled"] != true {
			t.Errorf("encryption.enabled = %v, want true", em["enabled"])
		}
		if em["key_id"] != crypto.KeyID() || em["key_id"] == "" {
			t.Errorf("encryption.key_id = %v, want current key id %q", em["key_id"], crypto.KeyID())
		}
		if em["previous_key_id"] != crypto.PreviousKeyID() || em["previous_key_id"] == "" {
			t.Errorf("encryption.previous_key_id = %v, want previous key id %q",
				em["previous_key_id"], crypto.PreviousKeyID())
		}
		if em["rotation"] != "on-startup" {
			t.Errorf("encryption.rotation = %v, want on-startup", em["rotation"])
		}

		if got := findingAttrMap(t, findings[3])["outcome"]; got != string(bootstrapGenerated) {
			t.Errorf("admin_bootstrap.outcome = %v, want %q", got, bootstrapGenerated)
		}
		if got := findingAttrMap(t, findings[3])["token"]; got != "printed once" {
			t.Errorf("admin_bootstrap.token = %v, want printed once", got)
		}
		for i := range counts {
			if findings[4+i].Warn {
				t.Errorf("secret_rows[%d] must not warn when all rows use the current key", i)
			}
			if _, ok := findingAttrMap(t, findings[4+i])["action"]; ok {
				t.Errorf("secret_rows[%d].action must be absent when no plaintext rows exist", i)
			}
		}
		if !findings[12].Warn {
			t.Error("risky_flags must warn when /metrics is public")
		}
		if got := findingAttrMap(t, findings[12])["metrics_public"]; got != true {
			t.Errorf("risky_flags.metrics_public = %v, want true", got)
		}
	})

	t.Run("plaintext rows warn", func(t *testing.T) {
		configureReportCrypto(t, reportTestKey, "")
		counts := emptySecretCounts()
		counts[0].Plaintext = 1
		findings := buildSecurityFindings(
			&config.Config{AllowPrivateUpstreamsSource: config.AllowPrivateSourceDefault},
			bootstrapExisting, counts, nil)
		if !findings[4].Warn {
			t.Error("secret_rows must warn on plaintext rows")
		}
		for i := 1; i < len(counts); i++ {
			if findings[4+i].Warn {
				t.Errorf("secret_rows[%d] must not warn without plaintext rows", i)
			}
		}
		if got := findingAttrMap(t, findings[4])["action"]; got != "run -migrate-encrypt" {
			t.Errorf("secret_rows[0].action = %v, want run -migrate-encrypt", got)
		}
		for i := 1; i < len(counts); i++ {
			if _, ok := findingAttrMap(t, findings[4+i])["action"]; ok {
				t.Errorf("secret_rows[%d].action must be absent without plaintext rows", i)
			}
		}
	})

	t.Run("legacy v1 rows warn", func(t *testing.T) {
		configureReportCrypto(t, reportTestKey, "")
		counts := emptySecretCounts()
		counts[1].LegacyV1 = 1
		findings := buildSecurityFindings(
			&config.Config{AllowPrivateUpstreamsSource: config.AllowPrivateSourceDefault},
			bootstrapExisting, counts, nil)
		for i := 0; i < len(counts); i++ {
			if want := i == 1; findings[4+i].Warn != want {
				t.Errorf("secret_rows[%d].Warn = %t, want %t (only webhooks)", i, findings[4+i].Warn, want)
			}
		}
	})

	t.Run("unknown key rows warn", func(t *testing.T) {
		configureReportCrypto(t, reportTestKey, "")
		counts := emptySecretCounts()
		counts[2].UnknownKey = 1
		findings := buildSecurityFindings(
			&config.Config{AllowPrivateUpstreamsSource: config.AllowPrivateSourceDefault},
			bootstrapExisting, counts, nil)
		for i := 0; i < len(counts); i++ {
			if want := i == 2; findings[4+i].Warn != want {
				t.Errorf("secret_rows[%d].Warn = %t, want %t (only settings)", i, findings[4+i].Warn, want)
			}
		}
	})

	t.Run("ciphertext while encryption disabled warns", func(t *testing.T) {
		configureReportCrypto(t, "", "")
		counts := emptySecretCounts()
		counts[0].CurrentKey = 3
		findings := buildSecurityFindings(
			&config.Config{AllowPrivateUpstreamsSource: config.AllowPrivateSourceDefault},
			bootstrapExisting, counts, nil)
		if !findings[4].Warn {
			t.Error("secret_rows must warn when ciphertext exists but encryption is disabled")
		}
	})

	t.Run("count scan error emits single warning finding", func(t *testing.T) {
		configureReportCrypto(t, reportTestKey, "")
		counts := emptySecretCounts()
		counts[0].Plaintext = 7 // 部分结果：扫描失败时不得据此逐列告警
		countsErr := errors.New("scan settings for ciphertext classification: boom")
		findings := buildSecurityFindings(
			&config.Config{AllowPrivateUpstreamsSource: config.AllowPrivateSourceDefault},
			bootstrapExisting, counts, countsErr)
		assertFindingChecks(t, findings, []string{
			"mode", "encryption", "ssrf", "admin_bootstrap", "secret_rows", "risky_flags",
		})
		if !findings[4].Warn {
			t.Error("secret_rows error finding must warn")
		}
		m := findingAttrMap(t, findings[4])
		if m["error"] != countsErr.Error() {
			t.Errorf("secret_rows.error = %v, want %q", m["error"], countsErr.Error())
		}
		if _, ok := m["table"]; ok {
			t.Error("partial counts must not emit per-column secret_rows findings when scan fails")
		}
	})

	t.Run("permissive ssrf and public metrics", func(t *testing.T) {
		configureReportCrypto(t, reportTestKey, "")
		cfg := &config.Config{
			Dev:                         true,
			AllowPrivateUpstreams:       true,
			AllowPrivateUpstreamsSource: config.AllowPrivateSourceEnv,
			MetricsPublic:               true,
		}
		counts := emptySecretCounts()
		for i := range counts {
			counts[i].CurrentKey = 1
		}
		findings := buildSecurityFindings(cfg, bootstrapConfigured, counts, nil)
		if findings[0].Warn {
			t.Error("mode must never warn, even in dev mode")
		}
		if got := findingAttrMap(t, findings[0])["dev"]; got != true {
			t.Errorf("mode.dev = %v, want true", got)
		}
		if !findings[2].Warn {
			t.Error("ssrf must warn when private upstreams are allowed")
		}
		sm := findingAttrMap(t, findings[2])
		if sm["allow_private_upstreams"] != true {
			t.Errorf("ssrf.allow_private_upstreams = %v, want true", sm["allow_private_upstreams"])
		}
		if sm["source"] != config.AllowPrivateSourceEnv {
			t.Errorf("ssrf.source = %v, want %q", sm["source"], config.AllowPrivateSourceEnv)
		}
		if got := findingAttrMap(t, findings[3])["outcome"]; got != string(bootstrapConfigured) {
			t.Errorf("admin_bootstrap.outcome = %v, want %q", got, bootstrapConfigured)
		}
		if !findings[12].Warn {
			t.Error("risky_flags must warn when /metrics is public")
		}
	})
}

// TestBuildSecurityFindingsProviderAndLegacyAction 断言 encryption 段输出当前 provider，
// 且 gm 模式下残留 v1/v2 旧密文时提示执行 -migrate-encrypt（国际模式保持既有告警与动作条件）。
func TestBuildSecurityFindingsProviderAndLegacyAction(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Configure("", "") })

	cfg := &config.Config{AllowPrivateUpstreamsSource: config.AllowPrivateSourceDefault}

	t.Run("international provider reported", func(t *testing.T) {
		configureReportCrypto(t, reportTestKey, "")
		findings := buildSecurityFindings(cfg, bootstrapExisting, emptySecretCounts(), nil)
		if got := findingAttrMap(t, findings[1])["provider"]; got != crypto.ProviderInternational {
			t.Errorf("encryption.provider = %v, want %q", got, crypto.ProviderInternational)
		}
	})

	t.Run("gm provider reported", func(t *testing.T) {
		if err := crypto.Configure(reportTestKey, "", crypto.ProviderGM); err != nil {
			t.Fatalf("configure gm crypto: %v", err)
		}
		t.Cleanup(func() { _ = crypto.Configure("", "") })
		findings := buildSecurityFindings(cfg, bootstrapExisting, emptySecretCounts(), nil)
		if got := findingAttrMap(t, findings[1])["provider"]; got != crypto.ProviderGM {
			t.Errorf("encryption.provider = %v, want %q", got, crypto.ProviderGM)
		}
	})

	t.Run("gm legacy ciphertext guides migration", func(t *testing.T) {
		if err := crypto.Configure(reportTestKey, "", crypto.ProviderGM); err != nil {
			t.Fatalf("configure gm crypto: %v", err)
		}
		t.Cleanup(func() { _ = crypto.Configure("", "") })
		counts := emptySecretCounts()
		counts[0].LegacyV1 = 1
		counts[1].UnknownKey = 1
		findings := buildSecurityFindings(cfg, bootstrapExisting, counts, nil)
		for _, i := range []int{0, 1} {
			f := findings[4+i]
			if !f.Warn {
				t.Errorf("secret_rows[%d] must warn on legacy ciphertext in gm", i)
			}
			if got := findingAttrMap(t, f)["action"]; got != "run -migrate-encrypt" {
				t.Errorf("secret_rows[%d].action = %v, want run -migrate-encrypt", i, got)
			}
		}
	})

	t.Run("international legacy ciphertext warns without action", func(t *testing.T) {
		configureReportCrypto(t, reportTestKey, "")
		counts := emptySecretCounts()
		counts[0].LegacyV1 = 1
		findings := buildSecurityFindings(cfg, bootstrapExisting, counts, nil)
		if !findings[4].Warn {
			t.Error("secret_rows must warn on legacy v1 ciphertext in international")
		}
		if got, ok := findingAttrMap(t, findings[4])["action"]; ok {
			t.Errorf("secret_rows.action = %v, want absent for legacy ciphertext in international", got)
		}
	})

	t.Run("international plaintext rows still guide migration", func(t *testing.T) {
		configureReportCrypto(t, reportTestKey, "")
		counts := emptySecretCounts()
		counts[0].Plaintext = 1
		findings := buildSecurityFindings(cfg, bootstrapExisting, counts, nil)
		if !findings[4].Warn {
			t.Error("secret_rows must warn on plaintext rows")
		}
		if got := findingAttrMap(t, findings[4])["action"]; got != "run -migrate-encrypt" {
			t.Errorf("secret_rows.action = %v, want run -migrate-encrypt", got)
		}
	})
}

// TestLogSecurityFindingsReportsWarningsCount 断言逐条结构化日志与末尾告警条数。
func TestLogSecurityFindingsReportsWarningsCount(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	findings := []securityFinding{
		{Check: "mode", Attrs: []any{"dev", false}},
		{Check: "encryption", Warn: true, Attrs: []any{"enabled", false}},
		{Check: "secret_rows", Warn: true, Attrs: []any{"table", "webhooks"}},
	}
	logSecurityFindings(findings)

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != len(findings)+1 {
		t.Fatalf("log lines = %d, want %d; output: %s", len(lines), len(findings)+1, buf.String())
	}
	for i, want := range findings {
		var rec map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &rec); err != nil {
			t.Fatalf("decode line %d: %v; line: %s", i, err, lines[i])
		}
		if rec["msg"] != "security self-check" {
			t.Errorf("line %d msg = %v, want security self-check", i, rec["msg"])
		}
		if rec["check"] != want.Check {
			t.Errorf("line %d check = %v, want %q", i, rec["check"], want.Check)
		}
		if rec["warn"] != want.Warn {
			t.Errorf("line %d warn = %v, want %v", i, rec["warn"], want.Warn)
		}
		if want.Warn && want.Check == "encryption" && rec["enabled"] != false {
			t.Errorf("line %d enabled attr = %v, want false", i, rec["enabled"])
		}
	}
	var last map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatalf("decode summary line: %v", err)
	}
	if last["msg"] != "security self-check complete" {
		t.Errorf("summary msg = %v, want security self-check complete", last["msg"])
	}
	if last["warnings"] != float64(2) {
		t.Errorf("summary warnings = %v, want 2", last["warnings"])
	}
}

// TestLogSecurityFindingsNeverLogsKeyMaterial 断言自检报告只输出分类计数与处置提示，
// 绝不把当前/旧主密钥或自动生成的管理员令牌写进日志。
func TestLogSecurityFindingsNeverLogsKeyMaterial(t *testing.T) {
	configureReportCrypto(t, reportTestKey, reportTestPreviousKey)
	counts := emptySecretCounts()
	counts[0].Plaintext = 1

	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	cfg := &config.Config{AllowPrivateUpstreamsSource: config.AllowPrivateSourceDefault}
	logSecurityFindings(buildSecurityFindings(cfg, bootstrapGenerated, counts, nil))

	out := buf.String()
	for name, secret := range map[string]string{
		"current master key":  reportTestKey,
		"previous master key": reportTestPreviousKey,
	} {
		if strings.Contains(out, secret) {
			t.Errorf("security self-check log leaked the %s", name)
		}
	}
}

// newReportStore 建临时 SQLite 库并完成 AutoMigrate。
func newReportStore(t *testing.T) *model.Store {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "report.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// captureBootstrapStdout 运行 bootstrapAdmin 并捕获期间写到 stdout 的内容。
func captureBootstrapStdout(t *testing.T, store *model.Store, initToken string) (bootstrapOutcome, error, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	os.Stdout = w
	outcome, callErr := bootstrapAdmin(context.Background(), store, initToken)
	_ = w.Close()
	os.Stdout = old
	out, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	return outcome, callErr, string(out)
}

// TestBootstrapAdminOutcome 断言三种 bootstrap 处置及自动生成 token 的打印行为。
func TestBootstrapAdminOutcome(t *testing.T) {
	ctx := context.Background()

	t.Run("generated on empty store", func(t *testing.T) {
		store := newReportStore(t)
		outcome, err, stdout := captureBootstrapStdout(t, store, "")
		if err != nil {
			t.Fatalf("bootstrapAdmin: %v", err)
		}
		if outcome != bootstrapGenerated {
			t.Errorf("outcome = %q, want %q", outcome, bootstrapGenerated)
		}
		const prefix = "initial admin token (shown once): "
		if !strings.HasPrefix(stdout, prefix) {
			t.Fatalf("stdout = %q, want prefix %q", stdout, prefix)
		}
		if token := strings.TrimSpace(strings.TrimPrefix(stdout, prefix)); token == "" {
			t.Errorf("printed admin token is empty; stdout = %q", stdout)
		}
		n, err := store.CountUsersByRole(ctx, model.RoleAdmin)
		if err != nil {
			t.Fatalf("count admins: %v", err)
		}
		if n != 1 {
			t.Errorf("admin count = %d, want 1", n)
		}
	})

	t.Run("configured from init token", func(t *testing.T) {
		store := newReportStore(t)
		outcome, err, stdout := captureBootstrapStdout(t, store, "explicit-admin-token")
		if err != nil {
			t.Fatalf("bootstrapAdmin: %v", err)
		}
		if outcome != bootstrapConfigured {
			t.Errorf("outcome = %q, want %q", outcome, bootstrapConfigured)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty (explicit token must not be printed)", stdout)
		}
		n, err := store.CountUsersByRole(ctx, model.RoleAdmin)
		if err != nil {
			t.Fatalf("count admins: %v", err)
		}
		if n != 1 {
			t.Errorf("admin count = %d, want 1", n)
		}
	})

	t.Run("existing admin skipped", func(t *testing.T) {
		store := newReportStore(t)
		_, hash, _, err := model.GenerateToken(model.TokenPrefixAccess)
		if err != nil {
			t.Fatalf("generate token: %v", err)
		}
		if err := store.CreateUser(ctx, &model.User{
			Username: "root", Role: model.RoleAdmin, Enabled: true, APITokenHash: hash,
		}); err != nil {
			t.Fatalf("create admin: %v", err)
		}
		outcome, err, stdout := captureBootstrapStdout(t, store, "ignored-token")
		if err != nil {
			t.Fatalf("bootstrapAdmin: %v", err)
		}
		if outcome != bootstrapExisting {
			t.Errorf("outcome = %q, want %q", outcome, bootstrapExisting)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		n, err := store.CountUsersByRole(ctx, model.RoleAdmin)
		if err != nil {
			t.Fatalf("count admins: %v", err)
		}
		if n != 1 {
			t.Errorf("admin count = %d, want 1 (existing admin must be reused)", n)
		}
	})
}

// TestSecurityReportCountsFromStore 断言 CountSecretRows 正常返回八列计数，并驱动自检告警。
func TestSecurityReportCountsFromStore(t *testing.T) {
	configureReportCrypto(t, "", "")
	store := newReportStore(t)
	ctx := context.Background()

	if err := store.CreateCredential(ctx, &model.Credential{
		Name: "report-plain", SecretsJSON: `{"api_key":"plain"}`, Enabled: true,
	}); err != nil {
		t.Fatalf("create credential: %v", err)
	}
	if err := store.UnscopedDB().Create(&model.AssistantConfig{
		ID:                     1,
		RiskThreshold:          80,
		ApprovalTimeoutSeconds: 600,
		InternalKeyEnc:         "plain-internal-key",
	}).Error; err != nil {
		t.Fatalf("create assistant config: %v", err)
	}
	if err := store.UnscopedDB().Create(&model.AssistantApproval{
		ID:           "report-approval",
		Status:       "pending",
		ArgumentsEnc: `{"request":{"method":"GET","path":"/admin/keys"}}`,
		ExpiresAt:    time.Now().Add(time.Hour),
	}).Error; err != nil {
		t.Fatalf("create assistant approval: %v", err)
	}
	if err := store.UnscopedDB().Create(&model.Setting{
		ID:               1,
		OIDCClientSecret: "plain-oidc-client-secret",
		ProxyCAKey:       "plain-proxy-ca-key",
	}).Error; err != nil {
		t.Fatalf("create settings row: %v", err)
	}
	if err := store.UnscopedDB().Create(&model.OIDCLoginState{
		StateHash:    "report-oidc-state",
		CodeVerifier: "plain-pkce-code-verifier",
		ExpiresAt:    time.Now().Add(time.Hour),
		CreatedAt:    time.Now(),
	}).Error; err != nil {
		t.Fatalf("create oidc login state row: %v", err)
	}
	counts, err := model.CountSecretRows(ctx, store)
	if err != nil {
		t.Fatalf("CountSecretRows: %v", err)
	}
	want := []struct{ table, column string }{
		{"credentials", "secrets_json"},
		{"webhooks", "secret"},
		{"settings", "smtp_password"},
		{"assistant_config", "internal_key_enc"},
		{"assistant_approvals", "arguments_enc"},
		{"settings", "oidc_client_secret"},
		{"oidc_login_states", "code_verifier"},
		{"settings", "proxy_ca_key"},
	}
	if len(counts) != len(want) {
		t.Fatalf("counts len = %d, want %d", len(counts), len(want))
	}
	for i, w := range want {
		if counts[i].Table != w.table || counts[i].Column != w.column {
			t.Errorf("counts[%d] = %s.%s, want %s.%s",
				i, counts[i].Table, counts[i].Column, w.table, w.column)
		}
	}
	if counts[0].Plaintext != 1 {
		t.Errorf("credentials plaintext = %d, want 1", counts[0].Plaintext)
	}
	if counts[3].Plaintext != 1 {
		t.Errorf("assistant_config plaintext = %d, want 1", counts[3].Plaintext)
	}
	if counts[4].Plaintext != 1 {
		t.Errorf("assistant_approvals plaintext = %d, want 1", counts[4].Plaintext)
	}
	if counts[5].Plaintext != 1 {
		t.Errorf("settings.oidc_client_secret plaintext = %d, want 1", counts[5].Plaintext)
	}
	if counts[6].Plaintext != 1 {
		t.Errorf("oidc_login_states.code_verifier plaintext = %d, want 1", counts[6].Plaintext)
	}
	if counts[7].Plaintext != 1 {
		t.Errorf("settings.proxy_ca_key plaintext = %d, want 1", counts[7].Plaintext)
	}
	findings := buildSecurityFindings(
		&config.Config{AllowPrivateUpstreamsSource: config.AllowPrivateSourceDefault},
		bootstrapExisting, counts, err)
	if len(findings) != 13 {
		t.Fatalf("findings len = %d, want 13", len(findings))
	}
	if !findings[4].Warn {
		t.Error("credentials secret_rows must warn on a plaintext row")
	}
	if !findings[7].Warn {
		t.Error("assistant_config secret_rows must warn on a plaintext row")
	}
	if !findings[8].Warn {
		t.Error("assistant_approvals secret_rows must warn on a plaintext row")
	}
	if !findings[9].Warn {
		t.Error("settings.oidc_client_secret secret_rows must warn on a plaintext row")
	}
	if !findings[10].Warn {
		t.Error("oidc_login_states.code_verifier secret_rows must warn on a plaintext row")
	}
	if !findings[11].Warn {
		t.Error("settings.proxy_ca_key secret_rows must warn on a plaintext row")
	}
}
