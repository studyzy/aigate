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

// 白盒单测：管理助手 6 张表的 GORM 模型、sql/init.sql 与增量迁移脚本一致性。
//
// MySQL 生产全新安装只导入 sql/init.sql，升级老库执行 sql/20261228-admin-assistant.sql；
// SQLite 本地开发走 AutoMigrate。三处任一处漂移都会在运行期暴露出缺表/缺列/缺索引，
// 因此在这里按表、列、普通索引、唯一键与关键列类型逐项钉住。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const assistantMigrationSQLPath = "../../sql/20261228-admin-assistant.sql"

// assistantTableNames 是管理助手 6 张表（顺序与 sql/init.sql 的建表顺序一致）。
var assistantTableNames = []string{
	"assistant_config",
	"assistant_sessions",
	"assistant_runs",
	"assistant_session_events",
	"assistant_run_events",
	"assistant_approvals",
}

// assistantCreateTableRe 解析 CREATE TABLE（可选 IF NOT EXISTS）的列与约束体。
var assistantCreateTableRe = regexp.MustCompile("(?s)CREATE TABLE (?:IF NOT EXISTS )?`(\\w+)` \\((.*?)\\n\\) ENGINE")

// assistantMediumTextColumns 是设计 §6.2 要求的大字段列：JSON 快照/事件与密文列必须能容纳
// 远超 TEXT（64 KiB）的内容，统一用 MEDIUMTEXT/LONGTEXT。
var assistantMediumTextColumns = []struct {
	table, column, wantType string
}{
	{"assistant_config", "internal_key_enc", "MEDIUMTEXT"},
	{"assistant_sessions", "state", "MEDIUMTEXT"},
	{"assistant_session_events", "event", "MEDIUMTEXT"},
	{"assistant_run_events", "payload", "MEDIUMTEXT"},
	{"assistant_approvals", "arguments_enc", "LONGTEXT"},
}

// assistantKeyIndexes 是设计 §6.2 要求的普通索引（表 → 索引名 → 列集合）。
var assistantKeyIndexes = []struct {
	table, name string
	cols        map[string]bool
}{
	{"assistant_sessions", "idx_assistant_sessions_admin_user_deleted_at", map[string]bool{"admin_user_id": true, "deleted_at": true}},
	{"assistant_runs", "idx_assistant_runs_session_started_at", map[string]bool{"session_id": true, "started_at": true}},
	{"assistant_runs", "idx_assistant_runs_status_lease_until", map[string]bool{"status": true, "lease_until": true}},
	{"assistant_session_events", "idx_assistant_session_events_session_id", map[string]bool{"session_id": true}},
	{"assistant_approvals", "idx_assistant_approvals_admin_status_expires", map[string]bool{"admin_user_id": true, "status": true, "expires_at": true}},
	{"assistant_approvals", "idx_assistant_approvals_session_status", map[string]bool{"session_id": true, "status": true}},
	{"assistant_approvals", "idx_assistant_approvals_expires_at", map[string]bool{"expires_at": true}},
	{"assistant_approvals", "idx_assistant_approvals_run_id", map[string]bool{"run_id": true}},
}

// assistantUniqueKeys 是设计 §6.2 要求的唯一键（表 → 唯一键名 → 列集合）。
// assistant_session_events 的 (session_id, id) 由主键 + session_id 索引满足，不另设唯一键。
var assistantUniqueKeys = map[string]map[string]map[string]bool{
	"assistant_run_events": {
		"uk_assistant_run_events_run_id_seq": {"run_id": true, "seq": true},
	},
}

// TestAssistantTablesInAutoMigrate 断言 6 个助手模型都登记进 autoMigrateModels，
// 其唯一键也登记进 schema parity 的 newTableUniqueKeys（否则 SQLite 侧唯一键不受校验）。
func TestAssistantTablesInAutoMigrate(t *testing.T) {
	t.Parallel()

	present := map[string]bool{}
	for _, m := range autoMigrateModels {
		if named, ok := m.(interface{ TableName() string }); ok {
			present[named.TableName()] = true
		}
	}
	for _, table := range assistantTableNames {
		if !present[table] {
			t.Errorf("autoMigrateModels 缺少助手表 %q", table)
		}
	}

	for table, wantKeys := range assistantUniqueKeys {
		registered := newTableUniqueKeys[table]
		if registered == nil {
			t.Errorf("newTableUniqueKeys 未登记助手表 %q 的唯一键", table)
			continue
		}
		for keyName, wantCols := range wantKeys {
			if got := registered[keyName]; !sameCols(got, wantCols) {
				t.Errorf("newTableUniqueKeys[%q][%q] 列集合不符：got %v, want %v", table, keyName, got, wantCols)
			}
		}
	}
}

// TestAssistantSchemaSQL 断言 sql/init.sql 含 6 张助手表、关键列、普通索引与唯一键，
// 且关键大字段列使用 MEDIUMTEXT/LONGTEXT；同时校验 AutoMigrate 建出的 SQLite 索引与之一致。
func TestAssistantSchemaSQL(t *testing.T) {
	t.Parallel()

	tables := initSQLTables(t)
	for _, table := range assistantTableNames {
		if _, ok := tables[table]; !ok {
			t.Errorf("sql/init.sql 缺少助手表 %q", table)
		}
	}

	wantColumns := map[string][]string{
		"assistant_config": {
			"id", "enabled", "service_model_id", "reviewer_service_model_id", "risk_threshold",
			"approval_timeout_seconds", "internal_key_id", "internal_key_enc", "updated_by",
			"version", "created_at", "updated_at",
		},
		"assistant_sessions": {
			"id", "admin_user_id", "title", "mode", "state", "active_run_id",
			"created_at", "updated_at", "deleted_at",
		},
		"assistant_runs": {
			"id", "session_id", "admin_user_id", "mode_snapshot", "request_id", "status",
			"instance_id", "lease_until", "cancel_requested", "error_code", "error_message",
			"started_at", "ended_at",
		},
		"assistant_session_events": {
			"id", "session_id", "event", "created_at",
		},
		"assistant_run_events": {
			"id", "run_id", "seq", "payload", "created_at",
		},
		"assistant_approvals": {
			"id", "session_id", "run_id", "admin_user_id", "tool_call_id", "tool_name",
			"operation", "args_sha256", "arguments_enc", "mode_snapshot", "status",
			"risk_score", "risk_level", "reason", "decided_by", "http_status",
			"created_at", "decided_at", "executed_at", "expires_at",
		},
	}
	for table, cols := range wantColumns {
		for _, col := range cols {
			if !tables[table][col] {
				t.Errorf("sql/init.sql 表 %q 缺少关键列 %q", table, col)
			}
		}
	}

	// assistant_config 是单行配置表，不参与软删除。
	if tables["assistant_config"] != nil && tables["assistant_config"]["deleted_at"] {
		t.Error("sql/init.sql 表 assistant_config 不应包含 deleted_at（单行配置无软删除）")
	}

	raw := assistantReadFile(t, initSQLPath)
	assertAssistantMediumText(t, raw, "sql/init.sql")

	for _, idx := range assistantKeyIndexes {
		if got := initSQLIndexKeys(t, idx.table)[idx.name]; !sameCols(got, idx.cols) {
			t.Errorf("sql/init.sql 表 %q 的普通索引 %q 列集合不符：got %v, want %v", idx.table, idx.name, got, idx.cols)
		}
	}

	sqlUnique := initSQLUniqueKeys(t)
	for table, wantKeys := range assistantUniqueKeys {
		for keyName, wantCols := range wantKeys {
			if got := sqlUnique[table][keyName]; !sameCols(got, wantCols) {
				t.Errorf("sql/init.sql 表 %q 的唯一键 %q 列集合不符：got %v, want %v", table, keyName, got, wantCols)
			}
		}
	}

	store, err := Open(DBTypeSQLite, fastSQLiteDSN("file:"+filepath.Join(t.TempDir(), "schema.db")+"?_pragma=foreign_keys(0)"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	for _, idx := range assistantKeyIndexes {
		if got := sqliteIndexKeys(t, store, idx.table)[idx.name]; !sameCols(got, idx.cols) {
			t.Errorf("GORM 模型（SQLite）表 %q 的普通索引 %q 列集合不符：got %v, want %v", idx.table, idx.name, got, idx.cols)
		}
	}
	sqliteUnique := sqliteUniqueKeys(t, store)
	for table, wantKeys := range assistantUniqueKeys {
		for keyName, wantCols := range wantKeys {
			if got := sqliteUnique[table][keyName]; !sameCols(got, wantCols) {
				t.Errorf("GORM 模型（SQLite）表 %q 的唯一键 %q 列集合不符：got %v, want %v", table, keyName, got, wantCols)
			}
		}
	}
}

// TestAssistantMySQLMigrationMatchesSchema 断言增量迁移脚本 sql/20261228-admin-assistant.sql
// 的 6 张表在列集合上与 GORM 模型一致、在索引/唯一键上与 sql/init.sql 一致，且头部声明非幂等。
// 仅做文本解析比对，不执行 SQL。
func TestAssistantMySQLMigrationMatchesSchema(t *testing.T) {
	t.Parallel()

	raw := assistantReadFile(t, assistantMigrationSQLPath)
	if !strings.Contains(raw, "非幂等") {
		t.Error("sql/20261228-admin-assistant.sql 头部必须声明幂等性（非幂等）")
	}

	migCols, migIdx, migUnique := assistantParseCreateTables(raw)

	store, err := Open(DBTypeSQLite, fastSQLiteDSN("file:"+filepath.Join(t.TempDir(), "schema.db")+"?_pragma=foreign_keys(0)"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	fromModels := modelTables(t, store)
	fromInit := initSQLTables(t)
	initIdx := map[string]map[string]map[string]bool{}
	for _, table := range assistantTableNames {
		initIdx[table] = initSQLIndexKeys(t, table)
	}
	initUnique := initSQLUniqueKeys(t)

	if len(migCols) != len(assistantTableNames) {
		t.Errorf("迁移脚本应只创建 %d 张助手表，实际解析到 %d 张", len(assistantTableNames), len(migCols))
	}
	for _, table := range assistantTableNames {
		gotCols, ok := migCols[table]
		if !ok {
			t.Errorf("sql/20261228-admin-assistant.sql 缺少表 %q", table)
			continue
		}
		if !sameCols(gotCols, fromModels[table]) {
			t.Errorf("迁移脚本表 %q 的列集合与 GORM 模型不一致：migration=%v, model=%v", table, gotCols, fromModels[table])
		}
		if !sameCols(gotCols, fromInit[table]) {
			t.Errorf("迁移脚本表 %q 的列集合与 sql/init.sql 不一致：migration=%v, init=%v", table, gotCols, fromInit[table])
		}
		if !assistantSameIndexSet(migIdx[table], initIdx[table]) {
			t.Errorf("迁移脚本表 %q 的普通索引与 sql/init.sql 不一致：migration=%v, init=%v", table, migIdx[table], initIdx[table])
		}
		if !assistantSameIndexSet(migUnique[table], initUnique[table]) {
			t.Errorf("迁移脚本表 %q 的唯一键与 sql/init.sql 不一致：migration=%v, init=%v", table, migUnique[table], initUnique[table])
		}
	}

	assertAssistantMediumText(t, raw, "sql/20261228-admin-assistant.sql")
}

// assistantReadFile 读取测试用的相对路径文件。
func assistantReadFile(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		t.Fatalf("read %s: %v", abs, err)
	}
	return string(raw)
}

// assistantParseCreateTables 解析 SQL 文本中每张表的列、普通索引与唯一键名。
func assistantParseCreateTables(raw string) (
	cols map[string]map[string]bool,
	indexes map[string]map[string]map[string]bool,
	uniques map[string]map[string]map[string]bool,
) {
	cols = map[string]map[string]bool{}
	indexes = map[string]map[string]map[string]bool{}
	uniques = map[string]map[string]map[string]bool{}
	for _, m := range assistantCreateTableRe.FindAllStringSubmatch(raw, -1) {
		table, body := m[1], m[2]
		cols[table] = map[string]bool{}
		for _, line := range strings.Split(body, "\n") {
			if c := columnLineRe.FindStringSubmatch(line); c != nil {
				cols[table][c[1]] = true
			}
			if u := uniqueKeyRe.FindStringSubmatch(line); u != nil {
				if uniques[table] == nil {
					uniques[table] = map[string]map[string]bool{}
				}
				uniques[table][u[1]] = assistantParseColumns(u[2])
			}
			if k := indexKeyRe.FindStringSubmatch(line); k != nil {
				if indexes[table] == nil {
					indexes[table] = map[string]map[string]bool{}
				}
				indexes[table][k[1]] = assistantParseColumns(k[2])
			}
		}
	}
	return cols, indexes, uniques
}

// assistantParseColumns 把 “`a`, `b`” 形式的列清单解析成集合。
func assistantParseColumns(raw string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		out[strings.Trim(strings.TrimSpace(part), "`")] = true
	}
	return out
}

// assistantSameIndexSet 断言两个「索引名 → 列集合」映射同名同列。
func assistantSameIndexSet(a, b map[string]map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for name, cols := range a {
		if !sameCols(cols, b[name]) {
			return false
		}
	}
	return true
}

// assertAssistantMediumText 断言指定 SQL 文本中关键大字段列声明为期望的大文本类型。
func assertAssistantMediumText(t *testing.T, raw, source string) {
	t.Helper()
	for _, c := range assistantMediumTextColumns {
		found := false
		for _, m := range assistantCreateTableRe.FindAllStringSubmatch(raw, -1) {
			if m[1] != c.table {
				continue
			}
			found = true
			lineRe := regexp.MustCompile("`" + c.column + "`\\s+" + c.wantType + "\\b")
			if !lineRe.MatchString(m[2]) {
				t.Errorf("%s 表 %q 的列 %q 应声明为 %s（JSON/密文列不能是普通 TEXT）", source, c.table, c.column, c.wantType)
			}
			break
		}
		if !found {
			t.Errorf("%s 缺少表 %q", source, c.table)
		}
	}
}
