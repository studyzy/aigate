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

// 管理助手数据模型：6 张表（全局配置、会话、运行、会话事件、运行事件、工具审批）。
// 对应 MySQL DDL 见 sql/init.sql 与增量迁移 sql/20261228-admin-assistant.sql。

package model

import (
	"time"

	"gorm.io/gorm"
)

// AssistantConfig 是管理助手的全局配置（单行，id=1）。
// 禁止加 gorm.DeletedAt：单行配置表不参与软删除，关闭助手只置 enabled=false。
// InternalKeyEnc 为内部专用密钥的密文（internal/crypto 格式），只写不直接读回。
type AssistantConfig struct {
	ID                     uint      `gorm:"primaryKey"`
	Enabled                bool      `gorm:"not null;default:false"`
	ServiceModelID         uint      `gorm:"not null;default:0"`
	ReviewerServiceModelID uint      `gorm:"not null;default:0"` // 0 = 复用助手模型
	RiskThreshold          int       `gorm:"not null;default:80"`
	ApprovalTimeoutSeconds int       `gorm:"not null;default:600"`
	InternalKeyID          uint      `gorm:"not null;default:0"`
	InternalKeyEnc         string    `gorm:"type:mediumtext;not null"`
	UpdatedBy              uint      `gorm:"not null;default:0"`
	Version                int       `gorm:"not null;default:0"` // 乐观锁版本号
	CreatedAt              time.Time `gorm:"not null"`
	UpdatedAt              time.Time `gorm:"not null"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (AssistantConfig) TableName() string { return "assistant_config" }

// AssistantSession 是一次助手会话（按管理员归属，软删除）。
// ActiveRunID 是当前活跃运行 ID（空串 = 无活跃运行），其原子抢占与租约解耦见设计 §6.2。
// State 为脱敏后的会话状态 JSON。
type AssistantSession struct {
	ID          string         `gorm:"size:64;primaryKey"`
	AdminUserID uint           `gorm:"not null;default:0;index:idx_assistant_sessions_admin_user_deleted_at,priority:1"`
	Title       string         `gorm:"size:191;not null;default:''"`
	Mode        string         `gorm:"size:16;not null;default:''"` // manual / auto_review / full_auto
	State       string         `gorm:"type:mediumtext;not null"`
	ActiveRunID string         `gorm:"size:64;not null;default:''"`
	CreatedAt   time.Time      `gorm:"not null"`
	UpdatedAt   time.Time      `gorm:"not null"`
	DeletedAt   gorm.DeletedAt `gorm:"not null;default:'1970-01-01 00:00:00';zerovalue:1970-01-01 00:00:00;index:idx_assistant_sessions_admin_user_deleted_at,priority:2"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (AssistantSession) TableName() string { return "assistant_sessions" }

// AssistantRun 是一次会话运行。会话 mode 在运行开始时快照到 ModeSnapshot。
// LeaseUntil 为租约到期时间（持有实例定期续租；过期即视为死运行）。
type AssistantRun struct {
	ID              string     `gorm:"size:64;primaryKey"`
	SessionID       string     `gorm:"size:64;not null;default:'';index:idx_assistant_runs_session_started_at,priority:1"`
	AdminUserID     uint       `gorm:"not null;default:0"`
	ModeSnapshot    string     `gorm:"size:16;not null;default:''"`
	RequestID       string     `gorm:"size:64;not null;default:''"` // 框架 requestID
	Status          string     `gorm:"size:16;not null;default:'';index:idx_assistant_runs_status_lease_until,priority:1"`
	InstanceID      string     `gorm:"size:128;not null;default:''"`
	LeaseUntil      *time.Time `gorm:"column:lease_until;index:idx_assistant_runs_status_lease_until,priority:2"`
	CancelRequested bool       `gorm:"not null;default:false"`
	ErrorCode       string     `gorm:"size:64;not null;default:''"`
	ErrorMessage    string     `gorm:"size:512;not null;default:''"` // 脱敏短文本
	StartedAt       time.Time  `gorm:"not null;index:idx_assistant_runs_session_started_at,priority:2"`
	EndedAt         *time.Time `gorm:"column:ended_at"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (AssistantRun) TableName() string { return "assistant_runs" }

// AssistantSessionEvent 是会话语义的完整有效事件（Event 为脱敏后的 JSON），
// 只追加、按超限裁剪最旧行；禁止加 gorm.DeletedAt。
type AssistantSessionEvent struct {
	ID        uint      `gorm:"primaryKey"`
	SessionID string    `gorm:"size:64;not null;default:'';index:idx_assistant_session_events_session_id"`
	Event     string    `gorm:"type:mediumtext;not null"`
	CreatedAt time.Time `gorm:"not null"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (AssistantSessionEvent) TableName() string { return "assistant_session_events" }

// AssistantRunEvent 是运行期 UI 事件（Payload 为脱敏后的 JSON），用于 SSE 重连回放；
// 一次性明文事件不入表，运行终止后按宽限期清理；禁止加 gorm.DeletedAt。
type AssistantRunEvent struct {
	ID        uint      `gorm:"primaryKey"`
	RunID     string    `gorm:"size:64;not null;default:'';uniqueIndex:uk_assistant_run_events_run_id_seq,priority:1"`
	Seq       int64     `gorm:"not null;default:0;uniqueIndex:uk_assistant_run_events_run_id_seq,priority:2"`
	Payload   string    `gorm:"type:mediumtext;not null"`
	CreatedAt time.Time `gorm:"not null"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (AssistantRunEvent) TableName() string { return "assistant_run_events" }

// AssistantApproval 是一次工具调用审批（按管理员归属）。
// ArgumentsEnc 为待执行期间保存的密文（规范化请求快照 + 管理员填写的秘密字段），
// 执行/拒绝/过期/取消转终态时立即清空。禁止加 gorm.DeletedAt（由清理循环物理删除终态行）。
type AssistantApproval struct {
	ID           string     `gorm:"size:64;primaryKey"`
	SessionID    string     `gorm:"size:64;not null;default:'';index:idx_assistant_approvals_session_status,priority:1"`
	RunID        string     `gorm:"size:64;not null;default:'';index:idx_assistant_approvals_run_id"`
	AdminUserID  uint       `gorm:"not null;default:0;index:idx_assistant_approvals_admin_status_expires,priority:1"`
	ToolCallID   string     `gorm:"size:128;not null;default:''"`
	ToolName     string     `gorm:"size:128;not null;default:''"`
	Operation    string     `gorm:"size:255;not null;default:''"` // 方法 + 模板路径
	ArgsSHA256   string     `gorm:"column:args_sha256;type:char(64);not null;default:''"`
	ArgumentsEnc string     `gorm:"column:arguments_enc;type:longtext;not null"`
	ModeSnapshot string     `gorm:"size:16;not null;default:''"`
	Status       string     `gorm:"size:16;not null;default:'';index:idx_assistant_approvals_admin_status_expires,priority:2;index:idx_assistant_approvals_session_status,priority:2"`
	RiskScore    int        `gorm:"not null;default:0"`
	RiskLevel    string     `gorm:"size:16;not null;default:''"`
	Reason       string     `gorm:"size:512;not null;default:''"` // 脱敏且 ≤ 512 字符
	DecidedBy    string     `gorm:"size:32;not null;default:''"`  // admin:<id> / auto_review / full_auto / system
	HTTPStatus   int        `gorm:"column:http_status;not null;default:0"`
	CreatedAt    time.Time  `gorm:"not null"`
	DecidedAt    *time.Time `gorm:"column:decided_at"`
	ExecutedAt   *time.Time `gorm:"column:executed_at"`
	ExpiresAt    time.Time  `gorm:"not null;index:idx_assistant_approvals_admin_status_expires,priority:3;index:idx_assistant_approvals_expires_at"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (AssistantApproval) TableName() string { return "assistant_approvals" }
