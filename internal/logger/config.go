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

package logger

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// Level 是日志级别枚举，取值顺序为 debug < info < warn < error。
type Level int

const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
)

// ParseLevel 解析日志级别，仅接受小写 debug|info|warn|error。
func ParseLevel(s string) (Level, error) {
	switch s {
	case "debug":
		return LevelDebug, nil
	case "info":
		return LevelInfo, nil
	case "warn":
		return LevelWarn, nil
	case "error":
		return LevelError, nil
	default:
		return 0, fmt.Errorf("invalid log level %q: must be one of debug, info, warn, error", s)
	}
}

// ParseFormat 解析日志输出格式，仅接受 text|json。
func ParseFormat(s string) (string, error) {
	switch s {
	case "text", "json":
		return s, nil
	default:
		return "", fmt.Errorf("invalid log format %q: must be text or json", s)
	}
}

// Options 是日志输出配置；零值不是默认配置，默认值由 DefaultOptions 给出。
type Options struct {
	Level      Level
	Format     string
	File       string
	Console    bool
	AddSource  bool
	MaxSizeMB  int
	MaxBackups int
	MaxAgeDays int
}

// DefaultOptions 返回默认日志配置：info / text / 仅写 stderr / 输出 source /
// 单文件 100 MiB / 保留 3 个备份 / 不按天清理备份。
func DefaultOptions() Options {
	return Options{
		Level:      LevelInfo,
		Format:     "text",
		File:       "",
		Console:    true,
		AddSource:  true,
		MaxSizeMB:  100,
		MaxBackups: 3,
		MaxAgeDays: 0,
	}
}

// validate 校验配置取值合法性；错误文案使用英文，便于直接作为启动期配置错误输出。
func (o Options) validate() error {
	if o.Format != "text" && o.Format != "json" {
		return fmt.Errorf("invalid log format %q: must be text or json", o.Format)
	}
	if o.Level < LevelDebug || o.Level > LevelError {
		return fmt.Errorf("invalid log level %d: must be between debug and error", int(o.Level))
	}
	if !o.Console && o.File == "" {
		return errors.New("console logging is disabled but no log file is configured")
	}
	if o.File != "" && strings.TrimSpace(o.File) == "" {
		return errors.New("log file path must not be blank")
	}
	if o.MaxSizeMB < 0 || o.MaxSizeMB > 10240 {
		return fmt.Errorf("invalid max log size %d MB: must be between 0 and 10240", o.MaxSizeMB)
	}
	if o.MaxBackups < 0 || o.MaxBackups > 100 {
		return fmt.Errorf("invalid max log backups %d: must be between 0 and 100", o.MaxBackups)
	}
	if o.MaxAgeDays < 0 || o.MaxAgeDays > 3650 {
		return fmt.Errorf("invalid max log age days %d: must be between 0 and 3650", o.MaxAgeDays)
	}
	return nil
}

// slogLevel 把自有 Level 映射为 slog.Level；非法级别按 info 处理（Configure 前已校验）。
func (l Level) slogLevel() slog.Level {
	switch l {
	case LevelDebug:
		return slog.LevelDebug
	case LevelInfo:
		return slog.LevelInfo
	case LevelWarn:
		return slog.LevelWarn
	case LevelError:
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
