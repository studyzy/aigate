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
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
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
	t.Parallel()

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
	assertValidOpenAIToolSequence(t, msgs)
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

// assertValidOpenAIToolSequence 校验 OpenAI 工具消息序列合法性：
// 每个连续 tool 块的前一条必须是带非空 tool_calls 的 assistant，块内每个 tool_call_id
// 都属于这一个 assistant 的 tool_calls、不重复，且块长度不超过 tool_calls 数量。
func assertValidOpenAIToolSequence(t *testing.T, msgs []map[string]any) {
	t.Helper()
	for i := 0; i < len(msgs); i++ {
		if msgs[i]["role"] != "tool" {
			continue
		}
		if i > 0 && msgs[i-1]["role"] == "tool" {
			// 连续 tool 块已在块首统一校验。
			continue
		}
		if i == 0 || msgs[i-1]["role"] != "assistant" {
			t.Fatalf("连续 tool 块未紧跟 assistant: start=%d roles=%v", i, rolesOf(msgs))
		}
		calls, ok := msgs[i-1]["tool_calls"].([]map[string]any)
		if !ok || len(calls) == 0 {
			t.Fatalf("tool 块前的 assistant 缺少非空 tool_calls: idx=%d msg=%v", i-1, msgs[i-1])
		}
		allowed := map[string]bool{}
		for _, c := range calls {
			id, _ := c["id"].(string)
			if id != "" {
				allowed[id] = true
			}
		}
		seen := map[string]bool{}
		end := i
		for end < len(msgs) && msgs[end]["role"] == "tool" {
			id, _ := msgs[end]["tool_call_id"].(string)
			if id == "" || !allowed[id] {
				t.Fatalf("tool_call_id %q 不属于紧邻的前置 assistant: blockStart=%d msg=%v assistant=%v", id, i, msgs[end], msgs[i-1])
			}
			if seen[id] {
				t.Fatalf("同一 tool 块内 tool_call_id 重复: %q roles=%v", id, rolesOf(msgs))
			}
			seen[id] = true
			end++
		}
		if end-i > len(calls) {
			t.Fatalf("tool 块消息数 %d 超过 assistant 的 tool_calls 数 %d", end-i, len(calls))
		}
		i = end - 1
	}
}

func TestGeminiRequestToOpenAI_ToolResultsReorderedAfterAssistant(t *testing.T) {
	t.Parallel()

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
	assertValidOpenAIToolSequence(t, msgs)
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
	if got := strings.Join(rolesOf(msgs), ","); got != "user,assistant,tool,user" {
		t.Fatalf("插入交织 user 文本后的角色顺序 = %s, 期望 user,assistant,tool,user (msgs=%v)", got, msgs)
	}
	if msgs[2]["content"] != "done" || msgs[3]["content"] != "interleaved note" {
		t.Fatalf("重排后 tool/user 内容错位: %v / %v", msgs[2], msgs[3])
	}
}

func TestGeminiRequestToOpenAI_OmitsMaxTokensWhenAbsentAndValidatesEmpty(t *testing.T) {
	t.Parallel()

	out, err := geminiRequestToOpenAI("m", gemMustMarshal(t, map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, has := out["max_tokens"]; has {
		t.Fatalf("未传 maxOutputTokens 不应写 max_tokens: %v", out)
	}
	assertValidOpenAIToolSequence(t, out["messages"].([]map[string]any))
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
	t.Parallel()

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
			map[string]any{"role": "user", "parts": []any{
				map[string]any{"functionResponse": map[string]any{"name": "f", "response": map[string]any{"output": "res-f"}}},
			}},
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionCall": map[string]any{"name": "h", "args": map[string]any{}}},
			}},
			map[string]any{"role": "user", "parts": []any{
				map[string]any{"functionResponse": map[string]any{"name": "h", "response": map[string]any{"output": "res-h"}}},
			}},
		},
	})
	out, err := geminiRequestToOpenAI("m", raw)
	if err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]map[string]any)
	assertValidOpenAIToolSequence(t, msgs)
	gotRoles := strings.Join(rolesOf(msgs), ",")
	if gotRoles != "user,user,user,assistant,user,assistant,tool,assistant,tool" {
		t.Fatalf("roles = %s, msgs=%v", gotRoles, msgs)
	}
	// 前两条 functionResponse 无任何前序 tool_calls，属真孤儿，应转为保留工具名与结果的 user 文本。
	if msgs[0]["content"] != "[tool response from f]: first" || msgs[1]["content"] != "[tool response from g]: plain" {
		t.Fatalf("孤儿 functionResponse 内容或取值优先级错: %v / %v", msgs[0], msgs[1])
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
	callsH := msgs[7]["tool_calls"].([]map[string]any)
	if len(calls) != 1 || len(callsH) != 1 {
		t.Fatalf("tool_calls 数量异常: %v / %v", calls, callsH)
	}
	idF, _ := calls[0]["id"].(string)
	idH, _ := callsH[0]["id"].(string)
	if idF == "" || idH == "" || idF == idH {
		t.Fatalf("兜底 id 必须非空且同一请求内互不相同: %q vs %q", idF, idH)
	}
	// 真正验证配对关系：无 id 的 functionResponse 按 name 命中对应 functionCall 的兜底 id。
	if msgs[6]["tool_call_id"] != idF || msgs[6]["content"] != "res-f" ||
		msgs[8]["tool_call_id"] != idH || msgs[8]["content"] != "res-h" {
		t.Fatalf("兜底 id 与对应 tool 消息未配对: %v / %v / %v / %v", msgs[6], msgs[5], msgs[8], msgs[7])
	}
	if calls[0]["function"].(map[string]any)["arguments"] != `{"value":"raw-arg"}` {
		t.Fatalf("非 map args 应包成 value: %v", calls[0]["function"])
	}
}

func TestGeminiRequestToOpenAI_MultipleAssistantsToolOwnership(t *testing.T) {
	t.Parallel()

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
	assertValidOpenAIToolSequence(t, msgs)
	// 完整角色序列与精确位置断言：不允许漏掉任一 assistant 或错位归并 tool。
	if got := strings.Join(rolesOf(msgs), ","); got != "assistant,tool,assistant,tool,user" {
		t.Fatalf("roles = %s, 期望 assistant,tool,assistant,tool,user (msgs=%v)", got, msgs)
	}
	for _, tc := range []struct {
		aIdx    int
		tIdx    int
		callID  string
		content string
	}{
		{aIdx: 0, tIdx: 1, callID: "a1", content: "ra"},
		{aIdx: 2, tIdx: 3, callID: "b1", content: "rb"},
	} {
		aCalls, ok := msgs[tc.aIdx]["tool_calls"].([]map[string]any)
		if !ok || len(aCalls) != 1 || aCalls[0]["id"] != tc.callID {
			t.Fatalf("位置 %d 应为 assistant(%s): %v", tc.aIdx, tc.callID, msgs[tc.aIdx])
		}
		if msgs[tc.tIdx]["role"] != "tool" || msgs[tc.tIdx]["tool_call_id"] != tc.callID || msgs[tc.tIdx]["content"] != tc.content {
			t.Fatalf("位置 %d 应为紧跟 %s 的 tool(%s, %s): %v", tc.tIdx, tc.callID, tc.callID, tc.content, msgs[tc.tIdx])
		}
	}
	if msgs[4]["role"] != "user" || msgs[4]["content"] != "between" {
		t.Fatalf("交织 user 文本应保留在末尾位置: %v", msgs[4])
	}
}

func TestGeminiRequestToOpenAI_ToolsToolChoiceSystemAndGenerationConfig(t *testing.T) {
	t.Parallel()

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
	assertValidOpenAIToolSequence(t, msgs)
}

// TestGeminiRequestToOpenAI_ReviewerNoIDAcrossAssistants 复现评审场景：
// A1(c1/fa)、A2(c2/fb) 后接无 id 的 fr{name:fa}、fr{name:fb}，不得错配或产生孤儿 tool_call_id。
func TestGeminiRequestToOpenAI_ReviewerNoIDAcrossAssistants(t *testing.T) {
	t.Parallel()

	raw := gemMustMarshal(t, map[string]any{
		"contents": []any{
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "c1", "name": "fa", "args": map[string]any{}}}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "c2", "name": "fb", "args": map[string]any{}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "fa", "response": map[string]any{"output": "ra"}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "fb", "response": map[string]any{"output": "rb"}}}}},
		},
	})
	out, err := geminiRequestToOpenAI("m", raw)
	if err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]map[string]any)
	assertValidOpenAIToolSequence(t, msgs)
	if got := strings.Join(rolesOf(msgs), ","); got != "assistant,tool,assistant,tool" {
		t.Fatalf("roles = %s, 期望 assistant,tool,assistant,tool (msgs=%v)", got, msgs)
	}
	if len(msgs[0]["tool_calls"].([]map[string]any)) != 1 || msgs[0]["tool_calls"].([]map[string]any)[0]["id"] != "c1" ||
		msgs[1]["tool_call_id"] != "c1" || msgs[1]["content"] != "ra" {
		t.Fatalf("A1(c1) 与其结果 ra 配对错误: %v / %v", msgs[0], msgs[1])
	}
	if len(msgs[2]["tool_calls"].([]map[string]any)) != 1 || msgs[2]["tool_calls"].([]map[string]any)[0]["id"] != "c2" ||
		msgs[3]["tool_call_id"] != "c2" || msgs[3]["content"] != "rb" {
		t.Fatalf("A2(c2) 与其结果 rb 配对错误: %v / %v", msgs[2], msgs[3])
	}
}

// TestGeminiRequestToOpenAI_SameNameToolNoIDAcrossAssistants 验证跨 assistant 同名工具无 id 结果不错配，
// 且最近 assistant 同名项已消费时会继续向更早的前序 assistant 查找。
func TestGeminiRequestToOpenAI_SameNameToolNoIDAcrossAssistants(t *testing.T) {
	t.Parallel()

	t.Run("同名工具先配最近再向更早 assistant 继续查找", func(t *testing.T) {
		raw := gemMustMarshal(t, map[string]any{
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "c1", "name": "fa", "args": map[string]any{}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "c2", "name": "fa", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "fa", "response": map[string]any{"output": "r_first"}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "fa", "response": map[string]any{"output": "r_second"}}}}},
			},
		})
		out, err := geminiRequestToOpenAI("m", raw)
		if err != nil {
			t.Fatal(err)
		}
		msgs := out["messages"].([]map[string]any)
		assertValidOpenAIToolSequence(t, msgs)
		if got := strings.Join(rolesOf(msgs), ","); got != "assistant,tool,assistant,tool" {
			t.Fatalf("roles = %s (msgs=%v)", got, msgs)
		}
		// r_first 配最近的 c2，r_second 越过已消费 c2 配更早的 c1。
		if msgs[0]["tool_calls"].([]map[string]any)[0]["id"] != "c1" ||
			msgs[1]["tool_call_id"] != "c1" || msgs[1]["content"] != "r_second" ||
			msgs[2]["tool_calls"].([]map[string]any)[0]["id"] != "c2" ||
			msgs[3]["tool_call_id"] != "c2" || msgs[3]["content"] != "r_first" {
			t.Fatalf("同名跨 assistant 配对错配: %v", msgs)
		}
	})

	t.Run("已消费同名结果不得重复占用同一 tool_call", func(t *testing.T) {
		raw := gemMustMarshal(t, map[string]any{
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "c1", "name": "fa", "args": map[string]any{}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "c2", "name": "ga", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{
					map[string]any{"functionResponse": map[string]any{"name": "ga", "response": map[string]any{"output": "rga"}}},
					map[string]any{"functionResponse": map[string]any{"name": "fa", "response": map[string]any{"output": "rfa"}}},
					map[string]any{"functionResponse": map[string]any{"name": "fa", "response": map[string]any{"output": "rfa_orphan"}}},
				}},
			},
		})
		out, err := geminiRequestToOpenAI("m", raw)
		if err != nil {
			t.Fatal(err)
		}
		msgs := out["messages"].([]map[string]any)
		assertValidOpenAIToolSequence(t, msgs)
		if got := strings.Join(rolesOf(msgs), ","); got != "assistant,tool,assistant,tool,user" {
			t.Fatalf("roles = %s, 期望 assistant,tool,assistant,tool,user (msgs=%v)", got, msgs)
		}
		if msgs[1]["tool_call_id"] != "c1" || msgs[1]["content"] != "rfa" ||
			msgs[3]["tool_call_id"] != "c2" || msgs[3]["content"] != "rga" {
			t.Fatalf("无 id 同名查找未跨 assistant 命中未消费项: %v", msgs)
		}
		if msgs[4]["role"] != "user" || msgs[4]["content"] != "[tool response from fa]: rfa_orphan" {
			t.Fatalf("同名 tool_call 已消费后多余结果应转 user 文本: %v", msgs[4])
		}
	})
}

// TestGeminiRequestToOpenAI_OrphanToolResponses 验证真孤儿 functionResponse 一律转成 user 文本，
// 最终消息中不存在孤儿 role:tool，每个 role:tool 都属于紧邻的前置 assistant。
func TestGeminiRequestToOpenAI_OrphanToolResponses(t *testing.T) {
	t.Parallel()

	raw := gemMustMarshal(t, map[string]any{
		"contents": []any{
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "c1", "name": "fa", "args": map[string]any{}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "ghost-id", "name": "ghost", "response": map[string]any{"output": "og"}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "missing_fn", "response": map[string]any{"output": "om"}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "c1", "name": "fa", "response": map[string]any{"output": "ok"}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "after"}}},
		},
	})
	out, err := geminiRequestToOpenAI("m", raw)
	if err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]map[string]any)
	assertValidOpenAIToolSequence(t, msgs)
	if got := strings.Join(rolesOf(msgs), ","); got != "assistant,tool,user,user,user" {
		t.Fatalf("roles = %s, 期望 assistant,tool,user,user,user (msgs=%v)", got, msgs)
	}
	if msgs[1]["tool_call_id"] != "c1" || msgs[1]["content"] != "ok" {
		t.Fatalf("合法 tool 结果未紧跟所属 assistant: %v", msgs[1])
	}
	if msgs[2]["content"] != "[tool response from ghost]: og" || msgs[3]["content"] != "[tool response from missing_fn]: om" || msgs[4]["content"] != "after" {
		t.Fatalf("孤儿 tool 结果文本未完整保留为 user 消息: %v", msgs)
	}
	for i, m := range msgs {
		if m["role"] != "tool" {
			continue
		}
		id, _ := m["tool_call_id"].(string)
		if id != "c1" {
			t.Fatalf("存在孤儿 tool 消息: idx=%d msg=%v", i, m)
		}
	}
}

// TestGeminiRequestToOpenAI_ExplicitIDPlacementAcrossAssistants 验证带 fr.id 的结果只归入包含该 id 的 assistant 块末尾。
func TestGeminiRequestToOpenAI_ExplicitIDPlacementAcrossAssistants(t *testing.T) {
	t.Parallel()

	raw := gemMustMarshal(t, map[string]any{
		"contents": []any{
			map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionCall": map[string]any{"id": "a1", "name": "fa", "args": map[string]any{}}},
				map[string]any{"functionCall": map[string]any{"id": "a2", "name": "fa2", "args": map[string]any{}}},
			}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "b1", "name": "fb", "args": map[string]any{}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "b1", "name": "fb", "response": map[string]any{"output": "rb1"}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "a2", "name": "fa2", "response": map[string]any{"output": "ra2"}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "interlude"}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "a1", "name": "fa", "response": map[string]any{"output": "ra1"}}}}},
		},
	})
	out, err := geminiRequestToOpenAI("m", raw)
	if err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]map[string]any)
	assertValidOpenAIToolSequence(t, msgs)
	if got := strings.Join(rolesOf(msgs), ","); got != "assistant,tool,tool,assistant,tool,user" {
		t.Fatalf("roles = %s, 期望 assistant,tool,tool,assistant,tool,user (msgs=%v)", got, msgs)
	}
	// a1 虽在交织文本后才到达，也必须放进 A1 的 tool 块末尾，不能落到 A2 或末尾。
	wantTool := []struct {
		idx  int
		id   string
		text string
	}{
		{1, "a2", "ra2"},
		{2, "a1", "ra1"},
		{4, "b1", "rb1"},
	}
	for _, w := range wantTool {
		if msgs[w.idx]["role"] != "tool" || msgs[w.idx]["tool_call_id"] != w.id || msgs[w.idx]["content"] != w.text {
			t.Fatalf("位置 %d 工具结果不符: got=%v want=(%s,%s)", w.idx, msgs[w.idx], w.id, w.text)
		}
	}
	if msgs[5]["content"] != "interlude" {
		t.Fatalf("交织 user 文本位置不符: %v", msgs[5])
	}
}

// TestGeminiRequestToOpenAI_PureThoughtPreserved 验证纯 thought 的 model content 不丢失。
func TestGeminiRequestToOpenAI_PureThoughtPreserved(t *testing.T) {
	t.Parallel()

	t.Run("纯 thought 后接 user 文本再接 model functionCall", func(t *testing.T) {
		raw := gemMustMarshal(t, map[string]any{
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{
					map[string]any{"thought": true, "text": "first-thought"},
					map[string]any{"thought": true, "text": "second-thought"},
				}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": "question"}}},
				map[string]any{"role": "model", "parts": []any{
					map[string]any{"thought": true, "text": "own-thought"},
					map[string]any{"functionCall": map[string]any{"id": "c1", "name": "f", "args": map[string]any{}}},
				}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "c1", "name": "f", "response": map[string]any{"output": "done"}}}}},
			},
		})
		out, err := geminiRequestToOpenAI("m", raw)
		if err != nil {
			t.Fatal(err)
		}
		msgs := out["messages"].([]map[string]any)
		assertValidOpenAIToolSequence(t, msgs)
		if got := strings.Join(rolesOf(msgs), ","); got != "user,assistant,tool" {
			t.Fatalf("roles = %s, 期望 user,assistant,tool (msgs=%v)", got, msgs)
		}
		reasoning, _ := msgs[1]["reasoning_content"].(string)
		i1 := strings.Index(reasoning, "first-thought")
		i2 := strings.Index(reasoning, "second-thought")
		i3 := strings.Index(reasoning, "own-thought")
		if i1 < 0 || i2 <= i1 || i3 <= i2 {
			t.Fatalf("reasoning_content 未按自然顺序并入暂存 thought: %q", reasoning)
		}
		if msgs[2]["tool_call_id"] != "c1" || msgs[2]["content"] != "done" {
			t.Fatalf("tool 结果不符: %v", msgs[2])
		}
	})

	t.Run("末尾孤立纯 thought", func(t *testing.T) {
		raw := gemMustMarshal(t, map[string]any{
			"contents": []any{
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"thought": true, "text": "trailing-only-thought"}}},
			},
		})
		out, err := geminiRequestToOpenAI("m", raw)
		if err != nil {
			t.Fatal(err)
		}
		msgs := out["messages"].([]map[string]any)
		assertValidOpenAIToolSequence(t, msgs)
		if got := strings.Join(rolesOf(msgs), ","); got != "user,assistant" {
			t.Fatalf("roles = %s, 期望 user,assistant (msgs=%v)", got, msgs)
		}
		if reasoning, _ := msgs[1]["reasoning_content"].(string); !strings.Contains(reasoning, "trailing-only-thought") {
			t.Fatalf("末尾孤立 thought 未保留到 assistant reasoning_content: %v", msgs[1])
		}
	})

	t.Run("仅有末尾孤立纯 thought", func(t *testing.T) {
		raw := gemMustMarshal(t, map[string]any{
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{map[string]any{"thought": true, "text": "solo-thought"}}},
			},
		})
		out, err := geminiRequestToOpenAI("m", raw)
		if err != nil {
			t.Fatal(err)
		}
		msgs := out["messages"].([]map[string]any)
		assertValidOpenAIToolSequence(t, msgs)
		if len(msgs) != 1 || msgs[0]["role"] != "assistant" {
			t.Fatalf("孤立纯 thought 应单独输出一条 assistant 消息: %v", msgs)
		}
		if reasoning, _ := msgs[0]["reasoning_content"].(string); !strings.Contains(reasoning, "solo-thought") {
			t.Fatalf("孤立纯 thought 文本丢失: %v", msgs[0])
		}
	})
}

// TestGeminiRequestToOpenAI_RandomInterleavedToolSequenceLegality 用固定随机种子生成多 assistant、
// 显式/缺失 id、孤儿 id、错误 name 与交织 user 文本的组合，逐条断言 OpenAI tool 序列合法。
func TestGeminiRequestToOpenAI_RandomInterleavedToolSequenceLegality(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(20261229))
	names := []string{"fa", "fb", "fc"}

	for iter := 0; iter < 80; iter++ {
		contents := make([]any, 0)
		callIDs := make([]string, 0)
		// 记录前序已出现的 functionResponse 可引用的 (id, name) 组合（含无 id 或随机 id）。
		knownCalls := []struct{ id, name string }{}
		assistantCount := 1 + rng.Intn(4)
		for a := 0; a < assistantCount; a++ {
			if a > 0 && rng.Intn(3) != 0 {
				contents = append(contents, map[string]any{"role": "user", "parts": []any{map[string]any{"text": fmt.Sprintf("u-%d-%d", iter, a)}}})
			}
			callCount := 1 + rng.Intn(3)
			parts := make([]any, 0, callCount)
			for k := 0; k < callCount; k++ {
				id := fmt.Sprintf("call_%d_%d_%d", iter, a, k)
				if rng.Intn(4) == 0 {
					id = "" // 部分 functionCall 不带 id，走兜底生成
				}
				name := names[rng.Intn(len(names))]
				fc := map[string]any{"name": name, "args": map[string]any{}}
				if id != "" {
					fc["id"] = id
					callIDs = append(callIDs, id)
					knownCalls = append(knownCalls, struct{ id, name string }{id: id, name: name})
				}
				parts = append(parts, map[string]any{"functionCall": fc})
			}
			contents = append(contents, map[string]any{"role": "model", "parts": parts})

			// 紧跟 0~3 个响应，混合显式 id（含不存在或别的 assistant 的 id）、无 id、同名/错名。
			respCount := rng.Intn(4)
			respParts := make([]any, 0, respCount)
			for r := 0; r < respCount; r++ {
				fr := map[string]any{
					"name":     names[rng.Intn(len(names))],
					"response": map[string]any{"output": fmt.Sprintf("out-%d-%d-%d", iter, a, r)},
				}
				switch rng.Intn(3) {
				case 0:
					if len(callIDs) > 0 {
						fr["id"] = callIDs[rng.Intn(len(callIDs))]
					} else {
						fr["id"] = "nonexistent"
					}
				case 1:
					fr["id"] = fmt.Sprintf("orphan_%d_%d_%d", iter, a, r)
				}
				respParts = append(respParts, map[string]any{"functionResponse": fr})
			}
			if len(respParts) > 0 {
				role := "user"
				if rng.Intn(2) == 0 {
					role = "model"
				}
				contents = append(contents, map[string]any{"role": role, "parts": respParts})
			}
		}
		// 末尾再追加一批跨 assistant、乱序、孤儿混合响应。
		tailParts := make([]any, 0, 4)
		for r := 0; r < 4; r++ {
			fr := map[string]any{
				"name":     names[rng.Intn(len(names))],
				"response": map[string]any{"output": fmt.Sprintf("tail-%d-%d", iter, r)},
			}
			if rng.Intn(2) == 0 && len(knownCalls) > 0 {
				fr["id"] = knownCalls[rng.Intn(len(knownCalls))].id
			}
			tailParts = append(tailParts, map[string]any{"functionResponse": fr})
		}
		contents = append(contents, map[string]any{"role": "user", "parts": tailParts})

		raw := gemMustMarshal(t, map[string]any{"contents": contents})
		out, err := geminiRequestToOpenAI("m", raw)
		if err != nil {
			t.Fatalf("iter=%d 不应报错: %v", iter, err)
		}
		msgs, ok := out["messages"].([]map[string]any)
		if !ok {
			t.Fatalf("iter=%d messages 类型错误: %T", iter, out["messages"])
		}
		assertValidOpenAIToolSequence(t, msgs)
	}
}

func TestOpenAIToGeminiResponse_OrderAndUsage(t *testing.T) {
	t.Parallel()

	args1, _ := json.Marshal(map[string]any{"a": 1})
	in := gemMustMarshal(t, map[string]any{
		"id": "chatcmpl-1",
		"choices": []any{map[string]any{
			"index": 0,
			"message": map[string]any{
				"role": "assistant", "reasoning_content": "think", "content": "hello",
				"tool_calls": []any{
					map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "f", "arguments": string(args1)}},
					map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "g", "arguments": "bad json"}},
				},
			},
			"finish_reason": "tool_calls",
		}},
		"usage": map[string]any{
			"prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30,
			"completion_tokens_details": map[string]any{"reasoning_tokens": 8},
			"prompt_tokens_details":     map[string]any{"cached_tokens": 4},
		},
	})
	b, err := openAIToGeminiResponse(in)
	if err != nil {
		t.Fatal(err)
	}
	var g map[string]any
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	cand := g["candidates"].([]any)[0].(map[string]any)
	if cand["finishReason"] != "STOP" {
		t.Fatalf("finishReason = %v", cand["finishReason"])
	}
	if cand["content"].(map[string]any)["role"] != "model" || g["responseId"] != "chatcmpl-1" {
		t.Fatalf("role/responseId 错: %v", g)
	}
	parts := cand["content"].(map[string]any)["parts"].([]any)
	if len(parts) != 4 || parts[0].(map[string]any)["thought"] != true || parts[0].(map[string]any)["text"] != "think" || parts[1].(map[string]any)["text"] != "hello" {
		t.Fatalf("parts 顺序错: %v", parts)
	}
	fc0 := parts[2].(map[string]any)["functionCall"].(map[string]any)
	if fc0["id"] != "c1" || fc0["name"] != "f" || toInt(fc0["args"].(map[string]any)["a"]) != 1 {
		t.Fatalf("fc0 错: %v", fc0)
	}
	fc1 := parts[3].(map[string]any)["functionCall"].(map[string]any)
	if fc1["id"] != "c2" || fc1["name"] != "g" {
		t.Fatalf("fc1 错: %v", fc1)
	}
	if _, ok := parts[3].(map[string]any)["functionCall"].(map[string]any)["args"].(map[string]any); !ok {
		t.Fatal("非法 JSON arguments 回退后 args 也必须是 object")
	}
	um := g["usageMetadata"].(map[string]any)
	if toInt(um["promptTokenCount"]) != 10 || toInt(um["totalTokenCount"]) != 30 || toInt(um["candidatesTokenCount"]) != 12 || toInt(um["thoughtsTokenCount"]) != 8 || toInt(um["cachedContentTokenCount"]) != 4 {
		t.Fatalf("usageMetadata 错: %v", um)
	}
}

func TestGeminiIngressStreamTranslator_CompleteToolArgsAndFinish(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	tr := newGeminiIngressStreamTranslator(func(payload []byte) {
		out.WriteString("data: ")
		out.Write(payload)
		out.WriteString("\n\n")
	})
	q := string(rune(34)) // 用 rune(34) 当双引号，彻底避免字符串转义噪音

	// 第 1 帧：正文增量
	chunk1 := gemMustMarshal(t, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "Hello "}}}})
	_ = tr.writeBytes([]byte("data: " + string(chunk1) + "\n"))
	if !strings.Contains(out.String(), "Hello ") {
		t.Fatalf("正文增量应立即输出: %s", out.String())
	}

	// 第 2、3 帧：工具 arguments 分片（拼起来是合法 JSON {"city":"Beijing"}）
	part1 := "{" + q + "ci"
	part2 := "ty" + q + ":" + q + "Beijing" + q + "}"
	c2 := gemMustMarshal(t, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
		"tool_calls": []any{map[string]any{"index": 0, "id": "c1", "function": map[string]any{"name": "get_weather", "arguments": part1}}},
	}}}})
	c3 := gemMustMarshal(t, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{
		"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": part2}}},
	}}}})
	_ = tr.writeBytes([]byte("data: " + string(c2) + "\n"))
	_ = tr.writeBytes([]byte("data: " + string(c3) + "\n"))
	if strings.Contains(out.String(), "functionCall") {
		t.Fatalf("参数未收全前不应输出 functionCall: %s", out.String())
	}

	// 第 4 帧：finish_reason（不带 usage）——应缓存 pendingFinish 暂不吐终止帧
	c4 := gemMustMarshal(t, map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "tool_calls"}}})
	_ = tr.writeBytes([]byte("data: " + string(c4) + "\n"))
	if strings.Contains(out.String(), "finishReason") {
		t.Fatalf("无 usage 的 finish_reason 应先进入 pendingFinish 等待尾帧: %s", out.String())
	}
	// 第 5 帧：纯 usage 帧（OpenAI include_usage 常见时序）——收到非空 usage 后应吐出带 usage 的终止帧
	c5 := gemMustMarshal(t, map[string]any{
		"choices": []any{map[string]any{"delta": map[string]any{}}},
		"usage":   map[string]any{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8},
	})
	_ = tr.writeBytes([]byte("data: " + string(c5) + "\n"))
	_ = tr.writeBytes([]byte("data: [DONE]\n"))
	tr.Finish()

	s := out.String()
	if strings.Contains(s, "[DONE]") {
		t.Fatal("桥接转换器不得输出 [DONE]")
	}
	frames := strings.Split(strings.TrimSpace(s), "\n\n")
	last := strings.TrimPrefix(frames[len(frames)-1], "data: ")
	var obj map[string]any
	if err := json.Unmarshal([]byte(last), &obj); err != nil {
		t.Fatalf("终止帧非合法 JSON: %s err=%v", last, err)
	}
	cand := obj["candidates"].([]any)[0].(map[string]any)
	if cand["finishReason"] != "STOP" {
		t.Fatalf("finishReason = %v want STOP", cand["finishReason"])
	}
	um := obj["usageMetadata"].(map[string]any)
	if toInt(um["promptTokenCount"]) != 5 {
		t.Fatalf("终止帧丢失 usageMetadata: %v", um)
	}
	fc := cand["content"].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionCall"].(map[string]any)
	if fc["name"] != "get_weather" || fc["id"] != "c1" || fc["args"].(map[string]any)["city"] != "Beijing" {
		t.Fatalf("拼装出的 functionCall 错: %v", fc)
	}
	cnt := strings.Count(s, "finishReason")
	tr.Finish()
	if strings.Count(out.String(), "finishReason") != cnt {
		t.Fatal("Finish 不幂等，重复发了终止帧")
	}
}

func TestOpenAIToGeminiResponse_EdgeCases(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ in, want string }{
		{"stop", "STOP"}, {"tool_calls", "STOP"}, {"length", "MAX_TOKENS"},
		{"content_filter", "SAFETY"}, {"other", "STOP"}, {"", "STOP"},
	} {
		in := gemMustMarshal(t, map[string]any{
			"choices": []any{map[string]any{
				"message":       map[string]any{"content": []any{map[string]any{"type": "text", "text": "ab"}, map[string]any{"text": "cd"}}},
				"finish_reason": tc.in,
			}},
		})
		b, err := openAIToGeminiResponse(in)
		if err != nil {
			t.Fatal(err)
		}
		var g map[string]any
		_ = json.Unmarshal(b, &g)
		cand := g["candidates"].([]any)[0].(map[string]any)
		if cand["finishReason"] != tc.want {
			t.Fatalf("finish_reason %q -> %v, want %s", tc.in, cand["finishReason"], tc.want)
		}
		parts := cand["content"].(map[string]any)["parts"].([]any)
		if len(parts) != 1 || parts[0].(map[string]any)["text"] != "abcd" {
			t.Fatalf("content 数组拼接错: %v", parts)
		}
		if _, ok := g["usageMetadata"]; ok {
			t.Fatalf("无 usage 时不应输出 usageMetadata: %v", g)
		}
	}

	in := gemMustMarshal(t, map[string]any{
		"choices": []any{map[string]any{
			"message": map[string]any{
				"tool_calls": []any{
					map[string]any{"function": map[string]any{"name": "a", "arguments": "[1]"}},
					map[string]any{"function": map[string]any{"name": "b", "arguments": "null"}},
					map[string]any{"function": map[string]any{"name": "c", "arguments": ""}},
				},
			},
			"finish_reason": "length",
		}},
		"usage": map[string]any{
			"prompt_tokens": 3, "completion_tokens": 5,
			"completion_tokens_details": map[string]any{"reasoning_tokens": 9},
		},
	})
	b, err := openAIToGeminiResponse(in)
	if err != nil {
		t.Fatal(err)
	}
	var g map[string]any
	_ = json.Unmarshal(b, &g)
	cand := g["candidates"].([]any)[0].(map[string]any)
	parts := cand["content"].(map[string]any)["parts"].([]any)
	if len(parts) != 3 {
		t.Fatalf("纯工具 parts 数错: %v", parts)
	}
	for _, p := range parts {
		args, ok := p.(map[string]any)["functionCall"].(map[string]any)["args"].(map[string]any)
		if !ok || len(args) != 0 {
			t.Fatalf("非 object/空 arguments 应回退为空 map: %v", p)
		}
	}
	um := g["usageMetadata"].(map[string]any)
	if toInt(um["candidatesTokenCount"]) != 5 || toInt(um["totalTokenCount"]) != 8 {
		t.Fatalf("reasoning 超 completion 或缺 total_tokens 的折算错: %v", um)
	}
	if _, ok := um["thoughtsTokenCount"]; ok {
		t.Fatalf("reasoning 回退为 0 时不应写 thoughtsTokenCount: %v", um)
	}

	emptyParts, err := openAIToGeminiResponse(gemMustMarshal(t, map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{}}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(emptyParts, &g)
	parts = g["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	if len(parts) != 1 || parts[0].(map[string]any)["text"] != "" {
		t.Fatalf("空 parts 兜底错: %v", parts)
	}

	if _, err := openAIToGeminiResponse([]byte("not json")); err == nil {
		t.Fatal("非法 JSON 应返回错误")
	}
	if _, err := openAIToGeminiResponse([]byte(`{"choices":[]}`)); err == nil {
		t.Fatal("空 choices 应返回错误")
	}
}

func TestGeminiIngressStreamTranslator_SplitThoughtOrderAndFallback(t *testing.T) {
	t.Parallel()

	var frames []string
	tr := newGeminiIngressStreamTranslator(func(payload []byte) {
		frames = append(frames, string(payload))
	})
	mk := func(delta map[string]any, fr any) string {
		c := map[string]any{"delta": delta}
		if fr != nil {
			c["finish_reason"] = fr
		}
		return "data: " + string(gemMustMarshal(t, map[string]any{"choices": []any{c}})) + "\r\n\r\n"
	}
	full := mk(map[string]any{"reasoning_content": "r1"}, nil) +
		mk(map[string]any{"content": []any{map[string]any{"type": "text", "text": "x"}, map[string]any{"text": "y"}}}, nil) +
		mk(map[string]any{"tool_calls": []any{
			map[string]any{"index": 1, "id": "c2", "function": map[string]any{"name": "second", "arguments": "{\"b\":"}},
		}}, nil) +
		mk(map[string]any{"tool_calls": []any{
			map[string]any{"index": 0, "id": "c1", "function": map[string]any{"name": "first", "arguments": "{\"a\":1}"}},
		}}, nil) +
		mk(map[string]any{"tool_calls": []any{
			map[string]any{"index": 1, "id": "c2", "function": map[string]any{"name": "second", "arguments": "2}"}},
		}}, nil) +
		mk(map[string]any{}, "length")
	cut := len(full) / 2
	if err := tr.writeBytes([]byte(full[:cut])); err != nil {
		t.Fatal(err)
	}
	if err := tr.writeBytes([]byte(full[cut:])); err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 {
		t.Fatalf("thought/text 应各实时发一帧，工具与 pendingFinish 不应提前发帧: %v", frames)
	}
	var first map[string]any
	_ = json.Unmarshal([]byte(frames[0]), &first)
	p0 := first["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)[0].(map[string]any)
	if p0["thought"] != true || p0["text"] != "r1" {
		t.Fatalf("thought 增量帧错: %v", p0)
	}
	if strings.Contains(frames[1], "thought") {
		t.Fatalf("第二帧应为普通 text 增量: %s", frames[1])
	}

	usageOnly := "data: " + string(gemMustMarshal(t, map[string]any{
		"choices": []any{},
		"usage":   map[string]any{"prompt_tokens": 6, "completion_tokens": 4, "total_tokens": 10, "completion_tokens_details": map[string]any{"reasoning_tokens": 1}},
	})) + "\n\n"
	_ = tr.writeBytes([]byte(usageOnly))
	_ = tr.writeBytes([]byte("data: [DONE]\n\n"))
	tr.Finish()
	if len(frames) != 3 {
		t.Fatalf("usage 尾帧到达后应恰好发一次终止帧: %d", len(frames))
	}
	var last map[string]any
	_ = json.Unmarshal([]byte(frames[2]), &last)
	cand := last["candidates"].([]any)[0].(map[string]any)
	if cand["finishReason"] != "MAX_TOKENS" {
		t.Fatalf("终止帧 finishReason 错: %v", cand["finishReason"])
	}
	tparts := cand["content"].(map[string]any)["parts"].([]any)
	if len(tparts) != 2 {
		t.Fatalf("终止帧工具 parts 数错: %v", tparts)
	}
	f0 := tparts[0].(map[string]any)["functionCall"].(map[string]any)
	f1 := tparts[1].(map[string]any)["functionCall"].(map[string]any)
	if f0["name"] != "second" || f0["id"] != "c2" || toInt(f0["args"].(map[string]any)["b"]) != 2 || f1["name"] != "first" || toInt(f1["args"].(map[string]any)["a"]) != 1 {
		t.Fatalf("工具出现顺序/id/name/args 拼装错: %v", tparts)
	}
	um := last["usageMetadata"].(map[string]any)
	if toInt(um["candidatesTokenCount"]) != 3 || toInt(um["thoughtsTokenCount"]) != 1 || toInt(um["promptTokenCount"]) != 6 {
		t.Fatalf("流式终止帧 usageMetadata 错: %v", um)
	}
	_ = tr.writeBytes([]byte(mk(map[string]any{"content": "after"}, "stop")))
	tr.Finish()
	if len(frames) != 3 {
		t.Fatalf("Finish 后应忽略后续输入且保持幂等: %d", len(frames))
	}

	// 无 finish_reason 且最后一行无换行：[DONE] 残余缓冲由 Finish 冲刷并只发一次 STOP。
	frames = nil
	tr2 := newGeminiIngressStreamTranslator(func(payload []byte) {
		frames = append(frames, string(payload))
	})
	_ = tr2.writeBytes([]byte(mk(map[string]any{"tool_calls": []any{
		map[string]any{"index": 0, "function": map[string]any{"name": "f", "arguments": "{bad"}},
	}}, nil)))
	_ = tr2.writeBytes([]byte("data: [DONE]"))
	tr2.Finish()
	tr2.Finish()
	if len(frames) != 1 {
		t.Fatalf("残余 [DONE] 行应收尾且只发一帧: %v", frames)
	}
	var doneObj map[string]any
	_ = json.Unmarshal([]byte(frames[0]), &doneObj)
	dc := doneObj["candidates"].([]any)[0].(map[string]any)
	if dc["finishReason"] != "STOP" {
		t.Fatalf("兜底终止帧 finishReason 错: %v", dc)
	}
	dfc := dc["content"].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionCall"].(map[string]any)
	if dfc["name"] != "f" || len(dfc["args"].(map[string]any)) != 0 {
		t.Fatalf("流式非法 args 兜底错: %v", dfc)
	}
	if _, ok := doneObj["usageMetadata"]; ok {
		t.Fatalf("无 usage 的终止帧不应带 usageMetadata: %v", doneObj)
	}
}

// TestGeminiBridgeThinkingLevelCaseInsensitive 验证 thinkingLevel 大小写与首尾空白归一化为小写 reasoning_effort。
func TestGeminiBridgeThinkingLevelCaseInsensitive(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input any
		want  string
	}{
		{name: "upper_high", input: "HIGH", want: "high"},
		{name: "mixed_high", input: "High", want: "high"},
		{name: "space_low", input: " low ", want: "low"},
		{name: "non_string_ignored", input: 123, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := gemMustMarshal(t, map[string]any{
				"generationConfig": map[string]any{
					"thinkingConfig": map[string]any{"thinkingLevel": tc.input},
				},
				"contents": []any{
					map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}},
				},
			})
			out, err := geminiRequestToOpenAI("m", raw)
			if err != nil {
				t.Fatalf("geminiRequestToOpenAI err = %v", err)
			}
			got, _ := out["reasoning_effort"].(string)
			if got != tc.want {
				t.Fatalf("thinkingLevel=%v -> reasoning_effort = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
