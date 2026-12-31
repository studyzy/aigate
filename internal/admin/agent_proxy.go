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

// 本文件实现 Agent HTTPS 透明代理的管理面配置与 CA 证书下载：
// handler 只做协议编解码、参数校验与审计埋点，配置读写经 Setting 的 proxy_* 列持久化。

import (
	"encoding/json"
	"net/http"

	"github.com/tencentcloud/aigate/internal/dto"
	"github.com/tencentcloud/aigate/internal/httpx"
	"github.com/tencentcloud/aigate/internal/model"
)

// agentProxyConfigUpdateRequest 是 PUT /admin/proxy/config 的请求体：hosts 为完整替换的主机规则数组。
type agentProxyConfigUpdateRequest struct {
	Hosts []dto.ProxyHostRule `json:"hosts"`
}

// handleGetAgentProxyConfig 实现 `GET /admin/proxy/config`：返回进程是否启用代理与当前主机规则。
func handleGetAgentProxyConfig(store *model.Store, enabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		rules, err := dto.DecodeProxyHosts(st.ProxyHosts)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, dto.ProxyConfig{ProxyEnabled: enabled, Hosts: rules})
	}
}

// handleUpdateAgentProxyConfig 实现 `PUT /admin/proxy/config`：严格校验后归一化写入 Setting.ProxyHosts，
// 成功返回更新后的配置并落 admin audit log；校验失败返回 400 且不改库。
func handleUpdateAgentProxyConfig(store *model.Store, enabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req agentProxyConfigUpdateRequest
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		rules, err := dto.NormalizeProxyHosts(req.Hosts)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		raw, err := json.Marshal(rules)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		before, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		prevRules, err := dto.DecodeProxyHosts(before.ProxyHosts)
		if err != nil {
			writeInternalError(w, err)
			return
		}
		if _, err := store.UpdateSettings(r.Context(), map[string]any{"proxy_hosts": string(raw)}); err != nil {
			writeInternalError(w, err)
			return
		}
		setAudit(r, auditActionUpdate, auditResourceAgentProxy, 0, "agent_proxy",
			auditChange{Field: "hosts", Before: prevRules, After: rules})
		httpx.WriteJSON(w, http.StatusOK, dto.ProxyConfig{ProxyEnabled: enabled, Hosts: rules})
	}
}

// handleGetAgentProxyCA 实现 `GET /admin/proxy/ca`：只返回 CA 公钥证书 PEM，
// 代理未启用或 CA 尚未生成时返回 409；私钥 ProxyCAKey 无任何导出通道。
func handleGetAgentProxyCA(store *model.Store, enabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !enabled {
			httpx.WriteError(w, http.StatusConflict, "proxy is not enabled")
			return
		}
		st, err := store.GetSettings(r.Context())
		if err != nil {
			writeInternalError(w, err)
			return
		}
		if st.ProxyCACert == "" {
			httpx.WriteError(w, http.StatusConflict, "proxy is not enabled")
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Header().Set("Content-Disposition", `attachment; filename="aigate-proxy-ca.pem"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(st.ProxyCACert))
	}
}
