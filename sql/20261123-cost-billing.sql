-- Tencent Cloud AIGate 增量 DDL：按金额计费（cost billing）。
-- 仅用于【升级已存在的数据库】，全新安装请只导入 sql/init.sql（它已包含全部列与新表）。
--
-- 执行方式：mysql -u... -p dbname < sql/20261123-cost-billing.sql
-- 幂等性：MySQL 8 不支持 ADD COLUMN IF NOT EXISTS，本文件**不可重复执行**，
--         重复执行会以 "Duplicate column name" 失败——这是刻意的，避免静默跳过漏建。
-- 本文件包含两部分：
--   1) 五张新表的 CREATE TABLE IF NOT EXISTS（可安全重复执行，不改写已有表）；
--   2) 既有表的 ADD COLUMN（不可重复执行）。
-- 全新安装只导 init.sql 即可，无需执行本文件。
-- 本文件属于 0.1.0→0.2.0 按序升级窗口：建表段按当前价目/费率结构维护，但下方
-- ALTER 段仍作用于当时的 ai_models 表（0.3.0 才改名 ai_model），不要按当前 init.sql 改写。
-- 已执行过本文件旧版（ai_model_prices 为 peak/offpeak_*_micros 形态）的实例，
-- CREATE TABLE IF NOT EXISTS 不会改写旧表：需先按 init.sql 人工补齐
-- provider_model_id 与四个 base_*_nanos 列、移除 peak/offpeak_*_micros 列并调整唯一键，
-- 再执行本文件其余语句；否则价目读写仍会报 Unknown column。
--
-- ---------------------------------------------------------------------------
-- 1) 新增表：按金额计费的价目/费率/纠错表与日历、汇率表
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS `ai_model_prices` (
    `id`                      BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `provider_model_id`       BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `currency`                VARCHAR(3)      NOT NULL DEFAULT '',
    `effective_at`            DATETIME(3)     NOT NULL,
    `peak_hours`              TEXT            NOT NULL,
    `base_input_nanos`        BIGINT          NOT NULL DEFAULT 0,
    `base_output_nanos`       BIGINT          NOT NULL DEFAULT 0,
    `base_cache_read_nanos`   BIGINT          NOT NULL DEFAULT 0,
    `base_cache_write_nanos`  BIGINT          NOT NULL DEFAULT 0,
    `base_input_character_nanos` BIGINT       NOT NULL DEFAULT 0,
    `base_input_audio_nanos`     BIGINT       NOT NULL DEFAULT 0,
    `base_output_audio_nanos`    BIGINT       NOT NULL DEFAULT 0,
    `base_input_second_nanos`    BIGINT       NOT NULL DEFAULT 0,
    `base_output_second_nanos`   BIGINT       NOT NULL DEFAULT 0,
    `pricing_mode`            VARCHAR(16)     NOT NULL DEFAULT '',
    `unit_price_nanos`        BIGINT          NOT NULL DEFAULT 0,
    `usage_field`             VARCHAR(255)    NOT NULL DEFAULT '',
    `usage_aggregate`         VARCHAR(16)     NOT NULL DEFAULT '',
    `created_at`              DATETIME(3)     NOT NULL,
    PRIMARY KEY (`id`),
    UNIQUE KEY `uk_ai_model_prices_effective` (`provider_model_id`, `effective_at`),
    KEY `idx_ai_model_prices_provider_model_id` (`provider_model_id`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS `ai_model_price_rates` (
    `id`                 BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `price_id`           BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `component`          VARCHAR(16)     NOT NULL,
    `period`             VARCHAR(16)     NOT NULL DEFAULT '',
    `context_min_tokens` BIGINT          NOT NULL DEFAULT 0,
    `amount_nanos`       BIGINT          NOT NULL DEFAULT 0,
    PRIMARY KEY (`id`),
    UNIQUE KEY `uk_ai_model_price_rates_combo` (`price_id`, `component`, `period`, `context_min_tokens`),
    KEY `idx_ai_model_price_rates_price_id` (`price_id`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS `ai_model_price_corrections` (
    `id`                     BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `price_id`               BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `provider_model_id`      BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `before_json`            TEXT            NOT NULL,
    `after_json`             TEXT            NOT NULL,
    `affected_usage_count`   BIGINT          NOT NULL DEFAULT 0,
    `skipped_upstream_count` BIGINT          NOT NULL DEFAULT 0,
    `corrected_at`           DATETIME(3)     NOT NULL,
    PRIMARY KEY (`id`),
    KEY `idx_ai_model_price_corrections_price_id` (`price_id`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS `billing_calendar` (
    `date`       DATE        NOT NULL,
    `is_workday` TINYINT(1)  NOT NULL DEFAULT 1,
    `note`       VARCHAR(128) NOT NULL DEFAULT '',
    `updated_at` DATETIME(3) NOT NULL,
    PRIMARY KEY (`date`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS `currency_rates` (
    `id`            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `from_currency` VARCHAR(3)      NOT NULL,
    `to_currency`   VARCHAR(3)      NOT NULL,
    `effective_at`  DATETIME(3)     NOT NULL,
    `rate_micros`   BIGINT          NOT NULL,
    `created_at`    DATETIME(3)     NOT NULL,
    PRIMARY KEY (`id`),
    UNIQUE KEY `uk_currency_rates_effective` (`from_currency`, `to_currency`, `effective_at`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

-- ---------------------------------------------------------------------------
-- 2) 既有表加列（本段不可重复执行）
-- ---------------------------------------------------------------------------

ALTER TABLE `ai_models`
    ADD COLUMN `currency`             VARCHAR(3) NOT NULL DEFAULT '' AFTER `user_key_required`,
    ADD COLUMN `enable_peak_pricing`  TINYINT(1) NOT NULL DEFAULT 0   AFTER `currency`,
    ADD COLUMN `use_upstream_cost`    TINYINT(1) NOT NULL DEFAULT 1   AFTER `enable_peak_pricing`;

-- llm_usage_logs 是高流量表：不加 AFTER 位置子句，让 MySQL 8 可在表尾 INSTANT 加列。
ALTER TABLE `llm_usage_logs`
    ADD COLUMN `cost_vendor_nanos`    BIGINT          NOT NULL DEFAULT 0,
    ADD COLUMN `cost_platform_nanos`  BIGINT          NOT NULL DEFAULT 0,
    ADD COLUMN `price_id`             BIGINT UNSIGNED NOT NULL DEFAULT 0,
    ADD COLUMN `pricing_period`       VARCHAR(16)     NOT NULL DEFAULT '',
    ADD COLUMN `pricing_source`       VARCHAR(16)     NOT NULL DEFAULT '',
    ADD COLUMN `fx_rate_micros`       BIGINT          NOT NULL DEFAULT 0;

ALTER TABLE `llm_usage_logs`
    ADD KEY `idx_llm_usage_logs_price_id` (`price_id`);

ALTER TABLE `daily_usage_summaries`
    ADD COLUMN `cost_vendor_nanos`   BIGINT     NOT NULL DEFAULT 0 AFTER `request_count`,
    ADD COLUMN `cost_platform_nanos` BIGINT     NOT NULL DEFAULT 0 AFTER `cost_vendor_nanos`,
    ADD COLUMN `currency`            VARCHAR(3) NOT NULL DEFAULT '' AFTER `cost_platform_nanos`;

ALTER TABLE `settings`
    ADD COLUMN `platform_currency` VARCHAR(3) NOT NULL DEFAULT 'CNY' AFTER `user_key_limit`;

-- Existing settings row was created before the column existed: backfill the settlement currency.
UPDATE `settings` SET `platform_currency` = 'CNY' WHERE `platform_currency` = '';
