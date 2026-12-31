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
	"net/http"

	"github.com/tencentcloud/aigate/internal/model"
)

// admitAndBind 依次完成配额预占与密钥限流准入，并把句柄挂到 r.Context() 供记账结算读取。
// 任一阶段失败时写出拒绝响应（由被调函数负责），内部立即退回已占用的配额并返回 false，
// 绝不把未完成的租约留给调用方；成功返回非 nil 的 qst/st，调用方必须 defer 其 refundUnsettled。
func (h *Handler) admitAndBind(
	w http.ResponseWriter, r *http.Request,
	key *model.APIKey, resolved *model.Resolved,
	body map[string]any, kind IngressKind,
) (*http.Request, *quotaState, *rateLimitState, bool) {
	qst, ok := h.admitQuota(w, r, key, resolved, body, kind)
	if !ok {
		return nil, nil, nil, false
	}
	r = r.WithContext(withQuotaState(r.Context(), qst))

	st, ok := h.admitKeyRateLimit(w, r, key, resolved, body, kind)
	if !ok {
		// refundUnsettled 内部经 context.WithoutCancel 脱离请求取消，限流拒绝后立即退回配额预占。
		qst.refundUnsettled(r.Context())
		return nil, nil, nil, false
	}
	r = r.WithContext(withRateLimitState(r.Context(), st))
	return r, qst, st, true
}
