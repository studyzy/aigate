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

// 本文件以白盒方式钉住工作目录解析的错误回退与进程内缓存：
// 会话表读写失败只告警并按当前候选/空串放行；缓存有界、正负 TTL 各自生效。

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// silenceWorkdirSlog 静音工作目录解析的告警日志，保持测试输出干净。
func silenceWorkdirSlog(t *testing.T) {
	t.Helper()
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(prev) })
}

// newWorkdirTestHandler 组装带已启动识别引擎与工作目录缓存的处理器，返回处理器与存储。
func newWorkdirTestHandler(t *testing.T) (*Handler, *model.Store) {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "workdir-test.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	eng := agentua.NewEngine(store)
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("start agent ua engine: %v", err)
	}
	t.Cleanup(eng.Stop)

	h := NewHandler(store, nil, http.StatusTooManyRequests)
	h.SetAgentUAEngine(eng)
	return h, store
}

// TestWorkdirContext：context 存取一致，未挂载返回空串。
func TestWorkdirContext(t *testing.T) {
	t.Parallel()

	if got := workdirFromContext(context.Background()); got != "" {
		t.Fatalf("workdirFromContext(background) = %q, want empty", got)
	}
	ctx := withWorkdir(context.Background(), "/data/workspace")
	if got := workdirFromContext(ctx); got != "/data/workspace" {
		t.Fatalf("workdirFromContext(withWorkdir) = %q, want %q", got, "/data/workspace")
	}
}

// TestResolveWorkdirStoreFailureFallsBackToCandidate：会话表读写失败（此处用已取消的 ctx
// 触发数据库错误）时不返回错误、不阻断请求，按本次候选目录放行；候选也为空时返回空串。
func TestResolveWorkdirStoreFailureFallsBackToCandidate(t *testing.T) {
	// 本用例故意触发 Store 失败路径的告警日志；静音 slog 以保持测试输出干净。
	silenceWorkdirSlog(t)

	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "workdir-internal.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	eng := agentua.NewEngine(store)
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("start agent ua engine: %v", err)
	}
	t.Cleanup(eng.Stop)

	h := NewHandler(store, nil, http.StatusTooManyRequests)
	h.SetAgentUAEngine(eng)

	base := withTurnInfo(withAgent(context.Background(), "codex"), turnInfo{SessionKey: "wd-fail"})
	canceled, cancel := context.WithCancel(base)
	cancel()

	body := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "<cwd>/tmp/x</cwd>"},
	}}
	if got := h.resolveWorkdir(canceled, "chat.completions", body); got != "/tmp/x" {
		t.Fatalf("resolveWorkdir with failing store = %q, want candidate %q", got, "/tmp/x")
	}

	noWorkdir := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "no workdir text"},
	}}
	if got := h.resolveWorkdir(canceled, "chat.completions", noWorkdir); got != "" {
		t.Fatalf("resolveWorkdir without candidate and failing store = %q, want empty", got)
	}
}

// TestResolveWorkdirSessionFallbackAfterCacheClear：会话已固定 /data/workspace；清空缓存后，
// 无工作目录规则的 Agent 且无候选仍从会话表回源取得旧目录；带新候选 /other 的请求也仍返回
// 会话表旧值，不覆盖会话表。
func TestResolveWorkdirSessionFallbackAfterCacheClear(t *testing.T) {
	t.Parallel()

	const route = "chat.completions"
	h, store := newWorkdirTestHandler(t)
	sessionKey := "wd-fallback"
	bodyWith := func(dir string) map[string]any {
		return map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": "Working directory: " + dir},
		}}
	}
	bodyNoDir := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "no workdir text"},
	}}

	ctxKilo := withTurnInfo(withAgent(context.Background(), "kilo-code"), turnInfo{SessionKey: sessionKey})
	if got := h.resolveWorkdir(ctxKilo, route, bodyWith("/data/workspace")); got != "/data/workspace" {
		t.Fatalf("initial resolveWorkdir = %q, want %q", got, "/data/workspace")
	}

	// 清空缓存后注入无工作目录规则的 Agent 与无候选 body：应回查会话表。
	h.workdirCache = newSessionWorkdirCache()
	ctxMystery := withTurnInfo(withAgent(context.Background(), "mystery"), turnInfo{SessionKey: sessionKey})
	if got := h.resolveWorkdir(ctxMystery, route, bodyNoDir); got != "/data/workspace" {
		t.Fatalf("resolveWorkdir(agent without workdir rules) = %q, want session dir %q", got, "/data/workspace")
	}
	if dir, positive, _ := h.workdirCache.get(sessionKey, time.Now().UTC()); !positive || dir != "/data/workspace" {
		t.Fatalf("cache after session lookup = (%q, positive=%v), want (%q, true)", dir, positive, "/data/workspace")
	}

	// 再次清空缓存，用新候选 /other 请求同会话：必须回源取旧值，会话表不被改写。
	h.workdirCache = newSessionWorkdirCache()
	if got := h.resolveWorkdir(ctxKilo, route, bodyWith("/other")); got != "/data/workspace" {
		t.Fatalf("resolveWorkdir(new candidate after cache clear) = %q, want session dir %q", got, "/data/workspace")
	}
	row, found, err := store.GetSession(context.Background(), sessionKey)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if !found || row.WorkDir != "/data/workspace" {
		t.Fatalf("session workdir after new candidate = (%+v, found=%v), want /data/workspace", row, found)
	}
	if dir, positive, _ := h.workdirCache.get(sessionKey, time.Now().UTC()); !positive || dir != "/data/workspace" {
		t.Fatalf("cache after session lookup with new candidate = (%q, positive=%v), want (%q, true)", dir, positive, "/data/workspace")
	}
}

// TestResolveWorkdirConcurrentPositiveNotDowngraded：同会话并发请求（一个带候选、一个无候选），
// 最终会话目录为首次写入值、缓存保持正缓存，不被负缓存覆盖。
func TestResolveWorkdirConcurrentPositiveNotDowngraded(t *testing.T) {
	silenceWorkdirSlog(t)
	const route = "chat.completions"
	h, store := newWorkdirTestHandler(t)
	bodyCandidate := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "<cwd>/race/work</cwd>"},
	}}
	bodyEmpty := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "no workdir text"},
	}}

	for i := 0; i < 20; i++ {
		sessionKey := fmt.Sprintf("wd-race-%d", i)
		ctxCandidate := withTurnInfo(withAgent(context.Background(), "codex"), turnInfo{SessionKey: sessionKey})
		ctxEmpty := withTurnInfo(withAgent(context.Background(), "codex"), turnInfo{SessionKey: sessionKey})
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 5; j++ {
				if got := h.resolveWorkdir(ctxCandidate, route, bodyCandidate); got != "/race/work" {
					t.Errorf("resolveWorkdir(candidate) = %q, want %q", got, "/race/work")
				}
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 5; j++ {
				if got := h.resolveWorkdir(ctxEmpty, route, bodyEmpty); got != "" && got != "/race/work" {
					t.Errorf("resolveWorkdir(no candidate) = %q, want empty or %q", got, "/race/work")
				}
			}
		}()
		close(start)
		wg.Wait()

		row, found, err := store.GetSession(context.Background(), sessionKey)
		if err != nil {
			t.Fatalf("GetSession(%s): %v", sessionKey, err)
		}
		if !found || row.WorkDir != "/race/work" {
			t.Fatalf("session workdir %s = (%+v, found=%v), want /race/work", sessionKey, row, found)
		}
		if dir, positive, _ := h.workdirCache.get(sessionKey, time.Now().UTC()); !positive || dir != "/race/work" {
			t.Fatalf("cache %s = (%q, positive=%v), want (%q, true)", sessionKey, dir, positive, "/race/work")
		}
	}
}

// TestResolveWorkdirConcurrentFirstValue：两个 goroutine 同时首次请求同会话，只落一行会话记录，
// 且两路结果与会话表目录一致。
func TestResolveWorkdirConcurrentFirstValue(t *testing.T) {
	silenceWorkdirSlog(t)
	const route = "chat.completions"
	h, store := newWorkdirTestHandler(t)
	bodyFor := func(dir string) map[string]any {
		return map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": "<cwd>" + dir + "</cwd>"},
		}}
	}

	for i := 0; i < 20; i++ {
		sessionKey := fmt.Sprintf("wd-first-%d", i)
		ctxA := withTurnInfo(withAgent(context.Background(), "codex"), turnInfo{SessionKey: sessionKey})
		ctxB := withTurnInfo(withAgent(context.Background(), "codex"), turnInfo{SessionKey: sessionKey})
		bodyA := bodyFor("/first")
		bodyB := bodyFor("/second")
		results := make([]string, 2)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			results[0] = h.resolveWorkdir(ctxA, route, bodyA)
		}()
		go func() {
			defer wg.Done()
			<-start
			results[1] = h.resolveWorkdir(ctxB, route, bodyB)
		}()
		close(start)
		wg.Wait()

		var count int64
		if err := store.UnscopedDB().Model(&model.Session{}).
			Where("session_key = ?", sessionKey).Count(&count).Error; err != nil {
			t.Fatalf("count sessions(%s): %v", sessionKey, err)
		}
		if count != 1 {
			t.Fatalf("sessions rows for %s = %d, want 1", sessionKey, count)
		}
		row, found, err := store.GetSession(context.Background(), sessionKey)
		if err != nil {
			t.Fatalf("GetSession(%s): %v", sessionKey, err)
		}
		if !found || (row.WorkDir != "/first" && row.WorkDir != "/second") {
			t.Fatalf("session workdir %s = (%+v, found=%v), want /first or /second", sessionKey, row, found)
		}
		if results[0] != row.WorkDir || results[1] != row.WorkDir {
			t.Fatalf("concurrent first candidates = %q/%q, session dir = %q, want all equal", results[0], results[1], row.WorkDir)
		}
	}
}

// TestSessionWorkdirCacheTTLAndEviction：正缓存与负缓存按各自 TTL 过期；容量满时淘汰旧项。
func TestSessionWorkdirCacheTTLAndEviction(t *testing.T) {
	t.Parallel()

	c := newSessionWorkdirCache()
	now := time.Unix(1700000000, 0)

	c.set("s1", "/w", now)
	if dir, pos, neg := c.get("s1", now.Add(5*time.Minute-time.Second)); !pos || neg || dir != "/w" {
		t.Fatalf("positive cache at ttl = (%q, pos=%v, neg=%v), want (/w, true, false)", dir, pos, neg)
	}
	if _, pos, neg := c.get("s1", now.Add(5*time.Minute)); pos || neg {
		t.Fatalf("expired positive cache = (pos=%v, neg=%v), want miss", pos, neg)
	}

	c.set("s2", "", now)
	if _, pos, neg := c.get("s2", now.Add(30*time.Second-time.Second)); pos || !neg {
		t.Fatalf("negative cache within ttl = (pos=%v, neg=%v), want (false, true)", pos, neg)
	}
	if _, pos, neg := c.get("s2", now.Add(30*time.Second+time.Second)); pos || neg {
		t.Fatalf("expired negative cache = (pos=%v, neg=%v), want miss", pos, neg)
	}

	full := newSessionWorkdirCache()
	keys := make([]string, 0, workdirCacheMaxEntries+1)
	for i := 0; i <= workdirCacheMaxEntries; i++ {
		key := fmt.Sprintf("k-%d", i)
		keys = append(keys, key)
		full.set(key, "/w", now)
	}
	if got := len(full.entries); got != workdirCacheMaxEntries {
		t.Fatalf("cache size = %d, want bounded %d", got, workdirCacheMaxEntries)
	}
	if _, pos, _ := full.get(keys[0], now); pos {
		t.Fatalf("oldest entry %q was not evicted at capacity", keys[0])
	}

	// 容量满时负缓存写入不得把已有未过期正缓存降级，也不得触发额外淘汰。
	full.set(keys[1], "", now.Add(time.Second))
	if dir, pos, neg := full.get(keys[1], now.Add(2*time.Second)); !pos || neg || dir != "/w" {
		t.Fatalf("positive cache downgraded at capacity = (%q, pos=%v, neg=%v), want (/w, true, false)", dir, pos, neg)
	}
	if got := len(full.entries); got != workdirCacheMaxEntries {
		t.Fatalf("cache size after protected negative set = %d, want bounded %d", got, workdirCacheMaxEntries)
	}
}

// TestSessionWorkdirCacheNoPositiveDowngrade：未过期正缓存不被空串负缓存覆盖；
// 正→正、负→正允许覆盖；已过期正缓存可写为负缓存。
func TestSessionWorkdirCacheNoPositiveDowngrade(t *testing.T) {
	t.Parallel()

	c := newSessionWorkdirCache()
	now := time.Unix(1700000000, 0)

	c.set("s1", "/dir", now)
	c.set("s1", "", now.Add(time.Second))
	if dir, pos, neg := c.get("s1", now.Add(2*time.Second)); !pos || neg || dir != "/dir" {
		t.Fatalf("positive cache after negative set = (%q, pos=%v, neg=%v), want (/dir, true, false)", dir, pos, neg)
	}

	c.set("s1", "/next", now.Add(3*time.Second))
	if dir, pos, neg := c.get("s1", now.Add(4*time.Second)); !pos || neg || dir != "/next" {
		t.Fatalf("positive cache after positive set = (%q, pos=%v, neg=%v), want (/next, true, false)", dir, pos, neg)
	}

	c.set("s2", "", now)
	c.set("s2", "/dir", now.Add(time.Second))
	if dir, pos, neg := c.get("s2", now.Add(2*time.Second)); !pos || neg || dir != "/dir" {
		t.Fatalf("negative cache after positive set = (%q, pos=%v, neg=%v), want (/dir, true, false)", dir, pos, neg)
	}

	c.set("expired", "/old", now)
	c.set("expired", "", now.Add(5*time.Minute+time.Second))
	if _, pos, neg := c.get("expired", now.Add(5*time.Minute+2*time.Second)); pos || !neg {
		t.Fatalf("expired positive cache after negative set = (pos=%v, neg=%v), want (false, true)", pos, neg)
	}
}
