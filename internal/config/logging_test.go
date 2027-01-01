//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

package config_test

import (
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/config"
)

// clearLoggingEnv 显式清空 9 个日志配置环境变量，避免外部 env 干扰默认值与用例断言。
func clearLoggingEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"AIGATE_LOG_LEVEL",
		"AIGATE_LOG_FORMAT",
		"AIGATE_LOG_FILE",
		"AIGATE_LOG_CONSOLE",
		"AIGATE_LOG_ADD_SOURCE",
		"AIGATE_LOG_MAX_SIZE_MB",
		"AIGATE_LOG_MAX_BACKUPS",
		"AIGATE_LOG_MAX_AGE_DAYS",
		"AIGATE_LOG_SLOW_SQL_THRESHOLD_MS",
	} {
		t.Setenv(key, "")
	}
}

// 日志 9 项配置的默认值：info / text / 空 / console=true / add-source=true / 100 / 3 / 0 / 200。
func TestLoad_LoggingDefaults(t *testing.T) {
	clearLoggingEnv(t)
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatalf("Load(nil) err = %v", err)
	}
	if cfg.LogLevel != "info" || cfg.LogFormat != "text" || cfg.LogFile != "" ||
		!cfg.LogConsole || !cfg.LogAddSource || cfg.LogMaxSizeMB != 100 ||
		cfg.LogMaxBackups != 3 || cfg.LogMaxAgeDays != 0 || cfg.LogSlowSQLThresholdMS != 200 {
		t.Fatalf("日志配置默认值不符：%+v", cfg)
	}
}

// 日志 9 项配置遵循 flag > env > YAML > 默认值，合法值逐级覆盖生效。
func TestLoad_LoggingPrecedence(t *testing.T) {
	clearLoggingEnv(t)
	path := writeYAML(t, strings.Join([]string{
		"logging:",
		"  level: debug",
		"  format: json",
		"  file: /yaml/aigate.log",
		"  console: false",
		"  add-source: false",
		"  max-size-mb: 10",
		"  max-backups: 2",
		"  max-age-days: 30",
		"  slow-sql-threshold-ms: 150",
		"",
	}, "\n"))

	cfg, err := config.Load([]string{"-config", path})
	if err != nil {
		t.Fatalf("Load(yaml) err = %v", err)
	}
	if cfg.LogLevel != "debug" || cfg.LogFormat != "json" || cfg.LogFile != "/yaml/aigate.log" ||
		cfg.LogConsole || cfg.LogAddSource || cfg.LogMaxSizeMB != 10 ||
		cfg.LogMaxBackups != 2 || cfg.LogMaxAgeDays != 30 || cfg.LogSlowSQLThresholdMS != 150 {
		t.Fatalf("YAML 日志配置未生效：%+v", cfg)
	}

	t.Setenv("AIGATE_LOG_LEVEL", "warn")
	t.Setenv("AIGATE_LOG_FORMAT", "text")
	t.Setenv("AIGATE_LOG_FILE", "/env/aigate.log")
	t.Setenv("AIGATE_LOG_CONSOLE", "true")
	t.Setenv("AIGATE_LOG_ADD_SOURCE", "true")
	t.Setenv("AIGATE_LOG_MAX_SIZE_MB", "20")
	t.Setenv("AIGATE_LOG_MAX_BACKUPS", "4")
	t.Setenv("AIGATE_LOG_MAX_AGE_DAYS", "7")
	t.Setenv("AIGATE_LOG_SLOW_SQL_THRESHOLD_MS", "250")
	cfg, err = config.Load([]string{"-config", path})
	if err != nil {
		t.Fatalf("Load(env over yaml) err = %v", err)
	}
	if cfg.LogLevel != "warn" || cfg.LogFormat != "text" || cfg.LogFile != "/env/aigate.log" ||
		!cfg.LogConsole || !cfg.LogAddSource || cfg.LogMaxSizeMB != 20 ||
		cfg.LogMaxBackups != 4 || cfg.LogMaxAgeDays != 7 || cfg.LogSlowSQLThresholdMS != 250 {
		t.Fatalf("env 日志配置未覆盖 YAML：%+v", cfg)
	}

	cfg, err = config.Load([]string{
		"-config", path,
		"-log-level", "error",
		"-log-format", "json",
		"-log-file", "/flag/aigate.log",
		"-log-console=false",
		"-log-add-source=false",
		"-log-max-size-mb", "5",
		"-log-max-backups", "1",
		"-log-max-age-days", "0",
		"-log-slow-sql-threshold-ms", "350",
	})
	if err != nil {
		t.Fatalf("Load(flag over env) err = %v", err)
	}
	if cfg.LogLevel != "error" || cfg.LogFormat != "json" || cfg.LogFile != "/flag/aigate.log" ||
		cfg.LogConsole || cfg.LogAddSource || cfg.LogMaxSizeMB != 5 ||
		cfg.LogMaxBackups != 1 || cfg.LogMaxAgeDays != 0 || cfg.LogSlowSQLThresholdMS != 350 {
		t.Fatalf("flag 日志配置未覆盖 env：%+v", cfg)
	}
}

// 非法日志配置（flag）一律启动期拒绝，错误文案点名对应配置项。
func TestLoad_LoggingInvalidFlags(t *testing.T) {
	clearLoggingEnv(t)
	cases := []struct {
		name    string
		args    []string
		wantSub string
	}{
		{"uppercase level", []string{"-log-level", "DEBUG"}, "log-level"},
		{"unknown level", []string{"-log-level", "warning"}, "log-level"},
		{"empty level", []string{"-log-level", ""}, "log-level"},
		{"unknown format", []string{"-log-format", "yaml"}, "log-format"},
		{"uppercase format", []string{"-log-format", "JSON"}, "log-format"},
		{"blank file", []string{"-log-file", "   "}, "log-file"},
		{"console false without file", []string{"-log-console=false"}, "log-console"},
		{"negative max size", []string{"-log-max-size-mb", "-1"}, "log-max-size-mb"},
		{"max size above bound", []string{"-log-max-size-mb", "10241"}, "log-max-size-mb"},
		{"negative max backups", []string{"-log-max-backups", "-1"}, "log-max-backups"},
		{"max backups above bound", []string{"-log-max-backups", "101"}, "log-max-backups"},
		{"negative max age", []string{"-log-max-age-days", "-1"}, "log-max-age-days"},
		{"max age above bound", []string{"-log-max-age-days", "3651"}, "log-max-age-days"},
		{"negative slow sql threshold", []string{"-log-slow-sql-threshold-ms", "-1"}, "log-slow-sql-threshold-ms"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.Load(tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Load(%v) err = %v, want substring %q", tc.args, err, tc.wantSub)
			}
		})
	}
}

// 非法日志配置（env）同样启动期拒绝；类型错误由环境变量严格校验路径拒绝。
func TestLoad_LoggingInvalidEnv(t *testing.T) {
	cases := []struct {
		name    string
		key     string
		value   string
		wantSub string
	}{
		{"uppercase level", "AIGATE_LOG_LEVEL", "DEBUG", "log-level"},
		{"unknown level", "AIGATE_LOG_LEVEL", "warning", "log-level"},
		{"unknown format", "AIGATE_LOG_FORMAT", "yaml", "log-format"},
		{"blank file", "AIGATE_LOG_FILE", "   ", "log-file"},
		{"console false without file", "AIGATE_LOG_CONSOLE", "false", "log-console"},
		{"negative max size", "AIGATE_LOG_MAX_SIZE_MB", "-1", "log-max-size-mb"},
		{"max size above bound", "AIGATE_LOG_MAX_SIZE_MB", "10241", "log-max-size-mb"},
		{"non-integer max size", "AIGATE_LOG_MAX_SIZE_MB", "abc", "AIGATE_LOG_MAX_SIZE_MB"},
		{"max backups above bound", "AIGATE_LOG_MAX_BACKUPS", "101", "log-max-backups"},
		{"max age above bound", "AIGATE_LOG_MAX_AGE_DAYS", "3651", "log-max-age-days"},
		{"non-bool console", "AIGATE_LOG_CONSOLE", "maybe", "AIGATE_LOG_CONSOLE"},
		{"non-bool add source", "AIGATE_LOG_ADD_SOURCE", "maybe", "AIGATE_LOG_ADD_SOURCE"},
		{"negative slow sql threshold", "AIGATE_LOG_SLOW_SQL_THRESHOLD_MS", "-1", "log-slow-sql-threshold-ms"},
		{"non-integer slow sql threshold", "AIGATE_LOG_SLOW_SQL_THRESHOLD_MS", "abc", "AIGATE_LOG_SLOW_SQL_THRESHOLD_MS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearLoggingEnv(t)
			t.Setenv(tc.key, tc.value)
			_, err := config.Load(nil)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Load(nil) with %s=%q err = %v, want substring %q", tc.key, tc.value, err, tc.wantSub)
			}
		})
	}
}

// 非法日志配置（YAML）：值与类型错误都拒绝，错误文案点名对应配置项。
func TestLoad_LoggingInvalidYAML(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantSub string
	}{
		{"uppercase level", "logging:\n  level: DEBUG\n", "log-level"},
		{"unknown level", "logging:\n  level: warning\n", "log-level"},
		{"empty level", "logging:\n  level: \"\"\n", "log-level"},
		{"unknown format", "logging:\n  format: yaml\n", "log-format"},
		{"blank file", "logging:\n  file: \"   \"\n", "log-file"},
		{"console false without file", "logging:\n  console: false\n", "log-console"},
		{"size above bound", "logging:\n  max-size-mb: 10241\n", "log-max-size-mb"},
		{"size below bound", "logging:\n  max-size-mb: -1\n", "log-max-size-mb"},
		{"backups above bound", "logging:\n  max-backups: 101\n", "log-max-backups"},
		{"age above bound", "logging:\n  max-age-days: 3651\n", "log-max-age-days"},
		{"size as string", "logging:\n  max-size-mb: \"100\"\n", "logging.max-size-mb"},
		{"size as float", "logging:\n  max-size-mb: 1.5\n", "logging.max-size-mb"},
		{"backups as bool", "logging:\n  max-backups: true\n", "logging.max-backups"},
		{"age as string", "logging:\n  max-age-days: \"7\"\n", "logging.max-age-days"},
		{"console as string", "logging:\n  console: \"false\"\n", "logging.console"},
		{"add source as int", "logging:\n  add-source: 1\n", "logging.add-source"},
		{"level as int", "logging:\n  level: 1\n", "logging.level"},
		{"slow sql below bound", "logging:\n  slow-sql-threshold-ms: -1\n", "log-slow-sql-threshold-ms"},
		{"slow sql as string", "logging:\n  slow-sql-threshold-ms: \"200\"\n", "logging.slow-sql-threshold-ms"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeYAML(t, tc.content)
			_, err := config.Load([]string{"-config", path})
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Load(-config %s) with %q err = %v, want substring %q", path, tc.content, err, tc.wantSub)
			}
		})
	}
}

// 合法边界值可加载：size 0/1/10240、backups 0/1/100、age 0/3650。
func TestLoad_LoggingBounds(t *testing.T) {
	clearLoggingEnv(t)
	cases := []struct {
		name  string
		args  []string
		check func(config.Config) bool
	}{
		{"max size 0", []string{"-log-max-size-mb", "0"}, func(c config.Config) bool { return c.LogMaxSizeMB == 0 }},
		{"max size 1", []string{"-log-max-size-mb", "1"}, func(c config.Config) bool { return c.LogMaxSizeMB == 1 }},
		{"max size 10240", []string{"-log-max-size-mb", "10240"}, func(c config.Config) bool { return c.LogMaxSizeMB == 10240 }},
		{"max backups 0", []string{"-log-max-backups", "0"}, func(c config.Config) bool { return c.LogMaxBackups == 0 }},
		{"max backups 1", []string{"-log-max-backups", "1"}, func(c config.Config) bool { return c.LogMaxBackups == 1 }},
		{"max backups 100", []string{"-log-max-backups", "100"}, func(c config.Config) bool { return c.LogMaxBackups == 100 }},
		{"max age 0", []string{"-log-max-age-days", "0"}, func(c config.Config) bool { return c.LogMaxAgeDays == 0 }},
		{"max age 3650", []string{"-log-max-age-days", "3650"}, func(c config.Config) bool { return c.LogMaxAgeDays == 3650 }},
		{"slow sql threshold 0", []string{"-log-slow-sql-threshold-ms", "0"}, func(c config.Config) bool { return c.LogSlowSQLThresholdMS == 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(tc.args)
			if err != nil {
				t.Fatalf("Load(%v) err = %v, want accepted", tc.args, err)
			}
			if !tc.check(*cfg) {
				t.Fatalf("Load(%v) = %+v, bound value not applied", tc.args, cfg)
			}
		})
	}
}
