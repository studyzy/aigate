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

package proxy_test

// 本文件是 Memory 读侧注入在数据面三个推理入口的黑盒用例：
// 覆盖 chat / Anthropic / Responses 注入成功、fail-open、单块降级、未绑定跳过、
// Anthropic rawBody 重序列化与 cache_control 保留、Responses instructions 不回显/不落库、
// background 不回流、DSH/prompt_cache_key 会话驱动缓存与无会话共享缓存。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/callback"
	"github.com/tencentcloud/aigate/internal/memory"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/proxy"
)

const (
	memL3Marker    = "MEMORY_L3_MARKER"
	memL2Marker    = "MEMORY_L2_MARKER"
	memSkillMarker = "MEMORY_SKILL_MARKER"
)

// proxyCoreCall 记录 mock Core 收到的一条请求（body 已解析为 map）。
type proxyCoreCall struct {
	Path string
	Body map[string]any
}

// proxyCoreServer 是记录请求并返回 mock Core 响应的测试服务。
type proxyCoreServer struct {
	mu     sync.Mutex
	calls  []proxyCoreCall
	server *httptest.Server
}

// newProxyCoreServer 起一个 mock Core；handler 返回 (HTTP 状态, 原始响应体)，
// 状态为 0 取 200，响应体为空时返回 code=0 空 data 信封。
func newProxyCoreServer(t *testing.T, handler func(path string, body map[string]any) (int, string)) *proxyCoreServer {
	t.Helper()
	core := &proxyCoreServer{}
	core.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		core.mu.Lock()
		core.calls = append(core.calls, proxyCoreCall{Path: r.URL.Path, Body: body})
		core.mu.Unlock()
		status, respBody := handler(r.URL.Path, body)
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
	t.Cleanup(core.server.Close)
	return core
}

func (c *proxyCoreServer) URL() string { return c.server.URL }

func (c *proxyCoreServer) snapshot() []proxyCoreCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]proxyCoreCall, len(c.calls))
	copy(out, c.calls)
	return out
}

func (c *proxyCoreServer) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

func (c *proxyCoreServer) countPath(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, call := range c.calls {
		if call.Path == path {
			n++
		}
	}
	return n
}

func (c *proxyCoreServer) writeCount() int {
	return c.countPath("/v3/conversation/add") + c.countPath("/v3/skill/conversation/add")
}

func coreEnvelope(data string) string {
	return `{"code":0,"message":"","request_id":"req-1","data":` + data + `}`
}

// defaultMemoryCoreData 返回含 L3/L2/Skill 三块内容的 mock Core 读数据。
func defaultMemoryCoreData() map[string]string {
	listing, _ := json.Marshal("<available_skills>\n- id=skl-1, name=alpha, desc=" + memSkillMarker + "\n</available_skills>")
	return map[string]string{
		"/v3/core/read": `{"content":"` + memL3Marker + `"}`,
		"/v3/scenario/ls": `{"entries":[{"path":"scenes/team.md","summary":"` + memL2Marker + `"},` +
			`{"path":"scenes/","summary":"dir"}]}`,
		"/v3/skill/listing": `{"listing":` + string(listing) + `}`,
	}
}

// newReadCore 起一个按路径返回给定 data 的 mock Core（未知路径返回空 data）。
func newReadCore(t *testing.T, dataByPath map[string]string) *proxyCoreServer {
	t.Helper()
	return newProxyCoreServer(t, func(path string, _ map[string]any) (int, string) {
		data, ok := dataByPath[path]
		if !ok {
			data = "{}"
		}
		return http.StatusOK, coreEnvelope(data)
	})
}

// proxyMemoryBindings 是 memory.Store 的可替换测试实现。
type proxyMemoryBindings struct {
	mu       sync.Mutex
	bindings []memory.Binding
}

func (s *proxyMemoryBindings) ListBindings(context.Context) ([]memory.Binding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]memory.Binding, len(s.bindings))
	copy(out, s.bindings)
	return out, nil
}

func (s *proxyMemoryBindings) set(bindings ...memory.Binding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bindings = append([]memory.Binding(nil), bindings...)
}

// proxyMemoryBinding 返回指定 API Key 的启用绑定。
func proxyMemoryBinding(apiKeyID uint) memory.Binding {
	return memory.Binding{
		APIKeyID:     apiKeyID,
		MemoryUserID: fmt.Sprintf("mem-user-%d", apiKeyID),
		TeamID:       "team-1",
		AgentID:      "agent-1",
		TaskID:       "task-1",
		Enabled:      true,
	}
}

// bindProxyMemory 把绑定写入 store 并刷新快照。
func bindProxyMemory(t *testing.T, store *proxyMemoryBindings, eng *memory.BindingEngine, apiKeyID uint) {
	t.Helper()
	store.set(proxyMemoryBinding(apiKeyID))
	eng.Reload()
}

// proxyMemoryConfig 经真实 ParseConfig 生成测试配置。
func proxyMemoryConfig(t *testing.T, endpoint string, mutate func(*memory.Config)) memory.Config {
	t.Helper()
	raw := fmt.Sprintf(`{"endpoint":%q,"timeout_ms":2000}`, endpoint)
	cfg, err := memory.ParseConfig(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("parse memory config: %v", err)
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return cfg
}

// newMemoryEnv 组装带 Memory 注入器的数据面夹具；返回 env、绑定 store、引擎与写侧插件。
func newMemoryEnv(
	t *testing.T,
	endpoint string,
	respond func(http.ResponseWriter, *http.Request),
	mutate func(*memory.Config),
	middleware ...func(http.Handler) http.Handler,
) (*env, *proxyMemoryBindings, *memory.BindingEngine, *memory.Plugin) {
	t.Helper()
	cfg := proxyMemoryConfig(t, endpoint, mutate)
	store := &proxyMemoryBindings{}
	eng := memory.NewBindingEngine(store, time.Hour)
	if err := eng.Start(); err != nil {
		t.Fatalf("start memory binding engine: %v", err)
	}
	t.Cleanup(eng.Stop)
	client := memory.NewClient(cfg, nil)
	inj := memory.NewInjector(client, eng, cfg)
	plugin := memory.NewPlugin(client, eng, cfg)
	e := newEnvWithOptions(t, respond, func(h *proxy.Handler) {
		h.SetMemoryInjector(inj)
	}, middleware...)
	return e, store, eng, plugin
}

// newProxyMemoryChatEnv 创建 chat 模型 + key 并绑定 Memory 的常用夹具。
func newProxyMemoryChatEnv(
	t *testing.T,
	core *proxyCoreServer,
	respond func(http.ResponseWriter, *http.Request),
) (*env, *model.APIKey, string) {
	t.Helper()
	e, store, eng, _ := newMemoryEnv(t, core.URL(), respond, nil)
	_, key, token := bindMockModel(t, e, "mock-a")
	bindProxyMemory(t, store, eng, key.ID)
	return e, key, token
}

func chatRequestWithSystem(modelName, system string) string {
	body, _ := json.Marshal(map[string]any{
		"model": modelName,
		"messages": []any{
			map[string]any{"role": "system", "content": system},
			map[string]any{"role": "user", "content": "hello"},
		},
	})
	return string(body)
}

func TestChatInjectionSuccess(t *testing.T) {
	t.Parallel()

	core := newReadCore(t, defaultMemoryCoreData())
	e, _, token := newProxyMemoryChatEnv(t, core, respondConstantJSON(http.StatusOK, okChatBodyHello))
	resp := e.postChat(t, token, chatRequestWithSystem("mock-a", "base system"), nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	up := e.rec.Body()
	if up == nil {
		t.Fatal("upstream did not receive JSON body")
	}
	sys := messageText(t, up, 0)
	for _, want := range []string{
		"base system",
		"<aigate_memory_context>",
		memL3Marker,
		memL2Marker,
		memSkillMarker,
		"</aigate_memory_context>",
	} {
		if !strings.Contains(sys, want) {
			t.Fatalf("upstream system missing %q: %q", want, sys)
		}
	}
	if got := messageText(t, up, 1); got != "hello" {
		t.Fatalf("upstream user message = %q, want hello", got)
	}
}

func TestInjectionFailOpenOnCoreError(t *testing.T) {
	t.Parallel()

	const request = `{"model":"mock-a","messages":[{"role":"system","content":"base system"},{"role":"user","content":"hello"}]}`

	run := func(t *testing.T, endpoint string, mutate func(*memory.Config)) {
		t.Helper()
		e, store, eng, _ := newMemoryEnv(t, endpoint, respondConstantJSON(http.StatusOK, okChatBodyHello), mutate)
		_, key, token := bindMockModel(t, e, "mock-a")
		bindProxyMemory(t, store, eng, key.ID)

		baseline := newEnv(t, respondConstantJSON(http.StatusOK, okChatBodyHello))
		_, _, baseToken := bindMockModel(t, baseline, "mock-a")

		resp := e.postChat(t, token, request, nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)

		baseResp := baseline.postChat(t, baseToken, request, nil)
		assertStatus(t, baseResp, http.StatusOK)
		_ = readBody(t, baseResp)

		if got, want := e.rec.Body(), baseline.rec.Body(); !reflect.DeepEqual(got, want) {
			t.Fatalf("fail-open upstream body = %#v, want unchanged %#v", got, want)
		}
		if got := messageText(t, e.rec.Body(), 0); got != "base system" {
			t.Fatalf("upstream system = %q, want unchanged base system", got)
		}
	}

	t.Run("all-500", func(t *testing.T) {
		core := newProxyCoreServer(t, func(string, map[string]any) (int, string) {
			return http.StatusInternalServerError, `{"code":1,"message":"boom"}`
		})
		run(t, core.URL(), nil)
	})

	t.Run("timeout", func(t *testing.T) {
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, coreEnvelope(`{"content":"late"}`))
			}
		}))
		t.Cleanup(slow.Close)
		run(t, slow.URL, func(cfg *memory.Config) {
			cfg.TimeoutMS = 100
		})
	})
}

func TestInjectionPartialBlock(t *testing.T) {
	t.Parallel()

	data := defaultMemoryCoreData()
	core := newProxyCoreServer(t, func(path string, _ map[string]any) (int, string) {
		if path == "/v3/core/read" {
			return http.StatusInternalServerError, `{"code":1,"message":"core failed"}`
		}
		raw, ok := data[path]
		if !ok {
			raw = "{}"
		}
		return http.StatusOK, coreEnvelope(raw)
	})
	e, _, token := newProxyMemoryChatEnv(t, core, respondConstantJSON(http.StatusOK, okChatBodyHello))
	resp := e.postChat(t, token, chatRequestWithSystem("mock-a", "base system"), nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	sys := messageText(t, e.rec.Body(), 0)
	if !strings.Contains(sys, memL2Marker) || !strings.Contains(sys, memSkillMarker) {
		t.Fatalf("available blocks must still be injected: %q", sys)
	}
	if strings.Contains(sys, memL3Marker) {
		t.Fatalf("failed L3 block must be dropped: %q", sys)
	}
}

func TestInjectionSkipsUnboundKey(t *testing.T) {
	t.Parallel()

	const request = `{"model":"mock-a","messages":[{"role":"system","content":"base system"},{"role":"user","content":"hello"}]}`

	t.Run("unbound", func(t *testing.T) {
		core := newReadCore(t, defaultMemoryCoreData())
		e, _, eng, _ := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, okChatBodyHello), nil)
		_ = eng
		_, _, token := bindMockModel(t, e, "mock-a")
		resp := e.postChat(t, token, request, nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		if got := messageText(t, e.rec.Body(), 0); got != "base system" {
			t.Fatalf("unbound key must not inject: %q", got)
		}
		if core.callCount() != 0 {
			t.Fatalf("unbound key must not call Core, got %d calls", core.callCount())
		}
	})

	t.Run("disabled-binding", func(t *testing.T) {
		core := newReadCore(t, defaultMemoryCoreData())
		e, store, eng, _ := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, okChatBodyHello), nil)
		_, key, token := bindMockModel(t, e, "mock-a")
		binding := proxyMemoryBinding(key.ID)
		binding.Enabled = false
		store.set(binding)
		eng.Reload()
		resp := e.postChat(t, token, request, nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		if got := messageText(t, e.rec.Body(), 0); got != "base system" {
			t.Fatalf("disabled binding must not inject: %q", got)
		}
		if core.callCount() != 0 {
			t.Fatalf("disabled binding must not call Core, got %d calls", core.callCount())
		}
	})
}

func TestAnthropicAndResponsesInjection(t *testing.T) {
	t.Parallel()

	t.Run("anthropic", func(t *testing.T) {
		core := newReadCore(t, defaultMemoryCoreData())
		e, store, eng, _ := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, okAnthropicMessage), nil)
		m := mustCreateProviderModel(t, e.store, newAnthropicProviderModel("mock-claude", e.upstream.URL))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		bindProxyMemory(t, store, eng, key.ID)
		resp := e.postMessages(t,
			`{"model":"mock-claude","max_tokens":64,"system":"base system",`+
				`"messages":[{"role":"user","content":"hello"}]}`,
			map[string]string{"x-api-key": token})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		sys := contentText(e.rec.Body()["system"])
		for _, want := range []string{"base system", "<aigate_memory_context>", memL3Marker, memL2Marker, memSkillMarker} {
			if !strings.Contains(sys, want) {
				t.Fatalf("anthropic upstream system missing %q: %q", want, sys)
			}
		}
	})

	t.Run("responses", func(t *testing.T) {
		core := newReadCore(t, defaultMemoryCoreData())
		e, store, eng, _ := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, okResponsesBody), nil)
		m := mustCreateProviderModel(t, e.store, newResponsesProviderModel("mock-responses", e.upstream.URL))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		bindProxyMemory(t, store, eng, key.ID)
		resp := e.postResponses(t, token,
			`{"model":"mock-responses","input":"hi","instructions":"base instructions"}`)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		instr, _ := e.rec.Body()["instructions"].(string)
		for _, want := range []string{"base instructions", "<aigate_memory_context>", memL3Marker, memL2Marker, memSkillMarker} {
			if !strings.Contains(instr, want) {
				t.Fatalf("responses upstream instructions missing %q: %q", want, instr)
			}
		}
	})

	t.Run("responses-instructions-created", func(t *testing.T) {
		core := newReadCore(t, defaultMemoryCoreData())
		e, store, eng, _ := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, okResponsesBody), nil)
		m := mustCreateProviderModel(t, e.store, newResponsesProviderModel("mock-responses", e.upstream.URL))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		bindProxyMemory(t, store, eng, key.ID)
		resp := e.postResponses(t, token, `{"model":"mock-responses","input":"hi"}`)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		instr, _ := e.rec.Body()["instructions"].(string)
		if !strings.HasPrefix(instr, "<aigate_memory_context>") || !strings.Contains(instr, memL3Marker) {
			t.Fatalf("missing instructions must be created with injected block: %q", instr)
		}
	})
}

func TestAnthropicInjectionReserializesRawBody(t *testing.T) {
	t.Parallel()

	const body = `{"model":"%s","max_tokens":64,"system":"base system",` +
		`"messages":[{"role":"user","content":"hello"}]}`

	t.Run("direct-anthropic-upstream", func(t *testing.T) {
		core := newReadCore(t, defaultMemoryCoreData())
		e, store, eng, _ := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, okAnthropicMessage), nil)
		m := mustCreateProviderModel(t, e.store, newAnthropicProviderModel("mock-claude", e.upstream.URL))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		bindProxyMemory(t, store, eng, key.ID)
		resp := e.postMessages(t, fmt.Sprintf(body, "mock-claude"), map[string]string{"x-api-key": token})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		sys := contentText(e.rec.Body()["system"])
		for _, want := range []string{"base system", "<aigate_memory_context>", memL3Marker} {
			if !strings.Contains(sys, want) {
				t.Fatalf("direct anthropic upstream missing %q: %q", want, sys)
			}
		}
	})

	t.Run("converted-chat-upstream", func(t *testing.T) {
		core := newReadCore(t, defaultMemoryCoreData())
		e, store, eng, _ := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, okOpenAIChatForAnthropic), nil)
		m := mustCreateProviderModel(t, e.store, newProviderModel("mock-gpt", e.upstream.URL))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		bindProxyMemory(t, store, eng, key.ID)
		resp := e.postMessages(t, fmt.Sprintf(body, "mock-gpt"), map[string]string{"x-api-key": token})
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		up := e.rec.Body()
		if up == nil {
			t.Fatal("chat upstream did not receive JSON body")
		}
		sys := messageText(t, up, 0)
		for _, want := range []string{"base system", "<aigate_memory_context>", memL3Marker} {
			if !strings.Contains(sys, want) {
				t.Fatalf("converted chat upstream system missing %q: %q", want, sys)
			}
		}
	})
}

func TestAnthropicCacheControlPreserved(t *testing.T) {
	t.Parallel()

	core := newReadCore(t, defaultMemoryCoreData())
	e, store, eng, _ := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, okAnthropicMessage), nil)
	m := mustCreateProviderModel(t, e.store, newAnthropicProviderModel("mock-claude", e.upstream.URL))
	key, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
	bindProxyMemory(t, store, eng, key.ID)
	req := `{"model":"mock-claude","max_tokens":64,` +
		`"system":[{"type":"text","text":"base system","cache_control":{"type":"ephemeral"}}],` +
		`"messages":[{"role":"user","content":"hello"}]}`
	resp := e.postMessages(t, req, map[string]string{"x-api-key": token})
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)

	blocks, ok := e.rec.Body()["system"].([]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("upstream system = %#v, want 2 blocks (original + injected)", e.rec.Body()["system"])
	}
	first, _ := blocks[0].(map[string]any)
	if first["type"] != "text" || first["text"] != "base system" {
		t.Fatalf("first system block changed: %#v", first)
	}
	cc, ok := first["cache_control"].(map[string]any)
	if !ok || cc["type"] != "ephemeral" {
		t.Fatalf("first system block cache_control lost: %#v", first)
	}
	second, _ := blocks[1].(map[string]any)
	if text, _ := second["text"].(string); !strings.Contains(text, "<aigate_memory_context>") {
		t.Fatalf("second system block missing injected context: %#v", second)
	}
}

func TestResponsesInstructionsNotEchoed(t *testing.T) {
	t.Parallel()

	const clientInstructions = "client instructions"

	storedInstructions := func(t *testing.T, e *env, id string) any {
		t.Helper()
		row, ok := storedResponse(t, e, id)
		if !ok {
			t.Fatalf("response_states row %q missing", id)
		}
		var stored map[string]any
		if err := json.Unmarshal(row.ResponseBody, &stored); err != nil {
			t.Fatalf("decode stored response body: %v", err)
		}
		return stored["instructions"]
	}

	t.Run("json-with-instructions", func(t *testing.T) {
		core := newReadCore(t, defaultMemoryCoreData())
		e, store, eng, _ := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, okResponsesBody), nil)
		m := mustCreateProviderModel(t, e.store, newResponsesProviderModel("mock-responses", e.upstream.URL))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		bindProxyMemory(t, store, eng, key.ID)
		resp := e.postResponses(t, token,
			`{"model":"mock-responses","input":"hi","instructions":"client instructions","store":true}`)
		assertStatus(t, resp, http.StatusOK)
		body := readBody(t, resp)
		out := decodeResponsesBody(t, body)
		if got, _ := out["instructions"].(string); got != clientInstructions {
			t.Fatalf("response instructions = %q, want %q", got, clientInstructions)
		}
		if strings.Contains(body, memL3Marker) {
			t.Fatalf("response must not echo memory block: %s", body)
		}
		up := e.rec.Body()
		upInstr, _ := up["instructions"].(string)
		for _, want := range []string{clientInstructions, "<aigate_memory_context>", memL3Marker} {
			if !strings.Contains(upInstr, want) {
				t.Fatalf("upstream instructions missing %q: %q", want, upInstr)
			}
		}
		id, _ := out["id"].(string)
		if got := storedInstructions(t, e, id); got != clientInstructions {
			t.Fatalf("stored response instructions = %#v, want %q", got, clientInstructions)
		}
	})

	t.Run("json-without-instructions", func(t *testing.T) {
		core := newReadCore(t, defaultMemoryCoreData())
		e, store, eng, _ := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, okResponsesBody), nil)
		m := mustCreateProviderModel(t, e.store, newResponsesProviderModel("mock-responses", e.upstream.URL))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		bindProxyMemory(t, store, eng, key.ID)
		resp := e.postResponses(t, token, `{"model":"mock-responses","input":"hi","store":true}`)
		assertStatus(t, resp, http.StatusOK)
		body := readBody(t, resp)
		out := decodeResponsesBody(t, body)
		if out["instructions"] != nil {
			t.Fatalf("response instructions = %#v, want nil when client omitted it", out["instructions"])
		}
		upInstr, _ := e.rec.Body()["instructions"].(string)
		if !strings.Contains(upInstr, "<aigate_memory_context>") || !strings.Contains(upInstr, memL3Marker) {
			t.Fatalf("upstream must still receive injected instructions: %q", upInstr)
		}
		id, _ := out["id"].(string)
		if got := storedInstructions(t, e, id); got != nil {
			t.Fatalf("stored instructions = %#v, want nil when client omitted it", got)
		}
	})

	t.Run("stream-with-instructions", func(t *testing.T) {
		core := newReadCore(t, defaultMemoryCoreData())
		e, store, eng, _ := newMemoryEnv(t, core.URL(), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, responsesSSEStream)
			w.(http.Flusher).Flush()
		}, nil)
		m := mustCreateProviderModel(t, e.store, newResponsesProviderModel("mock-responses", e.upstream.URL))
		key, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))
		bindProxyMemory(t, store, eng, key.ID)
		resp := e.postResponses(t, token,
			`{"model":"mock-responses","input":"hi","stream":true,"store":true,"instructions":"client instructions"}`)
		assertStatus(t, resp, http.StatusOK)
		stream := readBody(t, resp)
		if strings.Contains(stream, "<aigate_memory_context>") || strings.Contains(stream, memL3Marker) {
			t.Fatalf("SSE events must not echo injected instructions:\n%s", stream)
		}
		if !strings.Contains(stream, `"instructions":"client instructions"`) {
			t.Fatalf("SSE events missing clean client instructions:\n%s", stream)
		}
		id := sseResponseID(t, stream, "response.completed")
		if got := storedInstructions(t, e, id); got != clientInstructions {
			t.Fatalf("stored streaming instructions = %#v, want %q", got, clientInstructions)
		}
		upInstr, _ := e.rec.Body()["instructions"].(string)
		if !strings.Contains(upInstr, "<aigate_memory_context>") || !strings.Contains(upInstr, memL3Marker) {
			t.Fatalf("streaming upstream must receive injected instructions: %q", upInstr)
		}
	})
}

// deliverToPluginSink 是同步把回调事件交给 Memory 写侧插件的测试 Sink。
type deliverToPluginSink struct {
	mu     sync.Mutex
	plugin *memory.Plugin
	events []callback.Event
}

func (s *deliverToPluginSink) setPlugin(p *memory.Plugin) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plugin = p
}

func (s *deliverToPluginSink) Submit(e callback.Event) {
	s.mu.Lock()
	s.events = append(s.events, e)
	p := s.plugin
	s.mu.Unlock()
	if p != nil {
		_ = p.Deliver(context.Background(), []callback.Event{e})
	}
}

func (s *deliverToPluginSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events)
}

func TestResponsesBackgroundNoWriteBack(t *testing.T) {
	t.Parallel()

	core := newReadCore(t, defaultMemoryCoreData())
	sink := &deliverToPluginSink{}
	middleware := func(next http.Handler) http.Handler {
		return callback.Middleware(next, sink)
	}
	e, store, eng, plugin := newMemoryEnv(t, core.URL(), respondConstantJSON(http.StatusOK, responsesOKChatBody),
		func(cfg *memory.Config) { cfg.Extract = true }, middleware)
	sink.setPlugin(plugin)
	_, key, token := bindMockModel(t, e, "mock-a")
	bindProxyMemory(t, store, eng, key.ID)

	body := `{"model":"mock-a","input":"background input","background":true}`
	req, err := http.NewRequest(http.MethodPost, e.server.URL+responsesPath, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build background request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AIGate-Session-Id", "bg-session")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("do background request: %v", err)
	}
	assertStatus(t, resp, http.StatusOK)
	if resp.Header.Get(callback.RequestIDHeader) == "" {
		t.Fatal("callback middleware must be active on the background request")
	}
	out := decodeResponsesBody(t, readBody(t, resp))
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("background response missing id: %v", out)
	}

	waitResponseStatus(t, e, token, id, "completed")
	if n := core.writeCount(); n != 0 {
		t.Fatalf("background response must not write back, got %d write calls", n)
	}
	if core.countPath("/v3/core/read") == 0 {
		t.Fatalf("background request must still read injected memory")
	}
}

func TestInjectionUsesDSHSession(t *testing.T) {
	t.Parallel()

	core := newReadCore(t, defaultMemoryCoreData())
	e, _, token := newProxyMemoryChatEnv(t, core, respondConstantJSON(http.StatusOK, okChatBodyHello))

	cases := []struct {
		name        string
		headers     map[string]string
		body        string
		wantSession string
	}{
		{
			name:        "deepseek-harness-header",
			headers:     map[string]string{"x-deepseek-harness-session-id": "dsh-session-1"},
			body:        chatRequestWithSystem("mock-a", "base system"),
			wantSession: "dsh-session-1",
		},
		{
			name:        "prompt-cache-key",
			headers:     nil,
			body:        `{"model":"mock-a","prompt_cache_key":"pck-session-2","messages":[{"role":"system","content":"base system"},{"role":"user","content":"hello"}]}`,
			wantSession: "pck-session-2",
		},
		{
			name:        "metadata-session-id",
			headers:     nil,
			body:        `{"model":"mock-a","metadata":{"session_id":"meta-session-3"},"messages":[{"role":"system","content":"base system"},{"role":"user","content":"hello"}]}`,
			wantSession: "meta-session-3",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := core.callCount()
			for i := 0; i < 2; i++ {
				resp := e.postChat(t, token, tc.body, tc.headers)
				assertStatus(t, resp, http.StatusOK)
				_ = readBody(t, resp)
			}
			after := core.callCount()
			if after-before != 3 {
				t.Fatalf("Core calls for two identical requests = %d, want 3 (second cached)", after-before)
			}
			calls := core.snapshot()
			for _, call := range calls[before:after] {
				if call.Body["session_id"] != tc.wantSession {
					t.Fatalf("%s read session_id = %v, want %q", call.Path, call.Body["session_id"], tc.wantSession)
				}
			}
			if got := messageText(t, e.rec.Body(), 0); !strings.Contains(got, memL3Marker) {
				t.Fatalf("request using session %q did not inject memory: %q", tc.wantSession, got)
			}
		})
	}
}

func TestInjectionSessionlessCache(t *testing.T) {
	t.Parallel()

	core := newReadCore(t, defaultMemoryCoreData())
	e, _, token := newProxyMemoryChatEnv(t, core, respondConstantJSON(http.StatusOK, okChatBodyHello))
	const body = `{"model":"mock-a","messages":[{"role":"system","content":"base system"},{"role":"user","content":"hello"}]}`
	for i := 0; i < 2; i++ {
		resp := e.postChat(t, token, body, nil)
		assertStatus(t, resp, http.StatusOK)
		_ = readBody(t, resp)
		if got := messageText(t, e.rec.Body(), 0); !strings.Contains(got, memL3Marker) {
			t.Fatalf("sessionless request %d did not receive injection: %q", i, got)
		}
	}
	if core.callCount() != 3 {
		t.Fatalf("sessionless Core calls = %d, want 3 (binding-scoped cache shared)", core.callCount())
	}
	for _, call := range core.snapshot() {
		if _, ok := call.Body["session_id"]; ok {
			t.Fatalf("sessionless read must omit session_id, got %v", call.Body)
		}
	}
}

// proxyUserMappingStore 用真实 model.Store 提供 active 用户映射快照（实现 memory.UserMappingStore）。
type proxyUserMappingStore struct {
	store *model.Store
}

func (s proxyUserMappingStore) ListUserMappings(ctx context.Context) ([]memory.UserMapping, error) {
	rows, err := s.store.ListActiveMemoryUserMappings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]memory.UserMapping, 0, len(rows))
	for _, r := range rows {
		out = append(out, memory.UserMapping{
			OwnerUserID:  r.UserID,
			MemoryUserID: r.MemoryUserID,
			TeamID:       r.TeamID,
			AgentID:      r.AgentID,
		})
	}
	return out, nil
}

// countingPluginSink 同步调用插件 Deliver 并统计已完整处理的事件数（供异步回调完成轮询）。
type countingPluginSink struct {
	mu        sync.Mutex
	plugin    *memory.Plugin
	completed int
}

func (s *countingPluginSink) Submit(e callback.Event) {
	if s.plugin != nil {
		_ = s.plugin.Deliver(context.Background(), []callback.Event{e})
	}
	s.mu.Lock()
	s.completed++
	s.mu.Unlock()
}

func (s *countingPluginSink) completedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.completed
}

// TestMemoryAutoMapsByKeyOwnerAndSkipsInternalLLMKey 黑盒验证数据面按密钥属主自动映射身份注入与回流，
// 且名为 memory-core-llm 的内部专用 key 既不注入记忆也不写回对话。
func TestMemoryAutoMapsByKeyOwnerAndSkipsInternalLLMKey(t *testing.T) {
	core := newReadCore(t, defaultMemoryCoreData())

	sink := &countingPluginSink{}
	middleware := func(next http.Handler) http.Handler {
		return callback.Middleware(next, sink)
	}
	e := newEnvWithOptions(t, respondConstantJSON(http.StatusOK, okChatBodyHello), nil, middleware)
	cfg := proxyMemoryConfig(t, core.URL(), func(c *memory.Config) {
		c.Extract = true
	})

	store := e.store
	ownerA := mustCreateUser(t, store, "studyzy")
	adminUser := mustCreateUser(t, store, "admin")

	now := time.Now().UTC()
	seedActiveMapping := func(userID uint, memUser, team, agent string) {
		ok, err := store.AcquireMemoryUserMappingLease(ctx(), userID, "lease-"+memUser, now.Add(time.Minute), nil)
		if err != nil || !ok {
			t.Fatalf("acquire mapping lease user=%d: ok=%v err=%v", userID, ok, err)
		}
		ok, err = store.UpdateMemoryUserMappingByLease(ctx(), userID, "lease-"+memUser, map[string]any{
			"memory_user_id": memUser,
			"team_id":        team,
			"agent_id":       agent,
			"status":         model.MemoryUserMappingActive,
		})
		if err != nil || !ok {
			t.Fatalf("activate mapping user=%d: ok=%v err=%v", userID, ok, err)
		}
	}
	seedActiveMapping(ownerA.ID, "mu-study", "team-s", "agt-s")
	seedActiveMapping(adminUser.ID, "mu-admin", "team-admin", "agt-admin")

	eng := memory.NewBindingEngine(&proxyMemoryBindings{}, time.Hour,
		memory.WithUserMappingStore(proxyUserMappingStore{store: store}),
		memory.WithInternalKeyResolver(func(ctx context.Context) ([]uint, error) {
			keys, err := store.ListAPIKeys(ctx)
			if err != nil {
				return nil, err
			}
			var ids []uint
			for _, k := range keys {
				if k.Name == "memory-core-llm" {
					ids = append(ids, k.ID)
				}
			}
			return ids, nil
		}),
	)
	if err := eng.Start(); err != nil {
		t.Fatalf("start memory engine: %v", err)
	}
	t.Cleanup(eng.Stop)
	client := memory.NewClient(cfg, nil)
	e.handler.SetMemoryInjector(memory.NewInjector(client, eng, cfg))
	sink.plugin = memory.NewPlugin(client, eng, cfg)

	m := mustCreateProviderModel(t, store, newProviderModel("mock-a", e.upstream.URL))
	_, tokenOwnerA := mustCreateNamedKey(t, store, ownerA.ID, "ownerA", m.ID)
	_, tokenAdminNormal := mustCreateNamedKey(t, store, adminUser.ID, "admin-normal", m.ID)
	_, tokenInternal := mustCreateNamedKey(t, store, adminUser.ID, "memory-core-llm", m.ID)
	eng.Reload()

	// 1. ownerA 的 key 发 chat：上游 system 含记忆，Core 读三元组为 A 的用户映射。
	respA := e.postChat(t, tokenOwnerA, chatRequestWithSystem("mock-a", "base system"), map[string]string{"X-AIGate-Session-Id": "sess-a"})
	assertStatus(t, respA, http.StatusOK)
	_ = readBody(t, respA)
	if sys := messageText(t, e.rec.Body(), 0); !strings.Contains(sys, "<aigate_memory_context>") {
		t.Fatalf("ownerA upstream system 缺少记忆块: %q", sys)
	}
	// admin 的普通 key 走自动映射到 admin 三元组。
	respAdmin := e.postChat(t, tokenAdminNormal, chatRequestWithSystem("mock-a", "base system"), map[string]string{"X-AIGate-Session-Id": "sess-admin"})
	assertStatus(t, respAdmin, http.StatusOK)
	_ = readBody(t, respAdmin)

	// 2. memory-core-llm 的 key 发 chat：上游不含记忆块，且不产生任何读写。
	coreCallsBeforeInternal := core.callCount()
	respInternal := e.postChat(t, tokenInternal, chatRequestWithSystem("mock-a", "base system"), map[string]string{"X-AIGate-Session-Id": "sess-internal"})
	assertStatus(t, respInternal, http.StatusOK)
	_ = readBody(t, respInternal)
	if sys := messageText(t, e.rec.Body(), 0); strings.Contains(sys, "<aigate_memory_context>") {
		t.Fatalf("memory-core-llm key 不应注入记忆块: %q", sys)
	}

	// 等待 3 条请求事件经回调全部投递完成。
	deadline := time.Now().Add(5 * time.Second)
	for sink.completedCount() < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := sink.completedCount(); got < 3 {
		t.Fatalf("回调投递完成数 = %d, want >= 3", got)
	}

	calls := core.snapshot()
	if len(calls) != coreCallsBeforeInternal {
		t.Fatalf("内部 key 触发 Core 调用后计数变化: %d -> %d", coreCallsBeforeInternal, len(calls))
	}
	readTriples := map[string]bool{}
	writeCount := 0
	for _, call := range calls {
		switch call.Path {
		case "/v3/core/read":
			readTriples[fmt.Sprintf("%v/%v/%v", call.Body["user_id"], call.Body["team_id"], call.Body["agent_id"])] = true
		case "/v3/conversation/add", "/v3/skill/conversation/add":
			writeCount++
			key := fmt.Sprintf("%v/%v/%v", call.Body["user_id"], call.Body["team_id"], call.Body["agent_id"])
			if key != "mu-study/team-s/agt-s" && key != "mu-admin/team-admin/agt-admin" {
				t.Fatalf("回流三元组非预期: %s", key)
			}
		}
	}
	if !readTriples["mu-study/team-s/agt-s"] || !readTriples["mu-admin/team-admin/agt-admin"] {
		t.Fatalf("Core 读三元组不符合用户映射: %v", readTriples)
	}
	if writeCount != 4 {
		t.Fatalf("conversation/add 写次数 = %d, want 4（ownerA L0+Skill 与 admin L0+Skill，内部 key 0 次）", writeCount)
	}
}

// mustCreateNamedKey 创建指定名称与属主的密钥并绑定模型，供内部专用 key 按名称识别。
func mustCreateNamedKey(t *testing.T, store *model.Store, ownerID uint, name string, providerModelID uint) (*model.APIKey, string) {
	t.Helper()
	key, token := mustCreateKey(t, store, ownerID, 0, primary(providerModelID, 0))
	if _, err := store.UpdateAPIKey(ctx(), key.ID, map[string]any{"name": name}); err != nil {
		t.Fatalf("update key name: %v", err)
	}
	key.Name = name
	return key, token
}
