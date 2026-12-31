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
	"net/http"
	"strconv"
	"time"

	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/queryparams"
)

// usageSessionModelRow 是会话内上游模型摘要的对外表示。
type usageSessionModelRow struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// usageSessionRow 是会话聚合的对外表示：只含摘要，不内联轮次或调用明细。
type usageSessionRow struct {
	Key                    string                 `json:"key"`
	SessionID              string                 `json:"session_id"`
	ParentSessionID        string                 `json:"parent_session_id"`
	StartedAt              time.Time              `json:"started_at"`
	EndedAt                time.Time              `json:"ended_at"`
	APIKeyID               uint                   `json:"api_key_id"`
	UserID                 uint                   `json:"user_id"`
	GroupID                uint                   `json:"group_id"`
	TurnCount              int                    `json:"turn_count"`
	CallCount              int                    `json:"call_count"`
	SuccessCount           int                    `json:"success_count"`
	FailureCount           int                    `json:"failure_count"`
	PromptTokens           int64                  `json:"prompt_tokens"`
	CompletionTokens       int64                  `json:"completion_tokens"`
	TotalTokens            int64                  `json:"total_tokens"`
	PromptCacheReadTokens  int64                  `json:"prompt_cache_read_tokens"`
	PromptCacheWriteTokens int64                  `json:"prompt_cache_write_tokens"`
	CostPlatformNanos      string                 `json:"cost_platform_nanos"`
	Agents                 []string               `json:"agents"`
	Models                 []usageSessionModelRow `json:"models"`
}

// usageSessionsResponse 是会话列表响应体；Sessions 恒为非 nil 切片，空结果序列化为 []。
type usageSessionsResponse struct {
	Sessions []usageSessionRow `json:"sessions"`
	Total    int64             `json:"total"`
	Page     int               `json:"page"`
	PageSize int               `json:"page_size"`
	Currency string            `json:"currency"`
}

// handleUsageSessions 实现 `GET /admin/usage/sessions`：按会话聚合分页查询用量摘要。
// 参数与筛选语义同 `/admin/usage/turns`（归属按会话归属调用命中，模型与日期作用在调用上）；
// 响应只含摘要字段，展开轮次请用 `/admin/usage/turns?session_key=<key>`。
func handleUsageSessions(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f, err := queryparams.ParseUsageFilter(r, 0)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		page, pageSize, err := queryparams.ParsePagination(r)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		sessions, total, err := store.ListUsageSessions(r.Context(), f, page, pageSize)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		settings, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		rows := make([]usageSessionRow, 0, len(sessions))
		for i := range sessions {
			s := &sessions[i]
			agents := make([]string, 0, len(s.Agents))
			agents = append(agents, s.Agents...)
			models := make([]usageSessionModelRow, 0, len(s.Models))
			for _, m := range s.Models {
				models = append(models, usageSessionModelRow{Provider: m.Provider, Model: m.Model})
			}
			rows = append(rows, usageSessionRow{
				Key:                    s.Key,
				SessionID:              s.SessionID,
				ParentSessionID:        s.ParentSessionID,
				StartedAt:              s.StartedAt,
				EndedAt:                s.EndedAt,
				APIKeyID:               s.APIKeyID,
				UserID:                 s.UserID,
				GroupID:                s.GroupID,
				TurnCount:              s.TurnCount,
				CallCount:              s.CallCount,
				SuccessCount:           s.SuccessCount,
				FailureCount:           s.FailureCount,
				PromptTokens:           s.PromptTokens,
				CompletionTokens:       s.CompletionTokens,
				TotalTokens:            s.TotalTokens,
				PromptCacheReadTokens:  s.PromptCacheReadTokens,
				PromptCacheWriteTokens: s.PromptCacheWriteTokens,
				CostPlatformNanos:      strconv.FormatInt(s.CostPlatformNanos, 10),
				Agents:                 agents,
				Models:                 models,
			})
		}
		httpx.WriteJSON(w, http.StatusOK, usageSessionsResponse{
			Sessions: rows,
			Total:    total,
			Page:     page,
			PageSize: pageSize,
			Currency: settings.PlatformCurrency,
		})
	}
}
