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

// 本文件实现批处理 API 的创建、列表、查询与取消入口，以及各端点共用的上游选择、协议守卫和出站骨架。
// 只做鉴权 → 选路 → 受限转发 → 原样回写：不落批次状态、不做配额/限流/记账/护栏。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
)

// batchUpstreamTimeout 是批次出站请求的固定超时：控制类调用沿用非流式口径，不做流式长连接。
const batchUpstreamTimeout = 60 * time.Second

// batchRouteInfo 取路由信息：model 优先取创建体顶层，再退到 ?model=；provider 取路径段。
// 两者只用于选路，绝不转发给上游。
func batchRouteInfo(r *http.Request, body map[string]any) (modelName, providerName string) {
	if v, ok := body["model"].(string); ok {
		modelName = strings.TrimSpace(v)
	}
	if modelName == "" {
		modelName = strings.TrimSpace(r.URL.Query().Get("model"))
	}
	return modelName, strings.TrimSpace(r.PathValue("provider"))
}

// resolveBatchTarget 解析上游目标、校验两套路由信息是否冲突，并在出站前施加协议守卫；
// 失败时已写出统一错误体并返回 false（设计 §6.3）。
func (h *Handler) resolveBatchTarget(
	w http.ResponseWriter,
	r *http.Request,
	key *model.APIKey,
	modelName, providerName string,
) (*model.Resolved, bool) {
	if modelName == "" && providerName == "" {
		httpx.WriteError(w, http.StatusBadRequest, msgBatchRouteRequired)
		return nil, false
	}
	var resolved *model.Resolved
	if modelName != "" {
		res, failure := h.resolveCore(r.Context(), r, key, map[string]any{"model": modelName}, KindBatch, "")
		if failure != nil {
			httpx.WriteError(w, failure.Status, failure.Message)
			return nil, false
		}
		resolved = res
		if providerName != "" && !strings.EqualFold(resolved.Provider, providerName) {
			httpx.WriteError(w, http.StatusBadRequest, msgBatchProviderMismatch)
			return nil, false
		}
	} else {
		res, err := h.resolveBatchProviderTarget(r, key, providerName)
		if err != nil {
			writeBatchTargetError(w, err)
			return nil, false
		}
		resolved = res
	}
	// 守卫只在拿到 Resolved 之后生效：选中协议必须是 OpenAI 兼容的两种对话协议之一。
	switch resolved.ModelType {
	case protocol.TypeOpenAICompletions, protocol.TypeOpenAIResponses:
	default:
		httpx.WriteError(w, http.StatusBadRequest, msgBatchUnsupportedProtocol)
		return nil, false
	}
	return resolved, true
}

// writeBatchTargetError 把 provider-only 解析失败映射为统一错误体：环/深度/策略配置
// 沿用既有 400 文案，未命中一律 400「无可用上游」，内部错误只记日志不回显细节。
func writeBatchTargetError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, model.ErrRoutingLoop):
		httpx.WriteError(w, http.StatusBadRequest, msgRoutingLoop)
	case errors.Is(err, model.ErrRoutingDepth):
		httpx.WriteError(w, http.StatusBadRequest, msgRoutingDepth)
	case errors.Is(err, errRoutingConfig):
		httpx.WriteError(w, http.StatusBadRequest, msgRoutingConfig)
	case errors.Is(err, errQuotaUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, msgQuotaUnavailable)
	case errors.Is(err, model.ErrNoUsableTarget), errors.Is(err, model.ErrCredentialUnavailable):
		httpx.WriteError(w, http.StatusBadRequest, msgBatchNoProviderTarget)
	default:
		logger.Error("batch provider target resolution failed", "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, msgInternalError)
	}
}

// resolveBatchProviderTarget 仅凭 provider 选目标（设计 §6.3 的两条实施决定）：
// 密钥可见的下游模型 ID 升序 → 每个下游内 MatchTargets 的 (priority, upstream_id) 顺序
// → 首个 Provider 相等且凭据可用的 up 行；down 候选经 resolveRouter 递归下钻。
// 可见集合由 HasAllModelsBinding / ListKeyServiceModels 与 EffectiveAllowedModelIDs
// 共同收紧，口径与 LookupServiceModel 一致，绝不绕过密钥授权全局扫描上游行。
func (h *Handler) resolveBatchProviderTarget(
	r *http.Request, key *model.APIKey, providerName string,
) (*model.Resolved, error) {
	ctx := r.Context()
	allowed, restricted, err := h.store.EffectiveAllowedModelIDs(ctx, key.UserID, key.GroupID)
	if err != nil {
		return nil, fmt.Errorf("resolve batch allowed models: %w", err)
	}
	all, err := h.store.HasAllModelsBinding(ctx, key.ID)
	if err != nil {
		return nil, fmt.Errorf("check batch all-models binding: %w", err)
	}
	var routers []model.AIModel
	if all {
		routers, err = h.store.ListServiceModels(ctx)
	} else {
		routers, err = h.store.ListKeyServiceModels(ctx, key.ID, true)
	}
	if err != nil {
		return nil, fmt.Errorf("list batch service models: %w", err)
	}
	for i := range routers {
		router := &routers[i]
		if !router.Enabled {
			continue
		}
		if restricted {
			if _, ok := allowed[router.ID]; !ok {
				continue
			}
		}
		res, rerr := h.resolveBatchProviderRouter(
			ctx, r, key, router, 0, map[uint]bool{router.ID: true}, providerName)
		if rerr == nil {
			return res, nil
		}
		if !errors.Is(rerr, model.ErrNoUsableTarget) && !errors.Is(rerr, model.ErrCredentialUnavailable) {
			return nil, rerr
		}
		logger.Warn("batch provider target has no usable candidate",
			"error", rerr, "service_model_id", router.ID, "provider", providerName)
	}
	return nil, model.ErrNoUsableTarget
}

// resolveBatchProviderRouter 按候选边顺序挑目标：up 行按 Provider 相等与凭据可用性判定，
// down 行复用 resolveRouter 递归下钻（含路由策略、环与深度守卫）；凭据不可用一律顺延。
func (h *Handler) resolveBatchProviderRouter(
	ctx context.Context,
	r *http.Request,
	key *model.APIKey,
	router *model.AIModel,
	depth int,
	path map[uint]bool,
	providerName string,
) (*model.Resolved, error) {
	ctx = withRouteGuard(ctx, path, depth)
	pool, err := h.store.MatchTargets(ctx, router.ID)
	if err != nil {
		return nil, fmt.Errorf("match batch targets: %w", err)
	}
	for _, c := range pool {
		if c.IsDownstream {
			if path[c.DownstreamID] {
				return nil, model.ErrRoutingLoop
			}
			if depth+1 > maxRoutingDepth {
				return nil, model.ErrRoutingDepth
			}
			down, derr := h.store.GetAIModelByID(ctx, c.DownstreamID)
			if derr != nil {
				return nil, fmt.Errorf("load batch downstream candidate: %w", derr)
			}
			next := make(map[uint]bool, len(path)+1)
			for id := range path {
				next[id] = true
			}
			next[down.ID] = true
			res, _, rerr := h.resolveRouter(ctx, r, key, map[string]any{}, KindBatch, "", down, depth+1, next)
			if rerr != nil {
				if errors.Is(rerr, model.ErrCredentialUnavailable) || errors.Is(rerr, model.ErrNoUsableTarget) {
					logger.Warn("batch downstream candidate unresolvable, advancing",
						"error", rerr, "service_model_id", router.ID, "downstream_id", down.ID)
					continue
				}
				return nil, rerr
			}
			if strings.EqualFold(res.Provider, providerName) {
				return res, nil
			}
			continue
		}
		if !strings.EqualFold(c.Provider, providerName) {
			continue
		}
		res, rerr := h.store.ResolveUpstreamByID(ctx, c.ProviderModelID, "")
		if rerr != nil {
			if errors.Is(rerr, model.ErrCredentialUnavailable) {
				logger.Warn("batch candidate credential unavailable, advancing",
					"error", rerr, "service_model_id", router.ID, "provider_model_id", c.ProviderModelID)
				continue
			}
			return nil, fmt.Errorf("resolve batch upstream %d: %w", c.ProviderModelID, rerr)
		}
		return res, nil
	}
	return nil, model.ErrNoUsableTarget
}

// callBatchUpstream 构造受限出站请求并原样写回上游状态码、Content-Type 与响应体；
// 任何构造/连接/读取失败都写 502，且不转发任何入站请求头（设计 §6.4、§6.5）。
func (h *Handler) callBatchUpstream(
	w http.ResponseWriter,
	r *http.Request,
	resolved *model.Resolved,
	method, upstreamURL string,
	body []byte,
) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(r.Context(), method, upstreamURL, reader)
	if err != nil {
		logger.Error("build batch upstream request failed", "error", err, "model", resolved.ModelID)
		httpx.WriteError(w, http.StatusBadGateway, msgUpstreamConnect)
		return
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if resolved.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+resolved.APIKey)
	}
	provider.ApplyCustomHeaders(req, resolved.CustomHTTPHeaders)
	if err := provider.ValidateOutboundURL(req.URL); err != nil {
		logger.Error("batch outbound url validation failed", "error", err, "model", resolved.ModelID)
		httpx.WriteError(w, http.StatusBadGateway, msgUpstreamConnect)
		return
	}
	resp, err := provider.DoSSRFProtectedRequest(req, batchUpstreamTimeout)
	if err != nil {
		logger.Error("batch upstream request error", "error", err, "model", resolved.ModelID)
		httpx.WriteError(w, http.StatusBadGateway, msgUpstreamConnect)
		return
	}
	defer resp.Body.Close()
	respBody, err := provider.ReadUpstreamBody(resp.Body)
	if err != nil {
		logger.Error("read batch upstream response failed", "error", err, "model", resolved.ModelID)
		httpx.WriteError(w, http.StatusBadGateway, msgUpstreamConnect)
		return
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)
}

// handleCreateBatch 处理 POST /v1/batches 及两套别名：删除两个选路专用键后原样转发创建体。
func (h *Handler) handleCreateBatch(w http.ResponseWriter, r *http.Request) {
	key := h.authKey(w, r)
	if key == nil {
		return
	}
	body, err := h.readRequestBody(r)
	if err != nil {
		if errors.Is(err, httpx.ErrBodyTooLarge) {
			httpx.WriteError(w, http.StatusRequestEntityTooLarge, msgBodyTooLarge)
			return
		}
		httpx.WriteError(w, http.StatusBadRequest, msgReadRequestBody)
		return
	}
	var reqBody map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	// UseNumber 保留数字字面量：重编码时不经 float64，避免大整数丢精度或 1e400 解析失败。
	dec.UseNumber()
	if err := dec.Decode(&reqBody); err != nil || reqBody == nil {
		httpx.WriteError(w, http.StatusBadRequest, msgInvalidJSON)
		return
	}
	// 与 json.Unmarshal 口径一致：拒绝尾随内容。
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		httpx.WriteError(w, http.StatusBadRequest, msgInvalidJSON)
		return
	}
	modelName, providerName := batchRouteInfo(r, reqBody)
	resolved, ok := h.resolveBatchTarget(w, r, key, modelName, providerName)
	if !ok {
		return
	}
	delete(reqBody, "model")
	delete(reqBody, "custom_llm_provider")
	outBody, err := json.Marshal(reqBody)
	if err != nil {
		logger.Error("marshal batch create body failed", "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, msgInternalError)
		return
	}
	h.callBatchUpstream(w, r, resolved, http.MethodPost, provider.BatchEndpoint(resolved.URL), outBody)
}

// handleListBatches 处理 GET /v1/batches 及两套别名：model 只取 ?model= 选路，
// 不读取客户端请求体；上游 query 只透传 after 与经校验的 limit，其余参数一律丢弃。
func (h *Handler) handleListBatches(w http.ResponseWriter, r *http.Request) {
	key := h.authKey(w, r)
	if key == nil {
		return
	}
	modelName, providerName := batchRouteInfo(r, nil)
	resolved, ok := h.resolveBatchTarget(w, r, key, modelName, providerName)
	if !ok {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, msgBatchInvalidLimit)
		return
	}
	values := make(url.Values)
	// limit 必须单值且为正整数；缺失时不下发，重复或非正数一律拒绝。
	if limits := query["limit"]; len(limits) > 0 {
		if len(limits) != 1 {
			httpx.WriteError(w, http.StatusBadRequest, msgBatchInvalidLimit)
			return
		}
		n, err := strconv.Atoi(limits[0])
		if err != nil || n <= 0 {
			httpx.WriteError(w, http.StatusBadRequest, msgBatchInvalidLimit)
			return
		}
		values.Set("limit", strconv.Itoa(n))
	}
	// after 允许特殊字符，取值后由 url.Values.Encode 统一编码。
	if after := query["after"]; len(after) > 0 {
		values.Set("after", after[0])
	}
	upstreamURL := provider.BatchEndpoint(resolved.URL)
	if encoded := values.Encode(); encoded != "" {
		upstreamURL += "?" + encoded
	}
	h.callBatchUpstream(w, r, resolved, http.MethodGet, upstreamURL, nil)
}

// handleRetrieveBatch 处理 GET /v1/batches/{batch_id} 及两套别名：批次 ID 转义后作为
// 单段路径转发；model 只取 ?model= 选路，不读取客户端请求体、不透传查询参数。
func (h *Handler) handleRetrieveBatch(w http.ResponseWriter, r *http.Request) {
	key := h.authKey(w, r)
	if key == nil {
		return
	}
	modelName, providerName := batchRouteInfo(r, nil)
	resolved, ok := h.resolveBatchTarget(w, r, key, modelName, providerName)
	if !ok {
		return
	}
	batchID := r.PathValue("batch_id")
	if batchID == "" {
		httpx.WriteError(w, http.StatusBadRequest, msgBatchRouteRequired)
		return
	}
	h.callBatchUpstream(w, r, resolved, http.MethodGet,
		provider.BatchEndpoint(resolved.URL)+"/"+url.PathEscape(batchID), nil)
}

// handleCancelBatch 处理 POST /v1/batches/{batch_id}/cancel 及两套别名：批次 ID 转义后
// 追加 /cancel 转发；客户端请求体既不读取也不转发，出站 body 恒为 nil。
func (h *Handler) handleCancelBatch(w http.ResponseWriter, r *http.Request) {
	key := h.authKey(w, r)
	if key == nil {
		return
	}
	modelName, providerName := batchRouteInfo(r, nil)
	resolved, ok := h.resolveBatchTarget(w, r, key, modelName, providerName)
	if !ok {
		return
	}
	batchID := r.PathValue("batch_id")
	if batchID == "" {
		httpx.WriteError(w, http.StatusBadRequest, msgBatchRouteRequired)
		return
	}
	h.callBatchUpstream(w, r, resolved, http.MethodPost,
		provider.BatchEndpoint(resolved.URL)+"/"+url.PathEscape(batchID)+"/cancel", nil)
}
