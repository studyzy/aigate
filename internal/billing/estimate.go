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
	"fmt"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

// EstimatePlatformNanos 按给定模型、时刻与估算 token 计算平台结算币种纳元，
// 供配额 cost 预占在准入前一次性估价。
//
// 选价与 Compute 共用按协议族的选价口径；自定义计价按选中价目快照的计价模式决定预占数量：
// per_call 按 1 次精确预估为单价（经汇率换算后的平台币种金额），field 数量只能响应后得知、
// 按 0 预估；token 计价不变。
//
// fail-closed 语义：Compute 的错误（无生效价目、缺汇率 ErrMissingRate 等）原样返回；
// 即使 Compute 成功，只要模型币种或平台币种缺失也返回错误，绝不把无法定价的模型当作 0 放行。
// 合法免费模型（币种完整且金额为 0）返回 0,nil。
func (e *Engine) EstimatePlatformNanos(ctx context.Context, modelID uint, at time.Time, tokens Tokens) (int64, error) {
	// 按模型协议族口径探测生效价目快照的计价模式（与 Compute 完全一致）：自定义计价需要按
	// 模式传入预占数量，token 计价传 0（Compute 忽略该字段）。非 custom 模型只有遗留自定义
	// 快照时按无生效价目报错，不会误按 per_call 预占；custom-passthrough 模型最新生效快照
	// 非自定义计价时同样报错，绝不把无法定价的模型当作 0 放行。
	prices, err := e.src.Prices(ctx, modelID)
	if err != nil {
		return 0, fmt.Errorf("load prices for model %d: %w", modelID, err)
	}
	mi, err := e.src.Model(ctx, modelID)
	if err != nil {
		return 0, fmt.Errorf("load model %d: %w", modelID, err)
	}
	selected, err := e.selectEffectivePrice(modelID, prices, mi, at)
	if err != nil {
		return 0, err
	}
	var qty int64
	switch selected.PricingMode {
	case model.PricingModePerCall:
		qty = 1
	case model.PricingModeField:
		qty = 0
	}
	res, err := e.Compute(ctx, modelID, Input{
		At: at, Tokens: tokens, Quantity: qty,
		InputCharacters: tokens.InputCharacters, InputAudioSeconds: tokens.InputAudioSeconds,
	})
	if err != nil {
		return 0, err
	}
	if res.PlatformCurrency == "" || res.ModelCurrency == "" {
		return 0, fmt.Errorf(
			"estimate platform nanos for model %d: missing currency (model=%q platform=%q)",
			modelID, res.ModelCurrency, res.PlatformCurrency,
		)
	}
	return res.PlatformNanos, nil
}
