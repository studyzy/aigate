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
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMCPSummaryQueryFlags 断言 `mcp summary --id <id> --start <s> --end <e>` 走
// GET /admin/mcp/servers/{id}/summary，并把 start/end 原样作为查询参数发出。
func TestMCPSummaryQueryFlags(t *testing.T) {
	srv, ch := newQueryRecordingServer(t, http.StatusOK, []byte(`{"ok":true}`), "")
	got := runCLI(t, "--url", srv.URL, "mcp", "summary", "--id", "7", "--start", "2026-12-01", "--end", "2026-12-07")
	if got.code != 0 {
		t.Fatalf("code = %d, stderr=%q", got.code, got.stderr)
	}
	rec := recvQueryRecorded(t, ch)
	if rec.method != http.MethodGet || rec.path != "/admin/mcp/servers/7/summary" ||
		rec.query.Get("start") != "2026-12-01" || rec.query.Get("end") != "2026-12-07" {
		t.Fatalf("request = %s %s?%s", rec.method, rec.path, rec.query.Encode())
	}
}

// TestMCPImportOpenAPI 断言 `mcp import-openapi --data <json|@file>` 走
// POST /admin/mcp/servers/import-openapi；--data 校验 JSON 后原样转发，
// 因此清单文件（等价 JSON）与字面量发出同一份请求体。
func TestMCPImportOpenAPI(t *testing.T) {
	body := `{"sources":[{"name":"aigate_console","spec_path":"https://example.com/openapi.yaml","base_url":"https://example.com","enabled":true}]}`
	manifest := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(manifest, []byte(body), 0o600); err != nil {
		t.Fatalf("写清单文件失败: %v", err)
	}
	runCommandCases(t, []commandCase{
		{
			name:       "JSON 字面量",
			args:       []string{"mcp", "import-openapi", "--data", body},
			wantMethod: http.MethodPost,
			wantPath:   "/admin/mcp/servers/import-openapi",
			wantBody:   []byte(body),
		},
		{
			name:       "等价 JSON 清单文件",
			args:       []string{"mcp", "import-openapi", "--data", "@" + manifest},
			wantMethod: http.MethodPost,
			wantPath:   "/admin/mcp/servers/import-openapi",
			wantBody:   []byte(body),
		},
	})
}

// TestMCPImportOpenAPIFromStdin 断言 `mcp import-openapi --data -` 从标准输入读清单，
// 原样发往 POST /admin/mcp/servers/import-openapi（stdin 不能经 runCommandCases 注入）。
func TestMCPImportOpenAPIFromStdin(t *testing.T) {
	body := `{"sources": [{"name": "from_stdin", "spec_path": "https://example.com/stdin.yaml"}]}`
	respBody := []byte(`{"ok":true,"n":1}`)
	srv, ch := newRecordingServer(t, http.StatusOK, respBody)
	got := runCLIWithInput(t, strings.NewReader(body), defaultEnv(),
		"--url", srv.URL, "mcp", "import-openapi", "--data", "-")
	if got.code != 0 {
		t.Fatalf("code = %d, 期望 0 (stdout=%q stderr=%q)", got.code, got.stdout, got.stderr)
	}
	if got.stdout != string(respBody) {
		t.Fatalf("stdout = %q, 期望原样 %q", got.stdout, respBody)
	}
	if got.stderr != "" {
		t.Fatalf("2xx stderr 应为空，实际 %q", got.stderr)
	}
	rec := recvRecorded(t, ch)
	if rec.method != http.MethodPost {
		t.Errorf("method = %q, 期望 %q", rec.method, http.MethodPost)
	}
	if rec.path != "/admin/mcp/servers/import-openapi" {
		t.Errorf("path = %q, 期望 %q", rec.path, "/admin/mcp/servers/import-openapi")
	}
	if string(rec.body) != body {
		t.Errorf("body = %q, 期望 %q", rec.body, body)
	}
	if rec.contentType != "application/json" {
		t.Errorf("Content-Type = %q, 期望 %q", rec.contentType, "application/json")
	}
	if rec.auth != adminAuth {
		t.Errorf("Authorization = %q, 期望管理面令牌 %q", rec.auth, adminAuth)
	}
}

// TestMCPImportOpenAPIRejectsInvalidData 断言非法 JSON 清单在本地被拒绝（退出码 2），
// 不会向导入端点发出请求。
func TestMCPImportOpenAPIRejectsInvalidData(t *testing.T) {
	srv, hits := newMockServer(t)
	got := runCLI(t, "--url", srv.URL, "mcp", "import-openapi", "--data", `{"sources":[`)
	if got.code != 2 {
		t.Fatalf("code = %d, 期望 2 (stdout=%q stderr=%q)", got.code, got.stdout, got.stderr)
	}
	if !strings.Contains(got.stderr, "invalid --data") {
		t.Fatalf("stderr = %q, 期望含英文诊断 %q", got.stderr, "invalid --data")
	}
	if got.stdout != "" {
		t.Fatalf("本地错误不应写 stdout，实际 %q", got.stdout)
	}
	if *hits != 0 {
		t.Fatalf("非法 --data 不应发出请求，实际命中 %d 次", *hits)
	}
}
