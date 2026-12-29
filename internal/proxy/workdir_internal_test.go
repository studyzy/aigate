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
	"testing"
	"time"

	"aigate/internal/agentua"
	"aigate/internal/model"
)

// TestWorkdirContext：context 存取一致，未挂载返回空串。
func TestWorkdirContext(t *testing.T) {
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
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	store, err := model.Open(model.DBTypeSQLite, filepath.Join(t.TempDir(), "workdir-internal.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("auto migrate: %v", err)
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

// TestSessionWorkdirCacheTTLAndEviction：正缓存与负缓存按各自 TTL 过期；容量满时淘汰旧项。
func TestSessionWorkdirCacheTTLAndEviction(t *testing.T) {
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
}
