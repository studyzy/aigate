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

package requestlog_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/tencentcloud/aigate/internal/requestlog"
)

// 纯配置单测不依赖真实 MySQL；真实库集成测试通过环境变量 AIGATE_TEST_REQUESTLOG_MYSQL_DSN
// 指定一个专用测试库后启用（首个集成测试前后会 DROP 该库下的 request_logs 表，切勿指向业务库）。

func TestMySQL_Registered(t *testing.T) {
	found := false
	for _, n := range requestlog.Names() {
		if n == "mysql" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Names() 未包含 mysql：%v", requestlog.Names())
	}
	_, err := requestlog.Open(context.Background(), "mysql-not-exist", json.RawMessage("{}"))
	if err == nil || !strings.Contains(err.Error(), "mysql") {
		t.Fatalf("未知实现报错应列出可用实现 mysql：%v", err)
	}
}

func TestMySQL_ConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"nil raw", ""},
		{"empty object missing dsn", "{}"},
		{"empty dsn", "{\"dsn\":\"\"}"},
		{"blank dsn", "{\"dsn\":\"  \"}"},
		{"non object", "[]"},
		{"unknown key", "{\"dsn\":\"u:p@tcp(127.0.0.1:3306)/x\",\"retention_day\":5}"},
		{"negative retention", "{\"dsn\":\"u:p@tcp(127.0.0.1:3306)/x\",\"retention_days\":-1}"},
		{"too large retention", "{\"dsn\":\"u:p@tcp(127.0.0.1:3306)/x\",\"retention_days\":36501}"},
		{"missing db name", "{\"dsn\":\"u:p@tcp(127.0.0.1:3306)/\"}"},
		{"malformed dsn", "{\"dsn\":\"://bad-dsn\"}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw json.RawMessage
			if tc.raw != "" {
				raw = json.RawMessage(tc.raw)
			}
			p, err := requestlog.Open(context.Background(), "mysql", raw)
			if err == nil || p != nil {
				t.Fatalf("非法配置应拒绝启动：p=%v, err=%v", p, err)
			}
		})
	}
}

func TestMySQL_UnreachableDSN(t *testing.T) {
	raw := json.RawMessage("{\"dsn\":\"u:p@tcp(127.0.0.1:1)/requestlog?timeout=1s\"}")
	p, err := requestlog.Open(context.Background(), "mysql", raw)
	if err == nil || p != nil {
		t.Fatalf("不可达地址应失败：p=%v, err=%v", p, err)
	}
}

func TestMySQL_LiveIntegration(t *testing.T) {
	dsn := os.Getenv("AIGATE_TEST_REQUESTLOG_MYSQL_DSN")
	if dsn == "" {
		t.Skip("未设置 AIGATE_TEST_REQUESTLOG_MYSQL_DSN，跳过 MySQL 实测")
	}
	ctx := context.Background()

	rawDB, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("打开测试库失败：%v", err)
	}
	defer rawDB.Close()
	if _, err := rawDB.ExecContext(ctx, "DROP TABLE IF EXISTS request_logs"); err != nil {
		t.Fatalf("预清理 request_logs 失败：%v", err)
	}
	t.Cleanup(func() {
		_, _ = rawDB.ExecContext(context.Background(), "DROP TABLE IF EXISTS request_logs")
	})

	p, err := requestlog.Open(ctx, "mysql", json.RawMessage(
		fmt.Sprintf("{\"dsn\":%q,\"retention_days\":14}", dsn)))
	if err != nil {
		t.Fatalf("Open mysql 插件失败：%v", err)
	}
	defer p.Close()

	if p.Name() != "mysql" {
		t.Errorf("Name() = %q", p.Name())
	}
	if p.Retention() != 14*24*time.Hour {
		t.Errorf("Retention() = %v, want 14d", p.Retention())
	}

	var colType string
	if err := rawDB.QueryRowContext(ctx,
		"SELECT data_type FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='request_logs' AND column_name='created_at'").
		Scan(&colType); err != nil || colType != "datetime" {
		t.Errorf("created_at 类型应为 datetime，got %q, err=%v", colType, err)
	}
	var idxCount int
	if err := rawDB.QueryRowContext(ctx,
		"SELECT count(DISTINCT index_name) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='request_logs' AND index_name LIKE 'idx_rl_%'").
		Scan(&idxCount); err != nil || idxCount < 7 {
		t.Errorf("期望至少 7 个 idx_rl_ 索引，got %d, err=%v", idxCount, err)
	}

	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	e1 := makeEntry("my-01", base)
	e1.Model = "m-a"
	e1.APIKeyHash = "hash-1"
	e1.ProviderModelID = 7
	e1.Stream = true
	e1.LatencyMS = 50
	e1.RequestBody = "prompt 中文正文 rate 100%_off"

	e2 := makeEntry("my-02", base)
	e2.Model = "m-b"
	e2.APIKeyHash = "hash-2"
	e2.StatusCode = 500
	e2.LatencyMS = 300
	e2.Error = "upstream timeout"
	e2.RequestBody = "prompt rate 100x"
	e2.ResponseBody = "response secret-token"

	e3 := makeEntry("my-03", base.Add(time.Hour))
	e3.Model = "m-a"
	e3.APIKeyHash = "hash-1"
	e3.Path = "/v1/messages"
	e3.LatencyMS = 200

	entries := []requestlog.Entry{e1, e2, e3}
	if err := p.Write(ctx, entries); err != nil {
		t.Fatalf("Write 失败：%v", err)
	}
	if err := p.Write(ctx, entries); err != nil {
		t.Fatalf("重复 Write 失败：%v", err)
	}
	if err := p.Write(ctx, nil); err != nil {
		t.Fatalf("空批次 Write 失败：%v", err)
	}

	page, err := p.Search(ctx, requestlog.Query{})
	if err != nil || page.Total != 3 || len(page.Rows) != 3 {
		t.Fatalf("全量查询异常：total=%d, err=%v", page.Total, err)
	}
	assertIDs(t, p, requestlog.Query{}, "my-03", "my-02", "my-01")
	assertIDs(t, p, requestlog.Query{Page: 1, PageSize: 1}, "my-03")
	assertIDs(t, p, requestlog.Query{Page: 2, PageSize: 1}, "my-02")
	pDef, err := p.Search(ctx, requestlog.Query{})
	if err != nil || pDef.PageSize != 50 || pDef.Rows == nil {
		t.Errorf("默认分页参数兜底不符：%+v, err=%v", pDef, err)
	}

	got1, err := p.Get(ctx, "my-01")
	if err != nil {
		t.Fatalf("Get my-01 失败：%v", err)
	}
	assertEntryEqual(t, *got1, e1)
	if _, err := p.Get(ctx, "missing-id"); !errors.Is(err, requestlog.ErrNotFound) {
		t.Errorf("Get 不存在 ID 应返回 ErrNotFound，实得 %v", err)
	}

	assertIDs(t, p, requestlog.Query{Model: "m-b"}, "my-02")
	assertIDs(t, p, requestlog.Query{APIKeyHash: "hash-1"}, "my-03", "my-01")
	assertIDs(t, p, requestlog.Query{ProviderModelID: 7}, "my-01")
	assertIDs(t, p, requestlog.Query{Path: "/v1/messages"}, "my-03")
	assertIDs(t, p, requestlog.Query{StatusCode: 500}, "my-02")
	assertIDs(t, p, requestlog.Query{Stream: boolPtr(true)}, "my-01")
	assertIDs(t, p, requestlog.Query{Stream: boolPtr(false)}, "my-03", "my-02")
	assertIDs(t, p, requestlog.Query{MinLatencyMS: 200}, "my-03", "my-02")
	assertIDs(t, p, requestlog.Query{MaxLatencyMS: 100}, "my-01")
	assertIDs(t, p, requestlog.Query{Start: timePtr(base), End: timePtr(base.Add(time.Hour))}, "my-02", "my-01")

	assertIDs(t, p, requestlog.Query{Q: "中文正文"}, "my-01")
	assertIDs(t, p, requestlog.Query{Q: "secret-token"}, "my-02")
	assertIDs(t, p, requestlog.Query{Q: "100%_off"}, "my-01")
	assertIDs(t, p, requestlog.Query{Q: "100%"}, "my-01")
	assertIDs(t, p, requestlog.Query{Q: "100x"}, "my-02")

	deleted, err := p.Prune(ctx, base.Add(time.Minute))
	if err != nil || deleted != 2 {
		t.Fatalf("Prune 期望删 2 条，实删 %d, err=%v", deleted, err)
	}
	assertIDs(t, p, requestlog.Query{}, "my-03")

	if err := p.Close(); err != nil {
		t.Errorf("第一次 Close 报错：%v", err)
	}
	if err := p.Close(); err != nil {
		t.Errorf("第二次 Close 报错：%v", err)
	}
	if err := p.Write(ctx, entries); err == nil {
		t.Error("Close 后 Write 应返回错误")
	}
	if _, err := p.Search(ctx, requestlog.Query{}); err == nil {
		t.Error("Close 后 Search 应返回错误")
	}
}

func TestMySQL_LiveConcurrentCloseWithWrite(t *testing.T) {
	dsn := os.Getenv("AIGATE_TEST_REQUESTLOG_MYSQL_DSN")
	if dsn == "" {
		t.Skip("未设置 AIGATE_TEST_REQUESTLOG_MYSQL_DSN，跳过 MySQL 实测")
	}
	ctx := context.Background()
	p, err := requestlog.Open(ctx, "mysql", json.RawMessage(fmt.Sprintf("{\"dsn\":%q,\"retention_days\":0}", dsn)))
	if err != nil {
		t.Fatalf("Open 失败：%v", err)
	}
	if p.Retention() != 0 {
		t.Errorf("显式 retention_days=0 应表示永不清理，实得 %v", p.Retention())
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_ = p.Write(ctx, []requestlog.Entry{makeEntry(fmt.Sprintf("race-%d-%d", n, j), time.Now())})
			}
		}(i)
	}
	time.Sleep(5 * time.Millisecond)
	if err := p.Close(); err != nil {
		t.Errorf("Close 报错：%v", err)
	}
	wg.Wait()
}
