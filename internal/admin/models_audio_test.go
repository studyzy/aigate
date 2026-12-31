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
	"net/http"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// 音频协议（语音合成 / 语音转写）纳入管理面协议白名单，未显式指定时默认按 per_token 计费。
func TestValidModelType_AudioProtocols(t *testing.T) {
	t.Parallel()

	srv, _, token := newAdminServer(t)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models", token, map[string]any{
		"provider": "mock", "model_id": "audio-invalid", "url": "https://upstream.example/v1",
		"protocol_types": []string{"bogus-audio-type"},
	})
	assertStatus(t, status, http.StatusBadRequest, body)
	for _, want := range []string{"openai-speech", "openai-transcriptions"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("error must list %s: %s", want, body)
		}
	}

	for _, protocolType := range []string{"openai-speech", "openai-transcriptions"} {
		t.Run(protocolType, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models", token, map[string]any{
				"provider": "mock", "model_id": "m-" + protocolType,
				"url":            "https://upstream.example/v1",
				"protocol_types": []string{protocolType},
			})
			assertStatus(t, status, http.StatusCreated, body)
			created := mustDecode[modelResp](t, body)
			if created.BillingMode != model.BillingModePerToken {
				t.Fatalf("billing_mode = %q, want per_token", created.BillingMode)
			}
			if created.firstProtocol() != protocolType {
				t.Fatalf("protocol_types = %v, want [%s]", created.ProtocolTypes, protocolType)
			}
		})
	}
}
