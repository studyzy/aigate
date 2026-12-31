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

// 内置 OpenAPI 服务器进程内调用的白盒测试：身份经 context 传递、进程内鉴权结果映射、
// 无 handler 失败关闭、流式响应快速失败与缺失身份不可达。
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tencentcloud/aigate/internal/auth"
	"github.com/tencentcloud/aigate/internal/model"
)

// builtinProbeServerID 是内置夹具服务器的固定 ID。
const builtinProbeServerID uint = 21

// builtinProbeFixture 提供隔离的临时库、内置服务器与带 scope 的直接调用入口。
type builtinProbeFixture struct {
	store       *model.Store
	gw          *Gateway
	srv         *Server
	adminUser   *model.User
	adminKey    *model.APIKey
	regularUser *model.User
	regularKey  *model.APIKey
}

// builtinProbeSpec 是 tag probe 下的两个最小操作：管理面路径与用户面路径各一。
func builtinProbeSpec() *OpenAPISpec {
	return &OpenAPISpec{
		Hash: "builtin-probe-spec-hash",
		Operations: []OpenAPIOperation{
			{ID: "get_admin_probe", Method: "get", Path: "/admin/probe", Tags: []string{"probe"}},
			{ID: "get_public_probe", Method: "get", Path: "/v1/probe", Tags: []string{"probe"}},
		},
	}
}

// builtinProbeServer 是内置服务器的源与传输配置；URL/BaseURL 留空以证明不走真实出站。
func builtinProbeServer() *Server {
	return &Server{
		ID:             builtinProbeServerID,
		Name:           "aigate",
		Prefix:         "aigate",
		Source:         model.MCPSourceBuiltin,
		Transport:      "openapi",
		SpecPath:       model.BuiltinOpenAPISpecPath,
		AuthMode:       "none",
		TimeoutSeconds: 60,
	}
}

// newBuiltinProbeFixture 建库、建 admin 与非 admin 用户及各自密钥，并注入 spec 快照。
func newBuiltinProbeFixture(t *testing.T) *builtinProbeFixture {
	t.Helper()
	store := newUpstreamTestStore(t)
	adminUser := mustCreateBuiltinProbeUser(t, store, "builtin-probe-admin", model.RoleAdmin)
	regularUser := mustCreateBuiltinProbeUser(t, store, "builtin-probe-user", model.RoleUser)
	adminKey := mustCreateBuiltinProbeKey(t, store, adminUser.ID, "builtin-probe-admin-key")
	regularKey := mustCreateBuiltinProbeKey(t, store, regularUser.ID, "builtin-probe-regular-key")
	gw := NewGateway(store)
	srv := builtinProbeServer()
	gw.SetSpecSnapshot(srv.ID, builtinProbeSpec())
	return &builtinProbeFixture{
		store: store, gw: gw, srv: srv,
		adminUser: adminUser, adminKey: adminKey,
		regularUser: regularUser, regularKey: regularKey,
	}
}

// mustCreateBuiltinProbeUser 入库一个启用用户并回读确认落库状态。
func mustCreateBuiltinProbeUser(t *testing.T, store *model.Store, username, role string) *model.User {
	t.Helper()
	u := &model.User{Username: username, Role: role, Enabled: true}
	if err := store.CreateUser(context.Background(), u); err != nil {
		t.Fatalf("CreateUser(%q): %v", username, err)
	}
	got, err := store.GetUserByID(context.Background(), u.ID)
	if err != nil {
		t.Fatalf("GetUserByID(%d): %v", u.ID, err)
	}
	if !got.Enabled || got.Role != role {
		t.Fatalf("用户 %q 落库状态 = enabled:%v role:%q", username, got.Enabled, got.Role)
	}
	return got
}

// mustCreateBuiltinProbeKey 入库一把启用密钥并回读确认落库状态。
func mustCreateBuiltinProbeKey(t *testing.T, store *model.Store, userID uint, name string) *model.APIKey {
	t.Helper()
	token := "sk-builtin-probe-" + name
	key := &model.APIKey{
		Name: name, UserID: userID, GroupID: 0,
		ProxyTokenHash: model.HashToken(token), ProxyTokenPrefix: token[:min(6, len(token))],
		Enabled: true,
	}
	if err := store.CreateAPIKeyWithServiceModels(context.Background(), key, nil); err != nil {
		t.Fatalf("CreateAPIKey(%q): %v", name, err)
	}
	got, err := store.GetAPIKeyByID(context.Background(), key.ID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID(%d): %v", key.ID, err)
	}
	if !got.Enabled || got.UserID != userID {
		t.Fatalf("密钥 %q 落库状态 = enabled:%v user:%d", name, got.Enabled, got.UserID)
	}
	return got
}

// builtinProbeScopeCtx 构造带调用方 scope 的 context，模拟 handleCallTool 的运行入口。
func builtinProbeScopeCtx(userID, keyID uint) context.Context {
	return context.WithValue(context.Background(), scopeContextKey{}, &Scope{
		KeyID: keyID, UserID: userID, RequestID: "rid-builtin-probe",
	})
}

// builtinProbeCall 走 localCall 直接入口并取当前 spec 快照。
func builtinProbeCall(t *testing.T, f *builtinProbeFixture, ctx context.Context,
	rawOperation string, audit *model.MCPToolCall) (*mcp.CallToolResult, error) {
	t.Helper()
	return f.gw.localCall(ctx, f.srv, f.gw.SpecSnapshot(f.srv.ID), "probe",
		json.RawMessage(rawOperation), map[uint][]string{f.srv.ID: {"probe"}}, audit)
}

// TestBuiltinLocalCallInProcHandlerIdentity：handler 经 auth.RequireAdmin 鉴权，
// admin 所有者成功且身份来自调用方 scope；普通用户所有者返回 HTTP 403 工具错误且内层 handler 不执行。
func TestBuiltinLocalCallInProcHandlerIdentity(t *testing.T) {
	f := newBuiltinProbeFixture(t)

	var mu sync.Mutex
	var got struct {
		calls         int
		userID        uint
		authorization string
		apiKey        string
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, hasUser := auth.UserFromContext(r.Context())
		if !hasUser || u == nil {
			http.Error(w, "missing user", http.StatusInternalServerError)
			return
		}
		mu.Lock()
		got.calls++
		got.userID = u.ID
		got.authorization = r.Header.Get("Authorization")
		got.apiKey = r.Header.Get("X-Api-Key")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"owner_id":%d,"admin":true}`, u.ID)
	})
	f.gw.SetInProcHandler(auth.RequireAdmin(f.store, ok))

	audit := &model.MCPToolCall{RequestID: "rid-builtin-admin"}
	res, err := builtinProbeCall(t, f, builtinProbeScopeCtx(f.adminUser.ID, f.adminKey.ID),
		`{"operation":"get_admin_probe"}`, audit)
	if err != nil || res == nil {
		t.Fatalf("admin 所有者调用 = (%v, %v)", res, err)
	}
	if res.IsError {
		t.Fatalf("admin 所有者调用返回工具错误: %q", textResult(res))
	}
	wantJSON := fmt.Sprintf(`{"owner_id":%d,"admin":true}`, f.adminUser.ID)
	if gotText := textResult(res); !strings.Contains(gotText, wantJSON) {
		t.Fatalf("工具结果文本 = %q, want 含 %q", gotText, wantJSON)
	}
	if audit.ErrorKind != ErrorKindSuccess {
		t.Fatalf("admin 调用 audit.ErrorKind = %q, want 空串", audit.ErrorKind)
	}
	mu.Lock()
	snapshot := got
	mu.Unlock()
	if snapshot.calls != 1 || snapshot.userID != f.adminUser.ID {
		t.Fatalf("内层 handler 记录 = %+v, want calls=1 user=%d", snapshot, f.adminUser.ID)
	}
	if snapshot.authorization != "" || snapshot.apiKey != "" {
		t.Fatalf("raw request 携带凭据头 authorization=%q x-api-key=%q", snapshot.authorization, snapshot.apiKey)
	}

	// 反证：把所有者换成普通用户，同一管理面调用应得到 HTTP 403 工具错误。
	audit = &model.MCPToolCall{RequestID: "rid-builtin-regular"}
	res, err = builtinProbeCall(t, f, builtinProbeScopeCtx(f.regularUser.ID, f.regularKey.ID),
		`{"operation":"get_admin_probe"}`, audit)
	if err != nil {
		t.Fatalf("普通用户调用应返回工具错误而非 JSON-RPC 错误: %v", err)
	}
	if res == nil || !res.IsError {
		t.Fatalf("普通用户调用 = (%v), want IsError", res)
	}
	if gotText := textResult(res); !strings.Contains(gotText, "HTTP 403") {
		t.Fatalf("普通用户调用文本 = %q, want 含 HTTP 403", gotText)
	}
	if audit.ErrorKind != ErrorKindUpstreamError {
		t.Fatalf("普通用户调用 ErrorKind = %q, want %q", audit.ErrorKind, ErrorKindUpstreamError)
	}
	mu.Lock()
	defer mu.Unlock()
	if got.calls != 1 {
		t.Fatalf("普通用户调用执行了内层 handler: calls=%d, want 1", got.calls)
	}
}

// TestBuiltinLocalCallSkipsNetworkAndUsesCallerKey：不经鉴权中间件的 handler 直接读内部身份，
// 调用方 key 与属主用户经 context 传递；URL/BaseURL 为空仍成功，证明未走真实出站。
func TestBuiltinLocalCallSkipsNetworkAndUsesCallerKey(t *testing.T) {
	f := newBuiltinProbeFixture(t)
	if f.srv.URL != "" || f.srv.BaseURL != "" {
		t.Fatalf("夹具服务器不应带 URL/BaseURL: url=%q base=%q", f.srv.URL, f.srv.BaseURL)
	}
	f.gw.SetInProcHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, keyOK := auth.InternalAPIKeyFromContext(r.Context())
		user, userOK := auth.InternalUserFromContext(r.Context())
		if !keyOK || key == nil || !userOK || user == nil {
			http.Error(w, "missing internal identity", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"user_id":%d,"key_id":%d,"key_user_id":%d,"method":"%s","path":"%s"}`,
			user.ID, key.ID, key.UserID, r.Method, r.URL.Path)
	}))

	audit := &model.MCPToolCall{RequestID: "rid-builtin-identity"}
	res, err := builtinProbeCall(t, f, builtinProbeScopeCtx(f.regularUser.ID, f.regularKey.ID),
		`{"operation":"get_public_probe"}`, audit)
	if err != nil || res == nil {
		t.Fatalf("进程内身份调用 = (%v, %v)", res, err)
	}
	if res.IsError {
		t.Fatalf("进程内身份调用返回工具错误: %q", textResult(res))
	}
	gotText := textResult(res)
	for _, want := range []string{
		fmt.Sprintf(`"user_id":%d`, f.regularUser.ID),
		fmt.Sprintf(`"key_id":%d`, f.regularKey.ID),
		fmt.Sprintf(`"key_user_id":%d`, f.regularUser.ID),
		`"method":"GET"`,
		`"path":"/v1/probe"`,
	} {
		if !strings.Contains(gotText, want) {
			t.Errorf("handler 读到的调用方身份/请求 = %q, want 含 %q", gotText, want)
		}
	}
	if audit.ErrorKind != ErrorKindSuccess {
		t.Fatalf("audit.ErrorKind = %q, want 空串", audit.ErrorKind)
	}
}

// TestBuiltinLocalCallWithoutHandlerFails：未注入进程内 handler 时 fail-closed 为 unreachable，
// 不回退网络/凭据也不 panic。
func TestBuiltinLocalCallWithoutHandlerFails(t *testing.T) {
	f := newBuiltinProbeFixture(t)
	audit := &model.MCPToolCall{RequestID: "rid-builtin-nohandler"}
	res, err := builtinProbeCall(t, f, builtinProbeScopeCtx(f.adminUser.ID, f.adminKey.ID),
		`{"operation":"get_public_probe"}`, audit)
	if err == nil || res != nil {
		t.Fatalf("无 handler 调用 = (%v, %v), want error", res, err)
	}
	if audit.ErrorKind != ErrorKindUpstreamUnreachable {
		t.Fatalf("无 handler ErrorKind = %q, want %q", audit.ErrorKind, ErrorKindUpstreamUnreachable)
	}
	if got := rpcCode(err); got != -32603 {
		t.Fatalf("无 handler JSON-RPC code = %d, want -32603", got)
	}
}

// TestBuiltinLocalCallHandlerPanicFails：handler panic 转成错误而不崩溃，且不透传 panic 值。
func TestBuiltinLocalCallHandlerPanicFails(t *testing.T) {
	f := newBuiltinProbeFixture(t)
	var calls atomic.Int32
	f.gw.SetInProcHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
		panic("builtin-panic-value")
	}))
	audit := &model.MCPToolCall{RequestID: "rid-builtin-panic"}
	res, err := builtinProbeCall(t, f, builtinProbeScopeCtx(f.adminUser.ID, f.adminKey.ID),
		`{"operation":"get_public_probe"}`, audit)
	if err == nil || res != nil {
		t.Fatalf("handler panic 调用 = (%v, %v), want error", res, err)
	}
	if strings.Contains(err.Error(), "builtin-panic-value") {
		t.Fatalf("错误文案透传了 panic 值: %q", err.Error())
	}
	if calls.Load() != 1 {
		t.Fatalf("handler 调用次数 = %d, want 1", calls.Load())
	}
	if audit.ErrorKind != ErrorKindUpstreamUnreachable {
		t.Fatalf("handler panic ErrorKind = %q, want %q", audit.ErrorKind, ErrorKindUpstreamUnreachable)
	}
}

// TestBuiltinLocalCallStreamingFailsFast：SSE 响应必须在 1 秒内返回固定工具错误，
// 审计归 upstream_error，且内层 handler 的 context 被取消。
func TestBuiltinLocalCallStreamingFailsFast(t *testing.T) {
	f := newBuiltinProbeFixture(t)
	if f.srv.TimeoutSeconds != 60 {
		t.Fatalf("夹具超时 = %d, want 60", f.srv.TimeoutSeconds)
	}
	handlerCanceled := make(chan struct{})
	f.gw.SetInProcHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
		close(handlerCanceled)
	}))

	audit := &model.MCPToolCall{RequestID: "rid-builtin-stream"}
	start := time.Now()
	res, err := builtinProbeCall(t, f, builtinProbeScopeCtx(f.adminUser.ID, f.adminKey.ID),
		`{"operation":"get_public_probe"}`, audit)
	elapsed := time.Since(start)
	if err != nil || res == nil {
		t.Fatalf("流式调用 = (%v, %v)", res, err)
	}
	if elapsed > time.Second {
		t.Fatalf("流式调用耗时 %v, want < 1s", elapsed)
	}
	if !res.IsError {
		t.Fatalf("流式调用 IsError = false, text=%q", textResult(res))
	}
	if got := textResult(res); got != msgOpenAPIStreamingUnsupported {
		t.Fatalf("流式调用文本 = %q, want %q", got, msgOpenAPIStreamingUnsupported)
	}
	if audit.ErrorKind != ErrorKindUpstreamError {
		t.Fatalf("流式调用 ErrorKind = %q, want %q", audit.ErrorKind, ErrorKindUpstreamError)
	}
	select {
	case <-handlerCanceled:
	case <-time.After(time.Second):
		t.Fatal("流式 handler 的 context 未被取消")
	}
}

// TestBuiltinLocalCallMissingIdentityFails：scope 缺失、密钥/用户不存在、归属不匹配或已禁用时
// 一律 fail-closed 为 unreachable，handler 不执行。
func TestBuiltinLocalCallMissingIdentityFails(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f *builtinProbeFixture) context.Context
	}{
		{"scope 缺失", func(*testing.T, *builtinProbeFixture) context.Context {
			return context.Background()
		}},
		{"密钥不存在", func(_ *testing.T, f *builtinProbeFixture) context.Context {
			return builtinProbeScopeCtx(f.adminUser.ID, f.adminKey.ID+1000)
		}},
		{"用户不存在", func(_ *testing.T, f *builtinProbeFixture) context.Context {
			return builtinProbeScopeCtx(f.regularUser.ID+1000, f.adminKey.ID)
		}},
		{"密钥与用户不匹配", func(_ *testing.T, f *builtinProbeFixture) context.Context {
			return builtinProbeScopeCtx(f.regularUser.ID, f.adminKey.ID)
		}},
		{"密钥已禁用", func(t *testing.T, f *builtinProbeFixture) context.Context {
			t.Helper()
			if _, err := f.store.UpdateAPIKey(context.Background(), f.adminKey.ID,
				map[string]any{"enabled": false}); err != nil {
				t.Fatalf("禁用密钥: %v", err)
			}
			return builtinProbeScopeCtx(f.adminUser.ID, f.adminKey.ID)
		}},
		{"用户已禁用", func(t *testing.T, f *builtinProbeFixture) context.Context {
			t.Helper()
			if _, err := f.store.UpdateUser(context.Background(), f.regularUser.ID,
				map[string]any{"enabled": false}); err != nil {
				t.Fatalf("禁用用户: %v", err)
			}
			return builtinProbeScopeCtx(f.regularUser.ID, f.regularKey.ID)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuiltinProbeFixture(t)
			var executed atomic.Int32
			f.gw.SetInProcHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				executed.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			audit := &model.MCPToolCall{RequestID: "rid-builtin-missing-identity"}
			res, err := builtinProbeCall(t, f, tc.setup(t, f),
				`{"operation":"get_public_probe"}`, audit)
			if err == nil || res != nil {
				t.Fatalf("无效身份调用 = (%v, %v), want error", res, err)
			}
			if audit.ErrorKind != ErrorKindUpstreamUnreachable {
				t.Fatalf("无效身份 ErrorKind = %q, want %q", audit.ErrorKind, ErrorKindUpstreamUnreachable)
			}
			if got := rpcCode(err); got != -32603 {
				t.Fatalf("无效身份 JSON-RPC code = %d, want -32603", got)
			}
			if executed.Load() != 0 {
				t.Fatalf("身份无效时 handler 被执行 %d 次", executed.Load())
			}
		})
	}
}
