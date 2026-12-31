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

package assistant_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/assistant"
)

const sanitizeRedacted = "[REDACTED]"

func sanitizeDecodeJSON(t *testing.T, data []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("unmarshal JSON %s: %v", data, err)
	}
	return v
}

func sanitizeAssertJSONEqual(t *testing.T, got []byte, want any) {
	t.Helper()
	if !json.Valid(got) {
		t.Fatalf("sanitized output is not valid JSON: %s", got)
	}
	wantRaw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal want: %v", err)
	}
	gotVal := sanitizeDecodeJSON(t, got)
	wantVal := sanitizeDecodeJSON(t, wantRaw)
	if !reflect.DeepEqual(gotVal, wantVal) {
		t.Fatalf("sanitized JSON mismatch:\n got: %s\nwant: %s", got, wantRaw)
	}
}

func TestSanitizeValueSensitiveFields(t *testing.T) {
	s := assistant.NewSanitizer()
	cases := []struct {
		name string
		in   any
		want any
	}{
		{
			name: "nested object and array sensitive keys",
			in: map[string]any{
				"user": map[string]any{
					"password":           "p@ss",
					"smtp_password":      "smtp",
					"new_password":       "new",
					"current_password":   "cur",
					"oidc_client_secret": "oidc",
				},
				"list": []any{
					map[string]any{"token": "tok", "access_token": "at", "refresh_token": "rt", "csrf_token": "ct"},
					map[string]any{"api_key": "ak", "api_key_secret": "aks", "client_secret": "cs"},
				},
			},
			want: map[string]any{
				"user": map[string]any{
					"password":           sanitizeRedacted,
					"smtp_password":      sanitizeRedacted,
					"new_password":       sanitizeRedacted,
					"current_password":   sanitizeRedacted,
					"oidc_client_secret": sanitizeRedacted,
				},
				"list": []any{
					map[string]any{"token": sanitizeRedacted, "access_token": sanitizeRedacted, "refresh_token": sanitizeRedacted, "csrf_token": sanitizeRedacted},
					map[string]any{"api_key": sanitizeRedacted, "api_key_secret": sanitizeRedacted, "client_secret": sanitizeRedacted},
				},
			},
		},
		{
			name: "sensitive keys redact whole nested object or array",
			in: map[string]any{
				"token":               map[string]any{"nested": "x"},
				"secret":              []any{"a", "b"},
				"private_key":         map[string]any{"pem": "x"},
				"authorization":       "Bearer x",
				"cookie":              "c",
				"set-cookie":          "sc",
				"headers":             map[string]any{"X-Api-Key": "v"},
				"custom_headers":      []any{"a"},
				"custom_http_headers": map[string]any{"X": "y"},
				"upstream_headers":    "raw",
			},
			want: map[string]any{
				"token":               sanitizeRedacted,
				"secret":              sanitizeRedacted,
				"private_key":         sanitizeRedacted,
				"authorization":       sanitizeRedacted,
				"cookie":              sanitizeRedacted,
				"set-cookie":          sanitizeRedacted,
				"headers":             sanitizeRedacted,
				"custom_headers":      sanitizeRedacted,
				"custom_http_headers": sanitizeRedacted,
				"upstream_headers":    sanitizeRedacted,
			},
		},
		{
			name: "case insensitive key match",
			in: map[string]any{
				"Authorization":      "Bearer x",
				"API_KEY":            "k",
				"Smtp_Password":      "p",
				"CUSTOM_HEADERS":     "h",
				"Upstream_Headers":   "u",
				"OIDC_Client_Secret": "oidc",
			},
			want: map[string]any{
				"Authorization":      sanitizeRedacted,
				"API_KEY":            sanitizeRedacted,
				"Smtp_Password":      sanitizeRedacted,
				"CUSTOM_HEADERS":     sanitizeRedacted,
				"Upstream_Headers":   sanitizeRedacted,
				"OIDC_Client_Secret": sanitizeRedacted,
			},
		},
		{
			name: "nested arrays of arrays",
			in:   []any{[]any{map[string]any{"secret": "x"}}},
			want: []any{[]any{map[string]any{"secret": sanitizeRedacted}}},
		},
		{
			name: "free text token leaf",
			in:   map[string]any{"note": "key sk-ag-abcdefghijklmnopqrstuv"},
			want: map[string]any{"note": "key " + sanitizeRedacted},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := s.SanitizeValue(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("SanitizeValue mismatch:\n got: %#v\nwant: %#v", got, tc.want)
			}
		})
	}
}

func TestSanitizeValueSecretsPath(t *testing.T) {
	s := assistant.NewSanitizer()
	in := map[string]any{
		"secrets": []any{
			map[string]any{"key": "X-Api-Key", "value": "SECRET_SENTINEL"},
			map[string]any{"key": "X-Nested", "value": map[string]any{"deep": "SECRET_SENTINEL_NESTED"}},
		},
		"credentials": []any{
			map[string]any{
				"name":     "upstream-a",
				"password": "cred-password",
				"secrets": []any{
					map[string]any{"key": "API_KEY", "value": "SECRET_SENTINEL_CRED"},
				},
			},
		},
		"other": []any{
			map[string]any{"key": "K", "value": "VISIBLE"},
		},
		"secrets_count": 2,
	}
	want := map[string]any{
		"secrets": []any{
			map[string]any{"key": "X-Api-Key", "value": sanitizeRedacted},
			map[string]any{"key": "X-Nested", "value": sanitizeRedacted},
		},
		"credentials": []any{
			map[string]any{
				"name":     "upstream-a",
				"password": sanitizeRedacted,
				"secrets": []any{
					map[string]any{"key": "API_KEY", "value": sanitizeRedacted},
				},
			},
		},
		"other": []any{
			map[string]any{"key": "K", "value": "VISIBLE"},
		},
		"secrets_count": 2,
	}
	got := s.SanitizeValue(in)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SanitizeValue mismatch:\n got: %#v\nwant: %#v", got, want)
	}
	// 输入不可被就地修改。
	first := in["secrets"].([]any)[0].(map[string]any)
	if first["value"] != "SECRET_SENTINEL" {
		t.Fatalf("SanitizeValue mutated input secrets: %#v", first)
	}
}

func TestSanitizeValueSecretsUnexpectedShape(t *testing.T) {
	s := assistant.NewSanitizer()
	in := map[string]any{
		"a": map[string]any{"secrets": "RAW"},
		"b": map[string]any{"secrets": map[string]any{"key": "K", "value": "RAW"}},
	}
	want := map[string]any{
		"a": map[string]any{"secrets": sanitizeRedacted},
		"b": map[string]any{"secrets": map[string]any{"key": "K", "value": sanitizeRedacted}},
	}
	if got := s.SanitizeValue(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("SanitizeValue mismatch:\n got: %#v\nwant: %#v", got, want)
	}
}

func TestSanitizeValueNormalizesUnsupportedTypes(t *testing.T) {
	type payload struct {
		Password string `json:"password"`
		Token    string `json:"token"`
		Name     string `json:"name"`
		Count    int    `json:"prompt_tokens"`
	}
	s := assistant.NewSanitizer()
	cases := []struct {
		name string
		in   any
		want any
	}{
		{
			name: "map string string",
			in: map[string]string{
				"password": "SENSITIVE_PASSWORD",
				"api_key":  "SENSITIVE_KEY",
				"name":     "visible",
			},
			want: map[string]any{
				"password": sanitizeRedacted,
				"api_key":  sanitizeRedacted,
				"name":     "visible",
			},
		},
		{
			name: "slice string",
			in:   []string{"visible", "sk" + "-ag-" + "abcdefghijklmnop"},
			want: []any{"visible", sanitizeRedacted},
		},
		{
			name: "struct",
			in: payload{
				Password: "SENSITIVE_PASSWORD",
				Token:    "SENSITIVE_TOKEN",
				Name:     "visible",
				Count:    5,
			},
			want: map[string]any{
				"password":      sanitizeRedacted,
				"token":         sanitizeRedacted,
				"name":          "visible",
				"prompt_tokens": 5,
			},
		},
		{
			name: "nested typed map inside map string any",
			in: map[string]any{
				"nested": map[string]string{"password": "SENSITIVE_PASSWORD", "name": "visible"},
			},
			want: map[string]any{
				"nested": map[string]any{"password": sanitizeRedacted, "name": "visible"},
			},
		},
		{
			name: "json raw message",
			in:   json.RawMessage(`{"password":"SENSITIVE_PASSWORD","prompt_tokens":7}`),
			want: map[string]any{"password": sanitizeRedacted, "prompt_tokens": 7},
		},
		{
			name: "invalid json raw message fails closed",
			in:   json.RawMessage(`{invalid`),
			want: sanitizeRedacted,
		},
		{
			name: "unmarshalable value fails closed",
			in:   make(chan int),
			want: sanitizeRedacted,
		},
		{
			name: "plain byte slice fails closed",
			in:   []byte("SENSITIVE_BYTES"),
			want: sanitizeRedacted,
		},
	}
	sentinels := []string{"SENSITIVE_PASSWORD", "SENSITIVE_TOKEN", "SENSITIVE_KEY", "SENSITIVE_BYTES"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := s.SanitizeValue(tc.in)
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("marshal sanitized value: %v", err)
			}
			sanitizeAssertJSONEqual(t, raw, tc.want)
			for _, sentinel := range sentinels {
				if strings.Contains(string(raw), sentinel) {
					t.Fatalf("sanitized output leaked sentinel %q: %s", sentinel, raw)
				}
			}
		})
	}
}

func TestSanitizeValuePreservesNonSecrets(t *testing.T) {
	s := assistant.NewSanitizer()
	fields := []struct {
		name  string
		value any
	}{
		{"prompt_tokens", 10},
		{"completion_tokens", 20},
		{"total_tokens", 30},
		{"max_tokens", 4096},
		{"max_output_tokens", 8192},
		{"context_min_tokens", 1024},
		{"token_quota_rules", []any{map[string]any{"window": "minute", "limit": 100}}},
		{"api_key_id", 7},
		{"api_key_name", "primary"},
		{"api_key_prefix", "sk-ag-abcd"},
		{"proxy_api_key_prefix", "sk-ag-xy"},
		{"has_token", true},
		{"has_password", false},
		{"smtp_password_set", true},
		{"api_key_hash", "sha256:abc"},
	}
	for _, f := range fields {
		t.Run(f.name, func(t *testing.T) {
			in := map[string]any{f.name: f.value}
			if got := s.SanitizeValue(in); !reflect.DeepEqual(got, in) {
				t.Fatalf("SanitizeValue changed non-sensitive field %q:\n got: %#v\nwant: %#v", f.name, got, in)
			}
			raw, err := json.Marshal(in)
			if err != nil {
				t.Fatalf("marshal input: %v", err)
			}
			out, err := s.SanitizeJSON(raw)
			if err != nil {
				t.Fatalf("SanitizeJSON: %v", err)
			}
			sanitizeAssertJSONEqual(t, out, in)
		})
	}
}

func TestSanitizeJSONIsFormatIndependent(t *testing.T) {
	s := assistant.NewSanitizer()
	compact := []byte(`{"user":{"password":"secret","api_key_prefix":"sk-ag-abcd","prompt_tokens":12,"roles":["admin","ops"]}}`)
	pretty := []byte("{\n  \"user\": {\n    \"roles\" : [ \"admin\", \"ops\" ],\n    \"prompt_tokens\": 12,\n    \"api_key_prefix\": \"sk-ag-abcd\",\n    \"password\": \"secret\"\n  }\n}\n")
	outCompact, err := s.SanitizeJSON(compact)
	if err != nil {
		t.Fatalf("SanitizeJSON compact: %v", err)
	}
	outPretty, err := s.SanitizeJSON(pretty)
	if err != nil {
		t.Fatalf("SanitizeJSON pretty: %v", err)
	}
	if string(outCompact) != string(outPretty) {
		t.Fatalf("output depends on input formatting:\n compact: %s\n  pretty: %s", outCompact, outPretty)
	}
	want := map[string]any{
		"user": map[string]any{
			"password":       sanitizeRedacted,
			"api_key_prefix": "sk-ag-abcd",
			"prompt_tokens":  12,
			"roles":          []any{"admin", "ops"},
		},
	}
	sanitizeAssertJSONEqual(t, outCompact, want)
}

func TestSanitizeJSONParsesBeforeRedacting(t *testing.T) {
	s := assistant.NewSanitizer()
	cases := []struct {
		name string
		in   string
		want any
	}{
		{
			name: "escaped key and token in string leaf",
			in:   `{"pass\u0077ord":"secret","note":"sk-ag-abcdefghijklmnop"}`,
			want: map[string]any{"password": sanitizeRedacted, "note": sanitizeRedacted},
		},
		{
			name: "top level array",
			in:   `[{"token":"secret","prompt_tokens":5}]`,
			want: []any{map[string]any{"token": sanitizeRedacted, "prompt_tokens": 5}},
		},
		{
			name: "null values preserved except sensitive keys",
			in:   `{"hidden":null,"token":null,"secrets":null}`,
			want: map[string]any{"hidden": nil, "token": sanitizeRedacted, "secrets": nil},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := s.SanitizeJSON([]byte(tc.in))
			if err != nil {
				t.Fatalf("SanitizeJSON: %v", err)
			}
			sanitizeAssertJSONEqual(t, out, tc.want)
		})
	}
}

func TestSanitizeJSONInvalidInput(t *testing.T) {
	s := assistant.NewSanitizer()
	for _, in := range []string{"", "{", `{"password":}`, "{} trailing", "{}{}"} {
		if _, err := s.SanitizeJSON([]byte(in)); err == nil {
			t.Errorf("SanitizeJSON(%q) error = nil, want error", in)
		}
	}
}

func TestSanitizeTextTokens(t *testing.T) {
	s := assistant.NewSanitizer()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain text", "hello world", "hello world"},
		{"already redacted marker preserved", "key [REDACTED]", "key [REDACTED]"},
		{"sk-ag token", "key sk-ag-abcdefghijklmnop", "key " + sanitizeRedacted},
		{"gk token", "gk-ABCDEFGHIJKLMNOP", sanitizeRedacted},
		{"too short sk-ag token preserved", "sk-ag-abcdefghijklmno", "sk-ag-abcdefghijklmno"},
		{"too short gk token preserved", "gk-abcdefghijklmno", "gk-abcdefghijklmno"},
		{"surrounding text preserved", "prefix sk-ag-abcdefghijklmnop suffix", "prefix " + sanitizeRedacted + " suffix"},
		{"multiple tokens", "a sk-ag-aaaaaaaaaaaaaaaa b gk-bbbbbbbbbbbbbbbb c", "a " + sanitizeRedacted + " b " + sanitizeRedacted + " c"},
		{"token charset with underscore and dash", "sk-ag-abc_def-1234567890", sanitizeRedacted},
		{"token followed by punctuation", "sk-ag-1234567890abcdef,", sanitizeRedacted + ","},
		{"header style text", "Authorization: Bearer sk-ag-abcdefghijklmnop", "Authorization: Bearer " + sanitizeRedacted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := s.SanitizeText(tc.in)
			if got != tc.want {
				t.Fatalf("SanitizeText(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if again := s.SanitizeText(got); again != got {
				t.Fatalf("SanitizeText not idempotent: %q -> %q", got, again)
			}
		})
	}
}

func TestSanitizeIsSecretField(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"password", true},
		{"smtp_password", true},
		{"oidc_client_secret", true},
		{"OIDC_Client_Secret", true},
		{"PASSWORD", true},
		{"new_password", true},
		{"current_password", true},
		{"token", true},
		{"secret", true},
		{"api_key", true},
		{"api_key_secret", true},
		{"client_secret", true},
		{"access_token", true},
		{"refresh_token", true},
		{"csrf_token", true},
		{"private_key", true},
		{"authorization", true},
		{"cookie", true},
		{"set-cookie", true},
		{"headers", true},
		{"custom_headers", true},
		{"custom_http_headers", true},
		{"upstream_headers", true},
		{"secrets[].value", true},
		{"credentials[].secrets[].value", true},
		{"Secrets[].Value", true},
		{"credentials[2].secrets[0].value", true},
		{"secrets.value", true},
		{"headers.Authorization", true},
		{"headers.x-custom", true},
		{"api_key_prefix", false},
		{"proxy_api_key_prefix", false},
		{"has_token", false},
		{"has_password", false},
		{"smtp_password_set", false},
		{"api_key_hash", false},
		{"api_key_id", false},
		{"api_key_name", false},
		{"prompt_tokens", false},
		{"completion_tokens", false},
		{"total_tokens", false},
		{"max_tokens", false},
		{"max_output_tokens", false},
		{"context_min_tokens", false},
		{"token_quota_rules", false},
		{"secrets", false},
		{"credentials", false},
		{"secrets[].key", false},
		{"credentials[].secrets[].key", false},
		{"credentials[].secrets[].name", false},
		{"value", false},
		{"", false},
		{"   ", false},
	}
	for _, tc := range cases {
		if got := assistant.IsSecretField(tc.path); got != tc.want {
			t.Errorf("IsSecretField(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
