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

package proxy

// 本文件以白盒方式钉住 Agent context 辅助函数与请求入口中间件：
// 写入后可读、未挂载为空串、中间件按 User-Agent 归一化注入。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

func TestAgentContext(t *testing.T) {
	t.Parallel()

	if got := agentFromContext(context.Background()); got != "" {
		t.Fatalf("agentFromContext(background) = %q, want empty", got)
	}
	ctx := withAgent(context.Background(), "codex")
	if got := agentFromContext(ctx); got != "codex" {
		t.Fatalf("agentFromContext(withAgent(codex)) = %q, want codex", got)
	}
}

func TestWithRequestAgent(t *testing.T) {
	t.Parallel()

	// 未装配引擎时 Agent 恒为空串。
	h := &Handler{}
	var got string
	handle := h.withRequestAgent(func(w http.ResponseWriter, r *http.Request) {
		got = agentFromContext(r.Context())
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("User-Agent", "codex_cli_rs/1.0")
	handle(httptest.NewRecorder(), req)
	if got != "" {
		t.Fatalf("agentFromContext without engine = %q, want empty", got)
	}

	// 装配引擎后按默认规则归一化。
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "agent-ua.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	eng := agentua.NewEngine(store)
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("start agent ua engine: %v", err)
	}
	t.Cleanup(eng.Stop)
	h.agentUA = eng

	cases := []struct {
		name string
		ua   string
		want string
	}{
		{name: "dsh", ua: "dsh/1.0", want: "dsh"},
		{name: "codex", ua: "codex_cli_rs/1.0", want: "codex"},
		{name: "empty", ua: "", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			handle := h.withRequestAgent(func(w http.ResponseWriter, r *http.Request) {
				got = agentFromContext(r.Context())
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req.Header.Set("User-Agent", tc.ua)
			handle(httptest.NewRecorder(), req)
			if got != tc.want {
				t.Fatalf("agentFromContext = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestWithRawUserAgent 钉住原始 User-Agent 的 context 辅助函数与请求入口中间件：
// 读写一致、未挂载返回空串；中间件同时挂载归一化 Agent 与去空白后的原始 UA。
func TestWithRawUserAgent(t *testing.T) {
	t.Parallel()

	if got := rawUserAgentFromContext(context.Background()); got != "" {
		t.Fatalf("rawUserAgentFromContext(background) = %q, want empty", got)
	}
	ctx := withRawUserAgent(context.Background(), " X/1 ")
	if got := rawUserAgentFromContext(ctx); got != " X/1 " {
		t.Fatalf("rawUserAgentFromContext(withRawUserAgent) = %q, want %q", got, " X/1 ")
	}

	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "raw-ua.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	eng := agentua.NewEngine(store)
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("start agent ua engine: %v", err)
	}
	t.Cleanup(eng.Stop)
	h := &Handler{agentUA: eng}

	cases := []struct {
		name string
		ua   string
	}{
		{name: "plain", ua: "Codex/1.0"},
		{name: "surrounding spaces", ua: "  Codex/1.0  "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotAgent, gotRaw string
			handle := h.withRequestAgent(func(w http.ResponseWriter, r *http.Request) {
				gotAgent = agentFromContext(r.Context())
				gotRaw = rawUserAgentFromContext(r.Context())
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req.Header.Set("User-Agent", tc.ua)
			handle(httptest.NewRecorder(), req)
			if gotAgent != "codex" {
				t.Fatalf("agentFromContext = %q, want codex", gotAgent)
			}
			if gotRaw != "Codex/1.0" {
				t.Fatalf("rawUserAgentFromContext = %q, want %q", gotRaw, "Codex/1.0")
			}
		})
	}
}

// TestWithRequestAgentCustomHeaderRule 验证非聊天入口共用的 withRequestAgent 预填：
// 自定义 header 规则写入 agent_identify_rules 后，中间件在不读取请求体的情况下完成识别，
// 且仍保留 turnRecorder 与原始 User-Agent。
func TestWithRequestAgentCustomHeaderRule(t *testing.T) {
	t.Parallel()

	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "custom-header-agent.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	eng := agentua.NewEngine(store)
	if err := eng.Start(context.Background()); err != nil {
		t.Fatalf("start agent ua engine: %v", err)
	}
	t.Cleanup(eng.Stop)
	if _, err := store.UpdateSettings(context.Background(), map[string]any{
		"agent_identify_rules": `[{"source":"header","header":"X-My-Agent","pattern":"^(FancyBot)$"}]`,
	}); err != nil {
		t.Fatalf("update identify rules: %v", err)
	}
	if err := eng.Reload(context.Background()); err != nil {
		t.Fatalf("reload rules: %v", err)
	}
	h := &Handler{agentUA: eng}

	var gotAgent, gotRaw string
	var hasRecorder bool
	handle := h.withRequestAgent(func(w http.ResponseWriter, r *http.Request) {
		gotAgent = agentFromContext(r.Context())
		gotRaw = rawUserAgentFromContext(r.Context())
		_, hasRecorder = r.Context().Value(turnHeaderKey{}).(*turnRecorder)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil)
	req.Header.Set("User-Agent", "Codex/1.0")
	req.Header.Set("X-My-Agent", "FancyBot")
	handle(httptest.NewRecorder(), req)
	if gotAgent != "fancybot" {
		t.Fatalf("agentFromContext with X-My-Agent = %q, want fancybot", gotAgent)
	}
	if gotRaw != "Codex/1.0" {
		t.Fatalf("rawUserAgentFromContext = %q, want Codex/1.0", gotRaw)
	}
	if !hasRecorder {
		t.Fatal("withRequestAgent should mount turnRecorder")
	}

	reqMiss := httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil)
	reqMiss.Header.Set("User-Agent", "Codex/1.0")
	handle(httptest.NewRecorder(), reqMiss)
	if gotAgent != "" {
		t.Fatalf("agentFromContext without custom header = %q, want empty", gotAgent)
	}
}
