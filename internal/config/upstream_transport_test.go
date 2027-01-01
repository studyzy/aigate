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

func TestLoad_UpstreamTransportFlags(t *testing.T) {
	t.Setenv("AIGATE_UPSTREAM_MAX_IDLE_CONNS_PER_HOST", "")
	t.Setenv("AIGATE_UPSTREAM_HTTP2", "")

	t.Run("defaults", func(t *testing.T) {
		cfg, err := config.Load(nil)
		if err != nil {
			t.Fatalf("Load(nil) err = %v", err)
		}
		if cfg.UpstreamMaxIdleConnsPerHost != 32 {
			t.Errorf("UpstreamMaxIdleConnsPerHost = %d, want 32", cfg.UpstreamMaxIdleConnsPerHost)
		}
		if cfg.UpstreamHTTP2 {
			t.Error("UpstreamHTTP2 = true, want false")
		}
	})

	t.Run("flag", func(t *testing.T) {
		cfg, err := config.Load([]string{"-upstream-max-idle-conns-per-host", "64", "-upstream-http2=true"})
		if err != nil {
			t.Fatalf("Load(flag) err = %v", err)
		}
		if cfg.UpstreamMaxIdleConnsPerHost != 64 || !cfg.UpstreamHTTP2 {
			t.Fatalf("flag values = (%d, %v), want (64, true)", cfg.UpstreamMaxIdleConnsPerHost, cfg.UpstreamHTTP2)
		}
	})

	t.Run("env", func(t *testing.T) {
		t.Setenv("AIGATE_UPSTREAM_MAX_IDLE_CONNS_PER_HOST", "128")
		t.Setenv("AIGATE_UPSTREAM_HTTP2", "true")
		cfg, err := config.Load(nil)
		if err != nil {
			t.Fatalf("Load(env) err = %v", err)
		}
		if cfg.UpstreamMaxIdleConnsPerHost != 128 || !cfg.UpstreamHTTP2 {
			t.Fatalf("env values = (%d, %v), want (128, true)", cfg.UpstreamMaxIdleConnsPerHost, cfg.UpstreamHTTP2)
		}
	})

	t.Run("yaml", func(t *testing.T) {
		path := writeYAML(t, strings.Join([]string{
			"limits:",
			"  upstream-max-idle-conns-per-host: 256",
			"  upstream-http2: true",
			"",
		}, "\n"))
		cfg, err := config.Load([]string{"-config", path})
		if err != nil {
			t.Fatalf("Load(YAML) err = %v", err)
		}
		if cfg.UpstreamMaxIdleConnsPerHost != 256 || !cfg.UpstreamHTTP2 {
			t.Fatalf("yaml values = (%d, %v), want (256, true)", cfg.UpstreamMaxIdleConnsPerHost, cfg.UpstreamHTTP2)
		}
	})

	t.Run("precedence", func(t *testing.T) {
		t.Setenv("AIGATE_UPSTREAM_MAX_IDLE_CONNS_PER_HOST", "128")
		t.Setenv("AIGATE_UPSTREAM_HTTP2", "true")
		path := writeYAML(t, "limits:\n  upstream-max-idle-conns-per-host: 256\n  upstream-http2: false\n")
		cfg, err := config.Load([]string{"-config", path, "-upstream-max-idle-conns-per-host", "64"})
		if err != nil {
			t.Fatalf("Load(precedence) err = %v", err)
		}
		if cfg.UpstreamMaxIdleConnsPerHost != 64 || !cfg.UpstreamHTTP2 {
			t.Fatalf("precedence values = (%d, %v), want (64, true)", cfg.UpstreamMaxIdleConnsPerHost, cfg.UpstreamHTTP2)
		}
	})

	t.Run("invalid", func(t *testing.T) {
		for _, val := range []string{"0", "-1", "1025"} {
			t.Run(val, func(t *testing.T) {
				_, err := config.Load([]string{"-upstream-max-idle-conns-per-host", val})
				if err == nil || !strings.Contains(err.Error(), "upstream-max-idle-conns-per-host must be between 1 and 1024") {
					t.Fatalf("flag=%s err = %v, want bounds error", val, err)
				}
				t.Setenv("AIGATE_UPSTREAM_MAX_IDLE_CONNS_PER_HOST", val)
				_, err = config.Load(nil)
				if err == nil || !strings.Contains(err.Error(), "upstream-max-idle-conns-per-host must be between 1 and 1024") {
					t.Fatalf("env=%s err = %v, want bounds error", val, err)
				}
				t.Setenv("AIGATE_UPSTREAM_MAX_IDLE_CONNS_PER_HOST", "")
				path := writeYAML(t, "limits:\n  upstream-max-idle-conns-per-host: "+val+"\n")
				_, err = config.Load([]string{"-config", path})
				if err == nil || !strings.Contains(err.Error(), "upstream-max-idle-conns-per-host must be between 1 and 1024") {
					t.Fatalf("yaml=%s err = %v, want bounds error", val, err)
				}
			})
		}
	})
}
