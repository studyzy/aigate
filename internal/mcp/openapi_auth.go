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

// （组, operation）授权裁剪：把既有字符串数组里的 <group>:<operation> 条目翻译成
// 每组的 operation 白名单，供 tools/list 裁剪与调用期复核共用，优先级沿用 filterTools。
package mcp

import "strings"

// authGroupOpSeparator 分隔组名与 operation 标识；组名与 operation 标识的字符集都不含冒号
// （spec 解析时 sanitizeOperationID 已把非法字符归一化），因此含冒号的 operationId 不是合法条目，
// 一律按 fail-closed 拒绝，避免与 groupOpEntry 的解析口径分裂。
const authGroupOpSeparator = ":"

// AllowedOperations 返回该组在服务器级白名单 → denylist → 密钥级 AllowedTools 下的
// operation 白名单（保持 operationIDs 的顺序并去重）。空集合表示「无授权」而非「不收窄」。
//
// 每层的条目形态：组名表示整组，<group>:<operation> 只表示指定 operation；
// denylist 优先于 allowlist 与密钥授权；某层为空串数组时按 filterTools 口径不收窄。
func AllowedOperations(group string, operationIDs []string, srv *Server, keyAllowed []string) []string {
	if srv == nil || group == "" || len(operationIDs) == 0 {
		return nil
	}
	allow := stringSet(srv.ToolAllowlist)
	deny := stringSet(srv.ToolDenylist)
	key := stringSet(keyAllowed)
	// 组名 denylist 整组拒绝；denylist 优先于另两层。
	if deny[group] {
		return nil
	}
	// 非空层没有任何命中本组的条目时默认拒绝，避免其它组的条目被当作本组授权。
	if len(allow) > 0 && !entriesForGroup(allow, group) {
		return nil
	}
	if len(key) > 0 && !entriesForGroup(key, group) {
		return nil
	}
	out := make([]string, 0, len(operationIDs))
	seen := make(map[string]bool, len(operationIDs))
	for _, id := range operationIDs {
		// 含冒号的 operationId 无法构成合法条目，显式跳过，失败方向为拒绝。
		if id == "" || strings.Contains(id, authGroupOpSeparator) || seen[id] {
			continue
		}
		seen[id] = true
		if !entryAllows(allow, group, id) || !entryAllows(key, group, id) || entryDenies(deny, group, id) {
			continue
		}
		out = append(out, id)
	}
	return out
}

// OperationAllowed 是调用期 operation 级复核：与列举期裁剪共用同一套优先级。
// keyAllowed 为空时按 grants[serverID] 取 scopeFromContext 那次请求现算的密钥授权；
// 密钥级授权为空集合（未配置 AllowedTools）按既有口径不收窄。
func OperationAllowed(group, operation string, srv *Server, keyAllowed []string, grants map[uint][]string, serverID uint) bool {
	if srv == nil || group == "" || operation == "" {
		return false
	}
	effective := keyAllowed
	if len(effective) == 0 {
		effective = grants[serverID]
	}
	return len(AllowedOperations(group, []string{operation}, srv, effective)) == 1
}

// SpecBoundAllowedOperations 把授权裁剪绑定到当前 spec 快照：快照缺失、hash 为空或
// 授权绑定的 hash 与当前 hash 不符时一律默认拒绝（fail-closed），否则委托 AllowedOperations。
// 供持有一份 (serverID, specHash) 快照的列举期调用方在 spec 变化后避免旧条目静默扩大。
func SpecBoundAllowedOperations(spec *OpenAPISpec, boundHash, group string, operationIDs []string, srv *Server, keyAllowed []string) []string {
	if spec == nil || spec.Hash == "" || boundHash == "" || boundHash != spec.Hash {
		return nil
	}
	return AllowedOperations(group, operationIDs, srv, keyAllowed)
}

// SpecBoundOperationAllowed 是 OperationAllowed 的 spec 快照绑定版本；绑定不符时返回 false。
func SpecBoundOperationAllowed(spec *OpenAPISpec, boundHash, group, operation string, srv *Server,
	keyAllowed []string, grants map[uint][]string, serverID uint) bool {
	if spec == nil || spec.Hash == "" || boundHash == "" || boundHash != spec.Hash {
		return false
	}
	return OperationAllowed(group, operation, srv, keyAllowed, grants, serverID)
}

// groupOpEntry 解析 <group>:<operation> 条目；组名条目、operation 含冒号等形态返回 ok=false。
// 所有条目匹配都经此函数，保证列举期裁剪、调用期复核与组工具过滤用同一套解析规则。
func groupOpEntry(entry string) (group, operation string, ok bool) {
	g, op, found := strings.Cut(entry, authGroupOpSeparator)
	if !found || g == "" || op == "" || strings.Contains(op, authGroupOpSeparator) {
		return "", "", false
	}
	return g, op, true
}

// entriesForGroup 判断集合里是否有命中该组的条目（组名条目或 <group>:<operation>）。
func entriesForGroup(set map[string]bool, group string) bool {
	if set[group] {
		return true
	}
	for entry := range set {
		if g, _, ok := groupOpEntry(entry); ok && g == group {
			return true
		}
	}
	return false
}

// groupOpMatches 判断集合里是否有经 groupOpEntry 解析后命中 (group, operation) 的条目。
func groupOpMatches(set map[string]bool, group, operation string) bool {
	for entry := range set {
		if g, op, ok := groupOpEntry(entry); ok && g == group && op == operation {
			return true
		}
	}
	return false
}

// entryAllows 判断空集合或集合里的组名/<group>:<operation> 条目是否放行该 operation。
func entryAllows(set map[string]bool, group, operation string) bool {
	return len(set) == 0 || set[group] || groupOpMatches(set, group, operation)
}

// entryDenies 判断 denylist 是否拒绝该 operation；组名条目已在 AllowedOperations 里整组拒绝。
func entryDenies(set map[string]bool, group, operation string) bool {
	return groupOpMatches(set, group, operation)
}

// toolGranted 供 filterTools 判断工具名是否被授权：仅 OpenAPI 组工具允许
// <group>:<operation> 条目命中组工具名，其余服务器维持精确匹配，denylist 仍走精确匹配。
func toolGranted(set map[string]bool, name string, grouped bool) bool {
	if set[name] {
		return true
	}
	if !grouped {
		return false
	}
	for entry := range set {
		if g, _, ok := groupOpEntry(entry); ok && g == name {
			return true
		}
	}
	return false
}
