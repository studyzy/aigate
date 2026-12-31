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

// 审批闸门插件：框架 BeforeTool 回调。按权威目录分类与运行模式快照把写/敏感读交给
// ApprovalService；批准时把一次性授权 ID 注入 context，拒绝时以受控英文文本作为
// CustomResult 返回（绝不返回含内部细节的 Go error，也不把参数/密钥写给模型或日志）。
// 读（非敏感）直接放行；参数解析失败返回 nil 交给工具 Call 校验并记台账，不批准任何请求。

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"trpc.group/trpc-go/trpc-agent-go/plugin"
	"trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/tencentcloud/aigate/internal/logger"
)

// GatePluginName 是闸门插件在框架 Runner 中的稳定唯一名称。
const GatePluginName = "assistant-approval-gate"

// GateDeps 是闸门插件依赖。
type GateDeps struct {
	Catalog   *Catalog
	Approvals *ApprovalService
	Executor  *Executor
	Sanitizer *Sanitizer
}

// GatePlugin 实现框架 plugin.Plugin 的审批闸门。
type GatePlugin struct {
	catalog   *Catalog
	approvals *ApprovalService
	executor  *Executor
	sanitizer *Sanitizer
}

// NewGatePlugin 构造闸门插件；Sanitizer 缺省回填默认脱敏器。
func NewGatePlugin(d GateDeps) *GatePlugin {
	sanitizer := d.Sanitizer
	if sanitizer == nil {
		sanitizer = NewSanitizer()
	}
	return &GatePlugin{
		catalog:   d.Catalog,
		approvals: d.Approvals,
		executor:  d.Executor,
		sanitizer: sanitizer,
	}
}

// Name 返回闸门插件名称。
func (g *GatePlugin) Name() string { return GatePluginName }

// Register 向 Runner 注册 BeforeTool 回调；nil Registry 安全跳过。
func (g *GatePlugin) Register(r *plugin.Registry) {
	if g == nil || r == nil {
		return
	}
	r.BeforeTool(g.BeforeTool)
}

// BeforeTool 是框架 BeforeTool 回调实现（同时导出便于独立测试）：
//   - 缺运行上下文/模式非法 → CustomResult 受控拒绝；
//   - 读（非敏感，含文件输出读）→ 返回 nil 放行；
//   - 写/敏感读 → 经 ApprovalService.Request 决策；批准则注入授权 context，拒绝则受控文本；
//   - 参数包装解析或 BuildInvocation 失败 → 返回 nil 交给工具 Call 校验/记录 invalid_arguments。
//
// 返回值 Go error 恒为 nil。
func (g *GatePlugin) BeforeTool(ctx context.Context, args *tool.BeforeToolArgs) (*tool.BeforeToolResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if g == nil || args == nil {
		return gateDeniedResult(approvalGateNotConfigured), nil
	}
	info, ok := RunInfoFrom(ctx)
	if !ok || info.AdminID == 0 || info.RunID == "" || info.SessionID == "" || !validApprovalMode(info.Mode) {
		return gateDeniedResult(approvalGateRunContextMissing), nil
	}
	if g.catalog == nil {
		logger.WarnContext(ctx, "assistant approval gate is not configured", "run_id", info.RunID, "session_id", info.SessionID)
		return gateDeniedResult(approvalGateNotConfigured), nil
	}
	inv := g.parseInvocation(args)
	if inv == nil {
		// 参数/操作无效：不批准也不自定义拒绝，交给工具 Call 做严格校验与失败审计。
		return nil, nil
	}
	meta, ok := g.catalog.Ops[inv.Op.ID]
	if !ok {
		return nil, nil
	}
	if args.ToolName != "" && g.catalog.ToolName(meta.Group) != args.ToolName {
		// 工具名与操作所属分组不一致：让工具 Call 按 unknown_operation 处理。
		return nil, nil
	}
	if meta.ReadOnly && !meta.SensitiveRead {
		return nil, nil
	}
	if g.approvals == nil {
		logger.WarnContext(ctx, "assistant approval gate is not configured", "run_id", info.RunID, "operation", meta.ID)
		if g.executor != nil {
			g.executor.RecordRejection(ctx, inv, ApprovalAuditOutcomeDenied, "")
		}
		return gateDeniedResult(approvalGateNotConfigured), nil
	}
	toolCallID := strings.TrimSpace(args.ToolCallID)
	if toolCallID == "" {
		if id, ok := tool.ToolCallIDFromContext(ctx); ok {
			toolCallID = id
		}
	}
	result, err := g.approvals.Request(ctx, inv, info.Mode, toolCallID)
	if err != nil {
		message := approvalMessageGateUnavailable
		if errors.Is(err, ErrApprovalTooLarge) {
			message = approvalMessageTooLarge
		}
		logger.WarnContext(ctx, "assistant approval request failed",
			"run_id", info.RunID, "session_id", info.SessionID, "operation", meta.ID)
		if g.executor != nil {
			g.executor.RecordRejection(ctx, inv, ApprovalAuditOutcomeDenied, "")
		}
		return gateDeniedResult(message), nil
	}
	if result.Approved && strings.TrimSpace(result.ApprovalID) != "" {
		return &tool.BeforeToolResult{Context: WithApprovalGrant(ctx, result.ApprovalID)}, nil
	}
	message := strings.TrimSpace(result.Message)
	if message == "" {
		if result.Denied {
			message = approvalGateDeniedFallback
		} else {
			message = approvalMessageGateUnavailable
		}
	}
	return gateDeniedResult(message), nil
}

// gateDeniedResult 构造受控 CustomResult 拒绝结果（不执行工具）。
func gateDeniedResult(message string) *tool.BeforeToolResult {
	return &tool.BeforeToolResult{CustomResult: message, SkipStateDelta: true}
}

// parseInvocation 严格解析模型工具入包（{"operation","arguments"}），拒绝未知顶层字段、
// 非对象 arguments 或非法调用；解析通过后构造规范化 Invocation。任何失败返回 nil。
func (g *GatePlugin) parseInvocation(args *tool.BeforeToolArgs) *Invocation {
	if args == nil || g.catalog == nil || len(args.Arguments) == 0 || len(args.Arguments) > maxToolArgsBytes {
		return nil
	}
	root, err := requestDecodeJSON(args.Arguments)
	if err != nil {
		return nil
	}
	rootObject, ok := root.(map[string]any)
	if !ok {
		return nil
	}
	for _, key := range requestSortedKeys(rootObject) {
		if key != "operation" && key != "arguments" {
			return nil
		}
	}
	operationValue, exists := rootObject["operation"]
	if !exists {
		return nil
	}
	operation, ok := operationValue.(string)
	if !ok || operation == "" {
		return nil
	}
	arguments := map[string]any{}
	if argumentsValue, hasArguments := rootObject["arguments"]; hasArguments {
		parsed, ok := argumentsValue.(map[string]any)
		if !ok {
			return nil
		}
		arguments = parsed
	}
	rawArgs, err := json.Marshal(map[string]any{"operation": operation, "arguments": arguments})
	if err != nil {
		return nil
	}
	inv, err := BuildInvocation(g.catalog, rawArgs)
	if err != nil {
		return nil
	}
	return inv
}
