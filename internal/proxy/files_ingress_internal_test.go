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

// 本文件钉住 Files 入口的三个纯函数：供应商名、file_id 分段转义与目标 URL 拼接。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFilesProviderFromRequest(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		want     string
		wantOK   bool
	}{
		{name: "default empty", provider: "", want: "openai", wantOK: true},
		{name: "path value", provider: "openai", want: "openai", wantOK: true},
		{name: "lower and trim", provider: "  Azure-OpenAI_1  ", want: "azure-openai_1", wantOK: true},
		{name: "slash", provider: "openai/x", wantOK: false},
		{name: "uppercase", provider: "OpenAI!", wantOK: false},
		{name: "too long", provider: strings.Repeat("a", 65), wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/v1/files", nil)
			if tc.provider != "" {
				r.SetPathValue("provider", tc.provider)
			}
			got, ok := filesProviderFromRequest(r)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("filesProviderFromRequest = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestEscapeFileID(t *testing.T) {
	cases := []struct {
		raw    string
		want   string
		wantOK bool
	}{
		{raw: "file-1", want: "file-1", wantOK: true},
		{raw: "files/abc", want: "files/abc", wantOK: true},
		{raw: "a b", want: "a%20b", wantOK: true},
		{raw: "%2f", want: "%252f", wantOK: true},
		{raw: "%2f..%2fadmin", want: "%252f..%252fadmin", wantOK: true},
		{raw: "", wantOK: false},
		{raw: ".", wantOK: false},
		{raw: "..", wantOK: false},
		{raw: "a//b", wantOK: false},
		{raw: "a/../b", wantOK: false},
		{raw: "/file-1", wantOK: false},
		{raw: "file-1/", wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			got, ok := escapeFileID(tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("escapeFileID(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestFilesTargetURL(t *testing.T) {
	up := filesUpstream{baseURL: "https://x.test/v1", apiKey: "sk-up"}
	cases := []struct {
		name      string
		escapedID string
		content   bool
		rawQuery  string
		want      string
	}{
		{name: "list with query", rawQuery: "purpose=batch&limit=2", want: "https://x.test/v1/files?purpose=batch&limit=2"},
		{name: "list without query", want: "https://x.test/v1/files"},
		{name: "single id", escapedID: "file-1", want: "https://x.test/v1/files/file-1"},
		{name: "multi segment id with content", escapedID: "files/abc", content: true, rawQuery: "x=1", want: "https://x.test/v1/files/files/abc/content?x=1"},
		{name: "escaped percent injection", escapedID: "%252f..%252fadmin", want: "https://x.test/v1/files/%252f..%252fadmin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := filesTargetURL(up, tc.escapedID, tc.content, tc.rawQuery)
			if got != tc.want {
				t.Fatalf("filesTargetURL = %q, want %q", got, tc.want)
			}
		})
	}
}
