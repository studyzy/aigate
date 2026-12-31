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

// 本文件是音频计价公式与引擎分派的测试：直接验证 audioCostNanos 的字符/ token /按秒口径、
// 优先级、饱和与负数归零，以及 Compute 分派与峰谷/上游自报的交互语义。

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestAudioCostNanos(t *testing.T) {
	cases := []struct {
		name   string
		family string
		in     Input
		base   BasePrice
		want   int64
		wantOK bool
	}{
		{name: "non audio family returns false", family: "", in: Input{Tokens: Tokens{Output: 1_000_000}}, base: BasePrice{Output: 1_000_000}, want: 0, wantOK: false},
		{name: "chat family with audio fields returns false", family: "chat", in: Input{InputCharacters: 5, Tokens: Tokens{Output: 1_000_000}}, base: BasePrice{InputCharacter: 10_000, Output: 1_000_000}, want: 0, wantOK: false},
		{name: "speech character beats token fields", family: FamilySpeech, in: Input{InputCharacters: 5, Tokens: Tokens{Input: 10, Output: 20}, CompletionAudioTokens: 20}, base: BasePrice{InputCharacter: 10_000, Input: 1_000_000, Output: 2_000_000, OutputAudio: 12_000_000}, want: 50_000, wantOK: true},
		{name: "speech token with output audio rate", family: FamilySpeech, in: Input{Tokens: Tokens{Input: 10, Output: 20, CacheRead: 99, CacheWrite: 98}, CompletionAudioTokens: 20}, base: BasePrice{Input: 1_000_000, Output: 2_000_000, OutputAudio: 12_000_000}, want: 250, wantOK: true},
		{name: "speech token output audio falls back to output", family: FamilySpeech, in: Input{Tokens: Tokens{Input: 10, Output: 20}, CompletionAudioTokens: 20}, base: BasePrice{Input: 1_000_000, Output: 2_000_000}, want: 50, wantOK: true},
		{name: "transcription token pricing", family: FamilyTranscription, in: Input{Tokens: Tokens{Input: 100, Output: 20}, PromptAudioTokens: 80}, base: BasePrice{Input: 2_500_000, InputAudio: 6_000_000, Output: 10_000_000}, want: 730, wantOK: true},
		{name: "transcription input audio falls back to input", family: FamilyTranscription, in: Input{Tokens: Tokens{Input: 100, Output: 20}, PromptAudioTokens: 80}, base: BasePrice{Input: 2_500_000, Output: 10_000_000}, want: 450, wantOK: true},
		{name: "transcription seconds input rate", family: FamilyTranscription, in: Input{InputAudioSeconds: 12.5}, base: BasePrice{InputSecond: 100_000}, want: 1_250_000, wantOK: true},
		{name: "transcription seconds output rate wins", family: FamilyTranscription, in: Input{InputAudioSeconds: 12.5}, base: BasePrice{InputSecond: 100_000, OutputSecond: 200_000}, want: 2_500_000, wantOK: true},
		{name: "transcription seconds zero", family: FamilyTranscription, in: Input{InputAudioSeconds: 0}, base: BasePrice{InputSecond: 100_000}, want: 0, wantOK: true},
		{name: "transcription seconds negative", family: FamilyTranscription, in: Input{InputAudioSeconds: -3}, base: BasePrice{InputSecond: 100_000}, want: 0, wantOK: true},
		{name: "transcription seconds NaN", family: FamilyTranscription, in: Input{InputAudioSeconds: math.NaN()}, base: BasePrice{InputSecond: 100_000}, want: 0, wantOK: true},
		{name: "transcription token beats seconds when both priced", family: FamilyTranscription, in: Input{Tokens: Tokens{Input: 10}, InputAudioSeconds: 10}, base: BasePrice{Input: 1_000_000, InputSecond: 100_000}, want: 10, wantOK: true},
		{name: "transcription seconds only with tokens uses seconds", family: FamilyTranscription, in: Input{Tokens: Tokens{Input: 10, Output: 5}, InputAudioSeconds: 2}, base: BasePrice{InputSecond: 100_000}, want: 200_000, wantOK: true},
		{name: "transcription token rates only without tokens uses seconds formula", family: FamilyTranscription, in: Input{InputAudioSeconds: 10}, base: BasePrice{Input: 1_000_000, Output: 1_000_000}, want: 0, wantOK: true},
		{name: "transcription prompt audio tokens count as tokens", family: FamilyTranscription, in: Input{Tokens: Tokens{}, PromptAudioTokens: 5, InputAudioSeconds: 10}, base: BasePrice{Input: 1_000_000, InputAudio: 6_000_000, Output: 1_000_000, InputSecond: 100_000}, want: 30, wantOK: true},
		{name: "speech character saturates", family: FamilySpeech, in: Input{InputCharacters: math.MaxInt64}, base: BasePrice{InputCharacter: 1_000_000}, want: math.MaxInt64, wantOK: true},
		{name: "speech character negative usage is zero", family: FamilySpeech, in: Input{InputCharacters: -5}, base: BasePrice{InputCharacter: 10_000}, want: 0, wantOK: true},
		{name: "speech token negative usage is zero", family: FamilySpeech, in: Input{Tokens: Tokens{Input: -10, Output: -20}, CompletionAudioTokens: -3}, base: BasePrice{Input: 1_000_000, Output: 2_000_000, OutputAudio: 12_000_000}, want: 0, wantOK: true},
		{name: "speech token saturates", family: FamilySpeech, in: Input{Tokens: Tokens{Input: math.MaxInt64}}, base: BasePrice{Input: math.MaxInt64}, want: math.MaxInt64, wantOK: true},
		{name: "transcription seconds saturate", family: FamilyTranscription, in: Input{InputAudioSeconds: math.MaxFloat64}, base: BasePrice{InputSecond: math.MaxInt64}, want: math.MaxInt64, wantOK: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := audioCostNanos(tc.in, tc.base, tc.family)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("audioCostNanos = (%d, %v), want (%d, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestAudioCostEngineIntegration(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC) // 周一 10:00
	sched, err := ParsePeakSchedule(`{"timezone":"UTC","windows":[{"days":[1,2,3,4,5],"start":"09:00","end":"12:00"}]}`)
	if err != nil {
		t.Fatalf("ParsePeakSchedule: %v", err)
	}

	t.Run("speech character self computed ignores peak", func(t *testing.T) {
		calCalled := false
		src := fakeSource{
			model: ModelInfo{Currency: "CNY", Family: FamilySpeech, EnablePeak: true},
			prices: []DatedPrice{{ID: 1, EffectiveAt: at.Add(-time.Hour), Currency: "CNY", Schedule: sched,
				Base:  BasePrice{InputCharacter: 10_000},
				Rates: []Rate{{Component: ComponentOutput, Period: "peak", AmountNanos: 99_000_000}}}},
			platform:  "CNY",
			calCalled: &calCalled,
		}
		res, err := NewEngine(src, time.UTC).Compute(ctx, 1, Input{At: at, InputCharacters: 5, Tokens: Tokens{Input: 10}})
		if err != nil {
			t.Fatal(err)
		}
		if res.VendorNanos != 50_000 || res.PlatformNanos != 50_000 {
			t.Fatalf("audio result = %+v, want vendor/platform 50000", res)
		}
		if res.PricingPeriod != "" || res.Peak {
			t.Fatalf("audio metadata = %+v, want empty period and Peak=false", res)
		}
		if calCalled {
			t.Fatal("audio pricing must not read billing calendar")
		}
		if res.PriceID != 1 || res.FromUpstream {
			t.Fatalf("audio result metadata = %+v, want price 1 from self", res)
		}
	})

	t.Run("upstream reported cost still wins for audio model", func(t *testing.T) {
		src := fakeSource{
			model: ModelInfo{Currency: "CNY", Family: FamilySpeech, UseUpstreamCost: true},
			prices: []DatedPrice{{ID: 1, EffectiveAt: at.Add(-time.Hour), Currency: "CNY",
				Base: BasePrice{InputCharacter: 10_000}}},
			platform: "CNY",
		}
		res, err := NewEngine(src, time.UTC).Compute(ctx, 1, Input{At: at, InputCharacters: 5, ReportedCost: ptr(0.00176)})
		if err != nil {
			t.Fatal(err)
		}
		if !res.FromUpstream || res.VendorNanos != 1_760_000 || res.PlatformNanos != 1_760_000 {
			t.Fatalf("upstream audio result = %+v, want 1760000 from upstream", res)
		}
		if res.PricingPeriod != "" || res.Peak {
			t.Fatalf("upstream audio metadata = %+v, want empty period and Peak=false", res)
		}
	})

	t.Run("peak rates do not affect audio token pricing", func(t *testing.T) {
		src := fakeSource{
			model: ModelInfo{Currency: "CNY", Family: FamilySpeech, EnablePeak: true},
			prices: []DatedPrice{{ID: 1, EffectiveAt: at.Add(-time.Hour), Currency: "CNY", Schedule: sched,
				Base:  BasePrice{Input: 1_000_000, Output: 2_000_000, OutputAudio: 12_000_000},
				Rates: []Rate{{Component: ComponentOutput, Period: "peak", AmountNanos: 99_000_000}}}},
			platform: "CNY",
		}
		res, err := NewEngine(src, time.UTC).Compute(ctx, 1, Input{At: at,
			Tokens: Tokens{Input: 10, Output: 20}, CompletionAudioTokens: 20})
		if err != nil {
			t.Fatal(err)
		}
		if res.VendorNanos != 250 || res.PlatformNanos != 250 {
			t.Fatalf("audio token result = %+v, want 250", res)
		}
		if res.PricingPeriod != "" || res.Peak {
			t.Fatalf("audio token metadata = %+v, want empty period and Peak=false", res)
		}
	})
}
