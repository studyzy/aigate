-- ---------------------------------------------------------------------------
-- OpenAPI 型 MCP 服务器增量 DDL：
-- mcp_servers 增加 spec_path / base_url / source 三列（列顺序与 sql/init.sql 一致，
-- 位于 transport 之后、url 之前），使网关能从本地或 http(s) 形式的 OpenAPI 规格
-- 生成按组工具，并区分清单同步（manifest）与管理面手建（manual）的行来源。
--
-- 升级脚本：仅适用于已部署、尚未包含上述三列的 MySQL 实例；SQLite 由启动时
-- AutoMigrate 补齐，不存在 SQLite 增量迁移脚本。
-- 全新安装请只导入 sql/init.sql（它已包含全部结构与索引），不得执行本脚本。
-- 执行方式：mysql -u... -p <db> < sql/20261228-mcp-openapi.sql
-- 幂等性：非幂等。MySQL 8 的 ADD COLUMN 没有 IF NOT EXISTS；重复执行会因列已存在而报错。
-- ---------------------------------------------------------------------------

ALTER TABLE `mcp_servers`
    ADD COLUMN `spec_path` VARCHAR(512) NOT NULL DEFAULT '' AFTER `transport`,
    ADD COLUMN `base_url`  VARCHAR(512) NOT NULL DEFAULT '' AFTER `spec_path`,
    ADD COLUMN `source`    VARCHAR(16)  NOT NULL DEFAULT 'manual' AFTER `base_url`;
