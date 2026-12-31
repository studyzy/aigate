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

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/model"
)

// 本文件是直通 SSE 扫描器（responsesPassthroughStream）的白盒用例。
// 黑盒路径无法可靠制造跨 Read 的边界（httptest chunked 编码会合并碎片），
// 而「跨边界的行缓冲」正是扫描器最容易写错的地方，故直接驱动 Write 验证。

// syncFlusher 是最小 http.Flusher 实现。
type syncFlusher struct{}

func (syncFlusher) Flush() {}

// newPassthroughStream 构造一个写入 httptest.ResponseRecorder 的扫描器。
func newPassthroughStream(gatewayID string) (*responsesPassthroughStream, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	return &responsesPassthroughStream{
		w:       rec,
		flusher: syncFlusher{},
		meta:    responsesMeta{ID: gatewayID},
	}, rec
}

// terminalDataLine 取出流中 response.completed 事件块的 data 行。
func terminalDataLine(t *testing.T, stream string) string {
	t.Helper()
	for _, block := range strings.Split(stream, "\n\n") {
		if !strings.HasPrefix(block, "event: response.completed") {
			continue
		}
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "data:") {
				return line
			}
		}
	}
	t.Fatalf("no terminal data line in stream:\n%s", stream)
	return ""
}

// TestResponsesPassthroughStream_FragmentedWrites：同一事件被拆成多个 Write 时，
// 行与事件的边界必须靠缓冲还原，终态 data 行的 id 仍要改写、usage 仍要抓到。
func TestResponsesPassthroughStream_FragmentedWrites(t *testing.T) {
	t.Parallel()

	fragments := []string{
		"event: response.cre",
		"ated\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_up\"}}\n\n",
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"respo",
		"nse\":{\"id\":\"resp_up\",\"status\":\"completed\",\"usage\":{\"input_tokens\":2,\"output_tokens\":3,",
		"\"total_tokens\":5}}}\n\n",
	}

	s, rec := newPassthroughStream("resp_gateway")
	for _, fragment := range fragments {
		if _, err := s.Write([]byte(fragment)); err != nil {
			t.Fatalf("write fragment: %v", err)
		}
	}
	s.close()

	out := rec.Body.String()
	if !strings.Contains(out, "event: response.created\n") || !strings.Contains(out, "event: response.completed\n") {
		t.Fatalf("event: lines must be passed through verbatim, got:\n%s", out)
	}
	// 两个事件块都必须重编码：id 改为网关 ID，并按官方事件顺序分配 sequence_number。
	if !strings.Contains(out, `"type":"response.created"`) || !strings.Contains(out, `"sequence_number":0`) {
		t.Fatalf("response.created must be normalized and numbered, got:\n%s", out)
	}
	if strings.Contains(out, `"id":"resp_up"`) {
		t.Fatalf("upstream response id must not survive normalization, got:\n%s", out)
	}
	terminalData := terminalDataLine(t, out)
	if !strings.Contains(terminalData, `"id":"resp_gateway"`) {
		t.Fatalf("terminal event should carry the gateway id, got:\n%s", terminalData)
	}
	if !strings.Contains(terminalData, `"sequence_number":1`) {
		t.Fatalf("terminal event sequence_number should follow created, got:\n%s", terminalData)
	}
	if s.usage == nil || s.usage.PromptTokens != 2 || s.usage.CompletionTokens != 3 || s.usage.TotalTokens != 5 {
		t.Fatalf("usage = %+v, want prompt=2 completion=3 total=5", s.usage)
	}
}

// TestResponsesPassthroughStream_LastLineWithoutNewline：上游末行不带换行时，
// close() 仍要把它写出去（否则终态事件整体丢失）。
func TestResponsesPassthroughStream_LastLineWithoutNewline(t *testing.T) {
	t.Parallel()

	s, rec := newPassthroughStream("resp_gateway")
	_, _ = s.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\"," +
		"\"response\":{\"id\":\"resp_up\"}}"))
	if strings.Contains(rec.Body.String(), "resp_gateway") {
		t.Fatalf("terminal line must not be emitted before close(), got %q", rec.Body.String())
	}
	s.close()

	out := rec.Body.String()
	if !strings.Contains(out, `"id":"resp_gateway"`) {
		t.Fatalf("close() must flush the pending last line, got %q", out)
	}
}

// TestResponsesPassthroughStream_RewritesModelToRequestedName：终态事件里的 model
// 回显为客户端请求的模型名（上游收到的是绑定的原始 ID）。
func TestResponsesPassthroughStream_RewritesModelToRequestedName(t *testing.T) {
	t.Parallel()

	s, rec := newPassthroughStream("resp_gateway")
	s.meta.Model = "client-model"
	_, _ = s.Write([]byte("event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_up\",\"model\":\"upstream-id\",\"status\":\"completed\"}}\n\n"))

	if !strings.Contains(rec.Body.String(), `"model":"client-model"`) {
		t.Fatalf("terminal event model should echo the requested name, got %q", rec.Body.String())
	}
}

// TestResponsesPassthroughStream_ForwardsUnrecognizedFrames：扩展事件帧、注释帧与非 JSON 帧
// 必须逐字节透传，且不占用网关的 sequence_number。
func TestResponsesPassthroughStream_ForwardsUnrecognizedFrames(t *testing.T) {
	t.Parallel()

	const custom = "event: custom.ping\ndata: {\"type\":\"custom.ping\",\"pad\":\"   \"}\n\n"
	const comment = ": keep-alive\n\n"
	const nonJSON = "data: [DONE]\n\n"
	const delta = "event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"delta\":\"hi\",\"sequence_number\":42}\n\n"
	s, rec := newPassthroughStream("resp_gateway")
	_, _ = s.Write([]byte(custom + comment + nonJSON + delta))
	s.close()

	out := rec.Body.String()
	for _, frame := range []string{custom, comment, nonJSON} {
		if !strings.Contains(out, frame) {
			t.Fatalf("unrecognized frame must be passed through verbatim %q, got:\n%s", frame, out)
		}
	}
	if !strings.Contains(out, `"sequence_number":0`) || strings.Contains(out, `"sequence_number":42`) {
		t.Fatalf("recognized delta must be renumbered from 0, got:\n%s", out)
	}
	if s.usage != nil {
		t.Fatalf("usage should stay nil when no terminal event carries it, got %+v", s.usage)
	}
}

// TestParseSSEFrame 校验帧解析：event/data 字段、CRLF、多行 data 拼接与官方事件识别。
func TestParseSSEFrame(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		raw        string
		event      string
		data       string
		recognized bool
	}{
		{
			name:       "official event",
			raw:        "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\"}\n\n",
			event:      "response.output_text.delta",
			data:       `{"type":"response.output_text.delta"}`,
			recognized: true,
		},
		{
			name:       "error event",
			raw:        "event: error\ndata: {\"type\":\"error\",\"message\":\"boom\"}\n\n",
			event:      "error",
			data:       `{"type":"error","message":"boom"}`,
			recognized: true,
		},
		{
			name:       "custom event",
			raw:        "event: custom.ping\ndata: {\"type\":\"custom.ping\"}\n\n",
			event:      "custom.ping",
			data:       `{"type":"custom.ping"}`,
			recognized: false,
		},
		{
			name:       "done frame",
			raw:        "data: [DONE]\n\n",
			event:      "",
			data:       "[DONE]",
			recognized: false,
		},
		{
			name:       "crlf and multi-line data",
			raw:        "event: response.created\r\ndata: {\"type\":\"response.created\",\r\ndata: \"response\":{}}\r\n\r\n",
			event:      "response.created",
			data:       "{\"type\":\"response.created\",\n\"response\":{}}",
			recognized: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frame := parseSSEFrame(tc.raw)
			if frame.event != tc.event {
				t.Fatalf("event = %q, want %q", frame.event, tc.event)
			}
			if frame.data != tc.data {
				t.Fatalf("data = %q, want %q", frame.data, tc.data)
			}
			if frame.recognized != tc.recognized {
				t.Fatalf("recognized = %v, want %v", frame.recognized, tc.recognized)
			}
			if frame.raw != tc.raw {
				t.Fatalf("raw = %q, want %q", frame.raw, tc.raw)
			}
		})
	}
}

// TestNewResponsesID_Shape：ID 必须是 resp_ + 32 位十六进制，且每次不同。
func TestNewResponsesID_Shape(t *testing.T) {
	t.Parallel()

	seen := map[string]struct{}{}
	for i := 0; i < 32; i++ {
		id := newResponsesID()
		if len(id) != len(responsesIDPrefix)+32 {
			t.Fatalf("id = %q, want %d chars", id, len(responsesIDPrefix)+32)
		}
		if !strings.HasPrefix(id, responsesIDPrefix) {
			t.Fatalf("id = %q, want %q prefix", id, responsesIDPrefix)
		}
		if _, err := hex.DecodeString(id[len(responsesIDPrefix):]); err != nil {
			t.Fatalf("id = %q: suffix is not hex: %v", id, err)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate id generated: %q", id)
		}
		seen[id] = struct{}{}
	}
}

// TestNewResponsesID_ErrorReturnsEmpty：熵源失败时必须返回空串，交给调用方按 500 处理；
// 绝不能返回裸的 "resp_"（那会成为一个看起来合法、实则可能重复的 ID）。
func TestNewResponsesID_ErrorReturnsEmpty(t *testing.T) {
	restore := randRead
	randRead = func([]byte) (int, error) { return 0, errors.New("entropy unavailable") }
	t.Cleanup(func() { randRead = restore })

	if id := newResponsesID(); id != "" {
		t.Fatalf("id on entropy failure = %q, want empty string", id)
	}
}

// TestResponsesConversionMessage_Sentinels：入站错误映射必须基于哨兵而非字符串比对。
// 用 fmt.Errorf 包一层哨兵，模拟「转换器改文案但保留哨兵」的情形——映射仍要正确。
func TestResponsesConversionMessage_Sentinels(t *testing.T) {
	t.Parallel()

	cases := []struct {
		err  error
		want string
	}{
		{fmt.Errorf("wrapped: %w", errResponsesInvalidInput), msgResponsesInvalidInput},
		{fmt.Errorf("wrapped: %w", errResponsesInvalidTools), msgResponsesInvalidTools},
		{fmt.Errorf("wrapped: %w", errResponsesMissingModel), msgModelRequired},
		{errResponsesInvalidBody, msgInvalidJSON},
		{errors.New("something else"), msgInvalidJSON},
	}
	for _, c := range cases {
		if got := responsesConversionMessage(c.err); got != c.want {
			t.Fatalf("responsesConversionMessage(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// TestPrepareResponsesTokens_OnlyHandlesResponsesShape：钉住 §5.4.1 的机制前提——
// prepareResponsesTokens 只对 **Responses 形态**（带 max_output_tokens、无 messages）生效；
// 传入已转换的 chat 形态时它必须什么都不做。
//
// 为什么必须钉住这条：如果它悄悄「兼容」了 chat 形态，转换路径的 chat 压制（第二道）
// 就会变成冗余，而第 4 步是否真的执行则永远观测不到——顺序契约重新失去判别力。
// 反向验证：把 max_output_tokens 当 chat 形态也压制，本用例即变红。
func TestPrepareResponsesTokens_OnlyHandlesResponsesShape(t *testing.T) {
	t.Parallel()

	const limit = 16

	t.Run("responses shape is capped", func(t *testing.T) {
		body := map[string]any{"model": "m", "input": "hi", "max_output_tokens": float64(9000)}
		prepareResponsesTokens(&model.APIKey{MaxTokens: limit}, body)
		if got := body["max_output_tokens"]; got != float64(limit) {
			t.Fatalf("max_output_tokens = %v, want %d", got, limit)
		}
	})

	t.Run("chat shape is left untouched by this step", func(t *testing.T) {
		// 已转换的 chat 形态：带 messages。max_output_tokens 不是 chat 协议字段，
		// 第 4 步不该碰它（chat 的上限由转换路径的 enforceMaxTokens 经 max_tokens 施加）。
		body := map[string]any{
			"model":    "m",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}
		prepareResponsesTokens(&model.APIKey{MaxTokens: limit}, body)
		if _, injected := body["max_output_tokens"]; injected {
			t.Fatalf("chat shape must not gain max_output_tokens, got %v", body)
		}
		if _, injected := body["max_tokens"]; injected {
			t.Fatalf("this step must not inject chat max_tokens, got %v", body)
		}
	})
}

func TestNormalizeResponsesOutputFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body map[string]any
		want any
	}{
		{
			name: "no client output limit leaves field absent",
			body: map[string]any{"model": "m", "input": "hi"},
			want: nil,
		},
		{
			name: "max_tokens alias converts to max_output_tokens",
			body: map[string]any{"max_tokens": float64(32)},
			want: float64(32),
		},
		{
			name: "max_completion_tokens alias wins over max_tokens after max_output_tokens",
			body: map[string]any{"max_tokens": float64(32), "max_completion_tokens": float64(64)},
			want: float64(64),
		},
		{
			name: "valid max_output_tokens keeps priority",
			body: map[string]any{
				"max_output_tokens":     float64(128),
				"max_completion_tokens": float64(64),
				"max_tokens":            float64(32),
			},
			want: float64(128),
		},
		{
			name: "null max_output_tokens is dropped so strict upstreams do not 400",
			body: map[string]any{"max_output_tokens": nil},
			want: nil,
		},
		{
			name: "non-numeric max_output_tokens is dropped",
			body: map[string]any{"max_output_tokens": "9000"},
			want: nil,
		},
		{
			name: "non-positive max_output_tokens is dropped",
			body: map[string]any{"max_output_tokens": float64(-1)},
			want: nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			normalizeResponsesOutputFields(tc.body)
			if _, ok := tc.body["max_tokens"]; ok {
				t.Fatalf("max_tokens must be removed: %v", tc.body)
			}
			if _, ok := tc.body["max_completion_tokens"]; ok {
				t.Fatalf("max_completion_tokens must be removed: %v", tc.body)
			}
			got, ok := tc.body["max_output_tokens"]
			if tc.want == nil {
				if ok {
					t.Fatalf("max_output_tokens = %v, want absent", got)
				}
				return
			}
			if !ok || got != tc.want {
				t.Fatalf("max_output_tokens = %v (present=%v), want %v", got, ok, tc.want)
			}
		})
	}
}

// TestBuildResponsesPassthroughBody_StripsConsumedControls：网关自有控制字段已在
// prepareResponsesState 消费，直通上游不应再收到它们（会重复应用历史 / 改异步执行），
// 但原始 reqBody 必须保留原值供回显 metadata 使用。
func TestBuildResponsesPassthroughBody_StripsConsumedControls(t *testing.T) {
	t.Parallel()

	reqBody := map[string]any{
		"model":                 "client-model",
		"input":                 "hi",
		"store":                 true,
		"previous_response_id":  "resp_parent",
		"conversation":          "conv_client",
		"background":            true,
		"max_tokens":            float64(99),
		"max_completion_tokens": float64(99),
	}
	out := buildResponsesPassthroughBody(reqBody, "upstream-id")
	for _, key := range []string{"previous_response_id", "conversation", "background", "max_tokens", "max_completion_tokens"} {
		if _, exists := out[key]; exists {
			t.Fatalf("upstream body still carries consumed field %q: %v", key, out)
		}
	}
	if out["model"] != "upstream-id" || out["store"] != false || out["input"] != "hi" {
		t.Fatalf("upstream body = %v, want model/store/input rewritten", out)
	}
	// 回显侧仍从原始 body 取 previous_response_id。
	meta := newResponsesMeta(reqBody, "resp_gateway", "client-model", true)
	if meta.PreviousResponseID != "resp_parent" {
		t.Fatalf("echo previous_response_id = %v, want resp_parent", meta.PreviousResponseID)
	}
}

// TestResponsesPassthroughStream_FailDiscardsPartialFrame：中断时不能回写 pending 里的
// 半截帧，必须补出唯一的 response.failed 终态，且不得留下可落库的终态快照。
func TestResponsesPassthroughStream_FailDiscardsPartialFrame(t *testing.T) {
	t.Parallel()

	s, rec := newPassthroughStream("resp_gateway")
	s.meta.Store = true
	_, _ = s.Write([]byte("event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"delta\":\"half\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.compl"))
	s.fail("upstream stream read error")

	out := rec.Body.String()
	if strings.Contains(out, "response.compl") {
		t.Fatalf("fail() must discard the partial frame, got:\n%s", out)
	}
	if !strings.Contains(out, "event: response.failed\n") {
		t.Fatalf("fail() must emit a failure terminal, got:\n%s", out)
	}
	if !strings.Contains(out, `"status":"failed"`) || !strings.Contains(out, `"id":"resp_gateway"`) {
		t.Fatalf("failure terminal is not normalized, got:\n%s", out)
	}
	if s.terminal != nil {
		t.Fatalf("synthesized failure must not become a stored terminal: %v", s.terminal)
	}
	if !s.finished() {
		t.Fatal("fail() must mark the stream finished")
	}
}

// SetResponsesPassthroughTrailingWriteErrorForTest 让直通 SSE 写出器在「终态已写出」的
// 同一批尾部字节上返回写错误（模拟客户端收到终态后立即断开），供外部黑盒用例使用。
// 大写符号来自本包 _test.go，可被 package proxy_test 的外部用例复用（同 guardrail_sink_internal_test.go）。
func SetResponsesPassthroughTrailingWriteErrorForTest(t *testing.T) {
	t.Helper()
	prev := passthroughStreamWrite
	passthroughStreamWrite = func(s *responsesPassthroughStream, p []byte) (int, error) {
		n, err := s.Write(p)
		if s.finished() {
			return n, errors.New("client closed after terminal event")
		}
		return n, err
	}
	t.Cleanup(func() { passthroughStreamWrite = prev })
}

// TestFailResponsesPassthroughStream_BufferModeKeepsClientStatus：护栏 sink 处于
// stream-buffer 模式时，Abort 会复位 statusCode/wroteHeader；必须先由 sink.fail 写出
// 失败终态（按 200 下发头部），再把 statusCode 改成 502 供推迟记账使用。
// 若在写终态前就置 502，客户端会收到「HTTP 502 + response.failed」，与无护栏路径不对称。
func TestFailResponsesPassthroughStream_BufferModeKeepsClientStatus(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	gs := newGuardrailSink(rec, nil, guardrail.Meta{Route: responsesRoute, Stream: true})
	gs.setStreamMode(guardrail.StreamModeBuffer)
	gs.WriteHeader(http.StatusOK) // buffer 模式只记待发状态码，不下发头部

	s, _ := newPassthroughStream("resp_gateway")
	s.w, s.flusher = gs, gs
	_, _ = s.Write([]byte("event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"delta\":\"half\"}\n\n"))
	s.pending = []byte("event: response.completed\ndata: {\"type\":\"response.compl")

	failResponsesPassthroughStream(gs, s, errors.New("upstream read error"))

	if rec.Code != http.StatusOK {
		t.Fatalf("client status = %d, want 200 SSE stream (buffered mode must not leak 502)", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "event: response.failed\n") {
		t.Fatalf("client must see the synthesized failure terminal, got:\n%s", rec.Body.String())
	}
	if gs.statusOr() != http.StatusBadGateway {
		t.Fatalf("accounting status = %d, want 502", gs.statusOr())
	}
	if s.pending != nil || s.terminal != nil {
		t.Fatalf("partial frame must be discarded and no terminal snapshot kept: pending=%q terminal=%v", s.pending, s.terminal)
	}
}
