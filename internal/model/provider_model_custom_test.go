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

package model_test

import (
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
)

// TestCreateProviderModel_CustomPassthroughValidURL 校验 custom-passthrough 协议允许
// 合法 base URL 创建成功（绝对 http(s)、host 非空、不带 userinfo/query/fragment）。
func TestCreateProviderModel_CustomPassthroughValidURL(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	cases := []string{
		"https://upstream.example/custom",
		"http://upstream.example:8080/api/base",
		"https://upstream.example/a/b/c",
	}
	for i, rawURL := range cases {
		m := &model.AIModel{
			Provider:  "test-provider",
			ModelID:   "m-custom-" + string(rune('a'+i)),
			ModelName: "custom",
			URL:       rawURL,
			Protocols: []string{protocol.TypeCustomPassthrough},
			QuotaDay:  -1,
			Enabled:   true,
		}
		if err := store.CreateProviderModel(ctx, m); err != nil {
			t.Fatalf("CreateProviderModel(%q): %v", rawURL, err)
		}
		if len(m.Protocols) != 1 || m.Protocols[0] != protocol.TypeCustomPassthrough {
			t.Fatalf("protocols = %v, want [%s]", m.Protocols, protocol.TypeCustomPassthrough)
		}
	}
}

// TestCreateProviderModel_CustomPassthroughInvalidURL 校验 custom-passthrough 协议的 URL
// 约束：相对地址、非 http(s)、空 host、userinfo、query、fragment 一律返回参数校验错误。
func TestCreateProviderModel_CustomPassthroughInvalidURL(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	cases := []struct {
		name string
		url  string
	}{
		{"relative", "/custom"},
		{"missing scheme", "upstream.example/custom"},
		{"ftp scheme", "ftp://upstream.example/custom"},
		{"websocket scheme", "ws://upstream.example/custom"},
		{"empty host", "https:///custom"},
		{"userinfo", "https://user:pass@upstream.example/custom"},
		{"query", "https://upstream.example/custom?token=1"},
		{"empty query", "https://upstream.example/custom?"},
		{"fragment", "https://upstream.example/custom#frag"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &model.AIModel{
				Provider:  "test-provider",
				ModelID:   "m-" + tc.name,
				ModelName: tc.name,
				URL:       tc.url,
				Protocols: []string{protocol.TypeCustomPassthrough},
				QuotaDay:  -1,
				Enabled:   true,
			}
			err := store.CreateProviderModel(ctx, m)
			if err == nil {
				t.Fatalf("CreateProviderModel(%q) = nil, want validation error", tc.url)
			}
			if !model.IsValidationError(err) {
				t.Fatalf("CreateProviderModel(%q) error = %v, want ValidationError", tc.url, err)
			}
		})
	}
}

// TestCreateProviderModel_CustomPassthroughMixedFamilyRejected 校验 custom-passthrough 不能与
// 其它协议混合（与 NormalizeProtocols 的单元素约束一致）。
func TestCreateProviderModel_CustomPassthroughMixedFamilyRejected(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	m := &model.AIModel{
		Provider:  "test-provider",
		ModelID:   "m-mixed",
		ModelName: "mixed",
		URL:       "https://upstream.example/custom",
		Protocols: []string{protocol.TypeCustomPassthrough, model.ModelTypeOpenAI},
		QuotaDay:  -1,
		Enabled:   true,
	}
	if err := store.CreateProviderModel(testCtx(), m); err == nil {
		t.Fatal("CreateProviderModel with mixed protocols = nil, want error")
	}
}

// TestUpdateProviderModel_CustomPassthroughValidatesMergedURL 校验更新按合并后的
// protocols+url 判断：既有协议改为 custom 时校验旧 URL，既有 custom 改 URL 时校验新 URL，
// 被拒的更新整体回滚。
func TestUpdateProviderModel_CustomPassthroughValidatesMergedURL(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()

	t.Run("switch protocols to custom validates existing url", func(t *testing.T) {
		m := &model.AIModel{
			Provider:  "test-provider",
			ModelID:   "m-switch",
			ModelName: "switch",
			URL:       "https://upstream.example/v1?token=1",
			Protocols: []string{model.ModelTypeOpenAI},
			QuotaDay:  -1,
			Enabled:   true,
		}
		if err := store.CreateProviderModel(ctx, m); err != nil {
			t.Fatalf("CreateProviderModel: %v", err)
		}
		_, err := store.UpdateProviderModel(ctx, m.ID, map[string]any{
			"protocol_type": model.ProtocolList{protocol.TypeCustomPassthrough}.JSON(),
		})
		if err == nil || !model.IsValidationError(err) {
			t.Fatalf("UpdateProviderModel error = %v, want ValidationError", err)
		}
		got, err := store.GetProviderModel(ctx, m.ID)
		if err != nil {
			t.Fatalf("GetProviderModel: %v", err)
		}
		if len(got.Protocols) != 1 || got.Protocols[0] != model.ModelTypeOpenAI {
			t.Fatalf("protocols after rejected update = %v, want [%s]", got.Protocols, model.ModelTypeOpenAI)
		}
	})

	t.Run("update url of custom model validates new url", func(t *testing.T) {
		m := &model.AIModel{
			Provider:  "test-provider",
			ModelID:   "m-url",
			ModelName: "url",
			URL:       "https://upstream.example/custom",
			Protocols: []string{protocol.TypeCustomPassthrough},
			QuotaDay:  -1,
			Enabled:   true,
		}
		if err := store.CreateProviderModel(ctx, m); err != nil {
			t.Fatalf("CreateProviderModel: %v", err)
		}
		for _, badURL := range []string{
			"https://upstream.example/custom?token=1",
			"https://user@upstream.example/custom",
			"https://upstream.example/custom#frag",
			"ftp://upstream.example/custom",
		} {
			_, err := store.UpdateProviderModel(ctx, m.ID, map[string]any{"url": badURL})
			if err == nil || !model.IsValidationError(err) {
				t.Fatalf("UpdateProviderModel url=%q error = %v, want ValidationError", badURL, err)
			}
		}
		got, err := store.GetProviderModel(ctx, m.ID)
		if err != nil {
			t.Fatalf("GetProviderModel: %v", err)
		}
		if got.URL != m.URL {
			t.Fatalf("url after rejected update = %q, want %q", got.URL, m.URL)
		}
		if _, err := store.UpdateProviderModel(ctx, m.ID, map[string]any{"url": "https://upstream.example/new"}); err != nil {
			t.Fatalf("UpdateProviderModel valid url: %v", err)
		}
	})

	t.Run("update protocols and url together validates merged pair", func(t *testing.T) {
		m := &model.AIModel{
			Provider:  "test-provider",
			ModelID:   "m-both",
			ModelName: "both",
			URL:       "https://upstream.example/custom",
			Protocols: []string{protocol.TypeCustomPassthrough},
			QuotaDay:  -1,
			Enabled:   true,
		}
		if err := store.CreateProviderModel(ctx, m); err != nil {
			t.Fatalf("CreateProviderModel: %v", err)
		}
		if _, err := store.UpdateProviderModel(ctx, m.ID, map[string]any{
			"protocol_type": model.ProtocolList{model.ModelTypeOpenAI}.JSON(),
			"url":           "https://upstream.example/v1?token=1",
		}); err != nil {
			t.Fatalf("UpdateProviderModel to non-custom: %v", err)
		}
		if _, err := store.UpdateProviderModel(ctx, m.ID, map[string]any{
			"protocol_type": model.ProtocolList{protocol.TypeCustomPassthrough}.JSON(),
			"url":           "https://upstream.example/v1?token=1",
		}); err == nil || !model.IsValidationError(err) {
			t.Fatalf("UpdateProviderModel to custom with invalid url error = %v, want ValidationError", err)
		}
	})
}

// TestAddProviderModelVariant_CustomPassthroughURLValidation 覆盖为 custom-passthrough 模型组
// 添加变体时在 store 层校验变体 URL：非法返回参数校验错误且不落库，合法可创建。
func TestAddProviderModelVariant_CustomPassthroughURLValidation(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	rep := &model.AIModel{
		Provider: "test-provider", ModelID: "m-custom-variant", ModelName: "variant",
		URL: "https://upstream.example/api", Protocols: []string{protocol.TypeCustomPassthrough},
		QuotaDay: -1, Enabled: true,
	}
	if err := store.CreateProviderModel(ctx, rep); err != nil {
		t.Fatalf("CreateProviderModel: %v", err)
	}
	if _, err := store.AddProviderModelVariant(ctx, rep.ID, 2, "https://upstream.example/api?token=1", true); err == nil || !model.IsValidationError(err) {
		t.Fatalf("AddProviderModelVariant invalid url error = %v, want validation error", err)
	}
	rows, err := store.ListProviderModelGroup(ctx, rep.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("group rows after rejected variant = %d err=%v, want 1", len(rows), err)
	}
	created, err := store.AddProviderModelVariant(ctx, rep.ID, 2, "https://upstream.example/api-v2", true)
	if err != nil {
		t.Fatalf("AddProviderModelVariant valid url: %v", err)
	}
	if created.URL != "https://upstream.example/api-v2" || len(created.Protocols) != 1 ||
		created.Protocols[0] != protocol.TypeCustomPassthrough {
		t.Fatalf("created variant = %+v, want custom variant at api-v2", created)
	}
}

// TestCreateProviderModelWithAutoServiceModel_CustomPassthroughURLValidation 覆盖自动服务模型
// 创建路径的纵深防御：store 层同样拒绝非法 custom-passthrough URL 且不落库。
func TestCreateProviderModelWithAutoServiceModel_CustomPassthroughURLValidation(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	m := &model.AIModel{
		Provider: "test-provider", ModelID: "m-auto-custom-bad", ModelName: "auto-bad",
		URL: "https://upstream.example/api?token=1", Protocols: []string{protocol.TypeCustomPassthrough},
		QuotaDay: -1, Enabled: true,
	}
	if err := store.CreateProviderModelWithAutoServiceModel(ctx, m, nil); err == nil || !model.IsValidationError(err) {
		t.Fatalf("CreateProviderModelWithAutoServiceModel error = %v, want validation error", err)
	}
	if rows, err := store.ListProviderModels(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("provider models after rejected create = %d err=%v, want 0", len(rows), err)
	}
	valid := &model.AIModel{
		Provider: "test-provider", ModelID: "m-auto-custom-good", ModelName: "auto-good",
		URL: "https://upstream.example/api", Protocols: []string{protocol.TypeCustomPassthrough},
		QuotaDay: -1, Enabled: true,
	}
	if err := store.CreateProviderModelWithAutoServiceModel(ctx, valid, nil); err != nil {
		t.Fatalf("CreateProviderModelWithAutoServiceModel valid url: %v", err)
	}
}
