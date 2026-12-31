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

package proxy_test

// 本文件以黑盒方式钉住实时会话的记账与退出语义、上游关闭分类和桥接接线：
// 用真实 WS 入口 + httptest 假上游驱动会话，并直读 llm_usage_logs 与配额预占表断言落库。

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/ratelimit"
)

// rtUsageRows 直读账本行，避免只从 harness 通道取 usage 对象。
func rtUsageRows(t *testing.T, e *env) []model.LLMUsageLog {
	t.Helper()
	rows, _, err := e.store.ListUsageLogs(context.Background(), model.UsageFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("list usage logs: %v", err)
	}
	return rows
}

// waitRTUsageRows 轮询等待会话退出路径完成记账（关闭帧先于记账写出）。
func waitRTUsageRows(t *testing.T, e *env, want int) []model.LLMUsageLog {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		rows := rtUsageRows(t, e)
		if len(rows) == want {
			return rows
		}
		if time.Now().After(deadline) {
			t.Fatalf("usage rows = %d, want %d (%+v)", len(rows), want, rows)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// rtLeaseCounter 观察并发租约心跳与释放，不改进程内限流器的语义。
type rtLeaseCounter struct {
	ratelimit.Limiter
	mu        sync.Mutex
	releases  int
	refreshes int
}

func (l *rtLeaseCounter) ReleaseParallel(ctx context.Context, scopes []ratelimit.ParallelScope, leaseID string) error {
	l.mu.Lock()
	l.releases++
	l.mu.Unlock()
	return l.Limiter.ReleaseParallel(ctx, scopes, leaseID)
}

func (l *rtLeaseCounter) RefreshParallel(ctx context.Context, scopes []ratelimit.ParallelScope, leaseID string, now time.Time) error {
	l.mu.Lock()
	l.refreshes++
	l.mu.Unlock()
	return l.Limiter.RefreshParallel(ctx, scopes, leaseID, now)
}

func (l *rtLeaseCounter) counts() (int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.releases, l.refreshes
}

// newRTSessionEnv 用可选限流器建一条 openai-realtime 上游的最小夹具。
func newRTSessionEnv(t *testing.T, respond func(http.ResponseWriter, *http.Request), lim ratelimit.Limiter) *rtEnv {
	t.Helper()
	var e *env
	if lim != nil {
		e = newEnvWithLimiter(t, respond, lim)
	} else {
		e = newEnv(t, respond)
	}
	pm := newProviderModel(rtModelName, e.upstream.URL+"/v1")
	pm.Protocols = []string{protocol.TypeOpenAIRealtime}
	mustCreateProviderModel(t, e.store, pm)
	key, token := mustCreateKey(t, e.store, e.user.ID, -1, primary(pm.ID, 0))
	return &rtEnv{env: e, modelName: pm.ModelID, token: token, key: key, pm: pm}
}

// newRTBridgeEnv 建「OpenAI 实时入口 → gemini-live 上游」的桥接夹具。
func newRTBridgeEnv(t *testing.T, respond func(http.ResponseWriter, *http.Request)) *rtEnv {
	t.Helper()
	e := newEnv(t, respond)
	pm := newProviderModel("bridge-gemini-live", e.upstream.URL+"/ws")
	pm.Protocols = []string{protocol.TypeGeminiLive}
	mustCreateProviderModel(t, e.store, pm)
	key, token := mustCreateKey(t, e.store, e.user.ID, -1, primary(pm.ID, 0))
	return &rtEnv{env: e, modelName: pm.ModelID, token: token, key: key, pm: pm}
}

// rtReadEvent 读到指定 type 的 OpenAI 事件，返回解析结果与期间的文本帧。
func rtReadEvent(t *testing.T, conn *websocket.Conn, want string, max int) (map[string]any, []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var texts []string
	for i := 0; i < max; i++ {
		_, b, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read before %q: %v (texts=%v)", want, err, texts)
		}
		texts = append(texts, string(b))
		var obj map[string]any
		if json.Unmarshal(b, &obj) == nil && obj["type"] == want {
			return obj, texts
		}
	}
	t.Fatalf("no %q event in %v", want, texts)
	return nil, nil
}

// rtDecodeFrame 解析假上游收到的一帧 JSON。
func rtDecodeFrame(t *testing.T, f rtFrame) map[string]any {
	t.Helper()
	if f.Type != websocket.MessageText {
		t.Fatalf("upstream frame type = %v, want text", f.Type)
	}
	var obj map[string]any
	if err := json.Unmarshal(f.Body, &obj); err != nil {
		t.Fatalf("upstream frame is not JSON: %v (%s)", err, f.Body)
	}
	return obj
}

// rtAssertUsageRow 断言用量行的会话记账硬口径。
func rtAssertUsageRow(t *testing.T, row model.LLMUsageLog, status, total, cached int, endpoint string) {
	t.Helper()
	if row.UsageID == nil || *row.UsageID == "" || len(row.TurnKey) != 64 || row.RequestID != "" {
		t.Fatalf("usage identity = %+v, want usage_id/turn_key and no request id", row)
	}
	if row.StatusCode != status || row.Endpoint != endpoint {
		t.Fatalf("status/endpoint = %d/%q, want %d/%q", row.StatusCode, row.Endpoint, status, endpoint)
	}
	if row.TotalTokens != total || row.TotalTokens != row.PromptTokens+row.CompletionTokens ||
		row.PromptCacheReadTokens != cached {
		t.Fatalf("tokens = %+v, want total %d cache read %d", row, total, cached)
	}
	if row.CountTowardQuota == nil || !*row.CountTowardQuota || row.StatusCode == 0 {
		t.Fatalf("usage row must count toward quota with non-zero status: %+v", row)
	}
}

// rtClosingUpstream 接受 101 后立刻按给定关闭码与原始原因关闭，模拟上游故障。
func rtClosingUpstream(code websocket.StatusCode, reason string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		time.Sleep(40 * time.Millisecond)
		_ = conn.Close(code, reason)
	}
}

// TestRealtimeSession_ReservationAndLeaseReleasedOnce（Review Focus 2）：
// 长会话/客户端中途断开后预占结算或退回、并发租约 stopRefresh、心跳停止、
// 只写一行用量；准入失败不写用量。
func TestRealtimeSession_ReservationAndLeaseReleasedOnce(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	lim := &rtLeaseCounter{Limiter: ratelimit.NewMemory()}
	e := newRTSessionEnv(t, hub.serve, lim)
	if _, err := e.store.UpdateAPIKey(ctx(), e.key.ID, map[string]any{
		"max_parallel_requests": 1,
		"rpm_limit":             1,
		"token_quota_rules":     `[{"mode":"day","limit":1000}]`,
	}); err != nil {
		t.Fatalf("set key limits: %v", err)
	}

	conn, resp, err := rtDial(t, e.env, rtPath(t, e.modelName), rtDialOptions(map[string]string{"Authorization": "Bearer " + e.token}))
	if err != nil {
		t.Fatalf("dial: %v (response=%+v)", err, resp)
	}
	glWrite(t, conn, `{"type":"input_audio_buffer.append","audio":"AAECAw=="}`)
	if got := rtNextFrame(t, hub); string(got.Body) != `{"type":"input_audio_buffer.append","audio":"AAECAw=="}` {
		t.Fatalf("client frame = %s, want verbatim passthrough", got.Body)
	}
	// 上游 usage 帧进入累加器，随后客户端中途断开（不做正常协议收尾）。
	hub.toClient <- []byte(`{"type":"response.done","response":{"usage":{` +
		`"input_tokens":20,"output_tokens":10,"total_tokens":30,` +
		`"input_token_details":{"cached_tokens":5}}}}`)
	rtReadEvent(t, conn, "response.done", 2)
	time.Sleep(300 * time.Millisecond) // 会话保持期间租约与预占心跳不阻塞
	rtCloseClient(conn)

	rows := waitRTUsageRows(t, e.env, 1)
	rtAssertUsageRow(t, rows[0], http.StatusOK, 30, 5, "/v1/realtime")
	if rows[0].APIKeyID != e.key.ID || rows[0].ProviderModelID != e.pm.ID {
		t.Fatalf("usage row identity = %+v", rows[0])
	}
	reservations := waitNoActiveQuotaReservations(t, e.env)
	if len(reservations) == 0 {
		t.Fatal("admission must create a quota reservation for the session")
	}
	for _, res := range reservations {
		if res.Status != model.QuotaReservationSettled || res.UsageID == nil || *res.UsageID != *rows[0].UsageID {
			t.Fatalf("reservation = %+v, want settled with usage id %q", res, *rows[0].UsageID)
		}
	}
	releases, refreshes := lim.counts()
	if releases != 1 || refreshes != 0 {
		t.Fatalf("parallel lease releases/refreshes = %d/%d, want 1/0 (stopRefresh stops heartbeat)", releases, refreshes)
	}
	// 心跳停止后并发槽可再次占用，证明租约已释放而非靠 TTL 过期。
	pScope := ratelimit.ParallelScope{
		Key: "key:" + strconv.FormatUint(uint64(e.key.ID), 10) + ":parallel", Limit: 1, Class: "key",
	}
	d, err := lim.AcquireParallel(ctx(), []ratelimit.ParallelScope{pScope}, "probe", time.Now())
	if err != nil || !d.Allowed {
		t.Fatalf("parallel probe after session = (%+v, %v), want allowed", d, err)
	}
	_ = lim.ReleaseParallel(ctx(), []ratelimit.ParallelScope{pScope}, "probe")

	// 准入失败（同一 RPM 窗口内的第二次会话）在 Upgrade 前拒绝，不新增用量行。
	second, resp, err := rtDial(t, e.env, rtPath(t, e.modelName), rtDialOptions(map[string]string{"Authorization": "Bearer " + e.token}))
	if second != nil {
		_ = second.CloseNow()
	}
	if resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("admission failure status = %+v (err=%v), want 429", resp, err)
	}
	if got := rtUsageRows(t, e.env); len(got) != 1 {
		t.Fatalf("usage rows after admission failure = %d, want 1", len(got))
	}
}

// TestRealtimeSession_UpstreamCloseClassifiedAs1011（Review Focus 1）：
// 上游 1007/1008 关闭→客户端脱敏错误 + 1011 + 4xx/5xx 用量行，不回显关闭原因。
func TestRealtimeSession_UpstreamCloseClassifiedAs1011(t *testing.T) {

	const rawReason = "upstream-secret-close-reason"
	cases := []struct {
		name   string
		code   websocket.StatusCode
		bridge bool
	}{
		{name: "passthrough 1007", code: websocket.StatusInvalidFramePayloadData},
		{name: "passthrough 1008", code: websocket.StatusPolicyViolation},
		{name: "bridge 1008 before setupComplete", code: websocket.StatusPolicyViolation, bridge: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			baseline := runtime.NumGoroutine()
			var e *rtEnv
			if tc.bridge {
				e = newRTBridgeEnv(t, rtClosingUpstream(tc.code, rawReason))
			} else {
				e = newRTSessionEnv(t, rtClosingUpstream(tc.code, rawReason), nil)
			}
			conn, resp, err := rtDial(t, e.env, rtPath(t, e.modelName),
				rtDialOptions(map[string]string{"Authorization": "Bearer " + e.token}))
			if err != nil {
				t.Fatalf("dial: %v (response=%+v)", err, resp)
			}
			if tc.bridge {
				// 先发首帧让桥接发出唯一 setup，上游关闭发生在 setupComplete 之前。
				glWrite(t, conn, `{"type":"session.update","session":{"turn_detection":null}}`)
				rtReadEvent(t, conn, "session.created", 2)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var texts []string
			var closeErr error
			for i := 0; i < 6; i++ {
				_, b, err := conn.Read(ctx)
				if err == nil {
					texts = append(texts, string(b))
					continue
				}
				closeErr = err
				break
			}
			if websocket.CloseStatus(closeErr) != websocket.StatusInternalError {
				t.Fatalf("close code = %d, want 1011 (err=%v, texts=%v)", websocket.CloseStatus(closeErr), closeErr, texts)
			}
			if closeErr == nil {
				t.Fatal("close error is nil, want 1011 close")
			}
			joined := strings.Join(texts, " ") + closeErr.Error()
			if strings.Contains(joined, rawReason) {
				t.Fatalf("upstream close reason leaked: %v", joined)
			}
			foundError := false
			for _, text := range texts {
				if strings.Contains(text, `"error"`) {
					foundError = true
				}
			}
			if !foundError {
				t.Fatalf("no sanitized error event before 1011 close (texts=%v)", texts)
			}
			rows := waitRTUsageRows(t, e.env, 1)
			if rows[0].StatusCode < 400 || rows[0].StatusCode >= 600 {
				t.Fatalf("usage status = %d, want 4xx/5xx for upstream abnormal close", rows[0].StatusCode)
			}
			rtAssertUsageRow(t, rows[0], rows[0].StatusCode, 0, 0, "/v1/realtime")
			// 桥接在 setupComplete 之前不会挂死或泄漏读帧 goroutine（Review Focus 1）。
			rtAssertNoGoroutineLeak(t, baseline)
		})
	}
}

// TestRealtimeSession_BridgeSetupAndUsage 钉住桥接接线：首帧唯一 setup、setupComplete 冲刷保序、
// 上游 usage 按验收口径落 llm_usage_logs 行，且超时走默认 setup。
func TestRealtimeSession_BridgeSetupAndUsage(t *testing.T) {

	t.Run("first frame and buffered flush", func(t *testing.T) {
		hub := newRTHub()
		e := newRTBridgeEnv(t, hub.serve)
		conn, resp, err := rtDial(t, e.env, rtPath(t, e.modelName),
			rtDialOptions(map[string]string{"Authorization": "Bearer " + e.token}))
		if err != nil {
			t.Fatalf("dial: %v (response=%+v)", err, resp)
		}
		glWrite(t, conn, `{"type":"session.update","session":{"turn_detection":null,"instructions":"be brief"}}`)
		created, _ := rtReadEvent(t, conn, "session.created", 2)
		session, ok := created["session"].(map[string]any)
		if !ok || session["model"] != nil {
			t.Fatalf("session.created.session = %+v, must not echo upstream model", created["session"])
		}
		setup := rtDecodeFrame(t, rtNextFrame(t, hub))
		inner, ok := setup["setup"].(map[string]any)
		if !ok || inner["model"] != "models/"+e.pm.ModelID {
			t.Fatalf("unique setup = %+v, want models/%s", setup, e.pm.ModelID)
		}
		if _, exists := setup["realtimeInputConfig"]; exists {
			t.Fatalf("setup must not carry top-level realtimeInputConfig: %+v", setup)
		}
		ri, ok := inner["realtimeInputConfig"].(map[string]any)
		if !ok {
			t.Fatalf("setup lacks realtimeInputConfig: %+v", setup)
		}
		detection, _ := ri["automaticActivityDetection"].(map[string]any)
		if detection == nil || detection["disabled"] != true {
			t.Fatalf("automaticActivityDetection = %+v, want disabled=true", detection)
		}
		// setupComplete 之前的内容帧进缓冲，不直接发上游。
		glWrite(t, conn, `{"type":"conversation.item.create","item":{"type":"message","role":"user",`+
			`"content":[{"type":"input_text","text":"hello"}]}}`)
		select {
		case got := <-hub.received:
			t.Fatalf("buffered frame forwarded before setupComplete: %s", got.Body)
		case <-time.After(120 * time.Millisecond):
		}
		hub.toClient <- []byte(`{"setupComplete":{}}`)
		updated, texts := rtReadEvent(t, conn, "session.updated", 4)
		if _, ok := updated["session"].(map[string]any); !ok {
			t.Fatalf("session.updated = %+v (texts=%v)", updated, texts)
		}
		flushed := rtDecodeFrame(t, rtNextFrame(t, hub))
		cc, ok := flushed["clientContent"].(map[string]any)
		if !ok || cc["turnComplete"] != true {
			t.Fatalf("DrainUpstream frame = %+v, want clientContent with turnComplete", flushed)
		}
		if !strings.Contains(string(rtFrameBody(t, flushed)), "hello") {
			t.Fatalf("flushed frame lost buffered text: %+v", flushed)
		}
		// 上游用量 + 边界：客户端 response.done 与网关用量行同源，不另建累加器。
		hub.toClient <- []byte(`{"usageMetadata":{"promptTokenCount":20,"responseTokenCount":10,` +
			`"totalTokenCount":30,"cachedContentTokenCount":5},"serverContent":{` +
			`"modelTurn":{"parts":[{"text":"hi"}]},"turnComplete":true}}`)
		done, _ := rtReadEvent(t, conn, "response.done", 16)
		respObj, _ := done["response"].(map[string]any)
		usage, _ := respObj["usage"].(map[string]any)
		if usage["total_tokens"] != float64(30) {
			t.Fatalf("client response.done usage = %+v, want total 30", usage)
		}
		rtCloseClient(conn)
		rows := waitRTUsageRows(t, e.env, 1)
		rtAssertUsageRow(t, rows[0], http.StatusOK, 30, 5, "/v1/realtime")
	})

	t.Run("setup timeout uses default config", func(t *testing.T) {
		old := provider.RealtimeSetupTimeout
		provider.RealtimeSetupTimeout = 120 * time.Millisecond
		t.Cleanup(func() { provider.RealtimeSetupTimeout = old })
		hub := newRTHub()
		e := newRTBridgeEnv(t, hub.serve)
		conn, resp, err := rtDial(t, e.env, rtPath(t, e.modelName),
			rtDialOptions(map[string]string{"Authorization": "Bearer " + e.token}))
		if err != nil {
			t.Fatalf("dial: %v (response=%+v)", err, resp)
		}
		if _, texts := rtReadEvent(t, conn, "session.created", 2); strings.Contains(strings.Join(texts, " "), "models/") {
			t.Fatalf("session.created must not echo upstream model: %v", texts)
		}
		setup := rtDecodeFrame(t, rtNextFrame(t, hub))
		inner := setup["setup"].(map[string]any)
		if inner["model"] != "models/"+e.pm.ModelID {
			t.Fatalf("default setup model = %v", inner["model"])
		}
		if _, exists := inner["realtimeInputConfig"]; exists {
			t.Fatalf("default setup must not set realtimeInputConfig: %+v", setup)
		}
		gc, _ := inner["generationConfig"].(map[string]any)
		modalities, _ := gc["responseModalities"].([]any)
		if len(modalities) != 1 || modalities[0] != "AUDIO" {
			t.Fatalf("responseModalities = %v, want [AUDIO]", modalities)
		}
		// 唯一 setup：后续 session.update 不得再发第二条 setup。
		glWrite(t, conn, `{"type":"session.update","session":{"voice":"alloy"}}`)
		rtReadEvent(t, conn, "error", 2)
		select {
		case got := <-hub.received:
			t.Fatalf("second setup sent: %s", got.Body)
		case <-time.After(150 * time.Millisecond):
		}
		rtCloseClient(conn)
	})

	t.Run("upstream audio format error closes 1011", func(t *testing.T) {
		hub := newRTHub()
		e := newRTBridgeEnv(t, hub.serve)
		conn, resp, err := rtDial(t, e.env, rtPath(t, e.modelName),
			rtDialOptions(map[string]string{"Authorization": "Bearer " + e.token}))
		if err != nil {
			t.Fatalf("dial: %v (response=%+v)", err, resp)
		}
		glWrite(t, conn, `{"type":"session.update"}`)
		rtReadEvent(t, conn, "session.created", 2)
		rtNextFrame(t, hub)
		hub.toClient <- []byte(`{"serverContent":{"modelTurn":{"parts":[{` +
			`"inlineData":{"mimeType":"audio/pcm;rate=16000","data":"AA=="}}]}}}`)
		texts := rtReadUntilClose(t, conn, websocket.StatusInternalError)
		found := false
		for _, text := range texts {
			if strings.Contains(text, `"error"`) && strings.Contains(text, "server_error") {
				found = true
			}
		}
		if !found {
			t.Fatalf("no bridge error event before 1011 close (texts=%v)", texts)
		}
		rows := waitRTUsageRows(t, e.env, 1)
		if rows[0].StatusCode < 400 {
			t.Fatalf("usage status = %d, want 4xx/5xx for bridge error", rows[0].StatusCode)
		}
	})
}

// rtFrameBody 把已解析的 JSON 帧重新编码，供内容断言使用。
func rtFrameBody(t *testing.T, obj map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal frame: %v", err)
	}
	return b
}

// rtImmediateSetupUpstream 在收到唯一 setup 后立刻回 setupComplete，模拟上游快速确认：
// 客户端 pump 写 session.created 与上游 pump 写 session.updated 会在同一连接上竞态。
func rtImmediateSetupUpstream(received chan<- rtFrame) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
		defer cancel()
		defer conn.CloseNow()
		conn.SetReadLimit(provider.RealtimeMaxMessageBytes)
		for {
			typ, b, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageText {
				return
			}
			select {
			case received <- rtFrame{Type: typ, Body: append([]byte(nil), b...)}:
			case <-ctx.Done():
				return
			}
			var obj map[string]any
			if json.Unmarshal(b, &obj) != nil {
				return
			}
			if _, ok := obj["setup"]; !ok {
				continue
			}
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"setupComplete":{}}`)); err != nil {
				return
			}
		}
	}
}

// TestRealtimeSession_ImmediateSetupCompleteOrder（整分支评审 Finding 2）：
// 上游一收到唯一 setup 立刻回 setupComplete 时，客户端必须先收到 session.created
// 再收到 session.updated；两个方向对客户端的写入统一串行化，事件链不得交错。
func TestRealtimeSession_ImmediateSetupCompleteOrder(t *testing.T) {
	t.Parallel()

	received := make(chan rtFrame, 8)
	e := newRTBridgeEnv(t, rtImmediateSetupUpstream(received))
	conn, resp, err := rtDial(t, e.env, rtPath(t, e.modelName),
		rtDialOptions(map[string]string{"Authorization": "Bearer " + e.token}))
	if err != nil {
		t.Fatalf("dial: %v (response=%+v)", err, resp)
	}
	glWrite(t, conn, `{"type":"session.update","session":{"turn_detection":null}}`)
	select {
	case f := <-received:
		setup := rtDecodeFrame(t, f)
		if _, ok := setup["setup"]; !ok {
			t.Fatalf("first upstream frame = %+v, want unique setup", setup)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("upstream did not receive the unique setup")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var types []string
	for i := 0; i < 2; i++ {
		_, b, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read client event %d: %v (types=%v)", i, err, types)
		}
		var obj map[string]any
		if json.Unmarshal(b, &obj) != nil {
			t.Fatalf("client event %d is not JSON: %s", i, b)
		}
		typ, _ := obj["type"].(string)
		types = append(types, typ)
	}
	if types[0] != "session.created" || types[1] != "session.updated" {
		t.Fatalf("client events = %v, want [session.created session.updated]", types)
	}
	rtCloseClient(conn)
	rows := waitRTUsageRows(t, e.env, 1)
	rtAssertUsageRow(t, rows[0], http.StatusOK, 0, 0, "/v1/realtime")
}

// TestRealtimeSession_ClientAbnormalCloseCounts200（整分支评审 Finding 3）：
// 客户端以非正常关闭码中途断开仍按 §6.5 记 200，不进 daily_usage_errors，
// 也不向已断开的客户端发 500 错误事件；原始关闭原因只按 error_category 脱敏记录。
func TestRealtimeSession_ClientAbnormalCloseCounts200(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	e := newRTSessionEnv(t, hub.serve, nil)
	conn, resp, err := rtDial(t, e.env, rtPath(t, e.modelName),
		rtDialOptions(map[string]string{"Authorization": "Bearer " + e.token}))
	if err != nil {
		t.Fatalf("dial: %v (response=%+v)", err, resp)
	}
	glWrite(t, conn, `{"type":"input_audio_buffer.commit"}`)
	if got := rtNextFrame(t, hub); string(got.Body) != `{"type":"input_audio_buffer.commit"}` {
		t.Fatalf("upstream frame = %s, want verbatim passthrough", got.Body)
	}
	if err := conn.Close(websocket.StatusProtocolError, "client-secret-reason"); err != nil {
		t.Fatalf("client abnormal close: %v", err)
	}
	rows := waitRTUsageRows(t, e.env, 1)
	rtAssertUsageRow(t, rows[0], http.StatusOK, 0, 0, "/v1/realtime")
}

// TestRealtimeSession_LastUsageFrameAccounted（整分支评审 Finding 5）：
// 会话退出前等两个 pump 结束，最后一帧 usageMetadata 必须已进入累加器再结算。
func TestRealtimeSession_LastUsageFrameAccounted(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	e := newGLEnv(t, hub.serve, glService, glModelID)
	conn, resp, err := glDial(t, e, "", glHeaders(e.token))
	if err != nil {
		t.Fatalf("dial: %v (response=%+v)", err, resp)
	}
	glWrite(t, conn, glSetup(glService))
	glAssertSetup(t, rtNextFrame(t, hub), "models/"+glModelID)
	last := `{"usageMetadata":{"promptTokenCount":20,"responseTokenCount":10,` +
		`"totalTokenCount":30,"cachedContentTokenCount":5}}`
	hub.toClient <- []byte(last)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, b, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read last usage frame: %v", err)
	}
	if string(b) != last {
		t.Fatalf("last client frame = %s, want %s", b, last)
	}
	rtCloseClient(conn)
	rows := waitRTUsageRows(t, e.env, 1)
	rtAssertUsageRow(t, rows[0], http.StatusOK, 30, 5, "/ws/gemini-live")
}
