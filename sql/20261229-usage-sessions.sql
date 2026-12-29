-- Tencent Cloud AIGate 增量 DDL：用量页会话明细（明细行 session_key / session_id 字段 + 索引）。
-- 仅用于【升级已存在的数据库】，全新安装请只导入 sql/init.sql（它已包含全部列与索引）。
--
-- 执行方式：mysql -u... -p dbname < sql/20261229-usage-sessions.sql
-- 幂等性：MySQL 8 不支持 ADD COLUMN IF NOT EXISTS，本文件**不可重复执行**，
--         重复执行会以 "Duplicate column name" 或 "Duplicate key name" 失败——这是刻意的，避免静默跳过漏建。
-- 发布顺序：先执行本脚本，再升级二进制；旧二进制兼容带默认值的新增列。

-- ---------------------------------------------------------------------------
-- 用量明细：记录会话分组键与原始会话标识
-- 高流量明细表加列不带 AFTER 位置子句（可用 INSTANT 在线加列）
-- ---------------------------------------------------------------------------
ALTER TABLE `llm_usage_logs`
    ADD COLUMN `session_key` VARCHAR(64) NOT NULL DEFAULT ''
        COMMENT 'session grouping key (64-hex), empty when no session',
    ADD COLUMN `session_id` VARCHAR(128) NOT NULL DEFAULT ''
        COMMENT 'sanitized raw session id (e.g. X-Conversation-ID) for display';

ALTER TABLE `llm_usage_logs`
    ADD KEY `idx_llm_usage_logs_session_key` (`session_key`);
