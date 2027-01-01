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

// engineTestUserMappingStore 是可控的 memory.UserMappingStore 测试实现，避免与其它测试文件类型冲突。
type engineTestUserMappingStore struct {
	mu       sync.Mutex
	mappings []memory.UserMapping
	err      error
}

// ListUserMappings 返回当前用户映射列表或注入的错误。
func (s *engineTestUserMappingStore) ListUserMappings(context.Context) ([]memory.UserMapping, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	return append([]memory.UserMapping(nil), s.mappings...), nil
}

// set 替换用户映射列表与错误注入状态。
func (s *engineTestUserMappingStore) set(mappings []memory.UserMapping, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mappings = append([]memory.UserMapping(nil), mappings...)
	s.err = err
}

// TestEngineUserAutoMappingPriority 覆盖内部专用 key 排除 > 手工绑定（含 enabled=false 显式关闭）
// > 按 ownerUserID 用户自动映射的优先级，以及旧接口按 ownerUserID=0 委托的兼容性。
func TestEngineUserAutoMappingPriority(t *testing.T) {
	store := &fakeBindingStore{bindings: []memory.Binding{
		{APIKeyID: 10, MemoryUserID: "manual-user-10", TeamID: "manual-team-10", AgentID: "manual-agent-10", TaskID: "manual-task-10", Enabled: true},
		{APIKeyID: 11, MemoryUserID: "manual-user-11", TeamID: "manual-team-11", Enabled: false},
		{APIKeyID: 13, MemoryUserID: "manual-user-13", TeamID: "manual-team-13", Enabled: true},
	}}
	userStore := &engineTestUserMappingStore{mappings: []memory.UserMapping{
		{OwnerUserID: 5, MemoryUserID: "auto-user-5", TeamID: "auto-team-5", AgentID: "auto-agent-5"},
	}}
	internalKeys := []uint{13}
	engine := memory.NewBindingEngine(store, time.Hour,
		memory.WithUserMappingStore(userStore),
		memory.WithInternalKeyResolver(func(context.Context) ([]uint, error) {
			return append([]uint(nil), internalKeys...), nil
		}),
	)
	if err := engine.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	// 手工启用绑定优先于用户自动映射，并保留 TaskID。
	wantManual := memory.Identity{
		TeamID: "manual-team-10", UserID: "manual-user-10", AgentID: "manual-agent-10", SessionID: "s1", TaskID: "manual-task-10",
	}
	if got, ok := engine.IdentityFor(10, 5, "s1"); !ok || got != wantManual {
		t.Fatalf("IdentityFor(10, 5, s1) = %+v, %v; want %+v, true", got, ok, wantManual)
	}

	// 手工 enabled=false 是显式关闭例外，不落入自动映射。
	if got, ok := engine.IdentityFor(11, 5, "s1"); ok || got != (memory.Identity{}) {
		t.Fatalf("IdentityFor(11, 5, s1) = %+v, %v; want zero, false", got, ok)
	}
	if _, ok := engine.ResolveFor(11, 5); ok {
		t.Fatal("ResolveFor(11, 5) = true, want false")
	}

	// 无手工绑定时按 ownerUserID 自动映射（TaskID 为空）。
	wantAuto := memory.Identity{
		TeamID: "auto-team-5", UserID: "auto-user-5", AgentID: "auto-agent-5", SessionID: "s1",
	}
	if got, ok := engine.IdentityFor(12, 5, "s1"); !ok || got != wantAuto {
		t.Fatalf("IdentityFor(12, 5, s1) = %+v, %v; want %+v, true", got, ok, wantAuto)
	}
	wantAutoBinding := memory.Binding{
		APIKeyID: 12, MemoryUserID: "auto-user-5", TeamID: "auto-team-5", AgentID: "auto-agent-5", Enabled: true,
	}
	if got, ok := engine.ResolveFor(12, 5); !ok || got != wantAutoBinding {
		t.Fatalf("ResolveFor(12, 5) = %+v, %v; want %+v, true", got, ok, wantAutoBinding)
	}

	// ownerUserID=0 不走自动映射；旧 Resolve / Identity 与旧签名保持等价。
	if _, ok := engine.IdentityFor(12, 0, "s1"); ok {
		t.Fatal("IdentityFor(12, 0, s1) = true, want false")
	}
	if got, ok := engine.Identity(12, "s1"); ok || got != (memory.Identity{}) {
		t.Fatalf("Identity(12, s1) = %+v, %v; want zero, false", got, ok)
	}
	if _, ok := engine.Resolve(12); ok {
		t.Fatal("Resolve(12) = true, want false")
	}
	if got, ok := engine.Identity(10, "s1"); !ok || got.UserID != "manual-user-10" {
		t.Fatalf("Identity(10, s1) = %+v, %v; want manual binding", got, ok)
	}

	// 内部专用 LLM key 排除优先级最高，即使配置了 enabled=true 的手工绑定也不返回。
	if _, ok := engine.IdentityFor(13, 1, "s1"); ok {
		t.Fatal("IdentityFor(13, 1, s1) = true, want false for internal key")
	}
	if _, ok := engine.ResolveFor(13, 0); ok {
		t.Fatal("ResolveFor(13, 0) = true, want false for internal key")
	}

	// 内部 key 列表在下次 reload 更新后生效。
	internalKeys = nil
	engine.Reload()
	if _, ok := engine.IdentityFor(13, 1, "s1"); !ok {
		t.Fatal("IdentityFor(13, 1, s1) after removing internal key = false, want true")
	}
}

// TestEngineReloadFailureKeepsOldUserSnapshot 覆盖用户映射或内部 key 解析失败时整体 reload 失败，
// 旧的用户映射、内部 key 排除与手工绑定快照均保留。
func TestEngineReloadFailureKeepsOldUserSnapshot(t *testing.T) {
	store := &fakeBindingStore{bindings: []memory.Binding{
		{APIKeyID: 20, MemoryUserID: "manual-user-20", TeamID: "manual-team-20", Enabled: true},
	}}
	userStore := &engineTestUserMappingStore{mappings: []memory.UserMapping{
		{OwnerUserID: 5, MemoryUserID: "auto-user-5", TeamID: "auto-team-5"},
	}}
	var internalErr error
	engine := memory.NewBindingEngine(store, time.Hour,
		memory.WithUserMappingStore(userStore),
		memory.WithInternalKeyResolver(func(context.Context) ([]uint, error) {
			if internalErr != nil {
				return nil, internalErr
			}
			return []uint{21}, nil
		}),
	)
	if err := engine.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	// 用户映射读取失败：同时把绑定改成空也不能替换旧快照。
	userStore.set(nil, errors.New("user mapping db down"))
	store.set(nil, nil)
	engine.Reload()
	if _, ok := engine.ResolveFor(12, 5); !ok {
		t.Fatal("user mapping snapshot cleared after failed Reload")
	}
	if _, ok := engine.Resolve(20); !ok {
		t.Fatal("manual binding snapshot replaced after failed user mapping Reload")
	}
	if _, ok := engine.ResolveFor(21, 5); ok {
		t.Fatal("internal key 21 lost exclusion after failed Reload")
	}

	// 用户映射恢复但内部 key 解析失败：同样保留旧快照。
	userStore.set([]memory.UserMapping{{OwnerUserID: 6, MemoryUserID: "auto-user-6"}}, nil)
	internalErr = errors.New("internal key resolver down")
	engine.Reload()
	if _, ok := engine.ResolveFor(12, 6); ok {
		t.Fatal("snapshot updated despite internal key resolver failure")
	}
	if _, ok := engine.ResolveFor(12, 5); !ok {
		t.Fatal("old user mapping lost after internal key resolver failure")
	}
	if _, ok := engine.ResolveFor(21, 5); ok {
		t.Fatal("internal key 21 should remain excluded after failed Reload")
	}

	// 全部恢复后 reload 成功，应用新快照。
	internalErr = nil
	engine.Reload()
	if _, ok := engine.ResolveFor(12, 6); !ok {
		t.Fatal("new user mapping not visible after recovery Reload")
	}
	if _, ok := engine.Resolve(20); ok {
		t.Fatal("removed manual binding still visible after successful Reload")
	}
}

// TestEngineUnmappedOwnerHook 覆盖未命中映射时触发后台开通 hook 的条件与去重：
// 仅当 ownerUserID!=0、非内部 key、无显式绑定（含 enabled=false）且无活跃映射时触发，返回 false 不影响本次请求。
func TestEngineUnmappedOwnerHook(t *testing.T) {
	store := &fakeBindingStore{bindings: []memory.Binding{
		{APIKeyID: 10, MemoryUserID: "manual-user-10", TeamID: "manual-team-10", Enabled: true},
		{APIKeyID: 11, MemoryUserID: "manual-user-11", TeamID: "manual-team-11", Enabled: false},
	}}
	userStore := &engineTestUserMappingStore{mappings: []memory.UserMapping{
		{OwnerUserID: 5, MemoryUserID: "auto-user-5", TeamID: "auto-team-5"},
	}}
	var mu sync.Mutex
	var fired []uint
	engine := memory.NewBindingEngine(store, time.Hour,
		memory.WithUserMappingStore(userStore),
		memory.WithInternalKeyResolver(func(context.Context) ([]uint, error) { return []uint{13}, nil }),
		memory.WithUnmappedOwnerHook(func(id uint) {
			mu.Lock()
			fired = append(fired, id)
			mu.Unlock()
		}),
	)
	if err := engine.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer engine.Stop()

	countFired := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(fired)
	}

	// 不触发的场景：内部 key、显式启用绑定（返回 true）、显式禁用绑定、ownerUserID=0。
	for _, tc := range []struct {
		keyID, owner uint
		wantOK       bool
	}{{13, 101, false}, {10, 101, true}, {11, 101, false}, {12, 0, false}} {
		if _, ok := engine.ResolveFor(tc.keyID, tc.owner); ok != tc.wantOK {
			t.Fatalf("ResolveFor(%d, %d) = %v, want %v", tc.keyID, tc.owner, ok, tc.wantOK)
		}
	}
	// 已有映射的 owner 正常返回 true 且不触发 hook。
	if _, ok := engine.ResolveFor(12, 5); !ok {
		t.Fatal("ResolveFor(12, 5) with existing user mapping = false, want true")
	}
	if got := countFired(); got != 0 {
		t.Fatalf("hook fired %d times on excluded cases, want 0", got)
	}

	// 未命中自动映射：IdentityFor 返回 false 并触发 hook；30 秒内重复请求去重，不同 owner 分别触发。
	if _, ok := engine.IdentityFor(14, 102, "s1"); ok {
		t.Fatal("IdentityFor for unmapped owner = true, want false")
	}
	engine.ResolveFor(14, 102)
	engine.IdentityFor(14, 102, "s2")
	engine.ResolveFor(15, 103)
	if got := countFired(); got != 2 {
		t.Fatalf("hook fired %d times after dedup, want 2", got)
	}
	mu.Lock()
	gotOwners := append([]uint(nil), fired...)
	mu.Unlock()
	if len(gotOwners) != 2 || gotOwners[0] != 102 || gotOwners[1] != 103 {
		t.Fatalf("hook owners = %v, want [102 103]", gotOwners)
	}
}

// TestEngineUnmappedOwnerHookNilSnapshot 快照未加载时保守不触发 hook。
func TestEngineUnmappedOwnerHookNilSnapshot(t *testing.T) {
	called := 0
	engine := memory.NewBindingEngine(&fakeBindingStore{}, time.Hour,
		memory.WithUnmappedOwnerHook(func(uint) { called++ }),
	)
	if _, ok := engine.ResolveFor(14, 102); ok || called != 0 {
		t.Fatalf("ResolveFor before load = (%v, called=%d), want (false, 0)", ok, called)
	}
}
