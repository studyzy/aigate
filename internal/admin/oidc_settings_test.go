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
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

// movedConfigKeys 是已迁至 YAML、不应再出现在 settings API 中的旧配置键（含只写密钥键）。
var movedConfigKeys = []string{
	"smtp_host",
	"smtp_port",
	"smtp_username",
	"smtp_password",
	"smtp_password_set",
	"smtp_from",
	"smtp_security",
	"public_base_url",
	"oidc_enabled",
	"oidc_issuer_url",
	"oidc_client_id",
	"oidc_client_secret",
	"oidc_client_secret_set",
	"oidc_display_name",
}

// assertNoMovedConfigKeys 断言 settings 响应 JSON 不含任何已迁移配置键。
func assertNoMovedConfigKeys(t *testing.T, body []byte) {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode response map: %v, body: %s", err, body)
	}
	for _, key := range movedConfigKeys {
		if _, ok := raw[key]; ok {
			t.Errorf("settings response must not contain %q, body: %s", key, body)
		}
	}
}

// TestAdminSettingsDropsSMTPAndOIDCFields 覆盖迁至 YAML 后的 settings API 行为：
// GET 响应不含 smtp_*/oidc_*/public_base_url 键；PUT 携带旧字段仍返回 200 且不落库、GET 仍不含这些键。
func TestAdminSettingsDropsSMTPAndOIDCFields(t *testing.T) {
	srv, _, token := newAdminServer(t)

	t.Run("GET omits moved keys", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		assertNoMovedConfigKeys(t, body)
	})

	t.Run("PUT ignores legacy fields", func(t *testing.T) {
		_, beforeBody := doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		before := mustDecode[map[string]any](t, beforeBody)

		status, body := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
			"oidc_enabled":       true,
			"oidc_issuer_url":    "https://idp.example.com",
			"oidc_client_id":     "aigate-client",
			"oidc_client_secret": "s3cret",
			"public_base_url":    "https://aigate.example.com",
			"smtp_host":          "localhost",
			"smtp_port":          2525,
			"smtp_from":          "a@example.com",
			"smtp_security":      "none",
		})
		assertStatus(t, status, http.StatusOK, body)
		assertNoMovedConfigKeys(t, body)

		status, body = doRequest(t, srv, http.MethodGet, "/admin/settings", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		assertNoMovedConfigKeys(t, body)

		after := mustDecode[map[string]any](t, body)
		if !reflect.DeepEqual(before, after) {
			t.Errorf("legacy PUT must not change settings\nbefore=%v\nafter=%v", before, after)
		}
	})
}
