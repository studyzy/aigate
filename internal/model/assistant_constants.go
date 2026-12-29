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

// 管理助手共享常量：会话模式、运行/审批状态、审计资源与动作、错误码与资源保留上限。
// 数据层用于状态校验与条件更新，任务 9/10/11/13 消费同一组取值，避免各处散落字符串字面量。
// 审计资源/动作常量放这里（数据层），使 internal/admin 与 internal/assistant 可共享同一份定义。

package model

import "time"

// 会话模式（assistant_sessions.mode 与 assistant_runs.mode_snapshot 的取值）。
const (
	// AssistantModeManual 每个写操作/敏感读都需管理员在审批卡片确认。
	AssistantModeManual = "manual"
	// AssistantModeAutoReview 由审查模型按风险阈值自动批准或拒绝。
	AssistantModeAutoReview = "auto_review"
	// AssistantModeFullAuto 自动批准所有写操作（仍写审批记录）。
	AssistantModeFullAuto = "full_auto"
)

// 运行状态（assistant_runs.status 的取值）。
const (
	// AssistantRunStatusRunning 运行中（持有实例续租 lease_until）。
	AssistantRunStatusRunning = "running"
	// AssistantRunStatusWaitingApproval 等待管理员/审查器作出审批决定。
	AssistantRunStatusWaitingApproval = "waiting_approval"
	// AssistantRunStatusCompleted 正常结束。
	AssistantRunStatusCompleted = "completed"
	// AssistantRunStatusFailed 失败（error_code/error_message 记录原因）。
	AssistantRunStatusFailed = "failed"
	// AssistantRunStatusCancelled 用户显式取消。
	AssistantRunStatusCancelled = "cancelled"
	// AssistantRunStatusAborted 租约过期（实例崩溃/重启）或会话被删除导致的中止。
	AssistantRunStatusAborted = "aborted"
)

// 审批状态（assistant_approvals.status 的取值）。
const (
	// AssistantApprovalStatusPending 待管理员/审查器决策。
	AssistantApprovalStatusPending = "pending"
	// AssistantApprovalStatusApproved 已批准，等待运行实例 claim 执行。
	AssistantApprovalStatusApproved = "approved"
	// AssistantApprovalStatusDenied 已拒绝。
	AssistantApprovalStatusDenied = "denied"
	// AssistantApprovalStatusExpired 超时未决策。
	AssistantApprovalStatusExpired = "expired"
	// AssistantApprovalStatusCancelled 运行取消/结束导致取消。
	AssistantApprovalStatusCancelled = "cancelled"
	// AssistantApprovalStatusExecuting 已被唯一一次 claim，正在执行。
	AssistantApprovalStatusExecuting = "executing"
	// AssistantApprovalStatusExecuted 执行成功（http_status 记录工具结果状态码）。
	AssistantApprovalStatusExecuted = "executed"
	// AssistantApprovalStatusFailed 执行失败或执行中断。
	AssistantApprovalStatusFailed = "failed"
	// AssistantApprovalStatusAborted 已批准但未被执行（运行已死/取消/过期）。
	AssistantApprovalStatusAborted = "aborted"
)

// 审批决定者（assistant_approvals.decided_by 的取值/前缀）。
const (
	// AssistantDecidedByAdminPrefix 管理员决策的值前缀，完整值为 "admin:<id>"。
	AssistantDecidedByAdminPrefix = "admin:"
	// AssistantDecidedByAutoReview 审查模型自动决策。
	AssistantDecidedByAutoReview = "auto_review"
	// AssistantDecidedByFullAuto 完全放行模式的自动批准。
	AssistantDecidedByFullAuto = "full_auto"
	// AssistantDecidedBySystem 系统清理（过期/取消/中止）。
	AssistantDecidedBySystem = "system"
)

// 管理助手审计资源类型（admin_audit_logs.resource_type）。
const (
	// AuditResourceAssistantToolInvocation 每次工具调用（读/写/敏感读/被拒/失败）的台账。
	AuditResourceAssistantToolInvocation = "assistant_tool_invocation"
	// AuditResourceAssistantConfig 助手配置保存的审计。
	AuditResourceAssistantConfig = "assistant_config"
	// AuditResourceAssistantSession 会话增删改的审计。
	AuditResourceAssistantSession = "assistant_session"
	// AuditResourceAssistantApproval 审批决策的审计。
	AuditResourceAssistantApproval = "assistant_approval"
)

// 管理助手审计动作（admin_audit_logs.action）。
const (
	// AuditActionAssistantInvoke 工具调用台账的动作值（配合 AuditResourceAssistantToolInvocation）。
	AuditActionAssistantInvoke = "invoke"
)

// 运行 error_code 取值（脱敏短文本，供界面与日志使用）。
const (
	// AssistantErrorCodeLeaseExpired 租约过期，运行被判定为死运行并中止。
	AssistantErrorCodeLeaseExpired = "lease_expired"
	// AssistantErrorCodeSessionDeleted 会话被删除导致运行中止。
	AssistantErrorCodeSessionDeleted = "session_deleted"
)

// 管理助手资源上限与保留策略（对应设计 §6.10，写入常量便于测试与跨层复用）。
const (
	// AssistantRunLease 运行租约时长；持有实例每 15 秒续租一次。
	AssistantRunLease = 60 * time.Second
	// AssistantSessionEventLimit 每个会话保留的完整有效事件条数上限，超出裁掉最旧行。
	AssistantSessionEventLimit = 500
	// AssistantApprovalDefaultTimeout 审批默认超时（配置项缺省值）。
	AssistantApprovalDefaultTimeout = 600 * time.Second
	// AssistantDeletedSessionRetention 软删会话的保留时长，超过后物理删除并级联清理。
	AssistantDeletedSessionRetention = 30 * 24 * time.Hour
	// AssistantApprovalRetention 终态审批的保留时长，超过后删除。
	AssistantApprovalRetention = 90 * 24 * time.Hour
	// AssistantRunEventGrace 运行终止后运行事件（SSE 回放）的宽限期，超过后清理。
	AssistantRunEventGrace = time.Hour
)

// assistantActiveRunStatuses 是「活跃运行」的状态集合（可被租约回收、可抢占判定）。
var assistantActiveRunStatuses = []string{
	AssistantRunStatusRunning,
	AssistantRunStatusWaitingApproval,
}

// assistantTerminalRunStatuses 是运行终态集合。
var assistantTerminalRunStatuses = []string{
	AssistantRunStatusCompleted,
	AssistantRunStatusFailed,
	AssistantRunStatusCancelled,
	AssistantRunStatusAborted,
}

// assistantApprovalTerminalStatuses 是审批终态集合（转终态时密文必须已清空）。
var assistantApprovalTerminalStatuses = []string{
	AssistantApprovalStatusDenied,
	AssistantApprovalStatusExpired,
	AssistantApprovalStatusCancelled,
	AssistantApprovalStatusExecuted,
	AssistantApprovalStatusFailed,
	AssistantApprovalStatusAborted,
}

// assistantApprovalStatuses 是全部合法审批状态，用于创建时校验。
var assistantApprovalStatuses = map[string]struct{}{
	AssistantApprovalStatusPending:   {},
	AssistantApprovalStatusApproved:  {},
	AssistantApprovalStatusDenied:    {},
	AssistantApprovalStatusExpired:   {},
	AssistantApprovalStatusCancelled: {},
	AssistantApprovalStatusExecuting: {},
	AssistantApprovalStatusExecuted:  {},
	AssistantApprovalStatusFailed:    {},
	AssistantApprovalStatusAborted:   {},
}

// assistantSessionModes 是全部合法会话模式。
var assistantSessionModes = map[string]struct{}{
	AssistantModeManual:     {},
	AssistantModeAutoReview: {},
	AssistantModeFullAuto:   {},
}

// assistantSessionDeletedAtSentinel 是 assistant_sessions.deleted_at 未删除行的哨兵值文本，
// 与 GORM 模型 zerovalue 标签及 MySQL DDL 默认值保持一致。
const assistantSessionDeletedAtSentinel = "1970-01-01 00:00:00"
