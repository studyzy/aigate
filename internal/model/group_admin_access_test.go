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

package model_test

import (
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

// assertCanAccess 断言部门管理员对目标分组的可见性判定。
func assertCanAccess(t *testing.T, store *model.Store, actor *model.User, groupID uint, want bool) {
	t.Helper()
	got, err := store.GroupAdminCanAccess(testCtx(), actor, groupID)
	if err != nil {
		t.Fatalf("GroupAdminCanAccess(%d): %v", groupID, err)
	}
	if got != want {
		t.Errorf("GroupAdminCanAccess(%d) = %v, want %v", groupID, got, want)
	}
}

// TestGroupAdminCanAccess 覆盖「向上祖先链」作用域判定：绑定组及所有后代组可见，
// 绑定组的祖先、旁支、未知/已删除分组与无绑定/非法 actor 一律不可见。
func TestGroupAdminCanAccess(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := testCtx()
	root := mustCreateGroup(t, store, &model.Group{Name: "root"})
	child := mustCreateGroup(t, store, &model.Group{Name: "child", ParentGroupID: root.ID})
	grandchild := mustCreateGroup(t, store, &model.Group{Name: "grandchild", ParentGroupID: child.ID})
	outside := mustCreateGroup(t, store, &model.Group{Name: "outside"})
	deleted := mustCreateGroup(t, store, &model.Group{Name: "deleted", ParentGroupID: root.ID})
	if err := store.DeleteGroup(ctx, deleted.ID); err != nil {
		t.Fatalf("DeleteGroup(deleted): %v", err)
	}

	actor := mustCreateUserWithRole(t, store, "dept-admin", model.RoleGroupAdmin)
	plain := mustCreateUserWithRole(t, store, "plain", model.RoleUser)

	assertCanAccess(t, store, nil, child.ID, false)
	assertCanAccess(t, store, plain, child.ID, false)
	assertCanAccess(t, store, actor, 0, false)
	// 尚未绑定任何分组。
	assertCanAccess(t, store, actor, child.ID, false)

	// 绑定到 root：root→child→grandchild 全链可见。
	if err := store.ReplaceGroupAdmins(ctx, root.ID, []uint{actor.ID}); err != nil {
		t.Fatalf("ReplaceGroupAdmins(root): %v", err)
	}
	for _, id := range []uint{root.ID, child.ID, grandchild.ID} {
		assertCanAccess(t, store, actor, id, true)
	}
	assertCanAccess(t, store, actor, outside.ID, false)
	assertCanAccess(t, store, actor, deleted.ID, false)
	assertCanAccess(t, store, actor, 999999, false)

	// 绑定到 child：仅 child 及其后代可见，root 是祖先、不可见。
	if err := store.ReplaceGroupAdmins(ctx, child.ID, []uint{actor.ID}); err != nil {
		t.Fatalf("ReplaceGroupAdmins(child): %v", err)
	}
	if err := store.ReplaceGroupAdmins(ctx, root.ID, nil); err != nil {
		t.Fatalf("ReplaceGroupAdmins(root, nil): %v", err)
	}
	assertCanAccess(t, store, actor, root.ID, false)
	assertCanAccess(t, store, actor, child.ID, true)
	assertCanAccess(t, store, actor, grandchild.ID, true)

	// 已软删除分组即使残留绑定也不授予作用域（ChainFromRoot 返回 nil）。
	if err := store.ReplaceGroupAdmins(ctx, deleted.ID, []uint{actor.ID}); err != nil {
		t.Fatalf("ReplaceGroupAdmins(deleted): %v", err)
	}
	if err := store.ReplaceGroupAdmins(ctx, child.ID, nil); err != nil {
		t.Fatalf("ReplaceGroupAdmins(child, nil): %v", err)
	}
	assertCanAccess(t, store, actor, deleted.ID, false)
	assertCanAccess(t, store, actor, grandchild.ID, false)
}
