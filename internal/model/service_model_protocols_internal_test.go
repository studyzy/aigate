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

package model

// 白盒单测：ServiceModelProtocols 的批量查询口径——沿 down 候选递归聚合叶子 up 协议、
// 重复协议去重、空 ID 列表不发查询，并防止候选环。

import (
	"context"
	"sort"
	"testing"
)

func TestServiceModelProtocols(t *testing.T) {
	t.Parallel()

	store := newInternalTestStore(t)
	ctx := context.Background()

	up := func(modelID string, protocols ...string) *AIModel {
		m := &AIModel{Provider: "p", ModelID: modelID, URL: "http://u/v1", Protocols: protocols, Enabled: true, QuotaDay: -1}
		if err := store.CreateProviderModel(ctx, m); err != nil {
			t.Fatalf("create upstream %q: %v", modelID, err)
		}
		return m
	}
	svc := func(name string) *AIModel {
		s := &AIModel{Name: name, Enabled: true, RoutingStrategy: "decision", RoutingStrategyArgs: "{}"}
		if err := store.CreateServiceModel(ctx, s); err != nil {
			t.Fatalf("create service model %q: %v", name, err)
		}
		return s
	}
	link := func(routerID, upstreamID uint) {
		if err := store.CreateAIModelTarget(ctx, &AIModelTarget{
			RouterID: routerID, UpstreamID: upstreamID, Enabled: true,
		}); err != nil {
			t.Fatalf("create target: %v", err)
		}
	}

	chat := up("chat-up", ModelTypeOpenAI)
	decision := up("decision-up", ModelTypeDecisions)
	systemone := up("systemone-up", ModelTypeSystemOne)
	embedding := up("embedding-up", ModelTypeEmbeddings)
	multiChat := up("multi-chat-up", ModelTypeResponses, ModelTypeOpenAI)

	mixed := svc("mixed")
	link(mixed.ID, decision.ID)
	link(mixed.ID, embedding.ID)
	link(mixed.ID, chat.ID)
	link(mixed.ID, multiChat.ID)
	other := svc("other")
	link(other.ID, decision.ID)

	onlyDecision := svc("only-decision")
	link(onlyDecision.ID, systemone.ID)

	empty := svc("empty")

	nested := svc("nested")
	link(nested.ID, mixed.ID) // down 候选：递归聚合 mixed 的叶子协议

	cyclicA := svc("cyclic-a")
	cyclicB := svc("cyclic-b")
	link(cyclicA.ID, cyclicB.ID)
	link(cyclicB.ID, cyclicA.ID)

	got, err := store.ServiceModelProtocols(ctx, []uint{mixed.ID, onlyDecision.ID, empty.ID, nested.ID, cyclicA.ID})
	if err != nil {
		t.Fatalf("ServiceModelProtocols: %v", err)
	}
	want := map[uint][]string{
		mixed.ID:        {ModelTypeOpenAI, ModelTypeResponses, ModelTypeDecisions, ModelTypeEmbeddings},
		onlyDecision.ID: {ModelTypeSystemOne},
		nested.ID:       {ModelTypeOpenAI, ModelTypeResponses, ModelTypeDecisions, ModelTypeEmbeddings},
	}
	for id, protocols := range want {
		sort.Strings(protocols)
		got[id] = append([]string(nil), got[id]...)
		sort.Strings(got[id])
	}
	if len(got) != len(want) {
		t.Fatalf("result = %+v, want keys %v only", got, want)
	}
	for id, protocols := range want {
		if len(got[id]) != len(protocols) {
			t.Fatalf("protocols[%d] = %v, want %v", id, got[id], protocols)
		}
		for i := range protocols {
			if got[id][i] != protocols[i] {
				t.Fatalf("protocols[%d] = %v, want %v", id, got[id], protocols)
			}
		}
	}

	none, err := store.ServiceModelProtocols(ctx, nil)
	if err != nil {
		t.Fatalf("ServiceModelProtocols(nil): %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("nil ids = %+v, want empty", none)
	}
}

// TestServiceModelProtocols_CycleDoesNotPoisonMemo 断言环上的不完整子树不会被缓存：
// A<->B、A->U1(images)、B->U2(embeddings)、C->B 时，C 的结果必须包含 U1，
// 且与请求列表的顺序/内容无关（旧实现把环上 B 缓存成 {embeddings} 导致随顺序漂移）。
func TestServiceModelProtocols_CycleDoesNotPoisonMemo(t *testing.T) {
	t.Parallel()

	store := newInternalTestStore(t)
	ctx := context.Background()

	up := func(modelID, protocolType string) *AIModel {
		m := &AIModel{Provider: "p", ModelID: modelID, URL: "http://u/v1",
			Protocols: []string{protocolType}, Enabled: true, QuotaDay: -1}
		if err := store.CreateProviderModel(ctx, m); err != nil {
			t.Fatalf("create upstream %q: %v", modelID, err)
		}
		return m
	}
	svc := func(name string) *AIModel {
		s := &AIModel{Name: name, Enabled: true, RoutingStrategy: "decision", RoutingStrategyArgs: "{}"}
		if err := store.CreateServiceModel(ctx, s); err != nil {
			t.Fatalf("create service model %q: %v", name, err)
		}
		return s
	}
	link := func(routerID, upstreamID uint) {
		if err := store.CreateAIModelTarget(ctx, &AIModelTarget{
			RouterID: routerID, UpstreamID: upstreamID, Enabled: true,
		}); err != nil {
			t.Fatalf("create target: %v", err)
		}
	}

	u1 := up("cycle-u1", ModelTypeImages)
	u2 := up("cycle-u2", ModelTypeEmbeddings)
	a := svc("cycle-a")
	b := svc("cycle-b")
	c := svc("cycle-c")
	link(a.ID, b.ID)
	link(b.ID, a.ID)
	link(a.ID, u1.ID)
	link(b.ID, u2.ID)
	link(c.ID, b.ID)

	for _, ids := range [][]uint{{a.ID, c.ID}, {c.ID, a.ID}, {c.ID}, {a.ID, b.ID, c.ID}} {
		got, err := store.ServiceModelProtocols(ctx, ids)
		if err != nil {
			t.Fatalf("ServiceModelProtocols(%v): %v", ids, err)
		}
		protocols := append([]string(nil), got[c.ID]...)
		sort.Strings(protocols)
		want := []string{ModelTypeEmbeddings, ModelTypeImages}
		sort.Strings(want)
		if len(protocols) != len(want) || protocols[0] != want[0] || protocols[1] != want[1] {
			t.Fatalf("ServiceModelProtocols(%v)[C] = %v, want %v", ids, protocols, want)
		}
	}
}
