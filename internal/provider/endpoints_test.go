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

package provider_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
)

// chatBaseCase 是对话协议共享的 base 归一用例：raw 归一后应得到 wantBase。
type chatBaseCase struct {
	name     string
	raw      string
	wantBase string
}

// chatEndpointBases 是 ChatEndpoint 与 BatchEndpoint 共用的 9 个 base 归一用例。
var chatEndpointBases = []chatBaseCase{
	{name: "bare host", raw: "https://api.example.com", wantBase: "https://api.example.com/v1"},
	{name: "trailing slash", raw: "https://api.example.com/", wantBase: "https://api.example.com/v1"},
	{name: "with v1", raw: "https://api.example.com/v1", wantBase: "https://api.example.com/v1"},
	{name: "with v1 and trailing slash", raw: "https://api.example.com/v1/", wantBase: "https://api.example.com/v1"},
	{name: "with v4", raw: "https://open.bigmodel.cn/api/paas/v4", wantBase: "https://open.bigmodel.cn/api/paas/v4"},
	{name: "with v4 and trailing slash", raw: "https://open.bigmodel.cn/api/paas/v4/", wantBase: "https://open.bigmodel.cn/api/paas/v4"},
	{name: "bare prefix", raw: "https://api.example.com/openai", wantBase: "https://api.example.com/openai/v1"},
	{name: "nested prefix with v1", raw: "https://api.example.com/openai/v1", wantBase: "https://api.example.com/openai/v1"},
	{name: "host named v1", raw: "https://v1", wantBase: "https://v1/v1"},
}

// TestChatEndpoint 验证三种对话协议的端点拼接：去掉尾 /；路径以版本段 /v<数字>
// 结尾时直接追加协议尾路径，否则补 /v1 再追加，避免拼出重复或缺失的版本段。
func TestChatEndpoint(t *testing.T) {
	protos := []struct {
		name     string
		protocol string
		path     string
	}{
		{name: "openai-completions", protocol: protocol.TypeOpenAICompletions, path: "/chat/completions"},
		{name: "openai-responses", protocol: protocol.TypeOpenAIResponses, path: "/responses"},
		{name: "anthropic-messages", protocol: protocol.TypeAnthropicMessages, path: "/messages"},
	}
	for _, b := range chatEndpointBases {
		for _, p := range protos {
			t.Run(b.name+"_"+p.name, func(t *testing.T) {
				got := provider.ChatEndpoint(b.raw, p.protocol)
				want := b.wantBase + p.path
				if got != want {
					t.Fatalf("ChatEndpoint(%q, %q) = %q, want %q", b.raw, p.protocol, got, want)
				}
			})
		}
	}
}

func TestChatEndpoint_UnknownProtocol(t *testing.T) {
	if got := provider.ChatEndpoint("https://api.example.com/v1", protocol.TypeOpenAIEmbeddings); got != "" {
		t.Fatalf("unknown protocol endpoint = %q, want empty", got)
	}
	if got := provider.ChatEndpoint("https://api.example.com/v1", ""); got != "" {
		t.Fatalf("empty protocol endpoint = %q, want empty", got)
	}
}

// TestBatchEndpoint 验证批次端点与对话端点共用版本段归一：
// 归一 base 后追加 /batches；/v1beta 不是 /v<数字> 版本段，需补 /v1。
func TestBatchEndpoint(t *testing.T) {
	cases := append([]chatBaseCase{}, chatEndpointBases...)
	cases = append(cases, chatBaseCase{
		name:     "v1beta is not a version segment",
		raw:      "https://api.example.com/v1beta",
		wantBase: "https://api.example.com/v1beta/v1",
	})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := provider.BatchEndpoint(c.raw)
			want := c.wantBase + "/batches"
			if got != want {
				t.Fatalf("BatchEndpoint(%q) = %q, want %q", c.raw, got, want)
			}
		})
	}
}

// assertRealtimeEndpointURLs 校验 wsURL 与 validateURL 形态一致：
// 前者为 ws/wss，后者为同主机、同路径、同 query 的 http/https 形态，
// 且都不含 userinfo / fragment（凭据不得进入 URL）。
func assertRealtimeEndpointURLs(t *testing.T, wsURL, validateURL string) {
	t.Helper()
	ws, err := url.Parse(wsURL)
	if err != nil {
		t.Fatalf("parse wsURL %q: %v", wsURL, err)
	}
	validate, err := url.Parse(validateURL)
	if err != nil {
		t.Fatalf("parse validateURL %q: %v", validateURL, err)
	}
	switch ws.Scheme {
	case "ws", "wss":
	default:
		t.Fatalf("wsURL scheme = %q, want ws/wss", ws.Scheme)
	}
	switch validate.Scheme {
	case "http", "https":
	default:
		t.Fatalf("validateURL scheme = %q, want http/https", validate.Scheme)
	}
	if ws.User != nil || validate.User != nil {
		t.Fatalf("URLs must not carry userinfo: %q / %q", wsURL, validateURL)
	}
	if ws.Fragment != "" || validate.Fragment != "" {
		t.Fatalf("URLs must not carry fragments: %q / %q", wsURL, validateURL)
	}
	if ws.Host != validate.Host || ws.Path != validate.Path || ws.RawQuery != validate.RawQuery {
		t.Fatalf("wsURL and validateURL differ beyond scheme: %q / %q", wsURL, validateURL)
	}
}

func TestRealtimeEndpoint_OpenAIBases(t *testing.T) {
	const modelID = "gpt-realtime"
	cases := []struct {
		name    string
		base    string
		wantWS  string
		wantVal string
	}{
		{
			name:    "bare host",
			base:    "https://api.example.com",
			wantWS:  "wss://api.example.com/v1/realtime?model=gpt-realtime",
			wantVal: "https://api.example.com/v1/realtime?model=gpt-realtime",
		},
		{
			name:    "with v1",
			base:    "https://api.example.com/v1",
			wantWS:  "wss://api.example.com/v1/realtime?model=gpt-realtime",
			wantVal: "https://api.example.com/v1/realtime?model=gpt-realtime",
		},
		{
			name:    "with v1 and trailing slash",
			base:    "https://api.example.com/v1/",
			wantWS:  "wss://api.example.com/v1/realtime?model=gpt-realtime",
			wantVal: "https://api.example.com/v1/realtime?model=gpt-realtime",
		},
		{
			name:    "with v2 preserved",
			base:    "https://api.example.com/v2",
			wantWS:  "wss://api.example.com/v2/realtime?model=gpt-realtime",
			wantVal: "https://api.example.com/v2/realtime?model=gpt-realtime",
		},
		{
			name:    "ws input",
			base:    "ws://api.example.com/v1",
			wantWS:  "ws://api.example.com/v1/realtime?model=gpt-realtime",
			wantVal: "http://api.example.com/v1/realtime?model=gpt-realtime",
		},
		{
			name:    "wss input",
			base:    "wss://api.example.com",
			wantWS:  "wss://api.example.com/v1/realtime?model=gpt-realtime",
			wantVal: "https://api.example.com/v1/realtime?model=gpt-realtime",
		},
		{
			name:    "path prefix",
			base:    "https://api.example.com/openai",
			wantWS:  "wss://api.example.com/openai/v1/realtime?model=gpt-realtime",
			wantVal: "https://api.example.com/openai/v1/realtime?model=gpt-realtime",
		},
		{
			name:    "path prefix with v1",
			base:    "https://api.example.com/openai/v1",
			wantWS:  "wss://api.example.com/openai/v1/realtime?model=gpt-realtime",
			wantVal: "https://api.example.com/openai/v1/realtime?model=gpt-realtime",
		},
		{
			name:    "base with own query",
			base:    "https://api.example.com/v1?mode=legacy",
			wantWS:  "wss://api.example.com/v1/realtime?model=gpt-realtime",
			wantVal: "https://api.example.com/v1/realtime?model=gpt-realtime",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wsURL, validateURL, err := provider.RealtimeEndpoint(c.base, protocol.TypeOpenAIRealtime, modelID)
			if err != nil {
				t.Fatalf("RealtimeEndpoint(%q): %v", c.base, err)
			}
			if wsURL != c.wantWS {
				t.Errorf("wsURL = %q, want %q", wsURL, c.wantWS)
			}
			if validateURL != c.wantVal {
				t.Errorf("validateURL = %q, want %q", validateURL, c.wantVal)
			}
			assertRealtimeEndpointURLs(t, wsURL, validateURL)
			if got := mustRealtimeQueryModel(t, wsURL); got != modelID {
				t.Errorf("wsURL model query = %q, want %q", got, modelID)
			}
		})
	}
}

func TestRealtimeEndpoint_GeminiBases(t *testing.T) {
	const tail = "/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"
	cases := []struct {
		name    string
		base    string
		wantWS  string
		wantVal string
	}{
		{
			name:    "bare host",
			base:    "https://generativelanguage.googleapis.com",
			wantWS:  "wss://generativelanguage.googleapis.com" + tail,
			wantVal: "https://generativelanguage.googleapis.com" + tail,
		},
		{
			name:    "with v1beta",
			base:    "https://generativelanguage.googleapis.com/v1beta",
			wantWS:  "wss://generativelanguage.googleapis.com" + tail,
			wantVal: "https://generativelanguage.googleapis.com" + tail,
		},
		{
			name:    "with v1beta and trailing slash",
			base:    "https://generativelanguage.googleapis.com/v1beta/",
			wantWS:  "wss://generativelanguage.googleapis.com" + tail,
			wantVal: "https://generativelanguage.googleapis.com" + tail,
		},
		{
			name:    "trailing slash only",
			base:    "https://api.example.com/",
			wantWS:  "wss://api.example.com" + tail,
			wantVal: "https://api.example.com" + tail,
		},
		{
			name:    "path prefix preserved",
			base:    "https://api.example.com/gemini/v1beta",
			wantWS:  "wss://api.example.com/gemini" + tail,
			wantVal: "https://api.example.com/gemini" + tail,
		},
		{
			name:    "wss input with own query",
			base:    "wss://api.example.com/gemini?alt=sse",
			wantWS:  "wss://api.example.com/gemini" + tail,
			wantVal: "https://api.example.com/gemini" + tail,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wsURL, validateURL, err := provider.RealtimeEndpoint(c.base, protocol.TypeGeminiLive, "models/gemini-live")
			if err != nil {
				t.Fatalf("RealtimeEndpoint(%q): %v", c.base, err)
			}
			if wsURL != c.wantWS {
				t.Errorf("wsURL = %q, want %q", wsURL, c.wantWS)
			}
			if validateURL != c.wantVal {
				t.Errorf("validateURL = %q, want %q", validateURL, c.wantVal)
			}
			assertRealtimeEndpointURLs(t, wsURL, validateURL)
		})
	}
}

func TestRealtimeEndpoint_NoSecretInURL(t *testing.T) {
	cases := []struct {
		protocol string
		base     string
	}{
		{"openai-realtime", "https://user:upstream-secret@api.example.com/v1?key=leaked-key&token=leaked-token#frag"},
		{"gemini-live", "https://user:upstream-secret@api.example.com/v1beta?key=leaked-key&token=leaked-token#frag"},
	}
	for _, c := range cases {
		t.Run(c.protocol, func(t *testing.T) {
			wsURL, validateURL, err := provider.RealtimeEndpoint(c.base, c.protocol, "model with/slash &space")
			if err != nil {
				t.Fatalf("RealtimeEndpoint(%q): %v", c.base, err)
			}
			assertRealtimeEndpointURLs(t, wsURL, validateURL)
			for _, raw := range []string{wsURL, validateURL} {
				for _, secret := range []string{"leaked-key", "leaked-token", "upstream-secret", "user@", "#frag"} {
					if strings.Contains(raw, secret) {
						t.Errorf("%q contains %q", raw, secret)
					}
				}
				parsed, err := url.Parse(raw)
				if err != nil {
					t.Fatalf("parse %q: %v", raw, err)
				}
				if parsed.User != nil || parsed.Fragment != "" {
					t.Errorf("%q carries userinfo or fragment", raw)
				}
				if len(parsed.Query()) > 1 {
					t.Errorf("%q carries unexpected query %v", raw, parsed.Query())
				}
			}
			if c.protocol == "openai-realtime" {
				if got := mustRealtimeQueryModel(t, wsURL); got != "model with/slash &space" {
					t.Errorf("model query = %q, want escaped model id", got)
				}
			}
		})
	}
}

func TestRealtimeEndpoint_InvalidInput(t *testing.T) {
	cases := []struct {
		name     string
		base     string
		protocol string
	}{
		{"unknown protocol", "https://api.example.com/v1", "openai-embeddings"},
		{"empty protocol", "https://api.example.com/v1", ""},
		{"empty base", "", "openai-realtime"},
		{"no scheme", "api.example.com/v1", "gemini-live"},
		{"unsupported scheme", "ftp://api.example.com/v1", "openai-realtime"},
		{"empty host", "https:///v1", "gemini-live"},
		{"malformed url", "https://%zz", "openai-realtime"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wsURL, validateURL, err := provider.RealtimeEndpoint(c.base, c.protocol, "m")
			if err == nil {
				t.Fatalf("RealtimeEndpoint(%q, %q) = %q / %q, want error", c.base, c.protocol, wsURL, validateURL)
			}
			if wsURL != "" || validateURL != "" {
				t.Fatalf("error case must not return URLs: %q / %q", wsURL, validateURL)
			}
		})
	}
}

func mustRealtimeQueryModel(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u.Query().Get("model")
}
