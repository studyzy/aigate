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

package model

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHasRowLock(t *testing.T) {
	cases := []struct {
		d    Dialect
		want bool
	}{
		{DialectSQLite, false},
		{DialectMySQL, true},
		{DialectPostgres, true},
	}
	for _, tc := range cases {
		if got := (&Store{dialect: tc.d}).hasRowLock(); got != tc.want {
			t.Errorf("hasRowLock(%s) = %v, want %v", tc.d, got, tc.want)
		}
	}
}

func TestUsageTurnKeyExprDialect(t *testing.T) {
	m := usageTurnKeyExprForDialect(DialectMySQL, "o")
	if !strings.Contains(m, "CONCAT('r:', o.id)") {
		t.Errorf("mysql expression = %q", m)
	}
	for _, d := range []Dialect{DialectPostgres, DialectSQLite} {
		got := usageTurnKeyExprForDialect(d, "o")
		if strings.Contains(got, "CONCAT") || !strings.Contains(got, "'r:' || o.id") {
			t.Errorf("%s expression = %q, want || form", d, got)
		}
	}
}

// TestWithTxPreservesDialect 验证事务内派生的 Store 继承连接方言（否则 MySQL 会丢 FOR UPDATE）。
func TestWithTxPreservesDialect(t *testing.T) {
	s, err := Open(DBTypeSQLite, filepath.Join(t.TempDir(), "dialect.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	// 人工标记为 MySQL 方言，断言事务内 Store 原样继承，不依赖真实 MySQL 连接。
	s.dialect = DialectMySQL
	err = s.WithTx(context.Background(), func(tx *Store) error {
		if !tx.hasRowLock() {
			t.Errorf("tx dialect = %s, want inherited %s", tx.dialect, DialectMySQL)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("with tx: %v", err)
	}
}

func TestGroupAdvisoryLockKey(t *testing.T) {
	a := groupAdvisoryLockKey("openai", "gpt-4o")
	if a != groupAdvisoryLockKey("openai", "gpt-4o") {
		t.Fatal("key is not deterministic")
	}
	if a == groupAdvisoryLockKey("openai", "gpt-4o-mini") {
		t.Fatal("different groups share a lock key")
	}
	if a == groupAdvisoryLockKey("azure", "gpt-4o") {
		t.Fatal("different providers share a lock key")
	}
}

// TestAssistantSessionEventsBatchSQLDialectQuoting 覆盖批量会话事件查询的标识符引用：
// PostgreSQL 族必须用双引号引用 event 且不得出现反引号，MySQL/SQLite 保持反引号。
func TestAssistantSessionEventsBatchSQLDialectQuoting(t *testing.T) {
	pg := assistantSessionEventsBatchSQL(DialectPostgres)
	if !strings.Contains(pg, `e."event" AS event_body`) {
		t.Errorf("postgres SQL should quote event with double quotes: %s", pg)
	}
	if strings.Contains(pg, "`") {
		t.Errorf("postgres SQL must not contain backticks: %s", pg)
	}
	for _, d := range []Dialect{DialectMySQL, DialectSQLite} {
		got := assistantSessionEventsBatchSQL(d)
		if !strings.Contains(got, "e.`event` AS event_body") {
			t.Errorf("%s SQL should quote event with backticks: %s", d, got)
		}
	}
	if got := quoteIdentifierForDialect(DialectPostgres, "event"); got != `"event"` {
		t.Errorf("quoteIdentifierForDialect(postgres) = %q, want double quotes", got)
	}
	if got := quoteIdentifierForDialect(DialectMySQL, "event"); got != "`event`" {
		t.Errorf("quoteIdentifierForDialect(mysql) = %q, want backticks", got)
	}
}

// TestOpenConfigNowFuncUTCForPostgresFamily 覆盖自动时间戳的写入时区：PostgreSQL 族把
// GORM 自动时间统一为 UTC（timestamp 列只存墙上时钟），MySQL/SQLite 保持 GORM 默认。
func TestOpenConfigNowFuncUTCForPostgresFamily(t *testing.T) {
	for _, dbType := range []string{DBTypePostgres, DBTypeKingbase, DBTypeOpenGauss} {
		cfg := openConfig(dbType)
		if cfg.NowFunc == nil {
			t.Fatalf("openConfig(%s).NowFunc is nil, want UTC clock", dbType)
		}
		if got := cfg.NowFunc(); got.Location() != time.UTC {
			t.Errorf("openConfig(%s).NowFunc() location = %v, want UTC", dbType, got.Location())
		}
	}
	for _, dbType := range []string{DBTypeMySQL, DBTypeSQLite} {
		cfg := openConfig(dbType)
		if cfg.NowFunc != nil {
			t.Errorf("openConfig(%s).NowFunc is non-nil, want nil (GORM default unchanged)", dbType)
		}
	}
}

// TestPGTimeHelpersOnlyNormalizePostgres 覆盖显式时间参数的方言处理：仅 PostgreSQL 族归一为
// UTC；SQLite/MySQL 保留调用方原表示，避免破坏既有本地时间写入与文本/日期比较。
func TestPGTimeHelpersOnlyNormalizePostgres(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	local := time.Date(2026, 12, 30, 12, 34, 56, 0, loc)
	pg := &Store{dialect: DialectPostgres}
	if got := pg.pgTime(local); got.Location() != time.UTC || !got.Equal(local) {
		t.Errorf("pgTime(postgres) = %v, want UTC instant of %v", got, local)
	}
	for _, s := range []*Store{{dialect: DialectMySQL}, {dialect: DialectSQLite}} {
		if got := s.pgTime(local); got.Location() != loc || !got.Equal(local) {
			t.Errorf("pgTime(%s) = %v, want caller representation %v", s.dialect, got, local)
		}
	}
	fields := map[string]any{"at": local, "ptr": &local}
	pg.normalizeTimeFields(fields)
	if got := fields["at"].(time.Time); got.Location() != time.UTC {
		t.Errorf("normalizeTimeFields(at) location = %v, want UTC", got.Location())
	}
	if got := fields["ptr"].(*time.Time); got == nil || got.Location() != time.UTC {
		t.Errorf("normalizeTimeFields(ptr) = %v, want UTC pointer", got)
	}
	myFields := map[string]any{"at": local, "ptr": &local}
	(&Store{dialect: DialectMySQL}).normalizeTimeFields(myFields)
	if got := myFields["at"].(time.Time); got.Location() != loc {
		t.Errorf("normalizeTimeFields(mysql at) location = %v, want caller %v", got.Location(), loc)
	}
	if got := myFields["ptr"].(*time.Time); got == nil || got.Location() != loc {
		t.Errorf("normalizeTimeFields(mysql ptr) = %v, want caller representation", got)
	}
}
