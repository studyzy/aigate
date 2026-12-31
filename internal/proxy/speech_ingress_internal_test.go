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

package proxy

// 白盒单测：语音合成入口协议守卫的判定条件与对外文案常量。
// 正常路由下非 speech 族候选在 candidatesForKind 阶段已被过滤（黑盒得到
// no available upstream model），守卫是候选过滤之外的第二道防线。

import (
	"fmt"
	"testing"

	"github.com/tencentcloud/aigate/internal/model"
	"github.com/tencentcloud/aigate/internal/provider"
)

func TestSpeechGuard_ProtocolFamilyRejection(t *testing.T) {
	t.Parallel()

	if got := provider.ProtocolFamily(model.ModelTypeSpeech); got != provider.FamilySpeech {
		t.Fatalf("ProtocolFamily(%q) = %q, want %q", model.ModelTypeSpeech, got, provider.FamilySpeech)
	}
	if !provider.IsSpeechModelType(model.ModelTypeSpeech) {
		t.Fatal("IsSpeechModelType(openai-speech) = false")
	}
	if provider.IsSpeechModelType(model.ModelTypeOpenAI) {
		t.Fatal("IsSpeechModelType(openai-completions) = true, want false")
	}
	if got := fmt.Sprintf(msgNotSpeechModel, model.ModelTypeSpeech); got != "model type openai-speech does not support speech synthesis" {
		t.Fatalf("speech-route guard message = %q", got)
	}
	if got := fmt.Sprintf(msgDecisionOnChatRoute, model.ModelTypeSpeech); got != "model type openai-speech does not support chat completions" {
		t.Fatalf("chat-route guard message = %q", got)
	}
}
