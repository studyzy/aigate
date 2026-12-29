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

package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"aigate/internal/httpx"
	"aigate/internal/model"
	"aigate/internal/provider"
)

// 本文件实现 Gemini 原生入口（/v1beta/models...）：
//   - 鉴权与错误信封：x-goog-api-key 优先、Bearer 兜底，错误恒为 Gemini 官方格式；
//   - 模型发现：GET /v1beta/models 与 GET /v1beta/models/{name...}；
//   - 生成主管线（:generateContent / :streamGenerateContent）在本文件基础上扩展。

const geminiRouteBase = "/v1beta/models"

// --- 错误信封与鉴权 ---

// geminiStatusForHTTP 把 HTTP 状态码映射为 Gemini 官方 error.status 字符串。
func geminiStatusForHTTP(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusRequestEntityTooLarge:
		return "INVALID_ARGUMENT"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusInternalServerError:
		return "INTERNAL"
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	default:
		if status >= 500 {
			return "INTERNAL"
		}
		return "INVALID_ARGUMENT"
	}
}

// writeGeminiError 输出 Gemini 官方错误信封 {"error":{"code":...,"message":...,"status":...}}。
func writeGeminiError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":    status,
			"message": message,
			"status":  geminiStatusForHTTP(status),
		},
	})
}

// authKeyGemini 优先 x-goog-api-key，其次 Authorization: Bearer；失败写 Gemini 401。
// 不读取 ?key= 查询参数；已过期密钥按无效凭据拒绝（不暴露过期状态）。
func (h *Handler) authKeyGemini(w http.ResponseWriter, r *http.Request) *model.APIKey {
	token := strings.TrimSpace(r.Header.Get("x-goog-api-key"))
	if token == "" {
		token = extractBearerToken(r)
	}
	if token == "" {
		writeGeminiError(w, http.StatusUnauthorized, msgMissingAPIKey)
		return nil
	}
	key, err := h.store.GetAPIKeyByTokenHash(r.Context(), model.HashToken(token))
	if err != nil || !key.Enabled {
		writeGeminiError(w, http.StatusUnauthorized, msgInvalidAPIKey)
		return nil
	}
	if rejectExpiredKey(r.Context(), h.store, key, time.Now()) {
		writeGeminiError(w, http.StatusUnauthorized, msgInvalidAPIKey)
		return nil
	}
	return key
}

// --- 模型发现 ---

// geminiVisibleModels 返回当前密钥可见且候选包含 chat 协议族的下游服务模型列表（可见性口径同 handleModels）。
func (h *Handler) geminiVisibleModels(ctx context.Context, key *model.APIKey) ([]model.AIModel, error) {
	infos, protocols, err := h.listVisibleServiceModels(ctx, key)
	if err != nil {
		return nil, err
	}
	out := make([]model.AIModel, 0, len(infos))
	for _, m := range infos {
		if m.Name != "" && provider.HasProtocolFamily(protocols[m.ID], provider.FamilyChat) {
			out = append(out, m)
		}
	}
	return out, nil
}

// geminiModelEntryJSON 组装 Gemini Model 资源的基础字段。
func geminiModelEntryJSON(name string) map[string]any {
	return map[string]any{
		"name":                       "models/" + name,
		"displayName":                name,
		"supportedGenerationMethods": []string{"generateContent", "streamGenerateContent"},
	}
}

func (h *Handler) handleGeminiModelsList(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(withEndpoint(r.Context(), geminiRouteBase))
	key := h.authKeyGemini(w, r)
	if key == nil {
		return
	}
	infos, err := h.geminiVisibleModels(r.Context(), key)
	if err != nil {
		writeGeminiError(w, http.StatusInternalServerError, msgInternalError)
		return
	}
	models := make([]map[string]any, 0, len(infos))
	for _, m := range infos {
		models = append(models, geminiModelEntryJSON(m.Name))
		// 别名作为独立模型项下发，name/displayName 取别名原文，与 handleModels 的展开口径一致。
		for _, alias := range model.ParseServiceModelAliases(m.Aliases) {
			models = append(models, geminiModelEntryJSON(alias))
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (h *Handler) handleGeminiModelGet(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(withEndpoint(r.Context(), geminiRouteBase))
	key := h.authKeyGemini(w, r)
	if key == nil {
		return
	}
	name := r.PathValue("name")
	if name == "" {
		name = strings.TrimPrefix(r.URL.Path, geminiRouteBase+"/")
	}
	name = strings.TrimPrefix(strings.TrimSpace(name), "models/")
	want := model.NormalizeServiceModelName(name)
	infos, err := h.geminiVisibleModels(r.Context(), key)
	if err != nil {
		writeGeminiError(w, http.StatusInternalServerError, msgInternalError)
		return
	}
	// 优先匹配规范名，再匹配别名；命中别名时返回与列表一致的别名原文条目。
	for _, m := range infos {
		if model.NormalizeServiceModelName(m.Name) == want {
			httpx.WriteJSON(w, http.StatusOK, geminiModelEntryJSON(m.Name))
			return
		}
	}
	for _, m := range infos {
		for _, alias := range model.ParseServiceModelAliases(m.Aliases) {
			if model.NormalizeServiceModelName(alias) == want {
				httpx.WriteJSON(w, http.StatusOK, geminiModelEntryJSON(alias))
				return
			}
		}
	}
	writeGeminiError(w, http.StatusNotFound, "model not found")
}
