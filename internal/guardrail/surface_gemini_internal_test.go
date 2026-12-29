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
	"errors"
	"strings"
	"testing"
)

func TestGeminiRequestSurfaceScanAndMask(t *testing.T) {
	body := map[string]any{
		"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "sys secret"}}},
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{
				map[string]any{"text": "user secret"},
				map[string]any{"thought": true, "text": "thought not scanned"},
			}},
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionCall": map[string]any{"name": "f", "id": "c1", "args": map[string]any{"city": "beijing"}}},
				map[string]any{"functionCall": map[string]any{"name": "g", "args": map[string]any{"q": "x"}}},
			}},
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionResponse": map[string]any{"id": "c1", "name": "f", "response": map[string]any{"output": "result secret"}}},
			}},
		},
	}
	s := NewGeminiRequestSurface(body)
	if s.Route() != "gemini.generate" {
		t.Fatalf("Route = %s", s.Route())
	}
	units := s.Units()
	joined := make([]string, len(units))
	for i, u := range units {
		joined[i] = u.Text
	}
	all := strings.Join(joined, "|")
	if !strings.Contains(all, "sys secret") || !strings.Contains(all, "user secret") || !strings.Contains(all, "result secret") {
		t.Fatalf("漏扫普通文本/系统文本/工具结果: %v", joined)
	}
	if strings.Contains(all, "thought not scanned") {
		t.Fatalf("不应扫描 thought part: %v", joined)
	}
	argsFound := false
	for _, u := range units {
		if u.Kind == UnitKindToolArguments && strings.Contains(u.Text, "beijing") {
			argsFound = true
		}
	}
	if !argsFound {
		t.Fatalf("functionCall.args 应作为工具参数单元扫描: %v", joined)
	}

	masked := make([]string, len(units))
	for i, u := range units {
		if u.Kind == UnitKindToolArguments {
			masked[i] = "{\"city\":\"masked\"}"
		} else {
			masked[i] = "[M]"
		}
	}
	if err := s.ApplyMask(masked); err != nil {
		t.Fatalf("ApplyMask err = %v", err)
	}
	b, err := s.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	contents := out["contents"].([]any)
	modelParts := contents[1].(map[string]any)["parts"].([]any)
	fc := modelParts[0].(map[string]any)["functionCall"].(map[string]any)
	if fc["args"].(map[string]any)["city"] != "masked" {
		t.Fatalf("args 未正确回写为对象: %v", fc)
	}
	if modelParts[1].(map[string]any)["functionCall"].(map[string]any)["name"] != "g" {
		t.Fatalf("第二个 functionCall 被损坏: %v", modelParts[1])
	}
	userParts := contents[0].(map[string]any)["parts"].([]any)
	if userParts[1].(map[string]any)["text"] != "thought not scanned" {
		t.Fatalf("thought part 被误改: %v", userParts[1])
	}
}

func TestGeminiResponseSurfacePreservesThoughtSignature(t *testing.T) {
	body := map[string]any{
		"candidates": []any{map[string]any{
			"role": "model",
			"content": map[string]any{"role": "model", "parts": []any{
				map[string]any{"text": "answer secret"},
				map[string]any{"functionCall": map[string]any{"name": "f", "args": map[string]any{"a": "x"}}, "thoughtSignature": "SIG_KEEP"},
			}},
		}},
	}
	s := NewGeminiResponseSurface(body)
	masked := make([]string, len(s.Units()))
	for i, u := range s.Units() {
		if u.Kind == UnitKindToolArguments {
			masked[i] = u.Text
		} else {
			masked[i] = "[R]"
		}
	}
	if err := s.ApplyMask(masked); err != nil {
		t.Fatal(err)
	}
	b, _ := s.Bytes()
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	parts := out["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	if parts[1].(map[string]any)["thoughtSignature"] != "SIG_KEEP" {
		t.Fatalf("thoughtSignature 丢失: %v", parts[1])
	}
}

func TestGeminiSurfaceRejectCrossChannelWrite(t *testing.T) {
	body := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "a"}}}}}
	s := NewGeminiRequestSurface(body)
	if err := s.ApplyMask([]string{"b"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyMessages(s.Messages()); err == nil {
		t.Fatal("先 ApplyMask 后 ApplyMessages 应返回错误")
	}
}

func TestGeminiSurfaceApplyMessagesWriteBack(t *testing.T) {
	body := map[string]any{
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{
				map[string]any{"text": "hello"},
				map[string]any{"text": "world"},
				map[string]any{"thought": true, "text": "keep thought"},
			}},
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionResponse": map[string]any{"id": "c1", "response": map[string]any{"content": "tool out"}}},
			}},
		},
	}
	s := NewGeminiRequestSurface(body)
	rows := s.Messages()
	if len(rows) != 2 || rows[0].Role != "user" || rows[0].Content != "hello\nworld" || rows[1].Role != "tool" || rows[1].ToolCallID != "c1" {
		t.Fatalf("Messages 结构不符合预期: %+v", rows)
	}
	rows[0].Content = "merged text"
	rows[1].Content = "masked tool"
	if err := s.ApplyMessages(rows); err != nil {
		t.Fatalf("ApplyMessages err = %v", err)
	}
	contents := body["contents"].([]any)
	userParts := contents[0].(map[string]any)["parts"].([]any)
	if userParts[0].(map[string]any)["text"] != "merged text" || userParts[1].(map[string]any)["text"] != "" {
		t.Fatalf("user 文本块回写不符合预期: %v", userParts)
	}
	if userParts[2].(map[string]any)["text"] != "keep thought" {
		t.Fatalf("thought part 不应被 ApplyMessages 修改: %v", userParts[2])
	}
	toolResp := contents[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)
	if toolResp["content"] != "masked tool" {
		t.Fatalf("functionResponse.response.content 未回写: %v", toolResp)
	}
	if err := s.ApplyMask(make([]string, len(s.Units()))); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("ApplyMessages 后再 ApplyMask 应返回 ErrInvalidConfig，实际: %v", err)
	}

	before, _ := s.Bytes()
	badRows := s.Messages()
	badRows[0].Role = "assistant"
	badRows[0].Content = "should not apply"
	if err := s.ApplyMessages(badRows); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("Role 不匹配应返回 ErrInvalidConfig，实际: %v", err)
	}
	after, _ := s.Bytes()
	if string(before) != string(after) {
		t.Fatalf("校验失败不应改动 body: before=%s after=%s", before, after)
	}
}

func TestGeminiSurfaceApplyMaskAtomicValidation(t *testing.T) {
	for _, bad := range []string{"not-json", "null", "[1,2]", "\"str\""} {
		body := map[string]any{
			"contents": []any{map[string]any{"role": "model", "parts": []any{
				map[string]any{"text": "keep me"},
				map[string]any{"functionCall": map[string]any{"name": "f", "args": map[string]any{"a": "x"}}, "thoughtSignature": "SIG"},
			}}},
		}
		s := NewGeminiRequestSurface(body)
		if err := s.ApplyMask([]string{"CHANGED", bad}); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("ApplyMask(%q) 应返回 ErrInvalidConfig，实际: %v", bad, err)
		}
		parts := body["contents"].([]any)[0].(map[string]any)["parts"].([]any)
		if parts[0].(map[string]any)["text"] != "keep me" {
			t.Fatalf("预校验失败时不应写入前面的 unit: %v", parts[0])
		}
		if parts[1].(map[string]any)["thoughtSignature"] != "SIG" {
			t.Fatalf("thoughtSignature 不应被改动: %v", parts[1])
		}
	}
}

func TestGeminiSurfaceNilBodyAndResponseMessages(t *testing.T) {
	req := NewGeminiRequestSurface(nil)
	if len(req.Units()) != 0 || req.Messages() != nil {
		t.Fatalf("nil body 应返回空视图")
	}
	if err := req.ApplyMask(nil); err != nil {
		t.Fatalf("空 Surface ApplyMask(nil) 应成功: %v", err)
	}

	body := map[string]any{
		"candidates": []any{
			map[string]any{"content": map[string]any{"parts": []any{
				map[string]any{"text": "first"},
				map[string]any{"thought": true, "text": "hidden"},
				map[string]any{"text": "second"},
			}}},
			map[string]any{"content": map[string]any{"parts": []any{
				map[string]any{"functionResponse": map[string]any{"response": map[string]any{"other": "whole map"}}},
			}}},
		},
	}
	s := NewGeminiResponseSurface(body)
	rows := s.Messages()
	if len(rows) != 1 || rows[0].Role != "assistant" || rows[0].Content != "first\nsecond" {
		t.Fatalf("响应侧 Messages 不符合预期: %+v", rows)
	}
	foundWholeResp := false
	for _, u := range s.Units() {
		if strings.Contains(u.Text, "whole map") {
			foundWholeResp = true
		}
	}
	if !foundWholeResp {
		t.Fatalf("functionResponse.response 非 output/content 字符串时整体 JSON 也应进 Units: %+v", s.Units())
	}
	rows[0].Content = "rewritten"
	if err := s.ApplyMessages(rows); err != nil {
		t.Fatalf("响应侧 ApplyMessages err = %v", err)
	}
	parts := body["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	if parts[0].(map[string]any)["text"] != "rewritten" || parts[2].(map[string]any)["text"] != "" || parts[1].(map[string]any)["text"] != "hidden" {
		t.Fatalf("响应侧 ApplyMessages 写回不符合预期: %v", parts)
	}
}
