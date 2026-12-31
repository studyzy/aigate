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

// Package model 提供网关的数据模型与存储访问。
// 单租户设计：进程内持有唯一 *gorm.DB，通过 Store 的方法访问；不引入多租户上下文。
package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/tencentcloud/aigate/internal/logger"
)

const (
	// DBTypeSQLite 本地开发/体验（SQLite 单写，不可多副本部署）。
	DBTypeSQLite = "sqlite"
	// DBTypeMySQL 生产部署。
	DBTypeMySQL = "mysql"
	// DBTypePostgres PostgreSQL 族数据库（含 openGauss / 人大金仓等兼容协议）。
	DBTypePostgres = "postgres"
	// DBTypeKingbase 人大金仓（PostgreSQL 兼容协议）。
	DBTypeKingbase = "kingbase"
	// DBTypeOpenGauss openGauss（PostgreSQL 兼容协议）。
	DBTypeOpenGauss = "opengauss"
)

// Store 数据访问入口。
type Store struct {
	db      *gorm.DB
	dialect Dialect
}

// Open 按类型打开数据库连接。slowSQLThreshold 可选指定慢 SQL 日志阈值（缺省 200ms；传 0 关闭慢 SQL 日志）。
func Open(dbType, dsn string, slowSQLThreshold ...time.Duration) (*Store, error) {
	var dialector gorm.Dialector
	switch dbType {
	case DBTypeSQLite:
		dialector = sqlite.Open(sqliteDSNWithPragmas(dsn))
	case DBTypeMySQL:
		dialector = mysql.Open(dsn)
	case DBTypeKingbase, DBTypeOpenGauss, DBTypePostgres:
		dialector = postgres.Open(dsn)
	default:
		return nil, fmt.Errorf("unsupported db type %q", dbType)
	}
	db, err := gorm.Open(dialector, openConfig(dbType, slowSQLThreshold...))
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(50)
		sqlDB.SetMaxIdleConns(10)
		sqlDB.SetConnMaxLifetime(time.Hour)
	}
	return &Store{db: db, dialect: dialectOfDB(db)}, nil
}

// openConfig 返回 GORM 配置：PostgreSQL 族把 GORM 自动时间统一为 UTC（timestamp 列只存墙上时钟），
// openGauss 改写 GORM 的 ON CONFLICT 子句。
func openConfig(dbType string, slowSQLThreshold ...time.Duration) *gorm.Config {
	cfg := &gorm.Config{
		Logger: newDBLogger(slowSQLThreshold...),
		// TranslateError 把驱动级错误翻译成 gorm 的可判定哨兵（如 gorm.ErrDuplicatedKey）。
		// 没有它，唯一键冲突只是一句 "UNIQUE constraint failed" 文本，调用方无法与真正的
		// 故障区分，只能一律按 ERROR 处理（response_states 的重复落库即依赖该判定）。
		TranslateError: true,
	}
	switch dbType {
	case DBTypeKingbase, DBTypeOpenGauss, DBTypePostgres:
		// PostgreSQL 族的时间列是 timestamp without time zone，pgx 只保留墙上时钟字段并丢弃时区；
		// GORM 自动时间统一按 UTC 写入，避免进程本地时区（如 Asia/Shanghai）导致时间偏移。
		cfg.NowFunc = func() time.Time { return time.Now().UTC() }
	}
	if dbType == DBTypeOpenGauss {
		// openGauss 不支持 PostgreSQL 的 ON CONFLICT 语法，改写成 ON DUPLICATE KEY UPDATE。
		cfg.ClauseBuilders = openGaussClauseBuilders()
	}
	return cfg
}

// newDBLogger 构造 GORM 日志器：警告级别、忽略 record-not-found 噪声，并开启
// ParameterizedQueries —— 只打印占位符 SQL、不做参数回填，避免密钥类明文（api_key /
// credential secrets / webhook secret）随失败语句或慢查询进入日志。
// slowSQLThreshold 缺省 200ms；显式传 0 时关闭慢 SQL 日志（GORM SlowThreshold=0 原生语义）。
func newDBLogger(slowSQLThreshold ...time.Duration) gormlogger.Interface {
	threshold := 200 * time.Millisecond
	if len(slowSQLThreshold) > 0 {
		threshold = slowSQLThreshold[0]
	}
	return gormlogger.New(logger.NewStdLogger(logger.LevelWarn), gormlogger.Config{
		SlowThreshold:             threshold,
		LogLevel:                  gormlogger.Warn,
		IgnoreRecordNotFoundError: true,
		ParameterizedQueries:      true,
	})
}

// sqliteDSNWithPragmas 为 SQLite DSN 追加并发相关参数：
// busy_timeout 让写锁冲突时等待而不是立刻报 SQLITE_BUSY（用量记账写入与请求读并发）；
// journal_mode=WAL 提升读写并发；
// _txlock=immediate 让事务在 BEGIN 时即取写锁，避免 deferred 事务先读后写升级写锁时
// 因快照冲突立刻失败（busy_timeout 对升级失败不生效）。调用方已显式配置 _pragma 时保持不变。
func sqliteDSNWithPragmas(dsn string) string {
	if strings.Contains(dsn, "_pragma=") {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_txlock=immediate"
}

// autoMigrateModels 是需要建表的全部 GORM 模型，顺序即建表顺序。
// 独立成变量是给 schema 一致性测试用的：它与 sql/init.sql 必须一一对应。
var autoMigrateModels = []any{
	&User{},
	&UserSession{},
	&AIModel{},
	&APIKey{},
	&LLMUsageLog{},
	&DailyUsageSummary{},
	&DailyUsageModel{},
	&DailyUsageKey{},
	&DailyUsageUser{},
	&DailyUsageGroup{},
	&DailyUsageAgent{},
	&DailyUsageError{},
	&Group{},
	&GroupAdmin{},
	&ProjectAdmin{},
	&Setting{},
	&OIDCLoginState{},
	&Credential{},
	&Webhook{},
	&WebhookDelivery{},
	&Notification{},
	&ResponseState{},
	&AIModelPrice{},
	&AIModelPriceRate{},
	&AIModelPriceCorrection{},
	&BillingCalendarDay{},
	&CurrencyRate{},
	&MCPServer{},
	&APIKeyMCPServer{},
	&MCPToolCall{},
	&Agent{},
	&APIKeyAgent{},
	&AgentCall{},
	&Guardrail{},
	&GuardrailBinding{},
	&GuardrailRun{},
	&AgentContextPolicy{},
	&MemoryBinding{},
	&MemoryUserMapping{},
	&AIModelTarget{},
	&APIKeyServiceModel{},
	&APIKeyModelRateLimit{},
	&AdminAuditLog{},
	&QuotaSoftAlert{},
	&QuotaRequest{},
	&AgentUASample{},
	&AgentProfile{},
	&Session{},
	&Turn{},
	&QuotaBucket{},
	&QuotaReservation{},
	&QuotaReservationItem{},
	&UsageOutbox{},
	&FinOpsAlertOverride{},
	&FinOpsAlertState{},
	&AssistantConfig{},
	&AssistantSession{},
	&AssistantRun{},
	&AssistantSessionEvent{},
	&AssistantRunEvent{},
	&AssistantApproval{},
}

// AutoMigrate 建表（仅用于 SQLite 本地开发；MySQL 生产使用 sql/init.sql）。
func (s *Store) AutoMigrate() error {
	if err := s.db.AutoMigrate(autoMigrateModels...); err != nil {
		return err
	}
	if err := ensureUserTokenHashIndex(s.db); err != nil {
		return err
	}
	if err := ensureActiveNameKeyConstraint(s.db); err != nil {
		return err
	}
	if err := ensureDailyUsageGroupKeyIndex(s.db); err != nil {
		return err
	}
	return ensureActiveUsernameKeyConstraint(s.db)
}

// UnscopedDB 返回带 Unscoped 的会话（仅恢复工具与测试使用；生产查询不要用）。
func (s *Store) UnscopedDB() *gorm.DB { return s.db.Unscoped() }

// WithTx 在事务内执行 fn；fn 拿到的 Store 的所有方法都运行在同一事务上。
func (s *Store) WithTx(ctx context.Context, fn func(tx *Store) error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(&Store{db: tx, dialect: s.dialect})
	})
}

// Ping 检查数据库连通性。
func (s *Store) Ping(ctx context.Context) error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.PingContext(ctx)
}

// Close 关闭底层连接。
func (s *Store) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// IsNotFound 判断是否为「记录不存在」错误。
func IsNotFound(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound)
}

// IsDuplicated 判定是否为唯一键冲突（调用方据此映射 409）。
//
// 依赖 Open 开启 gorm.Config.TranslateError（把驱动错误翻译成 gorm.ErrDuplicatedKey）；
// 同时保留驱动原文兜底与 PostgreSQL 错误码分类，使关闭该开关时也不会把冲突误报成 500。
func IsDuplicated(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	// PostgreSQL 族（含兼容协议）的唯一约束冲突使用 SQLSTATE 23505。
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "Duplicate entry") ||
		strings.Contains(msg, "Error 1062")
}

// ValidationError 表示请求参数/配置层面的校验失败：调用方应映射为 400，
// 而不是把驱动/事务错误的原文当成参数错误回显（那样既误导调用方也泄漏内部细节）。
type ValidationError struct{ msg string }

// Error 实现 error 接口。
func (e *ValidationError) Error() string { return e.msg }

// IsValidationError 判断错误链中是否包含参数校验类错误。
func IsValidationError(err error) bool {
	var ve *ValidationError
	return errors.As(err, &ve)
}

// invalidInput 构造参数校验错误。
func invalidInput(format string, args ...any) error {
	return &ValidationError{msg: fmt.Sprintf(format, args...)}
}

// ---- 业务时区与日期口径 ----
//
// 自然日/月/年窗口与日聚合的日期标签均按业务时区计算；
// 日期标签统一表示为「业务时区当日 00:00 对应的 UTC 时刻」（纯日期标签，便于跨库比较）。

var businessLocation = time.UTC

// SetLocation 设置业务时区（启动时由 main 按配置调用）。
func SetLocation(loc *time.Location) {
	if loc != nil {
		businessLocation = loc
	}
}

// BusinessLocation 返回当前业务时区。
func BusinessLocation() *time.Location {
	return businessLocation
}

func localDate(t time.Time) time.Time {
	y, m, d := t.In(businessLocation).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// LocalDate 把任意时刻归一为业务时区日期标签（当日 00:00 的 UTC 表示）。
func LocalDate(t time.Time) time.Time { return localDate(t) }

// LocalToday 返回业务时区「今天」的日期标签。
func LocalToday() time.Time {
	return localDate(time.Now())
}

// pgTimeForDialect 仅对 PostgreSQL 族把绝对时间归一为 UTC：PG 的 timestamp without time zone
// 只保留墙上时钟字段，调用方传入本地时间会与 UTC 约定错位；SQLite/MySQL 既有代码按调用方
// 原表示写入与比较，转换会破坏其文本时间比较与本地日期语义，因此保持原样。
func pgTimeForDialect(d Dialect, t time.Time) time.Time {
	if d == DialectPostgres {
		return t.UTC()
	}
	return t
}

func (s *Store) pgTime(t time.Time) time.Time { return pgTimeForDialect(s.dialect, t) }

func (s *Store) pgTimePtr(t *time.Time) *time.Time {
	if t == nil || s.dialect != DialectPostgres {
		return t
	}
	v := t.UTC()
	return &v
}

// normalizeTimeFields 仅对 PostgreSQL 族把字段 map 中的绝对时间归一为 UTC（仅处理 time.Time 与 *time.Time），
// 供 Updates(map) 类写库入口复用，避免调用方传入带本地偏移的时间导致 PostgreSQL 落库偏移。
func (s *Store) normalizeTimeFields(fields map[string]any) {
	if s.dialect != DialectPostgres {
		return
	}
	for k, v := range fields {
		switch tv := v.(type) {
		case time.Time:
			fields[k] = s.pgTime(tv)
		case *time.Time:
			fields[k] = s.pgTimePtr(tv)
		}
	}
}
