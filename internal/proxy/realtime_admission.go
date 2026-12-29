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

// 本文件是实时语音入口的准入适配层：复用 HTTP 数据面的模型解析、配额与限流 core，
// 把结构化失败按入口协议写回；Upgrade 前的占位 handler 也在本文件，真实入口实现后替换。

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"

	"aigate/internal/httpx"
	"aigate/internal/model"
	"aigate/internal/protocol"
	"aigate/internal/provider"
)

const (
	// realtimeOpenAIEndpoint 是 OpenAI 实时入口的用量行短端点标识（含 /realtime 别名同值）。
	realtimeOpenAIEndpoint = "/v1/realtime"
	// realtimeOpenAIAliasPath 是 OpenAI 实时入口的无版本别名路径。
	realtimeOpenAIAliasPath = "/realtime"
	// realtimeGeminiEndpoint 是 Gemini Live 原生入口的短端点标识：
	// 原生路径约 76 字符，超过 llm_usage_logs.endpoint 的 VARCHAR(64) 列宽。
	realtimeGeminiEndpoint = "/ws/gemini-live"
	// realtimeGeminiRoutePath 是 Gemini Live 原生入口的注册路径。
	realtimeGeminiRoutePath = "/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"
	// realtimeNotEnabledMessage 是占位 handler 的对外英文文案。
	realtimeNotEnabledMessage = "Realtime ingress is not enabled"
)

// admissionFailure 是准入 core 共用的结构化失败：HTTP 与实时入口各自按协议写回，
// Retry-After 以秒计，0 表示不设置该响应头。
type admissionFailure struct {
	Status     int
	Message    string
	RetryAfter int
}

// withRealtimeEndpoint 在注册层把用量行短端点标识挂到请求 context。
func withRealtimeEndpoint(endpoint string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r.WithContext(withEndpoint(r.Context(), endpoint)))
	}
}

// writeRealtimeHTTPError 把准入失败按入口协议写回：Gemini 类入口用 Gemini 错误信封，
// OpenAI 实时入口用统一 OpenAI 风格错误体；非零 Retry-After 一律带响应头。
func writeRealtimeHTTPError(w http.ResponseWriter, r *http.Request, f *admissionFailure) {
	if f == nil {
		return
	}
	if f.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(f.RetryAfter))
	}
	switch ingressFormat(r) {
	case ingressGemini, ingressGeminiLive:
		writeGeminiError(w, f.Status, f.Message)
	default:
		httpx.WriteError(w, f.Status, f.Message)
	}
}

// resolveRealtime 为实时入口做一次模型解析与路由：合成请求体 {"model": <下游名>}，
// 不写 X-AIGate-Routed-Model 响应头、不组装 fallback 链，也不做会话级重试。
// 返回的 Resolved 只含实时族上游；Gemini Live 原生入口进一步限定为 gemini-live。
func (h *Handler) resolveRealtime(
	ctx context.Context,
	key *model.APIKey,
	reqBody map[string]any,
	kind IngressKind,
) (*model.Resolved, *admissionFailure) {
	if !isRealtimeKind(kind) {
		return nil, &admissionFailure{Status: http.StatusBadRequest, Message: msgNoUsableTarget}
	}
	res, failure := h.resolveCore(ctx, nil, key, reqBody, kind, realtimeDesiredProtocol(kind))
	if failure != nil {
		return nil, failure
	}
	if provider.ProtocolFamily(res.ModelType) != provider.FamilyRealtime ||
		(kind == KindGeminiLive && res.ModelType != protocol.TypeGeminiLive) {
		return nil, &admissionFailure{Status: http.StatusBadRequest, Message: msgNoUsableTarget}
	}
	return res, nil
}

// realtimeDesiredProtocol 给 Gemini Live 原生入口固定上游协议；OpenAI 实时入口两协议都由
// 候选过滤放行，单元素协议集合下 SelectProtocol 直接给出该元素。
func realtimeDesiredProtocol(kind IngressKind) string {
	if kind == KindGeminiLive {
		return protocol.TypeGeminiLive
	}
	return ""
}

// admitRealtime 复用配额与密钥限流准入 core：配额估算对实时 kind 为 0，
// 限流侧 TPM 预留仍至少为 1，配额超限事件与软告警语义与 HTTP 入口一致。
// 调用方成功后必须把两个 state 挂到会话 ctx 并在会话结束时退款/结算；
// 上游桶占用另由 reserveRealtimeUpstream 在同一 ctx 上完成。
func (h *Handler) admitRealtime(
	ctx context.Context,
	key *model.APIKey,
	resolved *model.Resolved,
	reqBody map[string]any,
	kind IngressKind,
) (*quotaState, *rateLimitState, *admissionFailure) {
	qst, status, failure := h.admitQuotaCore(ctx, key, resolved, reqBody, kind)
	if failure != nil {
		if status != nil {
			emitQuotaExceeded(key, resolved, *status)
		}
		return nil, nil, failure
	}
	st, failure := h.admitKeyRateLimitCore(ctx, key, resolved, reqBody, kind)
	if failure != nil {
		qst.refundUnsettled()
		return nil, nil, failure
	}
	return qst, st, nil
}

// reserveRealtimeUpstream 为选中的上游占一次请求（复用 nextAttemptTarget 的等价 helper），
// 不走 fallback 链，因此不会在实时族内换协议；限流未启用或命令失败按既有 fail-open 放行。
func (h *Handler) reserveRealtimeUpstream(
	ctx context.Context,
	key *model.APIKey,
	resolved *model.Resolved,
	kind IngressKind,
) *admissionFailure {
	st := rateLimitStateFromContext(ctx)
	var reserved int64
	if st != nil {
		reserved = st.reserve()
	}
	d, allowed := reserveUpstreamAttempt(ctx, st, resolved, reserved)
	if allowed {
		return nil
	}
	slog.Info("realtime upstream rate limited",
		"key_id", keyLogID(key), "ingress_kind", kind,
		"provider_model_id", resolved.ProviderModelID, "scope", d.Scope)
	return &admissionFailure{
		Status:     http.StatusTooManyRequests,
		Message:    msgUpstreamRateLimit,
		RetryAfter: rateLimitRetryAfterSeconds(d.RetryAfter),
	}
}

// handleRealtimePlaceholder / handleGeminiLivePlaceholder 是实时入口实现前的占位 handler：
// 按入口协议写明确的 501 错误信封，保证注册的路径可编译且不会误落到其它入口。
func (h *Handler) handleRealtimePlaceholder(w http.ResponseWriter, r *http.Request) {
	writeRealtimeHTTPError(w, r, &admissionFailure{
		Status: http.StatusNotImplemented, Message: realtimeNotEnabledMessage,
	})
}

func (h *Handler) handleGeminiLivePlaceholder(w http.ResponseWriter, r *http.Request) {
	writeRealtimeHTTPError(w, r, &admissionFailure{
		Status: http.StatusNotImplemented, Message: realtimeNotEnabledMessage,
	})
}
