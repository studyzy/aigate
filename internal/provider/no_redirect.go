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

// SSRF 安全且不跟随重定向的出站入口：供需要原样回写上游 3xx 的调用方使用。
package provider

import (
	"net/http"
	"time"
)

// DoSSRFProtectedRequestNoRedirect 发送不跟随重定向的 SSRF 安全出站请求。
// 与 DoSSRFProtectedRequest 一样先做 URL 级校验；客户端从按超时共享的
// SSRF 安全 client 浅拷贝而来，仅把 CheckRedirect 换成返回
// http.ErrUseLastResponse，使 3xx 成为最终响应原样返回。共享 client 不被修改。
func DoSSRFProtectedRequestNoRedirect(req *http.Request, timeout time.Duration) (*http.Response, error) {
	if err := validateOutboundURL(req.Context(), req.URL.String()); err != nil {
		return nil, err
	}
	client := *httpClientForTimeout(timeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return client.Do(req)
}
