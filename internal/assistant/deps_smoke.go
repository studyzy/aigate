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

package assistant

import (
	"trpc.group/trpc-go/trpc-agent-go/agent/llmagent"
	"trpc.group/trpc-go/trpc-agent-go/event"
	"trpc.group/trpc-go/trpc-agent-go/log"
	"trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/model/openai"
	"trpc.group/trpc-go/trpc-agent-go/plugin/guardrail/approval/review"
	"trpc.group/trpc-go/trpc-agent-go/runner"
	"trpc.group/trpc-go/trpc-agent-go/session/noop"
	"trpc.group/trpc-go/trpc-agent-go/tool"
)

// 编译期冒烟：只引用白名单子包的符号，确保 go.mod 保留 trpc-agent-go 为直接依赖，
// 且依赖闭包不含 cgo 或服务端相关包。后续任务接入真实编排后可以删除这些占位引用。
var (
	_ = runner.NewRunner
	_ = llmagent.New
	_ tool.Tool
	_ = event.Event{}
	_ model.Model
	_            = openai.New
	_            = noop.NewService
	_            = review.New
	_ log.Logger = log.Default
)
