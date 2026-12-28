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

// OpenAPI 解析、解码期上限与不可变快照的白盒测试：直接断言导出的结构与非导出的上限哨兵。
package openapispec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

var operationIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
var pathTemplatePattern = regexp.MustCompile(`\{([^{}]+)\}`)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("读取夹具失败: %v", err)
	}
	return data
}

func parseFixture(t *testing.T, name string, isYAML bool) *OpenAPISpec {
	t.Helper()
	spec, err := ParseOpenAPISpec(readFixture(t, name), isYAML)
	if err != nil {
		t.Fatalf("解析 %s 失败: %v", name, err)
	}
	return spec
}

// distinctTags 统计操作实际使用的不同 tag 数。
func distinctTags(spec *OpenAPISpec) int {
	seen := make(map[string]bool)
	for _, op := range spec.Operations {
		for _, tag := range op.Tags {
			seen[tag] = true
		}
	}
	return len(seen)
}

func operationByID(spec *OpenAPISpec, id string) *OpenAPIOperation {
	for i := range spec.Operations {
		if spec.Operations[i].ID == id {
			return &spec.Operations[i]
		}
	}
	return nil
}

func operationByMethodPath(spec *OpenAPISpec, method, path string) *OpenAPIOperation {
	for i := range spec.Operations {
		if strings.EqualFold(spec.Operations[i].Method, method) && spec.Operations[i].Path == path {
			return &spec.Operations[i]
		}
	}
	return nil
}

func TestParseOpenAPISpecVersions(t *testing.T) {
	cases := []struct {
		name        string
		isYAML      bool
		operations  int
		tags        int
		firstID     string
		derivedBase string
	}{
		{name: "aigate-3.0.yaml", isYAML: true, operations: 4, tags: 2, firstID: "get_admin_mcp_servers", derivedBase: "http://127.0.0.1:8080"},
		{name: "hindsight-3.1.json", isYAML: false, operations: 3, tags: 2, firstID: "health_endpoint_health_get", derivedBase: "https://api.example.test/v1"},
		{name: "weknora-2.0.yaml", isYAML: true, operations: 2, tags: 2, firstID: "get_admin_memory_subjects", derivedBase: "https://api.example.test/api/v1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := parseFixture(t, tc.name, tc.isYAML)
			if len(spec.Operations) != tc.operations {
				t.Fatalf("操作数 = %d, 期望 %d", len(spec.Operations), tc.operations)
			}
			if got := distinctTags(spec); got != tc.tags {
				t.Errorf("tag 数 = %d, 期望 %d", got, tc.tags)
			}
			if spec.Operations[0].ID != tc.firstID {
				t.Errorf("首个 operation ID = %q, 期望 %q", spec.Operations[0].ID, tc.firstID)
			}
			if spec.DerivedBase != tc.derivedBase {
				t.Errorf("derived base = %q, 期望 %q", spec.DerivedBase, tc.derivedBase)
			}
			if len(spec.Skipped) != 0 {
				t.Errorf("不应有跳过操作: %+v", spec.Skipped)
			}
			for _, op := range spec.Operations {
				if !operationIDPattern.MatchString(op.ID) || len(op.ID) > maxOperationIDLen {
					t.Errorf("非法操作标识 %q", op.ID)
				}
				if op.Skipped != "" {
					t.Errorf("已入枚举的操作带跳过原因 %q", op.Skipped)
				}
			}
		})
	}

	aigate := parseFixture(t, "aigate-3.0.yaml", true)
	post := operationByID(aigate, "post_admin_mcp_servers")
	if post == nil || post.Body == nil {
		t.Fatal("内部 $ref 的 requestBody 未解析出 body")
	}
	if !reflect.DeepEqual(post.Body.Required, []string{"name", "url"}) ||
		!reflect.DeepEqual(post.Body.Properties, []string{"name", "url"}) {
		t.Errorf("body = %+v", post.Body)
	}
	list := operationByID(aigate, "get_admin_mcp_servers")
	if list == nil || len(list.Params) != 1 || list.Params[0].Name != "enabled" ||
		list.Params[0].In != "query" || list.Params[0].Type != "boolean" || list.Params[0].Required {
		t.Errorf("内部 $ref 的操作参数 = %+v", list)
	}
	graph := operationByID(parseFixture(t, "hindsight-3.1.json", false), "get_graph")
	if graph == nil || len(graph.Params) != 2 || graph.Params[0].Name != "bank_id" || !graph.Params[0].Required {
		t.Errorf("3.1 操作参数 = %+v", graph)
	}
	login := operationByID(parseFixture(t, "weknora-2.0.yaml", true), "post_auth_login")
	if login == nil || login.Body == nil || !reflect.DeepEqual(login.Body.Required, []string{"username"}) ||
		!reflect.DeepEqual(login.Body.Properties, []string{"password", "username"}) {
		t.Errorf("2.0 in: body 参数 = %+v", login)
	}
}

func TestFallbackOperationID(t *testing.T) {
	data := []byte(`
openapi: 3.0.3
paths:
  /admin/mcp/servers:
    get:
      tags: [admin]
  /admin/mcp/{id}/tools:
    get:
      tags: [admin]
  /admin/mcp/servers.json:
    get:
      tags: [admin]
  /admin/mcp/servers/json:
    get:
      tags: [admin]
`)
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	want := map[string]string{
		"/admin/mcp/servers":      "get_admin_mcp_servers",
		"/admin/mcp/{id}/tools":   "get_admin_mcp_id_tools",
		"/admin/mcp/servers.json": "get_admin_mcp_servers_json",
		"/admin/mcp/servers/json": "get_admin_mcp_servers_json_2",
	}
	if len(spec.Operations) != len(want) {
		t.Fatalf("操作数 = %d, 期望 %d", len(spec.Operations), len(want))
	}
	for _, op := range spec.Operations {
		if want[op.Path] != op.ID {
			t.Errorf("path %q 的 ID = %q, 期望 %q", op.Path, op.ID, want[op.Path])
		}
		if !operationIDPattern.MatchString(op.ID) || len(op.ID) > maxOperationIDLen {
			t.Errorf("非法操作标识 %q", op.ID)
		}
	}
}

func TestInternalRefWithCycle(t *testing.T) {
	data := []byte(`
openapi: 3.0.3
components:
  schemas:
    Node:
      type: object
      required: [name]
      properties:
        name:
          type: string
        child:
          $ref: '#/components/schemas/Node'
paths:
  /nodes:
    post:
      tags: [nodes]
      requestBody:
        required: true
        content:
          application/json:
            schema:
              $ref: '#/components/schemas/Node'
`)
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("递归 schema 解析失败: %v", err)
	}
	if len(spec.Operations) != 1 {
		t.Fatalf("操作数 = %d, 期望 1", len(spec.Operations))
	}
	body := spec.Operations[0].Body
	if body == nil || !reflect.DeepEqual(body.Properties, []string{"child", "name"}) ||
		!reflect.DeepEqual(body.Required, []string{"name"}) {
		t.Errorf("递归 schema 的 body = %+v", body)
	}
}

func TestExternalRefOperationsAreSkipped(t *testing.T) {
	spec := parseFixture(t, "external-ref.yaml", true)
	if len(spec.Operations) != 1 || spec.Operations[0].ID != "get_healthz" {
		t.Fatalf("应只保留 /healthz: %+v", spec.Operations)
	}
	if len(spec.Skipped) != 4 {
		t.Fatalf("跳过数 = %d, 期望 4: %+v", len(spec.Skipped), spec.Skipped)
	}
	reasons := make(map[string]string)
	for _, s := range spec.Skipped {
		if !operationIDPattern.MatchString(s.ID) {
			t.Errorf("跳过的操作标识非法 %q", s.ID)
		}
		reasons[s.ID] = s.Reason
	}
	cases := map[string]string{
		"ref_external_pets": skipReasonExternalRef,
		"get_pets_id":       skipReasonExternalRef,
		"post_uploads":      skipReasonMultipart,
		"post_echo":         skipReasonNonJSONBody,
	}
	for id, reason := range cases {
		if reasons[id] != reason {
			t.Errorf("跳过 %q 的原因 = %q, 期望 %q", id, reasons[id], reason)
		}
	}
}

// TestInternalPathRefProblemsAreSkipped 验证内部路径引用命中环/非 mapping 时进跳过清单而非静默丢弃。
func TestInternalPathRefProblemsAreSkipped(t *testing.T) {
	data := []byte(`
openapi: 3.0.3
info:
  title: t
components:
  pathItems:
    Cycle:
      $ref: '#/components/pathItems/Cycle'
paths:
  /alias:
    $ref: '#/paths/~1ok'
  /cycle:
    $ref: '#/components/pathItems/Cycle'
  /scalar:
    $ref: '#/info/title'
  /ok:
    get:
      tags: [t]
`)
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	ids := make([]string, 0, len(spec.Operations))
	for _, op := range spec.Operations {
		ids = append(ids, op.ID)
	}
	if !reflect.DeepEqual(ids, []string{"get_alias", "get_ok"}) {
		t.Errorf("有效操作 = %v, 期望 [get_alias get_ok]", ids)
	}
	want := []SkippedOperation{
		{ID: "ref_cycle", Reason: skipReasonUnresolvedRef},
		{ID: "ref_scalar", Reason: skipReasonUnresolvedRef},
	}
	if !reflect.DeepEqual(spec.Skipped, want) {
		t.Errorf("跳过清单 = %+v, 期望 %+v", spec.Skipped, want)
	}
}

// manyOpsSpec 生成 n 个只带 get 的操作，用于 2000 操作上限及边界测试。
func manyOpsSpec(n int) []byte {
	var b strings.Builder
	b.WriteString(`{"openapi":"3.0.3","paths":{`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%q:{\"get\":{\"tags\":[\"t\"],\"operationId\":\"op_%d\"}}", fmt.Sprintf("/p/%d", i), i)
	}
	b.WriteString("}}")
	return []byte(b.String())
}

// refChainSpec 生成 n 跳内部 $ref 链的规格，用于 $ref 跳数上限测试。
func refChainSpec(n int) []byte {
	var b strings.Builder
	b.WriteString(`{"openapi":"3.0.3","components":{"schemas":{`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%q:{\"$ref\":\"#/components/schemas/S%d\"}", fmt.Sprintf("S%d", i), i+1)
	}
	fmt.Fprintf(&b, `,"S%d":{"type":"object","properties":{"a":{"type":"string"}}}}`, n)
	b.WriteString(`},"paths":{"/x":{"post":{"requestBody":{"content":{"application/json":`)
	b.WriteString(`{"schema":{"$ref":"#/components/schemas/S0"}}}}}}}}`)
	return []byte(b.String())
}

// siblingRefsSpec 生成同一操作内 n 个同级内部 $ref 参数与 m 个同级内部 $ref body 属性。
func siblingRefsSpec(paramCount, propCount int) []byte {
	var b strings.Builder
	b.WriteString(`{"openapi":"3.0.3","components":{"parameters":{`)
	for i := 0; i < paramCount; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"P%d":{"name":"p%d","in":"query","schema":{"type":"string"}}`, i, i)
	}
	b.WriteString(`},"schemas":{`)
	for i := 0; i < propCount; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"F%d":{"type":"string"}`, i)
	}
	b.WriteString(`}},"paths":{"/x":{"post":{"parameters":[`)
	for i := 0; i < paramCount; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"$ref":"#/components/parameters/P%d"}`, i)
	}
	b.WriteString(`],"requestBody":{"content":{"application/json":{"schema":{"type":"object","properties":{`)
	for i := 0; i < propCount; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"f%d":{"$ref":"#/components/schemas/F%d"}`, i, i)
	}
	b.WriteString(`}}}}}}}}}`)
	return []byte(b.String())
}

// TestRefHopLimitIsPerChain 证明跳数上限按引用链深度计，同一操作内的兄弟引用不累加。
func TestRefHopLimitIsPerChain(t *testing.T) {
	cases := []struct {
		name              string
		params, bodyProps int
	}{
		{name: "65 个 $ref 参数", params: maxRefHops + 1},
		{name: "65 个 $ref body 属性", bodyProps: maxRefHops + 1},
		{name: "参数与 body 属性合计 130 个 $ref", params: maxRefHops + 1, bodyProps: maxRefHops + 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := ParseOpenAPISpec(siblingRefsSpec(tc.params, tc.bodyProps), false)
			if err != nil {
				t.Fatalf("兄弟内部引用被误拒: %v", err)
			}
			if len(spec.Operations) != 1 || len(spec.Skipped) != 0 {
				t.Fatalf("操作 = %+v, 跳过 = %+v", spec.Operations, spec.Skipped)
			}
			op := spec.Operations[0]
			if len(op.Params) != tc.params {
				t.Errorf("参数数 = %d, 期望 %d", len(op.Params), tc.params)
			}
			if tc.bodyProps == 0 {
				if op.Body != nil && len(op.Body.Properties) != 0 {
					t.Errorf("不应有 body 属性: %+v", op.Body)
				}
				return
			}
			if op.Body == nil || len(op.Body.Properties) != tc.bodyProps {
				t.Errorf("body 属性 = %+v, 期望 %d 个", op.Body, tc.bodyProps)
			}
		})
	}
	// 链式语义的边界：根 schema 的 $ref 也占一跳，故 n 条组件链共 n+1 跳。
	if _, err := ParseOpenAPISpec(refChainSpec(maxRefHops-1), false); err != nil {
		t.Fatalf("恰好 %d 跳的链应合法: %v", maxRefHops, err)
	}
	if _, err := ParseOpenAPISpec(refChainSpec(maxRefHops), false); !errors.Is(err, errSpecLimit) {
		t.Fatalf("%d 跳的链应命中上限哨兵, err = %v", maxRefHops+1, err)
	}
}

func TestDecodeLimitsRejectExpansion(t *testing.T) {
	var aliasBomb strings.Builder
	aliasBomb.WriteString("openapi: 3.0.3\npaths:\n  /anchor: &op\n    get:\n      tags: [t]\n      parameters:\n")
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&aliasBomb, "        - name: p%d\n          in: query\n          type: string\n", i)
	}
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&aliasBomb, "  /p%d: *op\n", i)
	}
	deep := `{"openapi":"3.0.3","paths":{},"x-deep":` + strings.Repeat("[", 100) + "0" + strings.Repeat("]", 100) + `}`
	cases := []struct {
		name   string
		data   []byte
		isYAML bool
	}{
		{name: "别名膨胀", data: []byte(aliasBomb.String()), isYAML: true},
		{name: "嵌套深度", data: []byte(deep)},
		{name: "10 MiB 输入", data: bytes.Repeat([]byte("a"), maxSpecBytes+1)},
		{name: "2000 操作", data: manyOpsSpec(maxSpecOperations + 1)},
		{name: "$ref 跳数", data: refChainSpec(maxRefHops + 2)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := ParseOpenAPISpec(tc.data, tc.isYAML)
			if !errors.Is(err, errSpecLimit) {
				t.Fatalf("期望整份 spec 判无效并命中上限哨兵, err = %v, spec = %+v", err, spec)
			}
			if spec != nil {
				t.Error("超限时不得返回部分快照")
			}
		})
	}
	// 边界：恰好 2000 个操作必须全部保留，不得静默截断。
	spec, err := ParseOpenAPISpec(manyOpsSpec(maxSpecOperations), false)
	if err != nil {
		t.Fatalf("2000 操作边界解析失败: %v", err)
	}
	if len(spec.Operations) != maxSpecOperations {
		t.Errorf("边界操作数 = %d, 期望 %d", len(spec.Operations), maxSpecOperations)
	}
}

func TestSpecHashIsContentHash(t *testing.T) {
	data := readFixture(t, "aigate-3.0.yaml")
	first, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("首次解析失败: %v", err)
	}
	second, err := ParseOpenAPISpec(bytes.Clone(data), true)
	if err != nil {
		t.Fatalf("同内容解析失败: %v", err)
	}
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:8])
	if first.Hash != want || first.Hash != second.Hash {
		t.Fatalf("hash = %q / %q, 期望实际内容的 sha256 前 16 hex %q", first.Hash, second.Hash, want)
	}
	// 只改标题里的一个字节，保持 YAML 合法以验证 hash 取实际内容。
	mutated := bytes.Replace(bytes.Clone(data), []byte("title: Tencent"), []byte("title: tencent"), 1)
	changed, err := ParseOpenAPISpec(mutated, true)
	if err != nil {
		t.Fatalf("改一个字节后解析失败: %v", err)
	}
	if changed.Hash == first.Hash {
		t.Error("改一个字节后 hash 未变化")
	}
}

// TestParseAddsTemplatePathParams 验证未声明的 {param} 补为路径参数、已声明的不重复且保留声明类型。
func TestParseAddsTemplatePathParams(t *testing.T) {
	data := []byte(`
openapi: 3.0.3
paths:
  /items/{id}/parts/{part_id}/{label}:
    get:
      tags: [items]
      parameters:
        - name: id
          in: path
          required: true
          schema:
            type: integer
        - name: label
          in: path
          required: true
          schema:
            type: string
        - name: id
          in: query
          required: false
          schema:
            type: string
`)
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(spec.Operations) != 1 {
		t.Fatalf("操作数 = %d, 期望 1", len(spec.Operations))
	}
	want := []OpenAPIParam{
		{In: "path", Name: "id", Type: "integer", Required: true},
		{In: "path", Name: "label", Type: "string", Required: true},
		{In: "path", Name: "part_id", Type: "integer", Required: true},
		{In: "query", Name: "id", Type: "string", Required: false},
	}
	if got := spec.Operations[0].Params; !reflect.DeepEqual(got, want) {
		t.Errorf("参数 = %+v, 期望 %+v", got, want)
	}
}

// TestParseBodyPropertyTypes 验证顶层 body 属性类型收集：直接 type、$ref、组合关键字与缺省回落。
func TestParseBodyPropertyTypes(t *testing.T) {
	data := []byte(`
openapi: 3.0.3
components:
  schemas:
    Nested:
      type: object
      properties:
        x:
          type: string
paths:
  /items:
    post:
      tags: [items]
      requestBody:
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name:
                  type: string
                count:
                  type: integer
                tags:
                  type: array
                  items:
                    type: string
                nested:
                  $ref: '#/components/schemas/Nested'
                note:
                  anyOf:
                    - type: string
                    - type: 'null'
                anything: {}
`)
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(spec.Operations) != 1 || spec.Operations[0].Body == nil {
		t.Fatalf("未解析出 body: %+v", spec.Operations)
	}
	want := map[string]string{
		"name":     "string",
		"count":    "integer",
		"tags":     "array",
		"nested":   "object",
		"note":     "string",
		"anything": "string",
	}
	if got := spec.Operations[0].Body.PropertyTypes; !reflect.DeepEqual(got, want) {
		t.Errorf("PropertyTypes = %+v, 期望 %+v", got, want)
	}
}

// TestDocsOpenAPISpecPathParamsAndBodyTypes 验证本仓库 docs/openapi.yaml 的路径参数与 body 属性类型。
func TestDocsOpenAPISpecPathParamsAndBodyTypes(t *testing.T) {
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读取 docs/openapi.yaml 失败: %v", err)
	}
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("解析 docs/openapi.yaml 失败: %v", err)
	}
	watched := map[string]bool{"id": true, "price_id": true, "target_id": true, "user_id": true}
	checked := 0
	for _, op := range spec.Operations {
		for _, match := range pathTemplatePattern.FindAllStringSubmatch(op.Path, -1) {
			name := match[1]
			if !watched[name] {
				continue
			}
			checked++
			matches := 0
			for _, param := range op.Params {
				if param.In != "path" || param.Name != name {
					continue
				}
				matches++
				if !param.Required {
					t.Errorf("%s %s 路径参数 %s 应为必填，实际 %+v", op.Method, op.Path, name, param)
				}
			}
			if matches != 1 {
				t.Errorf("%s %s 路径参数 %s 出现 %d 次，期望 1 次: %+v", op.Method, op.Path, name, matches, op.Params)
			}
		}
	}
	if checked == 0 {
		t.Fatal("docs/openapi.yaml 中未找到待检查的路径参数")
	}
	post := operationByMethodPath(spec, "POST", "/admin/provider-models")
	if post == nil || post.Body == nil {
		t.Fatal("POST /admin/provider-models 未解析出 body")
	}
	if got := post.Body.PropertyTypes["model_name"]; got != "string" {
		t.Errorf("POST /admin/provider-models body 的 model_name 类型 = %q, 期望 string", got)
	}
	if got := post.Body.PropertyTypes["compat_options"]; got != "object" {
		t.Errorf("POST /admin/provider-models body 的 compat_options 类型 = %q, 期望 object", got)
	}
	mcpPost := operationByMethodPath(spec, "POST", "/admin/mcp/servers")
	if mcpPost == nil || mcpPost.Body == nil {
		t.Fatal("POST /admin/mcp/servers 未解析出 body")
	}
	if got := mcpPost.Body.PropertyTypes["name"]; got != "string" {
		t.Errorf("POST /admin/mcp/servers body 的 name 类型 = %q, 期望 string", got)
	}
}
