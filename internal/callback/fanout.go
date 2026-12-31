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

package callback

// 本文件实现回调事件的扇出出口：把同一条 Event 依次转发给多个 Sink（如观测回调与
// 记忆回流）。各 Sink 自身的 Submit 必须非阻塞；单个 Sink panic 在这里恢复并告警，
// 不影响后续 Sink 与数据面。

import "github.com/tencentcloud/aigate/internal/logger"

// fanout 依次向多个 Sink 转发事件。
type fanout struct {
	sinks []Sink
}

// 编译期断言：fanout 必须实现 Sink。
var _ Sink = (*fanout)(nil)

// NewFanout 创建扇出出口：Submit 按传入顺序依次转发；空列表不 panic（无操作）。
// 返回 Sink 接口，调用方无需感知具体实现；nil Sink 被跳过。
func NewFanout(sinks ...Sink) Sink {
	return &fanout{sinks: append([]Sink(nil), sinks...)}
}

// Submit 依次转发事件；单个 Sink 的 panic 被恢复并记告警，不向调用方外溢。
func (f *fanout) Submit(e Event) {
	for _, sink := range f.sinks {
		if sink == nil {
			continue
		}
		submitRecovered(sink, e)
	}
}

// submitRecovered 调用单个 Sink 的 Submit 并恢复其 panic。
func submitRecovered(sink Sink, e Event) {
	defer func() {
		if r := recover(); r != nil {
			logger.Warn("callback sink panicked while handling event", "panic", r)
		}
	}()
	sink.Submit(e)
}
