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
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 用量看板派生日表：按维度预聚合，供报表查询，不替代配额账本 daily_usage_summaries。
//
// 四张实体用量表（daily_usage_models / daily_usage_keys / daily_usage_users /
// daily_usage_groups）的指标列一致：请求数、成功数、失败数、四类 token 计数、
// 延迟合计与延迟样本数、平台结算币金额。成功口径为已记账请求中 HTTP 状态码 200–299
// 的请求，其余（含 0）计入失败。
// daily_usage_errors 只统计失败请求（非 2xx），仅含请求数，不含 token 与金额。
//
// 这些表只记录 CountsTowardQuota()==true 的已记账用量；明细表是权威账本，
// 派生表写入失败不回滚明细。禁止加 gorm.DeletedAt：保留期清理按物理删除。

// DailyUsageModel 按（日期，上游模型，下游模型，端点）聚合的日用量。
type DailyUsageModel struct {
	ID                     uint      `gorm:"primaryKey"`
	Date                   time.Time `gorm:"not null;uniqueIndex:uk_daily_usage_models,priority:1;index:idx_daily_usage_models_date;index:idx_daily_usage_models_model_date,priority:3"`
	ProviderModelID        uint      `gorm:"not null;default:0;uniqueIndex:uk_daily_usage_models,priority:2;index:idx_daily_usage_models_model_date,priority:1"`
	ServiceModelID         uint      `gorm:"not null;default:0;uniqueIndex:uk_daily_usage_models,priority:3;index:idx_daily_usage_models_model_date,priority:2"`
	Endpoint               string    `gorm:"size:64;not null;default:'';uniqueIndex:uk_daily_usage_models,priority:4"`
	RequestCount           int64     `gorm:"not null;default:0"`
	SuccessCount           int64     `gorm:"not null;default:0"`
	FailureCount           int64     `gorm:"not null;default:0"`
	PromptTokens           int64     `gorm:"not null;default:0"`
	CompletionTokens       int64     `gorm:"not null;default:0"`
	TotalTokens            int64     `gorm:"not null;default:0"`
	PromptCacheReadTokens  int64     `gorm:"not null;default:0"`
	PromptCacheWriteTokens int64     `gorm:"not null;default:0"`
	LatencySumMS           int64     `gorm:"not null;default:0"`
	TimedRequests          int64     `gorm:"not null;default:0"`
	CostPlatformNanos      int64     `gorm:"not null;default:0"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (DailyUsageModel) TableName() string { return "daily_usage_models" }

// DailyUsageKey 按（日期，密钥，端点）聚合的日用量。
type DailyUsageKey struct {
	ID                     uint      `gorm:"primaryKey"`
	Date                   time.Time `gorm:"not null;uniqueIndex:uk_daily_usage_keys,priority:1;index:idx_daily_usage_keys_date;index:idx_daily_usage_keys_key_date,priority:2"`
	APIKeyID               uint      `gorm:"not null;default:0;uniqueIndex:uk_daily_usage_keys,priority:2;index:idx_daily_usage_keys_key_date,priority:1"`
	Endpoint               string    `gorm:"size:64;not null;default:'';uniqueIndex:uk_daily_usage_keys,priority:3"`
	RequestCount           int64     `gorm:"not null;default:0"`
	SuccessCount           int64     `gorm:"not null;default:0"`
	FailureCount           int64     `gorm:"not null;default:0"`
	PromptTokens           int64     `gorm:"not null;default:0"`
	CompletionTokens       int64     `gorm:"not null;default:0"`
	TotalTokens            int64     `gorm:"not null;default:0"`
	PromptCacheReadTokens  int64     `gorm:"not null;default:0"`
	PromptCacheWriteTokens int64     `gorm:"not null;default:0"`
	LatencySumMS           int64     `gorm:"not null;default:0"`
	TimedRequests          int64     `gorm:"not null;default:0"`
	CostPlatformNanos      int64     `gorm:"not null;default:0"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (DailyUsageKey) TableName() string { return "daily_usage_keys" }

// DailyUsageUser 按（日期，用户，端点）聚合的日用量。
type DailyUsageUser struct {
	ID                     uint      `gorm:"primaryKey"`
	Date                   time.Time `gorm:"not null;uniqueIndex:uk_daily_usage_users,priority:1;index:idx_daily_usage_users_date;index:idx_daily_usage_users_user_date,priority:2"`
	UserID                 uint      `gorm:"not null;default:0;uniqueIndex:uk_daily_usage_users,priority:2;index:idx_daily_usage_users_user_date,priority:1"`
	Endpoint               string    `gorm:"size:64;not null;default:'';uniqueIndex:uk_daily_usage_users,priority:3"`
	RequestCount           int64     `gorm:"not null;default:0"`
	SuccessCount           int64     `gorm:"not null;default:0"`
	FailureCount           int64     `gorm:"not null;default:0"`
	PromptTokens           int64     `gorm:"not null;default:0"`
	CompletionTokens       int64     `gorm:"not null;default:0"`
	TotalTokens            int64     `gorm:"not null;default:0"`
	PromptCacheReadTokens  int64     `gorm:"not null;default:0"`
	PromptCacheWriteTokens int64     `gorm:"not null;default:0"`
	LatencySumMS           int64     `gorm:"not null;default:0"`
	TimedRequests          int64     `gorm:"not null;default:0"`
	CostPlatformNanos      int64     `gorm:"not null;default:0"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (DailyUsageUser) TableName() string { return "daily_usage_users" }

// DailyUsageGroup 按（日期，分组，端点）聚合的日用量；GroupID=0 表示未分组。
type DailyUsageGroup struct {
	ID                     uint      `gorm:"primaryKey"`
	Date                   time.Time `gorm:"not null;uniqueIndex:uk_daily_usage_groups,priority:1;index:idx_daily_usage_groups_date;index:idx_daily_usage_groups_group_date,priority:2"`
	GroupID                uint      `gorm:"not null;default:0;uniqueIndex:uk_daily_usage_groups,priority:2;index:idx_daily_usage_groups_group_date,priority:1"`
	Endpoint               string    `gorm:"size:64;not null;default:'';uniqueIndex:uk_daily_usage_groups,priority:3"`
	RequestCount           int64     `gorm:"not null;default:0"`
	SuccessCount           int64     `gorm:"not null;default:0"`
	FailureCount           int64     `gorm:"not null;default:0"`
	PromptTokens           int64     `gorm:"not null;default:0"`
	CompletionTokens       int64     `gorm:"not null;default:0"`
	TotalTokens            int64     `gorm:"not null;default:0"`
	PromptCacheReadTokens  int64     `gorm:"not null;default:0"`
	PromptCacheWriteTokens int64     `gorm:"not null;default:0"`
	LatencySumMS           int64     `gorm:"not null;default:0"`
	TimedRequests          int64     `gorm:"not null;default:0"`
	CostPlatformNanos      int64     `gorm:"not null;default:0"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (DailyUsageGroup) TableName() string { return "daily_usage_groups" }

// DailyUsageError 按（日期，端点，HTTP 状态码）聚合的失败请求数。
type DailyUsageError struct {
	ID           uint      `gorm:"primaryKey"`
	Date         time.Time `gorm:"not null;uniqueIndex:uk_daily_usage_errors,priority:1;index:idx_daily_usage_errors_date;index:idx_daily_usage_errors_endpoint_status_date,priority:3"`
	Endpoint     string    `gorm:"size:64;not null;default:'';uniqueIndex:uk_daily_usage_errors,priority:2;index:idx_daily_usage_errors_endpoint_status_date,priority:1"`
	StatusCode   int       `gorm:"not null;default:0;uniqueIndex:uk_daily_usage_errors,priority:3;index:idx_daily_usage_errors_endpoint_status_date,priority:2"`
	RequestCount int64     `gorm:"not null;default:0"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (DailyUsageError) TableName() string { return "daily_usage_errors" }

// UpsertUsageDailyStats 累加派生日表：四张实体用量表按各自维度 + endpoint 累加全部指标，
// 非 2xx 请求额外按（日期, endpoint, status_code）累加 daily_usage_errors 的请求数。
//
// 仅记录计入配额的已记账用量（CountsTowardQuota()==false 的内部开销不进入派生表）。
// 旧日汇总表 daily_usage_summaries 不在本方法写入范围内，仍由 UpsertDailyUsage 负责。
func (s *Store) UpsertUsageDailyStats(ctx context.Context, entry *LLMUsageLog) error {
	if entry == nil || !entry.CountsTowardQuota() {
		return nil
	}
	date := entry.CreatedAt
	if date.IsZero() {
		date = time.Now()
	}
	date = localDate(date)

	successCount, failureCount := int64(0), int64(0)
	if entry.StatusCode >= 200 && entry.StatusCode <= 299 {
		successCount = 1
	} else {
		failureCount = 1
	}
	metricUpdates := func() map[string]any {
		return map[string]any{
			"request_count":             gorm.Expr("request_count + 1"),
			"success_count":             gorm.Expr("success_count + ?", successCount),
			"failure_count":             gorm.Expr("failure_count + ?", failureCount),
			"prompt_tokens":             gorm.Expr("prompt_tokens + ?", entry.PromptTokens),
			"completion_tokens":         gorm.Expr("completion_tokens + ?", entry.CompletionTokens),
			"total_tokens":              gorm.Expr("total_tokens + ?", entry.TotalTokens),
			"prompt_cache_read_tokens":  gorm.Expr("prompt_cache_read_tokens + ?", entry.PromptCacheReadTokens),
			"prompt_cache_write_tokens": gorm.Expr("prompt_cache_write_tokens + ?", entry.PromptCacheWriteTokens),
			// 当前每笔记账都记录延迟，timed_requests 与 request_count 同步累加。
			"latency_sum_ms":      gorm.Expr("latency_sum_ms + ?", entry.Latency),
			"timed_requests":      gorm.Expr("timed_requests + 1"),
			"cost_platform_nanos": gorm.Expr("cost_platform_nanos + ?", entry.CostPlatformNanos),
		}
	}
	upsert := func(db *gorm.DB, row any, columns []string, updates map[string]any, table string) error {
		cols := make([]clause.Column, 0, len(columns))
		for _, name := range columns {
			cols = append(cols, clause.Column{Name: name})
		}
		if err := db.
			Clauses(clause.OnConflict{Columns: cols, DoUpdates: clause.Assignments(updates)}).
			Create(row).Error; err != nil {
			return fmt.Errorf("upsert %s: %w", table, err)
		}
		return nil
	}

	return s.WithTx(ctx, func(tx *Store) error {
		db := tx.db.WithContext(ctx)
		if err := upsert(
			db,
			&DailyUsageModel{
				Date: date, ProviderModelID: entry.ProviderModelID, ServiceModelID: entry.ServiceModelID,
				Endpoint:     entry.Endpoint,
				RequestCount: 1, SuccessCount: successCount, FailureCount: failureCount,
				PromptTokens: int64(entry.PromptTokens), CompletionTokens: int64(entry.CompletionTokens),
				TotalTokens:           int64(entry.TotalTokens),
				PromptCacheReadTokens: int64(entry.PromptCacheReadTokens), PromptCacheWriteTokens: int64(entry.PromptCacheWriteTokens),
				LatencySumMS: int64(entry.Latency), TimedRequests: 1,
				CostPlatformNanos: entry.CostPlatformNanos,
			},
			[]string{"date", "provider_model_id", "service_model_id", "endpoint"},
			metricUpdates(), "daily_usage_models",
		); err != nil {
			return err
		}
		if err := upsert(
			db,
			&DailyUsageKey{
				Date: date, APIKeyID: entry.APIKeyID, Endpoint: entry.Endpoint,
				RequestCount: 1, SuccessCount: successCount, FailureCount: failureCount,
				PromptTokens: int64(entry.PromptTokens), CompletionTokens: int64(entry.CompletionTokens),
				TotalTokens:           int64(entry.TotalTokens),
				PromptCacheReadTokens: int64(entry.PromptCacheReadTokens), PromptCacheWriteTokens: int64(entry.PromptCacheWriteTokens),
				LatencySumMS: int64(entry.Latency), TimedRequests: 1,
				CostPlatformNanos: entry.CostPlatformNanos,
			},
			[]string{"date", "api_key_id", "endpoint"},
			metricUpdates(), "daily_usage_keys",
		); err != nil {
			return err
		}
		if err := upsert(
			db,
			&DailyUsageUser{
				Date: date, UserID: entry.UserID, Endpoint: entry.Endpoint,
				RequestCount: 1, SuccessCount: successCount, FailureCount: failureCount,
				PromptTokens: int64(entry.PromptTokens), CompletionTokens: int64(entry.CompletionTokens),
				TotalTokens:           int64(entry.TotalTokens),
				PromptCacheReadTokens: int64(entry.PromptCacheReadTokens), PromptCacheWriteTokens: int64(entry.PromptCacheWriteTokens),
				LatencySumMS: int64(entry.Latency), TimedRequests: 1,
				CostPlatformNanos: entry.CostPlatformNanos,
			},
			[]string{"date", "user_id", "endpoint"},
			metricUpdates(), "daily_usage_users",
		); err != nil {
			return err
		}
		if err := upsert(
			db,
			&DailyUsageGroup{
				Date: date, GroupID: entry.GroupID, Endpoint: entry.Endpoint,
				RequestCount: 1, SuccessCount: successCount, FailureCount: failureCount,
				PromptTokens: int64(entry.PromptTokens), CompletionTokens: int64(entry.CompletionTokens),
				TotalTokens:           int64(entry.TotalTokens),
				PromptCacheReadTokens: int64(entry.PromptCacheReadTokens), PromptCacheWriteTokens: int64(entry.PromptCacheWriteTokens),
				LatencySumMS: int64(entry.Latency), TimedRequests: 1,
				CostPlatformNanos: entry.CostPlatformNanos,
			},
			[]string{"date", "group_id", "endpoint"},
			metricUpdates(), "daily_usage_groups",
		); err != nil {
			return err
		}
		if failureCount > 0 {
			if err := upsert(
				db,
				&DailyUsageError{
					Date: date, Endpoint: entry.Endpoint, StatusCode: entry.StatusCode, RequestCount: 1,
				},
				[]string{"date", "endpoint", "status_code"},
				map[string]any{"request_count": gorm.Expr("request_count + 1")}, "daily_usage_errors",
			); err != nil {
				return err
			}
		}
		return nil
	})
}
