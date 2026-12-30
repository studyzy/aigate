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

import "gorm.io/gorm/clause"

const openGaussOnConflictClause = "ON CONFLICT"

func openGaussClauseBuilders() map[string]clause.ClauseBuilder {
	return map[string]clause.ClauseBuilder{openGaussOnConflictClause: buildOpenGaussOnConflict}
}

// buildOpenGaussOnConflict 把 GORM 的 ON CONFLICT 子句改写为 openGauss 的
// INSERT ... ON DUPLICATE KEY UPDATE 语法（非 uq 的普通 SELECT 列按 openGauss 文档用 VALUES(col) 引用）。
func buildOpenGaussOnConflict(c clause.Clause, builder clause.Builder) {
	onConflict, ok := c.Expression.(clause.OnConflict)
	if !ok {
		c.Build(builder)
		return
	}
	builder.WriteString("ON DUPLICATE KEY UPDATE ")
	if onConflict.DoNothing || len(onConflict.DoUpdates) == 0 {
		builder.WriteString("NOTHING")
		return
	}
	for idx, assignment := range onConflict.DoUpdates {
		if idx > 0 {
			builder.WriteByte(',')
		}
		builder.WriteQuoted(assignment.Column)
		builder.WriteByte('=')
		if column, ok := assignment.Value.(clause.Column); ok && column.Table == "excluded" {
			column.Table = ""
			builder.WriteString("VALUES(")
			builder.WriteQuoted(column)
			builder.WriteByte(')')
			continue
		}
		builder.AddVar(builder, assignment.Value)
	}
}
