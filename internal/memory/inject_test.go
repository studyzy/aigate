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
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tencentcloud/aigate/internal/memory"
)

// TestInjectorApplyForUserAutoMapping 验证读侧按 (apiKeyID, ownerUserID) 自动映射身份注入，
// 且 ownerUserID=0 的旧 Apply 不会误用用户映射改写请求。
func TestInjectorApplyForUserAutoMapping(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	server, rec := newTestCoreWithHandler(t, readCoreDataHandler(map[string]string{
		"/v3/core/read": `{"content":"AUTO_USER_L3"}`,
	}))
	cfg := testConfig(t, server.URL, 2000)
	eng := memory.NewBindingEngine(&mutableBindingStore{}, time.Hour,
		memory.WithUserMappingStore(userMappingStoreStub{rows: []memory.UserMapping{{
			OwnerUserID:  3,
			MemoryUserID: "mu-study",
			TeamID:       "team-s",
			AgentID:      "agt-s",
		}}}),
	)
	if err := eng.Start(); err != nil {
		t.Fatalf("start binding engine: %v", err)
	}
	t.Cleanup(eng.Stop)
	inj := memory.NewInjector(memory.NewClient(cfg, nil), eng, cfg)

	body := injectionChatBody()
	if !inj.ApplyForUser("chat.completions", body, 50, 3, "sess-auto") {
		t.Fatal("ApplyForUser 自动映射应返回 true")
	}
	if sys := chatSystemText(t, body); !strings.Contains(sys, "<aigate_memory_context>") || !strings.Contains(sys, "AUTO_USER_L3") {
		t.Fatalf("system 未包含记忆上下文块: %q", sys)
	}
	if rec.len() == 0 || rec.at(0).Body["user_id"] != "mu-study" {
		t.Fatalf("Core 读请求 user_id 应为 mu-study，实得: %+v", rec.at(0).Body)
	}

	// 同 key 当 ownerUserID=0（旧 Apply 委托路径）时无手工绑定与用户映射，不改写。
	legacyBody := injectionChatBody()
	if inj.Apply("chat.completions", legacyBody, 50, "sess-auto-legacy") {
		t.Fatal("ownerUserID=0 的旧 Apply 不应命中用户映射")
	}
	if sys := chatSystemText(t, legacyBody); sys != "base" {
		t.Fatalf("旧 Apply 不应改写 system: %q", sys)
	}
}

// userMappingStoreStub 是 memory.UserMappingStore 的静态测试实现。
type userMappingStoreStub struct {
	rows []memory.UserMapping
}

func (s userMappingStoreStub) ListUserMappings(context.Context) ([]memory.UserMapping, error) {
	return s.rows, nil
}

// jsonStringLiteral 把字符串编码为 JSON 字符串字面量（用于拼 mock Core 响应）。
func jsonStringLiteral(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal string: %v", err)
	}
	return string(raw)
}

// readCoreDataHandler 按路径返回 code=0 信封，data 取给定的原始 JSON；未知路径返回空 data。
func readCoreDataHandler(dataByPath map[string]string) func(string, map[string]any, int) (int, string) {
	return func(path string, _ map[string]any, _ int) (int, string) {
		data, ok := dataByPath[path]
		if !ok {
			data = `{}`
		}
		return 200, `{"code":0,"message":"","request_id":"req-1","data":` + data + `}`
	}
}

// corePathCount 统计 Core 记录中指定路径的调用次数。
func corePathCount(rec *coreRecorder, path string) int {
	n := 0
	for i := 0; i < rec.len(); i++ {
		if rec.at(i).Path == path {
			n++
		}
	}
	return n
}

// mutableBindingStore 是可替换绑定列表的 memory.Store 测试实现。
type mutableBindingStore struct {
	mu       sync.Mutex
	bindings []memory.Binding
}

func (s *mutableBindingStore) ListBindings(context.Context) ([]memory.Binding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]memory.Binding, len(s.bindings))
	copy(out, s.bindings)
	return out, nil
}

func (s *mutableBindingStore) set(bindings ...memory.Binding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bindings = append([]memory.Binding(nil), bindings...)
}

// newInjectorFixture 用给定 Core 地址与绑定列表构造注入器（配置经真实 ParseConfig 归一化）。
func newInjectorFixture(
	t *testing.T,
	endpoint string,
	mutate func(*memory.Config),
	bindings ...memory.Binding,
) (*memory.Injector, *mutableBindingStore, *memory.BindingEngine) {
	t.Helper()
	allowPrivateUpstreamsForTest(t)
	cfg := testConfig(t, endpoint, 2000)
	if mutate != nil {
		mutate(&cfg)
	}
	store := &mutableBindingStore{bindings: append([]memory.Binding(nil), bindings...)}
	eng := memory.NewBindingEngine(store, time.Hour)
	if err := eng.Start(); err != nil {
		t.Fatalf("start binding engine: %v", err)
	}
	t.Cleanup(eng.Stop)
	return memory.NewInjector(memory.NewClient(cfg, nil), eng, cfg), store, eng
}

// injectionChatBody 返回带 system 消息的最小 chat 请求体。
func injectionChatBody() map[string]any {
	return map[string]any{
		"model": "mock",
		"messages": []any{
			map[string]any{"role": "system", "content": "base"},
			map[string]any{"role": "user", "content": "hello"},
		},
	}
}

// chatSystemText 返回 chat body 首条系统消息的字符串内容。
func chatSystemText(t *testing.T, body map[string]any) string {
	t.Helper()
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) == 0 {
		t.Fatalf("chat body messages missing: %#v", body)
	}
	first, ok := messages[0].(map[string]any)
	if !ok {
		t.Fatalf("chat body messages[0] = %#v, want object", messages[0])
	}
	content, ok := first["content"].(string)
	if !ok {
		t.Fatalf("chat body messages[0].content = %#v, want string", first["content"])
	}
	return content
}

func TestBuildContextPriorityAndBudget(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	l3 := "L3_PERSONA_CONTENT"
	listing := "<available_skills>\n- id=skl-1, name=alpha, desc=SKILL_ALPHA_MARKER\n</available_skills>"
	longSummary := strings.Repeat("s", 250)
	entries := `{"entries":[` +
		`{"path":"scenes/project.md","summary":"Team summary"},` +
		`{"path":"scenes/dir/","summary":"Ignored directory"},` +
		`{"path":"scenes/multiline.md","summary":"line one\nline two"},` +
		`{"path":"scenes/long.md","summary":` + jsonStringLiteral(t, longSummary) + `}` +
		`]}`
	data := map[string]string{
		"/v3/core/read":     `{"content":` + jsonStringLiteral(t, l3) + `}`,
		"/v3/scenario/ls":   entries,
		"/v3/skill/listing": `{"listing":` + jsonStringLiteral(t, listing) + `}`,
	}

	t.Run("order-and-budget", func(t *testing.T) {
		server, _ := newTestCoreWithHandler(t, readCoreDataHandler(data))
		client := memory.NewClient(testConfig(t, server.URL, 2000), nil)
		const budget = 4000
		got, err := memory.BuildContext(context.Background(), client, testIDs(), budget)
		if err != nil {
			t.Fatalf("BuildContext error: %v", err)
		}
		if !strings.HasPrefix(got, "<aigate_memory_context>") ||
			!strings.HasSuffix(got, "</aigate_memory_context>") {
			t.Fatalf("context must be wrapped by <aigate_memory_context>: %q", got)
		}
		if n := utf8.RuneCountInString(got); n > budget {
			t.Fatalf("context rune length = %d, want <= %d", n, budget)
		}
		iL3 := strings.Index(got, l3)
		iL2 := strings.Index(got, "scenes/project.md")
		iSkill := strings.Index(got, "SKILL_ALPHA_MARKER")
		if iL3 < 0 || iL2 < 0 || iSkill < 0 {
			t.Fatalf("context missing a block (l3=%d l2=%d skill=%d): %q", iL3, iL2, iSkill, got)
		}
		if !(iL3 < iL2 && iL2 < iSkill) {
			t.Fatalf("block order must be L3 > L2 > skill, got indexes l3=%d l2=%d skill=%d", iL3, iL2, iSkill)
		}
		if strings.Contains(got, "scenes/dir/") {
			t.Fatalf("directory entry must be skipped: %q", got)
		}
		if !strings.Contains(got, "- `scenes/project.md` — Team summary") {
			t.Fatalf("L2 line format mismatch: %q", got)
		}
		if !strings.Contains(got, "- `scenes/multiline.md` — line one line two") {
			t.Fatalf("summary newlines must fold to spaces: %q", got)
		}
		if !strings.Contains(got, strings.Repeat("s", 200)) || strings.Contains(got, strings.Repeat("s", 201)) {
			t.Fatalf("summary must truncate to 200 chars: %q", got)
		}
	})

	t.Run("l3-truncated-at-rune-boundary", func(t *testing.T) {
		server, _ := newTestCoreWithHandler(t, readCoreDataHandler(map[string]string{
			"/v3/core/read": `{"content":` + jsonStringLiteral(t, strings.Repeat("记忆", 100)) + `}`,
		}))
		client := memory.NewClient(testConfig(t, server.URL, 2000), nil)
		const budget = 120
		got, err := memory.BuildContext(context.Background(), client, testIDs(), budget)
		if err != nil {
			t.Fatalf("BuildContext error: %v", err)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("truncated context is not valid UTF-8: %q", got)
		}
		if n := utf8.RuneCountInString(got); n > budget {
			t.Fatalf("context rune length = %d, want <= %d", n, budget)
		}
		if !strings.HasPrefix(got, "<aigate_memory_context>") || !strings.HasSuffix(got, "</aigate_memory_context>") {
			t.Fatalf("truncated context must keep wrapper tags: %q", got)
		}
		if !strings.Contains(got, "truncated") {
			t.Fatalf("truncated L3 must carry truncation marker: %q", got)
		}
	})

	t.Run("skill-truncated-keeps-closing-tag", func(t *testing.T) {
		longListing := "<available_skills>\n" +
			strings.Repeat("- id=skl, name=alpha, desc=some skill description\n", 50) +
			"</available_skills>"
		server, _ := newTestCoreWithHandler(t, readCoreDataHandler(map[string]string{
			"/v3/core/read":     `{"content":"L3_OK"}`,
			"/v3/scenario/ls":   `{"entries":[{"path":"scenes/a.md","summary":"short"}]}`,
			"/v3/skill/listing": `{"listing":` + jsonStringLiteral(t, longListing) + `}`,
		}))
		client := memory.NewClient(testConfig(t, server.URL, 2000), nil)
		const budget = 160
		got, err := memory.BuildContext(context.Background(), client, testIDs(), budget)
		if err != nil {
			t.Fatalf("BuildContext error: %v", err)
		}
		if n := utf8.RuneCountInString(got); n > budget {
			t.Fatalf("context rune length = %d, want > budget %d not allowed", n, budget)
		}
		if !strings.HasSuffix(got, "</aigate_memory_context>") {
			t.Fatalf("context must keep wrapper closing tag: %q", got)
		}
		if !strings.Contains(got, "<available_skills>") {
			t.Fatalf("skill block must retain opening tag when fit: %q", got)
		}
		if !strings.Contains(got, "</available_skills>") {
			t.Fatalf("truncated skill block must get closing tag: %q", got)
		}
	})
}

func TestBuildContextPartialFailure(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	handler := readCoreDataHandler(map[string]string{
		"/v3/scenario/ls":   `{"entries":[{"path":"scenes/a.md","summary":"AVAILABLE_SUMMARY"}]}`,
		"/v3/skill/listing": `{"listing":"<available_skills>\n- id=skl-1, name=a, desc=AVAILABLE_SKILL\n</available_skills>"}`,
	})
	server, _ := newTestCoreWithHandler(t, func(path string, body map[string]any, idx int) (int, string) {
		if path == "/v3/core/read" {
			return 500, `{"code":1,"message":"core read failed"}`
		}
		return handler(path, body, idx)
	})
	client := memory.NewClient(testConfig(t, server.URL, 2000), nil)
	got, err := memory.BuildContext(context.Background(), client, testIDs(), 1000)
	if err == nil {
		t.Fatalf("BuildContext must report the failed block")
	}
	if !strings.Contains(got, "AVAILABLE_SUMMARY") || !strings.Contains(got, "AVAILABLE_SKILL") {
		t.Fatalf("partial failure must keep available blocks: %q", got)
	}
	if !strings.HasPrefix(got, "<aigate_memory_context>") ||
		!strings.HasSuffix(got, "</aigate_memory_context>") {
		t.Fatalf("partial result must keep wrapper tags: %q", got)
	}
}

func TestBuildContextAllFailNoInject(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	server, _ := newTestCoreWithHandler(t, func(string, map[string]any, int) (int, string) {
		return 500, `{"code":1,"message":"all failed"}`
	})
	client := memory.NewClient(testConfig(t, server.URL, 2000), nil)
	got, err := memory.BuildContext(context.Background(), client, testIDs(), 1000)
	if got != "" {
		t.Fatalf("all-fail must produce no injectable context: %q", got)
	}
	if err == nil {
		t.Fatalf("all-fail must report an error so callers do not cache it")
	}
}

func TestBuildContextNoQuery(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	data := map[string]string{
		"/v3/core/read":     `{"content":"L3"}`,
		"/v3/scenario/ls":   `{"entries":[{"path":"scenes/a.md","summary":"s"}]}`,
		"/v3/skill/listing": `{"listing":"<available_skills>\n- id=skl-1, name=a, desc=d\n</available_skills>"}`,
	}
	server, rec := newTestCoreWithHandler(t, readCoreDataHandler(data))
	client := memory.NewClient(testConfig(t, server.URL, 2000), nil)
	const budget = 1234
	if _, err := memory.BuildContext(context.Background(), client, testIDs(), budget); err != nil {
		t.Fatalf("BuildContext error: %v", err)
	}
	if rec.len() != 3 {
		t.Fatalf("read calls = %d, want 3", rec.len())
	}
	seen := map[string]bool{}
	ids := testIDs()
	for i := 0; i < rec.len(); i++ {
		req := rec.at(i)
		seen[req.Path] = true
		if req.Method != "POST" {
			t.Errorf("%s method = %q, want POST", req.Path, req.Method)
		}
		if _, ok := req.Body["query"]; ok {
			t.Errorf("%s body must not contain query: %v", req.Path, req.Body)
		}
		if _, ok := req.Body["space_id"]; ok {
			t.Errorf("%s body must not contain space_id: %v", req.Path, req.Body)
		}
		if req.Body["team_id"] != ids.TeamID || req.Body["user_id"] != ids.UserID || req.Body["agent_id"] != ids.AgentID {
			t.Errorf("%s body identity mismatch: %v", req.Path, req.Body)
		}
		if req.Body["session_id"] != ids.SessionID || req.Body["task_id"] != ids.TaskID {
			t.Errorf("%s body session/task mismatch: %v", req.Path, req.Body)
		}
		if req.Path == "/v3/skill/listing" {
			if got, ok := req.Body["char_budget"].(float64); !ok || got != float64(budget) {
				t.Errorf("skill listing char_budget = %v, want %d", req.Body["char_budget"], budget)
			}
		}
	}
	for _, path := range []string{"/v3/core/read", "/v3/scenario/ls", "/v3/skill/listing"} {
		if !seen[path] {
			t.Errorf("missing read request to %s", path)
		}
	}
}

func TestBuildContextSkipsNoneListing(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	t.Run("only-none", func(t *testing.T) {
		server, _ := newTestCoreWithHandler(t, readCoreDataHandler(map[string]string{
			"/v3/core/read":     `{"content":"L3_ONLY"}`,
			"/v3/scenario/ls":   `{"entries":[]}`,
			"/v3/skill/listing": `{"listing":"<available_skills>\n(none)\n</available_skills>"}`,
		}))
		client := memory.NewClient(testConfig(t, server.URL, 2000), nil)
		got, err := memory.BuildContext(context.Background(), client, testIDs(), 1000)
		if err != nil {
			t.Fatalf("BuildContext error: %v", err)
		}
		if !strings.Contains(got, "L3_ONLY") {
			t.Fatalf("L3 must still be injected: %q", got)
		}
		if strings.Contains(got, "<available_skills>") || strings.Contains(got, "(none)") {
			t.Fatalf("(none) listing must be skipped: %q", got)
		}
	})
	t.Run("all-empty", func(t *testing.T) {
		server, _ := newTestCoreWithHandler(t, readCoreDataHandler(map[string]string{
			"/v3/core/read":     `{"content":null}`,
			"/v3/scenario/ls":   `{"entries":null}`,
			"/v3/skill/listing": `{"listing":"<available_skills>\n(none)\n</available_skills>"}`,
		}))
		client := memory.NewClient(testConfig(t, server.URL, 2000), nil)
		got, err := memory.BuildContext(context.Background(), client, testIDs(), 1000)
		if err != nil {
			t.Fatalf("empty successful reads must not error: %v", err)
		}
		if got != "" {
			t.Fatalf("all-empty context must be empty, got %q", got)
		}
	})
}

func TestAppendSystemThreeRoutes(t *testing.T) {
	const block = "<aigate_memory_context>\nMEMORY\n</aigate_memory_context>"
	const sep = "\n\n"

	t.Run("chat-existing-system-string", func(t *testing.T) {
		body := map[string]any{"messages": []any{
			map[string]any{"role": "system", "content": "base system"},
			map[string]any{"role": "user", "content": "hello"},
		}}
		if !memory.AppendSystem("chat.completions", body, block) {
			t.Fatal("AppendSystem returned false")
		}
		msgs := body["messages"].([]any)
		sys, _ := msgs[0].(map[string]any)
		if got := sys["content"].(string); got != "base system"+sep+block {
			t.Fatalf("system content = %q", got)
		}
		user, _ := msgs[1].(map[string]any)
		if user["content"] != "hello" {
			t.Fatalf("user message changed: %v", user)
		}
	})

	t.Run("chat-no-system-inserts", func(t *testing.T) {
		body := map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": "hello"},
		}}
		if !memory.AppendSystem("chat.completions", body, block) {
			t.Fatal("AppendSystem returned false")
		}
		msgs := body["messages"].([]any)
		if len(msgs) != 2 {
			t.Fatalf("messages len = %d, want 2", len(msgs))
		}
		sys, _ := msgs[0].(map[string]any)
		if sys["role"] != "system" || sys["content"] != block {
			t.Fatalf("inserted system = %#v", sys)
		}
		user, _ := msgs[1].(map[string]any)
		if user["content"] != "hello" {
			t.Fatalf("original user message changed: %v", user)
		}
	})

	t.Run("chat-system-content-blocks", func(t *testing.T) {
		body := map[string]any{"messages": []any{
			map[string]any{"role": "system", "content": []any{
				map[string]any{"type": "text", "text": "base system"},
			}},
		}}
		if !memory.AppendSystem("chat.completions", body, block) {
			t.Fatal("AppendSystem returned false")
		}
		msgs := body["messages"].([]any)
		sys, _ := msgs[0].(map[string]any)
		blocks, ok := sys["content"].([]any)
		if !ok || len(blocks) != 2 {
			t.Fatalf("system blocks = %#v, want 2 blocks", sys["content"])
		}
		first, _ := blocks[0].(map[string]any)
		if first["text"] != "base system" {
			t.Fatalf("first block changed: %#v", first)
		}
		second, _ := blocks[1].(map[string]any)
		if second["type"] != "text" || second["text"] != block {
			t.Fatalf("appended block = %#v", second)
		}
	})

	t.Run("anthropic-system-string-to-blocks", func(t *testing.T) {
		body := map[string]any{"system": "base system"}
		if !memory.AppendSystem("anthropic.messages", body, block) {
			t.Fatal("AppendSystem returned false")
		}
		blocks, ok := body["system"].([]any)
		if !ok || len(blocks) != 2 {
			t.Fatalf("anthropic system = %#v, want 2 blocks", body["system"])
		}
		first, _ := blocks[0].(map[string]any)
		second, _ := blocks[1].(map[string]any)
		if first["type"] != "text" || first["text"] != "base system" {
			t.Fatalf("first block = %#v", first)
		}
		if second["type"] != "text" || second["text"] != block {
			t.Fatalf("appended block = %#v", second)
		}
	})

	t.Run("anthropic-system-blocks-preserve-cache-control", func(t *testing.T) {
		firstBlock := map[string]any{
			"type":          "text",
			"text":          "base system",
			"cache_control": map[string]any{"type": "ephemeral"},
		}
		body := map[string]any{"system": []any{firstBlock}}
		if !memory.AppendSystem("anthropic.messages", body, block) {
			t.Fatal("AppendSystem returned false")
		}
		blocks, ok := body["system"].([]any)
		if !ok || len(blocks) != 2 {
			t.Fatalf("anthropic system = %#v, want 2 blocks", body["system"])
		}
		gotFirst, _ := blocks[0].(map[string]any)
		if gotFirst["text"] != "base system" {
			t.Fatalf("first block text changed: %#v", gotFirst)
		}
		cc, ok := gotFirst["cache_control"].(map[string]any)
		if !ok || cc["type"] != "ephemeral" {
			t.Fatalf("first block cache_control lost: %#v", gotFirst)
		}
		second, _ := blocks[1].(map[string]any)
		if second["text"] != block {
			t.Fatalf("appended block text = %#v", second["text"])
		}
	})

	t.Run("anthropic-missing-system", func(t *testing.T) {
		body := map[string]any{"messages": []any{}}
		if !memory.AppendSystem("anthropic.messages", body, block) {
			t.Fatal("AppendSystem returned false")
		}
		blocks, ok := body["system"].([]any)
		if !ok || len(blocks) != 1 {
			t.Fatalf("anthropic system = %#v, want 1 block", body["system"])
		}
		first, _ := blocks[0].(map[string]any)
		if first["text"] != block {
			t.Fatalf("new system block = %#v", first)
		}
	})

	t.Run("responses-missing-instructions", func(t *testing.T) {
		body := map[string]any{"input": "hello"}
		if !memory.AppendSystem("responses", body, block) {
			t.Fatal("AppendSystem returned false")
		}
		if got := body["instructions"]; got != block {
			t.Fatalf("instructions = %#v, want injected block only", got)
		}
	})

	t.Run("responses-existing-instructions", func(t *testing.T) {
		body := map[string]any{"instructions": "base instructions"}
		if !memory.AppendSystem("responses", body, block) {
			t.Fatal("AppendSystem returned false")
		}
		if got := body["instructions"]; got != "base instructions"+sep+block {
			t.Fatalf("instructions = %#v", got)
		}
	})
}

func TestAppendSystemUnsupportedShapeUnchanged(t *testing.T) {
	const block = "<aigate_memory_context>\nMEMORY\n</aigate_memory_context>"
	cases := []struct {
		name  string
		route string
		body  map[string]any
	}{
		{
			name:  "chat-missing-messages",
			route: "chat.completions",
			body:  map[string]any{"model": "m"},
		},
		{
			name:  "chat-first-not-object",
			route: "chat.completions",
			body:  map[string]any{"messages": []any{"not-an-object"}},
		},
		{
			name:  "chat-system-content-number",
			route: "chat.completions",
			body: map[string]any{"messages": []any{
				map[string]any{"role": "system", "content": 42.0},
			}},
		},
		{
			name:  "anthropic-system-number",
			route: "anthropic.messages",
			body:  map[string]any{"system": 42.0},
		},
		{
			name:  "responses-instructions-array",
			route: "responses",
			body:  map[string]any{"instructions": []any{"x"}},
		},
		{
			name:  "unknown-route",
			route: "unknown.route",
			body:  injectionChatBody(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatalf("marshal before: %v", err)
			}
			if memory.AppendSystem(tc.route, tc.body, block) {
				t.Fatalf("AppendSystem returned true for unsupported shape")
			}
			after, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatalf("marshal after: %v", err)
			}
			if string(before) != string(after) {
				t.Fatalf("body changed on unsupported shape: before=%s after=%s", before, after)
			}
		})
	}
}

func TestStripContext(t *testing.T) {
	const block = "<aigate_memory_context>\nL3_NOTE\n</aigate_memory_context>"
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain-text", in: "plain instructions", want: "plain instructions"},
		{name: "separator-prefix", in: "base instructions\n\n" + block, want: "base instructions"},
		{name: "block-only", in: block, want: ""},
		{name: "separator-then-block", in: "\n\n" + block, want: ""},
		{name: "no-separator", in: "base" + block, want: "base"},
		{name: "multiple-blocks", in: "base\n\n" + block + "\n\n" + block, want: "base"},
		{name: "unclosed-tag", in: "prefix <aigate_memory_context>", want: "prefix <aigate_memory_context>"},
		{
			name: "similar-tag-unchanged",
			in:   "<aigate_memory_context_extra>x</aigate_memory_context_extra>",
			want: "<aigate_memory_context_extra>x</aigate_memory_context_extra>",
		},
		{
			name: "other-tags-unchanged",
			in:   "<available_skills>\n- x\n</available_skills>",
			want: "<available_skills>\n- x\n</available_skills>",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := memory.StripContext(tc.in); got != tc.want {
				t.Fatalf("StripContext(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestInjectorCache(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	l3Data := map[string]string{"/v3/core/read": `{"content":"L3_CACHED"}`}

	t.Run("same-key-session-fetches-once", func(t *testing.T) {
		server, rec := newTestCoreWithHandler(t, readCoreDataHandler(l3Data))
		inj, _, _ := newInjectorFixture(t, server.URL, nil, testBinding(7))
		body1 := injectionChatBody()
		if !inj.Apply("chat.completions", body1, 7, "sess-A") {
			t.Fatal("first Apply returned false")
		}
		body2 := injectionChatBody()
		if !inj.Apply("chat.completions", body2, 7, "sess-A") {
			t.Fatal("second Apply returned false")
		}
		if rec.len() != 3 {
			t.Fatalf("Core calls = %d, want 3 (one fetch cached)", rec.len())
		}
		if !strings.Contains(chatSystemText(t, body2), "L3_CACHED") {
			t.Fatalf("cached context not injected: %q", chatSystemText(t, body2))
		}
	})

	t.Run("ttl-expiry-refetches", func(t *testing.T) {
		server, rec := newTestCoreWithHandler(t, readCoreDataHandler(map[string]string{
			"/v3/core/read": `{"content":"L3_TTL"}`,
		}))
		inj, _, _ := newInjectorFixture(t, server.URL, func(cfg *memory.Config) {
			cfg.CacheTTLSeconds = 1
		}, testBinding(7))
		if !inj.Apply("chat.completions", injectionChatBody(), 7, "sess-ttl") {
			t.Fatal("first Apply returned false")
		}
		if rec.len() != 3 {
			t.Fatalf("Core calls after first Apply = %d, want 3", rec.len())
		}
		time.Sleep(1200 * time.Millisecond)
		if !inj.Apply("chat.completions", injectionChatBody(), 7, "sess-ttl") {
			t.Fatal("second Apply returned false")
		}
		if rec.len() != 6 {
			t.Fatalf("Core calls after TTL expiry = %d, want 6", rec.len())
		}
	})

	t.Run("binding-change-changes-key", func(t *testing.T) {
		server, rec := newTestCoreWithHandler(t, readCoreDataHandler(l3Data))
		inj, store, eng := newInjectorFixture(t, server.URL, nil, testBinding(7))
		if !inj.Apply("chat.completions", injectionChatBody(), 7, "sess-bind") {
			t.Fatal("first Apply returned false")
		}
		if rec.len() != 3 {
			t.Fatalf("Core calls after first Apply = %d, want 3", rec.len())
		}
		rebound := testBinding(7)
		rebound.AgentID = "agent-rebound"
		store.set(rebound)
		eng.Reload()
		if !inj.Apply("chat.completions", injectionChatBody(), 7, "sess-bind") {
			t.Fatal("second Apply returned false")
		}
		if rec.len() != 6 {
			t.Fatalf("Core calls after rebinding = %d, want 6 (cache key must change)", rec.len())
		}
		agent2Calls := 0
		for i := 0; i < rec.len(); i++ {
			if rec.at(i).Body["agent_id"] == "agent-rebound" {
				agent2Calls++
			}
		}
		if agent2Calls != 3 {
			t.Fatalf("rebound agent_id seen in %d Core calls, want 3", agent2Calls)
		}
	})

	t.Run("ttl-zero-disables-cache", func(t *testing.T) {
		server, rec := newTestCoreWithHandler(t, readCoreDataHandler(l3Data))
		inj, _, _ := newInjectorFixture(t, server.URL, func(cfg *memory.Config) {
			cfg.CacheTTLSeconds = 0
		}, testBinding(7))
		if !inj.Apply("chat.completions", injectionChatBody(), 7, "sess-zero") {
			t.Fatal("first Apply returned false")
		}
		if !inj.Apply("chat.completions", injectionChatBody(), 7, "sess-zero") {
			t.Fatal("second Apply returned false")
		}
		if rec.len() != 6 {
			t.Fatalf("Core calls with TTL=0 = %d, want 6", rec.len())
		}
	})

	t.Run("bounded-evicts-oldest-session", func(t *testing.T) {
		server, rec := newTestCoreWithHandler(t, readCoreDataHandler(l3Data))
		inj, _, _ := newInjectorFixture(t, server.URL, func(cfg *memory.Config) {
			cfg.CacheTTLSeconds = 300
		}, testBinding(7))
		// 超过内部条目上限（512）的唯一会话键：最旧键应被淘汰，缓存总量保持有界。
		const sessions = 520
		for i := 0; i < sessions; i++ {
			if !inj.Apply("chat.completions", injectionChatBody(), 7, fmt.Sprintf("sess-bounded-%d", i)) {
				t.Fatalf("Apply session %d returned false", i)
			}
		}
		if rec.len() != sessions*3 {
			t.Fatalf("Core calls = %d, want %d", rec.len(), sessions*3)
		}
		if !inj.Apply("chat.completions", injectionChatBody(), 7, "sess-bounded-0") {
			t.Fatal("Apply on oldest session returned false")
		}
		if rec.len() != (sessions+1)*3 {
			t.Fatalf("Core calls after re-reading oldest = %d, want %d (oldest entry evicted by cap)", rec.len(), (sessions+1)*3)
		}
	})

	t.Run("success-empty-is-cached", func(t *testing.T) {
		server, rec := newTestCoreWithHandler(t, readCoreDataHandler(nil))
		inj, _, _ := newInjectorFixture(t, server.URL, nil, testBinding(7))
		if inj.Apply("chat.completions", injectionChatBody(), 7, "sess-empty") {
			t.Fatal("Apply with no content must return false")
		}
		if inj.Apply("chat.completions", injectionChatBody(), 7, "sess-empty") {
			t.Fatal("Apply with cached empty content must return false")
		}
		if rec.len() != 3 {
			t.Fatalf("Core calls = %d, want 3 (empty result cached)", rec.len())
		}
	})

	t.Run("transport-errors-are-not-cached", func(t *testing.T) {
		server, rec := newTestCoreWithHandler(t, func(string, map[string]any, int) (int, string) {
			return 500, `{"code":1,"message":"boom"}`
		})
		inj, _, _ := newInjectorFixture(t, server.URL, nil, testBinding(7))
		if inj.Apply("chat.completions", injectionChatBody(), 7, "sess-err") {
			t.Fatal("Apply must not inject on Core errors")
		}
		if inj.Apply("chat.completions", injectionChatBody(), 7, "sess-err") {
			t.Fatal("Apply must not inject on Core errors")
		}
		if rec.len() != 6 {
			t.Fatalf("Core calls = %d, want 6 (errors retried)", rec.len())
		}
	})

	t.Run("partial-error-not-cached", func(t *testing.T) {
		dataHandler := readCoreDataHandler(map[string]string{
			"/v3/scenario/ls": `{"entries":[{"path":"scenes/a.md","summary":"PARTIAL"}]}`,
		})
		server, rec := newTestCoreWithHandler(t, func(path string, body map[string]any, idx int) (int, string) {
			if path == "/v3/core/read" {
				return 500, `{"code":1,"message":"core failed"}`
			}
			return dataHandler(path, body, idx)
		})
		inj, _, _ := newInjectorFixture(t, server.URL, nil, testBinding(7))
		if !inj.Apply("chat.completions", injectionChatBody(), 7, "sess-partial") {
			t.Fatal("partial success must still inject available blocks")
		}
		if !inj.Apply("chat.completions", injectionChatBody(), 7, "sess-partial") {
			t.Fatal("partial success must still inject available blocks")
		}
		if rec.len() != 6 {
			t.Fatalf("Core calls = %d, want 6 (partial errors must not be cached)", rec.len())
		}
	})

	t.Run("concurrent-single-flight", func(t *testing.T) {
		dataHandler := readCoreDataHandler(map[string]string{
			"/v3/core/read": `{"content":"L3_CONCURRENT"}`,
		})
		server, rec := newTestCoreWithHandler(t, func(path string, body map[string]any, idx int) (int, string) {
			time.Sleep(50 * time.Millisecond)
			return dataHandler(path, body, idx)
		})
		inj, _, _ := newInjectorFixture(t, server.URL, nil, testBinding(7))
		const n = 5
		bodies := make([]map[string]any, n)
		for i := range bodies {
			bodies[i] = injectionChatBody()
		}
		start := make(chan struct{})
		results := make(chan bool, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				results <- inj.Apply("chat.completions", bodies[i], 7, "sess-concurrent")
			}(i)
		}
		close(start)
		wg.Wait()
		close(results)
		for ok := range results {
			if !ok {
				t.Fatal("concurrent Apply returned false")
			}
		}
		if rec.len() != 3 {
			t.Fatalf("Core calls under concurrency = %d, want 3 (single flight)", rec.len())
		}
		for i, body := range bodies {
			if !strings.Contains(chatSystemText(t, body), "L3_CONCURRENT") {
				t.Fatalf("body[%d] missing injected context: %q", i, chatSystemText(t, body))
			}
		}
	})

	t.Run("disabled-inject-flag", func(t *testing.T) {
		server, rec := newTestCoreWithHandler(t, readCoreDataHandler(l3Data))
		inj, _, _ := newInjectorFixture(t, server.URL, func(cfg *memory.Config) {
			cfg.Inject = false
		}, testBinding(7))
		if inj.Apply("chat.completions", injectionChatBody(), 7, "sess-off") {
			t.Fatal("Apply must return false when Inject=false")
		}
		if rec.len() != 0 {
			t.Fatalf("Core calls = %d, want 0 when Inject=false", rec.len())
		}
	})

	t.Run("disabled-binding-no-injection", func(t *testing.T) {
		server, rec := newTestCoreWithHandler(t, readCoreDataHandler(l3Data))
		binding := testBinding(7)
		binding.Enabled = false
		inj, _, _ := newInjectorFixture(t, server.URL, nil, binding)
		if inj.Apply("chat.completions", injectionChatBody(), 7, "sess-disabled") {
			t.Fatal("Apply must return false for disabled binding")
		}
		if rec.len() != 0 {
			t.Fatalf("Core calls = %d, want 0 for disabled binding", rec.len())
		}
	})
}
