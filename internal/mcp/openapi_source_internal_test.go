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
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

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
