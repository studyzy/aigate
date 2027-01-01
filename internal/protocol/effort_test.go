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

package protocol_test

import (
	"testing"

	"github.com/tencentcloud/aigate/internal/protocol"
)

func TestJoinEffortLevels(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   []string
		want string
	}{
		{"empty", nil, ""},
		{"sorted by ladder, not input order", []string{"high", "low", "medium"}, "low,medium,high"},
		{"case and spaces normalized", []string{" HIGH ", "Low"}, "low,high"},
		{"mixed case dedup", []string{"high", "low", "LOW"}, "low,high"},
		{"invalid level ignored", []string{"high", "extreme", "low"}, "low,high"},
		{"none sorts first", []string{"low", "none"}, "none,low"},
		{"blank entries dropped", []string{"", "low", "  "}, "low"},
		{"duplicates collapse", []string{"low", "low"}, "low"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := protocol.JoinEffortLevels(c.in); got != c.want {
				t.Fatalf("JoinEffortLevels(%v) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestSplitEffortLevels(t *testing.T) {
	t.Parallel()

	if got := protocol.SplitEffortLevels(""); got == nil || len(got) != 0 {
		t.Fatalf("empty stored value must yield an empty non-nil slice, got %#v", got)
	}
	got := protocol.SplitEffortLevels("low, medium ,high")
	if len(got) != 3 || got[0] != "low" || got[1] != "medium" || got[2] != "high" {
		t.Fatalf("SplitEffortLevels = %#v", got)
	}
}

func TestValidateEffortLevels(t *testing.T) {
	t.Parallel()

	if msg := protocol.ValidateEffortLevels([]string{"low", "medium", "high"}); msg != "" {
		t.Fatalf("valid levels rejected: %q", msg)
	}
	if msg := protocol.ValidateEffortLevels([]string{"LOW"}); msg != "" {
		t.Fatalf("uppercase level must be accepted: %q", msg)
	}
	if msg := protocol.ValidateEffortLevels(nil); msg != "" {
		t.Fatalf("empty list must be accepted: %q", msg)
	}
	if msg := protocol.ValidateEffortLevels([]string{"extreme"}); msg != "effort_levels contains an unknown level: extreme" {
		t.Fatalf("unknown level error = %q", msg)
	}
	if msg := protocol.ValidateEffortLevels([]string{"low", "low"}); msg != "effort_levels contains a duplicate level: low" {
		t.Fatalf("duplicate level error = %q", msg)
	}
}
