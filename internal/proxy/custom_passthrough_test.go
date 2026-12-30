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
	"fmt"
	"net/http"
	"testing"

	"aigate/internal/model"
	"aigate/internal/protocol"
	"aigate/internal/proxy"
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
