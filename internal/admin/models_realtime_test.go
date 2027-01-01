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

// 本文件钉住实时协议在管理面的枚举与 mode 派生：创建只接受单元素集合、
// discover 的 model_type 白名单与 /admin/service-models 的 mode 同步。

import (
	"github.com/tencentcloud/aigate/internal/admin"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestCreateModel_RealtimeSingleProtocol(t *testing.T) {
	t.Parallel()

	srv, _, adminToken := newAdminServer(t)
	for _, protocolType := range []string{"openai-realtime", "gemini-live"} {
		t.Run(protocolType, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models", adminToken, map[string]any{
				"provider":       "mock",
				"model_id":       "m-" + protocolType,
				"model_name":     "m-" + protocolType,
				"url":            "https://upstream.example/v1",
				"protocol_types": []string{protocolType},
			})
			assertStatus(t, status, http.StatusCreated, body)
			created := mustDecode[modelResp](t, body)
			if created.firstProtocol() != protocolType || created.Mode != "realtime" {
				t.Fatalf("created = (protocol=%q mode=%q), want (%q realtime)", created.firstProtocol(), created.Mode, protocolType)
			}
		})
	}
}

func TestCreateModel_RealtimeMixedProtocolsRejected(t *testing.T) {
	t.Parallel()

	srv, _, adminToken := newAdminServer(t)
	status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models", adminToken, map[string]any{
		"provider":       "mock",
		"model_id":       "m-realtime-mixed",
		"model_name":     "m-realtime-mixed",
		"url":            "https://upstream.example/v1",
		"protocol_types": []string{"openai-realtime", "openai-completions"},
	})
	assertStatus(t, status, http.StatusBadRequest, body)
	if !strings.Contains(string(body), "protocol_types must be one of") {
		t.Fatalf("error body = %s, want protocol_types validation error", body)
	}
}

func TestDiscoverModels_RealtimeTypeInWhitelist(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected discover path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-realtime"}]}`))
	}))
	defer upstream.Close()
	srv, _, adminToken := newAdminServer(t)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models/discover", adminToken, map[string]any{
		"model_type": "openai-realtime",
		"url":        upstream.URL + "/v1",
		"api_key":    "sk-inline",
	})
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[discoverResp](t, body)
	if !got.OK || len(got.Models) != 1 || got.Models[0] != "gpt-realtime" {
		t.Fatalf("discover result = %+v, want [gpt-realtime]", got)
	}

	status, body = doRequest(t, srv, http.MethodPost, "/admin/provider-models/discover", adminToken, map[string]any{
		"model_type": "unknown-protocol",
		"url":        upstream.URL + "/v1",
	})
	assertStatus(t, status, http.StatusBadRequest, body)
	for _, want := range []string{"openai-realtime", "gemini-live"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("model_type whitelist error = %s, want %q listed", body, want)
		}
	}
}

func TestListServiceModelsMode_Realtime(t *testing.T) {
	srv, _, adminToken := newAdminServerWithOpts(t, admin.WithRouterStrategies(stubStrategies{}))
	realtime := createModel(t, srv, adminToken, "mode-svc-realtime", "gemini-live")
	createServiceModel(t, srv, adminToken, "svc-realtime", realtime)

	status, body := doRequest(t, srv, http.MethodGet, "/admin/service-models", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	list := mustDecode[serviceModelListResp](t, body)
	for _, row := range list.ServiceModels {
		if row.Name != "svc-realtime" {
			continue
		}
		if row.Mode != "realtime" {
			t.Fatalf("mode of svc-realtime = %q, want realtime", row.Mode)
		}
		if !slices.Equal(row.Protocols, []string{"gemini-live"}) {
			t.Fatalf("protocols of svc-realtime = %v, want [gemini-live]", row.Protocols)
		}
		if row.ReviewerCompatible {
			t.Fatal("reviewer_compatible of realtime model = true, want false")
		}
		return
	}
	t.Fatalf("svc-realtime not found in %+v", list.ServiceModels)
}
