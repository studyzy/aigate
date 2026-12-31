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
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/proxy"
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
	return newFilesEnvWithOptions(t, provider, respond, nil)
}

// newFilesEnvWithOptions 与 newFilesEnv 共用夹具构造点，仅额外在注册路由前装配 handler。
func newFilesEnvWithOptions(
	t *testing.T,
	provider string,
	respond func(http.ResponseWriter, *http.Request),
	configure func(*proxy.Handler),
) (*env, string) {
	t.Helper()
	e := newEnvWithOptions(t, respond, configure)
	m := newProviderModel("files-model", e.upstream.URL+"/v1")
	m.Provider = provider
	mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)
	return e, token
}

// doFiles 向被测网关发出一次 Files 请求。
func doFiles(t *testing.T, e *env, method, path, token, contentType, body string) *http.Response {
	t.Helper()
	return doFilesWithHeaders(t, e, method, path, token, contentType, body, nil)
}

// doFilesWithHeaders 追加自定义客户端头，用于验证客户端头不会带到上游。
func doFilesWithHeaders(
	t *testing.T,
	e *env,
	method, path, token, contentType, body string,
	headers map[string]string,
) *http.Response {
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
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do files request: %v", err)
	}
	return resp
}

// assertFilesErrorEnvelope 钉住网关自身错误的逐字 JSON 错误体与 Content-Type。
func assertFilesErrorEnvelope(t *testing.T, resp *http.Response, status int, message string) {
	t.Helper()
	assertStatus(t, resp, status)
	want := "{\"error\":{\"message\":\"" + message + "\",\"type\":\"error\",\"code\":" + strconv.Itoa(status) + "}}\n"
	if got := readBody(t, resp); got != want {
		t.Fatalf("error body = %q, want %q", got, want)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("error Content-Type = %q, want application/json", got)
	}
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

const (
	filesRetrieveReply = `{"id":"file-1","object":"file","filename":"data.jsonl"}`
	filesContentReply  = "raw content bytes\nsecond line\n"
	filesDeleteReply   = `{"id":"file-1","object":"file","deleted":true}`
	filesDisposition   = `attachment; filename="data.jsonl"`
)

// TestFilesIngress_IDEndpoints 钉住查询 / 内容 / 删除三个 ID 端点：两种路径形式下的方法、路径与逐字节响应透传。
func TestFilesIngress_IDEndpoints(t *testing.T) {
	cases := []struct {
		name, prefix, provider, method, idPath, wantPath, wantReply string
	}{
		{name: "canonical retrieve", provider: "openai", method: http.MethodGet, idPath: "file-1", wantPath: "/v1/files/file-1", wantReply: filesRetrieveReply},
		{name: "canonical content", provider: "openai", method: http.MethodGet, idPath: "file-1/content", wantPath: "/v1/files/file-1/content", wantReply: filesContentReply},
		{name: "canonical delete", provider: "openai", method: http.MethodDelete, idPath: "file-1", wantPath: "/v1/files/file-1", wantReply: filesDeleteReply},
		{name: "prefixed retrieve", prefix: "/azure-openai", provider: "azure-openai", method: http.MethodGet, idPath: "file-1", wantPath: "/v1/files/file-1", wantReply: filesRetrieveReply},
		{name: "prefixed id named content", prefix: "/azure-openai", provider: "azure-openai", method: http.MethodGet, idPath: "content", wantPath: "/v1/files/content", wantReply: filesRetrieveReply},
		{name: "prefixed content", prefix: "/azure-openai", provider: "azure-openai", method: http.MethodGet, idPath: "file-1/content", wantPath: "/v1/files/file-1/content", wantReply: filesContentReply},
		{name: "prefixed multi-segment content", prefix: "/azure-openai", provider: "azure-openai", method: http.MethodGet, idPath: "files/abc/content", wantPath: "/v1/files/files/abc/content", wantReply: filesContentReply},
		{name: "prefixed delete", prefix: "/azure-openai", provider: "azure-openai", method: http.MethodDelete, idPath: "file-1", wantPath: "/v1/files/file-1", wantReply: filesDeleteReply},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, token := newFilesEnv(t, tc.provider, respondConstantJSON(http.StatusOK, tc.wantReply))
			resp := doFiles(t, e, tc.method, tc.prefix+"/v1/files/"+tc.idPath, token, "", "")
			assertStatus(t, resp, http.StatusOK)
			if out := readBody(t, resp); out != tc.wantReply {
				t.Fatalf("response body = %q, want %q", out, tc.wantReply)
			}
			if got := e.rec.Method(); got != tc.method {
				t.Fatalf("upstream method = %q, want %q", got, tc.method)
			}
			if got := e.rec.Path(); got != tc.wantPath {
				t.Fatalf("upstream path = %q, want %q", got, tc.wantPath)
			}
			if got := e.rec.Header("Authorization"); got != "Bearer "+testUpstreamSecret {
				t.Fatalf("upstream Authorization = %q, want Bearer %s", got, testUpstreamSecret)
			}
			if got := e.rec.RawBody(); len(got) != 0 {
				t.Fatalf("upstream body = %q, want empty", got)
			}
			if got := e.rec.Calls(); got != 1 {
				t.Fatalf("upstream calls = %d, want 1", got)
			}
		})
	}
}

// TestFilesIngress_MultiSegmentContent 钉住多段 ID 的内容下载：原始字节与白名单头原样透传。
func TestFilesIngress_MultiSegmentContent(t *testing.T) {
	respond := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", filesDisposition)
		w.Header().Set("Set-Cookie", "session=secret")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, filesContentReply)
	}
	e, token := newFilesEnv(t, "openai", respond)

	resp := doFiles(t, e, http.MethodGet, "/v1/files/files/abc/content", token, "", "")
	assertStatus(t, resp, http.StatusOK)
	if got := resp.Header.Get("Content-Disposition"); got != filesDisposition {
		t.Fatalf("Content-Disposition = %q, want %q", got, filesDisposition)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q, want application/octet-stream", got)
	}
	if got := resp.Header.Get("Set-Cookie"); got != "" {
		t.Fatalf("Set-Cookie = %q, want empty", got)
	}
	if out := readBody(t, resp); out != filesContentReply {
		t.Fatalf("content body = %q, want %q", out, filesContentReply)
	}
	if got := e.rec.Method(); got != http.MethodGet {
		t.Fatalf("upstream method = %q, want GET", got)
	}
	if got := e.rec.Path(); got != "/v1/files/files/abc/content" {
		t.Fatalf("upstream path = %q, want /v1/files/files/abc/content", got)
	}
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

// TestFilesIngress_ContentRoutePriority 钉住单段 /content 命中更具体的 {id}/content 模式，且常规 ID 仍走 {id...}。
func TestFilesIngress_ContentRoutePriority(t *testing.T) {
	e, token := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesRetrieveReply))

	mux := http.NewServeMux()
	e.handler.Register(mux)
	req, err := http.NewRequest(http.MethodGet, "http://example.test/v1/files/file-1/content", nil)
	if err != nil {
		t.Fatalf("build route probe request: %v", err)
	}
	_, pattern := mux.Handler(req)
	if pattern != "GET /v1/files/{id}/content" {
		t.Fatalf("content route pattern = %q, want GET /v1/files/{id}/content", pattern)
	}

	resp := doFiles(t, e, http.MethodGet, "/v1/files/file-1/content", token, "", "")
	assertStatus(t, resp, http.StatusOK)
	if out := readBody(t, resp); out != filesRetrieveReply {
		t.Fatalf("content response body = %q, want %q", out, filesRetrieveReply)
	}
	if got := e.rec.Path(); got != "/v1/files/file-1/content" {
		t.Fatalf("upstream path = %q, want /v1/files/file-1/content", got)
	}
	resp = doFiles(t, e, http.MethodGet, "/v1/files/file-1", token, "", "")
	assertStatus(t, resp, http.StatusOK)
	if out := readBody(t, resp); out != filesRetrieveReply {
		t.Fatalf("retrieve response body = %q, want %q", out, filesRetrieveReply)
	}
	if got := e.rec.Path(); got != "/v1/files/file-1" {
		t.Fatalf("upstream path = %q, want /v1/files/file-1", got)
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

// ---------------------------------------------------------------------------
// 安全与错误边界回归
// ---------------------------------------------------------------------------

// TestFilesIngress_RequiresAPIKey 钉住五个端点在缺密钥 / 无效密钥下均为 401，且不发出上游请求。
func TestFilesIngress_RequiresAPIKey(t *testing.T) {
	e, _ := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
	for _, tc := range []struct{ name, token, wantMessage string }{
		{name: "missing", token: "", wantMessage: "missing API key"},
		{name: "invalid", token: "sk-ag-invalid", wantMessage: "invalid API key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, op := range []struct{ method, path, contentType, body string }{
				{method: http.MethodPost, path: "/v1/files", contentType: "multipart/form-data; boundary=" + filesBoundary, body: filesUploadBody},
				{method: http.MethodGet, path: "/v1/files"},
				{method: http.MethodGet, path: "/v1/files/file-1"},
				{method: http.MethodGet, path: "/v1/files/file-1/content"},
				{method: http.MethodDelete, path: "/v1/files/file-1"},
			} {
				resp := doFiles(t, e, op.method, op.path, tc.token, op.contentType, op.body)
				assertFilesErrorEnvelope(t, resp, http.StatusUnauthorized, tc.wantMessage)
			}
			if got := e.rec.Calls(); got != 0 {
				t.Fatalf("upstream calls = %d, want 0", got)
			}
		})
	}
}

// TestFilesIngress_UploadValidation 钉住非 multipart 与超限上传体的 400 / 413 分支。
func TestFilesIngress_UploadValidation(t *testing.T) {
	t.Run("non multipart", func(t *testing.T) {
		e, token := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
		for _, contentType := range []string{"application/json", "multipart/form-data"} {
			resp := doFiles(t, e, http.MethodPost, "/v1/files", token, contentType, filesUploadBody)
			assertFilesErrorEnvelope(t, resp, http.StatusBadRequest, "invalid multipart request")
		}
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})
	t.Run("body too large", func(t *testing.T) {
		e, token := newFilesEnvWithOptions(t, "openai",
			respondConstantJSON(http.StatusOK, filesUpstreamReply),
			func(h *proxy.Handler) { h.SetMaxRequestBodyBytes(8) })
		resp := doFiles(t, e, http.MethodPost, "/v1/files", token,
			"multipart/form-data; boundary="+filesBoundary, filesUploadBody)
		assertFilesErrorEnvelope(t, resp, http.StatusRequestEntityTooLarge, "request body too large")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})
}

// TestFilesIngress_ProviderSelectionEdgeCases 钉住供应商代表行的选择边界与凭据不可用分支。
func TestFilesIngress_ProviderSelectionEdgeCases(t *testing.T) {
	t.Run("unknown provider", func(t *testing.T) {
		e, token := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
		resp := doFiles(t, e, http.MethodGet, "/not-configured/v1/files", token, "", "")
		assertFilesErrorEnvelope(t, resp, http.StatusBadRequest, "provider not configured or does not support files")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})
	t.Run("anthropic only protocol", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, filesUpstreamReply))
		m := newProviderModel("files-anthropic", e.upstream.URL+"/v1")
		m.Provider = "anthropic-only"
		m.Protocols = []string{model.ModelTypeAnthropic}
		mustCreateProviderModel(t, e.store, m)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)

		resp := doFiles(t, e, http.MethodGet, "/anthropic-only/v1/files", token, "", "")
		assertFilesErrorEnvelope(t, resp, http.StatusBadRequest, "provider not configured or does not support files")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})
	t.Run("min id variant", func(t *testing.T) {
		e, token := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
		cred := &model.Credential{Name: "cred-files-second-variant", Enabled: true}
		if err := cred.SetSecrets([]model.SecretItem{
			{Key: "Authorization", Value: "variant-second-secret", Location: model.SecretLocationHeader},
		}); err != nil {
			t.Fatalf("set variant credential secrets: %v", err)
		}
		if err := e.store.CreateCredential(ctx(), cred); err != nil {
			t.Fatalf("create variant credential: %v", err)
		}
		second := newProviderModel("files-model-variant", e.upstream.URL+"/v2")
		second.Provider = "openai"
		second.CredentialID = cred.ID
		mustCreateProviderModel(t, e.store, second)

		resp := doFiles(t, e, http.MethodGet, "/v1/files", token, "", "")
		assertStatus(t, resp, http.StatusOK)
		if got := readBody(t, resp); got != filesUpstreamReply {
			t.Fatalf("response body = %q, want %q", got, filesUpstreamReply)
		}
		if got := e.rec.Path(); got != "/v1/files" {
			t.Fatalf("upstream path = %q, want /v1/files (min id variant)", got)
		}
		if got := e.rec.Header("Authorization"); got != "Bearer "+testUpstreamSecret {
			t.Fatalf("upstream Authorization = %q, want Bearer %s (min id variant)", got, testUpstreamSecret)
		}
		if got := e.rec.Calls(); got != 1 {
			t.Fatalf("upstream calls = %d, want 1", got)
		}
	})
	t.Run("disabled credential", func(t *testing.T) {
		e, token := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
		rows, err := e.store.ListProviderModels(ctx())
		if err != nil || len(rows) != 1 {
			t.Fatalf("list provider models = (%d rows, %v), want 1 row", len(rows), err)
		}
		if _, err := e.store.UpdateCredential(ctx(), rows[0].CredentialID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable credential: %v", err)
		}

		resp := doFiles(t, e, http.MethodGet, "/v1/files", token, "", "")
		assertFilesErrorEnvelope(t, resp, http.StatusBadGateway, "upstream credential unavailable")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})
}

// TestFilesIngress_RejectsUnsafeFileID 钉住空段 / . / .. 的 400，
// 以及 %2f 注入下分段转义生效、上游主机与 /files 前缀不变。
func TestFilesIngress_RejectsUnsafeFileID(t *testing.T) {
	type filesProbe struct{ host, escapedPath string }
	cases := []struct{ name, method, path string }{
		{name: "empty segment", method: http.MethodGet, path: "/v1/files/%2fetc"},
		{name: "dot", method: http.MethodGet, path: "/v1/files/%2e"},
		{name: "dotdot", method: http.MethodGet, path: "/v1/files/%2e%2e"},
		{name: "dotdot inside id", method: http.MethodGet, path: "/v1/files/a/%2e%2e/b"},
		{name: "empty segment delete", method: http.MethodDelete, path: "/v1/files/%2fetc"},
	}
	// 容量覆盖全部被拒用例 + 一次合法转义 ID：回归让被拒 ID 打到上游时 mock 发送不阻塞，
	// 断言可快速失败，而不是把请求挂死到 go test 超时。
	probeCh := make(chan filesProbe, len(cases)+1)
	respond := func(w http.ResponseWriter, r *http.Request) {
		probeCh <- filesProbe{host: r.Host, escapedPath: r.URL.EscapedPath()}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, filesUpstreamReply)
	}
	e, token := newFilesEnv(t, "openai", respond)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := doFiles(t, e, tc.method, tc.path, token, "", "")
			assertFilesErrorEnvelope(t, resp, http.StatusBadRequest, "invalid file id")
		})
	}
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls after rejected ids = %d, want 0", got)
	}

	resp := doFiles(t, e, http.MethodGet, "/v1/files/%252f..%252fadmin", token, "", "")
	assertStatus(t, resp, http.StatusOK)
	if got := readBody(t, resp); got != filesUpstreamReply {
		t.Fatalf("escaped id response body = %q, want %q", got, filesUpstreamReply)
	}
	var probe filesProbe
	select {
	case probe = <-probeCh:
	case <-time.After(5 * time.Second):
		t.Fatal("escaped id did not reach the upstream")
	}
	if want := strings.TrimPrefix(e.upstream.URL, "http://"); probe.host != want {
		t.Fatalf("upstream host = %q, want %q", probe.host, want)
	}
	if !strings.HasPrefix(probe.escapedPath, "/v1/files/") {
		t.Fatalf("upstream escaped path = %q, want /v1/files/ prefix", probe.escapedPath)
	}
	if got := probe.escapedPath; got != "/v1/files/%252f..%252fadmin" {
		t.Fatalf("upstream escaped path = %q, want /v1/files/%%252f..%%252fadmin", got)
	}
	if got := e.rec.Path(); got != "/v1/files/%2f..%2fadmin" {
		t.Fatalf("upstream path = %q, want /v1/files/%%2f..%%2fadmin", got)
	}
	if got := e.rec.Header("Authorization"); got != "Bearer "+testUpstreamSecret {
		t.Fatalf("upstream Authorization = %q, want Bearer %s", got, testUpstreamSecret)
	}
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

// TestFilesIngress_DoesNotLeakClientHeaders 钉住客户端 Authorization / Cookie / 自定义头不会带到上游。
func TestFilesIngress_DoesNotLeakClientHeaders(t *testing.T) {
	e, token := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
	resp := doFilesWithHeaders(t, e, http.MethodGet, "/v1/files", token, "", "", map[string]string{
		"Cookie": "session=client-secret", "X-Evil": "evil-value", "X-Upstream-Host": "attacker.example",
	})
	assertStatus(t, resp, http.StatusOK)
	if got := readBody(t, resp); got != filesUpstreamReply {
		t.Fatalf("response body = %q, want %q", got, filesUpstreamReply)
	}
	if got := e.rec.Header("Authorization"); got != "Bearer "+testUpstreamSecret {
		t.Fatalf("upstream Authorization = %q, want Bearer %s", got, testUpstreamSecret)
	}
	for _, name := range []string{"Cookie", "X-Evil", "X-Upstream-Host"} {
		if got := e.rec.Header(name); got != "" {
			t.Fatalf("upstream %s = %q, want empty", name, got)
		}
	}
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

// TestFilesIngress_PassesThroughUpstreamError 钉住上游 429 的状态码、白名单头与错误体逐字透传。
func TestFilesIngress_PassesThroughUpstreamError(t *testing.T) {
	const wantBody = `{"error":{"message":"rate limited","type":"rate_limit_error","code":"files_quota"}}`
	respond := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.Header().Set("Content-Disposition", `inline; filename="error.json"`)
		w.Header().Set("X-Upstream-Trace", "trace-1")
		w.Header().Set("Set-Cookie", "session=upstream")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, wantBody)
	}
	e, token := newFilesEnv(t, "openai", respond)

	resp := doFiles(t, e, http.MethodGet, "/v1/files", token, "", "")
	assertStatus(t, resp, http.StatusTooManyRequests)
	if got := resp.Header.Get("Content-Type"); got != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json", got)
	}
	if got := resp.Header.Get("Content-Disposition"); got != `inline; filename="error.json"` {
		t.Fatalf("Content-Disposition = %q, want inline; filename=\"error.json\"", got)
	}
	for _, name := range []string{"X-Upstream-Trace", "Set-Cookie"} {
		if got := resp.Header.Get(name); got != "" {
			t.Fatalf("%s = %q, want empty", name, got)
		}
	}
	if got := readBody(t, resp); got != wantBody {
		t.Fatalf("upstream error body = %q, want %q", got, wantBody)
	}
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

// TestFilesIngress_ContentStreamsWithoutClientTimeout 钉住分块即时到达：上游写出前两块后
// 等待客户端读到首字节才写末块。若网关把响应整体缓冲（等价于换成非流式 client），首字节
// 无法在末块前到达，用例即失败；有界等待保证失败快速而非整包超时。
func TestFilesIngress_ContentStreamsWithoutClientTimeout(t *testing.T) {
	payload := bytes.Repeat([]byte{0x5a}, 1<<20)
	const disposition = `attachment; filename="big.bin"`
	const firstByteWait = 3 * time.Second
	const upstreamWait = 6 * time.Second
	allowLastChunk := make(chan struct{})
	lastChunkWritten := make(chan struct{})
	respond := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", disposition)
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		step := len(payload) / 3
		writeChunk := func(i int) {
			end := (i + 1) * step
			if i == 2 {
				end = len(payload)
			}
			_, _ = w.Write(payload[i*step : end])
			if flusher != nil {
				flusher.Flush()
			}
		}
		writeChunk(0)
		writeChunk(1)
		select {
		case <-allowLastChunk:
		case <-time.After(upstreamWait):
			return // 首字节未即时到达：提前结束上游，客户端断言随即失败
		}
		writeChunk(2)
		close(lastChunkWritten)
	}
	e, token := newFilesEnv(t, "openai", respond)

	resp := doFiles(t, e, http.MethodGet, "/v1/files/file-1/content", token, "", "")
	assertStatus(t, resp, http.StatusOK)
	if got := resp.Header.Get("Content-Disposition"); got != disposition {
		t.Fatalf("Content-Disposition = %q, want %q", got, disposition)
	}
	// 首字节必须在末块之前到达，才能区分流式透传与整体缓冲。
	first := make([]byte, 1)
	firstRead := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(resp.Body, first)
		firstRead <- err
	}()
	select {
	case err := <-firstRead:
		if err != nil {
			t.Fatalf("read first content byte: %v", err)
		}
	case <-time.After(firstByteWait):
		t.Fatal("first content byte did not stream before the final chunk")
	}
	close(allowLastChunk)
	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read remaining content: %v", err)
	}
	select {
	case <-lastChunkWritten:
	case <-time.After(upstreamWait):
		t.Fatal("final chunk was not written after the first byte arrived")
	}
	if got := string(first) + string(rest); got != string(payload) {
		t.Fatalf("content length = %d bytes, want %d identical bytes", len(got), len(payload))
	}
	if got := e.rec.Path(); got != "/v1/files/file-1/content" {
		t.Fatalf("upstream path = %q, want /v1/files/file-1/content", got)
	}
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

// TestFilesIngress_SharedNamespace 钉住两个不同有效密钥访问同一 file_id 均放行（无归属校验）。
func TestFilesIngress_SharedNamespace(t *testing.T) {
	e, token1 := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
	_, token2 := mustCreateKey(t, e.store, e.user.ID, 0)
	if token1 == token2 {
		t.Fatal("two keys must be distinct")
	}
	for _, token := range []string{token1, token2} {
		for _, op := range []struct{ method, path, wantPath string }{
			{method: http.MethodGet, path: "/v1/files/file-1", wantPath: "/v1/files/file-1"},
			{method: http.MethodGet, path: "/v1/files/file-1/content", wantPath: "/v1/files/file-1/content"},
			{method: http.MethodDelete, path: "/v1/files/file-1", wantPath: "/v1/files/file-1"},
		} {
			resp := doFiles(t, e, op.method, op.path, token, "", "")
			assertStatus(t, resp, http.StatusOK)
			if got := readBody(t, resp); got != filesUpstreamReply {
				t.Fatalf("%s %s body = %q, want %q", op.method, op.path, got, filesUpstreamReply)
			}
			if got := e.rec.Path(); got != op.wantPath {
				t.Fatalf("upstream path = %q, want %q", got, op.wantPath)
			}
			if got := e.rec.Header("Authorization"); got != "Bearer "+testUpstreamSecret {
				t.Fatalf("upstream Authorization = %q, want Bearer %s", got, testUpstreamSecret)
			}
		}
	}
	if got := e.rec.Calls(); got != 6 {
		t.Fatalf("upstream calls = %d, want 6", got)
	}
}

// TestFilesIngress_RegisterNoConflict 钉住 5 条规范 Files 模式可在完整部署 mux 上与管理面、
// WebUI、用户面子树模式共存，既有 Responses 路由不受影响，前缀形式不再注册为 mux 模式。
func TestFilesIngress_RegisterNoConflict(t *testing.T) {
	e, _ := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
	mux := http.NewServeMux()
	proxy.NewHandler(e.store, e.usage, http.StatusTooManyRequests).Register(mux)
	// 完整部署 mux 的子树模式：若与 Files 模式冲突，注册会直接 panic。
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("registering deployment subtree patterns panicked: %v", p)
			}
		}()
		for _, pattern := range []string{"/admin/", "/ui/", "/api/user/"} {
			mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusTeapot)
			})
		}
	}()
	for _, tc := range []struct{ method, path, want string }{
		{method: http.MethodPost, path: "/v1/files", want: "POST /v1/files"},
		{method: http.MethodGet, path: "/v1/files", want: "GET /v1/files"},
		{method: http.MethodGet, path: "/v1/files/file-1/content", want: "GET /v1/files/{id}/content"},
		{method: http.MethodGet, path: "/v1/files/files/abc", want: "GET /v1/files/{id...}"},
		{method: http.MethodDelete, path: "/v1/files/file-1", want: "DELETE /v1/files/{id...}"},
		{method: http.MethodGet, path: "/v1/responses/resp-1", want: "GET /v1/responses/{id}"},
	} {
		req := httptest.NewRequest(tc.method, "http://example.test"+tc.path, nil)
		_, pattern := mux.Handler(req)
		if pattern != tc.want {
			t.Fatalf("%s %s pattern = %q, want %q", tc.method, tc.path, pattern, tc.want)
		}
	}
	// 前缀形式由根兜底 HandleFilesPrefixed 分派，不应再命中任何 mux 模式。
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/azure-openai/v1/files"},
		{http.MethodGet, "/azure-openai/v1/files/file-1/content"},
		{http.MethodDelete, "/azure-openai/v1/files/file-1"},
	} {
		req := httptest.NewRequest(tc.method, "http://example.test"+tc.path, nil)
		if _, pattern := mux.Handler(req); pattern != "" {
			t.Fatalf("%s %s unexpectedly matched mux pattern %q", tc.method, tc.path, pattern)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://example.test/v1/responses/resp-1", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/v1/responses/{id} status = %d, want 401", rec.Code)
	}
	if got := rec.Body.String(); !strings.Contains(got, "missing API key") {
		t.Fatalf("/v1/responses/{id} body = %q, want missing API key", got)
	}
}

// TestFilesIngress_PrefixedDispatcherBoundaries 钉住根兜底分派器只接前缀形式：
// 规范路径、其它版本路径、非法供应商与不支持的方法均返回 false 且不写响应。
func TestFilesIngress_PrefixedDispatcherBoundaries(t *testing.T) {
	e, _ := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
	for _, tc := range []struct{ name, method, path string }{
		{name: "root", method: http.MethodGet, path: "/"},
		{name: "canonical list", method: http.MethodGet, path: "/v1/files"},
		{name: "canonical id", method: http.MethodGet, path: "/v1/files/file-1"},
		{name: "wrong version", method: http.MethodGet, path: "/openai/v2/files"},
		{name: "unsupported method", method: http.MethodPut, path: "/openai/v1/files"},
		{name: "invalid provider", method: http.MethodGet, path: "/OpenAI!/v1/files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, "http://example.test"+tc.path, nil)
			if e.handler.HandleFilesPrefixed(rec, req) {
				t.Fatal("dispatcher handled a non-prefixed path")
			}
			if got := rec.Body.String(); got != "" {
				t.Fatalf("dispatcher wrote %q for a non-prefixed path", got)
			}
		})
	}
}

// TestFilesIngress_SubtreePatternsWinOverDispatcher 钉住部署 mux 上 /admin/ 等子树模式
// 比根兜底更具体，前缀形式不会截获管理面路径。
func TestFilesIngress_SubtreePatternsWinOverDispatcher(t *testing.T) {
	e, _ := newFilesEnv(t, "openai", respondConstantJSON(http.StatusOK, filesUpstreamReply))
	mux := http.NewServeMux()
	e.handler.Register(mux)
	mux.HandleFunc("/admin/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !e.handler.HandleFilesPrefixed(w, r) {
			http.NotFound(w, r)
		}
	})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://example.test/admin/v1/files", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("/admin/v1/files status = %d, want 418 from /admin/ subtree", rec.Code)
	}
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}
