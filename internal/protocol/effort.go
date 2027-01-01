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

package protocol

import "strings"

// effortLevelLadder 是 reasoning_effort 的合法等级，升序；用于校验与归一化顺序。
// 参考 OpenAI / DeepSeek 的公开取值；"none" 表示关闭推理，同样是合法取值。
var effortLevelLadder = map[string]bool{
	"none": true, "minimal": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true,
}

// effortLevelOrder 固定归一化后的输出顺序（与 effortLevelLadder 一致），避免「配的顺序」影响展示。
var effortLevelOrder = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// ValidateEffortLevels 校验 effort 等级列表：每个值必须是合法等级且不重复；空列表表示未配置。
// 返回错误消息（英文，供对外 API 使用），空串表示通过。
func ValidateEffortLevels(levels []string) string {
	seen := make(map[string]bool, len(levels))
	for _, raw := range levels {
		level := strings.ToLower(strings.TrimSpace(raw))
		if level == "" {
			continue
		}
		if !effortLevelLadder[level] {
			return "effort_levels contains an unknown level: " + level
		}
		if seen[level] {
			return "effort_levels contains a duplicate level: " + level
		}
		seen[level] = true
	}
	return ""
}

// JoinEffortLevels 把等级列表归一化为存储用的逗号分隔串（小写、按阶梯升序、去空值）。
// 入参应先经 ValidateEffortLevels 校验；非法值在此被丢弃而不是落库。
func JoinEffortLevels(levels []string) string {
	seen := make(map[string]bool, len(levels))
	for _, raw := range levels {
		seen[strings.ToLower(strings.TrimSpace(raw))] = true
	}
	out := make([]string, 0, len(seen))
	for _, level := range effortLevelOrder {
		if seen[level] {
			out = append(out, level)
		}
	}
	return strings.Join(out, ",")
}

// SplitEffortLevels 把存储串拆成等级列表；未配置时返回空切片（非 nil，便于 JSON 序列化为 []）。
func SplitEffortLevels(stored string) []string {
	out := []string{}
	for _, part := range strings.Split(stored, ",") {
		if level := strings.TrimSpace(part); level != "" {
			out = append(out, level)
		}
	}
	return out
}
