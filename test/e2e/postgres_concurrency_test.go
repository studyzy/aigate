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
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
)

// concurrentHTTPResult 是一次并发 POST 请求的结果；错误在测试主 goroutine 统一断言，
// 避免在子 goroutine 里调用 t.Fatal。
type concurrentHTTPResult struct {
	status int
	body   []byte
	err    error
}

// postJSONConcurrent 用同一个请求体并发发送 count 次 JSON POST 请求：所有 goroutine 等
// start 关闭后同时发出，尽量制造真实并发以覆盖数据库锁与唯一约束裁决路径。
func postJSONConcurrent(baseURL, path, token string, payload []byte, count int) []concurrentHTTPResult {
	results := make([]concurrentHTTPResult, count)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			req, err := http.NewRequest(http.MethodPost, baseURL+path, bytes.NewReader(payload))
			if err != nil {
				results[i].err = err
				return
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := e2eHTTPClient.Do(req)
			if err != nil {
				results[i].err = err
				return
			}
			defer resp.Body.Close()
			body, readErr := io.ReadAll(resp.Body)
			if readErr != nil {
				results[i].err = readErr
				return
			}
			results[i].status = resp.StatusCode
			results[i].body = body
		}(i)
	}
	close(start)
	wg.Wait()
	return results
}

// TestE2E_Postgres_ProviderModelGroupConcurrentCreate 只在 PostgreSQL 族运行：并发创建同一
// (provider, model_id) 的模型组，组级咨询锁 + 事务内存在性检查必须让恰好一个请求成功，
// 其余返回 409，且库里只留下该组的两行与一条自动路由实例，不出现重复或半成品状态。
func TestE2E_Postgres_ProviderModelGroupConcurrentCreate(t *testing.T) {
	bin := requireEnv(t, envBinKey)
	dsn := requireEnv(t, envDSNKey)
	if !isPostgresFamily() {
		t.Skip("PostgreSQL-family concurrency coverage only applies to PostgreSQL-family databases")
	}

	mock := newUpstreamMock(kindOpenAI)
	t.Cleanup(mock.Close)

	gw := startGateway(t, bin, dsn)
	db := openE2EDB(t, dsn)
	waitFor(t, "database reachable", usagePollTimeout, db.Ping)

	credA := m3bCreateCredential(t, gw.baseURL, adminToken, uniqueServiceModelName("pg-race-cred-a"), upstreamAPIKey)
	credB := m3bCreateCredential(t, gw.baseURL, adminToken, uniqueServiceModelName("pg-race-cred-b"), upstreamAPIKey+"-b")
	modelID := uniqueServiceModelName("pg-group-race")
	payload := mustJSON(t, map[string]any{
		"provider":       "mock",
		"model_id":       modelID,
		"model_name":     "PG Group Race",
		"url":            mock.URL() + "/v1",
		"protocol_types": []string{"openai-completions"},
		"credential_ids": []uint{uint(credA), uint(credB)},
		"context_window": 128000,
	})

	const attempts = 6
	results := postJSONConcurrent(gw.baseURL, "/admin/provider-model-groups", adminToken, payload, attempts)
	winners := 0
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("concurrent create request %d failed at the transport level: %v", i, r.err)
		}
		switch r.status {
		case http.StatusCreated:
			winners++
			var created struct {
				Models []struct {
					ID int64 `json:"id"`
				} `json:"models"`
			}
			if err := json.Unmarshal(r.body, &created); err != nil {
				t.Fatalf("decode the winning create response: %v, body: %s", err, r.body)
			}
			if len(created.Models) != 2 {
				t.Fatalf("winning create response has %d models, want 2: %s", len(created.Models), r.body)
			}
		case http.StatusConflict:
			if !bytes.Contains(r.body, []byte("already exists")) {
				t.Errorf("conflicting create response should explain the group already exists: %s", r.body)
			}
		default:
			t.Errorf("concurrent create request %d returned unexpected status %d: %s", i, r.status, r.body)
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent provider-model-group create winners = %d, want 1", winners)
	}

	if got := e2eUsageCount(t, db,
		`SELECT COUNT(*) FROM ai_model WHERE provider = ? AND model_id = ? AND model_type = 'up'`,
		"mock", modelID); got != 2 {
		t.Fatalf("up rows in the raced group = %d, want 2 (no duplicate/corrupt group rows)", got)
	}
	var credRows = map[int64]int{}
	rows, err := db.Query(rebind(
		`SELECT credential_id FROM ai_model WHERE provider = ? AND model_id = ? AND model_type = 'up'`),
		"mock", modelID)
	if err != nil {
		t.Fatalf("select raced group credential ids: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var credID int64
		if err := rows.Scan(&credID); err != nil {
			t.Fatalf("scan raced group credential id: %v", err)
		}
		credRows[credID]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate raced group credential ids: %v", err)
	}
	if len(credRows) != 2 || credRows[credA] != 1 || credRows[credB] != 1 {
		t.Fatalf("raced group credential ids = %v, want one row per credential %d and %d", credRows, credA, credB)
	}
	if got := e2eUsageCount(t, db,
		`SELECT COUNT(*) FROM ai_model WHERE name = ? AND model_type = 'down'`, "mock/"+modelID); got != 1 {
		t.Fatalf("auto service model rows for the raced group = %d, want 1", got)
	}
}

// TestE2E_Postgres_ConcurrentDailyUpsertAndQuotaAdmission 只在 PostgreSQL 族运行：
//  1. 紧日配额下并发请求只放行一个，验证预占准入（桶行锁 + FOR UPDATE）不超卖；
//  2. 宽松配额下并发请求全部成功并落账，等待 outbox 投影后日汇总表与按 key 派生表只剩一行
//     且 request_count/total_tokens 精确等于请求数与 18×请求数，预占全部结算。
func TestE2E_Postgres_ConcurrentDailyUpsertAndQuotaAdmission(t *testing.T) {
	bin := requireEnv(t, envBinKey)
	dsn := requireEnv(t, envDSNKey)
	if !isPostgresFamily() {
		t.Skip("PostgreSQL-family concurrency coverage only applies to PostgreSQL-family databases")
	}

	mock := newUpstreamMock(kindOpenAI)
	t.Cleanup(mock.Close)

	gw := startGateway(t, bin, dsn)
	db := openE2EDB(t, dsn)
	waitFor(t, "database reachable", usagePollTimeout, db.Ping)

	_, serviceModelID, downstreamName := newDownstream(
		t, gw.baseURL, uniqueServiceModelName("pg-conc-race"), mock.URL()+"/v1", "openai-completions", nil)
	owner := createUser(t, gw.baseURL, uniqueServiceModelName("pg-conc-race-owner"), 0)
	chatPayload := mustJSON(t, map[string]any{
		"model":      downstreamName,
		"max_tokens": 10,
		"messages":   []map[string]string{{"role": "user", "content": "hi"}},
	})

	t.Run("tight day quota admits exactly one concurrent request", func(t *testing.T) {
		key := createKey(t, gw.baseURL, map[string]any{
			"name":              uniqueServiceModelName("pg-quota-race"),
			"user_id":           owner.ID,
			"token_quota_rules": `[{"mode":"day","limit":20}]`,
			"bindings":          []map[string]any{{"service_model_id": serviceModelID}},
		})
		const attempts = 8
		results := postJSONConcurrent(gw.baseURL, "/v1/chat/completions", key.Token, chatPayload, attempts)
		okCount, rejectedCount := 0, 0
		for i, r := range results {
			if r.err != nil {
				t.Fatalf("concurrent chat request %d failed at the transport level: %v", i, r.err)
			}
			switch r.status {
			case http.StatusOK:
				okCount++
			case http.StatusTooManyRequests:
				rejectedCount++
				if !bytes.Contains(r.body, []byte("Key token quota exceeded")) {
					t.Errorf("rejected request %d should explain the quota rejection: %s", i, r.body)
				}
			default:
				t.Errorf("concurrent chat request %d returned unexpected status %d: %s", i, r.status, r.body)
			}
		}
		if okCount != 1 || rejectedCount != attempts-1 {
			t.Fatalf("tight quota concurrent admission = %d OK / %d 429, want 1 / %d", okCount, rejectedCount, attempts-1)
		}
		if got := e2eUsageCount(t, db,
			`SELECT COUNT(*) FROM llm_usage_logs WHERE api_key_id = ?`, key.ID); got != 1 {
			t.Errorf("llm_usage_logs rows for the tight quota key = %d, want 1 (no oversell)", got)
		}
		if got := e2eUsageCount(t, db,
			`SELECT COALESCE(SUM(total_tokens), 0) FROM llm_usage_logs WHERE api_key_id = ?`, key.ID); got != 18 {
			t.Errorf("total_tokens booked for the tight quota key = %d, want 18", got)
		}
	})

	t.Run("concurrent requests project consistent daily totals and settle reservations", func(t *testing.T) {
		key := createKey(t, gw.baseURL, map[string]any{
			"name":              uniqueServiceModelName("pg-daily-race"),
			"user_id":           owner.ID,
			"token_quota_rules": `[{"mode":"day","limit":100000}]`,
			"bindings":          []map[string]any{{"service_model_id": serviceModelID}},
		})
		const attempts = 8
		const tokensPerRequest = 18
		results := postJSONConcurrent(gw.baseURL, "/v1/chat/completions", key.Token, chatPayload, attempts)
		for i, r := range results {
			if r.err != nil {
				t.Fatalf("concurrent chat request %d failed at the transport level: %v", i, r.err)
			}
			if r.status != http.StatusOK {
				t.Fatalf("concurrent chat request %d expected 200, got %d, response: %s", i, r.status, r.body)
			}
		}
		waitFor(t, "ledger rows for all concurrent requests", usagePollTimeout, func() error {
			var n int64
			if err := db.QueryRow(rebind(`SELECT COUNT(*) FROM llm_usage_logs WHERE api_key_id = ?`), key.ID).Scan(&n); err != nil {
				return err
			}
			if n != attempts {
				return fmt.Errorf("ledger rows = %d, want %d", n, attempts)
			}
			return nil
		})
		wantTokens := int64(attempts * tokensPerRequest)
		waitFor(t, "daily projections converge to single rows with exact totals", 3*usagePollTimeout, func() error {
			var summaryRows, summaryRequests, summaryTokens int64
			if err := db.QueryRow(rebind(
				`SELECT COUNT(*), COALESCE(SUM(request_count), 0), COALESCE(SUM(total_tokens), 0) FROM daily_usage_summaries WHERE api_key_id = ?`),
				key.ID).Scan(&summaryRows, &summaryRequests, &summaryTokens); err != nil {
				return err
			}
			if summaryRows != 1 || summaryRequests != attempts || summaryTokens != wantTokens {
				return fmt.Errorf("daily_usage_summaries = rows %d requests %d tokens %d, want 1/%d/%d",
					summaryRows, summaryRequests, summaryTokens, attempts, wantTokens)
			}
			var keyRows, keyRequests, keyTokens int64
			if err := db.QueryRow(rebind(
				`SELECT COUNT(*), COALESCE(SUM(request_count), 0), COALESCE(SUM(total_tokens), 0) FROM daily_usage_keys WHERE api_key_id = ?`),
				key.ID).Scan(&keyRows, &keyRequests, &keyTokens); err != nil {
				return err
			}
			if keyRows != 1 || keyRequests != attempts || keyTokens != wantTokens {
				return fmt.Errorf("daily_usage_keys = rows %d requests %d tokens %d, want 1/%d/%d",
					keyRows, keyRequests, keyTokens, attempts, wantTokens)
			}
			return nil
		})
		waitFor(t, "all key quota reservations settle", usagePollTimeout, func() error {
			var active, settled int64
			if err := db.QueryRow(rebind(
				`SELECT COUNT(*) FROM quota_reservations qr JOIN quota_reservation_items qri ON qri.reservation_id = qr.id WHERE qri.scope = 'key' AND qri.scope_id = ? AND qr.status = 'active'`),
				key.ID).Scan(&active); err != nil {
				return err
			}
			if err := db.QueryRow(rebind(
				`SELECT COUNT(*) FROM quota_reservations qr JOIN quota_reservation_items qri ON qri.reservation_id = qr.id WHERE qri.scope = 'key' AND qri.scope_id = ? AND qr.status = 'settled'`),
				key.ID).Scan(&settled); err != nil {
				return err
			}
			if active != 0 || settled != attempts {
				return fmt.Errorf("key quota reservations = active %d settled %d, want 0/%d", active, settled, attempts)
			}
			return nil
		})
	})
}
