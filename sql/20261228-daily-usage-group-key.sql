-- ---------------------------------------------------------------------------
-- 日用量汇总唯一键纳入 group_id（5 列 → 6 列）。
--
-- 升级脚本：仅用于已部署、且 daily_usage_summaries.uk_daily_usage 仍是 5 列唯一键的
-- MySQL 实例（group_id 列已由 0.3.0 的 sql/init.sql 提供）。全新安装只导入
-- sql/init.sql（它已包含 6 列唯一键），不要跑本脚本。
-- 执行方式：mysql -u... -p dbname < sql/20261228-daily-usage-group-key.sql
--
-- 为什么必须执行：不换键时，用户/密钥当天换组后的新用量仍会并入首个分组的汇总行；
-- 价目纠错应用成本增量时按 6 列 WHERE 找不到行，会主动报 "daily summary not found"。
--
-- 存量数据：旧 5 列唯一键保证每个 (date, user_id, api_key_id, provider_model_id,
-- service_model_id) 组合最多一行，加上 group_id 后不可能产生重复键，因此无需先按
-- group 拆分已有汇总行。旧行的 group_id 保持原值（历史分组归属不变）；如需把历史
-- 汇总改挂到当前分组，请自行依据 llm_usage_logs 回填后再启动新版本。
--
-- 幂等性：MySQL 8 不支持 DROP INDEX IF EXISTS / ADD UNIQUE KEY IF NOT EXISTS，本文件
-- **不可重复执行**——第二次执行会以 "Can't DROP 'uk_daily_usage'" 或
-- "Duplicate key name" 失败；这是刻意的，避免静默跳过漏建。DROP + ADD 放在一条
-- ALTER TABLE 里（MySQL 8.0 DDL 原子执行），不会留下唯一键缺失的中间状态。
-- ---------------------------------------------------------------------------

ALTER TABLE `daily_usage_summaries`
    DROP INDEX `uk_daily_usage`,
    ADD UNIQUE KEY `uk_daily_usage` (`date`, `user_id`, `api_key_id`, `provider_model_id`, `service_model_id`, `group_id`);
