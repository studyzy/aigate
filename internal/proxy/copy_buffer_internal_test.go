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
	"bytes"
	"errors"
	"io"
	"testing"
)

// 隐藏 WriterTo/ReaderFrom，确保测试真正走 io.CopyBuffer 的缓冲拷贝路径。
type plainReader struct{ io.Reader }

type plainWriter struct{ io.Writer }

type errAfterReader struct {
	data []byte
	err  error
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

func TestCopyWithPooledBuffer_CopiesExactBytes(t *testing.T) {
	src1 := make([]byte, 100*1024)
	for i := range src1 {
		src1[i] = byte(i * 31)
	}
	var dst1 bytes.Buffer
	n, err := copyWithPooledBuffer(plainWriter{&dst1}, plainReader{bytes.NewReader(src1)})
	if err != nil {
		t.Fatalf("first copy error: %v", err)
	}
	if n != int64(len(src1)) {
		t.Fatalf("first copy n = %d, want %d", n, len(src1))
	}
	if !bytes.Equal(dst1.Bytes(), src1) {
		t.Fatal("first copy bytes mismatch")
	}

	// 第二次使用不同内容、非整 buffer 长度的数据，验证复用 buffer 不残留旧字节。
	src2 := make([]byte, copyBufferSize+123)
	for i := range src2 {
		src2[i] = byte(255 - (i % 251))
	}
	var dst2 bytes.Buffer
	n, err = copyWithPooledBuffer(plainWriter{&dst2}, plainReader{bytes.NewReader(src2)})
	if err != nil {
		t.Fatalf("second copy error: %v", err)
	}
	if n != int64(len(src2)) {
		t.Fatalf("second copy n = %d, want %d", n, len(src2))
	}
	if !bytes.Equal(dst2.Bytes(), src2) {
		t.Fatal("second copy bytes mismatch")
	}
}

func TestCopyWithPooledBuffer_ShortWriteAndError(t *testing.T) {
	wantErr := errors.New("mid-stream read failure")
	for i := 0; i < 50; i++ {
		payload := bytes.Repeat([]byte{byte(i + 1)}, 4096)
		var dst bytes.Buffer
		n, err := copyWithPooledBuffer(plainWriter{&dst}, plainReader{&errAfterReader{data: payload, err: wantErr}})
		if !errors.Is(err, wantErr) {
			t.Fatalf("iteration %d: err = %v, want %v", i, err, wantErr)
		}
		if n != int64(len(payload)) || !bytes.Equal(dst.Bytes(), payload) {
			t.Fatalf("iteration %d: copied n=%d bytes match=%v", i, n, bytes.Equal(dst.Bytes(), payload))
		}
	}

	// 短写（未返回错误但 n < len(p)）应按 io.Copy 语义返回 io.ErrShortWrite。
	shortWriter := plainWriter{writerFunc(func(p []byte) (int, error) { return len(p) / 2, nil })}
	_, err := copyWithPooledBuffer(shortWriter, plainReader{bytes.NewReader(make([]byte, 1024))})
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write err = %v, want %v", err, io.ErrShortWrite)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
