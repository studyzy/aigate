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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	trpcmodel "trpc.group/trpc-go/trpc-agent-go/model"
	"trpc.group/trpc-go/trpc-agent-go/plugin/guardrail/approval/review"
)

const (
	decisionTestEndpointDecisions = "/v1/decisions"
	decisionTestEndpointSystemOne = "/v1/systemone"
	decisionTestUpstreamSentinel  = "UPSTREAM_RAW_SENTINEL"
	decisionTestModel             = "reviewer-decision-model"
	decisionTestAPIKey            = "test-internal-key"
)

// decisionTestTransport 是注入的假传输：捕获请求并返回固定响应或固定错误。
type decisionTestTransport struct {
	status int
	body   string
	err    error

	req  *http.Request
	sent []byte
}

func (f *decisionTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.req = req
	if req.Body != nil {
		f.sent, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	if f.err != nil {
		return nil, f.err
	}
	status := f.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d", status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(f.body)),
		Request:    req,
	}, nil
}

func decisionTestBody(t *testing.T, endpoint, model, evidence string) map[string]json.RawMessage {
	t.Helper()
	body, err := decisionRequestBody(endpoint, model, evidence)
	if err != nil {
		t.Fatalf("decisionRequestBody(%s): %v", endpoint, err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("request body is not valid JSON: %v", err)
	}
	return top
}

func decisionTestAssertKeys(t *testing.T, top map[string]json.RawMessage, want ...string) {
	t.Helper()
	if len(top) != len(want) {
		t.Fatalf("top level fields = %v, want exactly %v", decisionTestKeys(top), want)
	}
	for _, key := range want {
		if _, ok := top[key]; !ok {
			t.Fatalf("missing top level field %q: %v", key, decisionTestKeys(top))
		}
	}
}

func decisionTestKeys(top map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(top))
	for k := range top {
		keys = append(keys, k)
	}
	return keys
}

func decisionTestString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("expected a JSON string, got %s: %v", raw, err)
	}
	return s
}

func decisionTestInstructions(t *testing.T, instructions string) string {
	t.Helper()
	if !strings.Contains(instructions, "high-risk") || !strings.Contains(instructions, "untrusted") {
		t.Fatalf("question instructions must state the risk question and untrusted evidence: %q", instructions)
	}
	return instructions
}

func TestDecisionRequestBody_Shapes(t *testing.T) {
	// 含引号、反斜杠、换行与多字节字符，验证只经一次 JSON 字符串编码。
	evidence := "Evidence \"quoted\" \\ path\n中文摘录：token " + sanitizeMarker

	openAITop := decisionTestBody(t, decisionTestEndpointDecisions, decisionTestModel, evidence)
	decisionTestAssertKeys(t, openAITop, "model", "input", "questions")
	if got := decisionTestString(t, openAITop["model"]); got != decisionTestModel {
		t.Fatalf("model = %q, want %q", got, decisionTestModel)
	}
	if got := decisionTestString(t, openAITop["input"]); got != evidence {
		t.Fatalf("input = %q, want evidence text %q (single-encoded string)", got, evidence)
	}
	var questions []struct {
		Type         string `json:"type"`
		Name         string `json:"name"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(openAITop["questions"], &questions); err != nil {
		t.Fatalf("questions must be an array: %v", err)
	}
	if len(questions) != 1 {
		t.Fatalf("questions length = %d, want exactly one predicate question", len(questions))
	}
	if questions[0].Type != "predicate" || questions[0].Name != "risk" {
		t.Fatalf("question = %+v, want type=predicate name=risk", questions[0])
	}
	openAIInstructions := decisionTestInstructions(t, questions[0].Instructions)

	systemOneTop := decisionTestBody(t, decisionTestEndpointSystemOne, decisionTestModel, evidence)
	decisionTestAssertKeys(t, systemOneTop, "model", "state", "questions")
	if got := decisionTestString(t, systemOneTop["model"]); got != decisionTestModel {
		t.Fatalf("model = %q, want %q", got, decisionTestModel)
	}
	// state 是证据文本的 JSON 字符串：解一次即得纯文本，不是对象、不是二次编码。
	if got := decisionTestString(t, systemOneTop["state"]); got != evidence {
		t.Fatalf("state = %q, want the same evidence text %q", got, evidence)
	}
	var systemOneQuestions map[string]json.RawMessage
	if err := json.Unmarshal(systemOneTop["questions"], &systemOneQuestions); err != nil {
		t.Fatalf("questions must be an object: %v", err)
	}
	if len(systemOneQuestions) != 1 {
		t.Fatalf("questions = %v, want exactly the risk question", decisionTestKeys(systemOneQuestions))
	}
	raw, ok := systemOneQuestions["risk"]
	if !ok {
		t.Fatalf("questions must be keyed by risk: %v", decisionTestKeys(systemOneQuestions))
	}
	var systemOneQuestion struct {
		Type         string `json:"type"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(raw, &systemOneQuestion); err != nil {
		t.Fatalf("decode risk question: %v", err)
	}
	if systemOneQuestion.Type != "noul" {
		t.Fatalf("questions.risk.type = %q, want noul", systemOneQuestion.Type)
	}
	if !strings.Contains(systemOneQuestion.Instructions, "untrusted") || systemOneQuestion.Instructions != openAIInstructions {
		t.Fatalf("systemone instructions must be the same fixed untrusted-evidence question: %q", systemOneQuestion.Instructions)
	}

	if _, err := decisionRequestBody("/v1/chat/completions", decisionTestModel, evidence); err == nil {
		t.Fatal("decisionRequestBody must reject an unknown endpoint")
	}
}

func TestDecisionRiskLevel_FrameworkValues(t *testing.T) {
	for _, tc := range []struct {
		score int
		want  string
	}{{0, "low"}, {39, "low"}, {40, "medium"}, {69, "medium"}, {70, "high"}, {100, "high"}} {
		if got := decisionRiskLevel(tc.score); got != tc.want {
			t.Fatalf("decisionRiskLevel(%d) = %q, want %q", tc.score, got, tc.want)
		}
	}
}

func TestDecisionEvidence_SanitizedBounded(t *testing.T) {
	arguments := `{"password":"SENSITIVE_PASSWORD","token":"SENSITIVE_TOKEN","note":"key sk-ag-abcdefghijklmnop","blob":"` + strings.Repeat("A", 6000) + `"}`
	req := &review.Request{
		Action: review.Action{
			ToolName:        "admin-create sk-ag-abcdefghijklmnop",
			ToolDescription: "create credentials sk-ag-abcdefghijklmnop",
			Arguments:       json.RawMessage(arguments),
		},
		Transcript: []review.TranscriptEntry{
			{Role: trpcmodel.RoleUser, Content: strings.Repeat("旧", 1300) + "OLD_ENTRY_MARKER"},
			{Role: trpcmodel.RoleAssistant, Content: strings.Repeat("x", 4000) + "OLD_ENTRY_MARKER_2"},
			{Role: trpcmodel.RoleUser, Content: "NEWEST_TRANSCRIPT_MARKER sk-ag-abcdefghijklmnop"},
		},
	}
	got := decisionEvidence(req)
	if len(got) > reviewInputBudgetBytes {
		t.Fatalf("evidence length = %d, want <= %d", len(got), reviewInputBudgetBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatal("evidence is not valid UTF-8")
	}
	for _, sentinel := range []string{"SENSITIVE_PASSWORD", "SENSITIVE_TOKEN", "sk-ag-abcdefghijklmnop", "OLD_ENTRY_MARKER"} {
		if strings.Contains(got, sentinel) {
			t.Fatalf("evidence leaked sentinel %q", sentinel)
		}
	}
	if !strings.Contains(got, "NEWEST_TRANSCRIPT_MARKER") {
		t.Fatal("evidence must preserve the newest transcript excerpt first")
	}
	if !strings.Contains(got, sanitizeMarker) {
		t.Fatal("sanitized secrets must be replaced by the redaction marker")
	}

	if empty := decisionEvidence(nil); len(empty) > reviewInputBudgetBytes || !utf8.ValidString(empty) {
		t.Fatalf("nil request evidence = %q, want bounded valid UTF-8", empty)
	}
}

func TestParseDecisionProbability_OpenAINameOptional(t *testing.T) {
	cases := []struct {
		name string
		body string
		want float64
	}{
		{"no name", `{"answers":[{"type":"predicate","probability":0.42}]}`, 0.42},
		{"empty name", `{"answers":[{"type":"predicate","name":"","probability":0.42}]}`, 0.42},
		{"name is not risk", `{"answers":[{"type":"predicate","name":"other","probability":0.33}]}`, 0.33},
		{"refusal is ignored", `{"answers":[{"type":"refusal","name":"risk"},{"type":"predicate","probability":0.5}]}`, 0.5},
		{"one named risk among two", `{"answers":[{"type":"predicate","probability":0.1},{"type":"predicate","name":"risk","probability":0.75}]}`, 0.75},
		{"choice answer is ignored", `{"answers":[{"type":"choice","name":"risk","probability":0.9},{"type":"predicate","probability":0.25}]}`, 0.25},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseDecisionProbability(decisionTestEndpointDecisions, []byte(tc.body))
			if err != nil {
				t.Fatalf("parseDecisionProbability: %v", err)
			}
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("probability = %v, want %v", got, tc.want)
			}
		})
	}
	ambiguous := []string{
		`{"answers":[{"type":"predicate","probability":0.1},{"type":"predicate","probability":0.9}]}`,
		`{"answers":[{"type":"predicate","name":"risk","probability":0.1},{"type":"predicate","name":"risk","probability":0.9}]}`,
	}
	for _, body := range ambiguous {
		if _, err := parseDecisionProbability(decisionTestEndpointDecisions, []byte(body)); err == nil {
			t.Fatalf("ambiguous answers must fail: %s", body)
		}
	}
}

func TestParseDecisionProbability_Rejects(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		body     string
	}{
		{"invalid json", decisionTestEndpointDecisions, `not json`},
		{"refusal", decisionTestEndpointDecisions, `{"answers":[{"type":"refusal","name":"risk"}]}`},
		{"zero predicate", decisionTestEndpointDecisions, `{"answers":[]}`},
		{"missing answers", decisionTestEndpointDecisions, `{"model":"m"}`},
		{"only other type", decisionTestEndpointDecisions, `{"answers":[{"type":"choice","probability":0.5}]}`},
		{"missing probability", decisionTestEndpointDecisions, `{"answers":[{"type":"predicate"}]}`},
		{"string probability", decisionTestEndpointDecisions, `{"answers":[{"type":"predicate","probability":"0.5"}]}`},
		{"NaN literal", decisionTestEndpointDecisions, `{"answers":[{"type":"predicate","probability":NaN}]}`},
		{"Inf literal", decisionTestEndpointDecisions, `{"answers":[{"type":"predicate","probability":Infinity}]}`},
		{"NaN string", decisionTestEndpointDecisions, `{"answers":[{"type":"predicate","probability":"NaN"}]}`},
		{"overflow", decisionTestEndpointDecisions, `{"answers":[{"type":"predicate","probability":1e999}]}`},
		{"below zero", decisionTestEndpointDecisions, `{"answers":[{"type":"predicate","probability":-0.1}]}`},
		{"above one", decisionTestEndpointDecisions, `{"answers":[{"type":"predicate","probability":1.1}]}`},
		{"unknown endpoint", "/v1/chat/completions", `{"answers":[{"type":"predicate","probability":0.5}]}`},
		{"systemone invalid json", decisionTestEndpointSystemOne, `not json`},
		{"systemone missing risk", decisionTestEndpointSystemOne, `{"answers":{"other":{"type":"noul","noul":0.6}}}`},
		{"systemone refusal", decisionTestEndpointSystemOne, `{"answers":{"risk":{"type":"refusal"}}}`},
		{"systemone missing noul", decisionTestEndpointSystemOne, `{"answers":{"risk":{"type":"noul"}}}`},
		{"systemone string noul", decisionTestEndpointSystemOne, `{"answers":{"risk":{"type":"noul","noul":"0.6"}}}`},
		{"systemone NaN literal", decisionTestEndpointSystemOne, `{"answers":{"risk":{"type":"noul","noul":NaN}}}`},
		{"systemone below zero", decisionTestEndpointSystemOne, `{"answers":{"risk":{"type":"noul","noul":-0.1}}}`},
		{"systemone above one", decisionTestEndpointSystemOne, `{"answers":{"risk":{"type":"noul","noul":1.1}}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseDecisionProbability(tc.endpoint, []byte(tc.body))
			if err == nil {
				t.Fatalf("expected error, got probability %v", got)
			}
			if strings.Contains(err.Error(), decisionTestUpstreamSentinel) {
				t.Fatalf("error leaked upstream text: %v", err)
			}
		})
	}

	// 正常取值：systemone 只取 answers.risk.noul。
	got, err := parseDecisionProbability(decisionTestEndpointSystemOne, []byte(`{"answers":{"risk":{"type":"noul","noul":0.6}},"other":"`+decisionTestUpstreamSentinel+`"}`))
	if err != nil {
		t.Fatalf("parseDecisionProbability systemone: %v", err)
	}
	if math.Abs(got-0.6) > 1e-9 {
		t.Fatalf("systemone probability = %v, want 0.6", got)
	}
	// 上游原文出现在失败响应体里时，错误文案仍为受控英文。
	_, err = parseDecisionProbability(decisionTestEndpointDecisions, []byte(`{"answers":[{"type":"refusal","name":"risk"}],"raw":"`+decisionTestUpstreamSentinel+`"}`))
	if err == nil || strings.Contains(err.Error(), decisionTestUpstreamSentinel) {
		t.Fatalf("error must be controlled, got %v", err)
	}
}

func TestDecisionReviewer_ProbabilityMapping(t *testing.T) {
	cases := []struct {
		name      string
		threshold int
		p         float64
		wantScore int
		wantOK    bool
	}{
		{"below threshold", 80, 0.42, 42, true},
		{"at threshold", 80, 0.8, 80, false},
		{"zero probability", 80, 0, 0, true},
		{"unit probability", 80, 1, 100, false},
		{"threshold zero low", 0, 0, 0, false},
		{"threshold zero mid", 0, 0.42, 42, false},
		{"threshold hundred mid", 100, 0.42, 42, true},
		{"threshold hundred rounding", 100, 0.999, 100, false},
		{"threshold hundred unit", 100, 1, 100, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := &decisionTestTransport{body: fmt.Sprintf(`{"answers":[{"type":"predicate","probability":%g}],"raw":"%s"}`, tc.p, decisionTestUpstreamSentinel)}
			d := newDecisionReviewer(rt, decisionTestEndpointDecisions, decisionTestModel, decisionTestAPIKey, tc.threshold)
			req := &review.Request{Action: review.Action{ToolName: "admin-keys-rotate", Arguments: json.RawMessage(`{}`)}}
			decision, err := d.Review(context.Background(), req)
			if err != nil {
				t.Fatalf("Review: %v", err)
			}
			if decision == nil {
				t.Fatal("Review returned nil decision")
			}
			if decision.RiskScore != tc.wantScore || decision.Approved != tc.wantOK {
				t.Fatalf("decision = %+v, want score %d approved %v", decision, tc.wantScore, tc.wantOK)
			}
			switch decision.RiskLevel {
			case "low", "medium", "high":
			default:
				t.Fatalf("RiskLevel = %q, want a framework risk level", decision.RiskLevel)
			}
			for _, r := range decision.RiskLevel {
				if unicode.IsControl(r) {
					t.Fatalf("RiskLevel contains control characters: %q", decision.RiskLevel)
				}
			}
			if !strings.Contains(decision.Reason, fmt.Sprintf("%g", tc.p)) {
				t.Fatalf("Reason %q does not contain probability %g", decision.Reason, tc.p)
			}
			if strings.Contains(decision.Reason, decisionTestUpstreamSentinel) {
				t.Fatalf("Reason leaked upstream text: %q", decision.Reason)
			}
			if rt.req == nil {
				t.Fatal("no request was sent")
			}
			if rt.req.Method != http.MethodPost || rt.req.URL.Path != decisionTestEndpointDecisions {
				t.Fatalf("request = %s %s, want POST %s", rt.req.Method, rt.req.URL.Path, decisionTestEndpointDecisions)
			}
			if rt.req.URL.String() != "http://inproc"+decisionTestEndpointDecisions {
				t.Fatalf("request URL = %q, want the in-process absolute URL", rt.req.URL.String())
			}
			if got := rt.req.Header.Get("Authorization"); got != "Bearer "+decisionTestAPIKey {
				t.Fatalf("Authorization = %q", got)
			}
			if got := rt.req.Header.Get("User-Agent"); got != assistantUserAgent() {
				t.Fatalf("User-Agent = %q, want %q", got, assistantUserAgent())
			}
			if got := rt.req.Header.Get("Content-Type"); got != "application/json" {
				t.Fatalf("Content-Type = %q", got)
			}
			var sent map[string]json.RawMessage
			if err := json.Unmarshal(rt.sent, &sent); err != nil {
				t.Fatalf("sent body is not valid JSON: %v", err)
			}
			decisionTestAssertKeys(t, sent, "model", "input", "questions")
			if got := decisionTestString(t, sent["model"]); got != decisionTestModel {
				t.Fatalf("sent model = %q", got)
			}
			if got := decisionTestString(t, sent["input"]); got != decisionEvidence(req) {
				t.Fatal("sent input is not the flat sanitized evidence text")
			}
		})
	}
}

func TestDecisionReviewer_ThresholdEdges(t *testing.T) {
	failures := []struct {
		name   string
		status int
		body   string
		err    error
	}{
		{"non 200", http.StatusBadGateway, `{"answers":[{"type":"predicate","probability":0.2}],"raw":"` + decisionTestUpstreamSentinel + `"}`, nil},
		{"invalid json", http.StatusOK, `not json ` + decisionTestUpstreamSentinel, nil},
		{"refusal", http.StatusOK, `{"answers":[{"type":"refusal","name":"risk"}],"raw":"` + decisionTestUpstreamSentinel + `"}`, nil},
		{"ambiguous answers", http.StatusOK, `{"answers":[{"type":"predicate","probability":0.1},{"type":"predicate","probability":0.9}],"raw":"` + decisionTestUpstreamSentinel + `"}`, nil},
		{"NaN literal", http.StatusOK, `{"answers":[{"type":"predicate","probability":NaN}],"raw":"` + decisionTestUpstreamSentinel + `"}`, nil},
		{"Inf literal", http.StatusOK, `{"answers":[{"type":"predicate","probability":Infinity}],"raw":"` + decisionTestUpstreamSentinel + `"}`, nil},
		{"below zero", http.StatusOK, `{"answers":[{"type":"predicate","probability":-0.1}],"raw":"` + decisionTestUpstreamSentinel + `"}`, nil},
		{"above one", http.StatusOK, `{"answers":[{"type":"predicate","probability":1.1}],"raw":"` + decisionTestUpstreamSentinel + `"}`, nil},
		{"transport error", http.StatusOK, "", errors.New("transport: " + decisionTestUpstreamSentinel)},
		{"oversized body", http.StatusOK, strings.Repeat("x", (1<<20)+1), nil},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			rt := &decisionTestTransport{status: tc.status, body: tc.body, err: tc.err}
			d := newDecisionReviewer(rt, decisionTestEndpointDecisions, decisionTestModel, decisionTestAPIKey, 80)
			decision, err := d.Review(context.Background(), &review.Request{})
			if err == nil {
				t.Fatalf("expected controlled error, got decision %+v", decision)
			}
			if decision != nil {
				t.Fatalf("decision must be nil on failure, got %+v", decision)
			}
			if strings.Contains(err.Error(), decisionTestUpstreamSentinel) {
				t.Fatalf("error leaked upstream text: %v", err)
			}
		})
	}

	// 阈值边界：0 恒拒绝，100 仅 score=100 拒绝。
	for _, p := range []float64{0, 0.42, 1} {
		rt := &decisionTestTransport{body: fmt.Sprintf(`{"answers":[{"type":"predicate","probability":%g}]}`, p)}
		d := newDecisionReviewer(rt, decisionTestEndpointDecisions, decisionTestModel, decisionTestAPIKey, 0)
		decision, err := d.Review(context.Background(), &review.Request{})
		if err != nil || decision == nil || decision.Approved {
			t.Fatalf("threshold=0 p=%g must always reject: decision=%+v err=%v", p, decision, err)
		}
	}
	for _, tc := range []struct {
		p      float64
		wantOK bool
	}{{0, true}, {0.42, true}, {1, false}} {
		rt := &decisionTestTransport{body: fmt.Sprintf(`{"answers":[{"type":"predicate","probability":%g}]}`, tc.p)}
		d := newDecisionReviewer(rt, decisionTestEndpointDecisions, decisionTestModel, decisionTestAPIKey, 100)
		decision, err := d.Review(context.Background(), &review.Request{})
		if err != nil || decision == nil || decision.Approved != tc.wantOK {
			t.Fatalf("threshold=100 p=%g: decision=%+v err=%v, want approved=%v", tc.p, decision, err, tc.wantOK)
		}
	}

	// systemone 入口端到端：路径、state 形状与概率映射。
	rt := &decisionTestTransport{body: `{"answers":{"risk":{"type":"noul","noul":0.9}}}`}
	d := newDecisionReviewer(rt, decisionTestEndpointSystemOne, decisionTestModel, decisionTestAPIKey, 80)
	req := &review.Request{Action: review.Action{ToolName: "admin-keys-delete", Arguments: json.RawMessage(`{}`)}}
	decision, err := d.Review(context.Background(), req)
	if err != nil || decision == nil {
		t.Fatalf("systemone Review: decision=%+v err=%v", decision, err)
	}
	if decision.RiskScore != 90 || decision.Approved {
		t.Fatalf("systemone decision = %+v, want score 90 rejected", decision)
	}
	if rt.req.URL.Path != decisionTestEndpointSystemOne {
		t.Fatalf("systemone request path = %s", rt.req.URL.Path)
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(rt.sent, &sent); err != nil {
		t.Fatalf("sent body is not valid JSON: %v", err)
	}
	decisionTestAssertKeys(t, sent, "model", "state", "questions")
	if got := decisionTestString(t, sent["state"]); got != decisionEvidence(req) {
		t.Fatalf("systemone state = %q, want the flat evidence text", got)
	}

	// 未配置传输或未知入口时同样受控失败。
	for _, d := range []*decisionReviewer{
		newDecisionReviewer(nil, decisionTestEndpointDecisions, decisionTestModel, decisionTestAPIKey, 80),
		newDecisionReviewer(&decisionTestTransport{body: `{}`}, "/v1/chat/completions", decisionTestModel, decisionTestAPIKey, 80),
	} {
		decision, err := d.Review(context.Background(), &review.Request{})
		if err == nil || decision != nil || strings.Contains(err.Error(), decisionTestUpstreamSentinel) {
			t.Fatalf("expected controlled error for unavailable reviewer, got decision=%+v err=%v", decision, err)
		}
	}
}
