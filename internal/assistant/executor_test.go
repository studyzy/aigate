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

package assistant_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/openapispec"
)

// execTestCatalog 构造覆盖读、写、敏感读、文件输出与用户路由的人工目录。
func execTestCatalog() *assistant.Catalog {
	ops := map[string]assistant.OpMeta{
		"get_item": {
			ID: "get_item", Method: "get", Path: "/admin/items/{id}", Group: "items", ReadOnly: true,
			Params: []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
		},
		"create_item": {
			ID: "create_item", Method: "post", Path: "/admin/items", Group: "items", ReadOnly: false,
			Body: &openapispec.OpenAPIBody{
				Required:      []string{"name"},
				Properties:    []string{"name"},
				PropertyTypes: map[string]string{"name": "string"},
			},
		},
		"get_request_logs": {
			ID: "get_request_logs", Method: "get", Path: "/admin/request-logs", Group: "request-logs",
			ReadOnly: true, SensitiveRead: true,
		},
		"export_usage": {
			ID: "export_usage", Method: "get", Path: "/admin/usage/export", Group: "usage", ReadOnly: true,
			FileOutput: true,
			Params: []openapispec.OpenAPIParam{
				{In: "query", Name: "format", Type: "string"},
				{In: "query", Name: "user_id", Type: "string"},
			},
		},
		"get_user_me": {
			ID: "get_user_me", Method: "get", Path: "/api/user/me", Group: "user", ReadOnly: true,
		},
	}
	return &assistant.Catalog{
		Ops: ops,
		Groups: []assistant.Group{
			{Name: "items", Tools: []assistant.OpMeta{ops["create_item"], ops["get_item"]}},
			{Name: "request-logs", Tools: []assistant.OpMeta{ops["get_request_logs"]}},
			{Name: "usage", Tools: []assistant.OpMeta{ops["export_usage"]}},
		},
	}
}

// execBuildInvocation 通过公开入口构造规范化调用。
func execBuildInvocation(t *testing.T, cat *assistant.Catalog, raw string) *assistant.Invocation {
	t.Helper()
	inv, err := assistant.BuildInvocation(cat, []byte(raw))
	if err != nil {
		t.Fatalf("BuildInvocation(%s) 失败: %v", raw, err)
	}
	return inv
}

// execRunInfo 返回测试默认运行上下文。
func execRunInfo() assistant.RunInfo {
	return assistant.RunInfo{
		AdminID:       7,
		AdminUsername: "admin7",
		SessionID:     "sess-1",
		RunID:         "run-1",
		Mode:          "manual",
		AuthHeaders:   http.Header{"Authorization": []string{"Bearer run-token"}},
	}
}

// execCtx 构造携带运行上下文的背景 context。
func execCtx(info assistant.RunInfo) context.Context {
	return assistant.WithRunInfo(context.Background(), info)
}

// execFinishCall 记录一次授权收尾调用。
type execFinishCall struct {
	ApprovalID string
	Executed   bool
	HTTPStatus int
}

// execFakeGrant 是 GrantChecker 的测试替身。
type execFakeGrant struct {
	mu           sync.Mutex
	consumeCalls int
	consumeID    string
	consumeErr   error
	finishCalls  []execFinishCall
}

func (g *execFakeGrant) Consume(_ context.Context, _ *assistant.Invocation) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.consumeCalls++
	return g.consumeID, g.consumeErr
}

func (g *execFakeGrant) Finish(_ context.Context, approvalID string, executed bool, httpStatus int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.finishCalls = append(g.finishCalls, execFinishCall{ApprovalID: approvalID, Executed: executed, HTTPStatus: httpStatus})
}

func (g *execFakeGrant) consumeCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.consumeCalls
}

func (g *execFakeGrant) finishes() []execFinishCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]execFinishCall, len(g.finishCalls))
	copy(out, g.finishCalls)
	return out
}

// execPublishedEvent 是发布事件的快照。
type execPublishedEvent struct {
	runID string
	ev    assistant.Event
}

// execFakeEvents 是 EventSink 的测试替身。
type execFakeEvents struct {
	mu     sync.Mutex
	events []execPublishedEvent
}

func (e *execFakeEvents) Publish(_ context.Context, runID string, ev assistant.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ev.Payload = append(json.RawMessage(nil), ev.Payload...)
	e.events = append(e.events, execPublishedEvent{runID: runID, ev: ev})
}

func (e *execFakeEvents) snapshot() []execPublishedEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]execPublishedEvent, len(e.events))
	copy(out, e.events)
	return out
}

// execStubMux 记录命中次数并执行测试处理函数。
type execStubMux struct {
	hits    atomic.Int32
	mu      sync.Mutex
	handler func(http.ResponseWriter, *http.Request)
}

func (m *execStubMux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.hits.Add(1)
	m.mu.Lock()
	h := m.handler
	m.mu.Unlock()
	if h != nil {
		h(w, r)
	}
}

func (m *execStubMux) count() int { return int(m.hits.Load()) }

// execAuditRows 读取全部工具调用台账行（按时间倒序）。
func execAuditRows(t *testing.T, store *model.Store) []model.AdminAuditLog {
	t.Helper()
	rows, total, err := store.ListAdminAuditLogs(context.Background(), model.AdminAuditLogFilter{
		ResourceType: model.AuditResourceAssistantToolInvocation,
		Page:         1,
		PageSize:     100,
	})
	if err != nil {
		t.Fatalf("读取审计台账失败: %v", err)
	}
	if int(total) != len(rows) {
		t.Fatalf("审计总数不一致: total=%d rows=%d", total, len(rows))
	}
	return rows
}

// execDecodeChanges 解码台账 ChangesJSON 为对象。
func execDecodeChanges(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("ChangesJSON 不是合法 JSON: %v (%s)", err, raw)
	}
	return out
}

// execDecodeBody 解码工具结果体为对象。
func execDecodeBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("结果体不是合法 JSON: %v (%s)", err, body)
	}
	return out
}

// execJSONSuccessHandler 返回固定 JSON 成功响应。
func execJSONSuccessHandler(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

func TestExecutorWriteWithoutGrantDenied(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`)
	cases := []struct {
		name       string
		approvals  assistant.GrantChecker
		ctx        context.Context
		wantDenied bool
	}{
		{
			name:      "nil approvals",
			approvals: nil,
			ctx:       execCtx(execRunInfo()),
		},
		{
			name:      "consume error",
			approvals: &execFakeGrant{consumeErr: errors.New("operation not approved")},
			ctx:       execCtx(execRunInfo()),
		},
		{
			name:      "consume error with context grant",
			approvals: &execFakeGrant{consumeErr: errors.New("operation not approved")},
			ctx:       assistant.WithApprovalGrant(execCtx(execRunInfo()), "ctx-grant"),
		},
		{
			name:      "nil approvals with context grant",
			approvals: nil,
			ctx:       assistant.WithApprovalGrant(execCtx(execRunInfo()), "ctx-grant"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newSessionTestStore(t)
			mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
			events := &execFakeEvents{}
			ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Events: events, Approvals: tc.approvals, Catalog: cat})
			res := ex.Execute(tc.ctx, inv)
			if mux.count() != 0 {
				t.Fatalf("未授权写操作不应发出 HTTP 请求, hits=%d", mux.count())
			}
			if res.StatusCode != 0 {
				t.Fatalf("未执行时 StatusCode 应为 0, got %d", res.StatusCode)
			}
			body := execDecodeBody(t, res.Body)
			if body["ok"] != false || body["error"] != "operation not approved" {
				t.Fatalf("拒绝结果体不符: %s", res.Body)
			}
			if len(events.snapshot()) != 0 {
				t.Fatalf("拒绝路径不应发布事件: %+v", events.snapshot())
			}
			rows := execAuditRows(t, store)
			if len(rows) != 1 {
				t.Fatalf("应写入一条审计台账, got %d", len(rows))
			}
			row := rows[0]
			if row.ActorID != 7 || row.ActorUsername != "admin7" {
				t.Fatalf("审计 actor 不符: %+v", row)
			}
			if row.Action != model.AuditActionAssistantInvoke || row.ResourceType != model.AuditResourceAssistantToolInvocation {
				t.Fatalf("审计 action/resource 不符: %+v", row)
			}
			if row.ResourceName != "create_item" || row.Method != "POST" || row.Path != "/admin/items" {
				t.Fatalf("审计 operation/method/path 不符: %+v", row)
			}
			if row.StatusCode != 0 || row.ClientIP != "" {
				t.Fatalf("审计状态码/ClientIP 不符: %+v", row)
			}
			changes := execDecodeChanges(t, row.ChangesJSON)
			if changes["outcome"] != "denied" || changes["http_status"] != float64(0) || changes["approval_id"] != "" {
				t.Fatalf("审计 changes 不符: %s", row.ChangesJSON)
			}
			if changes["operation"] != "create_item" || changes["session_id"] != "sess-1" || changes["run_id"] != "run-1" || changes["mode"] != "manual" {
				t.Fatalf("审计上下文不符: %s", row.ChangesJSON)
			}
			if res.AuditID != row.ID {
				t.Fatalf("AuditID 与台账行不一致: res=%d row=%d", res.AuditID, row.ID)
			}
		})
	}
}

func TestExecutorReadOnlyExecutesDirectly(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"get_item","arguments":{"path":{"id":5}}}`)
	store := newSessionTestStore(t)
	var gotPath, gotAuth string
	mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"item":{"id":5}}`))
	}}
	grant := &execFakeGrant{consumeID: "should-not-consume"}
	ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant, Catalog: cat})
	res := ex.Execute(execCtx(execRunInfo()), inv)
	if mux.count() != 1 {
		t.Fatalf("读操作应直接执行一次, hits=%d", mux.count())
	}
	if grant.consumeCount() != 0 || len(grant.finishes()) != 0 {
		t.Fatalf("只读操作不应调用 Consume/Finish: consume=%d finish=%+v", grant.consumeCount(), grant.finishes())
	}
	if gotPath != "/admin/items/5" {
		t.Fatalf("内层路径不符: %q", gotPath)
	}
	if gotAuth != "Bearer run-token" {
		t.Fatalf("Authorization 转发不符: %q", gotAuth)
	}
	if res.StatusCode != http.StatusOK || res.Redacted || res.Truncated {
		t.Fatalf("读结果标志不符: %+v", res)
	}
	body := execDecodeBody(t, res.Body)
	if body["ok"] != true {
		t.Fatalf("结果体不符: %s", res.Body)
	}
	rows := execAuditRows(t, store)
	if len(rows) != 1 {
		t.Fatalf("应写入一条台账, got %d", len(rows))
	}
	row := rows[0]
	if row.StatusCode != http.StatusOK || row.Method != "GET" || row.Path != "/admin/items/5" || row.ResourceName != "get_item" {
		t.Fatalf("台账行不符: %+v", row)
	}
	changes := execDecodeChanges(t, row.ChangesJSON)
	if changes["outcome"] != "ok" || changes["approval_id"] != "" || changes["http_status"] != float64(200) {
		t.Fatalf("台账 changes 不符: %s", row.ChangesJSON)
	}
	if duration, ok := changes["duration_ms"].(float64); !ok || duration < 0 {
		t.Fatalf("台账 duration_ms 应为非负数: %s", row.ChangesJSON)
	}
	if res.AuditID != row.ID {
		t.Fatalf("AuditID 不一致: res=%d row=%d", res.AuditID, row.ID)
	}
}

func TestExecutorSensitiveReadRequiresGrant(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"get_request_logs"}`)

	t.Run("denied without approvals", func(t *testing.T) {
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"items":[]}`)}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if mux.count() != 0 {
			t.Fatalf("敏感读无授权不应发出请求, hits=%d", mux.count())
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != false || body["error"] != "operation not approved" {
			t.Fatalf("敏感读拒绝结果不符: %s", res.Body)
		}
		rows := execAuditRows(t, store)
		if len(rows) != 1 || execDecodeChanges(t, rows[0].ChangesJSON)["outcome"] != "denied" {
			t.Fatalf("敏感读拒绝应记录 denied 台账: %+v", rows)
		}
	})

	t.Run("approved executes", func(t *testing.T) {
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"items":[]}`)}
		grant := &execFakeGrant{consumeID: "appr-sensitive"}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if mux.count() != 1 || res.StatusCode != http.StatusOK {
			t.Fatalf("敏感读获批后应执行一次: hits=%d res=%+v", mux.count(), res)
		}
		if grant.consumeCount() != 1 {
			t.Fatalf("Consume 应被调用一次, got %d", grant.consumeCount())
		}
		finishes := grant.finishes()
		if len(finishes) != 1 || finishes[0] != (execFinishCall{ApprovalID: "appr-sensitive", Executed: true, HTTPStatus: 200}) {
			t.Fatalf("Finish 调用不符: %+v", finishes)
		}
		rows := execAuditRows(t, store)
		if len(rows) != 1 {
			t.Fatalf("应写入一条台账, got %d", len(rows))
		}
		changes := execDecodeChanges(t, rows[0].ChangesJSON)
		if changes["approval_id"] != "appr-sensitive" || changes["outcome"] != "ok" {
			t.Fatalf("台账 changes 不符: %s", rows[0].ChangesJSON)
		}
	})
}

func TestExecutorGrantInvariantAndFinish(t *testing.T) {
	t.Run("context grant does not bypass Consume", func(t *testing.T) {
		requireGrant := assistant.WithApprovalGrant(context.Background(), "appr-1")
		got, ok := assistant.ApprovalGrantFrom(requireGrant)
		if !ok || got != "appr-1" {
			t.Fatalf("ApprovalGrantFrom 往返失败: %q %v", got, ok)
		}
		if _, ok := assistant.ApprovalGrantFrom(context.Background()); ok {
			t.Fatal("无授权 context 不应返回授权")
		}
		cat := execTestCatalog()
		inv := execBuildInvocation(t, cat, `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`)
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		grant := &execFakeGrant{consumeID: "consume-id"}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant, Catalog: cat})
		ctx := assistant.WithApprovalGrant(execCtx(execRunInfo()), "ctx-id")
		res := ex.Execute(ctx, inv)
		if grant.consumeCount() != 1 || mux.count() != 1 || res.StatusCode != 200 {
			t.Fatalf("Consume 必须被调用并执行: consume=%d hits=%d res=%+v", grant.consumeCount(), mux.count(), res)
		}
		finishes := grant.finishes()
		if len(finishes) != 1 || finishes[0].ApprovalID != "consume-id" || !finishes[0].Executed || finishes[0].HTTPStatus != 200 {
			t.Fatalf("Finish 应使用 Consume 返回的授权: %+v", finishes)
		}
		rows := execAuditRows(t, store)
		if execDecodeChanges(t, rows[0].ChangesJSON)["approval_id"] != "consume-id" {
			t.Fatalf("台账应记录 Consume 返回的授权: %s", rows[0].ChangesJSON)
		}
	})

	t.Run("router unavailable after consume finishes without success", func(t *testing.T) {
		cat := execTestCatalog()
		inv := execBuildInvocation(t, cat, `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`)
		store := newSessionTestStore(t)
		grant := &execFakeGrant{consumeID: "appr-bad"}
		ex := assistant.NewExecutor(assistant.ExecDeps{Store: store, Approvals: grant, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != 0 {
			t.Fatalf("失败路径 StatusCode 应为 0, got %d", res.StatusCode)
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != false || body["error"] != "operation router is unavailable" {
			t.Fatalf("结果体应为错误: %s", res.Body)
		}
		finishes := grant.finishes()
		if len(finishes) != 1 || finishes[0] != (execFinishCall{ApprovalID: "appr-bad", Executed: false, HTTPStatus: 0}) {
			t.Fatalf("消费授权后的不变量失败应 Finish(false, 0): %+v", finishes)
		}
		rows := execAuditRows(t, store)
		changes := execDecodeChanges(t, rows[0].ChangesJSON)
		if changes["outcome"] != "error" || changes["approval_id"] != "appr-bad" || changes["http_status"] != float64(0) {
			t.Fatalf("失败路径台账不符: %s", rows[0].ChangesJSON)
		}
	})

	t.Run("non 2xx still finishes with httptest status", func(t *testing.T) {
		cat := execTestCatalog()
		inv := execBuildInvocation(t, cat, `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`)
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
		}}
		grant := &execFakeGrant{consumeID: "appr-non2xx"}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != http.StatusInternalServerError {
			t.Fatalf("状态码不符: %+v", res)
		}
		finishes := grant.finishes()
		if len(finishes) != 1 || finishes[0] != (execFinishCall{ApprovalID: "appr-non2xx", Executed: true, HTTPStatus: 500}) {
			t.Fatalf("非 2xx 也应以真实状态收尾: %+v", finishes)
		}
		rows := execAuditRows(t, store)
		changes := execDecodeChanges(t, rows[0].ChangesJSON)
		if changes["outcome"] != "non_2xx" || changes["http_status"] != float64(500) {
			t.Fatalf("非 2xx 台账不符: %s", rows[0].ChangesJSON)
		}
	})

	t.Run("consume error does not finish", func(t *testing.T) {
		cat := execTestCatalog()
		inv := execBuildInvocation(t, cat, `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`)
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		grant := &execFakeGrant{consumeErr: errors.New("denied")}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if mux.count() != 0 || res.StatusCode != 0 {
			t.Fatalf("Consume 失败不应执行 HTTP: hits=%d res=%+v", mux.count(), res)
		}
		if len(grant.finishes()) != 0 {
			t.Fatalf("Consume 失败不应调用 Finish: %+v", grant.finishes())
		}
		rows := execAuditRows(t, store)
		if execDecodeChanges(t, rows[0].ChangesJSON)["outcome"] != "denied" {
			t.Fatalf("Consume 失败应记录 denied: %s", rows[0].ChangesJSON)
		}
	})
}

func TestExecutorAuthForwarding(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"get_item","arguments":{"path":{"id":9}}}`)

	t.Run("bearer priority", func(t *testing.T) {
		store := newSessionTestStore(t)
		var got http.Header
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		info := execRunInfo()
		info.AuthHeaders = http.Header{
			"Authorization": []string{"Bearer run-token"},
			"Cookie":        []string{"sid=must-not-send"},
			"X-CSRF-Token":  []string{"csrf-must-not-send"},
			"X-Other":       []string{"must-not-send"},
		}
		res := ex.Execute(execCtx(info), inv)
		if res.StatusCode != 200 {
			t.Fatalf("状态码不符: %d", res.StatusCode)
		}
		if got.Get("Authorization") != "Bearer run-token" {
			t.Fatalf("Authorization 不符: %q", got.Get("Authorization"))
		}
		for _, name := range []string{"Cookie", "X-CSRF-Token", "X-Other"} {
			if got.Get(name) != "" {
				t.Fatalf("Bearer 路径不应转发 %s: %q", name, got.Get(name))
			}
		}
		if len(got.Values("Authorization")) != 1 {
			t.Fatalf("Authorization 应只有一个值: %v", got.Values("Authorization"))
		}
	})

	t.Run("cookie plus csrf", func(t *testing.T) {
		store := newSessionTestStore(t)
		var got http.Header
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		info := execRunInfo()
		info.AuthHeaders = http.Header{
			"Cookie":       []string{"aigate_session=abc"},
			"X-CSRF-Token": []string{"csrf-1"},
			"X-Other":      []string{"must-not-send"},
		}
		res := ex.Execute(execCtx(info), inv)
		if res.StatusCode != 200 {
			t.Fatalf("状态码不符: %d", res.StatusCode)
		}
		if got.Get("Cookie") != "aigate_session=abc" {
			t.Fatalf("Cookie 不符: %q", got.Get("Cookie"))
		}
		if got.Get("X-CSRF-Token") != "csrf-1" {
			t.Fatalf("X-CSRF-Token 不符: %q", got.Get("X-CSRF-Token"))
		}
		if got.Get("Authorization") != "" {
			t.Fatalf("Cookie 路径不应带 Authorization: %q", got.Get("Authorization"))
		}
		if got.Get("X-Other") != "" {
			t.Fatalf("不应转发其他 AuthHeaders 头: %q", got.Get("X-Other"))
		}
	})

	t.Run("cookie without csrf reaches handler 403", func(t *testing.T) {
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-CSRF-Token") != "" {
				t.Errorf("缺 CSRF 场景不应携带 X-CSRF-Token")
			}
			if r.Header.Get("Cookie") != "aigate_session=abc" {
				t.Errorf("Cookie 转发不符: %q", r.Header.Get("Cookie"))
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"message":"csrf token required"}}`))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		info := execRunInfo()
		info.AuthHeaders = http.Header{"Cookie": []string{"aigate_session=abc"}}
		res := ex.Execute(execCtx(info), inv)
		if mux.count() != 1 || res.StatusCode != http.StatusForbidden {
			t.Fatalf("403 场景不符: hits=%d res=%+v", mux.count(), res)
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != false || body["status"] != float64(403) || body["error"] != "csrf token required" {
			t.Fatalf("403 结果体不符: %s", res.Body)
		}
		rows := execAuditRows(t, store)
		changes := execDecodeChanges(t, rows[0].ChangesJSON)
		if changes["outcome"] != "non_2xx" || changes["http_status"] != float64(403) || rows[0].StatusCode != 403 {
			t.Fatalf("403 台账不符: %s", rows[0].ChangesJSON)
		}
	})

	t.Run("no auth headers", func(t *testing.T) {
		store := newSessionTestStore(t)
		var got http.Header
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		info := execRunInfo()
		info.AuthHeaders = nil
		res := ex.Execute(execCtx(info), inv)
		if res.StatusCode != 200 {
			t.Fatalf("状态码不符: %d", res.StatusCode)
		}
		for _, name := range []string{"Authorization", "Cookie", "X-CSRF-Token"} {
			if got.Get(name) != "" {
				t.Fatalf("无认证头场景不应转发 %s: %q", name, got.Get(name))
			}
		}
	})
}

func TestExecutorRestrictedMux(t *testing.T) {
	cat := execTestCatalog()
	cases := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantAdmin  int32
		wantUser   int32
	}{
		{"admin item route", "GET", "/admin/items/7", 200, 1, 0},
		{"admin create route", "POST", "/admin/items", 200, 1, 0},
		{"admin logs route", "GET", "/admin/request-logs", 200, 1, 0},
		{"admin export route", "GET", "/admin/usage/export", 200, 1, 0},
		{"user route", "GET", "/api/user/me", 201, 0, 1},
		{"assistant exact", "GET", "/admin/assistant", 404, 0, 0},
		{"assistant path", "POST", "/admin/assistant/approvals/1/decision", 404, 0, 0},
		{"assistant child", "GET", "/admin/assistant/sessions", 404, 0, 0},
		{"assistant slash", "GET", "/admin/assistant/", 404, 0, 0},
		{"v1 chat", "POST", "/v1/chat/completions", 404, 0, 0},
		{"v1 models", "GET", "/v1/models", 404, 0, 0},
		{"ui", "GET", "/ui/index.html", 404, 0, 0},
		{"mcp", "GET", "/mcp", 404, 0, 0},
		{"mcp child", "POST", "/mcp/foo", 404, 0, 0},
		{"a2a", "GET", "/a2a/foo/.well-known/agent-card.json", 404, 0, 0},
		{"healthz", "GET", "/healthz", 404, 0, 0},
		{"root", "GET", "/", 404, 0, 0},
		{"auth login", "POST", "/api/auth/login", 404, 0, 0},
		{"admin import post", "POST", "/admin/import", 404, 0, 0},
		{"admin import get", "GET", "/admin/import", 404, 0, 0},
		{"admin slash non-catalog", "GET", "/admin/", 404, 0, 0},
		{"admin exact no slash", "GET", "/admin", 404, 0, 0},
		{"traversal into v1", "GET", "/admin/../v1/chat/completions", 404, 0, 0},
		{"traversal into assistant", "GET", "/admin/x/../assistant/sessions", 404, 0, 0},
		{"double slash", "GET", "/admin//items", 404, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var adminHits, userHits atomic.Int32
			admin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				adminHits.Add(1)
				w.WriteHeader(http.StatusOK)
			})
			user := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				userHits.Add(1)
				w.WriteHeader(http.StatusCreated)
			})
			mux := assistant.NewRestrictedMux(cat, admin, user)
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.URL.Path = tc.path
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("状态码不符: got %d want %d (body=%q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if adminHits.Load() != tc.wantAdmin || userHits.Load() != tc.wantUser {
				t.Fatalf("处理器命中不符: admin=%d want %d user=%d want %d", adminHits.Load(), tc.wantAdmin, userHits.Load(), tc.wantUser)
			}
		})
	}

	t.Run("every catalog operation routes to its handler", func(t *testing.T) {
		for opID, op := range cat.Ops {
			requestPath := execConcretePath(op.Path)
			var adminHits, userHits atomic.Int32
			admin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				adminHits.Add(1)
				w.WriteHeader(http.StatusOK)
			})
			user := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				userHits.Add(1)
				w.WriteHeader(http.StatusCreated)
			})
			mux := assistant.NewRestrictedMux(cat, admin, user)
			req := httptest.NewRequest(strings.ToUpper(op.Method), requestPath, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			wantAdmin, wantUser := int32(1), int32(0)
			if strings.HasPrefix(op.Path, "/api/user/") {
				wantAdmin, wantUser = 0, 1
			}
			if adminHits.Load() != wantAdmin || userHits.Load() != wantUser {
				t.Fatalf("操作 %s (%s %s) 路由命中不符: admin=%d user=%d 状态=%d", opID, op.Method, requestPath, adminHits.Load(), userHits.Load(), rec.Code)
			}
		}
	})

	t.Run("real catalog operations all register and route", func(t *testing.T) {
		realCat, _ := catalogBuild(t)
		var registered atomic.Int32
		for opID, op := range realCat.Ops {
			requestPath := execConcretePath(op.Path)
			var adminHits, userHits atomic.Int32
			admin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				adminHits.Add(1)
				w.WriteHeader(http.StatusOK)
			})
			user := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				userHits.Add(1)
				w.WriteHeader(http.StatusOK)
			})
			mux := assistant.NewRestrictedMux(realCat, admin, user)
			req := httptest.NewRequest(strings.ToUpper(op.Method), requestPath, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			hits := adminHits.Load() + userHits.Load()
			if hits != 1 {
				t.Fatalf("真实目录操作 %s (%s %s) 未路由到处理器: hits=%d 状态=%d", opID, op.Method, requestPath, hits, rec.Code)
			}
			if strings.HasPrefix(op.Path, "/api/user/") && userHits.Load() != 1 {
				t.Fatalf("真实目录操作 %s 应路由到用户处理器", opID)
			}
			if strings.HasPrefix(op.Path, "/admin/") && adminHits.Load() != 1 {
				t.Fatalf("真实目录操作 %s 应路由到管理处理器", opID)
			}
			registered.Add(1)
		}
		if int(registered.Load()) != len(realCat.Ops) {
			t.Fatalf("目录操作注册数不符: %d/%d", registered.Load(), len(realCat.Ops))
		}
		// 非目录的 /admin/import 与助手路由即使处理器接受任何请求也必须 404。
		for _, path := range []string{"/admin/import", "/admin/assistant/sessions", "/admin/assistant"} {
			var hits atomic.Int32
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusOK)
			})
			mux := assistant.NewRestrictedMux(realCat, handler, handler)
			req := httptest.NewRequest(http.MethodPost, path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound || hits.Load() != 0 {
				t.Fatalf("非目录路径 %s 应 404 且不命中处理器: status=%d hits=%d", path, rec.Code, hits.Load())
			}
		}
	})

	t.Run("nil handlers return 404", func(t *testing.T) {
		mux := assistant.NewRestrictedMux(cat, nil, nil)
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/admin/items/7"},
			{http.MethodGet, "/api/user/me"},
			{http.MethodPost, "/admin/items"},
		} {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s: 状态码应 404, got %d", tc.method, tc.path, rec.Code)
			}
		}
	})

	t.Run("conflicting catalog patterns fail closed", func(t *testing.T) {
		bad := &assistant.Catalog{Ops: map[string]assistant.OpMeta{
			"a": {ID: "a", Method: "get", Path: "/admin/items/{id}"},
			"b": {ID: "b", Method: "get", Path: "/admin/items/{item_id}"},
		}}
		var hits atomic.Int32
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		})
		mux := assistant.NewRestrictedMux(bad, handler, handler)
		req := httptest.NewRequest(http.MethodGet, "/admin/items/7", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || hits.Load() != 0 {
			t.Fatalf("冲突目录 pattern 应 fail-closed 404: status=%d hits=%d", rec.Code, hits.Load())
		}
	})

	t.Run("nil catalog routes nothing", func(t *testing.T) {
		admin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("nil 目录不应命中处理器")
		})
		mux := assistant.NewRestrictedMux(nil, admin, admin)
		req := httptest.NewRequest(http.MethodGet, "/admin/items/7", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("nil 目录应 404, got %d", rec.Code)
		}
	})
}

// execConcretePath 把目录路径模板中的 {param} 段替换为 "1" 以便测试请求。
func execConcretePath(template string) string {
	segments := strings.Split(template, "/")
	for index, segment := range segments {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") && len(segment) > 2 {
			segments[index] = "1"
		}
	}
	return strings.Join(segments, "/")
}

func TestExecutorHandcraftedRestrictedPathsRejected(t *testing.T) {
	cat := execTestCatalog()
	var adminHits, userHits int
	admin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		adminHits++
		w.WriteHeader(http.StatusOK)
	})
	user := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userHits++
		w.WriteHeader(http.StatusOK)
	})
	mux := assistant.NewRestrictedMux(cat, admin, user)
	// 这些路径都不在目录中：执行器在发出 HTTP 前即按权威目录拒绝（不改用伪造 Op 的 ReadOnly）。
	for _, tc := range []struct {
		name   string
		method string
		path   string
		opID   string
	}{
		{"assistant decision", http.MethodPost, "/admin/assistant/approvals/1/decision", "handcrafted"},
		{"v1 chat", http.MethodPost, "/v1/chat/completions", "handcrafted"},
		{"admin import", http.MethodPost, "/admin/import", "import"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newSessionTestStore(t)
			ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
			inv := &assistant.Invocation{
				Op:  assistant.OpMeta{ID: tc.opID, Method: strings.ToLower(tc.method), Path: tc.path, ReadOnly: true},
				Req: assistant.CanonicalRequest{Method: tc.method, Path: tc.path, Headers: map[string]string{}},
			}
			res := ex.Execute(execCtx(execRunInfo()), inv)
			if res.StatusCode != 0 {
				t.Fatalf("非目录伪装路径应在 HTTP 前拒绝: got status=%d (%s)", res.StatusCode, res.Body)
			}
			if adminHits != 0 || userHits != 0 {
				t.Fatalf("非目录伪装路径不应命中处理器: admin=%d user=%d", adminHits, userHits)
			}
			body := execDecodeBody(t, res.Body)
			if body["ok"] != false || body["error"] != "operation is not permitted by the executor catalog" {
				t.Fatalf("拒绝结果体不符: %s", res.Body)
			}
			rows := execAuditRows(t, store)
			if len(rows) != 1 {
				t.Fatalf("应写入一条台账, got %d", len(rows))
			}
			changes := execDecodeChanges(t, rows[0].ChangesJSON)
			if changes["outcome"] != "error" || changes["http_status"] != float64(0) || changes["path"] != tc.path || changes["approval_id"] != "" {
				t.Fatalf("拒绝台账不符: %s", rows[0].ChangesJSON)
			}
			if rows[0].ResourceName != tc.opID || rows[0].StatusCode != 0 {
				t.Fatalf("拒绝台账行不符: %+v", rows[0])
			}
		})
	}

	t.Run("restricted mux still 404s non-catalog paths directly", func(t *testing.T) {
		for _, tc := range []struct{ method, path string }{
			{http.MethodPost, "/admin/import"},
			{http.MethodPost, "/admin/assistant/approvals/1/decision"},
			{http.MethodPost, "/v1/chat/completions"},
		} {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s 应 404, got %d", tc.path, rec.Code)
			}
		}
		if adminHits != 0 || userHits != 0 {
			t.Fatalf("非目录路径不应命中处理器: admin=%d user=%d", adminHits, userHits)
		}
	})
}

func TestExecutorTruncationAndCancellation(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"get_item","arguments":{"path":{"id":11}}}`)

	t.Run("json overflow truncates and cancels inner context", func(t *testing.T) {
		store := newSessionTestStore(t)
		const limit = 256
		canceled := make(chan bool, 1)
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			payload := `{"token":"sk-ag-supersecrettoken0123456789","data":"` + strings.Repeat("a", 1024) + `"}`
			_, _ = w.Write([]byte(payload))
			select {
			case <-r.Context().Done():
				canceled <- true
			case <-time.After(2 * time.Second):
				canceled <- false
			}
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, MaxResultBytes: limit, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		select {
		case observed := <-canceled:
			if !observed {
				t.Fatal("内容超限时内层请求 ctx 未被取消")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("handler 未返回")
		}
		if !res.Truncated || res.StatusCode != http.StatusOK {
			t.Fatalf("截断标志不符: %+v", res)
		}
		if len(res.Body) > limit {
			t.Fatalf("截断结果超过上限: len=%d limit=%d", len(res.Body), limit)
		}
		marker := execDecodeBody(t, res.Body)
		if marker["truncated"] != true {
			t.Fatalf("截断标记不符: %s", res.Body)
		}
		if msg, _ := marker["message"].(string); !strings.Contains(msg, "size limit") {
			t.Fatalf("截断消息不符: %q", msg)
		}
		if strings.Contains(string(res.Body), "sk-ag-") || strings.Contains(string(res.Body), "aaaa") {
			t.Fatalf("截断结果泄漏原始内容: %s", res.Body)
		}
		rows := execAuditRows(t, store)
		if len(rows) != 1 || execDecodeChanges(t, rows[0].ChangesJSON)["outcome"] != "ok" {
			t.Fatalf("截断的 2xx 结果应记 ok 台账: %+v", rows)
		}
	})

	t.Run("default limit is 16 KiB", func(t *testing.T) {
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":"` + strings.Repeat("a", 17<<10) + `"}`))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if !res.Truncated || res.StatusCode != http.StatusOK {
			t.Fatalf("默认上限应触发截断: %+v", res)
		}
		if len(res.Body) > 16<<10 {
			t.Fatalf("默认上限截断结果超过 16 KiB: len=%d", len(res.Body))
		}
		marker := execDecodeBody(t, res.Body)
		if marker["truncated"] != true {
			t.Fatalf("默认上限截断标记不符: %s", res.Body)
		}
		if strings.Contains(string(res.Body), "aaaa") {
			t.Fatalf("默认上限截断结果泄漏原始内容: %s", res.Body)
		}
	})

	t.Run("text utf8 safe truncation", func(t *testing.T) {
		store := newSessionTestStore(t)
		const limit = 64
		canceled := make(chan bool, 1)
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(strings.Repeat("中", 64)))
			select {
			case <-r.Context().Done():
				canceled <- true
			case <-time.After(2 * time.Second):
				canceled <- false
			}
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, MaxResultBytes: limit, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		select {
		case observed := <-canceled:
			if !observed {
				t.Fatal("文本超限时内层请求 ctx 未被取消")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("handler 未返回")
		}
		if !res.Truncated {
			t.Fatal("文本超限应标记 Truncated")
		}
		if len(res.Body) > limit {
			t.Fatalf("文本截断超过上限: len=%d limit=%d", len(res.Body), limit)
		}
		if !utf8.Valid(res.Body) {
			t.Fatalf("文本截断结果不是合法 UTF-8: %q", res.Body)
		}
		if got := string(res.Body); got != strings.Repeat("中", 21) {
			t.Fatalf("文本截断内容不符: %q", got)
		}
	})
}

func TestExecutorJSONSecretOnceAndRedaction(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"get_item","arguments":{"path":{"id":3}}}`)
	store := newSessionTestStore(t)
	const (
		tokenSecret  = "sk-ag-aaaaaaaaaaaaaaaaaaaaaaaa"
		password     = "hunter2"
		credential   = "cred-value-1"
		itemToken    = "item-token-2"
		responseBody = `{"token":"` + tokenSecret + `","prompt_tokens":123,` +
			`"nested":{"password":"` + password + `","api_key_prefix":"keep-prefix"},` +
			`"secrets":[{"key":"cred-a","value":"` + credential + `"}],` +
			`"items":[{"token":"` + itemToken + `"}]}`
	)
	mux := &execStubMux{handler: execJSONSuccessHandler(responseBody)}
	events := &execFakeEvents{}
	ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Events: events, Catalog: cat})
	ctx := context.WithValue(execCtx(execRunInfo()), tool.ContextKeyToolCallID{}, "call-secret-1")
	res := ex.Execute(ctx, inv)
	if res.StatusCode != 200 || !res.Redacted || res.Truncated {
		t.Fatalf("结果标志不符: %+v", res)
	}
	body := execDecodeBody(t, res.Body)
	if body["token"] != "[REDACTED]" {
		t.Fatalf("token 未脱敏: %s", res.Body)
	}
	if body["prompt_tokens"] != float64(123) {
		t.Fatalf("prompt_tokens 被误伤或缺失: %s", res.Body)
	}
	nested, _ := body["nested"].(map[string]any)
	if nested["password"] != "[REDACTED]" || nested["api_key_prefix"] != "keep-prefix" {
		t.Fatalf("nested 脱敏不符: %s", res.Body)
	}
	secretsArr, _ := body["secrets"].([]any)
	if len(secretsArr) != 1 {
		t.Fatalf("secrets 结构丢失: %s", res.Body)
	}
	entry, _ := secretsArr[0].(map[string]any)
	if entry["key"] != "cred-a" || entry["value"] != "[REDACTED]" {
		t.Fatalf("secrets[].value 脱敏不符: %s", res.Body)
	}
	itemsArr, _ := body["items"].([]any)
	item, _ := itemsArr[0].(map[string]any)
	if item["token"] != "[REDACTED]" {
		t.Fatalf("items[].token 未脱敏: %s", res.Body)
	}
	for _, secret := range []string{tokenSecret, password, credential, itemToken} {
		if strings.Contains(string(res.Body), secret) {
			t.Fatalf("模型结果泄漏密钥 %q: %s", secret, res.Body)
		}
	}
	wantSecrets := map[string]string{
		"token":           tokenSecret,
		"nested.password": password,
		"secrets[].value": credential,
		"items[].token":   itemToken,
	}
	if len(res.SecretOnce) != len(wantSecrets) {
		t.Fatalf("SecretOnce 不符: %+v", res.SecretOnce)
	}
	for k, v := range wantSecrets {
		if res.SecretOnce[k] != v {
			t.Fatalf("SecretOnce[%q] = %q, want %q", k, res.SecretOnce[k], v)
		}
	}
	published := events.snapshot()
	if len(published) != 1 {
		t.Fatalf("应发布一条 secret_once 事件, got %d", len(published))
	}
	if published[0].ev.Type != assistant.EventTypeSecretOnce || published[0].runID != "run-1" {
		t.Fatalf("secret_once 事件元数据不符: %+v", published[0])
	}
	var payload assistant.SecretOnce
	if err := json.Unmarshal(published[0].ev.Payload, &payload); err != nil {
		t.Fatalf("secret_once 载荷非法: %v", err)
	}
	if payload.ToolCallID != "call-secret-1" {
		t.Fatalf("secret_once 载荷 tool_call_id 不符: %q", payload.ToolCallID)
	}
	for k, v := range wantSecrets {
		if payload.Values[k] != v {
			t.Fatalf("secret_once 载荷[%q] 不符: %+v", k, payload.Values)
		}
	}
	rows := execAuditRows(t, store)
	if len(rows) != 1 {
		t.Fatalf("应写入一条台账, got %d", len(rows))
	}
	changes := rows[0].ChangesJSON
	for _, secret := range []string{tokenSecret, password, credential, itemToken} {
		if strings.Contains(changes, secret) {
			t.Fatalf("台账泄漏密钥 %q: %s", secret, changes)
		}
	}
	if strings.Contains(changes, "[REDACTED]") {
		t.Fatalf("台账不应含响应体脱敏值: %s", changes)
	}
	if execDecodeChanges(t, changes)["outcome"] != "ok" {
		t.Fatalf("台账 outcome 不符: %s", changes)
	}
}

// execNoSubscriberEvents 是“有事件通道但当前无在线订阅者”的替身：用于验证 secret_once 未送达提示。
type execNoSubscriberEvents struct{ *execFakeEvents }

func (e *execNoSubscriberEvents) HasSubscribers(string) bool { return false }

func TestExecutorSecretOnceWithoutSubscriberReportsUndelivered(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"get_item","arguments":{"path":{"id":3}}}`)
	store := newSessionTestStore(t)
	const secretValue = "sk-ag-bbbbbbbbbbbbbbbbbbbbbbbb"
	mux := &execStubMux{handler: execJSONSuccessHandler(`{"token":"` + secretValue + `","prompt_tokens":123}`)}
	events := &execNoSubscriberEvents{execFakeEvents: &execFakeEvents{}}
	ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Events: events, Catalog: cat})
	res := ex.Execute(execCtx(execRunInfo()), inv)
	if res.StatusCode != 200 || !res.Redacted {
		t.Fatalf("结果标志不符: %+v", res)
	}
	body := execDecodeBody(t, res.Body)
	if body["token"] != "[REDACTED]" || body["prompt_tokens"] != float64(123) {
		t.Fatalf("脱敏字段或原响应字段丢失: %s", res.Body)
	}
	if delivered, ok := body["secret_once_delivered"].(bool); !ok || delivered {
		t.Fatalf("无订阅者时应报告 secret_once_delivered=false: %s", res.Body)
	}
	if notice, _ := body["assistant_notice"].(string); !strings.Contains(notice, "generate it again") {
		t.Fatalf("缺少模型可见的未送达提示: %s", res.Body)
	}
	if strings.Contains(string(res.Body), secretValue) {
		t.Fatalf("模型结果泄漏一次性明文: %s", res.Body)
	}
	if len(events.snapshot()) != 1 || events.snapshot()[0].ev.Type != assistant.EventTypeSecretOnce {
		t.Fatalf("仍应发布 secret_once 事件供在线订阅者接收: %+v", events.snapshot())
	}
}

func TestExecutorTextAndCSVResults(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"get_item","arguments":{"path":{"id":21}}}`)

	t.Run("csv rows never reach model and overflow cancels", func(t *testing.T) {
		store := newSessionTestStore(t)
		const limit = 512
		rawToken := "sk-ag-bbbbbbbbbbbbbbbbbbbbbbbb"
		canceled := make(chan bool, 1)
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			var builder strings.Builder
			builder.WriteString("id,name,note,secret_value\n")
			builder.WriteString("1,alpha,first," + rawToken + "\n")
			builder.WriteString("2,beta,second,sentinel-row-two\n")
			for i := 0; i < 50; i++ {
				builder.WriteString("3,gamma,third,sentinel-row-three\n")
			}
			_, _ = w.Write([]byte(builder.String()))
			select {
			case <-r.Context().Done():
				canceled <- true
			case <-time.After(2 * time.Second):
				canceled <- false
			}
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, MaxResultBytes: limit, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		select {
		case observed := <-canceled:
			if !observed {
				t.Fatal("CSV 超限时内层请求 ctx 未被取消")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("handler 未返回")
		}
		if !res.Truncated || res.StatusCode != http.StatusOK {
			t.Fatalf("CSV 结果标志不符: %+v", res)
		}
		if len(res.Body) > limit || !utf8.Valid(res.Body) {
			t.Fatalf("CSV 摘要超过上限或非法 UTF-8: len=%d body=%q", len(res.Body), res.Body)
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != true || body["csv_summary"] != true || body["truncated"] != true {
			t.Fatalf("CSV 摘要字段不符: %s", res.Body)
		}
		header, _ := body["header"].([]any)
		wantHeader := []string{"id", "name", "note", "secret_value"}
		if len(header) != len(wantHeader) {
			t.Fatalf("CSV 表头不符: %s", res.Body)
		}
		for i, name := range wantHeader {
			if header[i] != name {
				t.Fatalf("CSV 表头[%d] = %v want %q", i, header[i], name)
			}
		}
		if rowCount, ok := body["row_count"].(float64); !ok || rowCount < 1 {
			t.Fatalf("CSV row_count 不符: %s", res.Body)
		}
		for _, sentinel := range []string{rawToken, "sentinel-row-two", "sentinel-row-three", "1,alpha", "2,beta"} {
			if strings.Contains(string(res.Body), sentinel) {
				t.Fatalf("CSV 数据行泄漏 %q: %s", sentinel, res.Body)
			}
		}
		rows := execAuditRows(t, store)
		if execDecodeChanges(t, rows[0].ChangesJSON)["outcome"] != "ok" {
			t.Fatalf("CSV 台账 outcome 不符: %s", rows[0].ChangesJSON)
		}
	})

	t.Run("small csv returns header and row count only", func(t *testing.T) {
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("id,name\n1,alpha-row\n2,beta-row\n"))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.Truncated || res.StatusCode != 200 {
			t.Fatalf("小 CSV 结果标志不符: %+v", res)
		}
		body := execDecodeBody(t, res.Body)
		if body["csv_summary"] != true || body["row_count"] != float64(2) {
			t.Fatalf("小 CSV 摘要不符: %s", res.Body)
		}
		header, _ := body["header"].([]any)
		if len(header) != 2 || header[0] != "id" || header[1] != "name" {
			t.Fatalf("小 CSV 表头不符: %s", res.Body)
		}
		for _, sentinel := range []string{"alpha-row", "beta-row", "1,alpha"} {
			if strings.Contains(string(res.Body), sentinel) {
				t.Fatalf("小 CSV 泄漏数据行 %q: %s", sentinel, res.Body)
			}
		}
	})

	t.Run("truncated text partial token masked", func(t *testing.T) {
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("sk-ag-" + strings.Repeat("z", 100)))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, MaxResultBytes: 12, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if !res.Truncated || !res.Redacted {
			t.Fatalf("截断文本标志不符: %+v", res)
		}
		if len(res.Body) > 12 {
			t.Fatalf("截断文本超过上限: len=%d body=%q", len(res.Body), res.Body)
		}
		if strings.Contains(string(res.Body), "sk-ag-") {
			t.Fatalf("截断文本残留半个凭据前缀: %q", res.Body)
		}
	})

	t.Run("small text sanitized", func(t *testing.T) {
		store := newSessionTestStore(t)
		rawToken := "sk-ag-eeeeeeeeeeeeeeeeeeeeeeee"
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("result " + rawToken + " done"))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.Truncated || !res.Redacted || res.StatusCode != 200 {
			t.Fatalf("文本结果标志不符: %+v", res)
		}
		if strings.Contains(string(res.Body), rawToken) || string(res.Body) != "result [REDACTED] done" {
			t.Fatalf("文本脱敏不符: %q", res.Body)
		}
	})
}

func TestExecutorFileReady(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"export_usage","arguments":{"query":{"format":"csv","user_id":"42"}}}`)
	store := newSessionTestStore(t)
	mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("文件输出不应执行 HTTP 请求")
		w.Header().Set("Content-Type", "text/csv")
		_, _ = w.Write([]byte("id,name\n1,should-not-be-read\n"))
	}}
	events := &execFakeEvents{}
	ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Events: events, Catalog: cat})
	ctx := context.WithValue(execCtx(execRunInfo()), tool.ContextKeyToolCallID{}, "call-export-1")
	res := ex.Execute(ctx, inv)
	if mux.count() != 0 {
		t.Fatalf("文件输出不应调用 mux, hits=%d", mux.count())
	}
	if res.StatusCode != http.StatusOK || res.FileReady == nil {
		t.Fatalf("文件输出结果不符: %+v", res)
	}
	want := assistant.FileReady{
		Operation:    "export_usage",
		Method:       "GET",
		Path:         "/admin/usage/export",
		Query:        "format=csv&user_id=42",
		ToolCallID:   "call-export-1",
		FilenameHint: "usage-export.csv",
	}
	if *res.FileReady != want {
		t.Fatalf("FileReady 不符: got %+v want %+v", *res.FileReady, want)
	}
	published := events.snapshot()
	if len(published) != 1 {
		t.Fatalf("应发布一条 file_ready 事件, got %d", len(published))
	}
	if published[0].runID != "run-1" || published[0].ev.Type != assistant.EventTypeFileReady {
		t.Fatalf("file_ready 事件元数据不符: %+v", published[0])
	}
	var payload assistant.FileReady
	if err := json.Unmarshal(published[0].ev.Payload, &payload); err != nil {
		t.Fatalf("file_ready 载荷非法: %v", err)
	}
	if payload != want {
		t.Fatalf("file_ready 载荷不符: got %+v want %+v", payload, want)
	}
	body := execDecodeBody(t, res.Body)
	if body["file_ready"] != true {
		t.Fatalf("模型结果体应声明 file_ready: %s", res.Body)
	}
	msg, _ := body["message"].(string)
	if !strings.Contains(msg, "file card") {
		t.Fatalf("模型结果体消息不符: %q", msg)
	}
	if body["query"] != "format=csv&user_id=42" {
		t.Fatalf("模型结果体 query 不符: %s", res.Body)
	}
	if strings.Contains(string(res.Body), "should-not-be-read") || strings.Contains(string(res.Body), "id,name") {
		t.Fatalf("模型结果体不应含文件内容: %s", res.Body)
	}
	rows := execAuditRows(t, store)
	if len(rows) != 1 {
		t.Fatalf("应写入一条台账, got %d", len(rows))
	}
	row := rows[0]
	if row.StatusCode != 0 || row.Method != "GET" || row.Path != "/admin/usage/export" || row.ResourceName != "export_usage" {
		t.Fatalf("文件输出台账行不符: %+v", row)
	}
	changes := execDecodeChanges(t, row.ChangesJSON)
	if changes["outcome"] != "file_ready" || changes["http_status"] != float64(0) {
		t.Fatalf("文件输出台账 changes 不符: %s", row.ChangesJSON)
	}
	targets, _ := changes["query_target_ids"].(map[string]any)
	if len(targets) != 1 || targets["user_id"] != "42" {
		t.Fatalf("文件输出台账 query_target_ids 不符: %s", row.ChangesJSON)
	}
	if res.AuditID != row.ID {
		t.Fatalf("AuditID 不一致: res=%d row=%d", res.AuditID, row.ID)
	}
}

func TestExecutorFileReadyWithoutToolCallID(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"export_usage","arguments":{"query":{"format":"csv","user_id":"42"}}}`)
	store := newSessionTestStore(t)
	events := &execFakeEvents{}
	ex := assistant.NewExecutor(assistant.ExecDeps{Store: store, Events: events, Catalog: cat})
	res := ex.Execute(execCtx(execRunInfo()), inv)
	if res.StatusCode != http.StatusOK || res.FileReady == nil {
		t.Fatalf("文件输出结果不符: %+v", res)
	}
	if res.FileReady.ToolCallID != "" {
		t.Fatalf("无 tool_call_id 上下文时 FileReady.ToolCallID 应为空: %q", res.FileReady.ToolCallID)
	}
	published := events.snapshot()
	if len(published) != 1 {
		t.Fatalf("应发布一条 file_ready 事件, got %d", len(published))
	}
	if strings.Contains(string(published[0].ev.Payload), `"tool_call_id"`) {
		t.Fatalf("无 tool_call_id 时发布载荷不应含 tool_call_id: %s", published[0].ev.Payload)
	}
}

func TestExecutorNon2xxResults(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"get_item","arguments":{"path":{"id":8}}}`)

	t.Run("json error sanitized summary", func(t *testing.T) {
		store := newSessionTestStore(t)
		rawToken := "sk-ag-cccccccccccccccccccccccc"
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"boom ` + rawToken + `"},"code":"oops"}`))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != http.StatusInternalServerError || res.Truncated {
			t.Fatalf("非 2xx 结果标志不符: %+v", res)
		}
		if strings.Contains(string(res.Body), rawToken) {
			t.Fatalf("非 2xx 结果泄漏密钥: %s", res.Body)
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != false || body["status"] != float64(500) || body["error"] != "boom [REDACTED]" {
			t.Fatalf("非 2xx 结果体不符: %s", res.Body)
		}
		response, _ := body["response"].(map[string]any)
		if response["code"] != "oops" {
			t.Fatalf("非 2xx 响应体丢失: %s", res.Body)
		}
		rows := execAuditRows(t, store)
		if len(rows) != 1 {
			t.Fatalf("应写入一条台账, got %d", len(rows))
		}
		changes := execDecodeChanges(t, rows[0].ChangesJSON)
		if changes["outcome"] != "non_2xx" || changes["http_status"] != float64(500) || rows[0].StatusCode != 500 {
			t.Fatalf("非 2xx 台账不符: %s", rows[0].ChangesJSON)
		}
	})

	t.Run("text error sanitized", func(t *testing.T) {
		store := newSessionTestStore(t)
		rawToken := "sk-ag-dddddddddddddddddddddddd"
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found " + rawToken))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != http.StatusNotFound || !res.Redacted {
			t.Fatalf("非 2xx 文本标志不符: %+v", res)
		}
		if strings.Contains(string(res.Body), rawToken) {
			t.Fatalf("非 2xx 文本泄漏密钥: %s", res.Body)
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != false || body["status"] != float64(404) ||
			body["error"] != "request failed with status 404" {
			t.Fatalf("非 2xx 文本结果体不符: %s", res.Body)
		}
		if body["response"] != "not found [REDACTED]" {
			t.Fatalf("非 2xx 文本响应体不符: %s", res.Body)
		}
		rows := execAuditRows(t, store)
		if execDecodeChanges(t, rows[0].ChangesJSON)["outcome"] != "non_2xx" {
			t.Fatalf("非 2xx 文本台账不符: %s", rows[0].ChangesJSON)
		}
	})

	t.Run("no secret_once on non 2xx", func(t *testing.T) {
		store := newSessionTestStore(t)
		rawToken := "sk-ag-ffffffffffffffffffffffff"
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"token":"` + rawToken + `","error":{"message":"denied"}}`))
		}}
		events := &execFakeEvents{}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Events: events, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != http.StatusNotFound || !res.Redacted {
			t.Fatalf("非 2xx 标志不符: %+v", res)
		}
		if len(events.snapshot()) != 0 {
			t.Fatalf("非 2xx 不应发布 secret_once: %+v", events.snapshot())
		}
		if res.SecretOnce != nil {
			t.Fatalf("非 2xx 不应回填 SecretOnce: %+v", res.SecretOnce)
		}
		if strings.Contains(string(res.Body), rawToken) {
			t.Fatalf("非 2xx 泄漏密钥: %s", res.Body)
		}
		body := execDecodeBody(t, res.Body)
		response, _ := body["response"].(map[string]any)
		if response["token"] != "[REDACTED]" {
			t.Fatalf("非 2xx 响应体 token 未脱敏: %s", res.Body)
		}
		rows := execAuditRows(t, store)
		if execDecodeChanges(t, rows[0].ChangesJSON)["outcome"] != "non_2xx" {
			t.Fatalf("非 2xx 台账不符: %s", rows[0].ChangesJSON)
		}
	})
}

func TestExecutorAuditLedger(t *testing.T) {
	t.Run("write operation ledger fields", func(t *testing.T) {
		cat := execTestCatalog()
		inv := execBuildInvocation(t, cat, `{"operation":"create_item","arguments":{"body":{"name":"secret-arg-value"}}}`)
		store := newSessionTestStore(t)
		fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"created":true,"note":"response-body-marker"}`)}
		grant := &execFakeGrant{consumeID: "appr-1"}
		ex := assistant.NewExecutor(assistant.ExecDeps{
			Mux:       mux,
			Store:     store,
			Approvals: grant,
			Clock:     func() time.Time { return fixed },
			Catalog:   cat,
		})
		ctx := execCtx(execRunInfo())
		res1 := ex.Execute(ctx, inv)
		res2 := ex.Execute(ctx, inv)
		if res1.StatusCode != 200 || res2.StatusCode != 200 {
			t.Fatalf("执行状态不符: %+v %+v", res1, res2)
		}
		rows := execAuditRows(t, store)
		if len(rows) != 2 {
			t.Fatalf("应写入两条台账, got %d", len(rows))
		}
		ids := map[uint]bool{}
		for _, row := range rows {
			ids[row.ID] = true
			if row.ActorID != 7 || row.ActorUsername != "admin7" ||
				row.Action != model.AuditActionAssistantInvoke ||
				row.ResourceType != model.AuditResourceAssistantToolInvocation ||
				row.ResourceName != "create_item" || row.Method != "POST" || row.Path != "/admin/items" ||
				row.StatusCode != 200 || row.ClientIP != "" {
				t.Fatalf("台账行不符: %+v", row)
			}
			if !row.CreatedAt.Equal(fixed) {
				t.Fatalf("CreatedAt 不符: %v", row.CreatedAt)
			}
			changes := execDecodeChanges(t, row.ChangesJSON)
			allowed := map[string]bool{
				"session_id": true, "run_id": true, "approval_id": true, "mode": true,
				"operation": true, "method": true, "path": true, "query_target_ids": true,
				"http_status": true, "duration_ms": true, "outcome": true,
			}
			if len(changes) != len(allowed) {
				t.Fatalf("ChangesJSON 字段集合不符: %s", row.ChangesJSON)
			}
			for key := range changes {
				if !allowed[key] {
					t.Fatalf("ChangesJSON 出现多余字段 %q: %s", key, row.ChangesJSON)
				}
			}
			want := map[string]any{
				"session_id": "sess-1", "run_id": "run-1", "approval_id": "appr-1", "mode": "manual",
				"operation": "create_item", "method": "POST", "path": "/admin/items",
				"http_status": float64(200), "duration_ms": float64(0), "outcome": "ok",
			}
			for key, value := range want {
				if changes[key] != value {
					t.Fatalf("ChangesJSON[%q] = %#v want %#v: %s", key, changes[key], value, row.ChangesJSON)
				}
			}
			targets, _ := changes["query_target_ids"].(map[string]any)
			if targets == nil || len(targets) != 0 {
				t.Fatalf("query_target_ids 应为空对象: %s", row.ChangesJSON)
			}
			for _, forbidden := range []string{"secret-arg-value", "response-body-marker", "[REDACTED]", "arguments"} {
				if strings.Contains(row.ChangesJSON, forbidden) {
					t.Fatalf("台账泄漏 %q: %s", forbidden, row.ChangesJSON)
				}
			}
		}
		if !ids[res1.AuditID] || !ids[res2.AuditID] || res1.AuditID == res2.AuditID {
			t.Fatalf("AuditID 关联不符: res1=%d res2=%d ids=%v", res1.AuditID, res2.AuditID, ids)
		}
		if rows[0].ChangesJSON != rows[1].ChangesJSON {
			t.Fatalf("ChangesJSON 应为确定性输出:\n%s\n%s", rows[0].ChangesJSON, rows[1].ChangesJSON)
		}
	})

	t.Run("query target ids whitelist and truncation", func(t *testing.T) {
		cat := execTestCatalog()
		store := newSessionTestStore(t)
		fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		ex := assistant.NewExecutor(assistant.ExecDeps{
			Mux:     mux,
			Store:   store,
			Clock:   func() time.Time { return fixed },
			Catalog: cat,
		})
		longID := strings.Repeat("9", 200)
		rawQuery := "id=abc&user_id=" + longID + "&model_id=7&api_key_id=k&page=2&q=secret-query&format=csv&tags=a&tags=b"
		inv := &assistant.Invocation{
			Op:  assistant.OpMeta{ID: "get_item", Method: "get", Path: "/admin/items/{id}", ReadOnly: true},
			Req: assistant.CanonicalRequest{Method: "GET", Path: "/admin/items/7", RawQuery: rawQuery, Headers: map[string]string{}},
		}
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != 200 {
			t.Fatalf("执行状态不符: %+v", res)
		}
		rows := execAuditRows(t, store)
		if len(rows) != 1 {
			t.Fatalf("应写入一条台账, got %d", len(rows))
		}
		row := rows[0]
		if row.Path != "/admin/items/7" || row.Method != "GET" || row.StatusCode != 200 {
			t.Fatalf("台账行不符: %+v", row)
		}
		changes := execDecodeChanges(t, row.ChangesJSON)
		if changes["approval_id"] != "" || changes["outcome"] != "ok" || changes["path"] != "/admin/items/7" {
			t.Fatalf("台账 changes 不符: %s", row.ChangesJSON)
		}
		targets, _ := changes["query_target_ids"].(map[string]any)
		wantTargets := map[string]any{
			"id":         "abc",
			"user_id":    strings.Repeat("9", 128),
			"model_id":   "7",
			"api_key_id": "k",
		}
		if len(targets) != len(wantTargets) {
			t.Fatalf("query_target_ids 数量不符: %s", row.ChangesJSON)
		}
		for key, want := range wantTargets {
			if targets[key] != want {
				t.Fatalf("query_target_ids[%q] = %#v want %#v", key, targets[key], want)
			}
		}
		for _, forbidden := range []string{"secret-query", "page", "format", "tags", "99999999999999"} {
			if forbidden == "99999999999999" {
				// 128 个 9 的截断值允许出现，完整 200 个 9 不允许出现。
				if strings.Contains(row.ChangesJSON, longID) {
					t.Fatalf("query_target_ids 未截断: %s", row.ChangesJSON)
				}
				continue
			}
			if strings.Contains(row.ChangesJSON, forbidden) {
				t.Fatalf("台账不应包含 %q: %s", forbidden, row.ChangesJSON)
			}
		}
		if res.AuditID != row.ID {
			t.Fatalf("AuditID 不一致: res=%d row=%d", res.AuditID, row.ID)
		}
	})
}

func TestExecutorReservedHeadersNotForwarded(t *testing.T) {
	cat := execTestCatalog()
	makeInvocation := func() *assistant.Invocation {
		return &assistant.Invocation{
			Op: assistant.OpMeta{ID: "get_item", Method: "get", Path: "/admin/items/{id}", ReadOnly: true},
			Req: assistant.CanonicalRequest{
				Method: "GET",
				Path:   "/admin/items/7",
				Headers: map[string]string{
					"Authorization":       "Bearer handcrafted-evil",
					"Cookie":              "evil=1",
					"X-CSRF-Token":        "evil-csrf",
					"Host":                "evil.example",
					"Content-Length":      "1",
					"Transfer-Encoding":   "chunked",
					"Connection":          "keep-alive",
					"Proxy-Authorization": "Basic evil",
					"X-Forwarded-For":     "1.2.3.4",
					"X-Forwarded-Host":    "evil.example",
					"X-Custom":            "keep-me",
				},
			},
		}
	}

	t.Run("reserved headers stripped", func(t *testing.T) {
		store := newSessionTestStore(t)
		var got http.Header
		var gotHost string
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			gotHost = r.Host
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), makeInvocation())
		if res.StatusCode != 200 {
			t.Fatalf("状态码不符: %+v", res)
		}
		if got.Get("Authorization") != "Bearer run-token" || len(got.Values("Authorization")) != 1 {
			t.Fatalf("Authorization 应只来自 RunInfo: %v", got.Values("Authorization"))
		}
		for _, name := range []string{
			"Cookie", "X-CSRF-Token", "Host", "Content-Length", "Transfer-Encoding",
			"Connection", "Proxy-Authorization", "X-Forwarded-For", "X-Forwarded-Host",
		} {
			if got.Get(name) != "" {
				t.Fatalf("保留头 %s 不应被转发: %q", name, got.Get(name))
			}
		}
		if got.Get("X-Custom") != "keep-me" {
			t.Fatalf("普通非保留头应保留: %q", got.Get("X-Custom"))
		}
		if gotHost == "evil.example" {
			t.Fatalf("Host 不应取手工 Invocation 值: %q", gotHost)
		}
	})

	t.Run("no run auth strips handcrafted credentials", func(t *testing.T) {
		store := newSessionTestStore(t)
		var got http.Header
		mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		info := execRunInfo()
		info.AuthHeaders = nil
		res := ex.Execute(execCtx(info), makeInvocation())
		if res.StatusCode != 200 {
			t.Fatalf("状态码不符: %+v", res)
		}
		for _, name := range []string{"Authorization", "Cookie", "X-CSRF-Token", "X-Forwarded-For"} {
			if got.Get(name) != "" {
				t.Fatalf("无运行认证时不应转发 %s: %q", name, got.Get(name))
			}
		}
		if got.Get("X-Custom") != "keep-me" {
			t.Fatalf("普通非保留头应保留: %q", got.Get("X-Custom"))
		}
	})
}

func TestExecutorMissingRunInfo(t *testing.T) {
	t.Run("read operation without run info", func(t *testing.T) {
		cat := execTestCatalog()
		inv := execBuildInvocation(t, cat, `{"operation":"get_item","arguments":{"path":{"id":1}}}`)
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		grant := &execFakeGrant{consumeID: "should-not-consume"}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant, Catalog: cat})
		res := ex.Execute(context.Background(), inv)
		if mux.count() != 0 {
			t.Fatalf("缺少 RunInfo 不应发出 HTTP, hits=%d", mux.count())
		}
		if grant.consumeCount() != 0 || len(grant.finishes()) != 0 {
			t.Fatalf("缺少 RunInfo 不应消费/收尾授权: consume=%d finish=%+v", grant.consumeCount(), grant.finishes())
		}
		if res.StatusCode != 0 {
			t.Fatalf("未执行时 StatusCode 应为 0, got %d", res.StatusCode)
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != false || body["error"] != "assistant run context is unavailable" {
			t.Fatalf("缺少 RunInfo 应返回错误体: %s", res.Body)
		}
		rows := execAuditRows(t, store)
		if len(rows) != 1 {
			t.Fatalf("应写入一条台账, got %d", len(rows))
		}
		row := rows[0]
		if row.ActorID != 0 || row.ActorUsername != "" || row.StatusCode != 0 {
			t.Fatalf("缺失上下文的台账行不符: %+v", row)
		}
		changes := execDecodeChanges(t, row.ChangesJSON)
		if changes["outcome"] != "error" || changes["session_id"] != "" || changes["run_id"] != "" || changes["mode"] != "" {
			t.Fatalf("缺失上下文的台账 changes 不符: %s", row.ChangesJSON)
		}
	})

	t.Run("write operation without run info does not consume grant", func(t *testing.T) {
		cat := execTestCatalog()
		inv := execBuildInvocation(t, cat, `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`)
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		grant := &execFakeGrant{consumeID: "appr-77"}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant, Catalog: cat})
		res := ex.Execute(context.Background(), inv)
		if grant.consumeCount() != 0 || len(grant.finishes()) != 0 {
			t.Fatalf("缺少 RunInfo 不应调用 Consume/Finish: consume=%d finish=%+v", grant.consumeCount(), grant.finishes())
		}
		if mux.count() != 0 {
			t.Fatalf("缺少 RunInfo 不应发出 HTTP, hits=%d", mux.count())
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != false || body["error"] != "assistant run context is unavailable" {
			t.Fatalf("应返回错误体: %s", res.Body)
		}
		rows := execAuditRows(t, store)
		if len(rows) != 1 {
			t.Fatalf("应写入一条台账, got %d", len(rows))
		}
		changes := execDecodeChanges(t, rows[0].ChangesJSON)
		if changes["outcome"] != "error" || changes["approval_id"] != "" {
			t.Fatalf("缺失上下文写台账不符: %s", rows[0].ChangesJSON)
		}
		if rows[0].ActorID != 0 || rows[0].ActorUsername != "" || rows[0].StatusCode != 0 {
			t.Fatalf("缺失上下文台账行不符: %+v", rows[0])
		}
	})

	t.Run("zero or partial run info counts as missing", func(t *testing.T) {
		cat := execTestCatalog()
		inv := execBuildInvocation(t, cat, `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`)
		cases := []assistant.RunInfo{
			{AdminID: 0, AdminUsername: "admin7", SessionID: "sess-1", RunID: "run-1", Mode: "manual"},
			{AdminID: 7, AdminUsername: "admin7", SessionID: "sess-1", RunID: "", Mode: "manual"},
		}
		for i, info := range cases {
			store := newSessionTestStore(t)
			mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
			grant := &execFakeGrant{consumeID: "appr-77"}
			ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant, Catalog: cat})
			res := ex.Execute(assistant.WithRunInfo(context.Background(), info), inv)
			if mux.count() != 0 || grant.consumeCount() != 0 || len(grant.finishes()) != 0 {
				t.Fatalf("case %d: 无效 RunInfo 不应执行或消费授权: hits=%d consume=%d finish=%+v", i, mux.count(), grant.consumeCount(), grant.finishes())
			}
			body := execDecodeBody(t, res.Body)
			if body["ok"] != false || body["error"] != "assistant run context is unavailable" {
				t.Fatalf("case %d: 结果体不符: %s", i, res.Body)
			}
		}
	})
}

func TestExecutorAuthoritativeCatalogValidation(t *testing.T) {
	t.Run("nil catalog rejects without consuming approval", func(t *testing.T) {
		cat := execTestCatalog()
		inv := execBuildInvocation(t, cat, `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`)
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		grant := &execFakeGrant{consumeID: "appr-1"}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != 0 || mux.count() != 0 || grant.consumeCount() != 0 || len(grant.finishes()) != 0 {
			t.Fatalf("nil 目录应拒绝且不消费授权: res=%+v hits=%d consume=%d finishes=%+v", res, mux.count(), grant.consumeCount(), grant.finishes())
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != false || body["error"] != "executor is not configured" {
			t.Fatalf("nil 目录结果体不符: %s", res.Body)
		}
		rows := execAuditRows(t, store)
		if len(rows) != 1 || execDecodeChanges(t, rows[0].ChangesJSON)["outcome"] != "error" {
			t.Fatalf("nil 目录应记录 error 台账: %+v", rows)
		}
	})

	baseCat := execTestCatalog()
	baseInv := execBuildInvocation(t, baseCat, `{"operation":"get_item","arguments":{"path":{"id":5}}}`)
	cases := []struct {
		name   string
		mutate func(*assistant.Invocation)
		want   string
	}{
		{
			name: "unknown operation",
			mutate: func(inv *assistant.Invocation) {
				inv.Op.ID = "drop_all"
			},
		},
		{
			name: "mismatched request path extra segment",
			mutate: func(inv *assistant.Invocation) {
				inv.Req.Path = "/admin/import"
			},
		},
		{
			name: "mismatched request path literal",
			mutate: func(inv *assistant.Invocation) {
				inv.Req.Path = "/admin/other/5"
			},
		},
		{
			name: "mismatched request method",
			mutate: func(inv *assistant.Invocation) {
				inv.Req.Method = "POST"
			},
		},
		{
			name: "mismatched op method copy",
			mutate: func(inv *assistant.Invocation) {
				inv.Op.Method = "post"
			},
		},
		{
			name: "mismatched op path copy",
			mutate: func(inv *assistant.Invocation) {
				inv.Op.Path = "/admin/other/{id}"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := *baseInv
			tc.mutate(&inv)
			store := newSessionTestStore(t)
			mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
			grant := &execFakeGrant{consumeID: "appr-1"}
			ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant, Catalog: baseCat})
			res := ex.Execute(execCtx(execRunInfo()), &inv)
			if res.StatusCode != 0 || mux.count() != 0 {
				t.Fatalf("不匹配调用应在 HTTP 前拒绝: res=%+v hits=%d", res, mux.count())
			}
			body := execDecodeBody(t, res.Body)
			if body["ok"] != false || body["error"] != "operation is not permitted by the executor catalog" {
				t.Fatalf("拒绝结果体不符: %s", res.Body)
			}
			rows := execAuditRows(t, store)
			if len(rows) != 1 {
				t.Fatalf("应写入一条台账, got %d", len(rows))
			}
			changes := execDecodeChanges(t, rows[0].ChangesJSON)
			if changes["outcome"] != "error" || changes["http_status"] != float64(0) || changes["approval_id"] != "" {
				t.Fatalf("拒绝台账不符: %s", rows[0].ChangesJSON)
			}
			if grant.consumeCount() != 0 {
				t.Fatalf("目录校验失败不应消费授权: consume=%d", grant.consumeCount())
			}
		})
	}

	t.Run("forged read-only write op still requires grant", func(t *testing.T) {
		inv := execBuildInvocation(t, baseCat, `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`)
		inv.Op.ReadOnly = true
		inv.Op.SensitiveRead = false
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: baseCat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != 0 || mux.count() != 0 {
			t.Fatalf("伪造 ReadOnly 的写操作不应执行: res=%+v hits=%d", res, mux.count())
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != false || body["error"] != "operation not approved" {
			t.Fatalf("伪造 ReadOnly 应被拒绝: %s", res.Body)
		}
		rows := execAuditRows(t, store)
		if len(rows) != 1 || execDecodeChanges(t, rows[0].ChangesJSON)["outcome"] != "denied" {
			t.Fatalf("伪造 ReadOnly 应记录 denied 台账: %+v", rows)
		}

		inv2 := execBuildInvocation(t, baseCat, `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`)
		inv2.Op.ReadOnly = true
		grant := &execFakeGrant{consumeID: "appr-forged"}
		store2 := newSessionTestStore(t)
		ex2 := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store2, Approvals: grant, Catalog: baseCat})
		res2 := ex2.Execute(execCtx(execRunInfo()), inv2)
		if grant.consumeCount() != 1 || mux.count() != 1 || res2.StatusCode != 200 {
			t.Fatalf("伪造 ReadOnly 获批后仍须 Consume: consume=%d hits=%d res=%+v", grant.consumeCount(), mux.count(), res2)
		}
	})

	t.Run("forged sensitive-read false still requires grant", func(t *testing.T) {
		inv := execBuildInvocation(t, baseCat, `{"operation":"get_request_logs"}`)
		inv.Op.SensitiveRead = false
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"items":[]}`)}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: baseCat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != 0 || mux.count() != 0 {
			t.Fatalf("伪造非敏感读不应执行: res=%+v hits=%d", res, mux.count())
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != false || body["error"] != "operation not approved" {
			t.Fatalf("伪造 SensitiveRead=false 应被拒绝: %s", res.Body)
		}
	})

	t.Run("forged file-output flags are ignored", func(t *testing.T) {
		// 非文件操作被伪造 FileOutput=true：仍按普通读执行 HTTP，不发 file_ready。
		readInv := execBuildInvocation(t, baseCat, `{"operation":"get_item","arguments":{"path":{"id":5}}}`)
		readInv.Op.FileOutput = true
		store := newSessionTestStore(t)
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		events := &execFakeEvents{}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Events: events, Catalog: baseCat})
		res := ex.Execute(execCtx(execRunInfo()), readInv)
		if mux.count() != 1 || res.FileReady != nil || len(events.snapshot()) != 0 || res.StatusCode != 200 {
			t.Fatalf("伪造 FileOutput=true 应被忽略: hits=%d res=%+v events=%+v", mux.count(), res, events.snapshot())
		}

		// 真实文件输出被伪造 FileOutput=false：仍按目录+query 判定为 file_ready，不执行 HTTP。
		exportInv := execBuildInvocation(t, baseCat, `{"operation":"export_usage","arguments":{"query":{"format":"csv"}}}`)
		exportInv.Op.FileOutput = false
		store2 := newSessionTestStore(t)
		mux2 := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		events2 := &execFakeEvents{}
		ex2 := assistant.NewExecutor(assistant.ExecDeps{Mux: mux2, Store: store2, Events: events2, Catalog: baseCat})
		res2 := ex2.Execute(execCtx(execRunInfo()), exportInv)
		if mux2.count() != 0 || res2.FileReady == nil || len(events2.snapshot()) != 1 {
			t.Fatalf("伪造 FileOutput=false 应被忽略: hits=%d res=%+v", mux2.count(), res2)
		}

		// format=json 的 usage/export 按权威收窄不是文件输出：即使伪造 FileOutput=true 也执行 HTTP。
		jsonInv := execBuildInvocation(t, baseCat, `{"operation":"export_usage","arguments":{"query":{"format":"json"}}}`)
		jsonInv.Op.FileOutput = true
		store3 := newSessionTestStore(t)
		mux3 := &execStubMux{handler: execJSONSuccessHandler(`{"usage":[]}`)}
		events3 := &execFakeEvents{}
		ex3 := assistant.NewExecutor(assistant.ExecDeps{Mux: mux3, Store: store3, Events: events3, Catalog: baseCat})
		res3 := ex3.Execute(execCtx(execRunInfo()), jsonInv)
		if mux3.count() != 1 || res3.FileReady != nil || len(events3.snapshot()) != 0 || res3.StatusCode != 200 {
			t.Fatalf("format=json 的 usage/export 应按权威收窄执行 HTTP: hits=%d res=%+v events=%+v", mux3.count(), res3, events3.snapshot())
		}
	})
}

func TestExecutorAuditWriteFailureTolerated(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"get_item","arguments":{"path":{"id":5}}}`)

	t.Run("nil store", func(t *testing.T) {
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != 200 || res.AuditID != 0 {
			t.Fatalf("nil Store 结果不符: %+v", res)
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != true {
			t.Fatalf("nil Store 不应影响结果: %s", res.Body)
		}
	})

	t.Run("closed store", func(t *testing.T) {
		store := newSessionTestStore(t)
		if err := store.Close(); err != nil {
			t.Fatalf("关闭 Store 失败: %v", err)
		}
		mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
		ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
		res := ex.Execute(execCtx(execRunInfo()), inv)
		if res.StatusCode != 200 || res.AuditID != 0 {
			t.Fatalf("Store 写入失败不应影响结果: %+v", res)
		}
		body := execDecodeBody(t, res.Body)
		if body["ok"] != true {
			t.Fatalf("Store 写入失败不应影响结果: %s", res.Body)
		}
	})
}

func TestExecutorRecordRejection(t *testing.T) {
	cat := execTestCatalog()
	inv := execBuildInvocation(t, cat, `{"operation":"create_item","arguments":{"body":{"name":"secret-arg-value"}}}`)
	store := newSessionTestStore(t)
	ex := assistant.NewExecutor(assistant.ExecDeps{Store: store, Catalog: cat})
	ctx := execCtx(execRunInfo())
	ex.RecordRejection(ctx, inv, "approval_denied", "appr-gate-1")
	ex.RecordRejection(ctx, nil, "approval_cancelled", "appr-gate-2")

	rows := execAuditRows(t, store)
	if len(rows) != 2 {
		t.Fatalf("RecordRejection 应写入两条台账, got %d", len(rows))
	}
	row := rows[1]
	if row.ActorID != 7 || row.ActorUsername != "admin7" ||
		row.Action != model.AuditActionAssistantInvoke ||
		row.ResourceType != model.AuditResourceAssistantToolInvocation ||
		row.ResourceName != "create_item" || row.Method != "POST" || row.Path != "/admin/items" ||
		row.StatusCode != 0 || row.ClientIP != "" {
		t.Fatalf("RecordRejection 台账行不符: %+v", row)
	}
	changes := execDecodeChanges(t, row.ChangesJSON)
	if changes["outcome"] != "approval_denied" || changes["approval_id"] != "appr-gate-1" ||
		changes["operation"] != "create_item" || changes["method"] != "POST" || changes["path"] != "/admin/items" ||
		changes["session_id"] != "sess-1" || changes["run_id"] != "run-1" || changes["mode"] != "manual" ||
		changes["http_status"] != float64(0) {
		t.Fatalf("RecordRejection changes 不符: %s", row.ChangesJSON)
	}
	if strings.Contains(row.ChangesJSON, "secret-arg-value") || strings.Contains(row.ChangesJSON, "arguments") {
		t.Fatalf("RecordRejection 不应含参数: %s", row.ChangesJSON)
	}
	if duration, ok := changes["duration_ms"].(float64); !ok || duration < 0 {
		t.Fatalf("RecordRejection duration_ms 应为非负数: %s", row.ChangesJSON)
	}

	nilRow := rows[0]
	if nilRow.ResourceName != "" || nilRow.Method != "" || nilRow.Path != "" || nilRow.StatusCode != 0 {
		t.Fatalf("nil inv 的 RecordRejection 台账行不符: %+v", nilRow)
	}
	nilChanges := execDecodeChanges(t, nilRow.ChangesJSON)
	if nilChanges["outcome"] != "approval_cancelled" || nilChanges["approval_id"] != "appr-gate-2" ||
		nilChanges["operation"] != "" || nilChanges["http_status"] != float64(0) {
		t.Fatalf("nil inv 的 RecordRejection changes 不符: %s", nilRow.ChangesJSON)
	}

	// Store 为 nil 时安全跳过。
	noStore := assistant.NewExecutor(assistant.ExecDeps{Catalog: cat})
	noStore.RecordRejection(ctx, inv, "approval_timeout", "appr-x")
}
