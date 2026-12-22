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

package metrics

import (
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"aigate/internal/event"
)

// newFleetRedis 启动共享 Redis，供两个评估器各自的聚合器使用。
func newFleetRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	t.Helper()
	s := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: s.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return s, client
}

// TestEvaluatorFallsBackToLocalOnRedisError Redis 故障后仍按本地窗口触发且只发一条告警。
func TestEvaluatorFallsBackToLocalOnRedisError(t *testing.T) {
	s, client := newFleetRedis(t)
	agg := NewAggregator(client, "node-a")
	fx := newEvaluatorFixture(t, DefaultRules(), agg)
	fx.seedRequests(2) // 本地 2/20 = 10%，超过默认 5% 阈值。
	s.Close()

	warn := captureWarnings(t)
	fx.e.evaluate()
	got := fx.emitter.of(event.TypeAlertTriggered)
	if len(got) != 1 {
		t.Fatalf("Redis 故障后触发 %d 条告警, want 1", len(got))
	}
	if v, ok := got[0]["value"].(float64); !ok || math.Abs(v-0.1) > 1e-9 {
		t.Errorf("告警 value = %v, want 本地窗口错误率 0.1", got[0]["value"])
	}
	if got := metricValue(t, fx.c, metricAlertState, KindErrorRate); got != "1" {
		t.Errorf("aigate_alert_state = %q, want 1", got)
	}
	if !strings.Contains(warn.String(), "falling back to local window") {
		t.Errorf("未按要求 slog.Warn 回落: %s", warn.String())
	}
}

// TestFleetErrorRateTriggersOneAlert 两个实例各 1/20 错误，单实例样本不足；
// 集群级 2/40 命中规则，规则级选主保证只产生一条 alert.triggered。
func TestFleetErrorRateTriggersOneAlert(t *testing.T) {
	_, client := newFleetRedis(t)
	rules := []Rule{{
		Name: "fleet_error_rate", Kind: KindErrorRate, Threshold: 0.05,
		Window: windowSpan, MinSamples: 30, Cooldown: 10 * time.Minute,
	}}
	fa := newEvaluatorFixture(t, rules, NewAggregator(client, "node-a"))
	fb := newEvaluatorFixture(t, rules, NewAggregator(client, "node-b"))
	fa.seedRequests(1)
	fb.seedRequests(1)

	// 第一个周期只有 node-a 上报，集群 1/20 未达 min_samples。
	fa.e.evaluate()
	if n := len(fa.emitter.of(event.TypeAlertTriggered)); n != 0 {
		t.Fatalf("集群 1/20 时触发 %d 条告警, want 0", n)
	}

	// 第二个周期集群 2/40 = 5% 命中；随后 node-a 再评估一次验证持续排他。
	fb.e.evaluate()
	fa.e.evaluate()
	total := len(fa.emitter.of(event.TypeAlertTriggered)) + len(fb.emitter.of(event.TypeAlertTriggered))
	if total != 1 {
		t.Errorf("alert.triggered 共 %d 条, want 1", total)
	}
	if got := metricValue(t, fa.c, metricAlertsTriggeredTotal, rules[0].Name); got != "" && got != "0" {
		t.Errorf("未持锁实例 aigate_alerts_triggered_total = %q, want 0", got)
	}
	if got := metricValue(t, fb.c, metricAlertsTriggeredTotal, rules[0].Name); got != "1" {
		t.Errorf("持锁实例 aigate_alerts_triggered_total = %q, want 1", got)
	}
}

// TestLocalModeWithoutRedis agg == nil 时用本地 Window() 评估，且 nil client 返回 nil 聚合器。
func TestLocalModeWithoutRedis(t *testing.T) {
	if got := NewAggregator(nil, "node-a"); got != nil {
		t.Errorf("NewAggregator(nil) = %v, want nil", got)
	}
	host, err := os.Hostname()
	if err != nil {
		host = "unknown"
	}
	if got, want := NewInstanceID(), fmt.Sprintf("%s@%d", host, os.Getpid()); got != want {
		t.Errorf("NewInstanceID() = %q, want %q", got, want)
	}

	fx := newEvaluatorFixture(t, DefaultRules(), nil)
	fx.seedRequests(2)
	warn := captureWarnings(t)
	fx.e.evaluate()
	got := fx.emitter.of(event.TypeAlertTriggered)
	if len(got) != 1 {
		t.Fatalf("单机形态触发 %d 条告警, want 1", len(got))
	}
	if v, ok := got[0]["value"].(float64); !ok || math.Abs(v-0.1) > 1e-9 {
		t.Errorf("告警 value = %v, want 本地窗口错误率 0.1", got[0]["value"])
	}
	if got := metricValue(t, fx.c, metricAlertState, KindErrorRate); got != "1" {
		t.Errorf("aigate_alert_state = %q, want 1", got)
	}
	if warn.Len() > 0 {
		t.Errorf("单机形态不应产生告警日志: %s", warn.String())
	}
}
