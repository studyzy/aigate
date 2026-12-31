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

package model

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAudioSchemaSQL 断言增量 DDL 覆盖音频价目 5 列与音频用量 4 列。
func TestAudioSchemaSQL(t *testing.T) {
	t.Parallel()

	path, err := filepath.Abs("../../sql/20261231-audio-endpoints.sql")
	if err != nil {
		t.Fatalf("resolve ddl path: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	content := string(raw)
	cols := []string{
		"base_input_character_nanos",
		"base_input_audio_nanos",
		"base_output_audio_nanos",
		"base_input_second_nanos",
		"base_output_second_nanos",
		"input_characters",
		"prompt_audio_tokens",
		"completion_audio_tokens",
		"input_audio_seconds",
	}
	for _, col := range cols {
		if !strings.Contains(content, col) {
			t.Errorf("sql/20261231-audio-endpoints.sql 缺少列 %q", col)
		}
	}
}
