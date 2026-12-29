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
	"context"
	"net/http"
	"testing"

	"aigate/internal/model"
)

// createBuiltinMCPRow 经存储层写入一台形状合法的内置 MCP 服务器，并给一条密钥授权。
func createBuiltinMCPRow(t *testing.T, f mcpFixture, description string) (*model.MCPServer, *model.APIKey) {
	t.Helper()
	ctx := context.Background()
	row := &model.MCPServer{
		Name:           model.BuiltinMCPServerName,
		Description:    description,
		Transport:      "openapi",
		SpecPath:       model.BuiltinOpenAPISpecPath,
		Source:         model.MCPSourceBuiltin,
		AuthMode:       "none",
		CustomHeaders:  "{}",
		ToolAllowlist:  "[]",
		ToolDenylist:   "[]",
		TimeoutSeconds: 60,
		Enabled:        true,
	}
	if err := f.store.CreateMCPServer(ctx, row); err != nil {
		t.Fatalf("CreateMCPServer(builtin): %v", err)
	}
	owner := seedOwner(t, f.store)
	key := &model.APIKey{Name: "ci", UserID: owner, ProxyTokenHash: "hash-ci", ProxyTokenPrefix: "sk-ci"}
	if err := f.store.CreateAPIKeyWithServiceModels(ctx, key, nil); err != nil {
		t.Fatalf("CreateAPIKeyWithServiceModels: %v", err)
	}
	if err := f.store.ReplaceKeyMCPServers(ctx, key.ID, []model.APIKeyMCPServer{
		{MCPServerID: row.ID},
	}); err != nil {
		t.Fatalf("ReplaceKeyMCPServers: %v", err)
	}
	return row, key
}

// assertKeyGrantExists 断言密钥对服务器的授权行仍存在。
func assertKeyGrantExists(t *testing.T, f mcpFixture, keyID, serverID uint) {
	t.Helper()
	grants, err := f.store.ListKeyMCPServers(context.Background(), keyID)
	if err != nil {
		t.Fatalf("ListKeyMCPServers: %v", err)
	}
	for _, grant := range grants {
		if grant.MCPServerID == serverID {
			return
		}
	}
	t.Fatalf("key %d grant for mcp server %d was removed, grants = %+v", keyID, serverID, grants)
}

// TestAdminBuiltinMCPDeleteRejected 断言内置行删除返回 400 固定文案，行、授权与审计都不受影响。
func TestAdminBuiltinMCPDeleteRejected(t *testing.T) {
	f := newMCPFixture(t)
	row, key := createBuiltinMCPRow(t, f, "")
	path := "/admin/mcp/servers/" + itoa(row.ID)

	status, raw := doRequest(t, f.srv, http.MethodDelete, path, f.token, nil)
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != "built-in MCP server cannot be deleted" {
		t.Fatalf("delete error = %q, want %q", got, "built-in MCP server cannot be deleted")
	}
	if _, err := f.store.GetMCPServer(context.Background(), row.ID); err != nil {
		t.Fatalf("builtin row removed: %v", err)
	}
	assertKeyGrantExists(t, f, key.ID, row.ID)
	deleteAudits := loadAuditRows(t, f.store, model.AdminAuditLogFilter{
		ResourceType: "mcp_server", Action: "delete", ResourceID: row.ID, Page: 1, PageSize: 50,
	})
	if len(deleteAudits) != 0 {
		t.Fatalf("rejected delete wrote audit rows: %+v", deleteAudits)
	}
}

// TestAdminBuiltinMCPUpdateOnlyWhitelist 断言内置行只接受工具白黑名单与启停：
// 白名单/启停可更新且不动密钥授权、不需要 spec 快照；任何只读字段（含同值）一律 400。
func TestAdminBuiltinMCPUpdateOnlyWhitelist(t *testing.T) {
	f := newMCPFixture(t)
	row, key := createBuiltinMCPRow(t, f, "aigate")
	if f.gw.SpecSnapshot(row.ID) != nil {
		t.Fatalf("fixture expected no spec snapshot for builtin row")
	}
	ctx := context.Background()
	path := "/admin/mcp/servers/" + itoa(row.ID)

	// 白名单更新：200，行已更新，密钥授权保留（未触发 rebind），无需任何快照。
	status, raw := doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{
		"tool_allowlist": []string{"admin-settings:get_admin_settings"},
	})
	assertStatus(t, status, http.StatusOK, raw)
	updated := mustDecode[mcpServerResp](t, raw)
	if len(updated.ToolAllowlist) != 1 || updated.ToolAllowlist[0] != "admin-settings:get_admin_settings" {
		t.Fatalf("tool_allowlist = %v, want [admin-settings:get_admin_settings]", updated.ToolAllowlist)
	}
	stored, err := f.store.GetMCPServer(ctx, row.ID)
	if err != nil {
		t.Fatalf("GetMCPServer: %v", err)
	}
	if stored.ToolAllowlist != `["admin-settings:get_admin_settings"]` {
		t.Fatalf("stored tool_allowlist = %q", stored.ToolAllowlist)
	}
	assertKeyGrantExists(t, f, key.ID, row.ID)
	if f.gw.SpecSnapshot(row.ID) != nil {
		t.Fatalf("builtin update must not set a spec snapshot")
	}
	updateAudits := loadAuditRows(t, f.store, model.AdminAuditLogFilter{
		ResourceType: "mcp_server", Action: "update", ResourceID: row.ID, Page: 1, PageSize: 50,
	})
	if len(updateAudits) != 1 {
		t.Fatalf("update audit rows = %d, want 1", len(updateAudits))
	}
	auditChangeByField(t, decodeAuditChanges(t, updateAudits[0]), "tool_allowlist")

	// 只读字段改名：400 固定文案，行未改。
	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{"name": "renamed"})
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != "built-in MCP server fields are read-only" {
		t.Fatalf("read-only error = %q, want %q", got, "built-in MCP server fields are read-only")
	}
	stored, err = f.store.GetMCPServer(ctx, row.ID)
	if err != nil {
		t.Fatalf("GetMCPServer: %v", err)
	}
	if stored.Name != model.BuiltinMCPServerName {
		t.Fatalf("name = %q, want unchanged %q", stored.Name, model.BuiltinMCPServerName)
	}

	// 同值只读字段也必须 400：严格按请求字段白名单，不做等值豁免。
	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{"description": "aigate"})
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != "built-in MCP server fields are read-only" {
		t.Fatalf("same-value read-only error = %q, want %q", got, "built-in MCP server fields are read-only")
	}

	// 只读字段与允许字段混传：整体 400，允许字段也不得生效。
	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{
		"name": "renamed", "enabled": false,
	})
	assertStatus(t, status, http.StatusBadRequest, raw)
	stored, err = f.store.GetMCPServer(ctx, row.ID)
	if err != nil {
		t.Fatalf("GetMCPServer: %v", err)
	}
	if !stored.Enabled {
		t.Fatalf("mixed request must not apply enabled=false")
	}

	// 空请求：返回当前行 200，不写无意义审计，也不动密钥授权。
	beforeAudits := len(loadAuditRows(t, f.store, model.AdminAuditLogFilter{
		ResourceType: "mcp_server", Action: "update", ResourceID: row.ID, Page: 1, PageSize: 50,
	}))
	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{})
	assertStatus(t, status, http.StatusOK, raw)
	if got := mustDecode[mcpServerResp](t, raw); got.ID != row.ID || got.Name != model.BuiltinMCPServerName {
		t.Fatalf("empty update response = %+v", got)
	}
	afterAudits := len(loadAuditRows(t, f.store, model.AdminAuditLogFilter{
		ResourceType: "mcp_server", Action: "update", ResourceID: row.ID, Page: 1, PageSize: 50,
	}))
	if afterAudits != beforeAudits {
		t.Fatalf("empty update wrote audit rows: before=%d after=%d", beforeAudits, afterAudits)
	}
	assertKeyGrantExists(t, f, key.ID, row.ID)

	// 启停更新：200，行 Enabled 落库，密钥授权仍在。
	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{"enabled": false})
	assertStatus(t, status, http.StatusOK, raw)
	if mustDecode[mcpServerResp](t, raw).Enabled {
		t.Fatalf("enabled = true, want false")
	}
	stored, err = f.store.GetMCPServer(ctx, row.ID)
	if err != nil {
		t.Fatalf("GetMCPServer: %v", err)
	}
	if stored.Enabled {
		t.Fatalf("stored enabled = true, want false")
	}
	assertKeyGrantExists(t, f, key.ID, row.ID)
}

// TestAdminManualOpenAPICannotUseBuiltinSpecPath 断言非内置行不能占用 builtin: 规格前缀：
// 创建 manual openapi 被 400 拒绝且不落库；已有 manual 行的更新同样被 400 拒绝。
func TestAdminManualOpenAPICannotUseBuiltinSpecPath(t *testing.T) {
	f := newMCPFixture(t)
	ctx := context.Background()

	status, raw := doRequest(t, f.srv, http.MethodPost, "/admin/mcp/servers", f.token, map[string]any{
		"name":      "manual",
		"transport": "openapi",
		"spec_path": model.BuiltinOpenAPISpecPath,
		"base_url":  "http://127.0.0.1:1",
	})
	assertStatus(t, status, http.StatusBadRequest, raw)
	servers, err := f.store.ListMCPServers(ctx, false)
	if err != nil {
		t.Fatalf("ListMCPServers: %v", err)
	}
	if len(servers) != 0 {
		t.Fatalf("rejected create persisted rows: %+v", servers)
	}

	created := createMCPServer(t, f, map[string]any{
		"name": "legacy", "url": "http://127.0.0.1:1/mcp",
	})
	path := "/admin/mcp/servers/" + itoa(created.ID)
	status, raw = doRequest(t, f.srv, http.MethodPut, path, f.token, map[string]any{
		"spec_path": model.BuiltinOpenAPISpecPath,
	})
	assertStatus(t, status, http.StatusBadRequest, raw)
	if got := decodeError(t, raw).Error.Message; got != `spec path with "builtin:" prefix is reserved for built-in mcp servers` {
		t.Fatalf("update error = %q", got)
	}
	stored, err := f.store.GetMCPServer(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetMCPServer: %v", err)
	}
	if stored.SpecPath == model.BuiltinOpenAPISpecPath {
		t.Fatalf("rejected update wrote spec_path = %q", stored.SpecPath)
	}
}
