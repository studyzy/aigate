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

// 本文件钉住语音合成 / 语音转写协议族的连通性早退：探测不发 chat 请求、不解析上游密钥，
// 以 HTTP 200 + 既有封闭 error_kind + 明确 message 说明不支持，且上游零请求。

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConnectivityAudioUnsupported(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	srv, _, adminToken := newAdminServer(t)

	var requests int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		t.Errorf("audio connectivity must not send an HTTP probe, got %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	for _, tc := range []struct{ protocolType, family string }{
		{"openai-speech", "speech"},
		{"openai-transcriptions", "transcription"},
	} {
		t.Run(tc.protocolType, func(t *testing.T) {
			id := createProbeModel(t, srv, adminToken, "m-"+tc.protocolType, tc.protocolType, upstream.URL+"/v1")
			status, resp := probeModel(t, srv, adminToken, id)
			assertAudioUnsupportedResponse(t, status, resp, tc.protocolType, tc.family)
		})
	}
	if requests != 0 {
		t.Fatalf("upstream received %d request(s), want 0", requests)
	}
}

// TestConnectivityAudioUnsupportedWithoutCredential 覆盖无凭据的音频模型：
// 早退必须发生在上游密钥解析之前，避免以 500 代替「不支持探测」的结果。
func TestConnectivityAudioUnsupportedWithoutCredential(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	srv, _, adminToken := newAdminServer(t)

	for _, tc := range []struct{ protocolType, family string }{
		{"openai-speech", "speech"},
		{"openai-transcriptions", "transcription"},
	} {
		t.Run(tc.protocolType, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models", adminToken, map[string]any{
				"provider":       "mock",
				"model_id":       "m-" + tc.protocolType + "-nocred",
				"model_name":     "m-" + tc.protocolType + "-nocred",
				"url":            "https://upstream.example/v1",
				"protocol_types": []string{tc.protocolType},
			})
			assertStatus(t, status, http.StatusCreated, body)
			id := mustDecode[modelResp](t, body).ID
			status, resp := probeModel(t, srv, adminToken, id)
			assertAudioUnsupportedResponse(t, status, resp, tc.protocolType, tc.family)
		})
	}
}

func assertAudioUnsupportedResponse(t *testing.T, status int, resp connectivityResp, protocolType, family string) {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (probe result in body)", status)
	}
	if resp.OK {
		t.Fatalf("resp = %+v, want ok=false", resp)
	}
	if resp.ErrorKind != "network_unreachable" {
		t.Fatalf("error_kind = %q, want %q", resp.ErrorKind, "network_unreachable")
	}
	if !strings.Contains(resp.Message, "not supported") {
		t.Fatalf("message = %q, want explicit unsupported wording", resp.Message)
	}
	if !strings.Contains(resp.Message, fmt.Sprintf("%s protocol %q", family, protocolType)) {
		t.Fatalf("message = %q, want %s protocol %q named", resp.Message, family, protocolType)
	}
	if !strings.Contains(resp.Message, "audio endpoint") {
		t.Fatalf("message = %q, want audio endpoint named", resp.Message)
	}
}
