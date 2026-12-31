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
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/tencentcloud/aigate/internal/model"
)

func sessionStrptr(s string) *string { return &s }

func TestInsertUsageCreatesAndUpdatesSession(t *testing.T) {
	store := newTestStore(t)
	ctx := testCtx()
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	e1 := &model.LLMUsageLog{
		UsageID: sessionStrptr("u-1"), SessionKey: "sk-1", SessionID: "ses-1", ParentSessionID: "ses-parent",
		APIKeyID: 3, UserID: 4, GroupID: 5, Agent: "codex", WorkDir: "/w", CreatedAt: t1,
	}
	if ok, err := store.InsertUsageLogIdempotent(ctx, e1); err != nil || !ok {
		t.Fatalf("InsertUsageLogIdempotent(first) = (%v, %v), want (true, nil)", ok, err)
	}
	e2 := &model.LLMUsageLog{UsageID: sessionStrptr("u-2"), SessionKey: "sk-1", ParentSessionID: "ses-other-parent", CreatedAt: t2}
	if ok, err := store.InsertUsageLogIdempotent(ctx, e2); err != nil || !ok {
		t.Fatalf("InsertUsageLogIdempotent(second) = (%v, %v), want (true, nil)", ok, err)
	}
	sess, found, err := store.GetSession(ctx, "sk-1")
	if err != nil || !found {
		t.Fatalf("GetSession = (%+v, %v, %v), want found", sess, found, err)
	}
	if sess.SessionID != "ses-1" || sess.ParentSessionID != "ses-parent" || sess.APIKeyID != 3 || sess.UserID != 4 || sess.GroupID != 5 || sess.Agent != "codex" || sess.WorkDir != "/w" {
		t.Fatalf("session metadata = %+v, want first-write metadata preserved", sess)
	}
	if !sess.CreatedAt.Equal(t1) || !sess.LastSeenAt.Equal(t2) {
		t.Fatalf("session times = (%v, %v), want (%v, %v)", sess.CreatedAt, sess.LastSeenAt, t1, t2)
	}
	// 重复用法 ID 不重复写入账本，也不改写会话行。
	e3 := &model.LLMUsageLog{UsageID: sessionStrptr("u-2"), SessionKey: "sk-1", CreatedAt: t2.Add(time.Hour)}
	if ok, err := store.InsertUsageLogIdempotent(ctx, e3); err != nil || ok {
		t.Fatalf("duplicate InsertUsageLogIdempotent = (%v, %v), want (false, nil)", ok, err)
	}
	sess, _, _ = store.GetSession(ctx, "sk-1")
	if !sess.LastSeenAt.Equal(t2) {
		t.Fatalf("duplicate usage must not advance session last_seen_at: got %v, want %v", sess.LastSeenAt, t2)
	}
}

func TestEnsureSessionWorkdirAndBackfillUsage(t *testing.T) {
	store, dsn := newTestStoreAt(t)
	ctx := testCtx()
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	entry := &model.LLMUsageLog{UsageID: sessionStrptr("wd-1"), SessionKey: "sk-wd", SessionID: "ses-wd", APIKeyID: 2, CreatedAt: t1}
	if _, err := store.InsertUsageLogIdempotent(ctx, entry); err != nil {
		t.Fatalf("InsertUsageLogIdempotent: %v", err)
	}
	changed, err := store.EnsureSessionWorkdir(ctx, model.Session{
		SessionKey: "sk-wd", WorkDir: "/data/workspace", Agent: "codex", LastSeenAt: t1.Add(time.Minute),
	})
	if err != nil || !changed {
		t.Fatalf("EnsureSessionWorkdir(first) = (%v, %v), want (true, nil)", changed, err)
	}
	row := model.Session{SessionKey: "sk-wd", WorkDir: "/second/workspace", Agent: "other"}
	changed, err = store.EnsureSessionWorkdir(ctx, row)
	if err != nil || changed {
		t.Fatalf("EnsureSessionWorkdir(second) = (%v, %v), want (false, nil)", changed, err)
	}
	sess, found, err := store.GetSession(ctx, "sk-wd")
	if err != nil || !found || sess.WorkDir != "/data/workspace" || sess.Agent != "codex" {
		t.Fatalf("session after ensure = (%+v, %v, %v), want first workdir preserved", sess, found, err)
	}
	if err := store.BackfillUsageWorkDir(ctx, "sk-wd", "/data/workspace"); err != nil {
		t.Fatalf("BackfillUsageWorkDir: %v", err)
	}
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	var got string
	if err := db.Raw("SELECT work_dir FROM llm_usage_logs WHERE usage_id = ?", "wd-1").Scan(&got).Error; err != nil || got != "/data/workspace" {
		t.Fatalf("usage work_dir = %q, err=%v, want /data/workspace", got, err)
	}
	changed, err = store.EnsureSessionWorkdir(ctx, model.Session{SessionKey: "sk-new", WorkDir: "/new", Agent: "pi"})
	if err != nil || !changed {
		t.Fatalf("EnsureSessionWorkdir(new session) = (%v, %v), want (true, nil)", changed, err)
	}
	if sess, found, err := store.GetSession(ctx, "sk-new"); err != nil || !found || sess.WorkDir != "/new" {
		t.Fatalf("new session = (%+v, %v, %v), want workdir /new", sess, found, err)
	}
}

func TestBackfillSessionsMigratesLegacyWorkdirsAndUsage(t *testing.T) {
	store, dsn := newTestStoreAt(t)
	ctx := testCtx()
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	for _, entry := range []*model.LLMUsageLog{
		{UsageID: sessionStrptr("bf-1"), SessionKey: "sk-legacy", SessionID: "ses-legacy", APIKeyID: 7, UserID: 8, GroupID: 9, Agent: "codex", CreatedAt: t1},
		{UsageID: sessionStrptr("bf-2"), SessionKey: "sk-usage", SessionID: "ses-usage", APIKeyID: 10, UserID: 11, GroupID: 12, Agent: "dsh", CreatedAt: t1.Add(time.Hour)},
	} {
		if _, err := store.InsertUsageLogIdempotent(ctx, entry); err != nil {
			t.Fatalf("InsertUsageLogIdempotent: %v", err)
		}
	}
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	if err := db.Exec("DELETE FROM sessions").Error; err != nil {
		t.Fatalf("clear sessions: %v", err)
	}
	if err := db.Exec(`CREATE TABLE session_workdirs (
		session_key VARCHAR(64) NOT NULL PRIMARY KEY,
		work_dir VARCHAR(512) NOT NULL DEFAULT '',
		agent VARCHAR(64) NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL)`).Error; err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if err := db.Exec(`INSERT INTO session_workdirs (session_key, work_dir, agent, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		"sk-legacy", "/legacy/work", "legacy-agent", t1.Add(-time.Hour), t1.Add(2*time.Hour)).Error; err != nil {
		t.Fatalf("insert legacy workdir: %v", err)
	}
	if _, err := store.BackfillSessions(ctx); err != nil {
		t.Fatalf("BackfillSessions: %v", err)
	}
	sess, found, err := store.GetSession(ctx, "sk-legacy")
	if err != nil || !found {
		t.Fatalf("legacy session = (%+v, %v, %v), want found", sess, found, err)
	}
	if sess.WorkDir != "/legacy/work" || sess.SessionID != "ses-legacy" || sess.APIKeyID != 7 || sess.UserID != 8 || sess.GroupID != 9 {
		t.Fatalf("legacy session merged metadata = %+v", sess)
	}
	if !sess.CreatedAt.Equal(t1.Add(-time.Hour)) || !sess.LastSeenAt.Equal(t1.Add(2*time.Hour)) {
		t.Fatalf("legacy session times = (%v, %v), want min/max across legacy+usage", sess.CreatedAt, sess.LastSeenAt)
	}
	sess, found, err = store.GetSession(ctx, "sk-usage")
	if err != nil || !found || sess.SessionID != "ses-usage" || sess.Agent != "dsh" {
		t.Fatalf("usage session = (%+v, %v, %v), want backfilled from usage", sess, found, err)
	}
	if db.Migrator().HasTable("session_workdirs") {
		t.Fatal("legacy session_workdirs table should be dropped after backfill")
	}
	if filepath.Base(dsn) == "" {
		t.Fatal("unreachable")
	}
}
