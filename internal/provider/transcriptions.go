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

// 本文件实现 OpenAI 兼容音频转写协议（openai-transcriptions）的上游调用：
// 请求 POST {base}/audio/transcriptions，入站 multipart 经共享重组仅替换 model 字段；
// 非流式缓冲响应体并解析 usage/时长，流式在 2xx SSE 时原样透传字节并旁路解析
// transcript.text.done 的 usage，非 SSE 响应按非流式缓冲返回。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// transcriptionTimeout 是非流式转写请求的上游整单超时。
const transcriptionTimeout = 5 * time.Minute

// Transcriptions 向 OpenAI 兼容上游发送 POST {base}/audio/transcriptions 并缓冲响应。
// 非 2xx 完整缓冲错误体（64 MiB 上限，Usage=nil）；2xx 原样返回响应体字节，仅 200 解析用量与时长。
func (p *OpenAIProvider) Transcriptions(
	ctx context.Context,
	apiKey, apiBase, model string,
	reqBody []byte,
	contentType string,
	customHeaders map[string]string,
) (*TranscriptionResult, int, error) {
	body, outContentType, err := rewriteMultipartModelField(model, reqBody, contentType, nil)
	if err != nil {
		return nil, 0, err
	}
	httpReq, err := newTranscriptionRequest(ctx, p.baseURL(apiBase)+"/audio/transcriptions",
		apiKey, body, outContentType, customHeaders)
	if err != nil {
		return nil, 0, err
	}
	resp, err := doUpstream(httpReq, transcriptionTimeout)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	// 非 2xx 错误体按 64 MiB 上限完整缓冲由入口决定回退/透传（读取出错作为 error 返回），绝不解析用量。
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		errBody, err := ReadUpstreamBody(resp.Body)
		if err != nil {
			return nil, 0, richErrorf(err, "failed to read upstream response")
		}
		return &TranscriptionResult{
			Body:        errBody,
			ContentType: resp.Header.Get("Content-Type"),
		}, resp.StatusCode, nil
	}
	return readTranscriptionResponse(resp)
}

// TranscriptionsStream 向 OpenAI 兼容上游发送流式转写请求。
// 200 且上游为 text/event-stream 时逐行原样透传 SSE 并旁路解析用量（Streamed=true）；
// 2xx 非 SSE 或非 200 的 2xx 响应按非流式缓冲返回（Streamed=false，非 200 不解析用量）；
// 非 2xx 完整缓冲错误体（64 MiB 上限）不写客户端。
func (p *OpenAIProvider) TranscriptionsStream(
	ctx context.Context,
	apiKey, apiBase, model string,
	reqBody []byte,
	contentType string,
	w http.ResponseWriter,
	flusher http.Flusher,
	customHeaders map[string]string,
) (*TranscriptionResult, int, error) {
	body, outContentType, err := rewriteMultipartModelField(model, reqBody, contentType, nil)
	if err != nil {
		return nil, 0, err
	}
	httpReq, err := newTranscriptionRequest(ctx, p.baseURL(apiBase)+"/audio/transcriptions",
		apiKey, body, outContentType, customHeaders)
	if err != nil {
		return nil, 0, err
	}
	resp, err := doUpstreamStream(httpReq, upstreamStreamClient())
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		errBody, err := ReadUpstreamBody(resp.Body)
		if err != nil {
			return nil, 0, richErrorf(err, "failed to read upstream response")
		}
		return &TranscriptionResult{
			Body:        errBody,
			ContentType: resp.Header.Get("Content-Type"),
		}, resp.StatusCode, nil
	}
	if resp.StatusCode == http.StatusOK && isEventStreamContentType(resp.Header.Get("Content-Type")) {
		return passThroughTranscriptionSSE(resp.Body, w, flusher)
	}
	// 上游忽略 stream 返回非 SSE，或非 200 的 2xx（不解析用量、不写 w）：按非流式缓冲路径返回原文。
	return readTranscriptionResponse(resp)
}

// newTranscriptionRequest 构造发往转写上游的 multipart POST 请求，apiKey 非空才注入鉴权头。
func newTranscriptionRequest(
	ctx context.Context,
	url, apiKey string,
	body []byte,
	contentType string,
	customHeaders map[string]string,
) (*http.Request, error) {
	return newUpstreamRequestWithContentType(ctx, url, body, contentType, func(h http.Header) {
		if apiKey != "" {
			h.Set("Authorization", "Bearer "+apiKey)
		}
	}, customHeaders)
}

// readTranscriptionResponse 缓冲 2xx 转写响应体（64 MiB 上限），仅 200 解析用量/时长；
// 响应体字节不改写，非 200 的 2xx 返回 Usage=nil。
func readTranscriptionResponse(resp *http.Response) (*TranscriptionResult, int, error) {
	respBody, err := ReadUpstreamBody(resp.Body)
	if err != nil {
		return nil, 0, richErrorf(err, "failed to read upstream response")
	}
	ct := resp.Header.Get("Content-Type")
	var usage *Usage
	if resp.StatusCode == http.StatusOK {
		usage = parseTranscriptionResponseUsage(respBody, ct)
	}
	return &TranscriptionResult{Usage: usage, Body: respBody, ContentType: ct}, resp.StatusCode, nil
}

// transcriptionUsageObject 是转写响应 usage 对象（JSON 或 SSE done 事件）的可解析字段。
type transcriptionUsageObject struct {
	Type              string   `json:"type"`
	InputTokens       *int     `json:"input_tokens"`
	OutputTokens      *int     `json:"output_tokens"`
	TotalTokens       *int     `json:"total_tokens"`
	Seconds           *float64 `json:"seconds"`
	Cost              *float64 `json:"cost"`
	InputTokenDetails struct {
		AudioTokens *int `json:"audio_tokens"`
	} `json:"input_token_details"`
}

// parseTranscriptionUsageObject 把 usage 对象映射为 Usage：
// input_tokens/output_tokens/total_tokens（缺省求和）与 input_token_details.audio_tokens；
// usage.type=="duration" 且 seconds>0 时填 InputAudioSeconds；cost>0 时填 ReportedCost。
func parseTranscriptionUsageObject(u *transcriptionUsageObject) *Usage {
	if u == nil {
		return nil
	}
	usage := &Usage{}
	if u.InputTokens != nil {
		usage.PromptTokens = *u.InputTokens
	}
	if u.OutputTokens != nil {
		usage.CompletionTokens = *u.OutputTokens
	}
	if u.TotalTokens != nil {
		usage.TotalTokens = *u.TotalTokens
	} else {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	if u.InputTokenDetails.AudioTokens != nil {
		usage.PromptAudioTokens = *u.InputTokenDetails.AudioTokens
	}
	if u.Type == "duration" && u.Seconds != nil && *u.Seconds > 0 {
		usage.InputAudioSeconds = *u.Seconds
	}
	if u.Cost != nil && *u.Cost > 0 {
		cost := *u.Cost
		usage.ReportedCost = &cost
	}
	return usage
}

// transcriptionTimestampPattern 匹配 SRT/VTT 时间戳 hh:mm:ss[.,]mmm。
var transcriptionTimestampPattern = regexp.MustCompile(`(\d{2}):(\d{2}):(\d{2})[.,](\d{3})`)

// parseTranscriptionResponseUsage 从 2xx 转写响应体解析用量与时长：
//   - JSON usage 按 parseTranscriptionUsageObject 映射；
//   - 时长优先级：usage duration → 响应顶层 duration → 纯文本（Content-Type 含 text）SRT/VTT 最大时间戳；
//   - 无任何可用字段时返回零值 Usage（非 nil），供入口按上传文件时长兜底。
func parseTranscriptionResponseUsage(body []byte, contentType string) *Usage {
	usage := &Usage{}
	var resp struct {
		Usage    json.RawMessage `json:"usage"`
		Duration json.RawMessage `json:"duration"`
	}
	if json.Unmarshal(body, &resp) == nil {
		if len(resp.Usage) > 0 {
			var obj transcriptionUsageObject
			if json.Unmarshal(resp.Usage, &obj) == nil {
				if parsed := parseTranscriptionUsageObject(&obj); parsed != nil {
					usage = parsed
				}
			}
		}
		if usage.InputAudioSeconds <= 0 && len(resp.Duration) > 0 {
			var dur float64
			if json.Unmarshal(resp.Duration, &dur) == nil && dur > 0 {
				usage.InputAudioSeconds = dur
			}
		}
	}
	if usage.InputAudioSeconds <= 0 && strings.Contains(strings.ToLower(contentType), "text") {
		if sec, ok := maxTranscriptionTimestamp(body); ok {
			usage.InputAudioSeconds = sec
		}
	}
	return usage
}

// maxTranscriptionTimestamp 取纯文本 SRT/VTT 中所有时间戳的最大秒数。
func maxTranscriptionTimestamp(body []byte) (float64, bool) {
	matches := transcriptionTimestampPattern.FindAllSubmatch(body, -1)
	best := 0.0
	found := false
	for _, m := range matches {
		h, errH := strconv.Atoi(string(m[1]))
		mi, errM := strconv.Atoi(string(m[2]))
		sec, errS := strconv.Atoi(string(m[3]))
		ms, errMs := strconv.Atoi(string(m[4]))
		if errH != nil || errM != nil || errS != nil || errMs != nil {
			continue
		}
		total := float64(h*3600+mi*60+sec) + float64(ms)/1000
		if !found || total > best {
			best = total
			found = true
		}
	}
	return best, found
}

// transcriptionSSEEvent 是转写 SSE 单行 data 事件的可解析字段。
type transcriptionSSEEvent struct {
	Type  string                    `json:"type"`
	Text  string                    `json:"text"`
	Usage *transcriptionUsageObject `json:"usage"`
}

// passThroughTranscriptionSSE 逐行原样透传上游转写 SSE 并旁路解析用量：
// 逐行写出并 flush；遇 data: [DONE] 写出后补事件分隔空行并立即结束（不再等上游关闭）；
// transcript.text.done 事件的 usage 按 parseTranscriptionUsageObject 填入结果。
func passThroughTranscriptionSSE(
	body io.Reader,
	w http.ResponseWriter,
	flusher http.Flusher,
) (*TranscriptionResult, int, error) {
	setSSEHeaders(w)
	w.WriteHeader(http.StatusOK)

	var usage *Usage
	result := func() *TranscriptionResult {
		return &TranscriptionResult{Usage: usage, ContentType: "text/event-stream", Streamed: true}
	}
	scanner := newSSEScanner(body)
	for scanner.Scan() {
		line := scanner.Bytes()
		if _, err := w.Write(line); err != nil {
			return result(), http.StatusOK, richErrorf(err, "failed to write upstream stream")
		}
		flushIfPossible(flusher)
		payload, ok := sseDataPayload(string(line))
		if !ok {
			continue
		}
		if payload == "[DONE]" {
			// [DONE] 即流结束：补上事件分隔空行后立刻返回，不再等上游关连接。
			separator := "\n"
			if len(line) == 0 || line[len(line)-1] != '\n' {
				separator = "\n\n"
			}
			if _, err := io.WriteString(w, separator); err != nil {
				return result(), http.StatusOK, richErrorf(err, "failed to write upstream stream")
			}
			flushIfPossible(flusher)
			return result(), http.StatusOK, nil
		}
		var ev transcriptionSSEEvent
		if json.Unmarshal([]byte(payload), &ev) != nil {
			continue
		}
		if ev.Type == "transcript.text.done" && ev.Usage != nil {
			if parsed := parseTranscriptionUsageObject(ev.Usage); parsed != nil {
				usage = parsed
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return result(), 0, richErrorf(err, "failed to read upstream stream")
	}
	return result(), http.StatusOK, nil
}
