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

// Package agentcontext 按 Agent 身份改写发往上游的提示词上下文。
// 提示词变换是请求体级别（map[string]any）的确定性纯函数；Engine 通过只读快照加载策略，
// 请求路径不访问存储、不依赖 HTTP 层。
package agentcontext

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"aigate/internal/agentua"
)

// Route 标识需要改写提示词的协议入口。
type Route string

// 受支持的协议路由。
const (
	RouteChat      Route = "chat.completions"
	RouteAnthropic Route = "anthropic.messages"
	RouteResponses Route = "responses"
)

// Config 是单条策略的提示词配置。
type Config struct {
	Prompt PromptConfig `json:"prompt"`
}

// PromptConfig 描述 system prompt 与最后一条 user 消息后缀的操作。
type PromptConfig struct {
	System            SystemPromptConfig `json:"system"`
	UserMessageSuffix string             `json:"user_message_suffix,omitempty"`
}

// SystemPromptConfig 描述 system prompt 的处理方式；Mode 缺省归一化为 keep。
type SystemPromptConfig struct {
	Mode string `json:"mode"`
	Text string `json:"text,omitempty"`
}

// system prompt 的四种处理模式。
const (
	ModeKeep    = "keep"
	ModeAppend  = "append"
	ModeReplace = "replace"
	ModeClear   = "clear"
)

// maxAgentIDLen 是归一化 Agent 标识的最大字节数，与 agentua.Parse 的截断长度一致。
const maxAgentIDLen = 64

// ParseConfig 严格解析策略配置 JSON：拒绝未知字段与尾部多余内容，
// 缺省 mode 归一化为 keep，并校验 mode 与 text 的组合。
func ParseConfig(raw string) (Config, error) {
	trimmed := bytes.TrimSpace([]byte(raw))
	if len(trimmed) == 0 {
		return Config{}, errors.New("agent context config must not be empty")
	}
	if trimmed[0] != '{' {
		return Config{}, errors.New("agent context config must be a JSON object")
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("invalid agent context config: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("invalid agent context config: trailing data")
	}
	system := &cfg.Prompt.System
	if system.Mode == "" {
		system.Mode = ModeKeep
	}
	switch system.Mode {
	case ModeKeep, ModeClear:
		if system.Text != "" {
			return Config{}, fmt.Errorf("agent context prompt.system.text must be empty when mode is %s", system.Mode)
		}
	case ModeAppend, ModeReplace:
		if system.Text == "" {
			return Config{}, fmt.Errorf("agent context prompt.system.text must not be empty when mode is %s", system.Mode)
		}
	default:
		return Config{}, fmt.Errorf("agent context prompt.system.mode %q is not supported", system.Mode)
	}
	return cfg, nil
}

// ValidateAgentID 校验管理面写入的 Agent 标识：空串表示全局默认策略；
// 非空时必须是 agentua.Parse 的归一化结果且不超过 64 字节。
func ValidateAgentID(agent string) error {
	if agent == "" {
		return nil
	}
	if len(agent) > maxAgentIDLen {
		return fmt.Errorf("agent must be at most %d bytes", maxAgentIDLen)
	}
	if agentua.Parse(agent) != agent {
		return fmt.Errorf("agent %q is not a normalized agent identifier", agent)
	}
	return nil
}
