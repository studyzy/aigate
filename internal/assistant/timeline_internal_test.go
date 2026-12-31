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
	"encoding/json"
	"strings"
	"testing"
	"time"

	trpcevent "trpc.group/trpc-go/trpc-agent-go/event"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"

	"github.com/tencentcloud/aigate/internal/model"
)

// timelineEventRow 构造会话事件行（Event JSON 为框架事件的序列化结果）。
func timelineEventRow(t *testing.T, id uint, requestID string, choices ...trpcmodel.Choice) model.AssistantSessionEvent {
	t.Helper()
	raw, err := json.Marshal(&trpcevent.Event{
		RequestID: requestID,
		Response: &trpcmodel.Response{
			Object:  trpcmodel.ObjectTypeChatCompletion,
			Choices: choices,
		},
	})
	if err != nil {
		t.Fatalf("序列化会话事件失败: %v", err)
	}
	return model.AssistantSessionEvent{ID: id, Event: string(raw)}
}

func timelineUserChoice(content string) trpcmodel.Choice {
	return trpcmodel.Choice{Message: trpcmodel.Message{Role: trpcmodel.RoleUser, Content: content}}
}

func timelineAssistantChoice(content string, calls ...trpcmodel.ToolCall) trpcmodel.Choice {
	return trpcmodel.Choice{Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: content, ToolCalls: calls}}
}

func timelineToolChoice(toolID, toolName, content string) trpcmodel.Choice {
	return trpcmodel.Choice{Message: trpcmodel.Message{
		Role:     trpcmodel.RoleTool,
		ToolID:   toolID,
		ToolName: toolName,
		Content:  content,
	}}
}

func timelineToolCallSpec(id, name, args string) trpcmodel.ToolCall {
	return trpcmodel.ToolCall{
		ID:   id,
		Type: "function",
		Function: trpcmodel.FunctionDefinitionParam{
			Name:      name,
			Arguments: []byte(args),
		},
	}
}

func timelineRunEvent(t *testing.T, seq int64, runID, eventType string, payload any) Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("序列化运行事件载荷失败: %v", err)
	}
	return Event{ID: seq, RunID: runID, Type: eventType, Payload: raw}
}

func timelineApprovalView(id, runID, toolCallID, status string, createdAt time.Time) ApprovalView {
	return ApprovalView{
		ID:         id,
		SessionID:  "session-1",
		RunID:      runID,
		ToolCallID: toolCallID,
		ToolName:   "export_usage",
		Operation:  "GET /admin/usage/export",
		Status:     status,
		CreatedAt:  createdAt,
		ExpiresAt:  createdAt.Add(time.Hour),
	}
}

func timelineApprovalCard(id, runID, toolCallID string) *ApprovalCard {
	return &ApprovalCard{ApprovalID: id, RunID: runID, ToolCallID: toolCallID, Mode: "manual"}
}

func timelineFindItem(t *testing.T, items []TimelineItem, id string) TimelineItem {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("时间线缺少条目 %q，现有条目: %v", id, timelineItemIDs(items))
	return TimelineItem{}
}

func timelineFindIndex(items []TimelineItem, id string) int {
	for i := range items {
		if items[i].ID == id {
			return i
		}
	}
	return -1
}

func timelineItemIDs(items []TimelineItem) []string {
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	return ids
}

func timelineItemKinds(items []TimelineItem) []string {
	kinds := make([]string, len(items))
	for i := range items {
		kinds[i] = items[i].Kind
	}
	return kinds
}

func assertTimelineIDs(t *testing.T, items []TimelineItem, want ...string) {
	t.Helper()
	got := timelineItemIDs(items)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("时间线条目 ID 顺序 = %v, 期望 %v", got, want)
	}
}

func assertTimelineKinds(t *testing.T, items []TimelineItem, want ...string) {
	t.Helper()
	got := timelineItemKinds(items)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("时间线条目 kind 顺序 = %v, 期望 %v", got, want)
	}
}

func TestBuildTimelineHistoryOrderAndAnchors(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	events := []model.AssistantSessionEvent{
		timelineEventRow(t, 1, "run-1", timelineUserChoice("hi")),
		timelineEventRow(t, 2, "run-1",
			timelineAssistantChoice("calling", timelineToolCallSpec("call-1", "export_usage", `{"operation":"export_usage","limit":5}`)),
			timelineToolChoice("call-1", "export_usage", `{"ok":true,"rows":1}`),
		),
		timelineEventRow(t, 3, "run-1", timelineAssistantChoice("done")),
	}
	run := model.AssistantRun{ID: "run-1", SessionID: "session-1", Status: model.AssistantRunStatusCompleted, StartedAt: t0}
	approval := timelineApprovalView("appr-1", "run-1", "call-1", model.AssistantApprovalStatusExecuted, t0)
	cards := map[string]*ApprovalCard{"appr-1": timelineApprovalCard("appr-1", "run-1", "call-1")}

	items := buildTimeline(timelineInput{
		runs:          []model.AssistantRun{run},
		sessionEvents: events,
		approvals:     []ApprovalView{approval},
		approvalCards: cards,
	})

	assertTimelineKinds(t, items, TimelineKindUserMessage, TimelineKindAssistantText, TimelineKindToolCall, TimelineKindAssistantText)
	assertTimelineIDs(t, items, "msg:1:0:user", "msg:2:0:text", "tc:run-1:call-1", "msg:3:0:text")
	if items[0].Content != "hi" || items[3].Content != "done" {
		t.Fatalf("用户/结束文本内容不正确: %q, %q", items[0].Content, items[3].Content)
	}
	toolCall := items[2]
	if toolCall.Status != TimelineToolStatusCompleted {
		t.Fatalf("tool_call status = %q, 期望 completed", toolCall.Status)
	}
	if len(toolCall.Result) == 0 || string(toolCall.Result) != `{"ok":true,"rows":1}` {
		t.Fatalf("tool_call result 未保留: %s", string(toolCall.Result))
	}
	if toolCall.Approval == nil || toolCall.Approval.Card == nil {
		t.Fatalf("tool_call 未挂载审批卡片: %+v", toolCall.Approval)
	}
	if toolCall.Approval.Card.ApprovalID != "appr-1" {
		t.Fatalf("审批卡片 approval_id = %q, 期望 appr-1", toolCall.Approval.Card.ApprovalID)
	}
	if toolCall.Approval.Approval == nil || toolCall.Approval.Approval.Status != model.AssistantApprovalStatusExecuted {
		t.Fatalf("审批视图状态不正确: %+v", toolCall.Approval.Approval)
	}
}

func TestBuildTimelineToolResultFiles(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	run := model.AssistantRun{ID: "run-1", SessionID: "session-1", Status: model.AssistantRunStatusCompleted, StartedAt: t0}
	build := func(resultJSON string) []TimelineItem {
		events := []model.AssistantSessionEvent{
			timelineEventRow(t, 1, "run-1", timelineAssistantChoice("calling", timelineToolCallSpec("call-1", "export_usage", `{"operation":"export_usage"}`))),
			timelineEventRow(t, 2, "run-1", timelineToolChoice("call-1", "export_usage", resultJSON)),
		}
		return buildTimeline(timelineInput{runs: []model.AssistantRun{run}, sessionEvents: events})
	}

	items := build(`{"ok":true,"file_ready":true,"operation":"export_usage","method":"GET","path":"/admin/usage/export","query":"format=csv","filename_hint":"usage-export.csv"}`)
	assertTimelineKinds(t, items, TimelineKindAssistantText, TimelineKindToolCall)
	toolCall := timelineFindItem(t, items, "tc:run-1:call-1")
	if len(toolCall.Files) != 1 {
		t.Fatalf("文件结果应挂载 1 个文件: %+v", toolCall.Files)
	}
	if toolCall.Files[0].Query != "format=csv" || toolCall.Files[0].Path != "/admin/usage/export" || toolCall.Files[0].Operation != "export_usage" {
		t.Fatalf("文件载荷不正确: %+v", toolCall.Files[0])
	}

	legacy := build(`{"ok":true,"file_ready":true,"operation":"export_usage","method":"GET","path":"/admin/usage/export","filename_hint":"usage-export.csv"}`)
	assertTimelineKinds(t, legacy, TimelineKindAssistantText, TimelineKindToolCall)
	legacyToolCall := timelineFindItem(t, legacy, "tc:run-1:call-1")
	if len(legacyToolCall.Files) != 0 {
		t.Fatalf("缺 query 键的旧格式不应重建文件: %+v", legacyToolCall.Files)
	}

	failed := build(`{"ok":false,"error":"boom"}`)
	failedToolCall := timelineFindItem(t, failed, "tc:run-1:call-1")
	if failedToolCall.Status != TimelineToolStatusError || failedToolCall.Error != "boom" {
		t.Fatalf("错误结果判定不正确: status=%q error=%q", failedToolCall.Status, failedToolCall.Error)
	}
}

func TestBuildTimelineActiveRunFromRunEvents(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	run := model.AssistantRun{ID: "run-a", SessionID: "session-1", Status: model.AssistantRunStatusRunning, StartedAt: t0}
	sessionEvents := []model.AssistantSessionEvent{
		timelineEventRow(t, 1, "run-a", timelineUserChoice("hi")),
		timelineEventRow(t, 2, "run-a", timelineAssistantChoice("should-ignore")),
	}
	activeEvents := []Event{
		timelineRunEvent(t, 1, "run-a", EventTypeMessageDelta, MessageDeltaPayload{Content: "hel"}),
		timelineRunEvent(t, 2, "run-a", EventTypeMessageDelta, MessageDeltaPayload{Content: "lo"}),
		timelineRunEvent(t, 3, "run-a", EventTypeToolCall, ToolCallPayload{ToolCallID: "call-9", ToolName: "export_usage", Operation: "export_usage", Arguments: json.RawMessage(`{"operation":"export_usage"}`)}),
		timelineRunEvent(t, 4, "run-a", EventTypeFileReady, FileReady{Operation: "export_usage", Method: "GET", Path: "/admin/usage/export", Query: "format=csv", ToolCallID: "call-9", FilenameHint: "usage-export.csv"}),
		timelineRunEvent(t, 5, "run-a", EventTypeToolResult, ToolResultPayload{ToolCallID: "call-9", ToolName: "export_usage", Result: json.RawMessage(`{"ok":true,"rows":2}`), Status: TimelineToolStatusCompleted}),
		timelineRunEvent(t, 6, "run-a", EventTypeMessageDelta, MessageDeltaPayload{Content: "again"}),
		timelineRunEvent(t, 7, "run-a", EventTypeDone, DonePayload{Status: model.AssistantRunStatusCompleted}),
	}
	approval := timelineApprovalView("appr-9", "run-a", "call-9", model.AssistantApprovalStatusExecuted, t0)
	cards := map[string]*ApprovalCard{"appr-9": timelineApprovalCard("appr-9", "run-a", "call-9")}

	items := buildTimeline(timelineInput{
		runs:            []model.AssistantRun{run},
		activeRunID:     "run-a",
		sessionEvents:   sessionEvents,
		approvals:       []ApprovalView{approval},
		approvalCards:   cards,
		activeRunEvents: activeEvents,
	})

	assertTimelineKinds(t, items, TimelineKindUserMessage, TimelineKindAssistantText, TimelineKindToolCall, TimelineKindAssistantText)
	assertTimelineIDs(t, items, "msg:1:0:user", "run:run-a:text:1", "tc:run-a:call-9", "run:run-a:text:2")
	if items[0].Content != "hi" {
		t.Fatalf("活跃 run 用户消息不正确: %q", items[0].Content)
	}
	if items[1].Content != "hello" || items[3].Content != "again" {
		t.Fatalf("活跃 run 文本段不正确: %q, %q", items[1].Content, items[3].Content)
	}
	toolCall := items[2]
	if len(toolCall.Files) != 1 || toolCall.Files[0].Query != "format=csv" {
		t.Fatalf("活跃 run 文件未挂载到工具调用: %+v", toolCall.Files)
	}
	if len(toolCall.Result) == 0 || string(toolCall.Result) != `{"ok":true,"rows":2}` {
		t.Fatalf("活跃 run 工具结果未挂载: %s", string(toolCall.Result))
	}
	if toolCall.Approval == nil || toolCall.Approval.Card == nil || toolCall.Approval.Card.ApprovalID != "appr-9" {
		t.Fatalf("活跃 run 审批未挂载: %+v", toolCall.Approval)
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatalf("序列化时间线失败: %v", err)
	}
	if strings.Contains(string(raw), "should-ignore") {
		t.Fatalf("活跃 run 的会话事件 assistant 文本不应出现: %s", string(raw))
	}

	fallbackItems := buildTimeline(timelineInput{
		runs:        []model.AssistantRun{run},
		activeRunID: "run-a",
		activeRunEvents: []Event{
			timelineRunEvent(t, 1, "run-a", EventTypeFileReady, FileReady{Operation: "export_usage", Method: "GET", Path: "/admin/usage/export", Query: "format=csv"}),
		},
	})
	assertTimelineKinds(t, fallbackItems, TimelineKindFile)
	assertTimelineIDs(t, fallbackItems, "file:run-a:1")
	if fallbackItems[0].File == nil || fallbackItems[0].File.Query != "format=csv" {
		t.Fatalf("缺少 tool_call_id 的文件兜底条目内容不正确: %+v", fallbackItems[0].File)
	}
}

func TestBuildTimelineTerminalMarkersAndCrossRunAnchors(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	run1 := model.AssistantRun{ID: "run1", SessionID: "session-1", Status: model.AssistantRunStatusFailed, ErrorCode: "runner_error", ErrorMessage: "boom", StartedAt: t0}
	run2 := model.AssistantRun{ID: "run2", SessionID: "session-1", Status: model.AssistantRunStatusCancelled, StartedAt: t0.Add(time.Minute)}
	events := []model.AssistantSessionEvent{
		timelineEventRow(t, 1, "run1", timelineAssistantChoice("one", timelineToolCallSpec("call-x", "export_usage", `{"operation":"export_usage"}`))),
		timelineEventRow(t, 2, "run2", timelineAssistantChoice("two", timelineToolCallSpec("call-x", "export_usage", `{"operation":"export_usage"}`))),
	}
	approvals := []ApprovalView{
		timelineApprovalView("appr-r1", "run1", "call-x", model.AssistantApprovalStatusExecuted, t0),
		timelineApprovalView("appr-r2", "run2", "call-x", model.AssistantApprovalStatusPending, t0.Add(time.Minute)),
		timelineApprovalView("appr-r2-dup", "run2", "call-x", model.AssistantApprovalStatusPending, t0.Add(time.Minute+time.Second)),
	}
	cards := map[string]*ApprovalCard{
		"appr-r1":     timelineApprovalCard("appr-r1", "run1", "call-x"),
		"appr-r2":     timelineApprovalCard("appr-r2", "run2", "call-x"),
		"appr-r2-dup": timelineApprovalCard("appr-r2-dup", "run2", "call-x"),
	}

	items := buildTimeline(timelineInput{
		runs:          []model.AssistantRun{run1, run2},
		sessionEvents: events,
		approvals:     approvals,
		approvalCards: cards,
	})

	assertTimelineKinds(t, items,
		TimelineKindAssistantText, TimelineKindToolCall, TimelineKindError,
		TimelineKindAssistantText, TimelineKindToolCall, TimelineKindApproval, TimelineKindStopped)
	assertTimelineIDs(t, items,
		"msg:1:0:text", "tc:run1:call-x", "run:run1:error",
		"msg:2:0:text", "tc:run2:call-x", "approval:appr-r2-dup", "run:run2:stopped")

	run1Call := timelineFindItem(t, items, "tc:run1:call-x")
	run2Call := timelineFindItem(t, items, "tc:run2:call-x")
	if run1Call.Approval == nil || run1Call.Approval.Card == nil || run1Call.Approval.Card.ApprovalID != "appr-r1" {
		t.Fatalf("run1 的审批未挂到本 run 的工具调用: %+v", run1Call.Approval)
	}
	if run2Call.Approval == nil || run2Call.Approval.Card == nil || run2Call.Approval.Card.ApprovalID != "appr-r2" {
		t.Fatalf("run2 的审批未挂到本 run 的工具调用: %+v", run2Call.Approval)
	}
	errItem := timelineFindItem(t, items, "run:run1:error")
	if errItem.Code != "runner_error" || errItem.Message != "boom" {
		t.Fatalf("run1 错误标记不正确: code=%q message=%q", errItem.Code, errItem.Message)
	}
	if idx := timelineFindIndex(items, "run:run1:error"); idx != 2 {
		t.Fatalf("run1 错误标记应位于 run1 末尾: index=%d", idx)
	}
	dup := timelineFindItem(t, items, "approval:appr-r2-dup")
	if dup.ApprovalID != "appr-r2-dup" || dup.Approval == nil || dup.Approval.Card == nil || dup.Approval.Card.ApprovalID != "appr-r2-dup" {
		t.Fatalf("重复审批兜底条目不正确: %+v", dup)
	}
	if tcIdx := timelineFindIndex(items, "tc:run2:call-x"); timelineFindIndex(items, "approval:appr-r2-dup") != tcIdx+1 {
		t.Fatalf("重复审批兜底条目应紧跟对应工具调用: tcIdx=%d", tcIdx)
	}
}

func TestBuildTimelineFallbacksAndUnmatched(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

	t.Run("孤立工具结果", func(t *testing.T) {
		run := model.AssistantRun{ID: "run-1", SessionID: "session-1", Status: model.AssistantRunStatusCompleted, StartedAt: t0}
		events := []model.AssistantSessionEvent{
			timelineEventRow(t, 1, "run-1", timelineToolChoice("missing-call", "export_usage", `{"ok":true}`)),
		}
		items := buildTimeline(timelineInput{runs: []model.AssistantRun{run}, sessionEvents: events})
		assertTimelineKinds(t, items, TimelineKindToolResult)
		assertTimelineIDs(t, items, "tr:1:0")
		if items[0].ToolCallID != "missing-call" || items[0].Status != TimelineToolStatusCompleted {
			t.Fatalf("孤立工具结果字段不正确: %+v", items[0])
		}
	})

	t.Run("未知 run 的审批兜底", func(t *testing.T) {
		run := model.AssistantRun{ID: "run-1", SessionID: "session-1", Status: model.AssistantRunStatusCompleted, StartedAt: t0}
		events := []model.AssistantSessionEvent{
			timelineEventRow(t, 2, "run-1", timelineAssistantChoice("run text")),
		}
		approval := timelineApprovalView("appr-ghost", "ghost-run", "call-x", model.AssistantApprovalStatusPending, t0)
		cards := map[string]*ApprovalCard{"appr-ghost": timelineApprovalCard("appr-ghost", "ghost-run", "call-x")}
		items := buildTimeline(timelineInput{
			runs:          []model.AssistantRun{run},
			sessionEvents: events,
			approvals:     []ApprovalView{approval},
			approvalCards: cards,
		})
		assertTimelineKinds(t, items, TimelineKindAssistantText, TimelineKindApproval)
		assertTimelineIDs(t, items, "msg:2:0:text", "approval:appr-ghost")
		last := items[len(items)-1]
		if last.ApprovalID != "appr-ghost" || last.Approval == nil || last.Approval.Approval == nil {
			t.Fatalf("兜底审批条目不正确: %+v", last)
		}
		if last.Approval.Approval.ID != "appr-ghost" || last.Approval.Card == nil || last.Approval.Card.ApprovalID != "appr-ghost" {
			t.Fatalf("兜底审批内嵌视图/卡片不正确: %+v", last.Approval)
		}
	})

	t.Run("无 requestID 事件按时间排序", func(t *testing.T) {
		run := model.AssistantRun{ID: "run-1", SessionID: "session-1", Status: model.AssistantRunStatusCompleted, StartedAt: t0}
		before := timelineEventRow(t, 1, "", timelineUserChoice("before"))
		before.CreatedAt = t0.Add(-time.Minute)
		runEvent := timelineEventRow(t, 2, "run-1", timelineAssistantChoice("run text"))
		runEvent.CreatedAt = t0
		after := timelineEventRow(t, 3, "", timelineUserChoice("after"))
		after.CreatedAt = t0.Add(time.Minute)
		items := buildTimeline(timelineInput{
			runs:          []model.AssistantRun{run},
			sessionEvents: []model.AssistantSessionEvent{before, runEvent, after},
		})
		assertTimelineKinds(t, items, TimelineKindUserMessage, TimelineKindAssistantText, TimelineKindUserMessage)
		assertTimelineIDs(t, items, "msg:1:0:user", "msg:2:0:text", "msg:3:0:user")
		if items[0].Content != "before" || items[1].Content != "run text" || items[2].Content != "after" {
			t.Fatalf("孤立事件时间排序不正确: %q, %q, %q", items[0].Content, items[1].Content, items[2].Content)
		}
		if items[0].RunID != "" || items[2].RunID != "" {
			t.Fatalf("无归属事件不应带 run_id: %q, %q", items[0].RunID, items[2].RunID)
		}
	})
}

func TestTimelineToolResultStatusAndLegacyFile(t *testing.T) {
	statusCases := []struct {
		name       string
		result     string
		wantStatus string
		wantError  string
	}{
		{"错误信封", `{"ok":false,"error":"boom"}`, TimelineToolStatusError, "boom"},
		{"ok:false 仅业务字段", `{"ok":false,"note":"business"}`, TimelineToolStatusCompleted, ""},
		{"ok:false 无错误或状态键", `{"ok":false}`, TimelineToolStatusCompleted, ""},
		{"ok:true", `{"ok":true}`, TimelineToolStatusCompleted, ""},
		{"ok:false 带 status 键", `{"ok":false,"status":"failed","error":"broken"}`, TimelineToolStatusError, "broken"},
	}
	for _, tc := range statusCases {
		t.Run(tc.name, func(t *testing.T) {
			status, errText := timelineToolResultStatus(json.RawMessage(tc.result))
			if status != tc.wantStatus || errText != tc.wantError {
				t.Fatalf("timelineToolResultStatus(%s) = (%q, %q), 期望 (%q, %q)", tc.result, status, errText, tc.wantStatus, tc.wantError)
			}
		})
	}

	fileCases := []struct {
		name      string
		result    string
		wantCount int
		wantQuery string
	}{
		{"缺 query 键的旧格式", `{"ok":true,"file_ready":true,"operation":"export_usage","method":"GET","path":"/admin/usage/export","filename_hint":"usage-export.csv"}`, 0, ""},
		{"非法 JSON", `{not json`, 0, ""},
		{"非文件结果", `{"ok":true}`, 0, ""},
		{"有效文件结果", `{"ok":true,"file_ready":true,"operation":"export_usage","method":"GET","path":"/admin/usage/export","query":"format=csv"}`, 1, "format=csv"},
		{"空 query 键仍重建文件", `{"ok":true,"file_ready":true,"operation":"export_usage","method":"GET","path":"/admin/usage/export","query":""}`, 1, ""},
		{"错误信封仍重建文件", `{"ok":false,"error":"boom","file_ready":true,"operation":"export_usage","method":"GET","path":"/admin/usage/export","query":"format=csv"}`, 1, "format=csv"},
	}
	for _, tc := range fileCases {
		t.Run(tc.name, func(t *testing.T) {
			files := timelineFilesFromToolResult(json.RawMessage(tc.result))
			if len(files) != tc.wantCount {
				t.Fatalf("timelineFilesFromToolResult(%s) 数量 = %d, 期望 %d", tc.result, len(files), tc.wantCount)
			}
			if tc.wantCount == 1 {
				if files[0].Query != tc.wantQuery || files[0].Operation != "export_usage" || files[0].Path != "/admin/usage/export" || files[0].Method != "GET" {
					t.Fatalf("文件载荷不正确: %+v", files[0])
				}
			}
		})
	}

	t.Run("错误信封同时重建文件卡", func(t *testing.T) {
		t0 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
		run := model.AssistantRun{ID: "run-1", SessionID: "session-1", Status: model.AssistantRunStatusCompleted, StartedAt: t0}
		events := []model.AssistantSessionEvent{
			timelineEventRow(t, 1, "run-1", timelineAssistantChoice("calling", timelineToolCallSpec("call-1", "export_usage", `{"operation":"export_usage"}`))),
			timelineEventRow(t, 2, "run-1", timelineToolChoice("call-1", "export_usage", `{"ok":false,"error":"boom","file_ready":true,"operation":"export_usage","method":"GET","path":"/admin/usage/export","query":"format=csv"}`)),
		}
		approval := timelineApprovalView("appr-1", "run-1", "call-1", model.AssistantApprovalStatusExecuted, t0)
		cards := map[string]*ApprovalCard{"appr-1": timelineApprovalCard("appr-1", "run-1", "call-1")}
		items := buildTimeline(timelineInput{
			runs:          []model.AssistantRun{run},
			sessionEvents: events,
			approvals:     []ApprovalView{approval},
			approvalCards: cards,
		})
		toolCall := timelineFindItem(t, items, "tc:run-1:call-1")
		if toolCall.Status != TimelineToolStatusError || toolCall.Error != "boom" {
			t.Fatalf("错误结果判定不正确: status=%q error=%q", toolCall.Status, toolCall.Error)
		}
		if len(toolCall.Files) != 1 || toolCall.Files[0].Query != "format=csv" {
			t.Fatalf("错误信封下的文件卡未重建: %+v", toolCall.Files)
		}
	})

	t.Run("时间线不含内部字段", func(t *testing.T) {
		t0 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
		run := model.AssistantRun{ID: "run-1", SessionID: "session-1", Status: model.AssistantRunStatusCompleted, StartedAt: t0}
		events := []model.AssistantSessionEvent{
			timelineEventRow(t, 1, "run-1", timelineAssistantChoice("calling", timelineToolCallSpec("call-1", "export_usage", `{"operation":"export_usage"}`))),
			timelineEventRow(t, 2, "run-1", timelineToolChoice("call-1", "export_usage", `{"ok":true,"rows":1}`)),
		}
		approval := timelineApprovalView("appr-1", "run-1", "call-1", model.AssistantApprovalStatusExecuted, t0)
		cards := map[string]*ApprovalCard{"appr-1": timelineApprovalCard("appr-1", "run-1", "call-1")}
		items := buildTimeline(timelineInput{
			runs:          []model.AssistantRun{run},
			sessionEvents: events,
			approvals:     []ApprovalView{approval},
			approvalCards: cards,
		})
		raw, err := json.Marshal(items)
		if err != nil {
			t.Fatalf("序列化时间线失败: %v", err)
		}
		for _, field := range []string{"arguments_enc", "args_sha256"} {
			if strings.Contains(string(raw), field) {
				t.Errorf("时间线 JSON 不应包含内部字段 %s: %s", field, string(raw))
			}
		}
	})
}
