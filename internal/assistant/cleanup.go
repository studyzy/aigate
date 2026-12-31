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

// 管理助手的进程装配辅助：默认工具目录构造与后台清理循环。

package assistant

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/tencentcloud/aigate/internal/logger"
	"github.com/tencentcloud/aigate/internal/openapispec"
)

// defaultAssistantCleanupInterval 是后台清理循环的默认周期（资源保留/过期审批清理）。
const defaultAssistantCleanupInterval = 15 * time.Minute

// assistantCleanupStopTimeout 是清理循环退出等待的兜底上界，避免 DB 调用忽略 cancel 时无限挂住。
const assistantCleanupStopTimeout = 5 * time.Second

// DefaultCatalog 从内嵌 OpenAPI 快照构造管理助手的默认工具目录（启动期一次性调用）。
func DefaultCatalog() (*Catalog, error) {
	spec, err := openapispec.ParseOpenAPISpec(AssistantOpenAPISnapshot(), true)
	if err != nil {
		return nil, fmt.Errorf("parse embedded openapi snapshot: %w", err)
	}
	catalog, err := BuildCatalog(spec)
	if err != nil {
		return nil, fmt.Errorf("build assistant tool catalog: %w", err)
	}
	return catalog, nil
}

// StartCleanupLoop 启动后台清理循环：按 interval 周期调用 CleanupTick（过期审批、死运行、
// 过期保留数据）。ctx 用于随进程上下文取消；interval <= 0 时使用默认 15 分钟。
// 返回的停止函数幂等：取消循环并有界等待 goroutine 退出；错误只记录固定元数据，不含参数或载荷。
func StartCleanupLoop(ctx context.Context, svc *Service, interval time.Duration) func() {
	if svc == nil {
		return func() {}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if interval <= 0 {
		interval = defaultAssistantCleanupInterval
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				if err := svc.CleanupTick(loopCtx); err != nil {
					logger.Warn("assistant cleanup tick failed", "error", err)
				}
			}
		}
	}()
	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(assistantCleanupStopTimeout):
				logger.Warn("assistant cleanup loop did not stop in time")
			}
		})
	}
}
