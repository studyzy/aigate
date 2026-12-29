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

package guardrail

import (
	"encoding/json"
	"strings"
	"testing"
)

func gemFrame(t *testing.T, parts []any, finish string) string {
	t.Helper()
	cand := map[string]any{"content": map[string]any{"role": "model", "parts": parts}}
	if finish != "" {
		cand["finishReason"] = finish
	}
	b, err := json.Marshal(map[string]any{"candidates": []any{cand}})
	if err != nil {
		t.Fatal(err)
	}
	return "data: " + string(b) + "\n\n"
}

func gemTextPart(s string) map[string]any { return map[string]any{"text": s} }

func TestParseGeminiSSEAndAccumulator(t *testing.T) {
	raw := gemFrame(t, []any{map[string]any{"thought": true, "text": "THOUGHT_SECRET"}, gemTextPart("hello ")}, "") +
		gemFrame(t, []any{gemTextPart("world"), map[string]any{"functionCall": map[string]any{"name": "f", "args": map[string]any{"k": "secretarg"}}}}, "STOP")
	acc := NewAccumulator("gemini.generate")()
	_, _ = acc.Write([]byte(raw))
	texts := strings.Join(acc.Texts(), "|")
	if !strings.Contains(texts, "hello world") {
		t.Fatalf("正文未按 channel 拼接: %s", texts)
	}
	if !strings.Contains(texts, "secretarg") {
		t.Fatalf("functionCall 参数未纳入流式扫描: %s", texts)
	}
	if strings.Contains(texts, "THOUGHT_SECRET") {
		t.Fatalf("thought 文本不应混入正文扫描通道: %s", texts)
	}
}

func TestStreamRewriterGeminiOrderAndMultiPart(t *testing.T) {
	rw := NewStreamRewriter("gemini.generate", testDetok())
	in1 := gemFrame(t, []any{gemTextPart("before "), gemTextPart("[[AIGATE_PII:EMAIL_ADD")}, "")
	out1 := rw.Write([]byte(in1))
	in2 := gemFrame(t, []any{gemTextPart("RESS:3f9a1c2b4d5e6f70]] after")}, "")
	in3 := gemFrame(t, []any{}, "STOP")
	all := string(out1) + string(rw.Write([]byte(in2))) + string(rw.Write([]byte(in3))) + string(rw.Finish())

	gotText := concatGemRawText(all)
	if gotText != "before zhangsan@example.com after" {
		t.Fatalf("正文还原或同帧多 part 丢失: got=%q raw=%s", gotText, all)
	}
	posText := strings.LastIndex(all, "after")
	posFin := strings.LastIndex(all, `"finishReason"`)
	if posFin < 0 || posText < 0 || posText > posFin {
		t.Fatalf("正文出现在 finishReason 之后: posText=%d posFin=%d raw=%s", posText, posFin, all)
	}
}

func TestStreamRewriterGeminiFlushBeforeFunctionCall(t *testing.T) {
	in1 := gemFrame(t, []any{gemTextPart("hello [[AIGATE_PII:EMAIL_ADD")}, "")
	in2 := gemFrame(t, []any{map[string]any{
		"functionCall":     map[string]any{"name": "f", "args": map[string]any{"email": "[[AIGATE_PII:EMAIL_ADDRESS:3f9a1c2b4d5e6f70]]"}},
		"thoughtSignature": "SIG_KEEP",
	}}, "")
	in3 := gemFrame(t, []any{}, "STOP")
	rw2 := NewStreamRewriter("gemini.generate", testDetok())
	full := string(rw2.Write([]byte(in1))) + string(rw2.Write([]byte(in2))) + string(rw2.Write([]byte(in3))) + string(rw2.Finish())
	posFC := strings.Index(full, "functionCall")
	posFin := strings.Index(full, "finishReason")
	if posFC < 0 || posFin < 0 || posFC > posFin {
		t.Fatalf("functionCall 应在 finishReason 之前: %s", full)
	}
	if strings.Contains(full, "EMAIL_ADDRESS:") {
		t.Fatalf("functionCall.args 内的令牌未被还原: %s", full)
	}
	if !strings.Contains(full, "SIG_KEEP") {
		t.Fatalf("thoughtSignature 被改写丢失: %s", full)
	}
}

func concatGemRawText(raw string) string {
	var sb strings.Builder
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(line[6:]), &obj) != nil {
			continue
		}
		cands, _ := obj["candidates"].([]any)
		for _, c := range cands {
			cm, _ := c.(map[string]any)
			content, _ := cm["content"].(map[string]any)
			parts, _ := content["parts"].([]any)
			for _, p := range parts {
				pm, _ := p.(map[string]any)
				if s, ok := pm["text"].(string); ok {
					sb.WriteString(s)
				}
			}
		}
	}
	return sb.String()
}
