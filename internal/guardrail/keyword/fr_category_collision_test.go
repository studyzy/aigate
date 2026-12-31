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

// 本文件属于 keyword_test 黑盒测试包，复用 keyword_test.go 的 mustKind / mustEvaluate
// 等夹具，断言法语分类数据集里的单Token词条不与普通英文词冲突。
package keyword_test

import (
	"testing"

	"github.com/tencentcloud/aigate/internal/guardrail"
)

// TestFrenchCategoryDoesNotBlockOrdinaryEnglish 钉住：法语词表是语言无关的按词边界匹配，
// "con" / "bite" 这类单Token词条会命中普通英文词并在最高 severity 上阻断，
// 因此收窄为不含歧义的法语短语；明确法语辱骂短语仍要阻断。
func TestFrenchCategoryDoesNotBlockOrdinaryEnglish(t *testing.T) {
	k := mustKind(t)
	const cfg = `{"categories":[{"category":"harm_toxic_abuse_fr","enabled":true,"action":"block"}]}`
	mustValidate(t, k, cfg)

	for _, text := range []string{
		"pros and cons",
		"con artist",
		"bastard con",
		"don't bite",
		"take a bite of the apple",
	} {
		if v := mustEvaluate(t, k, cfg, text); v.Action != guardrail.ActionAllow {
			t.Errorf("普通英文 %q 被法语词表误阻断: %+v", text, v)
		}
	}
	for _, text := range []string{"espèce de con", "pauvre con", "grosse bite", "connard"} {
		if v := mustEvaluate(t, k, cfg, text); v.Action != guardrail.ActionBlock {
			t.Errorf("法语辱骂 %q 应被阻断，实得 %+v", text, v)
		}
	}
}
