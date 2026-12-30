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

package cli_test

import (
	"bytes"
	"net/http"
	"testing"
)

// proxyConfigBody 是代理配置读取/更新响应体（与 Task 8 的 ProxyConfig 字段一致）。
const proxyConfigBody = `{"proxy_enabled":true,"hosts":[{"host":"api.openai.com","action":"inspect"}]}`

// proxyUpdateBody 是 config-update 经 --data 传入并期望逐字节送达的请求体。
const proxyUpdateBody = `{"hosts":[{"host":"api.openai.com","action":"inspect"}]}`

// proxyCABody 是 CA 下载响应体：PEM 文本需原样写 stdout。
const proxyCABody = "-----BEGIN CERTIFICATE-----\nfake-ca-cert\n-----END CERTIFICATE-----\n"

// TestProxyCommands 覆盖 proxy 资源三条命令：config-get 发 GET /admin/proxy/config，
// config-update 以 --data 原样发 PUT /admin/proxy/config，ca 原样输出 GET /admin/proxy/ca 的 PEM。
func TestProxyCommands(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		respBody   []byte
		wantMethod string
		wantPath   string
		wantBody   []byte
	}{
		{
			name:       "proxy config-get",
			args:       []string{"proxy", "config-get"},
			respBody:   []byte(proxyConfigBody),
			wantMethod: http.MethodGet,
			wantPath:   "/admin/proxy/config",
		},
		{
			name:       "proxy config-update --data",
			args:       []string{"proxy", "config-update", "--data", proxyUpdateBody},
			respBody:   []byte(proxyConfigBody),
			wantMethod: http.MethodPut,
			wantPath:   "/admin/proxy/config",
			wantBody:   []byte(proxyUpdateBody),
		},
		{
			name:       "proxy ca",
			args:       []string{"proxy", "ca"},
			respBody:   []byte(proxyCABody),
			wantMethod: http.MethodGet,
			wantPath:   "/admin/proxy/ca",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, ch := newRecordingServer(t, http.StatusOK, tc.respBody)
			got := runCLI(t, append([]string{"--url", srv.URL}, tc.args...)...)
			if got.code != 0 {
				t.Fatalf("code = %d, 期望 0 (stdout=%q stderr=%q)", got.code, got.stdout, got.stderr)
			}
			if got.stdout != string(tc.respBody) {
				t.Fatalf("stdout = %q, 期望原样 %q", got.stdout, tc.respBody)
			}
			if got.stderr != "" {
				t.Fatalf("2xx stderr 应为空，实际 %q", got.stderr)
			}
			rec := recvRecorded(t, ch)
			if rec.method != tc.wantMethod || rec.path != tc.wantPath {
				t.Fatalf("请求 = %s %s, 期望 %s %s", rec.method, rec.path, tc.wantMethod, tc.wantPath)
			}
			if !bytes.Equal(rec.body, tc.wantBody) {
				t.Fatalf("请求体 = %q, 期望 %q", rec.body, tc.wantBody)
			}
			wantCT := ""
			if tc.wantBody != nil {
				wantCT = "application/json"
			}
			if rec.contentType != wantCT {
				t.Fatalf("Content-Type = %q, 期望 %q", rec.contentType, wantCT)
			}
			if rec.auth != adminAuth {
				t.Fatalf("Authorization = %q, 期望管理面令牌 %q", rec.auth, adminAuth)
			}
		})
	}
}
