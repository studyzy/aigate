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

package userapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tencentcloud/aigate/internal/ratelimit"
	"github.com/tencentcloud/aigate/internal/userapi"
)

// TestOIDCCallbackTriggersUserCreatedHook 验证 OIDC 自动建号/复用成功后会触发 WithUserCreatedHook。
func TestOIDCCallbackTriggersUserCreatedHook(t *testing.T) {
	store := newTestStore(t)
	idp := startMockOIDP(t)
	cfg := enableOIDC(t, idp.issuer)

	got := make(chan uint, 8)
	mux := http.NewServeMux()
	userapi.Register(mux, store, ratelimit.NewMemory(), userapi.WithOIDC(cfg), userapi.WithUserCreatedHook(func(id uint) {
		got <- id
	}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	state, cookie := beginOIDCLogin(t, srv, idp)
	resp := doCallback(t, srv, state, "code-1", cookie)
	assertOIDCSuccess(t, resp)

	var userID uint
	select {
	case userID = <-got:
	default:
		t.Fatal("user created hook not called after OIDC callback")
	}
	u, err := store.GetUserByID(t.Context(), userID)
	if err != nil || u.Email == nil || *u.Email != "alice@example.com" {
		t.Fatalf("hook userID %d not found or email mismatch: %+v err=%v", userID, u, err)
	}
}
