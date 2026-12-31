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
// 以及 Core 停服后数据面仍返回 200。mock Core 实现契约的 5 个 /v3 数据端点与按用户自动开通
// 所需的 /v3/meta/* 元数据端点。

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
	// 自动开通（auto_provision）相关固定值。
	memoryAdminUserKeyE2E = "sk-mem-admin-e2e"
	memoryDefaultUserKey  = "sk-mem-testdefaultkey000000000000000"
	memoryInternalKeyName = "memory-core-llm"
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

// memoryMetaUser 是 mock Core 元数据库里的一位用户（user/create 时创建，返回固定 default_user_key）。
type memoryMetaUser struct {
	UserID         string
	Username       string
	UserType       string
	ExternalID     string
	DefaultUserKey string
}

// memoryMetaTeam 是 mock Core 元数据库里的个人 team。
type memoryMetaTeam struct {
	TeamID      string
	Name        string
	OwnerUserID string
	Status      string
}

// memoryMetaAgent 是 mock Core 元数据库里的 default agent。
type memoryMetaAgent struct {
	AgentID     string
	TeamID      string
	OwnerUserID string
	Name        string
	Status      string
}

// memoryCoreMock 是进程内的假 MemoryCore：实现契约的 5 个 /v3 数据端点与开通所需的 /v3/meta/*
// 元数据端点，返回 code=0 信封，并记录请求路径、请求头与 body 供断言；元数据有状态，支持幂等查询与创建。
type memoryCoreMock struct {
	mu        sync.Mutex
	calls     []memoryCoreCall
	server    *httptest.Server
	closeOnce sync.Once

	metaUsers    map[string]*memoryMetaUser
	externalIDs  map[string]string
	teams        map[string]*memoryMetaTeam
	teamByOwner  map[string]string
	agents       map[string]*memoryMetaAgent
	agentByOwner map[string]string
	metaSeq      int
}

func newMemoryCoreMock() *memoryCoreMock {
	m := &memoryCoreMock{
		metaUsers:    map[string]*memoryMetaUser{},
		externalIDs:  map[string]string{},
		teams:        map[string]*memoryMetaTeam{},
		teamByOwner:  map[string]string{},
		agents:       map[string]*memoryMetaAgent{},
		agentByOwner: map[string]string{},
	}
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
	metaPaths := []string{
		"/v3/meta/auth/verify",
		"/v3/meta/user/find-by-external",
		"/v3/meta/user/get",
		"/v3/meta/user/create",
		"/v3/meta/team/list",
		"/v3/meta/team/create",
		"/v3/meta/agent/list",
		"/v3/meta/agent/create",
		"/v3/meta/user-key/list",
		"/v3/meta/user-key/create",
		"/v3/meta/user-key/revoke",
	}
	for _, path := range metaPaths {
		mux.HandleFunc(path, m.handleMeta)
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

// metaUserByExternal 按 external_id 查找 mock Core 已创建的用户实体。
func (m *memoryCoreMock) metaUserByExternal(externalID string) (memoryMetaUser, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	userID, ok := m.externalIDs[externalID]
	if !ok {
		return memoryMetaUser{}, false
	}
	u := m.metaUsers[userID]
	if u == nil {
		return memoryMetaUser{}, false
	}
	return *u, true
}

// metaTeamByOwner 按属主 user_id 查找 mock Core 已创建的个人 team。
func (m *memoryCoreMock) metaTeamByOwner(ownerUserID string) (memoryMetaTeam, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	teamID, ok := m.teamByOwner[ownerUserID]
	if !ok {
		return memoryMetaTeam{}, false
	}
	team := m.teams[teamID]
	if team == nil {
		return memoryMetaTeam{}, false
	}
	return *team, true
}

// metaAgentByOwner 按属主 user_id 查找 mock Core 已创建的 default agent。
func (m *memoryCoreMock) metaAgentByOwner(ownerUserID string) (memoryMetaAgent, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	agentID, ok := m.agentByOwner[ownerUserID]
	if !ok {
		return memoryMetaAgent{}, false
	}
	agent := m.agents[agentID]
	if agent == nil {
		return memoryMetaAgent{}, false
	}
	return *agent, true
}

// handleMeta 响应 /v3/meta/* 元数据端点：auth/verify 固定返回 system_admin；
// 用户/团队/agent 维护进程内状态，支持幂等查询与确定性创建，供自动开通流程使用。
func (m *memoryCoreMock) handleMeta(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body failed", http.StatusBadRequest)
		return
	}
	var bodyMap map[string]any
	if err := json.Unmarshal(body, &bodyMap); err != nil {
		bodyMap = map[string]any{}
	}
	m.mu.Lock()
	m.calls = append(m.calls, memoryCoreCall{
		Path:   r.URL.Path,
		Method: r.Method,
		Header: r.Header.Clone(),
		Body:   bodyMap,
	})
	m.mu.Unlock()

	writeOK := func(data any) {
		payload, err := json.Marshal(map[string]any{
			"code": 0, "message": "", "request_id": "e2e-core", "data": data,
		})
		if err != nil {
			http.Error(w, "encode response failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}
	userEntity := func(u *memoryMetaUser) map[string]any {
		return map[string]any{
			"user_id":          u.UserID,
			"username":         u.Username,
			"user_type":        u.UserType,
			"external_id":      u.ExternalID,
			"default_user_key": u.DefaultUserKey,
		}
	}

	switch r.URL.Path {
	case "/v3/meta/auth/verify":
		writeOK(map[string]any{"valid": true, "user": map[string]any{"user_type": "system_admin"}})
	case "/v3/meta/user/find-by-external":
		externalID, _ := bodyMap["external_id"].(string)
		m.mu.Lock()
		userID, ok := m.externalIDs[externalID]
		var entity map[string]any
		if ok {
			if u := m.metaUsers[userID]; u != nil {
				entity = userEntity(u)
			} else {
				ok = false
			}
		}
		m.mu.Unlock()
		if !ok {
			writeOK(nil)
			return
		}
		writeOK(entity)
	case "/v3/meta/user/get":
		userID, _ := bodyMap["user_id"].(string)
		m.mu.Lock()
		u := m.metaUsers[userID]
		var entity map[string]any
		if u != nil {
			entity = userEntity(u)
		}
		m.mu.Unlock()
		if entity == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"message":"user not found","request_id":"e2e-core","data":null}`))
			return
		}
		writeOK(entity)
	case "/v3/meta/user/create":
		username, _ := bodyMap["username"].(string)
		externalID, _ := bodyMap["external_id"].(string)
		candidate, _ := bodyMap["user_id"].(string)
		m.mu.Lock()
		userID := ""
		if candidate != "" && m.metaUsers[candidate] == nil {
			userID = candidate
		}
		for userID == "" {
			m.metaSeq++
			userID = fmt.Sprintf("usr-auto-%d", m.metaSeq)
			if m.metaUsers[userID] != nil {
				userID = ""
			}
		}
		u := &memoryMetaUser{
			UserID:         userID,
			Username:       username,
			UserType:       "normal",
			ExternalID:     externalID,
			DefaultUserKey: memoryDefaultUserKey,
		}
		m.metaUsers[userID] = u
		if externalID != "" {
			m.externalIDs[externalID] = userID
		}
		entity := userEntity(u)
		m.mu.Unlock()
		writeOK(entity)
	case "/v3/meta/team/list":
		owner, _ := bodyMap["user_id"].(string)
		m.mu.Lock()
		items := []map[string]any{}
		if team := m.teams[m.teamByOwner[owner]]; team != nil {
			items = append(items, map[string]any{
				"team_id": team.TeamID, "name": team.Name,
				"owner_user_id": team.OwnerUserID, "status": team.Status,
			})
		}
		m.mu.Unlock()
		writeOK(map[string]any{"items": items, "total": len(items)})
	case "/v3/meta/team/create":
		name, _ := bodyMap["name"].(string)
		owner, _ := bodyMap["owner_user_id"].(string)
		m.mu.Lock()
		team := m.teams[m.teamByOwner[owner]]
		if team == nil {
			m.metaSeq++
			teamID := fmt.Sprintf("team-auto-%d", m.metaSeq)
			team = &memoryMetaTeam{TeamID: teamID, Name: name, OwnerUserID: owner, Status: "active"}
			m.teams[teamID] = team
			m.teamByOwner[owner] = teamID
		}
		entity := map[string]any{
			"team_id": team.TeamID, "name": team.Name,
			"owner_user_id": team.OwnerUserID, "status": team.Status,
		}
		m.mu.Unlock()
		writeOK(entity)
	case "/v3/meta/agent/list":
		owner, _ := bodyMap["owner_user_id"].(string)
		teamID, _ := bodyMap["team_id"].(string)
		m.mu.Lock()
		items := []map[string]any{}
		if agent := m.agents[m.agentByOwner[owner]]; agent != nil && (teamID == "" || agent.TeamID == teamID) {
			items = append(items, map[string]any{
				"agent_id": agent.AgentID, "team_id": agent.TeamID,
				"owner_user_id": agent.OwnerUserID, "name": agent.Name, "status": agent.Status,
			})
		}
		m.mu.Unlock()
		writeOK(map[string]any{"items": items, "total": len(items)})
	case "/v3/meta/agent/create":
		teamID, _ := bodyMap["team_id"].(string)
		owner, _ := bodyMap["owner_user_id"].(string)
		name, _ := bodyMap["name"].(string)
		m.mu.Lock()
		agent := m.agents[m.agentByOwner[owner]]
		if agent == nil {
			m.metaSeq++
			agentID := fmt.Sprintf("agt-auto-%d", m.metaSeq)
			agent = &memoryMetaAgent{AgentID: agentID, TeamID: teamID, OwnerUserID: owner, Name: name, Status: "active"}
			m.agents[agentID] = agent
			m.agentByOwner[owner] = agentID
		}
		entity := map[string]any{
			"agent_id": agent.AgentID, "team_id": agent.TeamID,
			"owner_user_id": agent.OwnerUserID, "name": agent.Name, "status": agent.Status,
		}
		m.mu.Unlock()
		writeOK(entity)
	case "/v3/meta/user-key/list":
		writeOK(map[string]any{"items": []any{}, "total": 0})
	case "/v3/meta/user-key/create":
		m.mu.Lock()
		m.metaSeq++
		seq := m.metaSeq
		m.mu.Unlock()
		writeOK(map[string]any{
			"key_id":    fmt.Sprintf("uk-tmp-%d", seq),
			"key_value": fmt.Sprintf("sk-mem-tmp-%d", seq),
		})
	case "/v3/meta/user-key/revoke":
		writeOK(map[string]any{"revoked": true})
	default:
		http.NotFound(w, r)
	}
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

// memoryCallByPathUser 返回 mock Core 在 path 上收到的、body.user_id 等于 userID 的调用快照。
func memoryCallByPathUser(core *memoryCoreMock, path, userID string) []memoryCoreCall {
	var out []memoryCoreCall
	for _, call := range core.callsPath(path) {
		if got, _ := call.Body["user_id"].(string); got == userID {
			out = append(out, call)
		}
	}
	return out
}

// assertMemoryTriple 校验 Core 调用体里的 user_id/team_id/agent_id 等于期望三元组。
func assertMemoryTriple(t *testing.T, call memoryCoreCall, wantUser, wantTeam, wantAgent string) {
	t.Helper()
	for field, want := range map[string]string{"user_id": wantUser, "team_id": wantTeam, "agent_id": wantAgent} {
		if got, _ := call.Body[field].(string); got != want {
			t.Errorf("core %s body %s = %q, want %q", call.Path, field, got, want)
		}
	}
}

// TestE2EMemoryAutoProvisionAndInternalKey 覆盖按属主用户自动开通与隔离、显式绑定优先级、
// memory-core-llm 专用 key 排除，以及删除绑定恢复默认按用户映射的语义前提。
func TestE2E_MemoryAutoProvisionAndInternalKey(t *testing.T) {
	bin := requireEnv(t, envBinKey)
	dsn := requireEnv(t, envDSNKey)
	cliBin := requireEnv(t, envCLIBinKey)

	core := newMemoryCoreMock()
	t.Cleanup(core.close)
	upstream := newUpstreamMock(kindOpenAI)
	t.Cleanup(upstream.Close)

	// 步骤 1 先在默认（-memory=none）网关下预置：Core 凭据、管理员 user_key 凭据、
	// 下游模型、用户 B 及其 Key（无 memory_bindings 行）、专用 LLM Key 与显式绑定 Key。
	defaultGW := startGateway(t, bin, dsn)
	_, serviceModelID, downstreamName := newDownstream(
		t, defaultGW.baseURL, "memory-auto-e2e-model", upstream.URL()+"/v1", "openai-completions", nil)

	credID := m3bCreateCredential(t, defaultGW.baseURL, adminToken, "memory-core-auto-e2e", memoryCoreTokenE2E)
	var adminUserKeyCred struct {
		ID uint `json:"id"`
	}
	adminCLI(t, cliBin, defaultGW.baseURL, &adminUserKeyCred,
		"credentials", "create", "--data", "@"+cliDataFile(t, "memory-admin-user-key-cred.json", map[string]any{
			"name": "memory-core-admin-user-key",
			"secrets": []map[string]any{
				{"key": "x-tdai-user-key", "value": memoryAdminUserKeyE2E, "location": "header"},
			},
		}))
	if adminUserKeyCred.ID == 0 {
		t.Fatal("credentials create response is missing id for the admin user key credential")
	}

	userB := createUser(t, defaultGW.baseURL, "e2e-memory-userb", 0)
	keyB := createKey(t, defaultGW.baseURL, map[string]any{
		"name":       "memory-e2e-userb-key",
		"user_id":    userB.ID,
		"group_id":   0,
		"max_tokens": 0,
		"bindings":   []map[string]any{{"service_model_id": serviceModelID}},
	})
	if keyB.Token == "" {
		t.Fatal("keys create response for user B is missing the one-time plaintext token")
	}

	internalKey := createKey(t, defaultGW.baseURL, map[string]any{
		"name":       memoryInternalKeyName,
		"user_id":    1,
		"group_id":   0,
		"max_tokens": 0,
		"bindings":   []map[string]any{{"service_model_id": serviceModelID}},
	})
	if internalKey.Token == "" {
		t.Fatal("keys create response for memory-core-llm is missing the one-time plaintext token")
	}

	boundKey := createKey(t, defaultGW.baseURL, map[string]any{
		"name":       "memory-e2e-userb-bound-key",
		"user_id":    userB.ID,
		"group_id":   0,
		"max_tokens": 0,
		"bindings":   []map[string]any{{"service_model_id": serviceModelID}},
	})
	if boundKey.Token == "" {
		t.Fatal("keys create response for the explicitly bound key is missing the one-time plaintext token")
	}
	adminCLI(t, cliBin, defaultGW.baseURL, new(struct{}),
		"memory-binding", "create", "--data", "@"+cliDataFile(t, "memory-binding-explicit.json", map[string]any{
			"api_key_id":     boundKey.ID,
			"memory_user_id": memoryMemoryUserID,
			"team_id":        memoryTeamID,
			"agent_id":       memoryAgentID,
			"task_id":        memoryTaskID,
		}))

	// 断言用户 B 的 Key 没有手工内存绑定（默认路径的唯一前提）。
	db := openE2EDB(t, dsn)
	var bindingCount int
	if err := db.QueryRow(rebind("SELECT COUNT(*) FROM memory_bindings WHERE api_key_id = ?"), keyB.ID).Scan(&bindingCount); err != nil {
		t.Fatalf("failed to count memory_bindings for user B key: %v", err)
	}
	if bindingCount != 0 {
		t.Fatalf("user B key has %d memory_bindings rows, want 0", bindingCount)
	}
	defaultGW.stop()

	// 步骤 2：以 -memory=core + 自动开通配置启动网关。
	configPath := filepath.Join(t.TempDir(), "memory-auto-config.json")
	config := map[string]any{
		"endpoint":                     core.url(),
		"credential_id":                credID,
		"service_id":                   memoryServiceID,
		"timeout_ms":                   2000,
		"cache_ttl_seconds":            0,
		"inject":                       true,
		"extract":                      true,
		"admin_user_key_credential_id": adminUserKeyCred.ID,
		"auto_provision":               true,
		"meta_timeout_ms":              2000,
	}
	if err := os.WriteFile(configPath, mustJSON(t, config), 0o600); err != nil {
		t.Fatalf("failed to write the memory auto config file: %v", err)
	}
	gateway := startGatewayAt(t, bin, dsn, gatewayPort(t),
		"-memory=core", "-memory-config-file", configPath)

	// 步骤 3：启动存量扫描开通用户 B（user/team/agent 创建 + 映射落库 active）。
	externalIDB := fmt.Sprintf("aigate:%d", userB.ID)
	var metaUserB memoryMetaUser
	waitFor(t, "mock Core creates the Core user/team/agent for user B", 10*time.Second, func() error {
		u, ok := core.metaUserByExternal(externalIDB)
		if !ok {
			return fmt.Errorf("mock Core has no user for external_id %s", externalIDB)
		}
		if _, ok := core.metaTeamByOwner(u.UserID); !ok {
			return fmt.Errorf("mock Core has no team for %s", u.UserID)
		}
		if _, ok := core.metaAgentByOwner(u.UserID); !ok {
			return fmt.Errorf("mock Core has no agent for %s", u.UserID)
		}
		metaUserB = u
		return nil
	})
	teamB, ok := core.metaTeamByOwner(metaUserB.UserID)
	if !ok {
		t.Fatalf("mock Core lost the team for %s", metaUserB.UserID)
	}
	agentB, ok := core.metaAgentByOwner(metaUserB.UserID)
	if !ok {
		t.Fatalf("mock Core lost the agent for %s", metaUserB.UserID)
	}
	if metaUserB.DefaultUserKey != memoryDefaultUserKey {
		t.Fatalf("user/create default_user_key = %q, want %q", metaUserB.DefaultUserKey, memoryDefaultUserKey)
	}

	waitFor(t, "memory_user_mappings row for user B is active with the provisioned triple", 10*time.Second, func() error {
		var status, memoryUserID, teamID, agentID, userKeyEnc string
		err := db.QueryRow(rebind(
			"SELECT status, memory_user_id, team_id, agent_id, user_key_enc FROM memory_user_mappings WHERE user_id = ?"),
			userB.ID).Scan(&status, &memoryUserID, &teamID, &agentID, &userKeyEnc)
		if err != nil {
			return fmt.Errorf("query memory_user_mappings for user B: %w", err)
		}
		if memoryUserID != metaUserB.UserID || teamID != teamB.TeamID || agentID != agentB.AgentID {
			return fmt.Errorf("mapping triple = (%q,%q,%q), want (%q,%q,%q)", memoryUserID, teamID, agentID,
				metaUserB.UserID, teamB.TeamID, agentB.AgentID)
		}
		if status != "active" {
			return fmt.Errorf("mapping status = %q, want active", status)
		}
		if userKeyEnc == "" {
			return fmt.Errorf("mapping user_key_enc is empty, want the persisted default_user_key")
		}
		return nil
	})

	// 共享 mock Core 的会话断言只按我们的会话标识过滤，避免受到同库其他用户开通/请求的干扰。
	if n := core.countPath("/v3/meta/user-key/create"); n != 0 {
		t.Fatalf("mock Core received %d /v3/meta/user-key/create calls, want 0 when default_user_key is persisted", n)
	}

	// 步骤 4：用户 B 的 Key 无绑定行，按属主用户自动映射：读侧注入、写侧回流传同一三元组。
	sessionB := "e2e-session-user-b"
	waitFor(t, "user B first request injects memory context via the auto mapping", 10*time.Second, func() error {
		status, body := postChatWithSessionHeader(t, gateway.baseURL, keyB.Token, sessionB, map[string]any{
			"model": downstreamName,
			"messages": []map[string]string{
				{"role": "system", "content": "base system"},
				{"role": "user", "content": "user b question"},
			},
		})
		if status != http.StatusOK {
			return fmt.Errorf("chat from user B expected 200, got %d, response: %s", status, body)
		}
		system := upstreamChatSystem(t, upstream.lastRequest().Body)
		if !strings.Contains(system, memoryContextOpenTag) {
			return fmt.Errorf("upstream system missing %q yet: %q", memoryContextOpenTag, system)
		}
		return nil
	})
	readCallsB := memoryCallByPathUser(core, "/v3/core/read", metaUserB.UserID)
	if len(readCallsB) == 0 {
		t.Fatal("mock Core received no /v3/core/read call with user B's provisioned user_id")
	}
	assertMemoryTriple(t, readCallsB[0], metaUserB.UserID, teamB.TeamID, agentB.AgentID)
	if got, _ := readCallsB[0].Body["session_id"].(string); got != sessionB {
		t.Errorf("core /v3/core/read body session_id = %q, want %q", got, sessionB)
	}

	waitFor(t, "mock Core receives /v3/conversation/add with user B's provisioned triple", 10*time.Second, func() error {
		for _, call := range memoryCallByPathUser(core, "/v3/conversation/add", metaUserB.UserID) {
			if got, _ := call.Body["session_id"].(string); got == sessionB {
				return nil
			}
		}
		return fmt.Errorf("mock Core has no /v3/conversation/add for session %s with user_id %s", sessionB, metaUserB.UserID)
	})
	for _, call := range memoryCallByPathUser(core, "/v3/conversation/add", metaUserB.UserID) {
		if got, _ := call.Body["session_id"].(string); got != sessionB {
			continue
		}
		assertMemoryTriple(t, call, metaUserB.UserID, teamB.TeamID, agentB.AgentID)
		if _, hasTask := call.Body["task_id"]; hasTask {
			t.Errorf("auto mapping /v3/conversation/add must not carry task_id: %v", call.Body)
		}
	}

	// 步骤 5：memory-core-llm 专用 key 不注入、不回流；先发它的请求，再用显式绑定 Key 的写入作为顺序栅栏。
	sessionInternal := "e2e-session-internal"
	status, body := postChatWithSessionHeader(t, gateway.baseURL, internalKey.Token, sessionInternal, map[string]any{
		"model": downstreamName,
		"messages": []map[string]string{
			{"role": "system", "content": "base system"},
			{"role": "user", "content": "internal key request"},
		},
	})
	if status != http.StatusOK {
		t.Fatalf("chat with memory-core-llm expected 200, got %d, response: %s", status, body)
	}
	if system := upstreamChatSystem(t, upstream.lastRequest().Body); system != "base system" {
		t.Errorf("upstream system for memory-core-llm = %q, want unchanged base system", system)
	}

	// 显式绑定 Key：admin 的三元组覆盖自动映射，仍按显式三元组（含 task_id）注入与回流。
	sessionBound := "e2e-session-bound"
	status, body = postChatWithSessionHeader(t, gateway.baseURL, boundKey.Token, sessionBound, map[string]any{
		"model": downstreamName,
		"messages": []map[string]string{
			{"role": "system", "content": "base system"},
			{"role": "user", "content": "bound key question"},
		},
	})
	if status != http.StatusOK {
		t.Fatalf("chat with explicitly bound key expected 200, got %d, response: %s", status, body)
	}
	if system := upstreamChatSystem(t, upstream.lastRequest().Body); !strings.Contains(system, memoryContextOpenTag) {
		t.Errorf("explicit binding lost its memory injection: %q", system)
	}
	waitFor(t, "mock Core receives the bound key's /v3/conversation/add with the explicit triple", 10*time.Second, func() error {
		for _, call := range core.callsPath("/v3/conversation/add") {
			if got, _ := call.Body["session_id"].(string); got != sessionBound {
				continue
			}
			for field, want := range map[string]string{
				"user_id":  memoryMemoryUserID,
				"team_id":  memoryTeamID,
				"agent_id": memoryAgentID,
				"task_id":  memoryTaskID,
			} {
				if got, _ := call.Body[field].(string); got != want {
					return fmt.Errorf("bound key /v3/conversation/add body %s = %q, want %q", field, got, want)
				}
			}
			return nil
		}
		return fmt.Errorf("mock Core has no /v3/conversation/add for session %s", sessionBound)
	})

	// 显式绑定 Key 的写入已到达：同一回调队列按序处理，此时再断言专用 key 既无注入也无回流。
	for _, call := range core.snapshot() {
		if got, _ := call.Body["session_id"].(string); got == sessionInternal {
			t.Errorf("mock Core received %s for memory-core-llm session: %v", call.Path, call.Body)
		}
	}
	for _, call := range core.callsPath("/v3/conversation/add") {
		if strings.Contains(fmt.Sprintf("%v", call.Body), "internal key request") {
			t.Errorf("mock Core wrote the memory-core-llm conversation turn: %v", call.Body)
		}
	}

	// 步骤 6：删除显式绑定恢复默认按用户映射而非关闭。
	var bindings struct {
		Items []struct {
			ID       uint `json:"id"`
			APIKeyID uint `json:"api_key_id"`
		} `json:"items"`
	}
	adminCLI(t, cliBin, gateway.baseURL, &bindings, "memory-binding", "list")
	var boundBindingID uint
	for _, it := range bindings.Items {
		if it.APIKeyID == uint(boundKey.ID) {
			boundBindingID = it.ID
		}
	}
	if boundBindingID == 0 {
		t.Fatalf("memory-binding list did not include the explicit binding for key %d", boundKey.ID)
	}
	adminCLI(t, cliBin, gateway.baseURL, new(struct{}), "memory-binding", "delete", "--id", fmt.Sprintf("%d", boundBindingID))
	sessionRestored := "e2e-session-binding-restored"
	waitFor(t, "deleting the binding restores the default per-user auto mapping for the key", 10*time.Second, func() error {
		status, body := postChatWithSessionHeader(t, gateway.baseURL, boundKey.Token, sessionRestored, map[string]any{
			"model": downstreamName,
			"messages": []map[string]string{
				{"role": "system", "content": "base system"},
				{"role": "user", "content": "restored mapping question"},
			},
		})
		if status != http.StatusOK {
			return fmt.Errorf("chat after binding deletion expected 200, got %d, response: %s", status, body)
		}
		calls := memoryCallByPathUser(core, "/v3/core/read", metaUserB.UserID)
		for _, call := range calls {
			if got, _ := call.Body["session_id"].(string); got == sessionRestored {
				return nil
			}
		}
		return fmt.Errorf("mock Core has no /v3/core/read with user B's provisioned user_id for session %s", sessionRestored)
	})
	for _, call := range memoryCallByPathUser(core, "/v3/core/read", metaUserB.UserID) {
		if got, _ := call.Body["session_id"].(string); got != sessionRestored {
			continue
		}
		assertMemoryTriple(t, call, metaUserB.UserID, teamB.TeamID, agentB.AgentID)
		if _, hasTask := call.Body["task_id"]; hasTask {
			t.Errorf("restored auto mapping /v3/core/read must not carry task_id: %v", call.Body)
		}
	}
}

func formatMemoryCoreCount(path string, got, want int) error {
	return fmt.Errorf("mock Core received %d %s calls, want at least %d", got, path, want)
}
