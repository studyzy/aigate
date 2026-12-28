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
