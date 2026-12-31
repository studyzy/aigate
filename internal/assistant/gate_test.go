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

package assistant_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"trpc.group/trpc-go/trpc-agent-go/plugin/guardrail/approval/review"
	"trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/model"
)

// approvalTestGateResult 是一次闸门回调结果。
type approvalTestGateResult struct {
	Result *tool.BeforeToolResult
	Err    error
}

func approvalTestGate(env *approvalTestEnv) *assistant.GatePlugin {
	return assistant.NewGatePlugin(assistant.GateDeps{
		Catalog: env.cat, Approvals: env.service, Executor: env.executor, Sanitizer: env.sanitizer,
	})
}

func approvalTestGateArgs(env *approvalTestEnv, rawArgs, toolName, toolCallID string) *tool.BeforeToolArgs {
	return &tool.BeforeToolArgs{
		ToolCallID: toolCallID,
		ToolName:   toolName,
		Arguments:  []byte(rawArgs),
	}
}

func startGate(gate *assistant.GatePlugin, ctx context.Context, args *tool.BeforeToolArgs) <-chan approvalTestGateResult {
	ch := make(chan approvalTestGateResult, 1)
	go func() {
		res, err := gate.BeforeTool(ctx, args)
		ch <- approvalTestGateResult{Result: res, Err: err}
	}()
	return ch
}

func waitGateResult(t *testing.T, ch <-chan approvalTestGateResult, timeout time.Duration) approvalTestGateResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(timeout):
		t.Fatalf("等待闸门结果超时")
		return approvalTestGateResult{}
	}
}

func assertGateStillWaiting(t *testing.T, ch <-chan approvalTestGateResult, duration time.Duration) {
	t.Helper()
	select {
	case res := <-ch:
		t.Fatalf("闸门不应提前返回: %+v err=%v", res.Result, res.Err)
	case <-time.After(duration):
	}
}

// TestGateReadOnlyAllowsSensitiveAndWriteRequireApproval 覆盖：读直接放行；敏感读与写经审批后授权执行。
func TestGateReadOnlyAllowsSensitiveAndWriteRequireApproval(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	gate := approvalTestGate(env)
	ctx := env.ctx()

	// 读（非敏感）直接放行。
	readArgs := `{"operation":"get_item","arguments":{"path":{"id":1}}}`
	res, err := gate.BeforeTool(ctx, approvalTestGateArgs(env, readArgs, env.cat.ToolName("items"), "tc-read"))
	if err != nil || res != nil {
		t.Fatalf("只读操作应放行(nil,nil): res=%+v err=%v", res, err)
	}
	if len(env.approvals(t)) != 0 {
		t.Fatalf("只读操作不应创建审批")
	}
	readInv := approvalTestInv(t, env.cat, readArgs)
	result := env.executor.Execute(ctx, readInv)
	if result.StatusCode != 200 || env.handler.requestCount() != 1 {
		t.Fatalf("只读操作应直接执行: result=%+v count=%d", result, env.handler.requestCount())
	}

	// 敏感读需要审批。
	sensitiveArgs := `{"operation":"get_sensitive"}`
	sensitiveCtx := env.ctx()
	sensitiveCh := startGate(gate, sensitiveCtx, approvalTestGateArgs(env, sensitiveArgs, env.cat.ToolName("request-logs"), "tc-sensitive"))
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, func(ev assistant.Event) bool {
		return decodeApprovalCard(t, ev).ToolCallID == "tc-sensitive"
	}, 2*time.Second)
	rows := env.waitForApprovalCount(t, 1)
	var sensitiveRow model.AssistantApproval
	for _, row := range rows {
		if row.ToolCallID == "tc-sensitive" {
			sensitiveRow = row
		}
	}
	if sensitiveRow.ID == "" || sensitiveRow.Operation != "GET /admin/request-logs" {
		t.Fatalf("敏感读审批行不符合预期: %+v", sensitiveRow)
	}
	if _, err := env.service.Decide(ctx, env.adminID, sensitiveRow.ID, true, "allow read", nil); err != nil {
		t.Fatalf("敏感读审批失败: %v", err)
	}
	gateRes := waitGateResult(t, sensitiveCh, 2*time.Second)
	if gateRes.Err != nil || gateRes.Result == nil || gateRes.Result.Context == nil || gateRes.Result.CustomResult != nil {
		t.Fatalf("敏感读批准结果不符合预期: %+v err=%v", gateRes.Result, gateRes.Err)
	}
	grantID, ok := assistant.ApprovalGrantFrom(gateRes.Result.Context)
	if !ok || grantID != sensitiveRow.ID {
		t.Fatalf("授权上下文不符合预期: id=%q ok=%v", grantID, ok)
	}
	sensitiveInv := approvalTestInv(t, env.cat, sensitiveArgs)
	result = env.executor.Execute(gateRes.Result.Context, sensitiveInv)
	if result.StatusCode != 200 || env.handler.requestCount() != 2 {
		t.Fatalf("敏感读应执行一次: result=%+v count=%d", result, env.handler.requestCount())
	}
	final := env.approvalByID(t, sensitiveRow.ID)
	if final.Status != model.AssistantApprovalStatusExecuted || final.HTTPStatus != 200 {
		t.Fatalf("敏感读审批收尾不符合预期: %+v", final)
	}

	// 写操作需要审批；批准后执行一次。
	writeArgs := `{"operation":"create_item","arguments":{"body":{"name":"gate-item"}}}`
	writeCh := startGate(gate, env.ctx(), approvalTestGateArgs(env, writeArgs, env.cat.ToolName("items"), "tc-write"))
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, func(ev assistant.Event) bool {
		return decodeApprovalCard(t, ev).ToolCallID == "tc-write"
	}, 2*time.Second)
	rows = env.waitForApprovalCount(t, 2)
	var writeRow model.AssistantApproval
	for _, row := range rows {
		if row.ToolCallID == "tc-write" {
			writeRow = row
		}
	}
	if _, err := env.service.Decide(ctx, env.adminID, writeRow.ID, true, "allow write", nil); err != nil {
		t.Fatalf("写审批失败: %v", err)
	}
	writeGateRes := waitGateResult(t, writeCh, 2*time.Second)
	if writeGateRes.Err != nil || writeGateRes.Result == nil || writeGateRes.Result.Context == nil {
		t.Fatalf("写操作批准结果不符合预期: %+v err=%v", writeGateRes.Result, writeGateRes.Err)
	}
	writeInv := approvalTestInv(t, env.cat, writeArgs)
	writeResult := env.executor.Execute(writeGateRes.Result.Context, writeInv)
	if writeResult.StatusCode != 200 || env.handler.requestCount() != 3 {
		t.Fatalf("写操作应执行一次: result=%+v count=%d", writeResult, env.handler.requestCount())
	}
	recorded := env.handler.recorded()[2]
	if !strings.Contains(recorded.Body, "gate-item") {
		t.Fatalf("写请求体不符合预期: %s", recorded.Body)
	}
	if final := env.approvalByID(t, writeRow.ID); final.Status != model.AssistantApprovalStatusExecuted || final.HTTPStatus != 200 {
		t.Fatalf("写审批收尾不符合预期: %+v", final)
	}
	audits := env.auditRows(t)
	if len(audits) != 3 {
		t.Fatalf("应有 3 条工具台账(读/敏感读/写), got %d", len(audits))
	}
	approvedOutcome := 0
	for _, audit := range audits {
		if auditOutcome(t, audit) == "ok" {
			approvedOutcome++
		}
	}
	if approvedOutcome != 3 {
		t.Fatalf("三次执行台账应为 ok, got %d", approvedOutcome)
	}
}

// TestGateDeniedControlledMessageNoHTTPAndSingleAudit 覆盖拒绝返回受控英文 CustomResult、nil Go error、
// 不发 HTTP、只记一次拒绝台账、不携带参数。
func TestGateDeniedControlledMessageNoHTTPAndSingleAudit(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	gate := approvalTestGate(env)
	const argSentinel = "SENTINEL-ARG-VALUE"
	writeArgs := fmt.Sprintf(`{"operation":"create_item","arguments":{"body":{"name":%q}}}`, argSentinel)
	ch := startGate(gate, env.ctx(), approvalTestGateArgs(env, writeArgs, env.cat.ToolName("items"), "tc-deny-gate"))
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, func(ev assistant.Event) bool {
		return decodeApprovalCard(t, ev).ToolCallID == "tc-deny-gate"
	}, 2*time.Second)
	rows := env.waitForApprovalCount(t, 1)
	row := rows[0]
	if _, err := env.service.Decide(env.ctx(), env.adminID, row.ID, false, "no", nil); err != nil {
		t.Fatalf("拒绝失败: %v", err)
	}
	res := waitGateResult(t, ch, 2*time.Second)
	if res.Err != nil {
		t.Fatalf("闸门拒绝不得返回 Go error: %v", res.Err)
	}
	if res.Result == nil {
		t.Fatalf("闸门拒绝应返回 CustomResult")
	}
	if res.Result.Context != nil {
		t.Fatalf("拒绝不得附带授权上下文")
	}
	message, ok := res.Result.CustomResult.(string)
	if !ok || message == "" {
		t.Fatalf("CustomResult 应为受控英文字符串: %#v", res.Result.CustomResult)
	}
	if !strings.Contains(message, "not approved") || strings.Contains(message, argSentinel) ||
		strings.Contains(message, "administrator denied") && strings.Contains(message, "SENTINEL") {
		t.Fatalf("拒绝文案不符合预期: %q", message)
	}
	if env.handler.requestCount() != 0 {
		t.Fatalf("拒绝后不得执行 HTTP, got %d", env.handler.requestCount())
	}
	audits := env.auditRows(t)
	if len(audits) != 1 {
		t.Fatalf("拒绝应记一次台账, got %d", len(audits))
	}
	if auditOutcome(t, audits[0]) != assistant.ApprovalAuditOutcomeDenied ||
		auditApprovalID(t, audits[0]) != row.ID ||
		strings.Contains(audits[0].ChangesJSON, argSentinel) {
		t.Fatalf("拒绝台账不符合预期: %+v", audits[0])
	}
	env.events.waitFor(t, assistant.EventTypeApprovalResolved, func(ev assistant.Event) bool {
		r := decodeResolved(t, ev)
		return r.ApprovalID == row.ID && r.Status == model.AssistantApprovalStatusDenied
	}, time.Second)
}

// TestGateMissingRunContextAndInvalidArguments 覆盖缺运行上下文受控拒绝；非法/未知参数返回 nil 交工具审计。
func TestGateMissingRunContextAndInvalidArguments(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	gate := approvalTestGate(env)
	validArgs := `{"operation":"create_item","arguments":{"body":{"name":"x"}}}`

	// 缺运行上下文。
	res, err := gate.BeforeTool(context.Background(), approvalTestGateArgs(env, validArgs, env.cat.ToolName("items"), "tc-noctx"))
	if err != nil || res == nil {
		t.Fatalf("缺运行上下文应返回 CustomResult 且 err=nil: %+v err=%v", res, err)
	}
	if message, ok := res.CustomResult.(string); !ok || message == "" {
		t.Fatalf("缺运行上下文拒绝文案不符合预期: %+v", res.CustomResult)
	}
	if len(env.approvals(t)) != 0 {
		t.Fatalf("缺运行上下文不应创建审批")
	}

	// 非法/未知/缺必填参数：返回 nil 交给工具 Call 审计。
	for _, rawArgs := range []string{
		`{`,
		`{"operation":"nope"}`,
		`{"operation":"create_item","arguments":{}}`,
		`{"operation":"create_item","arguments":{"body":{"name":"x"}},"extra":1}`,
	} {
		res, err := gate.BeforeTool(env.ctx(), approvalTestGateArgs(env, rawArgs, env.cat.ToolName("items"), "tc-bad"))
		if err != nil || res != nil {
			t.Fatalf("非法参数 %s 应返回 nil,nil: res=%+v err=%v", rawArgs, res, err)
		}
	}
	// 工具名与操作分组不匹配 → 让工具 Call 处理。
	res, err = gate.BeforeTool(env.ctx(), approvalTestGateArgs(env, validArgs, env.cat.ToolName("usage"), "tc-wrong-tool"))
	if err != nil || res != nil {
		t.Fatalf("工具名不匹配应返回 nil,nil: res=%+v err=%v", res, err)
	}
	if len(env.approvals(t)) != 0 {
		t.Fatalf("非法参数不得创建审批")
	}

	// 通过真实工具 Call 验证参数失败台账（invalid_arguments），且无审批、无 HTTP。
	var itemsTool tool.CallableTool
	for _, candidate := range assistant.NewCatalogTools(env.cat, env.executor) {
		if candidate.Declaration() != nil && candidate.Declaration().Name == env.cat.ToolName("items") {
			itemsTool = candidate
		}
	}
	if itemsTool == nil {
		t.Fatalf("未找到 aigate_items 工具")
	}
	value, err := itemsTool.Call(env.ctx(), []byte(`{"operation":"create_item","arguments":{}}`))
	if err != nil {
		t.Fatalf("工具 Call 不应返回 Go error: %v", err)
	}
	if body, ok := value.(map[string]any); !ok || body["ok"] != false {
		t.Fatalf("工具 Call 应返回受控错误值: %#v", value)
	}
	audits := env.auditRows(t)
	if len(audits) != 1 || auditOutcome(t, audits[0]) != "invalid_arguments" {
		t.Fatalf("参数失败台账不符合预期: %+v", audits)
	}
	if env.handler.requestCount() != 0 || len(env.approvals(t)) != 0 {
		t.Fatalf("参数失败不得发 HTTP 或创建审批")
	}
}

// TestGateToolCallIDFromContext 覆盖从 context 的 ToolCallID 关联审批。
func TestGateToolCallIDFromContext(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	gate := approvalTestGate(env)
	ctx := context.WithValue(env.ctx(), tool.ContextKeyToolCallID{}, "tc-from-ctx")
	args := approvalTestGateArgs(env, `{"operation":"create_item","arguments":{"body":{"name":"ctx-id"}}}`, env.cat.ToolName("items"), "")
	ch := startGate(gate, ctx, args)
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, func(ev assistant.Event) bool {
		return decodeApprovalCard(t, ev).ToolCallID == "tc-from-ctx"
	}, 2*time.Second)
	rows := env.waitForApprovalCount(t, 1)
	if rows[0].ToolCallID != "tc-from-ctx" {
		t.Fatalf("审批未关联 context 中的 ToolCallID: %+v", rows[0])
	}
	if _, err := env.service.Decide(env.ctx(), env.adminID, rows[0].ID, false, "deny", nil); err != nil {
		t.Fatalf("拒绝失败: %v", err)
	}
	res := waitGateResult(t, ch, 2*time.Second)
	if res.Err != nil || res.Result == nil || res.Result.CustomResult == nil {
		t.Fatalf("拒绝结果不符合预期: %+v err=%v", res.Result, res.Err)
	}
}

// TestGateParallelToolCallsDistinctApprovals 覆盖同一轮多个工具调用各自独立审批与 ToolCallID 关联。
func TestGateParallelToolCallsDistinctApprovals(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeManual, nil)
	gate := approvalTestGate(env)
	argsA := `{"operation":"create_item","arguments":{"body":{"name":"parallel-A"}}}`
	argsB := `{"operation":"create_item","arguments":{"body":{"name":"parallel-B"}}}`
	chA := startGate(gate, env.ctx(), approvalTestGateArgs(env, argsA, env.cat.ToolName("items"), "tc-a"))
	chB := startGate(gate, env.ctx(), approvalTestGateArgs(env, argsB, env.cat.ToolName("items"), "tc-b"))
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, func(ev assistant.Event) bool {
		return decodeApprovalCard(t, ev).ToolCallID == "tc-a"
	}, 2*time.Second)
	env.events.waitFor(t, assistant.EventTypeApprovalRequired, func(ev assistant.Event) bool {
		return decodeApprovalCard(t, ev).ToolCallID == "tc-b"
	}, 2*time.Second)
	rows := env.waitForApprovalCount(t, 2)
	byToolCall := map[string]model.AssistantApproval{}
	for _, row := range rows {
		byToolCall[row.ToolCallID] = row
	}
	rowA, rowB := byToolCall["tc-a"], byToolCall["tc-b"]
	if rowA.ID == "" || rowB.ID == "" || rowA.ID == rowB.ID {
		t.Fatalf("并列工具调用应有独立审批: A=%+v B=%+v", rowA, rowB)
	}

	// 只批准 B，A 仍应等待。
	if _, err := env.service.Decide(env.ctx(), env.adminID, rowB.ID, true, "allow b", nil); err != nil {
		t.Fatalf("批准 B 失败: %v", err)
	}
	resB := waitGateResult(t, chB, 2*time.Second)
	if resB.Err != nil || resB.Result == nil || resB.Result.Context == nil {
		t.Fatalf("B 未获得授权: %+v err=%v", resB.Result, resB.Err)
	}
	grantB, ok := assistant.ApprovalGrantFrom(resB.Result.Context)
	if !ok || grantB != rowB.ID {
		t.Fatalf("B 授权关联错误: %q", grantB)
	}
	assertGateStillWaiting(t, chA, 80*time.Millisecond)

	if _, err := env.service.Decide(env.ctx(), env.adminID, rowA.ID, true, "allow a", nil); err != nil {
		t.Fatalf("批准 A 失败: %v", err)
	}
	resA := waitGateResult(t, chA, 2*time.Second)
	if resA.Err != nil || resA.Result == nil || resA.Result.Context == nil {
		t.Fatalf("A 未获得授权: %+v err=%v", resA.Result, resA.Err)
	}
	grantA, ok := assistant.ApprovalGrantFrom(resA.Result.Context)
	if !ok || grantA != rowA.ID {
		t.Fatalf("A 授权关联错误: %q", grantA)
	}

	invA := approvalTestInv(t, env.cat, argsA)
	invB := approvalTestInv(t, env.cat, argsB)
	if res := env.executor.Execute(resB.Result.Context, invB); res.StatusCode != 200 {
		t.Fatalf("B 执行失败: %+v", res)
	}
	if res := env.executor.Execute(resA.Result.Context, invA); res.StatusCode != 200 {
		t.Fatalf("A 执行失败: %+v", res)
	}
	recorded := env.handler.recorded()
	if len(recorded) != 2 {
		t.Fatalf("应执行两次 HTTP, got %d", len(recorded))
	}
	executedBodies := recorded[0].Body + recorded[1].Body
	if !strings.Contains(executedBodies, "parallel-A") || !strings.Contains(executedBodies, "parallel-B") {
		t.Fatalf("并列调用执行体不符合预期: %v", recorded)
	}
	if env.approvalByID(t, rowA.ID).Status != model.AssistantApprovalStatusExecuted ||
		env.approvalByID(t, rowB.ID).Status != model.AssistantApprovalStatusExecuted {
		t.Fatalf("并列审批应各自执行完成")
	}
	if env.approvalByID(t, rowA.ID).ToolCallID != "tc-a" || env.approvalByID(t, rowB.ID).ToolCallID != "tc-b" {
		t.Fatalf("ToolCallID 关联在收尾后应保持")
	}
}

// TestGateDirectExecutorBypassWithRealApprovalServiceRejected 覆盖绕过闸门直调执行器（无授权/伪造授权）
// 即使审批已批准也无法执行；正确授权仅能执行一次。
func TestGateDirectExecutorBypassWithRealApprovalServiceRejected(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeFullAuto, nil)
	inv := approvalTestInv(t, env.cat, `{"operation":"create_item","arguments":{"body":{"name":"dispatch-item"}}}`)
	res, err := env.service.Request(env.ctx(), inv, model.AssistantModeFullAuto, "tc-direct")
	if err != nil || !res.Approved || res.ApprovalID == "" {
		t.Fatalf("full_auto 请求失败: %+v err=%v", res, err)
	}
	if out := env.executor.Execute(env.ctx(), inv); out.StatusCode != 0 {
		t.Fatalf("无授权直调不应执行: %+v", out)
	}
	forged := assistant.WithApprovalGrant(env.ctx(), "apr_forged_id")
	if out := env.executor.Execute(forged, inv); out.StatusCode != 0 {
		t.Fatalf("伪造授权不应执行: %+v", out)
	}
	if env.handler.requestCount() != 0 {
		t.Fatalf("绕过尝试不得发 HTTP")
	}
	valid := assistant.WithApprovalGrant(env.ctx(), res.ApprovalID)
	if out := env.executor.Execute(valid, inv); out.StatusCode != 200 {
		t.Fatalf("有效授权应执行: %+v", out)
	}
	if out := env.executor.Execute(valid, inv); out.StatusCode != 0 {
		t.Fatalf("同一授权重复执行应被拒绝: %+v", out)
	}
	if env.handler.requestCount() != 1 {
		t.Fatalf("正确授权只应执行一次, got %d", env.handler.requestCount())
	}
	audits := env.auditRows(t)
	denied, ok := 0, 0
	for _, audit := range audits {
		switch auditOutcome(t, audit) {
		case "denied":
			denied++
		case "ok":
			ok++
		}
	}
	if denied != 3 || ok != 1 {
		t.Fatalf("台账分布不符合预期: denied=%d ok=%d all=%d", denied, ok, len(audits))
	}
}

// TestGateAutoReviewAndFullAutoExecutionAndSecretMerge 覆盖闸门在 auto_review / full_auto 下的执行、
// 秘密字段在 full_auto 下仍强制人工且管理员秘密只进入出站请求。
func TestGateAutoReviewAndFullAutoExecutionAndSecretMerge(t *testing.T) {
	// auto_review 批准并执行。
	autoEnv := newApprovalTestEnv(t, model.AssistantModeAutoReview, func(d *assistant.ApprovalDeps) {
		d.ReviewerFactory = func(int) (review.Reviewer, error) {
			return &approvalTestReviewer{fn: func(context.Context, *review.Request) (*review.Decision, error) {
				return &review.Decision{Approved: true, RiskScore: 12, RiskLevel: "low", Reason: "narrow change"}, nil
			}}, nil
		}
	})
	autoGate := approvalTestGate(autoEnv)
	autoArgs := `{"operation":"create_item","arguments":{"body":{"name":"auto-gate"}}}`
	autoRes, err := autoGate.BeforeTool(autoEnv.ctx(), approvalTestGateArgs(autoEnv, autoArgs, autoEnv.cat.ToolName("items"), "tc-auto-gate"))
	if err != nil || autoRes == nil || autoRes.Context == nil {
		t.Fatalf("auto_review 闸门应批准: %+v err=%v", autoRes, err)
	}
	autoGrant, ok := assistant.ApprovalGrantFrom(autoRes.Context)
	if !ok || autoGrant == "" {
		t.Fatalf("auto_review 未注入授权")
	}
	autoInv := approvalTestInv(t, autoEnv.cat, autoArgs)
	if result := autoEnv.executor.Execute(autoRes.Context, autoInv); result.StatusCode != 200 || autoEnv.handler.requestCount() != 1 {
		t.Fatalf("auto_review 执行失败: %+v count=%d", result, autoEnv.handler.requestCount())
	}
	autoRow := autoEnv.approvalByID(t, autoGrant)
	if autoRow.Status != model.AssistantApprovalStatusExecuted || autoRow.DecidedBy != model.AssistantDecidedByAutoReview {
		t.Fatalf("auto_review 审批收尾不符合预期: %+v", autoRow)
	}
	autoEnv.events.waitFor(t, assistant.EventTypeApprovalRequired, nil, time.Second)
	autoEnv.events.waitFor(t, assistant.EventTypeApprovalResolved, func(ev assistant.Event) bool {
		r := decodeResolved(t, ev)
		return r.ApprovalID == autoGrant && r.Status == model.AssistantApprovalStatusExecuted
	}, time.Second)

	// auto_review 审查器失败：闸门受控拒绝、不发 HTTP。
	failEnv := newApprovalTestEnv(t, model.AssistantModeAutoReview, func(d *assistant.ApprovalDeps) {
		d.ReviewerFactory = func(int) (review.Reviewer, error) { return nil, errors.New("factory down") }
	})
	failGate := approvalTestGate(failEnv)
	failRes, err := failGate.BeforeTool(failEnv.ctx(), approvalTestGateArgs(failEnv, autoArgs, failEnv.cat.ToolName("items"), "tc-auto-fail"))
	if err != nil || failRes == nil {
		t.Fatalf("审查失败应返回受控结果: %+v err=%v", failRes, err)
	}
	if message, ok := failRes.CustomResult.(string); !ok || !strings.Contains(message, "reviewer unavailable") {
		t.Fatalf("审查失败文案不符合预期: %#v", failRes.CustomResult)
	}
	if failEnv.handler.requestCount() != 0 {
		t.Fatalf("审查失败不得发 HTTP")
	}

	// full_auto 写操作直接批准并执行，审批记录 decided_by=full_auto。
	fullEnv := newApprovalTestEnv(t, model.AssistantModeFullAuto, nil)
	fullGate := approvalTestGate(fullEnv)
	fullArgs := `{"operation":"create_item","arguments":{"body":{"name":"full-gate"}}}`
	fullRes, err := fullGate.BeforeTool(fullEnv.ctx(), approvalTestGateArgs(fullEnv, fullArgs, fullEnv.cat.ToolName("items"), "tc-full-gate"))
	if err != nil || fullRes == nil || fullRes.Context == nil {
		t.Fatalf("full_auto 闸门应批准: %+v err=%v", fullRes, err)
	}
	fullGrant, _ := assistant.ApprovalGrantFrom(fullRes.Context)
	fullInv := approvalTestInv(t, fullEnv.cat, fullArgs)
	if result := fullEnv.executor.Execute(fullRes.Context, fullInv); result.StatusCode != 200 || fullEnv.handler.requestCount() != 1 {
		t.Fatalf("full_auto 执行失败: %+v", result)
	}
	fullRow := fullEnv.approvalByID(t, fullGrant)
	if fullRow.Status != model.AssistantApprovalStatusExecuted || fullRow.DecidedBy != model.AssistantDecidedByFullAuto {
		t.Fatalf("full_auto 审批收尾不符合预期: %+v", fullRow)
	}
	if len(fullEnv.events.ofType(assistant.EventTypeApprovalRequired)) != 0 {
		t.Fatalf("full_auto 不应发送 approval_required")
	}
	fullEnv.events.waitFor(t, assistant.EventTypeApprovalResolved, func(ev assistant.Event) bool {
		r := decodeResolved(t, ev)
		return r.ApprovalID == fullGrant && r.Card != nil && r.Status == model.AssistantApprovalStatusApproved
	}, time.Second)
	fullEnv.events.waitFor(t, assistant.EventTypeApprovalResolved, func(ev assistant.Event) bool {
		r := decodeResolved(t, ev)
		return r.ApprovalID == fullGrant && r.Status == model.AssistantApprovalStatusExecuted
	}, time.Second)

	// full_auto 下秘密字段操作仍阻塞人工卡片，管理员秘密只进入出站请求。
	secretEnv := newApprovalTestEnv(t, model.AssistantModeFullAuto, nil)
	secretGate := approvalTestGate(secretEnv)
	secretArgs := `{"operation":"create_credential","arguments":{"body":{"name":"gate-cred","secrets":[{"key":"Authorization","location":"header"}]}}}`
	secretCh := startGate(secretGate, secretEnv.ctx(), approvalTestGateArgs(secretEnv, secretArgs, secretEnv.cat.ToolName("credentials"), "tc-gate-secret"))
	secretEnv.events.waitFor(t, assistant.EventTypeApprovalRequired, func(ev assistant.Event) bool {
		return decodeApprovalCard(t, ev).ToolCallID == "tc-gate-secret"
	}, 2*time.Second)
	secretRows := secretEnv.waitForApprovalCount(t, 1)
	secretRow := secretRows[0]
	if secretRow.Status != model.AssistantApprovalStatusPending || secretRow.ModeSnapshot != model.AssistantModeFullAuto {
		t.Fatalf("full_auto 秘密操作应保持 pending: %+v", secretRow)
	}
	assertGateStillWaiting(t, secretCh, 60*time.Millisecond)
	const gateSecret = "GATE-ADMIN-SECRET-VALUE"
	if _, err := secretEnv.service.Decide(secretEnv.ctx(), secretEnv.adminID, secretRow.ID, true, "", map[string]string{"secrets[0].value": gateSecret}); err != nil {
		t.Fatalf("带秘密批准失败: %v", err)
	}
	secretGateRes := waitGateResult(t, secretCh, 2*time.Second)
	if secretGateRes.Err != nil || secretGateRes.Result == nil || secretGateRes.Result.Context == nil {
		t.Fatalf("秘密审批闸门结果不符合预期: %+v err=%v", secretGateRes.Result, secretGateRes.Err)
	}
	secretInv := approvalTestInv(t, secretEnv.cat, secretArgs)
	secretExecResult := secretEnv.executor.Execute(secretGateRes.Result.Context, secretInv)
	if secretExecResult.StatusCode != 200 || secretEnv.handler.requestCount() != 1 {
		t.Fatalf("带秘密操作执行失败: %+v count=%d", secretExecResult, secretEnv.handler.requestCount())
	}
	recorded := secretEnv.handler.recorded()[0]
	if !strings.Contains(recorded.Body, gateSecret) {
		t.Fatalf("出站请求体应包含管理员填写的秘密: %s", recorded.Body)
	}
	// 模型可见结果、事件、台账都不含秘密。
	if strings.Contains(string(secretExecResult.Body), gateSecret) {
		t.Fatalf("模型结果泄露管理员秘密: %s", secretExecResult.Body)
	}
	for _, ev := range secretEnv.events.snapshot() {
		if strings.Contains(string(ev.Payload), gateSecret) {
			t.Fatalf("事件载荷泄露管理员秘密")
		}
	}
	for _, audit := range secretEnv.auditRows(t) {
		if strings.Contains(audit.ChangesJSON, gateSecret) {
			t.Fatalf("台账泄露管理员秘密")
		}
	}
}

// TestGateExecutionNon2xxUpdatesFinishEvent 覆盖执行 HTTP 非 2xx 时审批仍记 executed + http_status 并发出事件。
func TestGateExecutionNon2xxUpdatesFinishEvent(t *testing.T) {
	env := newApprovalTestEnv(t, model.AssistantModeFullAuto, nil)
	env.handler.setResponse(500, `{"error":"boom"}`)
	gate := approvalTestGate(env)
	args := `{"operation":"create_item","arguments":{"body":{"name":"non2xx"}}}`
	res, err := gate.BeforeTool(env.ctx(), &tool.BeforeToolArgs{
		ToolCallID: "tc-non2xx", ToolName: env.cat.ToolName("items"), Arguments: []byte(args),
	})
	if err != nil || res == nil || res.Context == nil {
		t.Fatalf("闸门批准失败: %+v err=%v", res, err)
	}
	grantID, _ := assistant.ApprovalGrantFrom(res.Context)
	inv := approvalTestInv(t, env.cat, args)
	result := env.executor.Execute(res.Context, inv)
	if result.StatusCode != 500 {
		t.Fatalf("应返回 500: %+v", result)
	}
	row := env.approvalByID(t, grantID)
	if row.Status != model.AssistantApprovalStatusExecuted || row.HTTPStatus != 500 {
		t.Fatalf("非 2xx 执行收尾不符合预期: %+v", row)
	}
	env.events.waitFor(t, assistant.EventTypeApprovalResolved, func(ev assistant.Event) bool {
		r := decodeResolved(t, ev)
		return r.ApprovalID == grantID && r.Status == model.AssistantApprovalStatusExecuted &&
			r.HTTPStatus == 500 && r.Executed != nil && *r.Executed
	}, time.Second)
	audits := env.auditRows(t)
	if len(audits) != 1 || auditOutcome(t, audits[0]) != "non_2xx" {
		t.Fatalf("非 2xx 台账不符合预期: %+v", audits)
	}
}
