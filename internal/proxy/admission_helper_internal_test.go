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
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/ratelimit"
)

// newAdmitHelperFixture 构造配额宽松（日限额充足）且 RPM=1 的准入测试环境。
func newAdmitHelperFixture(t *testing.T) (*Handler, *model.APIKey, *model.Resolved, map[string]any) {
	t.Helper()
	store := newQuotaStateStore(t)
	h := &Handler{
		store:               store,
		rateLimiter:         ratelimit.NewMemory(),
		quotaExceededStatus: http.StatusTooManyRequests,
	}
	key := &model.APIKey{
		ID:              9101,
		TokenQuotaRules: `[{"mode":"day","limit":1000000}]`,
		RPMLimit:        1,
	}
	resolved := &model.Resolved{ProviderModelID: 11, QuotaDay: -1, ModelID: "admit-helper-m"}
	reqBody := map[string]any{
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
		"max_tokens": float64(16),
	}
	return h, key, resolved, reqBody
}

func listAdmissionReservations(t *testing.T, store *model.Store) []model.QuotaReservation {
	t.Helper()
	var rows []model.QuotaReservation
	if err := store.UnscopedDB().Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("list quota reservations: %v", err)
	}
	return rows
}

// TestAdmitAndBind_RateLimitRejectRefundsQuotaImmediately 验证配额预占成功但限流 429 拒绝时，
// helper 在返回前已同步释放预占（不依赖调用方 defer），且不返回句柄、不在 ctx 残留句柄。
func TestAdmitAndBind_RateLimitRejectRefundsQuotaImmediately(t *testing.T) {
	t.Parallel()

	h, key, resolved, reqBody := newAdmitHelperFixture(t)
	// 预热打满 RPM=1 桶：refundUnsettled 只退 TPM 不退 RPM，第二次准入必因 RPM 超限拒绝。
	warmReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	warmSt, warmOK := h.admitKeyRateLimit(httptest.NewRecorder(), warmReq, key, resolved, reqBody, KindChat)
	if !warmOK || warmSt == nil {
		t.Fatalf("warmup admitKeyRateLimit = (%+v, %v), want allowed", warmSt, warmOK)
	}
	warmSt.refundUnsettled(context.Background())

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	outReq, qst, st, ok := h.admitAndBind(rec, req, key, resolved, reqBody, KindChat)
	if ok || qst != nil || st != nil || outReq != nil {
		t.Fatalf("admitAndBind = (%v, %+v, %+v, %v), want (nil, nil, nil, false)", outReq, qst, st, ok)
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 (body=%s)", rec.Code, rec.Body.String())
	}
	if quotaStateFromContext(req.Context()) != nil || rateLimitStateFromContext(req.Context()) != nil {
		t.Fatal("original request context must not carry handles")
	}

	rows := listAdmissionReservations(t, h.store)
	if len(rows) == 0 {
		t.Fatal("expected at least one quota reservation row to have been created")
	}
	for _, row := range rows {
		if row.Status != model.QuotaReservationReleased {
			t.Fatalf("reservation %d status = %q, want %q immediately after reject", row.ID, row.Status, model.QuotaReservationReleased)
		}
	}
}

// TestAdmitAndBind_QuotaRejectSkipsRateLimit 验证配额阶段拒绝时直接返回 false，不触发限流准入。
func TestAdmitAndBind_QuotaRejectSkipsRateLimit(t *testing.T) {
	t.Parallel()

	h, key, resolved, reqBody := newAdmitHelperFixture(t)
	// 收紧日配额到 1 且已有用量，配额准入直接拒绝。
	key.TokenQuotaRules = `[{"mode":"day","limit":1}]`
	if err := h.store.InsertUsageLog(context.Background(), &model.LLMUsageLog{
		APIKeyID: key.ID, TotalTokens: 5,
	}); err != nil {
		t.Fatalf("seed usage: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	outReq, qst, st, ok := h.admitAndBind(rec, req, key, resolved, reqBody, KindChat)
	if ok || qst != nil || st != nil || outReq != nil {
		t.Fatalf("admitAndBind = (%v, %+v, %+v, %v), want (nil, nil, nil, false)", outReq, qst, st, ok)
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want quotaExceededStatus 429", rec.Code)
	}
}

// TestAdmitAndBind_SuccessAttachesContextHandles 验证成功路径返回非 nil 句柄并挂载到新 request ctx，
// 调用方 defer 兜底后预占正常释放。
func TestAdmitAndBind_SuccessAttachesContextHandles(t *testing.T) {
	t.Parallel()

	h, key, resolved, reqBody := newAdmitHelperFixture(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	r, qst, st, ok := h.admitAndBind(rec, req, key, resolved, reqBody, KindChat)
	if !ok || r == nil || qst == nil || st == nil {
		t.Fatalf("admitAndBind = (%v, %+v, %+v, %v), want non-nil handles and true", r, qst, st, ok)
	}
	if quotaStateFromContext(r.Context()) != qst {
		t.Fatal("quotaStateFromContext(r.Context()) != qst")
	}
	if rateLimitStateFromContext(r.Context()) != st {
		t.Fatal("rateLimitStateFromContext(r.Context()) != st")
	}
	if quotaStateFromContext(req.Context()) != nil {
		t.Fatal("original request context must remain unmodified")
	}

	defer qst.refundUnsettled(r.Context())
	defer st.refundUnsettled(r.Context())
	qst.refundUnsettled(r.Context())
	for _, row := range listAdmissionReservations(t, h.store) {
		if row.Status != model.QuotaReservationReleased {
			t.Fatalf("reservation %d status after refund = %q, want released", row.ID, row.Status)
		}
	}
}

// TestRateLimitState_NilRefundSafe 验证 nil 限流句柄调用兜底退回不 panic。
func TestRateLimitState_NilRefundSafe(t *testing.T) {
	var st *rateLimitState
	st.refundUnsettled(context.Background())
	st.refundUnsettledForce(context.Background())
}
