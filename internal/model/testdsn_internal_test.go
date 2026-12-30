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

import "strings"

// fastSQLiteDSN 为同包白盒测试构造关闭 synchronous 的测试库 DSN。
// testdb.Seed 依赖 model，同包测试不能直接 import testdb（会形成测试循环依赖）。
func fastSQLiteDSN(dsn string) string {
	extra := []string{}
	if !strings.Contains(dsn, "_pragma=synchronous(") {
		extra = append(extra, "_pragma=synchronous(OFF)")
	}
	if len(extra) == 0 {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + strings.Join(extra, "&")
}
