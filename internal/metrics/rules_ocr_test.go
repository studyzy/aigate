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

package metrics_test

// 告警规则加载期的未知字段校验测试。

import (
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/metrics"
)

// TestParseRulesRejectsUnknownFields：拼错的键必须在启动期报错，
// 否则会被静默丢弃成空规则集并关闭内置告警。
func TestParseRulesRejectsUnknownFields(t *testing.T) {
	cases := []struct{ name, raw, keyword string }{
		{"顶层 rules 拼成 rule", `{"rule":[` + validRule + `]}`, "unknown field"},
		{"规则内 min_samples 拼错", rulesJSON(`{"name":"a","kind":"error_rate","threshold":0.1,"window":"5m","cooldown":"1m","min_sample":3}`), "unknown field"},
		{"规则内 kind 拼成 types", rulesJSON(`{"name":"a","types":"error_rate","threshold":0.1,"window":"5m","cooldown":"1m"}`), "unknown field"},
		{"未知顶层键", `{"rules":[],"extra":1}`, "unknown field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := metrics.ParseRules(tc.raw)
			if err == nil {
				t.Fatalf("非法配置被接受：%+v", got)
			}
			if !strings.Contains(err.Error(), tc.keyword) {
				t.Errorf("错误文案 %q 未包含 %q", err.Error(), tc.keyword)
			}
		})
	}

	// 合法配置仍按原契约加载。
	got, err := metrics.ParseRules(rulesJSON(validRule))
	if err != nil || len(got) != 1 || got[0].Name != "r" {
		t.Fatalf("合法规则加载失败：(%+v, %v)", got, err)
	}
}
