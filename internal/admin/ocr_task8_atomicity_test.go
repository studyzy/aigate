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

// 本文件用 SQLite 触发器把「第二步写操作」强制打成失败，验证创建/补写、绑定替换、
// 候选边同步与配额单位守卫都在同一事务内提交，失败时不留半成品数据。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/tencentcloud/aigate/internal/admin"
	"github.com/tencentcloud/aigate/internal/dto"
	"github.com/tencentcloud/aigate/internal/model"
)

// task8ExecSQL 在测试库上执行 DDL / 触发器的原生 SQL（只用于构造失败场景）。
func task8ExecSQL(t *testing.T, store *model.Store, stmt string) {
	t.Helper()
	if err := store.UnscopedDB().Exec(stmt).Error; err != nil {
		t.Fatalf("exec %q: %v", stmt, err)
	}
}

// task8Strategies 让 keyword 策略派生候选边、decision 不派生，供回滚与 dry-run 用例复用。
type task8Strategies struct{}

func (task8Strategies) List() []dto.RouterStrategy {
	return []dto.RouterStrategy{{Name: "decision"}, {Name: "keyword"}}
}

func (task8Strategies) ValidateConfig(_ context.Context, strategy, raw string) (json.RawMessage, error) {
	if strategy != "decision" && strategy != "keyword" {
		return nil, errors.New("unknown routing strategy: " + strategy)
	}
	if raw == "" {
		raw = "{}"
	}
	if !json.Valid([]byte(raw)) {
		return nil, errors.New("invalid json config")
	}
	return json.RawMessage(raw), nil
}

func (task8Strategies) DeriveTargets(_ context.Context, strategy, raw string) ([]uint, bool, error) {
	if strategy != "keyword" {
		return nil, false, nil
	}
	var cfg struct {
		Targets []uint `json:"targets"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, true, err
	}
	return cfg.Targets, true, nil
}

func withTask8Strategies(t *testing.T) {
	t.Helper()
	admin.SetServiceModelStrategies(task8Strategies{})
	t.Cleanup(func() { admin.SetServiceModelStrategies(nil) })
}

// task8AuditCount 统计指定资源与动作的审计行数。
func task8AuditCount(t *testing.T, store *model.Store, resourceType, action string) int64 {
	t.Helper()
	_, total, err := store.ListAdminAuditLogs(context.Background(), model.AdminAuditLogFilter{
		ResourceType: resourceType, Action: action,
	})
	if err != nil {
		t.Fatalf("ListAdminAuditLogs: %v", err)
	}
	return total
}

// [8.2] 凭据创建：enabled=false 的补写失败时整条回滚，且不落创建审计。
func TestTask8_CredentialCreateIsAtomic(t *testing.T) {
	t.Parallel()

	srv, store, token := newAdminServer(t)
	task8ExecSQL(t, store, `CREATE TRIGGER t8_block_cred_update BEFORE UPDATE ON credentials
BEGIN SELECT RAISE(ABORT, 'forced credential update failure'); END`)

	status, raw := doRequest(t, srv, http.MethodPost, "/admin/credentials", token, map[string]any{
		"name": "atomic-cred", "enabled": false,
		"secrets": []map[string]any{headerSecret("Authorization", "sk-plain")},
	})
	assertStatus(t, status, http.StatusInternalServerError, raw)
	creds, err := store.ListCredentials(context.Background())
	if err != nil {
		t.Fatalf("ListCredentials: %v", err)
	}
	if len(creds) != 0 {
		t.Fatalf("credentials = %+v, want no persisted row after rollback", creds)
	}
	if n := task8AuditCount(t, store, "credential", "create"); n != 0 {
		t.Errorf("create audit records = %d, want 0", n)
	}

	// 触发器移除后同一请求成功，且只有一条创建审计（enabled=false 生效）。
	task8ExecSQL(t, store, `DROP TRIGGER t8_block_cred_update`)
	status, raw = doRequest(t, srv, http.MethodPost, "/admin/credentials", token, map[string]any{
		"name": "atomic-cred", "enabled": false,
		"secrets": []map[string]any{headerSecret("Authorization", "sk-plain")},
	})
	assertStatus(t, status, http.StatusCreated, raw)
	if got := mustDecode[credentialResp](t, raw).Enabled; got {
		t.Error("enabled=false was not honored")
	}
	if n := task8AuditCount(t, store, "credential", "create"); n != 1 {
		t.Errorf("create audit records = %d, want exactly 1", n)
	}
}

// [8.6] 导入凭据：创建 + enabled 补写同事务。
func TestTask8_ImportCredentialCreateIsAtomic(t *testing.T) {
	t.Parallel()

	srv, store, token := newAdminServer(t)
	task8ExecSQL(t, store, `CREATE TRIGGER t8_block_imp_cred BEFORE UPDATE ON credentials
BEGIN SELECT RAISE(ABORT, 'forced credential update failure'); END`)

	resp, _ := runImport(t, srv, token, map[string]any{
		"credentials": []map[string]any{{
			"name": "imp-cred", "enabled": false,
			"secrets": []map[string]any{headerSecret("Authorization", "sk-plain")},
		}},
	})
	if d := findDetail(t, resp, "credential", "imp-cred"); d.Action != "error" || d.Message == "" {
		t.Fatalf("credential detail = %+v, want error", d)
	}
	creds, err := store.ListCredentials(context.Background())
	if err != nil {
		t.Fatalf("ListCredentials: %v", err)
	}
	if len(creds) != 0 {
		t.Fatalf("credentials = %+v, want no persisted row after rollback", creds)
	}
}

// [8.6] 导入上游模型：零值补写失败时整条回滚。
func TestTask8_ImportProviderModelCreateIsAtomic(t *testing.T) {
	t.Parallel()

	srv, store, token := newAdminServer(t)
	task8ExecSQL(t, store, `CREATE TRIGGER t8_block_model_update BEFORE UPDATE ON ai_model
BEGIN SELECT RAISE(ABORT, 'forced ai_model update failure'); END`)

	resp, _ := runImport(t, srv, token, map[string]any{
		"provider_models": []map[string]any{{ // renamed:asserts-absence
			"provider": "acme", "model_id": "m-zero",
			"url": "http://upstream.example/v1", "protocol_types": []string{"openai-completions"},
			"enabled": false, "quota_day": 0,
		}},
	})
	if d := findDetail(t, resp, "provider_model", "acme/m-zero"); d.Action != "error" || d.Message == "" {
		t.Fatalf("provider model detail = %+v, want error", d)
	}
	rows, err := store.ListProviderModels(context.Background())
	if err != nil {
		t.Fatalf("ListProviderModels: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("provider models = %+v, want no persisted row after rollback", rows)
	}
}

// [8.6] 导入下游模型：创建 + 派生候选边同步同事务。
func TestTask8_ImportServiceModelCreateIsAtomic(t *testing.T) {
	withTask8Strategies(t)
	srv, store, token := newAdminServer(t)
	upstream := createModel(t, srv, token, "up-derived", model.ModelTypeOpenAI)
	task8ExecSQL(t, store, `CREATE TRIGGER t8_block_target_insert BEFORE INSERT ON ai_model_targets
BEGIN SELECT RAISE(ABORT, 'forced target insert failure'); END`)

	resp, _ := runImport(t, srv, token, map[string]any{
		"service_models": []map[string]any{{ // renamed:asserts-absence
			"name": "derived-import", "routing_strategy": "keyword",
			"routing_strategy_args": `{"targets":[` + itoa(upstream) + `]}`,
		}},
	})
	if d := findDetail(t, resp, "service_model", "derived-import"); d.Action != "error" || d.Message == "" {
		t.Fatalf("service model detail = %+v, want error", d)
	}
	down, err := store.ListServiceModels(context.Background())
	if err != nil {
		t.Fatalf("ListServiceModels: %v", err)
	}
	for i := range down {
		if down[i].Name == "derived-import" {
			t.Fatalf("derived-import persisted despite sync failure: %+v", down[i])
		}
	}
}

// [8.7] dry-run 自动路由实例规划必须考虑库内别名与 payload 已计划别名。
func TestTask8_ImportDryRunAutoServiceModelAliasConflict(t *testing.T) {
	withTask8Strategies(t)
	payload := func(dryRun bool) map[string]any {
		return map[string]any{
			"dry_run": dryRun,
			"provider_models": []map[string]any{{ // renamed:asserts-absence
				"provider": "acme", "model_id": "m-alias",
				"url": "http://upstream.example/v1", "protocol_types": []string{"openai-completions"},
			}},
			"service_models": []map[string]any{{ // renamed:asserts-absence
				"name": "explicit-svc", "aliases": []string{"acme/m-alias"},
				"routing_strategy": "decision", "routing_strategy_args": "{}",
			}},
		}
	}

	t.Run("planned alias", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		dry, _ := runImport(t, srv, token, payload(true))
		if d := findSkippedDetail(dry, "service_model", "acme/m-alias"); d == nil || d.Message == "" {
			t.Fatalf("dry run details = %+v, want skipped auto service model", dry.Details)
		}
		for _, d := range dry.Details {
			if d.Kind == "target" && d.Ref == "acme/m-alias→acme/m-alias" && d.Action == "created" {
				t.Errorf("dry run must not plan an auto target for a skipped auto service model")
			}
		}
		real, _ := runImport(t, srv, token, payload(false))
		if resp := findSkippedDetail(real, "service_model", "acme/m-alias"); resp == nil || resp.Message == "" {
			t.Fatalf("real import details = %+v, want skipped auto service model (consistent with dry run)", real.Details)
		}
	})

	t.Run("stored alias", func(t *testing.T) {
		srv, _, token := newAdminServer(t)
		status, raw := doRequest(t, srv, http.MethodPost, "/admin/service-models", token, map[string]any{
			"name": "stored-with-alias", "aliases": []string{"acme/m-alias"},
			"routing_strategy": "decision", "routing_strategy_args": "{}",
		})
		assertStatus(t, status, http.StatusCreated, raw)
		dry, _ := runImport(t, srv, token, map[string]any{
			"dry_run": true,
			"provider_models": []map[string]any{{ // renamed:asserts-absence
				"provider": "acme", "model_id": "m-alias",
				"url": "http://upstream.example/v1", "protocol_types": []string{"openai-completions"},
			}},
		})
		if d := findSkippedDetail(dry, "service_model", "acme/m-alias"); d == nil || d.Message == "" {
			t.Fatalf("dry run details = %+v, want skipped auto service model", dry.Details)
		}
	})
}

// [8.8] 密钥更新：绑定替换先成功、标量更新失败时整体回滚且不留审计。
func TestTask8_KeyUpdateIsAtomic(t *testing.T) {
	t.Parallel()

	srv, store, token := newAdminServer(t)
	owner := seedOwner(t, store)
	upA := createModel(t, srv, token, "up-a", model.ModelTypeOpenAI)
	upB := createModel(t, srv, token, "up-b", model.ModelTypeOpenAI)
	svcA := createServiceModel(t, srv, token, "down-a", upA)
	svcB := createServiceModel(t, srv, token, "down-b", upB)
	created := createKey(t, srv, token, owner, []map[string]any{{"service_model_id": svcA.ID}})
	path := "/admin/keys/" + itoa(created.ID)

	task8ExecSQL(t, store, `CREATE TRIGGER t8_block_key_update BEFORE UPDATE ON api_keys
BEGIN SELECT RAISE(ABORT, 'forced api key update failure'); END`)
	status, raw := doRequest(t, srv, http.MethodPut, path, token, map[string]any{
		"name": "must-not-persist",
		"bindings": []map[string]any{
			{"service_model_id": svcA.ID}, {"service_model_id": svcB.ID},
		},
	})
	assertStatus(t, status, http.StatusInternalServerError, raw)

	bindings, err := store.ListKeyServiceModels(context.Background(), created.ID, false)
	if err != nil {
		t.Fatalf("ListKeyServiceModels: %v", err)
	}
	if len(bindings) != 1 || bindings[0].ID != svcA.ID {
		t.Fatalf("bindings = %+v, want unchanged single binding", bindings)
	}
	key, err := store.GetAPIKeyByID(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID: %v", err)
	}
	if key.Name == "must-not-persist" {
		t.Fatal("scalar update persisted despite rollback")
	}
	if n := task8AuditCount(t, store, "api_key", "update"); n != 0 {
		t.Errorf("api key update audit records = %d, want 0", n)
	}
}

// [8.11] 服务模型端点：创建/更新与派生候选边同步同事务，失败时不留未审计的已落库变更。
func TestTask8_ServiceModelEndpointsAreAtomic(t *testing.T) {
	withTask8Strategies(t)
	srv, store, token := newAdminServer(t)
	upstream := createModel(t, srv, token, "up-atomic", model.ModelTypeOpenAI)
	derivedArgs := `{"targets":[` + itoa(upstream) + `]}`

	t.Run("create", func(t *testing.T) {
		task8ExecSQL(t, store, `CREATE TRIGGER t8_block_svc_target BEFORE INSERT ON ai_model_targets
BEGIN SELECT RAISE(ABORT, 'forced target insert failure'); END`)
		status, raw := doRequest(t, srv, http.MethodPost, "/admin/service-models", token, map[string]any{
			"name": "atomic-create", "routing_strategy": "keyword", "routing_strategy_args": derivedArgs,
		})
		assertStatus(t, status, http.StatusInternalServerError, raw)
		down, err := store.ListServiceModels(context.Background())
		if err != nil {
			t.Fatalf("ListServiceModels: %v", err)
		}
		for i := range down {
			if down[i].Name == "atomic-create" {
				t.Fatalf("atomic-create persisted despite sync failure: %+v", down[i])
			}
		}
		if n := task8AuditCount(t, store, "service_model", "create"); n != 0 {
			t.Errorf("service model create audit records = %d, want 0", n)
		}
		task8ExecSQL(t, store, `DROP TRIGGER t8_block_svc_target`)
	})

	// 先建一条非派生策略的下游行，再触发派生同步失败来测更新回滚。
	status, raw := doRequest(t, srv, http.MethodPost, "/admin/service-models", token, map[string]any{
		"name": "atomic-update", "routing_strategy": "decision", "routing_strategy_args": "{}",
	})
	assertStatus(t, status, http.StatusCreated, raw)
	svc := mustDecode[serviceModelResp](t, raw)
	if n := task8AuditCount(t, store, "service_model", "create"); n != 1 {
		t.Errorf("service model create audit records = %d, want 1", n)
	}

	t.Run("update", func(t *testing.T) {
		task8ExecSQL(t, store, `CREATE TRIGGER t8_block_svc_target2 BEFORE INSERT ON ai_model_targets
BEGIN SELECT RAISE(ABORT, 'forced target insert failure'); END`)
		status, raw := doRequest(t, srv, http.MethodPut, "/admin/service-models/"+itoa(svc.ID), token,
			map[string]any{
				"description": "changed", "routing_strategy": "keyword",
				"routing_strategy_args": derivedArgs,
			})
		assertStatus(t, status, http.StatusInternalServerError, raw)
		stored, err := store.GetServiceModel(context.Background(), svc.ID)
		if err != nil {
			t.Fatalf("GetServiceModel: %v", err)
		}
		if stored.RoutingStrategy != "decision" || stored.Description != "" {
			t.Errorf("stored row = %+v, want unchanged decision strategy", stored)
		}
		targets, err := store.ListAIModelTargets(context.Background(), svc.ID)
		if err != nil {
			t.Fatalf("ListAIModelTargets: %v", err)
		}
		if len(targets) != 0 {
			t.Errorf("targets = %+v, want none after rollback", targets)
		}
		if n := task8AuditCount(t, store, "service_model", "update"); n != 0 {
			t.Errorf("service model update audit records = %d, want 0", n)
		}
	})
}

// [8.12] 配额单位切换：写入后复查作用域，出现并发规则写时回滚整笔更新。
func TestTask8_SettingsQuotaUnitGuardRevalidatesInTransaction(t *testing.T) {
	t.Parallel()

	srv, store, token := newAdminServer(t)
	task8ExecSQL(t, store, `CREATE TRIGGER t8_rule_write_during_switch AFTER UPDATE OF quota_unit ON settings
BEGIN
  INSERT INTO user_groups (name, token_quota_rules, global_token_quota_rules, created_at, updated_at, deleted_at)
  VALUES ('race-group', '[{"mode":"day","limit":10}]', '', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, '1970-01-01 00:00:00');
END`)

	status, raw := doRequest(t, srv, http.MethodPut, "/admin/settings", token, map[string]any{
		"quota_unit": "cost",
	})
	assertStatus(t, status, http.StatusBadRequest, raw)
	const want = "quota_unit cannot be changed while quota rules exist in user_groups.token_quota_rules"
	if msg := decodeError(t, raw).Error.Message; msg != want {
		t.Errorf("error = %q, want %q", msg, want)
	}
	st, err := store.GetSettings(context.Background())
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if st.QuotaUnit != "token" && st.QuotaUnit != "" {
		t.Errorf("quota_unit = %q after rollback, want token (legacy empty)", st.QuotaUnit)
	}
	groups, err := store.ListGroups(context.Background())
	if err != nil {
		t.Fatalf("ListGroups: %v", err)
	}
	if len(groups) != 0 {
		t.Errorf("groups = %+v, want none after rollback", groups)
	}
}
