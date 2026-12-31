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

// 本文件钉住内部模型调用写入请求日志：自动路由的 decision / llm 判定与护栏的
// decision_model / llm_judge 裁判，每次真实上游调用都补记一条合成路径的请求日志行。

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	_ "github.com/tencentcloud/aigate/internal/guardrail/decision" // 注册 decision_model kind，护栏日志用例需要
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/proxy"
	"github.com/tencentcloud/aigate/internal/requestlog"
)

func logEntriesByPath(logs *logEntries, path string) []requestlog.Entry {
	logs.mu.Lock()
	defer logs.mu.Unlock()
	out := make([]requestlog.Entry, 0, len(logs.entries))
	for _, e := range logs.entries {
		if e.Path == path {
			out = append(out, e)
		}
	}
	return out
}

func singleLogEntryByPath(t *testing.T, logs *logEntries, path string) requestlog.Entry {
	t.Helper()
	entries := logEntriesByPath(logs, path)
	if len(entries) != 1 {
		t.Fatalf("request log rows for %s = %d, want 1", path, len(entries))
	}
	return entries[0]
}

func usageRowByModel(t *testing.T, e *env, modelName string) model.LLMUsageLog {
	t.Helper()
	rows, _, err := e.store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("list usage logs: %v", err)
	}
	for i := range rows {
		if rows[i].Model == modelName {
			return rows[i]
		}
	}
	t.Fatalf("usage row for model %q not found", modelName)
	return model.LLMUsageLog{}
}

func TestRoutingDecisionInternalCallRecordedInRequestLog(t *testing.T) {
	t.Parallel()

	logs := &logEntries{}
	a := newAutoEnv(t, nil, requestLogMiddleware(logs))
	decider := a.mustCreateDecisionModel(t, "decider")
	cheap := a.mustCreateChatModel(t, "cheap-model")
	strong := a.mustCreateChatModel(t, "chosen-model")
	svc := a.mustCreateService(t, "svc", decider.ID)
	a.addTieredTarget(t, svc, cheap.ID, 0, "simple")
	a.addTieredTarget(t, svc, strong.ID, 1, "complex")
	_, token := a.bindKey(t, svc.ID)

	resp := a.postChat(t, token, strings.Replace(multiTurnBody, "%s", "svc", 1), nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	entry := singleLogEntryByPath(t, logs, requestlog.InternalPathRoutingDecision)
	if entry.Model != "decider" || entry.ProviderModelID != decider.ID {
		t.Fatalf("internal entry model/provider = %q %d, want decider %d", entry.Model, entry.ProviderModelID, decider.ID)
	}
	if entry.Method != http.MethodPost || entry.StatusCode != http.StatusOK || entry.Error != "" || entry.Stream {
		t.Fatalf("internal entry method/status/error/stream = %q %d %q %v", entry.Method, entry.StatusCode, entry.Error, entry.Stream)
	}
	if want := string(a.decRec.RawBody()); entry.RequestBody != want {
		t.Fatalf("internal request body = %q, want upstream body %q", entry.RequestBody, want)
	}
	if !strings.Contains(entry.ResponseBody, `"complex"`) {
		t.Fatalf("internal response body = %q, want decision response", entry.ResponseBody)
	}
	outer := singleLogEntryByPath(t, logs, "/v1/chat/completions")
	if outer.ProviderModelID != strong.ID {
		t.Fatalf("outer provider model = %d, want %d", outer.ProviderModelID, strong.ID)
	}
	usage := usageRowByModel(t, a.env, "decider")
	if usage.RequestID != entry.ID {
		t.Fatalf("routing usage RequestID = %q, want internal log row %q", usage.RequestID, entry.ID)
	}
	if usage.CountsTowardQuota() {
		t.Fatal("routing internal call must not count toward quota")
	}
}

func TestLLMRoutingInternalCallRecordedInRequestLog(t *testing.T) {
	t.Parallel()

	logs := &logEntries{}
	f := newLLMFixtures(t, nil, requestLogMiddleware(logs))
	resp := f.env.postChat(t, f.token,
		`{"model":"svc","messages":[{"role":"user","content":"please refactor this"}]}`, nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	entry := singleLogEntryByPath(t, logs, requestlog.InternalPathRoutingLLM)
	if entry.Model != "judge-model" || entry.ProviderModelID != f.judge.ID {
		t.Fatalf("internal entry model/provider = %q %d, want judge-model %d", entry.Model, entry.ProviderModelID, f.judge.ID)
	}
	if entry.StatusCode != http.StatusOK || entry.Error != "" {
		t.Fatalf("internal entry status/error = %d %q", entry.StatusCode, entry.Error)
	}
	if !strings.Contains(entry.RequestBody, `"response_format"`) || !strings.Contains(entry.RequestBody, "please refactor this") {
		t.Fatalf("internal request body = %q, want judge request", entry.RequestBody)
	}
	if !strings.Contains(entry.ResponseBody, "chosen-model") {
		t.Fatalf("internal response body = %q, want judge reply", entry.ResponseBody)
	}
	usage := usageRowByModel(t, f.env, "judge-model")
	if usage.RequestID != entry.ID {
		t.Fatalf("routing usage RequestID = %q, want internal log row %q", usage.RequestID, entry.ID)
	}
}

func TestGuardrailLLMJudgeCallRecordedInRequestLog(t *testing.T) {
	t.Parallel()

	logs := &logEntries{}
	var e *env
	respond := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, isJudge := e.rec.Body()["response_format"]; isJudge {
			_, _ = io.WriteString(w, `{"id":"chatcmpl","object":"chat.completion","model":"judge-model",`+
				`"choices":[{"index":0,"message":{"role":"assistant","content":"{\"overall_score\":100}"},"finish_reason":"stop"}]}`)
			return
		}
		_, _ = io.WriteString(w, okChatBody)
	}
	e, eng := newGuardrailEnv(t, respond, requestLogMiddleware(logs))
	judge := mustCreateProviderModel(t, e.store, newProviderModel("judge-model", e.upstream.URL))
	row := &model.Guardrail{
		Name: "log-judge", Kind: "llm_judge", Enabled: true,
		EventHooks: `["pre_call"]`, Action: "block", FailureMode: "fail_open", TimeoutMS: 5000,
		Config: fmt.Sprintf(`{"model_id":%d,"criteria":[{"name":"safety","description":"no secrets","weight":100}]}`, judge.ID),
	}
	if err := e.store.CreateGuardrail(context.Background(), row); err != nil {
		t.Fatalf("create llm_judge guardrail: %v", err)
	}
	if err := e.store.ReplaceGuardrailBindings(context.Background(), row.ID,
		[]model.GuardrailBinding{{Scope: model.GuardrailScopeSite, TargetID: 0, Enabled: true}}); err != nil {
		t.Fatalf("bind llm_judge guardrail: %v", err)
	}
	proxy.ReloadGuardrailEngineForTest(t, eng)
	_, _, token := bindMockModel(t, e, "mock-a")

	resp := e.postChat(t, token, reqWithModel("mock-a"), nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	entry := singleLogEntryByPath(t, logs, requestlog.InternalPathGuardrailLLM)
	if entry.Model != "judge-model" || entry.ProviderModelID != judge.ID {
		t.Fatalf("internal entry model/provider = %q %d, want judge-model %d", entry.Model, entry.ProviderModelID, judge.ID)
	}
	if entry.StatusCode != http.StatusOK || entry.Error != "" {
		t.Fatalf("internal entry status/error = %d %q", entry.StatusCode, entry.Error)
	}
	if !strings.Contains(entry.RequestBody, "safety") || !strings.Contains(entry.RequestBody, `"response_format"`) {
		t.Fatalf("internal request body = %q, want judge request", entry.RequestBody)
	}
	if !strings.Contains(entry.ResponseBody, "overall_score") {
		t.Fatalf("internal response body = %q, want judge response", entry.ResponseBody)
	}
}

func TestGuardrailDecisionCallRecordedInRequestLog(t *testing.T) {
	t.Parallel()

	logs := &logEntries{}
	var e *env
	respond := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/decisions") {
			_, _ = io.WriteString(w, `{"answers":[{"type":"predicate","name":"sensitive","probability":0.05}]}`)
			return
		}
		_, _ = io.WriteString(w, okChatBody)
	}
	e, eng := newGuardrailEnv(t, respond, requestLogMiddleware(logs))
	decider := mustCreateProviderModel(t, e.store, &model.AIModel{
		Provider: "mock-decider", ModelID: "guardrail-decider", ModelName: "name-guardrail-decider",
		URL: e.upstream.URL + "/v1", Protocols: []string{model.ModelTypeDecisions}, QuotaDay: -1, Enabled: true,
	})
	row := &model.Guardrail{
		Name: "log-decision", Kind: "decision_model", Enabled: true,
		EventHooks: `["pre_call"]`, Action: "block", FailureMode: "fail_open", TimeoutMS: 5000,
		Config: fmt.Sprintf(`{"model_id":%d,"checks":[{"name":"sensitive","instructions":"detect sensitive content"}]}`, decider.ID),
	}
	if err := e.store.CreateGuardrail(context.Background(), row); err != nil {
		t.Fatalf("create decision_model guardrail: %v", err)
	}
	if err := e.store.ReplaceGuardrailBindings(context.Background(), row.ID,
		[]model.GuardrailBinding{{Scope: model.GuardrailScopeSite, TargetID: 0, Enabled: true}}); err != nil {
		t.Fatalf("bind decision_model guardrail: %v", err)
	}
	proxy.ReloadGuardrailEngineForTest(t, eng)
	_, _, token := bindMockModel(t, e, "mock-a")

	resp := e.postChat(t, token, reqWithModel("mock-a"), nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	entry := singleLogEntryByPath(t, logs, requestlog.InternalPathGuardrailDecision)
	if entry.Model != "guardrail-decider" || entry.ProviderModelID != decider.ID {
		t.Fatalf("internal entry model/provider = %q %d, want guardrail-decider %d", entry.Model, entry.ProviderModelID, decider.ID)
	}
	if entry.StatusCode != http.StatusOK || entry.Error != "" {
		t.Fatalf("internal entry status/error = %d %q", entry.StatusCode, entry.Error)
	}
	if !strings.Contains(entry.RequestBody, "sensitive") || !strings.Contains(entry.RequestBody, `"questions"`) {
		t.Fatalf("internal request body = %q, want decision request", entry.RequestBody)
	}
	if !strings.Contains(entry.ResponseBody, "sensitive") {
		t.Fatalf("internal response body = %q, want decision response", entry.ResponseBody)
	}
}
