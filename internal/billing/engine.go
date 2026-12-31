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

package billing

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ModelInfo 是计价所需的模型级配置，由 Source 从存储层读出。
type ModelInfo struct {
	// Currency 是模型计价币种（ISO 4217）；空串表示未配置。
	Currency string
	// EnablePeak 表示是否启用峰谷定价；关闭时仅使用基础价与 period='' 的通配费率行。
	EnablePeak bool
	// UseUpstreamCost 表示是否优先采信上游自报的 usage.cost。
	UseUpstreamCost bool
	// CustomPassthrough 表示模型协议包含 custom-passthrough 协议族。
	// 用于按协议族选择价目口径：非 custom 模型忽略自定义计价快照，
	// custom 模型只接受自定义计价快照。
	CustomPassthrough bool
	// Family 是模型所属的音频计价家族（speech / transcription）；其它模型为空。
	Family string
}

// Source 是计价引擎的全部数据来源。引擎本身不访问数据库、不读时钟，
// 价目、汇率、日历、平台币种都经此接口注入，便于替换与测试。
type Source interface {
	// Model 返回模型的计价配置。
	Model(ctx context.Context, modelID uint) (ModelInfo, error)
	// Prices 返回该模型的全部价目快照（可无序）。
	Prices(ctx context.Context, modelID uint) ([]DatedPrice, error)
	// Rate 返回 from→to 的全部汇率快照（可无序）。
	Rate(ctx context.Context, from, to string) ([]DatedRate, error)
	// Calendar 返回覆盖 [from, to] 的日历；返回 nil 表示无日历修正。
	Calendar(ctx context.Context, from, to time.Time) (Calendar, error)
	// PlatformCurrency 返回全局唯一的平台结算币种。
	PlatformCurrency(ctx context.Context) (string, error)
}

// Input 是一次计价请求。
type Input struct {
	// At 是记账时刻，价目、汇率、峰谷判定都以它为准。
	At time.Time
	// Tokens 是本次请求的四档 token 数。
	Tokens Tokens
	// Quantity 是自定义计价的数量：per_call 恒为 1，field 为响应提取到的数量；
	// token 计价忽略该字段。
	Quantity int64
	// ReportedCost 是上游自报的本次成本（币种单位）；nil 表示上游未报。
	ReportedCost *float64
	// 音频计量：输入字符数、输入/输出音频 token、输入音频秒；非音频请求为 0。
	InputCharacters       int64
	PromptAudioTokens     int64
	CompletionAudioTokens int64
	InputAudioSeconds     float64
}

// Result 是一次计价的结果。
type Result struct {
	// VendorNanos 是模型币种金额（纳元）。
	VendorNanos int64
	// PlatformNanos 是平台结算币种金额（纳元）；汇率缺失时为 0。
	PlatformNanos int64
	// ModelCurrency 与 PlatformCurrency 分别是两笔金额的币种。
	ModelCurrency    string
	PlatformCurrency string
	// PriceID 是本次选中的价目快照 ID；上游自报时仍记录选中的快照。
	PriceID uint
	// PricingPeriod 是自算使用的时段（peak/offpeak/空串）；上游自报时为空串。
	PricingPeriod string
	// FXRateMicros 是本次折算使用的汇率（微元比率）；同币种为 SameCurrencyRate，缺汇率为 0。
	FXRateMicros int64
	// Peak 表示自算金额取的是高峰价；上游自报或未启用峰谷时为 false。
	Peak bool
	// FromUpstream 表示金额来自上游自报而非自算。
	FromUpstream bool
}

// calendarLookback 是取日历的时间窗：48 小时足以覆盖跨午夜窗口在前一天开始的情形。
const calendarLookback = 48 * time.Hour

// Engine 把 Source 数据与纯函数算术组合成一次完整计价。
type Engine struct {
	src Source
	loc *time.Location
}

// NewEngine 构造计价引擎。loc 为业务时区，用于错误文案中的时刻格式化；nil 时取 UTC。
func NewEngine(src Source, loc *time.Location) *Engine {
	if loc == nil {
		loc = time.UTC
	}
	return &Engine{src: src, loc: loc}
}

// Compute 计算一笔请求的两个金额。
//
// 计费口径：选价按模型协议族判定（见 selectEffectivePrice）——非 custom-passthrough 模型
// 只选 PricingMode 为空的 token 快照，协议切换后遗留的自定义快照不参与计费；
// custom-passthrough 模型取最新生效快照并要求其为自定义计价。选中自定义快照时按快照单价
// × in.Quantity 自算，忽略上游自报、峰谷与基础价/费率，且不读取日历。音频模型
// （mi.Family 为 speech / transcription）自算时走音频公式，忽略峰谷与扩展费率档位。token 计价按上游
// 自报优先（UseUpstreamCost 且 ReportedCost > 0），否则按记账时刻判定峰谷后取对应费率自算；
// 峰谷时段无法评估时 fail-closed 按高峰价计价。两种口径共用后续币种折算与平台金额逻辑。
//
// 错误语义：无生效价目（或 custom-passthrough 模型的最新生效快照非自定义计价）返回零值
// Result 与错误；跨币种折算缺汇率时**仍返回带 VendorNanos 的 Result** 与非 nil 错误，
// 调用方应照常落库模型币种金额。
func (e *Engine) Compute(ctx context.Context, modelID uint, in Input) (Result, error) {
	mi, err := e.src.Model(ctx, modelID)
	if err != nil {
		return Result{}, fmt.Errorf("load model %d: %w", modelID, err)
	}

	prices, err := e.src.Prices(ctx, modelID)
	if err != nil {
		return Result{}, fmt.Errorf("load prices for model %d: %w", modelID, err)
	}
	selected, err := e.selectEffectivePrice(modelID, prices, mi, in.At)
	if err != nil {
		return Result{}, err
	}

	// 金额币种取**生效价目快照**的币种，而不是模型当前币种：
	// 价目快照自带币种（改模型币种不影响历史），且模型币种允许为空（= 不参与金额记账），
	// 此时若用空串作金额币种，跨币种折算会退化成 "->CNY" 的非法币种对，平台金额必然记 0。
	// 模型币种仅作为快照没带币种时的兜底。
	res := Result{PriceID: selected.ID, ModelCurrency: selected.Currency}
	if res.ModelCurrency == "" {
		res.ModelCurrency = mi.Currency
	}
	if selected.PricingMode != "" {
		// 自定义计价（按次/按字段）：只有 custom-passthrough 模型会选中自定义快照，
		// 按选中快照的单价 × 数量计费，忽略上游自报成本、峰谷定价与基础价/扩展费率，也不读取日历。
		res.VendorNanos = CustomCostNanos(selected.UnitPriceNanos, in.Quantity)
	} else {
		switch {
		case mi.UseUpstreamCost && in.ReportedCost != nil && *in.ReportedCost > 0:
			// 上游自报优先：直接采信，跳过自算档位判定。
			res.VendorNanos = FromReportedCost(*in.ReportedCost)
			res.FromUpstream = true
			res.PricingPeriod = ""
		default:
			if cost, ok := audioCostNanos(in, selected.Base, mi.Family); ok {
				// 音频模型（speech / transcription）：按音频公式自算，忽略峰谷与扩展费率档位。
				res.VendorNanos = cost
				res.PricingPeriod = ""
				res.Peak = false
			} else {
				// 未启用峰谷定价的模型恒按 period=""（基础价与通配费率行）计价，从不高价计价；
				// 启用后时段不可评估时 period 保持 peak——fail-closed 取高峰价，绝不静默打折。
				period := ""
				if mi.EnablePeak {
					// 取 48 小时窗口，覆盖跨午夜窗口在前一天开始的情形；先置 peak 作 fail-closed 兜底。
					period = "peak"
					cal, err := e.src.Calendar(ctx, in.At.Add(-calendarLookback), in.At)
					if err != nil {
						return Result{}, fmt.Errorf("load calendar for model %d: %w", modelID, err)
					}
					if p, evaluable := IsPeak(in.At, selected.Schedule, cal); evaluable {
						if p {
							period = "peak"
						} else {
							period = "offpeak"
						}
					}
				}
				res.PricingPeriod = period
				res.Peak = period == "peak"
				res.VendorNanos = CostNanos(in.Tokens, selected.Base, selected.Rates, period)
			}
		}
	}

	platform, err := e.src.PlatformCurrency(ctx)
	if err != nil {
		return res, fmt.Errorf("load platform currency: %w", err)
	}
	res.PlatformCurrency = platform
	if res.ModelCurrency == platform {
		res.PlatformNanos = res.VendorNanos
		res.FXRateMicros = SameCurrencyRate
		return res, nil
	}

	rates, err := e.src.Rate(ctx, res.ModelCurrency, platform)
	if err != nil {
		return res, fmt.Errorf("load rate %s->%s: %w", res.ModelCurrency, platform, err)
	}
	rateMicros, ok := SelectRate(rates, in.At)
	if !ok {
		// 汇率缺失：平台金额记 0、FXRateMicros 保持 0，模型币种金额照常保留。
		return res, fmt.Errorf("%w: %s->%s at %s", ErrMissingRate, res.ModelCurrency, platform, in.At.In(e.loc).Format(time.RFC3339))
	}
	res.FXRateMicros = rateMicros
	res.PlatformNanos = ConvertNanos(res.VendorNanos, rateMicros)
	return res, nil
}

// selectEffectivePrice 按模型协议族口径选出 at 时刻生效的价目快照。
//
// 非 custom-passthrough 模型排除自定义计价快照（PricingMode 非空）：自定义快照与 token
// 流量的 Quantity（恒为 0）相乘会静默记成 0 元，故协议切换后的遗留自定义快照不得参与
// token 计费。custom-passthrough 模型取最新生效快照且要求最新快照 PricingMode 非空
// （与 /custom 入口 preflight 口径一致）。
func (e *Engine) selectEffectivePrice(modelID uint, prices []DatedPrice, mi ModelInfo, at time.Time) (DatedPrice, error) {
	atText := at.In(e.loc).Format(time.RFC3339)
	if mi.CustomPassthrough {
		selected, ok := SelectPrice(prices, at)
		if !ok {
			return DatedPrice{}, fmt.Errorf("no effective price for model %d at %s", modelID, atText)
		}
		if selected.PricingMode == "" {
			return DatedPrice{}, fmt.Errorf("no effective custom pricing for model %d at %s", modelID, atText)
		}
		return selected, nil
	}
	tokenPrices := make([]DatedPrice, 0, len(prices))
	for _, p := range prices {
		if p.PricingMode == "" {
			tokenPrices = append(tokenPrices, p)
		}
	}
	selected, ok := SelectPrice(tokenPrices, at)
	if !ok {
		return DatedPrice{}, fmt.Errorf("no effective price for model %d at %s", modelID, atText)
	}
	return selected, nil
}

// ErrMissingRate 表示记账时刻缺少模型币种到平台结算币种的生效汇率。
// 调用方可据 errors.Is 判定是否需要告警；此时 Result.VendorNanos 仍有效。
var ErrMissingRate = errors.New("missing currency rate")
