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
	"encoding/json"
	"strings"
	"testing"
)

func gemMustMarshal(t *testing.T, m map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGeminiRequestToOpenAI_AntigravityToolFlow(t *testing.T) {
	raw := gemMustMarshal(t, map[string]any{
		"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "Be precise."}}},
		"sessionId":         "sess-123",
		"tools": []any{map[string]any{"functionDeclarations": []any{
			map[string]any{
				"name":        "get_weather",
				"description": "Weather",
				"parametersJsonSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"city":        map[string]any{"type": "string"},
						"toolSummary": map[string]any{"type": "string"},
						"toolAction":  map[string]any{"type": "string"},
					},
					"required":             []any{"toolSummary", "toolAction", "city"},
					"additionalProperties": false,
				},
			},
		}}},
		"toolConfig":       map[string]any{"functionCallingConfig": map[string]any{"mode": "AUTO"}},
		"generationConfig": map[string]any{"maxOutputTokens": 2048, "temperature": 0.2},
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "weather in Beijing"}}},
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"thought": true, "text": "let me think"},
				map[string]any{"functionCall": map[string]any{"name": "get_weather", "args": map[string]any{"city": "Beijing"}, "id": "call_1"}, "thoughtSignature": "SIG_A"},
				map[string]any{"functionCall": map[string]any{"name": "get_weather", "args": map[string]any{"city": "Shanghai"}, "id": "call_2"}},
			}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "call_1", "name": "get_weather", "response": map[string]any{"output": "20C"}}}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "call_2", "name": "get_weather", "response": map[string]any{"output": "25C"}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "summarize"}}},
		},
	})

	out, err := geminiRequestToOpenAI("my-svc-model", raw)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if out["model"] != "my-svc-model" {
		t.Fatalf("model = %v", out["model"])
	}
	msgs := out["messages"].([]map[string]any)
	if len(msgs) != 6 {
		t.Fatalf("messages 数 = %d，期望 6 roles=%v", len(msgs), rolesOf(msgs))
	}
	if msgs[0]["role"] != "system" || msgs[1]["role"] != "user" || msgs[2]["role"] != "assistant" ||
		msgs[3]["role"] != "tool" || msgs[4]["role"] != "tool" || msgs[5]["role"] != "user" {
		t.Fatalf("角色顺序错: %v", rolesOf(msgs))
	}
	calls := msgs[2]["tool_calls"].([]map[string]any)
	if len(calls) != 2 || calls[0]["id"] != "call_1" || calls[1]["id"] != "call_2" {
		t.Fatalf("tool_calls 错: %v", calls)
	}
	if msgs[3]["tool_call_id"] != "call_1" || msgs[3]["content"] != "20C" || msgs[4]["tool_call_id"] != "call_2" || msgs[4]["content"] != "25C" {
		t.Fatalf("tool 消息内容错: %v / %v", msgs[3], msgs[4])
	}
	if msgs[2]["reasoning_content"] != "let me think" {
		t.Fatalf("thought 未映射到 reasoning_content: %v", msgs[2])
	}
	tools := out["tools"].([]map[string]any)
	params := tools[0]["function"].(map[string]any)["parameters"].(map[string]any)
	props := params["properties"].(map[string]any)
	if _, ok := props["toolSummary"]; !ok {
		t.Fatalf("未采用 parametersJsonSchema 或误删 toolSummary: %v", params)
	}
	if _, has := params["additionalProperties"]; !has {
		t.Fatalf("桥接侧 parameters 不应被清洗 additionalProperties: %v", params)
	}
	b, _ := json.Marshal(out)
	s := string(b)
	if strings.Contains(s, "sess-123") || strings.Contains(s, "SIG_A") || strings.Contains(s, "thoughtSignature") {
		t.Fatalf("非目标字段泄漏到 OpenAI body: %s", s)
	}
	if toInt(out["max_tokens"]) != 2048 {
		t.Fatalf("max_tokens = %v want 2048", out["max_tokens"])
	}
	if out["temperature"].(float64) != 0.2 {
		t.Fatalf("temperature = %v", out["temperature"])
	}
}

func rolesOf(ms []map[string]any) []string {
	r := make([]string, len(ms))
	for i, m := range ms {
		r[i] = m["role"].(string)
	}
	return r
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

func TestGeminiRequestToOpenAI_ToolResultsReorderedAfterAssistant(t *testing.T) {
	raw := gemMustMarshal(t, map[string]any{
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "start"}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "c1", "name": "f", "args": map[string]any{}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "interleaved note"}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "c1", "name": "f", "response": map[string]any{"output": "done"}}}}},
		},
	})
	out, err := geminiRequestToOpenAI("m", raw)
	if err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]map[string]any)
	foundPair := false
	for i, m := range msgs {
		if m["role"] == "assistant" {
			if _, ok := m["tool_calls"]; ok {
				if i+1 >= len(msgs) || msgs[i+1]["role"] != "tool" || msgs[i+1]["tool_call_id"] != "c1" {
					t.Fatalf("tool 未紧跟所属 assistant: %v", rolesOf(msgs))
				}
				foundPair = true
			}
		}
	}
	if !foundPair {
		t.Fatalf("未找到 assistant 工具轮: %v", rolesOf(msgs))
	}
}

func TestGeminiRequestToOpenAI_OmitsMaxTokensWhenAbsentAndValidatesEmpty(t *testing.T) {
	out, err := geminiRequestToOpenAI("m", gemMustMarshal(t, map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, has := out["max_tokens"]; has {
		t.Fatalf("未传 maxOutputTokens 不应写 max_tokens: %v", out)
	}
	if _, err := geminiRequestToOpenAI("m", []byte(`{"contents":[]}`)); err == nil {
		t.Fatal("空 contents 应报错")
	}
	if _, err := geminiRequestToOpenAI("m", gemMustMarshal(t, map[string]any{
		"generationConfig": map[string]any{"candidateCount": 2},
		"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
	})); err == nil {
		t.Fatal("candidateCount=2 应报错")
	}
}

func TestGeminiRequestToOpenAI_FunctionResponseAndPartRules(t *testing.T) {
	raw := gemMustMarshal(t, map[string]any{
		"contents": []any{
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionResponse": map[string]any{"name": "f", "response": map[string]any{"output": "first", "content": "second"}}},
			}},
			map[string]any{"role": "user", "parts": []any{
				map[string]any{"functionResponse": map[string]any{"name": "g", "response": "plain"}},
			}},
			map[string]any{"role": "user", "parts": []any{
				map[string]any{"thought": true, "text": "u-thought "},
				map[string]any{"text": "u-text"},
			}},
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"thought": true, "text": "m-thought"},
				map[string]any{"text": "m-text"},
			}},
			map[string]any{"role": "user", "parts": []any{
				map[string]any{"text": "see"},
				map[string]any{"inlineData": map[string]any{"mimeType": "application/pdf", "data": "PDF"}},
				map[string]any{"inline_data": map[string]any{"mimeType": "image/png", "data": "PNG"}},
				map[string]any{"fileData": map[string]any{"fileUri": "https://example.com/pic.jpg"}},
				map[string]any{"file_data": map[string]any{"fileUri": "file:///local.png", "mimeType": "image/png"}},
			}},
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionCall": map[string]any{"name": "f", "args": "raw-arg"}},
			}},
		},
	})
	out, err := geminiRequestToOpenAI("m", raw)
	if err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]map[string]any)
	gotRoles := strings.Join(rolesOf(msgs), ",")
	if gotRoles != "tool,tool,user,assistant,user,assistant" {
		t.Fatalf("roles = %s, msgs=%v", gotRoles, msgs)
	}
	if msgs[0]["content"] != "first" || msgs[1]["content"] != "plain" {
		t.Fatalf("functionResponse content 取值错: %v / %v", msgs[0], msgs[1])
	}
	uText := msgs[2]["content"].(string)
	if !strings.Contains(uText, "u-thought") || !strings.Contains(uText, "u-text") {
		t.Fatalf("user thought 应按普通文本处理: %v", msgs[2])
	}
	if msgs[3]["reasoning_content"] != "m-thought" || msgs[3]["content"] != "m-text" {
		t.Fatalf("model 普通内容转换错: %v", msgs[3])
	}
	mediaParts, ok := msgs[4]["content"].([]map[string]any)
	if !ok || len(mediaParts) != 3 {
		t.Fatalf("图片 part 数量不符（非图片与非 http fileData 应跳过）: %v", msgs[4]["content"])
	}
	calls := msgs[5]["tool_calls"].([]map[string]any)
	if len(calls) != 1 || calls[0]["id"] == "" || calls[0]["id"] != msgs[5]["tool_calls"].([]map[string]any)[0]["id"] {
		t.Fatalf("兜底 id 异常: %v", calls)
	}
	if calls[0]["function"].(map[string]any)["arguments"] != `{"value":"raw-arg"}` {
		t.Fatalf("非 map args 应包成 value: %v", calls[0]["function"])
	}
}

func TestGeminiRequestToOpenAI_MultipleAssistantsToolOwnership(t *testing.T) {
	raw := gemMustMarshal(t, map[string]any{
		"contents": []any{
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "a1", "name": "f1", "args": map[string]any{}}}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "b1", "name": "f2", "args": map[string]any{}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "between"}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "b1", "name": "f2", "response": map[string]any{"output": "rb"}}}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "a1", "name": "f1", "response": map[string]any{"output": "ra"}}}}},
		},
	})
	out, err := geminiRequestToOpenAI("m", raw)
	if err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]map[string]any)
	for i, m := range msgs {
		if m["role"] != "assistant" {
			continue
		}
		calls := m["tool_calls"].([]map[string]any)
		if len(calls) != 1 {
			continue
		}
		id := calls[0]["id"].(string)
		if i+1 >= len(msgs) || msgs[i+1]["role"] != "tool" || msgs[i+1]["tool_call_id"] != id {
			t.Fatalf("tool_calls %s 后未紧跟对应 tool: %v", id, msgs)
		}
	}
}

func TestGeminiRequestToOpenAI_ToolsToolChoiceSystemAndGenerationConfig(t *testing.T) {
	raw := gemMustMarshal(t, map[string]any{
		"systemInstruction": map[string]any{"parts": []any{
			map[string]any{"text": "sys1"},
			map[string]any{"text": "sys2"},
		}},
		"tools": []any{
			map[string]any{"googleSearch": map[string]any{}},
			map[string]any{"functionDeclarations": []any{
				map[string]any{
					"name":       "f1",
					"parameters": map[string]any{"type": "object"},
				},
			}},
		},
		"toolConfig": map[string]any{"functionCallingConfig": map[string]any{
			"mode":                 "ANY",
			"allowedFunctionNames": []any{"f1"},
		}},
		"generationConfig": map[string]any{
			"maxOutputTokens":    0,
			"topP":               0.9,
			"stopSequences":      []any{"END"},
			"responseMimeType":   "application/json",
			"responseJsonSchema": map[string]any{"type": "object"},
			"thinkingConfig":     map[string]any{"thinkingLevel": "high", "thinkingBudget": 1024},
		},
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}},
		},
	})
	out, err := geminiRequestToOpenAI("m", raw)
	if err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]map[string]any)
	if msgs[0]["role"] != "system" || msgs[0]["content"] != "sys1\n\nsys2" {
		t.Fatalf("system 消息拼接不符: %v", msgs[0])
	}
	tools := out["tools"].([]map[string]any)
	if len(tools) != 1 {
		t.Fatalf("内置非 functionDeclarations 工具应忽略: %v", tools)
	}
	tc := out["tool_choice"].(map[string]any)
	if tc["type"] != "function" || tc["function"].(map[string]any)["name"] != "f1" {
		t.Fatalf("tool_choice ANY 单函数不符: %v", tc)
	}
	if _, has := out["max_tokens"]; has {
		t.Fatalf("maxOutputTokens=0 不应写 max_tokens: %v", out)
	}
	if out["top_p"].(float64) != 0.9 || out["reasoning_effort"] != "high" {
		t.Fatalf("generationConfig 映射错: %v", out)
	}
	rf := out["response_format"].(map[string]any)
	if rf["type"] != "json_schema" || rf["json_schema"].(map[string]any)["name"] != "response" {
		t.Fatalf("response_format 不符: %v", rf)
	}
}
