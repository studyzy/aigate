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

package provider

import (
	"encoding/json"
	"log/slog"
	"sync"
)

// RealtimeUsageMode 选择 gemini-live 上游 usageMetadata 的解析口径。
// 累计口径与每次响应快照口径都有外部证据，真实凭据多轮会话验收完成前不设最终默认口径，
// 由调用方显式注入：RealtimeUsageCumulative 取连接内累计值，
// RealtimeUsageSnapshot 按每次响应快照逐帧累加。
// 当前入口默认值暂定为 RealtimeUsageCumulative（连接内累计假设）：真实凭据多轮会话
// 验收挂起（§10.2 决议 3 / §7），不宣称计费口径已定稿、不作为发版依据；验收后
// 固定默认策略并同步 §7 用例，可能存在计费偏差。
type RealtimeUsageMode int

const (
	// RealtimeUsageCumulative（暂定默认）：会话用量取最后一条非空累计值，单次响应取相邻快照差值。
	RealtimeUsageCumulative RealtimeUsageMode = iota
	// RealtimeUsageSnapshot：会话用量逐帧累加，单次响应取当帧快照，IN_PROGRESS carry 不重复计数。
	RealtimeUsageSnapshot
)

// RealtimeUsageAccumulator 旁路解析实时上游帧里的用量，不改写转发内容。
// Mode 由构造时注入（真实凭据验收后由调用方固定口径，当前默认仍属暂定）；解析失败按 0 处理且不阻断会话。
type RealtimeUsageAccumulator struct {
	Mode RealtimeUsageMode

	mu      sync.Mutex
	session Usage
	// pendingDelta 是尚未被 ResponseDelta 取走的单次响应用量：
	// usageMetadata 常先于响应边界独立到达，须暂存到下一个 response.done 归属。
	pendingDelta Usage
	// pending 是快照口径下当前响应最近一次快照，尚未在响应边界结算。
	pending     Usage
	pendingSeen bool
}

// NewRealtimeUsageAccumulator 按指定口径创建用量累加器。
func NewRealtimeUsageAccumulator(mode RealtimeUsageMode) *RealtimeUsageAccumulator {
	return &RealtimeUsageAccumulator{Mode: mode}
}

// openAIUsageFrame 是 response.done 事件的最小解析结构。
type openAIUsageFrame struct {
	Type     string `json:"type"`
	Response struct {
		Usage *struct {
			InputTokens       int `json:"input_tokens"`
			OutputTokens      int `json:"output_tokens"`
			TotalTokens       int `json:"total_tokens"`
			InputTokenDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"input_token_details"`
		} `json:"usage"`
	} `json:"response"`
}

// realtimeGeminiFrame 是 BidiGenerateContent 服务端消息里与用量归属相关的最小结构。
type realtimeGeminiFrame struct {
	UsageMetadata *struct {
		PromptTokenCount        int `json:"promptTokenCount"`
		ResponseTokenCount      int `json:"responseTokenCount"`
		TotalTokenCount         int `json:"totalTokenCount"`
		CachedContentTokenCount int `json:"cachedContentTokenCount"`
	} `json:"usageMetadata"`
	ServerContent struct {
		TurnComplete       *bool `json:"turnComplete"`
		Interrupted        *bool `json:"interrupted"`
		GenerationComplete *bool `json:"generationComplete"`
	} `json:"serverContent"`
	ToolCall json.RawMessage `json:"toolCall"`
}

// responseBoundary 报告该帧是否结束一次响应（usage 应在此归属）。
func (f *realtimeGeminiFrame) responseBoundary() bool {
	if (f.ServerContent.TurnComplete != nil && *f.ServerContent.TurnComplete) ||
		(f.ServerContent.Interrupted != nil && *f.ServerContent.Interrupted) ||
		(f.ServerContent.GenerationComplete != nil && *f.ServerContent.GenerationComplete) {
		return true
	}
	return len(f.ToolCall) > 0 && string(f.ToolCall) != "null"
}

// usage 提取并规整 usageMetadata；字段缺失或不一致时总数按输入 + 输出推导。
func (f *realtimeGeminiFrame) usage() (Usage, bool) {
	if f.UsageMetadata == nil {
		return Usage{}, false
	}
	m := f.UsageMetadata
	return normalizeRealtimeUsage(m.PromptTokenCount, m.ResponseTokenCount, m.TotalTokenCount, m.CachedContentTokenCount), true
}

// ObserveOpenAI 旁路解析一条 openai-realtime 上游帧：仅 response.done.response.usage
// 构成单次响应用量，逐条累加为会话用量。
func (a *RealtimeUsageAccumulator) ObserveOpenAI(frame []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()

	var parsed openAIUsageFrame
	if err := json.Unmarshal(frame, &parsed); err != nil {
		slog.Debug("realtime usage frame ignored", slog.String("protocol", "openai-realtime"), slog.String("reason", "invalid json"))
		return
	}
	if parsed.Type != "response.done" || parsed.Response.Usage == nil {
		return
	}
	u := parsed.Response.Usage
	usage := normalizeRealtimeUsage(u.InputTokens, u.OutputTokens, u.TotalTokens, u.InputTokenDetails.CachedTokens)
	a.session = addRealtimeUsage(a.session, usage)
	a.pendingDelta = addRealtimeUsage(a.pendingDelta, usage)
}

// ObserveGemini 旁路解析一条 gemini-live 上游帧，按 Mode 选择累计或快照策略。
// 累计口径：会话取最后非空累计值，delta 为相邻快照差值；
// 快照口径：会话逐帧累加，delta 为当帧（或边界归属的）单次用量，carry 不重复计数。
func (a *RealtimeUsageAccumulator) ObserveGemini(frame []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()

	var parsed realtimeGeminiFrame
	if err := json.Unmarshal(frame, &parsed); err != nil {
		slog.Debug("realtime usage frame ignored", slog.String("protocol", "gemini-live"), slog.String("reason", "invalid json"))
		return
	}
	usage, hasUsage := parsed.usage()
	boundary := parsed.responseBoundary()
	switch a.Mode {
	case RealtimeUsageSnapshot:
		a.observeGeminiSnapshot(usage, hasUsage, boundary)
	default:
		// 未知取值按累计口径保守处理；默认口径须由调用方显式注入。
		a.observeGeminiCumulative(usage, hasUsage)
	}
}

// observeGeminiCumulative 实现连接内累计策略。
func (a *RealtimeUsageAccumulator) observeGeminiCumulative(usage Usage, hasUsage bool) {
	if !hasUsage || isZeroRealtimeUsage(usage) {
		return
	}
	a.pendingDelta = addRealtimeUsage(a.pendingDelta, subRealtimeUsage(usage, a.session))
	a.session = usage
}

// observeGeminiSnapshot 实现每次响应快照策略：pending 保存当前响应的最新快照，
// 相同快照在 IN_PROGRESS carry 帧与边界帧重复出现时都不产生新的差值，
// 只在响应边界把该快照结算一次到会话。
func (a *RealtimeUsageAccumulator) observeGeminiSnapshot(usage Usage, hasUsage, boundary bool) {
	if !hasUsage || isZeroRealtimeUsage(usage) {
		if boundary && a.pendingSeen {
			a.commitPending()
		}
		return
	}
	if a.pendingSeen && equalRealtimeUsage(usage, a.pending) {
		// IN_PROGRESS carry / 边界帧重复携带同一快照：差值已在首次携带时暂存，
		// 此处只能结算会话，不能再往 pendingDelta 叠加一次。
		if boundary {
			a.commitPending()
		}
		return
	}
	if a.pendingSeen {
		a.commitPending()
	}
	a.pending = usage
	a.pendingSeen = true
	a.pendingDelta = addRealtimeUsage(a.pendingDelta, usage)
	if boundary {
		a.commitPending()
	}
}

// commitPending 把当前响应的快照结算进会话用量（调用方持有锁）。
func (a *RealtimeUsageAccumulator) commitPending() {
	a.session = addRealtimeUsage(a.session, a.pending)
	a.pending = Usage{}
	a.pendingSeen = false
}

// Session 返回会话累计用量；快照口径下包含尚未在边界结算的当前响应快照。
func (a *RealtimeUsageAccumulator) Session() Usage {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Mode == RealtimeUsageSnapshot && a.pendingSeen {
		return addRealtimeUsage(a.session, a.pending)
	}
	return a.session
}

// ResponseDelta 取走（并清空）暂存的单次响应用量，供桥接在生成 response.done 时填 usage。
// 多次观察帧之间未取走的差值会合并；无用量帧不产生增量，读取两次的第二次为 0。
// 取消轮若不需要发出 response.done，也应调用一次以丢弃，避免用量拖到下一响应。
func (a *RealtimeUsageAccumulator) ResponseDelta() Usage {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := a.pendingDelta
	a.pendingDelta = Usage{}
	return d
}

// normalizeRealtimeUsage 规整各协议的 token 字段：负数按 0，
// 总数缺失或与输入 + 输出不一致时按输入 + 输出推导。
func normalizeRealtimeUsage(prompt, completion, total, cached int) Usage {
	if prompt < 0 {
		prompt = 0
	}
	if completion < 0 {
		completion = 0
	}
	if cached < 0 {
		cached = 0
	}
	if total <= 0 || total != prompt+completion {
		total = prompt + completion
	}
	return Usage{
		PromptTokens:          prompt,
		CompletionTokens:      completion,
		TotalTokens:           total,
		PromptCacheReadTokens: cached,
	}
}

func addRealtimeUsage(a, b Usage) Usage {
	return Usage{
		PromptTokens:          a.PromptTokens + b.PromptTokens,
		CompletionTokens:      a.CompletionTokens + b.CompletionTokens,
		TotalTokens:           a.TotalTokens + b.TotalTokens,
		PromptCacheReadTokens: a.PromptCacheReadTokens + b.PromptCacheReadTokens,
	}
}

// subRealtimeUsage 计算相邻累计快照差值，计数器回退时按 0 处理。
func subRealtimeUsage(a, b Usage) Usage {
	delta := func(x, y int) int {
		if x <= y {
			return 0
		}
		return x - y
	}
	return Usage{
		PromptTokens:          delta(a.PromptTokens, b.PromptTokens),
		CompletionTokens:      delta(a.CompletionTokens, b.CompletionTokens),
		TotalTokens:           delta(a.TotalTokens, b.TotalTokens),
		PromptCacheReadTokens: delta(a.PromptCacheReadTokens, b.PromptCacheReadTokens),
	}
}

func isZeroRealtimeUsage(u Usage) bool {
	return u.PromptTokens == 0 && u.CompletionTokens == 0 && u.TotalTokens == 0 && u.PromptCacheReadTokens == 0
}

func equalRealtimeUsage(a, b Usage) bool {
	return a.PromptTokens == b.PromptTokens &&
		a.CompletionTokens == b.CompletionTokens &&
		a.TotalTokens == b.TotalTokens &&
		a.PromptCacheReadTokens == b.PromptCacheReadTokens
}
