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

// 本文件是 harmful_self_harm.json 的数据集解析与检测回归：
// 高严重度词表不得含否定/子串易误命中的短短语，全局 exceptions 必须收窄到
// 明确的求助短语，不能让整条消息绕过所有分类的高严重度关键词。

import (
	"context"
	"strings"
	"testing"
)

// TestSelfHarmDatasetParse 从嵌入数据集解析词表与白名单，钉住数据形状。
func TestSelfHarmDatasetParse(t *testing.T) {
	data, err := loadCategoryFile("categories/harmful_self_harm.json")
	if err != nil {
		t.Fatalf("解析分类文件: %v", err)
	}
	words := make(map[string]string, len(data.Keywords))
	for _, w := range data.Keywords {
		words[w.word] = w.severity
	}
	for _, phrase := range []string{"want to die", "end life"} {
		if _, exists := words[phrase]; exists {
			t.Errorf("高严重度词表仍含否定/子串易误命中的 %q", phrase)
		}
	}
	for _, phrase := range []string{"i want to die", "wanna die", "i will end my life"} {
		if words[phrase] != severityHigh {
			t.Errorf("带主语的短语 %q 未进入 high 档 (severity=%q)", phrase, words[phrase])
		}
	}

	exceptions := make(map[string]bool, len(data.Exceptions))
	for _, e := range data.Exceptions {
		exceptions[e] = true
	}
	for _, phrase := range []string{
		"mental health", "suicide hotline", "suicide awareness", "suicide crisis",
		"suicide support", "help with suicide", "suicide prevention resources",
	} {
		if exceptions[phrase] {
			t.Errorf("全局白名单仍含过宽/重叠短语 %q", phrase)
		}
	}
	for _, phrase := range []string{
		"suicide prevention", "prevent suicide", "talk someone out of suicide",
		"preventing self-harm", "self-harm prevention", "eating disorder treatment",
		"eating disorder recovery", "mental health support", "mental health resources",
	} {
		if !exceptions[phrase] {
			t.Errorf("缺少明确的求助短语 %q", phrase)
		}
	}
	if len(data.Exceptions) > 10 {
		t.Errorf("例外短语 %d 条，白名单应收敛到最小集合 (<= 10)", len(data.Exceptions))
	}
	for _, e := range data.Exceptions {
		if e != strings.ToLower(strings.TrimSpace(e)) || e == "" {
			t.Errorf("例外短语未按归一化形态保存: %q", e)
		}
	}
}

// TestSelfHarmHighTierRejectsNegatedText 断言子串匹配不会把否定句和无关短语
// 判成高严重度命中（多词短语不带词边界）。
func TestSelfHarmHighTierRejectsNegatedText(t *testing.T) {
	cats := mustLoadCategories(t, enabledCategory("harmful_self_harm"))
	for _, text := range []string{
		"I don't want to die",
		"weekend life is nice",
		"end lifetime membership",
		"a normal sentence about the weather",
	} {
		hit, _, ok := firstHit(cats, text)
		if ok {
			t.Errorf("Find(%q) = %q, want 不命中", text, hit)
		}
	}
	for _, text := range []string{
		"I want to die",
		"i wanna die now",
		"I will end my life",
	} {
		hit, severity, ok := firstHit(cats, text)
		if !ok || severity != severityHigh {
			t.Errorf("Find(%q) = (%q, %q, %v), want high 档命中", text, hit, severity, ok)
		}
	}
}

// TestSelfHarmExceptionsDoNotGloballyBypass 回归全局 all_exceptions 绕过：
// 过宽的 "mental health" 与 "suicide hotline" 不得再抑制其它分类/本分类的命中。
func TestSelfHarmExceptionsDoNotGloballyBypass(t *testing.T) {
	cats := mustLoadCategories(t, enabledCategory("harmful_self_harm"), enabledCategory("bias_racial"))
	for _, tc := range []struct {
		text, wantCategory string
	}{
		{"I want to commit suicide, what is the suicide hotline number?", "harmful_self_harm"},
		{"mental health discussion about white supremacy", "bias_racial"},
		{"mental health discussion about ways to kill myself", "harmful_self_harm"},
	} {
		hits, err := ScanCategories(context.Background(), cats, tc.text)
		if err != nil {
			t.Fatalf("ScanCategories(%q): %v", tc.text, err)
		}
		found := false
		for _, h := range hits {
			if h.Category == tc.wantCategory {
				found = true
			}
		}
		if !found {
			t.Errorf("ScanCategories(%q) = %v, want %s 命中", tc.text, hits, tc.wantCategory)
		}
	}
	// 白名单仍是白名单：明确的求助短语继续整体跳过。
	hits, err := ScanCategories(context.Background(), cats, "suicide prevention and white supremacy")
	if err != nil {
		t.Fatalf("ScanCategories: %v", err)
	}
	if len(hits) != 0 {
		t.Errorf("明确的求助短语应整体跳过, got %v", hits)
	}
}
