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

// 白盒单测：PostgreSQL 协议族全新安装 DDL（sql/init-postgres.sql）与 GORM 模型的 schema 一致性。
//
// 生产（MySQL / PG 族）不跑 AutoMigrate，全新安装建表完全由 SQL 脚本负责；这里把
// 模型与 PG 族 DDL 的逐表逐列漂移、以及唯一约束的同名同列要求挡在单测阶段。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const initPostgresSQLPath = "../../sql/init-postgres.sql"

var (
	// 表体以行首的 `);` 结束：表体注释里可能出现 `);` 子串，不能作为语句结束标志。
	pgCreateTableRe = regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS "?(\w+)"? \((.*?)\n\);`)
	pgUniqueRe      = regexp.MustCompile(`CONSTRAINT "(\w+)" UNIQUE \(([^)]+)\)`)
	pgQuotedRe      = regexp.MustCompile(`"(\w+)"`)
)

// initPostgresSQLSchema 解析 sql/init-postgres.sql 每张表的列与 CONSTRAINT ... UNIQUE。
// 只把以双引号开头的行当作列定义，因此 DDL 里的列名必须双引号包裹。
func initPostgresSQLSchema(t *testing.T) (map[string]map[string]bool, map[string]map[string]map[string]bool) {
	t.Helper()
	path, err := filepath.Abs(initPostgresSQLPath)
	if err != nil {
		t.Fatalf("resolve %s: %v", initPostgresSQLPath, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	content := string(raw)
	tables := map[string]map[string]bool{}
	uniques := map[string]map[string]map[string]bool{}
	for _, m := range pgCreateTableRe.FindAllStringSubmatch(content, -1) {
		table, body := m[1], m[2]
		tables[table] = map[string]bool{}
		uniques[table] = map[string]map[string]bool{}
		for _, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "--") {
				continue
			}
			if u := pgUniqueRe.FindStringSubmatch(trimmed); u != nil {
				cols := map[string]bool{}
				for _, c := range pgQuotedRe.FindAllStringSubmatch(u[2], -1) {
					cols[c[1]] = true
				}
				uniques[table][u[1]] = cols
				continue
			}
			if !strings.HasPrefix(trimmed, `"`) {
				continue
			}
			i := strings.Index(trimmed[1:], `"`)
			if i < 0 {
				t.Fatalf("malformed column line in %s: %q", table, trimmed)
			}
			tables[table][trimmed[1:1+i]] = true
		}
	}
	if len(tables) == 0 {
		t.Fatalf("no CREATE TABLE statement parsed from %s", path)
	}
	return tables, uniques
}

func TestInitPostgresSQLMatchesModels(t *testing.T) {
	store, err := Open(DBTypeSQLite, "file:"+filepath.Join(t.TempDir(), "schema.db")+"?_pragma=foreign_keys(0)")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	fromModels := modelTables(t, store)
	fromSQL, _ := initPostgresSQLSchema(t)
	for table, wantCols := range fromModels {
		gotCols, ok := fromSQL[table]
		if !ok {
			t.Errorf("sql/init-postgres.sql 缺少表 %q（GORM 模型已定义）", table)
			continue
		}
		for col := range wantCols {
			if !gotCols[col] {
				t.Errorf("表 %q 的列 %q 存在于 GORM 模型但 sql/init-postgres.sql 未定义", table, col)
			}
		}
		for col := range gotCols {
			if !wantCols[col] {
				t.Errorf("表 %q 的列 %q 存在于 sql/init-postgres.sql 但 GORM 模型未定义", table, col)
			}
		}
	}
	for table := range fromSQL {
		if _, ok := fromModels[table]; !ok {
			t.Errorf("sql/init-postgres.sql 多出表 %q（GORM 模型未定义）", table)
		}
	}
}

func TestInitPostgresSQLUniqueConstraints(t *testing.T) {
	_, fromSQL := initPostgresSQLSchema(t)
	for table, keys := range newTableUniqueKeys {
		gotKeys, ok := fromSQL[table]
		if !ok {
			t.Errorf("sql/init-postgres.sql 缺少表 %q", table)
			continue
		}
		for key, wantCols := range keys {
			gotCols, ok := gotKeys[key]
			if !ok {
				t.Errorf("表 %q 缺少唯一约束 %q", table, key)
				continue
			}
			for col := range wantCols {
				if !gotCols[col] {
					t.Errorf("表 %q 唯一约束 %q 缺少列 %q", table, key, col)
				}
			}
			for col := range gotCols {
				if !wantCols[col] {
					t.Errorf("表 %q 唯一约束 %q 多出列 %q", table, key, col)
				}
			}
		}
	}
}
