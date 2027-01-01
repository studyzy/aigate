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

// 本文件实现写侧回流插件：作为 callback.Plugin 由 callback.Dispatcher 异步批量投递，
// 对每个最终答复事件按绑定身份把用户/助手对话切块写入 Core 的 L0 与 Skill 会话。
// 所有失败只 logger.Warn（不重试、不返回给 Dispatcher），绝不阻塞或影响数据面；
// 构造直接传入 Client/BindingEngine/Config，不占用 callback 注册表。

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/tencentcloud/aigate/internal/callback"
	"github.com/tencentcloud/aigate/internal/logger"
)

const (
	// pluginName 是插件日志标识（不走 callback.Register，仅作标识）。
	pluginName = "memory"
	// l0BatchLimit 是单次 /v3/conversation/add 的 messages 上限。
	l0BatchLimit = 100
	// skillBatchLimit 是单次 /v3/skill/conversation/add 的 messages 上限。
	skillBatchLimit = 500
	// writeSessionIDLimit 是回写 session_id 的字节上限。
	writeSessionIDLimit = 128
)

// Plugin 实现 callback.Plugin，把事件回流到 Core 的 L0 与 Skill 会话。
type Plugin struct {
	client *Client
	eng    *BindingEngine
	cfg    Config
	// warned 记录已告警过的未绑定/禁用 key，避免每个事件刷屏。
	warned sync.Map
}

// 编译期断言：Plugin 必须实现 callback.Plugin。
var _ callback.Plugin = (*Plugin)(nil)

// NewPlugin 创建写侧回流插件；c 与 eng 由启动装配注入，cfg 来自 ParseConfig。
func NewPlugin(c *Client, eng *BindingEngine, cfg Config) *Plugin {
	return &Plugin{client: c, eng: eng, cfg: cfg}
}

// Name 返回插件标识（仅用于日志）。
func (*Plugin) Name() string { return pluginName }

// Init 为空操作：配置已由启动期 ParseConfig 解析校验并直接注入。
func (*Plugin) Init(context.Context, json.RawMessage) error { return nil }

// Close 无资源需要释放。
func (*Plugin) Close() error { return nil }

// Deliver 逐条处理事件：同一事件内 L0 与 Skill 串行写，任一步失败只告警并继续下一条事件。
// 永不返回错误（Dispatcher 的批量语义由上层的错误汇总负责，回流失败不重试）。
func (p *Plugin) Deliver(ctx context.Context, events []callback.Event) error {
	if p == nil {
		return nil
	}
	for i := range events {
		p.deliverOne(ctx, events[i])
	}
	return nil
}

// deliverOne 处理单个事件：查绑定 → 跳过不可回流状态 → 提取 Turn → 先 L0 再 Skill。
func (p *Plugin) deliverOne(ctx context.Context, e callback.Event) {
	if p == nil || !p.cfg.Extract || p.client == nil || p.eng == nil {
		return
	}
	sessionID := effectiveSessionID(e)
	if sessionID == "" {
		logger.Warn("memory: skip event without session id or request id", "path", e.Path)
		return
	}
	ids, ok := p.eng.IdentityFor(e.APIKeyID, e.UserID, sessionID)
	if !ok {
		p.warnUnboundOnce(e.APIKeyID)
		return
	}
	ids.SessionID = sessionID
	ids.SpaceID = p.cfg.ServiceID

	if e.Truncated {
		logger.Warn("memory: skip truncated event", "path", e.Path, "api_key_id", e.APIKeyID)
		return
	}
	if !is2xxStatus(e.StatusCode) || e.Error != "" ||
		(e.BillingStatusCode != 0 && !is2xxStatus(e.BillingStatusCode)) {
		return
	}
	turn, ok := TurnFromEvent(e, ids)
	if !ok {
		return
	}
	if err := p.postConversation(ctx, turn, ids); err != nil {
		logger.Warn("memory: write conversation turn failed",
			"path", e.Path, "api_key_id", e.APIKeyID, "session_id", sessionID, "error", err)
		return
	}
	if err := p.postSkillConversation(ctx, turn, ids); err != nil {
		logger.Warn("memory: write skill conversation turn failed",
			"path", e.Path, "api_key_id", e.APIKeyID, "session_id", sessionID, "error", err)
	}
}

// warnUnboundOnce 对未绑定/禁用 key 只告警一次，避免每个事件刷屏。
func (p *Plugin) warnUnboundOnce(apiKeyID uint) {
	if _, loaded := p.warned.LoadOrStore(apiKeyID, struct{}{}); loaded {
		return
	}
	logger.Warn("memory: api key has no enabled binding, skipping conversation write", "api_key_id", apiKeyID)
}

// postConversation 按每批不超过 100 条串行写 L0；任一批失败立即返回错误（调用方跳过 Skill）。
func (p *Plugin) postConversation(ctx context.Context, turn Turn, ids Identity) error {
	for _, batch := range batchMessages(turn.Messages, l0BatchLimit) {
		if _, err := p.client.Post(ctx, conversationAddPath, map[string]any{"messages": batch}, ids); err != nil {
			return err
		}
	}
	return nil
}

// postSkillConversation 按每批不超过 500 条串行写 Skill；space_id 由 Client 经 ids.SpaceID 携带。
func (p *Plugin) postSkillConversation(ctx context.Context, turn Turn, ids Identity) error {
	for _, batch := range batchMessages(turn.Messages, skillBatchLimit) {
		if _, err := p.client.Post(ctx, skillConversationAddPath, map[string]any{"messages": batch}, ids); err != nil {
			return err
		}
	}
	return nil
}

// batchMessages 把消息按 limit 切成连续批次；返回的批次内切片不复制原文。
func batchMessages(messages []Message, limit int) [][]Message {
	if limit <= 0 || len(messages) == 0 {
		return nil
	}
	batches := make([][]Message, 0, (len(messages)+limit-1)/limit)
	for start := 0; start < len(messages); start += limit {
		end := start + limit
		if end > len(messages) {
			end = len(messages)
		}
		batches = append(batches, messages[start:end])
	}
	return batches
}

// effectiveSessionID 生成写侧 session_id：优先事件会话标识，为空回退 RequestID；
// trim、把 '|' 替换为 '_' 并截断到 128 字节（保证非空且满足 Core 约束）。
func effectiveSessionID(e callback.Event) string {
	if id := sanitizeSessionID(e.SessionID); id != "" {
		return id
	}
	return sanitizeSessionID(e.RequestID)
}

// sanitizeSessionID 规范化写侧 session_id：trim、替换 '|'、按 UTF-8 边界截断到 128 字节。
func sanitizeSessionID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "|", "_")
	if len(s) <= writeSessionIDLimit {
		return s
	}
	n := writeSessionIDLimit
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
