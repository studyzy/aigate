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
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"aigate/internal/agentua"
	"aigate/internal/billing"
	"aigate/internal/httpx"
	"aigate/internal/model"
	"aigate/internal/quota"
)

// 全局配额作用域取值。
const (
	quotaScopeSite  = "site"
	quotaScopeGroup = "group"
)

type settingsResponse struct {
	DefaultTokenQuotaRules string `json:"default_token_quota_rules"`
	GlobalTokenQuotaRules  string `json:"global_token_quota_rules"`
	GlobalQuotaScope       string `json:"global_quota_scope"`
	// GlobalRPMLimit / GlobalTPMLimit / GlobalMaxParallelRequests 全站限流与并发上限（0 = 不限）。
	GlobalRPMLimit            int `json:"global_rpm_limit"`
	GlobalTPMLimit            int `json:"global_tpm_limit"`
	GlobalMaxParallelRequests int `json:"global_max_parallel_requests"`
	UserKeyLimit              int `json:"user_key_limit"`
	// PlatformCurrency 平台结算币种（ISO 4217 三位大写，全局唯一）。
	PlatformCurrency string `json:"platform_currency"`
	// AgentUARules User-Agent 规范化规则；未初始化时以空数组返回，不返回 null。
	AgentUARules []agentua.Rule `json:"agent_ua_rules"`
}

// settingsUpdateRequest 是局部更新请求：指针字段用于区分「未传」与「零值」。
type settingsUpdateRequest struct {
	DefaultTokenQuotaRules    *string `json:"default_token_quota_rules"`
	GlobalTokenQuotaRules     *string `json:"global_token_quota_rules"`
	GlobalQuotaScope          *string `json:"global_quota_scope"`
	GlobalRPMLimit            *int    `json:"global_rpm_limit"`
	GlobalTPMLimit            *int    `json:"global_tpm_limit"`
	GlobalMaxParallelRequests *int    `json:"global_max_parallel_requests"`
	UserKeyLimit              *int    `json:"user_key_limit"`
	PlatformCurrency          *string `json:"platform_currency"`
	// AgentUARules 必须是 JSON 数组；RawMessage 用于区分「未传」（nil）与显式 null（"null"）。
	AgentUARules json.RawMessage `json:"agent_ua_rules"`
}

func handleGetSettings(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		resp, err := toSettingsResponse(st)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// handleUpdateSettings 局部更新全局设置；改动平台结算币种后失效数据面的结算币种缓存，
// 改动 User-Agent 规则后同步刷新规则引擎快照。
func handleUpdateSettings(store *model.Store, src *billing.StoreSource, agentUA *agentua.Engine) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req settingsUpdateRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		fields := make(map[string]any)
		if req.DefaultTokenQuotaRules != nil {
			normalized, err := normalizeRulesJSON("default_token_quota_rules", *req.DefaultTokenQuotaRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["default_token_quota_rules"] = normalized
		}
		if req.GlobalTokenQuotaRules != nil {
			normalized, err := normalizeRulesJSON("global_token_quota_rules", *req.GlobalTokenQuotaRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["global_token_quota_rules"] = normalized
		}
		if req.GlobalQuotaScope != nil {
			scope := *req.GlobalQuotaScope
			if scope != quotaScopeSite && scope != quotaScopeGroup {
				httpx.WriteError(w, http.StatusBadRequest, "global_quota_scope must be site or group")
				return
			}
			fields["global_quota_scope"] = scope
		}
		if req.UserKeyLimit != nil {
			if *req.UserKeyLimit < 0 {
				httpx.WriteError(w, http.StatusBadRequest, "user_key_limit must be >= 0")
				return
			}
			fields["user_key_limit"] = *req.UserKeyLimit
		}
		if req.GlobalRPMLimit != nil {
			if *req.GlobalRPMLimit < 0 {
				httpx.WriteError(w, http.StatusBadRequest, "global_rpm_limit must be >= 0")
				return
			}
			fields["global_rpm_limit"] = *req.GlobalRPMLimit
		}
		if req.GlobalTPMLimit != nil {
			if *req.GlobalTPMLimit < 0 {
				httpx.WriteError(w, http.StatusBadRequest, "global_tpm_limit must be >= 0")
				return
			}
			fields["global_tpm_limit"] = *req.GlobalTPMLimit
		}
		if req.GlobalMaxParallelRequests != nil {
			if *req.GlobalMaxParallelRequests < 0 {
				httpx.WriteError(w, http.StatusBadRequest, "global_max_parallel_requests must be >= 0")
				return
			}
			fields["global_max_parallel_requests"] = *req.GlobalMaxParallelRequests
		}
		// 结算币种必须显式给出（空串不是「未配置」，而是非法值）。
		if req.PlatformCurrency != nil {
			currency, ok := normalizeCurrency(*req.PlatformCurrency)
			if !ok || currency == "" {
				httpx.WriteError(w, http.StatusBadRequest, "platform_currency must be a 3-letter ISO 4217 code")
				return
			}
			fields["platform_currency"] = currency
		}
		if req.AgentUARules != nil {
			rules, err := agentua.DecodeRules(req.AgentUARules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["agent_ua_rules"] = agentua.MarshalRules(rules)
		}

		// 先确保单例设置行存在（model 层的更新不做 upsert，否则首次 PUT 会静默丢弃）。
		before, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		st, err := store.UpdateSettings(r.Context(), fields)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		setAudit(r, auditActionUpdate, auditResourceSettings, 0, "settings",
			settingsAuditChanges(before, st)...)
		// 结算币种是独立缓存的；其余字段变更时该失效是无害的幂等操作。
		if req.PlatformCurrency != nil {
			invalidatePlatformCurrency(src)
		}
		if req.AgentUARules != nil && agentUA != nil {
			if err := agentUA.Reload(r.Context()); err != nil {
				slog.Error("user-agent rules reload failed after admin write", "error", err)
				httpx.WriteError(w, http.StatusInternalServerError,
					"settings saved, but this instance failed to reload user-agent rules: "+err.Error())
				return
			}
		}
		resp, err := toSettingsResponse(st)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
	}
}

// toSettingsResponse 组装响应；未初始化的规则字段返回空数组（非 nil，JSON 编码为 []）。
func toSettingsResponse(st *model.Setting) (settingsResponse, error) {
	rules := []agentua.Rule{}
	if st.AgentUARules != "" {
		var err error
		rules, err = agentua.DecodeRules([]byte(st.AgentUARules))
		if err != nil {
			return settingsResponse{}, err
		}
	}
	return settingsResponse{
		DefaultTokenQuotaRules:    st.DefaultTokenQuotaRules,
		GlobalTokenQuotaRules:     st.GlobalTokenQuotaRules,
		GlobalQuotaScope:          st.GlobalQuotaScope,
		GlobalRPMLimit:            st.GlobalRPMLimit,
		GlobalTPMLimit:            st.GlobalTPMLimit,
		GlobalMaxParallelRequests: st.GlobalMaxParallelRequests,
		UserKeyLimit:              st.UserKeyLimit,
		PlatformCurrency:          st.PlatformCurrency,
		AgentUARules:              rules,
	}, nil
}

// normalizeRulesJSON 校验并规范化配额规则文本。
//
// 入参必须是非空的 JSON 数组文本（拒绝空串、null 与非数组），并通过 quota.NormalizeRules
// 完成规则级校验（重复 mode、limit<-1、end<=start、custom start 自动填充）与规范化序列化。
func normalizeRulesJSON(name, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%s must not be empty (use [] for explicit unlimited)", name)
	}
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &arr); err != nil || arr == nil {
		return "", fmt.Errorf("%s must be a valid JSON array", name)
	}
	normalized, err := quota.NormalizeRules(trimmed)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return normalized, nil
}

// settingsAuditChanges 逐字段比较更新前后的全局设置，只记录实际变化项。
func settingsAuditChanges(before, after *model.Setting) []auditChange {
	changes := make([]auditChange, 0, 8)
	if before.DefaultTokenQuotaRules != after.DefaultTokenQuotaRules {
		changes = append(changes, auditChange{
			Field:  "default_token_quota_rules",
			Before: before.DefaultTokenQuotaRules,
			After:  after.DefaultTokenQuotaRules,
		})
	}
	if before.GlobalTokenQuotaRules != after.GlobalTokenQuotaRules {
		changes = append(changes, auditChange{
			Field:  "global_token_quota_rules",
			Before: before.GlobalTokenQuotaRules,
			After:  after.GlobalTokenQuotaRules,
		})
	}
	if before.GlobalQuotaScope != after.GlobalQuotaScope {
		changes = append(changes, auditChange{
			Field:  "global_quota_scope",
			Before: before.GlobalQuotaScope,
			After:  after.GlobalQuotaScope,
		})
	}
	if before.GlobalRPMLimit != after.GlobalRPMLimit {
		changes = append(changes, auditChange{
			Field:  "global_rpm_limit",
			Before: before.GlobalRPMLimit,
			After:  after.GlobalRPMLimit,
		})
	}
	if before.GlobalTPMLimit != after.GlobalTPMLimit {
		changes = append(changes, auditChange{
			Field:  "global_tpm_limit",
			Before: before.GlobalTPMLimit,
			After:  after.GlobalTPMLimit,
		})
	}
	if before.GlobalMaxParallelRequests != after.GlobalMaxParallelRequests {
		changes = append(changes, auditChange{
			Field:  "global_max_parallel_requests",
			Before: before.GlobalMaxParallelRequests,
			After:  after.GlobalMaxParallelRequests,
		})
	}
	if before.UserKeyLimit != after.UserKeyLimit {
		changes = append(changes, auditChange{
			Field:  "user_key_limit",
			Before: before.UserKeyLimit,
			After:  after.UserKeyLimit,
		})
	}
	if before.PlatformCurrency != after.PlatformCurrency {
		changes = append(changes, auditChange{
			Field:  "platform_currency",
			Before: before.PlatformCurrency,
			After:  after.PlatformCurrency,
		})
	}
	if before.AgentUARules != after.AgentUARules {
		changes = append(changes, auditChange{
			Field:  "agent_ua_rules",
			Before: before.AgentUARules,
			After:  after.AgentUARules,
		})
	}
	return changes
}
