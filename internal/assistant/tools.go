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
	"context"
	"encoding/json"
	"strings"

	"trpc.group/trpc-go/trpc-agent-go/tool"
)

// maxToolErrorRunes 是返回给模型的参数错误消息最大字符数。
const maxToolErrorRunes = 512

// NewCatalogTools 为工具目录的每个分组构造一个框架 CallableTool（一组一工具）。
// 模型用 operation 选择组内操作、用 arguments 提供该操作声明的参数；调用经
// BuildInvocation 严格校验后交给 Executor 执行。任何预期失败都作为脱敏结果值返回，
// 从不返回 Go error（避免框架日志/错误路径泄漏内部细节）。
func NewCatalogTools(c *Catalog, e *Executor) []tool.CallableTool {
	if c == nil {
		return nil
	}
	tools := make([]tool.CallableTool, 0, len(c.Groups))
	for _, group := range c.Groups {
		tools = append(tools, newCatalogGroupTool(c, group, e))
	}
	return tools
}

// catalogGroupTool 是单个目录分组对应的框架工具。
type catalogGroupTool struct {
	declaration *tool.Declaration
	catalog     *Catalog
	executor    *Executor
	opIDs       map[string]struct{}
}

// newCatalogGroupTool 构造分组工具及其声明：operation 的 enum 严格按 g.Tools 顺序排列，
// 描述直接使用目录分组描述（已受单组 8 KiB / 整包 32 KiB 预算约束）。
func newCatalogGroupTool(c *Catalog, group Group, e *Executor) *catalogGroupTool {
	operationIDs := make([]any, 0, len(group.Tools))
	opIDs := make(map[string]struct{}, len(group.Tools))
	for _, op := range group.Tools {
		operationIDs = append(operationIDs, op.ID)
		opIDs[op.ID] = struct{}{}
	}
	declaration := &tool.Declaration{
		Name:        c.ToolName(group.Name),
		Description: c.GroupDescription(group),
		InputSchema: &tool.Schema{
			Type:        "object",
			Description: "Select one operation and supply its arguments.",
			Required:    []string{"operation"},
			Properties: map[string]*tool.Schema{
				"operation": {
					Type:        "string",
					Description: "Operation identifier from this tool's description.",
					Enum:        operationIDs,
				},
				"arguments": {
					Type:        "object",
					Description: "Arguments for the selected operation: optional path, query, header and body objects. Required and optional parameter names are described per operation in the tool description.",
				},
			},
			AdditionalProperties: false,
		},
	}
	return &catalogGroupTool{declaration: declaration, catalog: c, executor: e, opIDs: opIDs}
}

// Declaration 返回工具的静态声明。
func (t *catalogGroupTool) Declaration() *tool.Declaration {
	if t == nil {
		return nil
	}
	return t.declaration
}

// Call 解析 {"operation","arguments"}，严格校验并执行请求；返回结果正文对应的 JSON 值
// （非 JSON 正文返回字符串）或稳定的脱敏错误结果值，Go error 恒为 nil。
func (t *catalogGroupTool) Call(ctx context.Context, jsonArgs []byte) (any, error) {
	if t == nil || t.catalog == nil {
		return toolErrorValue("invalid tool invocation"), nil
	}
	operation, arguments, problem := t.parseArguments(jsonArgs)
	if problem != "" {
		return toolErrorValue(problem), nil
	}
	rawArgs, err := json.Marshal(map[string]any{"operation": operation, "arguments": arguments})
	if err != nil {
		return toolErrorValue("invalid arguments"), nil
	}
	inv, err := BuildInvocation(t.catalog, rawArgs)
	if err != nil {
		return toolErrorValue(sanitizedToolError(err)), nil
	}
	if t.executor == nil {
		return toolErrorValue("tool executor is unavailable"), nil
	}
	result := t.executor.Execute(ctx, inv)
	if len(result.Body) == 0 {
		return "", nil
	}
	var value any
	if err := json.Unmarshal(result.Body, &value); err == nil {
		return value, nil
	}
	return string(result.Body), nil
}

// parseArguments 严格解析工具入参：仅允许 operation 与 arguments 两个顶层键，拒绝重复键、
// 未知 operation（含其他分组的 operation）、非对象 arguments 与超限入参。
// 返回的 arguments 缺省为空对象；problem 非空表示应直接返回的工具错误消息。
func (t *catalogGroupTool) parseArguments(jsonArgs []byte) (string, map[string]any, string) {
	if len(jsonArgs) == 0 || len(jsonArgs) > maxToolArgsBytes {
		return "", nil, "invalid arguments"
	}
	root, err := requestDecodeJSON(jsonArgs)
	if err != nil {
		return "", nil, "invalid arguments"
	}
	rootObject, ok := root.(map[string]any)
	if !ok {
		return "", nil, "invalid arguments"
	}
	for _, key := range requestSortedKeys(rootObject) {
		if key != "operation" && key != "arguments" {
			return "", nil, "invalid arguments"
		}
	}
	operationValue, exists := rootObject["operation"]
	if !exists {
		return "", nil, "operation is required"
	}
	operation, ok := operationValue.(string)
	if !ok {
		return "", nil, "operation must be a string"
	}
	if _, known := t.opIDs[operation]; !known {
		return "", nil, "unknown operation"
	}
	arguments := map[string]any{}
	if argumentsValue, hasArguments := rootObject["arguments"]; hasArguments {
		argumentsObject, ok := argumentsValue.(map[string]any)
		if !ok {
			return "", nil, "arguments must be a JSON object"
		}
		arguments = argumentsObject
	}
	return operation, arguments, ""
}

// sanitizedToolError 把严格校验错误转成对模型安全的稳定消息（脱敏 + 限长）。
func sanitizedToolError(err error) string {
	if err == nil {
		return "invalid arguments"
	}
	message := strings.TrimSpace(NewSanitizer().SanitizeText(err.Error()))
	if message == "" {
		return "invalid arguments"
	}
	return truncateRunes(message, maxToolErrorRunes)
}

// toolErrorValue 是返回给模型的稳定错误结果值。
func toolErrorValue(message string) map[string]any {
	return map[string]any{"ok": false, "error": message}
}
