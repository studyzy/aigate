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

// DefaultRulesJSON 返回初始规则 JSON 的副本；只用于引擎首次启动写入配置。
func DefaultRulesJSON() []byte { return append([]byte(nil), defaultRulesJSON...) }

// DefaultIdentifyRulesJSON 返回默认 Agent 识别规则 JSON 的副本（含内置 system_prompt 规则）。
func DefaultIdentifyRulesJSON() []byte { return append([]byte(nil), defaultIdentifyRulesJSON...) }

// DefaultWorkdirRulesJSON 返回默认工作目录规则 JSON 的副本；只用于引擎首次启动写入配置。
func DefaultWorkdirRulesJSON() []byte { return append([]byte(nil), defaultWorkdirRulesJSON...) }
