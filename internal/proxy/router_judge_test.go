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

// 本文件钉住「服务模型作判定模型」的运行时解析契约：
// 启用中的 down 行按其 routing_strategy 递归解析到匹配协议族的叶子 up 行，
// 停用行报既有 disabled 文案，环与深度守卫由现有解析链负责。

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"aigate/internal/model"
	"aigate/internal/proxy"
)

// createServiceModel 入库一个启用服务模型，指定策略与参数。
func createServiceModel(t *testing.T, store *model.Store, name, strategy, args string) *model.AIModel {
	t.Helper()
	svc := &model.AIModel{
		Name:                name,
		Enabled:             true,
		RoutingStrategy:     strategy,
		RoutingStrategyArgs: args,
	}
	if err := store.CreateServiceModel(ctx(), svc); err != nil {
		t.Fatalf("create service model %q: %v", name, err)
	}
	return svc
}

// TestRouteChatThroughDownServiceModel：llm 判定模型为简单策略服务模型时，解析到 chat 上游。
func TestRouteChatThroughDownServiceModel(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, routeChatJudgeBody))
	up := mustCreateProviderModel(t, e.store, newProviderModel("judge-chat", e.upstream.URL+"/v1"))
	down := createServiceModel(t, e.store, "judge-down", "simple-shuffle", "{}")
	mustAddTarget(t, e.store, down.ID, up.ID, 0)

	content, err := e.handler.RouteChat(t.Context(), 0, down.ID, "sys", "user", time.Second)
	if err != nil {
		t.Fatalf("RouteChat through down service model error = %v", err)
	}
	if content != `{"choice":"candidate-a"}` {
		t.Fatalf("content = %q, want %q", content, `{"choice":"candidate-a"}`)
	}
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

// TestDecideThroughDownServiceModel：decision 判定模型为简单策略服务模型时，解析到 decision 上游。
func TestDecideThroughDownServiceModel(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK,
		`{"model":"decider","answers":[{"type":"choice","name":"auto","choice":"x"}]}`))
	up := newProviderModel("up-decider", e.upstream.URL+"/v1")
	up.Protocols = []string{model.ModelTypeDecisions}
	up.BillingMode = model.BillingModeInputOnly
	mustCreateProviderModel(t, e.store, up)
	down := createServiceModel(t, e.store, "decide-down", "simple-shuffle", "{}")
	mustAddTarget(t, e.store, down.ID, up.ID, 0)

	choice, err := e.handler.Decide(t.Context(), 0, down.ID, "state",
		[]proxy.DecisionOption{{Value: "x"}}, time.Second)
	if err != nil {
		t.Fatalf("Decide through down service model error = %v", err)
	}
	if choice != "x" {
		t.Fatalf("choice = %q, want x", choice)
	}
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

// TestRouteChatRejectsDownServiceModelWithWrongProtocol：
// llm 判定服务模型只有 decision 上游时无可匹配候选，报错且不发上游请求。
func TestRouteChatRejectsDownServiceModelWithWrongProtocol(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	up := newProviderModel("judge-decisions", e.upstream.URL+"/v1")
	up.Protocols = []string{model.ModelTypeDecisions}
	mustCreateProviderModel(t, e.store, up)
	down := createServiceModel(t, e.store, "judge-wrong-protocol", "simple-shuffle", "{}")
	mustAddTarget(t, e.store, down.ID, up.ID, 0)

	_, err := e.handler.RouteChat(t.Context(), 0, down.ID, "sys", "user", time.Second)
	if !errors.Is(err, model.ErrNoUsableTarget) {
		t.Fatalf("RouteChat(wrong-protocol down) error = %v, want ErrNoUsableTarget", err)
	}
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

// TestRouteChatRejectsDisabledDownServiceModel：停用的 down 判定模型报既有 disabled 文案。
func TestRouteChatRejectsDisabledDownServiceModel(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	up := mustCreateProviderModel(t, e.store, newProviderModel("judge-chat-disabled", e.upstream.URL+"/v1"))
	down := createServiceModel(t, e.store, "judge-down-disabled", "simple-shuffle", "{}")
	mustAddTarget(t, e.store, down.ID, up.ID, 0)
	if _, err := e.store.UpdateServiceModel(ctx(), down.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable service model: %v", err)
	}

	_, err := e.handler.RouteChat(t.Context(), 0, down.ID, "sys", "user", time.Second)
	if err == nil || !strings.Contains(err.Error(), wantRouteChatDisabledMsg) {
		t.Fatalf("RouteChat(disabled down) error = %v, want %q", err, wantRouteChatDisabledMsg)
	}
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

// TestDecideRejectsDisabledDownServiceModel：停用的 down 判定模型报既有 disabled 文案。
func TestDecideRejectsDisabledDownServiceModel(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	up := newProviderModel("decider-disabled", e.upstream.URL+"/v1")
	up.Protocols = []string{model.ModelTypeDecisions}
	up.BillingMode = model.BillingModeInputOnly
	mustCreateProviderModel(t, e.store, up)
	down := createServiceModel(t, e.store, "decide-down-disabled", "simple-shuffle", "{}")
	mustAddTarget(t, e.store, down.ID, up.ID, 0)
	if _, err := e.store.UpdateServiceModel(ctx(), down.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable service model: %v", err)
	}

	_, err := e.handler.Decide(t.Context(), 0, down.ID, "state",
		[]proxy.DecisionOption{{Value: "x"}}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "decision model is disabled") {
		t.Fatalf("Decide(disabled down) error = %v, want decision model is disabled", err)
	}
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

// TestRouteChatRejectsJudgeCycle：判定服务模型沿候选边回指自身时返回环错误。
func TestRouteChatRejectsJudgeCycle(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	downA := createServiceModel(t, e.store, "judge-cycle-a", "simple-shuffle", "{}")
	downB := createServiceModel(t, e.store, "judge-cycle-b", "simple-shuffle", "{}")
	mustAddTarget(t, e.store, downA.ID, downB.ID, 0)
	mustAddTarget(t, e.store, downB.ID, downA.ID, 0)

	_, err := e.handler.RouteChat(t.Context(), 0, downA.ID, "sys", "user", time.Second)
	if !errors.Is(err, model.ErrRoutingLoop) {
		t.Fatalf("RouteChat(judge cycle) error = %v, want ErrRoutingLoop", err)
	}
	if got := e.rec.Calls(); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}
