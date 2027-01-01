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
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/queryparams"
	"github.com/tencentcloud/aigate/internal/requestlog"
)

// requestLogRow 是请求日志列表行的对外表示（显式 snake_case 字段名，不含正文与头列）。
// requestlog.Row 是插件契约里的普通结构体、没有 json tag，故此处单独定义 DTO 逐一映射（R26）。
type requestLogRow struct {
	ID                    string    `json:"id"`
	CreatedAt             time.Time `json:"created_at"`
	Method                string    `json:"method"`
	Path                  string    `json:"path"`
	Model                 string    `json:"model"`
	ProviderModelID       uint      `json:"provider_model_id"`
	APIKeyHash            string    `json:"api_key_hash"`
	Username              string    `json:"username"`
	KeyName               string    `json:"key_name"`
	Agent                 string    `json:"agent"`
	PromptTokens          int64     `json:"prompt_tokens"`
	CompletionTokens      int64     `json:"completion_tokens"`
	PromptCacheReadTokens int64     `json:"prompt_cache_read_tokens"`
	CostPlatformNanos     string    `json:"cost_platform_nanos"`
	Provider              string    `json:"provider"`
	TTFTMS                int       `json:"ttft_ms"`
	StatusCode            int       `json:"status_code"`
	LatencyMS             int       `json:"latency_ms"`
	Stream                bool      `json:"stream"`
	Error                 string    `json:"error"`
	Truncated             bool      `json:"truncated"`
}

// requestLogDetail 在列表行之上补出两个正文列与两个头列，供详情接口返回完整 Entry。
// 嵌入的 requestLogRow 让详情与列表的字段口径永远一致；username / key_name 由
// enrichRequestLogRows 补齐，agent / token / 费用 / provider 由 enrichUsageRows 补齐。
type requestLogDetail struct {
	requestLogRow
	RequestBody     string `json:"request_body"`
	ResponseBody    string `json:"response_body"`
	RequestHeaders  string `json:"request_headers"`
	ResponseHeaders string `json:"response_headers"`
}

// requestLogListResponse 是列表接口的响应体；Logs 恒为非 nil 切片，空结果序列化为 []。
type requestLogListResponse struct {
	Logs     []requestLogRow `json:"logs"`
	Total    int64           `json:"total"`
	Page     int             `json:"page"`
	PageSize int             `json:"page_size"`
}

// toRequestLogRow 把插件契约行映射为对外 DTO。
func toRequestLogRow(r *requestlog.Row) requestLogRow {
	return requestLogRow{
		ID:              r.ID,
		CreatedAt:       r.CreatedAt,
		Method:          r.Method,
		Path:            r.Path,
		Model:           r.Model,
		ProviderModelID: r.ProviderModelID,
		APIKeyHash:      r.APIKeyHash,
		StatusCode:      r.StatusCode,
		LatencyMS:       r.LatencyMS,
		TTFTMS:          r.TTFTMS,
		Stream:          r.Stream,
		Error:           r.Error,
		Truncated:       r.Truncated,
	}
}

// toRequestLogDetail 把完整 Entry 映射为对外 DTO（含正文与头）；
// 行字段复用 toRequestLogRow，避免两个映射器随 Row 新增字段而漂移。
func toRequestLogDetail(e *requestlog.Entry) requestLogDetail {
	return requestLogDetail{
		requestLogRow: toRequestLogRow(&requestlog.Row{
			ID:              e.ID,
			CreatedAt:       e.CreatedAt,
			Method:          e.Method,
			Path:            e.Path,
			Model:           e.Model,
			ProviderModelID: e.ProviderModelID,
			APIKeyHash:      e.APIKeyHash,
			StatusCode:      e.StatusCode,
			LatencyMS:       e.LatencyMS,
			TTFTMS:          e.TTFTMS,
			Stream:          e.Stream,
			Error:           e.Error,
			Truncated:       e.Truncated,
		}),
		RequestBody:     e.RequestBody,
		ResponseBody:    e.ResponseBody,
		RequestHeaders:  e.RequestHeaders,
		ResponseHeaders: e.ResponseHeaders,
	}
}

// enrichRequestLogRows 用当前密钥与用户列表补齐列表行的密钥名与所属用户名；
// 密钥已删除或轮换导致 hash 失配时保持空串，不因解析失败而丢掉日志行。
func enrichRequestLogRows(rows []requestLogRow, keys []model.APIKey, users []model.User) {
	keyByHash := make(map[string]*model.APIKey, len(keys))
	for i := range keys {
		keyByHash[keys[i].ProxyTokenHash] = &keys[i]
	}
	userByID := make(map[uint]string, len(users))
	for i := range users {
		userByID[users[i].ID] = users[i].Username
	}
	for i := range rows {
		key, ok := keyByHash[rows[i].APIKeyHash]
		if !ok {
			continue
		}
		rows[i].KeyName = key.Name
		rows[i].Username = userByID[key.UserID]
	}
}

// applyUsageLog 把用量行的 token、费用、服务商与 agent 写入请求日志行。
func applyUsageLog(row *requestLogRow, u *model.LLMUsageLog) {
	row.PromptTokens = int64(u.PromptTokens)
	row.CompletionTokens = int64(u.CompletionTokens)
	row.PromptCacheReadTokens = int64(u.PromptCacheReadTokens)
	row.CostPlatformNanos = strconv.FormatInt(u.CostPlatformNanos, 10)
	row.Provider = u.Provider
	row.Agent = u.Agent
}

// matchUsageLogsByTime 按请求日志的完成时间与耗时做最近匹配（仅用于无 request_id 的历史行回退），
// 返回与 rows 等长的用量下标，-1 表示未匹配；一条用量最多被一行消费。
func matchUsageLogsByTime(rows []requestLogRow, usages []model.LLMUsageLog) []int {
	matched := make([]int, len(rows))
	for i := range matched {
		matched[i] = -1
	}
	if len(rows) == 0 || len(usages) == 0 {
		return matched
	}
	used := make([]bool, len(usages))
	for i := range rows {
		best := -1
		bestDelta := time.Duration(1<<63 - 1)
		for j := range usages {
			if used[j] {
				continue
			}
			u := &usages[j]
			if u.StatusCode != 0 && u.StatusCode != rows[i].StatusCode {
				continue
			}
			if u.Latency != 0 && rows[i].LatencyMS != 0 {
				diff := u.Latency - rows[i].LatencyMS
				if diff < 0 {
					diff = -diff
				}
				if diff > 5 {
					continue
				}
			}
			delta := u.CreatedAt.Sub(rows[i].CreatedAt)
			if delta < 0 {
				delta = -delta
			}
			if delta > 200*time.Millisecond {
				continue
			}
			if delta < bestDelta {
				bestDelta = delta
				best = j
			}
		}
		matched[i] = best
		if best >= 0 {
			used[best] = true
		}
	}
	return matched
}

// enrichUsageRows 用用量明细补齐请求日志行的 token、费用与服务商：优先按 request_id 与日志行 ID
// 精确关联（用量行 created_at 为请求开始时刻，不能再靠完成时间匹配）；历史行（request_id 为空）
// 才回退到完成时间与耗时的近似匹配。
func enrichUsageRows(ctx context.Context, store *model.Store, rows []requestLogRow) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]string, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}
	usages, err := store.ListUsageLogsByRequestIDs(ctx, ids)
	if err != nil {
		return err
	}
	byRequestID := make(map[string]*model.LLMUsageLog, len(usages))
	for j := range usages {
		if usages[j].RequestID != "" {
			byRequestID[usages[j].RequestID] = &usages[j]
		}
	}
	pendingIdx := make([]int, 0, len(rows))
	pending := make([]requestLogRow, 0, len(rows))
	for i := range rows {
		if u, ok := byRequestID[rows[i].ID]; ok {
			applyUsageLog(&rows[i], u)
			continue
		}
		pendingIdx = append(pendingIdx, i)
		pending = append(pending, rows[i])
	}
	if len(pending) == 0 {
		return nil
	}
	from, to := pending[0].CreatedAt, pending[0].CreatedAt
	for i := 1; i < len(pending); i++ {
		if pending[i].CreatedAt.Before(from) {
			from = pending[i].CreatedAt
		}
		if pending[i].CreatedAt.After(to) {
			to = pending[i].CreatedAt
		}
	}
	legacy, err := store.ListUsageLogsInWindow(ctx, from.Add(-time.Second), to.Add(time.Second))
	if err != nil {
		return err
	}
	filtered := make([]model.LLMUsageLog, 0, len(legacy))
	for j := range legacy {
		if legacy[j].RequestID == "" {
			filtered = append(filtered, legacy[j])
		}
	}
	for k, u := range matchUsageLogsByTime(pending, filtered) {
		if u >= 0 {
			applyUsageLog(&rows[pendingIdx[k]], &filtered[u])
		}
	}
	return nil
}

// enrichRowsWithStore 从 store 读取密钥与用户补齐 username / key_name，并补齐用量字段。
// 列表与详情共用同一补齐顺序，保证两个接口的行字段口径一致。
func enrichRowsWithStore(ctx context.Context, store *model.Store, rows []requestLogRow) error {
	keys, err := store.ListAPIKeys(ctx)
	if err != nil {
		return err
	}
	users, err := store.ListUsers(ctx)
	if err != nil {
		return err
	}
	enrichRequestLogRows(rows, keys, users)
	return enrichUsageRows(ctx, store, rows)
}

// handleRequestLogs 实现 `GET /admin/request-logs`：解析过滤参数 → 翻译 api_key_id → 查询 → 组装列表响应。
func handleRequestLogs(store *model.Store, logs requestlog.Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f, err := queryparams.ParseRequestLogFilter(r)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		q := requestlog.Query{
			Start:           f.Start,
			End:             f.End,
			APIKeyHash:      f.APIKeyHash,
			Model:           f.Model,
			ProviderModelID: f.ProviderModelID,
			Path:            f.Path,
			StatusCode:      f.StatusCode,
			Stream:          f.Stream,
			MinLatencyMS:    f.MinLatencyMS,
			MaxLatencyMS:    f.MaxLatencyMS,
			Q:               f.Q,
			Page:            f.Page,
			PageSize:        f.PageSize,
		}
		// api_key_id 优先：经 model 层把密钥 ID 翻译成采集时的 proxy_token_hash；
		// 与 api_key_hash 同时给出时以 id 的翻译结果为准。
		if f.APIKeyID > 0 {
			key, err := store.GetAPIKeyByID(r.Context(), f.APIKeyID)
			if err != nil {
				if model.IsNotFound(err) {
					httpx.WriteError(w, http.StatusNotFound, "api key not found")
					return
				}
				writeInternalError(w, err)
				return
			}
			q.APIKeyHash = key.ProxyTokenHash
		}
		page, err := logs.Search(r.Context(), q)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		rows := make([]requestLogRow, 0, len(page.Rows))
		for i := range page.Rows {
			rows = append(rows, toRequestLogRow(&page.Rows[i]))
		}
		if err := enrichRowsWithStore(r.Context(), store, rows); err != nil {
			writeInternalError(w, err)
			return
		}
		// 分页回显取解析后已归一化的值（与 handleUsageLogs 一致），不依赖 Reader 是否填写 Page.Page/PageSize。
		httpx.WriteJSON(w, http.StatusOK, requestLogListResponse{
			Logs:     rows,
			Total:    page.Total,
			Page:     f.Page,
			PageSize: f.PageSize,
		})
	}
}

// handleRequestLogDetail 实现 `GET /admin/request-logs/{id}`：返回完整 Entry（含正文与白名单头），
// 与列表一样补齐密钥名、用户名、token、费用与服务商。
func handleRequestLogDetail(store *model.Store, logs requestlog.Reader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "" {
			httpx.WriteError(w, http.StatusBadRequest, "empty request log id")
			return
		}
		e, err := logs.Get(r.Context(), id)
		if err != nil {
			if errors.Is(err, requestlog.ErrNotFound) {
				httpx.WriteError(w, http.StatusNotFound, "request log not found")
				return
			}
			writeInternalError(w, err)
			return
		}
		detail := toRequestLogDetail(e)
		rows := []requestLogRow{detail.requestLogRow}
		if err := enrichRowsWithStore(r.Context(), store, rows); err != nil {
			writeInternalError(w, err)
			return
		}
		detail.requestLogRow = rows[0]
		httpx.WriteJSON(w, http.StatusOK, detail)
	}
}
