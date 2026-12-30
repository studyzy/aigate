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

//go:build e2e

package e2e

// 内置 OpenAPI MCP 服务器端到端冒烟：新装启动即登记固定内置行，且经 /mcp/aigate
// 以调用方密钥所有者的身份进程内调用管理面；非管理员所有者的密钥被拒。
// 全程显式关闭私网放行，证明内置调用不依赖任何出站网络。

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// builtinMCPE2EName 是内置服务器固定名，也是工具名前缀与 /mcp/{name} 路径名。
	builtinMCPE2EName = "aigate"
	// builtinMCPE2EGroupTool 是 /admin/settings 所在组的工具全名：
	// 管理面 tag 按路径前 2 段拆分为 admin-settings 组，再加服务器前缀。
	builtinMCPE2EGroupTool = builtinMCPE2EName + "-admin-settings"
	// builtinMCPE2ESettingsOp 是 GET /admin/settings 的回落 operation id。
	builtinMCPE2ESettingsOp = "get_admin_settings"
	// builtinMCPE2ESettingsField 是 GET /admin/settings 成功响应必然含有的字段名。
	builtinMCPE2ESettingsField = "global_quota_scope"
)

// builtinMCPServerRow 是 mcp_servers 中本用例断言的内置行字段。
type builtinMCPServerRow struct {
	ID           int64
	Source       string
	Transport    string
	AuthMode     string
	CredentialID int64
	SpecPath     string
}

// TestE2E_BuiltinOpenAPIMCP 覆盖三组契约：新装默认登记固定内置行、管理员所有者进程内
// 调通 /admin/settings、普通用户所有者的同一调用被进程内鉴权拒绝为 HTTP 403。
func TestE2E_BuiltinOpenAPIMCP(t *testing.T) {
	bin := requireEnv(t, envBinKey)
	dsn := requireEnv(t, envDSNKey)

	// 显式关闭私网放行：内置调用由进程内处理器承接，不需要任何出站网络。
	gw := startGatewayAt(t, bin, dsn, gatewayPort(t), "-allow-private-upstreams=false")
	db := openE2EDB(t, dsn)

	// 1. 新装默认登记：name=aigate 恰好一行，且全部固定列与内置身份一致。
	builtin := readBuiltinMCPServerRows(t, db)
	adminID := readBuiltinE2EUserID(t, db, "admin")

	// 2. 管理员所有者：把内置服务器授权给管理员用户的密钥，经 /mcp/aigate 调用管理工具。
	adminKey := createKey(t, gw.baseURL, map[string]any{
		"name":    "builtin-mcp-e2e",
		"user_id": adminID,
	})
	grantMCPServers(t, gw.baseURL, adminKey.ID, []map[string]any{
		{"server_id": builtin.ID, "allowed_tools": []string{}},
	})

	ctx := context.Background()
	adminSession := connectMCPClient(t, gw.baseURL+"/mcp/"+builtinMCPE2EName, adminKey.Token)
	t.Cleanup(func() { _ = adminSession.Close() })

	tools, err := adminSession.ListTools(rpcContext(t, ctx), nil)
	if err != nil {
		t.Fatalf("tools/list failed: %v", err)
	}
	if !builtinMCPHasTool(tools.Tools, builtinMCPE2EGroupTool) {
		t.Fatalf("tools/list 不含组工具 %q: %+v", builtinMCPE2EGroupTool, toolNames(tools.Tools))
	}

	result, err := adminSession.CallTool(rpcContext(t, ctx), &sdkmcp.CallToolParams{
		Name:      builtinMCPE2EGroupTool,
		Arguments: builtinMCPSettingsArguments(),
	})
	if err != nil {
		t.Fatalf("管理员调用 %s/%s 失败: %v", builtinMCPE2EGroupTool, builtinMCPE2ESettingsOp, err)
	}
	if result.IsError {
		t.Fatalf("管理员调用应成功, IsError=true, text=%q", builtinMCPResultText(t, result))
	}
	if text := builtinMCPResultText(t, result); !strings.Contains(text, builtinMCPE2ESettingsField) {
		t.Fatalf("管理员调用文本不含 %q: %q", builtinMCPE2ESettingsField, text)
	}

	// 3. 非管理员所有者：同一服务器与工具，进程内按普通用户鉴权返回 HTTP 403，且不泄露设置内容。
	owner := createUser(t, gw.baseURL, "builtin-mcp-e2e-user", 0)
	ownerKey := createKey(t, gw.baseURL, map[string]any{
		"name":    "builtin-mcp-e2e-user-key",
		"user_id": owner.ID,
	})
	grantMCPServers(t, gw.baseURL, ownerKey.ID, []map[string]any{
		{"server_id": builtin.ID, "allowed_tools": []string{}},
	})

	ownerSession := connectMCPClient(t, gw.baseURL+"/mcp/"+builtinMCPE2EName, ownerKey.Token)
	t.Cleanup(func() { _ = ownerSession.Close() })

	result, err = ownerSession.CallTool(rpcContext(t, ctx), &sdkmcp.CallToolParams{
		Name:      builtinMCPE2EGroupTool,
		Arguments: builtinMCPSettingsArguments(),
	})
	if err != nil {
		t.Fatalf("非管理员调用应返回工具错误而非 JSON-RPC 错误: %v", err)
	}
	if !result.IsError {
		t.Fatalf("非管理员调用应 IsError=true")
	}
	text := builtinMCPResultText(t, result)
	if !strings.Contains(text, "HTTP 403") {
		t.Fatalf("非管理员调用文本不含 HTTP 403: %q", text)
	}
	if strings.Contains(text, builtinMCPE2ESettingsField) {
		t.Fatalf("非管理员调用文本泄露了设置内容: %q", text)
	}

	// 4. 未授权密钥：聚合端点看不到内置工具且调用被拒；单服务器端点直接 HTTP 403。
	ungrantedKey := createKey(t, gw.baseURL, map[string]any{
		"name":    "builtin-mcp-e2e-ungranted",
		"user_id": adminID,
	})
	ungrantedSession := connectMCPClient(t, gw.baseURL+"/mcp", ungrantedKey.Token)
	t.Cleanup(func() { _ = ungrantedSession.Close() })
	ungrantedTools, err := ungrantedSession.ListTools(rpcContext(t, ctx), nil)
	if err != nil {
		t.Fatalf("ungranted tools/list failed: %v", err)
	}
	if len(ungrantedTools.Tools) != 0 {
		t.Fatalf("未授权密钥的 tools/list 应不含任何内置工具: %+v", toolNames(ungrantedTools.Tools))
	}
	_, err = ungrantedSession.CallTool(rpcContext(t, ctx), &sdkmcp.CallToolParams{
		Name:      builtinMCPE2EGroupTool,
		Arguments: builtinMCPSettingsArguments(),
	})
	assertMCPRPCError(t, "未授权密钥调用内置工具", err, jsonrpc.CodeInvalidParams,
		"tool '"+builtinMCPE2EGroupTool+"' is not available to this key")

	status, body := doRequest(t, http.MethodPost, gw.baseURL+"/mcp/"+builtinMCPE2EName, ungrantedKey.Token,
		mustJSON(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}))
	if status != http.StatusForbidden {
		t.Fatalf("未授权密钥访问单服务器端点 = %d %s, want 403", status, body)
	}
	if !strings.Contains(string(body), "MCP server is not available to this key") {
		t.Fatalf("单服务器 403 响应缺固定文案: %s", body)
	}
}

// readBuiltinMCPServerRows 直读 name=aigate 的行并断言恰好一行、固定列符合内置身份。
func readBuiltinMCPServerRows(t *testing.T, db *sql.DB) builtinMCPServerRow {
	t.Helper()
	rows, err := db.Query(rebind("SELECT id, source, transport, auth_mode, credential_id, spec_path "+
		"FROM `mcp_servers` WHERE name = ?"), builtinMCPE2EName)
	if err != nil {
		t.Fatalf("failed to query the built-in mcp server row: %v", err)
	}
	defer rows.Close()
	var got []builtinMCPServerRow
	for rows.Next() {
		var row builtinMCPServerRow
		if err := rows.Scan(&row.ID, &row.Source, &row.Transport, &row.AuthMode,
			&row.CredentialID, &row.SpecPath); err != nil {
			t.Fatalf("failed to scan the built-in mcp server row: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("failed to iterate the built-in mcp server rows: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("mcp_servers 中 name=%q 的行数 = %d, want 1: %+v", builtinMCPE2EName, len(got), got)
	}
	builtin := got[0]
	if builtin.Source != "builtin" || builtin.Transport != "openapi" || builtin.AuthMode != "none" ||
		builtin.CredentialID != 0 || builtin.SpecPath != "builtin:aigate-openapi" {
		t.Fatalf("新装内置服务器落库行不符: %+v", builtin)
	}
	return builtin
}

// readBuiltinE2EUserID 直读指定 username 的用户 id（e2e 启动期已引导 admin 用户）。
func readBuiltinE2EUserID(t *testing.T, db *sql.DB, username string) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(rebind("SELECT id FROM `users` WHERE username = ?"), username).Scan(&id); err != nil {
		t.Fatalf("failed to read the id of user %q: %v", username, err)
	}
	return id
}

// builtinMCPSettingsArguments 是组工具对 get_admin_settings 的标准入参；
// `/admin/settings` 无 path/query/header/body 参数，四个命名空间均为空对象。
func builtinMCPSettingsArguments() map[string]any {
	return map[string]any{
		"operation": builtinMCPE2ESettingsOp,
		"arguments": map[string]any{
			"path":   map[string]any{},
			"query":  map[string]any{},
			"header": map[string]any{},
			"body":   map[string]any{},
		},
	}
}

// builtinMCPHasTool 报告工具目录里是否存在指定名称。
func builtinMCPHasTool(tools []*sdkmcp.Tool, name string) bool {
	for _, tool := range tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

// toolNames 提取工具名清单，供失败信息定位。
func toolNames(tools []*sdkmcp.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name)
	}
	return out
}

// builtinMCPResultText 拼接工具结果里的文本内容（非文本内容忽略）。
func builtinMCPResultText(t *testing.T, result *sdkmcp.CallToolResult) string {
	t.Helper()
	if result == nil {
		t.Fatal("tools/call returned nil result")
	}
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*sdkmcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}
