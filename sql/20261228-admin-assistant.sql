-- ---------------------------------------------------------------------------
-- 管理助手增量 DDL（仅 MySQL）：6 张表 assistant_config / assistant_sessions /
-- assistant_runs / assistant_session_events / assistant_run_events / assistant_approvals。
-- 全新安装请只导入 sql/init.sql（它已包含全部结构与索引）。
--
-- 升级脚本：仅适用于已部署、尚未包含上述表的 MySQL 实例。
-- 执行方式：mysql -u... -p <db> < sql/20261228-admin-assistant.sql
-- 幂等性：非幂等。本文件使用不带 IF NOT EXISTS 的 CREATE TABLE；重复执行会因表已存在而报错。
-- 发布顺序：先执行本脚本，再升级二进制；旧二进制不读写这些表，兼容。
-- ---------------------------------------------------------------------------

-- 管理助手全局配置（单行 id=1，无软删除）；internal_key_enc 为内部专用密钥的密文（只写）。
CREATE TABLE `assistant_config` (
    `id`                        BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `enabled`                   TINYINT(1)      NOT NULL DEFAULT 0,
    `service_model_id`          BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `reviewer_service_model_id` BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `risk_threshold`            INT             NOT NULL DEFAULT 80,
    `approval_timeout_seconds`  INT             NOT NULL DEFAULT 600,
    `internal_key_id`           BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `internal_key_enc`          MEDIUMTEXT      NOT NULL,
    `updated_by`                BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `version`                   INT             NOT NULL DEFAULT 0,
    `created_at`                DATETIME(3)     NOT NULL,
    `updated_at`                DATETIME(3)     NOT NULL,
    PRIMARY KEY (`id`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

-- 管理助手会话（软删除）；state 为脱敏后的会话状态 JSON。
CREATE TABLE `assistant_sessions` (
    `id`            VARCHAR(64)     NOT NULL,
    `admin_user_id` BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `title`         VARCHAR(191)    NOT NULL DEFAULT '',
    `mode`          VARCHAR(16)     NOT NULL DEFAULT '',
    `state`         MEDIUMTEXT      NOT NULL,
    `active_run_id` VARCHAR(64)     NOT NULL DEFAULT '',
    `created_at`    DATETIME(3)     NOT NULL,
    `updated_at`    DATETIME(3)     NOT NULL,
    `deleted_at`    DATETIME(3)     NOT NULL DEFAULT '1970-01-01 00:00:00.000',
    PRIMARY KEY (`id`),
    KEY `idx_assistant_sessions_admin_user_deleted_at` (`admin_user_id`, `deleted_at`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

-- 管理助手运行；每 session 至多一个活跃运行由 assistant_sessions.active_run_id 条件更新保证。
CREATE TABLE `assistant_runs` (
    `id`               VARCHAR(64)     NOT NULL,
    `session_id`       VARCHAR(64)     NOT NULL DEFAULT '',
    `admin_user_id`    BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `mode_snapshot`    VARCHAR(16)     NOT NULL DEFAULT '',
    `request_id`       VARCHAR(64)     NOT NULL DEFAULT '',
    `status`           VARCHAR(16)     NOT NULL DEFAULT '',
    `instance_id`      VARCHAR(128)    NOT NULL DEFAULT '',
    `lease_until`      DATETIME(3)     NULL DEFAULT NULL,
    `cancel_requested` TINYINT(1)      NOT NULL DEFAULT 0,
    `error_code`       VARCHAR(64)     NOT NULL DEFAULT '',
    `error_message`    VARCHAR(512)    NOT NULL DEFAULT '',
    `started_at`       DATETIME(3)     NOT NULL,
    `ended_at`         DATETIME(3)     NULL DEFAULT NULL,
    PRIMARY KEY (`id`),
    KEY `idx_assistant_runs_session_started_at` (`session_id`, `started_at`),
    KEY `idx_assistant_runs_status_lease_until` (`status`, `lease_until`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

-- 管理助手会话事件（只存完整有效、脱敏后的事件 JSON）；按 session_id 读取并裁剪最旧行。
CREATE TABLE `assistant_session_events` (
    `id`         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `session_id` VARCHAR(64)     NOT NULL DEFAULT '',
    `event`      MEDIUMTEXT      NOT NULL,
    `created_at` DATETIME(3)     NOT NULL,
    PRIMARY KEY (`id`),
    KEY `idx_assistant_session_events_session_id` (`session_id`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

-- 管理助手运行事件（SSE 重连回放；一次性明文事件不入表），(run_id, seq) 唯一。
CREATE TABLE `assistant_run_events` (
    `id`         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `run_id`     VARCHAR(64)     NOT NULL DEFAULT '',
    `seq`        BIGINT          NOT NULL DEFAULT 0,
    `payload`    MEDIUMTEXT      NOT NULL,
    `created_at` DATETIME(3)     NOT NULL,
    PRIMARY KEY (`id`),
    UNIQUE KEY `uk_assistant_run_events_run_id_seq` (`run_id`, `seq`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;

-- 管理助手工具审批；arguments_enc 仅待执行期间保存密文，转终态时立即清空。
CREATE TABLE `assistant_approvals` (
    `id`            VARCHAR(64)     NOT NULL,
    `session_id`    VARCHAR(64)     NOT NULL DEFAULT '',
    `run_id`        VARCHAR(64)     NOT NULL DEFAULT '',
    `admin_user_id` BIGINT UNSIGNED NOT NULL DEFAULT 0,
    `tool_call_id`  VARCHAR(128)    NOT NULL DEFAULT '',
    `tool_name`     VARCHAR(128)    NOT NULL DEFAULT '',
    `operation`     VARCHAR(255)    NOT NULL DEFAULT '',
    `args_sha256`   CHAR(64)        NOT NULL DEFAULT '',
    `arguments_enc` LONGTEXT        NOT NULL,
    `mode_snapshot` VARCHAR(16)     NOT NULL DEFAULT '',
    `status`        VARCHAR(16)     NOT NULL DEFAULT '',
    `risk_score`    INT             NOT NULL DEFAULT 0,
    `risk_level`    VARCHAR(16)     NOT NULL DEFAULT '',
    `reason`        VARCHAR(512)    NOT NULL DEFAULT '',
    `decided_by`    VARCHAR(32)     NOT NULL DEFAULT '',
    `http_status`   INT             NOT NULL DEFAULT 0,
    `created_at`    DATETIME(3)     NOT NULL,
    `decided_at`    DATETIME(3)     NULL DEFAULT NULL,
    `executed_at`   DATETIME(3)     NULL DEFAULT NULL,
    `expires_at`    DATETIME(3)     NOT NULL,
    PRIMARY KEY (`id`),
    KEY `idx_assistant_approvals_admin_status_expires` (`admin_user_id`, `status`, `expires_at`),
    KEY `idx_assistant_approvals_session_status` (`session_id`, `status`),
    KEY `idx_assistant_approvals_expires_at` (`expires_at`),
    KEY `idx_assistant_approvals_run_id` (`run_id`)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_unicode_ci;
