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

// 透传入口（Tools 与自定义 API）的共享编排模块。
// 本文件把「准入 → 凭据 → 出站 → 流式透传 → 计量 → 结算记账」收进一个实现：
// 两条入口只提供各自不同的规格字段（寻址、价目校验、结果计量），相同的失败处理、
// 计量先于写客户端、退款兜底只在这里维护一份。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/tencentcloud/aigate/internal/customusage"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/quota"
)

// 透传入口共用的对外错误文案（恒英文）。
const (
	msgUpstreamCredentialUnavailable    = "upstream credential unavailable"
	msgPassthroughUpstreamRequestFailed = "upstream request failed"
)

// passthroughMeter 从流式响应分片里提取计费数量：Feed 在每片写出前调用，
// Quantity 在流结束后按最终状态码求出本次数量。两个入口各有一个 adapter。
type passthroughMeter interface {
	Feed(chunk []byte)
	Quantity(status int) int64
}

// passthroughSpec 描述一次透传中两条入口之间的差异部分。
type passthroughSpec struct {
	// kind 是同一次准入所用的入口种类（二者均为 KindCustom）。
	kind IngressKind
	// logName 是日志消息前缀（tools / custom passthrough）。
	logName string
	// endpoint 是写入用量记录的端点值。
	endpoint string
	// method 是发往上游的 HTTP 方法。
	method string
	// credentialID 是上游凭据行 ID，0 表示不注入鉴权头。
	credentialID uint
	// stripCookie 为 true 时不在出站请求中携带客户端 Cookie。
	stripCookie bool
	// afterAdmission 在准入成功后执行（custom 的价目预检放在这里）；
	// 返回 false 表示已写出响应、调用方必须返回。
	afterAdmission func(w http.ResponseWriter, r *http.Request, key *model.APIKey, resolved *model.Resolved) bool
	// buildTarget 拼出上游目标 URL；tools 不会返回错误，custom 可能因配置损坏返回错误。
	buildTarget func(r *http.Request) (string, error)
	// newMeter 按响应构造计量适配器；返回 nil 表示本次响应不计量。
	newMeter func(resp *http.Response) passthroughMeter
}

// runPassthrough 执行一次透传请求：准入（含限流拒绝时立即退回配额）→ 入口的准入后校验 →
// 实时凭据 → 目标 URL → SSRF 出站（不跟随重定向）→ 流式透传（计量先于写客户端）→ 记账结算。
// 配额与限流句柄的退款由本模块的 defer 兜底，调用方不再重复配对。
func (h *Handler) runPassthrough(
	w http.ResponseWriter,
	r *http.Request,
	key *model.APIKey,
	resolved *model.Resolved,
	spec passthroughSpec,
	start time.Time,
) {
	r, adm, ok := h.admitAndBind(w, r, key, resolved, map[string]any{}, spec.kind)
	if !ok {
		return
	}
	defer adm.release(r.Context())

	if spec.afterAdmission != nil && !spec.afterAdmission(w, r, key, resolved) {
		return
	}

	credHeaders, ok := h.customCredentialHeaders(r.Context(), spec.credentialID)
	if !ok {
		logger.Warn(spec.logName+" upstream credential unavailable",
			"provider_model_id", resolved.ProviderModelID, "credential_id", spec.credentialID)
		h.writeIngressError(w, r, http.StatusBadGateway, msgUpstreamCredentialUnavailable)
		return
	}

	target, err := spec.buildTarget(r)
	if err != nil {
		logger.Error(spec.logName+" build target url failed",
			"error", err, "provider_model_id", resolved.ProviderModelID)
		// 上游 base URL 无法解析属于上游配置错误，按契约映射 502 而非 500。
		h.writeIngressError(w, r, http.StatusBadGateway, msgPassthroughUpstreamRequestFailed)
		return
	}
	// 请求体直接流式使用 r.Body：不读取、不套 max-request-body-mb 限制；ContentLength 原样透传
	// （-1 保持 chunked）。
	req, err := http.NewRequestWithContext(r.Context(), spec.method, target, r.Body)
	if err != nil {
		logger.Error(spec.logName+" upstream request build failed",
			"error", err, "provider_model_id", resolved.ProviderModelID)
		h.writeIngressError(w, r, http.StatusBadGateway, msgPassthroughUpstreamRequestFailed)
		return
	}
	req.ContentLength = r.ContentLength
	copyCustomRequestHeaders(req.Header, r.Header)
	if spec.stripCookie {
		req.Header.Del("Cookie")
	}
	for k, v := range credHeaders {
		req.Header.Set(k, v)
	}

	resp, err := provider.DoSSRFProtectedRequestNoRedirect(req, 0)
	if err != nil {
		logger.Error(spec.logName+" upstream request failed",
			"error", err, "provider_model_id", resolved.ProviderModelID, "method", spec.method)
		// 尚未写出任何响应字节：502 返回固定错误体。
		h.writeIngressError(w, r, http.StatusBadGateway, msgPassthroughUpstreamRequestFailed)
		return
	}
	defer resp.Body.Close()

	var meter passthroughMeter
	if spec.newMeter != nil {
		meter = spec.newMeter(resp)
	}

	copyCustomResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	bufPtr := copyBufferPool.Get().(*[]byte)
	defer copyBufferPool.Put(bufPtr)
	buf := (*bufPtr)[:copyBufferSize]
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			// 先投递计量器再写客户端：写客户端失败或中断时，已读到的结果仍能入账。
			if meter != nil {
				meter.Feed(buf[:n])
			}
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				logger.Warn(spec.logName+" response write failed",
					"error", writeErr, "provider_model_id", resolved.ProviderModelID,
					"status", resp.StatusCode, "elapsed_ms", time.Since(start).Milliseconds())
				break
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				logger.Warn(spec.logName+" upstream response read failed",
					"error", readErr, "provider_model_id", resolved.ProviderModelID,
					"status", resp.StatusCode, "elapsed_ms", time.Since(start).Milliseconds())
			}
			break
		}
	}

	var quantity int64
	if meter != nil {
		quantity = meter.Quantity(resp.StatusCode)
	}
	h.recordPassthroughUsage(r.Context(), spec.logName, spec.endpoint, key, resolved, resp.StatusCode, quantity, start)
}

// recordPassthroughUsage 结算限流租约并把配额预占交给同步记账入口（脱离请求取消，独立超时）。
// quantity 由调用方按当前入口的计量口径算出。
func (h *Handler) recordPassthroughUsage(
	ctx context.Context,
	logName, endpoint string,
	key *model.APIKey,
	resolved *model.Resolved,
	statusCode int,
	quantity int64,
	start time.Time,
) {
	if st := rateLimitStateFromContext(ctx); st != nil {
		st.settle(ctx, resolved.ProviderModelID, 0)
	}
	if h.usage == nil {
		return
	}
	entry := model.LLMUsageLog{
		APIKeyID:        key.ID,
		UserID:          key.UserID,
		GroupID:         key.GroupID,
		ProviderModelID: resolved.ProviderModelID,
		ServiceModelID:  resolved.ServiceModelID,
		Model:           resolved.ModelID,
		Provider:        resolved.Provider,
		Endpoint:        endpoint,
		StatusCode:      statusCode,
		UsageQuantity:   quantity,
		Latency:         int(time.Since(start).Milliseconds()),
		CreatedAt:       start.UTC(),
	}
	entry.SetCountTowardQuota(true)
	qs := quotaStateFromContext(ctx)
	var reservations []*quota.Reservation
	if qs != nil {
		reservations = qs.allReservations()
	}
	recordCtx, cancelRecord := context.WithTimeout(context.WithoutCancel(ctx), usageRecordTimeout)
	err := h.usage.Record(recordCtx, &entry, reservations)
	cancelRecord()
	if err != nil {
		logger.Error(logName+" usage record failed",
			"error", err, "provider_model_id", resolved.ProviderModelID,
			"api_key_id", key.ID, "status", statusCode)
		return
	}
	if qs != nil {
		qs.markSettled()
	}
}

// toolsPassthroughMeter 把 tools 的流式判定器适配成 passthroughMeter：
// 只在创建时已确认 200 且 JSON 的响应上建立，Flush 结果按判定器状态取 0 或 1。
type toolsPassthroughMeter struct {
	parser *toolsBillableParser
}

func (m *toolsPassthroughMeter) Feed(chunk []byte) { m.parser.Feed(chunk) }

func (m *toolsPassthroughMeter) Quantity(int) int64 {
	if m.parser.Billable() {
		return 1
	}
	return 0
}

// perCallMeter 适配按次计价：仅在 2xx 响应上建立，数量恒为 1。
type perCallMeter struct{}

func (perCallMeter) Feed([]byte) {}

func (perCallMeter) Quantity(int) int64 { return 1 }

// customFieldMeter 适配自定义 field 计价：流结束后一次性 Finish 取数量，
// 未命中时记录告警并返回 0（不阻断、不改写响应）。
type customFieldMeter struct {
	parser      *customusage.Parser
	route       string
	contentType string
}

func (m *customFieldMeter) Feed(chunk []byte) { m.parser.Feed(chunk) }

func (m *customFieldMeter) Quantity(status int) int64 {
	qty, found := m.parser.Finish()
	if found {
		return qty
	}
	logger.Warn("custom usage field not found",
		"route", m.route, "status", status, "content_type", m.contentType)
	return 0
}
