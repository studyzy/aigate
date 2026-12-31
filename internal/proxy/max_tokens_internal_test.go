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

import "testing"

func TestEnforceResponsesMaxTokens(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body map[string]any
		want any
	}{
		{"absent gets the cap", map[string]any{"input": "hi"}, float64(100)},
		{"stricter client cap is kept", map[string]any{"max_output_tokens": float64(50)}, float64(50)},
		{"larger client cap is tightened", map[string]any{"max_output_tokens": float64(9000)}, float64(100)},
		{"non-positive is treated as absent", map[string]any{"max_output_tokens": float64(-1)}, float64(100)},
		{"non-numeric is treated as absent", map[string]any{"max_output_tokens": "9000"}, float64(100)},
		{"null is treated as absent", map[string]any{"max_output_tokens": nil}, float64(100)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			enforceResponsesMaxTokens(tc.body, 100)
			if got := tc.body["max_output_tokens"]; got != tc.want {
				t.Fatalf("max_output_tokens = %v, want %v", got, tc.want)
			}
			if _, ok := tc.body["max_tokens"]; ok {
				t.Fatalf("Responses body must never gain chat max_tokens: %v", tc.body)
			}
		})
	}
}
