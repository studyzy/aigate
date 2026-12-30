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

package model

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Session 是用量会话实体：以 API Key 作用域的 session_key 为主键，保存会话标识、父会话标识
// （subagent 场景）、归属快照、Agent、工作目录与首末活动时间。会话在首次写入用量账本时创建
// （与用量行同事务），工作目录由请求路径幂等写入（首次抽到的目录固定）。
type Session struct {
	SessionKey      string    `gorm:"size:64;primaryKey"`
	SessionID       string    `gorm:"size:128;not null;default:''"`
	ParentSessionID string    `gorm:"size:128;not null;default:''"`
	APIKeyID        uint      `gorm:"not null;default:0;index"`
	UserID          uint      `gorm:"not null;default:0;index"`
	GroupID         uint      `gorm:"not null;default:0;index"`
	Agent           string    `gorm:"size:64;not null;default:''"`
	WorkDir         string    `gorm:"size:512;not null;default:''"`
	CreatedAt       time.Time `gorm:"not null"`
	LastSeenAt      time.Time `gorm:"not null;index"`
}

// TableName 显式指定表名（与 sql/init.sql 一致）。
func (Session) TableName() string { return "sessions" }

// GetSession 按 session_key 读取会话实体；不存在返回 false, nil。
func (s *Store) GetSession(ctx context.Context, sessionKey string) (Session, bool, error) {
	var row Session
	err := s.db.WithContext(ctx).Where("session_key = ?", sessionKey).First(&row).Error
	if err == nil {
		return row, true, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Session{}, false, nil
	}
	return Session{}, false, fmt.Errorf("get session: %w", err)
}

// upsertSessionRow 幂等写入会话行：不存在则插入；存在时只补空字段，created_at 取更早值、
// last_seen_at 取更晚值，不覆盖已有非空归属、标识、Agent 与工作目录。
func (s *Store) upsertSessionRow(ctx context.Context, row Session) error {
	if row.SessionKey == "" {
		return nil
	}
	now := time.Now().UTC()
	if row.CreatedAt.IsZero() {
		row.CreatedAt = now
	}
	if row.LastSeenAt.IsZero() {
		row.LastSeenAt = row.CreatedAt
	}
	row.CreatedAt = s.pgTime(row.CreatedAt)
	row.LastSeenAt = s.pgTime(row.LastSeenAt)
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "session_key"}},
		DoUpdates: clause.Assignments(map[string]any{
			// ON CONFLICT DO UPDATE 的目标列在 PostgreSQL 上必须带表名限定，否则与 excluded 歧义；
			// MySQL / SQLite / openGauss 改写路径同样接受表限定列。
			"session_id":        gorm.Expr("CASE WHEN sessions.session_id = '' THEN ? ELSE sessions.session_id END", row.SessionID),
			"parent_session_id": gorm.Expr("CASE WHEN sessions.parent_session_id = '' THEN ? ELSE sessions.parent_session_id END", row.ParentSessionID),
			"api_key_id":        gorm.Expr("CASE WHEN sessions.api_key_id = 0 THEN ? ELSE sessions.api_key_id END", row.APIKeyID),
			"user_id":           gorm.Expr("CASE WHEN sessions.user_id = 0 THEN ? ELSE sessions.user_id END", row.UserID),
			"group_id":          gorm.Expr("CASE WHEN sessions.group_id = 0 THEN ? ELSE sessions.group_id END", row.GroupID),
			"agent":             gorm.Expr("CASE WHEN sessions.agent = '' THEN ? ELSE sessions.agent END", row.Agent),
			"work_dir":          gorm.Expr("CASE WHEN sessions.work_dir = '' THEN ? ELSE sessions.work_dir END", row.WorkDir),
			"created_at":        gorm.Expr("CASE WHEN sessions.created_at > ? THEN ? ELSE sessions.created_at END", row.CreatedAt, row.CreatedAt),
			"last_seen_at":      gorm.Expr("CASE WHEN sessions.last_seen_at < ? THEN ? ELSE sessions.last_seen_at END", row.LastSeenAt, row.LastSeenAt),
		}),
	}).Create(&row).Error
	if err != nil {
		return fmt.Errorf("upsert session: %w", err)
	}
	return nil
}

// UpsertSessionFromUsage 以一条用量行幂等创建/更新会话实体（在同一事务内调用）。
func (s *Store) UpsertSessionFromUsage(ctx context.Context, entry *LLMUsageLog) error {
	if entry == nil || entry.SessionKey == "" {
		return nil
	}
	created := entry.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	return s.upsertSessionRow(ctx, Session{
		SessionKey:      entry.SessionKey,
		SessionID:       entry.SessionID,
		ParentSessionID: entry.ParentSessionID,
		APIKeyID:        entry.APIKeyID,
		UserID:          entry.UserID,
		GroupID:         entry.GroupID,
		Agent:           entry.Agent,
		WorkDir:         entry.WorkDir,
		CreatedAt:       created,
		LastSeenAt:      created,
	})
}

// EnsureSessionWorkdir 幂等写入会话工作目录：会话不存在时创建；已存在且工作目录为空时补上
// （同时补空 session_id/agent 并推进 last_seen_at）；返回本次是否新建或首次写入工作目录。
// sessionKey 或 workDir 为空时不写入，返回 false, nil。
func (s *Store) EnsureSessionWorkdir(ctx context.Context, row Session) (bool, error) {
	if row.SessionKey == "" || row.WorkDir == "" {
		return false, nil
	}
	now := time.Now().UTC()
	if row.CreatedAt.IsZero() {
		row.CreatedAt = now
	}
	if row.LastSeenAt.IsZero() {
		row.LastSeenAt = now
	}
	row.CreatedAt = s.pgTime(row.CreatedAt)
	row.LastSeenAt = s.pgTime(row.LastSeenAt)
	res := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if res.Error != nil {
		return false, fmt.Errorf("create session: %w", res.Error)
	}
	if res.RowsAffected > 0 {
		return true, nil
	}
	upd := s.db.WithContext(ctx).Model(&Session{}).
		Where("session_key = ? AND work_dir = ?", row.SessionKey, "").
		Updates(map[string]any{
			"work_dir":          row.WorkDir,
			"session_id":        gorm.Expr("CASE WHEN session_id = '' THEN ? ELSE session_id END", row.SessionID),
			"parent_session_id": gorm.Expr("CASE WHEN parent_session_id = '' THEN ? ELSE parent_session_id END", row.ParentSessionID),
			"agent":             gorm.Expr("CASE WHEN agent = '' THEN ? ELSE agent END", row.Agent),
			"last_seen_at":      gorm.Expr("CASE WHEN last_seen_at < ? THEN ? ELSE last_seen_at END", row.LastSeenAt, row.LastSeenAt),
		})
	if upd.Error != nil {
		return false, fmt.Errorf("set session workdir: %w", upd.Error)
	}
	return upd.RowsAffected > 0, nil
}

// BackfillUsageWorkDir 把指定会话此前 work_dir 为空的用量行回填为该目录；其它会话与已有目录的行不变。
func (s *Store) BackfillUsageWorkDir(ctx context.Context, sessionKey, workDir string) error {
	if sessionKey == "" || workDir == "" {
		return nil
	}
	err := s.db.WithContext(ctx).Model(&LLMUsageLog{}).
		Where("session_key = ? AND work_dir = ?", sessionKey, "").
		Update("work_dir", workDir).Error
	if err != nil {
		return fmt.Errorf("backfill usage work_dir: %w", err)
	}
	return nil
}

type legacySessionWorkdirRow struct {
	SessionKey string    `gorm:"column:session_key"`
	WorkDir    string    `gorm:"column:work_dir"`
	Agent      string    `gorm:"column:agent"`
	CreatedAt  time.Time `gorm:"column:created_at"`
	UpdatedAt  time.Time `gorm:"column:updated_at"`
}

type backfillSessionRow struct {
	SessionKey   string              `gorm:"column:session_key"`
	SessionID    string              `gorm:"column:session_id"`
	APIKeyID     uint                `gorm:"column:api_key_id"`
	UserID       uint                `gorm:"column:user_id"`
	GroupID      uint                `gorm:"column:group_id"`
	Agent        string              `gorm:"column:agent"`
	FirstCreated backfillSessionTime `gorm:"column:first_created"`
	LastCreated  backfillSessionTime `gorm:"column:last_created"`
}

// backfillSessionTime 兼容 SQLite（字符串时间）与 MySQL（driver 可能返回 time.Time）的扫描。
type backfillSessionTime struct{ Time time.Time }

func (b backfillSessionTime) Value() (driver.Value, error) { return b.Time, nil }

func (b *backfillSessionTime) Scan(value any) error {
	switch v := value.(type) {
	case time.Time:
		b.Time = v
		return nil
	case string:
		t, err := parseBackfillSessionTimeString(v)
		b.Time = t
		return err
	case []byte:
		t, err := parseBackfillSessionTimeString(string(v))
		b.Time = t
		return err
	case nil:
		b.Time = time.Time{}
		return nil
	default:
		return fmt.Errorf("unexpected session time type %T", value)
	}
}

func parseBackfillSessionTimeString(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized session time %q", s)
}

// BackfillSessions 在存在旧 session_workdirs 表的存量库上迁移会话数据：先复制旧表行，
// 再按 llm_usage_logs 的会话归属回填所有会话实体字段，最后删除旧表。不存在旧表时直接返回
// (0, nil)（MySQL 增量脚本已负责迁移；全新库无旧表）。
func (s *Store) BackfillSessions(ctx context.Context) (int, error) {
	if !s.db.WithContext(ctx).Migrator().HasTable("session_workdirs") {
		return 0, nil
	}
	var legacy []legacySessionWorkdirRow
	if err := s.db.WithContext(ctx).Table("session_workdirs").
		Select("session_key, work_dir, agent, created_at, updated_at").Find(&legacy).Error; err != nil {
		return 0, fmt.Errorf("list legacy session workdirs: %w", err)
	}
	for _, row := range legacy {
		if row.SessionKey == "" {
			continue
		}
		created := row.CreatedAt
		lastSeen := row.UpdatedAt
		if lastSeen.IsZero() {
			lastSeen = created
		}
		if err := s.upsertSessionRow(ctx, Session{
			SessionKey: row.SessionKey,
			Agent:      row.Agent,
			WorkDir:    row.WorkDir,
			CreatedAt:  created,
			LastSeenAt: lastSeen,
		}); err != nil {
			return 0, err
		}
	}
	const backfillSQL = "SELECT session_key, session_id, api_key_id, user_id, group_id, agent, first_created, last_created FROM (" +
		"SELECT session_key, session_id, api_key_id, user_id, group_id, agent, " +
		"MIN(created_at) OVER (PARTITION BY session_key) AS first_created, " +
		"MAX(created_at) OVER (PARTITION BY session_key) AS last_created, " +
		"ROW_NUMBER() OVER (PARTITION BY session_key ORDER BY CASE WHEN api_key_id <> 0 THEN 0 ELSE 1 END, created_at ASC, id ASC) AS rn " +
		"FROM llm_usage_logs WHERE session_key <> ''" +
		") AS backfill_rows WHERE rn = 1"
	var usageRows []backfillSessionRow
	if err := s.db.WithContext(ctx).Raw(backfillSQL).Scan(&usageRows).Error; err != nil {
		return 0, fmt.Errorf("list usage sessions for backfill: %w", err)
	}
	const fallbackIDSQL = "SELECT session_key, session_id FROM (" +
		"SELECT session_key, session_id, " +
		"ROW_NUMBER() OVER (PARTITION BY session_key ORDER BY created_at ASC, id ASC) AS rn " +
		"FROM llm_usage_logs WHERE session_key <> '' AND session_id <> ''" +
		") AS fallback_rows WHERE rn = 1"
	var fallbackRows []struct {
		SessionKey string `gorm:"column:session_key"`
		SessionID  string `gorm:"column:session_id"`
	}
	if err := s.db.WithContext(ctx).Raw(fallbackIDSQL).Scan(&fallbackRows).Error; err != nil {
		return 0, fmt.Errorf("list usage session fallback ids: %w", err)
	}
	fallbackIDs := make(map[string]string, len(fallbackRows))
	for _, row := range fallbackRows {
		fallbackIDs[row.SessionKey] = row.SessionID
	}
	migrated := len(legacy)
	for _, row := range usageRows {
		if row.SessionKey == "" {
			continue
		}
		sessionID := row.SessionID
		if sessionID == "" {
			sessionID = fallbackIDs[row.SessionKey]
		}
		if err := s.upsertSessionRow(ctx, Session{
			SessionKey: row.SessionKey,
			SessionID:  sessionID,
			APIKeyID:   row.APIKeyID,
			UserID:     row.UserID,
			GroupID:    row.GroupID,
			Agent:      row.Agent,
			CreatedAt:  row.FirstCreated.Time,
			LastSeenAt: row.LastCreated.Time,
		}); err != nil {
			return 0, err
		}
		migrated++
	}
	if err := s.db.WithContext(ctx).Exec("DROP TABLE IF EXISTS session_workdirs").Error; err != nil {
		return migrated, fmt.Errorf("drop legacy session_workdirs: %w", err)
	}
	return migrated, nil
}
