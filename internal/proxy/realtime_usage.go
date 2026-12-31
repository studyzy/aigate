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

// 本文件承载实时会话结束的一次性记账：复用 logUsage 等价口径（限流结算、固定 UsageID
// 幂等、脱离取消且有独立超时的 Record），以及上游关闭帧的用量状态归类。
// WebSocket 会话已结束时无法对记账失败返回 503 / 尾帧门 Abort（相对 fail-closed 的
// 显式偏差）：账本行与 outbox 行在 Record 的同一事务里写入，事务失败后没有 pending
// outbox 行可重试，因此补偿不能依赖 outbox 重试；失败时发一条独立可区分的告警
// （error_category + token 维度），预占由入口 defer 退回、限流租约已按真实 token
// 结算且不会被再次退回，不静默丢弃已消耗 token，也不新增表/flag/定时任务。

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
)

// classifyRealtimeUpstreamClose 把上游 101 后的关闭帧归类为用量行的 HTTP 状态码。
// 上游 1007/1008 属上游故障（对外关闭码由 realtimeClassifyRead 统一为 1011），
// 按 5xx 记账；正常关闭按 2xx；超限与稍后重试按各自的 4xx/5xx 归类。
func classifyRealtimeUpstreamClose(code websocket.StatusCode) int {
	switch code {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway,
		websocket.StatusNoStatusRcvd, websocket.StatusAbnormalClosure:
		return http.StatusOK
	case websocket.StatusMessageTooBig:
		return http.StatusRequestEntityTooLarge
	case websocket.StatusTryAgainLater:
		return http.StatusServiceUnavailable
	default:
		// 1007/1008/1011 与其它异常关闭：上游故障，关闭原因不回显（§6.8）。
		return http.StatusBadGateway
	}
}

// recordRealtimeUsage 在会话结束时写唯一一条用量行；固定 UsageID 保证幂等。
// 记账 ctx 必须脱离 r.Context() 的取消（hijack / handler 返回后即取消）且有独立超时。
func (h *Handler) recordRealtimeUsage(sess *realtimeSession, statusCode int) error {
	if sess == nil {
		return fmt.Errorf("record realtime usage: nil session")
	}
	ctx := sess.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	start := sess.Start
	if start.IsZero() {
		start = time.Now()
	}

	var usage provider.Usage
	switch {
	case sess.Bridge != nil:
		// 桥接上游帧已由 UpstreamFrame 调 ObserveGemini；会话行取状态机的 Session()。
		usage = sess.Bridge.Usage()
	case sess.Usage != nil:
		usage = sess.Usage.Session()
	}
	qs := sess.Quota
	if qs == nil {
		qs = quotaStateFromContext(ctx)
	}
	st := sess.Rate
	if st == nil {
		st = rateLimitStateFromContext(ctx)
	}

	// 与 logUsage 一致：记账点先按真实用量结算一次限流租约；未走到这里的提前返回
	// 由入口 defer 全额退回。失败路径同样已结算一次，避免预留被重复持有。
	if st != nil && sess.Resolved != nil {
		st.settle(ctx, sess.Resolved.ProviderModelID, int64(usage.PromptTokens+usage.CompletionTokens))
	}

	// 下游对外名与 event.TypeRequestCompleted 的回显口径一致；空则回退上游 model_id。
	modelName := ""
	if sess.Resolved != nil {
		modelName = sess.Resolved.ServiceModelName
		if modelName == "" {
			modelName = sess.Resolved.ModelID
		}
	}
	endpoint := sess.Endpoint
	if endpoint == "" {
		endpoint = endpointFromContext(ctx)
	}
	entry := model.LLMUsageLog{
		StatusCode:             statusCode,
		Endpoint:               endpoint,
		Agent:                  agentFromContext(ctx),
		RawUserAgent:           rawUserAgentFromContext(ctx),
		CreatedAt:              start.UTC(),
		Latency:                int(time.Since(start).Milliseconds()),
		PromptTokens:           usage.PromptTokens,
		CompletionTokens:       usage.CompletionTokens,
		PromptCacheReadTokens:  usage.PromptCacheReadTokens,
		PromptCacheWriteTokens: usage.PromptCacheWriteTokens,
		ReportedCost:           usage.ReportedCost,
	}
	entry.TotalTokens = entry.PromptTokens + entry.CompletionTokens
	if sess.Key != nil {
		entry.APIKeyID = sess.Key.ID
		entry.UserID = sess.Key.UserID
		entry.GroupID = sess.Key.GroupID
	}
	if sess.Resolved != nil {
		entry.ProviderModelID = sess.Resolved.ProviderModelID
		entry.ServiceModelID = sess.Resolved.ServiceModelID
		entry.Model = sess.Resolved.ModelID
		entry.ServiceModelName = modelName
		entry.Provider = sess.Resolved.Provider
	}
	ti := turnInfoFromContext(ctx)
	entry.TurnKey, entry.TurnSource, entry.TurnID = ti.Key, ti.Source, ti.TurnID
	if entry.TurnKey == "" {
		// 非 chat kind 的轮次键走随机单轮键（§10.3），实时入口不做请求日志插件，RequestID 恒为空。
		entry.TurnKey = newSingleTurnKey()
	}
	// 预先固定的 UsageID 让重复调用命中记账幂等，账本与 outbox 都不会重复写。
	usageID := sess.UsageID
	if usageID == "" {
		usageID = newSingleTurnKey()
	}
	entry.UsageID = &usageID
	// 普通请求一律计入配额；StatusCode 非 0 避免日表把会话记为失败。
	entry.SetCountTowardQuota(true)

	if h.usage == nil {
		return nil
	}
	reservations := qs.allReservations()
	recordCtx, cancelRecord := context.WithTimeout(context.WithoutCancel(ctx), usageRecordTimeout)
	recordErr := h.usage.Record(recordCtx, &entry, reservations)
	cancelRecord()
	if recordErr != nil {
		// 独立告警：与常规错误日志区分，携带 token 维度供运维对账（不记密钥/帧体）。
		// 同一事务失败不会产生 pending outbox 行，settleOnce 也禁止会话内重试，
		// 这条告警就是「已消耗 token 未落账本」的唯一可见补偿。
		logger.Error("realtime usage loss alert",
			"error_category", "realtime_usage_record_failed",
			"alert", "realtime_usage_loss",
			"session_id", sess.ID, "key_id", keyLogID(sess.Key), "usage_id", usageID,
			"status_code", statusCode,
			"prompt_tokens", entry.PromptTokens, "completion_tokens", entry.CompletionTokens,
			"total_tokens", entry.TotalTokens, "cache_read_tokens", entry.PromptCacheReadTokens,
			"error", recordErr)
		return wrapQuotaUnavailable(fmt.Errorf("record realtime usage: %w", recordErr))
	}
	if qs != nil {
		qs.markSettled()
	}
	return nil
}

// settleRealtimeSession 是会话唯一的记账出口：sync.Once 保证每会话只调用一次，
// 同时作为各提前返回路径（上游握手失败等）与入口 defer 兜底的共同收口。
func (h *Handler) settleRealtimeSession(sess *realtimeSession, statusCode int) {
	if sess == nil {
		return
	}
	sess.settleOnce.Do(func() {
		if err := h.recordRealtimeUsage(sess, statusCode); err != nil {
			// 独立告警已在 recordRealtimeUsage 内发出；这里显式处理错误（不吞掉），
			// 只补一条结算失败状态日志，不重复告警、不做会话内重试。
			logger.Warn("realtime usage settlement not persisted",
				"error_category", "realtime_usage_settlement_failed",
				"session_id", sess.ID, "key_id", keyLogID(sess.Key), "error", err)
		}
	})
}
