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
	"errors"
	"net/http"
	"strings"
	"time"

	"aigate/internal/httpx"
	"aigate/internal/model"
)

// groupResponse 是分组的对外表示。
// TokenQuotaRules 语义：空串 = 未配置（回退全局默认）；"[]" = 显式不限；其余为规范化后的规则 JSON。
type groupResponse struct {
	ID              uint   `json:"id"`
	Name            string `json:"name"`
	ParentGroupID   uint   `json:"parent_group_id"`
	TokenQuotaRules string `json:"token_quota_rules"`
	// GlobalTokenQuotaRules 组共享预算规则（按该组及其后代子树用量计量）：空串/非法 JSON = 未配置；"[]" = 显式不限。
	GlobalTokenQuotaRules string `json:"global_token_quota_rules"`
	// RPMLimit / TPMLimit / MaxParallelRequests 成员默认限流与并发上限，沿活跃祖先链取非零最小值继承；0 = 不限。
	RPMLimit            int       `json:"rpm_limit"`
	TPMLimit            int       `json:"tpm_limit"`
	MaxParallelRequests int       `json:"max_parallel_requests"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// groupCreateRequest 是创建请求；token_quota_rules 省略或空串表示未配置。
type groupCreateRequest struct {
	Name                  string  `json:"name"`
	ParentGroupID         uint    `json:"parent_group_id"`
	TokenQuotaRules       *string `json:"token_quota_rules"`
	GlobalTokenQuotaRules *string `json:"global_token_quota_rules"`
	RPMLimit              int     `json:"rpm_limit"`
	TPMLimit              int     `json:"tpm_limit"`
	MaxParallelRequests   int     `json:"max_parallel_requests"`
}

// groupUpdateRequest 是局部更新请求：指针字段用于区分「未传」与「零值」。
type groupUpdateRequest struct {
	Name                  *string `json:"name"`
	ParentGroupID         *uint   `json:"parent_group_id"`
	TokenQuotaRules       *string `json:"token_quota_rules"`
	GlobalTokenQuotaRules *string `json:"global_token_quota_rules"`
	RPMLimit              *int    `json:"rpm_limit"`
	TPMLimit              *int    `json:"tpm_limit"`
	MaxParallelRequests   *int    `json:"max_parallel_requests"`
}

func handleCreateGroup(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req groupCreateRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		rules := ""
		if req.TokenQuotaRules != nil {
			normalized, err := normalizeGroupRules(*req.TokenQuotaRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			rules = normalized
		}
		globalRules := ""
		if req.GlobalTokenQuotaRules != nil {
			normalized, err := normalizeGroupRules(*req.GlobalTokenQuotaRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			globalRules = normalized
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
		g := &model.Group{
			Name:                  req.Name,
			ParentGroupID:         req.ParentGroupID,
			TokenQuotaRules:       rules,
			GlobalTokenQuotaRules: globalRules,
			RPMLimit:              req.RPMLimit,
			TPMLimit:              req.TPMLimit,
			MaxParallelRequests:   req.MaxParallelRequests,
		}
		if err := store.CreateGroup(r.Context(), g); err != nil {
			writeGroupMutationError(w, err)
			return
		}
		setAudit(r, auditActionCreate, auditResourceUserGroup, g.ID, g.Name,
			auditChange{Field: "name", Before: nil, After: g.Name},
			auditChange{Field: "parent_group_id", Before: nil, After: g.ParentGroupID},
			auditChange{Field: "token_quota_rules", Before: nil, After: g.TokenQuotaRules},
			auditChange{Field: "global_token_quota_rules", Before: nil, After: g.GlobalTokenQuotaRules},
			auditChange{Field: "rpm_limit", Before: nil, After: g.RPMLimit},
			auditChange{Field: "tpm_limit", Before: nil, After: g.TPMLimit},
			auditChange{Field: "max_parallel_requests", Before: nil, After: g.MaxParallelRequests},
		)
		httpx.WriteJSON(w, http.StatusCreated, toGroupResponse(g))
	}
}

func handleListGroups(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		groups, err := store.ListGroups(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		out := make([]groupResponse, 0, len(groups))
		for i := range groups {
			out = append(out, toGroupResponse(&groups[i]))
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"user_groups": out})
	}
}

func handleGetGroup(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid group id")
			return
		}
		g, err := store.GetGroup(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "group")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, toGroupResponse(g))
	}
}

func handleUpdateGroup(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid group id")
			return
		}
		before, err := store.GetGroup(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "group")
			return
		}
		var req groupUpdateRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		fields := make(map[string]any)
		if req.Name != nil {
			fields["name"] = *req.Name
		}
		if req.ParentGroupID != nil {
			fields["parent_group_id"] = *req.ParentGroupID
		}
		if req.TokenQuotaRules != nil {
			normalized, err := normalizeGroupRules(*req.TokenQuotaRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["token_quota_rules"] = normalized
		}
		if req.GlobalTokenQuotaRules != nil {
			normalized, err := normalizeGroupRules(*req.GlobalTokenQuotaRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["global_token_quota_rules"] = normalized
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
		g, err := store.UpdateGroup(r.Context(), id, fields)
		if err != nil {
			if isGroupWriteError(err) {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
			} else {
				writeLookupError(w, err, "group")
			}
			return
		}
		setAudit(r, auditActionUpdate, auditResourceUserGroup, g.ID, g.Name,
			groupAuditChanges(before, g, fields)...)
		httpx.WriteJSON(w, http.StatusOK, toGroupResponse(g))
	}
}

// handleDeleteGroup 删除分组本身；不级联用户/密钥（引用该组的 user.group_id 保留为悬空值，
// 读侧按「组不存在」回退全局默认规则）。
func handleDeleteGroup(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := httpx.ParseUintID(r, "id")
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid group id")
			return
		}
		target, err := store.GetGroup(r.Context(), id)
		if err != nil {
			writeLookupError(w, err, "group")
			return
		}
		if err := store.DeleteGroup(r.Context(), id); err != nil {
			writeGroupMutationError(w, err)
			return
		}
		setAudit(r, auditActionDelete, auditResourceUserGroup, target.ID, target.Name)
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// toGroupResponse 将分组实体转为对外表示。
func toGroupResponse(g *model.Group) groupResponse {
	return groupResponse{
		ID:                    g.ID,
		Name:                  g.Name,
		ParentGroupID:         g.ParentGroupID,
		TokenQuotaRules:       g.TokenQuotaRules,
		GlobalTokenQuotaRules: g.GlobalTokenQuotaRules,
		RPMLimit:              g.RPMLimit,
		TPMLimit:              g.TPMLimit,
		MaxParallelRequests:   g.MaxParallelRequests,
		CreatedAt:             g.CreatedAt,
		UpdatedAt:             g.UpdatedAt,
	}
}

// isGroupWriteError 判断是否为分组树写校验的哨兵错误（映射 400 + 英文原文）。
func isGroupWriteError(err error) bool {
	return errors.Is(err, model.ErrGroupParentNotFound) ||
		errors.Is(err, model.ErrGroupParentSelf) ||
		errors.Is(err, model.ErrGroupParentDescendant) ||
		errors.Is(err, model.ErrGroupHasChildren)
}

// writeGroupMutationError 把分组写操作错误映射为响应：树校验哨兵 → 400 原文；其余 → 500 通用错误。
func writeGroupMutationError(w http.ResponseWriter, err error) {
	if isGroupWriteError(err) {
		httpx.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeInternalError(w, err)
}

// normalizeGroupRules 规范化分组策略文本：
//   - 空串（或仅空白）= 未配置，原样返回空串（读侧回退全局默认）；
//   - 其余非空值必须是合法 JSON 数组，并经配额规则校验与规范化后返回。
func normalizeGroupRules(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	return normalizeRulesJSON("token_quota_rules", raw)
}

// groupAuditChanges 只记录本次请求实际传入（且规范化后）的字段；未传入的字段不在此处比较。
func groupAuditChanges(before, after *model.Group, fields map[string]any) []auditChange {
	changes := make([]auditChange, 0, len(fields))
	if _, ok := fields["name"]; ok && before.Name != after.Name {
		changes = append(changes, auditChange{Field: "name", Before: before.Name, After: after.Name})
	}
	if _, ok := fields["parent_group_id"]; ok && before.ParentGroupID != after.ParentGroupID {
		changes = append(changes, auditChange{
			Field:  "parent_group_id",
			Before: before.ParentGroupID,
			After:  after.ParentGroupID,
		})
	}
	if _, ok := fields["token_quota_rules"]; ok && before.TokenQuotaRules != after.TokenQuotaRules {
		changes = append(changes, auditChange{
			Field: "token_quota_rules", Before: before.TokenQuotaRules, After: after.TokenQuotaRules,
		})
	}
	if _, ok := fields["global_token_quota_rules"]; ok &&
		before.GlobalTokenQuotaRules != after.GlobalTokenQuotaRules {
		changes = append(changes, auditChange{
			Field:  "global_token_quota_rules",
			Before: before.GlobalTokenQuotaRules,
			After:  after.GlobalTokenQuotaRules,
		})
	}
	if _, ok := fields["rpm_limit"]; ok && before.RPMLimit != after.RPMLimit {
		changes = append(changes, auditChange{Field: "rpm_limit", Before: before.RPMLimit, After: after.RPMLimit})
	}
	if _, ok := fields["tpm_limit"]; ok && before.TPMLimit != after.TPMLimit {
		changes = append(changes, auditChange{Field: "tpm_limit", Before: before.TPMLimit, After: after.TPMLimit})
	}
	if _, ok := fields["max_parallel_requests"]; ok && before.MaxParallelRequests != after.MaxParallelRequests {
		changes = append(changes, auditChange{Field: "max_parallel_requests", Before: before.MaxParallelRequests, After: after.MaxParallelRequests})
	}
	return changes
}
