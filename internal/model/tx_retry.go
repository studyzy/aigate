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
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// WithTxRetry 在事务内执行 fn，并对死锁/锁等待/序列化冲突类瞬时错误重试。
// attempts 是总尝试次数上限（含首次；<=0 按 1 处理），每次尝试都重新开启事务，
// 因此 fn 内的读取会在新事务中重新执行（可看到其他事务提交后的用量与预占）。
// 不可重试错误（业务错误、校验错误等）立即原样返回；达到次数上限仍失败则返回最后一次错误。
func (s *Store) WithTxRetry(ctx context.Context, attempts int, fn func(tx *Store) error) error {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		err := s.WithTx(ctx, fn)
		if err == nil {
			return nil
		}
		if !IsRetryableTxError(err) {
			return err
		}
		lastErr = err
		if attempt == attempts-1 || ctx.Err() != nil {
			break
		}
		// 指数退避（2ms 起步、封顶 20ms）叠加半幅随机抖动，避免并发事务同步重试再次撞锁。
		base := 2 * time.Millisecond * time.Duration(1<<uint(attempt))
		if base > 20*time.Millisecond || base <= 0 {
			base = 20 * time.Millisecond
		}
		d := base + time.Duration(rand.Int64N(int64(base)/2+1))
		select {
		case <-ctx.Done():
			return lastErr
		case <-time.After(d):
		}
	}
	return lastErr
}

// IsRetryableTxError 判断事务错误是否属于可重试的瞬时锁/序列化冲突：
// 覆盖 MySQL 1213（死锁）/1205（锁等待超时）、SQLite busy/locked 与常见
// deadlock / lock wait timeout / serialization failure 文本（沿错误链检查），
// 以及 PostgreSQL 族错误码 40P01（死锁）与 40001（序列化失败）。
// nil、参数校验错误与其他业务错误返回 false，不做重试。
func IsRetryableTxError(err error) bool {
	if err == nil {
		return false
	}
	if IsValidationError(err) {
		return false
	}
	// PostgreSQL 族（含兼容协议）：40P01 死锁、40001 序列化失败，沿错误链判定。
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "40P01" || pgErr.Code == "40001") {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, pattern := range []string{
		"error 1213",
		"error 1205",
		"deadlock",
		"lock wait timeout",
		"serialization failure",
		"could not serialize access",
		"sqlite_busy",
		"sqlite_locked",
		"database is locked",
		"database table is locked",
	} {
		if strings.Contains(msg, pattern) {
			return true
		}
	}
	return false
}
