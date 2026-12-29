-- Tencent Cloud AIGate 增量 DDL：工作目录规则列 settings.agent_workdir_rules、
-- llm_usage_logs.work_dir 列与 session_workdirs 表。仅用于升级已存在的数据库；
-- 全新安装请导入 sql/init.sql。执行：mysql -u... -p <db> < sql/20261230-agent-workdir.sql
-- 幂等性：建表使用 IF NOT EXISTS；加列 ALTER 不可重复执行。
ALTER TABLE `llm_usage_logs`
  ADD COLUMN `work_dir` VARCHAR(512) NOT NULL DEFAULT '';

ALTER TABLE `settings`
  ADD COLUMN `agent_workdir_rules` TEXT NOT NULL DEFAULT ('');

CREATE TABLE IF NOT EXISTS `session_workdirs` (
    `session_key` VARCHAR(64)  NOT NULL,
    `work_dir`    VARCHAR(512) NOT NULL DEFAULT '',
    `agent`       VARCHAR(64)  NOT NULL DEFAULT '',
    `created_at`  DATETIME(3)  NOT NULL,
    `updated_at`  DATETIME(3)  NOT NULL,
    PRIMARY KEY (`session_key`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;
