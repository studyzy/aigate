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

// 本文件实现音频端点（speech / transcription）的计价公式：按字符、按 token 与按秒三种口径，
// 全部在整数纳元上运算并饱和到 MaxInt64；峰谷时段与扩展费率不参与音频计价。

import (
	"math"
	"math/bits"

	"github.com/tencentcloud/aigate/internal/provider"
)

// 音频计价家族常量，与 provider 协议族保持一致，避免字面量分叉。
const (
	// FamilySpeech 是语音合成模型家族。
	FamilySpeech = provider.FamilySpeech
	// FamilyTranscription 是语音转写模型家族。
	FamilyTranscription = provider.FamilyTranscription
)

// nonNegativeUsage 把负用量归零（上游脏数据不得产出负金额）。
func nonNegativeUsage(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

// saturatingMul 计算非负整数乘积，溢出时饱和到 math.MaxInt64。
func saturatingMul(a, b int64) int64 {
	if a <= 0 || b <= 0 {
		return 0
	}
	if a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

// saturatingAdd 计算非负整数之和，溢出时饱和到 math.MaxInt64。
func saturatingAdd(a, b int64) int64 {
	if a >= math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// tokenCostTerm 计算单项 tokens × rate / 1_000_000（整数除），溢出时饱和到 math.MaxInt64。
func tokenCostTerm(tokens, rate int64) int64 {
	if tokens <= 0 || rate <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(tokens), uint64(rate))
	denom := uint64(NanosPerMillionTokens)
	if hi >= denom {
		return math.MaxInt64
	}
	q, _ := bits.Div64(hi, lo, denom)
	if q > uint64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(q)
}

// audioTokenCostNanos 计算音频 token 口径成本：提示与完成 token 拆分为音频与文本两部分，
// 音频输入单价 InputAudio 为 0 回退 Input、音频输出单价 OutputAudio 为 0 回退 Output，
// 文本部分按 Input / Output；cache 字段不参与。
func audioTokenCostNanos(in Input, base BasePrice) int64 {
	prompt := nonNegativeUsage(in.Tokens.Input)
	completion := nonNegativeUsage(in.Tokens.Output)
	audioPrompt := nonNegativeUsage(in.PromptAudioTokens)
	audioCompletion := nonNegativeUsage(in.CompletionAudioTokens)
	textPrompt := prompt - audioPrompt
	if textPrompt < 0 {
		textPrompt = 0
	}
	textCompletion := completion - audioCompletion
	if textCompletion < 0 {
		textCompletion = 0
	}
	inAudioRate := base.InputAudio
	if inAudioRate <= 0 {
		inAudioRate = base.Input
	}
	outAudioRate := base.OutputAudio
	if outAudioRate <= 0 {
		outAudioRate = base.Output
	}
	terms := [][2]int64{
		{textPrompt, base.Input},
		{audioPrompt, inAudioRate},
		{textCompletion, base.Output},
		{audioCompletion, outAudioRate},
	}
	var sum int64
	for _, term := range terms {
		sum = saturatingAdd(sum, tokenCostTerm(term[0], term[1]))
	}
	return sum
}

// audioCostNanos 按模型家族计算音频请求金额（纳元）。非音频家族返回 (0, false)。
// Speech：字符价 > 0 时按字符口径（InputCharacters × InputCharacter），否则按 token 口径；
// Transcription：有 token 用量且声明了任一 token 价时按 token 口径，否则按秒口径
// （OutputSecond > 0 优先，其次 InputSecond；秒数非法/负/NaN 归 0）。
func audioCostNanos(in Input, base BasePrice, family string) (int64, bool) {
	switch family {
	case FamilySpeech:
		if base.InputCharacter > 0 {
			return saturatingMul(nonNegativeUsage(in.InputCharacters), base.InputCharacter), true
		}
		return audioTokenCostNanos(in, base), true
	case FamilyTranscription:
		hasTokens := nonNegativeUsage(in.Tokens.Input) > 0 ||
			nonNegativeUsage(in.Tokens.Output) > 0 ||
			nonNegativeUsage(in.PromptAudioTokens) > 0
		tokenRates := base.Input > 0 || base.Output > 0 || base.InputAudio > 0 || base.OutputAudio > 0
		if hasTokens && tokenRates {
			return audioTokenCostNanos(in, base), true
		}
		rate := base.OutputSecond
		if rate <= 0 {
			rate = base.InputSecond
		}
		seconds := in.InputAudioSeconds
		if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 || rate <= 0 {
			return 0, true
		}
		scaled := math.Round(float64(rate) * seconds)
		if math.IsNaN(scaled) || scaled >= float64(math.MaxInt64) {
			return math.MaxInt64, true
		}
		if scaled <= 0 {
			return 0, true
		}
		return int64(scaled), true
	default:
		return 0, false
	}
}
