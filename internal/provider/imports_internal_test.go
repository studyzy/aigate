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
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/protocol"
)

// TestProviderDoesNotImportModelPackage 守护 provider 与持久层解耦：
// 生产代码不得直接 import internal/model。
func TestProviderDoesNotImportModelPackage(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	fset := token.NewFileSet()
	const modelImport = "github.com/tencentcloud/aigate/internal/model"
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", name, err)
			}
			if path == modelImport {
				t.Errorf("%s imports %s; provider must depend on Target/protocol instead", name, modelImport)
			}
		}
	}
}

// TestRealtimeUpstreamHeadersTarget 校验基于 Target 的握手鉴权头构造。
func TestRealtimeUpstreamHeadersTarget(t *testing.T) {
	openAI := realtimeUpstreamHeaders(&Target{
		URL: "https://example.com/v1", ModelID: "m", APIKey: "secret-key",
		CustomHTTPHeaders: map[string]string{"X-Goog-Api-Key": "should-drop", "X-Custom": "keep"},
	}, protocol.TypeOpenAIRealtime)
	if got := openAI.Get("Authorization"); got != "Bearer secret-key" {
		t.Fatalf("openai Authorization = %q", got)
	}
	if got := openAI.Get("X-Goog-Api-Key"); got != "" {
		t.Fatalf("openai X-Goog-Api-Key must be removed, got %q", got)
	}
	if got := openAI.Get("X-Custom"); got != "keep" {
		t.Fatalf("custom header = %q", got)
	}

	gemini := realtimeUpstreamHeaders(&Target{
		APIKey:            "google-key",
		CustomHTTPHeaders: map[string]string{"Authorization": "Bearer should-drop"},
	}, protocol.TypeGeminiLive)
	if got := gemini.Get("X-Goog-Api-Key"); got != "google-key" {
		t.Fatalf("gemini X-Goog-Api-Key = %q", got)
	}
	if got := gemini.Get("Authorization"); got != "" {
		t.Fatalf("gemini Authorization must be removed, got %q", got)
	}
}
