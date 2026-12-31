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

package model_test

import "testing"

func TestReplaceSessionIdentifyRulesIfEqual(t *testing.T) {
	store := newTestStore(t)
	ctx := testCtx()
	const oldRaw = `[{"header":"X-Old"}]`
	const newRaw = `[{"header":"X-New"}]`
	if _, err := store.UpdateSettings(ctx, map[string]any{"session_identify_rules": oldRaw}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	ok, err := store.ReplaceSessionIdentifyRulesIfEqual(ctx, `[{"header":"X-Other"}]`, newRaw)
	if err != nil || ok {
		t.Fatalf("mismatch = (%v, %v), want (false, nil)", ok, err)
	}
	ok, err = store.ReplaceSessionIdentifyRulesIfEqual(ctx, oldRaw, newRaw)
	if err != nil || !ok {
		t.Fatalf("match = (%v, %v), want (true, nil)", ok, err)
	}
	st, err := store.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if st.SessionIdentifyRules != newRaw {
		t.Fatalf("stored = %q, want %q", st.SessionIdentifyRules, newRaw)
	}
}
