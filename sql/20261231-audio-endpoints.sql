-- Tencent Cloud AIGate 增量 DDL：ai_model_prices 增加音频端点 5 个基础价列；
-- llm_usage_logs 增加音频计量 4 列（输入字符数、输入/输出音频 token、输入音频秒）。
-- 仅用于升级已存在的数据库；
-- 全新安装请导入 sql/init.sql。执行：mysql -u... -p <db> < sql/20261231-audio-endpoints.sql
-- 幂等性：加列 ALTER 不可重复执行。
ALTER TABLE `ai_model_prices`
  ADD COLUMN `base_input_character_nanos` BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN `base_input_audio_nanos` BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN `base_output_audio_nanos` BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN `base_input_second_nanos` BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN `base_output_second_nanos` BIGINT NOT NULL DEFAULT 0;
-- llm_usage_logs 是高流量表：不加 AFTER 位置子句，让 MySQL 8 可在表尾 INSTANT 加列。
ALTER TABLE `llm_usage_logs`
  ADD COLUMN `input_characters` INT NOT NULL DEFAULT 0,
  ADD COLUMN `prompt_audio_tokens` INT NOT NULL DEFAULT 0,
  ADD COLUMN `completion_audio_tokens` INT NOT NULL DEFAULT 0,
  ADD COLUMN `input_audio_seconds` DOUBLE NOT NULL DEFAULT 0;
