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
	"testing"

	"github.com/tencentcloud/aigate/internal/config"
)

// TestLoad_DebugAddr 覆盖 -debug-addr 的默认值、flag/env/YAML 优先级与非法地址拒绝。
func TestLoad_DebugAddr(t *testing.T) {
	t.Setenv("AIGATE_DEBUG_ADDR", "")

	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatalf("Load(nil) err = %v", err)
	}
	if cfg.DebugAddr != "" {
		t.Fatalf("DebugAddr default = %q, want empty", cfg.DebugAddr)
	}

	cfg, err = config.Load([]string{"-debug-addr", "127.0.0.1:6060"})
	if err != nil {
		t.Fatalf("Load(-debug-addr) err = %v", err)
	}
	if cfg.DebugAddr != "127.0.0.1:6060" {
		t.Fatalf("DebugAddr flag = %q, want 127.0.0.1:6060", cfg.DebugAddr)
	}

	yamlPath := writeYAML(t, "server:\n  debug-addr: 127.0.0.1:6060\n")
	cfg, err = config.Load([]string{"-config", yamlPath})
	if err != nil {
		t.Fatalf("Load(YAML server.debug-addr) err = %v", err)
	}
	if cfg.DebugAddr != "127.0.0.1:6060" {
		t.Fatalf("DebugAddr YAML = %q, want 127.0.0.1:6060", cfg.DebugAddr)
	}

	t.Run("env", func(t *testing.T) {
		t.Setenv("AIGATE_DEBUG_ADDR", "127.0.0.1:6060")
		cfg, err := config.Load(nil)
		if err != nil {
			t.Fatalf("Load(env) err = %v", err)
		}
		if cfg.DebugAddr != "127.0.0.1:6060" {
			t.Fatalf("DebugAddr env = %q, want 127.0.0.1:6060", cfg.DebugAddr)
		}
	})

	for _, addr := range []string{"0.0.0.0:6060", "localhost:6060"} {
		if _, err := config.Load([]string{"-debug-addr", addr}); err == nil {
			t.Fatalf("Load(-debug-addr %s) succeeded, want error", addr)
		}
	}

	flatPath := writeYAML(t, "debug-addr: 127.0.0.1:6060\n")
	if _, err := config.Load([]string{"-config", flatPath}); err == nil {
		t.Fatal("Load(flat YAML debug-addr) succeeded, want error")
	}
}
