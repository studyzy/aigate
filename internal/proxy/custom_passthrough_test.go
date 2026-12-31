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

// 本文件钉住自定义透传入口（KindCustom）的预览契约：推断为自定义入口时不调用路由策略、
// 不递归 down、不要求请求体，按候选顺序返回首个 custom 叶子候选；混合族与仅 down 候选
// 报无候选。

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/accounting"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/customusage"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/proxy"
	"github.com/tencentcloud/aigate/internal/ratelimit"
)

// TestPreviewCustomPassthroughSelectsFirstCandidate：custom 服务模型按候选顺序取首个叶子候选，
// 返回 custom_priority 且不触发已配置的关键字策略（不匹配请求体里的关键字），nil 请求体也可预览。
func TestPreviewCustomPassthroughSelectsFirstCandidate(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	customA := newProviderModel("custom-a", e.upstream.URL)
	customA.Protocols = []string{protocol.TypeCustomPassthrough}
	customA = mustCreateProviderModel(t, e.store, customA)
	customB := newProviderModel("custom-b", e.upstream.URL)
	customB.Protocols = []string{protocol.TypeCustomPassthrough}
	customB = mustCreateProviderModel(t, e.store, customB)

	// priority 0 = custom-b：候选顺序优先选它，而不是关键字规则指向的 custom-a。
	svc := mustAddCandidateService(t, e.store, "custom-route", customB, customA)
	if _, err := e.store.UpdateServiceModel(ctx(), svc.ID, map[string]any{
		"routing_strategy":      "keyword",
		"routing_strategy_args": fmt.Sprintf(`{"rules":[{"keywords":["select-a"],"provider_model_id":%d}]}`, customA.ID),
	}); err != nil {
		t.Fatalf("configure keyword strategy: %v", err)
	}
	key, _ := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)

	h := proxy.NewHandler(e.store, e.usage, 429)
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "select-a"}}}
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"with matching keyword body", body},
		{"without body", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := h.Preview(ctx(), svc.ID, key.ID, tc.body)
			if err != nil {
				t.Fatalf("Preview: %v", err)
			}
			if out.ServiceModelID != svc.ID || out.Strategy != "keyword" {
				t.Fatalf("Preview = %+v, want service_model_id=%d strategy=keyword", out, svc.ID)
			}
			if out.ProviderModelID != customB.ID || out.ModelID != "custom-b" || out.ModelName != "name-custom-b" {
				t.Fatalf("Preview = %+v, want first priority candidate custom-b (%d)", out, customB.ID)
			}
			if out.Cause != "custom_priority" {
				t.Fatalf("Cause = %q, want custom_priority", out.Cause)
			}
			if out.Detail == nil || len(out.Detail) != 0 {
				t.Fatalf("Detail = %v, want empty non-nil map", out.Detail)
			}
		})
	}
}

// TestPreviewCustomPassthroughMixedFamilyNoCandidates：混合族候选（custom + 非 chat 族）
// 推断回退 chat，过滤后无可用候选。
func TestPreviewCustomPassthroughMixedFamilyNoCandidates(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	custom := newProviderModel("custom-mixed", e.upstream.URL)
	custom.Protocols = []string{protocol.TypeCustomPassthrough}
	custom = mustCreateProviderModel(t, e.store, custom)
	embed := newProviderModel("embed-mixed", e.upstream.URL)
	embed.Protocols = []string{model.ModelTypeEmbeddings}
	embed = mustCreateProviderModel(t, e.store, embed)

	svc := mustAddCandidateService(t, e.store, "mixed-route", custom, embed)
	key, _ := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)

	h := proxy.NewHandler(e.store, e.usage, 429)
	_, err := h.Preview(ctx(), svc.ID, key.ID, map[string]any{"input": "hello"})
	if err == nil || err.Error() != "this service model has no routable candidates" {
		t.Fatalf("Preview err = %v, want this service model has no routable candidates", err)
	}
}

// TestPreviewCustomPassthroughDownOnlyNoCandidates：仅 down 候选时即使递归叶子是 custom
// 也不接受（自定义入口不放行 down 候选），报无候选。
func TestPreviewCustomPassthroughDownOnlyNoCandidates(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	leaf := newProviderModel("custom-leaf", e.upstream.URL)
	leaf.Protocols = []string{protocol.TypeCustomPassthrough}
	leaf = mustCreateProviderModel(t, e.store, leaf)
	down := mustCreateDown(t, e.store, "custom-down")
	mustAddTarget(t, e.store, down.ID, leaf.ID, 0)

	svc := mustAddCandidateService(t, e.store, "down-only-route", down)
	key, _ := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)

	h := proxy.NewHandler(e.store, e.usage, 429)
	_, err := h.Preview(ctx(), svc.ID, key.ID, nil)
	if err == nil || err.Error() != "this service model has no routable candidates" {
		t.Fatalf("Preview err = %v, want this service model has no routable candidates", err)
	}
}

// TestPreviewCustomPassthroughSkipsDownCandidate：custom 叶子与 down 候选并存时，
// 跳过优先级更靠前的 down 候选，选中的是 custom 叶子。
func TestPreviewCustomPassthroughSkipsDownCandidate(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	leaf := newProviderModel("custom-leaf-kept", e.upstream.URL)
	leaf.Protocols = []string{protocol.TypeCustomPassthrough}
	leaf = mustCreateProviderModel(t, e.store, leaf)
	down := mustCreateDown(t, e.store, "custom-down-skip")
	mustAddTarget(t, e.store, down.ID, leaf.ID, 0)

	// down 候选 priority 0，custom 叶子 priority 1：过滤后只剩 custom 叶子。
	svc := mustAddCandidateService(t, e.store, "skip-down-route", down, leaf)
	key, _ := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)

	h := proxy.NewHandler(e.store, e.usage, 429)
	out, err := h.Preview(ctx(), svc.ID, key.ID, nil)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if out.ProviderModelID != leaf.ID || out.ModelID != "custom-leaf-kept" || out.Cause != "custom_priority" {
		t.Fatalf("Preview = %+v, want custom leaf %d custom_priority", out, leaf.ID)
	}
}

// ---------------------------------------------------------------------------
// Task 8：自定义透传入口（鉴权、路由、准入、透传、记账）
// ---------------------------------------------------------------------------

// customPassthroughModel 构造一个 custom-passthrough 协议的上游模型（未入库）。
func customPassthroughModel(modelID, upstreamURL string) *model.AIModel {
	m := newProviderModel(modelID, upstreamURL)
	m.Protocols = []string{protocol.TypeCustomPassthrough}
	return m
}

// mustCreateCustomPrice 为上游模型追加一份过去生效的自定义价目快照。
func mustCreateCustomPrice(t *testing.T, store *model.Store, providerModelID uint, mode string, unitPriceNanos int64) model.AIModelPrice {
	t.Helper()
	p := &model.AIModelPrice{
		ProviderModelID: providerModelID,
		Currency:        "CNY",
		EffectiveAt:     time.Now().Add(-time.Hour).UTC(),
		PeakHours:       "{}",
		PricingMode:     mode,
	}
	if mode == "" {
		// 空模式表示 token 计价价目：custom 入口不接受（预检 503），故按 token 价列填合法值。
		p.BaseInputNanos = unitPriceNanos
	} else {
		p.UnitPriceNanos = unitPriceNanos
	}
	if err := store.CreateProviderModelPrice(ctx(), p, nil); err != nil {
		t.Fatalf("create custom price: %v", err)
	}
	return *p
}

// mustCreateCustomFieldPrice 为上游模型追加一份过去生效的 field 计价价目快照。
func mustCreateCustomFieldPrice(t *testing.T, store *model.Store, providerModelID uint, unitPriceNanos int64, field, aggregate string) model.AIModelPrice {
	t.Helper()
	p := &model.AIModelPrice{
		ProviderModelID: providerModelID,
		Currency:        "CNY",
		EffectiveAt:     time.Now().Add(-time.Hour).UTC(),
		PeakHours:       "{}",
		PricingMode:     model.PricingModeField,
		UnitPriceNanos:  unitPriceNanos,
		UsageField:      field,
		UsageAggregate:  aggregate,
	}
	if err := store.CreateProviderModelPrice(ctx(), p, nil); err != nil {
		t.Fatalf("create custom field price: %v", err)
	}
	return *p
}

// bindCustomRoute 入库下游名、候选边并把下游名绑定到新建密钥。
func bindCustomRoute(t *testing.T, e *env, routeName string, up *model.AIModel) (*model.AIModel, *model.APIKey, string) {
	t.Helper()
	svc := mustAddCandidateService(t, e.store, routeName, up)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)
	return svc, key, token
}

// setupCustomRoute 创建带价目的 custom 上游模型、下游名与已绑定密钥。
func setupCustomRoute(t *testing.T, e *env, routeName, modelID, upstreamURL, pricingMode string, unitPriceNanos int64) (*model.AIModel, *model.AIModel, *model.APIKey, string) {
	t.Helper()
	up := mustCreateProviderModel(t, e.store, customPassthroughModel(modelID, upstreamURL))
	mustCreateCustomPrice(t, e.store, up.ID, pricingMode, unitPriceNanos)
	svc, key, token := bindCustomRoute(t, e, routeName, up)
	return up, svc, key, token
}

// newCustomBillingEnv 装配真实计价引擎（价源为 store）的记账入口。
func newCustomBillingEnv(t *testing.T, respond func(http.ResponseWriter, *http.Request), middleware ...func(http.Handler) http.Handler) *env {
	t.Helper()
	return newEnvWithBuilder(t, respond, envBuilder{
		usage: func(store *model.Store) proxy.UsageRecorder {
			return accounting.NewRecorder(store, billing.NewEngine(billing.NewStoreSource(store), time.UTC))
		},
	}, middleware...)
}

// doCustomRequest 向被测网关发出一次 /custom/... 请求。
func doCustomRequest(t *testing.T, e *env, client *http.Client, method, path, token string, body io.Reader, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, e.server.URL+path, body)
	if err != nil {
		t.Fatalf("build custom request %s %s: %v", method, path, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if client == nil {
		client = e.client
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do custom request %s %s: %v", method, path, err)
	}
	return resp
}

// newCustomNoRedirectClient 返回不跟随重定向的客户端（用于 3xx 原样透传断言）。
func newCustomNoRedirectClient() *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// assertNoCustomUsageRows 断言当前没有任何用量账本行（上游成功前失败不得记账）。
func assertNoCustomUsageRows(t *testing.T, e *env) {
	t.Helper()
	read := openReadDB(t, e.dsn)
	if n := countRows(t, read, &model.LLMUsageLog{}); n != 0 {
		t.Fatalf("llm_usage_logs rows = %d, want 0", n)
	}
}

// TestCustomPassthrough_ForwardMatrix 覆盖方法、多段路径、转义路径、query、请求体与
// 响应状态 / 头（含多条 Set-Cookie）/ 响应体逐字节透传。
func TestCustomPassthrough_ForwardMatrix(t *testing.T) {
	t.Parallel()

	const respBody = `{"ok":true}`
	var uriMu sync.Mutex
	var lastURI string
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		uriMu.Lock()
		lastURI = r.RequestURI
		uriMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream", "yes")
		w.Header().Add("Set-Cookie", "a=1; Path=/")
		w.Header().Add("Set-Cookie", "b=2; Path=/")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, respBody)
	})
	_, _, _, token := setupCustomRoute(t, e, "matrix", "custom-matrix", e.upstream.URL+"/base/", model.PricingModePerCall, 5_000_000)
	lastURIOf := func() string {
		uriMu.Lock()
		defer uriMu.Unlock()
		return lastURI
	}

	cases := []struct {
		name, method, path, body     string
		wantURI, wantPath, wantQuery string
	}{
		{"get root", http.MethodGet, "/custom/matrix", "", "/base", "/base", ""},
		{"get trailing slash", http.MethodGet, "/custom/matrix/", "", "/base/", "/base/", ""},
		{"post multi segment with query", http.MethodPost, "/custom/matrix/a/b?x=1&y=2", "payload-1", "/base/a/b?x=1&y=2", "/base/a/b", "x=1&y=2"},
		{"put escaped path and query", http.MethodPut, "/custom/matrix/p%20q/r%2Fs?k=v%20w", "payload-2", "/base/p%20q/r%2Fs?k=v%20w", "/base/p q/r/s", "k=v%20w"},
		{"delete multi segment", http.MethodDelete, "/custom/matrix/item/42", "", "/base/item/42", "/base/item/42", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body io.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			resp := doCustomRequest(t, e, nil, tc.method, tc.path, token, body, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%s)", resp.StatusCode, readBody(t, resp))
			}
			if got := resp.Header.Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", got)
			}
			if got := resp.Header.Get("X-Upstream"); got != "yes" {
				t.Fatalf("X-Upstream = %q, want yes", got)
			}
			cookies := resp.Header.Values("Set-Cookie")
			if len(cookies) != 2 || cookies[0] != "a=1; Path=/" || cookies[1] != "b=2; Path=/" {
				t.Fatalf("Set-Cookie = %v, want both upstream cookies", cookies)
			}
			if got := readBody(t, resp); got != respBody {
				t.Fatalf("response body = %q, want %q", got, respBody)
			}
			if got := e.rec.Method(); got != tc.method {
				t.Fatalf("upstream method = %q, want %q", got, tc.method)
			}
			if got := e.rec.Path(); got != tc.wantPath {
				t.Fatalf("upstream path = %q, want %q", got, tc.wantPath)
			}
			if got := e.rec.Query(); got != tc.wantQuery {
				t.Fatalf("upstream query = %q, want %q", got, tc.wantQuery)
			}
			if got := string(e.rec.RawBody()); got != tc.body {
				t.Fatalf("upstream body = %q, want %q", got, tc.body)
			}
			if got := lastURIOf(); got != tc.wantURI {
				t.Fatalf("upstream request URI = %q, want %q", got, tc.wantURI)
			}
			if got := e.rec.Header("Authorization"); got != testUpstreamSecret {
				t.Fatalf("upstream Authorization = %q, want upstream credential %q", got, testUpstreamSecret)
			}
		})
	}
}

// TestCustomPassthrough_RequestHeadersFilteredAndCredentialInjected 覆盖请求头筛选：
// 自定义头 / Cookie 转发；鉴权头、逐跳头与 Accept-Encoding 不达上游；凭据头最后覆盖注入。
func TestCustomPassthrough_RequestHeadersFilteredAndCredentialInjected(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
	cred := &model.Credential{Name: "custom-multi", Enabled: true}
	if err := cred.SetSecrets([]model.SecretItem{
		{Key: "X-Upstream-Key", Value: "up-secret-1", Location: model.SecretLocationHeader},
		{Key: "X-Tenant", Value: "tenant-7", Location: model.SecretLocationHeader},
	}); err != nil {
		t.Fatalf("set credential secrets: %v", err)
	}
	if err := e.store.CreateCredential(ctx(), cred); err != nil {
		t.Fatalf("create credential: %v", err)
	}
	m := customPassthroughModel("custom-headers", e.upstream.URL)
	m.CredentialID = cred.ID
	up := mustCreateProviderModel(t, e.store, m)
	mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, 1_000)
	_, _, token := bindCustomRoute(t, e, "headers", up)

	resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/headers/x", "", nil, map[string]string{
		"x-api-key":        token,
		"Authorization":    "Bearer client-token",
		"X-Custom":         "client-value",
		"Cookie":           "session=abc; theme=dark",
		"Connection":       "X-Hop-Listed, keep-alive",
		"X-Hop-Listed":     "drop-me",
		"Keep-Alive":       "timeout=5",
		"Proxy-Connection": "keep-alive",
		"Te":               "trailers",
		"Accept-Encoding":  "br",
	})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	if got := e.rec.Header("X-Custom"); got != "client-value" {
		t.Fatalf("X-Custom = %q, want client-value", got)
	}
	if got := e.rec.Header("Cookie"); got != "session=abc; theme=dark" {
		t.Fatalf("Cookie = %q, want forwarded cookie", got)
	}
	if got := e.rec.Header("Authorization"); got != "" {
		t.Fatalf("Authorization = %q, want client Authorization stripped", got)
	}
	if got := e.rec.Header("X-Api-Key"); got != "" {
		t.Fatalf("X-Api-Key = %q, want client x-api-key stripped", got)
	}
	if got := e.rec.Header("X-Upstream-Key"); got != "up-secret-1" {
		t.Fatalf("X-Upstream-Key = %q, want injected credential", got)
	}
	if got := e.rec.Header("X-Tenant"); got != "tenant-7" {
		t.Fatalf("X-Tenant = %q, want injected credential", got)
	}
	for _, name := range []string{"X-Hop-Listed", "Keep-Alive", "Proxy-Connection", "Te", "Connection"} {
		if got := e.rec.Header(name); got != "" {
			t.Fatalf("hop-by-hop header %s = %q, want stripped", name, got)
		}
	}
	if got := e.rec.Header("Accept-Encoding"); strings.Contains(got, "br") {
		t.Fatalf("Accept-Encoding = %q, want client Accept-Encoding stripped", got)
	}
}

// TestCustomPassthrough_StreamsSSEWithFlush 覆盖 SSE 响应逐字节一致，并验证响应片写后立即 Flush。
func TestCustomPassthrough_StreamsSSEWithFlush(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: first\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	})
	_, _, _, token := setupCustomRoute(t, e, "sse", "custom-sse", e.upstream.URL, model.PricingModePerCall, 1_000)

	resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/sse/events", token, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", resp.StatusCode, readBody(t, resp))
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}
	first := make([]byte, len("data: first\n\n"))
	readErr := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(resp.Body, first)
		readErr <- err
	}()
	select {
	case err := <-readErr:
		if err != nil {
			t.Fatalf("read first SSE chunk: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first SSE chunk was not flushed to the client")
	}
	releaseOnce.Do(func() { close(release) })
	rest, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read remaining SSE body: %v", err)
	}
	if got := string(first) + string(rest); got != "data: first\n\ndata: second\n\n" {
		t.Fatalf("SSE body = %q, want byte-identical stream", got)
	}
}

// TestCustomPassthrough_StreamsLargeChunkedRequestBody 覆盖 3 MiB chunked 请求体流式直传：
// 不受 -max-request-body-mb 限制、不读入内存、逐字节转发。
func TestCustomPassthrough_StreamsLargeChunkedRequestBody(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
	_, _, _, token := setupCustomRoute(t, e, "upload", "custom-upload", e.upstream.URL, model.PricingModePerCall, 1_000)
	data := bytes.Repeat([]byte("0123456789abcdef"), 3*1024*1024/16)
	pr, pw := io.Pipe()
	go func() {
		_, err := pw.Write(data)
		pw.CloseWithError(err)
	}()
	req, err := http.NewRequest(http.MethodPost, e.server.URL+"/custom/upload/blob", pr)
	if err != nil {
		t.Fatalf("build large request: %v", err)
	}
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do large request: %v", err)
	}
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got := e.rec.RawBody(); !bytes.Equal(got, data) {
		t.Fatalf("upstream body length = %d, want %d (byte-identical)", len(got), len(data))
	}
}

// TestCustomPassthrough_Auth 覆盖缺失 / 无效密钥 401，以及 x-api-key 与 Bearer 两种鉴权。
func TestCustomPassthrough_Auth(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
	_, _, _, token := setupCustomRoute(t, e, "auth", "custom-auth", e.upstream.URL, model.PricingModePerCall, 1_000)

	resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/auth", "", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing key status = %d, want 401", resp.StatusCode)
	}
	if body := readBody(t, resp); !strings.Contains(body, "missing API key") {
		t.Fatalf("missing key body = %q, want missing API key", body)
	}

	resp = doCustomRequest(t, e, nil, http.MethodGet, "/custom/auth", "not-a-real-key", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid key status = %d, want 401", resp.StatusCode)
	}
	if body := readBody(t, resp); !strings.Contains(body, "invalid API key") {
		t.Fatalf("invalid key body = %q, want invalid API key", body)
	}

	resp = doCustomRequest(t, e, nil, http.MethodGet, "/custom/auth", "", nil, map[string]string{"x-api-key": token})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls after x-api-key auth = %d, want 1", got)
	}

	resp = doCustomRequest(t, e, nil, http.MethodGet, "/custom/auth", token, nil, nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got := e.rec.Calls(); got != 2 {
		t.Fatalf("upstream calls after bearer auth = %d, want 2", got)
	}
}

// TestCustomPassthrough_RouteErrors 覆盖未知 / 非法路由名 400、未绑定 400 与无候选 400。
func TestCustomPassthrough_RouteErrors(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
	known := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-known", e.upstream.URL))
	mustCreateCustomPrice(t, e.store, known.ID, model.PricingModePerCall, 1_000)
	_, _, token := bindCustomRoute(t, e, "known", known)

	unbound := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-unbound", e.upstream.URL))
	mustAddCandidateService(t, e.store, "unbound", unbound)

	emptySvc := mustCreateServiceModel(t, e.store, "empty")
	emptyKey, emptyToken := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, emptyKey.ID, emptySvc.ID)

	cases := []struct {
		name, path, token, wantBody string
	}{
		{"unknown route", "/custom/missing", token, "unknown model"},
		{"uppercase route name", "/custom/Upper", token, "unknown model"},
		{"leading hyphen route name", "/custom/-bad", token, "unknown model"},
		{"escaped space route name", "/custom/bad%20name", token, "unknown model"},
		{"unbound route", "/custom/unbound", token, "model not allowed for this key"},
		{"no candidates", "/custom/empty", emptyToken, "no available upstream model for this model"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := doCustomRequest(t, e, nil, http.MethodGet, tc.path, tc.token, nil, nil)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%s)", resp.StatusCode, readBody(t, resp))
			}
			if body := readBody(t, resp); !strings.Contains(body, tc.wantBody) {
				t.Fatalf("body = %q, want message %q", body, tc.wantBody)
			}
		})
	}
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0 for rejected requests", got)
	}
}

// TestCustomPassthrough_PreflightFailures 覆盖价目缺失 / 模式为空 503、凭据不可用 502
// 与上游不可达 502，且上游成功前失败不记账。
func TestCustomPassthrough_PreflightFailures(t *testing.T) {
	t.Parallel()

	t.Run("pricing missing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
		up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-noprice", e.upstream.URL))
		_, _, token := bindCustomRoute(t, e, "noprice", up)
		resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/noprice", token, nil, nil)
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		if body := readBody(t, resp); !strings.Contains(body, "custom route pricing is not configured") {
			t.Fatalf("body = %q, want pricing message", body)
		}
		assertNoCustomUsageRows(t, e)
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("pricing mode empty", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
		up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-emptymode", e.upstream.URL))
		mustCreateCustomPrice(t, e.store, up.ID, "", 1_000)
		_, _, token := bindCustomRoute(t, e, "emptymode", up)
		resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/emptymode", token, nil, nil)
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		if body := readBody(t, resp); !strings.Contains(body, "custom route pricing is not configured") {
			t.Fatalf("body = %q, want pricing message", body)
		}
		assertNoCustomUsageRows(t, e)
	})

	t.Run("credential disabled", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
		up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-disabled", e.upstream.URL))
		mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, 1_000)
		if _, err := e.store.UpdateCredential(ctx(), up.CredentialID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable credential: %v", err)
		}
		_, _, token := bindCustomRoute(t, e, "disabled", up)
		resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/disabled", token, nil, nil)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502 (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		if body := readBody(t, resp); !strings.Contains(body, "upstream credential unavailable") {
			t.Fatalf("body = %q, want credential message", body)
		}
		assertNoCustomUsageRows(t, e)
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("credential has no valid header item", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
		cred := &model.Credential{Name: "custom-empty-secret", Enabled: true}
		if err := cred.SetSecrets([]model.SecretItem{
			{Key: "X-Upstream-Key", Value: "", Location: model.SecretLocationHeader},
		}); err != nil {
			t.Fatalf("set credential secrets: %v", err)
		}
		if err := e.store.CreateCredential(ctx(), cred); err != nil {
			t.Fatalf("create credential: %v", err)
		}
		m := customPassthroughModel("custom-emptys", e.upstream.URL)
		m.CredentialID = cred.ID
		up := mustCreateProviderModel(t, e.store, m)
		mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, 1_000)
		_, _, token := bindCustomRoute(t, e, "emptys", up)
		resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/emptys", token, nil, nil)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502 (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		if body := readBody(t, resp); !strings.Contains(body, "upstream credential unavailable") {
			t.Fatalf("body = %q, want credential message", body)
		}
		assertNoCustomUsageRows(t, e)
	})

	t.Run("upstream unreachable", func(t *testing.T) {
		t.Parallel()
		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := dead.URL
		dead.Close()
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
		up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-dead", deadURL))
		mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, 1_000)
		_, _, token := bindCustomRoute(t, e, "dead", up)
		resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/dead", token, nil, nil)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502 (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		if body := readBody(t, resp); !strings.Contains(body, "upstream request failed") {
			t.Fatalf("body = %q, want upstream request failed", body)
		}
		assertNoCustomUsageRows(t, e)
	})

	t.Run("unparseable stored base url", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
		up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-badbase", e.upstream.URL))
		mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, 1_000)
		// 正常入口无法写入非法 URL（创建/更新/变体均校验），这里直接改库模拟存量脏数据，
		// 验证上游配置错误映射为 502 而不是 500。
		db := openReadDB(t, e.dsn)
		if err := db.Model(&model.AIModel{}).Where("id = ?", up.ID).Update("url", "://bad-base-url").Error; err != nil {
			t.Fatalf("corrupt stored url: %v", err)
		}
		_, _, token := bindCustomRoute(t, e, "badbase", up)
		resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/badbase", token, nil, nil)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502 (body=%s)", resp.StatusCode, body)
		}
		if !strings.Contains(body, "upstream request failed") {
			t.Fatalf("body = %q, want upstream request failed", body)
		}
		assertNoCustomUsageRows(t, e)
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})
}

// TestCustomPassthrough_RedirectNotFollowedAndStatusPassthrough 覆盖 3xx 原样透传不跟随
// 以及 304 状态与响应头透传。
func TestCustomPassthrough_RedirectNotFollowedAndStatusPassthrough(t *testing.T) {
	t.Parallel()

	t.Run("3xx not followed", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/followed", http.StatusFound)
		})
		_, _, _, token := setupCustomRoute(t, e, "redir", "custom-redir", e.upstream.URL, model.PricingModePerCall, 1_000)
		resp := doCustomRequest(t, e, newCustomNoRedirectClient(), http.MethodGet, "/custom/redir/start", token, nil, nil)
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("status = %d, want 302 (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		if got := resp.Header.Get("Location"); got != "/followed" {
			t.Fatalf("Location = %q, want /followed", got)
		}
		_ = readBody(t, resp)
		if got := e.rec.Calls(); got != 1 {
			t.Fatalf("upstream calls = %d, want 1 (redirect must not be followed)", got)
		}
		if got := e.rec.Path(); got != "/start" {
			t.Fatalf("upstream path = %q, want /start", got)
		}
	})

	t.Run("304 passthrough", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", "etag-304")
			w.WriteHeader(http.StatusNotModified)
		})
		_, _, _, token := setupCustomRoute(t, e, "notmod", "custom-304", e.upstream.URL, model.PricingModePerCall, 1_000)
		resp := doCustomRequest(t, e, newCustomNoRedirectClient(), http.MethodGet, "/custom/notmod/resource", token, nil, nil)
		if resp.StatusCode != http.StatusNotModified {
			t.Fatalf("status = %d, want 304 (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		if got := resp.Header.Get("ETag"); got != "etag-304" {
			t.Fatalf("ETag = %q, want etag-304", got)
		}
		_ = readBody(t, resp)
	})
}

// TestCustomPassthrough_PerCallBilling 覆盖按次计费：2xx 记 UsageQuantity=1 且金额=单价；
// 非 2xx（含带 usage 字段的 4xx）数量 0、金额 0 且原样透传。
func TestCustomPassthrough_PerCallBilling(t *testing.T) {
	t.Parallel()

	const unitPrice = int64(5_000_000)
	const failBody = `{"error":"upstream failure","usage":{"total_tokens":9}}`
	e := newCustomBillingEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/fail") {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Upstream-Error", "yes")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, failBody)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-billing", e.upstream.URL))
	price := mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, unitPrice)
	svc, key, token := bindCustomRoute(t, e, "billing", up)

	resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/billing/success", token, nil, nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	waitUsageLogRows(t, e.dsn, 1)
	read := openReadDB(t, e.dsn)
	row := latestUsageLog(t, read)
	if row.StatusCode != http.StatusOK || row.UsageQuantity != 1 {
		t.Fatalf("success row status/quantity = %d/%d, want 200/1", row.StatusCode, row.UsageQuantity)
	}
	if row.CostVendorNanos != unitPrice || row.CostPlatformNanos != unitPrice {
		t.Fatalf("success costs = %d/%d, want %d both", row.CostVendorNanos, row.CostPlatformNanos, unitPrice)
	}
	if row.PriceID != price.ID {
		t.Fatalf("success price id = %d, want %d", row.PriceID, price.ID)
	}
	if row.APIKeyID != key.ID || row.UserID != e.user.ID || row.ProviderModelID != up.ID || row.ServiceModelID != svc.ID {
		t.Fatalf("row identities = %+v, want key=%d user=%d up=%d svc=%d", row, key.ID, e.user.ID, up.ID, svc.ID)
	}
	if row.Model != up.ModelID || row.Provider != up.Provider || row.Endpoint != "/custom" {
		t.Fatalf("row model/provider/endpoint = %q/%q/%q, want %q/%q//custom", row.Model, row.Provider, row.Endpoint, up.ModelID, up.Provider)
	}
	if !row.CountsTowardQuota() {
		t.Fatal("row must count toward quota")
	}

	resp = doCustomRequest(t, e, nil, http.MethodGet, "/custom/billing/fail", token, nil, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("fail status = %d, want 400 (body=%s)", resp.StatusCode, readBody(t, resp))
	}
	if got := resp.Header.Get("X-Upstream-Error"); got != "yes" {
		t.Fatalf("X-Upstream-Error = %q, want yes", got)
	}
	if got := readBody(t, resp); got != failBody {
		t.Fatalf("fail body = %q, want original upstream body %q", got, failBody)
	}
	waitUsageLogRows(t, e.dsn, 2)
	row = latestUsageLog(t, read)
	if row.StatusCode != http.StatusBadRequest || row.UsageQuantity != 0 {
		t.Fatalf("fail row status/quantity = %d/%d, want 400/0", row.StatusCode, row.UsageQuantity)
	}
	if row.CostVendorNanos != 0 || row.CostPlatformNanos != 0 {
		t.Fatalf("fail costs = %d/%d, want 0 both", row.CostVendorNanos, row.CostPlatformNanos)
	}
	if n := countRows(t, read, &model.LLMUsageLog{}); n != 2 {
		t.Fatalf("llm_usage_logs rows = %d, want 2", n)
	}
}

// TestCustomPassthrough_Admission 覆盖准入顺序（配额先于限流）、token 配额满桶拒绝
// 以及上游不可达后预占 / 限流租约被退回。
func TestCustomPassthrough_Admission(t *testing.T) {
	t.Parallel()

	t.Run("quota rejected before exhausted rate limit", func(t *testing.T) {
		t.Parallel()
		e := newEnvWithLimiter(t, respondConstantJSON(http.StatusOK, `{"ok":true}`), ratelimit.NewMemory())
		_, _, key, token := setupCustomRoute(t, e, "admission", "custom-admission", e.upstream.URL, model.PricingModePerCall, 1_000)
		mustSetKeyRateLimits(t, e.store, key.ID, 1, 0)
		first := doCustomRequest(t, e, nil, http.MethodGet, "/custom/admission", token, nil, nil)
		assertStatus(t, first, http.StatusOK)
		_ = readBody(t, first)
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
			"token_quota_rules": `[{"mode":"day","limit":5}]`,
		}); err != nil {
			t.Fatalf("update key quota rules: %v", err)
		}
		if err := e.store.InsertUsageLog(ctx(), &model.LLMUsageLog{
			APIKeyID: key.ID, UserID: e.user.ID, TotalTokens: 100, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("seed usage log: %v", err)
		}
		second := doCustomRequest(t, e, nil, http.MethodGet, "/custom/admission", token, nil, nil)
		if second.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("second status = %d, want 429 (body=%s)", second.StatusCode, readBody(t, second))
		}
		if got := second.Header.Get("Retry-After"); got == "" {
			t.Fatal("Retry-After header missing on quota rejection")
		}
		if body := readBody(t, second); !strings.Contains(body, "Key token quota exceeded") || strings.Contains(body, "rate limit") {
			t.Fatalf("second body = %q, want quota rejection before rate limit", body)
		}
		if got := e.rec.Calls(); got != 1 {
			t.Fatalf("upstream calls = %d, want 1 (quota-rejected request must not be forwarded)", got)
		}
	})

	t.Run("full token quota bucket rejected", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, respondConstantJSON(http.StatusOK, `{"ok":true}`))
		_, _, key, token := setupCustomRoute(t, e, "quota-full", "custom-quota-full", e.upstream.URL, model.PricingModePerCall, 1_000)
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
			"token_quota_rules": `[{"mode":"day","limit":5}]`,
		}); err != nil {
			t.Fatalf("update key quota rules: %v", err)
		}
		if err := e.store.InsertUsageLog(ctx(), &model.LLMUsageLog{
			APIKeyID: key.ID, UserID: e.user.ID, TotalTokens: 5, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("seed usage log: %v", err)
		}
		resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/quota-full", token, nil, nil)
		if resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429 (body=%s)", resp.StatusCode, readBody(t, resp))
		}
		if body := readBody(t, resp); !strings.Contains(body, "Key token quota exceeded") {
			t.Fatalf("body = %q, want key quota rejection", body)
		}
		if got := e.rec.Calls(); got != 0 {
			t.Fatalf("upstream calls = %d, want 0", got)
		}
	})

	t.Run("leases refunded after upstream failure", func(t *testing.T) {
		t.Parallel()
		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := dead.URL
		dead.Close()
		e := newEnvWithLimiter(t, respondConstantJSON(http.StatusOK, `{"ok":true}`), ratelimit.NewMemory())
		up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-lease", deadURL))
		mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, 1_000)
		_, key, token := bindCustomRoute(t, e, "leases", up)
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
			"max_parallel_requests": 1,
			"token_quota_rules":     `[{"mode":"day","limit":1000}]`,
		}); err != nil {
			t.Fatalf("configure key leases: %v", err)
		}
		first := doCustomRequest(t, e, nil, http.MethodGet, "/custom/leases", token, nil, nil)
		if first.StatusCode != http.StatusBadGateway {
			t.Fatalf("first status = %d, want 502 (body=%s)", first.StatusCode, readBody(t, first))
		}
		if body := readBody(t, first); !strings.Contains(body, "upstream request failed") {
			t.Fatalf("first body = %q, want upstream request failed", body)
		}
		rows := waitNoActiveQuotaReservations(t, e)
		if len(rows) == 0 || rows[0].Status != model.QuotaReservationReleased {
			t.Fatalf("quota reservations = %+v, want released", rows)
		}
		if _, err := e.store.UpdateProviderModel(ctx(), up.ID, map[string]any{"url": e.upstream.URL}); err != nil {
			t.Fatalf("point model at working upstream: %v", err)
		}
		second := doCustomRequest(t, e, nil, http.MethodGet, "/custom/leases", token, nil, nil)
		assertStatus(t, second, http.StatusOK)
		_ = readBody(t, second)
		if got := e.rec.Calls(); got != 1 {
			t.Fatalf("upstream calls = %d, want 1", got)
		}
		waitUsageLogRows(t, e.dsn, 1)
	})
}

// TestCustomPassthrough_ClientCancelStillAccountsOnce 覆盖客户端在响应写出部分后断开：
// 仍须按次落账一次且金额正确，不重复记账。
func TestCustomPassthrough_ClientCancelStillAccountsOnce(t *testing.T) {
	t.Parallel()

	const unitPrice = int64(2_000_000)
	stop := make(chan struct{})
	var stopOnce sync.Once
	t.Cleanup(func() { stopOnce.Do(func() { close(stop) }) })
	e := newCustomBillingEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: one\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = io.WriteString(w, "data: two\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}, cancelOnFirstStreamWrite())
	up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-cancel", e.upstream.URL))
	price := mustCreateCustomPrice(t, e.store, up.ID, model.PricingModePerCall, unitPrice)
	_, key, token := bindCustomRoute(t, e, "cancel", up)
	if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
		"token_quota_rules": `[{"mode":"day","limit":100000}]`,
	}); err != nil {
		t.Fatalf("update key quota rules: %v", err)
	}
	e.client.Timeout = 5 * time.Second

	resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/cancel/stream", token, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", resp.StatusCode, readBody(t, resp))
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	read := waitUsageLogRows(t, e.dsn, 1)
	time.Sleep(50 * time.Millisecond)
	if n := countRows(t, read, &model.LLMUsageLog{}); n != 1 {
		t.Fatalf("llm_usage_logs rows = %d, want exactly 1 after client cancel", n)
	}
	row := latestUsageLog(t, read)
	if row.StatusCode != http.StatusOK || row.UsageQuantity != 1 {
		t.Fatalf("row status/quantity = %d/%d, want 200/1", row.StatusCode, row.UsageQuantity)
	}
	if row.CostVendorNanos != unitPrice || row.CostPlatformNanos != unitPrice {
		t.Fatalf("row costs = %d/%d, want %d both", row.CostVendorNanos, row.CostPlatformNanos, unitPrice)
	}
	if row.PriceID != price.ID {
		t.Fatalf("row price id = %d, want %d", row.PriceID, price.ID)
	}
	rows := quotaReservations(t, e)
	if len(rows) != 1 || rows[0].Status != model.QuotaReservationSettled {
		t.Fatalf("quota reservations = %v, want exactly one settled row", rows)
	}
}

// ---------------------------------------------------------------------------
// Task 9：响应字段提取接入透传入口（JSON/SSE 提取、未命中归零、非 2xx 不计费、中断入账）
// ---------------------------------------------------------------------------

// TestCustomPassthrough_FieldPricingJSON 覆盖 2xx JSON 响应按嵌套字段路径提取数量并按单价计费，
// 响应体逐字节透传。
func TestCustomPassthrough_FieldPricingJSON(t *testing.T) {
	t.Parallel()

	const (
		unitPrice = int64(1_500_000)
		field     = "data.usage.items.0.tokens"
		body      = `{"data":{"usage":{"items":[{"tokens":7}]}}}`
	)
	e := newCustomBillingEnv(t, respondConstantJSON(http.StatusOK, body))
	up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-json-field", e.upstream.URL))
	price := mustCreateCustomFieldPrice(t, e.store, up.ID, unitPrice, field, model.UsageAggregateLast)
	svc, key, token := bindCustomRoute(t, e, "json-field", up)

	resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/json-field/items", token, nil, nil)
	assertStatus(t, resp, http.StatusOK)
	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if got := readBody(t, resp); got != body {
		t.Fatalf("response body = %q, want %q", got, body)
	}

	read := waitUsageLogRows(t, e.dsn, 1)
	row := latestUsageLog(t, read)
	if row.StatusCode != http.StatusOK || row.UsageQuantity != 7 {
		t.Fatalf("row status/quantity = %d/%d, want 200/7", row.StatusCode, row.UsageQuantity)
	}
	wantCost := unitPrice * 7
	if row.CostVendorNanos != wantCost || row.CostPlatformNanos != wantCost {
		t.Fatalf("row costs = %d/%d, want %d both", row.CostVendorNanos, row.CostPlatformNanos, wantCost)
	}
	if row.PriceID != price.ID {
		t.Fatalf("row price id = %d, want %d", row.PriceID, price.ID)
	}
	if row.APIKeyID != key.ID || row.ProviderModelID != up.ID || row.ServiceModelID != svc.ID {
		t.Fatalf("row identities = %+v, want key=%d up=%d svc=%d", row, key.ID, up.ID, svc.ID)
	}
}

// TestCustomPassthrough_FieldPricingSSE 覆盖 SSE 响应：last 取最后一个命中事件、sum 逐帧累加，
// 中间缺字段事件无碍，响应流逐字节透传。
func TestCustomPassthrough_FieldPricingSSE(t *testing.T) {
	t.Parallel()

	const unitPrice = int64(2_000_000)
	cases := []struct {
		name      string
		aggregate string
		events    []string
		wantQty   int64
	}{
		{
			name:      "last aggregate takes final matching event",
			aggregate: model.UsageAggregateLast,
			events: []string{
				"data: {\"usage\":{\"total_tokens\":3}}\n\n",
				"data: {\"choices\":[]}\n\n",
				"data: {\"usage\":{\"total_tokens\":11}}\n\n",
				"data: [DONE]\n\n",
			},
			wantQty: 11,
		},
		{
			name:      "sum aggregate adds matching events",
			aggregate: model.UsageAggregateSum,
			events: []string{
				"data: {\"usage\":{\"total_tokens\":4}}\n\n",
				"data: {\"choices\":[]}\n\n",
				"data: {\"usage\":{\"total_tokens\":6}}\n\n",
				"data: [DONE]\n\n",
			},
			wantQty: 10,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := strings.Join(tc.events, "")
			e := newCustomBillingEnv(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				flusher, _ := w.(http.Flusher)
				for _, event := range tc.events {
					_, _ = io.WriteString(w, event)
					if flusher != nil {
						flusher.Flush()
					}
				}
			})
			up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-sse-"+tc.aggregate, e.upstream.URL))
			mustCreateCustomFieldPrice(t, e.store, up.ID, unitPrice, "usage.total_tokens", tc.aggregate)
			_, _, token := bindCustomRoute(t, e, "sse-"+tc.aggregate, up)

			resp := doCustomRequest(t, e, nil, http.MethodPost, "/custom/sse-"+tc.aggregate+"/events", token, nil, nil)
			assertStatus(t, resp, http.StatusOK)
			if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
				t.Fatalf("Content-Type = %q, want text/event-stream", got)
			}
			if got := readBody(t, resp); got != body {
				t.Fatalf("response body = %q, want byte-identical stream %q", got, body)
			}
			read := waitUsageLogRows(t, e.dsn, 1)
			row := latestUsageLog(t, read)
			if row.StatusCode != http.StatusOK || row.UsageQuantity != tc.wantQty {
				t.Fatalf("row status/quantity = %d/%d, want 200/%d", row.StatusCode, row.UsageQuantity, tc.wantQty)
			}
			wantCost := unitPrice * tc.wantQty
			if row.CostVendorNanos != wantCost || row.CostPlatformNanos != wantCost {
				t.Fatalf("row costs = %d/%d, want %d both", row.CostVendorNanos, row.CostPlatformNanos, wantCost)
			}
		})
	}
}

// TestCustomPassthrough_FieldMissingChargesZero 覆盖 2xx 非 JSON、无字段、负值与超 8 MiB 响应：
// 数量 0、费用 0 且响应仍逐字节透传。
func TestCustomPassthrough_FieldMissingChargesZero(t *testing.T) {
	t.Parallel()

	const unitPrice = int64(1_000_000)
	const overflowPrefix = `{"usage":{"total_tokens":9},"pad":"`
	const overflowSuffix = `"}`
	padLen := customusage.JSONBufferCap + 1 - len(overflowPrefix) - len(overflowSuffix)
	if padLen <= 0 {
		t.Fatalf("padding length = %d, want positive", padLen)
	}
	cases := []struct {
		name        string
		slug        string
		contentType string
		body        string
	}{
		{"non JSON content type", "nonjson", "text/plain", `{"usage":{"total_tokens":9}}`},
		{"field absent", "nofield", "application/json", `{"ok":true}`},
		{"negative value", "negative", "application/json", `{"usage":{"total_tokens":-3}}`},
		{"json buffer overflow", "oversize", "application/json", overflowPrefix + strings.Repeat("x", padLen) + overflowSuffix},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := tc.body
			e := newCustomBillingEnv(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, body)
			})
			up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-missing-"+tc.slug, e.upstream.URL))
			mustCreateCustomFieldPrice(t, e.store, up.ID, unitPrice, "usage.total_tokens", model.UsageAggregateLast)
			_, _, token := bindCustomRoute(t, e, "missing-"+tc.slug, up)

			resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/missing-"+tc.slug+"/data", token, nil, nil)
			assertStatus(t, resp, http.StatusOK)
			if got := resp.Header.Get("Content-Type"); got != tc.contentType {
				t.Fatalf("Content-Type = %q, want %q", got, tc.contentType)
			}
			if got := readBody(t, resp); got != body {
				t.Fatalf("response body length = %d, want byte-identical length %d", len(got), len(body))
			}
			read := waitUsageLogRows(t, e.dsn, 1)
			row := latestUsageLog(t, read)
			if row.StatusCode != http.StatusOK || row.UsageQuantity != 0 {
				t.Fatalf("row status/quantity = %d/%d, want 200/0", row.StatusCode, row.UsageQuantity)
			}
			if row.CostVendorNanos != 0 || row.CostPlatformNanos != 0 {
				t.Fatalf("row costs = %d/%d, want 0 both", row.CostVendorNanos, row.CostPlatformNanos)
			}
		})
	}
}

// TestCustomPassthrough_FieldPricingNon2xxNotCharged 覆盖非 2xx 响应即使带字段也不计费，
// 状态与响应体原样透传。
func TestCustomPassthrough_FieldPricingNon2xxNotCharged(t *testing.T) {
	t.Parallel()

	const (
		unitPrice = int64(2_000_000)
		body      = `{"error":"upstream failure","usage":{"total_tokens":9}}`
	)
	cases := []struct {
		name   string
		slug   string
		status int
	}{
		{"4xx with usage field", "4xx", http.StatusBadRequest},
		{"5xx with usage field", "5xx", http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newCustomBillingEnv(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, body)
			})
			up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-non2xx-"+tc.slug, e.upstream.URL))
			mustCreateCustomFieldPrice(t, e.store, up.ID, unitPrice, "usage.total_tokens", model.UsageAggregateLast)
			_, _, token := bindCustomRoute(t, e, "non2xx-"+tc.slug, up)

			resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/non2xx-"+tc.slug+"/data", token, nil, nil)
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d (body=%s)", resp.StatusCode, tc.status, readBody(t, resp))
			}
			if got := readBody(t, resp); got != body {
				t.Fatalf("response body = %q, want %q", got, body)
			}
			read := waitUsageLogRows(t, e.dsn, 1)
			row := latestUsageLog(t, read)
			if row.StatusCode != tc.status || row.UsageQuantity != 0 {
				t.Fatalf("row status/quantity = %d/%d, want %d/0", row.StatusCode, row.UsageQuantity, tc.status)
			}
			if row.CostVendorNanos != 0 || row.CostPlatformNanos != 0 {
				t.Fatalf("row costs = %d/%d, want 0 both", row.CostVendorNanos, row.CostPlatformNanos)
			}
		})
	}
}

// TestCustomPassthrough_FieldNotFoundWarns 覆盖 2xx 字段未命中时记录结构化告警；
// 字段值为 0 视为命中，不计费但不再告警。
func TestCustomPassthrough_FieldNotFoundWarns(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	const unitPrice = int64(1_000_000)
	e := newCustomBillingEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.URL.Path == "/zero" {
			_, _ = io.WriteString(w, `{"usage":{"total_tokens":0}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	missUp := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-field-warn", e.upstream.URL))
	mustCreateCustomFieldPrice(t, e.store, missUp.ID, unitPrice, "usage.total_tokens", model.UsageAggregateLast)
	_, _, missToken := bindCustomRoute(t, e, "field-warn", missUp)
	resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/field-warn/data", missToken, nil, nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	waitUsageLogRows(t, e.dsn, 1)
	logged := logs.String()
	for _, want := range []string{`msg="custom usage field not found"`, "route=field-warn", "status=200", "content_type=application/json"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("warn log = %q, want contains %q", logged, want)
		}
	}
	if got := strings.Count(logged, "custom usage field not found"); got != 1 {
		t.Fatalf("warn log occurrences = %d, want 1", got)
	}

	zeroUp := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-field-zero", e.upstream.URL))
	mustCreateCustomFieldPrice(t, e.store, zeroUp.ID, unitPrice, "usage.total_tokens", model.UsageAggregateLast)
	_, _, zeroToken := bindCustomRoute(t, e, "field-zero", zeroUp)
	resp = doCustomRequest(t, e, nil, http.MethodGet, "/custom/field-zero/zero", zeroToken, nil, nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	read := waitUsageLogRows(t, e.dsn, 2)
	row := latestUsageLog(t, read)
	if row.StatusCode != http.StatusOK || row.UsageQuantity != 0 {
		t.Fatalf("zero row status/quantity = %d/%d, want 200/0", row.StatusCode, row.UsageQuantity)
	}
	if row.CostVendorNanos != 0 || row.CostPlatformNanos != 0 {
		t.Fatalf("zero row costs = %d/%d, want 0 both", row.CostVendorNanos, row.CostPlatformNanos)
	}
	if got := strings.Count(logs.String(), "custom usage field not found"); got != 1 {
		t.Fatalf("warn log occurrences after zero value = %d, want 1", got)
	}
}

// customDisconnectWriter 在首个响应体字节写出时让写出失败并取消请求 ctx，模拟客户端瞬时断开。
type customDisconnectWriter struct {
	http.ResponseWriter
	cancel context.CancelFunc
	once   sync.Once
}

func (w *customDisconnectWriter) Write([]byte) (int, error) {
	w.once.Do(w.cancel)
	return 0, io.ErrClosedPipe
}

func (w *customDisconnectWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// disconnectOnFirstStreamWrite 返回在首个响应体写出失败并取消请求 ctx 的中间件。
func disconnectOnFirstStreamWrite() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			next.ServeHTTP(&customDisconnectWriter{ResponseWriter: w, cancel: cancel}, r.WithContext(ctx))
		})
	}
}

// TestCustomPassthrough_FieldPricingClientInterruptStillAccounts 覆盖客户端中断导致响应写出失败时：
// 已从上游读到并提取的数量仍入账且只记一次（解析投递先于写客户端）。
func TestCustomPassthrough_FieldPricingClientInterruptStillAccounts(t *testing.T) {
	t.Parallel()

	const (
		unitPrice = int64(2_000_000)
		event     = "data: {\"usage\":{\"total_tokens\":4}}\n\n"
	)
	stop := make(chan struct{})
	var stopOnce sync.Once
	t.Cleanup(func() { stopOnce.Do(func() { close(stop) }) })
	e := newCustomBillingEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, event)
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}, disconnectOnFirstStreamWrite())
	up := mustCreateProviderModel(t, e.store, customPassthroughModel("custom-field-cancel", e.upstream.URL))
	price := mustCreateCustomFieldPrice(t, e.store, up.ID, unitPrice, "usage.total_tokens", model.UsageAggregateLast)
	_, key, token := bindCustomRoute(t, e, "field-cancel", up)
	if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
		"token_quota_rules": `[{"mode":"day","limit":100000}]`,
	}); err != nil {
		t.Fatalf("update key quota rules: %v", err)
	}
	e.client.Timeout = 5 * time.Second

	resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/field-cancel/stream", token, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	read := waitUsageLogRows(t, e.dsn, 1)
	time.Sleep(50 * time.Millisecond)
	if n := countRows(t, read, &model.LLMUsageLog{}); n != 1 {
		t.Fatalf("llm_usage_logs rows = %d, want exactly 1 after client disconnect", n)
	}
	row := latestUsageLog(t, read)
	if row.StatusCode != http.StatusOK || row.UsageQuantity != 4 {
		t.Fatalf("row status/quantity = %d/%d, want 200/4", row.StatusCode, row.UsageQuantity)
	}
	wantCost := unitPrice * 4
	if row.CostVendorNanos != wantCost || row.CostPlatformNanos != wantCost {
		t.Fatalf("row costs = %d/%d, want %d both", row.CostVendorNanos, row.CostPlatformNanos, wantCost)
	}
	if row.PriceID != price.ID {
		t.Fatalf("row price id = %d, want %d", row.PriceID, price.ID)
	}
	rows := quotaReservations(t, e)
	if len(rows) != 1 || rows[0].Status != model.QuotaReservationSettled {
		t.Fatalf("quota reservations = %v, want exactly one settled row", rows)
	}
}
