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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"strings"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/notify"
	"github.com/tencentcloud/aigate/internal/quota"
)

// 全局配额作用域取值。
const (
	quotaScopeSite  = "site"
	quotaScopeGroup = "group"
)

// errQuotaUnitRulesExist 是切换配额单位时规则作用域冲突的哨兵，由调用方映射为固定英文文案。
var errQuotaUnitRulesExist = errors.New("quota_unit change conflicts with existing quota rules")

// quotaUnitSwitchIgnoredScopes 返回本次请求显式提供了的 settings 规则字段：
// 这些字段随后按新单位重校验，不应阻止单位切换。
func quotaUnitSwitchIgnoredScopes(req *settingsUpdateRequest) map[string]struct{} {
	ignored := make(map[string]struct{}, 2)
	if req.DefaultTokenQuotaRules != nil {
		ignored[model.QuotaRuleFieldSettingsDefault] = struct{}{}
	}
	if req.GlobalTokenQuotaRules != nil {
		ignored[model.QuotaRuleFieldSettingsGlobal] = struct{}{}
	}
	return ignored
}

// blockingQuotaRuleScopes 找出仍有规则、且不属于本次请求显式覆盖字段的作用域（保序）。
func blockingQuotaRuleScopes(scopes []model.QuotaRuleScope, ignored map[string]struct{}) []string {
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
	return blocking
}

// updateSettingsWithQuotaUnitGuard 把「切换前的规则作用域检查」与 settings 写入放进同一事务，
// 并在写入后复查：窗口内落地的规则写会让整笔更新回滚，避免留下混合单位导致进程拒绝启动。
// 返回冲突作用域文案供调用方拼固定英文错误。
func updateSettingsWithQuotaUnitGuard(
	ctx context.Context, store *model.Store, fields map[string]any, ignored map[string]struct{},
) (*model.Setting, string, error) {
	var st *model.Setting
	conflict := ""
	err := store.WithTx(ctx, func(tx *model.Store) error {
		scopes, err := tx.ListQuotaRuleScopes(ctx)
		if err != nil {
			return err
		}
		if blocking := blockingQuotaRuleScopes(scopes, ignored); len(blocking) > 0 {
			conflict = strings.Join(blocking, ", ")
			return errQuotaUnitRulesExist
		}
		st, err = tx.UpdateSettings(ctx, fields)
		if err != nil {
			return err
		}
		// 写后复查与写入同一事务：冲突时返回哨兵让 GORM 回滚，绝不吞掉 store 错误。
		scopes, err = tx.ListQuotaRuleScopes(ctx)
		if err != nil {
			return err
		}
		if blocking := blockingQuotaRuleScopes(scopes, ignored); len(blocking) > 0 {
			conflict = strings.Join(blocking, ", ")
			return errQuotaUnitRulesExist
		}
		return nil
	})
	return st, conflict, err
}

// legacyUARule 是旧 agent_ua_rules 字段的对外规则形状，严格只输出 pattern 与 name 键。
type legacyUARule struct {
	Pattern string `json:"pattern"`
	Name    string `json:"name,omitempty"`
}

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
	// AgentUARules 旧版 User-Agent 规则视图（只含 pattern/name，不含非 User-Agent 头与 system_prompt 规则）。
	AgentUARules []legacyUARule `json:"agent_ua_rules"`
	// AgentIdentifyRules 完整 Agent 识别规则（含来源与请求头名）；未初始化时以空数组返回，不返回 null。
	AgentIdentifyRules []agentua.Rule `json:"agent_identify_rules"`
	// AgentWorkdirRules 工作目录抽取规则（按 Agent 绑定正则）；未初始化时以空数组返回，不返回 null。
	AgentWorkdirRules []agentua.WorkdirRule `json:"agent_workdir_rules"`
	// SessionIdentifyRules 会话与父会话识别规则（按 Agent 作用域绑定请求头）；未初始化时以空数组返回。
	SessionIdentifyRules []agentua.SessionRule `json:"session_identify_rules"`
	// SMTP 邮件通知配置；smtp_password 只写不读，仅暴露是否已设置。
	SMTPHost        string `json:"smtp_host"`
	SMTPPort        int    `json:"smtp_port"`
	SMTPUsername    string `json:"smtp_username"`
	SMTPPasswordSet bool   `json:"smtp_password_set"`
	SMTPFrom        string `json:"smtp_from"`
	SMTPSecurity    string `json:"smtp_security"`
	PublicBaseURL   string `json:"public_base_url"`
	// OIDC 单点登录配置；oidc_client_secret 只写不读，仅暴露是否已设置。
	OIDCEnabled         bool   `json:"oidc_enabled"`
	OIDCIssuerURL       string `json:"oidc_issuer_url"`
	OIDCClientID        string `json:"oidc_client_id"`
	OIDCClientSecretSet bool   `json:"oidc_client_secret_set"`
	OIDCDisplayName     string `json:"oidc_display_name"`
	// 成本告警配置：开关、预算消耗阈值（百分比）、消耗突增倍数与最小金额门槛。
	CostAlertEnabled         bool    `json:"cost_alert_enabled"`
	CostBurnThresholdPercent int     `json:"cost_burn_threshold_percent"`
	CostSpikeMultiplier      float64 `json:"cost_spike_multiplier"`
	CostSpikeMinAmount       int64   `json:"cost_spike_min_amount"`
}

// scopedSettingsResponse 是部门作用域下 GET /admin/settings 的精简响应：
// 仅含 Summary 页展示配额与金额所需的 3 个字段，字段名与前端 Settings 类型一致。
type scopedSettingsResponse struct {
	DefaultTokenQuotaRules string `json:"default_token_quota_rules"`
	QuotaUnit              string `json:"quota_unit"`
	PlatformCurrency       string `json:"platform_currency"`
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
	// AgentIdentifyRules 新版完整识别规则 JSON 数组；非 nil 时优先于旧字段 AgentUARules。
	AgentIdentifyRules json.RawMessage `json:"agent_identify_rules"`
	// AgentUARules 旧版兼容字段，仅接受 User-Agent header 规则；RawMessage 用于区分「未传」（nil）与显式 null（"null"）。
	AgentUARules  json.RawMessage `json:"agent_ua_rules"`
	SMTPHost      *string         `json:"smtp_host"`
	SMTPPort      *int            `json:"smtp_port"`
	SMTPUsername  *string         `json:"smtp_username"`
	SMTPPassword  *string         `json:"smtp_password"`
	SMTPFrom      *string         `json:"smtp_from"`
	SMTPSecurity  *string         `json:"smtp_security"`
	PublicBaseURL *string         `json:"public_base_url"`
	// AgentWorkdirRules 工作目录规则 JSON 数组；RawMessage 用于区分「未传」（nil）与显式 null（"null"）。
	AgentWorkdirRules json.RawMessage `json:"agent_workdir_rules"`
	// SessionIdentifyRules 会话识别规则 JSON 数组；RawMessage 用于区分「未传」（nil）与显式 null（"null"）。
	SessionIdentifyRules json.RawMessage `json:"session_identify_rules"`
	// OIDC 单点登录配置；指针用于区分「未传」与零值。
	OIDCEnabled      *bool   `json:"oidc_enabled"`
	OIDCIssuerURL    *string `json:"oidc_issuer_url"`
	OIDCClientID     *string `json:"oidc_client_id"`
	OIDCClientSecret *string `json:"oidc_client_secret"`
	OIDCDisplayName  *string `json:"oidc_display_name"`
	// 成本告警配置；指针用于区分「未传」与零值。
	CostAlertEnabled         *bool    `json:"cost_alert_enabled"`
	CostBurnThresholdPercent *int     `json:"cost_burn_threshold_percent"`
	CostSpikeMultiplier      *float64 `json:"cost_spike_multiplier"`
	CostSpikeMinAmount       *int64   `json:"cost_spike_min_amount"`
}

func handleGetSettings(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, ok := requestScope(w, r)
		if !ok {
			return
		}
		st, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		if !scope.all {
			// 直接从原始设置行组装精简响应：不经过完整响应，避免泄露 SMTP、
			// agent_ua_rules、public_base_url 等其它全局设置；存量空单位按 token 回退。
			httpx.WriteJSON(w, http.StatusOK, scopedSettingsResponse{
				DefaultTokenQuotaRules: st.DefaultTokenQuotaRules,
				QuotaUnit:              quotaUnitOrDefault(st.QuotaUnit),
				PlatformCurrency:       st.PlatformCurrency,
			})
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
// 改动 User-Agent 或工作目录规则后同步刷新规则引擎快照。
func handleUpdateSettings(store *model.Store, src *billing.StoreSource, agentUA *agentua.Engine) http.HandlerFunc {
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
		// 成本告警字段先整体校验范围，再写入待更新字段，避免非法值部分落库。
		if req.CostBurnThresholdPercent != nil {
			if *req.CostBurnThresholdPercent < 1 || *req.CostBurnThresholdPercent > 100 {
				httpx.WriteError(w, http.StatusBadRequest,
					"cost_burn_threshold_percent must be between 1 and 100")
				return
			}
		}
		if req.CostSpikeMultiplier != nil {
			if *req.CostSpikeMultiplier < 1 || *req.CostSpikeMultiplier > 1000 {
				httpx.WriteError(w, http.StatusBadRequest,
					"cost_spike_multiplier must be between 1 and 1000")
				return
			}
		}
		if req.CostSpikeMinAmount != nil && *req.CostSpikeMinAmount < 0 {
			httpx.WriteError(w, http.StatusBadRequest,
				"cost_spike_min_amount must not be negative")
			return
		}
		if req.CostAlertEnabled != nil {
			fields["cost_alert_enabled"] = *req.CostAlertEnabled
		}
		if req.CostBurnThresholdPercent != nil {
			fields["cost_burn_threshold_percent"] = *req.CostBurnThresholdPercent
		}
		if req.CostSpikeMultiplier != nil {
			fields["cost_spike_multiplier"] = *req.CostSpikeMultiplier
		}
		if req.CostSpikeMinAmount != nil {
			fields["cost_spike_min_amount"] = *req.CostSpikeMinAmount
		}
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
		ignored := quotaUnitSwitchIgnoredScopes(&req)
		if targetUnit != effectiveUnit {
			scopes, err := store.ListQuotaRuleScopes(r.Context())
			if err != nil {
				writeInternalError(w, err)
				return
			}
			blocking := blockingQuotaRuleScopes(scopes, ignored)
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
		if req.AgentIdentifyRules != nil {
			rules, err := agentua.DecodeIdentifyRules(req.AgentIdentifyRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["agent_identify_rules"] = agentua.MarshalRules(rules)
		} else if req.AgentUARules != nil {
			// 旧字段只接受 User-Agent 规则，避免旧客户端把 system_prompt/自定义头规则写入后语义丢失。
			var rawItems []struct {
				Source string `json:"source"`
				Header string `json:"header"`
			}
			if err := json.Unmarshal(req.AgentUARules, &rawItems); err == nil {
				for i, item := range rawItems {
					if (item.Source != "" && !strings.EqualFold(item.Source, agentua.SourceHeader)) ||
						(item.Header != "" && !strings.EqualFold(item.Header, agentua.DefaultHeaderName)) {
						httpx.WriteError(w, http.StatusBadRequest,
							fmt.Sprintf("agent_ua_rules[%d]: only User-Agent header rules are accepted in agent_ua_rules; use agent_identify_rules instead", i))
						return
					}
				}
			}
			incoming, err := agentua.DecodeRules(req.AgentUARules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			// 合并到当前识别规则（保留 prompt 与自定义头规则并把兜底放最后），只写新列、不写旧列。
			currentRaw := before.AgentIdentifyRules
			if currentRaw == "" {
				currentRaw = string(agentua.DefaultIdentifyRulesJSON())
			}
			currentRules, err := agentua.DecodeIdentifyRules([]byte(currentRaw))
			if err != nil {
				writeInternalError(w, err)
				return
			}
			merged := agentua.ReplaceUserAgentRules(currentRules, incoming)
			// 合并保留的非 UA 规则后仍须满足总条数上限等约束，避免超限落库后 Reload 失败污染设置读取。
			if _, err := agentua.CompileRules(merged); err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["agent_identify_rules"] = agentua.MarshalRules(merged)
		}
		if req.AgentWorkdirRules != nil {
			rules, err := agentua.DecodeWorkdirRules(req.AgentWorkdirRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["agent_workdir_rules"] = agentua.MarshalWorkdirRules(rules)
		}
		if req.SessionIdentifyRules != nil {
			rules, err := agentua.DecodeSessionRules(req.SessionIdentifyRules)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
			fields["session_identify_rules"] = agentua.MarshalSessionRules(rules)
		}

		// SMTP 配置按「当前配置 + 本次字段」构造候选态整体校验，校验失败不落库。
		// 仅在本次请求涉及 SMTP 字段时才校验：无关字段更新不得读取或解密已保存密码，
		// 否则主密钥不匹配/旧密码密文损坏会让设置更新都失败。
		// 候选态从原始设置行构造，已保存密码只按「是否存在」参与校验、不解密。
		smtpSubmitted := req.SMTPHost != nil || req.SMTPPort != nil || req.SMTPUsername != nil ||
			req.SMTPPassword != nil || req.SMTPFrom != nil || req.SMTPSecurity != nil || req.PublicBaseURL != nil
		// 密码只在非空时更新；空串/省略保持原明文，避免误清空。
		newPassword := ""
		if req.SMTPPassword != nil && *req.SMTPPassword != "" {
			newPassword = *req.SMTPPassword
		}
		if smtpSubmitted {
			candidate := model.SMTPSettings{
				Host:          before.SMTPHost,
				Port:          before.SMTPPort,
				Username:      before.SMTPUsername,
				Password:      newPassword,
				From:          before.SMTPFrom,
				Security:      before.SMTPSecurity,
				PublicBaseURL: before.PublicBaseURL,
			}
			if req.SMTPHost != nil {
				host := strings.TrimSpace(*req.SMTPHost)
				candidate.Host = host
				fields["smtp_host"] = host
			}
			if req.SMTPPort != nil {
				candidate.Port = *req.SMTPPort
				fields["smtp_port"] = *req.SMTPPort
			}
			if req.SMTPUsername != nil {
				username := strings.TrimSpace(*req.SMTPUsername)
				candidate.Username = username
				fields["smtp_username"] = username
			}
			if req.SMTPFrom != nil {
				from := strings.TrimSpace(*req.SMTPFrom)
				candidate.From = from
				fields["smtp_from"] = from
			}
			if req.SMTPSecurity != nil {
				security := strings.TrimSpace(*req.SMTPSecurity)
				candidate.Security = security
				fields["smtp_security"] = security
			}
			if req.PublicBaseURL != nil {
				baseURL := strings.TrimRight(strings.TrimSpace(*req.PublicBaseURL), "/")
				candidate.PublicBaseURL = baseURL
				fields["public_base_url"] = baseURL
			}
			if err := notify.ValidateSMTPSettingsCandidate(&candidate, newPassword != "" || before.SMTPPassword != ""); err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		// OIDC 配置与 SMTP 同理：按「当前配置 + 本次字段」构造候选态整体校验，校验失败不落库。
		// 仅在本次请求涉及 OIDC 字段或 public_base_url 时才校验：无关字段更新不得因已存配置失效而失败。
		// 候选态只按「是否已有密钥」参与校验，不读取或解密已保存密钥。
		oidcSubmitted := req.OIDCEnabled != nil || req.OIDCIssuerURL != nil || req.OIDCClientID != nil ||
			req.OIDCClientSecret != nil || req.OIDCDisplayName != nil || req.PublicBaseURL != nil
		// 客户端密钥只在非空时更新；空串/省略保持原值，避免误清空。
		newOIDCSecret := ""
		if req.OIDCClientSecret != nil && *req.OIDCClientSecret != "" {
			newOIDCSecret = *req.OIDCClientSecret
		}
		if oidcSubmitted {
			candidate := oidcSettingsCandidate{
				Enabled:       before.OIDCEnabled,
				IssuerURL:     before.OIDCIssuerURL,
				ClientID:      before.OIDCClientID,
				DisplayName:   before.OIDCDisplayName,
				PublicBaseURL: before.PublicBaseURL,
				HasSecret:     before.OIDCClientSecret != "",
			}
			if req.OIDCEnabled != nil {
				candidate.Enabled = *req.OIDCEnabled
				fields["oidc_enabled"] = *req.OIDCEnabled
			}
			if req.OIDCIssuerURL != nil {
				issuerURL := strings.TrimSpace(*req.OIDCIssuerURL)
				candidate.IssuerURL = issuerURL
				fields["oidc_issuer_url"] = issuerURL
			}
			if req.OIDCClientID != nil {
				clientID := strings.TrimSpace(*req.OIDCClientID)
				candidate.ClientID = clientID
				fields["oidc_client_id"] = clientID
			}
			if req.OIDCDisplayName != nil {
				displayName := strings.TrimSpace(*req.OIDCDisplayName)
				candidate.DisplayName = displayName
				fields["oidc_display_name"] = displayName
			}
			if req.OIDCClientSecret != nil && newOIDCSecret != "" {
				candidate.HasSecret = true
			}
			if req.PublicBaseURL != nil {
				// public_base_url 字段已由 SMTP 段写入 fields，这里只同步候选态。
				candidate.PublicBaseURL = strings.TrimRight(strings.TrimSpace(*req.PublicBaseURL), "/")
			}
			if err := validateOIDCSettingsCandidate(candidate); err != nil {
				httpx.WriteError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		if newOIDCSecret != "" {
			sealed, err := crypto.Seal(newOIDCSecret)
			if err != nil {
				writeInternalError(w, err)
				return
			}
			fields["oidc_client_secret"] = sealed
		}
		if newPassword != "" {
			sealed, err := crypto.Seal(newPassword)
			if err != nil {
				writeInternalError(w, err)
				return
			}
			fields["smtp_password"] = sealed
		}
		var st *model.Setting
		if targetUnit != effectiveUnit {
			var conflict string
			st, conflict, err = updateSettingsWithQuotaUnitGuard(r.Context(), store, fields, ignored)
			if errors.Is(err, errQuotaUnitRulesExist) {
				httpx.WriteError(w, http.StatusBadRequest,
					"quota_unit cannot be changed while quota rules exist in "+conflict)
				return
			}
		} else {
			st, err = store.UpdateSettings(r.Context(), fields)
		}
		if err != nil {
			writeInternalError(w, err)
			return
		}
		beforeCopy := *before
		afterCopy := *st
		beforeCopy.AgentUARules = userAgentSubsetColumnJSON(firstNonEmpty(before.AgentIdentifyRules, before.AgentUARules))
		afterCopy.AgentUARules = userAgentSubsetColumnJSON(firstNonEmpty(st.AgentIdentifyRules, st.AgentUARules))
		setAudit(r, auditActionUpdate, auditResourceSettings, 0, "settings",
			settingsAuditChanges(&beforeCopy, &afterCopy)...)
		// 结算币种是独立缓存的；其余字段变更时该失效是无害的幂等操作。
		if req.PlatformCurrency != nil {
			invalidatePlatformCurrency(src)
		}
		if (req.AgentIdentifyRules != nil || req.AgentUARules != nil || req.AgentWorkdirRules != nil || req.SessionIdentifyRules != nil) && agentUA != nil {
			if err := agentUA.Reload(r.Context()); err != nil {
				logger.Error("user-agent rules reload failed after admin write", "error", err)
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
// 优先读取 agent_identify_rules 新列；为空（未 seed 的兼容环境）时回退读取旧 agent_ua_rules 列。
func toSettingsResponse(st *model.Setting) (settingsResponse, error) {
	rules := []agentua.Rule{}
	if st.AgentIdentifyRules != "" {
		var err error
		rules, err = agentua.DecodeIdentifyRules([]byte(st.AgentIdentifyRules))
		if err != nil {
			return settingsResponse{}, err
		}
	} else if st.AgentUARules != "" {
		var err error
		rules, err = agentua.DecodeRules([]byte(st.AgentUARules))
		if err != nil {
			return settingsResponse{}, err
		}
	}
	if rules == nil {
		rules = []agentua.Rule{}
	}
	workdirRules := []agentua.WorkdirRule{}
	if st.AgentWorkdirRules != "" {
		var err error
		workdirRules, err = agentua.DecodeWorkdirRules([]byte(st.AgentWorkdirRules))
		if err != nil {
			return settingsResponse{}, err
		}
	}
	if workdirRules == nil {
		workdirRules = []agentua.WorkdirRule{}
	}
	sessionRules := []agentua.SessionRule{}
	if st.SessionIdentifyRules != "" {
		var err error
		sessionRules, err = agentua.DecodeSessionRules([]byte(st.SessionIdentifyRules))
		if err != nil {
			return settingsResponse{}, err
		}
	}
	if sessionRules == nil {
		sessionRules = []agentua.SessionRule{}
	}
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
		AgentUARules:              userAgentLegacyRules(rules),
		AgentIdentifyRules:        rules,
		AgentWorkdirRules:         workdirRules,
		SessionIdentifyRules:      sessionRules,
		SMTPHost:                  st.SMTPHost,
		SMTPPort:                  st.SMTPPort,
		SMTPUsername:              st.SMTPUsername,
		SMTPPasswordSet:           st.SMTPPassword != "",
		SMTPFrom:                  st.SMTPFrom,
		SMTPSecurity:              st.SMTPSecurity,
		PublicBaseURL:             st.PublicBaseURL,
		OIDCEnabled:               st.OIDCEnabled,
		OIDCIssuerURL:             st.OIDCIssuerURL,
		OIDCClientID:              st.OIDCClientID,
		OIDCClientSecretSet:       st.OIDCClientSecret != "",
		OIDCDisplayName:           st.OIDCDisplayName,
		CostAlertEnabled:          st.CostAlertEnabled,
		CostBurnThresholdPercent:  st.CostBurnThresholdPercent,
		CostSpikeMultiplier:       st.CostSpikeMultiplier,
		CostSpikeMinAmount:        st.CostSpikeMinAmount,
	}, nil
}

// oidcSettingsCandidate 是 OIDC 配置候选态：当前已保存配置叠加本次请求字段，
// 用于整体校验；HasSecret 只表示是否已有客户端密钥，不携带密钥内容。
type oidcSettingsCandidate struct {
	Enabled       bool
	IssuerURL     string
	ClientID      string
	DisplayName   string
	PublicBaseURL string
	HasSecret     bool
}

// validateOIDCSettingsCandidate 校验 OIDC 配置候选态：先校验已提供字段的格式与长度，
// 再在启用时要求必填项齐全且 public_base_url 已配置。
func validateOIDCSettingsCandidate(c oidcSettingsCandidate) error {
	if c.IssuerURL != "" {
		u, err := url.Parse(c.IssuerURL)
		valid := err == nil
		if valid {
			scheme := strings.ToLower(u.Scheme)
			host := u.Hostname()
			valid = host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" &&
				(scheme == "https" || (scheme == "http" && (host == "localhost" || host == "127.0.0.1")))
		}
		if !valid {
			return errors.New("oidc_issuer_url must be an https URL")
		}
	}
	if c.PublicBaseURL != "" {
		u, err := url.Parse(c.PublicBaseURL)
		valid := err == nil
		if valid {
			scheme := strings.ToLower(u.Scheme)
			valid = (scheme == "http" || scheme == "https") && u.Host != "" && u.RawQuery == "" && u.Fragment == ""
		}
		if !valid {
			return errors.New("public_base_url must be an http(s) URL")
		}
	}
	if len(c.IssuerURL) > 512 {
		return errors.New("oidc_issuer_url is too long")
	}
	if len(c.ClientID) > 255 {
		return errors.New("oidc_client_id is too long")
	}
	if len(c.DisplayName) > 64 {
		return errors.New("oidc_display_name is too long")
	}
	if c.Enabled && (c.IssuerURL == "" || c.ClientID == "" || !c.HasSecret) {
		return errors.New("oidc_issuer_url, oidc_client_id and oidc_client_secret are required when oidc_enabled is true")
	}
	if c.Enabled && c.PublicBaseURL == "" {
		return errors.New("public_base_url is required when oidc_enabled is true")
	}
	if c.Enabled && c.PublicBaseURL != "" {
		u, err := url.Parse(c.PublicBaseURL)
		if err == nil && strings.TrimRight(u.Path, "/") != "" {
			return errors.New("public_base_url must not contain a path when oidc is enabled")
		}
	}
	return nil
}

// userAgentLegacyRules 从完整识别规则中筛出 User-Agent header 规则并转为旧响应形状，恒返回非 nil 切片。
func userAgentLegacyRules(rules []agentua.Rule) []legacyUARule {
	out := make([]legacyUARule, 0, len(rules))
	for _, r := range rules {
		isHeader := r.Source == "" || strings.EqualFold(r.Source, agentua.SourceHeader)
		isUA := r.Header == "" || strings.EqualFold(r.Header, agentua.DefaultHeaderName)
		if isHeader && isUA {
			out = append(out, legacyUARule{Pattern: r.Pattern, Name: r.Name})
		}
	}
	return out
}

// userAgentSubsetColumnJSON 把规则列 JSON 归一化为仅含 User-Agent 规则（legacyUARule 格式）的紧凑 JSON，
// 供审计前后副本比较使用；空串按空数组处理，解析或序列化失败回退为 "[]"。
func userAgentSubsetColumnJSON(rawRules string) string {
	rules := []agentua.Rule{}
	if strings.TrimSpace(rawRules) != "" {
		parsed, err := agentua.DecodeIdentifyRules([]byte(rawRules))
		if err != nil {
			return "[]"
		}
		rules = parsed
	}
	b, err := json.Marshal(userAgentLegacyRules(rules))
	if err != nil {
		return "[]"
	}
	return string(b)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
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

// boundedAuditRulesValue 约束规则字段写入审计 changes_json 的体积：
// ≤1024 字节保留原文（小配置可直接阅读全文）；超过时返回「条数 + SHA256 + 前 160 字节预览」
// 的定长摘要（字符串本身 <300B），避免大规则集 before/after 叠加超出 MySQL TEXT（65,535B）
// 列上限导致审计 INSERT 失败被静默丢弃。
func boundedAuditRulesValue(rawJSON string) string {
	if len(rawJSON) <= 1024 {
		return rawJSON
	}
	count := -1
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(rawJSON), &items); err == nil {
		count = len(items)
	}
	sum := sha256.Sum256([]byte(rawJSON))
	preview := strings.ToValidUTF8(rawJSON[:160], "")
	return fmt.Sprintf("rules-summary: count=%d sha256=%x preview=%s", count, sum[:], preview)
}

// settingsAuditChanges 逐字段比较更新前后的全局设置，只记录实际变化项。
func settingsAuditChanges(before, after *model.Setting) []auditChange {
	changes := make([]auditChange, 0, 16)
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
	if before.AgentUARules != after.AgentUARules {
		changes = append(changes, auditChange{
			Field:  "agent_ua_rules",
			Before: boundedAuditRulesValue(before.AgentUARules),
			After:  boundedAuditRulesValue(after.AgentUARules),
		})
	}
	if before.AgentIdentifyRules != after.AgentIdentifyRules {
		changes = append(changes, auditChange{
			Field:  "agent_identify_rules",
			Before: boundedAuditRulesValue(before.AgentIdentifyRules),
			After:  boundedAuditRulesValue(after.AgentIdentifyRules),
		})
	}
	if before.AgentWorkdirRules != after.AgentWorkdirRules {
		changes = append(changes, auditChange{
			Field:  "agent_workdir_rules",
			Before: boundedAuditRulesValue(before.AgentWorkdirRules),
			After:  boundedAuditRulesValue(after.AgentWorkdirRules),
		})
	}
	if before.SessionIdentifyRules != after.SessionIdentifyRules {
		changes = append(changes, auditChange{
			Field:  "session_identify_rules",
			Before: boundedAuditRulesValue(before.SessionIdentifyRules),
			After:  boundedAuditRulesValue(after.SessionIdentifyRules),
		})
	}
	if before.SMTPHost != after.SMTPHost {
		changes = append(changes, auditChange{
			Field:  "smtp_host",
			Before: before.SMTPHost,
			After:  after.SMTPHost,
		})
	}
	if before.SMTPPort != after.SMTPPort {
		changes = append(changes, auditChange{
			Field:  "smtp_port",
			Before: before.SMTPPort,
			After:  after.SMTPPort,
		})
	}
	if before.SMTPUsername != after.SMTPUsername {
		changes = append(changes, auditChange{
			Field:  "smtp_username",
			Before: before.SMTPUsername,
			After:  after.SMTPUsername,
		})
	}
	// 密码永不以明文/密文形式进入审计，只记录发生过变更。
	if before.SMTPPassword != after.SMTPPassword {
		changes = append(changes, auditChange{
			Field:  "smtp_password",
			Before: "***",
			After:  "***",
		})
	}
	if before.SMTPFrom != after.SMTPFrom {
		changes = append(changes, auditChange{
			Field:  "smtp_from",
			Before: before.SMTPFrom,
			After:  after.SMTPFrom,
		})
	}
	if before.SMTPSecurity != after.SMTPSecurity {
		changes = append(changes, auditChange{
			Field:  "smtp_security",
			Before: before.SMTPSecurity,
			After:  after.SMTPSecurity,
		})
	}
	if before.PublicBaseURL != after.PublicBaseURL {
		changes = append(changes, auditChange{
			Field:  "public_base_url",
			Before: before.PublicBaseURL,
			After:  after.PublicBaseURL,
		})
	}
	if before.OIDCEnabled != after.OIDCEnabled {
		changes = append(changes, auditChange{
			Field:  "oidc_enabled",
			Before: before.OIDCEnabled,
			After:  after.OIDCEnabled,
		})
	}
	if before.OIDCIssuerURL != after.OIDCIssuerURL {
		changes = append(changes, auditChange{
			Field:  "oidc_issuer_url",
			Before: before.OIDCIssuerURL,
			After:  after.OIDCIssuerURL,
		})
	}
	if before.OIDCClientID != after.OIDCClientID {
		changes = append(changes, auditChange{
			Field:  "oidc_client_id",
			Before: before.OIDCClientID,
			After:  after.OIDCClientID,
		})
	}
	// 客户端密钥永不以明文/密文形式进入审计，只记录发生过变更。
	if before.OIDCClientSecret != after.OIDCClientSecret {
		changes = append(changes, auditChange{
			Field:  "oidc_client_secret",
			Before: "***",
			After:  "***",
		})
	}
	if before.OIDCDisplayName != after.OIDCDisplayName {
		changes = append(changes, auditChange{
			Field:  "oidc_display_name",
			Before: before.OIDCDisplayName,
			After:  after.OIDCDisplayName,
		})
	}
	if before.CostAlertEnabled != after.CostAlertEnabled {
		changes = append(changes, auditChange{
			Field:  "cost_alert_enabled",
			Before: before.CostAlertEnabled,
			After:  after.CostAlertEnabled,
		})
	}
	if before.CostBurnThresholdPercent != after.CostBurnThresholdPercent {
		changes = append(changes, auditChange{
			Field:  "cost_burn_threshold_percent",
			Before: before.CostBurnThresholdPercent,
			After:  after.CostBurnThresholdPercent,
		})
	}
	if before.CostSpikeMultiplier != after.CostSpikeMultiplier {
		changes = append(changes, auditChange{
			Field:  "cost_spike_multiplier",
			Before: before.CostSpikeMultiplier,
			After:  after.CostSpikeMultiplier,
		})
	}
	if before.CostSpikeMinAmount != after.CostSpikeMinAmount {
		changes = append(changes, auditChange{
			Field:  "cost_spike_min_amount",
			Before: before.CostSpikeMinAmount,
			After:  after.CostSpikeMinAmount,
		})
	}
	return changes
}

// testEmailRequest 是测试邮件请求体。
type testEmailRequest struct {
	To string `json:"to"`
}

// handleTestEmail 用当前已保存的 SMTP 配置同步发送一封测试邮件（不写 notifications 表）。
func handleTestEmail(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req testEmailRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		addr, err := mail.ParseAddress(req.To)
		if err != nil || addr.Address == "" {
			httpx.WriteError(w, http.StatusBadRequest, "invalid email address")
			return
		}
		cfg, err := store.GetSMTPSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		if !notify.SMTPConfigured(cfg) {
			httpx.WriteError(w, http.StatusBadRequest, "smtp is not configured")
			return
		}
		if err := notify.SendTestEmail(r.Context(), cfg, addr.Address); err != nil {
			logger.Warn("send test email failed", "error", err)
			httpx.WriteError(w, http.StatusBadGateway, "failed to send test email")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
