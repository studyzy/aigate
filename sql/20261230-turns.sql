-- Tencent Cloud AIGate 增量 DDL：新增 turns 轮次实体表。
-- 仅用于升级已存在的数据库；全新安装请导入 sql/init.sql。
-- 执行：mysql -u... -p <db> < sql/20261230-turns.sql
-- 幂等性：CREATE TABLE IF NOT EXISTS 可重复执行。
-- 轮次本轮只写不读，不回填历史 llm_usage_logs 行（turn_key 为空的历史行按单条轮回退）。

CREATE TABLE IF NOT EXISTS `turns` (
    `turn_key`     VARCHAR(64)     NOT NULL,
    `turn_source`  VARCHAR(16)     NOT NULL DEFAULT '',
    `turn_id`      VARCHAR(191)    NOT NULL DEFAULT '',
    `session_key`  VARCHAR(64)     NOT NULL DEFAULT '',
    `api_key_id`   BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `user_id`      BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `group_id`     BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `agent`        VARCHAR(64)     NOT NULL DEFAULT '',
    `created_at`   DATETIME(3)     NOT NULL,
    `last_seen_at` DATETIME(3)     NOT NULL,
    PRIMARY KEY (`turn_key`),
    KEY `idx_turns_session_key` (`session_key`),
    KEY `idx_turns_api_key_id` (`api_key_id`),
    KEY `idx_turns_user_id` (`user_id`),
    KEY `idx_turns_group_id` (`group_id`),
    KEY `idx_turns_last_seen_at` (`last_seen_at`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;
