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

// 本文件实现 Memory 身份绑定管理面 API：AIGate API Key 到 Memory Core 身份（user/team/agent/task）
// 的映射的 CRUD。handler 只做协议编解码与参数校验，持久化走 model.MemoryBinding 相关方法；
// 写操作落库成功后调用可选的 onBindingChanged 回调（由主程序注入引擎 Reload，nil 时跳过）。

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/model"
)

// memoryBindingItem 是一条绑定的对外表示；不包含任何凭据或密钥字段。
type memoryBindingItem struct {
	ID           uint      `json:"id"`
	APIKeyID     uint      `json:"api_key_id"`
	MemoryUserID string    `json:"memory_user_id"`
	TeamID       string    `json:"team_id"`
	AgentID      string    `json:"agent_id"`
	TaskID       string    `json:"task_id"`
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// memoryBindingListResponse 是列表响应（items 永不为 null）。
type memoryBindingListResponse struct {
	Items []memoryBindingItem `json:"items"`
}

// memoryBindingInput 是创建与局部更新共用的入参；指针区分「未传」与零值。
type memoryBindingInput struct {
	APIKeyID     *uint   `json:"api_key_id"`
	MemoryUserID *string `json:"memory_user_id"`
	TeamID       *string `json:"team_id"`
	AgentID      *string `json:"agent_id"`
	TaskID       *string `json:"task_id"`
	Enabled      *bool   `json:"enabled"`
}

// newMemoryBindingItem 把存储行映射为对外表示。
func newMemoryBindingItem(row *model.MemoryBinding) memoryBindingItem {
	return memoryBindingItem{
		ID:           row.ID,
		APIKeyID:     row.APIKeyID,
		MemoryUserID: row.MemoryUserID,
		TeamID:       row.TeamID,
		AgentID:      row.AgentID,
		TaskID:       row.TaskID,
		Enabled:      row.Enabled,
		CreatedAt:    row.CreatedAt,
		UpdatedAt:    row.UpdatedAt,
	}
}

// normalizeMemoryBindingRequired 校验必填身份字段：trim 后非空、≤128 字节、无空白、不含 `|`。
func normalizeMemoryBindingRequired(name string, p *string) (string, error) {
	if p == nil {
		return "", fmt.Errorf("%s is required", name)
	}
	v := strings.TrimSpace(*p)
	if v == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	if len(v) > 128 {
		return "", fmt.Errorf("%s must be at most 128 bytes", name)
	}
	if strings.Contains(v, "|") {
		return "", fmt.Errorf("%s must not contain '|'", name)
	}
	if strings.IndexFunc(v, unicode.IsSpace) >= 0 {
		return "", fmt.Errorf("%s must not contain whitespace", name)
	}
	return v, nil
}

// normalizeMemoryBindingTaskID 校验可空身份字段 task_id：trim 后为空表示不设置，非空时 ≤128 字节且不含 `|`。
func normalizeMemoryBindingTaskID(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if len(v) > 128 {
		return "", errors.New("task_id must be at most 128 bytes")
	}
	if strings.Contains(v, "|") {
		return "", errors.New("task_id must not contain '|'")
	}
	return v, nil
}

// checkMemoryBindingAPIKey 校验 api_key_id 指向存在且未删除的 API Key。
// 返回非空 message 表示 400；返回 err 表示内部错误。
func checkMemoryBindingAPIKey(r *http.Request, store *model.Store, apiKeyID uint) (string, error) {
	if apiKeyID == 0 {
		return "api_key_id is required", nil
	}
	if _, err := store.GetAPIKeyByID(r.Context(), apiKeyID); err != nil {
		if model.IsNotFound(err) {
			return "api_key_id does not exist", nil
		}
		return "", err
	}
	return "", nil
}

// handleListMemoryBindings 实现 `GET /admin/memory/bindings`。
func handleListMemoryBindings(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rows, err := store.ListMemoryBindings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		items := make([]memoryBindingItem, 0, len(rows))
		for i := range rows {
			items = append(items, newMemoryBindingItem(&rows[i]))
		}
		httpx.WriteJSON(w, http.StatusOK, memoryBindingListResponse{Items: items})
	}
}

// handleCreateMemoryBinding 实现 `POST /admin/memory/bindings`。
func handleCreateMemoryBinding(store *model.Store, onBindingChanged func()) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req memoryBindingInput
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.APIKeyID == nil {
			httpx.WriteError(w, http.StatusBadRequest, "api_key_id is required")
			return
		}
		if msg, err := checkMemoryBindingAPIKey(r, store, *req.APIKeyID); err != nil {
			writeInternalError(w, err)
			return
		} else if msg != "" {
			httpx.WriteError(w, http.StatusBadRequest, msg)
			return
		}
		memoryUserID, err := normalizeMemoryBindingRequired("memory_user_id", req.MemoryUserID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		teamID, err := normalizeMemoryBindingRequired("team_id", req.TeamID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		agentID, err := normalizeMemoryBindingRequired("agent_id", req.AgentID)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		taskID := ""
		if req.TaskID != nil {
			taskID, err = normalizeMemoryBindingTaskID(*req.TaskID)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		row := &model.MemoryBinding{
			APIKeyID:     *req.APIKeyID,
			MemoryUserID: memoryUserID,
			TeamID:       teamID,
			AgentID:      agentID,
			TaskID:       taskID,
			Enabled:      req.Enabled == nil || *req.Enabled,
		}
		if err := store.CreateMemoryBinding(r.Context(), row); err != nil {
			if model.IsDuplicated(err) {
				httpx.WriteError(w, http.StatusConflict, "memory binding already exists for this api key")
				return
			}
			writeInternalError(w, err)
			return
		}
		setAudit(r, auditActionCreate, auditResourceMemoryBinding, row.ID, memoryBindingResourceName(row),
			memoryBindingAuditChanges(nil, row)...)
		if onBindingChanged != nil {
			onBindingChanged()
		}
		httpx.WriteJSON(w, http.StatusCreated, newMemoryBindingItem(row))
	}
}

// handleUpdateMemoryBinding 实现 `PUT /admin/memory/bindings/{id}`：局部更新，省略字段保持不变。
func handleUpdateMemoryBinding(store *model.Store, onBindingChanged func()) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid memory binding id")
			return
		}
		current, err := store.GetMemoryBinding(r.Context(), id)
		if err != nil {
			if model.IsNotFound(err) {
				httpx.WriteError(w, http.StatusNotFound, "memory binding not found")
				return
			}
			writeInternalError(w, err)
			return
		}
		var req memoryBindingInput
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		fields := make(map[string]any)
		if req.APIKeyID != nil {
			if msg, err := checkMemoryBindingAPIKey(r, store, *req.APIKeyID); err != nil {
				writeInternalError(w, err)
				return
			} else if msg != "" {
				httpx.WriteError(w, http.StatusBadRequest, msg)
				return
			}
			fields["api_key_id"] = *req.APIKeyID
		}
		required := []struct {
			name  string
			ptr   *string
			field string
		}{
			{"memory_user_id", req.MemoryUserID, "memory_user_id"},
			{"team_id", req.TeamID, "team_id"},
			{"agent_id", req.AgentID, "agent_id"},
		}
		for _, f := range required {
			if f.ptr == nil {
				continue
			}
			v, err := normalizeMemoryBindingRequired(f.name, f.ptr)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields[f.field] = v
		}
		if req.TaskID != nil {
			v, err := normalizeMemoryBindingTaskID(*req.TaskID)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["task_id"] = v
		}
		if req.Enabled != nil {
			fields["enabled"] = *req.Enabled
		}
		row, err := store.UpdateMemoryBinding(r.Context(), id, fields)
		if err != nil {
			if model.IsDuplicated(err) {
				httpx.WriteError(w, http.StatusConflict, "memory binding already exists for this api key")
				return
			}
			if model.IsNotFound(err) {
				httpx.WriteError(w, http.StatusNotFound, "memory binding not found")
				return
			}
			writeInternalError(w, err)
			return
		}
		setAudit(r, auditActionUpdate, auditResourceMemoryBinding, id, memoryBindingResourceName(row),
			memoryBindingAuditChanges(current, row)...)
		if onBindingChanged != nil {
			onBindingChanged()
		}
		httpx.WriteJSON(w, http.StatusOK, newMemoryBindingItem(row))
	}
}

// handleDeleteMemoryBinding 实现 `DELETE /admin/memory/bindings/{id}`（软删）。
func handleDeleteMemoryBinding(store *model.Store, onBindingChanged func()) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid memory binding id")
			return
		}
		current, err := store.GetMemoryBinding(r.Context(), id)
		if err != nil {
			if model.IsNotFound(err) {
				httpx.WriteError(w, http.StatusNotFound, "memory binding not found")
				return
			}
			writeInternalError(w, err)
			return
		}
		if err := store.DeleteMemoryBinding(r.Context(), id); err != nil {
			writeInternalError(w, err)
			return
		}
		setAudit(r, auditActionDelete, auditResourceMemoryBinding, id, memoryBindingResourceName(current))
		if onBindingChanged != nil {
			onBindingChanged()
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// memoryBindingResourceName 返回审计记录使用的资源名（以 api_key_id 标识绑定）。
func memoryBindingResourceName(row *model.MemoryBinding) string {
	return "api_key:" + fmt.Sprint(row.APIKeyID)
}

// memoryBindingAuditChanges 返回绑定行的字段级审计差异；before 为 nil 表示新建。
func memoryBindingAuditChanges(before, after *model.MemoryBinding) []auditChange {
	if after == nil {
		return nil
	}
	if before == nil {
		return []auditChange{
			{Field: "api_key_id", After: after.APIKeyID},
			{Field: "memory_user_id", After: after.MemoryUserID},
			{Field: "team_id", After: after.TeamID},
			{Field: "agent_id", After: after.AgentID},
			{Field: "task_id", After: after.TaskID},
			{Field: "enabled", After: after.Enabled},
		}
	}
	changes := make([]auditChange, 0, 6)
	add := func(field string, b, a any) {
		if b != a {
			changes = append(changes, auditChange{Field: field, Before: b, After: a})
		}
	}
	add("api_key_id", before.APIKeyID, after.APIKeyID)
	add("memory_user_id", before.MemoryUserID, after.MemoryUserID)
	add("team_id", before.TeamID, after.TeamID)
	add("agent_id", before.AgentID, after.AgentID)
	add("task_id", before.TaskID, after.TaskID)
	add("enabled", before.Enabled, after.Enabled)
	return changes
}
