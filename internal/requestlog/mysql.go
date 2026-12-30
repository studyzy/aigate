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

package requestlog

// 本文件实现自包含的 mysql 请求日志插件：连接独立的 MySQL 数据库（与主库 schema 解耦），
// 表结构、索引与配置校验全部自带，不复用也不改动核心库的 schema（sql/init.sql、internal/model）。

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

const (
	// defaultMySQLRetentionDays 是未配置 retention_days 时的默认保留天数。
	defaultMySQLRetentionDays = 7
	// maxMySQLRetentionDays 与 sqlite/postgres 实现保持一致（36500 天），避免 Duration 溢出。
	maxMySQLRetentionDays = 36500
	// defaultMySQLPageSize 与 queryparams.DefaultPageSize 一致，供零值 Query 兜底。
	defaultMySQLPageSize = 50
	// mysqlListColumns 是列表查询显式选取的列：排除四个正文/头列，避免列表回带大字段。
	mysqlListColumns = "id, created_at, method, path, model, api_key_hash, provider_model_id, status_code, latency_ms, ttft_ms, stream, error, truncated"
)

var (
	errMySQLClosed         = errors.New("request log mysql plugin is closed")
	errMySQLNotInitialized = errors.New("request log mysql plugin is not initialized")
)

// mysqlConfig 是插件私有配置；dsn 必填，retention_days 为 0 表示永不清理。
type mysqlConfig struct {
	DSN           string `json:"dsn"`
	RetentionDays int    `json:"retention_days"`
}

// mysqlRow 是插件自有表 request_logs 的 GORM 模型，列与 Entry 一一对应。
// 主键与索引列用带长度 varchar（满足 InnoDB 3072 字节索引上限），正文大字段用 mediumtext 避免 64KB 溢出。
type mysqlRow struct {
	ID              string    `gorm:"column:id;size:64;primaryKey"`
	CreatedAt       time.Time `gorm:"column:created_at;type:datetime(3);index:idx_rl_created_at;index:idx_rl_created_hash,priority:1"`
	Method          string    `gorm:"column:method;size:32"`
	Path            string    `gorm:"column:path;size:512;index:idx_rl_path"`
	Model           string    `gorm:"column:model;size:255;index:idx_rl_model"`
	APIKeyHash      string    `gorm:"column:api_key_hash;size:64;index:idx_rl_api_key_hash;index:idx_rl_created_hash,priority:2"`
	ProviderModelID uint      `gorm:"column:provider_model_id;index:idx_rl_provider_model_id"`
	StatusCode      int       `gorm:"column:status_code;index:idx_rl_status_code"`
	LatencyMS       int       `gorm:"column:latency_ms;index:idx_rl_latency_ms"`
	TTFTMS          int       `gorm:"column:ttft_ms"`
	Stream          bool      `gorm:"column:stream"`
	RequestBody     string    `gorm:"column:request_body;type:mediumtext"`
	ResponseBody    string    `gorm:"column:response_body;type:mediumtext"`
	RequestHeaders  string    `gorm:"column:request_headers;type:text"`
	ResponseHeaders string    `gorm:"column:response_headers;type:text"`
	Error           string    `gorm:"column:error;type:text"`
	Truncated       bool      `gorm:"column:truncated"`
}

// TableName 固定表名；不声明会被 GORM 按 Go 类型名复数化成 mysql_rows。
func (mysqlRow) TableName() string { return "request_logs" }

// mysqlPlugin 独占一个 MySQL 连接池；mu 保护关闭与在途读写的竞态（R18）。
type mysqlPlugin struct {
	mu sync.RWMutex

	db        *gorm.DB
	sqlDB     *sql.DB
	retention time.Duration
	closed    bool
}

var (
	_ Plugin = (*mysqlPlugin)(nil)
	_ Reader = (*mysqlPlugin)(nil)
)

func init() {
	Register("mysql", func() Plugin { return &mysqlPlugin{} })
}

func (*mysqlPlugin) Name() string { return "mysql" }

// parseMySQLConfig 解析并校验私有配置：先把默认保留期写进结构体，再用 raw 覆盖。
// 解码用 DisallowUnknownFields，拼错的未知键在启动期直接报错。
func parseMySQLConfig(raw json.RawMessage) (mysqlConfig, error) {
	cfg := mysqlConfig{RetentionDays: defaultMySQLRetentionDays}
	if len(raw) > 0 {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return mysqlConfig{}, errors.New("mysql config must be a JSON object")
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return mysqlConfig{}, fmt.Errorf("invalid mysql config: %w", err)
		}
	}
	if strings.TrimSpace(cfg.DSN) == "" {
		return mysqlConfig{}, errors.New("mysql dsn must not be empty")
	}
	if cfg.RetentionDays < 0 || cfg.RetentionDays > maxMySQLRetentionDays {
		return mysqlConfig{}, fmt.Errorf("mysql retention_days must be between 0 and %d", maxMySQLRetentionDays)
	}
	return cfg, nil
}

// normalizeMySQLDSN 强制开启 parseTime 并固定 loc=UTC，保证 datetime(3) 列能正确扫描回 time.Time。
func normalizeMySQLDSN(dsn string) (string, error) {
	cfg, err := mysqlDriver.ParseDSN(dsn)
	if err != nil {
		return "", fmt.Errorf("invalid mysql dsn: %w", err)
	}
	if strings.TrimSpace(cfg.DBName) == "" {
		return "", errors.New("mysql dsn must specify a database name")
	}
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.MultiStatements = false
	return cfg.FormatDSN(), nil
}

// Init 打开自有 MySQL 连接池并自动建表建索引（仅 request_logs 一张表，不动业务表）。
// 目标库字符集应为 utf8mb4；失败时关闭已打开的连接，不留句柄。
func (p *mysqlPlugin) Init(ctx context.Context, raw json.RawMessage) error {
	cfg, err := parseMySQLConfig(raw)
	if err != nil {
		return err
	}
	dsn, err := normalizeMySQLDSN(cfg.DSN)
	if err != nil {
		return err
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{
		// 静默日志：正文可能含敏感数据，且避免 record-not-found 噪声进入日志。
		Logger: logger.Default.LogMode(logger.Silent),
		NowFunc: func() time.Time {
			return time.Now().UTC()
		},
	})
	if err != nil {
		return fmt.Errorf("open request log mysql: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("get request log mysql db: %w", err)
	}
	// 写入由单消费者异步批量提交，设置连接池上限避免挤占数据库连接。
	sqlDB.SetMaxOpenConns(20)
	sqlDB.SetMaxIdleConns(5)
	if err := db.WithContext(ctx).AutoMigrate(&mysqlRow{}); err != nil {
		_ = sqlDB.Close()
		return fmt.Errorf("migrate request_logs: %w", err)
	}

	p.mu.Lock()
	p.db = db
	p.sqlDB = sqlDB
	p.retention = time.Duration(cfg.RetentionDays) * 24 * time.Hour
	p.closed = false
	p.mu.Unlock()
	return nil
}

// acquire 在关闭后返回良性错误；R18：Stop 超时后 Close 与在途 Write/Prune 并发时不 panic。
func (p *mysqlPlugin) acquire() (*gorm.DB, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed {
		return nil, errMySQLClosed
	}
	if p.db == nil {
		return nil, errMySQLNotInitialized
	}
	return p.db, nil
}

// fromMySQLEntry 把契约 Entry 映射为自有表行；创建时间统一转 UTC。
func fromMySQLEntry(e Entry) mysqlRow {
	created := e.CreatedAt.UTC()
	if created.IsZero() {
		created = time.Now().UTC()
	}
	return mysqlRow{
		ID:              e.ID,
		CreatedAt:       created,
		Method:          e.Method,
		Path:            e.Path,
		Model:           e.Model,
		APIKeyHash:      e.APIKeyHash,
		ProviderModelID: e.ProviderModelID,
		StatusCode:      e.StatusCode,
		LatencyMS:       e.LatencyMS,
		TTFTMS:          e.TTFTMS,
		Stream:          e.Stream,
		RequestBody:     e.RequestBody,
		ResponseBody:    e.ResponseBody,
		RequestHeaders:  e.RequestHeaders,
		ResponseHeaders: e.ResponseHeaders,
		Error:           e.Error,
		Truncated:       e.Truncated,
	}
}

func toMySQLRow(r mysqlRow) Row {
	return Row{
		ID:              r.ID,
		CreatedAt:       r.CreatedAt.UTC(),
		Method:          r.Method,
		Path:            r.Path,
		Model:           r.Model,
		APIKeyHash:      r.APIKeyHash,
		ProviderModelID: r.ProviderModelID,
		StatusCode:      r.StatusCode,
		LatencyMS:       r.LatencyMS,
		TTFTMS:          r.TTFTMS,
		Stream:          r.Stream,
		Error:           r.Error,
		Truncated:       r.Truncated,
	}
}

func toMySQLEntry(r mysqlRow) Entry {
	return Entry{
		ID:              r.ID,
		CreatedAt:       r.CreatedAt.UTC(),
		Method:          r.Method,
		Path:            r.Path,
		Model:           r.Model,
		APIKeyHash:      r.APIKeyHash,
		ProviderModelID: r.ProviderModelID,
		StatusCode:      r.StatusCode,
		LatencyMS:       r.LatencyMS,
		TTFTMS:          r.TTFTMS,
		Stream:          r.Stream,
		RequestBody:     r.RequestBody,
		ResponseBody:    r.ResponseBody,
		RequestHeaders:  r.RequestHeaders,
		ResponseHeaders: r.ResponseHeaders,
		Error:           r.Error,
		Truncated:       r.Truncated,
	}
}

// buildMySQLWhere 逐项拼装 Query 的过滤条件；Start/End 是已解析好的 UTC 时刻，
// 用半开区间 [Start, End)。LIKE 大小写敏感性跟随表/列 collation（utf8mb4 默认不区分大小写）。
func buildMySQLWhere(q Query) (string, []any) {
	var conds []string
	var args []any
	if q.Start != nil {
		conds = append(conds, "created_at >= ?")
		args = append(args, q.Start.UTC())
	}
	if q.End != nil {
		conds = append(conds, "created_at < ?")
		args = append(args, q.End.UTC())
	}
	if q.APIKeyHash != "" {
		conds = append(conds, "api_key_hash = ?")
		args = append(args, q.APIKeyHash)
	}
	if q.Model != "" {
		conds = append(conds, "model = ?")
		args = append(args, q.Model)
	}
	if q.ProviderModelID != 0 {
		conds = append(conds, "provider_model_id = ?")
		args = append(args, q.ProviderModelID)
	}
	if q.Path != "" {
		conds = append(conds, "path = ?")
		args = append(args, q.Path)
	}
	if q.StatusCode != 0 {
		conds = append(conds, "status_code = ?")
		args = append(args, q.StatusCode)
	}
	if q.Stream != nil {
		conds = append(conds, "stream = ?")
		args = append(args, *q.Stream)
	}
	if q.MinLatencyMS > 0 {
		conds = append(conds, "latency_ms >= ?")
		args = append(args, q.MinLatencyMS)
	}
	if q.MaxLatencyMS > 0 {
		conds = append(conds, "latency_ms <= ?")
		args = append(args, q.MaxLatencyMS)
	}
	if q.Q != "" {
		conds = append(conds, "(request_body LIKE ? ESCAPE '\\\\' OR response_body LIKE ? ESCAPE '\\\\')")
		like := "%" + escapeLike(q.Q) + "%"
		args = append(args, like, like)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return strings.Join(conds, " AND "), args
}

// Write 批量插入，按主键 id 幂等（重复采集/重放不产生重复行）。
func (p *mysqlPlugin) Write(ctx context.Context, entries []Entry) error {
	if len(entries) == 0 {
		return nil
	}
	db, err := p.acquire()
	if err != nil {
		return err
	}
	rows := make([]mysqlRow, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, fromMySQLEntry(e))
	}
	if err := db.WithContext(ctx).
		Clauses(clause.OnConflict{DoNothing: true}).
		CreateInBatches(rows, BatchSize).Error; err != nil {
		return fmt.Errorf("write request logs: %w", err)
	}
	return nil
}

// Search 先 Count 再分页取列表；列表用 Select 排除四个正文/头列，Rows 恒为非 nil 切片。
func (p *mysqlPlugin) Search(ctx context.Context, q Query) (Page, error) {
	empty := Page{Rows: []Row{}}
	db, err := p.acquire()
	if err != nil {
		return empty, err
	}
	page, pageSize := q.Page, q.PageSize
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = defaultMySQLPageSize
	}
	where, args := buildMySQLWhere(q)

	// 每次新建链，避免 Count 与 Find 共用 *gorm.DB 时互相污染 statement。
	scope := func() *gorm.DB {
		tx := db.WithContext(ctx).Model(&mysqlRow{})
		if where != "" {
			tx = tx.Where(where, args...)
		}
		return tx
	}

	var total int64
	if err := scope().Count(&total).Error; err != nil {
		return empty, fmt.Errorf("count request logs: %w", err)
	}
	var rows []mysqlRow
	if err := scope().
		Select(mysqlListColumns).
		Order("created_at DESC, id DESC").
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		Find(&rows).Error; err != nil {
		return empty, fmt.Errorf("list request logs: %w", err)
	}
	out := Page{
		Rows:     make([]Row, 0, len(rows)),
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}
	for _, r := range rows {
		out.Rows = append(out.Rows, toMySQLRow(r))
	}
	return out, nil
}

// Get 返回含正文的完整 Entry；查不到映射为契约哨兵 ErrNotFound。
func (p *mysqlPlugin) Get(ctx context.Context, id string) (*Entry, error) {
	db, err := p.acquire()
	if err != nil {
		return nil, err
	}
	var row mysqlRow
	if err := db.WithContext(ctx).Where("id = ?", id).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get request log %q: %w", id, err)
	}
	e := toMySQLEntry(row)
	return &e, nil
}

// Prune 删除创建时间早于 before 的行（半开），返回实际删除条数。
func (p *mysqlPlugin) Prune(ctx context.Context, before time.Time) (int64, error) {
	db, err := p.acquire()
	if err != nil {
		return 0, err
	}
	tx := db.WithContext(ctx).Where("created_at < ?", before.UTC()).Delete(&mysqlRow{})
	if tx.Error != nil {
		return 0, fmt.Errorf("prune request logs: %w", tx.Error)
	}
	return tx.RowsAffected, nil
}

// Retention 返回配置的保留期；0 表示核心不启动清理循环。
func (p *mysqlPlugin) Retention() time.Duration {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.retention
}

// Close 关闭底层 sql.DB；幂等且并发安全（R18），Init 失败后调用也安全。
func (p *mysqlPlugin) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	sqlDB := p.sqlDB
	p.mu.Unlock()

	if sqlDB == nil {
		return nil
	}
	if err := sqlDB.Close(); err != nil {
		return fmt.Errorf("close request log mysql db: %w", err)
	}
	return nil
}
