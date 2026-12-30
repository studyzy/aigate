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

import (
	"testing"
	"time"
)

// TestE2E_Postgres_WrittenTimestampsAreUTC 在 PostgreSQL 族上断言模型写入的时间戳按 UTC 落库：
// GORM 自动时间（api_keys）与显式写入时间（api_key_model_rate_limits）都必须贴近当前 UTC 时刻。
// 在 TZ=Asia/Shanghai 等非 UTC 进程时区下运行可复现「本地墙上时钟被当作 UTC 存储」的偏移。
func TestE2E_Postgres_WrittenTimestampsAreUTC(t *testing.T) {
	bin := requireEnv(t, envBinKey)
	dsn := requireEnv(t, envDSNKey)
	if !isPostgresFamily() {
		t.Skip("PostgreSQL-family UTC timestamp assertion only applies to PostgreSQL-family databases")
	}

	mock := newUpstreamMock(kindOpenAI)
	t.Cleanup(mock.Close)

	gw := startGateway(t, bin, dsn)
	db := openE2EDB(t, dsn)
	waitFor(t, "database reachable", usagePollTimeout, db.Ping)

	_, serviceModelID, downstreamName := newDownstream(
		t, gw.baseURL, uniqueServiceModelName("e2e-utc-ts"), mock.URL()+"/v1", "openai-completions", nil)
	owner := createUser(t, gw.baseURL, uniqueServiceModelName("e2e-utc-ts-owner"), 0)
	key := createKey(t, gw.baseURL, map[string]any{
		"name":            uniqueServiceModelName("e2e-utc-ts-key"),
		"user_id":         owner.ID,
		"model_rpm_limit": map[string]int{downstreamName: 5},
		"bindings":        []map[string]any{{"service_model_id": serviceModelID}},
	})

	now := time.Now().UTC()
	const tolerance = 2 * time.Minute
	assertUTC := func(table, query string, args ...any) {
		t.Helper()
		var ts time.Time
		if err := db.QueryRow(rebind(query), args...).Scan(&ts); err != nil {
			t.Fatalf("select %s timestamp: %v", table, err)
		}
		diff := ts.Sub(now)
		if diff < 0 {
			diff = -diff
		}
		if diff > tolerance || ts.Location() != time.UTC {
			t.Errorf("%s timestamp = %s (location %v), want within %s of UTC now %s",
				table, ts.Format(time.RFC3339Nano), ts.Location(), tolerance, now.Format(time.RFC3339Nano))
		}
	}
	assertUTC("api_keys.created_at", `SELECT created_at FROM api_keys WHERE id = ?`, key.ID)
	assertUTC("api_keys.updated_at", `SELECT updated_at FROM api_keys WHERE id = ?`, key.ID)
	assertUTC("api_key_model_rate_limits.created_at",
		`SELECT created_at FROM api_key_model_rate_limits WHERE api_key_id = ?`, key.ID)
	assertUTC("api_key_model_rate_limits.updated_at",
		`SELECT updated_at FROM api_key_model_rate_limits WHERE api_key_id = ?`, key.ID)
}
