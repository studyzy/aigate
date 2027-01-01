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

// Package config 负责网关的运行配置：命令行 flag、AIGATE_* 环境变量与 YAML 配置文件（flag > env > YAML > 默认值）。
// 配置非法时直接返回错误，由启动流程拒绝启动（不做静默兜底）。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/debugsrv"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/mcp"
	"github.com/tencentcloud/aigate/internal/notify"
)

// maxRetentionDays 是「按天计的保留期」配置项的统一上界（100 年）：
// -webhook-delivery-retention-days、-response-retention-days、-mcp-call-retention-days、
// -agent-call-retention-days、-guardrail-run-retention-days 与 -notification-retention-days 共用。
//
// 取它的理由不是业务上限，而是挡住 time.Duration 溢出：装配层统一用
// time.Duration(days) * 24 * time.Hour 换算，超过 ~106751 天就溢出成负数，
// 而负的保留期会被清理循环当成「≤0 = 永不清理」——一次写错的配置就静默关掉了数据清理，
// 且没有任何报错。各保留期配置项是同一类缺陷，共用同一个上界与同一条校验。
const maxRetentionDays = 36500

// maxRequestBodyMB 是 -max-request-body-mb 的上界（MiB）。
// 请求体整块读入内存，内存占用约等于「上限 × 并发请求数」，因此不允许配置成无上限。
const maxRequestBodyMB = 1024

// 日志轮转参数的合法范围（与 internal/logger 的 Options 校验共用同一边界口径）：
// log-max-size-mb 0 = 关闭内置轮转，否则 1..maxLogSizeMB；log-max-backups 0..maxLogBackups；
// log-max-age-days 0 = 不按天清理，否则 1..maxLogAgeDays。
const (
	maxLogSizeMB  = 10240
	maxLogBackups = 100
	maxLogAgeDays = 3650
)

const (
	// DBTypeSQLite 本地开发/体验用的嵌入式数据库。
	DBTypeSQLite = "sqlite"
	// DBTypeMySQL 生产部署使用的数据库。
	DBTypeMySQL = "mysql"
	// DBTypePostgres PostgreSQL 官方驱动数据库类型。
	DBTypePostgres = "postgres"
	// DBTypeKingbase 人大金仓数据库类型，走 PostgreSQL 协议。
	DBTypeKingbase = "kingbase"
	// DBTypeOpenGauss openGauss 数据库类型，走 PostgreSQL 协议。
	DBTypeOpenGauss = "opengauss"
)

// AllowPrivateUpstreamsSource 的取值常量：记录 -allow-private-upstreams 生效值的来源，
// 用于区分「显式设置」与「模式默认值」——解析后的布尔值无法回推这一点。
const (
	// AllowPrivateSourceFlag 值来自显式命令行 flag。
	AllowPrivateSourceFlag = "flag"
	// AllowPrivateSourceEnv 值来自显式环境变量 AIGATE_ALLOW_PRIVATE_UPSTREAMS。
	AllowPrivateSourceEnv = "env"
	// AllowPrivateSourceConfig 值来自 YAML 配置文件中的 allow-private-upstreams 键。
	AllowPrivateSourceConfig = "config"
	// AllowPrivateSourceDefault 值来自模式默认（-dev 下 true，否则 false）。
	AllowPrivateSourceDefault = "default"
)

// Config 网关运行配置。
// 进入 viper 的字段都带 kebab-case mapstructure tag（与 flag 名一致）；ConfigFile 与
// AllowPrivateUpstreamsSource 不来自 YAML/viper，tag 为 "-"。
type Config struct {
	ConfigFile                   string        `mapstructure:"-"`                                // YAML 配置文件路径（-config / AIGATE_CONFIG；不来自 YAML/viper）
	Addr                         string        `mapstructure:"addr"`                             // 监听地址，如 127.0.0.1:8080
	ProxyAddr                    string        `mapstructure:"proxy-addr"`                       // Agent HTTPS 透明代理监听地址（空 = 关闭）
	DebugAddr                    string        `mapstructure:"debug-addr"`                       // pprof 调试服务监听地址（仅回环 IP 字面量，空 = 关闭）
	DBType                       string        `mapstructure:"db-type"`                          // sqlite | mysql | postgres | kingbase | opengauss
	DBDSN                        string        `mapstructure:"db-dsn"`                           // SQLite 文件路径；MySQL DSN；PostgreSQL 协议 DSN（postgres/kingbase/opengauss）
	Timezone                     string        `mapstructure:"timezone"`                         // IANA 时区名（配额窗口与日聚合的业务口径）
	Dev                          bool          `mapstructure:"dev"`                              // 开发模式（-dev / AIGATE_DEV，默认 false）：仅放宽缺主密钥与私网上游默认拒绝两项
	UsageBuffer                  int           `mapstructure:"usage-buffer"`                     // 已废弃的异步用量队列容量；为兼容保留解析与 >= 1 校验（当前 no-op）
	WebhookBuffer                int           `mapstructure:"webhook-buffer"`                   // webhook 事件投递队列容量
	WebhookDeliveryRetentionDays int           `mapstructure:"webhook-delivery-retention-days"`  // webhook 投递记录保留天数（0 = 不清理）
	AllowResponseStorage         bool          `mapstructure:"allow-response-storage"`           // Responses 站点级存储开关（默认 true；false 时有状态能力整体不可用）
	ResponseRetentionDays        int           `mapstructure:"response-retention-days"`          // Responses 会话状态保留天数（0 = 不清理）
	MCPCallRetentionDays         int           `mapstructure:"mcp-call-retention-days"`          // MCP 工具调用记录保留天数（默认 30；0 = 不清理）
	AgentCallRetentionDays       int           `mapstructure:"agent-call-retention-days"`        // Agent 调用记录保留天数（默认 30；0 = 不清理）
	ResponseBackgroundTimeout    time.Duration `mapstructure:"response-background-timeout"`      // Responses background:true 的后台执行超时（默认 30 分钟）
	GuardrailRunRetentionDays    int           `mapstructure:"guardrail-run-retention-days"`     // 护栏运行记录保留天数（0 = 不清理）
	NotificationRetentionDays    int           `mapstructure:"notification-retention-days"`      // 通知保留天数（默认 90；0 = 不清理）
	MaxRequestBodyMB             int           `mapstructure:"max-request-body-mb"`              // 数据面请求体上限（MiB，默认 200；Codex 等带完整历史与截图的客户端需调大）
	QuotaExceededStatus          int           `mapstructure:"quota-exceeded-status"`            // 配额超限状态码（M2 使用；默认 429）
	QuotaFailOpen                bool          `mapstructure:"quota-fail-open"`                  // 配额预占基础设施失败时是否放行（默认 false = fail-closed）
	UpstreamMaxIdleConnsPerHost  int           `mapstructure:"upstream-max-idle-conns-per-host"` // 上游单主机最大空闲连接数（默认 32，1..1024）
	UpstreamHTTP2                bool          `mapstructure:"upstream-http2"`                   // 上游 HTTPS 是否启用 HTTP/2（默认 false）
	InitAdminToken               string        `mapstructure:"init-admin-token"`                 // 初始管理员 token（为空时首次启动自动生成并打印一次）
	AllowPrivateUpstreams        bool          `mapstructure:"allow-private-upstreams"`          // 是否放行私网/回环上游地址（SSRF 严格模式开关；默认 false，-dev 下默认 true；显式 true 才放行）
	AllowPrivateUpstreamsSource  string        `mapstructure:"-"`                                // AllowPrivateUpstreams 生效值的来源：flag / env / config / default（不能从布尔值回推）
	CryptoProvider               string        `mapstructure:"crypto-provider"`                  // 加密算法提供者：international | gm（默认 international）
	MasterKey                    string        `mapstructure:"master-key"`                       // 主密钥（64 位 hex 或 base64，解码后 32 字节）；空 = 禁用加密（仅 -dev 允许）
	PreviousMasterKey            string        `mapstructure:"previous-master-key"`              // 轮换期间的旧主密钥（-previous-master-key / AIGATE_PREVIOUS_MASTER_KEY）；需同时有主密钥
	MigrateEncrypt               bool          `mapstructure:"migrate-encrypt"`                  // 启动开关：把存量明文密钥类字段加密后退出（需主密钥）
	LogLevel                     string        `mapstructure:"log-level"`                        // 进程日志级别（-log-level / AIGATE_LOG_LEVEL，默认 "info"；可选 debug | info | warn | error）
	LogFormat                    string        `mapstructure:"log-format"`                       // 进程日志格式（-log-format / AIGATE_LOG_FORMAT，默认 "text"；可选 text | json）
	LogFile                      string        `mapstructure:"log-file"`                         // 日志文件路径（-log-file / AIGATE_LOG_FILE，默认空 = 不写文件；非空时同时写 stderr 与文件）
	LogConsole                   bool          `mapstructure:"log-console"`                      // 是否写 stderr（-log-console / AIGATE_LOG_CONSOLE，默认 true；false 时必须配置 log-file）
	LogAddSource                 bool          `mapstructure:"log-add-source"`                   // 是否输出调用点 source（-log-add-source / AIGATE_LOG_ADD_SOURCE，默认 true）
	LogMaxSizeMB                 int           `mapstructure:"log-max-size-mb"`                  // 单文件轮转大小上限 MiB（-log-max-size-mb / AIGATE_LOG_MAX_SIZE_MB，默认 100；0 = 关闭内置轮转，否则 1..10240）
	LogMaxBackups                int           `mapstructure:"log-max-backups"`                  // 轮转保留旧文件数（-log-max-backups / AIGATE_LOG_MAX_BACKUPS，默认 3；0..100，0 = 丢弃旧文件）
	LogMaxAgeDays                int           `mapstructure:"log-max-age-days"`                 // 备份按天清理阈值（-log-max-age-days / AIGATE_LOG_MAX_AGE_DAYS，默认 0 = 不清理；1..3650）
	LogSlowSQLThresholdMS        int           `mapstructure:"log-slow-sql-threshold-ms"`        // 慢 SQL 日志阈值毫秒（-log-slow-sql-threshold-ms / AIGATE_LOG_SLOW_SQL_THRESHOLD_MS，默认 200；0 = 关闭慢 SQL 日志）
	RequestLog                   string        `mapstructure:"request-log"`                      // 请求日志实现名（-request-log / AIGATE_REQUEST_LOG，默认 "none"）
	RequestLogConfig             string        `mapstructure:"request-log-config"`               // 请求日志插件内联配置（-request-log-config / AIGATE_REQUEST_LOG_CONFIG，JSON 对象）
	RequestLogConfigFile         string        `mapstructure:"request-log-config-file"`          // 请求日志插件配置文件路径（-request-log-config-file / AIGATE_REQUEST_LOG_CONFIG_FILE）
	Callback                     string        `mapstructure:"callback"`                         // 日志回调实现名（-callback / AIGATE_CALLBACK，默认 "none"）
	CallbackConfig               string        `mapstructure:"callback-config"`                  // 日志回调插件内联配置（-callback-config / AIGATE_CALLBACK_CONFIG，JSON 对象）
	CallbackConfigFile           string        `mapstructure:"callback-config-file"`             // 日志回调插件配置文件路径（-callback-config-file / AIGATE_CALLBACK_CONFIG_FILE）
	Memory                       string        `mapstructure:"memory"`                           // 记忆集成模式（-memory / AIGATE_MEMORY，默认 "none"；可选 none | core）
	MemoryConfig                 string        `mapstructure:"memory-config"`                    // 记忆 Core 内联配置（-memory-config / AIGATE_MEMORY_CONFIG，JSON 对象）
	MemoryConfigFile             string        `mapstructure:"memory-config-file"`               // 记忆 Core 配置文件路径（-memory-config-file / AIGATE_MEMORY_CONFIG_FILE）
	RedisURL                     string        `mapstructure:"redis-url"`                        // Redis 连接串（-redis-url / AIGATE_REDIS_URL）；空 = 进程内限流与单实例路由指标
	MetricsPublic                bool          `mapstructure:"metrics-public"`                   // /metrics 是否免鉴权（-metrics-public / AIGATE_METRICS_PUBLIC，默认 false）
	AlertConfig                  string        `mapstructure:"alert-config"`                     // 告警规则内联配置（-alert-config / AIGATE_ALERT_CONFIG，JSON 对象）
	AlertConfigFile              string        `mapstructure:"alert-config-file"`                // 告警规则配置文件路径（-alert-config-file / AIGATE_ALERT_CONFIG_FILE）
	MCPOpenAPIManifest           string        `mapstructure:"mcp-openapi-manifest"`             // 启动期 OpenAPI 清单文件路径（-mcp-openapi-manifest / AIGATE_MCP_OPENAPI_MANIFEST）；空 = 不做启动同步
	MCPOpenAPISpecRoot           string        `mapstructure:"mcp-openapi-spec-root"`            // 受信本地规格根目录（-mcp-openapi-spec-root / AIGATE_MCP_OPENAPI_SPEC_ROOT）；空 = 仅接受 URL spec_path
	OIDCEnabled                  bool          `mapstructure:"oidc-enabled"`                     // OIDC 单点登录开关（-oidc-enabled / AIGATE_OIDC_ENABLED，默认 false）
	OIDCIssuerURL                string        `mapstructure:"oidc-issuer-url"`                  // OIDC issuer URL（https，仅 localhost/127.0.0.1 允许 http）
	OIDCClientID                 string        `mapstructure:"oidc-client-id"`                   // OIDC 客户端 ID
	OIDCClientSecret             string        `mapstructure:"oidc-client-secret"`               // OIDC 客户端密钥（敏感值，建议环境变量或 0600 文件）
	OIDCDisplayName              string        `mapstructure:"oidc-display-name"`                // 登录页 SSO 按钮展示名
	SMTPHost                     string        `mapstructure:"smtp-host"`                        // SMTP 主机（空 = 不发送邮件）
	SMTPPort                     int           `mapstructure:"smtp-port"`                        // SMTP 端口（host 非空时 1..65535）
	SMTPUsername                 string        `mapstructure:"smtp-username"`                    // SMTP 认证用户名
	SMTPPassword                 string        `mapstructure:"smtp-password"`                    // SMTP 认证密码（敏感值）
	SMTPFrom                     string        `mapstructure:"smtp-from"`                        // 发件人地址（合法邮箱）
	SMTPSecurity                 string        `mapstructure:"smtp-security"`                    // SMTP 安全模式（none | starttls | tls，默认 starttls）
	PublicBaseURL                string        `mapstructure:"public-base-url"`                  // 站点公开访问地址（用于邮件链接与 OIDC 回调）
}

// Location 返回业务时区。
func (c *Config) Location() (*time.Location, error) {
	return time.LoadLocation(c.Timezone)
}

func (c *Config) validate() error {
	if c.Addr == "" {
		return fmt.Errorf("addr must not be empty")
	}
	// crypto-provider 只允许两个算法提供者常量；非法值启动期拒绝，不做静默兜底。
	switch c.CryptoProvider {
	case crypto.ProviderInternational, crypto.ProviderGM:
	default:
		return fmt.Errorf("crypto-provider must be international or gm")
	}
	switch c.DBType {
	case DBTypeSQLite, DBTypeMySQL, DBTypePostgres, DBTypeKingbase, DBTypeOpenGauss:
	default:
		return fmt.Errorf("unsupported db-type %q (want sqlite, mysql, postgres, kingbase or opengauss)", c.DBType)
	}
	if c.DBDSN == "" {
		return fmt.Errorf("db-dsn must not be empty")
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil {
		return fmt.Errorf("invalid timezone %q: %w", c.Timezone, err)
	}
	// usage-buffer 已废弃（用量改为同步记账），但仍保留解析与校验以兼容旧配置。
	if c.UsageBuffer < 1 {
		return fmt.Errorf("usage-buffer must be >= 1")
	}
	// webhook-buffer 与 usage-buffer 同策略：非法配置直接拒绝启动（不做静默归一），
	// 避免「配置写错但服务照常起来」的隐性偏差。
	if c.WebhookBuffer < 1 {
		return fmt.Errorf("webhook-buffer must be >= 1")
	}
	if c.WebhookDeliveryRetentionDays < 0 {
		return fmt.Errorf("webhook-delivery-retention-days must be >= 0")
	}
	if c.ResponseRetentionDays < 0 {
		return fmt.Errorf("response-retention-days must be >= 0")
	}
	if c.MCPCallRetentionDays < 0 {
		return fmt.Errorf("mcp-call-retention-days must be >= 0")
	}
	if c.AgentCallRetentionDays < 0 {
		return fmt.Errorf("agent-call-retention-days must be >= 0")
	}
	if c.GuardrailRunRetentionDays < 0 {
		return fmt.Errorf("guardrail-run-retention-days must be >= 0")
	}
	if c.NotificationRetentionDays < 0 {
		return fmt.Errorf("notification-retention-days must be >= 0")
	}
	// 上界校验（按天计的保留期共用，理由见 maxRetentionDays 的注释）：
	// 把 time.Duration 溢出挡在启动期，而不是让它静默退化成「永不清理」。
	if c.WebhookDeliveryRetentionDays > maxRetentionDays {
		return fmt.Errorf("webhook-delivery-retention-days must be <= %d", maxRetentionDays)
	}
	if c.ResponseRetentionDays > maxRetentionDays {
		return fmt.Errorf("response-retention-days must be <= %d", maxRetentionDays)
	}
	if c.MCPCallRetentionDays > maxRetentionDays {
		return fmt.Errorf("mcp-call-retention-days must be <= %d", maxRetentionDays)
	}
	if c.AgentCallRetentionDays > maxRetentionDays {
		return fmt.Errorf("agent-call-retention-days must be <= %d", maxRetentionDays)
	}
	if c.GuardrailRunRetentionDays > maxRetentionDays {
		return fmt.Errorf("guardrail-run-retention-days must be <= %d", maxRetentionDays)
	}
	if c.NotificationRetentionDays > maxRetentionDays {
		return fmt.Errorf("notification-retention-days must be <= %d", maxRetentionDays)
	}
	// 后台超时必须为正：0 会让每个 background 任务一启动即超时，
	// 这类配置错误应当在启动期暴露，而不是变成一片 failed 行。
	if c.ResponseBackgroundTimeout <= 0 {
		return fmt.Errorf("response-background-timeout must be positive")
	}
	// 数据面请求体上限：下限 1 MiB 与历史行为一致，上限防止误配成「几乎不限」把内存打满。
	if c.MaxRequestBodyMB < 1 || c.MaxRequestBodyMB > maxRequestBodyMB {
		return fmt.Errorf("max-request-body-mb must be between 1 and %d", maxRequestBodyMB)
	}
	if c.QuotaExceededStatus != 429 && c.QuotaExceededStatus != 403 {
		return fmt.Errorf("quota-exceeded-status must be 429 or 403")
	}
	if c.UpstreamMaxIdleConnsPerHost < 1 || c.UpstreamMaxIdleConnsPerHost > 1024 {
		return fmt.Errorf("upstream-max-idle-conns-per-host must be between 1 and 1024")
	}
	// 进程日志配置：级别/格式复用 logger 的枚举解析（与 Configure 期同一判定），非法值启动期拒绝，
	// 禁止静默归一；log-file 的非普通文件检查留给 logger.Configure（启动期同样拒绝，但依赖文件系统状态）。
	if _, err := logger.ParseLevel(c.LogLevel); err != nil {
		return fmt.Errorf("log-level: %w", err)
	}
	if _, err := logger.ParseFormat(c.LogFormat); err != nil {
		return fmt.Errorf("log-format: %w", err)
	}
	if c.LogFile != "" && strings.TrimSpace(c.LogFile) == "" {
		return fmt.Errorf("log-file must be a non-empty path")
	}
	if !c.LogConsole && c.LogFile == "" {
		return fmt.Errorf("log-console=false requires log-file")
	}
	if c.LogMaxSizeMB < 0 || c.LogMaxSizeMB > maxLogSizeMB {
		return fmt.Errorf("log-max-size-mb must be between 0 and %d", maxLogSizeMB)
	}
	if c.LogMaxBackups < 0 || c.LogMaxBackups > maxLogBackups {
		return fmt.Errorf("log-max-backups must be between 0 and %d", maxLogBackups)
	}
	if c.LogMaxAgeDays < 0 || c.LogMaxAgeDays > maxLogAgeDays {
		return fmt.Errorf("log-max-age-days must be between 0 and %d", maxLogAgeDays)
	}
	if c.LogSlowSQLThresholdMS < 0 {
		return fmt.Errorf("log-slow-sql-threshold-ms must be >= 0 (0 = disable slow SQL logging)")
	}
	if err := debugsrv.ValidateAddr(c.DebugAddr); err != nil {
		return fmt.Errorf("debug-addr: %w", err)
	}
	// 请求日志三项配置：非法值一律在启动期拒绝，禁止静默归一（design：请求日志插件能力）。
	if c.RequestLog == "" {
		return fmt.Errorf("request-log must not be empty")
	}
	if c.RequestLogConfig != "" && !isJSONObject(c.RequestLogConfig) {
		return fmt.Errorf("request-log-config must be a valid JSON object")
	}
	if c.RequestLogConfigFile != "" && strings.TrimSpace(c.RequestLogConfigFile) == "" {
		return fmt.Errorf("request-log-config-file must be a non-empty path")
	}
	// 日志回调三项配置：与请求日志同口径，非法值启动期拒绝，禁止静默归一。
	if c.Callback == "" {
		return fmt.Errorf("callback must not be empty")
	}
	if c.CallbackConfig != "" && !isJSONObject(c.CallbackConfig) {
		return fmt.Errorf("callback-config must be a valid JSON object")
	}
	if c.CallbackConfigFile != "" && strings.TrimSpace(c.CallbackConfigFile) == "" {
		return fmt.Errorf("callback-config-file must be a non-empty path")
	}
	// 记忆集成三项配置：与请求日志/日志回调同口径，非法值启动期拒绝，禁止静默归一；
	// -memory 只接受 none | core，其余（含空串）直接拒绝。
	if c.Memory == "" {
		return fmt.Errorf("memory must not be empty")
	}
	switch c.Memory {
	case "none", "core":
	default:
		return fmt.Errorf("unsupported memory mode %q (want none or core)", c.Memory)
	}
	if c.MemoryConfig != "" && !isJSONObject(c.MemoryConfig) {
		return fmt.Errorf("memory-config must be a valid JSON object")
	}
	if c.MemoryConfigFile != "" && strings.TrimSpace(c.MemoryConfigFile) == "" {
		return fmt.Errorf("memory-config-file must be a non-empty path")
	}
	// 告警内联配置与文件路径：与请求日志/日志回调同口径，非法值启动期拒绝，禁止静默归一；
	// -metrics-public 是布尔 flag，非法取值由 flag/envBool 解析阶段拒绝。
	if c.AlertConfig != "" && !isJSONObject(c.AlertConfig) {
		return fmt.Errorf("alert-config must be a valid JSON object")
	}
	if c.AlertConfigFile != "" && strings.TrimSpace(c.AlertConfigFile) == "" {
		return fmt.Errorf("alert-config-file must be a non-empty path")
	}
	// 启动期清单与 spec root：空白清单路径按同口径拒绝；root 复用统一来源校验器，
	// 相对路径、根分区、符号链接、world-writable、属主不符一律拒绝启动，空 root 是合法的 URL-only 模式。
	if c.MCPOpenAPIManifest != "" {
		if strings.TrimSpace(c.MCPOpenAPIManifest) == "" {
			return fmt.Errorf("mcp-openapi-manifest must be a non-empty path")
		}
		// 磁盘清单与 spec root 同属受信配置，只允许绝对路径；权限/属主/符号链接
		// 由启动装配点经统一来源校验器 ReadManifest 复核。
		if !filepath.IsAbs(c.MCPOpenAPIManifest) {
			return fmt.Errorf("mcp-openapi-manifest must be an absolute path")
		}
	}
	if err := (&mcp.SpecSource{SpecRoot: c.MCPOpenAPISpecRoot}).ValidateRoot(); err != nil {
		return fmt.Errorf("mcp-openapi-spec-root is invalid: %w", err)
	}
	// Redis 连接串仅在非空时校验；空串表示进程内限流，无需 Redis。
	if c.RedisURL != "" {
		if _, err := redis.ParseURL(c.RedisURL); err != nil {
			return fmt.Errorf("invalid redis-url: %w", err)
		}
	}
	if c.OIDCIssuerURL != "" {
		u, err := url.Parse(c.OIDCIssuerURL)
		valid := err == nil
		if valid {
			scheme := strings.ToLower(u.Scheme)
			host := strings.ToLower(u.Hostname())
			valid = host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
				(scheme == "https" || (scheme == "http" && (host == "localhost" || host == "127.0.0.1")))
		}
		if !valid {
			return errors.New("oidc-issuer-url must be an https URL")
		}
	}
	if len(c.OIDCIssuerURL) > 512 {
		return errors.New("oidc-issuer-url is too long")
	}
	if len(c.OIDCClientID) > 255 {
		return errors.New("oidc-client-id is too long")
	}
	if len(c.OIDCDisplayName) > 64 {
		return errors.New("oidc-display-name is too long")
	}
	if len(c.OIDCClientSecret) > 512 {
		return errors.New("oidc-client-secret is too long")
	}
	if c.OIDCEnabled && (c.OIDCIssuerURL == "" || c.OIDCClientID == "" || c.OIDCClientSecret == "") {
		return errors.New("oidc-issuer-url, oidc-client-id and oidc-client-secret are required when oidc-enabled is true")
	}
	// 站点公开地址：非空须为绝对 http(s) URL 且不含 query/fragment（与 notify 校验口径一致）。
	if c.PublicBaseURL != "" {
		u, err := url.Parse(c.PublicBaseURL)
		valid := err == nil
		if valid {
			scheme := strings.ToLower(u.Scheme)
			valid = (scheme == "http" || scheme == "https") && u.Host != "" && u.RawQuery == "" && u.Fragment == ""
		}
		if !valid {
			return errors.New("public-base-url must be an absolute http(s) URL")
		}
		if u, _ := url.Parse(c.PublicBaseURL); u != nil && strings.TrimRight(u.Path, "/") != "" {
			return errors.New("public-base-url must not contain a path")
		}
	}
	if c.OIDCEnabled && c.PublicBaseURL == "" {
		return errors.New("public-base-url is required when oidc-enabled is true")
	}
	// 邮件通知（SMTP）：复用 notify 校验规则，错误原文透传（public-base-url 已单独校验）。
	if err := notify.ValidateSMTPConfig(&notify.SMTPConfig{
		Host:     c.SMTPHost,
		Port:     c.SMTPPort,
		Username: c.SMTPUsername,
		Password: c.SMTPPassword,
		From:     c.SMTPFrom,
		Security: c.SMTPSecurity,
	}); err != nil {
		return fmt.Errorf("smtp-config: %w", err)
	}
	// 生产模式（未传 -dev）必须配置主密钥：缺主密钥时密钥类字段明文落库，不能默认接受。
	// 只有显式 -dev 才允许缺省（保持明文 + 启动告警）；旧主密钥只有在存在当前主密钥时才有意义。
	if !c.Dev && strings.TrimSpace(c.MasterKey) == "" {
		return errors.New("master key is required unless -dev is set: pass -master-key or AIGATE_MASTER_KEY, or use -dev")
	}
	if strings.TrimSpace(c.PreviousMasterKey) != "" && strings.TrimSpace(c.MasterKey) == "" {
		return errors.New("previous-master-key requires master-key")
	}
	return nil
}

// isJSONObject 判断 s 是否为合法 JSON 对象：首个非空字符为 '{' 且整体为合法 JSON。
func isJSONObject(s string) bool {
	trimmed := strings.TrimSpace(s)
	return len(trimmed) > 0 && trimmed[0] == '{' && json.Valid([]byte(s))
}
