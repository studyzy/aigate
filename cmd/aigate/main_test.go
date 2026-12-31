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

// Package main 白盒测试单二进制入口的路由装配：入口包不可被外部导入，故只能同包驱动装配函数。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/accounting"
	"github.com/tencentcloud/aigate/internal/admin"
	"github.com/tencentcloud/aigate/internal/agentgw"
	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/callback"
	"github.com/tencentcloud/aigate/internal/config"
	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/mcp"
	"github.com/tencentcloud/aigate/internal/memory"
	"github.com/tencentcloud/aigate/internal/metrics"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/proxy"
	"github.com/tencentcloud/aigate/internal/requestlog"
	"github.com/tencentcloud/aigate/internal/testdb"
	"github.com/tencentcloud/aigate/internal/userapi"
)

// newDeploymentMux 复刻 run() 的装配顺序：先注册数据面，再装配 MCP 与管理面，
// 最后挂上根路径兜底；返回真实 mux 供 httptest 逐路径断言。
func newDeploymentMux(t *testing.T) *http.ServeMux {
	t.Helper()

	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "deploy.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	src := billing.NewStoreSource(store)
	mux := http.NewServeMux()
	biller := billing.NewEngine(src, time.UTC)
	usage := accounting.NewRecorder(store, biller)
	worker := accounting.NewWorker(store)
	worker.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		worker.Stop(ctx)
	})
	proxyHandler := proxy.NewHandler(store, usage, 429)
	proxyHandler.SetQuotaCostEstimator(biller)
	proxyHandler.SetQuotaFailOpen(false)
	proxyHandler.Register(mux)
	batchAliases := http.NewServeMux()
	proxyHandler.RegisterBatchProviderAliases(batchAliases)
	mux.Handle("GET /metrics", metricsHandler(store, true, metrics.NewCollector()))

	agw := agentgw.NewGateway(store)
	cfg := &config.Config{MCPCallRetentionDays: 30, AgentCallRetentionDays: 30}
	gw, err := registerMCPGateway(context.Background(), mux, store, src, nil, cfg, nil, nil, agw, nil)
	if err != nil {
		t.Fatalf("registerMCPGateway: %v", err)
	}
	// 管理面路由由 run() 在助手 Runtime 就绪后统一注册；此处不装配助手服务。
	admin.Register(mux, store, src, nil, gw, nil, agw, nil, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := gw.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := agw.Stop(ctx); err != nil {
			t.Errorf("Stop: %v", err)
		}
	})

	// 与 run() 一致：供应商前缀别名经根兜底按 pattern 分发，未匹配路径保持 404。
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := batchAliases.Handler(r); pattern != "" {
			batchAliases.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})
	return mux
}

// TestDeploymentAccountingWorkerLifecycle 钉死 main 的用量投影装配：worker 启动后处理到期
// outbox；停机时 Stop 在预算内返回且可重复调用；Stop 后后台循环已退出（不再处理新任务）。
func TestDeploymentAccountingWorkerLifecycle(t *testing.T) {
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "worker-lifecycle.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// 与 run() 一致：同一个 billing engine 传给同步记账器与配额估算器。
	biller := billing.NewEngine(billing.NewStoreSource(store), time.UTC)
	_ = accounting.NewRecorder(store, biller)

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	insertDueOutbox := func(id string) {
		t.Helper()
		entry := model.LLMUsageLog{
			UsageID:      &id,
			UserID:       7,
			Endpoint:     "/v1/chat/completions",
			PromptTokens: 1,
			TotalTokens:  1,
			StatusCode:   200,
			CreatedAt:    now,
		}
		payload, err := json.Marshal(&entry)
		if err != nil {
			t.Fatalf("marshal outbox payload: %v", err)
		}
		if _, err := store.InsertUsageLogIdempotent(ctx, &entry); err != nil {
			t.Fatalf("insert usage ledger: %v", err)
		}
		row := &model.UsageOutbox{
			UsageID:       id,
			Status:        model.UsageOutboxPending,
			NextAttemptAt: now.Add(-time.Minute),
			Payload:       string(payload),
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if err := store.InsertUsageOutbox(ctx, row); err != nil {
			t.Fatalf("insert usage outbox: %v", err)
		}
	}
	outboxStatus := func(id string) string {
		t.Helper()
		var row model.UsageOutbox
		if err := store.UnscopedDB().Where("usage_id = ?", id).First(&row).Error; err != nil {
			t.Fatalf("read outbox %q: %v", id, err)
		}
		return row.Status
	}

	firstID := strings.Repeat("d", 64)
	insertDueOutbox(firstID)
	worker := accounting.NewWorker(store)
	worker.Start()
	deadline := time.Now().Add(5 * time.Second)
	for outboxStatus(firstID) != model.UsageOutboxDone {
		if time.Now().After(deadline) {
			t.Fatalf("worker did not process due outbox in time")
		}
		time.Sleep(10 * time.Millisecond)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	worker.Stop(stopCtx)
	if stopCtx.Err() != nil {
		t.Fatalf("worker.Stop did not return within shutdown budget: %v", stopCtx.Err())
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("worker.Stop took %v, want prompt return", elapsed)
	}

	// Stop 之后后台循环不再处理新任务。
	secondID := strings.Repeat("e", 64)
	insertDueOutbox(secondID)
	time.Sleep(1200 * time.Millisecond)
	if got := outboxStatus(secondID); got != model.UsageOutboxPending {
		t.Fatalf("outbox processed after Stop: status = %s", got)
	}

	// 停机序列与 defer 可能重复调用 Stop：第二次必须立即返回。
	againCtx, cancelAgain := context.WithTimeout(context.Background(), time.Second)
	defer cancelAgain()
	start = time.Now()
	worker.Stop(againCtx)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("second Stop took %v, want immediate return", elapsed)
	}
}

// deploymentRequest 走真实 mux 发一次请求（不经网络，仅用 httptest 录制响应）。
func deploymentRequest(t *testing.T, mux *http.ServeMux, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

// TestVersionHandlerReportsRequestLogFeature 钉死 /version 的 features.request_logs：
// 未装配 reader（请求日志路由不注册）为 false，装配后为 true；既有构建信息字段保持不变。
func TestVersionHandlerReportsRequestLogFeature(t *testing.T) {
	reader, err := requestlog.Open(context.Background(), "none", nil)
	if err != nil {
		t.Fatalf("open none request log: %v", err)
	}
	cases := []struct {
		name   string
		reader requestlog.Reader
		want   bool
	}{
		{name: "disabled", reader: nil, want: false},
		{name: "enabled", reader: reader, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			versionHandler(tc.reader).ServeHTTP(rec, httptest.NewRequest("GET", "/version", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
			}
			var body struct {
				Version  string          `json:"version"`
				Commit   string          `json:"commit"`
				Features json.RawMessage `json:"features"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode response: %v; body: %s", err, rec.Body.String())
			}
			if body.Version == "" || body.Commit == "" {
				t.Fatalf("build info fields missing: %s", rec.Body.String())
			}
			var features map[string]bool
			if err := json.Unmarshal(body.Features, &features); err != nil {
				t.Fatalf("decode features: %v; body: %s", err, rec.Body.String())
			}
			if got, ok := features["request_logs"]; !ok || got != tc.want {
				t.Fatalf("features.request_logs = %v (present=%t), want %t; body: %s", got, ok, tc.want, rec.Body.String())
			}
		})
	}
}

// newMetricsStore 建临时库并写入一个启用的管理员，返回其明文 token 供 Bearer 鉴权断言。
func newMetricsStore(t *testing.T) (*model.Store, string) {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "metrics.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	plain, hash, _, err := model.GenerateToken(model.TokenPrefixAccess)
	if err != nil {
		t.Fatalf("generate admin token: %v", err)
	}
	if err := store.CreateUser(context.Background(), &model.User{
		Username: "root", Role: model.RoleAdmin, Enabled: true,
		APITokenHash: hash,
	}); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	return store, plain
}

// TestMetricsHandlerRequiresAdmin 钉死 /metrics 默认需 admin token，显式 public 才免鉴权。
func TestMetricsHandlerRequiresAdmin(t *testing.T) {
	store, token := newMetricsStore(t)
	c := metrics.NewCollector()

	cases := []struct {
		name          string
		public        bool
		authorization string
		wantStatus    int
	}{
		{name: "default rejects anonymous", public: false, wantStatus: http.StatusUnauthorized},
		{
			name: "default allows admin", public: false,
			authorization: "Bearer " + token, wantStatus: http.StatusOK,
		},
		{name: "public allows anonymous", public: true, wantStatus: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			if tc.authorization != "" {
				req.Header.Set("Authorization", tc.authorization)
			}
			rec := httptest.NewRecorder()
			metricsHandler(store, tc.public, c).ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantStatus != http.StatusOK {
				return
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
				t.Errorf("Content-Type = %q, want Prometheus text format", ct)
			}
			if !strings.Contains(rec.Body.String(), "# HELP aigate_requests_total ") {
				t.Errorf("body 缺少 aigate_requests_total 帮助行: %s", rec.Body.String())
			}
		})
	}
}

// TestDeploymentRegistersMetricsRoute 核对 run() 的装配顺序里 /metrics 与数据面、管理面共存。
func TestDeploymentRegistersMetricsRoute(t *testing.T) {
	mux := newDeploymentMux(t)

	rec := deploymentRequest(t, mux, "GET", "/metrics")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "# HELP aigate_requests_total ") {
		t.Errorf("GET /metrics body 缺少 aigate_requests_total 帮助行")
	}
}

// TestDeploymentBatchProviderAliases 核对供应商前缀的批处理别名经独立 mux 分发后仍可达，
// 且 /admin/ 等更具体的根 mux pattern 不会被首段通配别名抢走。
func TestDeploymentBatchProviderAliases(t *testing.T) {
	mux := newDeploymentMux(t)

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/mock-provider/v1/batches"},
		{http.MethodGet, "/mock-provider/v1/batches"},
		{http.MethodGet, "/mock-provider/v1/batches/batch_1"},
		{http.MethodPost, "/mock-provider/v1/batches/batch_1/cancel"},
	} {
		rec := deploymentRequest(t, mux, tc.method, tc.path)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "missing API key") {
			t.Errorf("%s %s = %d body=%s, want 数据面鉴权 401", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	// /admin/v1/batches 也形如首段通配别名，但根 mux 的 /admin/ 更具体，必须归管理面。
	rec := deploymentRequest(t, mux, http.MethodPost, "/admin/v1/batches")
	if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "missing API key") {
		t.Errorf("POST /admin/v1/batches = %d body=%s, want 管理面鉴权", rec.Code, rec.Body.String())
	}
}

// TestDeploymentRegistersMCPRoutes 核对 MCP 路由始终挂上，且 /mcp/enabled 只回布尔开关。
func TestDeploymentRegistersMCPRoutes(t *testing.T) {
	mux := newDeploymentMux(t)

	rec := deploymentRequest(t, mux, "GET", "/mcp/enabled")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /mcp/enabled = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /mcp/enabled: %v", err)
	}
	if len(body) != 1 || body["enabled"] != true {
		t.Errorf("GET /mcp/enabled body = %s, want only {\"enabled\":true}", rec.Body.String())
	}

	// 路由已注册：无凭据打到 MCP handler 走 401，而不是 404。
	rec = deploymentRequest(t, mux, "POST", "/mcp")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("POST /mcp = %d, want 401; body=%s", rec.Code, rec.Body.String())
	}
}

// TestAssistantRestrictedToolMuxWiring 断言受限工具 mux 复用真实 admin.Register/userapi.Register
// 时鉴权仍生效（未登录 401），且非目录路径（/admin/assistant/*、/v1）被拒绝为 404。
func TestAssistantRestrictedToolMuxWiring(t *testing.T) {
	store, adminToken := newMetricsStore(t)
	catalog, err := assistant.DefaultCatalog()
	if err != nil {
		t.Fatalf("assistant.DefaultCatalog: %v", err)
	}
	restrictedAdminMux := http.NewServeMux()
	admin.Register(restrictedAdminMux, store, billing.NewStoreSource(store), nil, nil, nil, nil, nil, nil)
	restrictedUserMux := http.NewServeMux()
	userapi.Register(restrictedUserMux, store, nil)
	tool := assistant.NewRestrictedMux(catalog, restrictedAdminMux, restrictedUserMux)

	// 目录中的管理面操作经受限 mux 仍走 RequireAdmin。
	rec := httptest.NewRecorder()
	tool.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/provider-models", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous catalog route = %d, want 401; body=%s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/admin/provider-models", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	rec = httptest.NewRecorder()
	tool.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated catalog route = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	// 助手路由、数据面与排除项即使带管理员凭据也不可经受限 mux 到达。
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/admin/assistant/config"},
		{http.MethodPost, "/admin/assistant/sessions"},
		{http.MethodPost, "/v1/chat/completions"},
		{http.MethodPost, "/admin/import"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		rec := httptest.NewRecorder()
		tool.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("restricted mux %s %s = %d, want 404; body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

// TestGuardrailKindsWired 钉死生产装配：四类内置护栏必须经 main 的空导入注册，
// 否则 /admin/guardrails/kinds 缺项、快照加载时 Open 返回 unknown kind。
func TestGuardrailKindsWired(t *testing.T) {
	for _, name := range []string{"keyword", "llm_judge", "decision_model", "http"} {
		k, err := guardrail.Open(name, &guardrail.Deps{})
		if err != nil {
			t.Errorf("Open(%q) = %v, want registered kind", name, err)
			continue
		}
		if k.Name() != name {
			t.Errorf("Open(%q).Name() = %q", name, k.Name())
		}
	}
}

// mainLoggingProbe 记录 logging_only 异步扫描实际跑过的次数。
type mainLoggingProbe struct{ calls atomic.Int64 }

func (*mainLoggingProbe) Name() string                   { return "main-test-logging-probe" }
func (*mainLoggingProbe) Validate(json.RawMessage) error { return nil }
func (*mainLoggingProbe) SupportsMask() bool             { return false }
func (p *mainLoggingProbe) Evaluate(context.Context, *guardrail.EvalInput, json.RawMessage) (*guardrail.Verdict, error) {
	p.calls.Add(1)
	return &guardrail.Verdict{Action: guardrail.ActionAllow}, nil
}

// TestStopGuardrailDrainsLoggingDispatcher 证明停机序列会先排空 logging_only 队列，
// 尾部审计不会因为只调用 eng.Stop 而静默丢失。
func TestStopGuardrailDrainsLoggingDispatcher(t *testing.T) {
	ctx := context.Background()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "shutdown.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	probe := &mainLoggingProbe{}
	guardrail.Register(probe.Name(), func(*guardrail.Deps) guardrail.Kind { return probe })
	g := &model.Guardrail{
		Name: "shutdown-probe", Kind: probe.Name(), Enabled: true,
		EventHooks: `["logging_only"]`, Action: "block", FailureMode: "fail_closed",
		StreamMode: "observe", TimeoutMS: 5000, Config: `{}`,
	}
	if err := store.CreateGuardrail(ctx, g); err != nil {
		t.Fatalf("create guardrail: %v", err)
	}
	if err := store.ReplaceGuardrailBindings(ctx, g.ID, []model.GuardrailBinding{
		{Scope: model.GuardrailScopeSite, Enabled: true},
	}); err != nil {
		t.Fatalf("bind guardrail: %v", err)
	}
	eng := guardrail.NewEngine(store)
	if err := eng.Reload(ctx); err != nil {
		t.Fatalf("reload engine: %v", err)
	}

	d := eng.LoggingDispatcher()
	const jobs = 3
	for i := 0; i < jobs; i++ {
		d.SubmitRequest(guardrail.RequestSnapshot{Texts: []string{"tail-audit"}},
			guardrail.Meta{RequestID: "req-shutdown", Route: "chat.completions"})
	}
	stopGuardrail(ctx, eng)

	if got := probe.calls.Load(); got != jobs {
		t.Errorf("logging_only scans = %d, want %d (dispatcher must be drained)", got, jobs)
	}
	if got := d.Dropped(); got != 0 {
		t.Errorf("dropped = %d, want 0 (no tail audit may be lost)", got)
	}
	// Stop 关过队列：之后的投递只增丢弃计数，不 panic、不阻塞。
	d.SubmitResponse(guardrail.ResponseSnapshot{Texts: []string{"late"}}, guardrail.Meta{})
	if got := d.Dropped(); got != 1 {
		t.Errorf("dropped after Stop = %d, want 1 (queue must be closed)", got)
	}
}

// startupSpecFixture 在受信 root 内写一份最小可解析的 OpenAPI 3 文档，返回其绝对路径。
func startupSpecFixture(t *testing.T, root string) string {
	t.Helper()
	const spec = "openapi: 3.0.3\ninfo:\n  title: startup\n  version: '1.0'\n" +
		"paths:\n  /ping:\n    get:\n      operationId: ping\n      tags: [startup]\n"
	p := filepath.Join(root, "ping.yaml")
	if err := os.WriteFile(p, []byte(spec), 0o600); err != nil {
		t.Fatalf("写规格文件失败: %v", err)
	}
	return p
}

// startupManifestFixture 写一份磁盘清单；enabled 省略即 false，故夹具显式写 enabled: true。
func startupManifestFixture(t *testing.T, dir, specPath string, extraSources string) string {
	t.Helper()
	data := fmt.Sprintf("sources:\n  - name: startup_probe\n    spec_path: %s\n"+
		"    base_url: https://api.example.test\n    auth_mode: none\n    enabled: true\n", specPath) + extraSources
	p := filepath.Join(dir, "manifest.yaml")
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatalf("写清单文件失败: %v", err)
	}
	return p
}

// registerStartupMCPGateway 用真实 SQLite 装配 registerMCPGateway，返回 Store 与 Gateway 供断言。
func registerStartupMCPGateway(t *testing.T, cfg *config.Config, prepare ...func(*model.Store)) (*model.Store, *mcp.Gateway) {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "startup.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, fn := range prepare {
		fn(store)
	}
	gw, err := registerMCPGateway(context.Background(), http.NewServeMux(), store,
		billing.NewStoreSource(store), nil, cfg, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("registerMCPGateway: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := gw.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return store, gw
}

func startupServerByName(t *testing.T, store *model.Store, name string) *model.MCPServer {
	t.Helper()
	rows, err := store.ListMCPServers(context.Background(), false)
	if err != nil {
		t.Fatalf("ListMCPServers: %v", err)
	}
	for i := range rows {
		if rows[i].Name == name {
			return &rows[i]
		}
	}
	return nil
}

// TestStartupMCPManifestSync：启动装配点在 ReloadRegistry 之后、Register 之前
// 装配进程级来源策略并同步清单，enabled: true 的条目落库为 source=manifest。
func TestStartupMCPManifestSync(t *testing.T) {
	root := t.TempDir()
	spec := startupSpecFixture(t, root)
	manifest := startupManifestFixture(t, t.TempDir(), spec, "")
	cfg := &config.Config{
		MCPCallRetentionDays: 30,
		MCPOpenAPIManifest:   manifest,
		MCPOpenAPISpecRoot:   root,
	}
	store, gw := registerStartupMCPGateway(t, cfg)
	source := gw.SpecSource()
	if source == nil || source.SpecRoot != root || source.AllowPrivateUpstreams {
		t.Fatalf("SpecSource 未按配置装配: %+v", source)
	}
	row := startupServerByName(t, store, "startup_probe")
	if row == nil {
		t.Fatal("清单条目未同步落库")
	}
	if row.Source != "manifest" || !row.Enabled || row.SpecPath != spec ||
		row.BaseURL != "https://api.example.test" || row.Transport != "openapi" {
		t.Fatalf("同步行字段不符: %+v", row)
	}
	if gw.SpecSnapshot(row.ID) == nil {
		t.Fatal("启动同步未装入 spec 快照")
	}
}

// captureStartupManifestLogs 把默认 slog logger 换成写入内存缓冲区的 JSON handler，用例结束后恢复。
func captureStartupManifestLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// startupManifestRecords 解析结构化日志行，便于按 msg/level/reason 逐字段断言。
func startupManifestRecords(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("解析日志行失败: %v; line: %s", err, line)
		}
		records = append(records, rec)
	}
	return records
}

// startupManifestRecord 返回首条 level/msg 匹配的日志；reason 非空时还须匹配该结构化字段。
func startupManifestRecord(records []map[string]any, level, msg, reason string) map[string]any {
	for _, rec := range records {
		if rec["level"] == level && rec["msg"] == msg && (reason == "" || rec["reason"] == reason) {
			return rec
		}
	}
	return nil
}

// TestStartupMCPManifestSpecSourceAllowPrivateUpstreams：cfg.AllowPrivateUpstreams=true 时
// 启动装配点把私网放行开关注入 SpecSource；默认严格模式保持 false。
func TestStartupMCPManifestSpecSourceAllowPrivateUpstreams(t *testing.T) {
	for _, tc := range []struct {
		name  string
		allow bool
	}{
		{"strict default", false},
		{"allow private upstreams", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			gw := mcp.NewGateway(nil)
			syncStartupMCPManifest(context.Background(), gw, &config.Config{
				MCPOpenAPISpecRoot:    root,
				AllowPrivateUpstreams: tc.allow,
			})
			source := gw.SpecSource()
			if source == nil || source.SpecRoot != root || source.AllowPrivateUpstreams != tc.allow {
				t.Fatalf("SpecSource 未按配置装配: %+v; want root=%q allow=%v", source, root, tc.allow)
			}
		})
	}
}

// TestStartupMCPManifestWarningReasons 钉死四类结构化告警的 reason 字面量，
// fatal 错误不得再打 "sync finished"，成功收尾用 declared 表示清单条目数。
func TestStartupMCPManifestWarningReasons(t *testing.T) {
	root := t.TempDir()
	spec := startupSpecFixture(t, root)
	badEntry := fmt.Sprintf("  - name: startup_bad\n    spec_path: %s\n"+
		"    base_url: https://api.example.test\n    auth_mode: none\n    enabled: true\n",
		filepath.Join(root, "missing.yaml"))

	cases := []struct {
		name         string
		manifest     func(t *testing.T) string
		withStore    bool
		wantMsg      string
		wantReason   string
		wantFinished bool
		wantDeclared float64
	}{
		{
			name: "manifest_read",
			manifest: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "missing.yaml")
			},
			wantMsg:    "startup OpenAPI manifest is unreadable",
			wantReason: "manifest_read",
		},
		{
			name: "manifest_parse",
			manifest: func(t *testing.T) string {
				p := filepath.Join(t.TempDir(), "manifest.yaml")
				if err := os.WriteFile(p, []byte("sources: ["), 0o600); err != nil {
					t.Fatalf("写清单文件失败: %v", err)
				}
				return p
			},
			wantMsg:    "startup OpenAPI manifest is invalid",
			wantReason: "manifest_parse",
		},
		{
			name: "sync_failed",
			manifest: func(t *testing.T) string {
				return startupManifestFixture(t, t.TempDir(), spec, "")
			},
			wantMsg:    "startup OpenAPI manifest sync failed",
			wantReason: "sync_failed",
		},
		{
			name: "source_skipped",
			manifest: func(t *testing.T) string {
				return startupManifestFixture(t, t.TempDir(), spec, badEntry)
			},
			withStore:    true,
			wantMsg:      "startup OpenAPI manifest source skipped",
			wantReason:   "source_skipped",
			wantFinished: true,
			wantDeclared: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureStartupManifestLogs(t)
			cfg := &config.Config{
				MCPCallRetentionDays: 30,
				MCPOpenAPIManifest:   tc.manifest(t),
				MCPOpenAPISpecRoot:   root,
			}
			if tc.withStore {
				registerStartupMCPGateway(t, cfg)
			} else {
				// 无 store 的网关让 SyncManifest 立即返回 fatal error，只用于钉死 sync_failed 分支。
				syncStartupMCPManifest(context.Background(), mcp.NewGateway(nil), cfg)
			}
			records := startupManifestRecords(t, buf)
			if startupManifestRecord(records, "WARN", tc.wantMsg, tc.wantReason) == nil {
				t.Fatalf("缺少 reason=%q 的结构化告警 %q; 日志: %s", tc.wantReason, tc.wantMsg, buf.String())
			}
			finished := startupManifestRecord(records, "INFO", "startup OpenAPI manifest sync finished", "")
			if got := finished != nil; got != tc.wantFinished {
				t.Fatalf("sync finished 日志存在 = %v, want %v; 日志: %s", got, tc.wantFinished, buf.String())
			}
			if finished != nil {
				if finished["declared"] != tc.wantDeclared {
					t.Errorf("declared = %v, want %v", finished["declared"], tc.wantDeclared)
				}
				if _, ok := finished["sources"]; ok {
					t.Error("清单条目数不应再打成 sources，避免与同步结果计数混淆")
				}
			}
		})
	}
}

// TestStartupMCPManifestFailuresDoNotBlock：清单不可读/不可解析与单条 spec 失败
// 都不得阻断启动，且不跳过同一清单里的其它良好条目。
func TestStartupMCPManifestFailuresDoNotBlock(t *testing.T) {
	root := t.TempDir()
	spec := startupSpecFixture(t, root)
	badEntry := fmt.Sprintf("  - name: startup_bad\n    spec_path: %s\n"+
		"    base_url: https://api.example.test\n    auth_mode: none\n    enabled: true\n",
		filepath.Join(root, "missing.yaml"))

	cases := []struct {
		name     string
		manifest func(t *testing.T) string
		wantGood bool
	}{
		{
			name: "missing manifest",
			manifest: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "missing.yaml")
			},
		},
		{
			name: "malformed manifest",
			manifest: func(t *testing.T) string {
				p := filepath.Join(t.TempDir(), "manifest.yaml")
				if err := os.WriteFile(p, []byte("sources: ["), 0o600); err != nil {
					t.Fatalf("写清单文件失败: %v", err)
				}
				return p
			},
		},
		{
			name: "manifest without sources",
			manifest: func(t *testing.T) string {
				p := filepath.Join(t.TempDir(), "manifest.yaml")
				if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
					t.Fatalf("写清单文件失败: %v", err)
				}
				return p
			},
		},
		{
			name: "single spec failure continues",
			manifest: func(t *testing.T) string {
				return startupManifestFixture(t, t.TempDir(), spec, badEntry)
			},
			wantGood: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				MCPCallRetentionDays: 30,
				MCPOpenAPIManifest:   tc.manifest(t),
				MCPOpenAPISpecRoot:   root,
			}
			store, gw := registerStartupMCPGateway(t, cfg)
			if gw.SpecSource() == nil || gw.SpecSource().SpecRoot != root {
				t.Fatal("失败路径仍须装配 SpecSource")
			}
			if got := startupServerByName(t, store, "startup_probe") != nil; got != tc.wantGood {
				t.Fatalf("良好条目落库 = %v, want %v", got, tc.wantGood)
			}
			if startupServerByName(t, store, "startup_bad") != nil {
				t.Fatal("spec 不可读的条目不应落库")
			}
		})
	}
}

// TestStartupMCPMalformedManifestKeepsGrants：畸形/缺 sources 清单只记 Warn 并跳过同步，
// 不得删光 manifest 行授权或停用已有行；显式 sources: [] 才是有意识清空。
func TestStartupMCPMalformedManifestKeepsGrants(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		wantGrants int
		wantEnable bool
	}{
		{"empty object", "{}", 1, true},
		{"yaml scalar", "foo: bar", 1, true},
		{"null sources", "sources: null\n", 1, true},
		{"explicit empty sources", "sources: []\n", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			spec := startupSpecFixture(t, root)
			manifest := filepath.Join(t.TempDir(), "manifest.yaml")
			if err := os.WriteFile(manifest, []byte(tc.body), 0o600); err != nil {
				t.Fatalf("写清单文件失败: %v", err)
			}
			cfg := &config.Config{
				MCPCallRetentionDays: 30,
				MCPOpenAPIManifest:   manifest,
				MCPOpenAPISpecRoot:   root,
			}
			prepare := func(store *model.Store) {
				if _, err := store.UpsertManifestMCPServer(context.Background(), model.ManifestMCPServer{
					Name: "startup_probe", SpecPath: spec, BaseURL: "https://api.example.test",
					AuthMode: "none", Enabled: true,
				}); err != nil {
					t.Fatalf("预置清单行失败: %v", err)
				}
				row := startupServerByName(t, store, "startup_probe")
				if row == nil {
					t.Fatal("预置清单行未找到")
				}
				if err := store.ReplaceKeyMCPServers(context.Background(), 31,
					[]model.APIKeyMCPServer{{MCPServerID: row.ID, AllowedTools: "[]"}}); err != nil {
					t.Fatalf("预置授权行失败: %v", err)
				}
			}
			store, _ := registerStartupMCPGateway(t, cfg, prepare)
			grants, err := store.ListKeyMCPServers(context.Background(), 31)
			if err != nil || len(grants) != tc.wantGrants {
				t.Fatalf("授权行数 = %d, want %d (err=%v)", len(grants), tc.wantGrants, err)
			}
			row := startupServerByName(t, store, "startup_probe")
			if row == nil || row.Enabled != tc.wantEnable {
				t.Fatalf("清单行启停状态 = %+v, want enabled=%v", row, tc.wantEnable)
			}
		})
	}
}

// mainSinkProbe 记录 Fanout 转发到的事件。
type mainSinkProbe struct {
	events []callback.Event
}

func (p *mainSinkProbe) Submit(e callback.Event) { p.events = append(p.events, e) }

// TestCombineCallbackSinks：空列表不挂中间件（nil）；单个 sink 直传；两个 sink 经 Fanout 都收到；
// 用于覆盖 -callback=none / -memory=core extract=false 等装配组合。
func TestCombineCallbackSinks(t *testing.T) {
	if got := combineCallbackSinks(); got != nil {
		t.Errorf("空列表应返回 nil，实得 %#v", got)
	}
	if got := combineCallbackSinks(nil, nil); got != nil {
		t.Errorf("全 nil 列表应返回 nil，实得 %#v", got)
	}

	single := &mainSinkProbe{}
	if got := combineCallbackSinks(nil, single); got != single {
		t.Error("单个 sink 应直传（不做多余包装）")
	}
	got := combineCallbackSinks(single)
	got.Submit(callback.Event{ID: "single"})
	if len(single.events) != 1 || single.events[0].ID != "single" {
		t.Errorf("单个 sink 事件 = %+v", single.events)
	}

	callbackProbe := &mainSinkProbe{}
	memoryProbe := &mainSinkProbe{}
	fanout := combineCallbackSinks(callbackProbe, memoryProbe)
	fanout.Submit(callback.Event{ID: "both"})
	if len(callbackProbe.events) != 1 || callbackProbe.events[0].ID != "both" {
		t.Errorf("callback sink 事件 = %+v", callbackProbe.events)
	}
	if len(memoryProbe.events) != 1 || memoryProbe.events[0].ID != "both" {
		t.Errorf("memory sink 事件 = %+v", memoryProbe.events)
	}
}

// TestLoadMemoryConfig：-memory=none 不读取/解析记忆配置；core 模式拒绝空 endpoint 与非法配置，
// 合法配置返回解析结果（含 extract=false）。
func TestLoadMemoryConfig(t *testing.T) {
	cfg, err := loadMemoryConfig(&config.Config{Memory: "none", MemoryConfig: "not-json", MemoryConfigFile: "/missing"})
	if err != nil {
		t.Fatalf("none 模式不应读取记忆配置：%v", err)
	}
	if cfg.Endpoint != "" || cfg.ServiceID != "" {
		t.Errorf("none 模式应返回零值配置，实得 %+v", cfg)
	}

	if _, err := loadMemoryConfig(&config.Config{Memory: "core"}); err == nil ||
		!strings.Contains(err.Error(), "memory endpoint is required") {
		t.Fatalf("core 模式缺 endpoint 应拒绝启动，实得 %v", err)
	}

	if _, err := loadMemoryConfig(&config.Config{Memory: "core", MemoryConfig: `{"endpoint":"https://core.example.com","bogus":1}`}); err == nil {
		t.Fatal("core 模式非法配置应拒绝启动")
	}

	cfg, err = loadMemoryConfig(&config.Config{
		Memory:       "core",
		MemoryConfig: `{"endpoint":"https://core.example.com","extract":false}`,
	})
	if err != nil {
		t.Fatalf("loadMemoryConfig 合法配置错误：%v", err)
	}
	if cfg.Endpoint != "https://core.example.com" || cfg.ServiceID != "aigate" || cfg.Extract {
		t.Errorf("解析结果不符合预期：%+v", cfg)
	}
}

// TestMemoryProvisionerEnabled：仅 -memory=core 且显式开启 auto_provision 时才构造/启动开通器；
// auto_provision=false 时不得启动后台开通（避免 Core meta 请求与 pending 占位行）。
func TestMemoryProvisionerEnabled(t *testing.T) {
	if memoryProvisionerEnabled(&config.Config{Memory: "core"}, memory.Config{AutoProvision: false}) {
		t.Error("auto_provision=false 不应启用开通器")
	}
	if memoryProvisionerEnabled(&config.Config{Memory: "none"}, memory.Config{AutoProvision: true}) {
		t.Error("memory=none 不应启用开通器")
	}
	if !memoryProvisionerEnabled(&config.Config{Memory: "core"}, memory.Config{AutoProvision: true}) {
		t.Error("memory=core 且 auto_provision=true 应启用开通器")
	}
	if memoryProvisionerEnabled(nil, memory.Config{AutoProvision: true}) {
		t.Error("nil 配置不应启用开通器")
	}
}

// TestExtractDisabledNoMemoryMiddleware：-memory=core 且 extract=false 时不构造 Memory 写侧
// Dispatcher（内存中间件 sink 列表为空），与 callback=none 组合后不挂载 callback.Middleware。
func TestExtractDisabledNoMemoryMiddleware(t *testing.T) {
	if memoryWriteEnabled(&config.Config{Memory: "core"}, memory.Config{Extract: false}) {
		t.Error("extract=false 不应启用 Memory 写侧")
	}
	if memoryWriteEnabled(&config.Config{Memory: "none"}, memory.Config{Extract: true}) {
		t.Error("memory=none 不应启用 Memory 写侧")
	}
	if !memoryWriteEnabled(&config.Config{Memory: "core"}, memory.Config{Extract: true}) {
		t.Error("memory=core 且 extract=true 应启用 Memory 写侧")
	}
	// callback=none 且无 Memory 写侧 sink：组合结果应为 nil（主流程据此不挂中间件）。
	if sink := combineCallbackSinks(nil, nil); sink != nil {
		t.Errorf("空 sink 列表应不挂中间件，实得 %#v", sink)
	}
}
