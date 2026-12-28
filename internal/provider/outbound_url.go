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

// 出站 URL 级校验的导出入口：供需要自己构造最终 URL 的调用方复用既有 SSRF 策略。
package provider

import (
	"context"
	"errors"
	"net/url"
	"time"
)

// validateOutboundURLTimeout 限制 URL 级校验里的 DNS 解析耗时；拨号层仍会重解析。
const validateOutboundURLTimeout = 5 * time.Second

// ValidateOutboundURL 对已构造好的 URL 施加与 DoSSRFProtectedRequest 相同的
// URL 级校验（scheme、主机、DNS 结果与永久拒绝集）。它不替代拨号层与重定向
// 校验：调用方仍须使用 SSRFSafeHTTPClient / SSRFSafeDialContext 出站。
func ValidateOutboundURL(u *url.URL) error {
	if u == nil {
		return errors.New("outbound url is nil")
	}
	ctx, cancel := context.WithTimeout(context.Background(), validateOutboundURLTimeout)
	defer cancel()
	return validateOutboundURL(ctx, u.String())
}
