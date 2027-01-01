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

package proxy

// 本文件钉住透传模块计量适配器（passthroughMeter 的三个实现）的纯逻辑：
// 数量只在入口原有口径下产生，判定与字段提取在流结束后各按一次。

import (
	"testing"

	"github.com/tencentcloud/aigate/internal/customusage"
)

func TestToolsPassthroughMeterQuantity(t *testing.T) {
	m := &toolsPassthroughMeter{parser: newToolsBillableParser(toolsResultSearch)}
	m.Feed([]byte(`{"results":[1]}`))
	if got := m.Quantity(200); got != 1 {
		t.Fatalf("quantity = %d, want 1", got)
	}
	empty := &toolsPassthroughMeter{parser: newToolsBillableParser(toolsResultSearch)}
	empty.Feed([]byte(`{"results":[]}`))
	if got := empty.Quantity(200); got != 0 {
		t.Fatalf("empty quantity = %d, want 0", got)
	}
}

func TestPerCallMeterQuantity(t *testing.T) {
	if got := (perCallMeter{}).Quantity(200); got != 1 {
		t.Fatalf("quantity = %d, want 1", got)
	}
	if got := (perCallMeter{}).Quantity(404); got != 1 {
		t.Fatalf("quantity = %d, want 1 regardless of status", got)
	}
}

func TestCustomFieldMeterQuantity(t *testing.T) {
	m := &customFieldMeter{
		parser:      customusage.NewParser("application/json", "usage.total_tokens", "last"),
		route:       "route",
		contentType: "application/json",
	}
	m.Feed([]byte(`{"usage":{"total_tokens":42}}`))
	if got := m.Quantity(200); got != 42 {
		t.Fatalf("quantity = %d, want 42", got)
	}
	miss := &customFieldMeter{
		parser:      customusage.NewParser("application/json", "usage.total_tokens", "last"),
		route:       "route",
		contentType: "application/json",
	}
	miss.Feed([]byte(`{"ok":true}`))
	if got := miss.Quantity(200); got != 0 {
		t.Fatalf("miss quantity = %d, want 0", got)
	}
}
