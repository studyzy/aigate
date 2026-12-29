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

package cli_test

import (
	"bytes"
	"net/http"
	"testing"
)

// TestAgentIdentifyCLISettingsUpdateAgentProfiles 覆盖 settings update-agent-profiles：
// PUT /admin/settings/agent-profiles，请求体来自 --data，走管理面令牌；多余参数退出 2 不发请求。
func TestAgentIdentifyCLISettingsUpdateAgentProfiles(t *testing.T) {
	body := []byte(`{"profiles":[{"name":"codex","icon":"builtin:openai"}]}`)
	respBody := []byte(`{"profiles":[{"name":"codex","icon":"builtin:openai"}]}`)

	t.Run("sends PUT with body", func(t *testing.T) {
		srv, ch := newRecordingServer(t, http.StatusOK, respBody)
		got := runCLI(t, "--url", srv.URL, "settings", "update-agent-profiles", "--data", string(body))
		if got.code != 0 {
			t.Fatalf("code = %d, 期望 0 (stdout=%q stderr=%q)", got.code, got.stdout, got.stderr)
		}
		if got.stdout != string(respBody) {
			t.Fatalf("stdout = %q, 期望原样 %q", got.stdout, respBody)
		}
		rec := recvRecorded(t, ch)
		if rec.method != http.MethodPut {
			t.Errorf("method = %q, 期望 %q", rec.method, http.MethodPut)
		}
		if rec.path != "/admin/settings/agent-profiles" {
			t.Errorf("path = %q, 期望 /admin/settings/agent-profiles", rec.path)
		}
		if !bytes.Equal(rec.body, body) {
			t.Errorf("body = %q, 期望 %q", rec.body, body)
		}
		if rec.contentType != "application/json" {
			t.Errorf("Content-Type = %q, 期望 application/json", rec.contentType)
		}
		if rec.auth != adminAuth {
			t.Errorf("Authorization = %q, 期望管理面令牌 %q", rec.auth, adminAuth)
		}
	})

	t.Run("rejects extra positional arg", func(t *testing.T) {
		srv, hits := newMockServer(t)
		got := runCLI(t, "--url", srv.URL, "settings", "update-agent-profiles", "--data", string(body), "stray")
		if got.code != 2 {
			t.Fatalf("多余位置参数退出码 = %d, 期望 2", got.code)
		}
		if *hits != 0 {
			t.Fatalf("本地参数错误不应发出请求，实际命中 %d 次", *hits)
		}
	})
}

// TestAgentIdentifyCLISettingsAgentIdentifyTest 覆盖 settings agent-identify-test：
// POST /admin/settings/agent-identify-test，请求体来自 --data，走管理面令牌。
func TestAgentIdentifyCLISettingsAgentIdentifyTest(t *testing.T) {
	body := []byte(`{"rules":[{"source":"system_prompt","pattern":"You are (Claude)","name":""}],"headers":{"User-Agent":"codex/1.0"},"system_prompt":"You are Claude"}`)
	respBody := []byte(`{"matched":true,"agent":"claude","matched_rule_index":0,"rule_count":1,"source":"system_prompt","header":"","pattern":"You are (Claude)","icon":"builtin:anthropic"}`)

	t.Run("sends POST with body", func(t *testing.T) {
		srv, ch := newRecordingServer(t, http.StatusOK, respBody)
		got := runCLI(t, "--url", srv.URL, "settings", "agent-identify-test", "--data", string(body))
		if got.code != 0 {
			t.Fatalf("code = %d, 期望 0 (stdout=%q stderr=%q)", got.code, got.stdout, got.stderr)
		}
		if got.stdout != string(respBody) {
			t.Fatalf("stdout = %q, 期望原样 %q", got.stdout, respBody)
		}
		rec := recvRecorded(t, ch)
		if rec.method != http.MethodPost {
			t.Errorf("method = %q, 期望 %q", rec.method, http.MethodPost)
		}
		if rec.path != "/admin/settings/agent-identify-test" {
			t.Errorf("path = %q, 期望 /admin/settings/agent-identify-test", rec.path)
		}
		if !bytes.Equal(rec.body, body) {
			t.Errorf("body = %q, 期望 %q", rec.body, body)
		}
		if rec.contentType != "application/json" {
			t.Errorf("Content-Type = %q, 期望 application/json", rec.contentType)
		}
		if rec.auth != adminAuth {
			t.Errorf("Authorization = %q, 期望管理面令牌 %q", rec.auth, adminAuth)
		}
	})

	t.Run("sends empty JSON object body", func(t *testing.T) {
		srv, ch := newRecordingServer(t, http.StatusOK, respBody)
		got := runCLI(t, "--url", srv.URL, "settings", "agent-identify-test", "--data", "{}")
		if got.code != 0 {
			t.Fatalf("code = %d, 期望 0 (stderr=%q)", got.code, got.stderr)
		}
		rec := recvRecorded(t, ch)
		if rec.method != http.MethodPost || rec.path != "/admin/settings/agent-identify-test" {
			t.Errorf("请求 = %s %s, 期望 POST /admin/settings/agent-identify-test", rec.method, rec.path)
		}
		if string(rec.body) != "{}" {
			t.Errorf("body = %q, 期望 {}", string(rec.body))
		}
	})

	t.Run("rejects extra positional arg", func(t *testing.T) {
		srv, hits := newMockServer(t)
		got := runCLI(t, "--url", srv.URL, "settings", "agent-identify-test", "--data", "{}", "stray")
		if got.code != 2 {
			t.Fatalf("多余位置参数退出码 = %d, 期望 2", got.code)
		}
		if *hits != 0 {
			t.Fatalf("本地参数错误不应发出请求，实际命中 %d 次", *hits)
		}
	})
}

// TestAgentIdentifyCLISelfAgentIcons 覆盖 self agent-icons：
// GET /api/user/agent-icons，不带请求体与 query 参数，走用户面令牌；多余参数退出 2 不发请求。
func TestAgentIdentifyCLISelfAgentIcons(t *testing.T) {
	respBody := []byte(`{"profiles":[{"name":"codex","icon":"builtin:openai"}]}`)

	t.Run("sends GET on user plane", func(t *testing.T) {
		srv, ch := newRecordingServer(t, http.StatusOK, respBody)
		got := runCLI(t, "--url", srv.URL, "self", "agent-icons")
		if got.code != 0 {
			t.Fatalf("code = %d, 期望 0 (stdout=%q stderr=%q)", got.code, got.stdout, got.stderr)
		}
		if got.stdout != string(respBody) {
			t.Fatalf("stdout = %q, 期望原样 %q", got.stdout, respBody)
		}
		rec := recvRecorded(t, ch)
		if rec.method != http.MethodGet {
			t.Errorf("method = %q, 期望 %q", rec.method, http.MethodGet)
		}
		if rec.path != "/api/user/agent-icons" {
			t.Errorf("path = %q, 期望 /api/user/agent-icons", rec.path)
		}
		if len(rec.body) != 0 {
			t.Errorf("GET 不应带请求体，实际 %q", string(rec.body))
		}
		if rec.auth != userAuth {
			t.Errorf("Authorization = %q, 期望用户面令牌 %q", rec.auth, userAuth)
		}
	})

	t.Run("rejects extra positional arg", func(t *testing.T) {
		srv, hits := newMockServer(t)
		got := runCLI(t, "--url", srv.URL, "self", "agent-icons", "stray")
		if got.code != 2 {
			t.Fatalf("多余位置参数退出码 = %d, 期望 2", got.code)
		}
		if *hits != 0 {
			t.Fatalf("本地参数错误不应发出请求，实际命中 %d 次", *hits)
		}
	})

	t.Run("rejects undeclared project-id flag", func(t *testing.T) {
		srv, hits := newMockServer(t)
		got := runCLI(t, "--url", srv.URL, "self", "agent-icons", "--project-id", "5")
		if got.code != 2 {
			t.Fatalf("未声明的 --project-id 退出码 = %d, 期望 2", got.code)
		}
		if *hits != 0 {
			t.Fatalf("未声明 flag 不应发出请求，实际命中 %d 次", *hits)
		}
	})
}
