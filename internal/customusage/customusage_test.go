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

package customusage_test

import (
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/customusage"
)

func finishAfterChunks(contentType, path, aggregate string, body []byte, chunkSize int) (int64, bool) {
	p := customusage.NewParser(contentType, path, aggregate)
	if chunkSize <= 0 {
		p.Feed(body)
	} else {
		for offset := 0; offset < len(body); offset += chunkSize {
			end := offset + chunkSize
			if end > len(body) {
				end = len(body)
			}
			p.Feed(body[offset:end])
		}
	}
	return p.Finish()
}

func TestValidatePath(t *testing.T) {
	for _, path := range []string{"usage.total_tokens", "data.0.credits", "count", "a.0.b.1"} {
		if err := customusage.ValidatePath(path); err != nil {
			t.Errorf("ValidatePath(%q) = %v, want nil", path, err)
		}
	}
	for _, path := range []string{"", ".usage", "usage..x", "usage."} {
		if err := customusage.ValidatePath(path); err == nil {
			t.Errorf("ValidatePath(%q) = nil, want error", path)
		}
	}
}

func TestJSONExtraction(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		path        string
		aggregate   string
		body        string
		want        int64
		found       bool
	}{
		{"nested object", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":12}}`, 12, true},
		{"array index", "application/json", "data.0.credits", "last", `{"data":[{"credits":34}]}`, 34, true},
		{"float integral", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":12.0}}`, 12, true},
		{"zero is valid", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":0}}`, 0, true},
		{"max int64", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":9223372036854775807}}`, 9223372036854775807, true},
		{"sum equals last for single value", "application/json", "usage.total_tokens", "sum", `{"usage":{"total_tokens":12}}`, 12, true},
		{"charset parameter", "Application/JSON; charset=utf-8", "usage.total_tokens", "", `{"usage":{"total_tokens":5}}`, 5, true},
		{"plus json suffix", "application/vnd.api+json", "usage.total_tokens", "", `{"usage":{"total_tokens":6}}`, 6, true},
		{"bom and whitespace", "application/json", "usage.total_tokens", "", "\xef\xbb\xbf \n{\"usage\":{\"total_tokens\":7}}\n", 7, true},
		{"negative", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":-1}}`, 0, false},
		{"string value", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":"12"}}`, 0, false},
		{"fraction value", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":12.5}}`, 0, false},
		{"bool value", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":true}}`, 0, false},
		{"null value", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":null}}`, 0, false},
		{"over int64", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":9223372036854775808}}`, 0, false},
		{"over int64 exponent", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":1e19}}`, 0, false},
		{"missing field", "application/json", "usage.total_tokens", "", `{"usage":{"other":1}}`, 0, false},
		{"array out of range", "application/json", "data.0.credits", "", `{"data":[]}`, 0, false},
		{"scalar root", "application/json", "usage.total_tokens", "", `12`, 0, false},
		{"invalid json", "application/json", "usage.total_tokens", "", `{"usage":`, 0, false},
		{"trailing garbage", "application/json", "usage.total_tokens", "", `{"usage":{"total_tokens":12}} x`, 0, false},
		{"empty body", "application/json", "usage.total_tokens", "", ``, 0, false},
		{"non json content type", "text/plain", "usage.total_tokens", "", `{"usage":{"total_tokens":12}}`, 0, false},
		{"missing content type", "", "usage.total_tokens", "", `{"usage":{"total_tokens":12}}`, 0, false},
		{"json body on event stream", "text/event-stream", "usage.total_tokens", "", `{"usage":{"total_tokens":12}}`, 0, false},
		{"jsonx suffix is not json", "application/jsonx", "usage.total_tokens", "", `{"usage":{"total_tokens":12}}`, 0, false},
		{"empty path never matches", "application/json", "", "last", `12`, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found := finishAfterChunks(tt.contentType, tt.path, tt.aggregate, []byte(tt.body), 0)
			if got != tt.want || found != tt.found {
				t.Errorf("got (%d, %v), want (%d, %v)", got, found, tt.want, tt.found)
			}
		})
	}
}

func TestJSONBufferCap(t *testing.T) {
	prefix := `{"usage":{"total_tokens":12},"pad":"`
	suffix := `"}`
	exactPad := customusage.JSONBufferCap - len(prefix) - len(suffix)
	exact := prefix + strings.Repeat("a", exactPad) + suffix
	if len(exact) != customusage.JSONBufferCap {
		t.Fatalf("exact length = %d, want %d", len(exact), customusage.JSONBufferCap)
	}
	if got, ok := finishAfterChunks("application/json", "usage.total_tokens", "last", []byte(exact), 0); got != 12 || !ok {
		t.Errorf("exactly cap: got (%d, %v), want (12, true)", got, ok)
	}
	over := prefix + strings.Repeat("a", exactPad+1) + suffix
	if got, ok := finishAfterChunks("application/json", "usage.total_tokens", "last", []byte(over), 0); got != 0 || ok {
		t.Errorf("over cap: got (%d, %v), want (0, false)", got, ok)
	}
	p := customusage.NewParser("application/json", "usage.total_tokens", "sum")
	chunk := []byte(strings.Repeat("a", 1<<20))
	for i := 0; i < 9; i++ {
		p.Feed(chunk)
	}
	if got, ok := p.Finish(); got != 0 || ok {
		t.Errorf("chunked over cap: got (%d, %v), want (0, false)", got, ok)
	}
}

const sseContentType = "text/event-stream"

func TestSSEExtraction(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		path        string
		aggregate   string
		body        string
		want        int64
		found       bool
	}{
		{
			"last takes final cumulative value with ignored fields and comments",
			sseContentType, "usage.total_tokens", "last",
			": keep-alive note\n" +
				"event: message\n" +
				"id: 1\n" +
				"data: {\"usage\":{\"total_tokens\":10}}\n" +
				"\n" +
				"data: {\"usage\":{\"total_tokens\":20}}\n" +
				"\n" +
				"data: [DONE]\n\n",
			20, true,
		},
		{
			"sum adds incremental values",
			sseContentType, "usage.total_tokens", "sum",
			": comment\n" +
				"event: delta\n" +
				"data: {\"usage\":{\"total_tokens\":10}}\n\n" +
				"id: 2\n" +
				"data: {\"usage\":{\"total_tokens\":20}}\n\n" +
				"data: [DONE]\n\n",
			30, true,
		},
		{
			"empty aggregate defaults to last",
			sseContentType, "usage.total_tokens", "",
			"data: {\"usage\":{\"total_tokens\":10}}\n\ndata: {\"usage\":{\"total_tokens\":20}}\n\n",
			20, true,
		},
		{
			"multiline data joins with newline",
			sseContentType, "usage.total_tokens", "last",
			"data: {\ndata:   \"usage\": {\"total_tokens\": 42}\ndata: }\n\n",
			42, true,
		},
		{
			"crlf endings and data without space",
			"Text/Event-Stream; charset=utf-8", "usage.total_tokens", "last",
			"event: delta\r\ndata:{\"usage\":{\"total_tokens\":5}}\r\n\r\n" +
				"event: delta\r\ndata: {\"usage\":{\"total_tokens\":6}}\r\n\r\n",
			6, true,
		},
		{
			"trailing event without blank line",
			sseContentType, "usage.total_tokens", "last",
			"data: {\"usage\":{\"total_tokens\":3}}\n\ndata: {\"usage\":{\"total_tokens\":9}}",
			9, true,
		},
		{
			"zero value found in sse",
			sseContentType, "usage.total_tokens", "sum",
			"data: {\"usage\":{\"total_tokens\":0}}\n\n",
			0, true,
		},
		{
			"invalid and done events skipped",
			sseContentType, "usage.total_tokens", "sum",
			"data: [DONE]\n\ndata: not-json\n\ndata: {\"usage\":{\"other\":1}}\n\ndata: {\"usage\":{\"total_tokens\":4}}\n\n",
			4, true,
		},
		{
			"only done or non json never matches",
			sseContentType, "usage.total_tokens", "sum",
			"data: [DONE]\n\ndata: not-json\n\n",
			0, false,
		},
		{
			"saturated sum",
			sseContentType, "usage.total_tokens", "sum",
			"data: {\"usage\":{\"total_tokens\":9223372036854775807}}\n\n" +
				"data: {\"usage\":{\"total_tokens\":5}}\n\n",
			9223372036854775807, true,
		},
		{
			"multi line data with leading blank line",
			sseContentType, "usage.total_tokens", "last",
			"\n\ndata: {\"usage\":{\"total_tokens\":1}}\n\n",
			1, true,
		},
		{
			"bom at stream start",
			sseContentType, "usage.total_tokens", "last",
			"\xef\xbb\xbfdata: {\"usage\":{\"total_tokens\":2}}\n\n",
			2, true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found := finishAfterChunks(tt.contentType, tt.path, tt.aggregate, []byte(tt.body), 0)
			if got != tt.want || found != tt.found {
				t.Errorf("got (%d, %v), want (%d, %v)", got, found, tt.want, tt.found)
			}
		})
	}
}

func TestSSEEventCap(t *testing.T) {
	bigPayload := `{"usage":{"total_tokens":99},"pad":"` + strings.Repeat("x", customusage.SSEEventCap) + `"}`
	bigEvent := "data: " + bigPayload + "\n\n"
	body := "data: {\"usage\":{\"total_tokens\":7}}\n\n" + bigEvent + "data: {\"usage\":{\"total_tokens\":8}}\n\n"
	for _, tc := range []struct {
		aggregate string
		want      int64
	}{{"last", 8}, {"sum", 15}} {
		p := customusage.NewParser(sseContentType, "usage.total_tokens", tc.aggregate)
		p.Feed([]byte(body))
		got, found := p.Finish()
		if got != tc.want || !found {
			t.Errorf("%s: got (%d, %v), want (%d, true)", tc.aggregate, got, found, tc.want)
		}
	}
	// 超限事件位于末尾时也不计入
	tail := "data: {\"usage\":{\"total_tokens\":7}}\n\n" + bigEvent
	p := customusage.NewParser(sseContentType, "usage.total_tokens", "sum")
	p.Feed([]byte(tail))
	if got, found := p.Finish(); got != 7 || !found {
		t.Errorf("overflow tail: got (%d, %v), want (7, true)", got, found)
	}
	// 分片投递超限事件
	p = customusage.NewParser(sseContentType, "usage.total_tokens", "last")
	p.Feed([]byte("data: {\"usage\":{\"total_tokens\":7}}\n\n"))
	chunks := []byte(bigEvent + "data: {\"usage\":{\"total_tokens\":8}}\n\n")
	for offset := 0; offset < len(chunks); offset += 4096 {
		end := offset + 4096
		if end > len(chunks) {
			end = len(chunks)
		}
		p.Feed(chunks[offset:end])
	}
	if got, found := p.Finish(); got != 8 || !found {
		t.Errorf("chunked overflow: got (%d, %v), want (8, true)", got, found)
	}
	// 多条 data 行累计超限同样跳过整个事件
	multiChunk := "data: {\"usage\":{\"total_tokens\":11},\"pad\":\"" + strings.Repeat("z", 600<<10) + "\"}\n" +
		"data: {\"usage\":{\"total_tokens\":12},\"pad\":\"" + strings.Repeat("z", 600<<10) + "\"}\n" +
		"\n" +
		"data: {\"usage\":{\"total_tokens\":13}}\n\n"
	p = customusage.NewParser(sseContentType, "usage.total_tokens", "sum")
	p.Feed([]byte(multiChunk))
	if got, found := p.Finish(); got != 13 || !found {
		t.Errorf("multiline overflow: got (%d, %v), want (13, true)", got, found)
	}
	// 恰好等于上限的事件仍可解析
	prefix := `{"usage":{"total_tokens":9},"pad":"`
	suffix := `"}`
	exactPayload := prefix + strings.Repeat("y", customusage.SSEEventCap-len(prefix)-len(suffix)) + suffix
	if len(exactPayload) != customusage.SSEEventCap {
		t.Fatalf("exact payload length = %d, want %d", len(exactPayload), customusage.SSEEventCap)
	}
	p = customusage.NewParser(sseContentType, "usage.total_tokens", "last")
	p.Feed([]byte("data: " + exactPayload + "\n\n"))
	if got, found := p.Finish(); got != 9 || !found {
		t.Errorf("exactly cap: got (%d, %v), want (9, true)", got, found)
	}
}

func TestChunkedFeedMatchesWhole(t *testing.T) {
	sseBody := ": comment\r\n" +
		"event: delta\r\n" +
		"id: 1\r\n" +
		"data: {\"usage\":\r\n" +
		"data:   {\"total_tokens\": 4}\r\n" +
		"data: }\r\n" +
		"\r\n" +
		"data:{\"usage\":{\"total_tokens\":6}}\n\n" +
		"data: [DONE]\n\n" +
		"data: {\"usage\":{\"total_tokens\":8}}"
	for _, tc := range []struct {
		aggregate string
		want      int64
	}{{"last", 8}, {"sum", 18}} {
		wholeQ, wholeFound := finishAfterChunks(sseContentType, "usage.total_tokens", tc.aggregate, []byte(sseBody), 0)
		if wholeQ != tc.want || !wholeFound {
			t.Fatalf("whole %s: got (%d, %v), want (%d, true)", tc.aggregate, wholeQ, wholeFound, tc.want)
		}
		for _, size := range []int{1, 2, 3, 7, 64} {
			gotQ, gotFound := finishAfterChunks(sseContentType, "usage.total_tokens", tc.aggregate, []byte(sseBody), size)
			if gotQ != wholeQ || gotFound != wholeFound {
				t.Errorf("%s chunk size %d: got (%d, %v), want (%d, %v)", tc.aggregate, size, gotQ, gotFound, wholeQ, wholeFound)
			}
		}
	}
	jsonBody := `{"usage":{"total_tokens":12}}`
	for _, aggregate := range []string{"last", "sum"} {
		wholeQ, wholeFound := finishAfterChunks("application/json", "usage.total_tokens", aggregate, []byte(jsonBody), 0)
		if wholeQ != 12 || !wholeFound {
			t.Fatalf("json whole %s: got (%d, %v), want (12, true)", aggregate, wholeQ, wholeFound)
		}
		gotQ, gotFound := finishAfterChunks("application/json", "usage.total_tokens", aggregate, []byte(jsonBody), 1)
		if gotQ != wholeQ || gotFound != wholeFound {
			t.Errorf("json %s one-byte chunks: got (%d, %v), want (%d, %v)", aggregate, gotQ, gotFound, wholeQ, wholeFound)
		}
	}
}
