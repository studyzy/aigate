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

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// DoStream 发出流式请求（管理面令牌）并把未读取的响应交还调用方：
// 与 Do 不同，它不复用带总超时的 http.Client，也不读取响应体，调用方负责关闭
// resp.Body 并自行处理状态码/错误体（可复用 ExitCode 与错误解析约定）。
// 请求头（Authorization: Bearer）、BaseURL 与 JSON 请求体编码沿用 Do 的约定；
// body 为 nil 时不带请求体和 Content-Type，非 nil 时按 JSON 序列化（已编码字节用
// json.RawMessage）。ctx 取消会中止请求并让响应体读取返回错误。
func (c *Client) DoStream(ctx context.Context, method, path string, body any) (*http.Response, error) {
	token, err := c.tokenFor(PlaneAdmin)
	if err != nil {
		return nil, err
	}

	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode request body: %w", err)
		}
		reader = bytes.NewReader(data)
	}

	// NOCA:server_side_request_forgery(仅供 cmd/aigatectl 使用，URL 由操作者命令行指定，不存在不可信输入，无 SSRF 风险)
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	// 流式请求不设总超时：复用同一 Transport 连接池，但 Timeout 保持 0，
	// 生命周期只由 ctx 取消与调用方关闭响应体决定。
	streamClient := &http.Client{Transport: c.httpClient.Transport}
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	return resp, nil
}
