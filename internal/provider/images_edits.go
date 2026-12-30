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
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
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

// buildImageEditRequest 用入站 boundary 顺序遍历 parts，重组出仅替换 model 表单字段的
// multipart 请求体，返回新 body、带新 boundary 的 Content-Type 与捕获到的首个文本 prompt。
// 文本 prompt part 用 io.ReadAll 捕获（体积小且受请求总上限约束），文件 part 一律 io.Copy
// 流式写出，不缓存独立字节副本。
func buildImageEditRequest(model string, reqBody []byte, contentType string) ([]byte, string, string, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || params["boundary"] == "" {
		return nil, "", "", richErrorf(ErrInvalidImageEditBody, "image edit request must declare a multipart boundary")
	}
	boundary := params["boundary"]
	if !hasClosingImageEditBoundary(reqBody, boundary) {
		return nil, "", "", richErrorf(ErrInvalidImageEditBody, "image edit multipart body is missing its closing boundary")
	}
	reader := multipart.NewReader(bytes.NewReader(reqBody), boundary)
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	prompt := ""
	promptSeen := false
	for {
		part, err := reader.NextPart()
		// 只把裸 io.EOF 当作正常结束：multipart 包装的 EOF 表示截断。
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", "", richErrorf(ErrInvalidImageEditBody, "invalid multipart image edit request: %v", err)
		}
		name := part.FormName()
		if name == "model" {
			if part.FileName() != "" {
				return nil, "", "", richErrorf(ErrInvalidImageEditBody, "image edit model field must be a form field")
			}
			if _, err := io.Copy(io.Discard, part); err != nil {
				return nil, "", "", richErrorf(ErrInvalidImageEditBody, "read image edit model field: %v", err)
			}
			field, err := writer.CreateFormField("model")
			if err != nil {
				return nil, "", "", richErrorf(ErrInvalidImageEditBody, "create model form field: %v", err)
			}
			if _, err := io.WriteString(field, model); err != nil {
				return nil, "", "", richErrorf(ErrInvalidImageEditBody, "write model form field: %v", err)
			}
			continue
		}
		// 原样保留 part 的全部头（Content-Disposition 的 name/filename、Content-Type 等）。
		header := make(textproto.MIMEHeader, len(part.Header))
		for k, v := range part.Header {
			header[k] = append([]string(nil), v...)
		}
		dst, err := writer.CreatePart(header)
		if err != nil {
			return nil, "", "", richErrorf(ErrInvalidImageEditBody, "create multipart part: %v", err)
		}
		if part.FileName() == "" && name == "prompt" && !promptSeen {
			data, err := io.ReadAll(part)
			if err != nil {
				return nil, "", "", richErrorf(ErrInvalidImageEditBody, "read prompt field: %v", err)
			}
			if _, err := dst.Write(data); err != nil {
				return nil, "", "", richErrorf(ErrInvalidImageEditBody, "write prompt field: %v", err)
			}
			prompt = string(data)
			promptSeen = true
			continue
		}
		if _, err := io.Copy(dst, part); err != nil {
			return nil, "", "", richErrorf(ErrInvalidImageEditBody, "copy multipart part: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", "", richErrorf(ErrInvalidImageEditBody, "close multipart writer: %v", err)
	}
	return buf.Bytes(), writer.FormDataContentType(), prompt, nil
}

// hasClosingImageEditBoundary 在遍历前校验原始 body 存在收尾定界行 `--<boundary>--`
// （允许其后的 CRLF/LWSP 尾部空白，其前必须是换行或 body 起点；零拷贝切片，不转 string），
// 防止截断请求被 writer.Close() 补齐收尾定界后静默发给上游。
func hasClosingImageEditBoundary(body []byte, boundary string) bool {
	delimiter := []byte("--" + boundary + "--")
	trimmed := bytes.TrimRight(body, " \t\r\n")
	if len(trimmed) < len(delimiter) || !bytes.HasSuffix(trimmed, delimiter) {
		return false
	}
	rest := trimmed[:len(trimmed)-len(delimiter)]
	return len(rest) == 0 || rest[len(rest)-1] == '\n'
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
