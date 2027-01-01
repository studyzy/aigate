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

// Target 描述一次上游调用所需的出站目标信息。
// 它是 provider 包的值对象，与持久层 GORM 模型解耦，由调用方从路由解析结果映射构造。
type Target struct {
	URL               string
	ModelID           string
	APIKey            string
	CustomHTTPHeaders map[string]string
}
