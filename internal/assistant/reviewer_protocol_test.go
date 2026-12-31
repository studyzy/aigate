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
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tencentcloud/aigate/internal/assistant"
)

// TestConfigViewAcceptsDecisionReviewer 验证两种决策协议的服务模型都可作审查模型。
func TestConfigViewAcceptsDecisionReviewer(t *testing.T) {
	for _, tc := range []struct {
		name string
		pick func(*assistantTestFixture) uint
	}{
		{name: "openai_decisions", pick: func(f *assistantTestFixture) uint { return f.decisionService.ID }},
		{name: "systemone", pick: func(f *assistantTestFixture) uint { return f.systemOneService.ID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
			env.fixture.enableConfig(t, tc.pick(env.fixture))
			view, err := env.runtime.Service.Config(context.Background())
			if err != nil {
				t.Fatalf("Config: %v", err)
			}
			if !view.ReviewerServiceModelValid || view.ReviewerServiceModelProblem != "" {
				t.Fatalf("reviewer inspection = valid=%t problem=%q", view.ReviewerServiceModelValid, view.ReviewerServiceModelProblem)
			}
			if !view.Ready || view.ReadyReason != "" {
				t.Fatalf("config view readiness = %+v", view)
			}
		})
	}
}

// TestConfigViewRejectsMixedProtocols 验证混合协议集合不会按库内边顺序选出歧义入口。
func TestConfigViewRejectsMixedProtocols(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	env.fixture.enableConfig(t, env.fixture.mixedService.ID)
	view, err := env.runtime.Service.Config(context.Background())
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	if view.ReviewerServiceModelValid {
		t.Fatal("mixed protocol reviewer should be invalid")
	}
	if !strings.Contains(strings.ToLower(view.ReviewerServiceModelProblem), "decision") {
		t.Fatalf("mixed protocol problem = %q, want decision-related reason", view.ReviewerServiceModelProblem)
	}
	if !view.ServiceModelValid || view.ServiceModelProblem != "" {
		t.Fatalf("assistant model inspection regressed = %+v", view)
	}
	if view.Ready || view.ReadyReason == "" {
		t.Fatalf("mixed protocol config view should not be ready = %+v", view)
	}
}

// TestConfigUpdateRejectsMixedProtocols 验证保存路径同样拒绝混合协议、接受单一决策协议。
func TestConfigUpdateRejectsMixedProtocols(t *testing.T) {
	env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
	fixture := env.fixture
	ctx := context.Background()
	base := assistant.ConfigInput{
		Enabled: true, ServiceModelID: fixture.service.ID,
		RiskThreshold: 70, ApprovalTimeoutSeconds: 600,
	}
	mixed := base
	mixed.ReviewerServiceModelID = fixture.mixedService.ID
	_, err := env.runtime.Service.UpdateConfig(ctx, fixture.admin.ID, mixed)
	if !errors.Is(err, assistant.ErrConfigInvalid) {
		t.Fatalf("UpdateConfig mixed reviewer = %v, want ErrConfigInvalid", err)
	}
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "decision") {
		t.Fatalf("UpdateConfig mixed reviewer error = %v, want decision-related reason", err)
	}
	for _, tc := range []struct {
		name string
		id   uint
	}{
		{name: "openai_decisions", id: fixture.decisionService.ID},
		{name: "systemone", id: fixture.systemOneService.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := base
			in.ReviewerServiceModelID = tc.id
			view, err := env.runtime.Service.UpdateConfig(ctx, fixture.admin.ID, in)
			if err != nil {
				t.Fatalf("UpdateConfig decision reviewer: %v", err)
			}
			if !view.ReviewerServiceModelValid || view.ReviewerServiceModelProblem != "" || !view.Ready {
				t.Fatalf("decision reviewer view = %+v", view)
			}
		})
	}
}

// TestConfigViewChatWhiteListUnchanged 验证原有 chat 白名单与 0 复用助手模型语义不回退。
func TestConfigViewChatWhiteListUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		pick func(*assistantTestFixture) uint
	}{
		{name: "anthropic", pick: func(f *assistantTestFixture) uint { return f.anthropicService.ID }},
		{name: "embedding", pick: func(f *assistantTestFixture) uint { return f.embeddingService.ID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
			env.fixture.enableConfig(t, tc.pick(env.fixture))
			view, err := env.runtime.Service.Config(context.Background())
			if err != nil {
				t.Fatalf("Config: %v", err)
			}
			if view.ReviewerServiceModelValid || view.ReviewerServiceModelProblem == "" {
				t.Fatalf("incompatible reviewer should be invalid = %+v", view)
			}
		})
	}
	t.Run("reviewer_id_zero_reuses_assistant_model", func(t *testing.T) {
		env := newRuntimeTestEnv(t, &fakeRunnerFactory{}, nil)
		fixture := env.fixture
		fixture.enableConfig(t, 0)
		view, err := env.runtime.Service.Config(context.Background())
		if err != nil {
			t.Fatalf("Config: %v", err)
		}
		if view.ReviewerServiceModelID != 0 || view.ReviewerServiceModelName != fixture.service.Name {
			t.Fatalf("reviewer reuse = id=%d name=%q", view.ReviewerServiceModelID, view.ReviewerServiceModelName)
		}
		if !view.ReviewerServiceModelValid || view.ReviewerServiceModelProblem != "" || !view.Ready {
			t.Fatalf("reused assistant reviewer view = %+v", view)
		}
	})
}
