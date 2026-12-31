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

// MCP 服务器管理面：CRUD、连通性探测与完整工具目录。
// handler 只做编解码与查询参数处理，持久化走 model，上游连接与目录走 mcp.Gateway 导出方法。

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/tencentcloud/aigate/internal/dto"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/mcp"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/queryparams"
)

// 创建时的缺省值与列默认值一致。
const (
	mcpDefaultTransport      = "http"
	mcpDefaultAuthMode       = "none"
	mcpDefaultTimeoutSeconds = 60
)

// handleListMCPServers 实现 `GET /admin/mcp/servers`（enabled 过滤与关键字在 HTTP 层处理）。
func handleListMCPServers(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		enabledOnly, wantDisabled, err := mcpEnabledFilter(r)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		rows, err := store.ListMCPServers(r.Context(), enabledOnly)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		keyword := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("keyword")))
		out := make([]dto.MCPServerResponse, 0, len(rows))
		for i := range rows {
			if wantDisabled && rows[i].Enabled {
				continue
			}
			if keyword != "" && !strings.Contains(strings.ToLower(
				rows[i].Name+" "+rows[i].Alias+" "+rows[i].Prefix+" "+rows[i].Description), keyword) {
				continue
			}
			resp, err := dto.NewMCPServerResponse(&rows[i])
			if err != nil {
				writeInternalError(w, err)
				return
			}
			out = append(out, resp)
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"mcp_servers": out})
	}
}

// mcpEnabledFilter 解析 enabled 查询参数：true 走数据层的 enabledOnly，false 在本层过滤停用行。
func mcpEnabledFilter(r *http.Request) (enabledOnly, wantDisabled bool, err error) {
	raw := r.URL.Query().Get("enabled")
	if raw == "" {
		return false, false, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, false, errors.New("enabled must be true or false")
	}
	return value, !value, nil
}

// handleCreateMCPServer 实现 `POST /admin/mcp/servers`；写后立即重载注册表。
func handleCreateMCPServer(store *model.Store, gw *mcp.Gateway) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req dto.MCPServerInput
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		srv, err := mcpServerFromInput(&req)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		// openapi 型保存前经统一来源校验器实读并解析 spec；错误链可能含路径或 spec 内容，
		// 因此只回固定英文文案，不交给 writeInternalError 的 logger。
		var spec *mcp.OpenAPISpec
		if srv.Transport == "openapi" && strings.TrimSpace(srv.SpecPath) != "" {
			spec, err = loadMCPSpec(r.Context(), gw, srv.SpecPath)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "openapi spec is unavailable or invalid")
				return
			}
		}
		if err := store.CreateMCPServer(r.Context(), srv); err != nil {
			writeMCPMutationError(w, err)
			return
		}
		setAudit(r, auditActionCreate, auditResourceMCPServer, srv.ID, srv.Name,
			mcpServerCreateAuditChanges(srv)...)
		// enabled 带 default 标签，显式 false 在 INSERT 时会被 GORM 跳过，创建后补一次定向更新。
		if req.Enabled != nil && !*req.Enabled {
			updated, err := store.UpdateMCPServer(r.Context(), srv.ID, map[string]any{"enabled": false})
			if err != nil {
				writeMCPMutationError(w, err)
				return
			}
			srv = updated
			setAudit(r, auditActionCreate, auditResourceMCPServer, srv.ID, srv.Name,
				mcpServerCreateAuditChanges(srv)...)
		}
		if spec != nil {
			gw.SetSpecSnapshot(srv.ID, spec)
		}
		if err := reloadMCPRegistry(r.Context(), gw); err != nil {
			writeInternalError(w, err)
			return
		}
		writeMCPServerResponse(w, http.StatusCreated, srv)
	}
}

// handleGetMCPServer 实现 `GET /admin/mcp/servers/{id}`。
func handleGetMCPServer(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid mcp server id")
			return
		}
		srv, err := store.GetMCPServer(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "mcp server")
			return
		}
		writeMCPServerResponse(w, http.StatusOK, srv)
	}
}

// handleUpdateMCPServer 实现 `PUT /admin/mcp/servers/{id}`（局部更新）。
func handleUpdateMCPServer(store *model.Store, gw *mcp.Gateway) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid mcp server id")
			return
		}
		var req dto.MCPServerInput
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		before, err := store.GetMCPServer(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "mcp server")
			return
		}
		fields, err := mcpInputFields(&req)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		// 内置行只允许改工具白黑名单与启停：身份/连接/规格字段一律只读，
		// 判定按请求实际出现的字段，即使值与现值相同也拒绝。
		if before.Source == model.MCPSourceBuiltin {
			for key := range fields {
				switch key {
				case "tool_allowlist", "tool_denylist", "enabled":
				default:
					httpx.WriteError(w, http.StatusBadRequest, "built-in MCP server fields are read-only")
					return
				}
			}
			// 内置行的目录来自进程内置 spec，与作用域快照无关：不走 loadMCPSpec、
			// 不比对 spec hash、不重绑密钥授权，只定向更新允许字段后写审计并重载注册表。
			if len(fields) == 0 {
				writeMCPServerResponse(w, http.StatusOK, before)
				return
			}
			srv, err := store.UpdateMCPServer(r.Context(), id, fields)
			if err != nil {
				writeMCPMutationError(w, err)
				return
			}
			changes := mcpServerUpdateAuditChanges(before, srv, fields)
			setAudit(r, auditActionUpdate, auditResourceMCPServer, srv.ID, srv.Name, changes...)
			if err := reloadMCPRegistry(r.Context(), gw); err != nil {
				writeInternalError(w, err)
				return
			}
			writeMCPServerResponse(w, http.StatusOK, srv)
			return
		}
		// 局部更新按合并后的 transport / spec_path 重读来源用于 hash 比对，保证 PUT
		// 不会绕过统一校验器；只有二者实际变化时才把来源失败升级为 400，无关字段更新
		// 不被 spec URL 临时不可用阻塞。
		transport, specPath := before.Transport, before.SpecPath
		if req.Transport != nil {
			transport = *req.Transport
		}
		if req.SpecPath != nil {
			specPath = *req.SpecPath
		}
		sourceChanged := (req.Transport != nil && *req.Transport != before.Transport) ||
			(req.SpecPath != nil && *req.SpecPath != before.SpecPath)
		var spec *mcp.OpenAPISpec
		if transport == "openapi" && strings.TrimSpace(specPath) != "" {
			spec, err = loadMCPSpec(r.Context(), gw, specPath)
			if err != nil {
				// 错误链可能含完整路径 / query / 凭据，只记封闭分类的结构化字段。
				logger.Warn("openapi 规格来源校验失败", "server_id", id,
					"error_kind", mcpSpecErrorKind(err), "source_changed", sourceChanged)
				if sourceChanged {
					httpx.WriteError(w, http.StatusBadRequest, "openapi spec is unavailable or invalid")
					return
				}
				// 来源临时不可用：沿用进程内快照，不误撤密钥授权、不清空可用目录。
				if gw != nil {
					spec = gw.SpecSnapshot(id)
				}
			}
		}
		// openapi 行的组名与 operation 标识绑定 spec 内容哈希：spec_path 变化、快照内容
		// 变化或进程内无旧快照可比对时，同事务删除该行的密钥授权，避免旧授权随新 spec 扩大。
		// 既有 http|sse 上游的 PUT 行为不变。
		rebind := false
		if transport == "openapi" {
			previous := gw.SpecSnapshot(id)
			rebind = before.SpecPath != specPath || previous == nil ||
				spec == nil || previous.Hash != spec.Hash
		}
		var srv *model.MCPServer
		if rebind {
			srv, err = store.UpdateMCPServerAndRebindGrants(r.Context(), id, fields)
		} else {
			srv, err = store.UpdateMCPServer(r.Context(), id, fields)
		}
		if err != nil {
			writeMCPMutationError(w, err)
			return
		}
		gw.SetSpecSnapshot(srv.ID, spec)
		changes := mcpServerUpdateAuditChanges(before, srv, fields)
		if rebind {
			changes = append(changes, auditChange{Field: "key_grants", Before: "granted", After: "revoked"})
		}
		setAudit(r, auditActionUpdate, auditResourceMCPServer, srv.ID, srv.Name, changes...)
		if err := reloadMCPRegistry(r.Context(), gw); err != nil {
			writeInternalError(w, err)
			return
		}
		writeMCPServerResponse(w, http.StatusOK, srv)
	}
}

// handleDeleteMCPServer 实现 `DELETE /admin/mcp/servers/{id}`；写后立即重载注册表。
func handleDeleteMCPServer(store *model.Store, gw *mcp.Gateway) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid mcp server id")
			return
		}
		target, err := store.GetMCPServer(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "mcp server")
			return
		}
		// 内置记录不可删除：在写库前直接回 400，避免把存储层校验错误落到 500，
		// 也不写删除审计、不动密钥授权。
		if target.Source == model.MCPSourceBuiltin {
			httpx.WriteError(w, http.StatusBadRequest, "built-in MCP server cannot be deleted")
			return
		}
		if err := store.DeleteMCPServer(r.Context(), id); err != nil {
			writeInternalError(w, err)
			return
		}
		setAudit(r, auditActionDelete, auditResourceMCPServer, target.ID, target.Name)
		if err := reloadMCPRegistry(r.Context(), gw); err != nil {
			writeInternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// mcpManifestImportRequest 是导入端点的唯一请求形态：sources 必须显式给出（指针区分
// 缺失/null 与显式空数组），path 出现即拒绝。管理面不读磁盘清单，也不获得任意文件读取能力。
type mcpManifestImportRequest struct {
	Sources *[]mcp.ManifestSource `json:"sources"`
	Path    json.RawMessage       `json:"path"`
}

// mcpImportResult 是同步结果的对外表示；errors 至少是空数组而非 null。
type mcpImportResult struct {
	Created                 int                           `json:"created"`
	Updated                 int                           `json:"updated"`
	Disabled                int                           `json:"disabled"`
	Skipped                 int                           `json:"skipped"`
	Errors                  []string                      `json:"errors"`
	SkippedOperationSummary []mcp.SkippedOperationSummary `json:"skipped_operation_summary"`
}

// handleImportOpenAPIManifest 实现 `POST /admin/mcp/servers/import-openapi`。
// 请求体只收 httpx.DecodeJSON（JSON、1 MiB 上限）；清单条目的统一来源校验、spec 解析、
// 落库字段级边界、注册表重载与逐行配置审计由 mcp.Gateway.SyncManifest 承担。
func handleImportOpenAPIManifest(gw *mcp.Gateway) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req mcpManifestImportRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(req.Path) > 0 {
			httpx.WriteError(w, http.StatusBadRequest, "manifest path is not supported; provide inline sources")
			return
		}
		// 缺失或 null 不得落到 SyncManifest(nil) —— 那会停用全部 manifest 行；
		// 显式 {"sources":[]} 才是有意识的「清空清单」收敛操作。
		if req.Sources == nil {
			httpx.WriteError(w, http.StatusBadRequest, "sources is required")
			return
		}
		// 未装配 SpecSource 时 SyncManifest 回落到 URL-only 严格默认（本地 spec_path 全拒），
		// 不把进程配置缺失当成放行；admin actor 绝不使用启动同步的授权清理语义。
		result, err := gw.SyncManifest(r.Context(), *req.Sources, "admin")
		if err != nil {
			writeInternalError(w, fmt.Errorf("sync openapi manifest: %w", err))
			return
		}
		if err := reloadMCPRegistry(r.Context(), gw); err != nil {
			writeInternalError(w, err)
			return
		}
		out := mcpImportResult{
			Created: result.Created, Updated: result.Updated, Disabled: result.Disabled,
			Skipped: result.Skipped, Errors: result.Errors,
			SkippedOperationSummary: result.SkippedOperationSummary,
		}
		if out.Errors == nil {
			out.Errors = []string{}
		}
		if out.SkippedOperationSummary == nil {
			out.SkippedOperationSummary = []mcp.SkippedOperationSummary{}
		}
		setAudit(r, auditActionImport, auditResourceImport, 0, "openapi-manifest",
			mcpImportAuditChanges(*req.Sources, out)...)
		httpx.WriteJSON(w, http.StatusOK, out)
	}
}

// mcpImportAuditChanges 写字段级配置审计：计数与逐条来源字段。
// spec_path / base_url 的 query 与凭据由 sanitizeAuditChanges 的敏感字段表和脱敏器处理。
func mcpImportAuditChanges(sources []mcp.ManifestSource, result mcpImportResult) []auditChange {
	changes := []auditChange{
		{Field: "created", After: result.Created},
		{Field: "updated", After: result.Updated},
		{Field: "disabled", After: result.Disabled},
		{Field: "skipped", After: result.Skipped},
		{Field: "errors", After: len(result.Errors)},
	}
	for _, item := range sources {
		changes = append(changes,
			auditChange{Field: "name", After: item.Name},
			auditChange{Field: "spec_path", After: item.SpecPath},
			auditChange{Field: "base_url", After: item.BaseURL},
			auditChange{Field: "auth_mode", After: item.AuthMode},
			auditChange{Field: "credential_id", After: item.CredentialID},
			auditChange{Field: "enabled", After: item.Enabled},
		)
	}
	return changes
}

// loadMCPSpec 经统一来源校验器的单一入口读取并解析 spec_path；未装配 SpecSource 时
// ReadAndParseSpec 回落到 URL-only 严格默认（本地路径全拒、私网/回环默认拒），
// fail-closed 不放宽策略。
func loadMCPSpec(ctx context.Context, gw *mcp.Gateway, specPath string) (*mcp.OpenAPISpec, error) {
	if gw == nil {
		return nil, errors.New("mcp gateway is unavailable")
	}
	return mcp.ReadAndParseSpec(ctx, gw.SpecSource(), specPath)
}

// mcpSpecErrorKind 把来源读取 / 解析失败折叠成封闭的结构化分类；错误链可能含
// spec 完整路径、query 或凭据，因此日志只记分类，绝不记错误链原文。
func mcpSpecErrorKind(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "timeout"
	default:
		return "spec_unavailable_or_invalid"
	}
}

// handleTestMCPServerForm 实现 `POST /admin/mcp/servers/test`：探测未保存的表单。
func handleTestMCPServerForm(gw *mcp.Gateway) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req dto.MCPServerInput
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		row, err := mcpServerFromInput(&req)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		testMCPUpstream(w, r, gw, nil, row)
	}
}

// handleTestMCPServer 实现 `POST /admin/mcp/servers/{id}/test`：探测已保存的服务器。
func handleTestMCPServer(store *model.Store, gw *mcp.Gateway) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid mcp server id")
			return
		}
		row, err := store.GetMCPServer(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "mcp server")
			return
		}
		testMCPUpstream(w, r, gw, store, row)
	}
}

// testMCPUpstream 沿用 connectivity.go 的口径：探测结果一律 200 + ok，
// 只有凭据解析失败（服务端配置问题）走统一错误体 500。
// store 为 nil 表示未保存的表单（不写健康缓存），非 nil 时在写出响应前尽力写回。
func testMCPUpstream(w http.ResponseWriter, r *http.Request, gw *mcp.Gateway, store *model.Store, row *model.MCPServer) {
	srv, err := mcp.ServerFromModel(row)
	if err != nil {
		recordMCPProbe(r.Context(), store, row, model.MCPProbeStatus{
			ProbedAt:  time.Now().UTC(),
			OK:        false,
			ErrorKind: "invalid_config",
		})
		writeMCPUpstreamFailure(w, row, "invalid_config")
		return
	}
	result, err := gw.ProbeUpstream(r.Context(), srv)
	if err != nil {
		outcome := mcp.ClassifyUpstreamError(err)
		recordMCPProbe(r.Context(), store, row, model.MCPProbeStatus{
			ProbedAt:  time.Now().UTC(),
			OK:        false,
			ErrorKind: outcome,
		})
		writeMCPUpstreamFailure(w, row, outcome)
		return
	}
	ok := result.ErrorKind == "" && result.Message == ""
	probe := model.MCPProbeStatus{
		ProbedAt:  time.Now().UTC(),
		OK:        ok,
		LatencyMS: result.LatencyMS,
		ErrorKind: result.ErrorKind,
	}
	if ok {
		probe.ToolCount = result.ToolCount
	}
	recordMCPProbe(r.Context(), store, row, probe)
	httpx.WriteJSON(w, http.StatusOK, toMCPConnectionTest(result))
}

// recordMCPProbe 把已保存服务器的探测结果尽力写回健康缓存；未保存表单（store == nil）不写。
// 写缓存失败只记结构化字段（不含凭据 / URL / 响应体），忽略写回条件，不改变探测响应。
func recordMCPProbe(ctx context.Context, store *model.Store, row *model.MCPServer, probe model.MCPProbeStatus) {
	if store == nil {
		return
	}
	if _, err := store.UpdateMCPServerProbe(ctx, row.ID, row, probe); err != nil {
		logger.Error("mcp probe cache update failed", "server_id", row.ID, "error", err)
	}
}

// writeMCPUpstreamFailure 以统一 500 响应上游/凭据类失败，只记归类后的结构化字段。
// 原始 err 链可能含上游 URL、query token、凭据明文与响应体（见 catalog.go 的 catalogFailure），
// 因此绝不把它交给 writeInternalError 的 logger；%w 传播只留在 mcp 包内部。
func writeMCPUpstreamFailure(w http.ResponseWriter, row *model.MCPServer, outcome string) {
	logger.Error("mcp 管理面上游失败", "server_id", row.ID, "server_name", row.Name,
		"credential_id", row.CredentialID, "outcome", outcome)
	httpx.WriteError(w, http.StatusInternalServerError, "internal server error")
}

// toMCPConnectionTest 把探测结果映射成对外结构；失败时 tools_preview 为空数组（不是 null）。
func toMCPConnectionTest(result mcp.ProbeResult) dto.MCPConnectionTest {
	preview := make([]dto.MCPToolPreview, 0, len(result.Tools))
	for _, tool := range result.Tools {
		preview = append(preview, dto.MCPToolPreview{Name: tool.Name, Description: tool.Description})
	}
	return dto.MCPConnectionTest{
		OK:            result.ErrorKind == "" && result.Message == "",
		LatencyMS:     result.LatencyMS,
		ServerName:    result.ServerName,
		ServerVersion: result.ServerVersion,
		ToolCount:     result.ToolCount,
		ToolsPreview:  preview,
		ErrorKind:     result.ErrorKind,
		Message:       result.Message,
	}
}

// handleMCPServerTools 实现 `GET /admin/mcp/servers/{id}/tools`：完整目录并标 allowed。
func handleMCPServerTools(store *model.Store, gw *mcp.Gateway) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid mcp server id")
			return
		}
		row, err := store.GetMCPServer(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "mcp server")
			return
		}
		srv, err := mcp.ServerFromModel(row)
		if err != nil {
			writeMCPUpstreamFailure(w, row, "invalid_config")
			return
		}
		if srv.Transport == "openapi" {
			writeOpenAPIToolsPreview(w, gw, row, srv)
			return
		}
		catalog, err := gw.ToolCatalog(r.Context(), srv)
		if err != nil {
			writeMCPUpstreamFailure(w, row, mcp.ClassifyUpstreamError(err))
			return
		}
		out := make([]dto.MCPTool, 0, len(catalog))
		for _, tool := range catalog {
			out = append(out, dto.MCPTool{
				Name: tool.Name, Description: tool.Description, Allowed: tool.Allowed,
			})
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"tools": out})
	}
}

// mcpGroupOperation 是组工具预览里的一条 operation；与 tools/list 的授权集合同源。
type mcpGroupOperation struct {
	Name    string `json:"name"`
	Allowed bool   `json:"allowed"`
}

// mcpGroupTool 是 openapi 型的组工具预览项；Operations 是全量 operation 清单 + 逐项 allowed 标记。
type mcpGroupTool struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Allowed     bool                `json:"allowed"`
	Operations  []mcpGroupOperation `json:"operations"`
}

// writeOpenAPIToolsPreview 只读进程内 spec 快照生成组工具预览，不做网络 I/O、不做端口扫描。
// 与既有完整目录口径一致，列出**未经授权裁剪**的全量组与 operation，再用
// AllowedOperations 这个标记函数逐项标 allowed；被整组拒绝的组也出现且标 false。
// 跳过数由 spec.Skipped 派生（没有落计数列）；目录生成失败沿用封闭 outcome 归类。
func writeOpenAPIToolsPreview(w http.ResponseWriter, gw *mcp.Gateway, row *model.MCPServer, srv *mcp.Server) {
	spec := gw.SpecSnapshot(row.ID)
	if spec == nil {
		httpx.WriteJSON(w, http.StatusOK, previewResponse([]mcpGroupTool{}, nil, srv))
		return
	}
	groups, err := mcp.PreviewGroups(srv, spec)
	if err != nil {
		writeMCPUpstreamFailure(w, row, mcp.ClassifyUpstreamError(err))
		return
	}
	out := make([]mcpGroupTool, 0, len(groups))
	for _, group := range groups {
		allowed := mcp.AllowedOperations(group.Name, group.OperationIDs, srv, nil)
		granted := make(map[string]bool, len(allowed))
		for _, id := range allowed {
			granted[id] = true
		}
		ops := make([]mcpGroupOperation, 0, len(group.OperationIDs))
		for _, id := range group.OperationIDs {
			ops = append(ops, mcpGroupOperation{Name: id, Allowed: granted[id]})
		}
		out = append(out, mcpGroupTool{
			Name: group.Name, Description: group.Tool.Description,
			Allowed: len(allowed) > 0, Operations: ops,
		})
	}
	httpx.WriteJSON(w, http.StatusOK, previewResponse(out, spec, srv))
}

// previewResponse 组装 openapi 型 /tools 预览：组工具、跳过数与按 reason 聚合的跳过摘要，
// 以及只供参考的 derived_base_url 与由 base_url + spec 首个可调用 operation path 拼出的 example_url。
func previewResponse(tools []mcpGroupTool, spec *mcp.OpenAPISpec, srv *mcp.Server) map[string]any {
	// 无快照时不把 base_url 回显成伪示例：derived/example 一律空串。
	baseURL := ""
	if spec != nil {
		baseURL = srv.BaseURL
		if baseURL == "" {
			baseURL = srv.URL
		}
	}
	return map[string]any{
		"tools":                     tools,
		"skipped_operations":        skippedOperationCount(spec),
		"skipped_operation_summary": mcp.SpecSkippedOperationSummary(spec),
		"derived_base_url":          mcp.PreviewDerivedBaseURL(spec),
		"example_url":               mcp.PreviewExampleURL(spec, baseURL),
	}
}

func skippedOperationCount(spec *mcp.OpenAPISpec) int {
	if spec == nil {
		return 0
	}
	return len(spec.Skipped)
}

// handleGetMCPServerSummary 实现 `GET /admin/mcp/servers/{id}/summary`：
// 最近一次探测健康缓存、区间调用汇总与当前有效密钥授权；只读，不触发上游探测。
func handleGetMCPServerSummary(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid mcp server id")
			return
		}
		start, end, err := queryparams.ParseTimeRange(r)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		row, err := store.GetMCPServer(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "mcp server")
			return
		}
		calls, err := store.SummarizeMCPToolCalls(r.Context(), model.MCPCallSummaryFilter{
			ServerID: id,
			Start:    start,
			End:      end,
		})
		if err != nil {
			writeInternalError(w, err)
			return
		}
		auths, err := store.ListMCPKeyAuthorizations(r.Context(), id)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, dto.NewMCPServerSummaryResponse(row, calls, auths))
	}
}

// mcpServerFromInput 按缺省值构造实体（创建与未保存表单探测共用）。
func mcpServerFromInput(req *dto.MCPServerInput) (*model.MCPServer, error) {
	srv := &model.MCPServer{
		Transport:      mcpDefaultTransport,
		AuthMode:       mcpDefaultAuthMode,
		CustomHeaders:  "{}",
		ToolAllowlist:  "[]",
		ToolDenylist:   "[]",
		TimeoutSeconds: mcpDefaultTimeoutSeconds,
		Enabled:        true,
	}
	if req.Name != nil {
		srv.Name = *req.Name
	}
	if req.Alias != nil {
		srv.Alias = *req.Alias
	}
	if req.Description != nil {
		srv.Description = *req.Description
	}
	if req.Transport != nil {
		srv.Transport = *req.Transport
	}
	if req.SpecPath != nil {
		srv.SpecPath = *req.SpecPath
	}
	if req.BaseURL != nil {
		srv.BaseURL = *req.BaseURL
	}
	if req.URL != nil {
		srv.URL = *req.URL
	}
	if req.AuthMode != nil {
		srv.AuthMode = *req.AuthMode
	}
	if req.CredentialID != nil {
		srv.CredentialID = *req.CredentialID
	}
	if req.CustomHeaders != nil {
		value, err := encodeMCPColumn("custom headers", *req.CustomHeaders)
		if err != nil {
			return nil, err
		}
		srv.CustomHeaders = value
	}
	if req.ToolAllowlist != nil {
		value, err := encodeMCPColumn("tool allowlist", *req.ToolAllowlist)
		if err != nil {
			return nil, err
		}
		srv.ToolAllowlist = value
	}
	if req.ToolDenylist != nil {
		value, err := encodeMCPColumn("tool denylist", *req.ToolDenylist)
		if err != nil {
			return nil, err
		}
		srv.ToolDenylist = value
	}
	if req.TimeoutSeconds != nil {
		srv.TimeoutSeconds = *req.TimeoutSeconds
	}
	if req.Enabled != nil {
		srv.Enabled = *req.Enabled
	}
	return srv, nil
}

// mcpInputFields 把显式传入的字段转成 UpdateMCPServer 的列名键；JSON 列在边界编码成文本。
func mcpInputFields(req *dto.MCPServerInput) (map[string]any, error) {
	fields := make(map[string]any)
	if req.Name != nil {
		fields["name"] = *req.Name
	}
	if req.Alias != nil {
		fields["alias"] = *req.Alias
	}
	if req.Description != nil {
		fields["description"] = *req.Description
	}
	if req.Transport != nil {
		fields["transport"] = *req.Transport
	}
	if req.SpecPath != nil {
		fields["spec_path"] = *req.SpecPath
	}
	if req.BaseURL != nil {
		fields["base_url"] = *req.BaseURL
	}
	if req.URL != nil {
		fields["url"] = *req.URL
	}
	if req.AuthMode != nil {
		fields["auth_mode"] = *req.AuthMode
	}
	if req.CredentialID != nil {
		fields["credential_id"] = *req.CredentialID
	}
	if req.CustomHeaders != nil {
		value, err := encodeMCPColumn("custom headers", *req.CustomHeaders)
		if err != nil {
			return nil, err
		}
		fields["custom_headers"] = value
	}
	if req.ToolAllowlist != nil {
		value, err := encodeMCPColumn("tool allowlist", *req.ToolAllowlist)
		if err != nil {
			return nil, err
		}
		fields["tool_allowlist"] = value
	}
	if req.ToolDenylist != nil {
		value, err := encodeMCPColumn("tool denylist", *req.ToolDenylist)
		if err != nil {
			return nil, err
		}
		fields["tool_denylist"] = value
	}
	if req.TimeoutSeconds != nil {
		fields["timeout_seconds"] = *req.TimeoutSeconds
	}
	if req.Enabled != nil {
		fields["enabled"] = *req.Enabled
	}
	return fields, nil
}

// encodeMCPColumn 把 JSON 类型的入参编码成存储列文本。
func encodeMCPColumn(name string, value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encode %s: %w", name, err)
	}
	return string(raw), nil
}

// writeMCPServerResponse 组装并写出服务器响应（失败视为内部错误）。
func writeMCPServerResponse(w http.ResponseWriter, status int, srv *model.MCPServer) {
	resp, err := dto.NewMCPServerResponse(srv)
	if err != nil {
		writeInternalError(w, err)
		return
	}
	httpx.WriteJSON(w, status, resp)
}

// writeMCPMutationError 把 model 层写错误映射为响应：校验类 400 原文、唯一键冲突 409、
// 记录不存在 404，其余走 500 通用文案。
func writeMCPMutationError(w http.ResponseWriter, err error) {
	switch {
	case model.IsValidationError(err):
		httpx.WriteError(w, http.StatusBadRequest, err.Error())
	case model.IsDuplicated(err):
		httpx.WriteError(w, http.StatusConflict, "mcp server name or prefix already exists")
	case model.IsNotFound(err):
		httpx.WriteError(w, http.StatusNotFound, "mcp server not found")
	default:
		writeInternalError(w, err)
	}
}

// reloadMCPRegistry 让写操作即刻对数据面生效：同步重载注册表并失效工具目录缓存。
func reloadMCPRegistry(ctx context.Context, gw *mcp.Gateway) error {
	if gw == nil {
		return nil
	}
	if err := gw.ReloadRegistry(ctx); err != nil {
		return fmt.Errorf("reload mcp registry after admin write: %w", err)
	}
	gw.InvalidateCatalog()
	return nil
}

// mcpServerCreateAuditChanges 描述新建 MCP 服务器的可配置字段；custom_headers 只记掩码，url 交给脱敏器。
func mcpServerCreateAuditChanges(srv *model.MCPServer) []auditChange {
	return []auditChange{
		{Field: "name", Before: nil, After: srv.Name},
		{Field: "alias", Before: nil, After: srv.Alias},
		{Field: "description", Before: nil, After: srv.Description},
		{Field: "transport", Before: nil, After: srv.Transport},
		{Field: "spec_path", Before: nil, After: srv.SpecPath},
		{Field: "base_url", Before: nil, After: srv.BaseURL},
		{Field: "url", Before: nil, After: srv.URL},
		{Field: "auth_mode", Before: nil, After: srv.AuthMode},
		{Field: "credential_id", Before: nil, After: srv.CredentialID},
		{Field: "custom_headers", Before: nil, After: "***"},
		{Field: "tool_allowlist", Before: nil, After: jsonListAuditValue(srv.ToolAllowlist)},
		{Field: "tool_denylist", Before: nil, After: jsonListAuditValue(srv.ToolDenylist)},
		{Field: "timeout_seconds", Before: nil, After: srv.TimeoutSeconds},
		{Field: "enabled", Before: nil, After: srv.Enabled},
	}
}

// mcpServerUpdateAuditChanges 只记录本次请求实际变更的字段；custom_headers 只记掩码。
func mcpServerUpdateAuditChanges(before, after *model.MCPServer, fields map[string]any) []auditChange {
	changes := make([]auditChange, 0, len(fields))
	add := func(column string, beforeValue, afterValue any) {
		if _, ok := fields[column]; !ok {
			return
		}
		if reflect.DeepEqual(beforeValue, afterValue) {
			return
		}
		changes = append(changes, auditChange{Field: column, Before: beforeValue, After: afterValue})
	}
	add("name", before.Name, after.Name)
	add("alias", before.Alias, after.Alias)
	add("description", before.Description, after.Description)
	add("transport", before.Transport, after.Transport)
	add("spec_path", before.SpecPath, after.SpecPath)
	add("base_url", before.BaseURL, after.BaseURL)
	add("url", before.URL, after.URL)
	add("auth_mode", before.AuthMode, after.AuthMode)
	add("credential_id", before.CredentialID, after.CredentialID)
	if _, ok := fields["custom_headers"]; ok && before.CustomHeaders != after.CustomHeaders {
		changes = append(changes, auditChange{Field: "custom_headers", Before: "***", After: "***"})
	}
	add("tool_allowlist", jsonListAuditValue(before.ToolAllowlist), jsonListAuditValue(after.ToolAllowlist))
	add("tool_denylist", jsonListAuditValue(before.ToolDenylist), jsonListAuditValue(after.ToolDenylist))
	add("timeout_seconds", before.TimeoutSeconds, after.TimeoutSeconds)
	add("enabled", before.Enabled, after.Enabled)
	return changes
}
