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
	"net/textproto"
	"strings"
	"testing"
	"time"

	"aigate/internal/model"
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
}
