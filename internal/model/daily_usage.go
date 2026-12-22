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

import "time"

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
