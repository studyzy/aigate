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

// TestGeminiModelsAliases 覆盖 Gemini 模型列表与详情对下游模型别名的展开、归一化匹配与可见性隔离。
func TestGeminiModelsAliases(t *testing.T) {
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
