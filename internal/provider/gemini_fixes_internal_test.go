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

package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGeminiStreamKeepsLengthFinishReasonWhenToolsPresent(t *testing.T) {
	// 放行回环地址使 httptest mock 上游可通过 SSRF 校验；不并行以免互相影响全局开关。
	withAllowPrivateUpstreams(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]}}]}`+"\n\n")
		_, _ = io.WriteString(w, "data: "+`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"MAX_TOKENS"}]}`+"\n\n")
	}))
	defer srv.Close()
	rec := httptest.NewRecorder()
	p := &GeminiProvider{}
	_, status, err := p.ChatCompletionStream(context.Background(), "k", srv.URL+"/v1beta", "gemini-2.5-flash",
		[]byte(`{"model":"gemini-2.5-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`), rec, rec, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("status=%d err=%v", status, err)
	}
	if strings.Contains(rec.Body.String(), `"finish_reason":"tool_calls"`) {
		t.Fatalf("MAX_TOKENS 不应被改成 tool_calls: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"finish_reason":"length"`) {
		t.Fatalf("应输出 length: %s", rec.Body.String())
	}
}

func TestGeminiUserPartsAcceptUntypedText(t *testing.T) {
	parts, err := geminiUserParts([]any{map[string]any{"text": "untyped hello"}})
	if err != nil || len(parts) != 1 || parts[0].(map[string]any)["text"] != "untyped hello" {
		t.Fatalf("无 type 的 text part 被吞: %v err=%v", parts, err)
	}
}

func TestGeminiGenerateContentURLHelper(t *testing.T) {
	if got := GeminiGenerateContentURL("", "models/gemini-2.5-flash", false); got != "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:generateContent" {
		t.Fatalf("non-stream url = %s", got)
	}
	if got := GeminiGenerateContentURL("http://up.local/v1beta/", "gemini-3-flash", true); got != "http://up.local/v1beta/models/gemini-3-flash:streamGenerateContent?alt=sse" {
		t.Fatalf("stream url = %s", got)
	}
}
