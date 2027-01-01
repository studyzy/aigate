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

package config

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"

	"github.com/tencentcloud/aigate/internal/crypto"
)

// stdFlagValue 把标准库 flag 适配为 viper.FlagValue：
// HasChanged 依据 FlagSet.Visit 收集的显式 flag 集合；ValueString 始终读取解析结果（临时 parsed，
// 不会被 unmarshal 覆盖）；ValueType 按 flag.Getter 的底层类型映射为 viper 认识的值类型。
type stdFlagValue struct {
	fs      *flag.FlagSet
	name    string
	changed bool
}

// HasChanged 报告该 flag 是否在命令行中显式设置。
func (f stdFlagValue) HasChanged() bool { return f.changed }

// Name 返回 viper 键名（即 flag 名）。
func (f stdFlagValue) Name() string { return f.name }

// ValueString 返回 flag 当前值的字符串形式。
func (f stdFlagValue) ValueString() string {
	fl := f.fs.Lookup(f.name)
	if fl == nil {
		return ""
	}
	return fl.Value.String()
}

// ValueType 返回 viper 的值类型：int / bool / duration / string。
func (f stdFlagValue) ValueType() string {
	fl := f.fs.Lookup(f.name)
	if fl == nil {
		return "string"
	}
	return flagTypeName(fl)
}

// flagTypeName 按 flag.Getter 的底层类型给出逻辑值类型（int / bool / duration / string）。
func flagTypeName(fl *flag.Flag) string {
	getter, ok := fl.Value.(flag.Getter)
	if !ok {
		return "string"
	}
	switch getter.Get().(type) {
	case int:
		return "int"
	case bool:
		return "bool"
	case time.Duration:
		return "duration"
	default:
		return "string"
	}
}

// envName 返回 flag 键对应的 AIGATE_* 环境变量名（- 换 _，全大写）。
func envName(key string) string {
	return "AIGATE_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
}

// validateEnvValues 对未被显式 flag 覆盖的非空环境变量做严格类型校验：
// int 只接受规范十进制（拒绝 0x10、前导零的 010/08/-010 等，与 viper/mapstructure 的 base-0
// 解码口径一致）、bool 用 strconv.ParseBool、duration 用 time.ParseDuration，避免 viper 的弱类型
// 转换静默接受非法值；显式 flag 优先，被 flag 覆盖的 env 不校验。
func validateEnvValues(changed map[string]bool, kinds map[string]string) error {
	for key, kind := range kinds {
		if changed[key] {
			continue
		}
		envKey := envName(key)
		raw, ok := os.LookupEnv(envKey)
		if !ok || raw == "" {
			continue
		}
		switch kind {
		case "int":
			if !canonicalDecimalInt(raw) {
				return fmt.Errorf("invalid integer in environment variable %s: %q", envKey, raw)
			}
			if _, err := strconv.Atoi(raw); err != nil {
				return fmt.Errorf("invalid integer in environment variable %s: %q", envKey, raw)
			}
		case "bool":
			if _, err := strconv.ParseBool(raw); err != nil {
				return fmt.Errorf("invalid boolean in environment variable %s: %q", envKey, raw)
			}
		case "duration":
			if _, err := time.ParseDuration(raw); err != nil {
				return fmt.Errorf("invalid duration in environment variable %s: %q", envKey, raw)
			}
		}
	}
	return nil
}

// canonicalDecimalInt 判断环境变量整数字符串是否为规范十进制：可选 "-" 前缀、至少一位
// ASCII 数字、除 "0" 本身外无前导零。拒绝 0x10 等基线字面量、+5、010、08、-010，
// 使校验与 viper/mapstructure 的 base-0 解码得出相同的数值（或同样拒绝）。
func canonicalDecimalInt(raw string) bool {
	digits := strings.TrimPrefix(raw, "-")
	if digits == "" {
		return false
	}
	if len(digits) > 1 && digits[0] == '0' {
		return false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	return true
}

// allowPrivateEnvSet 判断 AIGATE_ALLOW_PRIVATE_UPSTREAMS 是否显式设置为非空值
// （空值按 viper 口径视为未设置）。
func allowPrivateEnvSet() bool {
	raw, ok := os.LookupEnv("AIGATE_ALLOW_PRIVATE_UPSTREAMS")
	return ok && raw != ""
}

// Load 解析配置。args 为命令行参数（不含程序名）。
// 优先级：命令行 flag > AIGATE_* 环境变量 > YAML 配置文件 > 内置默认值；
// -config/AIGATE_CONFIG 是唯一的配置文件入口，不隐式查找。
func Load(args []string) (*Config, error) {
	parsed := &Config{}
	fs := flag.NewFlagSet("aigate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&parsed.ConfigFile, "config", os.Getenv("AIGATE_CONFIG"), "path to YAML config file")
	fs.StringVar(&parsed.Addr, "addr", ":8080", "listen address")
	fs.StringVar(&parsed.ProxyAddr, "proxy-addr", "", "agent HTTPS proxy listen address (empty = disabled)")
	fs.StringVar(&parsed.DebugAddr, "debug-addr", "", "loopback IP address for pprof debug HTTP server (empty = disabled)")
	fs.StringVar(&parsed.DBType, "db-type", DBTypeSQLite, "database type: sqlite | mysql | postgres | kingbase | opengauss")
	fs.StringVar(&parsed.DBDSN, "db-dsn", "aigate.db", "SQLite file path, MySQL DSN or PostgreSQL-family DSN")
	fs.BoolVar(
		&parsed.Dev,
		"dev",
		false,
		"development mode: allow a missing master key and private/loopback upstreams by default (default false)",
	)
	fs.StringVar(
		&parsed.Timezone,
		"timezone",
		"Asia/Shanghai",
		"IANA timezone name (quota windows and daily aggregation)",
	)
	fs.IntVar(&parsed.UsageBuffer, "usage-buffer", 256, "deprecated no-op; retained for compatibility (must be >= 1)")
	fs.IntVar(&parsed.WebhookBuffer, "webhook-buffer", 256, "capacity of the webhook event queue")
	fs.IntVar(
		&parsed.WebhookDeliveryRetentionDays,
		"webhook-delivery-retention-days",
		7,
		"days to retain webhook delivery records (0 = keep forever)",
	)
	fs.BoolVar(
		&parsed.AllowResponseStorage,
		"allow-response-storage",
		true,
		"allow POST /v1/responses to persist response state (false disables store/previous_response_id/conversation)",
	)
	fs.IntVar(
		&parsed.ResponseRetentionDays,
		"response-retention-days",
		7,
		"days to retain stored responses (0 = keep forever)",
	)
	fs.IntVar(
		&parsed.MCPCallRetentionDays,
		"mcp-call-retention-days",
		30,
		"days to retain MCP tool call records (0 = keep forever)",
	)
	fs.IntVar(
		&parsed.AgentCallRetentionDays,
		"agent-call-retention-days",
		30,
		"days to retain agent call records (0 = keep forever)",
	)
	fs.IntVar(
		&parsed.GuardrailRunRetentionDays,
		"guardrail-run-retention-days",
		0,
		"days to retain guardrail run records (0 = keep forever)",
	)
	fs.IntVar(
		&parsed.NotificationRetentionDays,
		"notification-retention-days",
		90,
		"days to retain notifications (0 = keep forever)",
	)
	fs.DurationVar(
		&parsed.ResponseBackgroundTimeout,
		"response-background-timeout",
		30*time.Minute,
		"max run time of a background:true Responses job (e.g. 30m, 90s)",
	)
	fs.IntVar(
		&parsed.MaxRequestBodyMB,
		"max-request-body-mb",
		200,
		"data-plane request body limit in MiB (admin API stays at 1 MiB)",
	)
	fs.IntVar(
		&parsed.QuotaExceededStatus,
		"quota-exceeded-status",
		429,
		"quota-exceeded status code (429 or 403)",
	)
	fs.BoolVar(
		&parsed.QuotaFailOpen,
		"quota-fail-open",
		false,
		"allow requests when quota reservation infrastructure fails (default false = fail-closed)",
	)
	fs.IntVar(
		&parsed.UpstreamMaxIdleConnsPerHost,
		"upstream-max-idle-conns-per-host",
		32,
		"max idle upstream connections per host (1..1024, default 32)",
	)
	fs.BoolVar(
		&parsed.UpstreamHTTP2,
		"upstream-http2",
		false,
		"enable HTTP/2 for upstream HTTPS connections (default false)",
	)
	fs.StringVar(
		&parsed.InitAdminToken,
		"init-admin-token",
		"",
		"bootstrap admin token (generated and printed once when empty)",
	)
	fs.BoolVar(
		&parsed.AllowPrivateUpstreams,
		"allow-private-upstreams",
		false,
		"default false (true with -dev); set true to allow private/loopback upstreams",
	)
	fs.StringVar(
		&parsed.CryptoProvider,
		"crypto-provider",
		crypto.ProviderInternational,
		"crypto algorithm provider: international | gm",
	)
	fs.StringVar(
		&parsed.MasterKey,
		"master-key",
		"",
		"encryption master key (AES-256-GCM by default, SM4-GCM with -crypto-provider gm): 64 hex or base64, 32 bytes decoded; empty = plaintext storage",
	)
	fs.StringVar(
		&parsed.PreviousMasterKey,
		"previous-master-key",
		"",
		"previous encryption master key for rotation (requires -master-key)",
	)
	fs.BoolVar(
		&parsed.MigrateEncrypt,
		"migrate-encrypt",
		false,
		"migrate existing plaintext and legacy ciphertext rows to the current master key/provider and exit (requires -master-key)",
	)
	fs.StringVar(&parsed.LogLevel, "log-level", "info", "log level: debug | info | warn | error")
	fs.StringVar(&parsed.LogFormat, "log-format", "text", "log output format: text | json")
	fs.StringVar(&parsed.LogFile, "log-file", "", "log file path (empty = stderr only; non-empty writes to stderr and file)")
	fs.BoolVar(&parsed.LogConsole, "log-console", true, "write logs to stderr (default true; requires -log-file when false)")
	fs.BoolVar(&parsed.LogAddSource, "log-add-source", true, "include caller source in log output")
	fs.IntVar(&parsed.LogMaxSizeMB, "log-max-size-mb", 100, "max log file size in MiB before rotation (0 = disable rotation, 1..10240)")
	fs.IntVar(&parsed.LogMaxBackups, "log-max-backups", 3, "number of old log files to keep (0..100; 0 = discard old files)")
	fs.IntVar(&parsed.LogMaxAgeDays, "log-max-age-days", 0, "days to keep old log files (0 = keep forever, 1..3650)")
	fs.IntVar(&parsed.LogSlowSQLThresholdMS, "log-slow-sql-threshold-ms", 200, "slow SQL log threshold in milliseconds (0 = disable slow SQL logging)")
	fs.StringVar(
		&parsed.RequestLog,
		"request-log",
		"none",
		"request log implementation name",
	)
	fs.StringVar(
		&parsed.RequestLogConfig,
		"request-log-config",
		"",
		"inline request log plugin config (JSON object)",
	)
	fs.StringVar(
		&parsed.RequestLogConfigFile,
		"request-log-config-file",
		"",
		"path to request log plugin config file (JSON object)",
	)
	fs.StringVar(&parsed.Callback, "callback", "none", "log callback implementation name")
	fs.StringVar(&parsed.CallbackConfig, "callback-config", "", "inline log callback plugin config (JSON object)")
	fs.StringVar(&parsed.CallbackConfigFile, "callback-config-file", "", "path to log callback plugin config file (JSON object)")
	fs.StringVar(&parsed.Memory, "memory", "none", "memory integration mode: none | core")
	fs.StringVar(&parsed.MemoryConfig, "memory-config", "", "inline memory core config (JSON object)")
	fs.StringVar(&parsed.MemoryConfigFile, "memory-config-file", "", "path to memory core config file (JSON object)")
	fs.StringVar(&parsed.RedisURL, "redis-url", "", "Redis URL for shared rate limiting and routing runtime state (empty = in-process)")
	fs.BoolVar(&parsed.MetricsPublic, "metrics-public", false, "expose /metrics without admin authentication (default false)")
	fs.StringVar(&parsed.AlertConfig, "alert-config", "", "inline alert rules config (JSON object)")
	fs.StringVar(&parsed.AlertConfigFile, "alert-config-file", "", "path to alert rules config file (JSON object)")
	fs.StringVar(&parsed.MCPOpenAPIManifest, "mcp-openapi-manifest", "", "path to the startup OpenAPI manifest file (empty = no startup sync)")
	fs.StringVar(&parsed.MCPOpenAPISpecRoot, "mcp-openapi-spec-root", "", "trusted absolute root for local OpenAPI specs (empty = URL-only)")
	fs.BoolVar(&parsed.OIDCEnabled, "oidc-enabled", false, "enable OIDC single sign-on (default false)")
	fs.StringVar(&parsed.OIDCIssuerURL, "oidc-issuer-url", "", "OIDC issuer URL (https; http allowed only for localhost/127.0.0.1)")
	fs.StringVar(&parsed.OIDCClientID, "oidc-client-id", "", "OIDC client ID")
	fs.StringVar(&parsed.OIDCClientSecret, "oidc-client-secret", "", "OIDC client secret (sensitive)")
	fs.StringVar(&parsed.OIDCDisplayName, "oidc-display-name", "", "OIDC display name shown on the login page")
	fs.StringVar(&parsed.SMTPHost, "smtp-host", "", "SMTP host for notification email (empty = disabled)")
	fs.IntVar(&parsed.SMTPPort, "smtp-port", 0, "SMTP port (1..65535 when smtp-host is set)")
	fs.StringVar(&parsed.SMTPUsername, "smtp-username", "", "SMTP auth username")
	fs.StringVar(&parsed.SMTPPassword, "smtp-password", "", "SMTP auth password (sensitive)")
	fs.StringVar(&parsed.SMTPFrom, "smtp-from", "", "SMTP sender address")
	fs.StringVar(&parsed.SMTPSecurity, "smtp-security", "starttls", "SMTP transport security: none | starttls | tls")
	fs.StringVar(&parsed.PublicBaseURL, "public-base-url", "", "public base URL of the site (used in email links and OIDC callbacks)")
	if err := fs.Parse(args); err != nil {
		// -h/--help：把用法与 flag 列表打印到 stdout，交给调用方以成功退出。
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stdout)
			fmt.Fprintln(os.Stdout, "Usage: aigate [flags]")
			fs.PrintDefaults()
			return nil, flag.ErrHelp
		}
		return nil, err
	}
	changed := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { changed[f.Name] = true })
	kinds := map[string]string{}
	fs.VisitAll(func(f *flag.Flag) {
		if f.Name == "config" {
			return
		}
		kinds[f.Name] = flagTypeName(f)
	})

	v := viper.New()
	configPath := parsed.ConfigFile
	if configPath != "" {
		// YAML 由本包解析校验并扁平化为 flag 键后交给 viper 的 config 层，保证 flag > env > YAML > 默认值不变；
		// 不用 SetConfigFile/ReadInConfig（无法解析嵌套节），也不用 v.Set（会压过 flag/env）。
		flat, err := flattenYAMLConfig(configPath)
		if err != nil {
			return nil, err
		}
		encoded, err := yaml.Marshal(flat)
		if err != nil {
			return nil, fmt.Errorf("load config %s: %w", configPath, err)
		}
		v.SetConfigType("yaml")
		if err := v.ReadConfig(bytes.NewReader(encoded)); err != nil {
			return nil, fmt.Errorf("load config %s: %w", configPath, err)
		}
	}
	v.SetEnvPrefix("AIGATE")
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	v.AutomaticEnv()
	// 除 config 外，每个 flag 都登记内置默认值并绑定到 viper；config 只读 flag/env，不进入键集合。
	fs.VisitAll(func(f *flag.Flag) {
		if f.Name == "config" {
			return
		}
		v.SetDefault(f.Name, f.DefValue)
		_ = v.BindFlagValue(f.Name, stdFlagValue{fs: fs, name: f.Name, changed: changed[f.Name]})
	})
	// 环境变量严格校验必须在 UnmarshalExact 之前：viper 弱类型解码会静默接受 0x10 等非法字面量；
	// 显式 flag 优先，被 flag 覆盖的 env 不参与校验。
	if err := validateEnvValues(changed, kinds); err != nil {
		return nil, err
	}
	cfg := &Config{}
	if err := v.UnmarshalExact(cfg); err != nil {
		if configPath != "" {
			return nil, fmt.Errorf("load config %s: %w", configPath, err)
		}
		return nil, fmt.Errorf("load config: %w", err)
	}
	cfg.ConfigFile = configPath
	// 站点公开地址与旧管理端保存语义一致：去首尾空白与尾部斜杠，避免邮件链接/回调地址出现双斜杠。
	cfg.PublicBaseURL = strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/")
	cfg.OIDCIssuerURL = strings.TrimSpace(cfg.OIDCIssuerURL)
	cfg.OIDCClientID = strings.TrimSpace(cfg.OIDCClientID)
	cfg.OIDCDisplayName = strings.TrimSpace(cfg.OIDCDisplayName)
	cfg.SMTPHost = strings.TrimSpace(cfg.SMTPHost)
	cfg.SMTPUsername = strings.TrimSpace(cfg.SMTPUsername)
	cfg.SMTPFrom = strings.TrimSpace(cfg.SMTPFrom)
	cfg.SMTPSecurity = strings.TrimSpace(cfg.SMTPSecurity)
	// allow-private-upstreams 的生效值与来源：flag > 非空 env > YAML 键存在 > 模式默认（Dev）。
	// 来源必须按「是否显式设置」判定，不能从解析后的布尔值回推（显式 false 与缺省 false 语义不同）。
	switch {
	case changed["allow-private-upstreams"]:
		cfg.AllowPrivateUpstreamsSource = AllowPrivateSourceFlag
	case allowPrivateEnvSet():
		cfg.AllowPrivateUpstreamsSource = AllowPrivateSourceEnv
	case v.InConfig("allow-private-upstreams"):
		cfg.AllowPrivateUpstreamsSource = AllowPrivateSourceConfig
	default:
		cfg.AllowPrivateUpstreams = cfg.Dev
		cfg.AllowPrivateUpstreamsSource = AllowPrivateSourceDefault
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}
