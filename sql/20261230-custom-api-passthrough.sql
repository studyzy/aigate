-- Tencent Cloud AIGate 增量 DDL：ai_model_prices 增加自定义计价列 pricing_mode、
-- unit_price_nanos、usage_field、usage_aggregate；llm_usage_logs 增加计费数量列 usage_quantity。
-- 仅用于升级已存在的数据库；
-- 全新安装请导入 sql/init.sql。执行：mysql -u... -p <db> < sql/20261230-custom-api-passthrough.sql
-- 幂等性：加列 ALTER 不可重复执行。
ALTER TABLE `ai_model_prices`
  ADD COLUMN `pricing_mode` VARCHAR(16) NOT NULL DEFAULT '' AFTER `base_cache_write_nanos`,
  ADD COLUMN `unit_price_nanos` BIGINT NOT NULL DEFAULT 0 AFTER `pricing_mode`,
  ADD COLUMN `usage_field` VARCHAR(255) NOT NULL DEFAULT '' AFTER `unit_price_nanos`,
  ADD COLUMN `usage_aggregate` VARCHAR(16) NOT NULL DEFAULT '' AFTER `usage_field`;
-- llm_usage_logs 是高流量表：不加 AFTER 位置子句，让 MySQL 8 可在表尾 INSTANT 加列。
ALTER TABLE `llm_usage_logs`
  ADD COLUMN `usage_quantity` BIGINT NOT NULL DEFAULT 0;
