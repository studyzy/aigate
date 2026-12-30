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

// 用量会话用例：真实网关 + mock 上游，验证同一 X-Conversation-ID 下不同
// X-Conversation-Request-ID 的两次调用聚合成一个会话，无会话头请求由首条真人提问派生
// aigate-auto: 会话，并断言 GET /admin/usage/sessions 的会话摘要与
// GET /admin/usage/turns?session_key= 的轮次视图。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// usageSessionModelResponse 是测试侧解析的会话内上游模型摘要。
type usageSessionModelResponse struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// usageSessionResponse 是会话聚合视图的最小字段。
type usageSessionResponse struct {
	Key               string                      `json:"key"`
	SessionID         string                      `json:"session_id"`
	APIKeyID          uint                        `json:"api_key_id"`
	TurnCount         int                         `json:"turn_count"`
	CallCount         int                         `json:"call_count"`
	CostPlatformNanos string                      `json:"cost_platform_nanos"`
	Agents            []string                    `json:"agents"`
	Models            []usageSessionModelResponse `json:"models"`
}

// usageSessionsResponse 是 GET /admin/usage/sessions 的响应体。
type usageSessionsResponse struct {
	Total    int64                  `json:"total"`
	Sessions []usageSessionResponse `json:"sessions"`
}

// postChatWithSessionHeaders 以标准库 HTTP 发起一次带额外请求头的非流式对话请求；
// headers 为 nil 时不附加任何会话头，用于验证无会话头的请求按首条真人提问派生会话。
func postChatWithSessionHeaders(t *testing.T, baseURL, key string, headers map[string]string, payload map[string]any) (int, []byte) {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions",
		bytes.NewReader(mustJSON(t, payload)))
	if err != nil {
		t.Fatalf("failed to build the chat request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		req.Header.Set(name, value)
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

// fetchUsageSessions 拉取某密钥的会话列表：按 api_key_id 过滤，避免受同库其他测试数据影响。
func fetchUsageSessions(t *testing.T, baseURL string, apiKeyID int64) (usageSessionsResponse, error) {
	t.Helper()

	status, body := doRequest(t, http.MethodGet,
		fmt.Sprintf("%s/admin/usage/sessions?api_key_id=%d&page_size=50", baseURL, apiKeyID),
		adminToken, nil)
	if status != http.StatusOK {
		return usageSessionsResponse{}, fmt.Errorf("GET /admin/usage/sessions returned %d: %s", status, body)
	}
	var resp usageSessionsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return usageSessionsResponse{}, fmt.Errorf("decode GET /admin/usage/sessions response: %w (body=%s)", err, body)
	}
	return resp, nil
}

// TestE2E_Admin_UsageSessions 覆盖用量会话的端到端链路：同密钥同 X-Conversation-ID 的两次
// 调用（不同 X-Conversation-Request-ID）聚合成一个会话（两轮），归属该密钥且费用为正；
// 无任何会话头的调用产生派生的 aigate-auto: 会话（一轮，来源 inferred）；显式会话键可展开
// 为两条轮次并各自带调用，非法 session_key 返回 400。
func TestE2E_Admin_UsageSessions(t *testing.T) {
	bin := requireEnv(t, envBinKey)
	dsn := requireEnv(t, envDSNKey)

	mock := newUpstreamMock(kindOpenAI)
	t.Cleanup(mock.Close)

	gw := startGateway(t, bin, dsn)
	adminAuth := adminToken

	sessionID := fmt.Sprintf("e2e-usage-session-%d", time.Now().UnixNano())
	effectiveAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)

	var (
		keyID      int64
		keyToken   string
		downstream string
		session    usageSessionResponse
		derived    usageSessionResponse
	)

	t.Run("1. prepare: an upstream deployment with price, downstream name, user, group and key", func(t *testing.T) {
		providerModelID, serviceModelID, down := newDownstream(t, gw.baseURL, "e2e-usage-sessions-model",
			mock.URL()+"/v1", "openai-completions", map[string]any{
				"currency":            "CNY",
				"enable_peak_pricing": false,
				"use_upstream_cost":   false,
			})
		// 只为断言会话费用汇总为正：输出单价 4 元/百万 token（CNY），mock 固定返回 7 个输出 token。
		createPrice(t, gw.baseURL, providerModelID, map[string]any{
			"effective_at": effectiveAt,
			"peak_hours":   "{}",
			"base": map[string]any{
				"input_nanos":       "0",
				"output_nanos":      "4000000000",
				"cache_read_nanos":  "0",
				"cache_write_nanos": "0",
			},
			"rates": []map[string]any{},
		})
		groupID := m2CreateGroup(t, gw.baseURL, adminAuth, "e2e-usage-sessions-group", `[]`)
		user := createUser(t, gw.baseURL, "e2e-usage-sessions-user", groupID)
		keyID, keyToken = m2CreateKey(t, gw.baseURL, adminAuth, user.ID, groupID, serviceModelID)
		downstream = down
	})

	t.Run("2. two chat requests share X-Conversation-ID and a third carries no session header (derives one)", func(t *testing.T) {
		payload := map[string]any{
			"model":    downstream,
			"messages": []map[string]string{{"role": "user", "content": "e2e usage session"}},
		}
		for i := 1; i <= 2; i++ {
			status, body := postChatWithSessionHeaders(t, gw.baseURL, keyToken, map[string]string{
				"X-Conversation-ID":         sessionID,
				"X-Conversation-Request-ID": fmt.Sprintf("e2e-session-req-%d", i),
			}, payload)
			if status != http.StatusOK {
				t.Fatalf("session chat request %d expected 200, got %d, response: %s", i, status, body)
			}
		}
		status, body := postChatWithSessionHeaders(t, gw.baseURL, keyToken, nil, payload)
		if status != http.StatusOK {
			t.Fatalf("the session-less chat request expected 200, got %d, response: %s", status, body)
		}
	})

	t.Run("3. the shared session aggregates both turns and the session-less request adds a derived session", func(t *testing.T) {
		// 先等无会话头的推断轮落库，确保随后「恰好两个会话」的断言不是在请求尚未记账时做的。
		waitFor(t, "the session-less request is recorded as an inferred turn", usagePollTimeout, func() error {
			resp, err := fetchUsageTurns(t, gw.baseURL, keyID)
			if err != nil {
				return err
			}
			for _, turn := range resp.Turns {
				if turn.Source == "inferred" {
					return nil
				}
			}
			return fmt.Errorf("no inferred turn yet (turns=%d)", len(resp.Turns))
		})

		waitFor(t, "the explicit and derived sessions are visible in GET /admin/usage/sessions", usagePollTimeout, func() error {
			resp, err := fetchUsageSessions(t, gw.baseURL, keyID)
			if err != nil {
				return err
			}
			foundExplicit, foundDerived := false, false
			for _, got := range resp.Sessions {
				if got.SessionID == sessionID && got.TurnCount == 2 && got.CallCount >= 2 {
					session = got
					foundExplicit = true
				}
				if strings.HasPrefix(got.SessionID, "aigate-auto:") && got.TurnCount == 1 && got.CallCount >= 1 {
					derived = got
					foundDerived = true
				}
			}
			if !foundExplicit || !foundDerived {
				return fmt.Errorf("missing sessions yet: explicit=%v derived=%v (sessions=%d)",
					foundExplicit, foundDerived, len(resp.Sessions))
			}
			return nil
		})

		if session.Key == "" {
			t.Error("the session key should be non-empty")
		}
		if session.APIKeyID != uint(keyID) {
			t.Errorf("the session should belong to key %d, got %d", keyID, session.APIKeyID)
		}
		if session.TurnCount != 2 {
			t.Errorf("the session turn_count = %d, want 2", session.TurnCount)
		}
		if session.CallCount < 2 {
			t.Errorf("the session call_count = %d, want >= 2", session.CallCount)
		}
		if len(session.Agents) == 0 {
			t.Error("the session agents should be non-empty")
		}
		if len(session.Models) == 0 {
			t.Error("the session models should be non-empty")
		}
		cost, err := strconv.ParseInt(session.CostPlatformNanos, 10, 64)
		if err != nil {
			t.Errorf("the session cost_platform_nanos = %q is not an integer string: %v", session.CostPlatformNanos, err)
		} else if cost <= 0 {
			t.Errorf("the session cost_platform_nanos = %d, want > 0", cost)
		}

		if derived.Key == "" {
			t.Error("the derived session key should be non-empty")
		}
		if derived.APIKeyID != uint(keyID) {
			t.Errorf("the derived session should belong to key %d, got %d", keyID, derived.APIKeyID)
		}
		if derived.TurnCount != 1 {
			t.Errorf("the derived session turn_count = %d, want 1", derived.TurnCount)
		}
		if derived.CallCount < 1 {
			t.Errorf("the derived session call_count = %d, want >= 1", derived.CallCount)
		}
		cost, err = strconv.ParseInt(derived.CostPlatformNanos, 10, 64)
		if err != nil {
			t.Errorf("the derived session cost_platform_nanos = %q is not an integer string: %v", derived.CostPlatformNanos, err)
		} else if cost <= 0 {
			t.Errorf("the derived session cost_platform_nanos = %d, want > 0", cost)
		}

		resp, err := fetchUsageSessions(t, gw.baseURL, keyID)
		if err != nil {
			t.Fatalf("failed to re-read GET /admin/usage/sessions: %v", err)
		}
		if len(resp.Sessions) != 2 || resp.Total != 2 {
			t.Fatalf("the key should have exactly two sessions (explicit + derived), got sessions=%d total=%d",
				len(resp.Sessions), resp.Total)
		}
	})

	t.Run("4. the session key expands to its two turns and an invalid session_key is rejected", func(t *testing.T) {
		status, body := doRequest(t, http.MethodGet,
			fmt.Sprintf("%s/admin/usage/turns?session_key=%s&api_key_id=%d", gw.baseURL, session.Key, keyID),
			adminToken, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /admin/usage/turns?session_key expected 200, got %d, response: %s", status, body)
		}
		var turns usageTurnsResponse
		if err := json.Unmarshal(body, &turns); err != nil {
			t.Fatalf("failed to parse the session turns response: %v, response: %s", err, body)
		}
		if turns.Total != 2 || len(turns.Turns) != 2 {
			t.Fatalf("want two turns for session_key %s, got total=%d turns=%d", session.Key, turns.Total, len(turns.Turns))
		}
		seenTurnIDs := map[string]bool{}
		for i, turn := range turns.Turns {
			if turn.APIKeyID != uint(keyID) {
				t.Errorf("turn[%d] should belong to key %d, got %d", i, keyID, turn.APIKeyID)
			}
			if turn.Source != "header" {
				t.Errorf("turn[%d] source = %q, want header", i, turn.Source)
			}
			if len(turn.Calls) == 0 {
				t.Errorf("turn[%d] should list at least one call", i)
			}
			if turn.TurnID != "" {
				seenTurnIDs[turn.TurnID] = true
			}
		}
		for i := 1; i <= 2; i++ {
			if id := fmt.Sprintf("e2e-session-req-%d", i); !seenTurnIDs[id] {
				t.Errorf("GET /admin/usage/turns?session_key is missing turn %q", id)
			}
		}

		status, body = doRequest(t, http.MethodGet,
			fmt.Sprintf("%s/admin/usage/turns?session_key=not-a-key&api_key_id=%d", gw.baseURL, keyID),
			adminToken, nil)
		if status != http.StatusBadRequest {
			t.Fatalf("an invalid session_key expected 400, got %d, response: %s", status, body)
		}
		var errResp struct {
			Error struct {
				Message string `json:"message"`
				Code    int    `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &errResp); err != nil {
			t.Fatalf("failed to parse the invalid session_key error body: %v, response: %s", err, body)
		}
		if errResp.Error.Code != http.StatusBadRequest {
			t.Errorf("the invalid session_key error code = %d, want 400", errResp.Error.Code)
		}
		if !strings.Contains(errResp.Error.Message, "invalid session_key") {
			t.Errorf("the invalid session_key error message = %q, want it to contain invalid session_key", errResp.Error.Message)
		}
	})
}
