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
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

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
	QuotaUnit              string `json:"quota_unit"`
	GlobalQuotaScope       string `json:"global_quota_scope"`
	// GlobalRPMLimit / GlobalTPMLimit / GlobalMaxParallelRequests 全站限流与并发上限（0 = 不限）。
	GlobalRPMLimit            int `json:"global_rpm_limit"`
	GlobalTPMLimit            int `json:"global_tpm_limit"`
	GlobalMaxParallelRequests int `json:"global_max_parallel_requests"`
	UserKeyLimit              int `json:"user_key_limit"`
	// PlatformCurrency 平台结算币种（ISO 4217 三位大写，全局唯一）。
	PlatformCurrency string `json:"platform_currency"`
}

// settingsUpdateRequest 是局部更新请求：指针字段用于区分「未传」与「零值」。
type settingsUpdateRequest struct {
	DefaultTokenQuotaRules    *string `json:"default_token_quota_rules"`
	GlobalTokenQuotaRules     *string `json:"global_token_quota_rules"`
	QuotaUnit                 *string `json:"quota_unit"`
	GlobalQuotaScope          *string `json:"global_quota_scope"`
	GlobalRPMLimit            *int    `json:"global_rpm_limit"`
	GlobalTPMLimit            *int    `json:"global_tpm_limit"`
	GlobalMaxParallelRequests *int    `json:"global_max_parallel_requests"`
	UserKeyLimit              *int    `json:"user_key_limit"`
	PlatformCurrency          *string `json:"platform_currency"`
}

func handleGetSettings(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, toSettingsResponse(st))
	}
}

// handleUpdateSettings 局部更新全局设置；改动平台结算币种后失效数据面的结算币种缓存。
func handleUpdateSettings(store *model.Store, src *billing.StoreSource) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req settingsUpdateRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		before, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		// 存量空值按缺省 token 处理，作为「是否切换单位」的比较基准。
		effectiveUnit := before.QuotaUnit
		if effectiveUnit == "" {
			effectiveUnit = model.QuotaUnitToken
		}
		targetUnit := effectiveUnit
		fields := make(map[string]any)
		if req.QuotaUnit != nil {
			unit := *req.QuotaUnit
			if unit != model.QuotaUnitToken && unit != model.QuotaUnitCost {
				httpx.WriteError(w, http.StatusBadRequest, "quota_unit must be token or cost")
				return
			}
			targetUnit = unit
			fields["quota_unit"] = unit
		}
		// 切换单位前确认其它预算作用域没有任何规则：只忽略本请求显式提供了的
		// settings 规则字段（随后按新单位重校验），避免旧单位规则被静默改写。
		if targetUnit != effectiveUnit {
			scopes, err := store.ListQuotaRuleScopes(r.Context())
			if err != nil {
				writeInternalError(w, err)
				return
			}
			ignored := make(map[string]struct{}, 2)
			if req.DefaultTokenQuotaRules != nil {
				ignored[model.QuotaRuleFieldSettingsDefault] = struct{}{}
			}
			if req.GlobalTokenQuotaRules != nil {
				ignored[model.QuotaRuleFieldSettingsGlobal] = struct{}{}
			}
			blocking := make([]string, 0)
			for _, scope := range scopes {
				if scope.Rules <= 0 {
					continue
				}
				if _, ok := ignored[scope.Field]; ok {
					continue
				}
				blocking = append(blocking, scope.Field)
			}
			if len(blocking) > 0 {
				httpx.WriteError(w, http.StatusBadRequest,
					"quota_unit cannot be changed while quota rules exist in "+strings.Join(blocking, ", "))
				return
			}
		}
		if req.DefaultTokenQuotaRules != nil {
			normalized, err := normalizeRulesJSON("default_token_quota_rules", *req.DefaultTokenQuotaRules, targetUnit)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["default_token_quota_rules"] = normalized
		}
		if req.GlobalTokenQuotaRules != nil {
			normalized, err := normalizeRulesJSON("global_token_quota_rules", *req.GlobalTokenQuotaRules, targetUnit)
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
		httpx.WriteJSON(w, http.StatusOK, toSettingsResponse(st))
	}
}

func toSettingsResponse(st *model.Setting) settingsResponse {
	return settingsResponse{
		DefaultTokenQuotaRules:    st.DefaultTokenQuotaRules,
		GlobalTokenQuotaRules:     st.GlobalTokenQuotaRules,
		QuotaUnit:                 quotaUnitOrDefault(st.QuotaUnit),
		GlobalQuotaScope:          st.GlobalQuotaScope,
		GlobalRPMLimit:            st.GlobalRPMLimit,
		GlobalTPMLimit:            st.GlobalTPMLimit,
		GlobalMaxParallelRequests: st.GlobalMaxParallelRequests,
		UserKeyLimit:              st.UserKeyLimit,
		PlatformCurrency:          st.PlatformCurrency,
	}
}

// quotaUnitOrDefault 把存量空值回退为缺省 token，避免对外暴露空单位。
func quotaUnitOrDefault(unit string) string {
	if unit == "" {
		return model.QuotaUnitToken
	}
	return unit
}

// normalizeRulesJSON 校验并规范化配额规则文本。
//
// 入参必须是非空的 JSON 数组文本（拒绝空串、null 与非数组），并通过 quota.NormalizeRules
// 完成规则级校验（重复 mode、limit<-1、end<=start、custom start 自动填充）与规范化序列化；
// 同时要求每条规则的有效计量单位与全局预算单位 unit 一致。
func normalizeRulesJSON(name, raw, unit string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%s must not be empty (use [] for explicit unlimited)", name)
	}
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &arr); err != nil || arr == nil {
		return "", fmt.Errorf("%s must be a valid JSON array", name)
	}
	normalized, err := quota.NormalizeRulesForUnit(trimmed, unit)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return normalized, nil
}

// currentQuotaUnit 读取当前全局预算计量单位；存量空值按缺省 token 处理。
func currentQuotaUnit(ctx context.Context, store *model.Store) (string, error) {
	st, err := store.GetSettings(ctx)
	if err != nil {
		return "", err
	}
	if st.QuotaUnit == "" {
		return model.QuotaUnitToken, nil
	}
	return st.QuotaUnit, nil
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
	if before.QuotaUnit != after.QuotaUnit {
		changes = append(changes, auditChange{
			Field:  "quota_unit",
			Before: before.QuotaUnit,
			After:  after.QuotaUnit,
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
	return changes
}
