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
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPostgresParseConfigDefaults(t *testing.T) {
	cfg, err := parsePostgresConfig(json.RawMessage("{\"dsn\":\"postgres://u:p@127.0.0.1:5432/requestlog?sslmode=disable\"}"))
	if err != nil {
		t.Fatalf("parsePostgresConfig: %v", err)
	}
	if cfg.RetentionDays != defaultPostgresRetentionDays {
		t.Errorf("默认保留期 = %d, want %d", cfg.RetentionDays, defaultPostgresRetentionDays)
	}
}

func TestPostgresUninitializedMethods(t *testing.T) {
	p := &postgresPlugin{}
	ctx := context.Background()
	if err := p.Write(ctx, nil); err != nil {
		t.Errorf("空批次应忽略初始化状态：%v", err)
	}
	if err := p.Write(ctx, []Entry{{ID: "a"}}); err == nil {
		t.Error("未初始化 Write 应报错")
	}
	if _, err := p.Search(ctx, Query{}); err == nil {
		t.Error("未初始化 Search 应报错")
	}
	if _, err := p.Get(ctx, "a"); err == nil {
		t.Error("未初始化 Get 应报错")
	}
	if _, err := p.Prune(ctx, time.Now()); err == nil {
		t.Error("未初始化 Prune 应报错")
	}
	if p.Retention() != 0 {
		t.Error("未初始化 Retention 应为 0")
	}
	if err := p.Close(); err != nil {
		t.Errorf("未初始化 Close 应安全：%v", err)
	}
	if err := p.Close(); err != nil {
		t.Errorf("重复 Close 应幂等：%v", err)
	}
}

func TestBuildPostgresWhereEscapesLike(t *testing.T) {
	bs := string(rune(92))
	where, args := buildPostgresWhere(Query{Q: "a%b_c" + bs + "d"})
	if !strings.Contains(where, "ESCAPE") || len(args) != 2 {
		t.Fatalf("where=%q, args=%v", where, args)
	}
	like := args[0].(string)
	want := "%a" + bs + "%b" + bs + "_c" + bs + bs + "d%"
	if like != want {
		t.Errorf("LIKE 转义结果不符：got %q, want %q", like, want)
	}
}
