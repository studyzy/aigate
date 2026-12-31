//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

// 管理助手时间线：类型定义与纯构造器。已结束 run 由会话事件、审批视图/卡片与 run 终态重建；
// 活动 run 的用户消息取会话事件，其余条目只取该 run 的 run 事件；只消费脱敏后的数据。

package assistant

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	trpcevent "trpc.group/trpc-go/trpc-agent-go/event"

	"github.com/tencentcloud/aigate/internal/model"
)

// 时间线条目类型（TimelineItem.Kind）。
const (
	// TimelineKindUserMessage 用户消息。
	TimelineKindUserMessage = "user_message"
	// TimelineKindAssistantText 助手一段文本。
	TimelineKindAssistantText = "assistant_text"
	// TimelineKindToolCall 一次工具调用的完整条目。
	TimelineKindToolCall = "tool_call"
	// TimelineKindToolResult 无法挂到工具调用的孤立工具结果。
	TimelineKindToolResult = "tool_result"
	// TimelineKindApproval 无法挂到工具调用的兜底审批条目。
	TimelineKindApproval = "approval"
	// TimelineKindFile 无法挂到工具调用的兜底文件条目。
	TimelineKindFile = "file"
	// TimelineKindError 运行失败/中止的错误条目。
	TimelineKindError = "error"
	// TimelineKindStopped 运行被停止的条目。
	TimelineKindStopped = "stopped"
)

// 工具调用条目状态（TimelineItem.Status）。
const (
	// TimelineToolStatusRequested 已请求、尚无结果。
	TimelineToolStatusRequested = "requested"
	// TimelineToolStatusCompleted 工具结果已收到（含 ok:false 业务信封）。
	TimelineToolStatusCompleted = "completed"
	// TimelineToolStatusError 工具结果表示执行错误。
	TimelineToolStatusError = "error"
)

// TimelineApproval 是挂在工具调用内或兜底审批条目上的审批数据。
type TimelineApproval struct {
	Card     *ApprovalCard `json:"card"`
	Approval *ApprovalView `json:"approval,omitempty"`
}

// TimelineItem 是时间线中的一条有序条目；字段按 kind 取用，空值不输出。
type TimelineItem struct {
	ID         string            `json:"id"`
	Kind       string            `json:"kind"`
	RunID      string            `json:"run_id,omitempty"`
	Content    string            `json:"content,omitempty"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	ToolName   string            `json:"tool_name,omitempty"`
	Operation  string            `json:"operation,omitempty"`
	Arguments  json.RawMessage   `json:"arguments,omitempty"`
	Status     string            `json:"status,omitempty"`
	Result     json.RawMessage   `json:"result,omitempty"`
	Error      string            `json:"error,omitempty"`
	Approval   *TimelineApproval `json:"approval,omitempty"`
	Files      []FileReady       `json:"files,omitempty"`
	ApprovalID string            `json:"approval_id,omitempty"`
	File       *FileReady        `json:"file,omitempty"`
	Code       string            `json:"code,omitempty"`
	Message    string            `json:"message,omitempty"`
}

// timelineInput 是 buildTimeline 的输入快照：run 列表（含活动 run）、活动 run ID、
// 会话事件行、审批视图与按审批 ID 索引的卡片、活动 run 的 run 事件。
type timelineInput struct {
	runs            []model.AssistantRun
	activeRunID     string
	sessionEvents   []model.AssistantSessionEvent
	approvals       []ApprovalView
	approvalCards   map[string]*ApprovalCard
	activeRunEvents []Event
}

// timelineToolCall 是解析后的工具调用声明。
type timelineToolCall struct {
	id        string
	name      string
	operation string
	args      json.RawMessage
}

// timelineChoice 是解析后的单条 choice 消息投影。
type timelineChoice struct {
	index     int
	role      string
	content   string
	toolID    string
	toolName  string
	toolCalls []timelineToolCall
}

// timelineSessionEvent 是解析后的会话事件行。
type timelineSessionEvent struct {
	rowID     uint
	createdAt time.Time
	requestID string
	choices   []timelineChoice
}

// buildTimeline 把会话事件、run 事件、审批与 run 终态重建为有序时间线条目。
// 已结束 run 按 (started_at, id) 输出块；活动 run 块内用户消息在前、其余来自 run 事件；
// 无归属 run 的会话事件按 created_at 与 run 的 started_at 混合排序；无归属审批追加在末尾。
func buildTimeline(in timelineInput) []TimelineItem {
	items := make([]TimelineItem, 0)
	runs := make([]model.AssistantRun, len(in.runs))
	copy(runs, in.runs)
	sort.SliceStable(runs, func(i, j int) bool {
		if !runs[i].StartedAt.Equal(runs[j].StartedAt) {
			return runs[i].StartedAt.Before(runs[j].StartedAt)
		}
		return runs[i].ID < runs[j].ID
	})
	runSet := make(map[string]struct{}, len(runs))
	for i := range runs {
		runSet[runs[i].ID] = struct{}{}
	}

	parsed := make([]timelineSessionEvent, 0, len(in.sessionEvents))
	for i := range in.sessionEvents {
		if ev, ok := parseTimelineSessionEvent(in.sessionEvents[i]); ok {
			parsed = append(parsed, ev)
		}
	}
	sort.SliceStable(parsed, func(i, j int) bool { return parsed[i].rowID < parsed[j].rowID })
	eventsByRun := make(map[string][]timelineSessionEvent)
	unmatchedEvents := make([]timelineSessionEvent, 0)
	for i := range parsed {
		if _, ok := runSet[parsed[i].requestID]; ok {
			eventsByRun[parsed[i].requestID] = append(eventsByRun[parsed[i].requestID], parsed[i])
			continue
		}
		unmatchedEvents = append(unmatchedEvents, parsed[i])
	}

	approvals := make([]ApprovalView, len(in.approvals))
	copy(approvals, in.approvals)
	sort.SliceStable(approvals, func(i, j int) bool {
		if !approvals[i].CreatedAt.Equal(approvals[j].CreatedAt) {
			return approvals[i].CreatedAt.Before(approvals[j].CreatedAt)
		}
		return approvals[i].ID < approvals[j].ID
	})
	approvalsByRun := make(map[string][]ApprovalView)
	unmatchedApprovals := make([]ApprovalView, 0)
	for i := range approvals {
		if _, ok := runSet[approvals[i].RunID]; ok {
			approvalsByRun[approvals[i].RunID] = append(approvalsByRun[approvals[i].RunID], approvals[i])
			continue
		}
		unmatchedApprovals = append(unmatchedApprovals, approvals[i])
	}

	activeRunEvents := make([]Event, len(in.activeRunEvents))
	copy(activeRunEvents, in.activeRunEvents)
	sort.SliceStable(activeRunEvents, func(i, j int) bool { return activeRunEvents[i].ID < activeRunEvents[j].ID })

	type timelineChunk struct {
		at      time.Time
		isEvent bool
		rowID   uint
		runID   string
		items   []TimelineItem
	}
	chunks := make([]timelineChunk, 0, len(runs)+len(unmatchedEvents))
	for i := range runs {
		run := runs[i]
		var runItems []TimelineItem
		if in.activeRunID != "" && run.ID == in.activeRunID {
			runItems = buildActiveRunItems(run.ID, eventsByRun[run.ID], activeRunEvents)
		} else {
			runItems = buildHistoryRunItems(run.ID, eventsByRun[run.ID])
		}
		runItems = mountRunApprovals(runItems, run.ID, approvalsByRun[run.ID], in.approvalCards)
		runItems = appendRunTerminalMarker(runItems, run)
		chunks = append(chunks, timelineChunk{at: run.StartedAt, runID: run.ID, items: runItems})
	}
	for i := range unmatchedEvents {
		ev := unmatchedEvents[i]
		evItems := buildHistoryRunItems("", []timelineSessionEvent{ev})
		if len(evItems) == 0 {
			continue
		}
		chunks = append(chunks, timelineChunk{at: ev.createdAt, isEvent: true, rowID: ev.rowID, items: evItems})
	}
	sort.SliceStable(chunks, func(i, j int) bool {
		if !chunks[i].at.Equal(chunks[j].at) {
			return chunks[i].at.Before(chunks[j].at)
		}
		if chunks[i].isEvent != chunks[j].isEvent {
			return !chunks[i].isEvent
		}
		if chunks[i].isEvent {
			return chunks[i].rowID < chunks[j].rowID
		}
		return chunks[i].runID < chunks[j].runID
	})
	for i := range chunks {
		items = append(items, chunks[i].items...)
	}
	for i := range unmatchedApprovals {
		items = append(items, timelineApprovalFallbackItem("", unmatchedApprovals[i], in.approvalCards))
	}
	return dedupeTimelineIDs(items)
}

// parseTimelineSessionEvent 解析单条会话事件行：Message 为空时回落 Delta，跳过空消息与
// runner.completion 事件；损坏事件跳过。
func parseTimelineSessionEvent(row model.AssistantSessionEvent) (timelineSessionEvent, bool) {
	out := timelineSessionEvent{rowID: row.ID, createdAt: row.CreatedAt}
	var evt trpcevent.Event
	if err := json.Unmarshal([]byte(row.Event), &evt); err != nil {
		return out, false
	}
	if evt.Response == nil || evt.Response.Object == "runner.completion" {
		return out, false
	}
	out.requestID = evt.RequestID
	for ci, choice := range evt.Response.Choices {
		msg := choice.Message
		if msg.Role == "" && msg.Content == "" && msg.ToolID == "" && len(msg.ToolCalls) == 0 {
			msg = choice.Delta
		}
		switch string(msg.Role) {
		case "user":
			if msg.Content == "" {
				continue
			}
			out.choices = append(out.choices, timelineChoice{index: ci, role: "user", content: msg.Content})
		case "assistant":
			calls := make([]timelineToolCall, 0, len(msg.ToolCalls))
			for _, tc := range msg.ToolCalls {
				args := historyRawValue([]byte(tc.Function.Arguments))
				calls = append(calls, timelineToolCall{
					id:        tc.ID,
					name:      tc.Function.Name,
					operation: historyOperation(args),
					args:      args,
				})
			}
			if msg.Content == "" && len(calls) == 0 {
				continue
			}
			out.choices = append(out.choices, timelineChoice{index: ci, role: "assistant", content: msg.Content, toolCalls: calls})
		case "tool":
			out.choices = append(out.choices, timelineChoice{
				index:    ci,
				role:     "tool",
				content:  msg.Content,
				toolID:   msg.ToolID,
				toolName: msg.ToolName,
			})
		}
	}
	return out, true
}

// buildHistoryRunItems 按会话事件顺序重建一个已结束 run 的条目块（runID 为空表示事件无归属）。
func buildHistoryRunItems(runID string, events []timelineSessionEvent) []TimelineItem {
	items := make([]TimelineItem, 0)
	for i := range events {
		ev := events[i]
		for j := range ev.choices {
			choice := ev.choices[j]
			switch choice.role {
			case "user":
				items = append(items, TimelineItem{
					ID:      fmt.Sprintf("msg:%d:%d:user", ev.rowID, choice.index),
					Kind:    TimelineKindUserMessage,
					RunID:   runID,
					Content: choice.content,
				})
			case "assistant":
				if choice.content != "" {
					items = append(items, TimelineItem{
						ID:      fmt.Sprintf("msg:%d:%d:text", ev.rowID, choice.index),
						Kind:    TimelineKindAssistantText,
						RunID:   runID,
						Content: choice.content,
					})
				}
				for ti := range choice.toolCalls {
					tc := choice.toolCalls[ti]
					id := timelineHistoryToolCallID(runID, ev.rowID, choice.index, ti, tc.id)
					if idx := timelineItemIndexByID(items, id); idx >= 0 {
						items[idx].ToolCallID = tc.id
						items[idx].ToolName = tc.name
						items[idx].Operation = tc.operation
						items[idx].Arguments = tc.args
						continue
					}
					items = append(items, TimelineItem{
						ID:         id,
						Kind:       TimelineKindToolCall,
						RunID:      runID,
						ToolCallID: tc.id,
						ToolName:   tc.name,
						Operation:  tc.operation,
						Arguments:  tc.args,
						Status:     TimelineToolStatusRequested,
					})
				}
			case "tool":
				result := historyRawValue([]byte(choice.content))
				status, errText := timelineToolResultStatus(result)
				files := timelineFilesFromToolResult(result)
				attached := false
				if choice.toolID != "" {
					for idx := len(items) - 1; idx >= 0; idx-- {
						if items[idx].Kind != TimelineKindToolCall || items[idx].ToolCallID != choice.toolID {
							continue
						}
						items[idx].Result = result
						items[idx].Status = status
						items[idx].Error = errText
						items[idx].Files = files
						attached = true
						break
					}
				}
				if attached || choice.content == "" {
					continue
				}
				items = append(items, TimelineItem{
					ID:         fmt.Sprintf("tr:%d:%d", ev.rowID, choice.index),
					Kind:       TimelineKindToolResult,
					RunID:      runID,
					ToolCallID: choice.toolID,
					ToolName:   choice.toolName,
					Result:     result,
					Status:     status,
					Error:      errText,
				})
				for fi := range files {
					file := files[fi]
					items = append(items, TimelineItem{
						ID:    fmt.Sprintf("file:%d:%d:%d", ev.rowID, choice.index, fi),
						Kind:  TimelineKindFile,
						RunID: runID,
						File:  &file,
					})
				}
			}
		}
	}
	return items
}

// buildActiveRunItems 重建活动 run 的条目块：用户消息来自会话事件，其余只按 run 事件 seq 处理。
func buildActiveRunItems(runID string, events []timelineSessionEvent, runEvents []Event) []TimelineItem {
	items := make([]TimelineItem, 0)
	for i := range events {
		ev := events[i]
		for j := range ev.choices {
			choice := ev.choices[j]
			if choice.role != "user" || choice.content == "" {
				continue
			}
			items = append(items, TimelineItem{
				ID:      fmt.Sprintf("msg:%d:%d:user", ev.rowID, choice.index),
				Kind:    TimelineKindUserMessage,
				RunID:   runID,
				Content: choice.content,
			})
		}
	}
	toolCallCount := 0
	for i := range runEvents {
		ev := runEvents[i]
		switch ev.Type {
		case EventTypeMessageDelta:
			var payload MessageDeltaPayload
			if err := json.Unmarshal(ev.Payload, &payload); err != nil || payload.Content == "" {
				continue
			}
			if n := len(items); n > 0 && items[n-1].Kind == TimelineKindAssistantText {
				items[n-1].Content += payload.Content
				continue
			}
			items = append(items, TimelineItem{
				ID:      fmt.Sprintf("run:%s:text:%d", runID, toolCallCount+1),
				Kind:    TimelineKindAssistantText,
				RunID:   runID,
				Content: payload.Content,
			})
		case EventTypeToolCall:
			var payload ToolCallPayload
			if err := json.Unmarshal(ev.Payload, &payload); err != nil {
				continue
			}
			itemID := fmt.Sprintf("tc-ev:%s:%d", runID, ev.ID)
			if payload.ToolCallID != "" {
				itemID = fmt.Sprintf("tc:%s:%s", runID, payload.ToolCallID)
			}
			if idx := timelineItemIndexByID(items, itemID); idx >= 0 && items[idx].Kind == TimelineKindToolCall {
				items[idx].ToolCallID = payload.ToolCallID
				if payload.ToolName != "" {
					items[idx].ToolName = payload.ToolName
				}
				if payload.Operation != "" {
					items[idx].Operation = payload.Operation
				}
				if len(payload.Arguments) > 0 {
					items[idx].Arguments = cloneTimelineRaw(payload.Arguments)
				}
				continue
			}
			toolCallCount++
			items = append(items, TimelineItem{
				ID:         itemID,
				Kind:       TimelineKindToolCall,
				RunID:      runID,
				ToolCallID: payload.ToolCallID,
				ToolName:   payload.ToolName,
				Operation:  payload.Operation,
				Arguments:  cloneTimelineRaw(payload.Arguments),
				Status:     TimelineToolStatusRequested,
			})
		case EventTypeToolResult:
			var payload ToolResultPayload
			if err := json.Unmarshal(ev.Payload, &payload); err != nil {
				continue
			}
			result := cloneTimelineRaw(payload.Result)
			status := payload.Status
			errText := payload.Error
			if status == "" {
				computedStatus, computedErr := timelineToolResultStatus(result)
				status = computedStatus
				if errText == "" {
					errText = computedErr
				}
			}
			attached := false
			if payload.ToolCallID != "" {
				for idx := len(items) - 1; idx >= 0; idx-- {
					if items[idx].Kind != TimelineKindToolCall || items[idx].ToolCallID != payload.ToolCallID {
						continue
					}
					items[idx].Result = result
					items[idx].Status = status
					items[idx].Error = errText
					if items[idx].ToolName == "" && payload.ToolName != "" {
						items[idx].ToolName = payload.ToolName
					}
					attached = true
					break
				}
			}
			if attached {
				continue
			}
			items = append(items, TimelineItem{
				ID:         fmt.Sprintf("tr:%s:%d", runID, ev.ID),
				Kind:       TimelineKindToolResult,
				RunID:      runID,
				ToolCallID: payload.ToolCallID,
				ToolName:   payload.ToolName,
				Result:     result,
				Status:     status,
				Error:      errText,
			})
		case EventTypeFileReady:
			var payload FileReady
			if err := json.Unmarshal(ev.Payload, &payload); err != nil {
				continue
			}
			file := payload
			file.ToolCallID = ""
			attached := false
			if payload.ToolCallID != "" {
				for idx := len(items) - 1; idx >= 0; idx-- {
					if items[idx].Kind != TimelineKindToolCall || items[idx].ToolCallID != payload.ToolCallID {
						continue
					}
					items[idx].Files = appendFileReadyUnique(items[idx].Files, file)
					attached = true
					break
				}
			}
			if attached {
				continue
			}
			fileCopy := file
			items = append(items, TimelineItem{
				ID:    fmt.Sprintf("file:%s:%d", runID, ev.ID),
				Kind:  TimelineKindFile,
				RunID: runID,
				File:  &fileCopy,
			})
		case EventTypeError:
			var payload ErrorPayload
			if err := json.Unmarshal(ev.Payload, &payload); err != nil {
				payload = ErrorPayload{}
			}
			items = ensureTimelineErrorItem(items, runID, payload.Code, payload.Message)
		default:
			// approval_required / approval_resolved / done 等不产生条目。
		}
	}
	return items
}

// mountRunApprovals 把一个 run 的审批按 (created_at, id) 顺序挂载：优先挂到同 tool_call_id
// 且尚无审批的工具调用；否则作为 approval 兜底条目紧跟该工具调用或追加在末尾。
func mountRunApprovals(items []TimelineItem, runID string, approvals []ApprovalView, cards map[string]*ApprovalCard) []TimelineItem {
	for i := range approvals {
		view := approvals[i]
		toolCallIdx := -1
		if view.ToolCallID != "" {
			for idx := range items {
				if items[idx].Kind == TimelineKindToolCall && items[idx].ToolCallID == view.ToolCallID {
					toolCallIdx = idx
					break
				}
			}
		}
		if toolCallIdx >= 0 && items[toolCallIdx].Approval == nil {
			items[toolCallIdx].Approval = &TimelineApproval{Card: cards[view.ID], Approval: &view}
			continue
		}
		fallback := timelineApprovalFallbackItem(runID, view, cards)
		if toolCallIdx >= 0 {
			insertAt := toolCallIdx + 1
			for insertAt < len(items) && items[insertAt].Kind == TimelineKindApproval && items[insertAt].ApprovalID != "" {
				insertAt++
			}
			items = insertTimelineItem(items, insertAt, fallback)
			continue
		}
		items = append(items, fallback)
	}
	return items
}

// timelineApprovalFallbackItem 构造兜底审批条目（ID approval:<approval_id>）。
func timelineApprovalFallbackItem(runID string, view ApprovalView, cards map[string]*ApprovalCard) TimelineItem {
	return TimelineItem{
		ID:         "approval:" + view.ID,
		Kind:       TimelineKindApproval,
		RunID:      runID,
		ApprovalID: view.ID,
		Approval:   &TimelineApproval{Card: cards[view.ID], Approval: &view},
	}
}

// appendRunTerminalMarker 按 run 终态追加 error/stopped 标记（completed 或进行中不追加）。
func appendRunTerminalMarker(items []TimelineItem, run model.AssistantRun) []TimelineItem {
	switch run.Status {
	case model.AssistantRunStatusFailed:
		return ensureTimelineErrorItem(items, run.ID, run.ErrorCode, run.ErrorMessage)
	case model.AssistantRunStatusAborted:
		if strings.TrimSpace(run.ErrorCode) != "" {
			return ensureTimelineErrorItem(items, run.ID, run.ErrorCode, run.ErrorMessage)
		}
		return ensureTimelineStoppedItem(items, run.ID)
	case model.AssistantRunStatusCancelled:
		return ensureTimelineStoppedItem(items, run.ID)
	default:
		return items
	}
}

// ensureTimelineErrorItem 保证存在 run:<run_id>:error 条目并写入 code/message（同 ID 更新）。
func ensureTimelineErrorItem(items []TimelineItem, runID, code, message string) []TimelineItem {
	id := fmt.Sprintf("run:%s:error", runID)
	for i := range items {
		if items[i].ID != id {
			continue
		}
		items[i].Kind = TimelineKindError
		items[i].Code = code
		items[i].Message = message
		return items
	}
	return append(items, TimelineItem{ID: id, Kind: TimelineKindError, RunID: runID, Code: code, Message: message})
}

// ensureTimelineStoppedItem 保证存在 run:<run_id>:stopped 条目（同 ID 不重复追加）。
func ensureTimelineStoppedItem(items []TimelineItem, runID string) []TimelineItem {
	id := fmt.Sprintf("run:%s:stopped", runID)
	if timelineItemIndexByID(items, id) >= 0 {
		return items
	}
	return append(items, TimelineItem{ID: id, Kind: TimelineKindStopped, RunID: runID})
}

// timelineToolResultStatus 判定工具结果状态：仅当结果是 JSON 对象、ok === false 且存在
// error/status 字段时判为 error 并取 error 字符串；其余（含 ok:false 业务字段）为 completed。
// 历史重建与实时事件映射共用该判定。
func timelineToolResultStatus(result json.RawMessage) (status string, errText string) {
	status = TimelineToolStatusCompleted
	if len(result) == 0 {
		return status, ""
	}
	var decoded map[string]any
	if err := json.Unmarshal(result, &decoded); err != nil {
		return status, ""
	}
	if ok, exists := decoded["ok"].(bool); exists && !ok {
		_, hasError := decoded["error"]
		_, hasStatus := decoded["status"]
		if hasError || hasStatus {
			status = TimelineToolStatusError
			if message, ok := decoded["error"].(string); ok {
				errText = message
			}
		}
	}
	return status, errText
}

// timelineFilesFromToolResult 从工具结果 JSON 重建文件卡：要求 file_ready === true、
// 非空 operation/path 且存在 query 键（缺 query 的旧格式跳过）；非文件/非法 JSON 返回空。
func timelineFilesFromToolResult(result json.RawMessage) []FileReady {
	if len(result) == 0 {
		return nil
	}
	var payload struct {
		FileReady    *bool   `json:"file_ready"`
		Operation    string  `json:"operation"`
		Method       string  `json:"method"`
		Path         string  `json:"path"`
		Query        *string `json:"query"`
		FilenameHint string  `json:"filename_hint"`
	}
	if err := json.Unmarshal(result, &payload); err != nil {
		return nil
	}
	if payload.FileReady == nil || !*payload.FileReady {
		return nil
	}
	if strings.TrimSpace(payload.Operation) == "" || strings.TrimSpace(payload.Path) == "" || payload.Query == nil {
		return nil
	}
	return []FileReady{{
		Operation:    payload.Operation,
		Method:       payload.Method,
		Path:         payload.Path,
		Query:        *payload.Query,
		FilenameHint: payload.FilenameHint,
	}}
}

// timelineHistoryToolCallID 按 ID 规则生成历史 tool_call 条目的 ID。
func timelineHistoryToolCallID(runID string, rowID uint, choiceIndex, callIndex int, toolCallID string) string {
	if runID != "" && toolCallID != "" {
		return "tc:" + runID + ":" + toolCallID
	}
	return fmt.Sprintf("tc-ev:%d:%d:%d", rowID, choiceIndex, callIndex)
}

// appendFileReadyUnique 按 operation+method+path+query 去重后追加文件卡。
func appendFileReadyUnique(files []FileReady, file FileReady) []FileReady {
	key := file.Operation + "\x00" + file.Method + "\x00" + file.Path + "\x00" + file.Query
	for i := range files {
		existing := files[i].Operation + "\x00" + files[i].Method + "\x00" + files[i].Path + "\x00" + files[i].Query
		if existing == key {
			return files
		}
	}
	return append(files, file)
}

// cloneTimelineRaw 复制原始 JSON，避免与事件载荷共享底层数组；空值返回 nil。
func cloneTimelineRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	out := make(json.RawMessage, len(raw))
	copy(out, raw)
	return out
}

// timelineItemIndexByID 返回指定 ID 条目的下标，不存在返回 -1。
func timelineItemIndexByID(items []TimelineItem, id string) int {
	for i := range items {
		if items[i].ID == id {
			return i
		}
	}
	return -1
}

// insertTimelineItem 在下标 pos 处插入条目并保持原顺序。
func insertTimelineItem(items []TimelineItem, pos int, item TimelineItem) []TimelineItem {
	if pos < 0 {
		pos = 0
	}
	if pos >= len(items) {
		return append(items, item)
	}
	items = append(items, TimelineItem{})
	copy(items[pos+1:], items[pos:])
	items[pos] = item
	return items
}

// dedupeTimelineIDs 对异常数据造成的重复 ID 追加序号兜底，正常路径保持不变。
func dedupeTimelineIDs(items []TimelineItem) []TimelineItem {
	seen := make(map[string]int, len(items))
	for i := range items {
		id := items[i].ID
		if _, ok := seen[id]; !ok {
			seen[id] = 1
			continue
		}
		suffix := seen[id] + 1
		candidate := fmt.Sprintf("%s#%d", id, suffix)
		for {
			if _, exists := seen[candidate]; !exists {
				break
			}
			suffix++
			candidate = fmt.Sprintf("%s#%d", id, suffix)
		}
		items[i].ID = candidate
		seen[id] = suffix
		seen[candidate] = 1
	}
	return items
}
