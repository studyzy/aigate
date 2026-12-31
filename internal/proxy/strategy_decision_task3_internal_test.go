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

// 白盒回归：decision 策略的空候选集、记账失败不兜底、跨币种比价不串号。

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/model"
)

func TestDecisionSelectRejectsEmptyCandidates(t *testing.T) {
	t.Parallel()

	_, err := (decisionStrategy{}).Select(context.Background(), tierSelectTestConfig(0),
		RouteInput{Request: RequestShape{}, Now: costNow}, StrategyDeps{})
	if err == nil {
		t.Fatal("Select with zero candidates must return an error, not panic")
	}
}

func TestDecisionQuotaUnavailableIsFatal(t *testing.T) {
	t.Parallel()

	quotaErr := fmt.Errorf("decision call: %w", errQuotaUnavailable)
	cands := []model.Candidate{{ProviderModelID: 1}, {ProviderModelID: 2}}
	// 即便配置了默认模型，记账基础设施失败也不能被它吞掉。
	if _, err := defaultModelOrError(decisionConfig{DefaultModelID: 2}, cands, quotaErr); !errors.Is(err, errQuotaUnavailable) {
		t.Fatalf("defaultModelOrError err = %v, want errQuotaUnavailable", err)
	}
	decider := &tierSelectDecider{err: quotaErr}
	deps := StrategyDeps{Decide: decider, Prices: staticPrices{}}
	_, result, err := selectCandidateWithError(context.Background(), decisionStrategy{},
		tierSelectTestConfig(2), RouteInput{Candidates: cands, Request: tierSelectRequest(), Now: costNow}, deps)
	if !errors.Is(err, errQuotaUnavailable) {
		t.Fatalf("selectCandidateWithError err = %v, want errQuotaUnavailable", err)
	}
	if result.Cause != string(causeFirstCandidate) {
		t.Fatalf("result = %+v, want the discarded first-candidate fallback (caller must abort)", result)
	}
}

// currencyPrice 是带币种标记的测试价目。
type currencyPrice struct {
	nanos    int64
	currency string
}

type currencyPrices map[uint]currencyPrice

func (p currencyPrices) Prices(_ context.Context, id uint) ([]billing.DatedPrice, error) {
	v, ok := p[id]
	if !ok {
		return nil, nil
	}
	return []billing.DatedPrice{{
		EffectiveAt: costNow.Add(-time.Hour),
		Currency:    v.currency,
		Base:        billing.BasePrice{Input: v.nanos, Output: v.nanos},
	}}, nil
}

func TestPriceCandidatesAvoidsCrossCurrencyComparison(t *testing.T) {
	t.Parallel()

	cands := []model.Candidate{{ProviderModelID: 1}, {ProviderModelID: 2}, {ProviderModelID: 3}}
	deps := StrategyDeps{Prices: currencyPrices{
		1: {nanos: 3_000_000, currency: "USD"}, // 比较币种：USD
		2: {nanos: 1_000_000, currency: "CNY"}, // 原始纳元更小，但币种不可比
		3: {nanos: 2_000_000, currency: "USD"},
	}}
	priced, err := priceCandidates(context.Background(), cands, costNow, deps)
	if err != nil {
		t.Fatalf("priceCandidates err = %v", err)
	}
	if !priced[0].ok || priced[0].candidate.ProviderModelID != 3 {
		t.Fatalf("cheapest comparable candidate = %+v, want USD id=3", priced[0])
	}
	for _, pc := range priced {
		if pc.currency == "CNY" && pc.ok {
			t.Fatalf("cross-currency candidate must be marked unpriced: %+v", pc)
		}
	}
}

func TestPriceCandidatesSingleCurrencyStillSorted(t *testing.T) {
	t.Parallel()

	cands := []model.Candidate{{ProviderModelID: 1}, {ProviderModelID: 2}}
	deps := StrategyDeps{Prices: currencyPrices{
		1: {nanos: 3_000_000, currency: "CNY"},
		2: {nanos: 1_000_000, currency: "CNY"},
	}}
	priced, err := priceCandidates(context.Background(), cands, costNow, deps)
	if err != nil {
		t.Fatalf("priceCandidates err = %v", err)
	}
	if priced[0].candidate.ProviderModelID != 2 || !priced[0].ok {
		t.Fatalf("cheapest candidate = %+v, want CNY id=2", priced[0])
	}
}
