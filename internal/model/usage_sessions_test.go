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

package model_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
	"gorm.io/gorm"
)

// usageSessionFixture 记录 seedUsageSessions 造出的数据与关键时间基准。
type usageSessionFixture struct {
	base time.Time
}

// insertUsageSessionCall 插入一条用量行，供会话聚合测试复用。
func insertUsageSessionCall(t *testing.T, store *model.Store, entry *model.LLMUsageLog) *model.LLMUsageLog {
	t.Helper()
	if err := store.InsertUsageLog(testCtx(), entry); err != nil {
		t.Fatalf("InsertUsageLog: %v", err)
	}
	return entry
}

// seedUsageSessions 造两个会话与一条无会话键的旧行：
//   - 会话 S1（s1，session_id sess-A，key/user/group=11/1/21）：轮 ta1 含 c2（api_key_id=0
//     的内部调用，500、不同模型/智能体、不计配额，且时间最早，用于验证归属取最早非零调用）
//     与 c1（200），轮 ta2 的 c3（200）；
//   - 会话 S2（s2，同名 session_id sess-A，key/user/group=12/2/22）：单条 turn_key 为空的回退行；
//   - 旧行（session_key 为空）：不应出现在会话结果中。
func seedUsageSessions(t *testing.T, store *model.Store) usageSessionFixture {
	t.Helper()
	base := time.Now().UTC().Truncate(time.Second)

	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		TurnKey:               "ta1",
		SessionKey:            "s1",
		SessionID:             "sess-A",
		ParentSessionID:       "sess-parent-1",
		Agent:                 "dsh",
		Provider:              "openai",
		Model:                 "gpt-4o",
		APIKeyID:              11,
		UserID:                1,
		GroupID:               21,
		ProviderModelID:       31,
		PromptTokens:          10,
		CompletionTokens:      5,
		TotalTokens:           15,
		PromptCacheReadTokens: 3,
		StatusCode:            200,
		Latency:               100,
		CostPlatformNanos:     100,
		CreatedAt:             base.Add(time.Second),
	})

	internal := &model.LLMUsageLog{
		TurnKey:           "ta1",
		SessionKey:        "s1",
		SessionID:         "sess-A",
		Agent:             "codex",
		Provider:          "anthropic",
		Model:             "claude-3",
		ProviderModelID:   99,
		PromptTokens:      1,
		StatusCode:        500,
		Latency:           20,
		CostPlatformNanos: 7,
		CreatedAt:         base,
	}
	internal.SetCountTowardQuota(false)
	insertUsageSessionCall(t, store, internal)

	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		TurnKey:                "ta2",
		SessionKey:             "s1",
		SessionID:              "sess-A",
		Agent:                  "cursor",
		Provider:               "openai",
		Model:                  "gpt-4o",
		APIKeyID:               11,
		UserID:                 1,
		GroupID:                21,
		ProviderModelID:        31,
		PromptTokens:           20,
		CompletionTokens:       2,
		TotalTokens:            22,
		PromptCacheWriteTokens: 4,
		StatusCode:             200,
		Latency:                30,
		CostPlatformNanos:      200,
		CreatedAt:              base.Add(2 * time.Second),
	})

	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		SessionKey:        "s2",
		SessionID:         "sess-A",
		ParentSessionID:   "sess-parent-2",
		Agent:             "codex",
		Provider:          "google",
		Model:             "gemini-2",
		APIKeyID:          12,
		UserID:            2,
		GroupID:           22,
		ProviderModelID:   32,
		PromptTokens:      5,
		TotalTokens:       5,
		StatusCode:        200,
		Latency:           0,
		CostPlatformNanos: 50,
		CreatedAt:         base.Add(3 * time.Second),
	})

	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		Agent:             "legacy",
		Provider:          "openai",
		Model:             "gpt-4o",
		APIKeyID:          13,
		UserID:            3,
		GroupID:           23,
		ProviderModelID:   33,
		StatusCode:        200,
		CostPlatformNanos: 999,
		CreatedAt:         base.Add(4 * time.Second),
	})

	return usageSessionFixture{base: base}
}

// sessionByKey 按会话键取结果行，缺失时直接失败。
func sessionByKey(t *testing.T, sessions []model.UsageSessionRow, key string) model.UsageSessionRow {
	t.Helper()
	for _, s := range sessions {
		if s.Key == key {
			return s
		}
	}
	t.Fatalf("session %q not found in %+v", key, sessions)
	return model.UsageSessionRow{}
}

// 断言 agents 去重升序与 models 去重按 provider/model 升序。
func assertSessionAgentsAndModels(t *testing.T, got model.UsageSessionRow, wantAgents []string, wantModels []model.UsageSessionModel) {
	t.Helper()
	if len(got.Agents) != len(wantAgents) {
		t.Fatalf("agents = %v, want %v", got.Agents, wantAgents)
	}
	for i := range wantAgents {
		if got.Agents[i] != wantAgents[i] {
			t.Fatalf("agents = %v, want %v", got.Agents, wantAgents)
		}
	}
	if len(got.Models) != len(wantModels) {
		t.Fatalf("models = %v, want %v", got.Models, wantModels)
	}
	for i := range wantModels {
		if got.Models[i] != wantModels[i] {
			t.Fatalf("models = %v, want %v", got.Models, wantModels)
		}
	}
}

// 按会话聚合：旧无会话键行排除；轮次/调用/成功失败/五类 token/费用/起止时间/归属/智能体/模型正确。
func TestListUsageSessions_AggregatesSessions(t *testing.T) {

	store := newTestStore(t)
	fx := seedUsageSessions(t, store)
	ctx := testCtx()

	sessions, total, err := store.ListUsageSessions(ctx, model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions: %v", err)
	}
	if total != 2 {
		t.Fatalf("total = %d, want 2", total)
	}
	if len(sessions) != 2 {
		t.Fatalf("len(sessions) = %d, want 2", len(sessions))
	}
	for _, s := range sessions {
		if s.Key == "" {
			t.Fatalf("无会话键的旧行不应返回: %+v", s)
		}
	}

	s1 := sessionByKey(t, sessions, "s1")
	if s1.SessionID != "sess-A" || s1.ParentSessionID != "sess-parent-1" {
		t.Fatalf("S1 session_id/parent = %q/%q, want sess-A/sess-parent-1", s1.SessionID, s1.ParentSessionID)
	}
	if s1.APIKeyID != 11 || s1.UserID != 1 || s1.GroupID != 21 {
		t.Fatalf("S1 owner = %d/%d/%d, want 11/1/21", s1.APIKeyID, s1.UserID, s1.GroupID)
	}
	if s1.TurnCount != 2 || s1.CallCount != 3 || s1.SuccessCount != 2 || s1.FailureCount != 1 {
		t.Fatalf("S1 counts = turns %d/calls %d/success %d/fail %d, want 2/3/2/1",
			s1.TurnCount, s1.CallCount, s1.SuccessCount, s1.FailureCount)
	}
	if s1.PromptTokens != 31 || s1.CompletionTokens != 7 || s1.TotalTokens != 37 {
		t.Fatalf("S1 tokens = %d/%d/%d, want 31/7/37", s1.PromptTokens, s1.CompletionTokens, s1.TotalTokens)
	}
	if s1.PromptCacheReadTokens != 3 || s1.PromptCacheWriteTokens != 4 {
		t.Fatalf("S1 cache tokens = %d/%d, want 3/4", s1.PromptCacheReadTokens, s1.PromptCacheWriteTokens)
	}
	if s1.CostPlatformNanos != 307 {
		t.Fatalf("S1 cost = %d, want 307", s1.CostPlatformNanos)
	}
	if want := fx.base; !s1.StartedAt.Equal(want) {
		t.Fatalf("S1 started_at = %s, want %s", s1.StartedAt, want)
	}
	if want := fx.base.Add(2*time.Second + 30*time.Millisecond); !s1.EndedAt.Equal(want) {
		t.Fatalf("S1 ended_at = %s, want %s", s1.EndedAt, want)
	}
	assertSessionAgentsAndModels(t, s1,
		[]string{"codex", "cursor", "dsh"},
		[]model.UsageSessionModel{
			{Provider: "anthropic", Model: "claude-3"},
			{Provider: "openai", Model: "gpt-4o"},
		})

	s2 := sessionByKey(t, sessions, "s2")
	if s2.SessionID != "sess-A" || s2.ParentSessionID != "sess-parent-2" {
		t.Fatalf("S2 session_id/parent = %q/%q, want sess-A/sess-parent-2", s2.SessionID, s2.ParentSessionID)
	}
	if s2.APIKeyID != 12 || s2.UserID != 2 || s2.GroupID != 22 {
		t.Fatalf("S2 owner = %d/%d/%d, want 12/2/22", s2.APIKeyID, s2.UserID, s2.GroupID)
	}
	if s2.TurnCount != 1 {
		t.Fatalf("S2 turn_count = %d, want 1（空 turn_key 回退行计一轮）", s2.TurnCount)
	}
	if s2.CallCount != 1 || s2.SuccessCount != 1 || s2.FailureCount != 0 {
		t.Fatalf("S2 calls = %d/%d/%d, want 1/1/0", s2.CallCount, s2.SuccessCount, s2.FailureCount)
	}
	if s2.PromptTokens != 5 || s2.TotalTokens != 5 || s2.CostPlatformNanos != 50 {
		t.Fatalf("S2 tokens/cost = %d/%d/%d, want 5/5/50", s2.PromptTokens, s2.TotalTokens, s2.CostPlatformNanos)
	}
	if want := fx.base.Add(3 * time.Second); !s2.StartedAt.Equal(want) || !s2.EndedAt.Equal(want) {
		t.Fatalf("S2 time range = %s..%s, want %s", s2.StartedAt, s2.EndedAt, want)
	}
	assertSessionAgentsAndModels(t, s2,
		[]string{"codex"},
		[]model.UsageSessionModel{{Provider: "google", Model: "gemini-2"}})
}

// 调用级筛选只保留匹配调用并重算汇总；归属筛选按会话归属命中后返回该会话全部匹配调用（含内部调用）；
// 归属判定不受调用级筛选影响。
func TestListUsageSessions_FiltersAndOwnership(t *testing.T) {

	store := newTestStore(t)
	fx := seedUsageSessions(t, store)
	ctx := testCtx()

	// ProviderModelID=31 只保留 S1 的 c1/c3，并按匹配调用重算汇总（S2 无匹配模型）。
	sessions, total, err := store.ListUsageSessions(ctx, model.UsageFilter{ProviderModelID: 31}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions ProviderModelID: %v", err)
	}
	if total != 1 || len(sessions) != 1 {
		t.Fatalf("ProviderModelID total/len = %d/%d, want 1/1", total, len(sessions))
	}
	s1 := sessions[0]
	if s1.Key != "s1" {
		t.Fatalf("ProviderModelID session = %q, want s1", s1.Key)
	}
	if s1.TurnCount != 2 || s1.CallCount != 2 || s1.SuccessCount != 2 || s1.FailureCount != 0 {
		t.Fatalf("ProviderModelID counts = %d/%d/%d/%d, want 2/2/2/0",
			s1.TurnCount, s1.CallCount, s1.SuccessCount, s1.FailureCount)
	}
	if s1.PromptTokens != 30 || s1.CompletionTokens != 7 || s1.TotalTokens != 37 {
		t.Fatalf("ProviderModelID tokens = %d/%d/%d, want 30/7/37", s1.PromptTokens, s1.CompletionTokens, s1.TotalTokens)
	}
	if s1.PromptCacheReadTokens != 3 || s1.PromptCacheWriteTokens != 4 || s1.CostPlatformNanos != 300 {
		t.Fatalf("ProviderModelID cache/cost = %d/%d/%d, want 3/4/300",
			s1.PromptCacheReadTokens, s1.PromptCacheWriteTokens, s1.CostPlatformNanos)
	}
	if want := fx.base.Add(time.Second); !s1.StartedAt.Equal(want) {
		t.Fatalf("ProviderModelID started_at = %s, want %s", s1.StartedAt, want)
	}
	if want := fx.base.Add(2*time.Second + 30*time.Millisecond); !s1.EndedAt.Equal(want) {
		t.Fatalf("ProviderModelID ended_at = %s, want %s", s1.EndedAt, want)
	}
	if s1.APIKeyID != 11 || s1.UserID != 1 || s1.GroupID != 21 || s1.SessionID != "sess-A" {
		t.Fatalf("ProviderModelID owner/session_id = %d/%d/%d/%q, want 11/1/21/sess-A",
			s1.APIKeyID, s1.UserID, s1.GroupID, s1.SessionID)
	}
	assertSessionAgentsAndModels(t, s1,
		[]string{"cursor", "dsh"},
		[]model.UsageSessionModel{{Provider: "openai", Model: "gpt-4o"}})

	// 归属筛选（user/group/api_key）按会话归属命中，命中后返回该会话全部匹配调用（含内部调用）。
	ownershipCases := []struct {
		name        string
		filter      model.UsageFilter
		wantKey     string
		wantCalls   int
		wantTurns   int
		wantSuccess int
		wantFailure int
	}{
		{"user", model.UsageFilter{UserID: 1}, "s1", 3, 2, 2, 1},
		{"group", model.UsageFilter{GroupID: 21}, "s1", 3, 2, 2, 1},
		{"group_ids", model.UsageFilter{GroupIDs: []uint{22}}, "s2", 1, 1, 1, 0},
		{"api_key", model.UsageFilter{APIKeyID: 11}, "s1", 3, 2, 2, 1},
		{"api_key_s2", model.UsageFilter{APIKeyID: 12}, "s2", 1, 1, 1, 0},
	}
	for _, tc := range ownershipCases {
		sessions, total, err := store.ListUsageSessions(ctx, tc.filter, 1, 20)
		if err != nil {
			t.Fatalf("%s filter: %v", tc.name, err)
		}
		if total != 1 || len(sessions) != 1 {
			t.Fatalf("%s filter total/len = %d/%d, want 1/1", tc.name, total, len(sessions))
		}
		got := sessions[0]
		if got.Key != tc.wantKey {
			t.Fatalf("%s filter session = %q, want %q", tc.name, got.Key, tc.wantKey)
		}
		if got.CallCount != tc.wantCalls || got.TurnCount != tc.wantTurns {
			t.Fatalf("%s filter calls/turns = %d/%d, want %d/%d",
				tc.name, got.CallCount, got.TurnCount, tc.wantCalls, tc.wantTurns)
		}
		if got.SuccessCount != tc.wantSuccess || got.FailureCount != tc.wantFailure {
			t.Fatalf("%s filter success/failure = %d/%d, want %d/%d",
				tc.name, got.SuccessCount, got.FailureCount, tc.wantSuccess, tc.wantFailure)
		}
		if got.Key == "s1" && (len(got.Agents) != 3 || len(got.Models) != 2) {
			t.Fatalf("%s filter S1 agents/models = %v/%v, want 3 agents/2 models", tc.name, got.Agents, got.Models)
		}
	}

	// UserID=1 且模型筛到内部调用模型：仍命中 S1（归属判定不受调用级筛选影响），
	// 汇总只含内部调用，归属字段与 session_id 仍取会话归属。
	sessions, total, err = store.ListUsageSessions(ctx, model.UsageFilter{UserID: 1, ProviderModelID: 99}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions combined filter: %v", err)
	}
	if total != 1 || len(sessions) != 1 {
		t.Fatalf("combined filter total/len = %d/%d, want 1/1", total, len(sessions))
	}
	internal := sessions[0]
	if internal.Key != "s1" || internal.CallCount != 1 || internal.TurnCount != 1 {
		t.Fatalf("combined filter session = %q calls=%d turns=%d, want s1 1 1",
			internal.Key, internal.CallCount, internal.TurnCount)
	}
	if internal.SuccessCount != 0 || internal.FailureCount != 1 {
		t.Fatalf("combined filter success/failure = %d/%d, want 0/1", internal.SuccessCount, internal.FailureCount)
	}
	if internal.PromptTokens != 1 || internal.TotalTokens != 0 || internal.CostPlatformNanos != 7 {
		t.Fatalf("combined filter tokens/cost = %d/%d/%d, want 1/0/7",
			internal.PromptTokens, internal.TotalTokens, internal.CostPlatformNanos)
	}
	if want := fx.base; !internal.StartedAt.Equal(want) {
		t.Fatalf("combined filter started_at = %s, want %s", internal.StartedAt, want)
	}
	if want := fx.base.Add(20 * time.Millisecond); !internal.EndedAt.Equal(want) {
		t.Fatalf("combined filter ended_at = %s, want %s", internal.EndedAt, want)
	}
	if internal.APIKeyID != 11 || internal.UserID != 1 || internal.GroupID != 21 || internal.SessionID != "sess-A" {
		t.Fatalf("combined filter owner/session_id = %d/%d/%d/%q, want 11/1/21/sess-A",
			internal.APIKeyID, internal.UserID, internal.GroupID, internal.SessionID)
	}
	assertSessionAgentsAndModels(t, internal,
		[]string{"codex"},
		[]model.UsageSessionModel{{Provider: "anthropic", Model: "claude-3"}})
}

// 归属兜底分支：归属调用 session_id 为空时取会话内最早非空 session_id；
// 全会话 api_key_id 均为 0 时归属回退最早调用（同 created_at 按 id 升序），
// 且归属筛选（窗口函数归属子查询）按该回退归属命中。
func TestListUsageSessions_OwnershipFallbackBranches(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	base := time.Now().UTC().Truncate(time.Second)

	// 会话 fb：归属调用（base，api_key_id=21）的 session_id 为空；
	// 兜底取最早非空 early-sid（base+1s），而不是更晚的 late-sid（base+2s）。
	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		SessionKey: "fb", SessionID: "", APIKeyID: 21, UserID: 4, GroupID: 31,
		ProviderModelID: 41, Provider: "openai", Model: "gpt-4o", Agent: "a1",
		StatusCode: 200, CreatedAt: base,
	})
	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		SessionKey: "fb", SessionID: "early-sid", APIKeyID: 21, UserID: 4, GroupID: 31,
		ProviderModelID: 41, Provider: "openai", Model: "gpt-4o", Agent: "a1",
		StatusCode: 200, CreatedAt: base.Add(time.Second),
	})
	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		SessionKey: "fb", SessionID: "late-sid", ProviderModelID: 42,
		Provider: "openai", Model: "gpt-4o-mini", Agent: "a2",
		StatusCode: 500, CreatedAt: base.Add(2 * time.Second),
	})

	// 会话 zero：全部调用 api_key_id=0，user/group 各不相同；归属取最早调用，
	// 同 created_at 按 id 升序，因此先插入的 5/7 胜出（不是同时间的 6/8，也非更晚的 9/9）。
	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		SessionKey: "zero", SessionID: "sid-zero", APIKeyID: 0, UserID: 5, GroupID: 7,
		ProviderModelID: 51, Provider: "p", Model: "m", StatusCode: 200, CreatedAt: base,
	})
	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		SessionKey: "zero", SessionID: "sid-zero", APIKeyID: 0, UserID: 6, GroupID: 8,
		ProviderModelID: 51, Provider: "p", Model: "m", StatusCode: 200, CreatedAt: base,
	})
	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		SessionKey: "zero", SessionID: "sid-zero", APIKeyID: 0, UserID: 9, GroupID: 9,
		ProviderModelID: 51, Provider: "p", Model: "m", StatusCode: 200, CreatedAt: base.Add(time.Second),
	})

	// 无筛选：覆盖归属行查询与 session_id 兜底查询，两会话都返回。
	sessions, total, err := store.ListUsageSessions(ctx, model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions: %v", err)
	}
	if total != 2 || len(sessions) != 2 {
		t.Fatalf("total/len = %d/%d, want 2/2", total, len(sessions))
	}
	fb := sessionByKey(t, sessions, "fb")
	if fb.SessionID != "early-sid" {
		t.Fatalf("fb session_id = %q, want early-sid（归属调用为空时取最早非空）", fb.SessionID)
	}
	if fb.APIKeyID != 21 || fb.UserID != 4 || fb.GroupID != 31 {
		t.Fatalf("fb owner = %d/%d/%d, want 21/4/31", fb.APIKeyID, fb.UserID, fb.GroupID)
	}
	if fb.CallCount != 3 || fb.TurnCount != 3 || fb.SuccessCount != 2 || fb.FailureCount != 1 {
		t.Fatalf("fb counts = calls %d/turns %d/success %d/fail %d, want 3/3/2/1",
			fb.CallCount, fb.TurnCount, fb.SuccessCount, fb.FailureCount)
	}
	zero := sessionByKey(t, sessions, "zero")
	if zero.APIKeyID != 0 || zero.UserID != 5 || zero.GroupID != 7 {
		t.Fatalf("zero owner = %d/%d/%d, want 0/5/7（全 0 归属取最早调用，同时间按 id）",
			zero.APIKeyID, zero.UserID, zero.GroupID)
	}
	if zero.SessionID != "sid-zero" || zero.CallCount != 3 {
		t.Fatalf("zero session_id/calls = %q/%d, want sid-zero/3", zero.SessionID, zero.CallCount)
	}

	// 带归属筛选：真正执行窗口函数归属子查询；全 0 会话按回退归属（5/7）命中，
	// user=6 不命中（尽管会话内存在该 user 的调用）。
	filtered, totalFiltered, err := store.ListUsageSessions(ctx, model.UsageFilter{UserID: 5}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions UserID=5: %v", err)
	}
	if totalFiltered != 1 || len(filtered) != 1 || filtered[0].Key != "zero" {
		t.Fatalf("UserID=5 = %+v (total %d), want only zero with total 1", filtered, totalFiltered)
	}
	if filtered[0].APIKeyID != 0 || filtered[0].UserID != 5 || filtered[0].GroupID != 7 {
		t.Fatalf("UserID=5 owner = %d/%d/%d, want 0/5/7",
			filtered[0].APIKeyID, filtered[0].UserID, filtered[0].GroupID)
	}

	none, totalNone, err := store.ListUsageSessions(ctx, model.UsageFilter{UserID: 6}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions UserID=6: %v", err)
	}
	if totalNone != 0 || len(none) != 0 {
		t.Fatalf("UserID=6 total/len = %d/%d, want 0/0", totalNone, len(none))
	}
}

// 排序、分页与默认参数：按匹配调用的 MAX(created_at) 倒序，同值按 session_key 倒序；
// 时间筛选后只按匹配调用排序；默认 page=1/pageSize=50，越界页码返回非 nil 空切片且 total 不变。
func TestListUsageSessions_SortPaginationAndDefault(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	seedUsageSessions(t, store)
	ctx := testCtx()

	// 默认参数（page=0/pageSize=0 → 1/50）：S2 最近活动更晚（base+3s）排在 S1（base+2s）之前。
	sessions, total, err := store.ListUsageSessions(ctx, model.UsageFilter{}, 0, 0)
	if err != nil {
		t.Fatalf("ListUsageSessions default pagination: %v", err)
	}
	if total != 2 || len(sessions) != 2 {
		t.Fatalf("default pagination total/len = %d/%d, want 2/2", total, len(sessions))
	}
	if sessions[0].Key != "s2" || sessions[1].Key != "s1" {
		t.Fatalf("default order = [%q %q], want [s2 s1]", sessions[0].Key, sessions[1].Key)
	}

	// 分页：每页 1 条依次取到 S2、S1。
	page1, total1, err := store.ListUsageSessions(ctx, model.UsageFilter{}, 1, 1)
	if err != nil {
		t.Fatalf("ListUsageSessions page 1: %v", err)
	}
	if total1 != 2 || len(page1) != 1 || page1[0].Key != "s2" {
		t.Fatalf("page 1 = %+v (total %d), want only s2 with total 2", page1, total1)
	}
	page2, total2, err := store.ListUsageSessions(ctx, model.UsageFilter{}, 2, 1)
	if err != nil {
		t.Fatalf("ListUsageSessions page 2: %v", err)
	}
	if total2 != 2 || len(page2) != 1 || page2[0].Key != "s1" {
		t.Fatalf("page 2 = %+v (total %d), want only s1 with total 2", page2, total2)
	}

	// 越界页码：返回非 nil 空切片，total 仍是匹配会话数。
	outOfRange, totalOut, err := store.ListUsageSessions(ctx, model.UsageFilter{}, 9, 1)
	if err != nil {
		t.Fatalf("ListUsageSessions out of range: %v", err)
	}
	if totalOut != 2 {
		t.Fatalf("out-of-range total = %d, want 2", totalOut)
	}
	if outOfRange == nil {
		t.Fatal("out-of-range page returns nil slice, want empty non-nil slice")
	}
	if len(outOfRange) != 0 {
		t.Fatalf("out-of-range sessions = %d, want 0", len(outOfRange))
	}

	// 同值 MAX(created_at) 按 session_key 倒序：sb 与 sa 同一时间，顺序应为 sb、sa。
	tieStore := newTestStore(t)
	tieAt := time.Now().UTC().Truncate(time.Second)
	for _, key := range []string{"sa", "sb"} {
		insertUsageSessionCall(t, tieStore, &model.LLMUsageLog{
			SessionKey:      key,
			SessionID:       "sess-" + key,
			APIKeyID:        11,
			UserID:          1,
			GroupID:         21,
			ProviderModelID: 31,
			StatusCode:      200,
			CreatedAt:       tieAt,
		})
	}
	tied, totalTie, err := tieStore.ListUsageSessions(ctx, model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions tie order: %v", err)
	}
	if totalTie != 2 || len(tied) != 2 {
		t.Fatalf("tie total/len = %d/%d, want 2/2", totalTie, len(tied))
	}
	if tied[0].Key != "sb" || tied[1].Key != "sa" {
		t.Fatalf("tie order = [%q %q], want [sb sa]", tied[0].Key, tied[1].Key)
	}

	// 时间筛选后只按匹配调用排序：early 默认因 day3 的调用排前，但限制到 day1..day2 后
	// 只剩 day1 调用，late 的 day2 调用更晚，排序翻转为 late、early。
	day1, err := model.ParseDateLabel("2026-01-01")
	if err != nil {
		t.Fatalf("ParseDateLabel day1: %v", err)
	}
	day2, err := model.ParseDateLabel("2026-01-02")
	if err != nil {
		t.Fatalf("ParseDateLabel day2: %v", err)
	}
	day3, err := model.ParseDateLabel("2026-01-03")
	if err != nil {
		t.Fatalf("ParseDateLabel day3: %v", err)
	}
	timeStore := newTestStore(t)
	for _, entry := range []*model.LLMUsageLog{
		{SessionKey: "early", SessionID: "sess-early", APIKeyID: 11, UserID: 1, GroupID: 21, ProviderModelID: 31, StatusCode: 200, CreatedAt: day1.Add(time.Hour)},
		{SessionKey: "early", SessionID: "sess-early", APIKeyID: 11, UserID: 1, GroupID: 21, ProviderModelID: 31, StatusCode: 200, CreatedAt: day3.Add(time.Hour)},
		{SessionKey: "late", SessionID: "sess-late", APIKeyID: 11, UserID: 1, GroupID: 21, ProviderModelID: 31, StatusCode: 200, CreatedAt: day2.Add(time.Hour)},
	} {
		insertUsageSessionCall(t, timeStore, entry)
	}
	ordered, totalAll, err := timeStore.ListUsageSessions(ctx, model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions time order all: %v", err)
	}
	if totalAll != 2 || len(ordered) != 2 || ordered[0].Key != "early" || ordered[1].Key != "late" {
		t.Fatalf("unfiltered order = %+v (total %d), want [early late]", ordered, totalAll)
	}
	filtered, totalFiltered, err := timeStore.ListUsageSessions(ctx, model.UsageFilter{StartDate: &day1, EndDate: &day2}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions time filter: %v", err)
	}
	if totalFiltered != 2 || len(filtered) != 2 {
		t.Fatalf("time filter total/len = %d/%d, want 2/2", totalFiltered, len(filtered))
	}
	if filtered[0].Key != "late" || filtered[1].Key != "early" {
		t.Fatalf("time filter order = [%q %q], want [late early]", filtered[0].Key, filtered[1].Key)
	}
	if filtered[1].CallCount != 1 {
		t.Fatalf("time filter early call_count = %d, want 1", filtered[1].CallCount)
	}
}

// 无会话行（无数据或仅有无会话键行）时返回非 nil 空切片且 total==0。
func TestListUsageSessions_EmptyResult(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()

	sessions, total, err := store.ListUsageSessions(ctx, model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions empty: %v", err)
	}
	if total != 0 {
		t.Fatalf("empty total = %d, want 0", total)
	}
	if sessions == nil {
		t.Fatal("empty result returns nil slice, want empty non-nil slice")
	}
	if len(sessions) != 0 {
		t.Fatalf("empty sessions = %d, want 0", len(sessions))
	}

	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		APIKeyID:        13,
		UserID:          3,
		GroupID:         23,
		ProviderModelID: 33,
		StatusCode:      200,
		CreatedAt:       time.Now().UTC(),
	})
	sessions, total, err = store.ListUsageSessions(ctx, model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions only sessionless rows: %v", err)
	}
	if total != 0 {
		t.Fatalf("sessionless rows total = %d, want 0", total)
	}
	if sessions == nil || len(sessions) != 0 {
		t.Fatalf("sessionless rows sessions = %#v, want empty non-nil slice", sessions)
	}
}

// 长会话性能用例：单会话 2,000 次调用 + 其他会话时聚合正确；查询次数是常数、不随调用数或
// 页内会话数增长（无逐调用/页内会话 N+1），且返回的会话摘要不内联轮次与调用明细。
func TestListUsageSessions_LargeSessionBoundedQueries(t *testing.T) {

	store := newTestStore(t)
	ctx := testCtx()
	base := time.Now().UTC().Truncate(time.Second)

	const largeCalls = 2000
	const callsPerTurn = 2
	const otherSessions = 8
	rows := make([]model.LLMUsageLog, 0, largeCalls+otherSessions)
	for i := 0; i < largeCalls; i++ {
		status := 200
		if i%10 == 0 {
			status = 500
		}
		rows = append(rows, model.LLMUsageLog{
			TurnKey:                fmt.Sprintf("lt-%04d", i/callsPerTurn),
			SessionKey:             "large",
			SessionID:              "sess-large",
			APIKeyID:               11,
			UserID:                 1,
			GroupID:                21,
			ProviderModelID:        31,
			Provider:               "openai",
			Model:                  "gpt-4o",
			Agent:                  "dsh",
			PromptTokens:           1,
			CompletionTokens:       2,
			TotalTokens:            3,
			PromptCacheReadTokens:  1,
			PromptCacheWriteTokens: 2,
			StatusCode:             status,
			Latency:                10,
			CostPlatformNanos:      5,
			CreatedAt:              base.Add(time.Duration(i) * time.Millisecond),
		})
	}
	for i := 0; i < otherSessions; i++ {
		rows = append(rows, model.LLMUsageLog{
			SessionKey: fmt.Sprintf("other-%02d", i), SessionID: fmt.Sprintf("sess-other-%02d", i),
			APIKeyID: uint(20 + i), UserID: uint(20 + i), GroupID: uint(20 + i),
			ProviderModelID: 32, Provider: "google", Model: "gemini-2", Agent: "codex",
			StatusCode: 200, CreatedAt: base.Add(time.Duration(3+i) * time.Second),
		})
	}
	if err := store.UnscopedDB().WithContext(ctx).CreateInBatches(&rows, 500).Error; err != nil {
		t.Fatalf("seed large usage session: %v", err)
	}
	// 批量造数绕过 InsertUsageLog，按每个会话的首行补建 sessions 实体。
	for i := range rows {
		if rows[i].SessionKey == "large" && i != 0 {
			continue
		}
		if err := store.UpsertSessionFromUsage(ctx, &rows[i]); err != nil {
			t.Fatalf("seed large session %q: %v", rows[i].SessionKey, err)
		}
	}

	// 统计 ListUsageSessions 的查询次数：GORM 的 Query 与 Row 回调各登记一次。
	var queryCount int32
	const queryCallback = "test:count-usage-sessions-queries"
	if err := store.UnscopedDB().Callback().Query().Before("gorm:query").Register(queryCallback, func(*gorm.DB) {
		atomic.AddInt32(&queryCount, 1)
	}); err != nil {
		t.Fatalf("register query counter: %v", err)
	}
	const rowCallback = "test:count-usage-sessions-rows"
	if err := store.UnscopedDB().Callback().Row().Before("gorm:row").Register(rowCallback, func(*gorm.DB) {
		atomic.AddInt32(&queryCount, 1)
	}); err != nil {
		t.Fatalf("register row counter: %v", err)
	}
	t.Cleanup(func() {
		_ = store.UnscopedDB().Callback().Query().Before("gorm:query").Remove(queryCallback)
		_ = store.UnscopedDB().Callback().Row().Before("gorm:row").Remove(rowCallback)
	})

	sessions, total, err := store.ListUsageSessions(ctx, model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions: %v", err)
	}
	// 固定 4 次查询（COUNT、分页、sessions 元数据、流式调用），与 2,000 次调用和页内会话数无关。
	if gotCount := atomic.LoadInt32(&queryCount); gotCount != 4 {
		t.Fatalf("ListUsageSessions query count = %d, want 4（不得随调用数/页内会话数增长）", gotCount)
	}
	if total != otherSessions+1 || len(sessions) != otherSessions+1 {
		t.Fatalf("total/len = %d/%d, want %d/%d", total, len(sessions), otherSessions+1, otherSessions+1)
	}

	large := sessionByKey(t, sessions, "large")
	if large.SessionID != "sess-large" || large.APIKeyID != 11 || large.UserID != 1 || large.GroupID != 21 {
		t.Fatalf("large session_id/owner = %q %d/%d/%d, want sess-large 11/1/21",
			large.SessionID, large.APIKeyID, large.UserID, large.GroupID)
	}
	wantSuccess := largeCalls - largeCalls/10
	if large.CallCount != largeCalls || large.TurnCount != largeCalls/callsPerTurn ||
		large.SuccessCount != wantSuccess || large.FailureCount != largeCalls/10 {
		t.Fatalf("large counts = calls %d/turns %d/success %d/fail %d, want %d/%d/%d/%d",
			large.CallCount, large.TurnCount, large.SuccessCount, large.FailureCount,
			largeCalls, largeCalls/callsPerTurn, wantSuccess, largeCalls/10)
	}
	if large.PromptTokens != largeCalls || large.CompletionTokens != 2*largeCalls || large.TotalTokens != 3*largeCalls {
		t.Fatalf("large tokens = %d/%d/%d, want %d/%d/%d",
			large.PromptTokens, large.CompletionTokens, large.TotalTokens,
			largeCalls, 2*largeCalls, 3*largeCalls)
	}
	if large.PromptCacheReadTokens != largeCalls || large.PromptCacheWriteTokens != 2*largeCalls ||
		large.CostPlatformNanos != 5*largeCalls {
		t.Fatalf("large cache/cost = %d/%d/%d, want %d/%d/%d",
			large.PromptCacheReadTokens, large.PromptCacheWriteTokens, large.CostPlatformNanos,
			largeCalls, 2*largeCalls, 5*largeCalls)
	}
	if !large.StartedAt.Equal(base) {
		t.Fatalf("large started_at = %s, want %s", large.StartedAt, base)
	}
	if want := base.Add(time.Duration(largeCalls-1)*time.Millisecond + 10*time.Millisecond); !large.EndedAt.Equal(want) {
		t.Fatalf("large ended_at = %s, want %s", large.EndedAt, want)
	}
	assertSessionAgentsAndModels(t, large,
		[]string{"dsh"},
		[]model.UsageSessionModel{{Provider: "openai", Model: "gpt-4o"}})

	// 返回的会话摘要只有聚合字段，不内联轮次或调用明细（流式聚合，不把整页调用带出）。
	raw, err := json.Marshal(sessions)
	if err != nil {
		t.Fatalf("marshal sessions: %v", err)
	}
	var summaries []map[string]any
	if err := json.Unmarshal(raw, &summaries); err != nil {
		t.Fatalf("unmarshal sessions: %v", err)
	}
	if len(summaries) != len(sessions) {
		t.Fatalf("summaries = %d, want %d", len(summaries), len(sessions))
	}
	for i, summary := range summaries {
		for key := range summary {
			if strings.EqualFold(key, "turns") || strings.EqualFold(key, "calls") {
				t.Fatalf("summary[%d] inlines %q detail: %v", i, key, summary)
			}
		}
	}
}

// 分组变更的已知限制：会话级归属固定取最早一条 api_key_id <> 0 的调用（跳过内部调用），
// 后续调用改分组不改变会话归属；轮次归属按轮内最早非零调用独立判定，故两者口径可能不同。
func TestListUsageSessions_GroupChangeKnownLimitation(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	base := time.Now().UTC().Truncate(time.Second)

	// 同会话 gc：最早一条是 api_key_id=0 / group_id=0 的内部调用（归属判定跳过它）；
	// base+1s 的非内部调用 group_id=7 是会话归属调用；base+2s 的另一轮调用改到 group_id=8。
	internal := &model.LLMUsageLog{
		TurnKey: "gc-t1", SessionKey: "gc", SessionID: "sess-gc",
		ProviderModelID: 61, Provider: "openai", Model: "gpt-4o", Agent: "dsh",
		StatusCode: 500, CreatedAt: base,
	}
	internal.SetCountTowardQuota(false)
	insertUsageSessionCall(t, store, internal)
	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		TurnKey: "gc-t1", SessionKey: "gc", SessionID: "sess-gc",
		APIKeyID: 11, UserID: 1, GroupID: 7, ProviderModelID: 61,
		Provider: "openai", Model: "gpt-4o", Agent: "dsh", StatusCode: 200,
		CreatedAt: base.Add(time.Second),
	})
	insertUsageSessionCall(t, store, &model.LLMUsageLog{
		TurnKey: "gc-t2", SessionKey: "gc", SessionID: "sess-gc",
		APIKeyID: 11, UserID: 1, GroupID: 8, ProviderModelID: 61,
		Provider: "openai", Model: "gpt-4o", Agent: "dsh", StatusCode: 200,
		CreatedAt: base.Add(2 * time.Second),
	})

	// 会话归属是 group_id=7 的调用：GroupID=7 命中会话并返回全部匹配调用
	// （含归属字段为 0 的内部调用与后来改到 group_id=8 的调用）。
	sessions, total, err := store.ListUsageSessions(ctx, model.UsageFilter{GroupID: 7}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions GroupID=7: %v", err)
	}
	if total != 1 || len(sessions) != 1 {
		t.Fatalf("GroupID=7 total/len = %d/%d, want 1/1", total, len(sessions))
	}
	got := sessions[0]
	if got.Key != "gc" || got.APIKeyID != 11 || got.UserID != 1 || got.GroupID != 7 {
		t.Fatalf("GroupID=7 session/owner = %q %d/%d/%d, want gc 11/1/7",
			got.Key, got.APIKeyID, got.UserID, got.GroupID)
	}
	if got.CallCount != 3 || got.TurnCount != 2 || got.SuccessCount != 2 || got.FailureCount != 1 {
		t.Fatalf("GroupID=7 counts = calls %d/turns %d/success %d/fail %d, want 3/2/2/1",
			got.CallCount, got.TurnCount, got.SuccessCount, got.FailureCount)
	}

	// 会话归属仍是 group_id=7，故 GroupID=8 不命中该会话（已知限制：不以会话内后续调用改判归属）。
	sessions, total, err = store.ListUsageSessions(ctx, model.UsageFilter{GroupID: 8}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageSessions GroupID=8: %v", err)
	}
	if total != 0 || len(sessions) != 0 {
		t.Fatalf("GroupID=8 total/len = %d/%d, want 0/0", total, len(sessions))
	}

	// 轮次归属独立：gc-t2 的轮内归属调用是 group_id=8 的调用，故轮次查询 GroupID=8 命中 gc-t2，
	// 与会话级 GroupID=8 不命中形成已文档化的会话/轮次口径差异。
	turns, totalTurns, err := store.ListUsageTurns(ctx, model.UsageFilter{GroupID: 8}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns GroupID=8: %v", err)
	}
	if totalTurns != 1 || len(turns) != 1 {
		t.Fatalf("turns GroupID=8 total/len = %d/%d, want 1/1", totalTurns, len(turns))
	}
	if turns[0].Key != "gc-t2" || turns[0].CallCount != 1 || turns[0].GroupID != 8 {
		t.Fatalf("turns GroupID=8 = key %q calls %d group %d, want gc-t2 1 8",
			turns[0].Key, turns[0].CallCount, turns[0].GroupID)
	}
}
