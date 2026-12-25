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

package notify

import (
	"context"
	"strings"
	"testing"

	"aigate/internal/event"
	"aigate/internal/model"
)

// TestAlertItemFormatting 断言告警文案与格式化函数的精确输出，并覆盖缺字段与未知事件类型。
func TestAlertItemFormatting(t *testing.T) {
	item, ok := alertItem(event.TypeAlertTriggered, map[string]any{
		"rule": "error_rate", "kind": "error_rate", "value": 0.12, "threshold": 0.05,
		"window": "5m0s", "model": "",
	})
	if !ok {
		t.Fatal("alert.triggered 应返回 ok=true")
	}
	if item.Type != event.TypeAlertTriggered {
		t.Errorf("Type = %q, want %q", item.Type, event.TypeAlertTriggered)
	}
	if item.Title != "告警触发：error_rate" {
		t.Errorf("Title = %q, want 告警触发：error_rate", item.Title)
	}
	wantBody := "规则 error_rate（error_rate）命中：当前值 12.00%，阈值 5.00%，窗口 5m0s，模型：全部模型"
	if item.Body != wantBody {
		t.Errorf("Body = %q, want %q", item.Body, wantBody)
	}
	if item.Link != "" {
		t.Errorf("Link = %q, want 空串", item.Link)
	}

	// slow_request 用秒、两位小数；有模型时展示模型本身。
	item, ok = alertItem(event.TypeAlertTriggered, map[string]any{
		"rule": "slow", "kind": "slow_request", "value": 30.0, "threshold": 30.0,
		"window": "", "model": "gpt-x",
	})
	if !ok {
		t.Fatal("alert.triggered(slow_request) 应返回 ok=true")
	}
	if !strings.Contains(item.Body, "当前值 30.00 秒，阈值 30.00 秒") {
		t.Errorf("slow_request Body = %q, 应含 当前值 30.00 秒，阈值 30.00 秒", item.Body)
	}
	if !strings.Contains(item.Body, "模型：gpt-x") {
		t.Errorf("slow_request Body = %q, 应含 模型：gpt-x", item.Body)
	}

	// 恢复文案。
	item, ok = alertItem(event.TypeAlertResolved, map[string]any{
		"rule": "latency", "kind": "latency", "window": "5m0s",
		"triggered_at": "2026-12-25T02:00:00Z",
	})
	if !ok {
		t.Fatal("alert.resolved 应返回 ok=true")
	}
	if item.Title != "告警恢复：latency" {
		t.Errorf("Title = %q, want 告警恢复：latency", item.Title)
	}
	wantResolved := "规则 latency（latency）已恢复；触发时间：2026-12-25T02:00:00Z，窗口：5m0s"
	if item.Body != wantResolved {
		t.Errorf("Body = %q, want %q", item.Body, wantResolved)
	}
	if item.Type != event.TypeAlertResolved || item.Link != "" {
		t.Errorf("Type = %q、Link = %q, want alert.resolved 与空串", item.Type, item.Link)
	}

	// 未知事件类型。
	if _, ok := alertItem("alert.unknown", map[string]any{"rule": "error_rate"}); ok {
		t.Error("未知事件类型应返回 ok=false")
	}

	// data 缺字段、为 nil 与类型不符均不 panic。
	if item, ok := alertItem(event.TypeAlertTriggered, nil); !ok {
		t.Error("已知事件类型即使 data 为 nil 也应返回 ok=true")
	} else if item.Title != "告警触发：" || item.Link != "" {
		t.Errorf("data 为 nil 时 Title = %q、Link = %q, want 告警触发： 与空串", item.Title, item.Link)
	}
	if item, ok := alertItem(event.TypeAlertTriggered, map[string]any{
		"rule": 123, "value": "not-a-float", "threshold": true,
	}); !ok {
		t.Error("字段类型不符时也应返回 ok=true")
	} else if item.Title != "告警触发：" {
		t.Errorf("类型不符时 Title = %q, want 告警触发：", item.Title)
	}
	if _, ok := alertItem(event.TypeAlertResolved, nil); !ok {
		t.Error("alert.resolved 即使 data 为 nil 也应返回 ok=true")
	}

	// formatAlertValue 各分支。
	cases := []struct {
		kind string
		v    float64
		want string
	}{
		{"error_rate", 0.123, "12.30%"},
		{"upstream_failure_rate", 0.1, "10.00%"},
		{"latency", 1.5, "1.50 秒"},
		{"slow_request", 30, "30.00 秒"},
		{"other", 1.5, "1.5"},
		{"", 2, "2"},
	}
	for _, tc := range cases {
		if got := formatAlertValue(tc.kind, tc.v); got != tc.want {
			t.Errorf("formatAlertValue(%q, %g) = %q, want %q", tc.kind, tc.v, got, tc.want)
		}
	}
}

// TestNotifyAlertCreatesAdminRowsOnly 断言告警通知只落库到启用的 admin 用户，未知类型不产生通知。
func TestNotifyAlertCreatesAdminRowsOnly(t *testing.T) {
	store := newNotifStore(t)
	adminID := seedNotifUser(t, store, "admin@example.com", model.RoleAdmin, true)
	disabledAdminID := seedNotifUser(t, store, "off-admin@example.com", model.RoleAdmin, false)
	groupAdminID := seedNotifUser(t, store, "group-admin@example.com", model.RoleGroupAdmin, true)

	svc := NewService(store, 0)
	data := map[string]any{
		"rule": "error_rate", "kind": "error_rate", "value": 0.12, "threshold": 0.05,
		"window": "5m0s", "model": "",
	}
	if err := svc.NotifyAlert(context.Background(), event.TypeAlertTriggered, data); err != nil {
		t.Fatalf("NotifyAlert: %v", err)
	}

	rows := listNotifRows(t, store, adminID)
	if len(rows) != 1 {
		t.Fatalf("enabled admin 通知条数 = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Type != event.TypeAlertTriggered {
		t.Errorf("Type = %q, want %q", row.Type, event.TypeAlertTriggered)
	}
	if row.Title != "告警触发：error_rate" {
		t.Errorf("Title = %q, want 告警触发：error_rate", row.Title)
	}
	if row.Link != "" {
		t.Errorf("Link = %q, want 空串", row.Link)
	}

	if got := listNotifRows(t, store, disabledAdminID); len(got) != 0 {
		t.Errorf("禁用的 admin 收到 %d 条通知, want 0", len(got))
	}
	if got := listNotifRows(t, store, groupAdminID); len(got) != 0 {
		t.Errorf("group_admin 收到 %d 条通知, want 0", len(got))
	}

	// 未知事件类型返回 nil 且不写库。
	if err := svc.NotifyAlert(context.Background(), "alert.unknown", data); err != nil {
		t.Errorf("未知事件类型返回错误: %v", err)
	}
	if got := listNotifRows(t, store, adminID); len(got) != 1 {
		t.Errorf("未知事件类型后通知条数 = %d, want 1", len(got))
	}
}
