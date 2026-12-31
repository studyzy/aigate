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

// 本文件以黑盒方式钉住 OpenAI Realtime WebSocket 入口：Upgrade 前的鉴权/Origin/信封、
// 密钥子协议不回显、原生直通帧、帧类型与大小边界、上游握手失败不换候选。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
)

const (
	rtKeySubprotocolPrefix = "openai-insecure-api-key."
	rtModelName            = "rt-openai"
)

// rtFrame 是假上游收到的一帧，用于断言原样转发。
type rtFrame struct {
	Type websocket.MessageType
	Body []byte
}

// rtHub 是假 openai-realtime 上游：记录收到的帧、按测试指令向客户端发帧。
type rtHub struct {
	received   chan rtFrame
	toClient   chan []byte
	readLimit  int64
	handshakes atomic.Int64
}

func newRTHub() *rtHub {
	return &rtHub{
		received: make(chan rtFrame, 32),
		toClient: make(chan []byte, 32),
		// 在构造时同步取一次包内可调上限，避免假上游 goroutine 与用例改写该变量并发读写。
		readLimit: provider.RealtimeMaxMessageBytes,
	}
}

// serve 接受一次握手并起读写循环；退出时取消连接 ctx、CloseNow 保证不泄漏 goroutine。
func (h *rtHub) serve(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	h.handshakes.Add(1)
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	defer conn.CloseNow()
	conn.SetReadLimit(h.readLimit)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case frame := <-h.toClient:
				if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
					return
				}
			}
		}
	}()
	for {
		typ, b, err := conn.Read(ctx)
		if err != nil {
			return
		}
		select {
		case h.received <- rtFrame{Type: typ, Body: append([]byte(nil), b...)}:
		case <-ctx.Done():
			return
		}
	}
}

// rtEnv 是被测网关 + 一条 openai-realtime 上游与密钥的最小夹具。
type rtEnv struct {
	*env
	modelName string
	token     string
	key       *model.APIKey
	pm        *model.AIModel
}

func newRTEnv(t *testing.T, respond func(http.ResponseWriter, *http.Request)) *rtEnv {
	t.Helper()
	e := newEnv(t, respond)
	pm := newProviderModel(rtModelName, e.upstream.URL+"/v1")
	pm.Protocols = []string{protocol.TypeOpenAIRealtime}
	mustCreateProviderModel(t, e.store, pm)
	key, token := mustCreateKey(t, e.store, e.user.ID, -1, primary(pm.ID, 0))
	return &rtEnv{env: e, modelName: pm.ModelID, token: token, key: key, pm: pm}
}

func rtPath(t *testing.T, name string) string {
	t.Helper()
	return "/v1/realtime?model=" + url.QueryEscape(name)
}

func rtDialOptions(headers map[string]string, subprotocols ...string) *websocket.DialOptions {
	header := make(http.Header)
	for k, v := range headers {
		header.Set(k, v)
	}
	return &websocket.DialOptions{HTTPHeader: header, Subprotocols: subprotocols}
}

// rtDial 经真实网络栈完成一次客户端握手；ctx 只约束握手，不约束后续会话。
func rtDial(t *testing.T, e *env, path string, opts *websocket.DialOptions) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.server.URL, "http")+path, opts)
}

// rtCloseClient 让客户端正常结束会话，便于后续断言 goroutine 回收。
func rtCloseClient(conn *websocket.Conn) {
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

type rtErrorEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    int    `json:"code"`
	} `json:"error"`
}

// assertRTEnvelope 断言 Upgrade 前错误是 OpenAI 错误信封而非库自带的 text/plain。
func assertRTEnvelope(t *testing.T, resp *http.Response, wantStatus int) rtErrorEnvelope {
	t.Helper()
	var body rtErrorEnvelope
	raw := readBody(t, resp)
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d (body=%s)", resp.StatusCode, wantStatus, raw)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json (body=%s)", ct, raw)
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode error envelope: %v (body=%s)", err, raw)
	}
	if body.Error.Message == "" || body.Error.Type != "error" || body.Error.Code != wantStatus {
		t.Fatalf("error envelope = %+v (body=%s), want message/type=error/code=%d", body, raw, wantStatus)
	}
	return body
}

// rtReadUntilClose 读到指定关闭码为止，返回期间收到的文本帧。
func rtReadUntilClose(t *testing.T, conn *websocket.Conn, want websocket.StatusCode) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var texts []string
	for i := 0; i < 4; i++ {
		_, b, err := conn.Read(ctx)
		if err != nil {
			if code := websocket.CloseStatus(err); code == want {
				return texts
			}
			t.Fatalf("read error = %v, want close code %d (texts=%v)", err, want, texts)
		}
		texts = append(texts, string(b))
	}
	t.Fatalf("no close frame with code %d after texts %v", want, texts)
	return nil
}

// rtAssertNoGoroutineLeak 在会话结束后等待 goroutine 回收，避免桥接/pump 悬挂。
func rtAssertNoGoroutineLeak(t *testing.T, baseline int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := runtime.NumGoroutine()
		if got <= baseline+8 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutines = %d, want <= %d (baseline %d)", got, baseline+8, baseline)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// rtNextFrame 从假上游取下一帧。
func rtNextFrame(t *testing.T, h *rtHub) rtFrame {
	t.Helper()
	select {
	case f := <-h.received:
		return f
	case <-time.After(5 * time.Second):
		t.Fatal("upstream did not receive frame")
		return rtFrame{}
	}
}

// TestRealtimeIngress_AuthCarriers 钉住三种密钥载体、优先级、失败状态码与 Upgrade 前信封。
func TestRealtimeIngress_AuthCarriers(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	rt := newRTEnv(t, hub.serve)

	// 过期密钥：经既有更新接口写入过去的有效期，走现有校验链。
	expiredToken := "sk-ag-expired-token"
	past := time.Now().Add(-time.Hour).UTC()
	if err := rt.store.CreateAPIKeyWithServiceModels(ctx(), &model.APIKey{
		Name:             "expired-key",
		UserID:           rt.user.ID,
		ProxyTokenHash:   model.HashToken(expiredToken),
		ProxyTokenPrefix: "sk-ag-expire",
		Enabled:          true,
		ExpiresAt:        &past,
	}, nil); err != nil {
		t.Fatalf("create expired key: %v", err)
	}
	// 存在但未绑定密钥的下游名：必须按「无权」拒绝。
	mustAddCandidateService(t, rt.store, "unbound-rt", rt.pm)

	valid := map[string]string{"Authorization": "Bearer " + rt.token}
	cases := []struct {
		name        string
		headers     map[string]string
		subprotocol string
		path        string
		wantStatus  int
	}{
		{name: "authorization bearer", headers: valid, wantStatus: http.StatusSwitchingProtocols},
		{name: "api-key header", headers: map[string]string{"api-key": rt.token}, wantStatus: http.StatusSwitchingProtocols},
		{name: "key subprotocol only", subprotocol: rtKeySubprotocolPrefix + rt.token, wantStatus: http.StatusSwitchingProtocols},
		{name: "mixed-case key subprotocol", subprotocol: "OpenAI-Insecure-API-Key." + rt.token, wantStatus: http.StatusSwitchingProtocols},
		{name: "bearer beats api-key", headers: map[string]string{"Authorization": "Bearer " + rt.token, "api-key": "sk-ag-bogus"}, wantStatus: http.StatusSwitchingProtocols},
		{name: "api-key beats key subprotocol", headers: map[string]string{"api-key": rt.token}, subprotocol: rtKeySubprotocolPrefix + "sk-ag-bogus", wantStatus: http.StatusSwitchingProtocols},
		{name: "invalid bearer does not fall through", headers: map[string]string{"Authorization": "Bearer sk-ag-bogus", "api-key": rt.token}, wantStatus: http.StatusUnauthorized},
		{name: "missing key", wantStatus: http.StatusUnauthorized},
		{name: "invalid key", headers: map[string]string{"Authorization": "Bearer sk-ag-bogus"}, wantStatus: http.StatusUnauthorized},
		{name: "expired key", headers: map[string]string{"Authorization": "Bearer " + expiredToken}, wantStatus: http.StatusUnauthorized},
		{name: "model not allowed", headers: valid, path: "/v1/realtime?model=unbound-rt", wantStatus: http.StatusForbidden},
		{name: "unknown model", headers: valid, path: "/v1/realtime?model=does-not-exist", wantStatus: http.StatusBadRequest},
		{name: "missing model", headers: valid, path: "/v1/realtime", wantStatus: http.StatusBadRequest},
		{name: "key in query", path: "/v1/realtime?model=" + rtModelName + "&key=" + rt.token, wantStatus: http.StatusUnauthorized},
		{name: "api_key in query", path: "/v1/realtime?model=" + rtModelName + "&api_key=" + rt.token, wantStatus: http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.path
			if path == "" {
				path = rtPath(t, rt.modelName)
			}
			var subprotocols []string
			if tc.subprotocol != "" {
				subprotocols = []string{tc.subprotocol}
			}
			conn, resp, err := rtDial(t, rt.env, path, rtDialOptions(tc.headers, subprotocols...))
			if tc.wantStatus == http.StatusSwitchingProtocols {
				if err != nil {
					t.Fatalf("dial: %v (response=%+v)", err, resp)
				}
				if resp.StatusCode != http.StatusSwitchingProtocols {
					t.Fatalf("status = %d, want 101", resp.StatusCode)
				}
				rtCloseClient(conn)
				return
			}
			if resp == nil {
				t.Fatalf("dial error = %v, want HTTP %d", err, tc.wantStatus)
			}
			assertRTEnvelope(t, resp, tc.wantStatus)
		})
	}

	t.Run("plain GET without upgrade headers", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, rt.server.URL+rtPath(t, rt.modelName), nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+rt.token)
		resp, err := rt.client.Do(req)
		if err != nil {
			t.Fatalf("do request: %v", err)
		}
		body := assertRTEnvelope(t, resp, http.StatusBadRequest)
		if !strings.Contains(strings.ToLower(body.Error.Message), "websocket") {
			t.Fatalf("message = %q, want WebSocket upgrade hint", body.Error.Message)
		}
	})
}

// TestRealtimeIngress_KeySubprotocolNotEchoed（Review Focus 3）：密钥子协议绝不回显，
// 同时提供其它子协议时只回显第一个非密钥项。
func TestRealtimeIngress_KeySubprotocolNotEchoed(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	rt := newRTEnv(t, hub.serve)
	cases := []struct {
		name         string
		headers      map[string]string
		subprotocols []string
		want         string
	}{
		{name: "key only", subprotocols: []string{rtKeySubprotocolPrefix + rt.token}, want: ""},
		{name: "key plus others", subprotocols: []string{rtKeySubprotocolPrefix + rt.token, "realtime-v1", "chat-v2"}, want: "realtime-v1"},
		{name: "uppercase key only", subprotocols: []string{"OPENAI-INSECURE-API-KEY." + rt.token}, want: ""},
		{name: "mixed-case key plus bearer", headers: map[string]string{"Authorization": "Bearer " + rt.token}, subprotocols: []string{"OpenAI-Insecure-API-Key." + rt.token, "realtime-v1"}, want: "realtime-v1"},
		{name: "mixed-case key plus others", subprotocols: []string{"OpenAI-Insecure-API-Key." + rt.token, "realtime-v1", "chat-v2"}, want: "realtime-v1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, resp, err := rtDial(t, rt.env, rtPath(t, rt.modelName),
				rtDialOptions(tc.headers, tc.subprotocols...))
			if err != nil {
				t.Fatalf("dial: %v (response=%+v)", err, resp)
			}
			if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != tc.want {
				t.Fatalf("Sec-WebSocket-Protocol = %q, want %q", got, tc.want)
			}
			for _, values := range resp.Header {
				for _, v := range values {
					if strings.Contains(v, rt.token) ||
						strings.Contains(strings.ToLower(v), strings.ToLower(rtKeySubprotocolPrefix)) {
						t.Fatalf("handshake response leaks key subprotocol in header value %q", v)
					}
				}
			}
			if got := resp.Header.Get("X-AIGate-Routed-Model"); got != "" {
				t.Fatalf("X-AIGate-Routed-Model = %q, want empty", got)
			}
			rtCloseClient(conn)
		})
	}
}

// TestRealtimeIngress_Origin：无 Origin / 同源放行，跨源在 Accept 前按信封 403。
func TestRealtimeIngress_Origin(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	rt := newRTEnv(t, hub.serve)
	host := strings.TrimPrefix(rt.server.URL, "http://")
	cases := []struct {
		name       string
		origin     string
		wantStatus int
	}{
		{name: "no origin", wantStatus: http.StatusSwitchingProtocols},
		{name: "same origin", origin: "http://" + host, wantStatus: http.StatusSwitchingProtocols},
		{name: "cross origin", origin: "https://evil.example", wantStatus: http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers := map[string]string{"Authorization": "Bearer " + rt.token}
			if tc.origin != "" {
				headers["Origin"] = tc.origin
			}
			conn, resp, err := rtDial(t, rt.env, rtPath(t, rt.modelName), rtDialOptions(headers))
			if tc.wantStatus == http.StatusSwitchingProtocols {
				if err != nil {
					t.Fatalf("dial: %v (response=%+v)", err, resp)
				}
				rtCloseClient(conn)
				return
			}
			if resp == nil {
				t.Fatalf("dial error = %v, want HTTP 403", err)
			}
			assertRTEnvelope(t, resp, http.StatusForbidden)
		})
	}
	if got := hub.handshakes.Load(); got != 2 {
		t.Fatalf("upstream handshakes = %d, want 2 (cross origin must not dial upstream)", got)
	}
}

// TestRealtimePassthrough_Frames 钉住双向原样往返、session.update 的 model 删除与鉴权头替换。
func TestRealtimePassthrough_Frames(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	rt := newRTEnv(t, hub.serve)
	headers := map[string]string{
		"Authorization": "Bearer " + rt.token,
		"api-key":       rt.token,
		"OpenAI-Beta":   "realtime=v1",
	}
	conn, resp, err := rtDial(t, rt.env, rtPath(t, rt.modelName), rtDialOptions(headers))
	if err != nil {
		t.Fatalf("dial: %v (response=%+v)", err, resp)
	}
	if got := resp.Header.Get("X-AIGate-Routed-Model"); got != "" {
		t.Fatalf("X-AIGate-Routed-Model = %q, want empty", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	frames := []string{
		`{"type":"session.update","model":"client-chosen","session":{"model":"client-chosen","voice":"alloy"},"extra":7}`,
		`{"type":"input_audio_buffer.append","audio":"AAAA"}`,
		`{"type":"conversation.item.create","item":{"type":"message","role":"user"}}`,
	}
	for _, f := range frames {
		if err := conn.Write(ctx, websocket.MessageText, []byte(f)); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}
	for i := range frames {
		got := rtNextFrame(t, hub)
		if got.Type != websocket.MessageText {
			t.Fatalf("frame %d type = %v, want text", i, got.Type)
		}
		if i == 0 {
			var obj map[string]any
			if err := json.Unmarshal(got.Body, &obj); err != nil {
				t.Fatalf("session.update is not JSON: %v", err)
			}
			if _, ok := obj["model"]; ok {
				t.Fatalf("top-level model survived: %s", got.Body)
			}
			session, ok := obj["session"].(map[string]any)
			if !ok {
				t.Fatalf("session object missing: %s", got.Body)
			}
			if _, ok := session["model"]; ok {
				t.Fatalf("session.model survived: %s", got.Body)
			}
			if session["voice"] != "alloy" || obj["extra"] != float64(7) {
				t.Fatalf("session.update lost unrelated fields: %s", got.Body)
			}
			continue
		}
		if string(got.Body) != frames[i] {
			t.Fatalf("frame %d = %q, want %q", i, got.Body, frames[i])
		}
	}

	upstreamFrames := []string{
		`{"type":"session.created","session":{"id":"s-1"}}`,
		`{"type":"response.done","response":{"usage":{"input_tokens":3,"output_tokens":2}}}`,
	}
	for _, f := range upstreamFrames {
		hub.toClient <- []byte(f)
	}
	for i := range upstreamFrames {
		typ, b, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read client frame %d: %v", i, err)
		}
		if typ != websocket.MessageText || string(b) != upstreamFrames[i] {
			t.Fatalf("client frame %d = (%v, %q), want (text, %q)", i, typ, b, upstreamFrames[i])
		}
	}

	if got := rt.rec.Calls(); got != 1 {
		t.Fatalf("upstream handshakes = %d, want 1", got)
	}
	if got := rt.rec.Path(); got != "/v1/realtime" {
		t.Fatalf("upstream path = %q, want /v1/realtime", got)
	}
	if got := rt.rec.Header("Authorization"); got != "Bearer "+testUpstreamSecret {
		t.Fatalf("upstream Authorization = %q, want Bearer %q", got, testUpstreamSecret)
	}
	for _, header := range []string{"api-key", "OpenAI-Beta", "X-Goog-Api-Key"} {
		if got := rt.rec.Header(header); got != "" {
			t.Fatalf("upstream %s = %q, want empty", header, got)
		}
	}
	rtCloseClient(conn)
}

// TestRealtimeSession_BinaryAndOversizeFrames（Review Focus 4）：1003/1009 关闭、正常文本帧不受影响。
func TestRealtimeSession_BinaryAndOversizeFrames(t *testing.T) {

	t.Run("binary frame closes 1003", func(t *testing.T) {
		hub := newRTHub()
		rt := newRTEnv(t, hub.serve)
		baseline := runtime.NumGoroutine()
		conn, _, err := rtDial(t, rt.env, rtPath(t, rt.modelName),
			rtDialOptions(map[string]string{"Authorization": "Bearer " + rt.token}))
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Write(ctx, websocket.MessageBinary, []byte("binary-payload")); err != nil {
			t.Fatalf("write binary: %v", err)
		}
		texts := rtReadUntilClose(t, conn, websocket.StatusUnsupportedData)
		if len(texts) == 0 || !strings.Contains(texts[0], `"type":"error"`) {
			t.Fatalf("texts = %v, want an OpenAI error event before close", texts)
		}
		select {
		case <-hub.received:
			t.Fatal("binary frame must not reach upstream")
		case <-time.After(100 * time.Millisecond):
		}
		rtAssertNoGoroutineLeak(t, baseline)
	})

	t.Run("oversize frame closes 1009", func(t *testing.T) {
		hub := newRTHub()
		rt := newRTEnv(t, hub.serve)
		baseline := runtime.NumGoroutine()
		conn, _, err := rtDial(t, rt.env, rtPath(t, rt.modelName),
			rtDialOptions(map[string]string{"Authorization": "Bearer " + rt.token}))
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		oversize := `{"audio":"` + strings.Repeat("A", int(provider.RealtimeMaxMessageBytes)+1024) + `"}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(oversize)); err != nil {
			t.Fatalf("write oversize frame: %v", err)
		}
		rtReadUntilClose(t, conn, websocket.StatusMessageTooBig)
		select {
		case <-hub.received:
			t.Fatal("oversize frame must not reach upstream")
		case <-time.After(100 * time.Millisecond):
		}
		rtAssertNoGoroutineLeak(t, baseline)
	})

	t.Run("normal text frames unaffected", func(t *testing.T) {
		hub := newRTHub()
		rt := newRTEnv(t, hub.serve)
		conn, _, err := rtDial(t, rt.env, rtPath(t, rt.modelName),
			rtDialOptions(map[string]string{"Authorization": "Bearer " + rt.token}))
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		frame := `{"type":"input_audio_buffer.commit"}`
		if err := conn.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
			t.Fatalf("write frame: %v", err)
		}
		if got := rtNextFrame(t, hub); string(got.Body) != frame {
			t.Fatalf("upstream frame = %q, want %q", got.Body, frame)
		}
		hub.toClient <- []byte(`{"type":"session.updated"}`)
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatalf("read after normal frame: %v", err)
		}
		rtCloseClient(conn)
	})
}

// TestRealtimeIngress_NoFallback：上游握手失败发 OpenAI error 事件后 1011 关闭，不换候选。
func TestRealtimeIngress_NoFallback(t *testing.T) {
	t.Parallel()

	rt := newRTEnv(t, respondConstantJSON(http.StatusUnauthorized, `{"error":"upstream-secret-denied"}`))
	// 同一下游名再挂一条同协议候选：若实现走了 fallback 链，上游 mock 会收到第二次握手。
	second := newProviderModel("rt-openai-second", rt.upstream.URL+"/v1")
	second.Protocols = []string{protocol.TypeOpenAIRealtime}
	mustCreateProviderModel(t, rt.store, second)
	svc, err := rt.store.GetServiceModelByNameKey(ctx(), model.NormalizeServiceModelName(rt.modelName))
	if err != nil {
		t.Fatalf("get service model: %v", err)
	}
	mustAddTarget(t, rt.store, svc.ID, second.ID, 1)

	conn, resp, err := rtDial(t, rt.env, rtPath(t, rt.modelName),
		rtDialOptions(map[string]string{"Authorization": "Bearer " + rt.token}))
	if err != nil {
		t.Fatalf("client handshake must succeed before upstream dial: %v (response=%+v)", err, resp)
	}
	texts := rtReadUntilClose(t, conn, websocket.StatusInternalError)
	if len(texts) == 0 || !strings.Contains(texts[0], `"type":"error"`) {
		t.Fatalf("texts = %v, want an OpenAI error event before close", texts)
	}
	if strings.Contains(strings.Join(texts, " "), "upstream-secret-denied") {
		t.Fatalf("error event leaks upstream response body: %v", texts)
	}
	if got := rt.rec.Calls(); got != 1 {
		t.Fatalf("upstream handshakes = %d, want exactly one (no fallback)", got)
	}
}
