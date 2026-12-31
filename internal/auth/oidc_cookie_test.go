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

package auth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/auth"
)

// TestOIDCStateCookieAttributes 覆盖 OIDC 登录绑定 Cookie 的安全属性、Secure 判定与清除。
func TestOIDCStateCookieAttributes(t *testing.T) {
	if auth.OIDCStateCookieName != "aigate_oidc_state" {
		t.Errorf("OIDC 状态 Cookie 名称 = %q，期望 aigate_oidc_state", auth.OIDCStateCookieName)
	}
	if auth.OIDCStateTTL != 10*time.Minute {
		t.Errorf("OIDC 状态有效期 = %v，期望 10m", auth.OIDCStateTTL)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/auth/oidc/start", nil)
	auth.SetOIDCStateCookie(rec, req, "st")
	cookie := rec.Header().Get("Set-Cookie")
	for _, want := range []string{
		"aigate_oidc_state=st",
		"Path=/api/auth/oidc",
		"HttpOnly",
		"SameSite=Lax",
		"Max-Age=600",
	} {
		if !strings.Contains(cookie, want) {
			t.Errorf("Set-Cookie %q missing %q", cookie, want)
		}
	}
	if strings.Contains(cookie, "Secure") {
		t.Errorf("plain HTTP Set-Cookie must not be Secure: %q", cookie)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/auth/oidc/start", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	auth.SetOIDCStateCookie(rec, req, "st")
	if got := rec.Header().Get("Set-Cookie"); !strings.Contains(got, "Secure") {
		t.Errorf("X-Forwarded-Proto=https Set-Cookie must be Secure: %q", got)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/auth/oidc/start", nil)
	auth.ClearOIDCStateCookie(rec, req)
	cleared := rec.Header().Get("Set-Cookie")
	if !strings.Contains(cleared, "Max-Age=0") {
		t.Errorf("cleared Set-Cookie must have Max-Age=0: %q", cleared)
	}
	if !strings.Contains(cleared, "aigate_oidc_state=;") {
		t.Errorf("cleared Set-Cookie must empty the cookie value: %q", cleared)
	}
	if !strings.Contains(cleared, "Path=/api/auth/oidc") {
		t.Errorf("cleared Set-Cookie must keep the OIDC path: %q", cleared)
	}
}
