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

// 本文件钉住 Tools API 流式“有结果”判定器的两个纯逻辑：JSON 响应类型判定与增量字段扫描。

import (
	"strings"
	"testing"
)

func TestToolsJSONContentType(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"application/json", true},
		{"application/json; charset=utf-8", true},
		{"application/problem+json", true},
		{"APPLICATION/JSON", true},
		{"text/plain", false},
		{"", false},
		{"application/jsonx", false},
	}
	for _, tc := range cases {
		if got := toolsJSONContentType(tc.in); got != tc.want {
			t.Errorf("toolsJSONContentType(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestToolsBillableParser(t *testing.T) {
	cases := []struct {
		name string
		kind toolsResultKind
		body string
		want bool
	}{
		{"search non-empty", toolsResultSearch, `{"type":"text","results":[{"title":"a"}]}`, true},
		{"search empty", toolsResultSearch, `{"type":"text","results":[]}`, false},
		{"search whitespace empty", toolsResultSearch, `{"results": [  ]}`, false},
		{"search missing", toolsResultSearch, `{"type":"text"}`, false},
		{"search nested only", toolsResultSearch, `{"wrapper":{"results":[1]}}`, false},
		{"search wrong type", toolsResultSearch, `{"results":"x"}`, false},
		{"search after big content", toolsResultSearch, `{"content":"` + strings.Repeat("x", 1<<20) + `","results":[1]}`, true},
		{"search truncated before element", toolsResultSearch, `{"results":[`, false},
		{"search element then truncated", toolsResultSearch, `{"results":[1`, true},
		{"fetch non-empty", toolsResultFetch, `{"title":"t","content":"# hi"}`, true},
		{"fetch empty", toolsResultFetch, `{"title":"t","content":""}`, false},
		{"fetch whitespace", toolsResultFetch, `{"content":" \n\t "}`, false},
		{"fetch escaped content", toolsResultFetch, `{"content":"\n# hi"}`, true},
		{"fetch unicode space", toolsResultFetch, `{"content":"\u0020"}`, false},
		{"fetch missing", toolsResultFetch, `{"title":"t"}`, false},
		{"fetch non-string", toolsResultFetch, `{"content":1}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, chunkSize := range []int{len(tc.body), 1, 7} {
				p := newToolsBillableParser(tc.kind)
				for i := 0; i < len(tc.body); i += chunkSize {
					end := i + chunkSize
					if end > len(tc.body) {
						end = len(tc.body)
					}
					p.Feed([]byte(tc.body[i:end]))
					if !tc.want && p.Billable() {
						t.Fatalf("chunk=%d: Billable() true at %d, want false", chunkSize, end)
					}
				}
				if got := p.Billable(); got != tc.want {
					t.Errorf("chunk=%d: Billable() = %v, want %v", chunkSize, got, tc.want)
				}
			}
		})
	}
}
