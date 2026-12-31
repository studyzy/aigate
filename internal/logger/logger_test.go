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

package logger_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/tencentcloud/aigate/internal/logger"
)

// captureSlog 临时把 slog 默认 logger 换为写入 buf 的 TextHandler，
// 测试结束时恢复原来的默认 logger。
func captureSlog(t *testing.T, opts *slog.HandlerOptions) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, opts)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// restoreDefault 在测试结束时先重置 logger 包状态再恢复 slog 默认 logger，
// 避免 Configure 打开的文件描述符跨用例泄漏。
func restoreDefault(t *testing.T) {
	t.Helper()
	old := slog.Default()
	t.Cleanup(func() {
		_ = logger.Configure(logger.DefaultOptions())
		slog.SetDefault(old)
	})
}

// textAttr 从 text 格式日志行中取出 key=value 的原始值（不处理带空格的引号值）。
func textAttr(line, key string) (string, bool) {
	marker := " " + key + "="
	i := strings.Index(line, marker)
	if i < 0 {
		return "", false
	}
	rest := line[i+len(marker):]
	if j := strings.IndexAny(rest, " \n"); j >= 0 {
		rest = rest[:j]
	}
	return rest, true
}

// assertAttrOrder 断言各字段在日志行中的出现顺序符合给定顺序。
func assertAttrOrder(t *testing.T, line string, keys ...string) {
	t.Helper()
	prev := -1
	for _, k := range keys {
		idx := strings.Index(line, " "+k+"=")
		if idx < 0 {
			t.Fatalf("日志行缺少字段 %q: %q", k, line)
		}
		if idx <= prev {
			t.Fatalf("字段 %q 顺序不符合预期: %q", k, line)
		}
		prev = idx
	}
}

func TestDefaultOptions(t *testing.T) {
	want := logger.Options{
		Level:      logger.LevelInfo,
		Format:     "text",
		File:       "",
		Console:    true,
		AddSource:  true,
		MaxSizeMB:  100,
		MaxBackups: 3,
		MaxAgeDays: 0,
	}
	if got := logger.DefaultOptions(); got != want {
		t.Fatalf("DefaultOptions() = %+v, want %+v", got, want)
	}
}

func TestParseLevel(t *testing.T) {
	valid := map[string]logger.Level{
		"debug": logger.LevelDebug,
		"info":  logger.LevelInfo,
		"warn":  logger.LevelWarn,
		"error": logger.LevelError,
	}
	for input, want := range valid {
		got, err := logger.ParseLevel(input)
		if err != nil {
			t.Fatalf("ParseLevel(%q) 返回错误: %v", input, err)
		}
		if got != want {
			t.Fatalf("ParseLevel(%q) = %v, want %v", input, got, want)
		}
	}
	for _, input := range []string{"", "DEBUG", "Info", "trace", "warn ", " warn", "warning"} {
		if _, err := logger.ParseLevel(input); err == nil {
			t.Fatalf("ParseLevel(%q) 应当报错", input)
		}
	}
}

func TestParseFormat(t *testing.T) {
	for _, input := range []string{"text", "json"} {
		got, err := logger.ParseFormat(input)
		if err != nil {
			t.Fatalf("ParseFormat(%q) 返回错误: %v", input, err)
		}
		if got != input {
			t.Fatalf("ParseFormat(%q) = %q, want %q", input, got, input)
		}
	}
	for _, input := range []string{"", "JSON", "Text", "yaml", " json"} {
		if _, err := logger.ParseFormat(input); err == nil {
			t.Fatalf("ParseFormat(%q) 应当报错", input)
		}
	}
}

func TestConfigureValidation(t *testing.T) {
	restoreDefault(t)
	cases := []struct {
		name   string
		mutate func(o *logger.Options)
	}{
		{"bad format", func(o *logger.Options) { o.Format = "yaml" }},
		{"empty format", func(o *logger.Options) { o.Format = "" }},
		{"negative level", func(o *logger.Options) { o.Level = logger.Level(-1) }},
		{"level out of range", func(o *logger.Options) { o.Level = logger.Level(4) }},
		{"console off without file", func(o *logger.Options) { o.Console = false; o.File = "" }},
		{"blank file", func(o *logger.Options) { o.File = "   " }},
		{"tab file", func(o *logger.Options) { o.File = "\t" }},
		{"negative max size", func(o *logger.Options) { o.MaxSizeMB = -1 }},
		{"max size too large", func(o *logger.Options) { o.MaxSizeMB = 10241 }},
		{"negative max backups", func(o *logger.Options) { o.MaxBackups = -1 }},
		{"max backups too large", func(o *logger.Options) { o.MaxBackups = 101 }},
		{"negative max age", func(o *logger.Options) { o.MaxAgeDays = -1 }},
		{"max age too large", func(o *logger.Options) { o.MaxAgeDays = 3651 }},
		{"zero options is not default", func(o *logger.Options) { *o = logger.Options{} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := logger.DefaultOptions()
			tc.mutate(&opts)
			before := slog.Default()
			if err := logger.Configure(opts); err == nil {
				t.Fatalf("Configure(%+v) 应当报错", opts)
			}
			if slog.Default() != before {
				t.Fatal("Configure 失败后不应替换 slog 默认 logger")
			}
		})
	}
}

func TestConfigureValidBoundaries(t *testing.T) {
	restoreDefault(t)
	cases := []struct {
		name   string
		mutate func(o *logger.Options)
	}{
		{"min size", func(o *logger.Options) { o.MaxSizeMB = 0 }},
		{"max size", func(o *logger.Options) { o.MaxSizeMB = 10240 }},
		{"min backups", func(o *logger.Options) { o.MaxBackups = 0 }},
		{"max backups", func(o *logger.Options) { o.MaxBackups = 100 }},
		{"min age", func(o *logger.Options) { o.MaxAgeDays = 0 }},
		{"max age", func(o *logger.Options) { o.MaxAgeDays = 3650 }},
		{"json format", func(o *logger.Options) { o.Format = "json" }},
		{"error level", func(o *logger.Options) { o.Level = logger.LevelError }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := logger.DefaultOptions()
			opts.File = filepath.Join(t.TempDir(), "aigate.log")
			opts.Console = false
			tc.mutate(&opts)
			if err := logger.Configure(opts); err != nil {
				t.Fatalf("Configure(%+v) 报错: %v", opts, err)
			}
		})
	}
}

func TestConfigureFileOpenFailure(t *testing.T) {
	restoreDefault(t)
	before := slog.Default()

	opts := logger.DefaultOptions()
	opts.File = t.TempDir()
	opts.Console = false
	if err := logger.Configure(opts); err == nil {
		t.Fatal("目标为目录时 Configure 应当报错")
	}
	if slog.Default() != before {
		t.Fatal("Configure 失败后不应替换 slog 默认 logger")
	}

	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := logger.DefaultOptions()
	bad.File = filepath.Join(blocker, "logs", "aigate.log")
	bad.Console = false
	if err := logger.Configure(bad); err == nil {
		t.Fatal("父路径为普通文件时 Configure 应当报错")
	}
	if slog.Default() != before {
		t.Fatal("Configure 失败后不应替换 slog 默认 logger")
	}
}

func TestConfigureTextFile(t *testing.T) {
	restoreDefault(t)
	path := filepath.Join(t.TempDir(), "logs", "aigate.log")
	opts := logger.DefaultOptions()
	opts.File = path
	opts.Console = false
	opts.AddSource = false
	if err := logger.Configure(opts); err != nil {
		t.Fatal(err)
	}

	logger.Info("file-msg", "k", "v")
	logger.Debug("hidden-debug")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Count(text, "\n") != 1 {
		t.Fatalf("期望恰好一行日志，实际: %q", text)
	}
	if strings.Contains(text, "hidden-debug") {
		t.Fatalf("默认 info 级别不应输出 debug 日志: %q", text)
	}
	if strings.Contains(text, "source=") {
		t.Fatalf("关闭 AddSource 时不应输出 source: %q", text)
	}
	line := strings.TrimSpace(text)
	if got, ok := textAttr(line, "level"); !ok || got != "INFO" {
		t.Fatalf("level 不符: %q", line)
	}
	if got, ok := textAttr(line, "msg"); !ok || got != "file-msg" {
		t.Fatalf("msg 不符: %q", line)
	}
	if got, ok := textAttr(line, "k"); !ok || got != "v" {
		t.Fatalf("字段 k 不符: %q", line)
	}

	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	perm := st.Mode().Perm()
	// 受 umask 影响，只断言所有者可读写且对其他用户无权限，目标权限为 0640。
	if perm&0o600 != 0o600 || perm&0o007 != 0 {
		t.Fatalf("日志文件权限 = %#o，期望 0640（受 umask 裁剪）", perm)
	}
}

func TestConfigureJSONFile(t *testing.T) {
	restoreDefault(t)
	path := filepath.Join(t.TempDir(), "aigate.json.log")
	opts := logger.DefaultOptions()
	opts.File = path
	opts.Console = false
	opts.Format = "json"
	opts.AddSource = true
	if err := logger.Configure(opts); err != nil {
		t.Fatal(err)
	}

	ctx := logger.WithField(context.Background(), "request_id", "req-1")
	logger.InfoContext(ctx, "json-msg", "op", "chat", "attempt", 2)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.TrimSpace(string(data))
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("JSON 日志解析失败: %v, raw=%q", err, raw)
	}
	if got["level"] != "INFO" {
		t.Fatalf("level = %v", got["level"])
	}
	if got["msg"] != "json-msg" {
		t.Fatalf("msg = %v", got["msg"])
	}
	if got["request_id"] != "req-1" {
		t.Fatalf("request_id = %v", got["request_id"])
	}
	if got["op"] != "chat" {
		t.Fatalf("op = %v", got["op"])
	}
	if got["attempt"] != float64(2) {
		t.Fatalf("attempt = %v", got["attempt"])
	}
	src, ok := got["source"].(map[string]any)
	if !ok {
		t.Fatalf("缺少 source 对象: %q", raw)
	}
	if file, _ := src["file"].(string); !strings.HasSuffix(file, "internal/logger/logger_test.go") {
		t.Fatalf("source.file = %v", src["file"])
	}
	if line, _ := src["line"].(float64); line < 1 {
		t.Fatalf("source.line = %v", src["line"])
	}
	// ctx 字段必须排在显式 args 之前。
	if idxCtx := strings.Index(raw, "\"request_id\""); idxCtx < 0 {
		t.Fatalf("缺少 request_id: %q", raw)
	} else if idxArg := strings.Index(raw, "\"op\""); idxArg < 0 || idxCtx > idxArg {
		t.Fatalf("ctx 字段未排在显式 args 之前: %q", raw)
	}
}

func TestConfigureFileAppends(t *testing.T) {
	restoreDefault(t)
	path := filepath.Join(t.TempDir(), "append.log")
	if err := os.WriteFile(path, []byte("existing-line\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	opts := logger.DefaultOptions()
	opts.File = path
	opts.Console = false
	opts.AddSource = false
	if err := logger.Configure(opts); err != nil {
		t.Fatal(err)
	}
	logger.Info("new-msg")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.HasPrefix(text, "existing-line\n") {
		t.Fatalf("既有内容丢失: %q", text)
	}
	if !strings.Contains(text, "new-msg") {
		t.Fatalf("新日志未追加: %q", text)
	}
	if strings.Count(text, "\n") != 2 {
		t.Fatalf("期望两行，实际: %q", text)
	}
}

func TestConfigureConsoleAndFile(t *testing.T) {
	restoreDefault(t)
	path := filepath.Join(t.TempDir(), "both.log")
	opts := logger.DefaultOptions()
	opts.File = path
	opts.Console = true
	opts.AddSource = false
	if err := logger.Configure(opts); err != nil {
		t.Fatal(err)
	}
	logger.Info("dual-msg", "k", "v")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "dual-msg") {
		t.Fatalf("Console+文件双写时文件缺少内容: %q", string(data))
	}
}

func TestConfigureRepeated(t *testing.T) {
	restoreDefault(t)
	path := filepath.Join(t.TempDir(), "repeat.log")
	opts := logger.DefaultOptions()
	opts.File = path
	opts.Console = false
	opts.AddSource = false
	if err := logger.Configure(opts); err != nil {
		t.Fatal(err)
	}
	logger.Info("first-msg")
	if err := logger.Configure(opts); err != nil {
		t.Fatal(err)
	}
	logger.Info("second-msg")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "first-msg") || !strings.Contains(text, "second-msg") {
		t.Fatalf("重复 Configure 后日志缺失: %q", text)
	}
}

func TestContextFieldsOrderAndNesting(t *testing.T) {
	buf := captureSlog(t, &slog.HandlerOptions{Level: slog.LevelDebug})

	base := logger.WithField(context.Background(), "request_id", "req-1")
	mid := logger.WithFields(base, "user", "alice")
	child := logger.WithFields(mid, "op", "chat", "attempt", 2)

	logger.InfoContext(child, "child-msg", "extra", "x")
	line := strings.TrimSpace(buf.String())
	buf.Reset()
	assertAttrOrder(t, line, "request_id", "user", "op", "attempt", "extra")
	if got, _ := textAttr(line, "request_id"); got != "req-1" {
		t.Fatalf("request_id = %q", got)
	}
	if got, _ := textAttr(line, "attempt"); got != "2" {
		t.Fatalf("attempt = %q", got)
	}

	// 子 ctx 的字段不得回写到父 ctx。
	logger.InfoContext(mid, "mid-msg")
	line = strings.TrimSpace(buf.String())
	buf.Reset()
	assertAttrOrder(t, line, "request_id", "user")
	if strings.Contains(line, "op=") || strings.Contains(line, "attempt=") {
		t.Fatalf("父 ctx 被污染: %q", line)
	}

	// WithFields 空参数保持原 ctx 字段。
	logger.InfoContext(logger.WithFields(mid), "empty-extra")
	line = strings.TrimSpace(buf.String())
	buf.Reset()
	assertAttrOrder(t, line, "request_id", "user")

	// 普通日志不带上下文字段。
	logger.Info("plain", "a", 1)
	line = strings.TrimSpace(buf.String())
	buf.Reset()
	if strings.Contains(line, "request_id=") {
		t.Fatalf("普通日志不应含 ctx 字段: %q", line)
	}
	if got, _ := textAttr(line, "a"); got != "1" {
		t.Fatalf("a = %q", got)
	}

	// 同一 key 嵌套覆盖时，两个值都按追加顺序输出，后者覆盖不丢字段。
	nested := logger.WithField(mid, "user", "bob")
	logger.InfoContext(nested, "override")
	line = strings.TrimSpace(buf.String())
	buf.Reset()
	if strings.Count(line, "user=") != 2 {
		t.Fatalf("期望保留两次 user 字段: %q", line)
	}
}

func TestNilContext(t *testing.T) {
	buf := captureSlog(t, &slog.HandlerOptions{Level: slog.LevelDebug})

	ctx := logger.WithField(nil, "from_nil", "yes")
	logger.InfoContext(ctx, "nil-field-msg")
	line := strings.TrimSpace(buf.String())
	buf.Reset()
	if got, ok := textAttr(line, "from_nil"); !ok || got != "yes" {
		t.Fatalf("nil ctx WithField 未生效: %q", line)
	}

	logger.InfoContext(nil, "nil-ctx-msg")
	line = strings.TrimSpace(buf.String())
	buf.Reset()
	if got, _ := textAttr(line, "msg"); got != "nil-ctx-msg" {
		t.Fatalf("nil ctx 日志失败: %q", line)
	}

	logger.InfoContext(logger.WithFields(nil, "a", 1, "b", 2), "nil-fields-msg")
	line = strings.TrimSpace(buf.String())
	buf.Reset()
	assertAttrOrder(t, line, "a", "b")
}

func TestSourcePointsToCaller(t *testing.T) {
	buf := captureSlog(t, &slog.HandlerOptions{AddSource: true, Level: slog.LevelDebug})

	_, _, wantLine, _ := runtime.Caller(0)
	logger.Info("source-check")
	line := strings.TrimSpace(buf.String())
	buf.Reset()
	src, ok := textAttr(line, "source")
	if !ok {
		t.Fatalf("缺少 source 字段: %q", line)
	}
	want := fmt.Sprintf("internal/logger/logger_test.go:%d", wantLine+1)
	if !strings.HasSuffix(src, want) {
		t.Fatalf("source = %q, want suffix %q", src, want)
	}

	_, _, wantLine, _ = runtime.Caller(0)
	logger.InfoContext(context.Background(), "source-ctx-check")
	line = strings.TrimSpace(buf.String())
	buf.Reset()
	src, ok = textAttr(line, "source")
	if !ok {
		t.Fatalf("缺少 source 字段: %q", line)
	}
	want = fmt.Sprintf("internal/logger/logger_test.go:%d", wantLine+1)
	if !strings.HasSuffix(src, want) {
		t.Fatalf("source = %q, want suffix %q", src, want)
	}

	_, _, wantLine, _ = runtime.Caller(0)
	logger.Debug("source-debug-check")
	line = strings.TrimSpace(buf.String())
	buf.Reset()
	src, ok = textAttr(line, "source")
	if !ok {
		t.Fatalf("缺少 source 字段: %q", line)
	}
	want = fmt.Sprintf("internal/logger/logger_test.go:%d", wantLine+1)
	if !strings.HasSuffix(src, want) {
		t.Fatalf("debug source = %q, want suffix %q", src, want)
	}
}

func TestSourceDisabled(t *testing.T) {
	buf := captureSlog(t, &slog.HandlerOptions{Level: slog.LevelDebug})
	logger.Info("no-source")
	if out := buf.String(); strings.Contains(out, "source=") {
		t.Fatalf("AddSource 关闭时不应输出 source: %q", out)
	}
}

func TestDebugFilteredByInfoLevel(t *testing.T) {
	buf := captureSlog(t, &slog.HandlerOptions{Level: slog.LevelInfo})
	logger.Debug("hidden")
	logger.DebugContext(context.Background(), "hidden-ctx")
	if buf.Len() != 0 {
		t.Fatalf("info 级别下 debug 不应输出: %q", buf.String())
	}
	logger.Info("shown")
	if !strings.Contains(buf.String(), "shown") {
		t.Fatalf("info 级别应输出 info 日志: %q", buf.String())
	}
}

type probeKey struct{}

// recordingHandler 是测试用的完整 slog.Handler 实现，记录 Enabled/Handle 收到的 ctx 与记录。
type recordingHandler struct {
	mu          sync.Mutex
	minLevel    slog.Level
	enabledCtxs []context.Context
	handleCtxs  []context.Context
	records     []slog.Record
}

func (h *recordingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.enabledCtxs = append(h.enabledCtxs, ctx)
	return level >= h.minLevel
}

func (h *recordingHandler) Handle(ctx context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handleCtxs = append(h.handleCtxs, ctx)
	h.records = append(h.records, r.Clone())
	return nil
}

func (h *recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *recordingHandler) WithGroup(string) slog.Handler { return h }

func recordKeys(r slog.Record) []string {
	var keys []string
	r.Attrs(func(a slog.Attr) bool {
		keys = append(keys, a.Key)
		return true
	})
	return keys
}

func TestContextPassedToHandler(t *testing.T) {
	old := slog.Default()
	h := &recordingHandler{minLevel: slog.LevelDebug}
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(old) })

	probe := context.WithValue(context.Background(), probeKey{}, "probe")
	ctx := logger.WithField(probe, "request_id", "req-1")
	logger.InfoContext(ctx, "ctx-msg", "k", "v")

	if len(h.enabledCtxs) != 1 || len(h.handleCtxs) != 1 || len(h.records) != 1 {
		t.Fatalf("调用次数不符: enabled=%d handle=%d records=%d", len(h.enabledCtxs), len(h.handleCtxs), len(h.records))
	}
	if got := h.enabledCtxs[0].Value(probeKey{}); got != "probe" {
		t.Fatalf("Enabled 未收到调用方 ctx: %v", got)
	}
	if got := h.handleCtxs[0].Value(probeKey{}); got != "probe" {
		t.Fatalf("Handle 未收到调用方 ctx: %v", got)
	}
	rec := h.records[0]
	if rec.Message != "ctx-msg" || rec.Level != slog.LevelInfo {
		t.Fatalf("记录不符: msg=%q level=%v", rec.Message, rec.Level)
	}
	keys := recordKeys(rec)
	if len(keys) != 2 || keys[0] != "request_id" || keys[1] != "k" {
		t.Fatalf("字段顺序不符: %v", keys)
	}

	// 非 Context 函数也向 handler 传入非 nil ctx。
	logger.Info("plain-msg", "a", 1)
	if h.handleCtxs[1] == nil {
		t.Fatal("非 Context 函数传给 handler 的 ctx 不应为 nil")
	}

	// nil ctx 同样转为非 nil ctx。
	logger.InfoContext(nil, "nil-msg")
	if h.handleCtxs[2] == nil {
		t.Fatal("nil ctx 应被替换为 context.Background()")
	}

	// 等级未启用时只调用 Enabled，不调用 Handle。
	h2 := &recordingHandler{minLevel: slog.LevelError}
	slog.SetDefault(slog.New(h2))
	logger.WarnContext(ctx, "filtered")
	if len(h2.enabledCtxs) != 1 {
		t.Fatalf("Enabled 调用次数 = %d, want 1", len(h2.enabledCtxs))
	}
	if got := h2.enabledCtxs[0].Value(probeKey{}); got != "probe" {
		t.Fatalf("Enabled 未收到 ctx: %v", got)
	}
	if len(h2.handleCtxs) != 0 || len(h2.records) != 0 {
		t.Fatalf("未启用的等级不应调用 Handle: handles=%d records=%d", len(h2.handleCtxs), len(h2.records))
	}
}

func TestDefaultDelegationDynamic(t *testing.T) {
	buf1 := captureSlog(t, &slog.HandlerOptions{Level: slog.LevelDebug})
	logger.Info("first-backend")
	if !strings.Contains(buf1.String(), "first-backend") {
		t.Fatalf("第一个后端未收到日志: %q", buf1.String())
	}

	buf2 := &bytes.Buffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(buf2, &slog.HandlerOptions{Level: slog.LevelDebug})))
	logger.Info("second-backend")
	if !strings.Contains(buf2.String(), "second-backend") {
		t.Fatalf("切换 slog 默认后未委托到新后端: %q", buf2.String())
	}
	if strings.Contains(buf1.String(), "second-backend") {
		t.Fatalf("旧后端不应收到新日志: %q", buf1.String())
	}
}

func TestNewStdLogger(t *testing.T) {
	buf := captureSlog(t, &slog.HandlerOptions{Level: slog.LevelDebug, AddSource: true})
	std := logger.NewStdLogger(logger.LevelWarn)

	_, _, wantLine, _ := runtime.Caller(0)
	std.Printf("hello %d", 1)
	out := buf.String()
	buf.Reset()
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("期望恰好一行日志: %q", out)
	}
	line := strings.TrimSuffix(out, "\n")
	if !strings.HasPrefix(line, "time=") {
		t.Fatalf("不应带 log 包时间戳前缀: %q", line)
	}
	if strings.Count(out, "time=") != 1 {
		t.Fatalf("时间戳重复: %q", out)
	}
	if got, _ := textAttr(line, "level"); got != "WARN" {
		t.Fatalf("level = %q", got)
	}
	if !strings.Contains(line, "hello 1") {
		t.Fatalf("msg = %q", line)
	}
	src, ok := textAttr(line, "source")
	if !ok {
		t.Fatalf("缺少 source: %q", line)
	}
	want := fmt.Sprintf("internal/logger/logger_test.go:%d", wantLine+1)
	if !strings.HasSuffix(src, want) {
		t.Fatalf("source = %q, want suffix %q", src, want)
	}

	std.Printf("with newline\n")
	out = buf.String()
	buf.Reset()
	if strings.Count(out, "\n") != 1 || strings.Contains(out, "\n\n") {
		t.Fatalf("尾随换行不应产生空行: %q", out)
	}
	if !strings.Contains(out, "with newline") {
		t.Fatalf("msg 丢失: %q", out)
	}

	levels := []struct {
		level logger.Level
		want  string
	}{
		{logger.LevelDebug, "DEBUG"},
		{logger.LevelInfo, "INFO"},
		{logger.LevelWarn, "WARN"},
		{logger.LevelError, "ERROR"},
	}
	for _, tc := range levels {
		lstd := logger.NewStdLogger(tc.level)
		lstd.Printf("level-check")
		lout := buf.String()
		buf.Reset()
		if got, _ := textAttr(strings.TrimSpace(lout), "level"); got != tc.want {
			t.Fatalf("NewStdLogger(%v) level = %q, want %q", tc.level, got, tc.want)
		}
	}
}

func TestNewStdLoggerDelegatesCurrentBackend(t *testing.T) {
	buf1 := captureSlog(t, &slog.HandlerOptions{Level: slog.LevelDebug})
	std := logger.NewStdLogger(logger.LevelWarn)
	buf2 := &bytes.Buffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(buf2, &slog.HandlerOptions{Level: slog.LevelDebug})))

	std.Printf("after-swap")
	if !strings.Contains(buf2.String(), "after-swap") {
		t.Fatalf("NewStdLogger 应委托当前 slog 默认后端: %q", buf2.String())
	}
	if buf1.Len() != 0 {
		t.Fatalf("NewStdLogger 不应持有构造时快照: %q", buf1.String())
	}
}
