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

// OpenAPI 组工具目录：按 tag 分组、容量驱动确定性拆分、固定形状的输入 schema 与紧凑操作清单。
// 只消费解析快照、不做网络 I/O：服务器级授权在本层裁剪，密钥级授权由调用方现算后
// 经 allowedOps 汇入；空 allowedOps 表示管理面预览、完全不裁剪。
package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// 容量上限（设计 §8 交由施工者按实测确定）：拆完仍超限时整份报错，绝不静默截断。
const (
	maxGroupOperations         = 12
	maxGroupDescriptionBytes   = 8 << 10
	maxServerGroups            = 64
	maxServerDescriptionBudget = 128 << 10 // 超出只告警，不截断
	maxLevel1Subgroups         = 32        // 前 2 段拆分的最大子组数
	maxLevel2Subgroups         = 4         // 前 3 段拆分的最大子组数，超过则定长切块
	chunkOperations            = 12
	tagHashHex                 = 12 // 非 ASCII/含空格 tag 的哈希位数（≥10 hex）
	shortHashHex               = 8
	maxGroupNameLen            = 96
)

var errGroupCapacity = errors.New("openapi group capacity exceeded")

// GroupTool 是一个组工具：Name 为未加前缀的组名，OperationIDs 为该组有序去重的操作枚举。
// 调用方必须把返回内容视为只读快照。
type GroupTool struct {
	Name         string
	Tool         *mcp.Tool
	OperationIDs []string
}

// catalogGroup 是一次分组的内部形态；key 是归一化分组键，label 是原 tag 文本（无 tag 时为路径前缀）。
type catalogGroup struct {
	name       string
	key        string
	label      string
	prefix     string
	tagDerived bool
	ops        []OpenAPIOperation
	ids        []string
	desc       string
}

// BuildGroupTools 从解析快照生成一组组工具；组名与枚举均确定性排序。
func BuildGroupTools(srv *Server, spec *OpenAPISpec) ([]GroupTool, error) {
	groups, err := buildGroupPlan(srv, spec)
	if err != nil {
		return nil, err
	}
	out := make([]GroupTool, 0, len(groups))
	for _, g := range groups {
		// 服务器级白/黑名单的 <group>:<operation> 条目在此裁剪枚举与描述行；
		// 密钥级授权由调用方现算后经 specCatalog 的 allowedOps 汇入同一集合。
		allowed := AllowedOperations(g.name, g.ids, srv, nil)
		if len(allowed) == 0 {
			continue
		}
		g, err = trimGroupOps(g, allowed)
		if err != nil {
			return nil, err
		}
		out = append(out, GroupTool{
			Name:         g.name,
			Tool:         groupTool(g),
			OperationIDs: append([]string(nil), g.ids...),
		})
	}
	return out, nil
}

// PreviewGroups 生成**未经授权裁剪**的完整组计划，供管理面预览列出全量组与 operation。
// 与 BuildGroupTools 共用 buildGroupPlan；本函数只生成全量计划，允许标记由调用方用
// AllowedOperations 现算。调用方必须把返回内容视为只读快照。
func PreviewGroups(srv *Server, spec *OpenAPISpec) ([]GroupTool, error) {
	groups, err := buildGroupPlan(srv, spec)
	if err != nil {
		return nil, err
	}
	out := make([]GroupTool, 0, len(groups))
	for _, g := range groups {
		out = append(out, GroupTool{
			Name:         g.name,
			Tool:         groupTool(g),
			OperationIDs: append([]string(nil), g.ids...),
		})
	}
	return out, nil
}

// specCatalog 生成供 fetchCatalog 消费的本地目录；ttlMS 恒为 0，outcomes 沿用封闭取值。
// allowedOps 为空表示管理面预览、完全不裁剪；非空为已算好的 operation ID 白名单，
// 只裁剪 operation 枚举与描述清单：服务器级授权在本层裁剪，密钥级授权由调用方现算后
// 经 allowedOps 汇入。
func specCatalog(srv *Server, spec *OpenAPISpec, allowedOps []string) catalogEntry {
	groups, err := buildGroupPlan(srv, spec)
	if err != nil {
		return specCatalogFailure(srv, err)
	}
	trim := len(allowedOps) > 0
	allow := stringSet(allowedOps)
	tools := make([]*mcp.Tool, 0, len(groups))
	for _, g := range groups {
		if !trim {
			// 空 allowedOps 表示管理面预览：完全不裁剪（服务器级授权也在本分支跳过）。
			tools = append(tools, groupTool(g))
			continue
		}
		// 枚举与描述行必须按同一授权集合裁剪：服务器级授权先算，再与调用方
		// 现算的 operation 白名单求交。调用方的白名单已含密钥级授权。
		allowed := intersectAllowed(AllowedOperations(g.name, g.ids, srv, nil), allow)
		if len(allowed) == 0 {
			continue
		}
		g, err = trimGroupOps(g, allowed)
		if err != nil {
			return specCatalogFailure(srv, err)
		}
		tools = append(tools, groupTool(g))
	}
	return catalogEntry{tools: tools, outcomes: map[string]string{}, ttlMS: 0}
}

// trimGroupOps 按已算好的 operation 白名单重建组内的操作、枚举与描述行。
func trimGroupOps(g catalogGroup, allowed []string) (catalogGroup, error) {
	keep := stringSet(allowed)
	ops := make([]OpenAPIOperation, 0, len(g.ops))
	for _, op := range g.ops {
		if keep[op.ID] {
			ops = append(ops, op)
		}
	}
	g.ops = ops
	return finalizeGroup(g)
}

// intersectAllowed 保持左侧顺序，与右侧集合求交。
func intersectAllowed(left []string, right map[string]bool) []string {
	out := make([]string, 0, len(left))
	for _, id := range left {
		if right[id] {
			out = append(out, id)
		}
	}
	return out
}

// specCatalogFailure 只回封闭 outcome 与结构化日志，不回显错误链或 spec 内容。
func specCatalogFailure(srv *Server, err error) catalogEntry {
	name, id := "-", uint(0)
	if srv != nil {
		name, id = srv.Name, srv.ID
		if name == "" {
			name = "-"
		}
	}
	slog.Warn("OpenAPI 组工具目录生成失败", "server_id", id, "server_name", name, "error", err)
	return catalogEntry{outcomes: map[string]string{name: catalogOutcome(err)}, ttlMS: 0}
}

// buildGroupPlan 完成归一化 → 初始分组 → 容量拆分 → 名称去重 → 描述与上限校验。
func buildGroupPlan(srv *Server, spec *OpenAPISpec) ([]catalogGroup, error) {
	if srv == nil {
		return nil, errors.New("mcp server is nil")
	}
	if spec == nil {
		return nil, errors.New("openapi spec snapshot is nil")
	}
	ops, err := normalizedOperations(spec)
	if err != nil {
		return nil, fmt.Errorf("normalize openapi operations: %w", err)
	}
	base := make(map[string]*catalogGroup)
	for _, op := range ops {
		key, label, tagDerived := groupKey(op)
		g := base[key]
		if g == nil {
			g = &catalogGroup{name: key, key: key, label: label, tagDerived: tagDerived}
			base[key] = g
		}
		if label < g.label { // 多个原 tag 文本归一化到同一键时取字典序最小者，保证确定性
			g.label = label
		}
		g.ops = append(g.ops, op)
	}
	initial := make([]catalogGroup, 0, len(base))
	for _, key := range sortedGroupKeys(base) {
		initial = append(initial, *base[key])
	}
	groups, err := splitByCapacity(initial)
	if err != nil {
		return nil, err
	}
	groups = resolveGroupNames(groups)
	out := make([]catalogGroup, 0, len(groups))
	for _, g := range groups {
		g, err = finalizeGroup(g)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	if len(out) > maxServerGroups {
		return nil, fmt.Errorf("%w: %d groups exceed %d", errGroupCapacity, len(out), maxServerGroups)
	}
	total := 0
	for _, g := range out {
		total += len([]byte(g.desc))
	}
	if total > maxServerDescriptionBudget {
		slog.Warn("OpenAPI 组工具描述超出总预算", "server_id", srv.ID, "server_name", srv.Name,
			"bytes", total, "limit", maxServerDescriptionBudget)
	}
	return out, nil
}

// normalizedOperations 排序并按 ID 去重；解析期已排除的不支持操作不进枚举。
func normalizedOperations(spec *OpenAPISpec) ([]OpenAPIOperation, error) {
	ops := make([]OpenAPIOperation, 0, len(spec.Operations))
	for _, op := range spec.Operations {
		if op.ID == "" {
			return nil, errors.New("openapi operation id is empty")
		}
		if op.Skipped != "" {
			continue // 不支持操作已在 spec.Skipped 记录原因
		}
		ops = append(ops, op)
	}
	sortedOperations(ops)
	out := ops[:0]
	for i := 0; i < len(ops); {
		j := i + 1
		for j < len(ops) && ops[j].ID == ops[i].ID {
			j++
		}
		out = append(out, ops[i])
		i = j
	}
	return out, nil
}

// sortedOperations 原地按标识、方法、路径、摘要排序，返回同一份切片。
func sortedOperations(ops []OpenAPIOperation) []OpenAPIOperation {
	sort.Slice(ops, func(i, j int) bool { return lessOperation(ops[i], ops[j]) })
	return ops
}

func lessOperation(a, b OpenAPIOperation) bool {
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	if a.Method != b.Method {
		return a.Method < b.Method
	}
	if a.Path != b.Path {
		return a.Path < b.Path
	}
	return a.Summary < b.Summary
}

func operationIDs(ops []OpenAPIOperation) []string {
	ids := make([]string, 0, len(ops))
	for _, op := range ops {
		ids = append(ids, op.ID)
	}
	return ids
}

// groupKey 取第一个 tag；无 tag 时按路径前 2 段；两者皆无归 default。
func groupKey(op OpenAPIOperation) (key, label string, tagDerived bool) {
	if len(op.Tags) > 0 && op.Tags[0] != "" {
		return slugTag(op.Tags[0]), op.Tags[0], true
	}
	parts := pathParts(op.Path)
	if len(parts) >= 2 {
		return slugSegments(parts[:2]), "/" + strings.Join(parts[:2], "/"), false
	}
	return "default", "default", false
}

// slugTag 把非 ASCII、含空格或其它非法字符的 tag 归一化为 group-<原串哈希>。
func slugTag(tag string) string {
	if isSafeSlug(tag) {
		return strings.ToLower(tag)
	}
	return "group-" + hashHex(tag, tagHashHex)
}

func isSafeSlug(tag string) bool {
	if len(tag) == 0 || len(tag) > 64 {
		return false
	}
	for i := 0; i < len(tag); i++ {
		c := tag[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func pathParts(path string) []string {
	var out []string
	for _, part := range strings.Split(strings.Trim(path, "/"), "/") {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func slugSegments(parts []string) string {
	var out []string
	for _, part := range parts {
		if s := sanitizeSegment(part); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return "default"
	}
	return strings.Join(out, "-")
}

func sanitizeSegment(s string) string {
	var b strings.Builder
	lastSeparator := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
			b.WriteByte(c)
			lastSeparator = false
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
			lastSeparator = false
		case c == '_' || c == '-':
			b.WriteByte(c)
			lastSeparator = false
		default:
			if !lastSeparator && b.Len() > 0 {
				b.WriteByte('-')
				lastSeparator = true
			}
		}
	}
	return strings.Trim(b.String(), "-_")
}

func hashHex(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}

func normalizeGroupName(name string) string {
	if len(name) <= maxGroupNameLen {
		return name
	}
	return name[:maxGroupNameLen-shortHashHex-1] + "-" + hashHex(name, shortHashHex)
}

func sortedGroupKeys(base map[string]*catalogGroup) []string {
	keys := make([]string, 0, len(base))
	for key := range base {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

type splitItem struct {
	group catalogGroup
	level int // 0: 前 2 段，1: 前 3 段，2+: 定长切块
}

// splitByCapacity 逐层确定性拆分：前 2 段 → 前 3 段 → 按 operationId 定长切块带短哈希。
func splitByCapacity(initial []catalogGroup) ([]catalogGroup, error) {
	queue := make([]splitItem, 0, len(initial))
	for _, g := range initial {
		queue = append(queue, splitItem{group: g, level: 0})
	}
	var out []catalogGroup
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		if !groupNeedsSplit(item.group) {
			out = append(out, item.group)
			continue
		}
		children := splitByPath(item.group, item.level)
		limit := maxLevel2Subgroups
		if item.level == 0 {
			limit = maxLevel1Subgroups
		}
		if len(children) > 1 && len(children) <= limit {
			for _, child := range children {
				queue = append(queue, splitItem{group: child, level: item.level + 1})
			}
			continue
		}
		chunks, err := chunkGroup(item.group)
		if err != nil {
			return nil, err
		}
		out = append(out, chunks...)
	}
	return out, nil
}

// splitByPath 按路径前 2 段（level 0）或第 3 段（level 1）分桶；桶不足两个时不算拆分。
func splitByPath(g catalogGroup, level int) []catalogGroup {
	if level > 1 {
		return nil
	}
	upto := 2
	if level == 1 {
		upto = 3
	}
	buckets := make(map[string][]OpenAPIOperation)
	prefixes := make(map[string]string)
	for _, op := range g.ops {
		parts := pathParts(op.Path)
		key, prefix := "default", ""
		if len(parts) >= upto {
			if level == 0 {
				key = slugSegments(parts[:2])
			} else {
				key = sanitizeSegment(parts[2])
				if key == "" {
					key = "default"
				}
			}
			prefix = "/" + strings.Join(parts[:upto], "/")
		}
		buckets[key] = append(buckets[key], op)
		if prefix == "" {
			continue
		}
		if current, ok := prefixes[key]; !ok || prefix < current {
			prefixes[key] = prefix
		}
	}
	if len(buckets) <= 1 {
		return nil
	}
	keys := make([]string, 0, len(buckets))
	for key := range buckets {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]catalogGroup, 0, len(keys))
	for _, key := range keys {
		suffix := strings.TrimPrefix(key, g.name+"-")
		child := catalogGroup{
			name:       normalizeGroupName(g.name + "-" + suffix),
			key:        g.key,
			label:      g.label,
			prefix:     prefixes[key],
			tagDerived: g.tagDerived,
			ops:        buckets[key],
		}
		out = append(out, child)
	}
	return out
}

// chunkGroup 按 operationId 排序做定长切块，块名带短哈希防碰撞；
// 块内描述仍超限时对半再切，单条描述超限则整份报错。
func chunkGroup(g catalogGroup) ([]catalogGroup, error) {
	ops := sortedOperations(append([]OpenAPIOperation(nil), g.ops...))
	var out []catalogGroup
	for start := 0; start < len(ops); start += chunkOperations {
		end := start + chunkOperations
		if end > len(ops) {
			end = len(ops)
		}
		chunks, err := chunkOps(g, ops[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, chunks...)
	}
	return out, nil
}

func chunkOps(g catalogGroup, ops []OpenAPIOperation) ([]catalogGroup, error) {
	if len(ops) == 0 {
		return nil, nil
	}
	g.ops = ops
	if !groupNeedsSplit(g) {
		g.name = normalizeGroupName(g.name + "-" + hashHex(strings.Join(operationIDs(ops), ","), shortHashHex))
		return []catalogGroup{g}, nil
	}
	if len(ops) == 1 {
		return nil, fmt.Errorf("%w: single operation description exceeds %d bytes", errGroupCapacity, maxGroupDescriptionBytes)
	}
	half := len(ops) / 2
	left, err := chunkOps(g, ops[:half])
	if err != nil {
		return nil, err
	}
	right, err := chunkOps(g, ops[half:])
	if err != nil {
		return nil, err
	}
	return append(left, right...), nil
}

func groupNeedsSplit(g catalogGroup) bool {
	return len(g.ops) > maxGroupOperations || descriptionTooLarge(g)
}

func descriptionTooLarge(g catalogGroup) bool {
	return len([]byte(groupDescription(g))) > maxGroupDescriptionBytes
}

// resolveGroupNames 对同名子组追加短哈希，保证组名唯一且不依赖遍历顺序。
func resolveGroupNames(groups []catalogGroup) []catalogGroup {
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].name != groups[j].name {
			return groups[i].name < groups[j].name
		}
		return strings.Join(operationIDs(groups[i].ops), ",") < strings.Join(operationIDs(groups[j].ops), ",")
	})
	used := make(map[string]bool, len(groups))
	for i := range groups {
		name := groups[i].name
		if used[name] {
			base := groups[i].name + "-" + hashHex(strings.Join(operationIDs(groups[i].ops), ","), shortHashHex)
			name = base
			for n := 2; used[name]; n++ {
				name = fmt.Sprintf("%s-%d", base, n)
			}
		}
		used[name] = true
		groups[i].name = name
	}
	return groups
}

func finalizeGroup(g catalogGroup) (catalogGroup, error) {
	g.ops = sortedOperations(append([]OpenAPIOperation(nil), g.ops...))
	g.ids = operationIDs(g.ops)
	g.desc = groupDescription(g)
	if len(g.ids) > maxGroupOperations {
		return catalogGroup{}, fmt.Errorf("%w: group %q has %d operations", errGroupCapacity, g.name, len(g.ids))
	}
	if len([]byte(g.desc)) > maxGroupDescriptionBytes {
		return catalogGroup{}, fmt.Errorf("%w: group %q description is %d bytes", errGroupCapacity, g.name, len([]byte(g.desc)))
	}
	return g, nil
}

// groupDescription 首行写回原 tag 文本与归一化键，其后是确定性的紧凑操作清单。
func groupDescription(g catalogGroup) string {
	var header strings.Builder
	header.WriteString("组：")
	header.WriteString(oneLine(g.label))
	if g.tagDerived {
		header.WriteString("（tag: ")
	} else {
		header.WriteString("（key: ")
	}
	header.WriteString(g.key)
	header.WriteString("）")
	if g.prefix != "" {
		header.WriteString(" [路径前缀 ")
		header.WriteString(g.prefix)
		header.WriteString("]")
	}
	lines := make([]string, 0, len(g.ops)+1)
	lines = append(lines, header.String())
	for _, op := range g.ops {
		lines = append(lines, operationLine(op))
	}
	return strings.Join(lines, "\n")
}

// operationLine 只用操作标识、方法、路径、摘要、参数与 body 摘要，不携带 example/default 等字段。
func operationLine(op OpenAPIOperation) string {
	line := op.ID + ": " + strings.ToUpper(op.Method) + " " + oneLine(op.Path)
	if summary := oneLine(op.Summary); summary != "" {
		line += " — " + summary
	}
	if len(op.Params) > 0 {
		params := append([]OpenAPIParam(nil), op.Params...)
		sort.Slice(params, func(i, j int) bool {
			if params[i].In != params[j].In {
				return params[i].In < params[j].In
			}
			return params[i].Name < params[j].Name
		})
		parts := make([]string, 0, len(params))
		for _, p := range params {
			mark := "opt"
			if p.Required {
				mark = "req"
			}
			typ := p.Type
			if typ == "" {
				typ = "string"
			}
			parts = append(parts, fmt.Sprintf("%s:%s(%s,%s)", p.In, p.Name, typ, mark))
		}
		line += " | in: " + strings.Join(parts, ", ")
	}
	if op.Body != nil {
		line += fmt.Sprintf(" | body: required=[%s], properties=[%s]",
			strings.Join(sortedCopy(op.Body.Required), ","), strings.Join(sortedCopy(op.Body.Properties), ","))
	}
	return line
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

// oneLine 把控制字符与空白压成单行，避免描述行被换行伪造。
func oneLine(s string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(clean), " ")
}

// groupTool 生成固定形状的组工具 schema：operation 枚举 + arguments 四个命名空间。
func groupTool(g catalogGroup) *mcp.Tool {
	return &mcp.Tool{
		Name:        g.name,
		Description: g.desc,
		InputSchema: map[string]any{
			"type":                 "object",
			"required":             []string{"operation"},
			"additionalProperties": false,
			"properties": map[string]any{
				"operation": map[string]any{
					"type": "string",
					"enum": append([]string(nil), g.ids...),
				},
				"arguments": map[string]any{
					"type":                 "object",
					"description":          "按所选操作填 path / query / header / body 四个命名空间",
					"additionalProperties": false,
					"properties": map[string]any{
						"path":   map[string]any{"type": "object"},
						"query":  map[string]any{"type": "object"},
						"header": map[string]any{"type": "object"},
						"body":   map[string]any{"type": "object"},
					},
				},
			},
		},
	}
}
