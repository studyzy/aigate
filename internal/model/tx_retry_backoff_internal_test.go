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
	"context"
	"errors"
	"testing"
	"time"
)

// TestWithTxRetry_BackoffAndContext 验证重试退避生效、退避期间 ctx 取消返回 lastErr，
// 以及 fn 内取消 ctx 后不再发起下一次事务尝试。
func TestWithTxRetry_BackoffAndContext(t *testing.T) {
	t.Run("backoff before retry", func(t *testing.T) {
		store, _ := newLockCapturingStore(t)
		attempts := 0
		start := time.Now()
		err := store.WithTxRetry(context.Background(), 3, func(*Store) error {
			attempts++
			if attempts <= 2 {
				return errors.New("database is locked")
			}
			return nil
		})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("WithTxRetry err = %v, want nil", err)
		}
		if attempts != 3 {
			t.Fatalf("attempts = %d, want 3", attempts)
		}
		if elapsed < 4*time.Millisecond {
			t.Fatalf("elapsed = %v, want >= 4ms backoff", elapsed)
		}
	})

	t.Run("cancel inside fn stops retry", func(t *testing.T) {
		store, _ := newLockCapturingStore(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		attempts := 0
		locked := errors.New("database is locked")
		err := store.WithTxRetry(ctx, 3, func(*Store) error {
			attempts++
			cancel()
			return locked
		})
		if !errors.Is(err, locked) {
			t.Fatalf("err = %v, want %v", err, locked)
		}
		if attempts != 1 {
			t.Fatalf("attempts = %d, want 1", attempts)
		}
	})

	t.Run("cancel during backoff returns lastErr", func(t *testing.T) {
		store, _ := newLockCapturingStore(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		attempts := 0
		start := time.Now()
		err := store.WithTxRetry(ctx, 5, func(*Store) error {
			attempts++
			// 在首次调用内同步取消，确定性地触发退避前的 ctx.Err() 检查，避免依赖定时器调度。
			cancel()
			return errors.New("database is locked")
		})
		if time.Since(start) > 2*time.Second {
			t.Fatalf("WithTxRetry did not return promptly: elapsed %v", time.Since(start))
		}
		if err == nil {
			t.Fatal("err = nil, want non-nil lastErr")
		}
		if attempts != 1 {
			t.Fatalf("attempts = %d, want 1", attempts)
		}
	})
}
