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

// 本文件锁定 provider 子系统 Critical/High 修复后的行为；按 finding 编号命名，
// 便于逐条核对。白盒用例只依赖本包内已有夹具，不新增生产代码依赖。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// anthropicThinkingBudget 从构造好的请求里取出 thinking.budget_tokens。
func anthropicThinkingBudget(t *testing.T, ar anthropicRequest) int {
	t.Helper()
	if len(ar.Thinking) == 0 {
		return 0
	}
	var tp anthropicThinking
	if err := json.Unmarshal(ar.Thinking, &tp); err != nil {
		t.Fatalf("thinking = %s, want valid JSON: %v", ar.Thinking, err)
	}
	return tp.BudgetTokens
}

// [4.1] minimal 预算不能低于 Anthropic 的 1024 下限；显式 max_tokens 也必须大于预算。
func TestOCR4_1_AnthropicThinkingBudgetBounds(t *testing.T) {
	if thinkingBudgetMinimal < 1024 {
		t.Fatalf("thinkingBudgetMinimal = %d, want >= 1024", thinkingBudgetMinimal)
	}
	cases := []struct {
		name string
		body string
	}{
		{"minimal", `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"minimal"}`},
		{"high with too small max_tokens", `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high","max_tokens":2048}`},
		{"high with equal max_completion_tokens", `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high","max_completion_tokens":4096}`},
		{"raw thinking with too small max_tokens", `{"messages":[{"role":"user","content":"hi"}],"max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":2048}}`},
		{"raw thinking keeps a larger max_tokens", `{"messages":[{"role":"user","content":"hi"}],"max_tokens":9000,"thinking":{"type":"enabled","budget_tokens":2048}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ar := mustBuildAnthropicRequest(t, "claude-3", c.body)
			budget := anthropicThinkingBudget(t, ar)
			if budget < 1024 {
				t.Fatalf("budget_tokens = %d, want >= 1024", budget)
			}
			if ar.MaxTokens <= budget {
				t.Fatalf("max_tokens = %d, want > budget_tokens %d", ar.MaxTokens, budget)
			}
		})
	}
	minimal := mustBuildAnthropicRequest(t, "claude-3",
		`{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"minimal"}`)
	if got := anthropicThinkingBudget(t, minimal); got != 1024 {
		t.Fatalf("minimal budget = %d, want 1024", got)
	}
	if minimal.MaxTokens != defaultMaxTokens {
		t.Fatalf("minimal max_tokens = %d, want 默认 %d（已大于预算，无需抬升）", minimal.MaxTokens, defaultMaxTokens)
	}
}

// [4.2] tool_choice=none 时工具定义必须一并去掉，否则 Anthropic 退回 auto。
func TestOCR4_2_AnthropicToolChoiceNoneDropsTools(t *testing.T) {
	const tools = `"tools":[{"type":"function","function":{"name":"f","parameters":{}}}],`
	none := mustBuildAnthropicRequest(t, "claude-3",
		`{"messages":[{"role":"user","content":"hi"}],`+tools+`"tool_choice":"none"}`)
	if len(none.Tools) != 0 || none.ToolChoice != nil {
		t.Fatalf("none: tools = %+v tool_choice = %+v, want neither", none.Tools, none.ToolChoice)
	}
	auto := mustBuildAnthropicRequest(t, "claude-3",
		`{"messages":[{"role":"user","content":"hi"}],`+tools+`"tool_choice":"auto"}`)
	if len(auto.Tools) != 1 || auto.ToolChoice == nil || auto.ToolChoice.Type != "auto" {
		t.Fatalf("auto: tools = %+v tool_choice = %+v", auto.Tools, auto.ToolChoice)
	}
}

// [4.3] temperature/top_p 必须透传；开启 thinking 时 temperature 只能为 1，故直接省略。
func TestOCR4_3_AnthropicSamplingParams(t *testing.T) {
	plain := mustBuildAnthropicRequest(t, "claude-3",
		`{"messages":[{"role":"user","content":"hi"}],"temperature":0.2,"top_p":0.9}`)
	if plain.Temperature == nil || *plain.Temperature != 0.2 {
		t.Fatalf("temperature = %v, want 0.2", plain.Temperature)
	}
	if plain.TopP == nil || *plain.TopP != 0.9 {
		t.Fatalf("top_p = %v, want 0.9", plain.TopP)
	}
	raw, err := buildAnthropicRequest("claude-3", []byte(`{"messages":[],"temperature":0,"top_p":0.5}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"temperature":0`) {
		t.Fatalf("temperature=0 也必须透传: %s", raw)
	}

	thinking := mustBuildAnthropicRequest(t, "claude-3",
		`{"messages":[{"role":"user","content":"hi"}],"temperature":0.2,"top_p":0.9,"reasoning_effort":"low"}`)
	if thinking.Temperature != nil {
		t.Fatalf("thinking 路径不应发 temperature，got %v", *thinking.Temperature)
	}
	if thinking.TopP == nil || *thinking.TopP != 0.9 {
		t.Fatalf("top_p = %v, want 0.9", thinking.TopP)
	}
}

// [4.4] 非法或非对象的 tool_use.input 必须回落为 {}，不得让 content 编成 null。
func TestOCR4_4_AnthropicToolUseArgumentsFallback(t *testing.T) {
	cases := []struct {
		name, args string
		wantCity   string
	}{
		{"truncated", `{"city":`, ""},
		{"array", `[1,2]`, ""},
		{"scalar", `"abc"`, ""},
		{"valid object", `{"city":"sf"}`, "sf"},
		{"empty", ``, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := `{"messages":[{"role":"assistant","content":"","tool_calls":[{"id":"call_1",` +
				`"type":"function","function":{"name":"f","arguments":` + jsonQuote(c.args) + `}}]}]}`
			ar := mustBuildAnthropicRequest(t, "claude-3", body)
			if len(ar.Messages) != 1 {
				t.Fatalf("messages = %+v, want 1", ar.Messages)
			}
			blocks := asBlocks(t, ar.Messages[0].Content)
			var input map[string]interface{}
			for _, b := range blocks {
				if b["type"] == "tool_use" {
					input, _ = b["input"].(map[string]interface{})
				}
			}
			if input == nil {
				t.Fatalf("tool_use.input 不是对象: %+v", blocks)
			}
			if got, _ := input["city"].(string); got != c.wantCity {
				t.Fatalf("input = %+v, want city %q", input, c.wantCity)
			}
		})
	}

	// 连续 assistant 消息合并时也不能把非法参数退化成空文本块。
	merged := mustBuildAnthropicRequest(t, "claude-3", `{"messages":[
		{"role":"assistant","content":"a","tool_calls":[{"id":"c1","function":{"name":"f","arguments":"{\"x\":"}}]},
		{"role":"assistant","content":"b"}]}`)
	blocks := asBlocks(t, merged.Messages[0].Content)
	found := false
	for _, b := range blocks {
		if b["type"] == "tool_use" {
			found = true
			if _, ok := b["input"].(map[string]interface{}); !ok {
				t.Fatalf("合并后 tool_use.input 丢失: %+v", blocks)
			}
		}
	}
	if !found {
		t.Fatalf("合并后 tool_use 块丢失: %+v", blocks)
	}
}

// jsonQuote 把原始参数文本安全地放进 JSON 字符串（测试专用）。
func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// [4.6] state/input 文本不能因顶层 images 存在而被图片消息整条替换。
func TestOCR4_6_OpenAIDecisionsInputKeepsTextWithImages(t *testing.T) {
	req := &DecisionRequest{
		Model:     "m",
		State:     json.RawMessage(`"state text"`),
		Images:    []string{"data:image/png;base64,AAA"},
		Questions: []DecisionQuestion{{Name: "q", Type: DecisionPredicate}},
	}
	body, err := EncodeOpenAIDecisionsRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	input, ok := out["input"].([]any)
	if !ok || len(input) != 1 {
		t.Fatalf("input = %v, want 一条 message", out["input"])
	}
	msg, _ := input[0].(map[string]any)
	content, _ := msg["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content parts = %+v, want input_text + input_image", content)
	}
	text, _ := content[0].(map[string]any)
	image, _ := content[1].(map[string]any)
	if text["type"] != "input_text" || text["text"] != "state text" {
		t.Fatalf("input_text part = %+v", text)
	}
	if image["type"] != "input_image" || image["image_url"] != req.Images[0] {
		t.Fatalf("input_image part = %+v", image)
	}
	// 回环：编码后的请求体应能被入口解码器还原出正文与图片。
	decoded, err := DecodeDecisionsRequest(body)
	if err != nil {
		t.Fatalf("decode encoded body: %v", err)
	}
	if len(decoded.Messages) != 1 || decoded.Messages[0].Text != "state text" ||
		len(decoded.Messages[0].Images) != 1 {
		t.Fatalf("round trip lost input: %+v", decoded.Messages)
	}
}

// [4.7] 消息内图片与顶层图片合并赋值，state 路径不得对 nil 接口做类型断言。
func TestOCR4_7_EncodeSystemOneRequestMergesImages(t *testing.T) {
	stateOnly := &DecisionRequest{
		Model:     "m",
		State:     json.RawMessage(`"x"`),
		Images:    []string{"top-1", "top-2"},
		Questions: []DecisionQuestion{{Name: "q", Type: DecisionPredicate}},
	}
	body, err := EncodeSystemOneRequest(stateOnly)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Images []string `json:"images"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Images) != 2 || out.Images[0] != "top-1" || out.Images[1] != "top-2" {
		t.Fatalf("state 路径 images = %+v, want top-1/top-2", out.Images)
	}

	mixed := &DecisionRequest{
		Model:  "m",
		Images: []string{"top"},
		Messages: []DecisionMessage{
			{Role: "user", Text: "hello", Images: []string{"inline"}},
		},
		Questions: []DecisionQuestion{{Name: "q", Type: DecisionPredicate}},
	}
	body, err = EncodeSystemOneRequest(mixed)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Images) != 2 || out.Images[0] != "inline" || out.Images[1] != "top" {
		t.Fatalf("两路图片应合并，got %+v", out.Images)
	}
}

// [4.8] score 档位下标必须校验范围；编码侧的 legend 查表也需防负值。
func TestOCR4_8_ScoreLevelIndexValidation(t *testing.T) {
	legend, levels := parseScoreProbabilities(json.RawMessage(`[
		{"value":-1,"probability":0.1,"label":"neg"},
		{"value":1000000000,"probability":0.1,"label":"huge"},
		{"value":1,"probability":0.8,"label":"ok"}]`))
	if len(legend) > maxScoreLevels || len(levels) != 1 || levels[0].Value != 1 {
		t.Fatalf("legend = %+v levels = %+v, want 只保留合法下标", legend, levels)
	}
	if legend[1] != "ok" {
		t.Fatalf("legend[1] = %q, want ok", legend[1])
	}

	answer, err := parseSystemOneAnswer("q", json.RawMessage(`{"type":"score",
		"probabilities":{"-1":0.1,"1abc":0.1,"1000000000":0.1,"1":0.7},
		"legend":{"1":"ok"},"score":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Legend) > maxScoreLevels || len(answer.Levels) != 1 || answer.Levels[0].Value != 1 {
		t.Fatalf("legend = %+v levels = %+v, want 只保留合法下标", answer.Legend, answer.Levels)
	}
	if answer.Legend[1] != "ok" {
		t.Fatalf("legend[1] = %q, want ok", answer.Legend[1])
	}

	// 负值 level 传进编码侧不得 panic，也不得写进 legend。
	for _, encode := range []func(*DecisionResponse) ([]byte, error){EncodeDecisionsResponse, EncodeSystemOneResponse} {
		out, err := encode(&DecisionResponse{Model: "m", Answers: []DecisionAnswer{{
			Type: DecisionScore, Name: "q", Legend: []string{"calm"},
			Levels: []DecisionScoreProbability{{Value: -1, Probability: 1}},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), "calm") {
			t.Fatalf("负值下标不应命中 legend: %s", out)
		}
	}
}

// [4.9] 连续 assistant 合并进同一 model 轮时，其 tool_calls 也要登记轮次。
func TestOCR4_9_GeminiMergedAssistantTurnRegistersCallTurn(t *testing.T) {
	got := buildGeminiRequestBody(t, "gemini-2.5-flash", `{
		"messages":[
			{"role":"user","content":"x"},
			{"role":"assistant","content":null,"tool_calls":[
				{"id":"call_1","type":"function","function":{"name":"w","arguments":"{}"}}]},
			{"role":"assistant","content":null,"tool_calls":[
				{"id":"call_2","type":"function","function":{"name":"w","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_2","content":"ok"},
			{"role":"user","content":"next"}]}`)
	contents := got["contents"].([]any)
	if len(contents) != 4 {
		t.Fatalf("contents 长度 = %d, want 4: %v", len(contents), contents)
	}
	modelTurn := contents[1].(map[string]any)
	if modelTurn["role"] != "model" {
		t.Fatalf("contents[1] = %v, want 合并后的 model 轮", modelTurn)
	}
	parts := modelTurn["parts"].([]any)
	if len(parts) != 2 {
		t.Fatalf("model 轮 parts = %+v, want 两次 functionCall", parts)
	}
	toolTurn := contents[2].(map[string]any)["parts"].([]any)[0].(map[string]any)
	fr, ok := toolTurn["functionResponse"].(map[string]any)
	if !ok {
		t.Fatalf("contents[2] 应是紧随 model 轮的 functionResponse: %+v", toolTurn)
	}
	if fr["id"] != "call_2" {
		t.Fatalf("functionResponse.id = %v, want call_2", fr["id"])
	}
}

// [4.10] Gemini 带 functionCall 且 finishReason=STOP 时 chat 的 finish_reason 应为 tool_calls。
func TestOCR4_10_GeminiFunctionCallFinishReason(t *testing.T) {
	cases := []struct {
		name, reason, want string
	}{
		{"STOP", "STOP", "tool_calls"},
		{"SAFETY keeps content_filter", "SAFETY", "content_filter"},
		{"MAX_TOKENS keeps length", "MAX_TOKENS", "length"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body, _, err := geminiToOpenAI([]byte(`{"candidates":[{"content":{"parts":[
				{"functionCall":{"name":"w","args":{},"id":"call_1"}}]},"finishReason":"` + c.reason + `"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Choices []struct {
					FinishReason string `json:"finish_reason"`
				} `json:"choices"`
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Choices) != 1 || got.Choices[0].FinishReason != c.want {
				t.Fatalf("finish_reason = %+v, want %q", got.Choices, c.want)
			}
		})
	}
}

// [4.11] 签名编码不得产生分隔符，切分从右侧进行；兼容旧编码的 id。
func TestOCR4_11_GeminiSignatureSeparator(t *testing.T) {
	// 这组字节在标准 base64url 下编码以 "_ts_" 开头（旧实现会在此处切错）。
	sig := []byte{0xFE, 0xDB, 0x3F, 0x01}
	if !strings.Contains(base64.RawURLEncoding.EncodeToString(sig), geminiSignatureSeparator) {
		t.Fatal("测试夹具未构造出含旧分隔符的签名")
	}
	if strings.Contains(geminiSignatureEncoding.EncodeToString(sig), geminiSignatureSeparator) {
		t.Fatal("签名编码不得产生分隔符")
	}
	encoded := encodeGeminiCallID("call_abc", sig)
	base, back := splitGeminiCallID(encoded)
	if base != "call_abc" || string(back) != string(sig) {
		t.Fatalf("签名内碰撞: base = %q sig = %x, want call_abc/%x", base, back, sig)
	}

	// base 自身含分隔符时，从右侧切分仍应还原完整 base。
	encoded = encodeGeminiCallID("call"+geminiSignatureSeparator+"1", sig)
	base, back = splitGeminiCallID(encoded)
	if base != "call"+geminiSignatureSeparator+"1" || string(back) != string(sig) {
		t.Fatalf("base 含分隔符: base = %q sig = %x", base, back)
	}

	// 找到分隔符但尾部不是签名时保留整个 id，避免无谓截断。
	base, back = splitGeminiCallID("call_abc" + geminiSignatureSeparator + "!!!not-base64!!!")
	if base != "call_abc"+geminiSignatureSeparator+"!!!not-base64!!!" || back != nil {
		t.Fatalf("尾部解码失败: base = %q sig = %x", base, back)
	}
	// 旧编码（含 '_' 的 base64url）签名的 id 仍可解码，避免进行中会话丢失签名。
	base, back = splitGeminiCallID("call_1_ts_AQID")
	if base != "call_1" || string(back) != string([]byte{1, 2, 3}) {
		t.Fatalf("旧版 id: base = %q sig = %x", base, back)
	}
	legacySig := []byte{0xFB, 0xFF}
	legacyID := "call_2" + geminiSignatureSeparator + base64.RawURLEncoding.EncodeToString(legacySig)
	base, back = splitGeminiCallID(legacyID)
	if base != "call_2" || string(back) != string(legacySig) {
		t.Fatalf("含 '_' 的旧版签名: base = %q sig = %x", base, back)
	}
}

// [4.12] 未显式给定预算时不再强塞默认 4096 maxOutputTokens，思考预算仍按模型区间合法下发；
// 显式给定足够 max_tokens 时思考预算须给正式回答留出余量，极小显式预算仍不下发配置。
func TestOCR4_12_GeminiThinkingBudgetHeadroom(t *testing.T) {
	cfg := geminiThinkingConfig("gemini-2.5-flash", "high", 0)
	if cfg == nil {
		t.Fatal("maxOutputTokens=0 时 config 不应为 nil")
	}
	budget, ok := cfg["thinkingBudget"].(int)
	if !ok || budget < 128 || budget > 32768 {
		t.Fatalf("maxOutputTokens=0 时 thinkingBudget 应在 [128, 32768] 内: %v", cfg["thinkingBudget"])
	}
	if cfg["includeThoughts"] != true {
		t.Fatalf("maxOutputTokens=0 时 includeThoughts 应为 true: %v", cfg)
	}

	got := buildGeminiRequestBody(t, "gemini-2.5-flash",
		`{"messages":[{"role":"user","content":"x"}],"reasoning_effort":"high"}`)
	gc, ok := got["generationConfig"].(map[string]any)
	if !ok {
		t.Fatalf("generationConfig 缺失或类型错误: %v", got["generationConfig"])
	}
	if _, has := gc["maxOutputTokens"]; has {
		t.Fatalf("未传 max_tokens 不应写 maxOutputTokens: %v", gc)
	}
	tc, ok := gc["thinkingConfig"].(map[string]any)
	if !ok {
		t.Fatalf("thinkingConfig 缺失或类型错误: %v", gc)
	}
	reqBudget, ok := tc["thinkingBudget"].(float64)
	if !ok || reqBudget < 128 || reqBudget > 32768 {
		t.Fatalf("请求体 thinkingBudget 应在 [128, 32768] 内: %v", tc)
	}

	explicit := buildGeminiRequestBody(t, "gemini-2.5-flash",
		`{"messages":[{"role":"user","content":"x"}],"reasoning_effort":"high","max_tokens":8192}`)
	egc, ok := explicit["generationConfig"].(map[string]any)
	if !ok {
		t.Fatalf("显式 max_tokens 时 generationConfig 缺失或类型错误: %v", explicit["generationConfig"])
	}
	maxOut, ok := egc["maxOutputTokens"].(float64)
	if !ok || maxOut != 8192 {
		t.Fatalf("显式 max_tokens=8192 应写入 maxOutputTokens=8192: %v", egc)
	}
	etc, ok := egc["thinkingConfig"].(map[string]any)
	if !ok {
		t.Fatalf("显式 max_tokens 时 thinkingConfig 缺失或类型错误: %v", egc)
	}
	eb, ok := etc["thinkingBudget"].(float64)
	if !ok || maxOut-eb < 1024 {
		t.Fatalf("显式 max_tokens=8192 下回答余量不足 1024: %v", egc)
	}

	if got := geminiThinkingConfig("gemini-2.5-flash-lite", "minimal", 500); got != nil {
		t.Fatalf("flash-lite maxOutputTokens=500 应返回 nil，got %v", got)
	}
}

// [4.13] 流式请求不得受 client 级 Timeout 约束（Timeout 覆盖响应体读取）。
func TestOCR4_13_UpstreamRequestTimeoutPolicy(t *testing.T) {
	if got := upstreamClientTimeout(false); got != 5*time.Minute {
		t.Fatalf("非流式 timeout = %v, want 5m", got)
	}
	if got := upstreamClientTimeout(true); got != 0 {
		t.Fatalf("流式 timeout = %v, want 0", got)
	}
	if got := httpClientForTimeout(upstreamClientTimeout(true)).Timeout; got != 0 {
		t.Fatalf("流式 client Timeout = %v, want 0", got)
	}
}

// [4.13] 清单内每条流式入口使用的客户端都必须是 Timeout=0。
func TestOCR4_13_StreamEntryClientsHaveNoTimeout(t *testing.T) {
	clients := []struct {
		name   string
		client *http.Client
	}{
		{"Responses chat stream (responses.go ChatCompletionStream)", responsesStreamClient()},
		{"OpenAnthropicMessagesStream (anthropic.go)", anthropicMessagesStreamClient()},
		{"OpenAI/Anthropic chat stream (共享 client)", upstreamStreamClient()},
	}
	for _, c := range clients {
		if c.client == nil {
			t.Fatalf("%s: client = nil", c.name)
		}
		if c.client.Timeout != 0 {
			t.Fatalf("%s: client.Timeout = %v, want 0（Client.Timeout 会截断 SSE 响应体）", c.name, c.client.Timeout)
		}
	}
}

// [4.13] 两条改动过的流式入口仍可经真实 HTTP 上游拿到完整流。
func TestOCR4_13_StreamEntryPointsServeSSE(t *testing.T) {
	withAllowPrivateUpstreams(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		switch r.URL.Path {
		case "/v1/messages":
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		case "/v1/responses":
			_, _ = io.WriteString(w, "event: response.completed\ndata: "+
				`{"type":"response.completed","response":{"id":"r1","status":"completed"}}`+"\n\n")
		default:
			t.Errorf("unexpected upstream path %q", r.URL.Path)
		}
	}))
	defer srv.Close()

	resp, err := OpenAnthropicMessagesStream(context.Background(), "sk", srv.URL, []byte(`{}`), nil)
	if err != nil {
		t.Fatalf("OpenAnthropicMessagesStream: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "message_stop") {
		t.Fatalf("messages 流 = %d/%s/%v", resp.StatusCode, body, err)
	}

	rec := httptest.NewRecorder()
	p := &OpenAIResponsesProvider{}
	result, status, err := p.ChatCompletionStream(context.Background(), "sk", srv.URL+"/v1", "gpt-5",
		[]byte(`{"messages":[{"role":"user","content":"hi"}]}`), rec, rec, nil)
	if err != nil || status != http.StatusOK || result == nil {
		t.Fatalf("Responses 流 = %v/%d/%v", result, status, err)
	}
	if !strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("Responses 流缺少 [DONE]: %s", rec.Body.String())
	}
}

// [4.14] 非对象请求体必须报错，不能让 req["model"] 赋值 panic。
func TestOCR4_14_BuildOpenAIRequestRejectsNonObject(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `"str"`, `123`, `true`, ``, `{`} {
		t.Run(raw, func(t *testing.T) {
			if _, err := buildOpenAIRequest("m", []byte(raw), false); err == nil {
				t.Fatalf("buildOpenAIRequest(%q) = nil error, want decode error", raw)
			}
		})
	}
	body, err := buildOpenAIRequest("m", []byte(`{"messages":[]}`), false)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil || got["model"] != "m" {
		t.Fatalf("合法对象未被注入 model: %s (%v)", body, err)
	}
}

// [4.15] 自定义 CheckRedirect 必须补回 net/http 的 10 次上限。
func TestOCR4_15_CheckRedirectLimit(t *testing.T) {
	c := newSSRFSafeHTTPClient(time.Second, true)
	req, _ := http.NewRequest("GET", "https://1.1.1.1/x", nil)
	via := make([]*http.Request, 9)
	for i := range via {
		via[i], _ = http.NewRequest("GET", "https://1.1.1.1/x", nil)
	}
	if err := c.CheckRedirect(req, via); err != nil {
		t.Fatalf("9 跳不应被拒: %v", err)
	}
	if err := c.CheckRedirect(req, append(via, req)); err == nil ||
		!strings.Contains(err.Error(), "10 redirects") {
		t.Fatalf("10 跳必须停止，got %v", err)
	}

	// 端到端：重定向环不能被无限跟随（无 client 级超时时尤其重要）。
	withAllowPrivateUpstreams(t)
	loop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	defer loop.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	loopReq, _ := http.NewRequestWithContext(ctx, "GET", loop.URL+"/loop", nil)
	loopReq.Header.Set("X-Api-Key", "sk-secret")
	resp, err := SSRFSafeHTTPClient().Do(loopReq)
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "10 redirects") {
		t.Fatalf("重定向环 err = %v, want stopped after 10 redirects", err)
	}
}

// [4.16] scheme 变化/降级与中途换主机都属跨主机边界，自定义鉴权头必须剥离。
func TestOCR4_16_RedirectHeaderStripping(t *testing.T) {
	httpsURL, _ := url.Parse("https://1.1.1.1/a")
	httpURL, _ := url.Parse("http://1.1.1.1/b")
	otherURL, _ := url.Parse("https://2.2.2.2/c")
	if sameHost(httpsURL, httpURL) {
		t.Fatal("https→http 降级不应判为同主机")
	}
	if !sameHost(httpsURL, &url.URL{Scheme: "HTTPS", Host: "1.1.1.1"}) {
		t.Fatal("scheme/host 相同应判为同主机")
	}

	c := newSSRFSafeHTTPClient(time.Second, true)
	stripCheck := func(name string, via []*http.Request, wantStripped bool) {
		t.Helper()
		req, _ := http.NewRequest("GET", "https://1.1.1.1/final", nil)
		req.Header.Set("X-Api-Key", "sk-secret")
		req.Header.Set("X-Goog-Api-Key", "sk-google")
		if err := c.CheckRedirect(req, via); err != nil {
			t.Fatalf("%s: CheckRedirect = %v", name, err)
		}
		got := req.Header.Get("X-Api-Key")
		if wantStripped && (got != "" || req.Header.Get("X-Goog-Api-Key") != "") {
			t.Fatalf("%s: 鉴权头未剥离 x-api-key=%q", name, got)
		}
		if !wantStripped && got != "sk-secret" {
			t.Fatalf("%s: 同主机跳转不应剥离 x-api-key，got %q", name, got)
		}
	}
	first, _ := http.NewRequest("GET", httpsURL.String(), nil)
	middle, _ := http.NewRequest("GET", otherURL.String(), nil)
	downgrade, _ := http.NewRequest("GET", httpURL.String(), nil)
	stripCheck("same host", []*http.Request{first}, false)
	stripCheck("scheme downgrade", []*http.Request{downgrade}, true)
	stripCheck("intermediate host change", []*http.Request{first, middle}, true)
}

// [4.17] 不可重放时交回调用方的响应体必须未被读空/关闭，错误体仍可用。
func TestOCR4_17_NonReplayableRetryKeepsResponseBody(t *testing.T) {
	ctx := WithRetryBudget(context.Background(), 3)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.invalid/v1/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.GetBody = nil
	calls := 0
	var abandoned *trackingBody
	do := func(*http.Request) (*http.Response, error) {
		calls++
		abandoned = &trackingBody{reader: strings.NewReader(`{"error":{"message":"down"}}`)}
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: abandoned}, nil
	}
	resp, err := sendWithRetry(req, do)
	if err != nil || resp == nil {
		t.Fatalf("resp/err = %v/%v, want 未消费的 503 响应", resp, err)
	}
	if calls != 1 {
		t.Fatalf("attempts = %d, want 1", calls)
	}
	if abandoned.drained || abandoned.closed {
		t.Fatal("交回调用方的响应体已被读空或关闭")
	}
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
	err = upstreamStreamStatusError(WithDeferredUpstreamError(context.Background()), &statusRecorder{}, resp)
	if err == nil {
		t.Fatal("deferred 模式应返回 *UpstreamStatusError")
	}
	var se *UpstreamStatusError
	if !errors.As(err, &se) || !strings.Contains(string(se.Body), "down") {
		t.Fatalf("错误体丢失: %v", err)
	}
}

// [4.18] 200 但无法转成 chat 形状的响应必须作为错误处理。
func TestOCR4_18_ResponsesConversionFailure(t *testing.T) {
	withAllowPrivateUpstreams(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html>upstream error page</html>")
	}))
	defer srv.Close()

	p := &OpenAIResponsesProvider{}
	result, status, err := p.ChatCompletion(context.Background(), "sk", srv.URL+"/v1", "gpt-5",
		[]byte(`{"messages":[{"role":"user","content":"hi"}]}`), nil)
	if err == nil {
		t.Fatal("200 的非 chat 载荷不得伪装成成功")
	}
	if result != nil || status != 0 {
		t.Fatalf("result/status = %v/%d, want nil/0", result, status)
	}
	if !strings.Contains(err.Error(), "failed to convert upstream response") {
		t.Fatalf("err = %v, want conversion failure", err)
	}
}

// [4.19] chat 专有参数不能透传给 Responses 上游。
func TestOCR4_19_BuildResponsesRequestStripsChatOnlyFields(t *testing.T) {
	in := `{"messages":[{"role":"user","content":"hi"}],"stop":["x"],"n":2,
		"presence_penalty":0.1,"frequency_penalty":0.2,"logprobs":true,
		"logit_bias":{"1":1},"temperature":0.3,"top_p":0.8}`
	body, err := buildResponsesRequest("x", []byte(in), false)
	if err != nil {
		t.Fatal(err)
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"stop", "n", "presence_penalty", "frequency_penalty", "logprobs", "logit_bias"} {
		if _, ok := req[k]; ok {
			t.Fatalf("Responses 请求仍含 chat 专有字段 %q: %s", k, body)
		}
	}
	if req["temperature"] != 0.3 || req["top_p"] != 0.8 {
		t.Fatalf("Responses 支持的参数被误删: %s", body)
	}
}

// [4.20] chat 的嵌套 json_schema 必须拍平成 Responses 的 text.format。
func TestOCR4_20_BuildResponsesRequestFlattensJSONSchema(t *testing.T) {
	in := `{"messages":[{"role":"user","content":"hi"}],
		"response_format":{"type":"json_schema","json_schema":{
			"name":"answer","strict":true,"description":"d",
			"schema":{"type":"object","properties":{"a":{"type":"string"}}}}}}`
	body, err := buildResponsesRequest("x", []byte(in), false)
	if err != nil {
		t.Fatal(err)
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	text, _ := req["text"].(map[string]any)
	format, _ := text["format"].(map[string]any)
	if format == nil {
		t.Fatalf("text.format 缺失: %s", body)
	}
	if format["type"] != "json_schema" || format["name"] != "answer" || format["strict"] != true ||
		format["description"] != "d" {
		t.Fatalf("text.format = %+v, want 扁平结构", format)
	}
	if _, nested := format["json_schema"]; nested {
		t.Fatalf("text.format 不应仍含嵌套 json_schema: %+v", format)
	}
	if _, ok := format["schema"].(map[string]any); !ok {
		t.Fatalf("schema 未拍平到 type 同级: %+v", format)
	}
	if _, ok := req["response_format"]; ok {
		t.Fatalf("response_format 未删除: %s", body)
	}
}
