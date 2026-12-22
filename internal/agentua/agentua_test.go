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

package agentua_test

import (
	"strings"
	"testing"

	"aigate/internal/agentua"
)

func TestParse(t *testing.T) {
	cases := []struct {
		name string
		ua   string
		want string
	}{
		{name: "codex_cli_rs", ua: "codex_cli_rs/0.55.0 (Ubuntu 24.04; x86_64) codex_cli_rs", want: "codex"},
		{name: "codex-tui", ua: "codex-tui/0.55.0 (Linux; x86_64)", want: "codex"},
		{name: "Codex_CLI", ua: "Codex_CLI/1.0", want: "codex"},
		{name: "deepseek-harness", ua: "deepseek-harness/0.9.1 (+https://github.com/deepseek-ai/deepseek-harness) dsh-profile/web", want: "dsh"},
		{name: "dsh", ua: "dsh/1.0", want: "dsh"},
		{name: "cursor", ua: "cursor/0.42", want: "cursor"},
		{name: "curl", ua: "curl/8.5.0", want: "curl"},
		{name: "go-http-client", ua: "Go-http-client/1.1", want: "go-http-client"},
		{name: "openai", ua: "OpenAI/1.2", want: "openai"},
		{name: "bad product", ua: "bad product/1.0", want: "bad"},
		{name: "drop invalid token chars", ua: "foo@bar/1", want: "foobar"},
		{name: "truncate to 64 bytes", ua: strings.Repeat("a", 80) + "/1", want: strings.Repeat("a", 64)},
		{name: "empty", ua: "", want: ""},
		{name: "spaces only", ua: "   ", want: ""},
		{name: "no product", ua: "/1.0", want: ""},
		{name: "comment only", ua: "(X11)", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentua.Parse(tc.ua); got != tc.want {
				t.Errorf("Parse(%q) = %q, want %q", tc.ua, got, tc.want)
			}
		})
	}
}
