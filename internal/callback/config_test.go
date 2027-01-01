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

package callback_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/callback"
)

func TestLoadRawConfig_EmptyDefaults(t *testing.T) {
	got, err := callback.LoadRawConfig("")
	if err != nil {
		t.Fatalf("LoadRawConfig(\"\") 失败：%v", err)
	}
	if string(got) != "{}" {
		t.Errorf("默认应返回 {}，实得 %q", got)
	}
}

func TestLoadRawConfig_InlineValid(t *testing.T) {
	want := []byte(`{"public_key":"pk","secret_key":"sk"}`)
	got, err := callback.LoadRawConfig(string(want))
	if err != nil {
		t.Fatalf("合法内联配置应通过：%v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("应原样返回，实得 %q", got)
	}
}

func TestLoadRawConfig_InvalidInline(t *testing.T) {
	cases := []struct{ name, in string }{
		{"array", "[]"},
		{"plain text", "not-json"},
		{"number", "123"},
		{"malformed object", "{bad}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := callback.LoadRawConfig(tc.in)
			if err == nil {
				t.Fatalf("LoadRawConfig(%q) 应报错", tc.in)
			}
			if !strings.Contains(err.Error(), "invalid callback config") {
				t.Errorf("错误信息 %q 未包含 'invalid callback config'", err.Error())
			}
		})
	}
}
