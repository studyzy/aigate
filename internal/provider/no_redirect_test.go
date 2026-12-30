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

package provider

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestDoSSRFProtectedRequestNoRedirect_KeepsRedirectResponse 验证 no-redirect 出站
// 不跟随 3xx：上游 30x 状态码与 Location 原样返回，/next 未被访问。
// 涉及包级全局开关 SetAllowPrivateUpstreams，用例间必须串行，禁止 t.Parallel。
func TestDoSSRFProtectedRequestNoRedirect_KeepsRedirectResponse(t *testing.T) {
	withAllowPrivateUpstreams(t)

	var nextHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Location", "/next")
			w.WriteHeader(http.StatusFound)
		case "/next":
			nextHits.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := DoSSRFProtectedRequestNoRedirect(req, 5*time.Second)
	if err != nil {
		t.Fatalf("DoSSRFProtectedRequestNoRedirect() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("StatusCode = %d, want %d", resp.StatusCode, http.StatusFound)
	}
	if got := resp.Header.Get("Location"); got != "/next" {
		t.Fatalf("Location = %q, want %q", got, "/next")
	}
	if got := nextHits.Load(); got != 0 {
		t.Fatalf("/next request count = %d, want 0", got)
	}
}

// TestDoSSRFProtectedRequestNoRedirect_BlocksSSRF 验证 no-redirect 出站仍做
// URL 级 SSRF 校验：云元数据地址属于永久拒绝集，发起连接前即被拒绝。
func TestDoSSRFProtectedRequestNoRedirect_BlocksSSRF(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := DoSSRFProtectedRequestNoRedirect(req, 5*time.Second)
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil {
		t.Fatal("expected error for metadata address, got nil")
	}
	if !errors.Is(err, errSSRFBlocked) {
		t.Fatalf("error = %v, want errSSRFBlocked", err)
	}
}
