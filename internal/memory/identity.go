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

package memory

import "context"

// Identity 是 Core 请求的租户与会话隔离标识（随请求体携带）。
// 空 SessionID/TaskID 在请求体中省略；SpaceID 是配置的 service_id，只在
// /v3/skill/conversation/add 显式携带，不自动加到其它端点。
type Identity struct {
	TeamID    string
	UserID    string
	AgentID   string
	SessionID string
	TaskID    string
	SpaceID   string
}

// Binding 是 AIGate API Key 到 Core 身份的映射：MemoryUserID 对应 Core 的 user_id；
// TaskID 可空；Enabled 为 false 时该 key 不注入、不回流。
type Binding struct {
	APIKeyID     uint
	MemoryUserID string
	TeamID       string
	AgentID      string
	TaskID       string
	Enabled      bool
}

// Store 提供绑定快照的全量只读加载接口：BindingEngine 通过 ListBindings 一次载入全部未软删
// 绑定并在进程内提供按键解析；快照、TTL 与并发控制由引擎负责。
type Store interface {
	ListBindings(ctx context.Context) ([]Binding, error)
}

// UserMapping 是 AIGate 用户到 Core 默认身份的映射：当 API Key 没有手工绑定行时，
// 按密钥所属 OwnerUserID 使用对应的三元组自动映射。
type UserMapping struct {
	OwnerUserID  uint
	MemoryUserID string
	TeamID       string
	AgentID      string
}

// UserMappingStore 提供用户级映射的全量只读加载接口；BindingEngine 通过可选配置消费，
// 不向 Store 接口新增方法。
type UserMappingStore interface {
	ListUserMappings(ctx context.Context) ([]UserMapping, error)
}
