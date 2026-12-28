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

// 本文件实现 Gemini thoughtSignature 在 tool-call id 上的编解码。
// 方案（design §5.2）：
//   - 回给客户端 <baseID>~ts~<base64url 签名>
//   - 回传时拆出签名放进 Part.ThoughtSignature
//   - 发上游前必须剥回 baseID

import (
	"encoding/base64"
	"strings"
)

const (
	// geminiSignatureSeparator 分隔 base id 与签名。
	geminiSignatureSeparator = "_ts_"
	// geminiSkipSignatureValidator 是 Gemini 认可的哨兵：收到它即跳过签名校验，
	// 用于 id 里找不到签名时的降级，而不是报 400。
	geminiSkipSignatureValidator = "skip_thought_signature_validator"
)

// geminiSignatureEncoding 是 id 里签名的编码：base64url 字母表把 '_'(63) 换成 '~'。
// 分隔符含 '_'，若签名仍用含 '_' 的 base64url，长签名内部可能出现 "_ts_"，
// 切分点会落到签名中间，回传上游的是错误字节；换掉 '_' 后签名侧不可能出现分隔符。
var geminiSignatureEncoding = base64.NewEncoding(
	"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-~",
).WithPadding(base64.NoPadding)

// encodeGeminiCallID 把签名编码进 call id；sig 为空时原样返回 baseID。
func encodeGeminiCallID(baseID string, sig []byte) string {
	if len(sig) == 0 {
		return baseID
	}
	return baseID + geminiSignatureSeparator + geminiSignatureEncoding.EncodeToString(sig)
}

// splitGeminiCallID 拆出 base id 与签名；无分隔符或签名解码失败时签名为 nil。
// 从右侧查找分隔符，客户端自行生成的 base 里含分隔符也不会被切错。
func splitGeminiCallID(callID string) (string, []byte) {
	idx := strings.LastIndex(callID, geminiSignatureSeparator)
	if idx < 0 {
		return callID, nil
	}
	base, tail := callID[:idx], callID[idx+len(geminiSignatureSeparator):]
	// 兼容历史 id：旧编码用 base64.RawURLEncoding，签名里可能有 '_'。
	sig, err := geminiSignatureEncoding.DecodeString(tail)
	if err != nil {
		sig, err = base64.RawURLEncoding.DecodeString(tail)
	}
	if err != nil {
		// 有分隔符但尾部不是签名时保留整个 id，避免把 base 无谓截断。
		return callID, nil
	}
	return base, sig
}

// stripGeminiCallID 恒返回不含签名的 base id。
func stripGeminiCallID(callID string) string {
	base, _ := splitGeminiCallID(callID)
	return base
}
