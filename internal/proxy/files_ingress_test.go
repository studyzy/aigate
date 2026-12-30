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

package proxy_test

// 本文件钉住 Files 入口的上传与列表：鉴权、供应商代表行选择、逐字节转发与响应透传。

import (
	"net/http"
	"strings"
	"testing"
)

const (
	filesUpstreamReply = `{"object":"list","data":[]}`
	filesBoundary      = "files-boundary"
	filesUploadBody    = "--files-boundary\r\n" +
		"Content-Disposition: form-data; name=\"purpose\"\r\n\r\n" +
		"batch\r\n" +
		"--files-boundary\r\n" +
		"Content-Disposition: form-data; name=\"file\"; filename=\"data.jsonl\"\r\n" +
		"Content-Type: application/octet-stream\r\n\r\n" +
		"{\"x\":1}\r\n" +
		"--files-boundary--\r\n"
)

// newFilesEnv 构造一条指定供应商的上游模型行，并返回绑定的数据面密钥。
func newFilesEnv(t *testing.T, provider string, respond func(http.ResponseWriter, *http.Request)) (*env, string) {
	t.Helper()
	e := newEnv(t, respond)
	m := newProviderModel("files-model", e.upstream.URL+"/v1")
	m.Provider = provider
	mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)
	return e, token
}

// doFiles 向被测网关发出一次 Files 请求。
func doFiles(t *testing.T, e *env, method, path, token, contentType, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, e.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build files request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do files request: %v", err)
	}
	return resp
}

func TestFilesIngress_UploadAndList(t *testing.T) {
	e, token := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
	contentType := "multipart/form-data; boundary=" + filesBoundary

	resp := doFiles(t, e, http.MethodPost, "/v1/files", token, contentType, filesUploadBody)
	assertStatus(t, resp, http.StatusOK)
	if out := readBody(t, resp); out != filesUpstreamReply {
		t.Fatalf("upload response body = %q, want %q", out, filesUpstreamReply)
	}
	if got := e.rec.Method(); got != http.MethodPost {
		t.Fatalf("upstream method = %q, want POST", got)
	}
	if got := e.rec.Path(); got != "/v1/files" {
		t.Fatalf("upstream path = %q, want /v1/files", got)
	}
	if got := e.rec.Query(); got != "" {
		t.Fatalf("upstream query = %q, want empty", got)
	}
	if got := e.rec.RawBody(); string(got) != filesUploadBody {
		t.Fatalf("upstream body changed:\n got %q\nwant %q", got, filesUploadBody)
	}
	if got := e.rec.Header("Authorization"); got != "Bearer "+testUpstreamSecret {
		t.Fatalf("upstream Authorization = %q, want Bearer %s", got, testUpstreamSecret)
	}
	if got := e.rec.Header("Content-Type"); !strings.Contains(got, filesBoundary) {
		t.Fatalf("upstream Content-Type = %q, want boundary %q", got, filesBoundary)
	}

	resp = doFiles(t, e, http.MethodGet, "/v1/files?purpose=batch&limit=2", token, "", "")
	assertStatus(t, resp, http.StatusOK)
	if out := readBody(t, resp); out != filesUpstreamReply {
		t.Fatalf("list response body = %q, want %q", out, filesUpstreamReply)
	}
	if got := e.rec.Method(); got != http.MethodGet {
		t.Fatalf("upstream method = %q, want GET", got)
	}
	if got := e.rec.Path(); got != "/v1/files" {
		t.Fatalf("upstream path = %q, want /v1/files", got)
	}
	if got := e.rec.Query(); got != "purpose=batch&limit=2" {
		t.Fatalf("upstream query = %q, want purpose=batch&limit=2", got)
	}
	if got := e.rec.RawBody(); len(got) != 0 {
		t.Fatalf("upstream body = %q, want empty", got)
	}
	if got := e.rec.Header("Authorization"); got != "Bearer "+testUpstreamSecret {
		t.Fatalf("upstream Authorization = %q, want Bearer %s", got, testUpstreamSecret)
	}
	if got := e.rec.Calls(); got != 2 {
		t.Fatalf("upstream calls = %d, want 2", got)
	}
}

func TestFilesIngress_ProviderPrefixed(t *testing.T) {
	e, token := newFilesEnv(t, "azure-openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
	contentType := "multipart/form-data; boundary=" + filesBoundary

	for _, tc := range []struct {
		method, path, contentType, body string
	}{
		{method: http.MethodPost, path: "/azure-openai/v1/files", contentType: contentType, body: filesUploadBody},
		{method: http.MethodGet, path: "/azure-openai/v1/files", contentType: "", body: ""},
	} {
		resp := doFiles(t, e, tc.method, tc.path, token, tc.contentType, tc.body)
		assertStatus(t, resp, http.StatusOK)
		if out := readBody(t, resp); out != filesUpstreamReply {
			t.Fatalf("%s response body = %q, want %q", tc.method, out, filesUpstreamReply)
		}
		if got := e.rec.Method(); got != tc.method {
			t.Fatalf("upstream method = %q, want %q", got, tc.method)
		}
		if got := e.rec.Path(); got != "/v1/files" {
			t.Fatalf("upstream path = %q, want /v1/files", got)
		}
		if got := e.rec.RawBody(); string(got) != tc.body {
			t.Fatalf("upstream body = %q, want %q", got, tc.body)
		}
		if got := e.rec.Header("Authorization"); got != "Bearer "+testUpstreamSecret {
			t.Fatalf("upstream Authorization = %q, want Bearer %s", got, testUpstreamSecret)
		}
	}
	if got := e.rec.Calls(); got != 2 {
		t.Fatalf("upstream calls = %d, want 2", got)
	}
}
