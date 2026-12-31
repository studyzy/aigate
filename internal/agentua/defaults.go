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

import _ "embed"

//go:embed default_rules.json
var defaultRulesJSON []byte

//go:embed default_identify_rules.json
var defaultIdentifyRulesJSON []byte

//go:embed default_workdir_rules.json
var defaultWorkdirRulesJSON []byte

//go:embed default_session_rules.json
var defaultSessionRulesJSON []byte

//go:embed legacy_default_session_rules.json
var legacyDefaultSessionRulesJSON []byte

//go:embed legacy_default_identify_rules.json
var legacyDefaultIdentifyRulesJSON []byte

// DefaultRulesJSON 返回初始规则 JSON 的副本；只用于引擎首次启动写入配置。
func DefaultRulesJSON() []byte { return append([]byte(nil), defaultRulesJSON...) }

// DefaultIdentifyRulesJSON 返回默认 Agent 识别规则 JSON 的副本（含内置 system_prompt 规则）。
func DefaultIdentifyRulesJSON() []byte { return append([]byte(nil), defaultIdentifyRulesJSON...) }

// DefaultWorkdirRulesJSON 返回默认工作目录规则 JSON 的副本；只用于引擎首次启动写入配置。
func DefaultWorkdirRulesJSON() []byte { return append([]byte(nil), defaultWorkdirRulesJSON...) }

// DefaultSessionRulesJSON 返回初始会话识别规则 JSON 的副本；只用于引擎首次启动写入配置。
func DefaultSessionRulesJSON() []byte { return append([]byte(nil), defaultSessionRulesJSON...) }

// LegacyDefaultSessionRulesJSON 返回清理前旧默认会话识别规则（41 条）JSON 的副本；仅用于启动迁移的语义等价比较。
func LegacyDefaultSessionRulesJSON() []byte {
	return append([]byte(nil), legacyDefaultSessionRulesJSON...)
}

// LegacyDefaultIdentifyRulesJSON 返回新增 Vercel AI SDK 规则前旧默认识别规则（11 条）JSON 的副本；
// 仅用于启动迁移的语义等价比较。
func LegacyDefaultIdentifyRulesJSON() []byte {
	return append([]byte(nil), legacyDefaultIdentifyRulesJSON...)
}

// defaultCompiledSessionRules 是默认会话识别规则的已编译只读实例（供未注入引擎时的回退使用）。
var defaultCompiledSessionRules = mustCompileDefaultSessionRules()

// DefaultSessionRules 返回默认会话识别规则的已编译实例。
func DefaultSessionRules() *SessionRules { return defaultCompiledSessionRules }

// mustCompileDefaultSessionRules 校验并编译内嵌默认会话识别规则；默认资产非法属于构建缺陷。
func mustCompileDefaultSessionRules() *SessionRules {
	rules, err := DecodeSessionRules(defaultSessionRulesJSON)
	if err != nil {
		panic("agentua: invalid default_session_rules.json: " + err.Error())
	}
	compiled, err := CompileSessionRules(rules)
	if err != nil {
		panic("agentua: invalid default_session_rules.json: " + err.Error())
	}
	return compiled
}
