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

package proxy

// 本文件是声明表驱动的通用推断引擎：profile 匹配、元数据层合并、标识来源取值链、辅助请求
// 判定、用户消息抽取与序列哈希。引擎不包含任何具体 Agent 名。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

// matchClientProfile 按声明表顺序返回首个命中的 profile；未命中返回 nil（通用规则）。
func matchClientProfile(r *http.Request, reqBody map[string]any) *clientProfile {
	for i := range clientProfiles {
		p := &clientProfiles[i]
		if profileMatches(r, reqBody, p.match) {
			return p
		}
	}
	return nil
}

// profileMatches 报告请求是否命中 profile 匹配条件（任一非空条件命中即匹配）。
func profileMatches(r *http.Request, reqBody map[string]any, m profileMatch) bool {
	if r != nil {
		ua := strings.ToLower(strings.TrimSpace(r.UserAgent()))
		for _, token := range m.uaTokens {
			if hasProductToken(ua, token) {
				return true
			}
		}
		for _, hp := range m.headerPrefixes {
			val := strings.ToLower(strings.TrimSpace(r.Header.Get(hp.header)))
			if val != "" && strings.HasPrefix(val, strings.ToLower(hp.prefix)) {
				return true
			}
		}
		for _, header := range m.headerPresent {
			if strings.TrimSpace(r.Header.Get(header)) != "" {
				return true
			}
		}
	}
	for _, bs := range m.bodyStrings {
		v, ok := pathValue(reqBody, bs.path)
		if !ok {
			continue
		}
		s, ok := v.(string)
		if !ok {
			continue
		}
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if bs.prefix == "" || strings.HasPrefix(strings.ToLower(s), strings.ToLower(bs.prefix)) {
			return true
		}
	}
	return false
}

// pathValue 按路径读取嵌套 JSON 对象中的值；任一层缺失或不是对象返回 false。
func pathValue(root map[string]any, path []string) (any, bool) {
	var cur any = root
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[key]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// profileMeta 合并 profile 声明的元数据层：后写入的非空字符串字段覆盖先写入的同名值。
func profileMeta(r *http.Request, reqBody map[string]any, p *clientProfile) map[string]string {
	meta := map[string]string{}
	if p == nil {
		return meta
	}
	for _, layer := range p.meta {
		var fields map[string]any
		switch layer.kind {
		case metaLayerBodyObject:
			if v, ok := pathValue(reqBody, layer.path); ok {
				fields, _ = v.(map[string]any)
			}
		case metaLayerHeaderJSON:
			if r != nil {
				fields = metaObjectFromAny(r.Header.Get(layer.header))
			}
		case metaLayerBodyStringJSON:
			if v, ok := pathValue(reqBody, layer.path); ok {
				fields = metaObjectFromAny(v)
			}
		}
		for key, raw := range fields {
			if s, ok := raw.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					meta[key] = s
				}
			}
		}
	}
	return meta
}

// metaObjectFromAny 把元数据层值解析为对象：兼容 JSON 字符串与直接对象；解析失败返回 nil。
func metaObjectFromAny(v any) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return t
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return nil
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			return nil
		}
		return m
	default:
		return nil
	}
}

// profileIDValue 按来源链顺序取一个合法标识：去空白后非空且不超长才返回；空、超长或解析
// 失败均跳过并继续下一个来源。r 仅保留给签名一致性，不参与取值。
func profileIDValue(r *http.Request, reqBody map[string]any, sources []idSource, meta map[string]string) string {
	for _, src := range sources {
		if src.whenMeta != "" && !containsString(src.whenValues, meta[src.whenMeta]) {
			continue
		}
		var candidate string
		switch src.kind {
		case idSourceBodyString:
			v, ok := pathValue(reqBody, src.path)
			if !ok {
				continue
			}
			s, ok := v.(string)
			if !ok {
				continue
			}
			candidate = s
		case idSourceBodyJSONField:
			v, ok := pathValue(reqBody, src.path)
			if !ok {
				continue
			}
			obj := metaObjectFromAny(v)
			if obj == nil {
				continue
			}
			s, ok := obj[src.key].(string)
			if !ok {
				continue
			}
			candidate = s
		case idSourceMetaField:
			candidate = meta[src.metaName]
		default:
			continue
		}
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || len(candidate) > maxSessionIDLen {
			continue
		}
		return candidate
	}
	return ""
}

// containsString 报告切片中是否包含目标字符串。
func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// profileAuxiliary 报告 profile 声明的元数据辅助条件是否命中；p 为 nil 时恒为 false。
func profileAuxiliary(reqBody map[string]any, p *clientProfile, meta map[string]string) bool {
	if p == nil {
		return false
	}
	for field, values := range p.aux.metaValues {
		if containsString(values, meta[field]) {
			return true
		}
	}
	return false
}

// globalAuxiliarySystemRequest 报告请求的系统提示词是否命中全局辅助前缀（对所有 chat 请求生效）。
func globalAuxiliarySystemRequest(reqBody map[string]any) bool {
	for _, text := range bodySystemTexts(reqBody) {
		for _, prefix := range globalAuxiliarySystemPrefixes {
			if strings.HasPrefix(text, prefix) {
				return true
			}
		}
	}
	return false
}

// extractTurnUserMessages 按请求体形状与 profile 的用户消息规则抽取计入的用户消息文本，
// 并返回整请求单条标记（任一候选命中 requestSinglePrefixes）。
func extractTurnUserMessages(reqBody map[string]any, kind IngressKind, p *clientProfile) (texts []string, requestSingle bool) {
	rules := userMessageRules{}
	if p != nil {
		rules = p.user
	}
	seenAssistant := false
	pendingTool := false
	consider := func(content any) {
		text, single := rules.candidateText(content, seenAssistant, pendingTool)
		if single {
			requestSingle = true
		}
		if text == "" {
			return
		}
		texts = append(texts, text)
	}
	if msgs, ok := reqBody["messages"].([]any); ok {
		for _, raw := range msgs {
			msg, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			role, _ := msg["role"].(string)
			switch role {
			case "assistant":
				seenAssistant = true
				pendingTool = messageHasToolCall(msg)
			case "user":
				consider(msg["content"])
			}
		}
	} else if kind == KindChat {
		if input, ok := reqBody["input"]; ok {
			switch t := input.(type) {
			case string:
				consider(t)
			case []any:
				for _, raw := range t {
					item, ok := raw.(map[string]any)
					if !ok {
						continue
					}
					typ, _ := item["type"].(string)
					if typ == "function_call" {
						seenAssistant = true
						pendingTool = true
						continue
					}
					if typ == "function_call_output" {
						continue
					}
					if typ != "" && typ != "message" {
						continue
					}
					role, _ := item["role"].(string)
					switch role {
					case "assistant":
						seenAssistant = true
						pendingTool = false
					case "user":
						consider(item["content"])
					}
				}
			}
		}
	}
	return texts, requestSingle
}

// candidateText 对一条候选内容应用 profile 规则，返回计入文本（空表示丢弃）与整请求单条标记。
func (r userMessageRules) candidateText(content any, seenAssistant, pendingTool bool) (string, bool) {
	if r.scope == scopeBlock {
		var b strings.Builder
		single := false
		for _, raw := range textBlockStrings(content) {
			text := strings.TrimSpace(stripSystemReminders(stripTagBlocks(raw, r.stripBlocks)))
			if text == "" {
				continue
			}
			keep, reqSingle := r.judge(text, seenAssistant, pendingTool)
			if reqSingle {
				single = true
			}
			if keep {
				b.WriteString(text)
			}
		}
		return strings.TrimSpace(b.String()), single
	}
	text := humanText(content)
	if text == "" {
		return "", false
	}
	if len(r.stripBlocks) > 0 {
		text = strings.TrimSpace(stripTagBlocks(text, r.stripBlocks))
		if text == "" {
			return "", false
		}
	}
	if r.carried != nil && strings.HasPrefix(text, r.carried.prefix) {
		idx := strings.LastIndex(text, r.carried.endPrefix)
		if idx < 0 {
			return "", false
		}
		rest := text[idx:]
		end := strings.IndexByte(rest, r.carried.closing)
		if end < 0 {
			return "", false
		}
		text = strings.TrimSpace(rest[end+1:])
		if text == "" {
			return "", false
		}
	}
	keep, single := r.judge(text, seenAssistant, pendingTool)
	if !keep {
		return "", single
	}
	return text, single
}

// judge 按固定顺序判定一条候选文本是否计入，以及是否命中整请求单条前缀。
func (r userMessageRules) judge(text string, seenAssistant, pendingTool bool) (bool, bool) {
	for _, prefix := range r.requestSinglePrefixes {
		if strings.HasPrefix(text, prefix) {
			return false, true
		}
	}
	for _, keep := range r.keepContains {
		if strings.HasPrefix(text, keep.prefix) {
			return strings.Contains(text, keep.contains), false
		}
	}
	for _, prefix := range r.injectedPrefixes {
		if strings.HasPrefix(text, prefix) {
			return false, false
		}
	}
	if r.hasNoticeRules() && r.noticeMatches(text) && seenAssistant && pendingTool {
		return false, false
	}
	return true, false
}

// hasNoticeRules 报告是否声明了任一通知模式规则字段。
func (r userMessageRules) hasNoticeRules() bool {
	return len(r.noticePrefixes) > 0 || len(r.noticeContains) > 0 || len(r.noticeContainsWithin) > 0
}

// noticeMatches 报告文本是否命中任一通知规则。
func (r userMessageRules) noticeMatches(text string) bool {
	for _, prefix := range r.noticePrefixes {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	for _, rule := range r.noticeContains {
		if strings.HasPrefix(text, rule.prefix) && strings.Contains(text, rule.contains) {
			return true
		}
	}
	for _, rule := range r.noticeContainsWithin {
		if !strings.HasPrefix(text, rule.prefix) {
			continue
		}
		rest := text[len(rule.prefix):]
		if i := strings.Index(rest, rule.contains); i >= 0 && i <= rule.maxOffset {
			return true
		}
	}
	return false
}

// textBlockStrings 抽取 content 中的文本块（字符串 content 视作一个块；只取 text / input_text 块）。
func textBlockStrings(content any) []string {
	switch t := content.(type) {
	case string:
		return []string{t}
	case []any:
		blocks := make([]string, 0, len(t))
		for _, raw := range t {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := block["type"].(string)
			if typ != "text" && typ != "input_text" {
				continue
			}
			if s, ok := block["text"].(string); ok {
				blocks = append(blocks, s)
			}
		}
		return blocks
	default:
		return nil
	}
}

// stripTagBlocks 依次删除声明表里的成对标签块。
func stripTagBlocks(s string, pairs []tagPair) string {
	for _, pair := range pairs {
		s = stripTagBlock(s, pair)
	}
	return s
}

// stripTagBlock 删除一对开闭标签之间的内容（ASCII 不区分大小写）；不闭合的开标签保留原文，
// 块外文本保留。
func stripTagBlock(s string, pair tagPair) string {
	if pair.open == "" || pair.close == "" {
		return s
	}
	lower := strings.ToLower(s)
	openTag := strings.ToLower(pair.open)
	closeTag := strings.ToLower(pair.close)
	var b strings.Builder
	for i := 0; i < len(s); {
		open := strings.Index(lower[i:], openTag)
		if open < 0 {
			b.WriteString(s[i:])
			break
		}
		open += i
		b.WriteString(s[i:open])
		bodyStart := open + len(openTag)
		closeIdx := strings.Index(lower[bodyStart:], closeTag)
		if closeIdx < 0 {
			b.WriteString(s[open:])
			break
		}
		i = bodyStart + closeIdx + len(closeTag)
	}
	return b.String()
}

// autoSessionPrefix 是派生会话标识的固定前缀：显式会话缺失时由首条真人提问派生。
const autoSessionPrefix = "aigate-auto:"

// deriveAutoSessionID 由 Agent 与首条真人提问派生会话标识：固定前缀加 [agent, firstUserMessage]
// JSON 数组的 SHA-256 十六进制前 32 位。Agent 纳入哈希使不同 Agent 的首问相同也不合并到同一
// 会话与轮次；Agent 为空串时仅用空串占位，不回退旧公式（升级后新请求按新公式派生，历史行不回填）。
func deriveAutoSessionID(agent, firstUserMessage string) string {
	// 元素均为 JSON 基础类型，Marshal 不会失败。
	payload, _ := json.Marshal([]any{agent, firstUserMessage})
	sum := sha256.Sum256(payload)
	return autoSessionPrefix + hex.EncodeToString(sum[:])[:32]
}

// sequenceIdent 计算用户消息序列的轮次标识：逐条 SHA-256 十六进制用 ":" 连接后整体再 SHA-256；
// 空切片返回空输入哈希。
func sequenceIdent(texts []string) string {
	parts := make([]string, 0, len(texts))
	for _, text := range texts {
		sum := sha256.Sum256([]byte(text))
		parts = append(parts, hex.EncodeToString(sum[:]))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, ":")))
	return hex.EncodeToString(sum[:])
}
