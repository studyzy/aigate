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

package model

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
)

// UsageSessionModel 是会话内出现过的上游模型摘要（按 provider、model 去重排序）。
type UsageSessionModel struct {
	Provider string
	Model    string
}

// UsageSessionRow 是会话级聚合行：一个会话 = 同一 session_key 下的全部用量调用。
// 只含摘要，不内联会话内的轮次或调用明细；Agents/Models 恒为非 nil 切片。
type UsageSessionRow struct {
	Key                                              string
	SessionID                                        string
	StartedAt, EndedAt                               time.Time
	APIKeyID, UserID, GroupID                        uint
	TurnCount, CallCount, SuccessCount, FailureCount int
	PromptTokens, CompletionTokens, TotalTokens      int64
	PromptCacheReadTokens, PromptCacheWriteTokens    int64
	CostPlatformNanos                                int64
	Agents                                           []string
	Models                                           []UsageSessionModel
}

// usageSessionPageRow 是选会话页的内部扫描目标。
type usageSessionPageRow struct {
	SessionKey string `gorm:"column:session_key"`
}

// usageSessionOwnerRow 是会话归属调用（最早一条 api_key_id <> 0，全 0 取最早调用）的关键字段。
type usageSessionOwnerRow struct {
	SessionKey string `gorm:"column:session_key"`
	SessionID  string `gorm:"column:session_id"`
	APIKeyID   uint   `gorm:"column:api_key_id"`
	UserID     uint   `gorm:"column:user_id"`
	GroupID    uint   `gorm:"column:group_id"`
}

// usageSessionOwnerKeysSQL 返回按会话级归属筛选命中的会话键子查询（参数化条件）。
//
// 用 ROW_NUMBER() 窗口函数按 session_key 分区一次取出每会话的归属行，再过滤归属字段：
// 不能照搬轮次的逐行相关子查询（会话分区可能是数千调用，会退化成平方级）。
// 归属行判定「最早一条 api_key_id <> 0 的调用；全为 0 时取最早调用」，同时间按 id 升序；
// 该子查询只看整会话调用，不套用调用级筛选，两类条件互不干扰。
func usageSessionOwnerKeysSQL(f UsageFilter) (string, []any) {
	var sql strings.Builder
	sql.WriteString("SELECT session_key FROM (")
	sql.WriteString("SELECT session_key, api_key_id, user_id, group_id, ")
	sql.WriteString("ROW_NUMBER() OVER (PARTITION BY session_key ORDER BY CASE WHEN api_key_id <> 0 THEN 0 ELSE 1 END, created_at ASC, id ASC) AS rn ")
	sql.WriteString("FROM llm_usage_logs WHERE session_key <> ''")
	sql.WriteString(") AS owner_rows WHERE rn = 1")
	args := make([]any, 0, 4)
	if f.UserID > 0 {
		sql.WriteString(" AND user_id = ?")
		args = append(args, f.UserID)
	}
	if len(f.GroupIDs) > 0 {
		sql.WriteString(" AND group_id IN (")
		for i, id := range f.GroupIDs {
			if i > 0 {
				sql.WriteString(", ")
			}
			sql.WriteString("?")
			args = append(args, id)
		}
		sql.WriteString(")")
	} else if f.GroupID > 0 {
		sql.WriteString(" AND group_id = ?")
		args = append(args, f.GroupID)
	}
	if f.APIKeyID > 0 {
		sql.WriteString(" AND api_key_id = ?")
		args = append(args, f.APIKeyID)
	}
	return sql.String(), args
}

// usageSessionAccumulator 流式聚合一个会话的匹配调用，避免把整页调用加载到内存。
type usageSessionAccumulator struct {
	row    UsageSessionRow
	turns  map[string]struct{}
	agents map[string]struct{}
	models map[UsageSessionModel]struct{}
}

// add 累加一条匹配调用：2xx 计成功；tokens/cost 求和；起止时间取 min(created_at)、
// max(created_at+latency)；轮次按 turn_key 去重（空回退 r:<id>）。
func (a *usageSessionAccumulator) add(c *LLMUsageLog) {
	row := &a.row
	if row.CallCount == 0 || c.CreatedAt.Before(row.StartedAt) {
		row.StartedAt = c.CreatedAt
	}
	ended := c.CreatedAt.Add(time.Duration(c.Latency) * time.Millisecond)
	if row.CallCount == 0 || ended.After(row.EndedAt) {
		row.EndedAt = ended
	}
	row.CallCount++
	if c.StatusCode >= 200 && c.StatusCode < 300 {
		row.SuccessCount++
	} else {
		row.FailureCount++
	}
	row.PromptTokens += int64(c.PromptTokens)
	row.CompletionTokens += int64(c.CompletionTokens)
	row.TotalTokens += int64(c.TotalTokens)
	row.PromptCacheReadTokens += int64(c.PromptCacheReadTokens)
	row.PromptCacheWriteTokens += int64(c.PromptCacheWriteTokens)
	row.CostPlatformNanos += c.CostPlatformNanos
	turnKey := c.TurnKey
	if turnKey == "" {
		turnKey = legacyUsageTurnKey(c.ID)
	}
	a.turns[turnKey] = struct{}{}
	if c.Agent != "" {
		a.agents[c.Agent] = struct{}{}
	}
	if c.Model != "" {
		a.models[UsageSessionModel{Provider: c.Provider, Model: c.Model}] = struct{}{}
	}
}

// finalize 生成轮次数与去重排序后的 agents/models；空切片保持非 nil。
func (a *usageSessionAccumulator) finalize() {
	a.row.TurnCount = len(a.turns)
	agents := make([]string, 0, len(a.agents))
	for agent := range a.agents {
		agents = append(agents, agent)
	}
	sort.Strings(agents)
	a.row.Agents = agents
	models := make([]UsageSessionModel, 0, len(a.models))
	for m := range a.models {
		models = append(models, m)
	}
	sort.Slice(models, func(i, j int) bool {
		if models[i].Provider != models[j].Provider {
			return models[i].Provider < models[j].Provider
		}
		return models[i].Model < models[j].Model
	})
	a.row.Models = models
}

// usageSessionScope 返回会话入选范围查询：调用级条件（至少一条匹配调用）∩ 会话级归属条件：
// key/user/group 按整会话归属调用命中会话，模型与时间段只作用在调用上。
func (s *Store) usageSessionScope(ctx context.Context, f UsageFilter) *gorm.DB {
	q := s.applyUsageFilter(s.db.WithContext(ctx).Model(&LLMUsageLog{}), usageTurnCallFilter(f), "created_at").
		Where("session_key <> ''")
	if hasUsageTurnOwnershipFilter(f) {
		ownerSQL, args := usageSessionOwnerKeysSQL(f)
		q = q.Where("session_key IN ("+ownerSQL+")", args...)
	}
	return q
}

// usageSessionOwnerRows 按页内会话键一次取每会话的归属调用行（窗口函数派生表）。
func (s *Store) usageSessionOwnerRows(ctx context.Context, keys []string) (map[string]usageSessionOwnerRow, error) {
	out := make(map[string]usageSessionOwnerRow, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	const sql = "SELECT session_key, session_id, api_key_id, user_id, group_id FROM (" +
		"SELECT session_key, session_id, api_key_id, user_id, group_id, " +
		"ROW_NUMBER() OVER (PARTITION BY session_key ORDER BY CASE WHEN api_key_id <> 0 THEN 0 ELSE 1 END, created_at ASC, id ASC) AS rn " +
		"FROM llm_usage_logs WHERE session_key IN ?" +
		") AS owner_rows WHERE rn = 1"
	var rows []usageSessionOwnerRow
	if err := s.db.WithContext(ctx).Raw(sql, keys).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("select usage session owners: %w", err)
	}
	for _, row := range rows {
		out[row.SessionKey] = row
	}
	return out, nil
}

// usageSessionFallbackIDs 在归属调用的 session_id 为空时，按最早非空调用补齐会话标识。
func (s *Store) usageSessionFallbackIDs(ctx context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	const sql = "SELECT session_key, session_id FROM (" +
		"SELECT session_key, session_id, " +
		"ROW_NUMBER() OVER (PARTITION BY session_key ORDER BY created_at ASC, id ASC) AS rn " +
		"FROM llm_usage_logs WHERE session_key IN ? AND session_id <> ''" +
		") AS fallback_rows WHERE rn = 1"
	var rows []struct {
		SessionKey string `gorm:"column:session_key"`
		SessionID  string `gorm:"column:session_id"`
	}
	if err := s.db.WithContext(ctx).Raw(sql, keys).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("select usage session fallback ids: %w", err)
	}
	for _, row := range rows {
		out[row.SessionKey] = row.SessionID
	}
	return out, nil
}

// ListUsageSessions 按会话聚合分页查询用量：先按匹配调用的 MAX(created_at) DESC,
// session_key DESC 分页取当前页会话键，再只流式聚合当前页会话的匹配调用。
//
// 范围只含 session_key <> ” 的行（无会话标识的旧行不出现）。筛选语义（与轮次口径对齐）：
//   - key/user/group 是会话级归属：按会话归属调用（窗口函数派生表一次取每会话归属行）命中，
//     命中后返回该会话全部匹配调用（含归属字段为 0 的内部调用）；
//   - 模型与日期是调用级条件：会话内至少有一条匹配调用才入选，汇总只统计匹配调用；
//     归属判定不受调用级条件影响；
//   - 归属字段与 session_id 取会话归属调用，起始时间等汇总字段按匹配调用重算。
func (s *Store) ListUsageSessions(ctx context.Context, f UsageFilter, page, pageSize int) ([]UsageSessionRow, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 50
	}

	var total int64
	if err := s.usageSessionScope(ctx, f).
		Select("COUNT(DISTINCT session_key)").
		Scan(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count usage sessions: %w", err)
	}
	if total == 0 {
		return []UsageSessionRow{}, 0, nil
	}

	var pageRows []usageSessionPageRow
	if err := s.usageSessionScope(ctx, f).
		Select("session_key").
		Group("session_key").
		Order("MAX(created_at) DESC, session_key DESC").
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		Scan(&pageRows).Error; err != nil {
		return nil, 0, fmt.Errorf("select usage session page: %w", err)
	}
	if len(pageRows) == 0 {
		return []UsageSessionRow{}, total, nil
	}
	keys := make([]string, 0, len(pageRows))
	for _, row := range pageRows {
		keys = append(keys, row.SessionKey)
	}

	owners, err := s.usageSessionOwnerRows(ctx, keys)
	if err != nil {
		return nil, 0, err
	}
	var fallbackKeys []string
	for _, key := range keys {
		if owners[key].SessionID == "" {
			fallbackKeys = append(fallbackKeys, key)
		}
	}
	fallbackIDs := map[string]string{}
	if len(fallbackKeys) > 0 {
		fallbackIDs, err = s.usageSessionFallbackIDs(ctx, fallbackKeys)
		if err != nil {
			return nil, 0, err
		}
	}

	accumulators := make(map[string]*usageSessionAccumulator, len(keys))
	for _, key := range keys {
		owner := owners[key]
		sessionID := owner.SessionID
		if sessionID == "" {
			sessionID = fallbackIDs[key]
		}
		accumulators[key] = &usageSessionAccumulator{
			row: UsageSessionRow{
				Key:       key,
				SessionID: sessionID,
				APIKeyID:  owner.APIKeyID,
				UserID:    owner.UserID,
				GroupID:   owner.GroupID,
				Agents:    []string{},
				Models:    []UsageSessionModel{},
			},
			turns:  make(map[string]struct{}),
			agents: make(map[string]struct{}),
			models: make(map[UsageSessionModel]struct{}),
		}
	}

	// 只取当前页会话的匹配调用：调用级条件已在页内会话上命中，归属条件不再追加。
	rows, err := s.applyUsageFilter(s.db.WithContext(ctx).Model(&LLMUsageLog{}), usageTurnCallFilter(f), "created_at").
		Where("session_key IN ?", keys).
		Select("id, session_key, turn_key, agent, provider, model, status_code, latency, " +
			"prompt_tokens, completion_tokens, total_tokens, prompt_cache_read_tokens, " +
			"prompt_cache_write_tokens, cost_platform_nanos, created_at").
		Order("created_at ASC, id ASC").
		Rows()
	if err != nil {
		return nil, 0, fmt.Errorf("list usage session calls: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var call LLMUsageLog
		if err := s.db.ScanRows(rows, &call); err != nil {
			return nil, 0, fmt.Errorf("scan usage session call: %w", err)
		}
		if acc := accumulators[call.SessionKey]; acc != nil {
			acc.add(&call)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate usage session calls: %w", err)
	}

	sessions := make([]UsageSessionRow, 0, len(keys))
	for _, key := range keys {
		acc := accumulators[key]
		if acc.row.CallCount == 0 {
			continue
		}
		acc.finalize()
		sessions = append(sessions, acc.row)
	}
	return sessions, total, nil
}
