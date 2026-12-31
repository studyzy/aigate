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
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

// TestEstimatePlatformNanos 验证配额 cost 预估的平台币种纳元返回与失败语义：
// Compute 的错误原样上抛，币种不完整时拒绝，正常同币种返回 PlatformNanos，免费模型返回 0。
func TestEstimatePlatformNanos(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 4, 3, 6, 0, 0, 0, time.UTC)
	newPrice := func(currency string) DatedPrice {
		return DatedPrice{
			ID:          1,
			EffectiveAt: at.Add(-time.Hour),
			Currency:    currency,
			Base:        BasePrice{Output: 4_000_000},
		}
	}

	t.Run("same currency returns platform nanos equal to vendor nanos", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "CNY"},
			prices:   []DatedPrice{newPrice("CNY")},
			platform: "CNY",
		}
		engine := NewEngine(src, time.UTC)
		tokens := Tokens{Output: 1_000_000}
		got, err := engine.EstimatePlatformNanos(ctx, 7, at, tokens)
		if err != nil {
			t.Fatalf("EstimatePlatformNanos: %v", err)
		}
		want, err := engine.Compute(ctx, 7, Input{At: at, Tokens: tokens})
		if err != nil {
			t.Fatalf("Compute: %v", err)
		}
		if got != want.VendorNanos || got == 0 {
			t.Fatalf("platform nanos = %d, want vendor nanos %d (non-zero)", got, want.VendorNanos)
		}
	})

	t.Run("no effective price returns error", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "CNY"},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Output: 1})
		if err == nil {
			t.Fatalf("EstimatePlatformNanos = %d, nil; want error for empty prices", got)
		}
	})

	t.Run("missing rate keeps ErrMissingRate and returns error", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "USD"},
			prices:   []DatedPrice{newPrice("USD")},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Output: 1})
		if err == nil {
			t.Fatalf("EstimatePlatformNanos = %d, nil; want missing rate error", got)
		}
		if !errors.Is(err, ErrMissingRate) {
			t.Fatalf("error = %v, want errors.Is(err, ErrMissingRate)", err)
		}
	})

	t.Run("empty platform currency returns error", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "CNY"},
			prices:   []DatedPrice{newPrice("CNY")},
			rate:     []DatedRate{{EffectiveAt: at.Add(-time.Hour), RateMicros: 1_000_000}},
			platform: "",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Output: 1})
		if err == nil {
			t.Fatalf("EstimatePlatformNanos = %d, nil; want error for empty platform currency", got)
		}
	})

	t.Run("empty model currency returns error", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: ""},
			prices:   []DatedPrice{newPrice("")},
			rate:     []DatedRate{{EffectiveAt: at.Add(-time.Hour), RateMicros: 1_000_000}},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Output: 1})
		if err == nil {
			t.Fatalf("EstimatePlatformNanos = %d, nil; want error for empty model currency", got)
		}
	})

	t.Run("free model estimates zero without error", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "CNY"},
			prices:   []DatedPrice{{ID: 1, EffectiveAt: at.Add(-time.Hour), Currency: "CNY"}},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Output: 1_000_000})
		if err != nil {
			t.Fatalf("EstimatePlatformNanos: %v", err)
		}
		if got != 0 {
			t.Fatalf("platform nanos = %d, want 0 for free model", got)
		}
	})
}

// TestEstimatePlatformNanos_CustomPricing 验证自定义计价的配额预估口径：
// per_call 按 1 次精确预估为（换算后的）平台币种单价，field 数量响应后才知道、预估为 0，
// 仍要求有效价目、币种与汇率，缺失时 fail-closed 返回错误。
func TestEstimatePlatformNanos_CustomPricing(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 4, 3, 6, 0, 0, 0, time.UTC)
	customPrice := func(mode, currency string, unit int64) DatedPrice {
		return DatedPrice{
			ID:             2,
			EffectiveAt:    at.Add(-time.Hour),
			Currency:       currency,
			PricingMode:    mode,
			UnitPriceNanos: unit,
		}
	}

	t.Run("per_call estimates converted platform unit price", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "USD", CustomPassthrough: true},
			prices:   []DatedPrice{customPrice(model.PricingModePerCall, "USD", 2_000_000)},
			rate:     []DatedRate{{EffectiveAt: at.Add(-time.Hour), RateMicros: 7_100_000}},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{})
		if err != nil {
			t.Fatalf("EstimatePlatformNanos: %v", err)
		}
		// 2_000_000 纳元 USD × 7.1 = 14_200_000 纳元 CNY。
		if got != 14_200_000 {
			t.Fatalf("per_call platform nanos = %d, want 14200000", got)
		}
	})

	t.Run("per_call same currency equals unit price", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "CNY", CustomPassthrough: true},
			prices:   []DatedPrice{customPrice(model.PricingModePerCall, "CNY", 3_000_000)},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Input: 123, Output: 456})
		if err != nil {
			t.Fatalf("EstimatePlatformNanos: %v", err)
		}
		if got != 3_000_000 {
			t.Fatalf("per_call platform nanos = %d, want 3000000", got)
		}
	})

	t.Run("field estimates zero with valid price", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "CNY", CustomPassthrough: true},
			prices:   []DatedPrice{customPrice(model.PricingModeField, "CNY", 1_000_000)},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Output: 1_000})
		if err != nil {
			t.Fatalf("EstimatePlatformNanos: %v", err)
		}
		if got != 0 {
			t.Fatalf("field platform nanos = %d, want 0", got)
		}
	})

	t.Run("field missing rate returns error", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "USD", CustomPassthrough: true},
			prices:   []DatedPrice{customPrice(model.PricingModeField, "USD", 1_000_000)},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{})
		if err == nil {
			t.Fatalf("EstimatePlatformNanos = %d, nil; want missing rate error", got)
		}
		if !errors.Is(err, ErrMissingRate) {
			t.Fatalf("error = %v, want errors.Is(err, ErrMissingRate)", err)
		}
	})

	t.Run("custom pricing without effective price returns error", func(t *testing.T) {
		src := fakeSource{
			model: ModelInfo{Currency: "CNY", CustomPassthrough: true},
			prices: []DatedPrice{{
				ID: 3, EffectiveAt: at.Add(time.Hour), Currency: "CNY",
				PricingMode: model.PricingModePerCall, UnitPriceNanos: 1_000_000,
			}},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{})
		if err == nil {
			t.Fatalf("platform nanos = %d, nil; want error when price not yet effective", got)
		}
	})
}

// TestEstimatePlatformNanos_ProtocolAwarePricing 钉住配额预估与 Compute 共用按协议族的选价口径：
// 非 custom 模型只有自定义快照时返回无生效价目错误（而不是按自定义 per_call 预占），
// 两者并存时按最新 token 快照预估；custom-passthrough 模型最新生效快照非自定义计价时明确报错。
func TestEstimatePlatformNanos_ProtocolAwarePricing(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 4, 3, 6, 0, 0, 0, time.UTC)
	tokenPrice := DatedPrice{ID: 41, EffectiveAt: at.Add(-time.Hour), Currency: "CNY",
		Base: BasePrice{Output: 4_000_000}}
	customPrice := DatedPrice{ID: 42, EffectiveAt: at.Add(-time.Hour), Currency: "CNY",
		PricingMode: model.PricingModePerCall, UnitPriceNanos: 2_000_000}

	t.Run("non-custom only custom snapshot errors", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "CNY"},
			prices:   []DatedPrice{customPrice},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Output: 1_000_000})
		if err == nil {
			t.Fatalf("EstimatePlatformNanos = %d, nil; want error when only a custom snapshot exists", got)
		}
		if got != 0 {
			t.Fatalf("EstimatePlatformNanos = %d, want 0 with error", got)
		}
		if !strings.Contains(err.Error(), "no effective price") {
			t.Fatalf("err = %v, want no effective price error", err)
		}
	})

	t.Run("non-custom older custom and newer token estimates token math", func(t *testing.T) {
		olderCustom := customPrice
		olderCustom.ID = 43
		olderCustom.EffectiveAt = at.Add(-2 * time.Hour)
		src := fakeSource{
			model:    ModelInfo{Currency: "CNY"},
			prices:   []DatedPrice{olderCustom, tokenPrice},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Output: 1_000_000})
		if err != nil {
			t.Fatalf("EstimatePlatformNanos: %v", err)
		}
		if got != 4_000_000 {
			t.Fatalf("platform nanos = %d, want 4000000 from token price", got)
		}
	})

	t.Run("custom-passthrough only token snapshot errors", func(t *testing.T) {
		src := fakeSource{
			model:    ModelInfo{Currency: "CNY", CustomPassthrough: true},
			prices:   []DatedPrice{tokenPrice},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Output: 1_000_000})
		if err == nil {
			t.Fatalf("EstimatePlatformNanos = %d, nil; want error for custom-passthrough token-only price", got)
		}
		if got != 0 {
			t.Fatalf("EstimatePlatformNanos = %d, want 0 with error", got)
		}
		if !strings.Contains(err.Error(), "no effective custom pricing") {
			t.Fatalf("err = %v, want no effective custom pricing error", err)
		}
	})

	t.Run("custom-passthrough newer token snapshot hides older custom", func(t *testing.T) {
		olderCustom := customPrice
		olderCustom.ID = 44
		olderCustom.EffectiveAt = at.Add(-2 * time.Hour)
		src := fakeSource{
			model:    ModelInfo{Currency: "CNY", CustomPassthrough: true},
			prices:   []DatedPrice{olderCustom, tokenPrice},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{Output: 1_000_000})
		if err == nil {
			t.Fatalf("EstimatePlatformNanos = %d, nil; want error when newest effective snapshot is token-priced", got)
		}
		if got != 0 {
			t.Fatalf("EstimatePlatformNanos = %d, want 0 with error", got)
		}
		if !strings.Contains(err.Error(), "no effective custom pricing") {
			t.Fatalf("err = %v, want no effective custom pricing error", err)
		}
	})
}

// TestEstimatePlatformNanos_Audio 验证准入估算把音频字段带入计价：字符价模型按字符数预估，
// 按秒价模型按音频秒数预估，且都按平台币种返回非零金额。
func TestEstimatePlatformNanos_Audio(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 4, 3, 6, 0, 0, 0, time.UTC)

	t.Run("speech character price", func(t *testing.T) {
		src := fakeSource{
			model: ModelInfo{Currency: "CNY", Family: FamilySpeech},
			prices: []DatedPrice{{
				ID: 1, EffectiveAt: at.Add(-time.Hour), Currency: "CNY",
				Base: BasePrice{InputCharacter: 10_000},
			}},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{InputCharacters: 5})
		if err != nil {
			t.Fatalf("EstimatePlatformNanos: %v", err)
		}
		if got != 50_000 {
			t.Fatalf("platform nanos = %d, want 50000", got)
		}
	})

	t.Run("transcription second price", func(t *testing.T) {
		src := fakeSource{
			model: ModelInfo{Currency: "CNY", Family: FamilyTranscription},
			prices: []DatedPrice{{
				ID: 1, EffectiveAt: at.Add(-time.Hour), Currency: "CNY",
				Base: BasePrice{InputSecond: 100_000},
			}},
			platform: "CNY",
		}
		got, err := NewEngine(src, time.UTC).EstimatePlatformNanos(ctx, 7, at, Tokens{InputAudioSeconds: 10})
		if err != nil {
			t.Fatalf("EstimatePlatformNanos: %v", err)
		}
		if got != 1_000_000 {
			t.Fatalf("platform nanos = %d, want 1000000", got)
		}
	})
}
