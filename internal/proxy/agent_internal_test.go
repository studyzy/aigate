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
	"testing"

	"aigate/internal/agentua"
)

func TestAgentContext(t *testing.T) {
	if got := agentFromContext(context.Background()); got != "" {
		t.Fatalf("agentFromContext(background) = %q, want empty", got)
	}
	ctx := withAgent(context.Background(), "codex")
	if got := agentFromContext(ctx); got != "codex" {
		t.Fatalf("agentFromContext(withAgent(codex)) = %q, want codex", got)
	}
}

func TestWithRequestAgent(t *testing.T) {
	ua := "dsh/1.0"
	cases := []struct {
		name string
		ua   string
		want string
	}{
		{name: "dsh", ua: ua, want: agentua.Parse(ua)},
		{name: "unknown", ua: "codex_cli_rs/0.55.0 (Linux; x86_64)", want: agentua.Parse("codex_cli_rs/0.55.0 (Linux; x86_64)")},
		{name: "empty", ua: "", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			h := withRequestAgent(func(w http.ResponseWriter, r *http.Request) {
				got = agentFromContext(r.Context())
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req.Header.Set("User-Agent", tc.ua)
			h(httptest.NewRecorder(), req)
			if got != tc.want {
				t.Fatalf("agentFromContext = %q, want %q", got, tc.want)
			}
		})
	}
}
