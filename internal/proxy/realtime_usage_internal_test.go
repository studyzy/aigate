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

// 本文件是实时会话记账的白盒用例：需要直接构造 quotaState/rateLimitState/realtimeSession，
// 观察限流结算、心跳停止与预占结算/退回状态；落库口径一律以真实 llm_usage_logs 行断言。

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/tencentcloud/aigate/internal/accounting"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/quota"
	"github.com/tencentcloud/aigate/internal/ratelimit"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// rtUsageFixture 是记账用例的最小夹具：隔离库 + 真实上游行/密钥 + 注入的记账入口。
type rtUsageFixture struct {
	store    *model.Store
	handler  *Handler
	key      *model.APIKey
	resolved *model.Resolved
	start    time.Time
}

func newRTUsageFixture(t *testing.T, rec UsageRecorder) *rtUsageFixture {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "rt-usage.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	owner := &model.User{Username: "rt-tester"}
	if err := store.CreateUser(context.Background(), owner); err != nil {
		t.Fatalf("create user: %v", err)
	}
	_, hash, prefix, err := model.GenerateToken(model.TokenPrefixKey)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	key := &model.APIKey{
		Name: "rt-key", UserID: owner.ID, ProxyTokenHash: hash,
		ProxyTokenPrefix: prefix, Enabled: true,
	}
	if err := store.CreateAPIKeyWithServiceModels(context.Background(), key, nil); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	pm := &model.AIModel{
		Provider: "rt-provider", ModelID: "rt-voice", ModelName: "rt-voice",
		Protocols: []string{model.ModelTypeOpenAI}, Enabled: true, QuotaDay: -1,
	}
	if err := store.CreateProviderModel(context.Background(), pm); err != nil {
		t.Fatalf("create provider model: %v", err)
	}
	return &rtUsageFixture{
		store:   store,
		handler: &Handler{store: store, usage: rec, quotaExceededStatus: http.StatusTooManyRequests},
		key:     key,
		resolved: &model.Resolved{
			ProviderModelID: pm.ID, ModelID: pm.ModelID,
			ServiceModelName: pm.ModelName, Provider: pm.Provider,
		},
		start: time.Now().Add(-120 * time.Millisecond).UTC(),
	}
}

// rtUsageSession 构造一条已累计上游用量的实时会话；ctx 由用例指定（可已取消）。
func (f *rtUsageFixture) rtUsageSession(ctx context.Context, endpoint string, qs *quotaState, st *rateLimitState) *realtimeSession {
	acc := provider.NewRealtimeUsageAccumulator(provider.RealtimeUsageCumulative)
	acc.ObserveOpenAI([]byte(`{"type":"response.done","response":{"usage":{` +
		`"input_tokens":20,"output_tokens":10,"total_tokens":30,` +
		`"input_token_details":{"cached_tokens":5}}}}`))
	return &realtimeSession{
		ID:       "rt-session-1",
		Key:      f.key,
		Resolved: f.resolved,
		Ingress:  KindRealtime,
		Endpoint: endpoint,
		Start:    f.start,
		UsageID:  newSingleTurnKey(),
		Ctx:      ctx,
		Quota:    qs,
		Rate:     st,
		Usage:    acc,
	}
}

// rtUsageRecorder 是可注入的记账入口：记录调用、入参与 Record 拿到的 ctx 状态。
type rtUsageRecorder struct {
	mu           sync.Mutex
	err          error
	calls        int
	entries      []model.LLMUsageLog
	reservations [][]*quota.Reservation
	ctxErrors    []error
	deadlines    []time.Duration
}

func (r *rtUsageRecorder) Record(ctx context.Context, entry *model.LLMUsageLog, reservations []*quota.Reservation) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.entries = append(r.entries, *entry)
	r.reservations = append(r.reservations, reservations)
	r.ctxErrors = append(r.ctxErrors, ctx.Err())
	if dl, ok := ctx.Deadline(); ok {
		r.deadlines = append(r.deadlines, time.Until(dl))
	} else {
		r.deadlines = append(r.deadlines, 0)
	}
	return r.err
}

func (r *rtUsageRecorder) snapshot() (int, []model.LLMUsageLog, [][]*quota.Reservation, []error, []time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, append([]model.LLMUsageLog(nil), r.entries...),
		append([][]*quota.Reservation(nil), r.reservations...),
		append([]error(nil), r.ctxErrors...), append([]time.Duration(nil), r.deadlines...)
}

// rtCountingLimiter 包装进程内限流器，只观察并发租约心跳/释放与 TPM 结算。
type rtCountingLimiter struct {
	ratelimit.Limiter
	mu       sync.Mutex
	settles  []int64
	refresh  int
	releases int
}

func (l *rtCountingLimiter) Settle(ctx context.Context, scopes []ratelimit.Scope, delta int64) error {
	l.mu.Lock()
	l.settles = append(l.settles, delta)
	l.mu.Unlock()
	return l.Limiter.Settle(ctx, scopes, delta)
}

func (l *rtCountingLimiter) RefreshParallel(ctx context.Context, scopes []ratelimit.ParallelScope, leaseID string, now time.Time) error {
	l.mu.Lock()
	l.refresh++
	l.mu.Unlock()
	return l.Limiter.RefreshParallel(ctx, scopes, leaseID, now)
}

func (l *rtCountingLimiter) ReleaseParallel(ctx context.Context, scopes []ratelimit.ParallelScope, leaseID string) error {
	l.mu.Lock()
	l.releases++
	l.mu.Unlock()
	return l.Limiter.ReleaseParallel(ctx, scopes, leaseID)
}

func (l *rtCountingLimiter) counts() ([]int64, int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]int64(nil), l.settles...), l.refresh, l.releases
}

// rtUsageStates 构造带真实预占/并发租约的状态，模拟一次长会话的准入手柄。
func (f *rtUsageFixture) rtUsageStates(t *testing.T) (*quotaState, *rateLimitState, *parallelLease, *rtCountingLimiter) {
	t.Helper()
	qs := &quotaState{store: f.store}
	qs.addReservation(newActiveQuotaReservation(t, f.store, 42))
	qs.startHeartbeat()
	lim := &rtCountingLimiter{Limiter: ratelimit.NewMemory()}
	tpmScope := ratelimit.Scope{Kind: ratelimit.TPM, Key: "rt:key:tpm", Limit: 1000, Class: "key"}
	if _, err := lim.Reserve(context.Background(), []ratelimit.Scope{tpmScope}, 1, time.Now()); err != nil {
		t.Fatalf("reserve tpm: %v", err)
	}
	pScope := ratelimit.ParallelScope{Key: "rt:key:parallel", Limit: 1, Class: rateLimitClassKey}
	if d, err := lim.AcquireParallel(context.Background(), []ratelimit.ParallelScope{pScope}, "rt-lease", time.Now()); err != nil || !d.Allowed {
		t.Fatalf("acquire parallel = (%+v, %v)", d, err)
	}
	st := &rateLimitState{limiter: lim, reserved: 1}
	st.setKey(&rateLimitLease{scopes: []ratelimit.Scope{tpmScope}, reserved: 1})
	lease := newParallelLease([]ratelimit.ParallelScope{pScope}, "rt-lease")
	st.setParallel(lease)
	return qs, st, lease, lim
}

// assertRTStopClosed 断言心跳停止通道已关闭。
func assertRTStopClosed(t *testing.T, stop <-chan struct{}) {
	t.Helper()
	select {
	case <-stop:
	default:
		t.Fatal("heartbeat stop channel is still open")
	}
}

// TestRecordRealtimeUsage_Shape 钉住用量行的全部硬口径，并断言固定 UsageID 的幂等性。
func TestRecordRealtimeUsage_Shape(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		endpoint string
		status   int
	}{
		{name: "openai success", endpoint: "/v1/realtime", status: http.StatusOK},
		{name: "gemini client error", endpoint: "/ws/gemini-live", status: http.StatusBadRequest},
		{name: "gemini upstream failure", endpoint: "/ws/gemini-live", status: http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRTUsageFixture(t, nil)
			f.handler.usage = accounting.NewRecorder(f.store, nil)
			ctx := withAgent(withEndpoint(withTurnRecorder(context.Background(), &turnRecorder{}), tc.endpoint), "rt-agent")
			sess := f.rtUsageSession(ctx, tc.endpoint, nil, nil)
			if err := f.handler.recordRealtimeUsage(sess, tc.status); err != nil {
				t.Fatalf("recordRealtimeUsage: %v", err)
			}
			logs, _, err := f.store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 10)
			if err != nil {
				t.Fatalf("list usage logs: %v", err)
			}
			if len(logs) != 1 {
				t.Fatalf("usage rows = %d, want 1", len(logs))
			}
			row := logs[0]
			if row.UsageID == nil || *row.UsageID != sess.UsageID || *row.UsageID == "" {
				t.Fatalf("usage_id = %v, want fixed %q", row.UsageID, sess.UsageID)
			}
			if !row.CreatedAt.Equal(sess.Start.UTC()) {
				t.Fatalf("created_at = %v, want session start %v", row.CreatedAt, sess.Start.UTC())
			}
			if row.Latency < 100 || row.Latency > 60_000 {
				t.Fatalf("latency = %d, want session duration (>=100ms, bounded)", row.Latency)
			}
			if row.StatusCode != tc.status || row.StatusCode == 0 {
				t.Fatalf("status_code = %d, want %d", row.StatusCode, tc.status)
			}
			if row.PromptTokens != 20 || row.CompletionTokens != 10 ||
				row.TotalTokens != 30 || row.TotalTokens != row.PromptTokens+row.CompletionTokens {
				t.Fatalf("tokens = %+v, want 20/10/30", row)
			}
			if row.PromptCacheReadTokens != 5 {
				t.Fatalf("prompt_cache_read_tokens = %d, want 5", row.PromptCacheReadTokens)
			}
			if row.CountTowardQuota == nil || !*row.CountTowardQuota {
				t.Fatal("count_toward_quota must be true")
			}
			if row.Endpoint != tc.endpoint || len(row.Endpoint) > 64 {
				t.Fatalf("endpoint = %q, want short %q", row.Endpoint, tc.endpoint)
			}
			if row.RequestID != "" {
				t.Fatalf("request_id = %q, want empty", row.RequestID)
			}
			if len(row.TurnKey) != 64 || row.TurnID != "" {
				t.Fatalf("turn key/id = %q/%q, want random single-turn key and empty id", row.TurnKey, row.TurnID)
			}
			if row.APIKeyID != f.key.ID || row.ProviderModelID != f.resolved.ProviderModelID || row.Agent != "rt-agent" {
				t.Fatalf("row identity = %+v", row)
			}
			// 每会话只记一次：相同 UsageID 重复调用命中记账幂等，行不增加、状态码不变。
			if err := f.handler.recordRealtimeUsage(sess, http.StatusInternalServerError); err != nil {
				t.Fatalf("second recordRealtimeUsage: %v", err)
			}
			again, _, err := f.store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 10)
			if err != nil {
				t.Fatalf("list usage logs again: %v", err)
			}
			if len(again) != 1 || again[0].StatusCode != tc.status {
				t.Fatalf("usage rows after second call = %+v, want one row with status %d", again, tc.status)
			}
		})
	}
}

// TestRecordRealtimeUsage_UsesWithoutCancelCtx 模拟 hijack/handler 返回后已取消的请求 ctx：
// Record 必须拿到脱离取消且有独立超时的 ctx，并结算预占与并发租约。
func TestRecordRealtimeUsage_UsesWithoutCancelCtx(t *testing.T) {
	t.Parallel()

	rec := &rtUsageRecorder{}
	f := newRTUsageFixture(t, rec)
	qs, st, lease, lim := f.rtUsageStates(t)
	base := withAgent(withEndpoint(context.Background(), "/v1/realtime"), "rt-agent")
	parent, cancel := context.WithCancel(base)
	cancel()
	if parent.Err() == nil {
		t.Fatal("test setup: parent ctx must be canceled")
	}
	sess := f.rtUsageSession(parent, "/v1/realtime", qs, st)
	if err := f.handler.recordRealtimeUsage(sess, http.StatusOK); err != nil {
		t.Fatalf("recordRealtimeUsage: %v", err)
	}
	calls, entries, reservations, ctxErrors, deadlines := rec.snapshot()
	if calls != 1 {
		t.Fatalf("Record calls = %d, want 1", calls)
	}
	if ctxErrors[0] != nil {
		t.Fatalf("Record ctx error = %v, want nil (WithoutCancel)", ctxErrors[0])
	}
	if deadlines[0] <= 0 || deadlines[0] > usageRecordTimeout {
		t.Fatalf("Record deadline = %v, want bounded by usageRecordTimeout %v", deadlines[0], usageRecordTimeout)
	}
	if len(entries) != 1 || entries[0].Endpoint != "/v1/realtime" || entries[0].Agent != "rt-agent" {
		t.Fatalf("Record entries = %+v, want endpoint/agent from request values", entries)
	}
	if len(reservations) != 1 || len(reservations[0]) != 1 || reservations[0][0] != qs.allReservations()[0] {
		t.Fatalf("Record reservations = %+v, want admission reservation list", reservations)
	}
	if !qs.settled {
		t.Fatal("quota reservations must be marked settled after a successful Record")
	}
	assertRTStopClosed(t, qs.stop)
	if !st.keySettled || st.parallel != nil {
		t.Fatalf("rate state = keySettled=%v parallel=%v, want settled and released", st.keySettled, st.parallel)
	}
	assertRTStopClosed(t, lease.stop)
	settles, _, releases := lim.counts()
	if len(settles) != 1 || settles[0] != 29 {
		t.Fatalf("TPM settles = %v, want [29] (actual 30 - reserved 1)", settles)
	}
	if releases != 1 {
		t.Fatalf("parallel releases = %d, want 1", releases)
	}
	// 注入的记账入口只负责记录入参，预占落库结算由真实 accounting.Recorder 完成；
	// 这里钉住「记账点带上了准入预占列表且状态被标记 settled」这一接线口径。
}

// TestRecordRealtimeUsage_FailureCompensation 钉住写库失败相对 fail-closed 的显式偏差：
// 返回包装错误并发独立告警，预占/租约与限流结算状态与 logUsage 失败路径一致，
// 由入口 defer 退回未结算预占，不静默丢弃已消耗 token。
func TestRecordRealtimeUsage_FailureCompensation(t *testing.T) {
	t.Parallel()

	dbErr := errors.New("usage store is down")
	rec := &rtUsageRecorder{err: dbErr}
	f := newRTUsageFixture(t, rec)
	qs, st, lease, lim := f.rtUsageStates(t)
	parent, cancel := context.WithCancel(withEndpoint(context.Background(), "/v1/realtime"))
	cancel()
	sess := f.rtUsageSession(parent, "/v1/realtime", qs, st)
	err := f.handler.recordRealtimeUsage(sess, http.StatusOK)
	if !errors.Is(err, errQuotaUnavailable) || !errors.Is(err, dbErr) {
		t.Fatalf("recordRealtimeUsage error = %v, want wrapped quota unavailable with store error", err)
	}
	calls, _, reservations, _, _ := rec.snapshot()
	if calls != 1 || len(reservations[0]) != 1 {
		t.Fatalf("Record calls/reservations = %d/%+v, want one call with reservation", calls, reservations)
	}
	if qs.settled {
		t.Fatal("quota state must stay unsettled on Record failure (defer refunds)")
	}
	if len(qs.allReservations()) != 1 {
		t.Fatal("unsettled reservations must remain for the deferred refund")
	}
	if !st.keySettled || st.parallel != nil {
		t.Fatalf("rate state = keySettled=%v parallel=%v, want same as logUsage failure", st.keySettled, st.parallel)
	}
	assertRTStopClosed(t, lease.stop)
	settles, _, releases := lim.counts()
	if len(settles) != 1 || settles[0] != 29 || releases != 1 {
		t.Fatalf("settle/release = %v/%d, want [29]/1 (logUsage failure path)", settles, releases)
	}
	// 入口 defer 的兜底：未结算预占全额退回且停掉 40s 心跳。
	qs.refundUnsettled(context.Background())
	assertRTStopClosed(t, qs.stop)
	if got := quotaReservationStatus(t, f.store, reservations[0][0].ID); got != model.QuotaReservationReleased {
		t.Fatalf("reservation status = %q, want released", got)
	}
	qs.refundUnsettled(context.Background())
	if got := quotaReservationStatus(t, f.store, reservations[0][0].ID); got != model.QuotaReservationReleased {
		t.Fatalf("reservation status after repeated refund = %q, want released", got)
	}
}

// TestClassifyRealtimeUpstreamClose 钉住上游 101 后关闭帧对应的用量行状态码：
// 正常关闭 200，异常关闭按 4xx/5xx（对外关闭码仍由 realtimeClassifyRead 归为 1011）。
func TestClassifyRealtimeUpstreamClose(t *testing.T) {
	t.Parallel()

	cases := []struct {
		code websocket.StatusCode
		want int
	}{
		{code: websocket.StatusNormalClosure, want: http.StatusOK},
		{code: websocket.StatusGoingAway, want: http.StatusOK},
		{code: websocket.StatusNoStatusRcvd, want: http.StatusOK},
		{code: websocket.StatusAbnormalClosure, want: http.StatusOK},
		{code: websocket.StatusInvalidFramePayloadData, want: http.StatusBadGateway},
		{code: websocket.StatusPolicyViolation, want: http.StatusBadGateway},
		{code: websocket.StatusMessageTooBig, want: http.StatusRequestEntityTooLarge},
		{code: websocket.StatusTryAgainLater, want: http.StatusServiceUnavailable},
		{code: websocket.StatusInternalError, want: http.StatusBadGateway},
		{code: -1, want: http.StatusBadGateway},
	}
	for _, tc := range cases {
		if got := classifyRealtimeUpstreamClose(tc.code); got != tc.want {
			t.Errorf("classifyRealtimeUpstreamClose(%d) = %d, want %d", tc.code, got, tc.want)
		}
	}
	if got := realtimeClassifyRead(websocket.CloseError{Code: websocket.StatusPolicyViolation, Reason: "secret"}, true); got.code != websocket.StatusInternalError || got.statusCode != http.StatusBadGateway {
		t.Fatalf("upstream policy close stop = %+v, want 1011 with 502 usage status", got)
	}
}

// TestClassifyRealtimeRead_ClientAbnormalClose（整分支评审 Finding 3）：
// 客户端异常关闭按 §6.5「客户端中途断开」记 200/2xx，关闭码与错误事件统一为
// 1000 + 无 failure，原始 CloseError（可能含客户端关闭原因）不进入日志或信封。
func TestClassifyRealtimeRead_ClientAbnormalClose(t *testing.T) {
	t.Parallel()

	got := realtimeClassifyRead(websocket.CloseError{
		Code: websocket.StatusProtocolError, Reason: "client-secret-reason",
	}, false)
	if got.code != websocket.StatusNormalClosure || got.statusCode != http.StatusOK ||
		got.category != "client_abnormal_close" || got.failure != nil || got.err != nil {
		t.Fatalf("client abnormal close stop = %+v, want 1000/200 with sanitized category only", got)
	}
	if status := realtimeStopStatus(got); status != http.StatusOK {
		t.Fatalf("usage status = %d, want 200", status)
	}
	// 上游侧同样的关闭码仍是 1011 + 502，不因客户端口径改变。
	upstream := realtimeClassifyRead(websocket.CloseError{
		Code: websocket.StatusProtocolError, Reason: "client-secret-reason",
	}, true)
	if upstream.code != websocket.StatusInternalError || upstream.statusCode != http.StatusBadGateway {
		t.Fatalf("upstream policy close stop = %+v, want 1011 with 502 usage status", upstream)
	}
}

// rtLogRecord 是一条捕获到的结构化日志（用于告警真实行为断言）。
type rtLogRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

// rtLogCapture 捕获 slog 默认 logger 的输出；用例结束恢复原 logger。
type rtLogCapture struct {
	mu      sync.Mutex
	records []rtLogRecord
}

func (c *rtLogCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *rtLogCapture) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	c.mu.Lock()
	c.records = append(c.records, rtLogRecord{level: r.Level, msg: r.Message, attrs: attrs})
	c.mu.Unlock()
	return nil
}

func (c *rtLogCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *rtLogCapture) WithGroup(string) slog.Handler      { return c }

func (c *rtLogCapture) byCategory(category string) []rtLogRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []rtLogRecord
	for _, r := range c.records {
		if r.attrs["error_category"] == category {
			out = append(out, r)
		}
	}
	return out
}

// rtLogInt 读取 slog 结构化数值字段（slog 把 int 归一为 int64）。
func rtLogInt(t *testing.T, attrs map[string]any, key string) int64 {
	t.Helper()
	switch v := attrs[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	default:
		t.Fatalf("alert[%q] = %#v, want numeric slog value", key, attrs[key])
		return 0
	}
}

// TestSettleRealtimeSession_FailureAlertAndStateConsistency 钉住裁定的最小补偿：
// 账本与 outbox 同事务失败后没有 pending outbox 行可重试，故失败必须发一条独立
// 可区分的告警（error_category + token 维度），且 st.settle 已结算的真实 token
// 不被入口 defer 的 refundUnsettled 再退回，配额不静默少计。
func TestSettleRealtimeSession_FailureAlertAndStateConsistency(t *testing.T) {
	dbErr := errors.New("usage store is down")
	rec := &rtUsageRecorder{err: dbErr}
	f := newRTUsageFixture(t, rec)
	qs, st, lease, lim := f.rtUsageStates(t)
	sess := f.rtUsageSession(withEndpoint(context.Background(), "/v1/realtime"), "/v1/realtime", qs, st)

	capture := &rtLogCapture{}
	previous := slog.Default()
	slog.SetDefault(slog.New(capture))
	defer slog.SetDefault(previous)

	f.handler.settleRealtimeSession(sess, http.StatusOK)

	alerts := capture.byCategory("realtime_usage_record_failed")
	if len(alerts) != 1 {
		t.Fatalf("failure alerts = %d, want exactly one distinguishable alert", len(alerts))
	}
	a := alerts[0]
	if a.level != slog.LevelError || a.msg != "realtime usage loss alert" ||
		a.attrs["alert"] != "realtime_usage_loss" {
		t.Fatalf("alert = %+v, want Error 'realtime usage loss alert' with alert=realtime_usage_loss", a)
	}
	for key, want := range map[string]int{
		"prompt_tokens": 20, "completion_tokens": 10, "total_tokens": 30,
		"cache_read_tokens": 5, "status_code": http.StatusOK,
	} {
		if got := rtLogInt(t, a.attrs, key); got != int64(want) {
			t.Fatalf("alert[%q] = %v, want %d (attrs=%+v)", key, a.attrs[key], want, a.attrs)
		}
	}
	if a.attrs["usage_id"] != sess.UsageID || a.attrs["session_id"] != sess.ID {
		t.Fatalf("alert identity = %+v, want usage_id/session_id for reconciliation", a.attrs)
	}
	errValue, ok := a.attrs["error"].(error)
	if !ok || !errors.Is(errValue, dbErr) {
		t.Fatalf("alert error = %v, want wrapped store error", a.attrs["error"])
	}
	if warns := capture.byCategory("realtime_usage_settlement_failed"); len(warns) != 1 {
		t.Fatalf("settlement status logs = %d, want 1 (error must not be discarded)", len(warns))
	}

	// 状态一致性：限流租约已按真实 token 结算一次，入口 defer 的退回不得再按 0 结算。
	if !st.keySettled || st.parallel != nil {
		t.Fatalf("rate state = keySettled=%v parallel=%v, want settled and released", st.keySettled, st.parallel)
	}
	assertRTStopClosed(t, lease.stop)
	settlesBefore, _, releases := lim.counts()
	if len(settlesBefore) != 1 || settlesBefore[0] != 29 || releases != 1 {
		t.Fatalf("settle/release = %v/%d, want [29]/1 (actual 30 - reserved 1)", settlesBefore, releases)
	}
	st.refundUnsettled(context.Background()) // 模拟入口 defer（在记账兜底之后执行）
	settlesAfter, _, _ := lim.counts()
	if len(settlesAfter) != len(settlesBefore) || settlesAfter[0] != settlesBefore[0] {
		t.Fatalf("settles after deferred refund = %v, want unchanged %v", settlesAfter, settlesBefore)
	}
	if qs.settled {
		t.Fatal("quota state must stay unsettled (no ledger row was written)")
	}
	resID := qs.allReservations()[0].ID
	qs.refundUnsettled(context.Background())
	if got := quotaReservationStatus(t, f.store, resID); got != model.QuotaReservationReleased {
		t.Fatalf("reservation status = %q, want released", got)
	}

	// 会话内不重试：settleOnce 保证既不重复 Record 也不重复告警。
	f.handler.settleRealtimeSession(sess, http.StatusInternalServerError)
	if calls, _, _, _, _ := rec.snapshot(); calls != 1 {
		t.Fatalf("Record calls after repeated settle = %d, want 1 (no in-session retry)", calls)
	}
	if got := len(capture.byCategory("realtime_usage_record_failed")); got != 1 {
		t.Fatalf("alerts after repeated settle = %d, want 1", got)
	}
}
