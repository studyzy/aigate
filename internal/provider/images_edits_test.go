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

package provider_test

// 本文件钉住 OpenAI 兼容图片编辑上游调用：multipart 重组只替换 model 表单字段、
// 其余 part 顺序/文件名/Content-Type/重复字段/文件字节不变、自定义头不破坏 boundary、
// usage 与缺 usage 的 prompt 估算兜底、非 200 不产出 Usage、不支持的协议返回哨兵。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"testing"

	"aigate/internal/protocol"
	"aigate/internal/provider"
)

// imageEditTestField 描述构造入站 multipart 的一个文本或文件 part。
type imageEditTestField struct {
	name, value, filename, contentType string
}

// imageEditBody 按给定顺序构造 multipart/form-data 请求体，返回 body 与 Content-Type。
func imageEditBody(t *testing.T, fields ...imageEditTestField) ([]byte, string) {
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

// imageEditObservedPart 是 mock 上游收到的一个有序 part 快照。
type imageEditObservedPart struct {
	name, filename, contentType, value string
}

// parseImageEditBody 解析 mock 上游收到的 multipart body，返回按顺序排列的 part。
func parseImageEditBody(t *testing.T, contentType string, body []byte) []imageEditObservedPart {
	t.Helper()
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatalf("ParseMediaType(%q): %v", contentType, err)
	}
	r := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var out []imageEditObservedPart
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
		out = append(out, imageEditObservedPart{
			name:        p.FormName(),
			filename:    p.FileName(),
			contentType: p.Header.Get("Content-Type"),
			value:       string(v),
		})
	}
	return out
}

func TestImageEdits_PathAuthContentTypeAndModel(t *testing.T) {
	respBody := []byte(`{"created":1,"data":[{"b64_json":"aGk="}]}`)
	srv, got := startImageUpstream(t, http.StatusOK, respBody)
	body, ct := imageEditBody(t,
		imageEditTestField{name: "model", value: "downstream-alias"},
		imageEditTestField{name: "prompt", value: "a cat"},
		imageEditTestField{name: "n", value: "2"},
	)
	p := provider.GetProvider(protocol.TypeOpenAIImages)

	res, status, err := p.ImageEdits(context.Background(), "sk-test", srv.URL+"/v1",
		"upstream-image-1", body, ct, map[string]string{"X-Image-Custom": "yes"})
	if err != nil || status != http.StatusOK {
		t.Fatalf("ImageEdits = (%v, %d, %v)", res, status, err)
	}
	if got.method != http.MethodPost || got.path != "/v1/images/edits" {
		t.Fatalf("upstream request = %s %q, want POST /v1/images/edits", got.method, got.path)
	}
	if got.auth != "Bearer sk-test" || got.custom != "yes" {
		t.Fatalf("headers: auth=%q custom=%q", got.auth, got.custom)
	}
	if _, params, err := mime.ParseMediaType(got.contentType); err != nil || params["boundary"] == "" {
		t.Fatalf("upstream Content-Type = %q, want multipart/form-data with boundary", got.contentType)
	}
	parts := parseImageEditBody(t, got.contentType, got.body)
	if len(parts) != 3 {
		t.Fatalf("upstream parts = %+v, want 3", parts)
	}
	if parts[0].name != "model" || parts[0].value != "upstream-image-1" {
		t.Fatalf("model part = %+v, want value upstream-image-1", parts[0])
	}
	if parts[1].name != "prompt" || parts[1].value != "a cat" || parts[2].name != "n" || parts[2].value != "2" {
		t.Fatalf("non-model parts changed: %+v", parts[1:])
	}
	if !bytes.Equal(res.Body, respBody) {
		t.Fatalf("response body = %s, want %s", res.Body, respBody)
	}
}

func TestImageEdits_PreservesFileParts(t *testing.T) {
	srv, got := startImageUpstream(t, http.StatusOK, []byte(`{"data":[]}`))
	body, ct := imageEditBody(t,
		imageEditTestField{name: "model", value: "downstream-alias"},
		imageEditTestField{name: "image", value: "PNG-BYTES-1", filename: "a.png", contentType: "image/png"},
		imageEditTestField{name: "image[]", value: "PNG-BYTES-2", filename: "b.png", contentType: "image/png"},
		imageEditTestField{name: "image[]", value: "PNG-BYTES-3", filename: "c.png", contentType: "image/png"},
		imageEditTestField{name: "mask", value: "MASK-BYTES", filename: "m.png", contentType: "image/png"},
		imageEditTestField{name: "size", value: "1024x1024"},
	)
	p := provider.GetProvider(protocol.TypeOpenAIImages)
	if _, _, err := p.ImageEdits(context.Background(), "", srv.URL+"/v1",
		"upstream-image-1", body, ct, nil); err != nil {
		t.Fatalf("err = %v", err)
	}
	parts := parseImageEditBody(t, got.contentType, got.body)
	want := []imageEditObservedPart{
		{name: "model", value: "upstream-image-1"},
		{name: "image", filename: "a.png", contentType: "image/png", value: "PNG-BYTES-1"},
		{name: "image[]", filename: "b.png", contentType: "image/png", value: "PNG-BYTES-2"},
		{name: "image[]", filename: "c.png", contentType: "image/png", value: "PNG-BYTES-3"},
		{name: "mask", filename: "m.png", contentType: "image/png", value: "MASK-BYTES"},
		{name: "size", value: "1024x1024"},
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

func TestImageEdits_CustomHeadersDoNotOverrideBoundary(t *testing.T) {
	srv, got := startImageUpstream(t, http.StatusOK, []byte(`{"data":[]}`))
	body, ct := imageEditBody(t, imageEditTestField{name: "model", value: "downstream-alias"})
	p := provider.GetProvider(protocol.TypeOpenAIImages)
	if _, _, err := p.ImageEdits(context.Background(), "", srv.URL+"/v1",
		"upstream-image-1", body, ct, map[string]string{"Content-Type": "application/json"}); err != nil {
		t.Fatalf("err = %v", err)
	}
	if !strings.HasPrefix(got.contentType, "multipart/form-data; boundary=") {
		t.Fatalf("upstream Content-Type = %q, want multipart boundary intact", got.contentType)
	}
}

func TestImageEdits_UsageAndFallback(t *testing.T) {
	longPrompt := strings.Repeat("猫", 40) // 40 runes / 4 = 10
	cases := []struct {
		name      string
		respBody  string
		want      int
		wantTotal int
	}{
		// parseImageUsage 只填 PromptTokens；TotalTokens 由入口在 2xx 时重算为 prompt。
		{name: "usage input tokens", respBody: `{"data":[],"usage":{"input_tokens":17,"output_tokens":5,"total_tokens":22}}`, want: 17, wantTotal: 0},
		{name: "no usage falls back to prompt", respBody: `{"data":[{"url":"https://example.com/a.png"}]}`, want: 10, wantTotal: 10},
		{name: "zero input tokens falls back to prompt", respBody: `{"data":[],"usage":{"input_tokens":0}}`, want: 10, wantTotal: 10},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := startImageUpstream(t, http.StatusOK, []byte(tt.respBody))
			body, ct := imageEditBody(t,
				imageEditTestField{name: "model", value: "downstream-alias"},
				imageEditTestField{name: "prompt", value: longPrompt},
			)
			p := provider.GetProvider(protocol.TypeOpenAIImages)
			res, _, err := p.ImageEdits(context.Background(), "", srv.URL+"/v1",
				"upstream-image-1", body, ct, nil)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if res.Usage == nil || res.Usage.PromptTokens != tt.want || res.Usage.TotalTokens != tt.wantTotal {
				t.Fatalf("usage = %+v, want prompt=%d total=%d", res.Usage, tt.want, tt.wantTotal)
			}
			if res.Usage.CompletionTokens != 0 {
				t.Fatalf("completion = %d, want 0", res.Usage.CompletionTokens)
			}
		})
	}
}

func TestImageEdits_ReportedCostAndNon200(t *testing.T) {
	srv, _ := startImageUpstream(t, http.StatusBadRequest,
		[]byte(`{"error":{"message":"bad size"},"usage":{"input_tokens":17,"cost":0.9}}`))
	body, ct := imageEditBody(t, imageEditTestField{name: "model", value: "downstream-alias"})
	p := provider.GetProvider(protocol.TypeOpenAIImages)
	res, status, err := p.ImageEdits(context.Background(), "", srv.URL+"/v1",
		"upstream-image-1", body, ct, nil)
	if err != nil || status != http.StatusBadRequest {
		t.Fatalf("ImageEdits = (%v, %d, %v)", res, status, err)
	}
	if res.Usage != nil {
		t.Fatalf("usage = %+v, want nil on non-200", res.Usage)
	}
}

func TestImageEdits_InvalidMultipartRejected(t *testing.T) {
	srv, got := startImageUpstream(t, http.StatusOK, []byte(`{"data":[]}`))
	p := provider.GetProvider(protocol.TypeOpenAIImages)
	t.Run("missing boundary", func(t *testing.T) {
		_, _, err := p.ImageEdits(context.Background(), "", srv.URL+"/v1",
			"upstream-image-1", []byte("x"), "multipart/form-data", nil)
		if !errors.Is(err, provider.ErrInvalidImageEditBody) {
			t.Fatalf("err = %v, want ErrInvalidImageEditBody", err)
		}
	})
	t.Run("malformed body", func(t *testing.T) {
		_, ct := imageEditBody(t, imageEditTestField{name: "model", value: "m"})
		_, params, err := mime.ParseMediaType(ct)
		if err != nil {
			t.Fatalf("ParseMediaType: %v", err)
		}
		// 缺冒号的 part 头使 NextPart 返回非 io.EOF 的解析错误（截断的收尾 boundary
		// 会被 mime/multipart 当作 EOF 正常结束，不能用来测这条防御路径）。
		broken := fmt.Sprintf("--%s\r\nBad-Header-Without-Colon\r\n\r\nv\r\n--%s--\r\n",
			params["boundary"], params["boundary"])
		_, _, err = p.ImageEdits(context.Background(), "", srv.URL+"/v1",
			"upstream-image-1", []byte(broken), ct, nil)
		if !errors.Is(err, provider.ErrInvalidImageEditBody) {
			t.Fatalf("err = %v, want ErrInvalidImageEditBody", err)
		}
	})
	t.Run("model as file part", func(t *testing.T) {
		body, ct := imageEditBody(t, imageEditTestField{name: "model", value: "m", filename: "m.png", contentType: "image/png"})
		_, _, err := p.ImageEdits(context.Background(), "", srv.URL+"/v1",
			"upstream-image-1", body, ct, nil)
		if !errors.Is(err, provider.ErrInvalidImageEditBody) {
			t.Fatalf("err = %v, want ErrInvalidImageEditBody", err)
		}
	})
	if got.body != nil {
		t.Fatalf("upstream received %s, want no request", got.body)
	}
}

func TestImageEdits_Unsupported(t *testing.T) {
	for _, mt := range []string{
		protocol.TypeAnthropicMessages,
		protocol.TypeGeminiGenerateContent,
		protocol.TypeOpenAIResponses,
	} {
		t.Run(mt, func(t *testing.T) {
			res, status, err := provider.GetProvider(mt).ImageEdits(context.Background(),
				"k", "http://127.0.0.1:1", "m", []byte(`{}`), "multipart/form-data; boundary=x", nil)
			if !errors.Is(err, provider.ErrImageEditNotSupported) {
				t.Fatalf("GetProvider(%q).ImageEdits err = %v, want ErrImageEditNotSupported", mt, err)
			}
			if res != nil || status != 0 {
				t.Fatalf("result = (%v, %d), want (nil, 0)", res, status)
			}
		})
	}
}
