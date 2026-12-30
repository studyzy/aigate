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

// OpenAPI 分组 MCP 端到端冒烟：真实二进制 + 启动期清单同步 + httptest mock REST 上游 + 直读库断言。
// 覆盖四组契约：少量组工具、显式密钥授权后的 REST 还原、组内未授权 operation、清单同步幂等与 manual 边界。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// openAPIE2EServerName 是清单条目的 name，同时是 /mcp/{name} 路径名与组工具前缀。
	openAPIE2EServerName = "e2e_openapi_rest"
	// openAPIE2EManualName 是管理员手建的 source=manual 行，同时用作同名清单条目的碰撞名，
	// 用于命中「同名冲突跳过、绝不复用 ID 覆盖」的关键负例。
	openAPIE2EManualName = "e2e_openapi_manual"
	openAPIE2EGroupName  = "widgets"
	// 组内的两个 operation：只授权 create，list 用于验证 operation 级复核。
	openAPIE2ECreateOp = "create_widget"
	openAPIE2EListOp   = "list_widgets"
	// openAPIE2EMaxOperations 是 AIGate 真实规格的操作数；tools/list 必须远少于它才说明已分组。
	openAPIE2EMaxOperations = 186
)

// openAPIE2ESpec 是最小 OpenAPI 3.0 规格夹具：同一 tag 下三个操作，覆盖
// path/query/header/body 四个命名空间，确保组工具数与操作数脱钩。
const openAPIE2ESpec = `openapi: 3.0.3
info:
  title: AIGate grouped OpenAPI e2e fixture
  version: 1.0.0
paths:
  /widgets/{tenant}:
    post:
      operationId: create_widget
      tags: [widgets]
      summary: create a widget
      parameters:
        - in: path
          name: tenant
          required: true
          schema: {type: string}
        - in: query
          name: dry_run
          schema: {type: boolean}
        - in: header
          name: X-Trace-Id
          schema: {type: string}
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name: {type: string}
                count: {type: integer}
      responses:
        '200': {description: ok}
    get:
      operationId: list_widgets
      tags: [widgets]
      summary: list widgets
      parameters:
        - in: path
          name: tenant
          required: true
          schema: {type: string}
        - in: query
          name: limit
          schema: {type: integer}
      responses:
        '200': {description: ok}
  /widgets/{tenant}/{id}:
    delete:
      operationId: delete_widget
      tags: [widgets]
      summary: delete a widget
      parameters:
        - in: path
          name: tenant
          required: true
          schema: {type: string}
        - in: path
          name: id
          required: true
          schema: {type: string}
      responses:
        '200': {description: ok}
`

// openAPIRecordedCall 是 mock REST 上游实际收到的一次请求；只记断言需要的字段。
type openAPIRecordedCall struct {
	Method      string
	Path        string
	RawQuery    string
	Body        string
	ContentType string
	TraceHeader string
}

// openAPIRESTMock 用互斥锁保护调用记录：网关与测试 goroutine 并发访问。
type openAPIRESTMock struct {
	mu    sync.Mutex
	calls []openAPIRecordedCall
}

func (m *openAPIRESTMock) callsSnapshot() []openAPIRecordedCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]openAPIRecordedCall(nil), m.calls...)
}

// newOpenAPIRESTMock 起一个进程内 httptest 上游，回显 method/path/query 供 MCP 结果断言。
func newOpenAPIRESTMock(t *testing.T) (string, *openAPIRESTMock) {
	t.Helper()
	mock := &openAPIRESTMock{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read body failed", http.StatusBadRequest)
			return
		}
		mock.mu.Lock()
		mock.calls = append(mock.calls, openAPIRecordedCall{
			Method: r.Method, Path: r.URL.EscapedPath(), RawQuery: r.URL.RawQuery,
			Body: string(body), ContentType: r.Header.Get("Content-Type"),
			TraceHeader: r.Header.Get("X-Trace-Id"),
		})
		mock.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"method":%q,"path":%q,"query":%q}`, r.Method, r.URL.EscapedPath(), r.URL.RawQuery)
	}))
	t.Cleanup(up.Close)
	return up.URL, mock
}

// writeOpenAPIFixtures 写一份 YAML 规格与一份 YAML 清单，返回 (spec 路径, 清单路径, spec root)。
// root 用 0700 临时目录：统一来源校验器要求受信 root 绝对、非符号链接、非 world-writable。
func writeOpenAPIFixtures(t *testing.T, baseURL string) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("failed to chmod the spec root: %v", err)
	}
	specPath := filepath.Join(root, "widgets.yaml")
	if err := os.WriteFile(specPath, []byte(openAPIE2ESpec), 0o600); err != nil {
		t.Fatalf("failed to write the spec fixture: %v", err)
	}
	manifest := fmt.Sprintf(`sources:
  - name: %s
    spec_path: %s
    base_url: %s
    auth_mode: none
    enabled: true
`, openAPIE2EServerName, specPath, baseURL)
	manifestPath := filepath.Join(root, "manifest.yaml")
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatalf("failed to write the manifest fixture: %v", err)
	}
	return specPath, manifestPath, root
}

// openAPIManifestSource 是启动期 YAML 清单与管理面导入 JSON 的同构条目；name 可指定为
// manual 行名，构造同名碰撞的清单条目。
func openAPIManifestSource(name, specPath, baseURL string) map[string]any {
	return map[string]any{
		"name":      name,
		"spec_path": specPath,
		"base_url":  baseURL,
		"auth_mode": "none",
		"enabled":   true,
	}
}

// openAPIServerRow 是 mcp_servers 中本用例关心的字段，供落库与幂等断言。
type openAPIServerRow struct {
	ID        int64
	Name      string
	Prefix    string
	Source    string
	Transport string
	SpecPath  string
	BaseURL   string
	URL       string
	Enabled   bool
}

// openAPIServerRows 直读 mcp_servers 的行快照（不 import internal，按列名取最小字段集）。
func openAPIServerRows(t *testing.T, db *sql.DB) []openAPIServerRow {
	t.Helper()
	rows, err := db.Query(rebind("SELECT id, name, prefix, source, transport, spec_path, base_url, url, enabled " +
		"FROM `mcp_servers` ORDER BY id"))
	if err != nil {
		t.Fatalf("failed to query mcp_servers: %v", err)
	}
	defer rows.Close()
	var out []openAPIServerRow
	for rows.Next() {
		var row openAPIServerRow
		if err := rows.Scan(&row.ID, &row.Name, &row.Prefix, &row.Source, &row.Transport,
			&row.SpecPath, &row.BaseURL, &row.URL, &row.Enabled); err != nil {
			t.Fatalf("failed to scan mcp_servers row: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("failed to iterate mcp_servers rows: %v", err)
	}
	return out
}

func findOpenAPIServerRow(t *testing.T, db *sql.DB, name string) openAPIServerRow {
	t.Helper()
	for _, row := range openAPIServerRows(t, db) {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("mcp_servers has no row named %q: %+v", name, openAPIServerRows(t, db))
	return openAPIServerRow{}
}

// assertServerRowsUnchanged 直读库比对整表行快照，供两处同步幂等与同名碰撞断言复用；
// stage 只用于失败信息，不引入新的抽象层。
func assertServerRowsUnchanged(t *testing.T, db *sql.DB, before []openAPIServerRow, stage string) {
	t.Helper()
	after := openAPIServerRows(t, db)
	if len(after) != len(before) {
		t.Fatalf("%s 后行数变化: %d -> %d", stage, len(before), len(after))
	}
	for i := range before {
		if after[i] != before[i] {
			t.Fatalf("%s 改动了既有行: %+v -> %+v", stage, before[i], after[i])
		}
	}
}

// openAPIGrantCount 统计某台服务器的密钥授权物理行数（含软删行），不再比较双方言
// deleted_at 哨兵字面量：哨兵格式漂移会让谓词恒为 0、让「应为 0」的断言假通过。
// 活跃性由真实 MCP 会话的 tools/list / tools/call 行为探针断言，落库口径仍是直连 SQL。
func openAPIGrantCount(t *testing.T, db *sql.DB, serverID int64) int {
	t.Helper()
	var n int
	if err := db.QueryRow(rebind(
		"SELECT COUNT(*) FROM `api_key_mcp_servers` WHERE mcp_server_id = ?"), serverID,
	).Scan(&n); err != nil {
		t.Fatalf("failed to count key mcp server grants: %v", err)
	}
	return n
}

// createManualOpenAPIServer 经管理面建一条 source=manual 行，断言响应里的 source 只读且为 manual。
func createManualOpenAPIServer(t *testing.T, baseURL, name, upstreamURL string) int64 {
	t.Helper()
	status, body := doRequest(t, http.MethodPost, baseURL+"/admin/mcp/servers", adminToken,
		mustJSON(t, map[string]any{
			"name": name, "description": "manual e2e server", "transport": "http",
			"url": upstreamURL, "auth_mode": "none", "enabled": true,
		}))
	if status != http.StatusCreated {
		t.Fatalf("POST /admin/mcp/servers = %d %s, want 201", status, body)
	}
	var out struct {
		ID     int64  `json:"id"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID == 0 || out.Source != "manual" {
		t.Fatalf("manual 服务器响应异常: %s (err=%v)", body, err)
	}
	return out.ID
}

// openAPIImportResult 是 POST /admin/mcp/servers/import-openapi 的同步计数结果。
type openAPIImportResult struct {
	Created  int      `json:"created"`
	Updated  int      `json:"updated"`
	Disabled int      `json:"disabled"`
	Skipped  int      `json:"skipped"`
	Errors   []string `json:"errors"`
}

// importOpenAPIManifest 经管理面导入端点重跑清单同步，extra 追加额外条目（如同名碰撞条目），
// 返回解码后的计数结果。
func importOpenAPIManifest(t *testing.T, baseURL, specPath, upstreamURL string, extra ...map[string]any) openAPIImportResult {
	t.Helper()
	sources := append([]map[string]any{openAPIManifestSource(openAPIE2EServerName, specPath, upstreamURL)}, extra...)
	var out openAPIImportResult
	status, body := doRequest(t, http.MethodPost, baseURL+"/admin/mcp/servers/import-openapi", adminToken,
		mustJSON(t, map[string]any{"sources": sources}))
	if status != http.StatusOK {
		t.Fatalf("POST /admin/mcp/servers/import-openapi = %d %s, want 200", status, body)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("failed to decode import result: %v (body=%s)", err, body)
	}
	return out
}

// openAPIToolsPreview 是 GET /admin/mcp/servers/{id}/tools 的组工具预览响应。
type openAPIToolsPreview struct {
	Tools []struct {
		Name       string `json:"name"`
		Allowed    bool   `json:"allowed"`
		Operations []struct {
			Name    string `json:"name"`
			Allowed bool   `json:"allowed"`
		} `json:"operations"`
	} `json:"tools"`
	SkippedOperations int `json:"skipped_operations"`
}

// TestE2E_MCPOpenAPIGroupedTools 是启动期清单同步 → 显式授权 → 组工具目录/调用 → 幂等重跑的全链路冒烟。
func TestE2E_MCPOpenAPIGroupedTools(t *testing.T) {
	bin := requireEnv(t, envBinKey)
	dsn := requireEnv(t, envDSNKey)

	upstreamURL, restMock := newOpenAPIRESTMock(t)
	specPath, manifestPath, specRoot := writeOpenAPIFixtures(t, upstreamURL)
	flags := []string{
		"-mcp-openapi-manifest", manifestPath,
		"-mcp-openapi-spec-root", specRoot,
	}

	// 启动期清单同步：actor=system/startup 只建 source=manifest 行，绝不创建密钥级授权。
	gw := startGatewayAt(t, bin, dsn, gatewayPort(t), flags...)
	db := openE2EDB(t, dsn)
	row := findOpenAPIServerRow(t, db, openAPIE2EServerName)
	if row.Source != "manifest" || row.Transport != "openapi" || !row.Enabled ||
		row.SpecPath != specPath || row.BaseURL != upstreamURL || row.Prefix != openAPIE2EServerName {
		t.Fatalf("清单同步落库行不符: %+v", row)
	}
	if got := openAPIGrantCount(t, db, row.ID); got != 0 {
		t.Fatalf("清单同步不应创建密钥级授权行, got %d", got)
	}

	// 手建一条 source=manual 行，作为后续重跑同步的「不覆盖」基准。
	manualID := createManualOpenAPIServer(t, gw.baseURL, openAPIE2EManualName, upstreamURL)
	manualBefore := findOpenAPIServerRow(t, db, openAPIE2EManualName)
	if manualBefore.ID != manualID || manualBefore.Source != "manual" || manualBefore.URL != upstreamURL {
		t.Fatalf("manual 行基准不符: %+v", manualBefore)
	}

	owner := createUser(t, gw.baseURL, "mcp-openapi-owner", 0)
	key := createKey(t, gw.baseURL, map[string]any{
		"name": "mcp-openapi-key", "user_id": owner.ID,
	})

	// 未显式授权时目录为空：证明「注册即可用」不成立。
	session := connectMCPClient(t, gw.baseURL+"/mcp", key.Token)
	t.Cleanup(func() { _ = session.Close() })
	ctx := context.Background()
	empty, err := session.ListTools(rpcContext(t, ctx), nil)
	if err != nil {
		t.Fatalf("tools/list (未授权) failed: %v", err)
	}
	if len(empty.Tools) != 0 {
		t.Fatalf("未授权密钥的 tools/list = %+v, want 空目录", empty.Tools)
	}

	// 显式密钥授权：只放行组内 create_widget 这一个 operation。
	grantMCPServers(t, gw.baseURL, key.ID, []map[string]any{
		{"server_id": row.ID, "allowed_tools": []string{openAPIE2EGroupName + ":" + openAPIE2ECreateOp}},
	})

	// 管理面预览：组工具 + operation 清单 + allowed 标记 + 跳过数。
	status, body := doRequest(t, http.MethodGet,
		fmt.Sprintf("%s/admin/mcp/servers/%d/tools", gw.baseURL, row.ID), adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /admin/mcp/servers/%d/tools = %d %s, want 200", row.ID, status, body)
	}
	var preview openAPIToolsPreview
	if err := json.Unmarshal(body, &preview); err != nil {
		t.Fatalf("failed to decode tools preview: %v (body=%s)", err, body)
	}
	if len(preview.Tools) != 1 || preview.Tools[0].Name != openAPIE2EGroupName {
		t.Fatalf("组工具预览 = %+v, want 单个 %q 组工具", preview.Tools, openAPIE2EGroupName)
	}
	if len(preview.Tools[0].Operations) != 3 || preview.SkippedOperations != 0 {
		t.Fatalf("operation 清单/跳过数不符: %+v", preview)
	}
	if !preview.Tools[0].Allowed {
		t.Errorf("服务器级未设白/黑名单时组工具应标 allowed=true: %+v", preview.Tools[0])
	}
	for _, op := range preview.Tools[0].Operations {
		if !op.Allowed {
			t.Errorf("管理面预览的 operation %q 未标 allowed（预览不按密钥裁剪）", op.Name)
		}
	}

	// 断言 1：tools/list 只返回少量组工具，且 operation 枚举按密钥授权裁剪。
	tools, err := session.ListTools(rpcContext(t, ctx), nil)
	if err != nil {
		t.Fatalf("tools/list failed: %v", err)
	}
	groupToolName := openAPIE2EServerName + "-" + openAPIE2EGroupName
	if len(tools.Tools) == 0 || len(tools.Tools) >= openAPIE2EMaxOperations {
		t.Fatalf("tools/list 返回 %d 个工具, want 少量组工具（远少于 %d 个操作）", len(tools.Tools), openAPIE2EMaxOperations)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != groupToolName {
		t.Fatalf("tools/list = %+v, want exactly [%s]", tools.Tools, groupToolName)
	}
	var schema struct {
		Properties struct {
			Operation struct {
				Enum []string `json:"enum"`
			} `json:"operation"`
			Arguments struct {
				Properties map[string]any `json:"properties"`
			} `json:"arguments"`
		} `json:"properties"`
	}
	rawSchema, err := json.Marshal(tools.Tools[0].InputSchema)
	if err != nil {
		t.Fatalf("failed to marshal inputSchema: %v", err)
	}
	if err := json.Unmarshal(rawSchema, &schema); err != nil {
		t.Fatalf("failed to decode inputSchema: %v (raw=%s)", err, rawSchema)
	}
	if len(schema.Properties.Operation.Enum) != 1 || schema.Properties.Operation.Enum[0] != openAPIE2ECreateOp {
		t.Errorf("operation 枚举未按密钥授权裁剪: %+v, want [%s]", schema.Properties.Operation.Enum, openAPIE2ECreateOp)
	}
	for _, ns := range []string{"path", "query", "header", "body"} {
		if _, ok := schema.Properties.Arguments.Properties[ns]; !ok {
			t.Errorf("组工具 schema 缺命名空间 %q: %s", ns, rawSchema)
		}
	}

	// 断言 2：tools/call 把 operation + 命名空间 arguments 还原成真实 REST 请求。
	result, err := session.CallTool(rpcContext(t, ctx), &sdkmcp.CallToolParams{
		Name: groupToolName,
		Arguments: map[string]any{
			"operation": openAPIE2ECreateOp,
			"arguments": map[string]any{
				"path":   map[string]any{"tenant": "acme"},
				"query":  map[string]any{"dry_run": false},
				"header": map[string]any{"X-Trace-Id": "e2e-trace-42"},
				"body":   map[string]any{"name": "gizmo", "count": 3},
			},
		},
	})
	if err != nil {
		t.Fatalf("tools/call %s/%s failed: %v", groupToolName, openAPIE2ECreateOp, err)
	}
	if len(result.Content) == 0 {
		t.Fatalf("tools/call %s/%s returned no content", groupToolName, openAPIE2ECreateOp)
	}
	text, ok := result.Content[0].(*sdkmcp.TextContent)
	if !ok {
		t.Fatalf("tools/call content 不是 TextContent: %+v", result.Content[0])
	}
	var echoed struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Query  string `json:"query"`
	}
	if err := json.Unmarshal([]byte(text.Text), &echoed); err != nil {
		t.Fatalf("tools/call 回显不是 JSON: %q (err=%v)", text.Text, err)
	}
	if echoed.Method != http.MethodPost || echoed.Path != "/widgets/acme" || echoed.Query != "dry_run=false" {
		t.Errorf("tools/call 还原的 REST 请求不符: %+v", echoed)
	}
	calls := restMock.callsSnapshot()
	if len(calls) != 1 {
		t.Fatalf("mock REST 上游收到 %d 次请求, want 1: %+v", len(calls), calls)
	}
	call := calls[0]
	if call.Method != http.MethodPost || call.Path != "/widgets/acme" || call.RawQuery != "dry_run=false" {
		t.Errorf("mock 上游请求 method/path/query 不符: %+v", call)
	}
	if call.TraceHeader != "e2e-trace-42" || call.ContentType != "application/json" {
		t.Errorf("mock 上游 header 不符: %+v", call)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(call.Body), &sent); err != nil {
		t.Fatalf("mock 上游 body 不是 JSON: %q (err=%v)", call.Body, err)
	}
	if sent["name"] != "gizmo" || sent["count"] != float64(3) {
		t.Errorf("mock 上游 body 不符: %+v, want name=gizmo count=3", sent)
	}
	audit := waitMCPAuditRow(t, db, groupToolName+"/"+openAPIE2ECreateOp, "")
	if audit.IsError != 0 || audit.ErrorKind != "" {
		t.Errorf("成功调用的审计行不应带错: is_error=%d error_kind=%q", audit.IsError, audit.ErrorKind)
	}
	if audit.ToolName != openAPIE2EGroupName || audit.NamespacedToolName != groupToolName+"/"+openAPIE2ECreateOp ||
		audit.ServerName != openAPIE2EServerName || audit.ServerID != row.ID || audit.APIKeyID != key.ID {
		t.Errorf("成功调用的审计行身份/工具名不符: %+v", audit)
	}

	// 断言 3：组内未授权 operation 在调用期复核为 forbidden，且审计能定位 operation。
	_, err = session.CallTool(rpcContext(t, ctx), &sdkmcp.CallToolParams{
		Name: groupToolName,
		Arguments: map[string]any{
			"operation": openAPIE2EListOp,
			"arguments": map[string]any{"path": map[string]any{"tenant": "acme"}},
		},
	})
	assertMCPRPCError(t, "组内未授权 operation", err, jsonrpc.CodeInvalidParams,
		"tool '"+groupToolName+"' is not available to this key")
	denied := waitMCPAuditRow(t, db, groupToolName+"/"+openAPIE2EListOp, "forbidden")
	if denied.ToolName != openAPIE2EGroupName || denied.APIKeyID != key.ID || denied.ServerID != row.ID {
		t.Errorf("forbidden 审计行身份/工具名不符: %+v", denied)
	}
	if got := len(restMock.callsSnapshot()); got != 1 {
		t.Errorf("未授权 operation 不应触达上游, mock 上游共 %d 次调用", got)
	}

	// 断言 4：管理面重跑同步幂等，且 source=manual 行不被覆盖。
	before := openAPIServerRows(t, db)
	for i := 1; i <= 2; i++ {
		out := importOpenAPIManifest(t, gw.baseURL, specPath, upstreamURL)
		if out.Created != 0 || out.Updated != 0 || out.Disabled != 0 || out.Skipped != 0 || len(out.Errors) != 0 {
			t.Fatalf("第 %d 次重跑同步应无变更, got %+v", i, out)
		}
		assertServerRowsUnchanged(t, db, before, fmt.Sprintf("第 %d 次重跑同步", i))
	}
	manualAfter := findOpenAPIServerRow(t, db, openAPIE2EManualName)
	if manualAfter != manualBefore {
		t.Fatalf("source=manual 行被同步覆盖: %+v -> %+v", manualBefore, manualAfter)
	}
	// admin actor 的重跑同步不触发启动期授权清理，显式授权行应保留。
	if got := openAPIGrantCount(t, db, row.ID); got != 1 {
		t.Fatalf("重跑同步应保持显式密钥授权行数, got %d want 1", got)
	}
	// 行为探针：重跑同步后真实 MCP 会话仍看得到组工具，证明授权未被静默软删；
	// 只查库计数无法区分活跃行与软删行，会话可见面才是生产口径。
	resynced, err := session.ListTools(rpcContext(t, ctx), nil)
	if err != nil {
		t.Fatalf("重跑同步后 tools/list failed: %v", err)
	}
	if len(resynced.Tools) != 1 || resynced.Tools[0].Name != groupToolName {
		t.Fatalf("重跑同步后组工具目录退化: %+v, want [%s]", resynced.Tools, groupToolName)
	}

	// 同名碰撞负例：清单条目与 source=manual 行同名，同步必须跳过并报错，绝不复用 ID 覆盖。
	conflict := importOpenAPIManifest(t, gw.baseURL, specPath, upstreamURL,
		openAPIManifestSource(openAPIE2EManualName, specPath, upstreamURL))
	if conflict.Created != 0 || conflict.Updated != 0 || conflict.Disabled != 0 ||
		conflict.Skipped != 1 || len(conflict.Errors) != 1 {
		t.Fatalf("同名碰撞应只跳过 1 条并报错、不落任何行变更, got %+v", conflict)
	}
	if !strings.Contains(conflict.Errors[0], openAPIE2EManualName) ||
		!strings.Contains(conflict.Errors[0], "name is owned by a manual server") {
		t.Errorf("同名碰撞错误文案不符: %q", conflict.Errors[0])
	}
	assertServerRowsUnchanged(t, db, before, "同名碰撞同步")
	if manualConflict := findOpenAPIServerRow(t, db, openAPIE2EManualName); manualConflict != manualBefore {
		t.Fatalf("同名碰撞覆盖了 source=manual 行或复用了它的 ID: %+v -> %+v", manualBefore, manualConflict)
	}
	if got := openAPIGrantCount(t, db, row.ID); got != 1 {
		t.Fatalf("同名碰撞不应改动显式密钥授权行数, got %d want 1", got)
	}

	// 用同一份启动清单再起一次网关：启动期同步同样幂等，并按 fail-closed 口径清理旧授权行。
	gw.stop()
	gw2 := startGatewayAt(t, bin, dsn, gatewayPort(t), flags...)
	assertServerRowsUnchanged(t, db, before, "启动期重跑同步")
	// 启动期授权清理断言：重启后用同一密钥新建真实 MCP 会话，目录必须为空且调用被 forbidden；
	// 查库计数与预览松匹配都不足以证明该密钥已 fail-closed。
	restarted := connectMCPClient(t, gw2.baseURL+"/mcp", key.Token)
	t.Cleanup(func() { _ = restarted.Close() })
	catalog, err := restarted.ListTools(rpcContext(t, ctx), nil)
	if err != nil {
		t.Fatalf("重启后 tools/list failed: %v", err)
	}
	if len(catalog.Tools) != 0 {
		t.Fatalf("启动期授权清理未生效, 重启后 tools/list = %+v, want 空目录", catalog.Tools)
	}
	_, err = restarted.CallTool(rpcContext(t, ctx), &sdkmcp.CallToolParams{
		Name: groupToolName,
		Arguments: map[string]any{
			"operation": openAPIE2ECreateOp,
			"arguments": map[string]any{
				"path": map[string]any{"tenant": "acme"},
				"body": map[string]any{"name": "gizmo", "count": 3},
			},
		},
	})
	assertMCPRPCError(t, "重启后 fail-closed 调用", err, jsonrpc.CodeInvalidParams,
		"tool '"+groupToolName+"' is not available to this key")
	if got := len(restMock.callsSnapshot()); got != 1 {
		t.Errorf("重启后 forbidden 调用不应触达上游, mock 上游共 %d 次调用", got)
	}
	// 重启后 spec 快照仍在：管理面预览不应退化成空目录。
	status, body = doRequest(t, http.MethodGet,
		fmt.Sprintf("%s/admin/mcp/servers/%d/tools", gw2.baseURL, row.ID), adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("重启后 GET /admin/mcp/servers/%d/tools = %d %s, want 200", row.ID, status, body)
	}
	var restartedPreview openAPIToolsPreview
	if err := json.Unmarshal(body, &restartedPreview); err != nil {
		t.Fatalf("failed to decode restarted tools preview: %v (body=%s)", err, body)
	}
	if len(restartedPreview.Tools) != 1 || restartedPreview.Tools[0].Name != openAPIE2EGroupName ||
		len(restartedPreview.Tools[0].Operations) != 3 {
		t.Fatalf("重启后组工具预览丢失: %+v", restartedPreview)
	}
}
