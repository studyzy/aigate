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
	"time"

	"aigate/internal/model"
)

// TestAdminAuditLogCreateAndList 覆盖管理操作审计行的写入与查询：
// 零值 CreatedAt 回填、按时间倒序、各筛选条件、分页 total 与条数、空结果非 nil。
func TestAdminAuditLogCreateAndList(t *testing.T) {
	store := newTestStore(t)
	ctx := testCtx()
	now := time.Now().UTC().Truncate(time.Millisecond)

	seed := []model.AdminAuditLog{
		{
			ActorID: 1, ActorUsername: "root", Action: "create", ResourceType: "user", ResourceID: 10,
			ResourceName: "alice", ChangesJSON: "[]", Method: "POST", Path: "/admin/users",
			StatusCode: 201, ClientIP: "127.0.0.1", CreatedAt: now.Add(-3 * time.Hour),
		},
		{
			ActorID: 2, ActorUsername: "bob", Action: "update", ResourceType: "user", ResourceID: 20,
			ResourceName: "carol", ChangesJSON: "[]", Method: "PUT", Path: "/admin/users/20",
			StatusCode: 200, ClientIP: "10.0.0.1", CreatedAt: now.Add(-2 * time.Hour),
		},
		{
			ActorID: 1, ActorUsername: "root", Action: "update", ResourceType: "api_key", ResourceID: 10,
			ResourceName: "k1", ChangesJSON: "[]", Method: "PUT", Path: "/admin/keys/10",
			StatusCode: 200, ClientIP: "127.0.0.1", CreatedAt: now.Add(-1 * time.Hour),
		},
	}
	for i := range seed {
		if err := store.CreateAdminAuditLog(ctx, &seed[i]); err != nil {
			t.Fatalf("create audit log %d: %v", i, err)
		}
		if seed[i].ID == 0 {
			t.Fatalf("create audit log %d: ID 未被回填", i)
		}
	}

	// 默认分页：按 created_at DESC, id DESC 排序。
	rows, total, err := store.ListAdminAuditLogs(ctx, model.AdminAuditLogFilter{})
	if err != nil {
		t.Fatalf("list audit logs: %v", err)
	}
	if total != 3 || len(rows) != 3 {
		t.Fatalf("默认分页 total/len = %d/%d, want 3/3", total, len(rows))
	}
	wantOrder := []uint{seed[2].ID, seed[1].ID, seed[0].ID}
	for i, id := range wantOrder {
		if rows[i].ID != id {
			t.Fatalf("默认排序第 %d 行 ID = %d, want %d", i, rows[i].ID, id)
		}
	}

	start := now.Add(-2 * time.Hour)
	end := now.Add(-1 * time.Hour)
	cases := []struct {
		name   string
		filter model.AdminAuditLogFilter
		want   int
	}{
		{"actor", model.AdminAuditLogFilter{ActorID: 1}, 2},
		{"action", model.AdminAuditLogFilter{Action: "update"}, 2},
		{"resource type", model.AdminAuditLogFilter{ResourceType: "user"}, 2},
		{"resource id", model.AdminAuditLogFilter{ResourceID: 10}, 2},
		{"start inclusive", model.AdminAuditLogFilter{Start: &start}, 2},
		{"end exclusive", model.AdminAuditLogFilter{End: &end}, 2},
		{"window", model.AdminAuditLogFilter{Start: &start, End: &end}, 1},
		{"combined", model.AdminAuditLogFilter{ActorID: 1, Action: "update", ResourceType: "api_key"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, gotTotal, err := store.ListAdminAuditLogs(ctx, tc.filter)
			if err != nil {
				t.Fatalf("list audit logs: %v", err)
			}
			if gotTotal != int64(tc.want) || len(got) != tc.want {
				t.Fatalf("total/len = %d/%d, want %d/%d", gotTotal, len(got), tc.want, tc.want)
			}
		})
	}

	// 显式分页：page=2&page_size=2 → 只剩最早一条，total 仍是 3。
	pageRows, pageTotal, err := store.ListAdminAuditLogs(ctx, model.AdminAuditLogFilter{Page: 2, PageSize: 2})
	if err != nil {
		t.Fatalf("list page 2: %v", err)
	}
	if pageTotal != 3 || len(pageRows) != 1 {
		t.Fatalf("page 2 total/len = %d/%d, want 3/1", pageTotal, len(pageRows))
	}
	if pageRows[0].ID != seed[0].ID {
		t.Fatalf("page 2 首行 ID = %d, want %d", pageRows[0].ID, seed[0].ID)
	}

	// 空结果：返回空切片而非 nil。
	emptyRows, emptyTotal, err := store.ListAdminAuditLogs(ctx, model.AdminAuditLogFilter{ActorID: 999})
	if err != nil {
		t.Fatalf("list empty: %v", err)
	}
	if emptyTotal != 0 || len(emptyRows) != 0 {
		t.Fatalf("空结果 total/len = %d/%d, want 0/0", emptyTotal, len(emptyRows))
	}
	if emptyRows == nil {
		t.Fatal("空结果返回 nil 切片，应为空切片")
	}

	// 零值 CreatedAt 在写入时回填为当前 UTC 时间。
	before := time.Now().UTC().Add(-time.Second)
	backfilled := model.AdminAuditLog{
		ActorID: 3, ActorUsername: "carol", Action: "delete", ResourceType: "webhook", ResourceID: 30,
		ResourceName: "hook", ChangesJSON: "[]", Method: "DELETE", Path: "/admin/webhooks/30",
		StatusCode: 200, ClientIP: "127.0.0.1",
	}
	if err := store.CreateAdminAuditLog(ctx, &backfilled); err != nil {
		t.Fatalf("create backfilled audit log: %v", err)
	}
	after := time.Now().UTC().Add(time.Second)
	if backfilled.CreatedAt.IsZero() {
		t.Fatal("零值 CreatedAt 未被回填")
	}
	if backfilled.CreatedAt.Before(before) || backfilled.CreatedAt.After(after) {
		t.Fatalf("CreatedAt = %v, want 位于 [%v, %v]", backfilled.CreatedAt, before, after)
	}
	backRows, backTotal, err := store.ListAdminAuditLogs(ctx, model.AdminAuditLogFilter{ActorID: 3})
	if err != nil {
		t.Fatalf("list backfilled: %v", err)
	}
	if backTotal != 1 || len(backRows) != 1 || backRows[0].CreatedAt.IsZero() {
		t.Fatalf("回填后查询 total/len = %d/%d, CreatedAt=%v", backTotal, len(backRows), backRows[0].CreatedAt)
	}

	// 分页大小上限：PageSize 超过 500 时截断为 500。
	t.Run("page size cap", func(t *testing.T) {
		capStore := newTestStore(t)
		const totalRows = 505
		for i := 0; i < totalRows; i++ {
			row := model.AdminAuditLog{
				ActorID: 1, Action: "update", ResourceType: "user", ResourceID: uint(i + 1),
				ChangesJSON: "[]", Method: "PUT", Path: "/admin/users",
				CreatedAt: now.Add(-time.Duration(i) * time.Second),
			}
			if err := capStore.CreateAdminAuditLog(ctx, &row); err != nil {
				t.Fatalf("create audit log %d: %v", i, err)
			}
		}
		got, gotTotal, err := capStore.ListAdminAuditLogs(ctx, model.AdminAuditLogFilter{PageSize: 1000})
		if err != nil {
			t.Fatalf("list capped: %v", err)
		}
		if gotTotal != totalRows || len(got) != 500 {
			t.Fatalf("capped total/len = %d/%d, want %d/500", gotTotal, len(got), totalRows)
		}
	})
}
