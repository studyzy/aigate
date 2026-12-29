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
package mcp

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
	"sync"
	"testing"
)

var operationIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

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

// TestParseOpenAPISpecSwaggerPathItemBody 钉死 Swagger 2.0 的 path item 级 in: body 参数
// 必须与操作级参数合并进 body；操作级同名 body 优先，且 parameters() 对 in: body 仍 skip。
func TestParseOpenAPISpecSwaggerPathItemBody(t *testing.T) {
	data := []byte(`
swagger: "2.0"
info:
  title: t
  version: "1"
definitions:
  PathBody:
    type: object
    required: [path_name]
    properties:
      path_name: {type: string}
  OpBody:
    type: object
    required: [op_name]
    properties:
      op_name: {type: string}
paths:
  /path-level:
    parameters:
      - in: body
        name: body
        required: true
        schema:
          $ref: '#/definitions/PathBody'
      - in: query
        name: trace
        type: string
    post:
      operationId: path_level
      tags: [t]
  /op-level:
    parameters:
      - in: body
        name: body
        required: true
        schema:
          $ref: '#/definitions/PathBody'
    post:
      operationId: op_level
      tags: [t]
      parameters:
        - in: body
          name: body
          required: true
          schema:
            $ref: '#/definitions/OpBody'
`)
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(spec.Operations) != 2 || len(spec.Skipped) != 0 {
		t.Fatalf("操作 = %+v, 跳过 = %+v", spec.Operations, spec.Skipped)
	}
	pathLevel := operationByID(spec, "path_level")
	if pathLevel == nil || pathLevel.Body == nil ||
		!reflect.DeepEqual(pathLevel.Body.Required, []string{"path_name"}) ||
		!reflect.DeepEqual(pathLevel.Body.Properties, []string{"path_name"}) {
		t.Errorf("path item 级 in: body 的 body = %+v", pathLevel)
	}
	opLevel := operationByID(spec, "op_level")
	if opLevel == nil || opLevel.Body == nil ||
		!reflect.DeepEqual(opLevel.Body.Required, []string{"op_name"}) ||
		!reflect.DeepEqual(opLevel.Body.Properties, []string{"op_name"}) {
		t.Errorf("操作级 in: body 应优先, body = %+v", opLevel)
	}
	// in: body 不进入 Params，路径项级 query 参数仍正常保留。
	for _, op := range spec.Operations {
		for _, param := range op.Params {
			if param.In == "body" {
				t.Errorf("in: body 不应进入 Params: %+v", op.Params)
			}
		}
	}
	if pathLevel == nil || len(pathLevel.Params) != 1 || pathLevel.Params[0].Name != "trace" {
		t.Errorf("路径项级非 body 参数 = %+v", pathLevel)
	}
}

// TestParseOpenAPISpecMixedContentMediaPrefersJSON 钉死 content 同时含 JSON 与非 JSON 媒体时
// 按 JSON schema 解析（不论字典序先后），只有全部媒体都非 JSON 才整操作跳过。
func TestParseOpenAPISpecMixedContentMediaPrefersJSON(t *testing.T) {
	data := []byte(`
openapi: 3.0.3
info:
  title: t
  version: "1"
paths:
  /mixed-before:
    post:
      operationId: mixed_before
      tags: [t]
      requestBody:
        content:
          application/cbor:
            schema:
              type: string
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name: {type: string}
  /mixed-after:
    post:
      operationId: mixed_after
      tags: [t]
      requestBody:
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name: {type: string}
          application/xml:
            schema:
              type: string
  /mixed-suffix:
    post:
      operationId: mixed_suffix
      tags: [t]
      requestBody:
        content:
          application/vnd.api+json:
            schema:
              type: object
              required: [name]
              properties:
                name: {type: string}
          text/plain:
            schema:
              type: string
  /all-non-json:
    post:
      operationId: all_non_json
      tags: [t]
      requestBody:
        content:
          application/xml:
            schema:
              type: string
`)
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(spec.Operations) != 3 {
		t.Fatalf("应保留 3 个含 JSON 媒体的操作: %+v, 跳过 = %+v", spec.Operations, spec.Skipped)
	}
	for _, id := range []string{"mixed_before", "mixed_after", "mixed_suffix"} {
		op := operationByID(spec, id)
		if op == nil || op.Body == nil ||
			!reflect.DeepEqual(op.Body.Required, []string{"name"}) ||
			!reflect.DeepEqual(op.Body.Properties, []string{"name"}) {
			t.Errorf("%s 应采用 JSON schema, op = %+v", id, op)
		}
	}
	want := []SkippedOperation{{ID: "all_non_json", Reason: "non-json request body"}}
	if !reflect.DeepEqual(spec.Skipped, want) {
		t.Errorf("跳过清单 = %+v, 期望 %+v", spec.Skipped, want)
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
	// 用字面量钉死对外英文原因，防止生产常量改成非英文或错字后测试仍自比通过。
	cases := map[string]string{
		"ref_external_pets": "external ref",
		"get_pets_id":       "external ref",
		"post_uploads":      "multipart/form-data",
		"post_echo":         "non-json request body",
	}
	for id, reason := range cases {
		if reasons[id] != reason {
			t.Errorf("跳过 %q 的原因 = %q, 期望 %q", id, reasons[id], reason)
		}
	}
}

// TestNonScalarHeaderPathParamsAreSkipped 钉死「枚举里有、调用必失败」的排除口径：
// header/path 的非标量参数在解析期写入 SkippedOperation，query 的 array 仍可调用。
func TestNonScalarHeaderPathParamsAreSkipped(t *testing.T) {
	data := []byte(`
openapi: 3.0.3
info:
  title: t
  version: "1"
paths:
  /ok:
    get:
      operationId: ok
      tags: [t]
      parameters:
        - name: tags
          in: query
          schema: {type: array}
  /header-array:
    get:
      operationId: header_array
      tags: [t]
      parameters:
        - name: X-List
          in: header
          schema: {type: array}
  /path-object/{id}:
    get:
      operationId: path_object
      tags: [t]
      parameters:
        - name: id
          in: path
          required: true
          schema: {type: object}
`)
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(spec.Operations) != 1 || spec.Operations[0].ID != "ok" {
		t.Fatalf("只应保留可调用的 /ok: %+v", spec.Operations)
	}
	want := map[string]string{
		"header_array": "non-scalar header or path parameter",
		"path_object":  "non-scalar header or path parameter",
	}
	if len(spec.Skipped) != len(want) {
		t.Fatalf("跳过清单 = %+v, want %v", spec.Skipped, want)
	}
	for _, item := range spec.Skipped {
		if want[item.ID] != item.Reason {
			t.Errorf("跳过 %q 的原因 = %q, want %q", item.ID, item.Reason, want[item.ID])
		}
	}
}

// TestPreviewReferenceURLs 断言 derived_base_url 只做脱敏参考、example_url 由
// base_url + spec 首个 path 拼出，二者都不回显凭据、query 或完整 spec 路径。
func TestPreviewReferenceURLs(t *testing.T) {
	spec := &OpenAPISpec{
		DerivedBase: "https://user:secret@spec.example.test/api?token=supersecret#frag",
		Operations:  []OpenAPIOperation{{ID: "get_item", Path: "/v1/items/{id}"}},
	}
	if got := PreviewDerivedBaseURL(spec); got != "https://spec.example.test/api" {
		t.Errorf("derived_base_url = %q", got)
	}
	if got := PreviewExampleURL(spec, "https://api.example.test/base?k=v"); got != "https://api.example.test/base/v1/items/example" {
		t.Errorf("example_url = %q", got)
	}
	if got := PreviewExampleURL(nil, "https://api.example.test/base"); got != "https://api.example.test/base" {
		t.Errorf("无 spec 时 example_url = %q", got)
	}
	if got := PreviewDerivedBaseURL(&OpenAPISpec{DerivedBase: "/v1"}); got != "/v1" {
		t.Errorf("相对 derived_base_url = %q", got)
	}
	if got := PreviewExampleURL(spec, "http://user:secret@api.example.test/base"); got != "" {
		t.Errorf("带凭据的 base_url 不应回显: %q", got)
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

func TestSpecSnapshotAccessors(t *testing.T) {
	g := NewGateway(nil)
	if got := g.SpecSnapshot(1); got != nil {
		t.Fatal("未设置快照时应返回 nil")
	}
	spec := parseFixture(t, "aigate-3.0.yaml", true)
	g.SetSpecSnapshot(1, spec)
	g.SetSpecSnapshot(2, spec)
	if g.SpecSnapshot(1) != spec || g.SpecSnapshot(2) != spec {
		t.Fatal("同一 (serverID, specHash) 内容应共享同一份不可变快照指针")
	}
	// 同哈希的另一次解析结果不得替换现有快照，保证热路径读到的始终是同一份快照。
	again := parseFixture(t, "aigate-3.0.yaml", true)
	g.SetSpecSnapshot(1, again)
	if g.SpecSnapshot(1) != spec {
		t.Fatal("相同 specHash 应复用已有快照")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id uint) {
			defer wg.Done()
			if g.SpecSnapshot(id) != spec {
				t.Errorf("server %d 的快照不一致", id)
			}
			g.SetSpecSnapshot(id, spec)
		}(uint(i%2 + 1))
	}
	wg.Wait()
	g.SetSpecSnapshot(1, nil)
	if g.SpecSnapshot(1) != nil {
		t.Error("置 nil 后应清除该服务器的快照")
	}
}
