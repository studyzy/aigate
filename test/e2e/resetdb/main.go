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

// Command resetdb 重置 PostgreSQL 族测试库：重建 public schema 并导入指定的 DDL 文件。
// 只在测试夹具里使用；DDL 语句来源是仓库内的可信文件，不做参数化。
// -dsn 为空时回落到环境变量 AIGATE_E2E_DSN，避免口令出现在进程命令行（ps 可见）里。
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func main() {
	dsn := flag.String("dsn", "", "PostgreSQL-family DSN of an existing database (defaults to AIGATE_E2E_DSN)")
	schemaPath := flag.String("schema", "", "path to the DDL file to apply")
	flag.Parse()
	dsnValue := *dsn
	if dsnValue == "" {
		dsnValue = os.Getenv("AIGATE_E2E_DSN")
	}
	if dsnValue == "" || *schemaPath == "" {
		log.Fatal("both a DSN (-dsn or AIGATE_E2E_DSN) and -schema are required")
	}

	script, err := os.ReadFile(*schemaPath)
	if err != nil {
		log.Fatalf("read the schema file: %v", err)
	}

	db, err := sql.Open("pgx", dsnValue)
	if err != nil {
		log.Fatalf("open the database: %v", err)
	}
	defer db.Close()

	// 容器刚发布端口时 docker 代理可能先接受连接再重置，因此用真实协议 Ping 反复确认就绪。
	pingCtx, cancelPing := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancelPing()
	if err := waitForConnect(pingCtx, db); err != nil {
		log.Fatalf("connect to the database: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	// 先删后建 public schema，让每一轮都从全新安装状态出发。
	if _, err := db.ExecContext(ctx, "DROP SCHEMA IF EXISTS public CASCADE"); err != nil {
		log.Fatalf("drop schema public: %v", err)
	}
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA public"); err != nil {
		log.Fatalf("create schema public: %v", err)
	}
	if err := execStatements(ctx, db, string(script)); err != nil {
		log.Fatalf("apply the schema file: %v", err)
	}
}

// waitForConnect 反复 Ping 直到连上或超时，让 run.sh 可以紧接容器启动就调用本工具。
func waitForConnect(ctx context.Context, db *sql.DB) error {
	var lastErr error
	for {
		if err := db.PingContext(ctx); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return lastErr
		case <-time.After(time.Second):
		}
	}
}

// execStatements 逐条执行 DDL：按行拼接，行尾分号提交，跳过空行与 -- 开头的注释行。
func execStatements(ctx context.Context, db *sql.DB, script string) error {
	var sb strings.Builder
	for _, line := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		sb.WriteString(line)
		sb.WriteString("\n")
		if strings.HasSuffix(trimmed, ";") {
			stmt := strings.TrimSpace(sb.String())
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("statement %q: %w", firstLine(stmt), err)
			}
			sb.Reset()
		}
	}
	if rest := strings.TrimSpace(sb.String()); rest != "" {
		if _, err := db.ExecContext(ctx, rest); err != nil {
			return fmt.Errorf("final statement %q: %w", firstLine(rest), err)
		}
	}
	return nil
}

// firstLine 取语句首行，仅用于在错误信息里定位出错语句。
func firstLine(stmt string) string {
	if i := strings.IndexByte(stmt, '\n'); i >= 0 {
		return stmt[:i]
	}
	return stmt
}
