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

package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/config"
	"github.com/tencentcloud/aigate/internal/crypto"
)

// writeYAML 把临时 YAML 配置写入 t.TempDir()，返回文件路径。
func writeYAML(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "aigate.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	return path
}

// TestLoad_YAMLValues：YAML 顶层扁平 kebab-case 键直接映射为配置字段。
func TestLoad_YAMLValues(t *testing.T) {
	t.Setenv("AIGATE_ADDR", "")
	t.Setenv("AIGATE_DB_DSN", "")
	t.Setenv("AIGATE_METRICS_PUBLIC", "")
	t.Setenv("AIGATE_RESPONSE_BACKGROUND_TIMEOUT", "")
	t.Setenv("AIGATE_CRYPTO_PROVIDER", "")
	t.Setenv("AIGATE_USAGE_BUFFER", "")
	path := writeYAML(t, "addr: \":9090\"\ndb-dsn: \"yaml.db\"\nusage-buffer: 128\nmetrics-public: true\nresponse-background-timeout: 45m\ncrypto-provider: gm\n")
	cfg, err := config.Load([]string{"-config", path})
	if err != nil {
		t.Fatalf("Load(-config %s) err = %v", path, err)
	}
	if cfg.ConfigFile != path {
		t.Fatalf("ConfigFile = %q, want %q", cfg.ConfigFile, path)
	}
	if cfg.Addr != ":9090" {
		t.Fatalf("Addr = %q, want :9090", cfg.Addr)
	}
	if cfg.DBDSN != "yaml.db" {
		t.Fatalf("DBDSN = %q, want yaml.db", cfg.DBDSN)
	}
	if cfg.UsageBuffer != 128 {
		t.Fatalf("UsageBuffer = %d, want 128", cfg.UsageBuffer)
	}
	if !cfg.MetricsPublic {
		t.Fatal("MetricsPublic = false, want true")
	}
	if cfg.ResponseBackgroundTimeout != 45*time.Minute {
		t.Fatalf("ResponseBackgroundTimeout = %v, want 45m", cfg.ResponseBackgroundTimeout)
	}
	if cfg.CryptoProvider != crypto.ProviderGM {
		t.Fatalf("CryptoProvider = %q, want %q", cfg.CryptoProvider, crypto.ProviderGM)
	}
}

// TestLoad_PrecedenceFlagEnvYAMLDefault：同一键按默认值 < YAML < 环境变量 < 命令行优先级覆盖。
func TestLoad_PrecedenceFlagEnvYAMLDefault(t *testing.T) {
	t.Setenv("AIGATE_ADDR", "")
	t.Setenv("AIGATE_RESPONSE_BACKGROUND_TIMEOUT", "")
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatalf("Load(nil) err = %v", err)
	}
	if cfg.Addr != ":8080" || cfg.ResponseBackgroundTimeout != 30*time.Minute {
		t.Fatalf("defaults = addr:%q timeout:%v, want :8080/30m", cfg.Addr, cfg.ResponseBackgroundTimeout)
	}

	path := writeYAML(t, "addr: yaml-addr\nresponse-background-timeout: 45m\n")
	cfg, err = config.Load([]string{"-config", path})
	if err != nil {
		t.Fatalf("Load(yaml) err = %v", err)
	}
	if cfg.Addr != "yaml-addr" || cfg.ResponseBackgroundTimeout != 45*time.Minute {
		t.Fatalf("yaml values = addr:%q timeout:%v, want yaml-addr/45m", cfg.Addr, cfg.ResponseBackgroundTimeout)
	}

	t.Setenv("AIGATE_ADDR", "env-addr")
	t.Setenv("AIGATE_RESPONSE_BACKGROUND_TIMEOUT", "50s")
	cfg, err = config.Load([]string{"-config", path})
	if err != nil {
		t.Fatalf("Load(env over yaml) err = %v", err)
	}
	if cfg.Addr != "env-addr" || cfg.ResponseBackgroundTimeout != 50*time.Second {
		t.Fatalf("env values = addr:%q timeout:%v, want env-addr/50s", cfg.Addr, cfg.ResponseBackgroundTimeout)
	}

	cfg, err = config.Load([]string{
		"-config", path,
		"-addr", "flag-addr",
		"-response-background-timeout", "10s",
	})
	if err != nil {
		t.Fatalf("Load(flag over env) err = %v", err)
	}
	if cfg.Addr != "flag-addr" || cfg.ResponseBackgroundTimeout != 10*time.Second {
		t.Fatalf("flag values = addr:%q timeout:%v, want flag-addr/10s", cfg.Addr, cfg.ResponseBackgroundTimeout)
	}
}

// TestLoad_YAMLUnknownAndNullKeysRejected：YAML 未知键（含 null）、已知键 null、语法错误、文件缺失全部拒绝。
func TestLoad_YAMLUnknownAndNullKeysRejected(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"unknown key", "bogus-key: 1\n"},
		{"unknown null key", "bogus-null:\n"},
		{"known null key", "addr:\n"},
		{"invalid yaml syntax", "addr: [not, scalar\n"},
		{"config key is unknown", "config: /tmp/other.yaml\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeYAML(t, tc.content)
			if _, err := config.Load([]string{"-config", path}); err == nil {
				t.Fatalf("Load(-config %s) with %q succeeded, want error", path, tc.content)
			}
		})
	}

	t.Run("missing config file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing.yaml")
		if _, err := config.Load([]string{"-config", path}); err == nil {
			t.Fatalf("Load(-config %s) succeeded, want error", path)
		}
	})
}

// TestLoad_YAMLInvalidValueTypesRejected：YAML 值类型必须与 flag 原始类型一致，
// 避免 viper 弱类型解码把 30/403.9/true/1 静默转换（duration/int/bool/string）。
func TestLoad_YAMLInvalidValueTypesRejected(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"duration given int", "response-background-timeout: 30\n"},
		{"duration string without unit", "response-background-timeout: \"30\"\n"},
		{"int given float", "quota-exceeded-status: 403.9\n"},
		{"int given bool", "usage-buffer: true\n"},
		{"bool given int", "dev: 1\n"},
		{"bool given string", "allow-response-storage: \"true\"\n"},
		{"string given int", "addr: 123\n"},
		{"string given bool", "db-type: true\n"},
		{"string given float", "addr: 1.5\n"},
		{"string given list", "addr: [a, b]\n"},
		{"string given map", "addr: {host: 127.0.0.1}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeYAML(t, tc.content)
			if _, err := config.Load([]string{"-config", path}); err == nil {
				t.Fatalf("Load(-config %s) with %q succeeded, want error", path, tc.content)
			}
		})
	}
}

// TestLoad_ConfigFlagNotTreatedAsUnknownKey：-config 不得进入 viper 键集合，回归 has invalid keys: config。
func TestLoad_ConfigFlagNotTreatedAsUnknownKey(t *testing.T) {
	t.Run("config flag", func(t *testing.T) {
		path := writeYAML(t, "addr: \":9999\"\n")
		cfg, err := config.Load([]string{"-config", path})
		if err != nil {
			t.Fatalf("Load(-config %s) err = %v", path, err)
		}
		if cfg.Addr != ":9999" {
			t.Fatalf("Addr = %q, want :9999", cfg.Addr)
		}
		if cfg.ConfigFile != path {
			t.Fatalf("ConfigFile = %q, want %q", cfg.ConfigFile, path)
		}
	})

	t.Run("AIGATE_CONFIG env", func(t *testing.T) {
		path := writeYAML(t, "addr: \":9998\"\n")
		t.Setenv("AIGATE_CONFIG", path)
		cfg, err := config.Load(nil)
		if err != nil {
			t.Fatalf("Load() with AIGATE_CONFIG err = %v", err)
		}
		if cfg.Addr != ":9998" {
			t.Fatalf("Addr = %q, want :9998", cfg.Addr)
		}
		if cfg.ConfigFile != path {
			t.Fatalf("ConfigFile = %q, want %q", cfg.ConfigFile, path)
		}
	})
}

// TestLoad_AllowPrivateUpstreamSourceConfig：私网上游配置来源按 flag > env > YAML > default 判定。
func TestLoad_AllowPrivateUpstreamSourceConfig(t *testing.T) {
	t.Run("yaml false", func(t *testing.T) {
		t.Setenv("AIGATE_ALLOW_PRIVATE_UPSTREAMS", "")
		path := writeYAML(t, "allow-private-upstreams: false\n")
		cfg, err := config.Load([]string{"-config", path})
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if cfg.AllowPrivateUpstreams || cfg.AllowPrivateUpstreamsSource != config.AllowPrivateSourceConfig {
			t.Fatalf("allow=%v source=%q, want false/config", cfg.AllowPrivateUpstreams, cfg.AllowPrivateUpstreamsSource)
		}
	})

	t.Run("env overrides yaml", func(t *testing.T) {
		path := writeYAML(t, "allow-private-upstreams: true\n")
		t.Setenv("AIGATE_ALLOW_PRIVATE_UPSTREAMS", "false")
		cfg, err := config.Load([]string{"-config", path})
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if cfg.AllowPrivateUpstreams || cfg.AllowPrivateUpstreamsSource != config.AllowPrivateSourceEnv {
			t.Fatalf("allow=%v source=%q, want false/env", cfg.AllowPrivateUpstreams, cfg.AllowPrivateUpstreamsSource)
		}
	})

	t.Run("flag overrides env and yaml", func(t *testing.T) {
		path := writeYAML(t, "allow-private-upstreams: false\n")
		t.Setenv("AIGATE_ALLOW_PRIVATE_UPSTREAMS", "false")
		cfg, err := config.Load([]string{"-config", path, "-allow-private-upstreams=true"})
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if !cfg.AllowPrivateUpstreams || cfg.AllowPrivateUpstreamsSource != config.AllowPrivateSourceFlag {
			t.Fatalf("allow=%v source=%q, want true/flag", cfg.AllowPrivateUpstreams, cfg.AllowPrivateUpstreamsSource)
		}
	})

	t.Run("yaml false overrides dev default", func(t *testing.T) {
		t.Setenv("AIGATE_ALLOW_PRIVATE_UPSTREAMS", "")
		path := writeYAML(t, "allow-private-upstreams: false\n")
		cfg, err := config.Load([]string{"-config", path, "-dev"})
		if err != nil {
			t.Fatalf("Load(-config %s -dev) err = %v", path, err)
		}
		if cfg.AllowPrivateUpstreams || cfg.AllowPrivateUpstreamsSource != config.AllowPrivateSourceConfig {
			t.Fatalf("allow=%v source=%q, want false/config", cfg.AllowPrivateUpstreams, cfg.AllowPrivateUpstreamsSource)
		}
	})

	t.Run("dev default allows", func(t *testing.T) {
		t.Setenv("AIGATE_ALLOW_PRIVATE_UPSTREAMS", "")
		cfg, err := config.Load([]string{"-dev"})
		if err != nil {
			t.Fatalf("Load(-dev) err = %v", err)
		}
		if !cfg.AllowPrivateUpstreams || cfg.AllowPrivateUpstreamsSource != config.AllowPrivateSourceDefault {
			t.Fatalf("allow=%v source=%q, want true/default", cfg.AllowPrivateUpstreams, cfg.AllowPrivateUpstreamsSource)
		}
	})

	t.Run("production default rejects", func(t *testing.T) {
		t.Setenv("AIGATE_ALLOW_PRIVATE_UPSTREAMS", "")
		cfg, err := config.Load(nil)
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if cfg.AllowPrivateUpstreams || cfg.AllowPrivateUpstreamsSource != config.AllowPrivateSourceDefault {
			t.Fatalf("allow=%v source=%q, want false/default", cfg.AllowPrivateUpstreams, cfg.AllowPrivateUpstreamsSource)
		}
	})
}

// TestLoad_CryptoProvider：默认 international，YAML/env/flag 逐级覆盖，非法值（含 fips）启动失败。
func TestLoad_CryptoProvider(t *testing.T) {
	t.Run("default international", func(t *testing.T) {
		t.Setenv("AIGATE_CRYPTO_PROVIDER", "")
		cfg, err := config.Load(nil)
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if cfg.CryptoProvider != crypto.ProviderInternational {
			t.Fatalf("CryptoProvider = %q, want %q", cfg.CryptoProvider, crypto.ProviderInternational)
		}
	})

	t.Run("yaml gm", func(t *testing.T) {
		t.Setenv("AIGATE_CRYPTO_PROVIDER", "")
		path := writeYAML(t, "crypto-provider: gm\n")
		cfg, err := config.Load([]string{"-config", path})
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if cfg.CryptoProvider != crypto.ProviderGM {
			t.Fatalf("CryptoProvider = %q, want %q", cfg.CryptoProvider, crypto.ProviderGM)
		}
	})

	t.Run("env overrides yaml", func(t *testing.T) {
		path := writeYAML(t, "crypto-provider: gm\n")
		t.Setenv("AIGATE_CRYPTO_PROVIDER", crypto.ProviderInternational)
		cfg, err := config.Load([]string{"-config", path})
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if cfg.CryptoProvider != crypto.ProviderInternational {
			t.Fatalf("CryptoProvider = %q, want %q", cfg.CryptoProvider, crypto.ProviderInternational)
		}
	})

	t.Run("flag overrides env", func(t *testing.T) {
		t.Setenv("AIGATE_CRYPTO_PROVIDER", crypto.ProviderInternational)
		cfg, err := config.Load([]string{"-crypto-provider", crypto.ProviderGM})
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if cfg.CryptoProvider != crypto.ProviderGM {
			t.Fatalf("CryptoProvider = %q, want %q", cfg.CryptoProvider, crypto.ProviderGM)
		}
	})

	t.Run("invalid flag rejected", func(t *testing.T) {
		_, err := config.Load([]string{"-crypto-provider", "fips"})
		if err == nil || !strings.Contains(err.Error(), "crypto-provider") {
			t.Fatalf("Load(fips) err = %v, want error containing crypto-provider", err)
		}
	})

	t.Run("invalid env rejected", func(t *testing.T) {
		t.Setenv("AIGATE_CRYPTO_PROVIDER", "fips")
		_, err := config.Load(nil)
		if err == nil || !strings.Contains(err.Error(), "crypto-provider") {
			t.Fatalf("Load(fips env) err = %v, want error containing crypto-provider", err)
		}
	})

	t.Run("invalid yaml rejected", func(t *testing.T) {
		path := writeYAML(t, "crypto-provider: fips\n")
		_, err := config.Load([]string{"-config", path})
		if err == nil || !strings.Contains(err.Error(), "crypto-provider") {
			t.Fatalf("Load(fips yaml) err = %v, want error containing crypto-provider", err)
		}
	})
}

// TestLoad_FlagOverridesInvalidEnv：显式 flag 覆盖后，非法环境变量不再校验（已批准的优先级行为）。
func TestLoad_FlagOverridesInvalidEnv(t *testing.T) {
	t.Run("int env", func(t *testing.T) {
		t.Setenv("AIGATE_QUOTA_EXCEEDED_STATUS", "abc")
		if _, err := config.Load(nil); err == nil {
			t.Fatal("Load(nil) with invalid env succeeded, want error")
		}
		cfg, err := config.Load([]string{"-quota-exceeded-status", "403"})
		if err != nil {
			t.Fatalf("Load(flag over invalid env) err = %v", err)
		}
		if cfg.QuotaExceededStatus != 403 {
			t.Fatalf("QuotaExceededStatus = %d, want 403", cfg.QuotaExceededStatus)
		}
	})

	t.Run("duration env", func(t *testing.T) {
		t.Setenv("AIGATE_RESPONSE_BACKGROUND_TIMEOUT", "not-a-duration")
		if _, err := config.Load(nil); err == nil {
			t.Fatal("Load(nil) with invalid env succeeded, want error")
		}
		cfg, err := config.Load([]string{"-response-background-timeout", "90s"})
		if err != nil {
			t.Fatalf("Load(flag over invalid env) err = %v", err)
		}
		if cfg.ResponseBackgroundTimeout != 90*time.Second {
			t.Fatalf("ResponseBackgroundTimeout = %v, want 90s", cfg.ResponseBackgroundTimeout)
		}
	})

	t.Run("bool env", func(t *testing.T) {
		t.Setenv("AIGATE_QUOTA_FAIL_OPEN", "not-a-bool")
		if _, err := config.Load(nil); err == nil {
			t.Fatal("Load(nil) with invalid bool env succeeded, want error")
		}
		cfg, err := config.Load([]string{"-quota-fail-open=true"})
		if err != nil {
			t.Fatalf("Load(flag over invalid bool env) err = %v", err)
		}
		if !cfg.QuotaFailOpen {
			t.Fatal("QuotaFailOpen = false, want true")
		}
	})
}

// TestLoad_InvalidEnvStillRejectedWithoutOverride：未被 flag 覆盖的非法环境变量仍然拒绝启动。
func TestLoad_InvalidEnvStillRejectedWithoutOverride(t *testing.T) {
	t.Run("int env", func(t *testing.T) {
		t.Setenv("AIGATE_USAGE_BUFFER", "not-a-number")
		if _, err := config.Load(nil); err == nil {
			t.Fatal("Load(nil) with invalid usage buffer env succeeded, want error")
		}
	})

	t.Run("int env hex rejected", func(t *testing.T) {
		t.Setenv("AIGATE_USAGE_BUFFER", "0x10")
		if _, err := config.Load(nil); err == nil {
			t.Fatal("Load(nil) with hex usage buffer env succeeded, want error")
		}
	})

	t.Run("int env leading zero rejected", func(t *testing.T) {
		for _, raw := range []string{"010", "08", "-010"} {
			t.Setenv("AIGATE_USAGE_BUFFER", raw)
			_, err := config.Load(nil)
			if err == nil || !strings.Contains(err.Error(), "AIGATE_USAGE_BUFFER") {
				t.Fatalf("Load(nil) with %q usage buffer env err = %v, want error naming AIGATE_USAGE_BUFFER", raw, err)
			}
		}
	})

	t.Run("duration env", func(t *testing.T) {
		t.Setenv("AIGATE_RESPONSE_BACKGROUND_TIMEOUT", "not-a-duration")
		if _, err := config.Load(nil); err == nil {
			t.Fatal("Load(nil) with invalid duration env succeeded, want error")
		}
	})
}
