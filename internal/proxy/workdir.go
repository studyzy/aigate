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

// 本文件实现数据面的工作目录抽取与会话级解析：Agent 识别后从原始 Prompt 文本抽取候选目录，
// 按会话首次固定并落会话表、回填此前空目录用量行；无会话请求只记当前用量行。
// 失败只告警并放行，绝不阻断数据面请求，也不保存任何 Prompt 原文。

import (
	"context"
	"sync"
	"time"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
)

const (
	// workdirCacheMaxEntries 是会话工作目录进程内缓存的最大条目数（正负缓存共用）。
	workdirCacheMaxEntries = 8192
	// workdirPositiveTTL 是已固定会话目录的正缓存有效期。
	workdirPositiveTTL = 5 * time.Minute
	// workdirNegativeTTL 是会话尚无目录的负缓存有效期，避免每个请求都回查会话表。
	workdirNegativeTTL = 30 * time.Second
)

// workdirContextKey 是会话工作目录的 context 键（空结构体避免跨包冲突）。
type workdirContextKey struct{}

// withWorkdir 把请求生效的工作目录挂到 context 上；入账时写入用量日志的 work_dir。
func withWorkdir(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, workdirContextKey{}, dir)
}

// workdirFromContext 读取请求生效的工作目录；未挂载返回空字符串。
func workdirFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	dir, _ := ctx.Value(workdirContextKey{}).(string)
	return dir
}

// workdirCacheEntry 是缓存中的一个会话条目：workDir 为空串表示「该会话尚无目录」的负缓存。
type workdirCacheEntry struct {
	workDir   string
	expiresAt time.Time
	seq       uint64
}

// sessionWorkdirCache 是会话级工作目录的进程内有界缓存（自带锁，可并发读写）。
// 键为 session_key；正缓存 TTL 5 分钟、负缓存 TTL 30 秒；容量满时先清过期项再淘汰最早写入项。
type sessionWorkdirCache struct {
	mu      sync.Mutex
	entries map[string]workdirCacheEntry
	nextSeq uint64
}

// newSessionWorkdirCache 创建空的会话工作目录缓存。
func newSessionWorkdirCache() *sessionWorkdirCache {
	return &sessionWorkdirCache{entries: make(map[string]workdirCacheEntry)}
}

// get 查询缓存：positive 为真表示命中正缓存（dir 非空），negative 为真表示命中负缓存，
// 两者均为假表示未命中（或条目已过期）。
func (c *sessionWorkdirCache) get(key string, now time.Time) (dir string, positive, negative bool) {
	if c == nil || key == "" {
		return "", false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return "", false, false
	}
	if !now.Before(entry.expiresAt) {
		delete(c.entries, key)
		return "", false, false
	}
	if entry.workDir == "" {
		return "", false, true
	}
	return entry.workDir, true, false
}

// set 写缓存：dir 非空记正缓存，空串记负缓存；已有未过期正缓存时不降级为负缓存
// （正→正与负→正允许覆盖）；容量满时保证条目数有界。
func (c *sessionWorkdirCache) set(key, dir string, now time.Time) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]workdirCacheEntry)
	}
	if existing, ok := c.entries[key]; ok && dir == "" && existing.workDir != "" && now.Before(existing.expiresAt) {
		return
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= workdirCacheMaxEntries {
		c.evictLocked(now)
	}
	ttl := workdirNegativeTTL
	if dir != "" {
		ttl = workdirPositiveTTL
	}
	c.nextSeq++
	c.entries[key] = workdirCacheEntry{workDir: dir, expiresAt: now.Add(ttl), seq: c.nextSeq}
}

// evictLocked 在容量满时清理过期项；仍满则淘汰最早写入的条目。调用方必须持有 c.mu。
func (c *sessionWorkdirCache) evictLocked(now time.Time) {
	for key, entry := range c.entries {
		if !now.Before(entry.expiresAt) {
			delete(c.entries, key)
		}
	}
	for len(c.entries) >= workdirCacheMaxEntries {
		var oldestKey string
		var oldestSeq uint64
		found := false
		for key, entry := range c.entries {
			if !found || entry.seq < oldestSeq {
				oldestKey, oldestSeq, found = key, entry.seq, true
			}
		}
		if !found {
			return
		}
		delete(c.entries, oldestKey)
	}
}

// resolveWorkdir 解析本次请求生效的工作目录。
//
// 顺序与边界：
//   - 「Agent 为空、未装配识别引擎或当前快照对该 Agent 无目录规则」只关闭候选抽取，不影响会话查询；
//   - 无会话标识：仅可抽取时从本次 Prompt 文本抽取候选并返回，否则返回空串，不读缓冲/会话表、不写缓存；
//   - 有会话标识：先查缓存，正缓存直接采用（首次抽到的目录固定，不受能否抽取影响）；未命中正缓存时
//     仅在可抽取时提取候选，候选非空则幂等写会话表（新建时回填此前空目录用量行）并缓存；候选为空时
//     照常回查会话表：未命中负缓存时查表，命中非空目录则缓存并采用，未命中记负缓存；
//   - 会话表读写失败只 logger.Warn，按当前候选或空串继续放行。
func (h *Handler) resolveWorkdir(ctx context.Context, route string, reqBody map[string]any) string {
	if ctx == nil || h == nil {
		return ""
	}
	agent := agentFromContext(ctx)
	canExtract := agent != "" && h.agentUA != nil && h.agentUA.HasWorkdirRules(agent)
	ti := turnInfoFromContext(ctx)
	sessionKey := ti.SessionKey
	if sessionKey == "" {
		if !canExtract {
			return ""
		}
		return h.agentUA.ExtractWorkdir(agent, agentua.PromptTextForRoute(route, reqBody))
	}

	now := time.Now().UTC()
	dir, positive, negativeCached := h.workdirCache.get(sessionKey, now)
	if positive {
		return dir
	}

	var candidate string
	if canExtract {
		candidate = h.agentUA.ExtractWorkdir(agent, agentua.PromptTextForRoute(route, reqBody))
	}
	if candidate != "" {
		if h.store == nil {
			return candidate
		}
		created, err := h.store.EnsureSessionWorkdir(ctx, model.Session{
			SessionKey:      sessionKey,
			SessionID:       ti.SessionID,
			ParentSessionID: ti.ParentSessionID,
			WorkDir:         candidate,
			Agent:           agent,
			CreatedAt:       now,
			LastSeenAt:      now,
		})
		if err != nil {
			logger.Warn("ensure session workdir failed", "error", err, "session_key", sessionKey)
			return candidate
		}
		if created {
			if err := h.store.BackfillUsageWorkDir(ctx, sessionKey, candidate); err != nil {
				logger.Warn("backfill session workdir failed", "error", err, "session_key", sessionKey)
			}
			h.workdirCache.set(sessionKey, candidate, now)
			return candidate
		}
		// 幂等写入未新建：会话已被并发创建，取已有目录（首次固定，不采用当前候选）。
		row, found, err := h.store.GetSession(ctx, sessionKey)
		if err != nil {
			logger.Warn("get session workdir failed", "error", err, "session_key", sessionKey)
			return candidate
		}
		if found && row.WorkDir != "" {
			h.workdirCache.set(sessionKey, row.WorkDir, now)
			return row.WorkDir
		}
		// 会话行已被并发删除或目录为空：按当前候选放行，不写缓存以便下次重新落表。
		return candidate
	}

	if negativeCached || h.store == nil {
		return ""
	}
	row, found, err := h.store.GetSession(ctx, sessionKey)
	if err != nil {
		logger.Warn("get session workdir failed", "error", err, "session_key", sessionKey)
		return ""
	}
	if found && row.WorkDir != "" {
		h.workdirCache.set(sessionKey, row.WorkDir, now)
		return row.WorkDir
	}
	h.workdirCache.set(sessionKey, "", now)
	return ""
}
