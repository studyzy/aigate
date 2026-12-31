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
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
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
		Latency:               0,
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
	if want := fx.base; !a.StartedAt.Equal(want) {
		t.Fatalf("turn A started_at = %s, want %s", a.StartedAt, want)
	}
	if want := fx.base.Add(3*time.Second + 10*time.Millisecond); !a.EndedAt.Equal(want) {
		t.Fatalf("turn A ended_at = %s, want %s", a.EndedAt, want)
	}
	wantDuration := int((time.Second*3 + 10*time.Millisecond).Milliseconds())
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

// 轮次结束时间包含最后一次调用的耗时：ended_at=max(created_at+latency)。
func TestListUsageTurns_EndIncludesCallLatency(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	base := time.Now().UTC().Truncate(time.Second)
	if err := store.InsertUsageLog(ctx, &model.LLMUsageLog{
		TurnKey:         "lat",
		ProviderModelID: 31,
		StatusCode:      200,
		Latency:         250,
		CreatedAt:       base,
	}); err != nil {
		t.Fatalf("InsertUsageLog: %v", err)
	}

	turns, total, err := store.ListUsageTurns(ctx, model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns: %v", err)
	}
	if total != 1 || len(turns) != 1 {
		t.Fatalf("total/len = %d/%d, want 1/1", total, len(turns))
	}
	turn := turns[0]
	if want := base; !turn.StartedAt.Equal(want) {
		t.Fatalf("started_at = %s, want %s", turn.StartedAt, want)
	}
	if want := base.Add(250 * time.Millisecond); !turn.EndedAt.Equal(want) {
		t.Fatalf("ended_at = %s, want %s", turn.EndedAt, want)
	}
	if turn.DurationMS != 250 {
		t.Fatalf("duration_ms = %d, want 250", turn.DurationMS)
	}
}

// 轮级筛选（key/user/group）保留轮内全部调用；调用级筛选（模型/时间）只保留匹配调用。
func TestListUsageTurns_RoundLevelAndCallLevelFilters(t *testing.T) {
	t.Parallel()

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
	t.Parallel()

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
	t.Parallel()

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

// TestListUsageTurns_OwnershipFilterUsesTurnOwner：key/user/group 轮级筛选按轮次归属判定，
// 归属取轮内最早一条 api_key_id != 0 的调用（全为 0 时取最早调用），而不是任意调用；
// 命中后返回该轮全部调用（含内部调用）。
func TestListUsageTurns_OwnershipFilterUsesTurnOwner(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	base := time.Now().UTC().Truncate(time.Second)
	insert := func(entry *model.LLMUsageLog) *model.LLMUsageLog {
		t.Helper()
		if err := store.InsertUsageLog(ctx, entry); err != nil {
			t.Fatalf("InsertUsageLog: %v", err)
		}
		return entry
	}

	internal := &model.LLMUsageLog{
		TurnKey:         "owner",
		ProviderModelID: 99,
		StatusCode:      200,
		CreatedAt:       base.Add(-time.Second),
	}
	internal.SetCountTowardQuota(false)
	insert(internal)
	ownerCall := insert(&model.LLMUsageLog{
		TurnKey:         "owner",
		APIKeyID:        11,
		UserID:          1,
		GroupID:         21,
		ProviderModelID: 31,
		StatusCode:      200,
		CreatedAt:       base,
	})
	laterCall := insert(&model.LLMUsageLog{
		TurnKey:         "owner",
		APIKeyID:        12,
		UserID:          2,
		GroupID:         22,
		ProviderModelID: 31,
		StatusCode:      200,
		CreatedAt:       base.Add(time.Second),
	})
	otherOwner := insert(&model.LLMUsageLog{
		TurnKey:         "other",
		APIKeyID:        13,
		UserID:          3,
		GroupID:         23,
		ProviderModelID: 32,
		StatusCode:      200,
		CreatedAt:       base.Add(2 * time.Second),
	})
	otherLater := insert(&model.LLMUsageLog{
		TurnKey:         "other",
		APIKeyID:        14,
		UserID:          4,
		GroupID:         24,
		ProviderModelID: 32,
		StatusCode:      200,
		CreatedAt:       base.Add(3 * time.Second),
	})

	ownerIDs := []uint{internal.ID, ownerCall.ID, laterCall.ID}
	otherIDs := []uint{otherOwner.ID, otherLater.ID}
	assertTurn := func(filter model.UsageFilter, wantKey string, wantIDs ...uint) {
		t.Helper()
		turns, total, err := store.ListUsageTurns(ctx, filter, 1, 20)
		if err != nil {
			t.Fatalf("ListUsageTurns(%+v): %v", filter, err)
		}
		if wantKey == "" {
			if total != 0 || len(turns) != 0 {
				t.Fatalf("filter %+v total/len = %d/%d, want 0/0", filter, total, len(turns))
			}
			if turns == nil {
				t.Fatalf("filter %+v returns nil slice, want empty non-nil slice", filter)
			}
			return
		}
		if total != 1 || len(turns) != 1 || turns[0].Key != wantKey {
			t.Fatalf("filter %+v total/keys = %d/%+v, want 1/%s", filter, total, turns, wantKey)
		}
		if turns[0].CallCount != len(wantIDs) || len(turns[0].Calls) != len(wantIDs) {
			t.Fatalf("filter %+v call count = %d/%d, want %d", filter, turns[0].CallCount, len(turns[0].Calls), len(wantIDs))
		}
		for i, id := range wantIDs {
			if turns[0].Calls[i].ID != id {
				t.Fatalf("filter %+v calls[%d].ID = %d, want %d", filter, i, turns[0].Calls[i].ID, id)
			}
		}
	}

	assertTurn(model.UsageFilter{APIKeyID: 11}, "owner", ownerIDs...)
	assertTurn(model.UsageFilter{APIKeyID: 12}, "")
	assertTurn(model.UsageFilter{APIKeyID: 13}, "other", otherIDs...)
	assertTurn(model.UsageFilter{APIKeyID: 14}, "")
	assertTurn(model.UsageFilter{UserID: 1}, "owner", ownerIDs...)
	assertTurn(model.UsageFilter{UserID: 2}, "")
	assertTurn(model.UsageFilter{GroupID: 21}, "owner", ownerIDs...)
	assertTurn(model.UsageFilter{GroupID: 22}, "")
	assertTurn(model.UsageFilter{GroupIDs: []uint{23}}, "other", otherIDs...)
	// 多个归属条件都作用于同一条归属调用（owner 的 user 是 1，不是后续调用的 2）。
	assertTurn(model.UsageFilter{APIKeyID: 11, UserID: 1}, "owner", ownerIDs...)
	assertTurn(model.UsageFilter{APIKeyID: 11, UserID: 2}, "")
	assertTurn(model.UsageFilter{APIKeyID: 12, UserID: 1}, "")
}

// TestListUsageTurns_CombinedOwnershipAndCallFilters：归属筛选与调用级筛选独立组合——
// 归属决定轮次是否入选，调用级筛选决定返回的调用（至少一条匹配）；轮级汇总字段按返回调用汇总。
func TestListUsageTurns_CombinedOwnershipAndCallFilters(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	fx := seedUsageTurns(t, store)
	ctx := testCtx()

	// key=11 命中轮 A（归属 11），模型 99 命中轮 A 的内部调用 c3：两者独立，必须返回 A 且只含 c3。
	turns, total, err := store.ListUsageTurns(ctx, model.UsageFilter{APIKeyID: 11, ProviderModelID: 99}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns key+internal model: %v", err)
	}
	if total != 1 || len(turns) != 1 || turns[0].Key != "ka" {
		t.Fatalf("key+internal model total/keys = %d/%+v, want 1/ka", total, turns)
	}
	if turns[0].CallCount != 1 || len(turns[0].Calls) != 1 || turns[0].Calls[0].ID != fx.c3ID {
		t.Fatalf("key+internal model calls = %+v, want only c3 %d", turns[0].Calls, fx.c3ID)
	}
	if turns[0].APIKeyID != 0 {
		t.Fatalf("key+internal model turn api_key_id = %d, want 0 (aggregate over returned calls)", turns[0].APIKeyID)
	}

	// user=1 + model 31：轮 A 归属 hit，返回匹配模型的两条外部调用。
	turns, total, err = store.ListUsageTurns(ctx, model.UsageFilter{UserID: 1, ProviderModelID: 31}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns user+model: %v", err)
	}
	if total != 1 || len(turns) != 1 || turns[0].Key != "ka" || turns[0].CallCount != 2 {
		t.Fatalf("user+model total/turn = %d/%+v, want 1/ka with 2 calls", total, turns)
	}
	if len(turns[0].Calls) != 2 || turns[0].Calls[0].ID != fx.c1ID || turns[0].Calls[1].ID != fx.c2ID {
		t.Fatalf("user+model calls = %+v, want ids %d,%d", turns[0].Calls, fx.c1ID, fx.c2ID)
	}

	// key=11 + model 32：模型 32 在轮 B（归属 12），与归属 11 无交集 → 无匹配轮。
	turns, total, err = store.ListUsageTurns(ctx, model.UsageFilter{APIKeyID: 11, ProviderModelID: 32}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns key+other model: %v", err)
	}
	if total != 0 || len(turns) != 0 {
		t.Fatalf("key+other model total/len = %d/%d, want 0/0", total, len(turns))
	}
	if turns == nil {
		t.Fatal("key+other model returns nil slice, want empty non-nil slice")
	}

	// key=11 + start（T+2s）：归属命中轮 A，调用级只保留 c2、c3。
	start := fx.base.Add(2 * time.Second)
	turns, total, err = store.ListUsageTurns(ctx, model.UsageFilter{APIKeyID: 11, StartDate: &start}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns key+start: %v", err)
	}
	if total != 1 || len(turns) != 1 || turns[0].Key != "ka" || turns[0].CallCount != 2 {
		t.Fatalf("key+start total/turn = %d/%+v, want 1/ka with 2 calls", total, turns)
	}
	if len(turns[0].Calls) != 2 || turns[0].Calls[0].ID != fx.c2ID || turns[0].Calls[1].ID != fx.c3ID {
		t.Fatalf("key+start calls = %+v, want ids %d,%d", turns[0].Calls, fx.c2ID, fx.c3ID)
	}
}

// TestListUsageTurns_SortUsesMatchingCallsMaxTime：轮次排序按调用级筛选后匹配调用的最大
// created_at 倒序，而不是整轮（含未匹配调用）的最大时间。
func TestListUsageTurns_SortUsesMatchingCallsMaxTime(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	base := time.Now().UTC().Truncate(time.Second)
	insert := func(entry *model.LLMUsageLog) {
		t.Helper()
		if err := store.InsertUsageLog(ctx, entry); err != nil {
			t.Fatalf("InsertUsageLog: %v", err)
		}
	}
	// 轮 ka：模型 31 最晚在 T+2s，另有模型 99 在 T+3s；轮 kb：模型 31 最晚在 T+2.5s。
	insert(&model.LLMUsageLog{TurnKey: "ka", ProviderModelID: 31, StatusCode: 200, CreatedAt: base})
	insert(&model.LLMUsageLog{TurnKey: "ka", ProviderModelID: 31, StatusCode: 200, CreatedAt: base.Add(2 * time.Second)})
	insert(&model.LLMUsageLog{TurnKey: "ka", ProviderModelID: 99, StatusCode: 200, CreatedAt: base.Add(3 * time.Second)})
	insert(&model.LLMUsageLog{TurnKey: "kb", ProviderModelID: 31, StatusCode: 200, CreatedAt: base.Add(2500 * time.Millisecond)})

	all, total, err := store.ListUsageTurns(ctx, model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns unfiltered: %v", err)
	}
	if total != 2 || len(all) != 2 || all[0].Key != "ka" || all[1].Key != "kb" {
		t.Fatalf("unfiltered order = %d/%+v, want ka then kb", total, all)
	}

	filtered, total, err := store.ListUsageTurns(ctx, model.UsageFilter{ProviderModelID: 31}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns model filter: %v", err)
	}
	if total != 2 || len(filtered) != 2 {
		t.Fatalf("model filter total/len = %d/%d, want 2/2", total, len(filtered))
	}
	if filtered[0].Key != "kb" || filtered[1].Key != "ka" {
		t.Fatalf("model filter order = [%q %q], want [kb ka]", filtered[0].Key, filtered[1].Key)
	}
	if filtered[1].CallCount != 2 {
		t.Fatalf("model filter ka call_count = %d, want 2", filtered[1].CallCount)
	}
}

// TestListUsageTurns_LegacyRowOwnershipFilter 断言历史空 turn_key 行在新旧两类归属子查询
// 合并后仍按自身归属字段筛选（OR 分支不能被后续的 AND 归属条件绕过），且归属条件
// 之间仍是「同一条归属调用」的与关系。
func TestListUsageTurns_LegacyRowOwnershipFilter(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	fx := seedUsageTurns(t, store)
	ctx := testCtx()
	legacyKey := fmt.Sprintf("r:%d", fx.legacyID)

	for _, tc := range []struct {
		filter  model.UsageFilter
		wantKey string
	}{
		{model.UsageFilter{APIKeyID: 13}, legacyKey},
		{model.UsageFilter{UserID: 3}, legacyKey},
		{model.UsageFilter{GroupID: 23}, legacyKey},
		{model.UsageFilter{GroupIDs: []uint{23}}, legacyKey},
		{model.UsageFilter{APIKeyID: 13, UserID: 3}, legacyKey},
		{model.UsageFilter{APIKeyID: 13, UserID: 1}, ""},
		{model.UsageFilter{APIKeyID: 11}, "ka"},
	} {
		turns, total, err := store.ListUsageTurns(ctx, tc.filter, 1, 20)
		if err != nil {
			t.Fatalf("ListUsageTurns(%+v): %v", tc.filter, err)
		}
		if tc.wantKey == "" {
			if total != 0 || len(turns) != 0 {
				t.Fatalf("filter %+v total/len = %d/%d, want 0/0", tc.filter, total, len(turns))
			}
			continue
		}
		if total != 1 || len(turns) != 1 || turns[0].Key != tc.wantKey {
			t.Fatalf("filter %+v total/keys = %d/%v, want 1/%s", tc.filter, total, turns, tc.wantKey)
		}
	}
}

// TestListUsageTurns_SessionKeyFilter 断言 session_key 是调用级筛选：只返回匹配会话的轮，
// total 与轮内汇总只含匹配调用；与模型筛选叠加时汇总重算；不匹配的会话返回空结果。
func TestListUsageTurns_SessionKeyFilter(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	base := time.Now().UTC().Truncate(time.Second)
	insert := func(entry *model.LLMUsageLog) *model.LLMUsageLog {
		t.Helper()
		if err := store.InsertUsageLog(ctx, entry); err != nil {
			t.Fatalf("InsertUsageLog: %v", err)
		}
		return entry
	}
	sessionA := strings.Repeat("a", 64)
	sessionB := strings.Repeat("b", 64)

	// 会话 A 有轮 A（两条模型 31 + 一条模型 99）与轮 B（模型 99）；会话 B 有轮 C（模型 31）。
	c1 := insert(&model.LLMUsageLog{
		TurnKey: "turn-a", SessionKey: sessionA, ProviderModelID: 31,
		PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15,
		StatusCode: 200, CostPlatformNanos: 100, CreatedAt: base,
	})
	c2 := insert(&model.LLMUsageLog{
		TurnKey: "turn-a", SessionKey: sessionA, ProviderModelID: 31,
		PromptTokens: 20, CompletionTokens: 10, TotalTokens: 30,
		StatusCode: 200, CostPlatformNanos: 200, CreatedAt: base.Add(time.Second),
	})
	insert(&model.LLMUsageLog{
		TurnKey: "turn-a", SessionKey: sessionA, ProviderModelID: 99,
		PromptTokens: 1, TotalTokens: 1,
		StatusCode: 500, CostPlatformNanos: 7, CreatedAt: base.Add(2 * time.Second),
	})
	insert(&model.LLMUsageLog{
		TurnKey: "turn-b", SessionKey: sessionA, ProviderModelID: 99,
		PromptTokens: 5, TotalTokens: 5,
		StatusCode: 200, CostPlatformNanos: 50, CreatedAt: base.Add(5 * time.Second),
	})
	insert(&model.LLMUsageLog{
		TurnKey: "turn-c", SessionKey: sessionB, ProviderModelID: 31,
		PromptTokens: 3, TotalTokens: 3,
		StatusCode: 200, CostPlatformNanos: 30, CreatedAt: base.Add(10 * time.Second),
	})

	turns, total, err := store.ListUsageTurns(ctx, model.UsageFilter{SessionKey: sessionA}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns session filter: %v", err)
	}
	if total != 2 || len(turns) != 2 {
		t.Fatalf("session filter total/len = %d/%d, want 2/2", total, len(turns))
	}
	var turnA, turnB *model.UsageTurnRow
	for i := range turns {
		switch turns[i].Key {
		case "turn-a":
			turnA = &turns[i]
		case "turn-b":
			turnB = &turns[i]
		default:
			t.Fatalf("session filter returned unexpected turn %q", turns[i].Key)
		}
	}
	if turnA == nil || turnB == nil {
		t.Fatalf("session filter turns = %+v, want turn-a and turn-b", turns)
	}
	if turnA.CallCount != 3 || len(turnA.Calls) != 3 || turnA.TotalTokens != 46 || turnA.CostPlatformNanos != 307 {
		t.Fatalf("turn-a = call_count %d calls %d tokens %d cost %d, want 3/3/46/307",
			turnA.CallCount, len(turnA.Calls), turnA.TotalTokens, turnA.CostPlatformNanos)
	}
	if turnB.CallCount != 1 || len(turnB.Calls) != 1 || turnB.TotalTokens != 5 || turnB.CostPlatformNanos != 50 {
		t.Fatalf("turn-b = call_count %d calls %d tokens %d cost %d, want 1/1/5/50",
			turnB.CallCount, len(turnB.Calls), turnB.TotalTokens, turnB.CostPlatformNanos)
	}

	// 叠加模型筛选：轮 B 无匹配调用被移除，轮 A 只汇总模型 31 的两条调用。
	turns, total, err = store.ListUsageTurns(ctx, model.UsageFilter{SessionKey: sessionA, ProviderModelID: 31}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns session+model filter: %v", err)
	}
	if total != 1 || len(turns) != 1 || turns[0].Key != "turn-a" {
		t.Fatalf("session+model total/turns = %d/%+v, want 1/turn-a", total, turns)
	}
	if got := turns[0]; got.CallCount != 2 || len(got.Calls) != 2 || got.TotalTokens != 45 || got.CostPlatformNanos != 300 {
		t.Fatalf("session+model turn-a = call_count %d calls %d tokens %d cost %d, want 2/2/45/300",
			got.CallCount, len(got.Calls), got.TotalTokens, got.CostPlatformNanos)
	}
	if turns[0].Calls[0].ID != c1.ID || turns[0].Calls[1].ID != c2.ID {
		t.Fatalf("session+model calls = %+v, want ids %d,%d", turns[0].Calls, c1.ID, c2.ID)
	}

	// 不匹配的会话返回空且非 nil。
	turns, total, err = store.ListUsageTurns(ctx, model.UsageFilter{SessionKey: strings.Repeat("f", 64)}, 1, 20)
	if err != nil {
		t.Fatalf("ListUsageTurns unmatched session: %v", err)
	}
	if total != 0 {
		t.Fatalf("unmatched session total = %d, want 0", total)
	}
	if turns == nil || len(turns) != 0 {
		t.Fatalf("unmatched session turns = %+v, want empty non-nil slice", turns)
	}
}
