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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	trpcevent "trpc.group/trpc-go/trpc-agent-go/event"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"gorm.io/gorm"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/openapispec"
)

// ------ 测试夹具与辅助 ------

func runtimeTestCatalog() *assistant.Catalog {
	getOp := assistant.OpMeta{
		ID:       "get_item",
		Method:   "get",
		Path:     "/admin/items/{id}",
		Summary:  "读取条目",
		Group:    "items",
		ReadOnly: true,
		Params:   []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
	}
	putOp := assistant.OpMeta{
		ID:      "update_item",
		Method:  "put",
		Path:    "/admin/items/{id}",
		Summary: "更新条目",
		Group:   "items",
		Params:  []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
		Body: &openapispec.OpenAPIBody{
			Properties:    []string{"name"},
			PropertyTypes: map[string]string{"name": "string"},
		},
	}
	return &assistant.Catalog{
		Groups: []assistant.Group{{Name: "items", Tools: []assistant.OpMeta{getOp, putOp}}},
		Ops:    map[string]assistant.OpMeta{"get_item": getOp, "update_item": putOp},
	}
}

// runtimeToolState 记录受限工具 GET 的认证头与路径。
type runtimeToolState struct {
	mu    sync.Mutex
	auth  string
	paths []string
	hits  int
}

func (s *runtimeToolState) snapshot() (string, []string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auth, append([]string(nil), s.paths...), s.hits
}

func newRuntimeToolMux() (http.Handler, *runtimeToolState) {
	state := &runtimeToolState{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		state.auth = r.Header.Get("Authorization")
		state.paths = append(state.paths, r.URL.Path)
		state.hits++
		state.mu.Unlock()
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/admin/items/") {
			http.NotFound(w, r)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/admin/items/")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":%s,"name":"old"}`, id)
	})
	return handler, state
}

// fakeRunHandle 是测试用 RunHandle：Cancel 幂等并关闭事件管道。
type fakeRunHandle struct {
	events   chan *trpcevent.Event
	once     sync.Once
	cancelFn func()
}

func (h *fakeRunHandle) Events() <-chan *trpcevent.Event { return h.events }

func (h *fakeRunHandle) Cancel() {
	h.once.Do(func() {
		if h.cancelFn != nil {
			h.cancelFn()
		}
	})
}

func newBlockingFakeHandle() *fakeRunHandle {
	h := &fakeRunHandle{events: make(chan *trpcevent.Event)}
	h.cancelFn = func() { close(h.events) }
	return h
}

// fakeRunnerFactory 记录 Start 入参并委托可替换的 startFn。
type fakeRunnerFactory struct {
	mu      sync.Mutex
	starts  int
	inputs  []assistant.RunInput
	infos   []assistant.RunInfo
	startFn func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error)
}

func (f *fakeRunnerFactory) Start(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error) {
	f.mu.Lock()
	f.starts++
	f.inputs = append(f.inputs, in)
	info, _ := assistant.RunInfoFrom(ctx)
	f.infos = append(f.infos, info)
	fn := f.startFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, in)
	}
	return newBlockingFakeHandle(), nil
}

func (f *fakeRunnerFactory) setStartFn(fn func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error)) {
	f.mu.Lock()
	f.startFn = fn
	f.mu.Unlock()
}

func (f *fakeRunnerFactory) snapshot() (int, []assistant.RunInput, []assistant.RunInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts, append([]assistant.RunInput(nil), f.inputs...), append([]assistant.RunInfo(nil), f.infos...)
}

func newStaticRunnerFactory(events ...*trpcevent.Event) *fakeRunnerFactory {
	return &fakeRunnerFactory{startFn: func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error) {
		ch := make(chan *trpcevent.Event, len(events))
		for _, ev := range events {
			ch <- ev
		}
		close(ch)
		return &fakeRunHandle{events: ch}, nil
	}}
}

type runtimeTestEnv struct {
	fixture *assistantTestFixture
	runtime *assistant.Runtime
	catalog *assistant.Catalog
	tool    *runtimeToolState
	factory *fakeRunnerFactory
}

type runtimeTestOption func(*assistant.RuntimeDeps)

func newRuntimeTestEnv(t *testing.T, factory *fakeRunnerFactory, modelHandler http.Handler, opts ...runtimeTestOption) *runtimeTestEnv {
	t.Helper()
	fixture := newAssistantTestFixture(t)
	catalog := runtimeTestCatalog()
	toolMux, toolState := newRuntimeToolMux()
	if factory == nil {
		factory = &fakeRunnerFactory{}
	}
	if modelHandler == nil {
		modelHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unexpected model request", http.StatusInternalServerError)
		})
	}
	deps := assistant.RuntimeDeps{
		Store:                fixture.store,
		Catalog:              catalog,
		ModelHandler:         modelHandler,
		ToolHandler:          toolMux,
		RunnerFactory:        factory,
		CancelPollInterval:   10 * time.Millisecond,
		LeaseRenewInterval:   100 * time.Millisecond,
		ApprovalPollInterval: 10 * time.Millisecond,
	}
	for _, opt := range opts {
		opt(&deps)
	}
	rt, err := assistant.NewRuntime(deps)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	return &runtimeTestEnv{fixture: fixture, runtime: rt, catalog: catalog, tool: toolState, factory: factory}
}

func runtimeChunkEvent(text string) *trpcevent.Event {
	return &trpcevent.Event{Response: &trpcmodel.Response{
		Object:    trpcmodel.ObjectTypeChatCompletionChunk,
		IsPartial: true,
		Choices: []trpcmodel.Choice{{
			Delta: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: text},
		}},
	}}
}

func runtimeFinalToolCallEvent(callID, toolName, args string) *trpcevent.Event {
	return &trpcevent.Event{Response: &trpcmodel.Response{
		Object: trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{
			Message: trpcmodel.Message{
				Role: trpcmodel.RoleAssistant,
				ToolCalls: []trpcmodel.ToolCall{{
					ID:   callID,
					Type: "function",
					Function: trpcmodel.FunctionDefinitionParam{
						Name:      toolName,
						Arguments: []byte(args),
					},
				}},
			},
		}},
	}}
}

func runtimeToolResultEvent(callID, toolName, content string) *trpcevent.Event {
	return &trpcevent.Event{Response: &trpcmodel.Response{
		Object: trpcmodel.ObjectTypeToolResponse,
		Choices: []trpcmodel.Choice{{
			Message: trpcmodel.Message{
				Role:     trpcmodel.RoleTool,
				ToolID:   callID,
				ToolName: toolName,
				Content:  content,
			},
		}},
	}}
}

func runtimePreprocessEvent() *trpcevent.Event {
	return &trpcevent.Event{Response: &trpcmodel.Response{Object: "preprocessing.basic"}}
}

func runtimeCompletionEvent() *trpcevent.Event {
	return &trpcevent.Event{Response: &trpcmodel.Response{Object: trpcmodel.ObjectTypeRunnerCompletion, Done: true}}
}

func runtimeErrorEvent(errorType, message string) *trpcevent.Event {
	return &trpcevent.Event{Response: &trpcmodel.Response{
		Object: trpcmodel.ObjectTypeError,
		Done:   true,
		Error:  &trpcmodel.ResponseError{Type: errorType, Message: message},
	}}
}

func waitForRunEvent(t *testing.T, broker *assistant.Broker, runID, eventType string) []assistant.Event {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last []assistant.Event
	for {
		events, err := broker.Replay(context.Background(), runID, 0)
		if err == nil {
			last = events
			for _, ev := range events {
				if ev.Type == eventType {
					return events
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for run event %q for %s (events=%+v, err=%v)", eventType, runID, last, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func runtimeEventTypes(events []assistant.Event) []string {
	types := make([]string, 0, len(events))
	for _, ev := range events {
		types = append(types, ev.Type)
	}
	return types
}

func runtimeDecodePayload(t *testing.T, ev assistant.Event, dst any) {
	t.Helper()
	if err := json.Unmarshal(ev.Payload, dst); err != nil {
		t.Fatalf("decode %s payload %s: %v", ev.Type, ev.Payload, err)
	}
}

func runtimeApplyAuth() http.Header {
	return http.Header{"Authorization": []string{"Bearer admin-token"}}
}

func runtimeCreateSession(t *testing.T, store *model.Store, adminID uint, title, mode, sessionID string) {
	t.Helper()
	if _, err := store.CreateAssistantSession(context.Background(), adminID, title, mode, sessionID); err != nil {
		t.Fatalf("create session %s: %v", sessionID, err)
	}
}

func runtimeClaimRun(t *testing.T, store *model.Store, adminID uint, sessionID, runID, mode string, now time.Time) {
	t.Helper()
	if _, err := store.ClaimAssistantRun(context.Background(), sessionID, adminID, runID, mode, "test-instance", now); err != nil {
		t.Fatalf("claim run %s: %v", runID, err)
	}
}

func runtimeAppendSessionEvent(t *testing.T, store *model.Store, sessionID string, ev *trpcevent.Event) {
	t.Helper()
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal session event: %v", err)
	}
	if err := store.AppendAssistantSessionEvent(context.Background(), sessionID, raw); err != nil {
		t.Fatalf("append session event: %v", err)
	}
}

func runtimeStartRun(t *testing.T, env *runtimeTestEnv, adminID uint, sessionID, content string) *assistant.StartRunResult {
	t.Helper()
	res, err := env.runtime.Service.StartRun(context.Background(), adminID, sessionID, content, runtimeApplyAuth())
	if err != nil {
		t.Fatalf("StartRun(%s): %v", sessionID, err)
	}
	return res
}

// runtimeSafeWriter 是并发安全的 ResponseWriter（测试 SSE 在写响应头后取消）。
type runtimeSafeWriter struct {
	mu       sync.Mutex
	header   http.Header
	status   int
	buf      bytes.Buffer
	started  chan struct{}
	startOne sync.Once
}

func newRuntimeSafeWriter() *runtimeSafeWriter {
	return &runtimeSafeWriter{header: make(http.Header), started: make(chan struct{})}
}

func (w *runtimeSafeWriter) Header() http.Header { return w.header }

func (w *runtimeSafeWriter) WriteHeader(status int) {
	w.mu.Lock()
	if w.status == 0 {
		w.status = status
	}
	w.mu.Unlock()
	w.startOne.Do(func() { close(w.started) })
}

func (w *runtimeSafeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *runtimeSafeWriter) Flush() {}

func (w *runtimeSafeWriter) statusCode() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

func (w *runtimeSafeWriter) contentType() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.header.Get("Content-Type")
}

// ------ 配置 ------

func TestRuntimeConfigDefaultsAndUpdateValidation(t *testing.T) {
	env := newRuntimeTestEnv(t, nil, nil)
	ctx := context.Background()
	fixture := env.fixture
	service := env.runtime.Service

	view, err := service.Config(ctx)
	if err != nil {
		t.Fatalf("Config defaults: %v", err)
	}

	if view.Enabled || view.Ready || view.ServiceModelID != 0 {
		t.Fatalf("default config view = %+v", view)
	}
	if view.ReadyReason != assistant.ErrServiceDisabled.Error() {
		t.Fatalf("default ready reason = %q", view.ReadyReason)
	}

	invalidCases := []struct {
		name    string
		input   assistant.ConfigInput
		wantSub string
	}{
		{
			name: "service_model_required",
			input: assistant.ConfigInput{
				Enabled: true, RiskThreshold: 70, ApprovalTimeoutSeconds: 600,
			},
			wantSub: "service_model_id",
		},
		{
			name: "service_model_not_chat",
			input: assistant.ConfigInput{
				Enabled: true, ServiceModelID: fixture.embeddingService.ID, RiskThreshold: 70, ApprovalTimeoutSeconds: 600,
			},
			wantSub: "chat mode",
		},
		{
			name: "reviewer_anthropic_rejected",
			input: assistant.ConfigInput{
				Enabled: true, ServiceModelID: fixture.service.ID, ReviewerServiceModelID: fixture.anthropicService.ID,
				RiskThreshold: 70, ApprovalTimeoutSeconds: 600,
			},
			wantSub: "OpenAI Chat Completions",
		},
		{
			name: "risk_threshold_out_of_range",
			input: assistant.ConfigInput{
				Enabled: true, ServiceModelID: fixture.service.ID, RiskThreshold: 101, ApprovalTimeoutSeconds: 600,
			},
			wantSub: "risk_threshold",
		},
		{
			name: "approval_timeout_out_of_range",
			input: assistant.ConfigInput{
				Enabled: true, ServiceModelID: fixture.service.ID, RiskThreshold: 70, ApprovalTimeoutSeconds: 10,
			},
			wantSub: "approval_timeout_seconds",
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := service.UpdateConfig(ctx, fixture.admin.ID, tc.input)
			if !errors.Is(err, assistant.ErrConfigInvalid) {
				t.Fatalf("UpdateConfig error = %v, want ErrConfigInvalid", err)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("UpdateConfig error = %v, want contains %q", err, tc.wantSub)
			}
		})
	}

	validInput := assistant.ConfigInput{
		Enabled: true, ServiceModelID: fixture.service.ID, ReviewerServiceModelID: fixture.reviewer.ID,
		RiskThreshold: 70, ApprovalTimeoutSeconds: 600,
	}
	updated, err := service.UpdateConfig(ctx, fixture.admin.ID, validInput)
	if err != nil {
		t.Fatalf("UpdateConfig valid: %v", err)
	}
	if !updated.Enabled || !updated.Ready || updated.ReadyReason != "" {
		t.Fatalf("updated view readiness = %+v", updated)
	}
	if updated.ServiceModelName != fixture.service.Name || updated.ReviewerServiceModelName != fixture.reviewer.Name {
		t.Fatalf("updated model names = %q/%q", updated.ServiceModelName, updated.ReviewerServiceModelName)
	}
	if !updated.ServiceModelValid || !updated.ReviewerServiceModelValid {
		t.Fatalf("updated model validity = %+v", updated)
	}
	if updated.Version != 1 || updated.UpdatedBy != fixture.admin.ID || updated.UpdatedByUsername != fixture.admin.Username {
		t.Fatalf("updated metadata = version=%d updatedBy=%d username=%q", updated.Version, updated.UpdatedBy, updated.UpdatedByUsername)
	}
	if updated.InternalKey.ID == 0 || updated.InternalKey.Prefix == "" || !updated.InternalKey.Ready ||
		updated.InternalKey.Status != "ready" || updated.InternalKey.OwnerUsername != fixture.admin.Username {
		t.Fatalf("updated internal key view = %+v", updated.InternalKey)
	}
	cfgRow, err := fixture.store.GetAssistantConfig(ctx)
	if err != nil {
		t.Fatalf("GetAssistantConfig: %v", err)
	}
	plainKey, err := crypto.Open(cfgRow.InternalKeyEnc)
	if err != nil || plainKey == "" {
		t.Fatalf("open internal key: %v", err)
	}
	viewJSON, _ := json.Marshal(updated)
	if strings.Contains(string(viewJSON), plainKey) || strings.Contains(string(viewJSON), cfgRow.InternalKeyEnc) {
		t.Fatalf("config view leaked internal key: %s", viewJSON)
	}
	if ready, _ := fixture.store.AssistantKeyReady(ctx, cfgRow); !ready {
		t.Fatal("saved config internal key is not ready")
	}

	// 并发保存：允许串行双成功或一个版本冲突；冲突必须保持 model.ErrAssistantConfigConflict。
	var wg sync.WaitGroup
	barrier := make(chan struct{})
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-barrier
			_, errs[idx] = service.UpdateConfig(ctx, fixture.admin.ID, validInput)
		}(i)
	}
	close(barrier)
	wg.Wait()
	successes := 0
	for _, err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, model.ErrAssistantConfigConflict):
			// 版本冲突原样上抛。
		default:
			t.Fatalf("concurrent UpdateConfig unexpected error: %v", err)
		}
	}
	if successes == 0 {
		t.Fatalf("concurrent UpdateConfig had no success: %v", errs)
	}

	disabled, err := service.UpdateConfig(ctx, fixture.admin.ID, assistant.ConfigInput{
		Enabled: false, ServiceModelID: fixture.service.ID, ReviewerServiceModelID: fixture.reviewer.ID,
		RiskThreshold: 70, ApprovalTimeoutSeconds: 600,
	})
	if err != nil {
		t.Fatalf("UpdateConfig disabled: %v", err)
	}
	if disabled.Enabled || disabled.Ready || disabled.ReadyReason != assistant.ErrServiceDisabled.Error() {
		t.Fatalf("disabled config view = %+v", disabled)
	}
	if disabled.InternalKey.ID != updated.InternalKey.ID {
		t.Fatalf("disabled config changed key id: %d -> %d", updated.InternalKey.ID, disabled.InternalKey.ID)
	}
}

// TestRuntimeConfigViewDecisionReviewerName 验证决策审查模型在配置视图中带出名字且保持就绪。
func TestRuntimeConfigViewDecisionReviewerName(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	fixture := env.fixture
	fixture.enableConfig(t, fixture.decisionService.ID)
	view, err := env.runtime.Service.Config(context.Background())
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if view.ReviewerServiceModelName != fixture.decisionService.Name {
		t.Fatalf("reviewer service model name = %q, want %q", view.ReviewerServiceModelName, fixture.decisionService.Name)
	}
	if !view.Ready || !view.InternalKey.Ready || view.ReadyReason != "" {
		t.Fatalf("decision reviewer config view readiness = %+v", view)
	}
}

// TestRuntimeConfigReviewerAllowsProtocolSetContainingOpenAI 钉住审查模型协议白名单为「包含即可」：
// 候选协议集合同时含 openai-completions 与其他协议时仍有效。
func TestRuntimeConfigReviewerAllowsProtocolSetContainingOpenAI(t *testing.T) {
	env := newRuntimeTestEnv(t, nil, nil)
	fixture := env.fixture
	ctx := context.Background()
	view, err := env.runtime.Service.UpdateConfig(ctx, fixture.admin.ID, assistant.ConfigInput{
		Enabled: true, ServiceModelID: fixture.service.ID, ReviewerServiceModelID: fixture.mixedReviewer.ID,
		RiskThreshold: 70, ApprovalTimeoutSeconds: 600,
	})
	if err != nil {
		t.Fatalf("UpdateConfig with mixed reviewer: %v", err)
	}
	if !view.ReviewerServiceModelValid || view.ReviewerServiceModelProblem != "" {
		t.Fatalf("mixed reviewer validity = valid:%v problem:%q", view.ReviewerServiceModelValid, view.ReviewerServiceModelProblem)
	}
	if !view.Ready {
		t.Fatalf("config with mixed reviewer not ready: %q", view.ReadyReason)
	}
}

// ------ 运行校验 ------

func TestRuntimeStartRunValidationMatrix(t *testing.T) {
	t.Run("invalid_content", func(t *testing.T) {
		env := newRuntimeTestEnv(t, nil, nil)
		if _, err := env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, "", "   ", runtimeApplyAuth()); !errors.Is(err, assistant.ErrMessageInvalid) {
			t.Fatalf("empty content error = %v", err)
		}
		oversize := strings.Repeat("a", 16*1024+1)
		if _, err := env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, "", oversize, runtimeApplyAuth()); !errors.Is(err, assistant.ErrMessageInvalid) {
			t.Fatalf("oversize content error = %v", err)
		}
	})
	t.Run("disabled", func(t *testing.T) {
		env := newRuntimeTestEnv(t, nil, nil)
		sessionID := "disabled-session"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sessionID)
		if _, err := env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, sessionID, "hello", runtimeApplyAuth()); !errors.Is(err, assistant.ErrServiceDisabled) {
			t.Fatalf("disabled StartRun error = %v", err)
		}
	})
	t.Run("not_ready", func(t *testing.T) {
		env := newRuntimeTestEnv(t, nil, nil)
		cfg := env.fixture.enableConfig(t, 0)
		if _, err := env.fixture.store.UpdateAPIKey(context.Background(), cfg.InternalKeyID, map[string]any{"enabled": false}); err != nil {
			t.Fatalf("disable internal key: %v", err)
		}
		sessionID := "not-ready-session"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sessionID)
		if _, err := env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, sessionID, "hello", runtimeApplyAuth()); !errors.Is(err, assistant.ErrServiceNotReady) {
			t.Fatalf("not-ready StartRun error = %v", err)
		}
		view, err := env.runtime.Service.Config(context.Background())
		if err != nil {
			t.Fatalf("Config: %v", err)
		}
		if view.Ready || view.InternalKey.Ready || view.ReadyReason == "" {
			t.Fatalf("not-ready config view = %+v", view)
		}
	})
	t.Run("foreign_session", func(t *testing.T) {
		env := newRuntimeTestEnv(t, nil, nil)
		env.fixture.enableConfig(t, 0)
		sessionID := "foreign-session"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin2.ID, "", "manual", sessionID)
		if _, err := env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, sessionID, "hello", runtimeApplyAuth()); !errors.Is(err, model.ErrAssistantNotFound) {
			t.Fatalf("foreign session StartRun error = %v", err)
		}
	})
	t.Run("active_run", func(t *testing.T) {
		env := newRuntimeTestEnv(t, nil, nil)
		env.fixture.enableConfig(t, 0)
		sessionID := "active-session"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sessionID)
		runtimeClaimRun(t, env.fixture.store, env.fixture.admin.ID, sessionID, "run-existing", "manual", time.Now().UTC())
		_, err := env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, sessionID, "hello", runtimeApplyAuth())
		if !errors.Is(err, model.ErrAssistantRunActive) || !errors.Is(err, assistant.ErrRunInProgress) {
			t.Fatalf("active StartRun error = %v", err)
		}
	})
	t.Run("per_admin_limit", func(t *testing.T) {
		env := newRuntimeTestEnv(t, nil, nil)
		env.fixture.enableConfig(t, 0)
		now := time.Now().UTC()
		for i := 0; i < 2; i++ {
			sid := "limit-existing-session-" + fmt.Sprint(i)
			runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sid)
			runtimeClaimRun(t, env.fixture.store, env.fixture.admin.ID, sid, "limit-run-"+fmt.Sprint(i), "manual", now)
		}
		target := "limit-target-session"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", target)
		if _, err := env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, target, "hello", runtimeApplyAuth()); !errors.Is(err, assistant.ErrRunLimitReached) {
			t.Fatalf("per-admin limit StartRun error = %v", err)
		}
		if starts, _, _ := env.factory.snapshot(); starts != 0 {
			t.Fatalf("factory started %d runs despite limit", starts)
		}
	})
	t.Run("global_limit", func(t *testing.T) {
		env := newRuntimeTestEnv(t, nil, nil)
		env.fixture.enableConfig(t, 0)
		now := time.Now().UTC()
		for i := 0; i < 16; i++ {
			sid := "global-limit-session-" + fmt.Sprint(i)
			runtimeCreateSession(t, env.fixture.store, env.fixture.admin2.ID, "", "manual", sid)
			runtimeClaimRun(t, env.fixture.store, env.fixture.admin2.ID, sid, "global-limit-run-"+fmt.Sprint(i), "manual", now)
		}
		target := "global-limit-target"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", target)
		if _, err := env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, target, "hello", runtimeApplyAuth()); !errors.Is(err, assistant.ErrRunLimitReached) {
			t.Fatalf("global limit StartRun error = %v", err)
		}
	})
}

func TestRuntimeStartRunSuccessSnapshotTitleAndCompletion(t *testing.T) {
	factory := newStaticRunnerFactory(runtimeCompletionEvent())
	env := newRuntimeTestEnv(t, factory, nil)
	cfg := env.fixture.enableConfig(t, 0)
	plainKey, err := crypto.Open(cfg.InternalKeyEnc)
	if err != nil {
		t.Fatalf("open key: %v", err)
	}
	sessionID := "success-session"
	runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "auto_review", sessionID)
	content := "sk-ag-SENTINELTOKEN1234567890 " + strings.Repeat("管理", 50)
	res := runtimeStartRun(t, env, env.fixture.admin.ID, sessionID, content)
	if res == nil || res.RunID == "" || !strings.HasPrefix(res.RunID, "run_") {
		t.Fatalf("StartRunResult = %+v", res)
	}
	if res.Mode != "auto_review" {
		t.Fatalf("StartRunResult.Mode = %q, want auto_review", res.Mode)
	}
	starts, inputs, infos := factory.snapshot()
	if starts != 1 || len(inputs) != 1 || len(infos) != 1 {
		t.Fatalf("factory starts/inputs/infos = %d/%d/%d", starts, len(inputs), len(infos))
	}
	in := inputs[0]
	if in.AdminID != env.fixture.admin.ID || in.AdminUsername != env.fixture.admin.Username ||
		in.SessionID != sessionID || in.RunID != res.RunID || in.Mode != "auto_review" || in.Content != content {
		t.Fatalf("RunInput = %+v", in)
	}
	if in.AuthHeaders.Get("Authorization") != "Bearer admin-token" {
		t.Fatalf("RunInput auth headers = %v", in.AuthHeaders)
	}
	if in.Config.ServiceModelID != env.fixture.service.ID || in.Config.ServiceModelName != env.fixture.service.Name ||
		in.Config.ReviewerServiceModelName != env.fixture.service.Name ||
		in.Config.RiskThreshold != 70 || in.Config.ApprovalTimeoutSeconds != 600 ||
		in.Config.APIKey != plainKey {
		t.Fatalf("RunConfig = %+v", in.Config)
	}
	info := infos[0]
	if info.AdminID != env.fixture.admin.ID || info.SessionID != sessionID || info.RunID != res.RunID ||
		info.Mode != "auto_review" || info.AuthHeaders.Get("Authorization") != "Bearer admin-token" {
		t.Fatalf("RunInfo ctx = %+v", info)
	}
	session, err := env.fixture.store.GetAssistantSession(context.Background(), env.fixture.admin.ID, sessionID)
	if err != nil {
		t.Fatalf("GetAssistantSession: %v", err)
	}
	if strings.TrimSpace(session.Title) == "" {
		t.Fatal("session title was not generated")
	}
	if utf8.RuneCountInString(session.Title) > 40 {
		t.Fatalf("session title exceeds 40 runes: %q", session.Title)
	}
	if strings.Contains(session.Title, "sk-ag-SENTINELTOKEN1234567890") || !strings.Contains(session.Title, "[REDACTED]") {
		t.Fatalf("session title not sanitized: %q", session.Title)
	}
	if strings.TrimSpace(session.Title) != session.Title {
		t.Fatalf("session title has surrounding whitespace: %q", session.Title)
	}
	events := waitForRunEvent(t, env.runtime.Broker, res.RunID, assistant.EventTypeDone)
	if got, want := runtimeEventTypes(events), []string{assistant.EventTypeDone}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("run events = %v, want %v", got, want)
	}
	var done assistant.DonePayload
	runtimeDecodePayload(t, events[0], &done)
	if done.Status != model.AssistantRunStatusCompleted {
		t.Fatalf("done status = %q", done.Status)
	}
	if _, err := env.runtime.Service.ActiveRun(context.Background(), env.fixture.admin.ID, sessionID); !errors.Is(err, assistant.ErrNoActiveRun) {
		t.Fatalf("ActiveRun after completion err = %v, want ErrNoActiveRun", err)
	}
}

func TestRuntimeEventMappingSanitizationPersistenceAndSecretOnce(t *testing.T) {
	const (
		messageToken = "sk-ag-MESSAGELEAK1234567890"
		toolToken    = "sk-ag-TOOLLEAK1234567890"
		passwordSent = "SENTINEL_PASSWORD_VALUE"
		callID       = "call-1"
	)
	events := []*trpcevent.Event{
		runtimeChunkEvent("hello " + messageToken),
		runtimeFinalToolCallEvent(callID, "aigate_items", `{"operation":"update_item","arguments":{"path":{"id":1},"body":{"name":"new","password":"`+passwordSent+`"}}}`),
		runtimeFinalToolCallEvent(callID, "aigate_items", `{"operation":"update_item","arguments":{"path":{"id":1},"body":{"name":"new","password":"`+passwordSent+`"}}}`),
		runtimeToolResultEvent(callID, "aigate_items", `{"ok":false,"error":"failed `+toolToken+`"}`),
		runtimeToolResultEvent(callID, "aigate_items", `{"ok":false,"error":"failed `+toolToken+`"}`),
		runtimePreprocessEvent(),
		runtimeCompletionEvent(),
	}
	factory := newStaticRunnerFactory(events...)
	env := newRuntimeTestEnv(t, factory, nil)
	env.fixture.enableConfig(t, 0)
	sessionID := "mapping-session"
	runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "auto_review", sessionID)
	res := runtimeStartRun(t, env, env.fixture.admin.ID, sessionID, "map events")
	persisted := waitForRunEvent(t, env.runtime.Broker, res.RunID, assistant.EventTypeDone)
	wantTypes := []string{
		assistant.EventTypeMessageDelta,
		assistant.EventTypeToolCall,
		assistant.EventTypeToolResult,
		assistant.EventTypeDone,
	}
	gotTypes := runtimeEventTypes(persisted)
	if len(gotTypes) != len(wantTypes) {
		t.Fatalf("event types = %v, want %v", gotTypes, wantTypes)
	}
	for i := range wantTypes {
		if gotTypes[i] != wantTypes[i] {
			t.Fatalf("event types = %v, want %v", gotTypes, wantTypes)
		}
	}
	var delta assistant.MessageDeltaPayload
	runtimeDecodePayload(t, persisted[0], &delta)
	if !strings.Contains(delta.Content, "[REDACTED]") || strings.Contains(delta.Content, messageToken) {
		t.Fatalf("message_delta not sanitized: %+v", delta)
	}
	var toolCall assistant.ToolCallPayload
	runtimeDecodePayload(t, persisted[1], &toolCall)
	if toolCall.ToolCallID != callID || toolCall.ToolName != "aigate_items" || toolCall.Operation != "update_item" {
		t.Fatalf("tool_call payload = %+v", toolCall)
	}
	if strings.Contains(string(toolCall.Arguments), passwordSent) {
		t.Fatalf("tool_call arguments leaked password: %s", toolCall.Arguments)
	}
	var args map[string]any
	if err := json.Unmarshal(toolCall.Arguments, &args); err != nil {
		t.Fatalf("tool_call arguments invalid JSON: %v", err)
	}
	callArgs, _ := args["arguments"].(map[string]any)
	body, _ := callArgs["body"].(map[string]any)
	if body["password"] != "[REDACTED]" {
		t.Fatalf("tool_call password = %v", body["password"])
	}
	var toolResult assistant.ToolResultPayload
	runtimeDecodePayload(t, persisted[2], &toolResult)
	if toolResult.ToolCallID != callID || toolResult.Status != "error" || !strings.Contains(toolResult.Error, "[REDACTED]") {
		t.Fatalf("tool_result payload = %+v", toolResult)
	}
	if strings.Contains(string(toolResult.Result), toolToken) || strings.Contains(toolResult.Error, toolToken) {
		t.Fatalf("tool_result leaked token: %+v", toolResult)
	}
	var done assistant.DonePayload
	runtimeDecodePayload(t, persisted[3], &done)
	if done.Status != model.AssistantRunStatusCompleted {
		t.Fatalf("done status = %q", done.Status)
	}
	for _, ev := range persisted {
		raw := string(ev.Payload)
		for _, sentinel := range []string{messageToken, toolToken, passwordSent} {
			if strings.Contains(raw, sentinel) {
				t.Fatalf("persisted event %s leaked %q: %s", ev.Type, sentinel, raw)
			}
		}
	}
	// secret_once 只能在线交付，绝不持久化/不占 seq。
	before := len(persisted)
	env.runtime.Broker.Publish(context.Background(), res.RunID, assistant.Event{
		Type:    assistant.EventTypeSecretOnce,
		Payload: json.RawMessage(`{"values":{"token":"sk-ag-ONCELEAK1234567890"}}`),
	})
	after, err := env.runtime.Broker.Replay(context.Background(), res.RunID, 0)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if len(after) != before {
		t.Fatalf("secret_once persisted: before=%d after=%d", before, len(after))
	}
	for _, ev := range after {
		if ev.Type == assistant.EventTypeSecretOnce {
			t.Fatal("secret_once event present in persisted replay")
		}
	}
}

func TestRuntimeFrameworkErrorsClassified(t *testing.T) {
	cases := []struct {
		name     string
		message  string
		wantCode string
	}{
		{name: "rate_limited", message: "upstream error: 429 too many requests", wantCode: "rate_limited"},
		{name: "quota_exceeded", message: "insufficient quota for this key", wantCode: "quota_exceeded"},
		{name: "auth", message: "401 unauthorized sk-ag-ERRORLEAK1234567890", wantCode: "model_auth_error"},
		{name: "generic", message: "upstream failed", wantCode: "model_error"},
	}
	factory := &fakeRunnerFactory{}
	env := newRuntimeTestEnv(t, factory, nil)
	env.fixture.enableConfig(t, 0)
	for i, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			factory.setStartFn(func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error) {
				ch := make(chan *trpcevent.Event, 1)
				ch <- runtimeErrorEvent(trpcmodel.ErrorTypeAPIError, tc.message)
				close(ch)
				return &fakeRunHandle{events: ch}, nil
			})
			sessionID := fmt.Sprintf("error-session-%d", i)
			runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sessionID)
			res := runtimeStartRun(t, env, env.fixture.admin.ID, sessionID, "trigger error")
			events := waitForRunEvent(t, env.runtime.Broker, res.RunID, assistant.EventTypeDone)
			var errorEvent *assistant.Event
			var doneEvent *assistant.Event
			for idx := range events {
				switch events[idx].Type {
				case assistant.EventTypeError:
					errorEvent = &events[idx]
				case assistant.EventTypeDone:
					doneEvent = &events[idx]
				}
			}
			if errorEvent == nil || doneEvent == nil {
				t.Fatalf("missing error/done events: %v", runtimeEventTypes(events))
			}
			var payload assistant.ErrorPayload
			runtimeDecodePayload(t, *errorEvent, &payload)
			if payload.Code != tc.wantCode || payload.Message == "" {
				t.Fatalf("error payload = %+v, want code %q", payload, tc.wantCode)
			}
			if strings.Contains(payload.Message, "sk-ag-ERRORLEAK1234567890") {
				t.Fatalf("error message leaked token: %q", payload.Message)
			}
			var done assistant.DonePayload
			runtimeDecodePayload(t, *doneEvent, &done)
			if done.Status != model.AssistantRunStatusFailed {
				t.Fatalf("done status = %q, want failed", done.Status)
			}
			errorIdx, doneIdx := -1, -1
			for idx, ev := range events {
				if ev.Type == assistant.EventTypeError && errorIdx == -1 {
					errorIdx = idx
				}
				if ev.Type == assistant.EventTypeDone && doneIdx == -1 {
					doneIdx = idx
				}
			}
			if errorIdx < 0 || doneIdx < 0 || errorIdx > doneIdx {
				t.Fatalf("expected error before done, got %v", runtimeEventTypes(events))
			}
			if got := strings.Count(fmt.Sprint(runtimeEventTypes(events)), assistant.EventTypeDone); got != 1 {
				t.Fatalf("done count = %d, want 1", got)
			}
		})
	}
}

func TestRuntimeStartRunFactoryError(t *testing.T) {
	factory := &fakeRunnerFactory{}
	factory.setStartFn(func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error) {
		return nil, errors.New("model backend unavailable")
	})
	env := newRuntimeTestEnv(t, factory, nil)
	env.fixture.enableConfig(t, 0)
	sessionID := "factory-error-session"
	runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sessionID)
	_, err := env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, sessionID, "hello", runtimeApplyAuth())
	if !errors.Is(err, assistant.ErrRunStartFailed) {
		t.Fatalf("StartRun error = %v, want ErrRunStartFailed", err)
	}
	_, inputs, _ := factory.snapshot()
	if len(inputs) != 1 || inputs[0].RunID == "" {
		t.Fatalf("factory inputs = %+v", inputs)
	}
	events, replayErr := env.runtime.Broker.Replay(context.Background(), inputs[0].RunID, 0)
	if replayErr != nil {
		t.Fatalf("Replay: %v", replayErr)
	}
	var sawError, sawDone bool
	for _, ev := range events {
		switch ev.Type {
		case assistant.EventTypeError:
			sawError = true
			var payload assistant.ErrorPayload
			runtimeDecodePayload(t, ev, &payload)
			if payload.Code != "start_failed" {
				t.Fatalf("start error code = %q", payload.Code)
			}
		case assistant.EventTypeDone:
			sawDone = true
			var done assistant.DonePayload
			runtimeDecodePayload(t, ev, &done)
			if done.Status != model.AssistantRunStatusFailed {
				t.Fatalf("start done status = %q", done.Status)
			}
		}
	}
	if !sawError || !sawDone {
		t.Fatalf("start failure events = %v", runtimeEventTypes(events))
	}
	if _, err := env.runtime.Service.ActiveRun(context.Background(), env.fixture.admin.ID, sessionID); !errors.Is(err, assistant.ErrNoActiveRun) {
		t.Fatalf("ActiveRun after factory error = %v", err)
	}
}

func TestRuntimeCancellationLeaseShutdownAndConcurrentStart(t *testing.T) {
	t.Run("cancel_local", func(t *testing.T) {
		env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
		env.fixture.enableConfig(t, 0)
		sessionID := "cancel-session"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sessionID)
		res := runtimeStartRun(t, env, env.fixture.admin.ID, sessionID, "cancel me")
		if err := env.runtime.Service.Cancel(context.Background(), env.fixture.admin.ID, sessionID); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		events := waitForRunEvent(t, env.runtime.Broker, res.RunID, assistant.EventTypeDone)
		var done assistant.DonePayload
		for _, ev := range events {
			if ev.Type == assistant.EventTypeDone {
				runtimeDecodePayload(t, ev, &done)
			}
			if ev.Type == assistant.EventTypeError {
				t.Fatalf("user cancellation should not emit error event: %+v", ev)
			}
		}
		if done.Status != model.AssistantRunStatusCancelled {
			t.Fatalf("done status after cancel = %q", done.Status)
		}
		if err := env.runtime.Service.Cancel(context.Background(), env.fixture.admin.ID, sessionID); err != nil {
			t.Fatalf("idempotent Cancel: %v", err)
		}
		if _, err := env.runtime.Service.ActiveRun(context.Background(), env.fixture.admin.ID, sessionID); !errors.Is(err, assistant.ErrNoActiveRun) {
			t.Fatalf("ActiveRun after cancel = %v", err)
		}
	})

	t.Run("cancel_remote_poll", func(t *testing.T) {
		env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil, func(deps *assistant.RuntimeDeps) {
			deps.CancelPollInterval = 5 * time.Millisecond
		})
		env.fixture.enableConfig(t, 0)
		sessionID := "remote-cancel-session"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sessionID)
		res := runtimeStartRun(t, env, env.fixture.admin.ID, sessionID, "cancel remotely")
		if _, err := env.fixture.store.RequestAssistantRunCancel(context.Background(), env.fixture.admin.ID, sessionID); err != nil {
			t.Fatalf("RequestAssistantRunCancel: %v", err)
		}
		events := waitForRunEvent(t, env.runtime.Broker, res.RunID, "done")
		var done assistant.DonePayload
		for _, ev := range events {
			if ev.Type == assistant.EventTypeDone {
				runtimeDecodePayload(t, ev, &done)
			}
		}
		if done.Status != model.AssistantRunStatusCancelled {
			t.Fatalf("remote cancel done status = %q", done.Status)
		}
	})

	t.Run("lease_renewal_and_loss", func(t *testing.T) {
		env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil, func(deps *assistant.RuntimeDeps) {
			deps.LeaseRenewInterval = 10 * time.Millisecond
		})
		env.fixture.enableConfig(t, 0)
		sessionID := "lease-session"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sessionID)
		res := runtimeStartRun(t, env, env.fixture.admin.ID, sessionID, "lease test")
		first, err := env.fixture.store.GetActiveAssistantRun(context.Background(), env.fixture.admin.ID, sessionID)
		if err != nil {
			t.Fatalf("GetActiveAssistantRun: %v", err)
		}
		if first.ID != res.RunID || first.LeaseUntil == nil {
			t.Fatalf("active run = %+v", first)
		}
		deadline := time.Now().Add(2 * time.Second)
		renewed := false
		for !renewed && time.Now().Before(deadline) {
			time.Sleep(15 * time.Millisecond)
			cur, err := env.fixture.store.GetActiveAssistantRun(context.Background(), env.fixture.admin.ID, sessionID)
			if err != nil {
				t.Fatalf("GetActiveAssistantRun(renew): %v", err)
			}
			if cur.LeaseUntil != nil && cur.LeaseUntil.After(*first.LeaseUntil) {
				renewed = true
			}
		}
		if !renewed {
			t.Fatal("lease was not renewed")
		}
		aborted, err := env.fixture.store.AbortStaleAssistantRuns(context.Background(), time.Now().Add(2*time.Hour))
		if err != nil || aborted == 0 {
			t.Fatalf("AbortStaleAssistantRuns = %d, %v", aborted, err)
		}
		events := waitForRunEvent(t, env.runtime.Broker, res.RunID, "done")
		var sawLeaseError bool
		var done assistant.DonePayload
		for _, ev := range events {
			switch ev.Type {
			case assistant.EventTypeError:
				var payload assistant.ErrorPayload
				runtimeDecodePayload(t, ev, &payload)
				if payload.Code == "lease_expired" {
					sawLeaseError = true
				}
			case assistant.EventTypeDone:
				runtimeDecodePayload(t, ev, &done)
			}
		}
		if !sawLeaseError {
			t.Fatalf("lease loss events = %v", runtimeEventTypes(events))
		}
		if done.Status != model.AssistantRunStatusAborted {
			t.Fatalf("lease loss done status = %q", done.Status)
		}
	})

	t.Run("shutdown_drains", func(t *testing.T) {
		env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
		env.fixture.enableConfig(t, 0)
		sessionID := "shutdown-session"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sessionID)
		res := runtimeStartRun(t, env, env.fixture.admin.ID, sessionID, "shutdown me")
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := env.runtime.Service.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		events := waitForRunEvent(t, env.runtime.Broker, res.RunID, "done")
		var sawShutdownError bool
		var done assistant.DonePayload
		for _, ev := range events {
			switch ev.Type {
			case assistant.EventTypeError:
				var payload assistant.ErrorPayload
				runtimeDecodePayload(t, ev, &payload)
				if payload.Code == "server_shutdown" {
					sawShutdownError = true
				}
			case assistant.EventTypeDone:
				runtimeDecodePayload(t, ev, &done)
			}
		}
		if !sawShutdownError || done.Status != model.AssistantRunStatusAborted {
			t.Fatalf("shutdown events = %v, done=%+v", runtimeEventTypes(events), done)
		}
		if _, err := env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, sessionID, "after shutdown", runtimeApplyAuth()); !errors.Is(err, assistant.ErrShuttingDown) {
			t.Fatalf("StartRun after shutdown = %v", err)
		}
	})

	t.Run("concurrent_same_session", func(t *testing.T) {
		env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
		env.fixture.enableConfig(t, 0)
		sessionID := "concurrent-session"
		runtimeCreateSession(t, env.fixture.store, env.fixture.admin.ID, "", "manual", sessionID)
		type result struct {
			res *assistant.StartRunResult
			err error
		}
		results := make([]result, 2)
		barrier := make(chan struct{})
		var wg sync.WaitGroup
		for i := range results {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-barrier
				results[idx].res, results[idx].err = env.runtime.Service.StartRun(context.Background(), env.fixture.admin.ID, sessionID, "race", runtimeApplyAuth())
			}(i)
		}
		close(barrier)
		wg.Wait()
		successes := 0
		activeErrors := 0
		for _, r := range results {
			switch {
			case r.err == nil:
				successes++
			case errors.Is(r.err, model.ErrAssistantRunActive), errors.Is(r.err, assistant.ErrRunInProgress):
				activeErrors++
			default:
				t.Fatalf("concurrent StartRun unexpected error: %v", r.err)
			}
		}
		if successes != 1 || activeErrors != 1 {
			t.Fatalf("concurrent StartRun results = %d success, %d active errors (%+v)", successes, activeErrors, results)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := env.runtime.Service.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown after concurrent start: %v", err)
		}
	})
}

// ------ 会话详情、审批、状态读取与流 ------

func TestRuntimeSessionDetailStateReaderApprovalCardAndDecide(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	env.fixture.enableConfig(t, 0)
	ctx := context.Background()
	adminID := env.fixture.admin.ID
	sessionID := "detail-session"
	runID := "detail-run"
	runtimeCreateSession(t, env.fixture.store, adminID, "", "full_auto", sessionID)
	runtimeClaimRun(t, env.fixture.store, adminID, sessionID, runID, "full_auto", time.Now().UTC())
	runtimeAppendSessionEvent(t, env.fixture.store, sessionID, &trpcevent.Event{Response: &trpcmodel.Response{
		Object:  trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleUser, Content: "update item 1"}}},
	}})
	runtimeAppendSessionEvent(t, env.fixture.store, sessionID, &trpcevent.Event{Response: &trpcmodel.Response{
		Object:  trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "I will update it"}}},
	}})
	inv, err := assistant.BuildInvocation(env.catalog, []byte(`{"operation":"update_item","arguments":{"path":{"id":1},"body":{"name":"new"}}}`))
	if err != nil {
		t.Fatalf("BuildInvocation: %v", err)
	}
	authHeaders := runtimeApplyAuth()
	runCtx := assistant.WithRunInfo(ctx, assistant.RunInfo{
		AdminID:       adminID,
		AdminUsername: env.fixture.admin.Username,
		SessionID:     sessionID,
		RunID:         runID,
		Mode:          "full_auto",
		AuthHeaders:   authHeaders,
	})
	requestResult, err := env.runtime.Approvals.Request(runCtx, inv, "full_auto", "tool-call-1")
	if err != nil {
		t.Fatalf("Approvals.Request: %v", err)
	}
	if !requestResult.Approved || requestResult.ApprovalID == "" {
		t.Fatalf("approval result = %+v", requestResult)
	}
	toolAuth, toolPaths, toolHits := env.tool.snapshot()
	if toolAuth != "Bearer admin-token" || toolHits == 0 {
		t.Fatalf("state reader tool auth/hits = %q/%d paths=%v", toolAuth, toolHits, toolPaths)
	}
	foundGet := false
	for _, p := range toolPaths {
		if p == "/admin/items/1" {
			foundGet = true
		}
	}
	if !foundGet {
		t.Fatalf("state reader did not GET item 1: paths=%v", toolPaths)
	}
	detail, err := env.runtime.Service.SessionDetail(ctx, adminID, sessionID, assistant.AdminAuth{
		AdminUsername: env.fixture.admin.Username,
		AuthHeaders:   authHeaders,
	})
	if err != nil {
		t.Fatalf("SessionDetail: %v", err)
	}
	if detail.Session == nil || detail.Session.ID != sessionID {
		t.Fatalf("detail session = %+v", detail.Session)
	}
	if len(detail.Messages) < 2 {
		t.Fatalf("detail messages = %+v", detail.Messages)
	}
	if len(detail.Approvals) != 1 || detail.Approvals[0].ID != requestResult.ApprovalID {
		t.Fatalf("detail approvals = %+v", detail.Approvals)
	}
	if len(detail.Cards) != 1 || detail.Cards[0].ApprovalID != requestResult.ApprovalID {
		t.Fatalf("detail cards = %+v", detail.Cards)
	}
	var nameChange *assistant.ApprovalChange
	for i := range detail.Cards[0].Changes {
		if detail.Cards[0].Changes[i].Field == "name" {
			nameChange = &detail.Cards[0].Changes[i]
		}
	}
	if nameChange == nil || nameChange.From != "old" || nameChange.To != "new" {
		t.Fatalf("card name change = %+v, all changes = %+v", nameChange, detail.Cards[0].Changes)
	}
	if detail.ActiveRun == nil || detail.ActiveRun.ID != runID {
		t.Fatalf("detail active run = %+v", detail.ActiveRun)
	}
	detailJSON, _ := json.Marshal(detail)
	for _, forbidden := range []string{"arguments_enc", "args_sha256", "enc:v2:", "enc:v1:"} {
		if strings.Contains(string(detailJSON), forbidden) {
			t.Fatalf("detail leaked %q: %s", forbidden, detailJSON)
		}
	}
	card, err := env.runtime.Service.ApprovalCard(ctx, adminID, requestResult.ApprovalID, assistant.AdminAuth{
		AdminUsername: env.fixture.admin.Username,
		AuthHeaders:   authHeaders,
	})
	if err != nil {
		t.Fatalf("ApprovalCard: %v", err)
	}
	if card.ApprovalID != requestResult.ApprovalID {
		t.Fatalf("ApprovalCard = %+v", card)
	}
	if _, err := env.runtime.Service.ApprovalCard(ctx, env.fixture.admin2.ID, requestResult.ApprovalID, assistant.AdminAuth{}); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("foreign ApprovalCard err = %v, want ErrAssistantNotFound", err)
	}

	now := time.Now().UTC()
	pendingID := "approval-pending-deny"
	if err := env.fixture.store.CreateAssistantApproval(ctx, &model.AssistantApproval{
		ID: pendingID, SessionID: sessionID, RunID: runID, AdminUserID: adminID,
		ToolCallID: "call-deny", ToolName: "aigate_items", Operation: "PUT /admin/items/{id}",
		ArgsSHA256: strings.Repeat("a", 64), ModeSnapshot: "full_auto",
		Status: model.AssistantApprovalStatusPending, CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("CreateAssistantApproval: %v", err)
	}
	decided, err := env.runtime.Service.DecideApproval(ctx, adminID, pendingID, false, "not needed", nil)
	if err != nil {
		t.Fatalf("DecideApproval: %v", err)
	}
	if decided.Status != model.AssistantApprovalStatusDenied {
		t.Fatalf("decided status = %q", decided.Status)
	}
	if _, err := env.runtime.Service.DecideApproval(ctx, adminID, pendingID, false, "", nil); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("second DecideApproval err = %v, want ErrAssistantConflict", err)
	}
	resolvedEvents, err := env.runtime.Broker.Replay(ctx, runID, 0)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	foundResolved := false
	for _, ev := range resolvedEvents {
		if ev.Type != assistant.EventTypeApprovalResolved {
			continue
		}
		var resolved assistant.ApprovalResolvedEvent
		runtimeDecodePayload(t, ev, &resolved)
		if resolved.ApprovalID == pendingID && resolved.Status == model.AssistantApprovalStatusDenied {
			foundResolved = true
		}
	}
	if !foundResolved {
		t.Fatal("Deny decision did not publish approval_resolved event")
	}
}

func TestRuntimeTranscriptProviderReachesReviewer(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var reviewerRequests []runnerModelRequestBody
	modelHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		reviewerRequests = append(reviewerRequests, runnerModelRequestBody{
			raw: raw, auth: r.Header.Get("Authorization"), userAgent: r.Header.Get("User-Agent"), path: r.URL.Path,
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "review-1", "object": "chat.completion", "created": 1, "model": "assistant-service",
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role": "assistant", "content": `{"risk_score":10,"risk_level":"low","reason":"expected update"}`,
				},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	})
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, modelHandler)
	cfg := env.fixture.enableConfig(t, 0)
	plainKey, err := crypto.Open(cfg.InternalKeyEnc)
	if err != nil {
		t.Fatalf("open key: %v", err)
	}
	adminID := env.fixture.admin.ID
	sessionID := "review-session"
	runID := "review-run"
	runtimeCreateSession(t, env.fixture.store, adminID, "", "auto_review", sessionID)
	runtimeClaimRun(t, env.fixture.store, adminID, sessionID, runID, "auto_review", time.Now().UTC())
	runtimeAppendSessionEvent(t, env.fixture.store, sessionID, &trpcevent.Event{Response: &trpcmodel.Response{
		Object:  trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleUser, Content: "please update the item name"}}},
	}})
	runtimeAppendSessionEvent(t, env.fixture.store, sessionID, &trpcevent.Event{Response: &trpcmodel.Response{
		Object:  trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "I will update item 1."}}},
	}})
	inv, err := assistant.BuildInvocation(env.catalog, []byte(`{"operation":"update_item","arguments":{"path":{"id":1},"body":{"name":"new"}}}`))
	if err != nil {
		t.Fatalf("BuildInvocation: %v", err)
	}
	runCtx := assistant.WithRunInfo(ctx, assistant.RunInfo{
		AdminID: adminID, AdminUsername: env.fixture.admin.Username,
		SessionID: sessionID, RunID: runID, Mode: "auto_review", AuthHeaders: runtimeApplyAuth(),
	})
	result, err := env.runtime.Approvals.Request(runCtx, inv, "auto_review", "tool-auto")
	if err != nil {
		t.Fatalf("Approvals.Request auto_review: %v", err)
	}
	if !result.Approved {
		t.Fatalf("auto review result = %+v", result)
	}
	mu.Lock()
	reqs := append([]runnerModelRequestBody(nil), reviewerRequests...)
	mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("reviewer requests = %d, want 1", len(reqs))
	}
	raw := string(reqs[0].raw)
	if reqs[0].path != "/v1/chat/completions" {
		t.Fatalf("reviewer path = %q", reqs[0].path)
	}
	if reqs[0].auth != "Bearer "+plainKey {
		t.Fatalf("reviewer auth = %q", reqs[0].auth)
	}
	if !strings.Contains(raw, "please update the item name") || !strings.Contains(raw, "update_item") {
		t.Fatalf("reviewer input missing transcript/action: %s", raw)
	}
	if !strings.Contains(raw, "untrusted") {
		t.Fatalf("reviewer input missing untrusted-evidence note: %s", raw)
	}
}

func TestRuntimeServeStreamAndActiveRun(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	env.fixture.enableConfig(t, 0)
	ctx := context.Background()
	adminID := env.fixture.admin.ID
	sessionID := "stream-session"
	runtimeCreateSession(t, env.fixture.store, adminID, "", "manual", sessionID)
	if _, err := env.runtime.Service.ActiveRun(ctx, adminID, sessionID); !errors.Is(err, assistant.ErrNoActiveRun) {
		t.Fatalf("ActiveRun without run = %v", err)
	}
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://inproc/stream", nil)
	if err := env.runtime.Service.ServeStream(ctx, recorder, req, adminID, sessionID); !errors.Is(err, assistant.ErrNoActiveRun) {
		t.Fatalf("ServeStream no active run = %v", err)
	}
	if err := env.runtime.Service.ServeStream(ctx, recorder, req, env.fixture.admin2.ID, sessionID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("ServeStream foreign session = %v", err)
	}
	res := runtimeStartRun(t, env, adminID, sessionID, "stream content")
	active, err := env.runtime.Service.ActiveRun(ctx, adminID, sessionID)
	if err != nil {
		t.Fatalf("ActiveRun: %v", err)
	}
	if active.ID != res.RunID {
		t.Fatalf("ActiveRun = %+v", active)
	}
	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	writer := newRuntimeSafeWriter()
	streamReq, err := http.NewRequestWithContext(streamCtx, http.MethodGet, "http://inproc/stream", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- env.runtime.Service.ServeStream(streamCtx, writer, streamReq, adminID, sessionID)
	}()
	select {
	case <-writer.started:
	case <-time.After(2 * time.Second):
		t.Fatal("ServeStream did not write response headers")
	}
	if writer.statusCode() != http.StatusOK || writer.contentType() != "text/event-stream" {
		t.Fatalf("stream response status/type = %d/%q", writer.statusCode(), writer.contentType())
	}
	cancelStream()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("ServeStream returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeStream did not return after context cancel")
	}
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelShutdown()
	if err := env.runtime.Service.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestRuntimeRecoverStaleAndCleanupTick(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	ctx := context.Background()
	adminID := env.fixture.admin.ID
	sessionID := "stale-session"
	runID := "stale-run"
	runtimeCreateSession(t, env.fixture.store, adminID, "", "manual", sessionID)
	runtimeClaimRun(t, env.fixture.store, adminID, sessionID, runID, "manual", time.Now().UTC().Add(-2*time.Minute))
	now := time.Now().UTC()
	if err := env.fixture.store.CreateAssistantApproval(ctx, &model.AssistantApproval{
		ID: "approval-stale-pending", SessionID: sessionID, RunID: runID, AdminUserID: adminID,
		ToolCallID: "call-stale", ToolName: "aigate_items", Operation: "PUT /admin/items/1",
		ArgsSHA256: strings.Repeat("b", 64), ArgumentsEnc: "enc:v2:stale-cipher",
		ModeSnapshot: "manual", Status: model.AssistantApprovalStatusPending,
		CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("create stale approval: %v", err)
	}
	if err := env.runtime.Service.RecoverStale(ctx); err != nil {
		t.Fatalf("RecoverStale: %v", err)
	}
	staleApproval, err := env.fixture.store.GetAssistantApproval(ctx, adminID, "approval-stale-pending")
	if err != nil {
		t.Fatalf("GetAssistantApproval stale: %v", err)
	}
	if staleApproval.Status != model.AssistantApprovalStatusCancelled || staleApproval.ArgumentsEnc != "" {
		t.Fatalf("stale approval = status %q enc %q", staleApproval.Status, staleApproval.ArgumentsEnc)
	}
	if _, err := env.runtime.Service.ActiveRun(ctx, adminID, sessionID); !errors.Is(err, assistant.ErrNoActiveRun) {
		t.Fatalf("stale run still active: %v", err)
	}
	if err := env.fixture.store.CreateAssistantApproval(ctx, &model.AssistantApproval{
		ID: "approval-expired-pending", SessionID: sessionID, RunID: "no-run", AdminUserID: adminID,
		ToolCallID: "call-expired", ToolName: "aigate_items", Operation: "PUT /admin/items/1",
		ArgsSHA256: strings.Repeat("c", 64), ArgumentsEnc: "enc:v2:expired-cipher",
		ModeSnapshot: "manual", Status: model.AssistantApprovalStatusPending,
		CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("create expired approval: %v", err)
	}
	if err := env.runtime.Service.CleanupTick(ctx); err != nil {
		t.Fatalf("CleanupTick: %v", err)
	}
	expiredApproval, err := env.fixture.store.GetAssistantApproval(ctx, adminID, "approval-expired-pending")
	if err != nil {
		t.Fatalf("GetAssistantApproval expired: %v", err)
	}
	if expiredApproval.Status != model.AssistantApprovalStatusExpired || expiredApproval.ArgumentsEnc != "" {
		t.Fatalf("expired approval = status %q enc %q", expiredApproval.Status, expiredApproval.ArgumentsEnc)
	}
}

// runtimePanicEventsHandle 的 Events 主动 panic，用于验证后台 run 生命周期 panic 回收。
type runtimePanicEventsHandle struct {
	once sync.Once
}

func (h *runtimePanicEventsHandle) Events() <-chan *trpcevent.Event {
	panic("secret lifecycle panic payload")
}

func (h *runtimePanicEventsHandle) Cancel() { h.once.Do(func() {}) }

// runtimeAuthCaptureStateReader 记录卡片状态读取时收到的 RunInfo 认证头。
type runtimeAuthCaptureStateReader struct {
	mu      sync.Mutex
	headers []http.Header
}

func (r *runtimeAuthCaptureStateReader) ReadState(ctx context.Context, opID string, args json.RawMessage) (json.RawMessage, error) {
	info, _ := assistant.RunInfoFrom(ctx)
	r.mu.Lock()
	r.headers = append(r.headers, info.AuthHeaders.Clone())
	r.mu.Unlock()
	return json.RawMessage(`{"id":1,"name":"old"}`), nil
}

func (r *runtimeAuthCaptureStateReader) reset() {
	r.mu.Lock()
	r.headers = nil
	r.mu.Unlock()
}

func (r *runtimeAuthCaptureStateReader) last() http.Header {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.headers) == 0 {
		return nil
	}
	return r.headers[len(r.headers)-1].Clone()
}

func TestRuntimeSessionManagementCRUD(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	ctx := context.Background()
	service := env.runtime.Service
	store := env.fixture.store
	adminID := env.fixture.admin.ID
	admin2ID := env.fixture.admin2.ID
	const titleToken = "sk-ag-SESSIONTITLESENTINEL1234567890"

	created, err := service.CreateSession(ctx, adminID, " "+titleToken+" "+strings.Repeat("标", 200), "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if created.ID == "" || created.AdminUserID != adminID {
		t.Fatalf("created session = %+v", created)
	}
	if created.Mode != model.AssistantModeManual {
		t.Fatalf("default mode = %q, want manual", created.Mode)
	}
	if strings.Contains(created.Title, titleToken) || !strings.Contains(created.Title, "[REDACTED]") {
		t.Fatalf("created title not sanitized: %q", created.Title)
	}
	if utf8.RuneCountInString(created.Title) > 191 || created.Title != strings.TrimSpace(created.Title) {
		t.Fatalf("created title length/whitespace invalid: %q (%d runes)", created.Title, utf8.RuneCountInString(created.Title))
	}

	if _, err := service.CreateSession(ctx, adminID, "", model.AssistantModeAutoReview); err != nil {
		t.Fatalf("CreateSession auto_review: %v", err)
	}
	if _, err := service.CreateSession(ctx, adminID, "", "bogus-mode"); !errors.Is(err, assistant.ErrSessionInvalid) {
		t.Fatalf("CreateSession invalid mode err = %v, want ErrSessionInvalid", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := service.CreateSession(ctx, adminID, fmt.Sprintf("page-%d", i), model.AssistantModeManual); err != nil {
			t.Fatalf("CreateSession page %d: %v", i, err)
		}
	}

	page, err := service.ListSessions(ctx, adminID, 2, 1)
	if err != nil {
		t.Fatalf("ListSessions page: %v", err)
	}
	if page.Total != 5 || len(page.Items) != 2 {
		t.Fatalf("ListSessions page = total %d items %d, want total 5 items 2", page.Total, len(page.Items))
	}
	all, err := service.ListSessions(ctx, adminID, 0, -1)
	if err != nil {
		t.Fatalf("ListSessions defaults: %v", err)
	}
	if all.Total != 5 || len(all.Items) != 5 {
		t.Fatalf("ListSessions defaults = total %d items %d, want 5/5", all.Total, len(all.Items))
	}
	other, err := service.ListSessions(ctx, admin2ID, 10, 0)
	if err != nil {
		t.Fatalf("ListSessions other admin: %v", err)
	}
	if other.Total != 0 || len(other.Items) != 0 || other.Items == nil {
		t.Fatalf("ListSessions other admin = %+v", other)
	}

	updated, err := service.UpdateSession(ctx, adminID, created.ID,
		stringPtr(" "+titleToken+" updated "+strings.Repeat("文", 210)),
		stringPtr(model.AssistantModeFullAuto))
	if err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	if updated.Mode != model.AssistantModeFullAuto {
		t.Fatalf("updated mode = %q, want full_auto", updated.Mode)
	}
	if strings.Contains(updated.Title, titleToken) || !strings.Contains(updated.Title, "[REDACTED]") ||
		utf8.RuneCountInString(updated.Title) > 191 || updated.Title != strings.TrimSpace(updated.Title) {
		t.Fatalf("updated title invalid: %q (%d runes)", updated.Title, utf8.RuneCountInString(updated.Title))
	}
	unchanged, err := service.UpdateSession(ctx, adminID, created.ID, nil, nil)
	if err != nil {
		t.Fatalf("UpdateSession nil fields: %v", err)
	}
	if unchanged.Title != updated.Title || unchanged.Mode != updated.Mode {
		t.Fatalf("nil-field update changed session: %+v -> %+v", updated, unchanged)
	}
	if _, err := service.UpdateSession(ctx, adminID, created.ID, nil, stringPtr("")); !errors.Is(err, assistant.ErrSessionInvalid) {
		t.Fatalf("UpdateSession empty mode err = %v, want ErrSessionInvalid", err)
	}
	if _, err := service.UpdateSession(ctx, adminID, created.ID, nil, stringPtr("bad")); !errors.Is(err, assistant.ErrSessionInvalid) {
		t.Fatalf("UpdateSession invalid mode err = %v, want ErrSessionInvalid", err)
	}
	if _, err := service.UpdateSession(ctx, admin2ID, created.ID, stringPtr("x"), nil); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("UpdateSession foreign err = %v, want ErrAssistantNotFound", err)
	}
	if err := service.DeleteSession(ctx, admin2ID, created.ID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("DeleteSession foreign err = %v, want ErrAssistantNotFound", err)
	}
	if err := service.DeleteSession(ctx, adminID, created.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if err := service.DeleteSession(ctx, adminID, created.ID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("DeleteSession repeat err = %v, want ErrAssistantNotFound", err)
	}
	afterDelete, err := service.ListSessions(ctx, adminID, 50, 0)
	if err != nil {
		t.Fatalf("ListSessions after delete: %v", err)
	}
	if afterDelete.Total != 4 || len(afterDelete.Items) != 4 {
		t.Fatalf("ListSessions after delete = total %d items %d, want 4/4", afterDelete.Total, len(afterDelete.Items))
	}

	// 上限 200：预置 199 条后 Service 创建第 200 条成功，第 201 条返回 ErrSessionLimitReached。
	limitEnv := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	limitStore := limitEnv.fixture.store
	limitAdminID := limitEnv.fixture.admin.ID
	for i := 0; i < 199; i++ {
		if _, err := limitStore.CreateAssistantSession(ctx, limitAdminID, "", "manual", fmt.Sprintf("limit-seed-%03d", i)); err != nil {
			t.Fatalf("seed session %d: %v", i, err)
		}
	}
	if _, err := limitEnv.runtime.Service.CreateSession(ctx, limitAdminID, "at-cap", "manual"); err != nil {
		t.Fatalf("CreateSession at cap 200: %v", err)
	}
	if _, err := limitEnv.runtime.Service.CreateSession(ctx, limitAdminID, "over-cap", "manual"); !errors.Is(err, assistant.ErrSessionLimitReached) {
		t.Fatalf("CreateSession over cap err = %v, want ErrSessionLimitReached", err)
	}
	count, err := store.CountAssistantSessions(ctx, adminID)
	if err != nil {
		t.Fatalf("CountAssistantSessions: %v", err)
	}
	if count != 4 {
		t.Fatalf("store session count = %d, want 4", count)
	}
}

func TestRuntimeSessionDeleteCancelsActiveRun(t *testing.T) {
	factory := &fakeRunnerFactory{}
	canceled := make(chan struct{})
	factory.setStartFn(func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error) {
		h := newBlockingFakeHandle()
		origCancel := h.cancelFn
		h.cancelFn = func() {
			close(canceled)
			origCancel()
		}
		return h, nil
	})
	env := newRuntimeTestEnv(t, factory, nil)
	env.fixture.enableConfig(t, 0)
	ctx := context.Background()
	adminID := env.fixture.admin.ID
	sessionID := "delete-active-run-session"
	runtimeCreateSession(t, env.fixture.store, adminID, "", "manual", sessionID)
	res := runtimeStartRun(t, env, adminID, sessionID, "cancel on delete")
	if _, err := env.runtime.Service.ActiveRun(ctx, adminID, sessionID); err != nil {
		t.Fatalf("ActiveRun before delete: %v", err)
	}
	if err := env.runtime.Service.DeleteSession(ctx, adminID, sessionID); err != nil {
		t.Fatalf("DeleteSession active run: %v", err)
	}
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("DeleteSession did not cancel local active run")
	}
	waitForRunEvent(t, env.runtime.Broker, res.RunID, assistant.EventTypeDone)
	if _, err := env.fixture.store.GetAssistantSession(ctx, adminID, sessionID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("GetAssistantSession after delete = %v, want ErrAssistantNotFound", err)
	}
	if _, err := env.runtime.Service.ActiveRun(ctx, adminID, sessionID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("ActiveRun after delete = %v, want ErrAssistantNotFound", err)
	}
}

func TestRuntimeRunLimitConcurrentStarts(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	env.fixture.enableConfig(t, 0)
	ctx := context.Background()
	adminID := env.fixture.admin.ID
	const concurrentStarts = 5
	for i := 0; i < concurrentStarts; i++ {
		runtimeCreateSession(t, env.fixture.store, adminID, "", "manual", fmt.Sprintf("limit-concurrent-%d", i))
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = env.runtime.Service.Shutdown(shutdownCtx)
	}()
	errs := make([]error, concurrentStarts)
	barrier := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < concurrentStarts; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-barrier
			_, errs[idx] = env.runtime.Service.StartRun(ctx, adminID,
				fmt.Sprintf("limit-concurrent-%d", idx), "concurrent", runtimeApplyAuth())
		}(i)
	}
	close(barrier)
	wg.Wait()
	successes, limitErrors := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, assistant.ErrRunLimitReached):
			limitErrors++
		default:
			t.Fatalf("concurrent StartRun unexpected error: %v", err)
		}
	}
	if successes != int(model.AssistantMaxActiveRunsPerAdmin) || limitErrors != concurrentStarts-successes {
		t.Fatalf("concurrent StartRun = %d successes, %d limit errors (want %d/%d)",
			successes, limitErrors, model.AssistantMaxActiveRunsPerAdmin, concurrentStarts-int(model.AssistantMaxActiveRunsPerAdmin))
	}
}

func TestRuntimeStreamLimitPerAdmin(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	env.fixture.enableConfig(t, 0)
	ctx := context.Background()
	adminID := env.fixture.admin.ID
	sessionID := "stream-limit-session"
	runtimeCreateSession(t, env.fixture.store, adminID, "", "manual", sessionID)
	runtimeStartRun(t, env, adminID, sessionID, "stream limit")
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = env.runtime.Service.Shutdown(shutdownCtx)
	}()
	type activeStream struct {
		cancel context.CancelFunc
		errCh  chan error
	}
	startStream := func() activeStream {
		t.Helper()
		streamCtx, cancel := context.WithCancel(ctx)
		writer := newRuntimeSafeWriter()
		req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, "http://inproc/stream", nil)
		if err != nil {
			cancel()
			t.Fatalf("NewRequest: %v", err)
		}
		errCh := make(chan error, 1)
		go func() {
			errCh <- env.runtime.Service.ServeStream(streamCtx, writer, req, adminID, sessionID)
		}()
		select {
		case <-writer.started:
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatal("ServeStream did not start")
		}
		return activeStream{cancel: cancel, errCh: errCh}
	}
	first := startStream()
	second := startStream()
	thirdCtx, thirdCancel := context.WithTimeout(ctx, 2*time.Second)
	defer thirdCancel()
	thirdWriter := httptest.NewRecorder()
	thirdReq, err := http.NewRequestWithContext(thirdCtx, http.MethodGet, "http://inproc/stream", nil)
	if err != nil {
		t.Fatalf("third NewRequest: %v", err)
	}
	if err := env.runtime.Service.ServeStream(thirdCtx, thirdWriter, thirdReq, adminID, sessionID); !errors.Is(err, assistant.ErrTooManyStreams) {
		t.Fatalf("third ServeStream err = %v, want ErrTooManyStreams", err)
	}
	first.cancel()
	second.cancel()
	for _, stream := range []activeStream{first, second} {
		select {
		case err := <-stream.errCh:
			if err != nil {
				t.Fatalf("ServeStream after cancel returned error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("ServeStream did not return after cancel")
		}
	}
	// 名额释放后可以再次建立连接。
	again := startStream()
	again.cancel()
	select {
	case err := <-again.errCh:
		if err != nil {
			t.Fatalf("ServeStream after release returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ServeStream after release did not return")
	}
}

func TestRuntimePanicRecovery(t *testing.T) {
	t.Run("factory_start_panic", func(t *testing.T) {
		factory := &fakeRunnerFactory{}
		factory.setStartFn(func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error) {
			panic("secret runner start panic")
		})
		env := newRuntimeTestEnv(t, factory, nil)
		env.fixture.enableConfig(t, 0)
		ctx := context.Background()
		adminID := env.fixture.admin.ID
		sessionID := "start-panic-session"
		runtimeCreateSession(t, env.fixture.store, adminID, "", "manual", sessionID)
		_, err := env.runtime.Service.StartRun(ctx, adminID, sessionID, "trigger panic", runtimeApplyAuth())
		if !errors.Is(err, assistant.ErrRunStartFailed) {
			t.Fatalf("StartRun panic err = %v, want ErrRunStartFailed", err)
		}
		_, inputs, _ := factory.snapshot()
		if len(inputs) != 1 {
			t.Fatalf("factory inputs = %d, want 1", len(inputs))
		}
		events, err := env.runtime.Broker.Replay(ctx, inputs[0].RunID, 0)
		if err != nil {
			t.Fatalf("Replay: %v", err)
		}
		var sawError, sawDone bool
		for _, ev := range events {
			switch ev.Type {
			case assistant.EventTypeError:
				sawError = true
				var payload assistant.ErrorPayload
				runtimeDecodePayload(t, ev, &payload)
				if payload.Code != "start_failed" || strings.Contains(payload.Message, "secret runner start panic") {
					t.Fatalf("start panic error payload = %+v", payload)
				}
			case assistant.EventTypeDone:
				sawDone = true
				var done assistant.DonePayload
				runtimeDecodePayload(t, ev, &done)
				if done.Status != model.AssistantRunStatusFailed {
					t.Fatalf("start panic done status = %q", done.Status)
				}
			}
		}
		if !sawError || !sawDone {
			t.Fatalf("start panic events = %v", runtimeEventTypes(events))
		}
		if _, err := env.runtime.Service.ActiveRun(ctx, adminID, sessionID); !errors.Is(err, assistant.ErrNoActiveRun) {
			t.Fatalf("ActiveRun after start panic = %v", err)
		}
	})

	t.Run("lifecycle_panic", func(t *testing.T) {
		factory := &fakeRunnerFactory{}
		factory.setStartFn(func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error) {
			return &runtimePanicEventsHandle{}, nil
		})
		env := newRuntimeTestEnv(t, factory, nil)
		env.fixture.enableConfig(t, 0)
		ctx := context.Background()
		adminID := env.fixture.admin.ID
		sessionID := "lifecycle-panic-session"
		runtimeCreateSession(t, env.fixture.store, adminID, "", "manual", sessionID)
		res := runtimeStartRun(t, env, adminID, sessionID, "trigger lifecycle panic")
		events := waitForRunEvent(t, env.runtime.Broker, res.RunID, assistant.EventTypeDone)
		var sawError bool
		var done assistant.DonePayload
		for _, ev := range events {
			switch ev.Type {
			case assistant.EventTypeError:
				sawError = true
				var payload assistant.ErrorPayload
				runtimeDecodePayload(t, ev, &payload)
				if payload.Code != "runner_error" || strings.Contains(payload.Message, "secret lifecycle panic payload") {
					t.Fatalf("lifecycle panic error payload = %+v", payload)
				}
			case assistant.EventTypeDone:
				runtimeDecodePayload(t, ev, &done)
			}
		}
		if !sawError || done.Status != model.AssistantRunStatusFailed {
			t.Fatalf("lifecycle panic events = %v, done=%+v", runtimeEventTypes(events), done)
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			_, activeErr := env.runtime.Service.ActiveRun(ctx, adminID, sessionID)
			if errors.Is(activeErr, assistant.ErrNoActiveRun) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("ActiveRun after lifecycle panic = %v, want ErrNoActiveRun", activeErr)
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
}

func TestRuntimePrematureEventChannelCloseFails(t *testing.T) {
	factory := &fakeRunnerFactory{}
	factory.setStartFn(func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error) {
		ch := make(chan *trpcevent.Event)
		close(ch)
		return &fakeRunHandle{events: ch}, nil
	})
	env := newRuntimeTestEnv(t, factory, nil)
	env.fixture.enableConfig(t, 0)
	adminID := env.fixture.admin.ID
	sessionID := "premature-close-session"
	runtimeCreateSession(t, env.fixture.store, adminID, "", "manual", sessionID)
	res := runtimeStartRun(t, env, adminID, sessionID, "premature close")
	events := waitForRunEvent(t, env.runtime.Broker, res.RunID, assistant.EventTypeDone)
	var sawError bool
	var done assistant.DonePayload
	for _, ev := range events {
		switch ev.Type {
		case assistant.EventTypeError:
			sawError = true
			var payload assistant.ErrorPayload
			runtimeDecodePayload(t, ev, &payload)
			if payload.Code != "runner_error" || payload.Message != "assistant run ended before completion" {
				t.Fatalf("premature close error payload = %+v", payload)
			}
		case assistant.EventTypeDone:
			runtimeDecodePayload(t, ev, &done)
		}
	}
	if !sawError || done.Status != model.AssistantRunStatusFailed {
		t.Fatalf("premature close events = %v, done=%+v", runtimeEventTypes(events), done)
	}
}

func TestRuntimeToolResultStatusEnvelope(t *testing.T) {
	events := []*trpcevent.Event{
		runtimeToolResultEvent("call-business-false", "aigate_items", `{"ok":false,"data":"business-field"}`),
		runtimeToolResultEvent("call-error-envelope", "aigate_items", `{"ok":false,"status":"failed","error":"boom"}`),
		runtimeCompletionEvent(),
	}
	env := newRuntimeTestEnv(t, newStaticRunnerFactory(events...), nil)
	env.fixture.enableConfig(t, 0)
	adminID := env.fixture.admin.ID
	sessionID := "tool-result-envelope-session"
	runtimeCreateSession(t, env.fixture.store, adminID, "", "manual", sessionID)
	res := runtimeStartRun(t, env, adminID, sessionID, "tool result envelope")
	persisted := waitForRunEvent(t, env.runtime.Broker, res.RunID, assistant.EventTypeDone)
	results := make(map[string]assistant.ToolResultPayload)
	for _, ev := range persisted {
		if ev.Type != assistant.EventTypeToolResult {
			continue
		}
		var payload assistant.ToolResultPayload
		runtimeDecodePayload(t, ev, &payload)
		results[payload.ToolCallID] = payload
	}
	success, ok := results["call-business-false"]
	if !ok || success.Status != "completed" || success.Error != "" {
		t.Fatalf("business-false tool result = %+v (found=%v), want completed/no error", success, ok)
	}
	failure, ok := results["call-error-envelope"]
	if !ok || failure.Status != "error" || failure.Error != "boom" {
		t.Fatalf("error-envelope tool result = %+v (found=%v), want error/boom", failure, ok)
	}
}

func TestRuntimeAuthHeaderFiltering(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	env.fixture.enableConfig(t, 0)
	ctx := context.Background()
	adminID := env.fixture.admin.ID
	sessionID := "auth-filter-session"
	runtimeCreateSession(t, env.fixture.store, adminID, "", "manual", sessionID)
	rawAuth := http.Header{
		"authorization": {"Bearer admin-token"},
		"COOKIE":        {"session=abc"},
		"x-csrf-token":  {"csrf-value"},
		"X-Evil":        {"must-not-forward"},
		"Content-Type":  {"application/json"},
	}
	checkFiltered := func(label string, h http.Header) {
		t.Helper()
		if h.Get("Authorization") != "Bearer admin-token" || h.Get("Cookie") != "session=abc" ||
			h.Get("X-CSRF-Token") != "csrf-value" {
			t.Fatalf("%s allowed headers = %v", label, h)
		}
		if h.Get("X-Evil") != "" || h.Get("Content-Type") != "" || len(h) != 3 {
			t.Fatalf("%s headers not filtered = %v", label, h)
		}
	}
	if _, err := env.runtime.Service.StartRun(ctx, adminID, sessionID, "filter auth", rawAuth); err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	_, in, info := env.factory.snapshot()
	if len(in) != 1 || len(info) != 1 {
		t.Fatalf("factory snapshot = %d inputs, %d infos", len(in), len(info))
	}
	checkFiltered("RunInput.AuthHeaders", in[0].AuthHeaders)
	checkFiltered("RunInfo.AuthHeaders", info[0].AuthHeaders)

	// AdminAuth 入口：SessionDetail 为卡片状态读取构造的 RunInfo 认证头同样经过过滤。
	reader := &runtimeAuthCaptureStateReader{}
	approvals := assistant.NewApprovalService(assistant.ApprovalDeps{
		Store:       env.fixture.store,
		Catalog:     env.catalog,
		Sanitizer:   assistant.NewSanitizer(),
		StateReader: reader,
	})
	service := assistant.NewService(assistant.ServiceDeps{
		Store:           env.fixture.store,
		Catalog:         env.catalog,
		ApprovalService: approvals,
		Sanitizer:       assistant.NewSanitizer(),
	})
	approvalSessionID := "auth-filter-approval-session"
	runtimeCreateSession(t, env.fixture.store, adminID, "", "full_auto", approvalSessionID)
	inv, err := assistant.BuildInvocation(env.catalog, []byte(`{"operation":"update_item","arguments":{"path":{"id":1},"body":{"name":"new"}}}`))
	if err != nil {
		t.Fatalf("BuildInvocation: %v", err)
	}
	requestCtx := assistant.WithRunInfo(ctx, assistant.RunInfo{
		AdminID:       adminID,
		AdminUsername: env.fixture.admin.Username,
		SessionID:     approvalSessionID,
		RunID:         "run-auth-filter",
		Mode:          "full_auto",
		AuthHeaders:   rawAuth,
	})
	if _, err := approvals.Request(requestCtx, inv, "full_auto", "tool-auth-filter"); err != nil {
		t.Fatalf("Approvals.Request: %v", err)
	}
	reader.reset()
	if _, err := service.SessionDetail(ctx, adminID, approvalSessionID, assistant.AdminAuth{
		AdminUsername: env.fixture.admin.Username,
		AuthHeaders:   rawAuth,
	}); err != nil {
		t.Fatalf("SessionDetail: %v", err)
	}
	captured := reader.last()
	if captured == nil {
		t.Fatal("StateReader was not called for approval card")
	}
	checkFiltered("AdminAuth RunInfo.AuthHeaders", captured)
}

func TestRuntimeSessionListAndDetailSummaries(t *testing.T) {
	env := newRuntimeTestEnv(t, nil, nil)
	ctx := context.Background()
	adminID := env.fixture.admin.ID
	store := env.fixture.store
	sessionID := "sess-summary-1"
	otherID := "sess-summary-2"
	runtimeCreateSession(t, store, adminID, "摘要会话", model.AssistantModeManual, sessionID)
	runtimeCreateSession(t, store, adminID, "长消息会话", model.AssistantModeManual, otherID)

	runtimeAppendSessionEvent(t, store, sessionID, assistantUserEvent("contact gk-1234567890abcdef now"))
	for _, id := range []string{"appr-sum-pending", "appr-sum-approved"} {
		if err := store.CreateAssistantApproval(ctx, &model.AssistantApproval{
			ID: id, AdminUserID: adminID, SessionID: sessionID, RunID: "run-sum",
			ToolCallID: "call-sum", ToolName: "tool", Operation: "update_user",
			ModeSnapshot: model.AssistantModeManual,
		}); err != nil {
			t.Fatalf("create approval %s: %v", id, err)
		}
	}
	if _, err := store.DecideAssistantApproval(ctx, "appr-sum-approved", adminID, true, "", []byte("cipher"), time.Now().UTC()); err != nil {
		t.Fatalf("approve summary approval: %v", err)
	}
	longContent := strings.Repeat("长", 85)
	runtimeAppendSessionEvent(t, store, otherID, assistantAssistantEvent(longContent))
	if err := store.AppendAssistantSessionEvent(ctx, otherID, []byte("{corrupt-event")); err != nil {
		t.Fatalf("append corrupt event: %v", err)
	}

	list, err := env.runtime.Service.ListSessions(ctx, adminID, 50, 0)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list.Summaries) != 2 {
		t.Fatalf("summaries = %#v, want 2 entries", list.Summaries)
	}
	first := list.Summaries[sessionID]
	if first.PendingApprovalCount != 1 || strings.Contains(first.LastMessagePreview, "gk-1234567890abcdef") ||
		!strings.Contains(first.LastMessagePreview, "[REDACTED]") {
		t.Fatalf("session summary = %+v", first)
	}
	second := list.Summaries[otherID]
	if second.PendingApprovalCount != 0 || utf8.RuneCountInString(second.LastMessagePreview) != 80 ||
		second.LastMessagePreview != string([]rune(longContent)[:80]) {
		t.Fatalf("truncated summary = %+v", second)
	}
	detail, err := env.runtime.Service.SessionDetail(ctx, adminID, sessionID, assistant.AdminAuth{})
	if err != nil {
		t.Fatalf("SessionDetail: %v", err)
	}
	if detail.Summary != first {
		t.Fatalf("detail summary = %+v, want %+v", detail.Summary, first)
	}
}

// TestSessionDetailSnapshotIncludesApprovalWithRunEvent 校验详情快照先读活动 run 事件、再读审批视图：
// 在读取 run 事件时注入新建审批行与 approval_required 事件，时间线必须挂载对应待审批项。
func TestSessionDetailSnapshotIncludesApprovalWithRunEvent(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	ctx := context.Background()
	store := env.fixture.store
	adminID := env.fixture.admin.ID
	sessionID := "detail-approval-race"
	runID := "detail-approval-race-run"
	approvalID := "appr-detail-race"
	runtimeCreateSession(t, store, adminID, "", model.AssistantModeManual, sessionID)
	runtimeClaimRun(t, store, adminID, sessionID, runID, model.AssistantModeManual, time.Now().UTC())

	const callbackName = "test:inject-approval-before-run-events"
	injected := false
	if err := store.UnscopedDB().Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if injected {
			return
		}
		if _, ok := tx.Statement.Dest.(*[]model.AssistantRunEvent); !ok {
			return
		}
		injected = true
		now := time.Now().UTC()
		if err := store.CreateAssistantApproval(ctx, &model.AssistantApproval{
			ID: approvalID, AdminUserID: adminID, SessionID: sessionID, RunID: runID,
			ToolCallID: "call-detail-race", ToolName: "aigate_items", Operation: "PUT /admin/items/1",
			ArgsSHA256: strings.Repeat("c", 64), ModeSnapshot: model.AssistantModeManual,
			Status: model.AssistantApprovalStatusPending, CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
		}); err != nil {
			tx.AddError(err)
			return
		}
		raw, err := json.Marshal(assistant.Event{
			ID: 1, RunID: runID, Type: assistant.EventTypeApprovalRequired,
			Payload: json.RawMessage(`{"approval_id":"appr-detail-race"}`),
		})
		if err != nil {
			tx.AddError(err)
			return
		}
		if err := store.AppendAssistantRunEvent(ctx, runID, 1, raw); err != nil {
			tx.AddError(err)
		}
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}
	t.Cleanup(func() {
		_ = store.UnscopedDB().Callback().Query().Before("gorm:query").Remove(callbackName)
	})

	detail, err := env.runtime.Service.SessionDetail(ctx, adminID, sessionID, assistant.AdminAuth{
		AdminUsername: env.fixture.admin.Username,
	})
	if err != nil {
		t.Fatalf("SessionDetail: %v", err)
	}
	if !injected {
		t.Fatal("test fixture did not inject approval + approval_required before run-event query")
	}
	if detail.ActiveRun == nil || detail.ActiveRun.ID != runID || detail.ActiveRunLastSeq < 1 {
		t.Fatalf("detail active run/cursor = %+v/%d, want run %s with approval_required at seq 1", detail.ActiveRun, detail.ActiveRunLastSeq, runID)
	}
	mounted := false
	for _, item := range detail.Timeline {
		if item.Approval == nil || item.Approval.Approval == nil || item.Approval.Approval.ID != approvalID {
			continue
		}
		mounted = true
		if item.Approval.Approval.Status != model.AssistantApprovalStatusPending {
			t.Fatalf("timeline approval status = %q, want pending", item.Approval.Approval.Status)
		}
	}
	if !mounted {
		t.Fatalf("timeline missing approval %s although approval_required is in run-event snapshot (cursor=%d, approvals=%+v)", approvalID, detail.ActiveRunLastSeq, detail.Approvals)
	}
}
