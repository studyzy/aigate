-- ---------------------------------------------------------------------------
-- 配置迁至 YAML 后删除 settings 表旧列（一次性升级脚本）。
-- 说明：smtp_* / public_base_url / oidc_* 共 12 项配置已迁到 YAML 的
-- `oidc` 节、`email` 节与 `server.public-base-url` 键（flag / AIGATE_* 环境变量
-- 同样可用）。仅用于升级已存在库；不可重复执行（重复执行会因列已不存在而报错）；
-- 全新安装请只导入 sql/init.sql（已不含这 12 列）。
-- 执行前请先把旧设置页里的 OIDC / SMTP / public_base_url 配置迁到 YAML 或环境变量；
-- 否则这些配置会随删列丢失（启用 OIDC 需 oidc.enabled / issuer-url / client-id /
-- client-secret 齐全，public_base_url 对应 server.public-base-url）。
-- 执行方式：mysql -u... -p <db> < sql/20261231-remove-config-columns.sql
-- ---------------------------------------------------------------------------

ALTER TABLE `settings` DROP COLUMN smtp_host, DROP COLUMN smtp_port, DROP COLUMN smtp_username, DROP COLUMN smtp_password, DROP COLUMN smtp_from, DROP COLUMN smtp_security, DROP COLUMN public_base_url, DROP COLUMN oidc_enabled, DROP COLUMN oidc_issuer_url, DROP COLUMN oidc_client_id, DROP COLUMN oidc_client_secret, DROP COLUMN oidc_display_name;
