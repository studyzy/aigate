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

// 本文件实现 OpenAI 兼容语音合成协议（openai-speech）的上游调用：
// 请求 POST {base}/audio/speech；按 opts 决定是否注入 stream_format=sse 以解析用量，
// 响应支持 SSE 音频事件解码（向客户端输出裸音频）与音频二进制流透传，
// 并按音频时长与语速折算输出音频 token。转写方法当前为 stub（Task 8 实现）。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"strings"

	"github.com/tencentcloud/aigate/internal/audiodur"
	"github.com/tencentcloud/aigate/internal/jsonx"
)

// Speech 向 OpenAI 兼容上游发送 POST {base}/audio/speech。
// opts.ForceUsageSSE 为 true 时注入 stream_format=sse 与 Accept-Encoding: identity，
// 解码上游 SSE 事件中的音频并输出裸音频；否则上游 SSE 原样透传，二进制音频流直接透传。
func (p *OpenAIProvider) Speech(
	ctx context.Context,
	apiKey, apiBase, model string,
	reqBody []byte,
	w http.ResponseWriter,
	flusher http.Flusher,
	customHeaders map[string]string,
	opts SpeechOptions,
) (*SpeechResult, int, error) {
	// 归一 response_format：缺省按 mp3（audio/mpeg），供媒体类型映射与时长追踪共用；
	// 非空未知格式保持原样（时长解析器会按未知格式处理）。
	opts.ResponseFormat = normalizeSpeechFormat(opts.ResponseFormat)
	body, err := buildSpeechRequest(model, reqBody, opts)
	if err != nil {
		return nil, 0, err
	}
	httpReq, err := newUpstreamRequest(ctx, p.baseURL(apiBase)+"/audio/speech", body, func(h http.Header) {
		if apiKey != "" {
			h.Set("Authorization", "Bearer "+apiKey)
		}
		if opts.ForceUsageSSE {
			h.Set("Accept-Encoding", "identity")
		}
	}, customHeaders)
	if err != nil {
		return nil, 0, err
	}
	resp, err := doUpstreamStream(httpReq, upstreamStreamClient())
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	// 非 2xx 只缓冲错误体由入口决定回退/透传，绝不写客户端响应。
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		errBody := readUpstreamErrorBody(resp.Body)
		return &SpeechResult{
			Body:        errBody,
			ContentType: resp.Header.Get("Content-Type"),
		}, resp.StatusCode, nil
	}

	if isEventStreamContentType(resp.Header.Get("Content-Type")) {
		if opts.ForceUsageSSE {
			return decodeSpeechSSE(resp.Body, opts, w, flusher)
		}
		return passThroughSpeechSSE(resp.Body, w, flusher)
	}
	return streamSpeechAudio(resp.Body, resp.Header.Get("Content-Type"), opts, w, flusher)
}

// Transcriptions 当前为占位实现：转写上游调用由后续任务实现。
func (p *OpenAIProvider) Transcriptions(
	ctx context.Context,
	apiKey, apiBase, model string,
	reqBody []byte,
	contentType string,
	customHeaders map[string]string,
) (*TranscriptionResult, int, error) {
	return nil, 0, ErrTranscriptionsNotSupported
}

// TranscriptionsStream 当前为占位实现：流式转写上游调用由后续任务实现。
func (p *OpenAIProvider) TranscriptionsStream(
	ctx context.Context,
	apiKey, apiBase, model string,
	reqBody []byte,
	contentType string,
	w http.ResponseWriter,
	flusher http.Flusher,
	customHeaders map[string]string,
) (*TranscriptionResult, int, error) {
	return nil, 0, ErrTranscriptionsNotSupported
}

// buildSpeechRequest 在入站请求体上替换顶层 model 字段（缺失时补写），
// 强制用量 SSE 时再追加 stream_format=sse；其余字节逐字保留。
func buildSpeechRequest(model string, reqBody []byte, opts SpeechOptions) ([]byte, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(reqBody, &fields) != nil || fields == nil {
		return nil, errors.New("speech request body must be a JSON object")
	}
	if raw, ok := fields["model"]; ok {
		v := bytes.TrimSpace(raw)
		if len(v) == 0 || v[0] != '"' {
			return nil, errors.New("speech request body model must be a string")
		}
	}
	out, ok := jsonx.ReplaceTopLevelModel(reqBody, model)
	if !ok {
		var appendErr error
		out, appendErr = jsonx.AppendTopLevelStringField(reqBody, "model", model)
		if appendErr != nil {
			return nil, fmt.Errorf("append model field: %w", appendErr)
		}
	}
	if opts.ForceUsageSSE {
		var appendErr error
		out, appendErr = jsonx.AppendTopLevelStringField(out, "stream_format", "sse")
		if appendErr != nil {
			return nil, fmt.Errorf("append stream_format field: %w", appendErr)
		}
	}
	return out, nil
}

// speechSSEEvent 是语音 SSE 单行 data 事件的可解析字段。
type speechSSEEvent struct {
	Type  string          `json:"type"`
	Audio string          `json:"audio"`
	Usage *speechSSEUsage `json:"usage"`
}

// speechSSEUsage 是语音 SSE 用量事件中的计数字段。
type speechSSEUsage struct {
	InputTokens  *int     `json:"input_tokens"`
	OutputTokens *int     `json:"output_tokens"`
	Cost         *float64 `json:"cost"`
}

// decodeSpeechSSE 处理强制注入模式的上游 SSE：解码音频字节写给客户端并喂时长统计器，
// 收到用量事件后按音频时长/语速折算输出音频 token（不可解析时回退 output_tokens）。
func decodeSpeechSSE(body io.Reader, opts SpeechOptions, w http.ResponseWriter, flusher http.Flusher) (*SpeechResult, int, error) {
	ct := speechMediaType(opts.ResponseFormat)
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)

	tracker := audiodur.NewFormat(opts.ResponseFormat)
	var lastUsage *speechSSEUsage
	scanner := newSSEScanner(body)
	for scanner.Scan() {
		payload, ok := sseDataPayload(scanner.Text())
		if !ok || payload == "" || payload == "[DONE]" {
			continue
		}
		var ev speechSSEEvent
		if json.Unmarshal([]byte(payload), &ev) != nil {
			continue
		}
		if ev.Usage != nil {
			lastUsage = ev.Usage
		}
		if ev.Audio == "" {
			continue
		}
		audio, err := base64.StdEncoding.DecodeString(strings.TrimSpace(ev.Audio))
		if err != nil {
			return &SpeechResult{Usage: buildSpeechSSEUsage(lastUsage, tracker, opts), ContentType: ct, Streamed: true},
				http.StatusOK, richErrorf(err, "failed to decode speech audio")
		}
		if len(audio) == 0 {
			continue
		}
		_, _ = tracker.Write(audio)
		if _, err := w.Write(audio); err != nil {
			return &SpeechResult{Usage: buildSpeechSSEUsage(lastUsage, tracker, opts), ContentType: ct, Streamed: true},
				http.StatusOK, richErrorf(err, "failed to write speech audio")
		}
		flushIfPossible(flusher)
	}
	usage := buildSpeechSSEUsage(lastUsage, tracker, opts)
	if err := scanner.Err(); err != nil {
		return &SpeechResult{Usage: usage, ContentType: ct, Streamed: true}, 0, richErrorf(err, "failed to read upstream stream")
	}
	return &SpeechResult{Usage: usage, ContentType: ct, Streamed: true}, http.StatusOK, nil
}

// passThroughSpeechSSE 处理调用方自行指定 SSE 的透传模式：逐行原样写出上游字节并解析用量事件；
// 透传模式不解码音频（时长不可得），输出 token 回退上游 output_tokens。
func passThroughSpeechSSE(body io.Reader, w http.ResponseWriter, flusher http.Flusher) (*SpeechResult, int, error) {
	setSSEHeaders(w)
	w.WriteHeader(http.StatusOK)

	var lastUsage *speechSSEUsage
	scanner := newSSEScanner(body)
	for scanner.Scan() {
		line := scanner.Bytes()
		if _, err := w.Write(line); err != nil {
			return &SpeechResult{Usage: buildSpeechSSEUsage(lastUsage, nil, SpeechOptions{}), ContentType: "text/event-stream", Streamed: true},
				http.StatusOK, richErrorf(err, "failed to write upstream stream")
		}
		flushIfPossible(flusher)
		payload, ok := sseDataPayload(string(line))
		if !ok || payload == "" || payload == "[DONE]" {
			continue
		}
		var ev speechSSEEvent
		if json.Unmarshal([]byte(payload), &ev) == nil && ev.Usage != nil {
			lastUsage = ev.Usage
		}
	}
	usage := buildSpeechSSEUsage(lastUsage, nil, SpeechOptions{})
	if err := scanner.Err(); err != nil {
		return &SpeechResult{Usage: usage, ContentType: "text/event-stream", Streamed: true}, 0,
			richErrorf(err, "failed to read upstream stream")
	}
	return &SpeechResult{Usage: usage, ContentType: "text/event-stream", Streamed: true}, http.StatusOK, nil
}

// streamSpeechAudio 处理 2xx 二进制音频响应：边读边写客户端并喂时长统计器，
// Content-Type 优先沿用上游 audio/*，否则按 response_format 映射（缺省 audio/mpeg）。
func streamSpeechAudio(body io.Reader, upstreamCT string, opts SpeechOptions, w http.ResponseWriter, flusher http.Flusher) (*SpeechResult, int, error) {
	ct := speechResponseMediaType(upstreamCT, opts.ResponseFormat)
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)

	tracker := audiodur.NewFormat(opts.ResponseFormat)
	buf := make([]byte, 32*1024)
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			_, _ = tracker.Write(chunk)
			if _, err := w.Write(chunk); err != nil {
				return &SpeechResult{Usage: buildSpeechAudioUsage(tracker, opts), ContentType: ct, Streamed: true},
					http.StatusOK, richErrorf(err, "failed to write speech audio")
			}
			flushIfPossible(flusher)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return &SpeechResult{Usage: buildSpeechAudioUsage(tracker, opts), ContentType: ct, Streamed: true},
				0, richErrorf(rerr, "failed to read upstream response")
		}
	}
	return &SpeechResult{Usage: buildSpeechAudioUsage(tracker, opts), ContentType: ct, Streamed: true}, http.StatusOK, nil
}

// buildSpeechAudioUsage 按二进制流音频时长与语速折算输出 token；SpeedValid=false 或时长未知时返回空用量。
func buildSpeechAudioUsage(tracker *audiodur.Tracker, opts SpeechOptions) *Usage {
	usage := &Usage{}
	if opts.SpeedValid && tracker != nil {
		if sec, ok := tracker.Seconds(); ok {
			completion := speechDurationTokens(sec, opts.Speed)
			usage.CompletionTokens = completion
			usage.CompletionAudioTokens = completion
			usage.TotalTokens = completion
		}
	}
	return usage
}

// buildSpeechSSEUsage 汇总 SSE 用量事件与解码时长；时长与语速可用时优先时长公式，否则回退 output_tokens。
func buildSpeechSSEUsage(last *speechSSEUsage, tracker *audiodur.Tracker, opts SpeechOptions) *Usage {
	usage := &Usage{}
	completion := 0
	usedDuration := false
	if opts.SpeedValid && tracker != nil {
		if sec, ok := tracker.Seconds(); ok {
			completion = speechDurationTokens(sec, opts.Speed)
			usedDuration = true
		}
	}
	if last != nil {
		if last.InputTokens != nil {
			usage.PromptTokens = *last.InputTokens
		}
		if !usedDuration && last.OutputTokens != nil {
			completion = *last.OutputTokens
		}
		if last.Cost != nil && *last.Cost > 0 {
			cost := *last.Cost
			usage.ReportedCost = &cost
		}
	}
	if completion < 0 {
		completion = 0
	}
	usage.CompletionTokens = completion
	usage.CompletionAudioTokens = completion
	usage.TotalTokens = usage.PromptTokens + completion
	return usage
}

// speechDurationTokens 按秒数、语速折算音频输出 token：floor(sec * speed * 20)。
func speechDurationTokens(sec, speed float64) int {
	if math.IsNaN(sec) || math.IsNaN(speed) || math.IsInf(sec, 0) || math.IsInf(speed, 0) {
		return 0
	}
	tokens := int(math.Floor(sec * speed * 20))
	if tokens < 0 {
		return 0
	}
	return tokens
}

// normalizeSpeechFormat 把 response_format 归一为小写，缺省时按 mp3 处理。
func normalizeSpeechFormat(format string) string {
	normalized := strings.ToLower(strings.TrimSpace(format))
	if normalized == "" {
		return "mp3"
	}
	return normalized
}

// speechMediaType 把响应格式名映射为媒体类型，缺省或未知格式回退 audio/mpeg。
func speechMediaType(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "mp3":
		return "audio/mpeg"
	case "pcm":
		return "audio/pcm"
	case "wav":
		return "audio/wav"
	case "opus":
		return "audio/opus"
	case "flac":
		return "audio/flac"
	case "aac":
		return "audio/aac"
	default:
		return "audio/mpeg"
	}
}

// speechResponseMediaType 优先沿用上游 audio/* Content-Type，否则按 response_format 映射。
func speechResponseMediaType(upstreamCT, responseFormat string) string {
	ct := strings.TrimSpace(upstreamCT)
	if strings.HasPrefix(strings.ToLower(ct), "audio/") {
		return ct
	}
	return speechMediaType(responseFormat)
}

func isEventStreamContentType(ct string) bool {
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "text/event-stream")
	}
	return strings.EqualFold(mediaType, "text/event-stream")
}

// newSSEScanner 创建按行切分且保留行尾换行的 Scanner（用于原样透传 SSE），单行上限 1 MiB。
func newSSEScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	scanner.Split(scanLinesPreserveEnding)
	return scanner
}

func scanLinesPreserveEnding(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i+1], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func flushIfPossible(flusher http.Flusher) {
	if flusher != nil {
		flusher.Flush()
	}
}
