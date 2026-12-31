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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tencentcloud/aigate/internal/admin"
	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/dto"
)

// namedStrategies 按名称区分不同实例注入的策略目录。
type namedStrategies struct {
	name string
}

func (s namedStrategies) List() []dto.RouterStrategy {
	return []dto.RouterStrategy{{Name: s.name, Title: s.name}}
}

func (s namedStrategies) ValidateConfig(_ context.Context, _, raw string) (json.RawMessage, error) {
	if raw == "" {
		return json.RawMessage("{}"), nil
	}
	return json.RawMessage(raw), nil
}

func (s namedStrategies) DeriveTargets(_ context.Context, _, _ string) ([]uint, bool, error) {
	return nil, false, nil
}

func TestRouterStrategies_ParallelMuxIsolation(t *testing.T) {
	t.Parallel()

	srvA, _, tokenA := newAdminServerWithOpts(t, admin.WithRouterStrategies(namedStrategies{name: "strategy-a"}))
	srvB, _, tokenB := newAdminServerWithOpts(t, admin.WithRouterStrategies(namedStrategies{name: "strategy-b"}))

	// 实例 C 不传策略 option：即便 A/B 已装配，C 也必须保持未装配的 503。
	storeC := newTestStore(t)
	muxC := http.NewServeMux()
	admin.Register(muxC, storeC, billing.NewStoreSource(storeC), nil, nil, nil, nil, nil, nil)
	srvC := httptest.NewServer(muxC)
	t.Cleanup(srvC.Close)
	_, tokenC := seedAdmin(t, storeC)

	cases := []struct {
		srv    *httptest.Server
		token  string
		status int
		want   string
	}{
		{srvA, tokenA, http.StatusOK, "strategy-a"},
		{srvB, tokenB, http.StatusOK, "strategy-b"},
		{srvC, tokenC, http.StatusServiceUnavailable, ""},
	}

	var wg sync.WaitGroup
	for _, tc := range cases {
		for j := 0; j < 10; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				status, body := doRequest(t, tc.srv, http.MethodGet, "/admin/service-models/strategies", tc.token, nil)
				if status != tc.status {
					t.Errorf("GET strategies status = %d, want %d (body=%s)", status, tc.status, body)
					return
				}
				if tc.status == http.StatusOK {
					var out struct {
						Strategies []dto.RouterStrategy `json:"strategies"`
					}
					if err := json.Unmarshal(body, &out); err != nil || len(out.Strategies) != 1 || out.Strategies[0].Name != tc.want {
						t.Errorf("GET strategies body = %s, want only %s (err=%v)", body, tc.want, err)
					}
				}
			}()
		}
	}
	wg.Wait()
}
