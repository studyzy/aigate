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

package userapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/tencentcloud/aigate/internal/agentua"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/userapi"
)

type userAgentIconsResp struct {
	Profiles []agentua.Profile `json:"profiles"`
}

func TestUserAgentIconsFromStore(t *testing.T) {

	t.Run("all roles can read and empty table returns array", func(t *testing.T) {
		store := newTestStore(t)
		mux := http.NewServeMux()
		userapi.Register(mux, store, nil)
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)

		_, userToken := seedUser(t, store, "icons-user", model.RoleUser, 0, true)

		// 空表：profiles 为 [] 而非 null。
		status, body := doRequest(t, srv, http.MethodGet, "/api/user/agent-icons", userToken, nil)
		assertStatus(t, status, http.StatusOK, body)

		// 响应头必须显式禁用缓存（spec §7.3），避免共享代理缓存图标列表。
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/user/agent-icons", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+userToken)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("GET /api/user/agent-icons raw: %v", err)
		}
		resp.Body.Close()
		if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q, want %q", cc, "no-store")
		}
		if got := mustDecode[userAgentIconsResp](t, body); got.Profiles == nil || len(got.Profiles) != 0 {
			t.Fatalf("empty profiles = %#v, want non-nil empty slice", got.Profiles)
		}
		var raw struct {
			Profiles []map[string]json.RawMessage `json:"profiles"`
		}
		if err := json.Unmarshal(body, &raw); err != nil || raw.Profiles == nil {
			t.Fatalf("raw profiles must be non-null array: %s", body)
		}

		seeded := []model.AgentProfile{
			{Name: "codex", Icon: "builtin:code"},
			{Name: "openclaw", Icon: "builtin:pi"},
		}
		if err := store.ReplaceAgentProfiles(context.Background(), seeded); err != nil {
			t.Fatalf("seed agent profiles: %v", err)
		}

		roles := []string{model.RoleAdmin, model.RoleGroupAdmin, model.RoleProjectAdmin, model.RoleUser}
		for i, role := range roles {
			_, token := seedUser(t, store, "icons-role-"+strconv.Itoa(i), role, 0, true)
			status, body := doRequest(t, srv, http.MethodGet, "/api/user/agent-icons", token, nil)
			assertStatus(t, status, http.StatusOK, body)
			got := mustDecode[userAgentIconsResp](t, body)
			if len(got.Profiles) != 2 || got.Profiles[0] != (agentua.Profile{Name: "codex", Icon: "builtin:code"}) ||
				got.Profiles[1] != (agentua.Profile{Name: "openclaw", Icon: "builtin:pi"}) {
				t.Fatalf("role %s profiles = %+v, want seeded profiles", role, got.Profiles)
			}
			rawMap := mustDecode[map[string][]map[string]json.RawMessage](t, body)
			if len(rawMap["profiles"]) != 2 {
				t.Fatalf("raw profiles length = %d", len(rawMap["profiles"]))
			}
			for _, item := range rawMap["profiles"] {
				if len(item) != 2 || item["name"] == nil || item["icon"] == nil {
					t.Fatalf("profile item must only have name and icon: %v", item)
				}
			}
		}

		// 无 token 401。
		status, body = doRequest(t, srv, http.MethodGet, "/api/user/agent-icons", "", nil)
		assertStatus(t, status, http.StatusUnauthorized, body)
	})
}

func TestUserAgentIconsFromProvider(t *testing.T) {

	t.Run("provider takes precedence over store", func(t *testing.T) {
		store := newTestStore(t)
		if err := store.ReplaceAgentProfiles(context.Background(), []model.AgentProfile{
			{Name: "db-agent", Icon: "builtin:db"},
		}); err != nil {
			t.Fatalf("seed agent profiles: %v", err)
		}
		mux := http.NewServeMux()
		userapi.Register(mux, store, nil, userapi.WithAgentIconsProvider(func() []agentua.Profile {
			return []agentua.Profile{{Name: "openclaw", Icon: "builtin:pi"}}
		}))
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		_, token := seedUser(t, store, "provider-user", model.RoleUser, 0, true)

		status, body := doRequest(t, srv, http.MethodGet, "/api/user/agent-icons", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		got := mustDecode[userAgentIconsResp](t, body)
		if len(got.Profiles) != 1 || got.Profiles[0] != (agentua.Profile{Name: "openclaw", Icon: "builtin:pi"}) {
			t.Fatalf("provider profiles = %+v, want memory profile only", got.Profiles)
		}
	})

	t.Run("provider returning nil yields empty array", func(t *testing.T) {
		store := newTestStore(t)
		mux := http.NewServeMux()
		userapi.Register(mux, store, nil, userapi.WithAgentIconsProvider(func() []agentua.Profile {
			return nil
		}))
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		_, token := seedUser(t, store, "nil-provider-user", model.RoleUser, 0, true)

		status, body := doRequest(t, srv, http.MethodGet, "/api/user/agent-icons", token, nil)
		assertStatus(t, status, http.StatusOK, body)
		if got := mustDecode[userAgentIconsResp](t, body); got.Profiles == nil || len(got.Profiles) != 0 {
			t.Fatalf("nil provider profiles = %#v, want non-nil empty slice", got.Profiles)
		}
	})
}
