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

package jsonx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// AppendTopLevelStringField 在 JSON 对象顶层追加一个字符串字段：
// 仅校验合法性并定位最后的 '}'，其余原始字节（字段顺序、空白、数字格式）逐字保留；
// 顶层 key 已存在、body 为空/非法/非对象或 key 非法时返回错误。
func AppendTopLevelStringField(body []byte, key, value string) ([]byte, error) {
	if len(body) == 0 {
		return nil, errors.New("json body is empty")
	}
	if !json.Valid(body) {
		return nil, errors.New("json body is invalid")
	}
	if key == "" {
		return nil, errors.New("field key must not be empty")
	}
	if !utf8.ValidString(key) || strings.ContainsAny(key, "\"\\") || containsControlChar(key) {
		// 含双引号、反斜杠、控制字符或非 UTF-8 的 key 一律拒绝。
		return nil, fmt.Errorf("invalid field key %q", key)
	}
	quotedKey, err := json.Marshal(key)
	if err != nil {
		return nil, fmt.Errorf("encode field key: %w", err)
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errors.New("json body must be an object")
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, errors.New("json body is invalid")
		}
		name, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("json body is invalid")
		}
		if name == key {
			return nil, fmt.Errorf("field %q already exists", key)
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, errors.New("json body is invalid")
		}
	}

	start := 0
	for start < len(body) && isJSONSpace(body[start]) {
		start++
	}
	end := len(body)
	for end > 0 && isJSONSpace(body[end-1]) {
		end--
	}
	if start >= len(body) || body[start] != '{' || end == 0 || body[end-1] != '}' {
		return nil, errors.New("json body must be an object")
	}
	brace := end - 1
	innerEmpty := len(bytes.TrimSpace(body[start+1:brace])) == 0

	quotedValue, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode field value: %w", err)
	}
	out := make([]byte, 0, len(body)+len(quotedKey)+len(quotedValue)+2)
	out = append(out, body[:brace]...)
	if !innerEmpty {
		out = append(out, ',')
	}
	out = append(out, quotedKey...)
	out = append(out, ':')
	out = append(out, quotedValue...)
	out = append(out, body[brace:]...)
	return out, nil
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func containsControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 {
			return true
		}
	}
	return false
}
