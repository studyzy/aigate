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

import "gorm.io/gorm"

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
