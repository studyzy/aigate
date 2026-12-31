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

// 注册表周期刷新与变更检测的白盒测试：直接调用未导出的 refreshRegistry。
package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

// newRefreshTestMCPServer 构造一台字段齐全的 MCP 服务器（未入库）。
func newRefreshTestMCPServer(name, url string) *model.MCPServer {
	return &model.MCPServer{
		Name:           name,
		Transport:      "http",
		URL:            url,
		AuthMode:       "none",
		CustomHeaders:  "{}",
		ToolAllowlist:  "[]",
		ToolDenylist:   "[]",
		TimeoutSeconds: 60,
		Enabled:        true,
	}
}

// TestServerFromModelOpenAPIFields 断言运行时视图解码 spec_path / base_url / source，
// 且 openapi 型的 URL 取 base_url（绝不取 spec_path 或 MCP 上游 URL）；http 型行为不变。
func TestServerFromModelOpenAPIFields(t *testing.T) {
	row := newRefreshTestMCPServer("spec_local", "https://mcp.example.test/mcp")
	row.Transport = "openapi"
	row.SpecPath = "/srv/specs/local.yaml"
	row.BaseURL = "https://api.example.test/v1"
	row.Source = "manifest"

	srv, err := serverFromModel(row)
	if err != nil {
		t.Fatalf("serverFromModel(openapi): %v", err)
	}
	if srv.SpecPath != row.SpecPath || srv.BaseURL != row.BaseURL || srv.Source != row.Source {
		t.Errorf("新字段解码 = (%q, %q, %q), want (%q, %q, %q)",
			srv.SpecPath, srv.BaseURL, srv.Source, row.SpecPath, row.BaseURL, row.Source)
	}
	if srv.URL != row.BaseURL {
		t.Errorf("openapi 型 URL = %q, want BaseURL %q", srv.URL, row.BaseURL)
	}
	if srv.URL == row.SpecPath || srv.URL == row.URL {
		t.Errorf("openapi 型 URL 误用了 spec_path 或 MCP 上游 URL: %q", srv.URL)
	}

	// 既有 http 型服务器不受影响：URL 仍取 MCP 上游地址。
	httpRow := newRefreshTestMCPServer("upstream", "https://mcp.example.test/mcp")
	httpRow.SpecPath = "/srv/specs/other.yaml"
	httpRow.BaseURL = "https://api.example.test"
	httpSrv, err := serverFromModel(httpRow)
	if err != nil {
		t.Fatalf("serverFromModel(http): %v", err)
	}
	if httpSrv.URL != httpRow.URL {
		t.Errorf("http 型 URL = %q, want %q", httpSrv.URL, httpRow.URL)
	}
	if httpSrv.SpecPath != httpRow.SpecPath || httpSrv.BaseURL != httpRow.BaseURL {
		t.Errorf("http 型新字段未解码: (%q, %q)", httpSrv.SpecPath, httpSrv.BaseURL)
	}

	// loadRegistrySnapshot / Reload 走的是同一条解码路径。
	store := newUpstreamTestStore(t)
	ctx := context.Background()
	if err := store.CreateMCPServer(ctx, row); err != nil {
		t.Fatalf("CreateMCPServer(openapi): %v", err)
	}
	gw := NewGateway(store)
	if err := gw.ReloadRegistry(ctx); err != nil {
		t.Fatalf("ReloadRegistry: %v", err)
	}
	loaded := gw.Registry().ByName("spec_local")
	if loaded == nil {
		t.Fatal("openapi 型服务器未进入注册表快照")
	}
	if loaded.URL != row.BaseURL || loaded.SpecPath != row.SpecPath ||
		loaded.BaseURL != row.BaseURL || loaded.Source != row.Source {
		t.Errorf("注册表快照字段 = %+v, want URL=BaseURL=%q", loaded, row.BaseURL)
	}
}

// TestGatewayRefreshRegistryDetectsChanges 断言无变化不重建快照，停用/删除/改 URL 后收敛并失效目录缓存。
func TestGatewayRefreshRegistryDetectsChanges(t *testing.T) {
	store := newUpstreamTestStore(t)
	ctx := context.Background()
	alpha := newRefreshTestMCPServer("alpha", "https://alpha.example.test/mcp")
	if err := store.CreateMCPServer(ctx, alpha); err != nil {
		t.Fatalf("CreateMCPServer(alpha): %v", err)
	}
	gw := NewGateway(store)
	if err := gw.ReloadRegistry(ctx); err != nil {
		t.Fatalf("ReloadRegistry: %v", err)
	}
	if got := gw.Registry().Version(); got != 1 {
		t.Fatalf("Version after reload = %d, want 1", got)
	}
	cache := gw.catalogCache()

	// 无数据变化：不递增版本，也不替换目录缓存。
	changed, err := gw.refreshRegistry(ctx)
	if err != nil {
		t.Fatalf("refreshRegistry: %v", err)
	}
	if changed {
		t.Fatal("unchanged refresh reported changed")
	}
	if got := gw.Registry().Version(); got != 1 {
		t.Errorf("Version after unchanged refresh = %d, want 1", got)
	}
	if gw.catalogCache() != cache {
		t.Error("unchanged refresh must not invalidate catalog cache")
	}

	// 新增服务器：替换快照并失效目录缓存。
	beta := newRefreshTestMCPServer("beta", "https://beta.example.test/mcp")
	if err := store.CreateMCPServer(ctx, beta); err != nil {
		t.Fatalf("CreateMCPServer(beta): %v", err)
	}
	changed, err = gw.refreshRegistry(ctx)
	if err != nil {
		t.Fatalf("refreshRegistry(beta): %v", err)
	}
	if !changed {
		t.Fatal("new server refresh reported unchanged")
	}
	if got := gw.Registry().Version(); got != 2 {
		t.Errorf("Version after new server = %d, want 2", got)
	}
	if gw.Registry().ByName("beta") == nil {
		t.Fatal("beta not loaded after refresh")
	}
	cache = gw.catalogCache()

	// 改 URL：内容变化即重建，新 URL 生效。
	if _, err := store.UpdateMCPServer(ctx, beta.ID, map[string]any{"url": "https://beta-v2.example.test/mcp"}); err != nil {
		t.Fatalf("UpdateMCPServer(url): %v", err)
	}
	changed, err = gw.refreshRegistry(ctx)
	if err != nil {
		t.Fatalf("refreshRegistry(url): %v", err)
	}
	if !changed {
		t.Fatal("URL change refresh reported unchanged")
	}
	if got := gw.Registry().ByName("beta").URL; got != "https://beta-v2.example.test/mcp" {
		t.Errorf("beta URL = %q, want updated URL", got)
	}
	if gw.catalogCache() == cache {
		t.Error("changed refresh must invalidate catalog cache")
	}

	// 停用：移除出快照。
	if _, err := store.UpdateMCPServer(ctx, beta.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("UpdateMCPServer(enabled): %v", err)
	}
	changed, err = gw.refreshRegistry(ctx)
	if err != nil {
		t.Fatalf("refreshRegistry(disable): %v", err)
	}
	if !changed {
		t.Fatal("disable refresh reported unchanged")
	}
	if gw.Registry().ByName("beta") != nil {
		t.Fatal("disabled beta still loaded")
	}

	// 删除：移除出快照。
	if err := store.DeleteMCPServer(ctx, alpha.ID); err != nil {
		t.Fatalf("DeleteMCPServer(alpha): %v", err)
	}
	changed, err = gw.refreshRegistry(ctx)
	if err != nil {
		t.Fatalf("refreshRegistry(delete): %v", err)
	}
	if !changed {
		t.Fatal("delete refresh reported unchanged")
	}
	if gw.Registry().ByID(alpha.ID) != nil || gw.Registry().ByName("alpha") != nil {
		t.Fatal("deleted alpha still loaded")
	}
}

// TestGatewayPeriodicRegistryRefresh 断言周期循环会收敛到数据库变更并在 Close 时退出。
func TestGatewayPeriodicRegistryRefresh(t *testing.T) {
	store := newUpstreamTestStore(t)
	ctx := context.Background()
	gw := NewGateway(store)
	gw.refreshInterval = time.Millisecond
	gw.Start(0)
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := gw.Close(closeCtx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	alpha := newRefreshTestMCPServer("alpha", "https://alpha.example.test/mcp")
	if err := store.CreateMCPServer(ctx, alpha); err != nil {
		t.Fatalf("CreateMCPServer(alpha): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for gw.Registry().ByName("alpha") == nil {
		if time.Now().After(deadline) {
			t.Fatal("periodic refresh did not load new server")
		}
		time.Sleep(time.Millisecond)
	}

	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := gw.Close(closeCtx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-gw.refreshDone:
	default:
		t.Fatal("refresh goroutine still running after Close")
	}
}
