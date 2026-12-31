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
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// 本文件是「模型声明的输出/上下文上限必须参与转发」的白盒用例。
// 回归的真实故障：管理端把 max_output_tokens 配成 1024000 后，Codex 按能力表自报同样大小的
// max_output_tokens，上游直接 400；网关只在密钥级上限处收敛，模型级声明被当成展示字段。

func TestCapOutputBudgetByModelResponses(t *testing.T) {
	t.Parallel()

	body := map[string]any{"input": "hi", "max_output_tokens": float64(1024000)}
	capOutputBudgetByModel(body, &model.Resolved{ContextWindow: 1000000, MaxOutputTokens: 128000})
	if got := body["max_output_tokens"]; got != float64(128000) {
		t.Fatalf("max_output_tokens = %v, want 128000", got)
	}
}

func TestCapResponsesOutputBudgetByModelNeverInjects(t *testing.T) {
	t.Parallel()

	// 客户端没给 max_output_tokens 时绝不注入：模型声明来自管理端配置，常被配得远超上游
	// 真实能力，主动注入会把本来合法的请求变成新的 400。
	body := map[string]any{"input": "hi", "model": "deepseek-flash"}
	capResponsesOutputBudgetByModel(body, &model.Resolved{ContextWindow: 1000000, MaxOutputTokens: 65535})
	if _, ok := body["max_output_tokens"]; ok {
		t.Fatalf("Responses request without a client budget must not gain max_output_tokens: %v", body)
	}
	if _, ok := body["max_tokens"]; ok {
		t.Fatalf("Responses request must never gain chat max_tokens: %v", body)
	}
}

func TestCapResponsesOutputBudgetByModelOnlyTightens(t *testing.T) {
	t.Parallel()

	resolved := &model.Resolved{ContextWindow: 1000000, MaxOutputTokens: 65535}

	body := map[string]any{"input": "hi", "max_output_tokens": float64(1024000)}
	capResponsesOutputBudgetByModel(body, resolved)
	if got := body["max_output_tokens"]; got != float64(65535) {
		t.Fatalf("over-limit client cap = %v, want tightened to 65535", got)
	}

	body = map[string]any{"input": "hi", "max_output_tokens": float64(512)}
	capResponsesOutputBudgetByModel(body, resolved)
	if got := body["max_output_tokens"]; got != float64(512) {
		t.Fatalf("stricter client cap = %v, want 512 kept", got)
	}
}

func TestEnforceResponsesMaxTokens(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body map[string]any
		want any
	}{
		{"absent gets the cap", map[string]any{"input": "hi"}, float64(100)},
		{"stricter client cap is kept", map[string]any{"max_output_tokens": float64(50)}, float64(50)},
		{"larger client cap is tightened", map[string]any{"max_output_tokens": float64(9000)}, float64(100)},
		{"non-positive is treated as absent", map[string]any{"max_output_tokens": float64(-1)}, float64(100)},
		{"non-numeric is treated as absent", map[string]any{"max_output_tokens": "9000"}, float64(100)},
		{"null is treated as absent", map[string]any{"max_output_tokens": nil}, float64(100)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			enforceResponsesMaxTokens(tc.body, 100)
			if got := tc.body["max_output_tokens"]; got != tc.want {
				t.Fatalf("max_output_tokens = %v, want %v", got, tc.want)
			}
			if _, ok := tc.body["max_tokens"]; ok {
				t.Fatalf("Responses body must never gain chat max_tokens: %v", tc.body)
			}
		})
	}
}

// TestCapOutputBudgetByModelDoesNotShrinkByEstimatedInput 回归线上故障：长会话真实输入约 28 万
// token（窗口 51.2 万，余量充足），按字节估算却超过窗口，旧逻辑把客户端的 10000 压到 1024/2818，
// 导致模型只输出 1024 个 token 就以 max_output_tokens 截断。输入长度不得参与输出上限收敛。
func TestCapOutputBudgetByModelDoesNotShrinkByEstimatedInput(t *testing.T) {
	t.Parallel()

	resolved := &model.Resolved{ContextWindow: 511966, MaxOutputTokens: 65536}

	body := map[string]any{"input": strings.Repeat("中", 350000), "max_output_tokens": float64(10000)}
	capOutputBudgetByModel(body, resolved)
	if got := body["max_output_tokens"]; got != float64(10000) {
		t.Fatalf("max_output_tokens = %v, want client budget 10000 preserved", got)
	}

	rbody := map[string]any{"input": strings.Repeat("中", 350000), "max_output_tokens": float64(10000)}
	capResponsesOutputBudgetByModel(rbody, resolved)
	if got := rbody["max_output_tokens"]; got != float64(10000) {
		t.Fatalf("responses max_output_tokens = %v, want client budget 10000 preserved", got)
	}
}

func TestCapOutputBudgetByModelCapsChatShape(t *testing.T) {
	t.Parallel()

	body := map[string]any{"messages": []any{map[string]any{"content": "hi"}}, "max_tokens": float64(1024000)}
	capOutputBudgetByModel(body, &model.Resolved{ContextWindow: 1000000, MaxOutputTokens: 64000})
	if got := body["max_tokens"]; got != float64(64000) {
		t.Fatalf("max_tokens = %v, want 64000", got)
	}
}

func TestCapOutputBudgetByModelNeverRaises(t *testing.T) {
	t.Parallel()

	body := map[string]any{"input": "hi", "max_output_tokens": float64(512)}
	capOutputBudgetByModel(body, &model.Resolved{ContextWindow: 1000000, MaxOutputTokens: 128000})
	if got := body["max_output_tokens"]; got != float64(512) {
		t.Fatalf("max_output_tokens = %v, want 512 kept", got)
	}
}

// TestCapOutputBudgetByModelDoesNotFloorToMinOutput 输入即使接近或超过声明窗口，也不把输出预算
// 压到 1024 地板值；窗口是否超限交由上游按真实 tokenizer 判定并返回明确错误。
func TestCapOutputBudgetByModelDoesNotFloorToMinOutput(t *testing.T) {
	t.Parallel()

	body := map[string]any{"input": strings.Repeat("a", 500000), "max_output_tokens": float64(65536)}
	capOutputBudgetByModel(body, &model.Resolved{ContextWindow: 200000, MaxOutputTokens: 65536})
	if got := body["max_output_tokens"]; got != float64(65536) {
		t.Fatalf("max_output_tokens = %v, want 65536", got)
	}

	rbody := map[string]any{"input": strings.Repeat("a", 500000), "max_output_tokens": float64(20000)}
	capResponsesOutputBudgetByModel(rbody, &model.Resolved{ContextWindow: 200000, MaxOutputTokens: 65536})
	if got := rbody["max_output_tokens"]; got != float64(20000) {
		t.Fatalf("responses max_output_tokens = %v, want 20000", got)
	}
}

func TestCapOutputBudgetByModelWithoutDeclarations(t *testing.T) {
	t.Parallel()

	body := map[string]any{"input": "hi", "max_output_tokens": float64(1024000)}
	capOutputBudgetByModel(body, &model.Resolved{})
	if got := body["max_output_tokens"]; got != float64(1024000) {
		t.Fatalf("max_output_tokens = %v, want untouched", got)
	}
}

// TestCapOutputBudgetByModel_ResponsesWithoutBudget：缺 max_output_tokens 的
// Responses 形态请求必须先补 Responses 字段再压制，不能被当作 chat 注入 max_tokens。
func TestCapOutputBudgetByModel_ResponsesWithoutBudget(t *testing.T) {
	t.Parallel()

	body := map[string]any{"input": "hi"}
	capOutputBudgetByModel(body, &model.Resolved{ContextWindow: 1000000, MaxOutputTokens: 128000})
	if got := body["max_output_tokens"]; got != float64(128000) {
		t.Fatalf("max_output_tokens = %v, want 128000", got)
	}
	if _, ok := body["max_tokens"]; ok {
		t.Fatalf("Responses body must never gain chat max_tokens: %v", body)
	}
	if !isResponsesShaped(body) {
		t.Fatalf("body must stay Responses-shaped: %v", body)
	}
	// 更严的密钥级上限仍只收紧、不放大。
	enforceMaxTokens(body, 4096)
	if got := body["max_output_tokens"]; got != float64(4096) {
		t.Fatalf("max_output_tokens after key cap = %v, want 4096", got)
	}
}
