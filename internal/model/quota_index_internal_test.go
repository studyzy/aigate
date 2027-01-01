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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// quotaSumIndexes 是配额窗口 SUM 覆盖复合索引：索引名 → 首列作用域列名。
var quotaSumIndexes = map[string]string{
	"idx_llm_usage_quota_api_key":        "api_key_id",
	"idx_llm_usage_quota_user":           "user_id",
	"idx_llm_usage_quota_group":          "group_id",
	"idx_llm_usage_quota_provider_model": "provider_model_id",
}

func openQuotaIndexTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(DBTypeSQLite, fastSQLiteDSN("file:"+filepath.Join(t.TempDir(), "quota_idx.db")+"?_pragma=foreign_keys(0)"), 0)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	return store
}

// TestLLMUsageLogQuotaIndexes_AutoMigrate 断言 AutoMigrate 建出的 4 个配额覆盖索引列序严格正确。
func TestLLMUsageLogQuotaIndexes_AutoMigrate(t *testing.T) {
	store := openQuotaIndexTestStore(t)
	db, err := store.db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}

	// 从 PRAGMA index_list 确认索引已建在 llm_usage_logs 上且非唯一索引。
	rows, err := db.Query("PRAGMA index_list(`llm_usage_logs`)")
	if err != nil {
		t.Fatalf("pragma index_list: %v", err)
	}
	found := map[string]bool{}
	for rows.Next() {
		var (
			seq, unique, partial int
			name, origin         string
		)
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			_ = rows.Close()
			t.Fatalf("scan index_list: %v", err)
		}
		if _, ok := quotaSumIndexes[name]; ok {
			if unique != 0 {
				t.Errorf("索引 %s 不应为唯一索引", name)
			}
			found[name] = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		t.Fatalf("iterate index_list: %v", err)
	}
	_ = rows.Close()

	for name, scopeCol := range quotaSumIndexes {
		if !found[name] {
			t.Errorf("PRAGMA index_list 缺少索引 %s", name)
			continue
		}
		colRows, err := db.Query("PRAGMA index_info(`" + name + "`)")
		if err != nil {
			t.Fatalf("pragma index_info(%s): %v", name, err)
		}
		var got []string
		for colRows.Next() {
			var seqno, cid int
			var col string
			if err := colRows.Scan(&seqno, &cid, &col); err != nil {
				_ = colRows.Close()
				t.Fatalf("scan index_info(%s): %v", name, err)
			}
			got = append(got, col)
		}
		_ = colRows.Close()
		want := []string{scopeCol, "count_toward_quota", "created_at", "total_tokens"}
		if !slices.Equal(got, want) {
			t.Errorf("索引 %s 列序不符：got %v, want %v", name, got, want)
		}
	}
}

// TestLLMUsageLogQuotaIndexes_ExplainPlan 断言配额 token SUM 走覆盖索引、无需回表。
func TestLLMUsageLogQuotaIndexes_ExplainPlan(t *testing.T) {
	store := openQuotaIndexTestStore(t)
	base := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	rows := make([]LLMUsageLog, 0, 500)
	for i := 0; i < 500; i++ {
		r := LLMUsageLog{
			APIKeyID:        uint(i%25 + 1),
			UserID:          uint(i%20 + 1),
			GroupID:         uint(i%10 + 1),
			ProviderModelID: uint(i%15 + 1),
			TotalTokens:     100 + i,
			CreatedAt:       base.Add(time.Duration(i) * time.Minute),
		}
		r.SetCountTowardQuota(i%10 != 0)
		rows = append(rows, r)
	}
	if err := store.db.Create(&rows).Error; err != nil {
		t.Fatalf("insert usage rows: %v", err)
	}

	queries := []struct {
		name      string
		indexName string
		sql       string
		args      []any
	}{
		{
			name:      "api_key",
			indexName: "idx_llm_usage_quota_api_key",
			sql:       "EXPLAIN QUERY PLAN SELECT COALESCE(SUM(total_tokens),0) FROM llm_usage_logs WHERE api_key_id = ? AND count_toward_quota = ? AND created_at >= ?",
			args:      []any{7, true, base},
		},
		{
			name:      "provider_model",
			indexName: "idx_llm_usage_quota_provider_model",
			sql:       "EXPLAIN QUERY PLAN SELECT COALESCE(SUM(total_tokens),0) FROM llm_usage_logs WHERE provider_model_id = ? AND count_toward_quota = ? AND created_at >= ?",
			args:      []any{42, true, base},
		},
	}
	for _, q := range queries {
		planRows, err := store.db.Raw(q.sql, q.args...).Rows()
		if err != nil {
			t.Fatalf("explain %s: %v", q.name, err)
		}
		var details []string
		for planRows.Next() {
			var id, parent, notused int
			var detail string
			if err := planRows.Scan(&id, &parent, &notused, &detail); err != nil {
				_ = planRows.Close()
				t.Fatalf("scan plan %s: %v", q.name, err)
			}
			details = append(details, detail)
		}
		_ = planRows.Close()

		wantDetail := "USING COVERING INDEX " + q.indexName
		matched := false
		for _, d := range details {
			if strings.Contains(d, wantDetail) {
				matched = true
			}
		}
		if !matched {
			t.Errorf("EXPLAIN %s 计划 %v 未包含 %q", q.name, details, wantDetail)
		}
	}
}

// TestLLMUsageLogQuotaIndexes_SQLFiles 断言 init.sql、PostgreSQL 初始化脚本与增量升级脚本索引列序完全一致。
func TestLLMUsageLogQuotaIndexes_SQLFiles(t *testing.T) {
	readSQL := func(path string) string {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(raw)
	}
	initMySQL := readSQL("../../sql/init.sql")
	initPG := readSQL("../../sql/init-postgres.sql")
	migPath := "../../sql/20261231-quota-sum-indexes.sql"
	mig := readSQL(migPath)
	if strings.Contains(mig, "AFTER") {
		t.Errorf("%s 不应包含 AFTER 子句", migPath)
	}

	for name, scopeCol := range quotaSumIndexes {
		cols := "`" + scopeCol + "`, `count_toward_quota`, `created_at`, `total_tokens`"
		for _, tc := range []struct{ file, content, stmt string }{
			{"sql/init.sql", initMySQL, "KEY `" + name + "` (" + cols + ")"},
			{migPath, mig, "ADD KEY `" + name + "` (" + cols + ")"},
			{"sql/init-postgres.sql", initPG, "CREATE INDEX IF NOT EXISTS \"" + name + "\" ON \"llm_usage_logs\" (\"" + scopeCol + "\", \"count_toward_quota\", \"created_at\", \"total_tokens\");"},
		} {
			if !strings.Contains(tc.content, tc.stmt) {
				t.Errorf("%s 缺少索引定义 %q", tc.file, tc.stmt)
			}
		}
	}
}
