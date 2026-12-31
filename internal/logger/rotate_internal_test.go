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
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain 在所有用例结束后关闭 Configure 留下的文件句柄。
func TestMain(m *testing.M) {
	code := m.Run()
	configureMu.Lock()
	if configuredCloser != nil {
		_ = configuredCloser.Close()
		configuredCloser = nil
	}
	configureMu.Unlock()
	os.Exit(code)
}

func writeString(t *testing.T, w *rotatingWriter, s string) {
	t.Helper()
	n, err := w.Write([]byte(s))
	if err != nil {
		t.Fatalf("Write(%q) 报错: %v", s, err)
	}
	if n != len(s) {
		t.Fatalf("Write(%q) 返回 %d, want %d", s, n, len(s))
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", path, err)
	}
	return string(data)
}

func assertNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s 应不存在, err=%v", path, err)
	}
}

func writeWithTime(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		t.Fatalf("写入 %s 失败: %v", path, err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("设置 %s 时间失败: %v", path, err)
	}
}

func TestNewRotatingWriterCreatesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "aigate.log")
	rw, err := newRotatingWriter(path, 100, 2, 0)
	if err != nil {
		t.Fatalf("newRotatingWriter 报错: %v", err)
	}
	t.Cleanup(func() { _ = rw.Close() })

	writeString(t, rw, "hello")
	if got := readFile(t, path); got != "hello" {
		t.Fatalf("文件内容 = %q, want %q", got, "hello")
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat 失败: %v", err)
	}
	perm := st.Mode().Perm()
	if perm&0o600 != 0o600 || perm&0o007 != 0 {
		t.Fatalf("文件权限 = %#o, 期望 0640（受 umask 裁剪）", perm)
	}
	if dirst, err := os.Stat(filepath.Dir(path)); err != nil || !dirst.IsDir() {
		t.Fatalf("父目录未创建: %v", err)
	}

	if err := rw.Close(); err != nil {
		t.Fatalf("Close 报错: %v", err)
	}
	if _, err := rw.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Close 后 Write 应返回 os.ErrClosed, got %v", err)
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("重复 Close 应幂等: %v", err)
	}
}

func TestNewRotatingWriterRejectsNonRegularFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := newRotatingWriter(dir, 100, 1, 0)
	if err == nil {
		t.Fatal("目录路径应被拒绝")
	}
	if !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("错误文案应说明非普通文件: %v", err)
	}

	tmp := t.TempDir()
	target := filepath.Join(tmp, "target.log")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tmp, "link.log")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	_, err = newRotatingWriter(link, 100, 1, 0)
	if err == nil {
		t.Fatal("符号链接路径应被拒绝")
	}
	if !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("错误文案应说明非普通文件: %v", err)
	}
}

func TestRotatingWriterRotationSmallThreshold(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	rw, err := newRotatingWriter(path, 10, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })

	writeString(t, rw, "12345")
	writeString(t, rw, "6789")
	if got := readFile(t, path); got != "123456789" {
		t.Fatalf("路径内容 = %q", got)
	}
	assertNotExist(t, path+".1")

	writeString(t, rw, "abc")
	if got := readFile(t, path+".1"); got != "123456789" {
		t.Fatalf(".1 内容 = %q", got)
	}
	if got := readFile(t, path); got != "abc" {
		t.Fatalf("轮转后当前文件内容 = %q", got)
	}

	writeString(t, rw, "defg")
	writeString(t, rw, "hij")
	if got := readFile(t, path); got != "abcdefghij" {
		t.Fatalf("当前文件内容 = %q", got)
	}
	assertNotExist(t, path+".2")

	writeString(t, rw, "k")
	if got := readFile(t, path+".2"); got != "123456789" {
		t.Fatalf(".2 内容 = %q", got)
	}
	if got := readFile(t, path+".1"); got != "abcdefghij" {
		t.Fatalf(".1 内容 = %q", got)
	}
	if got := readFile(t, path); got != "k" {
		t.Fatalf("当前文件内容 = %q", got)
	}
	assertNotExist(t, path+".3")

	writeString(t, rw, "0123456789")
	if got := readFile(t, path+".2"); got != "abcdefghij" {
		t.Fatalf("再次轮转后 .2 内容 = %q", got)
	}
	if got := readFile(t, path+".1"); got != "k" {
		t.Fatalf("再次轮转后 .1 内容 = %q", got)
	}
	if got := readFile(t, path); got != "0123456789" {
		t.Fatalf("再次轮转后当前文件内容 = %q", got)
	}
	assertNotExist(t, path+".3")
}

func TestRotatingWriterMaxBackupsZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	rw, err := newRotatingWriter(path, 10, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })

	writeString(t, rw, "0123456789")
	writeString(t, rw, "x")
	if got := readFile(t, path); got != "x" {
		t.Fatalf("当前文件内容 = %q", got)
	}
	matches, err := filepath.Glob(path + ".*")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("maxBackups=0 不应保留备份: %v", matches)
	}
}

func TestRotatingWriterStartupOverLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	old := strings.Repeat("a", 20)
	if err := os.WriteFile(path, []byte(old), 0o640); err != nil {
		t.Fatal(err)
	}
	rw, err := newRotatingWriter(path, 10, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })

	if got := readFile(t, path); got != "" {
		t.Fatalf("启动轮转后新文件应为空: %q", got)
	}
	if got := readFile(t, path+".1"); got != old {
		t.Fatalf(".1 内容 = %q", got)
	}
	assertNotExist(t, path+".2")

	writeString(t, rw, "12345")
	if got := readFile(t, path); got != "12345" {
		t.Fatalf("当前文件内容 = %q", got)
	}
}

func TestRotatingWriterStartupAtLimitDoesNotRotate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	initial := strings.Repeat("b", 10)
	if err := os.WriteFile(path, []byte(initial), 0o640); err != nil {
		t.Fatal(err)
	}
	rw, err := newRotatingWriter(path, 10, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })

	assertNotExist(t, path+".1")
	if got := readFile(t, path); got != initial {
		t.Fatalf("恰好等于上限不应轮转: %q", got)
	}
	writeString(t, rw, "x")
	if got := readFile(t, path+".1"); got != initial {
		t.Fatalf(".1 内容 = %q", got)
	}
	if got := readFile(t, path); got != "x" {
		t.Fatalf("当前文件内容 = %q", got)
	}
}

func TestRotatingWriterSingleOversizeRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	rw, err := newRotatingWriter(path, 10, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })

	writeString(t, rw, "0123456789")
	oversize := strings.Repeat("x", 25)
	writeString(t, rw, oversize)
	if got := readFile(t, path+".1"); got != "0123456789" {
		t.Fatalf(".1 内容 = %q", got)
	}
	if got := readFile(t, path); got != oversize {
		t.Fatalf("超长单条应完整写入新文件: %q", got)
	}
	assertNotExist(t, path+".2")
	assertNotExist(t, path+".3")

	// 空文件上的超长单条也最多轮转一次，不得循环轮转。
	path2 := filepath.Join(t.TempDir(), "fresh.log")
	rw2, err := newRotatingWriter(path2, 10, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw2.Close() })
	writeString(t, rw2, strings.Repeat("y", 25))
	if got := readFile(t, path2); got != strings.Repeat("y", 25) {
		t.Fatalf("全新文件超长单条内容 = %q", got)
	}
	assertNotExist(t, path2+".2")
	assertNotExist(t, path2+".3")
}

func TestRotatingWriterCleanupStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(path, []byte("small"), 0o640); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	writeWithTime(t, path+".2", "old", old)
	writeWithTime(t, path+".3", "fresh", time.Now())
	writeWithTime(t, path+".keep", "old", old)

	rw, err := newRotatingWriter(path, 100, 3, 7)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })

	assertNotExist(t, path+".2")
	if got := readFile(t, path+".3"); got != "fresh" {
		t.Fatalf("未超龄备份被误删: %q", got)
	}
	if got := readFile(t, path+".keep"); got != "old" {
		t.Fatalf("非数字后缀文件不应被清理: %q", got)
	}
	if got := readFile(t, path); got != "small" {
		t.Fatalf("主文件不应被清理: %q", got)
	}
}

func TestRotatingWriterCleanupAfterRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	rw, err := newRotatingWriter(path, 10, 5, 7)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })

	writeString(t, rw, "0123456789")
	old := time.Now().Add(-8 * 24 * time.Hour)
	writeWithTime(t, path+".4", "old-backup", old)
	writeWithTime(t, path+".5", "fresh-backup", time.Now())
	writeWithTime(t, path+".foo", "non-numeric", old)

	writeString(t, rw, "x")
	assertNotExist(t, path+".5")
	assertNotExist(t, path+".4")
	if got := readFile(t, path+".1"); got != "0123456789" {
		t.Fatalf(".1 内容 = %q", got)
	}
	if got := readFile(t, path+".foo"); got != "non-numeric" {
		t.Fatalf("非数字后缀文件不应被清理: %q", got)
	}
}

func TestConfigureRepeatedClosesOldWriter(t *testing.T) {
	oldDefault := slog.Default()
	t.Cleanup(func() {
		_ = Configure(DefaultOptions())
		slog.SetDefault(oldDefault)
	})
	path := filepath.Join(t.TempDir(), "app.log")
	opts := DefaultOptions()
	opts.File = path
	opts.Console = false
	opts.AddSource = false
	if err := Configure(opts); err != nil {
		t.Fatal(err)
	}
	configureMu.Lock()
	first, ok := configuredCloser.(*rotatingWriter)
	configureMu.Unlock()
	if !ok || first == nil {
		t.Fatal("configuredCloser 应为 *rotatingWriter")
	}
	if err := Configure(opts); err != nil {
		t.Fatal(err)
	}
	configureMu.Lock()
	second, ok := configuredCloser.(*rotatingWriter)
	configureMu.Unlock()
	if !ok || second == nil {
		t.Fatal("configuredCloser 应为 *rotatingWriter")
	}
	if first == second {
		t.Fatal("重复 Configure 应重建 writer")
	}
	first.mu.Lock()
	firstClosed := first.f == nil
	first.mu.Unlock()
	if !firstClosed {
		t.Fatal("重复 Configure 后旧文件未关闭")
	}
	Info("after-reconfigure")
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "after-reconfigure") {
		t.Fatalf("新 writer 未写入日志: data=%q err=%v", string(data), err)
	}
}

func TestConfigureFailureKeepsOldConfig(t *testing.T) {
	oldDefault := slog.Default()
	t.Cleanup(func() {
		_ = Configure(DefaultOptions())
		slog.SetDefault(oldDefault)
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	opts := DefaultOptions()
	opts.File = path
	opts.Console = false
	opts.AddSource = false
	if err := Configure(opts); err != nil {
		t.Fatal(err)
	}
	configureMu.Lock()
	closer1 := configuredCloser
	default1 := slog.Default()
	configureMu.Unlock()

	// 校验失败不得替换既有配置。
	badOpts := DefaultOptions()
	badOpts.File = path
	badOpts.Console = false
	badOpts.Format = "yaml"
	if err := Configure(badOpts); err == nil {
		t.Fatal("非法 Format 应当报错")
	}
	configureMu.Lock()
	closerAfterBadOpts := configuredCloser
	configureMu.Unlock()
	if closerAfterBadOpts != closer1 || slog.Default() != default1 {
		t.Fatal("校验失败的 Configure 不应替换既有配置")
	}

	// 打开文件失败不得替换既有配置。
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := DefaultOptions()
	bad.File = filepath.Join(blocker, "logs", "app.log")
	bad.Console = false
	if err := Configure(bad); err == nil {
		t.Fatal("打开失败时 Configure 应当报错")
	}
	configureMu.Lock()
	closer2 := configuredCloser
	configureMu.Unlock()
	if closer2 != closer1 {
		t.Fatal("失败的 Configure 不应替换 configuredCloser")
	}
	if slog.Default() != default1 {
		t.Fatal("失败的 Configure 不应替换 slog 默认 logger")
	}
	Info("still-old")
	if got := readFile(t, path); !strings.Contains(got, "still-old") {
		t.Fatalf("旧文件仍应可写: %q", got)
	}
}
