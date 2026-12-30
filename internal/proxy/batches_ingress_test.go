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

// 本文件钉住批处理创建入口 POST /v1/batches 及其两套别名：鉴权、上游选择、协议守卫、
// 请求体删键、出站头与响应逐字透传。后续三个端点复用这里的夹具与辅助函数。

import (
	"net/http"
	"strings"
	"testing"

	"aigate/internal/model"
)

const batchCreateReply = `{"id":"batch_1","status":"validating"}`

const batchCreateBody = `{"model":"down-batch","input_file_id":"file-1","endpoint":"/v1/chat/completions","completion_window":"24h","metadata":{"k":"v"}}`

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
