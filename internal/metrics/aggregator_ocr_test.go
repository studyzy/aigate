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

package metrics_test

// 聚合器的接口契约、批量读取与坏键容错测试。

import (
	"context"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/tencentcloud/aigate/internal/metrics"
)

// TestNilAggregatorInInterfaceDoesNotPanic：nil 具体指针被装进 AlertAggregator 接口时
// 方法应返回 error（评估器 fail-open），不得解引用 nil client 而 panic。
func TestNilAggregatorInInterfaceDoesNotPanic(t *testing.T) {
	var concrete *metrics.Aggregator
	var boxed metrics.AlertAggregator = concrete
	if boxed == nil {
		t.Fatal("装箱后的接口应为非 nil（正是本用例要防的形态）")
	}
	ctx := context.Background()
	if err := boxed.Publish(ctx, metrics.WindowSnapshot{}); err == nil {
		t.Error("Publish 应返回 error")
	}
	if _, err := boxed.Fleet(ctx); err == nil {
		t.Error("Fleet 应返回 error")
	}
	if ok, err := boxed.Acquire(ctx, "error_rate", time.Minute); err == nil || ok {
		t.Errorf("Acquire = (%v, %v), want (false, error)", ok, err)
	}
}

// pipelineCountingHook 区分「逐键单命令」与「pipeline 批量」两种 Redis 往返。
type pipelineCountingHook struct {
	pipelineCalls atomic.Int64
	hgetallCalls  atomic.Int64
	pipedHGetAll  atomic.Int64
}

func (*pipelineCountingHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *pipelineCountingHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "hgetall" {
			h.hgetallCalls.Add(1)
		}
		return next(ctx, cmd)
	}
}

func (h *pipelineCountingHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		h.pipelineCalls.Add(1)
		for _, cmd := range cmds {
			if cmd.Name() == "hgetall" {
				h.pipedHGetAll.Add(1)
			}
		}
		return next(ctx, cmds)
	}
}

// TestAggregatorFleetBatchesReadsForLargeFleet：实例数增长时，逐键 HGETALL 必须合并成
// pipeline 批量往返，且全部实例仍被正确求和（不再共用固定 500ms deadline）。
func TestAggregatorFleetBatchesReadsForLargeFleet(t *testing.T) {
	_, client := newSharedRedis(t)
	ctx := context.Background()
	const instances = 250
	for i := 0; i < instances; i++ {
		a := metrics.NewAggregator(client, fmt.Sprintf("node-%d", i))
		if err := a.Publish(ctx, metrics.WindowSnapshot{Requests: 1, LatencyBuckets: make([]uint64, snapshotBucketCount)}); err != nil {
			t.Fatalf("Publish(node-%d) 失败: %v", i, err)
		}
	}
	hook := &pipelineCountingHook{}
	client.AddHook(hook)

	got, err := metrics.NewAggregator(client, "reader").Fleet(ctx)
	if err != nil {
		t.Fatalf("Fleet 失败: %v", err)
	}
	if got.Requests != instances {
		t.Errorf("Fleet.Requests = %d, want %d", got.Requests, instances)
	}
	if len(got.LatencyBuckets) != snapshotBucketCount {
		t.Errorf("桶数 = %d, want %d", len(got.LatencyBuckets), snapshotBucketCount)
	}
	if n := hook.hgetallCalls.Load(); n != 0 {
		t.Errorf("逐键 HGETALL 次数 = %d, want 0（应走 pipeline）", n)
	}
	if n := hook.pipedHGetAll.Load(); n != instances {
		t.Errorf("pipeline 内 HGETALL 命令数 = %d, want %d", n, instances)
	}
	if n := hook.pipelineCalls.Load(); n > (instances+99)/100+1 {
		t.Errorf("pipeline 批量往返次数 = %d, want <= %d（不得随实例数线性增长）",
			n, (instances+99)/100+1)
	}
}

// TestAggregatorFleetSkipsInvalidWindowKey：滚动升级期间的旧格式/损坏键只跳过并告警，
// 不得让所有有效实例的快照一起作废。
func TestAggregatorFleetSkipsInvalidWindowKey(t *testing.T) {
	s, client := newSharedRedis(t)
	ctx := context.Background()
	valid := metrics.WindowSnapshot{Requests: 20, Errors: 2, LatencyBuckets: filledBuckets(3)}
	a := metrics.NewAggregator(client, "node-a")
	if err := a.Publish(ctx, valid); err != nil {
		t.Fatalf("Publish 失败: %v", err)
	}
	// 旧格式：桶数与当前版本不符。
	s.HSet("aigate:alert:window:old-format", "requests", "100", "errors", "100",
		"upstream_attempts", "100", "upstream_failures", "100", "buckets", "1,2,3")
	// 错类型键：HGETALL 返回 WRONGTYPE，pipeline.Exec 会把该命令错误作为批次错误返回。
	s.Set("aigate:alert:window:wrong-type", "not-a-hash")

	got, err := a.Fleet(ctx)
	if err != nil {
		t.Fatalf("单个坏键不得让 Fleet 返回 error: %v", err)
	}
	if !reflect.DeepEqual(got, valid) {
		t.Errorf("Fleet = %+v, want 仅有效实例 %+v", got, valid)
	}
}

// TestAggregatorFleetSkipsWrongTypeKeyAlone：单独一个错类型键也不能让 Fleet 失败，
// 更不得把其它实例的快照作废。
func TestAggregatorFleetSkipsWrongTypeKeyAlone(t *testing.T) {
	s, client := newSharedRedis(t)
	ctx := context.Background()
	s.Set("aigate:alert:window:wrong-type", "not-a-hash")
	valid := metrics.WindowSnapshot{Requests: 5, LatencyBuckets: filledBuckets(1)}
	a := metrics.NewAggregator(client, "node-a")
	if err := a.Publish(ctx, valid); err != nil {
		t.Fatalf("Publish 失败: %v", err)
	}

	got, err := a.Fleet(ctx)
	if err != nil {
		t.Fatalf("单个错类型键不得让 Fleet 返回 error: %v", err)
	}
	if !reflect.DeepEqual(got, valid) {
		t.Errorf("Fleet = %+v, want 仅有效实例 %+v", got, valid)
	}
}
