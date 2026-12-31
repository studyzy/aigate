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

// Package mcp_test 以黑盒方式断言内置规格来源、启动 ensure 与快照加载。
package mcp_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/mcp"
	"github.com/tencentcloud/aigate/internal/model"
)

// minimalBuiltinYAML 是满足解析器最低要求的内置 OpenAPI 文档。
var minimalBuiltinYAML = []byte("openapi: 3.0.3\npaths: {}\n")

// TestReadSpecBuiltinSentinel：内置哨兵路径读取注入字节且返回拷贝；缺字节与普通本地路径拒绝。
func TestReadSpecBuiltinSentinel(t *testing.T) {
	ctx := context.Background()
	src := &mcp.SpecSource{BuiltinSpec: []byte("openapi: 3.0.0\n")}
	data, isYAML, err := src.ReadSpec(ctx, model.BuiltinOpenAPISpecPath)
	if err != nil {
		t.Fatalf("读取内置规格失败: %v", err)
	}
	if string(data) != "openapi: 3.0.0\n" || !isYAML {
		t.Fatalf("读取结果 = (%q, isYAML=%v)，期望注入字节与 YAML 标志", data, isYAML)
	}
	// 返回值必须是拷贝，改写它不能污染来源策略里的字节。
	data[0] = 'X'
	if !bytes.Equal(src.BuiltinSpec, []byte("openapi: 3.0.0\n")) {
		t.Error("ReadSpec 应返回 BuiltinSpec 的拷贝")
	}
	// BuiltinSpec 为空时内置哨兵不可用。
	if _, _, err := (&mcp.SpecSource{}).ReadSpec(ctx, model.BuiltinOpenAPISpecPath); err == nil {
		t.Error("BuiltinSpec 为空时读取内置规格应返回错误")
	}
	// nil 来源同样按不可用处理，不 panic。
	var nilSrc *mcp.SpecSource
	if _, _, err := nilSrc.ReadSpec(ctx, model.BuiltinOpenAPISpecPath); err == nil {
		t.Error("nil 来源读取内置规格应返回错误")
	}
	// 普通本地路径在无 SpecRoot 时仍拒绝（既有行为）。
	if _, _, err := src.ReadSpec(ctx, "/tmp/openapi.yaml"); err == nil {
		t.Error("未配置 SpecRoot 时本地路径应被拒绝")
	}
}

// TestEnsureBuiltinMCPServerCreatesIdempotent：首次创建固定形状内置行，重复调用幂等。
func TestEnsureBuiltinMCPServerCreatesIdempotent(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore(t)
	for i := 0; i < 2; i++ {
		if err := mcp.EnsureBuiltinMCPServer(ctx, store); err != nil {
			t.Fatalf("第 %d 次 ensure 失败: %v", i+1, err)
		}
	}
	rows, err := store.ListMCPServers(ctx, false)
	if err != nil {
		t.Fatalf("ListMCPServers: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("内置行数量 = %d, 期望 1", len(rows))
	}
	row := rows[0]
	if row.Name != "aigate" || row.Prefix != "aigate" || row.Source != "builtin" {
		t.Errorf("身份 = (name=%q, prefix=%q, source=%q)", row.Name, row.Prefix, row.Source)
	}
	if row.Description != "AIGate built-in OpenAPI server" {
		t.Errorf("description = %q, want %q", row.Description, "AIGate built-in OpenAPI server")
	}
	if row.Transport != "openapi" || row.SpecPath != "builtin:aigate-openapi" {
		t.Errorf("规格 = (transport=%q, spec_path=%q)", row.Transport, row.SpecPath)
	}
	if row.BaseURL != "" || row.AuthMode != "none" || row.CredentialID != 0 {
		t.Errorf("连接/鉴权 = (base_url=%q, auth_mode=%q, credential_id=%d)", row.BaseURL, row.AuthMode, row.CredentialID)
	}
	if row.ToolAllowlist != "[]" || row.ToolDenylist != "[]" || row.CustomHeaders != "{}" {
		t.Errorf("JSON 字段 = (allow=%q, deny=%q, headers=%q)", row.ToolAllowlist, row.ToolDenylist, row.CustomHeaders)
	}
	if !row.Enabled || row.TimeoutSeconds != 60 {
		t.Errorf("开关/超时 = (enabled=%v, timeout=%d)", row.Enabled, row.TimeoutSeconds)
	}
}

// TestEnsureBuiltinMCPServerPreservesExistingRow：已有内置行的白名单与启停状态不被再次 ensure 改写。
func TestEnsureBuiltinMCPServerPreservesExistingRow(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore(t)
	if err := mcp.EnsureBuiltinMCPServer(ctx, store); err != nil {
		t.Fatalf("ensure 内置行失败: %v", err)
	}
	row, err := store.GetMCPServerByName(ctx, model.BuiltinMCPServerName)
	if err != nil {
		t.Fatalf("读取内置行失败: %v", err)
	}
	if _, err := store.UpdateMCPServer(ctx, row.ID, map[string]any{
		"tool_allowlist": `["admin-settings:get_admin_settings"]`,
		"enabled":        false,
	}); err != nil {
		t.Fatalf("更新内置行失败: %v", err)
	}
	if err := mcp.EnsureBuiltinMCPServer(ctx, store); err != nil {
		t.Fatalf("再次 ensure 失败: %v", err)
	}
	rows, err := store.ListMCPServers(ctx, false)
	if err != nil {
		t.Fatalf("ListMCPServers: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("内置行数量 = %d, 期望 1", len(rows))
	}
	got := rows[0]
	if got.ToolAllowlist != `["admin-settings:get_admin_settings"]` || got.Enabled {
		t.Errorf("ensure 改写了已有内置行: allowlist=%q enabled=%v", got.ToolAllowlist, got.Enabled)
	}
}

// TestEnsureBuiltinMCPServerSkipsExistingManualName：手动同名行不被改写也不新增第二行。
func TestEnsureBuiltinMCPServerSkipsExistingManualName(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore(t)
	manual := newMCPServer("aigate")
	manual.Source = "manual"
	mustCreateMCPServer(t, store, manual)
	if err := mcp.EnsureBuiltinMCPServer(ctx, store); err != nil {
		t.Fatalf("ensure 应告警跳过而非失败: %v", err)
	}
	rows, err := store.ListMCPServers(ctx, false)
	if err != nil {
		t.Fatalf("ListMCPServers: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("行数量 = %d, 期望 1", len(rows))
	}
	if rows[0].Source != "manual" || rows[0].Name != "aigate" {
		t.Fatalf("手动行被改写: %+v", rows[0])
	}
}

// TestEnsureBuiltinMCPServerSkipsPrefixCollision：aigate 前缀已被别名占用时不新增行。
func TestEnsureBuiltinMCPServerSkipsPrefixCollision(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore(t)
	other := newMCPServer("other")
	other.Alias = "aigate"
	other.Source = "manual"
	mustCreateMCPServer(t, store, other)
	if err := mcp.EnsureBuiltinMCPServer(ctx, store); err != nil {
		t.Fatalf("ensure 应告警跳过而非失败: %v", err)
	}
	rows, err := store.ListMCPServers(ctx, false)
	if err != nil {
		t.Fatalf("ListMCPServers: %v", err)
	}
	if len(rows) != 1 || rows[0].Name != "other" {
		t.Fatalf("前缀冲突时应保持单行: %+v", rows)
	}
}

// TestLoadBuiltinSpecSnapshots：合法内置规格为内置行装入快照，非内置行不受影响；失败不 panic。
func TestLoadBuiltinSpecSnapshots(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore(t)
	if err := mcp.EnsureBuiltinMCPServer(ctx, store); err != nil {
		t.Fatalf("ensure 内置行失败: %v", err)
	}
	builtin, err := store.GetMCPServerByName(ctx, model.BuiltinMCPServerName)
	if err != nil {
		t.Fatalf("读取内置行失败: %v", err)
	}
	manual := newMCPServer("manual_openapi")
	manual.Transport = "openapi"
	manual.SpecPath = "/tmp/manual-openapi.yaml"
	manual.BaseURL = "https://api.example.test"
	manual.Source = "manual"
	mustCreateMCPServer(t, store, manual)

	gw := mcp.NewGateway(store)
	gw.SetSpecSource(&mcp.SpecSource{BuiltinSpec: minimalBuiltinYAML})
	gw.LoadBuiltinSpecSnapshots(ctx)
	snap := gw.SpecSnapshot(builtin.ID)
	if snap == nil || snap.Hash == "" {
		t.Fatalf("内置行快照未装入: %+v", snap)
	}
	if gw.SpecSnapshot(manual.ID) != nil {
		t.Error("非内置行不应装入内置快照")
	}

	// 非法 YAML：不 panic、不覆盖为有效快照。
	gw.SetSpecSnapshot(builtin.ID, nil)
	gw.SetSpecSource(&mcp.SpecSource{BuiltinSpec: []byte("openapi: [\n")})
	gw.LoadBuiltinSpecSnapshots(ctx)
	if gw.SpecSnapshot(builtin.ID) != nil {
		t.Error("非法内置规格解析失败后快照应保持 nil")
	}

	// 未装配内置字节：同样安全跳过。
	gw.SetSpecSource(&mcp.SpecSource{})
	gw.LoadBuiltinSpecSnapshots(ctx)
	if gw.SpecSnapshot(builtin.ID) != nil {
		t.Error("缺少内置字节时快照应保持 nil")
	}
}

// TestLoadBuiltinSpecSnapshotsLoadsDisabledBuiltinRow：停用状态的内置行在启动装载时同样拿到快照，
// 从而停用期间重启后经管理面重新启用不需要再次重启。
func TestLoadBuiltinSpecSnapshotsLoadsDisabledBuiltinRow(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore(t)
	if err := mcp.EnsureBuiltinMCPServer(ctx, store); err != nil {
		t.Fatalf("ensure 内置行失败: %v", err)
	}
	builtin, err := store.GetMCPServerByName(ctx, model.BuiltinMCPServerName)
	if err != nil {
		t.Fatalf("读取内置行失败: %v", err)
	}
	if _, err := store.UpdateMCPServer(ctx, builtin.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("停用内置行失败: %v", err)
	}
	gw := mcp.NewGateway(store)
	gw.SetSpecSource(&mcp.SpecSource{BuiltinSpec: minimalBuiltinYAML})
	gw.LoadBuiltinSpecSnapshots(ctx)
	if snap := gw.SpecSnapshot(builtin.ID); snap == nil || snap.Hash == "" {
		t.Fatalf("停用的内置行未装入规格快照: %+v", snap)
	}
}

// TestSyncManifestRejectsBuiltinSpecPath：清单条目不得使用内置哨兵路径，也不解析内置字节。
func TestSyncManifestRejectsBuiltinSpecPath(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore(t)
	gw := mcp.NewGateway(store)
	gw.SetSpecSource(&mcp.SpecSource{BuiltinSpec: minimalBuiltinYAML})
	res, err := gw.SyncManifest(ctx, []mcp.ManifestSource{{
		Name:     "manifest_builtin",
		SpecPath: model.BuiltinOpenAPISpecPath,
		BaseURL:  "https://api.example.test",
		AuthMode: "none",
		Enabled:  true,
	}}, "test")
	if err != nil {
		t.Fatalf("单条拒绝不应升级为系统性错误: %v", err)
	}
	if len(res.Errors) == 0 || res.Skipped != 1 {
		t.Fatalf("结果 = %+v，期望该条目被跳过并记录错误", res)
	}
	if !strings.Contains(strings.Join(res.Errors, "\n"), "openapi spec is invalid") {
		t.Fatalf("Errors = %v，期望 spec_invalid 文案", res.Errors)
	}
	if row := serverByName(t, store, "manifest_builtin"); row != nil {
		t.Fatalf("内置哨兵路径不应创建清单行: %+v", row)
	}
}
