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

package proxy

// 本文件是实时入口共享的会话核心：双向保序帧循环、桥接接线、帧类型/大小检查、
// 关闭码与错误事件。会话结束的用量记账与预占结算由唯一的退出路径接入，避免重复入账。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
	"github.com/tencentcloud/aigate/internal/provider"
)

// realtimeSession 是一次实时会话的上下文与状态；UsageID 预先固定以保证记账幂等。
type realtimeSession struct {
	ID       string
	Key      *model.APIKey
	Resolved *model.Resolved
	Ingress  IngressKind
	Endpoint string
	Start    time.Time
	UsageID  string
	// Ctx 是会话 ctx：脱离 r.Context() 的取消但保留请求级值（准入 state、端点、Agent）。
	Ctx   context.Context
	Quota *quotaState
	Rate  *rateLimitState
	Usage *provider.RealtimeUsageAccumulator
	// Bridge 只在 OpenAI 实时入口选中 gemini-live 上游时非空；其 Usage() 供会话记账。
	Bridge     *realtimeBridge
	Cancel     context.CancelFunc
	settleOnce sync.Once
}

// realtimeStop 是一次会话结束的原因：code 为发给客户端的关闭码，failure 为可选错误事件。
type realtimeStop struct {
	code     websocket.StatusCode
	failure  *admissionFailure
	err      error
	category string
	// statusCode 是用量行的归类状态码；upstreamCode 是上游原始关闭码（仅上游读错误）。
	statusCode   int
	upstreamCode websocket.StatusCode
}

// realtimePumpOptions 描述一个方向的行为；upstreamSide 为 true 时是上游 → 客户端。
type realtimePumpOptions struct {
	upstreamSide bool
	// stripSessionModel 只对原生直通路径生效；桥接路径由状态机自行处理 session.update。
	stripSessionModel bool
	// observeOpenAI 在转发上游帧前旁路解析 response.done 用量，不改写帧。
	observeOpenAI bool
	// observeGemini 在转发上游帧前旁路解析 usageMetadata 用量，不改写帧。
	observeGemini bool
	// bridge 非空时两个方向都走转换状态机，不再直通帧。
	bridge *realtimeBridge
	// writeMu 串行化两个方向对客户端与上游连接的全部写入：setupComplete 冲刷帧、
	// session.created / 本地 error 事件与新帧在同一临界区按序写出，避免上游立即回
	// setupComplete 时 session.updated 抢在 session.created 之前（§6.8）。
	writeMu *sync.Mutex
	sess    *realtimeSession
}

// runRealtimeSession 并发跑两个方向（每方向单 goroutine 保序），任一方向结束即收尾另一侧。
// 所有等待使用连接 ctx；退出前先写脱敏关闭帧、再 cancel + CloseNow，
// 配额/限流状态由入口的 defer 兜底释放。
func (h *Handler) runRealtimeSession(
	ctx context.Context,
	client, upstream *websocket.Conn,
	sess *realtimeSession,
) error {
	pumpCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer client.CloseNow()
	defer upstream.CloseNow()

	ingress := KindRealtime
	if sess != nil {
		ingress = sess.Ingress
	}
	stops := make(chan realtimeStop, 2)
	passthrough := sess == nil || sess.Resolved == nil ||
		sess.Resolved.ModelType == protocol.TypeOpenAIRealtime
	// 仅 OpenAI 实时入口选中 gemini-live 上游时走桥接；Mode 仍由准入侧显式注入，
	// 当前默认值暂定为累计假设（真实凭据多轮会话验收挂起），不宣称计费口径已定稿、
	// 不作为发版依据；验收后固定默认策略并同步 §7 用例（§10.2 决议 3）。
	var bridge *realtimeBridge
	if sess != nil && ingress == KindRealtime && sess.Resolved != nil &&
		sess.Resolved.ModelType == protocol.TypeGeminiLive {
		mode := provider.RealtimeUsageCumulative
		if sess.Usage != nil {
			mode = sess.Usage.Mode
		}
		bridge = newRealtimeBridge(sess.Resolved.ModelID, mode, provider.RealtimeBridgeBufferBytes)
		sess.Bridge = bridge
	}
	writeMu := &sync.Mutex{}
	clientOpts := realtimePumpOptions{
		stripSessionModel: passthrough, bridge: bridge, writeMu: writeMu, sess: sess,
	}
	upstreamOpts := realtimePumpOptions{
		upstreamSide: true, observeOpenAI: passthrough,
		observeGemini: bridge == nil && ingress == KindGeminiLive,
		bridge:        bridge, writeMu: writeMu, sess: sess,
	}
	var pumps sync.WaitGroup
	pumps.Add(2)
	go func() {
		defer pumps.Done()
		realtimePump(pumpCtx, client, upstream, clientOpts, stops)
	}()
	go func() {
		defer pumps.Done()
		realtimePump(pumpCtx, upstream, client, upstreamOpts, stops)
	}()

	var stop realtimeStop
	select {
	case stop = <-stops:
	case <-ctx.Done():
		stop = realtimeStop{code: websocket.StatusNormalClosure, category: "cancelled"}
	}
	// 先写错误事件与关闭帧，再取消 pump ctx：websocket 库给仍在读帧的 pump 注册的
	// setupReadTimeout 会在 ctx 取消时直接关闭连接，若先 cancel 会抢在关闭帧写出前
	// 把客户端连接关掉，客户端只收到 EOF 而收不到 §6.8 的关闭码。
	// 错误事件与关闭码只对客户端一侧发出，不回显上游原始关闭原因。
	realtimeClose(client, ingress, stop.code, stop.failure)
	if sess != nil && sess.Cancel != nil {
		sess.Cancel()
	}
	cancel()
	_ = upstream.CloseNow()
	// 等两个 pump 退出再结算：UpstreamFrame 里的 ObserveGemini 可能与 Bridge.Usage()
	// 竞态，最后一帧 usageMetadata 必须在读账本前解析完毕；cancel 已取消 pump ctx，
	// 不会让任一方向多等一轮（§6.8「另一方向立即取消」）。
	pumps.Wait()
	// 唯一退出路径记账一次；入口 defer 另有兜底，settleOnce 保证每会话只写一行用量。
	h.settleRealtimeSession(sess, realtimeStopStatus(stop))

	if stop.category != "" {
		var keyID uint
		start := time.Now()
		if sess != nil {
			keyID = keyLogID(sess.Key)
			if !sess.Start.IsZero() {
				start = sess.Start
			}
		}
		logger.Info("realtime session stopped",
			"error_category", stop.category, "close_code", int(stop.code),
			"key_id", keyID, "duration_ms", time.Since(start).Milliseconds())
	}
	return stop.err
}

// realtimeFrameRead 是客户端首帧等待协程投递的一次读结果。
type realtimeFrameRead struct {
	typ   websocket.MessageType
	frame []byte
	err   error
}

// realtimeBridgeClientReads 在独立协程读客户端帧，让首帧等待与 setup 超时赛跑：
// 带 deadline 的 ctx 会被 websocket 库用于直接关闭连接，超时后会话仍须继续。
func realtimeBridgeClientReads(ctx context.Context, conn *websocket.Conn) <-chan realtimeFrameRead {
	reads := make(chan realtimeFrameRead, 1)
	go func() {
		for {
			typ, frame, err := conn.Read(ctx)
			select {
			case reads <- realtimeFrameRead{typ: typ, frame: frame, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return reads
}

// realtimeBridgeAwaitSetup 在 RealtimeSetupTimeout 内等待客户端首帧；超时用默认配置
// 生成唯一 setup 与 session.created 后继续等待首帧。返回已读到的首帧（如有）。
func realtimeBridgeAwaitSetup(
	ctx context.Context,
	b *realtimeBridge,
	upstream, client *websocket.Conn,
	reads <-chan realtimeFrameRead,
	writeMu *sync.Mutex,
	stops chan<- realtimeStop,
) (*realtimeFrameRead, bool) {
	timer := time.NewTimer(provider.RealtimeSetupTimeout)
	defer timer.Stop()
	select {
	case read := <-reads:
		return &read, true
	case <-ctx.Done():
		return nil, false
	case <-timer.C:
		writeMu.Lock()
		f := b.SetupTimeoutFrames()
		err := realtimeWriteFrames(ctx, upstream, f.Upstream)
		if err == nil {
			// session.created 与唯一 setup 同处临界区：上游 pump 不得把它挤到后面。
			err = realtimeWriteFrames(ctx, client, f.Client)
		}
		writeMu.Unlock()
		if err != nil {
			stops <- realtimeForwardFailed(err)
			return nil, false
		}
		return nil, true
	}
}

// realtimeWriteFrames 按序写出一组文本帧，帧体不进入日志。
func realtimeWriteFrames(ctx context.Context, conn *websocket.Conn, frames [][]byte) error {
	for _, frame := range frames {
		if len(frame) == 0 {
			continue
		}
		if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
			return err
		}
	}
	return nil
}

func realtimeForwardFailed(err error) realtimeStop {
	return realtimeStop{
		code: websocket.StatusInternalError, category: "forward_failed",
		statusCode: http.StatusBadGateway,
		failure:    &admissionFailure{Status: http.StatusBadGateway, Message: "realtime frame forwarding failed"},
		err:        err,
	}
}

// realtimeBridgeStop 把桥接不可恢复错误归类为 §6.8 关闭码与用量行状态码；
// 返回的 error 事件已由 pump 先写给客户端，故 failure 为空避免重复发事件。
func realtimeBridgeStop(code websocket.StatusCode, err error) realtimeStop {
	status := http.StatusBadGateway
	switch code {
	case websocket.StatusInvalidFramePayloadData:
		status = http.StatusBadRequest
	case websocket.StatusMessageTooBig:
		status = http.StatusRequestEntityTooLarge
	}
	return realtimeStop{code: code, category: "bridge_error", statusCode: status, err: err}
}

// realtimeStopStatus 汇总用量行的状态码：会话正常结束 200，其余按归类后的 4xx/5xx。
func realtimeStopStatus(stop realtimeStop) int {
	if stop.statusCode > 0 {
		return stop.statusCode
	}
	if stop.failure != nil && stop.failure.Status > 0 {
		return stop.failure.Status
	}
	if stop.upstreamCode != 0 {
		return classifyRealtimeUpstreamClose(stop.upstreamCode)
	}
	return http.StatusOK
}

// realtimePump 单向读帧、检查并转发；非法帧或读写出错只投递一个结束原因后返回。
// 桥接的两个方向各由本函数驱动，状态机方法自带锁，两方向可并发调用。
func realtimePump(
	ctx context.Context,
	from, to *websocket.Conn,
	opts realtimePumpOptions,
	stops chan<- realtimeStop,
) {
	var reads <-chan realtimeFrameRead
	var first *realtimeFrameRead
	if opts.bridge != nil && !opts.upstreamSide {
		reads = realtimeBridgeClientReads(ctx, from)
		var ok bool
		first, ok = realtimeBridgeAwaitSetup(ctx, opts.bridge, to, from, reads, opts.writeMu, stops)
		if !ok {
			return
		}
	}
	for {
		var typ websocket.MessageType
		var frame []byte
		var readErr error
		switch {
		case first != nil:
			typ, frame, readErr, first = first.typ, first.frame, first.err, nil
		case reads != nil:
			select {
			case read := <-reads:
				typ, frame, readErr = read.typ, read.frame, read.err
			case <-ctx.Done():
				return
			}
		default:
			typ, frame, readErr = from.Read(ctx)
		}
		if readErr != nil {
			if opts.bridge != nil && opts.upstreamSide {
				// 上游读错误发生在 setupComplete 之前时取脱敏 error 事件写客户端；
				// 关闭码仍由 realtimeClassifyRead 归类为 1011。
				opts.writeMu.Lock()
				err := realtimeWriteFrames(ctx, to, opts.bridge.UpstreamClosed())
				opts.writeMu.Unlock()
				if err != nil {
					logger.Debug("realtime bridge upstream close event not delivered", "error", err)
				}
			}
			stops <- realtimeClassifyRead(readErr, opts.upstreamSide)
			return
		}
		if typ != websocket.MessageText {
			stops <- realtimeStop{
				code: websocket.StatusUnsupportedData, category: "binary_frame",
				statusCode: http.StatusBadRequest,
				failure:    &admissionFailure{Status: http.StatusBadRequest, Message: "binary frames are not supported"},
				err:        errors.New("binary websocket frame"),
			}
			return
		}
		if int64(len(frame)) > provider.RealtimeMaxMessageBytes {
			stops <- realtimeTooBig()
			return
		}
		if !realtimeJSONObject(frame) {
			stops <- realtimeStop{
				code: websocket.StatusInvalidFramePayloadData, category: "invalid_frame",
				statusCode: http.StatusBadRequest,
				failure:    &admissionFailure{Status: http.StatusBadRequest, Message: "invalid realtime frame"},
				err:        errors.New("realtime frame is not a JSON object"),
			}
			return
		}
		if opts.bridge != nil {
			opts.writeMu.Lock()
			if opts.upstreamSide {
				events, err := opts.bridge.UpstreamFrame(frame)
				// 裁定口径：UpstreamFrame 返回值先写客户端，随后才调 DrainUpstream()
				// 把 setupComplete 冲刷出的转换消息写回上游；writeMu 保证这段序列
				// 与客户端 pump 对上游/客户端的写入不交错，冲刷帧仍排在新客户端帧之前。
				clientErr := realtimeWriteFrames(ctx, to, events)
				drained := opts.bridge.DrainUpstream()
				var writeErr error
				if err == nil && clientErr == nil {
					writeErr = realtimeWriteFrames(ctx, from, drained)
				}
				opts.writeMu.Unlock()
				if clientErr != nil {
					stops <- realtimeForwardFailed(clientErr)
					return
				}
				if writeErr != nil {
					stops <- realtimeForwardFailed(writeErr)
					return
				}
				if err != nil {
					stops <- realtimeBridgeStop(RealtimeBridgeCloseCode(err), err)
					return
				}
				continue
			}
			setup, upstream, clientEvents, err := opts.bridge.ClientFrame(frame)
			drained := opts.bridge.DrainUpstream()
			upstreamErr := realtimeWriteFrames(ctx, to, append(append([][]byte{setup}, upstream...), drained...))
			// clientEvents（session.created / error / conversation.item.added 等）必须与
			// 上游帧在同一 writeMu 临界区写客户端，否则上游 pump 的 session.updated 或
			// 本地 error 可能插进包装链中间，甚至抢在 session.created 之前。
			var clientErr error
			if upstreamErr == nil {
				clientErr = realtimeWriteFrames(ctx, from, clientEvents)
			}
			opts.writeMu.Unlock()
			if upstreamErr != nil {
				stops <- realtimeForwardFailed(upstreamErr)
				return
			}
			if clientErr != nil {
				stops <- realtimeForwardFailed(clientErr)
				return
			}
			if err != nil {
				stops <- realtimeBridgeStop(RealtimeBridgeCloseCode(err), err)
				return
			}
			continue
		}
		if opts.stripSessionModel {
			frame = stripRealtimeSessionModel(frame)
		} else if opts.observeGemini && opts.sess != nil && opts.sess.Usage != nil {
			opts.sess.Usage.ObserveGemini(frame)
		} else if opts.observeOpenAI && opts.sess != nil && opts.sess.Usage != nil {
			opts.sess.Usage.ObserveOpenAI(frame)
		}
		opts.writeMu.Lock()
		writeErr := to.Write(ctx, websocket.MessageText, frame)
		opts.writeMu.Unlock()
		if writeErr != nil {
			stops <- realtimeForwardFailed(writeErr)
			return
		}
	}
}

func realtimeTooBig() realtimeStop {
	return realtimeStop{
		code: websocket.StatusMessageTooBig, category: "message_too_big",
		statusCode: http.StatusRequestEntityTooLarge,
		failure:    &admissionFailure{Status: http.StatusRequestEntityTooLarge, Message: "message exceeds the maximum frame size"},
		err:        errors.New("realtime frame exceeds the read limit"),
	}
}

// realtimeJSONObject 只做 JSON 对象形态检查；不解析、不记录帧体内容。
func realtimeJSONObject(frame []byte) bool {
	trimmed := bytes.TrimSpace(frame)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return false
	}
	return json.Valid(trimmed)
}

// stripRealtimeSessionModel 删除客户端 session.update 顶层及 session 内的 model 字段，
// 这是直通路径唯一会改写的客户端帧；其它帧逐字转发。
func stripRealtimeSessionModel(frame []byte) []byte {
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(frame, &probe); err != nil || probe.Type != "session.update" {
		return frame
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(frame, &obj); err != nil {
		return frame
	}
	changed := false
	if _, ok := obj["model"]; ok {
		delete(obj, "model")
		changed = true
	}
	if raw, ok := obj["session"]; ok {
		var session map[string]json.RawMessage
		if err := json.Unmarshal(raw, &session); err == nil {
			if _, ok := session["model"]; ok {
				delete(session, "model")
				if encoded, err := json.Marshal(session); err == nil {
					obj["session"] = encoded
				}
				changed = true
			}
		}
	}
	if !changed {
		return frame
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return frame
	}
	return out
}

// realtimeClassifyRead 把读错误归类为关闭码：上游 101 后的 1007/1008 属上游故障（1011 对外口径），
// 不回显原始关闭原因；本侧 cancel 与对端正常关闭均按 1000 收尾。
func realtimeClassifyRead(err error, fromUpstream bool) realtimeStop {
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return realtimeStop{code: websocket.StatusNormalClosure, category: "cancelled", statusCode: http.StatusOK}
	case errors.Is(err, websocket.ErrMessageTooBig):
		return realtimeTooBig()
	}
	code := websocket.CloseStatus(err)
	if code == websocket.StatusNormalClosure || code == websocket.StatusGoingAway ||
		code == websocket.StatusNoStatusRcvd || code == websocket.StatusAbnormalClosure {
		return realtimeStop{code: websocket.StatusNormalClosure, category: "peer_close", statusCode: http.StatusOK}
	}
	if fromUpstream {
		category := "upstream_abnormal_close"
		switch code {
		case websocket.StatusInvalidFramePayloadData:
			category = "upstream_invalid_frame_payload"
		case websocket.StatusPolicyViolation:
			category = "upstream_policy_violation"
		}
		return realtimeStop{
			code: websocket.StatusInternalError, category: category,
			statusCode:   classifyRealtimeUpstreamClose(code),
			upstreamCode: code,
			failure:      &admissionFailure{Status: http.StatusBadGateway, Message: "upstream realtime session failed"},
			// 不沿用库返回的关闭原因：可能携带上游原始文本，日志只按类别记一句脱敏错误。
			err: errors.New("upstream realtime session failed"),
		}
	}
	// 客户端异常关闭等同 §6.5 的「客户端中途断开」：用量行按 2xx 记 200，不进
	// daily_usage_errors 污染错误率；对外统一按 1000 正常收尾、不发 500 错误帧，
	// 只用 error_category 记一条脱敏日志。原始 CloseError 可能含客户端关闭原因，
	// 不进入日志或错误信封；关闭码、状态码与错误事件三者不再互相矛盾。
	return realtimeStop{
		code:       websocket.StatusNormalClosure,
		category:   "client_abnormal_close",
		statusCode: http.StatusOK,
	}
}

// realtimeClose 先按入口协议发错误事件（可恢复错误以外的关闭路径）、再按关闭码关闭并 CloseNow。
// 关闭原因使用固定英文文案，不携带上游响应体、密钥或完整帧体。
func realtimeClose(conn *websocket.Conn, ingress IngressKind, code websocket.StatusCode, f *admissionFailure) {
	if f != nil {
		frame, err := realtimeErrorFrame(ingress, code, f)
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), realtimeCloseWriteTimeout)
			if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
				logger.Debug("realtime close event not delivered", "error_category", "close_event", "error", err)
			}
			cancel()
		}
	}
	if err := conn.Close(code, realtimeCloseReason(code)); err != nil {
		logger.Debug("realtime close handshake failed", "close_code", int(code), "error", err)
	}
	_ = conn.CloseNow()
}

// realtimeErrorFrame 按入口协议生成 Upgrade 后的错误帧：OpenAI GA error 事件或 Gemini error 帧。
func realtimeErrorFrame(ingress IngressKind, code websocket.StatusCode, f *admissionFailure) ([]byte, error) {
	if ingress == KindGeminiLive {
		return json.Marshal(map[string]any{
			"error": map[string]any{
				"code": f.Status, "message": f.Message, "status": geminiStatusForHTTP(f.Status),
			},
		})
	}
	kind := "invalid_request_error"
	switch {
	case f.Status == http.StatusTooManyRequests:
		kind = "rate_limit_error"
	case f.Status >= 500:
		kind = "server_error"
	}
	return json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type": kind, "message": f.Message, "code": realtimeErrorCode(code),
		},
	})
}

// realtimeErrorCode 把关闭码归为稳定的英文事件 code，不暴露上游细节。
func realtimeErrorCode(code websocket.StatusCode) string {
	switch code {
	case websocket.StatusUnsupportedData:
		return "binary_frame_unsupported"
	case websocket.StatusInvalidFramePayloadData:
		return "invalid_frame"
	case websocket.StatusPolicyViolation:
		return "policy_violation"
	case websocket.StatusMessageTooBig:
		return "message_too_large"
	default:
		return "server_error"
	}
}

// realtimeCloseReason 是关闭帧里的固定英文原因（库会截断到 123 字节）。
func realtimeCloseReason(code websocket.StatusCode) string {
	switch code {
	case websocket.StatusNormalClosure:
		return ""
	case websocket.StatusUnsupportedData:
		return "binary frames are not supported"
	case websocket.StatusInvalidFramePayloadData:
		return "invalid frame payload"
	case websocket.StatusPolicyViolation:
		return "policy violation"
	case websocket.StatusMessageTooBig:
		return "message too large"
	default:
		return "realtime session failed"
	}
}
