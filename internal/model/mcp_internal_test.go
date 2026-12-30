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

import "testing"

// TestEffectivePrefix 覆盖工具名前缀的分配口径：Alias 非空取 Alias，否则取 Name。
func TestEffectivePrefix(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		alias string
		name  string
		want  string
	}{
		{alias: "", name: "github", want: "github"},
		{alias: "hub", name: "github", want: "hub"},
	} {
		if got := effectivePrefix(tc.alias, tc.name); got != tc.want {
			t.Errorf("effectivePrefix(%q, %q) = %q, want %q", tc.alias, tc.name, got, tc.want)
		}
	}
}

// TestValidateMCPServerOpenAPIEnum 白盒断言校验函数对 transport 新枚举、spec_path 一致性与
// base_url 形式的口径；source 缺省为 manual 且是封闭枚举。
func TestValidateMCPServerOpenAPIEnum(t *testing.T) {
	t.Parallel()

	base := func() *MCPServer {
		return &MCPServer{
			Name: "ok", Transport: mcpTransportHTTP, AuthMode: mcpAuthModeNone,
			CustomHeaders: "{}",
		}
	}
	cases := []struct {
		name    string
		mutate  func(*MCPServer)
		wantErr bool
	}{
		{"http without spec", func(*MCPServer) {}, false},
		{"sse without spec", func(s *MCPServer) { s.Transport = mcpTransportSSE }, false},
		{
			"openapi with spec and base",
			func(s *MCPServer) {
				s.Transport = mcpTransportOpenAPI
				s.SpecPath = "/code/spec.yaml"
				s.BaseURL = "https://api.example.test"
			},
			false,
		},
		{
			"openapi without spec",
			func(s *MCPServer) {
				s.Transport = mcpTransportOpenAPI
				s.BaseURL = "https://api.example.test"
			},
			true,
		},
		{
			"openapi without base",
			func(s *MCPServer) {
				s.Transport = mcpTransportOpenAPI
				s.SpecPath = "/code/spec.yaml"
			},
			true,
		},
		{
			"base with query",
			func(s *MCPServer) {
				s.Transport = mcpTransportOpenAPI
				s.SpecPath = "/code/spec.yaml"
				s.BaseURL = "https://api.example.test?q=1"
			},
			true,
		},
		{"illegal transport", func(s *MCPServer) { s.Transport = "stdio" }, true},
		{"illegal source", func(s *MCPServer) { s.Source = "imported" }, true},
		{"manifest source", func(s *MCPServer) { s.Source = mcpSourceManifest }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := base()
			tc.mutate(srv)
			err := validateMCPServer(srv)
			if (err != nil) != tc.wantErr {
				t.Errorf("validateMCPServer() = %v, wantErr = %v", err, tc.wantErr)
			}
			if err == nil && srv.Source == "" {
				t.Error("source was not defaulted to manual")
			}
		})
	}
}
