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

// 进程内身份 context 通道的黑盒测试：身份只由进程内代码经 WithInternalIdentity 写入，
// 与外部 HTTP 凭据（Authorization 头 / 会话 Cookie）之间互不注入。
package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tencentcloud/aigate/internal/auth"
	"github.com/tencentcloud/aigate/internal/model"
)

// identityRequest 用进程内身份构造一次直接驱动中间件的请求；identity 为 nil 时不写入身份。
func identityRequest(
	t *testing.T,
	store *model.Store,
	middleware func(*model.Store, http.Handler) http.Handler,
	method, target string,
	identity func(context.Context) context.Context,
	headers map[string]string,
) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	if identity != nil {
		req = req.WithContext(identity(req.Context()))
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	middleware(store, http.HandlerFunc(echoUser)).ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// TestRequireAdmin_InternalIdentity 覆盖内部用户走既有启用/角色校验、优先于无效 Authorization 头，
// 以及无内部身份的外部请求行为不变。
func TestRequireAdmin_InternalIdentity(t *testing.T) {
	store := newTestStore(t)
	adminID, adminToken := seedAdmin(t, store)
	userID, _ := seedUser(t, store, "alice", model.RoleUser, true)
	disabledAdminID, _ := seedUser(t, store, "bob", model.RoleAdmin, false)

	admin, err := store.GetUserByID(context.Background(), adminID)
	if err != nil {
		t.Fatalf("load admin user: %v", err)
	}
	regular, err := store.GetUserByID(context.Background(), userID)
	if err != nil {
		t.Fatalf("load regular user: %v", err)
	}
	disabledAdmin, err := store.GetUserByID(context.Background(), disabledAdminID)
	if err != nil {
		t.Fatalf("load disabled admin: %v", err)
	}

	cases := []struct {
		name       string
		identity   func(context.Context) context.Context
		headers    map[string]string
		wantStatus int
		wantMsg    string
	}{
		{
			name: "内部管理员无 Authorization 头放行",
			identity: func(ctx context.Context) context.Context {
				return auth.WithInternalIdentity(ctx, admin, nil)
			},
			wantStatus: http.StatusOK,
		},
		{
			name: "内部管理员忽略无效 Authorization 头",
			identity: func(ctx context.Context) context.Context {
				return auth.WithInternalIdentity(ctx, admin, nil)
			},
			headers:    map[string]string{"Authorization": "Bearer no-such-token"},
			wantStatus: http.StatusOK,
		},
		{
			name: "内部普通用户 403",
			identity: func(ctx context.Context) context.Context {
				return auth.WithInternalIdentity(ctx, regular, nil)
			},
			wantStatus: http.StatusForbidden,
			wantMsg:    "insufficient role",
		},
		{
			name: "内部禁用管理员 401",
			identity: func(ctx context.Context) context.Context {
				return auth.WithInternalIdentity(ctx, disabledAdmin, nil)
			},
			wantStatus: http.StatusUnauthorized,
			wantMsg:    "user is disabled",
		},
		{
			name:       "无内部身份且无头 401",
			wantStatus: http.StatusUnauthorized,
			wantMsg:    "missing or invalid bearer token",
		},
		{
			name: "外部伪造身份头不生效",
			headers: map[string]string{
				"X-User-Id":           "1",
				"X-Auth-User":         "root",
				"X-Internal-User":     "root",
				"X-Internal-Identity": "admin",
			},
			wantStatus: http.StatusUnauthorized,
			wantMsg:    "missing or invalid bearer token",
		},
		{
			name:       "无内部身份时既有 Bearer 路径不变",
			headers:    map[string]string{"Authorization": "Bearer " + adminToken},
			wantStatus: http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := identityRequest(t, store, auth.RequireAdmin, http.MethodGet, "/admin/anything", tc.identity, tc.headers)
			assertStatus(t, status, tc.wantStatus, body)
			if tc.wantStatus == http.StatusOK {
				var got struct {
					ID   uint   `json:"id"`
					Role string `json:"role"`
				}
				if err := json.Unmarshal(body, &got); err != nil {
					t.Fatalf("decode echo body: %v (body=%s)", err, body)
				}
				if got.ID != adminID || got.Role != model.RoleAdmin {
					t.Fatalf("context 用户 = {id:%d role:%s}, want admin {id:%d role:%s}",
						got.ID, got.Role, adminID, model.RoleAdmin)
				}
				return
			}
			if eb := decodeError(t, body); eb.Error.Message != tc.wantMsg {
				t.Fatalf("error.message = %q, want %q", eb.Error.Message, tc.wantMsg)
			}
		})
	}

	// 内部身份无会话，写方法不应触发 CSRF 校验。
	status, body := identityRequest(t, store, auth.RequireAdmin, http.MethodPost, "/admin/anything",
		func(ctx context.Context) context.Context {
			return auth.WithInternalIdentity(ctx, admin, nil)
		}, nil)
	assertStatus(t, status, http.StatusOK, body)
}

// TestInternalIdentityContextAccessors 覆盖三个导出函数的读写语义与空 context 行为。
func TestInternalIdentityContextAccessors(t *testing.T) {
	ctx := context.Background()
	if u, ok := auth.InternalUserFromContext(ctx); ok || u != nil {
		t.Fatalf("空 context 不应返回内部用户: u=%+v ok=%v", u, ok)
	}
	if k, ok := auth.InternalAPIKeyFromContext(ctx); ok || k != nil {
		t.Fatalf("空 context 不应返回内部密钥: k=%+v ok=%v", k, ok)
	}

	u := &model.User{ID: 11, Username: "owner", Role: model.RoleAdmin}
	k := &model.APIKey{ID: 22, UserID: 11}
	ctx = auth.WithInternalIdentity(ctx, u, k)

	gotU, ok := auth.InternalUserFromContext(ctx)
	if !ok || gotU != u {
		t.Fatalf("InternalUserFromContext = (%+v, %v), want (%+v, true)", gotU, ok, u)
	}
	gotK, ok := auth.InternalAPIKeyFromContext(ctx)
	if !ok || gotK != k {
		t.Fatalf("InternalAPIKeyFromContext = (%+v, %v), want (%+v, true)", gotK, ok, k)
	}
}
