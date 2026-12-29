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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/textproto"
	"regexp"
	"strings"
)

// Rule 是一条有序 Agent 识别规则。
// Source 为 "header"（或空，兼容旧规则）时匹配 HTTP Header，Header 为空时视为 User-Agent；
// Source 为 "system_prompt" 时匹配系统提示词文本（Header 必须为空）。
// Pattern 为正则表达式；Name 为空时规则必须恰好包含一个捕获组，
// 捕获文本经 CanonicalName 规范化后作为 Agent 标识；
// Name 非空时规则不得包含捕获组，命中后直接返回该固定名称。
type Rule struct {
	Source  string `json:"source,omitempty"`
	Header  string `json:"header,omitempty"`
	Pattern string `json:"pattern"`
	Name    string `json:"name,omitempty"`
}

const (
	// SourceHeader 表示从 HTTP 请求头提取 Agent 标识。
	SourceHeader = "header"
	// SourceSystemPrompt 表示从系统提示词提取 Agent 标识。
	SourceSystemPrompt = "system_prompt"
	// DefaultHeaderName 是 header 规则未指定头名时的默认头名。
	DefaultHeaderName = "User-Agent"
)

// DefaultCatchAllPattern 是兜底规则：捕获 User-Agent 的首个产品 token。
const DefaultCatchAllPattern = "^([^/;(\\s]+)"

const (
	maxRules      = 100
	maxPatternLen = 512
)

// credentialHeaders 是禁止作为识别来源的凭据头（小写形式），
// 防止密钥片段被截入 Agent 标识并泄露到看板与导出。
var credentialHeaders = map[string]bool{
	"authorization":       true,
	"proxy-authorization": true,
	"cookie":              true,
	"set-cookie":          true,
	"x-api-key":           true,
	"x-api-token":         true,
	"api-key":             true,
	"x-auth-token":        true,
	"x-access-token":      true,
}

// MatchResult 是一次 Agent 识别匹配的分类结果。
// RuleIndex 为命中的规则下标，Pattern 为该规则的原始正则，
// Source 与 Header 为命中规则的来源类型与请求头名（system_prompt 来源 Header 为空）；
// 未命中时 RuleIndex 为 -1，其余字段为空串。
type MatchResult struct {
	Name      string
	RuleIndex int
	Pattern   string
	Source    string
	Header    string
}

// Input 是一次 Agent 识别匹配的输入；SystemPrompt 为惰性闭包，仅在需要时调用一次。
type Input struct {
	HeaderValue  func(name string) string
	SystemPrompt func() string
}

// maxSystemPromptScanBytes 是 system prompt 参与正则匹配的最大字节数。
const maxSystemPromptScanBytes = 8192

// compiledRule 是编译后的规则：已编译正则、原始正则、可选固定名称与来源信息。
type compiledRule struct {
	re      *regexp.Regexp
	pattern string
	name    string
	source  string
	header  string
}

// Rules 是按配置顺序匹配的已编译规则集合。
type Rules struct {
	rules []compiledRule
}

// CanonicalName 返回规范化的 Agent 标识：ASCII 小写、只保留 RFC 9110
// 产品 token 字符，超过 64 字节时截断。
func CanonicalName(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if !isTokenChar(c) {
			continue
		}
		b.WriteByte(c)
		if b.Len() == maxAgentLen {
			break
		}
	}
	return b.String()
}

// DecodeRules 解析并校验 JSON 数组形式的规则配置，返回已归一化的规则；
// 错误前缀保持 agent_ua_rules 以兼容旧调用方。
func DecodeRules(raw []byte) ([]Rule, error) {
	return decodeRulesWithLabel(raw, "agent_ua_rules")
}

// DecodeIdentifyRules 解析并校验 Agent 识别规则 JSON 数组，返回已归一化的规则；
// 错误前缀为 agent_identify_rules。
func DecodeIdentifyRules(raw []byte) ([]Rule, error) {
	return decodeRulesWithLabel(raw, "agent_identify_rules")
}

// decodeRulesWithLabel 按指定字段名解析 JSON 数组并逐条校验归一化。
func decodeRulesWithLabel(raw []byte, label string) ([]Rule, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return nil, errors.New(label + " must be a JSON array")
	}
	if len(items) > maxRules {
		return nil, fmt.Errorf("%s must contain at most %d items", label, maxRules)
	}
	rules := make([]Rule, 0, len(items))
	for i, item := range items {
		var rule Rule
		dec := json.NewDecoder(bytes.NewReader(item))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rule); err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", label, i, err)
		}
		rules = append(rules, rule)
	}
	return normalizeRules(label, rules)
}

// normalizeRules 校验条数上限并逐条归一化规则，返回新切片，不修改入参底层数组。
func normalizeRules(label string, rules []Rule) ([]Rule, error) {
	if len(rules) > maxRules {
		return nil, fmt.Errorf("%s must contain at most %d items", label, maxRules)
	}
	norm := make([]Rule, 0, len(rules))
	for i, r := range rules {
		nr, err := normalizeRule(fmt.Sprintf("%s[%d]", label, i), r)
		if err != nil {
			return nil, err
		}
		norm = append(norm, nr)
	}
	return norm, nil
}

// normalizeRule 校验并归一化单条规则；itemLabel 形如 agent_ua_rules[0]，用于拼接错误位置。
func normalizeRule(itemLabel string, r Rule) (Rule, error) {
	if r.Source == "" {
		r.Source = SourceHeader
	}
	switch r.Source {
	case SourceHeader:
		if r.Header == "" {
			r.Header = DefaultHeaderName
		}
		if !isValidHeaderName(r.Header) {
			return Rule{}, errors.New(itemLabel + ".header must be a valid HTTP header name")
		}
		r.Header = textproto.CanonicalMIMEHeaderKey(r.Header)
		lower := strings.ToLower(r.Header)
		if credentialHeaders[lower] || (strings.HasPrefix(lower, "x-api-") && strings.Contains(lower, "key")) {
			return Rule{}, errors.New(itemLabel + ".header must not be a credential header")
		}
	case SourceSystemPrompt:
		if r.Header != "" {
			return Rule{}, errors.New(itemLabel + ".header must be empty for system_prompt rule")
		}
		r.Header = ""
	default:
		return Rule{}, errors.New(itemLabel + ".source must be header or system_prompt")
	}

	if len(r.Pattern) > maxPatternLen {
		return Rule{}, fmt.Errorf("%s.pattern must be at most %d bytes", itemLabel, maxPatternLen)
	}
	if strings.TrimSpace(r.Pattern) == "" {
		return Rule{}, errors.New(itemLabel + ".pattern must not be empty")
	}
	re, err := regexp.Compile(r.Pattern)
	if err != nil {
		return Rule{}, fmt.Errorf("%s.pattern is not a valid regular expression: %w", itemLabel, err)
	}
	if r.Name == "" {
		if re.NumSubexp() != 1 {
			return Rule{}, errors.New(itemLabel + ": a rule without name must contain exactly one capture group")
		}
	} else {
		if re.NumSubexp() != 0 {
			return Rule{}, errors.New(itemLabel + ": a rule with a fixed name must not contain capture groups")
		}
		if CanonicalName(r.Name) != r.Name {
			return Rule{}, errors.New(itemLabel + ".name must be a canonical agent name")
		}
	}
	return r, nil
}

// isHeaderTokenChar 报告字节是否为 RFC 9110 tchar（HTTP 头名字符集，大小写字母均合法）。
func isHeaderTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

// isValidHeaderName 校验非空字符串仅由 RFC 9110 token 字符组成。
func isValidHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isHeaderTokenChar(s[i]) {
			return false
		}
	}
	return true
}

// MarshalRules 把规则归一化后序列化为 JSON 字符串；归一化失败的单条保留原值以免吞数据；
// nil 规则输出空数组。
func MarshalRules(rules []Rule) string {
	if rules == nil {
		rules = []Rule{}
	} else {
		out := make([]Rule, len(rules))
		copy(out, rules)
		for i, r := range rules {
			if nr, err := normalizeRule(fmt.Sprintf("rules[%d]", i), r); err == nil {
				out[i] = nr
			}
		}
		rules = out
	}
	b, _ := json.Marshal(rules)
	return string(b)
}

// ReplaceUserAgentRules 用 incoming 替换 current 中的 User-Agent 规则，同时保留
// system_prompt 与其他自定义头规则，并把 UA 兜底规则放在保留规则之后。
// incoming 为空时返回非 nil 的空切片（保持旧版显式清空全部规则的行为）。
func ReplaceUserAgentRules(current, incoming []Rule) []Rule {
	if len(incoming) == 0 {
		return []Rule{}
	}
	uaMain := make([]Rule, 0, len(incoming))
	uaCatch := make([]Rule, 0, 1)
	for _, r := range incoming {
		if r.Pattern == DefaultCatchAllPattern {
			uaCatch = append(uaCatch, r)
		} else {
			uaMain = append(uaMain, r)
		}
	}
	kept := make([]Rule, 0, len(current))
	for _, r := range current {
		if !isUserAgentHeaderRule(r) {
			kept = append(kept, r)
		}
	}
	out := make([]Rule, 0, len(uaMain)+len(kept)+len(uaCatch))
	out = append(out, uaMain...)
	out = append(out, kept...)
	out = append(out, uaCatch...)
	return out
}

// isUserAgentHeaderRule 判断规则是否匹配默认 User-Agent 头（兼容未填 Source/Header 的旧规则）。
func isUserAgentHeaderRule(r Rule) bool {
	return (r.Source == "" || r.Source == SourceHeader) &&
		(r.Header == "" || strings.EqualFold(r.Header, DefaultHeaderName))
}

// CompileRules 校验、归一化并编译规则集合，供按配置顺序匹配使用。
func CompileRules(rules []Rule) (*Rules, error) {
	norm, err := normalizeRules("agent_ua_rules", rules)
	if err != nil {
		return nil, err
	}
	compiled := make([]compiledRule, 0, len(norm))
	for i, rule := range norm {
		re, err := regexp.Compile(rule.Pattern)
		if err != nil {
			return nil, fmt.Errorf("agent_ua_rules[%d].pattern is not a valid regular expression: %w", i, err)
		}
		compiled = append(compiled, compiledRule{
			re:      re,
			pattern: rule.Pattern,
			name:    rule.Name,
			source:  rule.Source,
			header:  rule.Header,
		})
	}
	return &Rules{rules: compiled}, nil
}

// Match 按配置顺序匹配 User-Agent，返回分类结果与命中的规则信息。
// 等价于只提供 User-Agent 请求头的 MatchInput；未命中时 RuleIndex 为 -1。
func (r *Rules) Match(userAgent string) MatchResult {
	s := strings.TrimSpace(userAgent)
	return r.MatchInput(Input{
		HeaderValue: func(name string) string {
			if s != "" && strings.EqualFold(name, DefaultHeaderName) {
				return s
			}
			return ""
		},
	})
}

// MatchInput 按规则顺序匹配输入；system prompt 惰性求值并在单次调用内复用。
// 捕获规则的捕获文本经 CanonicalName 规范化后为空时继续匹配后续规则。
func (r *Rules) MatchInput(in Input) MatchResult {
	if r == nil {
		return MatchResult{RuleIndex: -1}
	}
	var sysText string
	sysLoaded := false
	for idx, rule := range r.rules {
		var target string
		if rule.source == SourceSystemPrompt {
			if in.SystemPrompt == nil {
				continue
			}
			if !sysLoaded {
				raw := in.SystemPrompt()
				if len(raw) > maxSystemPromptScanBytes {
					raw = raw[:maxSystemPromptScanBytes]
				}
				sysText = strings.ToValidUTF8(raw, "")
				sysLoaded = true
			}
			target = sysText
		} else {
			if in.HeaderValue == nil {
				continue
			}
			target = strings.TrimSpace(in.HeaderValue(rule.header))
		}
		if target == "" {
			continue
		}
		m := rule.re.FindStringSubmatch(target)
		if m == nil {
			continue
		}
		if rule.name != "" {
			return MatchResult{Name: rule.name, RuleIndex: idx, Pattern: rule.pattern, Source: rule.source, Header: rule.header}
		}
		if name := CanonicalName(m[1]); name != "" {
			return MatchResult{Name: name, RuleIndex: idx, Pattern: rule.pattern, Source: rule.source, Header: rule.header}
		}
	}
	return MatchResult{RuleIndex: -1}
}

// Parse 从 User-Agent 解析规范化的 Agent 标识，等价于 Match 结果的 Name。
func (r *Rules) Parse(userAgent string) string {
	return r.Match(userAgent).Name
}
