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

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/proxy"
)

// gemFix14SSEFrame 组装一帧 Gemini 原生 SSE 文本（含结尾空行）。
func gemFix14SSEFrame(text, finishReason string) string {
	m := map[string]any{
		"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": text}}},
		}},
	}
	if finishReason != "" {
		m["candidates"].([]any)[0].(map[string]any)["finishReason"] = finishReason
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return "data: " + string(b) + "\n\n"
}

// gemFix14WriteTruncatedSSE 声明更大的 Content-Length 后只写前两帧即返回，
// 使上游客户端在读完已发字节后读到非 EOF 的 unexpected EOF（模拟流中途断连）。
func gemFix14WriteTruncatedSSE(w http.ResponseWriter) {
	payload := gemFix14SSEFrame("part-one", "") + gemFix14SSEFrame("part-two", "")
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)+4096))
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, payload)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func TestGeminiFix14JSONArrayStreamDoesNotFakeClose(t *testing.T) {
	t.Parallel()

	t.Run("passthrough_unexpected_eof", func(t *testing.T) {
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
			gemFix14WriteTruncatedSSE(w)
		})
		pm, token := gemGuardBindGemini(t, e, "fix14-cut-native", e.upstream.URL+"/v1beta", 0)
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("已开始流式输出的中途断流保持已提交状态码 200: got %d body=%s", resp.StatusCode, out)
		}
		if !strings.Contains(out, "part-one") {
			t.Fatalf("应已收到首帧部分数据，以证明非空响应被截断: %q", out)
		}
		var arr []map[string]any
		if err := json.Unmarshal([]byte(out), &arr); err == nil {
			t.Fatalf("流中途失败不得伪造闭合 JSON 数组：客户端不应能解析为完整数组（len=%d）: %s", len(arr), out)
		}
	})

	t.Run("passthrough_normal_eof_closes", func(t *testing.T) {
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, gemFix14SSEFrame("ok-one", ""))
			_, _ = io.WriteString(w, gemFix14SSEFrame("ok-two", "STOP"))
		})
		pm, token := gemGuardBindGemini(t, e, "fix14-ok-native", e.upstream.URL+"/v1beta", 0)
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status=%d body=%s", resp.StatusCode, out)
		}
		var arr []map[string]any
		if err := json.Unmarshal([]byte(out), &arr); err != nil || len(arr) != 2 {
			t.Fatalf("正常 EOF 的非 alt=sse 流式仍须闭合为 2 元素 JSON 数组: err=%v arr=%v body=%s", err, arr, out)
		}
		lastCands, ok := arr[1]["candidates"].([]any)
		if !ok || len(lastCands) == 0 || lastCands[0].(map[string]any)["finishReason"] != "STOP" {
			t.Fatalf("正常收尾最后一帧须含 finishReason=STOP: %v", arr[1])
		}
	})

	t.Run("guardrail_sink_abort_does_not_fake_close", func(t *testing.T) {
		e, eng := newGuardrailEnv(t, func(w http.ResponseWriter, r *http.Request) {
			gemFix14WriteTruncatedSSE(w)
		})
		// keyword post_call 固定 stream_mode=observe（直通客户端字节、结束后跑 Observe）；
		// 上游断流触发 sink.Abort 丢弃残余时，外层仍不得给数组补 "]"。
		proxy.CreateKeywordGuardrailForTest(t, e.store, proxy.KeywordGuardrailSpec{
			Name: "fix14-post-observe", Hooks: `["post_call"]`,
			Config: `{"words":[{"value":"never-match-word","action":"block"}]}`, BindSite: true,
		})
		proxy.ReloadGuardrailEngineForTest(t, eng)
		pm, token := gemGuardBindGemini(t, e, "fix14-gr-cut-native", e.upstream.URL+"/v1beta", 0)
		resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":streamGenerateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, resp)
		if !strings.Contains(out, "part-one") {
			t.Fatalf("observe 模式应先透出部分增量再断流: status=%d body=%s", resp.StatusCode, out)
		}
		var arr []map[string]any
		if err := json.Unmarshal([]byte(out), &arr); err == nil {
			t.Fatalf("guardrail sink Abort 后不得伪造闭合 JSON 数组（解析出 len=%d）: %s", len(arr), out)
		}
	})
}

func TestGeminiFix14PassthroughNativeNotBlockedByBridgePrecheck(t *testing.T) {
	t.Parallel()

	nativeReply := gemGuardGeminiReply("native passthrough ok")

	cases := []struct {
		name     string
		modelID  string
		body     string
		assertUp func(t *testing.T, up map[string]any)
	}{
		{
			name:    "candidate_count_2_passthrough",
			modelID: "fix14-cand2-native",
			body:    `{"contents":[{"role":"user","parts":[{"text":"multi"}]}],"generationConfig":{"candidateCount":2}}`,
			assertUp: func(t *testing.T, up map[string]any) {
				gc, _ := up["generationConfig"].(map[string]any)
				if gc["candidateCount"] != float64(2) {
					t.Fatalf("直通 generationConfig.candidateCount 必须原样为 2: %v", gc)
				}
			},
		},
		{
			name:    "pure_pdf_inline_data_passthrough",
			modelID: "fix14-pdf-native",
			body:    `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"application/pdf","data":"JVBERi0xLjQ="}}]}]}`,
			assertUp: func(t *testing.T, up map[string]any) {
				parts := up["contents"].([]any)[0].(map[string]any)["parts"].([]any)
				in, ok := parts[0].(map[string]any)["inlineData"].(map[string]any)
				if !ok || in["mimeType"] != "application/pdf" || in["data"] != "JVBERi0xLjQ=" {
					t.Fatalf("纯 PDF inlineData part 必须原样直传到上游: %v", up["contents"])
				}
			},
		},
		{
			name:    "pure_audio_inline_data_passthrough",
			modelID: "fix14-audio-native",
			body:    `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"audio/mp3","data":"AAAA"}}]}]}`,
			assertUp: func(t *testing.T, up map[string]any) {
				parts := up["contents"].([]any)[0].(map[string]any)["parts"].([]any)
				in, ok := parts[0].(map[string]any)["inlineData"].(map[string]any)
				if !ok || in["mimeType"] != "audio/mp3" || in["data"] != "AAAA" {
					t.Fatalf("纯音频 inlineData part 必须原样直传到上游: %v", up["contents"])
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, respondConstantJSON(http.StatusOK, nativeReply))
			pm := newProviderModel(tc.modelID, e.upstream.URL+"/v1beta")
			pm.Protocols = []string{model.ModelTypeGemini}
			pm = mustCreateProviderModel(t, e.store, pm)
			_, token := mustCreateKey(t, e.store, e.user.ID, 0, pm.ID)

			resp := gemPost(t, e, "/v1beta/models/"+pm.ModelID+":generateContent", tc.body, map[string]string{"x-goog-api-key": token})
			out := readAll(t, resp)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("原生直通不得被桥接前置严格转换误杀: status=%d body=%s", resp.StatusCode, out)
			}
			if out != nativeReply || e.rec.Calls() != 1 {
				t.Fatalf("直通响应应原样返回且上游调用 1 次: calls=%d body=%s", e.rec.Calls(), out)
			}
			var up map[string]any
			if err := json.Unmarshal(e.rec.RawBody(), &up); err != nil {
				t.Fatalf("上游收到的直通 body 非 JSON: %v", err)
			}
			tc.assertUp(t, up)
		})
	}
}

func TestGeminiFix14BridgeRejectsCandidateCountAndNonConvertibleBody(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := mustCreateProviderModel(t, e.store, newProviderModel("fix14-open-bridge", e.upstream.URL+"/v1"))
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)

	cases := []struct {
		name        string
		body        string
		wantMessage string
	}{
		{
			name:        "bridge_candidate_count_2_still_400",
			body:        `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"candidateCount":2}}`,
			wantMessage: "candidateCount > 1",
		},
		{
			name:        "bridge_pure_pdf_without_convertible_message_still_400",
			body:        `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"application/pdf","data":"JVBERi0xLjQ="}}]}]}`,
			wantMessage: "contents",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := e.rec.Calls()
			resp := gemPost(t, e, "/v1beta/models/"+m.ModelID+":generateContent", tc.body, map[string]string{"x-goog-api-key": token})
			out := readAll(t, resp)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("桥接路径严格校验失败应回 400: status=%d body=%s", resp.StatusCode, out)
			}
			assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), out, http.StatusBadRequest)
			assertGeminiErrorStatus(t, out, "INVALID_ARGUMENT")
			var envelope map[string]any
			_ = json.Unmarshal([]byte(out), &envelope)
			msg := ""
			if errObj, ok := envelope["error"].(map[string]any); ok {
				msg, _ = errObj["message"].(string)
			}
			if !strings.Contains(msg, tc.wantMessage) {
				t.Fatalf("错误信息应包含 %q: msg=%q body=%s", tc.wantMessage, msg, out)
			}
			if e.rec.Calls() != before {
				t.Fatalf("桥接参数拒绝后不得打到 OpenAI 上游: before=%d after=%d", before, e.rec.Calls())
			}
		})
	}
}
