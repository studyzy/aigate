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

	"github.com/tencentcloud/aigate/internal/model"
)

// admission 是一次成功准入的租约句柄：配额预占与密钥限流占用已挂到请求 ctx 供记账结算读取。
// 调用方只持有这一个句柄，并在入口 defer adm.release(r.Context()) 兜底退回未结算部分；
// 两个 state 的兜底顺序（先限流、后配额）由 release 固定，调用方不再重复配对。
type admission struct {
	quota *quotaState
	rate  *rateLimitState
}

// release 退回本次准入仍未结算的配额预占与限流租约。nil 句柄安全（两个 state 的
// refund 本身对 nil 安全）；顺序与旧调用方两条 defer 的实际执行顺序一致（先限流、后配额）。
func (a *admission) release(ctx context.Context) {
	if a == nil {
		return
	}
	a.rate.refundUnsettled(ctx)
	a.quota.refundUnsettled(ctx)
}

// bindContext 把句柄里的配额与限流 state 挂到 ctx 上供后续记账结算读取；
// 顺序与两条入口原先的 withQuotaState(withRateLimitState(...)) 一致（先限流、后配额）。
func (a *admission) bindContext(ctx context.Context) context.Context {
	if a == nil {
		return ctx
	}
	if a.rate != nil {
		ctx = withRateLimitState(ctx, a.rate)
	}
	if a.quota != nil {
		ctx = withQuotaState(ctx, a.quota)
	}
	return ctx
}

// admitAndBind 依次完成配额预占与密钥限流准入，并把句柄挂到 r.Context() 供记账结算读取。
// 任一阶段失败时写出拒绝响应（由被调函数负责），内部立即退回已占用的配额并返回 false，
// 绝不把未完成的租约留给调用方；成功时调用方必须 defer adm.release(r.Context())。
func (h *Handler) admitAndBind(
	w http.ResponseWriter, r *http.Request,
	key *model.APIKey, resolved *model.Resolved,
	body map[string]any, kind IngressKind,
) (*http.Request, *admission, bool) {
	qst, ok := h.admitQuota(w, r, key, resolved, body, kind)
	if !ok {
		return nil, nil, false
	}
	adm := &admission{quota: qst}
	r = r.WithContext(withQuotaState(r.Context(), qst))

	st, ok := h.admitKeyRateLimit(w, r, key, resolved, body, kind)
	if !ok {
		// refundUnsettled 内部经 context.WithoutCancel 脱离请求取消，限流拒绝后立即退回配额预占。
		qst.refundUnsettled(r.Context())
		return nil, nil, false
	}
	r = r.WithContext(withRateLimitState(r.Context(), st))
	adm.rate = st
	return r, adm, true
}

// admitQuotaBind 只做配额准入并把句柄挂到 r.Context()（决策入口不接入限流，
// 沿用既有口径：只有配额预占，释放仍走同一个 admission 句柄）。
func (h *Handler) admitQuotaBind(
	w http.ResponseWriter, r *http.Request,
	key *model.APIKey, resolved *model.Resolved,
	body map[string]any, kind IngressKind,
) (*http.Request, *admission, bool) {
	qst, ok := h.admitQuota(w, r, key, resolved, body, kind)
	if !ok {
		return nil, nil, false
	}
	adm := &admission{quota: qst}
	return r.WithContext(withQuotaState(r.Context(), qst)), adm, true
}
