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

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestInjectorCacheSweepsExpiredEntriesWithoutReread 验证过期条目无需按同键重读，
// 下一次写入就会清理，缓存条目数不会残留过期数据。
func TestInjectorCacheSweepsExpiredEntriesWithoutReread(t *testing.T) {
	var inj Injector
	inj.cachePut("expired-key", "stale", 10*time.Millisecond)
	time.Sleep(40 * time.Millisecond)
	inj.cachePut("fresh-key", "fresh", time.Minute)
	if got := inj.cacheLen(); got != 1 {
		t.Fatalf("cacheLen after sweep = %d, want 1 (expired entry pruned without reread)", got)
	}
	if _, ok := inj.cacheGet("expired-key"); ok {
		t.Fatal("expired entry must not be returned")
	}
	if text, ok := inj.cacheGet("fresh-key"); !ok || text != "fresh" {
		t.Fatalf("fresh entry = (%q, %v), want (%q, true)", text, ok, "fresh")
	}
}

// TestInjectorCacheBoundedEntries 验证唯一键超过上限后最旧条目被淘汰、缓存总量封顶。
func TestInjectorCacheBoundedEntries(t *testing.T) {
	var inj Injector
	total := memoryCacheMaxEntries + 25
	for i := 0; i < total; i++ {
		inj.cachePut(fmt.Sprintf("key-%d", i), fmt.Sprintf("text-%d", i), time.Minute)
	}
	if got := inj.cacheLen(); got != memoryCacheMaxEntries {
		t.Fatalf("cacheLen = %d, want %d", got, memoryCacheMaxEntries)
	}
	if _, ok := inj.cacheGet("key-0"); ok {
		t.Fatal("oldest entry must be evicted once the cap is exceeded")
	}
	newest := total - 1
	if text, ok := inj.cacheGet(fmt.Sprintf("key-%d", newest)); !ok || text != fmt.Sprintf("text-%d", newest) {
		t.Fatalf("newest entry = (%q, %v), want (%q, true)", text, ok, fmt.Sprintf("text-%d", newest))
	}
}

// TestInjectorCacheConcurrentAccess 在 -race 下验证并发读写与清理的锁安全。
func TestInjectorCacheConcurrentAccess(t *testing.T) {
	var inj Injector
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				key := fmt.Sprintf("g-%d-k-%d", g, i%16)
				inj.cachePut(key, "value", time.Minute)
				_, _ = inj.cacheGet(key)
				_ = inj.cacheLen()
			}
		}(g)
	}
	wg.Wait()
	if got := inj.cacheLen(); got > memoryCacheMaxEntries {
		t.Fatalf("cacheLen = %d, want <= %d", got, memoryCacheMaxEntries)
	}
}
