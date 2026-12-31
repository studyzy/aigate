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

// 内置 MCP 服务器：启动 ensure 固定身份记录，以及用注入的内置 OpenAPI 规格装入快照。
// 本包不 import 内置字节来源；字节由装配点通过 SpecSource.BuiltinSpec 注入。

package mcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
)

// EnsureBuiltinMCPServer 在启动时确保内置 MCP 服务器存在。
// 已有同名内置行直接返回；同名非内置行或前缀已被占用时只告警跳过，
// 绝不改写既有记录，也绝不创建第二行。
func EnsureBuiltinMCPServer(ctx context.Context, store *model.Store) error {
	if store == nil {
		return errors.New("mcp store is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	existing, err := store.GetMCPServerByName(ctx, model.BuiltinMCPServerName)
	if err == nil && existing != nil {
		if existing.Source == model.MCPSourceBuiltin {
			return nil
		}
		logger.Warn("内置 MCP 服务器名已被非内置记录占用，跳过创建",
			"name", model.BuiltinMCPServerName, "source", existing.Source)
		return nil
	}
	if err != nil && !model.IsNotFound(err) {
		return fmt.Errorf("read built-in mcp server: %w", err)
	}
	rows, err := store.ListMCPServers(ctx, false)
	if err != nil {
		return fmt.Errorf("list mcp servers for built-in ensure: %w", err)
	}
	for i := range rows {
		row := &rows[i]
		if row.Name == model.BuiltinMCPServerName || row.Alias == model.BuiltinMCPServerName ||
			row.Prefix == model.BuiltinMCPServerName {
			logger.Warn("内置 MCP 服务器前缀已被占用，跳过创建",
				"name", model.BuiltinMCPServerName, "occupant", row.Name, "source", row.Source)
			return nil
		}
	}
	srv := &model.MCPServer{
		Name:           model.BuiltinMCPServerName,
		Description:    "AIGate built-in OpenAPI server",
		Transport:      "openapi",
		SpecPath:       model.BuiltinOpenAPISpecPath,
		BaseURL:        "",
		AuthMode:       "none",
		CustomHeaders:  "{}",
		ToolAllowlist:  "[]",
		ToolDenylist:   "[]",
		TimeoutSeconds: 60,
		Enabled:        true,
		Source:         model.MCPSourceBuiltin,
	}
	if err := store.CreateMCPServer(ctx, srv); err != nil {
		return fmt.Errorf("create built-in mcp server: %w", err)
	}
	logger.Info("已创建内置 MCP 服务器", "name", model.BuiltinMCPServerName, "id", srv.ID)
	return nil
}

// LoadBuiltinSpecSnapshots 用注入的内置规格解析一次，为全部内置 openapi 行装入快照，
// 不论当前启停状态：停用期间重启后再启用也不需要再重启即可拿到快照。
// 来源缺失、库读取失败或解析失败都只以结构化告警跳过，不影响启动与其他服务器。
func (g *Gateway) LoadBuiltinSpecSnapshots(ctx context.Context) {
	if g == nil || g.store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	source := g.SpecSource()
	if source == nil || len(source.BuiltinSpec) == 0 {
		logger.Warn("内置 OpenAPI 规格未装配，跳过快照加载", "reason", "builtin_spec_unavailable")
		return
	}
	rows, err := g.store.ListMCPServers(ctx, false)
	if err != nil {
		logger.Warn("读取内置 MCP 服务器失败，跳过快照加载", "reason", "store_list_failed", "error", err)
		return
	}
	targets := make([]model.MCPServer, 0, len(rows))
	for i := range rows {
		if rows[i].Source == model.MCPSourceBuiltin && rows[i].Transport == "openapi" {
			targets = append(targets, rows[i])
		}
	}
	if len(targets) == 0 {
		return
	}
	spec, err := ReadAndParseSpec(ctx, source, model.BuiltinOpenAPISpecPath)
	if err != nil {
		// 不打印规格内容；只回封闭分类的结构化字段。
		logger.Warn("内置 OpenAPI 规格解析失败，跳过快照加载",
			"reason", "builtin_spec_parse_failed", "error_kind", syncErrorKind(err))
		return
	}
	for i := range targets {
		g.SetSpecSnapshot(targets[i].ID, spec)
	}
}
