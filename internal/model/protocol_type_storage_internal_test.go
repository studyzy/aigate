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

// 白盒单测：protocol_type 列以 JSON 数组存协议集合的读写契约。
// up 行落库为 JSON 数组、默认值为 ["openai-completions"]；down 行恒为空串。

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestProtocolTypeStorageRoundTrip(t *testing.T) {
	t.Parallel()

	store := newInternalTestStore(t)
	ctx := context.Background()

	up := &AIModel{
		Provider: "p", ModelID: "m-multi", ModelName: "m-multi", URL: "http://u/v1",
		Protocols: ProtocolList{ModelTypeResponses, ModelTypeOpenAI},
		Enabled:   true, QuotaDay: -1,
	}
	if err := store.CreateProviderModel(ctx, up); err != nil {
		t.Fatalf("create upstream: %v", err)
	}
	got, err := store.GetProviderModel(ctx, up.ID)
	if err != nil {
		t.Fatalf("get upstream: %v", err)
	}
	want := ProtocolList{ModelTypeResponses, ModelTypeOpenAI}
	if !reflect.DeepEqual(got.Protocols, want) {
		t.Errorf("Protocols = %v, want %v", got.Protocols, want)
	}
	var raw string
	if err := store.db.Model(&AIModel{}).Select("protocol_type").Where("id = ?", up.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("read raw protocol_type: %v", err)
	}
	if raw != `["openai-responses","openai-completions"]` {
		t.Errorf("raw protocol_type = %q, want JSON array", raw)
	}
}

func TestProtocolTypeStorageDefaultsToOpenAICompletions(t *testing.T) {
	t.Parallel()

	store := newInternalTestStore(t)
	ctx := context.Background()

	up := &AIModel{
		Provider: "p", ModelID: "m-default", ModelName: "m-default", URL: "http://u/v1",
		Enabled: true, QuotaDay: -1,
	}
	if err := store.CreateProviderModel(ctx, up); err != nil {
		t.Fatalf("create upstream: %v", err)
	}
	got, err := store.GetProviderModel(ctx, up.ID)
	if err != nil {
		t.Fatalf("get upstream: %v", err)
	}
	want := ProtocolList{ModelTypeOpenAI}
	if !reflect.DeepEqual(got.Protocols, want) {
		t.Fatalf("Protocols = %v, want %v", got.Protocols, want)
	}
}

func TestProtocolTypeStorageDownRowStaysEmpty(t *testing.T) {
	t.Parallel()

	store := newInternalTestStore(t)

	down := AIModel{
		ModelType: AIModelKindDown, Name: "svc", NameKey: "svc", Enabled: true,
		RoutingStrategy: "simple-shuffle", RoutingStrategyArgs: "{}",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := store.db.Create(&down).Error; err != nil {
		t.Fatalf("create down row: %v", err)
	}
	var raw string
	if err := store.db.Raw("SELECT protocol_type FROM ai_model WHERE id = ?", down.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("read down protocol_type: %v", err)
	}
	if raw != "" {
		t.Errorf("down row protocol_type = %q, want empty string", raw)
	}
}

// TestProtocolListScan_UnknownRealtimeProtocolsEmpty 模拟混合版本滚动升级：
// 旧版本进程（knownProtocols 尚无两个实时协议）读到新协议行时 Scan 静默置空集合，
// 后续写入会被 ai_model.go 的 defaultUpstreamProtocols 补成 openai-completions。
// 这里是已知降级行为，发布说明需提示（见设计稿 §10.3 / Task 9）。
func TestProtocolListScan_UnknownRealtimeProtocolsEmpty(t *testing.T) {
	oldKnown := knownProtocols
	legacy := make(map[string]bool, len(oldKnown))
	for p := range oldKnown {
		legacy[p] = true
	}
	delete(legacy, "openai-realtime")
	delete(legacy, "gemini-live")
	knownProtocols = legacy
	t.Cleanup(func() { knownProtocols = oldKnown })

	for _, p := range []string{"openai-realtime", "gemini-live"} {
		t.Run(p, func(t *testing.T) {
			got := ProtocolList{"stale"}
			if err := got.Scan(`["` + p + `"]`); err != nil {
				t.Fatalf("Scan: %v", err)
			}
			if len(got) != 0 {
				t.Fatalf("Scan = %#v, want empty list", got)
			}
			if _, err := NormalizeProtocols([]string{p}); err == nil {
				t.Fatalf("NormalizeProtocols([%q]) = nil error, want unknown protocol", p)
			}
		})
	}
	if got := defaultUpstreamProtocols(nil); !reflect.DeepEqual(got, ProtocolList{ModelTypeOpenAI}) {
		t.Fatalf("defaultUpstreamProtocols(nil) = %#v, want [openai-completions]", got)
	}
}

// TestProtocolListScan_LegacyWriteFallsBackToOpenAICompletions 钉住 Review Focus 5 的后半段：
// 旧版本进程读到实时协议行（Scan 置空集合）后，经真实 GORM BeforeCreate 写回会把空集合
// 补成 openai-completions，即混合版本滚动升级会改写实时模型行（发布说明需提示）。
func TestProtocolListScan_LegacyWriteFallsBackToOpenAICompletions(t *testing.T) {
	store := newInternalTestStore(t)
	oldKnown := knownProtocols
	legacy := make(map[string]bool, len(oldKnown))
	for p := range oldKnown {
		legacy[p] = true
	}
	delete(legacy, "openai-realtime")
	delete(legacy, "gemini-live")
	knownProtocols = legacy
	t.Cleanup(func() { knownProtocols = oldKnown })

	scanned := ProtocolList{"stale"}
	if err := scanned.Scan(`["openai-realtime"]`); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(scanned) != 0 {
		t.Fatalf("Scan = %#v, want empty list", scanned)
	}

	up := &AIModel{
		Provider: "p", ModelID: "m-realtime-legacy", ModelName: "m-realtime-legacy",
		URL: "http://u/v1", ModelType: AIModelKindUp, Protocols: scanned, Enabled: true, QuotaDay: -1,
	}
	if err := store.db.Create(up).Error; err != nil {
		t.Fatalf("旧版本进程写回实时模型行失败: %v", err)
	}
	var raw string
	if err := store.db.Raw("SELECT protocol_type FROM ai_model WHERE id = ?", up.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("读取写回行的 protocol_type 失败: %v", err)
	}
	if raw != `["openai-completions"]` {
		t.Fatalf("写回行的 protocol_type = %q, want [\"openai-completions\"]（旧版本进程已改写实时行）", raw)
	}
	got, err := store.GetProviderModel(context.Background(), up.ID)
	if err != nil {
		t.Fatalf("get upstream: %v", err)
	}
	if !reflect.DeepEqual(got.Protocols, ProtocolList{ModelTypeOpenAI}) {
		t.Fatalf("Protocols = %v, want [openai-completions]", got.Protocols)
	}
}
