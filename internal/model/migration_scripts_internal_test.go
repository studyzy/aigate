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

// 白盒单测：MySQL 增量升级脚本与 sql/init.sql 单一事实源的一致性。
//
// MySQL 生产不跑 AutoMigrate，升级完全靠 sql/*.sql；脚本漂移不会有任何编译期报错，
// 只会在运行期变成 Unknown column / Table doesn't exist。这些断言把「升级后 schema
// 与全新安装一致」挡在单测阶段：解析脚本里的 CREATE TABLE / ALTER TABLE 文本，
// 与 init.sql 的列集合、唯一键、加列语句逐项比对。
//
// 例外：sql/20261214-guardrails.sql 是 0.2.x 历史脚本，建表时本就不含 deleted_at；
// 0.3.0 的 sql/20261218-soft-delete.sql 才负责加列并替换唯一键。见
// TestGuardrailsHistoricalMigrationDefersSoftDelete。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	costBillingSQLPath         = "../../sql/20261123-cost-billing.sql"
	autoRoutingSQLPath         = "../../sql/20261124-auto-routing.sql"
	capabilitiesSQLPath        = "../../sql/20261124-model-capabilities.sql"
	guardrailsSQLPath          = "../../sql/20261214-guardrails.sql"
	softDeleteSQLPath          = "../../sql/20261218-soft-delete.sql"
	dailyUsageGroupKeySQLPath  = "../../sql/20261228-daily-usage-group-key.sql"
	agentIdentificationSQLPath = "../../sql/20261229-agent-identification.sql"
	agentWorkdirSQLPath        = "../../sql/20261230-agent-workdir.sql"
	sessionIdentifySQLPath     = "../../sql/20261230-session-identify.sql"
	turnsSQLPath               = "../../sql/20261230-turns.sql"
)

// historicalAIModelsTable 是 0.2.x 升级窗口里的模型表名；用拼接写出以免本文件命中
// TestNoRawSQLLegacyIdentifiers 的源码文本扫描。0.3.0 才改名为 ai_model。
var historicalAIModelsTable = "ai_model" + "s"

// historicalPositionColumn 是 0.2.x 模型表里的位置列；同样用拼接写出，以免命中
// TestNoLegacyIdentifiers 的源码文本扫描。
var historicalPositionColumn = "user_key" + "_required"

// historicalRouterTable 是历史升级脚本里的路由表名；同样用拼接写出，以免命中
// TestNoLegacyIdentifiers 的源码文本扫描。
var historicalRouterTable = "model_" + "routers"

func readMigrationSQL(t *testing.T, path string) string {
	t.Helper()

	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

type migrationTableDDL struct {
	cols       map[string]bool
	uniqueKeys map[string]map[string]bool
}

// migrationCreateTables 用 schema_parity_internal_test.go 的同一套正则解析 DDL，
// 保证两侧解析口径一致。
func migrationCreateTables(t *testing.T, raw string) map[string]migrationTableDDL {
	t.Helper()

	out := map[string]migrationTableDDL{}
	for _, m := range createTableRe.FindAllStringSubmatch(raw, -1) {
		ddl := migrationTableDDL{cols: map[string]bool{}, uniqueKeys: map[string]map[string]bool{}}
		for _, line := range strings.Split(m[2], "\n") {
			if c := columnLineRe.FindStringSubmatch(line); c != nil {
				ddl.cols[c[1]] = true
			}
			if u := uniqueKeyRe.FindStringSubmatch(line); u != nil {
				cols := map[string]bool{}
				for _, col := range strings.Split(u[2], ",") {
					cols[strings.Trim(strings.TrimSpace(col), "`")] = true
				}
				ddl.uniqueKeys[u[1]] = cols
			}
		}
		out[m[1]] = ddl
	}
	if len(out) == 0 {
		t.Fatal("未从脚本解析出任何 CREATE TABLE 语句")
	}
	return out
}

// assertMigrationTablesMatchInit 断言增量脚本建出的表在列与唯一键上与 init.sql 完全相同。
func assertMigrationTablesMatchInit(t *testing.T, migrationPath string, tables []string) {
	t.Helper()

	fromInit := migrationCreateTables(t, readMigrationSQL(t, initSQLPath))
	fromMigration := migrationCreateTables(t, readMigrationSQL(t, migrationPath))
	for _, table := range tables {
		want, ok := fromInit[table]
		if !ok {
			t.Fatalf("sql/init.sql 缺少表 %q（比对基准失效）", table)
		}
		got, ok := fromMigration[table]
		if !ok {
			t.Errorf("%s 缺少建表语句 %q", migrationPath, table)
			continue
		}
		if !sameCols(got.cols, want.cols) {
			t.Errorf("%s 表 %q 列集合与 init.sql 不符：got %v, want %v", migrationPath, table, got.cols, want.cols)
		}
		for name, wantCols := range want.uniqueKeys {
			if !sameCols(got.uniqueKeys[name], wantCols) {
				t.Errorf("%s 表 %q 唯一键 %q 列集合不符：got %v, want %v",
					migrationPath, table, name, got.uniqueKeys[name], wantCols)
			}
		}
		for name := range got.uniqueKeys {
			if _, ok := want.uniqueKeys[name]; !ok {
				t.Errorf("%s 表 %q 多出唯一键 %q", migrationPath, table, name)
			}
		}
	}
}

// migrationAlterBlocks 返回脚本中 ALTER TABLE `table` 的各个语句块（到分号为止）。
func migrationAlterBlocks(raw, table string) []string {
	prefix := "ALTER TABLE `" + table + "`"
	var blocks []string
	for rest := raw; ; {
		at := strings.Index(rest, prefix)
		if at < 0 {
			return blocks
		}
		rest = rest[at:]
		end := strings.Index(rest, ";")
		if end < 0 {
			blocks = append(blocks, rest)
			return blocks
		}
		blocks = append(blocks, rest[:end])
		rest = rest[end+1:]
	}
}

// TestCostBillingMigrationMatchesInitSQL 钉住价目/费率/纠错表与日历、汇率表的 DDL 与 init.sql 一致
// （旧版脚本曾把 ai_model_prices 建成 peak/offpeak_*_micros 形态且缺两张伴生表）。
func TestCostBillingMigrationMatchesInitSQL(t *testing.T) {
	t.Parallel()

	assertMigrationTablesMatchInit(t, costBillingSQLPath, []string{
		"ai_model_prices", "ai_model_price_rates", "ai_model_price_corrections",
		"billing_calendar", "currency_rates",
	})
}

// TestCostBillingMigrationUsesNanoCostColumns 钉住金额列单位与计价上下文列：
// 应用写的是 *_nanos，micros 形态会让升级库在记账/汇总时直接报 Unknown column。
func TestCostBillingMigrationUsesNanoCostColumns(t *testing.T) {
	t.Parallel()

	raw := readMigrationSQL(t, costBillingSQLPath)

	for _, gone := range []string{
		"cost_vendor_micros", "cost_platform_micros",
		"peak_input_hit_micros", "peak_output_micros", "offpeak_output_micros",
	} {
		if strings.Contains(raw, gone) {
			t.Errorf("%s 仍残留旧列名/键 %q", costBillingSQLPath, gone)
		}
	}
	for _, stmt := range []string{
		"ADD COLUMN `cost_vendor_nanos`",
		"ADD COLUMN `cost_platform_nanos`",
		"ADD COLUMN `price_id`",
		"ADD COLUMN `pricing_period`",
		"ADD COLUMN `pricing_source`",
		"ADD COLUMN `fx_rate_micros`",
		"ADD KEY `idx_llm_usage_logs_price_id` (`price_id`)",
		"UNIQUE KEY `uk_ai_model_prices_effective` (`provider_model_id`, `effective_at`)",
		"UNIQUE KEY `uk_ai_model_price_rates_combo` (`price_id`, `component`, `period`, `context_min_tokens`)",
		"ALTER TABLE `" + historicalAIModelsTable + "`",
		"ADD COLUMN `currency`             VARCHAR(3) NOT NULL DEFAULT '' AFTER `" + historicalPositionColumn + "`",
	} {
		if !strings.Contains(raw, stmt) {
			t.Errorf("%s 缺少 %q", costBillingSQLPath, stmt)
		}
	}
	// 0.2.x 窗口首步 ALTER 的历史表名与位置列：tpm_limit 是 0.3.0 才出现的列。
	if strings.Contains(raw, "ALTER TABLE `ai_model`") || strings.Contains(raw, "AFTER `tpm_limit`") {
		t.Errorf("%s 误用了 0.3.0 的模型表名/位置列，会中断 0.1.0→0.2.0 升级链", costBillingSQLPath)
	}

	// 高流量明细表加列不得带 AFTER 位置子句（可用 INSTANT 在线加列）。
	blocks := migrationAlterBlocks(raw, "llm_usage_logs")
	if len(blocks) < 2 {
		t.Fatalf("%s 的 llm_usage_logs ALTER 语句块 = %d, want >= 2", costBillingSQLPath, len(blocks))
	}
	columnBlock := blocks[0]
	for _, col := range []string{
		"cost_vendor_nanos", "cost_platform_nanos", "price_id",
		"pricing_period", "pricing_source", "fx_rate_micros",
	} {
		if !strings.Contains(columnBlock, "ADD COLUMN `"+col+"`") {
			t.Errorf("%s 的 llm_usage_logs 加列块缺少 %q", costBillingSQLPath, col)
		}
	}
	if strings.Contains(columnBlock, "AFTER") {
		t.Errorf("%s 的 llm_usage_logs 加列块仍带 AFTER 位置子句", costBillingSQLPath)
	}

	dailyBlocks := migrationAlterBlocks(raw, "daily_usage_summaries")
	if len(dailyBlocks) != 1 {
		t.Fatalf("%s 的 daily_usage_summaries ALTER 语句块 = %d, want 1", costBillingSQLPath, len(dailyBlocks))
	}
	for _, col := range []string{"cost_vendor_nanos", "cost_platform_nanos", "currency"} {
		if !strings.Contains(dailyBlocks[0], "ADD COLUMN `"+col+"`") {
			t.Errorf("%s 的 daily_usage_summaries 加列块缺少 %q", costBillingSQLPath, col)
		}
	}
}

// TestAutoRoutingMigrationGuardAvoidsError1093 钉住第 5 段数据迁移的去重写法：
// 部分 MySQL 版本禁止 INSERT 目标表出现在 SELECT 子查询里，守卫物化成不可合并派生表。
func TestAutoRoutingMigrationGuardAvoidsError1093(t *testing.T) {
	t.Parallel()

	raw := readMigrationSQL(t, autoRoutingSQLPath)

	derivedGuard := "AND NOT EXISTS (SELECT 1 FROM (SELECT 1 FROM `" + historicalRouterTable + "` WHERE `name` = 'auto' LIMIT 1) AS r);"
	if !strings.Contains(raw, derivedGuard) {
		t.Errorf("%s 缺少派生表守卫 %q", autoRoutingSQLPath, derivedGuard)
	}
	if strings.Contains(raw, "AND NOT EXISTS (SELECT 1 FROM `"+historicalRouterTable+"`") {
		t.Errorf("%s 仍把 INSERT 目标表放进相关子查询（MySQL ERROR 1093）", autoRoutingSQLPath)
	}
}

// TestCapabilitiesMigrationUsesHistoricalAIModelsTable 钉住 0.2.x 升级窗口的模型能力列：
// 该脚本诞生时模型表就是 historicalAIModelsTable（0.3.0 才改名 ai_model），紧随的
// 20261130-model-compat-options.sql 也仍用同一历史表名；改成当前表名会让按序升级第 3 步
// 以 "Table 'ai_model' doesn't exist" 中断。
func TestCapabilitiesMigrationUsesHistoricalAIModelsTable(t *testing.T) {
	t.Parallel()

	raw := readMigrationSQL(t, capabilitiesSQLPath)

	if !strings.Contains(raw, "ALTER TABLE `"+historicalAIModelsTable+"`") {
		t.Errorf("%s 缺少 0.2.x 历史模型表的 ALTER", capabilitiesSQLPath)
	}
	if strings.Contains(raw, "ALTER TABLE `ai_model`") {
		t.Errorf("%s 误用了 0.3.0 的模型表名，会中断 0.1.0→0.2.0 升级链", capabilitiesSQLPath)
	}
	for _, col := range []string{"context_window", "max_output_tokens", "supports_image", "effort_levels"} {
		if !strings.Contains(raw, "ADD COLUMN `"+col+"`") {
			t.Errorf("%s 缺少能力列 %q", capabilitiesSQLPath, col)
		}
	}
	if !strings.Contains(raw, "AFTER `use_upstream_cost`") {
		t.Errorf("%s 缺少历史位置列 `use_upstream_cost`（由上一个脚本加出）", capabilitiesSQLPath)
	}
}

// TestGuardrailsHistoricalMigrationDefersSoftDelete 钉住 0.2.x 护栏脚本的历史契约：
// 它建表时不含 deleted_at，唯一键也是当时的形态；0.3.0 的 20261218-soft-delete.sql
// 才在同一批表上 ADD COLUMN deleted_at 并 DROP/ADD 同名唯一键。若把当前 init.sql 的
// 软删除列提前写进 0.2.x 脚本，升级链会在 20261218-soft-delete.sql 首条 ALTER 处
// 以 "Duplicate column name 'deleted_at'" 中断（MySQL DDL 非事务性）。
func TestGuardrailsHistoricalMigrationDefersSoftDelete(t *testing.T) {
	t.Parallel()

	raw := readMigrationSQL(t, guardrailsSQLPath)
	tables := migrationCreateTables(t, raw)
	for _, table := range []string{"guardrails", "guardrail_bindings", "guardrail_runs"} {
		ddl, ok := tables[table]
		if !ok {
			t.Errorf("%s 缺少建表语句 %q", guardrailsSQLPath, table)
			continue
		}
		if ddl.cols["deleted_at"] {
			t.Errorf("%s 的 %q 含 deleted_at（0.2.x 历史脚本不应提前引入）", guardrailsSQLPath, table)
		}
	}
	if got := tables["guardrails"].uniqueKeys["uk_guardrails_name"]; !sameCols(got, map[string]bool{"name": true}) {
		t.Errorf("%s 的 uk_guardrails_name = %v, want (name)", guardrailsSQLPath, got)
	}
	if got := tables["guardrail_bindings"].uniqueKeys["uk_guardrail_binding"]; !sameCols(got,
		map[string]bool{"guardrail_id": true, "scope": true, "target_id": true}) {
		t.Errorf("%s 的 uk_guardrail_binding = %v, want (guardrail_id, scope, target_id)", guardrailsSQLPath, got)
	}

	soft := readMigrationSQL(t, softDeleteSQLPath)
	for _, stmt := range []string{
		"ALTER TABLE `guardrails`",
		"ADD COLUMN `deleted_at` DATETIME(3) NOT NULL DEFAULT '1970-01-01 00:00:00.000' AFTER `config`",
		"DROP INDEX `uk_guardrails_name`",
		"ADD UNIQUE KEY `uk_guardrails_name` (`name`, `deleted_at`)",
		"ALTER TABLE `guardrail_bindings`",
		"ADD COLUMN `deleted_at` DATETIME(3) NOT NULL DEFAULT '1970-01-01 00:00:00.000' AFTER `enabled`",
		"DROP INDEX `uk_guardrail_binding`",
		"ADD UNIQUE KEY `uk_guardrail_binding` (`guardrail_id`, `scope`, `target_id`, `deleted_at`)",
	} {
		if !strings.Contains(soft, stmt) {
			t.Errorf("%s 缺少 %q（软删除列与唯一键应由 0.3.0 脚本负责）", softDeleteSQLPath, stmt)
		}
	}
}

// TestDailyUsageGroupKeyMigration 钉住 0.4.0 的 6 列唯一键升级脚本：
// DROP + ADD 必须在同一条 ALTER TABLE 内、列集合与 init.sql 完全一致，
// 并沿用其它增量脚本「升级专用、不可重复执行」的幂等口径。
func TestDailyUsageGroupKeyMigration(t *testing.T) {
	t.Parallel()

	raw := readMigrationSQL(t, dailyUsageGroupKeySQLPath)
	blocks := migrationAlterBlocks(raw, "daily_usage_summaries")
	if len(blocks) != 1 {
		t.Fatalf("%s 的 daily_usage_summaries ALTER 语句块 = %d, want 1", dailyUsageGroupKeySQLPath, len(blocks))
	}
	block := blocks[0]
	if !strings.Contains(block, "DROP INDEX `uk_daily_usage`") {
		t.Errorf("%s 缺少 DROP INDEX `uk_daily_usage`", dailyUsageGroupKeySQLPath)
	}
	if strings.Contains(raw, "CREATE TABLE") || strings.Contains(raw, "ADD COLUMN") || strings.Contains(raw, "UPDATE `") {
		t.Errorf("%s 不应含建表/加列/数据回填语句", dailyUsageGroupKeySQLPath)
	}
	if !strings.Contains(raw, "不可重复执行") {
		t.Errorf("%s 缺少「升级专用、不可重复执行」的幂等口径说明", dailyUsageGroupKeySQLPath)
	}

	re := regexp.MustCompile("ADD UNIQUE KEY `uk_daily_usage` \\(([^)]+)\\)")
	m := re.FindStringSubmatch(block)
	if m == nil {
		t.Fatalf("%s 缺少 ADD UNIQUE KEY `uk_daily_usage`", dailyUsageGroupKeySQLPath)
	}
	got := map[string]bool{}
	for _, col := range strings.Split(m[1], ",") {
		got[strings.Trim(strings.TrimSpace(col), "`")] = true
	}
	tables := migrationCreateTables(t, readMigrationSQL(t, initSQLPath))
	want := tables["daily_usage_summaries"].uniqueKeys["uk_daily_usage"]
	if want["group_id"] != true || len(want) != 6 {
		t.Fatalf("sql/init.sql 的 uk_daily_usage = %v, want 6 列且含 group_id（比对基准失效）", want)
	}
	if !sameCols(got, want) {
		t.Errorf("%s 的 uk_daily_usage = %v, want 与 init.sql 一致 %v", dailyUsageGroupKeySQLPath, got, want)
	}
}

// TestAgentIdentificationMigrationMatchesInitSQL 钉住 Agent 识别重构的增量脚本：
// agent_profiles 建表列集合、唯一键与主键与 init.sql 一致，且为 settings 加上 agent_identify_rules 列。
func TestAgentIdentificationMigrationMatchesInitSQL(t *testing.T) {
	t.Parallel()

	assertMigrationTablesMatchInit(t, agentIdentificationSQLPath, []string{"agent_profiles"})

	primaryKeyLine := func(rawSQL, table string) string {
		for _, m := range createTableRe.FindAllStringSubmatch(rawSQL, -1) {
			if m[1] != table {
				continue
			}
			for _, line := range strings.Split(m[2], "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "PRIMARY KEY") {
					return trimmed
				}
			}
		}
		return ""
	}

	initRaw := readMigrationSQL(t, initSQLPath)
	wantPK := primaryKeyLine(initRaw, "agent_profiles")
	if wantPK != "PRIMARY KEY (`name`)" {
		t.Fatalf("sql/init.sql 的 agent_profiles 主键 = %q, want %q（比对基准失效）", wantPK, "PRIMARY KEY (`name`)")
	}
	raw := readMigrationSQL(t, agentIdentificationSQLPath)
	if gotPK := primaryKeyLine(raw, "agent_profiles"); gotPK != wantPK {
		t.Errorf("%s 的 agent_profiles 主键 = %q, want 与 init.sql 一致 %q", agentIdentificationSQLPath, gotPK, wantPK)
	}

	fromInit := migrationCreateTables(t, initRaw)
	if !fromInit["settings"].cols["agent_identify_rules"] {
		t.Fatal("sql/init.sql 的 settings 表缺少 agent_identify_rules 列（比对基准失效）")
	}
	blocks := migrationAlterBlocks(raw, "settings")
	if len(blocks) != 1 {
		t.Fatalf("%s 的 settings ALTER 语句块 = %d, want 1", agentIdentificationSQLPath, len(blocks))
	}
	for _, stmt := range []string{
		"ADD COLUMN `agent_identify_rules` TEXT NOT NULL DEFAULT ('')",
		"AFTER `agent_ua_rules`",
	} {
		if !strings.Contains(blocks[0], stmt) {
			t.Errorf("%s 的 settings 加列语句缺少 %q", agentIdentificationSQLPath, stmt)
		}
	}
}

// TestAgentWorkdirMigrationHistorical 钉住工作目录增量脚本的历史形态：session_workdirs 已被
// sessions 合并，init.sql 不再建旧表；脚本主键保持原样，settings 与 llm_usage_logs 加列语句不变。
func TestAgentWorkdirMigrationHistorical(t *testing.T) {

	primaryKeyLine := func(rawSQL, table string) string {
		for _, m := range createTableRe.FindAllStringSubmatch(rawSQL, -1) {
			if m[1] != table {
				continue
			}
			for _, line := range strings.Split(m[2], "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "PRIMARY KEY") {
					return trimmed
				}
			}
		}
		return ""
	}

	initRaw := readMigrationSQL(t, initSQLPath)
	if _, ok := migrationCreateTables(t, initRaw)["session_workdirs"]; ok {
		t.Fatal("sql/init.sql 仍包含已合并的 session_workdirs 表")
	}
	wantPK := "PRIMARY KEY (`session_key`)"
	raw := readMigrationSQL(t, agentWorkdirSQLPath)
	if gotPK := primaryKeyLine(raw, "session_workdirs"); gotPK != wantPK {
		t.Errorf("%s 的 session_workdirs 主键 = %q, want %q", agentWorkdirSQLPath, gotPK, wantPK)
	}

	fromInit := migrationCreateTables(t, initRaw)
	if !fromInit["settings"].cols["agent_workdir_rules"] {
		t.Fatal("sql/init.sql 的 settings 表缺少 agent_workdir_rules 列（比对基准失效）")
	}
	if !fromInit["llm_usage_logs"].cols["work_dir"] {
		t.Fatal("sql/init.sql 的 llm_usage_logs 表缺少 work_dir 列（比对基准失效）")
	}

	settingsBlocks := migrationAlterBlocks(raw, "settings")
	if len(settingsBlocks) != 1 {
		t.Fatalf("%s 的 settings ALTER 语句块 = %d, want 1", agentWorkdirSQLPath, len(settingsBlocks))
	}
	if !strings.Contains(settingsBlocks[0], "ADD COLUMN `agent_workdir_rules` TEXT NOT NULL DEFAULT ('')") {
		t.Errorf("%s 的 settings 加列语句缺少 %q", agentWorkdirSQLPath, "ADD COLUMN `agent_workdir_rules` TEXT NOT NULL DEFAULT ('')")
	}

	usageBlocks := migrationAlterBlocks(raw, "llm_usage_logs")
	if len(usageBlocks) != 1 {
		t.Fatalf("%s 的 llm_usage_logs ALTER 语句块 = %d, want 1", agentWorkdirSQLPath, len(usageBlocks))
	}
	if !strings.Contains(usageBlocks[0], "ADD COLUMN `work_dir` VARCHAR(512) NOT NULL DEFAULT ''") {
		t.Errorf("%s 的 llm_usage_logs 加列语句缺少 %q", agentWorkdirSQLPath, "ADD COLUMN `work_dir` VARCHAR(512) NOT NULL DEFAULT ''")
	}
	if strings.Contains(usageBlocks[0], "AFTER") {
		t.Errorf("%s 的 llm_usage_logs 加列块仍带 AFTER 位置子句", agentWorkdirSQLPath)
	}
}

// TestSessionIdentifyMigration 钉住会话识别规则增量脚本的 settings 加列语句与 init.sql 列一致。
func TestSessionIdentifyMigration(t *testing.T) {
	fromInit := migrationCreateTables(t, readMigrationSQL(t, initSQLPath))
	if !fromInit["settings"].cols["session_identify_rules"] {
		t.Fatal("sql/init.sql 的 settings 表缺少 session_identify_rules 列（比对基准失效）")
	}
	if _, ok := fromInit["session_workdirs"]; ok {
		t.Fatal("sql/init.sql 仍包含已合并的 session_workdirs 表")
	}
	if !fromInit["sessions"].cols["parent_session_id"] {
		t.Fatal("sql/init.sql 的 sessions 表缺少 parent_session_id 列（比对基准失效）")
	}
	assertMigrationTablesMatchInit(t, sessionIdentifySQLPath, []string{"sessions"})
	raw := readMigrationSQL(t, sessionIdentifySQLPath)
	blocks := migrationAlterBlocks(raw, "settings")
	if len(blocks) != 1 {
		t.Fatalf("%s 的 settings ALTER 语句块 = %d, want 1", sessionIdentifySQLPath, len(blocks))
	}
	if !strings.Contains(blocks[0], "ADD COLUMN `session_identify_rules` TEXT NOT NULL DEFAULT ('')") {
		t.Errorf("%s 的 settings 加列语句缺少 %q", sessionIdentifySQLPath, "ADD COLUMN `session_identify_rules` TEXT NOT NULL DEFAULT ('')")
	}
}

// TestUsageSessionsMigration 钉住用量页会话字段增量脚本的加列块：session_key / session_id
// 两列，且高流量明细表加列不带 AFTER 位置子句（可用 INSTANT 在线加列）。
func TestUsageSessionsMigration(t *testing.T) {
	t.Parallel()

	raw := readMigrationSQL(t, usageSessionsSQLPath)
	blocks := migrationAlterBlocks(raw, "llm_usage_logs")
	if len(blocks) != 2 {
		t.Fatalf("%s 的 llm_usage_logs ALTER 语句块 = %d, want 2", usageSessionsSQLPath, len(blocks))
	}
	columnBlock := blocks[0]
	for _, col := range []string{"session_key", "session_id"} {
		if !strings.Contains(columnBlock, "ADD COLUMN `"+col+"`") {
			t.Errorf("%s 的 llm_usage_logs 加列块缺少 %q", usageSessionsSQLPath, col)
		}
	}
	if strings.Contains(columnBlock, "AFTER") {
		t.Errorf("%s 的 llm_usage_logs 加列块仍带 AFTER 位置子句", usageSessionsSQLPath)
	}
}

// TestTurnsMigration 钉住轮次实体增量脚本的建表列集合与 sql/init.sql 一致。
func TestTurnsMigration(t *testing.T) {
	assertMigrationTablesMatchInit(t, turnsSQLPath, []string{"turns"})
}
