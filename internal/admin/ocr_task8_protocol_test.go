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

package admin_test

// 本文件覆盖管理面协议层的修复：汇率时间归一、凭据掩码回填顺序、护栏能力表与
// 超时默认链、请求日志详情映射与用量精确关联。

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "github.com/tencentcloud/aigate/internal/guardrail/decision" // 注册 decision_model 类型（能力表一致性用例）
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/requestlog"
)

// TestTask8_CurrencyRateEffectiveAtUTC 验证带偏移的 effective_at 归一到 UTC 后才落库：
// 同一时刻的另一种写法必须被唯一索引挡住，且列表排序口径一致。
func TestTask8_CurrencyRateEffectiveAtUTC(t *testing.T) {
	t.Parallel()

	srv, store, token := newAdminServer(t)

	status, raw := doRequest(t, srv, http.MethodPost, "/admin/currency-rates", token, map[string]any{
		"from_currency": "USD", "to_currency": "CNY",
		"effective_at": "2026-03-01T08:00:00+08:00", "rate_micros": 7_100_000,
	})
	assertStatus(t, status, http.StatusCreated, raw)
	created := mustDecode[rateResp](t, raw)
	if created.EffectiveAt != "2026-03-01T00:00:00Z" {
		t.Fatalf("effective_at = %q, want UTC 2026-03-01T00:00:00Z", created.EffectiveAt)
	}

	// 同一时刻的 UTC 写法必须命中 uk_currency_rates_effective。
	status, raw = doRequest(t, srv, http.MethodPost, "/admin/currency-rates", token, map[string]any{
		"from_currency": "USD", "to_currency": "CNY",
		"effective_at": "2026-03-01T00:00:00Z", "rate_micros": 7_200_000,
	})
	assertStatus(t, status, http.StatusConflict, raw)

	rows, err := store.ListCurrencyRates(context.Background(), "USD", "CNY")
	if err != nil {
		t.Fatalf("ListCurrencyRates: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rates = %+v, want exactly one row", rows)
	}
	if rows[0].EffectiveAt.Location() != time.UTC {
		t.Errorf("stored effective_at location = %v, want UTC", rows[0].EffectiveAt.Location())
	}
	if got := rows[0].EffectiveAt.UTC().Format(time.RFC3339); got != "2026-03-01T00:00:00Z" {
		t.Errorf("stored effective_at = %q", got)
	}
}

// TestTask8_MaskedSecretWithPaddedKey 验证入参 key 带空白时，先规范化再回填掩码，
// 真实密钥不会被掩码串覆盖。
func TestTask8_MaskedSecretWithPaddedKey(t *testing.T) {
	t.Parallel()

	srv, store, _, token := credServer(t)
	ctx := context.Background()
	const plain = "sk-real-secret-123456"

	created := createCredential(t, srv, token, "padded-key", []map[string]any{
		headerSecret("Authorization", plain),
	}, nil)
	path := "/admin/credentials/" + itoa(created.ID)
	status, raw := doRequest(t, srv, http.MethodGet, path, token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	got := mustDecode[credentialResp](t, raw)
	if len(got.Secrets) != 1 {
		t.Fatalf("secrets = %+v", got.Secrets)
	}
	masked := got.Secrets[0].Value
	if masked == plain {
		t.Fatal("GET must not echo plaintext")
	}

	status, raw = doRequest(t, srv, http.MethodPut, path, token, map[string]any{
		"secrets": []map[string]any{headerSecret(" Authorization ", masked)},
	})
	assertStatus(t, status, http.StatusOK, raw)

	c, err := store.GetCredentialByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetCredentialByID: %v", err)
	}
	secrets, err := c.GetSecrets()
	if err != nil {
		t.Fatalf("GetSecrets: %v", err)
	}
	if len(secrets) != 1 || secrets[0].Key != "Authorization" || secrets[0].Value != plain {
		t.Fatalf("padded key round-trip = %+v, want trimmed key and unchanged plaintext", secrets)
	}
}

// TestTask8_GuardrailKindsMatchWriteValidation 验证 /kinds 的 actions 与写入校验同源：
// 每个被广告的顶层动作都能保存，未广告的顶层 mask 仍被拒绝。
func TestTask8_GuardrailKindsMatchWriteValidation(t *testing.T) {
	t.Parallel()

	srv, _, token, _ := newGuardrailServer(t)

	status, raw := doRequest(t, srv, http.MethodGet, "/admin/guardrails/kinds", token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	var kinds struct {
		Items []struct {
			Name    string   `json:"name"`
			Actions []string `json:"actions"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &kinds); err != nil {
		t.Fatalf("decode kinds: %v", err)
	}
	byName := make(map[string][]string, len(kinds.Items))
	for _, k := range kinds.Items {
		byName[k.Name] = k.Actions
	}
	for name, want := range map[string][]string{
		"keyword":        {"allow", "flag", "block", "log"},
		"llm_judge":      {"block", "log"},
		"decision_model": {"block", "log"},
		"http":           {},
	} {
		if got := byName[name]; !reflect.DeepEqual(got, want) {
			t.Fatalf("kinds[%s].actions = %v, want %v", name, got, want)
		}
	}

	// 广告出的动作逐一走真实创建路径，均必须 201。
	configs := map[string]map[string]any{
		"keyword":        {"words": []map[string]any{{"value": "forbidden", "action": "block"}}},
		"llm_judge":      {"model_id": 1, "criteria": []map[string]any{{"name": "policy", "description": "policy", "weight": 100}}},
		"decision_model": {"model_id": 1, "checks": []map[string]any{{"name": "check", "instructions": "check"}}},
	}
	for _, name := range []string{"keyword", "llm_judge", "decision_model"} {
		for _, action := range byName[name] {
			body := map[string]any{
				"name": name + "-" + action, "kind": name,
				"event_hooks": []string{"pre_call"}, "action": action, "config": configs[name],
			}
			status, raw = doRequest(t, srv, http.MethodPost, "/admin/guardrails", token, body)
			assertStatus(t, status, http.StatusCreated, raw)
		}
	}
	// 能力表未广告的顶层 mask 仍按既有契约拒绝。
	body := keywordBody("task8-not-advertised-mask")
	body["action"] = "mask"
	status, raw = doRequest(t, srv, http.MethodPost, "/admin/guardrails", token, body)
	assertStatus(t, status, http.StatusBadRequest, raw)
	if !strings.Contains(decodeError(t, raw).Error.Message, "mask") {
		t.Errorf("error = %q, want mask rejection", decodeError(t, raw).Error.Message)
	}
}

// TestTask8_GuardrailTimeoutDefaultsOnlyWhenBothOmitted 验证 config.timeout 省略时
// 类型默认值不再覆盖显式给出的顶层 timeout_ms；两者都省略才用类型默认值。
func TestTask8_GuardrailTimeoutDefaultsOnlyWhenBothOmitted(t *testing.T) {

	srv, store, token, _ := newGuardrailServer(t)
	ctx := context.Background()

	httpBody := func(name string, timeoutMS int) map[string]any {
		b := map[string]any{
			"name": name, "kind": "http", "event_hooks": []string{"pre_call"},
			"config": map[string]any{"url": "https://upstream.example/check"},
		}
		if timeoutMS > 0 {
			b["timeout_ms"] = timeoutMS
		}
		return b
	}

	cases := []struct {
		name string
		body map[string]any
		want int
	}{
		{"http-explicit", httpBody("http-explicit-ms", 20000), 20000},
		{"http-both-omitted", httpBody("http-default-ms", 0), 3000},
		{"judge-explicit", judgeBody("judge-explicit-ms", ""), 5000},
		{"judge-both-omitted", judgeBody("judge-default-ms", ""), 10000},
		{"keyword-explicit", keywordBody("keyword-explicit-ms"), 1200},
	}
	cases[2].body["timeout_ms"] = 5000
	cases[4].body["timeout_ms"] = 1200
	var judgeID uint
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created := createGuardrail(t, srv, token, tc.body)
			if tc.name == "judge-explicit" {
				judgeID = created.ID
			}
			if created.TimeoutMS != tc.want {
				t.Errorf("timeout_ms = %d, want %d", created.TimeoutMS, tc.want)
			}
			row, err := store.GetGuardrail(ctx, created.ID)
			if err != nil {
				t.Fatalf("GetGuardrail: %v", err)
			}
			if row.TimeoutMS != tc.want {
				t.Errorf("stored timeout_ms = %d, want %d", row.TimeoutMS, tc.want)
			}
		})
	}

	// 局部更新显式 timeout_ms 且 config 不带 timeout：不得被类型默认值改写。
	status, raw := doRequest(t, srv, http.MethodPut, "/admin/guardrails/"+itoa(judgeID), token,
		map[string]any{"timeout_ms": 2500})
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[guardrailItem](t, raw).TimeoutMS; got != 2500 {
		t.Errorf("updated timeout_ms = %d, want 2500 (explicit value must win over kind default)", got)
	}
}

// TestTask8_RequestLogDetailRowMatchesListRow 验证详情与列表共用同一行映射器，
// 且列表专属的衍生列在详情响应中保持契约规定的空值。
func TestTask8_RequestLogDetailRowMatchesListRow(t *testing.T) {
	t.Parallel()

	srv, _, token, fake := newRequestLogServer(t)
	created := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	row := requestlog.Row{
		ID: "req-shared", CreatedAt: created, Method: "POST", Path: "/v1/chat/completions",
		Model: "gpt-4o", ProviderModelID: 7, APIKeyHash: "hash-x",
		StatusCode: 200, LatencyMS: 42, TTFTMS: 9, Stream: true, Error: "", Truncated: true,
	}
	fake.page.Rows = []requestlog.Row{row}
	fake.entry = &requestlog.Entry{
		ID: row.ID, CreatedAt: row.CreatedAt, Method: row.Method, Path: row.Path,
		Model: row.Model, ProviderModelID: row.ProviderModelID, APIKeyHash: row.APIKeyHash,
		StatusCode: row.StatusCode, LatencyMS: row.LatencyMS, TTFTMS: row.TTFTMS,
		Stream: row.Stream, Error: row.Error, Truncated: row.Truncated,
		RequestBody: `{"prompt":"hi"}`, ResponseBody: `{"answer":"yo"}`,
		RequestHeaders: "{}", ResponseHeaders: "{}",
	}

	status, raw := doRequest(t, srv, http.MethodGet, "/admin/request-logs", token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	list := mustDecode[requestLogsResp](t, raw)
	if len(list.Logs) != 1 {
		t.Fatalf("logs = %+v, want one row", list.Logs)
	}
	status, raw = doRequest(t, srv, http.MethodGet, "/admin/request-logs/req-shared", token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	detail := mustDecode[requestLogDetailResp](t, raw)

	if detail.requestLogRowResp != list.Logs[0] {
		t.Errorf("detail row = %+v, list row = %+v; mappers drifted", detail.requestLogRowResp, list.Logs[0])
	}
	if detail.RequestBody != `{"prompt":"hi"}` || detail.ResponseBody != `{"answer":"yo"}` {
		t.Errorf("detail bodies = %q / %q", detail.RequestBody, detail.ResponseBody)
	}
	if detail.Username != "" || detail.KeyName != "" || detail.PromptTokens != 0 ||
		detail.CompletionTokens != 0 || detail.PromptCacheReadTokens != 0 ||
		detail.CostPlatformNanos != "" || detail.Provider != "" {
		t.Errorf("list-only derived columns must stay empty in detail: %+v", detail.requestLogRowResp)
	}
}

// TestTask8_UsageLogsMatchByRequestIDExactlyOnce 验证用量日志按 RequestID 精确关联，
// 且启发式回退中一条用量最多被一行消费。
func TestTask8_UsageLogsMatchByRequestIDExactlyOnce(t *testing.T) {

	srv, store, token, fake := newRequestLogServer(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	insert := func(t *testing.T, requestID string, tokens int) {
		t.Helper()
		if err := store.InsertUsageLog(ctx, &model.LLMUsageLog{
			APIKeyID: 1, UserID: 1, ProviderModelID: 1, ServiceModelID: 1,
			Model: "m", Provider: "p", RequestID: requestID,
			PromptTokens: tokens, CompletionTokens: tokens,
			StatusCode: 200, Latency: 100, CostPlatformNanos: 1000, CreatedAt: base,
		}); err != nil {
			t.Fatalf("InsertUsageLog: %v", err)
		}
	}
	insert(t, "req-a", 11)
	insert(t, "req-b", 22)

	fake.page.Rows = []requestlog.Row{
		{ID: "req-a", CreatedAt: base, StatusCode: 200, LatencyMS: 100},
		{ID: "req-b", CreatedAt: base.Add(10 * time.Millisecond), StatusCode: 200, LatencyMS: 100},
	}
	status, raw := doRequest(t, srv, http.MethodGet, "/admin/request-logs", token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	rows := mustDecode[requestLogsResp](t, raw).Logs
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want two", rows)
	}
	if rows[0].PromptTokens != 11 || rows[1].PromptTokens != 22 {
		t.Errorf("RequestID matching = %d / %d, want 11 / 22", rows[0].PromptTokens, rows[1].PromptTokens)
	}

	// 启发式候选（RequestID 为空）只能被消费一次，不能重复归因到两行。
	if err := store.InsertUsageLog(ctx, &model.LLMUsageLog{
		APIKeyID: 1, PromptTokens: 33, CompletionTokens: 33,
		StatusCode: 200, Latency: 100, CostPlatformNanos: 3000,
		CreatedAt: base.Add(20 * time.Second),
	}); err != nil {
		t.Fatalf("InsertUsageLog: %v", err)
	}
	fake.page.Rows = []requestlog.Row{
		{ID: "h-a", CreatedAt: base.Add(20 * time.Second), StatusCode: 200, LatencyMS: 100},
		{ID: "h-b", CreatedAt: base.Add(20*time.Second + 5*time.Millisecond), StatusCode: 200, LatencyMS: 100},
	}
	status, raw = doRequest(t, srv, http.MethodGet, "/admin/request-logs", token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	rows = mustDecode[requestLogsResp](t, raw).Logs
	if rows[0].PromptTokens != 33 || rows[1].PromptTokens != 0 {
		t.Errorf("heuristic attribution = %d / %d, want 33 / 0", rows[0].PromptTokens, rows[1].PromptTokens)
	}
}
