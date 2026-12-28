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

package requestlog

// Stop 与清理循环的并发收尾白盒测试：Close 必须等清理 goroutine 退出后再调用。

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pruneGatePlugin 允许把一次周期性 Prune 卡住，以观察 Stop 是否等待它结束。
type pruneGatePlugin struct {
	*fakePlugin
	gate    chan struct{}
	entered chan struct{}
	block   atomic.Bool

	mu              sync.Mutex
	closed          bool
	pruneAfterClose bool
}

func (p *pruneGatePlugin) Prune(ctx context.Context, before time.Time) (int64, error) {
	if !p.block.Load() {
		return p.fakePlugin.Prune(ctx, before)
	}
	select {
	case p.entered <- struct{}{}:
	default:
	}
	<-p.gate
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		p.pruneAfterClose = true
	}
	return 0, nil
}

func (p *pruneGatePlugin) Close() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	return p.fakePlugin.Close()
}

func (p *pruneGatePlugin) state() (closed, after bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed, p.pruneAfterClose
}

// TestWriterStopJoinsPruneLoop：Stop 必须等清理循环退出才 Close；清理期间 Close 不得发生，
// 也不得在 Close 之后再触发一次 Prune。
func TestWriterStopJoinsPruneLoop(t *testing.T) {
	p := &pruneGatePlugin{
		fakePlugin: &fakePlugin{retention: time.Hour},
		gate:       make(chan struct{}),
		entered:    make(chan struct{}, 1),
	}
	w := NewWriter(p)
	w.pruneInterval = time.Millisecond
	w.batchInterval = time.Hour
	w.Start() // 启动时的同步清理未被阻塞

	p.block.Store(true)
	select {
	case <-p.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("周期性 Prune 未进入阻塞门")
	}

	stopped := make(chan struct{})
	go func() {
		w.Stop(context.Background())
		close(stopped)
	}()

	select {
	case <-stopped:
		t.Fatal("Stop 在 Prune 尚未结束时就返回（会在插件关闭后继续访问插件）")
	case <-time.After(50 * time.Millisecond):
	}
	if got := p.closeCount(); got != 0 {
		t.Fatalf("Prune 进行中 Close 已被调用 %d 次，want 0", got)
	}

	close(p.gate)
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("Prune 结束后 Stop 未返回")
	}
	if got := p.closeCount(); got != 1 {
		t.Errorf("Close() = %d, want 1", got)
	}
	closed, after := p.state()
	if !closed || after {
		t.Errorf("停机收尾状态 = (closed=%v, pruneAfterClose=%v), want (true, false)", closed, after)
	}
}

// TestWriterStopBoundedJoinWithBlockedPrune：短 ctx + Prune 被卡住时，Stop 必须在
// 有界窗口内返回（放行逃生口），且不得在 Prune 仍在运行时调用 Close。
func TestWriterStopBoundedJoinWithBlockedPrune(t *testing.T) {
	p := &pruneGatePlugin{
		fakePlugin: &fakePlugin{retention: time.Hour},
		gate:       make(chan struct{}),
		entered:    make(chan struct{}, 1),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(p.gate) }) }
	defer release()

	w := NewWriter(p)
	w.pruneInterval = time.Millisecond
	w.batchInterval = time.Hour
	w.Start()
	p.block.Store(true)
	select {
	case <-p.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("周期性 Prune 未进入阻塞门")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	start := time.Now()
	w.Stop(ctx)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Stop 耗时 = %v, want 有界放行（<2s）", elapsed)
	}
	if got := p.closeCount(); got != 0 {
		t.Errorf("Prune 仍被阻塞时 Close() = %d, want 0（跳过关闭以免并发使用插件）", got)
	}

	release()
	select {
	case <-w.pruneDone:
	case <-time.After(3 * time.Second):
		t.Fatal("释放阻塞门后清理循环仍未退出")
	}
}
