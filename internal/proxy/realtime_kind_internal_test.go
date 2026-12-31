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

// 白盒单测：实时入口 kind 的协议族隔离、准入 core 不写 HTTP 响应头、单次路由与轮次键语义。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"

	"github.com/tencentcloud/aigate/internal/accounting"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/ratelimit"
)

// realtimePool 返回含两个实时协议上游、一个 chat 上游与一个 down 候选的混合池。
func realtimePool() []model.Candidate {
	return []model.Candidate{
		{ProviderModelID: 1, ModelID: "rt-openai", Protocols: []string{protocol.TypeOpenAIRealtime}},
		{ProviderModelID: 2, ModelID: "rt-gemini", Protocols: []string{protocol.TypeGeminiLive}},
		{ProviderModelID: 3, ModelID: "chat", Protocols: []string{model.ModelTypeOpenAI}},
		{ProviderModelID: 4, DownstreamID: 4, IsDownstream: true},
	}
}

func realtimePoolIDs(pool []model.Candidate) []uint {
	ids := make([]uint, 0, len(pool))
	for _, c := range pool {
		ids = append(ids, c.ProviderModelID)
	}
	return ids
}

// TestProtocolMatchesKind_RealtimeIsolation 钉住实时两协议与 chat 入口互斥：
// KindRealtime 只保留 realtime 族两协议，KindGeminiLive 只保留 gemini-live，
// KindChat 与其余非实时入口排除实时模型；down 候选对所有入口放行并递归过滤。
func TestProtocolMatchesKind_RealtimeIsolation(t *testing.T) {
	t.Parallel()

	openai := []string{protocol.TypeOpenAIRealtime}
	gemini := []string{protocol.TypeGeminiLive}
	chat := []string{model.ModelTypeOpenAI}

	cases := []struct {
		name      string
		protocols []string
		kind      IngressKind
		want      bool
	}{
		{"realtime keeps openai-realtime", openai, KindRealtime, true},
		{"realtime keeps gemini-live", gemini, KindRealtime, true},
		{"realtime rejects chat", chat, KindRealtime, false},
		{"gemini live keeps gemini-live", gemini, KindGeminiLive, true},
		{"gemini live rejects openai-realtime", openai, KindGeminiLive, false},
		{"gemini live rejects chat", chat, KindGeminiLive, false},
		{"chat rejects openai-realtime", openai, KindChat, false},
		{"chat rejects gemini-live", gemini, KindChat, false},
		{"chat keeps chat", chat, KindChat, true},
		{"image rejects realtime", openai, KindImage, false},
		{"decision rejects realtime", gemini, KindDecision, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := protocolMatchesKind(tc.protocols, tc.kind); got != tc.want {
				t.Fatalf("protocolMatchesKind(%v, %v) = %v, want %v", tc.protocols, tc.kind, got, tc.want)
			}
		})
	}

	wantIDs := map[IngressKind][]uint{
		KindRealtime:   {1, 2, 4},
		KindGeminiLive: {2, 4},
		KindChat:       {3, 4},
		KindImage:      {4},
		KindDecision:   {4},
	}
	for kind, want := range wantIDs {
		got := realtimePoolIDs(candidatesForKind(realtimePool(), kind))
		if len(got) != len(want) {
			t.Fatalf("candidatesForKind(kind=%v) = %v, want %v", kind, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("candidatesForKind(kind=%v) = %v, want %v", kind, got, want)
			}
		}
	}

	// down 候选不承载协议族：对全部入口放行，递归解析内层的候选集再按 kind 过滤。
	t.Run("recursive down filtering", func(t *testing.T) {
		store := newFallbackKindStore(t)
		ctx := context.Background()
		up := &model.AIModel{
			Provider: "mock-provider", ModelID: "inner-realtime", ModelName: "inner-realtime",
			URL: "wss://127.0.0.1:1/v1", Protocols: []string{protocol.TypeGeminiLive},
			QuotaDay: -1, Enabled: true,
		}
		if err := store.CreateProviderModel(ctx, up); err != nil {
			t.Fatalf("create realtime model: %v", err)
		}
		inner := &model.AIModel{Name: "inner-svc", Enabled: true, RoutingStrategy: "simple-shuffle", RoutingStrategyArgs: "{}"}
		if err := store.CreateServiceModel(ctx, inner); err != nil {
			t.Fatalf("create inner service model: %v", err)
		}
		if err := store.CreateAIModelTarget(ctx, &model.AIModelTarget{
			RouterID: inner.ID, UpstreamID: up.ID, Enabled: true,
		}); err != nil {
			t.Fatalf("create inner target: %v", err)
		}
		outer := &model.AIModel{Name: "outer-svc", Enabled: true, RoutingStrategy: "simple-shuffle", RoutingStrategyArgs: "{}"}
		if err := store.CreateServiceModel(ctx, outer); err != nil {
			t.Fatalf("create outer service model: %v", err)
		}
		if err := store.CreateAIModelTarget(ctx, &model.AIModelTarget{
			RouterID: outer.ID, UpstreamID: inner.ID, Enabled: true,
		}); err != nil {
			t.Fatalf("create down target: %v", err)
		}
		key := &model.APIKey{Name: "realtime-down-key", UserID: 1, Enabled: true}
		if err := store.CreateAPIKeyWithServiceModels(ctx, key, nil); err != nil {
			t.Fatalf("create key: %v", err)
		}
		h := &Handler{store: store, usage: accounting.NewRecorder(store, nil)}
		body := map[string]any{"model": outer.Name}

		for _, kind := range []IngressKind{KindRealtime, KindGeminiLive} {
			res, _, err := h.resolveRouter(ctx, nil, key, body, kind, "", outer, 0, map[uint]bool{outer.ID: true})
			if err != nil {
				t.Fatalf("resolveRouter(kind=%v) error = %v, want no error", kind, err)
			}
			if res.ModelID != "inner-realtime" || res.ModelType != protocol.TypeGeminiLive {
				t.Fatalf("resolveRouter(kind=%v) = %+v, want inner gemini-live upstream", kind, res)
			}
		}
		if _, _, err := h.resolveRouter(ctx, nil, key, body, KindChat, "", outer, 0,
			map[uint]bool{outer.ID: true}); err == nil {
			t.Fatal("resolveRouter(KindChat) succeeded, want no usable target after recursive filtering")
		}
	})
}

// realtimeRouteStrategy 记录路由判定次数并选中候选集首个候选。
type realtimeRouteStrategy struct{ calls atomic.Int64 }

func (*realtimeRouteStrategy) Name() string { return "realtime-route-recorder" }
func (*realtimeRouteStrategy) Describe() StrategyDescriptor {
	return StrategyDescriptor{Name: "realtime-route-recorder"}
}
func (*realtimeRouteStrategy) ValidateConfig(context.Context, string) (json.RawMessage, error) {
	return json.RawMessage("{}"), nil
}
func (s *realtimeRouteStrategy) Select(
	_ context.Context, _ json.RawMessage, in RouteInput, _ StrategyDeps,
) (RouteResult, error) {
	s.calls.Add(1)
	return RouteResult{ProviderModelID: in.Candidates[0].ProviderModelID, Cause: "recorded"}, nil
}

// newRealtimeRouteFixture 建一个下游名，候选为 openai-realtime 与 gemini-live 两条实时上游。
func newRealtimeRouteFixture(t *testing.T, strategyName string) (*model.Store, *model.APIKey, string) {
	t.Helper()
	store := newFallbackKindStore(t)
	ctx := context.Background()
	user := &model.User{Username: "voice-user"}
	if err := store.CreateUser(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	svc := &model.AIModel{Name: "voice", Enabled: true, RoutingStrategy: strategyName, RoutingStrategyArgs: "{}"}
	if err := store.CreateServiceModel(ctx, svc); err != nil {
		t.Fatalf("create service model: %v", err)
	}
	for i, protocolType := range []string{protocol.TypeOpenAIRealtime, protocol.TypeGeminiLive} {
		up := &model.AIModel{
			Provider: "mock-provider", ModelID: "up-" + protocolType, ModelName: "up-" + protocolType,
			URL: "wss://127.0.0.1:1/v1", Protocols: []string{protocolType},
			QuotaDay: -1, Enabled: true,
		}
		if err := store.CreateProviderModel(ctx, up); err != nil {
			t.Fatalf("create provider model: %v", err)
		}
		if err := store.CreateAIModelTarget(ctx, &model.AIModelTarget{
			RouterID: svc.ID, UpstreamID: up.ID, Priority: i, Enabled: true,
		}); err != nil {
			t.Fatalf("create target: %v", err)
		}
	}
	key := &model.APIKey{Name: "voice-key", UserID: user.ID, Enabled: true, ProxyTokenPrefix: "sk-test"}
	if err := store.CreateAPIKeyWithServiceModels(ctx, key, []uint{svc.ID}); err != nil {
		t.Fatalf("create key: %v", err)
	}
	return store, key, svc.Name
}

// TestResolveRealtime_NoRoutedHeader 断言实时准入 core 复用一次模型解析但不写
// X-AIGate-Routed-Model 响应头，也不组装 fallback 链；HTTP 适配层仍保留该响应头。
func TestResolveRealtime_NoRoutedHeader(t *testing.T) {
	strategy := &realtimeRouteStrategy{}
	registerStrategy(strategy)
	t.Cleanup(func() {
		strategiesMu.Lock()
		delete(strategies, strategy.Name())
		strategiesMu.Unlock()
	})
	store, key, modelName := newRealtimeRouteFixture(t, strategy.Name())
	h := &Handler{store: store, usage: accounting.NewRecorder(store, nil)}
	body := map[string]any{"model": modelName}

	t.Run("core suppresses routed header and routes once", func(t *testing.T) {
		rec := httptest.NewRecorder()
		// 把响应写入器挂到 ctx（尾帧门的既有机制）：core 若从 ctx 取 writer 写头就会被发现。
		ctx := context.WithValue(context.Background(), terminalGateKey{}, &terminalGate{w: rec})
		strategy.calls.Store(0)
		res, f := h.resolveRealtime(ctx, key, body, KindRealtime)
		if f != nil || res == nil {
			t.Fatalf("resolveRealtime = (%+v, %+v), want resolved", res, f)
		}
		if got := rec.Header().Get(autoRoutedHeader); got != "" {
			t.Fatalf("%s = %q, want empty (WebSocket handshake must not carry routed header)", autoRoutedHeader, got)
		}
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("recorder touched by core: code=%d body=%q", rec.Code, rec.Body.String())
		}
		if got := strategy.calls.Load(); got != 1 {
			t.Fatalf("strategy Select calls = %d, want exactly one routing decision", got)
		}
		if res.ServiceModelName != modelName || res.ModelType != protocol.TypeOpenAIRealtime {
			t.Fatalf("resolved = %+v, want openai-realtime upstream of %q", res, modelName)
		}
		if len(res.Candidates) != 2 {
			t.Fatalf("candidates = %+v, want both realtime protocols", res.Candidates)
		}
	})

	t.Run("gemini live core keeps only gemini-live", func(t *testing.T) {
		strategy.calls.Store(0)
		res, f := h.resolveRealtime(context.Background(), key, body, KindGeminiLive)
		if f != nil || res == nil {
			t.Fatalf("resolveRealtime(KindGeminiLive) = (%+v, %+v), want resolved", res, f)
		}
		if res.ModelType != protocol.TypeGeminiLive {
			t.Fatalf("ModelType = %q, want %q", res.ModelType, protocol.TypeGeminiLive)
		}
		if len(res.Candidates) != 1 || res.Candidates[0].ModelID != "up-"+protocol.TypeGeminiLive {
			t.Fatalf("candidates = %+v, want only gemini-live", res.Candidates)
		}
		if got := strategy.calls.Load(); got != 1 {
			t.Fatalf("strategy Select calls = %d, want exactly one routing decision", got)
		}
	})

	t.Run("non realtime kind is rejected", func(t *testing.T) {
		if _, f := h.resolveRealtime(context.Background(), key, body, KindChat); f == nil {
			t.Fatal("resolveRealtime(KindChat) = nil failure, want 400")
		}
	})

	t.Run("HTTP adapter still writes routed header", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		res, ok := h.resolveAndCheckQuota(rec, req, key, body, KindRealtime, "")
		if !ok || res == nil {
			t.Fatalf("resolveAndCheckQuota = (%+v, %v), want resolved", res, ok)
		}
		if got := rec.Header().Get(autoRoutedHeader); got != res.ModelID {
			t.Fatalf("%s = %q, want %q", autoRoutedHeader, got, res.ModelID)
		}
	})
}

// TestRecordTurnInfo_RealtimeKind 断言非 chat kind 的轮次结果为随机单轮键，
// 且显式轮次头仍按既有的最高优先级精确分组。
func TestRecordTurnInfo_RealtimeKind(t *testing.T) {
	t.Parallel()

	body := map[string]any{"model": "voice"}
	for _, kind := range []IngressKind{KindRealtime, KindGeminiLive} {
		ctx := withTurnRecorder(context.Background(), &turnRecorder{})
		req := httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
		// 即使请求带会话头与聊天题面，非 chat kind 也不得推断分组。
		req.Header.Set("X-Conversation-ID", "session-a")
		recordTurnInfo(ctx, req, 7, kind, map[string]any{
			"model":    "voice",
			"messages": []any{map[string]any{"role": "user", "content": "hello"}},
		})
		info := turnInfoFromContext(ctx)
		if info.Key == "" {
			t.Fatalf("kind=%v TurnKey is empty, want random single-turn key", kind)
		}
		if info.Source != "" || info.TurnID != "" {
			t.Fatalf("kind=%v turn info = %+v, want single-turn (empty Source/TurnID)", kind, info)
		}
		otherCtx := withTurnRecorder(context.Background(), &turnRecorder{})
		recordTurnInfo(otherCtx, req, 7, kind, body)
		if got := turnInfoFromContext(otherCtx).Key; got == info.Key {
			t.Fatalf("kind=%v two sessions share TurnKey %q, want distinct random keys", kind, got)
		}
	}
}

// TestWriteRealtimeHTTPError_Envelopes 断言适配层按入口协议选择错误信封并保留 Retry-After。
func TestWriteRealtimeHTTPError_Envelopes(t *testing.T) {
	t.Parallel()

	f := &admissionFailure{Status: http.StatusTooManyRequests, Message: "Key rate limit exceeded (rpm)", RetryAfter: 7}
	cases := []struct {
		name   string
		path   string
		needle string
	}{
		{"openai realtime", realtimeOpenAIEndpoint, `"type":"error"`},
		{"openai alias", realtimeOpenAIAliasPath, `"type":"error"`},
		{"gemini live", realtimeGeminiRoutePath, `"status":"RESOURCE_EXHAUSTED"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			writeRealtimeHTTPError(rec, req, f)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429", rec.Code)
			}
			if got := rec.Header().Get("Retry-After"); got != "7" {
				t.Fatalf("Retry-After = %q, want 7", got)
			}
			if body := rec.Body.String(); !strings.Contains(body, tc.needle) || !strings.Contains(body, f.Message) {
				t.Fatalf("body = %q, want %q with message %q", body, tc.needle, f.Message)
			}
		})
	}
}

// TestRealtimeCloseCodeAndHTTPStatusMapping（Task 6 交接项）单列对齐 §6.8 关闭码/状态码表：
// 首帧超时/非法首帧用 1007 关闭且错误帧为 Gemini 400 INVALID_ARGUMENT；
// Upgrade 前 404/503 分别映射 NOT_FOUND / UNAVAILABLE，不落 OpenAI 信封。
func TestRealtimeCloseCodeAndHTTPStatusMapping(t *testing.T) {
	t.Parallel()

	const timeoutClose = websocket.StatusInvalidFramePayloadData // 1007
	if got := realtimeErrorCode(timeoutClose); got != "invalid_frame" {
		t.Fatalf("realtimeErrorCode(1007) = %q, want invalid_frame", got)
	}
	if got := realtimeCloseReason(timeoutClose); got != "invalid frame payload" {
		t.Fatalf("realtimeCloseReason(1007) = %q, want fixed English reason", got)
	}
	frame, err := realtimeErrorFrame(KindGeminiLive, timeoutClose,
		&admissionFailure{Status: http.StatusBadRequest, Message: "setup frame timed out"})
	if err != nil {
		t.Fatalf("realtimeErrorFrame: %v", err)
	}
	var decoded struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(frame, &decoded); err != nil {
		t.Fatalf("decode close error frame: %v (%s)", err, frame)
	}
	if decoded.Error.Code != http.StatusBadRequest || decoded.Error.Status != "INVALID_ARGUMENT" {
		t.Fatalf("1007 close error = %+v, want 400 INVALID_ARGUMENT", decoded.Error)
	}
	if decoded.Error.Message != "setup frame timed out" {
		t.Fatalf("close error message = %q, want setup frame timed out", decoded.Error.Message)
	}
	for _, tc := range []struct {
		status int
		name   string
	}{
		{status: http.StatusNotFound, name: "NOT_FOUND"},
		{status: http.StatusServiceUnavailable, name: "UNAVAILABLE"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, realtimeGeminiRoutePath, nil)
		writeRealtimeHTTPError(rec, req, &admissionFailure{Status: tc.status, Message: "mapping check"})
		if rec.Code != tc.status {
			t.Fatalf("status = %d, want %d", rec.Code, tc.status)
		}
		var body struct {
			Error struct {
				Code   int    `json:"code"`
				Status string `json:"status"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode HTTP envelope: %v (%s)", err, rec.Body.String())
		}
		if body.Error.Code != tc.status || body.Error.Status != tc.name {
			t.Fatalf("HTTP envelope = %+v, want %d %s", body.Error, tc.status, tc.name)
		}
		if strings.Contains(rec.Body.String(), `"type":"error"`) {
			t.Fatalf("body = %q, want Gemini envelope", rec.Body.String())
		}
	}
}

// TestReserveRealtimeUpstream_SingleUpstreamBucket 断言选中上游只占一次桶，
// 桶满时返回 429 且不换候选（不经过 fallback 链）。
func TestReserveRealtimeUpstream_SingleUpstreamBucket(t *testing.T) {
	t.Parallel()

	h := &Handler{}
	key := &model.APIKey{ID: 3}
	resolved := &model.Resolved{ProviderModelID: 9, RPMLimit: 1, TPMLimit: 100}
	st := &rateLimitState{limiter: ratelimit.NewMemory(), reserved: 1}
	ctx := withRateLimitState(context.Background(), st)

	if f := h.reserveRealtimeUpstream(ctx, key, resolved, KindRealtime); f != nil {
		t.Fatalf("first reserve = %+v, want allowed", f)
	}
	firstLease := st.upstream
	if firstLease == nil || len(firstLease.scopes) != 2 {
		t.Fatalf("upstream lease = %+v, want both rpm/tpm scopes", firstLease)
	}
	f := h.reserveRealtimeUpstream(ctx, key, resolved, KindRealtime)
	if f == nil || f.Status != http.StatusTooManyRequests || f.Message != msgUpstreamRateLimit {
		t.Fatalf("second reserve = %+v, want 429 upstream rate limit failure", f)
	}
	if f.RetryAfter < 1 {
		t.Fatalf("RetryAfter = %d, want >= 1", f.RetryAfter)
	}
	if st.upstream != firstLease {
		t.Fatal("upstream lease was replaced, want no fallback to another candidate")
	}
}
