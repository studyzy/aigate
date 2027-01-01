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
	"fmt"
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

// yamlConfigEnvVars 是映射表中各配置键对应的 AIGATE_* 环境变量名（含新增键，debug-addr 单独清理）。
var yamlConfigEnvVars = []string{
	"AIGATE_DEBUG_ADDR",
	"AIGATE_ADDR", "AIGATE_PROXY_ADDR", "AIGATE_TIMEZONE", "AIGATE_DEV",
	"AIGATE_DB_TYPE", "AIGATE_DB_DSN",
	"AIGATE_LOG_LEVEL", "AIGATE_LOG_FORMAT", "AIGATE_LOG_FILE", "AIGATE_LOG_CONSOLE",
	"AIGATE_LOG_ADD_SOURCE", "AIGATE_LOG_MAX_SIZE_MB", "AIGATE_LOG_MAX_BACKUPS", "AIGATE_LOG_MAX_AGE_DAYS",
	"AIGATE_LOG_SLOW_SQL_THRESHOLD_MS",
	"AIGATE_MAX_REQUEST_BODY_MB", "AIGATE_USAGE_BUFFER", "AIGATE_WEBHOOK_BUFFER",
	"AIGATE_QUOTA_EXCEEDED_STATUS", "AIGATE_QUOTA_FAIL_OPEN", "AIGATE_ALLOW_RESPONSE_STORAGE",
	"AIGATE_RESPONSE_BACKGROUND_TIMEOUT", "AIGATE_UPSTREAM_MAX_IDLE_CONNS_PER_HOST", "AIGATE_UPSTREAM_HTTP2",
	"AIGATE_WEBHOOK_DELIVERY_RETENTION_DAYS",
	"AIGATE_RESPONSE_RETENTION_DAYS", "AIGATE_MCP_CALL_RETENTION_DAYS",
	"AIGATE_AGENT_CALL_RETENTION_DAYS", "AIGATE_GUARDRAIL_RUN_RETENTION_DAYS",
	"AIGATE_NOTIFICATION_RETENTION_DAYS", "AIGATE_INIT_ADMIN_TOKEN", "AIGATE_ALLOW_PRIVATE_UPSTREAMS",
	"AIGATE_CRYPTO_PROVIDER", "AIGATE_MASTER_KEY", "AIGATE_PREVIOUS_MASTER_KEY", "AIGATE_MIGRATE_ENCRYPT",
	"AIGATE_REQUEST_LOG", "AIGATE_REQUEST_LOG_CONFIG",
	"AIGATE_CALLBACK", "AIGATE_CALLBACK_CONFIG",
	"AIGATE_MEMORY", "AIGATE_MEMORY_CONFIG",
	"AIGATE_REDIS_URL", "AIGATE_METRICS_PUBLIC", "AIGATE_ALERT_CONFIG",
	"AIGATE_MCP_OPENAPI_MANIFEST", "AIGATE_MCP_OPENAPI_SPEC_ROOT",
	"AIGATE_PUBLIC_BASE_URL",
	"AIGATE_OIDC_ENABLED", "AIGATE_OIDC_ISSUER_URL", "AIGATE_OIDC_CLIENT_ID",
	"AIGATE_OIDC_CLIENT_SECRET", "AIGATE_OIDC_DISPLAY_NAME",
	"AIGATE_SMTP_HOST", "AIGATE_SMTP_PORT", "AIGATE_SMTP_USERNAME",
	"AIGATE_SMTP_PASSWORD", "AIGATE_SMTP_FROM", "AIGATE_SMTP_SECURITY",
}

// clearYAMLConfigEnv 清空映射表全部 AIGATE_* 环境变量，避免宿主环境干扰 YAML 加载结果。
func clearYAMLConfigEnv(t *testing.T) {
	t.Helper()
	for _, env := range yamlConfigEnvVars {
		t.Setenv(env, "")
	}
}

// TestLoad_YAMLValues：嵌套 YAML 配置经映射表扁平化后写入对应配置字段。
func TestLoad_YAMLValues(t *testing.T) {
	t.Setenv("AIGATE_ADDR", "")
	t.Setenv("AIGATE_DB_DSN", "")
	t.Setenv("AIGATE_METRICS_PUBLIC", "")
	t.Setenv("AIGATE_RESPONSE_BACKGROUND_TIMEOUT", "")
	t.Setenv("AIGATE_CRYPTO_PROVIDER", "")
	t.Setenv("AIGATE_USAGE_BUFFER", "")
	path := writeYAML(t, strings.Join([]string{
		"server:",
		"  addr: \":9090\"",
		"database:",
		"  dsn: \"yaml.db\"",
		"limits:",
		"  usage-buffer: 128",
		"  response-background-timeout: 45m",
		"security:",
		"  crypto:",
		"    provider: gm",
		"cluster:",
		"  metrics-public: true",
		"",
	}, "\n"))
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

// TestLoad_YAMLAllKeysMapped：覆盖映射表全部配置键的嵌套 YAML，加载后每个 Config 字段都等于 YAML 值。
func TestLoad_YAMLAllKeysMapped(t *testing.T) {
	clearYAMLConfigEnv(t)
	specRoot := filepath.Join(t.TempDir(), "openapi")
	if err := os.MkdirAll(specRoot, 0o755); err != nil {
		t.Fatalf("mkdir spec root: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(specRoot)
	if err != nil {
		t.Fatalf("resolve spec root: %v", err)
	}
	specRoot = resolved

	path := writeYAML(t, strings.Join([]string{
		"server:",
		"  addr: \":18080\"",
		"  proxy-addr: \"127.0.0.1:18082\"",
		"  debug-addr: \"127.0.0.1:6060\"",
		"  timezone: UTC",
		"  dev: true",
		"  public-base-url: \"https://aigate.example.com\"",
		"database:",
		"  type: postgres",
		"  dsn: \"yaml-dsn\"",
		"logging:",
		"  level: debug",
		"  format: json",
		"  file: /yaml/aigate.log",
		"  console: false",
		"  add-source: false",
		"  max-size-mb: 10",
		"  max-backups: 2",
		"  max-age-days: 30",
		"  slow-sql-threshold-ms: 15",
		"limits:",
		"  max-request-body-mb: 128",
		"  usage-buffer: 128",
		"  webhook-buffer: 64",
		"  quota-exceeded-status: 403",
		"  quota-fail-open: true",
		"  allow-response-storage: false",
		"  response-background-timeout: 45m",
		"  upstream-max-idle-conns-per-host: 64",
		"  upstream-http2: true",
		"retention:",
		"  webhook-delivery-days: 3",
		"  response-days: 5",
		"  mcp-call-days: 10",
		"  agent-call-days: 20",
		"  guardrail-run-days: 15",
		"  notification-days: 60",
		"security:",
		"  init-admin-token: \"true\"",
		"  allow-private-upstreams: true",
		"  crypto:",
		"    provider: gm",
		"    master-key: \"yaml-master-key\"",
		"    previous-master-key: \"yaml-previous-master-key\"",
		"    migrate: true",
		"integrations:",
		"  request-log:",
		"    type: yaml-request-log",
		"    config:",
		"      path: /yaml/rl.db",
		"      retention_days: 7",
		"  callback:",
		"    type: yaml-callback",
		"    config:",
		"      host: yaml",
		"  memory:",
		"    type: core",
		"    config:",
		"      endpoint: http://yaml",
		"cluster:",
		"  redis-url: \"redis://127.0.0.1:6379/1\"",
		"  metrics-public: true",
		"  alerts:",
		"    config:",
		"      rules: []",
		"mcp:",
		"  openapi-manifest: /yaml/manifest.yaml",
		fmt.Sprintf("  openapi-spec-root: %q", specRoot),
		"oidc:",
		"  enabled: true",
		"  issuer-url: \"https://idp.example.com\"",
		"  client-id: \"yaml-oidc-client\"",
		"  client-secret: \"yaml-oidc-secret\"",
		"  display-name: \"YAML SSO\"",
		"email:",
		"  host: \"smtp.example.com\"",
		"  port: 587",
		"  username: \"notify@example.com\"",
		"  password: \"smtp-secret\"",
		"  from: \"AIGate <no-reply@example.com>\"",
		"  security: starttls",
		"",
	}, "\n"))
	cfg, err := config.Load([]string{"-config", path})
	if err != nil {
		t.Fatalf("Load(-config %s) err = %v", path, err)
	}
	checks := []struct {
		name string
		got  any
		want any
	}{
		{"ConfigFile", cfg.ConfigFile, path},
		{"Addr", cfg.Addr, ":18080"},
		{"ProxyAddr", cfg.ProxyAddr, "127.0.0.1:18082"},
		{"DebugAddr", cfg.DebugAddr, "127.0.0.1:6060"},
		{"Timezone", cfg.Timezone, "UTC"},
		{"Dev", cfg.Dev, true},
		{"DBType", cfg.DBType, "postgres"},
		{"DBDSN", cfg.DBDSN, "yaml-dsn"},
		{"LogLevel", cfg.LogLevel, "debug"},
		{"LogFormat", cfg.LogFormat, "json"},
		{"LogFile", cfg.LogFile, "/yaml/aigate.log"},
		{"LogConsole", cfg.LogConsole, false},
		{"LogAddSource", cfg.LogAddSource, false},
		{"LogMaxSizeMB", cfg.LogMaxSizeMB, 10},
		{"LogSlowSQLThresholdMS", cfg.LogSlowSQLThresholdMS, 15},
		{"LogMaxBackups", cfg.LogMaxBackups, 2},
		{"LogMaxAgeDays", cfg.LogMaxAgeDays, 30},
		{"MaxRequestBodyMB", cfg.MaxRequestBodyMB, 128},
		{"UsageBuffer", cfg.UsageBuffer, 128},
		{"WebhookBuffer", cfg.WebhookBuffer, 64},
		{"QuotaExceededStatus", cfg.QuotaExceededStatus, 403},
		{"QuotaFailOpen", cfg.QuotaFailOpen, true},
		{"AllowResponseStorage", cfg.AllowResponseStorage, false},
		{"ResponseBackgroundTimeout", cfg.ResponseBackgroundTimeout, 45 * time.Minute},
		{"UpstreamMaxIdleConnsPerHost", cfg.UpstreamMaxIdleConnsPerHost, 64},
		{"UpstreamHTTP2", cfg.UpstreamHTTP2, true},
		{"WebhookDeliveryRetentionDays", cfg.WebhookDeliveryRetentionDays, 3},
		{"ResponseRetentionDays", cfg.ResponseRetentionDays, 5},
		{"MCPCallRetentionDays", cfg.MCPCallRetentionDays, 10},
		{"AgentCallRetentionDays", cfg.AgentCallRetentionDays, 20},
		{"GuardrailRunRetentionDays", cfg.GuardrailRunRetentionDays, 15},
		{"NotificationRetentionDays", cfg.NotificationRetentionDays, 60},
		{"InitAdminToken", cfg.InitAdminToken, "true"},
		{"AllowPrivateUpstreams", cfg.AllowPrivateUpstreams, true},
		{"AllowPrivateUpstreamsSource", cfg.AllowPrivateUpstreamsSource, config.AllowPrivateSourceConfig},
		{"CryptoProvider", cfg.CryptoProvider, crypto.ProviderGM},
		{"MasterKey", cfg.MasterKey, "yaml-master-key"},
		{"PreviousMasterKey", cfg.PreviousMasterKey, "yaml-previous-master-key"},
		{"MigrateEncrypt", cfg.MigrateEncrypt, true},
		{"RequestLog", cfg.RequestLog, "yaml-request-log"},
		{"RequestLogConfig", cfg.RequestLogConfig, `{"path":"/yaml/rl.db","retention_days":7}`},
		{"Callback", cfg.Callback, "yaml-callback"},
		{"CallbackConfig", cfg.CallbackConfig, `{"host":"yaml"}`},
		{"Memory", cfg.Memory, "core"},
		{"MemoryConfig", cfg.MemoryConfig, `{"endpoint":"http://yaml"}`},
		{"RedisURL", cfg.RedisURL, "redis://127.0.0.1:6379/1"},
		{"MetricsPublic", cfg.MetricsPublic, true},
		{"AlertConfig", cfg.AlertConfig, `{"rules":[]}`},
		{"MCPOpenAPIManifest", cfg.MCPOpenAPIManifest, "/yaml/manifest.yaml"},
		{"MCPOpenAPISpecRoot", cfg.MCPOpenAPISpecRoot, specRoot},
		{"PublicBaseURL", cfg.PublicBaseURL, "https://aigate.example.com"},
		{"OIDCEnabled", cfg.OIDCEnabled, true},
		{"OIDCIssuerURL", cfg.OIDCIssuerURL, "https://idp.example.com"},
		{"OIDCClientID", cfg.OIDCClientID, "yaml-oidc-client"},
		{"OIDCClientSecret", cfg.OIDCClientSecret, "yaml-oidc-secret"},
		{"OIDCDisplayName", cfg.OIDCDisplayName, "YAML SSO"},
		{"SMTPHost", cfg.SMTPHost, "smtp.example.com"},
		{"SMTPPort", cfg.SMTPPort, 587},
		{"SMTPUsername", cfg.SMTPUsername, "notify@example.com"},
		{"SMTPPassword", cfg.SMTPPassword, "smtp-secret"},
		{"SMTPFrom", cfg.SMTPFrom, "AIGate <no-reply@example.com>"},
		{"SMTPSecurity", cfg.SMTPSecurity, "starttls"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

// TestLoad_ExampleConfigs：仓库内两份示例 YAML 必须始终能被新嵌套加载器成功加载。
func TestLoad_ExampleConfigs(t *testing.T) {
	clearYAMLConfigEnv(t)
	for _, p := range []string{"../../etc/aigate.example.yaml", "../../docs/aigate.example.yaml"} {
		if _, err := config.Load([]string{"-config", p, "-dev"}); err != nil {
			t.Fatalf("Load(-config %s -dev) err = %v", p, err)
		}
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

	path := writeYAML(t, "server:\n  addr: yaml-addr\nlimits:\n  response-background-timeout: 45m\n")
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
		{"known null key", "logging:\n  level:\n"},
		{"invalid yaml syntax", "logging: [not, scalar\n"},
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

// TestLoad_YAMLStructuralErrorsRejected：未知节/嵌套键、节或叶子 null、节非映射、config 键与根非映射拒绝，
// 错误文案用嵌套路径并带 load config 前缀；空节与空文件合法。
func TestLoad_YAMLStructuralErrorsRejected(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantSub string
	}{
		{"unknown section", "bogus: {}\n", `unknown config key "bogus"`},
		{"unknown nested key", "logging:\n  bogus: 1\n", `unknown config key "logging.bogus"`},
		{"section given string", "logging: \"x\"\n", `config key "logging" must be a mapping`},
		{"section given list", "logging: []\n", `config key "logging" must be a mapping`},
		{"section given null", "logging:\n", `config key "logging" must not be null`},
		{"leaf given null", "logging:\n  level:\n", `config key "logging.level" must not be null`},
		{"config key rejected", "config: /tmp/other.yaml\n", `unknown config key "config"`},
		{"root is list", "- a\n", `cannot unmarshal !!seq`},
		{"root is scalar string", "hello\n", "cannot unmarshal !!str `hello`"},
		{"root is scalar int", "42\n", "cannot unmarshal !!int `42`"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeYAML(t, tc.content)
			_, err := config.Load([]string{"-config", path})
			if err == nil {
				t.Fatalf("Load(-config %s) with %q succeeded, want error", path, tc.content)
			}
			wantPrefix := "load config " + path + ": "
			if !strings.HasPrefix(err.Error(), wantPrefix) {
				t.Fatalf("Load(-config %s) with %q err = %q, want prefix %q", path, tc.content, err.Error(), wantPrefix)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Load(-config %s) with %q err = %v, want substring %q", path, tc.content, err, tc.wantSub)
			}
		})
	}

	for _, tc := range []struct {
		name    string
		content string
	}{
		{"empty section", "logging: {}\n"},
		{"empty file", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeYAML(t, tc.content)
			if _, err := config.Load([]string{"-config", path}); err != nil {
				t.Fatalf("Load(-config %s) with %q err = %v, want success", path, tc.content, err)
			}
		})
	}
}

// TestLoad_OldFlatKeysRejected：旧扁平 YAML 键不再接受，错误文本提示对应的嵌套路径。
func TestLoad_OldFlatKeysRejected(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantSub string
	}{
		{"top-level addr", "addr: \":9090\"\n", `use "server.addr"`},
		{"top-level db-dsn", "db-dsn: x\n", `use "database.dsn"`},
		{"top-level crypto-provider", "crypto-provider: gm\n", `use "security.crypto.provider"`},
		{"top-level retention key", "webhook-delivery-retention-days: 7\n", `use "retention.webhook-delivery-days"`},
		{"nested old logging key", "logging:\n  log-level: debug\n", `use "logging.level"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeYAML(t, tc.content)
			_, err := config.Load([]string{"-config", path})
			if err == nil {
				t.Fatalf("Load(-config %s) with %q succeeded, want error", path, tc.content)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Load(-config %s) with %q err = %v, want substring %q", path, tc.content, err, tc.wantSub)
			}
		})
	}
}

// TestLoad_YAMLInvalidValueTypesRejected：YAML 值类型必须与 flag 原始类型一致，
// 避免 viper 弱类型解码把 30/403.9/true/1 静默转换（duration/int/bool/string）；
// 错误文案用嵌套路径并带 load config 前缀。
func TestLoad_YAMLInvalidValueTypesRejected(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantSub string
	}{
		{"duration given int", "limits:\n  response-background-timeout: 30\n", `config key "limits.response-background-timeout" must be a duration string`},
		{"duration string without unit", "limits:\n  response-background-timeout: \"30\"\n", `config key "limits.response-background-timeout" must be a valid duration`},
		{"int given float", "limits:\n  quota-exceeded-status: 403.9\n", `config key "limits.quota-exceeded-status" must be an integer`},
		{"int given bool", "logging:\n  max-size-mb: true\n", `config key "logging.max-size-mb" must be an integer`},
		{"bool given int", "server:\n  dev: 1\n", `config key "server.dev" must be a boolean`},
		{"bool given string", "limits:\n  allow-response-storage: \"true\"\n", `config key "limits.allow-response-storage" must be a boolean`},
		{"string given int", "server:\n  addr: 123\n", `config key "server.addr" must be a string`},
		{"string given bool", "database:\n  type: true\n", `config key "database.type" must be a string`},
		{"string given float", "server:\n  addr: 1.5\n", `config key "server.addr" must be a string`},
		{"string given list", "server:\n  addr: [a, b]\n", `config key "server.addr" must be a string`},
		{"string given map", "server:\n  addr: {host: 127.0.0.1}\n", `config key "server.addr" must be a string`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeYAML(t, tc.content)
			_, err := config.Load([]string{"-config", path})
			if err == nil {
				t.Fatalf("Load(-config %s) with %q succeeded, want error", path, tc.content)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Load(-config %s) with %q err = %v, want substring %q", path, tc.content, err, tc.wantSub)
			}
		})
	}
}

// TestLoad_ConfigFlagNotTreatedAsUnknownKey：-config 不得进入 viper 键集合，回归 has invalid keys: config。
func TestLoad_ConfigFlagNotTreatedAsUnknownKey(t *testing.T) {
	t.Run("config flag", func(t *testing.T) {
		path := writeYAML(t, "server:\n  addr: \":9999\"\n")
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
		path := writeYAML(t, "server:\n  addr: \":9998\"\n")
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
		path := writeYAML(t, "security:\n  allow-private-upstreams: false\n")
		cfg, err := config.Load([]string{"-config", path})
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if cfg.AllowPrivateUpstreams || cfg.AllowPrivateUpstreamsSource != config.AllowPrivateSourceConfig {
			t.Fatalf("allow=%v source=%q, want false/config", cfg.AllowPrivateUpstreams, cfg.AllowPrivateUpstreamsSource)
		}
	})

	t.Run("empty security section keeps default source", func(t *testing.T) {
		t.Setenv("AIGATE_ALLOW_PRIVATE_UPSTREAMS", "")
		path := writeYAML(t, "security: {}\n")
		cfg, err := config.Load([]string{"-config", path})
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if cfg.AllowPrivateUpstreams || cfg.AllowPrivateUpstreamsSource != config.AllowPrivateSourceDefault {
			t.Fatalf("allow=%v source=%q, want false/default", cfg.AllowPrivateUpstreams, cfg.AllowPrivateUpstreamsSource)
		}
	})

	t.Run("env overrides yaml", func(t *testing.T) {
		path := writeYAML(t, "security:\n  allow-private-upstreams: true\n")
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
		path := writeYAML(t, "security:\n  allow-private-upstreams: false\n")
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
		path := writeYAML(t, "security:\n  allow-private-upstreams: false\n")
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
		path := writeYAML(t, "security:\n  crypto:\n    provider: gm\n")
		cfg, err := config.Load([]string{"-config", path})
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}
		if cfg.CryptoProvider != crypto.ProviderGM {
			t.Fatalf("CryptoProvider = %q, want %q", cfg.CryptoProvider, crypto.ProviderGM)
		}
	})

	t.Run("env overrides yaml", func(t *testing.T) {
		path := writeYAML(t, "security:\n  crypto:\n    provider: gm\n")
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
		path := writeYAML(t, "security:\n  crypto:\n    provider: fips\n")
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

// TestLoad_OIDCAndSMTPValidation 覆盖 OIDC 与 SMTP/public-base-url 的默认值、加载与启动校验。
func TestLoad_OIDCAndSMTPValidation(t *testing.T) {
	t.Run("defaults are empty and disabled", func(t *testing.T) {
		clearYAMLConfigEnv(t)
		cfg, err := config.Load([]string{"-dev"})
		if err != nil {
			t.Fatalf("Load(-dev) err = %v", err)
		}
		if cfg.OIDCEnabled || cfg.OIDCIssuerURL != "" || cfg.OIDCClientID != "" ||
			cfg.OIDCClientSecret != "" || cfg.OIDCDisplayName != "" {
			t.Fatalf("default OIDC = %+v, want all empty/disabled", cfg)
		}
		if cfg.SMTPHost != "" || cfg.SMTPPort != 0 || cfg.SMTPUsername != "" || cfg.SMTPPassword != "" ||
			cfg.SMTPFrom != "" || cfg.SMTPSecurity != "starttls" || cfg.PublicBaseURL != "" {
			t.Fatalf("default SMTP = host:%q port:%d security:%q public:%q, want empty except starttls",
				cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPSecurity, cfg.PublicBaseURL)
		}
	})

	t.Run("env overrides yaml", func(t *testing.T) {
		clearYAMLConfigEnv(t)
		path := writeYAML(t, strings.Join([]string{
			"oidc:",
			"  enabled: false",
			"  issuer-url: \"https://yaml.example.com\"",
			"  client-id: \"yaml-id\"",
			"email:",
			"  host: \"smtp.yaml.example.com\"",
			"  port: 25",
			"  from: \"yaml@example.com\"",
			"  security: none",
			"server:",
			"  public-base-url: \"https://yaml.example.com\"",
			"",
		}, "\n"))
		t.Setenv("AIGATE_OIDC_ISSUER_URL", "https://env.example.com")
		t.Setenv("AIGATE_SMTP_HOST", "smtp.env.example.com")
		t.Setenv("AIGATE_PUBLIC_BASE_URL", "https://env.example.com")
		cfg, err := config.Load([]string{"-config", path, "-dev"})
		if err != nil {
			t.Fatalf("Load(env over yaml) err = %v", err)
		}
		if cfg.OIDCIssuerURL != "https://env.example.com" || cfg.SMTPHost != "smtp.env.example.com" || cfg.PublicBaseURL != "https://env.example.com" {
			t.Fatalf("env override = oidc:%q smtp:%q public:%q", cfg.OIDCIssuerURL, cfg.SMTPHost, cfg.PublicBaseURL)
		}
		if cfg.OIDCClientID != "yaml-id" || cfg.SMTPPort != 25 || cfg.SMTPSecurity != "none" {
			t.Fatalf("yaml values lost = client_id:%q port:%d security:%q", cfg.OIDCClientID, cfg.SMTPPort, cfg.SMTPSecurity)
		}
	})

	t.Run("flag overrides env", func(t *testing.T) {
		clearYAMLConfigEnv(t)
		t.Setenv("AIGATE_SMTP_HOST", "smtp.env.example.com")
		t.Setenv("AIGATE_OIDC_ISSUER_URL", "https://env.example.com")
		cfg, err := config.Load([]string{"-dev", "-smtp-host", "smtp.flag.example.com", "-smtp-port", "587", "-smtp-from", "a@example.com", "-oidc-issuer-url", "https://flag.example.com"})
		if err != nil {
			t.Fatalf("Load(flag over env) err = %v", err)
		}
		if cfg.SMTPHost != "smtp.flag.example.com" || cfg.OIDCIssuerURL != "https://flag.example.com" {
			t.Fatalf("flag override = smtp:%q oidc:%q", cfg.SMTPHost, cfg.OIDCIssuerURL)
		}
	})

	// 校验用例表：每个用例通过 flag 注入非法配置，断言报错子串。
	cases := []struct {
		name    string
		args    []string
		wantSub string
	}{
		{"oidc disabled still validates issuer", []string{"-dev", "-oidc-issuer-url", "http://idp.example.com"}, "oidc-issuer-url must be an https URL"},
		{"oidc loopback http allowed", []string{"-dev", "-oidc-issuer-url", "http://localhost:8080"}, ""},
		{"oidc enabled missing required", []string{"-dev", "-oidc-enabled=true"}, "oidc-issuer-url, oidc-client-id and oidc-client-secret are required when oidc-enabled is true"},
		{"email security invalid", []string{"-dev", "-smtp-security", "ssl"}, "smtp_security must be one of none, starttls, tls"},
		{"smtp port out of range", []string{"-dev", "-smtp-host", "smtp.example.com", "-smtp-port", "65536", "-smtp-from", "a@example.com"}, "smtp_port must be between 1 and 65535"},
		{"smtp from invalid", []string{"-dev", "-smtp-host", "smtp.example.com", "-smtp-port", "587", "-smtp-from", "not-an-email"}, "smtp_from must be a valid email address"},
		{"username with none non-loopback rejected", []string{"-dev", "-smtp-host", "smtp.example.com", "-smtp-port", "587", "-smtp-from", "a@example.com", "-smtp-username", "notify", "-smtp-password", "secret", "-smtp-security", "none"}, "smtp_security must be starttls or tls when smtp_username is set"},
		{"username without password rejected", []string{"-dev", "-smtp-host", "smtp.example.com", "-smtp-port", "587", "-smtp-from", "a@example.com", "-smtp-username", "notify", "-smtp-security", "starttls"}, "smtp password is required when smtp_username is set"},
		{"public base url invalid", []string{"-dev", "-public-base-url", "not-a-url"}, "public-base-url must be an absolute http(s) URL"},
		{"public base url with path rejected", []string{"-dev", "-public-base-url", "https://aigate.example.com/ui"}, "public-base-url must not contain a path"},
		{"oidc enabled requires public base url", []string{"-dev", "-oidc-enabled=true", "-oidc-issuer-url", "https://idp.example.com", "-oidc-client-id", "cid", "-oidc-client-secret", "sec"}, "public-base-url is required when oidc-enabled is true"},
		{"issuer too long", []string{"-dev", "-oidc-issuer-url", "https://idp.example.com/" + strings.Repeat("a", 500)}, "oidc-issuer-url is too long"},
		{"client id too long", []string{"-dev", "-oidc-client-id", strings.Repeat("c", 256)}, "oidc-client-id is too long"},
		{"display name too long", []string{"-dev", "-oidc-display-name", strings.Repeat("x", 65)}, "oidc-display-name is too long"},
		{"secret too long", []string{"-dev", "-oidc-client-secret", strings.Repeat("s", 513)}, "oidc-client-secret is too long"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearYAMLConfigEnv(t)
			_, err := config.Load(tc.args)
			if tc.wantSub == "" {
				if err != nil {
					t.Fatalf("Load(%v) err = %v, want nil", tc.args, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Load(%v) err = %v, want substring %q", tc.args, err, tc.wantSub)
			}
		})
	}

	t.Run("public base url valid", func(t *testing.T) {
		clearYAMLConfigEnv(t)
		cfg, err := config.Load([]string{"-dev", "-public-base-url", "https://aigate.example.com"})
		if err != nil {
			t.Fatalf("Load(public-base-url) err = %v", err)
		}
		if cfg.PublicBaseURL != "https://aigate.example.com" {
			t.Fatalf("PublicBaseURL = %q", cfg.PublicBaseURL)
		}
	})

	t.Run("public base url trims trailing slash", func(t *testing.T) {
		clearYAMLConfigEnv(t)
		cfg, err := config.Load([]string{"-dev", "-public-base-url", "https://aigate.example.com/"})
		if err != nil {
			t.Fatalf("Load(public-base-url trailing slash) err = %v", err)
		}
		if cfg.PublicBaseURL != "https://aigate.example.com" {
			t.Fatalf("PublicBaseURL = %q, want trailing slash trimmed", cfg.PublicBaseURL)
		}
	})

	t.Run("oidc loopback host is case-insensitive", func(t *testing.T) {
		clearYAMLConfigEnv(t)
		if _, err := config.Load([]string{"-dev", "-oidc-issuer-url", "http://LOCALHOST:8080"}); err != nil {
			t.Fatalf("Load(LOCALHOST) err = %v, want nil", err)
		}
	})

	t.Run("secret value is not echoed in validation error", func(t *testing.T) {
		clearYAMLConfigEnv(t)
		const secret = "s3cr3t-with-#hash:colon"
		_, err := config.Load([]string{"-dev", "-oidc-issuer-url", "ftp://bad"})
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Fatalf("Load err = %v, must not contain secret", err)
		}
	})

	t.Run("yaml client-secret with special chars loads verbatim", func(t *testing.T) {
		clearYAMLConfigEnv(t)
		path := writeYAML(t, "oidc:\n  client-secret: 'a:b#c'\n")
		cfg, err := config.Load([]string{"-config", path, "-dev"})
		if err != nil {
			t.Fatalf("Load err = %v", err)
		}
		if cfg.OIDCClientSecret != "a:b#c" {
			t.Fatalf("OIDCClientSecret = %q, want a:b#c", cfg.OIDCClientSecret)
		}
	})

	t.Run("flag overrides yaml oidc enabled", func(t *testing.T) {
		clearYAMLConfigEnv(t)
		path := writeYAML(t, "oidc:\n  enabled: false\n")
		cfg, err := config.Load([]string{"-config", path, "-dev", "-oidc-enabled=true", "-oidc-issuer-url", "https://idp.example.com", "-oidc-client-id", "cid", "-oidc-client-secret", "sec", "-public-base-url", "https://aigate.example.com"})
		if err != nil {
			t.Fatalf("Load err = %v", err)
		}
		if !cfg.OIDCEnabled {
			t.Fatalf("OIDCEnabled = false, want flag override true")
		}
	})

	t.Run("examples load with new keys", func(t *testing.T) {
		clearYAMLConfigEnv(t)
		for _, p := range []string{"../../etc/aigate.example.yaml", "../../docs/aigate.example.yaml"} {
			cfg, err := config.Load([]string{"-config", p, "-dev"})
			if err != nil {
				t.Fatalf("Load(%s) err = %v", p, err)
			}
			if cfg.SMTPSecurity != "starttls" {
				t.Fatalf("%s SMTPSecurity = %q, want starttls", p, cfg.SMTPSecurity)
			}
		}
	})
}

// TestLoad_ConfigFlagEnvJSONOverridesYAML：YAML 嵌套映射转出的 JSON 对象可被 env/flag 的 JSON 对象字符串逐级覆盖。
func TestLoad_ConfigFlagEnvJSONOverridesYAML(t *testing.T) {
	t.Setenv("AIGATE_REQUEST_LOG", "")
	t.Setenv("AIGATE_REQUEST_LOG_CONFIG", "")
	path := writeYAML(t, strings.Join([]string{
		"integrations:",
		"  request-log:",
		"    config:",
		"      path: yaml",
		"",
	}, "\n"))
	cfg, err := config.Load([]string{"-config", path})
	if err != nil {
		t.Fatalf("Load(yaml) err = %v", err)
	}
	if cfg.RequestLogConfig != `{"path":"yaml"}` {
		t.Fatalf("yaml RequestLogConfig = %q, want {\"path\":\"yaml\"}", cfg.RequestLogConfig)
	}

	t.Setenv("AIGATE_REQUEST_LOG_CONFIG", `{"path":"env"}`)
	cfg, err = config.Load([]string{"-config", path})
	if err != nil {
		t.Fatalf("Load(env over yaml) err = %v", err)
	}
	if cfg.RequestLogConfig != `{"path":"env"}` {
		t.Fatalf("env RequestLogConfig = %q, want {\"path\":\"env\"}", cfg.RequestLogConfig)
	}

	cfg, err = config.Load([]string{"-config", path, "-request-log-config", `{"path":"flag"}`})
	if err != nil {
		t.Fatalf("Load(flag over env) err = %v", err)
	}
	if cfg.RequestLogConfig != `{"path":"flag"}` {
		t.Fatalf("flag RequestLogConfig = %q, want {\"path\":\"flag\"}", cfg.RequestLogConfig)
	}
}

// TestLoad_RemovedConfigFileKeysRejected：YAML 里的旧 config-file 键按未知键拒绝。
func TestLoad_RemovedConfigFileKeysRejected(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantSub string
	}{
		{
			name:    "callback config-file",
			content: "integrations:\n  callback:\n    config-file: /tmp/cb.json\n",
			wantSub: `unknown config key "integrations.callback.config-file"`,
		},
		{
			name:    "alert config-file",
			content: "cluster:\n  alerts:\n    config-file: x\n",
			wantSub: `unknown config key "cluster.alerts.config-file"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeYAML(t, tc.content)
			_, err := config.Load([]string{"-config", path})
			if err == nil {
				t.Fatalf("Load(-config %s) with %q succeeded, want error", path, tc.content)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Load(-config %s) with %q err = %v, want substring %q", path, tc.content, err, tc.wantSub)
			}
		})
	}
}

// TestLoad_RemovedConfigFileFlagsRejected：旧 -*-config-file flag 已被移除（未定义 flag 报错），
// 旧 AIGATE_*_CONFIG_FILE 环境变量不再生效。
func TestLoad_RemovedConfigFileFlagsRejected(t *testing.T) {
	for _, flagName := range []string{"request-log-config-file", "callback-config-file", "memory-config-file", "alert-config-file"} {
		t.Run(flagName, func(t *testing.T) {
			_, err := config.Load([]string{"-" + flagName, "/tmp/x.json"})
			if err == nil || !strings.Contains(err.Error(), flagName) {
				t.Fatalf("Load(-%s) err = %v, want error containing %s", flagName, err, flagName)
			}
		})
	}

	t.Run("AIGATE_REQUEST_LOG_CONFIG_FILE ignored", func(t *testing.T) {
		t.Setenv("AIGATE_REQUEST_LOG", "")
		t.Setenv("AIGATE_REQUEST_LOG_CONFIG", "")
		t.Setenv("AIGATE_REQUEST_LOG_CONFIG_FILE", "/tmp/x.json")
		cfg, err := config.Load(nil)
		if err != nil {
			t.Fatalf("Load(nil) err = %v", err)
		}
		if cfg.RequestLogConfig != "" {
			t.Fatalf("RequestLogConfig = %q, want empty", cfg.RequestLogConfig)
		}
	})
}
