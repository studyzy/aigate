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

package proxy_test

// 本文件钉住 /v1/models 的数据面模型授权：返回列表 = 密钥可见模型 ∩ Key 所在分组的有效白名单。

import (
	"net/http"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// TestModelsScope_FiltersByAllowedModels 覆盖受限分组下 /v1/models 只返回允许的模型，
// 且通配绑定（service_model_id=0）同样被白名单收窄。
func TestModelsScope_FiltersByAllowedModels(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	a := mustCreateServiceModel(t, e.store, "scope-a")
	b := mustCreateServiceModel(t, e.store, "scope-b")
	group := &model.Group{Name: "scope-group", AllowedModelIDs: model.ModelIDList{a.ID}}
	if err := e.store.CreateGroup(ctx(), group); err != nil {
		t.Fatalf("create group: %v", err)
	}

	idSet := func(entries []map[string]any) map[string]bool {
		out := make(map[string]bool, len(entries))
		for _, entry := range entries {
			id, _ := entry["id"].(string)
			out[id] = true
		}
		return out
	}

	t.Run("bound key filtered by group scope", func(t *testing.T) {
		key, token := mustCreateKeyWithGroup(t, e.store, e.user.ID, group.ID, 0)
		mustBindServiceModels(t, e.store, key.ID, a.ID, b.ID)
		ids := idSet(listModelEntries(t, e, token))
		if !ids["scope-a"] || ids["scope-b"] || len(ids) != 1 {
			t.Fatalf("ids = %v, want only scope-a", ids)
		}
	})

	t.Run("wildcard key filtered by group scope", func(t *testing.T) {
		key, token := mustCreateKeyWithGroup(t, e.store, e.user.ID, group.ID, 0)
		mustBindServiceModels(t, e.store, key.ID, 0)
		ids := idSet(listModelEntries(t, e, token))
		if !ids["scope-a"] || ids["scope-b"] || len(ids) != 1 {
			t.Fatalf("ids = %v, want only scope-a", ids)
		}
	})
}

// TestModelsScope_WildcardFollowsOwnerFallback 钉住自助「所有模型」密钥的可见集合：
// 成员未配置 → 所在组未配置 → 继承 Parent 组；成员配置过则按成员白名单收窄。
func TestModelsScope_WildcardFollowsOwnerFallback(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	a := mustCreateServiceModel(t, e.store, "fallback-a")
	b := mustCreateServiceModel(t, e.store, "fallback-b")
	parent := &model.Group{Name: "fallback-parent", AllowedModelIDs: model.ModelIDList{a.ID}}
	if err := e.store.CreateGroup(ctx(), parent); err != nil {
		t.Fatalf("create parent group: %v", err)
	}
	child := &model.Group{Name: "fallback-child", ParentGroupID: parent.ID}
	if err := e.store.CreateGroup(ctx(), child); err != nil {
		t.Fatalf("create child group: %v", err)
	}

	idSet := func(entries []map[string]any) map[string]bool {
		out := make(map[string]bool, len(entries))
		for _, entry := range entries {
			id, _ := entry["id"].(string)
			out[id] = true
		}
		return out
	}

	t.Run("inherits parent group when user and group unset", func(t *testing.T) {
		owner := mustCreateUser(t, e.store, "fallback-owner")
		key, token := mustCreateKeyWithGroup(t, e.store, owner.ID, child.ID, 0)
		mustBindServiceModels(t, e.store, key.ID, 0)
		ids := idSet(listModelEntries(t, e, token))
		if !ids["fallback-a"] || ids["fallback-b"] || len(ids) != 1 {
			t.Fatalf("ids = %v, want only fallback-a (parent group scope)", ids)
		}
	})

	t.Run("user allowlist narrows all models key", func(t *testing.T) {
		owner := mustCreateUser(t, e.store, "fallback-owner-user")
		if _, err := e.store.UpdateUser(ctx(), owner.ID, map[string]any{
			"allowed_model_ids": model.ModelIDList{b.ID},
		}); err != nil {
			t.Fatalf("set user allowed models: %v", err)
		}
		key, token := mustCreateKeyWithGroup(t, e.store, owner.ID, 0, 0)
		mustBindServiceModels(t, e.store, key.ID, 0)
		ids := idSet(listModelEntries(t, e, token))
		if !ids["fallback-b"] || ids["fallback-a"] || len(ids) != 1 {
			t.Fatalf("ids = %v, want only fallback-b (user scope)", ids)
		}
	})
}
