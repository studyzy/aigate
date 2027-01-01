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

package model

import (
	"context"
	"sync"
)

type requestConfigCacheKey struct{}

// requestConfigCache 是请求级的 settings/user 读缓存，仅在单次请求生命周期内有效，
// 按 *Store 指针隔离（WithTx 派生新 *Store 指针，因此事务内查询自动绕过外层非事务缓存）。
type requestConfigCache struct {
	mu      sync.Mutex
	entries map[*Store]*requestConfigEntry
}

// requestConfigEntry 是单个 Store 的缓存槽位，只缓存成功读取的结果。
type requestConfigEntry struct {
	mu          sync.Mutex
	settings    *Setting
	hasSettings bool
	users       map[uint]*User
}

// WithRequestConfigCache 返回挂载了请求级 settings/user 去重缓存的上下文；
// 若同一上下文已挂载缓存，则为 s 补充槽位（已有槽位时幂等复用）。
// 不带该上下文的查询保持每次直接查库。
func WithRequestConfigCache(ctx context.Context, s *Store) context.Context {
	if s == nil {
		return ctx
	}
	cache, _ := ctx.Value(requestConfigCacheKey{}).(*requestConfigCache)
	if cache == nil {
		cache = &requestConfigCache{entries: make(map[*Store]*requestConfigEntry)}
		ctx = context.WithValue(ctx, requestConfigCacheKey{}, cache)
	}
	cache.mu.Lock()
	if _, ok := cache.entries[s]; !ok {
		cache.entries[s] = &requestConfigEntry{users: make(map[uint]*User)}
	}
	cache.mu.Unlock()
	return ctx
}

// requestConfigCacheEntryFor 返回当前上下文与 Store 对应的缓存槽位，未挂载时返回 nil。
func requestConfigCacheEntryFor(ctx context.Context, s *Store) *requestConfigEntry {
	if s == nil {
		return nil
	}
	cache, _ := ctx.Value(requestConfigCacheKey{}).(*requestConfigCache)
	if cache == nil {
		return nil
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.entries[s]
}

func cloneCachedUser(u *User) *User {
	if u == nil {
		return nil
	}
	cp := *u
	cp.AllowedModelIDs = append(ModelIDList(nil), u.AllowedModelIDs...)
	if u.Email != nil {
		email := *u.Email
		cp.Email = &email
	}
	return &cp
}

func cloneCachedSettings(st *Setting) *Setting {
	if st == nil {
		return nil
	}
	cp := *st
	return &cp
}

func lookupRequestCachedUser(ctx context.Context, s *Store, id uint) (*User, bool) {
	entry := requestConfigCacheEntryFor(ctx, s)
	if entry == nil {
		return nil, false
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	u, ok := entry.users[id]
	if !ok || u == nil {
		return nil, false
	}
	return cloneCachedUser(u), true
}

func storeRequestCachedUser(ctx context.Context, s *Store, u *User) {
	if u == nil {
		return
	}
	entry := requestConfigCacheEntryFor(ctx, s)
	if entry == nil {
		return
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.users == nil {
		entry.users = make(map[uint]*User)
	}
	entry.users[u.ID] = cloneCachedUser(u)
}

func lookupRequestCachedSettings(ctx context.Context, s *Store) (*Setting, bool) {
	entry := requestConfigCacheEntryFor(ctx, s)
	if entry == nil {
		return nil, false
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if !entry.hasSettings || entry.settings == nil {
		return nil, false
	}
	return cloneCachedSettings(entry.settings), true
}

func storeRequestCachedSettings(ctx context.Context, s *Store, st *Setting) {
	if st == nil {
		return
	}
	entry := requestConfigCacheEntryFor(ctx, s)
	if entry == nil {
		return
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	entry.settings = cloneCachedSettings(st)
	entry.hasSettings = true
}
