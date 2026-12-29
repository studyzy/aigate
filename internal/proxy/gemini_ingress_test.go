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

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"aigate/internal/model"
)

func gemGet(t *testing.T, e *env, path string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, e.server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestGeminiModelsListAndGetEndpoints(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m1 := newProviderModel("gemini-2.5-flash", e.upstream.URL+"/v1beta")
	m1.Protocols = []string{model.ModelTypeGemini}
	m1 = mustCreateProviderModel(t, e.store, m1)

	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	svc := mustCreateServiceModel(t, e.store, "custom/gem-model")
	mustAddTarget(t, e.store, svc.ID, m1.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)

	resp := gemGet(t, e, "/v1beta/models", map[string]string{"x-goog-api-key": token})
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	var list map[string]any
	_ = json.Unmarshal([]byte(body), &list)
	models := list["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("列表应只返回绑定的 1 个模型: %s", body)
	}
	if models[0].(map[string]any)["name"] != "models/custom/gem-model" {
		t.Fatalf("name = %v", models[0])
	}

	resp2 := gemGet(t, e, "/v1beta/models/custom/gem-model", map[string]string{"x-goog-api-key": token})
	b2 := readAll(t, resp2)
	if resp2.StatusCode != http.StatusOK || !strings.Contains(b2, "models/custom/gem-model") {
		t.Fatalf("详情失败: status=%d body=%s", resp2.StatusCode, b2)
	}

	resp3 := gemGet(t, e, "/v1beta/models/nonexistent-model", map[string]string{"x-goog-api-key": token})
	b3 := readAll(t, resp3)
	if resp3.StatusCode != http.StatusNotFound {
		t.Fatalf("未知模型应 404: %d %s", resp3.StatusCode, b3)
	}
	assertGeminiErrorShape(t, resp3.Header.Get("Content-Type"), b3, http.StatusNotFound)

	resp4 := gemGet(t, e, "/v1beta/models?key="+token, nil)
	b4 := readAll(t, resp4)
	if resp4.StatusCode != http.StatusUnauthorized {
		t.Fatalf("query key 不应作为凭据: %d %s", resp4.StatusCode, b4)
	}
	assertGeminiErrorShape(t, resp4.Header.Get("Content-Type"), b4, http.StatusUnauthorized)
}

func assertGeminiErrorShape(t *testing.T, contentType, body string, wantStatus int) {
	t.Helper()
	if !strings.Contains(contentType, "application/json") {
		t.Fatalf("Content-Type 非 JSON: %s", contentType)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(body), &obj); err != nil {
		t.Fatalf("错误体非 JSON: %s", body)
	}
	errObj, ok := obj["error"].(map[string]any)
	if !ok {
		t.Fatalf("缺 error 对象: %s", body)
	}
	if _, hasType := errObj["type"]; hasType {
		t.Fatalf("错误体混入 OpenAI error.type: %s", body)
	}
	if _, ok := errObj["status"].(string); !ok {
		t.Fatalf("缺 error.status 字符串: %s", body)
	}
	if code, ok := errObj["code"].(float64); !ok || int(code) != wantStatus {
		t.Fatalf("error.code=%v want %d", errObj["code"], wantStatus)
	}
	if msg, ok := errObj["message"].(string); !ok || msg == "" {
		t.Fatalf("缺 error.message: %s", body)
	}
}

func TestGeminiModelsAuthAndVisibility(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))

	chatUp := mustCreateProviderModel(t, e.store, newProviderModel("chat-up", e.upstream.URL+"/v1"))
	embModel := newProviderModel("emb-up", e.upstream.URL+"/v1")
	embModel.Protocols = []string{model.ModelTypeEmbeddings}
	embUp := mustCreateProviderModel(t, e.store, embModel)

	visibleSvc := mustCreateServiceModel(t, e.store, "visible-chat")
	mustAddTarget(t, e.store, visibleSvc.ID, chatUp.ID, 0)
	embSvc := mustCreateServiceModel(t, e.store, "emb-only")
	mustAddTarget(t, e.store, embSvc.ID, embUp.ID, 0)
	unboundSvc := mustCreateServiceModel(t, e.store, "unbound-chat")
	mustAddTarget(t, e.store, unboundSvc.ID, chatUp.ID, 0)

	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, visibleSvc.ID, embSvc.ID)

	// Bearer 兜底鉴权可用，且列表只含绑定内的 chat 族模型（排除纯嵌入与未绑定模型）。
	resp := gemGet(t, e, "/v1beta/models", map[string]string{"Authorization": "Bearer " + token})
	raw := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Bearer 列表状态 = %d, body=%s", resp.StatusCode, raw)
	}
	var list struct {
		Models []struct {
			Name                       string   `json:"name"`
			DisplayName                string   `json:"displayName"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatalf("解析列表失败: %v body=%s", err, raw)
	}
	if len(list.Models) != 1 || list.Models[0].Name != "models/visible-chat" || list.Models[0].DisplayName != "visible-chat" {
		t.Fatalf("可见模型过滤不符: %s", raw)
	}
	methods := strings.Join(list.Models[0].SupportedGenerationMethods, ",")
	if methods != "generateContent,streamGenerateContent" {
		t.Fatalf("supportedGenerationMethods = %q", methods)
	}

	// x-goog-api-key 优先于 Authorization Bearer。
	resp = gemGet(t, e, "/v1beta/models", map[string]string{
		"x-goog-api-key": token,
		"Authorization":  "Bearer invalid-bearer",
	})
	raw = readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("x-goog-api-key 优先级校验失败: %d %s", resp.StatusCode, raw)
	}

	// 详情支持带 models/ 前缀与 URL 多级路径，并过滤越权/非 chat 模型。
	for _, path := range []string{"/v1beta/models/models/visible-chat", "/v1beta/models/visible-chat"} {
		resp = gemGet(t, e, path, map[string]string{"Authorization": "Bearer " + token})
		raw = readAll(t, resp)
		if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"name":"models/visible-chat"`) {
			t.Fatalf("详情 %s 失败: %d %s", path, resp.StatusCode, raw)
		}
	}
	for _, name := range []string{"emb-only", "unbound-chat"} {
		resp = gemGet(t, e, "/v1beta/models/"+name, map[string]string{"x-goog-api-key": token})
		raw = readAll(t, resp)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("不可见模型 %s 应 404: %d %s", name, resp.StatusCode, raw)
		}
		assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), raw, http.StatusNotFound)
		assertGeminiErrorStatus(t, raw, "NOT_FOUND")
	}

	// 缺失凭据与无效凭据均返回 Gemini 401 信封。
	for _, headers := range []map[string]string{nil, {"Authorization": "Bearer bad-token"}} {
		resp = gemGet(t, e, "/v1beta/models", headers)
		raw = readAll(t, resp)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("无效鉴权应 401: %d %s", resp.StatusCode, raw)
		}
		assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), raw, http.StatusUnauthorized)
		assertGeminiErrorStatus(t, raw, "UNAUTHENTICATED")
	}
}

func assertGeminiErrorStatus(t *testing.T, body, want string) {
	t.Helper()
	var obj struct {
		Error struct {
			Status string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &obj); err != nil {
		t.Fatalf("错误体非 JSON: %s", body)
	}
	if obj.Error.Status != want {
		t.Fatalf("error.status = %q, want %q, body=%s", obj.Error.Status, want, body)
	}
}
