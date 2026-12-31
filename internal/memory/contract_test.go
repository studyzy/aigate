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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/memory"
)

// Core v3 契约钉住版本（v2.0.4 / 0854b06）下 5 个端点的响应 data 样例。
const (
	contractSkillListingData         = `{"listing":"<available_skills>\n- skill-a\n</available_skills>"}`
	contractCoreReadData             = `{"content":"L3 memory"}`
	contractScenarioLSData           = `{"entries":[{"path":"project/","summary":"project summary"}]}`
	contractConversationAddData      = `{"accepted_ids":["accepted-1"]}`
	contractSkillConversationAddData = `{"status":"ok"}`
)

type coreRequestRecord struct {
	Method string
	Path   string
	Header http.Header
	Body   map[string]any
}

type coreRecorder struct {
	mu   sync.Mutex
	reqs []coreRequestRecord
}

func (r *coreRecorder) add(rec coreRequestRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, rec)
}

func (r *coreRecorder) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}

func (r *coreRecorder) at(i int) coreRequestRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reqs[i]
}

// newContractCore 起一个模拟 Core 的 httptest 服务：记录请求并按路径返回 code=0 信封。
func newContractCore(t *testing.T, dataByPath map[string]string) (*httptest.Server, *coreRecorder) {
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
		data, ok := dataByPath[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"code":0,"message":"","request_id":"req-1","data":%s}`, data)
	}))
	t.Cleanup(server.Close)
	return server, rec
}

func assertJSONEqual(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("decode got data %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("decode want data %s: %v", want, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("data = %s, want %s", got, want)
	}
}

func TestCoreContractSuccess(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	dataByPath := map[string]string{
		"/v3/skill/listing":          contractSkillListingData,
		"/v3/core/read":              contractCoreReadData,
		"/v3/scenario/ls":            contractScenarioLSData,
		"/v3/conversation/add":       contractConversationAddData,
		"/v3/skill/conversation/add": contractSkillConversationAddData,
	}
	server, rec := newContractCore(t, dataByPath)
	client := memory.NewClient(testConfig(t, server.URL, 800), func(ctx context.Context) (string, error) {
		return "svc-token", nil
	})
	ids := testIDs()
	cases := []struct {
		name        string
		path        string
		body        map[string]any
		wantData    string
		isRead      bool
		isWrite     bool
		wantSpaceID string
	}{
		{
			name:     "skill-listing",
			path:     "/v3/skill/listing",
			body:     map[string]any{"char_budget": 4321},
			wantData: contractSkillListingData,
			isRead:   true,
		},
		{
			name:     "core-read",
			path:     "/v3/core/read",
			body:     map[string]any{},
			wantData: contractCoreReadData,
			isRead:   true,
		},
		{
			name:     "scenario-ls",
			path:     "/v3/scenario/ls",
			body:     map[string]any{},
			wantData: contractScenarioLSData,
			isRead:   true,
		},
		{
			name:     "conversation-add",
			path:     "/v3/conversation/add",
			body:     map[string]any{"messages": []map[string]any{{"role": "user", "content": "hi"}}},
			wantData: contractConversationAddData,
			isWrite:  true,
		},
		{
			name:        "skill-conversation-add",
			path:        "/v3/skill/conversation/add",
			body:        map[string]any{"messages": []map[string]any{{"role": "assistant", "content": "hello"}}},
			wantData:    contractSkillConversationAddData,
			isWrite:     true,
			wantSpaceID: "aigate",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := rec.len()
			raw, err := client.Post(context.Background(), tc.path, tc.body, ids)
			if err != nil {
				t.Fatalf("Post(%s): %v", tc.path, err)
			}
			if got, want := rec.len(), before+1; got != want {
				t.Fatalf("recorded requests = %d, want %d", got, want)
			}
			req := rec.at(before)
			if req.Method != http.MethodPost {
				t.Errorf("method = %q, want POST", req.Method)
			}
			if req.Path != tc.path {
				t.Errorf("path = %q, want %q", req.Path, tc.path)
			}
			if got := req.Header.Get("Authorization"); got != "Bearer svc-token" {
				t.Errorf("Authorization = %q, want %q", got, "Bearer svc-token")
			}
			if got := req.Header.Get("x-tdai-service-id"); got != "aigate" {
				t.Errorf("x-tdai-service-id = %q, want aigate", got)
			}
			if ct := req.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			body := req.Body
			if body["team_id"] != "team-1" || body["user_id"] != "user-1" || body["agent_id"] != "agent-1" {
				t.Errorf("body identity = team_id:%v user_id:%v agent_id:%v", body["team_id"], body["user_id"], body["agent_id"])
			}
			if body["session_id"] != "sess-1" {
				t.Errorf("body session_id = %v, want sess-1", body["session_id"])
			}
			if body["task_id"] != "task-1" {
				t.Errorf("body task_id = %v, want task-1", body["task_id"])
			}
			if tc.wantSpaceID != "" {
				if body["space_id"] != tc.wantSpaceID {
					t.Errorf("body space_id = %v, want %s", body["space_id"], tc.wantSpaceID)
				}
			} else if _, ok := body["space_id"]; ok {
				t.Errorf("space_id must not be sent to %s: %v", tc.path, body)
			}
			if tc.isRead {
				if _, ok := body["query"]; ok {
					t.Errorf("read request %s must not include query: %v", tc.path, body)
				}
			}
			if tc.isWrite {
				sid, _ := body["session_id"].(string)
				if sid == "" {
					t.Errorf("write request %s must carry non-empty session_id", tc.path)
				}
			}
			if tc.path == "/v3/skill/listing" {
				if got, ok := body["char_budget"].(float64); !ok || got != 4321 {
					t.Errorf("char_budget = %v, want 4321", body["char_budget"])
				}
			}
			assertJSONEqual(t, raw, tc.wantData)
		})
	}
}

func TestCoreContractErrorResponses(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	ids := testIDs()
	token := func(ctx context.Context) (string, error) { return "svc-token", nil }

	t.Run("code-nonzero", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"code":1,"message":"denied","request_id":"req-1","data":{"x":1}}`)
		}))
		defer server.Close()
		client := memory.NewClient(testConfig(t, server.URL, 800), token)
		raw, err := client.Post(context.Background(), "/v3/core/read", nil, ids)
		if err == nil {
			t.Fatal("Post should fail when code != 0")
		}
		if !errors.Is(err, memory.ErrCoreCode) {
			t.Errorf("error = %v, want errors.Is ErrCoreCode", err)
		}
		if !strings.Contains(err.Error(), "denied") {
			t.Errorf("error = %v, want Core message in message", err)
		}
		if raw != nil {
			t.Errorf("data = %s, want nil", raw)
		}
	})

	t.Run("http-500", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"internal error"}`)
		}))
		defer server.Close()
		client := memory.NewClient(testConfig(t, server.URL, 800), token)
		raw, err := client.Post(context.Background(), "/v3/core/read", nil, ids)
		if err == nil {
			t.Fatal("Post should fail on HTTP 500")
		}
		if !errors.Is(err, memory.ErrCoreStatus) {
			t.Errorf("error = %v, want errors.Is ErrCoreStatus", err)
		}
		if raw != nil {
			t.Errorf("data = %s, want nil", raw)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(500 * time.Millisecond):
			}
		}))
		defer server.Close()
		client := memory.NewClient(testConfig(t, server.URL, 50), token)
		raw, err := client.Post(context.Background(), "/v3/core/read", nil, ids)
		if err == nil {
			t.Fatal("Post should fail on timeout")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error = %v, want errors.Is context.DeadlineExceeded", err)
		}
		if raw != nil {
			t.Errorf("data = %s, want nil", raw)
		}
	})
}
