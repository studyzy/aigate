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

package ratelimit

import (
	"context"
	"sync"
	"time"
)

// memBucket 是单个固定窗口计数桶。
type memBucket struct {
	count     int64
	expiresAt time.Time
}

// memoryLimiter 是进程内实现；仅在单实例有效。
type memoryLimiter struct {
	mu       sync.Mutex
	buckets  map[string]*memBucket
	parallel map[string]map[string]time.Time // scope key → leaseID → 过期时间
}

// NewMemory 创建进程内固定窗口限流器。
func NewMemory() Limiter {
	return &memoryLimiter{
		buckets:  make(map[string]*memBucket),
		parallel: make(map[string]map[string]time.Time),
	}
}

// Reserve 先对局部快照检查全部 scope，通过后才写入真实桶。
func (m *memoryLimiter) Reserve(ctx context.Context, scopes []Scope, tpmTokens int, now time.Time) (Decision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 阶段一：只检查，不写任何桶（包括不提前提交新窗口）。
	snapshot := make(map[string]memBucket, len(scopes))
	for _, s := range scopes {
		var effective memBucket
		if snap, ok := snapshot[s.Key]; ok {
			effective = snap
		} else if b, ok := m.buckets[s.Key]; ok && now.Before(b.expiresAt) {
			effective = *b
		} else {
			// 缺失或已过期的桶视为新窗口，起点为本窗口首次写入时刻。
			effective = memBucket{expiresAt: now.Add(Window)}
		}
		inc := int64(1)
		if s.Kind == TPM {
			inc = int64(tpmTokens)
		}
		// Limit<=0 表示只计数不拦截，仍照常写入桶。
		if s.Limit > 0 && effective.count+inc > int64(s.Limit) {
			return Decision{
				Scope:      s.Key,
				Class:      s.Class,
				Kind:       s.Kind,
				Limit:      s.Limit,
				Used:       int(effective.count + inc),
				RetryAfter: RetryAfter(effective.expiresAt.Sub(now)),
			}, nil
		}
		effective.count += inc
		snapshot[s.Key] = effective
	}

	// 阶段二：全部通过后才应用新窗口与增量。
	for key, b := range snapshot {
		if cur, ok := m.buckets[key]; ok {
			cur.count = b.count
			cur.expiresAt = b.expiresAt
		} else {
			m.buckets[key] = &memBucket{count: b.count, expiresAt: b.expiresAt}
		}
	}
	return Decision{Allowed: true}, nil
}

// Settle 只调整已存在的桶，不创建缺失桶、不改窗口起点、不减为负。
func (m *memoryLimiter) Settle(ctx context.Context, scopes []Scope, delta int64) error {
	if delta == 0 || len(scopes) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range scopes {
		b, ok := m.buckets[s.Key]
		if !ok {
			continue
		}
		b.count += delta
		if b.count < 0 {
			b.count = 0
		}
	}
	return nil
}

// Snapshot 读取各 scope 当前窗口已用量；过期桶视为 0（不出现在结果中），不新建桶。
func (m *memoryLimiter) Snapshot(ctx context.Context, scopes []Scope, now time.Time) (map[string]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	used := make(map[string]int64, len(scopes))
	for _, s := range scopes {
		b, ok := m.buckets[s.Key]
		if !ok || !now.Before(b.expiresAt) || b.count <= 0 {
			continue
		}
		used[s.Key] = b.count
	}
	return used, nil
}

// Close 无资源需要释放。
func (m *memoryLimiter) Close() error {
	return nil
}

// pruneParallelLocked 清除 scope 下已过期的租约并返回存活租约；调用方须持有 m.mu。
func (m *memoryLimiter) pruneParallelLocked(key string, now time.Time) map[string]time.Time {
	leases := m.parallel[key]
	for id, expiresAt := range leases {
		if !now.Before(expiresAt) {
			delete(leases, id)
		}
	}
	if len(leases) == 0 {
		delete(m.parallel, key)
		return nil
	}
	return leases
}

// AcquireParallel 先清理过期租约并检查全部 scope，通过后才在所有 scope 上占用。
func (m *memoryLimiter) AcquireParallel(ctx context.Context, scopes []ParallelScope, leaseID string, now time.Time) (ParallelDecision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	expiresAt := now.Add(ParallelLeaseTTL)
	// 阶段一：只检查，不写任何租约。
	for _, s := range scopes {
		if s.Limit <= 0 {
			continue
		}
		leases := m.pruneParallelLocked(s.Key, now)
		if len(leases) >= s.Limit {
			return ParallelDecision{
				Scope: s.Key,
				Class: s.Class,
				Limit: s.Limit,
				Used:  len(leases),
			}, nil
		}
	}

	// 阶段二：全部通过后才应用新租约。
	for _, s := range scopes {
		if s.Limit <= 0 {
			continue
		}
		leases := m.parallel[s.Key]
		if leases == nil {
			leases = make(map[string]time.Time)
			m.parallel[s.Key] = leases
		}
		leases[leaseID] = expiresAt
	}
	return ParallelDecision{Allowed: true}, nil
}

// RefreshParallel 只续期仍存活的租约；已过期或从未占用的租约不会新建。
func (m *memoryLimiter) RefreshParallel(ctx context.Context, scopes []ParallelScope, leaseID string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	expiresAt := now.Add(ParallelLeaseTTL)
	for _, s := range scopes {
		leases := m.pruneParallelLocked(s.Key, now)
		if leases == nil {
			continue
		}
		if _, ok := leases[leaseID]; ok {
			leases[leaseID] = expiresAt
		}
	}
	return nil
}

// ReleaseParallel 移除租约；缺失的 scope 或租约视为成功。
func (m *memoryLimiter) ReleaseParallel(ctx context.Context, scopes []ParallelScope, leaseID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, s := range scopes {
		leases, ok := m.parallel[s.Key]
		if !ok {
			continue
		}
		delete(leases, leaseID)
		if len(leases) == 0 {
			delete(m.parallel, s.Key)
		}
	}
	return nil
}
