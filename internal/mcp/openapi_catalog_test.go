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

// 容量驱动分组、组工具 schema/描述与本地目录的白盒测试。
package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var hashedGroupPattern = regexp.MustCompile(`^group-[0-9a-f]{10,}$`)

// realAIGateSpec 用仓库的 docs/openapi.yaml 作真实规格：185 操作、其中 admin tag 132 个。
func realAIGateSpec(t *testing.T) *OpenAPISpec {
	t.Helper()
	data, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatalf("读取真实规格失败: %v", err)
	}
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("解析真实规格失败: %v", err)
	}
	return spec
}

func testCatalogServer() *Server {
	return &Server{ID: 7, Name: "aigate_console", Prefix: "aigate_console"}
}

func groupDescriptionSize(gt GroupTool) int {
	if gt.Tool == nil {
		return 0
	}
	return len([]byte(gt.Tool.Description))
}

// TestPreviewGroupsUncut 断言管理面预览辅助返回未经授权裁剪的完整组计划，
// 而 BuildGroupTools 在整组拒绝时依旧丢弃该组（两者共用一份 buildGroupPlan）。
func TestPreviewGroupsUncut(t *testing.T) {
	spec := &OpenAPISpec{Hash: "hash", Operations: []OpenAPIOperation{
		{ID: "get_a", Method: "get", Path: "/a", Tags: []string{"things"}},
		{ID: "post_a", Method: "post", Path: "/a", Tags: []string{"things"}},
	}}
	srv := testCatalogServer()
	full, err := PreviewGroups(srv, spec)
	if err != nil {
		t.Fatalf("生成完整组计划失败: %v", err)
	}
	if len(full) != 1 || full[0].Name != "things" || len(full[0].OperationIDs) != 2 {
		t.Fatalf("完整组计划 = %+v, want things 组 2 条操作", full)
	}
	built, err := BuildGroupTools(srv, spec)
	if err != nil || len(built) != 1 || !reflect.DeepEqual(built[0].OperationIDs, full[0].OperationIDs) {
		t.Fatalf("无授权配置时两组枚举应一致: built=%+v full=%+v err=%v", built, full, err)
	}

	srv.ToolDenylist = []string{"things"}
	full, err = PreviewGroups(srv, spec)
	if err != nil || len(full) != 1 || len(full[0].OperationIDs) != 2 {
		t.Fatalf("整组拒绝后完整组计划仍须保留: %+v err=%v", full, err)
	}
	built, err = BuildGroupTools(srv, spec)
	if err != nil || len(built) != 0 {
		t.Fatalf("整组拒绝后组工具应被裁掉: %+v err=%v", built, err)
	}
}

// TestTagGroupingWithCapacitySplit 用真实规格断言容量拆分：admin 按路径前 2 段拆出 ≤25 组、
// 最大组 ≤12 操作、整份 ≤40 组、单组描述 ≤8 KiB，且 185 个操作不丢不重。
func TestTagGroupingWithCapacitySplit(t *testing.T) {
	spec := realAIGateSpec(t)
	groups, err := BuildGroupTools(testCatalogServer(), spec)
	if err != nil {
		t.Fatalf("生成组工具失败: %v", err)
	}
	if len(spec.Operations) != 185 {
		t.Fatalf("真实规格操作数 = %d, 期望 185", len(spec.Operations))
	}
	adminOps := 0
	for _, op := range spec.Operations {
		if len(op.Tags) > 0 && op.Tags[0] == "admin" {
			adminOps++
		}
	}
	if adminOps != 132 {
		t.Fatalf("admin tag 操作数 = %d, 期望 132", adminOps)
	}
	if len(groups) > 40 {
		t.Errorf("整份组数 = %d, 期望 ≤40", len(groups))
	}
	seen := make(map[string]int)
	names := make([]string, 0, len(groups))
	adminGroups, maxAdminOps := 0, 0
	for _, g := range groups {
		names = append(names, g.Name)
		if groupDescriptionSize(g) > 8<<10 {
			t.Errorf("组 %q 描述 = %d 字节, 期望 ≤%d", g.Name, groupDescriptionSize(g), 8<<10)
		}
		if !sort.StringsAreSorted(g.OperationIDs) {
			t.Errorf("组 %q 的枚举未排序: %v", g.Name, g.OperationIDs)
		}
		if g.Tool == nil || g.Tool.Name != g.Name {
			t.Errorf("组 %q 的工具名不一致: %+v", g.Name, g.Tool)
		}
		for _, id := range g.OperationIDs {
			seen[id]++
		}
		if strings.HasPrefix(g.Name, "admin-") {
			adminGroups++
			if len(g.OperationIDs) > maxAdminOps {
				maxAdminOps = len(g.OperationIDs)
			}
		}
	}
	if !sort.StringsAreSorted(names) {
		t.Errorf("组名未按字典序: %v", names)
	}
	if adminGroups > 25 || adminGroups == 0 {
		t.Errorf("admin 拆出的组数 = %d, 期望 1..25", adminGroups)
	}
	if maxAdminOps > 12 {
		t.Errorf("admin 最大组操作数 = %d, 期望 ≤12", maxAdminOps)
	}
	if len(seen) != len(spec.Operations) {
		t.Errorf("枚举覆盖操作数 = %d, 期望 %d（不得静默截断）", len(seen), len(spec.Operations))
	}
	for _, op := range spec.Operations {
		if seen[op.ID] != 1 {
			t.Errorf("操作 %q 出现 %d 次, 期望 1", op.ID, seen[op.ID])
		}
	}
}

// TestSplitDeterministic 打乱 paths 书写顺序与操作表顺序，组名、枚举、描述与 schema 必须完全一致。
func TestSplitDeterministic(t *testing.T) {
	var paths []string
	for i := 0; i < 40; i++ {
		paths = append(paths, fmt.Sprintf("/admin/section%02d/item%02d", i%3, i))
	}
	buildYAML := func(list []string) []byte {
		var b strings.Builder
		b.WriteString("openapi: 3.0.3\npaths:\n")
		for _, path := range list {
			fmt.Fprintf(&b, "  %s:\n    get:\n      tags: [admin]\n      summary: 读取 %s\n", path, path)
		}
		return []byte(b.String())
	}
	reversed := make([]string, len(paths))
	for i := range paths {
		reversed[i] = paths[len(paths)-1-i]
	}
	first, err := ParseOpenAPISpec(buildYAML(paths), true)
	if err != nil {
		t.Fatalf("解析正序规格失败: %v", err)
	}
	second, err := ParseOpenAPISpec(buildYAML(reversed), true)
	if err != nil {
		t.Fatalf("解析倒序规格失败: %v", err)
	}
	// 操作表本身也打乱一次，验证分组不依赖切片顺序。
	shuffled := *second
	shuffled.Operations = append([]OpenAPIOperation(nil), second.Operations...)
	for i, j := 0, len(shuffled.Operations)-1; i < j; i, j = i+1, j-1 {
		shuffled.Operations[i], shuffled.Operations[j] = shuffled.Operations[j], shuffled.Operations[i]
	}
	catalogs := []struct {
		name string
		spec *OpenAPISpec
	}{{"正序", first}, {"倒序", second}, {"打乱操作表", &shuffled}}
	var want string
	for _, tc := range catalogs {
		groups, err := BuildGroupTools(testCatalogServer(), tc.spec)
		if err != nil {
			t.Fatalf("%s: 生成组工具失败: %v", tc.name, err)
		}
		encoded, err := json.Marshal(groups)
		if err != nil {
			t.Fatalf("%s: 序列化失败: %v", tc.name, err)
		}
		if want == "" {
			want = string(encoded)
			continue
		}
		if string(encoded) != want {
			t.Errorf("%s 的分组结果与正序不一致", tc.name)
		}
	}
}

// TestGroupToolSchema 断言 additionalProperties:false、operation 枚举有序去重、arguments 四个命名空间。
func TestGroupToolSchema(t *testing.T) {
	spec := &OpenAPISpec{Hash: "schema-test", Operations: []OpenAPIOperation{
		{ID: "b_op", Method: "get", Path: "/b", Summary: "读取 B", Tags: []string{"grp"},
			Params: []OpenAPIParam{{In: "query", Name: "enabled", Type: "boolean"}}},
		{ID: "a_op", Method: "post", Path: "/a", Summary: "创建 A", Tags: []string{"grp"},
			Body: &OpenAPIBody{Required: []string{"name"}, Properties: []string{"name", "url"}}},
		{ID: "b_op", Method: "get", Path: "/b2", Summary: "重复标识", Tags: []string{"grp"}},
	}}
	groups, err := BuildGroupTools(testCatalogServer(), spec)
	if err != nil {
		t.Fatalf("生成组工具失败: %v", err)
	}
	if len(groups) != 1 || groups[0].Name != "grp" {
		t.Fatalf("组 = %+v, 期望一个 grp 组", groups)
	}
	g := groups[0]
	if !reflect.DeepEqual(g.OperationIDs, []string{"a_op", "b_op"}) {
		t.Errorf("枚举 = %v, 期望有序去重 [a_op b_op]", g.OperationIDs)
	}
	tool := g.Tool
	if tool == nil {
		t.Fatal("组工具为空")
	}
	schema, ok := tool.InputSchema.(map[string]any)
	if !ok {
		t.Fatalf("InputSchema 类型 = %T, 期望 map[string]any", tool.InputSchema)
	}
	if schema["type"] != "object" || schema["additionalProperties"] != false {
		t.Errorf("根 schema = %+v, 期望 object / additionalProperties:false", schema)
	}
	if !reflect.DeepEqual(schema["required"], []string{"operation"}) {
		t.Errorf("required = %v, 期望 [operation]", schema["required"])
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties 类型 = %T", schema["properties"])
	}
	operation, ok := props["operation"].(map[string]any)
	if !ok || operation["type"] != "string" {
		t.Fatalf("operation schema = %+v", props["operation"])
	}
	enum, ok := operation["enum"].([]string)
	if !ok || !reflect.DeepEqual(enum, []string{"a_op", "b_op"}) {
		t.Errorf("operation enum = %v (%T), 期望 [a_op b_op]", operation["enum"], operation["enum"])
	}
	arguments, ok := props["arguments"].(map[string]any)
	if !ok || arguments["type"] != "object" {
		t.Fatalf("arguments schema = %+v", props["arguments"])
	}
	namespaces, ok := arguments["properties"].(map[string]any)
	if !ok || len(namespaces) != 4 {
		t.Fatalf("命名空间 = %+v, 期望 4 个", arguments["properties"])
	}
	for _, name := range []string{"path", "query", "header", "body"} {
		ns, ok := namespaces[name].(map[string]any)
		if !ok || ns["type"] != "object" {
			t.Errorf("命名空间 %q = %+v, 期望 object", name, namespaces[name])
		}
	}
	if !strings.Contains(tool.Description, "a_op: POST /a — 创建 A") ||
		!strings.Contains(tool.Description, "b_op: GET /b") ||
		!strings.Contains(tool.Description, "| in:") || !strings.Contains(tool.Description, "| body:") {
		t.Errorf("描述行格式不符: %s", tool.Description)
	}
	// 非空 allowedOps 只裁剪枚举与描述清单，不改变组名与 schema 形状。
	entry := specCatalog(testCatalogServer(), spec, []string{"a_op"})
	if entry.ttlMS != 0 || len(entry.outcomes) != 0 || len(entry.tools) != 1 {
		t.Fatalf("目录 = %+v, 期望 ttlMS=0 / 无 outcomes / 1 个工具", entry)
	}
	trimmed := entry.tools[0]
	if trimmed.Name != "grp" || !strings.Contains(trimmed.Description, "a_op: POST /a") ||
		strings.Contains(trimmed.Description, "b_op:") {
		t.Errorf("裁剪后的描述 = %s", trimmed.Description)
	}
	trimmedSchema := trimmed.InputSchema.(map[string]any)
	trimmedProps := trimmedSchema["properties"].(map[string]any)
	trimmedEnum := trimmedProps["operation"].(map[string]any)["enum"].([]string)
	if !reflect.DeepEqual(trimmedEnum, []string{"a_op"}) {
		t.Errorf("裁剪后的 enum = %v", trimmedEnum)
	}
	// 空 allowedOps 表示不裁剪（管理面预览）。
	if preview := specCatalog(testCatalogServer(), spec, nil); len(preview.tools) != 1 ||
		!reflect.DeepEqual(preview.tools[0].InputSchema.(map[string]any)["properties"].(map[string]any)["operation"].(map[string]any)["enum"], []string{"a_op", "b_op"}) {
		t.Errorf("空 allowedOps 应不裁剪: %+v", preview.tools)
	}
}

// TestNonASCIITagSlugStable 断言中文/含空格 tag 归一化为稳定哈希 slug，且描述首行写回原 tag 文本。
func TestNonASCIITagSlugStable(t *testing.T) {
	spec := &OpenAPISpec{Hash: "tag-test", Operations: []OpenAPIOperation{
		{ID: "get_cn", Method: "get", Path: "/cn", Tags: []string{"中文 标签"}},
		{ID: "get_space", Method: "get", Path: "/space", Tags: []string{"tag with space"}},
		{ID: "get_ascii", Method: "get", Path: "/ascii", Tags: []string{"Safe_Tag"}},
	}}
	groups, err := BuildGroupTools(testCatalogServer(), spec)
	if err != nil {
		t.Fatalf("生成组工具失败: %v", err)
	}
	if len(groups) != 3 {
		t.Fatalf("组数 = %d, 期望 3: %+v", len(groups), groups)
	}
	byID := map[string]GroupTool{}
	for _, g := range groups {
		byID[g.OperationIDs[0]] = g
	}
	cn, space, ascii := byID["get_cn"], byID["get_space"], byID["get_ascii"]
	if !hashedGroupPattern.MatchString(cn.Name) || !hashedGroupPattern.MatchString(space.Name) {
		t.Errorf("非 ASCII/含空格 tag 的 slug = %q / %q, 期望 group-<≥10 hex>", cn.Name, space.Name)
	}
	if cn.Name == space.Name {
		t.Error("不同 tag 的哈希 slug 不得相同")
	}
	if ascii.Name != "safe_tag" {
		t.Errorf("ASCII tag 的 slug = %q, 期望 safe_tag", ascii.Name)
	}
	firstLine := strings.SplitN(cn.Tool.Description, "\n", 2)[0]
	if !strings.Contains(firstLine, "中文 标签") || !strings.Contains(firstLine, "tag: "+cn.Name) {
		t.Errorf("描述首行未写回原 tag 文本与归一化键: %q", firstLine)
	}
	if strings.Contains(firstLine, "顶层 tags 描述") {
		t.Errorf("首期不复用顶层 tags 描述，不应写占位文案: %q", firstLine)
	}
	if first := strings.SplitN(space.Tool.Description, "\n", 2)[0]; !strings.Contains(first, "tag with space") {
		t.Errorf("含空格 tag 描述首行 = %q", first)
	}
	// 打乱操作表后 slug 与描述首行不变。
	reversed := *spec
	reversed.Operations = append([]OpenAPIOperation(nil), spec.Operations...)
	for i, j := 0, len(reversed.Operations)-1; i < j; i, j = i+1, j-1 {
		reversed.Operations[i], reversed.Operations[j] = reversed.Operations[j], reversed.Operations[i]
	}
	again, err := BuildGroupTools(testCatalogServer(), &reversed)
	if err != nil {
		t.Fatalf("打乱后生成失败: %v", err)
	}
	for _, g := range again {
		if len(g.OperationIDs) == 1 && g.OperationIDs[0] == "get_cn" {
			if g.Name != cn.Name || g.Tool.Description != cn.Tool.Description {
				t.Errorf("中文 tag 的 slug/描述不稳定: %q vs %q", g.Name, cn.Name)
			}
		}
	}
}

// TestDescriptionStripsExamples 断言描述不携带 example/examples/default/securitySchemes/servers 变量。
func TestDescriptionStripsExamples(t *testing.T) {
	data := []byte(`
openapi: 3.0.3
servers:
  - url: https://api.example.test/{version}
    variables:
      version:
        default: default-sentinel
        enum: [v1-sentinel]
components:
  securitySchemes:
    BearerAuth:
      type: http
      scheme: bearer
      description: security-sentinel
  schemas:
    Thing:
      type: object
      properties:
        name:
          type: string
          default: schema-default-sentinel
          example: schema-example-sentinel
      example:
        name: examples-sentinel
paths:
  /things:
    post:
      tags: [things]
      summary: 创建
      security:
        - BearerAuth: []
      parameters:
        - name: limit
          in: query
          schema:
            type: integer
            default: 99
            example: 42
      requestBody:
        content:
          application/json:
            schema:
              $ref: '#/components/schemas/Thing'
            examples:
              one:
                value:
                  name: body-examples-sentinel
`)
	spec, err := ParseOpenAPISpec(data, true)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	groups, err := BuildGroupTools(testCatalogServer(), spec)
	if err != nil {
		t.Fatalf("生成组工具失败: %v", err)
	}
	if len(groups) != 1 {
		t.Fatalf("组数 = %d, 期望 1", len(groups))
	}
	desc := groups[0].Tool.Description
	if !strings.Contains(desc, "post_things: POST /things — 创建") {
		t.Errorf("缺少操作清单行: %s", desc)
	}
	if !strings.Contains(desc, "| in:") || !strings.Contains(desc, "| body:") {
		t.Errorf("缺少参数或 body 摘要: %s", desc)
	}
	for _, forbidden := range []string{"sentinel", "example", "default", "security", "variables", "99", "42"} {
		if strings.Contains(desc, forbidden) {
			t.Errorf("描述含被剔除的字段 %q: %s", forbidden, desc)
		}
	}
	encoded, err := json.Marshal(groups[0].Tool)
	if err != nil {
		t.Fatalf("序列化工具失败: %v", err)
	}
	var roundTrip mcp.Tool
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatalf("反序列化工具失败: %v", err)
	}
	if roundTrip.Name != groups[0].Name || roundTrip.Description != desc {
		t.Error("组工具的 JSON 往返不一致")
	}
}

// TestGroupCapacityIsNotTruncated 断言单条描述超限时整份报错，而不是静默截断。
func TestGroupCapacityIsNotTruncated(t *testing.T) {
	spec := &OpenAPISpec{Hash: "huge", Operations: []OpenAPIOperation{
		{ID: "get_huge", Method: "get", Path: "/huge", Summary: strings.Repeat("超长摘要", 4096), Tags: []string{"huge"}},
	}}
	groups, err := BuildGroupTools(testCatalogServer(), spec)
	if err == nil || groups != nil {
		t.Fatalf("单条描述超限应整份报错, groups = %+v, err = %v", groups, err)
	}
	entry := specCatalog(testCatalogServer(), spec, nil)
	if entry.ttlMS != 0 || len(entry.tools) != 0 || entry.outcomes["aigate_console"] != "unreachable" {
		t.Errorf("失败目录 = %+v, 期望空工具集 + unreachable", entry)
	}
	if missing := specCatalog(testCatalogServer(), nil, nil); len(missing.tools) != 0 ||
		missing.outcomes["aigate_console"] != "unreachable" {
		t.Errorf("缺失快照的目录 = %+v", missing)
	}
}
