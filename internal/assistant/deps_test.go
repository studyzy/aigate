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

package assistant_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// moduleRoot 返回模块根目录：go test 以包目录为工作目录，向上两级即模块根。
func moduleRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("解析模块根目录失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("模块根目录缺少 go.mod: %v", err)
	}
	return root
}

// goCommand 构造在模块根目录执行的 go 命令。
func goCommand(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	goBin := "go"
	if root := runtime.GOROOT(); root != "" {
		candidate := filepath.Join(root, "bin", "go")
		if _, err := os.Stat(candidate); err == nil {
			goBin = candidate
		}
	}
	cmd := exec.Command(goBin, args...)
	cmd.Dir = moduleRoot(t)
	return cmd
}

// requireEntry 是 go.mod 中 require 块里的一条依赖声明。
type requireEntry struct {
	path     string
	version  string
	indirect bool
}

// parseRequires 解析 go.mod 的 require 块（含单行 require 写法）。
func parseRequires(t *testing.T, data string) []requireEntry {
	t.Helper()
	var entries []requireEntry
	inBlock := false
	for _, raw := range strings.Split(data, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		switch {
		case line == "require (":
			inBlock = true
			continue
		case inBlock && line == ")":
			inBlock = false
			continue
		case !inBlock && strings.HasPrefix(line, "require "):
			line = strings.TrimSpace(strings.TrimPrefix(line, "require "))
		case !inBlock:
			continue
		}
		indirect := strings.Contains(line, "// indirect")
		line = strings.SplitN(line, "//", 2)[0]
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("无法解析 go.mod 的 require 行: %q", raw)
		}
		entries = append(entries, requireEntry{path: fields[0], version: fields[1], indirect: indirect})
	}
	return entries
}

// TestDirectDependencies 断言 trpc-agent-go 以 v1.13.0 直接 required，且不引入 cgo 的 sqlite 驱动。
func TestDirectDependencies(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(moduleRoot(t), "go.mod"))
	if err != nil {
		t.Fatalf("读取 go.mod 失败: %v", err)
	}
	const (
		wantPath    = "trpc.group/trpc-go/trpc-agent-go"
		wantVersion = "v1.13.0"
	)
	found := false
	for _, entry := range parseRequires(t, string(raw)) {
		if entry.path == "github.com/mattn/go-sqlite3" {
			t.Errorf("go.mod 的 require 块不应包含 github.com/mattn/go-sqlite3（cgo 依赖）")
		}
		if entry.path != wantPath {
			continue
		}
		found = true
		if entry.indirect {
			t.Errorf("%s 必须是直接依赖，不能标记 // indirect", wantPath)
		}
		if entry.version != wantVersion {
			t.Errorf("%s 版本 = %q，期望 %q", wantPath, entry.version, wantVersion)
		}
	}
	if !found {
		t.Errorf("go.mod 的 require 块缺少直接依赖 %s %s", wantPath, wantVersion)
	}
}

// TestImportWhitelist 断言 internal/assistant 的直接导入落在白名单上界内，
// 且依赖闭包不含服务端、sqlite/mysql 会话或 graph sqlite 等禁止包。
func TestImportWhitelist(t *testing.T) {
	const modulePath = "trpc.group/trpc-go/trpc-agent-go"
	const modulePrefix = modulePath + "/"

	// allowedImports 是全局约束的白名单上界：非测试代码的直接导入只能落在此集合内。
	allowedImports := map[string]bool{
		modulePrefix + "runner":                           true,
		modulePrefix + "agent":                            true,
		modulePrefix + "agent/llmagent":                   true,
		modulePrefix + "tool":                             true,
		modulePrefix + "event":                            true,
		modulePrefix + "model":                            true,
		modulePrefix + "model/openai":                     true,
		modulePrefix + "session":                          true,
		modulePrefix + "session/noop":                     true,
		modulePrefix + "plugin/guardrail/approval/review": true,
		modulePrefix + "plugin":                           true,
		modulePrefix + "log":                              true,
	}
	// testOnlyImports 仅允许出现在测试文件；生产代码导入 session/inmemory 仍会被上界拒绝。
	testOnlyImports := map[string]bool{
		modulePrefix + "session/inmemory": true,
	}

	// 直接导入检查是白名单上界：codeexecutor 虽由白名单的 runner/llmagent 传递引入，
	// 但 assistant 自身不得直接依赖它。
	directOut, err := goCommand(t, "list", "-f", `{{join .Imports "\n"}}`, "./internal/assistant").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -f imports ./internal/assistant 失败: %v\n%s", err, directOut)
	}
	for _, imp := range splitLines(string(directOut)) {
		if strings.HasPrefix(imp, modulePath) && !allowedImports[imp] {
			t.Errorf("internal/assistant 直接导入了白名单之外的包: %s", imp)
		}
	}

	// 测试文件（含外部测试包）除白名单外仅额外允许测试专用包 session/inmemory。
	testOut, err := goCommand(t, "list", "-f", `{{join .TestImports "\n"}}{{"\n"}}{{join .XTestImports "\n"}}`, "./internal/assistant").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -f test imports ./internal/assistant 失败: %v\n%s", err, testOut)
	}
	for _, imp := range splitLines(string(testOut)) {
		if strings.HasPrefix(imp, modulePath) && !allowedImports[imp] && !testOnlyImports[imp] {
			t.Errorf("internal/assistant 测试文件直接导入了白名单之外的包: %s", imp)
		}
	}

	out, err := goCommand(t, "list", "-deps", "./internal/assistant").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps ./internal/assistant 失败: %v\n%s", err, out)
	}

	// 白名单是导入上界而非“必须导入”集合：不对冒烟导入逐个断言存在，
	// 后续任务替换冒烟引用后本测试仍成立；直接依赖保留由 TestDirectDependencies 保证。
	// 传递闭包禁止列表不含 codeexecutor：trpc-agent-go v1.13.0 的 runner/agent 自身传递依赖它，
	// 白名单内无法避免；assistant 直接导入层面已由上方白名单断言禁止。
	forbidden := []struct {
		desc string
		re   *regexp.Regexp
	}{
		{"plugin/guardrail 聚合包", regexp.MustCompile(`^trpc\.group/trpc-go/trpc-agent-go/plugin/guardrail$`)},
		{"session/sqlite", regexp.MustCompile(`^trpc\.group/trpc-go/trpc-agent-go/session/sqlite(/|$)`)},
		{"session/mysql", regexp.MustCompile(`^trpc\.group/trpc-go/trpc-agent-go/session/mysql(/|$)`)},
		{"server", regexp.MustCompile(`^trpc\.group/trpc-go/trpc-agent-go/server(/|$)`)},
		{"graph/checkpoint/sqlite", regexp.MustCompile(`^trpc\.group/trpc-go/trpc-agent-go/graph/checkpoint/sqlite(/|$)`)},
	}
	for _, dep := range splitLines(string(out)) {
		for _, pattern := range forbidden {
			if pattern.re.MatchString(dep) {
				t.Errorf("依赖图不应出现%s: %s", pattern.desc, dep)
			}
		}
	}
}

// splitLines 拆分命令输出为去空行的切片。
func splitLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}
