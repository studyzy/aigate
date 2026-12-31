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

package main

import (
	"context"
	"testing"

	"github.com/tencentcloud/aigate/internal/config"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/openapispec"
)

// TestRegisterMCPGatewaySeedsBuiltin：启动装配必须 seed 内置 MCP 行、注入内置规格字节并装入快照。
func TestRegisterMCPGatewaySeedsBuiltin(t *testing.T) {
	store, gw := registerStartupMCPGateway(t, &config.Config{MCPCallRetentionDays: 30})
	row := startupServerByName(t, store, model.BuiltinMCPServerName)
	if row == nil {
		t.Fatal("未创建内置 MCP 服务器行")
	}
	if row.Name != model.BuiltinMCPServerName || row.Source != model.MCPSourceBuiltin ||
		row.SpecPath != model.BuiltinOpenAPISpecPath {
		t.Fatalf("内置行字段不符: name=%q source=%q spec_path=%q", row.Name, row.Source, row.SpecPath)
	}
	snapshot := gw.SpecSnapshot(row.ID)
	if snapshot == nil {
		t.Fatalf("内置行未装入 spec 快照: id=%d", row.ID)
	}
	if snapshot.Hash == "" {
		t.Fatal("内置行 spec 快照 Hash 为空")
	}
	source := gw.SpecSource()
	if source == nil || string(source.BuiltinSpec) != string(openapispec.BuiltinOpenAPISnapshot()) {
		t.Fatal("SpecSource 未注入内置 OpenAPI 规格")
	}
}

// TestRegisterMCPGatewayKeepsManualAigate：同名 manual 行存在时保持原样，不因 ensure 产生第二行。
func TestRegisterMCPGatewayKeepsManualAigate(t *testing.T) {
	prepare := func(store *model.Store) {
		srv := &model.MCPServer{
			Name:           model.BuiltinMCPServerName,
			Transport:      "http",
			URL:            "https://mcp.example.test/mcp",
			AuthMode:       "none",
			CustomHeaders:  "{}",
			ToolAllowlist:  "[]",
			ToolDenylist:   "[]",
			TimeoutSeconds: 60,
			Enabled:        true,
			Source:         "manual",
		}
		if err := store.CreateMCPServer(context.Background(), srv); err != nil {
			t.Fatalf("预置 manual aigate 行失败: %v", err)
		}
	}
	store, _ := registerStartupMCPGateway(t, &config.Config{MCPCallRetentionDays: 30}, prepare)
	rows, err := store.ListMCPServers(context.Background(), false)
	if err != nil {
		t.Fatalf("ListMCPServers: %v", err)
	}
	count := 0
	for i := range rows {
		if rows[i].Name != model.BuiltinMCPServerName {
			continue
		}
		count++
		if rows[i].Source != "manual" {
			t.Fatalf("既有 manual aigate 行被改写: source=%q", rows[i].Source)
		}
		if rows[i].Transport != "http" || rows[i].URL != "https://mcp.example.test/mcp" {
			t.Fatalf("既有 manual aigate 行字段被改写: %+v", rows[i])
		}
	}
	if count != 1 {
		t.Fatalf("名为 aigate 的行数 = %d, want 1", count)
	}
}
