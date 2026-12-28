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

package imagex

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"testing"
)

func b64(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func decodeResult(t *testing.T, r Result) image.Image {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		t.Fatal(err)
	}
	if got := SniffType(raw); got != r.MediaType {
		t.Fatalf("declared %s but bytes are %s", r.MediaType, got)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func encodePNG(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestWebPIsTranscodedToPNG(t *testing.T) {
	for _, f := range []string{"testdata/blue-purple-pink.lossless.webp", "testdata/yellow_rose.lossy-with-alpha.webp"} {
		r := NormalizeBase64("image/webp", b64(t, f))
		if !r.Changed || r.MediaType != "image/png" {
			t.Fatalf("%s: got changed=%v type=%s, want PNG", f, r.Changed, r.MediaType)
		}
		raw, _ := os.ReadFile(f)
		cfg, _, _ := image.DecodeConfig(bytes.NewReader(raw))
		if b := decodeResult(t, r).Bounds(); b.Dx() != cfg.Width || b.Dy() != cfg.Height {
			t.Fatalf("%s: size changed to %v", f, b)
		}
	}
}

func TestSmallPNGAndJPEGPassThrough(t *testing.T) {
	data := encodePNG(t, 64, 32)
	if r := NormalizeBase64("image/png", data); r.Changed || r.Data != data || r.MediaType != "image/png" {
		t.Fatalf("small PNG should pass through unchanged")
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 10, 10)), nil)
	jd := base64.StdEncoding.EncodeToString(buf.Bytes())
	if r := NormalizeBase64("image/jpeg", jd); r.Changed || r.Data != jd {
		t.Fatalf("small JPEG should pass through unchanged")
	}
}

func TestOversizedPNGIsDownscaled(t *testing.T) {
	r := NormalizeBase64("image/png", encodePNG(t, MaxDimension+2000, 100))
	if !r.Changed {
		t.Fatal("oversized PNG should be rewritten")
	}
	b := decodeResult(t, r).Bounds()
	if b.Dx() != MaxDimension || b.Dy() != 100*MaxDimension/(MaxDimension+2000) {
		t.Fatalf("unexpected size %v", b)
	}
}

func TestUndecodableInputPassesThrough(t *testing.T) {
	cases := map[string]string{
		"not base64":     "%%%",
		"garbage":        base64.StdEncoding.EncodeToString([]byte("hello world")),
		"truncated webp": base64.StdEncoding.EncodeToString([]byte("RIFF\x10\x00\x00\x00WEBPVP8 ")),
		"gif":            base64.StdEncoding.EncodeToString([]byte("GIF89a\x01\x00\x01\x00")),
	}
	for name, data := range cases {
		if r := NormalizeBase64("image/webp", data); r.Changed || r.Data != data || r.MediaType != "image/webp" {
			t.Fatalf("%s: should pass through unchanged, got %+v", name, r.MediaType)
		}
	}
}

func TestCacheReturnsSameResult(t *testing.T) {
	data := b64(t, "testdata/blue-purple-pink.lossless.webp")
	a, b := NormalizeBase64("image/webp", data), NormalizeBase64("image/webp", data)
	if a != b {
		t.Fatal("cached result differs")
	}
}

// 伪造 IHDR 声明 100000×100000 的 PNG：整图解码会按声明尺寸分配数十 GB，
// 头部尺寸上限必须在解码前拦住它并原样返回。
func TestNormalizeRejectsDeclaredDecompressionBomb(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(encodePNG(t, 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	binary.BigEndian.PutUint32(raw[16:20], 100000)
	binary.BigEndian.PutUint32(raw[20:24], 100000)
	binary.BigEndian.PutUint32(raw[29:33], crc32.ChecksumIEEE(raw[12:29]))
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width != 100000 || cfg.Height != 100000 {
		t.Fatalf("crafted header config = %+v err=%v", cfg, err)
	}
	if got := normalize(raw); got.Changed || got.Data != "" || got.MediaType != "" {
		t.Fatalf("normalize(bomb header) = %+v, want unchanged", got)
	}
	if r := NormalizeBase64("image/png", base64.StdEncoding.EncodeToString(raw)); r.Changed {
		t.Fatal("bomb header must not be rewritten")
	}
}

func TestWithinDecodeLimits(t *testing.T) {
	cases := []struct {
		w, h int
		want bool
	}{
		{MaxDimension, MaxDimension, true},
		{MaxDimension + 2000, 100, true},
		{100000, 100000, false},
		{maxDecodeSide + 1, 1, false},
		{0, 1, false},
	}
	for _, c := range cases {
		if got := withinDecodeLimits(image.Config{Width: c.w, Height: c.h}); got != c.want {
			t.Errorf("withinDecodeLimits(%d×%d) = %v, want %v", c.w, c.h, got, c.want)
		}
	}
}

// 截图工具导出的无损 WebP 常是「VP8X(alpha+ICC) + ICCP + VP8L」结构，x/image/webp 直接解码会失败。
func TestExtendedLosslessWebPWithICCIsTranscoded(t *testing.T) {
	simple, err := os.ReadFile("testdata/blue-purple-pink.lossless.webp")
	if err != nil {
		t.Fatal(err)
	}
	vp8l := findRIFFChunk(simple, "VP8L")
	cfg, _, err := image.DecodeConfig(bytes.NewReader(simple))
	if vp8l == nil || err != nil {
		t.Fatal("fixture is not a simple lossless WebP")
	}
	vp8x := make([]byte, 10)
	vp8x[0] = 0x30                    // alpha + ICC
	w, h := cfg.Width-1, cfg.Height-1 // 24 位小端
	vp8x[4], vp8x[5], vp8x[6] = byte(w), byte(w>>8), byte(w>>16)
	vp8x[7], vp8x[8], vp8x[9] = byte(h), byte(h>>8), byte(h>>16)
	chunk := func(fourCC string, data []byte) []byte {
		out := append([]byte(fourCC), binary.LittleEndian.AppendUint32(nil, uint32(len(data)))...)
		out = append(out, data...)
		if len(data)&1 == 1 {
			out = append(out, 0)
		}
		return out
	}
	body := append([]byte("WEBP"), chunk("VP8X", vp8x)...)
	body = append(body, chunk("ICCP", bytes.Repeat([]byte{7}, 456))...)
	body = append(body, chunk("VP8L", vp8l)...)
	file := append([]byte("RIFF"), binary.LittleEndian.AppendUint32(nil, uint32(len(body)))...)
	file = append(file, body...)

	r := NormalizeBase64("image/webp", base64.StdEncoding.EncodeToString(file))
	if !r.Changed || r.MediaType != "image/png" {
		t.Fatalf("got changed=%v type=%s, want PNG", r.Changed, r.MediaType)
	}
	if b := decodeResult(t, r).Bounds(); b.Dx() != cfg.Width || b.Dy() != cfg.Height {
		t.Fatalf("size changed to %v", b)
	}
}
