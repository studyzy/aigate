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

import "testing"

// TestE2E_AssistantSessionList 覆盖管理助手会话的创建与列表：列表路径会批量读取各会话最近事件
// （assistant_session_events 的窗口函数查询），断言之在 MySQL 反引号与 PostgreSQL 双引号两种
// 标识符引用下都能成功返回，防止原生 SQL 方言引用问题只在单一方言上暴露。
func TestE2E_AssistantSessionList(t *testing.T) {
	bin := requireEnv(t, envBinKey)
	dsn := requireEnv(t, envDSNKey)

	gw := startGateway(t, bin, dsn)
	cliBin := cliBinPath(t)

	title := uniqueServiceModelName("e2e-assistant-session")
	var created struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	adminCLI(t, cliBin, gw.baseURL, &created,
		"assistant", "sessions", "create", "--data", "@"+cliDataFile(t, "assistant-session.json", map[string]any{"title": title}))
	if created.ID == "" {
		t.Fatalf("assistant sessions create response is missing id: %+v", created)
	}
	if created.Title != title {
		t.Errorf("assistant sessions create title = %q, want %q", created.Title, title)
	}

	var list struct {
		Sessions []struct {
			ID                 string `json:"id"`
			Title              string `json:"title"`
			LastMessagePreview string `json:"last_message_preview"`
		} `json:"sessions"`
		Total int `json:"total"`
	}
	adminCLI(t, cliBin, gw.baseURL, &list, "assistant", "sessions", "list", "--page-size", "100")
	for _, session := range list.Sessions {
		if session.ID != created.ID {
			continue
		}
		if session.Title != title {
			t.Errorf("listed assistant session title = %q, want %q", session.Title, title)
		}
		return
	}
	t.Fatalf("GET /admin/assistant/sessions did not include the created session %q (total=%d)", created.ID, list.Total)
}
