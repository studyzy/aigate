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
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/ratelimit"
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
	t.Parallel()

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
	t.Parallel()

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

// TestGeminiModelsAliases 覆盖 Gemini 模型列表与详情对下游模型别名的展开、归一化匹配与可见性隔离。
func TestGeminiModelsAliases(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	chatUp := mustCreateProviderModel(t, e.store, newProviderModel("alias-chat-up", e.upstream.URL+"/v1"))
	embPM := newProviderModel("alias-emb-up", e.upstream.URL+"/v1")
	embPM.Protocols = []string{model.ModelTypeEmbeddings}
	embUp := mustCreateProviderModel(t, e.store, embPM)

	// 直接经 CreateServiceModel 写入含首尾空格的别名，验证存储规范化 trim 且保留大小写与 '/' 原文。
	svc := &model.AIModel{
		Name:                "custom/gem-alias-model",
		Aliases:             model.EncodeServiceModelAliases([]string{" alias-gem ", "Legacy/Alias"}),
		Enabled:             true,
		RoutingStrategy:     "decision",
		RoutingStrategyArgs: "{}",
	}
	if err := e.store.CreateServiceModel(ctx(), svc); err != nil {
		t.Fatalf("create service model with aliases: %v", err)
	}
	mustAddTarget(t, e.store, svc.ID, chatUp.ID, 0)

	embSvc := mustCreateServiceModel(t, e.store, "alias-emb-only")
	mustAddTarget(t, e.store, embSvc.ID, embUp.ID, 0)
	mustSetServiceModelAliases(t, e, embSvc.ID, "emb-alias")

	unboundSvc := mustCreateServiceModel(t, e.store, "alias-unbound-chat")
	mustAddTarget(t, e.store, unboundSvc.ID, chatUp.ID, 0)
	mustSetServiceModelAliases(t, e, unboundSvc.ID, "unbound-alias")

	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID, embSvc.ID)

	// 另一把未绑定 svc 的密钥与一把仅绑定 unboundSvc 的密钥，用于校验别名可见性隔离。
	_, otherToken := mustCreateKey(t, e.store, e.user.ID, 0)

	type entry struct {
		Name                       string   `json:"name"`
		DisplayName                string   `json:"displayName"`
		SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
	}
	listByName := func(tok string) map[string]entry {
		t.Helper()
		resp := gemGet(t, e, "/v1beta/models", map[string]string{"x-goog-api-key": tok})
		raw := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("列表状态 = %d, body=%s", resp.StatusCode, raw)
		}
		var out struct {
			Models []entry `json:"models"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("解析列表失败: %v body=%s", err, raw)
		}
		byName := make(map[string]entry, len(out.Models))
		for _, m := range out.Models {
			if _, dup := byName[m.Name]; dup {
				t.Fatalf("列表出现重复 name %q: %s", m.Name, raw)
			}
			byName[m.Name] = m
		}
		return byName
	}

	got := listByName(token)
	canon, ok := got["models/custom/gem-alias-model"]
	if !ok {
		t.Fatalf("列表缺少规范名项: %+v", got)
	}
	for _, wantName := range []string{"alias-gem", "Legacy/Alias"} {
		ent, ok := got["models/"+wantName]
		if !ok {
			t.Fatalf("列表缺少别名项 models/%s: %+v", wantName, got)
		}
		if ent.DisplayName != wantName {
			t.Fatalf("别名 displayName = %q, want %q", ent.DisplayName, wantName)
		}
		if strings.Join(ent.SupportedGenerationMethods, ",") != strings.Join(canon.SupportedGenerationMethods, ",") ||
			strings.Join(ent.SupportedGenerationMethods, ",") != "generateContent,streamGenerateContent" {
			t.Fatalf("别名 supportedGenerationMethods = %v, want 与规范名一致", ent.SupportedGenerationMethods)
		}
	}
	for _, absent := range []string{"models/emb-only", "models/alias-emb-only", "models/emb-alias", "models/alias-unbound-chat", "models/unbound-alias"} {
		if _, ok := got[absent]; ok {
			t.Fatalf("列表不应包含 %s: %+v", absent, got)
		}
	}

	// 详情命中别名：返回列表中同一别名原文条目；支持 models/ 前缀与归一化（大小写、'/' 与 '-'）匹配。
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/v1beta/models/alias-gem", "models/alias-gem"},
		{"/v1beta/models/models/alias-gem", "models/alias-gem"},
		{"/v1beta/models/ALIAS-GEM", "models/alias-gem"},
		{"/v1beta/models/Legacy/Alias", "models/Legacy/Alias"},
		{"/v1beta/models/legacy-alias", "models/Legacy/Alias"},
		{"/v1beta/models/custom/gem-alias-model", "models/custom/gem-alias-model"},
	} {
		resp := gemGet(t, e, tc.path, map[string]string{"x-goog-api-key": token})
		raw := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("详情 %s 状态 = %d, body=%s", tc.path, resp.StatusCode, raw)
		}
		var ent entry
		if err := json.Unmarshal([]byte(raw), &ent); err != nil {
			t.Fatalf("详情非 JSON: %v body=%s", err, raw)
		}
		if ent.Name != tc.want || ent.DisplayName != strings.TrimPrefix(tc.want, "models/") {
			t.Fatalf("详情 %s name/displayName = %q/%q, want %q", tc.path, ent.Name, ent.DisplayName, tc.want)
		}
		if strings.Join(ent.SupportedGenerationMethods, ",") != "generateContent,streamGenerateContent" {
			t.Fatalf("详情 %s supportedGenerationMethods = %v", tc.path, ent.SupportedGenerationMethods)
		}
	}

	// 非 chat 族模型的别名与未绑定模型的别名均不可见，返回 Gemini 404。
	for _, name := range []string{"emb-alias", "unbound-alias"} {
		resp := gemGet(t, e, "/v1beta/models/"+name, map[string]string{"x-goog-api-key": token})
		raw := readAll(t, resp)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("不可见别名 %s 应 404: %d %s", name, resp.StatusCode, raw)
		}
		assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), raw, http.StatusNotFound)
		assertGeminiErrorStatus(t, raw, "NOT_FOUND")
	}

	// 未绑定该模型的密钥：列表不含其规范名与别名，详情访问别名返回 404。
	otherList := listByName(otherToken)
	for _, absent := range []string{"models/custom/gem-alias-model", "models/alias-gem", "models/Legacy/Alias"} {
		if _, ok := otherList[absent]; ok {
			t.Fatalf("未绑定密钥列表不应包含 %s: %+v", absent, otherList)
		}
	}
	respOther := gemGet(t, e, "/v1beta/models/alias-gem", map[string]string{"x-goog-api-key": otherToken})
	rawOther := readAll(t, respOther)
	if respOther.StatusCode != http.StatusNotFound {
		t.Fatalf("未绑定密钥访问别名应 404: %d %s", respOther.StatusCode, rawOther)
	}
	assertGeminiErrorShape(t, respOther.Header.Get("Content-Type"), rawOther, http.StatusNotFound)
	assertGeminiErrorStatus(t, rawOther, "NOT_FOUND")

	// 仅绑定另一模型的密钥可正常看到自己的别名，且仍看不到第一把密钥专属的别名。
	key3, token3 := mustCreateKey(t, e.store, e.user.ID, 0)
	mustBindServiceModels(t, e.store, key3.ID, unboundSvc.ID)
	if _, ok := listByName(token3)["models/unbound-alias"]; !ok {
		t.Fatalf("绑定 unboundSvc 的密钥列表应含 models/unbound-alias")
	}
	respU := gemGet(t, e, "/v1beta/models/unbound-alias", map[string]string{"x-goog-api-key": token3})
	rawU := readAll(t, respU)
	if respU.StatusCode != http.StatusOK || !strings.Contains(rawU, `"name":"models/unbound-alias"`) {
		t.Fatalf("绑定 unboundSvc 的密钥访问别名详情失败: %d %s", respU.StatusCode, rawU)
	}
}

func gemPost(t *testing.T, e *env, path, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func mustMarshalMapP(t *testing.T, m map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func gemSimpleReqBody() string {
	return `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
}

func assertGemTextAndUsage(t *testing.T, raw string, wantText string, wantPrompt, wantCompletion float64) {
	t.Helper()
	var g map[string]any
	if err := json.Unmarshal([]byte(raw), &g); err != nil {
		t.Fatalf("响应非 JSON: %v body=%s", err, raw)
	}
	cands, ok := g["candidates"].([]any)
	if !ok || len(cands) == 0 {
		t.Fatalf("缺 candidates: %s", raw)
	}
	c0 := cands[0].(map[string]any)
	parts := c0["content"].(map[string]any)["parts"].([]any)
	if len(parts) == 0 || parts[0].(map[string]any)["text"] != wantText {
		t.Fatalf("候选文本不符: %s", raw)
	}
	if c0["finishReason"] != "STOP" {
		t.Fatalf("finishReason 应为 STOP: %s", raw)
	}
	um := g["usageMetadata"].(map[string]any)
	if um["promptTokenCount"].(float64) != wantPrompt || um["candidatesTokenCount"].(float64) != wantCompletion {
		t.Fatalf("usageMetadata 不符: %v", um)
	}
}

func TestGeminiIngressBridgeOpenAINonStream(t *testing.T) {
	t.Parallel()

	reply := mustMarshalMapP(t, map[string]any{
		"id": "chatcmpl-9", "object": "chat.completion", "model": "up-model",
		"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "bridge ok"}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 7, "completion_tokens": 4, "total_tokens": 11},
	})
	var gotPath, gotAuth string
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
	})
	m := mustCreateProviderModel(t, e.store, newProviderModel("up-model", e.upstream.URL+"/v1"))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)

	body := string(mustMarshalMapP(t, map[string]any{
		"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "sys"}}},
		"generationConfig":  map[string]any{"maxOutputTokens": 64},
		"contents":          []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello bridge"}}}},
	}))
	resp := gemPost(t, e, "/v1beta/models/"+m.ModelID+":generateContent", body, map[string]string{"x-goog-api-key": token})
	out := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, out)
	}
	if gotPath != "/v1/chat/completions" || gotAuth != "Bearer "+testUpstreamSecret {
		t.Fatalf("上游 path=%s auth=%s", gotPath, gotAuth)
	}
	up := e.rec.Body()
	if up["model"] != "up-model" {
		t.Fatalf("上游 model 应为上游 model_id: %v", up["model"])
	}
	if up["stream"] != false {
		t.Fatalf("非流式桥接上游 stream 应为 false: %v", up["stream"])
	}
	assertGemTextAndUsage(t, out, "bridge ok", 7, 4)
}

func TestGeminiIngressBridgeOpenAIProtoInt64Schema(t *testing.T) {
	t.Parallel()

	reply := mustMarshalMapP(t, map[string]any{
		"id": "chatcmpl-int", "object": "chat.completion", "model": "up-model",
		"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7},
	})
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
	})
	m := mustCreateProviderModel(t, e.store, newProviderModel("up-model", e.upstream.URL+"/v1"))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)

	body := string(mustMarshalMapP(t, map[string]any{
		"tools": []any{map[string]any{"functionDeclarations": []any{
			map[string]any{
				"name": "update_steps",
				"parameters": map[string]any{
					"type":          "OBJECT",
					"minProperties": "1",
					"properties": map[string]any{
						"steps": map[string]any{
							"type": "ARRAY", "maxItems": "12", "minItems": "1",
							"items": map[string]any{
								"type": "OBJECT",
								"properties": map[string]any{
									"title": map[string]any{"type": "STRING", "maxLength": "80", "minLength": "1"},
									"tag":   map[string]any{"type": "STRING", "enum": []any{"12"}},
								},
							},
						},
					},
				},
			},
			map[string]any{
				"name": "raw_json_schema_tool",
				"parametersJsonSchema": map[string]any{
					"type": "object", "maxProperties": 4,
					"properties": map[string]any{"q": map[string]any{"type": "string"}},
				},
			},
		}}},
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "plan"}}}},
	}))
	resp := gemPost(t, e, "/v1beta/models/"+m.ModelID+":generateContent", body, map[string]string{"x-goog-api-key": token})
	out := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, out)
	}

	up := e.rec.Body()
	tools := up["tools"].([]any)
	fn0 := tools[0].(map[string]any)["function"].(map[string]any)
	params := fn0["parameters"].(map[string]any)
	steps := params["properties"].(map[string]any)["steps"].(map[string]any)
	if steps["maxItems"] != float64(12) || steps["minItems"] != float64(1) || params["minProperties"] != float64(1) {
		t.Fatalf("Gemini parameters int64 字符串应归一化为 JSON 整数: steps=%v root=%v", steps["maxItems"], params["minProperties"])
	}
	itemProps := steps["items"].(map[string]any)["properties"].(map[string]any)
	title := itemProps["title"].(map[string]any)
	if title["maxLength"] != float64(80) || title["minLength"] != float64(1) {
		t.Fatalf("嵌套 items 的字符串长度限制应归一化为整数: %v", title)
	}
	tagEnum := itemProps["tag"].(map[string]any)["enum"].([]any)
	if tagEnum[0] != "12" {
		t.Fatalf("enum 中的字符串值不得被改写: %v", tagEnum)
	}
	fn1 := tools[1].(map[string]any)["function"].(map[string]any)
	if fn1["parameters"].(map[string]any)["maxProperties"] != float64(4) {
		t.Fatalf("parametersJsonSchema 应保持原样: %v", fn1["parameters"])
	}
}

func TestGeminiIngressBridgeAntigravityMultiTurnTools(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var reqs []map[string]any
	var e *env
	// startUpstream 在调用 respond 前已由 e.rec.record 消费 r.Body，这里须读 e.rec.RawBody()。
	e = newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		raw := e.rec.RawBody()
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		reqs = append(reqs, m)
		callIdx := len(reqs)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if callIdx == 1 {
			argsB, _ := json.Marshal(map[string]any{"city": "BJ"})
			_, _ = w.Write(mustMarshalMapP(t, map[string]any{
				"id": "c-r1", "object": "chat.completion",
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{
					"role": "assistant", "content": "",
					"tool_calls": []any{map[string]any{"id": "call_w1", "type": "function", "function": map[string]any{"name": "get_weather", "arguments": string(argsB)}}},
				}, "finish_reason": "tool_calls"}},
				"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
			}))
			return
		}
		_, _ = w.Write(mustMarshalMapP(t, map[string]any{
			"id": "c-r2", "object": "chat.completion",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "Sunny 20C"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 15, "completion_tokens": 5, "total_tokens": 20},
		}))
	})
	m := mustCreateProviderModel(t, e.store, newProviderModel("up-model", e.upstream.URL+"/v1"))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)

	round1 := map[string]any{
		"tools": []any{map[string]any{"functionDeclarations": []any{map[string]any{
			"name": "get_weather",
			"parametersJsonSchema": map[string]any{
				"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}, "toolSummary": map[string]any{"type": "string"}},
				"required": []any{"toolSummary", "city"},
			},
		}}}},
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "weather?"}}}},
	}
	resp1 := gemPost(t, e, "/v1beta/models/"+m.ModelID+":generateContent", string(mustMarshalMapP(t, round1)), map[string]string{"x-goog-api-key": token})
	out1 := readAll(t, resp1)
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("round1 status=%d body=%s", resp1.StatusCode, out1)
	}
	var g1 map[string]any
	_ = json.Unmarshal([]byte(out1), &g1)
	modelContent := g1["candidates"].([]any)[0].(map[string]any)["content"]
	parts1 := modelContent.(map[string]any)["parts"].([]any)
	fc, ok := parts1[0].(map[string]any)["functionCall"].(map[string]any)
	if !ok || fc["name"] != "get_weather" {
		t.Fatalf("round1 未桥接出 functionCall: %s", out1)
	}

	mu.Lock()
	up1 := reqs[0]
	mu.Unlock()
	up1Tools, okT := up1["tools"].([]any)
	if !okT || len(up1Tools) == 0 {
		t.Fatalf("第一轮上游未收到 tools: %v", up1)
	}
	up1Params := up1Tools[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if up1Params["properties"].(map[string]any)["toolSummary"] == nil {
		t.Fatalf("桥接丢失 toolSummary: %v", up1Params)
	}

	round2Contents := append([]any{}, round1["contents"].([]any)...)
	round2Contents = append(round2Contents,
		modelContent,
		map[string]any{"role": "model", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "call_w1", "name": "get_weather", "response": map[string]any{"output": "20C"}}}}},
	)
	round2 := map[string]any{"tools": round1["tools"], "contents": round2Contents}
	resp2 := gemPost(t, e, "/v1beta/models/"+m.ModelID+":generateContent", string(mustMarshalMapP(t, round2)), map[string]string{"x-goog-api-key": token})
	out2 := readAll(t, resp2)
	if resp2.StatusCode != http.StatusOK || !strings.Contains(out2, "Sunny 20C") {
		t.Fatalf("round2 失败: status=%d body=%s", resp2.StatusCode, out2)
	}
	mu.Lock()
	up2Msgs := reqs[1]["messages"].([]any)
	mu.Unlock()
	foundPair := false
	for i := 0; i+1 < len(up2Msgs); i++ {
		mA, _ := up2Msgs[i].(map[string]any)
		mB, _ := up2Msgs[i+1].(map[string]any)
		if mA["role"] == "assistant" && mB["role"] == "tool" && mB["tool_call_id"] == "call_w1" {
			mbBytes, _ := json.Marshal(mB)
			if strings.Contains(string(mbBytes), "20C") {
				foundPair = true
			}
		}
	}
	if !foundPair {
		t.Fatalf("第二轮上游未收到配对正确的 tool 消息: %v", up2Msgs)
	}

	// Task 11 reviewer Low 补充断言：functionCall / tool_calls / tool 三处 id 一致，且 schema 属性与 required 完整保留。
	if fc["id"] != "call_w1" {
		t.Fatalf("round1 返回的 functionCall.id = %v, want call_w1", fc["id"])
	}
	foundAssistantToolCallID := false
	for i := 0; i+1 < len(up2Msgs); i++ {
		mA, _ := up2Msgs[i].(map[string]any)
		mB, _ := up2Msgs[i+1].(map[string]any)
		if mA["role"] == "assistant" && mB["role"] == "tool" && mB["tool_call_id"] == "call_w1" {
			tcs, _ := mA["tool_calls"].([]any)
			if len(tcs) == 0 || tcs[0].(map[string]any)["id"] != "call_w1" {
				t.Fatalf("tool 消息前一条 assistant 的 tool_calls[0].id 未配对为 call_w1: %v", mA)
			}
			foundAssistantToolCallID = true
		}
	}
	if !foundAssistantToolCallID {
		t.Fatalf("未找到 id 为 call_w1 的 assistant(tool_calls)+tool 配对: %v", up2Msgs)
	}
	up1Props := up1Params["properties"].(map[string]any)
	if up1Props["city"] == nil {
		t.Fatalf("parameters.properties 丢失 city 属性: %v", up1Params)
	}
	reqList, _ := up1Params["required"].([]any)
	hasCityReq := false
	for _, r := range reqList {
		if r == "city" {
			hasCityReq = true
		}
	}
	if !hasCityReq {
		t.Fatalf("parameters.required 丢失 city: %v", up1Params)
	}
}

func TestGeminiIngressBridgeStreamAndErrors(t *testing.T) {
	t.Parallel()

	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeEv := func(obj map[string]any) {
			_, _ = io.WriteString(w, "data: "+string(mustMarshalMapP(t, obj))+"\n\n")
		}
		writeEv(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "stream hi"}}}})
		writeEv(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "stop"}}})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	m := mustCreateProviderModel(t, e.store, newProviderModel("up-model", e.upstream.URL+"/v1"))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)

	resp := gemPost(t, e, "/v1beta/models/"+m.ModelID+":streamGenerateContent?alt=sse", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
	out := readAll(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(out, "stream hi") || strings.Contains(out, "[DONE]") {
		t.Fatalf("流式桥接输出异常: status=%d body=%s", resp.StatusCode, out)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("alt=sse Content-Type 应为 SSE: %s", ct)
	}
	if !strings.Contains(out, `"finishReason":"STOP"`) {
		t.Fatalf("流式桥接缺终止帧 finishReason: %s", out)
	}

	respErr := gemPost(t, e, "/v1beta/models/no-such-svc:generateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
	errBody := readAll(t, respErr)
	if respErr.StatusCode < 400 || respErr.StatusCode >= 500 {
		t.Fatalf("未知模型应为 4xx: %d %s", respErr.StatusCode, errBody)
	}
	assertGeminiErrorShape(t, respErr.Header.Get("Content-Type"), errBody, respErr.StatusCode)
}

func TestGeminiIngressActionParseAndBadRequests(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("up-parse", e.upstream.URL+"/v1"))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)
	h := map[string]string{"x-goog-api-key": token}

	cases := []struct {
		name       string
		path       string
		body       string
		headers    map[string]string
		wantStatus int
	}{
		{"no action colon", "/v1beta/models/up-parse", gemSimpleReqBody(), h, http.StatusBadRequest},
		{"unsupported action", "/v1beta/models/up-parse:embedContent", gemSimpleReqBody(), h, http.StatusNotFound},
		{"empty model", "/v1beta/models/:generateContent", gemSimpleReqBody(), h, http.StatusBadRequest},
		{"invalid json", "/v1beta/models/up-parse:generateContent", "{not-json", h, http.StatusBadRequest},
		{"missing contents", "/v1beta/models/up-parse:generateContent", "{}", h, http.StatusBadRequest},
		{"unauthorized", "/v1beta/models/up-parse:generateContent", gemSimpleReqBody(), nil, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := gemPost(t, e, tc.path, tc.body, tc.headers)
			out := readAll(t, resp)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.wantStatus, out)
			}
			assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, tc.wantStatus)
		})
	}
}

func TestGeminiIngressBridgeAnthropicAndResponses(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	paths := map[string][]string{}
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths[r.URL.Path] = append(paths[r.URL.Path], r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/messages":
			_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"ant-up","content":[{"type":"text","text":"anthropic bridge ok"}],"stop_reason":"end_turn","usage":{"input_tokens":7,"output_tokens":4}}`)
		case "/v1/responses":
			_, _ = io.WriteString(w, `{"id":"resp_1","object":"response","status":"completed","model":"resp-up","output":[{"type":"message","id":"m1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"responses bridge ok","annotations":[]}]}],"usage":{"input_tokens":7,"output_tokens":4,"total_tokens":11}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"unexpected path"}`)
		}
	})

	mAnt := newProviderModel("ant-up", e.upstream.URL+"/v1")
	mAnt.Protocols = []string{model.ModelTypeAnthropic}
	mAnt = mustCreateProviderModel(t, e.store, mAnt)

	mResp := newProviderModel("resp-up", e.upstream.URL+"/v1")
	mResp.Protocols = []string{model.ModelTypeResponses}
	mResp = mustCreateProviderModel(t, e.store, mResp)

	_, token := mustCreateKey(t, e.store, e.user.ID, 0, mAnt.ID, mResp.ID)

	t.Run("anthropic upstream", func(t *testing.T) {
		resp := gemPost(t, e, "/v1beta/models/ant-up:generateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status=%d body=%s", resp.StatusCode, out)
		}
		assertGemTextAndUsage(t, out, "anthropic bridge ok", 7, 4)
		mu.Lock()
		got := paths["/v1/messages"]
		mu.Unlock()
		if len(got) != 1 {
			t.Fatalf("上游未收到 /v1/messages 请求: %v", paths)
		}
	})

	t.Run("responses upstream", func(t *testing.T) {
		resp := gemPost(t, e, "/v1beta/models/resp-up:generateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status=%d body=%s", resp.StatusCode, out)
		}
		assertGemTextAndUsage(t, out, "responses bridge ok", 7, 4)
		mu.Lock()
		got := paths["/v1/responses"]
		mu.Unlock()
		if len(got) != 1 {
			t.Fatalf("上游未收到 /v1/responses 请求: %v", paths)
		}
	})
}

func TestGeminiIngressBridgeStreamJSONArray(t *testing.T) {
	t.Parallel()

	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+string(mustMarshalMapP(t, map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "hello "}}},
		}))+"\n\n")
		_, _ = io.WriteString(w, "data: "+string(mustMarshalMapP(t, map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "world"}}},
		}))+"\n\n")
		_, _ = io.WriteString(w, "data: "+string(mustMarshalMapP(t, map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7},
		}))+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	m := mustCreateProviderModel(t, e.store, newProviderModel("up-arr", e.upstream.URL+"/v1"))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)

	resp := gemPost(t, e, "/v1beta/models/"+m.ModelID+":streamGenerateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
	out := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, out)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") || strings.Contains(ct, "text/event-stream") {
		t.Fatalf("非 alt=sse Content-Type 应为 application/json: %s", ct)
	}
	if strings.Contains(out, "[DONE]") {
		t.Fatalf("JSON 数组流不得包含 [DONE]: %s", out)
	}
	var arr []map[string]any
	if err := json.Unmarshal([]byte(out), &arr); err != nil {
		t.Fatalf("响应不是合法 JSON 数组: %v body=%q", err, out)
	}
	if len(arr) == 0 {
		t.Fatalf("JSON 数组为空: %q", out)
	}
	last := arr[len(arr)-1]
	lastCands, okC := last["candidates"].([]any)
	if !okC || len(lastCands) == 0 {
		t.Fatalf("数组最后一帧缺 candidates: %v", last)
	}
	if lastCands[0].(map[string]any)["finishReason"] != "STOP" {
		t.Fatalf("数组最后一帧必须含 finishReason=STOP（尾帧不得丢失）: %v body=%s", last, out)
	}
	if um, ok := last["usageMetadata"].(map[string]any); !ok || um["promptTokenCount"].(float64) != 5 {
		t.Fatalf("最后一帧 usageMetadata 异常: %v", last)
	}
	joined, _ := json.Marshal(arr)
	if !strings.Contains(string(joined), "hello ") || !strings.Contains(string(joined), "world") {
		t.Fatalf("数组缺少文本增量: %s", out)
	}
}

func TestGeminiIngressBridgeStreamUpstreamErrorCleanEnvelope(t *testing.T) {
	t.Parallel()

	t.Run("non-deferred alt=sse", func(t *testing.T) {
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"bad param","type":"invalid_request_error"}}`)
		})
		m := mustCreateProviderModel(t, e.store, newProviderModel("up-err1", e.upstream.URL+"/v1"))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)
		resp := gemPost(t, e, "/v1beta/models/up-err1:streamGenerateContent?alt=sse", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status=%d want 400 body=%s", resp.StatusCode, out)
		}
		assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, http.StatusBadRequest)
		assertGeminiErrorStatus(t, out, "INVALID_ARGUMENT")
		if !strings.Contains(out, "bad param") || strings.Contains(out, "invalid_request_error") {
			t.Fatalf("错误文案应从上游 error.message 提取且不得泄漏 error.type: %s", out)
		}
	})

	t.Run("non-deferred json array mode passthrough", func(t *testing.T) {
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"bad param","type":"invalid_request_error"}}`)
		})
		m := mustCreateProviderModel(t, e.store, newProviderModel("up-err2", e.upstream.URL+"/v1"))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)
		resp := gemPost(t, e, "/v1beta/models/up-err2:streamGenerateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status=%d want 400 body=%s", resp.StatusCode, out)
		}
		assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, http.StatusBadRequest)
		assertGeminiErrorStatus(t, out, "INVALID_ARGUMENT")
		if strings.TrimSpace(out)[0] != '{' {
			t.Fatalf("错误响应必须是单个 JSON 对象而非数组: %s", out)
		}
	})

	t.Run("deferred upstream status error with fallback enabled", func(t *testing.T) {
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"bad param","type":"invalid_request_error"}}`)
		})
		pm := withCompat(newProviderModel("up-err3", e.upstream.URL+"/v1"),
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn}))
		m := mustCreateProviderModel(t, e.store, pm)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)
		resp := gemPost(t, e, "/v1beta/models/up-err3:streamGenerateContent?alt=sse", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status=%d want 400 body=%s", resp.StatusCode, out)
		}
		assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, http.StatusBadRequest)
		assertGeminiErrorStatus(t, out, "INVALID_ARGUMENT")
		if !strings.Contains(out, "bad param") {
			t.Fatalf("deferred 4xx 应从 UpstreamStatusError.Body 提取 message: %s", out)
		}
	})
}

func TestGeminiIngressCommonErrorExits(t *testing.T) {
	t.Parallel()

	t.Run("quota exceeded 429", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		m := mustCreateProviderModel(t, e.store, newProviderModel("up-quota", e.upstream.URL+"/v1"))
		group := &model.Group{Name: "gem-quota-limited", TokenQuotaRules: `[{"mode":"day","limit":5}]`}
		if err := e.store.CreateGroup(ctx(), group); err != nil {
			t.Fatalf("create group: %v", err)
		}
		key, token := mustCreateKeyWithGroup(t, e.store, e.user.ID, group.ID, 0, m.ID)
		if err := e.store.InsertUsageLog(ctx(), &model.LLMUsageLog{
			APIKeyID:        key.ID,
			UserID:          e.user.ID,
			GroupID:         group.ID,
			ProviderModelID: m.ID,
			Model:           m.ModelID,
			Provider:        m.Provider,
			TotalTokens:     100,
			CreatedAt:       time.Now().UTC(),
		}); err != nil {
			t.Fatalf("insert usage log: %v", err)
		}

		for _, path := range []string{
			"/v1beta/models/up-quota:generateContent",
			"/v1beta/models/up-quota:streamGenerateContent",
		} {
			resp := gemPost(t, e, path, gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
			out := readAll(t, resp)
			if resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("%s status=%d want 429 body=%s", path, resp.StatusCode, out)
			}
			secs, err := strconv.Atoi(resp.Header.Get("Retry-After"))
			if err != nil || secs <= 0 {
				t.Fatalf("Retry-After 应为正整数: %q err=%v", resp.Header.Get("Retry-After"), err)
			}
			assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, http.StatusTooManyRequests)
			assertGeminiErrorStatus(t, out, "RESOURCE_EXHAUSTED")
		}
		if e.rec.Calls() != 0 {
			t.Fatalf("配额超限不应到达上游: calls=%d", e.rec.Calls())
		}
	})

	t.Run("key rate limit 429", func(t *testing.T) {
		e := newEnvWithLimiter(t, respondConstantJSON(http.StatusOK, okChatBody), ratelimit.NewMemory())
		m := mustCreateProviderModel(t, e.store, newProviderModel("up-rl", e.upstream.URL+"/v1"))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)
		mustSetKeyRateLimits(t, e.store, key.ID, 1, 0)

		r1 := gemPost(t, e, "/v1beta/models/up-rl:generateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		b1 := readAll(t, r1)
		if r1.StatusCode != http.StatusOK {
			t.Fatalf("首次请求应成功: status=%d body=%s", r1.StatusCode, b1)
		}

		r2 := gemPost(t, e, "/v1beta/models/up-rl:streamGenerateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		b2 := readAll(t, r2)
		if r2.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("第二次请求应限流 429: status=%d body=%s", r2.StatusCode, b2)
		}
		if r2.Header.Get("Retry-After") == "" {
			t.Fatalf("限流 429 应带 Retry-After 头")
		}
		assertGeminiErrorShape(t, r2.Header.Get("Content-Type"), b2, http.StatusTooManyRequests)
		assertGeminiErrorStatus(t, b2, "RESOURCE_EXHAUSTED")
	})
}

func TestGeminiIngressStreamUnknownModelWithoutAltSSE(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("up-known", e.upstream.URL+"/v1"))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)

	resp := gemPost(t, e, "/v1beta/models/no-such-model-xyz:streamGenerateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
	out := readAll(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("未知模型应为 400: status=%d body=%s", resp.StatusCode, out)
	}
	trimmed := strings.TrimSpace(out)
	if trimmed == "" || trimmed[0] != '{' {
		t.Fatalf("非 alt=sse 流式错误必须是单份 JSON 对象而非数组: %q", out)
	}
	var singleObj map[string]any
	if err := json.Unmarshal([]byte(out), &singleObj); err != nil {
		t.Fatalf("响应不是单份合法 JSON 对象: %v body=%s", err, out)
	}
	assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, http.StatusBadRequest)
	assertGeminiErrorStatus(t, out, "INVALID_ARGUMENT")
	if e.rec.Calls() != 0 {
		t.Fatalf("未知模型不应到达上游: calls=%d", e.rec.Calls())
	}
}

func TestGeminiIngressFallbackAcrossProtocols(t *testing.T) {
	t.Parallel()

	openReplyOK := func(text string) string {
		return string(mustMarshalMapP(t, map[string]any{
			"id": "chatcmpl-fb", "object": "chat.completion", "model": "open-up",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 7, "completion_tokens": 4, "total_tokens": 11},
		}))
	}

	t.Run("cross protocol fallback gemini 500 to openai", func(t *testing.T) {
		gemSrv, gemRec := startUpstream(t, respondConstantJSON(http.StatusInternalServerError,
			`{"error":{"code":500,"message":"gem-primary-down","status":"INTERNAL"}}`))
		openSrv, openRec := startUpstream(t, respondConstantJSON(http.StatusOK, openReplyOK("fallback-to-openai-ok")))

		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))

		mGemFail := newProviderModel("gem-fail-up", gemSrv.URL+"/v1beta")
		mGemFail.Protocols = []string{model.ModelTypeGemini}
		mGemFail = mustCreateProviderModel(t, e.store, withCompat(mGemFail,
			compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))

		mOpenOK := newProviderModel("open-ok-up", openSrv.URL+"/v1")
		mOpenOK.Protocols = []string{model.ModelTypeOpenAI}
		mOpenOK = mustCreateProviderModel(t, e.store, mOpenOK)

		key, token := mustCreateKey(t, e.store, e.user.ID, 0)
		seedCandidateChain(t, e.store, key, "fb-gem-mix", mGemFail, mOpenOK)

		resp := gemPost(t, e, "/v1beta/models/fb-gem-mix:generateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("跨协议 fallback 应返回 200: status=%d body=%s", resp.StatusCode, out)
		}
		assertGemTextAndUsage(t, out, "fallback-to-openai-ok", 7, 4)

		if gemRec.Calls() != 1 || gemRec.Path() != "/v1beta/models/gem-fail-up:generateContent" {
			t.Fatalf("Gemini 主候选应收到 :generateContent 一次: calls=%d path=%s", gemRec.Calls(), gemRec.Path())
		}
		if openRec.Calls() != 1 || openRec.Path() != "/v1/chat/completions" {
			t.Fatalf("OpenAI 备选应收到 /v1/chat/completions 一次: calls=%d path=%s", openRec.Calls(), openRec.Path())
		}
		if openRec.Body()["model"] != mOpenOK.ModelID {
			t.Fatalf("OpenAI 备选收到 model = %v, want %s", openRec.Body()["model"], mOpenOK.ModelID)
		}
	})

	t.Run("non-fallback mixed routing and single protocol dispatch", func(t *testing.T) {
		gemNativeReply := string(mustMarshalMapP(t, map[string]any{
			"candidates": []any{map[string]any{
				"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "gemini native ok"}}},
				"finishReason": "STOP",
			}},
			"usageMetadata": map[string]any{"promptTokenCount": 3, "candidatesTokenCount": 2, "totalTokenCount": 5},
		}))
		openSrv, openRec := startUpstream(t, respondConstantJSON(http.StatusOK, openReplyOK("openai primary bridge ok")))
		gemSrv, gemRec := startUpstream(t, respondConstantJSON(http.StatusOK, gemNativeReply))

		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))

		mOpen := newProviderModel("open-prio-up", openSrv.URL+"/v1")
		mOpen.Protocols = []string{model.ModelTypeOpenAI}
		mOpen = mustCreateProviderModel(t, e.store, mOpen)

		mGem := newProviderModel("gem-native-up", gemSrv.URL+"/v1beta")
		mGem.Protocols = []string{model.ModelTypeGemini}
		mGem = mustCreateProviderModel(t, e.store, mGem)

		// 混挂候选但未开 fallback：策略选中 priority 0 的 OpenAI 时直接走桥接，不强制找 Gemini 上游。
		mixSvc := mustCreateServiceModel(t, e.store, "mix-svc-nofb")
		mustAddTarget(t, e.store, mixSvc.ID, mOpen.ID, 0)
		mustAddTarget(t, e.store, mixSvc.ID, mGem.ID, 1)

		gemSvc := mustCreateServiceModel(t, e.store, "gem-only-svc")
		mustAddTarget(t, e.store, gemSvc.ID, mGem.ID, 0)

		key, token := mustCreateKey(t, e.store, e.user.ID, 0)
		mustBindServiceModels(t, e.store, key.ID, mixSvc.ID, gemSvc.ID)

		r1 := gemPost(t, e, "/v1beta/models/mix-svc-nofb:generateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out1 := readAll(t, r1)
		if r1.StatusCode != http.StatusOK {
			t.Fatalf("OpenAI 候选桥接应返回 200: status=%d body=%s", r1.StatusCode, out1)
		}
		assertGemTextAndUsage(t, out1, "openai primary bridge ok", 7, 4)
		if openRec.Calls() != 1 || openRec.Path() != "/v1/chat/completions" {
			t.Fatalf("OpenAI 候选应走 /v1/chat/completions 桥接: calls=%d path=%s", openRec.Calls(), openRec.Path())
		}
		if gemRec.Calls() != 0 {
			t.Fatalf("选中 OpenAI 候选时不应调用 Gemini 上游: calls=%d", gemRec.Calls())
		}

		r2 := gemPost(t, e, "/v1beta/models/gem-only-svc:generateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out2 := readAll(t, r2)
		if r2.StatusCode != http.StatusOK || out2 != gemNativeReply {
			t.Fatalf("同协议 Gemini 候选应原生直通: status=%d body=%s", r2.StatusCode, out2)
		}
		if gemRec.Calls() != 1 || gemRec.Path() != "/v1beta/models/gem-native-up:generateContent" {
			t.Fatalf("Gemini 候选应走 :generateContent 直通: calls=%d path=%s", gemRec.Calls(), gemRec.Path())
		}
		if gemRec.Header("x-goog-api-key") != testUpstreamSecret {
			t.Fatalf("Gemini 直通上游鉴权头错误: %q", gemRec.Header("x-goog-api-key"))
		}
	})
}
