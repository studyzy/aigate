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

package notify

// SMTP 配置校验与收件人读取失败保持 pending 的白盒测试。

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

// TestValidateSMTPConfigRejectsNoneWithUsername：none + 凭据在真实 SMTP 主机上
// 必然被 PlainAuth 拒绝，回环可达时更会明文传输；必须在保存配置时就报错。
func TestValidateSMTPConfigRejectsNoneWithUsername(t *testing.T) {
	cfg := &SMTPConfig{
		Host: "smtp.example.com", Port: 587, From: "AIGate <no-reply@example.com>",
		Username: "notify", Password: "secret", Security: "none",
	}
	const want = "smtp_security must be starttls or tls when smtp_username is set"
	if err := ValidateSMTPConfig(cfg); err == nil || err.Error() != want {
		t.Fatalf("ValidateSMTPConfig error = %v, want %q", err, want)
	}
	if SMTPConfigured(cfg) {
		t.Error("none + 凭据不应被判定为可发送")
	}
	if err := SendTestEmail(context.Background(), cfg, "to@example.com"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("SendTestEmail error = %v, want 校验错误", err)
	}
	cfg.Security = "starttls"
	if err := ValidateSMTPConfig(cfg); err != nil {
		t.Errorf("starttls + 凭据应通过校验，实得 %v", err)
	}

	// 与 net/smtp.PlainAuth 一致的回环例外：本机假 SMTP / 开发调试路径仍可用 none + 凭据。
	cfg.Security = "none"
	for _, host := range []string{"localhost", "127.0.0.1", "::1"} {
		cfg.Host = host
		if err := ValidateSMTPConfig(cfg); err != nil {
			t.Errorf("ValidateSMTPConfig(%s, none, 凭据) error = %v, want nil", host, err)
		}
	}
}

// TestDeliverKeepsPendingOnRecipientStoreError：临时读取失败（含用户不存在）不得
// 与「用户已禁用」同样处理为 skipped。
func TestDeliverKeepsPendingOnRecipientStoreError(t *testing.T) {
	store := newNotifStore(t)
	now := time.Now()
	rows := []model.Notification{{
		UserID: 999999, Type: "t", Title: "a", Body: "b",
		EmailStatus: model.NotificationEmailPending, CreatedAt: now, UpdatedAt: now,
	}}
	if err := store.CreateNotifications(context.Background(), rows); err != nil {
		t.Fatalf("CreateNotifications: %v", err)
	}
	if _, err := store.GetUserByID(context.Background(), 999999); err == nil {
		t.Fatal("夹具失效：该用户不应存在")
	}
	svc := NewService(store, 0, SMTPConfig{})
	svc.deliver(rows[0].ID)

	got, err := store.GetNotificationByID(context.Background(), rows[0].ID)
	if err != nil {
		t.Fatalf("GetNotificationByID: %v", err)
	}
	if got.EmailStatus != model.NotificationEmailPending || got.EmailError != "" {
		t.Errorf("行状态 = (%q, %q), want (pending, 空原因)", got.EmailStatus, got.EmailError)
	}
}

// TestDeliverStillSkipsDisabledRecipient：读取成功且确实禁用时仍按原契约标 skipped。
func TestDeliverStillSkipsDisabledRecipient(t *testing.T) {
	store := newNotifStore(t)
	userID := seedNotifUser(t, store, "admin@example.com", model.RoleAdmin, false)
	now := time.Now()
	rows := []model.Notification{{
		UserID: userID, Type: "t", Title: "a", Body: "b",
		EmailStatus: model.NotificationEmailPending, CreatedAt: now, UpdatedAt: now,
	}}
	if err := store.CreateNotifications(context.Background(), rows); err != nil {
		t.Fatalf("CreateNotifications: %v", err)
	}
	svc := NewService(store, 0, SMTPConfig{})
	svc.deliver(rows[0].ID)

	got, err := store.GetNotificationByID(context.Background(), rows[0].ID)
	if err != nil {
		t.Fatalf("GetNotificationByID: %v", err)
	}
	if got.EmailStatus != model.NotificationEmailSkipped || got.EmailError != skipRecipientUnavailable {
		t.Errorf("禁用收件人行状态 = (%q, %q), want (skipped, %q)", got.EmailStatus, got.EmailError, skipRecipientUnavailable)
	}
}
