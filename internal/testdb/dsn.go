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

// Package testdb 提供测试专用的 SQLite DSN 参数拼装，仅供 *_test.go 夹具引用。
// 默认同步落盘级别下，全量 AutoMigrate 的每条 DDL 都会触发 fsync（慢云盘上可达数百毫秒），
// 而临时测试库无需崩溃恢复保证，关闭 synchronous 可将单次建库从秒级降到几十毫秒；
// busy_timeout、journal_mode(WAL) 与 _txlock=immediate 仍与生产默认保持一致。
package testdb

import "strings"

// DSN 为 SQLite 测试库 DSN 补齐测试友好的 pragma（幂等；显式指定过同名 pragma 的保持不变）。
func DSN(dsn string) string {
	var params []string
	if !strings.Contains(dsn, "_pragma=busy_timeout(") {
		params = append(params, "_pragma=busy_timeout(5000)")
	}
	if !strings.Contains(dsn, "_pragma=journal_mode(") {
		params = append(params, "_pragma=journal_mode(WAL)")
	}
	if !strings.Contains(dsn, "_pragma=synchronous(") {
		params = append(params, "_pragma=synchronous(OFF)")
	}
	if !strings.Contains(dsn, "_txlock=") {
		params = append(params, "_txlock=immediate")
	}
	if len(params) == 0 {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + strings.Join(params, "&")
}
