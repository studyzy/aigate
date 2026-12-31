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

package admin_test

import (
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

	trpcevent "trpc.group/trpc-go/trpc-agent-go/event"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/tencentcloud/aigate/internal/admin"
	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/openapispec"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
)

// ---------------------------------------------------------------------------
// 夹具、替身与辅助
// ---------------------------------------------------------------------------

// assistantFakeHandle 是测试用 RunHandle：阻塞直到取消，取消时关闭事件管道并记录信号。
type assistantFakeHandle struct {
	events     chan *trpcevent.Event
	cancelCh   chan struct{}
	cancelOnce sync.Once
}

// newAssistantFakeHandle 构造阻塞运行句柄。
func newAssistantFakeHandle() *assistantFakeHandle {
	return &assistantFakeHandle{events: make(chan *trpcevent.Event), cancelCh: make(chan struct{})}
}

// Events 返回阻塞的事件管道。
func (h *assistantFakeHandle) Events() <-chan *trpcevent.Event { return h.events }

// Cancel 幂等关闭事件管道并发出取消信号。
func (h *assistantFakeHandle) Cancel() {
	h.cancelOnce.Do(func() {
		close(h.cancelCh)
		close(h.events)
	})
}

// assistantFakeFactory 是测试用 RunnerFactory：记录启动入参，默认返回阻塞句柄。
type assistantFakeFactory struct {
	mu      sync.Mutex
	starts  int
	inputs  []assistant.RunInput
	handles []*assistantFakeHandle
	startFn func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error)
}

// Start 实现 assistant.RunnerFactory。
func (f *assistantFakeFactory) Start(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error) {
	f.mu.Lock()
	f.starts++
	f.inputs = append(f.inputs, in)
	fn := f.startFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, in)
	}
	handle := newAssistantFakeHandle()
	f.mu.Lock()
	f.handles = append(f.handles, handle)
	f.mu.Unlock()
	return handle, nil
}

// setStartFn 替换 Start 行为。
func (f *assistantFakeFactory) setStartFn(fn func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error)) {
	f.mu.Lock()
	f.startFn = fn
	f.mu.Unlock()
}

// snapshot 返回启动次数与入参快照。
func (f *assistantFakeFactory) snapshot() (int, []assistant.RunInput) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts, append([]assistant.RunInput(nil), f.inputs...)
}

// lastHandle 返回最近一次创建的阻塞句柄。
func (f *assistantFakeFactory) lastHandle(t *testing.T) *assistantFakeHandle {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.handles) == 0 {
		t.Fatal("fake runner factory has no blocking handle")
	}
	return f.handles[len(f.handles)-1]
}

// assistantAdminFixture 是管理面助手测试夹具：真实 HTTP 服务 + 真实 assistant.Runtime + 假 Runner。
type assistantAdminFixture struct {
	srv             *httptest.Server
	store           *model.Store
	rt              *assistant.Runtime
	factory         *assistantFakeFactory
	adminID         uint
	adminToken      string
	admin2ID        uint
	admin2Token     string
	userToken       string
	groupAdminToken string
	serviceID       uint
	embeddingID     uint
	decisionID      uint
	mixedID         uint
	mixedDecisionID uint
}

// assistantAdminTestCatalog 构造最小测试目录：含读/写/含密码字段操作。
func assistantAdminTestCatalog() *assistant.Catalog {
	getOp := assistant.OpMeta{
		ID: "get_item", Method: "get", Path: "/admin/items/{id}", Summary: "读取条目", Group: "items",
		ReadOnly: true,
		Params:   []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
	}
	putOp := assistant.OpMeta{
		ID: "update_item", Method: "put", Path: "/admin/items/{id}", Summary: "更新条目", Group: "items",
		Params: []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
	}
	secretOp := assistant.OpMeta{
		ID: "update_secret", Method: "put", Path: "/admin/secret/{id}", Summary: "更新密码", Group: "secret",
		Params: []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
		Body: &openapispec.OpenAPIBody{
			Required: []string{"password"}, Properties: []string{"password"},
			PropertyTypes: map[string]string{"password": "string"},
		},
		SecretFields: []string{"password"},
	}
	return &assistant.Catalog{
		Groups: []assistant.Group{
			{Name: "items", Tools: []assistant.OpMeta{getOp, putOp}},
			{Name: "secret", Tools: []assistant.OpMeta{secretOp}},
		},
		Ops: map[string]assistant.OpMeta{
			"get_item":      getOp,
			"update_item":   putOp,
			"update_secret": secretOp,
		},
	}
}

// seedAssistantAdmin 创建带 token 的管理员（写入分组），返回 ID 与明文 token。
func seedAssistantAdmin(t *testing.T, store *model.Store, name string, groupID uint) (uint, string) {
	t.Helper()
	plain, hash, _, err := model.GenerateToken(model.TokenPrefixAccess)
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	user := &model.User{
		Username: name, Role: model.RoleAdmin, GroupID: groupID,
		APITokenHash: hash, Enabled: true,
	}
	if err := store.CreateUser(context.Background(), user); err != nil {
		t.Fatalf("create admin %s: %v", name, err)
	}
	return user.ID, plain
}

// assistantAdminDecisionModels 经管理面现有建模型/建边夹具补建决策服务模型，
// 以及 chat+决策、两种决策协议两类混合协议服务模型，依次返回其下游模型 ID。
func assistantAdminDecisionModels(t *testing.T, srv *httptest.Server, token string) (uint, uint, uint) {
	t.Helper()
	chatUp := createModel(t, srv, token, "assistant-chat-decision-up", protocol.TypeOpenAICompletions)
	decisionsUp := createModel(t, srv, token, "assistant-decisions-up", protocol.TypeOpenAIDecisions)
	systemOneUp := createModel(t, srv, token, "assistant-systemone-up", protocol.TypeSystemOne)
	decision := createServiceModel(t, srv, token, "assistant-decisions", decisionsUp)
	mixed := createServiceModel(t, srv, token, "assistant-mixed-chat-decision", chatUp, decisionsUp)
	mixedDecisions := createServiceModel(t, srv, token, "assistant-mixed-decisions", decisionsUp, systemOneUp)
	return decision.ID, mixed.ID, mixedDecisions.ID
}

// newAssistantAdminFixture 建一个装配了真实 assistant.Runtime 的管理面 HTTP 服务。
func newAssistantAdminFixture(t *testing.T) *assistantAdminFixture {
	t.Helper()
	store := newTestStore(t)
	ctx := context.Background()

	group := &model.Group{Name: "assistant-web-group"}
	if err := store.CreateGroup(ctx, group); err != nil {
		t.Fatalf("create group: %v", err)
	}
	adminID, adminToken := seedAssistantAdmin(t, store, "assistant-admin", group.ID)
	admin2ID, admin2Token := seedAssistantAdmin(t, store, "assistant-admin-2", group.ID)
	_, userToken := seedUser(t, store, "assistant-plain-user", model.RoleUser, true)
	_, groupAdminToken := seedUser(t, store, "assistant-dept-admin", model.RoleGroupAdmin, true)

	// 上游与下游 chat 服务模型。
	upstream := &model.AIModel{
		Provider: "assistant-mock", ModelID: "assistant-chat-up", ModelName: "assistant-chat-up",
		URL: "https://assistant.invalid/v1", Protocols: []string{protocol.TypeOpenAICompletions},
		Enabled: true, QuotaDay: -1,
	}
	if err := store.CreateProviderModel(ctx, upstream); err != nil {
		t.Fatalf("create upstream: %v", err)
	}
	service := &model.AIModel{Name: "assistant-chat", Enabled: true, RoutingStrategy: "decision", RoutingStrategyArgs: "{}"}
	if err := store.CreateServiceModel(ctx, service); err != nil {
		t.Fatalf("create service model: %v", err)
	}
	if err := store.CreateAIModelTarget(ctx, &model.AIModelTarget{RouterID: service.ID, UpstreamID: upstream.ID, Enabled: true}); err != nil {
		t.Fatalf("create service target: %v", err)
	}

	embeddingUpstream := &model.AIModel{
		Provider: "assistant-mock", ModelID: "assistant-embed-up", ModelName: "assistant-embed-up",
		URL: "https://assistant.invalid/v1", Protocols: []string{protocol.TypeOpenAIEmbeddings},
		Enabled: true, QuotaDay: -1,
	}
	if err := store.CreateProviderModel(ctx, embeddingUpstream); err != nil {
		t.Fatalf("create embedding upstream: %v", err)
	}
	embedding := &model.AIModel{Name: "assistant-embed", Enabled: true, RoutingStrategy: "decision", RoutingStrategyArgs: "{}"}
	if err := store.CreateServiceModel(ctx, embedding); err != nil {
		t.Fatalf("create embedding service model: %v", err)
	}
	if err := store.CreateAIModelTarget(ctx, &model.AIModelTarget{RouterID: embedding.ID, UpstreamID: embeddingUpstream.ID, Enabled: true}); err != nil {
		t.Fatalf("create embedding target: %v", err)
	}

	factory := &assistantFakeFactory{}
	notFound := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	rt, err := assistant.NewRuntime(assistant.RuntimeDeps{
		Store:                store,
		Catalog:              assistantAdminTestCatalog(),
		ModelHandler:         notFound,
		ToolHandler:          notFound,
		RunnerFactory:        factory,
		LeaseRenewInterval:   100 * time.Millisecond,
		CancelPollInterval:   10 * time.Millisecond,
		ApprovalPollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	mux := http.NewServeMux()
	admin.Register(mux, store, billing.NewStoreSource(store), nil, nil, nil, nil, nil, nil, admin.WithAssistant(rt.Service))
	srv := httptest.NewServer(mux)
	decisionID, mixedID, mixedDecisionID := assistantAdminDecisionModels(t, srv, adminToken)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = rt.Service.Shutdown(shutdownCtx)
		srv.Close()
	})
	return &assistantAdminFixture{
		srv: srv, store: store, rt: rt, factory: factory,
		adminID: adminID, adminToken: adminToken,
		admin2ID: admin2ID, admin2Token: admin2Token,
		userToken: userToken, groupAdminToken: groupAdminToken,
		serviceID: service.ID, embeddingID: embedding.ID,
		decisionID: decisionID, mixedID: mixedID, mixedDecisionID: mixedDecisionID,
	}
}

// enableConfig 经 HTTP PUT 启用助手配置（创建内部密钥）并返回响应。
func (f *assistantAdminFixture) enableConfig(t *testing.T) assistantConfigResponse {
	t.Helper()
	status, body := doRequest(t, f.srv, http.MethodPut, "/admin/assistant/config", f.adminToken, map[string]any{
		"enabled": true, "service_model_id": f.serviceID, "reviewer_service_model_id": 0,
		"risk_threshold": 80, "approval_timeout_seconds": 600,
	})
	assertStatus(t, status, http.StatusOK, body)
	return mustDecode[assistantConfigResponse](t, body)
}

// configGet 经 HTTP 读取助手配置视图。
func (f *assistantAdminFixture) configGet(t *testing.T) assistantConfigResponse {
	t.Helper()
	status, body := doRequest(t, f.srv, http.MethodGet, "/admin/assistant/config", f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	return mustDecode[assistantConfigResponse](t, body)
}

// configPut 以给定审查模型保存启用配置，返回状态码与原始响应体。
func (f *assistantAdminFixture) configPut(t *testing.T, reviewerID uint) (int, []byte) {
	t.Helper()
	return doRequest(t, f.srv, http.MethodPut, "/admin/assistant/config", f.adminToken, map[string]any{
		"enabled": true, "service_model_id": f.serviceID, "reviewer_service_model_id": reviewerID,
		"risk_threshold": 80, "approval_timeout_seconds": 600,
	})
}

// keyBindings 经 HTTP 读取内部密钥绑定的服务模型 ID 集合。
func (f *assistantAdminFixture) keyBindings(t *testing.T, keyID uint) map[uint]bool {
	t.Helper()
	status, body := doRequest(t, f.srv, http.MethodGet, "/admin/keys/"+itoa(keyID), f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	key := mustDecode[keyResp](t, body)
	bindings := make(map[uint]bool, len(key.Bindings))
	for _, row := range key.Bindings {
		bindings[row.ServiceModelID] = true
	}
	return bindings
}

// createSession 经 HTTP 创建会话。
func (f *assistantAdminFixture) createSession(t *testing.T, token, title, mode string) assistantSessionResponse {
	t.Helper()
	payload := map[string]any{}
	if title != "" {
		payload["title"] = title
	}
	if mode != "" {
		payload["mode"] = mode
	}
	status, body := doRequest(t, f.srv, http.MethodPost, "/admin/assistant/sessions", token, payload)
	assertStatus(t, status, http.StatusCreated, body)
	return mustDecode[assistantSessionResponse](t, body)
}

// assistantRawRequest 发送原始请求体（用于畸形 JSON 断言）。
func assistantRawRequest(t *testing.T, srv *httptest.Server, method, path, token, body string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, srv.URL+path, reader)
	if err != nil {
		t.Fatalf("build raw request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("raw request %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read raw response: %v", err)
	}
	return resp.StatusCode, raw
}

// assistantStreamDo 发起流式 GET 请求（返回响应头后即可读取流）。
func assistantStreamDo(t *testing.T, ctx context.Context, srv *httptest.Server, path, token string, headers map[string]string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("build stream request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	return client.Do(req)
}

// assistantReadStream 读取完整流响应体并断言响应头。
func assistantReadStream(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream response: %v", err)
	}
	return string(raw)
}

// assistantErrorMessage 从统一错误体提取 message。
func assistantErrorMessage(t *testing.T, body []byte) string {
	t.Helper()
	msg := decodeError(t, body).Error.Message
	if msg == "" {
		t.Fatalf("error message is empty; body: %s", body)
	}
	return msg
}

// assistantAuditRows 读取全部审计行（按倒序）。
func assistantAuditRows(t *testing.T, store *model.Store) []model.AdminAuditLog {
	t.Helper()
	return loadAuditRows(t, store, model.AdminAuditLogFilter{Page: 1, PageSize: 500})
}

// assistantChangeByField 按字段名查找审计差异，找不到返回 (nil, false)。
func assistantChangeByField(changes []map[string]any, field string) (map[string]any, bool) {
	for _, change := range changes {
		if change["field"] == field {
			return change, true
		}
	}
	return nil, false
}

// assistantWaitFor 在超时内轮询条件。
func assistantWaitFor(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// assistantPublishEvent 直接经 Broker 发布运行事件（持久化到 run events）。
func assistantPublishEvent(t *testing.T, rt *assistant.Runtime, runID, eventType, payload string) {
	t.Helper()
	rt.Broker.Publish(context.Background(), runID, assistant.Event{Type: eventType, Payload: json.RawMessage(payload)})
}

// assistantAssertNoInternalApprovalFields 断言审批响应不泄露内部密文/哈希/归属列。
func assistantAssertNoInternalApprovalFields(t *testing.T, body []byte) {
	t.Helper()
	raw := string(body)
	for _, forbidden := range []string{"arguments_enc", "args_sha256", "admin_user_id"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("response leaks internal field %q: %s", forbidden, raw)
		}
	}
}

// ---------------------------------------------------------------------------
// 响应结构（仅测试使用，与 DTO 契约一致）
// ---------------------------------------------------------------------------

type assistantConfigResponse struct {
	Enabled                     bool   `json:"enabled"`
	Ready                       bool   `json:"ready"`
	ReadyReason                 string `json:"ready_reason"`
	ServiceModelID              uint   `json:"service_model_id"`
	ServiceModelName            string `json:"service_model_name"`
	ServiceModelValid           bool   `json:"service_model_valid"`
	ServiceModelProblem         string `json:"service_model_problem"`
	ReviewerServiceModelID      uint   `json:"reviewer_service_model_id"`
	ReviewerServiceModelName    string `json:"reviewer_service_model_name"`
	ReviewerServiceModelValid   bool   `json:"reviewer_service_model_valid"`
	ReviewerServiceModelProblem string `json:"reviewer_service_model_problem"`
	RiskThreshold               int    `json:"risk_threshold"`
	ApprovalTimeoutSeconds      int    `json:"approval_timeout_seconds"`
	InternalKey                 struct {
		ID            uint    `json:"id"`
		Name          string  `json:"name"`
		Prefix        string  `json:"prefix"`
		OwnerID       uint    `json:"owner_id"`
		OwnerUsername string  `json:"owner_username"`
		OwnerEnabled  bool    `json:"owner_enabled"`
		Enabled       bool    `json:"enabled"`
		ExpiresAt     *string `json:"expires_at"`
		Status        string  `json:"status"`
		Ready         bool    `json:"ready"`
		ReadyReason   string  `json:"ready_reason"`
	} `json:"internal_key"`
	UpdatedBy         uint   `json:"updated_by"`
	UpdatedByUsername string `json:"updated_by_username"`
	UpdatedAt         string `json:"updated_at"`
	Version           int    `json:"version"`
}

type assistantSessionResponse struct {
	ID                   string `json:"id"`
	Title                string `json:"title"`
	Mode                 string `json:"mode"`
	ActiveRunID          string `json:"active_run_id"`
	LastMessagePreview   string `json:"last_message_preview"`
	PendingApprovalCount int    `json:"pending_approval_count"`
	CreatedAt            string `json:"created_at"`
	UpdatedAt            string `json:"updated_at"`
}

type assistantSessionListResponse struct {
	Sessions []assistantSessionResponse `json:"sessions"`
	Total    int64                      `json:"total"`
	Page     int                        `json:"page"`
	PageSize int                        `json:"page_size"`
}

type assistantRunResponse struct {
	ID              string  `json:"id"`
	SessionID       string  `json:"session_id"`
	ModeSnapshot    string  `json:"mode_snapshot"`
	Status          string  `json:"status"`
	CancelRequested bool    `json:"cancel_requested"`
	ErrorCode       string  `json:"error_code"`
	ErrorMessage    string  `json:"error_message"`
	StartedAt       string  `json:"started_at"`
	EndedAt         *string `json:"ended_at"`
	LastEventSeq    int64   `json:"last_event_seq"`
}

type assistantSessionDetailResponse struct {
	Session   assistantSessionResponse `json:"session"`
	Messages  []json.RawMessage        `json:"messages"`
	Approvals []json.RawMessage        `json:"approvals"`
	Cards     []json.RawMessage        `json:"cards"`
	ActiveRun *assistantRunResponse    `json:"active_run"`
	Timeline  []struct {
		ID         string `json:"id"`
		Kind       string `json:"kind"`
		ToolCallID string `json:"tool_call_id"`
		ApprovalID string `json:"approval_id"`
	} `json:"timeline"`
}

type assistantApprovalResponse struct {
	ID           string  `json:"id"`
	SessionID    string  `json:"session_id"`
	RunID        string  `json:"run_id"`
	ToolCallID   string  `json:"tool_call_id"`
	ToolName     string  `json:"tool_name"`
	Operation    string  `json:"operation"`
	ModeSnapshot string  `json:"mode_snapshot"`
	Status       string  `json:"status"`
	RiskScore    int     `json:"risk_score"`
	RiskLevel    string  `json:"risk_level"`
	DecidedBy    string  `json:"decided_by"`
	Reason       string  `json:"reason"`
	HTTPStatus   int     `json:"http_status"`
	CreatedAt    string  `json:"created_at"`
	DecidedAt    *string `json:"decided_at"`
	ExecutedAt   *string `json:"executed_at"`
	ExpiresAt    string  `json:"expires_at"`
}

type assistantStartRunResponse struct {
	RunID string `json:"run_id"`
	Mode  string `json:"mode"`
}

type assistantOKResponse struct {
	OK bool `json:"ok"`
}

// ---------------------------------------------------------------------------
// 用例
// ---------------------------------------------------------------------------

// TestAssistantRoutesRequireAdmin 断言 11 条路由全部仅在 RequireAdmin 之后：未登录 401、
// 普通用户与 group_admin 403、admin 可进入 handler（非 401/403）。
func TestAssistantRoutesRequireAdmin(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	routes := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/admin/assistant/config", nil},
		{http.MethodPut, "/admin/assistant/config", map[string]any{}},
		{http.MethodGet, "/admin/assistant/sessions", nil},
		{http.MethodPost, "/admin/assistant/sessions", map[string]any{}},
		{http.MethodGet, "/admin/assistant/sessions/ses-missing", nil},
		{http.MethodPut, "/admin/assistant/sessions/ses-missing", map[string]any{}},
		{http.MethodDelete, "/admin/assistant/sessions/ses-missing", nil},
		{http.MethodPost, "/admin/assistant/sessions/ses-missing/messages", map[string]any{"content": "hi"}},
		{http.MethodGet, "/admin/assistant/sessions/ses-missing/stream", nil},
		{http.MethodPost, "/admin/assistant/sessions/ses-missing/cancel", nil},
		{http.MethodPost, "/admin/assistant/approvals/apr-missing/decision", map[string]any{"approve": true}},
	}
	for _, route := range routes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			status, body := doRequest(t, f.srv, route.method, route.path, "", route.body)
			assertStatus(t, status, http.StatusUnauthorized, body)
			status, body = doRequest(t, f.srv, route.method, route.path, f.userToken, route.body)
			assertStatus(t, status, http.StatusForbidden, body)
			status, body = doRequest(t, f.srv, route.method, route.path, f.groupAdminToken, route.body)
			assertStatus(t, status, http.StatusForbidden, body)
			status, body = doRequest(t, f.srv, route.method, route.path, f.adminToken, route.body)
			if status == http.StatusUnauthorized || status == http.StatusForbidden {
				t.Errorf("admin request %s %s rejected with %d, want handler-level status; body: %s", route.method, route.path, status, body)
			}
		})
	}
}

// TestAssistantConfigGetDefaults 断言未配置时 GET config 仍 200 且 ready=false。
func TestAssistantConfigGetDefaults(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	status, body := doRequest(t, f.srv, http.MethodGet, "/admin/assistant/config", f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	cfg := mustDecode[assistantConfigResponse](t, body)
	if cfg.Enabled || cfg.Ready {
		t.Fatalf("default config enabled/ready = %v/%v, want false/false", cfg.Enabled, cfg.Ready)
	}
	if cfg.ReadyReason != "assistant is disabled" {
		t.Errorf("ready_reason = %q, want assistant is disabled", cfg.ReadyReason)
	}
	if cfg.InternalKey.ID != 0 || cfg.InternalKey.Status != "missing" || cfg.InternalKey.Ready {
		t.Errorf("internal_key = %+v, want missing", cfg.InternalKey)
	}
	if cfg.Version != 0 || cfg.ServiceModelID != 0 || cfg.ServiceModelValid {
		t.Errorf("default config fields = %+v", cfg)
	}
	raw := string(body)
	for _, forbidden := range []string{"internal_key_enc", "proxy_token_hash", "enc:v2:", `"token"`} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("config response leaks %q: %s", forbidden, raw)
		}
	}
}

// TestAssistantConfigValidationErrors 断言非法配置返回 400 且不产生审计行。
func TestAssistantConfigValidationErrors(t *testing.T) {

	f := newAssistantAdminFixture(t)
	cases := []struct {
		name    string
		body    any
		rawBody string
		wantSub string
	}{
		{name: "missing service model", body: map[string]any{
			"enabled": true, "risk_threshold": 80, "approval_timeout_seconds": 600,
		}, wantSub: "service_model_id"},
		{name: "threshold too high", body: map[string]any{
			"enabled": true, "service_model_id": f.serviceID, "risk_threshold": 101, "approval_timeout_seconds": 600,
		}, wantSub: "risk_threshold"},
		{name: "threshold negative", body: map[string]any{
			"enabled": true, "service_model_id": f.serviceID, "risk_threshold": -1, "approval_timeout_seconds": 600,
		}, wantSub: "risk_threshold"},
		{name: "timeout too low", body: map[string]any{
			"enabled": true, "service_model_id": f.serviceID, "risk_threshold": 80, "approval_timeout_seconds": 29,
		}, wantSub: "approval_timeout_seconds"},
		{name: "timeout too high", body: map[string]any{
			"enabled": true, "service_model_id": f.serviceID, "risk_threshold": 80, "approval_timeout_seconds": 1801,
		}, wantSub: "approval_timeout_seconds"},
		{name: "unknown service model", body: map[string]any{
			"enabled": true, "service_model_id": 999999, "risk_threshold": 80, "approval_timeout_seconds": 600,
		}, wantSub: "not found"},
		{name: "non-chat service model", body: map[string]any{
			"enabled": true, "service_model_id": f.embeddingID, "risk_threshold": 80, "approval_timeout_seconds": 600,
		}, wantSub: "chat"},
		{name: "empty body", body: map[string]any{}, wantSub: "service_model_id"},
		{name: "malformed json", rawBody: "{", wantSub: "json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var status int
			var body []byte
			if tc.rawBody != "" {
				status, body = assistantRawRequest(t, f.srv, http.MethodPut, "/admin/assistant/config", f.adminToken, tc.rawBody)
			} else {
				status, body = doRequest(t, f.srv, http.MethodPut, "/admin/assistant/config", f.adminToken, tc.body)
			}
			assertStatus(t, status, http.StatusBadRequest, body)
			msg := assistantErrorMessage(t, body)
			if !strings.Contains(strings.ToLower(msg), tc.wantSub) {
				t.Errorf("error message = %q, want substring %q", msg, tc.wantSub)
			}
		})
	}
	rows := loadAuditRows(t, f.store, model.AdminAuditLogFilter{ResourceType: model.AuditResourceAssistantConfig, Page: 1, PageSize: 50})
	if len(rows) != 0 {
		t.Errorf("failed config PUTs produced %d audit rows, want 0: %+v", len(rows), rows)
	}
	// 失败保存后仍为默认配置。
	status, body := doRequest(t, f.srv, http.MethodGet, "/admin/assistant/config", f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if cfg := mustDecode[assistantConfigResponse](t, body); cfg.Enabled || cfg.Ready {
		t.Errorf("config changed after failed PUTs: %+v", cfg)
	}
}

// TestAssistantConfigEnableAuditAndNoSecretLeak 断言启用配置创建内部密钥且响应/审计不泄露秘密。
func TestAssistantConfigEnableAuditAndNoSecretLeak(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	ctx := context.Background()
	status, body := doRequest(t, f.srv, http.MethodPut, "/admin/assistant/config", f.adminToken, map[string]any{
		"enabled": true, "service_model_id": f.serviceID, "reviewer_service_model_id": 0,
		"risk_threshold": 80, "approval_timeout_seconds": 600,
	})
	assertStatus(t, status, http.StatusOK, body)
	cfg := mustDecode[assistantConfigResponse](t, body)
	if !cfg.Enabled || !cfg.Ready {
		t.Fatalf("enabled/ready = %v/%v, want true/true", cfg.Enabled, cfg.Ready)
	}
	if cfg.ServiceModelID != f.serviceID || cfg.ServiceModelName != "assistant-chat" || !cfg.ServiceModelValid {
		t.Errorf("service model view = %+v", cfg)
	}
	if cfg.RiskThreshold != 80 || cfg.ApprovalTimeoutSeconds != 600 || cfg.ReviewerServiceModelID != 0 {
		t.Errorf("scalar fields = %+v", cfg)
	}
	if cfg.InternalKey.ID == 0 || cfg.InternalKey.Status != "ready" || !cfg.InternalKey.Ready || cfg.InternalKey.Prefix == "" {
		t.Errorf("internal_key = %+v, want ready with prefix", cfg.InternalKey)
	}
	if cfg.InternalKey.OwnerID != f.adminID || cfg.InternalKey.OwnerUsername != "assistant-admin" {
		t.Errorf("internal_key owner = %d/%q", cfg.InternalKey.OwnerID, cfg.InternalKey.OwnerUsername)
	}
	if cfg.UpdatedBy != f.adminID || cfg.UpdatedByUsername != "assistant-admin" {
		t.Errorf("updated_by = %d/%q", cfg.UpdatedBy, cfg.UpdatedByUsername)
	}
	if cfg.Version != 1 || cfg.UpdatedAt == "" {
		t.Errorf("version/updated_at = %d/%q", cfg.Version, cfg.UpdatedAt)
	}
	raw := string(body)
	for _, forbidden := range []string{"internal_key_enc", "proxy_token_hash", "arguments_enc", "args_sha256", "enc:v2:", `"token"`} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("config response leaks %q: %s", forbidden, raw)
		}
	}
	row, err := f.store.GetAssistantConfig(ctx)
	if err != nil {
		t.Fatalf("GetAssistantConfig: %v", err)
	}
	plain, err := crypto.Open(row.InternalKeyEnc)
	if err != nil || plain == "" {
		t.Fatalf("open internal key ciphertext: plain=%q err=%v", plain, err)
	}
	key, err := f.store.GetAPIKeyByID(ctx, row.InternalKeyID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID: %v", err)
	}
	if strings.Contains(raw, plain) || strings.Contains(raw, row.InternalKeyEnc) || strings.Contains(raw, key.ProxyTokenHash) {
		t.Errorf("config response leaks key material: %s", raw)
	}

	auditRows := loadAuditRows(t, f.store, model.AdminAuditLogFilter{ResourceType: model.AuditResourceAssistantConfig, Action: "update", Page: 1, PageSize: 50})
	if len(auditRows) != 1 {
		t.Fatalf("config audit rows = %d, want 1", len(auditRows))
	}
	auditRow := auditRows[0]
	if auditRow.ActorUsername != "assistant-admin" || auditRow.ResourceName != "assistant_config" ||
		auditRow.ResourceID != 0 || auditRow.StatusCode != http.StatusOK || auditRow.Method != http.MethodPut {
		t.Errorf("config audit row = %+v", auditRow)
	}
	changes := decodeAuditChanges(t, auditRow)
	enabledChange := auditChangeByField(t, changes, "enabled")
	if enabledChange["before"] != false || enabledChange["after"] != true {
		t.Errorf("enabled change = %+v", enabledChange)
	}
	if change, ok := assistantChangeByField(changes, "internal_key_rebuilt"); !ok || change["after"] != true {
		t.Errorf("first save missing internal_key_rebuilt marker: %+v", changes)
	}
	if _, ok := assistantChangeByField(changes, "internal_key_rebuild_requested"); ok {
		t.Errorf("first save unexpectedly marked rebuild requested: %+v", changes)
	}
	if strings.Contains(auditRow.ChangesJSON, plain) || strings.Contains(auditRow.ChangesJSON, row.InternalKeyEnc) ||
		strings.Contains(auditRow.ChangesJSON, key.ProxyTokenHash) {
		t.Errorf("config audit changes leak key material: %s", auditRow.ChangesJSON)
	}

	// 第二次保存：版本递增、密钥沿用、阈值/超时变化记入审计。
	status, body = doRequest(t, f.srv, http.MethodPut, "/admin/assistant/config", f.adminToken, map[string]any{
		"enabled": true, "service_model_id": f.serviceID, "reviewer_service_model_id": 0,
		"risk_threshold": 70, "approval_timeout_seconds": 900,
	})
	assertStatus(t, status, http.StatusOK, body)
	cfg2 := mustDecode[assistantConfigResponse](t, body)
	if cfg2.Version != 2 || cfg2.RiskThreshold != 70 || cfg2.ApprovalTimeoutSeconds != 900 || !cfg2.Ready {
		t.Errorf("second save = %+v", cfg2)
	}
	if cfg2.InternalKey.ID != cfg.InternalKey.ID {
		t.Errorf("internal key changed on normal save: %d -> %d", cfg.InternalKey.ID, cfg2.InternalKey.ID)
	}
	auditRows = loadAuditRows(t, f.store, model.AdminAuditLogFilter{ResourceType: model.AuditResourceAssistantConfig, Action: "update", Page: 1, PageSize: 50})
	if len(auditRows) != 2 {
		t.Fatalf("config audit rows = %d, want 2", len(auditRows))
	}
	changes = decodeAuditChanges(t, auditRows[0])
	riskChange := auditChangeByField(t, changes, "risk_threshold")
	if riskChange["before"] != float64(80) || riskChange["after"] != float64(70) {
		t.Errorf("risk_threshold change = %+v", riskChange)
	}
	timeoutChange := auditChangeByField(t, changes, "approval_timeout_seconds")
	if timeoutChange["before"] != float64(600) || timeoutChange["after"] != float64(900) {
		t.Errorf("approval_timeout_seconds change = %+v", timeoutChange)
	}
	if _, ok := assistantChangeByField(changes, "internal_key_rebuilt"); ok {
		t.Errorf("normal config save falsely marked hidden key rebuilt: %+v", changes)
	}

	// 重建内部密钥：原地更换哈希与密文，响应仍不泄露新密钥。
	oldKey := key
	status, body = doRequest(t, f.srv, http.MethodPut, "/admin/assistant/config", f.adminToken, map[string]any{
		"enabled": true, "service_model_id": f.serviceID, "reviewer_service_model_id": 0,
		"risk_threshold": 70, "approval_timeout_seconds": 900, "rebuild_internal_key": true,
	})
	assertStatus(t, status, http.StatusOK, body)
	cfg3 := mustDecode[assistantConfigResponse](t, body)
	if cfg3.InternalKey.ID != cfg.InternalKey.ID || !cfg3.Ready {
		t.Errorf("rebuilt config = %+v", cfg3)
	}
	rebuiltRow, err := f.store.GetAssistantConfig(ctx)
	if err != nil {
		t.Fatalf("GetAssistantConfig after rebuild: %v", err)
	}
	newPlain, err := crypto.Open(rebuiltRow.InternalKeyEnc)
	if err != nil || newPlain == "" {
		t.Fatalf("open rebuilt ciphertext: plain=%q err=%v", newPlain, err)
	}
	newKey, err := f.store.GetAPIKeyByID(ctx, rebuiltRow.InternalKeyID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID after rebuild: %v", err)
	}
	if newPlain == plain || newKey.ProxyTokenHash == oldKey.ProxyTokenHash {
		t.Errorf("internal key was not rebuilt")
	}
	raw = string(body)
	if strings.Contains(raw, newPlain) || strings.Contains(raw, rebuiltRow.InternalKeyEnc) {
		t.Errorf("rebuilt config response leaks key material: %s", raw)
	}
	auditRows = loadAuditRows(t, f.store, model.AdminAuditLogFilter{ResourceType: model.AuditResourceAssistantConfig, Action: "update", Page: 1, PageSize: 50})
	if len(auditRows) != 3 {
		t.Fatalf("config audit rows = %d, want 3", len(auditRows))
	}
	changes = decodeAuditChanges(t, auditRows[0])
	if change, ok := assistantChangeByField(changes, "internal_key_rebuilt"); !ok || change["after"] != true {
		t.Errorf("explicit rebuild missing internal_key_rebuilt marker: %+v", changes)
	}
	if change, ok := assistantChangeByField(changes, "internal_key_rebuild_requested"); !ok || change["after"] != true {
		t.Errorf("explicit rebuild missing internal_key_rebuild_requested marker: %+v", changes)
	}
	if change, ok := assistantChangeByField(changes, "internal_key_prefix_changed"); !ok || change["after"] != true {
		t.Errorf("explicit rebuild missing internal_key_prefix_changed marker: %+v", changes)
	}
	if _, ok := assistantChangeByField(changes, "internal_key_owner_id"); ok {
		t.Errorf("same-owner rebuild unexpectedly reported owner change: %+v", changes)
	}
	if strings.Contains(auditRows[0].ChangesJSON, newPlain) || strings.Contains(auditRows[0].ChangesJSON, rebuiltRow.InternalKeyEnc) ||
		strings.Contains(auditRows[0].ChangesJSON, newKey.ProxyTokenHash) {
		t.Errorf("explicit rebuild audit changes leak key material: %s", auditRows[0].ChangesJSON)
	}

	// 隐式修复：先停用内部密钥，再普通保存配置（不带 rebuild_internal_key）应原地重建密钥，
	// 审计记录 rebuilt/前缀变化/状态修复，但不标记显式 rebuild_requested。
	if _, err := f.store.UpdateAPIKey(ctx, rebuiltRow.InternalKeyID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable internal key: %v", err)
	}
	status, body = doRequest(t, f.srv, http.MethodPut, "/admin/assistant/config", f.adminToken, map[string]any{
		"enabled": true, "service_model_id": f.serviceID, "reviewer_service_model_id": 0,
		"risk_threshold": 70, "approval_timeout_seconds": 900,
	})
	assertStatus(t, status, http.StatusOK, body)
	cfgRepaired := mustDecode[assistantConfigResponse](t, body)
	if cfgRepaired.Version != 4 || !cfgRepaired.Ready || cfgRepaired.InternalKey.OwnerID != f.adminID {
		t.Errorf("implicit repair config = %+v", cfgRepaired)
	}
	repairedRow, err := f.store.GetAssistantConfig(ctx)
	if err != nil {
		t.Fatalf("GetAssistantConfig after implicit repair: %v", err)
	}
	repairedKey, err := f.store.GetAPIKeyByID(ctx, repairedRow.InternalKeyID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID after implicit repair: %v", err)
	}
	if repairedKey.ProxyTokenPrefix == newKey.ProxyTokenPrefix {
		t.Errorf("implicit repair did not rotate internal key prefix")
	}
	auditRows = loadAuditRows(t, f.store, model.AdminAuditLogFilter{ResourceType: model.AuditResourceAssistantConfig, Action: "update", Page: 1, PageSize: 50})
	if len(auditRows) != 4 {
		t.Fatalf("config audit rows = %d, want 4", len(auditRows))
	}
	changes = decodeAuditChanges(t, auditRows[0])
	if change, ok := assistantChangeByField(changes, "internal_key_rebuilt"); !ok || change["after"] != true {
		t.Errorf("implicit repair missing internal_key_rebuilt marker: %+v", changes)
	}
	if _, ok := assistantChangeByField(changes, "internal_key_rebuild_requested"); ok {
		t.Errorf("implicit repair falsely marked explicit rebuild requested: %+v", changes)
	}
	if change, ok := assistantChangeByField(changes, "internal_key_prefix_changed"); !ok || change["after"] != true {
		t.Errorf("implicit repair missing internal_key_prefix_changed marker: %+v", changes)
	}
	if change, ok := assistantChangeByField(changes, "internal_key_status"); !ok || change["before"] != "disabled" || change["after"] != "ready" {
		t.Errorf("implicit repair internal_key_status change = %+v (ok=%t)", change, ok)
	}
	if change, ok := assistantChangeByField(changes, "internal_key_ready"); !ok || change["before"] != false || change["after"] != true {
		t.Errorf("implicit repair internal_key_ready change = %+v (ok=%t)", change, ok)
	}
	if change, ok := assistantChangeByField(changes, "internal_key_enabled_changed"); !ok || change["after"] != true {
		t.Errorf("implicit repair missing internal_key_enabled_changed marker: %+v", changes)
	}

	// 显式接管：另一管理员带 rebuild_internal_key=true 保存配置，密钥属主转移且审计可辨识。
	status, body = doRequest(t, f.srv, http.MethodPut, "/admin/assistant/config", f.admin2Token, map[string]any{
		"enabled": true, "service_model_id": f.serviceID, "reviewer_service_model_id": 0,
		"risk_threshold": 70, "approval_timeout_seconds": 900, "rebuild_internal_key": true,
	})
	assertStatus(t, status, http.StatusOK, body)
	cfgTaken := mustDecode[assistantConfigResponse](t, body)
	if cfgTaken.Version != 5 || !cfgTaken.Ready || cfgTaken.InternalKey.OwnerID != f.admin2ID ||
		cfgTaken.InternalKey.OwnerUsername != "assistant-admin-2" || cfgTaken.UpdatedBy != f.admin2ID {
		t.Errorf("ownership takeover config = %+v", cfgTaken)
	}
	auditRows = loadAuditRows(t, f.store, model.AdminAuditLogFilter{ResourceType: model.AuditResourceAssistantConfig, Action: "update", Page: 1, PageSize: 50})
	if len(auditRows) != 5 {
		t.Fatalf("config audit rows = %d, want 5", len(auditRows))
	}
	takeoverRow := auditRows[0]
	if takeoverRow.ActorUsername != "assistant-admin-2" {
		t.Errorf("takeover audit actor = %q", takeoverRow.ActorUsername)
	}
	changes = decodeAuditChanges(t, takeoverRow)
	ownerChange := auditChangeByField(t, changes, "internal_key_owner_id")
	if ownerChange["before"] != float64(f.adminID) || ownerChange["after"] != float64(f.admin2ID) {
		t.Errorf("internal_key_owner_id change = %+v", ownerChange)
	}
	if change, ok := assistantChangeByField(changes, "internal_key_rebuilt"); !ok || change["after"] != true {
		t.Errorf("takeover missing internal_key_rebuilt marker: %+v", changes)
	}
	if change, ok := assistantChangeByField(changes, "internal_key_rebuild_requested"); !ok || change["after"] != true {
		t.Errorf("takeover missing internal_key_rebuild_requested marker: %+v", changes)
	}
	if change, ok := assistantChangeByField(changes, "internal_key_prefix_changed"); !ok || change["after"] != true {
		t.Errorf("takeover missing internal_key_prefix_changed marker: %+v", changes)
	}

	// 禁用：ready=false，原因正确。
	status, body = doRequest(t, f.srv, http.MethodPut, "/admin/assistant/config", f.adminToken, map[string]any{
		"enabled": false, "service_model_id": f.serviceID, "reviewer_service_model_id": 0,
		"risk_threshold": 70, "approval_timeout_seconds": 900,
	})
	assertStatus(t, status, http.StatusOK, body)
	cfg4 := mustDecode[assistantConfigResponse](t, body)
	if cfg4.Enabled || cfg4.Ready || cfg4.ReadyReason != "assistant is disabled" || cfg4.Version != 6 {
		t.Errorf("disabled config = %+v", cfg4)
	}
	auditRows = loadAuditRows(t, f.store, model.AdminAuditLogFilter{ResourceType: model.AuditResourceAssistantConfig, Action: "update", Page: 1, PageSize: 50})
	if len(auditRows) != 6 {
		t.Errorf("config audit rows after disable = %d, want 6", len(auditRows))
	}
}

// TestAssistantConfigDecisionReviewerAccepted 断言 mode=decisions 的服务模型可作为审查模型：
// PUT 返回 200，GET 的审查模型有效/就绪字段正确，内部密钥绑定同时包含助手模型与决策模型。
func TestAssistantConfigDecisionReviewerAccepted(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	status, body := f.configPut(t, f.decisionID)
	assertStatus(t, status, http.StatusOK, body)
	cfg := mustDecode[assistantConfigResponse](t, body)
	if cfg.ReviewerServiceModelID != f.decisionID || cfg.ReviewerServiceModelName != "assistant-decisions" ||
		!cfg.ReviewerServiceModelValid || !cfg.Ready || cfg.Version != 1 {
		t.Fatalf("decision reviewer config = %+v", cfg)
	}
	got := f.configGet(t)
	if !got.Ready || got.ReadyReason != "" || !got.ReviewerServiceModelValid ||
		got.ReviewerServiceModelID != f.decisionID || got.ReviewerServiceModelName != "assistant-decisions" ||
		got.ReviewerServiceModelProblem != "" {
		t.Fatalf("GET config = %+v", got)
	}

	// 决策模型不属于 chat 审查兼容白名单，reviewer_compatible 语义不变。
	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/service-models", f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	found := false
	for _, row := range mustDecode[serviceModelListResp](t, body).ServiceModels {
		if row.ID != f.decisionID {
			continue
		}
		found = true
		if row.Mode != provider.ModeDecisions || row.ReviewerCompatible {
			t.Errorf("decision service model list view = %+v, want mode=decisions and reviewer_compatible=false", row)
		}
	}
	if !found {
		t.Fatalf("decision service model %d missing from list", f.decisionID)
	}

	bindings := f.keyBindings(t, cfg.InternalKey.ID)
	if !bindings[f.serviceID] || !bindings[f.decisionID] || len(bindings) != 2 {
		t.Fatalf("internal key bindings = %v, want {%d, %d}", bindings, f.serviceID, f.decisionID)
	}
}

// TestAssistantConfigMixedProtocolReviewerRejected 断言混合协议审查模型被 400 拒绝且错误体为英文，
// 失败保存不写入配置。
func TestAssistantConfigMixedProtocolReviewerRejected(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	f.enableConfig(t)
	before := f.configGet(t)
	cases := []struct {
		name string
		id   uint
	}{
		{name: "chat and decision protocols", id: f.mixedID},
		{name: "two decision protocols", id: f.mixedDecisionID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := f.configPut(t, tc.id)
			assertStatus(t, status, http.StatusBadRequest, body)
			want := "invalid assistant configuration: reviewer service model must use exactly one decision protocol (mixed protocols are not supported)"
			if msg := assistantErrorMessage(t, body); msg != want {
				t.Errorf("error message = %q, want English reason %q", msg, want)
			}
			after := f.configGet(t)
			if after.Version != before.Version || after.ReviewerServiceModelID != before.ReviewerServiceModelID ||
				after.ReviewerServiceModelName != before.ReviewerServiceModelName || !after.Ready {
				t.Fatalf("config changed after rejected PUT: %+v -> %+v", before, after)
			}
		})
	}
}

// TestAssistantConfigDecisionReviewerKeyBinding 覆盖决策审查模型绑定缺失后的未就绪判定
// 与重新保存配置后的绑定修复。
func TestAssistantConfigDecisionReviewerKeyBinding(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	status, body := f.configPut(t, f.decisionID)
	assertStatus(t, status, http.StatusOK, body)
	cfg := mustDecode[assistantConfigResponse](t, body)
	if !cfg.Ready || cfg.InternalKey.ID == 0 {
		t.Fatalf("initial decision reviewer config = %+v", cfg)
	}

	// 只移除决策审查模型绑定，保留助手模型绑定。
	if err := f.store.ReplaceKeyServiceModels(context.Background(), cfg.InternalKey.ID, []uint{f.serviceID}); err != nil {
		t.Fatalf("ReplaceKeyServiceModels: %v", err)
	}
	missing := f.configGet(t)
	if missing.Ready || !strings.Contains(missing.ReadyReason, "binding") {
		t.Fatalf("config after binding removal = %+v, want ready=false with binding reason", missing)
	}
	if bindings := f.keyBindings(t, cfg.InternalKey.ID); bindings[f.decisionID] {
		t.Errorf("decision reviewer binding still present: %v", bindings)
	}

	// 重新保存配置补回绑定并恢复就绪。
	status, body = f.configPut(t, f.decisionID)
	assertStatus(t, status, http.StatusOK, body)
	restored := mustDecode[assistantConfigResponse](t, body)
	if !restored.Ready || restored.ReadyReason != "" || !restored.ReviewerServiceModelValid {
		t.Fatalf("restored config = %+v", restored)
	}
	bindings := f.keyBindings(t, restored.InternalKey.ID)
	if !bindings[f.serviceID] || !bindings[f.decisionID] {
		t.Errorf("internal key bindings after resave = %v, want {%d, %d}", bindings, f.serviceID, f.decisionID)
	}
	if got := f.configGet(t); !got.Ready || got.ReadyReason != "" {
		t.Errorf("GET config after resave = %+v, want ready=true", got)
	}
}

// TestAssistantSessionsCRUDPaginationOwnershipAndAudit 断言会话 CRUD、分页契约、owner 隔离与审计。
func TestAssistantSessionsCRUDPaginationOwnershipAndAudit(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)

	status, body := doRequest(t, f.srv, http.MethodPost, "/admin/assistant/sessions", f.adminToken, map[string]any{})
	assertStatus(t, status, http.StatusCreated, body)
	raw := string(body)
	if strings.Contains(raw, "admin_user_id") || strings.Contains(raw, `"state"`) {
		t.Errorf("session response leaks internal fields: %s", raw)
	}
	s0 := mustDecode[assistantSessionResponse](t, body)
	if s0.ID == "" || s0.Mode != "manual" || s0.Title != "" || s0.CreatedAt == "" || s0.UpdatedAt == "" || s0.ActiveRunID != "" {
		t.Errorf("default session = %+v", s0)
	}

	status, body = doRequest(t, f.srv, http.MethodPost, "/admin/assistant/sessions", f.adminToken, map[string]any{
		"title": "  Chat One  ", "mode": "auto_review",
	})
	assertStatus(t, status, http.StatusCreated, body)
	s1 := mustDecode[assistantSessionResponse](t, body)
	if s1.Title != "Chat One" || s1.Mode != "auto_review" {
		t.Errorf("created session = %+v", s1)
	}

	status, body = doRequest(t, f.srv, http.MethodPost, "/admin/assistant/sessions", f.adminToken, map[string]any{"mode": "bogus"})
	assertStatus(t, status, http.StatusBadRequest, body)
	assistantErrorMessage(t, body)

	status, body = doRequest(t, f.srv, http.MethodPost, "/admin/assistant/sessions", f.adminToken, map[string]any{
		"title": strings.Repeat("x", 300),
	})
	assertStatus(t, status, http.StatusCreated, body)
	s2 := mustDecode[assistantSessionResponse](t, body)
	if got := len([]rune(s2.Title)); got != 191 {
		t.Errorf("long title rune length = %d, want 191", got)
	}

	s3 := f.createSession(t, f.adminToken, "s3", "manual")
	s4 := f.createSession(t, f.adminToken, "s4", "full_auto")

	// 列表分页：默认/page/page_size，响应含 total/page/page_size。
	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions?page=1&page_size=2", f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	list := mustDecode[assistantSessionListResponse](t, body)
	if list.Total != 5 || list.Page != 1 || list.PageSize != 2 || len(list.Sessions) != 2 {
		t.Errorf("page 1 list = %+v", list)
	}
	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions?page=3&page_size=2", f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	list = mustDecode[assistantSessionListResponse](t, body)
	if list.Total != 5 || len(list.Sessions) != 1 {
		t.Errorf("page 3 list = %+v", list)
	}
	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions?page=2&page_size=9999", f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	list = mustDecode[assistantSessionListResponse](t, body)
	if list.PageSize != 500 || list.Page != 2 {
		t.Errorf("clamped page_size = %d, page = %d; want 500/2", list.PageSize, list.Page)
	}
	for _, query := range []string{"page=0", "page=abc", "page_size=0", "page_size=abc"} {
		status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions?"+query, f.adminToken, nil)
		assertStatus(t, status, http.StatusBadRequest, body)
	}

	// owner 隔离：第二个管理员看不到也改不到别人的会话。
	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions", f.admin2Token, nil)
	assertStatus(t, status, http.StatusOK, body)
	otherList := mustDecode[assistantSessionListResponse](t, body)
	if otherList.Total != 0 || len(otherList.Sessions) != 0 {
		t.Errorf("other admin list = %+v, want empty", otherList)
	}
	if !strings.Contains(string(body), `"sessions":[]`) {
		t.Errorf("empty list must serialize sessions as []: %s", body)
	}
	for _, req := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/admin/assistant/sessions/" + s0.ID, nil},
		{http.MethodPut, "/admin/assistant/sessions/" + s0.ID, map[string]any{"title": "hack"}},
		{http.MethodDelete, "/admin/assistant/sessions/" + s0.ID, nil},
	} {
		status, body = doRequest(t, f.srv, req.method, req.path, f.admin2Token, req.body)
		assertStatus(t, status, http.StatusNotFound, body)
		if msg := assistantErrorMessage(t, body); msg != "assistant resource not found" {
			t.Errorf("%s %s not found message = %q", req.method, req.path, msg)
		}
	}

	// 更新标题/模式与校验。
	status, body = doRequest(t, f.srv, http.MethodPut, "/admin/assistant/sessions/"+s0.ID, f.adminToken, map[string]any{"title": "Renamed"})
	assertStatus(t, status, http.StatusOK, body)
	updated := mustDecode[assistantSessionResponse](t, body)
	if updated.Title != "Renamed" || updated.Mode != "manual" {
		t.Errorf("update title = %+v", updated)
	}
	status, body = doRequest(t, f.srv, http.MethodPut, "/admin/assistant/sessions/"+s0.ID, f.adminToken, map[string]any{"mode": "full_auto"})
	assertStatus(t, status, http.StatusOK, body)
	updated = mustDecode[assistantSessionResponse](t, body)
	if updated.Mode != "full_auto" || updated.Title != "Renamed" {
		t.Errorf("update mode = %+v", updated)
	}
	status, body = doRequest(t, f.srv, http.MethodPut, "/admin/assistant/sessions/"+s0.ID, f.adminToken, map[string]any{"title": "T2", "mode": "manual"})
	assertStatus(t, status, http.StatusOK, body)
	for _, payload := range []map[string]any{{"mode": "bogus"}, {"mode": ""}} {
		status, body = doRequest(t, f.srv, http.MethodPut, "/admin/assistant/sessions/"+s0.ID, f.adminToken, payload)
		assertStatus(t, status, http.StatusBadRequest, body)
		assistantErrorMessage(t, body)
	}

	// 删除与重复删除 404。
	status, body = doRequest(t, f.srv, http.MethodDelete, "/admin/assistant/sessions/"+s1.ID, f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if ok := mustDecode[assistantOKResponse](t, body); !ok.OK {
		t.Errorf("delete response = %s", body)
	}
	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions/"+s1.ID, f.adminToken, nil)
	assertStatus(t, status, http.StatusNotFound, body)
	status, body = doRequest(t, f.srv, http.MethodDelete, "/admin/assistant/sessions/"+s1.ID, f.adminToken, nil)
	assertStatus(t, status, http.StatusNotFound, body)

	// 审计：create/update/delete 落行，GET 与失败写请求不落行。
	rows := assistantAuditRows(t, f.store)
	var createCount, updateCount, deleteCount int
	createIDs := map[string]bool{}
	updateNames := map[string]bool{}
	for _, auditRow := range rows {
		if auditRow.Method == http.MethodGet {
			t.Errorf("GET request was audited: %s %s", auditRow.Method, auditRow.Path)
		}
		if auditRow.ResourceType != model.AuditResourceAssistantSession {
			continue
		}
		switch auditRow.Action {
		case "create":
			createCount++
			createIDs[auditRow.ResourceName] = true
			if auditRow.ActorUsername != "assistant-admin" || auditRow.ResourceID != 0 || auditRow.StatusCode != http.StatusCreated {
				t.Errorf("create audit row = %+v", auditRow)
			}
			changes := decodeAuditChanges(t, auditRow)
			auditChangeByField(t, changes, "title")
			auditChangeByField(t, changes, "mode")
		case "update":
			updateCount++
			updateNames[auditRow.ResourceName] = true
			if auditRow.StatusCode != http.StatusOK {
				t.Errorf("update audit row status = %d", auditRow.StatusCode)
			}
			if changes := decodeAuditChanges(t, auditRow); len(changes) == 0 {
				t.Errorf("update audit row has no changes: %+v", auditRow)
			}
		case "delete":
			deleteCount++
			if auditRow.ResourceName != s1.ID || auditRow.ResourceID != 0 || auditRow.StatusCode != http.StatusOK {
				t.Errorf("delete audit row = %+v", auditRow)
			}
		default:
			t.Errorf("unexpected session audit action %q", auditRow.Action)
		}
	}
	if createCount != 5 {
		t.Errorf("session create audit rows = %d, want 5", createCount)
	}
	for _, id := range []string{s0.ID, s1.ID, s2.ID, s3.ID, s4.ID} {
		if !createIDs[id] {
			t.Errorf("missing create audit row for session %s", id)
		}
	}
	if updateCount != 3 || !updateNames[s0.ID] {
		t.Errorf("session update audit rows = %d names=%v, want 3 for s0", updateCount, updateNames)
	}
	if deleteCount != 1 {
		t.Errorf("session delete audit rows = %d, want 1", deleteCount)
	}
}

// TestAssistantSessionLimitMaps429 断言每管理员会话上限映射为 429 且失败创建不落审计。
func TestAssistantSessionLimitMaps429(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	ctx := context.Background()
	for i := int64(0); i < model.AssistantMaxSessionsPerAdmin; i++ {
		if _, err := f.store.CreateAssistantSession(ctx, f.adminID, "seed", "manual", fmt.Sprintf("seed-session-%d", i)); err != nil {
			t.Fatalf("seed session %d: %v", i, err)
		}
	}
	status, body := doRequest(t, f.srv, http.MethodPost, "/admin/assistant/sessions", f.adminToken, map[string]any{"title": "one-too-many"})
	assertStatus(t, status, http.StatusTooManyRequests, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant session limit reached" {
		t.Errorf("session limit message = %q", msg)
	}
	rows := loadAuditRows(t, f.store, model.AdminAuditLogFilter{
		ResourceType: model.AuditResourceAssistantSession, Action: "create", Page: 1, PageSize: 50,
	})
	if len(rows) != 0 {
		t.Errorf("rejected session create produced %d audit rows, want 0", len(rows))
	}
}

// TestAssistantDeleteSessionCancelsActiveRun 断言删除会话取消活跃运行并清理数据。
func TestAssistantDeleteSessionCancelsActiveRun(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	ctx := context.Background()
	f.enableConfig(t)
	session := f.createSession(t, f.adminToken, "delete cancel", "manual")
	status, body := doRequest(t, f.srv, http.MethodPost, "/admin/assistant/sessions/"+session.ID+"/messages", f.adminToken, map[string]any{"content": "hello"})
	assertStatus(t, status, http.StatusAccepted, body)
	start := mustDecode[assistantStartRunResponse](t, body)
	if start.RunID == "" {
		t.Fatalf("empty run id: %s", body)
	}
	handle := f.factory.lastHandle(t)
	if _, err := f.store.GetActiveAssistantRun(ctx, f.adminID, session.ID); err != nil {
		t.Fatalf("active run not stored: %v", err)
	}
	status, body = doRequest(t, f.srv, http.MethodDelete, "/admin/assistant/sessions/"+session.ID, f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	cancelled := assistantWaitFor(t, 3*time.Second, func() bool {
		select {
		case <-handle.cancelCh:
			return true
		default:
			return false
		}
	})
	if !cancelled {
		t.Fatal("deleting session did not cancel the active run")
	}
	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions/"+session.ID, f.adminToken, nil)
	assertStatus(t, status, http.StatusNotFound, body)
	status, body = doRequest(t, f.srv, http.MethodPost, "/admin/assistant/sessions/"+session.ID+"/messages", f.adminToken, map[string]any{"content": "hello"})
	assertStatus(t, status, http.StatusNotFound, body)
}

// TestAssistantMessagesRunsErrorsAndAudit 断言消息提交、运行限额、取消、错误映射与审计。
func TestAssistantMessagesRunsErrorsAndAudit(t *testing.T) {

	f := newAssistantAdminFixture(t)
	ctx := context.Background()
	session := f.createSession(t, f.adminToken, "messages", "manual")
	other := f.createSession(t, f.admin2Token, "other", "manual")
	messagesPath := func(id string) string { return "/admin/assistant/sessions/" + id + "/messages" }

	// 非本人会话 404（配置禁用时也会先校验 owner）。
	status, body := doRequest(t, f.srv, http.MethodPost, messagesPath(other.ID), f.adminToken, map[string]any{"content": "hi"})
	assertStatus(t, status, http.StatusNotFound, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant resource not found" {
		t.Errorf("not found message = %q, want fixed message", msg)
	}

	// 内容校验（配置未启用时先报 400）。
	longContent := strings.Repeat("z", 16*1024+1)
	invalidContents := []struct {
		name    string
		body    any
		rawBody string
	}{
		{name: "empty", body: map[string]any{"content": ""}},
		{name: "whitespace", body: map[string]any{"content": "   "}},
		{name: "too long", body: map[string]any{"content": longContent}},
		{name: "wrong type", body: map[string]any{"content": 123}},
		{name: "malformed json", rawBody: "{"},
	}
	for _, tc := range invalidContents {
		t.Run("invalid content "+tc.name, func(t *testing.T) {
			var status int
			var body []byte
			if tc.rawBody != "" {
				status, body = assistantRawRequest(t, f.srv, http.MethodPost, messagesPath(session.ID), f.adminToken, tc.rawBody)
			} else {
				status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(session.ID), f.adminToken, tc.body)
			}
			assertStatus(t, status, http.StatusBadRequest, body)
			msg := assistantErrorMessage(t, body)
			if len(longContent) > 20 && strings.Contains(msg, longContent[:20]) {
				t.Errorf("error message echoes message content")
			}
		})
	}

	// 禁用 409。
	status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(session.ID), f.adminToken, map[string]any{"content": "hello"})
	assertStatus(t, status, http.StatusConflict, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant is disabled" {
		t.Errorf("disabled message = %q", msg)
	}

	cfg := f.enableConfig(t)

	// 内部密钥不可用 → 409 not ready。
	if _, err := f.store.UpdateAPIKey(ctx, cfg.InternalKey.ID, map[string]any{"enabled": false}); err != nil {
		t.Fatalf("disable internal key: %v", err)
	}
	status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(session.ID), f.adminToken, map[string]any{"content": "hello"})
	assertStatus(t, status, http.StatusConflict, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant is not ready" {
		t.Errorf("not ready message = %q", msg)
	}
	if _, err := f.store.UpdateAPIKey(ctx, cfg.InternalKey.ID, map[string]any{"enabled": true}); err != nil {
		t.Fatalf("re-enable internal key: %v", err)
	}

	// 成功 202：仅 {run_id, mode}，运行入参正确。
	status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(session.ID), f.adminToken, map[string]any{"content": "hello assistant"})
	assertStatus(t, status, http.StatusAccepted, body)
	start := mustDecode[assistantStartRunResponse](t, body)
	if start.RunID == "" || start.Mode != "manual" {
		t.Errorf("start run response = %+v", start)
	}
	if decoded := mustDecode[map[string]any](t, body); len(decoded) != 2 {
		t.Errorf("start run response has extra fields: %s", body)
	}
	starts, inputs := f.factory.snapshot()
	if starts != 1 || len(inputs) != 1 || inputs[0].Content != "hello assistant" ||
		inputs[0].AdminID != f.adminID || inputs[0].Mode != "manual" ||
		inputs[0].AuthHeaders.Get("Authorization") != "Bearer "+f.adminToken {
		t.Errorf("runner input = %+v (starts=%d)", inputs, starts)
	}
	active, err := f.store.GetActiveAssistantRun(ctx, f.adminID, session.ID)
	if err != nil || active.ID != start.RunID {
		t.Fatalf("active run = %+v err=%v", active, err)
	}

	// 同会话已有活跃运行 → 409。
	status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(session.ID), f.adminToken, map[string]any{"content": "second"})
	assertStatus(t, status, http.StatusConflict, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant run already active" {
		t.Errorf("run active message = %q", msg)
	}

	// 每管理员最多 2 个活跃运行：sessionB 成功，sessionC 429。
	sessionB := f.createSession(t, f.adminToken, "messages b", "manual")
	status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(sessionB.ID), f.adminToken, map[string]any{"content": "b"})
	assertStatus(t, status, http.StatusAccepted, body)
	sessionC := f.createSession(t, f.adminToken, "messages c", "manual")
	status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(sessionC.ID), f.adminToken, map[string]any{"content": "c"})
	assertStatus(t, status, http.StatusTooManyRequests, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant run limit reached" {
		t.Errorf("run limit message = %q", msg)
	}

	// 取消：200 幂等；非本人 404；取消后释放活跃运行与配额。
	cancelPath := func(id string) string { return "/admin/assistant/sessions/" + id + "/cancel" }
	status, body = doRequest(t, f.srv, http.MethodPost, cancelPath(session.ID), f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if ok := mustDecode[assistantOKResponse](t, body); !ok.OK {
		t.Errorf("cancel response = %s", body)
	}
	if !assistantWaitFor(t, 3*time.Second, func() bool {
		_, err := f.store.GetActiveAssistantRun(ctx, f.adminID, session.ID)
		return err != nil
	}) {
		t.Fatal("cancelled run still active")
	}
	status, body = doRequest(t, f.srv, http.MethodPost, cancelPath(session.ID), f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	status, body = doRequest(t, f.srv, http.MethodPost, cancelPath(session.ID), f.admin2Token, nil)
	assertStatus(t, status, http.StatusNotFound, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant resource not found" {
		t.Errorf("cancel not found message = %q", msg)
	}

	// 释放一个槽位后 sessionC 可启动。
	status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(sessionC.ID), f.adminToken, map[string]any{"content": "c now"})
	assertStatus(t, status, http.StatusAccepted, body)

	// 释放剩余活跃运行后，恰好 16 KiB 的内容可启动。
	for _, id := range []string{sessionB.ID, sessionC.ID} {
		status, body = doRequest(t, f.srv, http.MethodPost, cancelPath(id), f.adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		if !assistantWaitFor(t, 3*time.Second, func() bool {
			_, err := f.store.GetActiveAssistantRun(ctx, f.adminID, id)
			return err != nil
		}) {
			t.Fatalf("run for %s still active after cancel", id)
		}
	}
	sessionD := f.createSession(t, f.adminToken, "messages d", "manual")
	status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(sessionD.ID), f.adminToken, map[string]any{"content": strings.Repeat("a", 16*1024)})
	assertStatus(t, status, http.StatusAccepted, body)

	// Runner 启动失败 → 500 通用文案，不泄露底层错误。
	f.factory.setStartFn(func(ctx context.Context, in assistant.RunInput) (assistant.RunHandle, error) {
		return nil, errors.New("boom-secret-detail")
	})
	sessionE := f.createSession(t, f.adminToken, "messages e", "manual")
	status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(sessionE.ID), f.adminToken, map[string]any{"content": "hello"})
	assertStatus(t, status, http.StatusInternalServerError, body)
	msg := assistantErrorMessage(t, body)
	if strings.Contains(msg, "boom-secret-detail") {
		t.Errorf("start failure leaks internal error: %q", msg)
	}
	f.factory.setStartFn(nil)

	// 审计：messages 与 cancel 不产生审计行。
	rows := assistantAuditRows(t, f.store)
	for _, auditRow := range rows {
		if strings.Contains(auditRow.Path, "/messages") {
			t.Errorf("messages request was audited: %+v", auditRow)
		}
		if strings.Contains(auditRow.Path, "/cancel") {
			t.Errorf("cancel request was audited: %+v", auditRow)
		}
		if auditRow.Method == http.MethodGet {
			t.Errorf("GET request was audited: %+v", auditRow)
		}
	}

	// 停机后拒绝新消息 → 503。
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := f.rt.Service.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	status, body = doRequest(t, f.srv, http.MethodPost, messagesPath(sessionD.ID), f.adminToken, map[string]any{"content": "after shutdown"})
	assertStatus(t, status, http.StatusServiceUnavailable, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant service is shutting down" {
		t.Errorf("shutdown message = %q", msg)
	}
}

// TestAssistantStreamSSEWithAuditAndReplay 断言 SSE 经 withAudit 包装可用、事件回放与非法参数。
func TestAssistantStreamSSEWithAuditAndReplay(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	ctx := context.Background()
	f.enableConfig(t)
	session := f.createSession(t, f.adminToken, "stream", "manual")
	streamPath := "/admin/assistant/sessions/" + session.ID + "/stream"

	// 无活跃运行 → 409 JSON（非 SSE）。
	status, body := doRequest(t, f.srv, http.MethodGet, streamPath, f.adminToken, nil)
	assertStatus(t, status, http.StatusConflict, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant session has no active run" {
		t.Errorf("no active run message = %q", msg)
	}

	// 启动运行。
	status, body = doRequest(t, f.srv, http.MethodPost, "/admin/assistant/sessions/"+session.ID+"/messages", f.adminToken, map[string]any{"content": "stream test"})
	assertStatus(t, status, http.StatusAccepted, body)
	start := mustDecode[assistantStartRunResponse](t, body)
	if start.RunID == "" {
		t.Fatalf("empty run id")
	}
	// 会话详情内嵌活跃运行。
	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions/"+session.ID, f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	detail := mustDecode[assistantSessionDetailResponse](t, body)
	if detail.ActiveRun == nil || detail.ActiveRun.ID != start.RunID || detail.Session.ActiveRunID != start.RunID {
		t.Errorf("session detail active_run = %+v / session.active_run_id=%q", detail.ActiveRun, detail.Session.ActiveRunID)
	}
	if detail.ActiveRun.Status != model.AssistantRunStatusRunning || detail.ActiveRun.ModeSnapshot != "manual" {
		t.Errorf("active run snapshot = %+v", detail.ActiveRun)
	}

	// 非本人 SSE → 404 JSON。
	status, body = doRequest(t, f.srv, http.MethodGet, streamPath, f.admin2Token, nil)
	assertStatus(t, status, http.StatusNotFound, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant resource not found" {
		t.Errorf("stream not found message = %q", msg)
	}

	// 直接发布事件，验证回放（带 done 事件使连接正常关闭）。
	assistantPublishEvent(t, f.rt, start.RunID, assistant.EventTypeMessageDelta, `{"content":"hello"}`)
	assistantPublishEvent(t, f.rt, start.RunID, assistant.EventTypeDone, `{"status":"completed"}`)

	resp, err := assistantStreamDo(t, ctx, f.srv, streamPath, f.adminToken, nil)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		raw := assistantReadStream(t, resp)
		t.Fatalf("stream status = %d, body: %s", resp.StatusCode, raw)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q, want text/event-stream", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-cache") {
		t.Errorf("Cache-Control = %q", cc)
	}
	if xab := resp.Header.Get("X-Accel-Buffering"); xab != "no" {
		t.Errorf("X-Accel-Buffering = %q, want no", xab)
	}
	streamBody := assistantReadStream(t, resp)
	for _, want := range []string{"id: 1\n", "event: message_delta\n", `"content":"hello"`, "id: 2\n", "event: done\n", `"status":"completed"`} {
		if !strings.Contains(streamBody, want) {
			t.Errorf("SSE body missing %q: %s", want, streamBody)
		}
	}

	// after=1 只回放 seq >= 2。
	resp, err = assistantStreamDo(t, ctx, f.srv, streamPath+"?after=1", f.adminToken, nil)
	if err != nil {
		t.Fatalf("open stream after=1: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("after=1 status = %d", resp.StatusCode)
	}
	bodyAfter := assistantReadStream(t, resp)
	if strings.Contains(bodyAfter, "event: message_delta") || strings.Contains(bodyAfter, "id: 1\n") {
		t.Errorf("after=1 replayed seq 1: %s", bodyAfter)
	}
	if !strings.Contains(bodyAfter, "event: done") {
		t.Errorf("after=1 missing done: %s", bodyAfter)
	}

	// Last-Event-ID=1 与 after=1 等价。
	resp, err = assistantStreamDo(t, ctx, f.srv, streamPath, f.adminToken, map[string]string{"Last-Event-ID": "1"})
	if err != nil {
		t.Fatalf("open stream Last-Event-ID: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Last-Event-ID status = %d", resp.StatusCode)
	}
	bodyLastID := assistantReadStream(t, resp)
	if strings.Contains(bodyLastID, "event: message_delta") || !strings.Contains(bodyLastID, "event: done") {
		t.Errorf("Last-Event-ID replay = %s", bodyLastID)
	}

	// 非法 after / Last-Event-ID → 400 JSON（不返回 SSE）。
	status, body = doRequest(t, f.srv, http.MethodGet, streamPath+"?after=not-a-number", f.adminToken, nil)
	assertStatus(t, status, http.StatusBadRequest, body)
	assistantErrorMessage(t, body)
	resp, err = assistantStreamDo(t, ctx, f.srv, streamPath, f.adminToken, map[string]string{"Last-Event-ID": "not-a-number"})
	if err != nil {
		t.Fatalf("open stream bad Last-Event-ID: %v", err)
	}
	badBody := assistantReadStream(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("invalid Last-Event-ID status = %d, want 400; body: %s", resp.StatusCode, badBody)
	}

	// 审计：stream 不产生审计行（且 GET 一律不审计）。
	for _, auditRow := range assistantAuditRows(t, f.store) {
		if strings.Contains(auditRow.Path, "/stream") {
			t.Errorf("stream request was audited: %+v", auditRow)
		}
		if auditRow.Method == http.MethodGet {
			t.Errorf("GET request was audited: %+v", auditRow)
		}
	}
}

// TestAssistantStreamLimitMaps429 断言每管理员 2 条 SSE 上限映射为 429。
func TestAssistantStreamLimitMaps429(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	ctx := context.Background()
	session := f.createSession(t, f.adminToken, "stream limit", "manual")
	if _, err := f.store.ClaimAssistantRun(ctx, session.ID, f.adminID, "run-stream-limit", "manual", "test-instance", time.Now().UTC()); err != nil {
		t.Fatalf("ClaimAssistantRun: %v", err)
	}
	path := "/admin/assistant/sessions/" + session.ID + "/stream"
	open := func() (context.CancelFunc, *http.Response) {
		reqCtx, cancel := context.WithCancel(context.Background())
		resp, err := assistantStreamDo(t, reqCtx, f.srv, path, f.adminToken, nil)
		if err != nil {
			cancel()
			t.Fatalf("open stream: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			cancel()
			raw := assistantReadStream(t, resp)
			t.Fatalf("stream status = %d, body: %s", resp.StatusCode, raw)
		}
		return cancel, resp
	}
	cancel1, resp1 := open()
	defer func() { cancel1(); resp1.Body.Close() }()
	cancel2, resp2 := open()
	defer func() { cancel2(); resp2.Body.Close() }()

	req, err := http.NewRequest(http.MethodGet, f.srv.URL+path, nil)
	if err != nil {
		t.Fatalf("build third stream request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+f.adminToken)
	client := &http.Client{Timeout: 5 * time.Second}
	resp3, err := client.Do(req)
	if err != nil {
		t.Fatalf("third stream request: %v", err)
	}
	defer resp3.Body.Close()
	raw3, err := io.ReadAll(resp3.Body)
	if err != nil {
		t.Fatalf("read third stream response: %v", err)
	}
	if resp3.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third stream status = %d, want 429; body: %s", resp3.StatusCode, raw3)
	}
	if msg := assistantErrorMessage(t, raw3); msg != "too many assistant streams" {
		t.Errorf("limit message = %q", msg)
	}
}

// assistantSecretPayload 是含密码字段操作的合法明文审批载荷（开发模式 crypto 透传）。
const assistantSecretPayload = `{"v":1,"operation_id":"update_secret","request":{"method":"PUT","path":"/admin/secret/7","raw_query":"","body":{},"headers":{}},"arguments":{}}`

// TestAssistantDecisionSafeDTOAndAudit 断言审批决策的权限、状态冲突、秘密校验、安全 DTO 与审计。
func TestAssistantDecisionSafeDTOAndAudit(t *testing.T) {

	f := newAssistantAdminFixture(t)
	ctx := context.Background()
	session := f.createSession(t, f.adminToken, "approvals", "manual")
	now := time.Now().UTC()
	createApproval := func(id, operation, enc string, expires time.Time) {
		t.Helper()
		row := &model.AssistantApproval{
			ID: id, SessionID: session.ID, RunID: "run-approval-test", AdminUserID: f.adminID,
			ToolCallID: "call-" + id, ToolName: "assistant_items", Operation: operation,
			ArgsSHA256: strings.Repeat("a", 64), ArgumentsEnc: enc, ModeSnapshot: "manual",
			Status: model.AssistantApprovalStatusPending, CreatedAt: now.Add(-time.Minute), ExpiresAt: expires,
		}
		if err := f.store.CreateAssistantApproval(ctx, row); err != nil {
			t.Fatalf("create approval %s: %v", id, err)
		}
	}
	createApproval("apr-owner", "PUT /admin/items/{id}", "invalid-cipher", now.Add(5*time.Minute))
	createApproval("apr-approve", "PUT /admin/items/{id}", "invalid-cipher", now.Add(5*time.Minute))
	createApproval("apr-expired", "PUT /admin/items/{id}", "invalid-cipher", now.Add(-time.Minute))
	createApproval("apr-secret", "PUT /admin/secret/{id}", assistantSecretPayload, now.Add(5*time.Minute))
	decisionPath := func(id string) string { return "/admin/assistant/approvals/" + id + "/decision" }

	// 非本人 404。
	status, body := doRequest(t, f.srv, http.MethodPost, decisionPath("apr-owner"), f.admin2Token, map[string]any{"approve": false})
	assertStatus(t, status, http.StatusNotFound, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant resource not found" {
		t.Errorf("decision not found message = %q", msg)
	}

	// 缺失 approve / 畸形 JSON / 非法 secrets 类型 → 400。
	status, body = doRequest(t, f.srv, http.MethodPost, decisionPath("apr-owner"), f.adminToken, map[string]any{"reason": "x"})
	assertStatus(t, status, http.StatusBadRequest, body)
	assistantErrorMessage(t, body)
	status, body = assistantRawRequest(t, f.srv, http.MethodPost, decisionPath("apr-owner"), f.adminToken, "{")
	assertStatus(t, status, http.StatusBadRequest, body)
	status, body = doRequest(t, f.srv, http.MethodPost, decisionPath("apr-owner"), f.adminToken, map[string]any{"approve": true, "secrets": "not-a-map"})
	assertStatus(t, status, http.StatusBadRequest, body)

	// 不存在 → 404。
	status, body = doRequest(t, f.srv, http.MethodPost, decisionPath("apr-missing"), f.adminToken, map[string]any{"approve": true})
	assertStatus(t, status, http.StatusNotFound, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant resource not found" {
		t.Errorf("missing decision message = %q", msg)
	}

	// 拒绝成功：安全 DTO，状态落审计。
	status, body = doRequest(t, f.srv, http.MethodPost, decisionPath("apr-owner"), f.adminToken, map[string]any{"approve": false, "reason": "no need"})
	assertStatus(t, status, http.StatusOK, body)
	assistantAssertNoInternalApprovalFields(t, body)
	denied := mustDecode[assistantApprovalResponse](t, body)
	if denied.ID != "apr-owner" || denied.Status != model.AssistantApprovalStatusDenied ||
		denied.DecidedBy != "admin:"+fmt.Sprint(f.adminID) || denied.Reason != "no need" {
		t.Errorf("denied approval = %+v", denied)
	}
	if denied.DecidedAt == nil || denied.CreatedAt == "" || denied.ExpiresAt == "" {
		t.Errorf("denied timestamps = %+v", denied)
	}

	// 非 pending → 409。
	status, body = doRequest(t, f.srv, http.MethodPost, decisionPath("apr-owner"), f.adminToken, map[string]any{"approve": true})
	assertStatus(t, status, http.StatusConflict, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant state conflict" {
		t.Errorf("non-pending message = %q", msg)
	}

	// 已过期 pending → 409 并落 expired / 清空密文。
	status, body = doRequest(t, f.srv, http.MethodPost, decisionPath("apr-expired"), f.adminToken, map[string]any{"approve": false})
	assertStatus(t, status, http.StatusConflict, body)
	if msg := assistantErrorMessage(t, body); msg != "assistant state conflict" {
		t.Errorf("expired message = %q", msg)
	}
	expiredRow, err := f.store.GetAssistantApproval(ctx, f.adminID, "apr-expired")
	if err != nil {
		t.Fatalf("GetAssistantApproval expired: %v", err)
	}
	if expiredRow.Status != model.AssistantApprovalStatusExpired || expiredRow.ArgumentsEnc != "" {
		t.Errorf("expired row = status %q enc %q", expiredRow.Status, expiredRow.ArgumentsEnc)
	}

	// 非秘密审批通过。
	status, body = doRequest(t, f.srv, http.MethodPost, decisionPath("apr-approve"), f.adminToken, map[string]any{"approve": true})
	assertStatus(t, status, http.StatusOK, body)
	assistantAssertNoInternalApprovalFields(t, body)
	approved := mustDecode[assistantApprovalResponse](t, body)
	if approved.Status != model.AssistantApprovalStatusApproved || approved.DecidedBy != "admin:"+fmt.Sprint(f.adminID) {
		t.Errorf("approved approval = %+v", approved)
	}

	// 秘密审批：缺秘密 / 空值 / 未知字段 / 密文过大 → 400。
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{name: "missing secrets", body: map[string]any{"approve": true}},
		{name: "empty secret", body: map[string]any{"approve": true, "secrets": map[string]string{"password": ""}}},
		{name: "unknown secret", body: map[string]any{"approve": true, "secrets": map[string]string{"unknown": "x"}}},
	} {
		t.Run("secret validation "+tc.name, func(t *testing.T) {
			status, body := doRequest(t, f.srv, http.MethodPost, decisionPath("apr-secret"), f.adminToken, tc.body)
			assertStatus(t, status, http.StatusBadRequest, body)
			assistantErrorMessage(t, body)
		})
	}
	bigSecret := strings.Repeat("V", 70*1024)
	status, body = doRequest(t, f.srv, http.MethodPost, decisionPath("apr-secret"), f.adminToken, map[string]any{
		"approve": true, "secrets": map[string]string{"password": bigSecret},
	})
	assertStatus(t, status, http.StatusBadRequest, body)
	if strings.Contains(string(body), bigSecret[:32]) {
		t.Errorf("oversize secret error echoed secret material")
	}
	pending, err := f.store.GetAssistantApproval(ctx, f.adminID, "apr-secret")
	if err != nil || pending.Status != model.AssistantApprovalStatusPending {
		t.Fatalf("secret approval mutated after failed decisions: %+v err=%v", pending, err)
	}

	// 提供秘密后通过，响应不回显秘密。
	secretValue := "SENTINEL-SECRET-VALUE-123"
	status, body = doRequest(t, f.srv, http.MethodPost, decisionPath("apr-secret"), f.adminToken, map[string]any{
		"approve": true, "reason": "set it", "secrets": map[string]string{"password": secretValue},
	})
	assertStatus(t, status, http.StatusOK, body)
	assistantAssertNoInternalApprovalFields(t, body)
	if strings.Contains(string(body), secretValue) || strings.Contains(string(body), "password") {
		t.Errorf("decision response echoes secret: %s", body)
	}
	approvedSecret := mustDecode[assistantApprovalResponse](t, body)
	if approvedSecret.Status != model.AssistantApprovalStatusApproved {
		t.Errorf("secret approval status = %q", approvedSecret.Status)
	}

	// 审计：仅成功决策落行，含 approve/status/approval_id，不含原因与秘密。
	rows := loadAuditRows(t, f.store, model.AdminAuditLogFilter{
		ResourceType: model.AuditResourceAssistantApproval, Action: "update", Page: 1, PageSize: 50,
	})
	if len(rows) != 3 {
		t.Fatalf("decision audit rows = %d, want 3", len(rows))
	}
	seen := map[string]bool{}
	for _, auditRow := range rows {
		if auditRow.ActorUsername != "assistant-admin" || auditRow.ResourceID != 0 || auditRow.StatusCode != http.StatusOK {
			t.Errorf("decision audit row = %+v", auditRow)
		}
		seen[auditRow.ResourceName] = true
		changes := decodeAuditChanges(t, auditRow)
		auditChangeByField(t, changes, "approval_id")
		auditChangeByField(t, changes, "status")
		auditChangeByField(t, changes, "approve")
		for _, forbidden := range []string{"no need", "set it", secretValue, "password", "arguments_enc", "args_sha256"} {
			if strings.Contains(auditRow.ChangesJSON, forbidden) {
				t.Errorf("decision audit changes contain %q: %s", forbidden, auditRow.ChangesJSON)
			}
		}
	}
	for _, id := range []string{"apr-owner", "apr-approve", "apr-secret"} {
		if !seen[id] {
			t.Errorf("missing decision audit row for %s", id)
		}
	}

	// 会话详情：消息/审批/卡片均为数组，不回显内部字段和秘密。
	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions/"+session.ID, f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	assistantAssertNoInternalApprovalFields(t, body)
	if strings.Contains(string(body), secretValue) {
		t.Errorf("session detail leaks secret value: %s", body)
	}
	detail := mustDecode[assistantSessionDetailResponse](t, body)
	if detail.Session.ID != session.ID || detail.Messages == nil || detail.Approvals == nil || detail.Cards == nil {
		t.Errorf("session detail shape = session=%+v messages=%v approvals=%v cards=%v", detail.Session, detail.Messages, detail.Approvals, detail.Cards)
	}
	if len(detail.Messages) != 0 || len(detail.Approvals) == 0 || len(detail.Cards) == 0 {
		t.Errorf("session detail counts = messages %d approvals %d cards %d", len(detail.Messages), len(detail.Approvals), len(detail.Cards))
	}
	rawDetail := string(body)
	for _, forbidden := range []string{`"messages":null`, `"approvals":null`, `"cards":null`} {
		if strings.Contains(rawDetail, forbidden) {
			t.Errorf("session detail serializes %s: %s", forbidden, rawDetail)
		}
	}
}

// TestAssistantNilServiceRoutes404 断言 admin.Register(assistant=nil) 时助手路由 404 且既有路由不受影响。
func TestAssistantNilServiceRoutes404(t *testing.T) {
	t.Parallel()

	srv, _, adminToken := newAdminServer(t)
	routes := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/admin/assistant/config", nil},
		{http.MethodPut, "/admin/assistant/config", map[string]any{}},
		{http.MethodGet, "/admin/assistant/sessions", nil},
		{http.MethodPost, "/admin/assistant/sessions", map[string]any{}},
		{http.MethodGet, "/admin/assistant/sessions/ses-x", nil},
		{http.MethodPut, "/admin/assistant/sessions/ses-x", map[string]any{}},
		{http.MethodDelete, "/admin/assistant/sessions/ses-x", nil},
		{http.MethodPost, "/admin/assistant/sessions/ses-x/messages", map[string]any{"content": "hi"}},
		{http.MethodGet, "/admin/assistant/sessions/ses-x/stream", nil},
		{http.MethodPost, "/admin/assistant/sessions/ses-x/cancel", nil},
		{http.MethodPost, "/admin/assistant/approvals/apr-x/decision", map[string]any{"approve": true}},
	}
	for _, route := range routes {
		status, body := doRequest(t, srv, route.method, route.path, adminToken, route.body)
		if status != http.StatusNotFound {
			t.Errorf("nil assistant %s %s = %d, want 404; body: %s", route.method, route.path, status, body)
		}
	}
	// 既有管理面路由不受影响。
	status, body := doRequest(t, srv, http.MethodGet, "/admin/provider-models", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
}

func TestAssistantSessionListAndDetailSummaryFields(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	ctx := context.Background()
	s1 := f.createSession(t, f.adminToken, "summary one", "manual")
	s2 := f.createSession(t, f.adminToken, "summary two", "manual")

	userEvent := &trpcevent.Event{Response: &trpcmodel.Response{
		Object: trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{
			Role: trpcmodel.RoleUser, Content: "please use gk-1234567890abcdef now",
		}}},
	}}
	raw, err := json.Marshal(userEvent)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	if err := f.store.AppendAssistantSessionEvent(ctx, s1.ID, raw); err != nil {
		t.Fatalf("append event: %v", err)
	}
	if err := f.store.AppendAssistantSessionEvent(ctx, s2.ID, []byte("{corrupt-event")); err != nil {
		t.Fatalf("append corrupt event: %v", err)
	}
	approval := &model.AssistantApproval{
		ID: "appr-summary-pending", AdminUserID: f.adminID, SessionID: s1.ID, RunID: "run-summary",
		ToolCallID: "call-summary", ToolName: "tool", Operation: "update_item", ModeSnapshot: "manual",
	}
	if err := f.store.CreateAssistantApproval(ctx, approval); err != nil {
		t.Fatalf("create approval: %v", err)
	}

	status, body := doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions?page=1&page_size=50", f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	list := mustDecode[assistantSessionListResponse](t, body)
	byID := map[string]assistantSessionResponse{}
	for _, session := range list.Sessions {
		byID[session.ID] = session
	}
	got := byID[s1.ID]
	if got.PendingApprovalCount != 1 || strings.Contains(got.LastMessagePreview, "gk-1234567890abcdef") ||
		!strings.Contains(got.LastMessagePreview, "[REDACTED]") {
		t.Fatalf("session summary = %+v", got)
	}
	empty := byID[s2.ID]
	if empty.PendingApprovalCount != 0 || empty.LastMessagePreview != "" {
		t.Fatalf("empty session summary = %+v", empty)
	}

	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions/"+s1.ID, f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	detail := mustDecode[assistantSessionDetailResponse](t, body)
	if detail.Session.PendingApprovalCount != 1 || detail.Session.LastMessagePreview != got.LastMessagePreview {
		t.Fatalf("detail summary = %+v, want preview %q count 1", detail.Session, got.LastMessagePreview)
	}
	if len(detail.Timeline) != 2 || detail.Timeline[0].Kind != assistant.TimelineKindUserMessage ||
		detail.Timeline[1].Kind != assistant.TimelineKindApproval {
		t.Fatalf("detail timeline = %+v, want [user_message, approval]", detail.Timeline)
	}
}

// TestAssistantSessionDetailTimelineAndActiveCursor 断言会话详情返回 message 时间线与活动 run 游标：
// 已结束 run 由会话事件重建为 user_message/assistant_text 且不返回 active_run；
// 活动 run 返回已持久化事件的最大 seq，并把 run 事件投影进 timeline。
func TestAssistantSessionDetailTimelineAndActiveCursor(t *testing.T) {
	t.Parallel()

	f := newAssistantAdminFixture(t)
	ctx := context.Background()

	// 已结束 run：会话事件归属 run-done，timeline 重建为 user_message + assistant_text。
	doneSession := f.createSession(t, f.adminToken, "timeline done", "manual")
	if _, err := f.store.ClaimAssistantRun(ctx, doneSession.ID, f.adminID, "run-done", "manual", "fixture", time.Now().UTC().Add(-time.Minute)); err != nil {
		t.Fatalf("claim run-done: %v", err)
	}
	if err := f.store.FinishAssistantRun(ctx, "run-done", "completed", "", ""); err != nil {
		t.Fatalf("finish run-done: %v", err)
	}
	userEvent, err := json.Marshal(&trpcevent.Event{
		RequestID: "run-done",
		Response: &trpcmodel.Response{
			Object:  trpcmodel.ObjectTypeChatCompletion,
			Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleUser, Content: "hello timeline"}}},
		},
	})
	if err != nil {
		t.Fatalf("marshal user event: %v", err)
	}
	if err := f.store.AppendAssistantSessionEvent(ctx, doneSession.ID, userEvent); err != nil {
		t.Fatalf("append user event: %v", err)
	}
	assistantEvent, err := json.Marshal(&trpcevent.Event{
		RequestID: "run-done",
		Response: &trpcmodel.Response{
			Object:  trpcmodel.ObjectTypeChatCompletion,
			Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "hi from assistant"}}},
		},
	})
	if err != nil {
		t.Fatalf("marshal assistant event: %v", err)
	}
	if err := f.store.AppendAssistantSessionEvent(ctx, doneSession.ID, assistantEvent); err != nil {
		t.Fatalf("append assistant event: %v", err)
	}

	status, body := doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions/"+doneSession.ID, f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	doneDetail := mustDecode[assistantSessionDetailResponse](t, body)
	if doneDetail.ActiveRun != nil {
		t.Errorf("finished session active_run = %+v, want nil", doneDetail.ActiveRun)
	}
	if len(doneDetail.Timeline) != 2 || doneDetail.Timeline[0].Kind != assistant.TimelineKindUserMessage ||
		doneDetail.Timeline[1].Kind != assistant.TimelineKindAssistantText {
		t.Errorf("finished timeline = %+v, want [user_message, assistant_text]", doneDetail.Timeline)
	}

	// 活动 run：claim 使用当前时间保持租约有效；run 事件投影为 assistant_text 并返回游标。
	liveSession := f.createSession(t, f.adminToken, "timeline live", "manual")
	if _, err := f.store.ClaimAssistantRun(ctx, liveSession.ID, f.adminID, "run-live", "manual", "fixture", time.Now().UTC()); err != nil {
		t.Fatalf("claim run-live: %v", err)
	}
	runEventPayload, err := json.Marshal(assistant.Event{
		Type:    "message_delta",
		Payload: []byte("{\"content\":\"hi\"}"),
	})
	if err != nil {
		t.Fatalf("marshal run event: %v", err)
	}
	if err := f.store.AppendAssistantRunEvent(ctx, "run-live", 1, runEventPayload); err != nil {
		t.Fatalf("append run event: %v", err)
	}

	status, body = doRequest(t, f.srv, http.MethodGet, "/admin/assistant/sessions/"+liveSession.ID, f.adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	liveDetail := mustDecode[assistantSessionDetailResponse](t, body)
	if liveDetail.ActiveRun == nil || liveDetail.ActiveRun.ID != "run-live" {
		t.Fatalf("live active_run = %+v, want run-live", liveDetail.ActiveRun)
	}
	if liveDetail.ActiveRun.LastEventSeq != 1 {
		t.Errorf("active_run.last_event_seq = %d, want 1", liveDetail.ActiveRun.LastEventSeq)
	}
	foundText := false
	for _, item := range liveDetail.Timeline {
		if item.ID == "run:run-live:text:1" && item.Kind == assistant.TimelineKindAssistantText {
			foundText = true
		}
	}
	if !foundText {
		t.Errorf("live timeline = %+v, want assistant_text id run:run-live:text:1", liveDetail.Timeline)
	}
}
