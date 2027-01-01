-- ---------------------------------------------------------------------------
-- Memory 按用户映射与开通租约增量 DDL：
-- 新增 memory_user_mappings 表（users.id 到 Memory Core 用户身份的映射，
-- 软删除哨兵参与唯一键 (user_id, deleted_at)；memory_user_id 允许 pending 空串故不加唯一索引）。
--
-- 升级脚本：仅适用于已部署、尚未包含该表的 MySQL 实例；
-- 全新安装请只导入 sql/init.sql（它已包含全部结构与索引）。
-- 执行方式：mysql -u... -p <db> < sql/20261231-memory-user-mappings.sql
-- 幂等性：幂等。仅含 CREATE TABLE IF NOT EXISTS，可重复执行。
-- ---------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS `memory_user_mappings` (
    `id`             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `user_id`        BIGINT UNSIGNED NOT NULL,
    `memory_user_id` VARCHAR(128)    NOT NULL DEFAULT '',
    `team_id`        VARCHAR(128)    NOT NULL DEFAULT '',
    `agent_id`       VARCHAR(128)    NOT NULL DEFAULT '',
    `user_key_enc`   TEXT            NOT NULL,
    `status`         VARCHAR(16)     NOT NULL DEFAULT 'pending',
    `lease_until`    DATETIME(3)     NULL,
    `lease_token`    VARCHAR(64)     NOT NULL DEFAULT '',
    `next_retry_at`  DATETIME(3)     NULL,
    `last_error`     VARCHAR(512)    NOT NULL DEFAULT '',
    `retry_count`    INT             NOT NULL DEFAULT 0,
    `deleted_at`     DATETIME(3)     NOT NULL DEFAULT '1970-01-01 00:00:00.000',
    `created_at`     DATETIME(3)     NOT NULL,
    `updated_at`     DATETIME(3)     NOT NULL,
    PRIMARY KEY (`id`),
    UNIQUE KEY `uk_memory_user_mappings_user` (`user_id`, `deleted_at`),
    KEY `idx_memory_user_mappings_status` (`status`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;
