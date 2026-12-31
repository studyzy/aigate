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

package testdb_test

import (
	"testing"

	"github.com/tencentcloud/aigate/internal/testdb"
)

func TestDSN(t *testing.T) {
	got := testdb.DSN("/tmp/a.db")
	want := "/tmp/a.db?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(OFF)&_txlock=immediate"
	if got != want {
		t.Fatalf("DSN(%q) = %q, want %q", "/tmp/a.db", got, want)
	}
	// 幂等：重复包装不叠加 pragma
	if again := testdb.DSN(got); again != got {
		t.Fatalf("重复包装结果变化: %q", again)
	}
	// 显式指定 pragma 的库（如 foreign_keys）保留原设置并补齐同步关闭
	custom := testdb.DSN("file:/tmp/b.db?_pragma=foreign_keys(0)")
	wantCustom := "file:/tmp/b.db?_pragma=foreign_keys(0)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(OFF)&_txlock=immediate"
	if custom != wantCustom {
		t.Fatalf("custom DSN = %q, want %q", custom, wantCustom)
	}
}
