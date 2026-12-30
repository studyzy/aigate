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

package requestlog

import (
	"strings"
	"testing"
	"time"
)

func TestNormalizeMySQLDSN(t *testing.T) {
	out, err := normalizeMySQLDSN("u:p@tcp(127.0.0.1:3306)/requestlog")
	if err != nil {
		t.Fatalf("normalizeMySQLDSN: %v", err)
	}
	if !strings.Contains(out, "parseTime=true") || (strings.Contains(out, "loc=") && !strings.Contains(out, "loc=UTC")) {
		t.Errorf("应强制 parseTime 与 UTC loc：%q", out)
	}
	if _, err := normalizeMySQLDSN("u:p@tcp(127.0.0.1:3306)/"); err == nil {
		t.Error("缺少库名应报错")
	}
}

func TestBuildMySQLWhereEscapesLike(t *testing.T) {
	bs := string(rune(92))
	where, args := buildMySQLWhere(Query{
		Start: func() *time.Time { t := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC); return &t }(),
		Q:     "a%b_c" + bs + "d",
	})
	if !strings.Contains(where, "ESCAPE") || len(args) != 3 {
		t.Fatalf("where=%q, args=%v", where, args)
	}
	like := args[1].(string)
	want := "%a" + bs + "%b" + bs + "_c" + bs + bs + "d%"
	if like != want {
		t.Errorf("LIKE 转义结果不符：got %q, want %q", like, want)
	}
}
