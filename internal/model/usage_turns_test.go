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
	"fmt"
	"testing"
	"time"

	"aigate/internal/model"
)

// usageTurnFixture 记录 seedUsageTurns 造出的数据与关键用量行 id。
type usageTurnFixture struct {
	base     time.Time
	c1ID     uint
	c2ID     uint
	c3ID     uint
	legacyID uint
}

// seedUsageTurns 造一轮 header（含一条内部调用）、一轮 inferred 与一条旧空轮键数据：
//   - 轮 A（ka，header，t-1，key/user/group=11/1/21）：c1 200、c2 500、c3 内部（归属字段为 0）；
//   - 轮 B（kb，inferred）：单条调用；
//   - 旧行（turn_key 为空）：单条调用。
func seedUsageTurns(t *testing.T, store *model.Store) usageTurnFixture {
	t.Helper()
	ctx := testCtx()
	base := time.Now().UTC().Truncate(time.Second)
	insert := func(entry *model.LLMUsageLog) *model.LLMUsageLog {
		t.Helper()
		if err := store.InsertUsageLog(ctx, entry); err != nil {
			t.Fatalf("InsertUsageLog: %v", err)
		}
		return entry
	}

	c1 := insert(&model.LLMUsageLog{
		TurnKey:               "ka",
		TurnSource:            "header",
		TurnID:                "t-1",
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
		CreatedAt:             base,
	})
	c2 := insert(&model.LLMUsageLog{
		TurnKey:                "ka",
		TurnSource:             "header",
		TurnID:                 "t-1",
		APIKeyID:               11,
		UserID:                 1,
		GroupID:                21,
		ProviderModelID:        31,
		PromptTokens:           20,
		PromptCacheWriteTokens: 4,
		StatusCode:             500,
		Latency:                50,
		CostPlatformNanos:      200,
		CreatedAt:              base.Add(2 * time.Second),
	})
	c3 := &model.LLMUsageLog{
		TurnKey:           "ka",
		TurnSource:        "header",
		TurnID:            "t-1",
		ProviderModelID:   99,
		PromptTokens:      1,
		StatusCode:        200,
		Latency:           10,
		CostPlatformNanos: 7,
		CreatedAt:         base.Add(3 * time.Second),
	}
	c3.SetCountTowardQuota(false)
	insert(c3)

	insert(&model.LLMUsageLog{
		TurnKey:         "kb",
		TurnSource:      "inferred",
		APIKeyID:        12,
		UserID:          2,
		GroupID:         22,
		ProviderModelID: 32,
		PromptTokens:    5,
		StatusCode:      200,
		CreatedAt:       base.Add(5 * time.Second),
	})
	legacy := insert(&model.LLMUsageLog{
		APIKeyID:        13,
		UserID:          3,
		GroupID:         23,
		ProviderModelID: 33,
		PromptTokens:    2,
		StatusCode:      200,
		CreatedAt:       base.Add(-time.Second),
	})
	return usageTurnFixture{
		base:     base,
		c1ID:     c1.ID,
		c2ID:     c2.ID,
		c3ID:     c3.ID,
		legacyID: legacy.ID,
	}
}

// 按轮聚合、排序与分页：轮 A 汇总三条调用（含内部调用），旧空 turn_key 行回退为 r:<id>。
func TestListUsageTurns_GroupsAggregatesAndPaginates(t *testing.T) {
	store := newTestStore(t)
	fx := seedUsageTurns(t, store)
	ctx := testCtx()

	turns, total, err := store.ListUsageTurns(ctx, model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns: %v", err)
	}
	if total != 3 {
		t.Fatalf("total = %d, want 3", total)
	}
	if len(turns) != 3 {
		t.Fatalf("len(turns) = %d, want 3", len(turns))
	}

	// 排序：按 MAX(created_at) DESC，B（T+5s）→ A（T+3s）→ 旧行（T-1s）。
	legacyKey := fmt.Sprintf("r:%d", fx.legacyID)
	if turns[0].Key != "kb" || turns[1].Key != "ka" || turns[2].Key != legacyKey {
		t.Fatalf("turn order keys = [%q %q %q], want [kb ka %s]", turns[0].Key, turns[1].Key, turns[2].Key, legacyKey)
	}

	// 轮 B：inferred 来源、单条调用。
	b := turns[0]
	if b.Source != "inferred" || b.TurnID != "" {
		t.Fatalf("turn B source/turn_id = %q/%q, want inferred/\"\"", b.Source, b.TurnID)
	}
	if b.CallCount != 1 || len(b.Calls) != 1 {
		t.Fatalf("turn B call count = %d/%d, want 1/1", b.CallCount, len(b.Calls))
	}

	// 轮 A：3 条调用汇总（c1 200、c2 500、内部 c3 200）。
	a := turns[1]
	if a.Key != "ka" || a.Source != "header" || a.TurnID != "t-1" {
		t.Fatalf("turn A identity = %q/%q/%q, want ka/header/t-1", a.Key, a.Source, a.TurnID)
	}
	if a.CallCount != 3 || a.SuccessCount != 2 || a.FailureCount != 1 {
		t.Fatalf("turn A counts = %d/%d/%d, want 3/2/1", a.CallCount, a.SuccessCount, a.FailureCount)
	}
	if a.PromptTokens != 31 || a.CompletionTokens != 5 || a.TotalTokens != 15 {
		t.Fatalf("turn A tokens = %d/%d/%d, want 31/5/15", a.PromptTokens, a.CompletionTokens, a.TotalTokens)
	}
	if a.PromptCacheReadTokens != 3 || a.PromptCacheWriteTokens != 4 {
		t.Fatalf("turn A cache tokens = %d/%d, want 3/4", a.PromptCacheReadTokens, a.PromptCacheWriteTokens)
	}
	if a.CostPlatformNanos != 307 {
		t.Fatalf("turn A cost = %d, want 307", a.CostPlatformNanos)
	}
	if a.APIKeyID != 11 || a.UserID != 1 || a.GroupID != 21 {
		t.Fatalf("turn A owner = %d/%d/%d, want 11/1/21", a.APIKeyID, a.UserID, a.GroupID)
	}
	if want := fx.base.Add(-100 * time.Millisecond); !a.StartedAt.Equal(want) {
		t.Fatalf("turn A started_at = %s, want %s", a.StartedAt, want)
	}
	if want := fx.base.Add(3 * time.Second); !a.EndedAt.Equal(want) {
		t.Fatalf("turn A ended_at = %s, want %s", a.EndedAt, want)
	}
	wantDuration := int((fx.base.Add(3 * time.Second).Sub(fx.base.Add(-100 * time.Millisecond))).Milliseconds())
	if a.DurationMS != wantDuration {
		t.Fatalf("turn A duration_ms = %d, want %d", a.DurationMS, wantDuration)
	}
	if len(a.Calls) != 3 {
		t.Fatalf("turn A calls len = %d, want 3", len(a.Calls))
	}
	for i, wantID := range []uint{fx.c1ID, fx.c2ID, fx.c3ID} {
		if a.Calls[i].ID != wantID {
			t.Fatalf("turn A calls[%d].ID = %d, want %d", i, a.Calls[i].ID, wantID)
		}
	}

	// 旧行：空 turn_key 回退为 r:<id>，Source 为空。
	legacy := turns[2]
	if legacy.Key != legacyKey || legacy.Source != "" || legacy.TurnID != "" {
		t.Fatalf("legacy turn = %q/%q/%q, want %s/\"\"/\"\"", legacy.Key, legacy.Source, legacy.TurnID, legacyKey)
	}
	if legacy.CallCount != 1 || len(legacy.Calls) != 1 {
		t.Fatalf("legacy turn call count = %d/%d, want 1/1", legacy.CallCount, len(legacy.Calls))
	}

	// 分页：第二页取到轮 A，total 仍是 3。
	page2, total2, err := store.ListUsageTurns(ctx, model.UsageFilter{}, 2, 1)
	if err != nil {
		t.Fatalf("ListUsageTurns page 2: %v", err)
	}
	if total2 != 3 {
		t.Fatalf("page 2 total = %d, want 3", total2)
	}
	if len(page2) != 1 || page2[0].Key != "ka" {
		t.Fatalf("page 2 turns = %+v, want only ka", page2)
	}
}

// 轮级筛选（key/user/group）保留轮内全部调用；调用级筛选（模型/时间）只保留匹配调用。
func TestListUsageTurns_RoundLevelAndCallLevelFilters(t *testing.T) {
	store := newTestStore(t)
	fx := seedUsageTurns(t, store)
	ctx := testCtx()

	// api_key_id 是轮级筛选：命中轮 A 后返回该轮全部调用（含内部 c3）。
	turns, total, err := store.ListUsageTurns(ctx, model.UsageFilter{APIKeyID: 11}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns api_key_id filter: %v", err)
	}
	if total != 1 || len(turns) != 1 {
		t.Fatalf("api_key_id filter total/len = %d/%d, want 1/1", total, len(turns))
	}
	a := turns[0]
	if a.Key != "ka" || a.CallCount != 3 || len(a.Calls) != 3 {
		t.Fatalf("api_key_id filter turn = %q calls %d/%d, want ka 3/3", a.Key, a.CallCount, len(a.Calls))
	}
	hasInternal := false
	for _, c := range a.Calls {
		if c.ID == fx.c3ID {
			hasInternal = true
		}
	}
	if !hasInternal {
		t.Fatalf("api_key_id filter calls should keep internal call %d", fx.c3ID)
	}

	// provider_model_id 作用在调用上：内部调用模型不同 → 轮 A 只剩内部调用，归属回退为 0。
	turns, total, err = store.ListUsageTurns(ctx, model.UsageFilter{ProviderModelID: 99}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns internal model filter: %v", err)
	}
	if total != 1 || len(turns) != 1 {
		t.Fatalf("internal model filter total/len = %d/%d, want 1/1", total, len(turns))
	}
	if turns[0].Key != "ka" || turns[0].CallCount != 1 || turns[0].APIKeyID != 0 {
		t.Fatalf("internal model filter turn = %q call_count=%d api_key_id=%d, want ka 1 0",
			turns[0].Key, turns[0].CallCount, turns[0].APIKeyID)
	}
	if len(turns[0].Calls) != 1 || turns[0].Calls[0].ID != fx.c3ID {
		t.Fatalf("internal model filter calls = %+v, want only id %d", turns[0].Calls, fx.c3ID)
	}

	// provider_model_id 命中 c1/c2 模型 → 轮 A 只含两条外部调用，归属仍为 11。
	turns, total, err = store.ListUsageTurns(ctx, model.UsageFilter{ProviderModelID: 31}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns c1/c2 model filter: %v", err)
	}
	if total != 1 || len(turns) != 1 {
		t.Fatalf("c1/c2 model filter total/len = %d/%d, want 1/1", total, len(turns))
	}
	if turns[0].Key != "ka" || turns[0].CallCount != 2 || turns[0].APIKeyID != 11 {
		t.Fatalf("c1/c2 model filter turn = %q call_count=%d api_key_id=%d, want ka 2 11",
			turns[0].Key, turns[0].CallCount, turns[0].APIKeyID)
	}
	if len(turns[0].Calls) != 2 || turns[0].Calls[0].ID != fx.c1ID || turns[0].Calls[1].ID != fx.c2ID {
		t.Fatalf("c1/c2 model filter calls = %+v, want ids %d,%d", turns[0].Calls, fx.c1ID, fx.c2ID)
	}

	// start 过滤无匹配：返回空切片（非 nil）且 total=0。
	start, err := model.ParseDateLabel("9999-01-01")
	if err != nil {
		t.Fatalf("ParseDateLabel: %v", err)
	}
	turns, total, err = store.ListUsageTurns(ctx, model.UsageFilter{StartDate: &start}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns start filter: %v", err)
	}
	if total != 0 {
		t.Fatalf("start filter total = %d, want 0", total)
	}
	if turns == nil {
		t.Fatal("start filter returns nil slice, want empty non-nil slice")
	}
	if len(turns) != 0 {
		t.Fatalf("start filter turns = %d, want 0", len(turns))
	}
}

// 页码超范围返回空切片（非 nil）且 total 不变。
func TestListUsageTurns_PageOutOfRangeReturnsEmpty(t *testing.T) {
	store := newTestStore(t)
	seedUsageTurns(t, store)

	turns, total, err := store.ListUsageTurns(testCtx(), model.UsageFilter{}, 5, 1)
	if err != nil {
		t.Fatalf("ListUsageTurns page 5: %v", err)
	}
	if total != 3 {
		t.Fatalf("total = %d, want 3", total)
	}
	if turns == nil {
		t.Fatal("out-of-range page returns nil slice, want empty non-nil slice")
	}
	if len(turns) != 0 {
		t.Fatalf("out-of-range page turns = %d, want 0", len(turns))
	}
}

// page<1 归一为 1，pageSize<=0 归一为默认页大小（50）。
func TestListUsageTurns_DefaultPagination(t *testing.T) {
	store := newTestStore(t)
	seedUsageTurns(t, store)

	turns, total, err := store.ListUsageTurns(testCtx(), model.UsageFilter{}, 0, 0)
	if err != nil {
		t.Fatalf("ListUsageTurns default pagination: %v", err)
	}
	if total != 3 || len(turns) != 3 {
		t.Fatalf("default pagination total/len = %d/%d, want 3/3", total, len(turns))
	}
	if turns[0].Key != "kb" {
		t.Fatalf("default pagination first turn = %q, want kb", turns[0].Key)
	}
}
