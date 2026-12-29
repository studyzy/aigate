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

// 白盒测试：本地规格 fd 归属复核（关闭 Lstat→Open 的 TOCTOU 窗口）。
package mcp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestReadManifestRejectsUntrustedFiles 表驱动断言清单文件的受信校验：
// 常规文件、非符号链接、非 world-writable、属主一致、有界读、绝对路径。
func TestReadManifestRejectsUntrustedFiles(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "manifest.yaml")
	if err := os.WriteFile(valid, []byte("sources: []\n"), 0o600); err != nil {
		t.Fatalf("写清单失败: %v", err)
	}
	world := filepath.Join(dir, "world.yaml")
	if err := os.WriteFile(world, []byte("sources: []\n"), 0o600); err != nil {
		t.Fatalf("写 world-writable 清单失败: %v", err)
	}
	if err := os.Chmod(world, 0o666); err != nil {
		t.Fatalf("chmod 清单失败: %v", err)
	}
	link := filepath.Join(dir, "link.yaml")
	if err := os.Symlink(valid, link); err != nil {
		t.Fatalf("建符号链接失败: %v", err)
	}
	oversize := filepath.Join(dir, "large.yaml")
	if err := os.WriteFile(oversize, []byte(strings.Repeat("a", maxManifestBytes+1)), 0o600); err != nil {
		t.Fatalf("写超限清单失败: %v", err)
	}
	src := &SpecSource{}
	cases := []struct {
		name, path string
		wantErr    error
	}{
		{"valid", valid, nil},
		{"missing", filepath.Join(dir, "missing.yaml"), errSpecSourceUnavailable},
		{"relative", "manifest.yaml", errSpecSourceInvalid},
		{"blank", "   ", errSpecSourceInvalid},
		{"directory", dir, errSpecSourceInvalid},
		{"world writable", world, errSpecSourceInvalid},
		{"symlink", link, errSpecSourceInvalid},
		{"oversize", oversize, errSpecTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := src.ReadManifest(tc.path)
			if tc.wantErr == nil {
				if err != nil || string(data) != "sources: []\n" {
					t.Fatalf("合法清单读取失败: data=%q err=%v", data, err)
				}
				return
			}
			if err == nil || !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
	// 属主不一致：非 root 进程下用系统文件模拟；root 环境下跳过。
	if os.Geteuid() != 0 {
		if _, err := os.Stat("/etc/hostname"); err == nil {
			if _, err := src.ReadManifest("/etc/hostname"); !errors.Is(err, errSpecSourceInvalid) {
				t.Errorf("属主不一致的清单应被拒绝: %v", err)
			}
		}
	}
}

func TestVerifyOpenedSpecRejectsOutsideFD(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "spec.yaml")
	if err := os.WriteFile(inside, []byte("openapi: 3.0.3\npaths: {}\n"), 0o600); err != nil {
		t.Fatalf("写 root 内文件失败: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatalf("写 root 外文件失败: %v", err)
	}

	good, err := os.OpenFile(inside, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatalf("打开 root 内文件失败: %v", err)
	}
	defer func() { _ = good.Close() }()
	if err := verifyOpenedSpec(good, root, inside); err != nil {
		t.Errorf("合法 fd 被误拒: %v", err)
	}

	// fd 指向 root 外文件，但传入的 resolved 仍是 root 内路径：必须拒绝。
	bad, err := os.OpenFile(outside, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatalf("打开 root 外文件失败: %v", err)
	}
	defer func() { _ = bad.Close() }()
	if err := verifyOpenedSpec(bad, root, inside); err == nil {
		t.Error("fd 指向 root 外时必须拒绝")
	}

	// 模拟最后一段在校验后被符号链接替换：Open 跟随链接后 fd 指向 root 外。
	link := filepath.Join(root, "replaced.yaml")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("建符号链接失败: %v", err)
	}
	followed, err := os.Open(link)
	if err != nil {
		t.Fatalf("打开被替换的符号链接失败: %v", err)
	}
	defer func() { _ = followed.Close() }()
	if err := verifyOpenedSpec(followed, root, link); err == nil {
		t.Error("符号链接替换后的 fd 必须被拒绝")
	}
	// O_NOFOLLOW 打开时最后一段为符号链接，内核直接拒绝。
	if _, err := os.OpenFile(link, os.O_RDONLY|syscall.O_NOFOLLOW, 0); err == nil {
		t.Error("O_NOFOLLOW 应禁止跟随最后一段符号链接")
	}
}

// TestBuildSyncAuditMarshalFailureReturnsError：审计 changes 序列化失败不得
// 降级为 "[]" 空数组；调用方据此作为系统性失败处理（与审计同事务、不吞错）。
func TestBuildSyncAuditMarshalFailureReturnsError(t *testing.T) {
	log, err := buildSyncAudit(syncStartupActor, syncAuditCreate, []syncAuditChange{
		{Field: "enabled", After: make(chan int)},
	})
	if err == nil || log != nil {
		t.Fatalf("不可序列化的审计变更必须返回 error: log=%+v err=%v", log, err)
	}
	// 合法变更仍按敏感字段表整体掩码，带 query 的 base_url 不落明文。
	log, err = buildSyncAudit(syncStartupActor, syncAuditCreate, []syncAuditChange{
		{Field: "base_url", After: "https://api.example.test/v1?token=base-secret"},
	})
	if err != nil || log == nil {
		t.Fatalf("合法审计组装失败: log=%+v err=%v", log, err)
	}
	if !strings.Contains(log.ChangesJSON, syncAuditSensitive) || strings.Contains(log.ChangesJSON, "base-secret") {
		t.Errorf("合法审计未掩码 base_url: %s", log.ChangesJSON)
	}
}
