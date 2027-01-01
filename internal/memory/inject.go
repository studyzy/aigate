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

// 本文件实现读侧上下文注入：并发读取 Core 的 L3/L2/Skill，按优先级与预算组装
// <aigate_memory_context> 文本块，并把块追加到三类推理请求的 system/instructions 中。
// 边界：注入失败一律不改写 body、不向上抛请求错误；读侧缓存按绑定+会话维度共享且有界，
// 只缓存成功结果，不缓存传输错误（下个请求还能自愈）。

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tencentcloud/aigate/internal/logger"
)

const (
	coreReadPath     = "/v3/core/read"
	scenarioLSPath   = "/v3/scenario/ls"
	skillListingPath = "/v3/skill/listing"

	// 路由名与 internal/agentcontext 的 Route 常量保持一致。
	routeChat      = "chat.completions"
	routeAnthropic = "anthropic.messages"
	routeResponses = "responses"

	memoryContextOpenTag    = "<aigate_memory_context>"
	memoryContextCloseTag   = "</aigate_memory_context>"
	availableSkillsOpenTag  = "<available_skills>"
	availableSkillsCloseTag = "</available_skills>"
	memoryContextSeparator  = "\n\n"
	l3TruncationMarker      = "\n... [truncated]"
	scenarioSummaryMaxRunes = 200

	// memoryCacheMaxEntries 是读侧缓存条目数上限：缓存键包含客户端可控的会话标识，
	// 必须封顶避免唯一键无限增长耗尽内存；写满时先清理已过期条目，仍超限则淘汰最旧条目。
	memoryCacheMaxEntries = 512
)

// BuildContext 并发读取 Core 的三块读数据并按 L3 > L2 > Skill 优先级组装上下文块：
//   - /v3/core/read：L3 文本（data.content，null/空跳过）；
//   - /v3/scenario/ls：L2 场景索引（忽略 path 以 / 结尾的目录项，summary 折叠换行并按 200 字符截断）；
//   - /v3/skill/listing：Skill 预渲染列表（带 char_budget，不带 query；空或仅 (none) 跳过）。
//
// 单块失败只丢弃该块并汇总进返回错误；三块都成功但无内容时返回 ("", nil)。
// 返回错误非 nil 时仍可能带回部分成功的可用块（调用方据此注入但不缓存传输错误）。
func BuildContext(ctx context.Context, c *Client, ids Identity, budget int) (string, error) {
	if c == nil {
		return "", errors.New("memory client is not configured")
	}
	if budget <= 0 {
		return "", nil
	}
	var (
		l3, skill              string
		l2                     []string
		errL3, errL2, errSkill error
		wg                     sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		l3, errL3 = readCoreL3(ctx, c, ids)
	}()
	go func() {
		defer wg.Done()
		l2, errL2 = readCoreL2(ctx, c, ids)
	}()
	go func() {
		defer wg.Done()
		skill, errSkill = readCoreSkill(ctx, c, ids, budget)
	}()
	wg.Wait()
	err := errors.Join(errL3, errL2, errSkill)
	return renderMemoryContext(l3, l2, skill, budget), err
}

// readCoreL3 读取 L3 长期文本；data.content 为 null 或空串视为无内容（非错误）。
func readCoreL3(ctx context.Context, c *Client, ids Identity) (string, error) {
	raw, err := c.Post(ctx, coreReadPath, nil, ids)
	if err != nil {
		return "", err
	}
	var data struct {
		Content *string `json:"content"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", fmt.Errorf("decode memory core L3 content: %w", err)
	}
	if data.Content == nil {
		return "", nil
	}
	return strings.TrimSpace(*data.Content), nil
}

// readCoreL2 读取 L2 场景索引并渲染为索引行；目录项（path 以 / 结尾）与空路径忽略。
func readCoreL2(ctx context.Context, c *Client, ids Identity) ([]string, error) {
	raw, err := c.Post(ctx, scenarioLSPath, nil, ids)
	if err != nil {
		return nil, err
	}
	var data struct {
		Entries []struct {
			Path    string `json:"path"`
			Summary string `json:"summary"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("decode memory scenario list: %w", err)
	}
	lines := make([]string, 0, len(data.Entries))
	for _, entry := range data.Entries {
		path := strings.TrimSpace(entry.Path)
		if path == "" || strings.HasSuffix(path, "/") {
			continue
		}
		summary := normalizeScenarioSummary(entry.Summary)
		if summary == "" {
			lines = append(lines, fmt.Sprintf("- `%s`", path))
			continue
		}
		lines = append(lines, fmt.Sprintf("- `%s` — %s", path, summary))
	}
	return lines, nil
}

// readCoreSkill 读取 Skill 预渲染列表；不传 query，char_budget 取配置的预算值。
func readCoreSkill(ctx context.Context, c *Client, ids Identity, budget int) (string, error) {
	raw, err := c.Post(ctx, skillListingPath, map[string]any{"char_budget": budget}, ids)
	if err != nil {
		return "", err
	}
	var data struct {
		Listing string `json:"listing"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", fmt.Errorf("decode memory skill listing: %w", err)
	}
	listing := strings.TrimSpace(data.Listing)
	if listing == "" || isNoneListing(listing) {
		return "", nil
	}
	return listing, nil
}

// normalizeScenarioSummary 把 summary 的换行折叠为空格并按 rune 截断到 200 字符。
func normalizeScenarioSummary(raw string) string {
	return truncateRunes(strings.Join(strings.Fields(raw), " "), scenarioSummaryMaxRunes)
}

// isNoneListing 判断预渲染的 skill 列表是否为空/仅有 (none) 占位：
// 去掉首尾 <available_skills> 标签与空白后为空串或 "(none)" 即视为无内容。
func isNoneListing(listing string) bool {
	s := strings.TrimSpace(listing)
	s = strings.TrimSpace(strings.TrimPrefix(s, availableSkillsOpenTag))
	s = strings.TrimSpace(strings.TrimSuffix(s, availableSkillsCloseTag))
	return s == "" || s == "(none)"
}

// renderMemoryContext 按预算拼装 <aigate_memory_context> 文本块（预算按 rune 计且含首尾标签）：
//   - L3 放不下时按 rune 边界截断并追加截断标记；
//   - L2 逐行追加，不切半行；
//   - Skill 放不下时截断到预算内部并补齐 </available_skills> 闭合标签，完全放不下则省略。
func renderMemoryContext(l3 string, l2Lines []string, skill string, budget int) string {
	if budget <= 0 {
		return ""
	}
	overhead := runeLen(memoryContextOpenTag) + runeLen(memoryContextCloseTag) + 2
	limit := budget - overhead
	if limit <= 0 {
		return ""
	}
	var b strings.Builder
	used := 0
	appendText := func(s string) {
		if used > 0 {
			b.WriteByte('\n')
			used++
		}
		b.WriteString(s)
		used += runeLen(s)
	}

	if l3 = strings.TrimSpace(l3); l3 != "" {
		sep := 0
		if used > 0 {
			sep = 1
		}
		avail := limit - used - sep
		if avail > 0 {
			if full := runeLen(l3); full <= avail {
				appendText(l3)
			} else if keep := avail - runeLen(l3TruncationMarker); keep > 0 {
				appendText(truncateRunes(l3, keep) + l3TruncationMarker)
			}
		}
	}

	for _, line := range l2Lines {
		if line == "" {
			continue
		}
		sep := 0
		if used > 0 {
			sep = 1
		}
		if used+sep+runeLen(line) > limit {
			break
		}
		appendText(line)
	}

	if skill = strings.TrimSpace(skill); skill != "" {
		sep := 0
		if used > 0 {
			sep = 1
		}
		avail := limit - used - sep
		if avail > 0 {
			if full := runeLen(skill); full <= avail {
				appendText(skill)
			} else {
				closeSeg := "\n" + availableSkillsCloseTag
				keep := avail - runeLen(closeSeg)
				hasOpenTag := strings.HasPrefix(skill, availableSkillsOpenTag)
				if keep > 0 && (!hasOpenTag || keep >= runeLen(availableSkillsOpenTag)) {
					appendText(truncateRunes(skill, keep) + closeSeg)
				}
			}
		}
	}

	if used <= 0 {
		return ""
	}
	return memoryContextOpenTag + "\n" + b.String() + "\n" + memoryContextCloseTag
}

// AppendSystem 按入口路由把注入文本追加到 system/instructions：
//   - chat.completions：首个 system 消息末尾追加（字符串以空行分隔，内容块数组追加 text 块），
//     无 system 时在 messages 首部插入新 system 消息；
//   - anthropic.messages：保留既有 system 块并在其后追加新 text 块（不改第一块以保留
//     cache_control 前缀缓存）；system 为字符串时转为块数组，缺失时新建块数组；
//   - responses：instructions 缺失时新建，字符串时以空行分隔追加。
//
// 结构不受支持时返回 false 且不修改 body。
func AppendSystem(route string, body map[string]any, text string) bool {
	if body == nil || text == "" {
		return false
	}
	switch route {
	case routeChat:
		return appendChatSystem(body, text)
	case routeAnthropic:
		return appendAnthropicSystem(body, text)
	case routeResponses:
		return appendResponsesInstructions(body, text)
	default:
		return false
	}
}

func appendChatSystem(body map[string]any, text string) bool {
	messages, ok := body["messages"].([]any)
	if !ok {
		return false
	}
	newSystem := func() map[string]any {
		return map[string]any{"role": "system", "content": text}
	}
	if len(messages) == 0 {
		body["messages"] = append([]any{newSystem()}, messages...)
		return true
	}
	first, ok := messages[0].(map[string]any)
	if !ok {
		return false
	}
	if role, _ := first["role"].(string); role != "system" {
		body["messages"] = append([]any{newSystem()}, messages...)
		return true
	}
	content, exists := first["content"]
	if !exists || content == nil {
		first["content"] = text
		return true
	}
	switch v := content.(type) {
	case string:
		first["content"] = v + memoryContextSeparator + text
		return true
	case []any:
		first["content"] = append(v, map[string]any{"type": "text", "text": text})
		return true
	default:
		return false
	}
}

func appendAnthropicSystem(body map[string]any, text string) bool {
	raw, exists := body["system"]
	if !exists || raw == nil {
		body["system"] = []any{map[string]any{"type": "text", "text": text}}
		return true
	}
	switch v := raw.(type) {
	case string:
		blocks := make([]any, 0, 2)
		if v != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": v})
		}
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
		body["system"] = blocks
		return true
	case []any:
		body["system"] = append(v, map[string]any{"type": "text", "text": text})
		return true
	default:
		return false
	}
}

func appendResponsesInstructions(body map[string]any, text string) bool {
	raw, exists := body["instructions"]
	if !exists || raw == nil {
		body["instructions"] = text
		return true
	}
	s, ok := raw.(string)
	if !ok {
		return false
	}
	body["instructions"] = s + memoryContextSeparator + text
	return true
}

// StripContext 剔除注入的 <aigate_memory_context>…</aigate_memory_context> 块以及
// AppendSystem 添加在块前的 "\n\n" 分隔符；块之外的客户端文本原样保留。
// 未闭合的标签不处理（避免误删客户端文本）。
func StripContext(text string) string {
	if text == "" || !strings.Contains(text, memoryContextOpenTag) {
		return text
	}
	for {
		start := strings.Index(text, memoryContextOpenTag)
		if start < 0 {
			return text
		}
		closeRel := strings.Index(text[start:], memoryContextCloseTag)
		if closeRel < 0 {
			return text
		}
		end := start + closeRel + len(memoryContextCloseTag)
		cut := start
		if cut >= len(memoryContextSeparator) && text[cut-len(memoryContextSeparator):cut] == memoryContextSeparator {
			cut -= len(memoryContextSeparator)
		}
		text = text[:cut] + text[end:]
	}
}

// Injector 是读侧注入器：按 API Key 绑定与会话解析身份、查询/复用有界的会话级缓存，
// 并把上下文块追加到三类推理请求。并发安全；nil 接收者视为关闭。
type Injector struct {
	client *Client
	eng    *BindingEngine
	cfg    Config

	cacheMu    sync.Mutex
	cache      map[string]*memoryCacheEntry
	cacheOrder *list.List // 元素为 *memoryCacheEntry，按写入先后排列，队首最旧

	flightMu sync.Mutex
	flights  map[string]*memoryFlight

	warned sync.Map // map[uint]struct{}，未绑定/禁用的 key 只告警一次
}

type memoryCacheEntry struct {
	key       string
	text      string
	expiresAt time.Time
	elem      *list.Element
}

type memoryFlight struct {
	done chan struct{}
	text string
	err  error
}

// NewInjector 创建读侧注入器；c、eng、cfg 由启动装配注入。
func NewInjector(c *Client, eng *BindingEngine, cfg Config) *Injector {
	return &Injector{client: c, eng: eng, cfg: cfg}
}

// Apply 按 route 把绑定对应的记忆上下文追加到 body（按 ownerUserID=0 解析，不触发用户自动映射）。
func (i *Injector) Apply(route string, body map[string]any, apiKeyID uint, sessionID string) bool {
	return i.ApplyForUser(route, body, apiKeyID, 0, sessionID)
}

// ApplyForUser 按 route 与属主用户解析绑定，把记忆上下文追加到 body：未装配/开关关闭/未绑定/无内容/
// 结构不支持或读取失败时返回 false 且不改写 body；成功追加返回 true。
func (i *Injector) ApplyForUser(route string, body map[string]any, apiKeyID, ownerUserID uint, sessionID string) bool {
	if i == nil || body == nil || i.client == nil || i.eng == nil || !i.cfg.Inject {
		return false
	}
	switch route {
	case routeChat, routeAnthropic, routeResponses:
	default:
		return false
	}
	ids, ok := i.eng.IdentityFor(apiKeyID, ownerUserID, sessionID)
	if !ok {
		i.warnUnboundOnce(apiKeyID)
		return false
	}
	ids.SpaceID = i.cfg.ServiceID
	text, err := i.loadContext(apiKeyID, ids)
	if err != nil {
		logger.Warn("memory: read memory context failed",
			"api_key_id", apiKeyID, "session_id", sessionID, "error", err)
	}
	if text == "" {
		return false
	}
	if !AppendSystem(route, body, text) {
		logger.Warn("memory: append memory context to request failed",
			"api_key_id", apiKeyID, "route", route)
		return false
	}
	return true
}

// warnUnboundOnce 对未绑定/禁用的 key 只告警一次，避免每个请求刷屏。
func (i *Injector) warnUnboundOnce(apiKeyID uint) {
	if _, loaded := i.warned.LoadOrStore(apiKeyID, struct{}{}); loaded {
		return
	}
	logger.Warn("memory: api key has no enabled binding, skipping context injection", "api_key_id", apiKeyID)
}

// loadContext 按绑定+会话缓存取上下文；未命中时经单飞拉取一次。
// 单飞使用独立于首个请求的 context（每块只受 timeout_ms 约束），避免单个客户端断连影响其它请求。
// 只缓存成功结果（含空内容），传输错误不缓存。
func (i *Injector) loadContext(apiKeyID uint, ids Identity) (string, error) {
	key := memoryCacheKey(apiKeyID, ids)
	ttl := time.Duration(i.cfg.CacheTTLSeconds) * time.Second
	if ttl > 0 {
		if text, ok := i.cacheGet(key); ok {
			return text, nil
		}
	}

	i.flightMu.Lock()
	if i.flights == nil {
		i.flights = make(map[string]*memoryFlight)
	}
	if flight, ok := i.flights[key]; ok {
		i.flightMu.Unlock()
		<-flight.done
		return flight.text, flight.err
	}
	flight := &memoryFlight{done: make(chan struct{})}
	i.flights[key] = flight
	i.flightMu.Unlock()

	text, err := BuildContext(context.Background(), i.client, ids, i.cfg.CharBudget)
	flight.text, flight.err = text, err
	if err == nil && ttl > 0 {
		i.cachePut(key, text, ttl)
	}
	i.flightMu.Lock()
	delete(i.flights, key)
	i.flightMu.Unlock()
	close(flight.done)
	return text, err
}

// cacheGet 返回未过期的缓存文本；过期条目顺手删除。ok 为 false 表示未命中。
func (i *Injector) cacheGet(key string) (string, bool) {
	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()
	entry, ok := i.cache[key]
	if !ok {
		return "", false
	}
	if !time.Now().Before(entry.expiresAt) {
		i.removeCacheEntryLocked(entry)
		return "", false
	}
	return entry.text, true
}

// cachePut 写入缓存：先清理全部已过期条目，超过条目上限时按写入顺序淘汰最旧条目。
// ttl <= 0 时不写入（调用方已按 TTL=0 关闭缓存）。
func (i *Injector) cachePut(key, text string, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	now := time.Now()
	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()
	if i.cache == nil {
		i.cache = make(map[string]*memoryCacheEntry)
		i.cacheOrder = list.New()
	}
	for elem := i.cacheOrder.Front(); elem != nil; {
		next := elem.Next()
		entry := elem.Value.(*memoryCacheEntry)
		if !now.Before(entry.expiresAt) {
			i.removeCacheEntryLocked(entry)
		}
		elem = next
	}
	if entry, ok := i.cache[key]; ok {
		entry.text = text
		entry.expiresAt = now.Add(ttl)
		i.cacheOrder.MoveToBack(entry.elem)
		return
	}
	for len(i.cache) >= memoryCacheMaxEntries {
		oldest := i.cacheOrder.Front()
		if oldest == nil {
			break
		}
		i.removeCacheEntryLocked(oldest.Value.(*memoryCacheEntry))
	}
	entry := &memoryCacheEntry{key: key, text: text, expiresAt: now.Add(ttl)}
	entry.elem = i.cacheOrder.PushBack(entry)
	i.cache[key] = entry
}

// removeCacheEntryLocked 从 map 与顺序链表中删除条目；调用方须持有 cacheMu。
func (i *Injector) removeCacheEntryLocked(entry *memoryCacheEntry) {
	delete(i.cache, entry.key)
	if entry.elem != nil {
		i.cacheOrder.Remove(entry.elem)
		entry.elem = nil
	}
}

// cacheLen 返回当前缓存条目数（测试与诊断用）。
func (i *Injector) cacheLen() int {
	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()
	return len(i.cache)
}

// memoryCacheKey 生成绑定+会话维度缓存键：apiKeyID|team|user|agent|task|space[|session]。
// 空 session 去末段；绑定字段参与键，改绑/换 agent 后旧缓存不会被复用。
func memoryCacheKey(apiKeyID uint, ids Identity) string {
	parts := []string{
		strconv.FormatUint(uint64(apiKeyID), 10),
		ids.TeamID,
		ids.UserID,
		ids.AgentID,
		ids.TaskID,
		ids.SpaceID,
	}
	if ids.SessionID != "" {
		parts = append(parts, ids.SessionID)
	}
	return strings.Join(parts, "|")
}

// runeLen 返回字符串的 rune 数（预算口径）。
func runeLen(s string) int {
	return utf8.RuneCountInString(s)
}

// truncateRunes 按 rune 边界截断到最多 n 个 rune（不会切坏多字节字符）。
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if runeLen(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
