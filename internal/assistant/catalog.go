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

package assistant

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/tencentcloud/aigate/internal/openapispec"
)

// 工具目录分组与描述预算上限：超限直接报错，不做静默截断。
const (
	maxToolsPerGroup          = 12
	maxGroupDescriptionBytes  = 8 << 10  // 单组工具描述上限
	maxTotalDescriptionBytes  = 40 << 10 // 整包工具描述上限
	toolNamePrefix            = "aigate_"
	maxToolNameLen            = 64
	adminRootGroup            = "admin_root"
	catalogParamRequiredLabel = ",必填"
)

// errCatalogBudgetExceeded 是工具描述超出预算的哨兵错误。
var errCatalogBudgetExceeded = errors.New("assistant tool description budget exceeded")

// catalogExcludedOperations 是固定排除集（方法 + 路径）：会话登录/登出、OIDC 登录路由、导入接口不进目录。
var catalogExcludedOperations = [...]struct{ method, path string }{
	{method: "post", path: "/api/auth/login"},
	{method: "post", path: "/api/auth/logout"},
	{method: "get", path: "/api/auth/providers"},
	{method: "get", path: "/api/auth/oidc/start"},
	{method: "get", path: "/api/auth/oidc/callback"},
	{method: "post", path: "/admin/import"},
}

// catalogExcludedPathPrefix 是固定排除的路径前缀：助手自身的接口不得被助手调用。
const catalogExcludedPathPrefix = "/admin/assistant/"

// catalogReadOnlyPostWhitelist 是与 withoutAudit 对齐的只读 POST 白名单（键为 "方法 路径"）。
var catalogReadOnlyPostWhitelist = map[string]struct{}{
	"post /admin/provider-models/{id}/connectivity": {},
	"post /admin/provider-models/discover":          {},
	"post /admin/provider-models/probe-protocols":   {},
	"post /admin/service-models/{id}/preview":       {},
	"post /admin/settings/agent-identify-test":      {},
	"post /admin/settings/test-email":               {},
	"post /admin/mcp/servers/test":                  {},
	"post /admin/mcp/servers/{id}/test":             {},
	"post /admin/agents/discover":                   {},
	"post /admin/guardrails/{id}/test":              {},
}

// catalogSensitiveReads 是敏感读操作：与写操作一样进入审批链。
var catalogSensitiveReads = map[string]struct{}{
	"get /admin/request-logs":              {},
	"get /admin/request-logs/{id}":         {},
	"get /admin/settings/agent-ua-samples": {},
}

// catalogSelfCredentialOps 是自身凭据操作：始终人工确认，不自动放行。
var catalogSelfCredentialOps = map[string]struct{}{
	"put /api/user/password": {},
	"post /api/user/token":   {},
}

// catalogFileOutputOps 是可能返回 CSV 附件的操作（快照中声明了 text/csv 响应）。
// openapispec.OpenAPIOperation 不暴露响应声明，故以显式表锁定，由 snapshot_test.go 与快照校验一致。
var catalogFileOutputOps = map[string]struct{}{
	"get /admin/usage/export":      {},
	"get /admin/audit-logs/export": {},
	"get /admin/finops/showback":   {},
}

// catalogReservedHeaderParams 是不由模型提供、从工具描述中剔除的保留 header（大小写不敏感）。
var catalogReservedHeaderParams = map[string]struct{}{
	"authorization": {},
	"x-csrf-token":  {},
}

// OpMeta 是操作在工具目录中的元数据快照；参数与 body 结构与 OpenAPI 解析结果一致。
type OpMeta struct {
	ID, Method, Path, Summary string
	Tags                      []string
	Params                    []openapispec.OpenAPIParam
	Body                      *openapispec.OpenAPIBody
	ReadOnly                  bool
	SensitiveRead             bool
	FileOutput                bool
	SelfCredential            bool
	SecretFields              []string
	Group                     string
}

// Group 是一组共享同一个工具名的操作集合；Tools 按操作 ID 升序排列。
type Group struct {
	Name  string
	Tools []OpMeta
}

// Catalog 是按分组组织的不可变操作目录；Ops 按操作 ID 索引。
type Catalog struct {
	Groups   []Group
	Ops      map[string]OpMeta
	SpecHash string
}

// catalogOpKey 统一（方法, 路径）分类键：方法小写。
func catalogOpKey(method, path string) string {
	return strings.ToLower(method) + " " + path
}

// catalogExcluded 判定操作是否命中固定排除集（方法+路径，或 /admin/assistant/ 前缀）。
func catalogExcluded(method, path string) bool {
	key := catalogOpKey(method, path)
	for _, excluded := range catalogExcludedOperations {
		if key == catalogOpKey(excluded.method, excluded.path) {
			return true
		}
	}
	return path == strings.TrimSuffix(catalogExcludedPathPrefix, "/") ||
		strings.HasPrefix(path, catalogExcludedPathPrefix)
}

// catalogSelected 判定操作是否进入工具目录：首标签 admin/user 且不在排除集。
func catalogSelected(op openapispec.OpenAPIOperation) bool {
	if op.Skipped != "" || len(op.Tags) == 0 {
		return false
	}
	if op.Tags[0] != "admin" && op.Tags[0] != "user" {
		return false
	}
	return !catalogExcluded(op.Method, op.Path)
}

// catalogGroupName 按路径段确定基础分组：/admin/<seg>、/api/user/<seg>，其余归 admin_root。
func catalogGroupName(path string) string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	if len(segments) >= 2 && segments[0] == "admin" && segments[1] != "" {
		return segments[1]
	}
	if len(segments) >= 3 && segments[0] == "api" && segments[1] == "user" && segments[2] != "" {
		return segments[2]
	}
	return adminRootGroup
}

// catalogNestedSecretPaths 返回顶层 body 属性隐含的嵌套秘密路径（与 IsSecretField 路径规则一致）。
// 解析器只暴露顶层属性名，故按已知字段名展开 secrets[].value 与 credentials[].secrets[].value。
func catalogNestedSecretPaths(property string) []string {
	switch strings.ToLower(property) {
	case "secrets":
		return []string{"secrets[].value"}
	case "credentials":
		return []string{"credentials[].secrets[].value"}
	}
	return nil
}

// catalogSecretFields 对操作参数名、body 顶层属性名及其隐含嵌套秘密路径求交 IsSecretField，返回升序去重清单。
func catalogSecretFields(params []openapispec.OpenAPIParam, body *openapispec.OpenAPIBody) []string {
	set := make(map[string]struct{})
	for _, p := range params {
		if p.Name != "" && IsSecretField(p.Name) {
			set[p.Name] = struct{}{}
		}
	}
	if body != nil {
		for _, name := range body.Properties {
			if name == "" {
				continue
			}
			if IsSecretField(name) {
				set[name] = struct{}{}
			}
			for _, path := range catalogNestedSecretPaths(name) {
				if IsSecretField(path) {
					set[path] = struct{}{}
				}
			}
		}
	}
	if len(set) == 0 {
		return nil
	}
	fields := make([]string, 0, len(set))
	for name := range set {
		fields = append(fields, name)
	}
	sort.Strings(fields)
	return fields
}

// catalogModelFacingParams 返回剔除保留 header 参数后的参数清单；保留原顺序与切片语义。
func catalogModelFacingParams(params []openapispec.OpenAPIParam) []openapispec.OpenAPIParam {
	filtered := slices.Clone(params)
	return slices.DeleteFunc(filtered, func(p openapispec.OpenAPIParam) bool {
		return strings.EqualFold(p.In, "header") && catalogIsReservedHeader(p.Name)
	})
}

// catalogOpMeta 把解析后的操作转换为目录元数据（深拷贝切片/映射，不共享可写引用）。
func catalogOpMeta(op openapispec.OpenAPIOperation) OpMeta {
	method := strings.ToLower(op.Method)
	meta := OpMeta{
		ID:       op.ID,
		Method:   method,
		Path:     op.Path,
		Summary:  op.Summary,
		Tags:     slices.Clone(op.Tags),
		Params:   catalogModelFacingParams(op.Params),
		Group:    catalogGroupName(op.Path),
		ReadOnly: method == "get",
	}
	if op.Body != nil {
		meta.Body = &openapispec.OpenAPIBody{
			Required:      slices.Clone(op.Body.Required),
			Properties:    slices.Clone(op.Body.Properties),
			PropertyTypes: maps.Clone(op.Body.PropertyTypes),
		}
	}
	key := catalogOpKey(method, op.Path)
	if _, ok := catalogReadOnlyPostWhitelist[key]; ok {
		meta.ReadOnly = true
	}
	if _, ok := catalogSensitiveReads[key]; ok {
		meta.SensitiveRead = true
	}
	if _, ok := catalogSelfCredentialOps[key]; ok {
		meta.SelfCredential = true
	}
	if _, ok := catalogFileOutputOps[key]; ok {
		meta.FileOutput = true
	}
	meta.SecretFields = catalogSecretFields(meta.Params, op.Body)
	return meta
}

// catalogSlug 把分组名规范化为工具名 slug：仅保留 [a-z0-9_]，其余字符替换为下划线。
func catalogSlug(group string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(group) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('_')
	}
	return strings.Trim(b.String(), "_")
}

// catalogToolName 生成确定性工具名 aigate_<slug>：截断时追加分组名哈希以保持可区分。
func catalogToolName(group string) string {
	slug := catalogSlug(group)
	if slug == "" {
		slug = "group"
	}
	if maxSlug := maxToolNameLen - len(toolNamePrefix); len(slug) > maxSlug {
		sum := sha256.Sum256([]byte(group))
		suffix := "_" + hex.EncodeToString(sum[:3])
		limit := maxSlug - len(suffix)
		if limit < 1 {
			limit = 1
		}
		slug = strings.TrimRight(slug[:limit], "_")
		if slug == "" {
			slug = "group"
		}
		slug += suffix
	}
	return toolNamePrefix + slug
}

// ToolName 返回分组对应的工具名：aigate_<slug>，仅 [a-z0-9_]，长度 ≤ 64。
func (c *Catalog) ToolName(group string) string {
	return catalogToolName(group)
}

// catalogUniqueGroupName 为切块分组选名：候选名或工具名已被占用时追加确定性数字后缀。
func catalogUniqueGroupName(base, suffix string, usedNames, usedToolNames map[string]struct{}) string {
	candidate := base + suffix
	if _, ok := usedNames[candidate]; !ok {
		if _, ok := usedToolNames[catalogToolName(candidate)]; !ok {
			return candidate
		}
	}
	for n := 2; ; n++ {
		candidate = base + suffix + "_" + strconv.Itoa(n)
		if _, ok := usedNames[candidate]; ok {
			continue
		}
		if _, ok := usedToolNames[catalogToolName(candidate)]; ok {
			continue
		}
		return candidate
	}
}

// BuildCatalog 从解析后的 OpenAPI 快照构建工具目录：筛选、分组、分类并校验描述预算。
// 任一分组描述超过单组上限或整包超过总上限时返回错误，不返回部分目录也不截断。
func BuildCatalog(spec *openapispec.OpenAPISpec) (*Catalog, error) {
	if spec == nil {
		return nil, errors.New("assistant tool catalog: openapi spec is nil")
	}
	buckets := make(map[string][]OpMeta)
	seenIDs := make(map[string]struct{})
	for _, op := range spec.Operations {
		if !catalogSelected(op) {
			continue
		}
		if op.ID == "" {
			return nil, fmt.Errorf("assistant tool catalog: operation %s %s has no id", op.Method, op.Path)
		}
		if _, dup := seenIDs[op.ID]; dup {
			return nil, fmt.Errorf("assistant tool catalog: duplicate operation id %q", op.ID)
		}
		seenIDs[op.ID] = struct{}{}
		meta := catalogOpMeta(op)
		buckets[meta.Group] = append(buckets[meta.Group], meta)
	}
	baseNames := make([]string, 0, len(buckets))
	for name := range buckets {
		baseNames = append(baseNames, name)
	}
	sort.Strings(baseNames)

	usedNames := make(map[string]struct{})
	usedToolNames := make(map[string]struct{})
	groups := make([]Group, 0, len(baseNames))
	for _, base := range baseNames {
		tools := buckets[base]
		sort.Slice(tools, func(i, j int) bool { return tools[i].ID < tools[j].ID })
		for start := 0; start < len(tools); start += maxToolsPerGroup {
			end := min(start+maxToolsPerGroup, len(tools))
			suffix := ""
			if start > 0 {
				suffix = "_" + strconv.Itoa(start/maxToolsPerGroup+1)
			}
			name := catalogUniqueGroupName(base, suffix, usedNames, usedToolNames)
			usedNames[name] = struct{}{}
			usedToolNames[catalogToolName(name)] = struct{}{}
			chunk := slices.Clone(tools[start:end])
			for i := range chunk {
				chunk[i].Group = name
			}
			groups = append(groups, Group{Name: name, Tools: chunk})
		}
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })

	ops := make(map[string]OpMeta, len(seenIDs))
	for _, g := range groups {
		for _, tool := range g.Tools {
			ops[tool.ID] = tool
		}
	}
	cat := &Catalog{Groups: groups, Ops: ops, SpecHash: spec.Hash}
	if err := cat.validateDescriptionBudget(); err != nil {
		return nil, err
	}
	return cat, nil
}

// validateDescriptionBudget 校验单组与整包工具描述字节预算，超限返回错误。
func (c *Catalog) validateDescriptionBudget() error {
	total := 0
	for _, g := range c.Groups {
		size := len(c.GroupDescription(g))
		if size > maxGroupDescriptionBytes {
			return fmt.Errorf("%w: group %q description is %d bytes (limit %d)",
				errCatalogBudgetExceeded, g.Name, size, maxGroupDescriptionBytes)
		}
		total += size
	}
	if total > maxTotalDescriptionBytes {
		return fmt.Errorf("%w: total description is %d bytes (limit %d)",
			errCatalogBudgetExceeded, total, maxTotalDescriptionBytes)
	}
	return nil
}

// GroupDescription 返回分组的工具描述：组头一行，随后每个操作一行参数说明。
func (c *Catalog) GroupDescription(g Group) string {
	var b strings.Builder
	fmt.Fprintf(&b, "组 %s（%d 个操作）\n", g.Name, len(g.Tools))
	for _, op := range g.Tools {
		b.WriteString(catalogOperationLine(op))
		b.WriteByte('\n')
	}
	return b.String()
}

// catalogSingleLine 把摘要折叠为单行，避免破坏“每操作一行”的描述格式。
func catalogSingleLine(summary string) string {
	return strings.Join(strings.Fields(summary), " ")
}

// catalogOperationLine 生成单个操作的描述行：ID 方法 路径 — 摘要；各命名空间参数；body。
func catalogOperationLine(op OpMeta) string {
	var b strings.Builder
	b.WriteString(op.ID)
	b.WriteByte(' ')
	b.WriteString(strings.ToUpper(op.Method))
	b.WriteByte(' ')
	b.WriteString(op.Path)
	if summary := catalogSingleLine(op.Summary); summary != "" {
		b.WriteString(" — ")
		b.WriteString(summary)
	}
	for _, section := range catalogParamSections(op.Params) {
		b.WriteString("；")
		b.WriteString(section.key)
		b.WriteString(": ")
		b.WriteString(strings.Join(section.values, ", "))
	}
	if op.Body != nil {
		b.WriteString("；body: ")
		b.WriteString(catalogBodySegment(op.Body))
	}
	return b.String()
}

type catalogParamSection struct {
	key    string
	values []string
}

// catalogIsReservedHeader 判定 header 参数是否属于保留参数（大小写不敏感）。
func catalogIsReservedHeader(name string) bool {
	_, ok := catalogReservedHeaderParams[strings.ToLower(name)]
	return ok
}

// catalogParamSections 按 path/query/header/其余 顺序渲染参数；剔除保留 header 参数。
func catalogParamSections(params []openapispec.OpenAPIParam) []catalogParamSection {
	sorted := slices.Clone(params)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].In != sorted[j].In {
			return sorted[i].In < sorted[j].In
		}
		return sorted[i].Name < sorted[j].Name
	})
	grouped := make(map[string][]string)
	for _, p := range sorted {
		if p.Name == "" {
			continue
		}
		in := strings.ToLower(p.In)
		if in == "" || in == "body" || in == "formdata" {
			continue
		}
		if in == "header" && catalogIsReservedHeader(p.Name) {
			continue
		}
		typ := p.Type
		if typ == "" {
			typ = "string"
		}
		token := p.Name + "(" + typ
		if p.Required || in == "path" {
			token += catalogParamRequiredLabel
		}
		token += ")"
		grouped[in] = append(grouped[in], token)
	}
	order := []string{"path", "query", "header"}
	seen := make(map[string]bool, len(order))
	sections := make([]catalogParamSection, 0, len(grouped))
	for _, key := range order {
		seen[key] = true
		if values := grouped[key]; len(values) > 0 {
			sections = append(sections, catalogParamSection{key: key, values: values})
		}
	}
	var others []string
	for key := range grouped {
		if !seen[key] {
			others = append(others, key)
		}
	}
	sort.Strings(others)
	for _, key := range others {
		if values := grouped[key]; len(values) > 0 {
			sections = append(sections, catalogParamSection{key: key, values: values})
		}
	}
	return sections
}

// catalogSortedUnique 过滤空串后升序去重，供 body 的 required 与 properties 稳定渲染。
func catalogSortedUnique(names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		if name != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// catalogBodySegment 渲染 body 段：required=[...] properties=[name(type,必填)...]。
func catalogBodySegment(body *openapispec.OpenAPIBody) string {
	required := catalogSortedUnique(body.Required)
	requiredSet := make(map[string]struct{}, len(required))
	for _, name := range required {
		requiredSet[name] = struct{}{}
	}
	properties := catalogSortedUnique(body.Properties)
	items := make([]string, 0, len(properties))
	for _, name := range properties {
		typ := body.PropertyTypes[name]
		if typ == "" {
			typ = "string"
		}
		item := name + "(" + typ
		if _, ok := requiredSet[name]; ok {
			item += catalogParamRequiredLabel
		}
		item += ")"
		items = append(items, item)
	}
	return "required=[" + strings.Join(required, ", ") + "] properties=[" + strings.Join(items, ", ") + "]"
}
