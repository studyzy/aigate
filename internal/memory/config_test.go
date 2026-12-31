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

package memory_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/memory"
)

func TestParseConfigDefaults(t *testing.T) {
	cfg, err := memory.ParseConfig(json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("ParseConfig({}) error = %v", err)
	}
	if cfg.Endpoint != "" {
		t.Errorf("Endpoint = %q, want empty", cfg.Endpoint)
	}
	if cfg.CredentialID != 0 {
		t.Errorf("CredentialID = %d, want 0", cfg.CredentialID)
	}
	if cfg.ServiceID != "aigate" {
		t.Errorf("ServiceID = %q, want aigate", cfg.ServiceID)
	}
	if cfg.TimeoutMS != 800 {
		t.Errorf("TimeoutMS = %d, want 800", cfg.TimeoutMS)
	}
	if cfg.CharBudget != 6000 {
		t.Errorf("CharBudget = %d, want 6000", cfg.CharBudget)
	}
	if cfg.CacheTTLSeconds != 300 {
		t.Errorf("CacheTTLSeconds = %d, want 300", cfg.CacheTTLSeconds)
	}
	if !cfg.Inject {
		t.Error("Inject = false, want true")
	}
	if !cfg.Extract {
		t.Error("Extract = false, want true")
	}
}

func TestParseConfigExplicitFalse(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantInj   bool
		wantExtra bool
	}{
		{name: "inject-false", raw: `{"inject": false}`, wantInj: false, wantExtra: true},
		{name: "extract-false", raw: `{"extract": false}`, wantInj: true, wantExtra: false},
		{name: "both-false", raw: `{"inject": false, "extract": false}`, wantInj: false, wantExtra: false},
		{name: "both-true", raw: `{"inject": true, "extract": true}`, wantInj: true, wantExtra: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := memory.ParseConfig(json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("ParseConfig(%s) error = %v", tc.raw, err)
			}
			if cfg.Inject != tc.wantInj {
				t.Errorf("Inject = %v, want %v", cfg.Inject, tc.wantInj)
			}
			if cfg.Extract != tc.wantExtra {
				t.Errorf("Extract = %v, want %v", cfg.Extract, tc.wantExtra)
			}
		})
	}
}

func TestParseConfigExplicitValues(t *testing.T) {
	cfg, err := memory.ParseConfig(json.RawMessage(
		`{"endpoint":"https://core.example.com:8443/","credential_id":7,"service_id":"my-service_1","timeout_ms":1500,"char_budget":12000,"cache_ttl_seconds":0,"inject":false,"extract":true}`,
	))
	if err != nil {
		t.Fatalf("ParseConfig error = %v", err)
	}
	if cfg.Endpoint != "https://core.example.com:8443/" {
		t.Errorf("Endpoint = %q", cfg.Endpoint)
	}
	if cfg.CredentialID != 7 {
		t.Errorf("CredentialID = %d, want 7", cfg.CredentialID)
	}
	if cfg.ServiceID != "my-service_1" {
		t.Errorf("ServiceID = %q, want my-service_1", cfg.ServiceID)
	}
	if cfg.TimeoutMS != 1500 {
		t.Errorf("TimeoutMS = %d, want 1500", cfg.TimeoutMS)
	}
	if cfg.CharBudget != 12000 {
		t.Errorf("CharBudget = %d, want 12000", cfg.CharBudget)
	}
	if cfg.CacheTTLSeconds != 0 {
		t.Errorf("CacheTTLSeconds = %d, want explicit 0 preserved", cfg.CacheTTLSeconds)
	}
	if cfg.Inject {
		t.Error("Inject = true, want false")
	}
	if !cfg.Extract {
		t.Error("Extract = false, want true")
	}
}

func TestParseConfigEmptyServiceIDUsesDefault(t *testing.T) {
	cfg, err := memory.ParseConfig(json.RawMessage(`{"service_id":""}`))
	if err != nil {
		t.Fatalf("ParseConfig error = %v", err)
	}
	if cfg.ServiceID != "aigate" {
		t.Errorf("ServiceID = %q, want aigate", cfg.ServiceID)
	}
}

func TestParseConfigRejectsUnknownField(t *testing.T) {
	if _, err := memory.ParseConfig(json.RawMessage(`{"unknown": true}`)); err == nil {
		t.Fatal("ParseConfig with unknown field should fail")
	}
}

func TestParseConfigRejectsTrailingData(t *testing.T) {
	cases := []string{
		`{} {}`,
		`{"timeout_ms":10} garbage`,
		`{"timeout_ms":10}[]`,
	}
	for _, raw := range cases {
		if _, err := memory.ParseConfig(json.RawMessage(raw)); err == nil {
			t.Errorf("ParseConfig(%s) should reject trailing data", raw)
		}
	}
	if _, err := memory.ParseConfig(json.RawMessage(`{"timeout_ms":10}   `)); err != nil {
		t.Errorf("ParseConfig with trailing whitespace should succeed: %v", err)
	}
}

func TestParseConfigRejectsNonObject(t *testing.T) {
	for _, raw := range []string{``, `[]`, `null`, `"aigate"`, `123`} {
		if _, err := memory.ParseConfig(json.RawMessage(raw)); err == nil {
			t.Errorf("ParseConfig(%q) should fail", raw)
		}
	}
}

func TestParseConfigRejectsRelativeEndpoint(t *testing.T) {
	for _, endpoint := range []string{"core:8420", "localhost:8420", "example.com", "/v3", "//core:8420", "http://"} {
		raw := `{"endpoint":"` + endpoint + `"}`
		if _, err := memory.ParseConfig(json.RawMessage(raw)); err == nil {
			t.Errorf("ParseConfig endpoint %q should be rejected", endpoint)
		}
	}
}

func TestParseConfigRejectsEndpointPath(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
	}{
		{name: "path", endpoint: "http://core:8420/v3"},
		{name: "trailing-path", endpoint: "http://core:8420/v3/"},
		{name: "escaped-path", endpoint: "http://core:8420/%2F"},
		{name: "query", endpoint: "http://core:8420/?a=1"},
		{name: "force-query", endpoint: "http://core:8420/?"},
		{name: "fragment", endpoint: "http://core:8420/#frag"},
		{name: "userinfo", endpoint: "http://u:p@core:8420"},
		{name: "missing-host", endpoint: "http://:8420"},
		{name: "opaque", endpoint: "http:core"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"endpoint":"` + tc.endpoint + `"}`
			if _, err := memory.ParseConfig(json.RawMessage(raw)); err == nil {
				t.Errorf("ParseConfig endpoint %q should be rejected", tc.endpoint)
			}
		})
	}
}

func TestParseConfigAcceptsEndpointRootForms(t *testing.T) {
	for _, endpoint := range []string{
		"http://core:8420",
		"https://core.example.com",
		"http://127.0.0.1:8420/",
		"http://[::1]:8420",
	} {
		raw := `{"endpoint":"` + endpoint + `"}`
		if _, err := memory.ParseConfig(json.RawMessage(raw)); err != nil {
			t.Errorf("ParseConfig endpoint %q should be accepted: %v", endpoint, err)
		}
	}
}

func TestParseConfigRejectsBadServiceID(t *testing.T) {
	for _, serviceID := range []string{"bad id", "a/b", "a.b", "a|b", "a$b", strings.Repeat("a", 33)} {
		raw := `{"service_id":"` + serviceID + `"}`
		if _, err := memory.ParseConfig(json.RawMessage(raw)); err == nil {
			t.Errorf("ParseConfig service_id %q should be rejected", serviceID)
		}
	}
	if _, err := memory.ParseConfig(json.RawMessage(`{"service_id":"` + strings.Repeat("a", 32) + `"}`)); err != nil {
		t.Errorf("ParseConfig 32-char service_id should be accepted: %v", err)
	}
}

func TestParseConfigTimeoutBounds(t *testing.T) {
	cases := []struct {
		raw     string
		want    int
		wantErr bool
	}{
		{raw: `{"timeout_ms":1}`, want: 1},
		{raw: `{"timeout_ms":30000}`, want: 30000},
		{raw: `{"timeout_ms":0}`, wantErr: true},
		{raw: `{"timeout_ms":-1}`, wantErr: true},
		{raw: `{"timeout_ms":30001}`, wantErr: true},
	}
	for _, tc := range cases {
		cfg, err := memory.ParseConfig(json.RawMessage(tc.raw))
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseConfig(%s) should fail", tc.raw)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseConfig(%s) error = %v", tc.raw, err)
			continue
		}
		if cfg.TimeoutMS != tc.want {
			t.Errorf("ParseConfig(%s).TimeoutMS = %d, want %d", tc.raw, cfg.TimeoutMS, tc.want)
		}
	}
}

func TestParseConfigCharBudgetBounds(t *testing.T) {
	cases := []struct {
		raw     string
		want    int
		wantErr bool
	}{
		{raw: `{"char_budget":1}`, want: 1},
		{raw: `{"char_budget":64000}`, want: 64000},
		{raw: `{"char_budget":0}`, wantErr: true},
		{raw: `{"char_budget":-1}`, wantErr: true},
		{raw: `{"char_budget":64001}`, wantErr: true},
	}
	for _, tc := range cases {
		cfg, err := memory.ParseConfig(json.RawMessage(tc.raw))
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseConfig(%s) should fail", tc.raw)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseConfig(%s) error = %v", tc.raw, err)
			continue
		}
		if cfg.CharBudget != tc.want {
			t.Errorf("ParseConfig(%s).CharBudget = %d, want %d", tc.raw, cfg.CharBudget, tc.want)
		}
	}
}

func TestParseConfigCacheTTLBounds(t *testing.T) {
	cases := []struct {
		raw     string
		want    int
		wantErr bool
	}{
		{raw: `{"cache_ttl_seconds":0}`, want: 0},
		{raw: `{"cache_ttl_seconds":86400}`, want: 86400},
		{raw: `{"cache_ttl_seconds":-1}`, wantErr: true},
		{raw: `{"cache_ttl_seconds":86401}`, wantErr: true},
	}
	for _, tc := range cases {
		cfg, err := memory.ParseConfig(json.RawMessage(tc.raw))
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseConfig(%s) should fail", tc.raw)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseConfig(%s) error = %v", tc.raw, err)
			continue
		}
		if cfg.CacheTTLSeconds != tc.want {
			t.Errorf("ParseConfig(%s).CacheTTLSeconds = %d, want %d", tc.raw, cfg.CacheTTLSeconds, tc.want)
		}
	}
}
