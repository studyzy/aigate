-- Tencent Cloud AIGate 增量 DDL：会话识别规则列 settings.session_identify_rules。仅用于升级已存在的数据库；
-- 全新安装请导入 sql/init.sql。执行：mysql -u... -p <db> < sql/20261230-session-identify.sql
-- 幂等性：加列 ALTER 不可重复执行。
ALTER TABLE `settings`
  ADD COLUMN `session_identify_rules` TEXT NOT NULL DEFAULT ('');
