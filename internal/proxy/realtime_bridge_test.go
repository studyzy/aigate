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

// 黑盒集成测试：假 gemini-live WebSocket 上游 + OpenAI Realtime 客户端，
// 经测试内的帧循环驱动桥接对外方法，断言真实网络往返中的事件序列与用量归属。
// 生产会话循环接线由后续任务完成，本文件不依赖桥接内部字段。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/tencentcloud/aigate/internal/provider"
	"github.com/tencentcloud/aigate/internal/proxy"
)

const bridgeIntegrationModel = "gemini-live-test"

// bridgeTestHarness 是测试内的会话循环：客户端 → 桥接 → 假上游，反向同理。
type bridgeTestHarness struct {
	server  *httptest.Server
	usage   chan provider.Usage
	stopped chan error
}

// newBridgeTestHarness 起一个 OpenAI 客户端可连接的 WS 服务，内部持有桥接状态机。
func newBridgeTestHarness(t *testing.T, upstream *websocket.Conn, mode provider.RealtimeUsageMode) *bridgeTestHarness {
	t.Helper()
	h := &bridgeTestHarness{
		usage:   make(chan provider.Usage, 1),
		stopped: make(chan error, 4),
	}
	b := proxy.NewRealtimeBridge(bridgeIntegrationModel, mode, provider.RealtimeBridgeBufferBytes)
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
		defer cancel()
		defer client.CloseNow()
		defer upstream.CloseNow()

		writeUp := func(frame []byte) bool {
			if err := upstream.Write(ctx, websocket.MessageText, frame); err != nil {
				return false
			}
			return true
		}
		writeClient := func(frame []byte) bool {
			if err := client.Write(ctx, websocket.MessageText, frame); err != nil {
				return false
			}
			return true
		}
		// 上游 → 客户端：转换、冲刷缓冲。
		go func() {
			for {
				_, frame, err := upstream.Read(ctx)
				if err != nil {
					for _, event := range b.UpstreamClosed() {
						if !writeClient(event) {
							break
						}
					}
					select {
					case h.stopped <- err:
					default:
					}
					return
				}
				events, bridgeErr := b.UpstreamFrame(frame)
				for _, event := range events {
					if !writeClient(event) {
						return
					}
				}
				for _, msg := range b.DrainUpstream() {
					if !writeUp(msg) {
						return
					}
				}
				if bridgeErr != nil {
					select {
					case h.stopped <- bridgeErr:
					default:
					}
					return
				}
			}
		}()
		// 客户端 → 上游：setup、转换后的消息、本地事件。
		for {
			_, frame, err := client.Read(ctx)
			if err != nil {
				select {
				case h.usage <- b.Usage():
				default:
				}
				return
			}
			setup, upstreamFrames, clientFrames, bridgeErr := b.ClientFrame(frame)
			if setup != nil && !writeUp(setup) {
				return
			}
			for _, msg := range upstreamFrames {
				if !writeUp(msg) {
					return
				}
			}
			for _, event := range clientFrames {
				if !writeClient(event) {
					return
				}
			}
			if bridgeErr != nil {
				select {
				case h.usage <- b.Usage():
				default:
				}
				select {
				case h.stopped <- bridgeErr:
				default:
				}
				return
			}
		}
	}))
	t.Cleanup(h.server.Close)
	return h
}

// bridgeWaitEvent 读到指定类型事件并返回其 JSON 对象。
func bridgeWaitEvent(t *testing.T, conn *websocket.Conn, typ string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	for i := 0; i < 64; i++ {
		_, frame, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read %s: %v", typ, err)
		}
		var obj map[string]any
		if err := json.Unmarshal(frame, &obj); err != nil {
			t.Fatalf("decode event %q: %v", frame, err)
		}
		if obj["type"] == typ {
			return obj
		}
	}
	t.Fatalf("event %q not received", typ)
	return nil
}

func bridgeUpstreamObject(t *testing.T, hub *rtHub) map[string]any {
	t.Helper()
	f := rtNextFrame(t, hub)
	var obj map[string]any
	if err := json.Unmarshal(f.Body, &obj); err != nil {
		t.Fatalf("invalid upstream frame %q: %v", f.Body, err)
	}
	return obj
}

func bridgePCMData(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func bridgeWSURL(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

// TestRealtimeBridge_Integration 用真实 WebSocket 往返验证 setup 唯一、包装链、
// 音频/文本/工具调用往返、本地取消与用量归属（按注入的累计口径）。
func TestRealtimeBridge_Integration(t *testing.T) {

	hub := newRTHub()
	fakeUpstream := httptest.NewServer(http.HandlerFunc(hub.serve))
	defer fakeUpstream.Close()

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer dialCancel()
	upstreamConn, _, err := websocket.Dial(dialCtx, bridgeWSURL(t, fakeUpstream), nil)
	if err != nil {
		t.Fatalf("dial fake upstream: %v", err)
	}
	harness := newBridgeTestHarness(t, upstreamConn, provider.RealtimeUsageCumulative)
	client, _, err := websocket.Dial(dialCtx, bridgeWSURL(t, harness.server), nil)
	if err != nil {
		t.Fatalf("dial bridge harness: %v", err)
	}
	defer rtCloseClient(client)

	write := func(frame string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := client.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
			t.Fatalf("write client frame: %v", err)
		}
	}
	push := func(frame string) {
		t.Helper()
		select {
		case hub.toClient <- []byte(frame):
		case <-time.After(5 * time.Second):
			t.Fatal("fake upstream send channel blocked")
		}
	}

	// 1. 首帧 session.update（纯文本可执行路径）→ 唯一 setup。
	write(`{"type":"session.update","session":{"model":"ignored-client-model","turn_detection":null}}`)
	setup := bridgeUpstreamObject(t, hub)
	setupObj, ok := setup["setup"].(map[string]any)
	if !ok {
		t.Fatalf("first upstream frame is not setup: %v", setup)
	}
	if setupObj["model"] != "models/"+bridgeIntegrationModel {
		t.Fatalf("setup.model = %v", setupObj["model"])
	}
	aad := setupObj["realtimeInputConfig"].(map[string]any)["automaticActivityDetection"].(map[string]any)
	if aad["disabled"] != true {
		t.Fatalf("automaticActivityDetection = %v", aad)
	}
	created := bridgeWaitEvent(t, client, "session.created")
	createdSession, ok := created["session"].(map[string]any)
	if !ok {
		t.Fatalf("session.created has no session object: %v", created)
	}
	if createdSession["object"] != "realtime.session" || createdSession["id"] == "" ||
		createdSession["model"] != "ignored-client-model" {
		t.Fatalf("session.created.session = %v (must not echo upstream model)", createdSession)
	}
	if _, flat := created["id"]; flat {
		t.Fatalf("session.created must not flatten session fields: %v", created)
	}

	// 2. setupComplete 确认配置，不重复 session.created。
	push(`{"setupComplete":{}}`)
	updated := bridgeWaitEvent(t, client, "session.updated")
	updatedSession, ok := updated["session"].(map[string]any)
	if !ok || updatedSession["object"] != "realtime.session" || updatedSession["id"] != createdSession["id"] {
		t.Fatalf("session.updated = %v, want GA session object with same id", updated)
	}

	// 3. 用户输入文本 → conversation.item.added + clientContent。
	write(`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`)
	content := bridgeUpstreamObject(t, hub)
	cc := content["clientContent"].(map[string]any)
	if cc["turnComplete"] != true {
		t.Fatalf("clientContent = %v", cc)
	}
	added := bridgeWaitEvent(t, client, "conversation.item.added")
	if added["item"] == nil {
		t.Fatalf("conversation.item.added = %v", added)
	}

	// 4. 音频输入往返（PCM16 24kHz base64，不转码），手动检测模式下由 activityStart 包住。
	audio := bridgePCMData("pcm-payload")
	write(`{"type":"input_audio_buffer.append","audio":"` + audio + `"}`)
	startMsg := bridgeUpstreamObject(t, hub)
	if _, ok := startMsg["realtimeInput"].(map[string]any)["activityStart"]; !ok {
		t.Fatalf("first manual audio frame must be activityStart: %v", startMsg)
	}
	audioMsg := bridgeUpstreamObject(t, hub)
	gotAudio := audioMsg["realtimeInput"].(map[string]any)["audio"].(map[string]any)
	if gotAudio["mimeType"] != "audio/pcm;rate=24000" || gotAudio["data"] != audio {
		t.Fatalf("audio upstream = %v", gotAudio)
	}

	// 4b. 手动 activityStart/activityEnd/response.create 驱动回复（纯文本唯一可执行路径）。
	write(`{"type":"input_audio_buffer.commit"}`)
	if _, ok := bridgeUpstreamObject(t, hub)["realtimeInput"].(map[string]any)["activityEnd"]; !ok {
		t.Fatal("commit must close the manual activity")
	}
	write(`{"type":"response.create"}`)
	if _, ok := bridgeUpstreamObject(t, hub)["realtimeInput"].(map[string]any)["activityStart"]; !ok {
		t.Fatal("response.create must send activityStart in manual mode")
	}
	if _, ok := bridgeUpstreamObject(t, hub)["realtimeInput"].(map[string]any)["activityEnd"]; !ok {
		t.Fatal("response.create must send activityEnd in manual mode")
	}

	// 5. 手动信号之后上游文本 + 音频输出 → 包装链与 delta。
	push(`{"serverContent":{"modelTurn":{"parts":[{"text":"hi there"},{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"` + audio + `"}}]}}}`)
	bridgeWaitEvent(t, client, "response.created")
	bridgeWaitEvent(t, client, "conversation.item.added")
	bridgeWaitEvent(t, client, "response.output_item.added")
	bridgeWaitEvent(t, client, "response.content_part.added")
	if text := bridgeWaitEvent(t, client, "response.output_text.delta"); text["delta"] != "hi there" {
		t.Fatalf("text delta = %v", text)
	}
	if delta := bridgeWaitEvent(t, client, "response.output_audio.delta"); delta["delta"] != audio {
		t.Fatalf("audio delta = %v", delta)
	}

	// 6. generationComplete / turnComplete → 包装闭合 + 带 usage 的 response.done。
	push(`{"serverContent":{"generationComplete":true}}`)
	bridgeWaitEvent(t, client, "response.content_part.done")
	bridgeWaitEvent(t, client, "response.output_item.done")
	push(`{"usageMetadata":{"promptTokenCount":8,"responseTokenCount":3,"totalTokenCount":11,"cachedContentTokenCount":1},"serverContent":{"turnComplete":true}}`)
	done := bridgeWaitEvent(t, client, "response.done")
	response := done["response"].(map[string]any)
	if response["status"] != "completed" {
		t.Fatalf("response.status = %v", response)
	}
	usage := response["usage"].(map[string]any)
	if usage["input_tokens"] != float64(8) || usage["output_tokens"] != float64(3) || usage["total_tokens"] != float64(11) {
		t.Fatalf("usage = %v", usage)
	}
	details := usage["input_token_details"].(map[string]any)
	if details["cached_tokens"] != float64(1) {
		t.Fatalf("cached tokens = %v", details)
	}

	// 7. 工具调用 → call_id/name 映射与 arguments.done，随后工具输出往返。
	push(`{"toolCall":{"functionCalls":[{"id":"call-77","name":"lookup","args":{"q":"weather"}}]},"usageMetadata":{"promptTokenCount":12,"responseTokenCount":6,"totalTokenCount":18}}`)
	args := bridgeWaitEvent(t, client, "response.function_call_arguments.done")
	if args["call_id"] != "call-77" || args["name"] != "lookup" {
		t.Fatalf("arguments.done = %v", args)
	}
	var argsObj map[string]any
	if err := json.Unmarshal([]byte(args["arguments"].(string)), &argsObj); err != nil || argsObj["q"] != "weather" {
		t.Fatalf("arguments = %v", args["arguments"])
	}
	toolDone := bridgeWaitEvent(t, client, "response.done")
	toolUsage := toolDone["response"].(map[string]any)["usage"].(map[string]any)
	if toolUsage["input_tokens"] != float64(4) || toolUsage["output_tokens"] != float64(3) {
		t.Fatalf("tool usage = %v, want cumulative diff 4/3", toolUsage)
	}
	write(`{"type":"conversation.item.create","item":{"type":"function_call_output","call_id":"call-77","output":"{\"ok\":true}"}}`)
	toolResponse := bridgeUpstreamObject(t, hub)
	fr := toolResponse["toolResponse"].(map[string]any)["functionResponses"].([]any)[0].(map[string]any)
	if fr["id"] != "call-77" || fr["name"] != "lookup" {
		t.Fatalf("functionResponses = %v", fr)
	}
	bridgeWaitEvent(t, client, "conversation.item.added")

	// 8. 本地取消：cancel 后上游输出被丢弃，边界只消费。
	push(`{"serverContent":{"modelTurn":{"parts":[{"text":"before cancel"}]}}}`)
	bridgeWaitEvent(t, client, "response.created")
	write(`{"type":"response.cancel"}`)
	cancelDone := bridgeWaitEvent(t, client, "response.done")
	if cancelDone["response"].(map[string]any)["status"] != "cancelled" {
		t.Fatalf("cancel status = %v", cancelDone["response"])
	}
	push(`{"usageMetadata":{"promptTokenCount":20,"responseTokenCount":9,"totalTokenCount":29,"cachedContentTokenCount":1},"serverContent":{"turnComplete":true}}`)

	// 9. 后续 session.update 一律回 error，且上游不再收到第二个 setup。
	write(`{"type":"session.update","session":{"voice":"Kore"}}`)
	errEvent := bridgeWaitEvent(t, client, "error")
	if errEvent["error"] == nil {
		t.Fatalf("error event = %v", errEvent)
	}
	if got := errEvent["error"].(map[string]any)["type"]; got != "invalid_request_error" {
		t.Fatalf("client error type = %v, want invalid_request_error", got)
	}
	select {
	case f := <-hub.received:
		var obj map[string]any
		if err := json.Unmarshal(f.Body, &obj); err == nil {
			if _, ok := obj["setup"]; ok {
				t.Fatalf("second setup sent: %v", obj)
			}
		}
	case <-time.After(150 * time.Millisecond):
		// 没有额外上游消息即符合预期。
	}

	// 10. 会话结束时用量按累计最终值归属（Task 8 记账取此值）。
	rtCloseClient(client)
	select {
	case got := <-harness.usage:
		if got.PromptTokens != 20 || got.CompletionTokens != 9 || got.TotalTokens != 29 {
			t.Fatalf("session usage = %+v, want 20/9/29", got)
		}
		if got.PromptCacheReadTokens != 1 {
			t.Fatalf("cached usage = %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bridge harness did not report session usage")
	}
}

// TestRealtimeBridge_IntegrationSnapshotMode 用快照口径重跑音频往返，断言逐帧累加口径。
func TestRealtimeBridge_IntegrationSnapshotMode(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	fakeUpstream := httptest.NewServer(http.HandlerFunc(hub.serve))
	defer fakeUpstream.Close()

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer dialCancel()
	upstreamConn, _, err := websocket.Dial(dialCtx, bridgeWSURL(t, fakeUpstream), nil)
	if err != nil {
		t.Fatal(err)
	}
	harness := newBridgeTestHarness(t, upstreamConn, provider.RealtimeUsageSnapshot)
	client, _, err := websocket.Dial(dialCtx, bridgeWSURL(t, harness.server), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rtCloseClient(client)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Write(ctx, websocket.MessageText, []byte(`{"type":"session.update","session":{}}`)); err != nil {
		t.Fatal(err)
	}
	bridgeUpstreamObject(t, hub)
	bridgeWaitEvent(t, client, "session.created")
	hub.toClient <- []byte(`{"setupComplete":{}}`)
	bridgeWaitEvent(t, client, "session.updated")
	hub.toClient <- []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"` + bridgePCMData("pcm") + `"}}]}}}`)
	bridgeWaitEvent(t, client, "response.output_audio.delta")
	// 快照先在非边界帧到达，边界帧重复携带同一快照（IN_PROGRESS carry）不得重复计数。
	hub.toClient <- []byte(`{"usageMetadata":{"promptTokenCount":6,"responseTokenCount":2,"totalTokenCount":8}}`)
	hub.toClient <- []byte(`{"usageMetadata":{"promptTokenCount":6,"responseTokenCount":2,"totalTokenCount":8},"serverContent":{"turnComplete":true}}`)
	done := bridgeWaitEvent(t, client, "response.done")
	usage := done["response"].(map[string]any)["usage"].(map[string]any)
	if usage["input_tokens"] != float64(6) || usage["output_tokens"] != float64(2) {
		t.Fatalf("snapshot usage = %v, want 6/2 once", usage)
	}
	rtCloseClient(client)
	select {
	case got := <-harness.usage:
		if got.PromptTokens != 6 || got.CompletionTokens != 2 {
			t.Fatalf("session usage = %+v, want 6/2", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bridge harness did not report session usage")
	}
}

// TestRealtimeBridge_IntegrationManualTextReply 验证 §6.6 纯文本唯一可执行路径：
// 首帧 turn_detection:null → 文本 clientContent → response.create 的手动活动信号 → 上游回复。
func TestRealtimeBridge_IntegrationManualTextReply(t *testing.T) {
	t.Parallel()

	hub := newRTHub()
	fakeUpstream := httptest.NewServer(http.HandlerFunc(hub.serve))
	defer fakeUpstream.Close()
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer dialCancel()
	upstreamConn, _, err := websocket.Dial(dialCtx, bridgeWSURL(t, fakeUpstream), nil)
	if err != nil {
		t.Fatal(err)
	}
	harness := newBridgeTestHarness(t, upstreamConn, provider.RealtimeUsageCumulative)
	client, _, err := websocket.Dial(dialCtx, bridgeWSURL(t, harness.server), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rtCloseClient(client)
	write := func(frame string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := client.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
			t.Fatalf("write client frame: %v", err)
		}
	}

	write(`{"type":"session.update","session":{"turn_detection":null}}`)
	if setup := bridgeUpstreamObject(t, hub)["setup"].(map[string]any); setup["model"] != "models/"+bridgeIntegrationModel {
		t.Fatalf("setup = %v", setup)
	}
	created := bridgeWaitEvent(t, client, "session.created")
	if _, ok := created["session"].(map[string]any); !ok {
		t.Fatalf("session.created = %v", created)
	}
	hub.toClient <- []byte(`{"setupComplete":{}}`)
	bridgeWaitEvent(t, client, "session.updated")

	write(`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":[{"type":"input_text","text":"纯文本"}]}}`)
	cc := bridgeUpstreamObject(t, hub)["clientContent"].(map[string]any)
	if cc["turnComplete"] != true {
		t.Fatalf("clientContent = %v", cc)
	}
	parts := cc["turns"].([]any)[0].(map[string]any)["parts"].([]any)
	if parts[0].(map[string]any)["text"] != "纯文本" {
		t.Fatalf("turns = %v", cc["turns"])
	}
	bridgeWaitEvent(t, client, "conversation.item.added")

	write(`{"type":"response.create"}`)
	start := bridgeUpstreamObject(t, hub)["realtimeInput"].(map[string]any)
	end := bridgeUpstreamObject(t, hub)["realtimeInput"].(map[string]any)
	if _, ok := start["activityStart"]; !ok {
		t.Fatalf("activityStart missing: %v", start)
	}
	if _, ok := end["activityEnd"]; !ok {
		t.Fatalf("activityEnd missing: %v", end)
	}

	// 手动信号之后上游才给出回复；客户端必须收到完整包装链与带 usage 的 done。
	hub.toClient <- []byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"reply"}]},"generationComplete":true,"turnComplete":true},"usageMetadata":{"promptTokenCount":5,"responseTokenCount":2,"totalTokenCount":7}}`)
	bridgeWaitEvent(t, client, "response.created")
	bridgeWaitEvent(t, client, "response.output_item.added")
	bridgeWaitEvent(t, client, "response.content_part.added")
	if delta := bridgeWaitEvent(t, client, "response.output_text.delta"); delta["delta"] != "reply" {
		t.Fatalf("text delta = %v", delta)
	}
	bridgeWaitEvent(t, client, "response.content_part.done")
	bridgeWaitEvent(t, client, "response.output_item.done")
	done := bridgeWaitEvent(t, client, "response.done")
	usage := done["response"].(map[string]any)["usage"].(map[string]any)
	if usage["input_tokens"] != float64(5) || usage["output_tokens"] != float64(2) {
		t.Fatalf("usage = %v", usage)
	}
}
