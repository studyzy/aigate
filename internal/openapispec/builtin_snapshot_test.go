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

package openapispec_test

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"

	"github.com/tencentcloud/aigate/internal/openapispec"
)

// TestBuiltinOpenAPISnapshot 校验内嵌快照与 docs/openapi.yaml 字节一致，且每次调用都返回副本。
func TestBuiltinOpenAPISnapshot(t *testing.T) {
	embedded := openapispec.BuiltinOpenAPISnapshot()
	if len(embedded) == 0 {
		t.Fatalf("内嵌 OpenAPI 快照为空")
	}
	docs, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi.yaml"))
	if err != nil {
		t.Fatalf("读取 docs/openapi.yaml 失败: %v", err)
	}
	if !bytes.Equal(embedded, docs) {
		t.Fatalf("internal/openapispec/openapi_snapshot.yaml 与 docs/openapi.yaml 不一致（sha256 %x != %x）；请运行 cp docs/openapi.yaml internal/openapispec/openapi_snapshot.yaml 同步快照",
			sha256.Sum256(embedded), sha256.Sum256(docs))
	}

	// 返回副本：调用方修改返回值不得污染后续读取。
	embedded[0] = 'X'
	again := openapispec.BuiltinOpenAPISnapshot()
	if again[0] == 'X' {
		t.Fatalf("BuiltinOpenAPISnapshot 必须返回副本，不能暴露内嵌字节")
	}
	if !bytes.Equal(again, docs) {
		t.Fatalf("修改返回值后再次读取的快照与 docs/openapi.yaml 不一致")
	}
}
