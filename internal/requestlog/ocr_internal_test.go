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

package requestlog

// observability 修复的白盒测试：响应先掩码后截断、CLS 自由文本引用、CLS 字符串字段解码与 Get 的 id 校验。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/piimask"
)

// TestCaptureMasksPIIStraddlingResponseCap：原文跨在响应上限边界时，先掩码再截断，
// 不得把未掩码的前缀写进 Entry.ResponseBody。
func TestCaptureMasksPIIStraddlingResponseCap(t *testing.T) {
	secret := strings.Repeat("P", 100)
	body := strings.Repeat("a", MaxCapturedResponseBytes-40) + secret + strings.Repeat("z", 4096)
	sink := &recordingSink{}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rec := piimask.RecorderFrom(r.Context()); rec != nil {
			rec.Record(secret)
		}
		_, _ = w.Write([]byte(body))
	})
	req := newCaptureRequest("/v1/chat/completions", []byte(`{}`))
	Middleware(next, sink, testMaxRequestBodyBytes).ServeHTTP(httptest.NewRecorder(), req)

	e := singleEntry(t, sink)
	if !e.Truncated {
		t.Error("超限响应应标记 truncated")
	}
	if len(e.ResponseBody) > MaxCapturedResponseBytes {
		t.Fatalf("ResponseBody = %d 字节，不应超过 %d", len(e.ResponseBody), MaxCapturedResponseBytes)
	}
	if strings.Contains(e.ResponseBody, strings.Repeat("P", 40)) {
		t.Errorf("ResponseBody 含跨边界原文的未掩码前缀：%.100s", e.ResponseBody[max(0, len(e.ResponseBody)-100):])
	}
	if !strings.Contains(e.ResponseBody, piimask.Mask) {
		t.Error("ResponseBody 应含掩码串")
	}
}

// TestCaptureHeadroomBounded：余量不能无限累积，超过「上限 + 余量」后停止追加。
func TestCaptureHeadroomBounded(t *testing.T) {
	cw := &captureWriter{w: httptest.NewRecorder()}
	cw.accumulate(make([]byte, MaxCapturedResponseBytes+responseCaptureHeadroom+128))
	if got := cw.buf.Len(); got != MaxCapturedResponseBytes+responseCaptureHeadroom {
		t.Errorf("采集缓冲 = %d，want %d", got, MaxCapturedResponseBytes+responseCaptureHeadroom)
	}
	if !cw.truncated || !cw.dropped {
		t.Error("达到余量上限应同时置 truncated/dropped")
	}
	cw.accumulate([]byte("more"))
	if got := cw.buf.Len(); got != MaxCapturedResponseBytes+responseCaptureHeadroom {
		t.Errorf("停止后缓冲不应再增长，实得 %d", got)
	}
}

// TestBuildCLSQueryQuotesFreeTextWithFilters：自由文本不得让 AND 链的过滤条件被 OR 旁路。
func TestBuildCLSQueryQuotesFreeTextWithFilters(t *testing.T) {
	got := buildCLSQuery(Query{APIKeyHash: "h", Model: "m", StatusCode: 500, Q: "foo OR id:anything"})
	want := `api_key_hash:"h" AND model:"m" AND status_code:500 AND "foo OR id:anything"`
	if got != want {
		t.Fatalf("buildCLSQuery() = %q, want %q", got, want)
	}
}

// clsDocJSON 把落库字段列表还原成 CLS LogJson 的 string→string JSON 对象。
func clsDocJSON(t *testing.T, fields []pbEntry) string {
	t.Helper()
	m := make(map[string]string, len(fields))
	for _, f := range fields {
		m[f.Key] = f.Value
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal cls doc: %v", err)
	}
	return string(b)
}

// TestDecodeCLSDocConvertsStringFields：CLS LogJson 全字段为字符串，须显式转成
// time.Time / 数值 / bool；解码或转换失败必须返回 error，不得静默留零值。
func TestDecodeCLSDocConvertsStringFields(t *testing.T) {
	created := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	e := Entry{
		ID: "rid", CreatedAt: created, Method: "POST", Path: "/v1/messages", Model: "gpt-4",
		ProviderModelID: 22, APIKeyHash: "h", StatusCode: 429, LatencyMS: 42, TTFTMS: 7,
		Stream: true, Truncated: true, RequestBody: `{}`, ResponseBody: `{"a":1}`,
		RequestHeaders: `{}`, ResponseHeaders: `{}`, Error: "Too Many Requests",
	}
	doc, err := decodeCLSDoc(clsDocJSON(t, clsEntryFields(e)))
	if err != nil {
		t.Fatalf("decodeCLSDoc() error: %v", err)
	}
	if !doc.CreatedAt.Equal(created) {
		t.Errorf("CreatedAt = %v, want %v", doc.CreatedAt, created)
	}
	if doc.ProviderModelID != 22 || doc.StatusCode != 429 || doc.LatencyMS != 42 || doc.TTFTMS != 7 {
		t.Errorf("数值字段 = (%d, %d, %d, %d), want (22, 429, 42, 7)",
			doc.ProviderModelID, doc.StatusCode, doc.LatencyMS, doc.TTFTMS)
	}
	if !doc.Stream || !doc.Truncated {
		t.Errorf("布尔字段 = (%v, %v), want (true, true)", doc.Stream, doc.Truncated)
	}
	got := doc.toEntry()
	if got.ID != e.ID || got.RequestBody != e.RequestBody || got.ResponseBody != e.ResponseBody || got.Error != e.Error {
		t.Errorf("正文/错误字段回读不符：%+v", got)
	}

	for _, tc := range []struct{ name, raw string }{
		{"非法 JSON", `not-json`},
		{"数值字段非法", `{"status_code":"oops"}`},
		{"布尔字段非法", `{"stream":"maybe"}`},
		{"时间戳非法", `{"created_at":"2026-12-07T10:00:00Z"}`},
		{"数字型字段", `{"status_code":429}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeCLSDoc(tc.raw); err == nil {
				t.Fatal("decodeCLSDoc 应返回 error，而不是零值伪记录")
			}
		})
	}
}

// TestCLSSearchSkipsInvalidRecords：坏记录不得让整页结果作废，也不得留下零值行。
func TestCLSSearchSkipsInvalidRecords(t *testing.T) {
	good := clsDocJSON(t, clsEntryFields(Entry{ID: "good", StatusCode: 200, CreatedAt: time.UnixMilli(1796637600000)}))
	m := &mockCLS{indexExists: true, searchResults: []string{`{"status_code":"oops"}`, `not-json`, good}}
	startMockCLS(t, m)
	p := &clsPlugin{}
	if err := p.Init(context.Background(), newTestCLSConfig()); err != nil {
		t.Fatalf("Init() error: %v", err)
	}
	page, err := p.Search(context.Background(), Query{})
	if err != nil {
		t.Fatalf("Search() error: %v", err)
	}
	if len(page.Rows) != 1 || page.Rows[0].ID != "good" || page.Rows[0].StatusCode != 200 {
		t.Fatalf("Rows = %+v, want 单条有效记录 id=good status=200", page.Rows)
	}
}

// TestCLSGetRequiresOwnID：缺 id、坏记录或 id 不符都不能被伪造成命中。
func TestCLSGetRequiresOwnID(t *testing.T) {
	m := &mockCLS{indexExists: true, searchResults: []string{
		`{"request_body":"{}"}`,              // 缺 id
		`{"id":"other","request_body":"{}"}`, // id 不符
		`not-json`,                           // 解码失败
	}}
	startMockCLS(t, m)
	p := &clsPlugin{}
	if err := p.Init(context.Background(), newTestCLSConfig()); err != nil {
		t.Fatalf("Init() error: %v", err)
	}
	if _, err := p.Get(context.Background(), "rid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(rid) error = %v, want ErrNotFound", err)
	}
}
