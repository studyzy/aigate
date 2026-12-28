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
