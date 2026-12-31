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

// 本文件以黑盒方式钉住 Gemini Live 原生 WebSocket 入口：Upgrade 前的密钥鉴权与
// Gemini 错误信封、首帧 setup 校验与模型改写、后续帧原样直通与候选协议隔离。

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/ratelimit"
)

const (
	// glRoutePath 是 Gemini Live 原生入口的注册路径（与 proxy.Register 保持一致）。
	glRoutePath = "/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"
	glService   = "gl-voice"
	glModelID   = "gemini-live-upstream"
)

// glEnv 是被测网关 + 一条 gemini-live 上游候选与密钥的最小夹具。
type glEnv struct {
	*env
	token   string
	key     *model.APIKey
	pm      *model.AIModel
	service string
}

// newGLEnv 用给定的上游 ModelID 与下游服务名建一条 gemini-live 候选。
// 需要限流器时用 newGLEnvWithLimiter。
func newGLEnv(t *testing.T, respond func(http.ResponseWriter, *http.Request), service, upstreamModelID string) *glEnv {
	t.Helper()
	return newGLEnvWithLimiter(t, respond, service, upstreamModelID, nil)
}

func newGLEnvWithLimiter(
	t *testing.T,
	respond func(http.ResponseWriter, *http.Request),
	service, upstreamModelID string,
	lim ratelimit.Limiter,
) *glEnv {
	t.Helper()
	var e *env
	if lim != nil {
		e = newEnvWithLimiter(t, respond, lim)
	} else {
		e = newEnv(t, respond)
	}
	pm := newProviderModel(upstreamModelID, e.upstream.URL+"/v1beta")
	pm.Protocols = []string{protocol.TypeGeminiLive}
	mustCreateProviderModel(t, e.store, pm)
	key, token := mustCreateKey(t, e.store, e.user.ID, -1)
	svc := mustAddCandidateService(t, e.store, service, pm)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)
	return &glEnv{env: e, token: token, key: key, pm: pm, service: service}
}

// glHeaders 返回 Gemini 原生入口首选的密钥载体。
func glHeaders(token string) map[string]string {
	return map[string]string{"x-goog-api-key": token}
}

func glDial(t *testing.T, e *glEnv, path string, headers map[string]string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	if path == "" {
		path = glRoutePath
	}
	return rtDial(t, e.env, path, rtDialOptions(headers))
}

// glSetup 构造一条合法首帧，setup 的其它字段用于断言原样保留。
func glSetup(model string) string {
	return `{"setup":{"model":` + glQuote(model) +
		`,"generationConfig":{"responseModalities":["AUDIO"],"temperature":0.25},` +
		`"systemInstruction":{"parts":[{"text":"be brief"}]}}}`
}

func glQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func glWrite(t *testing.T, conn *websocket.Conn, text string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, []byte(text)); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

// glError 是 Gemini 官方错误信封（HTTP 与 Upgrade 后的错误帧共用）。
type glError struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

func glDecodeError(t *testing.T, raw string) glError {
	t.Helper()
	var out glError
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode Gemini error envelope: %v (raw=%s)", err, raw)
	}
	if out.Error.Code == 0 || out.Error.Message == "" || out.Error.Status == "" {
		t.Fatalf("error envelope is incomplete: %s", raw)
	}
	return out
}

// glAssertHTTPError 断言 Upgrade 前错误是 Gemini 信封，而非库自带 text/plain 或 OpenAI 信封。
func glAssertHTTPError(t *testing.T, resp *http.Response, wantStatus int, wantStatusName string) {
	t.Helper()
	if resp == nil {
		t.Fatal("response is nil, want Gemini error envelope")
	}
	raw := readBody(t, resp)
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d (body=%s)", resp.StatusCode, wantStatus, raw)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json (body=%s)", ct, raw)
	}
	if strings.Contains(raw, `"type":"error"`) {
		t.Fatalf("body = %q, want Gemini envelope without OpenAI error type", raw)
	}
	got := glDecodeError(t, raw)
	if got.Error.Code != wantStatus || got.Error.Status != wantStatusName {
		t.Fatalf("error envelope = %+v, want code=%d status=%s (body=%s)", got, wantStatus, wantStatusName, raw)
	}
}

// glAssertFrameError 断言关闭前收到一条 Gemini 错误帧，并以指定关闭码结束；返回期间的文本帧。
func glAssertFrameError(t *testing.T, conn *websocket.Conn, wantCode websocket.StatusCode, wantStatus int, wantStatusName string) []string {
	t.Helper()
	texts := rtReadUntilClose(t, conn, wantCode)
	found := false
	for _, text := range texts {
		if !strings.Contains(text, `"error"`) {
			continue
		}
		got := glDecodeError(t, text)
		if got.Error.Code != wantStatus || got.Error.Status != wantStatusName {
			t.Fatalf("error frame = %+v, want code=%d status=%s (texts=%v)", got, wantStatus, wantStatusName, texts)
		}
		found = true
	}
	if !found {
		t.Fatalf("no Gemini error frame before close %d (texts=%v)", wantCode, texts)
	}
	return texts
}

// glAssertSetup 断言上游收到的首帧只有 setup.model 被改写，其它字段原样保留。
func glAssertSetup(t *testing.T, frame rtFrame, wantModel string) {
	t.Helper()
	if frame.Type != websocket.MessageText {
		t.Fatalf("setup frame type = %v, want text", frame.Type)
	}
	var got, want map[string]any
	if err := json.Unmarshal(frame.Body, &got); err != nil {
		t.Fatalf("setup frame is not JSON: %v (%s)", err, frame.Body)
	}
	original := glSetup("__service__")
	wantBody := strings.Replace(original, glQuote("__service__"), glQuote(wantModel), 1)
	if err := json.Unmarshal([]byte(wantBody), &want); err != nil {
		t.Fatalf("decode expected setup: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("setup = %s, want %s (only model rewritten)", frame.Body, wantBody)
	}
	setup, ok := got["setup"].(map[string]any)
	if !ok {
		t.Fatalf("setup object missing: %s", frame.Body)
	}
	gotModel, ok := setup["model"].(string)
	if !ok {
		t.Fatalf("setup.model is not a string: %s", frame.Body)
	}
	if gotModel != wantModel || strings.Contains(gotModel, "models/models/") {
		t.Fatalf("setup.model = %q, want %q without doubled models/ prefix", gotModel, wantModel)
	}
}

// TestGeminiLiveIngress_Auth 钉住密钥载体优先级、?key= 拒绝与 Upgrade 前 Gemini 信封状态码。
func TestGeminiLiveIngress_Auth(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	e := newGLEnv(t, hub.serve, glService, glModelID)

	// 过期密钥走既有更新接口写入过去的有效期。
	expiredToken := "sk-ag-expired-gemini-key"
	past := time.Now().Add(-time.Hour).UTC()
	if err := e.store.CreateAPIKeyWithServiceModels(ctx(), &model.APIKey{
		Name:             "expired-key",
		UserID:           e.user.ID,
		ProxyTokenHash:   model.HashToken(expiredToken),
		ProxyTokenPrefix: "sk-ag-expire",
		Enabled:          true,
		ExpiresAt:        &past,
	}, nil); err != nil {
		t.Fatalf("create expired key: %v", err)
	}

	cases := []struct {
		name       string
		headers    map[string]string
		path       string
		wantStatus int
		wantName   string
	}{
		{name: "x-goog-api-key", headers: glHeaders(e.token), wantStatus: http.StatusSwitchingProtocols},
		{name: "bearer fallback", headers: map[string]string{"Authorization": "Bearer " + e.token}, wantStatus: http.StatusSwitchingProtocols},
		{name: "x-goog-api-key beats bearer", headers: map[string]string{"x-goog-api-key": e.token, "Authorization": "Bearer sk-ag-bogus"}, wantStatus: http.StatusSwitchingProtocols},
		{name: "invalid x-goog-api-key does not fall through", headers: map[string]string{"x-goog-api-key": "sk-ag-bogus", "Authorization": "Bearer " + e.token}, wantStatus: http.StatusUnauthorized, wantName: "UNAUTHENTICATED"},
		{name: "missing key", wantStatus: http.StatusUnauthorized, wantName: "UNAUTHENTICATED"},
		{name: "invalid key", headers: glHeaders("sk-ag-bogus"), wantStatus: http.StatusUnauthorized, wantName: "UNAUTHENTICATED"},
		{name: "expired key", headers: glHeaders(expiredToken), wantStatus: http.StatusUnauthorized, wantName: "UNAUTHENTICATED"},
		{name: "key in query", path: glRoutePath + "?key=" + e.token, wantStatus: http.StatusUnauthorized, wantName: "UNAUTHENTICATED"},
		{name: "cross origin", headers: map[string]string{"x-goog-api-key": e.token, "Origin": "https://evil.example"}, wantStatus: http.StatusForbidden, wantName: "PERMISSION_DENIED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, resp, err := glDial(t, e, tc.path, tc.headers)
			if tc.wantStatus == http.StatusSwitchingProtocols {
				if err != nil {
					t.Fatalf("dial: %v (response=%+v)", err, resp)
				}
				rtCloseClient(conn)
				return
			}
			glAssertHTTPError(t, resp, tc.wantStatus, tc.wantName)
		})
	}

	// §6.8 例外口径：无 Upgrade 头、非法版本都须由入口自查后写 Gemini 400 信封。
	t.Run("plain GET without upgrade headers", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, e.server.URL+glRoutePath, nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("x-goog-api-key", e.token)
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatalf("do request: %v", err)
		}
		glAssertHTTPError(t, resp, http.StatusBadRequest, "INVALID_ARGUMENT")
	})
	t.Run("unsupported websocket version", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, e.server.URL+glRoutePath, nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("x-goog-api-key", e.token)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "12")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatalf("do request: %v", err)
		}
		glAssertHTTPError(t, resp, http.StatusBadRequest, "INVALID_ARGUMENT")
	})

	if got := hub.handshakes.Load(); got != 0 {
		t.Fatalf("upstream handshakes = %d, want 0 (auth failures must not dial upstream)", got)
	}
}

// TestGeminiLiveIngress_FirstFrame 钉住首帧 setup 校验、超时、模型不可见与准入失败错误帧。
func TestGeminiLiveIngress_FirstFrame(t *testing.T) {

	hub := newRTHub()
	e := newGLEnv(t, hub.serve, "voice/gemini", glModelID)
	// 只挂 openai-realtime 候选的下游名：原生入口必须报「无可用候选」。
	oai := newProviderModel("openai-realtime-only", e.upstream.URL+"/v1")
	oai.Protocols = []string{protocol.TypeOpenAIRealtime}
	mustCreateProviderModel(t, e.store, oai)
	svc := mustAddCandidateService(t, e.store, "oai-only", oai)
	mustBindServiceModels(t, e.store, e.key.ID, svc.ID, mustServiceModelID(t, e, "voice/gemini"))

	invalid := []struct {
		name       string
		frame      string
		binary     bool
		wantCode   websocket.StatusCode
		wantStatus int
		wantName   string
		wantText   string
	}{
		{name: "non JSON", frame: `not json`, wantCode: websocket.StatusInvalidFramePayloadData, wantStatus: http.StatusBadRequest, wantName: "INVALID_ARGUMENT"},
		{name: "not setup", frame: `{"realtimeInput":{"audio":{"data":"AA=="}}}`, wantCode: websocket.StatusInvalidFramePayloadData, wantStatus: http.StatusBadRequest, wantName: "INVALID_ARGUMENT"},
		{name: "missing model", frame: `{"setup":{"generationConfig":{}}}`, wantCode: websocket.StatusInvalidFramePayloadData, wantStatus: http.StatusBadRequest, wantName: "INVALID_ARGUMENT"},
		{name: "empty model", frame: `{"setup":{"model":"  "}}`, wantCode: websocket.StatusInvalidFramePayloadData, wantStatus: http.StatusBadRequest, wantName: "INVALID_ARGUMENT"},
		{name: "non string model", frame: `{"setup":{"model":7}}`, wantCode: websocket.StatusInvalidFramePayloadData, wantStatus: http.StatusBadRequest, wantName: "INVALID_ARGUMENT"},
		{name: "setup not object", frame: `{"setup":"gemini"}`, wantCode: websocket.StatusInvalidFramePayloadData, wantStatus: http.StatusBadRequest, wantName: "INVALID_ARGUMENT"},
		{name: "binary frame", frame: `{}`, binary: true, wantCode: websocket.StatusUnsupportedData, wantStatus: http.StatusBadRequest, wantName: "INVALID_ARGUMENT"},
		{name: "unknown model", frame: glSetup("models/does-not-exist"), wantCode: websocket.StatusPolicyViolation, wantStatus: http.StatusBadRequest, wantName: "INVALID_ARGUMENT"},
		{name: "openai realtime candidate only", frame: glSetup("oai-only"), wantCode: websocket.StatusPolicyViolation, wantStatus: http.StatusBadRequest, wantName: "INVALID_ARGUMENT", wantText: "no available upstream model"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			before := hub.handshakes.Load()
			conn, resp, err := glDial(t, e, "", glHeaders(e.token))
			if err != nil {
				t.Fatalf("dial: %v (response=%+v)", err, resp)
			}
			if tc.binary {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := conn.Write(ctx, websocket.MessageBinary, []byte(tc.frame)); err != nil {
					t.Fatalf("write binary frame: %v", err)
				}
			} else {
				glWrite(t, conn, tc.frame)
			}
			texts := glAssertFrameError(t, conn, tc.wantCode, tc.wantStatus, tc.wantName)
			if tc.wantText != "" && !strings.Contains(strings.Join(texts, " "), tc.wantText) {
				t.Fatalf("error frames = %v, want %q", texts, tc.wantText)
			}
			if got := hub.handshakes.Load(); got != before {
				t.Fatalf("upstream handshakes = %d, want %d (invalid first frame must not dial upstream)", got, before)
			}
		})
	}

	t.Run("models prefix and slash service name", func(t *testing.T) {
		before := hub.handshakes.Load()
		conn, resp, err := glDial(t, e, "", glHeaders(e.token))
		if err != nil {
			t.Fatalf("dial: %v (response=%+v)", err, resp)
		}
		glWrite(t, conn, glSetup("models/voice/gemini"))
		glAssertSetup(t, rtNextFrame(t, hub), "models/"+glModelID)
		if got := hub.handshakes.Load(); got != before+1 {
			t.Fatalf("upstream handshakes = %d, want %d (valid setup must dial upstream once)", got, before+1)
		}
		rtCloseClient(conn)
	})

	t.Run("setup timeout", func(t *testing.T) {
		// 首帧超时用包内可调常量缩短；用例期间网关无其它会话在等待首帧。
		old := provider.RealtimeGeminiSetupTimeout
		provider.RealtimeGeminiSetupTimeout = 120 * time.Millisecond
		t.Cleanup(func() { provider.RealtimeGeminiSetupTimeout = old })
		before := hub.handshakes.Load()
		conn, resp, err := glDial(t, e, "", glHeaders(e.token))
		if err != nil {
			t.Fatalf("dial: %v (response=%+v)", err, resp)
		}
		glAssertFrameError(t, conn, websocket.StatusInvalidFramePayloadData, http.StatusBadRequest, "INVALID_ARGUMENT")
		if got := hub.handshakes.Load(); got != before {
			t.Fatalf("upstream handshakes = %d, want %d (setup timeout must not dial upstream)", got, before)
		}
	})
}

// mustServiceModelID 取下游名的 ID，便于把多个下游名绑定到同一密钥。
func mustServiceModelID(t *testing.T, e *glEnv, name string) uint {
	t.Helper()
	svc, err := e.store.GetServiceModelByNameKey(ctx(), model.NormalizeServiceModelName(name))
	if err != nil {
		t.Fatalf("get service model %q: %v", name, err)
	}
	return svc.ID
}

// TestGeminiLiveIngress_SetupRewrite 钉住 setup.model 改写为上游 ModelID 且不出现双前缀。
func TestGeminiLiveIngress_SetupRewrite(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	e := newGLEnv(t, hub.serve, glService, "models/publisher/gemini-live")

	conn, resp, err := glDial(t, e, "", glHeaders(e.token))
	if err != nil {
		t.Fatalf("dial: %v (response=%+v)", err, resp)
	}
	glWrite(t, conn, glSetup("models/"+glService))
	glAssertSetup(t, rtNextFrame(t, hub), "models/publisher/gemini-live")
	rtCloseClient(conn)
}

// TestGeminiLiveIngress_Passthrough 钉住双向帧原样转发、上游握手头与候选协议隔离。
func TestGeminiLiveIngress_Passthrough(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	e := newGLEnv(t, hub.serve, glService, glModelID)
	conn, resp, err := glDial(t, e, "", glHeaders(e.token))
	if err != nil {
		t.Fatalf("dial: %v (response=%+v)", err, resp)
	}
	if got := resp.Header.Get("X-AIGate-Routed-Model"); got != "" {
		t.Fatalf("X-AIGate-Routed-Model = %q, want empty", got)
	}
	glWrite(t, conn, glSetup(glService))
	glAssertSetup(t, rtNextFrame(t, hub), "models/"+glModelID)

	// 客户端帧逐字转发（setup 之后的帧不改写）。
	clientFrames := []string{
		`{"realtimeInput":{"audio":{"mimeType":"audio/pcm;rate=24000","data":"AAECAw=="}}}`,
		`{"clientContent":{"turns":[{"role":"user","parts":[{"text":"hello"}]}],"turnComplete":true}}`,
		`{"toolResponse":{"functionResponses":[{"id":"call-1","response":{"ok":true}}]}}`,
	}
	for _, f := range clientFrames {
		glWrite(t, conn, f)
	}
	for i, want := range clientFrames {
		got := rtNextFrame(t, hub)
		if got.Type != websocket.MessageText || string(got.Body) != want {
			t.Fatalf("client frame %d = %s (type=%v), want %s", i, got.Body, got.Type, want)
		}
	}

	// 上游帧逐字转发到客户端。
	upstreamFrames := []string{
		`{"setupComplete":{}}`,
		`{"serverContent":{"modelTurn":{"parts":[{"text":"hi"}]},"turnComplete":true}}`,
		`{"toolCall":{"functionCalls":[{"name":"lookup","args":{}}]}}`,
		`{"usageMetadata":{"promptTokenCount":11,"responseTokenCount":7,"totalTokenCount":18}}`,
		`{"sessionResumptionUpdate":{"newHandle":"handle-1","resumable":true}}`,
		`{"goAway":{"timeLeft":"10s"}}`,
	}
	for _, f := range upstreamFrames {
		hub.toClient <- []byte(f)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for i, want := range upstreamFrames {
		typ, b, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read upstream frame %d: %v", i, err)
		}
		if typ != websocket.MessageText || string(b) != want {
			t.Fatalf("upstream frame %d = %s (type=%v), want %s", i, b, typ, want)
		}
	}

	// 上游握手只走 gemini-live 路径与供应商凭据，客户端密钥不转发、URL 不含密钥。
	if got := e.rec.Path(); got != glRoutePath {
		t.Fatalf("upstream path = %q, want %q", got, glRoutePath)
	}
	if got := e.rec.Header("X-Goog-Api-Key"); got != testUpstreamSecret {
		t.Fatalf("upstream X-Goog-Api-Key = %q, want %q", got, testUpstreamSecret)
	}
	if got := e.rec.Header("Authorization"); got != "" {
		t.Fatalf("upstream Authorization = %q, want empty", got)
	}
	if got := e.rec.Calls(); got != 1 {
		t.Fatalf("upstream handshakes = %d, want 1 (no session-level fallback)", got)
	}
	if got := hub.handshakes.Load(); got != 1 {
		t.Fatalf("fake upstream handshakes = %d, want 1", got)
	}
	rtCloseClient(conn)
}

// TestGeminiLiveIngress_AdmissionFailure 钉住准入失败在 Upgrade 后写 Gemini 错误帧并关闭。
func TestGeminiLiveIngress_AdmissionFailure(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	e := newGLEnvWithLimiter(t, hub.serve, glService, glModelID, ratelimit.NewMemory())
	mustSetKeyRateLimits(t, e.store, e.key.ID, 1, 0)

	// 第一个会话占用唯一的 rpm 名额；它正常结束后第二个会话在准入阶段被拒。
	first, resp, err := glDial(t, e, "", glHeaders(e.token))
	if err != nil {
		t.Fatalf("first dial: %v (response=%+v)", err, resp)
	}
	glWrite(t, first, glSetup(glService))
	glAssertSetup(t, rtNextFrame(t, hub), "models/"+glModelID)
	rtCloseClient(first)

	second, resp, err := glDial(t, e, "", glHeaders(e.token))
	if err != nil {
		t.Fatalf("second dial: %v (response=%+v)", err, resp)
	}
	glWrite(t, second, glSetup(glService))
	glAssertFrameError(t, second, websocket.StatusPolicyViolation, http.StatusTooManyRequests, "RESOURCE_EXHAUSTED")
	if got := hub.handshakes.Load(); got != 1 {
		t.Fatalf("upstream handshakes = %d, want 1 (admission failure must not dial upstream)", got)
	}
}

// TestGeminiLiveIngress_UpstreamFailures 钉住上游握手拒绝与 101 后异常关闭按上游故障口径
// 处理：脱敏错误帧 + 1011 关闭码、不回显原始关闭原因、不换候选。
func TestGeminiLiveIngress_UpstreamFailures(t *testing.T) {
	t.Parallel()

	t.Run("handshake rejection", func(t *testing.T) {
		e := newGLEnv(t, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "upstream denied", http.StatusUnauthorized)
		}, glService, glModelID)
		conn, resp, err := glDial(t, e, "", glHeaders(e.token))
		if err != nil {
			t.Fatalf("dial: %v (response=%+v)", err, resp)
		}
		glWrite(t, conn, glSetup(glService))
		glAssertFrameError(t, conn, websocket.StatusInternalError, http.StatusBadGateway, "UNAVAILABLE")
		if got := e.rec.Calls(); got != 1 {
			t.Fatalf("upstream handshakes = %d, want 1 (no session-level fallback)", got)
		}
	})

	t.Run("policy close after 101 is sanitized", func(t *testing.T) {
		const rawReason = "upstream-secret-reason"
		e := newGLEnv(t, func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
			_ = conn.Close(websocket.StatusPolicyViolation, rawReason)
		}, glService, glModelID)
		conn, resp, err := glDial(t, e, "", glHeaders(e.token))
		if err != nil {
			t.Fatalf("dial: %v (response=%+v)", err, resp)
		}
		glWrite(t, conn, glSetup(glService))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var texts []string
		for {
			_, b, err := conn.Read(ctx)
			if err == nil {
				texts = append(texts, string(b))
				continue
			}
			if code := websocket.CloseStatus(err); code != websocket.StatusInternalError {
				t.Fatalf("close code = %d, want 1011 (error=%v, texts=%v)", code, err, texts)
			}
			if strings.Contains(err.Error(), rawReason) {
				t.Fatalf("close error leaks upstream reason: %v", err)
			}
			break
		}
		found := false
		for _, text := range texts {
			if !strings.Contains(text, `"error"`) {
				continue
			}
			got := glDecodeError(t, text)
			if got.Error.Code != http.StatusBadGateway || got.Error.Status != "UNAVAILABLE" {
				t.Fatalf("error frame = %+v, want 502 UNAVAILABLE", got)
			}
			found = true
		}
		if !found {
			t.Fatalf("no Gemini error frame before 1011 close (texts=%v)", texts)
		}
		if got := e.rec.Calls(); got != 1 {
			t.Fatalf("upstream handshakes = %d, want 1 (no session-level fallback)", got)
		}
	})
}
