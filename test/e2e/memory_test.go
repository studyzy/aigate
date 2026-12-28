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

//go:build e2e

package e2e

// Memory Core 冒烟：在默认 -memory=none 网关下预置凭据、模型、密钥与绑定后，
// 换用 -memory=core + 配置文件的网关验证读侧注入、L0/Skill 回流、工具调用中间态不回流、
// 以及 Core 停服后数据面仍返回 200。mock Core 只实现契约的 5 个 /v3 端点。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	memoryCoreTokenE2E   = "e2e-core-token"
	memoryServiceID      = "e2e-space"
	memoryMemoryUserID   = "e2e-memory-user"
	memoryTeamID         = "e2e-team"
	memoryAgentID        = "e2e-agent"
	memoryTaskID         = "e2e-task"
	memoryWriteTimeout   = 15 * time.Second
	memoryContextOpenTag = "<aigate_memory_context>"
)

// openAIToolCallsBody 是工具调用中间态：最终答复回流必须跳过。
const openAIToolCallsBody = `{"id":"chatcmpl-tool","object":"chat.completion","choices":[{"index":0,` +
	`"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_e2e","type":"function",` +
	`"function":{"name":"get_weather","arguments":"{}"}}]},"finish_reason":"tool_calls"}],` +
	`"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`

// memoryCoreCall 记录一次 mock Core 收到的请求（body 已解析为 map）。
type memoryCoreCall struct {
	Path   string
	Method string
	Header http.Header
	Body   map[string]any
}

// memoryCoreMock 是进程内的假 MemoryCore：实现契约的 5 个 /v3 端点，
// 返回 code=0 信封，并记录请求路径、请求头与 body 供断言。
type memoryCoreMock struct {
	mu        sync.Mutex
	calls     []memoryCoreCall
	server    *httptest.Server
	closeOnce sync.Once
}

func newMemoryCoreMock() *memoryCoreMock {
	m := &memoryCoreMock{}
	dataByPath := map[string]string{
		"/v3/skill/listing":          `{"listing":"<available_skills>\n- id=skill-e2e, name=e2e-skill, desc=E2E_MEMORY_SKILL\n</available_skills>"}`,
		"/v3/core/read":              `{"content":"E2E_MEMORY_L3"}`,
		"/v3/scenario/ls":            `{"entries":[{"path":"scenes/e2e.md","summary":"E2E_MEMORY_L2"}]}`,
		"/v3/conversation/add":       `{"accepted_ids":["e2e-1"]}`,
		"/v3/skill/conversation/add": `{"status":"ok"}`,
	}
	mux := http.NewServeMux()
	for path, data := range dataByPath {
		path, data := path, data
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read body failed", http.StatusBadRequest)
				return
			}
			var decoded map[string]any
			if err := json.Unmarshal(body, &decoded); err != nil {
				http.Error(w, "invalid body", http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			m.calls = append(m.calls, memoryCoreCall{
				Path:   r.URL.Path,
				Method: r.Method,
				Header: r.Header.Clone(),
				Body:   decoded,
			})
			m.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"code":0,"message":"","request_id":"e2e-core","data":%s}`, data)
		})
	}
	m.server = httptest.NewServer(mux)
	return m
}

func (m *memoryCoreMock) url() string { return m.server.URL }

// close 停掉 mock Core；重复调用安全。
func (m *memoryCoreMock) close() { m.closeOnce.Do(m.server.Close) }

func (m *memoryCoreMock) snapshot() []memoryCoreCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]memoryCoreCall, len(m.calls))
	copy(out, m.calls)
	return out
}

func (m *memoryCoreMock) callsPath(path string) []memoryCoreCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]memoryCoreCall, 0, len(m.calls))
	for _, call := range m.calls {
		if call.Path == path {
			out = append(out, call)
		}
	}
	return out
}

func (m *memoryCoreMock) countPath(path string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, call := range m.calls {
		if call.Path == path {
			n++
		}
	}
	return n
}

func (m *memoryCoreMock) totalCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

// postChatWithSessionHeader 向 /v1/chat/completions 发起请求并携带 X-AIGate-Session-Id。
func postChatWithSessionHeader(t *testing.T, baseURL, key, sessionID string, payload map[string]any) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions",
		bytes.NewReader(mustJSON(t, payload)))
	if err != nil {
		t.Fatalf("failed to build the chat request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	if sessionID != "" {
		req.Header.Set("X-AIGate-Session-Id", sessionID)
	}
	resp, err := e2eHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("request %s failed: %v", req.URL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read the chat response: %v", err)
	}
	return resp.StatusCode, body
}

// upstreamChatSystem 从 OpenAI 上游收到的请求体取出 system 消息文本。
func upstreamChatSystem(t *testing.T, body []byte) string {
	t.Helper()
	var payload struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("failed to decode the upstream chat request: %v, body: %s", err, body)
	}
	for _, msg := range payload.Messages {
		if msg.Role != "system" {
			continue
		}
		raw := bytes.TrimSpace(msg.Content)
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			continue
		}
		if raw[0] == '"' {
			var text string
			if err := json.Unmarshal(raw, &text); err != nil {
				t.Fatalf("failed to decode the upstream system string: %v", err)
			}
			return text
		}
		var blocks []struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &blocks); err != nil {
			t.Fatalf("failed to decode the upstream system blocks: %v, body: %s", err, body)
		}
		var b strings.Builder
		for _, block := range blocks {
			b.WriteString(block.Text)
		}
		return b.String()
	}
	t.Fatalf("the upstream chat request has no system message, body: %s", body)
	return ""
}

// assertCoreIdentity 校验 mock Core 收到的每次请求都带齐凭据头与绑定身份字段。
func assertCoreIdentity(t *testing.T, calls []memoryCoreCall) {
	t.Helper()
	for _, call := range calls {
		if call.Method != http.MethodPost {
			t.Errorf("core %s method = %q, want POST", call.Path, call.Method)
		}
		if got := call.Header.Get("Authorization"); got != "Bearer "+memoryCoreTokenE2E {
			t.Errorf("core %s Authorization = %q, want Bearer <credential>", call.Path, got)
		}
		if got := call.Header.Get("x-tdai-service-id"); got != memoryServiceID {
			t.Errorf("core %s x-tdai-service-id = %q, want %q", call.Path, got, memoryServiceID)
		}
		checks := map[string]string{
			"team_id":  memoryTeamID,
			"user_id":  memoryMemoryUserID,
			"agent_id": memoryAgentID,
			"task_id":  memoryTaskID,
		}
		for field, want := range checks {
			if got, _ := call.Body[field].(string); got != want {
				t.Errorf("core %s body %s = %q, want %q", call.Path, field, got, want)
			}
		}
		if got, _ := call.Body["session_id"].(string); got == "" {
			t.Errorf("core %s body session_id is empty, want the client session", call.Path)
		}
		spaceID, hasSpace := call.Body["space_id"].(string)
		if call.Path == "/v3/skill/conversation/add" {
			if spaceID != memoryServiceID {
				t.Errorf("core %s body space_id = %q, want %q", call.Path, spaceID, memoryServiceID)
			}
		} else if hasSpace {
			t.Errorf("core %s must not carry space_id, got %q", call.Path, spaceID)
		}
		if call.Path == "/v3/skill/listing" {
			if _, hasQuery := call.Body["query"]; hasQuery {
				t.Errorf("core /v3/skill/listing body must not carry query: %v", call.Body)
			}
		}
	}
}

// assertCoreWriteTurn 校验一次回流写入的轮次内容与预期一致。
func assertCoreWriteTurn(t *testing.T, call memoryCoreCall, wantSession, wantUser, wantAssistant string) {
	t.Helper()
	if got, _ := call.Body["session_id"].(string); got != wantSession {
		t.Errorf("core %s body session_id = %q, want %q", call.Path, got, wantSession)
	}
	messagesRaw, ok := call.Body["messages"].([]any)
	if !ok {
		t.Fatalf("core %s body messages = %#v, want array", call.Path, call.Body["messages"])
	}
	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	got := make([]message, 0, len(messagesRaw))
	for _, item := range messagesRaw {
		obj, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("core %s body message = %#v, want object", call.Path, item)
		}
		m := message{}
		m.Role, _ = obj["role"].(string)
		m.Content, _ = obj["content"].(string)
		got = append(got, m)
	}
	want := []message{{Role: "user", Content: wantUser}, {Role: "assistant", Content: wantAssistant}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("core %s body messages = %#v, want %#v", call.Path, got, want)
	}
}

func TestE2E_MemoryCoreIntegration(t *testing.T) {
	bin := requireEnv(t, envBinKey)
	dsn := requireEnv(t, envDSNKey)

	core := newMemoryCoreMock()
	t.Cleanup(core.close)
	upstream := newUpstreamMock(kindOpenAI)
	t.Cleanup(upstream.Close)

	// 步骤 1 先在默认（-memory=none）网关下预置上游、下游名、密钥、凭据与绑定：
	// Memory Core 凭据必须在 -memory=core 启动前存在，启动期会校验。
	defaultGW := startGateway(t, bin, dsn)
	_, serviceModelID, downstreamName := newDownstream(
		t, defaultGW.baseURL, "memory-e2e-model", upstream.URL()+"/v1", "openai-completions", nil)
	key := createKey(t, defaultGW.baseURL, map[string]any{
		"name":       "memory-e2e-key",
		"user_id":    1,
		"group_id":   0,
		"max_tokens": 0,
		"bindings":   []map[string]any{{"service_model_id": serviceModelID}},
	})
	if key.Token == "" {
		t.Fatal("keys create response is missing the one-time plaintext token")
	}
	credID := m3bCreateCredential(t, defaultGW.baseURL, adminToken, "memory-core-e2e", memoryCoreTokenE2E)
	var binding struct {
		ID uint `json:"id"`
	}
	adminCLI(t, requireEnv(t, envCLIBinKey), defaultGW.baseURL, &binding,
		"memory-binding", "create", "--data", "@"+cliDataFile(t, "memory-binding.json", map[string]any{
			"api_key_id":     key.ID,
			"memory_user_id": memoryMemoryUserID,
			"team_id":        memoryTeamID,
			"agent_id":       memoryAgentID,
			"task_id":        memoryTaskID,
		}))
	if binding.ID == 0 {
		t.Fatal("memory-binding create response is missing id")
	}

	// -memory=none（默认）时数据面行为不变：不注入记忆块，也不向 Core 发任何请求。
	t.Run("1. default -memory=none does not inject or call Core", func(t *testing.T) {
		status, body := postChatWithSessionHeader(t, defaultGW.baseURL, key.Token, "e2e-session-default",
			map[string]any{
				"model": downstreamName,
				"messages": []map[string]string{
					{"role": "system", "content": "base system"},
					{"role": "user", "content": "default mode question"},
				},
			})
		if status != http.StatusOK {
			t.Fatalf("chat with -memory=none expected 200, got %d, response: %s", status, body)
		}
		system := upstreamChatSystem(t, upstream.lastRequest().Body)
		if system != "base system" {
			t.Errorf("upstream system = %q, want unchanged base system", system)
		}
		if strings.Contains(system, memoryContextOpenTag) {
			t.Errorf("upstream system must not contain memory context with -memory=none: %q", system)
		}
		if got := core.totalCalls(); got != 0 {
			t.Fatalf("mock Core received %d requests with -memory=none, want 0", got)
		}
	})
	defaultGW.stop()

	// 步骤 2：用配置文件启动 -memory=core（配置只引用 credential_id，不含明文 token）。
	configPath := filepath.Join(t.TempDir(), "memory-config.json")
	config := map[string]any{
		"endpoint":          core.url(),
		"credential_id":     credID,
		"service_id":        memoryServiceID,
		"timeout_ms":        2000,
		"cache_ttl_seconds": 0,
		"inject":            true,
		"extract":           true,
	}
	if err := os.WriteFile(configPath, mustJSON(t, config), 0o600); err != nil {
		t.Fatalf("failed to write the memory config file: %v", err)
	}
	gateway := startGatewayAt(t, bin, dsn, gatewayPort(t),
		"-memory=core", "-memory-config-file", configPath)

	// 步骤 3：最终答复 → 上游 system 含 <aigate_memory_context>，Core 收到 L0 与 Skill 写。
	t.Run("2. injects memory context and writes back final turns", func(t *testing.T) {
		status, body := postChatWithSessionHeader(t, gateway.baseURL, key.Token, "e2e-session-final",
			map[string]any{
				"model": downstreamName,
				"messages": []map[string]string{
					{"role": "system", "content": "base system"},
					{"role": "user", "content": "first question"},
				},
			})
		if status != http.StatusOK {
			t.Fatalf("chat with -memory=core expected 200, got %d, response: %s", status, body)
		}
		var completion chatCompletionResponse
		if err := json.Unmarshal(body, &completion); err != nil ||
			len(completion.Choices) == 0 || completion.Choices[0].Message.Content != openAIContent {
			t.Fatalf("unexpected chat completion response: %s (err=%v)", body, err)
		}
		system := upstreamChatSystem(t, upstream.lastRequest().Body)
		for _, want := range []string{
			"base system",
			memoryContextOpenTag,
			"E2E_MEMORY_L3",
			"E2E_MEMORY_L2",
			"E2E_MEMORY_SKILL",
			"</aigate_memory_context>",
		} {
			if !strings.Contains(system, want) {
				t.Errorf("upstream system is missing %q: %q", want, system)
			}
		}

		waitFor(t, "mock Core receives the L0 and Skill writes for the first final turn",
			memoryWriteTimeout, func() error {
				if n := core.countPath("/v3/conversation/add"); n < 1 {
					return formatMemoryCoreCount("/v3/conversation/add", n, 1)
				}
				if n := core.countPath("/v3/skill/conversation/add"); n < 1 {
					return formatMemoryCoreCount("/v3/skill/conversation/add", n, 1)
				}
				return nil
			})

		l0Calls := core.callsPath("/v3/conversation/add")
		skillCalls := core.callsPath("/v3/skill/conversation/add")
		if len(l0Calls) != 1 || len(skillCalls) != 1 {
			t.Fatalf("write calls after one final turn = L0 %d, skill %d; want 1 each",
				len(l0Calls), len(skillCalls))
		}
		assertCoreWriteTurn(t, l0Calls[0], "e2e-session-final", "first question", openAIContent)
		assertCoreWriteTurn(t, skillCalls[0], "e2e-session-final", "first question", openAIContent)
		assertCoreIdentity(t, core.snapshot())
	})

	// 步骤 4：工具调用中间态不回流；随后的最终答复会排在它之后处理，可确定性断言无中间态写入。
	t.Run("3. tool_calls intermediate turn writes nothing", func(t *testing.T) {
		upstream.setNonStreamBody(openAIToolCallsBody)
		status, body := postChatWithSessionHeader(t, gateway.baseURL, key.Token, "e2e-session-tool",
			map[string]any{
				"model": downstreamName,
				"messages": []map[string]string{
					{"role": "user", "content": "tool question"},
				},
			})
		upstream.setNonStreamBody("")
		if status != http.StatusOK {
			t.Fatalf("tool_calls response expected 200 on the data plane, got %d, response: %s", status, body)
		}

		// 再发一条最终答复：同一回调队列按序处理，它的写入到达时工具调用事件已处理完。
		status, body = postChatWithSessionHeader(t, gateway.baseURL, key.Token, "e2e-session-final-2",
			map[string]any{
				"model": downstreamName,
				"messages": []map[string]string{
					{"role": "user", "content": "closing question"},
				},
			})
		if status != http.StatusOK {
			t.Fatalf("final answer after tool_calls expected 200, got %d, response: %s", status, body)
		}
		waitFor(t, "mock Core receives the L0 and Skill writes for the second final turn",
			memoryWriteTimeout, func() error {
				if n := core.countPath("/v3/conversation/add"); n < 2 {
					return formatMemoryCoreCount("/v3/conversation/add", n, 2)
				}
				if n := core.countPath("/v3/skill/conversation/add"); n < 2 {
					return formatMemoryCoreCount("/v3/skill/conversation/add", n, 2)
				}
				return nil
			})

		l0Calls := core.callsPath("/v3/conversation/add")
		skillCalls := core.callsPath("/v3/skill/conversation/add")
		if len(l0Calls) != 2 || len(skillCalls) != 2 {
			t.Fatalf("write calls after two final turns = L0 %d, skill %d; want 2 each "+
				"(tool_calls intermediate must write nothing)", len(l0Calls), len(skillCalls))
		}
		for _, call := range append(append([]memoryCoreCall{}, l0Calls...), skillCalls...) {
			if got, _ := call.Body["session_id"].(string); got == "e2e-session-tool" {
				t.Errorf("core %s wrote the tool_calls intermediate turn: %v", call.Path, call.Body)
			}
			if strings.Contains(fmt.Sprintf("%v", call.Body), "tool question") {
				t.Errorf("core %s wrote tool_calls user content: %v", call.Path, call.Body)
			}
		}
		assertCoreWriteTurn(t, l0Calls[1], "e2e-session-final-2", "closing question", openAIContent)
		assertCoreWriteTurn(t, skillCalls[1], "e2e-session-final-2", "closing question", openAIContent)
		assertCoreIdentity(t, core.snapshot())
	})

	// 步骤 5：停掉 Core 后请求仍返回 200（读侧/写侧 fail-open）。
	t.Run("4. data plane still succeeds when Core is down", func(t *testing.T) {
		core.close()
		status, body := postChatWithSessionHeader(t, gateway.baseURL, key.Token, "e2e-session-core-down",
			map[string]any{
				"model": downstreamName,
				"messages": []map[string]string{
					{"role": "system", "content": "base system"},
					{"role": "user", "content": "offline question"},
				},
			})
		if status != http.StatusOK {
			t.Fatalf("chat with Core down expected 200, got %d, response: %s", status, body)
		}
		if !bytes.Contains(body, []byte(openAIContent)) {
			t.Errorf("chat response with Core down should still carry the upstream answer, got: %s", body)
		}
		system := upstreamChatSystem(t, upstream.lastRequest().Body)
		if system != "base system" {
			t.Errorf("upstream system with Core down = %q, want unchanged base system", system)
		}
	})
}

func formatMemoryCoreCount(path string, got, want int) error {
	return fmt.Errorf("mock Core received %d %s calls, want at least %d", got, path, want)
}
