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
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/queryparams"
)

// usageLogRow 是用量明细的对外表示（与用户面共用同一结构）。
type usageLogRow = queryparams.UsageLogRow

// handleUsageSummary 聚合查询：按 group_by（date 默认 | model | key | user | group）细分。
func handleUsageSummary(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, ok := requestScope(w, r)
		if !ok {
			return
		}
		f, err := queryparams.ParseUsageFilter(r, 0)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !scope.all {
			// 受限角色必须显式指定作用域内分组：不带 group_id 的全局聚合等价于总览页，仅 admin 可见。
			if f.GroupID == 0 || !scope.allowsGroup(f.GroupID) {
				httpx.WriteError(w, http.StatusForbidden, "group must be within your scope")
				return
			}
			// 按他人用户/密钥过滤可绕过分组作用域，直接拒绝。
			if f.UserID != 0 || f.APIKeyID != 0 {
				httpx.WriteError(w, http.StatusForbidden, "insufficient permission")
				return
			}
		}
		groupBy := strings.TrimSpace(r.URL.Query().Get("group_by"))
		if groupBy == "" {
			groupBy = "date"
		}
		if !queryparams.ValidGroupBy(groupBy) {
			httpx.WriteError(w, http.StatusBadRequest, "group_by must be one of date, model, key, user, group")
			return
		}
		if !scope.all && (groupBy == "user" || groupBy == "group") {
			// 按用户/分组维度拆分会枚举实体 ID 与用量，超出分组 Summary 页所需的
			// 按日/按模型/按密钥口径；受限角色一律拒绝，避免绕过实体级作用域。
			httpx.WriteError(w, http.StatusForbidden, "insufficient permission")
			return
		}
		// include_descendants=true 时按分组子树过滤；缺省/空/false 保持单组等值语义。
		includeDescendants := false
		if raw := strings.TrimSpace(r.URL.Query().Get("include_descendants")); raw != "" {
			v, err := strconv.ParseBool(raw)
			if err != nil {
				httpx.WriteError(w, http.StatusBadRequest, "invalid include_descendants")
				return
			}
			includeDescendants = v
		}
		if includeDescendants {
			if f.GroupID == 0 {
				httpx.WriteError(w, http.StatusBadRequest, "include_descendants requires group_id")
				return
			}
			tree, err := store.LoadGroupTree(r.Context())
			if err != nil {
				writeInternalError(w, err)
				return
			}
			ids := tree.SubtreeIDs(f.GroupID)
			if !scope.all {
				// 子树含已软删除后代（脏数据）；按作用域逐个过滤，防止越界用量混入。
				scoped := make([]uint, 0, len(ids))
				for _, id := range ids {
					if scope.allowsGroup(id) {
						scoped = append(scoped, id)
					}
				}
				// 过滤后为空（目标分组已不在树中等异常情形）时保持 f.GroupID 单组语义，
				// 与 include_descendants=false 一致，绝不退化成全表查询。
				ids = scoped
			}
			if len(ids) > 0 {
				f.GroupIDs = ids
				f.GroupID = 0
			}
		}
		rows, err := store.QueryUsageSummary(r.Context(), f, groupBy)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		if groupBy == "date" {
			rows = model.FillMissingUsageSummaryDates(rows, f)
		}
		if rows == nil {
			rows = []model.UsageSummaryRow{}
		}
		settings, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		// cost_platform_nanos 在记账时刻已统一到结算币种，跨行求和有意义，
		// 顶层合计即当前返回（已过滤）行的结算金额之和；币种取设置中的结算币种。
		var totalCostPlatformNanos int64
		for i := range rows {
			totalCostPlatformNanos += rows[i].CostPlatformNanos
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"group_by":                  groupBy,
			"rows":                      rows,
			"total_cost_platform_nanos": strconv.FormatInt(totalCostPlatformNanos, 10),
			"platform_currency":         settings.PlatformCurrency,
		})
	}
}

// handleUsageLogs 明细查询：按时间倒序分页。
func handleUsageLogs(store *model.Store) http.HandlerFunc {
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
		logs, total, err := store.ListUsageLogs(r.Context(), f, page, pageSize)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		settings, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		rows := make([]usageLogRow, 0, len(logs))
		for i := range logs {
			rows = append(rows, queryparams.ToUsageLogRow(&logs[i], settings.PlatformCurrency))
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"logs":      rows,
			"total":     total,
			"page":      page,
			"page_size": pageSize,
		})
	}
}

// usageExportBatch 导出时的分批大小（keyset 游标；不整表载入内存）。
const usageExportBatch = 5000

// handleUsageExport 实现 `GET /admin/usage/export`：流式导出用量明细。
// format=csv|json（缺省 csv）；过滤参数与 /admin/usage/logs 完全同源。
//
// 说明：响应头在导出开始前写出；若中途数据库读取失败，只能中断流并记录日志
// （HTTP 状态已发送，无法再改写为错误码）——导出内容以流终止为失败信号。
func handleUsageExport(store *model.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f, err := queryparams.ParseUsageFilter(r, 0)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		format := strings.TrimSpace(r.URL.Query().Get("format"))
		if format == "" {
			format = "csv"
		}
		// 行级金额币种取平台结算币种，CSV 与 JSON 两条导出路径同源。
		settings, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		switch format {
		case "csv":
			exportUsageCSV(w, r, store, f)
		case "json":
			exportUsageJSON(w, r, store, f, settings.PlatformCurrency)
		default:
			httpx.WriteError(w, http.StatusBadRequest, "format must be csv or json")
		}
	}
}

// usageExportCSVColumns 与明细接口（UsageLogRow）字段一一对应。
var usageExportCSVColumns = []string{
	"id", "api_key_id", "user_id", "group_id", "provider_model_id", "service_model_id", "model", "provider", "agent",
	"prompt_tokens", "completion_tokens", "total_tokens",
	"prompt_cache_read_tokens", "prompt_cache_write_tokens",
	"status_code", "latency", "cost_vendor_nanos", "cost_platform_nanos", "created_at",
	"usage_quantity",
	"input_characters", "prompt_audio_tokens", "completion_audio_tokens", "input_audio_seconds",
}

func exportUsageCSV(w http.ResponseWriter, r *http.Request, store *model.Store, f model.UsageFilter) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="usage-export.csv"`)
	cw := csv.NewWriter(w)
	if err := cw.Write(usageExportCSVColumns); err != nil {
		logger.Error("usage export: write csv header failed", "error", err)
		return
	}
	err := store.ExportUsageLogs(r.Context(), f, usageExportBatch, func(rows []model.LLMUsageLog) error {
		for i := range rows {
			row := &rows[i]
			record := []string{
				strconv.FormatUint(uint64(row.ID), 10),
				strconv.FormatUint(uint64(row.APIKeyID), 10),
				strconv.FormatUint(uint64(row.UserID), 10),
				strconv.FormatUint(uint64(row.GroupID), 10),
				strconv.FormatUint(uint64(row.ProviderModelID), 10),
				strconv.FormatUint(uint64(row.ServiceModelID), 10),
				row.Model, row.Provider, row.Agent,
				strconv.Itoa(row.PromptTokens), strconv.Itoa(row.CompletionTokens), strconv.Itoa(row.TotalTokens),
				strconv.Itoa(row.PromptCacheReadTokens), strconv.Itoa(row.PromptCacheWriteTokens),
				strconv.Itoa(row.StatusCode), strconv.Itoa(row.Latency),
				strconv.FormatInt(row.CostVendorNanos, 10), strconv.FormatInt(row.CostPlatformNanos, 10),
				row.CreatedAt.UTC().Format(time.RFC3339),
				strconv.FormatInt(row.UsageQuantity, 10),
				strconv.Itoa(row.InputCharacters),
				strconv.Itoa(row.PromptAudioTokens),
				strconv.Itoa(row.CompletionAudioTokens),
				strconv.FormatFloat(row.InputAudioSeconds, 'g', -1, 64),
			}
			if err := cw.Write(record); err != nil {
				return err
			}
		}
		cw.Flush()
		return cw.Error()
	})
	if err != nil {
		logger.Error("usage export: csv stream aborted", "error", err)
		return
	}
	cw.Flush()
}

func exportUsageJSON(
	w http.ResponseWriter,
	r *http.Request,
	store *model.Store,
	f model.UsageFilter,
	platformCurrency string,
) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="usage-export.json"`)
	if _, err := io.WriteString(w, `{"logs":[`); err != nil {
		return
	}
	first := true
	err := store.ExportUsageLogs(r.Context(), f, usageExportBatch, func(rows []model.LLMUsageLog) error {
		for i := range rows {
			payload, err := json.Marshal(queryparams.ToUsageLogRow(&rows[i], platformCurrency))
			if err != nil {
				return err
			}
			if !first {
				if _, err := io.WriteString(w, ","); err != nil {
					return err
				}
			}
			first = false
			if _, err := w.Write(payload); err != nil {
				return err
			}
		}
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		return nil
	})
	if err != nil {
		logger.Error("usage export: json stream aborted", "error", err)
		return
	}
	_, _ = io.WriteString(w, `]}`)
}
