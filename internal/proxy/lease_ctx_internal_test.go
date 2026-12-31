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

package proxy

import (
	"context"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/quota"
)

// TestQuotaState_RefundAfterRequestCancel 验证请求 ctx 已取消时兜底退回仍能释放预占。
func TestQuotaState_RefundAfterRequestCancel(t *testing.T) {
	store := newQuotaStateStore(t)
	res := newActiveQuotaReservation(t, store, 1)
	qs := &quotaState{store: store, reservations: []*quota.Reservation{res}}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	qs.refundUnsettled(ctx)

	if got := quotaReservationStatus(t, store, res.ID); got != model.QuotaReservationReleased {
		t.Fatalf("status after canceled-ctx refund = %q, want %q", got, model.QuotaReservationReleased)
	}
}

// TestRateLimitState_RefundUnsettledNilSafe 验证 nil rateLimitState 调用兜底退回不 panic。
func TestRateLimitState_RefundUnsettledNilSafe(t *testing.T) {
	var st *rateLimitState
	st.refundUnsettled(context.Background())
}
