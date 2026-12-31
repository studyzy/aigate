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

package memory

// 本文件把一次 callback.Event 提取成一回流的用户/助手对话：
//   - 只回流最终答复：非 2xx、记账点失败、错误响应、截断正文与含工具调用标记的中间态均跳过；
//   - 用户文本取请求体最后一条有真实内容的 user 消息并做最小清洗（优先 <user_query>，
//     剥除已知 harness 包裹，运行时上下文/内部提示模式回退上一条）；
//   - 助手文本取重建输出（chat message、Anthropic 完整响应/重建消息、Responses output）；
//   - 两侧按 8192 个 UTF-16 code unit 切块（与 Core 按 JS string.length 计数一致，不切断代理对）。

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/tencentcloud/aigate/internal/callback"
)

const (
	// 三个被回调采集的推理入口路径。
	chatCompletionsPath   = "/v1/chat/completions"
	anthropicMessagesPath = "/v1/messages"
	responsesPath         = "/v1/responses"

	// maxMessageUTF16 是单条消息的 UTF-16 code unit 上限（与 Core 的 8192 校验一致）。
	maxMessageUTF16 = 8192
	// conversationAddPath 是 L0 会话写端点。
	conversationAddPath = "/v3/conversation/add"
)

// Message 是发往 Core conversation/add 的单条消息。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Turn 是一轮回流到 Core 的对话：用户块在前、助手块在后，同角色块保持连续。
type Turn struct {
	Messages []Message
}

// userQueryPattern 匹配 harness 显式包住的用户提问块（大小写不敏感、可跨行、允许属性）。
var userQueryPattern = regexp.MustCompile(`(?is)<user_query(?:\s[^>]*)?>(.*?)</user_query\s*>`)

// ccModePromptPattern 匹配 Claude Code 内部提示模式（如 [PLAN MODE]）开头的伪用户消息。
var ccModePromptPattern = regexp.MustCompile(`(?i)^\[[^\]\n]{1,80}MODE\]`)

// harnessWrapperPatterns 是已知 harness XML 包裹标签的成对剥离规则（大小写不敏感、
// 允许开标签带属性、可跨行）；标签名后须为空白或 '>'，避免误伤 <session_id> 之类前缀。
var harnessWrapperPatterns = compileHarnessWrapperPatterns([]string{
	"system-reminder",
	"system_reminder",
	"additional_data",
	"user_info",
	"session",
	"persisted-output",
	"tool_use_error",
	"tool_result",
	"open_and_recently_viewed_files",
	"question_answer",
})

// compileHarnessWrapperPatterns 为每个标签编译成对包裹的剥离正则。
func compileHarnessWrapperPatterns(tags []string) []*regexp.Regexp {
	patterns := make([]*regexp.Regexp, 0, len(tags))
	for _, tag := range tags {
		q := regexp.QuoteMeta(tag)
		patterns = append(patterns, regexp.MustCompile(`(?is)<`+q+`(?:\s[^>]*)?>.*?</`+q+`\s*>`))
	}
	return patterns
}

// TurnFromEvent 从 Event 提取一轮最终答复对话；不满足回流条件时返回 false。
// ids 预留给后续按身份裁剪，v1 不参与提取。
func TurnFromEvent(e callback.Event, _ Identity) (Turn, bool) {
	if e.Truncated {
		return Turn{}, false
	}
	if !is2xxStatus(e.StatusCode) {
		return Turn{}, false
	}
	if e.Error != "" {
		return Turn{}, false
	}
	if e.BillingStatusCode != 0 && !is2xxStatus(e.BillingStatusCode) {
		return Turn{}, false
	}
	userText, ok := userTextFromRequest(e.Path, e.Input)
	if !ok {
		return Turn{}, false
	}
	assistantText, finalAnswer, ok := assistantTextFromOutput(e.Path, e.Output)
	if !ok || !finalAnswer {
		return Turn{}, false
	}
	userText = strings.TrimSpace(userText)
	assistantText = strings.TrimSpace(assistantText)
	if userText == "" || assistantText == "" {
		return Turn{}, false
	}
	messages := make([]Message, 0, 4)
	for _, chunk := range chunkUTF16(userText, maxMessageUTF16) {
		messages = append(messages, Message{Role: "user", Content: chunk})
	}
	for _, chunk := range chunkUTF16(assistantText, maxMessageUTF16) {
		messages = append(messages, Message{Role: "assistant", Content: chunk})
	}
	if len(messages) == 0 {
		return Turn{}, false
	}
	return Turn{Messages: messages}, true
}

// is2xxStatus 判断 HTTP 状态码是否 2xx。
func is2xxStatus(code int) bool {
	return code >= 200 && code < 300
}

// userTextFromRequest 按入口协议从请求体取最后一条有真实用户内容的 user 消息。
func userTextFromRequest(path string, body []byte) (string, bool) {
	if len(bytes.TrimSpace(body)) == 0 {
		return "", false
	}
	switch path {
	case chatCompletionsPath, anthropicMessagesPath:
		var req struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			return "", false
		}
		for i := len(req.Messages) - 1; i >= 0; i-- {
			msg := req.Messages[i]
			if strings.TrimSpace(msg.Role) != "user" {
				continue
			}
			text := contentText(msg.Content, isUserTextBlock)
			if cleaned := cleanUserText(text); cleaned != "" {
				return cleaned, true
			}
		}
		return "", false
	case responsesPath:
		var req struct {
			Input json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			return "", false
		}
		return userTextFromResponsesInput(req.Input)
	default:
		return "", false
	}
}

// userTextFromResponsesInput 处理 Responses 的 input：字符串或 item 数组（user message /
// input_text 项），从后往前找一条清洗后非空的文字。
func userTextFromResponsesInput(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(trimmed, &text) != nil {
			return "", false
		}
		if cleaned := cleanUserText(text); cleaned != "" {
			return cleaned, true
		}
		return "", false
	}
	if trimmed[0] != '[' {
		return "", false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return "", false
	}
	for i := len(items) - 1; i >= 0; i-- {
		var item struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Text    string          `json:"text"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(items[i], &item) != nil {
			// 数组里也可能是裸字符串项。
			var bare string
			if json.Unmarshal(items[i], &bare) == nil {
				if cleaned := cleanUserText(bare); cleaned != "" {
					return cleaned, true
				}
			}
			continue
		}
		switch item.Type {
		case "", "message":
			if strings.TrimSpace(item.Role) != "user" {
				continue
			}
			if cleaned := cleanUserText(contentText(item.Content, isUserTextBlock)); cleaned != "" {
				return cleaned, true
			}
		case "input_text":
			text := item.Text
			if text == "" {
				text = contentText(item.Content, isUserTextBlock)
			}
			if cleaned := cleanUserText(text); cleaned != "" {
				return cleaned, true
			}
		}
	}
	return "", false
}

// isUserTextBlock 判断内容块是否为用户可读文本块（忽略图片、tool_result、thinking 等）。
func isUserTextBlock(typ string) bool {
	return typ == "text" || typ == "input_text"
}

// isAssistantTextBlock 判断内容块是否为助手可读文本块（忽略 reasoning/thinking/tool_use 等）。
func isAssistantTextBlock(typ string) bool {
	return typ == "text" || typ == "output_text"
}

// contentText 从消息 content 提取文本：字符串直接取，块数组按可接受的块类型拼接 text。
func contentText(raw json.RawMessage, accept func(string) bool) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) != nil {
			return ""
		}
		return s
	}
	if trimmed[0] != '[' {
		return ""
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(trimmed, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, block := range blocks {
		if accept == nil || accept(block.Type) {
			b.WriteString(block.Text)
		}
	}
	return b.String()
}

// cleanUserText 对用户文本做最小清洗：优先 <user_query> 块，否则剥除已知 harness 包裹；
// 清洗后为空、或属于运行时上下文/CC 内部提示模式时返回空串，由调用方回退上一条 user 消息。
func cleanUserText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if matches := userQueryPattern.FindAllStringSubmatch(s, -1); len(matches) > 0 {
		var b strings.Builder
		for _, match := range matches {
			piece := strings.TrimSpace(match[1])
			if piece == "" {
				continue
			}
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(piece)
		}
		s = strings.TrimSpace(b.String())
	} else {
		for _, pattern := range harnessWrapperPatterns {
			s = pattern.ReplaceAllString(s, "")
		}
		s = strings.TrimSpace(s)
	}
	if s == "" {
		return ""
	}
	if isNonUserInput(s) {
		return ""
	}
	return s
}

// isNonUserInput 判断清洗后的文本是否仍是客户端注入的上下文/内部提示而非用户提问。
func isNonUserInput(s string) bool {
	if strings.HasPrefix(s, "Current runtime context.") {
		return true
	}
	if strings.HasPrefix(s, "Your questions have been answered:") {
		return true
	}
	if strings.HasPrefix(s, "The user stepped away") {
		return true
	}
	return ccModePromptPattern.MatchString(s)
}

// assistantTextFromOutput 按入口协议解析重建后的助手输出；返回 (文本, 是否最终答复, 是否可解析)。
// 工具调用中间态（chat tool_calls、Anthropic tool_use、Responses 非 message/reasoning 项）
// 返回 finalAnswer=false。
func assistantTextFromOutput(path string, output []byte) (string, bool, bool) {
	if len(bytes.TrimSpace(output)) == 0 {
		return "", false, false
	}
	switch path {
	case chatCompletionsPath:
		return chatAssistantText(output)
	case anthropicMessagesPath:
		return anthropicAssistantText(output)
	case responsesPath:
		return responsesAssistantText(output)
	default:
		return "", false, false
	}
}

// chatAssistantText 解析 chat 输出：非流式与重建流式均为 assistant message 对象，
// 也兼容完整响应体（choices[0].message），避免重建回退整段响应体时丢失文本。
func chatAssistantText(output []byte) (string, bool, bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(output, &top) != nil {
		return "", false, false
	}
	messageRaw := output
	if choicesRaw, ok := top["choices"]; ok {
		var choices []struct {
			Message json.RawMessage `json:"message"`
		}
		if json.Unmarshal(choicesRaw, &choices) == nil && len(choices) > 0 {
			msg := bytes.TrimSpace(choices[0].Message)
			if len(msg) > 0 && !bytes.Equal(msg, []byte("null")) {
				messageRaw = msg
			}
		}
	}
	var msg struct {
		Content      json.RawMessage `json:"content"`
		ToolCalls    json.RawMessage `json:"tool_calls"`
		FunctionCall json.RawMessage `json:"function_call"`
	}
	if json.Unmarshal(messageRaw, &msg) != nil {
		return "", false, false
	}
	if isNonEmptyJSONArray(msg.ToolCalls) || isNonEmptyJSONObject(msg.FunctionCall) {
		return "", false, true
	}
	return contentText(msg.Content, isAssistantTextBlock), true, true
}

// anthropicAssistantText 解析 Anthropic 输出：完整响应或重建的 {role, content} 对象。
func anthropicAssistantText(output []byte) (string, bool, bool) {
	var resp struct {
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stop_reason"`
	}
	if json.Unmarshal(output, &resp) != nil {
		return "", false, false
	}
	trimmed := bytes.TrimSpace(resp.Content)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", true, true
	}
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(trimmed, &text) != nil {
			return "", false, false
		}
		return text, true, true
	}
	if trimmed[0] != '[' {
		return "", false, false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(trimmed, &blocks) != nil {
		return "", false, false
	}
	var b strings.Builder
	finalAnswer := true
	for _, block := range blocks {
		switch block.Type {
		case "text":
			b.WriteString(block.Text)
		case "tool_use", "server_tool_use":
			finalAnswer = false
		}
	}
	if resp.StopReason == "tool_use" {
		finalAnswer = false
	}
	return b.String(), finalAnswer, true
}

// responsesAssistantText 解析 Responses 输出：完整 response 或增量重建出的 output 对象。
func responsesAssistantText(output []byte) (string, bool, bool) {
	var resp struct {
		Output json.RawMessage `json:"output"`
	}
	if json.Unmarshal(output, &resp) != nil {
		return "", false, false
	}
	trimmed := bytes.TrimSpace(resp.Output)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", true, true
	}
	if trimmed[0] != '[' {
		return "", false, false
	}
	var items []struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(trimmed, &items) != nil {
		return "", false, false
	}
	var b strings.Builder
	finalAnswer := true
	for _, item := range items {
		switch item.Type {
		case "message":
			b.WriteString(contentText(item.Content, isAssistantTextBlock))
		case "reasoning":
		case "":
			// 兼容缺少 type 但带 assistant 文本的项；若带 role 非 assistant 则忽略。
			if item.Role == "" || item.Role == "assistant" {
				b.WriteString(contentText(item.Content, isAssistantTextBlock))
			}
		default:
			// function_call / web_search_call 等非 message/reasoning 项即工具调用中间态。
			finalAnswer = false
		}
	}
	return b.String(), finalAnswer, true
}

// isNonEmptyJSONArray 判断原始 JSON 是否为非空数组。
func isNonEmptyJSONArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var items []json.RawMessage
	if json.Unmarshal(trimmed, &items) != nil {
		return false
	}
	return len(items) > 0
}

// isNonEmptyJSONObject 判断原始 JSON 是否为非空对象。
func isNonEmptyJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &obj) != nil {
		return false
	}
	return len(obj) > 0
}

// chunkUTF16 把文本按 UTF-16 code unit 切成不超过 limit 的块（与 JS string.length 口径一致）：
// 代理对作为一个 rune 占 2 个 code unit，绝不跨块切断；每块 trim 后为空则丢弃。
func chunkUTF16(s string, limit int) []string {
	if s == "" || limit <= 0 {
		return nil
	}
	chunks := make([]string, 0, len(s)/limit+1)
	var b strings.Builder
	units := 0
	flush := func() {
		if b.Len() == 0 {
			return
		}
		if chunk := strings.TrimSpace(b.String()); chunk != "" {
			chunks = append(chunks, chunk)
		}
		b.Reset()
		units = 0
	}
	for _, r := range s {
		n := 1
		if r > 0xFFFF {
			n = 2
		}
		if units+n > limit {
			flush()
		}
		b.WriteRune(r)
		units += n
		if units == limit {
			flush()
		}
	}
	flush()
	return chunks
}
