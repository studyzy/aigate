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

// 本文件钉住自定义透传入口（KindCustom）的白盒口径：候选过滤只保留 custom 叶子候选、
// 不放行 down 候选；入口种类推断识别 passthrough 协议族；token 预占估值恒为零值。

import (
	"reflect"
	"testing"

	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
)

// TestCandidatesForKind_CustomOnly：自定义入口只保留 custom 叶子候选，down 候选不放行；
// 既有推理入口的 down 候选放行口径保持不变。
func TestCandidatesForKind_CustomOnly(t *testing.T) {
	t.Parallel()

	pool := []model.Candidate{
		{ProviderModelID: 1, ModelID: "chat-up", Protocols: []string{model.ModelTypeOpenAI}},
		{ProviderModelID: 2, ModelID: "embed-up", Protocols: []string{model.ModelTypeEmbeddings}},
		{ProviderModelID: 3, ModelID: "custom-up", Protocols: []string{protocol.TypeCustomPassthrough}},
		{ProviderModelID: 4, DownstreamID: 4, IsDownstream: true},
	}
	cases := []struct {
		name string
		kind IngressKind
		want []uint
	}{
		{"custom", KindCustom, []uint{3}},
		{"chat", KindChat, []uint{1, 4}},
		{"embedding", KindEmbedding, []uint{2, 4}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := candidateIDs(candidatesForKind(pool, tc.kind)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("candidatesForKind(kind=%v) ids = %v, want %v", tc.kind, got, tc.want)
			}
		})
	}
}

// TestProtocolMatchesKind_Custom：custom 入口按 passthrough 协议族筛选，其它族不匹配。
func TestProtocolMatchesKind_Custom(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		protocols []string
	}{
		{"custom leaf", []string{protocol.TypeCustomPassthrough}},
		{"chat leaf", []string{model.ModelTypeOpenAI}},
		{"embedding leaf", []string{model.ModelTypeEmbeddings}},
		{"mixed", []string{protocol.TypeCustomPassthrough, model.ModelTypeOpenAI}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := protocolMatchesKind(tc.protocols, KindCustom)
			want := provider.HasProtocolFamily(tc.protocols, provider.FamilyPassthrough)
			if got != want {
				t.Fatalf("protocolMatchesKind(%v, KindCustom) = %v, want %v", tc.protocols, got, want)
			}
		})
	}
	if !protocolMatchesKind([]string{protocol.TypeCustomPassthrough}, KindCustom) {
		t.Fatal("protocolMatchesKind([custom], KindCustom) = false, want true")
	}
	if protocolMatchesKind([]string{model.ModelTypeOpenAI}, KindCustom) {
		t.Fatal("protocolMatchesKind([chat], KindCustom) = true, want false")
	}
}

// TestIngressKindForProtocols_Custom：全为 passthrough 协议时推断为自定义入口；
// 混合族与空集维持 chat 回退。
func TestIngressKindForProtocols_Custom(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		protocols []string
		want      IngressKind
	}{
		{"custom only", []string{protocol.TypeCustomPassthrough}, KindCustom},
		{"custom repeated", []string{protocol.TypeCustomPassthrough, protocol.TypeCustomPassthrough}, KindCustom},
		{"custom plus chat", []string{protocol.TypeCustomPassthrough, model.ModelTypeOpenAI}, KindChat},
		{"empty", nil, KindChat},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ingressKindForProtocols(tc.protocols); got != tc.want {
				t.Fatalf("ingressKindForProtocols(%v) = %v, want %v", tc.protocols, got, tc.want)
			}
		})
	}
	pool := []model.Candidate{{ProviderModelID: 1, ModelID: "custom-a", Protocols: []string{protocol.TypeCustomPassthrough}}}
	if got := candidatesKind(pool); got != KindCustom {
		t.Fatalf("candidatesKind(custom pool) = %v, want KindCustom", got)
	}
}

// TestReserveTokenEstimateFor_Custom：自定义入口按价目快照结算，token 预占估值恒为零值。
func TestReserveTokenEstimateFor_Custom(t *testing.T) {
	t.Parallel()

	if got := reserveTokenEstimateFor(KindCustom, nil); got != (billing.Tokens{}) {
		t.Fatalf("reserveTokenEstimateFor(KindCustom, nil) = %+v, want zero Tokens", got)
	}
	body := map[string]any{
		"messages":   []any{map[string]any{"role": "user", "content": "hello"}},
		"max_tokens": 128,
	}
	if got := reserveTokenEstimateFor(KindCustom, body); got != (billing.Tokens{}) {
		t.Fatalf("reserveTokenEstimateFor(KindCustom, body) = %+v, want zero Tokens", got)
	}
}
