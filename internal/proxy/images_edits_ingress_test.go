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

// 本文件钉住图片编辑入口 POST /v1/images/edits：入站校验状态码、model 替换与 part 保真、
// 协议守卫/配额/限流、usage 记账与兜底、fallback 换 target 后仍用原始 boundary 重组。

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/ratelimit"
)

// imageEditIngressField 描述一个入站 multipart 文本或文件 part。
type imageEditIngressField struct {
	name, value, filename, contentType string
}

// buildImageEditIngressBody 按给定顺序构造 multipart 请求体，返回 body 与 Content-Type。
func buildImageEditIngressBody(t *testing.T, fields ...imageEditIngressField) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, f := range fields {
		if f.filename != "" {
			h := make(textproto.MIMEHeader)
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, f.name, f.filename))
			if f.contentType != "" {
				h.Set("Content-Type", f.contentType)
			}
			p, err := w.CreatePart(h)
			if err != nil {
				t.Fatalf("CreatePart: %v", err)
			}
			if _, err := io.WriteString(p, f.value); err != nil {
				t.Fatalf("write file part: %v", err)
			}
			continue
		}
		if err := w.WriteField(f.name, f.value); err != nil {
			t.Fatalf("WriteField: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return buf.Bytes(), w.FormDataContentType()
}

// imageEditIngressPart 是 mock 上游收到的一个有序 part 快照。
type imageEditIngressPart struct {
	name, filename, contentType, value string
}

// parseImageEditIngressBody 解析 mock 上游收到的 multipart body。
func parseImageEditIngressBody(t *testing.T, contentType string, body []byte) []imageEditIngressPart {
	t.Helper()
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatalf("ParseMediaType(%q): %v", contentType, err)
	}
	r := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var out []imageEditIngressPart
	for {
		p, err := r.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("NextPart: %v", err)
		}
		v, err := io.ReadAll(p)
		if err != nil {
			t.Fatalf("ReadAll part: %v", err)
		}
		out = append(out, imageEditIngressPart{
			name:        p.FormName(),
			filename:    p.FileName(),
			contentType: p.Header.Get("Content-Type"),
			value:       string(v),
		})
	}
	return out
}

// postImageEdits 向被测网关发出一次 POST /v1/images/edits。
func (e *env) postImageEdits(t *testing.T, token string, body []byte, contentType string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.server.URL+"/v1/images/edits", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build image edits request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do image edits request: %v", err)
	}
	return resp
}

// postImageEditsForm 是常用路径的便捷封装：按字段构造 multipart 后发出请求。
func (e *env) postImageEditsForm(t *testing.T, token string, fields ...imageEditIngressField) (*http.Response, string) {
	t.Helper()
	body, ct := buildImageEditIngressBody(t, fields...)
	return e.postImageEdits(t, token, body, ct), ct
}

func TestImagesEditsIngress_ContentTypeValidation(t *testing.T) {
	e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
	cases := []struct {
		name        string
		body        []byte
		contentType string
		want        int
	}{
		{name: "json content type", body: []byte(`{}`), contentType: "application/json", want: http.StatusUnsupportedMediaType},
		{name: "no content type", body: []byte(`--x--`), contentType: "", want: http.StatusUnsupportedMediaType},
		{name: "missing boundary", body: []byte(`--x--`), contentType: "multipart/form-data", want: http.StatusBadRequest},
		{name: "malformed multipart", body: []byte("garbage"), contentType: "multipart/form-data; boundary=x", want: http.StatusBadRequest},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			resp := e.postImageEdits(t, token, tt.body, tt.contentType)
			assertStatus(t, resp, tt.want)
			_ = readBody(t, resp)
		})
	}
	if e.rec.Calls() != 0 {
		t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
	}
}

func TestImagesEditsIngress_ModelAndStreamValidation(t *testing.T) {
	e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
	cases := []struct {
		name   string
		fields []imageEditIngressField
	}{
		{name: "missing model", fields: []imageEditIngressField{{name: "prompt", value: "a cat"}}},
		{name: "empty model", fields: []imageEditIngressField{{name: "model", value: "  "}}},
		{name: "duplicate model", fields: []imageEditIngressField{{name: "model", value: "up-image"}, {name: "model", value: "up-image"}}},
		{name: "model as file", fields: []imageEditIngressField{{name: "model", value: "up-image", filename: "m.png", contentType: "image/png"}}},
		{name: "stream true", fields: []imageEditIngressField{{name: "model", value: "up-image"}, {name: "stream", value: "TRUE"}}},
		{name: "stream 1", fields: []imageEditIngressField{{name: "model", value: "up-image"}, {name: "stream", value: "1"}}},
		{name: "stream t", fields: []imageEditIngressField{{name: "model", value: "up-image"}, {name: "stream", value: "t"}}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			resp, _ := e.postImageEditsForm(t, token, tt.fields...)
			assertStatus(t, resp, http.StatusBadRequest)
			_ = readBody(t, resp)
		})
	}
	if e.rec.Calls() != 0 {
		t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
	}
}

func TestImagesEditsIngress_ForwardsAndPreservesParts(t *testing.T) {
	e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
	fields := []imageEditIngressField{
		{name: "model", value: "up-image"},
		{name: "prompt", value: "a cat"},
		{name: "n", value: "2"},
		{name: "size", value: "1024x1024"},
		{name: "image", value: "PNG-1", filename: "a.png", contentType: "image/png"},
		{name: "image[]", value: "PNG-2", filename: "b.png", contentType: "image/png"},
		{name: "image[]", value: "PNG-3", filename: "c.png", contentType: "image/png"},
		{name: "mask", value: "MASK", filename: "m.png", contentType: "image/png"},
	}
	resp, _ := e.postImageEditsForm(t, token, fields...)
	assertStatus(t, resp, http.StatusOK)
	if out := readBody(t, resp); out != imageUpstreamReply {
		t.Fatalf("response body = %s, want byte-for-byte %s", out, imageUpstreamReply)
	}
	if got := e.rec.Path(); got != "/v1/images/edits" {
		t.Fatalf("upstream path = %q, want /v1/images/edits", got)
	}
	if got := resp.Header.Get("X-AIGate-Routed-Model"); got != "up-image" {
		t.Fatalf("X-AIGate-Routed-Model = %q, want up-image", got)
	}
	parts := parseImageEditIngressBody(t, e.rec.Header("Content-Type"), e.rec.RawBody())
	want := []imageEditIngressPart{
		{name: "model", value: "up-image"},
		{name: "prompt", value: "a cat"},
		{name: "n", value: "2"},
		{name: "size", value: "1024x1024"},
		{name: "image", filename: "a.png", contentType: "image/png", value: "PNG-1"},
		{name: "image[]", filename: "b.png", contentType: "image/png", value: "PNG-2"},
		{name: "image[]", filename: "c.png", contentType: "image/png", value: "PNG-3"},
		{name: "mask", filename: "m.png", contentType: "image/png", value: "MASK"},
	}
	if len(parts) != len(want) {
		t.Fatalf("parts = %+v, want %+v", parts, want)
	}
	for i := range want {
		if parts[i] != want[i] {
			t.Fatalf("part[%d] = %+v, want %+v", i, parts[i], want[i])
		}
	}
}

func TestImagesEditsIngress_StreamFalseAndInvalidNArePassedThrough(t *testing.T) {
	e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
	resp, _ := e.postImageEditsForm(t, token,
		imageEditIngressField{name: "model", value: "up-image"},
		imageEditIngressField{name: "stream", value: "0"},
		imageEditIngressField{name: "n", value: "not-a-number"},
	)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	parts := parseImageEditIngressBody(t, e.rec.Header("Content-Type"), e.rec.RawBody())
	if len(parts) != 3 || parts[1].value != "0" || parts[2].value != "not-a-number" {
		t.Fatalf("parts = %+v, want stream=0 and n=not-a-number preserved", parts)
	}
}

func TestImagesEditsIngress_ProtocolGuardAndResponseBody(t *testing.T) {
	t.Run("chat model rejected", func(t *testing.T) {
		e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
		m := mustCreateProviderModel(t, e.store, newProviderModel("chat-up", e.upstream.URL+"/v1"))
		_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		resp, _ := e.postImageEditsForm(t, token,
			imageEditIngressField{name: "model", value: "chat-up"})
		assertStatus(t, resp, http.StatusBadRequest)
		if out := readBody(t, resp); !strings.Contains(out, "no available upstream model") {
			t.Fatalf("body = %s, want no usable target message", out)
		}
		if e.rec.Calls() != 0 {
			t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
		}
	})
	t.Run("upstream error body passthrough", func(t *testing.T) {
		upstreamErr := `{"error":{"message":"bad size","type":"invalid_request_error","code":"bad"}}`
		e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusBadRequest, upstreamErr))
		resp, _ := e.postImageEditsForm(t, token,
			imageEditIngressField{name: "model", value: "up-image"})
		assertStatus(t, resp, http.StatusBadRequest)
		if out := readBody(t, resp); out != upstreamErr {
			t.Fatalf("error body = %s, want %s", out, upstreamErr)
		}
	})
}

func TestImagesEditsIngress_RecordsUsage(t *testing.T) {
	t.Run("upstream usage", func(t *testing.T) {
		e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
		resp, _ := e.postImageEditsForm(t, token,
			imageEditIngressField{name: "model", value: "up-image"})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		e.stopUsage()
		db := openReadDB(t, e.dsn)
		var row model.LLMUsageLog
		if err := db.Order("id DESC").First(&row).Error; err != nil {
			t.Fatalf("read usage log: %v", err)
		}
		if row.PromptTokens != 7 || row.CompletionTokens != 0 || row.TotalTokens != 7 {
			t.Fatalf("usage = %+v, want prompt=7 completion=0 total=7", row)
		}
	})
	t.Run("missing usage falls back to form prompt", func(t *testing.T) {
		e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK,
			`{"created":1,"data":[{"url":"https://up.example/img.png"}]}`))
		longPrompt := strings.Repeat("猫", 40)
		resp, _ := e.postImageEditsForm(t, token,
			imageEditIngressField{name: "model", value: "up-image"},
			imageEditIngressField{name: "prompt", value: longPrompt})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		e.stopUsage()
		db := openReadDB(t, e.dsn)
		var row model.LLMUsageLog
		if err := db.Order("id DESC").First(&row).Error; err != nil {
			t.Fatalf("read usage log: %v", err)
		}
		if row.PromptTokens != 10 || row.CompletionTokens != 0 || row.TotalTokens != 10 {
			t.Fatalf("usage = %+v, want prompt=10 completion=0 total=10", row)
		}
	})
}

func TestImagesEditsIngress_QuotaAndRateLimit(t *testing.T) {
	t.Run("quota exceeded", func(t *testing.T) {
		e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
		key := mustKeyByToken(t, e, token)
		if _, err := e.store.UpdateAPIKey(ctx(), key.ID, map[string]any{
			"token_quota_rules": `[{"mode":"day","limit":1}]`,
		}); err != nil {
			t.Fatalf("update key rules: %v", err)
		}
		if err := e.store.InsertUsageLog(ctx(), &model.LLMUsageLog{
			APIKeyID: key.ID, UserID: e.user.ID, TotalTokens: 5, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("insert usage: %v", err)
		}
		resp, _ := e.postImageEditsForm(t, token, imageEditIngressField{name: "model", value: "up-image"})
		assertStatus(t, resp, http.StatusTooManyRequests)
		_ = readBody(t, resp)
		if e.rec.Calls() != 0 {
			t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
		}
	})

	t.Run("rate limit admission rejected", func(t *testing.T) {
		lim := ratelimit.NewMemory()
		e := newEnvWithLimiter(t, respondConstantJSON(http.StatusOK, imageUpstreamReply), lim)
		m := newProviderModel("up-image", e.upstream.URL+"/v1")
		m.Protocols = []string{model.ModelTypeImages}
		m.BillingMode = model.BillingModeInputOnly
		mustCreateProviderModel(t, e.store, m)
		key, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		mustSetKeyRateLimits(t, e.store, key.ID, 1, 0)

		first, _ := e.postImageEditsForm(t, token, imageEditIngressField{name: "model", value: "up-image"})
		assertStatus(t, first, http.StatusOK)
		_ = readBody(t, first)

		resp, _ := e.postImageEditsForm(t, token, imageEditIngressField{name: "model", value: "up-image"})
		assertRetryAfterSeconds(t, resp)
		assertStatus(t, resp, http.StatusTooManyRequests)
		if out := readBody(t, resp); !strings.Contains(out, "Key rate limit exceeded") {
			t.Fatalf("body = %s, want key rate limit exceeded", out)
		}
		if e.rec.Calls() != 1 {
			t.Fatalf("upstream calls = %d, want 1 (rate-limited request must not reach upstream)", e.rec.Calls())
		}
	})
}

func TestImagesEditsIngress_BodyTooLarge(t *testing.T) {
	e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
	e.handler.SetMaxRequestBodyBytes(64)
	resp, _ := e.postImageEditsForm(t, token,
		imageEditIngressField{name: "model", value: "up-image"},
		imageEditIngressField{name: "image", value: strings.Repeat("x", 512), filename: "a.png", contentType: "image/png"},
	)
	assertStatus(t, resp, http.StatusRequestEntityTooLarge)
	if out := readBody(t, resp); !strings.Contains(out, "request body too large") {
		t.Fatalf("body = %s, want request body too large", out)
	}
	if e.rec.Calls() != 0 {
		t.Fatalf("upstream calls = %d, want 0", e.rec.Calls())
	}
}

func TestImagesEditsIngress_StreamFalseAndUnknownValuesPassThrough(t *testing.T) {
	for _, val := range []string{"false", "", "yes"} {
		t.Run("stream="+val, func(t *testing.T) {
			e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
			resp, _ := e.postImageEditsForm(t, token,
				imageEditIngressField{name: "model", value: "up-image"},
				imageEditIngressField{name: "stream", value: val},
			)
			assertStatus(t, resp, http.StatusOK)
			_ = readBody(t, resp)
			parts := parseImageEditIngressBody(t, e.rec.Header("Content-Type"), e.rec.RawBody())
			var got *string
			for i := range parts {
				if parts[i].name == "stream" {
					got = &parts[i].value
				}
			}
			if got == nil || *got != val {
				t.Fatalf("upstream stream value = %v, want %q preserved verbatim", got, val)
			}
		})
	}
}

// recordedUpload 记录上游收到的一次完整 multipart 请求。
type recordedUpload struct {
	path        string
	contentType string
	body        []byte
}

type uploadRecorder struct {
	mu    sync.Mutex
	calls []recordedUpload
}

func (r *uploadRecorder) add(u recordedUpload) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, u)
}

func (r *uploadRecorder) snapshot() []recordedUpload {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedUpload(nil), r.calls...)
}

// startUploadUpstream 起一个把收到的 multipart 记录到 uploadRecorder 并回固定响应的上游。
func startUploadUpstream(t *testing.T, rec *uploadRecorder, status int, reply string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rec.add(recordedUpload{path: r.URL.Path, contentType: r.Header.Get("Content-Type"), body: b})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestImagesEditsIngress_FallbackReplacesModelAndKeepsFiles(t *testing.T) {
	const upstreamModel1 = "img-edit-primary"
	const upstreamModel2 = "img-edit-backup"
	const pool = "img-edit-pool"

	var primaryRec, backupRec uploadRecorder
	primarySrv := startUploadUpstream(t, &primaryRec, http.StatusServiceUnavailable, `{"error":{"message":"primary down"}}`)
	backupSrv := startUploadUpstream(t, &backupRec, http.StatusOK, imageUpstreamReply)

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	pm := newProviderModel(upstreamModel1, primarySrv.URL+"/v1")
	pm.Protocols = []string{model.ModelTypeImages}
	pm.BillingMode = model.BillingModeInputOnly
	pm = mustCreateProviderModel(t, e.store, withCompat(pm, compatJSON(t, model.CompatOptions{
		Fallback: model.FallbackOn,
	})))
	bm := newProviderModel(upstreamModel2, backupSrv.URL+"/v1")
	bm.Protocols = []string{model.ModelTypeImages}
	bm.BillingMode = model.BillingModeInputOnly
	bm = mustCreateProviderModel(t, e.store, bm)
	key, token := mustCreateKey(t, e.store, e.user.ID, 0)
	seedCandidateChain(t, e.store, key, pool, pm, bm)

	resp, _ := e.postImageEditsForm(t, token,
		imageEditIngressField{name: "model", value: pool},
		imageEditIngressField{name: "prompt", value: "add a hat"},
		imageEditIngressField{name: "image", value: "PNG-BYTES-A", filename: "in.png", contentType: "image/png"},
		imageEditIngressField{name: "mask", value: "MASK-BYTES", filename: "mask.png", contentType: "image/png"},
	)
	assertStatus(t, resp, http.StatusOK)
	if out := readBody(t, resp); out != imageUpstreamReply {
		t.Fatalf("response body = %s, want %s", out, imageUpstreamReply)
	}
	if got := resp.Header.Get("X-AIGate-Fallback-Model"); got != upstreamModel2 {
		t.Fatalf("X-AIGate-Fallback-Model = %q, want %s", got, upstreamModel2)
	}
	if got := resp.Header.Get("X-AIGate-Routed-Model"); got != upstreamModel2 {
		t.Fatalf("X-AIGate-Routed-Model = %q, want %s (fallback target model_id)", got, upstreamModel2)
	}

	if got := len(primaryRec.snapshot()); got != 1 {
		t.Fatalf("primary calls = %d, want 1", got)
	}
	bCalls := backupRec.snapshot()
	if len(bCalls) != 1 {
		t.Fatalf("backup calls = %d, want 1", len(bCalls))
	}
	bCall := bCalls[0]
	if bCall.path != "/v1/images/edits" {
		t.Fatalf("backup upstream path = %q, want /v1/images/edits", bCall.path)
	}
	bParts := parseImageEditIngressBody(t, bCall.contentType, bCall.body)
	var modelVals []string
	byName := map[string][]imageEditIngressPart{}
	for _, p := range bParts {
		byName[p.name] = append(byName[p.name], p)
	}
	modelVals = []string{byName["model"][0].value}
	if len(modelVals) != 1 || modelVals[0] != upstreamModel2 {
		t.Fatalf("backup model form values = %v, want [%s]", modelVals, upstreamModel2)
	}
	// 下游池名不得泄漏到上游请求体的任何字段值里。
	for _, p := range bParts {
		if p.value == pool {
			t.Fatalf("downstream pool name leaked into backup request part %+v", p)
		}
	}
	if got := byName["prompt"][0].value; got != "add a hat" {
		t.Fatalf("backup prompt = %q, want 'add a hat'", got)
	}
	wantFiles := []imageEditIngressPart{
		{name: "image", filename: "in.png", contentType: "image/png", value: "PNG-BYTES-A"},
		{name: "mask", filename: "mask.png", contentType: "image/png", value: "MASK-BYTES"},
	}
	gotFiles := append(append([]imageEditIngressPart{}, byName["image"]...), byName["mask"]...)
	if len(gotFiles) != len(wantFiles) {
		t.Fatalf("files = %+v, want %+v", gotFiles, wantFiles)
	}
	for i := range wantFiles {
		if gotFiles[i] != wantFiles[i] {
			t.Fatalf("file[%d] = %+v, want %+v", i, gotFiles[i], wantFiles[i])
		}
	}

	e.stopUsage()
	db := openReadDB(t, e.dsn)
	var row model.LLMUsageLog
	if err := db.Order("id DESC").First(&row).Error; err != nil {
		t.Fatalf("read usage log: %v", err)
	}
	if row.ProviderModelID != bm.ID {
		t.Fatalf("usage provider_model_id = %d, want backup %d", row.ProviderModelID, bm.ID)
	}
	if row.StatusCode != http.StatusOK {
		t.Fatalf("usage status_code = %d, want 200", row.StatusCode)
	}
}

// modelPartRaw 是一个完整的 model 文本 part（不含收尾定界）。
func modelPartRaw(boundary, model string) string {
	return "--" + boundary + "\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\n" + model + "\r\n"
}

func TestImagesEditsIngress_TruncatedMultipartRejected(t *testing.T) {
	e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
	const b = "aigate-boundary-test"
	// 尾部 image 完整但后续 mask 被截断的基底（由 Writer 正常写前两个 part，不 Close）。
	var prefix bytes.Buffer
	mw := multipart.NewWriter(&prefix)
	_ = mw.SetBoundary(b)
	if err := mw.WriteField("model", "up-image"); err != nil {
		t.Fatalf("WriteField: %v", err)
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="image"; filename="a.png"`)
	h.Set("Content-Type", "image/png")
	p, err := mw.CreatePart(h)
	if err != nil {
		t.Fatalf("CreatePart: %v", err)
	}
	if _, err := io.WriteString(p, "PNG-DATA"); err != nil {
		t.Fatalf("write image: %v", err)
	}
	// 不调用 mw.Close()：prefix 尾部是 "\r\n--<boundary>" 的下一 part 起点前缀。
	nextBoundaryLine := "\r\n--" + b + "\r\n"

	cases := []struct {
		name string
		body []byte
		ct   string
	}{
		{
			name: "trailing bare boundary without newline",
			body: append([]byte(modelPartRaw(b, "up-image")), []byte("--"+b)...),
			ct:   "multipart/form-data; boundary=" + b,
		},
		{
			name: "trailing boundary with CRLF and no part headers",
			body: append([]byte(modelPartRaw(b, "up-image")), []byte("--"+b+"\r\n")...),
			ct:   "multipart/form-data; boundary=" + b,
		},
		{
			name: "image complete then mask headers truncated",
			body: append(append([]byte{}, prefix.Bytes()...), []byte(nextBoundaryLine+"Content-Disposition: form-data; name=\"mask\"; filename=\"m.png\"\r\n")...),
			ct:   "multipart/form-data; boundary=" + b,
		},
		{
			name: "image complete missing closing delimiter",
			body: append([]byte{}, prefix.Bytes()...),
			ct:   "multipart/form-data; boundary=" + b,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			resp := e.postImageEdits(t, token, tt.body, tt.ct)
			assertStatus(t, resp, http.StatusBadRequest)
			_ = readBody(t, resp)
		})
	}
	if e.rec.Calls() != 0 {
		t.Fatalf("upstream calls = %d, want 0 (truncated multipart must not reach upstream)", e.rec.Calls())
	}
}

// TestImagesEditsIngress_NormalMultipartStillAccepted 确认合法 multipart（含结尾 CRLF 与紧跟定界）不受影响。
func TestImagesEditsIngress_NormalMultipartStillAccepted(t *testing.T) {
	e, token := newImageIngressEnv(t, respondConstantJSON(http.StatusOK, imageUpstreamReply))
	body, ct := buildImageEditIngressBody(t,
		imageEditIngressField{name: "model", value: "up-image"},
		imageEditIngressField{name: "image", value: "PNG", filename: "a.png", contentType: "image/png"},
	)
	resp := e.postImageEdits(t, token, body, ct)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if e.rec.Calls() != 1 {
		t.Fatalf("upstream calls = %d, want 1", e.rec.Calls())
	}
}
