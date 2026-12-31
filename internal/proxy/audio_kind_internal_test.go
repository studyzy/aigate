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

// 白盒单测：语音合成/转写入口 kind 的协议族隔离与候选推断。

import (
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
)

// audioPool 返回含 speech、transcription 与 chat 三候选的混合池。
func audioPool() []model.Candidate {
	return []model.Candidate{
		{ProviderModelID: 1, ModelID: "speech", Protocols: []string{protocol.TypeOpenAISpeech}},
		{ProviderModelID: 2, ModelID: "transcriptions", Protocols: []string{protocol.TypeOpenAITranscriptions}},
		{ProviderModelID: 3, ModelID: "chat", Protocols: []string{model.ModelTypeOpenAI}},
	}
}

func audioPoolIDs(pool []model.Candidate) []uint {
	ids := make([]uint, 0, len(pool))
	for _, c := range pool {
		ids = append(ids, c.ProviderModelID)
	}
	return ids
}

// TestAudioKindIsolation 钉住语音合成/转写入口 kind 与 chat 互斥：
// KindSpeech 只保留 openai-speech，KindTranscription 只保留 openai-transcriptions，
// KindChat 排除两者；预览推断与 realtime 判定同口径。
func TestAudioKindIsolation(t *testing.T) {
	t.Parallel()

	pool := audioPool()
	wantIDs := map[IngressKind][]uint{
		KindSpeech:        {1},
		KindTranscription: {2},
		KindChat:          {3},
	}
	for kind, want := range wantIDs {
		got := audioPoolIDs(candidatesForKind(pool, kind))
		if len(got) != len(want) {
			t.Fatalf("candidatesForKind(kind=%v) = %v, want %v", kind, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("candidatesForKind(kind=%v) = %v, want %v", kind, got, want)
			}
		}
	}

	matches := []struct {
		name      string
		protocols []string
		kind      IngressKind
		want      bool
	}{
		{"speech keeps openai-speech", []string{protocol.TypeOpenAISpeech}, KindSpeech, true},
		{"speech rejects openai-transcriptions", []string{protocol.TypeOpenAITranscriptions}, KindSpeech, false},
		{"speech rejects chat", []string{model.ModelTypeOpenAI}, KindSpeech, false},
		{"transcription keeps openai-transcriptions", []string{protocol.TypeOpenAITranscriptions}, KindTranscription, true},
		{"transcription rejects openai-speech", []string{protocol.TypeOpenAISpeech}, KindTranscription, false},
		{"transcription rejects chat", []string{model.ModelTypeOpenAI}, KindTranscription, false},
		{"chat rejects openai-speech", []string{protocol.TypeOpenAISpeech}, KindChat, false},
		{"chat rejects openai-transcriptions", []string{protocol.TypeOpenAITranscriptions}, KindChat, false},
	}
	for _, tc := range matches {
		t.Run(tc.name, func(t *testing.T) {
			if got := protocolMatchesKind(tc.protocols, tc.kind); got != tc.want {
				t.Fatalf("protocolMatchesKind(%v, %v) = %v, want %v", tc.protocols, tc.kind, got, tc.want)
			}
		})
	}

	inferred := []struct {
		name      string
		protocols []string
		want      IngressKind
	}{
		{"openai-speech", []string{protocol.TypeOpenAISpeech}, KindSpeech},
		{"openai-transcriptions", []string{protocol.TypeOpenAITranscriptions}, KindTranscription},
		{"mixed speech and transcription", []string{protocol.TypeOpenAISpeech, protocol.TypeOpenAITranscriptions}, KindChat},
		{"speech and chat", []string{protocol.TypeOpenAISpeech, model.ModelTypeOpenAI}, KindChat},
	}
	for _, tc := range inferred {
		t.Run("ingressKindForProtocols/"+tc.name, func(t *testing.T) {
			if got := ingressKindForProtocols(tc.protocols); got != tc.want {
				t.Fatalf("ingressKindForProtocols(%v) = %v, want %v", tc.protocols, got, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		protocols []string
		want      IngressKind
	}{
		{[]string{protocol.TypeOpenAISpeech}, KindSpeech},
		{[]string{protocol.TypeOpenAITranscriptions}, KindTranscription},
	} {
		single := []model.Candidate{{ProviderModelID: 9, Protocols: tc.protocols}}
		if got := candidatesKind(single); got != tc.want {
			t.Fatalf("candidatesKind(%v) = %v, want %v", tc.protocols, got, tc.want)
		}
	}
	if got := candidatesKind(pool); got != KindChat {
		t.Fatalf("candidatesKind(mixed pool) = %v, want KindChat", got)
	}

	if isRealtimeKind(KindSpeech) {
		t.Fatal("isRealtimeKind(KindSpeech) = true, want false")
	}
	if isRealtimeKind(KindTranscription) {
		t.Fatal("isRealtimeKind(KindTranscription) = true, want false")
	}
}
