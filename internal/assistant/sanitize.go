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

// Package assistant 实现管理助手：会话、审批、工具调用与敏感信息脱敏等核心能力。
package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// sanitizeMarker 是敏感值脱敏后的统一替换标记。
const sanitizeMarker = "[REDACTED]"

// sanitizeSensitiveKeys 是大小写不敏感、仅按对象键精确匹配的敏感键集合。
// 刻意不做子串匹配，避免误伤 prompt_tokens、max_tokens、api_key_prefix 等正常字段。
var sanitizeSensitiveKeys = map[string]struct{}{
	"token":               {},
	"secret":              {},
	"password":            {},
	"smtp_password":       {},
	"oidc_client_secret":  {},
	"new_password":        {},
	"current_password":    {},
	"api_key":             {},
	"api_key_secret":      {},
	"client_secret":       {},
	"access_token":        {},
	"refresh_token":       {},
	"csrf_token":          {},
	"private_key":         {},
	"authorization":       {},
	"cookie":              {},
	"set-cookie":          {},
	"headers":             {},
	"custom_headers":      {},
	"custom_http_headers": {},
	"upstream_headers":    {},
}

// sanitizeTokenPattern 匹配自由文本中已知前缀的凭据（前缀后至少 16 位）。
var sanitizeTokenPattern = regexp.MustCompile(`(sk-ag-|gk-)[A-Za-z0-9_-]{16,}`)

// Sanitizer 是管理助手唯一的脱敏入口：进入模型、会话、审计与日志的内容都经它处理。
type Sanitizer struct{}

// NewSanitizer 返回默认配置的脱敏器。
func NewSanitizer() *Sanitizer { return &Sanitizer{} }

// SanitizeJSON 先解析 JSON、再递归脱敏、最后序列化，输出仍是合法 JSON。
func (s *Sanitizer) SanitizeJSON(data []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("sanitize json: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("sanitize json: unexpected trailing data")
	}
	out, err := json.Marshal(s.SanitizeValue(v))
	if err != nil {
		return nil, fmt.Errorf("sanitize json: %w", err)
	}
	return out, nil
}

// SanitizeValue 递归脱敏任意值并返回新值（不修改入参），绝不原样透传无法识别的类型。
//
// 契约：JSON 风格值（map[string]any / []any / string / 数字 / 布尔 / nil）保持结构与类型；
// 其他可 JSON 序列化的具体类型（map[string]string、[]string、结构体、json.RawMessage 等）
// 先经 JSON 往返规范化为 JSON 风格值再脱敏（数字以 json.Number 保留精度）；无法序列化或
// 无法解析的值（chan、非法 json.RawMessage、普通 []byte 等）按失败关闭替换为 [REDACTED]。
func (s *Sanitizer) SanitizeValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case map[string]any:
		if x == nil {
			return nil
		}
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = s.sanitizeField(k, item)
		}
		return out
	case []any:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = s.SanitizeValue(item)
		}
		return out
	case string:
		return s.SanitizeText(x)
	case bool,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, uintptr,
		float32, float64,
		json.Number:
		return v
	case json.RawMessage:
		normalized, ok := sanitizeNormalize(x)
		if !ok {
			return sanitizeMarker
		}
		return s.SanitizeValue(normalized)
	case []byte:
		// 普通字节串可能承载任意秘密且无从按键名判断，失败关闭。
		return sanitizeMarker
	default:
		normalized, ok := sanitizeNormalize(x)
		if !ok {
			return sanitizeMarker
		}
		return s.SanitizeValue(normalized)
	}
}

// sanitizeNormalize 把非 JSON 风格的具体类型经 JSON 往返规范化为 JSON 风格值。
func sanitizeNormalize(v any) (any, bool) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var normalized any
	if err := dec.Decode(&normalized); err != nil {
		return nil, false
	}
	return normalized, true
}

// sanitizeField 按字段名规则脱敏单个字段：敏感键整体替换，secrets 键只按路径规则替换 value。
func (s *Sanitizer) sanitizeField(key string, v any) any {
	lower := strings.ToLower(key)
	if _, ok := sanitizeSensitiveKeys[lower]; ok {
		return sanitizeMarker
	}
	if lower == "secrets" {
		return s.sanitizeSecrets(v)
	}
	return s.SanitizeValue(v)
}

// sanitizeSecrets 处理 secrets 路径：数组元素只把 value 替换为标记，保留 key 等元数据。
func (s *Sanitizer) sanitizeSecrets(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = s.sanitizeSecretEntry(item)
		}
		return out
	case map[string]any:
		return s.sanitizeSecretEntry(x)
	default:
		// 非预期结构（如标量秘密）整体脱敏，避免泄漏。
		return sanitizeMarker
	}
}

// sanitizeSecretEntry 脱敏单个 secrets 元素：value 字段替换为标记，其余字段照常递归。
func (s *Sanitizer) sanitizeSecretEntry(v any) any {
	entry, ok := v.(map[string]any)
	if !ok {
		return sanitizeMarker
	}
	out := make(map[string]any, len(entry))
	for k, item := range entry {
		if strings.EqualFold(k, "value") {
			out[k] = sanitizeMarker
			continue
		}
		out[k] = s.sanitizeField(k, item)
	}
	return out
}

// SanitizeText 按文本策略脱敏自由文本：替换匹配已知前缀的凭据 token。
func (s *Sanitizer) SanitizeText(text string) string {
	return sanitizeTokenPattern.ReplaceAllString(text, sanitizeMarker)
}

// IsSecretField 判断单个字段名或路径是否属于秘密字段：精确敏感键，或
// secrets[].value / credentials[].secrets[].value 路径；供工具层拒绝模型提供秘密字段、
// 构造秘密输入字段列表。
func IsSecretField(path string) bool {
	segs := sanitizePathSegments(path)
	if len(segs) == 0 {
		return false
	}
	if segs[len(segs)-1] == "value" && len(segs) >= 2 && segs[len(segs)-2] == "secrets" {
		return true
	}
	for _, seg := range segs {
		if _, ok := sanitizeSensitiveKeys[seg]; ok {
			return true
		}
	}
	return false
}

// sanitizePathSegments 把字段路径拆成小写段名，去掉数组下标（[] / [0]）等纯数字段。
func sanitizePathSegments(path string) []string {
	path = strings.ToLower(strings.TrimSpace(path))
	raw := strings.FieldsFunc(path, func(r rune) bool {
		return r == '.' || r == '/' || r == '[' || r == ']'
	})
	segs := make([]string, 0, len(raw))
	for _, seg := range raw {
		seg = strings.TrimSpace(seg)
		if seg == "" || sanitizeIsDigits(seg) {
			continue
		}
		segs = append(segs, seg)
	}
	return segs
}

// sanitizeIsDigits 判断字符串是否为非空纯数字（路径中的数组下标）。
func sanitizeIsDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
