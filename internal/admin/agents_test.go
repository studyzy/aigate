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

package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aigate/internal/model"
)

// agentResp 是 Agent 管理接口响应的黑盒契约（不依赖 dto 的 Go 类型）。
type agentResp struct {
	ID              uint            `json:"id"`
	Name            string          `json:"name"`
	Description     string          `json:"description"`
	CardURL         string          `json:"card_url"`
	JSONRPCURL      string          `json:"jsonrpc_url"`
	ProtocolVersion string          `json:"protocol_version"`
	Card            json.RawMessage `json:"card"`
	CardFetchedAt   string          `json:"card_fetched_at"`
	AuthMode        string          `json:"auth_mode"`
	CredentialID    uint            `json:"credential_id"`
	TimeoutSeconds  int             `json:"timeout_seconds"`
	Enabled         bool            `json:"enabled"`
	CreatedAt       string          `json:"created_at"`
	UpdatedAt       string          `json:"updated_at"`
}

type agentListResp struct {
	Agents []agentResp `json:"agents"`
}

// newAgentCardUpstream 起一个返回 v0.3 形状卡片的上游；接口地址与卡片同源。
func newAgentCardUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/agent-card.json" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w,
			`{"name":"weather","description":"upstream weather agent","url":"http://%s/rpc","protocolVersion":"0.3.0","skills":[{"id":"s1","name":"forecast"}]}`,
			r.Host)
	}))
	t.Cleanup(upstream.Close)
	return upstream
}

// assertNoProbeFields 断言 Agent 响应体未新增探测健康字段（既有响应结构不变）。
func assertNoProbeFields(t *testing.T, body []byte) {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode agent response: %v, body: %s", err, body)
	}
	for _, key := range []string{"last_probe_at", "last_probe_ok", "last_probe_error_kind", "health"} {
		if _, ok := doc[key]; ok {
			t.Fatalf("agent response must not expose probe field %q: %s", key, body)
		}
	}
}

// switchableAgentCardUpstream 是可切换行为的卡片上游：ok 返回 1 个 skill 的 v0.3 卡片，
// fail 返回 500，block 阻塞到请求 ctx 结束并通过 reached/exited 通道告知测试。
type switchableAgentCardUpstream struct {
	srv     *httptest.Server
	mu      sync.Mutex
	mode    string
	desc    string
	reached chan struct{}
	exited  chan struct{}
}

// newSwitchableAgentCardUpstream 起一个默认为 ok 模式的可控上游。
func newSwitchableAgentCardUpstream(t *testing.T) *switchableAgentCardUpstream {
	t.Helper()
	u := &switchableAgentCardUpstream{mode: "ok", desc: "upstream weather agent"}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/agent-card.json" {
			http.NotFound(w, r)
			return
		}
		u.mu.Lock()
		mode, desc, reached, exited := u.mode, u.desc, u.reached, u.exited
		u.mu.Unlock()
		switch mode {
		case "fail":
			http.Error(w, "upstream down", http.StatusInternalServerError)
		case "block":
			select {
			case reached <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			select {
			case exited <- struct{}{}:
			default:
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w,
				`{"name":"weather","description":%q,"url":"http://%s/rpc","protocolVersion":"0.3.0","skills":[{"id":"s1","name":"forecast"}]}`,
				desc, r.Host)
		}
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// setMode 切换上游模式；进入 block 模式时重建 reached/exited 通道供单次用例等待。
func (u *switchableAgentCardUpstream) setMode(mode string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.mode = mode
	if mode == "block" {
		u.reached = make(chan struct{}, 1)
		u.exited = make(chan struct{}, 1)
	}
}

// setDescription 修改 ok 模式返回卡片的 description。
func (u *switchableAgentCardUpstream) setDescription(desc string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.desc = desc
}

// TestAdminAgentsCRUD 覆盖 Agent 的创建/详情/列表/局部更新/删除与各类错误分支。
func TestAdminAgentsCRUD(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	upstream := newAgentCardUpstream(t)
	srv, _, adminToken := newAgentAdminServer(t)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/agents", adminToken, map[string]any{
		"name":            "weather",
		"description":     "my weather agent",
		"card_url":        upstream.URL,
		"timeout_seconds": 45,
	})
	assertStatus(t, status, http.StatusCreated, body)
	created := mustDecode[agentResp](t, body)
	if created.ID == 0 || created.Name != "weather" || created.Description != "my weather agent" ||
		created.CardURL != upstream.URL || created.JSONRPCURL != upstream.URL+"/rpc" ||
		created.ProtocolVersion != "0.3" || created.AuthMode != model.AgentAuthModeNone ||
		created.CredentialID != 0 || created.TimeoutSeconds != 45 || !created.Enabled ||
		created.CardFetchedAt == "" {
		t.Fatalf("create response = %+v", created)
	}
	if !strings.Contains(string(created.Card), `"name":"weather"`) {
		t.Fatalf("card snapshot = %s", created.Card)
	}

	status, body = doRequest(t, srv, http.MethodGet, "/admin/agents/"+itoa(created.ID), adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[agentResp](t, body)
	if got.ID != created.ID || got.Description != "my weather agent" {
		t.Fatalf("get response = %+v", got)
	}

	status, body = doRequest(t, srv, http.MethodGet, "/admin/agents", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	list := mustDecode[agentListResp](t, body)
	if len(list.Agents) != 1 || list.Agents[0].ID != created.ID {
		t.Fatalf("list = %+v", list.Agents)
	}

	// 局部更新描述与启停，不触发重新拉取卡片。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/agents/"+itoa(created.ID), adminToken, map[string]any{
		"description": "updated",
		"enabled":     false,
	})
	assertStatus(t, status, http.StatusOK, body)
	updated := mustDecode[agentResp](t, body)
	if updated.Description != "updated" || updated.Enabled {
		t.Fatalf("update response = %+v", updated)
	}
	status, body = doRequest(t, srv, http.MethodGet, "/admin/agents/"+itoa(created.ID), adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if mustDecode[agentResp](t, body).Enabled {
		t.Fatalf("enabled=false 未落库")
	}

	// name 不可修改。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/agents/"+itoa(created.ID), adminToken, map[string]any{
		"name": "renamed",
	})
	assertStatus(t, status, http.StatusBadRequest, body)

	// 上游不可达时重新发现失败，且不得改写已落库配置。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/agents/"+itoa(created.ID), adminToken, map[string]any{
		"card_url": "http://127.0.0.1:1/card",
	})
	assertStatus(t, status, http.StatusBadGateway, body)
	status, body = doRequest(t, srv, http.MethodGet, "/admin/agents/"+itoa(created.ID), adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if got := mustDecode[agentResp](t, body); got.CardURL != upstream.URL {
		t.Fatalf("card_url 被失败请求改写为 %q", got.CardURL)
	}

	// 同名冲突。
	status, body = doRequest(t, srv, http.MethodPost, "/admin/agents", adminToken, map[string]any{
		"name":     "weather",
		"card_url": upstream.URL,
	})
	assertStatus(t, status, http.StatusConflict, body)
	if msg := decodeError(t, body).Error.Message; msg != "agent name already exists" {
		t.Fatalf("conflict message = %q", msg)
	}

	// 显式 enabled=false 在创建时必须落库为 false（default:true 列不得覆盖它）。
	status, body = doRequest(t, srv, http.MethodPost, "/admin/agents", adminToken, map[string]any{
		"name":     "disabled-agent",
		"card_url": upstream.URL,
		"enabled":  false,
	})
	assertStatus(t, status, http.StatusCreated, body)
	disabled := mustDecode[agentResp](t, body)
	if disabled.Enabled {
		t.Fatalf("create enabled=false 返回了 enabled=true")
	}
	status, body = doRequest(t, srv, http.MethodGet, "/admin/agents/"+itoa(disabled.ID), adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if mustDecode[agentResp](t, body).Enabled {
		t.Fatalf("create enabled=false 未落库")
	}

	// 描述留空时回落到卡片描述。
	if disabled.Description != "upstream weather agent" {
		t.Fatalf("description fallback = %q", disabled.Description)
	}

	// 删除后不可再查。
	status, body = doRequest(t, srv, http.MethodDelete, "/admin/agents/"+itoa(created.ID), adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if ok := mustDecode[struct {
		OK bool `json:"ok"`
	}](t, body); !ok.OK {
		t.Fatalf("delete response = %s", body)
	}
	status, body = doRequest(t, srv, http.MethodGet, "/admin/agents/"+itoa(created.ID), adminToken, nil)
	assertStatus(t, status, http.StatusNotFound, body)
	status, body = doRequest(t, srv, http.MethodPut, "/admin/agents/999999", adminToken, map[string]any{"description": "x"})
	assertStatus(t, status, http.StatusNotFound, body)
	status, body = doRequest(t, srv, http.MethodDelete, "/admin/agents/999999", adminToken, nil)
	assertStatus(t, status, http.StatusNotFound, body)
}

// TestAdminAgentsDiscoverPreview 覆盖保存前探测：不落库，预览地址指向网关 /a2a/<name>。
func TestAdminAgentsDiscoverPreview(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	upstream := newAgentCardUpstream(t)
	srv, _, adminToken := newAgentAdminServer(t)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/agents/discover", adminToken, map[string]any{
		"name":      "weather-bot",
		"card_url":  upstream.URL,
		"auth_mode": "none",
	})
	assertStatus(t, status, http.StatusOK, body)
	preview := mustDecode[struct {
		Card            json.RawMessage `json:"card"`
		PublicCard      json.RawMessage `json:"public_card"`
		JSONRPCURL      string          `json:"jsonrpc_url"`
		ProtocolVersion string          `json:"protocol_version"`
	}](t, body)
	if preview.JSONRPCURL != upstream.URL+"/rpc" || preview.ProtocolVersion != "0.3" {
		t.Fatalf("preview = %+v", preview)
	}
	var publicCard struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(preview.PublicCard, &publicCard); err != nil {
		t.Fatalf("unmarshal public_card: %v", err)
	}
	if want := srv.URL + "/a2a/weather-bot"; publicCard.URL != want {
		t.Fatalf("public_card.url = %q, want %q", publicCard.URL, want)
	}
	// 预览不落库。
	status, body = doRequest(t, srv, http.MethodGet, "/admin/agents", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if got := mustDecode[agentListResp](t, body); len(got.Agents) != 0 {
		t.Fatalf("discover 预览不应落库，list = %+v", got.Agents)
	}
}

// TestAdminAgentsAuthRequired 覆盖管理面鉴权：匿名 401、非管理员 403、管理员 200。
func TestAdminAgentsAuthRequired(t *testing.T) {
	srv, store, adminToken := newAgentAdminServer(t)
	_, userToken := seedUser(t, store, "bob", model.RoleUser, true)

	status, body := doRequest(t, srv, http.MethodGet, "/admin/agents", "", nil)
	assertStatus(t, status, http.StatusUnauthorized, body)
	status, body = doRequest(t, srv, http.MethodGet, "/admin/agents", userToken, nil)
	assertStatus(t, status, http.StatusForbidden, body)
	status, body = doRequest(t, srv, http.MethodGet, "/admin/agents", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
}

// TestAdminCredentialAgentRefConflict 覆盖被 Agent 引用的凭据：agent_refs 计数与删除 409。
func TestAdminCredentialAgentRefConflict(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	upstream := newAgentCardUpstream(t)
	srv, _, adminToken := newAgentAdminServer(t)

	cred := createCredential(t, srv, adminToken, "agent-cred", []map[string]any{
		headerSecret("Authorization", "sk-agent-ref"),
	}, nil)
	status, body := doRequest(t, srv, http.MethodPost, "/admin/agents", adminToken, map[string]any{
		"name":          "weather",
		"card_url":      upstream.URL,
		"auth_mode":     "credential",
		"credential_id": cred.ID,
	})
	assertStatus(t, status, http.StatusCreated, body)
	agent := mustDecode[agentResp](t, body)
	if agent.AuthMode != "credential" || agent.CredentialID != cred.ID {
		t.Fatalf("create agent = %+v", agent)
	}

	status, body = doRequest(t, srv, http.MethodGet, "/admin/credentials", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	list := mustDecode[credentialListResp](t, body)
	if len(list.Credentials) != 1 || list.Credentials[0].AgentRefs != 1 {
		t.Fatalf("credentials list = %+v", list.Credentials)
	}

	status, body = doRequest(t, srv, http.MethodGet, "/admin/credentials/"+itoa(cred.ID), adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	if got := mustDecode[credentialResp](t, body); got.AgentRefs != 1 {
		t.Fatalf("credential agent_refs = %d, want 1", got.AgentRefs)
	}

	status, body = doRequest(t, srv, http.MethodDelete, "/admin/credentials/"+itoa(cred.ID), adminToken, nil)
	assertStatus(t, status, http.StatusConflict, body)
	if want := "credential is referenced by 1 agent(s); detach them before deleting"; decodeError(t, body).Error.Message != want {
		t.Fatalf("conflict message = %q", decodeError(t, body).Error.Message)
	}

	// 解除授权后可以删除。
	status, body = doRequest(t, srv, http.MethodDelete, "/admin/agents/"+itoa(agent.ID), adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	status, body = doRequest(t, srv, http.MethodDelete, "/admin/credentials/"+itoa(cred.ID), adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
}

// TestAdminAgentsRefresh 覆盖 POST /admin/agents/{id}/refresh 成功与失败保留旧快照。
func TestAdminAgentsRefresh(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	var (
		card atomic.Value
		fail atomic.Bool
	)
	card.Store(`{"name":"weather","description":"upstream weather agent","url":"","protocolVersion":"0.3.0"}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(card.Load().(string)))
	}))
	t.Cleanup(upstream.Close)
	card.Store(`{"name":"weather","description":"upstream weather agent","url":"` + upstream.URL + `/rpc","protocolVersion":"0.3.0"}`)

	srv, _, adminToken := newAgentAdminServer(t)
	status, body := doRequest(t, srv, http.MethodPost, "/admin/agents", adminToken, map[string]any{
		"name":     "weather",
		"card_url": upstream.URL,
	})
	assertStatus(t, status, http.StatusCreated, body)
	created := mustDecode[agentResp](t, body)
	if created.JSONRPCURL != upstream.URL+"/rpc" {
		t.Fatalf("create jsonrpc_url = %q", created.JSONRPCURL)
	}

	// 上游卡片变更后刷新应更新快照与运行时视图。
	card.Store(`{"name":"weather","description":"upstream weather agent","url":"` + upstream.URL + `/rpc-v2","protocolVersion":"1.2.0"}`)
	status, body = doRequest(t, srv, http.MethodPost, "/admin/agents/"+itoa(created.ID)+"/refresh", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	refreshed := mustDecode[agentResp](t, body)
	if refreshed.JSONRPCURL != upstream.URL+"/rpc-v2" || refreshed.ProtocolVersion != "1.2" ||
		!strings.Contains(string(refreshed.Card), "rpc-v2") || refreshed.Description != "upstream weather agent" {
		t.Fatalf("refresh response = %+v card=%s", refreshed, refreshed.Card)
	}

	// 刷新失败返回 502 并保留旧快照。
	fail.Store(true)
	status, body = doRequest(t, srv, http.MethodPost, "/admin/agents/"+itoa(created.ID)+"/refresh", adminToken, nil)
	assertStatus(t, status, http.StatusBadGateway, body)
	status, body = doRequest(t, srv, http.MethodGet, "/admin/agents/"+itoa(created.ID), adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	got := mustDecode[agentResp](t, body)
	if got.JSONRPCURL != upstream.URL+"/rpc-v2" || got.ProtocolVersion != "1.2" ||
		!strings.Contains(string(got.Card), "rpc-v2") {
		t.Fatalf("failed refresh changed snapshot: %+v card=%s", got, got.Card)
	}

	// 不存在的 Agent 返回 404。
	status, body = doRequest(t, srv, http.MethodPost, "/admin/agents/999999/refresh", adminToken, nil)
	assertStatus(t, status, http.StatusNotFound, body)
}

// TestAdminAgentCreateAndUpdateProbeHealth 覆盖创建与更新连接字段时探测健康缓存的写入，
// 以及仅改非连接字段、重拉失败时健康与配置的保持。
func TestAdminAgentCreateAndUpdateProbeHealth(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	upstream := newAgentCardUpstream(t)
	upstream2 := newAgentCardUpstream(t)
	srv, store, adminToken := newAgentAdminServer(t)
	ctx := context.Background()

	status, body := doRequest(t, srv, http.MethodPost, "/admin/agents", adminToken, map[string]any{
		"name":     "weather",
		"card_url": upstream.URL,
	})
	assertStatus(t, status, http.StatusCreated, body)
	assertNoProbeFields(t, body)
	created := mustDecode[agentResp](t, body)
	stored, err := store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get created agent: %v", err)
	}
	if stored.LastProbeAt == nil || !stored.LastProbeOK || stored.LastProbeSkillCount != 1 ||
		stored.LastProbeErrorKind != "" || stored.LastProbeLatencyMS < 0 ||
		!stored.CardFetchedAt.Equal(*stored.LastProbeAt) {
		t.Fatalf("create probe health = %+v (card_fetched_at=%v)", stored, stored.CardFetchedAt)
	}

	// 仅改 description / enabled 不触碰健康。
	probeAt := *stored.LastProbeAt
	status, body = doRequest(t, srv, http.MethodPut, "/admin/agents/"+itoa(created.ID), adminToken, map[string]any{
		"description": "x",
	})
	assertStatus(t, status, http.StatusOK, body)
	assertNoProbeFields(t, body)
	stored, err = store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get agent after description update: %v", err)
	}
	if stored.LastProbeAt == nil || !stored.LastProbeAt.Equal(probeAt) || !stored.LastProbeOK {
		t.Fatalf("description update changed probe health = %+v", stored)
	}
	status, body = doRequest(t, srv, http.MethodPut, "/admin/agents/"+itoa(created.ID), adminToken, map[string]any{
		"enabled": false,
	})
	assertStatus(t, status, http.StatusOK, body)
	assertNoProbeFields(t, body)
	stored, err = store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get agent after enabled update: %v", err)
	}
	if stored.LastProbeAt == nil || !stored.LastProbeAt.Equal(probeAt) || !stored.LastProbeOK {
		t.Fatalf("enabled update changed probe health = %+v", stored)
	}

	// 改 timeout_seconds（连接字段）重新探测成功。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/agents/"+itoa(created.ID), adminToken, map[string]any{
		"timeout_seconds": 30,
	})
	assertStatus(t, status, http.StatusOK, body)
	assertNoProbeFields(t, body)
	stored, err = store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get agent after timeout update: %v", err)
	}
	if stored.LastProbeAt == nil || !stored.LastProbeOK || stored.LastProbeErrorKind != "" ||
		stored.LastProbeSkillCount != 1 || stored.LastProbeLatencyMS < 0 ||
		!stored.CardFetchedAt.Equal(*stored.LastProbeAt) {
		t.Fatalf("timeout update probe health = %+v (card_fetched_at=%v)", stored, stored.CardFetchedAt)
	}

	// 改 card_url 到第二台上游（同卡片），健康随新连接更新。
	status, body = doRequest(t, srv, http.MethodPut, "/admin/agents/"+itoa(created.ID), adminToken, map[string]any{
		"card_url": upstream2.URL,
	})
	assertStatus(t, status, http.StatusOK, body)
	assertNoProbeFields(t, body)
	stored, err = store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get agent after card_url update: %v", err)
	}
	if stored.CardURL != upstream2.URL || stored.LastProbeAt == nil || !stored.LastProbeOK ||
		stored.LastProbeErrorKind != "" || stored.LastProbeSkillCount != 1 ||
		stored.LastProbeLatencyMS < 0 || !stored.CardFetchedAt.Equal(*stored.LastProbeAt) {
		t.Fatalf("card_url update probe health = %+v (card_fetched_at=%v)", stored, stored.CardFetchedAt)
	}

	// 把 card_url PUT 到失败模式上游：502 且配置/快照/健康与修改前完全一致。
	failing := newSwitchableAgentCardUpstream(t)
	failing.setMode("fail")
	before, err := store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get agent before failed update: %v", err)
	}
	status, body = doRequest(t, srv, http.MethodPut, "/admin/agents/"+itoa(created.ID), adminToken, map[string]any{
		"card_url": failing.srv.URL,
	})
	assertStatus(t, status, http.StatusBadGateway, body)
	after, err := store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get agent after failed update: %v", err)
	}
	if after.CardURL != before.CardURL || after.CardJSON != before.CardJSON ||
		!after.CardFetchedAt.Equal(before.CardFetchedAt) || after.JSONRPCURL != before.JSONRPCURL ||
		after.ProtocolVersion != before.ProtocolVersion || after.Description != before.Description ||
		after.Enabled != before.Enabled || !after.UpdatedAt.Equal(before.UpdatedAt) ||
		(after.LastProbeAt == nil) != (before.LastProbeAt == nil) ||
		(after.LastProbeAt != nil && !after.LastProbeAt.Equal(*before.LastProbeAt)) ||
		after.LastProbeOK != before.LastProbeOK ||
		after.LastProbeLatencyMS != before.LastProbeLatencyMS ||
		after.LastProbeSkillCount != before.LastProbeSkillCount ||
		after.LastProbeErrorKind != before.LastProbeErrorKind {
		t.Fatalf("failed update changed stored agent: before=%+v after=%+v", before, after)
	}
}

// TestAdminAgentRefreshProbeHealth 覆盖刷新成功写成功健康、刷新失败写失败健康且不改 updated_at。
func TestAdminAgentRefreshProbeHealth(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	upstream := newSwitchableAgentCardUpstream(t)
	srv, store, adminToken := newAgentAdminServer(t)
	ctx := context.Background()

	status, body := doRequest(t, srv, http.MethodPost, "/admin/agents", adminToken, map[string]any{
		"name":     "weather",
		"card_url": upstream.srv.URL,
	})
	assertStatus(t, status, http.StatusCreated, body)
	created := mustDecode[agentResp](t, body)
	before, err := store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get created agent: %v", err)
	}
	if before.LastProbeAt == nil || !before.LastProbeOK || before.LastProbeSkillCount != 1 {
		t.Fatalf("create probe health = %+v", before)
	}

	// 上游改为 500：刷新 502，写失败健康，快照与 updated_at 不变。
	upstream.setMode("fail")
	status, body = doRequest(t, srv, http.MethodPost, "/admin/agents/"+itoa(created.ID)+"/refresh", adminToken, nil)
	assertStatus(t, status, http.StatusBadGateway, body)
	if decodeError(t, body).Error.Message == "" {
		t.Fatalf("failed refresh error body = %s", body)
	}
	failed, err := store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get agent after failed refresh: %v", err)
	}
	if failed.LastProbeAt == nil || failed.LastProbeOK ||
		failed.LastProbeErrorKind != "unreachable" || failed.LastProbeSkillCount != 0 ||
		failed.LastProbeLatencyMS < 0 || !failed.CardFetchedAt.Equal(before.CardFetchedAt) ||
		!failed.UpdatedAt.Equal(before.UpdatedAt) || failed.CardJSON != before.CardJSON {
		t.Fatalf("failed refresh probe health = %+v (before=%+v)", failed, before)
	}

	// 上游恢复并返回新卡片：刷新 200，写成功健康，探测时间与 card_fetched_at 一致。
	upstream.setDescription("upstream weather agent 2")
	upstream.setMode("ok")
	status, body = doRequest(t, srv, http.MethodPost, "/admin/agents/"+itoa(created.ID)+"/refresh", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	assertNoProbeFields(t, body)
	refreshed, err := store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get agent after refresh: %v", err)
	}
	if refreshed.LastProbeAt == nil || !refreshed.LastProbeOK ||
		refreshed.LastProbeErrorKind != "" || refreshed.LastProbeSkillCount != 1 ||
		refreshed.LastProbeLatencyMS < 0 || !refreshed.CardFetchedAt.Equal(*refreshed.LastProbeAt) {
		t.Fatalf("refresh probe health = %+v (card_fetched_at=%v)", refreshed, refreshed.CardFetchedAt)
	}
}

// TestAdminAgentRefreshCanceledSkipsProbe 覆盖管理端请求取消时探测未完成、不写失败健康。
func TestAdminAgentRefreshCanceledSkipsProbe(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	upstream := newSwitchableAgentCardUpstream(t)
	srv, store, adminToken := newAgentAdminServer(t)
	ctx := context.Background()

	status, body := doRequest(t, srv, http.MethodPost, "/admin/agents", adminToken, map[string]any{
		"name":     "weather",
		"card_url": upstream.srv.URL,
	})
	assertStatus(t, status, http.StatusCreated, body)
	created := mustDecode[agentResp](t, body)
	before, err := store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get created agent: %v", err)
	}
	if before.LastProbeAt == nil || !before.LastProbeOK {
		t.Fatalf("create probe health = %+v", before)
	}

	upstream.setMode("block")
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost,
		srv.URL+"/admin/agents/"+itoa(created.ID)+"/refresh", nil)
	if err != nil {
		t.Fatalf("build refresh request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+adminToken)
	done := make(chan error, 1)
	go func() {
		resp, doErr := srv.Client().Do(req)
		if doErr == nil {
			_ = resp.Body.Close()
		}
		done <- doErr
	}()

	select {
	case <-upstream.reached:
	case <-time.After(5 * time.Second):
		t.Fatal("上游未收到刷新探测请求")
	}
	cancel()
	select {
	case <-upstream.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("上游阻塞的探测请求未退出")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("刷新请求未返回")
	}
	// 给 handler 收尾留出时间，再断言健康仍是创建时的成功值。
	time.Sleep(100 * time.Millisecond)

	after, err := store.GetAgent(ctx, created.ID)
	if err != nil {
		t.Fatalf("get agent after canceled refresh: %v", err)
	}
	if after.LastProbeAt == nil || !after.LastProbeAt.Equal(*before.LastProbeAt) ||
		!after.LastProbeOK || after.LastProbeErrorKind != "" ||
		after.LastProbeSkillCount != before.LastProbeSkillCount ||
		!after.CardFetchedAt.Equal(before.CardFetchedAt) {
		t.Fatalf("canceled refresh changed probe health = %+v (before=%+v)", after, before)
	}
}
