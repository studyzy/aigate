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

// TestMemoryConfigDefaultsAndPrecedence：-memory 默认 none；env 生效；flag > env。
func TestMemoryConfigDefaultsAndPrecedence(t *testing.T) {
	t.Setenv("AIGATE_MEMORY", "")
	t.Setenv("AIGATE_MEMORY_CONFIG", "")
	t.Setenv("AIGATE_MEMORY_CONFIG_FILE", "")

	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatalf("Load(nil) err = %v", err)
	}
	if cfg.Memory != "none" {
		t.Errorf("默认 Memory = %q, want none", cfg.Memory)
	}
	if cfg.MemoryConfig != "" || cfg.MemoryConfigFile != "" {
		t.Errorf("默认 MemoryConfig/MemoryConfigFile 应为空，实得 %q / %q", cfg.MemoryConfig, cfg.MemoryConfigFile)
	}

	cfg, err = config.Load([]string{"-memory", "core"})
	if err != nil {
		t.Fatalf("Load(-memory core) err = %v", err)
	}
	if cfg.Memory != "core" {
		t.Errorf("flag Memory = %q, want core", cfg.Memory)
	}

	t.Setenv("AIGATE_MEMORY", "core")
	cfg, err = config.Load(nil)
	if err != nil {
		t.Fatalf("Load(nil) with env err = %v", err)
	}
	if cfg.Memory != "core" {
		t.Errorf("env Memory = %q, want core", cfg.Memory)
	}

	cfg, err = config.Load([]string{"-memory", "none"})
	if err != nil {
		t.Fatalf("Load(-memory none) err = %v", err)
	}
	if cfg.Memory != "none" {
		t.Errorf("flag 应覆盖 env，Memory = %q, want none", cfg.Memory)
	}
}

// TestMemoryConfigValues：-memory-config / -memory-config-file 的 env 与 flag 取值。
func TestMemoryConfigValues(t *testing.T) {
	t.Setenv("AIGATE_MEMORY", "core")
	t.Setenv("AIGATE_MEMORY_CONFIG", `{"endpoint":"https://core.example.com"}`)
	t.Setenv("AIGATE_MEMORY_CONFIG_FILE", "/etc/aigate/memory.json")

	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatalf("Load(nil) err = %v", err)
	}
	if cfg.MemoryConfig != `{"endpoint":"https://core.example.com"}` {
		t.Errorf("MemoryConfig = %q", cfg.MemoryConfig)
	}
	if cfg.MemoryConfigFile != "/etc/aigate/memory.json" {
		t.Errorf("MemoryConfigFile = %q", cfg.MemoryConfigFile)
	}

	cfg, err = config.Load([]string{
		"-memory-config", `{"endpoint":"http://flag.example.com"}`,
		"-memory-config-file", "/tmp/flag-memory.json",
	})
	if err != nil {
		t.Fatalf("Load(flags) err = %v", err)
	}
	if cfg.MemoryConfig != `{"endpoint":"http://flag.example.com"}` {
		t.Errorf("flag MemoryConfig = %q", cfg.MemoryConfig)
	}
	if cfg.MemoryConfigFile != "/tmp/flag-memory.json" {
		t.Errorf("flag MemoryConfigFile = %q", cfg.MemoryConfigFile)
	}
}

// TestMemoryConfigInvalid：非法模式、非对象内联配置与空白文件路径都在启动期拒绝。
func TestMemoryConfigInvalid(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		args    []string
		wantSub string
	}{
		{
			name:    "unsupported mode",
			args:    []string{"-memory", "bogus"},
			wantSub: "unsupported memory mode",
		},
		{
			name:    "empty mode",
			args:    []string{"-memory", ""},
			wantSub: "memory must not be empty",
		},
		{
			name:    "env unsupported mode",
			env:     map[string]string{"AIGATE_MEMORY": "bogus"},
			wantSub: "unsupported memory mode",
		},
		{
			name:    "inline config not object",
			args:    []string{"-memory-config", "not-json"},
			wantSub: "memory-config must be a valid JSON object",
		},
		{
			name:    "inline config array",
			args:    []string{"-memory-config", "[]"},
			wantSub: "memory-config must be a valid JSON object",
		},
		{
			name:    "config file whitespace path",
			args:    []string{"-memory-config-file", "   "},
			wantSub: "memory-config-file must be a non-empty path",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AIGATE_MEMORY", "")
			t.Setenv("AIGATE_MEMORY_CONFIG", "")
			t.Setenv("AIGATE_MEMORY_CONFIG_FILE", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := config.Load(tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Load(%v) err = %v, want substring %q", tc.args, err, tc.wantSub)
			}
		})
	}
}
