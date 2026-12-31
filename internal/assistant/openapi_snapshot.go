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

package assistant

import "github.com/tencentcloud/aigate/internal/openapispec"

// AssistantOpenAPISnapshot 返回内置的 AIGate OpenAPI 规格副本；委托共享快照，返回值是副本，调用方可安全读取或丢弃。
func AssistantOpenAPISnapshot() []byte {
	return openapispec.BuiltinOpenAPISnapshot()
}
