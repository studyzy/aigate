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

package admin_test

// 自定义 API 透传（custom-passthrough）在管理面的接入：模型创建/更新、价目创建与字段校验、
// 价目纠错被拒、连通性与模型发现不支持。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

const (
	customProtocol = "custom-passthrough"
	customBaseURL  = "https://custom.example/api"
)

// customPriceResp 是自定义价目响应视图：在既有字段之外包含新增的四个只读字段。
type customPriceResp struct {
	ID             uint            `json:"id"`
	Currency       string          `json:"currency"`
	EffectiveAt    string          `json:"effective_at"`
	PeakHours      string          `json:"peak_hours"`
	Base           priceBaseResp   `json:"base"`
	Rates          []priceRateResp `json:"rates"`
	PricingMode    string          `json:"pricing_mode"`
	UnitPriceNanos int64           `json:"unit_price_nanos,string"`
	UsageField     string          `json:"usage_field"`
	UsageAggregate string          `json:"usage_aggregate"`
}

func customBaseRequest() map[string]any {
	return map[string]any{
		"input_nanos": "0", "output_nanos": "0",
		"cache_read_nanos": "0", "cache_write_nanos": "0",
	}
}

// postCustomModel 经管理面创建 custom-passthrough 模型；非 201 时直接失败。
func postCustomModel(t *testing.T, srv *httptest.Server, token, modelID, url string) modelResp {
	t.Helper()
	status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models", token, map[string]any{
		"provider":       "mock",
		"model_id":       modelID,
		"model_name":     modelID,
		"url":            url,
		"currency":       "CNY",
		"protocol_types": []string{customProtocol},
	})
	assertStatus(t, status, http.StatusCreated, body)
	return mustDecode[modelResp](t, body)
}

// TestProviderModel_CustomPassthroughCreateAndAutoServiceModel 覆盖 custom-passthrough
// 协议模型创建成功、mode=passthrough，并照旧生成自动服务模型与自动候选边。
func TestProviderModel_CustomPassthroughCreateAndAutoServiceModel(t *testing.T) {
	t.Parallel()

	srv, store, token := newAdminServer(t)
	resp := postCustomModel(t, srv, token, "m-custom", customBaseURL)
	if resp.Mode != "passthrough" {
		t.Fatalf("mode = %q, want passthrough", resp.Mode)
	}
	if len(resp.ProtocolTypes) != 1 || resp.ProtocolTypes[0] != customProtocol {
		t.Fatalf("protocol_types = %v, want [%s]", resp.ProtocolTypes, customProtocol)
	}
	if resp.URL != customBaseURL {
		t.Fatalf("url = %q, want %q", resp.URL, customBaseURL)
	}

	ctx := context.Background()
	nameKey := model.NormalizeServiceModelName(model.AutoServiceModelName("mock", "m-custom"))
	autoSvc, err := store.GetServiceModelByNameKey(ctx, nameKey)
	if err != nil {
		t.Fatalf("auto service model %q not created: %v", nameKey, err)
	}
	if autoSvc.AutoKey == nil {
		t.Fatalf("auto service model = %+v, want auto_key", autoSvc)
	}
	targets, err := store.ListAIModelTargets(ctx, autoSvc.ID)
	if err != nil {
		t.Fatalf("ListAIModelTargets: %v", err)
	}
	if len(targets) != 1 || targets[0].UpstreamID != resp.ID || !targets[0].AutoCreated {
		t.Fatalf("auto targets = %+v, want one auto_created target for upstream %d", targets, resp.ID)
	}
}

// TestProviderModel_CustomPassthroughURLValidation 覆盖 POST/PUT 的 URL 校验与错误映射：
// 非法 URL（相对、userinfo、query、fragment、非 http(s)）返回 400；更新协议为 custom 时
// 按合并后的 protocols+url 判断。
func TestProviderModel_CustomPassthroughURLValidation(t *testing.T) {
	t.Parallel()

	srv, _, token := newAdminServer(t)
	for i, rawURL := range []string{
		"/custom",
		"https://user:pass@custom.example/api",
		"https://custom.example/api?token=1",
		"https://custom.example/api#frag",
		"ftp://custom.example/api",
	} {
		status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models", token, map[string]any{
			"provider":       "mock",
			"model_id":       fmt.Sprintf("m-bad-url-%d", i),
			"model_name":     "bad-url",
			"url":            rawURL,
			"protocol_types": []string{customProtocol},
		})
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; msg == "" {
			t.Fatalf("400 for url %q must carry an English error message", rawURL)
		}
	}

	// 非 custom 模型允许带 query 的 URL；改为 custom 时按合并结果拒绝。
	status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models", token, map[string]any{
		"provider":       "mock",
		"model_id":       "m-switch",
		"model_name":     "switch",
		"url":            "https://custom.example/api?token=1",
		"protocol_types": []string{"openai-completions"},
	})
	assertStatus(t, status, http.StatusCreated, body)
	switchID := mustDecode[modelResp](t, body).ID
	status, body = doRequest(t, srv, http.MethodPut, "/admin/provider-models/"+itoa(switchID), token,
		map[string]any{"protocol_types": []string{customProtocol}})
	assertStatus(t, status, http.StatusBadRequest, body)

	// 合法 custom 模型更新为非法 URL 也返回 400；更新为合法 URL 返回 200。
	resp := postCustomModel(t, srv, token, "m-update-url", customBaseURL)
	status, body = doRequest(t, srv, http.MethodPut, "/admin/provider-models/"+itoa(resp.ID), token,
		map[string]any{"url": "https://custom.example/api?token=1"})
	assertStatus(t, status, http.StatusBadRequest, body)
	status, body = doRequest(t, srv, http.MethodPut, "/admin/provider-models/"+itoa(resp.ID), token,
		map[string]any{"url": "https://custom.example/api/v2"})
	assertStatus(t, status, http.StatusOK, body)
	if got := mustDecode[modelResp](t, body); got.Mode != "passthrough" || got.URL != "https://custom.example/api/v2" {
		t.Fatalf("updated model = (mode=%q url=%q), want (passthrough https://custom.example/api/v2)", got.Mode, got.URL)
	}
}

// TestModelGroup_CustomPassthroughURLValidationOnUpdate 覆盖模型组 PUT 把 protocol_types 切到
// custom-passthrough 时逐行校验组内每个变体现有的 URL：任一行非法（如带 query）返回 400 并回滚整组；
// 全部合法时返回 200 且 mode 变为 passthrough。
func TestModelGroup_CustomPassthroughURLValidationOnUpdate(t *testing.T) {
	t.Parallel()

	srv, _, token := newAdminServer(t)
	c1 := createCredential(t, srv, token, "custom-group-url-c1", []map[string]any{
		headerSecret("api_key", "sk-group-url-1"),
	}, nil)
	c2 := createCredential(t, srv, token, "custom-group-url-c2", []map[string]any{
		headerSecret("api_key", "sk-group-url-2"),
	}, nil)

	// 代表行 URL 对 custom 合法，但新增的第二变体 URL 带 query（对 custom 非法）。
	status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-model-groups", token,
		createGroupReqForModel("custom-group-bad-variant", []uint{c1.ID}))
	assertStatus(t, status, http.StatusCreated, body)
	badGroup := mustDecode[modelGroupResp](t, body).Models
	if len(badGroup) != 1 {
		t.Fatalf("bad group models = %+v, want 1", badGroup)
	}
	status, body = doRequest(t, srv, http.MethodPost,
		"/admin/provider-model-groups/"+itoa(badGroup[0].ID)+"/variants", token,
		map[string]any{"credential_id": c2.ID, "url": "https://up.example/v1?tenant=1"})
	assertStatus(t, status, http.StatusCreated, body)
	badVariant := mustDecode[struct {
		Model modelResp `json:"model"`
	}](t, body).Model
	status, body = doRequest(t, srv, http.MethodPut,
		"/admin/provider-model-groups/"+itoa(badGroup[0].ID), token,
		map[string]any{"protocol_types": []string{customProtocol}})
	assertStatus(t, status, http.StatusBadRequest, body)
	if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, "custom-passthrough") {
		t.Fatalf("group URL error = %q, want custom-passthrough validation message", msg)
	}
	for _, id := range []uint{badGroup[0].ID, badVariant.ID} {
		status, body = doRequest(t, srv, http.MethodGet, "/admin/provider-models/"+itoa(id), token, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[modelResp](t, body); got.firstProtocol() != "openai-completions" {
			t.Fatalf("model %d protocol after rejected update = %q, want unchanged openai-completions", id, got.firstProtocol())
		}
	}

	// 全部变体 URL 对 custom 合法时接受协议切换。
	goodReq := createGroupReqForModel("custom-group-good-url", []uint{c1.ID})
	goodReq["url"] = customBaseURL
	status, body = doRequest(t, srv, http.MethodPost, "/admin/provider-model-groups", token, goodReq)
	assertStatus(t, status, http.StatusCreated, body)
	goodGroup := mustDecode[modelGroupResp](t, body).Models
	status, body = doRequest(t, srv, http.MethodPut,
		"/admin/provider-model-groups/"+itoa(goodGroup[0].ID), token,
		map[string]any{"protocol_types": []string{customProtocol}})
	assertStatus(t, status, http.StatusOK, body)
	updatedGroup := mustDecode[modelGroupResp](t, body).Models
	if len(updatedGroup) != 1 || updatedGroup[0].firstProtocol() != customProtocol || updatedGroup[0].Mode != "passthrough" {
		t.Fatalf("group after protocol update = %+v, want custom-passthrough mode passthrough", updatedGroup)
	}
}

// TestModelGroupVariant_CustomPassthroughURLValidation 覆盖向 custom-passthrough 模型组
// 添加凭据变体时校验变体 URL：非法 URL 返回 400（不是 500），合法 URL 返回 201。
func TestModelGroupVariant_CustomPassthroughURLValidation(t *testing.T) {
	t.Parallel()

	srv, _, token := newAdminServer(t)
	c1 := createCredential(t, srv, token, "custom-variant-c1", []map[string]any{
		headerSecret("api_key", "sk-1"),
	}, nil)
	c2 := createCredential(t, srv, token, "custom-variant-c2", []map[string]any{
		headerSecret("api_key", "sk-2"),
	}, nil)
	req := createGroupReqForModel("custom-variant-url", []uint{c1.ID})
	req["url"] = customBaseURL
	req["protocol_types"] = []string{customProtocol}
	status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-model-groups", token, req)
	assertStatus(t, status, http.StatusCreated, body)
	group := mustDecode[modelGroupResp](t, body).Models
	if len(group) != 1 {
		t.Fatalf("created group = %+v, want 1 model", group)
	}
	variantsPath := "/admin/provider-model-groups/" + itoa(group[0].ID) + "/variants"

	for _, badURL := range []string{
		"https://custom.example/api?token=1",
		"https://user:pass@custom.example/api",
		"/relative",
	} {
		status, body = doRequest(t, srv, http.MethodPost, variantsPath, token,
			map[string]any{"credential_id": c2.ID, "url": badURL})
		assertStatus(t, status, http.StatusBadRequest, body)
		if msg := decodeError(t, body).Error.Message; msg == "" {
			t.Fatalf("400 for variant url %q must carry an English error message", badURL)
		}
	}

	status, body = doRequest(t, srv, http.MethodPost, variantsPath, token,
		map[string]any{"credential_id": c2.ID, "url": "https://custom.example/api-v2"})
	assertStatus(t, status, http.StatusCreated, body)
	created := mustDecode[struct {
		Model modelResp `json:"model"`
	}](t, body).Model
	if created.URL != "https://custom.example/api-v2" || created.firstProtocol() != customProtocol {
		t.Fatalf("created variant = (url=%q protocol=%q), want custom variant at api-v2", created.URL, created.firstProtocol())
	}
}

// TestProviderModel_CustomPassthroughRejectsMixedProtocols 覆盖混合协议族仍被 400 拒绝。
func TestProviderModel_CustomPassthroughRejectsMixedProtocols(t *testing.T) {
	t.Parallel()

	srv, _, token := newAdminServer(t)
	status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models", token, map[string]any{
		"provider":       "mock",
		"model_id":       "m-mixed",
		"model_name":     "mixed",
		"url":            customBaseURL,
		"protocol_types": []string{customProtocol, "openai-completions"},
	})
	assertStatus(t, status, http.StatusBadRequest, body)
}

// TestPrice_CustomPassthroughCreate 覆盖 custom 模型的 per_call 与 field 价目创建成功，
// 响应回显新字段（unit_price_nanos 为 JSON 字符串）且 token 基础/费率字段为空。
func TestPrice_CustomPassthroughCreate(t *testing.T) {
	t.Parallel()

	srv, _, token := newAdminServer(t)
	resp := postCustomModel(t, srv, token, "m-price", customBaseURL)
	pricesPath := fmt.Sprintf("/admin/provider-models/%d/prices", resp.ID)

	t.Run("per_call", func(t *testing.T) {
		status, raw := doRequest(t, srv, http.MethodPost, pricesPath, token, map[string]any{
			"effective_at":     "2026-01-01T00:00:00Z",
			"pricing_mode":     model.PricingModePerCall,
			"unit_price_nanos": "5000000",
		})
		assertStatus(t, status, http.StatusCreated, raw)
		got := mustDecode[customPriceResp](t, raw)
		if got.PricingMode != model.PricingModePerCall || got.UnitPriceNanos != 5_000_000 ||
			got.UsageField != "" || got.UsageAggregate != "" {
			t.Fatalf("per_call response = %+v", got)
		}
		if got.Currency != "CNY" || got.PeakHours != "{}" || got.Base.OutputNanos != 0 || len(got.Rates) != 0 {
			t.Fatalf("per_call response = %+v, want CNY peak_hours={} zero base and empty rates", got)
		}
		rawObj := mustDecode[map[string]any](t, raw)
		if _, ok := rawObj["unit_price_nanos"].(string); !ok {
			t.Fatalf("unit_price_nanos = %#v, want JSON string", rawObj["unit_price_nanos"])
		}
		for _, key := range []string{"pricing_mode", "usage_field", "usage_aggregate"} {
			if _, ok := rawObj[key].(string); !ok {
				t.Fatalf("%s = %#v, want JSON string", key, rawObj[key])
			}
		}
	})

	t.Run("field", func(t *testing.T) {
		status, raw := doRequest(t, srv, http.MethodPost, pricesPath, token, map[string]any{
			"effective_at":     "2026-01-02T00:00:00Z",
			"pricing_mode":     model.PricingModeField,
			"unit_price_nanos": "2500",
			"usage_field":      "usage.total_tokens",
			"usage_aggregate":  model.UsageAggregateSum,
			"peak_hours":       "{}",
			"rates":            []map[string]any{},
		})
		assertStatus(t, status, http.StatusCreated, raw)
		got := mustDecode[customPriceResp](t, raw)
		if got.PricingMode != model.PricingModeField || got.UnitPriceNanos != 2500 ||
			got.UsageField != "usage.total_tokens" || got.UsageAggregate != model.UsageAggregateSum {
			t.Fatalf("field response = %+v", got)
		}
		if got.PeakHours != "{}" {
			t.Fatalf("peak_hours = %q, want {}", got.PeakHours)
		}
	})

	t.Run("listed current price keeps custom fields", func(t *testing.T) {
		status, raw := doRequest(t, srv, http.MethodGet, pricesPath, token, nil)
		assertStatus(t, status, http.StatusOK, raw)
		got := mustDecode[struct {
			Prices []customPriceResp `json:"prices"`
		}](t, raw)
		if len(got.Prices) != 2 {
			t.Fatalf("prices = %+v, want 2", got.Prices)
		}
	})

}

// TestPrice_CustomPassthroughValidationErrors 表驱动覆盖 custom 价目创建的全部 400 约束。
func TestPrice_CustomPassthroughValidationErrors(t *testing.T) {
	t.Parallel()

	srv, _, token := newAdminServer(t)
	resp := postCustomModel(t, srv, token, "m-price-bad", customBaseURL)
	pricesPath := fmt.Sprintf("/admin/provider-models/%d/prices", resp.ID)

	cases := []struct {
		name string
		body map[string]any
	}{
		{"missing pricing_mode", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "unit_price_nanos": "100"}},
		{"invalid pricing_mode", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": "token", "unit_price_nanos": "100"}},
		{"missing unit_price_nanos", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModePerCall}},
		{"negative unit_price_nanos", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModePerCall, "unit_price_nanos": "-1"}},
		{"numeric unit_price_nanos rejected", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModePerCall, "unit_price_nanos": 100}},
		{"field missing usage_field", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModeField, "unit_price_nanos": "100"}},
		{"field invalid usage_field path", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModeField, "unit_price_nanos": "100", "usage_field": "usage..total"}},
		{"field invalid usage_aggregate", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModeField, "unit_price_nanos": "100", "usage_field": "usage.total", "usage_aggregate": "avg"}},
		{"per_call with usage_field", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModePerCall, "unit_price_nanos": "100", "usage_field": "usage.total"}},
		{"per_call with usage_aggregate", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModePerCall, "unit_price_nanos": "100", "usage_aggregate": model.UsageAggregateLast}},
		{"base present", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModePerCall, "unit_price_nanos": "100", "base": customBaseRequest()}},
		{"rates non-empty", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModePerCall, "unit_price_nanos": "100",
			"rates": []map[string]any{{"component": "output", "period": "", "context_min_tokens": 0, "amount_nanos": "1"}}}},
		{"peak_hours non-empty", map[string]any{
			"effective_at": "2026-02-01T00:00:00Z", "pricing_mode": model.PricingModePerCall, "unit_price_nanos": "100",
			"peak_hours": `{"timezone":"Asia/Shanghai","windows":[{"days":[1],"start":"09:00","end":"12:00"}]}`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := doRequest(t, srv, http.MethodPost, pricesPath, token, tc.body)
			assertStatus(t, status, http.StatusBadRequest, raw)
			if msg := decodeError(t, raw).Error.Message; msg == "" {
				t.Fatal("400 response must carry an English error message")
			}
		})
	}
}

// TestPrice_TokenModelRejectsCustomFields 校验 token 计价模型请求带任一自定义字段都返回 400。
func TestPrice_TokenModelRejectsCustomFields(t *testing.T) {
	t.Parallel()

	srv, store, _ := newTestBillingServer(t)
	_, adminToken := seedAdmin(t, store)
	modelID := createBillingModel(t, srv, adminToken, map[string]any{"currency": "CNY"})
	pricesPath := fmt.Sprintf("/admin/provider-models/%d/prices", modelID)

	for _, tc := range []struct {
		name  string
		field string
		value any
	}{
		{"pricing_mode", "pricing_mode", model.PricingModePerCall},
		{"unit_price_nanos", "unit_price_nanos", "0"},
		{"usage_field", "usage_field", "usage.total_tokens"},
		{"usage_aggregate", "usage_aggregate", model.UsageAggregateLast},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := doRequest(t, srv, http.MethodPost, pricesPath, adminToken,
				newPriceBody(map[string]any{tc.field: tc.value}))
			assertStatus(t, status, http.StatusBadRequest, raw)
		})
	}
}

// TestPrice_CustomPassthroughCorrectionRejected 覆盖单模型与模型组纠错接口对自定义价目返回 400。
func TestPrice_CustomPassthroughCorrectionRejected(t *testing.T) {
	t.Parallel()

	srv, store, _ := newTestBillingServer(t)
	_, adminToken := seedAdmin(t, store)
	correctionBody := map[string]any{
		"peak_hours": "{}",
		"base":       customBaseRequest(),
		"rates":      []map[string]any{},
	}

	t.Run("single model", func(t *testing.T) {
		resp := postCustomModel(t, srv, adminToken, "m-correct", customBaseURL)
		pricesPath := fmt.Sprintf("/admin/provider-models/%d/prices", resp.ID)
		status, raw := doRequest(t, srv, http.MethodPost, pricesPath, adminToken, map[string]any{
			"effective_at":     "2026-01-01T00:00:00Z",
			"pricing_mode":     model.PricingModePerCall,
			"unit_price_nanos": "1000",
		})
		assertStatus(t, status, http.StatusCreated, raw)
		priceID := mustDecode[customPriceResp](t, raw).ID
		status, raw = doRequest(t, srv, http.MethodPost,
			fmt.Sprintf("/admin/model-prices/%d/correct", priceID), adminToken, correctionBody)
		assertStatus(t, status, http.StatusBadRequest, raw)
		if msg := decodeError(t, raw).Error.Message; !strings.Contains(msg, "custom pricing does not support correction") {
			t.Fatalf("error message = %q, want custom pricing does not support correction", msg)
		}
	})

	t.Run("model group", func(t *testing.T) {
		c1 := createCredential(t, srv, adminToken, "custom-c1", []map[string]any{headerSecret("api_key", "sk-1")}, nil)
		c2 := createCredential(t, srv, adminToken, "custom-c2", []map[string]any{headerSecret("api_key", "sk-2")}, nil)
		groupReq := createGroupReqForModel("custom-group", []uint{c1.ID, c2.ID})
		groupReq["url"] = customBaseURL
		groupReq["protocol_types"] = []string{customProtocol}
		groupReq["currency"] = "CNY"
		status, raw := doRequest(t, srv, http.MethodPost, "/admin/provider-model-groups", adminToken, groupReq)
		assertStatus(t, status, http.StatusCreated, raw)
		group := mustDecode[modelGroupResp](t, raw).Models
		if len(group) != 2 {
			t.Fatalf("group models = %+v, want 2", group)
		}
		groupPath := "/admin/provider-model-groups/" + itoa(group[0].ID)
		status, raw = doRequest(t, srv, http.MethodPost, groupPath+"/prices", adminToken, map[string]any{
			"effective_at":     time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
			"pricing_mode":     model.PricingModePerCall,
			"unit_price_nanos": "1000",
		})
		assertStatus(t, status, http.StatusCreated, raw)
		priced := mustDecode[modelGroupResp](t, raw).Models
		if len(priced) != 2 || priced[0].CurrentPrice == nil {
			t.Fatalf("priced models = %+v, want 2 with current_price", priced)
		}
		priceID := priced[0].CurrentPrice.ID
		status, raw = doRequest(t, srv, http.MethodPost,
			groupPath+"/prices/"+itoa(priceID)+"/correct", adminToken, correctionBody)
		assertStatus(t, status, http.StatusBadRequest, raw)
		if msg := decodeError(t, raw).Error.Message; !strings.Contains(msg, "custom pricing does not support correction") {
			t.Fatalf("error message = %q, want custom pricing does not support correction", msg)
		}
	})
}

// TestConnectivity_CustomPassthroughUnsupported 覆盖连通性探测沿用 realtime 口径：
// HTTP 200 + ok=false + 明确 message，且不发任何上游请求（无凭据也不早退成 500）。
func TestConnectivity_CustomPassthroughUnsupported(t *testing.T) {
	t.Parallel()

	srv, _, token := newAdminServer(t)
	resp := postCustomModel(t, srv, token, "m-connect", customBaseURL)
	status, body := doRequest(t, srv, http.MethodPost,
		"/admin/provider-models/"+itoa(resp.ID)+"/connectivity", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[connectivityResp](t, body)
	if got.OK {
		t.Fatalf("resp = %+v, want ok=false", got)
	}
	if !connectivityErrorKinds[got.ErrorKind] {
		t.Fatalf("error_kind = %q, want a value in the closed enum", got.ErrorKind)
	}
	if !strings.Contains(strings.ToLower(got.Message), "not supported") {
		t.Fatalf("message = %q, want explicit unsupported wording", got.Message)
	}
	if !strings.Contains(got.Message, customProtocol) {
		t.Fatalf("message = %q, want custom-passthrough named", got.Message)
	}
}

// TestDiscoverModels_CustomPassthroughRejected 覆盖模型发现对 custom-passthrough 返回 400。
func TestDiscoverModels_CustomPassthroughRejected(t *testing.T) {
	t.Parallel()

	srv, _, token := newAdminServer(t)
	status, body := doRequest(t, srv, http.MethodPost, "/admin/provider-models/discover", token, map[string]any{
		"model_type": customProtocol,
		"url":        customBaseURL,
	})
	assertStatus(t, status, http.StatusBadRequest, body)
	if msg := decodeError(t, body).Error.Message; !strings.Contains(strings.ToLower(msg), "not supported") &&
		!strings.Contains(msg, "model_type") {
		t.Fatalf("error message = %q, want model_type/unsupported wording", msg)
	}
}
