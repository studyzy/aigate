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
	// in1 的前置正文 "hello " 必须保留且先于 functionCall 下发。
	posHello := strings.Index(full, "hello ")
	if posHello < 0 || posHello > posFC {
		t.Fatalf("in1 前置正文 hello 丢失或未在 functionCall 之前: posHello=%d posFC=%d raw=%s", posHello, posFC, full)
	}
	if got := concatGemRawText(full); !strings.HasPrefix(got, "hello ") {
		t.Fatalf("in1 前置正文未保留在正文流开头: got=%q", got)
	}
}

func gemFunctionCalls(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var fcs []map[string]any
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(line[6:]))
		dec.UseNumber()
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			t.Fatalf("输出帧不是合法 JSON: %v line=%s", err, line)
		}
		cands, _ := obj["candidates"].([]any)
		for _, c := range cands {
			cm, _ := c.(map[string]any)
			content, _ := cm["content"].(map[string]any)
			parts, _ := content["parts"].([]any)
			for _, p := range parts {
				pm, _ := p.(map[string]any)
				if fc, ok := pm["functionCall"].(map[string]any); ok {
					fcs = append(fcs, fc)
				}
			}
		}
	}
	return fcs
}

func gemFCPart(name string, args any) map[string]any {
	fc := map[string]any{"name": name}
	if args != nil {
		fc["args"] = args
	}
	return map[string]any{"functionCall": fc}
}

func TestStreamRewriterGeminiMixedFrameCrossToken(t *testing.T) {
	cases := []struct {
		name  string
		f1    string
		f2Txt string
	}{
		{name: "tail_len_31_truncation_boundary", f1: "Contact [[AIGATE_PII:EMAIL_ADDRESS:3f9a", f2Txt: "1c2b4d5e6f70]] for details"},
		{name: "tail_len_under_31_early_split", f1: "Contact [[AIGATE_PII:EMAIL_ADD", f2Txt: "RESS:3f9a1c2b4d5e6f70]] for details"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rw := NewStreamRewriter("gemini.generate", testDetok())
			in1 := gemFrame(t, []any{gemTextPart(tc.f1)}, "")
			in2 := gemFrame(t, []any{
				gemTextPart(tc.f2Txt),
				map[string]any{
					"functionCall":     map[string]any{"name": "f", "args": map[string]any{"email": detokTok1}},
					"thoughtSignature": "SIG_MIX",
				},
			}, "")
			in3 := gemFrame(t, []any{}, "STOP")
			full := string(rw.Write([]byte(in1))) + string(rw.Write([]byte(in2))) + string(rw.Write([]byte(in3))) + string(rw.Finish())

			if got := concatGemRawText(full); got != "Contact zhangsan@example.com for details" {
				t.Fatalf("跨帧令牌在混合 functionCall 帧被截断或打断: got=%q want=%q raw=%s", got, "Contact zhangsan@example.com for details", full)
			}
			if strings.Contains(full, "EMAIL_ADDRESS:") {
				t.Fatalf("正文残留令牌串: %s", full)
			}
			posText := strings.Index(full, "Contact zhangsan@example.com")
			posFC := strings.Index(full, "functionCall")
			posFin := strings.Index(full, "finishReason")
			if posText < 0 || posFC < 0 || posFin < 0 || !(posText < posFC && posFC < posFin) {
				t.Fatalf("顺序应为正文在前、functionCall 其次、finishReason 最后: text=%d fc=%d fin=%d raw=%s", posText, posFC, posFin, full)
			}
			fcs := gemFunctionCalls(t, full)
			if len(fcs) != 1 {
				t.Fatalf("functionCall 数量错误: got=%d want=1", len(fcs))
			}
			args, _ := fcs[0]["args"].(map[string]any)
			if args["email"] != "zhangsan@example.com" {
				t.Fatalf("args 内令牌未还原: %#v", args)
			}
		})
	}
}

func TestStreamRewriterGeminiNonTerminalOtherKeepsPending(t *testing.T) {
	cases := []struct {
		name string
		mid  string
	}{
		{name: "thought_only", mid: ""},
		{name: "signature_only", mid: gemFrame(t, []any{map[string]any{"thoughtSignature": "SIG_ONLY"}}, "")},
		{name: "usage_only", mid: "data: {\"usageMetadata\":{\"totalTokenCount\":12},\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[]}}]}\n\n"},
	}
	cases[0].mid = gemFrame(t, []any{map[string]any{"thought": true, "thoughtSignature": "SIG_THOUGHT"}}, "")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rw := NewStreamRewriter("gemini.generate", testDetok())
			in1 := gemFrame(t, []any{gemTextPart("Contact [[AIGATE_PII:EMAIL_ADD")}, "")
			in3 := gemFrame(t, []any{gemTextPart("RESS:3f9a1c2b4d5e6f70]] tail")}, "")
			in4 := gemFrame(t, []any{}, "STOP")
			full := string(rw.Write([]byte(in1))) + string(rw.Write([]byte(tc.mid))) +
				string(rw.Write([]byte(in3))) + string(rw.Write([]byte(in4))) + string(rw.Finish())

			if got := concatGemRawText(full); got != "Contact zhangsan@example.com tail" {
				t.Fatalf("非终止元数据帧打断跨帧令牌拼接: got=%q want=%q raw=%s", got, "Contact zhangsan@example.com tail", full)
			}
			trimmedMid := strings.TrimSpace(tc.mid)
			if !strings.Contains(full, trimmedMid) {
				t.Fatalf("非终止 frameOther 帧应逐字节原样透传: mid=%s full=%s", trimmedMid, full)
			}
			posText := strings.Index(full, "zhangsan@example.com")
			posFin := strings.Index(full, "finishReason")
			if posText < 0 || posFin < 0 || posText > posFin {
				t.Fatalf("正文应在 finishReason 之前: posText=%d posFin=%d", posText, posFin)
			}
		})
	}
}

func TestStreamRewriterGeminiMixedNewTailDoesNotHoldOrDuplicateFC(t *testing.T) {
	rw := NewStreamRewriter("gemini.generate", testDetok())
	in1 := gemFrame(t, []any{
		gemTextPart("pre [[AIGATE_PII:EMAIL_ADDRESS:3f9a"),
		map[string]any{"functionCall": map[string]any{"name": "f1", "args": map[string]any{"phone": detokTok2}}},
	}, "")
	out1 := string(rw.Write([]byte(in1)))
	if !strings.Contains(out1, "functionCall") {
		t.Fatalf("混合帧含未闭合尾巴时不应整帧扣住 functionCall 不发: %q", out1)
	}
	in2 := gemFrame(t, []any{gemTextPart("1c2b4d5e6f70]] tail")}, "")
	in3 := gemFrame(t, []any{}, "STOP")
	full := out1 + string(rw.Write([]byte(in2))) + string(rw.Write([]byte(in3))) + string(rw.Finish())
	if got := concatGemRawText(full); got != "pre zhangsan@example.com tail" {
		t.Fatalf("正文拼接错误或重复丢失: got=%q want=%q full=%s", got, "pre zhangsan@example.com tail", full)
	}
	if n := strings.Count(full, "\"functionCall\""); n != 1 {
		t.Fatalf("functionCall 应恰好下发一次, got=%d raw=%s", n, full)
	}
	if !strings.Contains(full, "13800138000") {
		t.Fatalf("functionCall args 令牌未还原: %s", full)
	}
}

func TestStreamRewriterGeminiArgsLeafDetokPreservesEscapesAndNumbers(t *testing.T) {
	special := "win \"path\"\\dir\nnext@example.com"
	d := NewDetokenizer(map[string]string{
		detokTok1: special,
		detokTok2: "13800138000",
	})
	bigNum := "9007199254740993"
	hugeNum := "123456789012345678901234567890"
	in := gemFrame(t, []any{
		map[string]any{
			"functionCall": map[string]any{
				"name": "f1",
				"args": map[string]any{
					"path": detokTok1,
					"nested": map[string]any{
						"arr": []any{detokTok2, json.Number("7"), json.Number(bigNum)},
						"m":   map[string]any{"k": detokTok1},
					},
					"big":  json.Number(hugeNum),
					"flag": true,
				},
			},
			"thoughtSignature": "SIG_ARGS",
		},
		gemFCPart("f2", "token="+detokTok2),
		gemFCPart("f3", nil),
	}, "")
	rw := NewStreamRewriter("gemini.generate", d)
	full := string(rw.Write([]byte(in))) + string(rw.Finish())

	fcs := gemFunctionCalls(t, full)
	if len(fcs) != 3 {
		t.Fatalf("functionCall 数量错误: got=%d want=3", len(fcs))
	}
	args1, ok := fcs[0]["args"].(map[string]any)
	if !ok {
		t.Fatalf("args1 不是 map: %#v", fcs[0]["args"])
	}
	if args1["path"] != special {
		t.Fatalf("含引号/反斜杠/换行的原文未正确还原: got=%q want=%q", args1["path"], special)
	}
	nested, _ := args1["nested"].(map[string]any)
	arr, _ := nested["arr"].([]any)
	if len(arr) != 3 || arr[0] != "13800138000" {
		t.Fatalf("嵌套数组令牌未还原: %#v", arr)
	}
	if n, ok := arr[2].(json.Number); !ok || n.String() != bigNum {
		t.Fatalf("嵌套大整数精度丢失: %#v", arr[2])
	}
	m, _ := nested["m"].(map[string]any)
	if m["k"] != special {
		t.Fatalf("嵌套 map 字符串叶子未还原: %#v", m["k"])
	}
	if n, ok := args1["big"].(json.Number); !ok || n.String() != hugeNum {
		t.Fatalf("超大整数精度丢失: %#v", args1["big"])
	}
	if !strings.Contains(full, hugeNum) || !strings.Contains(full, "SIG_ARGS") {
		t.Fatalf("原始大整数字面量或 thoughtSignature 丢失: %s", full)
	}
	if s, ok := fcs[1]["args"].(string); !ok || s != "token=13800138000" {
		t.Fatalf("字符串形态 args 未还原: %#v", fcs[1]["args"])
	}
	if _, exists := fcs[2]["args"]; exists {
		t.Fatalf("缺失 args 的 functionCall 不应被补出 args 字段: %#v", fcs[2])
	}
}

func TestParseGeminiSSEIndependentFunctionCallArgs(t *testing.T) {
	raw := gemFrame(t, []any{
		map[string]any{"functionCall": map[string]any{"name": "f1", "args": map[string]any{"q": "SECRET_ALPHA_WORD"}}},
	}, "") +
		gemFrame(t, []any{
			map[string]any{"functionCall": map[string]any{"name": "f_noargs"}},
			map[string]any{"functionCall": map[string]any{"name": "f_null", "args": nil}},
		}, "") +
		gemFrame(t, []any{
			map[string]any{"functionCall": map[string]any{"name": "f2", "args": map[string]any{"q": "SECRET_OMEGA_WORD"}}},
		}, "")

	acc := NewAccumulator("gemini.generate")()
	_, _ = acc.Write([]byte(raw))
	texts := acc.Texts()
	joined := strings.Join(texts, "|")
	if !strings.Contains(joined, "SECRET_ALPHA_WORD") || !strings.Contains(joined, "SECRET_OMEGA_WORD") {
		t.Fatalf("独立 functionCall 的敏感参数丢失: %q", texts)
	}
	for _, seg := range texts {
		if strings.Contains(seg, "null") {
			t.Fatalf("args 缺失或为 nil 时不应产生 null 扫描文本: %q", seg)
		}
	}
	foundSep := false
	for _, seg := range texts {
		if strings.Contains(seg, "}{") {
			t.Fatalf("不同独立 functionCall 的 JSON 不应直接粘连: %q", seg)
		}
		if strings.Contains(seg, "}\n{") {
			foundSep = true
		}
	}
	if !foundSep {
		t.Fatalf("同一通道内多个独立 functionCall 之间应有分隔符: %q", texts)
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
