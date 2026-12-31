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

	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
)

func TestProtocolFamily(t *testing.T) {
	cases := map[string]string{
		protocol.TypeOpenAICompletions:     "chat",
		protocol.TypeAnthropicMessages:     "chat",
		protocol.TypeGeminiGenerateContent: "chat",
		protocol.TypeOpenAIDecisions:       "decision",
		protocol.TypeSystemOne:             "decision",
		protocol.TypeOpenAIEmbeddings:      "embedding",
		protocol.TypeOpenAIImages:          "image",
		protocol.TypeCohereRerank:          "rerank",
		protocol.TypeCustomPassthrough:     "passthrough",
		"":                                 "chat",
		"unknown-protocol":                 "chat",
	}
	for mt, want := range cases {
		if got := provider.ProtocolFamily(mt); got != want {
			t.Errorf("ProtocolFamily(%q) = %q, want %q", mt, got, want)
		}
	}
	if provider.FamilyImage != "image" {
		t.Fatalf("FamilyImage = %q, want image", provider.FamilyImage)
	}
	if protocol.TypeCustomPassthrough != "custom-passthrough" {
		t.Fatalf("TypeCustomPassthrough = %q, want custom-passthrough", protocol.TypeCustomPassthrough)
	}
	if provider.FamilyPassthrough != "passthrough" {
		t.Fatalf("FamilyPassthrough = %q, want passthrough", provider.FamilyPassthrough)
	}
	if !provider.IsEmbeddingModelType(protocol.TypeOpenAIEmbeddings) {
		t.Fatal("IsEmbeddingModelType(openai-embeddings) = false")
	}
	if provider.IsEmbeddingModelType(protocol.TypeOpenAICompletions) {
		t.Fatal("IsEmbeddingModelType(openai-completions) = true")
	}
	if !provider.IsImageModelType(protocol.TypeOpenAIImages) {
		t.Fatal("IsImageModelType(openai-images) = false")
	}
	if provider.IsImageModelType(protocol.TypeOpenAICompletions) {
		t.Fatal("IsImageModelType(openai-completions) = true")
	}
	if !provider.IsRerankModelType(protocol.TypeCohereRerank) {
		t.Fatal("IsRerankModelType(cohere-rerank) = false")
	}
	if provider.IsRerankModelType(protocol.TypeOpenAICompletions) {
		t.Fatal("IsRerankModelType(openai-completions) = true")
	}
}

func TestHasProtocolFamily(t *testing.T) {
	chat := []string{protocol.TypeOpenAICompletions, protocol.TypeOpenAIResponses}
	if !provider.HasProtocolFamily(chat, provider.FamilyChat) {
		t.Fatal("HasProtocolFamily(chat protocols, chat) = false")
	}
	if provider.HasProtocolFamily(chat, provider.FamilyEmbedding) {
		t.Fatal("HasProtocolFamily(chat protocols, embedding) = true")
	}

	embedding := []string{protocol.TypeOpenAIEmbeddings}
	if provider.HasProtocolFamily(embedding, provider.FamilyChat) {
		t.Fatal("HasProtocolFamily(embedding protocol, chat) = true")
	}
	if !provider.HasProtocolFamily(embedding, provider.FamilyEmbedding) {
		t.Fatal("HasProtocolFamily(embedding protocol, embedding) = false")
	}

	if provider.HasProtocolFamily(nil, provider.FamilyChat) {
		t.Fatal("HasProtocolFamily(nil, chat) = true")
	}
}

func TestModeForProtocol(t *testing.T) {
	cases := map[string]string{
		protocol.TypeOpenAICompletions:     "chat",
		protocol.TypeAnthropicMessages:     "chat",
		protocol.TypeOpenAIResponses:       "chat",
		protocol.TypeGeminiGenerateContent: "chat",
		protocol.TypeOpenAIDecisions:       "decisions",
		protocol.TypeSystemOne:             "decisions",
		protocol.TypeOpenAIEmbeddings:      "embedding",
		protocol.TypeOpenAIImages:          "image",
		protocol.TypeCohereRerank:          "rerank",
		protocol.TypeCustomPassthrough:     "passthrough",
		"":                                 "chat",
		"unknown-protocol":                 "chat",
	}
	for mt, want := range cases {
		if got := provider.ModeForProtocol(mt); got != want {
			t.Errorf("ModeForProtocol(%q) = %q, want %q", mt, got, want)
		}
	}
}

func TestModeForProtocols(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want string
	}{
		{"empty", nil, "chat"},
		{"chat only", []string{protocol.TypeOpenAICompletions}, "chat"},
		{"decision wins over chat", []string{protocol.TypeOpenAICompletions, protocol.TypeSystemOne}, "decisions"},
		{"decision wins over chat (reversed)", []string{protocol.TypeSystemOne, protocol.TypeOpenAICompletions}, "decisions"},
		{"embedding wins over decision", []string{protocol.TypeOpenAIDecisions, protocol.TypeOpenAIEmbeddings}, "embedding"},
		{"embedding wins over decision (reversed)", []string{protocol.TypeOpenAIEmbeddings, protocol.TypeOpenAIDecisions}, "embedding"},
		{"image wins over embedding", []string{protocol.TypeOpenAIEmbeddings, protocol.TypeOpenAIImages}, "image"},
		{"image wins over embedding (reversed)", []string{protocol.TypeOpenAIImages, protocol.TypeOpenAIEmbeddings}, "image"},
		{"image wins over rerank", []string{protocol.TypeCohereRerank, protocol.TypeOpenAIImages}, "image"},
		{"image wins over rerank (reversed)", []string{protocol.TypeOpenAIImages, protocol.TypeCohereRerank}, "image"},
		{"embedding wins over rerank", []string{protocol.TypeCohereRerank, protocol.TypeOpenAIEmbeddings}, "embedding"},
		{"embedding wins over rerank (reversed)", []string{protocol.TypeOpenAIEmbeddings, protocol.TypeCohereRerank}, "embedding"},
		{"rerank wins over decision", []string{protocol.TypeOpenAIDecisions, protocol.TypeCohereRerank}, "rerank"},
		{"rerank wins over decision (reversed)", []string{protocol.TypeCohereRerank, protocol.TypeOpenAIDecisions}, "rerank"},
		{"rerank wins over chat", []string{protocol.TypeOpenAICompletions, protocol.TypeCohereRerank}, "rerank"},
		{"rerank wins over chat (reversed)", []string{protocol.TypeCohereRerank, protocol.TypeOpenAICompletions}, "rerank"},
		{"image wins over decision and chat", []string{protocol.TypeOpenAICompletions, protocol.TypeSystemOne, protocol.TypeOpenAIImages}, "image"},
		{"rerank only", []string{protocol.TypeCohereRerank}, "rerank"},
		{"passthrough only", []string{protocol.TypeCustomPassthrough}, "passthrough"},
		{"passthrough wins over chat", []string{protocol.TypeOpenAICompletions, protocol.TypeCustomPassthrough}, "passthrough"},
		{"passthrough wins over chat (reversed)", []string{protocol.TypeCustomPassthrough, protocol.TypeOpenAICompletions}, "passthrough"},
		{"image wins over passthrough", []string{protocol.TypeCustomPassthrough, protocol.TypeOpenAIImages}, "image"},
		{"realtime wins over passthrough", []string{protocol.TypeCustomPassthrough, protocol.TypeOpenAIRealtime}, "realtime"},
		{"unknown", []string{"unknown-protocol"}, "chat"},
	}
	for _, c := range cases {
		if got := provider.ModeForProtocols(c.in); got != c.want {
			t.Errorf("ModeForProtocols(%s) = %q, want %q", c.name, got, c.want)
		}
	}
	if provider.ModePassthrough != "passthrough" {
		t.Fatalf("ModePassthrough = %q, want passthrough", provider.ModePassthrough)
	}
}

// TestProtocolFamily_Realtime 钉住两个实时协议归入 realtime 族，且未知/空串仍按 chat 兜底。
func TestProtocolFamily_Realtime(t *testing.T) {
	if provider.FamilyRealtime != "realtime" {
		t.Fatalf("FamilyRealtime = %q, want realtime", provider.FamilyRealtime)
	}
	if provider.ModeRealtime != "realtime" {
		t.Fatalf("ModeRealtime = %q, want realtime", provider.ModeRealtime)
	}
	for _, mt := range []string{protocol.TypeOpenAIRealtime, protocol.TypeGeminiLive} {
		if got := provider.ProtocolFamily(mt); got != provider.FamilyRealtime {
			t.Errorf("ProtocolFamily(%q) = %q, want %q", mt, got, provider.FamilyRealtime)
		}
		if got := provider.ModeForProtocol(mt); got != provider.ModeRealtime {
			t.Errorf("ModeForProtocol(%q) = %q, want %q", mt, got, provider.ModeRealtime)
		}
		if !provider.HasProtocolFamily([]string{mt}, provider.FamilyRealtime) {
			t.Errorf("HasProtocolFamily([%q], realtime) = false", mt)
		}
	}
	for _, mt := range []string{"", "unknown-protocol"} {
		if got := provider.ProtocolFamily(mt); got != provider.FamilyChat {
			t.Errorf("ProtocolFamily(%q) = %q, want %q", mt, got, provider.FamilyChat)
		}
		if got := provider.ModeForProtocol(mt); got != provider.ModeChat {
			t.Errorf("ModeForProtocol(%q) = %q, want %q", mt, got, provider.ModeChat)
		}
	}
}

// TestModeForProtocols_Realtime 钉住 realtime 在写死优先级中的位置：
// image > embedding > rerank > decisions > realtime > chat，且与协议列表顺序无关。
func TestModeForProtocols_Realtime(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want string
	}{
		{"openai realtime only", []string{protocol.TypeOpenAIRealtime}, provider.ModeRealtime},
		{"gemini live only", []string{protocol.TypeGeminiLive}, provider.ModeRealtime},
		{"both realtime protocols", []string{protocol.TypeGeminiLive, protocol.TypeOpenAIRealtime}, provider.ModeRealtime},
		{"realtime wins over chat", []string{"openai-completions", protocol.TypeOpenAIRealtime}, provider.ModeRealtime},
		{"realtime wins over chat (reversed)", []string{protocol.TypeGeminiLive, "openai-completions"}, provider.ModeRealtime},
		{"decisions wins over realtime", []string{"openai-decisions", protocol.TypeOpenAIRealtime}, provider.ModeDecisions},
		{"decisions wins over realtime (reversed)", []string{protocol.TypeGeminiLive, "systemone"}, provider.ModeDecisions},
		{"rerank wins over realtime", []string{"cohere-rerank", protocol.TypeGeminiLive}, provider.ModeRerank},
		{"embedding wins over realtime", []string{protocol.TypeOpenAIRealtime, "openai-embeddings"}, provider.ModeEmbedding},
		{"image wins over realtime", []string{"openai-images", protocol.TypeOpenAIRealtime}, provider.ModeImage},
		{"realtime with unknown protocol", []string{"unknown-protocol", protocol.TypeGeminiLive}, provider.ModeRealtime},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := provider.ModeForProtocols(c.in); got != c.want {
				t.Fatalf("ModeForProtocols(%v) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}
