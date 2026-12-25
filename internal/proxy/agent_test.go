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

// 本文件是「数据面从 User-Agent 采集 Agent」的黑盒用例：
// 经真实 HTTP 往返驱动 /v1/chat/completions，断言用量明细与 Agent 派生日表都落库了归一化后的 Agent。

import (
	"context"
	"net/http"
	"testing"

	"aigate/internal/model"
)

func TestUsageLogRecordsAgentFromUserAgent(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	pm := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

	resp := e.postChat(t, token, reqWithModel("mock-a"), map[string]string{
		"User-Agent": "codex_cli_rs/0.55.0 (Linux; x86_64)",
	})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	e.stopUsage()

	read := openReadDB(t, e.dsn)
	var logs []model.LLMUsageLog
	if err := read.Order("id asc").Find(&logs).Error; err != nil {
		t.Fatalf("query llm_usage_logs: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("llm_usage_logs 行数 = %d, want 1", len(logs))
	}
	if logs[0].Agent != "codex" {
		t.Fatalf("llm_usage_logs.agent = %q, want codex", logs[0].Agent)
	}

	var agents []model.DailyUsageAgent
	if err := read.Find(&agents).Error; err != nil {
		t.Fatalf("query daily_usage_agents: %v", err)
	}
	var codex *model.DailyUsageAgent
	for i := range agents {
		if agents[i].Agent == "codex" {
			codex = &agents[i]
			break
		}
	}
	if codex == nil {
		t.Fatalf("daily_usage_agents 缺少 agent=codex 行：%+v", agents)
	}
	if codex.RequestCount != 1 {
		t.Fatalf("daily_usage_agents(agent=codex).request_count = %d, want 1", codex.RequestCount)
	}
}

func TestUsageLogAgentFollowsConfiguredRules(t *testing.T) {
	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	pm := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

	if _, err := e.store.UpdateSettings(context.Background(), map[string]any{
		"agent_ua_rules": `[{"pattern":"^([A-Za-z]+)_cli/"}]`,
	}); err != nil {
		t.Fatalf("update settings: %v", err)
	}
	if err := e.agentUA.Reload(context.Background()); err != nil {
		t.Fatalf("reload rules: %v", err)
	}
	resp := e.postChat(t, token, reqWithModel("mock-a"), map[string]string{
		"User-Agent": "Fancy_cli/1.0",
	})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	if _, err := e.store.UpdateSettings(context.Background(), map[string]any{
		"agent_ua_rules": `[]`,
	}); err != nil {
		t.Fatalf("update settings: %v", err)
	}
	if err := e.agentUA.Reload(context.Background()); err != nil {
		t.Fatalf("reload rules: %v", err)
	}
	resp = e.postChat(t, token, reqWithModel("mock-a"), map[string]string{
		"User-Agent": "Fancy_cli/1.0",
	})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	e.stopUsage()

	read := openReadDB(t, e.dsn)
	var logs []model.LLMUsageLog
	if err := read.Order("id asc").Find(&logs).Error; err != nil {
		t.Fatalf("query llm_usage_logs: %v", err)
	}
	if len(logs) != 2 {
		t.Fatalf("llm_usage_logs 行数 = %d, want 2", len(logs))
	}
	if logs[0].Agent != "fancy" {
		t.Fatalf("llm_usage_logs[0].agent = %q, want fancy", logs[0].Agent)
	}
	if logs[1].Agent != "" {
		t.Fatalf("llm_usage_logs[1].agent = %q, want empty", logs[1].Agent)
	}
}
