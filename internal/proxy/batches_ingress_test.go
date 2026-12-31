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

// 本文件钉住批处理创建、列表、查询与取消入口及其三套前缀别名：鉴权、上游选择、
// 协议守卫、请求体删键/忽略、批次 ID 转义、出站头与响应逐字透传。

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

const batchCreateReply = `{"id":"batch_1","status":"validating"}`

const batchCreateBody = `{"model":"down-batch","input_file_id":"file-1","endpoint":"/v1/chat/completions","completion_window":"24h","metadata":{"k":"v"}}`

const batchListReply = `{"object":"list","data":[],"has_more":false}`

// newBatchIngressEnv 构造一个绑定批处理模型的后端：OpenAI 兼容上游 + 下游名 down-batch + 密钥。
func newBatchIngressEnv(t *testing.T, respond func(http.ResponseWriter, *http.Request)) (*env, string) {
	t.Helper()
	e := newEnv(t, respond)
	m := newProviderModel("up-batch", e.upstream.URL+"/v1")
	mustCreateProviderModel(t, e.store, m)
	svc := mustCreateServiceModel(t, e.store, "down-batch")
	mustAddTarget(t, e.store, svc.ID, m.ID, 0)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)
	return e, token
}

// postBatch 向被测网关发出一次批处理创建请求；token 为空时不带鉴权头。
func postBatch(t *testing.T, e *env, token, path, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build batch request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do batch request: %v", err)
	}
	return resp
}

// batchRecMethod 返回上游最近一次请求的方法（夹具未导出该字段的访问器）。
func batchRecMethod(e *env) string {
	e.rec.mu.Lock()
	defer e.rec.mu.Unlock()
	return e.rec.method
}

// assertBatchErrorMessage 断言统一错误体的固定英文文案。
func assertBatchErrorMessage(t *testing.T, out, want string) {
	t.Helper()
	if !strings.Contains(out, want) {
		t.Fatalf("body = %s, want %q", out, want)
	}
}

// batchListCapture 记录上游最近一次收到的请求目标与原始查询串：RequestURI 能区分
// 「无 query」与「追加了空 ?」，RawQuery 用于逐字断言查询白名单与编码。
type batchListCapture struct {
	mu         sync.Mutex
	requestURI string
	rawQuery   string
	after      string
}

func (c *batchListCapture) respond(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.requestURI = r.RequestURI
	c.rawQuery = r.URL.RawQuery
	c.after = r.URL.Query().Get("after")
	c.mu.Unlock()
	respondConstantJSON(http.StatusOK, batchListReply)(w, r)
}

func (c *batchListCapture) uri() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requestURI
}

func (c *batchListCapture) query() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rawQuery
}

func (c *batchListCapture) afterValue() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.after
}

// newBatchListEnv 复用创建入口夹具，并额外记录上游请求目标与查询串。
func newBatchListEnv(t *testing.T) (*env, string, *batchListCapture) {
	t.Helper()
	capture := &batchListCapture{}
	e, token := newBatchIngressEnv(t, capture.respond)
	return e, token, capture
}

// getBatch 向被测网关发出一次列表请求；body 非空时用于验证客户端请求体不被读取或转发。
func getBatch(t *testing.T, e *env, token, path, body string) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(http.MethodGet, e.server.URL+path, rd)
	if err != nil {
		t.Fatalf("build batch list request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do batch list request: %v", err)
	}
	return resp
}

func TestBatchCreateForwards(t *testing.T) {
	e, token := newBatchIngressEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))

	resp := postBatch(t, e, token, "/v1/batches", batchCreateBody)
	assertStatus(t, resp, http.StatusOK)
	if out := readBody(t, resp); out != batchCreateReply {
		t.Fatalf("response must be byte-exact: got %s, want %s", out, batchCreateReply)
	}
	if got := batchRecMethod(e); got != http.MethodPost {
		t.Fatalf("upstream method = %q, want POST", got)
	}
	if got := e.rec.Path(); got != "/v1/batches" {
		t.Fatalf("upstream path = %q, want /v1/batches", got)
	}
	sent := e.rec.Body()
	if len(sent) != 4 {
		t.Fatalf("upstream body = %v, want exactly 4 fields", sent)
	}
	for _, key := range []string{"model", "custom_llm_provider"} {
		if _, ok := sent[key]; ok {
			t.Fatalf("upstream body must not contain %q: %v", key, sent)
		}
	}
	if sent["input_file_id"] != "file-1" || sent["endpoint"] != "/v1/chat/completions" ||
		sent["completion_window"] != "24h" {
		t.Fatalf("upstream body lost create fields: %v", sent)
	}
	meta, ok := sent["metadata"].(map[string]any)
	if !ok || meta["k"] != "v" {
		t.Fatalf("upstream metadata = %v, want {k:v}", sent["metadata"])
	}
	if got := e.rec.Header("Authorization"); got != "Bearer upstream-secret" {
		t.Fatalf("upstream Authorization = %q, want Bearer upstream-secret", got)
	}
	if got := e.rec.Header("Content-Type"); got != "application/json" {
		t.Fatalf("upstream Content-Type = %q, want application/json", got)
	}
}

func TestBatchCreateAliases(t *testing.T) {
	e, token := newBatchIngressEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))

	for _, tc := range []struct {
		path string
		body string
	}{
		{"/batches", batchCreateBody},
		{"/mock-provider/v1/batches?model=down-batch", `{"input_file_id":"file-1"}`},
	} {
		resp := postBatch(t, e, token, tc.path, tc.body)
		assertStatus(t, resp, http.StatusOK)
		if out := readBody(t, resp); out != batchCreateReply {
			t.Fatalf("%s response = %s, want %s", tc.path, out, batchCreateReply)
		}
		if got := e.rec.Path(); got != "/v1/batches" {
			t.Fatalf("%s upstream path = %q, want /v1/batches", tc.path, got)
		}
	}
	if got := e.rec.Calls(); got != 2 {
		t.Fatalf("upstream calls = %d, want 2", got)
	}
}

func TestBatchCreateStripsRouteOnlyKeys(t *testing.T) {
	e, token := newBatchIngressEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))

	resp := postBatch(t, e, token, "/v1/batches",
		`{"model":"down-batch","custom_llm_provider":"mock-provider","input_file_id":"file-1","endpoint":"/v1/chat/completions"}`)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	sent := e.rec.Body()
	if len(sent) != 2 || sent["input_file_id"] != "file-1" || sent["endpoint"] != "/v1/chat/completions" {
		t.Fatalf("upstream body = %v, want only input_file_id and endpoint", sent)
	}
}

func TestBatchCreateAuth(t *testing.T) {
	e, _ := newBatchIngressEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))

	resp := postBatch(t, e, "", "/v1/batches", batchCreateBody)
	assertStatus(t, resp, http.StatusUnauthorized)
	assertBatchErrorMessage(t, readBody(t, resp), "missing API key")
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

func TestBatchRouteSelectionErrors(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		body    string
		want    string
		prepare func(t *testing.T, e *env)
	}{
		{
			name: "no route info", path: "/v1/batches",
			body: `{"input_file_id":"file-1"}`,
			want: "model or provider is required",
		},
		{
			name: "provider does not match model", path: "/different-provider/v1/batches",
			body: batchCreateBody,
			want: "provider does not match model",
		},
		{
			name: "unknown provider", path: "/unknown-provider/v1/batches",
			body: `{"input_file_id":"file-1"}`,
			want: "no available upstream model for this provider",
		},
		{
			name: "non OpenAI compatible upstream", path: "/v1/batches",
			body: batchCreateBody,
			want: "unsupported upstream protocol for batches",
			prepare: func(t *testing.T, e *env) {
				t.Helper()
				rows, err := e.store.ListProviderModels(ctx())
				if err != nil {
					t.Fatalf("list provider models: %v", err)
				}
				for i := range rows {
					if rows[i].ModelID != "up-batch" {
						continue
					}
					if _, err := e.store.UpdateProviderModel(ctx(), rows[i].ID,
						map[string]any{"protocol_type": model.ProtocolList{model.ModelTypeAnthropic}}); err != nil {
						t.Fatalf("update provider model protocol: %v", err)
					}
					return
				}
				t.Fatal("up-batch provider model not found")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, token := newBatchIngressEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))
			if tc.prepare != nil {
				tc.prepare(t, e)
			}
			resp := postBatch(t, e, token, tc.path, tc.body)
			assertStatus(t, resp, http.StatusBadRequest)
			assertBatchErrorMessage(t, readBody(t, resp), tc.want)
			if got := e.rec.Calls(); got != 0 {
				t.Fatalf("upstream calls = %d, want 0", got)
			}
		})
	}
}

func TestBatchProviderSelectionIsDeterministic(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))
	first := newProviderModel("up-batch-first", e.upstream.URL+"/first/v1")
	mustCreateProviderModel(t, e.store, first)
	second := newProviderModel("up-batch-second", e.upstream.URL+"/second/v1")
	mustCreateProviderModel(t, e.store, second)
	svc := mustCreateServiceModel(t, e.store, "down-batch")
	mustAddTarget(t, e.store, svc.ID, first.ID, 0)
	mustAddTarget(t, e.store, svc.ID, second.ID, 1)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)

	resp := postBatch(t, e, token, "/mock-provider/v1/batches", `{"input_file_id":"file-1"}`)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got := e.rec.Path(); got != "/first/v1/batches" {
		t.Fatalf("upstream path = %q, want /first/v1/batches", got)
	}

	if _, err := e.store.UpdateCredential(ctx(), first.CredentialID,
		map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable first credential: %v", err)
	}
	resp = postBatch(t, e, token, "/mock-provider/v1/batches", `{"input_file_id":"file-1"}`)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got := e.rec.Path(); got != "/second/v1/batches" {
		t.Fatalf("upstream path after credential skip = %q, want /second/v1/batches", got)
	}
}

func TestBatchProviderOnlyHonorsKeyAuthorization(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))
	// 无候选边、无密钥绑定的同 provider 上游行绝不能被全局扫描选中。
	orphan := newProviderModel("up-batch-orphan", e.upstream.URL+"/orphan/v1")
	mustCreateProviderModel(t, e.store, orphan)
	other := newProviderModel("up-batch-other", e.upstream.URL+"/other/v1")
	other.Provider = "other-provider"
	mustCreateProviderModel(t, e.store, other)
	svc := mustCreateServiceModel(t, e.store, "down-batch")
	mustAddTarget(t, e.store, svc.ID, other.ID, 0)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)

	resp := postBatch(t, e, token, "/mock-provider/v1/batches", `{"input_file_id":"file-1"}`)
	assertStatus(t, resp, http.StatusBadRequest)
	assertBatchErrorMessage(t, readBody(t, resp), "no available upstream model for this provider")
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

func TestBatchProviderOnlyDrillsIntoDownCandidate(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))
	m := newProviderModel("up-batch-nested", e.upstream.URL+"/nested/v1")
	mustCreateProviderModel(t, e.store, m)
	inner := mustCreateServiceModel(t, e.store, "down-batch-inner")
	mustAddTarget(t, e.store, inner.ID, m.ID, 0)
	outer := mustCreateServiceModel(t, e.store, "down-batch-outer")
	mustAddTarget(t, e.store, outer.ID, inner.ID, 0)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, outer.ID)

	resp := postBatch(t, e, token, "/mock-provider/v1/batches", `{"input_file_id":"file-1"}`)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got := e.rec.Path(); got != "/nested/v1/batches" {
		t.Fatalf("upstream path = %q, want /nested/v1/batches", got)
	}
}

func TestBatchProviderOnlyRejectsRoutingLoop(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))
	outer := mustCreateServiceModel(t, e.store, "down-batch-outer")
	inner := mustCreateServiceModel(t, e.store, "down-batch-inner")
	mustAddTarget(t, e.store, outer.ID, inner.ID, 0)
	mustAddTarget(t, e.store, inner.ID, outer.ID, 0)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, outer.ID)

	resp := postBatch(t, e, token, "/mock-provider/v1/batches", `{"input_file_id":"file-1"}`)
	assertStatus(t, resp, http.StatusBadRequest)
	assertBatchErrorMessage(t, readBody(t, resp), "routing loop detected")
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

func TestBatchProviderOnlyProtocolGuard(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))
	m := newProviderModel("up-batch-anthropic", e.upstream.URL+"/anthropic/v1")
	m.Protocols = []string{model.ModelTypeAnthropic}
	mustCreateProviderModel(t, e.store, m)
	svc := mustCreateServiceModel(t, e.store, "down-batch")
	mustAddTarget(t, e.store, svc.ID, m.ID, 0)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)

	resp := postBatch(t, e, token, "/mock-provider/v1/batches", `{"input_file_id":"file-1"}`)
	assertStatus(t, resp, http.StatusBadRequest)
	assertBatchErrorMessage(t, readBody(t, resp), "unsupported upstream protocol for batches")
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

func TestBatchListRoutes(t *testing.T) {
	for _, path := range []string{
		"/v1/batches?model=down-batch",
		"/batches?model=down-batch",
		"/mock-provider/v1/batches?model=down-batch",
	} {
		t.Run(path, func(t *testing.T) {
			e, token, capture := newBatchListEnv(t)
			resp := getBatch(t, e, token, path, "")
			assertStatus(t, resp, http.StatusOK)
			if out := readBody(t, resp); out != batchListReply {
				t.Fatalf("response must be byte-exact: got %s, want %s", out, batchListReply)
			}
			if got := batchRecMethod(e); got != http.MethodGet {
				t.Fatalf("upstream method = %q, want GET", got)
			}
			if got := e.rec.Path(); got != "/v1/batches" {
				t.Fatalf("upstream path = %q, want /v1/batches", got)
			}
			if got := capture.uri(); got != "/v1/batches" {
				t.Fatalf("upstream request uri = %q, want no trailing ?", got)
			}
			if got := capture.query(); got != "" {
				t.Fatalf("upstream query = %q, want empty", got)
			}
			if got := e.rec.RawBody(); len(got) != 0 {
				t.Fatalf("upstream body = %q, want empty", got)
			}
		})
	}
}

func TestBatchListQueryWhitelist(t *testing.T) {
	// 只有 after 与 limit 透传，model 与未知参数都只用于选路或直接丢弃。
	for _, tc := range []struct {
		name      string
		path      string
		wantQuery string
		wantAfter string
	}{
		{
			name:      "whitelist",
			path:      "/v1/batches?after=batch_1&limit=2&model=down-batch&foo=bar",
			wantQuery: "after=batch_1&limit=2",
			wantAfter: "batch_1",
		},
		{
			name:      "limit only",
			path:      "/v1/batches?model=down-batch&limit=2",
			wantQuery: "limit=2",
		},
		{
			name:      "after only",
			path:      "/v1/batches?model=down-batch&after=batch_1",
			wantQuery: "after=batch_1",
			wantAfter: "batch_1",
		},
		{
			name:      "after special characters",
			path:      "/v1/batches?after=batch+1%2Fnext&limit=2&model=down-batch",
			wantQuery: "after=batch+1%2Fnext&limit=2",
			wantAfter: "batch 1/next",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, token, capture := newBatchListEnv(t)
			resp := getBatch(t, e, token, tc.path, "")
			assertStatus(t, resp, http.StatusOK)
			if out := readBody(t, resp); out != batchListReply {
				t.Fatalf("response must be byte-exact: got %s, want %s", out, batchListReply)
			}
			if got := capture.query(); got != tc.wantQuery {
				t.Fatalf("upstream query = %q, want %q", got, tc.wantQuery)
			}
			if got := capture.afterValue(); got != tc.wantAfter {
				t.Fatalf("upstream after = %q, want %q", got, tc.wantAfter)
			}
			if got := batchRecMethod(e); got != http.MethodGet {
				t.Fatalf("upstream method = %q, want GET", got)
			}
			if got := e.rec.Path(); got != "/v1/batches" {
				t.Fatalf("upstream path = %q, want /v1/batches", got)
			}
		})
	}
}

func TestBatchListRejectsInvalidLimit(t *testing.T) {
	for _, query := range []string{
		"limit=0", "limit=-1", "limit=abc", "limit=", "limit=2&limit=3",
	} {
		t.Run(query, func(t *testing.T) {
			e, token, _ := newBatchListEnv(t)
			resp := getBatch(t, e, token, "/v1/batches?model=down-batch&"+query, "")
			assertStatus(t, resp, http.StatusBadRequest)
			assertBatchErrorMessage(t, readBody(t, resp), "invalid limit")
			if got := e.rec.Calls(); got != 0 {
				t.Fatalf("upstream calls = %d, want 0", got)
			}
		})
	}
}

func TestBatchListRejectsMalformedQuery(t *testing.T) {
	// url.ParseQuery 的解析错误必须显式拒绝，不得当成「无 limit」静默放行或只生效部分值。
	for _, query := range []string{"model=down-batch&limit=%ZZ", "model=down-batch&after=a;limit=2"} {
		t.Run(query, func(t *testing.T) {
			e, token, _ := newBatchListEnv(t)
			resp := getBatch(t, e, token, "/v1/batches?"+query, "")
			assertStatus(t, resp, http.StatusBadRequest)
			assertBatchErrorMessage(t, readBody(t, resp), "invalid limit")
			if got := e.rec.Calls(); got != 0 {
				t.Fatalf("upstream calls = %d, want 0", got)
			}
		})
	}
}

func TestBatchListNormalizesLimit(t *testing.T) {
	// 校验后的 limit 必须以规范化十进制下发，避免上游与网关解析口径不一致。
	for _, tc := range []struct {
		path      string
		wantQuery string
	}{
		{"/v1/batches?model=down-batch&limit=%2B2", "limit=2"},
		{"/v1/batches?model=down-batch&limit=007", "limit=7"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e, token, capture := newBatchListEnv(t)
			resp := getBatch(t, e, token, tc.path, "")
			assertStatus(t, resp, http.StatusOK)
			_ = readBody(t, resp)
			if got := capture.query(); got != tc.wantQuery {
				t.Fatalf("upstream query = %q, want %q", got, tc.wantQuery)
			}
		})
	}
}

func TestBatchListIgnoresClientBody(t *testing.T) {
	e, token, _ := newBatchListEnv(t)

	// 列表端点的 model 只来自 ?model=，客户端请求体既不用于选路也不转发。
	resp := getBatch(t, e, token, "/v1/batches", batchCreateBody)
	assertStatus(t, resp, http.StatusBadRequest)
	assertBatchErrorMessage(t, readBody(t, resp), "model or provider is required")
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}

	resp = getBatch(t, e, token, "/v1/batches?model=down-batch&limit=2", batchCreateBody)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got := e.rec.RawBody(); len(got) != 0 {
		t.Fatalf("upstream body = %q, want empty", got)
	}
}

const batchRetrieveReply = `{"id":"batch_1","status":"in_progress"}`

const batchCancelReply = `{"id":"batch_1","status":"cancelling"}`

// batchPathCapture 记录上游实收的请求目标与解码路径：RequestURI 保留出站时的转义
// 路径与 query，能证明 batch_id 在线路上仍是单段且没有透传 ?model=；
// r.URL.Path 会把 %2F 还原成斜杠，只用于排除注入出的 /v1/admin 一类路径。
type batchPathCapture struct {
	mu         sync.Mutex
	requestURI string
	path       string
}

func (c *batchPathCapture) respond(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.requestURI = r.RequestURI
		c.path = r.URL.Path
		c.mu.Unlock()
		respondConstantJSON(http.StatusOK, body)(w, r)
	}
}

func (c *batchPathCapture) uri() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requestURI
}

func (c *batchPathCapture) decodedPath() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.path
}

// newBatchPathEnv 复用创建入口夹具，并额外记录上游实收的请求目标。
func newBatchPathEnv(t *testing.T, body string) (*env, string, *batchPathCapture) {
	t.Helper()
	capture := &batchPathCapture{}
	e, token := newBatchIngressEnv(t, capture.respond(body))
	return e, token, capture
}

// batchRequest 向被测网关发出任意方法的批处理请求；body 为空时不携带请求体。
func batchRequest(t *testing.T, e *env, token, method, path, body string) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, e.server.URL+path, rd)
	if err != nil {
		t.Fatalf("build batch request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do batch request: %v", err)
	}
	return resp
}

func TestBatchRetrieveRoutes(t *testing.T) {
	for _, tc := range []struct {
		method string
		path   string
		want   string
		reply  string
	}{
		{http.MethodGet, "/v1/batches/batch_1?model=down-batch", "/v1/batches/batch_1", batchRetrieveReply},
		{http.MethodGet, "/batches/batch_1?model=down-batch", "/v1/batches/batch_1", batchRetrieveReply},
		{http.MethodGet, "/mock-provider/v1/batches/batch_1?model=down-batch", "/v1/batches/batch_1", batchRetrieveReply},
		{http.MethodPost, "/v1/batches/batch_1/cancel?model=down-batch", "/v1/batches/batch_1/cancel", batchCancelReply},
		{http.MethodPost, "/batches/batch_1/cancel?model=down-batch", "/v1/batches/batch_1/cancel", batchCancelReply},
		{http.MethodPost, "/mock-provider/v1/batches/batch_1/cancel?model=down-batch", "/v1/batches/batch_1/cancel", batchCancelReply},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e, token, capture := newBatchPathEnv(t, tc.reply)
			resp := batchRequest(t, e, token, tc.method, tc.path, "")
			assertStatus(t, resp, http.StatusOK)
			if out := readBody(t, resp); out != tc.reply {
				t.Fatalf("response must be byte-exact: got %s, want %s", out, tc.reply)
			}
			if got := batchRecMethod(e); got != tc.method {
				t.Fatalf("upstream method = %q, want %s", got, tc.method)
			}
			if got := e.rec.Path(); got != tc.want {
				t.Fatalf("upstream path = %q, want %q", got, tc.want)
			}
			if got := capture.uri(); got != tc.want {
				t.Fatalf("upstream request uri = %q, want %q", got, tc.want)
			}
			if got := e.rec.RawBody(); len(got) != 0 {
				t.Fatalf("upstream body = %q, want empty", got)
			}
		})
	}
}

func TestBatchCancelIgnoresBody(t *testing.T) {
	// 取消端点恒以 nil body 出站，客户端请求体既不读取也不用于选路。
	e, token, _ := newBatchPathEnv(t, batchCancelReply)
	resp := batchRequest(t, e, token, http.MethodPost,
		"/v1/batches/batch_1/cancel?model=down-batch", batchCreateBody)
	assertStatus(t, resp, http.StatusOK)
	if out := readBody(t, resp); out != batchCancelReply {
		t.Fatalf("response must be byte-exact: got %s, want %s", out, batchCancelReply)
	}
	if got := e.rec.RawBody(); len(got) != 0 {
		t.Fatalf("upstream body = %q, want empty", got)
	}
	if got := e.rec.Header("Content-Type"); got != "" {
		t.Fatalf("upstream Content-Type = %q, want empty", got)
	}
	if got := e.rec.Path(); got != "/v1/batches/batch_1/cancel" {
		t.Fatalf("upstream path = %q, want /v1/batches/batch_1/cancel", got)
	}
}

func TestBatchRetrieveEscapesBatchID(t *testing.T) {
	// 路径段经 ServeMux 解码成 batch_id，出站前必须重新转义为单段；
	// 否则 %2F 与 .. 会让上游收到 /v1/admin 一类的多段路径。
	for _, tc := range []struct {
		name    string
		segment string
		id      string
	}{
		{"encoded slash and dot segments", "batch_1%2F..%2Fadmin", "batch_1/../admin"},
		{"dotdot", "%2e%2e", ".."},
		{"lowercase encoded slash", "batch_1%2fadmin", "batch_1/admin"},
	} {
		for _, cancel := range []bool{false, true} {
			name := tc.name
			method, suffix, reply := http.MethodGet, "", batchRetrieveReply
			if cancel {
				name += "/cancel"
				method, suffix, reply = http.MethodPost, "/cancel", batchCancelReply
			}
			t.Run(name, func(t *testing.T) {
				e, token, capture := newBatchPathEnv(t, reply)
				path := "/v1/batches/" + tc.segment + suffix + "?model=down-batch"
				resp := batchRequest(t, e, token, method, path, "")
				assertStatus(t, resp, http.StatusOK)
				if out := readBody(t, resp); out != reply {
					t.Fatalf("response must be byte-exact: got %s, want %s", out, reply)
				}
				want := "/v1/batches/" + url.PathEscape(tc.id) + suffix
				if got := capture.uri(); got != want {
					t.Fatalf("upstream request uri = %q, want %q", got, want)
				}
				if got := capture.decodedPath(); strings.Contains(got, "/v1/admin") {
					t.Fatalf("upstream path = %q, must not contain /v1/admin", got)
				}
				if got := batchRecMethod(e); got != method {
					t.Fatalf("upstream method = %q, want %s", got, method)
				}
			})
		}
	}
}

func TestBatchRetrieveRequiresRouteInfo(t *testing.T) {
	// 无本地批次状态，查询与取消都必须重带 ?model= 或 provider 路径段。
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/batches/batch_1"},
		{http.MethodPost, "/v1/batches/batch_1/cancel"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e, token, _ := newBatchPathEnv(t, batchRetrieveReply)
			resp := batchRequest(t, e, token, tc.method, tc.path, "")
			assertStatus(t, resp, http.StatusBadRequest)
			assertBatchErrorMessage(t, readBody(t, resp), "model or provider is required")
			if got := e.rec.Calls(); got != 0 {
				t.Fatalf("upstream calls = %d, want 0", got)
			}
		})
	}
}

// batchUpdateUpstreamModel 改写夹具创建的上游模型行，供出站加固用例配置 URL 与自定义头。
func batchUpdateUpstreamModel(t *testing.T, e *env, fields map[string]any) {
	t.Helper()
	rows, err := e.store.ListProviderModels(ctx())
	if err != nil {
		t.Fatalf("list provider models: %v", err)
	}
	for i := range rows {
		if rows[i].ModelID != "up-batch" {
			continue
		}
		if _, err := e.store.UpdateProviderModel(ctx(), rows[i].ID, fields); err != nil {
			t.Fatalf("update up-batch provider model: %v", err)
		}
		return
	}
	t.Fatal("up-batch provider model not found")
}

// batchRespondWith 返回按指定状态码、Content-Type 与响应体应答的 mock 上游处理器。
func batchRespondWith(status int, contentType, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// batchJSONEqual 按 JSON 语义比较两段字节；UseNumber 解码避免断言侧的大整数丢精度。
func batchJSONEqual(t *testing.T, got, want []byte) {
	t.Helper()
	decode := func(b []byte) any {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("decode json %q: %v", b, err)
		}
		return v
	}
	if !reflect.DeepEqual(decode(got), decode(want)) {
		t.Fatalf("upstream body = %s, want JSON-equivalent %s", got, want)
	}
}

func TestBatchUpstreamErrorPassthrough(t *testing.T) {
	// 上游 4xx/5xx、非 JSON 文本与空响应体必须逐字透传状态码、Content-Type 与 body，
	// 网关不得套统一错误体（设计 §6.5、§6.6）。
	for _, tc := range []struct {
		name        string
		status      int
		contentType string
		body        string
	}{
		{
			name:        "429 non-json text",
			status:      http.StatusTooManyRequests,
			contentType: "text/plain; charset=utf-8",
			body:        "rate limited, retry later",
		},
		{
			name:        "429 upstream error body",
			status:      http.StatusTooManyRequests,
			contentType: "application/json",
			body:        `{"error":{"message":"slow down","type":"rate_limit_error"}}`,
		},
		{
			name:        "500 json error body",
			status:      http.StatusInternalServerError,
			contentType: "application/json",
			body:        `{"error":{"message":"upstream exploded","type":"server_error","code":500}}`,
		},
		{
			name:   "503 empty body",
			status: http.StatusServiceUnavailable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, token := newBatchIngressEnv(t, batchRespondWith(tc.status, tc.contentType, tc.body))
			resp := postBatch(t, e, token, "/v1/batches", batchCreateBody)
			assertStatus(t, resp, tc.status)
			if got := resp.Header.Get("Content-Type"); got != tc.contentType {
				t.Fatalf("response Content-Type = %q, want %q", got, tc.contentType)
			}
			out := readBody(t, resp)
			if out != tc.body {
				t.Fatalf("response must be byte-exact: got %s, want %s", out, tc.body)
			}
			if strings.Contains(out, `"type":"error"`) {
				t.Fatalf("response must not be an httpx error body: %s", out)
			}
			if got := e.rec.Calls(); got != 1 {
				t.Fatalf("upstream calls = %d, want 1", got)
			}
		})
	}
}

func TestBatchSSRFBlocked(t *testing.T) {
	// 永久拒绝集（link-local / 云元数据）在任何 SSRF 配置下都必须在拨号前被拦下；
	// TestMain 已放行私网/回环，127.0.0.1:1 只会是连接失败，不能作为拦截证据。
	e, token := newBatchIngressEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))
	batchUpdateUpstreamModel(t, e, map[string]any{"url": "http://169.254.169.254/v1"})
	for _, tc := range []struct {
		name, method, path, body string
	}{
		{"create", http.MethodPost, "/v1/batches", batchCreateBody},
		{"list", http.MethodGet, "/v1/batches?model=down-batch", ""},
		{"retrieve", http.MethodGet, "/v1/batches/batch_1?model=down-batch", ""},
		{"cancel", http.MethodPost, "/v1/batches/batch_1/cancel?model=down-batch", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := batchRequest(t, e, token, tc.method, tc.path, tc.body)
			assertStatus(t, resp, http.StatusBadGateway)
			assertBatchErrorMessage(t, readBody(t, resp), "failed to connect to LLM backend")
			if got := e.rec.Calls(); got != 0 {
				t.Fatalf("upstream calls = %d, want 0 (SSRF must block before dial)", got)
			}
		})
	}
}

func TestBatchCustomHeadersApplied(t *testing.T) {
	e, token := newBatchIngressEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))
	batchUpdateUpstreamModel(t, e, map[string]any{"custom_http_headers": `{"X-Trace":"v1"}`})

	// 入站请求头一律不转发：客户端 token 与 X-Trace 的客户端取值都不能进入出站头。
	req, err := http.NewRequest(http.MethodPost, e.server.URL+"/v1/batches", strings.NewReader(batchCreateBody))
	if err != nil {
		t.Fatalf("build batch request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Trace", "client-value")
	req.Header.Set("X-Client-Only", "do-not-forward")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do batch request: %v", err)
	}
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got := e.rec.Header("X-Trace"); got != "v1" {
		t.Fatalf("upstream X-Trace = %q, want v1", got)
	}
	if got := e.rec.Header("Authorization"); got != "Bearer upstream-secret" {
		t.Fatalf("upstream Authorization = %q, want Bearer upstream-secret", got)
	}
	if got := e.rec.Header("X-Client-Only"); got != "" {
		t.Fatalf("upstream X-Client-Only = %q, want empty (inbound headers not forwarded)", got)
	}
}

func TestBatchCreatePreservesBigIntegerLiteral(t *testing.T) {
	// 大整数 ID 必须逐字转发，不得被 float64 重编码成 9007199254740992。
	e, token := newBatchIngressEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))
	resp := postBatch(t, e, token, "/v1/batches",
		`{"model":"down-batch","metadata":{"id":9007199254740993}}`)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	raw := string(e.rec.RawBody())
	if !strings.Contains(raw, `"id":9007199254740993`) || strings.Contains(raw, "9007199254740992") {
		t.Fatalf("upstream body = %s, want original big integer literal", raw)
	}
}

func TestBatchCreateBodyLimits(t *testing.T) {
	e, token := newBatchIngressEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))

	resp := postBatch(t, e, token, "/v1/batches", `{"model":"down-batch",`)
	assertStatus(t, resp, http.StatusBadRequest)
	assertBatchErrorMessage(t, readBody(t, resp), "invalid json body")
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}

	// 原始出站 body 必须保留数字字面量：不得经 float64 重编码丢精度，
	// 也不得把合法 JSON 数字 1e400 误判为非法请求体。
	const body = `{"model":"down-batch","input_file_id":"file-1","unknown_field":{"a":[1,true,null]},"metadata":{"big":9007199254740993,"huge":123456789012345678901234567890,"overflow":1e400},"custom_llm_provider":"mock-provider"}`
	const wantBody = `{"input_file_id":"file-1","unknown_field":{"a":[1,true,null]},"metadata":{"big":9007199254740993,"huge":123456789012345678901234567890,"overflow":1e400}}`
	resp = postBatch(t, e, token, "/v1/batches", body)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	raw := e.rec.RawBody()
	for _, literal := range []string{
		`"big":9007199254740993`,
		`"huge":123456789012345678901234567890`,
		`"overflow":1e400`,
	} {
		if !strings.Contains(string(raw), literal) {
			t.Fatalf("upstream body = %s, want original numeric literal %s", raw, literal)
		}
	}
	batchJSONEqual(t, raw, []byte(wantBody))
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

func TestBatchNoLocalState(t *testing.T) {
	// 创建后仅凭批次 ID（不带 ?model= / provider 路径段）查询必须 400：
	// 鉴权头仍要带，否则在选路前就先 401；批次 ID 不编码状态、不落本地表。
	e, token := newBatchIngressEnv(t, respondConstantJSON(http.StatusOK, batchCreateReply))
	resp := postBatch(t, e, token, "/v1/batches", batchCreateBody)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls after create = %d, want 1", got)
	}

	resp = getBatch(t, e, token, "/v1/batches/batch_1", "")
	assertStatus(t, resp, http.StatusBadRequest)
	assertBatchErrorMessage(t, readBody(t, resp), "model or provider is required")
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls after stateless retrieve = %d, want 1", got)
	}
}
