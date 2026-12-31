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
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

// 黑盒单测：用量写入同时幂等创建/更新轮次实体；首次写入的非空元数据不被后续覆盖，
// 重复 usage_id 不推进 last_seen_at，零 turn_key 不建行。
func TestInsertUsageCreatesAndUpdatesTurn(t *testing.T) {
	store := newTestStore(t)
	ctx := testCtx()
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	tk := "[REDACTED]"
	e1 := &model.LLMUsageLog{UsageID: sessionStrptr("turn-u1"), TurnKey: tk, TurnSource: "inferred",
		TurnID: "", SessionKey: "sk-1", APIKeyID: 3, UserID: 4, GroupID: 5, Agent: "codex", CreatedAt: t1}
	if ok, err := store.InsertUsageLogIdempotent(ctx, e1); err != nil || !ok {
		t.Fatalf("InsertUsageLogIdempotent(first) = (%v, %v), want (true, nil)", ok, err)
	}
	e2 := &model.LLMUsageLog{UsageID: sessionStrptr("turn-u2"), TurnKey: tk, TurnSource: "header", TurnID: "changed",
		SessionKey: "sk-other", Agent: "other", CreatedAt: t2}
	if ok, err := store.InsertUsageLogIdempotent(ctx, e2); err != nil || !ok {
		t.Fatalf("InsertUsageLogIdempotent(second) = (%v, %v), want (true, nil)", ok, err)
	}
	turn, found, err := store.GetTurn(ctx, tk)
	if err != nil || !found {
		t.Fatalf("GetTurn = (%+v, %v, %v), want found", turn, found, err)
	}
	if turn.TurnSource != "inferred" || turn.SessionKey != "sk-1" || turn.APIKeyID != 3 || turn.UserID != 4 || turn.GroupID != 5 || turn.Agent != "codex" {
		t.Fatalf("turn metadata = %+v, want first-write non-empty metadata preserved", turn)
	}
	if !turn.CreatedAt.Equal(t1) || !turn.LastSeenAt.Equal(t2) {
		t.Fatalf("turn times = (%v, %v), want (%v, %v)", turn.CreatedAt, turn.LastSeenAt, t1, t2)
	}
	// 重复 usage_id 不重复写账本，也不推进 turn 行。
	e3 := &model.LLMUsageLog{UsageID: sessionStrptr("turn-u2"), TurnKey: tk, CreatedAt: t2.Add(time.Hour)}
	if ok, err := store.InsertUsageLogIdempotent(ctx, e3); err != nil || ok {
		t.Fatalf("duplicate InsertUsageLogIdempotent = (%v, %v), want (false, nil)", ok, err)
	}
	turn, _, _ = store.GetTurn(ctx, tk)
	if !turn.LastSeenAt.Equal(t2) {
		t.Fatalf("duplicate usage must not advance turn last_seen_at: got %v, want %v", turn.LastSeenAt, t2)
	}
	// 零 turn_key 不建 turn 行。
	if err := store.InsertUsageLog(ctx, &model.LLMUsageLog{UsageID: sessionStrptr("turn-u4"), TurnKey: "", CreatedAt: t1}); err != nil {
		t.Fatalf("InsertUsageLog(zero turn key): %v", err)
	}
	if _, found, err := store.GetTurn(ctx, ""); err != nil || found {
		t.Fatalf("zero turn_key must not create a turns row: found=%v err=%v", found, err)
	}
}
