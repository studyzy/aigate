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

import (
	"io"
	"sync"
)

// copyBufferSize 与 io.Copy 默认缓冲区大小保持一致（32 KiB），不改变拷贝分片与写出时序。
const copyBufferSize = 32 * 1024

// copyBufferPool 复用中转拷贝缓冲区，元素为 *[]byte 以避免 interface 装箱分配。
var copyBufferPool = sync.Pool{New: func() any {
	b := make([]byte, copyBufferSize)
	return &b
}}

// copyWithPooledBuffer 使用池化缓冲区将 src 拷贝到 dst，返回字节数与首个拷贝错误。
func copyWithPooledBuffer(dst io.Writer, src io.Reader) (int64, error) {
	ptr := copyBufferPool.Get().(*[]byte)
	defer copyBufferPool.Put(ptr)
	if cap(*ptr) < copyBufferSize {
		b := make([]byte, copyBufferSize)
		*ptr = b
	}
	buf := (*ptr)[:copyBufferSize]
	return io.CopyBuffer(dst, src, buf)
}
