//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

// 管理助手 SSE 事件流：把 Event Broker 的重放+实时事件写成 text/event-stream。
//
// 帧格式：`id: <持久化 seq>`（临时事件不输出）、`event: <type>`、`data: <Event JSON>`；
// 心跳为注释行 `: keepalive`。SSE 与运行生命周期解耦：客户端断开或写失败只注销订阅者，
// 绝不取消运行；无活跃运行的 409 判定由 HTTP handler 在调用本函数前完成。

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 默认 SSE 心跳间隔（设计 §6.6）。
const defaultStreamHeartbeat = 15 * time.Second

// StreamOptions 配置 SSE 流行为。
type StreamOptions struct {
	// Heartbeat 心跳注释间隔；<=0 时使用默认 15 秒。
	Heartbeat time.Duration
	// AfterSeq 请求未带 after 查询参数与 Last-Event-ID 时的默认回放起点。
	AfterSeq int64
}

// ServeEventStream 处理 SSE 请求：校验可流式写并设置 SSE 响应头，回放 after 之后的历史
// 事件并持续投递实时事件，每 Heartbeat 发送 `: keepalive` 注释；收到 done 事件写完即关闭。
// 优先级：after 查询参数 > Last-Event-ID 请求头 > opt.AfterSeq。
// 写失败返回错误（仅 detach 订阅，不取消运行）；上下文取消/订阅通道关闭静默返回 nil。
func ServeEventStream(ctx context.Context, w http.ResponseWriter, r *http.Request, broker *Broker, runID string, opt StreamOptions) error {
	if broker == nil {
		return errors.New("assistant event stream: broker is nil")
	}
	if w == nil {
		return errors.New("assistant event stream: response writer is nil")
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return errors.New("assistant event stream: run id is empty")
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return errors.New("assistant event stream: response writer does not support flushing")
	}
	afterSeq, err := resolveStreamAfterSeq(r, opt)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	heartbeat := opt.Heartbeat
	if heartbeat <= 0 {
		heartbeat = defaultStreamHeartbeat
	}

	// 先订阅再写响应头：客户端收到 200 时订阅者已注册，不会漏掉并发发布的事件。
	events, cancel := broker.Subscribe(ctx, runID, afterSeq)
	defer cancel()

	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache, no-store")
	header.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	var requestDone <-chan struct{}
	if r != nil {
		requestDone = r.Context().Done()
	}
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-requestDone:
			return nil
		case <-ticker.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return fmt.Errorf("write assistant SSE heartbeat: %w", err)
			}
			flusher.Flush()
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			if err := writeSSEFrame(w, flusher, ev); err != nil {
				return err
			}
			if ev.Type == EventTypeDone {
				return nil
			}
		}
	}
}

// resolveStreamAfterSeq 解析回放起点：after 查询参数优先，其次 Last-Event-ID，最后 opt.AfterSeq。
func resolveStreamAfterSeq(r *http.Request, opt StreamOptions) (int64, error) {
	if r != nil {
		if raw := strings.TrimSpace(r.URL.Query().Get("after")); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("invalid after query parameter: %w", err)
			}
			return clampAfterSeq(n), nil
		}
		if raw := strings.TrimSpace(r.Header.Get("Last-Event-ID")); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("invalid Last-Event-ID header: %w", err)
			}
			return clampAfterSeq(n), nil
		}
	}
	return clampAfterSeq(opt.AfterSeq), nil
}

// clampAfterSeq 把负数回放起点归零。
func clampAfterSeq(seq int64) int64 {
	if seq < 0 {
		return 0
	}
	return seq
}

// writeSSEFrame 写一帧 SSE：持久化事件输出 id，临时事件（ID<=0）不输出 id。
func writeSSEFrame(w http.ResponseWriter, flusher http.Flusher, ev Event) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal assistant SSE event: %w", err)
	}
	eventType := sanitizeSSEField(ev.Type)
	var frame strings.Builder
	if ev.ID > 0 {
		fmt.Fprintf(&frame, "id: %d\n", ev.ID)
	}
	fmt.Fprintf(&frame, "event: %s\n", eventType)
	fmt.Fprintf(&frame, "data: %s\n\n", raw)
	if _, err := io.WriteString(w, frame.String()); err != nil {
		return fmt.Errorf("write assistant SSE frame: %w", err)
	}
	flusher.Flush()
	return nil
}

// sanitizeSSEField 去掉事件类型中的换行（防 SSE 字段注入），空串回退为 message。
func sanitizeSSEField(value string) string {
	value = strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(value))
	value = strings.TrimSpace(value)
	if value == "" {
		return "message"
	}
	return value
}
