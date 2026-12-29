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
	"regexp"
	"strings"
	"unicode/utf8"
)

// WorkdirRule 是一条按 Agent 规范名绑定正则的工作目录抽取规则；
// Pattern 必须恰好包含一个捕获组，捕获文本即候选工作目录。
type WorkdirRule struct {
	Agent   string `json:"agent"`
	Pattern string `json:"pattern"`
}

const (
	// maxWorkdirRules 是工作目录规则条数上限。
	maxWorkdirRules = 100
	// maxWorkdirPatternLen 是单条 pattern 的最大字节数。
	maxWorkdirPatternLen = 512
	// maxWorkdirBytes 是抽出的工作目录最大字节数。
	maxWorkdirBytes = 512
	// maxPromptTextBytes 是参与工作目录抽取的 Prompt 文本最大字节数。
	maxPromptTextBytes = 32768
	// maxPromptPartBytes 是单个 Prompt 部分（系统提示词/instructions 或单条消息文本）的字节上限。
	maxPromptPartBytes = 8192
)

// compiledWorkdirRule 是编译后的工作目录规则。
type compiledWorkdirRule struct {
	re *regexp.Regexp
}

// WorkdirRules 是按 Agent 分组、组内按配置顺序匹配的已编译工作目录规则集合。
type WorkdirRules struct {
	byAgent map[string][]compiledWorkdirRule
}

// DecodeWorkdirRules 解析并校验 JSON 数组形式的工作目录规则配置；错误前缀为 agent_workdir_rules。
func DecodeWorkdirRules(raw []byte) ([]WorkdirRule, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return nil, errors.New("agent_workdir_rules must be a JSON array")
	}
	rules := make([]WorkdirRule, 0, len(items))
	for i, item := range items {
		var rule WorkdirRule
		dec := json.NewDecoder(bytes.NewReader(item))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rule); err != nil {
			return nil, fmt.Errorf("agent_workdir_rules[%d]: %w", i, err)
		}
		rules = append(rules, rule)
	}
	return validateWorkdirRules("agent_workdir_rules", rules)
}

// validateWorkdirRules 校验条数上限并逐条校验规则，返回入参副本，不修改原切片底层数组。
func validateWorkdirRules(label string, rules []WorkdirRule) ([]WorkdirRule, error) {
	if len(rules) > maxWorkdirRules {
		return nil, fmt.Errorf("%s must contain at most %d items", label, maxWorkdirRules)
	}
	out := make([]WorkdirRule, len(rules))
	copy(out, rules)
	for i, r := range out {
		itemLabel := fmt.Sprintf("%s[%d]", label, i)
		if r.Agent == "" {
			return nil, errors.New(itemLabel + ".agent must not be empty")
		}
		if CanonicalName(r.Agent) != r.Agent {
			return nil, errors.New(itemLabel + ".agent must be a canonical agent name")
		}
		if len(r.Pattern) > maxWorkdirPatternLen {
			return nil, fmt.Errorf("%s.pattern must be at most %d bytes", itemLabel, maxWorkdirPatternLen)
		}
		if strings.TrimSpace(r.Pattern) == "" {
			return nil, errors.New(itemLabel + ".pattern must not be empty")
		}
		re, err := regexp.Compile(r.Pattern)
		if err != nil {
			return nil, fmt.Errorf("%s.pattern is not a valid regular expression: %w", itemLabel, err)
		}
		if re.NumSubexp() != 1 {
			return nil, errors.New(itemLabel + ".pattern must contain exactly one capture group")
		}
	}
	return out, nil
}

// MarshalWorkdirRules 把工作目录规则序列化为 JSON 字符串；nil 规则输出空数组。
func MarshalWorkdirRules(rules []WorkdirRule) string {
	if rules == nil {
		rules = []WorkdirRule{}
	}
	b, _ := json.Marshal(rules)
	return string(b)
}

// CompileWorkdirRules 校验并编译工作目录规则集合，按 Agent 分组且保留配置顺序。
func CompileWorkdirRules(rules []WorkdirRule) (*WorkdirRules, error) {
	norm, err := validateWorkdirRules("agent_workdir_rules", rules)
	if err != nil {
		return nil, err
	}
	byAgent := make(map[string][]compiledWorkdirRule)
	for i, rule := range norm {
		re, err := regexp.Compile(rule.Pattern)
		if err != nil {
			return nil, fmt.Errorf("agent_workdir_rules[%d].pattern is not a valid regular expression: %w", i, err)
		}
		byAgent[rule.Agent] = append(byAgent[rule.Agent], compiledWorkdirRule{re: re})
	}
	return &WorkdirRules{byAgent: byAgent}, nil
}

// Extract 按 agent 精确查找规则并依次在 promptText 中匹配：每条规则取首个匹配的捕获组，
// 捕获值 trim 后不合法（空/超长/UTF-8 非法/含控制字符）则继续下一条规则，无命中返回空串。
func (w *WorkdirRules) Extract(agent, promptText string) string {
	if w == nil || agent == "" || promptText == "" {
		return ""
	}
	for _, rule := range w.byAgent[agent] {
		m := rule.re.FindStringSubmatch(promptText)
		if len(m) < 2 {
			continue
		}
		if dir, ok := cleanWorkdir(m[1]); ok {
			return dir
		}
	}
	return ""
}

// hasAgent 报告是否存在该 Agent 的工作目录规则。
func (w *WorkdirRules) hasAgent(agent string) bool {
	if w == nil || agent == "" {
		return false
	}
	return len(w.byAgent[agent]) > 0
}

// cleanWorkdir 校验并归一化候选工作目录：trim、非空、合法 UTF-8、无 C0/DEL 控制字符且不超长。
func cleanWorkdir(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxWorkdirBytes || !utf8.ValidString(s) {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c == 0x7f {
			return "", false
		}
	}
	return s, true
}

// PromptTextForRoute 按入口协议从原始请求体提取「系统提示词在前、用户消息按原顺序」的 Prompt 文本。
// 系统提示词（或 Responses 的 instructions）算一个部分，每条 user/system/developer 消息文本各算一个部分：
// 任一部分超过 maxPromptPartBytes 时取头部与尾部各一半；各部分按顺序累积至 maxPromptTextBytes
// 总上限即停止添加后续部分，所有切分保持 UTF-8 合法。
// 只拼接系统与用户文本，不包含 assistant/tool 输出与 tool 结果。
func PromptTextForRoute(route string, body map[string]any) string {
	if body == nil {
		return ""
	}
	var parts []string
	switch route {
	case "chat.completions":
		parts = append(parts, leadingSystemParts(body["messages"], false)...)
		parts = append(parts, roleMessageParts(body["messages"], nil, true)...)
	case "anthropic.messages":
		if s := textBlocks(body["system"], false); s != "" {
			parts = append(parts, s)
		}
		parts = append(parts, roleMessageParts(body["messages"], map[string]bool{"user": true}, false)...)
	case "responses":
		if s, ok := body["instructions"].(string); ok && s != "" {
			parts = append(parts, s)
		}
		if s, ok := body["input"].(string); ok && s != "" {
			parts = append(parts, s)
		}
		parts = append(parts, roleMessageParts(body["input"], map[string]bool{"user": true, "system": true, "developer": true}, true)...)
	default:
		return ""
	}
	return limitPromptText(parts)
}

// limitPromptText 按顺序累积各部分文本，单部分先经 limitPromptPart 限额；
// 达到 maxPromptTextBytes 总上限时按 UTF-8 rune 边界截断当前部分并停止添加后续部分。
func limitPromptText(parts []string) string {
	var b strings.Builder
	for _, part := range parts {
		if part == "" {
			continue
		}
		if b.Len() >= maxPromptTextBytes {
			break
		}
		clipped := limitPromptPart(part)
		sep := ""
		if b.Len() > 0 {
			sep = "\n"
		}
		remaining := maxPromptTextBytes - b.Len()
		if len(sep) >= remaining {
			break
		}
		piece := clipped
		if room := remaining - len(sep); len(piece) > room {
			piece = promptTextPrefix(piece, room)
		}
		if piece == "" {
			break
		}
		b.WriteString(sep)
		b.WriteString(piece)
		if len(piece) < len(clipped) {
			break
		}
	}
	return b.String()
}

// limitPromptPart 把单个 Prompt 部分限制到 maxPromptPartBytes：不超长取全文；
// 超长取头部一半 + "\n" + 尾部一半，头尾切分均落在 UTF-8 rune 边界。
func limitPromptPart(s string) string {
	if len(s) <= maxPromptPartBytes {
		return s
	}
	half := maxPromptPartBytes / 2
	head := half
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	tail := len(s) - half
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head] + "\n" + s[tail:]
}

// promptTextPrefix 返回合法 UTF-8 文本 s 不超过 limit 字节的前缀，切分落在 rune 边界。
func promptTextPrefix(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if limit >= len(s) {
		return s
	}
	n := limit
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// roleMessageParts 从消息数组中提取指定角色消息的文本块；roles 为 nil 时提取 user 消息。
func roleMessageParts(raw any, roles map[string]bool, allowInputText bool) []string {
	if roles == nil {
		roles = map[string]bool{"user": true}
	}
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	var parts []string
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		if !roles[role] {
			continue
		}
		if s := textBlocks(m["content"], allowInputText); s != "" {
			parts = append(parts, s)
		}
	}
	return parts
}
