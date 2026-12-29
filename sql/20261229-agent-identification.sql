-- Tencent Cloud AIGate 增量 DDL：Agent 识别规则列 settings.agent_identify_rules 与图标配置表 agent_profiles。
-- 仅用于升级已存在的数据库；全新安装请导入 sql/init.sql。
-- 执行：mysql -u... -p <db> < sql/20261229-agent-identification.sql
-- 幂等性：建表使用 IF NOT EXISTS，但加列的 ALTER 不可重复执行（重复会以 Duplicate column name 失败，为刻意行为）。
-- 发布顺序：先执行本脚本，再升级二进制。
ALTER TABLE `settings`
  ADD COLUMN `agent_identify_rules` TEXT NOT NULL DEFAULT ('') AFTER `agent_ua_rules`;

CREATE TABLE IF NOT EXISTS `agent_profiles` (
    `name`       VARCHAR(64) NOT NULL,
    `icon`       TEXT        NOT NULL,
    `updated_at` DATETIME(3) NOT NULL,
    PRIMARY KEY (`name`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;
