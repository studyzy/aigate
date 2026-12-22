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
	"net/http"
	"time"

	"aigate/internal/httpx"
	"aigate/internal/model"
)

// userResponse 是用户的对外表示：绝不含 token 哈希。
// Token 仅在创建/rotate 响应中填充一次（其余场景为空串，经 omitempty 省略）。
type userResponse struct {
	ID                  uint      `json:"id"`
	Username            string    `json:"username"`
	Type                string    `json:"type"`
	Role                string    `json:"role"`
	GroupID             uint      `json:"group_id"`
	APITokenPrefix      string    `json:"api_token_prefix"`
	Enabled             bool      `json:"enabled"`
	TokenQuotaRules     string    `json:"token_quota_rules"`
	RPMLimit            int       `json:"rpm_limit"`
	TPMLimit            int       `json:"tpm_limit"`
	MaxParallelRequests int       `json:"max_parallel_requests"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
	Token               string    `json:"token,omitempty"`
}

type userCreateRequest struct {
	Username            string  `json:"username"`
	Type                string  `json:"type"` // user（默认）| project
	Role                string  `json:"role"`
	GroupID             uint    `json:"group_id"`
	Enabled             *bool   `json:"enabled"`
	TokenQuotaRules     *string `json:"token_quota_rules"`
	RPMLimit            int     `json:"rpm_limit"`
	TPMLimit            int     `json:"tpm_limit"`
	MaxParallelRequests int     `json:"max_parallel_requests"`
}

// userUpdateRequest 是局部更新请求：指针字段用于区分「未传」与「零值」。
type userUpdateRequest struct {
	Username            *string `json:"username"`
	Role                *string `json:"role"`
	GroupID             *uint   `json:"group_id"`
	Enabled             *bool   `json:"enabled"`
	TokenQuotaRules     *string `json:"token_quota_rules"`
	RPMLimit            *int    `json:"rpm_limit"`
	TPMLimit            *int    `json:"tpm_limit"`
	MaxParallelRequests *int    `json:"max_parallel_requests"`
}

func handleCreateUser(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req userCreateRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		role := req.Role
		if role == "" {
			role = model.RoleUser
		}
		if !validRole(role) {
			httpx.WriteError(w, http.StatusBadRequest, "role must be admin or user")
			return
		}
		userType := req.Type
		if userType == "" {
			userType = model.UserTypeUser
		}
		if !validUserType(userType) {
			httpx.WriteError(w, http.StatusBadRequest, "type must be user or project")
			return
		}
		if userType == model.UserTypeProject && role == model.RoleAdmin {
			httpx.WriteError(w, http.StatusBadRequest, "project user cannot have admin role")
			return
		}
		if req.RPMLimit < 0 {
			httpx.WriteError(w, http.StatusBadRequest, "rpm_limit must not be negative")
			return
		}
		if req.TPMLimit < 0 {
			httpx.WriteError(w, http.StatusBadRequest, "tpm_limit must not be negative")
			return
		}
		if req.MaxParallelRequests < 0 {
			httpx.WriteError(w, http.StatusBadRequest, "max_parallel_requests must not be negative")
			return
		}
		rules := ""
		if req.TokenQuotaRules != nil {
			normalized, err := normalizeOptionalRules(*req.TokenQuotaRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			rules = normalized
		}

		plain, hash, prefix, err := model.GenerateToken(model.TokenPrefixAccess)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		if userType == model.UserTypeProject {
			// project 不对外发放 token：哈希保留用于满足唯一索引，明文与前缀丢弃。
			plain = ""
			prefix = ""
		}
		u := &model.User{
			Username:            req.Username,
			Type:                userType,
			Role:                role,
			GroupID:             req.GroupID,
			TokenQuotaRules:     rules,
			RPMLimit:            req.RPMLimit,
			TPMLimit:            req.TPMLimit,
			MaxParallelRequests: req.MaxParallelRequests,
			APITokenHash:        hash,
			APITokenPrefix:      prefix,
			Enabled:             true,
		}
		if req.Enabled != nil {
			u.Enabled = *req.Enabled
		}
		if err := store.CreateUser(r.Context(), u); err != nil {
			writeInternalError(w, err)
			return
		}
		setAudit(r, auditActionCreate, auditResourceUser, u.ID, u.Username, userCreateAuditChanges(u)...)
		// enabled 带 default 标签，零值在 INSERT 时会被 GORM 跳过，显式 false 需补一次更新。
		if req.Enabled != nil && !*req.Enabled {
			updated, err := store.UpdateUser(r.Context(), u.ID, map[string]any{"enabled": false})
			if err != nil {
				writeInternalError(w, err)
				return
			}
			u = updated
			setAudit(r, auditActionCreate, auditResourceUser, u.ID, u.Username, userCreateAuditChanges(u)...)
		}
		resp := toUserResponse(u)
		resp.Token = plain
		httpx.WriteJSON(w, http.StatusCreated, resp)
	}
}

func handleListUsers(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		users, err := store.ListUsers(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		out := make([]userResponse, 0, len(users))
		for i := range users {
			out = append(out, toUserResponse(&users[i]))
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": out})
	}
}

func handleUpdateUser(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid user id")
			return
		}
		var req userUpdateRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.Role != nil && !validRole(*req.Role) {
			httpx.WriteError(w, http.StatusBadRequest, "role must be admin or user")
			return
		}
		before, err := store.GetUserByID(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "user")
			return
		}
		if req.Role != nil && *req.Role == model.RoleAdmin && before.Type == model.UserTypeProject {
			httpx.WriteError(w, http.StatusBadRequest, "project user cannot have admin role")
			return
		}
		// 保护「最后一个启用中的管理员」：降级 / 禁用会让自己永久失去管理面入口。
		removesAdmin := (req.Role != nil && *req.Role != model.RoleAdmin) ||
			(req.Enabled != nil && !*req.Enabled)
		if !guardLastEnabledAdmin(w, r, store, before, removesAdmin) {
			return
		}

		fields := make(map[string]any)
		if req.Username != nil {
			fields["username"] = *req.Username
		}
		if req.Role != nil {
			fields["role"] = *req.Role
		}
		if req.GroupID != nil {
			fields["group_id"] = *req.GroupID
		}
		if req.Enabled != nil {
			fields["enabled"] = *req.Enabled
		}
		if req.TokenQuotaRules != nil {
			normalized, err := normalizeOptionalRules(*req.TokenQuotaRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["token_quota_rules"] = normalized
		}
		if req.RPMLimit != nil {
			if *req.RPMLimit < 0 {
				httpx.WriteError(w, http.StatusBadRequest, "rpm_limit must not be negative")
				return
			}
			fields["rpm_limit"] = *req.RPMLimit
		}
		if req.TPMLimit != nil {
			if *req.TPMLimit < 0 {
				httpx.WriteError(w, http.StatusBadRequest, "tpm_limit must not be negative")
				return
			}
			fields["tpm_limit"] = *req.TPMLimit
		}
		if req.MaxParallelRequests != nil {
			if *req.MaxParallelRequests < 0 {
				httpx.WriteError(w, http.StatusBadRequest, "max_parallel_requests must not be negative")
				return
			}
			fields["max_parallel_requests"] = *req.MaxParallelRequests
		}
		u, err := store.UpdateUser(r.Context(), id, fields)
		if err != nil {
			writeLookupError(w, err, "user")
			return
		}
		setAudit(r, auditActionUpdate, auditResourceUser, u.ID, u.Username, userUpdateAuditChanges(before, u)...)
		httpx.WriteJSON(w, http.StatusOK, toUserResponse(u))
	}
}

func handleDeleteUser(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid user id")
			return
		}
		target, err := store.GetUserByID(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "user")
			return
		}
		// 保护「最后一个启用中的管理员」：删除后管理面将无可用入口（需重启进程重建）。
		if !guardLastEnabledAdmin(w, r, store, target, true) {
			return
		}
		if err := store.DeleteUser(r.Context(), id); err != nil {
			writeInternalError(w, err)
			return
		}
		setAudit(r, auditActionDelete, auditResourceUser, target.ID, target.Username)
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// guardLastEnabledAdmin 防止「删除 / 降级 / 禁用」最后一个启用中的管理员（命中时 409）。
// removesAdmin 表示本次操作是否撤销目标的 admin 能力（删除、role 改为 user、enabled 置 false）。
// 说明：检查与写入之间存在极小的并发窗口（两个管理员同时互相降级），单管理面场景可接受。
func guardLastEnabledAdmin(
	w http.ResponseWriter,
	r *http.Request,
	store *model.Store,
	target *model.User,
	removesAdmin bool,
) bool {
	if !removesAdmin || target.Role != model.RoleAdmin || !target.Enabled {
		return true
	}
	n, err := store.CountEnabledUsersByRole(r.Context(), model.RoleAdmin)
	if err != nil {
		writeInternalError(w, err)
		return false
	}
	if n <= 1 {
		httpx.WriteError(w, http.StatusConflict, "cannot remove the last enabled admin")
		return false
	}
	return true
}

func handleRotateUser(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid user id")
			return
		}
		u, err := store.GetUserByID(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "user")
			return
		}
		if u.Type == model.UserTypeProject {
			httpx.WriteError(w, http.StatusBadRequest, "project does not support token rotation")
			return
		}
		plain, displayPrefix, err := store.RotateUserToken(r.Context(), id)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		setAudit(r, auditActionRotate, auditResourceUser, u.ID, u.Username)
		u.APITokenPrefix = displayPrefix
		resp := toUserResponse(u)
		resp.Token = plain
		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// toUserResponse 将用户实体转为对外表示（丢弃 token 哈希）。
func toUserResponse(u *model.User) userResponse {
	return userResponse{
		ID:                  u.ID,
		Username:            u.Username,
		Type:                u.Type,
		Role:                u.Role,
		GroupID:             u.GroupID,
		APITokenPrefix:      u.APITokenPrefix,
		Enabled:             u.Enabled,
		TokenQuotaRules:     u.TokenQuotaRules,
		RPMLimit:            u.RPMLimit,
		TPMLimit:            u.TPMLimit,
		MaxParallelRequests: u.MaxParallelRequests,
		CreatedAt:           u.CreatedAt,
		UpdatedAt:           u.UpdatedAt,
	}
}

// validRole 校验用户角色取值。
func validRole(role string) bool {
	return role == model.RoleAdmin || role == model.RoleUser
}

// userCreateAuditChanges 描述新建用户的初始可配置字段（Before 恒为 nil）。
func userCreateAuditChanges(u *model.User) []auditChange {
	return []auditChange{
		{Field: "username", Before: nil, After: u.Username},
		{Field: "type", Before: nil, After: u.Type},
		{Field: "role", Before: nil, After: u.Role},
		{Field: "group_id", Before: nil, After: u.GroupID},
		{Field: "enabled", Before: nil, After: u.Enabled},
		{Field: "token_quota_rules", Before: nil, After: u.TokenQuotaRules},
		{Field: "rpm_limit", Before: nil, After: u.RPMLimit},
		{Field: "tpm_limit", Before: nil, After: u.TPMLimit},
		{Field: "max_parallel_requests", Before: nil, After: u.MaxParallelRequests},
	}
}

// userUpdateAuditChanges 只记录更新前后实际发生变化的字段。
func userUpdateAuditChanges(before, after *model.User) []auditChange {
	changes := make([]auditChange, 0, 8)
	if before.Username != after.Username {
		changes = append(changes, auditChange{Field: "username", Before: before.Username, After: after.Username})
	}
	if before.Role != after.Role {
		changes = append(changes, auditChange{Field: "role", Before: before.Role, After: after.Role})
	}
	if before.GroupID != after.GroupID {
		changes = append(changes, auditChange{Field: "group_id", Before: before.GroupID, After: after.GroupID})
	}
	if before.Enabled != after.Enabled {
		changes = append(changes, auditChange{Field: "enabled", Before: before.Enabled, After: after.Enabled})
	}
	if before.TokenQuotaRules != after.TokenQuotaRules {
		changes = append(changes, auditChange{Field: "token_quota_rules", Before: before.TokenQuotaRules, After: after.TokenQuotaRules})
	}
	if before.RPMLimit != after.RPMLimit {
		changes = append(changes, auditChange{Field: "rpm_limit", Before: before.RPMLimit, After: after.RPMLimit})
	}
	if before.TPMLimit != after.TPMLimit {
		changes = append(changes, auditChange{Field: "tpm_limit", Before: before.TPMLimit, After: after.TPMLimit})
	}
	if before.MaxParallelRequests != after.MaxParallelRequests {
		changes = append(changes, auditChange{Field: "max_parallel_requests", Before: before.MaxParallelRequests, After: after.MaxParallelRequests})
	}
	return changes
}

// validUserType 校验用户类型取值（空串表示使用默认 user）。
func validUserType(userType string) bool {
	return userType == "" || userType == model.UserTypeUser || userType == model.UserTypeProject
}
