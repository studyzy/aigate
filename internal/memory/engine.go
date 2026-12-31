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

// 本文件实现 Memory 身份绑定的快照引擎：启动时全量加载绑定、原子替换快照、后台 TTL 刷新，
// 以及请求路径按 AIGate API Key 只读快照解析身份。
//
// 并发模型：
//   - 请求路径 Resolve / Identity 只做一次 atomic.Pointer 读，无锁、不访问存储；
//   - Reload 用 reloadMu 串行化，加载完成后整体替换快照，失败保留旧快照；
//   - Start 首次加载失败直接返回错误，成功后启动周期性刷新；Stop 取消刷新且不等待，可重复调用。

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tencentcloud/aigate/internal/logger"
)

// bindingSnapshotTTL 是未指定或非正 TTL 时使用的后台快照刷新周期（与护栏/策略快照一致）。
const bindingSnapshotTTL = 30 * time.Second

// bindingSnapshot 是一次加载得到的只读快照，替换后不再修改。
type bindingSnapshot struct {
	bindings     map[uint]Binding
	users        map[uint]UserMapping
	internalKeys map[uint]bool
}

// BindingEngine 持有进程内绑定快照；请求路径只读快照，不访问存储。
type BindingEngine struct {
	store               Store
	ttl                 time.Duration
	userMappingStore    UserMappingStore
	internalKeyResolver func(ctx context.Context) ([]uint, error)
	snapshot            atomic.Pointer[bindingSnapshot]
	reloadMu            sync.Mutex

	startOnce sync.Once
	startErr  error
	stopOnce  sync.Once
	stopMu    sync.Mutex
	stopped   bool
	cancel    context.CancelFunc

	unmappedOwnerHook func(ownerUserID uint)
	hookDedupeMu      sync.Mutex
	hookDedupe        map[uint]time.Time
}

// EngineOption 用于可选地配置 BindingEngine 的用户映射来源与内部专用 key 排除来源。
type EngineOption func(*BindingEngine)

// WithUserMappingStore 配置用户级映射存储；未配置时仅按手工绑定解析。
func WithUserMappingStore(s UserMappingStore) EngineOption {
	return func(e *BindingEngine) {
		e.userMappingStore = s
	}
}

// WithInternalKeyResolver 配置内部专用 LLM key ID 解析函数：每次 reload 时调用，结果写入快照 internalKeys。
func WithInternalKeyResolver(fn func(ctx context.Context) ([]uint, error)) EngineOption {
	return func(e *BindingEngine) {
		e.internalKeyResolver = fn
	}
}

// unmappedOwnerHookTTL 是未命中映射时后台开通 hook 的进程内去重窗口。
const unmappedOwnerHookTTL = 30 * time.Second

// WithUnmappedOwnerHook 配置 owner 无活跃自动映射且落入兜底时触发的非阻塞回调（用于后台开通投递）。
// 同一 owner 在 30 秒去重窗口内只回调一次；内部 key、显式绑定（含禁用）或 ownerUserID=0 不回调。
func WithUnmappedOwnerHook(fn func(ownerUserID uint)) EngineOption {
	return func(e *BindingEngine) {
		e.unmappedOwnerHook = fn
	}
}

// NewBindingEngine 创建引擎；Start 或 Reload 之前 Resolve / Identity 视快照为空，恒返回 false。
// ttl 为后台刷新周期；ttl <= 0 时使用默认的 30 秒。
func NewBindingEngine(s Store, ttl time.Duration, opts ...EngineOption) *BindingEngine {
	if ttl <= 0 {
		ttl = bindingSnapshotTTL
	}
	e := &BindingEngine{store: s, ttl: ttl}
	for _, opt := range opts {
		if opt != nil {
			opt(e)
		}
	}
	return e
}

// Start 做首次加载并启动后台 TTL 刷新（重复调用沿用首次结果）。
// 首次加载失败直接返回错误：启动期配置问题应暴露，而不是让引擎带着空快照静默运行。
func (e *BindingEngine) Start() error {
	if e == nil {
		return nil
	}
	e.startOnce.Do(func() {
		if err := e.reload(context.Background()); err != nil {
			e.startErr = err
			return
		}
		e.stopMu.Lock()
		if e.stopped {
			e.stopMu.Unlock()
			return
		}
		refreshCtx, cancel := context.WithCancel(context.Background())
		e.cancel = cancel
		e.stopMu.Unlock()
		go e.refreshLoop(refreshCtx)
	})
	return e.startErr
}

// Stop 停止后台刷新；可重复调用，不等待刷新 goroutine 结束。
func (e *BindingEngine) Stop() {
	if e == nil {
		return
	}
	e.stopOnce.Do(func() {
		e.stopMu.Lock()
		e.stopped = true
		cancel := e.cancel
		e.stopMu.Unlock()
		if cancel != nil {
			cancel()
		}
	})
}

// Reload 从存储重新加载全部绑定并原子替换快照；失败时只记告警并保留旧快照。
// 供管理面变更即时触发；并发调用由 reloadMu 串行化。
func (e *BindingEngine) Reload() {
	if e == nil {
		return
	}
	if err := e.reload(context.Background()); err != nil {
		logger.Warn("刷新 Memory 绑定快照失败，保留旧快照", "error", err)
	}
}

// reload 串行全量读取手工绑定、用户映射与内部专用 key 列表并整体替换快照；
// 任一步读取失败都不替换旧快照，调用方决定返回错误还是记告警。
func (e *BindingEngine) reload(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.reloadMu.Lock()
	defer e.reloadMu.Unlock()

	if e.store == nil {
		return errors.New("memory binding store is not configured")
	}
	bindings, err := e.store.ListBindings(ctx)
	if err != nil {
		return fmt.Errorf("load memory bindings: %w", err)
	}

	next := &bindingSnapshot{
		bindings:     make(map[uint]Binding, len(bindings)),
		users:        make(map[uint]UserMapping),
		internalKeys: make(map[uint]bool),
	}
	for _, b := range bindings {
		next.bindings[b.APIKeyID] = b
	}

	if e.userMappingStore != nil {
		mappings, err := e.userMappingStore.ListUserMappings(ctx)
		if err != nil {
			return fmt.Errorf("load memory user mappings: %w", err)
		}
		for _, m := range mappings {
			next.users[m.OwnerUserID] = m
		}
	}

	if e.internalKeyResolver != nil {
		ids, err := e.internalKeyResolver(ctx)
		if err != nil {
			return fmt.Errorf("resolve internal memory keys: %w", err)
		}
		for _, id := range ids {
			next.internalKeys[id] = true
		}
	}

	e.snapshot.Store(next)
	return nil
}

// Resolve 按 AIGate API Key 返回快照中的启用手工绑定；未绑定、已禁用或为内部专用 key 返回 false。
func (e *BindingEngine) Resolve(apiKeyID uint) (Binding, bool) {
	return e.ResolveFor(apiKeyID, 0)
}

// ResolveFor 按 AIGate API Key 与所属用户解析绑定，优先级依次为：
//  1. 内部专用 LLM key 排除（最高优先，覆盖手工绑定）；
//  2. 手工绑定行：Enabled 为 true 返回该行（含 TaskID），Enabled 为 false 显式关闭、直接返回 false；
//  3. ownerUserID != 0 且存在用户映射时返回自动映射绑定（TaskID 为空、Enabled 为 true）；
//  4. ownerUserID 无映射时返回 false（fail-open），并在配置 hook 时按 30 秒去重触发后台开通。
func (e *BindingEngine) ResolveFor(apiKeyID, ownerUserID uint) (Binding, bool) {
	if e == nil {
		return Binding{}, false
	}
	snap := e.snapshot.Load()
	if snap == nil {
		return Binding{}, false
	}
	if snap.internalKeys[apiKeyID] {
		return Binding{}, false
	}
	if b, ok := snap.bindings[apiKeyID]; ok {
		if !b.Enabled {
			return Binding{}, false
		}
		return b, true
	}
	if ownerUserID != 0 {
		if u, ok := snap.users[ownerUserID]; ok {
			return Binding{
				APIKeyID:     apiKeyID,
				MemoryUserID: u.MemoryUserID,
				TeamID:       u.TeamID,
				AgentID:      u.AgentID,
				Enabled:      true,
			}, true
		}
		// 无显式绑定且无活跃自动映射：本次请求仍 fail-open 返回 false，同时通知后台开通。
		e.notifyUnmappedOwner(ownerUserID)
	}
	return Binding{}, false
}

// notifyUnmappedOwner 在锁外触发 unmappedOwnerHook；用进程内 map 做 30 秒去重并顺手清理过期项。
// ResolveFor 请求路径不持有任何锁，这里仅在短暂持有 hookDedupeMu 后释放再执行外部回调。
func (e *BindingEngine) notifyUnmappedOwner(ownerUserID uint) {
	if e.unmappedOwnerHook == nil || ownerUserID == 0 {
		return
	}
	now := time.Now()
	e.hookDedupeMu.Lock()
	if e.hookDedupe == nil {
		e.hookDedupe = make(map[uint]time.Time)
	}
	for id, until := range e.hookDedupe {
		if !now.Before(until) {
			delete(e.hookDedupe, id)
		}
	}
	if until, ok := e.hookDedupe[ownerUserID]; ok && now.Before(until) {
		e.hookDedupeMu.Unlock()
		return
	}
	e.hookDedupe[ownerUserID] = now.Add(unmappedOwnerHookTTL)
	e.hookDedupeMu.Unlock()

	e.unmappedOwnerHook(ownerUserID)
}

// Identity 由快照绑定与调用方提供的会话构造 Core 身份（按 ownerUserID=0 解析）。
func (e *BindingEngine) Identity(apiKeyID uint, sessionID string) (Identity, bool) {
	return e.IdentityFor(apiKeyID, 0, sessionID)
}

// IdentityFor 由 ResolveFor 解析出的绑定与调用方提供的会话构造 Core 身份；未命中返回 false。
// SpaceID 留空由持有配置的调用方按 service_id 注入；SessionID 原样传递，空会话由调用方兜底。
func (e *BindingEngine) IdentityFor(apiKeyID, ownerUserID uint, sessionID string) (Identity, bool) {
	b, ok := e.ResolveFor(apiKeyID, ownerUserID)
	if !ok {
		return Identity{}, false
	}
	return Identity{
		TeamID:    b.TeamID,
		UserID:    b.MemoryUserID,
		AgentID:   b.AgentID,
		SessionID: sessionID,
		TaskID:    b.TaskID,
	}, true
}

// refreshLoop 每隔 ttl 刷新一次；失败只记告警并保留旧快照（数据库是事实源，下一次刷新自愈）。
func (e *BindingEngine) refreshLoop(ctx context.Context) {
	ticker := time.NewTicker(e.ttl)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := e.reload(ctx); err != nil {
				logger.Warn("刷新 Memory 绑定快照失败，保留旧快照", "error", err)
			}
		case <-ctx.Done():
			return
		}
	}
}
