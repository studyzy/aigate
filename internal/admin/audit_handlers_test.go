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
	"net/http"
	"strings"
	"testing"

	"aigate/internal/model"
)

// loadAuditRows 按条件读取存储层审计行（倒序）。
func loadAuditRows(t *testing.T, store *model.Store, f model.AdminAuditLogFilter) []model.AdminAuditLog {
	t.Helper()
	rows, _, err := store.ListAdminAuditLogs(context.Background(), f)
	if err != nil {
		t.Fatalf("list audit logs: %v", err)
	}
	return rows
}

// decodeAuditChanges 解析审计行的 changes JSON。
func decodeAuditChanges(t *testing.T, row model.AdminAuditLog) []map[string]any {
	t.Helper()
	var changes []map[string]any
	if err := json.Unmarshal([]byte(row.ChangesJSON), &changes); err != nil {
		t.Fatalf("decode changes json: %v, raw: %s", err, row.ChangesJSON)
	}
	return changes
}

// TestAuditUserRoleChange 断言改角色写入审计行：操作者、资源标识与 role 的 before/after。
func TestAuditUserRoleChange(t *testing.T) {
	srv, store, adminToken := newAdminServer(t)
	uid, _ := seedUser(t, store, "alice", model.RoleUser, true)

	status, body := doRequest(t, srv, http.MethodPut, "/admin/users/"+itoa(uid), adminToken, map[string]any{
		"role": model.RoleAdmin,
	})
	assertStatus(t, status, http.StatusOK, body)

	rows := loadAuditRows(t, store, model.AdminAuditLogFilter{
		Action:       "update",
		ResourceType: "user",
		ResourceID:   uid,
	})
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.ActorUsername != "root" {
		t.Errorf("actor_username = %q, want root", row.ActorUsername)
	}
	if row.Action != "update" || row.ResourceType != "user" {
		t.Errorf("action/resource_type = %q/%q", row.Action, row.ResourceType)
	}
	if row.ResourceID != uid {
		t.Errorf("resource_id = %d, want %d", row.ResourceID, uid)
	}
	if row.ResourceName != "alice" {
		t.Errorf("resource_name = %q, want alice", row.ResourceName)
	}
	if row.Method != http.MethodPut || row.Path != "/admin/users/"+itoa(uid) || row.StatusCode != http.StatusOK {
		t.Errorf("request meta = %s %s %d", row.Method, row.Path, row.StatusCode)
	}

	changes := decodeAuditChanges(t, row)
	if len(changes) != 1 {
		t.Fatalf("changes = %+v, want 1 role change", changes)
	}
	change := changes[0]
	if change["field"] != "role" || change["before"] != model.RoleUser || change["after"] != model.RoleAdmin {
		t.Errorf("role change = %+v, want before=user after=admin", change)
	}
}

// TestAuditCredentialSecretMasked 断言创建凭据的审计行不含明文密钥且以 *** 掩码。
func TestAuditCredentialSecretMasked(t *testing.T) {
	srv, store, adminToken := newAdminServer(t)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/credentials", adminToken, map[string]any{
		"name": "cred-a",
		"secrets": []map[string]any{
			{"key": "Authorization", "value": "Bearer top-secret"},
		},
	})
	assertStatus(t, status, http.StatusCreated, body)
	created := mustDecode[struct {
		ID   uint   `json:"id"`
		Name string `json:"name"`
	}](t, body)
	if created.ID == 0 || created.Name != "cred-a" {
		t.Fatalf("create response = %+v", created)
	}

	rows := loadAuditRows(t, store, model.AdminAuditLogFilter{
		Action:       "create",
		ResourceType: "credential",
		ResourceID:   created.ID,
	})
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.ResourceName != "cred-a" {
		t.Errorf("resource_name = %q, want cred-a", row.ResourceName)
	}
	if strings.Contains(row.ChangesJSON, "top-secret") {
		t.Errorf("audit changes leaked plaintext secret: %s", row.ChangesJSON)
	}
	if !strings.Contains(row.ChangesJSON, `"***"`) {
		t.Errorf("audit changes should mask secret with ***: %s", row.ChangesJSON)
	}
}

// TestAuditKeyRotateNoToken 断言创建与轮换密钥的审计行均不出现明文 token，且轮换 changes 为空。
func TestAuditKeyRotateNoToken(t *testing.T) {
	srv, store, adminToken := newAdminServer(t)
	ownerID := seedOwner(t, store)

	status, body := doRequest(t, srv, http.MethodPost, "/admin/keys", adminToken, map[string]any{
		"name":    "prod-key",
		"user_id": ownerID,
	})
	assertStatus(t, status, http.StatusCreated, body)
	created := mustDecode[keyResp](t, body)
	if created.ID == 0 || created.Token == "" {
		t.Fatalf("create response missing id/token: %+v", created)
	}

	status, body = doRequest(t, srv, http.MethodPost, "/admin/keys/"+itoa(created.ID)+"/rotate", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	rotated := mustDecode[keyResp](t, body)
	if rotated.Token == "" || rotated.Token == created.Token {
		t.Fatalf("rotate response token invalid: created=%q rotated=%q", created.Token, rotated.Token)
	}

	rows := loadAuditRows(t, store, model.AdminAuditLogFilter{
		ResourceType: "api_key",
		ResourceID:   created.ID,
	})
	if len(rows) != 2 {
		t.Fatalf("audit rows = %d, want 2 (create + rotate)", len(rows))
	}
	byAction := make(map[string]model.AdminAuditLog, len(rows))
	for _, row := range rows {
		byAction[row.Action] = row
	}
	createRow, ok := byAction["create"]
	if !ok {
		t.Fatalf("missing create audit row: %+v", rows)
	}
	rotateRow, ok := byAction["rotate"]
	if !ok {
		t.Fatalf("missing rotate audit row: %+v", rows)
	}
	if createRow.ResourceName != "prod-key" || rotateRow.ResourceName != "prod-key" {
		t.Errorf("resource_name = %q/%q, want prod-key", createRow.ResourceName, rotateRow.ResourceName)
	}
	if strings.Contains(createRow.ChangesJSON, created.Token) {
		t.Errorf("create audit changes leaked token: %s", createRow.ChangesJSON)
	}
	if strings.Contains(rotateRow.ChangesJSON, created.Token) ||
		strings.Contains(rotateRow.ChangesJSON, rotated.Token) {
		t.Errorf("rotate audit changes leaked token: %s", rotateRow.ChangesJSON)
	}
	if rotateRow.ChangesJSON != "[]" {
		t.Errorf("rotate changes = %s, want []", rotateRow.ChangesJSON)
	}
	if len(decodeAuditChanges(t, createRow)) == 0 {
		t.Errorf("create audit changes should describe key fields: %s", createRow.ChangesJSON)
	}
}
