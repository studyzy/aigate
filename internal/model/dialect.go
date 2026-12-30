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
	"hash/fnv"

	"gorm.io/gorm"
)

// Dialect 标识当前连接的数据库方言族。
type Dialect string

const (
	// DialectSQLite SQLite 本地开发方言（无行锁，靠单写事务串行）。
	DialectSQLite Dialect = "sqlite"
	// DialectMySQL MySQL 方言（支持行锁与 CONCAT）。
	DialectMySQL Dialect = "mysql"
	// DialectPostgres PostgreSQL 兼容方言（含 openGauss / 人大金仓等）。
	DialectPostgres Dialect = "postgres"
)

// dialectOfDB 按 gorm Dialector 名称归类方言：未知方言按 SQLite 处理以保守不加行锁。
func dialectOfDB(db *gorm.DB) Dialect {
	switch db.Dialector.Name() {
	case "mysql":
		return DialectMySQL
	case "postgres":
		return DialectPostgres
	default:
		return DialectSQLite
	}
}

// hasRowLock 返回当前方言是否支持 SELECT ... FOR UPDATE 行锁。
func (s *Store) hasRowLock() bool {
	return s.dialect == DialectMySQL || s.dialect == DialectPostgres
}

// usageTurnKeyExprForDialect 返回指定方言下的轮次分组键 SQL 表达式：新行取 turn_key，
// 历史空 turn_key 行回退为 r:<id>，拼接语法 MySQL 用 CONCAT，其余用 ||。
func usageTurnKeyExprForDialect(d Dialect, alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	if d == DialectMySQL {
		return "CASE WHEN " + prefix + "turn_key <> '' THEN " + prefix + "turn_key ELSE CONCAT('r:', " + prefix + "id) END"
	}
	return "CASE WHEN " + prefix + "turn_key <> '' THEN " + prefix + "turn_key ELSE 'r:' || " + prefix + "id END"
}

// groupAdvisoryLockKey 返回模型组在 PostgreSQL 咨询锁中的键：以 provider、0 分隔符、model_id
// 的 FNV-1a 64 位哈希，保证同组稳定且不同组/供应商尽量不冲突。
func groupAdvisoryLockKey(provider, modelID string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(provider))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(modelID))
	return int64(h.Sum64())
}

// quoteIdentifierForDialect 按方言给 SQL 标识符加引号：PostgreSQL 族群用双引号，
// SQLite 与 MySQL 用反引号（反引号在 PostgreSQL / 金仓 / openGauss 上是语法错误）。
func quoteIdentifierForDialect(d Dialect, ident string) string {
	if d == DialectPostgres {
		return `"` + ident + `"`
	}
	return "`" + ident + "`"
}
