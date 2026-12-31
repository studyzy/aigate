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

// 本文件实现路由分类频率：在候选集与策略之间决定「复用缓存的上次决策」还是
// 「重新判定并写回缓存」。
//
// 频率语义（见 model.AIModel.ClassificationFrequency）：
//   - every_request（默认 / 空值）：每次请求都跑策略，不读写缓存；
//   - per_session：同一会话只判定一次，后续请求复用缓存的上次候选；
//   - per_message：同一轮次内复用缓存，出现新一轮时重判并覆盖。会话与轮次统一复用
//     每请求已判定的 turnInfo：缓存按会话分组键隔离，per_message 以轮次键判断是否同轮
//     （请求头轮次 ID、客户端 turn_id 或计入用户消息序列推断，与用量记账同一口径）。
//     无显式会话标识的 per_session 请求仍按每次请求处理。
//
// 不变量：缓存命中不跑策略 Select、不调用决策模型；命中候选必须仍在当前候选集内，
// 且（仅 RuntimeAware 策略）不在冷却中、未超上游 RPM/TPM 限额，否则视为失效并从策略重判。
// 非 RuntimeAware 策略命中只做候选集成员校验（与策略路径同一口径：不做冷却过滤）。
// 缓存读写始终 fail-open（routecache 实现自身不返回错误）。

import (
	"context"
	"net/http"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
)

// classifyFrequency 归一化分类频率：空串与未知值均按 every_request 处理。
func classifyFrequency(freq string) string {
	switch freq {
	case model.ClassificationFrequencyPerMessage, model.ClassificationFrequencyPerSession:
		return freq
	default:
		return model.ClassificationFrequencyEveryRequest
	}
}

// decideRoute 在候选集与策略之间做频率判定：命中缓存返回候选与 replay 标志；
// 否则调用策略（必要时注入运行态快照）并返回 judged=true 以便写回。
//
// r 为 nil 表示该调用方没有入站请求（如 fallback 递归），按无会话头处理：
// 等价 every_request，每次跑策略、不写缓存。
// 命中缓存的返回结果带 Cause "cache_replay"；失败/失效时按策略判定并覆盖缓存。
func (h *Handler) decideRoute(
	ctx context.Context,
	r *http.Request,
	key *model.APIKey,
	router *model.AIModel,
	candidates []model.Candidate,
	strategy Strategy,
	shape RequestShape,
	reqBody map[string]any,
	kind IngressKind,
) (chosen model.Candidate, result RouteResult, judged bool, err error) {
	freq := classifyFrequency(router.ClassificationFrequency)
	if h.routeCache == nil || freq == model.ClassificationFrequencyEveryRequest {
		chosen, result, err = h.judgeRoute(ctx, strategy, router, candidates, shape, nil)
		return chosen, result, true, err
	}
	// 无入站请求（fallback 递归）：按每次请求判定（不读写缓存）。
	if r == nil {
		chosen, result, err = h.judgeRoute(ctx, strategy, router, candidates, shape, nil)
		return chosen, result, true, err
	}
	// 复用请求级已判定的轮次与会话结果（用量记账同源）；未挂载时按当前请求即时判定。
	info := turnInfoFromContext(ctx)
	if info.Key == "" {
		apiKeyID := uint(0)
		if key != nil {
			apiKeyID = key.ID
		}
		info = computeTurnInfo(r, apiKeyID, kind, reqBody)
	}
	// 无可定位会话（或 per_session 只有派生会话）：按每次请求判定（不读写缓存）。
	session := info.SessionKey
	if session == "" || (freq == model.ClassificationFrequencyPerSession && info.SessionDerived) {
		chosen, result, err = h.judgeRoute(ctx, strategy, router, candidates, shape, nil)
		return chosen, result, true, err
	}

	if freq == model.ClassificationFrequencyPerMessage {
		if info.Source == "" {
			// 单条轮次（辅助请求、有状态 Responses 续接、非 chat 或没有计入消息）不归属可复用的
			// 会话轮次：直接判定，不读写轮次/决策缓存。
			chosen, result, err = h.judgeRoute(ctx, strategy, router, candidates, shape, nil)
			return chosen, result, true, err
		}
		if prev, ok := h.routeCache.GetTurn(ctx, router.ID, session); !ok || prev != info.Key {
			// 新一轮：不读决策缓存；判定后写回决策与本轮 ID。
			chosen, result, err = h.judgeRoute(ctx, strategy, router, candidates, shape, nil)
			if err != nil {
				return chosen, result, true, err
			}
			h.routeCache.Set(ctx, router.ID, session, candidateKey(chosen))
			h.routeCache.SetTurn(ctx, router.ID, session, info.Key)
			return chosen, result, true, nil
		}
		// 同轮次：续跑，刷新轮次 TTL 后读决策缓存。
		h.routeCache.SetTurn(ctx, router.ID, session, info.Key)
	}

	// 命中校验需要运行态快照（仅 RuntimeAware 策略）：先取一次并在命中/重判两条路径复用，
	// 避免「校验取一次、重判再取一次」的双重查询。非 RuntimeAware 为 nil（不做冷却/限额校验）。
	var runtime map[uint]CandidateRuntime
	if strategyUsesRuntime(strategy) {
		runtime = h.fetchRuntime(ctx, strategy, candidates)
		if shape.TPMReserveTokens <= 0 && key != nil {
			// 与路由判定路径同一口径的 TPM 预留量：限流准入/强制共用的输入估算 + 输出预留。
			shape.TPMReserveTokens = int(h.routingTPMReserve(ctx, key, router.ID, candidates, reqBody, kind))
		}
	}
	if cached, ok := h.routeCache.Get(ctx, router.ID, session); ok {
		if c, hit := replayCachedCandidate(candidates, cached, runtime, shape.TPMReserveTokens); hit {
			// 命中刷新 TTL（空闲过期）：命中即视为一次有效使用，重写一次。
			h.routeCache.Set(ctx, router.ID, session, cached)
			return c, RouteResult{
				ProviderModelID: c.ProviderModelID,
				Cause:           "cache_replay",
				Detail:          map[string]any{"cached_candidate_key": cached},
			}, false, nil
		}
	}

	chosen, result, err = h.judgeRoute(ctx, strategy, router, candidates, shape, runtime)
	if err != nil {
		return chosen, result, true, err
	}
	h.routeCache.Set(ctx, router.ID, session, candidateKey(chosen))
	return chosen, result, true, nil
}

// judgeRoute 跑一次策略：按 selectCandidate 的兜底不变量返回候选与结果；
// 记账基础设施失败（errQuotaUnavailable）作为 error 由调用方向上传递。
// runtime 为 nil 时由本函数按策略是否需要运行态快照现取（判断路径）；调用方已持有快照
// （缓存命中校验后重判）时直接传入复用，不再重复查询。
func (h *Handler) judgeRoute(
	ctx context.Context,
	strategy Strategy,
	router *model.AIModel,
	candidates []model.Candidate,
	shape RequestShape,
	runtime map[uint]CandidateRuntime,
) (model.Candidate, RouteResult, error) {
	if runtime == nil {
		runtime = h.fetchRuntime(ctx, strategy, candidates)
	}
	return selectCandidateWithError(ctx, strategy, jsonRaw(router.RoutingStrategyArgs), RouteInput{
		ServiceModel: router,
		Candidates:   candidates,
		Request:      shape,
		Runtime:      runtime,
		Now:          autoNow(),
	}, h.strategyDeps())
}

// replayCachedCandidate 在当前候选集中按缓存候选键做线性扫描（不排序、不复制候选集）
// 找到候选并做健康校验：命中候选必须仍在当前候选集内（按 candidateKey 匹配），
// 且（runtime 非 nil 时，即 RuntimeAware 策略）不在冷却中、未超上游 RPM/TPM 限额
// （与策略路径同一口径的 runtimeLimitExceeded 判据 + 同一 TPMReserveTokens）。
// 任一校验不通过都视为失效并返回 false。
func replayCachedCandidate(
	candidates []model.Candidate,
	cached string,
	runtime map[uint]CandidateRuntime,
	tpmReserve int,
) (model.Candidate, bool) {
	if cached == "" {
		return model.Candidate{}, false
	}
	for _, c := range candidates {
		if candidateKey(c) != cached {
			continue
		}
		if runtime != nil {
			rt := runtime[c.ProviderModelID]
			if rt.Cooldown || runtimeLimitExceeded(c, rt, tpmReserve) {
				return model.Candidate{}, false
			}
		}
		logger.Debug("routing decision cache hit", "cached_candidate_key", cached)
		return c, true
	}
	return model.Candidate{}, false
}
