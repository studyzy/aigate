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

package agentcontext

import (
	"sort"
	"strings"
)

const (
	availableSkillsOpen  = "<available_skills>"
	availableSkillsClose = "</available_skills>"
	skillContentOpenTag  = "<skill_content"
	skillContentClose    = "</skill_content>"
)

// stripSkillMarkup 删除文本中指向禁用 skill 的目录条目与 <skill_content> 块。
// 只识别 <available_skills> 目录块中的 `- \`name\`: 描述` 行、<skill>...<name>name</name>...</skill>
// 元素，以及完整的 <skill_content name="name">...</skill_content> 块；未闭合或不完整的标记原样保留。
func stripSkillMarkup(text string, disabled map[string]struct{}) (string, bool) {
	if text == "" || len(disabled) == 0 || !strings.Contains(text, "<") {
		return text, false
	}
	var out strings.Builder
	out.Grow(len(text))
	changed := false
	for i := 0; i < len(text); {
		rel := strings.IndexByte(text[i:], '<')
		if rel < 0 {
			out.WriteString(text[i:])
			break
		}
		tagStart := i + rel
		rest := text[tagStart:]
		if strings.HasPrefix(rest, availableSkillsOpen) {
			endRel := strings.Index(rest[len(availableSkillsOpen):], availableSkillsClose)
			if endRel < 0 {
				out.WriteString(text[i:])
				break
			}
			innerStart := len(availableSkillsOpen)
			innerEnd := innerStart + endRel
			stripped, entryChanged := stripAvailableSkillEntries(rest[innerStart:innerEnd], disabled)
			if entryChanged {
				changed = true
			}
			out.WriteString(text[i:tagStart])
			out.WriteString(availableSkillsOpen)
			out.WriteString(stripped)
			out.WriteString(availableSkillsClose)
			i = tagStart + innerEnd + len(availableSkillsClose)
			continue
		}
		if name, tagLen, ok := skillContentOpen(rest); ok {
			afterOpen := tagStart + tagLen
			closeRel := strings.Index(text[afterOpen:], skillContentClose)
			if closeRel < 0 {
				// 未闭合的 <skill_content> 块原样保留，不猜测边界。
				out.WriteString(text[i:])
				break
			}
			blockEnd := afterOpen + closeRel + len(skillContentClose)
			if _, drop := disabled[name]; drop {
				lineStart, lineEnd := expandLineRange(text, tagStart, blockEnd)
				if lineStart < i {
					lineStart = i
				}
				out.WriteString(text[i:lineStart])
				i = lineEnd
				changed = true
				continue
			}
			out.WriteString(text[i:blockEnd])
			i = blockEnd
			continue
		}
		out.WriteString(text[i : tagStart+1])
		i = tagStart + 1
	}
	return out.String(), changed
}

// stripAvailableSkillEntries 删除 <available_skills> 目录块中命中禁用名的条目。
func stripAvailableSkillEntries(content string, disabled map[string]struct{}) (string, bool) {
	if content == "" || len(disabled) == 0 {
		return content, false
	}
	type removal struct{ start, end int }
	var removals []removal
	for i := 0; i < len(content); {
		rel := strings.Index(content[i:], "<skill")
		if rel < 0 {
			break
		}
		start := i + rel
		afterName := content[start+len("<skill"):]
		if len(afterName) > 0 && (afterName[0] == '>' || afterName[0] == ' ' || afterName[0] == '\t' || afterName[0] == '\n' || afterName[0] == '\r') {
			if tagEnd := strings.IndexByte(afterName, '>'); tagEnd >= 0 {
				innerStart := start + len("<skill") + tagEnd + 1
				if closeRel := strings.Index(content[innerStart:], "</skill>"); closeRel >= 0 {
					end := innerStart + closeRel + len("</skill>")
					if name, ok := skillElementName(content[innerStart : innerStart+closeRel]); ok {
						if _, drop := disabled[name]; drop {
							lineStart, lineEnd := expandLineRange(content, start, end)
							removals = append(removals, removal{lineStart, lineEnd})
						}
					}
					i = end
					continue
				}
			}
		}
		i = start + len("<skill")
	}
	for lineStart := 0; lineStart <= len(content); {
		lineEndRel := strings.IndexByte(content[lineStart:], '\n')
		lineEnd := len(content)
		if lineEndRel >= 0 {
			lineEnd = lineStart + lineEndRel
		}
		if name, ok := skillListEntryName(content[lineStart:lineEnd]); ok {
			if _, drop := disabled[name]; drop {
				delEnd := lineEnd
				if delEnd < len(content) {
					delEnd++
				}
				removals = append(removals, removal{lineStart, delEnd})
			}
		}
		if lineEndRel < 0 {
			break
		}
		lineStart = lineEnd + 1
	}
	if len(removals) == 0 {
		return content, false
	}
	sort.Slice(removals, func(i, j int) bool { return removals[i].start < removals[j].start })
	var out strings.Builder
	out.Grow(len(content))
	last := 0
	for _, r := range removals {
		if r.start < last {
			if r.end > last {
				last = r.end
			}
			continue
		}
		out.WriteString(content[last:r.start])
		last = r.end
	}
	out.WriteString(content[last:])
	return out.String(), true
}

// skillContentOpen 判断 rest 是否以 <skill_content ...> 开始，返回 name 属性与开始标签长度。
func skillContentOpen(rest string) (string, int, bool) {
	if !strings.HasPrefix(rest, skillContentOpenTag) {
		return "", 0, false
	}
	afterName := rest[len(skillContentOpenTag):]
	if len(afterName) == 0 {
		return "", 0, false
	}
	switch afterName[0] {
	case '>', ' ', '\t', '\n', '\r':
	default:
		return "", 0, false
	}
	tagEnd := strings.IndexByte(afterName, '>')
	if tagEnd < 0 {
		return "", 0, false
	}
	name, ok := attrValue(afterName[:tagEnd], "name")
	if !ok || name == "" {
		return "", 0, false
	}
	return name, len(skillContentOpenTag) + tagEnd + 1, true
}

// attrValue 从标签属性串中提取指定属性的值，支持单双引号与无引号写法。
func attrValue(attrs, key string) (string, bool) {
	for _, field := range strings.Fields(attrs) {
		value, ok := strings.CutPrefix(field, key+"=")
		if !ok {
			continue
		}
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		return value, true
	}
	return "", false
}

// skillElementName 从 <skill> 元素内容中解析 <name>name</name>。
func skillElementName(content string) (string, bool) {
	start := strings.Index(content, "<name>")
	if start < 0 {
		return "", false
	}
	rest := content[start+len("<name>"):]
	end := strings.Index(rest, "</name>")
	if end < 0 {
		return "", false
	}
	name := strings.TrimSpace(rest[:end])
	if name == "" {
		return "", false
	}
	return name, true
}

// skillListEntryName 解析目录条目行 `- \`name\`: 描述` 中的 name。
func skillListEntryName(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 2 || trimmed[0] != '-' {
		return "", false
	}
	rest := strings.TrimSpace(trimmed[1:])
	if !strings.HasPrefix(rest, "`") {
		return "", false
	}
	rest = rest[1:]
	end := strings.IndexByte(rest, '`')
	if end <= 0 {
		return "", false
	}
	if !strings.HasPrefix(strings.TrimSpace(rest[end+1:]), ":") {
		return "", false
	}
	return rest[:end], true
}

// expandLineRange 在条目独占整行时把删除范围扩展到整行，避免留下空白行。
func expandLineRange(content string, start, end int) (int, int) {
	lineStart := strings.LastIndexByte(content[:start], '\n') + 1
	if strings.TrimSpace(content[lineStart:start]) == "" {
		start = lineStart
	}
	lineEndRel := strings.IndexByte(content[end:], '\n')
	if lineEndRel < 0 {
		if strings.TrimSpace(content[end:]) == "" {
			end = len(content)
		}
		return start, end
	}
	if strings.TrimSpace(content[end:end+lineEndRel]) == "" {
		end += lineEndRel + 1
	}
	return start, end
}
