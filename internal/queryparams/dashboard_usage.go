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

package queryparams

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"aigate/internal/model"
)

// ParseUsageDashboardFilter 解析用量看板查询参数。
// 实体过滤与 endpoint 用参数是否出现来区分「未传」与显式 0/空串；非法值返回英文错误。
func ParseUsageDashboardFilter(r *http.Request) (model.UsageDashboardFilter, error) {
	q := r.URL.Query()
	f := model.UsageDashboardFilter{
		GroupBy: "date",
		Sort:    "cost",
		Order:   "desc",
		Limit:   DefaultPageSize,
	}
	if v := strings.TrimSpace(q.Get("group_by")); v != "" {
		switch v {
		case "date", "model", "key", "user", "group", "endpoint", "agent", "status_code":
			f.GroupBy = v
		default:
			return f, fmt.Errorf("invalid group_by")
		}
	}
	if v := strings.TrimSpace(q.Get("start")); v != "" {
		d, err := model.ParseDateLabel(v)
		if err != nil {
			return f, fmt.Errorf("invalid start date, want YYYY-MM-DD")
		}
		f.StartDate = &d
	}
	if v := strings.TrimSpace(q.Get("end")); v != "" {
		d, err := model.ParseDateLabel(v)
		if err != nil {
			return f, fmt.Errorf("invalid end date, want YYYY-MM-DD")
		}
		f.EndDate = &d
	}
	if f.StartDate != nil && f.EndDate != nil && f.StartDate.After(*f.EndDate) {
		return f, fmt.Errorf("invalid date range: start is after end")
	}
	if v := strings.TrimSpace(q.Get("sort")); v != "" {
		switch v {
		case "cost", "requests", "tokens", "success_rate", "dimension":
			f.Sort = v
		default:
			return f, fmt.Errorf("invalid sort")
		}
	}
	if v := strings.TrimSpace(q.Get("order")); v != "" {
		switch v {
		case "asc", "desc":
			f.Order = v
		default:
			return f, fmt.Errorf("invalid order")
		}
	}
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return f, fmt.Errorf("invalid limit")
		}
		if n > MaxPageSize {
			n = MaxPageSize
		}
		f.Limit = n
	}
	if v := strings.TrimSpace(q.Get("offset")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return f, fmt.Errorf("invalid offset")
		}
		f.Offset = n
	}
	var err error
	if f.ProviderModelID, err = parseDashboardUintQuery(q, "provider_model_id"); err != nil {
		return f, err
	}
	if f.ServiceModelID, err = parseDashboardUintQuery(q, "service_model_id"); err != nil {
		return f, err
	}
	if f.APIKeyID, err = parseDashboardUintQuery(q, "api_key_id"); err != nil {
		return f, err
	}
	if f.UserID, err = parseDashboardUintQuery(q, "user_id"); err != nil {
		return f, err
	}
	if f.GroupID, err = parseDashboardUintQuery(q, "group_id"); err != nil {
		return f, err
	}
	if q.Has("endpoint") {
		v := q.Get("endpoint")
		f.Endpoint = &v
	}
	if q.Has("agent") {
		v := q.Get("agent")
		f.Agent = &v
	}
	if err := validateDashboardFilterCombination(f); err != nil {
		return f, err
	}
	return f, nil
}

// parseDashboardUintQuery 解析按出现与否判断的数值过滤参数。
func parseDashboardUintQuery(q url.Values, name string) (*uint, error) {
	if !q.Has(name) {
		return nil, nil
	}
	s := strings.TrimSpace(q.Get(name))
	if s == "" {
		return nil, fmt.Errorf("invalid %s", name)
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid %s", name)
	}
	v := uint(n)
	return &v, nil
}

// validateDashboardFilterCombination 校验单表过滤组合（不支持跨类实体过滤）。
func validateDashboardFilterCombination(f model.UsageDashboardFilter) error {
	modelFilter := f.ProviderModelID != nil || f.ServiceModelID != nil
	keyFilter := f.APIKeyID != nil
	userFilter := f.UserID != nil
	groupFilter := f.GroupID != nil
	agentFilter := f.Agent != nil
	classes := 0
	for _, present := range []bool{modelFilter, keyFilter, userFilter, groupFilter} {
		if present {
			classes++
		}
	}
	switch f.GroupBy {
	case "date":
		if agentFilter && (modelFilter || keyFilter || groupFilter) {
			return fmt.Errorf("invalid filter combination for group_by=date")
		}
		if classes > 1 {
			return fmt.Errorf("invalid filter combination for group_by=date")
		}
	case "model":
		if keyFilter || userFilter || groupFilter || agentFilter {
			return fmt.Errorf("invalid filter combination for group_by=model")
		}
	case "key":
		if modelFilter || userFilter || groupFilter || agentFilter {
			return fmt.Errorf("invalid filter combination for group_by=key")
		}
	case "user":
		if modelFilter || keyFilter || groupFilter || agentFilter {
			return fmt.Errorf("invalid filter combination for group_by=user")
		}
	case "group":
		if modelFilter || keyFilter || userFilter || agentFilter {
			return fmt.Errorf("invalid filter combination for group_by=group")
		}
	case "agent":
		if modelFilter || keyFilter || userFilter || groupFilter {
			return fmt.Errorf("invalid filter combination for group_by=agent")
		}
	case "endpoint", "status_code":
		if classes > 0 || agentFilter {
			return fmt.Errorf("invalid filter combination for group_by=%s", f.GroupBy)
		}
	}
	return nil
}
