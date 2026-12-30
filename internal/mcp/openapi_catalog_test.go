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

// realAIGateSpec 用仓库的 docs/openapi.yaml 作真实规格：211 操作、其中 admin tag 151 个。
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

// TestTagGroupingWithCapacitySplit 用真实规格断言容量拆分：admin 按路径前 2 段拆出 ≤27 组、
// 最大组 ≤12 操作、单组描述 ≤8 KiB，且 214 个操作不丢不重（合并后实测 45 组，断言上限 50，低于运行期硬上限 64）。
func TestTagGroupingWithCapacitySplit(t *testing.T) {
	spec := realAIGateSpec(t)
	groups, err := BuildGroupTools(testCatalogServer(), spec)
	if err != nil {
		t.Fatalf("生成组工具失败: %v", err)
	}
	adminOps := 0
	for _, op := range spec.Operations {
		if len(op.Tags) > 0 && op.Tags[0] == "admin" {
			adminOps++
		}
	}
	if adminOps != 151 {
		t.Fatalf("admin tag 操作数 = %d, 期望 151", adminOps)
	}
	if len(groups) > 49 {
		t.Errorf("整份组数 = %d, 期望 ≤49", len(groups))
	}
	seen := make(map[string]int)
	names := make([]string, 0, len(groups))
	adminGroups, maxAdminOps := 0, 0
	for _, g := range groups {
		names = append(names, g.Name)
		if len([]byte(g.Name)) > maxGroupNameLen {
			t.Errorf("组名 %q 长度 = %d, 期望 ≤%d", g.Name, len([]byte(g.Name)), maxGroupNameLen)
		}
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
	if adminGroups > 27 || adminGroups == 0 {
		t.Errorf("admin 拆出的组数 = %d, 期望 1..27", adminGroups)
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
	if arguments["additionalProperties"] != false {
		t.Errorf("arguments schema = %+v, 期望 additionalProperties:false", arguments)
	}
	namespaces, ok := arguments["properties"].(map[string]any)
	if !ok || len(namespaces) != 4 {
		t.Fatalf("命名空间 = %+v, 期望 4 个", arguments["properties"])
	}
	for _, container := range []map[string]any{schema, props} {
		if _, exists := container["__describe__"]; exists {
			t.Errorf("固定形状 schema 不应含 __describe__ 键: %+v", container)
		}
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

// TestSpecCatalogFromGroupsMatchesSpecCatalog 断言复用预计算组计划的新入口与 specCatalog
// 在裁剪、预览与无授权命中时完全一致，且不修改传入的只读组快照。
func TestSpecCatalogFromGroupsMatchesSpecCatalog(t *testing.T) {
	srv := testCatalogServer()
	spec := &OpenAPISpec{Hash: "groups", Operations: []OpenAPIOperation{
		{ID: "get_a", Method: "get", Path: "/a", Tags: []string{"things"}},
		{ID: "post_a", Method: "post", Path: "/a", Tags: []string{"things"}},
		{ID: "get_b", Method: "get", Path: "/b", Tags: []string{"others"}},
	}}
	groups, err := buildGroupPlan(srv, spec)
	if err != nil {
		t.Fatalf("生成组计划失败: %v", err)
	}
	for _, tc := range []struct {
		name    string
		allowed []string
	}{
		{name: "裁剪", allowed: []string{"get_a"}},
		{name: "预览", allowed: nil},
		{name: "无授权命中", allowed: []string{"unknown_op"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := specCatalog(srv, spec, tc.allowed)
			got := specCatalogFromGroups(srv, groups, tc.allowed)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("复用组计划的目录 = %+v, want %+v", got, want)
			}
		})
	}
	fresh, err := buildGroupPlan(srv, spec)
	if err != nil || !reflect.DeepEqual(groups, fresh) {
		t.Errorf("组快照被修改: groups=%+v fresh=%+v err=%v", groups, fresh, err)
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

// TestOperationOrderTotalOrder 断言形状键补齐全序：标识/方法/路径/摘要相同但 Params/Body 不同、
// 或参数 (In,Name) 相同但 Type/Required 不同时，顺序与去重结果都不依赖输入切片顺序。
func TestOperationOrderTotalOrder(t *testing.T) {
	base := OpenAPIOperation{ID: "same", Method: "get", Path: "/same", Summary: "同样"}
	withParams := base
	withParams.Params = []OpenAPIParam{
		{In: "query", Name: "x", Type: "integer"},
		{In: "query", Name: "x", Type: "string", Required: true},
		{In: "query", Name: "y", Type: "boolean", Required: true},
	}
	withBody := base
	withBody.Body = &OpenAPIBody{Required: []string{"name"}, Properties: []string{"name", "url"}}
	lines := func(ops []OpenAPIOperation) []string {
		sorted := sortedOperations(append([]OpenAPIOperation(nil), ops...))
		out := make([]string, 0, len(sorted))
		for _, op := range sorted {
			out = append(out, operationLine(op))
		}
		return out
	}
	want := lines([]OpenAPIOperation{withBody, base, withParams})
	for _, order := range [][]OpenAPIOperation{
		{base, withParams, withBody},
		{withParams, withBody, base},
		{withBody, withParams, base},
	} {
		if got := lines(order); !reflect.DeepEqual(got, want) {
			t.Errorf("输入顺序影响操作排序: got %v, want %v", got, want)
		}
	}
	// 参数比较器也要覆盖 Type/Required，(In,Name) 相同时不得泄漏切片顺序。
	wantParamLine := "same: GET /same — 同样 | in: query:x(integer,opt), query:x(string,req), query:y(boolean,req)"
	if got := operationLine(withParams); got != wantParamLine {
		t.Errorf("参数行 = %q, 期望 %q", got, wantParamLine)
	}
	shuffled := withParams
	shuffled.Params = []OpenAPIParam{withParams.Params[2], withParams.Params[0], withParams.Params[1]}
	if operationLine(shuffled) != wantParamLine {
		t.Errorf("参数输入顺序影响描述行: %q", operationLine(shuffled))
	}
	// 同 ID 的不同形状经去重后保留哪一条同样不受输入顺序影响。
	var wantDesc string
	for _, ops := range [][]OpenAPIOperation{{withParams, withBody}, {withBody, withParams}} {
		groups, err := BuildGroupTools(testCatalogServer(), &OpenAPISpec{Operations: ops})
		if err != nil || len(groups) != 1 {
			t.Fatalf("生成组工具失败: %+v err=%v", groups, err)
		}
		if wantDesc == "" {
			wantDesc = groups[0].Tool.Description
		} else if groups[0].Tool.Description != wantDesc {
			t.Errorf("重复标识的去重结果不稳定: %q vs %q", groups[0].Tool.Description, wantDesc)
		}
	}
}

// TestOneLinePreservesVisibleWhitespace 断言描述首行写回原 tag 的可见空白（重复空格/制表符/NBSP），
// 控制字符与换行分隔符只做转义，不伪造描述行。
func TestOneLinePreservesVisibleWhitespace(t *testing.T) {
	tag := "中文\t标签  带\u00a0空格"
	if got := oneLine(tag); got != tag {
		t.Errorf("oneLine 改变了可见空白: %q, 期望 %q", got, tag)
	}
	escaped := oneLine("a\nb\rc\td\u2028e")
	if strings.ContainsAny(escaped, "\n\r") || strings.ContainsRune(escaped, '\u2028') ||
		!strings.Contains(escaped, `\x0a`) || !strings.Contains(escaped, `\u2028`) ||
		!strings.Contains(escaped, "\t") {
		t.Errorf("控制字符/行分隔符未转义或制表符丢失: %q", escaped)
	}
	spec := &OpenAPISpec{Operations: []OpenAPIOperation{
		{ID: "get_space", Method: "get", Path: "/space", Summary: "摘要  带\t制表", Tags: []string{tag}},
	}}
	groups, err := BuildGroupTools(testCatalogServer(), spec)
	if err != nil || len(groups) != 1 {
		t.Fatalf("生成组工具失败: %+v err=%v", groups, err)
	}
	desc := groups[0].Tool.Description
	firstLine := strings.SplitN(desc, "\n", 2)[0]
	if !strings.Contains(firstLine, tag) {
		t.Errorf("描述首行未写回原 tag 文本: %q", firstLine)
	}
	if !strings.Contains(desc, "摘要  带\t制表") || strings.Count(desc, "\n") != 1 {
		t.Errorf("摘要空白或单行约束不符: %q", desc)
	}
}

// TestGroupNameSuffixWithinLimit 断言归一化后追加 -<hash>/-N 后缀仍不超过组名上限，
// 长路径前缀的初始组名也要归一化，且结果与输入顺序无关。
func TestGroupNameSuffixWithinLimit(t *testing.T) {
	long := strings.Repeat("a", maxGroupNameLen)
	ops := func(id string) []OpenAPIOperation {
		return []OpenAPIOperation{{ID: id, Method: "get", Path: "/" + id}}
	}
	makeGroups := func() []catalogGroup {
		return []catalogGroup{
			{name: long, ops: ops("op1")},
			{name: long, ops: ops("op2")},
			{name: long, ops: ops("op1")},
			{name: long, ops: ops("op2")},
		}
	}
	names := func(groups []catalogGroup) []string {
		out := make([]string, 0, len(groups))
		seen := make(map[string]bool, len(groups))
		for _, g := range resolveGroupNames(groups) {
			if len([]byte(g.name)) > maxGroupNameLen {
				t.Errorf("组名 %q 长度 = %d, 期望 ≤%d", g.name, len([]byte(g.name)), maxGroupNameLen)
			}
			if seen[g.name] {
				t.Errorf("组名重复: %q", g.name)
			}
			seen[g.name] = true
			out = append(out, g.name)
		}
		return out
	}
	want := names(makeGroups())
	reversed := makeGroups()
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	if got := names(reversed); !reflect.DeepEqual(got, want) {
		t.Errorf("后缀组名依赖输入顺序: got %v, want %v", got, want)
	}
	// 无 tag 的长路径前缀同样要归一化到上限内。
	plan, err := buildGroupPlan(testCatalogServer(), &OpenAPISpec{Operations: []OpenAPIOperation{
		{ID: "get_long", Method: "get", Path: "/" + strings.Repeat("seg", 40) + "/items"},
	}})
	if err != nil || len(plan) != 1 {
		t.Fatalf("生成组计划失败: %+v err=%v", plan, err)
	}
	if len([]byte(plan[0].name)) > maxGroupNameLen {
		t.Errorf("长路径组名 %q 长度 = %d, 期望 ≤%d", plan[0].name, len([]byte(plan[0].name)), maxGroupNameLen)
	}
}

// TestBuildGroupToolsErrorBoundaries 表驱动覆盖错误与空边界：空 operation ID、nil srv、
// 空操作表、白名单只有未知 ID；并钉死 PreviewGroups 与 specCatalog 的裁剪分工。
func TestBuildGroupToolsErrorBoundaries(t *testing.T) {
	one := &OpenAPISpec{Hash: "h", Operations: []OpenAPIOperation{
		{ID: "get_a", Method: "get", Path: "/a", Tags: []string{"things"}},
	}}
	unknownAllow := testCatalogServer()
	unknownAllow.ToolAllowlist = []string{"things:unknown_op"}
	cases := []struct {
		name       string
		srv        *Server
		spec       *OpenAPISpec
		wantErr    bool
		wantGroups int
	}{
		{"空 operation ID", testCatalogServer(), &OpenAPISpec{Operations: []OpenAPIOperation{{Method: "get", Path: "/a"}}}, true, 0},
		{"nil srv", nil, one, true, 0},
		{"nil spec", testCatalogServer(), nil, true, 0},
		{"空 operations", testCatalogServer(), &OpenAPISpec{Hash: "h"}, false, 0},
		{"白名单只有未知 ID", unknownAllow, one, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			groups, err := BuildGroupTools(tc.srv, tc.spec)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.wantErr && groups != nil {
				t.Errorf("出错时不应返回组: %+v", groups)
			}
			if len(groups) != tc.wantGroups {
				t.Errorf("组数 = %d, 期望 %d: %+v", len(groups), tc.wantGroups, groups)
			}
			if tc.wantErr {
				entry := specCatalog(tc.srv, tc.spec, nil)
				if entry.ttlMS != 0 || len(entry.tools) != 0 {
					t.Errorf("失败目录 = %+v, 期望空工具集", entry)
				}
			}
		})
	}
	// 白名单只有未知 ID 时管理面预览仍不裁剪，specCatalog 的 operation 白名单求交后没有工具。
	preview, err := PreviewGroups(unknownAllow, one)
	if err != nil || len(preview) != 1 || len(preview[0].OperationIDs) != 1 {
		t.Errorf("未知 ID 白名单不应裁剪预览: %+v err=%v", preview, err)
	}
	entry := specCatalog(unknownAllow, one, []string{"unknown_op"})
	if entry.ttlMS != 0 || len(entry.tools) != 0 || len(entry.outcomes) != 0 {
		t.Errorf("未知 operation 白名单 = %+v, 期望空工具集且无 outcomes", entry)
	}
}

// TestRealSpecSkipsImageEditsMultipart 钉住 /v1/images/edits 因 multipart/form-data
// 被跳过、不会同步成 MCP 工具；ID 由既有 fallbackOperationID("post", path) 规则生成，
// 与 docs/openapi.yaml 内其它 path 一样不写显式 operationId。
func TestRealSpecSkipsImageEditsMultipart(t *testing.T) {
	spec := realAIGateSpec(t)
	for _, s := range spec.Skipped {
		if s.ID == "post_v1_images_edits" {
			if s.Reason != "multipart/form-data" {
				t.Fatalf("post_v1_images_edits 跳过原因 = %q, 期望 multipart/form-data", s.Reason)
			}
			return
		}
	}
	t.Fatal("docs/openapi.yaml 的 /v1/images/edits 未被记为 multipart/form-data 跳过")
}
