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

package testdb

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
)

var (
	templateOnce sync.Once
	templateData []byte
	templateErr  error
)

// Seed 在 model.Open 之前把预建表结构的模板库字节写入目标 SQLite 文件路径，
// 使测试夹具无需再对每个临时库执行全量 AutoMigrate（在 -race 下单次 AutoMigrate
// 需数百毫秒，而模板写盘 + Open 仅几十毫秒）。
// dsn 可以是纯路径或带 _pragma 查询串的 SQLite DSN；模板仅在进程内构建一次。
func Seed(t testing.TB, dsn string) {
	t.Helper()
	templateOnce.Do(func() {
		dir, err := os.MkdirTemp("", "aigate-testdb-template-")
		if err != nil {
			templateErr = err
			return
		}
		defer os.RemoveAll(dir)
		tmplPath := filepath.Join(dir, "template.db")
		store, err := model.Open(model.DBTypeSQLite, DSN(tmplPath))
		if err != nil {
			templateErr = err
			return
		}
		if err := store.AutoMigrate(); err != nil {
			_ = store.Close()
			templateErr = err
			return
		}
		if err := store.Close(); err != nil {
			templateErr = err
			return
		}
		templateData, templateErr = os.ReadFile(tmplPath)
	})
	if templateErr != nil {
		t.Fatalf("build sqlite template: %v", templateErr)
	}
	path := strings.TrimPrefix(dsn, "file:")
	if idx := strings.IndexByte(path, '?'); idx >= 0 {
		path = path[:idx]
	}
	if err := os.WriteFile(path, templateData, 0600); err != nil {
		t.Fatalf("seed sqlite template: %v", err)
	}
}
