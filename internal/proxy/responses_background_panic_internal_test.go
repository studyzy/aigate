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

package proxy

// 本文件钉住后台 goroutine 的 panic 收口：后台任务不经 net/http 的 handler 恢复，
// 未捕获的 panic 会终止整个进程（连同其他在途请求）。

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

func TestStartResponseBackground_ContainsPanic(t *testing.T) {
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "background-panic.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	h := &Handler{store: store}
	if err := h.SetResponseBackgroundTimeout(time.Minute); err != nil {
		t.Fatalf("set background timeout: %v", err)
	}
	logs := installStreamLogCapture(t)

	bg := &responsesBackgroundRequest{
		key:    &model.APIKey{},
		state:  &responsesStatefulInput{},
		respID: "resp_panic",
		// resolved 为 nil：后台执行起点读 Compat 时必然 panic，模拟上游解析/翻译期的异常。
	}
	if err := h.startResponseBackground(bg); err != nil {
		t.Fatalf("start background: %v", err)
	}
	// 以 panic 日志为 goroutine 已收口的判据（注册表的注销可能在调度前被误读为空）；
	// 未收口时整个测试进程会直接崩溃，用例本身即是隔离验证。
	deadline := time.Now().Add(3 * time.Second)
	for {
		if logs.count("background response panicked", slog.LevelError, "response_id", bg.respID) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background goroutine did not contain the panic")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := logs.count("background response panicked", slog.LevelError, "response_id", bg.respID); got != 1 {
		t.Fatalf("panic log count = %d, want 1 with response_id", got)
	}
	// 恢复路径不写终态：残留行交给 staleResponseStates 标记 failed。
	row, err := store.GetResponseState(context.Background(), bg.respID)
	if err != nil {
		t.Fatalf("get response state: %v", err)
	}
	if isTerminalResponseStatus(row.Status) {
		t.Fatalf("status = %q, want an in-flight status after a contained panic", row.Status)
	}
}
