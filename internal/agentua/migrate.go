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

package agentua

import (
	"fmt"
	"strings"
)

// legacyDefaultIdentifyRules 是新增 Vercel AI SDK 规则前默认识别规则（11 条）的解码结果，仅用于启动迁移的语义等价比较。
var legacyDefaultIdentifyRules = mustDecodeLegacyDefaultIdentifyRules()

// mustDecodeLegacyDefaultIdentifyRules 解码内嵌旧默认识别规则；资产非法属于构建缺陷。
func mustDecodeLegacyDefaultIdentifyRules() []Rule {
	rules, err := DecodeIdentifyRules(legacyDefaultIdentifyRulesJSON)
	if err != nil {
		panic("agentua: invalid legacy_default_identify_rules.json: " + err.Error())
	}
	return rules
}

// isLegacyDefaultIdentifyRules 判断原始配置解析后是否与旧默认识别规则逐元素完全等价；
// 仅迁移未被管理员改过的默认种子，保留自定义或显式 [] 配置。
func isLegacyDefaultIdentifyRules(raw string) bool {
	rules, err := DecodeIdentifyRules([]byte(raw))
	if err != nil || len(rules) != len(legacyDefaultIdentifyRules) {
		return false
	}
	for i := range rules {
		if rules[i] != legacyDefaultIdentifyRules[i] {
			return false
		}
	}
	return true
}

// builtinPromptRules 返回内置的 system_prompt 预置规则。
// Pattern 使用无反斜杠的纯文本前缀，不含捕获组，配合固定 Name 直接命中。
func builtinPromptRules() []Rule {
	return []Rule{
		{Source: SourceSystemPrompt, Pattern: "^You are a personal assistant running inside OpenClaw", Name: "openclaw"},
		{Source: SourceSystemPrompt, Pattern: "^You are Hermes Agent, built by Nous Research", Name: "hermes"},
	}
}

// insertBuiltinPromptRules 把尚未存在的内置 system_prompt 规则插入到默认 User-Agent
// 兜底规则之前；若不存在兜底规则则追加到末尾。插入数量受 maxRules 剩余额度限制
// （额度不足时少插或不插，绝不丢弃用户规则）。返回新切片，不修改入参底层数组。
func insertBuiltinPromptRules(rules []Rule) []Rule {
	available := maxRules - len(rules)
	existingNames := make(map[string]bool)
	existingPatterns := make(map[string]bool)
	for _, r := range rules {
		if r.Source == SourceSystemPrompt {
			if r.Name != "" {
				existingNames[r.Name] = true
			}
			existingPatterns[r.Pattern] = true
		}
	}

	pos := len(rules)
	for i, r := range rules {
		src := r.Source
		if src == "" {
			src = SourceHeader
		}
		hdr := r.Header
		if hdr == "" {
			hdr = DefaultHeaderName
		}
		if src == SourceHeader && strings.EqualFold(hdr, DefaultHeaderName) && r.Pattern == DefaultCatchAllPattern {
			pos = i
			break
		}
	}

	toInsert := make([]Rule, 0, 2)
	for _, b := range builtinPromptRules() {
		if len(toInsert) >= available {
			break
		}
		if existingNames[b.Name] || existingPatterns[b.Pattern] {
			continue
		}
		toInsert = append(toInsert, b)
		existingNames[b.Name] = true
		existingPatterns[b.Pattern] = true
	}

	out := make([]Rule, 0, len(rules)+len(toInsert))
	out = append(out, rules[:pos]...)
	out = append(out, toInsert...)
	out = append(out, rules[pos:]...)
	return out
}

// MigrateIdentifyRules 把旧版 agent_ua_rules 迁移为新版识别规则 JSON：
// 空串直接返回默认种子；否则解析旧规则并插入内置 system_prompt 规则后序列化。
func MigrateIdentifyRules(legacyRaw string) (string, error) {
	if legacyRaw == "" {
		return string(DefaultIdentifyRulesJSON()), nil
	}
	rules, err := DecodeRules([]byte(legacyRaw))
	if err != nil {
		return "", fmt.Errorf("migrate legacy agent_ua_rules: %w", err)
	}
	return MarshalRules(insertBuiltinPromptRules(rules)), nil
}
