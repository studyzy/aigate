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

package model_test

import (
	"context"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

func TestOIDCLoginStateSingleUseAndExpiry(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := context.Background()
	now := time.Unix(1000, 0)
	for _, st := range []*model.OIDCLoginState{
		{StateHash: "h1", Nonce: "n1", CodeVerifier: "v1", ExpiresAt: now.Add(10 * time.Minute), CreatedAt: now},
		{StateHash: "h2", Nonce: "n2", CodeVerifier: "v2", ExpiresAt: now.Add(-time.Second), CreatedAt: now.Add(-time.Hour)},
	} {
		if err := store.CreateOIDCLoginState(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.ConsumeOIDCLoginState(ctx, "h1", now)
	if err != nil || got.Nonce != "n1" || got.CodeVerifier != "v1" {
		t.Fatalf("consume h1 = %+v, %v", got, err)
	}
	if _, err := store.ConsumeOIDCLoginState(ctx, "h1", now); !model.IsNotFound(err) {
		t.Fatalf("second consume err = %v, want not found", err)
	}
	if _, err := store.ConsumeOIDCLoginState(ctx, "h2", now); !model.IsNotFound(err) {
		t.Fatalf("expired consume err = %v, want not found", err)
	}
	var n int64
	store.UnscopedDB().Model(&model.OIDCLoginState{}).Where("state_hash = ?", "h2").Count(&n)
	if n != 0 {
		t.Fatalf("expired row must be deleted on consume, count = %d", n)
	}
	if err := store.CreateOIDCLoginState(ctx, &model.OIDCLoginState{StateHash: "h3", Nonce: "n3", CodeVerifier: "v3", ExpiresAt: now.Add(-time.Second), CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteExpiredOIDCLoginStates(ctx, now); err != nil {
		t.Fatal(err)
	}
	store.UnscopedDB().Model(&model.OIDCLoginState{}).Where("state_hash = ?", "h3").Count(&n)
	if n != 0 {
		t.Fatalf("DeleteExpiredOIDCLoginStates must remove expired rows, count = %d", n)
	}
}
