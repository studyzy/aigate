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

// 本文件是轮次判定的纯函数与每请求上下文持有者：请求头优先分组，其次会话标识 + 最新真人
// 提问（含提问序号）推断（dsh 请求按 DSH 的轮次语义识别会话与开轮消息，claude-cli 请求按
// Claude Code 的会话标识与真人提问推断，pi 请求按会话与真人提问推断，kilo-code 请求按
// Kilo Code 的会话标识与真人提问推断，codex 请求优先按 client_metadata 的 turn_id 精确分组），
// 否则生成随机的单条请求轮次键。只被用量记账消费，不影响路由行为。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"aigate/internal/agentua"
)

const (
	// turnSourceHeader 表示轮次键来自请求头 X-Conversation-Request-ID 的精确分组。
	turnSourceHeader = "header"
	// turnSourceInferred 表示轮次键来自会话标识 + 最新真人提问及其序号的推断。
	turnSourceInferred = "inferred"
)

// turnInfo 是一次请求的轮次判定结果：Key 为 64 位小写十六进制分组键（单条请求也非空）；
// Source 为 header / inferred / 空（单条）；TurnID 仅 header 来源有值；SessionID 为清洗后的
// 原始会话标识（仅展示），SessionKey 为按 API Key 作用域的 64 位小写十六进制会话分组键
// （无会话标识时两者均为空）；ParentSessionID 为清洗后的父会话标识（仅 subagent 场景，否则为空）。
type turnInfo struct {
	Key             string
	Source          string
	TurnID          string
	SessionKey      string
	SessionID       string
	ParentSessionID string
}

// turnRecorder 是每请求的轮次结果持有者，挂在 context 上供后续记账读取。
// 互斥锁保护写入与并发读取（后台/流式协程可能在请求处理中途读取）。
type turnRecorder struct {
	mu   sync.Mutex
	info turnInfo
}

// turnHeaderKey 是 turnRecorder 的 context 键（空结构体避免跨包冲突）。
type turnHeaderKey struct{}

// turnInfoContextKey 是 withTurnInfo 注入固定轮次结果的 context 键。
type turnInfoContextKey struct{}

// computeTurnInfo 判定一次请求的轮次并附加会话字段：先由 classifyTurn 得到轮次（其字段取值
// 不受会话解析影响），再独立解析会话标识；解析出合法会话标识时填充 SessionID 与按 API Key
// 作用域的 SessionKey。会话字段独立于轮次分类，单条轮次的请求同样会记录会话。
func computeTurnInfo(r *http.Request, apiKeyID uint, kind IngressKind, reqBody map[string]any) turnInfo {
	info := classifyTurn(r, apiKeyID, kind, reqBody)
	if sessionID := resolveSessionID(r, kind, reqBody); sessionID != "" {
		info.SessionID = sessionID
		info.SessionKey = sessionGroupKey(apiKeyID, sessionID)
		if parentID := resolveParentSessionID(r, kind, reqBody); parentID != "" && parentID != sessionID {
			info.ParentSessionID = parentID
		}
	}
	return info
}

// classifyTurn 按优先级判定一次请求的轮次（不解析会话字段）：
//  1. X-Conversation-Request-ID 去空白后非空且不超长 → header 精确分组；
//  2. Codex 请求（chat 形态入口）：非辅助请求且有客户端 turn_id 时按 thread_id + turn_id 精确
//     分组（不受 Responses previous_response_id / conversation 续接限制）；无 turn_id 时按
//     会话与最新真人提问兜底推断，辅助请求与无法推断的请求按单条；
//  3. 仅 chat 形态入口、非 Responses 有状态续接、会话标识非空：DSH 请求按会话与开轮消息
//     推断（忽略 DSH 注入消息，辅助请求按单条），omp 请求按会话与最新真人提问推断
//     （忽略内联工具输出、失败反馈与注入/辅助消息），claude-cli 请求按 Claude Code 的
//     会话标识与真人提问推断（忽略本地命令/工具注入消息，辅助请求按单条），pi 请求按
//     会话与真人提问推断（忽略注入的上下文与辅助消息），kilo-code 请求按 Kilo Code 的会话
//     标识与真人提问推断（忽略环境详情与辅助请求），其余请求按最新真人提问推断
//     → inferred 推断分组（ident = sha256(开轮消息/最新真人提问文本) + ":" + 序号）；
//  4. 其余 → 单条：Source/TurnID 为空、Key 为随机每请求键（实时入口等非 chat kind 走此路径）。
func classifyTurn(r *http.Request, apiKeyID uint, kind IngressKind, reqBody map[string]any) turnInfo {
	if id := turnHeaderID(r); id != "" {
		return turnInfo{
			Key:    turnGroupKey(apiKeyID, routeSessionKey(r), turnSourceHeader, id),
			Source: turnSourceHeader,
			TurnID: id,
		}
	}
	if kind == KindChat && isCodexRequest(r, reqBody) {
		return codexTurnInfo(apiKeyID, kind, r, reqBody)
	}
	if kind == KindChat && !isStatefulResponsesRequest(r, reqBody) {
		if isOMPRequest(r) {
			session := routeSessionKey(r)
			if session == "" {
				session = ompSessionKey(r, reqBody)
			}
			if session != "" {
				if ident, ok := ompTurnIdentity(reqBody, kind); ok {
					return turnInfo{
						Key:    turnGroupKey(apiKeyID, session, turnSourceInferred, ident),
						Source: turnSourceInferred,
					}
				}
			}
			return turnInfo{Key: newSingleTurnKey()}
		}
		if isDSHRequest(r) {
			session := routeSessionKey(r)
			if session == "" {
				session = dshSessionKey(r, reqBody)
			}
			if session != "" {
				if ident, ok := dshTurnIdentity(reqBody, kind); ok {
					return turnInfo{
						Key:    turnGroupKey(apiKeyID, session, turnSourceInferred, ident),
						Source: turnSourceInferred,
					}
				}
			}
			return turnInfo{Key: newSingleTurnKey()}
		}
		if isClaudeCodeRequest(r) {
			return claudeTurnInfo(apiKeyID, r, reqBody)
		}
		if isPiRequest(r) {
			return piTurnInfo(apiKeyID, r, reqBody)
		}
		if isKiloCodeRequest(r) {
			return kiloCodeTurnInfo(apiKeyID, r, reqBody)
		}
		if session := routeSessionKey(r); session != "" {
			if text, ordinal := latestHumanAskWithOrdinal(reqBody, kind); text != "" {
				sum := sha256.Sum256([]byte(text))
				ident := hex.EncodeToString(sum[:]) + ":" + strconv.Itoa(ordinal)
				return turnInfo{
					Key:    turnGroupKey(apiKeyID, session, turnSourceInferred, ident),
					Source: turnSourceInferred,
				}
			}
		}
	}
	return turnInfo{Key: newSingleTurnKey()}
}

// resolveSessionID 解析请求的原始会话标识（用于会话分组与展示），不含辅助请求、有状态 Responses
// 或轮次 identity 判断：先按 settings.session_identify_rules 的有序规则（按上下文 Agent 作用域）
// 读取请求头，命中非空值即采用；全部未命中且入口为 chat 形态时，回退既有客户端请求体会话来源
// （Codex client_metadata、Claude Code metadata 与各客户端 prompt_cache_key）；最后经
// sanitizeSessionID 清洗，不合法按缺失处理。
func resolveSessionID(r *http.Request, kind IngressKind, reqBody map[string]any) string {
	if r == nil {
		return ""
	}
	ctx := r.Context()
	agent := agentFromContext(ctx)
	var id string
	if resolver := sessionResolverFromContext(ctx); resolver != nil {
		id = resolver.ResolveSessionID(agent, r.Header.Get)
	} else {
		id = agentua.DefaultSessionRules().ResolveSessionID(agent, r.Header.Get)
	}
	if id != "" {
		return sanitizeSessionID(id)
	}
	if kind == KindChat {
		id = clientBodySessionID(r, reqBody)
	}
	return sanitizeSessionID(id)
}

// resolveParentSessionID 解析请求的父会话标识（subagent 场景）：先按 settings.session_identify_rules
// 的 parent_header 有序规则（按上下文 Agent 作用域）取值，命中非空值即采用；全部未命中且入口为
// chat 形态时回退 Codex 请求体的 parent_thread_id/parent_session_id（subagent 再回退根 session_id）；
// 最后经 sanitizeSessionID 清洗，不合法按缺失处理。无父会话信息时返回空串。
func resolveParentSessionID(r *http.Request, kind IngressKind, reqBody map[string]any) string {
	if r == nil {
		return ""
	}
	ctx := r.Context()
	agent := agentFromContext(ctx)
	var id string
	if resolver := sessionResolverFromContext(ctx); resolver != nil {
		id = resolver.ResolveParentSessionID(agent, r.Header.Get)
	} else {
		id = agentua.DefaultSessionRules().ResolveParentSessionID(agent, r.Header.Get)
	}
	if id != "" {
		return sanitizeSessionID(id)
	}
	if kind == KindChat {
		id = clientBodyParentSessionID(r, reqBody)
	}
	return sanitizeSessionID(id)
}

// clientBodyParentSessionID 从请求体解析既有客户端的父会话兜底标识（仅在配置的父会话头规则全部
// 未命中时调用，且只用于 chat 形态入口）：Codex 取父 thread/session 标识，subagent 无父字段时
// 回退根 session_id（顶层 subagent 的父会话即根会话）。
func clientBodyParentSessionID(r *http.Request, reqBody map[string]any) string {
	if !isCodexRequest(r, reqBody) {
		return ""
	}
	meta := codexTurnMetadata(r, reqBody)
	if id := cleanCodexID(meta.parentThreadID); id != "" {
		return id
	}
	if id := cleanCodexID(meta.parentSessionID); id != "" {
		return id
	}
	if meta.threadSource == "subagent" {
		return cleanCodexID(meta.sessionID)
	}
	return ""
}

// clientBodySessionID 从请求体解析既有客户端的会话兜底标识（仅在配置的会话头规则全部未命中时
// 调用，且只用于 chat 形态入口）。Codex 取 client_metadata / x-codex-turn-metadata 的
// thread_id/session_id，Claude Code 取 metadata 的 session_id，随后各既有客户端再回退 prompt_cache_key。
func clientBodySessionID(r *http.Request, reqBody map[string]any) string {
	switch {
	case isCodexRequest(r, reqBody):
		meta := codexTurnMetadata(r, reqBody)
		if id := cleanCodexID(meta.threadID); id != "" {
			return id
		}
		if id := cleanCodexID(meta.sessionID); id != "" {
			return id
		}
		return promptCacheKeySession(reqBody)
	case isClaudeCodeRequest(r):
		if id := claudeMetadataSessionID(reqBody); id != "" {
			return id
		}
		return promptCacheKeySession(reqBody)
	case isOMPRequest(r), isDSHRequest(r), isPiRequest(r), isKiloCodeRequest(r):
		return promptCacheKeySession(reqBody)
	}
	return ""
}

// promptCacheKeySession 读取请求体 prompt_cache_key 作为会话标识（去空白；空、超长或非字符串按缺失处理）。
func promptCacheKeySession(reqBody map[string]any) string {
	key, ok := reqBody["prompt_cache_key"].(string)
	if !ok {
		return ""
	}
	key = strings.TrimSpace(key)
	if key == "" || len(key) > maxSessionIDLen {
		return ""
	}
	return key
}

// sanitizeSessionID 规范化会话标识并拒绝不合法值：去空白后为空、超长、非合法 UTF-8 或含任意
// C0/DEL 控制字节时返回 ""（按缺失处理），否则返回去空白后的标识。
func sanitizeSessionID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > maxSessionIDLen || !utf8.ValidString(id) {
		return ""
	}
	for i := 0; i < len(id); i++ {
		if b := id[i]; b < 0x20 || b == 0x7f {
			return ""
		}
	}
	return id
}

// sessionGroupKey 计算会话分组键：JSON 数组 [apiKeyID, sessionID] 的 SHA-256 小写十六进制
// （64 字符）。独立于带 turn_source/turn_id 输入的 turnGroupKey，输入仅为 API Key 与清洗后
// 的会话标识。
func sessionGroupKey(apiKeyID uint, sessionID string) string {
	// 元素均为 JSON 基础类型，Marshal 不会失败。
	payload, _ := json.Marshal([]any{apiKeyID, sessionID})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// isDSHRequest 报告请求是否来自 DSH（User-Agent 产品 token 为 deepseek-harness 或 dsh，
// 与 agentua 默认规则的判定一致）。
func isDSHRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	ua := strings.ToLower(strings.TrimSpace(r.UserAgent()))
	return hasProductToken(ua, "deepseek-harness") || hasProductToken(ua, "dsh")
}

// isOMPRequest 报告请求是否来自 omp（User-Agent 产品 token 为 omp，格式 omp/<version>）。
func isOMPRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	return hasProductToken(strings.ToLower(strings.TrimSpace(r.UserAgent())), "omp")
}

// hasProductToken 判断小写 User-Agent 是否以指定产品 token 开头且后接分隔符或结尾。
func hasProductToken(ua, product string) bool {
	if !strings.HasPrefix(ua, product) {
		return false
	}
	if len(ua) == len(product) {
		return true
	}
	switch ua[len(product)] {
	case '-', '_', '/', ';', '(', ' ':
		return true
	}
	return false
}

// dshSessionKey 从 DSH 实际发送会话标识的位置解析会话键：优先既有会话头（X-Conversation-ID、
// x-deepseek-harness-session-id），其次 pi-ai 会话亲和头（session-id / session_id /
// x-client-request-id / x-session-id），最后请求体 prompt_cache_key。
func dshSessionKey(r *http.Request, reqBody map[string]any) string {
	return sessionKeyFromHeaders(r, reqBody, []string{"session-id", "session_id", "x-client-request-id", "x-session-id"})
}

// ompSessionKey 从 omp 实际发送会话标识的位置解析会话键：provider 会话头
// x-litellm-session-id 优先，其次通用会话亲和头（x-session-id / session-id / session_id /
// x-client-request-id / x-claude-code-session-id / x-opencode-session），最后请求体
// prompt_cache_key。
func ompSessionKey(r *http.Request, reqBody map[string]any) string {
	return sessionKeyFromHeaders(r, reqBody, []string{
		"x-litellm-session-id",
		"x-session-id",
		"session-id",
		"session_id",
		"x-client-request-id",
		"x-claude-code-session-id",
		"x-opencode-session",
	})
}

// sessionKeyFromHeaders 按顺序读取第一个非空会话头；超长直接返回 ""（忽略而非截断），
// 全部未命中时回退请求体 prompt_cache_key。
func sessionKeyFromHeaders(r *http.Request, reqBody map[string]any, headers []string) string {
	if r == nil {
		return ""
	}
	for _, header := range headers {
		id := strings.TrimSpace(r.Header.Get(header))
		if id == "" {
			continue
		}
		if len(id) > maxSessionIDLen {
			return ""
		}
		return id
	}
	if key, ok := reqBody["prompt_cache_key"].(string); ok {
		id := strings.TrimSpace(key)
		if id != "" && len(id) <= maxSessionIDLen {
			return id
		}
	}
	return ""
}

// dshTurnIdentity 按 DSH 的轮次语义从请求体提取轮次标识：忽略 DSH 注入的上下文与辅助请求，
// 以「开轮消息」（真人消息，或出现在模型最终回复之后、未被工具调用接续的 DSH 通知/代理消息）
// 为轮次起点；标识为最新开轮消息文本哈希 + 开轮序号。返回 false 表示该请求无法归入轮次
// （如会话标题、修复摘要、压缩摘要等辅助请求）。
func dshTurnIdentity(reqBody map[string]any, kind IngressKind) (string, bool) {
	openerText := ""
	openerCount := 0
	sawCompaction := false
	seenAssistant := false
	pendingTool := false
	consider := func(content any) {
		text := humanText(content)
		if text == "" {
			return
		}
		if strings.HasPrefix(text, dshCompactionInstructionPrefix) {
			sawCompaction = true
			return
		}
		switch dshUserTextKind(text) {
		case dshUserContext, dshUserAuxiliary:
			return
		case dshUserNotice:
			if seenAssistant && pendingTool {
				return
			}
		}
		openerText = text
		openerCount++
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
					switch typ {
					case "function_call":
						seenAssistant = true
						pendingTool = true
						continue
					case "function_call_output":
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
	if sawCompaction || openerCount == 0 {
		return "", false
	}
	sum := sha256.Sum256([]byte(openerText))
	return hex.EncodeToString(sum[:]) + ":" + strconv.Itoa(openerCount), true
}

// messageHasToolCall 报告 messages 形态的 assistant 消息是否包含工具调用（OpenAI tool_calls
// 或 Anthropic tool_use 块）。
func messageHasToolCall(msg map[string]any) bool {
	if calls, ok := msg["tool_calls"].([]any); ok && len(calls) > 0 {
		return true
	}
	blocks, ok := msg["content"].([]any)
	if !ok {
		return false
	}
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := block["type"].(string); typ == "tool_use" {
			return true
		}
	}
	return false
}

// ompTurnIdentity 按 omp 的轮次语义从请求体提取轮次标识：只看 role=user 中的真人提问，
// 忽略 omp 渲染在 user 消息里的内联工具输出/失败反馈、注入通知与辅助请求；以最新真人提问
// 文本哈希 + 提问序号作为标识。返回 false 表示请求没有真人提问（纯注入/辅助请求）。
func ompTurnIdentity(reqBody map[string]any, kind IngressKind) (string, bool) {
	openerText := ""
	openerCount := 0
	consider := func(content any) {
		text := humanText(content)
		if text == "" || ompInjectedUserText(text) {
			return
		}
		openerText = text
		openerCount++
	}
	if msgs, ok := reqBody["messages"].([]any); ok {
		for _, raw := range msgs {
			msg, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if role, _ := msg["role"].(string); role == "user" {
				consider(msg["content"])
			}
		}
	} else if kind == KindChat {
		switch input := reqBody["input"].(type) {
		case string:
			consider(input)
		case []any:
			for _, raw := range input {
				item, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if typ, _ := item["type"].(string); typ != "" && typ != "message" {
					continue
				}
				if role, _ := item["role"].(string); role == "user" {
					consider(item["content"])
				}
			}
		}
	}
	if openerCount == 0 {
		return "", false
	}
	sum := sha256.Sum256([]byte(openerText))
	return hex.EncodeToString(sum[:]) + ":" + strconv.Itoa(openerCount), true
}

// ompInjectedUserPrefixes 列出 omp 以 user 角色渲染、但不属于真人提问的消息前缀：内联工具
// 输出（各 dialect 的 result opener）、工具调用失败反馈、合成续跑、侧信道与压缩包装文本。
// `<system-reminder>` 块已由 humanText 剥离；`<system-notice>` 需区分用户插话。
var ompInjectedUserPrefixes = []string{
	// DeepSeek 内联工具结果/回答标记（omp 可能在其 `<` 后插入零宽空格）。
	"\x3c\uff5ctool\u2581output\u2581begin\uff5c\x3e",
	"\x3c\u200b\uff5ctool\u2581output\u2581begin\uff5c\x3e",
	"\x3c\uff5canswer\uff5c\x3e",
	"\x3c\u200b\uff5canswer\uff5c\x3e",
	// 其余 dialect 的结果标记。
	"<tool_response>",
	"<|tool_response>",
	"<function_results>",
	"<|im_system|>",
	"<|start|>functions.",
	"```tool_outputs",
	// omp 的工具协议失败反馈与注入/辅助标记。
	"Tool call failed:",
	"<system-injection>",
	"<title-request>",
	"<recap>",
	"<composer-prediction>",
	"<progress-check>",
	"Resume the user's latest intent.",
	"Active goal token budget reached.",
	"Continue active goal.",
	"<!-- Hidden continuation steer.",
	"Take this /btw side conversation into account:",
	"Ran `",
	"Ran Python:",
	"Images attached to ",
	"Prior model work/tool state available.",
	"Branch-return summary:",
	"Context replaced. The <handoff>",
	"Previous snapcompact archive source text:",
}

// ompInjectedUserText 报告一条 omp user 消息是否为非真人来源：`<system-notice>` 默认是
// 后台任务/诊断等代理通知，只有用户工作期间插话（User interjection during work）算真人提问。
func ompInjectedUserText(text string) bool {
	if strings.HasPrefix(text, "<system-notice>") {
		return !strings.Contains(text, "User interjection during work:")
	}
	for _, prefix := range ompInjectedUserPrefixes {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// isClaudeCodeRequest 报告请求是否来自 Claude Code CLI（User-Agent 产品 token 为 claude-cli）。
func isClaudeCodeRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	return hasProductToken(strings.ToLower(strings.TrimSpace(r.UserAgent())), "claude-cli")
}

// claudeTurnInfo 按 Claude Code 语义判定轮次：辅助请求（标题生成、安全监控、摘要）按单条；
// 会话标识优先取请求头 x-claude-code-session-id，其次请求体 metadata.user_id 内的 session_id；
// 在会话内按最新真人提问（忽略本地命令、工具结果与注入消息）分组。
func claudeTurnInfo(apiKeyID uint, r *http.Request, reqBody map[string]any) turnInfo {
	if claudeAuxiliaryRequest(reqBody) {
		return turnInfo{Key: newSingleTurnKey()}
	}
	session := routeSessionKey(r)
	if session == "" {
		session = claudeSessionKey(r, reqBody)
	}
	if session == "" {
		return turnInfo{Key: newSingleTurnKey()}
	}
	if ident, ok := claudeTurnIdentity(reqBody); ok {
		return turnInfo{
			Key:    turnGroupKey(apiKeyID, session, turnSourceInferred, ident),
			Source: turnSourceInferred,
		}
	}
	return turnInfo{Key: newSingleTurnKey()}
}

// claudeSessionKey 解析 Claude Code 的会话标识：x-claude-code-session-id 请求头优先（超长忽略
// 且不回退），其次请求体 metadata.user_id 的 session_id，最后 prompt_cache_key。
func claudeSessionKey(r *http.Request, reqBody map[string]any) string {
	if r != nil {
		id := strings.TrimSpace(r.Header.Get("x-claude-code-session-id"))
		if id != "" {
			if len(id) > maxSessionIDLen {
				return ""
			}
			return id
		}
	}
	if id := claudeMetadataSessionID(reqBody); id != "" {
		return id
	}
	if key, ok := reqBody["prompt_cache_key"].(string); ok {
		key = strings.TrimSpace(key)
		if key != "" && len(key) <= maxSessionIDLen {
			return key
		}
	}
	return ""
}

// claudeMetadataSessionID 从 Claude Code 请求体的 metadata.user_id（JSON 字符串或对象）内取
// session_id；同时兼容 metadata.session_id 直接值。
func claudeMetadataSessionID(reqBody map[string]any) string {
	meta, _ := reqBody["metadata"].(map[string]any)
	if meta == nil {
		return ""
	}
	var id string
	switch uid := meta["user_id"].(type) {
	case string:
		s := strings.TrimSpace(uid)
		if strings.HasPrefix(s, "{") {
			var obj map[string]any
			if err := json.Unmarshal([]byte(s), &obj); err == nil {
				id, _ = obj["session_id"].(string)
			}
		}
	case map[string]any:
		id, _ = uid["session_id"].(string)
	}
	if strings.TrimSpace(id) == "" {
		id, _ = meta["session_id"].(string)
	}
	id = strings.TrimSpace(id)
	if id == "" || len(id) > maxSessionIDLen {
		return ""
	}
	return id
}

// claudeAuxiliarySystemPrefixes 列出 Claude Code 内部辅助请求的系统提示起始句（标题生成、
// 安全监控与对话摘要）；这些请求不并入用户轮次。
var claudeAuxiliarySystemPrefixes = []string{
	"You are naming a coding session",
	"You are a security monitor for autonomous AI coding agents.",
	"You are a helpful AI assistant tasked with summarizing conversations.",
}

// claudeAuxiliaryRequest 报告请求是否为 Claude Code 的辅助请求：系统提示命中已知辅助提示。
func claudeAuxiliaryRequest(reqBody map[string]any) bool {
	for _, text := range systemTexts(reqBody["system"]) {
		for _, prefix := range claudeAuxiliarySystemPrefixes {
			if strings.HasPrefix(text, prefix) {
				return true
			}
		}
	}
	return false
}

// systemTexts 抽取 system 字段的文本块（字符串或 Anthropic text 块数组）。
func systemTexts(system any) []string {
	switch t := system.(type) {
	case string:
		if text := strings.TrimSpace(t); text != "" {
			return []string{text}
		}
	case []any:
		texts := make([]string, 0, len(t))
		for _, raw := range t {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := block["type"].(string); typ != "text" {
				continue
			}
			if text, ok := block["text"].(string); ok {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					texts = append(texts, trimmed)
				}
			}
		}
		return texts
	}
	return nil
}

// claudeTurnIdentity 按 Claude Code 的轮次语义从请求体提取轮次标识：按块读取 user 消息的
// 文本（跳过本地命令、工具结果与注入文本），以最新真人提问文本哈希 + 提问序号作为标识。
// 返回 false 表示请求没有真人提问（纯注入/辅助请求）。
func claudeTurnIdentity(reqBody map[string]any) (string, bool) {
	openerText := ""
	openerCount := 0
	msgs, ok := reqBody["messages"].([]any)
	if !ok {
		return "", false
	}
	for _, raw := range msgs {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "user" {
			continue
		}
		text := claudeHumanText(msg["content"])
		if text == "" {
			continue
		}
		openerText = text
		openerCount++
	}
	if openerCount == 0 {
		return "", false
	}
	sum := sha256.Sum256([]byte(openerText))
	return hex.EncodeToString(sum[:]) + ":" + strconv.Itoa(openerCount), true
}

// claudeHumanText 按块抽取 Claude Code user 消息中的真人提问：只取 text / input_text 块，
// 逐块剥离完整 reminder 块并跳过注入块，再拼接剩余文本。
func claudeHumanText(content any) string {
	switch t := content.(type) {
	case string:
		return claudeHumanBlockText(t)
	case []any:
		var b strings.Builder
		for _, raw := range t {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := block["type"].(string); typ != "text" && typ != "input_text" {
				continue
			}
			s, ok := block["text"].(string)
			if !ok {
				continue
			}
			if text := claudeHumanBlockText(s); text != "" {
				b.WriteString(text)
			}
		}
		return strings.TrimSpace(b.String())
	default:
		return ""
	}
}

// claudeHumanBlockText 处理单个文本块：剥离完整 reminder 后为空或命中注入前缀则视为非真人来源。
func claudeHumanBlockText(text string) string {
	text = strings.TrimSpace(stripSystemReminders(text))
	if text == "" || claudeInjectedUserText(text) {
		return ""
	}
	return text
}

// claudeInjectedUserPrefixes 列出 Claude Code 渲染在 user 角色、但不属于真人提问的消息前缀：
// 本地斜杠命令及其输出、命令提示、旧版本地命令 caveat、transcript 包装、工具加载提示等。
var claudeInjectedUserPrefixes = []string{
	"<local-command-caveat>",
	"<local-command-stdout>",
	"<local-command-stderr>",
	"<command-name>",
	"<command-message>",
	"<command-args>",
	"<command-stdout>",
	"<command-stderr>",
	"<transcript>",
	"</transcript>",
	"<user-prompt-submit-hook>",
	"<bash-stdout>",
	"<bash-stderr>",
	"Caveat: The messages below were generated by the user while running local commands.",
	"Tool loaded.",
}

func claudeInjectedUserText(text string) bool {
	for _, prefix := range claudeInjectedUserPrefixes {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// isPiRequest 报告请求是否来自 pi（User-Agent 产品 token 为 pi，如 pi/... pi-coding-agent）。
func isPiRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	return hasProductToken(strings.ToLower(strings.TrimSpace(r.UserAgent())), "pi")
}

// piTurnInfo 按 pi 语义判定轮次：辅助请求（下一条指令预测、上下文摘要）按单条；会话标识取
// 路由会话头、pi 会话亲和头或请求体 prompt_cache_key；在会话内按最新真人提问（忽略注入的
// 上下文消息，并从承接上下文消息末尾取回真实提问）分组。
func piTurnInfo(apiKeyID uint, r *http.Request, reqBody map[string]any) turnInfo {
	if piAuxiliaryRequest(reqBody) {
		return turnInfo{Key: newSingleTurnKey()}
	}
	session := routeSessionKey(r)
	if session == "" {
		session = piSessionKey(r, reqBody)
	}
	if session == "" {
		return turnInfo{Key: newSingleTurnKey()}
	}
	if ident, ok := piTurnIdentity(reqBody); ok {
		return turnInfo{
			Key:    turnGroupKey(apiKeyID, session, turnSourceInferred, ident),
			Source: turnSourceInferred,
		}
	}
	return turnInfo{Key: newSingleTurnKey()}
}

// piSessionKey 解析 pi 的会话标识：pi 会话亲和头（x-session-id / session-id / session_id /
// x-client-request-id / x-session-affinity / x-opencode-session）优先，最后请求体
// prompt_cache_key。
func piSessionKey(r *http.Request, reqBody map[string]any) string {
	return sessionKeyFromHeaders(r, reqBody, []string{
		"x-session-id",
		"session-id",
		"session_id",
		"x-client-request-id",
		"x-session-affinity",
		"x-opencode-session",
	})
}

// piAuxiliarySystemPrefixes 列出 pi 内部辅助请求的系统提示起始句（下一条指令预测与上下文摘要）；
// 这些请求不并入用户轮次。
var piAuxiliarySystemPrefixes = []string{
	"You predict the user's single most logical next instruction to a coding agent",
	"You are a context summarization assistant.",
}

// piAuxiliaryRequest 报告请求是否为 pi 的辅助请求：顶部 system 或 messages 内 system/developer
// 消息的文本命中已知辅助提示。
func piAuxiliaryRequest(reqBody map[string]any) bool {
	for _, text := range bodySystemTexts(reqBody) {
		for _, prefix := range piAuxiliarySystemPrefixes {
			if strings.HasPrefix(text, prefix) {
				return true
			}
		}
	}
	return false
}

// bodySystemTexts 抽取顶部 system 字段与 messages 中 system/developer 消息的文本块。
func bodySystemTexts(reqBody map[string]any) []string {
	texts := append([]string(nil), systemTexts(reqBody["system"])...)
	msgs, _ := reqBody["messages"].([]any)
	for _, raw := range msgs {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "system" && role != "developer" {
			continue
		}
		texts = append(texts, systemTexts(msg["content"])...)
	}
	return texts
}

// piTurnIdentity 按 pi 的轮次语义从请求体提取轮次标识：只看 role=user 中的真人提问，
// 忽略注入的上下文消息，以最新真人提问文本哈希 + 提问序号作为标识。返回 false 表示请求
// 没有真人提问（纯注入/辅助请求）。
func piTurnIdentity(reqBody map[string]any) (string, bool) {
	openerText := ""
	openerCount := 0
	msgs, ok := reqBody["messages"].([]any)
	if !ok {
		return "", false
	}
	for _, raw := range msgs {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "user" {
			continue
		}
		text := piHumanText(msg["content"])
		if text == "" {
			continue
		}
		openerText = text
		openerCount++
	}
	if openerCount == 0 {
		return "", false
	}
	sum := sha256.Sum256([]byte(openerText))
	return hex.EncodeToString(sum[:]) + ":" + strconv.Itoa(openerCount), true
}

// piPriorContextPrefix 是 Pi 承接上一 Agent 对话时注入的上下文消息起始前缀。
const piPriorContextPrefix = "[Conversation context carried over from an earlier agent in this chat."

// piPriorContextEndPrefix 是承接上下文结束标记的起始部分，标记后的内容才是本次用户真实提问。
const piPriorContextEndPrefix = "[End of prior conversation context. Respond to the user"

// piHumanText 抽取 pi user 消息中的真人提问：剥离 reminder 后若为承接上下文消息，只取结束标记
// 之后的真实提问；命中注入前缀的消息视为非真人来源。
func piHumanText(content any) string {
	text := humanText(content)
	if text == "" {
		return ""
	}
	if strings.HasPrefix(text, piPriorContextPrefix) {
		idx := strings.LastIndex(text, piPriorContextEndPrefix)
		if idx < 0 {
			return ""
		}
		rest := text[idx:]
		end := strings.Index(rest, "]")
		if end < 0 {
			return ""
		}
		text = strings.TrimSpace(rest[end+1:])
		if text == "" {
			return ""
		}
	}
	if piInjectedUserText(text) {
		return ""
	}
	return text
}

// piInjectedUserPrefixes 列出 pi 渲染在 user 角色、但不属于真人提问的注入上下文前缀
// （Hindsight / 记忆页、技能上下文与运行时快照等）。
var piInjectedUserPrefixes = []string{
	"<system-reminder>",
	"<skill_content",
	"<hindsight_",
	"<wenyuan_",
	"Current runtime context. This snapshot supersedes earlier runtime-context snapshots.",
	"Time sampled while preparing turn ",
	"[Conversation context carried over from an earlier agent in this chat.",
}

func piInjectedUserText(text string) bool {
	for _, prefix := range piInjectedUserPrefixes {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// isKiloCodeRequest 报告请求是否来自 Kilo Code（User-Agent 产品 token 为 kilo-code）。
func isKiloCodeRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	return hasProductToken(strings.ToLower(strings.TrimSpace(r.UserAgent())), "kilo-code")
}

// kiloCodeTurnInfo 按 Kilo Code 语义判定轮次：标题生成、上下文压缩与对话摘要等辅助请求按
// 单条；会话标识优先路由会话头，其次 Kilo 会话头或请求体 prompt_cache_key；会话内按最新
// 真人提问（忽略合成环境详情、系统提醒与内部注入消息）分组。
func kiloCodeTurnInfo(apiKeyID uint, r *http.Request, reqBody map[string]any) turnInfo {
	if kiloAuxiliaryRequest(reqBody) {
		return turnInfo{Key: newSingleTurnKey()}
	}
	session := routeSessionKey(r)
	if session == "" {
		session = kiloSessionKey(r, reqBody)
	}
	if session == "" {
		return turnInfo{Key: newSingleTurnKey()}
	}
	if ident, ok := kiloTurnIdentity(reqBody); ok {
		return turnInfo{
			Key:    turnGroupKey(apiKeyID, session, turnSourceInferred, ident),
			Source: turnSourceInferred,
		}
	}
	return turnInfo{Key: newSingleTurnKey()}
}

// kiloSessionKey 解析 Kilo Code 的会话标识：x-session-id 优先（Kilo 同时发送等值的
// x-session-affinity），其次 session-id / session_id / x-opencode-session /
// x-client-request-id / x-kilocode-taskid，最后请求体 prompt_cache_key。
func kiloSessionKey(r *http.Request, reqBody map[string]any) string {
	return sessionKeyFromHeaders(r, reqBody, []string{
		"x-session-id",
		"x-session-affinity",
		"session-id",
		"session_id",
		"x-opencode-session",
		"x-client-request-id",
		"x-kilocode-taskid",
	})
}

// kiloAuxiliarySystemPrefixes 列出 Kilo Code 内部辅助请求的系统提示起始句（会话标题、上下文
// 压缩与摘要）；这些请求不并入用户轮次。
var kiloAuxiliarySystemPrefixes = []string{
	"You are a title generator.",
	"You are a context summarization agent.",
	"Summarize what was done in this conversation.",
}

// kiloAuxiliaryRequest 报告请求是否为 Kilo Code 的辅助请求：顶部 system 或 messages 内
// system/developer 消息的文本命中已知辅助提示。
func kiloAuxiliaryRequest(reqBody map[string]any) bool {
	for _, text := range bodySystemTexts(reqBody) {
		for _, prefix := range kiloAuxiliarySystemPrefixes {
			if strings.HasPrefix(text, prefix) {
				return true
			}
		}
	}
	return false
}

// kiloTurnIdentity 按 Kilo Code 的轮次语义从请求体提取轮次标识：只看 role=user 中的真人
// 提问，忽略合成环境详情与内部注入消息，以最新真人提问文本哈希 + 提问序号作为标识。返回
// false 表示请求没有真人提问（纯注入/辅助请求）。
func kiloTurnIdentity(reqBody map[string]any) (string, bool) {
	openerText := ""
	openerCount := 0
	msgs, ok := reqBody["messages"].([]any)
	if !ok {
		return "", false
	}
	for _, raw := range msgs {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "user" {
			continue
		}
		text := kiloHumanText(msg["content"])
		if text == "" {
			continue
		}
		openerText = text
		openerCount++
	}
	if openerCount == 0 {
		return "", false
	}
	sum := sha256.Sum256([]byte(openerText))
	return hex.EncodeToString(sum[:]) + ":" + strconv.Itoa(openerCount), true
}

// kiloInjectedUserPrefixes 列出 Kilo Code 以 user 角色注入、但不属于真人提问的消息前缀：
// 达到最大步数后的强制收尾提示与后台任务工具输出后的续跑提示。
var kiloInjectedUserPrefixes = []string{
	"CRITICAL - MAXIMUM STEPS REACHED",
	"Summarize the task tool output above and continue with your task.",
}

// kiloHumanText 抽取 Kilo Code user 消息中的真人提问：只取 text / input_text 块，剥离
// <system-reminder> 与合成的 <environment_details> 上下文，跳过内部注入消息。
func kiloHumanText(content any) string {
	switch t := content.(type) {
	case string:
		return kiloHumanBlockText(t)
	case []any:
		var b strings.Builder
		for _, raw := range t {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := block["type"].(string); typ != "text" && typ != "input_text" {
				continue
			}
			s, ok := block["text"].(string)
			if !ok {
				continue
			}
			if text := kiloHumanBlockText(s); text != "" {
				b.WriteString(text)
			}
		}
		return strings.TrimSpace(b.String())
	default:
		return ""
	}
}

// kiloHumanBlockText 处理单个文本块：剥离环境详情与系统提醒后为空或命中注入前缀则视为
// 非真人来源。
func kiloHumanBlockText(text string) string {
	text = strings.TrimSpace(stripSystemReminders(stripKiloEnvironmentDetails(text)))
	if text == "" {
		return ""
	}
	for _, prefix := range kiloInjectedUserPrefixes {
		if strings.HasPrefix(text, prefix) {
			return ""
		}
	}
	return text
}

// stripKiloEnvironmentDetails 删除 Kilo Code 合成的 <environment_details>...</environment_details>
// 块；不闭合的开标签保留原文，块外文本保留。
func stripKiloEnvironmentDetails(s string) string {
	const openTag, closeTag = "<environment_details>", "</environment_details>"
	lower := strings.ToLower(s)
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

// isCodexRequest 报告请求是否来自 Codex：User-Agent 产品 token 为 codex（codex_cli_rs /
// codex-tui / codex_exec / Codex Desktop 等），或带 Codex 的 originator / x-codex-turn-metadata。
func isCodexRequest(r *http.Request, reqBody map[string]any) bool {
	if r != nil {
		ua := strings.ToLower(strings.TrimSpace(r.UserAgent()))
		if hasProductToken(ua, "codex") {
			return true
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("originator"))), "codex") {
			return true
		}
		if strings.TrimSpace(r.Header.Get("x-codex-turn-metadata")) != "" {
			return true
		}
	}
	cm, _ := reqBody["client_metadata"].(map[string]any)
	if cm == nil {
		return false
	}
	if originator, ok := cm["originator"].(string); ok &&
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(originator)), "codex") {
		return true
	}
	if meta, ok := cm["x-codex-turn-metadata"].(string); ok && strings.TrimSpace(meta) != "" {
		return true
	}
	return false
}

// codexTurnMeta 是从 Codex 请求元数据合并出的轮次相关字段。Codex 以请求体
// client_metadata["x-codex-turn-metadata"] 为权威快照，扁平 client_metadata 键与 HTTP
// x-codex-turn-metadata 头是其兼容投影。
type codexTurnMeta struct {
	turnID          string
	threadID        string
	sessionID       string
	parentThreadID  string
	parentSessionID string
	requestKind     string
	threadSource    string
	turnTrigger     string
}

// apply 把非空字段合并进 m，后写入的非空值覆盖先写入的同名值。
func (m *codexTurnMeta) apply(fields map[string]any) {
	if fields == nil {
		return
	}
	for _, kv := range []struct {
		key string
		dst *string
	}{
		{"turn_id", &m.turnID},
		{"thread_id", &m.threadID},
		{"session_id", &m.sessionID},
		{"parent_thread_id", &m.parentThreadID},
		{"parent_session_id", &m.parentSessionID},
		{"request_kind", &m.requestKind},
		{"thread_source", &m.threadSource},
		{"turn_trigger", &m.turnTrigger},
	} {
		if s, ok := fields[kv.key].(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				*kv.dst = s
			}
		}
	}
}

// codexMetaObject 把元数据字段解析为 JSON 对象：兼容 JSON 字符串（Codex 的
// x-codex-turn-metadata 为 JSON 编码字符串）与直接对象两种形态；解析失败返回 nil。
func codexMetaObject(v any) map[string]any {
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

// cleanCodexID 校验元数据标识：去空白后非空且不超长，否则返回 ""（超长忽略而非截断）。
func cleanCodexID(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxSessionIDLen {
		return ""
	}
	return s
}

// codexTurnMetadata 合并 Codex 请求的元数据快照：请求体 client_metadata 扁平键、HTTP
// x-codex-turn-metadata 头与 client_metadata["x-codex-turn-metadata"] JSON 串，后写入的非空值
// 覆盖先写入的同名值。
func codexTurnMetadata(r *http.Request, reqBody map[string]any) codexTurnMeta {
	var meta codexTurnMeta
	cm, _ := reqBody["client_metadata"].(map[string]any)
	meta.apply(cm)
	if r != nil {
		meta.apply(codexMetaObject(r.Header.Get("x-codex-turn-metadata")))
	}
	if cm != nil {
		meta.apply(codexMetaObject(cm["x-codex-turn-metadata"]))
	}
	return meta
}

// codexSessionID 解析 Codex 的会话标识（不含辅助请求判断）：client_metadata 的 thread_id
// 优先，其次 session_id，最后会话亲和头（thread-id / session-id / session_id /
// x-client-request-id）与请求体 prompt_cache_key。
func codexSessionID(r *http.Request, reqBody map[string]any) string {
	meta := codexTurnMetadata(r, reqBody)
	if id := cleanCodexID(meta.threadID); id != "" {
		return id
	}
	if id := cleanCodexID(meta.sessionID); id != "" {
		return id
	}
	return sessionKeyFromHeaders(r, reqBody, []string{"thread-id", "session-id", "session_id", "x-client-request-id"})
}

// codexTurnInfo 按 Codex 语义判定轮次：辅助请求按单条；有客户端 turn_id 时以 thread_id
// （缺省回退 session_id）+ turn_id 分组；无 turn_id 时在会话标识下按最新真人提问兜底推断。
func codexTurnInfo(apiKeyID uint, kind IngressKind, r *http.Request, reqBody map[string]any) turnInfo {
	meta := codexTurnMetadata(r, reqBody)
	meta.turnID = cleanCodexID(meta.turnID)
	meta.threadID = cleanCodexID(meta.threadID)
	meta.sessionID = cleanCodexID(meta.sessionID)

	// 预热、上下文压缩、记忆整理与起标题属于辅助请求，不并入用户轮次。
	switch meta.requestKind {
	case "prewarm", "compaction", "memory":
		return turnInfo{Key: newSingleTurnKey()}
	}
	switch meta.threadSource {
	case "thread_title", "memory_consolidation":
		return turnInfo{Key: newSingleTurnKey()}
	}
	switch meta.turnTrigger {
	case "thread_title", "memory_consolidation":
		return turnInfo{Key: newSingleTurnKey()}
	}

	session := routeSessionKey(r)
	if session == "" {
		session = meta.threadID
	}
	if session == "" {
		session = meta.sessionID
	}
	if session == "" {
		// Codex 的 x-client-request-id 取值为 thread_id（会话级），与 thread-id / session-id 同类；
		// 全部未命中时由 sessionKeyFromHeaders 回退请求体 prompt_cache_key。
		session = sessionKeyFromHeaders(r, reqBody, []string{"thread-id", "session-id", "session_id", "x-client-request-id"})
	}

	if meta.turnID != "" {
		return turnInfo{
			Key:    turnGroupKey(apiKeyID, session, turnSourceInferred, meta.turnID),
			Source: turnSourceInferred,
		}
	}
	if session != "" {
		if ident, ok := codexTurnIdentity(reqBody, kind); ok {
			return turnInfo{
				Key:    turnGroupKey(apiKeyID, session, turnSourceInferred, ident),
				Source: turnSourceInferred,
			}
		}
	}
	return turnInfo{Key: newSingleTurnKey()}
}

// codexTurnIdentity 在无 turn_id 时从请求体提取最新真人提问与提问序号：跳过 Codex 以 user
// 角色渲染的上下文包装（AGENTS.md 指令、environment_context、turn_aborted 等），保留真实提问
// （含 Codex Desktop 引用聊天包装 "## Referenced chats with Codex:" 内嵌的用户请求）。
func codexTurnIdentity(reqBody map[string]any, kind IngressKind) (string, bool) {
	openerText := ""
	openerCount := 0
	consider := func(content any) {
		text := humanText(content)
		if text == "" || codexInjectedUserText(text) {
			return
		}
		openerText = text
		openerCount++
	}
	if msgs, ok := reqBody["messages"].([]any); ok {
		for _, raw := range msgs {
			msg, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if role, _ := msg["role"].(string); role == "user" {
				consider(msg["content"])
			}
		}
	} else if kind == KindChat {
		switch input := reqBody["input"].(type) {
		case string:
			consider(input)
		case []any:
			for _, raw := range input {
				item, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if typ, _ := item["type"].(string); typ != "" && typ != "message" {
					continue
				}
				if role, _ := item["role"].(string); role == "user" {
					consider(item["content"])
				}
			}
		}
	}
	if openerCount == 0 {
		return "", false
	}
	sum := sha256.Sum256([]byte(openerText))
	return hex.EncodeToString(sum[:]) + ":" + strconv.Itoa(openerCount), true
}

// codexInjectedUserPrefixes 列出 Codex 渲染在 user 角色、但不属于真人提问的上下文片段起始标记
// （口径对齐 Codex contextual user fragment 标签）。
var codexInjectedUserPrefixes = []string{
	"# AGENTS.md instructions",
	"<INSTRUCTIONS>",
	"<user_instructions>",
	"<environment_context>",
	"<turn_aborted>",
	"<user_shell_command>",
	"<subagent_notification>",
	"<codex_internal_context>",
}

func codexInjectedUserText(text string) bool {
	for _, prefix := range codexInjectedUserPrefixes {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// DSH 注入消息的分类：上下文、通知/代理消息、辅助请求与真人消息。
const (
	dshUserHuman = iota
	dshUserContext
	dshUserNotice
	dshUserAuxiliary
)

// DSH 注入的上下文消息前缀（system-reminder 块外的其余形态）。
var dshUserContextPrefixes = []string{
	"<skill_content",
	"<hindsight_",
	"<wenyuan_",
	"Current runtime context. This snapshot supersedes earlier runtime-context snapshots.",
	"Time sampled while preparing turn ",
}

// DSH 注入的通知/代理消息前缀：非真人来源，但在模型最终回复之后出现时可以开启新轮。
var dshUserNoticePrefixes = []string{
	"Background subagent ",
	"background job ",
	"The working directory changed from ",
	"This is an automatically generated checkpoint condensing an earlier span of the conversation",
	"[model changed: ",
	"The user changed the approval policy from ",
	"The approval policy changed from ",
	"You are repeating the exact same tool call with identical arguments.",
	"The Harness was restarted while you were working in this session. The user wants you to continue ",
	"<goal_round>",
	"Team message from ",
}

// DSH 辅助模型请求的指令前缀：不属用户提问；会话标题、修复摘要等无对话历史的请求不归轮。
var dshUserAuxiliaryPrefixes = []string{
	"Write a Timeline report for ",
	"Repair the draft to meet the format and writing rules.",
	"Generate the session title from this JSON array of human messages:",
}

// dshCompactionInstructionPrefix 是 DSH 压缩摘要请求的最后一条用户指令；压缩请求按单条处理。
const dshCompactionInstructionPrefix = "You are performing a CONTEXT CHECKPOINT COMPACTION."

// dshUserTextKind 按 DSH 注入消息形态对一条用户消息文本分类（HTTP 请求体不含 message source，
// 只能按 DSH 渲染出的消息前缀识别）；未匹配任何注入形态的视为真人消息。
func dshUserTextKind(text string) int {
	for _, prefix := range dshUserContextPrefixes {
		if strings.HasPrefix(text, prefix) {
			return dshUserContext
		}
	}
	for _, prefix := range dshUserAuxiliaryPrefixes {
		if strings.HasPrefix(text, prefix) {
			return dshUserAuxiliary
		}
	}
	for _, prefix := range dshUserNoticePrefixes {
		if strings.HasPrefix(text, prefix) {
			return dshUserNotice
		}
	}
	if strings.HasPrefix(text, "The working directory ") && strings.Contains(text, " is unavailable. The working directory is now ") {
		return dshUserNotice
	}
	for _, prefix := range []string{"Agent ", "Session "} {
		if !strings.HasPrefix(text, prefix) {
			continue
		}
		rest := text[len(prefix):]
		if i := strings.Index(rest, " sent a message: "); i >= 0 && i <= 128 {
			return dshUserNotice
		}
	}
	return dshUserHuman
}

// isStatefulResponsesRequest 报告请求是否为 Responses 仅凭 previous_response_id /
// conversation 续接的形态。规格 §3 把这类请求列为非目标：无轮次头时按单条，
// 既不从原始请求体推断，也不使用服务端合并后的历史。
func isStatefulResponsesRequest(r *http.Request, reqBody map[string]any) bool {
	if r == nil || ingressFormat(r) != ingressResponses {
		return false
	}
	previousID, conversationID := responsesContinuationFields(reqBody)
	return previousID != "" || conversationID != ""
}

// latestHumanAskWithOrdinal 抽取最新人类输入文本及其提问序号（到该消息为止含自身的
// 非空真人提问条数）。抽取口径与 latestHumanAsk 完全一致：
//  1. 有 messages（对所有 kind 生效）时，取文本非空的 role=user 消息中最后一条的文本，
//     序号为到它为止（含）的非空真人提问条数；humanText 只取 text / input_text 块、
//     跳过 tool_result、剥离完整 reminder 块；找不到返回 ("", 0)（不回退到 input）。
//  2. 没有 messages、且 kind == KindChat、且有 input（Responses 原生形状）时：字符串 input
//     按 humanText 取文本、序号 1；item 数组取 type 为空或 "message" 且 role=user 的 item 中
//     文本非空的最后一条，content 同样按 humanText 取文本，其余 item 跳过。
//  3. 其余（含嵌入/生图/重排入口的 input）返回 ("", 0)。
func latestHumanAskWithOrdinal(reqBody map[string]any, kind IngressKind) (text string, ordinal int) {
	if msgs, ok := reqBody["messages"].([]any); ok {
		for _, raw := range msgs {
			msg, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if role, _ := msg["role"].(string); role != "user" {
				continue
			}
			t := humanText(msg["content"])
			if t == "" {
				continue
			}
			ordinal++
			text = t
		}
		return text, ordinal
	}
	if kind != KindChat {
		return "", 0
	}
	input, ok := reqBody["input"]
	if !ok {
		return "", 0
	}
	switch t := input.(type) {
	case string:
		if s := humanText(t); s != "" {
			return s, 1
		}
	case []any:
		for _, raw := range t {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := item["type"].(string); typ != "" && typ != "message" {
				continue
			}
			if role, _ := item["role"].(string); role != "user" {
				continue
			}
			s := humanText(item["content"])
			if s == "" {
				continue
			}
			ordinal++
			text = s
		}
	}
	return text, ordinal
}

// turnGroupKey 计算分组轮次键：JSON 数组 [apiKeyID, sessionKey, source, ident] 的 SHA-256
// 小写十六进制（64 字符）。JSON 数组编码避免字段拼接歧义。
func turnGroupKey(apiKeyID uint, sessionKey, source, ident string) string {
	// 元素均为 JSON 基础类型，Marshal 不会失败。
	payload, _ := json.Marshal([]any{apiKeyID, sessionKey, source, ident})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// singleTurnCounter 是 crypto/rand 失败时兜底键的原子计数器。
var singleTurnCounter atomic.Uint64

// newSingleTurnKey 生成单条请求的随机轮次键（32 字节小写十六进制）。
// crypto/rand 失败时退化为时间戳 + 原子计数器的 SHA-256。
func newSingleTurnKey() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err == nil {
		return hex.EncodeToString(buf)
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%d", time.Now().UnixNano(), singleTurnCounter.Add(1))))
	return hex.EncodeToString(sum[:])
}

// turnHeaderID 返回可用的外部轮次 ID：X-Conversation-Request-ID 去空白后非空且不超长，
// 否则返回 ""（超长忽略，不退到其他字段）。
func turnHeaderID(r *http.Request) string {
	id := routeTurnRequestID(r)
	if id == "" || len(id) > maxSessionIDLen {
		return ""
	}
	return id
}

// withTurnRecorder 把每请求的轮次持有者挂到 context 上。
func withTurnRecorder(ctx context.Context, rec *turnRecorder) context.Context {
	return context.WithValue(ctx, turnHeaderKey{}, rec)
}

// withTurnInfo 把固定的轮次结果挂到 context 上（后台任务脱离请求链后恢复用）。
func withTurnInfo(ctx context.Context, info turnInfo) context.Context {
	return context.WithValue(ctx, turnInfoContextKey{}, info)
}

// recordTurnInfo 判定并写入当前请求的轮次结果。未挂载持有者或已有结果时为空操作：
// chat 系入口在刚解析完原始请求体时先记录；resolve 阶段只用于非 chat 入口补记录，
// 不得用改写/转换/历史合并后的 body 覆盖已有结果。
func recordTurnInfo(ctx context.Context, r *http.Request, apiKeyID uint, kind IngressKind, reqBody map[string]any) {
	if ctx == nil {
		return
	}
	rec, ok := ctx.Value(turnHeaderKey{}).(*turnRecorder)
	if !ok || rec == nil {
		return
	}
	rec.mu.Lock()
	if rec.info.Key != "" {
		rec.mu.Unlock()
		return
	}
	rec.mu.Unlock()
	info := computeTurnInfo(r, apiKeyID, kind, reqBody)
	rec.mu.Lock()
	if rec.info.Key == "" {
		rec.info = info
	}
	rec.mu.Unlock()
}

// turnInfoFromContext 读取当前请求的轮次结果：持有者优先（活跃请求由 recordTurnInfo 更新），
// 没有持有者时读取 withTurnInfo 注入的固定值；都未挂载返回零值。
func turnInfoFromContext(ctx context.Context) turnInfo {
	if ctx == nil {
		return turnInfo{}
	}
	if rec, ok := ctx.Value(turnHeaderKey{}).(*turnRecorder); ok && rec != nil {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return rec.info
	}
	if info, ok := ctx.Value(turnInfoContextKey{}).(turnInfo); ok {
		return info
	}
	return turnInfo{}
}
