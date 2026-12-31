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

// 本文件钉住 Tools API 入口（/v1/tools/search 与 /v1/tools/fetch）的路由分派、代表行与
// 按次价目预检、凭据注入、流式透传骨架、按次计费记账以及配额与密钥限流准入。

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/ratelimit"
)

const (
	toolsSearchReply = `{"type":"text","results":[{"title":"x"}]}`
	toolsFetchReply  = `{"title":"t","content":"# hi"}`
)

// mustCreateToolsUpstream 入库一条 custom-passthrough 协议的供应商代表行。
func mustCreateToolsUpstream(t *testing.T, store *model.Store, provider, upstreamURL string) *model.AIModel {
	t.Helper()
	m := customPassthroughModel("tools-"+provider, upstreamURL)
	m.Provider = provider
	m.Currency = "CNY"
	return mustCreateProviderModel(t, store, m)
}

// newToolsEnv 装配一条带按次价目的工具上游与一个未绑定任何模型的数据面密钥。
func newToolsEnv(t *testing.T, provider string, respond func(http.ResponseWriter, *http.Request)) (*env, *model.AIModel, *model.APIKey, string) {
	t.Helper()
	e := newEnv(t, respond)
	up := mustCreateToolsUpstream(t, e.store, provider, e.upstream.URL)
	mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, 5_000_000)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	return e, up, key, token
}

// doToolsRequest 向被测网关发出一次 Tools 请求。
func doToolsRequest(t *testing.T, e *env, path, token, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build tools request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if _, ok := headers["Content-Type"]; !ok {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do tools request: %v", err)
	}
	return resp
}

// TestToolsIngress_RoutingAndPassthrough 覆盖规范路由的查询串、请求体与响应头逐字透传，
// 以及鉴权头 / Cookie 剥离与凭据头字面量注入。
func TestToolsIngress_RoutingAndPassthrough(t *testing.T) {
	t.Parallel()

	e, _, _, token := newToolsEnv(t, "deepseek", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream", "yes")
		body := toolsSearchReply
		if strings.HasSuffix(r.URL.Path, "/fetch") {
			body = toolsFetchReply
		}
		_, _ = io.WriteString(w, body)
	})
	cases := []struct {
		path, wantPath, wantQuery, body, wantBody string
	}{
		{"/v1/tools/search?trace=1", "/v1/tools/search", "trace=1", `{"query":"a","count":1}`, toolsSearchReply},
		{"/v1/tools/fetch", "/v1/tools/fetch", "", `{"url":"https://example.com/"}`, toolsFetchReply},
	}
	for _, tc := range cases {
		t.Run(tc.wantPath, func(t *testing.T) {
			resp := doToolsRequest(t, e, tc.path, token, tc.body, map[string]string{
				"X-Client": "keep", "Cookie": "session=secret",
			})
			assertStatus(t, resp, http.StatusOK)
			if got := resp.Header.Get("X-Upstream"); got != "yes" {
				t.Fatalf("X-Upstream = %q, want yes", got)
			}
			if got := readBody(t, resp); got != tc.wantBody {
				t.Fatalf("response body = %q, want %q", got, tc.wantBody)
			}
			if got := e.rec.Method(); got != http.MethodPost {
				t.Fatalf("upstream method = %q, want POST", got)
			}
			if got := e.rec.Path(); got != tc.wantPath {
				t.Fatalf("upstream path = %q, want %q", got, tc.wantPath)
			}
			if got := e.rec.Query(); got != tc.wantQuery {
				t.Fatalf("upstream query = %q, want %q", got, tc.wantQuery)
			}
			if got := string(e.rec.RawBody()); got != tc.body {
				t.Fatalf("upstream raw body = %q, want %q", got, tc.body)
			}
			if got := e.rec.Header("Authorization"); got != testUpstreamSecret {
				t.Fatalf("upstream Authorization = %q, want literal credential %q", got, testUpstreamSecret)
			}
			if got := e.rec.Header("Cookie"); got != "" {
				t.Fatalf("Cookie leaked to upstream: %q", got)
			}
			if got := e.rec.Header("X-Client"); got != "keep" {
				t.Fatalf("upstream X-Client = %q, want keep", got)
			}
		})
	}
}

// TestToolsIngress_ProviderSelection 覆盖前缀镜像按前缀选供应商、规范路径默认 deepseek
// 且按 id 升序取首个启用代表行。
func TestToolsIngress_ProviderSelection(t *testing.T) {
	t.Parallel()

	t.Run("prefix mirror selects requested provider", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, toolsSearchReply))
		ds := mustCreateToolsUpstream(t, e.store, "deepseek", e.upstream.URL+"/deep/v1")
		mustCreateCustomPrice(t, e.store, ds.ID, model.PricingModePerCall, 5_000_000)
		acme := mustCreateToolsUpstream(t, e.store, "acme", e.upstream.URL+"/acme/v1")
		mustCreateCustomPrice(t, e.store, acme.ID, model.PricingModePerCall, 5_000_000)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0)

		resp := doToolsRequest(t, e, "/acme/v1/tools/search", token, `{"query":"a"}`, nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		if got := e.rec.Path(); got != "/acme/v1/tools/search" {
			t.Fatalf("upstream path = %q, want /acme/v1/tools/search", got)
		}

		resp = doToolsRequest(t, e, "/v1/tools/fetch", token, `{"url":"https://example.com/"}`, nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		if got := e.rec.Path(); got != "/deep/v1/tools/fetch" {
			t.Fatalf("canonical upstream path = %q, want /deep/v1/tools/fetch", got)
		}
	})

	t.Run("canonical path defaults to deepseek first row by id", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, toolsSearchReply))
		first := mustCreateToolsUpstream(t, e.store, "deepseek", e.upstream.URL+"/first/v1")
		mustCreateCustomPrice(t, e.store, first.ID, model.PricingModePerCall, 5_000_000)
		second := mustCreateToolsUpstream(t, e.store, "deepseek", e.upstream.URL+"/second/v1")
		mustCreateCustomPrice(t, e.store, second.ID, model.PricingModePerCall, 5_000_000)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0)

		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		if got := e.rec.Path(); got != "/first/v1/tools/search" {
			t.Fatalf("upstream path = %q, want first row /first/v1/tools/search", got)
		}

		if _, err := e.store.UpdateProviderModel(ctx(), first.ID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable first row: %v", err)
		}
		resp = doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		if got := e.rec.Path(); got != "/second/v1/tools/search" {
			t.Fatalf("upstream path = %q, want second row /second/v1/tools/search", got)
		}
	})
}

// TestToolsIngress_RouteErrors 覆盖无代表行 400、非法前缀段 404 与非 POST 方法 4xx。
func TestToolsIngress_RouteErrors(t *testing.T) {
	t.Parallel()

	t.Run("no upstream rows", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, toolsSearchReply))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0)
		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertFilesErrorEnvelope(t, resp, http.StatusBadRequest, "provider not configured or does not support tools")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("plain provider row without custom passthrough", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, toolsSearchReply))
		m := newProviderModel("plain-model", e.upstream.URL)
		m.Provider = "deepseek"
		up := mustCreateProviderModel(t, e.store, m)
		mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, 5_000_000)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0)
		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertFilesErrorEnvelope(t, resp, http.StatusBadRequest, "provider not configured or does not support tools")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("invalid provider prefix is not found", func(t *testing.T) {
		t.Parallel()
		e, _, _, token := newToolsEnv(t, "deepseek", respondConstantJSON(http.StatusOK, toolsSearchReply))
		resp := doToolsRequest(t, e, "/bad.provider/v1/tools/search", token, `{"query":"a"}`, nil)
		assertStatus(t, resp, http.StatusNotFound)
		_ = readBody(t, resp)
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("non-post method is rejected", func(t *testing.T) {
		t.Parallel()
		e, _, _, token := newToolsEnv(t, "deepseek", respondConstantJSON(http.StatusOK, toolsSearchReply))
		req, err := http.NewRequest(http.MethodGet, e.server.URL+"/v1/tools/search", nil)
		if err != nil {
			t.Fatalf("build get request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatalf("do get request: %v", err)
		}
		if resp.StatusCode < 400 || resp.StatusCode >= 500 {
			t.Fatalf("GET status = %d, want 4xx (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		_ = readBody(t, resp)
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})
}

// TestToolsIngress_PricingPreflight 覆盖价目缺失 / field 模式 503 且不转发，按次模式（含 0 价）放行。
func TestToolsIngress_PricingPreflight(t *testing.T) {
	t.Parallel()

	t.Run("missing price", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, toolsSearchReply))
		mustCreateToolsUpstream(t, e.store, "deepseek", e.upstream.URL)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0)
		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertFilesErrorEnvelope(t, resp, http.StatusServiceUnavailable, "tools pricing is not configured")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("field price rejected", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, toolsSearchReply))
		row := mustCreateToolsUpstream(t, e.store, "deepseek", e.upstream.URL)
		mustCreateCustomFieldPrice(t, e.store, row.ID, 5_000_000, "usage.total_tokens", "last")
		_, token := mustCreateKey(t, e.store, e.user.ID, 0)
		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertFilesErrorEnvelope(t, resp, http.StatusServiceUnavailable, "tools pricing is not configured")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("per call price accepted", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, toolsSearchReply))
		row := mustCreateToolsUpstream(t, e.store, "deepseek", e.upstream.URL)
		mustCreateCustomPrice(t, e.store, row.ID, model.PricingModePerCall, 0)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0)
		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		if got := e.rec.Calls(); got != 1 {
			t.Fatalf("upstream calls = %d, want 1", got)
		}
	})
}

// TestToolsIngress_Credential 覆盖禁用凭据 502 且不转发，以及无凭据模型行不带鉴权头。
func TestToolsIngress_Credential(t *testing.T) {
	t.Parallel()

	t.Run("disabled credential rejected", func(t *testing.T) {
		t.Parallel()
		e, up, _, token := newToolsEnv(t, "deepseek", respondConstantJSON(http.StatusOK, toolsSearchReply))
		cred, err := e.store.GetCredentialByID(ctx(), up.CredentialID)
		if err != nil {
			t.Fatalf("get credential: %v", err)
		}
		if _, err := e.store.UpdateCredential(ctx(), cred.ID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable credential: %v", err)
		}
		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertFilesErrorEnvelope(t, resp, http.StatusBadGateway, "upstream credential unavailable")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("model without credential forwards no authorization", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, toolsSearchReply))
		m := customPassthroughModel("tools-nocred", e.upstream.URL)
		m.Provider = "deepseek"
		m.Currency = "CNY"
		row := mustCreateProviderModelNoCredential(t, e.store, m)
		mustCreateCustomPrice(t, e.store, row.ID, model.PricingModePerCall, 5_000_000)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0)
		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		if got := e.rec.Header("Authorization"); got != "" {
			t.Fatalf("upstream Authorization = %q, want empty", got)
		}
		if got := e.rec.Calls(); got != 1 {
			t.Fatalf("upstream calls = %d, want 1", got)
		}
	})
}

// TestToolsIngress_AuthAndUpstreamErrors 覆盖缺失 / 无效密钥 401、上游不可达 502 与上游错误响应逐字透传。
func TestToolsIngress_AuthAndUpstreamErrors(t *testing.T) {
	t.Parallel()

	t.Run("missing api key", func(t *testing.T) {
		t.Parallel()
		e, _, _, _ := newToolsEnv(t, "deepseek", respondConstantJSON(http.StatusOK, toolsSearchReply))
		resp := doToolsRequest(t, e, "/v1/tools/search", "", `{"query":"a"}`, nil)
		assertFilesErrorEnvelope(t, resp, http.StatusUnauthorized, "missing API key")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("invalid api key", func(t *testing.T) {
		t.Parallel()
		e, _, _, _ := newToolsEnv(t, "deepseek", respondConstantJSON(http.StatusOK, toolsSearchReply))
		resp := doToolsRequest(t, e, "/v1/tools/fetch", "not-a-real-key", `{"url":"https://example.com/"}`, nil)
		assertFilesErrorEnvelope(t, resp, http.StatusUnauthorized, "invalid API key")
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("upstream unreachable", func(t *testing.T) {
		t.Parallel()
		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := dead.URL
		dead.Close()
		e := newEnv(t, respondConstantJSON(http.StatusOK, toolsSearchReply))
		row := mustCreateToolsUpstream(t, e.store, "deepseek", deadURL)
		mustCreateCustomPrice(t, e.store, row.ID, model.PricingModePerCall, 5_000_000)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0)
		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertFilesErrorEnvelope(t, resp, http.StatusBadGateway, "upstream request failed")
	})

	t.Run("upstream error status headers and body passed through", func(t *testing.T) {
		t.Parallel()
		const deniedBody = `{"error":{"message":"rate limited"}}`
		e, _, _, token := newToolsEnv(t, "deepseek", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Upstream", "yes")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, deniedBody)
		})
		resp := doToolsRequest(t, e, "/v1/tools/fetch", token, `{"url":"https://example.com/"}`, nil)
		assertStatus(t, resp, http.StatusTooManyRequests)
		if got := resp.Header.Get("X-Upstream"); got != "yes" {
			t.Fatalf("X-Upstream = %q, want yes", got)
		}
		if got := resp.Header.Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json", got)
		}
		if got := readBody(t, resp); got != deniedBody {
			t.Fatalf("response body = %q, want %q", got, deniedBody)
		}
	})
}

// TestToolsIngress_RedirectNotFollowed 覆盖上游 3xx 原样透传、不跟随 Location。
func TestToolsIngress_RedirectNotFollowed(t *testing.T) {
	t.Parallel()

	const redirectBody = `{"redirect":true}`
	e, _, _, token := newToolsEnv(t, "deepseek", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "https://redirect.example/")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, redirectBody)
	})
	req, err := http.NewRequest(http.MethodPost, e.server.URL+"/v1/tools/fetch", strings.NewReader(`{"url":"https://example.com/"}`))
	if err != nil {
		t.Fatalf("build redirect request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := newCustomNoRedirectClient().Do(req)
	if err != nil {
		t.Fatalf("do redirect request: %v", err)
	}
	assertStatus(t, resp, http.StatusFound)
	if got := resp.Header.Get("Location"); got != "https://redirect.example/" {
		t.Fatalf("Location = %q, want https://redirect.example/", got)
	}
	if got := readBody(t, resp); got != redirectBody {
		t.Fatalf("response body = %q, want %q", got, redirectBody)
	}
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1 (redirect must not be followed)", got)
	}
}

// newToolsBillingEnv 装配真实计价引擎（价源为 store）的 Tools 记账夹具。
func newToolsBillingEnv(t *testing.T, respond func(http.ResponseWriter, *http.Request), middleware ...func(http.Handler) http.Handler) *env {
	t.Helper()
	return newCustomBillingEnv(t, respond, middleware...)
}

// TestToolsIngress_PerCallBilling 表驱动钉住按次计费口径：仅 200 + JSON 且判定为有结果时
// 记 UsageQuantity=1 并按 per_call 单价计费；其余响应仍落一行但数量与费用为 0。
func TestToolsIngress_PerCallBilling(t *testing.T) {
	t.Parallel()

	const unitPrice = int64(5_000_000)
	const (
		searchMiss = `{"type":"text","results":[]}`
		fetchMiss  = `{"title":"t","content":""}`
		deniedBody = `{"error":{"message":"rate limited"}}`
		plainBody  = `{"results":[1]}`
	)
	jsonReply := func(status int, body string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	plainReply := func(body string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, body)
		}
	}

	cases := []struct {
		name         string
		provider     string
		path         string
		body         string
		respond      func(http.ResponseWriter, *http.Request)
		wantStatus   int
		wantBody     string
		wantEndpoint string
		wantQuantity int64
		wantCost     int64
	}{
		{
			name: "search hit", provider: "deepseek", path: "/v1/tools/search",
			body: `{"query":"a"}`, respond: jsonReply(http.StatusOK, toolsSearchReply),
			wantStatus: http.StatusOK, wantBody: toolsSearchReply,
			wantEndpoint: "/v1/tools/search", wantQuantity: 1, wantCost: unitPrice,
		},
		{
			name: "search empty results", provider: "deepseek", path: "/v1/tools/search",
			body: `{"query":"a"}`, respond: jsonReply(http.StatusOK, searchMiss),
			wantStatus: http.StatusOK, wantBody: searchMiss,
			wantEndpoint: "/v1/tools/search", wantQuantity: 0, wantCost: 0,
		},
		{
			name: "fetch content hit", provider: "deepseek", path: "/v1/tools/fetch",
			body: `{"url":"https://example.com/"}`, respond: jsonReply(http.StatusOK, toolsFetchReply),
			wantStatus: http.StatusOK, wantBody: toolsFetchReply,
			wantEndpoint: "/v1/tools/fetch", wantQuantity: 1, wantCost: unitPrice,
		},
		{
			name: "fetch empty content", provider: "deepseek", path: "/v1/tools/fetch",
			body: `{"url":"https://example.com/"}`, respond: jsonReply(http.StatusOK, fetchMiss),
			wantStatus: http.StatusOK, wantBody: fetchMiss,
			wantEndpoint: "/v1/tools/fetch", wantQuantity: 0, wantCost: 0,
		},
		{
			name: "upstream 400 body passthrough", provider: "deepseek", path: "/v1/tools/fetch",
			body: `{"url":"https://example.com/"}`, respond: jsonReply(http.StatusBadRequest, deniedBody),
			wantStatus: http.StatusBadRequest, wantBody: deniedBody,
			wantEndpoint: "/v1/tools/fetch", wantQuantity: 0, wantCost: 0,
		},
		{
			name: "non-json content type not billable", provider: "deepseek", path: "/v1/tools/search",
			body: `{"query":"a"}`, respond: plainReply(plainBody),
			wantStatus: http.StatusOK, wantBody: plainBody,
			wantEndpoint: "/v1/tools/search", wantQuantity: 0, wantCost: 0,
		},
		{
			name: "prefix mirror records canonical endpoint", provider: "acme", path: "/acme/v1/tools/fetch",
			body: `{"url":"https://example.com/"}`, respond: jsonReply(http.StatusOK, toolsFetchReply),
			wantStatus: http.StatusOK, wantBody: toolsFetchReply,
			wantEndpoint: "/v1/tools/fetch", wantQuantity: 1, wantCost: unitPrice,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newToolsBillingEnv(t, tc.respond)
			up := mustCreateToolsUpstream(t, e.store, tc.provider, e.upstream.URL)
			price := mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, unitPrice)
			key, token := mustCreateKey(t, e.store, e.user.ID, 0)
			e.client.Timeout = 5 * time.Second

			resp := doToolsRequest(t, e, tc.path, token, tc.body, nil)
			assertStatus(t, resp, tc.wantStatus)
			if got := readBody(t, resp); got != tc.wantBody {
				t.Fatalf("response body = %q, want %q", got, tc.wantBody)
			}
			waitUsageLogRows(t, e.dsn, 1)
			read := openReadDB(t, e.dsn)
			if n := countRows(t, read, &model.LLMUsageLog{}); n != 1 {
				t.Fatalf("llm_usage_logs rows = %d, want 1", n)
			}
			row := latestUsageLog(t, read)
			if row.UsageQuantity != tc.wantQuantity {
				t.Fatalf("usage quantity = %d, want %d", row.UsageQuantity, tc.wantQuantity)
			}
			if row.CostVendorNanos != tc.wantCost || row.CostPlatformNanos != tc.wantCost {
				t.Fatalf("costs = %d/%d, want %d/%d", row.CostVendorNanos, row.CostPlatformNanos, tc.wantCost, tc.wantCost)
			}
			if row.PriceID != price.ID {
				t.Fatalf("price id = %d, want %d", row.PriceID, price.ID)
			}
			if row.Endpoint != tc.wantEndpoint {
				t.Fatalf("endpoint = %q, want %q", row.Endpoint, tc.wantEndpoint)
			}
			if row.StatusCode != tc.wantStatus {
				t.Fatalf("status_code = %d, want %d", row.StatusCode, tc.wantStatus)
			}
			if row.ServiceModelID != 0 || row.ProviderModelID != up.ID ||
				row.Model != up.ModelID || row.Provider != up.Provider {
				t.Fatalf("row identities = %+v, want svc=0 up=%d model=%q provider=%q", row, up.ID, up.ModelID, up.Provider)
			}
			if row.APIKeyID != key.ID || row.UserID != e.user.ID || row.GroupID != key.GroupID {
				t.Fatalf("row identities key/user/group = %d/%d/%d, want %d/%d/%d",
					row.APIKeyID, row.UserID, row.GroupID, key.ID, e.user.ID, key.GroupID)
			}
			if !row.CountsTowardQuota() {
				t.Fatal("row must count toward quota")
			}
		})
	}
}

// TestToolsIngress_TruncatedResponseBilling 钉住上游响应中途中断时的计费判定：
// 客户端读错误被忽略，入库数量只取决于中断前已读到的字节。
func TestToolsIngress_TruncatedResponseBilling(t *testing.T) {
	t.Parallel()

	const unitPrice = int64(5_000_000)
	cases := []struct {
		name         string
		partial      string
		wantQuantity int64
		wantCost     int64
	}{
		{"results item before abort", `{"type":"text","results":[1`, 1, unitPrice},
		{"results array open before abort", `{"type":"text","results":[`, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newToolsBillingEnv(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.partial)
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				panic(http.ErrAbortHandler)
			})
			up := mustCreateToolsUpstream(t, e.store, "deepseek", e.upstream.URL)
			price := mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, unitPrice)
			_, token := mustCreateKey(t, e.store, e.user.ID, 0)
			e.client.Timeout = 5 * time.Second

			resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
			assertStatus(t, resp, http.StatusOK)
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			waitUsageLogRows(t, e.dsn, 1)
			read := openReadDB(t, e.dsn)
			row := latestUsageLog(t, read)
			if n := countRows(t, read, &model.LLMUsageLog{}); n != 1 {
				t.Fatalf("llm_usage_logs rows = %d, want 1", n)
			}
			if row.UsageQuantity != tc.wantQuantity {
				t.Fatalf("usage quantity = %d, want %d", row.UsageQuantity, tc.wantQuantity)
			}
			if row.CostVendorNanos != tc.wantCost || row.CostPlatformNanos != tc.wantCost {
				t.Fatalf("costs = %d/%d, want %d/%d", row.CostVendorNanos, row.CostPlatformNanos, tc.wantCost, tc.wantCost)
			}
			if row.PriceID != price.ID {
				t.Fatalf("price id = %d, want %d", row.PriceID, price.ID)
			}
			if row.StatusCode != http.StatusOK || row.Endpoint != "/v1/tools/search" {
				t.Fatalf("status/endpoint = %d/%q, want 200 and /v1/tools/search", row.StatusCode, row.Endpoint)
			}
		})
	}
}

// TestToolsIngress_ClientCancelStillAccountsOnce 钉住客户端侧流式取消：请求 ctx 被取消后
// 已判定为有结果的调用仍以独立超时入账一次，且不得重复记账。
func TestToolsIngress_ClientCancelStillAccountsOnce(t *testing.T) {
	t.Parallel()

	const unitPrice = int64(5_000_000)
	stopUpstream := make(chan struct{})
	t.Cleanup(func() { close(stopUpstream) })
	e := newToolsBillingEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, toolsSearchReply)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-stopUpstream:
		}
	}, cancelOnFirstStreamWrite())
	up := mustCreateToolsUpstream(t, e.store, "deepseek", e.upstream.URL)
	mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, unitPrice)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0)
	e.client.Timeout = 5 * time.Second

	resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
	assertStatus(t, resp, http.StatusOK)
	if got := readBody(t, resp); got != toolsSearchReply {
		t.Fatalf("response body = %q, want %q", got, toolsSearchReply)
	}
	waitUsageLogRows(t, e.dsn, 1)
	read := openReadDB(t, e.dsn)
	if n := countRows(t, read, &model.LLMUsageLog{}); n != 1 {
		t.Fatalf("llm_usage_logs rows = %d, want 1", n)
	}
	row := latestUsageLog(t, read)
	if row.UsageQuantity != 1 {
		t.Fatalf("usage quantity = %d, want 1", row.UsageQuantity)
	}
	if row.CostVendorNanos != unitPrice || row.CostPlatformNanos != unitPrice {
		t.Fatalf("costs = %d/%d, want %d/%d", row.CostVendorNanos, row.CostPlatformNanos, unitPrice, unitPrice)
	}
}

// TestToolsIngress_Admission 覆盖 Tools 入口的配额与密钥限流准入：金额配额超限 429 且不转发、
// 配额通过后随记账结算、密钥 rpm 超限 429 带 Retry-After、上游失败退回配额预占与限流租约。
func TestToolsIngress_Admission(t *testing.T) {
	t.Parallel()

	const unitPrice = int64(5_000_000)

	// setupQuotaEnv 装配带按次价目、金额配额规则与真实计价估计器的 Tools 夹具。
	setupQuotaEnv := func(t *testing.T) (*env, *model.APIKey, string) {
		t.Helper()
		e := newCustomBillingEnv(t, respondConstantJSON(http.StatusOK, toolsSearchReply))
		e.handler.SetQuotaCostEstimator(billing.NewEngine(billing.NewStoreSource(e.store), time.UTC))
		up := mustCreateToolsUpstream(t, e.store, "deepseek", e.upstream.URL)
		mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, unitPrice)
		key, token := mustCreateKey(t, e.store, e.user.ID, 0)
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
			"token_quota_rules": `[{"mode":"day","limit":1,"unit":"cost"}]`,
		}); err != nil {
			t.Fatalf("update key quota rules: %v", err)
		}
		return e, key, token
	}

	t.Run("cost quota rejected", func(t *testing.T) {
		t.Parallel()
		e, key, token := setupQuotaEnv(t)
		// 已用 995_000_001 纳元 + 本次估算 5_000_000 纳元 > 1 元的日限额。
		if err := e.store.InsertUsageLog(ctx(), &model.LLMUsageLog{
			APIKeyID:          key.ID,
			UserID:            e.user.ID,
			CostPlatformNanos: 995_000_001,
			CreatedAt:         time.Now().UTC(),
		}); err != nil {
			t.Fatalf("insert usage: %v", err)
		}
		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertQuotaExceededUnit(t, resp, "cost", model.DefaultPlatformCurrency)
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("quota-exceeded request must not reach upstream, got %d calls", got)
		}
	})

	t.Run("quota allowed and settled", func(t *testing.T) {
		t.Parallel()
		e, _, token := setupQuotaEnv(t)
		resp := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertStatus(t, resp, http.StatusOK)
		if got := readBody(t, resp); got != toolsSearchReply {
			t.Fatalf("response body = %q, want %q", got, toolsSearchReply)
		}
		waitUsageLogRows(t, e.dsn, 1)
		row := latestUsageLog(t, openReadDB(t, e.dsn))
		if row.UsageQuantity != 1 {
			t.Fatalf("usage quantity = %d, want 1", row.UsageQuantity)
		}
		if row.CostPlatformNanos != unitPrice {
			t.Fatalf("cost platform nanos = %d, want %d", row.CostPlatformNanos, unitPrice)
		}
		rows := waitNoActiveQuotaReservations(t, e)
		if len(rows) != 1 || rows[0].Status != model.QuotaReservationSettled {
			t.Fatalf("quota reservations = %+v, want exactly one settled row", rows)
		}
	})

	t.Run("key rate limit rejected", func(t *testing.T) {
		t.Parallel()
		e := newEnvWithLimiter(t, respondConstantJSON(http.StatusOK, toolsSearchReply), ratelimit.NewMemory())
		up := mustCreateToolsUpstream(t, e.store, "deepseek", e.upstream.URL)
		mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, unitPrice)
		key, token := mustCreateKey(t, e.store, e.user.ID, 0)
		mustSetKeyRateLimits(t, e.store, key.ID, 1, 0)

		first := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertStatus(t, first, http.StatusOK)
		_ = readBody(t, first)

		second := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertStatus(t, second, http.StatusTooManyRequests)
		if got := second.Header.Get("Retry-After"); got == "" {
			t.Fatal("Retry-After header missing on rate limit rejection")
		}
		_ = readBody(t, second)
		if got := e.rec.Calls(); got != 1 {
			t.Fatalf("upstream calls = %d, want 1 (rate-limited request must not reach upstream)", got)
		}
	})

	t.Run("upstream failure refunds reservations", func(t *testing.T) {
		t.Parallel()
		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := dead.URL
		dead.Close()
		e := newEnvWithLimiter(t, respondConstantJSON(http.StatusOK, toolsSearchReply), ratelimit.NewMemory())
		up := mustCreateToolsUpstream(t, e.store, "deepseek", deadURL)
		mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, unitPrice)
		key, token := mustCreateKey(t, e.store, e.user.ID, 0)
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
			"max_parallel_requests": 1,
			"token_quota_rules":     `[{"mode":"day","limit":1000}]`,
		}); err != nil {
			t.Fatalf("configure key leases: %v", err)
		}

		first := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertFilesErrorEnvelope(t, first, http.StatusBadGateway, "upstream request failed")
		rows := waitNoActiveQuotaReservations(t, e)
		if len(rows) != 1 || rows[0].Status != model.QuotaReservationReleased {
			t.Fatalf("quota reservations = %+v, want exactly one released row", rows)
		}

		if _, err := e.store.UpdateProviderModel(ctx(), up.ID, map[string]any{"url": e.upstream.URL}); err != nil {
			t.Fatalf("point model at working upstream: %v", err)
		}
		second := doToolsRequest(t, e, "/v1/tools/search", token, `{"query":"a"}`, nil)
		assertStatus(t, second, http.StatusOK)
		_ = readBody(t, second)
		if got := e.rec.Calls(); got != 1 {
			t.Fatalf("upstream calls = %d, want 1", got)
		}
	})
}
