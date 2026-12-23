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

// keyword 路由的派生候选边联动：创建/更新/策略切换与导入路径的校验与落库。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aigate/internal/model"
)

// targetResp 是 GET /admin/service-models/{id}/targets 的边表示。
type targetResp struct {
	ProviderModelID uint   `json:"provider_model_id"`
	Priority        int    `json:"priority"`
	Enabled         bool   `json:"enabled"`
	Tier            string `json:"tier"`
}

func listTargets(t *testing.T, srv *httptest.Server, token string, svcID uint) []targetResp {
	t.Helper()
	status, body := doRequest(t, srv, http.MethodGet, "/admin/service-models/"+itoa(svcID)+"/targets", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	return mustDecode[struct {
		Targets []targetResp `json:"targets"`
	}](t, body).Targets
}

func keywordRulesArgs(rules ...[2]uint) string {
	parts := make([]string, 0, len(rules))
	for _, rule := range rules {
		parts = append(parts, `{"keywords":["k`+itoa(rule[0])+`"],"provider_model_id":`+itoa(rule[1])+`}`)
	}
	return `{"rules":[` + strings.Join(parts, ",") + `]}`
}

func TestCreateKeywordRouteDerivesTargets(t *testing.T) {
	srv, token := newRealProxyAdminServer(t)
	upA := createModel(t, srv, token, "kw-a", model.ModelTypeOpenAI)
	upB := createModel(t, srv, token, "kw-b", model.ModelTypeOpenAI)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/service-models", token, map[string]any{
		"name": "kw-derive", "routing_strategy": "keyword",
		"routing_strategy_args": `{"rules":[` +
			`{"keywords":["a"],"provider_model_id":` + itoa(upA) + `},` +
			`{"keywords":["b"],"provider_model_id":` + itoa(upB) + `},` +
			`{"keywords":["c"],"provider_model_id":` + itoa(upA) + `}]}`,
	})
	assertStatus(t, status, http.StatusCreated, body)
	svc := mustDecode[serviceModelResp](t, body)

	targets := listTargets(t, srv, token, svc.ID)
	if len(targets) != 2 ||
		targets[0].ProviderModelID != upA || targets[0].Priority != 0 ||
		targets[1].ProviderModelID != upB || targets[1].Priority != 1 {
		t.Fatalf("targets = %+v, want [%d(%d) %d(%d)]", targets, upA, 0, upB, 1)
	}
}

func TestUpdateKeywordRouteReordersTargets(t *testing.T) {
	srv, token := newRealProxyAdminServer(t)
	upA := createModel(t, srv, token, "kw-order-a", model.ModelTypeOpenAI)
	upB := createModel(t, srv, token, "kw-order-b", model.ModelTypeOpenAI)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/service-models", token, map[string]any{
		"name": "kw-order", "routing_strategy": "keyword",
		"routing_strategy_args": keywordRulesArgs([2]uint{1, upA}, [2]uint{2, upB}),
	})
	assertStatus(t, status, http.StatusCreated, body)
	svc := mustDecode[serviceModelResp](t, body)

	status, body = doRequest(t, srv, http.MethodPut, "/admin/service-models/"+itoa(svc.ID), token, map[string]any{
		"routing_strategy":      "keyword",
		"routing_strategy_args": keywordRulesArgs([2]uint{3, upB}, [2]uint{4, upA}),
	})
	assertStatus(t, status, http.StatusOK, body)

	targets := listTargets(t, srv, token, svc.ID)
	if len(targets) != 2 ||
		targets[0].ProviderModelID != upB || targets[0].Priority != 0 ||
		targets[1].ProviderModelID != upA || targets[1].Priority != 1 {
		t.Fatalf("targets = %+v, want [%d(%d) %d(%d)]", targets, upB, 0, upA, 1)
	}
}

func TestSwitchKeywordRouteToManualKeepsDerivedTargets(t *testing.T) {
	srv, token := newRealProxyAdminServer(t)
	upA := createModel(t, srv, token, "kw-switch-a", model.ModelTypeOpenAI)
	upB := createModel(t, srv, token, "kw-switch-b", model.ModelTypeOpenAI)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/service-models", token, map[string]any{
		"name": "kw-switch", "routing_strategy": "keyword",
		"routing_strategy_args": keywordRulesArgs([2]uint{1, upA}, [2]uint{2, upB}),
	})
	assertStatus(t, status, http.StatusCreated, body)
	svc := mustDecode[serviceModelResp](t, body)

	status, body = doRequest(t, srv, http.MethodPut, "/admin/service-models/"+itoa(svc.ID), token, map[string]any{
		"routing_strategy":      "simple-shuffle",
		"routing_strategy_args": `{}`,
	})
	assertStatus(t, status, http.StatusOK, body)

	targets := listTargets(t, srv, token, svc.ID)
	if len(targets) != 2 || targets[0].ProviderModelID != upA || targets[1].ProviderModelID != upB {
		t.Fatalf("targets = %+v, want [%d %d]", targets, upA, upB)
	}
}

func TestUpdateSimpleRouteKeepsManualTargets(t *testing.T) {
	srv, token := newRealProxyAdminServer(t)
	upA := createModel(t, srv, token, "simple-a", model.ModelTypeOpenAI)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/service-models", token, map[string]any{
		"name": "simple-manual", "routing_strategy": "simple-shuffle",
	})
	assertStatus(t, status, http.StatusCreated, body)
	svc := mustDecode[serviceModelResp](t, body)

	status, body = doRequest(t, srv, http.MethodPost, "/admin/service-models/"+itoa(svc.ID)+"/targets", token, map[string]any{
		"provider_model_id": upA, "priority": 5,
	})
	assertStatus(t, status, http.StatusCreated, body)

	status, body = doRequest(t, srv, http.MethodPut, "/admin/service-models/"+itoa(svc.ID), token, map[string]any{
		"routing_strategy_args": `{"weights":{"` + itoa(upA) + `":3},"default_weight":1}`,
	})
	assertStatus(t, status, http.StatusOK, body)

	targets := listTargets(t, srv, token, svc.ID)
	if len(targets) != 1 || targets[0].ProviderModelID != upA || targets[0].Priority != 5 {
		t.Fatalf("targets = %+v, want single [%d(5)]", targets, upA)
	}
}

func TestKeywordRouteValidationRejectsBadTarget(t *testing.T) {
	srv, token := newRealProxyAdminServer(t)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/service-models", token, map[string]any{
		"name": "kw-bad-target", "routing_strategy": "keyword",
		"routing_strategy_args": `{"rules":[{"keywords":["x"],"provider_model_id":999999}]}`,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body=%s)", status, body)
	}
	if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, "rule target upstream model 999999 not found") {
		t.Errorf("message = %q, want it to contain rule target upstream model 999999 not found", msg)
	}
	status, body = doRequest(t, srv, http.MethodGet, "/admin/service-models", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	list := mustDecode[serviceModelListResp](t, body)
	for _, svc := range list.ServiceModels {
		if svc.Name == "kw-bad-target" {
			t.Fatalf("service model kw-bad-target should not have been created")
		}
	}

	status, body = doRequest(t, srv, http.MethodPost, "/admin/service-models", token, map[string]any{
		"name": "kw-self-target", "routing_strategy": "simple-shuffle",
	})
	assertStatus(t, status, http.StatusCreated, body)
	svc := mustDecode[serviceModelResp](t, body)

	status, body = doRequest(t, srv, http.MethodPut, "/admin/service-models/"+itoa(svc.ID), token, map[string]any{
		"routing_strategy":      "keyword",
		"routing_strategy_args": `{"rules":[{"keywords":["x"],"provider_model_id":` + itoa(svc.ID) + `}]}`,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("PUT self target status = %d, want 400 (body=%s)", status, body)
	}
	if msg := decodeError(t, body).Error.Message; !strings.Contains(msg, "rule target cannot be the router itself") {
		t.Errorf("PUT self target message = %q, want it to contain rule target cannot be the router itself", msg)
	}
}

func TestKeywordRouteAllowsDisabledUpstream(t *testing.T) {
	srv, store, token := newRealProxyAdminServerWithStore(t)
	up := &model.AIModel{
		Provider: "mock", ModelID: "kw-disabled", ModelName: "kw-disabled",
		URL: "https://upstream.example/v1", Protocols: []string{model.ModelTypeOpenAI},
		QuotaDay: -1, Enabled: false,
	}
	if err := store.CreateProviderModel(context.Background(), up); err != nil {
		t.Fatalf("create disabled upstream: %v", err)
	}

	status, body := doRequest(t, srv, http.MethodPost, "/admin/service-models", token, map[string]any{
		"name": "kw-disabled-route", "routing_strategy": "keyword",
		"routing_strategy_args": `{"rules":[{"keywords":["x"],"provider_model_id":` + itoa(up.ID) + `}]}`,
	})
	assertStatus(t, status, http.StatusCreated, body)
	svc := mustDecode[serviceModelResp](t, body)

	targets := listTargets(t, srv, token, svc.ID)
	if len(targets) != 1 || targets[0].ProviderModelID != up.ID || !targets[0].Enabled {
		t.Fatalf("targets = %+v, want single enabled [%d]", targets, up.ID)
	}
}

func TestImportKeywordRouteDerivesTargetsAndSkipsExplicitTargets(t *testing.T) {
	srv, token := newRealProxyAdminServer(t)
	up := createModel(t, srv, token, "kw-import-up", model.ModelTypeOpenAI)

	payload := map[string]any{
		"dry_run": false,
		"service_models": []map[string]any{ // renamed:asserts-absence
			{"name": "kw-import-route", "routing_strategy": "keyword",
				"routing_strategy_args": `{"rules":[{"keywords":["refund"],"provider_model_id":` + itoa(up) + `}]}`},
		},
		"targets": []map[string]any{
			{"service_model": "kw-import-route", "provider": "mock", "model_id": "kw-import-up"},
		},
	}
	resp, body := runImport(t, srv, token, payload)
	if d := findDetail(t, resp, "service_model", "kw-import-route"); d.Action != "created" {
		t.Errorf("service_model detail = %+v, want created", d)
	}
	targetDetail := findDetail(t, resp, "target", "kw-import-route→mock/kw-import-up")
	if targetDetail.Action != "skipped" {
		t.Errorf("target detail = %+v, want skipped", targetDetail)
	}
	if targetDetail.Message != "candidate targets are derived from keyword rules" {
		t.Errorf("target message = %q, want derived skip message", targetDetail.Message)
	}
	if resp.Summary.Errors != 0 {
		t.Errorf("summary errors = %d, want 0 (body=%s)", resp.Summary.Errors, body)
	}

	status, body := doRequest(t, srv, http.MethodGet, "/admin/service-models", token, nil)
	assertStatus(t, status, http.StatusOK, body)
	list := mustDecode[serviceModelListResp](t, body)
	var svcID uint
	for _, svc := range list.ServiceModels {
		if svc.Name == "kw-import-route" {
			svcID = svc.ID
		}
	}
	if svcID == 0 {
		t.Fatal("imported service model kw-import-route not found")
	}
	targets := listTargets(t, srv, token, svcID)
	if len(targets) != 1 || targets[0].ProviderModelID != up || targets[0].Priority != 0 || !targets[0].Enabled {
		t.Fatalf("targets = %+v, want rule-derived single enabled [%d]", targets, up)
	}
}
