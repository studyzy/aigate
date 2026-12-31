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

// 本文件验证数据面 Agent 识别的完整链路：自定义 header 与系统提示词联合识别、
// 三个聊天入口（Chat Completions / Anthropic Messages / Responses）在改写前识别，
// 以及非聊天入口按 header-only 规则识别。

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// usageAgentsInOrder 排空同步记账并读取 llm_usage_logs，按写入顺序返回 Agent 列。
func usageAgentsInOrder(t *testing.T, e *env) []string {
	t.Helper()
	e.stopUsage()
	e.drainUsageOutbox(t)
	read := openReadDB(t, e.dsn)
	var rows []model.LLMUsageLog
	if err := read.Order("id asc").Find(&rows).Error; err != nil {
		t.Fatalf("query usage logs: %v", err)
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Agent)
	}
	return out
}

func marshalBody(t *testing.T, v map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return string(raw)
}

func TestIdentifyOpenClawAndHermesBySystemPrompt(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	pm := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

	cases := []struct {
		system string
		ua     string
	}{
		{system: "You are a personal assistant running inside OpenClaw. Match level.", ua: "OpenAI/JS 7.68.0"},
		{system: "You are Hermes Agent, built by Nous Research. Be direct.", ua: "OpenAI/Python 2.54.0"},
		{system: "Act as an expert software developer. Edit code.", ua: "OpenAI/Python 2.20.0"},
	}
	for _, tc := range cases {
		body := marshalBody(t, map[string]any{
			"model": "mock-a",
			"messages": []any{
				map[string]any{"role": "system", "content": tc.system},
				map[string]any{"role": "user", "content": "hi"},
			},
		})
		resp := e.postChat(t, token, body, map[string]string{"User-Agent": tc.ua})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
	}

	got := usageAgentsInOrder(t, e)
	want := []string{"openclaw", "hermes", "openai"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage agents = %v, want %v", got, want)
	}
}

func TestIdentifyAnthropicAndResponsesSystemPrompt(t *testing.T) {
	t.Parallel()

	t.Run("anthropic", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okAnthropicMessage))
		pm := mustCreateProviderModel(t, e.store, newAnthropicProviderModel("mock-claude", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

		body := marshalBody(t, map[string]any{
			"model":      "mock-claude",
			"max_tokens": 64,
			"system":     "You are a personal assistant running inside OpenClaw. Match level.",
			"messages": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		})
		resp := e.postMessages(t, body, map[string]string{
			"x-api-key":  token,
			"User-Agent": "OpenAI/JS 7.68.0",
		})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)

		got := usageAgentsInOrder(t, e)
		want := []string{"openclaw"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("usage agents = %v, want %v", got, want)
		}
	})

	t.Run("responses", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		pm := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

		body := marshalBody(t, map[string]any{
			"model":        "mock-a",
			"instructions": "You are Hermes Agent, built by Nous Research. Be direct.",
			"input":        "hi",
		})
		resp := e.postResponses(t, token, body)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)

		got := usageAgentsInOrder(t, e)
		want := []string{"hermes"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("usage agents = %v, want %v", got, want)
		}
	})
}

func TestIdentifyBeforeAgentContextReplace(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	pm := mustCreateProviderModel(t, e.store, newProviderModel("mock-a", e.upstream.URL))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

	eng := attachAgentContextEngine(t, e)
	createAgentContextPolicy(t, e, eng, "openclaw", `{"prompt":{"system":{"mode":"replace","text":"REPLACED_BY_POLICY"}}}`)

	body := marshalBody(t, map[string]any{
		"model": "mock-a",
		"messages": []any{
			map[string]any{"role": "system", "content": "You are a personal assistant running inside OpenClaw. Match level."},
			map[string]any{"role": "user", "content": "hi"},
		},
	})
	for i := 0; i < 2; i++ {
		resp := e.postChat(t, token, body, map[string]string{"User-Agent": "OpenAI/JS 7.68.0"})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
	}

	got := usageAgentsInOrder(t, e)
	want := []string{"openclaw", "openclaw"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage agents = %v, want %v", got, want)
	}
	upstreamBody := marshalBody(t, e.rec.Body())
	if !strings.Contains(upstreamBody, "REPLACED_BY_POLICY") {
		t.Fatalf("upstream body = %s, want replaced system prompt", upstreamBody)
	}
	if strings.Contains(upstreamBody, "running inside OpenClaw") {
		t.Fatalf("upstream body = %s, should not contain original OpenClaw prompt", upstreamBody)
	}
}

func TestIdentifyCustomHeaderOnNonChatRoute(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, embeddingUpstreamReply))
	m := newProviderModel("up-embed", e.upstream.URL+"/v1")
	m.Protocols = []string{model.ModelTypeEmbeddings}
	m.BillingMode = model.BillingModeInputOnly
	pm := mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

	if _, err := e.store.UpdateSettings(context.Background(), map[string]any{
		"agent_identify_rules": `[{"source":"header","header":"X-My-Agent","pattern":"^(FancyBot)$"},{"source":"header","header":"User-Agent","pattern":"(?i)^(codex)"}]`,
	}); err != nil {
		t.Fatalf("update identify rules: %v", err)
	}
	if err := e.agentUA.Reload(context.Background()); err != nil {
		t.Fatalf("reload identify rules: %v", err)
	}

	for _, tc := range []struct {
		headers map[string]string
	}{
		{headers: map[string]string{"X-My-Agent": "FancyBot", "User-Agent": "codex_cli_rs/1.0"}},
		{headers: map[string]string{"User-Agent": "codex_cli_rs/1.0"}},
	} {
		req, err := http.NewRequest(http.MethodPost, e.server.URL+"/v1/embeddings", strings.NewReader(`{"model":"up-embed","input":"hi"}`))
		if err != nil {
			t.Fatalf("build embeddings request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range tc.headers {
			req.Header.Set(k, v)
		}
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatalf("do embeddings request: %v", err)
		}
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
	}

	got := usageAgentsInOrder(t, e)
	want := []string{"fancybot", "codex"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("usage agents = %v, want %v", got, want)
	}
}
