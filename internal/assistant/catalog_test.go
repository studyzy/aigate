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

package assistant_test

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/openapispec"
)

// catalogBuild 从内嵌快照解析并构建工具目录，供各测试复用。
func catalogBuild(t *testing.T) (*assistant.Catalog, *openapispec.OpenAPISpec) {
	t.Helper()
	spec, err := openapispec.ParseOpenAPISpec(assistant.AssistantOpenAPISnapshot(), true)
	if err != nil {
		t.Fatalf("解析内嵌 OpenAPI 快照失败: %v", err)
	}
	cat, err := assistant.BuildCatalog(spec)
	if err != nil {
		t.Fatalf("构建工具目录失败: %v", err)
	}
	return cat, spec
}

// catalogKey 返回测试用的方法+路径键（方法统一小写）。
func catalogKey(method, path string) string {
	return strings.ToLower(method) + " " + path
}

// catalogByKey 按 方法+路径 索引目录中的操作，并守卫键唯一。
func catalogByKey(t *testing.T, cat *assistant.Catalog) map[string]assistant.OpMeta {
	t.Helper()
	out := make(map[string]assistant.OpMeta, len(cat.Ops))
	for _, op := range cat.Ops {
		key := catalogKey(op.Method, op.Path)
		if _, dup := out[key]; dup {
			t.Fatalf("工具目录出现重复的方法+路径: %s", key)
		}
		out[key] = op
	}
	return out
}

// catalogBaseGroup 按设计规则（/admin/<seg>、/api/user/<seg>，其余 admin_root）推导基础分组名。
func catalogBaseGroup(path string) string {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	if len(segs) > 0 && segs[0] == "admin" && len(segs) >= 2 && segs[1] != "" {
		return segs[1]
	}
	if len(segs) >= 3 && segs[0] == "api" && segs[1] == "user" && segs[2] != "" {
		return segs[2]
	}
	return "admin_root"
}

// catalogTestExcludedKeys 是设计锁定的固定排除集（不含 /admin/assistant/ 前缀）。
var catalogTestExcludedKeys = []string{
	"post /api/auth/login",
	"post /api/auth/logout",
	"get /api/auth/providers",
	"get /api/auth/oidc/start",
	"get /api/auth/oidc/callback",
	"post /admin/import",
}

func TestCatalogSelectionExcludesFixedOperations(t *testing.T) {
	cat, spec := catalogBuild(t)
	if cat.SpecHash != spec.Hash {
		t.Fatalf("Catalog.SpecHash = %q，期望 %q", cat.SpecHash, spec.Hash)
	}

	specByKey := make(map[string]openapispec.OpenAPIOperation, len(spec.Operations))
	for _, op := range spec.Operations {
		specByKey[catalogKey(op.Method, op.Path)] = op
	}
	excluded := make(map[string]bool, len(catalogTestExcludedKeys))
	for _, key := range catalogTestExcludedKeys {
		excluded[key] = true
		specOp, ok := specByKey[key]
		if !ok {
			t.Fatalf("OpenAPI 快照缺少排除项 %s", key)
		}
		if _, inCatalog := cat.Ops[specOp.ID]; inCatalog {
			t.Fatalf("排除项 %s（%s）不应进入工具目录", key, specOp.ID)
		}
	}

	// 目录必须恰好等于 tag 首为 admin/user 的操作减去排除集（含 /admin/assistant/ 前缀）。
	expected := make(map[string]openapispec.OpenAPIOperation, len(cat.Ops))
	reservedHeaderCount := 0
	for _, op := range spec.Operations {
		if len(op.Tags) == 0 || (op.Tags[0] != "admin" && op.Tags[0] != "user") {
			continue
		}
		key := catalogKey(op.Method, op.Path)
		if excluded[key] || strings.HasPrefix(op.Path, "/admin/assistant/") {
			continue
		}
		for _, p := range op.Params {
			if strings.EqualFold(p.In, "header") &&
				(strings.EqualFold(p.Name, "authorization") || strings.EqualFold(p.Name, "x-csrf-token")) {
				reservedHeaderCount++
			}
		}
		expected[op.ID] = op
	}
	if reservedHeaderCount == 0 {
		t.Fatalf("规格中应包含保留 header 参数用于验证剔除")
	}
	if len(cat.Ops) != len(expected) {
		t.Fatalf("工具目录操作数 = %d，期望 %d", len(cat.Ops), len(expected))
	}
	for id, specOp := range expected {
		got, ok := cat.Ops[id]
		if !ok {
			t.Fatalf("工具目录缺少操作 %s（%s %s）", id, specOp.Method, specOp.Path)
		}
		if got.Method != strings.ToLower(specOp.Method) || got.Path != specOp.Path || got.Summary != specOp.Summary {
			t.Fatalf("操作 %s 元数据不匹配: %+v", id, got)
		}
		if !reflect.DeepEqual(got.Tags, specOp.Tags) {
			t.Fatalf("操作 %s Tags 不匹配: %v != %v", id, got.Tags, specOp.Tags)
		}
		wantParams := make([]openapispec.OpenAPIParam, 0, len(specOp.Params))
		for _, p := range specOp.Params {
			if strings.EqualFold(p.In, "header") &&
				(strings.EqualFold(p.Name, "authorization") || strings.EqualFold(p.Name, "x-csrf-token")) {
				continue
			}
			wantParams = append(wantParams, p)
		}
		if !reflect.DeepEqual(got.Params, wantParams) {
			t.Fatalf("操作 %s Params 不匹配（应仅剔除保留 header）: %+v != %+v", id, got.Params, wantParams)
		}
		if !reflect.DeepEqual(got.Body, specOp.Body) {
			t.Fatalf("操作 %s Body 不匹配: %+v != %+v", id, got.Body, specOp.Body)
		}
		if got.Group == "" {
			t.Fatalf("操作 %s 缺少分组", id)
		}
	}
	for _, op := range cat.Ops {
		if strings.HasPrefix(op.Path, "/admin/assistant/") {
			t.Fatalf("目录不应包含 /admin/assistant/ 操作: %s", op.Path)
		}
		for _, p := range op.Params {
			if strings.EqualFold(p.In, "header") &&
				(strings.EqualFold(p.Name, "authorization") || strings.EqualFold(p.Name, "x-csrf-token")) {
				t.Fatalf("操作 %s 的 OpMeta.Params 不应保留 header %s", op.ID, p.Name)
			}
		}
		for _, field := range op.SecretFields {
			if strings.EqualFold(field, "authorization") || strings.EqualFold(field, "x-csrf-token") {
				t.Fatalf("操作 %s 的 SecretFields 不应保留保留 header %q", op.ID, field)
			}
		}
	}
	t.Logf("目录操作数=%d，排除清单=%d 项，规格中保留 header 出现=%d，快照 hash=%s",
		len(cat.Ops), len(catalogTestExcludedKeys), reservedHeaderCount, cat.SpecHash)
}

func TestCatalogGroupingDeterministicAndCapped(t *testing.T) {
	cat, spec := catalogBuild(t)

	base := make(map[string][]string)
	for _, op := range cat.Ops {
		base[catalogBaseGroup(op.Path)] = append(base[catalogBaseGroup(op.Path)], op.ID)
	}
	baseNames := make([]string, 0, len(base))
	for name := range base {
		baseNames = append(baseNames, name)
	}
	sort.Strings(baseNames)

	expected := make(map[string][]string)
	splitBase := 0
	for _, name := range baseNames {
		ids := append([]string(nil), base[name]...)
		sort.Strings(ids)
		if len(ids) > 12 {
			splitBase++
		}
		for start := 0; start < len(ids); start += 12 {
			end := min(start+12, len(ids))
			groupName := name
			if start > 0 {
				groupName = name + "_" + strconv.Itoa(start/12+1)
			}
			expected[groupName] = ids[start:end]
		}
	}
	if splitBase == 0 {
		t.Fatalf("规格中不存在超过 12 个操作的基础分组，无法验证切块规则")
	}

	got := make(map[string][]string, len(cat.Groups))
	lastName := ""
	for _, g := range cat.Groups {
		if g.Name <= lastName {
			t.Fatalf("分组未按名称升序排列: %q 在 %q 之后", g.Name, lastName)
		}
		lastName = g.Name
		if len(g.Tools) == 0 || len(g.Tools) > 12 {
			t.Fatalf("分组 %s 操作数 %d 不在 1..12", g.Name, len(g.Tools))
		}
		ids := make([]string, 0, len(g.Tools))
		for i, tool := range g.Tools {
			if i > 0 && tool.ID <= g.Tools[i-1].ID {
				t.Fatalf("分组 %s 内操作未按 ID 升序排列", g.Name)
			}
			if tool.Group != g.Name {
				t.Fatalf("操作 %s 的 Group=%q，所在分组=%q", tool.ID, tool.Group, g.Name)
			}
			meta, ok := cat.Ops[tool.ID]
			if !ok || !reflect.DeepEqual(meta, tool) {
				t.Fatalf("操作 %s 的分组内元数据与 Catalog.Ops 不一致", tool.ID)
			}
			ids = append(ids, tool.ID)
		}
		got[g.Name] = ids
	}
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("分组结果与确定性规则不一致\n实际: %v\n期望: %v", got, expected)
	}

	// 同输入重复构建必须得到相同分组与操作。
	cat2, err := assistant.BuildCatalog(spec)
	if err != nil {
		t.Fatalf("第二次构建工具目录失败: %v", err)
	}
	if !reflect.DeepEqual(cat2.Groups, cat.Groups) || !reflect.DeepEqual(cat2.Ops, cat.Ops) {
		t.Fatalf("重复构建的分组/操作不稳定")
	}

	maxLen := 0
	for _, g := range cat.Groups {
		maxLen = max(maxLen, len(g.Tools))
	}
	t.Logf("基础分组=%d，切块基础分组=%d，最终分组=%d，最大组=%d", len(baseNames), splitBase, len(cat.Groups), maxLen)
}

func TestCatalogToolNamesValidAndStable(t *testing.T) {
	cat, _ := catalogBuild(t)
	pattern := regexp.MustCompile(`^aigate_[a-z0-9_]+$`)
	seen := make(map[string]string, len(cat.Groups))
	for _, g := range cat.Groups {
		name := cat.ToolName(g.Name)
		if len(name) > 64 {
			t.Fatalf("分组 %s 工具名 %q 超过 64 字节", g.Name, name)
		}
		if !pattern.MatchString(name) {
			t.Fatalf("分组 %s 工具名 %q 不符合 ^aigate_[a-z0-9_]+$", g.Name, name)
		}
		if prev, dup := seen[name]; dup {
			t.Fatalf("工具名重名: %q 同时对应分组 %s 与 %s", name, prev, g.Name)
		}
		seen[name] = g.Name
	}

	cases := map[string]string{
		"billing-calendar": "aigate_billing_calendar",
		"Keys":             "aigate_keys",
		"a.b/c":            "aigate_a_b_c",
	}
	for input, want := range cases {
		if got := cat.ToolName(input); got != want {
			t.Fatalf("ToolName(%q) = %q，期望 %q", input, got, want)
		}
	}

	long1 := strings.Repeat("a", 80) + "1"
	long2 := strings.Repeat("a", 80) + "2"
	name1, name2 := cat.ToolName(long1), cat.ToolName(long2)
	for _, name := range []string{name1, name2} {
		if len(name) > 64 || !pattern.MatchString(name) {
			t.Fatalf("超长分组名工具名不合法: %q", name)
		}
	}
	if name1 == name2 {
		t.Fatalf("不同超长分组名截断后重名: %q", name1)
	}
	if cat.ToolName(long1) != name1 {
		t.Fatalf("ToolName 不是确定性纯函数")
	}
}

// catalogLineParamSection 从操作行中截取指定命名空间段（path/query/header/body）。
func catalogLineParamSection(line, label string) string {
	for _, seg := range strings.Split(line, "；") {
		if strings.HasPrefix(seg, label+": ") {
			return strings.TrimPrefix(seg, label+": ")
		}
	}
	return ""
}

// catalogNameByte 判断字节是否属于参数名/属性名字符集。
func catalogNameByte(c byte) bool {
	return c == '_' || c == '-' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// catalogHasToken 在 text 中查找 token 且要求起始位置处于名称边界（前一字节不是名称字符）。
func catalogHasToken(text, token string) bool {
	if token == "" {
		return false
	}
	for start := 0; start < len(text); {
		idx := strings.Index(text[start:], token)
		if idx < 0 {
			return false
		}
		pos := start + idx
		if pos == 0 || !catalogNameByte(text[pos-1]) {
			return true
		}
		start = pos + 1
	}
	return false
}

// catalogFindOpLine 获取描述中以操作 ID 开头的行。
func catalogFindOpLine(description, opID string) (string, bool) {
	for _, line := range strings.Split(description, "\n") {
		if strings.HasPrefix(line, opID+" ") {
			return line, true
		}
	}
	return "", false
}

var catalogPathParamPattern = regexp.MustCompile(`\{([^}]+)\}`)

func TestCatalogDescriptionsCoverOperationsAndParams(t *testing.T) {
	cat, _ := catalogBuild(t)

	totalBytes := 0
	pathParamTotal := 0
	bodyOps := 0
	for _, g := range cat.Groups {
		description := cat.GroupDescription(g)
		if len(description) > 8<<10 {
			t.Fatalf("分组 %s 描述 %d 字节超过单组 8 KiB 预算", g.Name, len(description))
		}
		totalBytes += len(description)
		lower := strings.ToLower(description)
		if strings.Contains(lower, "authorization") || strings.Contains(lower, "x-csrf-token") {
			t.Fatalf("分组 %s 描述不应出现保留 header 参数", g.Name)
		}
		for _, op := range g.Tools {
			line, ok := catalogFindOpLine(description, op.ID)
			if !ok {
				t.Fatalf("分组 %s 描述缺少操作 %s 的行", g.Name, op.ID)
			}
			if !strings.Contains(line, strings.ToUpper(op.Method)+" "+op.Path) {
				t.Fatalf("操作 %s 行缺少方法与路径: %s", op.ID, line)
			}
			if op.Summary != "" && !strings.Contains(line, strings.Join(strings.Fields(op.Summary), " ")) {
				t.Fatalf("操作 %s 行缺少摘要: %s", op.ID, line)
			}

			pathSection := catalogLineParamSection(line, "path")
			for _, match := range catalogPathParamPattern.FindAllStringSubmatch(op.Path, -1) {
				pathParamTotal++
				if !catalogHasToken(pathSection, match[1]+"(") {
					t.Fatalf("操作 %s 的路径参数 %s 未出现在描述 path 段: %s", op.ID, match[1], line)
				}
			}

			for _, p := range op.Params {
				in := strings.ToLower(p.In)
				section := catalogLineParamSection(line, in)
				if in == "header" && (strings.EqualFold(p.Name, "authorization") || strings.EqualFold(p.Name, "x-csrf-token")) {
					t.Fatalf("操作 %s 的 OpMeta.Params 不应保留 header %s", op.ID, p.Name)
				}
				typ := p.Type
				if typ == "" {
					typ = "string"
				}
				token := p.Name + "(" + typ
				if p.Required || in == "path" {
					token += ",必填"
				}
				token += ")"
				if !catalogHasToken(section, token) {
					t.Fatalf("操作 %s 描述缺少参数 %s（段 %s）: %s", op.ID, token, in, line)
				}
			}

			if op.Body != nil {
				bodyOps++
				body := catalogLineParamSection(line, "body")
				if !strings.HasPrefix(body, "required=[") {
					t.Fatalf("操作 %s 的 body 段缺少 required=[ : %s", op.ID, line)
				}
				rest := strings.TrimPrefix(body, "required=[")
				end := strings.Index(rest, "] properties=[")
				if end < 0 {
					t.Fatalf("操作 %s 的 body 段缺少 ] properties=[ : %s", op.ID, line)
				}
				var requiredGot []string
				if raw := rest[:end]; raw != "" {
					requiredGot = strings.Split(raw, ", ")
				}
				requiredWant := append([]string(nil), op.Body.Required...)
				sort.Strings(requiredWant)
				if len(requiredGot) != len(requiredWant) {
					t.Fatalf("操作 %s body required 列表 %v，期望 %v", op.ID, requiredGot, requiredWant)
				}
				for i := range requiredWant {
					if requiredGot[i] != requiredWant[i] {
						t.Fatalf("操作 %s body required 列表 %v，期望 %v", op.ID, requiredGot, requiredWant)
					}
				}
				requiredSet := make(map[string]bool, len(requiredWant))
				for _, name := range requiredWant {
					requiredSet[name] = true
				}
				for _, prop := range op.Body.Properties {
					typ := op.Body.PropertyTypes[prop]
					if typ == "" {
						typ = "string"
					}
					token := prop + "(" + typ
					if requiredSet[prop] {
						token += ",必填"
					}
					token += ")"
					if !catalogHasToken(body, token) {
						t.Fatalf("操作 %s body 描述缺少属性 %s: %s", op.ID, token, line)
					}
				}
			}
		}
	}
	if totalBytes > 40<<10 {
		t.Fatalf("全部工具描述共 %d 字节，超过 40 KiB 预算", totalBytes)
	}
	if pathParamTotal == 0 {
		t.Fatalf("未在目录路径中发现任何 {params} 占位符")
	}
	if bodyOps == 0 {
		t.Fatalf("未发现任何带 body 的目录操作")
	}

	// 验证 $ref 展开后的 body 字段名进入描述（POST /admin/users 的密码字段）。
	usersOp, ok := catalogByKey(t, cat)["post /admin/users"]
	if !ok {
		t.Fatalf("目录缺少 POST /admin/users")
	}
	if usersOp.Body == nil {
		t.Fatalf("POST /admin/users 应带 body")
	}
	if !catalogHasToken(catalogLineParamSection(findGroupDesc(t, cat, usersOp.Group), "body"), "password(string") {
		var line string
		for _, g := range cat.Groups {
			if g.Name == usersOp.Group {
				line, _ = catalogFindOpLine(cat.GroupDescription(g), usersOp.ID)
			}
		}
		t.Fatalf("POST /admin/users 描述缺少 $ref 展开的 password 字段: %s", line)
	}
	t.Logf("描述总字节=%d（预算 %d），路径参数占位符=%d，body 操作=%d",
		totalBytes, 40<<10, pathParamTotal, bodyOps)
}

// findGroupDesc 返回指定分组的描述文本（不存在时测试失败）。
func findGroupDesc(t *testing.T, cat *assistant.Catalog, groupName string) string {
	t.Helper()
	for _, g := range cat.Groups {
		if g.Name == groupName {
			return cat.GroupDescription(g)
		}
	}
	t.Fatalf("目录缺少分组 %s", groupName)
	return ""
}

func TestCatalogDescriptionSyntheticReservedHeadersAndInference(t *testing.T) {
	const specYAML = `openapi: 3.0.3
info:
  title: demo
  version: "1"
paths:
  /admin/demo/{item_id}:
    post:
      tags: [admin]
      summary: 演示接口
      parameters:
        - name: Authorization
          in: header
          required: true
          schema:
            type: string
        - name: X-CSRF-Token
          in: header
          required: true
          schema:
            type: string
        - name: filter
          in: query
          required: false
          schema:
            type: string
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name:
                  type: string
                token:
                  type: string
      responses:
        '200':
          description: ok
`
	spec, err := openapispec.ParseOpenAPISpec([]byte(specYAML), true)
	if err != nil {
		t.Fatalf("解析合成规格失败: %v", err)
	}
	cat, err := assistant.BuildCatalog(spec)
	if err != nil {
		t.Fatalf("构建合成目录失败: %v", err)
	}
	op, ok := cat.Ops["post_admin_demo_item_id"]
	if !ok {
		t.Fatalf("合成目录缺少操作 post_admin_demo_item_id，现有: %v", cat.Ops)
	}
	if op.Group != "demo" {
		t.Fatalf("合成操作分组 = %q，期望 demo", op.Group)
	}
	desc := findGroupDesc(t, cat, "demo")
	line, ok := catalogFindOpLine(desc, "post_admin_demo_item_id")
	if !ok {
		t.Fatalf("合成描述缺少操作行: %s", desc)
	}
	lower := strings.ToLower(desc)
	if strings.Contains(lower, "authorization") || strings.Contains(lower, "x-csrf-token") {
		t.Fatalf("合成描述不应包含保留 header: %s", desc)
	}
	if !catalogHasToken(catalogLineParamSection(line, "path"), "item_id(integer,必填)") {
		t.Fatalf("推断的路径参数 item_id 未出现在 path 段: %s", line)
	}
	if !catalogHasToken(catalogLineParamSection(line, "query"), "filter(string)") {
		t.Fatalf("可选 query 参数未出现在 query 段: %s", line)
	}
	if got := catalogLineParamSection(line, "header"); got != "" {
		t.Fatalf("剔除保留 header 后不应有 header 段: %q", got)
	}
	body := catalogLineParamSection(line, "body")
	if body != "required=[name] properties=[name(string,必填), token(string)]" {
		t.Fatalf("合成 body 段 = %q", body)
	}
	for _, p := range op.Params {
		if strings.EqualFold(p.In, "header") &&
			(strings.EqualFold(p.Name, "authorization") || strings.EqualFold(p.Name, "x-csrf-token")) {
			t.Fatalf("OpMeta.Params 不应保留 header %s", p.Name)
		}
	}
	if want := []string{"token"}; !equalStrings(op.SecretFields, want) {
		t.Fatalf("SecretFields = %v，期望 %v", op.SecretFields, want)
	}
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestCatalogDescriptionBudgetFailClosed(t *testing.T) {
	if _, err := assistant.BuildCatalog(nil); err == nil {
		t.Fatalf("BuildCatalog(nil) 应返回错误")
	}

	single := &openapispec.OpenAPISpec{
		Hash: "h",
		Operations: []openapispec.OpenAPIOperation{{
			ID:      "get_admin_demo_id",
			Method:  "get",
			Path:    "/admin/demo/{id}",
			Tags:    []string{"admin"},
			Summary: strings.Repeat("a", 9<<10),
			Params:  []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
		}},
	}
	cat, err := assistant.BuildCatalog(single)
	if err == nil {
		t.Fatalf("单组描述超过 8 KiB 应返回错误而不是截断")
	}
	if cat != nil {
		t.Fatalf("超预算时不应返回部分目录")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "budget") {
		t.Fatalf("单组超预算错误信息应说明预算: %v", err)
	}

	ops := make([]openapispec.OpenAPIOperation, 0, 7)
	for i := 0; i < 7; i++ {
		ops = append(ops, openapispec.OpenAPIOperation{
			ID:      fmt.Sprintf("get_admin_g%d_x", i),
			Method:  "get",
			Path:    fmt.Sprintf("/admin/g%d/x", i),
			Tags:    []string{"admin"},
			Summary: strings.Repeat("b", 6<<10),
		})
	}
	total := &openapispec.OpenAPISpec{Hash: "h", Operations: ops}
	cat, err = assistant.BuildCatalog(total)
	if err == nil {
		t.Fatalf("整包描述超过 40 KiB 应返回错误而不是截断")
	}
	if cat != nil {
		t.Fatalf("整包超预算时不应返回部分目录")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "budget") {
		t.Fatalf("整包超预算错误信息应说明预算: %v", err)
	}
}

func TestCatalogClassificationTables(t *testing.T) {
	// 设计锁定的清单（长度同时锁定）。
	readOnlyPosts := []string{
		"/admin/provider-models/{id}/connectivity",
		"/admin/provider-models/discover",
		"/admin/provider-models/probe-protocols",
		"/admin/service-models/{id}/preview",
		"/admin/settings/agent-identify-test",
		"/admin/settings/test-email",
		"/admin/mcp/servers/test",
		"/admin/mcp/servers/{id}/test",
		"/admin/agents/discover",
		"/admin/guardrails/{id}/test",
	}
	sensitiveReads := []string{
		"get /admin/request-logs",
		"get /admin/request-logs/{id}",
		"get /admin/settings/agent-ua-samples",
	}
	selfCredentials := []string{
		"put /api/user/password",
		"post /api/user/token",
	}
	fileOutputs := []string{
		"get /admin/usage/export",
		"get /admin/audit-logs/export",
		"get /admin/finops/showback",
	}
	if len(readOnlyPosts) != 10 || len(sensitiveReads) != 3 || len(selfCredentials) != 2 || len(fileOutputs) != 3 {
		t.Fatalf("分类清单长度与设计不一致")
	}

	cat, _ := catalogBuild(t)
	byKey := catalogByKey(t, cat)
	for _, path := range readOnlyPosts {
		op, ok := byKey["post "+path]
		if !ok {
			t.Fatalf("目录缺少只读 POST %s", path)
		}
		if !op.ReadOnly || op.SensitiveRead || op.SelfCredential {
			t.Fatalf("只读 POST %s 分类错误: %+v", path, op)
		}
	}
	for _, key := range sensitiveReads {
		op, ok := byKey[key]
		if !ok {
			t.Fatalf("目录缺少敏感读 %s", key)
		}
		if !op.ReadOnly || !op.SensitiveRead {
			t.Fatalf("敏感读 %s 分类错误: %+v", key, op)
		}
	}
	for _, key := range selfCredentials {
		op, ok := byKey[key]
		if !ok {
			t.Fatalf("目录缺少自身凭据操作 %s", key)
		}
		if !op.SelfCredential || op.ReadOnly {
			t.Fatalf("自身凭据 %s 分类错误: %+v", key, op)
		}
	}
	for _, key := range fileOutputs {
		op, ok := byKey[key]
		if !ok {
			t.Fatalf("目录缺少文件输出操作 %s", key)
		}
		if !op.FileOutput || !op.ReadOnly {
			t.Fatalf("文件输出 %s 分类错误: %+v", key, op)
		}
	}

	gets, readOnly, sensitive, self, files := 0, 0, 0, 0, 0
	readOnlyPostSet := make(map[string]bool, len(readOnlyPosts))
	for _, path := range readOnlyPosts {
		readOnlyPostSet[path] = true
	}
	for _, op := range cat.Ops {
		method := strings.ToLower(op.Method)
		if method == "get" {
			gets++
			if !op.ReadOnly {
				t.Fatalf("GET 操作 %s %s 应标记只读", op.Method, op.Path)
			}
		}
		if op.ReadOnly {
			readOnly++
			if method != "get" && !(method == "post" && readOnlyPostSet[op.Path]) {
				t.Fatalf("非 GET/白名单操作 %s %s 不应标记只读", op.Method, op.Path)
			}
		}
		if op.SensitiveRead {
			sensitive++
		}
		if op.SelfCredential {
			self++
		}
		if op.FileOutput {
			files++
		}
	}
	if readOnly != gets+len(readOnlyPosts) {
		t.Fatalf("只读数 = %d，期望 GET(%d) + 白名单(%d)", readOnly, gets, len(readOnlyPosts))
	}
	if sensitive != len(sensitiveReads) {
		t.Fatalf("敏感读数 = %d，期望 %d", sensitive, len(sensitiveReads))
	}
	if self != len(selfCredentials) {
		t.Fatalf("自身凭据数 = %d，期望 %d", self, len(selfCredentials))
	}
	if files != len(fileOutputs) {
		t.Fatalf("文件输出数 = %d，期望 %d", files, len(fileOutputs))
	}
	t.Logf("分类计数: GET=%d 只读=%d 敏感读=%d 自身凭据=%d 文件输出=%d", gets, readOnly, sensitive, self, files)
}

func TestCatalogSecretFieldsMatchSanitizerRules(t *testing.T) {
	cat, _ := catalogBuild(t)
	for id, op := range cat.Ops {
		want := make(map[string]bool)
		for _, p := range op.Params {
			if p.Name != "" && assistant.IsSecretField(p.Name) {
				want[p.Name] = true
			}
		}
		if op.Body != nil {
			for _, name := range op.Body.Properties {
				if name == "" {
					continue
				}
				if assistant.IsSecretField(name) {
					want[name] = true
				}
				for _, path := range catalogTestNestedSecretPaths(name) {
					if assistant.IsSecretField(path) {
						want[path] = true
					}
				}
			}
		}
		if len(op.SecretFields) != len(want) {
			t.Fatalf("操作 %s SecretFields=%v，期望集合 %v", id, op.SecretFields, want)
		}
		for i, name := range op.SecretFields {
			if !want[name] {
				t.Fatalf("操作 %s SecretFields 含多余字段 %q", id, name)
			}
			if !assistant.IsSecretField(name) {
				t.Fatalf("操作 %s SecretFields 字段 %q 不满足 IsSecretField", id, name)
			}
			if i > 0 && name <= op.SecretFields[i-1] {
				t.Fatalf("操作 %s SecretFields 未按名称升序去重: %v", id, op.SecretFields)
			}
		}
	}
	password, ok := catalogByKey(t, cat)["put /api/user/password"]
	if !ok {
		t.Fatalf("目录缺少 PUT /api/user/password")
	}
	if !equalStrings(password.SecretFields, []string{"current_password", "new_password"}) {
		t.Fatalf("PUT /api/user/password SecretFields=%v", password.SecretFields)
	}
	settings, ok := catalogByKey(t, cat)["put /admin/settings"]
	if !ok {
		t.Fatalf("目录缺少 PUT /admin/settings")
	}
	if catalogSliceContains(settings.SecretFields, "smtp_password") {
		t.Fatalf("PUT /admin/settings SecretFields=%v 不应含 smtp_password（SMTP 配置已迁至 YAML）", settings.SecretFields)
	}
	for _, key := range []string{"post /admin/credentials", "put /admin/credentials/{id}"} {
		op, ok := catalogByKey(t, cat)[key]
		if !ok {
			t.Fatalf("目录缺少 %s", key)
		}
		if !catalogSliceContains(op.SecretFields, "secrets[].value") {
			t.Fatalf("%s SecretFields=%v 应含 secrets[].value", key, op.SecretFields)
		}
		if !assistant.IsSecretField("secrets[].value") {
			t.Fatalf("IsSecretField(secrets[].value) 应为真")
		}
	}

	// 凭据/密钥类字段不因非秘密名称被误报（如 prompt_tokens）。
	for _, op := range cat.Ops {
		for _, name := range op.SecretFields {
			if name == "prompt_tokens" || name == "max_tokens" || name == "api_key_prefix" {
				t.Fatalf("操作 %s 不应把非秘密字段 %q 列为 SecretFields", op.ID, name)
			}
		}
	}
}

// catalogTestNestedSecretPaths 镜像设计中的嵌套秘密路径规则，用于校验 SecretFields 的展开结果。
func catalogTestNestedSecretPaths(property string) []string {
	switch strings.ToLower(property) {
	case "secrets":
		return []string{"secrets[].value"}
	case "credentials":
		return []string{"credentials[].secrets[].value"}
	}
	return nil
}

func catalogSliceContains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}
