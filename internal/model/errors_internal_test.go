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

package model

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsDuplicatedPostgres(t *testing.T) {
	err := fmt.Errorf("insert: %w", &pgconn.PgError{Code: "23505"})
	if !IsDuplicated(err) {
		t.Fatalf("IsDuplicated(23505) = false, want true")
	}
	other := fmt.Errorf("insert: %w", &pgconn.PgError{Code: "23503"})
	if IsDuplicated(other) {
		t.Fatalf("IsDuplicated(23503) = true, want false")
	}
}

func TestIsRetryableTxErrorPostgres(t *testing.T) {
	for _, code := range []string{"40P01", "40001"} {
		err := fmt.Errorf("tx: %w", &pgconn.PgError{Code: code})
		if !IsRetryableTxError(err) {
			t.Fatalf("IsRetryableTxError(%s) = false, want true", code)
		}
	}
}
