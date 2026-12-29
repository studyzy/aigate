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

package agentua

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// MaxAgentProfiles 是 Agent 图标配置的最大条数。
const MaxAgentProfiles = 200

const (
	maxIconBase64Chars   = 43000
	maxIconDecodedBytes  = 32 * 1024
	maxBuiltinIconSuffix = 40

	builtinIconPrefix = "builtin:"
	pngDataURIPrefix  = "data:image/png;base64,"
)

// pngSignature 是 PNG 文件的 8 字节魔数。
var pngSignature = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

// Profile 是一个 Agent 的展示名称与图标配置。
// Name 必须是规范化 Agent 标识；Icon 为空串、builtin:<id> 或 PNG data URI。
type Profile struct {
	Name string `json:"name"`
	Icon string `json:"icon"`
}

// DecodeProfiles 解析并校验 JSON 数组形式的 Agent 图标配置；
// 每项必须显式携带 icon 键且为字符串（值允许为空串，不可缺失或为 null）。
// 非数组或 null 报 "agent_profiles must be a JSON array"，其余错误均以 agent_profiles 为前缀。
func DecodeProfiles(raw []byte) ([]Profile, error) {
	var raws []json.RawMessage
	if err := json.Unmarshal(raw, &raws); err != nil || raws == nil {
		return nil, errors.New("agent_profiles must be a JSON array")
	}
	items := make([]Profile, 0, len(raws))
	for i, item := range raws {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(item, &fields); err != nil {
			return nil, fmt.Errorf("agent_profiles[%d]: %w", i, err)
		}
		rawIcon, ok := fields["icon"]
		if !ok || string(bytes.TrimSpace(rawIcon)) == "null" {
			return nil, fmt.Errorf("agent_profiles[%d].icon is required and must be a string", i)
		}
		var p Profile
		dec := json.NewDecoder(bytes.NewReader(item))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return nil, fmt.Errorf("agent_profiles[%d]: %w", i, err)
		}
		items = append(items, p)
	}
	if err := ValidateProfiles(items); err != nil {
		if strings.HasPrefix(err.Error(), "agent_profiles") {
			return nil, err
		}
		return nil, fmt.Errorf("agent_profiles: %w", err)
	}
	return items, nil
}

// ValidateProfiles 校验 Agent 图标配置的条数上限、Name 规范化与唯一性以及 Icon 白名单。
// Icon 允许为空串（由上层存储前决定是否过滤）。
func ValidateProfiles(items []Profile) error {
	if len(items) > MaxAgentProfiles {
		return fmt.Errorf("agent_profiles must contain at most %d items", MaxAgentProfiles)
	}
	seen := make(map[string]bool, len(items))
	for i, p := range items {
		if p.Name == "" || CanonicalName(p.Name) != p.Name {
			return fmt.Errorf("agent_profiles[%d].name must be a non-empty canonical agent name", i)
		}
		if seen[p.Name] {
			return fmt.Errorf("agent_profiles[%d].name duplicates agent name %q", i, p.Name)
		}
		seen[p.Name] = true
		if err := validateProfileIcon(fmt.Sprintf("agent_profiles[%d].icon", i), p.Icon); err != nil {
			return err
		}
	}
	return nil
}

// validateProfileIcon 校验单个 Icon 字段，label 形如 agent_profiles[0].icon。
func validateProfileIcon(label, icon string) error {
	if icon == "" {
		return nil
	}
	if strings.HasPrefix(icon, builtinIconPrefix) {
		suffix := strings.TrimPrefix(icon, builtinIconPrefix)
		if len(suffix) < 1 || len(suffix) > maxBuiltinIconSuffix {
			return fmt.Errorf("%s builtin icon suffix length must be between 1 and %d", label, maxBuiltinIconSuffix)
		}
		for i := 0; i < len(suffix); i++ {
			c := suffix[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return fmt.Errorf("%s builtin icon suffix must only contain [a-z0-9-]", label)
			}
		}
		return nil
	}
	if strings.HasPrefix(icon, pngDataURIPrefix) {
		b64 := strings.TrimPrefix(icon, pngDataURIPrefix)
		if len(b64) > maxIconBase64Chars {
			return fmt.Errorf("%s base64 data must be at most %d characters", label, maxIconBase64Chars)
		}
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return fmt.Errorf("%s must be valid base64-encoded PNG data", label)
		}
		if len(decoded) < len(pngSignature) || len(decoded) > maxIconDecodedBytes {
			return fmt.Errorf("%s decoded PNG size must be between %d and %d bytes", label, len(pngSignature), maxIconDecodedBytes)
		}
		if !bytes.Equal(decoded[:len(pngSignature)], pngSignature) {
			return fmt.Errorf("%s decoded data must start with PNG magic bytes", label)
		}
		return nil
	}
	return fmt.Errorf("%s must be empty, a builtin:<name> id, or a PNG data URI", label)
}
