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

// Package userapi 实现网关用户面 API（`/api/user/*`）与网页登录/退出（`/api/auth/*`）：
// 个人信息、本人配额与本人用量查询、本月提额申请、改密、本人自助密钥与访问 token 管理，
// 以及登录会话的签发与撤销。
//
// 除登录/退出外，全部用户面路由统一经 auth.RequireUser 鉴权（user 与 admin 角色均可通过）。
// 行级隔离：user 角色的用量查询强制 user_id = 自己（请求中的 user_id 一律忽略）；
// admin 角色可用 `?user_id=` 查询任意用户，缺省查询自己。
// handler 只做协议编解码、鉴权编排与参数校验，业务与持久化下沉到 model / quota 包。
package userapi

import (
	"net/http"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/auth"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/ratelimit"
)

// Option 是 Register 的可选装配项。
type Option func(*registerOptions)

type registerOptions struct {
	agentIcons    func() []agentua.Profile
	oidc          OIDCConfig
	onUserCreated func(uint)
}

// WithAgentIconsProvider 注入 Agent 图标内存快照读取函数；未设置时回读数据库。
func WithAgentIconsProvider(fn func() []agentua.Profile) Option {
	return func(o *registerOptions) {
		o.agentIcons = fn
	}
}

// WithUserCreatedHook 注入用户登录/建号成功后的回调（生产传 Provisioner.Enqueue）。
func WithUserCreatedHook(fn func(uint)) Option {
	return func(o *registerOptions) {
		o.onUserCreated = fn
	}
}

// WithOIDC 注入启动配置中的 OIDC 单点登录配置；未注入时视为未启用。
func WithOIDC(cfg OIDCConfig) Option {
	return func(o *registerOptions) {
		o.oidc = cfg
	}
}

// Register 在 mux 上注册全部用户面路由；limiter 为 nil 时不做登录限流。
// opts 用于可选装配（如 WithAgentIconsProvider 注入内存图标快照）。
func Register(mux *http.ServeMux, store *model.Store, limiter ratelimit.Limiter, opts ...Option) {
	var cfg registerOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	m := http.NewServeMux()

	m.HandleFunc("GET /api/user/me", handleMe(store))
	m.HandleFunc("GET /api/user/quota", handleQuota(store))
	m.HandleFunc("GET /api/user/quota-requests", handleListQuotaRequests(store))
	m.HandleFunc("POST /api/user/quota-requests", handleCreateQuotaRequest(store))
	m.HandleFunc("POST /api/user/quota-requests/{id}/withdraw", handleWithdrawQuotaRequest(store))
	m.HandleFunc("GET /api/user/usage/summary", handleUsageSummary(store))
	m.HandleFunc("GET /api/user/usage/dashboard", handleUsageDashboard(store))
	m.HandleFunc("GET /api/user/usage/logs", handleUsageLogs(store))
	m.HandleFunc("GET /api/user/usage/by-model", handleUsageByModel(store))

	m.HandleFunc("POST /api/user/keys", handleCreateUserKey(store))
	m.HandleFunc("GET /api/user/keys", handleListUserKeys(store))
	m.HandleFunc("GET /api/user/keys/{id}", handleGetUserKey(store))
	m.HandleFunc("PUT /api/user/keys/{id}", handleUpdateUserKey(store))
	m.HandleFunc("DELETE /api/user/keys/{id}", handleDeleteUserKey(store))
	m.HandleFunc("POST /api/user/keys/{id}/rotate", handleRotateUserKey(store))
	m.HandleFunc("GET /api/user/keys/{id}/usage", handleUserKeyUsage(store))
	m.HandleFunc("GET /api/user/models", handleUserModels(store))
	m.HandleFunc("GET /api/user/agent-icons", handleListAgentIcons(store, cfg.agentIcons))
	m.HandleFunc("GET /api/user/projects", handleUserProjects(store))
	m.HandleFunc("PUT /api/user/password", handleChangePassword(store))
	m.HandleFunc("GET /api/user/token", handleTokenStatus())
	m.HandleFunc("POST /api/user/token", handleRotateToken(store))

	m.HandleFunc("GET /api/user/notifications", handleListNotifications(store))
	m.HandleFunc("POST /api/user/notifications/read-all", handleMarkAllNotificationsRead(store))
	m.HandleFunc("POST /api/user/notifications/{id}/read", handleMarkNotificationRead(store))

	// 登录/退出不进 RequireUser：退出时由 handler 自行校验会话与 CSRF。
	mux.HandleFunc("POST /api/auth/login", handleLogin(store, limiter))
	mux.HandleFunc("POST /api/auth/logout", handleLogout(store))
	mux.HandleFunc("GET /api/auth/providers", handleOIDCProviders(cfg.oidc))
	mux.HandleFunc("GET /api/auth/oidc/start", handleOIDCStart(store, limiter, cfg.oidc))
	mux.HandleFunc("GET /api/auth/oidc/callback", handleOIDCCallback(store, cfg.oidc, cfg.onUserCreated))
	mux.Handle("/api/user/", auth.RequireUser(store, m))
}

// currentUser 取出鉴权中间件注入的当前用户；缺失视为内部编排错误。
func currentUser(w http.ResponseWriter, r *http.Request) (*model.User, bool) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, http.StatusInternalServerError, "user missing from context")
		return nil, false
	}
	return u, true
}

// writeInternalError 统一处理用户面内部错误：详细原因记日志，对外只返回通用文案。
func writeInternalError(w http.ResponseWriter, err error) {
	logger.Error("user api internal error", "error", err)
	httpx.WriteError(w, http.StatusInternalServerError, "internal server error")
}

// writeLookupError 统一处理「查找目标」错误：不存在 → 404，其余 → 500。
func writeLookupError(w http.ResponseWriter, err error, name string) {
	if model.IsNotFound(err) {
		httpx.WriteError(w, http.StatusNotFound, name+" not found")
		return
	}
	writeInternalError(w, err)
}

// writeMutationError 把 model 层写操作错误映射为响应：
// 参数校验类（model.ValidationError）→ 400 原文；其余（事务/驱动错误）→ 500 通用文案。
func writeMutationError(w http.ResponseWriter, err error) {
	if model.IsValidationError(err) {
		httpx.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeInternalError(w, err)
}
