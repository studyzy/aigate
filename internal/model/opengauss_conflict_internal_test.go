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

	"gorm.io/gorm/clause"
)

type fakeClauseBuilder struct {
	strings.Builder
	vars []any
}

func (b *fakeClauseBuilder) WriteQuoted(field interface{}) {
	if c, ok := field.(clause.Column); ok {
		_, _ = b.WriteString(`"` + c.Name + `"`)
		return
	}
	_, _ = b.WriteString("?")
}
func (b *fakeClauseBuilder) AddVar(_ clause.Writer, vars ...interface{}) {
	b.vars = append(b.vars, vars...)
	for _, v := range vars {
		// 模拟 GORM 对 clause.Expr 的原样展开：SQL 文本逐字写入，? 交由参数绑定。
		if expr, ok := v.(clause.Expr); ok {
			_, _ = b.WriteString(expr.SQL)
		}
	}
}
func (b *fakeClauseBuilder) AddError(err error) error { return err }

func TestOpenGaussOnConflictDoNothing(t *testing.T) {
	b := &fakeClauseBuilder{}
	buildOpenGaussOnConflict(clause.Clause{Expression: clause.OnConflict{DoNothing: true}}, b)
	if got := b.String(); got != "ON DUPLICATE KEY UPDATE NOTHING" {
		t.Fatalf("got %q", got)
	}
}

func TestOpenGaussOnConflictAssignmentColumns(t *testing.T) {
	b := &fakeClauseBuilder{}
	buildOpenGaussOnConflict(clause.Clause{Expression: clause.OnConflict{
		Columns:   []clause.Column{{Name: "date"}},
		DoUpdates: clause.AssignmentColumns([]string{"note", "updated_at"}),
	}}, b)
	want := `ON DUPLICATE KEY UPDATE "note"=VALUES("note"),"updated_at"=VALUES("updated_at")`
	if got := b.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestOpenGaussOnConflictAssignmentExpr(t *testing.T) {
	b := &fakeClauseBuilder{}
	buildOpenGaussOnConflict(clause.Clause{Expression: clause.OnConflict{
		Columns: []clause.Column{{Name: "date"}},
		DoUpdates: clause.Assignments(map[string]any{
			"request_count": clause.Expr{SQL: "daily_usage_summaries.request_count + ?", Vars: []any{1}},
		}),
	}}, b)
	want := `ON DUPLICATE KEY UPDATE "request_count"=daily_usage_summaries.request_count + ?`
	if got := b.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if len(b.vars) != 1 {
		t.Fatalf("vars = %v, want one expression passed to AddVar", b.vars)
	}
}

// TestOpenGaussOnConflictQualifiedTargetExpressions 覆盖模型修复引入的带表名限定的目标列表达式：
// openGauss 的 ON DUPLICATE KEY UPDATE 改写必须把表达式 SQL 原样输出（含引号限定的写法），
// 不得重写或剔除表名，否则目标列与入参列（VALUES(col)）会混淆。
func TestOpenGaussOnConflictQualifiedTargetExpressions(t *testing.T) {
	b := &fakeClauseBuilder{}
	buildOpenGaussOnConflict(clause.Clause{Expression: clause.OnConflict{
		Columns: []clause.Column{{Name: "date"}, {Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"request_count": clause.Expr{SQL: "daily_usage_summaries.request_count + 1"},
			"total_tokens":  clause.Expr{SQL: "daily_usage_summaries.total_tokens + ?", Vars: []any{int64(12)}},
			"prompt_tokens": clause.Expr{SQL: "daily_usage_summaries.prompt_tokens + ?", Vars: []any{int64(7)}},
			"latency_sum_ms": clause.Expr{
				SQL:  `"daily_usage_models"."latency_sum_ms" + ?`,
				Vars: []any{int64(5)},
			},
			"request_count_ua": clause.Expr{SQL: "agent_ua_samples.request_count + 1"},
		}),
	}}, b)
	want := `ON DUPLICATE KEY UPDATE "latency_sum_ms"="daily_usage_models"."latency_sum_ms" + ?,` +
		`"prompt_tokens"=daily_usage_summaries.prompt_tokens + ?,` +
		`"request_count"=daily_usage_summaries.request_count + 1,` +
		`"request_count_ua"=agent_ua_samples.request_count + 1,` +
		`"total_tokens"=daily_usage_summaries.total_tokens + ?`
	if got := b.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if len(b.vars) != 5 {
		t.Fatalf("vars = %v, want five expressions passed to AddVar", b.vars)
	}
}

func TestOpenConfigOpenGaussConflictBuilder(t *testing.T) {
	if openConfig(DBTypeOpenGauss).ClauseBuilders["ON CONFLICT"] == nil {
		t.Fatal("openGauss config is missing the ON CONFLICT clause builder")
	}
	for _, dbType := range []string{DBTypeMySQL, DBTypePostgres, DBTypeKingbase, DBTypeSQLite} {
		if openConfig(dbType).ClauseBuilders["ON CONFLICT"] != nil {
			t.Fatalf("%s config must keep the default ON CONFLICT builder", dbType)
		}
	}
}
