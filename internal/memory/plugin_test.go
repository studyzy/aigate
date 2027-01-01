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

package memory_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/callback"
	"github.com/tencentcloud/aigate/internal/memory"
)

// memoryTestStore 是 memory.Store 的静态测试实现。
type memoryTestStore struct {
	bindings []memory.Binding
}

// ListBindings 返回预置绑定列表。
func (s memoryTestStore) ListBindings(context.Context) ([]memory.Binding, error) {
	return s.bindings, nil
}

// newTestBindingEngine 创建并启动一个加载了预置绑定的引擎（TTL 设得很长，避免测试中刷新）。
func newTestBindingEngine(t *testing.T, bindings ...memory.Binding) *memory.BindingEngine {
	t.Helper()
	eng := memory.NewBindingEngine(memoryTestStore{bindings: bindings}, time.Hour)
	if err := eng.Start(); err != nil {
		t.Fatalf("start binding engine: %v", err)
	}
	t.Cleanup(eng.Stop)
	return eng
}

// newTestPlugin 用测试 Core 地址与绑定列表构造写侧插件。
func newTestPlugin(t *testing.T, endpoint string, bindings []memory.Binding, mutate func(*memory.Config)) *memory.Plugin {
	t.Helper()
	allowPrivateUpstreamsForTest(t)
	cfg := testConfig(t, endpoint, 2000)
	if mutate != nil {
		mutate(&cfg)
	}
	eng := newTestBindingEngine(t, bindings...)
	client := memory.NewClient(cfg, nil)
	return memory.NewPlugin(client, eng, cfg)
}

// testBinding 返回指定 API Key 的启用绑定（team/user/agent/task 非空且不含 |）。
func testBinding(apiKeyID uint) memory.Binding {
	return memory.Binding{
		APIKeyID:     apiKeyID,
		MemoryUserID: fmt.Sprintf("mem-user-%d", apiKeyID),
		TeamID:       "team-1",
		AgentID:      "agent-1",
		TaskID:       "task-1",
		Enabled:      true,
	}
}

// newTestCoreWithHandler 起一个记录请求的 mock Core：
// handler 返回 (HTTP 状态, 原始响应体)；状态为 0 取 200，响应体为空时返回 code=0 空成功信封。
func newTestCoreWithHandler(t *testing.T, handler func(path string, body map[string]any, callIndex int) (int, string)) (*httptest.Server, *coreRecorder) {
	t.Helper()
	rec := &coreRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		rec.add(coreRequestRecord{
			Method: r.Method,
			Path:   r.URL.Path,
			Header: r.Header.Clone(),
			Body:   body,
		})
		status, respBody := handler(r.URL.Path, body, rec.len())
		if status == 0 {
			status = http.StatusOK
		}
		if respBody == "" {
			respBody = `{"code":0,"message":"","request_id":"req-1","data":{}}`
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, respBody)
	}))
	t.Cleanup(server.Close)
	return server, rec
}

// newTestCoreOK 起一个所有请求都返回 code=0 成功的 mock Core。
func newTestCoreOK(t *testing.T) (*httptest.Server, *coreRecorder) {
	t.Helper()
	return newTestCoreWithHandler(t, func(string, map[string]any, int) (int, string) {
		return http.StatusOK, ""
	})
}

// newEventFor 构造一个 200 成功的 chat 事件（API Key 绑定、会话、请求体与助手输出齐全）。
func newEventFor(apiKeyID uint) callback.Event {
	return callback.Event{
		Path:              "/v1/chat/completions",
		RequestID:         "req-1",
		SessionID:         "sess-1",
		APIKeyID:          apiKeyID,
		StatusCode:        http.StatusOK,
		BillingStatusCode: http.StatusOK,
		Input:             []byte(`{"messages":[{"role":"user","content":"Hello"}]}`),
		Output:            []byte(`{"role":"assistant","content":"Hi there"}`),
	}
}

// messageContents 把请求体 messages 转成逐条 (role, content)，便于断言批次内容。
func messageContents(t *testing.T, body map[string]any) []memory.Message {
	t.Helper()
	raw, err := json.Marshal(body["messages"])
	if err != nil {
		t.Fatalf("marshal messages: %v", err)
	}
	var messages []memory.Message
	if err := json.Unmarshal(raw, &messages); err != nil {
		t.Fatalf("unmarshal messages: %v", err)
	}
	return messages
}

// staticUserMappingStore 是 memory.UserMappingStore 的静态测试实现。
type staticUserMappingStore struct {
	mappings []memory.UserMapping
}

func (s staticUserMappingStore) ListUserMappings(context.Context) ([]memory.UserMapping, error) {
	return s.mappings, nil
}

// TestDeliverWritesUserAutoMappedIdentity 验证写侧按事件 UserID 自动映射身份回流，
// 且内部专用 LLM key 即使携带属主 UserID 也被排除、0 次写请求。
func TestDeliverWritesUserAutoMappedIdentity(t *testing.T) {
	t.Run("auto mapped owner", func(t *testing.T) {
		allowPrivateUpstreamsForTest(t)
		server, rec := newTestCoreOK(t)
		cfg := testConfig(t, server.URL, 2000)
		eng := memory.NewBindingEngine(memoryTestStore{}, time.Hour,
			memory.WithUserMappingStore(staticUserMappingStore{mappings: []memory.UserMapping{{
				OwnerUserID:  3,
				MemoryUserID: "mu-study",
				TeamID:       "team-s",
				AgentID:      "agt-s",
			}}}))
		if err := eng.Start(); err != nil {
			t.Fatalf("start binding engine: %v", err)
		}
		t.Cleanup(eng.Stop)
		plugin := memory.NewPlugin(memory.NewClient(cfg, nil), eng, cfg)

		event := newEventFor(50)
		event.UserID = 3
		if err := plugin.Deliver(context.Background(), []callback.Event{event}); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		if rec.len() != 2 {
			t.Fatalf("Core 请求数 = %d，want 2", rec.len())
		}
		l0, skill := rec.at(0), rec.at(1)
		if l0.Path != "/v3/conversation/add" || skill.Path != "/v3/skill/conversation/add" {
			t.Fatalf("写请求路径 = %s, %s", l0.Path, skill.Path)
		}
		for name, body := range map[string]map[string]any{"L0": l0.Body, "Skill": skill.Body} {
			if body["user_id"] != "mu-study" || body["team_id"] != "team-s" || body["agent_id"] != "agt-s" {
				t.Errorf("%s 身份字段不符：%v", name, body)
			}
		}
	})

	t.Run("internal llm key excluded", func(t *testing.T) {
		allowPrivateUpstreamsForTest(t)
		server, rec := newTestCoreOK(t)
		cfg := testConfig(t, server.URL, 2000)
		eng := memory.NewBindingEngine(memoryTestStore{}, time.Hour,
			memory.WithUserMappingStore(staticUserMappingStore{mappings: []memory.UserMapping{{
				OwnerUserID:  50,
				MemoryUserID: "mu-other",
				TeamID:       "team-o",
				AgentID:      "agt-o",
			}}}),
			memory.WithInternalKeyResolver(func(context.Context) ([]uint, error) {
				return []uint{60}, nil
			}))
		if err := eng.Start(); err != nil {
			t.Fatalf("start binding engine: %v", err)
		}
		t.Cleanup(eng.Stop)
		p := memory.NewPlugin(memory.NewClient(cfg, nil), eng, cfg)
		event := newEventFor(60)
		event.UserID = 50
		if err := p.Deliver(context.Background(), []callback.Event{event}); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		if rec.len() != 0 {
			t.Fatalf("内部专用 key 不应写 Core，实得 %d 次请求", rec.len())
		}
	})
}

// TestDeliverWritesL0ThenSkill 验证单事件先写 L0 再写 Skill，并携带隔离字段与 space_id。
func TestDeliverWritesL0ThenSkill(t *testing.T) {
	server, rec := newTestCoreOK(t)
	plugin := newTestPlugin(t, server.URL, []memory.Binding{testBinding(7)}, nil)

	if err := plugin.Deliver(context.Background(), []callback.Event{newEventFor(7)}); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if rec.len() != 2 {
		t.Fatalf("Core 收到 %d 个请求，want 2", rec.len())
	}
	l0 := rec.at(0)
	skill := rec.at(1)
	if l0.Method != http.MethodPost || l0.Path != "/v3/conversation/add" {
		t.Errorf("第 1 个请求 = %s %s，want POST /v3/conversation/add", l0.Method, l0.Path)
	}
	if skill.Method != http.MethodPost || skill.Path != "/v3/skill/conversation/add" {
		t.Errorf("第 2 个请求 = %s %s，want POST /v3/skill/conversation/add", skill.Method, skill.Path)
	}
	if l0.Header.Get("x-tdai-service-id") != "aigate" {
		t.Errorf("x-tdai-service-id = %q，want aigate", l0.Header.Get("x-tdai-service-id"))
	}
	for name, body := range map[string]map[string]any{"L0": l0.Body, "Skill": skill.Body} {
		if body["team_id"] != "team-1" || body["user_id"] != "mem-user-7" ||
			body["agent_id"] != "agent-1" || body["task_id"] != "task-1" || body["session_id"] != "sess-1" {
			t.Errorf("%s 身份字段不符：%v", name, body)
		}
		if _, hasSpace := body["space_id"]; name == "L0" && hasSpace {
			t.Errorf("L0 不应携带 space_id：%v", body)
		}
	}
	if skill.Body["space_id"] != "aigate" {
		t.Errorf("Skill space_id = %v，want aigate", skill.Body["space_id"])
	}
	l0Messages := messageContents(t, l0.Body)
	if len(l0Messages) != 2 || l0Messages[0].Role != "user" || l0Messages[0].Content != "Hello" ||
		l0Messages[1].Role != "assistant" || l0Messages[1].Content != "Hi there" {
		t.Errorf("L0 messages = %+v", l0Messages)
	}
}

// TestDeliverSwallowsCoreErrors：Core 返回 500 或业务 code=1 时 Deliver 都返回 nil；
// L0 失败后跳过该事件的 Skill 调用。
func TestDeliverSwallowsCoreErrors(t *testing.T) {
	cases := []struct {
		name         string
		handler      func(path string, callIndex int) (int, string)
		wantRequests int
	}{
		{
			name: "L0 HTTP 500 skips skill",
			handler: func(path string, callIndex int) (int, string) {
				if path == "/v3/conversation/add" {
					return http.StatusInternalServerError, `{"error":"boom"}`
				}
				return http.StatusOK, ""
			},
			wantRequests: 1,
		},
		{
			name: "L0 code=1 skips skill",
			handler: func(path string, callIndex int) (int, string) {
				if path == "/v3/conversation/add" {
					return http.StatusOK, `{"code":1,"message":"bad","request_id":"r","data":null}`
				}
				return http.StatusOK, ""
			},
			wantRequests: 1,
		},
		{
			name: "skill code=1 only warns",
			handler: func(path string, callIndex int) (int, string) {
				if path == "/v3/skill/conversation/add" {
					return http.StatusOK, `{"code":1,"message":"skill down","request_id":"r","data":null}`
				}
				return http.StatusOK, ""
			},
			wantRequests: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, rec := newTestCoreWithHandler(t, func(path string, _ map[string]any, callIndex int) (int, string) {
				return tc.handler(path, callIndex)
			})
			plugin := newTestPlugin(t, server.URL, []memory.Binding{testBinding(7)}, nil)
			if err := plugin.Deliver(context.Background(), []callback.Event{newEventFor(7)}); err != nil {
				t.Fatalf("Deliver 应吞掉 Core 错误，实得 %v", err)
			}
			if rec.len() != tc.wantRequests {
				t.Errorf("Core 请求数 = %d，want %d", rec.len(), tc.wantRequests)
			}
		})
	}
}

// TestDeliverSkipsUnboundKey：未绑定与已禁用绑定都跳过，不发起任何 Core 请求。
func TestDeliverSkipsUnboundKey(t *testing.T) {
	t.Run("no binding", func(t *testing.T) {
		server, rec := newTestCoreOK(t)
		plugin := newTestPlugin(t, server.URL, nil, nil)
		if err := plugin.Deliver(context.Background(), []callback.Event{newEventFor(7)}); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		if rec.len() != 0 {
			t.Errorf("未绑定 key 不应请求 Core，实得 %d", rec.len())
		}
	})
	t.Run("disabled binding", func(t *testing.T) {
		server, rec := newTestCoreOK(t)
		binding := testBinding(7)
		binding.Enabled = false
		plugin := newTestPlugin(t, server.URL, []memory.Binding{binding}, nil)
		if err := plugin.Deliver(context.Background(), []callback.Event{newEventFor(7)}); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		if rec.len() != 0 {
			t.Errorf("禁用绑定不应请求 Core，实得 %d", rec.len())
		}
	})
}

// TestDeliverSkipsIneligibleEvents：截断、非 2xx、错误、记账点非 2xx、工具调用与空侧均不发请求。
func TestDeliverSkipsIneligibleEvents(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*callback.Event)
	}{
		{"truncated", func(e *callback.Event) { e.Truncated = true }},
		{"non-2xx status", func(e *callback.Event) { e.StatusCode = http.StatusBadGateway }},
		{"error message", func(e *callback.Event) { e.Error = "upstream failed" }},
		{"billing status non-2xx", func(e *callback.Event) { e.BillingStatusCode = http.StatusBadGateway }},
		{"tool calls assistant output", func(e *callback.Event) {
			e.Output = []byte(`{"role":"assistant","content":"checking","tool_calls":[{"id":"c1","type":"function","function":{"name":"x","arguments":"{}"}}]}`)
		}},
		{"empty user side", func(e *callback.Event) { e.Input = []byte(`{"messages":[]}`) }},
		{"empty assistant side", func(e *callback.Event) { e.Output = []byte(`{"role":"assistant","content":"  "}`) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, rec := newTestCoreOK(t)
			plugin := newTestPlugin(t, server.URL, []memory.Binding{testBinding(7)}, nil)
			event := newEventFor(7)
			tc.mutate(&event)
			if err := plugin.Deliver(context.Background(), []callback.Event{event}); err != nil {
				t.Fatalf("Deliver: %v", err)
			}
			if rec.len() != 0 {
				t.Errorf("不可回流事件不应请求 Core，实得 %d", rec.len())
			}
		})
	}
}

// TestDeliverSessionFallbackAndSanitize：无 SessionID 回退 RequestID；'|' 替换为 '_'；
// 超长截断到 128 字节且保持 UTF-8 合法。
func TestDeliverSessionFallbackAndSanitize(t *testing.T) {
	t.Run("fallback to request id and replace pipe", func(t *testing.T) {
		server, rec := newTestCoreOK(t)
		plugin := newTestPlugin(t, server.URL, []memory.Binding{testBinding(7)}, nil)
		event := newEventFor(7)
		event.SessionID = ""
		event.RequestID = "  req|1  "
		if err := plugin.Deliver(context.Background(), []callback.Event{event}); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		if rec.len() != 2 {
			t.Fatalf("Core 请求数 = %d，want 2", rec.len())
		}
		if got := rec.at(0).Body["session_id"]; got != "req_1" {
			t.Errorf("session_id = %v，want req_1", got)
		}
	})
	t.Run("session id pipe replaced and truncated", func(t *testing.T) {
		server, rec := newTestCoreOK(t)
		plugin := newTestPlugin(t, server.URL, []memory.Binding{testBinding(7)}, nil)
		event := newEventFor(7)
		event.SessionID = strings.Repeat("a", 200) + "|tail"
		if err := plugin.Deliver(context.Background(), []callback.Event{event}); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		if rec.len() != 2 {
			t.Fatalf("Core 请求数 = %d，want 2", rec.len())
		}
		got, _ := rec.at(0).Body["session_id"].(string)
		if got != strings.Repeat("a", 128) {
			t.Errorf("session_id len=%d，want 128 个 a", len(got))
		}
	})
	t.Run("utf8 boundary truncation valid", func(t *testing.T) {
		server, rec := newTestCoreOK(t)
		plugin := newTestPlugin(t, server.URL, []memory.Binding{testBinding(7)}, nil)
		event := newEventFor(7)
		event.SessionID = strings.Repeat("中", 50)
		if err := plugin.Deliver(context.Background(), []callback.Event{event}); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		if rec.len() != 2 {
			t.Fatalf("Core 请求数 = %d，want 2", rec.len())
		}
		got, _ := rec.at(0).Body["session_id"].(string)
		if got == "" || len(got) > 128 || strings.ToValidUTF8(got, "?") != got {
			t.Errorf("session_id = %q（%d 字节），应非空、≤128 且为合法 UTF-8", got, len(got))
		}
	})
}

// TestExtractDisabledNeverWrites：即使插件被构造，Extract=false 也不发起任何 Core 请求。
func TestExtractDisabledNeverWrites(t *testing.T) {
	server, rec := newTestCoreOK(t)
	plugin := newTestPlugin(t, server.URL, []memory.Binding{testBinding(7)}, func(cfg *memory.Config) {
		cfg.Extract = false
	})
	if err := plugin.Deliver(context.Background(), []callback.Event{newEventFor(7)}); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if rec.len() != 0 {
		t.Errorf("Extract=false 不应写 Core，实得 %d", rec.len())
	}
}

// TestMemoryMiddlewareCapturedPathsOnly：仅内存回流 sink 时中间件仍采集三条推理入口，
// 非 capturedPaths 的 POST 入口不产生 Event（不写 Core）。
func TestMemoryMiddlewareCapturedPathsOnly(t *testing.T) {
	server, rec := newTestCoreOK(t)
	plugin := newTestPlugin(t, server.URL, []memory.Binding{testBinding(7)}, nil)
	dispatcher := callback.NewDispatcher(plugin)
	dispatcher.Start()

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callback.Observe(r.Context(), callback.Facts{APIKeyID: 7, StatusCode: http.StatusOK})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"Hi there"}}]}`))
	})
	httpServer := httptest.NewServer(callback.Middleware(inner, dispatcher))

	// 非 capturesPaths 入口：POST /v1/rerank 应直通、不产生 Event。
	body := `{"messages":[{"role":"user","content":"Hello"}]}`
	resp, err := http.Post(httpServer.URL+"/v1/rerank", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /v1/rerank: %v", err)
	}
	resp.Body.Close()

	// 推理入口：应捕获并回流。
	resp, err = http.Post(httpServer.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /v1/chat/completions: %v", err)
	}
	resp.Body.Close()
	httpServer.Close()

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dispatcher.Stop(stopCtx)

	if rec.len() != 2 {
		t.Fatalf("Core 请求数 = %d，want 2（仅一次推理事件触发 L0+Skill）", rec.len())
	}
	if rec.at(0).Path != "/v3/conversation/add" || rec.at(1).Path != "/v3/skill/conversation/add" {
		t.Errorf("请求路径 = %s, %s", rec.at(0).Path, rec.at(1).Path)
	}
}

// TestLangfuseAndMemoryCoexist：观测回调与记忆回流并行时经 Fanout 都收到事件；
// 停机时按 callback → memory 顺序 Stop 两个 Dispatcher 均排空。
func TestLangfuseAndMemoryCoexist(t *testing.T) {
	// mock Langfuse：记录摄取请求并返回空错误列表。
	langfuseCh := make(chan string, 1)
	langfuseServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case langfuseCh <- string(body):
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errors":[]}`))
	}))
	defer langfuseServer.Close()

	langfuseRaw, err := json.Marshal(map[string]any{
		"host":       langfuseServer.URL,
		"public_key": "pk-test",
		"secret_key": "sk-test",
	})
	if err != nil {
		t.Fatalf("marshal langfuse config: %v", err)
	}
	langfusePlugin, err := callback.Open(context.Background(), "langfuse", langfuseRaw)
	if err != nil {
		t.Fatalf("open langfuse: %v", err)
	}
	langfuseDispatcher := callback.NewDispatcher(langfusePlugin)
	langfuseDispatcher.Start()

	coreServer, rec := newTestCoreOK(t)
	memoryPlugin := newTestPlugin(t, coreServer.URL, []memory.Binding{testBinding(7)}, nil)
	memoryDispatcher := callback.NewDispatcher(memoryPlugin)
	memoryDispatcher.Start()

	fanout := callback.NewFanout(langfuseDispatcher, memoryDispatcher)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callback.Observe(r.Context(), callback.Facts{APIKeyID: 7, StatusCode: http.StatusOK})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"Hi there"}}]}`))
	})
	httpServer := httptest.NewServer(callback.Middleware(inner, fanout))

	body := `{"messages":[{"role":"user","content":"Hello"}]}`
	resp, err := http.Post(httpServer.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /v1/chat/completions: %v", err)
	}
	resp.Body.Close()
	httpServer.Close()

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	langfuseDispatcher.Stop(stopCtx)
	memoryDispatcher.Stop(stopCtx)

	select {
	case batch := <-langfuseCh:
		if !strings.Contains(batch, "trace-create") || !strings.Contains(batch, "generation-create") {
			t.Errorf("Langfuse 摄取内容缺少 trace/generation：%s", batch)
		}
	default:
		t.Error("Langfuse 未收到事件（两个 Dispatcher 应都排空）")
	}
	if rec.len() != 2 {
		t.Fatalf("Memory 回流请求数 = %d，want 2（两个 Dispatcher 应都排空）", rec.len())
	}
}
