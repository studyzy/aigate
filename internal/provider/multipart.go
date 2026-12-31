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

// 本文件提供 multipart/form-data 请求体的通用重组：按入站 boundary 顺序遍历 parts，
// 保留每个 part 的 MIMEHeader 与原始字节，仅替换 model 表单字段值；
// 供图片编辑与音频转写等 OpenAI 兼容 multipart 协议复用。

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
)

// ErrInvalidMultipartBody 表示请求体不是合法的 multipart 表单（调用方映射 400）。
var ErrInvalidMultipartBody = errors.New("invalid multipart request body")

// rewriteMultipartModelField 用入站 boundary 顺序遍历 parts，重组出仅替换 model 表单字段的
// multipart 请求体，返回新 body 与带新 boundary 的 Content-Type。
//   - 保留每个 part 的 MIMEHeader 与原始字节、字段顺序不变；
//   - 拒绝文件型 model、重复 model、截断/缺收尾 boundary 与空 body；
//   - onTextField 仅对非 model 文本表单 part 回调（文件 part 不回调）；
//   - 文本 part 在需要回调时用 io.ReadAll 捕获（体积小且受请求总上限约束），
//     其余 part 一律 io.Copy 流式写出，不缓存独立字节副本。
func rewriteMultipartModelField(
	model string,
	reqBody []byte,
	contentType string,
	onTextField func(name string, data []byte),
) (body []byte, outContentType string, err error) {
	_, params, parseErr := mime.ParseMediaType(contentType)
	if parseErr != nil || params["boundary"] == "" {
		return nil, "", richErrorf(ErrInvalidMultipartBody, "multipart request must declare a boundary")
	}
	boundary := params["boundary"]
	if len(reqBody) == 0 {
		return nil, "", richErrorf(ErrInvalidMultipartBody, "multipart request body is empty")
	}
	if !hasClosingMultipartBoundary(reqBody, boundary) {
		return nil, "", richErrorf(ErrInvalidMultipartBody, "multipart request body is missing its closing boundary")
	}
	reader := multipart.NewReader(bytes.NewReader(reqBody), boundary)
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	modelSeen := false
	for {
		part, err := reader.NextPart()
		// 只把裸 io.EOF 当作正常结束：multipart 包装的 EOF 表示截断。
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", richErrorf(ErrInvalidMultipartBody, "invalid multipart request: %v", err)
		}
		name := part.FormName()
		if name == "model" {
			if part.FileName() != "" {
				return nil, "", richErrorf(ErrInvalidMultipartBody, "multipart model field must be a form field")
			}
			if modelSeen {
				return nil, "", richErrorf(ErrInvalidMultipartBody, "multipart request contains duplicate model fields")
			}
			if _, err := io.Copy(io.Discard, part); err != nil {
				return nil, "", richErrorf(ErrInvalidMultipartBody, "read multipart model field: %v", err)
			}
			field, err := writer.CreateFormField("model")
			if err != nil {
				return nil, "", richErrorf(ErrInvalidMultipartBody, "create model form field: %v", err)
			}
			if _, err := io.WriteString(field, model); err != nil {
				return nil, "", richErrorf(ErrInvalidMultipartBody, "write model form field: %v", err)
			}
			modelSeen = true
			continue
		}
		// 原样保留 part 的全部头（Content-Disposition 的 name/filename、Content-Type 等）。
		header := make(textproto.MIMEHeader, len(part.Header))
		for k, v := range part.Header {
			header[k] = append([]string(nil), v...)
		}
		dst, err := writer.CreatePart(header)
		if err != nil {
			return nil, "", richErrorf(ErrInvalidMultipartBody, "create multipart part: %v", err)
		}
		if onTextField != nil && name != "" && part.FileName() == "" {
			data, err := io.ReadAll(part)
			if err != nil {
				return nil, "", richErrorf(ErrInvalidMultipartBody, "read multipart text field: %v", err)
			}
			if _, err := dst.Write(data); err != nil {
				return nil, "", richErrorf(ErrInvalidMultipartBody, "write multipart text field: %v", err)
			}
			onTextField(name, data)
			continue
		}
		if _, err := io.Copy(dst, part); err != nil {
			return nil, "", richErrorf(ErrInvalidMultipartBody, "copy multipart part: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", richErrorf(ErrInvalidMultipartBody, "close multipart writer: %v", err)
	}
	return buf.Bytes(), writer.FormDataContentType(), nil
}

// hasClosingMultipartBoundary 在遍历前校验原始 body 存在收尾定界行 `--<boundary>--`
// （允许其后的 CRLF/LWSP 尾部空白，其前必须是换行或 body 起点；零拷贝切片，不转 string），
// 防止截断请求被 writer.Close() 补齐收尾定界后静默发给上游。
func hasClosingMultipartBoundary(body []byte, boundary string) bool {
	delimiter := []byte("--" + boundary + "--")
	trimmed := bytes.TrimRight(body, " \t\r\n")
	if len(trimmed) < len(delimiter) || !bytes.HasSuffix(trimmed, delimiter) {
		return false
	}
	rest := trimmed[:len(trimmed)-len(delimiter)]
	return len(rest) == 0 || rest[len(rest)-1] == '\n'
}
