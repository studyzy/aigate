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

// 本文件以同包白盒方式钉住桥接状态机的内部状态（setup 唯一性、缓冲、取消轮、ID 计数）。
// 对外方法与黑盒集成测试见 realtime_bridge_test.go。

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/provider"
)

// 测试用导出别名：外部黑盒包只通过桥接的对外方法驱动，不触及内部字段。
var NewRealtimeBridge = newRealtimeBridge

const bridgeTestModel = "models/gemini-live-test"

func newTestBridge(mode provider.RealtimeUsageMode) *realtimeBridge {
	return newRealtimeBridge("gemini-live-test", mode, provider.RealtimeBridgeBufferBytes)
}

// bridgeObjects 把帧解析成 JSON 对象，供断言字段使用。
func bridgeObjects(t *testing.T, frames [][]byte) []map[string]any {
	t.Helper()
	out := make([]map[string]any, 0, len(frames))
	for _, frame := range frames {
		var obj map[string]any
		if err := json.Unmarshal(frame, &obj); err != nil {
			t.Fatalf("invalid frame %q: %v", frame, err)
		}
		out = append(out, obj)
	}
	return out
}

func bridgeTypes(t *testing.T, frames [][]byte) []string {
	t.Helper()
	out := make([]string, 0, len(frames))
	for _, obj := range bridgeObjects(t, frames) {
		typ, _ := obj["type"].(string)
		out = append(out, typ)
	}
	return out
}

func bridgeFind(t *testing.T, frames [][]byte, typ string) map[string]any {
	t.Helper()
	for _, obj := range bridgeObjects(t, frames) {
		if obj["type"] == typ {
			return obj
		}
	}
	t.Fatalf("no %q event in %v", typ, bridgeTypes(t, frames))
	return nil
}

func bridgeHas(t *testing.T, frames [][]byte, typ string) bool {
	t.Helper()
	for _, obj := range bridgeObjects(t, frames) {
		if obj["type"] == typ {
			return true
		}
	}
	return false
}

// bridgeSessionEvent 断言 GA session.created / session.updated 的 session 对象包裹，
// 且不回显上游 ModelID。
func bridgeSessionEvent(t *testing.T, frames [][]byte, typ string) map[string]any {
	t.Helper()
	event := bridgeFind(t, frames, typ)
	session, ok := event["session"].(map[string]any)
	if !ok {
		t.Fatalf("%s has no session object: %v", typ, event)
	}
	if _, ok := session["id"].(string); !ok || session["id"] == "" {
		t.Fatalf("%s.session.id missing: %v", typ, session)
	}
	if session["object"] != "realtime.session" {
		t.Fatalf("%s.session.object = %v", typ, session["object"])
	}
	mods, ok := session["modalities"].([]any)
	if !ok || len(mods) != 2 {
		t.Fatalf("%s.session.modalities = %v", typ, session["modalities"])
	}
	if model, ok := session["model"].(string); ok && strings.HasPrefix(model, "models/") {
		t.Fatalf("%s echoes upstream model id: %v", typ, session)
	}
	if _, flat := event["id"]; flat {
		t.Fatalf("%s must not flatten session fields: %v", typ, event)
	}
	return session
}

func bridgeCount(t *testing.T, frames [][]byte, typ string) int {
	t.Helper()
	n := 0
	for _, obj := range bridgeObjects(t, frames) {
		if obj["type"] == typ {
			n++
		}
	}
	return n
}

func bridgeString(obj map[string]any, keys ...string) string {
	var cur any = obj
	for _, key := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[key]
	}
	s, _ := cur.(string)
	return s
}

func bridgeUsage(t *testing.T, frames [][]byte) map[string]any {
	t.Helper()
	done := bridgeFind(t, frames, "response.done")
	usage, ok := done["response"].(map[string]any)["usage"].(map[string]any)
	if !ok {
		t.Fatalf("response.done has no usage: %v", done)
	}
	return usage
}

func bridgeUsageTokens(t *testing.T, frames [][]byte) (int, int) {
	t.Helper()
	u := bridgeUsage(t, frames)
	input, _ := u["input_tokens"].(float64)
	output, _ := u["output_tokens"].(float64)
	return int(input), int(output)
}

func bridgeSetupObject(t *testing.T, setup []byte) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal(setup, &obj); err != nil {
		t.Fatalf("invalid setup %q: %v", setup, err)
	}
	s, ok := obj["setup"].(map[string]any)
	if !ok {
		t.Fatalf("no setup object in %v", obj)
	}
	return s
}

func bridgeAudioFrame(data string) []byte {
	return []byte(`{"type":"input_audio_buffer.append","audio":"` + data + `"}`)
}

func bridgePCM(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func bridgeClientFrames(t *testing.T, b *realtimeBridge, frames ...string) ([]byte, [][]byte, [][]byte, error) {
	t.Helper()
	var setup []byte
	var upstream, client [][]byte
	for _, frame := range frames {
		s, u, c, err := b.ClientFrame([]byte(frame))
		if s != nil {
			setup = s
		}
		upstream = append(upstream, u...)
		client = append(client, c...)
		if err != nil {
			return setup, upstream, client, err
		}
	}
	return setup, upstream, client, nil
}

// TestRealtimeBridge_SetupUniqueness 钉住唯一 setup、首帧非 session.update / 超时的默认配置、
// session.created 时机、缓冲与冲刷、model 字段忽略与后续 session.update 回 error。
func TestRealtimeBridge_SetupUniqueness(t *testing.T) {
	t.Parallel()

	t.Run("first session.update", func(t *testing.T) {
		b := newTestBridge(provider.RealtimeUsageCumulative)
		setup, _, client, err := b.ClientFrame([]byte(`{"type":"session.update","model":"gpt-realtime","session":{"instructions":"be brief"}}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		s := bridgeSetupObject(t, setup)
		if got := bridgeString(s, "model"); got != bridgeTestModel {
			t.Fatalf("setup.model = %q, want %q", got, bridgeTestModel)
		}
		if got := bridgeString(s, "systemInstruction", "parts"); got != "" {
			t.Fatalf("unexpected systemInstruction text at wrong path: %v", s)
		}
		parts, ok := s["systemInstruction"].(map[string]any)["parts"].([]any)
		if !ok || len(parts) != 1 {
			t.Fatalf("systemInstruction.parts = %v", s["systemInstruction"])
		}
		session := bridgeSessionEvent(t, client, "session.created")
		if session["instructions"] != "be brief" {
			t.Fatalf("session.created.session = %v", session)
		}
		if b.setupSent != true || b.setupComplete != false || !b.appliedSessionUpdate {
			t.Fatalf("state = %+v", b)
		}
		// 后续 session.update 一律回 error，不再生成 setup。
		setup2, u2, c2, err := b.ClientFrame([]byte(`{"type":"session.update","session":{"voice":"nova"}}`))
		if err != nil || setup2 != nil || len(u2) != 0 {
			t.Fatalf("second setup=%v upstream=%v err=%v", setup2, u2, err)
		}
		if !bridgeHas(t, c2, "error") {
			t.Fatalf("second session.update must return error event: %v", bridgeTypes(t, c2))
		}
	})

	t.Run("default config and buffer flush", func(t *testing.T) {
		b := newTestBridge(provider.RealtimeUsageCumulative)
		audio := bridgePCM("pcm-bytes")
		setup, _, client, err := b.ClientFrame(bridgeAudioFrame(audio))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		s := bridgeSetupObject(t, setup)
		if got := bridgeString(s, "model"); got != bridgeTestModel {
			t.Fatalf("setup.model = %q", got)
		}
		modalities := s["generationConfig"].(map[string]any)["responseModalities"].([]any)
		if len(modalities) != 1 || modalities[0] != "AUDIO" {
			t.Fatalf("default responseModalities = %v", modalities)
		}
		if _, ok := s["realtimeInputConfig"]; ok {
			t.Fatalf("default setup must not set realtimeInputConfig: %v", s)
		}
		if !b.autoDetection {
			t.Fatal("default config must keep automatic activity detection enabled")
		}
		bridgeSessionEvent(t, client, "session.created")
		if len(b.pending) != 1 || b.pendingBytes != int64(len(bridgeAudioFrame(audio))) {
			t.Fatalf("buffer = %d frames / %d bytes", len(b.pending), b.pendingBytes)
		}
		if _, ok := s["tools"]; ok {
			t.Fatalf("default setup must not set tools: %v", s)
		}
		// setupComplete 后只发 session.updated（未应用过 session.update 时连它也不发），
		// 并按原顺序冲刷缓冲帧。
		events, err := b.UpstreamFrame([]byte(`{"setupComplete":{}}`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if bridgeHas(t, events, "session.created") || bridgeHas(t, events, "session.updated") {
			t.Fatalf("setupComplete must not repeat session events: %v", bridgeTypes(t, events))
		}
		flushed := b.DrainUpstream()
		if len(flushed) != 1 {
			t.Fatalf("flushed = %v, want 1 upstream frame", flushed)
		}
		var msg map[string]any
		if err := json.Unmarshal(flushed[0], &msg); err != nil {
			t.Fatal(err)
		}
		if got := bridgeString(msg, "realtimeInput", "audio", "data"); got != audio {
			t.Fatalf("flushed audio = %q", got)
		}
		if len(b.pending) != 0 || b.pendingBytes != 0 {
			t.Fatal("buffer not drained")
		}
	})

	t.Run("setup timeout uses default config once", func(t *testing.T) {
		b := newTestBridge(provider.RealtimeUsageCumulative)
		frames := b.SetupTimeoutFrames()
		if len(frames.Upstream) != 1 || len(frames.Client) != 1 {
			t.Fatalf("SetupTimeoutFrames = %+v, want one upstream and one client frame", frames)
		}
		s := bridgeSetupObject(t, frames.Upstream[0])
		if got := bridgeString(s, "model"); got != bridgeTestModel {
			t.Fatalf("setup.model = %q", got)
		}
		bridgeSessionEvent(t, frames.Client, "session.created")
		if again := b.SetupTimeoutFrames(); len(again.Upstream) != 0 || len(again.Client) != 0 {
			t.Fatal("setup must be unique across timeout and later frames")
		}
		if _, _, _, err := bridgeClientFrames(t, b, `{"type":"session.update","session":{"voice":"nova"}}`); err != nil {
			t.Fatalf("frame after timeout: %v", err)
		}
		if got := b.DrainUpstream(); len(got) != 0 {
			t.Fatalf("no second setup allowed: %v", got)
		}
	})

	t.Run("session.updated after applied session.update", func(t *testing.T) {
		b := newTestBridge(provider.RealtimeUsageCumulative)
		if _, _, _, err := bridgeClientFrames(t, b,
			`{"type":"session.update","session":{"voice":"nova"}}`,
			`{"type":"input_audio_buffer.append","audio":"`+bridgePCM("abc")+`"}`); err != nil {
			t.Fatal(err)
		}
		events, err := b.UpstreamFrame([]byte(`{"setupComplete":{}}`))
		if err != nil {
			t.Fatal(err)
		}
		if !bridgeHas(t, events, "session.updated") || bridgeHas(t, events, "session.created") {
			t.Fatalf("setupComplete events = %v", bridgeTypes(t, events))
		}
		updated := bridgeSessionEvent(t, events, "session.updated")
		if updated["voice"] != "nova" {
			t.Fatalf("session.updated.session = %v", updated)
		}
		if len(b.DrainUpstream()) != 1 {
			t.Fatal("buffered frame not flushed after setupComplete")
		}
	})
}

// TestRealtimeBridge_FieldMapping 逐条断言首帧 session.update → setup 的字段映射与非法值处理。
func TestRealtimeBridge_FieldMapping(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		frame string
		check func(*testing.T, map[string]any, [][]byte)
	}{
		{
			name:  "instructions",
			frame: `{"type":"session.update","session":{"instructions":"be brief"}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				parts := s["systemInstruction"].(map[string]any)["parts"].([]any)
				if parts[0].(map[string]any)["text"] != "be brief" {
					t.Fatalf("systemInstruction = %v", parts)
				}
			},
		},
		{
			name:  "tools",
			frame: `{"type":"session.update","session":{"tools":[{"type":"function","name":"lookup","description":"find it","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}]}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				decls := s["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)
				decl := decls[0].(map[string]any)
				if decl["name"] != "lookup" || decl["description"] != "find it" || decl["parameters"] == nil {
					t.Fatalf("functionDeclarations = %v", decls)
				}
			},
		},
		{
			name:  "voice",
			frame: `{"type":"session.update","session":{"voice":"Kore"}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				gc := s["generationConfig"].(map[string]any)
				if got := bridgeString(gc, "speechConfig", "voiceConfig", "prebuiltVoiceConfig", "voiceName"); got != "Kore" {
					t.Fatalf("voiceName = %q", got)
				}
			},
		},
		{
			name:  "modalities",
			frame: `{"type":"session.update","session":{"modalities":["text","audio"]}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				gc := s["generationConfig"].(map[string]any)
				mods := gc["responseModalities"].([]any)
				if len(mods) != 2 || mods[0] != "TEXT" || mods[1] != "AUDIO" {
					t.Fatalf("responseModalities = %v", mods)
				}
			},
		},
		{
			name:  "GA output_modalities",
			frame: `{"type":"session.update","session":{"output_modalities":["text"]}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				mods := s["generationConfig"].(map[string]any)["responseModalities"].([]any)
				if len(mods) != 1 || mods[0] != "TEXT" {
					t.Fatalf("responseModalities = %v", mods)
				}
			},
		},
		{
			name:  "generation params",
			frame: `{"type":"session.update","session":{"max_response_output_tokens":512,"temperature":0.4,"top_p":0.8,"top_k":20}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				gc := s["generationConfig"].(map[string]any)
				for key, want := range map[string]float64{"maxOutputTokens": 512, "temperature": 0.4, "topP": 0.8, "topK": 20} {
					if got, _ := gc[key].(float64); got != want {
						t.Fatalf("%s = %v, want %v", key, gc[key], want)
					}
				}
			},
		},
		{
			name:  "server_vad",
			frame: `{"type":"session.update","session":{"turn_detection":{"type":"server_vad","silence_duration_ms":700,"prefix_padding_ms":250}}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				aad := s["realtimeInputConfig"].(map[string]any)["automaticActivityDetection"].(map[string]any)
				if got, _ := aad["silenceDurationMs"].(float64); got != 700 {
					t.Fatalf("silenceDurationMs = %v", aad)
				}
				if got, _ := aad["prefixPaddingMs"].(float64); got != 250 {
					t.Fatalf("prefixPaddingMs = %v", aad)
				}
			},
		},
		{
			name:  "create_response false disables automatic response",
			frame: `{"type":"session.update","session":{"turn_detection":{"type":"server_vad","create_response":false}}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				aad := s["realtimeInputConfig"].(map[string]any)["automaticActivityDetection"].(map[string]any)
				if aad["disabled"] != true {
					t.Fatalf("automaticActivityDetection = %v", aad)
				}
			},
		},
		{
			name:  "semantic_vad only enables automatic detection",
			frame: `{"type":"session.update","session":{"turn_detection":{"type":"semantic_vad","eagerness":"high","create_response":true}}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				if _, ok := s["realtimeInputConfig"]; ok {
					t.Fatalf("semantic_vad must not set realtimeInputConfig: %v", s)
				}
			},
		},
		{
			name:  "turn_detection null",
			frame: `{"type":"session.update","session":{"turn_detection":null}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				aad := s["realtimeInputConfig"].(map[string]any)["automaticActivityDetection"].(map[string]any)
				if aad["disabled"] != true {
					t.Fatalf("automaticActivityDetection = %v", aad)
				}
			},
		},
		{
			name:  "pcm16 input format",
			frame: `{"type":"session.update","session":{"input_audio_format":"pcm16"}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				if _, ok := s["inputAudioFormat"]; ok {
					t.Fatalf("accepted format must not be echoed to setup: %v", s)
				}
			},
		},
		{
			name:  "transcription",
			frame: `{"type":"session.update","session":{"input_audio_transcription":{"model":"whisper-1"},"output_audio_transcription":{}}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				if _, ok := s["inputAudioTranscription"].(map[string]any); !ok {
					t.Fatalf("inputAudioTranscription missing: %v", s)
				}
				if _, ok := s["outputAudioTranscription"].(map[string]any); ok {
					t.Fatalf("empty output transcription must not enable it: %v", s)
				}
			},
		},
		{
			name:  "GA nested audio",
			frame: `{"type":"session.update","session":{"audio":{"input":{"format":{"type":"audio/pcm","rate":24000},"transcription":{"model":"x"}},"output":{"transcription":{"language":"en"}}}}}`,
			check: func(t *testing.T, s map[string]any, _ [][]byte) {
				for _, key := range []string{"inputAudioTranscription", "outputAudioTranscription"} {
					if _, ok := s[key].(map[string]any); !ok {
						t.Fatalf("%s missing: %v", key, s)
					}
				}
			},
		},
		{
			name:  "unsupported tool type",
			frame: `{"type":"session.update","session":{"tools":[{"type":"mcp","server_label":"x"}]}}`,
			check: func(t *testing.T, s map[string]any, client [][]byte) {
				if !bridgeHas(t, client, "error") {
					t.Fatalf("non-function tool must return error event: %v", bridgeTypes(t, client))
				}
				if _, ok := s["tools"]; ok {
					t.Fatalf("invalid tool must not be forwarded: %v", s)
				}
			},
		},
		{
			name:  "invalid modality",
			frame: `{"type":"session.update","session":{"modalities":["video"]}}`,
			check: func(t *testing.T, s map[string]any, client [][]byte) {
				if !bridgeHas(t, client, "error") {
					t.Fatalf("invalid modality must return error event: %v", bridgeTypes(t, client))
				}
				mods := s["generationConfig"].(map[string]any)["responseModalities"].([]any)
				if len(mods) != 1 || mods[0] != "AUDIO" {
					t.Fatalf("invalid value must not be forwarded: %v", mods)
				}
			},
		},
		{
			name:  "unsupported input audio format",
			frame: `{"type":"session.update","session":{"input_audio_format":"g711_ulaw"}}`,
			check: func(t *testing.T, s map[string]any, client [][]byte) {
				if !bridgeHas(t, client, "error") {
					t.Fatalf("unsupported format must return error event: %v", bridgeTypes(t, client))
				}
				if _, ok := s["realtimeInputConfig"]; ok {
					t.Fatalf("unsupported format must not be forwarded: %v", s)
				}
			},
		},
		{
			name:  "GA format with wrong rate",
			frame: `{"type":"session.update","session":{"audio":{"input":{"format":{"type":"audio/pcm","rate":16000}}}}}`,
			check: func(t *testing.T, _ map[string]any, client [][]byte) {
				if !bridgeHas(t, client, "error") {
					t.Fatalf("non-24kHz format must return error event: %v", bridgeTypes(t, client))
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newTestBridge(provider.RealtimeUsageCumulative)
			setup, upstream, client, err := b.ClientFrame([]byte(tc.frame))
			if err != nil {
				t.Fatalf("invalid configuration must be recoverable: %v", err)
			}
			if len(upstream) != 0 {
				t.Fatalf("session.update must not produce upstream frames besides setup: %v", upstream)
			}
			tc.check(t, bridgeSetupObject(t, setup), client)
		})
	}
}

// TestRealtimeBridge_ClientEvents 钉住客户端事件 → Gemini 消息表。
func TestRealtimeBridge_ClientEvents(t *testing.T) {
	t.Parallel()

	newReady := func() *realtimeBridge {
		b := newTestBridge(provider.RealtimeUsageCumulative)
		if _, _, _, err := bridgeClientFrames(t, b, `{"type":"session.update","session":{}}`); err != nil {
			t.Fatal(err)
		}
		if _, err := b.UpstreamFrame([]byte(`{"setupComplete":{}}`)); err != nil {
			t.Fatal(err)
		}
		return b
	}
	upstreamObjects := func(t *testing.T, frames [][]byte) []map[string]any {
		t.Helper()
		out := make([]map[string]any, 0, len(frames))
		for _, f := range frames {
			var obj map[string]any
			if err := json.Unmarshal(f, &obj); err != nil {
				t.Fatal(err)
			}
			out = append(out, obj)
		}
		return out
	}

	t.Run("audio append", func(t *testing.T) {
		b := newReady()
		audio := bridgePCM("pcm")
		_, upstream, client, err := b.ClientFrame(bridgeAudioFrame(audio))
		if err != nil || len(client) != 0 {
			t.Fatalf("client=%v err=%v", bridgeTypes(t, client), err)
		}
		msg := upstreamObjects(t, upstream)
		if len(msg) != 1 {
			t.Fatalf("upstream = %v", msg)
		}
		ri := msg[0]["realtimeInput"].(map[string]any)
		a := ri["audio"].(map[string]any)
		if a["mimeType"] != "audio/pcm;rate=24000" || a["data"] != audio {
			t.Fatalf("audio = %v", a)
		}
	})

	t.Run("commit and end in automatic and manual mode", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			first   string
			wantKey string
		}{
			{"auto", `{"type":"session.update","session":{}}`, "audioStreamEnd"},
			{"manual", `{"type":"session.update","session":{"turn_detection":null}}`, "activityEnd"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				b := newTestBridge(provider.RealtimeUsageCumulative)
				if _, _, _, err := bridgeClientFrames(t, b, tc.first); err != nil {
					t.Fatal(err)
				}
				if _, err := b.UpstreamFrame([]byte(`{"setupComplete":{}}`)); err != nil {
					t.Fatal(err)
				}
				for _, typ := range []string{"input_audio_buffer.commit", "input_audio_buffer.end"} {
					_, upstream, _, err := b.ClientFrame([]byte(`{"type":"` + typ + `"}`))
					if err != nil {
						t.Fatal(err)
					}
					msg := upstreamObjects(t, upstream)
					if len(msg) != 1 {
						t.Fatalf("%s upstream = %v", typ, msg)
					}
					ri := msg[0]["realtimeInput"].(map[string]any)
					if _, ok := ri[tc.wantKey]; !ok {
						t.Fatalf("%s realtimeInput = %v, want %s", typ, ri, tc.wantKey)
					}
				}
			})
		}
	})

	t.Run("clear discards local buffer only", func(t *testing.T) {
		b := newTestBridge(provider.RealtimeUsageCumulative)
		// 首帧音频进缓冲；clear 必须清缓冲且不撤回已发出的音频。
		if _, _, _, err := bridgeClientFrames(t, b,
			string(bridgeAudioFrame(bridgePCM("a"))),
			string(bridgeAudioFrame(bridgePCM("b")))); err != nil {
			t.Fatal(err)
		}
		if len(b.pending) != 2 {
			t.Fatalf("buffered = %d", len(b.pending))
		}
		_, upstream, _, err := b.ClientFrame([]byte(`{"type":"input_audio_buffer.clear"}`))
		if err != nil || len(upstream) != 0 || len(b.pending) != 0 || b.pendingBytes != 0 {
			t.Fatalf("clear: upstream=%v pending=%d err=%v", upstream, len(b.pending), err)
		}
		events, err := b.UpstreamFrame([]byte(`{"setupComplete":{}}`))
		if err != nil || len(b.DrainUpstream()) != 0 {
			t.Fatalf("clear must not forward buffered audio: events=%v err=%v", bridgeTypes(t, events), err)
		}
	})

	t.Run("response.create only in manual mode", func(t *testing.T) {
		for _, tc := range []struct {
			first string
			want  int
		}{
			{`{"type":"session.update","session":{}}`, 0},
			{`{"type":"session.update","session":{"turn_detection":null}}`, 2},
		} {
			b := newTestBridge(provider.RealtimeUsageCumulative)
			if _, _, _, err := bridgeClientFrames(t, b, tc.first); err != nil {
				t.Fatal(err)
			}
			if _, err := b.UpstreamFrame([]byte(`{"setupComplete":{}}`)); err != nil {
				t.Fatal(err)
			}
			_, upstream, _, err := b.ClientFrame([]byte(`{"type":"response.create"}`))
			if err != nil || len(upstream) != tc.want {
				t.Fatalf("response.create upstream=%d want=%d err=%v", len(upstream), tc.want, err)
			}
			if tc.want == 2 {
				msgs := upstreamObjects(t, upstream)
				start := msgs[0]["realtimeInput"].(map[string]any)
				end := msgs[1]["realtimeInput"].(map[string]any)
				if _, ok := start["activityStart"]; !ok {
					t.Fatalf("manual response.create must send activityStart: %v", start)
				}
				if _, ok := end["activityEnd"]; !ok {
					t.Fatalf("manual response.create must send activityEnd: %v", end)
				}
			}
		}
	})

	// 手动检测模式下 activityStart/activityEnd 包住音频，且纯文本路径可由 response.create 驱动回复。
	t.Run("manual activity signals wrap audio and drive reply", func(t *testing.T) {
		b := newTestBridge(provider.RealtimeUsageCumulative)
		if _, _, _, err := bridgeClientFrames(t, b,
			`{"type":"session.update","session":{"turn_detection":null}}`,
			`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`); err != nil {
			t.Fatal(err)
		}
		if _, err := b.UpstreamFrame([]byte(`{"setupComplete":{}}`)); err != nil {
			t.Fatal(err)
		}
		flushed := b.DrainUpstream()
		if len(flushed) != 1 {
			t.Fatalf("clientContent flush = %v", flushed)
		}
		_, upstream, _, err := b.ClientFrame(bridgeAudioFrame(bridgePCM("pcm")))
		if err != nil {
			t.Fatal(err)
		}
		msgs := upstreamObjects(t, upstream)
		if len(msgs) != 2 {
			t.Fatalf("append upstream = %v, want activityStart + audio", msgs)
		}
		if _, ok := msgs[0]["realtimeInput"].(map[string]any)["activityStart"]; !ok {
			t.Fatalf("first frame must be activityStart: %v", msgs[0])
		}
		if _, ok := msgs[1]["realtimeInput"].(map[string]any)["audio"]; !ok {
			t.Fatalf("second frame must be audio: %v", msgs[1])
		}
		// 后续 append 不重复 activityStart；commit 补 activityEnd。
		_, upstream, _, err = b.ClientFrame(bridgeAudioFrame(bridgePCM("pcm2")))
		if err != nil {
			t.Fatal(err)
		}
		if msgs = upstreamObjects(t, upstream); len(msgs) != 1 {
			t.Fatalf("second append = %v, must not repeat activityStart", msgs)
		}
		_, upstream, _, err = b.ClientFrame([]byte(`{"type":"input_audio_buffer.commit"}`))
		if err != nil {
			t.Fatal(err)
		}
		if msgs = upstreamObjects(t, upstream); len(msgs) != 1 ||
			msgs[0]["realtimeInput"].(map[string]any)["activityEnd"] == nil {
			t.Fatalf("commit = %v, want activityEnd", msgs)
		}
		// 纯文本路径：无音频时 response.create 自己包出一次 activityStart/activityEnd。
		_, upstream, _, err = b.ClientFrame([]byte(`{"type":"response.create"}`))
		if err != nil {
			t.Fatal(err)
		}
		msgs = upstreamObjects(t, upstream)
		if len(msgs) != 2 ||
			msgs[0]["realtimeInput"].(map[string]any)["activityStart"] == nil ||
			msgs[1]["realtimeInput"].(map[string]any)["activityEnd"] == nil {
			t.Fatalf("response.create = %v, want activityStart + activityEnd", msgs)
		}
	})

	t.Run("text conversation item", func(t *testing.T) {
		b := newReady()
		_, upstream, client, err := b.ClientFrame([]byte(
			`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`))
		if err != nil {
			t.Fatal(err)
		}
		if !bridgeHas(t, client, "conversation.item.added") {
			t.Fatalf("conversation.item.added missing: %v", bridgeTypes(t, client))
		}
		msg := upstreamObjects(t, upstream)
		cc := msg[0]["clientContent"].(map[string]any)
		if cc["turnComplete"] != true {
			t.Fatalf("clientContent = %v", cc)
		}
		turns := cc["turns"].([]any)
		parts := turns[0].(map[string]any)["parts"].([]any)
		if parts[0].(map[string]any)["text"] != "hello" {
			t.Fatalf("turns = %v", turns)
		}
	})

	t.Run("function_call_output requires known call id", func(t *testing.T) {
		b := newReady()
		_, upstream, client, err := b.ClientFrame([]byte(
			`{"type":"conversation.item.create","item":{"type":"function_call_output","call_id":"call-unknown","output":"ok"}}`))
		if err != nil || len(upstream) != 0 || !bridgeHas(t, client, "error") {
			t.Fatalf("unknown call_id: upstream=%v client=%v err=%v", upstream, bridgeTypes(t, client), err)
		}
		// 上游 toolCall 建立映射后可以正常发送工具响应。
		events, err := b.UpstreamFrame([]byte(
			`{"toolCall":{"functionCalls":[{"id":"call-1","name":"lookup","args":{"q":"x"}}]}}`))
		if err != nil || !bridgeHas(t, events, "response.function_call_arguments.done") {
			t.Fatalf("toolCall events = %v, err=%v", bridgeTypes(t, events), err)
		}
		_, upstream, client, err = b.ClientFrame([]byte(
			`{"type":"conversation.item.create","item":{"type":"function_call_output","call_id":"call-1","output":"{\"ok\":true}"}}`))
		if err != nil || !bridgeHas(t, client, "conversation.item.added") {
			t.Fatalf("client=%v err=%v", bridgeTypes(t, client), err)
		}
		msg := upstreamObjects(t, upstream)
		fr := msg[0]["toolResponse"].(map[string]any)["functionResponses"].([]any)[0].(map[string]any)
		if fr["id"] != "call-1" || fr["name"] != "lookup" {
			t.Fatalf("functionResponses = %v", fr)
		}
		resp := fr["response"].(map[string]any)
		if resp["ok"] != true {
			t.Fatalf("response object = %v (JSON string should be parsed)", resp)
		}
		// 非对象 output 包成 {"result": ...}。
		_, upstream, _, err = b.ClientFrame([]byte(
			`{"type":"conversation.item.create","item":{"type":"function_call_output","call_id":"call-1","output":"plain"}}`))
		if err != nil {
			t.Fatal(err)
		}
		fr = upstreamObjects(t, upstream)[0]["toolResponse"].(map[string]any)["functionResponses"].([]any)[0].(map[string]any)
		if got := bridgeString(fr, "response", "result"); got != "plain" {
			t.Fatalf("response = %v", fr["response"])
		}
	})

	t.Run("call id mapping is bounded", func(t *testing.T) {
		b := newReady()
		for i := 0; i <= realtimeBridgeCallIDLimit; i++ {
			id := "call-" + strconv.Itoa(i)
			frame := `{"toolCall":{"functionCalls":[{"id":"` + id + `","name":"lookup","args":{}}]}}`
			if _, err := b.UpstreamFrame([]byte(frame)); err != nil {
				t.Fatal(err)
			}
		}
		if len(b.callNames) > realtimeBridgeCallIDLimit {
			t.Fatalf("callNames = %d, want <= %d", len(b.callNames), realtimeBridgeCallIDLimit)
		}
	})

	t.Run("unknown and invalid frames", func(t *testing.T) {
		b := newReady()
		_, upstream, client, err := b.ClientFrame([]byte(`{"type":"transcription_session.update"}`))
		if err != nil || len(upstream) != 0 || len(client) != 0 {
			t.Fatalf("unknown event upstream=%v client=%v err=%v", upstream, bridgeTypes(t, client), err)
		}
		_, _, client, err = b.ClientFrame([]byte(`not json`))
		if err == nil || !bridgeHas(t, client, "error") {
			t.Fatalf("invalid JSON must return error + close signal: client=%v err=%v", bridgeTypes(t, client), err)
		}
		if !errors.Is(err, ErrRealtimeBridgeInvalidFrame) {
			t.Fatalf("err = %v, want ErrRealtimeBridgeInvalidFrame", err)
		}
	})
}

// TestRealtimeBridge_UpstreamEvents 钉住上游消息 → OpenAI 事件表与双口径 usage。
func TestRealtimeBridge_UpstreamEvents(t *testing.T) {
	t.Parallel()

	ready := func(mode provider.RealtimeUsageMode) *realtimeBridge {
		b := newRealtimeBridge("gemini-live-test", mode, provider.RealtimeBridgeBufferBytes)
		if _, _, _, err := bridgeClientFrames(t, b, `{"type":"session.update","session":{}}`); err != nil {
			t.Fatal(err)
		}
		return b
	}
	audio := bridgePCM("audio-bytes")

	t.Run("text and audio deltas with wrapper chain", func(t *testing.T) {
		b := ready(provider.RealtimeUsageCumulative)
		events, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"hi"},{"thought":true,"text":"secret"},{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"` + audio + `"}}]}}}`))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"response.created", "conversation.item.added", "response.output_item.added",
			"response.content_part.added", "response.output_text.delta", "response.output_audio.delta"}
		got := bridgeTypes(t, events)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("events = %v, want %v", got, want)
		}
		for _, obj := range bridgeObjects(t, events) {
			if strings.Contains(string(mustJSON(t, obj)), "secret") {
				t.Fatalf("thought text leaked: %v", obj)
			}
		}
		textDelta := bridgeFind(t, events, "response.output_text.delta")
		if textDelta["delta"] != "hi" {
			t.Fatalf("text delta = %v", textDelta)
		}
		audioDelta := bridgeFind(t, events, "response.output_audio.delta")
		if audioDelta["delta"] != audio {
			t.Fatalf("audio delta = %v", audioDelta)
		}
	})

	t.Run("generationComplete closes part, turnComplete closes response once", func(t *testing.T) {
		b := ready(provider.RealtimeUsageCumulative)
		var all [][]byte
		frames := []string{
			`{"serverContent":{"modelTurn":{"parts":[{"text":"hi"}]}}}`,
			`{"serverContent":{"generationComplete":true}}`,
			`{"usageMetadata":{"promptTokenCount":10,"responseTokenCount":4,"totalTokenCount":14,"cachedContentTokenCount":2},"serverContent":{"turnComplete":true}}`,
			`{"serverContent":{"turnComplete":true}}`,
			`{"serverContent":{"interrupted":true}}`,
		}
		for _, f := range frames {
			events, err := b.UpstreamFrame([]byte(f))
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, events...)
		}
		for _, typ := range []string{"response.output_text.done", "response.content_part.done", "response.output_item.done", "response.done"} {
			if bridgeCount(t, all, typ) != 1 {
				t.Fatalf("%s count = %d in %v", typ, bridgeCount(t, all, typ), bridgeTypes(t, all))
			}
		}
		done := bridgeFind(t, all, "response.done")
		if got := bridgeString(done, "response", "status"); got != "completed" {
			t.Fatalf("status = %q", got)
		}
		if in, out := bridgeUsageTokens(t, all); in != 10 || out != 4 {
			t.Fatalf("usage = %d/%d, want 10/4", in, out)
		}
		if b.usage.Session().PromptTokens != 10 {
			t.Fatalf("session usage = %+v", b.usage.Session())
		}
	})

	t.Run("interrupted closes response as cancelled", func(t *testing.T) {
		b := ready(provider.RealtimeUsageCumulative)
		if _, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"hi"}]}}}`)); err != nil {
			t.Fatal(err)
		}
		events, err := b.UpstreamFrame([]byte(`{"serverContent":{"interrupted":true}}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := bridgeString(bridgeFind(t, events, "response.done"), "response", "status"); got != "cancelled" {
			t.Fatalf("status = %q; events = %v", got, bridgeTypes(t, events))
		}
	})

	t.Run("toolCall", func(t *testing.T) {
		b := ready(provider.RealtimeUsageCumulative)
		events, err := b.UpstreamFrame([]byte(
			`{"toolCall":{"functionCalls":[{"id":"call-9","name":"lookup","args":{"q":"x"}}]},"usageMetadata":{"promptTokenCount":7,"responseTokenCount":3,"totalTokenCount":10}}`))
		if err != nil {
			t.Fatal(err)
		}
		for _, typ := range []string{"response.created", "response.output_item.added", "response.function_call_arguments.done", "response.done"} {
			if !bridgeHas(t, events, typ) {
				t.Fatalf("%s missing in %v", typ, bridgeTypes(t, events))
			}
		}
		if bridgeHas(t, events, "response.function_call_arguments.delta") {
			t.Fatal("arguments delta must not be emitted")
		}
		done := bridgeFind(t, events, "response.function_call_arguments.done")
		if done["call_id"] != "call-9" || done["name"] != "lookup" || done["arguments"] == "" {
			t.Fatalf("arguments.done = %v", done)
		}
		if b.callNames["call-9"] != "lookup" {
			t.Fatalf("callNames = %v", b.callNames)
		}
		if in, out := bridgeUsageTokens(t, events); in != 7 || out != 3 {
			t.Fatalf("usage = %d/%d", in, out)
		}
	})

	t.Run("transcription", func(t *testing.T) {
		b := ready(provider.RealtimeUsageCumulative)
		inEvents, err := b.UpstreamFrame([]byte(`{"serverContent":{"inputTranscription":{"text":"user words","final":true}}}`))
		if err != nil {
			t.Fatal(err)
		}
		for _, typ := range []string{"conversation.item.input_audio_transcription.delta", "conversation.item.input_audio_transcription.completed"} {
			if !bridgeHas(t, inEvents, typ) {
				t.Fatalf("%s missing in %v", typ, bridgeTypes(t, inEvents))
			}
		}
		outEvents, err := b.UpstreamFrame([]byte(`{"serverContent":{"outputTranscription":{"text":"assistant words"}}}`))
		if err != nil {
			t.Fatal(err)
		}
		if !bridgeHas(t, outEvents, "response.output_audio_transcript.delta") || !bridgeHas(t, outEvents, "response.created") {
			t.Fatalf("output transcription events = %v", bridgeTypes(t, outEvents))
		}
		done, err := b.UpstreamFrame([]byte(`{"serverContent":{"generationComplete":true}}`))
		if err != nil {
			t.Fatal(err)
		}
		if !bridgeHas(t, done, "response.output_audio_transcript.done") {
			t.Fatalf("transcript done missing: %v", bridgeTypes(t, done))
		}
	})

	t.Run("goAway and sessionResumptionUpdate", func(t *testing.T) {
		b := ready(provider.RealtimeUsageCumulative)
		events, err := b.UpstreamFrame([]byte(`{"sessionResumptionUpdate":{"newHandle":"x"}}`))
		if err != nil || len(events) != 0 {
			t.Fatalf("resumption events=%v err=%v", bridgeTypes(t, events), err)
		}
		events, err = b.UpstreamFrame([]byte(`{"goAway":{"timeLeft":"10s"}}`))
		if !errors.Is(err, ErrRealtimeBridgeGoAway) || !bridgeHas(t, events, "error") {
			t.Fatalf("goAway events=%v err=%v", bridgeTypes(t, events), err)
		}
	})

	t.Run("unsupported upstream audio format closes session", func(t *testing.T) {
		b := ready(provider.RealtimeUsageCumulative)
		events, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/mp3","data":"AA=="}}]}}}`))
		if !errors.Is(err, ErrRealtimeBridgeUpstreamAudioFormat) || !bridgeHas(t, events, "error") {
			t.Fatalf("events=%v err=%v", bridgeTypes(t, events), err)
		}
	})

	// 严格 PCM16 24 kHz mimeType：多一位采样率或把 rate 藏在别的参数名里都按错误关闭。
	t.Run("strict pcm24k mime type", func(t *testing.T) {
		for _, mime := range []string{"audio/pcm;rate=240000", "audio/pcm;x=rate=24000", "audio/pcm;rate=16000", "audio/mp3;rate=24000"} {
			b := ready(provider.RealtimeUsageCumulative)
			frame := `{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"` + mime + `","data":"AA=="}}]}}}`
			events, err := b.UpstreamFrame([]byte(frame))
			if !errors.Is(err, ErrRealtimeBridgeUpstreamAudioFormat) || !bridgeHas(t, events, "error") {
				t.Fatalf("mime %q: events=%v err=%v", mime, bridgeTypes(t, events), err)
			}
			if bridgeHas(t, events, "response.output_audio.delta") {
				t.Fatalf("mime %q must not be forwarded as audio delta", mime)
			}
		}
		b := ready(provider.RealtimeUsageCumulative)
		events, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"AA=="}}]}}}`))
		if err != nil || !bridgeHas(t, events, "response.output_audio.delta") {
			t.Fatalf("canonical mime: events=%v err=%v", bridgeTypes(t, events), err)
		}
	})

	// §7 验收帧形：同一帧携带 toolCall 与 turnComplete（以及模型输出）时全部转换且只发一次 done。
	t.Run("same frame toolCall and turnComplete", func(t *testing.T) {
		b := ready(provider.RealtimeUsageCumulative)
		events, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"calling tool"}]},"turnComplete":true},"toolCall":{"functionCalls":[{"id":"call-same","name":"lookup","args":{"q":"x"}}]},"usageMetadata":{"promptTokenCount":9,"responseTokenCount":4,"totalTokenCount":13}}`))
		if err != nil {
			t.Fatal(err)
		}
		for _, typ := range []string{"response.created", "response.output_text.delta", "response.output_item.done",
			"response.function_call_arguments.done", "response.output_item.added", "response.done"} {
			if !bridgeHas(t, events, typ) {
				t.Fatalf("%s missing in %v", typ, bridgeTypes(t, events))
			}
		}
		if bridgeCount(t, events, "response.done") != 1 || bridgeCount(t, events, "response.created") != 1 {
			t.Fatalf("duplicate response events: %v", bridgeTypes(t, events))
		}
		if got := bridgeString(bridgeFind(t, events, "response.done"), "response", "status"); got != "completed" {
			t.Fatalf("status = %q", got)
		}
		if in, out := bridgeUsageTokens(t, events); in != 9 || out != 4 {
			t.Fatalf("usage = %d/%d, want 9/4", in, out)
		}
		if b.callNames["call-same"] != "lookup" {
			t.Fatalf("callNames = %v", b.callNames)
		}
	})

	t.Run("same frame toolCall and interrupted", func(t *testing.T) {
		b := ready(provider.RealtimeUsageCumulative)
		events, err := b.UpstreamFrame([]byte(`{"serverContent":{"interrupted":true},"toolCall":{"functionCalls":[{"id":"call-int","name":"lookup","args":{}}]}}`))
		if err != nil {
			t.Fatal(err)
		}
		if !bridgeHas(t, events, "response.function_call_arguments.done") || bridgeCount(t, events, "response.done") != 1 {
			t.Fatalf("events = %v", bridgeTypes(t, events))
		}
		if got := bridgeString(bridgeFind(t, events, "response.done"), "response", "status"); got != "cancelled" {
			t.Fatalf("status = %q", got)
		}
	})

	t.Run("usage modes", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			mode  provider.RealtimeUsageMode
			frame string
		}{
			{"cumulative", provider.RealtimeUsageCumulative,
				`{"usageMetadata":{"promptTokenCount":12,"responseTokenCount":5,"totalTokenCount":17},"serverContent":{"turnComplete":true}}`},
			{"snapshot", provider.RealtimeUsageSnapshot,
				`{"usageMetadata":{"promptTokenCount":12,"responseTokenCount":5,"totalTokenCount":17},"serverContent":{"turnComplete":true}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				b := ready(tc.mode)
				events, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"hi"}]}}}`))
				if err != nil {
					t.Fatal(err)
				}
				if bridgeHas(t, events, "response.done") {
					t.Fatal("response must stay open until boundary")
				}
				events, err = b.UpstreamFrame([]byte(tc.frame))
				if err != nil {
					t.Fatal(err)
				}
				if in, out := bridgeUsageTokens(t, events); in != 12 || out != 5 {
					t.Fatalf("usage = %d/%d, want 12/5", in, out)
				}
				if got := b.usage.Session(); got.PromptTokens != 12 || got.CompletionTokens != 5 {
					t.Fatalf("session usage = %+v", got)
				}
			})
		}
	})

	t.Run("cumulative delta between snapshots", func(t *testing.T) {
		b := ready(provider.RealtimeUsageCumulative)
		if _, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"one"}]}}}`)); err != nil {
			t.Fatal(err)
		}
		first, err := b.UpstreamFrame([]byte(
			`{"usageMetadata":{"promptTokenCount":10,"responseTokenCount":2,"totalTokenCount":12},"serverContent":{"turnComplete":true}}`))
		if err != nil {
			t.Fatal(err)
		}
		if in, out := bridgeUsageTokens(t, first); in != 10 || out != 2 {
			t.Fatalf("first usage = %d/%d", in, out)
		}
		if _, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"two"}]}}}`)); err != nil {
			t.Fatal(err)
		}
		second, err := b.UpstreamFrame([]byte(
			`{"usageMetadata":{"promptTokenCount":13,"responseTokenCount":6,"totalTokenCount":19},"serverContent":{"turnComplete":true}}`))
		if err != nil {
			t.Fatal(err)
		}
		if in, out := bridgeUsageTokens(t, second); in != 3 || out != 4 {
			t.Fatalf("second usage = %d/%d, want 3/4 diff", in, out)
		}
		if got := b.usage.Session(); got.PromptTokens != 13 {
			t.Fatalf("session usage = %+v", got)
		}
	})
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestRealtimeBridge_CloseCodes 钉住不可恢复错误的关闭码归类与脱敏错误事件。
func TestRealtimeBridge_CloseCodes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err  error
		code int
	}{
		{ErrRealtimeBridgeInvalidFrame, 1007},
		{ErrRealtimeBridgeBufferOverflow, 1009},
		{ErrRealtimeBridgeUpstreamFrame, 1011},
		{ErrRealtimeBridgeUpstreamAudioFormat, 1011},
		{ErrRealtimeBridgeGoAway, 1011},
	} {
		if got := int(RealtimeBridgeCloseCode(tc.err)); got != tc.code {
			t.Fatalf("RealtimeBridgeCloseCode(%v) = %d, want %d", tc.err, got, tc.code)
		}
	}
	b := newTestBridge(provider.RealtimeUsageCumulative)
	events, err := b.UpstreamFrame([]byte(`not json`))
	if !errors.Is(err, ErrRealtimeBridgeUpstreamFrame) || !bridgeHas(t, events, "error") {
		t.Fatalf("invalid upstream frame: events=%v err=%v", bridgeTypes(t, events), err)
	}
	// GA error 信封必须复用会话层分类：4xx/1007 → invalid_request_error + code=invalid_frame。
	clientErr := bridgeFind(t, [][]byte{bridgeErrorEvent("invalid_frame", "invalid realtime frame")}, "error")
	if got := bridgeString(clientErr, "error", "type"); got != "invalid_request_error" {
		t.Fatalf("invalid_frame type = %q", got)
	}
	if got := bridgeString(clientErr, "error", "code"); got != "invalid_frame" {
		t.Fatalf("invalid_frame code = %q", got)
	}
	serverErr := bridgeFind(t, [][]byte{bridgeErrorEvent("server_error", "upstream realtime session failed")}, "error")
	if got := bridgeString(serverErr, "error", "type"); got != "server_error" {
		t.Fatalf("server_error type = %q", got)
	}
}

// TestRealtimeBridge_WrapperEvents 钉住决议 1 的三事件触发时机、ID 唯一与内容来源。
func TestRealtimeBridge_WrapperEvents(t *testing.T) {
	t.Parallel()

	b := newTestBridge(provider.RealtimeUsageCumulative)
	if _, _, _, err := bridgeClientFrames(t, b, `{"type":"session.update","session":{}}`); err != nil {
		t.Fatal(err)
	}
	var all [][]byte
	frames := []string{
		`{"serverContent":{"modelTurn":{"parts":[{"text":"hello "},{"text":"world"},{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"` + bridgePCM("pcm") + `"}}]}}}`,
		`{"serverContent":{"generationComplete":true}}`,
		`{"usageMetadata":{"promptTokenCount":5,"responseTokenCount":2,"totalTokenCount":7},"serverContent":{"turnComplete":true}}`,
	}
	for _, f := range frames {
		events, err := b.UpstreamFrame([]byte(f))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, events...)
	}
	// 三事件的触发时机与次数。
	for _, typ := range []string{"conversation.item.added", "response.content_part.done", "response.output_item.done"} {
		if bridgeCount(t, all, typ) != 1 {
			t.Fatalf("%s count = %d in %v", typ, bridgeCount(t, all, typ), bridgeTypes(t, all))
		}
	}
	types := bridgeTypes(t, all)
	indexOf := func(typ string) int {
		for i, got := range types {
			if got == typ {
				return i
			}
		}
		return -1
	}
	if indexOf("conversation.item.added") >= indexOf("response.content_part.added") ||
		indexOf("response.content_part.done") >= indexOf("response.output_item.done") ||
		indexOf("response.output_item.done") >= indexOf("response.done") {
		t.Fatalf("wrapper order wrong: %v", types)
	}
	// 内容来源不回读已发 delta：part / item 不含累计文本或音频 base64。
	part := bridgeFind(t, all, "response.content_part.done")["part"].(map[string]any)
	if part["text"] != "" && part["text"] != nil {
		t.Fatalf("part must not contain accumulated delta: %v", part)
	}
	item := bridgeFind(t, all, "response.output_item.done")["item"].(map[string]any)
	if content, ok := item["content"].([]any); ok && len(content) > 0 {
		t.Fatalf("item must not contain audio/base64 content: %v", item)
	}
	for _, obj := range bridgeObjects(t, all) {
		if strings.Contains(string(mustJSON(t, obj)), bridgePCM("pcm")) &&
			obj["type"] != "response.output_audio.delta" {
			t.Fatalf("audio payload leaked into %v", obj["type"])
		}
	}

	// 第二次响应的所有标识与第一次不同，response.done 只发一次。
	resp1 := bridgeString(bridgeFind(t, all, "response.created"), "response", "id")
	item1 := bridgeString(bridgeFind(t, all, "response.output_item.added"), "item", "id")
	part1 := bridgeString(bridgeFind(t, all, "response.content_part.added"), "part", "id")
	events2, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"again"}]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	done2, err := b.UpstreamFrame([]byte(`{"serverContent":{"turnComplete":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	all2 := append(events2, done2...)
	resp2 := bridgeString(bridgeFind(t, all2, "response.created"), "response", "id")
	item2 := bridgeString(bridgeFind(t, all2, "response.output_item.added"), "item", "id")
	part2 := bridgeString(bridgeFind(t, all2, "response.content_part.added"), "part", "id")
	ids := map[string]bool{}
	for _, id := range []string{resp1, resp2, item1, item2, part1, part2} {
		if id == "" || ids[id] {
			t.Fatalf("duplicate or empty id: %v", []string{resp1, resp2, item1, item2, part1, part2})
		}
		ids[id] = true
	}
	if bridgeCount(t, all2, "response.done") != 1 {
		t.Fatalf("response.done count = %d", bridgeCount(t, all2, "response.done"))
	}
}

// TestRealtimeBridge_LocalCancel 钉住本地取消状态机与取消轮 usage 归属。
func TestRealtimeBridge_LocalCancel(t *testing.T) {
	t.Parallel()

	ready := func() *realtimeBridge {
		b := newTestBridge(provider.RealtimeUsageCumulative)
		if _, _, _, err := bridgeClientFrames(t, b, `{"type":"session.update","session":{}}`); err != nil {
			t.Fatal(err)
		}
		return b
	}

	t.Run("cancel without active response", func(t *testing.T) {
		b := ready()
		_, upstream, client, err := b.ClientFrame([]byte(`{"type":"response.cancel","response_id":"resp_missing"}`))
		if err != nil || len(upstream) != 0 || !bridgeHas(t, client, "error") || bridgeHas(t, client, "response.done") {
			t.Fatalf("client=%v upstream=%v err=%v", bridgeTypes(t, client), upstream, err)
		}
		_, upstream, client, err = b.ClientFrame([]byte(`{"type":"response.cancel"}`))
		if err != nil || len(upstream) != 0 || len(client) != 0 || b.dropRound {
			t.Fatalf("idle cancel must be ignored: client=%v drop=%v", bridgeTypes(t, client), b.dropRound)
		}
	})

	t.Run("cancel closes open item and drops cancelled round until boundary", func(t *testing.T) {
		b := ready()
		if _, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"hi"}]}}}`)); err != nil {
			t.Fatal(err)
		}
		respID := b.responseID
		_, _, cancelEvents, err := b.ClientFrame([]byte(`{"type":"response.cancel","response_id":"` + respID + `"}`))
		if err != nil {
			t.Fatal(err)
		}
		for _, typ := range []string{"response.content_part.done", "response.output_item.done", "response.done"} {
			if bridgeCount(t, cancelEvents, typ) != 1 {
				t.Fatalf("%s count = %d in %v", typ, bridgeCount(t, cancelEvents, typ), bridgeTypes(t, cancelEvents))
			}
		}
		if got := bridgeString(bridgeFind(t, cancelEvents, "response.done"), "response", "status"); got != "cancelled" {
			t.Fatalf("status = %q", got)
		}
		item := bridgeFind(t, cancelEvents, "response.output_item.done")["item"].(map[string]any)
		if item["status"] != "incomplete" {
			t.Fatalf("closed item status = %v, want incomplete", item)
		}
		if !b.dropRound || b.responseOpen || b.responseID != "" {
			t.Fatalf("state after cancel = %+v", b)
		}
		// 丢弃态：输出、generationComplete、转录都不产生事件，也不新建响应。
		for _, f := range []string{
			`{"serverContent":{"modelTurn":{"parts":[{"text":"ignored"},{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"` + bridgePCM("x") + `"}}]}}}`,
			`{"serverContent":{"generationComplete":true}}`,
			`{"serverContent":{"outputTranscription":{"text":"ignored"}}}`,
		} {
			events, err := b.UpstreamFrame([]byte(f))
			if err != nil || len(events) != 0 || b.responseOpen {
				t.Fatalf("drop state emitted %v (err=%v, open=%v)", bridgeTypes(t, events), err, b.responseOpen)
			}
		}
		// 边界只消费，不重复 response.done；退出丢弃态后允许开启新响应。
		boundary, err := b.UpstreamFrame([]byte(`{"serverContent":{"turnComplete":true}}`))
		if err != nil || len(boundary) != 0 || b.dropRound {
			t.Fatalf("boundary events=%v err=%v drop=%v", bridgeTypes(t, boundary), err, b.dropRound)
		}
		events, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"fresh"}]}}}`))
		if err != nil || !bridgeHas(t, events, "response.created") {
			t.Fatalf("new response after boundary = %v err=%v", bridgeTypes(t, events), err)
		}
	})

	t.Run("cancel waiting for response drops until boundary", func(t *testing.T) {
		b := ready()
		if _, _, _, err := bridgeClientFrames(t, b,
			`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":[{"type":"input_text","text":"go"}]}}`,
			`{"type":"response.cancel"}`); err != nil {
			t.Fatal(err)
		}
		if !b.dropRound {
			t.Fatal("waiting client must enter drop state on cancel")
		}
		events, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"discarded"}]}}}`))
		if err != nil || len(events) != 0 {
			t.Fatalf("discarded round emitted %v", bridgeTypes(t, events))
		}
		if _, err := b.UpstreamFrame([]byte(`{"serverContent":{"interrupted":true}}`)); err != nil {
			t.Fatal(err)
		}
		if b.dropRound {
			t.Fatal("interrupted boundary must consume drop state")
		}
	})

	t.Run("cancelled round usage does not leak into next response", func(t *testing.T) {
		b := ready()
		if _, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"hi"}]}}}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := b.UpstreamFrame([]byte(`{"usageMetadata":{"promptTokenCount":9,"responseTokenCount":3,"totalTokenCount":12}}`)); err != nil {
			t.Fatal(err)
		}
		_, _, cancelEvents, err := b.ClientFrame([]byte(`{"type":"response.cancel"}`))
		if err != nil {
			t.Fatal(err)
		}
		if in, out := bridgeUsageTokens(t, cancelEvents); in != 9 || out != 3 {
			t.Fatalf("cancel usage = %d/%d, want 9/3", in, out)
		}
		// 取消后到达的 usage 在边界归属并丢弃，不带到下一响应。
		if _, err := b.UpstreamFrame([]byte(`{"usageMetadata":{"promptTokenCount":14,"responseTokenCount":6,"totalTokenCount":20},"serverContent":{"turnComplete":true}}`)); err != nil {
			t.Fatal(err)
		}
		if b.dropRound {
			t.Fatal("boundary must consume drop state")
		}
		if _, err := b.UpstreamFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"next"}]}}}`)); err != nil {
			t.Fatal(err)
		}
		next, err := b.UpstreamFrame([]byte(`{"serverContent":{"turnComplete":true}}`))
		if err != nil {
			t.Fatal(err)
		}
		if in, out := bridgeUsageTokens(t, next); in != 0 || out != 0 {
			t.Fatalf("next response usage = %d/%d, want 0/0 (no cancelled-round carry)", in, out)
		}
		if got := b.usage.Session(); got.PromptTokens != 14 || got.CompletionTokens != 6 {
			t.Fatalf("session usage = %+v, want cumulative final 14/6", got)
		}
	})
}

// TestRealtimeBridge_UpstreamCloseBeforeSetupComplete 钉住上游 101 后立刻 1007/1008 关闭：
// 客户端收到脱敏错误，缓冲不冲刷、不重复 setup、不挂死/泄漏 goroutine。
func TestRealtimeBridge_UpstreamCloseBeforeSetupComplete(t *testing.T) {

	baseline := runtime.NumGoroutine()
	b := newTestBridge(provider.RealtimeUsageCumulative)
	if _, _, _, err := bridgeClientFrames(t, b,
		`{"type":"session.update","session":{"turn_detection":null}}`,
		string(bridgeAudioFrame(bridgePCM("pending")))); err != nil {
		t.Fatal(err)
	}
	if !b.setupSent || b.setupComplete || len(b.pending) != 1 {
		t.Fatalf("unexpected initial state: %+v", b)
	}
	events := b.UpstreamClosed()
	if !bridgeHas(t, events, "error") {
		t.Fatalf("sanitized error event missing: %v", bridgeTypes(t, events))
	}
	errEvent := bridgeFind(t, events, "error")
	if got := bridgeString(errEvent, "error", "type"); got != "server_error" {
		t.Fatalf("error type = %q", got)
	}
	if msg := bridgeString(errEvent, "error", "message"); msg == "" || strings.Contains(strings.ToLower(msg), "1007") || strings.Contains(strings.ToLower(msg), "1008") {
		t.Fatalf("error message must be sanitized: %q", msg)
	}
	if len(b.pending) != 0 || b.pendingBytes != 0 || len(b.DrainUpstream()) != 0 {
		t.Fatal("buffered frames must be dropped on upstream close")
	}
	if again := b.SetupTimeoutFrames(); len(again.Upstream) != 0 || len(again.Client) != 0 {
		t.Fatal("no second setup after upstream close")
	}
	// 关闭后任何方向的帧都不得再产生输出或阻塞。
	done := make(chan struct{})
	go func() {
		defer close(done)
		s, u, c, err := b.ClientFrame(bridgeAudioFrame(bridgePCM("late")))
		if s != nil || len(u) != 0 || len(c) != 0 || err != nil {
			t.Errorf("late client frame: setup=%v upstream=%v client=%v err=%v", s, u, c, err)
		}
		events, err := b.UpstreamFrame([]byte(`{"setupComplete":{}}`))
		if len(events) != 0 || err != nil || len(b.DrainUpstream()) != 0 {
			t.Errorf("late upstream frame: events=%v err=%v", events, err)
		}
		if len(b.UpstreamClosed()) != 0 {
			t.Error("repeated close must not emit a second error")
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("bridge hung after upstream close")
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > baseline+4 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > baseline+4 {
		t.Fatalf("goroutines = %d, baseline = %d", got, baseline)
	}
}

// TestRealtimeBridge_BufferOverflow 钉住 8 MiB 桥接缓冲 → 1009 关闭码。
func TestRealtimeBridge_BufferOverflow(t *testing.T) {
	t.Parallel()

	b := newRealtimeBridge("gemini-live-test", provider.RealtimeUsageCumulative, provider.RealtimeBridgeBufferBytes)
	// 首帧不是 session.update：setup 立即生成，随后客户端帧持续缓冲直到上限。
	chunk := strings.Repeat("A", 3<<20)
	frame := bridgeAudioFrame(bridgePCM(chunk))
	if _, _, _, err := b.ClientFrame(frame); err != nil {
		t.Fatal(err)
	}
	var lastErr error
	var lastClient [][]byte
	for i := 0; i < 4; i++ {
		_, upstream, client, err := b.ClientFrame(frame)
		if len(upstream) != 0 {
			t.Fatalf("buffered frame must not be forwarded before setupComplete: %v", upstream)
		}
		lastClient = client
		if err != nil {
			lastErr = err
			break
		}
	}
	if !errors.Is(lastErr, ErrRealtimeBridgeBufferOverflow) {
		t.Fatalf("err = %v, want ErrRealtimeBridgeBufferOverflow", lastErr)
	}
	if got := RealtimeBridgeCloseCode(lastErr); got != 1009 {
		t.Fatalf("close code = %d, want 1009", got)
	}
	if !bridgeHas(t, lastClient, "error") {
		t.Fatalf("overflow must emit error event: %v", bridgeTypes(t, lastClient))
	}
	if b.pendingBytes > provider.RealtimeBridgeBufferBytes {
		t.Fatalf("buffered bytes = %d exceeds limit", b.pendingBytes)
	}
	// 超限后 setup 仍唯一，缓冲不再增长。
	before := len(b.pending)
	if _, _, _, err := b.ClientFrame(bridgeAudioFrame(bridgePCM("small"))); !errors.Is(err, ErrRealtimeBridgeBufferOverflow) {
		t.Fatalf("subsequent frame err = %v", err)
	}
	if len(b.pending) != before {
		t.Fatal("buffer grew after overflow")
	}
}
