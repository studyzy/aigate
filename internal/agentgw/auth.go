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

// 下游 sk-ag- 鉴权：密钥解析、启用/过期判定与 Agent 授权校验。
package agentgw

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"aigate/internal/event"
	"aigate/internal/httpx"
	"aigate/internal/model"
	"aigate/internal/requestlog"
)

// 对外 API 错误文案统一用英文。
const (
	msgMissingAPIKey  = "missing API key"
	msgInvalidAPIKey  = "invalid API key"
	msgAgentNotFound  = "agent not found"
	msgAgentForbidden = "agent is not available to this key"
	msgInternalError  = "internal server error"
)

// authorize 校验 sk-ag- 凭据与 Agent 授权。失败时已写出 JSON 错误响应，
// 第三个返回值为 false 时调用方必须立即返回。
// 判定顺序：token 缺失 401 → 密钥不存在/停用/过期 401 → Agent 不在启用注册表 404 → 无授权 403。
func (g *Gateway) authorize(w http.ResponseWriter, r *http.Request, name string) (*model.Agent, *model.APIKey, bool) {
	// 与 requestlog.Middleware 同为 generate-if-empty，外层已写则沿用，保证客户端与审计行对账。
	if w.Header().Get(requestlog.RequestIDHeader) == "" {
		w.Header().Set(requestlog.RequestIDHeader, requestlog.NewRequestID())
	}

	token := extractToken(r)
	if token == "" {
		httpx.WriteError(w, http.StatusUnauthorized, msgMissingAPIKey)
		return nil, nil, false
	}
	key, err := g.store.GetAPIKeyByTokenHash(r.Context(), model.HashToken(token))
	if err != nil || !key.Enabled {
		httpx.WriteError(w, http.StatusUnauthorized, msgInvalidAPIKey)
		return nil, nil, false
	}
	if rejectExpiredKey(r.Context(), g.store, key, time.Now()) {
		httpx.WriteError(w, http.StatusUnauthorized, msgInvalidAPIKey)
		return nil, nil, false
	}

	agent := g.registry.ByName(name)
	if agent == nil {
		httpx.WriteError(w, http.StatusNotFound, msgAgentNotFound)
		return nil, nil, false
	}
	granted, err := g.store.HasKeyAgent(r.Context(), key.ID, agent.ID)
	if err != nil {
		slog.Error("读取 Agent 密钥授权失败", "key_id", key.ID, "agent", name, "error", err)
		httpx.WriteError(w, http.StatusInternalServerError, msgInternalError)
		return nil, nil, false
	}
	if !granted {
		httpx.WriteError(w, http.StatusForbidden, msgAgentForbidden)
		return nil, nil, false
	}
	return agent, key, true
}

// extractToken 取 x-api-key 优先、回落 Authorization: Bearer，与 MCP 面一致。
func extractToken(r *http.Request) string {
	if token := strings.TrimSpace(r.Header.Get("x-api-key")); token != "" {
		return token
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
}

// rejectExpiredKey 与 internal/mcp/auth_key.go 的密钥过期判定等价：过期即拒绝，
// 并记录首次过期观测时间，仅在首次观测时发出一次 key.expired 事件。
func rejectExpiredKey(ctx context.Context, store *model.Store, key *model.APIKey, now time.Time) bool {
	if key.ExpiresAt == nil || !now.After(*key.ExpiresAt) {
		return false
	}
	first, err := store.MarkKeyExpiredIfFirst(ctx, key.ID, now.UTC())
	if err != nil {
		slog.Warn("Agent 网关记录密钥首次过期失败", "key_id", key.ID, "error", err)
		return true
	}
	if first {
		event.Emit(event.TypeKeyExpired, map[string]any{
			"key_id":  key.ID,
			"name":    key.Name,
			"user_id": key.UserID,
		})
	}
	return true
}
