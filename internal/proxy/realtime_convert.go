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

// 本文件实现 OpenAI Realtime 入口 → gemini-live 上游的单向桥接状态机：
// 唯一 setup 与字段映射、两张事件映射表、决议 1 的包装事件与本地取消状态机。
// 状态机是纯函数式的（不读写连接），所有对外方法自带锁，供两个方向的帧循环并发调用；
// 会话循环的接线、关闭码落地与用量记账由会话层完成，本文件不发起网络调用、不落盘音频。

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/coder/websocket"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/provider"
)

// realtimeBridgeCallIDLimit 是 call_id → name 有界 LRU 映射的容量。
const realtimeBridgeCallIDLimit = 64

// 桥接不可恢复错误的哨兵值；会话层用 RealtimeBridgeCloseCode 归类关闭码。
// 文案只描述错误类别，不携带上游响应体、密钥或完整帧体。
var (
	ErrRealtimeBridgeInvalidFrame        = errors.New("realtime bridge: invalid client frame")
	ErrRealtimeBridgeBufferOverflow      = errors.New("realtime bridge: buffer overflow")
	ErrRealtimeBridgeUpstreamFrame       = errors.New("realtime bridge: invalid upstream frame")
	ErrRealtimeBridgeUpstreamAudioFormat = errors.New("realtime bridge: unsupported upstream audio format")
	ErrRealtimeBridgeGoAway              = errors.New("realtime bridge: upstream go away")
)

// realtimeBridgeSetupFrames 明确区分超时 setup 的两个方向，避免把 OpenAI 事件误发上游。
// Upstream 只有唯一一条 Gemini setup；Client 只有紧随其后发给客户端的 session.created。
type realtimeBridgeSetupFrames struct {
	Upstream [][]byte
	Client   [][]byte
}

// RealtimeBridgeCloseCode 把桥接错误归为 §6.8 的关闭码：客户端非法帧 1007、
// 桥接缓冲超限 1009、上游异常 1011；未知错误按上游异常保守处理。
func RealtimeBridgeCloseCode(err error) websocket.StatusCode {
	switch {
	case errors.Is(err, ErrRealtimeBridgeInvalidFrame):
		return websocket.StatusInvalidFramePayloadData
	case errors.Is(err, ErrRealtimeBridgeBufferOverflow):
		return websocket.StatusMessageTooBig
	default:
		return websocket.StatusInternalError
	}
}

// realtimeBridge 是一次桥接会话的全部状态。
type realtimeBridge struct {
	mu sync.Mutex

	model       string
	usage       *provider.RealtimeUsageAccumulator
	bufferBytes int64

	// 会话建立：setup 只生成一次；setupComplete 前的内容帧按字节缓冲。
	setupSent            bool
	setupComplete        bool
	appliedSessionUpdate bool
	appliedSession       map[string]any
	clientModel          string
	autoDetection        bool
	activityStarted      bool
	closed               bool
	overflowed           bool
	pending              [][]byte
	pendingBytes         int64
	queuedUpstream       [][]byte

	// 事件标识与会话标识；同一响应内包装事件共享这些标识，跨响应唯一。
	nextID          int
	sessionID       string
	lastResponseID  string
	lastInputItemID string

	// 当前响应状态。
	responseOpen     bool
	responseID       string
	itemID           string
	partID           string
	partType         string
	partOpen         bool
	transcript       string
	transcriptSeen   bool
	inputTranscript  string
	awaitingResponse bool

	// 本地取消后的丢弃态：上游输出一律不转换，等边界帧消费。
	dropRound bool

	// call_id → name 有界 LRU。
	callNames map[string]string
	callOrder []string
}

// newRealtimeBridge 按上游 ModelID、用量口径与缓冲上限创建状态机。
// bufferBytes <= 0 时使用可注入的 provider.RealtimeBridgeBufferBytes。
func newRealtimeBridge(upstreamModelID string, mode provider.RealtimeUsageMode, bufferBytes int64) *realtimeBridge {
	if bufferBytes <= 0 {
		bufferBytes = provider.RealtimeBridgeBufferBytes
	}
	return &realtimeBridge{
		model:         "models/" + strings.TrimPrefix(upstreamModelID, "models/"),
		usage:         provider.NewRealtimeUsageAccumulator(mode),
		bufferBytes:   bufferBytes,
		autoDetection: true,
		callNames:     make(map[string]string),
	}
}

// Usage 返回会话累计用量（会话结束时记账取该值，与客户端事件解耦）。
func (b *realtimeBridge) Usage() provider.Usage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.usage.Session()
}

// SetupTimeoutFrames 在 realtimeSetupTimeout 到期且无客户端首帧时生成唯一 setup。
// 返回值按方向分组：Upstream 写上游、Client 写客户端，调用方无需依赖帧顺序约定。
func (b *realtimeBridge) SetupTimeoutFrames() realtimeBridgeSetupFrames {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.setupSent {
		return realtimeBridgeSetupFrames{}
	}
	b.setupSent = true
	return realtimeBridgeSetupFrames{
		Upstream: [][]byte{b.defaultSetup()},
		Client:   [][]byte{b.sessionEvent("session.created")},
	}
}

// ClientFrame 处理一条 OpenAI Realtime 客户端帧：
// setup 是唯一的首条上游 setup（可空），upstream 是转换后的 Gemini 消息，
// client 是发给客户端的 OpenAI 事件，err 非空表示需要按 RealtimeBridgeCloseCode 关闭。
func (b *realtimeBridge) ClientFrame(frame []byte) (setup []byte, upstream [][]byte, client [][]byte, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, nil, nil, nil
	}
	if b.overflowed {
		return nil, nil, [][]byte{bridgeErrorEvent("message_too_large", "bridge buffer exceeds the maximum size")}, ErrRealtimeBridgeBufferOverflow
	}
	obj, ok := bridgeJSONObject(frame)
	if !ok {
		return nil, nil, [][]byte{bridgeErrorEvent("invalid_frame", "invalid realtime frame")}, ErrRealtimeBridgeInvalidFrame
	}
	typ, _ := obj["type"].(string)
	if !b.setupSent {
		if typ == "session.update" {
			fields := bridgeSessionFields(obj)
			b.clientModel = bridgeClientModel(obj)
			b.appliedSessionUpdate = true
			b.appliedSession = fields
			b.autoDetection = bridgeAutoDetection(fields)
			setup, client = b.buildSetup(fields)
			b.setupSent = true
			client = append(client, b.sessionEvent("session.created"))
			return setup, nil, client, nil
		}
		b.setupSent = true
		setup = b.defaultSetup()
		client = append(client, b.sessionEvent("session.created"))
	}
	if typ == "session.update" {
		// 后续 session.update 一律回 error，不发送第二个 setup、不改配置。
		logger.Debug("realtime bridge session update ignored", "reason", "setup_already_sent")
		return setup, nil, append(client, bridgeErrorEvent("session_update_not_supported", "session configuration cannot be updated after setup")), nil
	}
	if !b.setupComplete {
		switch typ {
		case "input_audio_buffer.clear":
			// 只丢弃本地缓冲，不撤回已发出的音频。
			b.pending = nil
			b.pendingBytes = 0
			return setup, nil, client, nil
		case "response.cancel":
			// setupComplete 前若已有缓冲内容帧，客户端同样在等待响应。
			if len(b.pending) > 0 {
				b.awaitingResponse = true
			}
			return setup, nil, append(client, b.cancel(obj)...), nil
		default:
			if overflowEvents, overflowErr := b.bufferClientFrame(frame); overflowErr != nil {
				return setup, nil, append(client, overflowEvents...), overflowErr
			}
			return setup, nil, client, nil
		}
	}
	u, c := b.clientEvent(obj)
	return setup, u, append(client, c...), nil
}

// UpstreamFrame 把一条 Gemini Live 上游消息转换成 OpenAI 事件；
// 需要冲刷的客户端帧转换结果由 DrainUpstream 取走上送。
func (b *realtimeBridge) UpstreamFrame(frame []byte) ([][]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, nil
	}
	obj, ok := bridgeJSONObject(frame)
	if !ok {
		return [][]byte{bridgeErrorEvent("server_error", "upstream realtime session failed")}, ErrRealtimeBridgeUpstreamFrame
	}
	// 上游用量一律先旁路解析，转换与取消逻辑只负责取走差值。
	b.usage.ObserveGemini(frame)

	if _, ok := obj["goAway"]; ok {
		return [][]byte{bridgeErrorEvent("server_error", "upstream realtime session ended")}, ErrRealtimeBridgeGoAway
	}
	if _, ok := obj["sessionResumptionUpdate"]; ok {
		logger.Debug("realtime bridge message ignored", "reason", "session_resumption_update")
		return nil, nil
	}
	if _, ok := obj["setupComplete"]; ok {
		return b.onSetupComplete(), nil
	}
	sc, _ := obj["serverContent"].(map[string]any)
	toolCall, hasToolCall := obj["toolCall"].(map[string]any)
	boundary := hasToolCall || bridgeBool(sc, "turnComplete") || bridgeBool(sc, "interrupted")
	if b.dropRound {
		// 丢弃态下只消费边界，不重复 done，并把取消轮用量差值丢弃。
		if boundary {
			b.usage.ResponseDelta()
			b.dropRound = false
			b.awaitingResponse = false
			b.inputTranscript = ""
		}
		return nil, nil
	}
	// 一帧可能同时带 serverContent 与 toolCall：先转换模型输出与转录，
	// 再补工具调用 item，最后统一在边界结束响应，避免丢失同帧内容或重复 response.done。
	events, err := b.serverContentEvents(sc)
	if err != nil {
		return events, err
	}
	if hasToolCall {
		events = append(events, b.toolCallItems(toolCall)...)
	}
	interrupted := bridgeBool(sc, "interrupted")
	turnComplete := bridgeBool(sc, "turnComplete")
	switch {
	case interrupted && b.responseOpen:
		events = append(events, b.finishResponse("cancelled")...)
	case turnComplete:
		if b.responseOpen {
			events = append(events, b.finishResponse("completed")...)
		} else if b.inputTranscript != "" {
			events = append(events, b.event("conversation.item.input_audio_transcription.completed", map[string]any{
				"item_id": b.inputItemID(), "content_index": 0, "transcript": b.inputTranscript,
			}))
			b.inputTranscript = ""
		}
	case hasToolCall && b.responseOpen:
		// toolCall 单独到达即构成响应边界。
		events = append(events, b.responseDone("completed", b.usage.ResponseDelta()))
		b.lastResponseID = b.responseID
		b.clearResponse()
	}
	return events, nil
}

// UpstreamClosed 在上游 101 后立刻关闭（从未 setupComplete）时给出脱敏错误事件，
// 并丢弃缓冲；关闭码由会话层按上游故障归类。桥接自身不持有 goroutine，不会挂死。
func (b *realtimeBridge) UpstreamClosed() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	b.pending = nil
	b.pendingBytes = 0
	b.queuedUpstream = nil
	if b.setupSent && !b.setupComplete {
		return [][]byte{bridgeErrorEvent("server_error", "upstream realtime session failed")}
	}
	return nil
}

// DrainUpstream 取走并清空 setupComplete 冲刷产生的上游消息；
// 会话层在每次 ClientFrame / UpstreamFrame 之后调用一次即可保序上送。
func (b *realtimeBridge) DrainUpstream() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.queuedUpstream
	b.queuedUpstream = nil
	return out
}

// bufferClientFrame 按原始帧字节数缓冲；超限回 error 事件并返回 1009 哨兵错误。
func (b *realtimeBridge) bufferClientFrame(frame []byte) ([][]byte, error) {
	size := int64(len(frame))
	if b.pendingBytes+size > b.bufferBytes {
		b.overflowed = true
		return [][]byte{bridgeErrorEvent("message_too_large", "bridge buffer exceeds the maximum size")}, ErrRealtimeBridgeBufferOverflow
	}
	b.pending = append(b.pending, append([]byte(nil), frame...))
	b.pendingBytes += size
	return nil, nil
}

// onSetupComplete 确认配置并按原顺序冲刷缓冲帧；上游消息排队由 DrainUpstream 取走。
func (b *realtimeBridge) onSetupComplete() [][]byte {
	b.setupComplete = true
	var events [][]byte
	if b.appliedSessionUpdate {
		events = append(events, b.sessionEvent("session.updated"))
	}
	pending := b.pending
	b.pending = nil
	b.pendingBytes = 0
	for _, frame := range pending {
		obj, ok := bridgeJSONObject(frame)
		if !ok {
			continue
		}
		u, c := b.clientEvent(obj)
		events = append(events, c...)
		b.queuedUpstream = append(b.queuedUpstream, u...)
	}
	return events
}

// defaultSetup 是唯一不带可选字段的默认配置：只指定 model 与 ["AUDIO"]，
// 不设置 realtimeInputConfig，即 Gemini 默认自动活动检测开启。
func (b *realtimeBridge) defaultSetup() []byte {
	return bridgeJSON(map[string]any{
		"setup": map[string]any{
			"model":            b.model,
			"generationConfig": map[string]any{"responseModalities": []string{"AUDIO"}},
		},
	})
}

// buildSetup 按 §6.6 字段映射表生成唯一 setup；非法字段回 error 事件并丢弃该字段，
// 不静默转发，也不因可恢复错误中断会话。
func (b *realtimeBridge) buildSetup(fields map[string]any) ([]byte, [][]byte) {
	setup := map[string]any{"model": b.model}
	gc := map[string]any{"responseModalities": []string{"AUDIO"}}
	setup["generationConfig"] = gc
	var client [][]byte
	addError := func(code, message string) {
		client = append(client, bridgeErrorEvent(code, message))
	}
	known := map[string]bool{
		"instructions": true, "tools": true, "voice": true, "modalities": true,
		"output_modalities": true, "max_response_output_tokens": true, "temperature": true,
		"top_p": true, "top_k": true, "turn_detection": true, "input_audio_format": true,
		"output_audio_format": true, "input_audio_transcription": true,
		"output_audio_transcription": true, "audio": true,
	}
	for key := range fields {
		if !known[key] {
			logger.Debug("realtime bridge session field ignored", "field", key)
		}
	}

	if raw, ok := fields["instructions"]; ok && raw != nil {
		if text, ok := raw.(string); ok {
			setup["systemInstruction"] = map[string]any{"parts": []any{map[string]any{"text": text}}}
		} else {
			addError("invalid_session_config", "instructions must be a string")
		}
	}
	if raw, ok := fields["tools"]; ok && raw != nil {
		items, ok := raw.([]any)
		if !ok {
			addError("invalid_session_config", "tools must be an array")
		} else {
			decls := make([]any, 0, len(items))
			for _, item := range items {
				tool, ok := item.(map[string]any)
				if !ok || tool["type"] != "function" {
					addError("unsupported_tool_type", "only function tools are supported")
					continue
				}
				decl := map[string]any{}
				for _, key := range []string{"name", "description", "parameters"} {
					if v, ok := tool[key]; ok {
						decl[key] = v
					}
				}
				decls = append(decls, decl)
			}
			if len(decls) > 0 {
				setup["tools"] = []any{map[string]any{"functionDeclarations": decls}}
			}
		}
	}
	if raw, ok := fields["voice"]; ok && raw != nil {
		if voice, ok := raw.(string); ok {
			gc["speechConfig"] = map[string]any{
				"voiceConfig": map[string]any{
					"prebuiltVoiceConfig": map[string]any{"voiceName": voice},
				},
			}
		} else {
			addError("invalid_session_config", "voice must be a string")
		}
	}
	for _, key := range []string{"modalities", "output_modalities"} {
		raw, ok := fields[key]
		if !ok || raw == nil {
			continue
		}
		values, ok := raw.([]any)
		if !ok {
			addError("invalid_session_config", key+" must be an array")
			continue
		}
		mods := make([]string, 0, len(values))
		for _, v := range values {
			switch v {
			case "text":
				mods = append(mods, "TEXT")
			case "audio":
				mods = append(mods, "AUDIO")
			default:
				addError("unsupported_modality", "unsupported output modality")
			}
		}
		if len(mods) > 0 {
			gc["responseModalities"] = mods
		}
	}
	for key, target := range map[string]string{
		"max_response_output_tokens": "maxOutputTokens",
		"temperature":                "temperature",
		"top_p":                      "topP",
		"top_k":                      "topK",
	} {
		raw, ok := fields[key]
		if !ok || raw == nil {
			continue
		}
		if num, ok := raw.(float64); ok {
			gc[target] = num
		} else {
			addError("invalid_session_config", key+" must be a number")
		}
	}
	b.applyTurnDetection(setup, fields, addError)
	b.applyAudioConfig(setup, fields, addError)
	return bridgeJSON(map[string]any{"setup": setup}), client
}

// applyTurnDetection 映射 VAD 配置；关闭自动检测的唯一入口是首帧 turn_detection: null
// （或 server_vad 的 create_response=false），语义字段 Gemini 没有对应项故忽略。
func (b *realtimeBridge) applyTurnDetection(setup map[string]any, fields map[string]any, addError func(string, string)) {
	raw, ok := fields["turn_detection"]
	if !ok {
		return
	}
	if raw == nil {
		setup["realtimeInputConfig"] = map[string]any{
			"automaticActivityDetection": map[string]any{"disabled": true},
		}
		return
	}
	cfg, ok := raw.(map[string]any)
	if !ok {
		addError("invalid_session_config", "turn_detection must be an object or null")
		return
	}
	typ, _ := cfg["type"].(string)
	switch typ {
	case "server_vad":
		aad := map[string]any{}
		for key, target := range map[string]string{
			"silence_duration_ms": "silenceDurationMs",
			"prefix_padding_ms":   "prefixPaddingMs",
		} {
			if v, ok := cfg[key].(float64); ok {
				aad[target] = v
			}
		}
		if cfg["create_response"] == false {
			aad["disabled"] = true
		}
		if len(aad) > 0 {
			setup["realtimeInputConfig"] = map[string]any{"automaticActivityDetection": aad}
		}
	case "semantic_vad":
		// 仅按自动检测启用处理；Gemini 没有的语义字段忽略并记录 debug 日志。
		logger.Debug("realtime bridge vad field ignored", "type", typ, "reason", "semantic_fields_unsupported")
	default:
		addError("unsupported_turn_detection", "unsupported turn_detection type")
	}
}

// applyAudioConfig 校验音频格式并启用转录；音频只接受 PCM16 24 kHz。
func (b *realtimeBridge) applyAudioConfig(setup map[string]any, fields map[string]any, addError func(string, string)) {
	checkFormat := func(raw any) {
		switch v := raw.(type) {
		case string:
			if v != "pcm16" && v != "audio/pcm" {
				addError("unsupported_audio_format", "only pcm16 24 kHz audio is supported")
			}
		case map[string]any:
			typ, _ := v["type"].(string)
			if typ != "pcm16" && typ != "audio/pcm" {
				addError("unsupported_audio_format", "only pcm16 24 kHz audio is supported")
				return
			}
			if rate, ok := v["rate"].(float64); ok && rate != 24000 {
				addError("unsupported_audio_format", "only pcm16 24 kHz audio is supported")
			}
		default:
			addError("unsupported_audio_format", "only pcm16 24 kHz audio is supported")
		}
	}
	for _, key := range []string{"input_audio_format", "output_audio_format"} {
		if raw, ok := fields[key]; ok && raw != nil {
			checkFormat(raw)
		}
	}
	enable := func(key string, raw any) {
		if raw == nil {
			return
		}
		if obj, ok := raw.(map[string]any); ok {
			if len(obj) == 0 {
				return
			}
		}
		setup[key] = map[string]any{}
	}
	if raw, ok := fields["input_audio_transcription"]; ok {
		enable("inputAudioTranscription", raw)
	}
	if raw, ok := fields["output_audio_transcription"]; ok {
		enable("outputAudioTranscription", raw)
	}
	if audio, ok := fields["audio"].(map[string]any); ok {
		if in, ok := audio["input"].(map[string]any); ok {
			if raw, ok := in["format"]; ok && raw != nil {
				checkFormat(raw)
			}
			if raw, ok := in["transcription"]; ok {
				enable("inputAudioTranscription", raw)
			}
		}
		if out, ok := audio["output"].(map[string]any); ok {
			if raw, ok := out["format"]; ok && raw != nil {
				checkFormat(raw)
			}
			if raw, ok := out["transcription"]; ok {
				enable("outputAudioTranscription", raw)
			}
		}
	}
}

// bridgeAutoDetection 从首帧配置推导自动活动检测是否开启。
func bridgeAutoDetection(fields map[string]any) bool {
	raw, ok := fields["turn_detection"]
	if !ok {
		return true
	}
	if raw == nil {
		return false
	}
	cfg, ok := raw.(map[string]any)
	if !ok {
		return true
	}
	return cfg["create_response"] != false
}

// bridgeSessionFields 兼容 GA 的 session 对象与旧版顶层字段，忽略客户端 model。
func bridgeSessionFields(obj map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range obj {
		if key == "type" || key == "event_id" || key == "model" || key == "session" {
			continue
		}
		out[key] = value
	}
	if session, ok := obj["session"].(map[string]any); ok {
		for key, value := range session {
			if key == "model" {
				continue
			}
			out[key] = value
		}
	}
	return out
}

// bridgeJSONObject 只解析 JSON 对象，不记录帧体内容。
func bridgeJSONObject(frame []byte) (map[string]any, bool) {
	var obj map[string]any
	if err := json.Unmarshal(frame, &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

func bridgeBool(obj map[string]any, key string) bool {
	v, _ := obj[key].(bool)
	return v
}

// bridgeJSON 编码桥接帧；编码失败按 debug 记录并返回 nil，调用方跳过 nil 帧。
func bridgeJSON(v any) []byte {
	frame, err := json.Marshal(v)
	if err != nil {
		logger.Debug("realtime bridge frame encode failed", "reason", "marshal_error")
		return nil
	}
	return frame
}

// bridgeErrorEvent 复用会话层唯一的 GA error 事件生成逻辑（realtimeErrorFrame），
// 保证分类与 §6.8 一致；文案必须英文且不含上游细节。
func bridgeErrorEvent(code, message string) []byte {
	status := http.StatusBadRequest
	closeCode := websocket.StatusInvalidFramePayloadData
	switch code {
	case "server_error":
		status = http.StatusBadGateway
		closeCode = websocket.StatusInternalError
	case "message_too_large":
		status = http.StatusRequestEntityTooLarge
		closeCode = websocket.StatusMessageTooBig
	}
	frame, err := realtimeErrorFrame(KindRealtime, closeCode, &admissionFailure{Status: status, Message: message})
	if err != nil {
		logger.Debug("realtime bridge error event encode failed", "reason", "marshal_error")
		return nil
	}
	return frame
}

// event 生成带 type 的 OpenAI 事件；fields 里的 type 优先使用传入值。
func (b *realtimeBridge) event(typ string, fields map[string]any) []byte {
	out := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		out[k] = v
	}
	out["type"] = typ
	return bridgeJSON(out)
}

// sessionEvent 生成 GA 结构的 session.created / session.updated：会话配置包在 session 对象内，
// 且不把上游 ModelID 回显给客户端。
func (b *realtimeBridge) sessionEvent(typ string) []byte {
	if b.sessionID == "" {
		b.sessionID = b.nextIDValue("sess")
	}
	session := map[string]any{
		"id": b.sessionID, "object": "realtime.session",
		"modalities": []string{"text", "audio"},
	}
	if b.clientModel != "" {
		session["model"] = b.clientModel
	}
	for key, value := range b.appliedSession {
		session[key] = value
	}
	return b.event(typ, map[string]any{"session": session})
}

// bridgeClientModel 只用于 GA session 事件的回显；setup.model 始终用上游 ModelID。
func bridgeClientModel(obj map[string]any) string {
	if model, ok := obj["model"].(string); ok && model != "" {
		return model
	}
	if session, ok := obj["session"].(map[string]any); ok {
		if model, ok := session["model"].(string); ok {
			return model
		}
	}
	return ""
}

// nextIDValue 生成会话内唯一标识；各包装事件共享该计数，跨响应不复用。
func (b *realtimeBridge) nextIDValue(prefix string) string {
	b.nextID++
	return fmt.Sprintf("%s_%03d", prefix, b.nextID)
}

// ---- 客户端事件 → Gemini 消息 ----

// clientEvent 转换一条已建立 setup 且 setupComplete 已到达的客户端帧。
func (b *realtimeBridge) clientEvent(obj map[string]any) (upstream, client [][]byte) {
	typ, _ := obj["type"].(string)
	up := func(v any) { upstream = append(upstream, bridgeJSON(v)) }
	switch typ {
	case "input_audio_buffer.append":
		audio, ok := obj["audio"].(string)
		if !ok || audio == "" {
			return nil, [][]byte{bridgeErrorEvent("invalid_audio_payload", "audio must be a base64 string")}
		}
		if _, decErr := base64.StdEncoding.DecodeString(audio); decErr != nil {
			return nil, [][]byte{bridgeErrorEvent("invalid_audio_payload", "audio must be valid base64")}
		}
		// 只校验并原样转发 PCM16 24 kHz base64，不转码、不缓存音频内容。
		if !b.autoDetection && !b.activityStarted {
			// 手动检测模式下用 activityStart 包住音频输入。
			up(map[string]any{"realtimeInput": map[string]any{"activityStart": map[string]any{}}})
			b.activityStarted = true
		}
		up(map[string]any{"realtimeInput": map[string]any{
			"audio": map[string]any{"mimeType": "audio/pcm;rate=24000", "data": audio},
		}})
		b.awaitingResponse = true
	case "input_audio_buffer.commit", "input_audio_buffer.end":
		if b.autoDetection {
			up(map[string]any{"realtimeInput": map[string]any{"audioStreamEnd": true}})
		} else {
			up(b.activityEnd())
		}
		b.awaitingResponse = true
	case "response.create":
		if b.autoDetection {
			// 已文档化限制：自动检测模式不上送，由 Gemini 自动检测驱动回复。
			logger.Debug("realtime bridge client event ignored", "type", typ, "reason", "automatic_activity_detection")
		} else {
			// 纯文本客户端唯一可执行路径：response.create 以 activityStart/activityEnd
			// 包出一次手动活动，向 Gemini 发手动结束信号驱动回复。
			if !b.activityStarted {
				up(map[string]any{"realtimeInput": map[string]any{"activityStart": map[string]any{}}})
			}
			up(b.activityEnd())
		}
		b.awaitingResponse = true
	case "input_audio_buffer.clear":
		logger.Debug("realtime bridge client event ignored", "type", typ, "reason", "local_buffer_only")
	case "conversation.item.create":
		upstream, client = b.conversationItemCreate(obj)
		b.awaitingResponse = true
	case "response.cancel":
		client = b.cancel(obj)
	case "session.update":
		client = [][]byte{bridgeErrorEvent("session_update_not_supported", "session configuration cannot be updated after setup")}
	default:
		logger.Debug("realtime bridge client event ignored", "type", typ, "reason", "unmapped_event")
	}
	return upstream, client
}

// activityEnd 生成手动活动结束信号并复位 activityStart 状态。
func (b *realtimeBridge) activityEnd() map[string]any {
	b.activityStarted = false
	return map[string]any{"realtimeInput": map[string]any{"activityEnd": map[string]any{}}}
}

// conversationItemCreate 转换用户文本与 function_call_output，并补齐 conversation.item.added。
func (b *realtimeBridge) conversationItemCreate(obj map[string]any) (upstream, client [][]byte) {
	item, ok := obj["item"].(map[string]any)
	if !ok {
		return nil, [][]byte{bridgeErrorEvent("invalid_conversation_item", "item must be an object")}
	}
	typ, _ := item["type"].(string)
	if typ == "" {
		typ = "message"
	}
	if item["id"] == nil {
		item["id"] = b.nextIDValue("item")
	}
	b.lastInputItemID, _ = item["id"].(string)
	added := b.event("conversation.item.added", map[string]any{"item": item})
	switch typ {
	case "message":
		texts := make([]any, 0)
		if content, ok := item["content"].([]any); ok {
			for _, part := range content {
				p, ok := part.(map[string]any)
				if !ok {
					continue
				}
				text, ok := p["text"].(string)
				if !ok {
					continue
				}
				texts = append(texts, map[string]any{"text": text})
			}
		}
		if len(texts) == 0 {
			return nil, [][]byte{bridgeErrorEvent("invalid_conversation_item", "user text item is required")}
		}
		upstream = append(upstream, bridgeJSON(map[string]any{
			"clientContent": map[string]any{
				"turns":        []any{map[string]any{"role": "user", "parts": texts}},
				"turnComplete": true,
			},
		}))
		return upstream, [][]byte{added}
	case "function_call_output":
		callID, _ := item["call_id"].(string)
		output, _ := item["output"].(string)
		name, ok := b.callName(callID)
		if !ok {
			return nil, [][]byte{bridgeErrorEvent("unknown_call_id", "unknown function call id")}
		}
		response := map[string]any{}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(output), &parsed); err == nil && parsed != nil {
			response = parsed
		} else {
			response["result"] = output
		}
		upstream = append(upstream, bridgeJSON(map[string]any{
			"toolResponse": map[string]any{
				"functionResponses": []any{map[string]any{
					"id": callID, "name": name, "response": response,
				}},
			},
		}))
		return upstream, [][]byte{added}
	default:
		return nil, [][]byte{bridgeErrorEvent("unsupported_conversation_item", "unsupported conversation item type")}
	}
}

// cancel 实现本地取消状态机：不上送上游，只发本地事件并进入丢弃态。
func (b *realtimeBridge) cancel(obj map[string]any) [][]byte {
	responseID, _ := obj["response_id"].(string)
	if !b.responseOpen {
		if responseID != "" && responseID != b.lastResponseID {
			return [][]byte{bridgeErrorEvent("response_not_found", "response not found")}
		}
		if b.awaitingResponse {
			// 客户端正在等待响应：置丢弃标志，等上游边界帧到达再恢复。
			b.dropRound = true
		}
		b.awaitingResponse = false
		return nil
	}
	if responseID != "" && responseID != b.responseID {
		return [][]byte{bridgeErrorEvent("response_not_found", "response not found")}
	}
	var events [][]byte
	if b.partOpen {
		events = append(events, b.closePart("incomplete")...)
	}
	events = append(events, b.responseDone("cancelled", b.usage.ResponseDelta()))
	b.lastResponseID = b.responseID
	b.clearResponse()
	b.dropRound = true
	b.awaitingResponse = false
	return events
}

// ---- Gemini 上游消息 → OpenAI 事件 ----

// serverContentEvents 处理 serverContent 的 parts、转录与 generationComplete；
// turnComplete / interrupted 边界由 UpstreamFrame 在补齐 toolCall 之后统一收口。
func (b *realtimeBridge) serverContentEvents(sc map[string]any) ([][]byte, error) {
	var events [][]byte
	if modelTurn, ok := sc["modelTurn"].(map[string]any); ok {
		parts, _ := modelTurn["parts"].([]any)
		for _, raw := range parts {
			part, ok := raw.(map[string]any)
			if !ok || bridgeBool(part, "thought") {
				continue
			}
			if text, ok := part["text"].(string); ok {
				events = append(events, b.ensureResponse("text")...)
				events = append(events, b.deltaEvent("response.output_text.delta", "delta", text))
				continue
			}
			if inline, ok := part["inlineData"].(map[string]any); ok {
				mime, _ := inline["mimeType"].(string)
				data, _ := inline["data"].(string)
				if !bridgePCM24k(mime) {
					return append(events, bridgeErrorEvent("server_error", "upstream realtime audio format is unsupported")), ErrRealtimeBridgeUpstreamAudioFormat
				}
				if _, err := base64.StdEncoding.DecodeString(data); err != nil {
					return append(events, bridgeErrorEvent("server_error", "upstream realtime audio format is unsupported")), ErrRealtimeBridgeUpstreamAudioFormat
				}
				events = append(events, b.ensureResponse("audio")...)
				events = append(events, b.deltaEvent("response.output_audio.delta", "delta", data))
			}
		}
	}
	for _, key := range []string{"inputTranscription", "inputAudioTranscription"} {
		if tr, ok := sc[key].(map[string]any); ok {
			text, _ := tr["text"].(string)
			if text == "" {
				continue
			}
			itemID := b.inputItemID()
			events = append(events, b.event("conversation.item.input_audio_transcription.delta", map[string]any{
				"item_id": itemID, "content_index": 0, "delta": text,
			}))
			b.inputTranscript = text
			if bridgeBool(tr, "final") || bridgeBool(tr, "isFinal") {
				events = append(events, b.event("conversation.item.input_audio_transcription.completed", map[string]any{
					"item_id": itemID, "content_index": 0, "transcript": text,
				}))
				b.inputTranscript = ""
			}
		}
	}
	if tr, ok := sc["outputTranscription"].(map[string]any); ok {
		text, _ := tr["text"].(string)
		if text != "" {
			events = append(events, b.ensureResponse("audio")...)
			events = append(events, b.deltaEvent("response.output_audio_transcript.delta", "delta", text))
			b.transcript = text
			b.transcriptSeen = true
		}
	}
	if bridgeBool(sc, "generationComplete") && b.responseOpen {
		events = append(events, b.closePart("completed")...)
	}
	return events, nil
}

// toolCallItems 补齐 function_call 包装事件、arguments.done 与 call_id 映射；
// response.done 由 UpstreamFrame 统一在边界发送一次。
func (b *realtimeBridge) toolCallItems(toolCall map[string]any) [][]byte {
	var events [][]byte
	if b.partOpen {
		events = append(events, b.closePart("completed")...)
	}
	if !b.responseOpen {
		b.responseID = b.nextIDValue("resp")
		b.responseOpen = true
		events = append(events, b.responseCreated())
	}
	calls, _ := toolCall["functionCalls"].([]any)
	for index, raw := range calls {
		call, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id, _ := call["id"].(string)
		name, _ := call["name"].(string)
		args := call["args"]
		if args == nil {
			args = map[string]any{}
		}
		encoded, err := json.Marshal(args)
		if err != nil {
			encoded = []byte("{}")
		}
		b.rememberCallID(id, name)
		item := map[string]any{
			"id": b.nextIDValue("item"), "object": "realtime.item", "type": "function_call",
			"call_id": id, "name": name, "arguments": "", "status": "completed",
		}
		b.itemID, _ = item["id"].(string)
		events = append(events, b.event("conversation.item.added", map[string]any{"item": item}))
		events = append(events, b.event("response.output_item.added", map[string]any{
			"response_id": b.responseID, "output_index": index, "item": item,
		}))
		events = append(events, b.event("response.function_call_arguments.done", map[string]any{
			"response_id": b.responseID, "item_id": b.itemID, "output_index": index,
			"call_id": id, "name": name, "arguments": string(encoded),
		}))
	}
	return events
}

// ---- 响应包装链 ----

// ensureResponse 在每次响应的首个模型输出时补齐包装事件，不重复创建同一响应。
func (b *realtimeBridge) ensureResponse(partType string) [][]byte {
	if b.responseOpen {
		return nil
	}
	b.responseID = b.nextIDValue("resp")
	b.itemID = b.nextIDValue("item")
	b.partID = b.nextIDValue("part")
	b.partType = partType
	b.responseOpen, b.partOpen = true, true
	item := b.outputItem("in_progress")
	return [][]byte{
		b.responseCreated(),
		b.event("conversation.item.added", map[string]any{"item": item}),
		b.event("response.output_item.added", map[string]any{
			"response_id": b.responseID, "output_index": 0, "item": item,
		}),
		b.event("response.content_part.added", map[string]any{
			"response_id": b.responseID, "item_id": b.itemID, "output_index": 0,
			"content_index": 0, "part": b.partObject(),
		}),
	}
}

func (b *realtimeBridge) responseCreated() []byte {
	return b.event("response.created", map[string]any{
		"response": map[string]any{
			"id": b.responseID, "object": "realtime.response", "status": "in_progress",
			"output": []any{}, "usage": nil,
		},
	})
}

// partObject 只由当前响应状态生成，不回读已发出的 delta（音频 base64 不进包装事件）。
func (b *realtimeBridge) partObject() map[string]any {
	part := map[string]any{"id": b.partID, "type": b.partType}
	if b.partType == "audio" {
		part["audio"] = ""
	} else {
		part["text"] = ""
	}
	return part
}

// outputItem 由当前响应状态生成 conversation/response item，不含累计 delta 或音频内容。
func (b *realtimeBridge) outputItem(status string) map[string]any {
	return map[string]any{
		"id": b.itemID, "object": "realtime.item", "type": "message",
		"role": "assistant", "status": status, "content": []any{},
	}
}

func (b *realtimeBridge) deltaEvent(typ, field, value string) []byte {
	return b.event(typ, map[string]any{
		"response_id": b.responseID, "item_id": b.itemID, "output_index": 0,
		"content_index": 0, field: value,
	})
}

// closePart 以 completed / incomplete 闭合当前 content part 与 output item。
func (b *realtimeBridge) closePart(status string) [][]byte {
	if !b.partOpen {
		return nil
	}
	events := make([][]byte, 0, 5)
	if b.partType == "audio" {
		events = append(events, b.deltaEvent("response.output_audio.done", "audio", ""))
	} else {
		events = append(events, b.deltaEvent("response.output_text.done", "text", ""))
	}
	if b.transcriptSeen {
		events = append(events, b.deltaEvent("response.output_audio_transcript.done", "transcript", b.transcript))
	}
	events = append(events, b.event("response.content_part.done", map[string]any{
		"response_id": b.responseID, "item_id": b.itemID, "output_index": 0,
		"content_index": 0, "part": b.partObject(),
	}))
	events = append(events, b.event("response.output_item.done", map[string]any{
		"response_id": b.responseID, "output_index": 0, "item": b.outputItem(status),
	}))
	b.partOpen = false
	b.transcript = ""
	b.transcriptSeen = false
	return events
}

// finishResponse 结束当前响应；response.done 只发一次。
func (b *realtimeBridge) finishResponse(status string) [][]byte {
	if !b.responseOpen {
		return nil
	}
	events := b.closePart("completed")
	events = append(events, b.responseDone(status, b.usage.ResponseDelta()))
	b.lastResponseID = b.responseID
	b.clearResponse()
	return events
}

func (b *realtimeBridge) responseDone(status string, usage provider.Usage) []byte {
	return b.event("response.done", map[string]any{
		"response": map[string]any{
			"id": b.responseID, "object": "realtime.response", "status": status,
			"output": []any{}, "usage": bridgeUsageObject(usage),
		},
	})
}

func bridgeUsageObject(u provider.Usage) map[string]any {
	return map[string]any{
		"input_tokens":  u.PromptTokens,
		"output_tokens": u.CompletionTokens,
		"total_tokens":  u.TotalTokens,
		"input_token_details": map[string]any{
			"cached_tokens": u.PromptCacheReadTokens,
		},
		"output_token_details": map[string]any{},
	}
}

func (b *realtimeBridge) clearResponse() {
	b.responseOpen, b.partOpen = false, false
	b.responseID, b.itemID, b.partID, b.partType = "", "", "", ""
	b.transcript, b.inputTranscript = "", ""
	b.transcriptSeen = false
	b.awaitingResponse = false
}

func (b *realtimeBridge) inputItemID() string {
	if b.lastInputItemID == "" {
		b.lastInputItemID = b.nextIDValue("item")
	}
	return b.lastInputItemID
}

// ---- call_id → name 有界 LRU ----

func (b *realtimeBridge) rememberCallID(id, name string) {
	if id == "" || name == "" {
		return
	}
	if _, ok := b.callNames[id]; ok {
		b.touchCallID(id)
		return
	}
	b.callNames[id] = name
	b.callOrder = append(b.callOrder, id)
	for len(b.callOrder) > realtimeBridgeCallIDLimit {
		delete(b.callNames, b.callOrder[0])
		b.callOrder = b.callOrder[1:]
	}
}

func (b *realtimeBridge) callName(id string) (string, bool) {
	name, ok := b.callNames[id]
	if !ok {
		return "", false
	}
	b.touchCallID(id)
	return name, true
}

func (b *realtimeBridge) touchCallID(id string) {
	for i, candidate := range b.callOrder {
		if candidate == id {
			b.callOrder = append(b.callOrder[:i], b.callOrder[i+1:]...)
			break
		}
	}
	b.callOrder = append(b.callOrder, id)
}

// bridgePCM24k 只接受严格等于 audio/pcm;rate=24000 的 mimeType（允许空白），
// 不重采样、不转码；rate=240000 或把 rate 藏在其它参数名里都必须按错误关闭。
func bridgePCM24k(mime string) bool {
	parts := strings.Split(mime, ";")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) != "audio/pcm" {
		return false
	}
	param := strings.SplitN(strings.TrimSpace(parts[1]), "=", 2)
	return len(param) == 2 && strings.TrimSpace(param[0]) == "rate" && strings.TrimSpace(param[1]) == "24000"
}
