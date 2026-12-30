-- Tencent Cloud AIGate 增量 DDL：会话识别规则列 settings.session_identify_rules、sessions 表；
-- 并将历史 session_workdirs 与 llm_usage_logs 中的会话实体迁移到 sessions 后删除旧表。
-- 仅用于升级已存在的数据库；全新安装请导入 sql/init.sql。
-- 执行：mysql -u... -p <db> < sql/20261230-session-identify.sql
-- 前置条件：已执行 sql/20261230-agent-workdir.sql（旧 session_workdirs 表存在）。
-- 幂等性：加列 ALTER 不可重复执行。

ALTER TABLE `settings`
  ADD COLUMN `session_identify_rules` TEXT NOT NULL DEFAULT ('');

CREATE TABLE IF NOT EXISTS `sessions` (
    `session_key`       VARCHAR(64)  NOT NULL,
    `session_id`        VARCHAR(128) NOT NULL DEFAULT '',
    `parent_session_id` VARCHAR(128) NOT NULL DEFAULT '',
    `api_key_id`        BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `user_id`           BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `group_id`          BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `agent`             VARCHAR(64)  NOT NULL DEFAULT '',
    `work_dir`          VARCHAR(512) NOT NULL DEFAULT '',
    `created_at`        DATETIME(3)  NOT NULL,
    `last_seen_at`      DATETIME(3)  NOT NULL,
    PRIMARY KEY (`session_key`),
    KEY `idx_sessions_api_key_id` (`api_key_id`),
    KEY `idx_sessions_user_id` (`user_id`),
    KEY `idx_sessions_group_id` (`group_id`),
    KEY `idx_sessions_last_seen_at` (`last_seen_at`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

-- 1) 旧工作目录表数据先落入 sessions（不覆盖已有值；时间取更早/更晚）。
INSERT INTO `sessions` (`session_key`, `session_id`, `parent_session_id`, `api_key_id`, `user_id`, `group_id`, `agent`, `work_dir`, `created_at`, `last_seen_at`)
SELECT `session_key`, '', '', 0, 0, 0, `agent`, `work_dir`, `created_at`, `updated_at`
FROM `session_workdirs`
WHERE `session_key` <> ''
ON DUPLICATE KEY UPDATE
    `sessions`.`agent` = IF(`sessions`.`agent` = '', VALUES(`agent`), `sessions`.`agent`),
    `sessions`.`work_dir` = IF(`sessions`.`work_dir` = '', VALUES(`work_dir`), `sessions`.`work_dir`),
    `sessions`.`created_at` = LEAST(`sessions`.`created_at`, VALUES(`created_at`)),
    `sessions`.`last_seen_at` = GREATEST(`sessions`.`last_seen_at`, VALUES(`last_seen_at`));

-- 2) 按 llm_usage_logs 的会话归属回填：首条非内部调用优先，session_id 缺失回退最早非空值；
--    空字段不覆盖先前写入值，created_at/last_seen_at 分别取更早/更晚值。parent_session_id 历史
--    请求未采集，保持为空。
INSERT INTO `sessions` (`session_key`, `session_id`, `parent_session_id`, `api_key_id`, `user_id`, `group_id`, `agent`, `work_dir`, `created_at`, `last_seen_at`)
SELECT o.`session_key`,
       COALESCE(NULLIF(o.`session_id`, ''), fb.`session_id`, ''),
       '', o.`api_key_id`, o.`user_id`, o.`group_id`, o.`agent`, '',
       o.`first_created`, o.`last_created`
FROM (
    SELECT `session_key`, `session_id`, `api_key_id`, `user_id`, `group_id`, `agent`,
           MIN(`created_at`) OVER (PARTITION BY `session_key`) AS `first_created`,
           MAX(`created_at`) OVER (PARTITION BY `session_key`) AS `last_created`,
           ROW_NUMBER() OVER (PARTITION BY `session_key` ORDER BY CASE WHEN `api_key_id` <> 0 THEN 0 ELSE 1 END, `created_at`, `id`) AS `rn`
    FROM `llm_usage_logs`
    WHERE `session_key` <> ''
) AS o
LEFT JOIN (
    SELECT `session_key`, `session_id`,
           ROW_NUMBER() OVER (PARTITION BY `session_key` ORDER BY `created_at`, `id`) AS `rn`
    FROM `llm_usage_logs`
    WHERE `session_key` <> '' AND `session_id` <> ''
) AS fb ON fb.`session_key` = o.`session_key` AND fb.`rn` = 1
WHERE o.`rn` = 1
ON DUPLICATE KEY UPDATE
    `sessions`.`session_id` = IF(`sessions`.`session_id` = '', VALUES(`session_id`), `sessions`.`session_id`),
    `sessions`.`api_key_id` = IF(`sessions`.`api_key_id` = 0, VALUES(`api_key_id`), `sessions`.`api_key_id`),
    `sessions`.`user_id` = IF(`sessions`.`user_id` = 0, VALUES(`user_id`), `sessions`.`user_id`),
    `sessions`.`group_id` = IF(`sessions`.`group_id` = 0, VALUES(`group_id`), `sessions`.`group_id`),
    `sessions`.`agent` = IF(`sessions`.`agent` = '', VALUES(`agent`), `sessions`.`agent`),
    `sessions`.`created_at` = LEAST(`sessions`.`created_at`, VALUES(`created_at`)),
    `sessions`.`last_seen_at` = GREATEST(`sessions`.`last_seen_at`, VALUES(`last_seen_at`));

-- 3) 旧表数据已并入 sessions，删除旧表。
DROP TABLE IF EXISTS `session_workdirs`;
