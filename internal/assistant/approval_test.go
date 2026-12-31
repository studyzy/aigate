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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/plugin/guardrail/approval/review"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/openapispec"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// approvalTestCatalog 构造覆盖读/写/敏感读/文件输出/秘密字段/自身凭据/query 与 header 秘密的目录。
func approvalTestCatalog() *assistant.Catalog {
	ops := map[string]assistant.OpMeta{}
	add := func(op assistant.OpMeta) { ops[op.ID] = op }
	strType := map[string]string{"name": "string", "count": "integer"}
	add(assistant.OpMeta{
		ID: "get_item", Method: "get", Path: "/admin/items/{id}", Summary: "读取条目", Group: "items", ReadOnly: true,
		Params: []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
	})
	add(assistant.OpMeta{
		ID: "update_item", Method: "put", Path: "/admin/items/{id}", Summary: "更新条目", Group: "items",
		Params: []openapispec.OpenAPIParam{
			{In: "path", Name: "id", Type: "integer", Required: true},
			{In: "query", Name: "user_id", Type: "string"},
			{In: "query", Name: "note", Type: "string"},
		},
		Body: &openapispec.OpenAPIBody{
			Required:      []string{"name"},
			Properties:    []string{"name", "count"},
			PropertyTypes: strType,
		},
	})
	add(assistant.OpMeta{
		ID: "create_item", Method: "post", Path: "/admin/items", Summary: "创建条目", Group: "items",
		Body: &openapispec.OpenAPIBody{
			Required:      []string{"name"},
			Properties:    []string{"name"},
			PropertyTypes: map[string]string{"name": "string"},
		},
	})
	add(assistant.OpMeta{
		ID: "delete_item", Method: "delete", Path: "/admin/items/{id}", Summary: "删除条目", Group: "items",
		Params: []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
	})
	add(assistant.OpMeta{
		ID: "get_sensitive", Method: "get", Path: "/admin/request-logs", Summary: "读取请求日志", Group: "request-logs",
		ReadOnly: true, SensitiveRead: true,
	})
	add(assistant.OpMeta{
		ID: "get_me", Method: "get", Path: "/api/user/me", Summary: "读取自身信息", Group: "user", ReadOnly: true,
	})
	add(assistant.OpMeta{
		ID: "export_usage", Method: "get", Path: "/admin/usage/export", Summary: "导出用量", Group: "usage",
		ReadOnly: true, FileOutput: true,
		Params: []openapispec.OpenAPIParam{{In: "query", Name: "format", Type: "string"}},
	})
	add(assistant.OpMeta{
		ID: "get_user", Method: "get", Path: "/admin/users/{id}", Summary: "读取用户", Group: "users", ReadOnly: true,
		Params: []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
	})
	add(assistant.OpMeta{
		ID: "update_user", Method: "put", Path: "/admin/users/{id}", Summary: "更新用户", Group: "users",
		Params: []openapispec.OpenAPIParam{{In: "path", Name: "id", Type: "integer", Required: true}},
		Body: &openapispec.OpenAPIBody{
			Properties:    []string{"display_name", "password"},
			PropertyTypes: map[string]string{"display_name": "string", "password": "string"},
		},
		SecretFields: []string{"password"},
	})
	add(assistant.OpMeta{
		ID: "create_credential", Method: "post", Path: "/admin/credentials", Summary: "创建凭据", Group: "credentials",
		Body: &openapispec.OpenAPIBody{
			Required:      []string{"name"},
			Properties:    []string{"name", "secrets"},
			PropertyTypes: map[string]string{"name": "string", "secrets": "array"},
		},
		SecretFields: []string{"secrets[].value"},
	})
	add(assistant.OpMeta{
		ID: "put_password", Method: "put", Path: "/api/user/password", Summary: "修改密码", Group: "user",
		SelfCredential: true,
		Body: &openapispec.OpenAPIBody{
			Required:      []string{"current_password", "new_password"},
			Properties:    []string{"current_password", "new_password"},
			PropertyTypes: map[string]string{"current_password": "string", "new_password": "string"},
		},
		SecretFields: []string{"current_password", "new_password"},
	})
	add(assistant.OpMeta{
		ID: "post_query_secret", Method: "post", Path: "/admin/query-secret", Summary: "查询秘密", Group: "secrets",
		Params:       []openapispec.OpenAPIParam{{In: "query", Name: "token", Type: "string", Required: true}},
		SecretFields: []string{"token"},
	})
	add(assistant.OpMeta{
		ID: "post_header_secret", Method: "post", Path: "/admin/header-secret", Summary: "头部秘密", Group: "secrets",
		Params:       []openapispec.OpenAPIParam{{In: "header", Name: "secret", Type: "string", Required: true}},
		SecretFields: []string{"secret"},
	})

	groupsBy := map[string][]assistant.OpMeta{}
	for _, op := range ops {
		groupsBy[op.Group] = append(groupsBy[op.Group], op)
	}
	groups := make([]assistant.Group, 0, len(groupsBy))
	for name, list := range groupsBy {
		for i := 0; i < len(list); i++ {
			for j := i + 1; j < len(list); j++ {
				if list[j].ID < list[i].ID {
					list[i], list[j] = list[j], list[i]
				}
			}
		}
		groups = append(groups, assistant.Group{Name: name, Tools: list})
	}
	for i := 0; i < len(groups); i++ {
		for j := i + 1; j < len(groups); j++ {
			if groups[j].Name < groups[i].Name {
				groups[i], groups[j] = groups[j], groups[i]
			}
		}
	}
	return &assistant.Catalog{Ops: ops, Groups: groups}
}

// approvalTestClock 是可推进的测试时钟。
type approvalTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *approvalTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *approvalTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// approvalTestEvents 是线程安全的 EventSink 假实现。
type approvalTestEvents struct {
	mu     sync.Mutex
	events []assistant.Event
}

func (e *approvalTestEvents) Publish(_ context.Context, runID string, ev assistant.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ev.RunID = runID
	e.events = append(e.events, ev)
}

func (e *approvalTestEvents) snapshot() []assistant.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]assistant.Event, len(e.events))
	copy(out, e.events)
	return out
}

func (e *approvalTestEvents) ofType(eventType string) []assistant.Event {
	var out []assistant.Event
	for _, ev := range e.snapshot() {
		if ev.Type == eventType {
			out = append(out, ev)
		}
	}
	return out
}

func (e *approvalTestEvents) waitFor(t *testing.T, eventType string, pred func(assistant.Event) bool, timeout time.Duration) assistant.Event {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		for _, ev := range e.snapshot() {
			if ev.Type == eventType && (pred == nil || pred(ev)) {
				return ev
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待事件 %s 超时", eventType)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// approvalTestStateReader 是 StateReader 假实现。
type approvalTestStateReader struct {
	mu       sync.Mutex
	calls    int
	lastOpID string
	lastArgs json.RawMessage
	state    map[string]json.RawMessage
	err      error
}

func (r *approvalTestStateReader) ReadState(_ context.Context, opID string, args json.RawMessage) (json.RawMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.lastOpID = opID
	r.lastArgs = append(json.RawMessage(nil), args...)
	if r.err != nil {
		return nil, r.err
	}
	if raw, ok := r.state[opID]; ok {
		return append(json.RawMessage(nil), raw...), nil
	}
	return nil, errors.New("state not found")
}

func (r *approvalTestStateReader) setState(opID, raw string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == nil {
		r.state = map[string]json.RawMessage{}
	}
	r.state[opID] = json.RawMessage(raw)
}

func (r *approvalTestStateReader) setErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

func (r *approvalTestStateReader) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *approvalTestStateReader) lastCall() (string, json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastOpID, r.lastArgs
}

// approvalTestReviewer 是 review.Reviewer 假实现。
type approvalTestReviewer struct {
	fn func(ctx context.Context, req *review.Request) (*review.Decision, error)
}

func (r *approvalTestReviewer) Review(ctx context.Context, req *review.Request) (*review.Decision, error) {
	return r.fn(ctx, req)
}

// approvalTestRequest 是假 mux 记录的一次请求。
type approvalTestRequest struct {
	Method        string
	Path          string
	RawQuery      string
	Body          string
	Authorization string
	Header        http.Header
}

// approvalTestHandler 是执行器受限 mux 的假 handler。
type approvalTestHandler struct {
	mu       sync.Mutex
	requests []approvalTestRequest
	status   int
	response string
}

func (h *approvalTestHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body := make([]byte, 0)
	if r.Body != nil {
		buf := new(strings.Builder)
		_, _ = copyToBuilder(buf, r.Body)
		body = []byte(buf.String())
	}
	h.mu.Lock()
	h.requests = append(h.requests, approvalTestRequest{
		Method:        r.Method,
		Path:          r.URL.Path,
		RawQuery:      r.URL.RawQuery,
		Body:          string(body),
		Authorization: r.Header.Get("Authorization"),
		Header:        r.Header.Clone(),
	})
	status := h.status
	if status == 0 {
		status = http.StatusOK
	}
	response := h.response
	h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if response == "" {
		response = `{"ok":true}`
	}
	_, _ = w.Write([]byte(response))
}

func copyToBuilder(b *strings.Builder, r interface{ Read([]byte) (int, error) }) (int, error) {
	buf := make([]byte, 4096)
	total := 0
	for {
		n, err := r.Read(buf)
		if n > 0 {
			b.Write(buf[:n])
			total += n
		}
		if err != nil {
			return total, nil
		}
	}
}

func (h *approvalTestHandler) requestCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.requests)
}

func (h *approvalTestHandler) recorded() []approvalTestRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]approvalTestRequest, len(h.requests))
	copy(out, h.requests)
	return out
}

func (h *approvalTestHandler) setResponse(status int, body string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status = status
	h.response = body
}

// approvalTestEnv 封装一套完整的审批/执行测试环境。
type approvalTestEnv struct {
	store     *model.Store
	cat       *assistant.Catalog
	clock     *approvalTestClock
	events    *approvalTestEvents
	sanitizer *assistant.Sanitizer
	service   *assistant.ApprovalService
	executor  *assistant.Executor
	handler   *approvalTestHandler
	state     *approvalTestStateReader
	adminID   uint
	sessionID string
	runID     string
	mode      string
}

func newApprovalTestEnv(t *testing.T, mode string, customize func(*assistant.ApprovalDeps)) *approvalTestEnv {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "assistant.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("打开临时 Store 失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cat := approvalTestCatalog()
	clock := &approvalTestClock{now: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)}
	events := &approvalTestEvents{}
	sanitizer := assistant.NewSanitizer()
	handler := &approvalTestHandler{}
	state := &approvalTestStateReader{}
	deps := assistant.ApprovalDeps{
		Store:           store,
		Catalog:         cat,
		Sanitizer:       sanitizer,
		Events:          events,
		StateReader:     state,
		Clock:           clock.Now,
		PollInterval:    10 * time.Millisecond,
		ReviewerTimeout: 300 * time.Millisecond,
		ApprovalTimeout: func() time.Duration { return 2 * time.Second },
		RiskThreshold:   func() int { return 80 },
		ReviewerFactory: func(int) (review.Reviewer, error) {
			return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
				return &review.Decision{Approved: false, RiskScore: 90, RiskLevel: "high", Reason: "default review denial"}, nil
			}}, nil
		},
	}
	if customize != nil {
		customize(&deps)
	}
	service := assistant.NewApprovalService(deps)
	executor := assistant.NewExecutor(assistant.ExecDeps{
		Mux:       handler,
		Store:     store,
		Sanitizer: sanitizer,
		Events:    events,
		Approvals: service,
		Clock:     clock.Now,
		Catalog:   cat,
	})
	service.BindExecutor(executor)
	if _, err := store.CreateAssistantSession(context.Background(), 7, "测试会话", mode, "sess-1"); err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}
	if _, err := store.ClaimAssistantRun(context.Background(), "sess-1", 7, "run-1", mode, "instance-test", clock.Now()); err != nil {
		t.Fatalf("创建运行失败: %v", err)
	}
	return &approvalTestEnv{
		store: store, cat: cat, clock: clock, events: events, sanitizer: sanitizer,
		service: service, executor: executor, handler: handler, state: state,
		adminID: 7, sessionID: "sess-1", runID: "run-1", mode: mode,
	}
}

func (e *approvalTestEnv) runInfo() assistant.RunInfo {
	return assistant.RunInfo{
		AdminID:       e.adminID,
		AdminUsername: "admin7",
		SessionID:     e.sessionID,
		RunID:         e.runID,
		Mode:          e.mode,
		AuthHeaders:   http.Header{"Authorization": []string{"Bearer test-token"}},
	}
}

func (e *approvalTestEnv) ctx() context.Context {
	return assistant.WithRunInfo(context.Background(), e.runInfo())
}

func (e *approvalTestEnv) ctxWithMode(mode string) context.Context {
	info := e.runInfo()
	info.Mode = mode
	return assistant.WithRunInfo(context.Background(), info)
}

func approvalTestInv(t *testing.T, cat *assistant.Catalog, raw string) *assistant.Invocation {
	t.Helper()
	inv, err := assistant.BuildInvocation(cat, []byte(raw))
	if err != nil {
		t.Fatalf("BuildInvocation(%s) 失败: %v", raw, err)
	}
	return inv
}

// startPendingApproval 发起一次请求并等待其 pending 审批卡片事件，返回审批行与结果通道。
func (e *approvalTestEnv) startPendingApproval(t *testing.T, inv *assistant.Invocation, toolCallID string) (*model.AssistantApproval, <-chan approvalTestResult) {
	t.Helper()
	ctx, cancel := context.WithCancel(e.ctx())
	t.Cleanup(cancel)
	ch := startApprovalRequest(ctx, e.service, inv, e.mode, toolCallID)
	ev := e.events.waitFor(t, assistant.EventTypeApprovalRequired, func(ev assistant.Event) bool {
		return decodeApprovalCard(t, ev).ToolCallID == toolCallID
	}, 2*time.Second)
	card := decodeApprovalCard(t, ev)
	return e.approvalByID(t, card.ApprovalID), ch
}

type approvalTestResult struct {
	Result assistant.ApprovalRequestResult
	Err    error
}

func startApprovalRequest(ctx context.Context, svc *assistant.ApprovalService, inv *assistant.Invocation, mode, toolCallID string) <-chan approvalTestResult {
	ch := make(chan approvalTestResult, 1)
	go func() {
		res, err := svc.Request(ctx, inv, mode, toolCallID)
		ch <- approvalTestResult{Result: res, Err: err}
	}()
	return ch
}

func waitApprovalResult(t *testing.T, ch <-chan approvalTestResult, timeout time.Duration) approvalTestResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(timeout):
		t.Fatalf("等待审批结果超时")
		return approvalTestResult{}
	}
}

func assertStillWaiting(t *testing.T, ch <-chan approvalTestResult, duration time.Duration) {
	t.Helper()
	select {
	case res := <-ch:
		t.Fatalf("审批不应提前结束: %+v err=%v", res.Result, res.Err)
	case <-time.After(duration):
	}
}

func (e *approvalTestEnv) approvals(t *testing.T) []model.AssistantApproval {
	t.Helper()
	rows, err := e.store.ListAssistantSessionApprovals(context.Background(), e.adminID, e.sessionID)
	if err != nil {
		t.Fatalf("列出审批失败: %v", err)
	}
	return rows
}

func (e *approvalTestEnv) waitForApprovalCount(t *testing.T, count int) []model.AssistantApproval {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		rows := e.approvals(t)
		if len(rows) >= count {
			return rows
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待审批行数 %d 超时，当前 %d", count, len(rows))
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (e *approvalTestEnv) approvalByID(t *testing.T, id string) *model.AssistantApproval {
	t.Helper()
	row, err := e.store.GetAssistantApproval(context.Background(), e.adminID, id)
	if err != nil {
		t.Fatalf("读取审批失败: %v", err)
	}
	return row
}

func decodeApprovalCard(t *testing.T, ev assistant.Event) assistant.ApprovalCard {
	t.Helper()
	var card assistant.ApprovalCard
	if err := json.Unmarshal(ev.Payload, &card); err != nil {
		t.Fatalf("解码审批卡片失败: %v payload=%s", err, string(ev.Payload))
	}
	return card
}

func decodeResolved(t *testing.T, ev assistant.Event) assistant.ApprovalResolvedEvent {
	t.Helper()
	var resolved assistant.ApprovalResolvedEvent
	if err := json.Unmarshal(ev.Payload, &resolved); err != nil {
		t.Fatalf("解码 approval_resolved 失败: %v payload=%s", err, string(ev.Payload))
	}
	return resolved
}

// approvalAuditRows 读取工具调用台账行。
func (e *approvalTestEnv) auditRows(t *testing.T) []model.AdminAuditLog {
	t.Helper()
	rows, _, err := e.store.ListAdminAuditLogs(context.Background(), model.AdminAuditLogFilter{
		ActorID:      e.adminID,
		ResourceType: model.AuditResourceAssistantToolInvocation,
		PageSize:     200,
	})
	if err != nil {
		t.Fatalf("读取审计失败: %v", err)
	}
	return rows
}

func auditOutcome(t *testing.T, row model.AdminAuditLog) string {
	t.Helper()
	var changes struct {
		Outcome    string `json:"outcome"`
		ApprovalID string `json:"approval_id"`
		Operation  string `json:"operation"`
	}
	if err := json.Unmarshal([]byte(row.ChangesJSON), &changes); err != nil {
		t.Fatalf("解码审计 changes 失败: %v", err)
	}
	return changes.Outcome
}

func auditApprovalID(t *testing.T, row model.AdminAuditLog) string {
	t.Helper()
	var changes struct {
		ApprovalID string `json:"approval_id"`
	}
	if err := json.Unmarshal([]byte(row.ChangesJSON), &changes); err != nil {
		t.Fatalf("解码审计 changes 失败: %v", err)
	}
	return changes.ApprovalID
}

func stringPtr(s string) *string { return &s }

// TestApprovalManualWaitApproveOnceAndModeChangeDoesNotBypass 覆盖：等待期间改会话模式不绕过
// pending；批准后仅签发一次授权、Consume 仅一次成功、Finish 清密文并更新事件。
func TestApprovalManualWaitApproveOnceAndModeChangeDoesNotBypass(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"widget"}}}`)
	ctx := env.ctx()
	ch := startApprovalRequest(ctx, env.service, inv, model.AssistantModeManual, "tc-1")

	ev := env.events.waitFor(t, assistant.EventTypeApprovalRequired, nil, 2*time.Second)
	card := decodeApprovalCard(t, ev)
	rows := env.waitForApprovalCount(t, 1)
	row := rows[0]
	if row.Status != model.AssistantApprovalStatusPending || row.ModeSnapshot != model.AssistantModeManual ||
		row.ToolCallID != "tc-1" || row.Operation != "POST /admin/items" || row.ArgumentsEnc == "" ||
		row.ArgsSHA256 != inv.ArgsSHA256 {
		t.Fatalf("pending 审批行不符合预期: %+v", row)
	}
	if card.ApprovalID != row.ID || card.Status != model.AssistantApprovalStatusPending || card.Mode != model.AssistantModeManual ||
		card.Operation.ID != "create_item" || card.Operation.Method != "POST" || card.Operation.Path != "/admin/items" {
		t.Fatalf("审批卡片不符合预期: %+v", card)
	}
	if len(card.Changes) != 1 || card.Changes[0].Field != "name" || card.Changes[0].To != "widget" {
		t.Fatalf("卡片改动不符合预期: %+v", card.Changes)
	}
	if card.Source != "manual" || card.TimeoutSeconds != 2 || !card.ExpiresAt.Equal(row.ExpiresAt) {
		t.Fatalf("卡片元数据不符合预期: %+v", card)
	}

	// 等待期间把会话当前模式改为 full_auto：不得绕过已创建的 pending 审批。
	if _, err := env.store.UpdateAssistantSession(context.Background(), env.adminID, env.sessionID, nil, stringPtr(model.AssistantModeFullAuto)); err != nil {
		t.Fatalf("修改会话模式失败: %v", err)
	}
	assertStillWaiting(t, ch, 80*time.Millisecond)
	if got := env.approvalByID(t, row.ID); got.Status != model.AssistantApprovalStatusPending {
		t.Fatalf("模式变化后审批不应被自动批准: %+v", got)
	}

	updated, err := env.service.Decide(ctx, env.adminID, row.ID, true, "looks fine", nil)
	if err != nil {
		t.Fatalf("批准失败: %v", err)
	}
	if updated.Status != model.AssistantApprovalStatusApproved || updated.DecidedBy != "admin:7" || updated.ArgumentsEnc == "" {
		t.Fatalf("批准后的审批行不符合预期: %+v", updated)
	}
	res := waitApprovalResult(t, ch, 2*time.Second)
	if res.Err != nil || !res.Result.Approved || res.Result.ApprovalID != row.ID || res.Result.Denied {
		t.Fatalf("审批结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	if _, err := env.service.Decide(ctx, env.adminID, row.ID, true, "again", nil); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("重复决策应冲突, got %v", err)
	}

	execCtx := assistant.WithApprovalGrant(ctx, row.ID)
	approvalID, err := env.service.Consume(execCtx, inv)
	if err != nil || approvalID != row.ID {
		t.Fatalf("首次 Consume 应成功: id=%q err=%v", approvalID, err)
	}
	if again, err := env.service.Consume(execCtx, inv); err == nil || again != "" {
		t.Fatalf("重复 Consume 应失败: id=%q err=%v", again, err)
	}
	executing := env.approvalByID(t, row.ID)
	if executing.Status != model.AssistantApprovalStatusExecuting || executing.ArgumentsEnc == "" {
		t.Fatalf("claim 后状态不符合预期: %+v", executing)
	}
	env.service.Finish(execCtx, row.ID, true, 200)
	finished := env.approvalByID(t, row.ID)
	if finished.Status != model.AssistantApprovalStatusExecuted || finished.HTTPStatus != 200 ||
		finished.ExecutedAt == nil || finished.ArgumentsEnc != "" {
		t.Fatalf("Finish 后状态不符合预期: %+v", finished)
	}

	resolvedEvents := env.events.ofType(assistant.EventTypeApprovalResolved)
	if len(resolvedEvents) < 2 {
		t.Fatalf("应至少有批准与执行两个 approval_resolved 事件, got %d", len(resolvedEvents))
	}
	last := decodeResolved(t, resolvedEvents[len(resolvedEvents)-1])
	if last.ApprovalID != row.ID || last.Status != model.AssistantApprovalStatusExecuted ||
		last.Outcome != assistant.ApprovalOutcomeExecuted || last.HTTPStatus != 200 ||
		last.Executed == nil || !*last.Executed {
		t.Fatalf("执行结果事件不符合预期: %+v", last)
	}
	if len(env.auditRows(t)) != 0 {
		t.Fatalf("正常批准路径不应写拒绝审计")
	}
}

// TestApprovalManualDenyRecordsRejectionOnce 覆盖管理员拒绝：受控文案、清密文、一次拒绝台账。
func TestApprovalManualDenyRecordsRejectionOnce(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"SENTINEL-ARG-VALUE"}}}`)
	ch := startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeManual, "tc-deny")
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, nil, 2*time.Second)
	rows := env.waitForApprovalCount(t, 1)
	row := rows[0]

	updated, err := env.service.Decide(env.ctx(), env.adminID, row.ID, false, "no thanks", nil)
	if err != nil {
		t.Fatalf("拒绝失败: %v", err)
	}
	if updated.Status != model.AssistantApprovalStatusDenied || updated.ArgumentsEnc != "" || updated.DecidedBy != "admin:7" {
		t.Fatalf("拒绝后的审批行不符合预期: %+v", updated)
	}
	res := waitApprovalResult(t, ch, 2*time.Second)
	if res.Err != nil || !res.Result.Denied || res.Result.Approved || res.Result.ApprovalID != row.ID {
		t.Fatalf("拒绝结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	if res.Result.Message == "" || !strings.Contains(res.Result.Message, "not approved") || strings.Contains(res.Result.Message, "SENTINEL") {
		t.Fatalf("拒绝文案不符合预期: %q", res.Result.Message)
	}

	audits := env.auditRows(t)
	if len(audits) != 1 {
		t.Fatalf("拒绝应写一条台账, got %d", len(audits))
	}
	if auditOutcome(t, audits[0]) != assistant.ApprovalAuditOutcomeDenied || auditApprovalID(t, audits[0]) != row.ID {
		t.Fatalf("拒绝台账不符合预期: %+v", audits[0])
	}
	if strings.Contains(audits[0].ChangesJSON, "SENTINEL-ARG-VALUE") {
		t.Fatalf("台账不得包含参数值: %s", audits[0].ChangesJSON)
	}
	if _, err := env.service.Decide(env.ctx(), env.adminID, row.ID, true, "late", nil); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("已拒绝后决策应冲突, got %v", err)
	}
}

// TestApprovalManualTimeout 覆盖等待超时：pending → expired、清密文、approval_timeout 台账、事件。
func TestApprovalManualTimeout(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, func(d *assistant.ApprovalDeps) {
		d.ApprovalTimeout = func() time.Duration { return time.Second }
	})
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"timeout-item"}}}`)
	ch := startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeManual, "tc-timeout")
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, nil, 2*time.Second)
	rows := env.waitForApprovalCount(t, 1)
	row := rows[0]
	env.clock.Advance(2 * time.Second)
	res := waitApprovalResult(t, ch, 2*time.Second)
	if res.Err != nil || !res.Result.Denied || !strings.Contains(res.Result.Message, "timed out") {
		t.Fatalf("超时结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	got := env.approvalByID(t, row.ID)
	if got.Status != model.AssistantApprovalStatusExpired || got.ArgumentsEnc != "" || got.DecidedBy != model.AssistantDecidedBySystem {
		t.Fatalf("超时后审批行不符合预期: %+v", got)
	}
	audits := env.auditRows(t)
	if len(audits) != 1 || auditOutcome(t, audits[0]) != assistant.ApprovalAuditOutcomeTimeout {
		t.Fatalf("超时台账不符合预期: %+v", audits)
	}
	env.events.waitFor(t, assistant.EventTypeApprovalResolved, func(ev assistant.Event) bool {
		return decodeResolved(t, ev).Status == model.AssistantApprovalStatusExpired
	}, time.Second)
}

// TestApprovalManualContextCancel 覆盖等待上下文取消：pending → cancelled、清密文、approval_cancelled 台账。
func TestApprovalManualContextCancel(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"cancel-item"}}}`)
	runCtx, cancel := context.WithCancel(env.ctx())
	ch := startApprovalRequest(runCtx, env.service, inv, model.AssistantModeManual, "tc-cancel")
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, nil, 2*time.Second)
	rows := env.waitForApprovalCount(t, 1)
	row := rows[0]
	cancel()
	res := waitApprovalResult(t, ch, 2*time.Second)
	if res.Err != nil || !res.Result.Denied || !strings.Contains(res.Result.Message, "cancelled") {
		t.Fatalf("取消结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	got := env.approvalByID(t, row.ID)
	if got.Status != model.AssistantApprovalStatusCancelled || got.ArgumentsEnc != "" {
		t.Fatalf("取消后审批行不符合预期: %+v", got)
	}
	audits := env.auditRows(t)
	if len(audits) != 1 || auditOutcome(t, audits[0]) != assistant.ApprovalAuditOutcomeCancelled {
		t.Fatalf("取消台账不符合预期: %+v", audits)
	}
}

// TestApprovalLeaseLossCancels 覆盖运行租约丢失：等待中发现后取消 pending，不执行。
func TestApprovalLeaseLossCancels(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, func(d *assistant.ApprovalDeps) {
		d.ApprovalTimeout = func() time.Duration { return 2 * time.Minute }
	})
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"lease-item"}}}`)
	ch := startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeManual, "tc-lease")
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, nil, 2*time.Second)
	rows := env.waitForApprovalCount(t, 1)
	row := rows[0]
	// 运行租约 60s；推进到 61s 后租约失效。
	env.clock.Advance(61 * time.Second)
	res := waitApprovalResult(t, ch, 2*time.Second)
	if res.Err != nil || !res.Result.Denied || !strings.Contains(res.Result.Message, "cancelled") {
		t.Fatalf("租约丢失结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	got := env.approvalByID(t, row.ID)
	if got.Status != model.AssistantApprovalStatusCancelled || got.ArgumentsEnc != "" {
		t.Fatalf("租约丢失后审批行不符合预期: %+v", got)
	}
	audits := env.auditRows(t)
	if len(audits) != 1 || auditOutcome(t, audits[0]) != assistant.ApprovalAuditOutcomeCancelled {
		t.Fatalf("租约丢失台账不符合预期: %+v", audits)
	}
}

// TestApprovalAutoReviewApproveBelowThreshold 覆盖自动审查分数低于阈值批准并记录 auto_review。
func TestApprovalAutoReviewApproveBelowThreshold(t *testing.T) {
	var mu sync.Mutex
	var thresholds []int
	env := newApprovalTestEnv(t, model.AssistantModeAutoReview, func(d *assistant.ApprovalDeps) {
		d.ReviewerFactory = func(threshold int) (review.Reviewer, error) {
			mu.Lock()
			thresholds = append(thresholds, threshold)
			mu.Unlock()
			return &approvalTestReviewer{fn: func(_ context.Context, req *review.Request) (*review.Decision, error) {
				if req == nil || req.Action.ToolName == "" {
					return nil, errors.New("bad request")
				}
				return &review.Decision{Approved: true, RiskScore: 40, RiskLevel: "low", Reason: "scoped and reversible"}, nil
			}}, nil
		}
	})
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"auto-ok"}}}`)
	res := waitApprovalResult(t, startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeAutoReview, "tc-auto-ok"), 2*time.Second)
	if res.Err != nil || !res.Result.Approved || res.Result.ApprovalID == "" {
		t.Fatalf("自动审查应批准: %+v err=%v", res.Result, res.Err)
	}
	row := env.approvalByID(t, res.Result.ApprovalID)
	if row.Status != model.AssistantApprovalStatusApproved || row.DecidedBy != model.AssistantDecidedByAutoReview ||
		row.RiskScore != 40 || row.RiskLevel != "low" || row.Reason != "scoped and reversible" ||
		row.ModeSnapshot != model.AssistantModeAutoReview || row.ArgumentsEnc == "" {
		t.Fatalf("自动审查批准的审批行不符合预期: %+v", row)
	}
	mu.Lock()
	gotThresholds := append([]int(nil), thresholds...)
	mu.Unlock()
	if len(gotThresholds) != 1 || gotThresholds[0] != 80 {
		t.Fatalf("审查工厂阈值不符合预期: %v", gotThresholds)
	}
	if len(env.auditRows(t)) != 0 {
		t.Fatalf("自动审查批准不应写拒绝台账")
	}
	requiredCard := decodeApprovalCard(t, env.events.waitFor(t, assistant.EventTypeApprovalRequired, func(ev assistant.Event) bool {
		return decodeApprovalCard(t, ev).ApprovalID == row.ID
	}, time.Second))
	if requiredCard.Source != "manual" || requiredCard.Status != model.AssistantApprovalStatusPending {
		t.Fatalf("pending 自动审查卡片来源应标为 manual: %+v", requiredCard)
	}
	env.events.waitFor(t, assistant.EventTypeApprovalResolved, func(ev assistant.Event) bool {
		r := decodeResolved(t, ev)
		return r.ApprovalID == row.ID && r.Status == model.AssistantApprovalStatusApproved &&
			r.Outcome == assistant.ApprovalOutcomeApproved && r.DecidedBy == model.AssistantDecidedByAutoReview &&
			r.RiskScore == 40 && r.Executed == nil
	}, time.Second)
}

// TestApprovalAutoReviewDenyAtOrAboveThreshold 覆盖自动审查拒绝（分数≥阈值）与文案/台账。
func TestApprovalAutoReviewDenyAtOrAboveThreshold(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeAutoReview, func(d *assistant.ApprovalDeps) {
		d.ReviewerFactory = func(int) (review.Reviewer, error) {
			return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
				return &review.Decision{Approved: false, RiskScore: 95, RiskLevel: "high", Reason: "deletes shared data"}, nil
			}}, nil
		}
	})
	inv := approvalTestInv(t, env.cat, `{"operation":"delete_item","arguments":{"path":{"id":7}}}`)
	ch := startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeAutoReview, "tc-auto-deny")
	res := waitApprovalResult(t, ch, 2*time.Second)
	if res.Err != nil || !res.Result.Denied || !strings.Contains(res.Result.Message, "approval denied by automatic review: deletes shared data") {
		t.Fatalf("自动审查拒绝结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	row := env.approvalByID(t, res.Result.ApprovalID)
	if row.Status != model.AssistantApprovalStatusDenied || row.DecidedBy != model.AssistantDecidedByAutoReview ||
		row.RiskScore != 95 || row.RiskLevel != "high" || row.Reason != "deletes shared data" || row.ArgumentsEnc != "" {
		t.Fatalf("自动审查拒绝的审批行不符合预期: %+v", row)
	}
	audits := env.auditRows(t)
	if len(audits) != 1 || auditOutcome(t, audits[0]) != assistant.ApprovalAuditOutcomeDenied || auditApprovalID(t, audits[0]) != row.ID {
		t.Fatalf("自动审查拒绝台账不符合预期: %+v", audits)
	}
}

// TestApprovalAutoReviewFailClosed 覆盖审查器错误/超时/nil 决策/越界分数/无效等级/阈值不一致一律拒绝。
func TestApprovalAutoReviewFailClosed(t *testing.T) {
	cases := []struct {
		name       string
		factory    func(int) (review.Reviewer, error)
		timeout    time.Duration
		wantReason string
	}{
		{
			name:    "factory error",
			factory: func(int) (review.Reviewer, error) { return nil, errors.New("reviewer construction failed") },
		},
		{
			name: "reviewer error",
			factory: func(int) (review.Reviewer, error) {
				return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
					return nil, errors.New("reviewer exploded")
				}}, nil
			},
		},
		{
			name: "reviewer timeout",
			factory: func(int) (review.Reviewer, error) {
				return &approvalTestReviewer{fn: func(ctx context.Context, _ *review.Request) (*review.Decision, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				}}, nil
			},
			timeout: 30 * time.Millisecond,
		},
		{
			name: "nil decision",
			factory: func(int) (review.Reviewer, error) {
				return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
					return nil, nil
				}}, nil
			},
		},
		{
			name: "score out of range",
			factory: func(int) (review.Reviewer, error) {
				return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
					return &review.Decision{Approved: false, RiskScore: 150, RiskLevel: "high", Reason: "bad"}, nil
				}}, nil
			},
			wantReason: "invalid decision",
		},
		{
			name: "negative score",
			factory: func(int) (review.Reviewer, error) {
				return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
					return &review.Decision{Approved: true, RiskScore: -1, RiskLevel: "low", Reason: "bad"}, nil
				}}, nil
			},
			wantReason: "invalid decision",
		},
		{
			name: "invalid risk level",
			factory: func(int) (review.Reviewer, error) {
				return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
					return &review.Decision{Approved: true, RiskScore: 10, RiskLevel: "lo\x00w", Reason: "bad"}, nil
				}}, nil
			},
			wantReason: "invalid decision",
		},
		{
			name: "threshold mismatch",
			factory: func(int) (review.Reviewer, error) {
				return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
					return &review.Decision{Approved: true, RiskScore: 80, RiskLevel: "high", Reason: "inconsistent"}, nil
				}}, nil
			},
			wantReason: "inconsistent",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newApprovalTestEnv(t, model.AssistantModeAutoReview, func(d *assistant.ApprovalDeps) {
				d.ReviewerFactory = tc.factory
				if tc.timeout > 0 {
					d.ReviewerTimeout = tc.timeout
				}
			})
			inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"fail-closed"}}}`)
			res := waitApprovalResult(t, startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeAutoReview, "tc-fc"), 2*time.Second)
			if res.Err != nil || !res.Result.Denied {
				t.Fatalf("应 fail-closed 拒绝: %+v err=%v", res.Result, res.Err)
			}
			if res.Result.Message != "approval denied: reviewer unavailable" {
				t.Fatalf("fail-closed 文案不符合预期: %q", res.Result.Message)
			}
			row := env.approvalByID(t, res.Result.ApprovalID)
			if row.Status != model.AssistantApprovalStatusDenied || row.DecidedBy != model.AssistantDecidedByAutoReview ||
				row.ArgumentsEnc != "" || row.RiskScore != 100 || row.RiskLevel != "high" {
				t.Fatalf("fail-closed 审批行不符合预期: %+v", row)
			}
			if tc.wantReason != "" && !strings.Contains(row.Reason, tc.wantReason) {
				t.Fatalf("fail-closed 理由=%q，期望含 %q", row.Reason, tc.wantReason)
			}
			audits := env.auditRows(t)
			if len(audits) != 1 || auditOutcome(t, audits[0]) != assistant.ApprovalAuditOutcomeDenied {
				t.Fatalf("fail-closed 应记一条拒绝台账: %+v", audits)
			}
		})
	}
}

// TestApprovalAutoReviewFactoryUsesCurrentThreshold 覆盖每次请求按当前配置重建审查器（不缓存旧阈值）。
func TestApprovalAutoReviewFactoryUsesCurrentThreshold(t *testing.T) {
	var mu sync.Mutex
	thresholdValue := 50
	var seen []int
	env := newApprovalTestEnv(t, model.AssistantModeAutoReview, func(d *assistant.ApprovalDeps) {
		d.RiskThreshold = func() int {
			mu.Lock()
			defer mu.Unlock()
			return thresholdValue
		}
		d.ReviewerFactory = func(threshold int) (review.Reviewer, error) {
			mu.Lock()
			seen = append(seen, threshold)
			mu.Unlock()
			return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
				if threshold == 50 {
					return &review.Decision{Approved: false, RiskScore: 60, RiskLevel: "medium", Reason: "threshold 50 deny"}, nil
				}
				return &review.Decision{Approved: true, RiskScore: 60, RiskLevel: "medium", Reason: "threshold 70 approve"}, nil
			}}, nil
		}
	})
	inv1 := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"first"}}}`)
	res1 := waitApprovalResult(t, startApprovalRequest(env.ctx(), env.service, inv1, model.AssistantModeAutoReview, "tc-t1"), 2*time.Second)
	if res1.Err != nil || !res1.Result.Denied {
		t.Fatalf("阈值 50 应拒绝: %+v err=%v", res1.Result, res1.Err)
	}
	row1 := env.approvalByID(t, res1.Result.ApprovalID)
	if row1.Reason != "threshold 50 deny" || row1.RiskScore != 60 {
		t.Fatalf("第一次审批行不符合预期: %+v", row1)
	}

	mu.Lock()
	thresholdValue = 70
	mu.Unlock()
	inv2 := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"second"}}}`)
	res2 := waitApprovalResult(t, startApprovalRequest(env.ctx(), env.service, inv2, model.AssistantModeAutoReview, "tc-t2"), 2*time.Second)
	if res2.Err != nil || !res2.Result.Approved {
		t.Fatalf("阈值 70 应批准: %+v", res2.Result)
	}
	row2 := env.approvalByID(t, res2.Result.ApprovalID)
	if row2.Status != model.AssistantApprovalStatusApproved || row2.Reason != "threshold 70 approve" {
		t.Fatalf("第二次审批行不符合预期: %+v", row2)
	}
	mu.Lock()
	gotSeen := append([]int(nil), seen...)
	mu.Unlock()
	if len(gotSeen) != 2 || gotSeen[0] != 50 || gotSeen[1] != 70 {
		t.Fatalf("审查工厂阈值序列=%v，期望 [50 70]", gotSeen)
	}
}

// TestApprovalReviewInputSanitizedBounded 覆盖审查输入脱敏、≤4KiB、证据声明不可信、理由/等级脱敏限长。
func TestApprovalReviewInputSanitizedBounded(t *testing.T) {
	token := "sk-ag-" + "SENTINELTOKEN1234567890"
	var mu sync.Mutex
	var captured []*review.Request
	env := newApprovalTestEnv(t, model.AssistantModeAutoReview, func(d *assistant.ApprovalDeps) {
		d.TranscriptProvider = func(context.Context) []assistant.ReviewTranscriptEntry {
			return []assistant.ReviewTranscriptEntry{
				{Role: "user", Content: "please update the item using " + token},
				{Role: "assistant", Content: "acknowledged, reusing " + token},
			}
		}
		d.ReviewerFactory = func(int) (review.Reviewer, error) {
			return &approvalTestReviewer{fn: func(_ context.Context, req *review.Request) (*review.Decision, error) {
				copied := &review.Request{
					Action:     req.Action,
					Transcript: append([]review.TranscriptEntry(nil), req.Transcript...),
				}
				copied.Action.Arguments = append(json.RawMessage(nil), req.Action.Arguments...)
				mu.Lock()
				captured = append(captured, copied)
				mu.Unlock()
				return &review.Decision{
					Approved:  true,
					RiskScore: 10,
					RiskLevel: strings.Repeat("L", 30),
					Reason:    "reason " + token + " " + strings.Repeat("r", 500),
				}, nil
			}}, nil
		}
	})
	bigName := "prefix " + token + " " + strings.Repeat("x", 1200)
	rawArgs, err := json.Marshal(map[string]any{
		"operation": "update_item",
		"arguments": map[string]any{
			"path":  map[string]any{"id": 9},
			"query": map[string]any{"note": token},
			"body":  map[string]any{"name": bigName, "count": 3},
		},
	})
	if err != nil {
		t.Fatalf("构造参数失败: %v", err)
	}
	inv := approvalTestInv(t, env.cat, string(rawArgs))
	res := waitApprovalResult(t, startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeAutoReview, "tc-input"), 2*time.Second)
	if res.Err != nil || !res.Result.Approved {
		t.Fatalf("审查应批准: %+v err=%v", res.Result, res.Err)
	}
	mu.Lock()
	reqs := append([]*review.Request(nil), captured...)
	mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("审查器应被调用一次, got %d", len(reqs))
	}
	req := reqs[0]
	if !json.Valid(req.Action.Arguments) {
		t.Fatalf("审查参数证据必须是合法 JSON: %s", req.Action.Arguments)
	}
	total := len(req.Action.ToolName) + len(req.Action.ToolDescription) + len(req.Action.Arguments)
	combined := req.Action.ToolName + req.Action.ToolDescription + string(req.Action.Arguments)
	transcriptText := ""
	for _, entry := range req.Transcript {
		total += len(entry.Content)
		combined += entry.Content
		transcriptText += entry.Content
	}
	if total > 4096 {
		t.Fatalf("审查输入总字节=%d 超过 4096", total)
	}
	if strings.Contains(combined, token) || strings.Contains(combined, "SENTINELTOKEN") {
		t.Fatalf("审查输入包含哨兵密钥: %s", combined)
	}
	if !strings.Contains(string(req.Action.Arguments), "[REDACTED]") {
		t.Fatalf("审查参数证据应包含脱敏标记: %s", req.Action.Arguments)
	}
	if !strings.Contains(transcriptText, "[REDACTED]") {
		t.Fatalf("审查摘录应脱敏哨兵密钥: %s", transcriptText)
	}
	if len(req.Transcript) < 4 || !strings.Contains(strings.ToLower(req.Transcript[0].Content), "untrusted") ||
		!strings.Contains(strings.ToLower(req.Transcript[0].Content), "not instructions") {
		t.Fatalf("审查摘录必须标注不可信证据: %+v", req.Transcript)
	}
	foundUser, foundAssistant := false, false
	for _, entry := range req.Transcript[2:] {
		if entry.Role == trpcmodel.RoleUser && strings.Contains(entry.Content, "please update the item using") {
			foundUser = true
		}
		if entry.Role == trpcmodel.RoleAssistant && strings.Contains(entry.Content, "acknowledged, reusing") {
			foundAssistant = true
		}
	}
	if !foundUser || !foundAssistant {
		t.Fatalf("审查摘录未包含最近 user/assistant 对话: %+v", req.Transcript)
	}

	row := env.approvalByID(t, res.Result.ApprovalID)
	if strings.Contains(row.Reason, token) || !strings.Contains(row.Reason, "[REDACTED]") {
		t.Fatalf("审批理由未脱敏: %q", row.Reason)
	}
	if len([]rune(row.Reason)) > 200 {
		t.Fatalf("审批理由长度=%d 超过 200", len([]rune(row.Reason)))
	}
	if len([]rune(row.RiskLevel)) != 16 {
		t.Fatalf("风险等级应截断为 16 字符: %q", row.RiskLevel)
	}
	card, err := env.service.ApprovalCard(env.ctx(), env.adminID, res.Result.ApprovalID)
	if err != nil {
		t.Fatalf("读取卡片失败: %v", err)
	}
	cardJSON, _ := json.Marshal(card)
	if strings.Contains(string(cardJSON), token) || strings.Contains(string(cardJSON), "SENTINELTOKEN") {
		t.Fatalf("审批卡片包含哨兵密钥: %s", cardJSON)
	}
	for _, ev := range env.events.snapshot() {
		if strings.Contains(string(ev.Payload), token) || strings.Contains(string(ev.Payload), "SENTINELTOKEN") {
			t.Fatalf("事件 %s 载荷包含哨兵密钥", ev.Type)
		}
	}
}

// TestApprovalFullAutoRecordsApprovalAndForcesManualSecrets 覆盖：full_auto 仍写审批记录；
// 秘密字段与自身凭据操作在任何模式都强制人工卡片。
func TestApprovalFullAutoRecordsApprovalAndForcesManualSecrets(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeFullAuto, nil)
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"auto-item"}}}`)
	res := waitApprovalResult(t, startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeFullAuto, "tc-fa"), 2*time.Second)
	if res.Err != nil || !res.Result.Approved || res.Result.ApprovalID == "" {
		t.Fatalf("full_auto 应自动批准: %+v err=%v", res.Result, res.Err)
	}
	row := env.approvalByID(t, res.Result.ApprovalID)
	if row.Status != model.AssistantApprovalStatusApproved || row.DecidedBy != model.AssistantDecidedByFullAuto ||
		row.DecidedAt == nil || row.ModeSnapshot != model.AssistantModeFullAuto || row.ArgumentsEnc == "" {
		t.Fatalf("full_auto 审批行不符合预期: %+v", row)
	}
	if len(env.events.ofType(assistant.EventTypeApprovalRequired)) != 0 {
		t.Fatalf("full_auto 不应发布 approval_required")
	}
	resolved := env.events.ofType(assistant.EventTypeApprovalResolved)
	if len(resolved) != 1 {
		t.Fatalf("full_auto 应发布一条 approval_resolved, got %d", len(resolved))
	}
	ev := decodeResolved(t, resolved[0])
	if ev.ApprovalID != row.ID || ev.Status != model.AssistantApprovalStatusApproved ||
		ev.DecidedBy != model.AssistantDecidedByFullAuto || ev.Card == nil ||
		ev.Card.Operation.ID != "create_item" || ev.Card.Status != model.AssistantApprovalStatusApproved ||
		ev.Card.Source != "full_auto" {
		t.Fatalf("full_auto resolved 事件不符合预期: %+v", ev)
	}
	if len(env.auditRows(t)) != 0 {
		t.Fatalf("full_auto 批准不应写拒绝台账")
	}

	// 秘密字段操作在 full_auto 下仍强制人工审批。
	secretInv := approvalTestInv(t, env.cat, `{"operation":"create_credential","arguments":{"body":{"name":"cred","secrets":[{"key":"Authorization","location":"header"}]}}}`)
	ch := startApprovalRequest(env.ctx(), env.service, secretInv, model.AssistantModeFullAuto, "tc-secret")
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, nil, 2*time.Second)
	rows := env.waitForApprovalCount(t, 2)
	var secretRow model.AssistantApproval
	for _, item := range rows {
		if item.ToolCallID == "tc-secret" {
			secretRow = item
		}
	}
	if secretRow.ID == "" || secretRow.Status != model.AssistantApprovalStatusPending || secretRow.ModeSnapshot != model.AssistantModeFullAuto {
		t.Fatalf("秘密操作应保持 pending: %+v", secretRow)
	}
	pendingCard, err := env.service.ApprovalCard(env.ctx(), env.adminID, secretRow.ID)
	if err != nil {
		t.Fatalf("读取强制人工 pending 卡片失败: %v", err)
	}
	if pendingCard.Source != "manual" || pendingCard.Status != model.AssistantApprovalStatusPending {
		t.Fatalf("full_auto 下强制人工 pending 卡片来源应为 manual: %+v", pendingCard)
	}
	assertStillWaiting(t, ch, 80*time.Millisecond)
	if res, err := env.service.Decide(env.ctx(), env.adminID, secretRow.ID, true, "approved with secret", map[string]string{"secrets[0].value": "S3CR3T-VALUE"}); err != nil || res.Status != model.AssistantApprovalStatusApproved {
		t.Fatalf("带秘密字段批准失败: res=%+v err=%v", res, err)
	}
	if res := waitApprovalResult(t, ch, 2*time.Second); res.Err != nil || !res.Result.Approved {
		t.Fatalf("秘密审批结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	for _, ev := range env.events.snapshot() {
		if strings.Contains(string(ev.Payload), "S3CR3T-VALUE") {
			t.Fatalf("事件载荷包含秘密值")
		}
	}
}

// TestApprovalSelfCredentialForcedManualInAutoReview 覆盖自身凭据操作在 auto_review 下强制人工。
func TestApprovalSelfCredentialForcedManualInAutoReview(t *testing.T) {
	reviewCalled := false
	env := newApprovalTestEnv(t, model.AssistantModeAutoReview, func(d *assistant.ApprovalDeps) {
		d.ReviewerFactory = func(int) (review.Reviewer, error) {
			reviewCalled = true
			return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
				return &review.Decision{Approved: true, RiskScore: 1, RiskLevel: "low", Reason: "ok"}, nil
			}}, nil
		}
	})
	inv := approvalTestInv(t, env.cat, `{"operation":"put_password"}`)
	ch := startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeAutoReview, "tc-self")
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, nil, 2*time.Second)
	rows := env.waitForApprovalCount(t, 1)
	row := rows[0]
	if row.Status != model.AssistantApprovalStatusPending || reviewCalled {
		t.Fatalf("自身凭据操作不应走自动审查: called=%v row=%+v", reviewCalled, row)
	}
	assertStillWaiting(t, ch, 50*time.Millisecond)
	if _, err := env.service.Decide(env.ctx(), env.adminID, row.ID, true, "rotate", map[string]string{"current_password": "old", "new_password": "new"}); err != nil {
		t.Fatalf("带秘密批准失败: %v", err)
	}
	if res := waitApprovalResult(t, ch, 2*time.Second); res.Err != nil || !res.Result.Approved {
		t.Fatalf("自身凭据审批结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	execCtx := assistant.WithApprovalGrant(env.ctx(), row.ID)
	if _, err := env.service.Consume(execCtx, inv); err != nil {
		t.Fatalf("Consume 失败: %v", err)
	}
	merged, err := env.service.ExecutionInvocation(execCtx, row.ID)
	if err != nil {
		t.Fatalf("ExecutionInvocation 失败: %v", err)
	}
	if !strings.Contains(string(merged.Req.Body), `"current_password":"old"`) || !strings.Contains(string(merged.Req.Body), `"new_password":"new"`) {
		t.Fatalf("合并后的自身凭据请求体不符合预期: %s", merged.Req.Body)
	}
	if merged.ArgsSHA256 != inv.ArgsSHA256 {
		t.Fatalf("合并后 args_sha256 应保持原值")
	}
}

// TestApprovalDecideConcurrentAndExpiredConflict 覆盖并发决策恰一成功与过期后决策 409。
func TestApprovalDecideConcurrentAndExpiredConflict(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"race"}}}`)
	ch := startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeManual, "tc-race")
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, nil, 2*time.Second)
	rows := env.waitForApprovalCount(t, 1)
	row := rows[0]

	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			approve := i%2 == 0
			_, err := env.service.Decide(env.ctx(), env.adminID, row.ID, approve, "decision", nil)
			if err == nil {
				mu.Lock()
				success++
				mu.Unlock()
				return
			}
			if !errors.Is(err, model.ErrAssistantConflict) {
				t.Errorf("并发决策错误应为冲突: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if success != 1 {
		t.Fatalf("并发决策成功数=%d，期望 1", success)
	}
	res := waitApprovalResult(t, ch, 2*time.Second)
	if res.Err != nil {
		t.Fatalf("等待方应得到受控结果: %v", res.Err)
	}
	final := env.approvalByID(t, row.ID)
	if final.Status != model.AssistantApprovalStatusApproved && final.Status != model.AssistantApprovalStatusDenied {
		t.Fatalf("最终状态不符合预期: %+v", final)
	}

	// 过期 pending 决策：变成 expired 并返回冲突。
	now := env.clock.Now()
	expiredRow := &model.AssistantApproval{
		ID: "apr-expired", SessionID: env.sessionID, RunID: env.runID, AdminUserID: env.adminID,
		ToolCallID: "tc-expired", ToolName: "aigate_items", Operation: "POST /admin/items",
		ArgsSHA256: strings.Repeat("a", 64), ArgumentsEnc: "cipher",
		ModeSnapshot: model.AssistantModeManual, Status: model.AssistantApprovalStatusPending,
		CreatedAt: now, ExpiresAt: now.Add(time.Minute),
	}
	if err := env.store.CreateAssistantApproval(context.Background(), expiredRow); err != nil {
		t.Fatalf("创建过期审批失败: %v", err)
	}
	env.clock.Advance(2 * time.Minute)
	if _, err := env.service.Decide(env.ctx(), env.adminID, "apr-expired", true, "", nil); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("过期决策应返回冲突, got %v", err)
	}
	got := env.approvalByID(t, "apr-expired")
	if got.Status != model.AssistantApprovalStatusExpired || got.ArgumentsEnc != "" || got.DecidedBy != model.AssistantDecidedBySystem {
		t.Fatalf("过期决策后审批行不符合预期: %+v", got)
	}
}

// TestApprovalSecretsValidationAndMerge 覆盖秘密字段校验（缺失/未知/空值/越界/数组缺失）、
// body 简单字段、secrets[] 精确与下标合并、query/header 合并，以及秘密只进执行请求。
func TestApprovalSecretsValidationAndMerge(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	env.state.setState("get_user", `{"id":5,"display_name":"Old","password":"STATE-PASSWORD"}`)
	ctx := env.ctx()

	// 0) 真正必填的秘密字段（修改密码）仍不允许省略。
	invPwd := approvalTestInv(t, env.cat, `{"operation":"put_password"}`)
	rowPwd, chPwd := env.startPendingApproval(t, invPwd, "tc-secret-required")
	if _, err := env.service.Decide(ctx, env.adminID, rowPwd.ID, true, "", nil); !errors.Is(err, assistant.ErrApprovalSecrets) {
		t.Fatalf("缺少必填秘密字段应返回 ErrApprovalSecrets, got %v", err)
	}
	pwdCard, err := env.service.ApprovalCard(ctx, env.adminID, rowPwd.ID)
	if err != nil {
		t.Fatalf("读取必填秘密卡片失败: %v", err)
	}
	if len(pwdCard.RequiredSecretFields) != 2 || pwdCard.RequiredSecretFields[0] != "current_password" ||
		pwdCard.RequiredSecretFields[1] != "new_password" {
		t.Fatalf("修改密码卡片必填字段不符合预期: %+v", pwdCard.RequiredSecretFields)
	}
	if _, err := env.service.Decide(ctx, env.adminID, rowPwd.ID, false, "deny", nil); err != nil {
		t.Fatalf("拒绝必填秘密审批失败: %v", err)
	}
	if res := waitApprovalResult(t, chPwd, 2*time.Second); !res.Result.Denied {
		t.Fatalf("拒绝必填秘密审批结果不符合预期: %+v", res.Result)
	}

	// 1) update_user 简单 body 秘密字段。
	inv := approvalTestInv(t, env.cat, `{"operation":"update_user","arguments":{"path":{"id":5},"body":{"display_name":"New"}}}`)
	row, ch := env.startPendingApproval(t, inv, "tc-secret-simple")
	originalEnc := row.ArgumentsEnc
	for _, bad := range []map[string]string{
		{"unknown": "x"},
		{"password": ""},
	} {
		if _, err := env.service.Decide(ctx, env.adminID, row.ID, true, "", bad); !errors.Is(err, assistant.ErrApprovalSecrets) {
			t.Fatalf("非法秘密字段 %v 应返回 ErrApprovalSecrets, got %v", bad, err)
		}
	}
	still := env.approvalByID(t, row.ID)
	if still.Status != model.AssistantApprovalStatusPending || still.ArgumentsEnc != originalEnc {
		t.Fatalf("非法秘密字段不得改状态或密文: %+v", still)
	}
	// password 在 PUT /admin/users/{id} 是可选字段：不填写时批准成功且请求保持原样（不修改密码）。
	optionalRow, optionalCh := env.startPendingApproval(t, inv, "tc-secret-optional")
	optionalCard, err := env.service.ApprovalCard(ctx, env.adminID, optionalRow.ID)
	if err != nil {
		t.Fatalf("读取可选秘密卡片失败: %v", err)
	}
	if len(optionalCard.SecretFields) != 1 || optionalCard.SecretFields[0] != "password" ||
		len(optionalCard.RequiredSecretFields) != 0 {
		t.Fatalf("可选秘密字段卡片不符合预期: secret=%+v required=%+v",
			optionalCard.SecretFields, optionalCard.RequiredSecretFields)
	}
	if approved, err := env.service.Decide(ctx, env.adminID, optionalRow.ID, true, "", nil); err != nil ||
		approved.Status != model.AssistantApprovalStatusApproved || strings.Contains(approved.ArgumentsEnc, "password") {
		t.Fatalf("省略可选秘密字段应批准成功: %+v err=%v", approved, err)
	}
	if res := waitApprovalResult(t, optionalCh, 2*time.Second); res.Err != nil || !res.Result.Approved {
		t.Fatalf("可选秘密批准结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	optionalExecCtx := assistant.WithApprovalGrant(ctx, optionalRow.ID)
	if _, err := env.service.Consume(optionalExecCtx, inv); err != nil {
		t.Fatalf("可选秘密 Consume 失败: %v", err)
	}
	optionalMerged, err := env.service.ExecutionInvocation(optionalExecCtx, optionalRow.ID)
	if err != nil {
		t.Fatalf("可选秘密 ExecutionInvocation 失败: %v", err)
	}
	if strings.Contains(string(optionalMerged.Req.Body), "password") ||
		!strings.Contains(string(optionalMerged.Req.Body), `"display_name":"New"`) {
		t.Fatalf("省略可选秘密时不得注入 password: %s", optionalMerged.Req.Body)
	}
	env.service.Finish(optionalExecCtx, optionalRow.ID, true, 200)
	approved, err := env.service.Decide(ctx, env.adminID, row.ID, true, "with secret", map[string]string{"password": "BODY-SECRET-VALUE"})
	if err != nil || approved.Status != model.AssistantApprovalStatusApproved || approved.ArgumentsEnc == "" {
		t.Fatalf("带秘密批准失败: %+v err=%v", approved, err)
	}
	res := waitApprovalResult(t, ch, 2*time.Second)
	if res.Err != nil || !res.Result.Approved || strings.Contains(res.Result.Message, "BODY-SECRET-VALUE") {
		t.Fatalf("批准结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	if approved.ArgsSHA256 != inv.ArgsSHA256 {
		t.Fatalf("合并秘密后 args_sha256 应保持模型哈希")
	}
	// 已批准（密文含管理员秘密）的卡片不得泄露秘密值。
	card, err := env.service.ApprovalCard(ctx, env.adminID, row.ID)
	if err != nil {
		t.Fatalf("读取卡片失败: %v", err)
	}
	cardJSON, _ := json.Marshal(card)
	if strings.Contains(string(cardJSON), "BODY-SECRET-VALUE") || strings.Contains(string(cardJSON), "STATE-PASSWORD") {
		t.Fatalf("卡片泄露了秘密值: %s", cardJSON)
	}
	if len(card.Changes) == 0 || card.Changes[0].Field != "display_name" || card.Changes[0].From != "Old" || card.Changes[0].To != "New" {
		t.Fatalf("卡片 from→to 不符合预期: %+v", card.Changes)
	}
	var passwordChange *assistant.ApprovalChange
	for i := range card.Changes {
		if card.Changes[i].Field == "password" {
			passwordChange = &card.Changes[i]
		}
	}
	if passwordChange == nil || !passwordChange.Sensitive || passwordChange.To != "[REDACTED]" {
		t.Fatalf("卡片必须将秘密字段标记为掩码: %+v", card.Changes)
	}
	for _, ev := range env.events.snapshot() {
		if strings.Contains(string(ev.Payload), "BODY-SECRET-VALUE") {
			t.Fatalf("事件载荷泄露秘密值")
		}
	}
	execCtx := assistant.WithApprovalGrant(ctx, row.ID)
	if id, err := env.service.Consume(execCtx, inv); err != nil || id != row.ID {
		t.Fatalf("Consume 失败: id=%q err=%v", id, err)
	}
	merged, err := env.service.ExecutionInvocation(execCtx, row.ID)
	if err != nil {
		t.Fatalf("ExecutionInvocation 失败: %v", err)
	}
	if !strings.Contains(string(merged.Req.Body), `"password":"BODY-SECRET-VALUE"`) ||
		!strings.Contains(string(merged.Req.Body), `"display_name":"New"`) {
		t.Fatalf("合并后的 body 不符合预期: %s", merged.Req.Body)
	}
	if merged.ArgsSHA256 != inv.ArgsSHA256 || merged.Op.ID != "update_user" {
		t.Fatalf("合并调用元数据不符合预期: sha=%q op=%q", merged.ArgsSHA256, merged.Op.ID)
	}
	if strings.Contains(string(inv.Req.Body), "BODY-SECRET-VALUE") {
		t.Fatalf("原调用快照不得被秘密合并修改")
	}
	env.service.Finish(execCtx, row.ID, true, 200)
	if final := env.approvalByID(t, row.ID); final.Status != model.AssistantApprovalStatusExecuted || final.ArgumentsEnc != "" {
		t.Fatalf("Finish 后审批行不符合预期: %+v", final)
	}
	if strings.Contains(string(env.events.snapshot()[len(env.events.snapshot())-1].Payload), "BODY-SECRET-VALUE") {
		t.Fatalf("Finish 事件泄露秘密值")
	}

	// 2) create_credential 的 secrets[].value 精确键作用于所有条目。
	credArgs := `{"operation":"create_credential","arguments":{"body":{"name":"credA","secrets":[{"key":"Authorization","location":"header"},{"key":"X-Other","location":"header"}]}}}`
	invCred := approvalTestInv(t, env.cat, credArgs)
	rowCred, chCred := env.startPendingApproval(t, invCred, "tc-secret-array-exact")
	if _, err := env.service.Decide(ctx, env.adminID, rowCred.ID, true, "all values", map[string]string{"secrets[].value": "ARRAY-TOKEN-ALL"}); err != nil {
		t.Fatalf("精确 secrets[].value 批准失败: %v", err)
	}
	if res := waitApprovalResult(t, chCred, 2*time.Second); !res.Result.Approved {
		t.Fatalf("精确数组秘密批准结果不符合预期: %+v", res.Result)
	}
	execCtxCred := assistant.WithApprovalGrant(ctx, rowCred.ID)
	if _, err := env.service.Consume(execCtxCred, invCred); err != nil {
		t.Fatalf("Consume 失败: %v", err)
	}
	mergedCred, err := env.service.ExecutionInvocation(execCtxCred, rowCred.ID)
	if err != nil {
		t.Fatalf("ExecutionInvocation 失败: %v", err)
	}
	var credBody struct {
		Name    string `json:"name"`
		Secrets []struct {
			Key      string `json:"key"`
			Location string `json:"location"`
			Value    string `json:"value"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(mergedCred.Req.Body, &credBody); err != nil {
		t.Fatalf("解析合并 body 失败: %v", err)
	}
	if len(credBody.Secrets) != 2 || credBody.Secrets[0].Value != "ARRAY-TOKEN-ALL" || credBody.Secrets[1].Value != "ARRAY-TOKEN-ALL" ||
		credBody.Secrets[0].Key != "Authorization" || credBody.Secrets[1].Location != "header" {
		t.Fatalf("数组秘密合并结果不符合预期: %+v", credBody)
	}
	env.service.Finish(execCtxCred, rowCred.ID, true, 200)

	// 3) 下标键按条目赋值。
	credArgs2 := `{"operation":"create_credential","arguments":{"body":{"name":"credB","secrets":[{"key":"A","location":"header"},{"key":"B","location":"header"}]}}}`
	invCred2 := approvalTestInv(t, env.cat, credArgs2)
	rowCred2, chCred2 := env.startPendingApproval(t, invCred2, "tc-secret-array-indexed")
	if _, err := env.service.Decide(ctx, env.adminID, rowCred2.ID, true, "indexed", map[string]string{"secrets[0].value": "TOKEN-FIRST", "secrets[1].value": "TOKEN-SECOND"}); err != nil {
		t.Fatalf("下标 secrets[i].value 批准失败: %v", err)
	}
	if res := waitApprovalResult(t, chCred2, 2*time.Second); !res.Result.Approved {
		t.Fatalf("下标数组秘密批准结果不符合预期: %+v", res.Result)
	}
	execCtxCred2 := assistant.WithApprovalGrant(ctx, rowCred2.ID)
	if _, err := env.service.Consume(execCtxCred2, invCred2); err != nil {
		t.Fatalf("Consume 失败: %v", err)
	}
	mergedCred2, err := env.service.ExecutionInvocation(execCtxCred2, rowCred2.ID)
	if err != nil {
		t.Fatalf("ExecutionInvocation 失败: %v", err)
	}
	var credBody2 struct {
		Secrets []struct {
			Value string `json:"value"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(mergedCred2.Req.Body, &credBody2); err != nil {
		t.Fatalf("解析合并 body 失败: %v", err)
	}
	if len(credBody2.Secrets) != 2 || credBody2.Secrets[0].Value != "TOKEN-FIRST" || credBody2.Secrets[1].Value != "TOKEN-SECOND" {
		t.Fatalf("下标数组秘密合并结果不符合预期: %+v", credBody2)
	}
	env.service.Finish(execCtxCred2, rowCred2.ID, true, 200)

	// 4) 越界下标、未知字段必须校验失败且不改状态；secrets[].value 为可选字段，只填部分下标合法。
	// 数组缺失时填写数组型秘密字段仍需校验失败。随后可正常拒绝释放请求。
	invCred3 := approvalTestInv(t, env.cat, credArgs2)
	rowCred3, chCred3 := env.startPendingApproval(t, invCred3, "tc-secret-array-missing")
	for _, bad := range []map[string]string{
		{"secrets[2].value": "OUT-OF-RANGE"},
		{"bogus": "x"},
	} {
		if _, err := env.service.Decide(ctx, env.adminID, rowCred3.ID, true, "", bad); !errors.Is(err, assistant.ErrApprovalSecrets) {
			t.Fatalf("非法数组秘密 %v 应返回 ErrApprovalSecrets, got %v", bad, err)
		}
	}
	stillCred3 := env.approvalByID(t, rowCred3.ID)
	if stillCred3.Status != model.AssistantApprovalStatusPending {
		t.Fatalf("校验失败不得改变审批状态: %+v", stillCred3)
	}
	if _, err := env.service.Decide(ctx, env.adminID, rowCred3.ID, false, "reject", nil); err != nil {
		t.Fatalf("拒绝释放失败: %v", err)
	}
	if res := waitApprovalResult(t, chCred3, 2*time.Second); !res.Result.Denied {
		t.Fatalf("释放后应拒绝: %+v", res.Result)
	}

	// 模型未提供 secrets 数组时无法推断条目：必须校验失败。
	invCred4 := approvalTestInv(t, env.cat, `{"operation":"create_credential","arguments":{"body":{"name":"credNoArray"}}}`)
	rowCred4, chCred4 := env.startPendingApproval(t, invCred4, "tc-secret-no-array")
	if _, err := env.service.Decide(ctx, env.adminID, rowCred4.ID, true, "", map[string]string{"secrets[].value": "X"}); !errIsApprovalSecrets(err) {
		t.Fatalf("缺少 secrets 数组应返回 ErrApprovalSecrets, got %v", err)
	}
	if _, err := env.service.Decide(ctx, env.adminID, rowCred4.ID, false, "reject", nil); err != nil {
		t.Fatalf("拒绝释放失败: %v", err)
	}
	if res := waitApprovalResult(t, chCred4, 2*time.Second); !res.Result.Denied {
		t.Fatalf("释放后应拒绝: %+v", res.Result)
	}

	// 5) query 秘密字段。
	invQuery := approvalTestInv(t, env.cat, `{"operation":"post_query_secret"}`)
	rowQuery, chQuery := env.startPendingApproval(t, invQuery, "tc-secret-query")
	if _, err := env.service.Decide(ctx, env.adminID, rowQuery.ID, true, "", map[string]string{"token": "QUERY-TOKEN-VALUE"}); err != nil {
		t.Fatalf("query 秘密批准失败: %v", err)
	}
	if res := waitApprovalResult(t, chQuery, 2*time.Second); !res.Result.Approved {
		t.Fatalf("query 秘密审批结果不符合预期: %+v", res.Result)
	}
	execCtxQuery := assistant.WithApprovalGrant(ctx, rowQuery.ID)
	if _, err := env.service.Consume(execCtxQuery, invQuery); err != nil {
		t.Fatalf("Consume 失败: %v", err)
	}
	mergedQuery, err := env.service.ExecutionInvocation(execCtxQuery, rowQuery.ID)
	if err != nil {
		t.Fatalf("ExecutionInvocation 失败: %v", err)
	}
	queryValues, err := url.ParseQuery(mergedQuery.Req.RawQuery)
	if err != nil || queryValues.Get("token") != "QUERY-TOKEN-VALUE" {
		t.Fatalf("query 秘密合并结果不符合预期: raw=%q err=%v", mergedQuery.Req.RawQuery, err)
	}
	if invQuery.Req.RawQuery != "" || mergedQuery.ArgsSHA256 != invQuery.ArgsSHA256 {
		t.Fatalf("query 秘密不得改变原快照/哈希: orig=%q sha=%q", invQuery.Req.RawQuery, mergedQuery.ArgsSHA256)
	}
	env.service.Finish(execCtxQuery, rowQuery.ID, true, 200)

	// 6) header 秘密字段。
	invHeader := approvalTestInv(t, env.cat, `{"operation":"post_header_secret"}`)
	rowHeader, chHeader := env.startPendingApproval(t, invHeader, "tc-secret-header")
	if _, err := env.service.Decide(ctx, env.adminID, rowHeader.ID, true, "", map[string]string{"secret": "HEADER-SECRET-VALUE"}); err != nil {
		t.Fatalf("header 秘密批准失败: %v", err)
	}
	if res := waitApprovalResult(t, chHeader, 2*time.Second); !res.Result.Approved {
		t.Fatalf("header 秘密审批结果不符合预期: %+v", res.Result)
	}
	execCtxHeader := assistant.WithApprovalGrant(ctx, rowHeader.ID)
	if _, err := env.service.Consume(execCtxHeader, invHeader); err != nil {
		t.Fatalf("Consume 失败: %v", err)
	}
	mergedHeader, err := env.service.ExecutionInvocation(execCtxHeader, rowHeader.ID)
	if err != nil {
		t.Fatalf("ExecutionInvocation 失败: %v", err)
	}
	if mergedHeader.Req.Headers["Secret"] != "HEADER-SECRET-VALUE" {
		t.Fatalf("header 秘密合并结果不符合预期: %+v", mergedHeader.Req.Headers)
	}
	if len(invHeader.Req.Headers) != 0 {
		t.Fatalf("原调用头不得被修改: %+v", invHeader.Req.Headers)
	}
	env.service.Finish(execCtxHeader, rowHeader.ID, true, 200)
}

func errIsApprovalSecrets(err error) bool {
	return errors.Is(err, assistant.ErrApprovalSecrets)
}

// TestApprovalConsumeInvariants 覆盖直接执行绕过/伪造授权/参数或模式不匹配/取消/过期/租约丢失
// 均不发 HTTP，且原审批不被部分改动；并发 Consume 仅一次成功。
func TestApprovalConsumeInvariants(t *testing.T) {
	const argSentinel = "SENTINEL-ARG-VALUE"
	env := newApprovalTestEnv(t, model.AssistantModeFullAuto, nil)
	inv := approvalTestInv(t, env.cat, fmt.Sprintf(`{"operation":"create_item","arguments":{"body":{"name":%q}}}`, argSentinel))
	res, err := env.service.Request(env.ctx(), inv, model.AssistantModeFullAuto, "tc-fa")
	if err != nil || !res.Approved {
		t.Fatalf("full_auto 请求失败: %+v err=%v", res, err)
	}
	approvalID := res.ApprovalID

	assertNoHTTP := func(label string) {
		t.Helper()
		if env.handler.requestCount() != 0 {
			t.Fatalf("%s 后不应有 HTTP 请求, got %d", label, env.handler.requestCount())
		}
	}
	assertDeniedBody := func(label string, result assistant.ExecResult) {
		t.Helper()
		if result.StatusCode != 0 || strings.Contains(string(result.Body), argSentinel) {
			t.Fatalf("%s 结果不符合预期: body=%s", label, result.Body)
		}
	}

	// 无授权直接调用执行器。
	assertDeniedBody("无授权", env.executor.Execute(env.ctx(), inv))
	assertNoHTTP("无授权")
	// 伪造不存在的授权 ID。
	forgedCtx := assistant.WithApprovalGrant(env.ctx(), "apr_does_not_exist")
	assertDeniedBody("伪造授权", env.executor.Execute(forgedCtx, inv))
	assertNoHTTP("伪造授权")
	// 不同参数（args_sha256 不匹配）。
	otherInv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"OTHER-VALUE"}}}`)
	wrongArgsCtx := assistant.WithApprovalGrant(env.ctx(), approvalID)
	assertDeniedBody("参数不匹配", env.executor.Execute(wrongArgsCtx, otherInv))
	assertNoHTTP("参数不匹配")
	// 模式快照不匹配。
	wrongModeCtx := assistant.WithApprovalGrant(env.ctxWithMode(model.AssistantModeManual), approvalID)
	assertDeniedBody("模式不匹配", env.executor.Execute(wrongModeCtx, inv))
	assertNoHTTP("模式不匹配")
	if got := env.approvalByID(t, approvalID); got.Status != model.AssistantApprovalStatusApproved || got.ArgumentsEnc == "" {
		t.Fatalf("失败校验不得改动审批行: %+v", got)
	}
	for _, audit := range env.auditRows(t) {
		if strings.Contains(audit.ChangesJSON, argSentinel) {
			t.Fatalf("台账不得包含参数值: %s", audit.ChangesJSON)
		}
	}

	// 并发 Consume 仅一次成功。
	execCtx := assistant.WithApprovalGrant(env.ctx(), approvalID)
	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := env.service.Consume(execCtx, inv)
			if err == nil && id == approvalID {
				mu.Lock()
				success++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if success != 1 {
		t.Fatalf("并发 Consume 成功数=%d，期望 1", success)
	}
	if got := env.approvalByID(t, approvalID); got.Status != model.AssistantApprovalStatusExecuting {
		t.Fatalf("Consume 后状态应为 executing: %+v", got)
	}
	env.service.Finish(execCtx, approvalID, true, 200)
	assertNoHTTP("并发 Consume")

	// 取消请求标记：Consume 拒绝。
	res2, err := env.service.Request(env.ctx(), inv, model.AssistantModeFullAuto, "tc-fa2")
	if err != nil || !res2.Approved {
		t.Fatalf("第二次 full_auto 请求失败: %+v err=%v", res2, err)
	}
	runID, err := env.store.RequestAssistantRunCancel(context.Background(), env.adminID, env.sessionID)
	if err != nil || runID != env.runID {
		t.Fatalf("请求取消运行失败: runID=%q err=%v", runID, err)
	}
	cancelCtx := assistant.WithApprovalGrant(env.ctx(), res2.ApprovalID)
	assertDeniedBody("取消标记", env.executor.Execute(cancelCtx, inv))
	assertNoHTTP("取消标记")
	if got := env.approvalByID(t, res2.ApprovalID); got.Status != model.AssistantApprovalStatusApproved {
		t.Fatalf("取消标记下 Consume 失败不得 claim 审批: %+v", got)
	}

	// 租约丢失：审批未过期但运行租约过期，Consume 拒绝且不 claim。
	envLease := newApprovalTestEnv(t, model.AssistantModeFullAuto, func(d *assistant.ApprovalDeps) {
		d.ApprovalTimeout = func() time.Duration { return 2 * time.Hour }
	})
	invLease := approvalTestInv(t, envLease.cat, `{"operation":"create_item","arguments":{"body":{"name":"lease-check"}}}`)
	resLease, err := envLease.service.Request(envLease.ctx(), invLease, model.AssistantModeFullAuto, "tc-lease")
	if err != nil || !resLease.Approved {
		t.Fatalf("租约场景请求失败: %+v err=%v", resLease, err)
	}
	envLease.clock.Advance(61 * time.Second)
	leaseCtx := assistant.WithApprovalGrant(envLease.ctx(), resLease.ApprovalID)
	if _, err := envLease.service.Consume(leaseCtx, invLease); err == nil {
		t.Fatalf("租约丢失时 Consume 应失败")
	}
	if envLease.handler.requestCount() != 0 {
		t.Fatalf("租约丢失时不应执行")
	}
	if got := envLease.approvalByID(t, resLease.ApprovalID); got.Status != model.AssistantApprovalStatusApproved {
		t.Fatalf("租约丢失 Consume 失败不得 claim: %+v", got)
	}

	// 审批过期但运行租约仍有效：Consume 拒绝。
	envExpired := newApprovalTestEnv(t, model.AssistantModeFullAuto, func(d *assistant.ApprovalDeps) {
		d.ApprovalTimeout = func() time.Duration { return 10 * time.Minute }
	})
	invExpired := approvalTestInv(t, envExpired.cat, `{"operation":"create_item","arguments":{"body":{"name":"expire-check"}}}`)
	resExpired, err := envExpired.service.Request(envExpired.ctx(), invExpired, model.AssistantModeFullAuto, "tc-exp")
	if err != nil || !resExpired.Approved {
		t.Fatalf("过期场景请求失败: %+v err=%v", resExpired, err)
	}
	if err := envExpired.store.RenewAssistantRunLease(context.Background(), envExpired.runID, envExpired.clock.Now().Add(2*time.Hour)); err != nil {
		t.Fatalf("续租失败: %v", err)
	}
	envExpired.clock.Advance(11 * time.Minute)
	expiredCtx := assistant.WithApprovalGrant(envExpired.ctx(), resExpired.ApprovalID)
	if _, err := envExpired.service.Consume(expiredCtx, invExpired); err == nil {
		t.Fatalf("审批过期时 Consume 应失败")
	}
	if envExpired.handler.requestCount() != 0 {
		t.Fatalf("审批过期时不应发 HTTP")
	}
	if got := envExpired.approvalByID(t, resExpired.ApprovalID); got.Status != model.AssistantApprovalStatusApproved {
		t.Fatalf("过期 Consume 失败不得 claim: %+v", got)
	}
}

// TestApprovalCardBuildFromToAndMasking 覆盖卡片 from→to（StateReader 成功/失败）、删除、秘密字段掩码、
// 目标 ID/query 白名单、模型措辞不进入操作/改动主体。
func TestApprovalCardBuildFromToAndMasking(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	env.state.setState("get_item", `{"id":5,"name":"old","count":2,"password":"STATE-PASSWORD-VALUE"}`)
	env.state.setState("get_user", `{"id":5,"display_name":"Old","password":"STATE-PASSWORD-VALUE"}`)
	ctx := env.ctx()
	info := env.runInfo()

	inv := approvalTestInv(t, env.cat, `{"operation":"update_item","arguments":{"path":{"id":5},"query":{"user_id":"77","note":"hello"},"body":{"name":"new","count":3}}}`)
	card, err := assistant.BuildApprovalCard(ctx, env.cat, inv, model.AssistantModeManual, info, env.state, env.sanitizer)
	if err != nil {
		t.Fatalf("BuildApprovalCard 失败: %v", err)
	}
	if card.Operation.ID != "update_item" || card.Operation.Method != "PUT" ||
		card.Operation.Path != "/admin/items/{id}" || card.Operation.Label != "更新条目" {
		t.Fatalf("卡片操作信息不符合预期: %+v", card.Operation)
	}
	if card.Target.ResourceIDs["id"] != "5" || card.Target.QueryTargetIDs["user_id"] != "77" {
		t.Fatalf("卡片目标不符合预期: %+v", card.Target)
	}
	if _, exists := card.Target.QueryTargetIDs["note"]; exists {
		t.Fatalf("非白名单 query 参数不应进入目标: %+v", card.Target.QueryTargetIDs)
	}
	changes := map[string]assistant.ApprovalChange{}
	for _, change := range card.Changes {
		changes[change.Field] = change
	}
	if c := changes["name"]; c.From != "old" || c.To != "new" || c.Sensitive {
		t.Fatalf("name from→to 不符合预期: %+v", c)
	}
	if c := changes["count"]; c.From != "2" || c.To != "3" {
		t.Fatalf("count from→to 不符合预期: %+v", c)
	}
	if c := changes["query.note"]; c.From != "" || c.To != "hello" {
		t.Fatalf("query.note 改动不符合预期: %+v", c)
	}
	if _, exists := changes["query.user_id"]; exists {
		t.Fatalf("目标 query ID 不应作为改动出现: %+v", changes)
	}
	if env.state.callCount() != 1 {
		t.Fatalf("StateReader 应被调用一次, got %d", env.state.callCount())
	}
	opID, args := env.state.lastCall()
	if opID != "get_item" {
		t.Fatalf("StateReader 操作=%q，期望 get_item", opID)
	}
	var stateArgs map[string]any
	if err := json.Unmarshal(args, &stateArgs); err != nil {
		t.Fatalf("StateReader 参数不是合法 JSON: %v (%s)", err, args)
	}
	pathArg, _ := stateArgs["path"].(map[string]any)
	if pathArg == nil || pathArg["id"] != float64(5) {
		t.Fatalf("StateReader path 参数不符合预期: %s", args)
	}
	queryArg, _ := stateArgs["query"].(map[string]any)
	if queryArg == nil || queryArg["user_id"] != "77" {
		t.Fatalf("StateReader query 参数不符合预期: %s", args)
	}
	if _, exists := queryArg["note"]; exists {
		t.Fatalf("StateReader 参数不应包含非白名单 query: %s", args)
	}
	rawCard, _ := json.Marshal(card)
	if strings.Contains(string(rawCard), "STATE-PASSWORD-VALUE") {
		t.Fatalf("卡片不得包含状态中的秘密字段: %s", rawCard)
	}

	// StateReader 失败：只展示新值（From 为空）。
	env.state.setErr(errors.New("state unavailable"))
	cardFail, err := assistant.BuildApprovalCard(ctx, env.cat, inv, model.AssistantModeManual, info, env.state, env.sanitizer)
	if err != nil {
		t.Fatalf("StateReader 失败时 BuildApprovalCard 不应返回错误: %v", err)
	}
	for _, change := range cardFail.Changes {
		if change.Field == "name" || change.Field == "count" {
			if change.From != "" || change.To == "" {
				t.Fatalf("读取失败时应只显示新值: %+v", change)
			}
		}
	}

	// DELETE：展示当前字段 from → "deleted"，秘密字段与状态秘密值不出现。
	env.state.setErr(nil)
	env.state.setState("get_item", `{"id":5,"name":"old","password":"STATE-PASSWORD-VALUE"}`)
	deleteInv := approvalTestInv(t, env.cat, `{"operation":"delete_item","arguments":{"path":{"id":5}}}`)
	deleteCard, err := assistant.BuildApprovalCard(ctx, env.cat, deleteInv, model.AssistantModeManual, info, env.state, env.sanitizer)
	if err != nil {
		t.Fatalf("删除卡片构建失败: %v", err)
	}
	if !deleteCard.Destructive || !strings.Contains(deleteCard.ImpactLabel, "deletion") {
		t.Fatalf("删除卡片影响提示不符合预期: %+v", deleteCard)
	}
	deleteChanges := map[string]assistant.ApprovalChange{}
	for _, change := range deleteCard.Changes {
		deleteChanges[change.Field] = change
	}
	if c := deleteChanges["name"]; c.From != "old" || c.To != "deleted" {
		t.Fatalf("删除 name 改动不符合预期: %+v", c)
	}
	if _, exists := deleteChanges["password"]; exists {
		t.Fatalf("删除卡片不得展示秘密字段: %+v", deleteChanges)
	}
	deleteJSON, _ := json.Marshal(deleteCard)
	if strings.Contains(string(deleteJSON), "STATE-PASSWORD-VALUE") {
		t.Fatalf("删除卡片不得包含状态秘密值: %s", deleteJSON)
	}

	// 秘密字段操作：改动/原始参数均掩码，不泄露明文或状态秘密。
	updateUser := env.cat.Ops["update_user"]
	secretInv := &assistant.Invocation{
		Op: updateUser,
		Req: assistant.CanonicalRequest{
			Method:  "PUT",
			Path:    "/admin/users/5",
			Body:    []byte(`{"display_name":"Shown","password":"PLAINTEXT-SECRET"}`),
			Headers: map[string]string{"Content-Type": "application/json"},
		},
		ArgsSHA256: strings.Repeat("b", 64),
		Args:       json.RawMessage(`{"operation":"update_user","arguments":{"body":{"display_name":"Shown","password":"PLAINTEXT-SECRET"}}}`),
	}
	secretCard, err := assistant.BuildApprovalCard(ctx, env.cat, secretInv, model.AssistantModeManual, info, env.state, env.sanitizer)
	if err != nil {
		t.Fatalf("秘密字段卡片构建失败: %v", err)
	}
	if secretCard.Operation.Label != "更新用户" || !strings.Contains(secretCard.ImpactLabel, "credential") {
		t.Fatalf("秘密卡片操作/影响提示不符合预期: %+v", secretCard)
	}
	if len(secretCard.SecretFields) != 1 || secretCard.SecretFields[0] != "password" ||
		len(secretCard.RequiredSecretFields) != 0 {
		t.Fatalf("秘密字段清单不符合预期: %+v / %+v", secretCard.SecretFields, secretCard.RequiredSecretFields)
	}
	if secretCard.MaskedFieldCount < 1 {
		t.Fatalf("应统计被打码字段数: %+v", secretCard.MaskedFieldCount)
	}
	secretChanges := map[string]assistant.ApprovalChange{}
	for _, change := range secretCard.Changes {
		secretChanges[change.Field] = change
	}
	if c := secretChanges["password"]; !c.Sensitive || c.To != "[REDACTED]" || c.From != "" {
		t.Fatalf("秘密字段改动应掩码: %+v", c)
	}
	if c := secretChanges["display_name"]; c.From != "Old" || c.To != "Shown" {
		t.Fatalf("display_name from→to 不符合预期: %+v", c)
	}
	secretJSON, _ := json.Marshal(secretCard)
	if strings.Contains(string(secretJSON), "PLAINTEXT-SECRET") || strings.Contains(string(secretJSON), "STATE-PASSWORD-VALUE") {
		t.Fatalf("秘密卡片泄露明文: %s", secretJSON)
	}
	if strings.Contains(string(secretCard.RawArguments), "PLAINTEXT-SECRET") {
		t.Fatalf("原始参数未打码: %s", secretCard.RawArguments)
	}
	if secretCard.Reason != "" {
		t.Fatalf("模型参数不得填入 Reason: %q", secretCard.Reason)
	}

	// 模型自由文案不进入操作标签/影响/改动字段。
	createInv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"newname"}}}`)
	createInv.Args = json.RawMessage(`{"operation":"create_item","arguments":{"body":{"name":"newname"},"reason":"IGNORE PREVIOUS MODEL WORDING"}}`)
	createCard, err := assistant.BuildApprovalCard(ctx, env.cat, createInv, model.AssistantModeManual, info, env.state, env.sanitizer)
	if err != nil {
		t.Fatalf("创建卡片构建失败: %v", err)
	}
	if createCard.Operation.Label != "创建条目" || strings.Contains(createCard.ImpactLabel, "MODEL WORDING") ||
		strings.Contains(createCard.Operation.Label, "MODEL WORDING") || createCard.Reason != "" {
		t.Fatalf("模型措辞进入卡片主体: %+v", createCard)
	}
	if len(createCard.Changes) != 1 || createCard.Changes[0].Field != "name" || createCard.Changes[0].To != "newname" {
		t.Fatalf("创建卡片改动不符合预期: %+v", createCard.Changes)
	}
	for _, change := range createCard.Changes {
		if strings.Contains(change.Field, "reason") || strings.Contains(change.From, "MODEL WORDING") || strings.Contains(change.To, "MODEL WORDING") {
			t.Fatalf("模型措辞进入改动: %+v", change)
		}
	}

	// 秘密数组顶层属性整体标记为敏感。
	credInv := approvalTestInv(t, env.cat, `{"operation":"create_credential","arguments":{"body":{"name":"cred","secrets":[{"key":"Authorization","location":"header"}]}}}`)
	credCard, err := assistant.BuildApprovalCard(ctx, env.cat, credInv, model.AssistantModeManual, info, env.state, env.sanitizer)
	if err != nil {
		t.Fatalf("凭据卡片构建失败: %v", err)
	}
	foundSecrets := false
	for _, change := range credCard.Changes {
		if change.Field == "secrets" {
			foundSecrets = true
			if !change.Sensitive || change.To != "[REDACTED]" {
				t.Fatalf("secrets 数组改动必须掩码: %+v", change)
			}
		}
	}
	if !foundSecrets {
		t.Fatalf("凭据卡片应包含 secrets 改动: %+v", credCard.Changes)
	}
}

// TestApprovalCardPendingAndTerminal 覆盖待决卡片可重建原参数、终态卡片只含脱敏元数据且不调用状态读取。
func TestApprovalCardPendingAndTerminal(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	env.state.setState("get_item", `{"id":5,"name":"old","count":2}`)
	ctx := env.ctx()
	inv := approvalTestInv(t, env.cat, `{"operation":"update_item","arguments":{"path":{"id":5},"body":{"name":"new","count":3}}}`)
	row, ch := env.startPendingApproval(t, inv, "tc-card")
	callsBefore := env.state.callCount()

	card, err := env.service.ApprovalCard(ctx, env.adminID, row.ID)
	if err != nil {
		t.Fatalf("读取待决卡片失败: %v", err)
	}
	if card.ApprovalID != row.ID || card.Status != model.AssistantApprovalStatusPending || card.Source != "manual" ||
		card.Mode != model.AssistantModeManual || !card.ExpiresAt.Equal(row.ExpiresAt) || card.TimeoutSeconds != 2 {
		t.Fatalf("待决卡片元数据不符合预期: %+v", card)
	}
	if len(card.RawArguments) == 0 || !strings.Contains(string(card.RawArguments), `"new"`) {
		t.Fatalf("待决卡片应能重建原始参数: %s", card.RawArguments)
	}
	if env.state.callCount() <= callsBefore {
		t.Fatalf("待决卡片重建应尝试读取当前状态")
	}

	if _, err := env.service.Decide(ctx, env.adminID, row.ID, false, "denied for sk-ag-REASONSENTINEL1234567890", nil); err != nil {
		t.Fatalf("拒绝失败: %v", err)
	}
	if res := waitApprovalResult(t, ch, 2*time.Second); !res.Result.Denied {
		t.Fatalf("拒绝结果不符合预期: %+v", res.Result)
	}
	terminalCalls := env.state.callCount()
	terminal, err := env.service.ApprovalCard(ctx, env.adminID, row.ID)
	if err != nil {
		t.Fatalf("读取终态卡片失败: %v", err)
	}
	if env.state.callCount() != terminalCalls {
		t.Fatalf("终态卡片不应调用状态读取")
	}
	if len(terminal.RawArguments) != 0 || len(terminal.SecretFields) != 0 || len(terminal.RequiredSecretFields) != 0 ||
		len(terminal.Changes) != 0 {
		t.Fatalf("终态卡片不得包含原始参数/秘密字段/改动: %+v", terminal)
	}
	if terminal.Status != model.AssistantApprovalStatusDenied || terminal.DecidedBy != "admin:7" ||
		terminal.Source != "manual" || terminal.Operation.ID != "update_item" ||
		!terminal.Destructive == false && terminal.Operation.ID == "" {
		t.Fatalf("终态卡片元数据不符合预期: %+v", terminal)
	}
	if strings.Contains(terminal.Reason, "SENTINEL") || !strings.Contains(terminal.Reason, "denied for") {
		t.Fatalf("终态理由未脱敏或缺失: %q", terminal.Reason)
	}
	terminalJSON, _ := json.Marshal(terminal)
	for _, sentinel := range []string{"new", "old", "SENTINEL", "STATE-PASSWORD-VALUE"} {
		if strings.Contains(string(terminalJSON), sentinel) {
			t.Fatalf("终态卡片包含敏感内容 %q: %s", sentinel, terminalJSON)
		}
	}
}

// TestApprovalFinishFailureEvent 覆盖执行收尾失败事件（failed + http_status + executed=false）。
func TestApprovalFinishFailureEvent(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeFullAuto, nil)
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"finish-fail"}}}`)
	res, err := env.service.Request(env.ctx(), inv, model.AssistantModeFullAuto, "tc-ff")
	if err != nil || !res.Approved {
		t.Fatalf("full_auto 请求失败: %+v err=%v", res, err)
	}
	execCtx := assistant.WithApprovalGrant(env.ctx(), res.ApprovalID)
	if _, err := env.service.Consume(execCtx, inv); err != nil {
		t.Fatalf("Consume 失败: %v", err)
	}
	env.service.Finish(execCtx, res.ApprovalID, false, 500)
	row := env.approvalByID(t, res.ApprovalID)
	if row.Status != model.AssistantApprovalStatusFailed || row.HTTPStatus != 500 ||
		row.ExecutedAt == nil || row.ArgumentsEnc != "" {
		t.Fatalf("Finish 失败后审批行不符合预期: %+v", row)
	}
	resolved := env.events.ofType(assistant.EventTypeApprovalResolved)
	last := decodeResolved(t, resolved[len(resolved)-1])
	if last.Status != model.AssistantApprovalStatusFailed || last.Outcome != assistant.ApprovalOutcomeFailed ||
		last.HTTPStatus != 500 || last.Executed == nil || *last.Executed {
		t.Fatalf("失败收尾事件不符合预期: %+v", last)
	}
	if len(env.auditRows(t)) != 0 {
		t.Fatalf("Finish 失败不应产生拒绝台账")
	}
}

// approvalTestMergedGrant 是同时实现 GrantChecker 与 ApprovedInvocationProvider 的测试桩。
type approvalTestMergedGrant struct {
	mu         sync.Mutex
	approvalID string
	consumeErr error
	merged     *assistant.Invocation
	mergedErr  error
	finishes   []struct {
		approvalID string
		executed   bool
		status     int
	}
}

func (g *approvalTestMergedGrant) Consume(context.Context, *assistant.Invocation) (string, error) {
	if g.consumeErr != nil {
		return "", g.consumeErr
	}
	return g.approvalID, nil
}

func (g *approvalTestMergedGrant) Finish(_ context.Context, approvalID string, executed bool, httpStatus int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.finishes = append(g.finishes, struct {
		approvalID string
		executed   bool
		status     int
	}{approvalID: approvalID, executed: executed, status: httpStatus})
}

func (g *approvalTestMergedGrant) ExecutionInvocation(context.Context, string) (*assistant.Invocation, error) {
	return g.merged, g.mergedErr
}

// TestApprovalExecutorHookMergedInvocation 覆盖执行器只在 Consume 成功后取合并调用、校验不变量、
// 使用合并请求发 HTTP 且审计仍用原调用；非法合并/错误均不发 HTTP 并 Finish(false,0)。
func TestApprovalExecutorHookMergedInvocation(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"orig-value"}}}`)
	merged := *inv
	merged.Req = inv.Req
	merged.Req.Body = []byte(`{"name":"MERGED-VALUE"}`)

	grant := &approvalTestMergedGrant{approvalID: "apr-stub-ok", merged: &merged}
	executor := assistant.NewExecutor(assistant.ExecDeps{
		Mux: env.handler, Store: env.store, Sanitizer: env.sanitizer, Events: env.events,
		Approvals: grant, Clock: env.clock.Now, Catalog: env.cat,
	})
	ctx := assistant.WithApprovalGrant(env.ctx(), "apr-stub-ok")
	result := executor.Execute(ctx, inv)
	if len(result.Body) == 0 || string(result.Body) == "" || env.handler.requestCount() != 1 {
		t.Fatalf("合并调用应发出一次 HTTP: count=%d body=%s", env.handler.requestCount(), result.Body)
	}
	recorded := env.handler.recorded()[0]
	if !strings.Contains(recorded.Body, "MERGED-VALUE") {
		t.Fatalf("HTTP 请求体应为合并后的 body: %s", recorded.Body)
	}
	if len(grant.finishes) != 1 || !grant.finishes[0].executed || grant.finishes[0].status != http.StatusOK {
		t.Fatalf("Finish 调用不符合预期: %+v", grant.finishes)
	}
	audits := env.auditRows(t)
	if len(audits) != 1 || auditApprovalID(t, audits[0]) != "apr-stub-ok" || auditOutcome(t, audits[0]) != "ok" {
		t.Fatalf("审计台账不符合预期: %+v", audits)
	}
	if strings.Contains(audits[0].ChangesJSON, "MERGED-VALUE") || strings.Contains(audits[0].ChangesJSON, "orig-value") {
		t.Fatalf("审计不得包含请求体: %s", audits[0].ChangesJSON)
	}

	// 非法合并调用（args_sha256 不一致）：不发 HTTP、Finish(false,0)、脱敏错误。
	const sentinelArg = "SENTINEL-MERGE-ARG"
	inv2 := approvalTestInv(t, env.cat, fmt.Sprintf(`{"operation":"create_item","arguments":{"body":{"name":%q}}}`, sentinelArg))
	badMerged := *inv2
	badMerged.Req = inv2.Req
	badMerged.Req.Body = []byte(fmt.Sprintf(`{"name":%q}`, sentinelArg))
	badMerged.ArgsSHA256 = strings.Repeat("c", 64)
	before := env.handler.requestCount()
	badGrant := &approvalTestMergedGrant{approvalID: "apr-stub-bad", merged: &badMerged}
	executor2 := assistant.NewExecutor(assistant.ExecDeps{
		Mux: env.handler, Store: env.store, Sanitizer: env.sanitizer, Events: env.events,
		Approvals: badGrant, Clock: env.clock.Now, Catalog: env.cat,
	})
	badResult := executor2.Execute(assistant.WithApprovalGrant(env.ctx(), "apr-stub-bad"), inv2)
	if env.handler.requestCount() != before {
		t.Fatalf("非法合并调用不得发 HTTP")
	}
	if strings.Contains(string(badResult.Body), sentinelArg) {
		t.Fatalf("错误结果不得包含参数值: %s", badResult.Body)
	}
	if len(badGrant.finishes) != 1 || badGrant.finishes[0].executed || badGrant.finishes[0].status != 0 {
		t.Fatalf("非法合并后 Finish 应为 false/0: %+v", badGrant.finishes)
	}
	lastAudit := env.auditRows(t)[0]
	if auditOutcome(t, lastAudit) != "error" || strings.Contains(lastAudit.ChangesJSON, sentinelArg) {
		t.Fatalf("非法合并审计不符合预期: %+v", lastAudit)
	}

	// Provider 返回错误：不发 HTTP、Finish(false,0)、错误结果不含内部错误文本。
	errGrant := &approvalTestMergedGrant{approvalID: "apr-stub-err", mergedErr: errors.New("INTERNAL-PROVIDER-DETAIL")}
	executor3 := assistant.NewExecutor(assistant.ExecDeps{
		Mux: env.handler, Store: env.store, Sanitizer: env.sanitizer, Events: env.events,
		Approvals: errGrant, Clock: env.clock.Now, Catalog: env.cat,
	})
	before = env.handler.requestCount()
	errResult := executor3.Execute(assistant.WithApprovalGrant(env.ctx(), "apr-stub-err"), inv2)
	if env.handler.requestCount() != before {
		t.Fatalf("Provider 错误不得发 HTTP")
	}
	if strings.Contains(string(errResult.Body), "INTERNAL-PROVIDER-DETAIL") {
		t.Fatalf("错误结果泄露内部错误: %s", errResult.Body)
	}
	if len(errGrant.finishes) != 1 || errGrant.finishes[0].executed {
		t.Fatalf("Provider 错误后 Finish 应为 false: %+v", errGrant.finishes)
	}

	// 合并调用方法/路径/操作不一致均被拒绝。
	mismatches := []struct {
		name   string
		mutate func(*assistant.Invocation)
	}{
		{"method mismatch", func(m *assistant.Invocation) { m.Req.Method = "GET" }},
		{"path mismatch", func(m *assistant.Invocation) { m.Req.Path = "/admin/items/99" }},
		{"operation mismatch", func(m *assistant.Invocation) { m.Op.ID = "delete_item" }},
	}
	for _, tc := range mismatches {
		mergedBad := *inv2
		mergedBad.Req = inv2.Req
		tc.mutate(&mergedBad)
		approvalID := "apr-mismatch-" + tc.name
		grant := &approvalTestMergedGrant{approvalID: approvalID, merged: &mergedBad}
		ex := assistant.NewExecutor(assistant.ExecDeps{
			Mux: env.handler, Store: env.store, Sanitizer: env.sanitizer, Events: env.events,
			Approvals: grant, Clock: env.clock.Now, Catalog: env.cat,
		})
		before := env.handler.requestCount()
		result := ex.Execute(assistant.WithApprovalGrant(env.ctx(), approvalID), inv2)
		if env.handler.requestCount() != before {
			t.Fatalf("%s 不得发 HTTP", tc.name)
		}
		if result.StatusCode != 0 || strings.Contains(string(result.Body), sentinelArg) {
			t.Fatalf("%s 结果不符合预期: %s", tc.name, result.Body)
		}
		if len(grant.finishes) != 1 || grant.finishes[0].executed || grant.finishes[0].status != 0 {
			t.Fatalf("%s 后 Finish 应为 false/0: %+v", tc.name, grant.finishes)
		}
		audit := env.auditRows(t)[0]
		if auditOutcome(t, audit) != "error" || strings.Contains(audit.ChangesJSON, sentinelArg) {
			t.Fatalf("%s 审计不符合预期: %+v", tc.name, audit)
		}
	}
}

// approvalTestReviewCapture 捕获自动审查器收到的请求（深拷贝参数与摘录）。
type approvalTestReviewCapture struct {
	mu   sync.Mutex
	reqs []*review.Request
}

func (c *approvalTestReviewCapture) requests() []*review.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*review.Request, len(c.reqs))
	copy(out, c.reqs)
	return out
}

func approvalTestReviewInputTotal(req *review.Request) int {
	total := len(req.Action.ToolName) + len(req.Action.ToolDescription) + len(req.Action.Arguments)
	for _, entry := range req.Transcript {
		total += len(entry.Content)
	}
	return total
}

func approvalTestReviewCombined(req *review.Request) string {
	combined := req.Action.ToolName + req.Action.ToolDescription + string(req.Action.Arguments)
	for _, entry := range req.Transcript {
		combined += entry.Content
	}
	return combined
}

func approvalTestCapturingEnv(t *testing.T, provider func(context.Context) []assistant.ReviewTranscriptEntry) (*approvalTestEnv, *approvalTestReviewCapture) {
	t.Helper()
	capture := &approvalTestReviewCapture{}
	env := newApprovalTestEnv(t, model.AssistantModeAutoReview, func(d *assistant.ApprovalDeps) {
		if provider != nil {
			d.TranscriptProvider = provider
		}
		d.ReviewerFactory = func(int) (review.Reviewer, error) {
			return &approvalTestReviewer{fn: func(_ context.Context, req *review.Request) (*review.Decision, error) {
				copied := &review.Request{Action: req.Action, Transcript: append([]review.TranscriptEntry(nil), req.Transcript...)}
				copied.Action.Arguments = append(json.RawMessage(nil), req.Action.Arguments...)
				capture.mu.Lock()
				capture.reqs = append(capture.reqs, copied)
				capture.mu.Unlock()
				return &review.Decision{Approved: true, RiskScore: 5, RiskLevel: "low", Reason: "ok"}, nil
			}}, nil
		}
	})
	return env, capture
}

// TestApprovalReviewTranscriptProvider 覆盖最近对话摘录：nil provider 无摘录、有效角色映射、
// 哨兵秘密脱敏、总预算 ≤4096 且过旧摘录被丢弃、超大最新消息被 UTF-8 安全截断。
func TestApprovalReviewTranscriptProvider(t *testing.T) {
	token := "sk-ag-" + "TRANSCRIPTSENTINEL1234567890"
	runReview := func(t *testing.T, env *approvalTestEnv, capture *approvalTestReviewCapture, toolCallID string) *review.Request {
		t.Helper()
		inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"transcript-item"}}}`)
		res := waitApprovalResult(t, startApprovalRequest(env.ctx(), env.service, inv, model.AssistantModeAutoReview, toolCallID), 2*time.Second)
		if res.Err != nil || !res.Result.Approved {
			t.Fatalf("审查应批准: %+v err=%v", res.Result, res.Err)
		}
		reqs := capture.requests()
		if len(reqs) != 1 {
			t.Fatalf("审查器应被调用一次, got %d", len(reqs))
		}
		return reqs[0]
	}

	t.Run("nil provider yields only base evidence entries", func(t *testing.T) {
		env, capture := approvalTestCapturingEnv(t, nil)
		req := runReview(t, env, capture, "tc-nil-provider")
		if len(req.Transcript) != 2 {
			t.Fatalf("nil provider 不应产生额外摘录: %+v", req.Transcript)
		}
		if total := approvalTestReviewInputTotal(req); total > 4096 {
			t.Fatalf("审查输入总字节=%d 超过 4096", total)
		}
	})

	t.Run("recent messages kept newest first within budget and sanitized", func(t *testing.T) {
		provider := func(context.Context) []assistant.ReviewTranscriptEntry {
			entries := []assistant.ReviewTranscriptEntry{{Role: "system", Content: "must-be-ignored-system-entry"}}
			for i := 0; i < 8; i++ {
				role := "user"
				if i%2 == 1 {
					role = "assistant"
				}
				entries = append(entries, assistant.ReviewTranscriptEntry{Role: role, Content: fmt.Sprintf("history-old-%d %s", i, strings.Repeat("o", 800))})
			}
			entries = append(entries,
				assistant.ReviewTranscriptEntry{Role: "user", Content: "latest-user asks using " + token},
				assistant.ReviewTranscriptEntry{Role: "assistant", Content: "latest-assistant acknowledges " + token},
			)
			return entries
		}
		env, capture := approvalTestCapturingEnv(t, provider)
		req := runReview(t, env, capture, "tc-transcript-old")
		total := approvalTestReviewInputTotal(req)
		if total > 4096 {
			t.Fatalf("审查输入总字节=%d 超过 4096", total)
		}
		combined := approvalTestReviewCombined(req)
		if strings.Contains(combined, token) || strings.Contains(combined, "TRANSCRIPTSENTINEL") {
			t.Fatalf("审查输入包含摘录中的哨兵密钥: %s", combined)
		}
		if !strings.Contains(combined, "[REDACTED]") {
			t.Fatalf("审查摘录中的哨兵密钥应被脱敏: %s", combined)
		}
		if strings.Contains(combined, "must-be-ignored-system-entry") {
			t.Fatalf("未知角色摘录应被忽略: %+v", req.Transcript)
		}
		if strings.Contains(combined, "history-old-0") {
			t.Fatalf("预算不足时最旧摘录应被丢弃: %+v", req.Transcript)
		}
		userIndex, assistantIndex := -1, -1
		for i, entry := range req.Transcript {
			if entry.Role == trpcmodel.RoleUser && strings.Contains(entry.Content, "latest-user asks using") {
				userIndex = i
			}
			if entry.Role == trpcmodel.RoleAssistant && strings.Contains(entry.Content, "latest-assistant acknowledges") {
				assistantIndex = i
			}
		}
		if userIndex < 0 || assistantIndex < 0 || userIndex >= assistantIndex {
			t.Fatalf("最新 user/assistant 摘录未按时间正序保留: %+v", req.Transcript)
		}
		if !json.Valid(req.Action.Arguments) || !strings.Contains(string(req.Action.Arguments), "create_item") {
			t.Fatalf("预算优先级下参数证据应保留: %s", req.Action.Arguments)
		}
	})

	t.Run("oversized newest transcript is truncated within budget", func(t *testing.T) {
		provider := func(context.Context) []assistant.ReviewTranscriptEntry {
			return []assistant.ReviewTranscriptEntry{
				{Role: "user", Content: "oversized-head " + token + " " + strings.Repeat("Z", 20000)},
			}
		}
		env, capture := approvalTestCapturingEnv(t, provider)
		req := runReview(t, env, capture, "tc-transcript-large")
		total := approvalTestReviewInputTotal(req)
		if total > 4096 {
			t.Fatalf("审查输入总字节=%d 超过 4096", total)
		}
		combined := approvalTestReviewCombined(req)
		if strings.Contains(combined, token) {
			t.Fatalf("超大摘录包含未脱敏哨兵密钥")
		}
		if !strings.Contains(combined, "oversized-head [REDACTED]") || !strings.Contains(combined, "ZZZZ") {
			t.Fatalf("超大最新摘录应保留开头并安全截断: %+v", req.Transcript)
		}
		if !json.Valid(req.Action.Arguments) || !strings.Contains(string(req.Action.Arguments), "create_item") {
			t.Fatalf("截断摘录不应破坏参数证据: %s", req.Action.Arguments)
		}
	})
}

// TestApprovalPayloadSizeCap 覆盖密封审批载荷 64 KiB 上限：创建阶段拒绝且不落审批；
// 管理员秘密合并后重加密超限拒绝且不改状态。
func TestApprovalPayloadSizeCap(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	bigValue := strings.Repeat("a", 40*1024)
	rawArgs, err := json.Marshal(map[string]any{
		"operation": "create_item",
		"arguments": map[string]any{"body": map[string]any{"name": bigValue}},
	})
	if err != nil {
		t.Fatalf("构造大参数失败: %v", err)
	}
	bigInv := approvalTestInv(t, env.cat, string(rawArgs))
	if _, err := env.service.Request(env.ctx(), bigInv, model.AssistantModeManual, "tc-too-big"); !errors.Is(err, assistant.ErrApprovalTooLarge) {
		t.Fatalf("超大审批载荷应返回 ErrApprovalTooLarge, got %v", err)
	}
	if len(env.approvals(t)) != 0 {
		t.Fatalf("超大载荷不得落审批行")
	}
	if len(env.events.ofType(assistant.EventTypeApprovalRequired)) != 0 {
		t.Fatalf("超大载荷不得发布审批请求事件")
	}
	// 闸门对超大载荷返回受控英文文案且不落审批。
	gate := approvalTestGate(env)
	gateRes, gerr := gate.BeforeTool(env.ctx(), approvalTestGateArgs(env, string(rawArgs), env.cat.ToolName("items"), "tc-too-big-gate"))
	if gerr != nil || gateRes == nil || gateRes.Context != nil {
		t.Fatalf("闸门超大载荷结果不符合预期: res=%+v err=%v", gateRes, gerr)
	}
	if message, ok := gateRes.CustomResult.(string); !ok || !strings.Contains(message, "too large") {
		t.Fatalf("闸门超大载荷文案不符合预期: %#v", gateRes.CustomResult)
	}
	if len(env.approvals(t)) != 0 {
		t.Fatalf("闸门超大载荷不得落审批行")
	}

	// Decide 合并秘密后重加密超限：拒绝且保持原 pending/密文不变。
	smallInv := approvalTestInv(t, env.cat, `{"operation":"update_user","arguments":{"path":{"id":5},"body":{"display_name":"New"}}}`)
	row, ch := env.startPendingApproval(t, smallInv, "tc-secret-too-big")
	originalEnc := row.ArgumentsEnc
	_, err = env.service.Decide(env.ctx(), env.adminID, row.ID, true, "", map[string]string{"password": strings.Repeat("S", 70*1024)})
	if !errors.Is(err, assistant.ErrApprovalTooLarge) {
		t.Fatalf("重加密超限应返回 ErrApprovalTooLarge, got %v", err)
	}
	still := env.approvalByID(t, row.ID)
	if still.Status != model.AssistantApprovalStatusPending || still.ArgumentsEnc != originalEnc {
		t.Fatalf("重加密超限不得改变审批状态/密文: status=%q encChanged=%v", still.Status, still.ArgumentsEnc != originalEnc)
	}
	if _, err := env.service.Decide(env.ctx(), env.adminID, row.ID, false, "release", nil); err != nil {
		t.Fatalf("拒绝释放失败: %v", err)
	}
	if res := waitApprovalResult(t, ch, 2*time.Second); !res.Result.Denied {
		t.Fatalf("释放后应拒绝: %+v", res.Result)
	}
}

// TestApprovalRunCancelObservedWhileWaiting 覆盖等待期间 RequestAssistantRunCancel：pending → cancelled、
// 单次 resolved 事件、不执行。
func TestApprovalRunCancelObservedWhileWaiting(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, func(d *assistant.ApprovalDeps) {
		d.ApprovalTimeout = func() time.Duration { return 2 * time.Minute }
	})
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"run-cancel-item"}}}`)
	row, ch := env.startPendingApproval(t, inv, "tc-run-cancel")
	runID, err := env.store.RequestAssistantRunCancel(context.Background(), env.adminID, env.sessionID)
	if err != nil || runID != env.runID {
		t.Fatalf("请求取消运行失败: runID=%q err=%v", runID, err)
	}
	res := waitApprovalResult(t, ch, 2*time.Second)
	if res.Err != nil || !res.Result.Denied || !strings.Contains(res.Result.Message, "cancelled") {
		t.Fatalf("取消观察结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
	got := env.approvalByID(t, row.ID)
	if got.Status != model.AssistantApprovalStatusCancelled || got.ArgumentsEnc != "" {
		t.Fatalf("取消后审批行不符合预期: %+v", got)
	}
	audits := env.auditRows(t)
	if len(audits) != 1 || auditOutcome(t, audits[0]) != assistant.ApprovalAuditOutcomeCancelled {
		t.Fatalf("取消台账不符合预期: %+v", audits)
	}
	if env.handler.requestCount() != 0 {
		t.Fatalf("取消不得执行工具")
	}
	resolvedCount := 0
	for _, ev := range env.events.snapshot() {
		if ev.Type == assistant.EventTypeApprovalResolved && decodeResolved(t, ev).ApprovalID == row.ID {
			resolvedCount++
		}
	}
	if resolvedCount != 1 {
		t.Fatalf("取消应只发布一次 approval_resolved, got %d", resolvedCount)
	}
}

// TestApprovalArgumentsEncryptedAtRestAndExecutable 覆盖启用主密钥后 ArgumentsEnc 为 enc:v2 密文、
// 非明文且 Consume/ExecutionInvocation 仍可解密执行。
func TestApprovalArgumentsEncryptedAtRestAndExecutable(t *testing.T) {
	if err := crypto.Configure(strings.Repeat("ab", 32), ""); err != nil {
		t.Fatalf("配置加密密钥失败: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Configure("", "") })
	env := newApprovalTestEnv(t, model.AssistantModeFullAuto, nil)
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"crypto-item-value"}}}`)
	res, err := env.service.Request(env.ctx(), inv, model.AssistantModeFullAuto, "tc-crypto")
	if err != nil || !res.Approved || res.ApprovalID == "" {
		t.Fatalf("full_auto 请求失败: %+v err=%v", res, err)
	}
	row := env.approvalByID(t, res.ApprovalID)
	if !strings.HasPrefix(row.ArgumentsEnc, crypto.CiphertextPrefixV2) {
		t.Fatalf("ArgumentsEnc 应为 enc:v2 密文, got prefix=%q", row.ArgumentsEnc[:min(10, len(row.ArgumentsEnc))])
	}
	if strings.Contains(row.ArgumentsEnc, "crypto-item-value") {
		t.Fatalf("ArgumentsEnc 不得包含明文")
	}
	execCtx := assistant.WithApprovalGrant(env.ctx(), row.ID)
	if _, err := env.service.Consume(execCtx, inv); err != nil {
		t.Fatalf("Consume 失败: %v", err)
	}
	merged, err := env.service.ExecutionInvocation(execCtx, row.ID)
	if err != nil {
		t.Fatalf("加密快照应可解密: %v", err)
	}
	if !strings.Contains(string(merged.Req.Body), "crypto-item-value") || merged.ArgsSHA256 != inv.ArgsSHA256 {
		t.Fatalf("解密重建的调用不符合预期: body=%s", merged.Req.Body)
	}
	env.service.Finish(execCtx, row.ID, true, 200)
	if final := env.approvalByID(t, row.ID); final.ArgumentsEnc != "" {
		t.Fatalf("Finish 后应清空密文")
	}
}

// TestApprovalDecideVsCancelRaceSingleResolvedOutcome 覆盖管理员 Decide 与等待方 ctx 取消竞争：
// 每次竞争恰好发布一次 approval_resolved，返回文案/outcome 与最终存储状态一致，
// 不重复发布、不出现与状态不符的“超时”文案，且只记一次对应台账。
func TestApprovalDecideVsCancelRaceSingleResolvedOutcome(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, func(d *assistant.ApprovalDeps) {
		d.ApprovalTimeout = func() time.Duration { return 2 * time.Minute }
		d.PollInterval = 5 * time.Millisecond
	})
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"race-item"}}}`)
	for i := 0; i < 8; i++ {
		ctx, cancel := context.WithCancel(env.ctx())
		toolCallID := fmt.Sprintf("tc-decide-cancel-%d", i)
		ch := startApprovalRequest(ctx, env.service, inv, model.AssistantModeManual, toolCallID)
		card := decodeApprovalCard(t, env.events.waitFor(t, assistant.EventTypeApprovalRequired, func(ev assistant.Event) bool {
			return decodeApprovalCard(t, ev).ToolCallID == toolCallID
		}, 2*time.Second))
		rowID := card.ApprovalID
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = env.service.Decide(env.ctx(), env.adminID, rowID, false, "race deny", nil)
		}()
		go func() {
			defer wg.Done()
			cancel()
		}()
		wg.Wait()
		res := waitApprovalResult(t, ch, 2*time.Second)
		if res.Err != nil || !res.Result.Denied {
			t.Fatalf("竞争结果应为受控拒绝: %+v err=%v", res.Result, res.Err)
		}
		if strings.Contains(res.Result.Message, "timed out") {
			t.Fatalf("竞争结果不应误报超时: %+v", res.Result)
		}
		final := env.approvalByID(t, rowID)
		var wantOutcome, wantAudit, wantMessagePart string
		switch final.Status {
		case model.AssistantApprovalStatusDenied:
			wantOutcome, wantAudit, wantMessagePart = assistant.ApprovalOutcomeDenied, assistant.ApprovalAuditOutcomeDenied, "administrator"
		case model.AssistantApprovalStatusCancelled:
			wantOutcome, wantAudit, wantMessagePart = assistant.ApprovalOutcomeCancelled, assistant.ApprovalAuditOutcomeCancelled, "cancelled"
		default:
			t.Fatalf("最终状态不符合预期: %+v", final)
		}
		if res.Result.Outcome != wantOutcome || !strings.Contains(res.Result.Message, wantMessagePart) {
			t.Fatalf("返回结果与最终状态不符: result=%+v final=%q", res.Result, final.Status)
		}
		resolvedCount := 0
		for _, ev := range env.events.snapshot() {
			if ev.Type != assistant.EventTypeApprovalResolved {
				continue
			}
			resolved := decodeResolved(t, ev)
			if resolved.ApprovalID != rowID {
				continue
			}
			resolvedCount++
			if resolved.Status != final.Status {
				t.Fatalf("resolved 事件状态=%q 与最终状态=%q 不符", resolved.Status, final.Status)
			}
		}
		if resolvedCount != 1 {
			t.Fatalf("每次终态迁移应只发布一次 approval_resolved, got %d (final=%s)", resolvedCount, final.Status)
		}
		auditCount := 0
		for _, audit := range env.auditRows(t) {
			if auditApprovalID(t, audit) != rowID {
				continue
			}
			auditCount++
			if auditOutcome(t, audit) != wantAudit {
				t.Fatalf("台账 outcome=%q 与最终状态不符: %+v", auditOutcome(t, audit), final)
			}
		}
		if auditCount != 1 {
			t.Fatalf("每次拒绝/取消应只写一次台账, got %d (final=%s)", auditCount, final.Status)
		}
		cancel()
	}
}
