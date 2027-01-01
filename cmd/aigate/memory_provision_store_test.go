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

package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/memory"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// newMemoryProvisionTestStore 打开临时 SQLite 库并配置测试主密钥；不调用 t.Parallel。
func newMemoryProvisionTestStore(t *testing.T) *model.Store {
	t.Helper()
	dsn := testdb.DSN(filepath.Join(t.TempDir(), "memory-provision.db"))
	testdb.Seed(t, dsn)
	if err := crypto.Configure(strings.Repeat("ab", 32), ""); err != nil {
		t.Fatalf("configure crypto: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	store, err := model.Open(model.DBTypeSQLite, dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestMemoryUserMappingRepoEncryptsUserKey 验证 user_key_plain 落库加密、读取解密还原。
func TestMemoryUserMappingRepoEncryptsUserKey(t *testing.T) {
	store := newMemoryProvisionTestStore(t)
	ctx := context.Background()
	repo := memoryUserMappingRepo{store: store}

	if _, err := repo.GetByUserID(ctx, 42); !errors.Is(err, memory.ErrMappingNotFound) {
		t.Fatalf("GetByUserID missing err = %v, want ErrMappingNotFound", err)
	}

	ok, err := repo.Acquire(ctx, 42, "lease-tok-1", time.Now().UTC().Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("Acquire = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = repo.Update(ctx, 42, "lease-tok-1", map[string]any{
		"user_key_plain": "sk-mem-secret",
		"memory_user_id": "mem-u-42",
		"team_id":        "team-42",
		"agent_id":       "agent-42",
	})
	if err != nil || !ok {
		t.Fatalf("Update = (%v, %v), want (true, nil)", ok, err)
	}

	row, err := store.GetMemoryUserMappingByUserID(ctx, 42)
	if err != nil {
		t.Fatalf("GetMemoryUserMappingByUserID: %v", err)
	}
	if row.UserKeyEnc == "" || row.UserKeyEnc == "sk-mem-secret" || !strings.HasPrefix(row.UserKeyEnc, "enc:") {
		t.Fatalf("stored UserKeyEnc is not encrypted: %q", row.UserKeyEnc)
	}

	got, err := repo.GetByUserID(ctx, 42)
	if err != nil {
		t.Fatalf("GetByUserID: %v", err)
	}
	if got.UserKeyPlain != "sk-mem-secret" || got.MemoryUserID != "mem-u-42" ||
		got.TeamID != "team-42" || got.AgentID != "agent-42" || got.Status != model.MemoryUserMappingPending {
		t.Fatalf("GetByUserID = %+v, want decrypted mapping", got)
	}

	// 租约 token 不匹配时不得更新。
	if ok, err := repo.Update(ctx, 42, "wrong-token", map[string]any{"team_id": "team-other"}); err != nil || ok {
		t.Fatalf("Update with wrong token = (%v, %v), want (false, nil)", ok, err)
	}
}

// TestMemoryUserMappingStoreListUserMappings 验证 UserMappingStore 适配只返回活跃映射。
func TestMemoryUserMappingStoreListUserMappings(t *testing.T) {
	store := newMemoryProvisionTestStore(t)
	ctx := context.Background()

	enabledUser := &model.User{Username: "map-active", Type: model.UserTypeUser, Enabled: true}
	if err := store.CreateUser(ctx, enabledUser); err != nil {
		t.Fatalf("create user: %v", err)
	}
	disabledUser := &model.User{Username: "map-disabled", Type: model.UserTypeUser, Enabled: true}
	if err := store.CreateUser(ctx, disabledUser); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if _, err := store.UpdateUser(ctx, disabledUser.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable user: %v", err)
	}

	for i, row := range []model.MemoryUserMapping{
		{UserID: enabledUser.ID, MemoryUserID: "mu-1", TeamID: "t-1", AgentID: "a-1", Status: model.MemoryUserMappingActive},
		{UserID: disabledUser.ID, MemoryUserID: "mu-2", TeamID: "t-2", AgentID: "a-2", Status: model.MemoryUserMappingActive},
		{UserID: 99999, MemoryUserID: "mu-3", TeamID: "t-3", AgentID: "a-3", Status: model.MemoryUserMappingPending},
	} {
		token := strings.Repeat("a", 16) + strconv.Itoa(i)
		if ok, err := store.AcquireMemoryUserMappingLease(ctx, row.UserID, token, time.Now().UTC().Add(time.Minute), nil); err != nil || !ok {
			t.Fatalf("acquire lease for %d: (%v, %v)", row.UserID, ok, err)
		}
		if row.Status == model.MemoryUserMappingActive {
			if _, err := store.UpdateMemoryUserMappingByLease(ctx, row.UserID, token, map[string]any{
				"memory_user_id": row.MemoryUserID,
				"team_id":        row.TeamID,
				"agent_id":       row.AgentID,
				"status":         model.MemoryUserMappingActive,
			}); err != nil {
				t.Fatalf("activate mapping for %d: %v", row.UserID, err)
			}
		}
	}

	list, err := (memoryUserMappingStore{store: store}).ListUserMappings(ctx)
	if err != nil {
		t.Fatalf("ListUserMappings: %v", err)
	}
	if len(list) != 1 || list[0].OwnerUserID != enabledUser.ID ||
		list[0].MemoryUserID != "mu-1" || list[0].TeamID != "t-1" || list[0].AgentID != "a-1" {
		t.Fatalf("ListUserMappings = %+v, want single active enabled-user mapping", list)
	}
}

// TestMemoryUserDirectory 验证 UserDirectory 适配器的查询、软删判定与启用列表。
func TestMemoryUserDirectory(t *testing.T) {
	store := newMemoryProvisionTestStore(t)
	ctx := context.Background()
	dir := memoryUserDirectory{store: store}

	u := &model.User{Username: "dir-user", Type: model.UserTypeUser, Enabled: true}
	if err := store.CreateUser(ctx, u); err != nil {
		t.Fatalf("create user: %v", err)
	}
	proj := &model.User{Username: "dir-proj", Type: model.UserTypeProject, Enabled: true}
	if err := store.CreateUser(ctx, proj); err != nil {
		t.Fatalf("create project: %v", err)
	}
	off := &model.User{Username: "dir-off", Type: model.UserTypeUser, Enabled: true}
	if err := store.CreateUser(ctx, off); err != nil {
		t.Fatalf("create disabled candidate: %v", err)
	}
	if _, err := store.UpdateUser(ctx, off.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable user: %v", err)
	}

	got, err := dir.GetUser(ctx, proj.ID)
	if err != nil || got.Username != "dir-proj" || got.Type != "project" || !got.Enabled {
		t.Fatalf("GetUser(project) = (%+v, %v)", got, err)
	}
	if _, err := dir.GetUser(ctx, 987654); !errors.Is(err, memory.ErrUserNotFound) {
		t.Fatalf("GetUser missing err = %v, want ErrUserNotFound", err)
	}
	users, err := dir.ListEnabledUsers(ctx)
	if err != nil {
		t.Fatalf("ListEnabledUsers: %v", err)
	}
	seen := map[uint]bool{}
	for _, item := range users {
		seen[item.ID] = true
	}
	if !seen[u.ID] || !seen[proj.ID] || seen[off.ID] {
		t.Fatalf("ListEnabledUsers ids = %+v, want enabled user/project only", seen)
	}
}

// TestListInternalMemoryLLMKeys 只挑出属主为 admin 且名为 memory-core-llm 的未删除 key。
func TestListInternalMemoryLLMKeys(t *testing.T) {
	store := newMemoryProvisionTestStore(t)
	ctx := context.Background()

	adminUser := &model.User{Username: "admin", Role: model.RoleAdmin, Type: model.UserTypeUser, Enabled: true}
	if err := store.CreateUser(ctx, adminUser); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	other := &model.User{Username: "bob", Role: model.RoleUser, Type: model.UserTypeUser, Enabled: true}
	if err := store.CreateUser(ctx, other); err != nil {
		t.Fatalf("create other user: %v", err)
	}

	seq := 0
	mk := func(name string, owner uint) *model.APIKey {
		seq++
		k := &model.APIKey{
			Name:             name,
			UserID:           owner,
			ProxyTokenHash:   strings.Repeat("0", 56) + fmt.Sprintf("%08d", seq),
			ProxyTokenPrefix: "sk-ag-test",
			Enabled:          true,
		}
		if err := store.CreateAPIKeyWithServiceModels(ctx, k, []uint{0}); err != nil {
			t.Fatalf("create api key %s: %v", name, err)
		}
		return k
	}
	wantKey := mk("memory-core-llm", adminUser.ID)
	_ = mk("memory-core-llm", other.ID)
	_ = mk("other-key", adminUser.ID)
	delKey := mk("memory-core-llm", adminUser.ID)
	if err := store.DeleteAPIKey(ctx, delKey.ID); err != nil {
		t.Fatalf("delete api key: %v", err)
	}

	ids, err := listInternalMemoryLLMKeys(ctx, store)
	if err != nil {
		t.Fatalf("listInternalMemoryLLMKeys: %v", err)
	}
	if len(ids) != 1 || ids[0] != wantKey.ID {
		t.Fatalf("listInternalMemoryLLMKeys = %v, want [%d]", ids, wantKey.ID)
	}
}

// TestMemoryUserMappingRepoListDueUserIDs 验证仓储适配层按到期时间返回 pending/failed 用户。
func TestMemoryUserMappingRepoListDueUserIDs(t *testing.T) {
	store := newMemoryProvisionTestStore(t)
	ctx := context.Background()
	repo := memoryUserMappingRepo{store: store}
	now := time.Now().UTC().Truncate(time.Millisecond)
	past := now.Add(-time.Minute)
	future := now.Add(time.Hour)

	// user 1: 到期 pending；user 2: 未到期 pending；user 3: 到期 failed；user 4: 到期但已 active。
	if ok, err := repo.Acquire(ctx, 1, "tok-1", now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("Acquire(1) = (%v, %v)", ok, err)
	}
	if _, err := repo.Update(ctx, 1, "tok-1", map[string]any{"next_retry_at": &past, "lease_until": (*time.Time)(nil)}); err != nil {
		t.Fatalf("Update(1) next_retry_at: %v", err)
	}
	if ok, err := repo.Acquire(ctx, 2, "tok-2", now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("Acquire(2) = (%v, %v)", ok, err)
	}
	if _, err := repo.Update(ctx, 2, "tok-2", map[string]any{"next_retry_at": &future, "lease_until": (*time.Time)(nil)}); err != nil {
		t.Fatalf("Update(2) next_retry_at: %v", err)
	}
	if ok, err := repo.Acquire(ctx, 3, "tok-3", now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("Acquire(3) = (%v, %v)", ok, err)
	}
	past3 := past.Add(-time.Second)
	if _, err := repo.Update(ctx, 3, "tok-3", map[string]any{"status": model.MemoryUserMappingFailed, "next_retry_at": &past3, "lease_until": (*time.Time)(nil)}); err != nil {
		t.Fatalf("Update(3) failed: %v", err)
	}
	if ok, err := repo.Acquire(ctx, 4, "tok-4", now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("Acquire(4) = (%v, %v)", ok, err)
	}
	if _, err := repo.Update(ctx, 4, "tok-4", map[string]any{"next_retry_at": &past, "lease_until": (*time.Time)(nil), "status": model.MemoryUserMappingActive}); err != nil {
		t.Fatalf("Update(4) active: %v", err)
	}

	// user 5: 到期 pending 但租约仍未过期，不得被扫描选中。
	if ok, err := repo.Acquire(ctx, 5, "tok-5", now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("Acquire(5) = (%v, %v)", ok, err)
	}
	if _, err := repo.Update(ctx, 5, "tok-5", map[string]any{"next_retry_at": &past}); err != nil {
		t.Fatalf("Update(5) next_retry_at: %v", err)
	}

	got, err := repo.ListDueUserIDs(ctx, now, 200)
	if err != nil {
		t.Fatalf("ListDueUserIDs: %v", err)
	}
	if len(got) != 2 || got[0] != 3 || got[1] != 1 {
		t.Fatalf("ListDueUserIDs = %v, want [3 1]（user 3 到期更早排前）", got)
	}
}
