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

package proxy_test

import (
	"net/http"
	"testing"
)

func TestChatIngress_ModelCapabilityDeclarationsDoNotAffectForwarding(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okChatBody))
	m := newProviderModel("mock-a", e.upstream.URL)
	m.ContextWindow = 1
	m.MaxOutputTokens = 100
	m = mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	resp := e.postChat(t, token,
		`{"model":"mock-a","messages":[{"role":"user","content":"hi"}],"max_tokens":500}`, nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got, ok := bodyNumber(t, e.rec.Body(), "max_tokens"); !ok || got != 500 {
		t.Fatalf("max_tokens = %v (present=%v), want client budget 500", got, ok)
	}

	resp = e.postChat(t, token, reqWithModel("mock-a"), nil)
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if _, ok := e.rec.Body()["max_tokens"]; ok {
		t.Fatalf("chat upstream gained max_tokens the client did not send: %v", e.rec.Body())
	}
}

func TestMessagesIngress_ModelOutputDeclarationDoesNotCap(t *testing.T) {
	t.Parallel()

	e := newEnv(t, respondConstantJSON(http.StatusOK, okOpenAIChatForAnthropic))
	m := newProviderModel("mock-gpt", e.upstream.URL)
	m.ContextWindow = 1
	m.MaxOutputTokens = 100
	m = mustCreateProviderModel(t, e.store, m)
	_, token := mustCreateKey(t, e.store, e.user.ID, 0, primary(m.ID, 0))

	resp := e.postMessagesAPIKey(t, token, anthropicReq("mock-gpt", 500))
	assertStatus(t, resp, http.StatusOK)
	_ = readBody(t, resp)
	if got, ok := bodyNumber(t, e.rec.Body(), "max_tokens"); !ok || got != 500 {
		t.Fatalf("max_tokens = %v (present=%v), want client budget 500", got, ok)
	}
}
