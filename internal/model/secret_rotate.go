//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License.
// A copy of the Apache 2.0 License is included in this file.
//
//

package model

import (
	"context"
	"fmt"

	"github.com/tencentcloud/aigate/internal/crypto"
	"github.com/tencentcloud/aigate/internal/logger"
)

// RotateResult 汇总一次密文轮换的结果。
// Unrecoverable 是终态（损坏密文或未知 key-id，不重试、不阻断完成）；
// Failed 是单行条件更新失败（可重试）；Skipped 含明文、已是当前 provider 目标密文与并发改写冲突。
type RotateResult struct {
	Migrated      int
	Skipped       int
	Unrecoverable int
	Failed        int
}

// SecretColumnCounts 汇总单列密文的分类计数。
type SecretColumnCounts struct {
	Table, Column                               string
	Plaintext, CurrentKey, LegacyV1, UnknownKey int
}

// RotateSecrets 把 credentials.secrets_json、webhooks.secret、settings.smtp_password、
// settings.oidc_client_secret、assistant_config.internal_key_enc、
// assistant_approvals.arguments_enc、oidc_login_states.code_verifier 与
// settings.proxy_ca_key 中旧密钥或旧算法
// 加密的密文就地重加密为当前 provider（international=v2，gm=v3:sm4gcm）与当前密钥的密文。
//
// 仅扫描非空值：明文与已是当前 provider 目标格式且 key-id 匹配当前密钥的密文计入 Skipped
// （不重加密）；v1、旧密钥 v2 与算法不符的密文（如 gm 下的 v2 AES、international 下的 v3 SM4）
// 经 crypto.Reencrypt 重加密后按「id + 原值」条件更新，条件不匹配（并发改写）计入 Skipped，
// 单行 DB 更新失败计入 Failed 并告警、不中断；损坏或未知 key-id 的行计入 Unrecoverable
// 并告警（绝不记录密文值），不重试也不阻断整体完成。未启用主密钥返回 ErrMasterKeyNotConfigured；
// 扫描失败或 ctx 取消时返回 (result, err)（ctx 取消后不再处理剩余行）。
func RotateSecrets(ctx context.Context, store *Store) (RotateResult, error) {
	var result RotateResult
	if !crypto.Enabled() {
		return result, ErrMasterKeyNotConfigured
	}
	if err := rotateSecretColumn(ctx, store, "credentials", "secrets_json",
		func(t *Credential) uint { return t.ID },
		func(t *Credential) string { return t.SecretsJSON },
		&result); err != nil {
		return result, err
	}
	if err := rotateSecretColumn(ctx, store, "webhooks", "secret",
		func(t *Webhook) uint { return t.ID },
		func(t *Webhook) string { return t.Secret },
		&result); err != nil {
		return result, err
	}
	if err := rotateSecretColumn(ctx, store, "settings", "smtp_password",
		func(t *Setting) uint { return t.ID },
		func(t *Setting) string { return t.SMTPPassword },
		&result); err != nil {
		return result, err
	}
	if err := rotateSecretColumn(ctx, store, "settings", "oidc_client_secret",
		func(t *Setting) uint { return t.ID },
		func(t *Setting) string { return t.OIDCClientSecret },
		&result); err != nil {
		return result, err
	}
	if err := rotateSecretColumn(ctx, store, "assistant_config", "internal_key_enc",
		func(t *AssistantConfig) uint { return t.ID },
		func(t *AssistantConfig) string { return t.InternalKeyEnc },
		&result); err != nil {
		return result, err
	}
	if err := rotateSecretColumn(ctx, store, "assistant_approvals", "arguments_enc",
		func(t *AssistantApproval) string { return t.ID },
		func(t *AssistantApproval) string { return t.ArgumentsEnc },
		&result); err != nil {
		return result, err
	}
	if err := rotateSecretColumn(ctx, store, "oidc_login_states", "code_verifier",
		func(t *OIDCLoginState) uint { return t.ID },
		func(t *OIDCLoginState) string { return t.CodeVerifier },
		&result); err != nil {
		return result, err
	}
	if err := rotateSecretColumn(ctx, store, "settings", "proxy_ca_key",
		func(t *Setting) uint { return t.ID },
		func(t *Setting) string { return t.ProxyCAKey },
		&result); err != nil {
		return result, err
	}
	return result, nil
}

// rotateSecretColumn 对单表单列执行密文轮换：只扫描非空行（与 ReencryptSecrets 口径一致，
// 走 Model 查询自动过滤软删行），逐行分类累加到 result；仅扫描失败时返回 err。
func rotateSecretColumn[T any, ID comparable](
	ctx context.Context,
	store *Store,
	table, column string,
	idOf func(t *T) ID,
	valueOf func(t *T) string,
	result *RotateResult,
) error {
	var rows []T
	if err := store.db.WithContext(ctx).Model(new(T)).
		Select("id", column).
		Where(column+" <> ?", "").
		Find(&rows).Error; err != nil {
		return fmt.Errorf("scan %s for secret rotation: %w", table, err)
	}
	for i := range rows {
		// 停机/取消后立即停止，不再对剩余行逐条告警并拖延退出。
		if err := ctx.Err(); err != nil {
			return err
		}
		row := &rows[i]
		id := idOf(row)
		oldValue := valueOf(row)
		newValue, changed, reencryptErr := crypto.Reencrypt(oldValue)
		if reencryptErr != nil {
			result.Unrecoverable++
			logger.Warn("secret rotation skipped unrecoverable value",
				"table", table, "id", id, "error", reencryptErr)
			continue
		}
		if !changed {
			result.Skipped++
			continue
		}
		updated, updateErr := updateSecretIfUnchanged(ctx, store, table, column, id, oldValue, newValue)
		if updateErr != nil {
			result.Failed++
			logger.Warn("secret rotation update failed",
				"table", table, "id", id, "error", updateErr)
			continue
		}
		if !updated {
			// 轮换期间该行被并发改写：不覆盖新值，跳过本次。
			result.Skipped++
			continue
		}
		result.Migrated++
	}
	return nil
}

// updateSecretIfUnchanged 仅当目标行当前值仍等于 oldValue 时才写入 newValue，
// 避免轮换覆盖并发写入的新值；返回是否真正更新（RowsAffected > 0）。
// table 与 column 只允许内部固定标识，不接收外部输入。
func updateSecretIfUnchanged(
	ctx context.Context,
	store *Store,
	table, column string,
	id any,
	oldValue, newValue string,
) (bool, error) {
	res := store.db.WithContext(ctx).
		Table(table).
		Where("id = ? AND "+column+" = ?", id, oldValue).
		Update(column, newValue)
	if res.Error != nil {
		return false, fmt.Errorf("conditional update %s.%s id %v: %w", table, column, id, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// CountSecretRows 按固定顺序（credentials、webhooks、settings.smtp_password、
// assistant_config、assistant_approvals、settings.oidc_client_secret、oidc_login_states、
// settings.proxy_ca_key）统计八列非空密文的分类计数；assistant_config 为单行配置表，
// settings.oidc_client_secret 位于索引 5，oidc_login_states.code_verifier 位于索引 6，
// settings.proxy_ca_key 追加在末尾（索引 7）。
// 空值忽略；非密文计入 Plaintext；enc:v1 恒计入 LegacyV1；启用加密且符合当前 provider
// 目标格式与算法且 key-id 匹配当前密钥的 v2/v3 密文（crypto.IsTargetCiphertext）计入
// CurrentKey；其余（跨算法密文，如国际模式下的 v3 SM4 或 gm 模式下的 v2 AES、旧密钥密文、
// 未知算法或未知 key-id、畸形密文与禁用加密时的全部 v2/v3）计入 UnknownKey。
func CountSecretRows(ctx context.Context, store *Store) ([]SecretColumnCounts, error) {
	counts := []SecretColumnCounts{
		{Table: "credentials", Column: "secrets_json"},
		{Table: "webhooks", Column: "secret"},
		{Table: "settings", Column: "smtp_password"},
		{Table: "assistant_config", Column: "internal_key_enc"},
		{Table: "assistant_approvals", Column: "arguments_enc"},
		{Table: "settings", Column: "oidc_client_secret"},
		{Table: "oidc_login_states", Column: "code_verifier"},
		{Table: "settings", Column: "proxy_ca_key"},
	}
	if err := countSecretColumn(ctx, store, "credentials", "secrets_json",
		func(t *Credential) string { return t.SecretsJSON }, &counts[0]); err != nil {
		return counts, err
	}
	if err := countSecretColumn(ctx, store, "webhooks", "secret",
		func(t *Webhook) string { return t.Secret }, &counts[1]); err != nil {
		return counts, err
	}
	if err := countSecretColumn(ctx, store, "settings", "smtp_password",
		func(t *Setting) string { return t.SMTPPassword }, &counts[2]); err != nil {
		return counts, err
	}
	if err := countSecretColumn(ctx, store, "assistant_config", "internal_key_enc",
		func(t *AssistantConfig) string { return t.InternalKeyEnc }, &counts[3]); err != nil {
		return counts, err
	}
	if err := countSecretColumn(ctx, store, "assistant_approvals", "arguments_enc",
		func(t *AssistantApproval) string { return t.ArgumentsEnc }, &counts[4]); err != nil {
		return counts, err
	}
	if err := countSecretColumn(ctx, store, "settings", "oidc_client_secret",
		func(t *Setting) string { return t.OIDCClientSecret }, &counts[5]); err != nil {
		return counts, err
	}
	if err := countSecretColumn(ctx, store, "oidc_login_states", "code_verifier",
		func(t *OIDCLoginState) string { return t.CodeVerifier }, &counts[6]); err != nil {
		return counts, err
	}
	if err := countSecretColumn(ctx, store, "settings", "proxy_ca_key",
		func(t *Setting) string { return t.ProxyCAKey }, &counts[7]); err != nil {
		return counts, err
	}
	return counts, nil
}

// countSecretColumn 扫描单列非空值并按密文状态累加计数；仅扫描失败时返回 err。
func countSecretColumn[T any](
	ctx context.Context,
	store *Store,
	table, column string,
	valueOf func(t *T) string,
	counts *SecretColumnCounts,
) error {
	var rows []T
	if err := store.db.WithContext(ctx).Model(new(T)).
		Select("id", column).
		Where(column+" <> ?", "").
		Find(&rows).Error; err != nil {
		return fmt.Errorf("scan %s for ciphertext classification: %w", table, err)
	}
	enabled := crypto.Enabled()
	for i := range rows {
		stored := valueOf(&rows[i])
		switch {
		case !crypto.IsSealed(stored):
			counts.Plaintext++
		case crypto.IsLegacyCiphertext(stored):
			counts.LegacyV1++
		case enabled && crypto.IsTargetCiphertext(stored):
			counts.CurrentKey++
		default:
			counts.UnknownKey++
		}
	}
	return nil
}
