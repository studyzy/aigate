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
		Columns:   []clause.Column{{Name: "date"}},
		DoUpdates: clause.Assignments(map[string]any{"request_count": clause.Expr{SQL: "request_count + ?", Vars: []any{1}}}),
	}}, b)
	if got := b.String(); !strings.HasPrefix(got, `ON DUPLICATE KEY UPDATE "request_count"=`) {
		t.Fatalf("got %q", got)
	}
	if len(b.vars) != 1 {
		t.Fatalf("vars = %v, want one expression passed to AddVar", b.vars)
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
