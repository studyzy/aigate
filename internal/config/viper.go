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
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"

	"aigate/internal/crypto"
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

// validateYAMLKeys 严格检查 YAML 顶层键：只允许 flag 名集合（排除 config），
// 未知键（包括值为 null 的未知键）与已知键的 null 值一律拒绝。
// 校验基于 yaml/v3 原始解析结果，避免 viper 对 null 键值的静默丢弃。
func validateYAMLKeys(path string, known map[string]bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("load config %s: %w", path, err)
	}
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("load config %s: %w", path, err)
	}
	for key, value := range raw {
		if !known[key] {
			return fmt.Errorf("load config %s: unknown config key %q", path, key)
		}
		if value == nil {
			return fmt.Errorf("load config %s: config key %q must not be null", path, key)
		}
	}
	return nil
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
	fs.StringVar(&parsed.DBType, "db-type", DBTypeSQLite, "database type: sqlite | mysql")
	fs.StringVar(&parsed.DBDSN, "db-dsn", "aigate.db", "SQLite file path or MySQL DSN")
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
		"AES-256-GCM master key (64 hex or base64, 32 bytes decoded; empty = plaintext storage)",
	)
	fs.StringVar(
		&parsed.PreviousMasterKey,
		"previous-master-key",
		"",
		"previous AES-256-GCM master key for rotation (requires -master-key)",
	)
	fs.BoolVar(
		&parsed.MigrateEncrypt,
		"migrate-encrypt",
		false,
		"encrypt existing plaintext secret rows and exit (requires -master-key)",
	)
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
	known := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if f.Name == "config" {
			return
		}
		known[f.Name] = true
	})

	v := viper.New()
	configPath := parsed.ConfigFile
	if configPath != "" {
		v.SetConfigFile(configPath)
		v.SetConfigType("yaml")
		if err := v.ReadInConfig(); err != nil {
			return nil, fmt.Errorf("load config %s: %w", configPath, err)
		}
		if err := validateYAMLKeys(configPath, known); err != nil {
			return nil, err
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
	cfg := &Config{}
	if err := v.UnmarshalExact(cfg); err != nil {
		if configPath != "" {
			return nil, fmt.Errorf("load config %s: %w", configPath, err)
		}
		return nil, fmt.Errorf("load config: %w", err)
	}
	cfg.ConfigFile = configPath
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
