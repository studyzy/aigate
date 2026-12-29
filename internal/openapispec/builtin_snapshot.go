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

package openapispec

import _ "embed"

// openapiSnapshotYAML 是 docs/openapi.yaml 的嵌入式副本，供离线构建工具目录等场景共享。
// 与源文件的 SHA-256 一致性由 builtin_snapshot_test.go 的漂移测试锁定。
//
//go:embed openapi_snapshot.yaml
var openapiSnapshotYAML []byte

// BuiltinOpenAPISnapshot 返回内置的 AIGate OpenAPI 规格副本；每次调用都返回新副本，调用方可安全修改或丢弃。
func BuiltinOpenAPISnapshot() []byte {
	out := make([]byte, len(openapiSnapshotYAML))
	copy(out, openapiSnapshotYAML)
	return out
}
