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

package admin

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"aigate/internal/httpx"
	"aigate/internal/model"
	"aigate/internal/queryparams"
)

// adminAuditLogRow 是审计记录列表行的对外表示（显式 snake_case 字段名）。
type adminAuditLogRow struct {
	ID            uint          `json:"id"`
	CreatedAt     time.Time     `json:"created_at"`
	ActorID       uint          `json:"actor_id"`
	ActorUsername string        `json:"actor_username"`
	Action        string        `json:"action"`
	ResourceType  string        `json:"resource_type"`
	ResourceID    uint          `json:"resource_id"`
	ResourceName  string        `json:"resource_name"`
	Changes       []auditChange `json:"changes"`
	Method        string        `json:"method"`
	Path          string        `json:"path"`
	StatusCode    int           `json:"status_code"`
	ClientIP      string        `json:"client_ip"`
}

// adminAuditLogListResponse 是列表接口的响应体；Logs 恒为非 nil 切片，空结果序列化为 []。
type adminAuditLogListResponse struct {
	Logs     []adminAuditLogRow `json:"logs"`
	Total    int64              `json:"total"`
	Page     int                `json:"page"`
	PageSize int                `json:"page_size"`
}

// toAdminAuditLogRow 把审计实体映射为对外 DTO；changes_json 解码失败或为 null 时按空数组处理。
func toAdminAuditLogRow(log *model.AdminAuditLog) adminAuditLogRow {
	changes := make([]auditChange, 0)
	if raw := strings.TrimSpace(log.ChangesJSON); raw != "" {
		var decoded []auditChange
		if err := json.Unmarshal([]byte(raw), &decoded); err == nil && decoded != nil {
			changes = decoded
		}
	}
	return adminAuditLogRow{
		ID:            log.ID,
		CreatedAt:     log.CreatedAt,
		ActorID:       log.ActorID,
		ActorUsername: log.ActorUsername,
		Action:        log.Action,
		ResourceType:  log.ResourceType,
		ResourceID:    log.ResourceID,
		ResourceName:  log.ResourceName,
		Changes:       changes,
		Method:        log.Method,
		Path:          log.Path,
		StatusCode:    log.StatusCode,
		ClientIP:      log.ClientIP,
	}
}

// handleListAuditLogs 实现 `GET /admin/audit-logs`：解析筛选 → 查询 → 组装分页响应。
func handleListAuditLogs(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f, err := queryparams.ParseAdminAuditLogFilter(r)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		rows, total, err := store.ListAdminAuditLogs(r.Context(), f)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		logs := make([]adminAuditLogRow, 0, len(rows))
		for i := range rows {
			logs = append(logs, toAdminAuditLogRow(&rows[i]))
		}
		httpx.WriteJSON(w, http.StatusOK, adminAuditLogListResponse{
			Logs:     logs,
			Total:    total,
			Page:     f.Page,
			PageSize: f.PageSize,
		})
	}
}
