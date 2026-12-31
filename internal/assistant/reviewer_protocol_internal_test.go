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

import (
	"testing"

	"github.com/tencentcloud/aigate/internal/protocol"
)

// TestReviewerDecisionEndpoint 验证协议→入口映射只接受唯一的决策协议。
func TestReviewerDecisionEndpoint(t *testing.T) {
	cases := []struct {
		name      string
		protocols []string
		want      string
		wantOK    bool
	}{
		{name: "openai_decisions", protocols: []string{protocol.TypeOpenAIDecisions}, want: "/v1/decisions", wantOK: true},
		{name: "systemone", protocols: []string{protocol.TypeSystemOne}, want: "/v1/systemone", wantOK: true},
		{name: "empty", protocols: nil},
		{name: "chat_only", protocols: []string{protocol.TypeOpenAICompletions}},
		{name: "mixed_chat_decision", protocols: []string{protocol.TypeOpenAICompletions, protocol.TypeOpenAIDecisions}},
		{name: "mixed_decisions", protocols: []string{protocol.TypeOpenAIDecisions, protocol.TypeSystemOne}},
		{name: "unknown_embedding", protocols: []string{protocol.TypeOpenAIEmbeddings}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, ok := reviewerDecisionEndpoint(tc.protocols)
			if ok != tc.wantOK || endpoint != tc.want {
				t.Fatalf("reviewerDecisionEndpoint(%v) = (%q, %t), want (%q, %t)", tc.protocols, endpoint, ok, tc.want, tc.wantOK)
			}
		})
	}
}
