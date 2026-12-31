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

package callback_test

import (
	"sync"
	"testing"

	"github.com/tencentcloud/aigate/internal/callback"
)

// fanoutSink 只记录收到的事件，供 Fanout 测试断言。
type fanoutSink struct {
	mu     sync.Mutex
	events []callback.Event
}

func (s *fanoutSink) Submit(e callback.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

func (s *fanoutSink) snapshot() []callback.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]callback.Event(nil), s.events...)
}

// panicFanoutSink 在 Submit 时 panic，用于验证 Fanout 的 panic 隔离。
type panicFanoutSink struct {
	calls int
}

func (s *panicFanoutSink) Submit(callback.Event) {
	s.calls++
	panic("sink panic")
}

// TestFanoutDeliversToAllSinks：同一 Event 依次转发给所有 Sink。
func TestFanoutDeliversToAllSinks(t *testing.T) {
	first := &fanoutSink{}
	second := &fanoutSink{}
	fanout := callback.NewFanout(first, second)
	want := callback.Event{ID: "trace-1", Path: "/v1/chat/completions", SessionID: "s-1"}
	fanout.Submit(want)

	for i, sink := range []*fanoutSink{first, second} {
		events := sink.snapshot()
		if len(events) != 1 {
			t.Fatalf("sink %d received %d events, want 1", i, len(events))
		}
		if events[0].ID != want.ID || events[0].Path != want.Path || events[0].SessionID != want.SessionID {
			t.Errorf("sink %d event = %+v, want %+v", i, events[0], want)
		}
	}
}

// TestFanoutRecoversSinkPanic：单个 Sink panic 不外溢，且不影响后续 Sink 收到事件。
func TestFanoutRecoversSinkPanic(t *testing.T) {
	panicking := &panicFanoutSink{}
	second := &fanoutSink{}
	third := &fanoutSink{}
	fanout := callback.NewFanout(panicking, second, third)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Fanout.Submit leaked panic: %v", r)
		}
	}()
	fanout.Submit(callback.Event{ID: "trace-2"})

	if panicking.calls != 1 {
		t.Errorf("panicking sink calls = %d, want 1", panicking.calls)
	}
	if events := second.snapshot(); len(events) != 1 || events[0].ID != "trace-2" {
		t.Errorf("second sink events = %+v, want one trace-2", events)
	}
	if events := third.snapshot(); len(events) != 1 || events[0].ID != "trace-2" {
		t.Errorf("third sink events = %+v, want one trace-2", events)
	}
}

// TestFanoutEmptyDoesNotPanic：空 Fanout 与含 nil 的 Fanout 提交时不 panic。
func TestFanoutEmptyDoesNotPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("empty Fanout.Submit panicked: %v", r)
		}
	}()
	callback.NewFanout().Submit(callback.Event{ID: "trace-3"})
	callback.NewFanout(nil).Submit(callback.Event{ID: "trace-4"})
}
