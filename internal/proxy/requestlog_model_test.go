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
	"net/http"
	"testing"

	"aigate/internal/model"
	"aigate/internal/requestlog"
)

// requestLogMiddleware 用真实的 requestlog.Middleware 采集请求日志行。
func requestLogMiddleware(logs *logEntries) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return requestlog.Middleware(next, logs) }
}

// TestRequestLog_RecordsProviderModelID 验证同步 chat 请求日志行记录最终上游模型 ID 与请求模型名。
func TestRequestLog_RecordsProviderModelID(t *testing.T) {
	logs := &logEntries{}
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody), requestLogMiddleware(logs))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	resp := e.postChat(t, token, reqWithModel("mock-a"), nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	entry := logs.last(t)
	if entry.ProviderModelID != m.ID {
		t.Fatalf("ProviderModelID = %d, want %d", entry.ProviderModelID, m.ID)
	}
	if entry.Model != "mock-a" {
		t.Fatalf("Model = %q, want mock-a", entry.Model)
	}
}

// TestRequestLog_RecordsZeroWhenNoRouteSelected 验证未选中任何上游模型时上游模型 ID 保持 0。
func TestRequestLog_RecordsZeroWhenNoRouteSelected(t *testing.T) {
	logs := &logEntries{}
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody), requestLogMiddleware(logs))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	resp := e.postChat(t, token, reqWithModel("missing"), nil)
	assertStatus(t, resp, http.StatusBadRequest)
	_ = readBody(t, resp)

	if entry := logs.last(t); entry.ProviderModelID != 0 {
		t.Fatalf("ProviderModelID = %d, want 0", entry.ProviderModelID)
	}
}

// TestRequestLog_RecordsFallbackTarget 验证 fallback 后日志行记录的是兜底模型 ID。
func TestRequestLog_RecordsFallbackTarget(t *testing.T) {
	logs := &logEntries{}
	server, _, token, _, backupID := newFallbackEnv(t, requestLogMiddleware(logs))

	resp := postFallbackJSON(t, server, "/v1/chat/completions", token, reqWithModel("mock-a"))
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	if entry := logs.last(t); entry.ProviderModelID != backupID {
		t.Fatalf("ProviderModelID = %d, want backup %d", entry.ProviderModelID, backupID)
	}
}

// TestRequestLog_RecordsBackgroundTarget 验证后台响应请求日志行记录选中的上游模型 ID。
func TestRequestLog_RecordsBackgroundTarget(t *testing.T) {
	logs := &logEntries{}
	e := newEnv(t, respondConstantJSON(http.StatusOK, responsesOKChatBody), requestLogMiddleware(logs))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	id, _ := postBackground(t, e, token, "hello background")
	waitResponseStatus(t, e, token, id, model.ResponseStateStatusCompleted)

	if entry := logs.last(t); entry.ProviderModelID != m.ID {
		t.Fatalf("ProviderModelID = %d, want %d", entry.ProviderModelID, m.ID)
	}
}
