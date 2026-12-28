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

// Package assistant 承载管理员对话助手的编排与运行时装配。
//
// 本包基于 trpc-agent-go 构建管理员对话能力；为保持单二进制发布与无 cgo 构建，
// 只允许依赖其白名单子包（runner、agent/llmagent、tool、event、model、model/openai、
// session/noop、plugin/guardrail/approval/review、log）。
// 不得直接导入 server、session/sqlite、session/mysql、plugin/guardrail 聚合包、
// codeexecutor（仅允许被白名单包间接依赖）或 graph/checkpoint/sqlite；
// 其中 sqlite 会引入 cgo 依赖，server 等会引入常驻服务依赖，均为构建门槛禁止项。
package assistant
