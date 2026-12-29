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

package cli_test

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestOpenAPIDocumentParses 用标准 YAML 解析器解析 docs/openapi.yaml，防止未加引号的冒号等
// 语法错误让编辑器/代码生成器无法解析（TestOpenAPICoverage 只按行或缩进解析，发现不了）。
func TestOpenAPIDocumentParses(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读 docs/openapi.yaml 失败: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("docs/openapi.yaml 不是合法 YAML: %v", err)
	}
	if _, ok := doc["openapi"]; !ok {
		t.Fatal("docs/openapi.yaml 缺少 openapi 根字段")
	}
	if _, ok := doc["paths"]; !ok {
		t.Fatal("docs/openapi.yaml 缺少 paths 根字段")
	}
}

// TestOpenAPINoRequiredAuthorizationHeaderParameter 断言不把 Authorization 头写成 required 参数：
// 它与全局 bearerAuth 重复，且与同时声明 cookieAuth 的接口冲突，OpenAPI 工具会强制
// Cookie 鉴权的调用方也传 Authorization 头。鉴权方式一律由 security 方案表达。
func TestOpenAPINoRequiredAuthorizationHeaderParameter(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读 docs/openapi.yaml 失败: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("docs/openapi.yaml 不是合法 YAML: %v", err)
	}
	components, ok := doc["components"].(map[string]any)
	if !ok {
		t.Fatal("docs/openapi.yaml 缺少 components")
	}
	schemes, ok := components["securitySchemes"].(map[string]any)
	if !ok {
		t.Fatal("docs/openapi.yaml 缺少 components.securitySchemes")
	}
	for _, name := range []string{"bearerAuth", "cookieAuth"} {
		if _, ok := schemes[name]; !ok {
			t.Errorf("docs/openapi.yaml 缺少全局鉴权方案 %q", name)
		}
	}

	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatal("docs/openapi.yaml 缺少 paths 根字段")
	}
	checked := 0
	for path, item := range paths {
		ops, ok := item.(map[string]any)
		if !ok {
			continue
		}
		for _, method := range []string{"get", "post", "put", "patch", "delete"} {
			op, ok := ops[method].(map[string]any)
			if !ok {
				continue
			}
			params, ok := op["parameters"].([]any)
			if !ok {
				continue
			}
			for _, raw := range params {
				p, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if p["name"] == "Authorization" && p["in"] == "header" && p["required"] == true {
					t.Errorf("docs/openapi.yaml 的 %s %s 仍声明 required 的 Authorization 头参数（应只用 security 方案）",
						method, path)
				}
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("未解析到任何控制面操作，断言范围疑似失效")
	}
}

// TestOpenAPIRealtimeUpgradePaths 用标准 YAML 解析器钉住 3 条实时入口的升级语义：
// 每条 get: 都声明 101 响应与鉴权方案，且不把 Authorization 写成 required 头参数
// （密钥还可经 api-key / x-goog-api-key / 子协议承载，见文档说明）。
func TestOpenAPIRealtimeUpgradePaths(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读 docs/openapi.yaml 失败: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("docs/openapi.yaml 不是合法 YAML: %v", err)
	}
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatal("docs/openapi.yaml 缺少 paths 根字段")
	}
	for _, path := range []string{
		"/v1/realtime",
		"/realtime",
		"/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent",
	} {
		item, ok := paths[path].(map[string]any)
		if !ok {
			t.Errorf("docs/openapi.yaml 缺少实时入口 path 块 %s", path)
			continue
		}
		op, ok := item["get"].(map[string]any)
		if !ok {
			t.Errorf("%s 缺少 get: 操作", path)
			continue
		}
		responses, ok := op["responses"].(map[string]any)
		if !ok || responses["101"] == nil {
			t.Errorf("%s get: 缺少 '101' 升级响应声明", path)
		}
		if security, ok := op["security"].([]any); !ok || len(security) == 0 {
			t.Errorf("%s get: 缺少 security 方案声明", path)
		}
		description, _ := op["description"].(string)
		if !strings.Contains(description, "Upgrade") {
			t.Errorf("%s get: 描述未说明 WebSocket Upgrade 升级语义", path)
		}
		params, _ := op["parameters"].([]any)
		for _, raw := range params {
			p, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if p["name"] == "Authorization" && p["in"] == "header" && p["required"] == true {
				t.Errorf("%s get: 仍声明 required 的 Authorization 头参数", path)
			}
		}
	}
}
