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

// 白盒单测与契约校验 helper：Responses 协议字段对齐。
// 断言校验器能识别缺失的 required 字段，同时接受完整的最小对象。

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
)

// responsesContractFixture 是协议契约快照相对路径；go test 的工作目录为当前包目录。
const responsesContractFixture = "testdata/responses_protocol_contract.json"

// responsesContractSchema 是快照中校验所需的 required 字段集合。
type responsesContractSchema struct {
	ResponseRequired       []string            `json:"response_required"`
	UsageRequired          []string            `json:"usage_required"`
	UsageDetailsRequired   []string            `json:"usage_details_required"`
	OutputTextPartRequired []string            `json:"output_text_part_required"`
	ItemsRequired          map[string][]string `json:"items_required"`
	EventsRequired         map[string][]string `json:"events_required"`
}

var (
	responsesContractOnce sync.Once
	responsesContract     responsesContractSchema
	responsesContractErr  error
)

// loadResponsesContract 读取并解析一次契约快照，避免每个用例重复读文件。
func loadResponsesContract() (responsesContractSchema, error) {
	responsesContractOnce.Do(func() {
		raw, err := os.ReadFile(responsesContractFixture)
		if err != nil {
			responsesContractErr = fmt.Errorf("read responses contract fixture %s: %w", responsesContractFixture, err)
			return
		}
		if err := json.Unmarshal(raw, &responsesContract); err != nil {
			responsesContractErr = fmt.Errorf("parse responses contract fixture %s: %w", responsesContractFixture, err)
		}
	})
	return responsesContract, responsesContractErr
}

// responsesContractMissingError 返回 obj 相对 required 缺失的字段列表。
func responsesContractMissingError(scope string, obj map[string]any, required []string) error {
	var missing []string
	for _, field := range required {
		if _, ok := obj[field]; !ok {
			missing = append(missing, field)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: missing required field(s): %s", scope, strings.Join(missing, ", "))
	}
	return nil
}

// responsesContractError 按 kind（response / usage / item / event）校验对象是否满足契约快照。
func responsesContractError(kind string, obj map[string]any) error {
	schema, err := loadResponsesContract()
	if err != nil {
		return err
	}
	if obj == nil {
		return fmt.Errorf("%s: object is nil", kind)
	}
	switch kind {
	case "response":
		return responsesContractResponseError(schema, obj)
	case "usage":
		return responsesContractUsageError(schema, obj)
	case "item":
		return responsesContractItemError(schema, obj)
	case "event":
		return responsesContractEventError(schema, obj)
	default:
		return fmt.Errorf("unknown responses contract kind %q", kind)
	}
}

// responsesContractResponseError 校验 Response 顶层必填字段，并递归校验 output 内的 item 与 usage。
func responsesContractResponseError(schema responsesContractSchema, obj map[string]any) error {
	if err := responsesContractMissingError("response", obj, schema.ResponseRequired); err != nil {
		return err
	}
	if rawOutput, ok := obj["output"]; ok {
		output, ok := rawOutput.([]any)
		if !ok {
			return fmt.Errorf("response.output: want array, got %T", rawOutput)
		}
		for i, rawItem := range output {
			item, ok := rawItem.(map[string]any)
			if !ok {
				return fmt.Errorf("response.output[%d]: want object, got %T", i, rawItem)
			}
			if err := responsesContractItemError(schema, item); err != nil {
				return fmt.Errorf("response.output[%d]: %w", i, err)
			}
		}
	}
	if rawUsage, ok := obj["usage"]; ok && rawUsage != nil {
		usage, ok := rawUsage.(map[string]any)
		if !ok {
			return fmt.Errorf("response.usage: want object or null, got %T", rawUsage)
		}
		if err := responsesContractUsageError(schema, usage); err != nil {
			return fmt.Errorf("response.usage: %w", err)
		}
	}
	return nil
}

// responsesContractUsageError 校验 ResponseUsage 必填字段与 input_tokens_details 的细分字段。
func responsesContractUsageError(schema responsesContractSchema, obj map[string]any) error {
	if err := responsesContractMissingError("usage", obj, schema.UsageRequired); err != nil {
		return err
	}
	rawDetails, ok := obj["input_tokens_details"]
	if !ok {
		return nil
	}
	details, ok := rawDetails.(map[string]any)
	if !ok {
		return fmt.Errorf("usage.input_tokens_details: want object, got %T", rawDetails)
	}
	return responsesContractMissingError("usage.input_tokens_details", details, schema.UsageDetailsRequired)
}

// responsesContractItemError 按 item.type 校验必填字段；message 的 output_text part 逐个校验。
func responsesContractItemError(schema responsesContractSchema, obj map[string]any) error {
	itemType, ok := obj["type"].(string)
	if !ok || itemType == "" {
		return fmt.Errorf("item: missing required field(s): type")
	}
	required, ok := schema.ItemsRequired[itemType]
	if !ok {
		// 快照未登记的 item 类型（如直通扩展）不做深层校验。
		return nil
	}
	if err := responsesContractMissingError("item(type="+itemType+")", obj, required); err != nil {
		return err
	}
	if itemType != "message" {
		return nil
	}
	rawContent, ok := obj["content"]
	if !ok {
		return nil
	}
	content, ok := rawContent.([]any)
	if !ok {
		return fmt.Errorf("item(type=message).content: want array, got %T", rawContent)
	}
	for i, rawPart := range content {
		part, ok := rawPart.(map[string]any)
		if !ok {
			return fmt.Errorf("item(type=message).content[%d]: want object, got %T", i, rawPart)
		}
		if partType, _ := part["type"].(string); partType == "output_text" {
			scope := fmt.Sprintf("item(type=message).content[%d](output_text)", i)
			if err := responsesContractMissingError(scope, part, schema.OutputTextPartRequired); err != nil {
				return err
			}
		}
	}
	return nil
}

// responsesContractEventError 按 event.type 校验必填字段，并递归校验内嵌 response、item 与 part。
func responsesContractEventError(schema responsesContractSchema, obj map[string]any) error {
	eventType, ok := obj["type"].(string)
	if !ok || eventType == "" {
		return fmt.Errorf("event: missing required field(s): type")
	}
	required, ok := schema.EventsRequired[eventType]
	if !ok {
		// 快照未登记的扩展事件不做深层校验。
		return nil
	}
	scope := "event(type=" + eventType + ")"
	if err := responsesContractMissingError(scope, obj, required); err != nil {
		return err
	}
	if rawResponse, ok := obj["response"]; ok {
		response, ok := rawResponse.(map[string]any)
		if !ok {
			return fmt.Errorf("%s.response: want object, got %T", scope, rawResponse)
		}
		if err := responsesContractResponseError(schema, response); err != nil {
			return fmt.Errorf("%s.response: %w", scope, err)
		}
	}
	if rawItem, ok := obj["item"]; ok {
		item, ok := rawItem.(map[string]any)
		if !ok {
			return fmt.Errorf("%s.item: want object, got %T", scope, rawItem)
		}
		if err := responsesContractItemError(schema, item); err != nil {
			return fmt.Errorf("%s.item: %w", scope, err)
		}
	}
	if rawPart, ok := obj["part"]; ok {
		part, ok := rawPart.(map[string]any)
		if !ok {
			return fmt.Errorf("%s.part: want object, got %T", scope, rawPart)
		}
		if partType, _ := part["type"].(string); partType == "output_text" {
			if err := responsesContractMissingError(scope+".part(output_text)", part, schema.OutputTextPartRequired); err != nil {
				return err
			}
		}
	}
	return nil
}

// assertResponsesContract 在契约校验失败时终止当前测试。
func assertResponsesContract(t *testing.T, kind string, obj map[string]any) {
	t.Helper()
	if err := responsesContractError(kind, obj); err != nil {
		t.Fatalf("responses contract (%s): %v", kind, err)
	}
}

// TestResponsesContractValidatorRejectsMissingRequiredFields 证明校验器能抓住各层缺失的必填字段。
func TestResponsesContractValidatorRejectsMissingRequiredFields(t *testing.T) {
	usage := map[string]any{
		"input_tokens": 3,
		"input_tokens_details": map[string]any{
			"cached_tokens":      0,
			"cache_write_tokens": 0,
		},
		"output_tokens": 2,
		"output_tokens_details": map[string]any{
			"reasoning_tokens": 0,
		},
		"total_tokens": 5,
	}
	message := map[string]any{
		"id":   "msg_1",
		"type": "message",
		"role": "assistant",
		"content": []any{
			map[string]any{
				"type":        "output_text",
				"text":        "hello",
				"annotations": []any{},
				"logprobs":    []any{},
			},
		},
	}
	response := map[string]any{
		"id":                  "resp_1",
		"object":              "response",
		"access_programs":     nil,
		"created_at":          1710000000,
		"error":               nil,
		"incomplete_details":  nil,
		"instructions":        nil,
		"model":               "gpt-test",
		"tools":               []any{},
		"parallel_tool_calls": true,
		"metadata":            map[string]any{},
		"tool_choice":         "auto",
		"temperature":         1.0,
		"top_p":               1.0,
		"status":              "completed",
		"output":              []any{message},
		"usage":               usage,
	}
	event := map[string]any{
		"type":            "response.created",
		"response":        response,
		"sequence_number": 0,
	}

	t.Run("event missing sequence_number", func(t *testing.T) {
		broken := map[string]any{
			"type":     "response.created",
			"response": response,
		}
		err := responsesContractError("event", broken)
		if err == nil {
			t.Fatal("responsesContractError(event) = nil, want error for missing sequence_number")
		}
		if !strings.Contains(err.Error(), "sequence_number") {
			t.Fatalf("error = %q, want it to mention sequence_number", err.Error())
		}
	})

	t.Run("usage missing cache_write_tokens", func(t *testing.T) {
		broken := map[string]any{
			"input_tokens": 3,
			"input_tokens_details": map[string]any{
				"cached_tokens": 0,
			},
			"output_tokens": 2,
			"output_tokens_details": map[string]any{
				"reasoning_tokens": 0,
			},
			"total_tokens": 5,
		}
		err := responsesContractError("usage", broken)
		if err == nil {
			t.Fatal("responsesContractError(usage) = nil, want error for missing cache_write_tokens")
		}
		if !strings.Contains(err.Error(), "cache_write_tokens") {
			t.Fatalf("error = %q, want it to mention cache_write_tokens", err.Error())
		}
	})

	t.Run("message item missing id", func(t *testing.T) {
		broken := map[string]any{
			"type": "message",
			"role": "assistant",
			"content": []any{
				map[string]any{
					"type":        "output_text",
					"text":        "hello",
					"annotations": []any{},
					"logprobs":    []any{},
				},
			},
		}
		err := responsesContractError("item", broken)
		if err == nil {
			t.Fatal("responsesContractError(item) = nil, want error for missing id")
		}
		if !strings.Contains(err.Error(), "id") {
			t.Fatalf("error = %q, want it to mention id", err.Error())
		}
	})

	for _, tc := range []struct {
		kind string
		obj  map[string]any
	}{
		{kind: "response", obj: response},
		{kind: "event", obj: event},
		{kind: "item", obj: message},
		{kind: "usage", obj: usage},
	} {
		t.Run("complete minimal "+tc.kind, func(t *testing.T) {
			if err := responsesContractError(tc.kind, tc.obj); err != nil {
				t.Fatalf("responsesContractError(%s) = %v, want nil", tc.kind, err)
			}
			assertResponsesContract(t, tc.kind, tc.obj)
		})
	}
}
