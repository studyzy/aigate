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

package quota

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"aigate/internal/model"
)

// SoftAlert 描述一次达到软预算阈值的告警快照。
//
// Scope 取被检查的实体层级（global=Org / group / user / key），而不是规则来源：
// 用户回退到组策略或站点默认规则时，仍按 scope=user、该用户 ID 记录。
// CheckRequest 仅在当前规则窗口首次成功写入去重记录时返回该结构。
type SoftAlert struct {
	Scope       string `json:"scope"`
	ScopeID     uint   `json:"scope_id"`
	RuleIndex   int    `json:"rule_index"`
	Mode        string `json:"mode"`
	Unit        string `json:"unit"`
	Used        int64  `json:"used"`
	SoftLimit   int    `json:"soft_limit"`
	Limit       int    `json:"limit"`
	WindowStart int64  `json:"window_start"`
	WindowEnd   *int64 `json:"window_end,omitempty"`
}

// ResolveOrgRules 读取 Org 级（站点）配额规则 settings.global_token_quota_rules。
// 空串或非法 JSON 视为无规则；DB 读取失败返回 error，由调用方按 fail-open 处理。
func ResolveOrgRules(ctx context.Context, store *model.Store) ([]Rule, error) {
	st, err := store.GetSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("get settings: %w", err)
	}
	rules, _ := ParseRules(st.GlobalTokenQuotaRules)
	return rules, nil
}

// ResolveGroupRules 读取分组共享预算规则 user_groups.global_token_quota_rules。
// groupID 为 0、分组不存在、未配置或非法 JSON 时返回无规则；
// DB 读取失败返回 error，由调用方按 fail-open 处理。
func ResolveGroupRules(ctx context.Context, store *model.Store, groupID uint) ([]Rule, error) {
	if groupID == 0 {
		return nil, nil
	}
	g, err := store.GetGroup(ctx, groupID)
	switch {
	case err == nil:
		rules, _ := ParseRules(g.GlobalTokenQuotaRules)
		return rules, nil
	case model.IsNotFound(err):
		return nil, nil
	default:
		return nil, fmt.Errorf("get group %d: %w", groupID, err)
	}
}

// ResolveUserRules 解析用户/项目的生效规则：个人规则优先，未配置时回退所属分组默认策略，
// 仍无配置时回退站点默认规则。每一层空串或非法 JSON 视为未配置继续回退；
// "[]" 表示显式不限并终止回退。userID 或 groupID 为 0 时跳过对应层。
// DB 读取失败返回 error，由调用方按 fail-open 处理。
func ResolveUserRules(ctx context.Context, store *model.Store, userID, groupID uint) ([]Rule, error) {
	if userID > 0 {
		u, err := store.GetUserByID(ctx, userID)
		switch {
		case err == nil:
			if rules, ok := ParseRules(u.TokenQuotaRules); ok {
				return rules, nil
			}
		case !model.IsNotFound(err):
			return nil, fmt.Errorf("get user %d: %w", userID, err)
		}
	}
	if groupID > 0 {
		g, err := store.GetGroup(ctx, groupID)
		switch {
		case err == nil:
			if rules, ok := ParseRules(g.TokenQuotaRules); ok {
				return rules, nil
			}
		case !model.IsNotFound(err):
			return nil, fmt.Errorf("get group %d: %w", groupID, err)
		}
	}
	return defaultUserRules(ctx, store)
}

// defaultUserRules 返回站点默认用户规则（空串/非法 JSON → 无规则）。
func defaultUserRules(ctx context.Context, store *model.Store) ([]Rule, error) {
	st, err := store.GetSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("get settings: %w", err)
	}
	rules, _ := ParseRules(st.DefaultTokenQuotaRules)
	return rules, nil
}

// ruleUsage 按规则的生效计量单位读取窗口用量：token 规则读 token 总量，
// cost 规则读窗口内平台结算币种纳元金额。
func ruleUsage(
	ctx context.Context,
	rule Rule,
	from time.Time,
	to *time.Time,
	tokens func(ctx context.Context, from time.Time, to *time.Time) (int64, error),
	cost func(ctx context.Context, from time.Time, to *time.Time) (int64, error),
) (int64, error) {
	if rule.EffectiveUnit() == UnitCost {
		if cost == nil {
			return 0, errors.New("cost usage reader not available")
		}
		return cost(ctx, from, to)
	}
	if tokens == nil {
		return 0, errors.New("token usage reader not available")
	}
	return tokens(ctx, from, to)
}

// collectRequestSoftAlerts 在所有硬检查通过后，按 Org → Group → User → Key 逐层
// 检查生效规则的软预算阈值。仅在规则窗口生效、未达硬上限、用量达到阈值且
// 去重记录首次插入成功时返回告警；读取/写入错误只记录警告，不影响请求。
func collectRequestSoftAlerts(
	ctx context.Context,
	store *model.Store,
	key *model.APIKey,
	orgRules, groupRules, userRules, keyRules []Rule,
	now time.Time,
) []SoftAlert {
	var alerts []SoftAlert
	alerts = append(alerts, collectSoftAlerts(ctx, store, kindGlobal, 0, orgRules, now,
		store.SumGlobalTokensInWindow,
		func(ctx context.Context, from time.Time, to *time.Time) (int64, error) {
			return store.SumUsageCostNanosInWindow(ctx, model.UsageFilter{}, from, to)
		})...)
	groupID := key.GroupID
	alerts = append(alerts, collectSoftAlerts(ctx, store, kindGroup, groupID, groupRules, now,
		func(ctx context.Context, from time.Time, to *time.Time) (int64, error) {
			return store.SumGroupTokensInWindow(ctx, groupID, from, to)
		},
		func(ctx context.Context, from time.Time, to *time.Time) (int64, error) {
			return store.SumUsageCostNanosInWindow(ctx, model.UsageFilter{GroupID: groupID}, from, to)
		})...)
	userID := key.UserID
	alerts = append(alerts, collectSoftAlerts(ctx, store, kindUser, userID, userRules, now,
		func(ctx context.Context, from time.Time, to *time.Time) (int64, error) {
			return store.SumUserTokensInWindow(ctx, userID, 0, from, to)
		},
		func(ctx context.Context, from time.Time, to *time.Time) (int64, error) {
			return store.SumUsageCostNanosInWindow(ctx, model.UsageFilter{UserID: userID}, from, to)
		})...)
	alerts = append(alerts, collectSoftAlerts(ctx, store, kindKey, key.ID, keyRules, now,
		func(ctx context.Context, from time.Time, to *time.Time) (int64, error) {
			return store.SumKeyTokensInWindow(ctx, key.ID, from, to)
		},
		func(ctx context.Context, from time.Time, to *time.Time) (int64, error) {
			return store.SumUsageCostNanosInWindow(ctx, model.UsageFilter{APIKeyID: key.ID}, from, to)
		})...)
	return alerts
}

// collectSoftAlerts 检查单个层级生效规则的软预算阈值。规则软阈值必须 > 0，
// 窗口不生效则跳过；cost 规则的阈值按 SoftLimit × billing.NanosPerUnit 纳秒比较。
func collectSoftAlerts(
	ctx context.Context,
	store *model.Store,
	scope string,
	scopeID uint,
	rules []Rule,
	now time.Time,
	tokens func(ctx context.Context, from time.Time, to *time.Time) (int64, error),
	cost func(ctx context.Context, from time.Time, to *time.Time) (int64, error),
) []SoftAlert {
	var alerts []SoftAlert
	for i, rule := range rules {
		if rule.SoftLimit <= 0 {
			continue
		}
		from, to, active := rule.Window(now)
		if !active {
			continue
		}
		used, err := ruleUsage(ctx, rule, from, to, tokens, cost)
		if err != nil {
			slog.Warn("soft quota usage read failed, skipping alert",
				"error", err, "scope", scope, "scope_id", scopeID, "rule_index", i)
			continue
		}
		unit := rule.EffectiveUnit()
		if rule.Limit >= 0 {
			limit := int64(rule.Limit)
			if unit == UnitCost {
				limit = mulNanosSaturating(limit)
			}
			if used >= limit {
				continue
			}
		}
		threshold := int64(rule.SoftLimit)
		if unit == UnitCost {
			threshold = mulNanosSaturating(threshold)
		}
		if used < threshold {
			continue
		}
		created, err := store.RecordQuotaSoftAlert(ctx, &model.QuotaSoftAlert{
			Scope:       scope,
			ScopeID:     scopeID,
			RuleIndex:   i,
			WindowStart: from.Unix(),
		})
		if err != nil {
			slog.Warn("record soft quota alert failed",
				"error", err, "scope", scope, "scope_id", scopeID, "rule_index", i)
			continue
		}
		if !created {
			continue
		}
		alert := SoftAlert{
			Scope:       scope,
			ScopeID:     scopeID,
			RuleIndex:   i,
			Mode:        rule.Mode,
			Unit:        unit,
			Used:        used,
			SoftLimit:   rule.SoftLimit,
			Limit:       rule.Limit,
			WindowStart: from.Unix(),
		}
		if to != nil {
			windowEnd := to.Unix()
			alert.WindowEnd = &windowEnd
		}
		alerts = append(alerts, alert)
	}
	return alerts
}
