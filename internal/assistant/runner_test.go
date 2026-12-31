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

package assistant_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	trpcevent "trpc.group/trpc-go/trpc-agent-go/event"
	trpclog "trpc.group/trpc-go/trpc-agent-go/log"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/plugin/guardrail/approval/review"
	"trpc.group/trpc-go/trpc-agent-go/session"
	sessionnoop "trpc.group/trpc-go/trpc-agent-go/session/noop"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/openapispec"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/version"
)

// assistantTestFixture 是运行时/runner 测试共享的 SQLite 夹具：对话/决策/混合协议服务模型、
// Anthropic 与嵌入模型、两个同组管理员。
type assistantTestFixture struct {
	store            *model.Store
	group            *model.Group
	admin            *model.User
	admin2           *model.User
	service          *model.AIModel
	reviewer         *model.AIModel
	anthropicService *model.AIModel
	embeddingService *model.AIModel
	decisionService  *model.AIModel
	systemOneService *model.AIModel
	mixedService     *model.AIModel
	mixedReviewer    *model.AIModel
}

// newAssistantTestFixture 构造隔离的 SQLite Store 与上述模型/管理员。
func newAssistantTestFixture(t *testing.T) *assistantTestFixture {
	t.Helper()
	store := newSessionTestStore(t)
	ctx := context.Background()
	group := &model.Group{Name: "assistant-test-group"}
	if err := store.CreateGroup(ctx, group); err != nil {
		t.Fatalf("create group: %v", err)
	}
	createAdmin := func(name string) *model.User {
		u := &model.User{Username: name, Role: model.RoleAdmin, GroupID: group.ID, Enabled: true}
		if err := store.CreateUser(ctx, u); err != nil {
			t.Fatalf("create admin %s: %v", name, err)
		}
		return u
	}
	createUpstream := func(modelID string, protocolType string) *model.AIModel {
		up := &model.AIModel{
			Provider:  "test-provider",
			ModelID:   modelID,
			ModelName: modelID,
			URL:       "http://upstream.invalid/v1",
			Protocols: []string{protocolType},
			Enabled:   true,
			QuotaDay:  -1,
		}
		if err := store.CreateProviderModel(ctx, up); err != nil {
			t.Fatalf("create upstream %s: %v", modelID, err)
		}
		return up
	}
	createService := func(name string, ups ...*model.AIModel) *model.AIModel {
		svc := &model.AIModel{Name: name, Enabled: true, RoutingStrategy: "decision", RoutingStrategyArgs: "{}"}
		if err := store.CreateServiceModel(ctx, svc); err != nil {
			t.Fatalf("create service model %s: %v", name, err)
		}
		for _, up := range ups {
			if err := store.CreateAIModelTarget(ctx, &model.AIModelTarget{RouterID: svc.ID, UpstreamID: up.ID, Enabled: true}); err != nil {
				t.Fatalf("create target for %s: %v", name, err)
			}
		}
		return svc
	}
	openAIUp := createUpstream("openai-upstream", protocol.TypeOpenAICompletions)
	anthropicUp := createUpstream("anthropic-upstream", protocol.TypeAnthropicMessages)
	embeddingUp := createUpstream("embedding-upstream", protocol.TypeOpenAIEmbeddings)
	decisionsUp := createUpstream("openai-decisions-upstream", protocol.TypeOpenAIDecisions)
	systemOneUp := createUpstream("systemone-upstream", protocol.TypeSystemOne)
	mixedReviewer := createService("assistant-reviewer-mixed", openAIUp)
	if err := store.CreateAIModelTarget(ctx, &model.AIModelTarget{RouterID: mixedReviewer.ID, UpstreamID: anthropicUp.ID, Enabled: true}); err != nil {
		t.Fatalf("create mixed reviewer target: %v", err)
	}
	return &assistantTestFixture{
		store:            store,
		group:            group,
		admin:            createAdmin("assistant-test-admin"),
		admin2:           createAdmin("assistant-test-admin-2"),
		service:          createService("assistant-service", openAIUp),
		reviewer:         createService("assistant-reviewer", openAIUp),
		anthropicService: createService("assistant-anthropic", anthropicUp),
		embeddingService: createService("assistant-embedding", embeddingUp),
		decisionService:  createService("assistant-decisions", decisionsUp),
		systemOneService: createService("assistant-systemone", systemOneUp),
		mixedService:     createService("assistant-mixed", openAIUp, decisionsUp),
		mixedReviewer:    mixedReviewer,
	}
}

// enableConfig 直接经模型层保存启用配置（创建内部密钥）。
func (f *assistantTestFixture) enableConfig(t *testing.T, reviewerID uint) *model.AssistantConfig {
	t.Helper()
	cfg, err := f.store.SaveAssistantConfig(context.Background(), model.AssistantConfigInput{
		Enabled:                true,
		ServiceModelID:         f.service.ID,
		ReviewerServiceModelID: reviewerID,
		RiskThreshold:          70,
		ApprovalTimeoutSeconds: 600,
		ActorAdminID:           f.admin.ID,
	})
	if err != nil {
		t.Fatalf("SaveAssistantConfig: %v", err)
	}
	return cfg
}

// runnerTestCatalog 构造仅含一个只读 GET 操作 "items" 分组的目录（用于真实 runner 测试）。
func runnerTestCatalog() *assistant.Catalog {
	op := assistant.OpMeta{
		ID:       "get_item",
		Method:   "get",
		Path:     "/admin/items/{id}",
		Summary:  "读取条目",
		Group:    "items",
		ReadOnly: true,
		Params:   []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
	}
	return &assistant.Catalog{
		Groups: []assistant.Group{{Name: "items", Tools: []assistant.OpMeta{op}}},
		Ops:    map[string]assistant.OpMeta{"get_item": op},
	}
}

// runnerModelRequestBody 是捕获的模型请求。
type runnerModelRequestBody struct {
	raw       []byte
	body      map[string]any
	auth      string
	userAgent string
	path      string
}

// runnerWriteSSE 写出 OpenAI 兼容 SSE 响应。
func runnerWriteSSE(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, chunk := range chunks {
		_, _ = io.WriteString(w, "data: "+chunk+"\n\n")
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func TestRunnerFactoryRealRunnerStreamsToolCallsAndDisablesPostToolPrompt(t *testing.T) {
	fixture := newAssistantTestFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	catalog := runnerTestCatalog()
	const (
		adminID   = uint(7)
		sessionID = "runner-session-1"
		runID     = "run-runner-1"
		runKey    = "sk-test-runner-internal-key-not-real"
	)
	if _, err := fixture.store.CreateAssistantSession(ctx, adminID, "", "manual", sessionID); err != nil {
		t.Fatalf("create session: %v", err)
	}
	var toolAuth, toolPath string
	toolMux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		toolAuth = r.Header.Get("Authorization")
		toolPath = r.URL.Path
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/admin/items/") {
			http.NotFound(w, r)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/admin/items/")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":%s,"name":"item-%s"}`, id, id)
	})
	executor := assistant.NewExecutor(assistant.ExecDeps{
		Mux:       toolMux,
		Store:     fixture.store,
		Sanitizer: assistant.NewSanitizer(),
		Catalog:   catalog,
	})
	gate := assistant.NewGatePlugin(assistant.GateDeps{
		Catalog:   catalog,
		Executor:  executor,
		Sanitizer: assistant.NewSanitizer(),
	})
	sessionService := assistant.NewSessionService(fixture.store)

	var mu sync.Mutex
	var requests []runnerModelRequestBody
	var requestCount atomic.Int32
	modelHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := int(requestCount.Add(1))
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		requests = append(requests, runnerModelRequestBody{
			raw:       raw,
			body:      body,
			auth:      r.Header.Get("Authorization"),
			userAgent: r.Header.Get("User-Agent"),
			path:      r.URL.Path,
		})
		mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected route", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+runKey {
			t.Errorf("model Authorization = %q", r.Header.Get("Authorization"))
		}
		if want := "AIGate-Assistant/" + version.Version; r.Header.Get("User-Agent") != want {
			t.Errorf("model User-Agent = %q, want %q", r.Header.Get("User-Agent"), want)
		}
		if index == 1 {
			args1 := `{"operation":"get_item","arguments":{"path":{"id":1}}}`
			args2 := `{"operation":"get_item","arguments":{"path":{"id":2}}}`
			toolCallChunk := map[string]any{
				"id": "chatcmpl-1", "object": "chat.completion.chunk", "created": 1, "model": "assistant-model",
				"choices": []any{map[string]any{
					"index": 0,
					"delta": map[string]any{
						"role": "assistant",
						"tool_calls": []any{
							map[string]any{"index": 0, "id": "call_1", "type": "function", "function": map[string]any{"name": "aigate_items", "arguments": args1}},
							map[string]any{"index": 1, "id": "call_2", "type": "function", "function": map[string]any{"name": "aigate_items", "arguments": args2}},
						},
					},
					"finish_reason": nil,
				}},
			}
			finishChunk := map[string]any{
				"id": "chatcmpl-1", "object": "chat.completion.chunk", "created": 1, "model": "assistant-model",
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
			}
			raw1, _ := json.Marshal(toolCallChunk)
			raw2, _ := json.Marshal(finishChunk)
			runnerWriteSSE(w, string(raw1), string(raw2))
			return
		}
		chunk1, _ := json.Marshal(map[string]any{
			"id": "chatcmpl-2", "object": "chat.completion.chunk", "created": 1, "model": "assistant-model",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "Final "}, "finish_reason": nil}},
		})
		chunk2, _ := json.Marshal(map[string]any{
			"id": "chatcmpl-2", "object": "chat.completion.chunk", "created": 1, "model": "assistant-model",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "answer"}, "finish_reason": nil}},
		})
		chunk3, _ := json.Marshal(map[string]any{
			"id": "chatcmpl-2", "object": "chat.completion.chunk", "created": 1, "model": "assistant-model",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		})
		runnerWriteSSE(w, string(chunk1), string(chunk2), string(chunk3))
	})
	factory := assistant.NewRunnerFactory(assistant.RunnerFactoryDeps{
		Catalog:        catalog,
		Executor:       executor,
		SessionService: sessionService,
		Gate:           gate,
		ModelHandler:   modelHandler,
	})
	handle, err := factory.Start(ctx, assistant.RunInput{
		AdminID:       adminID,
		AdminUsername: "fixture-admin",
		SessionID:     sessionID,
		RunID:         runID,
		Mode:          "manual",
		Content:       "fetch two items",
		AuthHeaders:   http.Header{"Authorization": []string{"Bearer admin-token"}},
		Config: assistant.RunConfig{
			ServiceModelID:   1,
			ServiceModelName: "assistant-service",
			APIKey:           runKey,
		},
	})
	if err != nil {
		t.Fatalf("factory.Start: %v", err)
	}
	var events []*trpcevent.Event
	for ev := range handle.Events() {
		if ev != nil {
			events = append(events, ev)
		}
	}
	handle.Cancel()
	if toolAuth != "Bearer admin-token" {
		t.Fatalf("tool Authorization = %q, want bearer admin token", toolAuth)
	}
	if toolPath != "/admin/items/1" && toolPath != "/admin/items/2" {
		t.Fatalf("last tool path = %q, want /admin/items/1 or /admin/items/2", toolPath)
	}
	mu.Lock()
	reqs := append([]runnerModelRequestBody(nil), requests...)
	mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("model requests = %d, want 2", len(reqs))
	}
	for i, req := range reqs {
		if req.path != "/v1/chat/completions" {
			t.Fatalf("request[%d] path = %q", i, req.path)
		}
		if req.body["stream"] != true {
			t.Fatalf("request[%d] stream = %v, want true", i, req.body["stream"])
		}
		if !strings.Contains(string(req.raw), "aigate_items") {
			t.Fatalf("request[%d] missing tool schema", i)
		}
		if strings.Contains(string(req.raw), "[Tool Prompt]") {
			t.Fatalf("request[%d] contains framework PostToolPrompt marker", i)
		}
		if !strings.Contains(string(req.raw), "untrusted evidence") {
			t.Fatalf("request[%d] missing assistant system instruction", i)
		}
		if req.auth != "Bearer "+runKey {
			t.Fatalf("request[%d] auth = %q", i, req.auth)
		}
		if req.userAgent != "AIGate-Assistant/"+version.Version {
			t.Fatalf("request[%d] UA = %q", i, req.userAgent)
		}
	}
	second := string(reqs[1].raw)
	for _, want := range []string{"item-1", "item-2", "tool"} {
		if !strings.Contains(second, want) {
			t.Fatalf("second request missing %q: %s", want, second)
		}
	}
	var content string
	var finalToolCalls int
	var toolResultEvents int
	var sawCompletion bool
	for _, ev := range events {
		if ev.IsRunnerCompletion() {
			sawCompletion = true
			continue
		}
		if ev.Response == nil {
			continue
		}
		if ev.Response != nil && ev.Response.IsPartial {
			for _, choice := range ev.Choices {
				if choice.Delta.Content != "" {
					content += choice.Delta.Content
				}
			}
			continue
		}
		if ev.Object == trpcmodel.ObjectTypeChatCompletion {
			for _, choice := range ev.Choices {
				finalToolCalls += len(choice.Message.ToolCalls)
			}
		}
		if ev.Object == trpcmodel.ObjectTypeToolResponse {
			toolResultEvents++
			if len(ev.Choices) != 1 {
				t.Fatalf("per-call tool response event choices = %d, want 1", len(ev.Choices))
			}
		}
	}
	if content != "Final answer" {
		t.Fatalf("streamed content = %q, want Final answer", content)
	}
	if finalToolCalls != 2 {
		t.Fatalf("final chat.completion tool calls = %d, want 2", finalToolCalls)
	}
	if toolResultEvents != 2 {
		t.Fatalf("per-call tool result events = %d, want 2", toolResultEvents)
	}
	if !sawCompletion {
		t.Fatal("missing runner completion event")
	}
}

// recordingSessionService 包装 session.Service 并记录 Get/Create 的键（验证唯一 session/user ID）。
type recordingSessionService struct {
	session.Service
	mu   sync.Mutex
	keys []session.Key
}

func (r *recordingSessionService) record(key session.Key) {
	r.mu.Lock()
	r.keys = append(r.keys, key)
	r.mu.Unlock()
}

func (r *recordingSessionService) GetSession(ctx context.Context, key session.Key, opts ...session.Option) (*session.Session, error) {
	r.record(key)
	return r.Service.GetSession(ctx, key, opts...)
}

func (r *recordingSessionService) CreateSession(ctx context.Context, key session.Key, state session.StateMap, opts ...session.Option) (*session.Session, error) {
	r.record(key)
	return r.Service.CreateSession(ctx, key, state, opts...)
}

func TestGuardianReviewerFactoryUsesThresholdKeyAndUniqueSessionIDs(t *testing.T) {
	fixture := newAssistantTestFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := fixture.enableConfig(t, 0)
	plainKey, err := crypto.Open(cfg.InternalKeyEnc)
	if err != nil {
		t.Fatalf("open internal key: %v", err)
	}
	var mu sync.Mutex
	var requests []runnerModelRequestBody
	modelHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		requests = append(requests, runnerModelRequestBody{
			raw:       raw,
			body:      body,
			auth:      r.Header.Get("Authorization"),
			userAgent: r.Header.Get("User-Agent"),
			path:      r.URL.Path,
		})
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+plainKey {
			t.Errorf("reviewer Authorization = %q", r.Header.Get("Authorization"))
		}
		if want := "AIGate-Assistant/" + version.Version; r.Header.Get("User-Agent") != want {
			t.Errorf("reviewer User-Agent = %q, want %q", r.Header.Get("User-Agent"), want)
		}
		content := `{"risk_score":10,"risk_level":"low","reason":"safe"}`
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "review-1", "object": "chat.completion", "created": 1, "model": "assistant-model",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	})
	recorder := &recordingSessionService{Service: sessionnoop.NewService()}
	var idCounter atomic.Int64
	factory := assistant.NewGuardianReviewerFactory(assistant.ReviewerFactoryDeps{
		Store:          fixture.store,
		ModelHandler:   modelHandler,
		SessionService: recorder,
		NewID: func() string {
			return fmt.Sprintf("id%d", idCounter.Add(1))
		},
	})
	for _, threshold := range []int{65, 90} {
		reviewer, err := factory(threshold)
		if err != nil {
			t.Fatalf("factory(%d): %v", threshold, err)
		}
		decision, err := reviewer.Review(ctx, &review.Request{
			Action: review.Action{ToolName: "get_item", ToolDescription: "读取条目", Arguments: json.RawMessage(`{"operation":"get_item"}`)},
			Transcript: []review.TranscriptEntry{
				{Role: trpcmodel.RoleUser, Content: "please read the item"},
			},
		})
		if err != nil {
			t.Fatalf("reviewer.Review(%d): %v", threshold, err)
		}
		if decision == nil || !decision.Approved || decision.RiskScore != 10 || decision.RiskLevel != "low" {
			t.Fatalf("decision(%d) = %+v", threshold, decision)
		}
	}
	mu.Lock()
	reqs := append([]runnerModelRequestBody(nil), requests...)
	mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("reviewer requests = %d, want 2", len(reqs))
	}
	if !strings.Contains(string(reqs[0].raw), "strictly less than 65") {
		t.Fatalf("threshold 65 not reflected in reviewer prompt: %s", reqs[0].raw)
	}
	if !strings.Contains(string(reqs[1].raw), "strictly less than 90") {
		t.Fatalf("threshold 90 not reflected in reviewer prompt: %s", reqs[1].raw)
	}
	recorder.mu.Lock()
	keys := append([]session.Key(nil), recorder.keys...)
	recorder.mu.Unlock()
	sessionIDs := make(map[string]struct{})
	userIDs := make(map[string]struct{})
	for _, key := range keys {
		if strings.TrimSpace(key.SessionID) == "" || strings.TrimSpace(key.UserID) == "" {
			t.Fatalf("empty reviewer session/user id key: %+v", key)
		}
		sessionIDs[key.SessionID] = struct{}{}
		userIDs[key.UserID] = struct{}{}
	}
	if len(sessionIDs) != 2 {
		t.Fatalf("unique reviewer session IDs = %d, want 2 (%v)", len(sessionIDs), sessionIDs)
	}
	if len(userIDs) != 2 {
		t.Fatalf("unique reviewer user IDs = %d, want 2 (%v)", len(userIDs), userIDs)
	}
}

func TestFrameworkLoggerRedactsMessageAndArgs(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	sentinel := "SENTINEL-TOOL-ARGS-AND-SECRET-9f3"
	trpclog.Warnf("executing tool with args: %s", sentinel)
	trpclog.Warn("message", "arg", sentinel)
	trpclog.Errorf("tool result: %s", sentinel)
	out := buf.String()
	if strings.Contains(out, sentinel) {
		t.Fatalf("framework log leaked message/args to slog: %s", out)
	}
	if !strings.Contains(out, "trpc-agent-go") {
		t.Fatalf("framework logger adapter did not forward warnings to slog: %s", out)
	}
}

func TestRunnerFactoryEnforcesPerRunLLMRoundLimit(t *testing.T) {
	fixture := newAssistantTestFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	const (
		runKey       = "sk-test-runner-limit-key-not-real"
		maxLLMRounds = 20 // 与 runner.go assistantMaxLLMRoundsPerRun 一致
	)
	adminID := fixture.admin.ID
	sessionID := "runner-limit-session"
	if _, err := fixture.store.CreateAssistantSession(ctx, adminID, "", "manual", sessionID); err != nil {
		t.Fatalf("create session: %v", err)
	}
	catalog := runnerTestCatalog()
	toolMux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/admin/items/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":1,"name":"item-1"}`)
	})
	executor := assistant.NewExecutor(assistant.ExecDeps{
		Mux:       toolMux,
		Store:     fixture.store,
		Sanitizer: assistant.NewSanitizer(),
		Catalog:   catalog,
	})
	gate := assistant.NewGatePlugin(assistant.GateDeps{
		Catalog:   catalog,
		Executor:  executor,
		Sanitizer: assistant.NewSanitizer(),
	})
	sessionService := assistant.NewSessionService(fixture.store)
	var requestCount atomic.Int32
	modelHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := int(requestCount.Add(1))
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected route", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+runKey {
			t.Errorf("model Authorization = %q", r.Header.Get("Authorization"))
		}
		args := `{"operation":"get_item","arguments":{"path":{"id":1}}}`
		toolCallChunk := map[string]any{
			"id": fmt.Sprintf("chatcmpl-limit-%d", index), "object": "chat.completion.chunk", "created": 1, "model": "assistant-model",
			"choices": []any{map[string]any{
				"index": 0,
				"delta": map[string]any{
					"role": "assistant",
					"tool_calls": []any{
						map[string]any{
							"index": 0, "id": fmt.Sprintf("call-%d", index), "type": "function",
							"function": map[string]any{"name": "aigate_items", "arguments": args},
						},
					},
				},
				"finish_reason": nil,
			}},
		}
		finishChunk := map[string]any{
			"id": fmt.Sprintf("chatcmpl-limit-%d", index), "object": "chat.completion.chunk", "created": 1, "model": "assistant-model",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
		}
		rawCall, _ := json.Marshal(toolCallChunk)
		rawFinish, _ := json.Marshal(finishChunk)
		runnerWriteSSE(w, string(rawCall), string(rawFinish))
	})
	factory := assistant.NewRunnerFactory(assistant.RunnerFactoryDeps{
		Catalog:        catalog,
		Executor:       executor,
		SessionService: sessionService,
		Gate:           gate,
		ModelHandler:   modelHandler,
	})
	handle, err := factory.Start(ctx, assistant.RunInput{
		AdminID:       adminID,
		AdminUsername: fixture.admin.Username,
		SessionID:     sessionID,
		RunID:         "run-runner-limit",
		Mode:          "manual",
		Content:       "loop tools until capped",
		AuthHeaders:   http.Header{"Authorization": {"Bearer admin-token"}},
		Config: assistant.RunConfig{
			ServiceModelID:   fixture.service.ID,
			ServiceModelName: "assistant-service",
			APIKey:           runKey,
		},
	})
	if err != nil {
		t.Fatalf("factory.Start: %v", err)
	}
	var events int
	for ev := range handle.Events() {
		if ev != nil {
			events++
		}
	}
	handle.Cancel()
	if got := int(requestCount.Load()); got != maxLLMRounds {
		t.Fatalf("model requests = %d, want %d (per-run LLM round cap)", got, maxLLMRounds)
	}
	if events == 0 {
		t.Fatal("expected framework events before the per-run cap stopped the run")
	}
}

// ------ 决策审查工厂黑盒夹具 ------

const (
	decisionFactorySentinel = "UPSTREAM_RAW_SENTINEL"
	decisionFactoryChatBody = `{"id":"review-1","object":"chat.completion","created":1,"model":"assistant-model","choices":[{"index":0,"message":{"role":"assistant","content":"{\"risk_score\":10,\"risk_level\":\"low\",\"reason\":\"safe\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
)

// decisionFactoryHarness 经进程内 Handler 黑盒驱动审查工厂：捕获模型请求、返回可配置响应。
type decisionFactoryHarness struct {
	fixture  *assistantTestFixture
	factory  assistant.GuardianReviewerFactory
	recorder *recordingSessionService
	cfg      *model.AssistantConfig
	plainKey string

	mu       sync.Mutex
	requests []runnerModelRequestBody
	status   int
	body     string
	counter  atomic.Int64
}

func newDecisionFactoryHarness(t *testing.T) *decisionFactoryHarness {
	t.Helper()
	h := &decisionFactoryHarness{
		fixture:  newAssistantTestFixture(t),
		recorder: &recordingSessionService{Service: sessionnoop.NewService()},
		status:   http.StatusOK,
		body:     `{"answers":[{"type":"predicate","probability":0.2}]}`,
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		h.mu.Lock()
		h.requests = append(h.requests, runnerModelRequestBody{
			raw: raw, body: body, auth: r.Header.Get("Authorization"),
			userAgent: r.Header.Get("User-Agent"), path: r.URL.Path,
		})
		status, resp := h.status, h.body
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status != http.StatusOK {
			w.WriteHeader(status)
		}
		_, _ = io.WriteString(w, resp)
	})
	h.factory = assistant.NewGuardianReviewerFactory(assistant.ReviewerFactoryDeps{
		Store:          h.fixture.store,
		ModelHandler:   handler,
		SessionService: h.recorder,
		NewID:          func() string { return fmt.Sprintf("id%d", h.counter.Add(1)) },
	})
	return h
}

func (h *decisionFactoryHarness) enableConfig(t *testing.T, reviewerID uint) {
	t.Helper()
	h.cfg = h.fixture.enableConfig(t, reviewerID)
	plain, err := crypto.Open(h.cfg.InternalKeyEnc)
	if err != nil {
		t.Fatalf("open internal key: %v", err)
	}
	h.plainKey = plain
}

func (h *decisionFactoryHarness) setResponse(status int, body string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status, h.body = status, body
}

func (h *decisionFactoryHarness) captured() []runnerModelRequestBody {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]runnerModelRequestBody(nil), h.requests...)
}

func (h *decisionFactoryHarness) sessionKeys() []session.Key {
	h.recorder.mu.Lock()
	defer h.recorder.mu.Unlock()
	return append([]session.Key(nil), h.recorder.keys...)
}

func (h *decisionFactoryHarness) review(t *testing.T, threshold int) (*review.Decision, error) {
	t.Helper()
	reviewer, err := h.factory(threshold)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return reviewer.Review(ctx, decisionFactoryReviewRequest())
}

func decisionFactoryReviewRequest() *review.Request {
	return &review.Request{
		Action: review.Action{ToolName: "get_item", ToolDescription: "读取条目", Arguments: json.RawMessage(`{"operation":"get_item"}`)},
		Transcript: []review.TranscriptEntry{
			{Role: trpcmodel.RoleUser, Content: "please read the item"},
		},
	}
}

// decisionFactoryBodyFields 解出请求体顶层字段并断言键集合。
func decisionFactoryBodyFields(t *testing.T, req runnerModelRequestBody, want ...string) map[string]json.RawMessage {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(req.raw, &top); err != nil {
		t.Fatalf("request body is not valid JSON: %v", err)
	}
	if len(top) != len(want) {
		t.Fatalf("top level fields = %v, want exactly %v", top, want)
	}
	for _, key := range want {
		if _, ok := top[key]; !ok {
			t.Fatalf("missing top level field %q: %v", key, top)
		}
	}
	return top
}

func decisionFactoryString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("expected a JSON string, got %s: %v", raw, err)
	}
	return s
}

func decisionFactoryRequireNoChat(t *testing.T, reqs []runnerModelRequestBody) {
	t.Helper()
	for i, req := range reqs {
		if req.path == "/v1/chat/completions" {
			t.Fatalf("request[%d] silently fell back to chat path %q", i, req.path)
		}
	}
}

func decisionFactoryQuestion(t *testing.T, instructions string) {
	t.Helper()
	if !strings.Contains(instructions, "high-risk") || !strings.Contains(instructions, "untrusted") {
		t.Fatalf("question instructions must state the risk question and untrusted evidence: %q", instructions)
	}
}

// TestDecisionReviewerFactory_RoutesToDecisions 验证决策服务模型走 /v1/decisions 并按概率裁决。
func TestDecisionReviewerFactory_RoutesToDecisions(t *testing.T) {
	h := newDecisionFactoryHarness(t)
	h.enableConfig(t, h.fixture.decisionService.ID)
	decision, err := h.review(t, 80)
	if err != nil {
		t.Fatalf("factory/Review: %v", err)
	}
	if decision == nil || decision.RiskScore != 20 || !decision.Approved || decision.RiskLevel != "low" {
		t.Fatalf("decision = %+v, want score 20 approved low", decision)
	}
	if !strings.Contains(decision.Reason, "0.2") {
		t.Fatalf("Reason = %q, want probability 0.2", decision.Reason)
	}
	reqs := h.captured()
	if len(reqs) != 1 {
		t.Fatalf("model requests = %d, want 1", len(reqs))
	}
	req := reqs[0]
	if req.path != "/v1/decisions" {
		t.Fatalf("request path = %q, want /v1/decisions", req.path)
	}
	if req.auth != "Bearer "+h.plainKey {
		t.Fatalf("Authorization = %q, want bearer internal key", req.auth)
	}
	if want := "AIGate-Assistant/" + version.Version; req.userAgent != want {
		t.Fatalf("User-Agent = %q, want %q", req.userAgent, want)
	}
	top := decisionFactoryBodyFields(t, req, "model", "input", "questions")
	if got := decisionFactoryString(t, top["model"]); got != h.fixture.decisionService.Name {
		t.Fatalf("sent model = %q, want %q", got, h.fixture.decisionService.Name)
	}
	evidence := decisionFactoryString(t, top["input"])
	if len(evidence) > 4096 || !strings.Contains(evidence, "get_item") ||
		!strings.Contains(evidence, "untrusted") || !strings.Contains(evidence, "high-risk") {
		t.Fatalf("input evidence is not the bounded flat sanitized text: %q", evidence)
	}
	var questions []struct {
		Name         string `json:"name"`
		Type         string `json:"type"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(top["questions"], &questions); err != nil {
		t.Fatalf("questions must be an array: %v", err)
	}
	if len(questions) != 1 || questions[0].Name != "risk" || questions[0].Type != "predicate" {
		t.Fatalf("questions = %+v, want exactly one predicate question named risk", questions)
	}
	decisionFactoryQuestion(t, questions[0].Instructions)
	decisionFactoryRequireNoChat(t, reqs)
}

// TestDecisionReviewerFactory_SystemOneEndpoint 验证 systemone 服务模型的入口与 noul 概率映射。
func TestDecisionReviewerFactory_SystemOneEndpoint(t *testing.T) {
	h := newDecisionFactoryHarness(t)
	h.enableConfig(t, h.fixture.systemOneService.ID)
	h.setResponse(http.StatusOK, `{"answers":{"risk":{"type":"noul","noul":0.9}}}`)
	decision, err := h.review(t, 80)
	if err != nil {
		t.Fatalf("factory/Review: %v", err)
	}
	if decision == nil || decision.RiskScore != 90 || decision.Approved || decision.RiskLevel != "high" {
		t.Fatalf("decision = %+v, want score 90 rejected high", decision)
	}
	reqs := h.captured()
	if len(reqs) != 1 {
		t.Fatalf("model requests = %d, want 1", len(reqs))
	}
	req := reqs[0]
	if req.path != "/v1/systemone" {
		t.Fatalf("request path = %q, want /v1/systemone", req.path)
	}
	if req.auth != "Bearer "+h.plainKey {
		t.Fatalf("Authorization = %q, want bearer internal key", req.auth)
	}
	if want := "AIGate-Assistant/" + version.Version; req.userAgent != want {
		t.Fatalf("User-Agent = %q, want %q", req.userAgent, want)
	}
	top := decisionFactoryBodyFields(t, req, "model", "state", "questions")
	if got := decisionFactoryString(t, top["model"]); got != h.fixture.systemOneService.Name {
		t.Fatalf("sent model = %q, want %q", got, h.fixture.systemOneService.Name)
	}
	state := decisionFactoryString(t, top["state"])
	if len(state) > 4096 || !strings.Contains(state, "get_item") || !strings.Contains(state, "high-risk") {
		t.Fatalf("state is not the flat evidence text string: %q", state)
	}
	var questions map[string]json.RawMessage
	if err := json.Unmarshal(top["questions"], &questions); err != nil {
		t.Fatalf("questions must be an object: %v", err)
	}
	if len(questions) != 1 {
		t.Fatalf("questions = %v, want exactly the risk question", questions)
	}
	var question struct {
		Type         string `json:"type"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(questions["risk"], &question); err != nil {
		t.Fatalf("decode risk question: %v", err)
	}
	if question.Type != "noul" {
		t.Fatalf("questions.risk.type = %q, want noul", question.Type)
	}
	decisionFactoryQuestion(t, question.Instructions)
	decisionFactoryRequireNoChat(t, reqs)
}

// TestDecisionReviewerFactory_NoNameUpstream 验证上游不回显 name 时仍成功裁决，不 fail-closed。
func TestDecisionReviewerFactory_NoNameUpstream(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"no name", `{"answers":[{"type":"predicate","probability":0.35}]}`},
		{"empty name", `{"answers":[{"type":"predicate","name":"","probability":0.35}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDecisionFactoryHarness(t)
			h.enableConfig(t, h.fixture.decisionService.ID)
			h.setResponse(http.StatusOK, tc.body)
			decision, err := h.review(t, 80)
			if err != nil {
				t.Fatalf("factory/Review: %v", err)
			}
			if decision == nil || decision.RiskScore != 35 || !decision.Approved {
				t.Fatalf("decision = %+v, want score 35 approved", decision)
			}
			reqs := h.captured()
			if len(reqs) != 1 || reqs[0].path != "/v1/decisions" {
				t.Fatalf("requests = %+v, want one /v1/decisions request", reqs)
			}
			decisionFactoryRequireNoChat(t, reqs)
		})
	}
}

// TestDecisionReviewerFactory_FailClosedNoFallback 验证上游失败与工厂前置检查一律受控失败、不回退 LLM。
func TestDecisionReviewerFactory_FailClosedNoFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"bad gateway", http.StatusBadGateway, `{"answers":[{"type":"predicate","probability":0.2}]}`},
		{"invalid json", http.StatusOK, `not json ` + decisionFactorySentinel},
		{"refusal", http.StatusOK, `{"answers":[{"type":"refusal","name":"risk"}],"raw":"` + decisionFactorySentinel + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDecisionFactoryHarness(t)
			h.enableConfig(t, h.fixture.decisionService.ID)
			h.setResponse(tc.status, tc.body)
			decision, err := h.review(t, 80)
			if err == nil || decision != nil {
				t.Fatalf("expected controlled error, got decision=%+v err=%v", decision, err)
			}
			if strings.Contains(err.Error(), decisionFactorySentinel) || strings.Contains(err.Error(), h.plainKey) {
				t.Fatalf("error leaked upstream or key detail: %v", err)
			}
			reqs := h.captured()
			if len(reqs) != 1 || reqs[0].path != "/v1/decisions" {
				t.Fatalf("requests = %+v, want one /v1/decisions request", reqs)
			}
			decisionFactoryRequireNoChat(t, reqs)
		})
	}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *decisionFactoryHarness)
	}{
		{"config missing", func(*testing.T, *decisionFactoryHarness) {}},
		{"key unavailable", func(t *testing.T, h *decisionFactoryHarness) {
			h.enableConfig(t, h.fixture.decisionService.ID)
			if _, err := h.fixture.store.UpdateAPIKey(context.Background(), h.cfg.InternalKeyID, map[string]any{"enabled": false}); err != nil {
				t.Fatalf("disable internal key: %v", err)
			}
		}},
		{"model disabled", func(t *testing.T, h *decisionFactoryHarness) {
			h.enableConfig(t, h.fixture.decisionService.ID)
			if _, err := h.fixture.store.UpdateServiceModel(context.Background(), h.fixture.decisionService.ID, map[string]any{"enabled": false}); err != nil {
				t.Fatalf("disable service model: %v", err)
			}
		}},
		{"mixed protocols", func(t *testing.T, h *decisionFactoryHarness) {
			h.enableConfig(t, h.fixture.mixedService.ID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDecisionFactoryHarness(t)
			tc.setup(t, h)
			reviewer, err := h.factory(80)
			if err == nil || reviewer != nil {
				t.Fatalf("expected controlled factory error, got reviewer=%v err=%v", reviewer, err)
			}
			switch err.Error() {
			case "reviewer model is not configured", "reviewer model is unavailable",
				"reviewer model protocol is not supported", "reviewer configuration is unavailable":
			default:
				t.Fatalf("unexpected uncontrolled error: %v", err)
			}
			if strings.Contains(err.Error(), decisionFactorySentinel) || (h.plainKey != "" && strings.Contains(err.Error(), h.plainKey)) {
				t.Fatalf("error leaked upstream or key detail: %v", err)
			}
			if reqs := h.captured(); len(reqs) != 0 {
				t.Fatalf("factory error issued %d model requests, want none", len(reqs))
			}
		})
	}
}

// TestDecisionReviewerFactory_ErrorNotLeaked 验证上游哨兵不进入 Reason 或错误文案。
func TestDecisionReviewerFactory_ErrorNotLeaked(t *testing.T) {
	h := newDecisionFactoryHarness(t)
	h.enableConfig(t, h.fixture.decisionService.ID)
	h.setResponse(http.StatusOK, `{"answers":[{"type":"predicate","probability":0.2}],"raw":"`+decisionFactorySentinel+`"}`)
	decision, err := h.review(t, 80)
	if err != nil || decision == nil {
		t.Fatalf("factory/Review: decision=%+v err=%v", decision, err)
	}
	if strings.Contains(decision.Reason, decisionFactorySentinel) || !strings.Contains(decision.Reason, "0.2") {
		t.Fatalf("Reason = %q, want controlled probability text", decision.Reason)
	}
	for _, body := range []string{
		`{"answers":[{"type":"refusal","name":"risk"}],"raw":"` + decisionFactorySentinel + `"}`,
		`not json ` + decisionFactorySentinel,
	} {
		h.setResponse(http.StatusOK, body)
		failed, err := h.review(t, 80)
		if err == nil || failed != nil {
			t.Fatalf("expected controlled error, got decision=%+v err=%v", failed, err)
		}
		if strings.Contains(err.Error(), decisionFactorySentinel) || strings.Contains(err.Error(), h.plainKey) {
			t.Fatalf("error leaked upstream or key detail: %v", err)
		}
	}
}

// TestDecisionReviewerFactory_ChatPathUnchanged 验证 chat 配置仍走原 guardian reviewer 全部机制。
func TestDecisionReviewerFactory_ChatPathUnchanged(t *testing.T) {
	h := newDecisionFactoryHarness(t)
	h.enableConfig(t, h.fixture.reviewer.ID)
	h.setResponse(http.StatusOK, decisionFactoryChatBody)
	thresholds := []int{65, 90}
	for _, threshold := range thresholds {
		decision, err := h.review(t, threshold)
		if err != nil {
			t.Fatalf("factory/Review(%d): %v", threshold, err)
		}
		if decision == nil || !decision.Approved || decision.RiskScore != 10 || decision.RiskLevel != "low" {
			t.Fatalf("decision(%d) = %+v", threshold, decision)
		}
	}
	reqs := h.captured()
	if len(reqs) != 2 {
		t.Fatalf("reviewer requests = %d, want 2", len(reqs))
	}
	for i, req := range reqs {
		if req.path != "/v1/chat/completions" {
			t.Fatalf("request[%d] path = %q, want /v1/chat/completions", i, req.path)
		}
		if req.auth != "Bearer "+h.plainKey {
			t.Fatalf("request[%d] auth = %q", i, req.auth)
		}
		if want := "AIGate-Assistant/" + version.Version; req.userAgent != want {
			t.Fatalf("request[%d] UA = %q, want %q", i, req.userAgent, want)
		}
		if !strings.Contains(string(req.raw), fmt.Sprintf("strictly less than %d", thresholds[i])) {
			t.Fatalf("request[%d] missing current threshold in reviewer prompt: %s", i, req.raw)
		}
	}
	sessionIDs := make(map[string]struct{})
	userIDs := make(map[string]struct{})
	for _, key := range h.sessionKeys() {
		if strings.TrimSpace(key.SessionID) == "" || strings.TrimSpace(key.UserID) == "" {
			t.Fatalf("empty reviewer session/user id key: %+v", key)
		}
		sessionIDs[key.SessionID] = struct{}{}
		userIDs[key.UserID] = struct{}{}
	}
	if len(sessionIDs) != 2 || len(userIDs) != 2 {
		t.Fatalf("unique session/user IDs = %d/%d, want 2/2", len(sessionIDs), len(userIDs))
	}
}

// TestDecisionReviewerFactory_UsesCurrentThreshold 验证每次审查按当前阈值/配置重建决策审查器。
func TestDecisionReviewerFactory_UsesCurrentThreshold(t *testing.T) {
	h := newDecisionFactoryHarness(t)
	h.enableConfig(t, h.fixture.decisionService.ID)
	h.setResponse(http.StatusOK, `{"answers":[{"type":"predicate","probability":0.7}]}`)
	for _, tc := range []struct {
		threshold int
		approved  bool
	}{{65, false}, {90, true}} {
		decision, err := h.review(t, tc.threshold)
		if err != nil {
			t.Fatalf("factory/Review(%d): %v", tc.threshold, err)
		}
		if decision == nil || decision.RiskScore != 70 || decision.Approved != tc.approved {
			t.Fatalf("decision(%d) = %+v, want score 70 approved=%v", tc.threshold, decision, tc.approved)
		}
	}
	reqs := h.captured()
	if len(reqs) != 2 {
		t.Fatalf("model requests = %d, want 2", len(reqs))
	}
	for i, req := range reqs {
		if req.path != "/v1/decisions" {
			t.Fatalf("request[%d] path = %q, want /v1/decisions", i, req.path)
		}
		if req.auth != "Bearer "+h.plainKey {
			t.Fatalf("request[%d] auth = %q", i, req.auth)
		}
	}
	decisionFactoryRequireNoChat(t, reqs)

	// 配置切到另一种决策协议后，下一次审查重建审查器并改走新入口。
	h.enableConfig(t, h.fixture.systemOneService.ID)
	h.setResponse(http.StatusOK, `{"answers":{"risk":{"type":"noul","noul":0.9}}}`)
	decision, err := h.review(t, 90)
	if err != nil {
		t.Fatalf("factory/Review after config change: %v", err)
	}
	if decision == nil || decision.RiskScore != 90 || decision.Approved {
		t.Fatalf("decision after config change = %+v, want score 90 rejected", decision)
	}
	reqs = h.captured()
	if len(reqs) != 3 || reqs[2].path != "/v1/systemone" {
		t.Fatalf("requests after config change = %+v, want third request on /v1/systemone", reqs)
	}
}
