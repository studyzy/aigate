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

package jsonx_test

import (
	"encoding/json"
	"testing"

	"github.com/tencentcloud/aigate/internal/jsonx"
)

// TestAppendTopLevelStringField 验证在顶层对象末尾追加字符串字段且逐字保留其余字节。
func TestAppendTopLevelStringField(t *testing.T) {
	in := []byte(`{"model":"m","speed":2}`)
	out, err := jsonx.AppendTopLevelStringField(in, "stream_format", "sse")
	if err != nil {
		t.Fatalf("AppendTopLevelStringField err = %v", err)
	}
	want := `{"model":"m","speed":2,"stream_format":"sse"}`
	if string(out) != want {
		t.Fatalf("out = %s, want %s", out, want)
	}

	// 大整数精度与字段顺序保持不变。
	big := []byte(`{"seed":9007199254740993,"model":"m","big":12345678901234567890}`)
	out, err = jsonx.AppendTopLevelStringField(big, "stream_format", "sse")
	if err != nil {
		t.Fatalf("AppendTopLevelStringField err = %v", err)
	}
	wantBig := `{"seed":9007199254740993,"model":"m","big":12345678901234567890,"stream_format":"sse"}`
	if string(out) != wantBig {
		t.Fatalf("out = %s, want %s", out, wantBig)
	}

	// 值需要正确 JSON 转义。
	out, err = jsonx.AppendTopLevelStringField([]byte(`{"a":1}`), "k", "q\"\n\\")
	if err != nil {
		t.Fatalf("AppendTopLevelStringField err = %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("appended body is not valid JSON: %v (%s)", err, out)
	}
	if got, _ := decoded["k"].(string); got != "q\"\n\\" {
		t.Fatalf("decoded k = %q", decoded["k"])
	}
}

// TestAppendTopLevelStringFieldPreservesWhitespace 验证尾部空白与空对象场景。
func TestAppendTopLevelStringFieldPreservesWhitespace(t *testing.T) {
	in := []byte("{\"model\":\"m\"}  \n\t")
	out, err := jsonx.AppendTopLevelStringField(in, "stream_format", "sse")
	if err != nil {
		t.Fatalf("AppendTopLevelStringField err = %v", err)
	}
	want := "{\"model\":\"m\",\"stream_format\":\"sse\"}  \n\t"
	if string(out) != want {
		t.Fatalf("out = %q, want %q", out, want)
	}

	out, err = jsonx.AppendTopLevelStringField([]byte("{}"), "stream_format", "sse")
	if err != nil {
		t.Fatalf("AppendTopLevelStringField on empty object err = %v", err)
	}
	if string(out) != `{"stream_format":"sse"}` {
		t.Fatalf("empty object out = %s", out)
	}

	out, err = jsonx.AppendTopLevelStringField([]byte("{ }"), "stream_format", "sse")
	if err != nil {
		t.Fatalf("AppendTopLevelStringField on spaced empty object err = %v", err)
	}
	if got := string(out); got != `{ "stream_format":"sse"}` {
		t.Fatalf("spaced empty object out = %q", got)
	}
	if !json.Valid(out) {
		t.Fatalf("spaced empty object output is not valid JSON: %q", out)
	}
}

// TestAppendTopLevelStringFieldErrors 验证空 body、非对象、非法 key 与重复 key 均报错。
func TestAppendTopLevelStringFieldErrors(t *testing.T) {
	cases := []struct {
		name  string
		body  []byte
		key   string
		value string
	}{
		{name: "empty body", body: nil, key: "k", value: "v"},
		{name: "whitespace body", body: []byte("  "), key: "k", value: "v"},
		{name: "invalid json", body: []byte(`{"a":`), key: "k", value: "v"},
		{name: "array", body: []byte(`[1,2]`), key: "k", value: "v"},
		{name: "string", body: []byte(`"x"`), key: "k", value: "v"},
		{name: "number", body: []byte(`12`), key: "k", value: "v"},
		{name: "null", body: []byte(`null`), key: "k", value: "v"},
		{name: "empty key", body: []byte(`{"a":1}`), key: "", value: "v"},
		{name: "quote in key", body: []byte(`{"a":1}`), key: `a"b`, value: "v"},
		{name: "backslash in key", body: []byte(`{"a":1}`), key: `a\b`, value: "v"},
		{name: "duplicate key", body: []byte(`{"stream_format":"json"}`), key: "stream_format", value: "sse"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := jsonx.AppendTopLevelStringField(tc.body, tc.key, tc.value); err == nil {
				t.Fatalf("AppendTopLevelStringField(%q, %q) expected error, got nil", tc.body, tc.key)
			}
		})
	}

	// 同名嵌套 key 不影响顶层追加。
	out, err := jsonx.AppendTopLevelStringField([]byte(`{"nested":{"stream_format":"x"}}`), "stream_format", "sse")
	if err != nil {
		t.Fatalf("nested same key must not conflict: %v", err)
	}
	if string(out) != `{"nested":{"stream_format":"x"},"stream_format":"sse"}` {
		t.Fatalf("unexpected output: %s", out)
	}
}
