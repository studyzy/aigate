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

package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/admin"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/dto"
	"github.com/tencentcloud/aigate/internal/model"
)

// newAgentProxyAdminServer 装配启用了 Agent 透明代理的管理面服务并预置管理员用户。
func newAgentProxyAdminServer(t *testing.T) (*httptest.Server, *model.Store, string) {
	t.Helper()
	return newAgentProxyAdminServerWithEnabled(t, true)
}

// newAgentProxyAdminServerWithEnabled 按启用开关装配管理面服务并预置管理员用户。
func newAgentProxyAdminServerWithEnabled(t *testing.T, enabled bool) (*httptest.Server, *model.Store, string) {
	t.Helper()
	store := newTestStore(t)
	mux := http.NewServeMux()
	admin.Register(mux, store, billing.NewStoreSource(store), nil, nil, nil, nil, nil, nil, nil,
		admin.WithAgentProxyEnabled(enabled))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, token := seedAdmin(t, store)
	return srv, store, token
}

// TestAgentProxyConfigGetAndUpdate 覆盖代理配置读取、归一化写入、回读、落库与审计。
func TestAgentProxyConfigGetAndUpdate(t *testing.T) {
	srv, store, token := newAgentProxyAdminServer(t)

	status, body := doRequest(t, srv, http.MethodGet, "/admin/proxy/config", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	cfg := mustDecode[dto.ProxyConfig](t, body)
	if !cfg.ProxyEnabled {
		t.Fatalf("proxy_enabled = false, want true")
	}
	if cfg.Hosts == nil || len(cfg.Hosts) != 0 {
		t.Fatalf("initial hosts = %#v, want empty non-nil slice", cfg.Hosts)
	}
	if rows := loadAuditRows(t, store, model.AdminAuditLogFilter{ResourceType: "agent_proxy"}); len(rows) != 0 {
		t.Fatalf("GET /admin/proxy/config wrote %d audit rows, want 0", len(rows))
	}

	status, body = doRequest(t, srv, http.MethodPut, "/admin/proxy/config", token, map[string]any{
		"hosts": []map[string]any{
			{"host": "API.Anthropic.com", "action": "inspect"},
			{"host": "tunnel.test", "action": "tunnel"},
		},
	})
	assertStatus(t, status, http.StatusOK, body)
	want := []dto.ProxyHostRule{
		{Host: "api.anthropic.com", Action: dto.ProxyActionInspect},
		{Host: "tunnel.test", Action: dto.ProxyActionTunnel},
	}
	updated := mustDecode[dto.ProxyConfig](t, body)
	if !updated.ProxyEnabled {
		t.Fatalf("update response proxy_enabled = false, want true")
	}
	if !reflect.DeepEqual(updated.Hosts, want) {
		t.Fatalf("update response hosts = %#v, want %#v", updated.Hosts, want)
	}

	status, body = doRequest(t, srv, http.MethodGet, "/admin/proxy/config", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	reread := mustDecode[dto.ProxyConfig](t, body)
	if !reread.ProxyEnabled || !reflect.DeepEqual(reread.Hosts, want) {
		t.Fatalf("reread = %+v, want enabled=true hosts=%#v", reread, want)
	}

	st, err := store.GetSettings(context.Background())
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	const wantJSON = `[{"host":"api.anthropic.com","action":"inspect"},{"host":"tunnel.test","action":"tunnel"}]`
	if st.ProxyHosts != wantJSON {
		t.Fatalf("stored proxy_hosts = %q, want %q", st.ProxyHosts, wantJSON)
	}

	rows := loadAuditRows(t, store, model.AdminAuditLogFilter{Action: "update", ResourceType: "agent_proxy"})
	if len(rows) != 1 {
		t.Fatalf("update audit rows = %d, want 1", len(rows))
	}
	changes := decodeAuditChanges(t, rows[0])
	hostsChange := auditChangeByField(t, changes, "hosts")
	rawBefore, err := json.Marshal(hostsChange["before"])
	if err != nil {
		t.Fatalf("marshal audit before: %v", err)
	}
	if string(rawBefore) != "[]" {
		t.Fatalf("audit hosts before = %s, want []", rawBefore)
	}
	rawAfter, err := json.Marshal(hostsChange["after"])
	if err != nil {
		t.Fatalf("marshal audit after: %v", err)
	}
	var afterRules []dto.ProxyHostRule
	if err := json.Unmarshal(rawAfter, &afterRules); err != nil {
		t.Fatalf("decode audit after: %v, raw: %s", err, rawAfter)
	}
	if !reflect.DeepEqual(afterRules, want) {
		t.Fatalf("audit hosts after = %#v, want %#v", afterRules, want)
	}
}

// TestAgentProxyConfigRejectsInvalidHosts 覆盖非法规则 400 不改库与未启用时的 proxy_enabled。
func TestAgentProxyConfigRejectsInvalidHosts(t *testing.T) {
	srv, store, token := newAgentProxyAdminServer(t)

	const seededJSON = `[{"host":"api.anthropic.com","action":"inspect"}]`
	status, body := doRequest(t, srv, http.MethodPut, "/admin/proxy/config", token, map[string]any{
		"hosts": []map[string]any{{"host": "api.anthropic.com", "action": "inspect"}},
	})
	assertStatus(t, status, http.StatusOK, body)

	invalid := []struct {
		name  string
		hosts []map[string]any
	}{
		{"host with scheme", []map[string]any{{"host": "https://api.openai.com", "action": "inspect"}}},
		{"host with port", []map[string]any{{"host": "api.openai.com:443", "action": "inspect"}}},
		{"host wildcard", []map[string]any{{"host": "*.openai.com", "action": "inspect"}}},
		{"host ip literal", []map[string]any{{"host": "10.0.0.1", "action": "inspect"}}},
		{"invalid action", []map[string]any{{"host": "api.openai.com", "action": "block"}}},
		{"duplicate host", []map[string]any{
			{"host": "API.OpenAI.com", "action": "inspect"},
			{"host": "api.openai.com", "action": "tunnel"},
		}},
	}
	for _, tc := range invalid {
		status, body = doRequest(t, srv, http.MethodPut, "/admin/proxy/config", token, map[string]any{
			"hosts": tc.hosts,
		})
		if status != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400, body: %s", tc.name, status, body)
		}
	}
	st, err := store.GetSettings(context.Background())
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	if st.ProxyHosts != seededJSON {
		t.Fatalf("proxy_hosts after rejected updates = %q, want %q", st.ProxyHosts, seededJSON)
	}

	disabledSrv, _, disabledToken := newAgentProxyAdminServerWithEnabled(t, false)
	status, body = doRequest(t, disabledSrv, http.MethodGet, "/admin/proxy/config", disabledToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	disabledCfg := mustDecode[dto.ProxyConfig](t, body)
	if disabledCfg.ProxyEnabled {
		t.Fatalf("disabled server proxy_enabled = true, want false")
	}
	if disabledCfg.Hosts == nil || len(disabledCfg.Hosts) != 0 {
		t.Fatalf("disabled server hosts = %#v, want empty non-nil slice", disabledCfg.Hosts)
	}
}

// TestAgentProxyCADownload 覆盖 CA 下载的 409 条件、响应头与证书原文。
func TestAgentProxyCADownload(t *testing.T) {
	disabledSrv, _, disabledToken := newAgentProxyAdminServerWithEnabled(t, false)
	status, body := doRequest(t, disabledSrv, http.MethodGet, "/admin/proxy/ca", disabledToken, nil)
	assertStatus(t, status, http.StatusConflict, body)
	if msg := decodeError(t, body).Error.Message; msg != "proxy is not enabled" {
		t.Fatalf("disabled CA error message = %q, want %q", msg, "proxy is not enabled")
	}

	srv, store, token := newAgentProxyAdminServer(t)
	status, body = doRequest(t, srv, http.MethodGet, "/admin/proxy/ca", token, nil)
	assertStatus(t, status, http.StatusConflict, body)
	if msg := decodeError(t, body).Error.Message; msg != "proxy is not enabled" {
		t.Fatalf("missing CA error message = %q, want %q", msg, "proxy is not enabled")
	}

	const cert = "-----BEGIN CERTIFICATE-----\nMIIBTESTCERT\n-----END CERTIFICATE-----\n"
	const secret = "SECRET"
	if _, err := store.UpdateSettings(context.Background(), map[string]any{
		"proxy_ca_cert": cert,
		"proxy_ca_key":  secret,
	}); err != nil {
		t.Fatalf("save proxy ca: %v", err)
	}

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/admin/proxy/ca", nil)
	if err != nil {
		t.Fatalf("build CA request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("request CA: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read CA response: %v", err)
	}
	assertStatus(t, resp.StatusCode, http.StatusOK, raw)
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-pem-file" {
		t.Fatalf("Content-Type = %q, want application/x-pem-file", ct)
	}
	if cd := resp.Header.Get("Content-Disposition"); cd != `attachment; filename="aigate-proxy-ca.pem"` {
		t.Fatalf("Content-Disposition = %q, want attachment filename", cd)
	}
	if string(raw) != cert {
		t.Fatalf("CA body = %q, want cert verbatim", raw)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("CA body leaked proxy_ca_key: %s", raw)
	}
}
