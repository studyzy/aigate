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

// 本文件是实时入口共享的会话核心：双向保序帧循环、帧类型/大小检查、关闭码与错误事件。
// 会话结束的用量记账与预占结算由后续任务在本文件唯一的退出路径接入，避免重复入账。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"aigate/internal/model"
	"aigate/internal/protocol"
	"aigate/internal/provider"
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
	Quota    *quotaState
	Rate     *rateLimitState
	Usage    *provider.RealtimeUsageAccumulator
	Cancel   context.CancelFunc
}

// realtimeStop 是一次会话结束的原因：code 为发给客户端的关闭码，failure 为可选错误事件。
type realtimeStop struct {
	code     websocket.StatusCode
	failure  *admissionFailure
	err      error
	category string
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
	sess          *realtimeSession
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
	clientOpts := realtimePumpOptions{
		stripSessionModel: passthrough, sess: sess,
	}
	upstreamOpts := realtimePumpOptions{
		upstreamSide: true, observeOpenAI: passthrough,
		observeGemini: ingress == KindGeminiLive && !passthrough, sess: sess,
	}
	go realtimePump(pumpCtx, client, upstream, clientOpts, stops)
	go realtimePump(pumpCtx, upstream, client, upstreamOpts, stops)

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

	if stop.category != "" {
		var keyID uint
		start := time.Now()
		if sess != nil {
			keyID = keyLogID(sess.Key)
			if !sess.Start.IsZero() {
				start = sess.Start
			}
		}
		slog.Info("realtime session stopped",
			"error_category", stop.category, "close_code", int(stop.code),
			"key_id", keyID, "duration_ms", time.Since(start).Milliseconds())
	}
	return stop.err
}

// realtimePump 单向读帧、检查并转发；非法帧或读写出错只投递一个结束原因后返回。
func realtimePump(
	ctx context.Context,
	from, to *websocket.Conn,
	opts realtimePumpOptions,
	stops chan<- realtimeStop,
) {
	for {
		typ, frame, err := from.Read(ctx)
		if err != nil {
			stops <- realtimeClassifyRead(err, opts.upstreamSide)
			return
		}
		if typ != websocket.MessageText {
			stops <- realtimeStop{
				code: websocket.StatusUnsupportedData, category: "binary_frame",
				failure: &admissionFailure{Status: http.StatusBadRequest, Message: "binary frames are not supported"},
				err:     errors.New("binary websocket frame"),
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
				failure: &admissionFailure{Status: http.StatusBadRequest, Message: "invalid realtime frame"},
				err:     errors.New("realtime frame is not a JSON object"),
			}
			return
		}
		if opts.stripSessionModel {
			frame = stripRealtimeSessionModel(frame)
		} else if opts.observeGemini && opts.sess != nil && opts.sess.Usage != nil {
			opts.sess.Usage.ObserveGemini(frame)
		} else if opts.observeOpenAI && opts.sess != nil && opts.sess.Usage != nil {
			opts.sess.Usage.ObserveOpenAI(frame)
		}
		if err := to.Write(ctx, websocket.MessageText, frame); err != nil {
			stops <- realtimeStop{
				code: websocket.StatusInternalError, category: "forward_failed",
				failure: &admissionFailure{Status: http.StatusBadGateway, Message: "realtime frame forwarding failed"},
				err:     err,
			}
			return
		}
	}
}

func realtimeTooBig() realtimeStop {
	return realtimeStop{
		code: websocket.StatusMessageTooBig, category: "message_too_big",
		failure: &admissionFailure{Status: http.StatusRequestEntityTooLarge, Message: "message exceeds the maximum frame size"},
		err:     errors.New("realtime frame exceeds the read limit"),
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
		return realtimeStop{code: websocket.StatusNormalClosure, category: "cancelled"}
	case errors.Is(err, websocket.ErrMessageTooBig):
		return realtimeTooBig()
	}
	code := websocket.CloseStatus(err)
	if code == websocket.StatusNormalClosure || code == websocket.StatusGoingAway ||
		code == websocket.StatusNoStatusRcvd || code == websocket.StatusAbnormalClosure {
		return realtimeStop{code: websocket.StatusNormalClosure, category: "peer_close"}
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
			failure: &admissionFailure{Status: http.StatusBadGateway, Message: "upstream realtime session failed"},
			// 不沿用库返回的关闭原因：可能携带上游原始文本，日志只按类别记一句脱敏错误。
			err: errors.New("upstream realtime session failed"),
		}
	}
	return realtimeStop{
		code: websocket.StatusInternalError, category: "client_abnormal_close",
		failure: &admissionFailure{Status: http.StatusInternalServerError, Message: "realtime session failed"},
		err:     err,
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
				slog.Debug("realtime close event not delivered", "error_category", "close_event", "error", err)
			}
			cancel()
		}
	}
	if err := conn.Close(code, realtimeCloseReason(code)); err != nil {
		slog.Debug("realtime close handshake failed", "close_code", int(code), "error", err)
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
