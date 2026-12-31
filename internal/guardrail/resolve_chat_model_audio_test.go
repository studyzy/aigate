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

package guardrail_test

// 本文件钉住 audio 协议族不会被配成护栏裁判 / 模板 enrichment 的 chat 模型：
// ResolveChatModel 只接受 chat 族，speech / transcription 族一律拒绝。

import (
	"context"
	"testing"

	"github.com/tencentcloud/aigate/internal/guardrail"
	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/protocol"
)

func TestResolveChatModel_RejectsAudioFamilies(t *testing.T) {
	ctx := context.Background()
	store := newInternalCallStore(t)

	for _, tc := range []struct {
		name     string
		protocol string
	}{
		{"speech", protocol.TypeOpenAISpeech},
		{"transcription", protocol.TypeOpenAITranscriptions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := insertInternalCallModel(t, store, func(m *model.AIModel) {
				m.Protocols = []string{tc.protocol}
			})
			got, err := guardrail.ResolveChatModel(ctx, store, id)
			if err == nil {
				t.Fatalf("ResolveChatModel(%d) 应拒绝%s模型，实得 %+v", id, tc.name, got)
			}
			if got != nil {
				t.Errorf("拒绝时必须返回 nil Resolved，实得 %+v", got)
			}
		})
	}
}
