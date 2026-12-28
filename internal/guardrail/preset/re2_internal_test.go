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

package preset

// 本文件是 re2.go 的白盒回归：转义感知的 \b 剥离、\B 显式拒绝，
// 以及尾部边界回溯不再受 256 字节窗口 / 换行限制。

import (
	"strings"
	"testing"
)

// TestStripWordBoundariesIsEscapeAware 断言只剥掉真正的词边界转义：
// 字面反斜线 + b、字符类里的 \b 都不动，\B 显式报错。
func TestStripWordBoundariesIsEscapeAware(t *testing.T) {
	for _, tc := range []struct {
		pattern, want string
	}{
		{`\bfoo\b`, `foo`},
		{`a\\b`, `a\\b`},
		{`a\\b\b`, `a\\b`},
		{`[\b]a`, `[\b]a`},
		{`[\b]a\b`, `[\b]a`},
		{`a\.b`, `a\.b`},
	} {
		got, err := stripWordBoundaries(tc.pattern)
		if err != nil {
			t.Fatalf("stripWordBoundaries(%q) 报错: %v", tc.pattern, err)
		}
		if got != tc.want {
			t.Errorf("stripWordBoundaries(%q) = %q, want %q", tc.pattern, got, tc.want)
		}
	}
	if _, err := stripWordBoundaries(`\Bfoo`); err == nil {
		t.Fatal("含 \\B 的模式必须显式报错")
	}
}

// TestBoundaryPatternLiteralBackslashB 回归全局 ReplaceAll：字面 \\b 会留下悬空反斜线，
// 旧实现在加载期直接 panic；字符类里的 \b 按 Python 语义编译为退格符。
func TestBoundaryPatternLiteralBackslashB(t *testing.T) {
	p := newBoundaryPattern("test", `a\\b`)
	if !p.fullMatch(`a\b`) {
		t.Fatal("字面反斜线 + b 的模式应整段匹配 a\\b")
	}
	if p.fullMatch("ab") {
		t.Fatal("字面反斜线 + b 不应匹配 ab")
	}
	// Go 不解析 Python 的 [\b]，走 syntax.Parse 的兜底分支；同样不能 panic 或剥掉 \b。
	backspace := newBoundaryPattern("test", `[\b]a`)
	if !backspace.fullMatch("\ba") {
		t.Fatal("字符类里的 \\b 应按退格符处理")
	}
}

// TestBoundaryPatternRejectsNoWordBoundary 断言 \B 不被静默当作 \b 重放。
func TestBoundaryPatternRejectsNoWordBoundary(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("含 \\B 的模式应 panic，而不是静默退化")
		}
	}()
	_ = newBoundaryPattern("test", `\Bfoo`)
}

// TestBacktrackEndBeyondOldWindow 回归 256 字节窗口与换行截断：generic_api_key 的
// {20,} 可以匹配 300 字节的带引号令牌，Python 会回溯可选的收尾引号，命中区间
// 必须停在收尾引号之前；[\s:=]+ 还能跨行。
func TestBacktrackEndBeyondOldWindow(t *testing.T) {
	m, ok := Lookup("generic_api_key")
	if !ok {
		t.Fatal("预置 generic_api_key 不存在")
	}
	const prefix = `API_KEY: "`
	token := strings.Repeat("a", 300)
	text := prefix + token + `" tail`
	want := Span{Start: 0, End: len(prefix) + len(token)}
	if got := m.FindAll(text); len(got) != 1 || got[0] != want {
		t.Errorf("长带引号令牌 FindAll = %v, want [%v]", got, want)
	}

	// 换行出现在模式中间的 [\s:=]+ 里，回溯不能以换行为界停住。
	multiLine := `API_KEY:` + "\n" + `"` + token + `"`
	wantMulti := Span{Start: 0, End: len(`API_KEY:`+"\n"+`"`) + len(token)}
	if got := m.FindAll(multiLine); len(got) != 1 || got[0] != wantMulti {
		t.Errorf("跨行 FindAll = %v, want [%v]", got, wantMulti)
	}
}

// TestBacktrackEndKeepsPythonBacktrackingOrder 断言结尾回溯按 Python 的结构选择顺序，
// 而不是只探测最长的那个结尾（可选收尾引号被回溯时命中区间要缩短）。
func TestBacktrackEndKeepsPythonBacktrackingOrder(t *testing.T) {
	m, ok := Lookup("generic_api_key")
	if !ok {
		t.Fatal("预置 generic_api_key 不存在")
	}
	const prefix = `apikey=` + `"`
	token := strings.Repeat("b", 24)
	end := len(prefix) + len(token)
	for _, tc := range []struct {
		suffix string
		end    int
	}{
		{`"x`, end + 1}, // 引号后是单词字符，\b 成立，收尾引号被纳入命中
		{`" `, end},     // 引号后是非单词字符，\b 失败，Python 回退可选引号
		{`"`, end},
		{``, end},
	} {
		text := prefix + token + tc.suffix
		want := Span{Start: 0, End: tc.end}
		if got := m.FindAll(text); len(got) != 1 || got[0] != want {
			t.Errorf("suffix=%q FindAll = %v, want [%v]", tc.suffix, got, want)
		}
	}
}

// TestBacktrackEndWordClassMatchesBoundary 回归 Unicode 词类一致性：trail 的
// 非单词类必须与 wordBoundaryAt 同源（\p{Nd}，不含 Nl/No），否则 \p{No} 后缀
// 会让结尾回溯找不到可行上界，命中被静默丢弃。
func TestBacktrackEndWordClassMatchesBoundary(t *testing.T) {
	p := newBoundaryPattern("test", `\bfoo\b`)
	if len(p.branches) != 1 || p.branches[0].trail == nil {
		t.Fatal("带尾边界的分支必须编译 trail")
	}
	wantTrail := `(?i)\A(?:foo)(?:$|[^` + unicodeWordClassInner + `])`
	if got := p.branches[0].trail.String(); got != wantTrail {
		t.Fatalf("trail = %q, want %q", got, wantTrail)
	}

	m, ok := Lookup("generic_api_key")
	if !ok {
		t.Fatal("预置 generic_api_key 不存在")
	}
	const prefix = `API_KEY: "`
	token := strings.Repeat("c", 24)
	// ½(U+00BD, No)、²(U+00B2, No)、Ⅷ(U+2167, Nl) 都不是本项目的单词字符。
	for _, suffix := range []string{`"½`, `"²`, `"Ⅷ`, `"½x`} {
		text := prefix + token + suffix
		want := Span{Start: 0, End: len(prefix) + len(token)}
		if got := m.FindAll(text); len(got) != 1 || got[0] != want {
			t.Errorf("suffix=%q FindAll = %v, want [%v]", suffix, got, want)
		}
	}
}
