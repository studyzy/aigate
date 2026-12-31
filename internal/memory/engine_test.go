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

package memory_test

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/memory"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// engineModelStore 把 model.Store 的绑定列表适配为 memory.Store，与生产适配器同一映射口径。
type engineModelStore struct{ store *model.Store }

// ListBindings 读取全部未软删绑定并转换为 memory.Binding。
func (s engineModelStore) ListBindings(ctx context.Context) ([]memory.Binding, error) {
	rows, err := s.store.ListMemoryBindings(ctx)
	if err != nil {
		return nil, err
	}
	bindings := make([]memory.Binding, 0, len(rows))
	for i := range rows {
		row := &rows[i]
		bindings = append(bindings, memory.Binding{
			APIKeyID:     row.APIKeyID,
			MemoryUserID: row.MemoryUserID,
			TeamID:       row.TeamID,
			AgentID:      row.AgentID,
			TaskID:       row.TaskID,
			Enabled:      row.Enabled,
		})
	}
	return bindings, nil
}

// newEngineStore 创建隔离的 SQLite Store；AutoMigrate 会建好绑定表。
func newEngineStore(t *testing.T) *model.Store {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "test.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// seedEngineBinding 写入一条绑定并返回实体；身份字段按 apiKeyID 生成，便于断言逐字段映射。
func seedEngineBinding(t *testing.T, store *model.Store, apiKeyID uint, taskID string, enabled bool) *model.MemoryBinding {
	t.Helper()
	suffix := strconv.FormatUint(uint64(apiKeyID), 10)
	row := &model.MemoryBinding{
		APIKeyID:     apiKeyID,
		MemoryUserID: "mem-user-" + suffix,
		TeamID:       "team-" + suffix,
		AgentID:      "agent-" + suffix,
		TaskID:       taskID,
		Enabled:      enabled,
	}
	if err := store.CreateMemoryBinding(context.Background(), row); err != nil {
		t.Fatalf("create memory binding(api_key_id=%d): %v", apiKeyID, err)
	}
	return row
}

// fakeBindingStore 是可控的 memory.Store 实现：可注入列表错误，用于刷新失败与 TTL 用例。
type fakeBindingStore struct {
	mu       sync.Mutex
	bindings []memory.Binding
	err      error
}

// ListBindings 返回当前绑定列表或注入的错误。
func (s *fakeBindingStore) ListBindings(context.Context) ([]memory.Binding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	return append([]memory.Binding(nil), s.bindings...), nil
}

// set 替换绑定列表与错误注入状态。
func (s *fakeBindingStore) set(bindings []memory.Binding, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bindings = append([]memory.Binding(nil), bindings...)
	s.err = err
}

// waitForResolve 轮询等待快照收敛到目标绑定（TTL 后台刷新是异步的）。
func waitForResolve(t *testing.T, engine *memory.BindingEngine, apiKeyID uint, want memory.Binding, wantOK bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		got, ok := engine.Resolve(apiKeyID)
		if ok == wantOK && (!wantOK || got == want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Resolve(%d) = %+v, %v; want %+v, %v", apiKeyID, got, ok, want, wantOK)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestEngineReloadAndResolve 覆盖首次 Start 载入快照、逐字段解析、禁用/未绑定返回 false
// 与 Identity 原样传递会话且 SpaceID 留空。
func TestEngineReloadAndResolve(t *testing.T) {
	store := newEngineStore(t)
	seedEngineBinding(t, store, 101, "task-101", true)
	seedEngineBinding(t, store, 102, "", false)

	engine := memory.NewBindingEngine(engineModelStore{store}, time.Hour)
	if _, ok := engine.Resolve(101); ok {
		t.Fatal("Resolve before Start = true, want false")
	}
	if err := engine.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	want := memory.Binding{
		APIKeyID:     101,
		MemoryUserID: "mem-user-101",
		TeamID:       "team-101",
		AgentID:      "agent-101",
		TaskID:       "task-101",
		Enabled:      true,
	}
	if got, ok := engine.Resolve(101); !ok || got != want {
		t.Fatalf("Resolve(101) = %+v, %v; want %+v, true", got, ok, want)
	}
	if got, ok := engine.Resolve(999); ok || got != (memory.Binding{}) {
		t.Fatalf("Resolve(unbound) = %+v, %v; want zero, false", got, ok)
	}
	if _, ok := engine.Resolve(102); ok {
		t.Fatal("Resolve(disabled) = true, want false")
	}

	wantIdentity := memory.Identity{
		TeamID:    "team-101",
		UserID:    "mem-user-101",
		AgentID:   "agent-101",
		SessionID: "sess-1",
		TaskID:    "task-101",
	}
	if got, ok := engine.Identity(101, "sess-1"); !ok || got != wantIdentity {
		t.Fatalf("Identity(101, sess-1) = %+v, %v; want %+v, true", got, ok, wantIdentity)
	}
	if got, ok := engine.Identity(101, ""); !ok || got.SessionID != "" {
		t.Fatalf("Identity(101, \"\") = %+v, %v; want empty SessionID preserved", got, ok)
	}
	if _, ok := engine.Identity(102, "sess-1"); ok {
		t.Fatal("Identity(disabled) = true, want false")
	}
	if _, ok := engine.Identity(999, "sess-1"); ok {
		t.Fatal("Identity(unbound) = true, want false")
	}
}

// TestEngineRefresh 覆盖改库（新增/更新/禁用）后必须 Reload 才可见，且快照原子替换。
func TestEngineRefresh(t *testing.T) {
	store := newEngineStore(t)
	ctx := context.Background()
	row := seedEngineBinding(t, store, 201, "task-201", true)

	engine := memory.NewBindingEngine(engineModelStore{store}, time.Hour)
	if err := engine.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	seedEngineBinding(t, store, 202, "", true)
	if _, ok := engine.Resolve(202); ok {
		t.Fatal("Resolve(202) before Reload = true, want false")
	}
	if _, err := store.UpdateMemoryBinding(ctx, row.ID, map[string]any{
		"memory_user_id": "mem-user-201-renamed",
		"team_id":        "team-201-renamed",
	}); err != nil {
		t.Fatalf("update binding: %v", err)
	}
	if got, ok := engine.Resolve(201); !ok || got.MemoryUserID != "mem-user-201" {
		t.Fatalf("Resolve(201) before Reload = %+v, %v; want old snapshot", got, ok)
	}

	engine.Reload()
	if got, ok := engine.Resolve(201); !ok || got.MemoryUserID != "mem-user-201-renamed" || got.TeamID != "team-201-renamed" {
		t.Fatalf("Resolve(201) after Reload = %+v, %v; want renamed binding", got, ok)
	}
	if _, ok := engine.Resolve(202); !ok {
		t.Fatal("Resolve(202) after Reload = false, want true")
	}

	if _, err := store.UpdateMemoryBinding(ctx, row.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable binding: %v", err)
	}
	if _, ok := engine.Resolve(201); !ok {
		t.Fatal("Resolve(201) before Reload after disable = false, want old snapshot")
	}
	engine.Reload()
	if _, ok := engine.Resolve(201); ok {
		t.Fatal("Resolve(201) after Reload = true, want disabled binding hidden")
	}
}

// TestEngineTTLRefresh 覆盖后台 TTL 刷新在未显式 Reload 时也能看到存储变化。
func TestEngineTTLRefresh(t *testing.T) {
	first := memory.Binding{
		APIKeyID:     301,
		MemoryUserID: "mem-user-301",
		TeamID:       "team-301",
		AgentID:      "agent-301",
		Enabled:      true,
	}
	second := first
	second.MemoryUserID = "mem-user-301-new"
	store := &fakeBindingStore{bindings: []memory.Binding{first}}
	engine := memory.NewBindingEngine(store, 10*time.Millisecond)
	if err := engine.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	if got, ok := engine.Resolve(301); !ok || got != first {
		t.Fatalf("Resolve(301) = %+v, %v; want %+v, true", got, ok, first)
	}
	store.set([]memory.Binding{second}, nil)
	waitForResolve(t, engine, 301, second, true)
}

// TestEngineReloadFailureKeepsSnapshot 覆盖 Reload 失败与后台 TTL 刷新失败都保留旧快照，
// 存储恢复后后台刷新能自愈。
func TestEngineReloadFailureKeepsSnapshot(t *testing.T) {
	first := memory.Binding{
		APIKeyID:     401,
		MemoryUserID: "mem-user-401",
		TeamID:       "team-401",
		AgentID:      "agent-401",
		Enabled:      true,
	}
	second := first
	second.MemoryUserID = "mem-user-401-new"
	store := &fakeBindingStore{bindings: []memory.Binding{first}}
	engine := memory.NewBindingEngine(store, 10*time.Millisecond)
	if err := engine.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	store.set([]memory.Binding{second}, errors.New("db down"))
	engine.Reload()
	if got, ok := engine.Resolve(401); !ok || got != first {
		t.Fatalf("Resolve(401) after failed Reload = %+v, %v; want old snapshot", got, ok)
	}
	// 跨过多个 TTL 周期，刷新持续失败也不能清空或替换快照。
	time.Sleep(50 * time.Millisecond)
	if got, ok := engine.Resolve(401); !ok || got != first {
		t.Fatalf("Resolve(401) after failed TTL refresh = %+v, %v; want old snapshot", got, ok)
	}

	store.set([]memory.Binding{second}, nil)
	waitForResolve(t, engine, 401, second, true)
}

// TestEngineStartLoadFailure 覆盖首次加载失败必须由 Start 返回错误，且不会启动空快照。
func TestEngineStartLoadFailure(t *testing.T) {
	store := &fakeBindingStore{err: errors.New("db down")}
	engine := memory.NewBindingEngine(store, time.Hour)
	if err := engine.Start(); err == nil {
		t.Fatal("Start = nil, want error on initial load failure")
	}
	engine.Stop()
	if err := engine.Start(); err == nil {
		t.Fatal("Start second call = nil, want first error retained")
	}
	if _, ok := engine.Resolve(1); ok {
		t.Fatal("Resolve after failed Start = true, want false")
	}
}

// TestEngineSoftDeletedNotVisible 覆盖软删绑定在 Reload 后不可见，且同一 API Key 重新创建后可见。
func TestEngineSoftDeletedNotVisible(t *testing.T) {
	store := newEngineStore(t)
	ctx := context.Background()
	row := seedEngineBinding(t, store, 501, "", true)

	engine := memory.NewBindingEngine(engineModelStore{store}, time.Hour)
	if err := engine.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()
	if _, ok := engine.Resolve(501); !ok {
		t.Fatal("Resolve(501) before delete = false, want true")
	}

	if err := store.DeleteMemoryBinding(ctx, row.ID); err != nil {
		t.Fatalf("delete binding: %v", err)
	}
	engine.Reload()
	if _, ok := engine.Resolve(501); ok {
		t.Fatal("Resolve(soft deleted) = true, want false")
	}

	recreated := seedEngineBinding(t, store, 501, "task-501", true)
	if recreated.APIKeyID != 501 {
		t.Fatalf("recreated binding APIKeyID = %d, want 501", recreated.APIKeyID)
	}
	engine.Reload()
	if got, ok := engine.Resolve(501); !ok || got.TaskID != "task-501" {
		t.Fatalf("Resolve(recreated) = %+v, %v; want task-501", got, ok)
	}
}

// TestEngineConcurrentResolve 覆盖并发 Resolve/Identity 与 Reload/TTL 刷新无数据竞争，
// 且读方只会看到完整一致的绑定快照。
func TestEngineConcurrentResolve(t *testing.T) {
	first := memory.Binding{
		APIKeyID:     601,
		MemoryUserID: "mem-user-601",
		TeamID:       "team-601",
		AgentID:      "agent-601",
		Enabled:      true,
	}
	second := first
	second.MemoryUserID = "mem-user-601-alt"
	store := &fakeBindingStore{bindings: []memory.Binding{first}}
	engine := memory.NewBindingEngine(store, 5*time.Millisecond)
	if err := engine.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	var wg sync.WaitGroup
	const readers = 8
	const iterations = 200
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				if got, ok := engine.Resolve(601); ok {
					if got.APIKeyID != 601 || (got.MemoryUserID != "mem-user-601" && got.MemoryUserID != "mem-user-601-alt") {
						t.Errorf("Resolve(601) = %+v, want consistent snapshot", got)
						return
					}
					if got.TeamID != "team-601" || got.AgentID != "agent-601" || !got.Enabled {
						t.Errorf("Resolve(601) = %+v, want complete binding", got)
						return
					}
				}
				if got, ok := engine.Identity(601, "sess-1"); ok {
					if got.UserID != "mem-user-601" && got.UserID != "mem-user-601-alt" {
						t.Errorf("Identity(601) = %+v, want consistent binding", got)
						return
					}
					if got.TeamID != "team-601" || got.SessionID != "sess-1" || got.SpaceID != "" {
						t.Errorf("Identity(601) = %+v, want complete identity", got)
						return
					}
				}
				engine.Resolve(999)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			if i%2 == 0 {
				store.set([]memory.Binding{second}, nil)
			} else {
				store.set([]memory.Binding{first}, nil)
			}
			engine.Reload()
		}
	}()
	wg.Wait()
}
