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
	"bytes"
	"context"
	"net/http"
	"testing"

	"aigate/internal/model"
)

type task4ModelOption struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type task4ModelsResp struct {
	ServiceModels []task4ModelOption `json:"service_models"` // renamed:asserts-absence
}

// TestUserModelsReturnsOnlyExistingKeyBindings 校验候选模型只包含当前用户已有密钥绑定过且启用的模型。
func TestUserModelsReturnsOnlyExistingKeyBindings(t *testing.T) {
	srv, store := newTestServer(t)
	_, adminToken := seedUser(t, store, "root", model.RoleAdmin, 0, true)
	uid, userToken := seedUser(t, store, "um-user", model.RoleUser, 0, true)
	_, noKeyToken := seedUser(t, store, "um-nokey", model.RoleUser, 0, true)

	enabledBound := seedServiceModelViaAPI(t, srv, adminToken, "um-svc-bound")
	enabledUnbound := seedServiceModelViaAPI(t, srv, adminToken, "um-svc-unbound")
	disabledBound := seedServiceModelViaAPI(t, srv, adminToken, "um-svc-disabled")
	if _, err := store.UpdateServiceModel(context.Background(), disabledBound, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable service model: %v", err)
	}
	seedAdminKeyForUser(t, srv, adminToken, uid, enabledBound)
	seedAdminKeyForUser(t, srv, adminToken, uid, disabledBound)

	status, body := doRequest(t, srv, http.MethodGet, "/api/user/models", userToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[task4ModelsResp](t, body)
	if len(got.ServiceModels) != 1 {
		t.Fatalf("service_models = %+v, want only the enabled bound model", got.ServiceModels) // renamed:asserts-absence
	}
	opt := got.ServiceModels[0]
	if opt.ID != enabledBound {
		t.Errorf("service_models[0].id = %d, want %d", opt.ID, enabledBound) // renamed:asserts-absence
	}
	if opt.Name != "um-svc-bound" {
		t.Errorf("service_models[0].name = %q, want um-svc-bound", opt.Name) // renamed:asserts-absence
	}
	if opt.ID == enabledUnbound || opt.ID == disabledBound {
		t.Errorf("unexpected model in candidates: %+v", opt)
	}

	// 没有任何密钥的用户必须返回空数组而不是 null。
	status, body = doRequest(t, srv, http.MethodGet, "/api/user/models", noKeyToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	empty := mustDecode[task4ModelsResp](t, body)
	if empty.ServiceModels == nil || len(empty.ServiceModels) != 0 {
		t.Errorf("no-key service_models = %#v, want empty array", empty.ServiceModels) // renamed:asserts-absence
	}
	if !bytes.Contains(body, []byte(`"service_models":[]`)) { // renamed:asserts-absence
		t.Errorf("no-key response should contain empty array, got %s", body)
	}

	// 未认证返回 401。
	status, body = doRequest(t, srv, http.MethodGet, "/api/user/models", "", nil)
	assertStatus(t, status, http.StatusUnauthorized, body)
}
