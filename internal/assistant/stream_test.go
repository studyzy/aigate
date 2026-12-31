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

package assistant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// streamTestStore 创建隔离的临时 SQLite Store（已 AutoMigrate，测试结束关闭）。
func streamTestStore(t *testing.T) *model.Store {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "assistant.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("打开临时 Store 失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func streamTestJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化 JSON 失败: %v", err)
	}
	return raw
}

func streamTestReadEvent(t *testing.T, ch <-chan Event, timeout time.Duration) Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatalf("订阅通道意外关闭")
		}
		return ev
	case <-time.After(timeout):
		t.Fatalf("等待订阅事件超时")
		return Event{}
	}
}

func streamTestWaitSubscribers(t *testing.T, b *Broker, runID string, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		run := b.runs[runID]
		b.mu.Unlock()
		n := 0
		if run != nil {
			run.mu.Lock()
			n = len(run.subs)
			run.mu.Unlock()
		}
		if n == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("等待订阅者数量变为 %d 超时", want)
}

func streamTestWaitClosed(t *testing.T, ch <-chan Event) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatalf("订阅通道未关闭")
		}
	}
}

func TestBrokerPublishPersistsAndReplays(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker := NewBroker(store)
	const runID = "run-replay"

	broker.Publish(ctx, runID, Event{
		Type:    EventTypeMessageDelta,
		Payload: streamTestJSON(t, map[string]string{"delta": "hello gk-1234567890abcdef"}),
	})
	wantFile := FileReady{Operation: "list_users", Method: "GET", Path: "/admin/users", Query: "format=csv", FilenameHint: "users.csv"}
	broker.Publish(ctx, runID, Event{Type: EventTypeFileReady, Payload: streamTestJSON(t, wantFile)})

	events, err := broker.Replay(ctx, runID, 0)
	if err != nil {
		t.Fatalf("Replay 失败: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("Replay 应返回 2 条事件，实际 %d", len(events))
	}
	if events[0].ID != 1 || events[0].RunID != runID || events[0].Type != EventTypeMessageDelta {
		t.Fatalf("第一条事件字段不正确: %+v", events[0])
	}
	if strings.Contains(string(events[0].Payload), "gk-1234567890abcdef") || !strings.Contains(string(events[0].Payload), "[REDACTED]") {
		t.Fatalf("Replay 事件未脱敏: %s", events[0].Payload)
	}
	if events[1].ID != 2 || events[1].Type != EventTypeFileReady {
		t.Fatalf("第二条事件字段不正确: %+v", events[1])
	}
	var gotFile FileReady
	if err := json.Unmarshal(events[1].Payload, &gotFile); err != nil {
		t.Fatalf("file_ready payload 解析失败: %v", err)
	}
	if gotFile != wantFile {
		t.Fatalf("file_ready payload 不一致: %+v", gotFile)
	}
	if !strings.Contains(string(events[1].Payload), `"query":"format=csv"`) || strings.Contains(string(events[1].Payload), "raw_query") {
		t.Fatalf("file_ready 字段名应为 query: %s", events[1].Payload)
	}

	after, err := broker.Replay(ctx, runID, 1)
	if err != nil || len(after) != 1 || after[0].ID != 2 {
		t.Fatalf("Replay(after=1) 不正确: %+v, %v", after, err)
	}
	empty, err := broker.Replay(ctx, runID, 2)
	if err != nil || len(empty) != 0 || empty == nil {
		t.Fatalf("Replay(after=2) 应返回空非 nil 切片: %v, %v", empty, err)
	}

	rows, err := store.ListAssistantRunEvents(ctx, runID, 0)
	if err != nil {
		t.Fatalf("读取运行事件失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("运行事件表应有 2 行，实际 %d", len(rows))
	}
	if !strings.Contains(rows[0].Payload, EventTypeMessageDelta) || strings.Contains(rows[0].Payload, "gk-1234567890abcdef") {
		t.Fatalf("持久化事件格式或脱敏不正确: %s", rows[0].Payload)
	}
	if !strings.Contains(rows[1].Payload, EventTypeFileReady) {
		t.Fatalf("持久化 file_ready 事件缺少类型: %s", rows[1].Payload)
	}
}

func TestBrokerSubscribeReplaysAndStreamsLive(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker := NewBroker(store)
	const runID = "run-sub"
	delta := func(text string) Event {
		return Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]string{"delta": text})}
	}

	ch, cancel := broker.Subscribe(ctx, runID, 0)
	broker.Publish(ctx, runID, delta("a"))
	broker.Publish(ctx, runID, delta("b"))
	first := streamTestReadEvent(t, ch, time.Second)
	second := streamTestReadEvent(t, ch, time.Second)
	if first.ID != 1 || second.ID != 2 {
		t.Fatalf("发布前订阅未按序收到事件: %+v, %+v", first, second)
	}

	replayCh, cancelReplay := broker.Subscribe(ctx, runID, 0)
	r1 := streamTestReadEvent(t, replayCh, time.Second)
	r2 := streamTestReadEvent(t, replayCh, time.Second)
	if r1.ID != 1 || r2.ID != 2 {
		t.Fatalf("发布后订阅未回放事件: %+v, %+v", r1, r2)
	}
	afterCh, cancelAfter := broker.Subscribe(ctx, runID, 1)
	afterEv := streamTestReadEvent(t, afterCh, time.Second)
	if afterEv.ID != 2 {
		t.Fatalf("afterSeq=1 订阅未过滤已读事件: %+v", afterEv)
	}
	after2Ch, cancelAfter2 := broker.Subscribe(ctx, runID, 2)
	defer cancelAfter2()

	broker.Publish(ctx, runID, delta("c"))
	for name, c := range map[string]<-chan Event{"live": ch, "replay": replayCh, "after": afterCh, "after2": after2Ch} {
		ev := streamTestReadEvent(t, c, time.Second)
		if ev.ID != 3 {
			t.Fatalf("%s 订阅未收到 live 事件: %+v", name, ev)
		}
	}

	cancel()
	cancelReplay()
	cancelAfter()
	streamTestWaitClosed(t, ch)
	cancel()
}

func TestBrokerSecretOnceNotPersisted(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker := NewBroker(store)
	const runID = "run-secret"
	ch, cancel := broker.Subscribe(ctx, runID, 0)
	defer cancel()
	if !broker.HasSubscribers(runID) {
		t.Fatal("在线订阅后 HasSubscribers 应为 true")
	}

	secretPayload := streamTestJSON(t, SecretOnce{Values: map[string]string{"api_key": "super-secret-value"}})
	broker.Publish(ctx, runID, Event{Type: EventTypeSecretOnce, Payload: secretPayload})
	ev := streamTestReadEvent(t, ch, time.Second)
	if ev.Type != EventTypeSecretOnce || ev.ID != 0 {
		t.Fatalf("secret_once 事件字段不正确: %+v", ev)
	}
	if !strings.Contains(string(ev.Payload), "super-secret-value") || strings.Contains(string(ev.Payload), "[REDACTED]") {
		t.Fatalf("secret_once 明文不应被脱敏或丢失: %s", ev.Payload)
	}
	rows, err := store.ListAssistantRunEvents(ctx, runID, 0)
	if err != nil || len(rows) != 0 {
		t.Fatalf("secret_once 不应持久化: rows=%v err=%v", rows, err)
	}
	cancel()
	if broker.HasSubscribers(runID) {
		t.Fatal("取消订阅后 HasSubscribers 应为 false")
	}
	broker.Publish(ctx, runID, Event{Type: EventTypeSecretOnce, Payload: secretPayload})
	rows, err = store.ListAssistantRunEvents(ctx, runID, 0)
	if err != nil || len(rows) != 0 {
		t.Fatalf("无订阅者时 secret_once 也不应持久化: rows=%v err=%v", rows, err)
	}

	doneCh, cancelDone := broker.Subscribe(ctx, runID, 0)
	defer cancelDone()
	broker.Publish(ctx, runID, Event{Type: EventTypeDone, Payload: nil})
	done := streamTestReadEvent(t, doneCh, time.Second)
	if done.ID != 1 || done.Type != EventTypeDone {
		t.Fatalf("secret_once 不应占用持久化序号: %+v", done)
	}
	replay, err := broker.Replay(ctx, runID, 0)
	if err != nil || len(replay) != 1 || replay[0].Type != EventTypeDone {
		t.Fatalf("Replay 不应包含 secret_once: %+v, %v", replay, err)
	}
}

func TestBrokerSubscribeConcurrentWithPublish(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker := NewBroker(store)
	const runID = "run-concurrent"
	const total = 40

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < total; i++ {
			broker.Publish(ctx, runID, Event{
				Type:    EventTypeMessageDelta,
				Payload: streamTestJSON(t, map[string]int{"i": i}),
			})
		}
	}()
	close(start)
	time.Sleep(2 * time.Millisecond)
	ch, cancel := broker.Subscribe(ctx, runID, 0)
	defer cancel()

	prev := int64(0)
	seen := make(map[int64]bool)
	for i := 0; i < total; i++ {
		ev := streamTestReadEvent(t, ch, 5*time.Second)
		if ev.ID < 1 || ev.ID > total {
			t.Fatalf("并发订阅收到非法事件序号: %+v", ev)
		}
		if ev.ID <= prev || seen[ev.ID] {
			t.Fatalf("并发订阅事件乱序或重复: prev=%d ev=%+v", prev, ev)
		}
		prev = ev.ID
		seen[ev.ID] = true
	}
	wg.Wait()
	if len(seen) != total {
		t.Fatalf("并发订阅事件不完整: %d/%d", len(seen), total)
	}
}

func TestBrokerSequenceContinuesAcrossBrokerRestart(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker1 := NewBroker(store)
	const runID = "run-restart"
	broker1.Publish(ctx, runID, Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]string{"delta": "one"})})
	broker1.Publish(ctx, runID, Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]string{"delta": "two"})})

	broker2 := NewBroker(store)
	broker2.Publish(ctx, runID, Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]string{"delta": "three"})})
	events, err := broker2.Replay(ctx, runID, 0)
	if err != nil || len(events) != 3 {
		t.Fatalf("重启后事件数量不正确: %+v, %v", events, err)
	}
	if events[2].ID != 3 {
		t.Fatalf("新 Broker 未沿用已持久化序号: %+v", events[2])
	}
	ch, cancel := broker2.Subscribe(ctx, runID, 2)
	defer cancel()
	ev := streamTestReadEvent(t, ch, time.Second)
	if ev.ID != 3 {
		t.Fatalf("重启后订阅回放不正确: %+v", ev)
	}
}

type streamTestFrame struct {
	id      string
	event   string
	data    string
	comment string
}

func streamTestReadFrame(r *bufio.Reader) (streamTestFrame, error) {
	var f streamTestFrame
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return f, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if f.id != "" || f.event != "" || f.data != "" || f.comment != "" {
				return f, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			f.comment = strings.TrimSpace(strings.TrimPrefix(line, ":"))
			continue
		}
		switch {
		case strings.HasPrefix(line, "id:"):
			f.id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		case strings.HasPrefix(line, "event:"):
			f.event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			f.data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
}

func TestSSEStreamHeadersReplayHeartbeatAndDone(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker := NewBroker(store)
	const runID = "run-sse-main"
	broker.Publish(ctx, runID, Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]string{"delta": "hello"})})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = ServeEventStream(r.Context(), w, r, broker, runID, StreamOptions{Heartbeat: 10 * time.Millisecond})
	}))
	defer srv.Close()

	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+"/stream", nil)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE 请求失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE 状态码应为 200，实际 %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type 不正确: %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache, no-store" {
		t.Fatalf("Cache-Control 不正确: %q", got)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering 不正确: %q", got)
	}

	reader := bufio.NewReader(resp.Body)
	gotDelta, gotHeartbeat := false, false
	for !gotDelta || !gotHeartbeat {
		frame, err := streamTestReadFrame(reader)
		if err != nil {
			t.Fatalf("读取 SSE 帧失败: %v", err)
		}
		if frame.comment != "" {
			if frame.comment != "keepalive" {
				t.Fatalf("心跳注释不正确: %q", frame.comment)
			}
			gotHeartbeat = true
			continue
		}
		if frame.event == EventTypeMessageDelta {
			gotDelta = true
			if frame.id != "1" {
				t.Fatalf("message_delta SSE id 应为 1，实际 %q", frame.id)
			}
			var ev Event
			if err := json.Unmarshal([]byte(frame.data), &ev); err != nil {
				t.Fatalf("SSE data 解析失败: %v", err)
			}
			if ev.ID != 1 || ev.RunID != runID || ev.Type != EventTypeMessageDelta || !strings.Contains(string(ev.Payload), "hello") {
				t.Fatalf("SSE data 事件不正确: %+v", ev)
			}
		}
	}

	broker.Publish(ctx, runID, Event{Type: EventTypeDone, Payload: streamTestJSON(t, map[string]string{"reason": "finished"})})
	for {
		frame, err := streamTestReadFrame(reader)
		if err != nil {
			t.Fatalf("等待 done 帧失败: %v", err)
		}
		if frame.comment != "" {
			continue
		}
		if frame.event == EventTypeDone {
			if frame.id != "2" {
				t.Fatalf("done SSE id 应为 2，实际 %q", frame.id)
			}
			var ev Event
			if err := json.Unmarshal([]byte(frame.data), &ev); err != nil {
				t.Fatalf("done data 解析失败: %v", err)
			}
			if ev.ID != 2 || ev.Type != EventTypeDone {
				t.Fatalf("done 事件不正确: %+v", ev)
			}
			break
		}
	}
	if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("done 后连接应关闭，实际 err=%v", err)
	}
}

func TestSSEReplayFromLastEventIDAndAfterQuery(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		query     string
		lastID    string
		afterSeq  int64
		wantTypes []string
	}{
		{name: "last-event-id", lastID: "1", wantTypes: []string{EventTypeMessageDelta, EventTypeDone}},
		{name: "after-query-overrides-header", query: "?after=2", lastID: "0", wantTypes: []string{EventTypeDone}},
		{name: "stream-options-default", afterSeq: 1, wantTypes: []string{EventTypeMessageDelta, EventTypeDone}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := streamTestStore(t)
			broker := NewBroker(store)
			runID := "run-replay-" + tc.name
			broker.Publish(ctx, runID, Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]string{"delta": "one"})})
			broker.Publish(ctx, runID, Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]string{"delta": "two"})})
			broker.Publish(ctx, runID, Event{Type: EventTypeDone, Payload: streamTestJSON(t, map[string]string{"reason": "finished"})})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = ServeEventStream(r.Context(), w, r, broker, runID, StreamOptions{AfterSeq: tc.afterSeq, Heartbeat: time.Hour})
			}))
			defer srv.Close()

			reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+"/stream"+tc.query, nil)
			if err != nil {
				t.Fatalf("构造请求失败: %v", err)
			}
			if tc.lastID != "" {
				req.Header.Set("Last-Event-ID", tc.lastID)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("SSE 请求失败: %v", err)
			}
			defer resp.Body.Close()
			reader := bufio.NewReader(resp.Body)
			var gotIDs []string
			var gotTypes []string
			for {
				frame, err := streamTestReadFrame(reader)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("读取 SSE 帧失败: %v", err)
				}
				if frame.comment != "" {
					continue
				}
				gotIDs = append(gotIDs, frame.id)
				gotTypes = append(gotTypes, frame.event)
			}
			if len(gotTypes) != len(tc.wantTypes) {
				t.Fatalf("重放事件数量不正确: got %v want %v", gotTypes, tc.wantTypes)
			}
			for i := range gotTypes {
				if gotTypes[i] != tc.wantTypes[i] {
					t.Fatalf("重放事件类型不正确: got %v want %v", gotTypes, tc.wantTypes)
				}
			}
			if tc.name != "after-query-overrides-header" {
				if len(gotIDs) == 2 && (gotIDs[0] != "2" || gotIDs[1] != "3") {
					t.Fatalf("重放事件 id 不正确: %v", gotIDs)
				}
			} else if len(gotIDs) != 1 || gotIDs[0] != "3" {
				t.Fatalf("after 查询参数未覆盖 Last-Event-ID: %v", gotIDs)
			}
		})
	}
}

func TestSSEStreamsEphemeralWithoutID(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker := NewBroker(store)
	const runID = "run-sse-secret"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = ServeEventStream(r.Context(), w, r, broker, runID, StreamOptions{Heartbeat: time.Hour})
	}))
	defer srv.Close()

	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+"/stream", nil)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE 请求失败: %v", err)
	}
	defer resp.Body.Close()
	streamTestWaitSubscribers(t, broker, runID, 1)

	broker.Publish(ctx, runID, Event{
		Type:    EventTypeSecretOnce,
		Payload: streamTestJSON(t, SecretOnce{Values: map[string]string{"api_key": "super-secret-value"}}),
	})
	reader := bufio.NewReader(resp.Body)
	for {
		frame, err := streamTestReadFrame(reader)
		if err != nil {
			t.Fatalf("读取 secret_once 帧失败: %v", err)
		}
		if frame.comment != "" {
			continue
		}
		if frame.event != EventTypeSecretOnce {
			t.Fatalf("收到非预期事件: %+v", frame)
		}
		if frame.id != "" {
			t.Fatalf("secret_once 不应带 SSE id: %q", frame.id)
		}
		var ev Event
		if err := json.Unmarshal([]byte(frame.data), &ev); err != nil {
			t.Fatalf("secret_once data 解析失败: %v", err)
		}
		if ev.ID != 0 || ev.Type != EventTypeSecretOnce || !strings.Contains(string(ev.Payload), "super-secret-value") {
			t.Fatalf("secret_once 事件不正确: %+v", ev)
		}
		break
	}

	broker.Publish(ctx, runID, Event{Type: EventTypeDone, Payload: nil})
	for {
		frame, err := streamTestReadFrame(reader)
		if err != nil {
			t.Fatalf("等待 done 帧失败: %v", err)
		}
		if frame.comment != "" {
			continue
		}
		if frame.event != EventTypeDone {
			t.Fatalf("收到非预期事件: %+v", frame)
		}
		if frame.id != "1" {
			t.Fatalf("done 在 secret_once 之后应使用首个持久化序号 1，实际 %q", frame.id)
		}
		break
	}
	if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("done 后连接应关闭，实际 err=%v", err)
	}
}

type streamFailWriter struct {
	header http.Header
	status int
}

func (w *streamFailWriter) Header() http.Header       { return w.header }
func (w *streamFailWriter) WriteHeader(code int)      { w.status = code }
func (w *streamFailWriter) Write([]byte) (int, error) { return 0, errors.New("sse write failed") }
func (w *streamFailWriter) Flush()                    {}

type streamNoFlusherWriter struct {
	header http.Header
}

func (w *streamNoFlusherWriter) Header() http.Header         { return w.header }
func (w *streamNoFlusherWriter) WriteHeader(int)             {}
func (w *streamNoFlusherWriter) Write(p []byte) (int, error) { return len(p), nil }

func TestSSEWriteFailureDetachesOnly(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker := NewBroker(store)
	const adminID = uint(51)
	const sessionID = "sess-write-fail"
	const runID = "run-write-fail"
	if _, err := store.CreateAssistantSession(ctx, adminID, "fail", model.AssistantModeAutoReview, sessionID); err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}
	if _, err := store.ClaimAssistantRun(ctx, sessionID, adminID, runID, model.AssistantModeAutoReview, "inst", time.Now().UTC()); err != nil {
		t.Fatalf("抢占运行失败: %v", err)
	}
	writer := &streamFailWriter{header: make(http.Header)}
	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeEventStream(ctx, writer, req, broker, runID, StreamOptions{Heartbeat: time.Hour})
	}()
	streamTestWaitSubscribers(t, broker, runID, 1)
	broker.Publish(ctx, runID, Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]string{"delta": "x"})})
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatalf("写失败应返回错误")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("等待 ServeEventStream 返回超时")
	}
	if got := streamTestSubscriberCount(broker, runID); got != 0 {
		t.Fatalf("写失败后应注销订阅者，实际剩余 %d", got)
	}
	active, err := store.GetActiveAssistantRun(ctx, adminID, sessionID)
	if err != nil || active.ID != runID {
		t.Fatalf("SSE 写失败不应取消运行: %+v, %v", active, err)
	}
	cancelRequested, err := store.GetAssistantRunCancelRequested(ctx, runID)
	if err != nil || cancelRequested {
		t.Fatalf("SSE 写失败不应写 cancel_requested: %v, %v", cancelRequested, err)
	}
}

func TestSSERequiresFlusher(t *testing.T) {
	writer := &streamNoFlusherWriter{header: make(http.Header)}
	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	broker := NewBroker(nil)
	err := ServeEventStream(context.Background(), writer, req, broker, "run-no-flusher", StreamOptions{})
	if err == nil {
		t.Fatalf("无 http.Flusher 的 ResponseWriter 应返回错误")
	}
	if got := streamTestSubscriberCount(broker, "run-no-flusher"); got != 0 {
		t.Fatalf("无 Flusher 时不应注册订阅者，实际 %d", got)
	}
}

func TestSSEContextCancelReturnsNilAndDetaches(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	broker := NewBroker(nil)
	const runID = "run-sse-cancel"
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeEventStream(ctx, rec, req, broker, runID, StreamOptions{Heartbeat: time.Hour})
	}()
	streamTestWaitSubscribers(t, broker, runID, 1)
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("上下文取消应静默返回 nil，实际 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("等待 ServeEventStream 返回超时")
	}
	if got := streamTestSubscriberCount(broker, runID); got != 0 {
		t.Fatalf("上下文取消后应注销订阅者，实际剩余 %d", got)
	}
}

func TestSSENoActiveRun409(t *testing.T) {
	store := streamTestStore(t)
	broker := NewBroker(store)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := store.GetActiveAssistantRun(r.Context(), 61, "sess-missing"); err != nil {
			http.Error(w, "no active run", http.StatusConflict)
			return
		}
		_ = ServeEventStream(r.Context(), w, r, broker, "run-unused", StreamOptions{})
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("无活跃运行应由 handler 返回 409，实际 %d", resp.StatusCode)
	}
}

func TestBrokerRejectsUnknownEventType(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker := NewBroker(store)
	const runID = "run-unknown-type"
	broker.Publish(ctx, runID, Event{Type: "", Payload: streamTestJSON(t, map[string]string{"x": "1"})})
	broker.Publish(ctx, runID, Event{Type: "not_a_known_type", Payload: streamTestJSON(t, map[string]string{"x": "1"})})
	events, err := broker.Replay(ctx, runID, 0)
	if err != nil || len(events) != 0 {
		t.Fatalf("未知事件类型不应持久化: %+v, %v", events, err)
	}
}

func TestBrokerPersistenceFailureLogsAndDeliversLive(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker := NewBroker(store)
	const runID = "run-persist-fail"
	broker.Publish(ctx, runID, Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]string{"delta": "before"})})
	ch, cancel := broker.Subscribe(ctx, runID, 1)
	defer cancel()

	// 关闭数据库制造写失败；事件仍应直播投递（ID=0）并留下 slog 告警。
	if err := store.Close(); err != nil {
		t.Fatalf("关闭 Store 失败: %v", err)
	}
	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(prevLogger)

	broker.Publish(ctx, runID, Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]string{"delta": "SENTINEL_PAYLOAD"})})
	ev := streamTestReadEvent(t, ch, time.Second)
	if ev.ID != 0 || ev.Type != EventTypeMessageDelta {
		t.Fatalf("持久化失败后应按 ID=0 仅直播投递: %+v", ev)
	}
	if !strings.Contains(string(ev.Payload), "SENTINEL_PAYLOAD") {
		t.Fatalf("直播事件载荷丢失: %s", ev.Payload)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, "assistant run event persistence failed") || !strings.Contains(logs, "run_id="+runID) {
		t.Fatalf("持久化失败应留下 slog 告警: %s", logs)
	}
	if strings.Contains(logs, "SENTINEL_PAYLOAD") {
		t.Fatalf("失败日志不应包含事件载荷: %s", logs)
	}
}

func TestBrokerSlowConsumerDetached(t *testing.T) {
	ctx := context.Background()
	store := streamTestStore(t)
	broker := NewBroker(store, WithBrokerSubscriberBuffer(0), WithBrokerSubscriberQueueLimit(2))
	const runID = "run-slow-consumer"
	ch, cancel := broker.Subscribe(ctx, runID, 0)
	defer cancel()
	for i := 0; i < 4; i++ {
		broker.Publish(ctx, runID, Event{Type: EventTypeMessageDelta, Payload: streamTestJSON(t, map[string]int{"i": i})})
	}
	streamTestWaitSubscribers(t, broker, runID, 0)
	streamTestWaitClosed(t, ch)
}

func streamTestSubscriberCount(b *Broker, runID string) int {
	b.mu.Lock()
	run := b.runs[runID]
	b.mu.Unlock()
	if run == nil {
		return 0
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	return len(run.subs)
}
