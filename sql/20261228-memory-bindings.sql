-- ---------------------------------------------------------------------------
-- Memory 身份绑定增量 DDL：
-- 新增 memory_bindings 表（API Key 到 Agent Memory 身份的映射，一个 API Key 同时
-- 只有一条生效绑定，软删除哨兵参与唯一键，允许删除后重建）。
--
-- 升级脚本：仅适用于已部署、尚未包含该表的 MySQL 实例；
-- 全新安装请只导入 sql/init.sql（它已包含全部结构与索引）。
-- 执行方式：mysql -u... -p <db> < sql/20261228-memory-bindings.sql
-- 幂等性：幂等。仅含 CREATE TABLE IF NOT EXISTS，可重复执行。
-- ---------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS `memory_bindings` (
    `id`             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `api_key_id`     BIGINT UNSIGNED NOT NULL,
    `memory_user_id` VARCHAR(128)    NOT NULL DEFAULT '',
    `team_id`        VARCHAR(128)    NOT NULL DEFAULT '',
    `agent_id`       VARCHAR(128)    NOT NULL DEFAULT '',
    `task_id`        VARCHAR(128)    NOT NULL DEFAULT '',
    `enabled`        TINYINT(1)      NOT NULL DEFAULT 1,
    `deleted_at`     DATETIME(3)     NOT NULL DEFAULT '1970-01-01 00:00:00.000',
    `created_at`     DATETIME(3)     NOT NULL,
    `updated_at`     DATETIME(3)     NOT NULL,
    PRIMARY KEY (`id`),
    UNIQUE KEY `uk_memory_bindings_api_key` (`api_key_id`, `deleted_at`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;
