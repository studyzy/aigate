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

// Package logger 提供网关统一的日志出口：级别过滤、文本/JSON 格式、控制台与文件轮转输出、
// 调用点定位以及上下文附带字段。
//
// 当前实现委托 Go 标准库 log/slog：每次调用取 slog.Default() 的 handler，Configure 只负责
// 构造 handler 并安装默认 logger；后续如需替换后端只改本包内部，调用方代码无需改动。
// 除本包外，生产代码不应直接导入 log/slog。
package logger

import (
	"context"
	"log/slog"
	"runtime"
	"time"
)

// ctxFieldsKey 是上下文附带日志字段在 context.Context 中的键。
type ctxFieldsKey struct{}

// WithField 在 ctx 上追加一个 key/value 字段；不修改原 ctx 持有的切片，返回的 ctx
// 可继续嵌套叠加。nil ctx 视为 context.Background()。
func WithField(ctx context.Context, key string, value any) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	old := ctxFields(ctx)
	fields := make([]any, 0, len(old)+2)
	fields = append(fields, old...)
	fields = append(fields, key, value)
	return context.WithValue(ctx, ctxFieldsKey{}, fields)
}

// WithFields 在 ctx 上整体追加一组 key/value 字段并保持 args 顺序；不修改原 ctx
// 持有的切片。nil ctx 视为 context.Background()。
func WithFields(ctx context.Context, args ...any) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(args) == 0 {
		return ctx
	}
	old := ctxFields(ctx)
	fields := make([]any, 0, len(old)+len(args))
	fields = append(fields, old...)
	fields = append(fields, args...)
	return context.WithValue(ctx, ctxFieldsKey{}, fields)
}

// ctxFields 返回 ctx 上已挂载的日志字段；没有时返回 nil。
func ctxFields(ctx context.Context) []any {
	if ctx == nil {
		return nil
	}
	fields, _ := ctx.Value(ctxFieldsKey{}).([]any)
	return fields
}

// Debug 输出 debug 级别日志。
func Debug(msg string, args ...any) {
	emit(context.Background(), LevelDebug.slogLevel(), msg, args...)
}

// Info 输出 info 级别日志。
func Info(msg string, args ...any) {
	emit(context.Background(), LevelInfo.slogLevel(), msg, args...)
}

// Warn 输出 warn 级别日志。
func Warn(msg string, args ...any) {
	emit(context.Background(), LevelWarn.slogLevel(), msg, args...)
}

// Error 输出 error 级别日志。
func Error(msg string, args ...any) {
	emit(context.Background(), LevelError.slogLevel(), msg, args...)
}

// DebugContext 输出 debug 级别日志，并附带 ctx 上挂载的字段。
func DebugContext(ctx context.Context, msg string, args ...any) {
	emit(ctx, LevelDebug.slogLevel(), msg, args...)
}

// InfoContext 输出 info 级别日志，并附带 ctx 上挂载的字段。
func InfoContext(ctx context.Context, msg string, args ...any) {
	emit(ctx, LevelInfo.slogLevel(), msg, args...)
}

// WarnContext 输出 warn 级别日志，并附带 ctx 上挂载的字段。
func WarnContext(ctx context.Context, msg string, args ...any) {
	emit(ctx, LevelWarn.slogLevel(), msg, args...)
}

// ErrorContext 输出 error 级别日志，并附带 ctx 上挂载的字段。
func ErrorContext(ctx context.Context, msg string, args ...any) {
	emit(ctx, LevelError.slogLevel(), msg, args...)
}

// emit 是包内标准日志入口：先判定当前 handler 是否启用该级别（未启用不取调用栈），
// 启用后用 runtime.Callers 跳过 runtime、emit 与公开包装帧取业务调用方 PC，
// 使 source 指向真实调用点而不是本包内部。
func emit(ctx context.Context, lvl slog.Level, msg string, args ...any) {
	if ctx == nil {
		ctx = context.Background()
	}
	h := slog.Default().Handler()
	if !h.Enabled(ctx, lvl) {
		return
	}
	var pcs [1]uintptr
	runtime.Callers(3, pcs[:])
	emitRecord(ctx, h, lvl, msg, pcs[0], args...)
}

// emitAt 与 emit 共用同一记录出口，但由调用方提供调用点 PC（0 表示不输出 source），
// 供 NewStdLogger 桥接标准库 log 使用。
func emitAt(ctx context.Context, lvl slog.Level, msg string, pc uintptr, args ...any) {
	if ctx == nil {
		ctx = context.Background()
	}
	h := slog.Default().Handler()
	if !h.Enabled(ctx, lvl) {
		return
	}
	emitRecord(ctx, h, lvl, msg, pc, args...)
}

// emitRecord 构造 Record 并交给 handler：ctx 字段按设置顺序排在显式 args 之前。
func emitRecord(ctx context.Context, h slog.Handler, lvl slog.Level, msg string, pc uintptr, args ...any) {
	rec := slog.NewRecord(time.Now(), lvl, msg, pc)
	if fields := ctxFields(ctx); len(fields) > 0 {
		rec.Add(fields...)
	}
	rec.Add(args...)
	_ = h.Handle(ctx, rec)
}
