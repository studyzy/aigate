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

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGeminiBridgeStreamWriter(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	bw := newGeminiBridgeStreamWriter(rec)
	payload := string(gemMustMarshal(t, map[string]any{
		"choices": []any{map[string]any{"delta": map[string]any{"content": "hi"}}},
	}))
	_, _ = bw.Write([]byte("data: " + payload + "\n\n"))
	bw.Finish()
	if !bw.Wrote() {
		t.Fatal("Wrote 应为 true")
	}
	got := rec.Body.String()
	if !strings.Contains(got, "data: ") || !strings.Contains(got, "hi") || strings.Contains(got, "[DONE]") {
		t.Fatalf("桥接流输出异常: %s", got)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type 应为 SSE: %s", ct)
	}
}

func TestSSEToJSONArrayWriter_SSEAndPassthroughError(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	aw := newSSEToJSONArrayWriter(rec)
	aw.Header().Set("Content-Type", "text/event-stream")
	_, _ = aw.Write([]byte("data: " + string(gemMustMarshal(t, map[string]any{"x": 1})) + "\r\n\r\n"))
	_, _ = aw.Write([]byte("data: " + string(gemMustMarshal(t, map[string]any{"y": 2})) + "\n\n"))
	aw.Finish()

	trimmed := strings.TrimSpace(rec.Body.String())
	var arr []map[string]any
	if err := json.Unmarshal([]byte(trimmed), &arr); err != nil {
		t.Fatalf("输出不是合法 JSON 数组: %s err=%v", trimmed, err)
	}
	if len(arr) != 2 || toInt(arr[0]["x"]) != 1 || toInt(arr[1]["y"]) != 2 {
		t.Fatalf("数组内容错: %v", arr)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("对外 Content-Type 应为 application/json: %s", ct)
	}

	rec3 := httptest.NewRecorder()
	aw3 := newSSEToJSONArrayWriter(rec3)
	errMap := map[string]any{"error": map[string]any{"code": 400, "message": "bad", "status": "INVALID_ARGUMENT"}}
	errBytes := gemMustMarshal(t, errMap)
	aw3.Header().Set("Content-Type", "application/json")
	aw3.WriteHeader(http.StatusBadRequest)
	_, _ = aw3.Write(errBytes)
	aw3.Finish()
	if rec3.Body.String() != string(errBytes) || rec3.Code != http.StatusBadRequest {
		t.Fatalf("非 2xx 错误必须原样直通: code=%d body=%s", rec3.Code, rec3.Body.String())
	}
}

func TestGeminiBridgeStreamWriter_ErrorPassthroughAndHeaderDeferral(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	bw := newGeminiBridgeStreamWriter(rec)
	if bw.Wrote() {
		t.Fatal("未写出 SSE 字节前 Wrote 应为 false")
	}
	bw.WriteHeader(http.StatusOK)
	if rec.Body.Len() != 0 || bw.Wrote() {
		t.Fatalf("200 时 WriteHeader 不应立即下发头或正文: %q", rec.Body.String())
	}
	bw.Finish()
	if !bw.Wrote() || !strings.Contains(rec.Body.String(), "finishReason") {
		t.Fatalf("空流 Finish 也应输出兜底终止帧: %s", rec.Body.String())
	}

	recErr := httptest.NewRecorder()
	bwErr := newGeminiBridgeStreamWriter(recErr)
	errBody := []byte(`{"error":{"code":429,"message":"rate limit","status":"RESOURCE_EXHAUSTED"}}`)
	bwErr.WriteHeader(http.StatusTooManyRequests)
	if _, err := bwErr.Write(errBody); err != nil {
		t.Fatal(err)
	}
	bwErr.Finish()
	if bwErr.Wrote() {
		t.Fatal("非 2xx 不得把桥接 writer Wrote 置为 true")
	}
	if recErr.Body.Len() != 0 {
		t.Fatalf("非 2xx 不得向底层 writer 直写错误字节: %q", recErr.Body.String())
	}
}

type gemSpyWriter struct {
	header      http.Header
	wroteHeader bool
	status      int
	body        strings.Builder
}

func (s *gemSpyWriter) Header() http.Header { return s.header }
func (s *gemSpyWriter) WriteHeader(code int) {
	if s.wroteHeader {
		return
	}
	s.wroteHeader = true
	s.status = code
}
func (s *gemSpyWriter) Write(p []byte) (int, error) {
	s.WriteHeader(http.StatusOK)
	return s.body.WriteString(string(p))
}
func (s *gemSpyWriter) Flush() {}

func TestGeminiBridgeStreamWriter_Non2xxNeverPassthrough(t *testing.T) {
	t.Parallel()

	spy := &gemSpyWriter{header: http.Header{}}
	bw := newGeminiBridgeStreamWriter(spy)
	bw.WriteHeader(http.StatusBadRequest)
	bw.WriteHeader(http.StatusOK)
	errBody := `{"error":{"message":"bad param","type":"invalid_request_error"}}`
	if _, err := bw.Write([]byte(errBody)); err != nil {
		t.Fatal(err)
	}
	bw.Flush()
	bw.Finish()
	if spy.wroteHeader || spy.body.Len() != 0 {
		t.Fatalf("非 2xx 不得触发底层 WriteHeader/Write: wroteHeader=%v body=%q", spy.wroteHeader, spy.body.String())
	}
	if bw.Wrote() {
		t.Fatal("非 2xx Wrote 必须为 false")
	}
	if bw.statusCode != http.StatusBadRequest {
		t.Fatalf("statusCode=%d want 400", bw.statusCode)
	}

	spy2 := &gemSpyWriter{header: http.Header{}}
	bw2 := newGeminiBridgeStreamWriter(spy2)
	bw2.WriteHeader(http.StatusInternalServerError)
	big := strings.Repeat("x", 20*1024)
	if _, err := bw2.Write([]byte(big)); err != nil {
		t.Fatal(err)
	}
	if spy2.wroteHeader || spy2.body.Len() != 0 || bw2.Wrote() {
		t.Fatal("大错误体也不得直写底层")
	}
}

func TestSSEToJSONArrayWriter_SplitFramesMixedNewlinesAndSkip(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	aw := newSSEToJSONArrayWriter(rec)
	if aw.Header() == nil || aw.Unwrap() != http.ResponseWriter(rec) {
		t.Fatal("Header 或 Unwrap 行为异常")
	}
	aw.Header().Set("Content-Type", "Text/Event-Stream; charset=utf-8")
	aw.WriteHeader(http.StatusOK)

	full := "event: message\r\ndata: " + string(gemMustMarshal(t, map[string]any{"n": 1})) + "\r\n\n" +
		"data: [DONE]\n\n" +
		": keep-alive\n\n" +
		"data: not-json\n\n" +
		"data: " + string(gemMustMarshal(t, map[string]any{"n": 2})) + "\r\n\n"
	// 逐字节写入，覆盖跨 Write 的半行与半截换行分隔符。
	for i := 0; i < len(full); i++ {
		if _, err := aw.Write([]byte(full[i : i+1])); err != nil {
			t.Fatal(err)
		}
	}
	aw.Finish()
	aw.Finish() // 幂等

	var arr []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &arr); err != nil {
		t.Fatalf("逐字节输入输出不是合法 JSON 数组: %q err=%v", rec.Body.String(), err)
	}
	if len(arr) != 2 || toInt(arr[0]["n"]) != 1 || toInt(arr[1]["n"]) != 2 {
		t.Fatalf("数组内容错: %v", arr)
	}
}

func TestSSEToJSONArrayWriter_EmptyStreamAndNonSSEPassthrough(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	aw := newSSEToJSONArrayWriter(rec)
	aw.Header().Set("Content-Type", "text/event-stream")
	aw.Finish()
	if rec.Body.String() != "[\n]\n" {
		t.Fatalf("空 SSE 流应输出合法空数组 [\n]\n，实际: %q", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("空流 Content-Type 应为 application/json: %s", ct)
	}

	rec2 := httptest.NewRecorder()
	aw2 := newSSEToJSONArrayWriter(rec2)
	body := "plain text, not sse"
	aw2.Header().Set("Content-Type", "text/plain")
	_, _ = aw2.Write([]byte(body))
	aw2.Finish()
	if rec2.Body.String() != body || rec2.Code != http.StatusOK {
		t.Fatalf("非 SSE 2xx 必须原样直通: %q code=%d", rec2.Body.String(), rec2.Code)
	}

	// 2xx 但 Content-Type 非 SSE 的错误/普通 JSON，即使调用了 Flush 也不应污染响应头或补括号。
	rec4 := httptest.NewRecorder()
	aw4 := newSSEToJSONArrayWriter(rec4)
	aw4.Flush()
	aw4.Header().Set("Content-Type", "application/json")
	_, _ = aw4.Write([]byte("{}"))
	aw4.Finish()
	if rec4.Body.String() != "{}" || strings.Contains(rec4.Body.String(), "[") {
		t.Fatalf("非 SSE JSON 输出异常: %q", rec4.Body.String())
	}
}
func TestSSEToJSONArrayWriter_PassthroughFlushBeforeWrite(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	aw := newSSEToJSONArrayWriter(rec)
	aw.Header().Set("Content-Type", "application/json")
	aw.Flush()
	aw.Finish()
	if rec.Body.Len() != 0 || rec.Code != http.StatusOK {
		t.Fatalf("直通模式 Flush 后空 Finish 不得写任何字节: code=%d body=%q", rec.Code, rec.Body.String())
	}
}
