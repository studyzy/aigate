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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/memory"
	"github.com/tencentcloud/aigate/internal/provider"
)

// allowPrivateUpstreamsForTest 放行回环地址并在用例结束后恢复严格模式（provider 是包级状态）。
func allowPrivateUpstreamsForTest(t *testing.T) {
	t.Helper()
	provider.SetAllowPrivateUpstreams(true)
	t.Cleanup(func() { provider.SetAllowPrivateUpstreams(false) })
}

// testConfig 经 ParseConfig 生成测试配置，确保走真实的缺省归一化路径。
func testConfig(t *testing.T, endpoint string, timeoutMS int) memory.Config {
	t.Helper()
	raw := fmt.Sprintf(`{"endpoint":%q,"timeout_ms":%d}`, endpoint, timeoutMS)
	cfg, err := memory.ParseConfig(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("ParseConfig(%s): %v", raw, err)
	}
	return cfg
}

// testIDs 是身份字段齐全的测试用隔离标识。
func testIDs() memory.Identity {
	return memory.Identity{
		TeamID:    "team-1",
		UserID:    "user-1",
		AgentID:   "agent-1",
		SessionID: "sess-1",
		TaskID:    "task-1",
		SpaceID:   "aigate",
	}
}

func TestClientTokenFuncCalledPerPost(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	var mu sync.Mutex
	var auths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"code":0,"message":"","request_id":"req-1","data":{}}`)
	}))
	defer server.Close()

	var calls atomic.Int64
	client := memory.NewClient(testConfig(t, server.URL, 800), func(ctx context.Context) (string, error) {
		n := calls.Add(1)
		return fmt.Sprintf("tok-%d", n), nil
	})
	for _, path := range []string{"/v3/core/read", "/v3/scenario/ls"} {
		if _, err := client.Post(context.Background(), path, map[string]any{}, testIDs()); err != nil {
			t.Fatalf("Post(%s): %v", path, err)
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("TokenFunc calls = %d, want 2", got)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"Bearer tok-1", "Bearer tok-2"}
	if len(auths) != len(want) {
		t.Fatalf("Authorization headers = %v, want %v", auths, want)
	}
	for i := range want {
		if auths[i] != want[i] {
			t.Errorf("Authorization[%d] = %q, want %q", i, auths[i], want[i])
		}
	}
}

func TestClientNilTokenFuncNoAuthorization(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	type captured struct {
		auth        []string
		serviceID   string
		contentType string
	}
	got := make(chan captured, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- captured{
			auth:        r.Header.Values("Authorization"),
			serviceID:   r.Header.Get("x-tdai-service-id"),
			contentType: r.Header.Get("Content-Type"),
		}
		_, _ = io.WriteString(w, `{"code":0,"message":"","request_id":"req-1","data":{}}`)
	}))
	defer server.Close()

	client := memory.NewClient(testConfig(t, server.URL, 800), nil)
	if _, err := client.Post(context.Background(), "/v3/core/read", nil, testIDs()); err != nil {
		t.Fatalf("Post: %v", err)
	}
	c := <-got
	if len(c.auth) != 0 {
		t.Errorf("Authorization headers = %v, want none when TokenFunc is nil", c.auth)
	}
	if c.serviceID != "aigate" {
		t.Errorf("x-tdai-service-id = %q, want aigate", c.serviceID)
	}
	if !strings.HasPrefix(c.contentType, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", c.contentType)
	}
}

func TestClientTokenFuncErrorIsCredentialUnavailable(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"code":0,"message":"","request_id":"req-1","data":{}}`)
	}))
	defer server.Close()

	tokenErr := errors.New("vault down")
	client := memory.NewClient(testConfig(t, server.URL, 800), func(ctx context.Context) (string, error) {
		return "", tokenErr
	})
	_, err := client.Post(context.Background(), "/v3/core/read", nil, testIDs())
	if err == nil {
		t.Fatal("Post with failing TokenFunc should return an error")
	}
	if !errors.Is(err, memory.ErrCredentialUnavailable) {
		t.Errorf("error = %v, want errors.Is ErrCredentialUnavailable", err)
	}
	if !errors.Is(err, tokenErr) {
		t.Errorf("error = %v, want wrapped TokenFunc error", err)
	}
	if hits.Load() != 0 {
		t.Errorf("server hits = %d, want 0 when token resolution fails", hits.Load())
	}
}

func TestClientEmptyTokenIsCredentialUnavailable(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"code":0,"message":"","request_id":"req-1","data":{}}`)
	}))
	defer server.Close()

	client := memory.NewClient(testConfig(t, server.URL, 800), func(ctx context.Context) (string, error) {
		return "", nil
	})
	_, err := client.Post(context.Background(), "/v3/core/read", nil, testIDs())
	if err == nil || !errors.Is(err, memory.ErrCredentialUnavailable) {
		t.Fatalf("Post with empty token: err = %v, want ErrCredentialUnavailable", err)
	}
	if hits.Load() != 0 {
		t.Errorf("server hits = %d, want 0 when token is empty", hits.Load())
	}
}

func TestClientTimeout(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(500 * time.Millisecond):
		}
	}))
	defer server.Close()

	client := memory.NewClient(testConfig(t, server.URL, 50), func(ctx context.Context) (string, error) {
		return "svc-token", nil
	})
	_, err := client.Post(context.Background(), "/v3/core/read", nil, testIDs())
	if err == nil {
		t.Fatal("Post should fail on timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want errors.Is context.DeadlineExceeded", err)
	}
}

func TestClientNon2xxReturnsStatusError(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "bad gateway")
	}))
	defer server.Close()

	client := memory.NewClient(testConfig(t, server.URL, 800), func(ctx context.Context) (string, error) {
		return "svc-token", nil
	})
	raw, err := client.Post(context.Background(), "/v3/core/read", nil, testIDs())
	if err == nil {
		t.Fatal("Post should fail on non-2xx status")
	}
	if !errors.Is(err, memory.ErrCoreStatus) {
		t.Errorf("error = %v, want errors.Is ErrCoreStatus", err)
	}
	if !strings.Contains(err.Error(), "502") {
		t.Errorf("error = %v, want status code in message", err)
	}
	if raw != nil {
		t.Errorf("data = %s, want nil on non-2xx", raw)
	}
}

func TestClientNonZeroCodeReturnsCoreError(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"code":1,"message":"invalid service id","request_id":"req-1","data":{"ignored":true}}`)
	}))
	defer server.Close()

	client := memory.NewClient(testConfig(t, server.URL, 800), func(ctx context.Context) (string, error) {
		return "svc-token", nil
	})
	raw, err := client.Post(context.Background(), "/v3/core/read", nil, testIDs())
	if err == nil {
		t.Fatal("Post should fail when envelope code != 0")
	}
	if !errors.Is(err, memory.ErrCoreCode) {
		t.Errorf("error = %v, want errors.Is ErrCoreCode", err)
	}
	if !strings.Contains(err.Error(), "invalid service id") {
		t.Errorf("error = %v, want Core message in message", err)
	}
	if raw != nil {
		t.Errorf("data = %s, want nil when code != 0", raw)
	}
}

func TestClientOmitsEmptySessionAndTask(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	bodies := make(chan map[string]any, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		bodies <- body
		_, _ = io.WriteString(w, `{"code":0,"message":"","request_id":"req-1","data":{}}`)
	}))
	defer server.Close()

	client := memory.NewClient(testConfig(t, server.URL, 800), func(ctx context.Context) (string, error) {
		return "svc-token", nil
	})
	ids := memory.Identity{TeamID: "team-1", UserID: "user-1", AgentID: "agent-1"}
	callerBody := map[string]any{"char_budget": 10}
	if _, err := client.Post(context.Background(), "/v3/skill/listing", callerBody, ids); err != nil {
		t.Fatalf("Post: %v", err)
	}
	body := <-bodies
	for _, key := range []string{"session_id", "task_id", "space_id"} {
		if _, ok := body[key]; ok {
			t.Errorf("body[%q] should be omitted when identity field is empty: %v", key, body)
		}
	}
	if _, ok := body["query"]; ok {
		t.Errorf("body[query] should not be added: %v", body)
	}
	if body["team_id"] != "team-1" || body["user_id"] != "user-1" || body["agent_id"] != "agent-1" {
		t.Errorf("identity fields in body = %v", body)
	}
	if _, ok := callerBody["team_id"]; ok {
		t.Errorf("Post mutated caller body map: %v", callerBody)
	}
}

func TestClientRejectsInvalidPath(t *testing.T) {
	allowPrivateUpstreamsForTest(t)
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"code":0,"message":"","request_id":"req-1","data":{}}`)
	}))
	defer server.Close()

	client := memory.NewClient(testConfig(t, server.URL, 800), func(ctx context.Context) (string, error) {
		return "svc-token", nil
	})
	for _, path := range []string{"", "v3/core/read", "http://evil.example/v3/core/read", "//evil.example/v3/core/read"} {
		if _, err := client.Post(context.Background(), path, nil, testIDs()); err == nil {
			t.Errorf("Post path %q should be rejected", path)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("server hits = %d, want 0 for invalid paths", hits.Load())
	}
}
