-- 删除路由候选边的作用域字段；升级需先停旧版本再执行本脚本。
ALTER TABLE `ai_model_targets`
  DROP INDEX `uk_ai_model_targets`,
  DROP INDEX `idx_ai_model_targets_scope_id`,
  DROP COLUMN `scope`,
  DROP COLUMN `scope_id`;
ALTER TABLE `ai_model_targets`
  ADD UNIQUE KEY `uk_ai_model_targets` (`router_id`, `upstream_id`, `deleted_at`);
