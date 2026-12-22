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
	"testing"

	"aigate/internal/protocol"
	"aigate/internal/provider"
)

// TestChatEndpoint 验证三种对话协议的端点拼接：先去掉尾 / 与末尾 /v1 段，
// 再按协议补上 /v1/<path>，避免上游多配或少配 /v1 时拼出重复或缺失的路径。
func TestChatEndpoint(t *testing.T) {
	bases := []struct {
		name     string
		raw      string
		wantBase string
	}{
		{name: "bare", raw: "https://api.example.com", wantBase: "https://api.example.com"},
		{name: "trailing slash", raw: "https://api.example.com/", wantBase: "https://api.example.com"},
		{name: "with v1", raw: "https://api.example.com/v1", wantBase: "https://api.example.com"},
		{name: "with v1 and trailing slash", raw: "https://api.example.com/v1/", wantBase: "https://api.example.com"},
		{name: "nested prefix with v1", raw: "https://api.example.com/openai/v1", wantBase: "https://api.example.com/openai"},
	}
	protos := []struct {
		name     string
		protocol string
		path     string
	}{
		{name: "openai-completions", protocol: protocol.TypeOpenAICompletions, path: "/v1/chat/completions"},
		{name: "openai-responses", protocol: protocol.TypeOpenAIResponses, path: "/v1/responses"},
		{name: "anthropic-messages", protocol: protocol.TypeAnthropicMessages, path: "/v1/messages"},
	}
	for _, b := range bases {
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
