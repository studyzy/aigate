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

package model

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// 慢 SQL 阈值：默认 200ms，支持自定义阈值，0 关闭慢 SQL 日志但保留 SQL 错误日志。
func TestOpenConfigSlowSQLThreshold(t *testing.T) {
	cases := []struct {
		name      string
		threshold []time.Duration
		elapsed   time.Duration
		err       error
		wantLog   bool
		wantSub   string
	}{
		{"default under 200ms", nil, 150 * time.Millisecond, nil, false, ""},
		{"default over 200ms", nil, 250 * time.Millisecond, nil, true, "SLOW SQL >= 200ms"},
		{"custom 500ms under", []time.Duration{500 * time.Millisecond}, 300 * time.Millisecond, nil, false, ""},
		{"custom 500ms over", []time.Duration{500 * time.Millisecond}, 600 * time.Millisecond, nil, true, "SLOW SQL >= 500ms"},
		{"zero disables slow log", []time.Duration{0}, 5 * time.Second, nil, false, ""},
		{"zero keeps error log", []time.Duration{0}, 5 * time.Millisecond, errors.New("boom"), true, "boom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf strings.Builder
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
			defer slog.SetDefault(prev)

			l := openConfig(DBTypeSQLite, tc.threshold...).Logger
			l.Trace(context.Background(), time.Now().Add(-tc.elapsed), func() (string, int64) {
				return "INSERT INTO t (api_key) VALUES (?)", 1
			}, tc.err)

			out := buf.String()
			if (out != "") != tc.wantLog {
				t.Fatalf("Trace logs = %q, wantLog=%v", out, tc.wantLog)
			}
			if tc.wantSub != "" && !strings.Contains(out, tc.wantSub) {
				t.Fatalf("Trace logs = %q, want substring %q", out, tc.wantSub)
			}
		})
	}
}
