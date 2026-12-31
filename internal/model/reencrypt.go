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
	"errors"
	"fmt"
	"strings"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/logger"
)

// ErrMasterKeyNotConfigured 表示未配置主密钥，重加密迁移无法执行。
var ErrMasterKeyNotConfigured = errors.New("master key is not configured")

// ReencryptSecrets 把 credentials.secrets_json、webhooks.secret、settings.smtp_password、
// settings.oidc_client_secret、assistant_config.internal_key_enc、
// assistant_approvals.arguments_enc、oidc_login_states.code_verifier 与
// settings.proxy_ca_key 中的明文行就地加密，
// 并把已封存但算法或主密钥不是当前目标的密文重加密为当前 provider 与主密钥的密文。
//
// 幂等：空串与已是当前目标密文的行跳过（skipped）；明文经 crypto.Seal 加密；
// 已封存值经 crypto.Reencrypt 转换且仅 changed=true 时更新；单行失败只计入 failed 并输出告警，
// 不中断整体迁移。仅当顶层读取失败时返回 err。
func ReencryptSecrets(ctx context.Context, store *Store) (migrated, skipped, failed int, err error) {
	if !crypto.Enabled() {
		return 0, 0, 0, ErrMasterKeyNotConfigured
	}

	m, s, f, err := reencryptColumn(ctx, store, "credentials", "secrets_json",
		func(t *Credential) uint { return t.ID },
		func(t *Credential) string { return t.SecretsJSON })
	migrated, skipped, failed = m, s, f
	if err != nil {
		return migrated, skipped, failed, err
	}

	m, s, f, err = reencryptColumn(ctx, store, "webhooks", "secret",
		func(t *Webhook) uint { return t.ID },
		func(t *Webhook) string { return t.Secret })
	migrated += m
	skipped += s
	failed += f
	if err != nil {
		return migrated, skipped, failed, err
	}

	m, s, f, err = reencryptColumn(ctx, store, "settings", "smtp_password",
		func(t *Setting) uint { return t.ID },
		func(t *Setting) string { return t.SMTPPassword })
	migrated += m
	skipped += s
	failed += f
	if err != nil {
		return migrated, skipped, failed, err
	}

	m, s, f, err = reencryptColumn(ctx, store, "settings", "oidc_client_secret",
		func(t *Setting) uint { return t.ID },
		func(t *Setting) string { return t.OIDCClientSecret })
	migrated += m
	skipped += s
	failed += f
	if err != nil {
		return migrated, skipped, failed, err
	}

	m, s, f, err = reencryptColumn(ctx, store, "assistant_config", "internal_key_enc",
		func(t *AssistantConfig) uint { return t.ID },
		func(t *AssistantConfig) string { return t.InternalKeyEnc })
	migrated += m
	skipped += s
	failed += f
	if err != nil {
		return migrated, skipped, failed, err
	}

	m, s, f, err = reencryptColumn(ctx, store, "assistant_approvals", "arguments_enc",
		func(t *AssistantApproval) string { return t.ID },
		func(t *AssistantApproval) string { return t.ArgumentsEnc })
	migrated += m
	skipped += s
	failed += f
	if err != nil {
		return migrated, skipped, failed, err
	}

	m, s, f, err = reencryptColumn(ctx, store, "oidc_login_states", "code_verifier",
		func(t *OIDCLoginState) uint { return t.ID },
		func(t *OIDCLoginState) string { return t.CodeVerifier })
	migrated += m
	skipped += s
	failed += f
	if err != nil {
		return migrated, skipped, failed, err
	}

	m, s, f, err = reencryptColumn(ctx, store, "settings", "proxy_ca_key",
		func(t *Setting) uint { return t.ID },
		func(t *Setting) string { return t.ProxyCAKey })
	migrated += m
	skipped += s
	failed += f
	if err != nil {
		return migrated, skipped, failed, err
	}
	return migrated, skipped, failed, err
}

// reencryptColumn 对单表（table）的单列（column）执行「明文加密 + 旧算法/旧密钥密文重加密」就地迁移：
// 逐行计算目标值，空串/已是当前目标密文的行计入 skipped，单行失败计入 failed 并记告警、不中断；
// 条件更新（id + 原值）不匹配说明扫描后被并发改写，计入 skipped 不覆盖新值。
// 仅扫描失败时返回 err。idOf/valueOf 提取行 ID 与被处理列。
func reencryptColumn[T any, ID comparable](
	ctx context.Context,
	store *Store,
	table, column string,
	idOf func(t *T) ID,
	valueOf func(t *T) string,
) (migrated, skipped, failed int, err error) {
	var rows []T
	if err := store.db.WithContext(ctx).Model(new(T)).Select("id", column).Find(&rows).Error; err != nil {
		return 0, 0, 0, fmt.Errorf("scan %s for encryption migration: %w", table, err)
	}
	for i := range rows {
		row := &rows[i]
		newValue, changed, migrateErr := migrateSecretValue(valueOf(row))
		if migrateErr != nil {
			failed++
			logger.Warn("encryption migration failed", "table", table, "id", idOf(row), "error", migrateErr)
			continue
		}
		if !changed {
			skipped++
			continue
		}
		updated, updateErr := updateSecretIfUnchanged(ctx, store, table, column,
			idOf(row), valueOf(row), newValue)
		if updateErr != nil {
			failed++
			logger.Warn("encryption migration failed", "table", table, "id", idOf(row), "error", updateErr)
			continue
		}
		if !updated {
			// 该行在扫描后被并发改写：不覆盖新值，跳过本次。
			skipped++
			continue
		}
		migrated++
	}
	return migrated, skipped, failed, nil
}

// migrateSecretValue 计算单行值的迁移目标：空白返回 changed=false（跳过）；未封存值用
// crypto.Seal 加密并返回 changed=true；已封存值交给 crypto.Reencrypt 按其结果原样返回
// （changed=false 表示已是当前 provider 与主密钥的目标密文）。
func migrateSecretValue(stored string) (newValue string, changed bool, err error) {
	if strings.TrimSpace(stored) == "" {
		return "", false, nil
	}
	if !crypto.IsSealed(stored) {
		newValue, err = crypto.Seal(stored)
		if err != nil {
			return "", false, err
		}
		return newValue, true, nil
	}
	return crypto.Reencrypt(stored)
}
