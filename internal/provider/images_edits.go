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

package provider

// 本文件实现 OpenAI 兼容图片编辑协议的上游调用：入站 multipart 按 part 顺序重组，
// 仅把 model 表单字段替换为选中的上游原始 ID，POST {base}/images/edits；
// 响应体逐字节透传，usage 复用生图口径，缺 usage 时按捕获到的 prompt 文本估算兜底。

import (
	"context"
	"errors"
	"net/http"
)

// ErrImageEditNotSupported 表示该 provider 协议不支持图片编辑请求。
var ErrImageEditNotSupported = errors.New("image edit not supported by this provider")

// ErrInvalidImageEditBody 表示图片编辑请求体不是合法的 multipart 表单（调用方映射 400）。
var ErrInvalidImageEditBody = errors.New("invalid image edit request body")

// ImageEdits 向 OpenAI 兼容上游发送 POST {base}/images/edits。
// reqBody 是入站原始 multipart 字节，contentType 是入站原始 Content-Type（含 boundary）。
func (p *OpenAIProvider) ImageEdits(
	ctx context.Context,
	apiKey, apiBase, model string,
	reqBody []byte,
	contentType string,
	customHeaders map[string]string,
) (*CompletionResult, int, error) {
	body, outContentType, prompt, err := buildImageEditRequest(model, reqBody, contentType)
	if err != nil {
		return nil, 0, err
	}
	httpReq, err := newUpstreamRequestWithContentType(ctx, p.baseURL(apiBase)+"/images/edits",
		body, outContentType, func(h http.Header) {
			h.Set("Authorization", "Bearer "+apiKey)
		}, customHeaders)
	if err != nil {
		return nil, 0, err
	}
	resp, err := doUpstream(httpReq, imageTimeout)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	respBody, err := ReadUpstreamBody(resp.Body)
	if err != nil {
		return nil, 0, richErrorf(err, "failed to read upstream response")
	}
	// 与 ImageGenerations 同口径：仅 200 解析 usage，错误体里带 usage 也不记账。
	var usage *Usage
	if resp.StatusCode == http.StatusOK {
		usage = parseImageUsage(respBody)
		if usage == nil {
			// 上游不回 usage（含只回非 token 字段）：按捕获到的表单 prompt 估算兜底。
			n := estimateImageEditPromptTokens(prompt)
			usage = &Usage{PromptTokens: n, TotalTokens: n}
		}
	}
	return &CompletionResult{Body: respBody, Usage: usage}, resp.StatusCode, nil
}

// buildImageEditRequest 用共享的 multipart 重组逻辑替换 model 表单字段，
// 并通过文本字段回调捕获首个 prompt（首个 prompt 为空串时后续 prompt 不覆盖捕获值）。
// 错误包装维持 richErrorf(ErrInvalidImageEditBody, ...) 不变，供入口映射 400。
func buildImageEditRequest(model string, reqBody []byte, contentType string) ([]byte, string, string, error) {
	prompt := ""
	promptSeen := false
	body, outContentType, err := rewriteMultipartModelField(model, reqBody, contentType, func(name string, data []byte) {
		if name == "prompt" && !promptSeen {
			prompt = string(data)
			promptSeen = true
		}
	})
	if err != nil {
		return nil, "", "", richErrorf(ErrInvalidImageEditBody, "%v", err)
	}
	return body, outContentType, prompt, nil
}

// estimateImageEditPromptTokens 按表单 prompt 的字符数估算 token：
// 与 proxy 侧 estimateImageInputTokens / 生图 estimateImagePromptTokens 同口径
// （UTF-8 字符数 / 4，向上取整，至少 1）。provider 不能反向 import internal/proxy。
func estimateImageEditPromptTokens(prompt string) int {
	chars := len([]rune(prompt))
	n := (chars + 3) / 4
	if n < 1 {
		n = 1
	}
	return n
}
