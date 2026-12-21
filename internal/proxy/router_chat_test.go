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

// 本文件钉住路由内部 chat 调用能力（Handler.RouteChat）的契约：
// 只接受 up 且 chat 协议的模型；请求体固定为 system + user 两条消息、json_object 输出、
// temperature=0；200 且带 usage 的响应对应记账（不占用户配额），无 choices / 空内容返回 error；
// 超时经 context.WithTimeout 真实生效。

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"aigate/internal/model"
)

// wantRouteChatProtocolMsg 是 RouteChat 对非 chat 协议模型的固定错误文案。
const wantRouteChatProtocolMsg = "routing model is not a chat-protocol model"

// routeChatJudgeBody 是 RouteChat 用例的 mock 上游响应：assistant 回复是一段 JSON 字符串，usage 11/2/13。
const routeChatJudgeBody = `{"id":"chatcmpl","object":"chat.completion","model":"judge",` +
	`"choices":[{"index":0,"message":{"role":"assistant","content":"{\"choice\":\"candidate-a\"}"},` +
	`"finish_reason":"stop"}],` +
	`"usage":{"prompt_tokens":11,"completion_tokens":2,"total_tokens":13}}`

// TestRouteChatRejectsNonChatProtocolModel：决策协议（up 行）不能当路由 chat 模型。
func TestRouteChatRejectsNonChatProtocolModel(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))

	m := newProviderModel("up-decisions", e.upstream.URL+"/v1")
	m.ProtocolType = model.ModelTypeDecisions
	pm := mustCreateProviderModel(t, e.store, m)

	_, err := e.handler.RouteChat(t.Context(), 0, pm.ID, "sys", "user", time.Second)
	if err == nil || !strings.Contains(err.Error(), wantRouteChatProtocolMsg) {
		t.Fatalf("RouteChat(decision protocol model) error = %v, want %q", err, wantRouteChatProtocolMsg)
	}
}

// TestRouteChatRejectsDownstreamModel：down 行没有 protocol_type，不能当路由 chat 模型。
func TestRouteChatRejectsDownstreamModel(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))

	down := mustCreateServiceModel(t, e.store, "down-chat")
	_, err := e.handler.RouteChat(t.Context(), 0, down.ID, "sys", "user", time.Second)
	if err == nil || !strings.Contains(err.Error(), wantRouteChatProtocolMsg) {
		t.Fatalf("RouteChat(downstream model) error = %v, want %q", err, wantRouteChatProtocolMsg)
	}
}

// TestRouteChatUnknownModel：不存在的模型 ID 返回 NotFound，而不是协议错误。
func TestRouteChatUnknownModel(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))

	_, err := e.handler.RouteChat(t.Context(), 0, 999999, "sys", "user", time.Second)
	if err == nil {
		t.Fatal("RouteChat(missing) 应返回错误")
	}
	if !model.IsNotFound(err) {
		t.Fatalf("RouteChat(missing) error = %v, want a not-found error", err)
	}
	if strings.Contains(err.Error(), wantRouteChatProtocolMsg) {
		t.Fatalf("RouteChat(missing) error = %v, must not be the protocol-mismatch message", err)
	}
}

// TestRouteChatCallsChatUpstream：正常路径——请求体固定、返回首条回复文本、按 usage 记账但不占用户配额。
func TestRouteChatCallsChatUpstream(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, routeChatJudgeBody))
	pm := mustCreateProviderModel(t, e.store, newProviderModel("judge", e.upstream.URL+"/v1"))

	content, err := e.handler.RouteChat(t.Context(), 0, pm.ID, "sys prompt", "user prompt", time.Second)
	if err != nil {
		t.Fatalf("RouteChat error = %v", err)
	}
	if content != `{"choice":"candidate-a"}` {
		t.Fatalf("content = %q, want %q", content, `{"choice":"candidate-a"}`)
	}

	body := e.rec.Body()
	if got := body["model"]; got != "judge" {
		t.Fatalf("upstream model = %v, want judge", got)
	}
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("messages = %v, want 2 messages", body["messages"])
	}
	for i, wantRole := range []string{"system", "user"} {
		msg, _ := msgs[i].(map[string]any)
		if got := msg["role"]; got != wantRole {
			t.Fatalf("messages[%d].role = %v, want %s", i, got, wantRole)
		}
	}
	wantContent := []string{"sys prompt", "user prompt"}
	for i, want := range wantContent {
		msg, _ := msgs[i].(map[string]any)
		if got := msg["content"]; got != want {
			t.Fatalf("messages[%d].content = %v, want %q", i, got, want)
		}
	}
	rf, ok := body["response_format"].(map[string]any)
	if !ok || rf["type"] != "json_object" {
		t.Fatalf("response_format = %v, want {type: json_object}", body["response_format"])
	}
	if got := body["temperature"]; got != float64(0) {
		t.Fatalf("temperature = %v, want 0", got)
	}

	e.stopUsage()
	db := openReadDB(t, e.dsn)
	var rows []model.LLMUsageLog
	if err := db.Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("list usage logs: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("usage rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.ProviderModelID != pm.ID {
		t.Fatalf("ProviderModelID = %d, want %d", row.ProviderModelID, pm.ID)
	}
	if row.CountsTowardQuota() {
		t.Fatal("routing chat call must not count toward user quota")
	}
	if row.PromptTokens != 11 || row.CompletionTokens != 2 || row.TotalTokens != 13 {
		t.Fatalf("usage tokens = %d/%d/%d, want 11/2/13", row.PromptTokens, row.CompletionTokens, row.TotalTokens)
	}
}

// TestRouteChatUpstreamErrors：非 200、200 但无 choices、200 但 content 为空串，三者都返回 error。
func TestRouteChatUpstreamErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "non_200", status: http.StatusInternalServerError, body: `{"error":{"message":"boom"}}`},
		{name: "no_choices", status: http.StatusOK,
			body: `{"id":"chatcmpl","object":"chat.completion","model":"judge","choices":[],` +
				`"usage":{"prompt_tokens":3,"completion_tokens":0,"total_tokens":3}}`},
		{name: "empty_content", status: http.StatusOK,
			body: `{"id":"chatcmpl","object":"chat.completion","model":"judge",` +
				`"choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}],` +
				`"usage":{"prompt_tokens":3,"completion_tokens":0,"total_tokens":3}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, respondConstantJSON(tc.status, tc.body))
			pm := mustCreateProviderModel(t, e.store, newProviderModel("judge", e.upstream.URL+"/v1"))

			content, err := e.handler.RouteChat(t.Context(), 0, pm.ID, "sys", "user", time.Second)
			if err == nil {
				t.Fatalf("RouteChat error = nil (content=%q), want an error", content)
			}
		})
	}
}

// TestRouteChatBills200WithoutUsableChoice：200 但无 choices 时仍要按 usage 记账（先记账再解析）。
func TestRouteChatBills200WithoutUsableChoice(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK,
		`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":0,"total_tokens":5}}`))
	pm := mustCreateProviderModel(t, e.store, newProviderModel("judge", e.upstream.URL+"/v1"))

	if _, err := e.handler.RouteChat(t.Context(), 0, pm.ID, "sys", "user", time.Second); err == nil {
		t.Fatal("RouteChat(200 without choices) error = nil, want an error")
	}

	e.stopUsage()
	db := openReadDB(t, e.dsn)
	var rows []model.LLMUsageLog
	if err := db.Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("list usage logs: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("usage rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.PromptTokens != 5 || row.TotalTokens != 5 {
		t.Fatalf("usage tokens = %d/%d/%d, want 5/0/5 (prompt/completion/total)",
			row.PromptTokens, row.CompletionTokens, row.TotalTokens)
	}
	if row.CountsTowardQuota() {
		t.Fatal("routing chat call must not count toward user quota")
	}
}

// TestRouteChatTimeout：上游慢于传入的 timeout 时必须返回 error（context.WithTimeout 真的生效）。
func TestRouteChatTimeout(t *testing.T) {
	slow := func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(okChatBody))
	}
	e := newEnv(t, slow)
	pm := mustCreateProviderModel(t, e.store, newProviderModel("judge", e.upstream.URL+"/v1"))

	if _, err := e.handler.RouteChat(t.Context(), 0, pm.ID, "sys", "user", 50*time.Millisecond); err == nil {
		t.Fatal("RouteChat(timeout 50ms) error = nil, want an error from the expired deadline")
	}
}
