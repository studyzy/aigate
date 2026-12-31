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
	bindings map[uint]Binding
}

// BindingEngine 持有进程内绑定快照；请求路径只读快照，不访问存储。
type BindingEngine struct {
	store    Store
	ttl      time.Duration
	snapshot atomic.Pointer[bindingSnapshot]
	reloadMu sync.Mutex

	startOnce sync.Once
	startErr  error
	stopOnce  sync.Once
	stopMu    sync.Mutex
	stopped   bool
	cancel    context.CancelFunc
}

// NewBindingEngine 创建引擎；Start 或 Reload 之前 Resolve / Identity 视快照为空，恒返回 false。
// ttl 为后台刷新周期；ttl <= 0 时使用默认的 30 秒。
func NewBindingEngine(s Store, ttl time.Duration) *BindingEngine {
	if ttl <= 0 {
		ttl = bindingSnapshotTTL
	}
	return &BindingEngine{store: s, ttl: ttl}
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

// reload 全量读取绑定并整体替换快照；读取失败不替换，调用方决定返回错误还是记告警。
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
	next := &bindingSnapshot{bindings: make(map[uint]Binding, len(bindings))}
	for _, b := range bindings {
		next.bindings[b.APIKeyID] = b
	}
	e.snapshot.Store(next)
	return nil
}

// Resolve 按 AIGate API Key 返回快照中的启用绑定；未绑定或已禁用返回 false。
func (e *BindingEngine) Resolve(apiKeyID uint) (Binding, bool) {
	if e == nil {
		return Binding{}, false
	}
	snap := e.snapshot.Load()
	if snap == nil {
		return Binding{}, false
	}
	b, ok := snap.bindings[apiKeyID]
	if !ok || !b.Enabled {
		return Binding{}, false
	}
	return b, true
}

// Identity 由快照绑定与调用方提供的会话构造 Core 身份；未绑定或已禁用返回 false。
// SpaceID 留空由持有配置的调用方按 service_id 注入；SessionID 原样传递，空会话由调用方兜底。
func (e *BindingEngine) Identity(apiKeyID uint, sessionID string) (Identity, bool) {
	b, ok := e.Resolve(apiKeyID)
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
