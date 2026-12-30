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
	"testing"
)

// builtinMCPServer 构造一台形状合法的内置 MCP 服务器（未入库）。
func builtinMCPServer() *MCPServer {
	return &MCPServer{
		Name:           BuiltinMCPServerName,
		Transport:      mcpTransportOpenAPI,
		SpecPath:       BuiltinOpenAPISpecPath,
		Source:         MCPSourceBuiltin,
		AuthMode:       mcpAuthModeNone,
		CustomHeaders:  "{}",
		ToolAllowlist:  "[]",
		ToolDenylist:   "[]",
		TimeoutSeconds: 60,
		Enabled:        true,
	}
}

// TestIsBuiltinMCPSpecPath 断言内置 spec 只认 builtin: 前缀。
func TestIsBuiltinMCPSpecPath(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		specPath string
		want     bool
	}{
		{specPath: BuiltinOpenAPISpecPath, want: true},
		{specPath: "builtin:", want: true},
		{specPath: "/code/spec.yaml", want: false},
		{specPath: "https://api.example.test/openapi.json", want: false},
		{specPath: "", want: false},
	} {
		if got := IsBuiltinMCPSpecPath(tc.specPath); got != tc.want {
			t.Errorf("IsBuiltinMCPSpecPath(%q) = %v, want %v", tc.specPath, got, tc.want)
		}
	}
}

// TestValidateMCPServerBuiltinShape 白盒断言内置来源的固定形状：
// 只接受 openapi + 内置 spec + 空 base_url + auth_mode=none + credential_id=0；
// 非内置来源不得占用 builtin: 前缀；普通 manual openapi 行仍要求 base_url。
func TestValidateMCPServerBuiltinShape(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		mutate  func(*MCPServer)
		wantErr bool
	}{
		{"builtin valid", func(*MCPServer) {}, false},
		{"builtin auth mode empty defaults to none", func(s *MCPServer) { s.AuthMode = "" }, false},
		{"builtin transport http", func(s *MCPServer) { s.Transport = mcpTransportHTTP }, true},
		{"builtin spec path empty", func(s *MCPServer) { s.SpecPath = "" }, true},
		{"builtin spec path other builtin", func(s *MCPServer) { s.SpecPath = "builtin:other-openapi" }, true},
		{"builtin spec path plain file", func(s *MCPServer) { s.SpecPath = "/code/spec.yaml" }, true},
		{"builtin base url set", func(s *MCPServer) { s.BaseURL = "https://x.test" }, true},
		{
			"builtin auth mode credential",
			func(s *MCPServer) {
				s.AuthMode = mcpAuthModeCredential
				s.CredentialID = 5
			},
			true,
		},
		{
			"builtin credential id non-zero",
			func(s *MCPServer) { s.CredentialID = 5 },
			true,
		},
		{
			"manual source with builtin spec path",
			func(s *MCPServer) {
				s.Source = mcpSourceManual
				s.BaseURL = "https://x.test"
			},
			true,
		},
		{
			"manifest source with builtin spec path",
			func(s *MCPServer) {
				s.Source = mcpSourceManifest
				s.BaseURL = "https://x.test"
			},
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := builtinMCPServer()
			tc.mutate(srv)
			err := validateMCPServer(srv)
			if (err != nil) != tc.wantErr {
				t.Errorf("validateMCPServer() = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && !IsValidationError(err) {
				t.Errorf("validateMCPServer() err = %v, want ValidationError", err)
			}
		})
	}

	// 普通 manual openapi 行仍要求 base_url 非空。
	manualOpenAPI := builtinMCPServer()
	manualOpenAPI.Source = mcpSourceManual
	manualOpenAPI.SpecPath = "/code/spec.yaml"
	if err := validateMCPServer(manualOpenAPI); !IsValidationError(err) {
		t.Fatalf("manual openapi without base url err = %v, want ValidationError", err)
	}
}

// TestDeleteMCPServerBuiltinRejected 断言内置服务器不可删除且行保留。
func TestDeleteMCPServerBuiltinRejected(t *testing.T) {
	t.Parallel()

	store := newInternalTestStore(t)
	ctx := context.Background()
	srv := builtinMCPServer()
	if err := store.CreateMCPServer(ctx, srv); err != nil {
		t.Fatalf("CreateMCPServer(builtin): %v", err)
	}
	err := store.DeleteMCPServer(ctx, srv.ID)
	if !IsValidationError(err) {
		t.Fatalf("DeleteMCPServer(builtin) err = %v, want ValidationError", err)
	}
	if err.Error() != "built-in MCP server cannot be deleted" {
		t.Fatalf("DeleteMCPServer(builtin) err = %q, want %q", err.Error(), "built-in MCP server cannot be deleted")
	}
	if _, err := store.GetMCPServer(ctx, srv.ID); err != nil {
		t.Fatalf("built-in MCP server should remain: %v", err)
	}
}

// TestUpdateMCPServerBuiltinFieldGuard 断言内置服务器只允许改工具白黑名单与启停字段。
func TestUpdateMCPServerBuiltinFieldGuard(t *testing.T) {
	t.Parallel()

	store := newInternalTestStore(t)
	ctx := context.Background()
	srv := builtinMCPServer()
	if err := store.CreateMCPServer(ctx, srv); err != nil {
		t.Fatalf("CreateMCPServer(builtin): %v", err)
	}

	for _, fields := range []map[string]any{
		{"name": "其他"},
		{"source": mcpSourceManual},
	} {
		_, err := store.UpdateMCPServer(ctx, srv.ID, fields)
		if !IsValidationError(err) {
			t.Fatalf("UpdateMCPServer(%v) err = %v, want ValidationError", fields, err)
		}
		if err.Error() != "built-in MCP server fields are read-only" {
			t.Fatalf("UpdateMCPServer(%v) err = %q, want %q", fields, err.Error(), "built-in MCP server fields are read-only")
		}
	}

	updated, err := store.UpdateMCPServer(ctx, srv.ID, map[string]any{
		"tool_allowlist": `["admin-settings:get_admin_settings"]`,
		"enabled":        false,
	})
	if err != nil {
		t.Fatalf("UpdateMCPServer(allowlist, enabled): %v", err)
	}
	if updated.ToolAllowlist != `["admin-settings:get_admin_settings"]` || updated.Enabled {
		t.Fatalf("updated = %+v", updated)
	}
	if updated.Name != BuiltinMCPServerName || updated.Prefix != BuiltinMCPServerName {
		t.Fatalf("updated identity = (name=%q, prefix=%q), want %q", updated.Name, updated.Prefix, BuiltinMCPServerName)
	}
}
