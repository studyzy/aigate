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
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"
)

func TestRequestConfigCache_DedupesWithinRequest(t *testing.T) {
	t.Parallel()

	store, rec := newLockCapturingStore(t)
	ctx := context.Background()

	u := &User{Username: "u1", Enabled: true}
	if err := store.CreateUser(ctx, u); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := store.GetSettings(ctx); err != nil {
		t.Fatalf("GetSettings seed: %v", err)
	}

	rec.reset()
	for i := 0; i < 2; i++ {
		if _, err := store.GetUserByID(ctx, u.ID); err != nil {
			t.Fatalf("GetUserByID without cache: %v", err)
		}
	}
	if got := len(rec.all()); got != 2 {
		t.Fatalf("without cache SQL count = %d, want 2", got)
	}

	cctx := WithRequestConfigCache(ctx, store)
	// 幂等：重复挂载同一 Store 不应重置已有缓存或新建槽位。
	cctx = WithRequestConfigCache(cctx, store)
	rec.reset()
	for i := 0; i < 3; i++ {
		if _, err := store.GetUserByID(cctx, u.ID); err != nil {
			t.Fatalf("GetUserByID with cache: %v", err)
		}
	}
	for i := 0; i < 2; i++ {
		if _, err := store.GetSettings(cctx); err != nil {
			t.Fatalf("GetSettings with cache: %v", err)
		}
	}
	sqls := rec.all()
	if len(sqls) != 2 {
		t.Fatalf("with cache SQL count = %d, want 2; sqls=%v", len(sqls), sqls)
	}
	var userQueries, settingsQueries int
	for _, s := range sqls {
		if strings.Contains(s, "FROM `users`") {
			userQueries++
		}
		if strings.Contains(s, "settings") {
			settingsQueries++
		}
	}
	if userQueries != 1 || settingsQueries != 1 {
		t.Fatalf("userQueries=%d settingsQueries=%d, want 1 and 1; sqls=%v", userQueries, settingsQueries, sqls)
	}
}

func TestRequestConfigCache_ReturnsDeepCopies(t *testing.T) {
	t.Parallel()

	store, _ := newLockCapturingStore(t)
	ctx := context.Background()

	email := "orig@example.com"
	u := &User{
		Username:        "u1",
		Email:           &email,
		AllowedModelIDs: ModelIDList{101, 102},
		Enabled:         true,
	}
	if err := store.CreateUser(ctx, u); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := store.GetSettings(ctx); err != nil {
		t.Fatalf("GetSettings seed: %v", err)
	}

	cctx := WithRequestConfigCache(ctx, store)
	got1, err := store.GetUserByID(cctx, u.ID)
	if err != nil {
		t.Fatalf("first GetUserByID: %v", err)
	}
	got1.Username = "hacked"
	*got1.Email = "hacked@example.com"
	got1.AllowedModelIDs[0] = 999

	got2, err := store.GetUserByID(cctx, u.ID)
	if err != nil {
		t.Fatalf("second GetUserByID: %v", err)
	}
	if got2.Username != "u1" {
		t.Fatalf("Username polluted: got %q, want %q", got2.Username, "u1")
	}
	if got2.Email == nil || *got2.Email != email {
		t.Fatalf("Email polluted or shared pointer: got %+v, want %q", got2.Email, email)
	}
	if len(got2.AllowedModelIDs) != 2 || got2.AllowedModelIDs[0] != 101 {
		t.Fatalf("AllowedModelIDs polluted: got %v", got2.AllowedModelIDs)
	}

	st1, err := store.GetSettings(cctx)
	if err != nil {
		t.Fatalf("first GetSettings: %v", err)
	}
	origRPM := st1.GlobalRPMLimit
	st1.GlobalRPMLimit = origRPM + 12345
	st2, err := store.GetSettings(cctx)
	if err != nil {
		t.Fatalf("second GetSettings: %v", err)
	}
	if st2.GlobalRPMLimit != origRPM {
		t.Fatalf("GlobalRPMLimit polluted: got %d, want %d", st2.GlobalRPMLimit, origRPM)
	}
}

func TestRequestConfigCache_ErrorNotCached(t *testing.T) {
	t.Parallel()

	store, _ := newLockCapturingStore(t)
	ctx := context.Background()
	cctx := WithRequestConfigCache(ctx, store)

	if _, err := store.GetUserByID(cctx, 88888); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("expected ErrRecordNotFound, got %v", err)
	}
	if err := store.db.Create(&User{ID: 88888, Username: "late", Enabled: true}).Error; err != nil {
		t.Fatalf("insert late user: %v", err)
	}
	got, err := store.GetUserByID(cctx, 88888)
	if err != nil {
		t.Fatalf("GetUserByID after insert: %v", err)
	}
	if got.Username != "late" {
		t.Fatalf("Username = %q, want %q", got.Username, "late")
	}
}

func TestRequestConfigCache_CrossRequestFreshAndTxIsolation(t *testing.T) {
	t.Parallel()

	store, _ := newLockCapturingStore(t)
	ctx := context.Background()

	u := &User{Username: "u1", Enabled: true, MaxParallelRequests: 10}
	if err := store.CreateUser(ctx, u); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := store.GetSettings(ctx); err != nil {
		t.Fatalf("GetSettings seed: %v", err)
	}

	ctxA := WithRequestConfigCache(ctx, store)
	ua, err := store.GetUserByID(ctxA, u.ID)
	if err != nil || !ua.Enabled {
		t.Fatalf("prime ctxA GetUserByID: u=%+v err=%v", ua, err)
	}
	if _, err := store.GetSettings(ctxA); err != nil {
		t.Fatalf("prime ctxA GetSettings: %v", err)
	}

	if err := store.db.Model(&User{}).Where("id = ?", u.ID).Update("enabled", false).Error; err != nil {
		t.Fatalf("update enabled=false: %v", err)
	}
	ctxB := WithRequestConfigCache(ctx, store)
	ub, err := store.GetUserByID(ctxB, u.ID)
	if err != nil {
		t.Fatalf("ctxB GetUserByID: %v", err)
	}
	if ub.Enabled {
		t.Fatalf("ctxB should see Enabled=false")
	}
	uaAgain, err := store.GetUserByID(ctxA, u.ID)
	if err != nil || !uaAgain.Enabled {
		t.Fatalf("ctxA should keep cached Enabled=true: u=%+v err=%v", uaAgain, err)
	}

	err = store.WithTx(ctxA, func(tx *Store) error {
		if err := tx.db.Model(&User{}).Where("id = ?", u.ID).Update("max_parallel_requests", 77).Error; err != nil {
			return err
		}
		got, err := tx.GetUserByID(ctxA, u.ID)
		if err != nil {
			return err
		}
		if got.MaxParallelRequests != 77 {
			t.Fatalf("tx.GetUserByID MaxParallelRequests = %d, want 77", got.MaxParallelRequests)
		}
		if _, err := tx.GetSettings(ctxA); err != nil {
			return err
		}
		if err := tx.db.Model(&Setting{}).Where("id = ?", 1).Update("global_rpm_limit", 4321).Error; err != nil {
			return err
		}
		st, err := tx.GetSettings(ctxA)
		if err != nil {
			return err
		}
		if st.GlobalRPMLimit != 4321 {
			t.Fatalf("tx.GetSettings GlobalRPMLimit = %d, want 4321", st.GlobalRPMLimit)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}
}
