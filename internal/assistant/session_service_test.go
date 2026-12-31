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
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	trpcevent "trpc.group/trpc-go/trpc-agent-go/event"
	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/session"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

// newSessionTestStore 创建隔离的临时 SQLite Store（已 AutoMigrate，测试结束关闭）。
func newSessionTestStore(t *testing.T) *model.Store {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "assistant.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("打开临时 Store 失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// assistantSessionKey 构造助手会话键（UserID 为管理员 id 的十进制文本）。
func assistantSessionKey(adminID uint, sessionID string) session.Key {
	return session.Key{
		AppName:   assistant.AssistantAppName,
		UserID:    strconv.FormatUint(uint64(adminID), 10),
		SessionID: sessionID,
	}
}

func assistantUserEvent(content string) *trpcevent.Event {
	return &trpcevent.Event{Response: &trpcmodel.Response{
		Object:  trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleUser, Content: content}}},
	}}
}

func assistantAssistantEvent(content string) *trpcevent.Event {
	return &trpcevent.Event{Response: &trpcmodel.Response{
		Object:  trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: content}}},
	}}
}

func assistantToolCallEvent(callID, toolName, args string) *trpcevent.Event {
	return &trpcevent.Event{Response: &trpcmodel.Response{
		Object: trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{
			Role: trpcmodel.RoleAssistant,
			ToolCalls: []trpcmodel.ToolCall{{
				ID:   callID,
				Type: "function",
				Function: trpcmodel.FunctionDefinitionParam{
					Name:      toolName,
					Arguments: []byte(args),
				},
			}},
		}}},
	}}
}

func assistantToolResultEvent(callID, toolName, content string) *trpcevent.Event {
	return &trpcevent.Event{Response: &trpcmodel.Response{
		Object: trpcmodel.ObjectTypeToolResponse,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{
			Role:     trpcmodel.RoleTool,
			ToolID:   callID,
			ToolName: toolName,
			Content:  content,
		}}},
	}}
}

func TestSessionServiceLifecycle(t *testing.T) {
	ctx := context.Background()
	store := newSessionTestStore(t)
	svc := assistant.NewSessionService(store)
	var _ session.Service = svc

	key := assistantSessionKey(7, "sess-main")
	initialState := session.StateMap{
		"temp:count": []byte(`"2"`),
		"temp:plain": []byte("plain-text"),
		"temp:data":  []byte(`{"api_key":"raw-key-value","note":"ok"}`),
		"password":   []byte(`"hunter2"`),
		"temp:nil":   nil,
	}
	created, err := svc.CreateSession(ctx, key, initialState)
	if err != nil {
		t.Fatalf("CreateSession 失败: %v", err)
	}
	if created.ID != "sess-main" || created.AppName != assistant.AssistantAppName || created.UserID != "7" {
		t.Fatalf("CreateSession 返回的会话字段不正确: %+v", created)
	}
	if created.Hash != session.NewSession(assistant.AssistantAppName, "7", "sess-main").Hash {
		t.Fatalf("CreateSession 返回的 Hash 与框架不一致: %d", created.Hash)
	}
	if created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("CreateSession 未返回创建/更新时间")
	}
	if got, ok := created.GetState("temp:count"); !ok || string(got) != `"2"` {
		t.Fatalf("合法 JSON 字符串状态未原样保留: %q, %v", got, ok)
	}
	if got, ok := created.GetState("temp:plain"); !ok || string(got) != "plain-text" {
		t.Fatalf("普通文本状态未原样保留: %q, %v", got, ok)
	}
	data, _ := created.GetState("temp:data")
	if strings.Contains(string(data), "raw-key-value") || !strings.Contains(string(data), "[REDACTED]") || !strings.Contains(string(data), `"note":"ok"`) {
		t.Fatalf("会话状态未按字段脱敏或破坏了结构: %s", data)
	}
	if got, ok := created.GetState("password"); !ok || string(got) != "[REDACTED]" {
		t.Fatalf("敏感键状态未整体脱敏: %q, %v", got, ok)
	}
	if got, ok := created.GetState("temp:nil"); !ok || got != nil {
		t.Fatalf("nil 状态未保留: %v, %v", got, ok)
	}

	got, err := svc.GetSession(ctx, key)
	if err != nil {
		t.Fatalf("GetSession 失败: %v", err)
	}
	if got == nil {
		t.Fatalf("GetSession 未返回已创建会话")
	}
	if got.GetEventCount() != 0 {
		t.Fatalf("新会话事件数应为 0，实际 %d", got.GetEventCount())
	}
	if got.Hash != created.Hash {
		t.Fatalf("GetSession 返回的 Hash 不一致")
	}
	if v, ok := got.GetState("temp:count"); !ok || string(v) != `"2"` {
		t.Fatalf("GetSession 未恢复合法 JSON 字符串状态: %q, %v", v, ok)
	}
	if v, ok := got.GetState("temp:plain"); !ok || string(v) != "plain-text" {
		t.Fatalf("GetSession 未恢复普通文本状态: %q, %v", v, ok)
	}
	if v, ok := got.GetState("password"); !ok || string(v) != "[REDACTED]" {
		t.Fatalf("GetSession 读到了未脱敏的敏感状态: %q, %v", v, ok)
	}
	if v, ok := got.GetState("temp:nil"); !ok || v != nil {
		t.Fatalf("GetSession 未恢复 nil 状态: %v, %v", v, ok)
	}

	missing, err := svc.GetSession(ctx, assistantSessionKey(7, "missing"))
	if err != nil {
		t.Fatalf("GetSession 未找到应返回 (nil, nil)，实际错误: %v", err)
	}
	if missing != nil {
		t.Fatalf("GetSession 未找到应返回 nil")
	}
	other, err := svc.GetSession(ctx, assistantSessionKey(8, "sess-main"))
	if err != nil || other != nil {
		t.Fatalf("跨管理员 GetSession 应返回 (nil, nil)，实际: %v, %v", other, err)
	}

	// 同一 run 内的第二次模型调用：工具调用与工具结果事件应持久化并可见。
	if err := svc.AppendEvent(ctx, got, assistantUserEvent("hello")); err != nil {
		t.Fatalf("AppendEvent(user) 失败: %v", err)
	}
	if err := svc.AppendEvent(ctx, got, assistantToolCallEvent("call-1", "aigate_users", `{"operation":"list_users"}`)); err != nil {
		t.Fatalf("AppendEvent(tool call) 失败: %v", err)
	}
	if err := svc.AppendEvent(ctx, got, assistantToolResultEvent("call-1", "aigate_users", `{"ok":true}`)); err != nil {
		t.Fatalf("AppendEvent(tool result) 失败: %v", err)
	}
	loaded, err := svc.GetSession(ctx, key)
	if err != nil || loaded == nil {
		t.Fatalf("GetSession(事件后) 失败: %v", err)
	}
	if loaded.GetEventCount() != 3 {
		t.Fatalf("工具事件后事件数应为 3，实际 %d", loaded.GetEventCount())
	}
	events := loaded.GetEvents()
	if len(events[1].Response.Choices) == 0 || len(events[1].Response.Choices[0].Message.ToolCalls) != 1 ||
		events[1].Response.Choices[0].Message.ToolCalls[0].ID != "call-1" {
		t.Fatalf("第二次调用未看到工具调用事件: %+v", events[1].Response)
	}
	if events[2].Response.Object != "tool.response" || events[2].Response.Choices[0].Message.ToolID != "call-1" {
		t.Fatalf("第二次调用未看到工具结果事件: %+v", events[2].Response)
	}

	// 部分/无效事件不进入会话事件表。
	partial := &trpcevent.Event{Response: &trpcmodel.Response{
		Object:    trpcmodel.ObjectTypeChatCompletion,
		IsPartial: true,
		Choices:   []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleAssistant, Content: "partial"}}},
	}}
	if err := svc.AppendEvent(ctx, loaded, partial); err != nil {
		t.Fatalf("AppendEvent(partial) 失败: %v", err)
	}
	invalid := &trpcevent.Event{Response: &trpcmodel.Response{Object: trpcmodel.ObjectTypeChatCompletion}}
	if err := svc.AppendEvent(ctx, loaded, invalid); err != nil {
		t.Fatalf("AppendEvent(invalid) 失败: %v", err)
	}
	afterInvalid, err := svc.GetSession(ctx, key)
	if err != nil || afterInvalid == nil {
		t.Fatalf("GetSession(partial/invalid 后) 失败: %v", err)
	}
	if afterInvalid.GetEventCount() != 3 {
		t.Fatalf("部分/无效事件不应持久化，事件数应为 3，实际 %d", afterInvalid.GetEventCount())
	}

	// 事件状态增量中的敏感字段必须脱敏后落库。
	deltaEvent := assistantUserEvent("with-state")
	deltaEvent.StateDelta = map[string][]byte{
		"temp:delta": []byte(`{"password":"hunter2-secret","note":"ok"}`),
	}
	if err := svc.AppendEvent(ctx, afterInvalid, deltaEvent); err != nil {
		t.Fatalf("AppendEvent(StateDelta) 失败: %v", err)
	}
	afterDelta, err := svc.GetSession(ctx, key)
	if err != nil || afterDelta == nil {
		t.Fatalf("GetSession(StateDelta 后) 失败: %v", err)
	}
	deltaState, ok := afterDelta.GetState("temp:delta")
	if !ok {
		t.Fatalf("事件状态增量未持久化到会话状态")
	}
	if strings.Contains(string(deltaState), "hunter2-secret") ||
		!strings.Contains(string(deltaState), "[REDACTED]") ||
		!strings.Contains(string(deltaState), `"note":"ok"`) {
		t.Fatalf("事件状态增量未脱敏: %s", deltaState)
	}

	// 事件内容中的已知前缀凭据必须脱敏后落库。
	leakEvent := assistantAssistantEvent("leak gk-1234567890abcdef end")
	if err := svc.AppendEvent(ctx, afterDelta, leakEvent); err != nil {
		t.Fatalf("AppendEvent(leak) 失败: %v", err)
	}
	rows, err := store.ListAssistantSessionEvents(ctx, 7, "sess-main", 0)
	if err != nil || len(rows) == 0 {
		t.Fatalf("读取会话事件失败: %v", err)
	}
	rawLast := rows[len(rows)-1].Event
	if strings.Contains(rawLast, "gk-1234567890abcdef") || !strings.Contains(rawLast, "[REDACTED]") {
		t.Fatalf("会话事件落库未脱敏: %s", rawLast)
	}
	afterLeak, err := svc.GetSession(ctx, key)
	if err != nil || afterLeak == nil {
		t.Fatalf("GetSession(leak 后) 失败: %v", err)
	}
	leakEvents := afterLeak.GetEvents()
	lastContent := leakEvents[len(leakEvents)-1].Response.Choices[0].Message.Content
	if strings.Contains(lastContent, "gk-1234567890abcdef") || !strings.Contains(lastContent, "[REDACTED]") {
		t.Fatalf("读取到未脱敏的事件内容: %s", lastContent)
	}

	// 状态更新：拒绝 app:/user: 前缀，按 owner 校验，敏感值脱敏。
	if err := svc.UpdateSessionState(ctx, key, session.StateMap{"app:x": []byte("1")}); err == nil {
		t.Fatalf("UpdateSessionState 应拒绝 app: 前缀")
	}
	if err := svc.UpdateSessionState(ctx, key, session.StateMap{"user:x": []byte("1")}); err == nil {
		t.Fatalf("UpdateSessionState 应拒绝 user: 前缀")
	}
	if err := svc.UpdateSessionState(ctx, key, session.StateMap{
		"temp:updated": []byte(`"yes"`),
		"password":     []byte(`"hunter3"`),
	}); err != nil {
		t.Fatalf("UpdateSessionState 失败: %v", err)
	}
	afterUpdate, err := svc.GetSession(ctx, key)
	if err != nil || afterUpdate == nil {
		t.Fatalf("GetSession(UpdateSessionState 后) 失败: %v", err)
	}
	if v, ok := afterUpdate.GetState("temp:updated"); !ok || string(v) != `"yes"` {
		t.Fatalf("UpdateSessionState 未持久化状态: %q, %v", v, ok)
	}
	if v, ok := afterUpdate.GetState("password"); !ok || string(v) != "[REDACTED]" {
		t.Fatalf("UpdateSessionState 未脱敏敏感状态: %q, %v", v, ok)
	}
	if err := svc.UpdateSessionState(ctx, assistantSessionKey(8, "sess-main"), session.StateMap{"temp:x": []byte("1")}); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("跨管理员 UpdateSessionState 应返回 ErrAssistantNotFound，实际: %v", err)
	}
	if err := svc.UpdateSessionState(ctx, assistantSessionKey(7, "missing"), session.StateMap{"temp:x": []byte("1")}); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("不存在会话 UpdateSessionState 应返回 ErrAssistantNotFound，实际: %v", err)
	}

	// 跨管理员 AppendEvent 不得写入。
	eventCountBefore := afterUpdate.GetEventCount()
	hijack := session.NewSession(assistant.AssistantAppName, "8", "sess-main")
	if err := svc.AppendEvent(ctx, hijack, assistantUserEvent("hijack")); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("跨管理员 AppendEvent 应返回 ErrAssistantNotFound，实际: %v", err)
	}
	unchanged, err := svc.GetSession(ctx, key)
	if err != nil || unchanged == nil || unchanged.GetEventCount() != eventCountBefore {
		t.Fatalf("跨管理员 AppendEvent 后本主事件发生变化: err=%v", err)
	}

	// ListSessions：仅本人、meta 模式不加载事件、分页、空结果非 nil。
	keyB := assistantSessionKey(7, "sess-b")
	createdB, err := svc.CreateSession(ctx, keyB, session.StateMap{"temp:tag": []byte(`"b"`)})
	if err != nil {
		t.Fatalf("CreateSession(sess-b) 失败: %v", err)
	}
	if err := svc.AppendEvent(ctx, createdB, assistantUserEvent("b-event")); err != nil {
		t.Fatalf("AppendEvent(sess-b) 失败: %v", err)
	}
	userKey7 := session.UserKey{AppName: assistant.AssistantAppName, UserID: "7"}
	list, err := svc.ListSessions(ctx, userKey7)
	if err != nil {
		t.Fatalf("ListSessions 失败: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("ListSessions 应返回 2 个会话，实际 %d", len(list))
	}
	for _, s := range list {
		switch s.ID {
		case "sess-main":
			if s.GetEventCount() == 0 {
				t.Fatalf("无 meta 选项的 ListSessions 应加载事件")
			}
		case "sess-b":
			if s.GetEventCount() != 1 {
				t.Fatalf("sess-b 事件数应为 1，实际 %d", s.GetEventCount())
			}
		default:
			t.Fatalf("ListSessions 返回了非预期会话: %s", s.ID)
		}
	}
	metaList, err := svc.ListSessions(ctx, userKey7, session.WithListSessionOnlyMeta())
	if err != nil {
		t.Fatalf("ListSessions(meta) 失败: %v", err)
	}
	if len(metaList) != 2 {
		t.Fatalf("ListSessions(meta) 应返回 2 个会话，实际 %d", len(metaList))
	}
	for _, s := range metaList {
		if s.GetEventCount() != 0 {
			t.Fatalf("meta ListSessions 不应加载事件: %s", s.ID)
		}
	}
	pageList, err := svc.ListSessions(ctx, userKey7, session.WithListSessionPage(0, 1))
	if err != nil {
		t.Fatalf("ListSessions(page) 失败: %v", err)
	}
	if len(pageList) != 1 {
		t.Fatalf("ListSessions(page) 应返回 1 个会话，实际 %d", len(pageList))
	}
	otherList, err := svc.ListSessions(ctx, session.UserKey{AppName: assistant.AssistantAppName, UserID: "8"})
	if err != nil {
		t.Fatalf("他人 ListSessions 失败: %v", err)
	}
	if len(otherList) != 0 || otherList == nil {
		t.Fatalf("他人 ListSessions 应返回空非 nil 切片")
	}
	if _, err := svc.ListSessions(ctx, session.UserKey{AppName: "other", UserID: "7"}); err == nil {
		t.Fatalf("错误的 appName 应被 ListSessions 拒绝")
	}

	// DeleteSession：仅本人可删，不存在/越权返回 ErrAssistantNotFound。
	if err := svc.DeleteSession(ctx, assistantSessionKey(8, "sess-b")); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("跨管理员 DeleteSession 应返回 ErrAssistantNotFound，实际: %v", err)
	}
	if err := svc.DeleteSession(ctx, assistantSessionKey(7, "missing")); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("不存在 DeleteSession 应返回 ErrAssistantNotFound，实际: %v", err)
	}
	if err := svc.DeleteSession(ctx, keyB); err != nil {
		t.Fatalf("DeleteSession(sess-b) 失败: %v", err)
	}
	if deleted, err := svc.GetSession(ctx, keyB); err != nil || deleted != nil {
		t.Fatalf("删除后 GetSession 应返回 (nil, nil)，实际: %v, %v", deleted, err)
	}
	if err := svc.DeleteSession(ctx, keyB); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("重复删除应返回 ErrAssistantNotFound，实际: %v", err)
	}

	// Summary 最小语义与 Close。
	if err := svc.CreateSessionSummary(ctx, nil, "", true); !errors.Is(err, session.ErrNilSession) {
		t.Fatalf("CreateSessionSummary(nil) 应返回 ErrNilSession，实际: %v", err)
	}
	if err := svc.CreateSessionSummary(ctx, afterUpdate, "", false); err != nil {
		t.Fatalf("CreateSessionSummary 应最小无操作返回 nil: %v", err)
	}
	if err := svc.EnqueueSummaryJob(ctx, afterUpdate, "", false); err != nil {
		t.Fatalf("EnqueueSummaryJob 应最小无操作返回 nil: %v", err)
	}
	if text, ok := svc.GetSessionSummaryText(ctx, afterUpdate); ok || text != "" {
		t.Fatalf("GetSessionSummaryText 应返回空，实际: %q, %v", text, ok)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("重复 Close 失败: %v", err)
	}

	// App/User 状态最小语义：不持久化，返回空。
	if err := svc.UpdateAppState(ctx, assistant.AssistantAppName, session.StateMap{"x": []byte("1")}); err != nil {
		t.Fatalf("UpdateAppState 最小无操作失败: %v", err)
	}
	appStates, err := svc.ListAppStates(ctx, assistant.AssistantAppName)
	if err != nil || appStates == nil || len(appStates) != 0 {
		t.Fatalf("ListAppStates 应返回空非 nil 状态: %v, %v", appStates, err)
	}
	if err := svc.DeleteAppState(ctx, assistant.AssistantAppName, "x"); err != nil {
		t.Fatalf("DeleteAppState 最小无操作失败: %v", err)
	}
	if err := svc.UpdateAppState(ctx, "", nil); err == nil {
		t.Fatalf("空 appName 应被拒绝")
	}
	if err := svc.UpdateUserState(ctx, userKey7, session.StateMap{"x": []byte("1")}); err != nil {
		t.Fatalf("UpdateUserState 最小无操作失败: %v", err)
	}
	userStates, err := svc.ListUserStates(ctx, userKey7)
	if err != nil || userStates == nil || len(userStates) != 0 {
		t.Fatalf("ListUserStates 应返回空非 nil 状态: %v, %v", userStates, err)
	}
	if err := svc.DeleteUserState(ctx, userKey7, "x"); err != nil {
		t.Fatalf("DeleteUserState 最小无操作失败: %v", err)
	}
	if err := svc.UpdateUserState(ctx, session.UserKey{}, nil); err == nil {
		t.Fatalf("空 userKey 应被拒绝")
	}

	// 空 SessionID 自动生成随机 ID；重复 ID 冲突；非法 UserID/appName 拒绝。
	generated, err := svc.CreateSession(ctx, assistantSessionKey(7, ""), nil)
	if err != nil {
		t.Fatalf("CreateSession(空 ID) 失败: %v", err)
	}
	if generated.ID == "" || len(generated.ID) > 64 {
		t.Fatalf("自动生成的会话 ID 不合法: %q", generated.ID)
	}
	if fetched, err := svc.GetSession(ctx, assistantSessionKey(7, generated.ID)); err != nil || fetched == nil {
		t.Fatalf("自动生成 ID 的会话读取失败: %v", err)
	}
	if _, err := svc.CreateSession(ctx, assistantSessionKey(7, "sess-main"), nil); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("重复会话 ID 应返回 ErrAssistantConflict，实际: %v", err)
	}
	if _, err := svc.CreateSession(ctx, session.Key{AppName: "other", UserID: "7", SessionID: "x"}, nil); err == nil {
		t.Fatalf("错误的 appName 应被 CreateSession 拒绝")
	}
	if _, err := svc.CreateSession(ctx, session.Key{AppName: assistant.AssistantAppName, UserID: "not-a-number", SessionID: "y"}, nil); err == nil {
		t.Fatalf("非法 UserID 应被 CreateSession 拒绝")
	}
	if _, err := svc.GetSession(ctx, session.Key{AppName: "other", UserID: "7", SessionID: "sess-main"}); err == nil {
		t.Fatalf("错误的 appName 应被 GetSession 拒绝")
	}
}

func TestSessionServiceEventTrimming(t *testing.T) {
	ctx := context.Background()
	store := newSessionTestStore(t)
	svc := assistant.NewSessionService(store)
	const adminID = uint(17)
	const sessionID = "sess-trim"
	if _, err := svc.CreateSession(ctx, assistantSessionKey(adminID, sessionID), nil); err != nil {
		t.Fatalf("CreateSession 失败: %v", err)
	}

	// 预置 500 条历史事件（直接走 Store，避免 500 次框架事件构造）。
	for i := 0; i < model.AssistantSessionEventLimit; i++ {
		ev := []byte(fmt.Sprintf(`{"marker":"seed-%d"}`, i))
		if err := store.AppendAssistantSessionEvent(ctx, sessionID, ev); err != nil {
			t.Fatalf("预置事件 %d 失败: %v", i, err)
		}
	}

	// 通过 Service 追加一条完整事件，Store 在同一事务内裁剪最旧一条。
	sess := session.NewSession(assistant.AssistantAppName, strconv.FormatUint(uint64(adminID), 10), sessionID)
	if err := svc.AppendEvent(ctx, sess, assistantUserEvent("final-event-marker")); err != nil {
		t.Fatalf("AppendEvent 失败: %v", err)
	}
	rows, err := store.ListAssistantSessionEvents(ctx, adminID, sessionID, 0)
	if err != nil {
		t.Fatalf("读取会话事件失败: %v", err)
	}
	if len(rows) != model.AssistantSessionEventLimit {
		t.Fatalf("事件应裁剪到 %d 条，实际 %d", model.AssistantSessionEventLimit, len(rows))
	}
	if strings.Contains(rows[0].Event, `"seed-0"`) {
		t.Fatalf("最旧事件 seed-0 未被裁剪")
	}
	if !strings.Contains(rows[len(rows)-1].Event, "final-event-marker") {
		t.Fatalf("最新事件未保留在末尾: %s", rows[len(rows)-1].Event)
	}
}

func TestSessionServiceHistory(t *testing.T) {
	ctx := context.Background()
	store := newSessionTestStore(t)
	svc := assistant.NewSessionService(store)
	const adminID = uint(10)
	const sessionID = "sess-history"
	key := assistantSessionKey(adminID, sessionID)
	_, err := svc.CreateSession(ctx, key, session.StateMap{"temp:seed": []byte("1")})
	if err != nil {
		t.Fatalf("CreateSession 失败: %v", err)
	}
	sess, err := svc.GetSession(ctx, key)
	if err != nil || sess == nil {
		t.Fatalf("GetSession 失败: %v", err)
	}
	if err := svc.AppendEvent(ctx, sess, assistantUserEvent("hello assistant")); err != nil {
		t.Fatalf("AppendEvent(user) 失败: %v", err)
	}
	if err := svc.AppendEvent(ctx, sess, assistantToolCallEvent("call-1", "aigate_users", `{"operation":"list_users","arguments":{"query":{"page":1}}}`)); err != nil {
		t.Fatalf("AppendEvent(assistant tool call) 失败: %v", err)
	}
	if err := svc.AppendEvent(ctx, sess, assistantToolResultEvent("call-1", "aigate_users", `{"ok":true}`)); err != nil {
		t.Fatalf("AppendEvent(tool result) 失败: %v", err)
	}
	if err := svc.AppendEvent(ctx, sess, assistantAssistantEvent("all done")); err != nil {
		t.Fatalf("AppendEvent(assistant final) 失败: %v", err)
	}
	// 持久化一个 system 事件与 runner.completion 事件，History 应忽略它们。
	systemEvent := &trpcevent.Event{Response: &trpcmodel.Response{
		Object:  trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{Role: trpcmodel.RoleSystem, Content: "system-only"}}},
	}}
	rawSystem, err := jsonMarshalEvent(systemEvent)
	if err != nil {
		t.Fatalf("序列化 system 事件失败: %v", err)
	}
	if err := store.AppendAssistantSessionEvent(ctx, sessionID, rawSystem); err != nil {
		t.Fatalf("写入 system 事件失败: %v", err)
	}
	completionEvent := &trpcevent.Event{Response: &trpcmodel.Response{
		Object: trpcmodel.ObjectTypeRunnerCompletion,
		Done:   true,
	}}
	rawCompletion, err := jsonMarshalEvent(completionEvent)
	if err != nil {
		t.Fatalf("序列化 completion 事件失败: %v", err)
	}
	if err := store.AppendAssistantSessionEvent(ctx, sessionID, rawCompletion); err != nil {
		t.Fatalf("写入 completion 事件失败: %v", err)
	}
	approval := &model.AssistantApproval{
		ID:           "appr-1",
		SessionID:    sessionID,
		RunID:        "run-1",
		AdminUserID:  adminID,
		ToolCallID:   "call-1",
		ToolName:     "aigate_users",
		Operation:    "GET /admin/users",
		ArgsSHA256:   "sha256-SENTINEL",
		ArgumentsEnc: "enc:v2:ciphertext-SENTINEL",
		ModeSnapshot: model.AssistantModeManual,
		Status:       model.AssistantApprovalStatusPending,
		RiskScore:    42,
		RiskLevel:    "high",
		Reason:       "list users",
		DecidedBy:    model.AssistantDecidedBySystem,
	}
	if err := store.CreateAssistantApproval(ctx, approval); err != nil {
		t.Fatalf("创建审批失败: %v", err)
	}

	messages, approvals, err := svc.History(ctx, adminID, sessionID)
	if err != nil {
		t.Fatalf("History 失败: %v", err)
	}
	if len(approvals) != 1 {
		t.Fatalf("History 审批列表应为 1 条: %+v", approvals)
	}
	approvalView := approvals[0]
	if approvalView.ID != "appr-1" || approvalView.SessionID != sessionID || approvalView.RunID != "run-1" ||
		approvalView.ToolCallID != "call-1" || approvalView.ToolName != "aigate_users" ||
		approvalView.Operation != "GET /admin/users" || approvalView.Status != model.AssistantApprovalStatusPending ||
		approvalView.ModeSnapshot != model.AssistantModeManual || approvalView.RiskScore != 42 ||
		approvalView.RiskLevel != "high" || approvalView.Reason != "list users" ||
		approvalView.DecidedBy != model.AssistantDecidedBySystem {
		t.Fatalf("ApprovalView 字段投影不正确: %+v", approvalView)
	}
	if approvalView.CreatedAt.IsZero() || approvalView.ExpiresAt.IsZero() {
		t.Fatalf("ApprovalView 缺少时间戳: %+v", approvalView)
	}
	approvalJSON, err := json.Marshal(approvals)
	if err != nil {
		t.Fatalf("序列化 ApprovalView 失败: %v", err)
	}
	if strings.Contains(string(approvalJSON), "SENTINEL") ||
		strings.Contains(string(approvalJSON), "arguments_enc") ||
		strings.Contains(string(approvalJSON), "args_sha256") ||
		strings.Contains(string(approvalJSON), "admin_user_id") {
		t.Fatalf("ApprovalView 不应暴露密文/内部字段: %s", approvalJSON)
	}
	if len(messages) != 3 {
		t.Fatalf("History 应投影 3 条消息（user/assistant-tool/assistant），实际 %d: %+v", len(messages), messages)
	}
	if messages[0].Role != "user" || messages[0].Content != "hello assistant" {
		t.Fatalf("第一条消息不正确: %+v", messages[0])
	}
	if messages[1].Role != "assistant" || len(messages[1].ToolCalls) != 1 {
		t.Fatalf("第二条消息应携带工具调用: %+v", messages[1])
	}
	call := messages[1].ToolCalls[0]
	if call.ToolCallID != "call-1" || call.ToolName != "aigate_users" || call.Operation != "list_users" {
		t.Fatalf("工具调用字段不正确: %+v", call)
	}
	if call.Status != "completed" {
		t.Fatalf("工具结果未回填状态: %+v", call)
	}
	if !strings.Contains(string(call.Arguments), `"operation":"list_users"`) {
		t.Fatalf("工具调用参数不正确: %s", call.Arguments)
	}
	if string(call.Result) != `{"ok":true}` {
		t.Fatalf("工具结果不正确: %s", call.Result)
	}
	if messages[2].Role != "assistant" || messages[2].Content != "all done" {
		t.Fatalf("第三条消息不正确: %+v", messages[2])
	}
	for _, m := range messages {
		if m.Content == "system-only" {
			t.Fatalf("History 不应暴露 system 消息")
		}
	}

	if _, _, err := svc.History(ctx, 99, sessionID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("跨管理员 History 应返回 ErrAssistantNotFound，实际: %v", err)
	}
	if _, _, err := svc.History(ctx, adminID, "missing"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("不存在会话 History 应返回 ErrAssistantNotFound，实际: %v", err)
	}
}

func TestSessionServiceStateDeltaSensitiveKeysRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := newSessionTestStore(t)
	svc := assistant.NewSessionService(store)
	const adminID = uint(71)
	const sessionID = "sess-delta-sensitive"
	key := assistantSessionKey(adminID, sessionID)
	if _, err := svc.CreateSession(ctx, key, nil); err != nil {
		t.Fatalf("CreateSession 失败: %v", err)
	}
	sess, err := svc.GetSession(ctx, key)
	if err != nil || sess == nil {
		t.Fatalf("GetSession 失败: %v", err)
	}
	ev := assistantUserEvent("delta event")
	ev.StateDelta = map[string][]byte{
		"password":      []byte(`"SENTINEL_DELTA_PASSWORD"`),
		"temp:password": []byte(`"SENTINEL_PREFIX_TEMP"`),
		"app:api_key":   []byte(`"SENTINEL_PREFIX_APP"`),
		"user:token":    []byte(`"SENTINEL_PREFIX_USER"`),
		"temp:payload":  []byte(`{"password":"SENTINEL_NESTED","note":"ok"}`),
	}
	if err := svc.AppendEvent(ctx, sess, ev); err != nil {
		t.Fatalf("AppendEvent 失败: %v", err)
	}
	got, err := svc.GetSession(ctx, key)
	if err != nil || got == nil {
		t.Fatalf("敏感 StateDelta 后 GetSession 不应失败: %v", err)
	}
	if got.GetEventCount() != 1 {
		t.Fatalf("应持久化 1 条事件，实际 %d", got.GetEventCount())
	}
	gotEv := got.GetEvents()[0]
	if string(gotEv.StateDelta["password"]) != "[REDACTED]" {
		t.Fatalf("password StateDelta 未整体脱敏: %q", gotEv.StateDelta["password"])
	}
	for stateKey, value := range gotEv.StateDelta {
		if strings.Contains(string(value), "SENTINEL") {
			t.Fatalf("StateDelta[%s] 泄漏敏感值: %s", stateKey, value)
		}
	}
	if !strings.Contains(string(gotEv.StateDelta["temp:payload"]), "[REDACTED]") ||
		!strings.Contains(string(gotEv.StateDelta["temp:payload"]), `"note":"ok"`) {
		t.Fatalf("嵌套敏感字段未脱敏或结构丢失: %s", gotEv.StateDelta["temp:payload"])
	}
	for stateKey, value := range got.SnapshotState() {
		if strings.Contains(string(value), "SENTINEL") {
			t.Fatalf("会话状态[%s] 泄漏敏感值: %s", stateKey, value)
		}
	}
	list, err := svc.ListSessions(ctx, session.UserKey{AppName: assistant.AssistantAppName, UserID: "71"})
	if err != nil || len(list) != 1 {
		t.Fatalf("敏感 StateDelta 后 ListSessions 不应失败: %+v, %v", list, err)
	}
	messages, approvals, err := svc.History(ctx, adminID, sessionID)
	if err != nil || len(messages) != 1 || len(approvals) != 0 {
		t.Fatalf("敏感 StateDelta 后 History 不应失败: msgs=%+v approvals=%+v err=%v", messages, approvals, err)
	}
	rows, err := store.ListAssistantSessionEvents(ctx, adminID, sessionID, 0)
	if err != nil || len(rows) != 1 {
		t.Fatalf("读取会话事件失败: %+v, %v", rows, err)
	}
	if strings.Contains(rows[0].Event, "SENTINEL") {
		t.Fatalf("持久化事件泄漏敏感值: %s", rows[0].Event)
	}
	var decoded trpcevent.Event
	if err := json.Unmarshal([]byte(rows[0].Event), &decoded); err != nil {
		t.Fatalf("持久化事件 JSON 应可反序列化: %v", err)
	}
}

func TestSessionServiceToolArgumentsSanitized(t *testing.T) {
	ctx := context.Background()
	store := newSessionTestStore(t)
	svc := assistant.NewSessionService(store)
	const adminID = uint(72)
	const sessionID = "sess-tool-args"
	key := assistantSessionKey(adminID, sessionID)
	if _, err := svc.CreateSession(ctx, key, nil); err != nil {
		t.Fatalf("CreateSession 失败: %v", err)
	}
	sess, err := svc.GetSession(ctx, key)
	if err != nil || sess == nil {
		t.Fatalf("GetSession 失败: %v", err)
	}
	if err := svc.AppendEvent(ctx, sess, assistantUserEvent("run tools")); err != nil {
		t.Fatalf("AppendEvent(user) 失败: %v", err)
	}
	validArgs := `{"operation":"create_user","arguments":{"password":"SENTINEL_ARG","note":"ok"}}`
	invalidArgs := `not-json gk-1234567890abcdef`
	toolEvent := &trpcevent.Event{Response: &trpcmodel.Response{
		Object: trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Message: trpcmodel.Message{
			Role: trpcmodel.RoleAssistant,
			ToolCalls: []trpcmodel.ToolCall{
				{ID: "call-valid", Type: "function", Function: trpcmodel.FunctionDefinitionParam{Name: "aigate_users", Arguments: []byte(validArgs)}},
				{ID: "call-invalid", Type: "function", Function: trpcmodel.FunctionDefinitionParam{Name: "aigate_other", Arguments: []byte(invalidArgs)}},
			},
		}}},
	}}
	if err := svc.AppendEvent(ctx, sess, toolEvent); err != nil {
		t.Fatalf("AppendEvent(tool) 失败: %v", err)
	}
	deltaToolEvent := &trpcevent.Event{Response: &trpcmodel.Response{
		Object: trpcmodel.ObjectTypeChatCompletion,
		Choices: []trpcmodel.Choice{{Delta: trpcmodel.Message{
			Role: trpcmodel.RoleAssistant,
			ToolCalls: []trpcmodel.ToolCall{{
				ID:   "call-delta",
				Type: "function",
				Function: trpcmodel.FunctionDefinitionParam{
					Name:      "aigate_other",
					Arguments: []byte(`{"operation":"update_user","arguments":{"api_key":"SENTINEL_DELTA_KEY"}}`),
				},
			}},
		}}},
	}}
	if err := svc.AppendEvent(ctx, sess, deltaToolEvent); err != nil {
		t.Fatalf("AppendEvent(delta tool) 失败: %v", err)
	}
	got, err := svc.GetSession(ctx, key)
	if err != nil || got == nil {
		t.Fatalf("GetSession 失败: %v", err)
	}
	events := got.GetEvents()
	if len(events) != 3 {
		t.Fatalf("应持久化 3 条事件，实际 %d", len(events))
	}
	calls := events[1].Response.Choices[0].Message.ToolCalls
	if len(calls) != 2 {
		t.Fatalf("tool 事件应含 2 个调用: %+v", calls)
	}
	validSanitized := calls[0].Function.Arguments
	if !json.Valid(validSanitized) || strings.Contains(string(validSanitized), "SENTINEL_ARG") ||
		!strings.Contains(string(validSanitized), "[REDACTED]") ||
		!strings.Contains(string(validSanitized), `"operation":"create_user"`) ||
		!strings.Contains(string(validSanitized), `"note":"ok"`) {
		t.Fatalf("合法 JSON 工具参数未正确脱敏: %s", validSanitized)
	}
	invalidSanitized := string(calls[1].Function.Arguments)
	if strings.Contains(invalidSanitized, "gk-1234567890abcdef") || !strings.Contains(invalidSanitized, "[REDACTED]") {
		t.Fatalf("非法 JSON 工具参数未按文本脱敏: %s", invalidSanitized)
	}
	deltaCalls := events[2].Response.Choices[0].Delta.ToolCalls
	if len(deltaCalls) != 1 {
		t.Fatalf("delta 事件应含 1 个调用: %+v", deltaCalls)
	}
	deltaSanitized := deltaCalls[0].Function.Arguments
	if !json.Valid(deltaSanitized) || strings.Contains(string(deltaSanitized), "SENTINEL_DELTA_KEY") ||
		!strings.Contains(string(deltaSanitized), "[REDACTED]") ||
		!strings.Contains(string(deltaSanitized), `"operation":"update_user"`) {
		t.Fatalf("Delta 工具参数未正确脱敏: %s", deltaSanitized)
	}
	rows, err := store.ListAssistantSessionEvents(ctx, adminID, sessionID, 0)
	if err != nil || len(rows) != 3 {
		t.Fatalf("读取会话事件失败: %+v, %v", rows, err)
	}
	for _, row := range rows {
		if strings.Contains(row.Event, "SENTINEL") || strings.Contains(row.Event, "gk-1234567890abcdef") {
			t.Fatalf("持久化事件泄漏工具参数敏感值: %s", row.Event)
		}
	}
	messages, _, err := svc.History(ctx, adminID, sessionID)
	if err != nil {
		t.Fatalf("History 失败: %v", err)
	}
	sawValid, sawInvalid, sawDelta := false, false, false
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			args := string(call.Arguments)
			if strings.Contains(args, "SENTINEL") || strings.Contains(args, "gk-1234567890abcdef") {
				t.Fatalf("History 泄漏工具参数敏感值: %s", args)
			}
			switch call.ToolCallID {
			case "call-valid":
				sawValid = true
				if call.Operation != "create_user" || !strings.Contains(args, "[REDACTED]") {
					t.Fatalf("History 合法参数不正确: %+v", call)
				}
			case "call-invalid":
				sawInvalid = true
				if !strings.Contains(args, "[REDACTED]") {
					t.Fatalf("History 非法参数未脱敏: %+v", call)
				}
			case "call-delta":
				sawDelta = true
				if call.Operation != "update_user" || !strings.Contains(args, "[REDACTED]") {
					t.Fatalf("History Delta 参数不正确: %+v", call)
				}
			}
		}
	}
	if !sawValid || !sawInvalid || !sawDelta {
		t.Fatalf("History 未投影全部工具调用: valid=%v invalid=%v delta=%v", sawValid, sawInvalid, sawDelta)
	}
}

func TestSessionServicePrefixedStateKeysSanitized(t *testing.T) {
	ctx := context.Background()
	store := newSessionTestStore(t)
	svc := assistant.NewSessionService(store)
	const adminID = uint(73)
	const sessionID = "sess-prefixed-state"
	key := assistantSessionKey(adminID, sessionID)
	_, err := svc.CreateSession(ctx, key, session.StateMap{
		"temp:password": []byte(`"SENTINEL_TEMP_PASSWORD"`),
		"app:api_key":   []byte(`"SENTINEL_APP_API_KEY"`),
		"user:token":    []byte(`"SENTINEL_USER_TOKEN"`),
		"temp:secret":   []byte(`"SENTINEL_TEMP_SECRET"`),
		"temp:normal":   []byte(`"keep"`),
	})
	if err != nil {
		t.Fatalf("CreateSession 失败: %v", err)
	}
	got, err := svc.GetSession(ctx, key)
	if err != nil || got == nil {
		t.Fatalf("GetSession 失败: %v", err)
	}
	for _, stateKey := range []string{"temp:password", "app:api_key", "user:token", "temp:secret"} {
		value, ok := got.GetState(stateKey)
		if !ok || string(value) != "[REDACTED]" {
			t.Fatalf("前缀敏感状态 %s 未脱敏: %q, %v", stateKey, value, ok)
		}
	}
	if value, ok := got.GetState("temp:normal"); !ok || string(value) != `"keep"` {
		t.Fatalf("普通前缀状态被误改: %q, %v", value, ok)
	}
	for stateKey, value := range got.SnapshotState() {
		if strings.Contains(string(value), "SENTINEL") {
			t.Fatalf("状态[%s] 泄漏敏感值: %s", stateKey, value)
		}
	}
	if err := svc.UpdateSessionState(ctx, key, session.StateMap{"temp:password": []byte(`"SENTINEL_UPDATED"`)}); err != nil {
		t.Fatalf("UpdateSessionState 失败: %v", err)
	}
	updated, err := svc.GetSession(ctx, key)
	if err != nil || updated == nil {
		t.Fatalf("更新后 GetSession 失败: %v", err)
	}
	if value, ok := updated.GetState("temp:password"); !ok || string(value) != "[REDACTED]" {
		t.Fatalf("UpdateSessionState 前缀敏感状态未脱敏: %q, %v", value, ok)
	}
}

func TestSessionServiceRunClaimConflictAndRenewal(t *testing.T) {
	ctx := context.Background()
	store := newSessionTestStore(t)
	const adminID = uint(21)
	const sessionID = "sess-run-conflict"
	if _, err := store.CreateAssistantSession(ctx, adminID, "run", model.AssistantModeAutoReview, sessionID); err != nil {
		t.Fatalf("CreateAssistantSession 失败: %v", err)
	}
	base := time.Now().UTC()
	run1, err := store.ClaimAssistantRun(ctx, sessionID, adminID, "run-1", model.AssistantModeAutoReview, "inst-1", base)
	if err != nil {
		t.Fatalf("首次 ClaimAssistantRun 失败: %v", err)
	}
	if run1.LeaseUntil == nil || !run1.LeaseUntil.After(base) {
		t.Fatalf("运行租约未设置: %+v", run1.LeaseUntil)
	}
	if _, err := store.ClaimAssistantRun(ctx, sessionID, adminID, "run-2", model.AssistantModeAutoReview, "inst-2", base); !errors.Is(err, model.ErrAssistantRunActive) {
		t.Fatalf("同会话并发抢占应返回 ErrAssistantRunActive，实际: %v", err)
	}
	active, err := store.GetActiveAssistantRun(ctx, adminID, sessionID)
	if err != nil || active.ID != "run-1" {
		t.Fatalf("GetActiveAssistantRun 应返回 run-1，实际: %+v, %v", active, err)
	}
	if err := store.RenewAssistantRunLease(ctx, "run-1", base.Add(2*time.Minute)); err != nil {
		t.Fatalf("续租失败: %v", err)
	}
	if n, err := store.AbortStaleAssistantRuns(ctx, base.Add(90*time.Second)); err != nil || n != 0 {
		t.Fatalf("续租后租约不应过期: n=%d, err=%v", n, err)
	}
	if _, err := store.ClaimAssistantRun(ctx, sessionID, adminID, "run-2", model.AssistantModeAutoReview, "inst-2", base); !errors.Is(err, model.ErrAssistantRunActive) {
		t.Fatalf("续租后仍应抢占失败，实际: %v", err)
	}
	if n, err := store.AbortStaleAssistantRuns(ctx, base.Add(3*time.Minute)); err != nil || n != 1 {
		t.Fatalf("租约过期应回收 1 个运行: n=%d, err=%v", n, err)
	}
	if _, err := store.GetActiveAssistantRun(ctx, adminID, sessionID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("租约回收后不应有活跃运行，实际: %v", err)
	}
	if err := store.RenewAssistantRunLease(ctx, "run-1", base.Add(10*time.Minute)); !errors.Is(err, model.ErrAssistantConflict) {
		t.Fatalf("已终态运行续租应返回 ErrAssistantConflict，实际: %v", err)
	}
	run3, err := store.ClaimAssistantRun(ctx, sessionID, adminID, "run-3", model.AssistantModeAutoReview, "inst-3", base.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("租约回收后重新抢占失败: %v", err)
	}
	if err := store.FinishAssistantRun(ctx, run3.ID, model.AssistantRunStatusCompleted, "", ""); err != nil {
		t.Fatalf("FinishAssistantRun 失败: %v", err)
	}
	if _, err := store.GetActiveAssistantRun(ctx, adminID, sessionID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("完成后不应有活跃运行，实际: %v", err)
	}
}

func TestSessionServiceRunLeaseExpiryAbortAndCancel(t *testing.T) {
	ctx := context.Background()
	store := newSessionTestStore(t)
	const adminID = uint(22)
	const sessionID = "sess-run-expire"
	if _, err := store.CreateAssistantSession(ctx, adminID, "run", model.AssistantModeAutoReview, sessionID); err != nil {
		t.Fatalf("CreateAssistantSession 失败: %v", err)
	}
	base := time.Now().UTC()
	// 以 2 分钟前的 now 抢占，租约 = now+60s 已过期。
	old, err := store.ClaimAssistantRun(ctx, sessionID, adminID, "run-old", model.AssistantModeAutoReview, "inst-old", base.Add(-2*time.Minute))
	if err != nil {
		t.Fatalf("ClaimAssistantRun(past) 失败: %v", err)
	}
	if old.LeaseUntil == nil || old.LeaseUntil.After(base) {
		t.Fatalf("过期运行租约设置异常: %+v", old.LeaseUntil)
	}
	if n, err := store.AbortStaleAssistantRuns(ctx, base); err != nil || n != 1 {
		t.Fatalf("应回收 1 个过期运行: n=%d, err=%v", n, err)
	}
	if _, err := store.GetActiveAssistantRun(ctx, adminID, sessionID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("回收后不应有活跃运行，实际: %v", err)
	}

	// 崩溃后（租约过期）新运行可直接抢占，旧运行被自动置 aborted。
	expiredAgain, err := store.ClaimAssistantRun(ctx, sessionID, adminID, "run-dead", model.AssistantModeAutoReview, "inst-dead", base.Add(-2*time.Minute))
	if err != nil {
		t.Fatalf("ClaimAssistantRun(dead) 失败: %v", err)
	}
	if expiredAgain.ID != "run-dead" {
		t.Fatalf("ClaimAssistantRun(dead) 返回运行 ID 不对: %s", expiredAgain.ID)
	}
	reclaimed, err := store.ClaimAssistantRun(ctx, sessionID, adminID, "run-live", model.AssistantModeAutoReview, "inst-live", base)
	if err != nil {
		t.Fatalf("过期租约后抢占失败: %v", err)
	}
	if reclaimed.ID != "run-live" {
		t.Fatalf("抢占后活跃运行应为 run-live，实际 %s", reclaimed.ID)
	}

	// 取消请求持久化与跨管理员拒绝。
	runID, err := store.RequestAssistantRunCancel(ctx, adminID, sessionID)
	if err != nil || runID != "run-live" {
		t.Fatalf("RequestAssistantRunCancel 失败: run=%q err=%v", runID, err)
	}
	cancelled, err := store.GetAssistantRunCancelRequested(ctx, "run-live")
	if err != nil || !cancelled {
		t.Fatalf("cancel_requested 未持久化: %v, %v", cancelled, err)
	}
	if _, err := store.RequestAssistantRunCancel(ctx, 999, sessionID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("跨管理员取消应返回 ErrAssistantNotFound，实际: %v", err)
	}
	if runID, err := store.RequestAssistantRunCancel(ctx, 999, "sess-other-none"); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("不存在会话取消应返回 ErrAssistantNotFound，实际: run=%q err=%v", runID, err)
	}
	if err := store.FinishAssistantRun(ctx, "run-live", model.AssistantRunStatusCancelled, "cancelled", "cancelled by admin"); err != nil {
		t.Fatalf("FinishAssistantRun(cancelled) 失败: %v", err)
	}
	if _, err := store.GetActiveAssistantRun(ctx, adminID, sessionID); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("取消完成后不应有活跃运行，实际: %v", err)
	}
	if runID, err := store.RequestAssistantRunCancel(ctx, adminID, sessionID); err != nil || runID != "" {
		t.Fatalf("无活跃运行取消应幂等返回空: run=%q err=%v", runID, err)
	}
}

// jsonMarshalEvent 序列化框架事件为持久化格式（测试辅助）。
func jsonMarshalEvent(ev *trpcevent.Event) ([]byte, error) {
	return json.Marshal(ev)
}

func TestSessionServiceLastMessagePreviewsBatch(t *testing.T) {
	ctx := context.Background()
	store := newSessionTestStore(t)
	svc := assistant.NewSessionService(store)
	const adminID = uint(17)
	create := func(owner uint, id string) string {
		t.Helper()
		if _, err := store.CreateAssistantSession(ctx, owner, "标题 "+id, model.AssistantModeManual, id); err != nil {
			t.Fatalf("create session %q: %v", id, err)
		}
		return id
	}
	appendRaw := func(sessionID string, raw []byte) {
		t.Helper()
		if err := store.AppendAssistantSessionEvent(ctx, sessionID, raw); err != nil {
			t.Fatalf("append raw event to %q: %v", sessionID, err)
		}
	}
	appendEvent := func(sessionID string, ev *trpcevent.Event) {
		t.Helper()
		raw, err := jsonMarshalEvent(ev)
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		appendRaw(sessionID, raw)
	}

	sSecret := create(adminID, "sess-preview-secret")
	sLong := create(adminID, "sess-preview-long")
	sCorrupt := create(adminID, "sess-preview-corrupt")
	sEmpty := create(adminID, "sess-preview-empty")
	sLookback := create(adminID, "sess-preview-lookback")
	sOther := create(adminID+1, "sess-preview-other")

	appendEvent(sSecret, assistantAssistantEvent("contact gk-1234567890abcdef end"))
	appendEvent(sLong, assistantUserEvent(strings.Repeat("长", 85)))
	appendEvent(sCorrupt, assistantUserEvent("kept preview"))
	appendRaw(sCorrupt, []byte("{not-json"))
	appendEvent(sLookback, assistantUserEvent("old preview"))
	for i := 0; i < 50; i++ {
		appendEvent(sLookback, assistantAssistantEvent(""))
	}
	appendEvent(sOther, assistantUserEvent("other admin preview"))

	previews, err := svc.LastMessagePreviews(ctx, adminID, []string{sSecret, sLong, sCorrupt, sEmpty, sLookback, sOther})
	if err != nil {
		t.Fatalf("LastMessagePreviews: %v", err)
	}
	if len(previews) != 4 {
		t.Fatalf("previews = %#v, want 4 sessions with rows", previews)
	}
	if got := previews[sSecret]; strings.Contains(got, "gk-1234567890abcdef") || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("sanitized preview = %q", got)
	}
	if got, want := previews[sLong], string([]rune(strings.Repeat("长", 85))[:80]); got != want {
		t.Fatalf("long preview = %q, want %q", got, want)
	}
	if got := previews[sCorrupt]; got != "kept preview" {
		t.Fatalf("corrupt-event preview = %q, want kept preview", got)
	}
	if _, ok := previews[sEmpty]; ok {
		t.Fatalf("empty session unexpectedly present: %#v", previews)
	}
	if got, ok := previews[sLookback]; !ok || got != "" {
		t.Fatalf("lookback preview = %q (present=%v), want empty preview from recent 50 events", got, ok)
	}
	if _, ok := previews[sOther]; ok {
		t.Fatalf("other admin session leaked: %#v", previews)
	}
	single, err := svc.LastMessagePreview(ctx, adminID, sLong)
	if err != nil || single != string([]rune(strings.Repeat("长", 85))[:80]) {
		t.Fatalf("single preview = %q, %v", single, err)
	}
	if _, err := svc.LastMessagePreview(ctx, adminID+1, sLong); !errors.Is(err, model.ErrAssistantNotFound) {
		t.Fatalf("other admin single preview error = %v, want ErrAssistantNotFound", err)
	}
}
