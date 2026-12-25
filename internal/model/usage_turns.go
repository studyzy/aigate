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
	"strconv"
	"strings"
	"time"
)

// legacyUsageTurnPrefix 是历史空 turn_key 行回退轮次键（r:<用量行 id>）的前缀。
const legacyUsageTurnPrefix = "r:"

// UsageTurnRow 是轮次级聚合行：一轮 = 一次用户提问触发的全部 LLM 调用。
// Key 为轮次键（历史空 turn_key 行回退为 r:<用量行 id>）；Calls 为组内调用（时间升序）。
type UsageTurnRow struct {
	Key                                           string
	Source                                        string
	TurnID                                        string
	StartedAt, EndedAt                            time.Time
	DurationMS                                    int
	APIKeyID, UserID, GroupID                     uint
	CallCount, SuccessCount, FailureCount         int
	PromptTokens, CompletionTokens, TotalTokens   int64
	PromptCacheReadTokens, PromptCacheWriteTokens int64
	CostPlatformNanos                             int64
	Calls                                         []LLMUsageLog
}

// usageTurnPageRow 是选轮次页的内部扫描目标。
type usageTurnPageRow struct {
	RoundKey string `gorm:"column:round_key"`
	LastAt   string `gorm:"column:last_at"`
}

// usageTurnKeyExpr 返回轮次分组键的方言表达式：新行取 turn_key，历史空 turn_key 行回退为 r:<id>。
func (s *Store) usageTurnKeyExpr() string {
	if s.db.Dialector.Name() == "mysql" {
		return "CASE WHEN turn_key <> '' THEN turn_key ELSE CONCAT('r:', id) END"
	}
	return "CASE WHEN turn_key <> '' THEN turn_key ELSE 'r:' || id END"
}

// legacyUsageTurnKey 构造历史空 turn_key 行的回退轮次键。
func legacyUsageTurnKey(id uint) string {
	return legacyUsageTurnPrefix + strconv.FormatUint(uint64(id), 10)
}

// ListUsageTurns 按轮聚合分页查询用量：先按轮次键分页取当前页轮次，再取这些轮次的调用。
//
// 筛选语义：key/user/group 是轮级归属，命中轮次后返回该轮全部调用（含内部路由调用，
// 其归属字段为 0）；模型与日期作用在调用上，轮次汇总与 Calls 只含匹配调用。
func (s *Store) ListUsageTurns(ctx context.Context, f UsageFilter, page, pageSize int) ([]UsageTurnRow, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 50
	}
	turnExpr := s.usageTurnKeyExpr()

	var total int64
	if err := s.applyUsageFilter(s.db.WithContext(ctx).Model(&LLMUsageLog{}), f, "created_at").
		Select("COUNT(DISTINCT " + turnExpr + ")").
		Scan(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count usage turns: %w", err)
	}
	if total == 0 {
		return []UsageTurnRow{}, 0, nil
	}

	var pageRows []usageTurnPageRow
	if err := s.applyUsageFilter(s.db.WithContext(ctx).Model(&LLMUsageLog{}), f, "created_at").
		Select(turnExpr + " AS round_key, MAX(created_at) AS last_at").
		Group(turnExpr).
		Order("MAX(created_at) DESC, round_key DESC").
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		Scan(&pageRows).Error; err != nil {
		return nil, 0, fmt.Errorf("select usage turn page: %w", err)
	}
	if len(pageRows) == 0 {
		return []UsageTurnRow{}, total, nil
	}

	keys := make([]string, 0, len(pageRows))
	var turnKeys []string
	var legacyIDs []uint
	for _, row := range pageRows {
		keys = append(keys, row.RoundKey)
		if !strings.HasPrefix(row.RoundKey, legacyUsageTurnPrefix) {
			turnKeys = append(turnKeys, row.RoundKey)
			continue
		}
		id, err := strconv.ParseUint(strings.TrimPrefix(row.RoundKey, legacyUsageTurnPrefix), 10, 64)
		if err != nil {
			return nil, 0, fmt.Errorf("parse legacy usage turn key %q: %w", row.RoundKey, err)
		}
		legacyIDs = append(legacyIDs, uint(id))
	}

	// 取调用时清空 key/user/group：它们已在轮级筛选命中，调用级只保留日期与模型过滤。
	callFilter := f
	callFilter.UserID = 0
	callFilter.GroupID = 0
	callFilter.GroupIDs = nil
	callFilter.APIKeyID = 0
	callsQuery := s.applyUsageFilter(s.db.WithContext(ctx).Model(&LLMUsageLog{}), callFilter, "created_at")
	switch {
	case len(turnKeys) > 0 && len(legacyIDs) > 0:
		callsQuery = callsQuery.Where("(turn_key IN ? OR (turn_key = '' AND id IN ?))", turnKeys, legacyIDs)
	case len(turnKeys) > 0:
		callsQuery = callsQuery.Where("turn_key IN ?", turnKeys)
	default:
		callsQuery = callsQuery.Where("turn_key = '' AND id IN ?", legacyIDs)
	}
	var calls []LLMUsageLog
	if err := callsQuery.Order("created_at ASC, id ASC").Find(&calls).Error; err != nil {
		return nil, 0, fmt.Errorf("list usage turn calls: %w", err)
	}

	byKey := make(map[string][]LLMUsageLog, len(keys))
	for i := range calls {
		key := calls[i].TurnKey
		if key == "" {
			key = legacyUsageTurnKey(calls[i].ID)
		}
		byKey[key] = append(byKey[key], calls[i])
	}
	turns := make([]UsageTurnRow, 0, len(keys))
	for _, key := range keys {
		group := byKey[key]
		if len(group) == 0 {
			continue
		}
		turns = append(turns, aggregateUsageTurn(key, group))
	}
	return turns, total, nil
}

// aggregateUsageTurn 汇总一轮调用：2xx 计成功；tokens/cost 求和；
// started=min(created_at-latency)、ended=max(created_at)、duration>=0；
// 轮级归属取最早一条 api_key_id!=0 的调用，全 0 时回到最早调用。
func aggregateUsageTurn(key string, calls []LLMUsageLog) UsageTurnRow {
	row := UsageTurnRow{
		Key:       key,
		CallCount: len(calls),
	}
	row.StartedAt = calls[0].CreatedAt.Add(-time.Duration(calls[0].Latency) * time.Millisecond)
	row.EndedAt = calls[0].CreatedAt
	for _, c := range calls {
		started := c.CreatedAt.Add(-time.Duration(c.Latency) * time.Millisecond)
		if started.Before(row.StartedAt) {
			row.StartedAt = started
		}
		if c.CreatedAt.After(row.EndedAt) {
			row.EndedAt = c.CreatedAt
		}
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
	}
	row.DurationMS = int(row.EndedAt.Sub(row.StartedAt).Milliseconds())
	if row.DurationMS < 0 {
		row.DurationMS = 0
	}
	owner := calls[0]
	for _, c := range calls {
		if c.APIKeyID != 0 {
			owner = c
			break
		}
	}
	row.APIKeyID, row.UserID, row.GroupID = owner.APIKeyID, owner.UserID, owner.GroupID
	for _, c := range calls {
		if row.Source == "" && c.TurnSource != "" {
			row.Source = c.TurnSource
		}
		if row.TurnID == "" && c.TurnID != "" {
			row.TurnID = c.TurnID
		}
	}
	row.Calls = calls
	return row
}
