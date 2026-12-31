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

// 本文件是工作目录抽取、会话级固定与用量落库的黑盒用例：首条 Prompt 抽到的目录按会话固定，
// 会话后续请求沿用；无会话请求只记当前用量行；首次发现回填该会话此前空目录行；
// 全部三个对话入口均生效（含 Responses 后台任务），非对话入口不记录。

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

const workdirKiloUA = "Kilo-Code/7.11.3 ai-sdk/provider-utils/4.0.33 runtime/bun/1.4.4"

// workdirKiloEnvironmentDetails 是 Kilo Code 首条 Prompt 中附带工作目录的原文形态。
func workdirKiloEnvironmentDetails(dir string) string {
	return "\n\n<environment_details>\nMessage time: 2026-12-29T01:51:51Z\nWorking directory: " + dir +
		"\nWorkspace root folder: " + dir + "\n</environment_details>"
}

// workdirChatBody 构造一条带指定用户文本的 chat/completions 请求体。
func workdirChatBody(t *testing.T, userText string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"model": "mock-a",
		"messages": []any{
			map[string]any{"role": "system", "content": "You are Kilo, a highly skilled software engineer."},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": userText},
			}},
		},
	})
	if err != nil {
		t.Fatalf("marshal chat body: %v", err)
	}
	return string(body)
}

// workdirPostResponses 以指定请求头发起一次 POST /v1/responses（postResponses 不接受附加头）。
func workdirPostResponses(t *testing.T, e *env, token, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.server.URL+responsesPath, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build responses request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do responses request: %v", err)
	}
	return resp
}

// workdirSingleUsageRow 排空记账并断言恰好一条用量行，返回该行。
func workdirSingleUsageRow(t *testing.T, e *env) model.LLMUsageLog {
	t.Helper()
	e.stopUsage()
	rows := usageRowsByID(t, e)
	if len(rows) != 1 {
		t.Fatalf("usage rows = %d, want 1", len(rows))
	}
	return rows[0]
}

// workdirSessionRows 直读 sessions，按 session_key 升序返回（用于断言会话表内容）。
func workdirSessionRows(t *testing.T, e *env) []model.Session {
	t.Helper()
	db := openReadDB(t, e.dsn)
	var rows []model.Session
	if err := db.Order("session_key asc").Find(&rows).Error; err != nil {
		t.Fatalf("query sessions: %v", err)
	}
	return rows
}

// TestWorkdirRecordedAndSessionFixed：首条 Prompt 抽到的目录写入会话表；同会话后续请求即使
// 不带目录文本或带来不同目录，都沿用首次固定的工作目录。
func TestWorkdirRecordedAndSessionFixed(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
	headers := map[string]string{
		"User-Agent":          workdirKiloUA,
		"X-Session-Id":        "wd-s1",
		"X-Parent-Session-ID": "wd-parent",
	}

	resp := e.postChat(t, token, workdirChatBody(t, workdirKiloEnvironmentDetails("/data/workspace")), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	// 第二条请求的 body 不再携带 Working directory 文本。
	resp = e.postChat(t, token, workdirChatBody(t, "继续刚才的任务"), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	// 第三条请求带不同目录：会话已固定，不得改变。
	resp = e.postChat(t, token, workdirChatBody(t, workdirKiloEnvironmentDetails("/other")), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	e.stopUsage()
	rows := usageRowsByID(t, e)
	if len(rows) != 3 {
		t.Fatalf("usage rows = %d, want 3", len(rows))
	}
	for i, row := range rows {
		if row.WorkDir != "/data/workspace" {
			t.Fatalf("rows[%d].WorkDir = %q, want %q", i, row.WorkDir, "/data/workspace")
		}
	}

	sessions := workdirSessionRows(t, e)
	if len(sessions) != 1 {
		t.Fatalf("sessions rows = %d, want 1", len(sessions))
	}
	got := sessions[0]
	if got.SessionKey == "" {
		t.Fatal("sessions.SessionKey is empty, want the per-key session key")
	}
	if got.WorkDir != "/data/workspace" {
		t.Fatalf("sessions.WorkDir = %q, want %q", got.WorkDir, "/data/workspace")
	}
	if got.Agent != "kilo-code" {
		t.Fatalf("sessions.Agent = %q, want %q", got.Agent, "kilo-code")
	}
	if got.ParentSessionID != "" {
		t.Fatalf("sessions.ParentSessionID = %q, want empty (generic parent header is ignored)", got.ParentSessionID)
	}
}

// TestWorkdirSessionlessOnlyCurrentRow：无会话标识时只把本次候选目录记到当前用量行，
// 不写会话表。
func TestWorkdirSessionlessOnlyCurrentRow(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	resp := e.postChat(t, token, workdirChatBody(t, workdirKiloEnvironmentDetails("/data/workspace")), map[string]string{
		"User-Agent": workdirKiloUA,
	})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	row := workdirSingleUsageRow(t, e)
	if row.WorkDir != "/data/workspace" {
		t.Fatalf("WorkDir = %q, want %q", row.WorkDir, "/data/workspace")
	}
	if sessions := workdirSessionRows(t, e); len(sessions) != 0 {
		t.Fatalf("sessions rows = %d, want 0 for a sessionless request", len(sessions))
	}
}

// TestWorkdirSessionLookupWithoutAgentRules：会话已由 Kilo UA 固定 /data/workspace 后，
// 后续请求即使 Agent 无工作目录规则（UA 换为 Mystery 或 UA 缺省）且 body 无目录文本，
// 用量行仍沿用会话目录，不会缺失。
func TestWorkdirSessionLookupWithoutAgentRules(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
	sessionID := "wd-agent-rules"

	// 首条请求用带工作目录规则的 Kilo UA 固定会话目录。
	// 统一用 X-Conversation-ID 作为会话标识，保证后续 UA 变化后仍解析到同一会话。
	resp := e.postChat(t, token, workdirChatBody(t, workdirKiloEnvironmentDetails("/data/workspace")), map[string]string{
		"User-Agent":        workdirKiloUA,
		"X-Conversation-ID": sessionID,
	})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	// UA 换为有识别规则但无工作目录规则的 Mystery，body 无目录文本。
	resp = e.postChat(t, token, workdirChatBody(t, "继续刚才的任务"), map[string]string{
		"User-Agent":        "Mystery/1.0",
		"X-Conversation-ID": sessionID,
	})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	// 请求不带 User-Agent：同样回退到会话目录。
	resp = e.postChat(t, token, workdirChatBody(t, "再继续"), map[string]string{
		"X-Conversation-ID": sessionID,
	})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	e.stopUsage()
	rows := usageRowsByID(t, e)
	if len(rows) != 3 {
		t.Fatalf("usage rows = %d, want 3", len(rows))
	}
	for i, row := range rows {
		if row.WorkDir != "/data/workspace" {
			t.Fatalf("rows[%d].WorkDir = %q, want %q", i, row.WorkDir, "/data/workspace")
		}
	}
	sessions := workdirSessionRows(t, e)
	if len(sessions) != 1 {
		t.Fatalf("sessions rows = %d, want 1", len(sessions))
	}
	if sessions[0].WorkDir != "/data/workspace" {
		t.Fatalf("sessions.WorkDir = %q, want %q", sessions[0].WorkDir, "/data/workspace")
	}
}

// TestWorkdirBackfillsEarlierEmptyRows：同一会话先发出的请求无目录文本（行 1 为空），
// 首次抽到目录时把此前该会话的空目录行回填为同一目录。
func TestWorkdirBackfillsEarlierEmptyRows(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
	headers := map[string]string{
		"User-Agent":   workdirKiloUA,
		"X-Session-Id": "wd-backfill",
	}

	resp := e.postChat(t, token, workdirChatBody(t, "还没有工作目录文本的第一问"), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	resp = e.postChat(t, token, workdirChatBody(t, workdirKiloEnvironmentDetails("/data/workspace")), headers)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	e.stopUsage()
	rows := usageRowsByID(t, e)
	if len(rows) != 2 {
		t.Fatalf("usage rows = %d, want 2", len(rows))
	}
	for i, row := range rows {
		if row.WorkDir != "/data/workspace" {
			t.Fatalf("rows[%d].WorkDir = %q, want %q", i, row.WorkDir, "/data/workspace")
		}
	}
	if sessions := workdirSessionRows(t, e); len(sessions) != 1 {
		t.Fatalf("sessions rows = %d, want 1", len(sessions))
	}
}

// TestWorkdirAllChatIngressRoutes：三个对话入口都从对应协议形态的 Prompt 文本抽取工作目录；
// Responses 后台任务完成后用量行仍带工作目录。
func TestWorkdirAllChatIngressRoutes(t *testing.T) {
	t.Parallel()

	t.Run("chat", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

		resp := e.postChat(t, token, workdirChatBody(t, workdirKiloEnvironmentDetails("/chat/work")), map[string]string{
			"User-Agent":   workdirKiloUA,
			"X-Session-Id": "wd-route-chat",
		})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)

		if row := workdirSingleUsageRow(t, e); row.WorkDir != "/chat/work" {
			t.Fatalf("WorkDir = %q, want %q", row.WorkDir, "/chat/work")
		}
	})

	t.Run("anthropic", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okAnthropicMessage))
		pm := mustCreateProviderModel(t, e.store, newAnthropicProviderModel("mock-claude", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(pm.ID, 0))
		body := marshalBody(t, map[string]any{
			"model":      "mock-claude",
			"max_tokens": 64,
			"messages": []any{
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "text", "text": workdirKiloEnvironmentDetails("/anthropic/work")},
				}},
			},
		})
		resp := e.postMessages(t, body, map[string]string{
			"x-api-key":    token,
			"User-Agent":   workdirKiloUA,
			"X-Session-Id": "wd-route-anthropic",
		})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)

		if row := workdirSingleUsageRow(t, e); row.WorkDir != "/anthropic/work" {
			t.Fatalf("WorkDir = %q, want %q", row.WorkDir, "/anthropic/work")
		}
	})

	t.Run("responses", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		body := marshalBody(t, map[string]any{
			"model": "mock-a",
			"input": []any{
				map[string]any{"type": "message", "role": "user", "content": []any{
					map[string]any{"type": "input_text", "text": "<environment_context>\n<cwd>/codex/work</cwd>\n</environment_context>"},
				}},
			},
		})
		resp := workdirPostResponses(t, e, token, body, map[string]string{
			"User-Agent": "codex_cli_rs/1.0",
		})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)

		if row := workdirSingleUsageRow(t, e); row.WorkDir != "/codex/work" {
			t.Fatalf("WorkDir = %q, want %q", row.WorkDir, "/codex/work")
		}
	})

	t.Run("responses background", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		m := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		resp := workdirPostResponses(t, e, token,
			`{"model":"mock-a","background":true,"input":"<environment_context>\n<cwd>/codex/bg</cwd>\n</environment_context>"}`,
			map[string]string{"User-Agent": "codex_cli_rs/1.0"})
		assertStatus(t, resp, http.StatusOK)
		out := decodeResponsesBody(t, readBody(t, resp))
		id, _ := out["id"].(string)
		_ = waitResponseStatus(t, e, token, id, model.ResponseStateStatusCompleted)

		if row := workdirSingleUsageRow(t, e); row.WorkDir != "/codex/bg" {
			t.Fatalf("WorkDir = %q, want %q", row.WorkDir, "/codex/bg")
		}
	})
}

// TestWorkdirNonChatEndpointEmpty：非对话入口（embeddings）即使 Agent 有目录规则、
// 请求里带目录文本与会话头，用量行 WorkDir 也恒为空串。
func TestWorkdirNonChatEndpointEmpty(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, embeddingUpstreamReply))
	m := newProviderModel("up-embed", e.upstream.URL+"/v1")
	m.Protocols = []string{model.ModelTypeEmbeddings}
	m.QuotaDay = -1
	m.BillingMode = model.BillingModeInputOnly
	pm := mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

	body := `{"model":"up-embed","input":"<environment_details>\nWorking directory: /embed/work\n</environment_details>"}`
	req, err := http.NewRequest(http.MethodPost, e.server.URL+"/v1/embeddings", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build embeddings request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", workdirKiloUA)
	req.Header.Set("X-Session-Id", "wd-embed-session")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do embeddings request: %v", err)
	}
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	if row := workdirSingleUsageRow(t, e); row.WorkDir != "" {
		t.Fatalf("WorkDir = %q, want empty for a non-chat endpoint", row.WorkDir)
	}
	// 会话实体仍会由用量账本创建（会话识别作用于全部入口），但非对话入口不得写入工作目录。
	sessions := workdirSessionRows(t, e)
	if len(sessions) != 1 {
		t.Fatalf("sessions rows = %d, want 1 for a non-chat endpoint with a session id", len(sessions))
	}
	if sessions[0].WorkDir != "" {
		t.Fatalf("sessions[0].WorkDir = %q, want empty for a non-chat endpoint", sessions[0].WorkDir)
	}
}
