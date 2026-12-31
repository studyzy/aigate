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

// 白盒用例：DELETE 条件删除命中 0 行时，重新读到终态仍必须再试一次删除。
// 竞态窗口由 deleteResponseStateIfStatus 测试缝确定性注入（真实并发无法稳定复现）。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/testdb"
)

func newDeleteTestHandler(t *testing.T) (*Handler, *http.Request) {
	t.Helper()
	testSeedDSN := testdb.DSN(filepath.Join(t.TempDir(), "delete.db"))
	testdb.Seed(t, testSeedDSN)
	store, err := model.Open(model.DBTypeSQLite, testSeedDSN)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	_, userHash, _, err := model.GenerateToken(model.TokenPrefixAccess)
	if err != nil {
		t.Fatalf("generate user token: %v", err)
	}
	user := &model.User{ID: 7, Username: "delete-test-user", APITokenHash: userHash, Enabled: true}
	if err := store.CreateUser(context.Background(), user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	key := &model.APIKey{
		Name: "delete-test-key", UserID: 7,
		ProxyTokenHash: model.HashToken("sk-ag-delete-test"), ProxyTokenPrefix: "sk-ag-dele", Enabled: true,
	}
	if err := store.CreateAPIKeyWithServiceModels(context.Background(), key, nil); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	row := &model.ResponseState{
		ID: "resp_terminal", OwnerUserID: 7,
		Status: model.ResponseStateStatusCompleted, ResponseBody: []byte(`{}`),
	}
	if err := store.CreateResponseState(context.Background(), row); err != nil {
		t.Fatalf("create response state: %v", err)
	}
	req := httptest.NewRequest(http.MethodDelete, "/v1/responses/resp_terminal", nil)
	req.SetPathValue("id", "resp_terminal")
	req.Header.Set("Authorization", "Bearer sk-ag-delete-test")
	return &Handler{store: store}, req
}

// withDeleteSeam 让条件删除按顺序返回给定结果，并断言调用次数。
func withDeleteSeam(t *testing.T, results ...int64) *int {
	t.Helper()
	prev := deleteResponseStateIfStatus
	calls := 0
	deleteResponseStateIfStatus = func(
		_ *model.Store, _ context.Context, _ string, _ ...string,
	) (int64, error) {
		if calls >= len(results) {
			t.Fatalf("conditional delete called more than %d times", len(results))
		}
		out := results[calls]
		calls++
		return out, nil
	}
	t.Cleanup(func() { deleteResponseStateIfStatus = prev })
	return &calls
}

// TestHandleDeleteResponse_RetriesTerminalRow：首次删除时行仍在途（命中 0），
// 重新读行时后台已把它推到终态——重试必须删掉它并返回 200，而不是 404。
func TestHandleDeleteResponse_RetriesTerminalRow(t *testing.T) {
	h, req := newDeleteTestHandler(t)
	calls := withDeleteSeam(t, 0, 1)
	rec := httptest.NewRecorder()
	h.handleDeleteResponse(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 after retry (body=%s)", rec.Code, rec.Body.String())
	}
	if *calls != 2 {
		t.Fatalf("conditional delete calls = %d, want 2", *calls)
	}
}

// TestHandleDeleteResponse_ConcurrentDeleteStill404：两次都命中 0 行说明是并发删除抢先，
// 仍按「已不存在」返回 404，不能放宽成 200。
func TestHandleDeleteResponse_ConcurrentDeleteStill404(t *testing.T) {
	h, req := newDeleteTestHandler(t)
	calls := withDeleteSeam(t, 0, 0)
	rec := httptest.NewRecorder()
	h.handleDeleteResponse(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}
	if *calls != 2 {
		t.Fatalf("conditional delete calls = %d, want 2", *calls)
	}
}
