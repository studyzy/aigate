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

package requestlog

import (
	"bytes"
	"encoding/json"
	"errors"
)

// LoadRawConfig 装载请求日志插件的原始配置（与注册表/插件契约相互独立，不依赖其类型）：
//   - inline 为空时返回空对象 "{}"；
//   - inline 非空但不是合法 JSON 对象（首个非空字符不是 '{'）时返回错误。
//
// 返回值恒为合法 JSON 对象，可直接交给 Open 作为 Init 的 raw 参数。
func LoadRawConfig(inline string) (json.RawMessage, error) {
	if inline == "" {
		return json.RawMessage("{}"), nil
	}
	data := []byte(inline)
	if !isJSONObject(data) {
		return nil, errors.New("invalid request log config")
	}
	return json.RawMessage(data), nil
}

// isJSONObject 判断 b 是否为合法 JSON 对象：首个非空字符为 '{' 且整体为合法 JSON。
func isJSONObject(b []byte) bool {
	trimmed := bytes.TrimSpace(b)
	return len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(b)
}
