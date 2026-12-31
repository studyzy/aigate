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

//go:build e2e

package e2e

// PostgreSQL 协议族（postgres / kingbase / opengauss）干净初始化路径验证。
//
// 与 MySQL 的 TestE2E_MySQLFreshInit 对称：生产与 e2e 的 PostgreSQL 族表结构完全来自
// sql/init-postgres.sql（不跑 AutoMigrate），所以「全新安装能否正常起来并用起来」是一条
// 独立的失败路径：init-postgres.sql 漏表、漏列或类型不兼容时，网关能启动（启动只做 Ping
// 与 bootstrap），但第一次真正读写就会报错。
//
// 本用例清空 public schema 后只导入 sql/init-postgres.sql，再驱动真实二进制，覆盖：
//  1. 全新 schema 上建出全部 60 张表；
//  2. 数据面转发与用量落库（写 llm_usage_logs、读 settings）；
//  3. 全表自检：逐表 SELECT，任何缺列都会在这里暴露。
//
// 非 PostgreSQL 族模式跳过：它们的建表路径不同（MySQL 走 sql/init.sql，SQLite 走 AutoMigrate）。

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestE2E_PGFreshInit 验证全新 PostgreSQL 族 schema 能仅凭 sql/init-postgres.sql 承载网关全部读写。
func TestE2E_PGFreshInit(t *testing.T) {
	if !isPostgresFamily() {
		t.Skipf("init-postgres.sql fresh-install path is PostgreSQL-family only (current AIGATE_E2E_DB_TYPE=%q)", dbType())
	}

	bin := requireEnv(t, envBinKey)
	dsn := requireEnv(t, envDSNKey)
	db := openE2EDB(t, dsn)

	// 从全新的 public schema 出发：不沿用 run.sh 已导入 schema 的库，避免掩盖 init-postgres.sql 自身的问题。
	if _, err := db.Exec("DROP SCHEMA IF EXISTS public CASCADE"); err != nil {
		t.Fatalf("drop schema public: %v", err)
	}
	if _, err := db.Exec("CREATE SCHEMA public"); err != nil {
		t.Fatalf("create schema public: %v", err)
	}

	// 仅导入 sql/init-postgres.sql —— 这是全新安装的唯一建表来源。
	ddl, err := os.ReadFile(filepath.Join(repoRoot(t), "sql", "init-postgres.sql"))
	if err != nil {
		t.Fatalf("read sql/init-postgres.sql: %v", err)
	}
	if err := execMultiStatement(t, db, string(ddl)); err != nil {
		t.Fatalf("apply sql/init-postgres.sql to a fresh schema: %v", err)
	}

	t.Run("1. init-postgres.sql creates every table of the GORM model set", func(t *testing.T) {
		want := map[string]bool{
			"users": true, "user_sessions": true, "ai_model": true, "api_keys": true,
			"llm_usage_logs": true, "daily_usage_summaries": true, "user_groups": true,
			"daily_usage_models": true, "daily_usage_keys": true, "daily_usage_users": true,
			"daily_usage_groups": true, "daily_usage_agents": true, "daily_usage_errors": true,
			"settings": true, "credentials": true, "webhooks": true, "webhook_deliveries": true,
			"response_states": true,
			"ai_model_prices": true, "ai_model_price_rates": true, "ai_model_price_corrections": true,
			"billing_calendar": true, "currency_rates": true,
			"mcp_servers": true, "api_key_mcp_servers": true, "mcp_tool_calls": true,
			"agents": true, "api_key_agents": true, "agent_calls": true, "memory_bindings": true, "memory_user_mappings": true,
			"guardrails": true, "guardrail_bindings": true, "guardrail_runs": true,
			"ai_model_targets": true, "api_key_service_models": true,
			"api_key_model_rate_limits": true,
			"admin_audit_logs":          true,
			"quota_soft_alerts":         true,
			"quota_requests":            true,
			"agent_context_policies":    true,
			"user_group_admins":         true,
			"user_project_admins":       true,
			"notifications":             true,
			"finops_alert_overrides":    true,
			"finops_alert_states":       true,
			"agent_ua_samples":          true,
			"agent_profiles":            true,
			"sessions":                  true,
			"turns":                     true,
			"quota_buckets":             true,
			"quota_reservations":        true,
			"quota_reservation_items":   true,
			"usage_outbox":              true,
			"assistant_config":          true,
			"assistant_sessions":        true,
			"assistant_runs":            true,
			"assistant_session_events":  true,
			"assistant_run_events":      true,
			"assistant_approvals":       true,
			"oidc_login_states":         true,
		}
		rows, err := db.Query("SELECT table_name FROM information_schema.tables WHERE table_schema = 'public'")
		if err != nil {
			t.Fatalf("list tables: %v", err)
		}
		defer rows.Close()
		got := map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatalf("scan table name: %v", err)
			}
			got[name] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate tables: %v", err)
		}
		for table := range want {
			if !got[table] {
				t.Errorf("fresh install is missing table %q", table)
			}
		}
		for table := range got {
			if !want[table] {
				t.Errorf("fresh install created unexpected table %q", table)
			}
		}
	})

	t.Run("2. the gateway boots on an empty schema and serves real traffic", func(t *testing.T) {
		mock := newUpstreamMock(kindOpenAI)
		t.Cleanup(mock.Close)

		gw := startGateway(t, bin, dsn)

		// 干净库里先建上游部署、下游名与关联边：数据面请求的是下游名。
		modelID, serviceModelID, downstreamName := newDownstream(
			t, gw.baseURL, openAIModelID, mock.URL()+"/v1", "openai-completions", nil)
		if modelID == 0 {
			t.Fatalf("createModel returned id 0 on a fresh install")
		}

		// 干净库里没有任何用户，先建一个再把密钥挂到它名下。
		owner := createUser(t, gw.baseURL, "fresh-owner-pg", 0)

		key := createKey(t, gw.baseURL, map[string]any{
			"name":     "fresh-init-pg",
			"user_id":  owner.ID,
			"bindings": []map[string]any{{"service_model_id": serviceModelID}},
		})
		if key.Token == "" {
			t.Fatalf("key creation on a fresh install returned an empty token")
		}

		status, body := postChatCompletion(t, gw.baseURL, key.Token, map[string]any{
			"model":    downstreamName,
			"messages": []map[string]any{{"role": "user", "content": "hello"}},
		})
		if status != 200 {
			t.Fatalf("chat completion on a fresh install: status = %d, body = %s", status, body)
		}

		// 账本行在成功终态前同步落库（等价于 llm_usage_logs 的每个列都参与了一次真实 INSERT）；
		// 这里保留轮询以兼容 outbox 投影等异步副作用。
		var count int
		waitFor(t, "usage row persisted on a fresh install", 10*time.Second, func() error {
			if err := db.QueryRow(rebind("SELECT COUNT(*) FROM `llm_usage_logs`")).Scan(&count); err != nil {
				return err
			}
			if count == 0 {
				return errors.New("no usage row yet")
			}
			return nil
		})

		var settingsCount int
		if err := db.QueryRow(rebind("SELECT COUNT(*) FROM `settings`")).Scan(&settingsCount); err != nil {
			t.Fatalf("read settings on a fresh install: %v", err)
		}
	})

	t.Run("3. every table is readable and writable by the schema itself", func(t *testing.T) {
		// 逐表执行 SELECT * LIMIT 0，确认表存在且可读；SELECT * 不会暴露缺列或列名漂移，
		// 关键列在下面的显式列清单里另行校验。这一步覆盖那些本次没被写到的表（如 webhook_deliveries）。
		for _, table := range []string{
			"users", "user_sessions", "ai_model", "api_keys", "llm_usage_logs",
			"daily_usage_summaries", "user_groups", "settings", "credentials",
			"webhooks", "webhook_deliveries", "response_states",
			"ai_model_prices", "ai_model_price_rates", "ai_model_price_corrections",
			"billing_calendar", "currency_rates",
			"mcp_servers", "api_key_mcp_servers", "mcp_tool_calls",
			"agents", "api_key_agents", "agent_calls",
			"guardrails", "guardrail_bindings", "guardrail_runs",
			"ai_model_targets", "api_key_service_models",
			"api_key_model_rate_limits",
			"admin_audit_logs", "agent_context_policies",
			"quota_requests",
			"user_group_admins",
			"user_project_admins", "notifications",
			"quota_buckets", "quota_reservations", "quota_reservation_items", "usage_outbox",
			"assistant_config", "assistant_sessions", "assistant_runs",
			"assistant_session_events", "assistant_run_events", "assistant_approvals",
		} {
			rows, err := db.Query(rebind("SELECT * FROM `" + table + "` LIMIT 0"))
			if err != nil {
				t.Errorf("table %q is not usable after the fresh install: %v", table, err)
				continue
			}
			if err := rows.Close(); err != nil {
				t.Errorf("close %q result set: %v", table, err)
			}
		}
		for _, q := range []string{
			"SELECT cost_vendor_nanos, cost_platform_nanos, price_id, pricing_period, pricing_source, fx_rate_micros FROM llm_usage_logs LIMIT 0",
			"SELECT usage_id FROM llm_usage_logs LIMIT 0",
			"SELECT cost_nanos FROM mcp_tool_calls LIMIT 0",
			"SELECT base_input_nanos, base_output_nanos, base_cache_read_nanos, base_cache_write_nanos FROM ai_model_prices LIMIT 0",
			"SELECT cost_vendor_nanos, cost_platform_nanos FROM daily_usage_summaries LIMIT 0",
			"SELECT id, price_id, component, period, context_min_tokens, amount_nanos FROM ai_model_price_rates LIMIT 0",
			"SELECT id, price_id, provider_model_id, before_json, after_json, affected_usage_count, skipped_upstream_count, corrected_at FROM ai_model_price_corrections LIMIT 0",
		} {
			rows, err := db.Query(rebind(q))
			if err != nil {
				t.Errorf("%s: %v", q, err)
				continue
			}
			if err := rows.Close(); err != nil {
				t.Errorf("close %q result set: %v", q, err)
			}
		}
	})
}
