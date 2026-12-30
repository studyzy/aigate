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

package model

import (
	"strings"
	"testing"
)

func TestHasRowLock(t *testing.T) {
	cases := []struct {
		d    Dialect
		want bool
	}{
		{DialectSQLite, false},
		{DialectMySQL, true},
		{DialectPostgres, true},
	}
	for _, tc := range cases {
		if got := (&Store{dialect: tc.d}).hasRowLock(); got != tc.want {
			t.Errorf("hasRowLock(%s) = %v, want %v", tc.d, got, tc.want)
		}
	}
}

func TestUsageTurnKeyExprDialect(t *testing.T) {
	m := usageTurnKeyExprForDialect(DialectMySQL, "o")
	if !strings.Contains(m, "CONCAT('r:', o.id)") {
		t.Errorf("mysql expression = %q", m)
	}
	for _, d := range []Dialect{DialectPostgres, DialectSQLite} {
		got := usageTurnKeyExprForDialect(d, "o")
		if strings.Contains(got, "CONCAT") || !strings.Contains(got, "'r:' || o.id") {
			t.Errorf("%s expression = %q, want || form", d, got)
		}
	}
}
