// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
package agentua

// 本文件实现可配置的会话识别规则：按 Agent 作用域（空表示任意 Agent）从 HTTP 请求头读取会话标识。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/textproto"
	"strings"
)

// SessionRule 是一条有序会话识别规则：Agent 为空时匹配任意 Agent，非空时必须为规范 Agent 名；
// Header 为必填的读取会话标识的 HTTP 请求头名。
type SessionRule struct {
	Agent  string `json:"agent,omitempty"`
	Header string `json:"header"`
}

// maxSessionRules 是会话识别规则条数上限。
const maxSessionRules = 100

// DecodeSessionRules 解析并校验 JSON 数组形式的会话识别规则配置；错误前缀为 session_identify_rules。
func DecodeSessionRules(raw []byte) ([]SessionRule, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return nil, errors.New("session_identify_rules must be a JSON array")
	}
	rules := make([]SessionRule, 0, len(items))
	for i, item := range items {
		var rule SessionRule
		dec := json.NewDecoder(bytes.NewReader(item))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rule); err != nil {
			return nil, fmt.Errorf("session_identify_rules[%d]: %w", i, err)
		}
		rules = append(rules, rule)
	}
	return validateSessionRules("session_identify_rules", rules)
}

// validateSessionRules 校验条数上限并逐条归一化规则，返回入参副本，不修改原切片底层数组。
func validateSessionRules(label string, rules []SessionRule) ([]SessionRule, error) {
	if len(rules) > maxSessionRules {
		return nil, fmt.Errorf("%s must contain at most %d items", label, maxSessionRules)
	}
	out := make([]SessionRule, len(rules))
	copy(out, rules)
	for i, r := range out {
		itemLabel := fmt.Sprintf("%s[%d]", label, i)
		if r.Agent != "" && CanonicalName(r.Agent) != r.Agent {
			return nil, errors.New(itemLabel + ".agent must be a canonical agent name")
		}
		if !isValidHeaderName(r.Header) {
			return nil, errors.New(itemLabel + ".header must be a valid HTTP header name")
		}
		r.Header = textproto.CanonicalMIMEHeaderKey(r.Header)
		if isCredentialSessionHeader(strings.ToLower(r.Header)) {
			return nil, errors.New(itemLabel + ".header must not be a credential header")
		}
		out[i] = r
	}
	return out, nil
}

// isCredentialSessionHeader 判断会话规则头名是否为凭据类请求头（按头名不区分大小写）。
func isCredentialSessionHeader(lower string) bool {
	if credentialHeaders[lower] {
		return true
	}
	if strings.HasPrefix(lower, "x-api-") && strings.Contains(lower, "key") {
		return true
	}
	for _, suffix := range []string{"-key", "-token", "-secret", "-password"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

// MarshalSessionRules 把会话识别规则序列化为 JSON 字符串；nil 规则输出空数组。
func MarshalSessionRules(rules []SessionRule) string {
	if rules == nil {
		rules = []SessionRule{}
	}
	b, _ := json.Marshal(rules)
	return string(b)
}

// compiledSessionRule 是编译后的会话识别规则（仅需保存 Agent 作用域与规范头名）。
type compiledSessionRule struct {
	agent  string
	header string
}

// SessionRules 是按配置顺序匹配的已编译会话识别规则集合。
type SessionRules struct {
	rules []compiledSessionRule
}

// CompileSessionRules 校验并编译会话识别规则集合。
func CompileSessionRules(rules []SessionRule) (*SessionRules, error) {
	norm, err := validateSessionRules("session_identify_rules", rules)
	if err != nil {
		return nil, err
	}
	compiled := make([]compiledSessionRule, 0, len(norm))
	for _, r := range norm {
		compiled = append(compiled, compiledSessionRule{agent: r.Agent, header: r.Header})
	}
	return &SessionRules{rules: compiled}, nil
}

// ResolveSessionID 按配置顺序返回第一条命中规则（Agent 匹配且该头去空白后非空）的值；
// 空 Agent 规则匹配任意 Agent；未命中或 nil 返回空串。
func (s *SessionRules) ResolveSessionID(agent string, headerValue func(string) string) string {
	if s == nil || headerValue == nil {
		return ""
	}
	for _, rule := range s.rules {
		if rule.agent != "" && rule.agent != agent {
			continue
		}
		value := strings.TrimSpace(headerValue(rule.header))
		if value == "" {
			continue
		}
		return value
	}
	return ""
}
