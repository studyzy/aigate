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

package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tencentcloud/aigate/internal/provider"
)

// 客户端错误哨兵：调用方按 errors.Is 区分 HTTP 状态失败、业务码失败与凭据不可用。
var (
	// ErrCredentialUnavailable 表示 Core 服务凭据不可用（TokenFunc 解析失败或返回空令牌）。
	ErrCredentialUnavailable = errors.New("memory credential unavailable")
	// ErrCoreStatus 表示 Core 返回非 2xx HTTP 状态码。
	ErrCoreStatus = errors.New("memory core returned unexpected status")
	// ErrCoreCode 表示 Core 响应信封 code != 0。
	ErrCoreCode = errors.New("memory core returned error code")
)

// skillConversationAddPath 是唯一需要显式携带 space_id 的端点。
const skillConversationAddPath = "/v3/skill/conversation/add"

// responseSnippetLimit 是错误文案中 Core 响应正文片段的 rune 上限。
const responseSnippetLimit = 256

// TokenFunc 返回本次请求使用的 Core serviceToken；credential_id=0 时传 nil。
type TokenFunc func(ctx context.Context) (string, error)

// Client 是 Core v3 API 的 HTTP 客户端：每次请求实时解析凭据、无重试，
// 出站请求经 provider.DoSSRFProtectedRequest 的 SSRF 防护。
type Client struct {
	cfg   Config
	token TokenFunc
}

// NewClient 创建 Core 客户端；cfg 应由 ParseConfig 归一化得到。
func NewClient(cfg Config, token TokenFunc) *Client {
	return &Client{cfg: cfg, token: token}
}

// Post 向 Core 的 path 发起单次 POST 请求：
//   - 请求体由 body 与 Identity 合并：team_id/user_id/agent_id 恒带，空 session_id/task_id
//     省略，space_id 只在 /v3/skill/conversation/add 携带；不修改调用方传入的 body；
//   - 每次请求调用 TokenFunc 解析 Bearer 令牌（nil 时不带 Authorization），失败按
//     ErrCredentialUnavailable 包装；
//   - 单次请求受 timeout_ms 约束，不重试；
//   - 非 2xx（ErrCoreStatus）与信封 code != 0（ErrCoreCode）返回可 errors.Is 判定的错误；
//   - code=0 时返回响应信封中的 data 原始 JSON。
func (c *Client) Post(ctx context.Context, path string, body any, ids Identity) (json.RawMessage, error) {
	if c.cfg.Endpoint == "" {
		return nil, errors.New("memory core endpoint is not configured")
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return nil, fmt.Errorf("memory core request path %q is invalid", path)
	}
	payload, err := encodeRequestPayload(body, ids, path)
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(c.cfg.TimeoutMS) * time.Millisecond
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost,
		strings.TrimRight(c.cfg.Endpoint, "/")+path, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build memory core request %s: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-tdai-service-id", c.cfg.ServiceID)
	if c.token != nil {
		token, err := c.token(reqCtx)
		if err != nil {
			return nil, fmt.Errorf("resolve memory service token: %w: %w", ErrCredentialUnavailable, err)
		}
		if token == "" {
			return nil, fmt.Errorf("memory service token is empty: %w", ErrCredentialUnavailable)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := provider.DoSSRFProtectedRequest(req, timeout)
	if err != nil {
		return nil, fmt.Errorf("call memory core %s: %w", path, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read memory core %s response: %w", path, err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("memory core %s returned status %d: %s: %w",
			path, resp.StatusCode, responseSnippet(respBody), ErrCoreStatus)
	}
	var envelope struct {
		Code      int             `json:"code"`
		Message   string          `json:"message"`
		RequestID string          `json:"request_id"`
		Data      json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return nil, fmt.Errorf("decode memory core %s response: %w", path, err)
	}
	if envelope.Code != 0 {
		return nil, fmt.Errorf("memory core %s returned code %d: %s: %w",
			path, envelope.Code, envelope.Message, ErrCoreCode)
	}
	return envelope.Data, nil
}

// encodeRequestPayload 把 body 与 Identity 合并为请求 JSON 对象：
// body 字段原样保留（经 json.RawMessage 避免重新编码损失精度/字段）；
// team_id/user_id/agent_id 恒带并覆盖同名 body 字段；空 session_id/task_id 省略（不删除 body 自带值）；
// space_id 仅在 skill 写端点由 Identity.SpaceID 携带。
func encodeRequestPayload(body any, ids Identity, path string) ([]byte, error) {
	payload := map[string]any{}
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode memory core request body: %w", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, fmt.Errorf("encode memory core request body: %w", err)
		}
		for key, value := range fields {
			payload[key] = value
		}
	}
	payload["team_id"] = ids.TeamID
	payload["user_id"] = ids.UserID
	payload["agent_id"] = ids.AgentID
	if ids.SessionID != "" {
		payload["session_id"] = ids.SessionID
	}
	if ids.TaskID != "" {
		payload["task_id"] = ids.TaskID
	}
	if path == skillConversationAddPath && ids.SpaceID != "" {
		payload["space_id"] = ids.SpaceID
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode memory core request body: %w", err)
	}
	return raw, nil
}

// responseSnippet 截取响应正文片段用于错误文案（去掉首尾空白，按 rune 截断）。
func responseSnippet(body []byte) string {
	runes := []rune(strings.TrimSpace(string(body)))
	if len(runes) <= responseSnippetLimit {
		return string(runes)
	}
	return string(runes[:responseSnippetLimit]) + "..."
}
