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

// 管理助手运行期事件桥：统一事件类型/载荷契约、持久化到 assistant_run_events 并按 run 递增
// seq，同时向进程内 SSE 订阅者实时广播。
//
// 持久化格式：assistant_run_events.payload 存完整 Event JSON（含 id/run_id/type/payload），
// 重放时以该行的 seq/run_id 作为权威 ID/RunID；SSE 的 id 字段等于持久化 seq。`secret_once`
// 为一次性明文事件：绝不落库，仅投递给发布时在线的订阅者，ID 恒为 0（SSE 不输出 id 字段）。

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
)

// 运行期 UI 事件类型（SSE 的 event 字段与持久化 Event.Type 共用同一组取值）。
const (
	// EventTypeMessageDelta 模型增量文本。
	EventTypeMessageDelta = "message_delta"
	// EventTypeToolCall 模型发起的工具调用。
	EventTypeToolCall = "tool_call"
	// EventTypeToolResult 工具执行结果。
	EventTypeToolResult = "tool_result"
	// EventTypeApprovalRequired 需要管理员/审查器决策的审批卡片。
	EventTypeApprovalRequired = "approval_required"
	// EventTypeApprovalResolved 审批已决策/已执行。
	EventTypeApprovalResolved = "approval_resolved"
	// EventTypeFileReady 文件导出就绪（模型不读取正文）。
	EventTypeFileReady = "file_ready"
	// EventTypeSecretOnce 一次性明文（仅在线订阅者可见，不落库）。
	EventTypeSecretOnce = "secret_once"
	// EventTypeError 运行失败/稳定错误码。
	EventTypeError = "error"
	// EventTypeDone 运行结束，SSE 写完本事件后关闭连接。
	EventTypeDone = "done"
)

// Event 是一条运行期 UI 事件。ID 为持久化 seq（secret_once 等临时事件为 0）。
type Event struct {
	ID      int64           `json:"id"`
	RunID   string          `json:"run_id,omitempty"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// FileReady 是 file_ready 事件的载荷：指向既有导出接口的受限下载信息。
type FileReady struct {
	Operation    string `json:"operation"`
	Method       string `json:"method"`
	Path         string `json:"path"`
	Query        string `json:"query,omitempty"`
	ToolCallID   string `json:"tool_call_id,omitempty"`
	FilenameHint string `json:"filename_hint,omitempty"`
}

// SecretOnce 是 secret_once 事件的载荷：明文只经内存 SSE 交付，绝不落库/进模型上下文。
type SecretOnce struct {
	Values     map[string]string `json:"values"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
}

// EventSink 是事件发布入口；Task 9（执行器）等消费方只依赖该接口。
type EventSink interface {
	Publish(ctx context.Context, runID string, ev Event)
}

// IsEphemeralEventType 判断事件类型是否为仅在线投递、不持久化的一次性事件。
func IsEphemeralEventType(eventType string) bool {
	return eventType == EventTypeSecretOnce
}

// isKnownBrokerEventType 校验事件类型是否属于白名单常量；未知类型在 Publish 时丢弃并告警，
// 避免任意字符串进入持久化日志/SSE。
func isKnownBrokerEventType(eventType string) bool {
	switch eventType {
	case EventTypeMessageDelta, EventTypeToolCall, EventTypeToolResult,
		EventTypeApprovalRequired, EventTypeApprovalResolved, EventTypeFileReady,
		EventTypeSecretOnce, EventTypeError, EventTypeDone:
		return true
	default:
		return false
	}
}

// BrokerOption 配置 Broker 的可选行为。
type BrokerOption func(*Broker)

// WithBrokerSubscriberBuffer 设置每个订阅者输出通道的缓冲大小（默认 16）。
func WithBrokerSubscriberBuffer(size int) BrokerOption {
	if size < 0 {
		size = 0
	}
	return func(b *Broker) {
		b.subBuffer = size
	}
}

// WithBrokerSubscriberQueueLimit 设置慢消费者待投递队列上限（默认 256）。
// 队列超限时注销该订阅者（不阻塞发布）；SSE 客户端以最后收到的 id 重连即可重放。
func WithBrokerSubscriberQueueLimit(limit int) BrokerOption {
	if limit <= 0 {
		limit = 1
	}
	return func(b *Broker) {
		b.queueLimit = limit
	}
}

const (
	defaultBrokerSubscriberBuffer     = 16
	defaultBrokerSubscriberQueueLimit = 256
)

// Broker 实现 EventSink：持久化非临时事件、分配每 run 递增 seq，并向进程内订阅者广播。
// 一个 run 只应有一个持有实例发布事件（由运行租约保证）；跨实例重启后从数据库最大 seq 续号。
type Broker struct {
	store      *model.Store
	sanitizer  *Sanitizer
	subBuffer  int
	queueLimit int

	mu   sync.Mutex
	runs map[string]*brokerRun
}

// brokerRun 是单个 run 的进程内发布状态。
type brokerRun struct {
	runID   string
	mu      sync.Mutex
	loaded  bool
	nextSeq int64
	subs    map[*brokerSubscriber]struct{}
}

// brokerSubscriber 持有待投递队列；pump goroutine 负责按序写入输出通道，
// 避免慢消费者阻塞发布、重放或订阅锁。
type brokerSubscriber struct {
	out  chan Event
	wake chan struct{}
	done chan struct{}

	queue      []Event
	queueLimit int
	closed     bool
	cancelled  sync.Once
}

// NewBroker 构造事件 Broker；store 为 nil 时仅做进程内广播（不持久化/不重放）。
func NewBroker(store *model.Store, opts ...BrokerOption) *Broker {
	b := &Broker{
		store:      store,
		sanitizer:  NewSanitizer(),
		subBuffer:  defaultBrokerSubscriberBuffer,
		queueLimit: defaultBrokerSubscriberQueueLimit,
		runs:       make(map[string]*brokerRun),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}
	if b.subBuffer < 0 {
		b.subBuffer = 0
	}
	if b.queueLimit <= 0 {
		b.queueLimit = defaultBrokerSubscriberQueueLimit
	}
	return b
}

// Publish 发布一条事件：临时事件（secret_once）仅广播给当前在线订阅者且不落库；
// 其他事件先脱敏载荷，再按 run 分配递增 seq 写入 assistant_run_events，随后广播。
// 持久化失败时不阻塞调用方：该事件以 ID=0 仅广播（不进入可重放日志）。
func (b *Broker) Publish(ctx context.Context, runID string, ev Event) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return
	}
	if !isKnownBrokerEventType(ev.Type) {
		logger.WarnContext(ctx, "assistant run event dropped: unknown event type", "run_id", runID, "event_type", ev.Type)
		return
	}
	ev.RunID = runID
	if IsEphemeralEventType(ev.Type) {
		ev.Payload = b.preparePayload(ev.Payload, true)
		ev.ID = 0
		run := b.getRun(runID)
		run.mu.Lock()
		b.notifyLocked(run, ev)
		run.mu.Unlock()
		return
	}
	ev.Payload = b.preparePayload(ev.Payload, false)
	run := b.getRun(runID)
	run.mu.Lock()
	defer run.mu.Unlock()
	if b.store == nil {
		ev.ID = 0
		b.notifyLocked(run, ev)
		return
	}
	if !run.loaded {
		rows, err := b.store.ListAssistantRunEvents(ctx, runID, 0)
		if err != nil {
			logger.WarnContext(ctx, "assistant run event persistence failed: load sequence", "run_id", runID, "event_type", ev.Type, "error", err)
			ev.ID = 0
			b.notifyLocked(run, ev)
			return
		}
		for _, row := range rows {
			if row.Seq > run.nextSeq {
				run.nextSeq = row.Seq
			}
		}
		run.loaded = true
	}
	retried := false
	for attempt := 0; attempt < 4; attempt++ {
		seq := run.nextSeq + 1
		ev.ID = seq
		raw, err := json.Marshal(ev)
		if err != nil {
			logger.WarnContext(ctx, "assistant run event persistence failed: marshal", "run_id", runID, "seq", seq, "event_type", ev.Type, "error", err)
			break
		}
		err = b.store.AppendAssistantRunEvent(ctx, runID, seq, raw)
		if err == nil {
			run.nextSeq = seq
			b.notifyLocked(run, ev)
			return
		}
		if !model.IsDuplicated(err) {
			if !retried {
				retried = true
				logger.WarnContext(ctx, "assistant run event persistence failed: append, retrying once", "run_id", runID, "seq", seq, "event_type", ev.Type, "error", err)
				continue
			}
			logger.WarnContext(ctx, "assistant run event persistence failed: append", "run_id", runID, "seq", seq, "event_type", ev.Type, "error", err)
			break
		}
		// 其他实例已占用该 seq：重载数据库最大 seq 后重试。
		rows, lerr := b.store.ListAssistantRunEvents(ctx, runID, 0)
		if lerr != nil {
			logger.WarnContext(ctx, "assistant run event persistence failed: reload seq", "run_id", runID, "seq", seq, "event_type", ev.Type, "error", lerr)
			break
		}
		maxSeq := run.nextSeq
		for _, row := range rows {
			if row.Seq > maxSeq {
				maxSeq = row.Seq
			}
		}
		run.nextSeq = maxSeq
	}
	ev.ID = 0
	b.notifyLocked(run, ev)
}

// HasSubscribers 报告指定 run 当前是否有在线订阅者（供执行器判断一次性明文能否送达）。
func (b *Broker) HasSubscribers(runID string) bool {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return false
	}
	b.mu.Lock()
	run := b.runs[runID]
	b.mu.Unlock()
	if run == nil {
		return false
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	return len(run.subs) > 0
}

// Subscribe 订阅指定 run：先回放已持久化 seq > afterSeq 的事件，再连续投递后续 live 事件
// （无缺口、无重复）。返回的 cancel 幂等，调用后注销订阅并关闭输出通道。
func (b *Broker) Subscribe(ctx context.Context, runID string, afterSeq int64) (<-chan Event, func()) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		ch := make(chan Event)
		close(ch)
		return ch, func() {}
	}
	if afterSeq < 0 {
		afterSeq = 0
	}
	run := b.getRun(runID)
	sub := &brokerSubscriber{
		out:        make(chan Event, b.subBuffer),
		wake:       make(chan struct{}, 1),
		done:       make(chan struct{}),
		queueLimit: b.queueLimit,
	}
	run.mu.Lock()
	// 持有 run 锁完成回放读取与订阅注册，保证回放与 live 的先后顺序不交错。
	if b.store != nil {
		rows, err := b.store.ListAssistantRunEvents(ctx, runID, 0)
		if err == nil {
			maxSeq := run.nextSeq
			for _, row := range rows {
				if row.Seq > maxSeq {
					maxSeq = row.Seq
				}
				if row.Seq <= afterSeq {
					continue
				}
				ev, derr := decodeRunEvent(row)
				if derr != nil {
					continue
				}
				sub.queue = append(sub.queue, ev)
			}
			run.nextSeq = maxSeq
			run.loaded = true
		}
	} else {
		run.loaded = true
	}
	// 回放事件不算慢消费：在回放基线之上再允许 queueLimit 条待消费 live 事件。
	if needed := len(sub.queue) + b.queueLimit; needed > sub.queueLimit {
		sub.queueLimit = needed
	}
	run.subs[sub] = struct{}{}
	run.mu.Unlock()
	go sub.pump(run)
	cancel := func() {
		sub.cancelled.Do(func() {
			b.removeSubscriber(run, sub)
		})
	}
	return sub.out, cancel
}

// Replay 读取指定 run 在 afterSeq 之后已持久化的事件（seq 升序），供 SSE 重连与调试使用。
func (b *Broker) Replay(ctx context.Context, runID string, afterSeq int64) ([]Event, error) {
	events := make([]Event, 0)
	if b.store == nil {
		return events, nil
	}
	if afterSeq < 0 {
		afterSeq = 0
	}
	rows, err := b.store.ListAssistantRunEvents(ctx, runID, afterSeq)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		ev, err := decodeRunEvent(row)
		if err != nil {
			return nil, fmt.Errorf("replay assistant run %s event seq %d: %w", runID, row.Seq, err)
		}
		events = append(events, ev)
	}
	return events, nil
}

// getRun 取得或创建 run 的进程内状态。
func (b *Broker) getRun(runID string) *brokerRun {
	b.mu.Lock()
	defer b.mu.Unlock()
	if run := b.runs[runID]; run != nil {
		return run
	}
	run := &brokerRun{runID: runID, subs: make(map[*brokerSubscriber]struct{})}
	b.runs[runID] = run
	return run
}

// removeSubscriber 从 run 注销订阅者并关闭其 pump。
func (b *Broker) removeSubscriber(run *brokerRun, sub *brokerSubscriber) {
	run.mu.Lock()
	defer run.mu.Unlock()
	detachSubscriberLocked(run, sub)
}

// detachSubscriberLocked 在持有 run.mu 时注销订阅者并关闭其 pump（幂等）。
func detachSubscriberLocked(run *brokerRun, sub *brokerSubscriber) bool {
	if _, ok := run.subs[sub]; !ok {
		return false
	}
	delete(run.subs, sub)
	sub.closed = true
	close(sub.done)
	return true
}

// notifyLocked 在持有 run.mu 时把事件追加到所有在线的订阅者队列（不阻塞）。
func (b *Broker) notifyLocked(run *brokerRun, ev Event) {
	for sub := range run.subs {
		if sub.closed {
			continue
		}
		if len(sub.queue) >= sub.queueLimit {
			// 慢消费者：注销该订阅者，SSE 客户端可用最后收到的 id 重连重放。
			if detachSubscriberLocked(run, sub) {
				logger.Warn("assistant run subscriber detached: queue full", "run_id", run.runID, "event_type", ev.Type, "queue_limit", sub.queueLimit)
			}
			continue
		}
		sub.queue = append(sub.queue, ev)
		select {
		case sub.wake <- struct{}{}:
		default:
		}
	}
}

// pump 按队列顺序向输出通道投递事件，直到订阅被取消。
func (s *brokerSubscriber) pump(run *brokerRun) {
	defer close(s.out)
	for {
		run.mu.Lock()
		if len(s.queue) > 0 {
			ev := s.queue[0]
			s.queue = s.queue[1:]
			run.mu.Unlock()
			select {
			case s.out <- ev:
			case <-s.done:
				return
			}
			continue
		}
		closed := s.closed
		run.mu.Unlock()
		if closed {
			return
		}
		select {
		case <-s.wake:
		case <-s.done:
			return
		}
	}
}

// preparePayload 规范化并脱敏事件载荷：临时事件保留明文但保证为合法 JSON；
// 持久化事件经唯一脱敏器处理，非法 JSON 降级为脱敏后的 JSON 字符串。
func (b *Broker) preparePayload(raw json.RawMessage, ephemeral bool) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("{}")
	}
	if ephemeral {
		if json.Valid(raw) {
			return cloneRawMessage(raw)
		}
		out, _ := json.Marshal(b.sanitizer.SanitizeText(string(raw)))
		return out
	}
	sanitized, err := b.sanitizer.SanitizeJSON(raw)
	if err != nil {
		out, _ := json.Marshal(b.sanitizer.SanitizeText(string(raw)))
		return out
	}
	return json.RawMessage(sanitized)
}

// decodeRunEvent 从持久化行还原 Event：seq/run_id 以数据库列为准。
func decodeRunEvent(row model.AssistantRunEvent) (Event, error) {
	var ev Event
	if err := json.Unmarshal([]byte(row.Payload), &ev); err != nil {
		return Event{}, err
	}
	if strings.TrimSpace(ev.Type) == "" {
		return Event{}, fmt.Errorf("run event has empty type")
	}
	ev.ID = row.Seq
	ev.RunID = row.RunID
	if len(ev.Payload) == 0 {
		ev.Payload = json.RawMessage("{}")
	}
	return ev, nil
}

// cloneRawMessage 复制原始 JSON，避免与调用方共享底层数组。
func cloneRawMessage(raw json.RawMessage) json.RawMessage {
	out := make(json.RawMessage, len(raw))
	copy(out, raw)
	return out
}
