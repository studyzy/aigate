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

// 本文件是路由频率与轮次判定共用的请求键/文本工具：请求键解析，以及真人文本抽取与
// system-reminder 剥离。

import (
	"net/http"
	"strings"

	"github.com/tencentcloud/aigate/internal/logger"
)

// routeSessionKey 按优先级解析会话键：X-Conversation-ID → x-deepseek-harness-session-id。
// 空/超长/规范化后为空返回 ""。
// 超长的第一个头直接返回 ""，不再尝试备选头（按计划口径：超长必须忽略而非截断共享，
// 也不退到另一个头改变会话口径）。
func routeSessionKey(r *http.Request) string {
	if r == nil {
		return ""
	}
	for _, header := range []string{"X-Conversation-ID", "x-deepseek-harness-session-id"} {
		id := strings.TrimSpace(r.Header.Get(header))
		if id == "" {
			continue
		}
		if len(id) > maxSessionIDLen {
			logger.Warn("routing session id too long, ignored", "header", header, "length", len(id))
			return ""
		}
		return id
	}
	return ""
}

// routeTurnRequestID 返回 X-Conversation-Request-ID（空则 ""）。
func routeTurnRequestID(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.Header.Get("X-Conversation-Request-ID"))
}

// humanText 抽取人类输入文本：只取 text / input_text 块，剥掉完整 reminder 块再 TrimSpace。
func humanText(content any) string {
	var text string
	switch t := content.(type) {
	case string:
		text = t
	case []any:
		var b strings.Builder
		for _, block := range t {
			bm, ok := block.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := bm["type"].(string)
			if typ != "text" && typ != "input_text" {
				continue
			}
			if s, ok := bm["text"].(string); ok {
				b.WriteString(s)
			}
		}
		text = b.String()
	default:
		return ""
	}
	return strings.TrimSpace(stripSystemReminders(text))
}

const (
	reminderOpenTag  = "<system-reminder>"
	reminderCloseTag = "</system-reminder>"
)

// stripSystemReminders 删除成对的 <system-reminder>...</system-reminder> 块。
// 标签 ASCII 大小写不敏感；不闭合的开标签保留原文，块外文本保留。
func stripSystemReminders(s string) string {
	lower := strings.ToLower(s)
	var b strings.Builder
	i := 0
	for i < len(s) {
		open := strings.Index(lower[i:], reminderOpenTag)
		if open < 0 {
			b.WriteString(s[i:])
			break
		}
		open += i
		// 写块外文本（原样保留大小写）。
		b.WriteString(s[i:open])
		bodyStart := open + len(reminderOpenTag)
		closeIdx := strings.Index(lower[bodyStart:], reminderCloseTag)
		if closeIdx < 0 {
			// 不闭合的开标签：保留原文剩余部分。
			b.WriteString(s[open:])
			break
		}
		i = bodyStart + closeIdx + len(reminderCloseTag)
	}
	return b.String()
}
