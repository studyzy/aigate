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
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// rotatingWriter 是按大小轮转、可选按天清理旧备份的文件 writer。每条日志一次 Write、
// 不缓冲；内部用互斥锁串行化「判定大小 + 写 + 轮转」，供 slog handler 与 NewStdLogger 并发使用。
type rotatingWriter struct {
	mu         sync.Mutex
	path       string
	maxBytes   int64
	maxBackups int
	maxAgeDays int
	f          *os.File
	size       int64
}

// newRotatingWriter 打开（必要时创建）日志文件。path 必须是普通文件：已存在的目录、
// 符号链接、设备文件等非普通文件直接拒绝。父目录不存在时创建 0755，文件以
// O_CREATE|O_APPEND|O_WRONLY 0640 打开。启动时若存量已超上限先轮转一次，并清理超龄备份。
func newRotatingWriter(path string, maxBytes int64, maxBackups, maxAgeDays int) (*rotatingWriter, error) {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("log file %q is not a regular file", path)
		}
	case errors.Is(err, os.ErrNotExist):
		if dir := filepath.Dir(path); dir != "." && dir != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create log directory %q: %w", dir, err)
			}
		}
	default:
		return nil, fmt.Errorf("stat log file %q: %w", path, err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return nil, fmt.Errorf("open log file %q: %w", path, err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat log file %q: %w", path, err)
	}
	w := &rotatingWriter{
		path:       path,
		maxBytes:   maxBytes,
		maxBackups: maxBackups,
		maxAgeDays: maxAgeDays,
		f:          f,
		size:       st.Size(),
	}
	rotated := false
	if maxBytes > 0 && w.size > maxBytes {
		if err := w.rotate(); err != nil {
			_ = w.Close()
			return nil, err
		}
		rotated = true
	}
	if maxAgeDays > 0 && !rotated {
		w.mu.Lock()
		w.cleanupOldBackups(time.Now())
		w.mu.Unlock()
	}
	return w, nil
}

// Write 实现 io.Writer：持锁判定「当前大小 + 本条字节数 > 上限」后最多轮转一次，
// 再写入并累计大小。单条超上限也只轮转一次，不循环轮转；轮转失败时不 panic。
func (w *rotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return 0, fmt.Errorf("logger: write %q: %w", w.path, os.ErrClosed)
	}
	var rotErr error
	if w.maxBytes > 0 && w.size+int64(len(p)) > w.maxBytes {
		rotErr = w.rotateLocked()
		if rotErr != nil && w.f == nil {
			return 0, rotErr
		}
	}
	n, err := w.f.Write(p)
	if n > 0 {
		w.size += int64(n)
	}
	if err != nil {
		return n, fmt.Errorf("logger: write %q: %w", w.path, err)
	}
	if rotErr != nil {
		return n, rotErr
	}
	return n, nil
}

// Close 关闭当前文件；重复调用幂等。
func (w *rotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// rotate 加锁执行一次轮转。
func (w *rotatingWriter) rotate() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rotateLocked()
}

// rotateLocked 调用方需持有 w.mu：滚动备份并重开新文件。
// maxBackups==0 时关闭并删除当前文件；否则先删 .N，再按 i=N-1..1 把 .i 改名为 .i+1，
// 最后把当前文件改名为 .1，再重开新文件。改名后重开失败时尝试把 .1 改回原名并重开；
// 仍失败则向 stderr 上报一次（不调 logger 避免递归、不 panic）并返回错误。
func (w *rotatingWriter) rotateLocked() error {
	if w.maxBackups == 0 {
		if w.f != nil {
			_ = w.f.Close()
			w.f = nil
		}
		if err := os.Remove(w.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			if reopenErr := w.openCurrentLocked(); reopenErr != nil {
				fmt.Fprintf(os.Stderr, "logger: rotate %q: %v\n", w.path, err)
			}
			return fmt.Errorf("logger: rotate remove %q: %w", w.path, err)
		}
	} else {
		oldest := backupPath(w.path, w.maxBackups)
		if err := os.Remove(oldest); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("logger: rotate remove %q: %w", oldest, err)
		}
		for i := w.maxBackups - 1; i >= 1; i-- {
			from := backupPath(w.path, i)
			to := backupPath(w.path, i+1)
			if err := os.Rename(from, to); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("logger: rotate rename %q to %q: %w", from, to, err)
			}
		}
		if w.f != nil {
			_ = w.f.Close()
			w.f = nil
		}
		first := backupPath(w.path, 1)
		if err := os.Rename(w.path, first); err != nil && !errors.Is(err, os.ErrNotExist) {
			if reopenErr := w.openCurrentLocked(); reopenErr != nil {
				fmt.Fprintf(os.Stderr, "logger: rotate %q: %v\n", w.path, err)
			}
			return fmt.Errorf("logger: rotate rename %q to %q: %w", w.path, first, err)
		}
	}

	if err := w.openCurrentLocked(); err != nil {
		rollbackOK := false
		if w.maxBackups > 0 {
			if rollbackErr := os.Rename(backupPath(w.path, 1), w.path); rollbackErr == nil {
				rollbackOK = w.openCurrentLocked() == nil
			}
		}
		if !rollbackOK {
			fmt.Fprintf(os.Stderr, "logger: rotate %q: %v\n", w.path, err)
		}
		return fmt.Errorf("logger: rotate reopen %q: %w", w.path, err)
	}
	if w.maxAgeDays > 0 {
		w.cleanupOldBackups(time.Now())
	}
	return nil
}

// openCurrentLocked 以 O_CREATE|O_APPEND|O_WRONLY 0640 重开日志文件并刷新 size。
// 调用方需持有 w.mu（或处于构造期）。
func (w *rotatingWriter) openCurrentLocked() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	w.f = f
	w.size = st.Size()
	return nil
}

// cleanupOldBackups 扫描 path+".*" 中的数字后缀备份（.1..N），删除 mtime 早于
// now-MaxAgeDays*24h 的备份；非数字后缀文件与主文件不动。调用方需持有 w.mu（或处于构造期）。
func (w *rotatingWriter) cleanupOldBackups(now time.Time) {
	if w.maxAgeDays <= 0 {
		return
	}
	cutoff := now.Add(-time.Duration(w.maxAgeDays) * 24 * time.Hour)
	matches, err := filepath.Glob(w.path + ".*")
	if err != nil {
		return
	}
	for _, match := range matches {
		suffix := strings.TrimPrefix(match, w.path+".")
		if !isBackupIndex(suffix) {
			continue
		}
		info, err := os.Stat(match)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(match)
		}
	}
}

// isBackupIndex 判断后缀是否为正整数的备份编号（仅允许纯数字且 >=1）。
func isBackupIndex(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	idx, err := strconv.Atoi(s)
	return err == nil && idx >= 1
}

// backupPath 返回第 i 个备份的路径（path+"."+i）。
func backupPath(path string, i int) string {
	return path + "." + strconv.Itoa(i)
}

var (
	configureMu      sync.Mutex
	configuredCloser io.Closer
)

// Configure 按 opts 构造 handler 并安装为 slog 默认 logger。
// 校验失败或打开日志文件失败时返回错误且保留旧配置；成功时先关闭旧日志文件再替换。
// 相同参数重复调用安全。
func Configure(opts Options) error {
	if err := opts.validate(); err != nil {
		return err
	}

	configureMu.Lock()
	defer configureMu.Unlock()

	var writer io.Writer = os.Stderr
	var closer io.Closer
	if opts.File != "" {
		maxBytes := int64(opts.MaxSizeMB) * 1024 * 1024
		maxBackups := opts.MaxBackups
		maxAgeDays := opts.MaxAgeDays
		if opts.MaxSizeMB == 0 {
			// 关闭内置轮转时 maxBackups / maxAgeDays 不再生效。
			maxBytes = 0
			maxBackups = 0
			maxAgeDays = 0
		}
		rw, err := newRotatingWriter(opts.File, maxBytes, maxBackups, maxAgeDays)
		if err != nil {
			return err
		}
		closer = rw
		if opts.Console {
			writer = io.MultiWriter(os.Stderr, rw)
		} else {
			writer = rw
		}
	}

	hOpts := &slog.HandlerOptions{
		Level:     opts.Level.slogLevel(),
		AddSource: opts.AddSource,
	}
	var h slog.Handler
	if opts.Format == "json" {
		h = slog.NewJSONHandler(writer, hOpts)
	} else {
		h = slog.NewTextHandler(writer, hOpts)
	}

	// 新 handler 构造成功后再关闭旧文件并替换默认 logger，失败路径保留旧配置。
	if configuredCloser != nil {
		_ = configuredCloser.Close()
	}
	configuredCloser = closer
	slog.SetDefault(slog.New(h))
	return nil
}
