-- Tencent Cloud AIGate 增量 DDL：llm_usage_logs 配额窗口 SUM 覆盖复合索引（4 个）。
-- 仅用于【升级已存在的数据库】，全新安装请只导入 sql/init.sql（它已包含全部索引）。
--
-- 执行方式：mysql -u... -p dbname < sql/20261231-quota-sum-indexes.sql
-- 执行前确认：llm_usage_logs 上不存在 idx_llm_usage_quota_* 同名索引（全新安装的库已包含，切勿重复执行）。
-- 幂等性：MySQL 8 不支持 ADD INDEX IF NOT EXISTS，本文件**不可重复执行**，
--         重复执行会以 Duplicate key name 失败——这是刻意的，避免静默跳过漏建。
-- 说明：覆盖索引包含 (作用域列, count_toward_quota, created_at, total_tokens)，
--       使配额窗口 SUM(total_tokens) 查询无需回表；保留原有单列索引不删除。

ALTER TABLE `llm_usage_logs`
    ADD KEY `idx_llm_usage_quota_api_key` (`api_key_id`, `count_toward_quota`, `created_at`, `total_tokens`),
    ADD KEY `idx_llm_usage_quota_user` (`user_id`, `count_toward_quota`, `created_at`, `total_tokens`),
    ADD KEY `idx_llm_usage_quota_group` (`group_id`, `count_toward_quota`, `created_at`, `total_tokens`),
    ADD KEY `idx_llm_usage_quota_provider_model` (`provider_model_id`, `count_toward_quota`, `created_at`, `total_tokens`);
