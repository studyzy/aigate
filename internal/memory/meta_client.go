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

// CoreStatusError 描述 Core 元数据接口返回的 HTTP 状态或业务码错误。
// Message 仅保存上游返回的 message（或截断后的响应片段），绝不包含 Authorization 等敏感请求头。
type CoreStatusError struct {
	HTTPStatus int
	Code       int
	Message    string
}

// Error 返回不含敏感请求头的简短英文错误描述。
func (e *CoreStatusError) Error() string {
	return fmt.Sprintf("memory core meta error: http_status=%d code=%d message=%s",
		e.HTTPStatus, e.Code, responseSnippet([]byte(e.Message)))
}

// Unwrap 按 HTTP 状态与业务码映射到 ErrCoreStatus 或 ErrCoreCode，便于 errors.Is 判定。
func (e *CoreStatusError) Unwrap() error {
	if e.HTTPStatus < http.StatusOK || e.HTTPStatus >= http.StatusMultipleChoices {
		return ErrCoreStatus
	}
	if e.Code != 0 {
		return ErrCoreCode
	}
	return nil
}

// MetaClient 是 Core 用户/团队/agent/user_key 等元数据接口的独立客户端。
// 与 Client 不同，PostMeta 原样发送 body，绝不注入或覆盖 user_id/team_id/agent_id，
// 以便由调用方显式携带 user_id（如开通时生成的 user_id 或由网关映射后的身份）。
type MetaClient struct {
	cfg   Config
	token TokenFunc
}

// NewMetaClient 创建元数据客户端；cfg 应由 ParseConfig 归一化得到，token 用于解析网关 Bearer 令牌（可为 nil）。
func NewMetaClient(cfg Config, token TokenFunc) *MetaClient {
	return &MetaClient{cfg: cfg, token: token}
}

// PostMeta 向 Core 元数据端点 path 发起单次 POST：
//   - body 直接 json.Marshal，不修改其中任何身份字段；
//   - userKey 非空时通过 x-tdai-user-key 头透传用户 user_key；
//   - 单次超时为 meta_timeout_ms（外层 ctx 更短 deadline 由 context.WithTimeout 自动尊重）；
//   - 非 2xx 或信封 code != 0 返回 *CoreStatusError（可通过 errors.Is 判 ErrCoreStatus / ErrCoreCode）。
func (c *MetaClient) PostMeta(ctx context.Context, path string, body any, userKey string) (json.RawMessage, error) {
	if c.cfg.Endpoint == "" {
		return nil, errors.New("memory core endpoint is not configured")
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return nil, fmt.Errorf("memory core meta request path %q is invalid", path)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode memory core meta request body: %w", err)
	}
	timeoutMS := c.cfg.MetaTimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = defaultMetaTimeoutMS
	}
	timeout := time.Duration(timeoutMS) * time.Millisecond
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost,
		strings.TrimRight(c.cfg.Endpoint, "/")+path, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build memory core meta request %s: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-tdai-service-id", c.cfg.ServiceID)
	if userKey != "" {
		req.Header.Set("x-tdai-user-key", userKey)
	}
	if c.token != nil {
		token, err := c.token(reqCtx)
		if err != nil {
			return nil, fmt.Errorf("resolve memory meta service token: %w: %w", ErrCredentialUnavailable, err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}

	resp, err := provider.DoSSRFProtectedRequest(req, timeout)
	if err != nil {
		return nil, fmt.Errorf("call memory core meta %s: %w", path, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read memory core meta %s response: %w", path, err)
	}

	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		cse := &CoreStatusError{HTTPStatus: resp.StatusCode, Code: resp.StatusCode}
		if err := json.Unmarshal(respBody, &envelope); err == nil && (envelope.Code != 0 || envelope.Message != "") {
			cse.Code = envelope.Code
			cse.Message = envelope.Message
		} else {
			cse.Message = responseSnippet(respBody)
		}
		return nil, fmt.Errorf("memory core meta %s: %w", path, cse)
	}
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return nil, fmt.Errorf("decode memory core meta %s response: %w", path, err)
	}
	if envelope.Code != 0 {
		cse := &CoreStatusError{HTTPStatus: resp.StatusCode, Code: envelope.Code, Message: envelope.Message}
		return nil, fmt.Errorf("memory core meta %s: %w", path, cse)
	}
	return envelope.Data, nil
}
