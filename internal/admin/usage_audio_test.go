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

package admin_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/model"
)

// TestUsageExportAudio 验证 CSV 导出尾 4 列与 JSON 导出的音频计量字段值正确。
func TestUsageExportAudio(t *testing.T) {
	t.Parallel()

	srv, store, adminToken := newAdminServer(t)
	entry := &model.LLMUsageLog{
		UserID: 1, APIKeyID: 2, GroupID: 3,
		ProviderModelID: 41, ServiceModelID: 42,
		Model: "audio-model", Provider: "mock", TotalTokens: 0,
		InputCharacters: 12, PromptAudioTokens: 3, CompletionAudioTokens: 4, InputAudioSeconds: 1.5,
		StatusCode: http.StatusOK, CreatedAt: time.Now().UTC(),
	}
	if err := store.InsertUsageLog(context.Background(), entry); err != nil {
		t.Fatalf("insert usage log: %v", err)
	}

	status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/export?format=csv", adminToken, nil)
	assertStatus(t, status, http.StatusOK, body)
	rows, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("csv rows = %d, want header + 1 record", len(rows))
	}
	header := rows[0]
	if len(header) < 4 {
		t.Fatalf("csv header too short: %v", header)
	}
	tail := header[len(header)-4:]
	wantTail := []string{"input_characters", "prompt_audio_tokens", "completion_audio_tokens", "input_audio_seconds"}
	for i, name := range wantTail {
		if tail[i] != name {
			t.Fatalf("csv header tail = %v, want %v", tail, wantTail)
		}
	}
	gotTail := rows[1][len(rows[1])-4:]
	wantValues := []string{"12", "3", "4", "1.5"}
	for i, want := range wantValues {
		if gotTail[i] != want {
			t.Fatalf("csv audio tail = %v, want %v", gotTail, wantValues)
		}
	}

	t.Run("json export carries audio fields", func(t *testing.T) {
		status, body := doRequest(t, srv, http.MethodGet, "/admin/usage/export?format=json", adminToken, nil)
		assertStatus(t, status, http.StatusOK, body)
		var got struct {
			Logs []map[string]any `json:"logs"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode json export: %v", err)
		}
		if len(got.Logs) != 1 {
			t.Fatalf("json export logs = %d, want 1", len(got.Logs))
		}
		rawRow := got.Logs[0]
		want := map[string]float64{
			"input_characters":        12,
			"prompt_audio_tokens":     3,
			"completion_audio_tokens": 4,
			"input_audio_seconds":     1.5,
		}
		for key, w := range want {
			v, ok := rawRow[key]
			if !ok {
				t.Errorf("json export 缺少键 %q", key)
				continue
			}
			f, ok := v.(float64)
			if !ok || f != w {
				t.Errorf("json export[%q] = %v, want %v", key, v, w)
			}
		}
	})
}
