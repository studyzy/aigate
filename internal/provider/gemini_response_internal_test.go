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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGeminiToOpenAI_TextAndUsage(t *testing.T) {
	body, usage, err := geminiToOpenAI([]byte(`{
		"responseId":"r1",
		"candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]},"finishReason":"STOP"}],
		"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,
			"thoughtsTokenCount":3,"totalTokenCount":15}}`))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("输出非法 JSON: %v", err)
	}
	choice := got["choices"].([]any)[0].(map[string]any)
	if choice["finish_reason"] != "stop" {
		t.Fatalf("finish_reason = %v", choice["finish_reason"])
	}
	msg := choice["message"].(map[string]any)
	if msg["content"] != "hello" {
		t.Fatalf("content = %v", msg["content"])
	}
	if got["id"] != "r1" {
		t.Fatalf("id = %v", got["id"])
	}
	// thoughtsTokenCount 在 candidatesTokenCount 之外，必须加上。
	if usage.PromptTokens != 10 || usage.CompletionTokens != 8 || usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v, want prompt=10 completion=8 total=15", usage)
	}
}

func TestGeminiToOpenAI_ThoughtParts(t *testing.T) {
	body, _, err := geminiToOpenAI([]byte(`{
		"candidates":[{"content":{"parts":[
			{"text":"thinking...","thought":true},{"text":"answer"}]},"finishReason":"STOP"}]}`))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	var got map[string]any
	_ = json.Unmarshal(body, &got)
	msg := got["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "answer" {
		t.Fatalf("content = %v, want answer", msg["content"])
	}
	if msg["reasoning_content"] != "thinking..." {
		t.Fatalf("reasoning_content = %v", msg["reasoning_content"])
	}
}

// 签名必须编进 tool_call.id 才能穿过 OpenAI 格式回到客户端。
func TestGeminiToOpenAI_FunctionCallCarriesSignature(t *testing.T) {
	body, _, err := geminiToOpenAI([]byte(`{
		"candidates":[{"content":{"parts":[
			{"functionCall":{"name":"w","args":{"city":"A"},"id":"call_1"},
			 "thoughtSignature":"AQID"}]},"finishReason":"STOP"}]}`))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	var got map[string]any
	_ = json.Unmarshal(body, &got)
	msg := got["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	calls := msg["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("tool_calls = %v", calls)
	}
	call := calls[0].(map[string]any)
	id := call["id"].(string)
	if !strings.Contains(id, geminiSignatureSeparator) {
		t.Fatalf("id 应含签名后缀，got %q", id)
	}
	base, sig := splitGeminiCallID(id)
	if base != "call_1" {
		t.Fatalf("base = %q, want call_1", base)
	}
	if !bytes.Equal(sig, []byte{0x01, 0x02, 0x03}) {
		t.Fatalf("sig = %x", sig)
	}
	fn := call["function"].(map[string]any)
	if fn["name"] != "w" {
		t.Fatalf("name = %v", fn["name"])
	}
	// arguments 必须是 JSON 字符串而不是对象。
	if _, isStr := fn["arguments"].(string); !isStr {
		t.Fatalf("arguments 必须是字符串，got %T", fn["arguments"])
	}
}

func TestGeminiFinishReasonMapping(t *testing.T) {
	cases := map[string]string{
		"STOP":                    "stop",
		"MAX_TOKENS":              "length",
		"CONTINUATION":            "length",
		"SAFETY":                  "content_filter",
		"RECITATION":              "content_filter",
		"PROHIBITED_CONTENT":      "content_filter",
		"BLOCKLIST":               "content_filter",
		"MALFORMED_FUNCTION_CALL": "stop",
		"TOO_MANY_TOOL_CALLS":     "stop",
		"SOMETHING_NEW":           "stop", // 未在表中的值回落 stop
		"":                        "stop",
	}
	for in, want := range cases {
		if got := geminiMapFinishReason(in); got != want {
			t.Fatalf("geminiMapFinishReason(%q) = %q, want %q", in, got, want)
		}
	}
}

// promptFeedback.blockReason 表示输入被拦截，应报 content_filter 而不是空响应。
func TestGeminiToOpenAI_PromptBlocked(t *testing.T) {
	body, _, err := geminiToOpenAI([]byte(`{
		"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":5,"totalTokenCount":5}}`))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	var got map[string]any
	_ = json.Unmarshal(body, &got)
	choice := got["choices"].([]any)[0].(map[string]any)
	if choice["finish_reason"] != "content_filter" {
		t.Fatalf("finish_reason = %v, want content_filter", choice["finish_reason"])
	}
}

func TestGeminiToOpenAI_CachedTokens(t *testing.T) {
	_, usage, err := geminiToOpenAI([]byte(`{
		"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":"STOP"}],
		"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":10,
			"cachedContentTokenCount":60,"totalTokenCount":110}}`))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if usage.PromptCacheReadTokens != 60 {
		t.Fatalf("PromptCacheReadTokens = %d, want 60", usage.PromptCacheReadTokens)
	}
	if usage.PromptCacheWriteTokens != 0 {
		t.Fatalf("Gemini 没有显式写缓存计数，PromptCacheWriteTokens 应为 0")
	}
}

// 没有候选也没有 blockReason 时不能 panic，回到空 content 的 stop。
func TestGeminiToOpenAI_EmptyCandidates(t *testing.T) {
	body, _, err := geminiToOpenAI([]byte(`{"usageMetadata":{"promptTokenCount":1}}`))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("输出非法 JSON: %v", err)
	}
	if len(got["choices"].([]any)) != 1 {
		t.Fatalf("应至少产出一个 choice，got %v", got["choices"])
	}
}

func TestGeminiSignatureBoundFromThoughtPartAndStandalonePart(t *testing.T) {
	resp := `{"responseId":"r1","candidates":[{"content":{"role":"model","parts":[{"text":"thinking","thought":true,"thoughtSignature":"U0lHXzE="},{"functionCall":{"id":"c1","name":"a","args":{}},"thoughtSignature":"U0lHXzJfY2FsbA=="},{"text":"","thoughtSignature":"U0lHXzM="},{"functionCall":{"id":"c2","name":"b","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"thoughtsTokenCount":3,"cachedContentTokenCount":4,"totalTokenCount":18}}`
	body, u, err := geminiToOpenAIForModel([]byte(resp), "m")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	var oai map[string]any
	_ = json.Unmarshal(body, &oai)
	msg := oai["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	calls := msg["tool_calls"].([]any)
	if len(calls) != 2 {
		t.Fatalf("want 2 tool calls, got %d", len(calls))
	}
	id0 := calls[0].(map[string]any)["id"].(string)
	id1 := calls[1].(map[string]any)["id"].(string)
	_, sig0 := splitGeminiCallID(id0)
	_, sig1 := splitGeminiCallID(id1)
	want0, _ := base64.StdEncoding.DecodeString("U0lHXzJfY2FsbA==")
	// FIFO 对齐：fc(c1) 自带 S2 用 S2 并弹掉暂存队首 S1；随后 S3 入队；fc(c2) 弹出队首得 S3。
	want1, _ := base64.StdEncoding.DecodeString("U0lHXzM=")
	if string(sig0) != string(want0) || string(sig1) != string(want1) {
		t.Fatalf("签名绑定错误: sig0=%q want %q; sig1=%q want %q", sig0, want0, sig1, want1)
	}
	if stripGeminiCallID(id0) != "c1" {
		t.Fatalf("base id 未剥离签名: %s", id0)
	}
	if u == nil || u.PromptCacheReadTokens != 4 || u.CompletionTokens != 8 {
		t.Fatalf("usage 折算错误: %+v", u)
	}
	if !strings.Contains(string(body), `"cached_tokens"`) {
		t.Fatalf("非流式响应体 usage 缺 cached_tokens: %s", body)
	}
}

func TestGeminiStreamSignatureAcrossFrames(t *testing.T) {
	// 放行回环地址使 httptest mock 上游可通过 SSRF 校验；不并行以免互相影响全局开关。
	SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { SetAllowPrivateUpstreams(false) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+`{"candidates":[{"content":{"role":"model","parts":[{"text":"","thoughtSignature":"U0lHX1ZOU0lH"}]}}]}`+"\n\n")
		_, _ = io.WriteString(w, "data: "+`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"c9","name":"tool","args":{"x":1}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}}`+"\n\n")
	}))
	defer srv.Close()
	rec := httptest.NewRecorder()
	p := &GeminiProvider{}
	_, status, err := p.ChatCompletionStream(context.Background(), "k", srv.URL+"/v1beta", "gemini-2.5-flash",
		[]byte(`{"model":"gemini-2.5-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`), rec, rec, nil)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	out := rec.Body.String()
	var foundID string
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "data: ") || strings.Contains(line, "[DONE]") {
			continue
		}
		var chunk map[string]any
		if json.Unmarshal([]byte(line[6:]), &chunk) != nil {
			continue
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		delta, _ := choices[0].(map[string]any)["delta"].(map[string]any)
		calls, _ := delta["tool_calls"].([]any)
		if len(calls) > 0 {
			foundID = calls[0].(map[string]any)["id"].(string)
		}
	}
	base, sig := splitGeminiCallID(foundID)
	wantSig, _ := base64.StdEncoding.DecodeString("U0lHX1ZOU0lH")
	if base != "c9" || string(sig) != string(wantSig) {
		t.Fatalf("流式跨帧签名未绑定: id=%q base=%q sig=%q", foundID, base, sig)
	}
}

func TestGeminiSignatureFIFOAlignmentWithOwnSignature(t *testing.T) {
	sigPart := func(s string) geminiPart {
		return geminiPart{ThoughtSignature: s}
	}
	thoughtSig := func(text, s string) geminiPart {
		return geminiPart{Text: text, Thought: true, ThoughtSignature: s}
	}
	fcPart := func(id, ownSig string) geminiPart {
		return geminiPart{FunctionCall: &geminiFunctionCall{ID: id, Name: "fn"}, ThoughtSignature: ownSig}
	}
	decodeB64 := func(t *testing.T, s string) string {
		t.Helper()
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	s1 := decodeB64(t, "U0lHXzE=") // SIG_1
	s2 := decodeB64(t, "U0lHXzI=") // SIG_2
	s3 := decodeB64(t, "U0lHXzM=") // SIG_3
	s4 := decodeB64(t, "U0lHXzQ=") // SIG_4

	t.Run("single_frame_own_sig_pops_head_and_empty_queue", func(t *testing.T) {
		// thought(S1) 入队 → fc1 无签名弹 S1 → 独立签名 S3 入队 →
		// fc2 自带 S2 用 S2 并弹掉 S3 → fc3 无签名且队空保持无签名 → S4 入队 → fc4 弹 S4。
		c := &geminiContent{Parts: []geminiPart{
			thoughtSig("t", "U0lHXzE="),
			fcPart("f1", ""),
			sigPart("U0lHXzM="),
			fcPart("f2", "U0lHXzI="),
			fcPart("f3", ""),
			sigPart("U0lHXzQ="),
			fcPart("f4", ""),
		}}
		var pending [][]byte
		seq := 0
		_, _, calls := geminiExtractPartsWithState(c, &pending, &seq)
		if len(calls) != 4 {
			t.Fatalf("want 4 tool calls, got %d", len(calls))
		}
		want := []struct{ id, sig string }{
			{"f1", s1}, {"f2", s2}, {"f3", ""}, {"f4", s4},
		}
		for i, w := range want {
			id := calls[i].(map[string]any)["id"].(string)
			base, gotSig := splitGeminiCallID(id)
			if base != w.id || string(gotSig) != w.sig {
				t.Fatalf("calls[%d]: base=%q sig=%q, want base=%q sig=%q", i, base, gotSig, w.id, w.sig)
			}
		}
		if len(pending) != 0 {
			t.Fatalf("消费完队列后 pendingSigs 应为空: %d", len(pending))
		}
	})

	t.Run("cross_frame_fifo_state", func(t *testing.T) {
		frames := []*geminiContent{
			{Parts: []geminiPart{thoughtSig("t", "U0lHXzE="), sigPart("U0lHXzM=")}},
			{Parts: []geminiPart{fcPart("f1", "U0lHXzI=")}},
			{Parts: []geminiPart{fcPart("f2", "")}},
		}
		var pending [][]byte
		seq := 0
		var gotIDs []string
		for _, f := range frames {
			_, _, calls := geminiExtractPartsWithState(f, &pending, &seq)
			for _, tc := range calls {
				gotIDs = append(gotIDs, tc.(map[string]any)["id"].(string))
			}
		}
		if len(gotIDs) != 2 {
			t.Fatalf("want 2 tool calls across frames, got %d", len(gotIDs))
		}
		b1, sig1 := splitGeminiCallID(gotIDs[0])
		b2, sig2 := splitGeminiCallID(gotIDs[1])
		if b1 != "f1" || string(sig1) != s2 {
			t.Fatalf("跨帧 fc1 应使用自身 S2: base=%q sig=%q", b1, sig1)
		}
		if b2 != "f2" || string(sig2) != s3 {
			t.Fatalf("跨帧 fc1 自带签名弹掉 S1 后，fc2 应弹出 S3: base=%q sig=%q", b2, sig2)
		}
		if len(pending) != 0 {
			t.Fatalf("跨帧消费后 pendingSigs 应为空: %d", len(pending))
		}
	})
}
