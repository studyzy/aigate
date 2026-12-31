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
	"net/http"
	"strings"
	"testing"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/model"
)

// findCatalogTool 按工具名查找生成的 CallableTool。
func findCatalogTool(t *testing.T, tools []trpctool.CallableTool, name string) trpctool.CallableTool {
	t.Helper()
	for _, tool := range tools {
		if tool.Declaration().Name == name {
			return tool
		}
	}
	t.Fatalf("未找到工具 %q", name)
	return nil
}

func TestCatalogToolsDeclaration(t *testing.T) {
	cat, _ := catalogBuild(t)
	tools := assistant.NewCatalogTools(cat, assistant.NewExecutor(assistant.ExecDeps{Catalog: cat}))
	if len(tools) != len(cat.Groups) {
		t.Fatalf("工具数应等于分组数: got %d want %d", len(tools), len(cat.Groups))
	}
	if n := len(assistant.NewCatalogTools(nil, nil)); n != 0 {
		t.Fatalf("nil 目录应返回空工具列表, got %d", n)
	}
	seenNames := make(map[string]bool, len(tools))
	totalDescBytes := 0
	for i, g := range cat.Groups {
		decl := tools[i].Declaration()
		if decl == nil {
			t.Fatalf("分组 %q 的 Declaration 为空", g.Name)
		}
		if decl.Name != cat.ToolName(g.Name) {
			t.Fatalf("工具名不符: got %q want %q", decl.Name, cat.ToolName(g.Name))
		}
		if seenNames[decl.Name] {
			t.Fatalf("工具名重复: %q", decl.Name)
		}
		seenNames[decl.Name] = true
		if len(decl.Name) > 64 {
			t.Fatalf("工具名超过 64 字节: %q", decl.Name)
		}
		if decl.Description != cat.GroupDescription(g) {
			t.Fatalf("分组 %q 工具描述应等于目录分组描述", g.Name)
		}
		if len(decl.Description) > 8<<10 {
			t.Fatalf("分组 %q 工具描述超过单组预算: %d", g.Name, len(decl.Description))
		}
		totalDescBytes += len(decl.Description)
		schema := decl.InputSchema
		if schema == nil || schema.Type != "object" {
			t.Fatalf("分组 %q InputSchema 不符: %+v", g.Name, schema)
		}
		if schema.AdditionalProperties != false {
			t.Fatalf("分组 %q 顶层 schema 应禁止额外字段", g.Name)
		}
		if len(schema.Required) != 1 || schema.Required[0] != "operation" {
			t.Fatalf("分组 %q Required 应仅含 operation: %v", g.Name, schema.Required)
		}
		opProp := schema.Properties["operation"]
		if opProp == nil || opProp.Type != "string" {
			t.Fatalf("分组 %q operation schema 不符: %+v", g.Name, opProp)
		}
		if len(opProp.Enum) != len(g.Tools) {
			t.Fatalf("分组 %q operation enum 长度不符: got %d want %d", g.Name, len(opProp.Enum), len(g.Tools))
		}
		for j, op := range g.Tools {
			if opProp.Enum[j] != op.ID {
				t.Fatalf("分组 %q operation enum[%d] = %v want %q", g.Name, j, opProp.Enum[j], op.ID)
			}
		}
		argProp := schema.Properties["arguments"]
		if argProp == nil || argProp.Type != "object" {
			t.Fatalf("分组 %q arguments schema 不符: %+v", g.Name, argProp)
		}
		if !strings.Contains(argProp.Description, "description") {
			t.Fatalf("分组 %q arguments 描述应说明参数在工具描述中: %q", g.Name, argProp.Description)
		}
	}
	if totalDescBytes > 40<<10 {
		t.Fatalf("工具描述总量超过预算: %d", totalDescBytes)
	}
}

func TestCatalogToolReadOnlyCall(t *testing.T) {
	cat := execTestCatalog()
	const rawToken = "sk-ag-zzzzzzzzzzzzzzzzzzzzzzzz"
	mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/items/5" {
			t.Errorf("内层路径不符: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer run-token" {
			t.Errorf("认证头不符: %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"` + rawToken + `","prompt_tokens":7,"item":{"id":5}}`))
	}}
	store := newSessionTestStore(t)
	events := &execFakeEvents{}
	ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Events: events, Catalog: cat})
	itemsTool := findCatalogTool(t, assistant.NewCatalogTools(cat, ex), cat.ToolName("items"))
	val, err := itemsTool.Call(execCtx(execRunInfo()), []byte(`{"operation":"get_item","arguments":{"path":{"id":5}}}`))
	if err != nil {
		t.Fatalf("Call 不应返回 Go error: %v", err)
	}
	if mux.count() != 1 {
		t.Fatalf("读操作应命中 mux 一次, got %d", mux.count())
	}
	obj, ok := val.(map[string]any)
	if !ok {
		t.Fatalf("Call 结果应为 JSON 对象: %#v", val)
	}
	if obj["token"] != "[REDACTED]" {
		t.Fatalf("tool 结果 token 未脱敏: %#v", obj)
	}
	if obj["prompt_tokens"] != float64(7) {
		t.Fatalf("tool 结果 prompt_tokens 被误伤: %#v", obj)
	}
	if _, ok := obj["item"]; !ok {
		t.Fatalf("tool 结果丢失 item: %#v", obj)
	}
	published := events.snapshot()
	if len(published) != 1 || published[0].ev.Type != assistant.EventTypeSecretOnce {
		t.Fatalf("应旁路发布 secret_once 事件: %+v", published)
	}
	rows := execAuditRows(t, store)
	if len(rows) != 1 {
		t.Fatalf("应写入一条台账, got %d", len(rows))
	}
	changes := execDecodeChanges(t, rows[0].ChangesJSON)
	if changes["outcome"] != "ok" || changes["operation"] != "get_item" || changes["path"] != "/admin/items/5" {
		t.Fatalf("台账 changes 不符: %s", rows[0].ChangesJSON)
	}
	if strings.Contains(rows[0].ChangesJSON, rawToken) {
		t.Fatalf("台账泄漏密钥: %s", rows[0].ChangesJSON)
	}
}

func TestCatalogToolInvalidArguments(t *testing.T) {
	cat := execTestCatalog()
	mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
	store := newSessionTestStore(t)
	ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
	itemsTool := findCatalogTool(t, assistant.NewCatalogTools(cat, ex), cat.ToolName("items"))
	cases := []struct {
		name        string
		raw         string
		wantErr     string
		wantOutcome string
		wantOp      string
		wantMethod  string
		wantPath    string
	}{
		{"empty input", ``, "invalid arguments", "invalid_arguments", "", "", ""},
		{"malformed json", `not json`, "invalid arguments", "invalid_arguments", "", "", ""},
		{"missing operation", `{}`, "operation is required", "invalid_arguments", "", "", ""},
		{"operation not string", `{"operation":42}`, "operation must be a string", "invalid_arguments", "", "", ""},
		{"unknown operation", `{"operation":"drop_all"}`, "unknown operation", "unknown_operation", "drop_all", "", ""},
		{"operation from other group", `{"operation":"get_request_logs"}`, "unknown operation", "unknown_operation", "get_request_logs", "GET", "/admin/request-logs"},
		{"extra top-level key", `{"operation":"get_item","extra":true}`, "invalid arguments", "invalid_arguments", "get_item", "GET", "/admin/items/{id}"},
		{"arguments wrong type", `{"operation":"get_item","arguments":[]}`, "arguments must be a JSON object", "invalid_arguments", "get_item", "GET", "/admin/items/{id}"},
		{"arguments null", `{"operation":"get_item","arguments":null}`, "arguments must be a JSON object", "invalid_arguments", "get_item", "GET", "/admin/items/{id}"},
		{"missing required argument", `{"operation":"get_item","arguments":{"path":{}}}`, "missing required arguments", "invalid_arguments", "get_item", "GET", "/admin/items/{id}"},
		{"secret argument", `{"operation":"get_item","arguments":{"query":{"password":"hunter2"}}}`, "confirmation card", "invalid_arguments", "get_item", "GET", "/admin/items/{id}"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			val, err := itemsTool.Call(execCtx(execRunInfo()), []byte(tc.raw))
			if err != nil {
				t.Fatalf("Call 不应返回 Go error: %v", err)
			}
			obj, ok := val.(map[string]any)
			if !ok {
				t.Fatalf("错误结果应为 JSON 对象: %#v", val)
			}
			if obj["ok"] != false {
				t.Fatalf("错误结果 ok 应为 false: %#v", obj)
			}
			msg, _ := obj["error"].(string)
			if !strings.Contains(msg, tc.wantErr) {
				t.Fatalf("错误消息 %q 应包含 %q", msg, tc.wantErr)
			}
			if strings.Contains(msg, "hunter2") {
				t.Fatalf("错误消息不应回显参数值: %q", msg)
			}
			if mux.count() != 0 {
				t.Fatalf("参数非法的调用不应命中 mux, hits=%d", mux.count())
			}
			rows := execAuditRows(t, store)
			if len(rows) != i+1 {
				t.Fatalf("参数非法调用也必须写台账: got %d want %d", len(rows), i+1)
			}
			row := rows[0]
			if row.ActorID != 7 || row.ActorUsername != "admin7" ||
				row.Action != model.AuditActionAssistantInvoke ||
				row.ResourceType != model.AuditResourceAssistantToolInvocation ||
				row.ResourceName != tc.wantOp || row.Method != tc.wantMethod || row.Path != tc.wantPath ||
				row.StatusCode != 0 || row.ClientIP != "" {
				t.Fatalf("失败台账行不符: %+v", row)
			}
			changes := execDecodeChanges(t, row.ChangesJSON)
			if changes["outcome"] != tc.wantOutcome || changes["operation"] != tc.wantOp ||
				changes["method"] != tc.wantMethod || changes["path"] != tc.wantPath ||
				changes["approval_id"] != "" || changes["http_status"] != float64(0) ||
				changes["session_id"] != "sess-1" || changes["run_id"] != "run-1" || changes["mode"] != "manual" {
				t.Fatalf("失败台账 changes 不符: %s", row.ChangesJSON)
			}
			if targets, ok := changes["query_target_ids"].(map[string]any); !ok || len(targets) != 0 {
				t.Fatalf("失败台账不应记录 query_target_ids: %s", row.ChangesJSON)
			}
			for _, forbidden := range []string{"hunter2", "password", "confirmation card", "\"arguments\"", "\"query\""} {
				if strings.Contains(row.ChangesJSON, forbidden) {
					t.Fatalf("失败台账泄漏 %q: %s", forbidden, row.ChangesJSON)
				}
			}
		})
	}
	if rows := execAuditRows(t, store); len(rows) != len(cases) {
		t.Fatalf("失败台账总数不符: got %d want %d", len(rows), len(cases))
	}
}

func TestCatalogToolWriteRequiresGrant(t *testing.T) {
	cat := execTestCatalog()
	mux := &execStubMux{handler: execJSONSuccessHandler(`{"ok":true}`)}
	store := newSessionTestStore(t)

	deniedExecutor := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
	deniedTool := findCatalogTool(t, assistant.NewCatalogTools(cat, deniedExecutor), cat.ToolName("items"))
	val, err := deniedTool.Call(execCtx(execRunInfo()), []byte(`{"operation":"create_item","arguments":{"body":{"name":"widget"}}}`))
	if err != nil {
		t.Fatalf("Call 不应返回 Go error: %v", err)
	}
	obj, ok := val.(map[string]any)
	if !ok || obj["ok"] != false || obj["error"] != "operation not approved" {
		t.Fatalf("无授权写操作结果不符: %#v", val)
	}
	if mux.count() != 0 {
		t.Fatalf("无授权写操作不应命中 mux, hits=%d", mux.count())
	}
	rows := execAuditRows(t, store)
	if len(rows) != 1 {
		t.Fatalf("无授权写操作应写一条台账, got %d", len(rows))
	}
	if changes := execDecodeChanges(t, rows[0].ChangesJSON); changes["outcome"] != "denied" {
		t.Fatalf("无授权写操作台账 outcome 不符: %s", rows[0].ChangesJSON)
	}

	grant := &execFakeGrant{consumeID: "appr-tool"}
	allowedExecutor := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Approvals: grant, Catalog: cat})
	allowedTool := findCatalogTool(t, assistant.NewCatalogTools(cat, allowedExecutor), cat.ToolName("items"))
	val2, err := allowedTool.Call(execCtx(execRunInfo()), []byte(`{"operation":"create_item","arguments":{"body":{"name":"widget"}}}`))
	if err != nil {
		t.Fatalf("Call 不应返回 Go error: %v", err)
	}
	obj2, ok := val2.(map[string]any)
	if !ok || obj2["ok"] != true {
		t.Fatalf("获批写操作结果不符: %#v", val2)
	}
	if mux.count() != 1 {
		t.Fatalf("获批写操作应命中 mux 一次, hits=%d", mux.count())
	}
	finishes := grant.finishes()
	if len(finishes) != 1 || finishes[0] != (execFinishCall{ApprovalID: "appr-tool", Executed: true, HTTPStatus: 200}) {
		t.Fatalf("Finish 调用不符: %+v", finishes)
	}
	rows = execAuditRows(t, store)
	if len(rows) != 2 {
		t.Fatalf("应累计两条台账, got %d", len(rows))
	}
}

func TestCatalogToolNonJSONResultAsString(t *testing.T) {
	cat := execTestCatalog()
	mux := &execStubMux{handler: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("plain-result"))
	}}
	store := newSessionTestStore(t)
	ex := assistant.NewExecutor(assistant.ExecDeps{Mux: mux, Store: store, Catalog: cat})
	itemsTool := findCatalogTool(t, assistant.NewCatalogTools(cat, ex), cat.ToolName("items"))
	val, err := itemsTool.Call(execCtx(execRunInfo()), []byte(`{"operation":"get_item","arguments":{"path":{"id":1}}}`))
	if err != nil {
		t.Fatalf("Call 不应返回 Go error: %v", err)
	}
	text, ok := val.(string)
	if !ok || text != "plain-result" {
		t.Fatalf("非 JSON 结果应作为字符串返回: %#v", val)
	}
}

func TestCatalogToolNilExecutor(t *testing.T) {
	cat := execTestCatalog()
	toolWithNilExecutor := findCatalogTool(t, assistant.NewCatalogTools(cat, nil), cat.ToolName("items"))
	val, err := toolWithNilExecutor.Call(execCtx(execRunInfo()), []byte(`{"operation":"get_item","arguments":{"path":{"id":1}}}`))
	if err != nil {
		t.Fatalf("Call 不应返回 Go error: %v", err)
	}
	obj, ok := val.(map[string]any)
	if !ok || obj["ok"] != false {
		t.Fatalf("nil 执行器应返回错误结果值: %#v", val)
	}
}
