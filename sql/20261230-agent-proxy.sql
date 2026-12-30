-- Tencent Cloud AIGate 增量 DDL：Agent HTTPS 透明代理的 settings 主机规则与 CA 材料列
-- （proxy_hosts、proxy_ca_cert、proxy_ca_key）。仅用于升级已存在的数据库；
-- 全新安装请导入 sql/init.sql。执行：mysql -u... -p <db> < sql/20261230-agent-proxy.sql
-- 幂等性：加列 ALTER 不可重复执行。
ALTER TABLE `settings`
  ADD COLUMN `proxy_hosts` TEXT NOT NULL DEFAULT ('');

ALTER TABLE `settings`
  ADD COLUMN `proxy_ca_cert` TEXT NOT NULL DEFAULT ('');

ALTER TABLE `settings`
  ADD COLUMN `proxy_ca_key` TEXT NOT NULL DEFAULT ('');
