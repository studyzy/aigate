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

package assistant_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/tencentcloud/aigate/internal/assistant"
	"github.com/tencentcloud/aigate/internal/openapispec"
	"go.yaml.in/yaml/v3"
)

// TestSnapshotMatchesDocsOpenAPI 校验内嵌快照与 docs/openapi.yaml 字节一致，防止双份规格漂移。
func TestSnapshotMatchesDocsOpenAPI(t *testing.T) {
	embedded := assistant.AssistantOpenAPISnapshot()
	if len(embedded) == 0 {
		t.Fatalf("内嵌 OpenAPI 快照为空")
	}
	docsPath := filepath.Join("..", "..", "docs", "openapi.yaml")
	docs, err := os.ReadFile(docsPath)
	if err != nil {
		t.Fatalf("读取 docs/openapi.yaml 失败: %v", err)
	}
	embeddedSum := sha256.Sum256(embedded)
	docsSum := sha256.Sum256(docs)
	if embeddedSum != docsSum {
		t.Fatalf("internal/openapispec/openapi_snapshot.yaml 与 docs/openapi.yaml 不一致（sha256 %s != %s）；请运行 cp docs/openapi.yaml internal/openapispec/openapi_snapshot.yaml 同步快照",
			hex.EncodeToString(embeddedSum[:8]), hex.EncodeToString(docsSum[:8]))
	}

	// 快照必须仍可被共享解析器解析，并带稳定内容哈希。
	spec, err := openapispec.ParseOpenAPISpec(embedded, true)
	if err != nil {
		t.Fatalf("解析内嵌快照失败: %v", err)
	}
	if spec.Hash == "" || len(spec.Operations) == 0 {
		t.Fatalf("内嵌快照解析结果为空: hash=%q operations=%d", spec.Hash, len(spec.Operations))
	}

	// 返回副本：调用方修改返回值不得污染后续读取。
	embedded[0] = 'X'
	again := assistant.AssistantOpenAPISnapshot()
	if again[0] == 'X' {
		t.Fatalf("AssistantOpenAPISnapshot 必须返回副本，不能暴露内嵌字节")
	}
}

// snapshotOperation 只声明快照测试需要的响应结构；其余字段由 yaml 解码忽略。
type snapshotOperation struct {
	Responses map[string]snapshotResponse `yaml:"responses"`
}

type snapshotResponse struct {
	Content map[string]yaml.Node `yaml:"content"`
}

type snapshotPathItem struct {
	Get     *snapshotOperation `yaml:"get"`
	Post    *snapshotOperation `yaml:"post"`
	Put     *snapshotOperation `yaml:"put"`
	Delete  *snapshotOperation `yaml:"delete"`
	Patch   *snapshotOperation `yaml:"patch"`
	Head    *snapshotOperation `yaml:"head"`
	Options *snapshotOperation `yaml:"options"`
	Trace   *snapshotOperation `yaml:"trace"`
}

// TestSnapshotCSVResponsesMatchFileOutput 校验目录文件输出分类与快照中声明的 text/csv 响应一一对应。
func TestSnapshotCSVResponsesMatchFileOutput(t *testing.T) {
	var doc struct {
		Paths map[string]snapshotPathItem `yaml:"paths"`
	}
	if err := yaml.Unmarshal(assistant.AssistantOpenAPISnapshot(), &doc); err != nil {
		t.Fatalf("解析内嵌快照响应失败: %v", err)
	}
	csvOps := make(map[string]bool)
	for path, item := range doc.Paths {
		ops := map[string]*snapshotOperation{
			"get": item.Get, "post": item.Post, "put": item.Put, "delete": item.Delete,
			"patch": item.Patch, "head": item.Head, "options": item.Options, "trace": item.Trace,
		}
		for method, op := range ops {
			if op == nil {
				continue
			}
			for _, response := range op.Responses {
				if _, ok := response.Content["text/csv"]; ok {
					csvOps[method+" "+path] = true
				}
			}
		}
	}

	cat, _ := catalogBuild(t)
	byKey := catalogByKey(t, cat)
	for key, op := range byKey {
		if op.FileOutput != csvOps[key] {
			t.Fatalf("操作 %s 的 FileOutput=%v，与快照 text/csv 响应声明=%v 不一致", key, op.FileOutput, csvOps[key])
		}
	}
	for _, key := range []string{
		"get /admin/usage/export",
		"get /admin/audit-logs/export",
		"get /admin/finops/showback",
	} {
		if !csvOps[key] {
			t.Fatalf("快照缺少 %s 的 text/csv 响应声明", key)
		}
		if op, ok := byKey[key]; !ok || !op.FileOutput {
			t.Fatalf("目录缺少 %s 的文件输出分类", key)
		}
	}
	if len(csvOps) != 3 {
		t.Fatalf("快照声明 text/csv 响应的操作数 = %d，期望 3: map=%v", len(csvOps), csvOps)
	}
}
