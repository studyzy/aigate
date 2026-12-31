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

// 本文件是轮次判定的纯函数与每请求上下文持有者：请求头优先分组；其余 chat 请求按声明表驱动
// 的规则（turn_profiles.go）抽取计入的真人用户消息，由通用引擎（turn_infer.go）按用户消息
// 序列推断分组；显式会话缺失时由 Agent 与首条真人提问派生 aigate-auto: 会话。辅助请求、有状态 Responses
// 续接、非 chat 入口或没有计入消息时生成随机的单条请求轮次键。轮次判定结果由用量记账消费，
// 并供路由决策频率（per_message）复用。

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/tencentcloud/aigate/internal/agentua"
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
	Key        string
	Source     string
	TurnID     string
	SessionKey string
	SessionID  string
	// SessionDerived 表示 SessionID 由首条计入消息派生（而非显式会话标识）。
	SessionDerived  bool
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

// computeTurnInfo 判定一次请求的轮次并附加会话字段：先解析显式会话标识，再由 classifyTurn
// 在该显式会话下判定轮次（显式会话缺失且推断命中时，classifyTurn 自行派生 aigate-auto: 会话并
// 填入 SessionID/SessionKey）；解析出合法显式会话标识时覆盖填充 SessionID、按 API Key 作用域的
// SessionKey 与 ParentSessionID，不用空值覆盖派生值。会话字段独立于轮次分类，单条轮次的请求同样
// 会记录会话。
func computeTurnInfo(r *http.Request, apiKeyID uint, kind IngressKind, reqBody map[string]any) turnInfo {
	sessionID := resolveSessionID(r, kind, reqBody)
	info := classifyTurn(r, apiKeyID, kind, reqBody, sessionID)
	if sessionID != "" {
		info.SessionID = sessionID
		info.SessionKey = sessionGroupKey(apiKeyID, sessionID)
		if parentID := resolveParentSessionID(r, kind, reqBody); parentID != "" && parentID != sessionID {
			info.ParentSessionID = parentID
		}
	}
	return info
}

// classifyTurn 按优先级判定一次请求的轮次（不解析会话字段）：
//  1. X-Conversation-Request-ID 去空白后非空且不超长 → header 精确分组（会话键沿用路由会话头）；
//  2. 非 chat 形态入口（实时入口等）→ 单条；
//  3. 声明表命中的客户端辅助请求（全局辅助系统提示词前缀或 profile 元数据辅助条件）→ 单条；
//  4. 客户端提供轮次 ID（如 Codex turn_id）→ 按会话标识 + turn_id 精确分组（不受 Responses
//     previous_response_id / conversation 续接限制）；
//  5. Responses 仅凭 previous_response_id / conversation 续接 → 单条：既不从原始请求体推断，
//     也不使用服务端合并后的历史；
//  6. 其余 chat 请求按声明表规则抽取计入的真人用户消息：命中整请求单条标记或没有计入消息 →
//     单条；否则按会话标识 + 计入消息序列哈希推断分组，显式会话缺失时由 Agent 与首条计入消息
//     派生 aigate-auto: 会话并同样填入 SessionID/SessionKey；
//  7. 其余 → 单条：Source/TurnID 为空、Key 为随机每请求键。
func classifyTurn(r *http.Request, apiKeyID uint, kind IngressKind, reqBody map[string]any, sessionID string) turnInfo {
	if id := turnHeaderID(r); id != "" {
		return turnInfo{
			Key:    turnGroupKey(apiKeyID, routeSessionKey(r), turnSourceHeader, id),
			Source: turnSourceHeader,
			TurnID: id,
		}
	}
	if kind != KindChat {
		return turnInfo{Key: newSingleTurnKey()}
	}
	p := matchClientProfile(r, reqBody)
	meta := profileMeta(r, reqBody, p)
	if globalAuxiliarySystemRequest(reqBody) || profileAuxiliary(reqBody, p, meta) {
		return turnInfo{Key: newSingleTurnKey()}
	}
	var turnIDSources []idSource
	if p != nil {
		turnIDSources = p.turnID
	}
	if turnID := profileIDValue(r, reqBody, turnIDSources, meta); turnID != "" {
		return turnInfo{
			Key:    turnGroupKey(apiKeyID, sessionID, turnSourceInferred, turnID),
			Source: turnSourceInferred,
		}
	}
	if isStatefulResponsesRequest(r, reqBody) {
		return turnInfo{Key: newSingleTurnKey()}
	}
	texts, requestSingle := extractTurnUserMessages(reqBody, kind, p)
	if requestSingle || len(texts) == 0 {
		return turnInfo{Key: newSingleTurnKey()}
	}
	session := sessionID
	derived := false
	if session == "" {
		session = deriveAutoSessionID(sessionRuleAgent(r, reqBody), texts[0])
		derived = true
	}
	info := turnInfo{
		Key:    turnGroupKey(apiKeyID, session, turnSourceInferred, sequenceIdent(texts)),
		Source: turnSourceInferred,
	}
	if derived {
		info.SessionID = session
		info.SessionKey = sessionGroupKey(apiKeyID, session)
		info.SessionDerived = true
	}
	return info
}

// sessionRuleAgent 返回会话识别规则的 Agent 作用域：请求 context 已挂 Agent key 时以其值
// 为准（包括显式空串；生产 withRequestAgent 恒写入该 key），严格保持既有头部规则与优先级；
// 仅当 context 完全没有 Agent key（直接调用 resolve* 的旧测试/调用方）时，回退声明表命中的
// profile 名（默认规则的 Agent 名与 profile 名一致），使客户端专属会话头仍按该客户端规则解析。
func sessionRuleAgent(r *http.Request, reqBody map[string]any) string {
	if agent, ok := r.Context().Value(agentContextKey{}).(string); ok {
		return agent
	}
	if p := matchClientProfile(r, reqBody); p != nil {
		return p.name
	}
	return ""
}

// resolveSessionID 解析请求的原始会话标识（用于会话分组与展示），不含辅助请求、有状态 Responses
// 或轮次 identity 判断：先按 settings.session_identify_rules 的有序规则（按上下文 Agent 作用域）
// 读取请求头，命中非空值即采用；全部未命中且入口为 chat 形态时，回退声明表命中 profile 的请求体
// 会话来源（Codex client_metadata、Claude Code metadata 与各客户端 prompt_cache_key）；最后经
// sanitizeSessionID 清洗，不合法按缺失处理。
func resolveSessionID(r *http.Request, kind IngressKind, reqBody map[string]any) string {
	if r == nil {
		return ""
	}
	ctx := r.Context()
	agent := sessionRuleAgent(r, reqBody)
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
// chat 形态时回退声明表命中 profile 的请求体父会话来源（Codex parent_thread_id/parent_session_id，
// subagent 再回退根 session_id）；最后经 sanitizeSessionID 清洗，不合法按缺失处理。无父会话信息
// 时返回空串。
func resolveParentSessionID(r *http.Request, kind IngressKind, reqBody map[string]any) string {
	if r == nil {
		return ""
	}
	ctx := r.Context()
	agent := sessionRuleAgent(r, reqBody)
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
// 未命中时调用，且只用于 chat 形态入口）：按声明表命中 profile 的父会话来源链取值，未命中
// profile 返回空串。
func clientBodyParentSessionID(r *http.Request, reqBody map[string]any) string {
	p := matchClientProfile(r, reqBody)
	if p == nil {
		return ""
	}
	return profileIDValue(r, reqBody, p.bodyParent, profileMeta(r, reqBody, p))
}

// clientBodySessionID 从请求体解析既有客户端的会话兜底标识（仅在配置的会话头规则全部未命中时
// 调用，且只用于 chat 形态入口）：按声明表命中 profile 的会话来源链取值，未命中 profile 返回空串。
func clientBodySessionID(r *http.Request, reqBody map[string]any) string {
	p := matchClientProfile(r, reqBody)
	if p == nil {
		return ""
	}
	return profileIDValue(r, reqBody, p.bodySession, profileMeta(r, reqBody, p))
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
