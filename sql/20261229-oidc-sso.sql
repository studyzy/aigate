-- ---------------------------------------------------------------------------
-- OIDC 单点登录（OIDC SSO）增量 DDL：
-- settings 增加 OIDC 配置列，并新增 oidc_login_states 表保存登录流程状态
-- （state 哈希、nonce 与 PKCE code_verifier，一次性消费并带过期清理）。
--
-- 升级脚本：仅适用于已部署、尚未包含 OIDC 配置列与 oidc_login_states 表的实例；
-- 全新安装请只导入 sql/init.sql（它已包含全部结构与数据）。
-- 执行方式：mysql -u... -p <db> < sql/20261229-oidc-sso.sql
-- 幂等性：MySQL 8 不支持 ADD COLUMN IF NOT EXISTS；重复执行会因列或表已存在而报错。
-- ---------------------------------------------------------------------------

ALTER TABLE `settings`
    ADD COLUMN `oidc_enabled` TINYINT(1) NOT NULL DEFAULT 0 AFTER `cost_spike_min_amount`,
    ADD COLUMN `oidc_issuer_url` VARCHAR(512) NOT NULL DEFAULT '' AFTER `oidc_enabled`,
    ADD COLUMN `oidc_client_id` VARCHAR(255) NOT NULL DEFAULT '' AFTER `oidc_issuer_url`,
    ADD COLUMN `oidc_client_secret` VARCHAR(512) NOT NULL DEFAULT '' AFTER `oidc_client_id`,
    ADD COLUMN `oidc_display_name` VARCHAR(64) NOT NULL DEFAULT '' AFTER `oidc_client_secret`;

CREATE TABLE IF NOT EXISTS `oidc_login_states` (
    `id`            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `state_hash`    CHAR(64)        NOT NULL,
    `nonce`         VARCHAR(128)    NOT NULL DEFAULT '',
    `code_verifier` VARCHAR(512)    NOT NULL DEFAULT '',
    `expires_at`    DATETIME(3)     NOT NULL,
    `created_at`    DATETIME(3)     NOT NULL,
    PRIMARY KEY (`id`),
    UNIQUE KEY `uk_oidc_login_states_state_hash` (`state_hash`),
    KEY `idx_oidc_login_states_expires_at` (`expires_at`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;
