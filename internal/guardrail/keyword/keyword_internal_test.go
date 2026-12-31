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

package keyword

// 本文件是 keyword 的白盒测试：只用来断言请求路径上的编译缓存复用，
// 避免 3970 条分类正则与 812 条 exceptions 每次 Evaluate 重编译。

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/guardrail/preset"
)

// TestCategoryRulesetCached 断言分类与词表共用同一份已编译规则集缓存。
func TestCategoryRulesetCached(t *testing.T) {
	k := &kind{}
	cfg := json.RawMessage(`{"categories":[` +
		`{"category":"harm_toxic_abuse","enabled":true,"action":"block"},` +
		`{"category":"harmful_child_safety","enabled":true,"action":"block"}]}`)
	in := &guardrail.EvalInput{Texts: []string{"the minor said bullshit"}, Event: guardrail.EventPreCall}
	for i := 0; i < 3; i++ {
		v, err := k.Evaluate(context.Background(), in, cfg)
		if err != nil {
			t.Fatalf("第 %d 次 Evaluate 失败: %v", i+1, err)
		}
		if v.Action != guardrail.ActionBlock {
			t.Fatalf("第 %d 次 Action = %q, want block", i+1, v.Action)
		}
	}
	cached := k.cache.Load()
	if cached == nil {
		t.Fatal("Evaluate 后缓存为空")
	}
	rs, err := k.rulesetFor(cfg)
	if err != nil {
		t.Fatalf("rulesetFor: %v", err)
	}
	if rs != cached.rs {
		t.Fatal("同一份配置重新编译了规则集（缓存未命中）")
	}
	if len(rs.categories) != 2 || len(rs.categoryActions) != 2 {
		t.Fatalf("已编译分类 = %d/%d, want 2/2", len(rs.categories), len(rs.categoryActions))
	}
	// 不同配置必须重新编译，不能串用上一份缓存。
	other := json.RawMessage(`{"categories":[{"category":"harmful_self_harm","enabled":true,"action":"log"}]}`)
	otherRS, err := k.rulesetFor(other)
	if err != nil {
		t.Fatalf("rulesetFor(另一份配置): %v", err)
	}
	if otherRS == rs || len(otherRS.categories) != 1 {
		t.Fatal("换配置后未重新编译分类")
	}
}

// TestResolveHitsOverlapFilterMatchesQuadraticReference 钉住：双指针扫出的 flag
// 保留集合必须与「逐条 × 全部 mask 组」的朴素判定完全一致。
func TestResolveHitsOverlapFilterMatchesQuadraticReference(t *testing.T) {
	var hits []hit
	var refFlags []hit
	for ti := 0; ti < 3; ti++ {
		for j := 0; j < 40; j++ {
			hits = append(hits, hit{
				textIndex: ti, span: preset.Span{Start: j * 10, End: j*10 + 6},
				action: guardrail.ActionMask, rule: rule{name: "mask"},
			})
		}
		for j := 0; j < 40; j++ {
			f := hit{
				textIndex: ti, span: preset.Span{Start: j*10 + (j%7)*2, End: j*10 + (j%7)*2 + 5},
				action: guardrail.ActionFlag, rule: rule{name: "flag"},
			}
			hits = append(hits, f)
			refFlags = append(refFlags, f)
		}
	}
	groups, got := resolveHits(hits)
	var want []hit
	for _, f := range refFlags {
		covered := false
		for _, g := range groups {
			if g.textIndex == f.textIndex && f.span.Start < g.span.End && g.span.Start < f.span.End {
				covered = true
				break
			}
		}
		if !covered {
			want = append(want, f)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("保留 flag 数 = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].textIndex != want[i].textIndex || got[i].span != want[i].span {
			t.Fatalf("keptFlags[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestRuleFindAllBudgetAndContext 钉住逐次扫描的命中数预算、ctx 检查与 firstOnly。
func TestRuleFindAllBudgetAndContext(t *testing.T) {
	r := rule{re: regexp.MustCompile("a")}
	text := strings.Repeat("a", maxMatchSpansPerText+1)

	if _, err := r.findAll(context.Background(), text, false); !errors.Is(err, guardrail.ErrGuardrailUnavailable) {
		t.Fatalf("超预算应返回护栏失败，实得 %v", err)
	}
	// 超预算对 firstOnly 同样是护栏失败，绝不静默放行。
	if _, err := r.findAll(context.Background(), text, true); !errors.Is(err, guardrail.ErrGuardrailUnavailable) {
		t.Fatalf("firstOnly 超预算也应返回护栏失败，实得 %v", err)
	}
	spans, err := r.findAll(context.Background(), strings.Repeat("a", 100), true)
	if err != nil || len(spans) != 1 || spans[0] != (preset.Span{Start: 0, End: 1}) {
		t.Fatalf("firstOnly = %v, err=%v, want 首个区间且无错误", spans, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.findAll(ctx, strings.Repeat("a", 100), false); !errors.Is(err, context.Canceled) {
		t.Fatalf("区间转换应检查 ctx，实得 %v", err)
	}
	// 零宽匹配不得死循环，也不能当成有效命中。
	empty := rule{re: regexp.MustCompile("a*")}
	got, err := empty.findAll(context.Background(), strings.Repeat("b", 8), false)
	if err != nil {
		t.Fatalf("零宽匹配扫描失败: %v", err)
	}
	for _, s := range got {
		if s.End > s.Start {
			t.Fatalf("零宽正则不该产生非零宽区间: %+v", got)
		}
	}
}

// zeroWidthFirstMatcher 的首个命中是零宽区间，用来钉住 preset.Matcher 路径的
// firstOnly 也不能拿零宽首命中当结果。
type zeroWidthFirstMatcher struct{}

func (*zeroWidthFirstMatcher) Name() string          { return "zero_width_first" }
func (*zeroWidthFirstMatcher) Category() string      { return "test" }
func (*zeroWidthFirstMatcher) DefaultAction() string { return "" }
func (*zeroWidthFirstMatcher) Description() string   { return "" }
func (*zeroWidthFirstMatcher) Contextual() bool      { return false }
func (*zeroWidthFirstMatcher) FindAll(string) []preset.Span {
	return []preset.Span{{Start: 0, End: 0}, {Start: 6, End: 12}, {Start: 20, End: 26}}
}

// TestRuleFindAllFirstOnlySkipsZeroWidth 钉住 firstOnly 的两条路径都返回首个
// **非零宽**命中，且不改变 ^/$ 锚点语义（仍是一次有界 FindAllStringIndex）。
func TestRuleFindAllFirstOnlySkipsZeroWidth(t *testing.T) {
	const text = "hello secret world"
	want := preset.Span{Start: strings.Index(text, "secret"), End: strings.Index(text, "secret") + len("secret")}

	re := rule{re: regexp.MustCompile("(secret)?")}
	spans, err := re.findAll(context.Background(), text, true)
	if err != nil {
		t.Fatalf("regex 路径 findAll: %v", err)
	}
	if len(spans) != 1 || spans[0] != want {
		t.Fatalf("regex 路径 firstOnly = %+v, want [%+v]", spans, want)
	}

	m := rule{matcher: &zeroWidthFirstMatcher{}}
	spans, err = m.findAll(context.Background(), text, true)
	if err != nil {
		t.Fatalf("matcher 路径 findAll: %v", err)
	}
	if len(spans) != 1 || spans[0] != want {
		t.Fatalf("matcher 路径 firstOnly = %+v, want [%+v]", spans, want)
	}

	// 只含零宽命中时返回空，不伪造命中。
	empty := rule{re: regexp.MustCompile("a*")}
	spans, err = empty.findAll(context.Background(), strings.Repeat("b", 8), true)
	if err != nil || len(spans) != 0 {
		t.Fatalf("纯零宽输入 firstOnly = %+v, err=%v, want 空", spans, err)
	}
}
