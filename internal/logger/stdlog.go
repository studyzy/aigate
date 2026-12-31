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

package logger

import (
	"context"
	"log"
	"runtime"
	"strings"
)

// stdWriter 把标准库 log.Logger 的每条输出按固定级别转交本包统一出口。
type stdWriter struct {
	level Level
}

// NewStdLogger 返回写入本包日志出口的标准库 *log.Logger，用于桥接 net/http.Server.ErrorLog、
// GORM logger 等只接受 *log.Logger 的组件。flags 为 0：时间由 handler 统一输出，避免双时间戳与前导空行。
// 返回的 logger 不持有构造时的 slog 后端快照，每次写入都委托到当前 slog 默认 logger。
func NewStdLogger(level Level) *log.Logger {
	return log.New(&stdWriter{level: level}, "", 0)
}

// Write 实现 io.Writer：去掉尾部换行后按固定级别写一条日志；空行跳过。
func (w *stdWriter) Write(p []byte) (int, error) {
	line := strings.TrimRight(string(p), "\r\n")
	if line != "" {
		emitAt(context.Background(), w.level.slogLevel(), line, bridgeCallerPC())
	}
	return len(p), nil
}

// bridgeCallerPC 从标准库 log 桥接栈中取触发 Printf 的业务调用方 PC；跳过 runtime、
// 标准库 log 与本包帧。取不到时返回 0，此时 handler 不输出 source。
func bridgeCallerPC() uintptr {
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:])
	for _, pc := range pcs[:n] {
		fn := runtime.FuncForPC(pc)
		if fn == nil {
			return 0
		}
		name := fn.Name()
		if strings.HasPrefix(name, "runtime.") ||
			strings.HasPrefix(name, "log.") ||
			strings.Contains(name, "/internal/logger.") {
			continue
		}
		return pc
	}
	return 0
}
