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
	"net/http"
	"strings"
	"testing"
)

// oidcSettingsResp 是 settings 响应中 OIDC 字段的测试视图。
type oidcSettingsResp struct {
	OIDCEnabled         bool   `json:"oidc_enabled"`
	OIDCIssuerURL       string `json:"oidc_issuer_url"`
	OIDCClientID        string `json:"oidc_client_id"`
	OIDCClientSecretSet bool   `json:"oidc_client_secret_set"`
	OIDCDisplayName     string `json:"oidc_display_name"`
	PublicBaseURL       string `json:"public_base_url"`
}

// assertNoOIDCSecretKey 断言响应 JSON 中不存在 oidc_client_secret 键。
func assertNoOIDCSecretKey(t *testing.T, body []byte) {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode response map: %v, body: %s", err, body)
	}
	if _, ok := raw["oidc_client_secret"]; ok {
		t.Fatalf("response must not contain oidc_client_secret key, body: %s", body)
	}
}

// TestAdminSettingsOIDC 覆盖 OIDC 设置默认值、候选态校验、密钥只写不回显、
// 省略密钥保持原值与审计脱敏。
func TestAdminSettingsOIDC(t *testing.T) {
	withTestMasterKey(t, testMasterKey)

	t.Run("defaults", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[map[string]any](t, body)
		for key, want := range map[string]any{
			"oidc_enabled":           false,
			"oidc_issuer_url":        "",
			"oidc_client_id":         "",
			"oidc_client_secret_set": false,
			"oidc_display_name":      "",
		} {
			val, ok := got[key]
			if !ok {
				t.Errorf("response missing key %q, body: %s", key, body)
				continue
			}
			if val != want {
				t.Errorf("%s = %v, want %v", key, val, want)
			}
		}
		assertNoOIDCSecretKey(t, body)
	})

	t.Run("enabling without credentials rejected", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_enabled": true,
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		want := "oidc_issuer_url, oidc_client_id and oidc_client_secret are required when oidc_enabled is true"
		if msg := decodeError(t, body).Error.Message; msg != want {
			t.Errorf("error = %q, want %q", msg, want)
		}

		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[oidcSettingsResp](t, body); got.OIDCEnabled {
			t.Errorf("invalid update must not persist, got %+v", got)
		}
	})

	t.Run("issuer must be https", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_enabled":       true,
			"oidc_issuer_url":    "http://idp.example.com",
			"oidc_client_id":     "aigate-client",
			"oidc_client_secret": "s3cret",
			"public_base_url":    "https://aigate.example.com",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; msg != "oidc_issuer_url must be an https URL" {
			t.Errorf("error = %q, want oidc_issuer_url must be an https URL", msg)
		}

		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[oidcSettingsResp](t, body)
		if got.OIDCEnabled || got.OIDCIssuerURL != "" || got.OIDCClientID != "" ||
			got.OIDCClientSecretSet || got.PublicBaseURL != "" {
			t.Errorf("invalid update must not persist, got %+v", got)
		}
	})

	t.Run("valid config and secret stays write-only", func(t *testing.T) {
		srv, store, token := newAdminServer(t)
		ctx := context.Background()

		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_enabled":       true,
			"oidc_issuer_url":    "http://127.0.0.1:8080",
			"oidc_client_id":     "aigate-client",
			"oidc_client_secret": "s3cret",
			"oidc_display_name":  "Corp SSO",
			"public_base_url":    "https://aigate.example.com",
		})
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[oidcSettingsResp](t, body)
		if !got.OIDCEnabled || got.OIDCIssuerURL != "http://127.0.0.1:8080" ||
			got.OIDCClientID != "aigate-client" || !got.OIDCClientSecretSet ||
			got.OIDCDisplayName != "Corp SSO" {
			t.Errorf("oidc response = %+v", got)
		}
		assertNoOIDCSecretKey(t, body)
		if strings.Contains(string(body), "s3cret") {
			t.Errorf("response must not contain plaintext secret, body: %s", body)
		}

		st, err := store.GetSettings(ctx)
		if err != nil {
			t.Fatalf("GetSettings: %v", err)
		}
		if !strings.HasPrefix(st.OIDCClientSecret, "enc:v2:") || strings.Contains(st.OIDCClientSecret, "s3cret") {
			t.Errorf("stored oidc_client_secret want enc:v2: ciphertext, got %q", st.OIDCClientSecret)
		}
		cfg, err := store.GetOIDCSettings(ctx)
		if err != nil {
			t.Fatalf("GetOIDCSettings: %v", err)
		}
		if !cfg.Enabled || cfg.IssuerURL != "http://127.0.0.1:8080" ||
			cfg.ClientID != "aigate-client" || cfg.ClientSecret != "s3cret" ||
			cfg.DisplayName != "Corp SSO" || cfg.PublicBaseURL != "https://aigate.example.com" {
			t.Errorf("GetOIDCSettings = %+v", cfg)
		}

		// 只改 display_name（不传 secret）：已存密钥保持原值。
		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_display_name": "Corp SSO 2",
		})
		assertStatus(t, status, http.StatusOK, body)
		got = mustDecode[oidcSettingsResp](t, body)
		if !got.OIDCClientSecretSet || got.OIDCDisplayName != "Corp SSO 2" {
			t.Errorf("display-only update response = %+v", got)
		}
		assertNoOIDCSecretKey(t, body)
		cfg, err = store.GetOIDCSettings(ctx)
		if err != nil {
			t.Fatalf("GetOIDCSettings after display-only update: %v", err)
		}
		if cfg.ClientSecret != "s3cret" || cfg.DisplayName != "Corp SSO 2" {
			t.Errorf("secret want unchanged s3cret and display name updated, got %+v", cfg)
		}
	})

	t.Run("enabled requires public_base_url", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_enabled":       true,
			"oidc_issuer_url":    "http://127.0.0.1:8080",
			"oidc_client_id":     "aigate-client",
			"oidc_client_secret": "s3cret",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; msg != "public_base_url is required when oidc_enabled is true" {
			t.Errorf("error = %q, want public_base_url is required when oidc_enabled is true", msg)
		}
	})

	t.Run("enabled rejects public_base_url with path", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		// 未启用时格式校验保持原样：允许保存带路径的地址。
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_enabled":    false,
			"public_base_url": "https://aigate.example.com/ui",
		})
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[oidcSettingsResp](t, body); got.PublicBaseURL != "https://aigate.example.com/ui" {
			t.Errorf("disabled public_base_url = %q, want path preserved", got.PublicBaseURL)
		}

		// 启用时拒绝带路径的 public_base_url，且不落库。
		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_enabled":       true,
			"oidc_issuer_url":    "http://127.0.0.1:8080",
			"oidc_client_id":     "aigate-client",
			"oidc_client_secret": "s3cret",
			"public_base_url":    "https://aigate.example.com/ui",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; msg != "public_base_url must not contain a path when oidc is enabled" {
			t.Errorf("error = %q, want public_base_url must not contain a path when oidc is enabled", msg)
		}
		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[oidcSettingsResp](t, body)
		if got.OIDCEnabled || got.OIDCIssuerURL != "" || got.OIDCClientID != "" ||
			got.OIDCClientSecretSet || got.PublicBaseURL != "https://aigate.example.com/ui" {
			t.Errorf("rejected path update must not persist oidc config, got %+v", got)
		}

		// 裸源地址可启用 OIDC。
		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_enabled":       true,
			"oidc_issuer_url":    "http://127.0.0.1:8080",
			"oidc_client_id":     "aigate-client",
			"oidc_client_secret": "s3cret",
			"public_base_url":    "https://aigate.example.com",
		})
		assertStatus(t, status, http.StatusOK, body)
		got = mustDecode[oidcSettingsResp](t, body)
		if !got.OIDCEnabled || got.PublicBaseURL != "https://aigate.example.com" {
			t.Errorf("bare public_base_url enable = %+v", got)
		}
	})

	t.Run("disabled still validates formats and lengths", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		cases := []struct {
			name    string
			body    map[string]any
			wantErr string
		}{
			{
				name:    "invalid issuer format",
				body:    map[string]any{"oidc_enabled": false, "oidc_issuer_url": "ftp://x"},
				wantErr: "oidc_issuer_url must be an https URL",
			},
			{
				name:    "issuer too long",
				body:    map[string]any{"oidc_enabled": false, "oidc_issuer_url": "https://idp.example.com/" + strings.Repeat("a", 500)},
				wantErr: "oidc_issuer_url is too long",
			},
			{
				name:    "client_id too long",
				body:    map[string]any{"oidc_enabled": false, "oidc_client_id": strings.Repeat("c", 256)},
				wantErr: "oidc_client_id is too long",
			},
			{
				name:    "display_name too long",
				body:    map[string]any{"oidc_enabled": false, "oidc_display_name": strings.Repeat("x", 65)},
				wantErr: "oidc_display_name is too long",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, tc.body)
				assertStatus(t, status, http.StatusBadRequest, body)
				if msg := decodeError(t, body).Error.Message; msg != tc.wantErr {
					t.Errorf("error = %q, want %q", msg, tc.wantErr)
				}
			})
		}

		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[oidcSettingsResp](t, body)
		if got.OIDCEnabled || got.OIDCIssuerURL != "" || got.OIDCClientID != "" ||
			got.OIDCClientSecretSet || got.OIDCDisplayName != "" {
			t.Errorf("invalid updates must not persist, got %+v", got)
		}
	})

	t.Run("invalid saved public_base_url fails oidc validation", func(t *testing.T) {
		srv, store, token := newAdminServer(t)
		if _, err := store.UpdateSettings(context.Background(), map[string]any{
			"oidc_enabled":       true,
			"oidc_issuer_url":    "https://idp.example.com",
			"oidc_client_id":     "aigate-client",
			"oidc_client_secret": "seeded-placeholder",
			"public_base_url":    "ftp://broken",
		}); err != nil {
			t.Fatalf("seed invalid oidc config: %v", err)
		}
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_display_name": "Corp SSO",
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; msg != "public_base_url must be an http(s) URL" {
			t.Errorf("error = %q, want public_base_url must be an http(s) URL", msg)
		}

		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[oidcSettingsResp](t, body); got.OIDCDisplayName != "" {
			t.Errorf("invalid update must not persist, got %+v", got)
		}
	})

	t.Run("audit masks client secret", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_enabled":    false,
			"oidc_issuer_url": "https://idp.example.com",
			"oidc_client_id":  "aigate-client",
		})
		assertStatus(t, status, http.StatusOK, body)

		const plainSecret = "oidc-super-secret-value"
		status, body = doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_client_secret": plainSecret,
		})
		assertStatus(t, status, http.StatusOK, body)
		if !mustDecode[oidcSettingsResp](t, body).OIDCClientSecretSet {
			t.Errorf("oidc_client_secret_set want true after setting secret")
		}

		status, body = doRequest(t, srv,
			http.MethodGet, "/admin/audit-logs?action=update&resource_type=settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		logs := mustDecode[auditLogListResp](t, body).Logs
		if len(logs) == 0 {
			t.Fatalf("no settings audit logs found")
		}
		found := false
		for _, row := range logs {
			for _, change := range row.Changes {
				if change["field"] != "oidc_client_secret" {
					continue
				}
				found = true
				if change["before"] != "***" || change["after"] != "***" {
					t.Errorf("oidc_client_secret audit change want ***/***, got %v/%v",
						change["before"], change["after"])
				}
			}
		}
		if !found {
			t.Fatalf("no oidc_client_secret audit change found, logs: %+v", logs)
		}
		if strings.Contains(string(body), plainSecret) {
			t.Errorf("audit response must not contain plaintext secret, body: %s", body)
		}
		if strings.Contains(string(body), "enc:v1:") || strings.Contains(string(body), "enc:v2:") {
			t.Errorf("audit response must not contain ciphertext secret, body: %s", body)
		}
	})
}
