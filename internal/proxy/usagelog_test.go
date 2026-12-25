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

package proxy_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/billing"
	"aigate/internal/metrics"
	"aigate/internal/model"
	"aigate/internal/proxy"
)

// metricsTokenCall / metricsCostCall / metricsUpstreamCall 记录一次观测的参数。
type metricsTokenCall struct {
	endpoint, model string
	input, output   int64
}

type metricsCostCall struct {
	endpoint, model string
	nanos           int64
}

type metricsUpstreamCall struct {
	providerModel, outcome, latencyKind string
	duration                            time.Duration
}

// recordingMetricsObserver 是 metrics.Observer 的桩：只记录调用，不做任何 I/O。
type recordingMetricsObserver struct {
	mu        sync.Mutex
	tokens    []metricsTokenCall
	costs     []metricsCostCall
	upstreams []metricsUpstreamCall
}

var _ metrics.Observer = (*recordingMetricsObserver)(nil)

func (o *recordingMetricsObserver) ObserveRequest(string, int, time.Duration) {}

func (o *recordingMetricsObserver) ObserveTokens(endpoint, model string, input, output int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tokens = append(o.tokens, metricsTokenCall{endpoint: endpoint, model: model, input: input, output: output})
}

func (o *recordingMetricsObserver) ObserveCost(endpoint, model string, nanos int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.costs = append(o.costs, metricsCostCall{endpoint: endpoint, model: model, nanos: nanos})
}

func (o *recordingMetricsObserver) ObserveUpstream(providerModel, outcome, latencyKind string, d time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.upstreams = append(o.upstreams, metricsUpstreamCall{
		providerModel: providerModel, outcome: outcome, latencyKind: latencyKind, duration: d,
	})
}

func (o *recordingMetricsObserver) snapshot() ([]metricsTokenCall, []metricsCostCall, []metricsUpstreamCall) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]metricsTokenCall(nil), o.tokens...),
		append([]metricsCostCall(nil), o.costs...),
		append([]metricsUpstreamCall(nil), o.upstreams...)
}

// TestUsageWriterObservesTokensAndCost 钉住消费侧观测：计价后观测，且标签用下游对外名。
func TestUsageWriterObservesTokensAndCost(t *testing.T) {
	store, _ := newTestStore(t)
	fake := &recordingMetricsObserver{}
	w := proxy.NewUsageWriter(store, 8, billing.NewEngine(okSource{}, time.UTC))
	w.SetObserver(fake)
	w.Start()
	entry := model.LLMUsageLog{
		ProviderModelID:  7,
		Endpoint:         "/v1/chat/completions",
		ServiceModelName: "svc-downstream",
		PromptTokens:     11,
		CompletionTokens: 22,
		TotalTokens:      33,
		CreatedAt:        time.Now().UTC(),
	}
	w.Submit(entry)
	w.Stop(context.Background())

	logs, _, err := store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("logs = %+v err=%v", logs, err)
	}
	tokens, costs, _ := fake.snapshot()
	wantToken := metricsTokenCall{endpoint: entry.Endpoint, model: entry.ServiceModelName, input: 11, output: 22}
	if len(tokens) != 1 || tokens[0] != wantToken {
		t.Fatalf("ObserveTokens = %+v, want [%+v]", tokens, wantToken)
	}
	wantCost := metricsCostCall{endpoint: entry.Endpoint, model: entry.ServiceModelName, nanos: logs[0].CostPlatformNanos}
	if len(costs) != 1 || costs[0] != wantCost {
		t.Fatalf("ObserveCost = %+v, want [%+v]", costs, wantCost)
	}
	if logs[0].CostPlatformNanos <= 0 {
		t.Fatalf("cost must be positive after billing, got %d", logs[0].CostPlatformNanos)
	}
}

// TestUsageWriterObservesNegativeValuesClamped 钉住负值夹到 0：
// client_golang 的 Counter.Add 收到负值会 panic，价目纠错可能产出负的 token / 金额。
func TestUsageWriterObservesNegativeValuesClamped(t *testing.T) {
	t.Run("fake observer", func(t *testing.T) {
		store, _ := newTestStore(t)
		fake := &recordingMetricsObserver{}
		w := proxy.NewUsageWriter(store, 8, nil)
		w.SetObserver(fake)
		w.Start()
		w.Submit(model.LLMUsageLog{
			Endpoint:          "/v1/chat/completions",
			ServiceModelName:  "svc-downstream",
			PromptTokens:      -3,
			CompletionTokens:  -5,
			CostPlatformNanos: -7,
		})
		w.Stop(context.Background())

		tokens, costs, _ := fake.snapshot()
		if len(tokens) != 1 || tokens[0].input != 0 || tokens[0].output != 0 {
			t.Fatalf("ObserveTokens = %+v, want one call with 0/0", tokens)
		}
		if len(costs) != 1 || costs[0].nanos != 0 {
			t.Fatalf("ObserveCost = %+v, want one call with 0", costs)
		}
	})

	t.Run("real collector does not panic", func(t *testing.T) {
		store, _ := newTestStore(t)
		w := proxy.NewUsageWriter(store, 8, nil)
		w.SetObserver(metrics.NewCollector())
		w.Start()
		w.Submit(model.LLMUsageLog{
			PromptTokens: -3, CompletionTokens: -5, CostPlatformNanos: -7,
		})
		w.Stop(context.Background())
	})
}

// TestDecisionCallLogsServiceModelID 钉住决策模型内部调用的记账归属：
// 上游维度记决策模型自己（provider_model_id），归属维度记本次请求命中的下游名
// （service_model_id），且 CountTowardQuota=false 口径不变。
func TestDecisionCallLogsServiceModelID(t *testing.T) {
	a := newAutoEnv(t, nil)
	decider := a.mustCreateDecisionModel(t, "decider")
	cheap := a.mustCreateChatModel(t, "cheap-model")
	strong := a.mustCreateChatModel(t, "chosen-model")
	svc := a.mustCreateService(t, "svc", decider.ID)
	a.addTarget(t, svc, cheap.ID, 0)
	a.addTarget(t, svc, strong.ID, 1)
	_, token := a.bindKey(t, svc.ID)

	resp := a.postChat(t, token, strings.Replace(multiTurnBody, "%s", "svc", 1), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat status = %d, want 200", resp.StatusCode)
	}
	_ = readBody(t, resp)
	a.stopUsage()

	db := openReadDB(t, a.dsn)
	var rows []model.LLMUsageLog
	if err := db.Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("list usage logs: %v", err)
	}
	var decisionRows []model.LLMUsageLog
	for _, r := range rows {
		if !r.CountsTowardQuota() {
			decisionRows = append(decisionRows, r)
		}
	}
	if len(decisionRows) != 1 {
		t.Fatalf("non-counted rows = %d, want 1 (the decision call)", len(decisionRows))
	}
	row := decisionRows[0]
	if row.ServiceModelID != svc.ID {
		t.Fatalf("decision row service_model_id = %d, want %d (attributed to the downstream name)",
			row.ServiceModelID, svc.ID)
	}
	if row.ProviderModelID != decider.ID {
		t.Fatalf("decision row provider_model_id = %d, want %d (the decision upstream model)",
			row.ProviderModelID, decider.ID)
	}

	// 普通转发行两个维度都在：上游是选中的候选，下游是请求命中的名字。
	var forwarded []model.LLMUsageLog
	for _, r := range rows {
		if r.CountsTowardQuota() {
			forwarded = append(forwarded, r)
		}
	}
	if len(forwarded) != 1 {
		t.Fatalf("counted rows = %d, want 1 (the forwarded request)", len(forwarded))
	}
	if got := forwarded[0]; got.ServiceModelID != svc.ID ||
		(got.ProviderModelID != strong.ID && got.ProviderModelID != cheap.ID) {
		t.Fatalf("forwarded row dimensions = %d/%d, want service=%d provider in {%d,%d}",
			got.ProviderModelID, got.ServiceModelID, svc.ID, cheap.ID, strong.ID)
	}
}

// TestUsageWriter_DroppedCountsOverflow 覆盖有界队列满且无消费者时的丢弃计数：
// buffer=1 时第一条入队，后续两条直接丢弃。
func TestUsageWriter_DroppedCountsOverflow(t *testing.T) {
	store, _ := newTestStore(t)

	w := proxy.NewUsageWriter(store, 1, nil)
	// 故意不调用 Start：没有消费者，队列容量恒为 1。
	for i := 0; i < 3; i++ {
		w.Submit(model.LLMUsageLog{TotalTokens: 1, StatusCode: 200})
	}
	if got := w.Dropped(); got < 2 {
		t.Fatalf("Dropped() = %d, want >= 2", got)
	}
}

// TestUsageWriter_StartStopFlushesQueue 覆盖 Start 消费 + Stop 排空后记录落库：
// 表侧断言 llm_usage_logs 逐条落库、daily_usage_summaries 聚合累计。
func TestUsageWriter_StartStopFlushesQueue(t *testing.T) {
	store, dsn := newTestStore(t)
	read := openReadDB(t, dsn)

	w := proxy.NewUsageWriter(store, 8, nil)
	w.Start()
	for i := 0; i < 3; i++ {
		w.Submit(model.LLMUsageLog{
			APIKeyID:         7,
			UserID:           11,
			GroupID:          3,
			ProviderModelID:  42,
			ServiceModelID:   43,
			Model:            "mock-a",
			Provider:         "mock-provider",
			PromptTokens:     10,
			CompletionTokens: 5,
			TotalTokens:      15,
			StatusCode:       200,
		})
	}
	w.Stop(context.Background())

	if got := w.Dropped(); got != 0 {
		t.Fatalf("Dropped() = %d, want 0 (consumer running)", got)
	}

	if n := countRows(t, read, &model.LLMUsageLog{}); n != 3 {
		t.Fatalf("llm_usage_logs rows = %d, want 3", n)
	}
	if n := countRows(t, read, &model.DailyUsageSummary{}); n != 1 {
		t.Fatalf("daily_usage_summaries rows = %d, want 1 (aggregated by date/user/key/model)", n)
	}

	var summary model.DailyUsageSummary
	if err := read.First(&summary).Error; err != nil {
		t.Fatalf("load daily summary: %v", err)
	}
	if summary.UserID != 11 || summary.APIKeyID != 7 ||
		summary.ProviderModelID != 42 || summary.ServiceModelID != 43 {
		t.Fatalf("daily summary identity = %+v, want user=11 key=7 provider=42 service=43", summary)
	}
	if summary.PromptTokens != 30 || summary.CompletionTokens != 15 || summary.TotalTokens != 45 {
		t.Fatalf("daily summary tokens = %+v, want prompt=30 completion=15 total=45", summary)
	}
	if summary.RequestCount != 3 {
		t.Fatalf("daily summary request_count = %d, want 3", summary.RequestCount)
	}
}

// TestUsageWriter_SubmitAfterStopDoesNotPanic 覆盖停机后的 Submit：
// 不得 panic（send on closed channel），并计入丢弃；重复 Stop 也不 panic。
func TestUsageWriter_SubmitAfterStopDoesNotPanic(t *testing.T) {
	store, _ := newTestStore(t)

	w := proxy.NewUsageWriter(store, 4, nil)
	w.Start()
	w.Stop(context.Background())

	before := w.Dropped()
	for i := 0; i < 2; i++ {
		w.Submit(model.LLMUsageLog{TotalTokens: 1})
	}
	if got := w.Dropped() - before; got != 2 {
		t.Fatalf("dropped after stop = %d, want 2", got)
	}
	w.Stop(context.Background()) // 重复 Stop：空操作
}

// ---------------------------------------------------------------------------
// 计价：消费侧把一笔请求折算成两个金额列
// ---------------------------------------------------------------------------

// okSource 让 Engine 计价成功：CNY 模型、一条已生效的空闲价目、同币种无需汇率。
type okSource struct{}

func (okSource) Model(context.Context, uint) (billing.ModelInfo, error) {
	return billing.ModelInfo{Currency: "CNY", UseUpstreamCost: true}, nil
}

func (okSource) Prices(_ context.Context, _ uint) ([]billing.DatedPrice, error) {
	return []billing.DatedPrice{{ID: 1, EffectiveAt: time.Now().Add(-time.Hour), Currency: "CNY",
		Base: billing.BasePrice{Output: 4_000_000_000}}}, nil
}

func (okSource) Rate(context.Context, string, string) ([]billing.DatedRate, error) { return nil, nil }

func (okSource) Calendar(context.Context, time.Time, time.Time) (billing.Calendar, error) {
	return billing.NewCalendar(nil), nil
}

func (okSource) PlatformCurrency(context.Context) (string, error) { return "CNY", nil }

// brokenSource 让 Engine 计价失败：没有任何生效价目。
type brokenSource struct{ okSource }

func (brokenSource) Prices(context.Context, uint) ([]billing.DatedPrice, error) { return nil, nil }

// missingRateSource 只缺汇率：模型币种 USD、平台 CNY 且无汇率，引擎仍返回模型币种金额。
// missingRateSource 让 Engine 在折算时缺汇率：金额币种是 USD，平台结算币种是 CNY，
// 且不提供任何 USD->CNY 汇率。
//
// 金额币种取**价目快照**的币种（不是模型币种），因此这里必须把快照也配成 USD；
// 只改 Model() 的币种不会生效——快照币种优先，模型币种只在快照没带币种时兜底。
type missingRateSource struct{ okSource }

func (missingRateSource) Model(context.Context, uint) (billing.ModelInfo, error) {
	return billing.ModelInfo{Currency: "USD", UseUpstreamCost: true}, nil
}

func (missingRateSource) Prices(context.Context, uint) ([]billing.DatedPrice, error) {
	return []billing.DatedPrice{{ID: 1, EffectiveAt: time.Now().Add(-time.Hour), Currency: "USD",
		Base: billing.BasePrice{Output: 4_000_000_000}}}, nil
}

func TestUsageWriter_StoresTwoCostColumns(t *testing.T) {
	store, dsn := newTestStore(t)
	w := proxy.NewUsageWriter(store, 8, billing.NewEngine(okSource{}, time.UTC))
	w.Start()
	// 1000 输出 token × 4 元/百万 = 0.004 元 = 4_000_000 纳元
	w.Submit(model.LLMUsageLog{UserID: 1, ProviderModelID: 7, CompletionTokens: 1000, TotalTokens: 1000, CreatedAt: time.Now().UTC()})
	w.Stop(context.Background())
	logs, _, err := store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("logs = %+v err=%v", logs, err)
	}
	row := logs[0]
	if row.CostVendorNanos != 4_000_000 || row.CostPlatformNanos != 4_000_000 {
		t.Fatalf("costs = %+v, want 4000000/4000000", row)
	}
	if row.PricingSource != model.PricingSourceComputed || row.PricingPeriod != "" ||
		row.PriceID != 1 || row.FXRateMicros != billing.SameCurrencyRate {
		t.Fatalf("pricing metadata = %+v, want computed/price=1/period=''/fx=1e6", row)
	}
	// 日聚合与明细同口径累加。
	var summary model.DailyUsageSummary
	read := openReadDB(t, dsn)
	if err := read.First(&summary).Error; err != nil {
		t.Fatalf("load daily summary: %v", err)
	}
	if summary.CostVendorNanos != 4_000_000 || summary.CostPlatformNanos != 4_000_000 || summary.Currency != "CNY" {
		t.Fatalf("daily summary cost = %+v, want 4000000/4000000 CNY", summary)
	}
}

func TestUsageWriter_BillingErrorStillWritesRow(t *testing.T) {
	store, _ := newTestStore(t)
	w := proxy.NewUsageWriter(store, 8, billing.NewEngine(brokenSource{}, time.UTC))
	w.Start()
	w.Submit(model.LLMUsageLog{UserID: 1, ProviderModelID: 7, TotalTokens: 10, CreatedAt: time.Now().UTC()})
	w.Stop(context.Background())
	logs, _, err := store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("row must survive billing failure: %+v err=%v", logs, err)
	}
	if logs[0].CostVendorNanos != 0 || logs[0].CostPlatformNanos != 0 {
		t.Fatalf("costs must be zero on failure: %+v", logs[0])
	}
	if logs[0].PricingSource != "" || logs[0].PriceID != 0 || logs[0].PricingPeriod != "" || logs[0].FXRateMicros != 0 {
		t.Fatalf("pricing metadata must be zero on failure: %+v", logs[0])
	}
}

// TestUsageWriter_MissingRateKeepsVendorCost 覆盖「仅缺汇率」：模型币种金额照常落库，
// 平台币种金额记 0，绝不因为折算失败就把整行金额清零。
func TestUsageWriter_MissingRateKeepsVendorCost(t *testing.T) {
	store, _ := newTestStore(t)
	w := proxy.NewUsageWriter(store, 8, billing.NewEngine(missingRateSource{}, time.UTC))
	w.Start()
	w.Submit(model.LLMUsageLog{UserID: 1, ProviderModelID: 7, CompletionTokens: 1000, TotalTokens: 1000, CreatedAt: time.Now().UTC()})
	w.Stop(context.Background())
	logs, _, err := store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("logs = %+v err=%v", logs, err)
	}
	if logs[0].CostVendorNanos != 4_000_000 || logs[0].CostPlatformNanos != 0 {
		t.Fatalf("costs = %+v, want vendor=4000000 platform=0", logs[0])
	}
	if logs[0].PricingSource != model.PricingSourceComputed || logs[0].PriceID != 1 ||
		logs[0].FXRateMicros != 0 || logs[0].PricingPeriod != "" {
		t.Fatalf("pricing metadata = %+v, want computed/price=1/fx=0/period=''", logs[0])
	}
}

// TestUsageWriter_ReportedCostPreferred 覆盖上游自报优先：自报 0.5 单位 = 500000000 纳元，
// 不得被空闲价目自算的 4000 覆盖。
func TestUsageWriter_ReportedCostPreferred(t *testing.T) {
	store, _ := newTestStore(t)
	w := proxy.NewUsageWriter(store, 8, billing.NewEngine(okSource{}, time.UTC))
	w.Start()
	reported := 0.5
	w.Submit(model.LLMUsageLog{UserID: 1, ProviderModelID: 7, CompletionTokens: 1000, TotalTokens: 1000,
		ReportedCost: &reported, CreatedAt: time.Now().UTC()})
	w.Stop(context.Background())
	logs, _, err := store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("logs = %+v err=%v", logs, err)
	}
	if logs[0].CostVendorNanos != 500_000_000 || logs[0].CostPlatformNanos != 500_000_000 {
		t.Fatalf("costs = %+v, want 500000000/500000000 from upstream report", logs[0])
	}
	if logs[0].PricingSource != model.PricingSourceUpstream || logs[0].PricingPeriod != "" ||
		logs[0].PriceID != 1 || logs[0].FXRateMicros != billing.SameCurrencyRate {
		t.Fatalf("pricing metadata = %+v, want upstream/price=1/period=''/fx=1e6", logs[0])
	}
}

// TestUsageWriter_NilBillerSkipsPricing 覆盖未装配计价：行照常落库、金额保持 0。
func TestUsageWriter_NilBillerSkipsPricing(t *testing.T) {
	store, _ := newTestStore(t)
	w := proxy.NewUsageWriter(store, 8, nil)
	w.Start()
	w.Submit(model.LLMUsageLog{UserID: 1, ProviderModelID: 7, TotalTokens: 10, CreatedAt: time.Now().UTC()})
	w.Stop(context.Background())
	logs, _, err := store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("logs = %+v err=%v", logs, err)
	}
	if logs[0].CostVendorNanos != 0 || logs[0].CostPlatformNanos != 0 || logs[0].Currency != "" {
		t.Fatalf("costs = %+v, want all zero without biller", logs[0])
	}
	if logs[0].PricingSource != "" || logs[0].PriceID != 0 || logs[0].FXRateMicros != 0 {
		t.Fatalf("pricing metadata must stay zero without biller: %+v", logs[0])
	}
}

// peakSource 启用峰谷定价：工作日 09:00–12:00（UTC）为高峰，其余为空闲。
type peakSource struct{}

func (peakSource) Model(context.Context, uint) (billing.ModelInfo, error) {
	return billing.ModelInfo{Currency: "CNY", EnablePeak: true}, nil
}

func (peakSource) Prices(context.Context, uint) ([]billing.DatedPrice, error) {
	sched, _ := billing.ParsePeakSchedule(
		`{"timezone":"UTC","windows":[{"days":[1,2,3,4,5],"start":"09:00","end":"12:00"}]}`)
	return []billing.DatedPrice{{ID: 9, EffectiveAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Currency: "CNY",
		Schedule: sched,
		Base:     billing.BasePrice{Output: 4_000_000_000},
		Rates: []billing.Rate{{
			Component: billing.ComponentOutput, Period: "peak", AmountNanos: 8_000_000_000,
		}}}}, nil
}

func (peakSource) Rate(context.Context, string, string) ([]billing.DatedRate, error) { return nil, nil }

func (peakSource) Calendar(context.Context, time.Time, time.Time) (billing.Calendar, error) {
	return billing.NewCalendar(nil), nil
}

func (peakSource) PlatformCurrency(context.Context) (string, error) { return "CNY", nil }

// TestUsageWriter_PricingPeriodPersisted 覆盖启用峰谷时把实际时段（peak/offpeak）落库。
func TestUsageWriter_PricingPeriodPersisted(t *testing.T) {
	store, _ := newTestStore(t)
	w := proxy.NewUsageWriter(store, 8, billing.NewEngine(peakSource{}, time.UTC))
	w.Start()
	// 2026-11-23 周一 10:00 UTC → 高峰；2026-11-21 周六 03:00 UTC → 空闲。
	peakAt := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	offAt := time.Date(2026, 11, 21, 3, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{peakAt, offAt} {
		w.Submit(model.LLMUsageLog{UserID: 1, ProviderModelID: 7, CompletionTokens: 1000, TotalTokens: 1000, CreatedAt: at})
	}
	w.Stop(context.Background())
	logs, _, err := store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 10)
	if err != nil || len(logs) != 2 {
		t.Fatalf("logs = %+v err=%v", logs, err)
	}
	byPeriod := map[string]model.LLMUsageLog{}
	for _, row := range logs {
		byPeriod[row.PricingPeriod] = row
	}
	peak, ok := byPeriod[model.PricingPeriodPeak]
	if !ok || peak.CostVendorNanos != 8_000_000 || peak.PriceID != 9 ||
		peak.PricingSource != model.PricingSourceComputed || peak.FXRateMicros != billing.SameCurrencyRate {
		t.Fatalf("peak row = %+v, want period=peak cost=8000000 price=9 computed fx=1e6", peak)
	}
	offpeak, ok := byPeriod[model.PricingPeriodOffpeak]
	if !ok || offpeak.CostVendorNanos != 4_000_000 || offpeak.PriceID != 9 ||
		offpeak.PricingSource != model.PricingSourceComputed || offpeak.FXRateMicros != billing.SameCurrencyRate {
		t.Fatalf("offpeak row = %+v, want period=offpeak cost=4000000 price=9 computed fx=1e6", offpeak)
	}
}

// TestUsageLog_TransportFieldsNotPersisted 覆盖 gorm:"-" 传输字段不进库：
// 落库后回读，ReportedCost 必须为空（否则上游自报成本会随每次读行重现）。
func TestUsageLog_TransportFieldsNotPersisted(t *testing.T) {
	store, dsn := newTestStore(t)
	reported := 1.25
	entry := model.LLMUsageLog{UserID: 1, ProviderModelID: 7, TotalTokens: 1, CreatedAt: time.Now().UTC(),
		ReportedCost: &reported, Currency: "CNY", ServiceModelName: "svc-downstream"}
	if err := store.InsertUsageLog(context.Background(), &entry); err != nil {
		t.Fatalf("insert usage log: %v", err)
	}
	read := openReadDB(t, dsn)
	var row model.LLMUsageLog
	if err := read.Order("id DESC").First(&row).Error; err != nil {
		t.Fatalf("load usage log: %v", err)
	}
	if row.ReportedCost != nil || row.Currency != "" || row.ServiceModelName != "" {
		t.Fatalf("transport fields leaked into database: %+v", row)
	}
	// 表结构里也不得出现这些传输字段对应的列。
	if read.Migrator().HasColumn(&model.LLMUsageLog{}, "reported_cost") ||
		read.Migrator().HasColumn(&model.LLMUsageLog{}, "currency") ||
		read.Migrator().HasColumn(&model.LLMUsageLog{}, "service_model_name") {
		t.Fatalf("transport fields must not be columns of llm_usage_logs")
	}
}

// ---------------------------------------------------------------------------
// 派生日表写入：成功/失败/不计配额/明细写入失败
// ---------------------------------------------------------------------------

// TestUsageWriter_WritesDailyStats 覆盖 UsageWriter 消费明细后的派生表写入：
// 成功请求四表各一行；失败且 usage=nil 请求四表计 failure 且 errors 有行；
// 不计配额条目（SetCountTowardQuota(false)）不写任何新表；明细插入失败时不写新表。
func TestUsageWriter_WritesDailyStats(t *testing.T) {
	at := time.Date(2026, 3, 15, 8, 30, 0, 0, time.UTC)
	wantDate := model.LocalDate(at)

	t.Run("success writes four tables", func(t *testing.T) {
		store, dsn := newTestStore(t)
		read := openReadDB(t, dsn)

		w := proxy.NewUsageWriter(store, 8, nil)
		w.Start()
		w.Submit(model.LLMUsageLog{
			APIKeyID: 7, UserID: 11, GroupID: 3,
			ProviderModelID: 42, ServiceModelID: 43,
			Model: "mock-a", Provider: "mock-provider",
			Endpoint:               "/v1/chat/completions",
			PromptTokens:           10,
			CompletionTokens:       5,
			TotalTokens:            15,
			PromptCacheReadTokens:  2,
			PromptCacheWriteTokens: 3,
			Latency:                120,
			StatusCode:             http.StatusOK,
			CreatedAt:              at,
		})
		w.Stop(context.Background())

		for name, dest := range map[string]any{
			"daily_usage_models": &model.DailyUsageModel{},
			"daily_usage_keys":   &model.DailyUsageKey{},
			"daily_usage_users":  &model.DailyUsageUser{},
			"daily_usage_groups": &model.DailyUsageGroup{},
		} {
			if n := countRows(t, read, dest); n != 1 {
				t.Fatalf("%s rows = %d, want 1", name, n)
			}
		}
		if n := countRows(t, read, &model.DailyUsageError{}); n != 0 {
			t.Fatalf("daily_usage_errors rows = %d, want 0", n)
		}
		if n := countRows(t, read, &model.DailyUsageSummary{}); n != 1 {
			t.Fatalf("daily_usage_summaries rows = %d, want 1 (legacy behavior preserved)", n)
		}

		var m model.DailyUsageModel
		if err := read.First(&m).Error; err != nil {
			t.Fatalf("load model row: %v", err)
		}
		if !m.Date.Equal(wantDate) || m.ProviderModelID != 42 || m.ServiceModelID != 43 ||
			m.Endpoint != "/v1/chat/completions" {
			t.Fatalf("model identity = %+v", m)
		}
		if m.RequestCount != 1 || m.SuccessCount != 1 || m.FailureCount != 0 ||
			m.PromptTokens != 10 || m.CompletionTokens != 5 || m.TotalTokens != 15 ||
			m.PromptCacheReadTokens != 2 || m.PromptCacheWriteTokens != 3 ||
			m.LatencySumMS != 120 || m.TimedRequests != 1 {
			t.Fatalf("model metrics = %+v", m)
		}

		var k model.DailyUsageKey
		if err := read.First(&k).Error; err != nil {
			t.Fatalf("load key row: %v", err)
		}
		if k.APIKeyID != 7 || k.Endpoint != "/v1/chat/completions" || k.RequestCount != 1 ||
			k.SuccessCount != 1 || k.TotalTokens != 15 || k.LatencySumMS != 120 || k.TimedRequests != 1 {
			t.Fatalf("key row = %+v", k)
		}

		var u model.DailyUsageUser
		if err := read.First(&u).Error; err != nil {
			t.Fatalf("load user row: %v", err)
		}
		if u.UserID != 11 || u.Endpoint != "/v1/chat/completions" || u.RequestCount != 1 ||
			u.SuccessCount != 1 || u.TotalTokens != 15 {
			t.Fatalf("user row = %+v", u)
		}

		var g model.DailyUsageGroup
		if err := read.First(&g).Error; err != nil {
			t.Fatalf("load group row: %v", err)
		}
		if g.GroupID != 3 || g.Endpoint != "/v1/chat/completions" || g.RequestCount != 1 ||
			g.SuccessCount != 1 || g.TotalTokens != 15 {
			t.Fatalf("group row = %+v", g)
		}
	})

	t.Run("failure with nil usage counts failure and records error", func(t *testing.T) {
		store, dsn := newTestStore(t)
		read := openReadDB(t, dsn)

		w := proxy.NewUsageWriter(store, 8, nil)
		w.Start()
		w.Submit(model.LLMUsageLog{
			APIKeyID: 7, UserID: 11, GroupID: 3,
			ProviderModelID: 42, ServiceModelID: 43,
			Endpoint:   "/v1/rerank",
			StatusCode: http.StatusBadGateway,
			CreatedAt:  at,
		})
		w.Stop(context.Background())

		for name, dest := range map[string]any{
			"daily_usage_models": &model.DailyUsageModel{},
			"daily_usage_keys":   &model.DailyUsageKey{},
			"daily_usage_users":  &model.DailyUsageUser{},
			"daily_usage_groups": &model.DailyUsageGroup{},
		} {
			if n := countRows(t, read, dest); n != 1 {
				t.Fatalf("%s rows = %d, want 1", name, n)
			}
		}
		var m model.DailyUsageModel
		if err := read.First(&m).Error; err != nil {
			t.Fatalf("load model row: %v", err)
		}
		if m.RequestCount != 1 || m.SuccessCount != 0 || m.FailureCount != 1 ||
			m.TotalTokens != 0 || m.Endpoint != "/v1/rerank" {
			t.Fatalf("failure model row = %+v", m)
		}

		var e model.DailyUsageError
		if err := read.First(&e).Error; err != nil {
			t.Fatalf("load error row: %v", err)
		}
		if !e.Date.Equal(wantDate) || e.Endpoint != "/v1/rerank" ||
			e.StatusCode != http.StatusBadGateway || e.RequestCount != 1 {
			t.Fatalf("error row = %+v", e)
		}
		// 0 token 请求不写旧日汇总表，但已写入派生表。
		if n := countRows(t, read, &model.DailyUsageSummary{}); n != 0 {
			t.Fatalf("daily_usage_summaries rows = %d, want 0 for zero-token failure", n)
		}
	})

	t.Run("non-quota entry writes no derived tables", func(t *testing.T) {
		store, dsn := newTestStore(t)
		read := openReadDB(t, dsn)

		entry := model.LLMUsageLog{
			APIKeyID: 7, UserID: 11, GroupID: 3,
			ProviderModelID: 42, ServiceModelID: 43,
			Endpoint:    "/v1/chat/completions",
			TotalTokens: 10,
			StatusCode:  http.StatusOK,
			CreatedAt:   at,
		}
		entry.SetCountTowardQuota(false)

		w := proxy.NewUsageWriter(store, 8, nil)
		w.Start()
		w.Submit(entry)
		w.Stop(context.Background())

		if n := countRows(t, read, &model.LLMUsageLog{}); n != 1 {
			t.Fatalf("llm_usage_logs rows = %d, want 1 (detail always inserted)", n)
		}
		for name, dest := range map[string]any{
			"daily_usage_models":    &model.DailyUsageModel{},
			"daily_usage_keys":      &model.DailyUsageKey{},
			"daily_usage_users":     &model.DailyUsageUser{},
			"daily_usage_groups":    &model.DailyUsageGroup{},
			"daily_usage_errors":    &model.DailyUsageError{},
			"daily_usage_summaries": &model.DailyUsageSummary{},
		} {
			if n := countRows(t, read, dest); n != 0 {
				t.Fatalf("%s rows = %d, want 0 for non-quota entry", name, n)
			}
		}
	})

	t.Run("detail insert failure skips derived stats but keeps legacy summary", func(t *testing.T) {
		store, dsn := newTestStore(t)
		read := openReadDB(t, dsn)
		if err := read.Migrator().DropTable(&model.LLMUsageLog{}); err != nil {
			t.Fatalf("drop llm_usage_logs: %v", err)
		}

		w := proxy.NewUsageWriter(store, 8, nil)
		w.Start()
		w.Submit(model.LLMUsageLog{
			APIKeyID: 7, UserID: 11, GroupID: 3,
			ProviderModelID: 42, ServiceModelID: 43,
			Endpoint:    "/v1/chat/completions",
			TotalTokens: 15,
			StatusCode:  http.StatusOK,
			CreatedAt:   at,
		})
		w.Stop(context.Background())

		for name, dest := range map[string]any{
			"daily_usage_models": &model.DailyUsageModel{},
			"daily_usage_keys":   &model.DailyUsageKey{},
			"daily_usage_users":  &model.DailyUsageUser{},
			"daily_usage_groups": &model.DailyUsageGroup{},
			"daily_usage_errors": &model.DailyUsageError{},
		} {
			if n := countRows(t, read, dest); n != 0 {
				t.Fatalf("%s rows = %d, want 0 when detail insert fails", name, n)
			}
		}
		if n := countRows(t, read, &model.DailyUsageSummary{}); n != 1 {
			t.Fatalf("daily_usage_summaries rows = %d, want 1 (legacy summary still attempted)", n)
		}
	})
}

// assertLatestUsageEndpoint 排空用量队列后断言最新一条用量明细的 endpoint。
func assertLatestUsageEndpoint(t *testing.T, e *env, want string) {
	t.Helper()
	e.stopUsage()
	row := latestUsageLog(t, openReadDB(t, e.dsn))
	if row.Endpoint != want {
		t.Fatalf("usage log endpoint = %q, want %q", row.Endpoint, want)
	}
}

// TestEndpointIngressRecordsEndpoint 覆盖所有数据面入口把端点写入明细行，含别名归一与 responses 后台路径。
func TestEndpointIngressRecordsEndpoint(t *testing.T) {
	t.Run("/v1/chat/completions", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, responsesOKChatBody))
		m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		resp := e.postChat(t, token, reqWithModel("mock-a"), nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		assertLatestUsageEndpoint(t, e, "/v1/chat/completions")
	})

	t.Run("/v1/messages", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okAnthropicMessage))
		m := mustCreateProviderModel(t, e.store, newAnthropicProviderModel("mock-claude", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		resp := e.postMessagesAPIKey(t, token, anthropicReq("mock-claude", 64))
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		assertLatestUsageEndpoint(t, e, "/v1/messages")
	})

	t.Run("/v1/responses", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okResponsesBody))
		m := mustCreateProviderModel(t, e.store, newResponsesProviderModel("mock-responses", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		resp := e.postResponses(t, token, `{"model":"mock-responses","input":"hi","store":true}`)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		assertLatestUsageEndpoint(t, e, "/v1/responses")
	})

	t.Run("/v1/responses background", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, responsesOKChatBody))
		token, _ := setupBackground(t, e)
		id, _ := postBackground(t, e, token, "hello background")
		waitResponseStatus(t, e, token, id, model.ResponseStateStatusCompleted)
		assertLatestUsageEndpoint(t, e, "/v1/responses")
	})

	t.Run("/v1/decisions", func(t *testing.T) {
		e, token := newDecisionEnv(t, model.ModelTypeSystemOne, respondConstantJSON(http.StatusOK, decisionSystemOneReply))
		resp := e.postDecision(t, "/v1/decisions", token,
			`{"model":"up-decision","input":"hello","questions":[{"type":"predicate","name":"reachable","instructions":"Is it reachable?"}]}`)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		assertLatestUsageEndpoint(t, e, "/v1/decisions")
	})

	t.Run("/decisions alias normalized", func(t *testing.T) {
		e, token := newDecisionEnv(t, model.ModelTypeSystemOne, respondConstantJSON(http.StatusOK, decisionSystemOneReply))
		resp := e.postDecision(t, "/decisions", token,
			`{"model":"up-decision","input":"hello","questions":[{"type":"predicate","name":"reachable","instructions":"Is it reachable?"}]}`)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		assertLatestUsageEndpoint(t, e, "/v1/decisions")
	})

	t.Run("/v1/systemone", func(t *testing.T) {
		e, token := newDecisionEnv(t, model.ModelTypeSystemOne, respondConstantJSON(http.StatusOK, decisionSystemOneReply))
		resp := e.postDecision(t, "/v1/systemone", token, decisionSystemOneRequestBody)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		assertLatestUsageEndpoint(t, e, "/v1/systemone")
	})

	t.Run("/systemone alias normalized", func(t *testing.T) {
		e, token := newDecisionEnv(t, model.ModelTypeSystemOne, respondConstantJSON(http.StatusOK, decisionSystemOneReply))
		resp := e.postDecision(t, "/systemone", token, decisionSystemOneRequestBody)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		assertLatestUsageEndpoint(t, e, "/v1/systemone")
	})

	t.Run("/v1/embeddings", func(t *testing.T) {
		e, token := newEmbeddingIngressEnv(t, respondConstantJSON(http.StatusOK, embeddingUpstreamReply))
		resp := postEmbeddings(t, e, token, `{"model":"up-embed","input":"hello"}`)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		assertLatestUsageEndpoint(t, e, "/v1/embeddings")
	})

	t.Run("/v1/images/generations", func(t *testing.T) {
		e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
		resp := e.postImages(t, token, `{"model":"up-image","prompt":"a cat"}`)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		assertLatestUsageEndpoint(t, e, "/v1/images/generations")
	})

	t.Run("/v1/rerank", func(t *testing.T) {
		e, token := newRerankIngressEnv(t, respondConstantJSON(http.StatusOK, rerankUpstreamReply))
		resp := postRerank(t, e, token, `{"model":"down-rerank","query":"q","documents":["a"],"top_n":1}`)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		assertLatestUsageEndpoint(t, e, "/v1/rerank")
	})
}

// ---------------------------------------------------------------------------
// 原始 User-Agent 观察列表：消费侧写入与失败隔离
// ---------------------------------------------------------------------------

// TestUsageWriterContinuesWhenSampleFails 覆盖观察列表写入失败时的隔离：
// 只告警、不回滚已落明细、不跳过派生日表，也不 panic。
func TestUsageWriterContinuesWhenSampleFails(t *testing.T) {
	t.Run("sample recorded", func(t *testing.T) {
		store, _ := newTestStore(t)
		w := proxy.NewUsageWriter(store, 8, nil)
		w.Start()
		w.Submit(model.LLMUsageLog{
			UserID: 11, ProviderModelID: 42, TotalTokens: 15,
			RawUserAgent: "Writer/2.0",
			CreatedAt:    time.Now().UTC(),
		})
		w.Stop(context.Background())

		rows, err := store.ListAgentUASamples(context.Background())
		if err != nil {
			t.Fatalf("list agent ua samples: %v", err)
		}
		if len(rows) != 1 || rows[0].UserAgent != "Writer/2.0" || rows[0].RequestCount != 1 {
			t.Fatalf("agent_ua_samples = %+v, want one Writer/2.0 row with request_count=1", rows)
		}
	})

	t.Run("sample failure keeps usage log and derived stats", func(t *testing.T) {
		store, dsn := newTestStore(t)
		read := openReadDB(t, dsn)
		// 删掉观察列表：RecordAgentUASample 必然报错，且不影响其它表。
		if err := read.Migrator().DropTable(&model.AgentUASample{}); err != nil {
			t.Fatalf("drop agent_ua_samples: %v", err)
		}
		if err := store.RecordAgentUASample(context.Background(), "Broken/1.0", time.Now().UTC()); err == nil {
			t.Fatal("RecordAgentUASample 必须失败，否则本场景没有注入失败")
		}

		w := proxy.NewUsageWriter(store, 8, nil)
		w.Start()
		w.Submit(model.LLMUsageLog{
			APIKeyID: 7, UserID: 11, GroupID: 3,
			ProviderModelID: 42, ServiceModelID: 43,
			Endpoint:     "/v1/chat/completions",
			TotalTokens:  15,
			StatusCode:   http.StatusOK,
			RawUserAgent: "Broken/1.0",
			CreatedAt:    time.Now().UTC(),
		})
		w.Stop(context.Background())

		if n := countRows(t, read, &model.LLMUsageLog{}); n != 1 {
			t.Fatalf("llm_usage_logs rows = %d, want 1（明细不回滚）", n)
		}
		if n := countRows(t, read, &model.DailyUsageModel{}); n != 1 {
			t.Fatalf("daily_usage_models rows = %d, want 1（派生日表照常写）", n)
		}
		if n := countRows(t, read, &model.DailyUsageSummary{}); n != 1 {
			t.Fatalf("daily_usage_summaries rows = %d, want 1（旧日汇总照常写）", n)
		}
	})
}
