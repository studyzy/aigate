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

package dto_test

import (
	"fmt"
	"testing"

	"github.com/tencentcloud/aigate/internal/dto"
)

// TestNormalizeProxyHosts 覆盖主机规则归一化：大小写与空白、空输入、非法主机、
// 非法 action、重复 host 与数量上限。
func TestNormalizeProxyHosts(t *testing.T) {
	t.Run("normalize and keep order", func(t *testing.T) {
		got, err := dto.NormalizeProxyHosts([]dto.ProxyHostRule{
			{Host: "  API.Anthropic.COM  ", Action: dto.ProxyActionInspect},
			{Host: "\tRegistry.NPMJS.org\n", Action: dto.ProxyActionTunnel},
			{Host: "api.openai.com", Action: dto.ProxyActionInspect},
		})
		if err != nil {
			t.Fatalf("NormalizeProxyHosts() error = %v", err)
		}
		want := []dto.ProxyHostRule{
			{Host: "api.anthropic.com", Action: dto.ProxyActionInspect},
			{Host: "registry.npmjs.org", Action: dto.ProxyActionTunnel},
			{Host: "api.openai.com", Action: dto.ProxyActionInspect},
		}
		if len(got) != len(want) {
			t.Fatalf("len(got) = %d, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("got[%d] = %+v, want %+v", i, got[i], want[i])
			}
		}
	})

	t.Run("empty input returns non-nil empty slice", func(t *testing.T) {
		for _, in := range [][]dto.ProxyHostRule{nil, {}} {
			got, err := dto.NormalizeProxyHosts(in)
			if err != nil {
				t.Fatalf("NormalizeProxyHosts(%v) error = %v", in, err)
			}
			if got == nil || len(got) != 0 {
				t.Fatalf("NormalizeProxyHosts(%v) = %#v, want non-nil empty slice", in, got)
			}
		}
	})

	t.Run("invalid host and action", func(t *testing.T) {
		cases := []struct {
			name   string
			host   string
			action string
		}{
			{"url", "https://api.openai.com", dto.ProxyActionInspect},
			{"port", "api.openai.com:443", dto.ProxyActionInspect},
			{"wildcard", "*.openai.com", dto.ProxyActionInspect},
			{"ip literal", "127.0.0.1", dto.ProxyActionInspect},
			{"leading hyphen label", "-bad.example", dto.ProxyActionInspect},
			{"empty label", "a..b", dto.ProxyActionInspect},
			{"empty host", "", dto.ProxyActionInspect},
			{"whitespace host", "   ", dto.ProxyActionInspect},
			{"userinfo", "user@api.openai.com", dto.ProxyActionInspect},
			{"invalid action", "api.openai.com", "proxy"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := dto.NormalizeProxyHosts([]dto.ProxyHostRule{{Host: tc.host, Action: tc.action}}); err == nil {
					t.Fatalf("NormalizeProxyHosts(%q, %q) error = nil, want error", tc.host, tc.action)
				}
			})
		}
	})

	t.Run("duplicate host", func(t *testing.T) {
		if _, err := dto.NormalizeProxyHosts([]dto.ProxyHostRule{
			{Host: "API.OpenAI.com", Action: dto.ProxyActionInspect},
			{Host: "api.openai.com", Action: dto.ProxyActionTunnel},
		}); err == nil {
			t.Fatal("NormalizeProxyHosts() error = nil, want duplicate error")
		}
	})

	t.Run("too many rules", func(t *testing.T) {
		in := make([]dto.ProxyHostRule, 0, 257)
		for i := 0; i < 257; i++ {
			in = append(in, dto.ProxyHostRule{
				Host:   fmt.Sprintf("h%d.example", i),
				Action: dto.ProxyActionInspect,
			})
		}
		if _, err := dto.NormalizeProxyHosts(in); err == nil {
			t.Fatal("NormalizeProxyHosts(257 rules) error = nil, want error")
		}
		if _, err := dto.NormalizeProxyHosts(in[:256]); err != nil {
			t.Fatalf("NormalizeProxyHosts(256 rules) error = %v, want nil", err)
		}
	})
}

// TestDecodeProxyHosts 覆盖主机规则 JSON 文本解码：空值、合法归一化与非法 JSON。
func TestDecodeProxyHosts(t *testing.T) {
	t.Run("empty input returns non-nil empty slice", func(t *testing.T) {
		for _, raw := range []string{"", "   ", " [ ] "} {
			got, err := dto.DecodeProxyHosts(raw)
			if err != nil {
				t.Fatalf("DecodeProxyHosts(%q) error = %v", raw, err)
			}
			if got == nil || len(got) != 0 {
				t.Fatalf("DecodeProxyHosts(%q) = %#v, want non-nil empty slice", raw, got)
			}
		}
	})

	t.Run("valid json is normalized", func(t *testing.T) {
		got, err := dto.DecodeProxyHosts(`[{"host":" API.OpenAI.COM ","action":"inspect"},{"host":"registry.npmjs.org","action":"tunnel"}]`)
		if err != nil {
			t.Fatalf("DecodeProxyHosts() error = %v", err)
		}
		want := []dto.ProxyHostRule{
			{Host: "api.openai.com", Action: dto.ProxyActionInspect},
			{Host: "registry.npmjs.org", Action: dto.ProxyActionTunnel},
		}
		if len(got) != len(want) {
			t.Fatalf("len(got) = %d, want %d", len(got), len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("got[%d] = %+v, want %+v", i, got[i], want[i])
			}
		}
	})

	t.Run("invalid json", func(t *testing.T) {
		for _, raw := range []string{"{", `{"host":"api.openai.com"}`} {
			if _, err := dto.DecodeProxyHosts(raw); err == nil {
				t.Fatalf("DecodeProxyHosts(%q) error = nil, want error", raw)
			}
		}
	})
}
