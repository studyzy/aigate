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

package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tencentcloud/aigate/internal/admin"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/mcp"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
)

// 响应结构（仅测试使用）：黑盒断言 JSON 契约，不依赖 dto 的 Go 类型。
type mcpServerResp struct {
	ID             uint              `json:"id"`
	Name           string            `json:"name"`
	Alias          string            `json:"alias"`
	Prefix         string            `json:"prefix"`
	Description    string            `json:"description"`
	Transport      string            `json:"transport"`
	SpecPath       string            `json:"spec_path"`
	BaseURL        string            `json:"base_url"`
	Source         string            `json:"source"`
	URL            string            `json:"url"`
	AuthMode       string            `json:"auth_mode"`
	CredentialID   uint              `json:"credential_id"`
	CustomHeaders  map[string]string `json:"custom_headers"`
	ToolAllowlist  []string          `json:"tool_allowlist"`
	ToolDenylist   []string          `json:"tool_denylist"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	Enabled        bool              `json:"enabled"`
	CreatedAt      string            `json:"created_at"`
	UpdatedAt      string            `json:"updated_at"`
}

type mcpToolPreviewResp struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type mcpConnectionTestResp struct {
	OK            bool                 `json:"ok"`
	LatencyMS     int64                `json:"latency_ms"`
	ServerName    string               `json:"server_name"`
	ServerVersion string               `json:"server_version"`
	ToolCount     int                  `json:"tool_count"`
	ToolsPreview  []mcpToolPreviewResp `json:"tools_preview"`
	ErrorKind     string               `json:"error_kind"`
	Message       string               `json:"message"`
}

type mcpToolResp struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Allowed     bool   `json:"allowed"`
}

type mcpProbeHealthResp struct {
	ProbedAt  string `json:"probed_at"`
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	ToolCount int    `json:"tool_count"`
	ErrorKind string `json:"error_kind"`
}

type mcpToolStatResp struct {
	ToolName     string `json:"tool_name"`
	Calls        int64  `json:"calls"`
	Errors       int64  `json:"errors"`
	AvgLatencyMS int64  `json:"avg_latency_ms"`
}

type mcpErrorKindStatResp struct {
	ErrorKind string `json:"error_kind"`
	Calls     int64  `json:"calls"`
}

type mcpRecentFailureResp struct {
	CreatedAt          string `json:"created_at"`
	ToolName           string `json:"tool_name"`
	NamespacedToolName string `json:"namespaced_tool_name"`
	ErrorKind          string `json:"error_kind"`
	APIKeyID           uint   `json:"api_key_id"`
	APIKeyName         string `json:"api_key_name"`
	UserID             uint   `json:"user_id"`
	UserName           string `json:"user_name"`
	UserType           string `json:"user_type"`
	LatencyMS          int    `json:"latency_ms"`
	RequestID          string `json:"request_id"`
}

type mcpCallSummaryResp struct {
	TotalCalls     int64                  `json:"total_calls"`
	ErrorCalls     int64                  `json:"error_calls"`
	AvgLatencyMS   int64                  `json:"avg_latency_ms"`
	ByTool         []mcpToolStatResp      `json:"by_tool"`
	ByErrorKind    []mcpErrorKindStatResp `json:"by_error_kind"`
	RecentFailures []mcpRecentFailureResp `json:"recent_failures"`
}

type mcpKeyAuthorizationResp struct {
	APIKeyID      uint     `json:"api_key_id"`
	APIKeyName    string   `json:"api_key_name"`
	APIKeyPrefix  string   `json:"api_key_prefix"`
	APIKeyEnabled bool     `json:"api_key_enabled"`
	UserID        uint     `json:"user_id"`
	UserName      string   `json:"user_name"`
	UserType      string   `json:"user_type"`
	AllowedTools  []string `json:"allowed_tools"`
}

type mcpServerSummaryResp struct {
	Health         *mcpProbeHealthResp       `json:"health"`
	Calls          mcpCallSummaryResp        `json:"calls"`
	Authorizations []mcpKeyAuthorizationResp `json:"authorizations"`
}

// mcpFixture 是装配了 MCP 网关的管理面夹具（未装配网关时 MCP 管理路由保持 404）。
type mcpFixture struct {
	srv   *httptest.Server
	store *model.Store
	token string
	gw    *mcp.Gateway
}

func newMCPFixture(t *testing.T) mcpFixture {
	t.Helper()
	store := newTestStore(t)
	src := billing.NewStoreSource(store)
	gw := mcp.NewGateway(store)
	mux := http.NewServeMux()
	admin.Register(mux, store, src, nil, gw, nil, nil, nil, nil, nil)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, token := seedAdmin(t, store)
	return mcpFixture{srv: srv, store: store, token: token, gw: gw}
}

// startMCPUpstream 用同一 SDK 起一台真实的 Streamable HTTP MCP 上游并注册工具。
// 回环 httptest 接收端需要放行私网上游（全局开关，不 t.Parallel）。
func startMCPUpstream(t *testing.T, names ...string) string {
	t.Helper()
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(false) })
	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "admin-mock-upstream", Version: "v1.2.3"}, nil)
	for _, name := range names {
		mcpsdk.AddTool(s, &mcpsdk.Tool{Name: name, Description: "desc-" + name},
			func(_ context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
				return &mcpsdk.CallToolResult{}, nil, nil
			})
	}
	handler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return s }, nil)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.URL
}

// startAuthorizedMCPUpstream 起一台要求固定 Authorization 头的真实 MCP 上游。
func startAuthorizedMCPUpstream(t *testing.T, wantAuthorization string) string {
	t.Helper()
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(false) })
	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "bearer-mock-upstream", Version: "v1.2.3"}, nil)
	mcpsdk.AddTool(s, &mcpsdk.Tool{Name: "echo", Description: "desc-echo"},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{}, nil, nil
		})
	handler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return s }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuthorization {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// createMCPServer 经管理面创建 MCP 服务器并断言 201。
func createMCPServer(t *testing.T, f mcpFixture, body map[string]any) mcpServerResp {
	t.Helper()
	status, raw := doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers", f.token, body)
	assertStatus(t, status, http.StatusCreated, raw)
	return mustDecode[mcpServerResp](t, raw)
}

// TestMCPServerCRUD 覆盖创建、列表、详情、局部更新与删除。
func TestMCPServerCRUD(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	created := createMCPServer(t, f, map[string]any{
		"name":            "git",
		"description":     "git tools",
		"url":             "http://127.0.0.1:1/mcp",
		"transport":       "http",
		"timeout_seconds": 30,
		"enabled":         false,
	})
	if created.ID == 0 || created.Name != "git" || created.Prefix != "git" {
		t.Fatalf("created = %+v, want id>0 name/prefix=git", created)
	}
	if created.Enabled {
		t.Errorf("enabled = true, want false (创建即停用须补一次定向更新)")
	}
	if created.TimeoutSeconds != 30 || created.Transport != "http" || created.AuthMode != "none" {
		t.Errorf("created defaults/fields = %+v", created)
	}
	if created.ToolAllowlist == nil || created.ToolDenylist == nil || created.CustomHeaders == nil {
		t.Errorf("list/header fields must be empty collections, not null: %+v", created)
	}

	status, raw := doRequest(t, f.srv, http.MethodGet, "/admin/mcp/servers", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	list := mustDecode[struct {
		MCPServers []mcpServerResp `json:"mcp_servers"`
	}](t, raw)
	if len(list.MCPServers) != 1 || list.MCPServers[0].ID != created.ID {
		t.Fatalf("list = %+v, want the created server only", list)
	}

	path := "/admin/mcp/servers/" + itoa(created.ID)
	status, raw = doRequest(t, f.srv, http.MethodGet, path, f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpServerResp](t, raw); got.ID != created.ID || got.Prefix != "git" {
		t.Fatalf("detail = %+v", got)
	}

	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{
		"alias": "gh", "description": "renamed", "enabled": true,
	})
	assertStatus(t, status, http.StatusOK, raw)
	updated := mustDecode[mcpServerResp](t, raw)
	if updated.Prefix != "gh" || updated.Alias != "gh" || updated.Description != "renamed" || !updated.Enabled {
		t.Fatalf("updated = %+v, want prefix=gh, enabled=true", updated)
	}

	status, raw = doRequest(t, f.srv, http.MethodDelete, path, f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if !mustDecode[okResp](t, raw).OK {
		t.Fatalf("delete body = %s, want ok=true", raw)
	}
	status, raw = doRequest(t, f.srv, http.MethodGet, path, f.token, nil)
	assertStatus(t, status, http.StatusNotFound, raw)
}

// TestMCPServerValidation 断言非法前缀/保留字/凭据缺 id 都得到 400 与英文错误文案。
func TestMCPServerValidation(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{
			name: "invalid name",
			body: map[string]any{"name": "git-hub", "url": "http://127.0.0.1:1/mcp"},
			want: "prefix must match ^[A-Za-z0-9][A-Za-z0-9_.]{0,63}$ (hyphen is the tool-name separator)",
		},
		{
			name: "reserved alias",
			body: map[string]any{"name": "git", "alias": "enabled", "url": "http://127.0.0.1:1/mcp"},
			want: `prefix "enabled" is a reserved route word`,
		},
		{
			name: "credential mode without id",
			body: map[string]any{"name": "git", "auth_mode": "credential", "url": "http://127.0.0.1:1/mcp"},
			want: "credential id is required when auth mode is credential",
		},
		{
			name: "bearer mode without id",
			body: map[string]any{"name": "git", "auth_mode": "bearer", "url": "http://127.0.0.1:1/mcp"},
			want: "credential id is required when auth mode is bearer",
		},
		{
			name: "empty name",
			body: map[string]any{"url": "http://127.0.0.1:1/mcp"},
			want: "mcp server name is required",
		},
		{
			name: "invalid auth mode",
			body: map[string]any{"name": "git", "auth_mode": "oauth2_user", "url": "http://127.0.0.1:1/mcp"},
			want: `auth mode must be "none", "credential" or "bearer"`,
		},
		{
			name: "invalid transport",
			body: map[string]any{"name": "git", "transport": "stdio", "url": "http://127.0.0.1:1/mcp"},
			want: `transport must be "http", "sse" or "openapi"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers", f.token, tc.body)
			assertStatus(t, status, http.StatusBadRequest, raw)
			if got := decodeError(t, raw).Error.Message; got != tc.want {
				t.Errorf("error message = %q, want %q", got, tc.want)
			}
		})
	}
	// 非法路径 id 也走统一 400 错误体。
	status, raw := doRequest(t, f.srv, http.MethodGet, "/admin/mcp/servers/nope", f.token, nil)
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != "invalid mcp server id" {
		t.Errorf("error message = %q", got)
	}
}

// TestMCPServerUpdateRejectsInvalidEnum 断言更新路径同样拒绝非法 auth_mode / transport，且不落库。
func TestMCPServerUpdateRejectsInvalidEnum(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	created := createMCPServer(t, f, map[string]any{
		"name": "git", "transport": "http", "auth_mode": "none", "url": "http://127.0.0.1:1/mcp",
	})
	path := "/admin/mcp/servers/" + itoa(created.ID)
	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{"invalid auth mode", map[string]any{"auth_mode": "oauth2_user"}, `auth mode must be "none", "credential" or "bearer"`},
		{"invalid transport", map[string]any{"transport": "stdio"}, `transport must be "http", "sse" or "openapi"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := doRequest(t, f.srv, http.MethodPut, path, f.token, tc.body)
			assertStatus(t, status, http.StatusBadRequest, raw)
			if got := decodeError(t, raw).Error.Message; got != tc.want {
				t.Errorf("error message = %q, want %q", got, tc.want)
			}
		})
	}
	got, err := f.store.GetMCPServer(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("GetMCPServer: %v", err)
	}
	if got.AuthMode != "none" || got.Transport != "http" {
		t.Fatalf("rejected updates changed stored row: auth_mode=%q transport=%q", got.AuthMode, got.Transport)
	}
}

// TestMCPServerTestConnection 断言未保存表单/已保存服务器的 initialize + tools/list 探测，
// 以及上游不可达时 200 + ok=false + error_kind。
func TestMCPServerTestConnection(t *testing.T) {
	f := newMCPFixture(t)
	url := startMCPUpstream(t, "echo", "slow")

	status, raw := doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers/test", f.token, map[string]any{
		"name": "probe", "transport": "http", "url": url,
	})
	assertStatus(t, status, http.StatusOK, raw)
	probe := mustDecode[mcpConnectionTestResp](t, raw)
	if !probe.OK || probe.ToolCount != 2 || len(probe.ToolsPreview) != 2 {
		t.Fatalf("unsaved form probe = %+v, want ok=true tool_count=2 preview=2", probe)
	}
	if probe.ServerName != "admin-mock-upstream" || probe.ServerVersion != "v1.2.3" {
		t.Errorf("server name/version = %q/%q", probe.ServerName, probe.ServerVersion)
	}
	if probe.ToolsPreview[0].Name != "echo" || probe.ToolsPreview[1].Name != "slow" {
		t.Errorf("tools_preview = %+v", probe.ToolsPreview)
	}

	created := createMCPServer(t, f, map[string]any{"name": "saved", "url": url})
	status, raw = doRequest(t, f.srv, http.MethodPost,
		"/admin/mcp/servers/"+itoa(created.ID)+"/test", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpConnectionTestResp](t, raw); !got.OK || got.ToolCount != 2 {
		t.Fatalf("saved server probe = %+v", got)
	}

	// 上游不可达：探测失败仍以 200 返回，失败信息在 ok / error_kind / message。
	status, raw = doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers/test", f.token, map[string]any{
		"name": "unreachable", "transport": "http", "url": "http://127.0.0.1:1/mcp",
	})
	assertStatus(t, status, http.StatusOK, raw)
	failure := mustDecode[mcpConnectionTestResp](t, raw)
	if failure.OK || failure.ErrorKind == "" || failure.Message == "" {
		t.Fatalf("unreachable probe = %+v, want ok=false with error_kind/message", failure)
	}

	// 只有 404（服务器不存在）/400（id 非法）走统一错误体。
	status, raw = doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers/9999/test", f.token, nil)
	assertStatus(t, status, http.StatusNotFound, raw)
	status, raw = doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers/nope/test", f.token, nil)
	assertStatus(t, status, http.StatusBadRequest, raw)
}

// TestMCPServerBearerModeProbe 断言 bearer 模式从现有凭据的普通 API Key 值补上 Bearer 前缀，
// 用凭据项的 key 名不参与请求头的规则完成探测。
func TestMCPServerBearerModeProbe(t *testing.T) {
	url := startAuthorizedMCPUpstream(t, "Bearer ghp_token")
	f := newMCPFixture(t)
	cred := createCredential(t, f.srv, f.token, "github-studyzy",
		[]map[string]any{headerSecret("api_key", "ghp_token")}, nil)
	created := createMCPServer(t, f, map[string]any{
		"name": "github", "url": url, "auth_mode": "bearer", "credential_id": cred.ID,
	})
	if created.AuthMode != "bearer" || created.CredentialID != cred.ID {
		t.Fatalf("created = %+v, want bearer with credential %d", created, cred.ID)
	}
	status, raw := doRequest(t, f.srv, http.MethodPost,
		"/admin/mcp/servers/"+itoa(created.ID)+"/test", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	probe := mustDecode[mcpConnectionTestResp](t, raw)
	if !probe.OK || probe.ToolCount != 1 {
		t.Fatalf("bearer probe = %+v, want ok=true tool_count=1", probe)
	}
}

// TestMCPServerProbeUnauthorizedClassification 断言上游 401 显示为明确鉴权失败，不显示 unreachable。
func TestMCPServerProbeUnauthorizedClassification(t *testing.T) {
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(false) })
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "missing required Authorization header", http.StatusUnauthorized)
	}))
	defer up.Close()
	f := newMCPFixture(t)
	status, raw := doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers/test", f.token, map[string]any{
		"name": "needs-auth", "transport": "http", "url": up.URL,
	})
	assertStatus(t, status, http.StatusOK, raw)
	probe := mustDecode[mcpConnectionTestResp](t, raw)
	if probe.OK || probe.ErrorKind != "unauthorized" || probe.Message != "upstream rejected credential" {
		t.Fatalf("unauthorized probe = %+v, want ok=false error_kind=unauthorized message=upstream rejected credential", probe)
	}
}

// TestMCPServerToolsCatalog 断言完整目录（含被过滤掉的）并标 allowed。
func TestMCPServerToolsCatalog(t *testing.T) {
	f := newMCPFixture(t)
	url := startMCPUpstream(t, "echo", "slow")
	created := createMCPServer(t, f, map[string]any{
		"name": "git", "url": url, "tool_denylist": []string{"slow"},
	})
	status, raw := doRequest(t, f.srv, http.MethodGet,
		"/admin/mcp/servers/"+itoa(created.ID)+"/tools", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	catalog := mustDecode[struct {
		Tools []mcpToolResp `json:"tools"`
	}](t, raw)
	if len(catalog.Tools) != 2 {
		t.Fatalf("tools = %+v, want the full 2-tool catalog", catalog.Tools)
	}
	if catalog.Tools[0].Name != "echo" || !catalog.Tools[0].Allowed ||
		catalog.Tools[0].Description != "desc-echo" {
		t.Errorf("echo tool = %+v, want allowed=true with description", catalog.Tools[0])
	}
	if catalog.Tools[1].Name != "slow" || catalog.Tools[1].Allowed {
		t.Errorf("slow tool = %+v, want allowed=false (denylist)", catalog.Tools[1])
	}
	// 非 openapi 的 /tools 形状不变：只有 tools 键，不混入 openapi 预览字段。
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(raw, &shape); err != nil {
		t.Fatalf("解析 /tools 响应失败: %v", err)
	}
	if len(shape) != 1 || shape["tools"] == nil {
		t.Fatalf("/tools 顶层键 = %+v, want 仅 tools", shape)
	}
	for _, key := range []string{"skipped_operations", "skipped_operation_summary", "derived_base_url", "example_url"} {
		if _, ok := shape[key]; ok {
			t.Errorf("非 openapi /tools 混入预览字段 %q", key)
		}
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(shape["tools"], &items); err != nil {
		t.Fatalf("解析 tools 数组失败: %v", err)
	}
	for _, item := range items {
		if len(item) != 3 {
			t.Errorf("工具项键 = %+v, want name/description/allowed", item)
		}
		for _, key := range []string{"name", "description", "allowed"} {
			if _, ok := item[key]; !ok {
				t.Errorf("工具项缺 %q: %+v", key, item)
			}
		}
	}
}

// TestDeleteReferencedCredential 断言被 MCP 服务器引用的凭据删除得 409 且文案逐字匹配，
// 并且 MCP 服务器响应不回显凭据明文。
func TestDeleteReferencedCredential(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	const secret = "sk-mcp-upstream-secret"
	cred := createCredential(t, f.srv, f.token, "mcp-cred",
		[]map[string]any{headerSecret("Authorization", "Bearer "+secret)}, nil)
	created := createMCPServer(t, f, map[string]any{
		"name": "git", "url": "http://127.0.0.1:1/mcp",
		"auth_mode": "credential", "credential_id": cred.ID,
	})
	if created.CredentialID != cred.ID {
		t.Fatalf("credential_id = %d, want %d", created.CredentialID, cred.ID)
	}
	status, raw := doRequest(t, f.srv, http.MethodGet, "/admin/mcp/servers/"+itoa(created.ID), f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("mcp server response leaked credential plaintext: %s", raw)
	}

	credPath := "/admin/credentials/" + itoa(cred.ID)
	status, raw = doRequest(t, f.srv, http.MethodDelete, credPath, f.token, nil)
	assertStatus(t, status, http.StatusConflict, raw)
	const want = "credential is referenced by 1 mcp server(s); detach them before deleting"
	if got := decodeError(t, raw).Error.Message; got != want {
		t.Fatalf("error message = %q, want %q", got, want)
	}

	status, raw = doRequest(t, f.srv, http.MethodDelete, "/admin/mcp/servers/"+itoa(created.ID), f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	status, raw = doRequest(t, f.srv, http.MethodDelete, credPath, f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
}

// TestAdminWriteReloadsRegistry 断言每个管理面写操作都同步重载注册表（Version 递增）。
func TestAdminWriteReloadsRegistry(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	before := f.gw.Registry().Version()
	created := createMCPServer(t, f, map[string]any{
		"name": "git", "url": "http://127.0.0.1:1/mcp", "enabled": false,
	})
	afterCreate := f.gw.Registry().Version()
	if afterCreate <= before {
		t.Fatalf("registry version after create = %d, want > %d", afterCreate, before)
	}
	path := "/admin/mcp/servers/" + itoa(created.ID)
	status, raw := doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{"enabled": true})
	assertStatus(t, status, http.StatusOK, raw)
	afterUpdate := f.gw.Registry().Version()
	if afterUpdate <= afterCreate {
		t.Fatalf("registry version after update = %d, want > %d", afterUpdate, afterCreate)
	}
	status, raw = doRequest(t, f.srv, http.MethodDelete, path, f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if after := f.gw.Registry().Version(); after <= afterUpdate {
		t.Errorf("registry version after delete = %d, want > %d", after, afterUpdate)
	}
}

// TestMCPServerListFilters 断言 enabled 过滤与关键字检索。
func TestMCPServerListFilters(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	createMCPServer(t, f, map[string]any{"name": "git", "description": "code search"})
	createMCPServer(t, f, map[string]any{"name": "docs", "enabled": false})

	cases := []struct {
		path string
		want int
	}{
		{path: "/admin/mcp/servers", want: 2},
		{path: "/admin/mcp/servers?enabled=true", want: 1},
		{path: "/admin/mcp/servers?enabled=false", want: 1},
		{path: "/admin/mcp/servers?keyword=code", want: 1},
		{path: "/admin/mcp/servers?keyword=DOCS", want: 1},
		{path: "/admin/mcp/servers?keyword=missing", want: 0},
	}
	for _, tc := range cases {
		status, raw := doRequest(t, f.srv, http.MethodGet, tc.path, f.token, nil)
		assertStatus(t, status, http.StatusOK, raw)
		got := mustDecode[struct {
			MCPServers []mcpServerResp `json:"mcp_servers"`
		}](t, raw)
		if len(got.MCPServers) != tc.want {
			t.Errorf("%s: servers = %d, want %d", tc.path, len(got.MCPServers), tc.want)
		}
	}
	status, raw := doRequest(t, f.srv, http.MethodGet, "/admin/mcp/servers?enabled=maybe", f.token, nil)
	assertStatus(t, status, http.StatusBadRequest, raw)
}

// TestMCPServerTestConnectionCredentialFailure 断言凭据解析失败走统一 500 错误体，
// 且日志只含归类后的结构化字段、绝不回显上游 URL / 凭据明文 / 响应体。
func TestMCPServerTestConnectionCredentialFailure(t *testing.T) {
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(false) })
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	f := newMCPFixture(t)
	cred := createCredential(t, f.srv, f.token, "disabled-cred",
		[]map[string]any{headerSecret("Authorization", "Bearer sk-disabled")},
		map[string]any{"enabled": false})
	created := createMCPServer(t, f, map[string]any{
		"name": "git", "url": "http://127.0.0.1:1/mcp",
		"auth_mode": "credential", "credential_id": cred.ID,
	})
	status, raw := doRequest(t, f.srv, http.MethodPost,
		"/admin/mcp/servers/"+itoa(created.ID)+"/test", f.token, nil)
	assertStatus(t, status, http.StatusInternalServerError, raw)
	if got := decodeError(t, raw).Error.Message; got != "internal server error" {
		t.Errorf("error message = %q, want generic internal server error", got)
	}
	assertMCPLogsRedacted(t, &logs)
	if !strings.Contains(logs.String(), "outcome=unauthorized") {
		t.Errorf("log missing classified outcome: %s", logs.String())
	}

	// /tools 上游失败同样不得把原始错误链交给 writeInternalError 的 slog。
	status, raw = doRequest(t, f.srv, http.MethodGet,
		"/admin/mcp/servers/"+itoa(created.ID)+"/tools", f.token, nil)
	assertStatus(t, status, http.StatusInternalServerError, raw)
	if got := decodeError(t, raw).Error.Message; got != "internal server error" {
		t.Errorf("tools error message = %q, want generic internal server error", got)
	}
	assertMCPLogsRedacted(t, &logs)
}

// assertMCPLogsRedacted 断言管理面日志没有上游 URL、凭据明文、SDK 传输链或响应体片段。
func assertMCPLogsRedacted(t *testing.T, logs *bytes.Buffer) {
	t.Helper()
	out := logs.String()
	for _, leak := range []string{
		"http://127.0.0.1:1/mcp", "sk-disabled", "Bearer", `Post "`, "initialize", "rejected by transport",
	} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaked %q: %s", leak, out)
		}
	}
}

// TestMCPServerSummary 覆盖 Summary 接口：health=null、调用汇总与失败口径、授权字段、
// 空结果数组非 null、校验顺序、日期参数校验与健康探针字段映射。
func TestMCPServerSummary(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	ctx := context.Background()
	github := createMCPServer(t, f, map[string]any{
		"name": "github", "url": "http://127.0.0.1:1/mcp",
	})
	owner := seedOwner(t, f.store)
	key := &model.APIKey{Name: "ci", UserID: owner, ProxyTokenHash: "hash-ci", ProxyTokenPrefix: "sk-ci"}
	if err := f.store.CreateAPIKeyWithServiceModels(ctx, key, nil); err != nil {
		t.Fatalf("CreateAPIKeyWithServiceModels: %v", err)
	}
	if err := f.store.ReplaceKeyMCPServers(ctx, key.ID, []model.APIKeyMCPServer{
		{MCPServerID: github.ID},
	}); err != nil {
		t.Fatalf("ReplaceKeyMCPServers: %v", err)
	}

	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, call := range []*model.MCPToolCall{
		{MCPServerID: github.ID, APIKeyID: key.ID, UserID: owner, ToolName: "create_issue",
			NamespacedToolName: "github-create_issue", IsError: true, ErrorKind: "forbidden",
			LatencyMS: 300, RequestID: "req-gateway", CreatedAt: at.Add(3 * time.Hour)},
		{MCPServerID: github.ID, APIKeyID: key.ID, UserID: owner, ToolName: "create_issue",
			NamespacedToolName: "github-create_issue", IsError: true, ErrorKind: "",
			LatencyMS: 100, RequestID: "req-tool", CreatedAt: at.Add(2 * time.Hour)},
		{MCPServerID: github.ID, APIKeyID: key.ID, UserID: owner, ToolName: "list_issues",
			LatencyMS: 200, RequestID: "req-ok", CreatedAt: at.Add(time.Hour)},
	} {
		if err := f.store.InsertMCPToolCall(ctx, call); err != nil {
			t.Fatalf("InsertMCPToolCall: %v", err)
		}
	}

	basePath := "/admin/mcp/servers/" + itoa(github.ID) + "/summary"
	status, raw := doRequest(t, f.srv, http.MethodGet, basePath+"?start=2026-12-01&end=2026-12-01", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	summary := mustDecode[mcpServerSummaryResp](t, raw)
	if summary.Health != nil {
		t.Errorf("health = %+v, want JSON null before any probe", summary.Health)
	}
	if summary.Calls.TotalCalls != 3 || summary.Calls.ErrorCalls != 2 || summary.Calls.AvgLatencyMS != 200 {
		t.Errorf("calls totals = %+v, want total=3 error=2 avg=200", summary.Calls)
	}
	wantByTool := []mcpToolStatResp{
		{ToolName: "create_issue", Calls: 2, Errors: 2, AvgLatencyMS: 200},
		{ToolName: "list_issues", Calls: 1, Errors: 0, AvgLatencyMS: 200},
	}
	if !reflect.DeepEqual(summary.Calls.ByTool, wantByTool) {
		t.Errorf("by_tool = %+v, want %+v", summary.Calls.ByTool, wantByTool)
	}
	wantByErrorKind := []mcpErrorKindStatResp{
		{ErrorKind: "", Calls: 1},
		{ErrorKind: "forbidden", Calls: 1},
	}
	if !reflect.DeepEqual(summary.Calls.ByErrorKind, wantByErrorKind) {
		t.Errorf("by_error_kind = %+v, want %+v", summary.Calls.ByErrorKind, wantByErrorKind)
	}
	if len(summary.Calls.RecentFailures) != 2 {
		t.Fatalf("recent_failures = %+v, want 2", summary.Calls.RecentFailures)
	}
	failure := summary.Calls.RecentFailures[0]
	if failure.CreatedAt == "" || failure.ToolName != "create_issue" ||
		failure.NamespacedToolName != "github-create_issue" || failure.ErrorKind != "forbidden" ||
		failure.APIKeyID != key.ID || failure.APIKeyName != "ci" ||
		failure.UserID != owner || failure.UserName != "owner" || failure.UserType != "user" ||
		failure.LatencyMS != 300 || failure.RequestID != "req-gateway" {
		t.Errorf("recent failure = %+v", failure)
	}
	if second := summary.Calls.RecentFailures[1]; second.RequestID != "req-tool" || second.ErrorKind != "" {
		t.Errorf("recent failure[1] = %+v, want tool error with empty error_kind", second)
	}
	if len(summary.Authorizations) != 1 {
		t.Fatalf("authorizations = %+v, want 1", summary.Authorizations)
	}
	auth := summary.Authorizations[0]
	if auth.APIKeyID != key.ID || auth.APIKeyName != "ci" || auth.APIKeyPrefix != "sk-ci" ||
		!auth.APIKeyEnabled || auth.UserID != owner || auth.UserName != "owner" || auth.UserType != "user" {
		t.Errorf("authorization = %+v", auth)
	}
	if auth.AllowedTools == nil || len(auth.AllowedTools) != 0 {
		t.Errorf("allowed_tools = %#v, want non-nil empty array", auth.AllowedTools)
	}

	// 缺省日期不设时间边界：三条调用全部计入。
	status, raw = doRequest(t, f.srv, http.MethodGet, basePath, f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpServerSummaryResp](t, raw); got.Calls.TotalCalls != 3 {
		t.Errorf("unbounded total_calls = %d, want 3", got.Calls.TotalCalls)
	}
	// 区间外的日期过滤掉全部调用，空数组仍然不是 null。
	status, raw = doRequest(t, f.srv, http.MethodGet, basePath+"?start=2026-12-02&end=2026-12-02", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	filtered := mustDecode[mcpServerSummaryResp](t, raw)
	if filtered.Calls.TotalCalls != 0 || filtered.Calls.ByTool == nil || filtered.Calls.ByErrorKind == nil ||
		filtered.Calls.RecentFailures == nil || filtered.Authorizations == nil {
		t.Errorf("filtered summary = %+v, want zero totals and non-nil arrays", filtered)
	}

	// 无调用无授权的服务器：零值 + 全部数组为 []（非 null）。
	empty := createMCPServer(t, f, map[string]any{"name": "empty", "url": "http://127.0.0.1:1/mcp"})
	status, raw = doRequest(t, f.srv, http.MethodGet, "/admin/mcp/servers/"+itoa(empty.ID)+"/summary", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	emptySummary := mustDecode[mcpServerSummaryResp](t, raw)
	if emptySummary.Health != nil {
		t.Errorf("empty server health = %+v, want null", emptySummary.Health)
	}
	if emptySummary.Calls.TotalCalls != 0 || emptySummary.Calls.ErrorCalls != 0 || emptySummary.Calls.AvgLatencyMS != 0 {
		t.Errorf("empty calls totals = %+v, want zeros", emptySummary.Calls)
	}
	if emptySummary.Calls.ByTool == nil || emptySummary.Calls.ByErrorKind == nil || emptySummary.Calls.RecentFailures == nil {
		t.Errorf("empty calls arrays = %+v, want non-nil empty slices", emptySummary.Calls)
	} else if len(emptySummary.Calls.ByTool) != 0 || len(emptySummary.Calls.ByErrorKind) != 0 || len(emptySummary.Calls.RecentFailures) != 0 {
		t.Errorf("empty calls arrays = %+v, want empty", emptySummary.Calls)
	}
	if emptySummary.Authorizations == nil || len(emptySummary.Authorizations) != 0 {
		t.Errorf("empty authorizations = %#v, want non-nil empty slice", emptySummary.Authorizations)
	}

	// 校验顺序：非法 id 先于日期，日期先于服务器存在性。
	status, raw = doRequest(t, f.srv, http.MethodGet, "/admin/mcp/servers/nope/summary?start=bad", f.token, nil)
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != "invalid mcp server id" {
		t.Errorf("invalid id message = %q", got)
	}
	status, raw = doRequest(t, f.srv, http.MethodGet, "/admin/mcp/servers/9999/summary?start=bad", f.token, nil)
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != "invalid start" {
		t.Errorf("bad start message = %q", got)
	}
	status, raw = doRequest(t, f.srv, http.MethodGet, "/admin/mcp/servers/9999/summary", f.token, nil)
	assertStatus(t, status, http.StatusNotFound, raw)
	if got := decodeError(t, raw).Error.Message; got != "mcp server not found" {
		t.Errorf("not found message = %q", got)
	}

	// 日期参数错误文案原文透传。
	for _, tc := range []struct{ query, want string }{
		{"?start=bad", "invalid start"},
		{"?end=bad", "invalid end"},
		{"?start=2026-12-02&end=2026-12-01", "invalid time range"},
	} {
		status, raw = doRequest(t, f.srv, http.MethodGet, basePath+tc.query, f.token, nil)
		assertStatus(t, status, http.StatusBadRequest, raw)
		if got := decodeError(t, raw).Error.Message; got != tc.want {
			t.Errorf("%s message = %q, want %q", tc.query, got, tc.want)
		}
	}

	// 已探测的健康缓存映射到 health 五字段（成功与失败各一次）。
	row, err := f.store.GetMCPServer(ctx, github.ID)
	if err != nil {
		t.Fatalf("GetMCPServer: %v", err)
	}
	probedAt := time.Date(2026, 12, 26, 10, 20, 0, 0, time.UTC)
	updated, err := f.store.UpdateMCPServerProbe(ctx, github.ID, row, model.MCPProbeStatus{
		ProbedAt: probedAt, OK: true, LatencyMS: 120, ToolCount: 48,
	})
	if err != nil || !updated {
		t.Fatalf("UpdateMCPServerProbe(ok) = %v, %v", updated, err)
	}
	status, raw = doRequest(t, f.srv, http.MethodGet, basePath, f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	health := mustDecode[mcpServerSummaryResp](t, raw).Health
	if health == nil || health.ProbedAt != "2026-12-26T10:20:00Z" || !health.OK ||
		health.LatencyMS != 120 || health.ToolCount != 48 || health.ErrorKind != "" {
		t.Errorf("health = %+v, want probed ok with latency/tools", health)
	}
	updated, err = f.store.UpdateMCPServerProbe(ctx, github.ID, row, model.MCPProbeStatus{
		ProbedAt: probedAt.Add(time.Minute), OK: false, ErrorKind: "timeout",
	})
	if err != nil || !updated {
		t.Fatalf("UpdateMCPServerProbe(fail) = %v, %v", updated, err)
	}
	status, raw = doRequest(t, f.srv, http.MethodGet, basePath, f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	health = mustDecode[mcpServerSummaryResp](t, raw).Health
	if health == nil || health.ProbedAt != "2026-12-26T10:21:00Z" || health.OK ||
		health.LatencyMS != 0 || health.ToolCount != 0 || health.ErrorKind != "timeout" {
		t.Errorf("failed health = %+v, want ok=false error_kind=timeout", health)
	}
}

// TestMCPServerProbeHealthCache 断言已保存服务器探测写回健康缓存、未保存表单不写，
// 探测失败与凭据解析失败也如实落缓存，且只有连接字段变化才清空旧缓存。
func TestMCPServerProbeHealthCache(t *testing.T) {
	f := newMCPFixture(t)
	url := startMCPUpstream(t, "echo", "ping")

	// 成功：已保存服务器探测后 summary 的 health 五字段来自探测结果。
	created := createMCPServer(t, f, map[string]any{"name": "saved", "url": url})
	basePath := "/admin/mcp/servers/" + itoa(created.ID)
	status, raw := doRequest(t, f.srv, http.MethodPost, basePath+"/test", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if probe := mustDecode[mcpConnectionTestResp](t, raw); !probe.OK || probe.ToolCount != 2 {
		t.Fatalf("saved probe = %+v, want ok=true tool_count=2", probe)
	}
	status, raw = doRequest(t, f.srv, http.MethodGet, basePath+"/summary", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	health := mustDecode[mcpServerSummaryResp](t, raw).Health
	if health == nil || !health.OK || health.LatencyMS <= 0 || health.ToolCount != 2 ||
		health.ErrorKind != "" || health.ProbedAt == "" {
		t.Fatalf("cached health = %+v, want ok=true latency>0 tool_count=2 probed_at set", health)
	}

	// 未保存表单探测不写任何缓存：新服务器仍无 health。
	unsaved := createMCPServer(t, f, map[string]any{"name": "unsaved", "url": url})
	status, raw = doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers/test", f.token, map[string]any{
		"name": "unsaved", "url": url,
	})
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpConnectionTestResp](t, raw); !got.OK {
		t.Fatalf("unsaved form probe = %+v, want ok=true", got)
	}
	status, raw = doRequest(t, f.srv, http.MethodGet, "/admin/mcp/servers/"+itoa(unsaved.ID)+"/summary", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpServerSummaryResp](t, raw).Health; got != nil {
		t.Fatalf("unsaved form wrote health cache: %+v", got)
	}

	// 上游 401：响应仍是 200 + 原探测结构，缓存记 ok=false + unauthorized。
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(false) })
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "missing required Authorization header", http.StatusUnauthorized)
	}))
	t.Cleanup(up.Close)
	unauthorized := createMCPServer(t, f, map[string]any{"name": "needsauth", "url": up.URL})
	unauthPath := "/admin/mcp/servers/" + itoa(unauthorized.ID)
	status, raw = doRequest(t, f.srv, http.MethodPost, unauthPath+"/test", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	failure := mustDecode[mcpConnectionTestResp](t, raw)
	if failure.OK || failure.ErrorKind != "unauthorized" || failure.Message != "upstream rejected credential" ||
		failure.ToolsPreview == nil {
		t.Fatalf("unauthorized probe = %+v, want ok=false error_kind=unauthorized message=upstream rejected credential tools_preview=[]", failure)
	}
	status, raw = doRequest(t, f.srv, http.MethodGet, unauthPath+"/summary", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	health = mustDecode[mcpServerSummaryResp](t, raw).Health
	if health == nil || health.OK || health.ErrorKind != "unauthorized" || health.ProbedAt == "" {
		t.Fatalf("unauthorized cached health = %+v, want ok=false error_kind=unauthorized probed_at set", health)
	}

	// 凭据解析失败：响应仍是统一 500 错误体，缓存按归类结果记 ok=false + unauthorized。
	cred := createCredential(t, f.srv, f.token, "disabled-cred",
		[]map[string]any{headerSecret("Authorization", "Bearer sk-disabled")},
		map[string]any{"enabled": false})
	broken := createMCPServer(t, f, map[string]any{
		"name": "broken", "url": "http://127.0.0.1:1/mcp",
		"auth_mode": "credential", "credential_id": cred.ID,
	})
	brokenPath := "/admin/mcp/servers/" + itoa(broken.ID)
	status, raw = doRequest(t, f.srv, http.MethodPost, brokenPath+"/test", f.token, nil)
	assertStatus(t, status, http.StatusInternalServerError, raw)
	if got := decodeError(t, raw).Error.Message; got != "internal server error" {
		t.Fatalf("credential failure message = %q, want unified 500 body", got)
	}
	status, raw = doRequest(t, f.srv, http.MethodGet, brokenPath+"/summary", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	health = mustDecode[mcpServerSummaryResp](t, raw).Health
	if health == nil || health.OK || health.ErrorKind != "unauthorized" || health.ProbedAt == "" {
		t.Fatalf("credential failure cached health = %+v, want ok=false error_kind=unauthorized probed_at set", health)
	}

	// 连接字段以外的更新（如启停）保留缓存；连接字段变化清回未探测。
	status, raw = doRequest(t, f.srv, http.MethodPut, basePath, f.token, map[string]any{"enabled": false})
	assertStatus(t, status, http.StatusOK, raw)
	status, raw = doRequest(t, f.srv, http.MethodGet, basePath+"/summary", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpServerSummaryResp](t, raw).Health; got == nil || !got.OK || got.ToolCount != 2 {
		t.Fatalf("health after enabled-only update = %+v, want cached probe retained", got)
	}
	status, raw = doRequest(t, f.srv, http.MethodPut, basePath, f.token, map[string]any{"timeout_seconds": 30})
	assertStatus(t, status, http.StatusOK, raw)
	status, raw = doRequest(t, f.srv, http.MethodGet, basePath+"/summary", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpServerSummaryResp](t, raw).Health; got != nil {
		t.Fatalf("health after connection field update = %+v, want null", got)
	}
}

// ---------------------------------------------------------------------------
// OpenAPI 清单导入端点、CRUD 新字段与组工具预览
// ---------------------------------------------------------------------------

// openAPIPreviewSpecDoc 是一份最小 OpenAPI 3.0 规格：things 组两条操作，外加一条
// 外部 $ref 造成的结构化跳过项，用来断言 skipped_operations 由 spec.Skipped 派生。
const openAPIPreviewSpecDoc = `openapi: 3.0.3
info:
  title: admin preview
  version: "1"
paths:
  /things:
    get:
      tags: [things]
      operationId: list_things
      summary: list things
    post:
      tags: [things]
      operationId: create_thing
      summary: create thing
  /legacy:
    $ref: external.yaml#/paths/~1legacy
`

// writeOpenAPISpec 在 spec root 下写一份可经统一来源校验器读取的规格，返回绝对路径。
func writeOpenAPISpec(t *testing.T, root, name string) string {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.WriteFile(p, []byte(openAPIPreviewSpecDoc), 0o600); err != nil {
		t.Fatalf("写入 OpenAPI 规格失败: %v", err)
	}
	return p
}

// auditRows 读取全部配置审计行；审计写库与响应解耦但同库同连接，此处可直接断言。
func auditRows(t *testing.T, store *model.Store) []model.AdminAuditLog {
	t.Helper()
	rows, _, err := store.ListAdminAuditLogs(context.Background(), model.AdminAuditLogFilter{Page: 1, PageSize: 100})
	if err != nil {
		t.Fatalf("ListAdminAuditLogs: %v", err)
	}
	return rows
}

type mcpImportResp struct {
	Created                 int                           `json:"created"`
	Updated                 int                           `json:"updated"`
	Disabled                int                           `json:"disabled"`
	Skipped                 int                           `json:"skipped"`
	Errors                  []string                      `json:"errors"`
	SkippedOperationSummary []mcp.SkippedOperationSummary `json:"skipped_operation_summary"`
}

// TestImportOpenAPIEndpoint 断言合法 sources 建行、注册表重载、spec 快照与字段级配置审计。
func TestImportOpenAPIEndpoint(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	root := t.TempDir()
	specPath := writeOpenAPISpec(t, root, "svc.yaml")
	f.gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	before := f.gw.Registry().Version()

	status, raw := doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers/import-openapi", f.token,
		map[string]any{"sources": []map[string]any{{
			"name": "svc_import", "spec_path": specPath, "base_url": "https://api.example.test",
			"auth_mode": "none", "enabled": true,
		}}})
	assertStatus(t, status, http.StatusOK, raw)
	res := mustDecode[mcpImportResp](t, raw)
	if res.Created != 1 || res.Updated != 0 || res.Skipped != 0 || len(res.Errors) != 0 {
		t.Fatalf("导入结果 = %+v, want created=1 且无跳过/错误", res)
	}
	if len(res.SkippedOperationSummary) != 1 || res.SkippedOperationSummary[0].Reason != "external ref" ||
		res.SkippedOperationSummary[0].Count != 1 || len(res.SkippedOperationSummary[0].Operations) != 1 {
		t.Errorf("导入结果缺结构化跳过摘要: %+v", res.SkippedOperationSummary)
	}

	rows, err := f.store.ListMCPServers(context.Background(), false)
	if err != nil {
		t.Fatalf("ListMCPServers: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("建行数 = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Name != "svc_import" || row.Source != "manifest" || row.Transport != "openapi" ||
		!row.Enabled || row.SpecPath != specPath || row.BaseURL != "https://api.example.test" {
		t.Fatalf("导入建行 = %+v", row)
	}
	if got := f.gw.Registry().Version(); got <= before {
		t.Errorf("导入后注册表版本 = %d, want > %d", got, before)
	}
	if f.gw.Registry().ByName("svc_import") == nil {
		t.Error("导入后注册表未含新服务器")
	}
	if f.gw.SpecSnapshot(row.ID) == nil {
		t.Error("导入后未装入 spec 快照")
	}

	var endpoint *model.AdminAuditLog
	syncActorOK := false
	logs := auditRows(t, f.store)
	for i := range logs {
		if logs[i].Path == "/admin/mcp/servers/import-openapi" {
			endpoint = &logs[i]
		}
		if logs[i].ActorUsername == "system/startup" {
			t.Errorf("管理面导入误用启动同步 actor: %+v", logs[i])
		}
		if logs[i].ActorUsername == "admin" && logs[i].Path == "/mcp/manifest-sync" {
			syncActorOK = true
		}
	}
	if endpoint == nil {
		t.Fatalf("缺少导入端点配置审计: %+v", logs)
	}
	if endpoint.Action != "import" || endpoint.ResourceType != "import" || endpoint.ActorUsername != "root" {
		t.Errorf("导入端点审计 = %+v, want action=import resource_type=import actor=root", endpoint)
	}
	if !strings.Contains(endpoint.ChangesJSON, `"field":"created"`) ||
		!strings.Contains(endpoint.ChangesJSON, `"field":"spec_path"`) ||
		!strings.Contains(endpoint.ChangesJSON, `"***"`) {
		t.Errorf("导入端点审计缺少字段级变更或脱敏: %s", endpoint.ChangesJSON)
	}
	if !syncActorOK {
		t.Errorf("缺少 actor=admin 的同步侧配置审计: %+v", logs)
	}
}

// TestImportOpenAPIRejectsPathAndNonJSON 断言不接受 path、不收非 JSON 清单正文、1 MiB 上限。
func TestImportOpenAPIRejectsPathAndNonJSON(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	const path = "/admin/mcp/servers/import-openapi"
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"path only", map[string]any{"path": "/etc/passwd"}},
		{"path with sources", map[string]any{"sources": []any{}, "path": "/tmp/manifest.yaml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := doRequest(t, f.srv, http.MethodPost, path, f.token, tc.body)
			assertStatus(t, status, http.StatusBadRequest, raw)
			if got := decodeError(t, raw).Error.Message; got != "manifest path is not supported; provide inline sources" {
				t.Errorf("错误文案 = %q", got)
			}
		})
	}
	// 磁盘清单可以是 YAML，但 HTTP 请求体只收 JSON 条目数组。
	status, raw := doRawRequest(t, f.srv, http.MethodPost, path, f.token,
		"sources:\n  - name: svc_a\n    spec_path: /srv/spec.yaml\n")
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; !strings.Contains(got, "invalid json body") {
		t.Errorf("非 JSON 错误文案 = %q", got)
	}
	status, raw = doRawRequest(t, f.srv, http.MethodPost, path, f.token,
		`{"sources":[]}`+strings.Repeat(" ", 1<<20))
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != "request body too large" {
		t.Errorf("超限错误文案 = %q", got)
	}
	rows, err := f.store.ListMCPServers(context.Background(), false)
	if err != nil || len(rows) != 0 {
		t.Fatalf("被拒请求不应建行: rows=%d err=%v", len(rows), err)
	}
}

// TestImportOpenAPIRequiresSources 断言 sources 缺失/null 一律 400 且不触发停用，
// 显式 {"sources":[]} 才是有意识的「清空清单」收敛操作。
func TestImportOpenAPIRequiresSources(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	root := t.TempDir()
	specPath := writeOpenAPISpec(t, root, "svc.yaml")
	f.gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	const path = "/admin/mcp/servers/import-openapi"
	status, raw := doRequest(t, f.srv, http.MethodPost, path, f.token,
		map[string]any{"sources": []map[string]any{{
			"name": "svc_keep", "spec_path": specPath,
			"base_url": "https://api.example.test", "enabled": true,
		}}})
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpImportResp](t, raw); got.Created != 1 {
		t.Fatalf("预置 manifest 行失败: %+v", got)
	}

	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"missing sources", map[string]any{}},
		{"null sources", map[string]any{"sources": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := doRequest(t, f.srv, http.MethodPost, path, f.token, tc.body)
			assertStatus(t, status, http.StatusBadRequest, raw)
			if got := decodeError(t, raw).Error.Message; got != "sources is required" {
				t.Errorf("错误文案 = %q, want sources is required", got)
			}
			row, err := f.store.GetMCPServerByName(context.Background(), "svc_keep")
			if err != nil || !row.Enabled {
				t.Fatalf("被拒请求不应停用 manifest 行: row=%+v err=%v", row, err)
			}
			if f.gw.Registry().ByName("svc_keep") == nil {
				t.Error("被拒请求不应让注册表丢失 manifest 行")
			}
		})
	}

	// 显式空数组是管理员主动清空清单：停用消失条目，注册表同步移除。
	status, raw = doRequest(t, f.srv, http.MethodPost, path, f.token, map[string]any{"sources": []any{}})
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpImportResp](t, raw); got.Disabled != 1 {
		t.Fatalf("显式空数组应停用 1 行: %+v", got)
	}
	row, err := f.store.GetMCPServerByName(context.Background(), "svc_keep")
	if err != nil || row.Enabled {
		t.Fatalf("显式空数组后 manifest 行应停用: row=%+v err=%v", row, err)
	}
	if f.gw.Registry().ByName("svc_keep") != nil {
		t.Error("停用后注册表仍含 svc_keep")
	}
}

// TestImportOpenAPIAuditMasking 断言 spec_path / base_url 的 query 与 custom_headers 不进审计表。
func TestImportOpenAPIAuditMasking(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	root := t.TempDir()
	specPath := writeOpenAPISpec(t, root, "svc.yaml")
	f.gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	const query = "audit-secret-query"
	const headerSecret = "audit-header-secret"

	status, raw := doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers/import-openapi", f.token,
		map[string]any{"sources": []map[string]any{{
			"name": "svc_mask", "spec_path": specPath + "?" + query,
			"base_url": "https://api.example.test/v1?" + query, "enabled": true,
		}}})
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpImportResp](t, raw); got.Skipped != 1 {
		t.Fatalf("带 query 的来源应被跳过: %+v", got)
	}
	// CRUD 新建也带自定义头，验证 create 审计的掩码口径。
	created := createMCPServer(t, f, map[string]any{
		"name": "manual_mask", "transport": "openapi", "spec_path": specPath,
		"base_url": "https://api.example.test/v1", "custom_headers": map[string]string{"X-Token": headerSecret},
	})
	if created.CustomHeaders["X-Token"] != headerSecret {
		t.Fatalf("自定义头未落库: %+v", created.CustomHeaders)
	}

	var importAudit, createAudit *model.AdminAuditLog
	logs := auditRows(t, f.store)
	for i := range logs {
		if strings.Contains(logs[i].ChangesJSON, query) || strings.Contains(logs[i].ChangesJSON, headerSecret) {
			t.Errorf("审计泄露 query 或自定义头明文: %+v", logs[i])
		}
		if logs[i].Path == "/admin/mcp/servers/import-openapi" {
			importAudit = &logs[i]
		}
		if logs[i].Path == "/admin/mcp/servers" && logs[i].Action == "create" {
			createAudit = &logs[i]
		}
	}
	if importAudit == nil || !strings.Contains(importAudit.ChangesJSON, `"field":"spec_path"`) ||
		!strings.Contains(importAudit.ChangesJSON, `"field":"base_url"`) ||
		!strings.Contains(importAudit.ChangesJSON, `"https://api.example.test/v1"`) {
		t.Errorf("导入审计未按来源字段脱敏: %+v", importAudit)
	}
	if createAudit == nil || !strings.Contains(createAudit.ChangesJSON, `"field":"custom_headers"`) ||
		!strings.Contains(createAudit.ChangesJSON, `"***"`) {
		t.Errorf("create 审计未掩码 custom_headers: %+v", createAudit)
	}
}

// TestImportOpenAPIAuditCredentialID 断言导入配置审计的 credential_id 只记数值 ID，
// 不回显凭据名下的密钥值或 Authorization 头。
func TestImportOpenAPIAuditCredentialID(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	root := t.TempDir()
	specPath := writeOpenAPISpec(t, root, "svc.yaml")
	f.gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	const secret = "sk-import-audit-secret"
	cred := createCredential(t, f.srv, f.token, "import-cred",
		[]map[string]any{headerSecret("Authorization", "Bearer "+secret)}, nil)

	status, raw := doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers/import-openapi", f.token,
		map[string]any{"sources": []map[string]any{{
			"name": "svc_cred", "spec_path": specPath, "base_url": "https://api.example.test/v1",
			"auth_mode": "credential", "credential_id": cred.ID, "enabled": true,
		}}})
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpImportResp](t, raw); got.Created != 1 {
		t.Fatalf("带凭据的来源导入失败: %+v", got)
	}

	var importAudit *model.AdminAuditLog
	logs := auditRows(t, f.store)
	for i := range logs {
		if logs[i].Path == "/admin/mcp/servers/import-openapi" {
			importAudit = &logs[i]
		}
	}
	if importAudit == nil {
		t.Fatalf("缺少导入端点配置审计: %+v", logs)
	}
	if strings.Contains(importAudit.ChangesJSON, secret) || strings.Contains(importAudit.ChangesJSON, "Bearer") {
		t.Errorf("导入审计回显凭据值: %s", importAudit.ChangesJSON)
	}
	var changes []struct {
		Field string `json:"field"`
		After any    `json:"after"`
	}
	if err := json.Unmarshal([]byte(importAudit.ChangesJSON), &changes); err != nil {
		t.Fatalf("解析审计变更失败: %v", err)
	}
	found := false
	for _, change := range changes {
		if change.Field != "credential_id" {
			continue
		}
		found = true
		if got, ok := change.After.(float64); !ok || uint(got) != cred.ID {
			t.Errorf("credential_id 审计值 = %v, want 数值 ID %d", change.After, cred.ID)
		}
	}
	if !found {
		t.Errorf("导入审计缺 credential_id 字段: %s", importAudit.ChangesJSON)
	}
}

// TestMCPServerInputNewFields 断言 spec_path / base_url 进 POST、PUT 与审计，source 只读，非法枚举 400。
func TestMCPServerInputNewFields(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	root := t.TempDir()
	first := writeOpenAPISpec(t, root, "one.yaml")
	second := writeOpenAPISpec(t, root, "two.yaml")
	f.gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})

	created := createMCPServer(t, f, map[string]any{
		"name": "svc_openapi", "transport": "openapi", "spec_path": first,
		"base_url": "https://api.example.test/v1", "source": "manifest",
	})
	if created.Transport != "openapi" || created.SpecPath != first ||
		created.BaseURL != "https://api.example.test/v1" {
		t.Fatalf("create 响应缺新字段: %+v", created)
	}
	if created.Source != "manual" {
		t.Errorf("source 应只读且由服务端赋值, got %q", created.Source)
	}
	if f.gw.SpecSnapshot(created.ID) == nil {
		t.Error("openapi 型创建后应装入 spec 快照")
	}

	path := "/admin/mcp/servers/" + itoa(created.ID)
	status, raw := doRequest(t, f.srv, http.MethodGet, path, f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpServerResp](t, raw); got.SpecPath != first || got.BaseURL != "https://api.example.test/v1" {
		t.Errorf("详情响应缺新字段: %+v", got)
	}
	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{
		"spec_path": second, "base_url": "https://other.example.test/v2", "source": "manifest",
	})
	assertStatus(t, status, http.StatusOK, raw)
	updated := mustDecode[mcpServerResp](t, raw)
	if updated.SpecPath != second || updated.BaseURL != "https://other.example.test/v2" || updated.Source != "manual" {
		t.Fatalf("update 未落新字段或 source 被改写: %+v", updated)
	}
	row, err := f.store.GetMCPServer(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("GetMCPServer: %v", err)
	}
	if row.SpecPath != second || row.BaseURL != "https://other.example.test/v2" {
		t.Fatalf("落库行未更新: %+v", row)
	}

	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{"transport": "grpc"})
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != `transport must be "http", "sse" or "openapi"` {
		t.Errorf("非法 transport 文案 = %q", got)
	}
	status, raw = doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers", f.token,
		map[string]any{"name": "bad_openapi", "transport": "openapi", "base_url": "https://api.example.test"})
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != `spec path is required when transport is "openapi"` {
		t.Errorf("缺 spec_path 文案 = %q", got)
	}
	// 两个 test 端点语义不变：openapi 表单探测仍是 200 + ok=false，不连上游、不做端口扫描。
	status, raw = doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers/test", f.token, map[string]any{
		"name": "probe_openapi", "transport": "openapi", "spec_path": first,
		"base_url": "https://api.example.test/v1",
	})
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpConnectionTestResp](t, raw); got.OK || got.ErrorKind != "unreachable" {
		t.Errorf("openapi 表单探测 = %+v, want ok=false error_kind=unreachable", got)
	}
}

// TestMCPServerUpdateRebindsGrantsOnSpecChange：PUT 改 spec 内容/位置或进程内无快照时，
// 同一事务删除该行密钥级授权并写字段级配置审计；无关字段更新与 http|sse 行为不变。
func TestMCPServerUpdateRebindsGrantsOnSpecChange(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	root := t.TempDir()
	first := writeOpenAPISpec(t, root, "one.yaml")
	second := writeOpenAPISpec(t, root, "two.yaml")
	changed := strings.Replace(openAPIPreviewSpecDoc, "list things", "list things (changed)", 1)
	f.gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	created := createMCPServer(t, f, map[string]any{
		"name": "svc_rebind", "transport": "openapi", "spec_path": first,
		"base_url": "https://api.example.test/v1",
	})
	path := "/admin/mcp/servers/" + itoa(created.ID)
	ctx := context.Background()
	const keyID = 43
	grant := func() {
		t.Helper()
		if err := f.store.ReplaceKeyMCPServers(ctx, keyID,
			[]model.APIKeyMCPServer{{MCPServerID: created.ID, AllowedTools: "[]"}}); err != nil {
			t.Fatalf("建授权行失败: %v", err)
		}
	}
	grantCount := func() int {
		t.Helper()
		rows, err := f.store.ListKeyMCPServers(ctx, keyID)
		if err != nil {
			t.Fatalf("读授权行失败: %v", err)
		}
		return len(rows)
	}
	put := func(body map[string]any) {
		t.Helper()
		status, raw := doRequest(t, f.srv, http.MethodPut, path, f.token, body)
		assertStatus(t, status, http.StatusOK, raw)
	}

	// 无关字段更新、快照 hash 一致：授权保留。
	grant()
	put(map[string]any{"enabled": true})
	if got := grantCount(); got != 1 {
		t.Fatalf("无关字段更新误删授权: %d", got)
	}
	// spec_path 不变、内容变化：hash 判定生效。
	if err := os.WriteFile(first, []byte(changed), 0o600); err != nil {
		t.Fatalf("改写规格失败: %v", err)
	}
	put(map[string]any{"description": "changed spec"})
	if got := grantCount(); got != 0 {
		t.Fatalf("spec 内容变化后旧授权仍在: %d", got)
	}
	// 进程内无快照：内容不变也要删旧授权。
	grant()
	f.gw.SetSpecSnapshot(created.ID, nil)
	put(map[string]any{"description": "no snapshot"})
	if got := grantCount(); got != 0 {
		t.Fatalf("无快照 PUT 后旧授权仍在: %d", got)
	}
	// spec_path 变化：位置判定生效。
	grant()
	put(map[string]any{"spec_path": second})
	if got := grantCount(); got != 0 {
		t.Fatalf("spec_path 变化后旧授权仍在: %d", got)
	}
	// 配置审计记录了重新绑定，且既有 http|sse 更新不删授权。
	found := false
	for _, log := range auditRows(t, f.store) {
		if strings.Contains(log.ChangesJSON, `"field":"key_grants"`) {
			found = true
		}
	}
	if !found {
		t.Error("重新绑定未写字段级配置审计")
	}
	legacy := createMCPServer(t, f, map[string]any{
		"name": "legacy_http", "transport": "http", "url": "https://legacy.example.test/mcp",
	})
	if err := f.store.ReplaceKeyMCPServers(ctx, keyID,
		[]model.APIKeyMCPServer{{MCPServerID: legacy.ID, AllowedTools: "[]"}}); err != nil {
		t.Fatalf("建 http 授权行失败: %v", err)
	}
	status, raw := doRequest(t, f.srv, http.MethodPut, "/admin/mcp/servers/"+itoa(legacy.ID), f.token,
		map[string]any{"enabled": false})
	assertStatus(t, status, http.StatusOK, raw)
	if got := grantCount(); got != 1 {
		t.Errorf("http 上游 PUT 误删授权: %d", got)
	}
}

// TestUpdateMCPServerWithSpecOutage 断言来源临时不可用时无关字段更新仍成功且保留快照/授权，
// 只有 transport / spec_path 实际变化才把来源失败升级为 400；日志只记封闭分类。
func TestUpdateMCPServerWithSpecOutage(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	f := newMCPFixture(t)
	root := t.TempDir()
	specPath := writeOpenAPISpec(t, root, "svc.yaml")
	f.gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	created := createMCPServer(t, f, map[string]any{
		"name": "svc_outage", "transport": "openapi", "spec_path": specPath,
		"base_url": "https://api.example.test/v1",
	})
	snapshot := f.gw.SpecSnapshot(created.ID)
	if snapshot == nil {
		t.Fatal("创建后缺少 spec 快照")
	}
	path := "/admin/mcp/servers/" + itoa(created.ID)
	ctx := context.Background()
	const keyID = 91
	if err := f.store.ReplaceKeyMCPServers(ctx, keyID,
		[]model.APIKeyMCPServer{{MCPServerID: created.ID, AllowedTools: "[]"}}); err != nil {
		t.Fatalf("建授权行失败: %v", err)
	}
	// 来源临时不可用：本地规格消失，既有快照仍在。
	if err := os.Remove(specPath); err != nil {
		t.Fatalf("移除规格失败: %v", err)
	}
	status, raw := doRequest(t, f.srv, http.MethodPut, path, f.token,
		map[string]any{"tool_denylist": []string{"things"}})
	assertStatus(t, status, http.StatusOK, raw)
	updated := mustDecode[mcpServerResp](t, raw)
	if len(updated.ToolDenylist) != 1 || updated.ToolDenylist[0] != "things" {
		t.Fatalf("无关字段更新未生效: %+v", updated.ToolDenylist)
	}
	grants, err := f.store.ListKeyMCPServers(ctx, keyID)
	if err != nil || len(grants) != 1 {
		t.Fatalf("临时不可用误撤授权: rows=%d err=%v", len(grants), err)
	}
	if got := f.gw.SpecSnapshot(created.ID); got == nil || got.Hash != snapshot.Hash {
		t.Error("临时不可用误清既有 spec 快照")
	}
	// 结构化日志只有封闭 error_kind，绝不回显完整路径或错误链原文。
	if !strings.Contains(logs.String(), "error_kind=spec_unavailable_or_invalid") ||
		!strings.Contains(logs.String(), "source_changed=false") {
		t.Errorf("缺结构化来源失败日志: %s", logs.String())
	}
	for _, part := range strings.Split(logs.String(), "error_kind=")[1:] {
		if !strings.HasPrefix(part, "timeout") && !strings.HasPrefix(part, "spec_unavailable_or_invalid") {
			t.Errorf("error_kind 非封闭分类: %s", part)
		}
	}
	if strings.Contains(logs.String(), specPath) || strings.Contains(logs.String(), "openapi spec source is") {
		t.Errorf("日志回显来源路径或错误链: %s", logs.String())
	}

	// 来源字段实际变化仍需校验来源，失败回固定英文 400。
	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token,
		map[string]any{"spec_path": filepath.Join(root, "missing.yaml")})
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != "openapi spec is unavailable or invalid" {
		t.Errorf("错误文案 = %q", got)
	}
	if !strings.Contains(logs.String(), "source_changed=true") {
		t.Errorf("来源变化未记结构化日志: %s", logs.String())
	}
}

type mcpOperationPreviewResp struct {
	Name    string `json:"name"`
	Allowed bool   `json:"allowed"`
}

type mcpGroupToolPreviewResp struct {
	Name        string                    `json:"name"`
	Description string                    `json:"description"`
	Allowed     bool                      `json:"allowed"`
	Operations  []mcpOperationPreviewResp `json:"operations"`
}

type mcpToolsPreviewResp struct {
	Tools                   []mcpGroupToolPreviewResp     `json:"tools"`
	SkippedOperations       int                           `json:"skipped_operations"`
	SkippedOperationSummary []mcp.SkippedOperationSummary `json:"skipped_operation_summary"`
	DerivedBaseURL          string                        `json:"derived_base_url"`
	ExampleURL              string                        `json:"example_url"`
}

// TestToolsPreviewGrouped 断言 openapi 型列出全量组/operation，并用同一授权集合逐项标 allowed。
func TestToolsPreviewGrouped(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	root := t.TempDir()
	specPath := writeOpenAPISpec(t, root, "svc.yaml")
	f.gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	created := createMCPServer(t, f, map[string]any{
		"name": "svc_preview", "transport": "openapi", "spec_path": specPath,
		"base_url": "https://api.example.test/v1",
	})
	path := "/admin/mcp/servers/" + itoa(created.ID)
	status, raw := doRequest(t, f.srv, http.MethodPut, path, f.token,
		map[string]any{"tool_denylist": []string{"things:create_thing"}})
	assertStatus(t, status, http.StatusOK, raw)

	status, raw = doRequest(t, f.srv, http.MethodGet, path+"/tools", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	preview := mustDecode[mcpToolsPreviewResp](t, raw)
	if len(preview.Tools) != 1 {
		t.Fatalf("组工具 = %+v, want 1 组", preview.Tools)
	}
	group := preview.Tools[0]
	if group.Name != "things" || !group.Allowed || group.Description == "" {
		t.Fatalf("组工具 = %+v, want things 组 allowed=true 且带描述", group)
	}
	// 全量组计划：被拒 operation 仍在清单里，但 allowed=false；授权集合只有 list_things。
	if len(group.Operations) != 2 {
		t.Fatalf("operation 清单 = %+v, want 全量 2 条", group.Operations)
	}
	marks := make(map[string]bool, len(group.Operations))
	for _, op := range group.Operations {
		marks[op.Name] = op.Allowed
	}
	if !marks["list_things"] || marks["create_thing"] {
		t.Errorf("allowed 标记不承载授权信息: %+v, want list_things=true create_thing=false", group.Operations)
	}
	if preview.SkippedOperations != 1 {
		t.Errorf("skipped_operations = %d, want 1 (由 spec.Skipped 派生)", preview.SkippedOperations)
	}
	if preview.ExampleURL != "https://api.example.test/v1/things" || preview.DerivedBaseURL != "" {
		t.Errorf("预览参考 URL = derived=%q example=%q", preview.DerivedBaseURL, preview.ExampleURL)
	}
	if len(preview.SkippedOperationSummary) != 1 ||
		preview.SkippedOperationSummary[0].Reason != "external ref" ||
		preview.SkippedOperationSummary[0].Count != 1 {
		t.Errorf("预览跳过摘要 = %+v", preview.SkippedOperationSummary)
	}

	// 整组被拒：组仍出现在全量目录里且标 false，组内所有 operation 都标 false。
	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token,
		map[string]any{"tool_denylist": []string{"things"}})
	assertStatus(t, status, http.StatusOK, raw)
	status, raw = doRequest(t, f.srv, http.MethodGet, path+"/tools", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	denied := mustDecode[mcpToolsPreviewResp](t, raw)
	if len(denied.Tools) != 1 || denied.Tools[0].Name != "things" || denied.Tools[0].Allowed {
		t.Fatalf("整组拒绝后预览 = %+v, want things 组仍出现且 allowed=false", denied.Tools)
	}
	for _, op := range denied.Tools[0].Operations {
		if op.Allowed {
			t.Errorf("整组拒绝后 operation %q 仍标 allowed=true", op.Name)
		}
	}
	if denied.SkippedOperations != 1 {
		t.Errorf("整组拒绝后 skipped_operations = %d, want 1", denied.SkippedOperations)
	}
}

// TestToolsPreviewDerivedBaseAndSkipSummary 断言 spec 的 servers[0].url 只作脱敏参考、
// example_url 由 base_url + 首个 path 拼出，跳过摘要按 reason 聚合且不回显凭据。
func TestToolsPreviewDerivedBaseAndSkipSummary(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	root := t.TempDir()
	doc := strings.Replace(openAPIPreviewSpecDoc, "version: \"1\"",
		"version: \"1\"\nservers:\n  - url: https://user:secret@spec.example.test/api?token=supersecret", 1)
	specPath := filepath.Join(root, "svc.yaml")
	if err := os.WriteFile(specPath, []byte(doc), 0o600); err != nil {
		t.Fatalf("写规格失败: %v", err)
	}
	f.gw.SetSpecSource(&mcp.SpecSource{SpecRoot: root})
	created := createMCPServer(t, f, map[string]any{
		"name": "svc_derived", "transport": "openapi", "spec_path": specPath,
		"base_url": "https://api.example.test/v1",
	})
	status, raw := doRequest(t, f.srv, http.MethodGet,
		"/admin/mcp/servers/"+itoa(created.ID)+"/tools", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	preview := mustDecode[mcpToolsPreviewResp](t, raw)
	if preview.DerivedBaseURL != "https://spec.example.test/api" {
		t.Errorf("derived_base_url = %q", preview.DerivedBaseURL)
	}
	if preview.ExampleURL != "https://api.example.test/v1/legacy" &&
		preview.ExampleURL != "https://api.example.test/v1/things" {
		t.Errorf("example_url = %q, want base_url + spec 首个 path", preview.ExampleURL)
	}
	if strings.Contains(string(raw), "supersecret") || strings.Contains(string(raw), "secret@") || strings.Contains(string(raw), specPath) {
		t.Errorf("预览回显了凭据或完整 spec 路径: %s", raw)
	}
	if len(preview.SkippedOperationSummary) != 1 ||
		preview.SkippedOperationSummary[0].Reason != "external ref" ||
		preview.SkippedOperationSummary[0].Count != 1 {
		t.Errorf("跳过摘要 = %+v", preview.SkippedOperationSummary)
	}
}

// TestToolsPreviewWithoutSnapshot 断言没有解析快照时不伪造组工具或跳过数。
func TestToolsPreviewWithoutSnapshot(t *testing.T) {
	t.Parallel()

	f := newMCPFixture(t)
	row := &model.MCPServer{
		Name: "nosnap", Transport: "openapi", SpecPath: "/srv/spec.yaml",
		BaseURL: "https://api.example.test", CustomHeaders: "{}",
		ToolAllowlist: "[]", ToolDenylist: "[]", Enabled: true,
	}
	if err := f.store.CreateMCPServer(context.Background(), row); err != nil {
		t.Fatalf("CreateMCPServer: %v", err)
	}
	status, raw := doRequest(t, f.srv, http.MethodGet,
		"/admin/mcp/servers/"+itoa(row.ID)+"/tools", f.token, nil)
	assertStatus(t, status, http.StatusOK, raw)
	preview := mustDecode[mcpToolsPreviewResp](t, raw)
	if len(preview.Tools) != 0 || preview.SkippedOperations != 0 {
		t.Fatalf("无快照预览 = %+v, want tools=[] skipped_operations=0", preview)
	}
	if len(preview.SkippedOperationSummary) != 0 || preview.DerivedBaseURL != "" || preview.ExampleURL != "" {
		t.Errorf("无快照预览不得伪造跳过摘要或 derived/example: %+v", preview)
	}
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(raw, &shape); err != nil {
		t.Fatalf("解析预览响应失败: %v", err)
	}
	if len(shape) != 5 {
		t.Errorf("预览顶层键 = %+v, want 5 个固定字段", shape)
	}
	for _, key := range []string{"tools", "skipped_operation_summary"} {
		if string(shape[key]) != "[]" {
			t.Errorf("%s = %s, want [] 而非 null", key, shape[key])
		}
	}
	for key, want := range map[string]string{
		"skipped_operations": "0", "derived_base_url": `""`, "example_url": `""`,
	} {
		if string(shape[key]) != want {
			t.Errorf("%s = %s, want %s", key, shape[key], want)
		}
	}
}
