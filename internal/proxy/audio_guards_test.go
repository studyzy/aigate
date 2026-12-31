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

// 本文件钉住跨入口守卫闭合：语音合成 / 语音转写模型在非音频入口（chat / messages /
// responses / decisions / embeddings / images / images edits / rerank / gemini / realtime /
// batches / custom）必须 400 且上游零请求。
//
// 候选过滤（candidatesForKind 按协议族）先于入口协议守卫，因此常见结果为
// no available upstream model；批次入口不在候选阶段收窄，由出站协议守卫返回
// unsupported upstream protocol for batches。

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

const audioGuardModelID = "audio-guard-up"

// newAudioGuardEnv 绑定一个语音族上游模型（openai-speech / openai-transcriptions）到新建密钥。
func newAudioGuardEnv(t *testing.T, protocolType string) (*env, string, *model.AIModel) {
	t.Helper()
	e := newEnv(t, respondConstantJSON(http.StatusOK, `{"object":"list","data":[]}`))
	var m *model.AIModel
	switch protocolType {
	case model.ModelTypeSpeech:
		m = speechModel(audioGuardModelID, e.upstream.URL+"/v1")
	case model.ModelTypeTranscriptions:
		m = transcriptionModel(audioGuardModelID, e.upstream.URL+"/v1")
	default:
		t.Fatalf("unsupported audio protocol %q", protocolType)
	}
	created := mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(created.ID, 0))
	return e, token, created
}

// TestAudioFamilyRejectedByOtherIngresses 覆盖 12 个非音频入口：speech 与 transcription
// 两类模型都返回 400 且 mock 上游零请求。
func TestAudioFamilyRejectedByOtherIngresses(t *testing.T) {
	t.Parallel()

	const (
		noUpstream        = "no available upstream model for this model"
		batchUnsupported  = "unsupported upstream protocol for batches"
		unsupportedStatus = http.StatusBadRequest
	)

	entries := []struct {
		name    string
		wantMsg string
		run     func(t *testing.T, e *env, token, modelName, wantMsg string)
	}{
		{
			name: "chat", wantMsg: noUpstream,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				resp := postJSON(t, e, "/v1/chat/completions", token,
					`{"model":"`+modelName+`","messages":[{"role":"user","content":"hi"}]}`)
				assertErrorResponse(t, resp, unsupportedStatus, wantMsg)
			},
		},
		{
			name: "messages", wantMsg: noUpstream,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				resp := postJSON(t, e, "/v1/messages", token,
					`{"model":"`+modelName+`","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
				if msg := assertAnthropicError(t, resp, unsupportedStatus, "invalid_request_error"); msg != wantMsg {
					t.Fatalf("error.message = %q, want %q", msg, wantMsg)
				}
			},
		},
		{
			name: "responses", wantMsg: noUpstream,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				resp := postJSON(t, e, "/v1/responses", token,
					`{"model":"`+modelName+`","input":"hi"}`)
				assertResponsesError(t, resp, unsupportedStatus, wantMsg)
			},
		},
		{
			name: "decisions", wantMsg: noUpstream,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				resp := postJSON(t, e, "/v1/decisions", token,
					`{"model":"`+modelName+`","input":"hello","questions":[{"type":"predicate","name":"reachable","instructions":"Is it reachable?"}]}`)
				assertErrorResponse(t, resp, unsupportedStatus, wantMsg)
			},
		},
		{
			name: "embeddings", wantMsg: noUpstream,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				resp := postJSON(t, e, "/v1/embeddings", token,
					`{"model":"`+modelName+`","input":"hi"}`)
				assertErrorResponse(t, resp, unsupportedStatus, wantMsg)
			},
		},
		{
			name: "images", wantMsg: noUpstream,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				resp := postJSON(t, e, "/v1/images/generations", token,
					`{"model":"`+modelName+`","prompt":"cat"}`)
				assertErrorResponse(t, resp, unsupportedStatus, wantMsg)
			},
		},
		{
			name: "images edits", wantMsg: noUpstream,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				body, ct := buildTranscriptionForm(t,
					transcriptionFormField{name: "model", value: modelName},
					transcriptionFormField{name: "image", value: "img", filename: "a.png", contentType: "image/png"},
				)
				resp := e.postImageEdits(t, token, body, ct)
				assertErrorResponse(t, resp, unsupportedStatus, wantMsg)
			},
		},
		{
			name: "rerank", wantMsg: noUpstream,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				resp := postJSON(t, e, "/v1/rerank", token,
					`{"model":"`+modelName+`","query":"q","documents":["a"]}`)
				assertErrorResponse(t, resp, unsupportedStatus, wantMsg)
			},
		},
		{
			name: "gemini", wantMsg: noUpstream,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				resp := gemPost(t, e, "/v1beta/models/"+modelName+":generateContent", gemSimpleReqBody(),
					map[string]string{"x-goog-api-key": token})
				raw := readAll(t, resp)
				if resp.StatusCode != unsupportedStatus {
					t.Fatalf("status = %d, want 400 (body=%s)", resp.StatusCode, raw)
				}
				assertGeminiErrorShape(t, resp.Header.Get("Content-Type"), raw, unsupportedStatus)
				var obj struct {
					Error struct {
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal([]byte(raw), &obj); err != nil {
					t.Fatalf("decode gemini error: %v (body=%s)", err, raw)
				}
				if obj.Error.Message != wantMsg {
					t.Fatalf("error.message = %q, want %q", obj.Error.Message, wantMsg)
				}
			},
		},
		{
			name: "realtime", wantMsg: noUpstream,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				conn, resp, err := rtDial(t, e, rtPath(t, modelName),
					rtDialOptions(map[string]string{"Authorization": "Bearer " + token}))
				if err == nil {
					rtCloseClient(conn)
					t.Fatal("dial succeeded, want HTTP 400 rejection")
				}
				if resp == nil {
					t.Fatalf("dial error = %v without HTTP response, want 400", err)
				}
				envelope := assertRTEnvelope(t, resp, unsupportedStatus)
				if envelope.Error.Message != wantMsg {
					t.Fatalf("error.message = %q, want %q", envelope.Error.Message, wantMsg)
				}
			},
		},
		{
			name: "batches", wantMsg: batchUnsupported,
			run: func(t *testing.T, e *env, token, modelName, wantMsg string) {
				resp := postBatch(t, e, token, "/v1/batches",
					`{"model":"`+modelName+`","input_file_id":"file-1","endpoint":"/v1/chat/completions","completion_window":"24h"}`)
				assertErrorResponse(t, resp, unsupportedStatus, wantMsg)
			},
		},
	}

	for _, family := range []struct{ name, protocol string }{
		{"speech", model.ModelTypeSpeech},
		{"transcription", model.ModelTypeTranscriptions},
	} {
		for _, tc := range entries {
			t.Run(family.name+"/"+tc.name, func(t *testing.T) {
				e, token, pm := newAudioGuardEnv(t, family.protocol)
				tc.run(t, e, token, pm.ModelID, tc.wantMsg)
				if e.rec.Calls() != 0 {
					t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
				}
			})
		}
	}
}

// TestCustomIngressRejectsAudioModels 验证自定义透传入口（KindCustom）不接受语音族候选。
func TestCustomIngressRejectsAudioModels(t *testing.T) {
	t.Parallel()

	for _, family := range []struct{ name, protocol string }{
		{"speech", model.ModelTypeSpeech},
		{"transcription", model.ModelTypeTranscriptions},
	} {
		t.Run(family.name, func(t *testing.T) {
			e, _, pm := newAudioGuardEnv(t, family.protocol)
			svc := mustAddCandidateService(t, e.store, "audio-custom", pm)
			key, token := mustCreateKey(t, e.store, e.user.ID, 0)
			mustBindServiceModels(t, e.store, key.ID, svc.ID)

			resp := doCustomRequest(t, e, nil, http.MethodGet, "/custom/audio-custom", token, nil, nil)
			assertErrorResponse(t, resp, http.StatusBadRequest, "no available upstream model for this model")
			if e.rec.Calls() != 0 {
				t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
			}
		})
	}
}
