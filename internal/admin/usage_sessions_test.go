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

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

// usageSessionModelResp 是测试侧解析的会话模型摘要。
type usageSessionModelResp struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// usageSessionResp 是测试侧解析的会话聚合视图。
type usageSessionResp struct {
	Key                    string                  `json:"key"`
	SessionID              string                  `json:"session_id"`
	ParentSessionID        string                  `json:"parent_session_id"`
	StartedAt              time.Time               `json:"started_at"`
	EndedAt                time.Time               `json:"ended_at"`
	APIKeyID               uint                    `json:"api_key_id"`
	UserID                 uint                    `json:"user_id"`
	GroupID                uint                    `json:"group_id"`
	TurnCount              int                     `json:"turn_count"`
	CallCount              int                     `json:"call_count"`
	SuccessCount           int                     `json:"success_count"`
	FailureCount           int                     `json:"failure_count"`
	PromptTokens           int64                   `json:"prompt_tokens"`
	CompletionTokens       int64                   `json:"completion_tokens"`
	TotalTokens            int64                   `json:"total_tokens"`
	PromptCacheReadTokens  int64                   `json:"prompt_cache_read_tokens"`
	PromptCacheWriteTokens int64                   `json:"prompt_cache_write_tokens"`
	CostPlatformNanos      string                  `json:"cost_platform_nanos"`
	Agents                 []string                `json:"agents"`
	Models                 []usageSessionModelResp `json:"models"`
}

// usageSessionsResp 是测试侧解析的会话列表响应体。
type usageSessionsResp struct {
	Sessions []usageSessionResp `json:"sessions"`
	Total    int64              `json:"total"`
	Page     int                `json:"page"`
	PageSize int                `json:"page_size"`
	Currency string             `json:"currency"`
}

// usageSessionsFixture 造两个会话与一条无会话旧行：
//   - 会话 S1（key1，session_id sess-A，key/user/group=11/5/7）：轮 ta1 含最早一条
//     api_key_id=0 的内部调用（500、不同模型/智能体、不计配额）与一条 200 调用，轮 ta2 一条 200；
//   - 会话 S2（key2，同 session_id sess-A，key/user/group=12/6/8）：turn_key 为空的单条回退行；
//   - 旧行（session_key 为空）不应出现在会话结果中。
func usageSessionsFixture(t *testing.T, store *model.Store) (key1, key2 string, base time.Time) {
	t.Helper()
	base = time.Date(2026, 1, 10, 10, 0, 0, 0, time.UTC)
	key1 = strings.Repeat("1", 64)
	key2 = strings.Repeat("2", 64)

	internal := &model.LLMUsageLog{
		TurnKey:           "ta1",
		SessionKey:        key1,
		SessionID:         "sess-A",
		ParentSessionID:   "sess-parent-A",
		Agent:             "codex",
		Provider:          "anthropic",
		Model:             "claude-3",
		ProviderModelID:   99,
		PromptTokens:      1,
		TotalTokens:       1,
		StatusCode:        http.StatusInternalServerError,
		Latency:           20,
		CostPlatformNanos: 7,
		CreatedAt:         base,
	}
	internal.SetCountTowardQuota(false)
	c1 := &model.LLMUsageLog{
		TurnKey:               "ta1",
		SessionKey:            key1,
		SessionID:             "sess-A",
		Agent:                 "dsh",
		Provider:              "openai",
		Model:                 "gpt-4o",
		APIKeyID:              11,
		UserID:                5,
		GroupID:               7,
		ProviderModelID:       31,
		ServiceModelID:        41,
		PromptTokens:          10,
		CompletionTokens:      5,
		TotalTokens:           15,
		PromptCacheReadTokens: 3,
		StatusCode:            http.StatusOK,
		Latency:               100,
		CostPlatformNanos:     100,
		CreatedAt:             base.Add(time.Second),
	}
	c3 := &model.LLMUsageLog{
		TurnKey:                "ta2",
		SessionKey:             key1,
		SessionID:              "sess-A",
		Agent:                  "cursor",
		Provider:               "openai",
		Model:                  "gpt-4o",
		APIKeyID:               11,
		UserID:                 5,
		GroupID:                7,
		ProviderModelID:        31,
		ServiceModelID:         41,
		PromptTokens:           20,
		CompletionTokens:       2,
		TotalTokens:            22,
		PromptCacheWriteTokens: 4,
		StatusCode:             http.StatusOK,
		Latency:                30,
		CostPlatformNanos:      200,
		CreatedAt:              base.Add(2 * time.Second),
	}
	s2 := &model.LLMUsageLog{
		SessionKey:        key2,
		SessionID:         "sess-A",
		ParentSessionID:   "sess-parent-B",
		Agent:             "codex",
		Provider:          "google",
		Model:             "gemini-2",
		APIKeyID:          12,
		UserID:            6,
		GroupID:           8,
		ProviderModelID:   32,
		PromptTokens:      5,
		TotalTokens:       5,
		StatusCode:        http.StatusOK,
		Latency:           0,
		CostPlatformNanos: 50,
		CreatedAt:         base.Add(3 * time.Second),
	}
	legacy := &model.LLMUsageLog{
		Agent:             "legacy",
		Provider:          "openai",
		Model:             "gpt-4o",
		APIKeyID:          13,
		UserID:            7,
		GroupID:           9,
		ProviderModelID:   33,
		StatusCode:        http.StatusOK,
		CostPlatformNanos: 999,
		CreatedAt:         base.Add(4 * time.Second),
	}
	for _, entry := range []*model.LLMUsageLog{internal, c1, c3, s2, legacy} {
		if err := store.InsertUsageLog(context.Background(), entry); err != nil {
			t.Fatalf("insert usage log: %v", err)
		}
	}
	return key1, key2, base
}

// TestUsageSessions_ResponseShapeAndAggregation 覆盖响应字段齐全、字段形状与会话聚合。
func TestUsageSessions_ResponseShapeAndAggregation(t *testing.T) {

	srv, store, adminToken := newAdminServer(t)
	key1, key2, base := usageSessionsFixture(t, store)

	status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/sessions?page_size=20", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)

	raw := string(body)
	if strings.Contains(raw, `"turns"`) || strings.Contains(raw, `"calls"`) {
		t.Fatalf("response must not include turns/calls, got: %s", body)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("decode response top-level: %v", err)
	}
	for _, key := range []string{"sessions", "total", "page", "page_size", "currency"} {
		if _, ok := top[key]; !ok {
			t.Errorf("response missing top-level field %q", key)
		}
	}
	var rawSessions []map[string]json.RawMessage
	if err := json.Unmarshal(top["sessions"], &rawSessions); err != nil {
		t.Fatalf("decode raw sessions: %v", err)
	}
	if len(rawSessions) != 2 {
		t.Fatalf("raw sessions len want 2, got %d", len(rawSessions))
	}
	requiredFields := []string{
		"key", "session_id", "parent_session_id", "started_at", "ended_at", "api_key_id", "user_id", "group_id",
		"turn_count", "call_count", "success_count", "failure_count", "prompt_tokens",
		"completion_tokens", "total_tokens", "prompt_cache_read_tokens",
		"prompt_cache_write_tokens", "cost_platform_nanos", "agents", "models",
	}
	for i, session := range rawSessions {
		for _, field := range requiredFields {
			if _, ok := session[field]; !ok {
				t.Errorf("session[%d] missing field %q", i, field)
			}
		}
		var cost string
		if err := json.Unmarshal(session["cost_platform_nanos"], &cost); err != nil {
			t.Errorf("session[%d] cost_platform_nanos want JSON string, got %s", i, session["cost_platform_nanos"])
		}
	}

	got := mustDecode[usageSessionsResp](t, body)
	if got.Total != 2 || got.Page != 1 || got.PageSize != 20 {
		t.Fatalf("pagination want total=2 page=1 page_size=20, got total=%d page=%d page_size=%d", got.Total, got.Page, got.PageSize)
	}
	if got.Currency != "CNY" {
		t.Errorf("currency want CNY, got %q", got.Currency)
	}
	if len(got.Sessions) != 2 {
		t.Fatalf("sessions len want 2, got %d, body: %s", len(got.Sessions), body)
	}
	if got.Sessions[0].Key != key2 || got.Sessions[1].Key != key1 {
		t.Fatalf("session order want [S2,S1], got keys [%q,%q]", got.Sessions[0].Key, got.Sessions[1].Key)
	}

	t.Run("session S2 legacy turn fallback", func(t *testing.T) {
		session := got.Sessions[0]
		if session.SessionID != "sess-A" {
			t.Errorf("session_id want sess-A, got %q", session.SessionID)
		}
		if session.ParentSessionID != "sess-parent-B" {
			t.Errorf("parent_session_id want sess-parent-B, got %q", session.ParentSessionID)
		}
		if !session.StartedAt.Equal(base.Add(3*time.Second)) || !session.EndedAt.Equal(base.Add(3*time.Second)) {
			t.Errorf("time range want [base+3s,base+3s], got [%v,%v]", session.StartedAt, session.EndedAt)
		}
		if session.APIKeyID != 12 || session.UserID != 6 || session.GroupID != 8 {
			t.Errorf("owner want 12/6/8, got %d/%d/%d", session.APIKeyID, session.UserID, session.GroupID)
		}
		if session.TurnCount != 1 || session.CallCount != 1 || session.SuccessCount != 1 || session.FailureCount != 0 {
			t.Errorf("counts want turn=1/1/1/0, got %d/%d/%d/%d", session.TurnCount, session.CallCount, session.SuccessCount, session.FailureCount)
		}
		if session.PromptTokens != 5 || session.CompletionTokens != 0 || session.TotalTokens != 5 ||
			session.PromptCacheReadTokens != 0 || session.PromptCacheWriteTokens != 0 {
			t.Errorf("tokens want 5/0/5/0/0, got %d/%d/%d/%d/%d", session.PromptTokens, session.CompletionTokens,
				session.TotalTokens, session.PromptCacheReadTokens, session.PromptCacheWriteTokens)
		}
		if session.CostPlatformNanos != "50" {
			t.Errorf("cost_platform_nanos want 50, got %q", session.CostPlatformNanos)
		}
		if len(session.Agents) != 1 || session.Agents[0] != "codex" {
			t.Errorf("agents want [codex], got %v", session.Agents)
		}
		if len(session.Models) != 1 || session.Models[0] != (usageSessionModelResp{Provider: "google", Model: "gemini-2"}) {
			t.Errorf("models want [google/gemini-2], got %v", session.Models)
		}
	})

	t.Run("session S1 owner excludes internal call", func(t *testing.T) {
		session := got.Sessions[1]
		if session.SessionID != "sess-A" {
			t.Errorf("session_id want sess-A, got %q", session.SessionID)
		}
		if session.ParentSessionID != "sess-parent-A" {
			t.Errorf("parent_session_id want sess-parent-A, got %q", session.ParentSessionID)
		}
		if !session.StartedAt.Equal(base) || !session.EndedAt.Equal(base.Add(2*time.Second+30*time.Millisecond)) {
			t.Errorf("time range want [base,base+2.03s], got [%v,%v]", session.StartedAt, session.EndedAt)
		}
		if session.APIKeyID != 11 || session.UserID != 5 || session.GroupID != 7 {
			t.Errorf("owner want 11/5/7, got %d/%d/%d", session.APIKeyID, session.UserID, session.GroupID)
		}
		if session.TurnCount != 2 || session.CallCount != 3 || session.SuccessCount != 2 || session.FailureCount != 1 {
			t.Errorf("counts want turn=2/3/2/1, got %d/%d/%d/%d", session.TurnCount, session.CallCount, session.SuccessCount, session.FailureCount)
		}
		if session.PromptTokens != 31 || session.CompletionTokens != 7 || session.TotalTokens != 38 ||
			session.PromptCacheReadTokens != 3 || session.PromptCacheWriteTokens != 4 {
			t.Errorf("tokens want 31/7/38/3/4, got %d/%d/%d/%d/%d", session.PromptTokens, session.CompletionTokens,
				session.TotalTokens, session.PromptCacheReadTokens, session.PromptCacheWriteTokens)
		}
		if session.CostPlatformNanos != "307" {
			t.Errorf("cost_platform_nanos want 307, got %q", session.CostPlatformNanos)
		}
		if len(session.Agents) != 3 || session.Agents[0] != "codex" || session.Agents[1] != "cursor" || session.Agents[2] != "dsh" {
			t.Errorf("agents want [codex cursor dsh], got %v", session.Agents)
		}
		wantModels := []usageSessionModelResp{{Provider: "anthropic", Model: "claude-3"}, {Provider: "openai", Model: "gpt-4o"}}
		if len(session.Models) != len(wantModels) || session.Models[0] != wantModels[0] || session.Models[1] != wantModels[1] {
			t.Errorf("models want %v, got %v", wantModels, session.Models)
		}
	})
}

// TestUsageSessions_FiltersAndPagination 覆盖归属/模型/日期筛选、分页、空结果与非法参数。
func TestUsageSessions_FiltersAndPagination(t *testing.T) {
	t.Parallel()

	srv, store, adminToken := newAdminServer(t)
	key1, key2, base := usageSessionsFixture(t, store)

	t.Run("api_key filter keeps session internal calls", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/sessions?api_key_id=11&page_size=20", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[usageSessionsResp](t, body)
		if got.Total != 1 || len(got.Sessions) != 1 {
			t.Fatalf("want one session for api_key 11, got total=%d sessions=%d", got.Total, len(got.Sessions))
		}
		session := got.Sessions[0]
		if session.Key != key1 || session.CallCount != 3 || session.CostPlatformNanos != "307" {
			t.Errorf("want S1 with 3 calls and cost 307, got key=%q call_count=%d cost=%q", session.Key, session.CallCount, session.CostPlatformNanos)
		}
	})

	t.Run("user and group filter by session owner", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/sessions?user_id=6&page_size=20", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[usageSessionsResp](t, body)
		if got.Total != 1 || len(got.Sessions) != 1 || got.Sessions[0].Key != key2 {
			t.Fatalf("user_id 6 want S2, got total=%d sessions=%+v", got.Total, got.Sessions)
		}
		status, body = doRequest(t, srv, http.MethodGet, "/admin/usage/sessions?group_id=8&page_size=20", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got = mustDecode[usageSessionsResp](t, body)
		if got.Total != 1 || len(got.Sessions) != 1 || got.Sessions[0].Key != key2 {
			t.Fatalf("group_id 8 want S2, got total=%d sessions=%+v", got.Total, got.Sessions)
		}
	})

	t.Run("provider model filter aggregates matching calls only", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/sessions?provider_model_id=31&page_size=20", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[usageSessionsResp](t, body)
		if got.Total != 1 || len(got.Sessions) != 1 {
			t.Fatalf("want one session for provider_model_id 31, got total=%d sessions=%d", got.Total, len(got.Sessions))
		}
		session := got.Sessions[0]
		if session.Key != key1 || session.TurnCount != 2 || session.CallCount != 2 {
			t.Errorf("want S1 with turn=2 call=2, got key=%q turn_count=%d call_count=%d", session.Key, session.TurnCount, session.CallCount)
		}
		if session.SuccessCount != 2 || session.FailureCount != 0 ||
			session.PromptTokens != 30 || session.CompletionTokens != 7 || session.TotalTokens != 37 ||
			session.PromptCacheReadTokens != 3 || session.PromptCacheWriteTokens != 4 {
			t.Errorf("matching-call aggregation mismatch: %+v", session)
		}
		if session.CostPlatformNanos != "300" {
			t.Errorf("cost_platform_nanos want 300, got %q", session.CostPlatformNanos)
		}
		if session.APIKeyID != 11 || session.UserID != 5 || session.GroupID != 7 {
			t.Errorf("owner must stay session owner 11/5/7, got %d/%d/%d", session.APIKeyID, session.UserID, session.GroupID)
		}
		if len(session.Agents) != 2 || session.Agents[0] != "cursor" || session.Agents[1] != "dsh" {
			t.Errorf("agents want [cursor dsh], got %v", session.Agents)
		}
		if len(session.Models) != 1 || session.Models[0] != (usageSessionModelResp{Provider: "openai", Model: "gpt-4o"}) {
			t.Errorf("models want [openai/gpt-4o], got %v", session.Models)
		}
	})

	t.Run("provider model filter on internal call keeps session owner", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/sessions?provider_model_id=99&page_size=20", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[usageSessionsResp](t, body)
		if got.Total != 1 || len(got.Sessions) != 1 {
			t.Fatalf("want one session for provider_model_id 99, got total=%d sessions=%d", got.Total, len(got.Sessions))
		}
		session := got.Sessions[0]
		if session.Key != key1 || session.CallCount != 1 || session.FailureCount != 1 || session.CostPlatformNanos != "7" {
			t.Errorf("want S1 internal call only, got %+v", session)
		}
		if session.APIKeyID != 11 || session.UserID != 5 || session.GroupID != 7 {
			t.Errorf("owner must stay session owner 11/5/7, got %d/%d/%d", session.APIKeyID, session.UserID, session.GroupID)
		}
		if len(session.Agents) != 1 || session.Agents[0] != "codex" {
			t.Errorf("agents want [codex], got %v", session.Agents)
		}
	})

	t.Run("date range filters calls", func(t *testing.T) {
		day := model.LocalDate(base).Format("2006-01-02")
		status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/sessions?start="+day+"&end="+day+"&page_size=20", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[usageSessionsResp](t, body)
		if got.Total != 2 || len(got.Sessions) != 2 {
			t.Fatalf("same-day range want total=2 sessions=2, got total=%d sessions=%d", got.Total, len(got.Sessions))
		}
		otherDay := model.LocalDate(base.AddDate(0, 0, 2)).Format("2006-01-02")
		status, body = doRequest(t, srv, http.MethodGet, "/admin/usage/sessions?start="+otherDay+"&end="+otherDay+"&page_size=20", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got = mustDecode[usageSessionsResp](t, body)
		if got.Total != 0 || len(got.Sessions) != 0 {
			t.Fatalf("out-of-range want empty result, got total=%d sessions=%d", got.Total, len(got.Sessions))
		}
		if !strings.Contains(string(body), `"sessions":[]`) {
			t.Errorf("empty result must serialize sessions as [], got: %s", body)
		}
	})

	t.Run("page 2 page size 1", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/sessions?page=2&page_size=1", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[usageSessionsResp](t, body)
		if got.Total != 2 || got.Page != 2 || got.PageSize != 1 {
			t.Fatalf("pagination mismatch: %+v", got)
		}
		if len(got.Sessions) != 1 || got.Sessions[0].Key != key1 {
			t.Errorf("page 2 want S1, got %+v", got.Sessions)
		}
	})

	t.Run("invalid params return 400", func(t *testing.T) {
		cases := []struct {
			query string
			want  string
		}{
			{"page=0", "invalid page"},
			{"page_size=abc", "invalid page_size"},
			{"start=bad", "invalid start"},
			{"end=bad", "invalid end"},
			{"user_id=abc", "invalid user_id"},
			{"provider_model_id=-1", "invalid provider_model_id"},
		}
		for _, tc := range cases {
			status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/sessions?"+tc.query, adminToken, nil)
			assertStatus(t, status, http.StatusBadRequest, body)
			if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, tc.want) {
				t.Errorf("query %q: error message want %q, got %q", tc.query, tc.want, msg)
			}
		}
	})
}

// TestUsageSessions_GroupAdminForbidden 断言 group_admin 无权访问全局会话查询。
func TestUsageSessions_GroupAdminForbidden(t *testing.T) {
	t.Parallel()

	srv, store := newTestServer(t)
	_, groupAdminToken := seedUser(t, store, "dept-admin", model.RoleGroupAdmin, true)
	status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/sessions", groupAdminToken, nil)
	assertStatus(t, status, http.StatusForbidden, body)
}
