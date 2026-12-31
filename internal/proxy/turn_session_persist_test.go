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

// 本文件是数据面用量行写入会话字段的黑盒用例：带会话头的请求落库会话分组键与原始会话
// 标识，无会话头时按首问派生 aigate-auto: 会话并写入会话字段；推断轮请求（DSH 会话头）
// 同样写入会话字段。

import (
	"net/http"
	"strings"
	"testing"
)

// TestUsageSessions_RecordedOnChat：带 X-Conversation-ID 的 chat 请求落库后写入原始会话
// 标识与 64 位会话分组键；无会话头请求写入派生的 aigate-auto: 会话标识与 64 位会话分组键。
func TestUsageSessions_RecordedOnChat(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	resp := e.postChat(t, token, reqWithModel("mock-a"), map[string]string{
		"X-Conversation-ID": "sess-persist",
	})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	resp = e.postChat(t, token, reqWithModel("mock-a"), nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	e.stopUsage()

	rows := usageRowsByID(t, e)
	if len(rows) != 2 {
		t.Fatalf("usage rows = %d, want 2", len(rows))
	}
	if rows[0].SessionID != "sess-persist" {
		t.Fatalf("SessionID = %q, want sess-persist", rows[0].SessionID)
	}
	if len(rows[0].SessionKey) != 64 {
		t.Fatalf("SessionKey = %q, want 64 hex chars", rows[0].SessionKey)
	}
	if !strings.HasPrefix(rows[1].SessionID, "aigate-auto:") {
		t.Fatalf("SessionID = %q, want derived aigate-auto: session without session header", rows[1].SessionID)
	}
	if len(rows[1].SessionKey) != 64 {
		t.Fatalf("SessionKey = %q, want 64 hex chars for derived session", rows[1].SessionKey)
	}
}

// TestUsageSessions_InferredRequestRecorded：带 DSH 会话头的推断轮请求落库后会话字段非空。
func TestUsageSessions_InferredRequestRecorded(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	msgs := []map[string]any{
		{"role": "user", "content": "hi"},
	}
	resp := e.postChat(t, token, chatMessagesBody(t, msgs), map[string]string{
		"User-Agent":                    "deepseek-harness/0.4.0",
		"x-deepseek-harness-session-id": "sess-infer",
	})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	e.stopUsage()

	rows := usageRowsByID(t, e)
	if len(rows) != 1 {
		t.Fatalf("usage rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.TurnSource != "inferred" {
		t.Fatalf("TurnSource = %q, want inferred", row.TurnSource)
	}
	if row.SessionID != "sess-infer" {
		t.Fatalf("SessionID = %q, want sess-infer", row.SessionID)
	}
	if len(row.SessionKey) != 64 {
		t.Fatalf("SessionKey = %q, want 64 hex chars", row.SessionKey)
	}
}
