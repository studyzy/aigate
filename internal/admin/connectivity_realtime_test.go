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

// 本文件钉住实时协议的连通性早退：探测不发 /v1/chat/completions，
// 以 HTTP 200 + 既有封闭 error_kind + 明确 message 说明不支持。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var connectivityErrorKinds = map[string]bool{
	"network_unreachable": true,
	"invalid_api_key":     true,
	"forbidden":           true,
	"rate_limited":        true,
	"upstream_server":     true,
	"upstream_client":     true,
}

func TestConnectivityRealtimeUnsupported(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	srv, _, adminToken := newAdminServer(t)

	var requests int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		t.Errorf("realtime connectivity must not send an HTTP probe, got %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	for _, protocolType := range []string{"openai-realtime", "gemini-live"} {
		t.Run(protocolType, func(t *testing.T) {
			id := createProbeModel(t, srv, adminToken, "m-"+protocolType, protocolType, upstream.URL+"/v1")
			status, resp := probeModel(t, srv, adminToken, id)
			assertRealtimeUnsupportedResponse(t, status, resp, protocolType)
		})
	}
	if requests != 0 {
		t.Fatalf("upstream received %d request(s), want 0", requests)
	}
}

// TestConnectivityRealtimeUnsupportedWithoutCredential 覆盖无凭据的实时模型：
// 早退必须发生在上游密钥解析之前，避免以 500 代替「不支持探测」的结果。
func TestConnectivityRealtimeUnsupportedWithoutCredential(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	srv, _, adminToken := newAdminServer(t)
	status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models", adminToken, map[string]any{
		"provider":       "mock",
		"model_id":       "m-realtime-nocred",
		"model_name":     "m-realtime-nocred",
		"url":            "https://upstream.example/v1",
		"protocol_types": []string{"openai-realtime"},
	})
	assertStatus(t, status, http.StatusCreated, body)
	id := mustDecode[modelResp](t, body).ID

	status, resp := probeModel(t, srv, adminToken, id)
	assertRealtimeUnsupportedResponse(t, status, resp, "openai-realtime")
}

func assertRealtimeUnsupportedResponse(t *testing.T, status int, resp connectivityResp, protocolType string) {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (probe result in body)", status)
	}
	if resp.OK {
		t.Fatalf("resp = %+v, want ok=false", resp)
	}
	if !connectivityErrorKinds[resp.ErrorKind] {
		t.Fatalf("error_kind = %q, want a value in the closed enum", resp.ErrorKind)
	}
	if !strings.Contains(strings.ToLower(resp.Message), "not supported") {
		t.Fatalf("message = %q, want explicit unsupported wording", resp.Message)
	}
	if !strings.Contains(resp.Message, protocolType) || !strings.Contains(resp.Message, "realtime") {
		t.Fatalf("message = %q, want realtime protocol named", resp.Message)
	}
}
