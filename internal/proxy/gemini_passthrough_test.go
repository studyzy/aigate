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
	"strings"
	"sync"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

type gemUpstreamCall struct {
	method  string
	path    string
	rawQ    string
	headers http.Header
	body    map[string]any
	raw     []byte
}

func TestGeminiPassthroughFidelityAndMaxTokens(t *testing.T) {
	t.Parallel()

	gemReply := mustMarshalMapP(t, map[string]any{
		"responseId":   "resp-native-1",
		"modelVersion": "gemini-2.5-pro-native-upstream",
		"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{
				map[string]any{"functionCall": map[string]any{"name": "f", "id": "fc1", "args": map[string]any{"x": 1}}, "thoughtSignature": "NATIVE_SIG_KEEP"},
			}},
			"finishReason": "STOP",
		}},
		"usageMetadata": map[string]any{
			"promptTokenCount": 20, "candidatesTokenCount": 6, "thoughtsTokenCount": 4,
			"cachedContentTokenCount": 3, "totalTokenCount": 30,
		},
	})

	var mu sync.Mutex
	var calls []gemUpstreamCall
	var e *env
	// startUpstream 在调用 respond 前已消费 r.Body，必须读 e.rec.RawBody()。
	e = newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		raw := append([]byte(nil), e.rec.RawBody()...)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		calls = append(calls, gemUpstreamCall{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), m, raw})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(gemReply)
	})

	m := newProviderModel("gemini-2.5-pro", e.upstream.URL+"/v1beta")
	m.Protocols = []string{model.ModelTypeGemini}
	m.CompatOptions = compatJSON(t, model.CompatOptions{
		UpstreamHeaders: map[string]string{"X-Upstream-Extra": "kept"},
	})
	m = mustCreateProviderModel(t, e.store, m)

	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	svc := mustCreateServiceModel(t, e.store, "hai/gem-native")
	mustAddTarget(t, e.store, svc.ID, m.ID, 0)
	mustBindServiceModels(t, e.store, key.ID, svc.ID)

	inBody := map[string]any{
		"sessionId":      "client-sess-abc",
		"customField123": map[string]any{"keep": true},
		"generationConfig": map[string]any{
			"temperature": 0.5,
		},
		"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "be brief"}}},
		"toolConfig":        map[string]any{"functionCallingConfig": map[string]any{"mode": "AUTO"}},
		"tools": []any{map[string]any{"functionDeclarations": []any{map[string]any{
			"name": "f", "parametersJsonSchema": map[string]any{"type": "object", "additionalProperties": false},
		}}}},
		"contents": []any{
			map[string]any{"role": "model", "parts": []any{map[string]any{"text": "thinking", "thought": true, "thoughtSignature": "REQ_THOUGHT_SIG"}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello native"}}},
		},
	}
	resp := gemPost(t, e, "/v1beta/models/hai/gem-native:generateContent", string(mustMarshalMapP(t, inBody)), map[string]string{
		"x-goog-api-key": token,
		"Authorization":  "Bearer client-bearer-must-not-leak",
		"Cookie":         "client-cookie=must-not-leak",
	})
	out := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, out)
	}
	if out != string(gemReply) {
		t.Fatalf("直通响应应与上游逐字一致（含 modelVersion / thoughtSignature）:\n got=%s\nwant=%s", out, string(gemReply))
	}

	mu.Lock()
	if len(calls) != 1 {
		mu.Unlock()
		t.Fatalf("上游调用次数 = %d, want 1", len(calls))
	}
	c := calls[0]
	mu.Unlock()
	if c.method != http.MethodPost || c.path != "/v1beta/models/gemini-2.5-pro:generateContent" {
		t.Fatalf("上游 method/path = %s %s", c.method, c.path)
	}
	if strings.Contains(c.rawQ, "alt=sse") {
		t.Fatalf("非流式不应带 alt=sse: %s", c.rawQ)
	}
	if c.headers.Get("x-goog-api-key") != testUpstreamSecret || c.headers.Get("Authorization") != "" {
		t.Fatalf("上游鉴权头错误: key=%q auth=%q", c.headers.Get("x-goog-api-key"), c.headers.Get("Authorization"))
	}
	if c.headers.Get("Cookie") != "" {
		t.Fatalf("不应透传客户端 Cookie: %q", c.headers.Get("Cookie"))
	}
	if c.headers.Get("X-Upstream-Extra") != "kept" {
		t.Fatalf("未应用 UpstreamHeaders: %v", c.headers)
	}
	if !strings.Contains(c.headers.Get("Content-Type"), "application/json") {
		t.Fatalf("上游 Content-Type = %q", c.headers.Get("Content-Type"))
	}
	if c.body["model"] != nil || c.body["stream"] != nil {
		t.Fatalf("直通 body 不应注入 model / stream 字段: %v", c.body)
	}
	if c.body["sessionId"] != "client-sess-abc" || c.body["customField123"] == nil || c.body["toolConfig"] == nil {
		t.Fatalf("直通丢失未知字段或 sessionId / toolConfig: %v", c.body)
	}
	gc := c.body["generationConfig"].(map[string]any)
	if gc["maxOutputTokens"] != nil || gc["temperature"].(float64) != 0.5 {
		t.Fatalf("客户端未给 maxOutputTokens 且密钥无上限时，不应注入 maxOutputTokens: %v", gc)
	}
	declParams := c.body["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)["parametersJsonSchema"].(map[string]any)
	if declParams["type"] != "object" || declParams["additionalProperties"] != false {
		t.Fatalf("parametersJsonSchema 未原样保留: %v", declParams)
	}
	parts0 := c.body["contents"].([]any)[0].(map[string]any)["parts"].([]any)
	if parts0[0].(map[string]any)["thoughtSignature"] != "REQ_THOUGHT_SIG" {
		t.Fatalf("请求侧 thoughtSignature 丢失: %v", parts0)
	}

	read := waitUsageLogRows(t, e.dsn, 1)
	row := latestUsageLog(t, read)
	if row.PromptTokens != 20 || row.CompletionTokens != 10 || row.TotalTokens != 30 || row.PromptCacheReadTokens != 3 {
		t.Fatalf("非流式直通记账 usage 异常（thoughtsTokenCount 应计入 completion）: %+v", row)
	}

	// 客户端未给 generationConfig 且 key.MaxTokens<=0：不新建空 generationConfig。
	rNoGC := gemPost(t, e, "/v1beta/models/hai/gem-native:generateContent", `{"contents":[{"role":"user","parts":[{"text":"no gc"}]}]}`, map[string]string{"x-goog-api-key": token})
	_ = readAll(t, rNoGC)
	mu.Lock()
	lastBody := calls[len(calls)-1].body
	mu.Unlock()
	if lastBody["generationConfig"] != nil {
		t.Fatalf("无 generationConfig 且无上限时不应新建 generationConfig: %v", lastBody)
	}

	// 密钥 maxTokens=128：未给→注入 128；给 500→压到 128；给 64→保持 64；完全无 generationConfig→创建并注入 128。
	keyLim, tokenLim := mustCreateKey(t, e.store, e.user.ID, 128)
	mustBindServiceModels(t, e.store, keyLim.ID, svc.ID)
	for _, tc := range []struct {
		name string
		inGC map[string]any
		omit bool
		want float64
	}{
		{"gc without maxOutputTokens", map[string]any{"temperature": 0.5}, false, 128},
		{"client exceeds key limit", map[string]any{"maxOutputTokens": 500}, false, 128},
		{"client below key limit", map[string]any{"maxOutputTokens": 64}, false, 64},
		{"no generationConfig", nil, true, 128},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			before := len(calls)
			mu.Unlock()
			payload := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}
			if !tc.omit {
				payload["generationConfig"] = tc.inGC
			}
			r := gemPost(t, e, "/v1beta/models/hai/gem-native:generateContent", string(mustMarshalMapP(t, payload)), map[string]string{"x-goog-api-key": tokenLim})
			_ = readAll(t, r)
			mu.Lock()
			gotBody := calls[before].body
			mu.Unlock()
			gotGC, ok := gotBody["generationConfig"].(map[string]any)
			if !ok {
				t.Fatalf("generationConfig 缺失: %v", gotBody)
			}
			got, ok := gotGC["maxOutputTokens"].(float64)
			if !ok || got != tc.want {
				t.Fatalf("maxOutputTokens = %v, want %v", gotGC["maxOutputTokens"], tc.want)
			}
		})
	}

	// 模型声明 MaxOutputTokens 只压客户端已给的 maxOutputTokens，客户端未给时不主动补齐。
	mCap := newProviderModel("gem-cap-only", e.upstream.URL+"/v1beta")
	mCap.Protocols = []string{model.ModelTypeGemini}
	mCap.MaxOutputTokens = 100
	mCap = mustCreateProviderModel(t, e.store, mCap)
	_, tokenCap := mustCreateKey(t, e.store, e.user.ID, 0, mCap.ID)

	rCap1 := gemPost(t, e, "/v1beta/models/gem-cap-only:generateContent",
		`{"generationConfig":{"maxOutputTokens":500},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		map[string]string{"x-goog-api-key": tokenCap})
	_ = readAll(t, rCap1)
	mu.Lock()
	gcCap1 := calls[len(calls)-1].body["generationConfig"].(map[string]any)
	mu.Unlock()
	if gcCap1["maxOutputTokens"].(float64) != 100 {
		t.Fatalf("模型 MaxOutputTokens=100 应压低客户端 500 到 100，实际: %v", gcCap1)
	}

	rCap2 := gemPost(t, e, "/v1beta/models/gem-cap-only:generateContent",
		`{"generationConfig":{"temperature":0.3},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		map[string]string{"x-goog-api-key": tokenCap})
	_ = readAll(t, rCap2)
	mu.Lock()
	gcCap2 := calls[len(calls)-1].body["generationConfig"].(map[string]any)
	mu.Unlock()
	if gcCap2["maxOutputTokens"] != nil {
		t.Fatalf("客户端未给 maxOutputTokens 时不应因模型上限主动补齐: %v", gcCap2)
	}
}

func TestGeminiPassthroughStreamSSEAndJSONArray(t *testing.T) {
	t.Parallel()

	sse := "data: " + string(mustMarshalMapP(t, map[string]any{
		"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "part one"}}}}},
	})) + "\n\n" +
		"data: " + string(mustMarshalMapP(t, map[string]any{
		"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "part two"}}}, "finishReason": "STOP"}},
	})) + "\n\n" +
		// finishReason 之后的尾随 usage 帧也必须完整透传并用于记账。
		"data: " + string(mustMarshalMapP(t, map[string]any{
		"usageMetadata": map[string]any{"promptTokenCount": 4, "candidatesTokenCount": 3, "thoughtsTokenCount": 2, "totalTokenCount": 9},
	})) + "\n\n"

	var mu sync.Mutex
	var paths, rawQueries, accepts, apiKeys []string
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		rawQueries = append(rawQueries, r.URL.RawQuery)
		accepts = append(accepts, r.Header.Get("Accept"))
		apiKeys = append(apiKeys, r.Header.Get("x-goog-api-key"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	})
	m := newProviderModel("gem-flash", e.upstream.URL+"/v1beta")
	m.Protocols = []string{model.ModelTypeGemini}
	m = mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)

	r1 := gemPost(t, e, "/v1beta/models/gem-flash:streamGenerateContent?alt=sse", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
	sseOut := readAll(t, r1)
	if r1.StatusCode != http.StatusOK || !strings.Contains(r1.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE 响应状态/类型错: %d %s", r1.StatusCode, r1.Header.Get("Content-Type"))
	}
	if !strings.Contains(sseOut, "part one") || !strings.Contains(sseOut, "part two") || strings.Contains(sseOut, "[DONE]") {
		t.Fatalf("SSE 直通内容异常: %s", sseOut)
	}
	if strings.Count(sseOut, "data:") != 3 || !strings.Contains(sseOut, "totalTokenCount") {
		t.Fatalf("SSE 直通未透传 finishReason 后的尾随帧或帧数不对: %s", sseOut)
	}

	mu.Lock()
	if len(paths) != 1 || paths[0] != "/v1beta/models/gem-flash:streamGenerateContent" || rawQueries[0] != "alt=sse" {
		t.Fatalf("流式上游 URL 错误: paths=%v rawQ=%v", paths, rawQueries)
	}
	if accepts[0] != "text/event-stream" || apiKeys[0] != testUpstreamSecret {
		t.Fatalf("流式上游 Accept/x-goog-api-key 错误: accept=%q key=%q", accepts[0], apiKeys[0])
	}
	mu.Unlock()

	read := waitUsageLogRows(t, e.dsn, 1)
	row := latestUsageLog(t, read)
	if row.PromptTokens != 4 || row.CompletionTokens != 5 || row.TotalTokens != 9 {
		t.Fatalf("流式旁路 usage 记账异常（应取尾帧且 thoughts 计入 completion）: %+v", row)
	}

	r2 := gemPost(t, e, "/v1beta/models/gem-flash:streamGenerateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
	arrOut := readAll(t, r2)
	if r2.StatusCode != http.StatusOK || !strings.Contains(r2.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("非 alt=sse 响应类型错: %d %s", r2.StatusCode, r2.Header.Get("Content-Type"))
	}
	var arr []map[string]any
	if err := json.Unmarshal([]byte(arrOut), &arr); err != nil {
		t.Fatalf("非 alt=sse 不是合法 JSON 数组: %s err=%v", arrOut, err)
	}
	if len(arr) != 3 {
		t.Fatalf("数组帧数 = %d want 3: %s", len(arr), arrOut)
	}
	um, ok := arr[2]["usageMetadata"].(map[string]any)
	if !ok || um["promptTokenCount"].(float64) != 4 {
		t.Fatalf("数组最后一帧缺尾随 usageMetadata: %v", arr[2])
	}
}

func TestGeminiPassthroughErrorNormalization(t *testing.T) {
	t.Parallel()

	longMsg := strings.Repeat("错", 1500)
	rawGemErr := `{"error":{"code":429,"message":"quota exceeded","status":"RESOURCE_EXHAUSTED"}}`

	cases := []struct {
		name        string
		upStatus    int
		upBody      string
		upCT        string
		pathSuffix  string
		wantStatus  int
		wantStatusS string
		wantContain string
		mustNotHave string
		verbatim    bool
	}{
		{
			name: "openai error.type wrapped", upStatus: 500, upCT: "application/json",
			upBody:     `{"error":{"message":"boom","type":"server_error"}}`,
			pathSuffix: ":generateContent", wantStatus: 500, wantStatusS: "INTERNAL",
			wantContain: "boom", mustNotHave: "server_error",
		},
		{
			name: "openai error.type on stream non-alt-sse stays single JSON object", upStatus: 400, upCT: "application/json",
			upBody:     `{"error":{"message":"bad arg","type":"invalid_request_error"}}`,
			pathSuffix: ":streamGenerateContent", wantStatus: 400, wantStatusS: "INVALID_ARGUMENT",
			wantContain: "bad arg", mustNotHave: "invalid_request_error",
		},
		{
			name: "anthropic type:error retryable without fallback wrapped", upStatus: 503, upCT: "application/json",
			upBody:     `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			pathSuffix: ":generateContent", wantStatus: 503, wantStatusS: "UNAVAILABLE",
			wantContain: "Overloaded", mustNotHave: "overloaded_error",
		},
		{
			name: "missing error.status wrapped", upStatus: 400, upCT: "application/json",
			upBody:     `{"error":{"code":400,"message":"missing status"}}`,
			pathSuffix: ":generateContent", wantStatus: 400, wantStatusS: "INVALID_ARGUMENT",
			wantContain: "missing status",
		},
		{
			name: "html error page wrapped", upStatus: 502, upCT: "text/html",
			upBody:     `<html><body>Bad Gateway</body></html>`,
			pathSuffix: ":generateContent", wantStatus: 502, wantStatusS: "UNAVAILABLE",
			wantContain: "upstream request failed with status 502", mustNotHave: "<html>",
		},
		{
			name: "plain text error wrapped", upStatus: 400, upCT: "text/plain",
			upBody:     `plain failure`,
			pathSuffix: ":generateContent", wantStatus: 400, wantStatusS: "INVALID_ARGUMENT",
			wantContain: "upstream request failed with status 400", mustNotHave: "plain failure",
		},
		{
			name: "top level message fallback", upStatus: 400, upCT: "application/json",
			upBody:     `{"message":"top-level reason"}`,
			pathSuffix: ":generateContent", wantStatus: 400, wantStatusS: "INVALID_ARGUMENT",
			wantContain: "top-level reason",
		},
		{
			name: "standard Gemini envelope on 429 passthrough verbatim", upStatus: 429, upCT: "application/json",
			upBody:     rawGemErr,
			pathSuffix: ":generateContent", wantStatus: 429, wantStatusS: "RESOURCE_EXHAUSTED",
			wantContain: "quota exceeded", verbatim: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.upCT)
				w.WriteHeader(tc.upStatus)
				_, _ = io.WriteString(w, tc.upBody)
			})
			m := newProviderModel("gem-err-m", e.upstream.URL+"/v1beta")
			m.Protocols = []string{model.ModelTypeGemini}
			m = mustCreateProviderModel(t, e.store, m)
			_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)

			r := gemPost(t, e, "/v1beta/models/gem-err-m"+tc.pathSuffix, gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
			out := readAll(t, r)
			if r.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", r.StatusCode, tc.wantStatus, out)
			}
			if tc.verbatim {
				if out != tc.upBody {
					t.Fatalf("标准 Gemini 错误信封未原样透传: got=%s want=%s", out, tc.upBody)
				}
				return
			}
			assertGeminiErrorShape(t, r.Header.Get("Content-Type"), out, tc.wantStatus)
			assertGeminiErrorStatus(t, out, tc.wantStatusS)
			if tc.pathSuffix == ":streamGenerateContent" && strings.TrimSpace(out)[0] != '{' {
				t.Fatalf("非 alt=sse 流式上游报错必须输出单份 JSON 对象: %s", out)
			}
			if !strings.Contains(out, tc.wantContain) {
				t.Fatalf("错误响应缺少期望内容 %q: %s", tc.wantContain, out)
			}
			if tc.mustNotHave != "" && strings.Contains(out, tc.mustNotHave) {
				t.Fatalf("错误响应泄漏了 %q: %s", tc.mustNotHave, out)
			}
		})
	}

	t.Run("long unicode message truncated to 1024 runes", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": longMsg}})
		e := newEnv(t, respondConstantJSON(http.StatusBadRequest, string(body)))
		m := newProviderModel("gem-long-msg", e.upstream.URL+"/v1beta")
		m.Protocols = []string{model.ModelTypeGemini}
		m = mustCreateProviderModel(t, e.store, m)
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)
		r := gemPost(t, e, "/v1beta/models/gem-long-msg:generateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
		out := readAll(t, r)
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s", r.StatusCode, out)
		}
		var parsed struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatal(err)
		}
		if got := len([]rune(parsed.Error.Message)); got != 1024 {
			t.Fatalf("截断后 rune 数 = %d, want 1024", got)
		}
	})
}

func TestGeminiPassthroughFallbackBetweenGeminiUpstreams(t *testing.T) {
	t.Parallel()

	gemReplyB := string(mustMarshalMapP(t, map[string]any{
		"candidates": []any{map[string]any{
			"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "gem-b native ok"}}},
			"finishReason": "STOP",
		}},
		"usageMetadata": map[string]any{"promptTokenCount": 5, "candidatesTokenCount": 3, "totalTokenCount": 8},
	}))
	gemSrvA, gemRecA := startUpstream(t, respondConstantJSON(http.StatusInternalServerError,
		`{"error":{"code":500,"message":"gem-a down","status":"INTERNAL"}}`))
	gemSrvB, gemRecB := startUpstream(t, respondConstantJSON(http.StatusOK, gemReplyB))

	e := newEnv(t, respondConstantJSON(http.StatusOK, gemReplyB))

	mA := newProviderModel("gem-up-a", gemSrvA.URL+"/v1beta")
	mA.Protocols = []string{model.ModelTypeGemini}
	mA = mustCreateProviderModel(t, e.store, withCompat(mA, compatJSON(t, model.CompatOptions{Fallback: model.FallbackOn})))

	mB := newProviderModel("gem-up-b", gemSrvB.URL+"/v1beta")
	mB.Protocols = []string{model.ModelTypeGemini}
	mB = mustCreateProviderModel(t, e.store, mB)

	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	seedCandidateChain(t, e.store, key, "gem-fb-native", mA, mB)

	r := gemPost(t, e, "/v1beta/models/gem-fb-native:generateContent", gemSimpleReqBody(), map[string]string{"x-goog-api-key": token})
	out := readAll(t, r)
	if r.StatusCode != http.StatusOK || !strings.Contains(out, "gem-b native ok") {
		t.Fatalf("Gemini→Gemini fallback 失败: status=%d body=%s", r.StatusCode, out)
	}
	if gemRecA.Calls() != 1 || gemRecB.Calls() != 1 {
		t.Fatalf("上游调用次数异常: A=%d B=%d", gemRecA.Calls(), gemRecB.Calls())
	}
	if gemRecA.Path() != "/v1beta/models/gem-up-a:generateContent" || gemRecB.Path() != "/v1beta/models/gem-up-b:generateContent" {
		t.Fatalf("Gemini→Gemini fallback 上游 path 错误: A=%s B=%s", gemRecA.Path(), gemRecB.Path())
	}
	if gemRecB.Header("x-goog-api-key") != testUpstreamSecret {
		t.Fatalf("备选 Gemini 上游鉴权头错误: %q", gemRecB.Header("x-goog-api-key"))
	}
	if b := gemRecB.Body(); b == nil || b["model"] != nil {
		t.Fatalf("Gemini 直通 fallback body 不应被写入 OpenAI model 字段: %v", b)
	}
}

func TestGeminiPassthroughActionErrorMessages(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := newProviderModel("gem-act", e.upstream.URL+"/v1beta")
	m.Protocols = []string{model.ModelTypeGemini}
	m = mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, m.ID)
	h := map[string]string{"x-goog-api-key": token}

	readMsg := func(raw string) string {
		t.Helper()
		var parsed struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatalf("错误体非 JSON: %v body=%s", err, raw)
		}
		return parsed.Error.Message
	}

	r1 := gemPost(t, e, "/v1beta/models/gem-act", gemSimpleReqBody(), h)
	b1 := readAll(t, r1)
	wantMissing := "model action is required, expected <model>:generateContent or <model>:streamGenerateContent"
	if r1.StatusCode != http.StatusBadRequest || readMsg(b1) != wantMissing {
		t.Fatalf("缺冒号文案不符: %d %s", r1.StatusCode, b1)
	}
	assertGeminiErrorShape(t, r1.Header.Get("Content-Type"), b1, http.StatusBadRequest)

	r2 := gemPost(t, e, "/v1beta/models/gem-act:embedContent", gemSimpleReqBody(), h)
	b2 := readAll(t, r2)
	if r2.StatusCode != http.StatusNotFound || readMsg(b2) != "unsupported action: embedContent" {
		t.Fatalf("未知 action 文案不符: %d %s", r2.StatusCode, b2)
	}
	assertGeminiErrorShape(t, r2.Header.Get("Content-Type"), b2, http.StatusNotFound)
}
