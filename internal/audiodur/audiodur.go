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

// Package audiodur 提供纯 Go 标准库实现的音频时长测算：按格式解析容器头或逐帧累计，
// 支持增量写入（逐字节写入与一次性写入结果一致），供上层在转发音频响应时统计时长。
// 本包不依赖 cgo 或第三方库；头部损坏、越界或无法确定时长时 Seconds 返回 false。
package audiodur

import (
	"encoding/binary"
	"math"
	"strings"
)

const (
	// pcmByteRate 是裸 PCM 的默认字节率（按 48kHz 16-bit 单声道水印口径测算）。
	pcmByteRate = 48000
	// opusSampleRate 是 Ogg Opus 的 granulePosition 时基（固定 48kHz）。
	opusSampleRate = 48000
	// maxPending 限制单个解析状态缓存的未完成字节数，避免畸形输入导致内存无限增长。
	maxPending = 1 << 20
)

// formatKind 标识 Tracker 当前解析的音频格式。
type formatKind int

const (
	kindUnknown formatKind = iota
	kindPCM
	kindWAV
	kindMP3
	kindOpus
	kindFLAC
	kindAAC
	kindSniff
)

// Tracker 是音频时长增量解析器，实现 io.Writer。
// 通过 NewFormat 指定格式，或通过 NewSniffer 按首部字节嗅探格式；
// 解析成功前 Seconds 返回 false，解析失败后始终返回 false。
type Tracker struct {
	kind    formatKind
	invalid bool
	total   int64
	buf     []byte

	inner *Tracker // 嗅探器识别格式后委托给具体格式的解析器

	seconds float64 // MP3/AAC 逐帧累计的秒数

	// WAV 状态
	wavByteRate uint64
	wavDataOff  int64
	wavDone     bool

	// MP3 状态
	mp3State         int // 0=待判定 ID3/首帧，1=跳过 ID3v2 载荷，2=解析音频帧
	mp3SkipRemaining int64
	mp3Done          bool // 已遇到合法尾部元数据标签，停止解析并保留已累计时长

	// FLAC 状态
	flacDone         bool
	flacSampleRate   uint64
	flacTotalSamples uint64

	// Opus（Ogg）状态
	oggHasGranule bool
	oggGranule    int64

	// AAC（ADTS）状态
	aacFrames int
}

// NewFormat 按显式格式名创建解析器，支持 pcm|wav|mp3|opus|flac|aac；
// 空串或未知格式返回恒为未知的解析器。
func NewFormat(format string) *Tracker {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "pcm":
		return &Tracker{kind: kindPCM}
	case "wav":
		return &Tracker{kind: kindWAV}
	case "mp3":
		return &Tracker{kind: kindMP3}
	case "opus":
		return &Tracker{kind: kindOpus}
	case "flac":
		return &Tracker{kind: kindFLAC}
	case "aac":
		return &Tracker{kind: kindAAC}
	default:
		return &Tracker{kind: kindUnknown}
	}
}

// NewSniffer 创建按首部字节嗅探格式的解析器：
// RIFF..WAVE 识别为 wav、fLaC 识别为 flac、OggS 识别为 opus（Ogg）、
// ID3 或 MPEG 音频帧同步识别为 mp3；无法识别时恒为未知。
func NewSniffer() *Tracker {
	return &Tracker{kind: kindSniff}
}

// Write 追加音频字节，始终返回 len(p) 与 nil 错误；解析失败不会中断写入。
func (t *Tracker) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if t == nil {
		return len(p), nil
	}
	if t.kind == kindSniff {
		if t.inner != nil {
			return t.inner.Write(p)
		}
		if t.invalid {
			return len(p), nil
		}
		t.buf = append(t.buf, p...)
		t.feedSniff()
		return len(p), nil
	}
	if t.kind == kindUnknown || t.invalid {
		return len(p), nil
	}
	t.total += int64(len(p))
	if t.kind == kindPCM {
		return len(p), nil
	}
	t.buf = append(t.buf, p...)
	t.feed()
	if !t.invalid && len(t.buf) > maxPending {
		t.fail()
	}
	return len(p), nil
}

// Seconds 返回当前可解析的时长（秒）；仅在能确定时长时返回 true。
func (t *Tracker) Seconds() (float64, bool) {
	if t == nil {
		return 0, false
	}
	if t.kind == kindSniff {
		if t.inner != nil {
			return t.inner.Seconds()
		}
		return 0, false
	}
	if t.invalid {
		return 0, false
	}
	var sec float64
	var ok bool
	switch t.kind {
	case kindPCM:
		if t.total > 0 {
			sec = float64(t.total) / pcmByteRate
			ok = true
		}
	case kindWAV:
		if t.wavDone && t.wavByteRate > 0 && t.total > t.wavDataOff {
			sec = float64(t.total-t.wavDataOff) / float64(t.wavByteRate)
			ok = true
		}
	case kindMP3:
		if t.seconds > 0 {
			sec = t.seconds
			ok = true
		}
	case kindFLAC:
		if t.flacDone && t.flacSampleRate > 0 && t.flacTotalSamples > 0 {
			sec = float64(t.flacTotalSamples) / float64(t.flacSampleRate)
			ok = true
		}
	case kindOpus:
		if t.oggHasGranule {
			sec = float64(t.oggGranule) / opusSampleRate
			ok = true
		}
	case kindAAC:
		if t.aacFrames > 0 {
			sec = t.seconds
			ok = true
		}
	}
	if !ok || math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 0 {
		return 0, false
	}
	return sec, true
}

func (t *Tracker) fail() {
	t.invalid = true
	t.buf = nil
}

// prefixMatch 判断 b 是否为 prefix 的已接收前缀，用于增量输入下提前判定格式失配。
func prefixMatch(b []byte, prefix string) bool {
	if len(b) > len(prefix) {
		b = b[:len(prefix)]
	}
	return string(b) == prefix[:len(b)]
}

func (t *Tracker) feed() {
	switch t.kind {
	case kindWAV:
		t.feedWAV()
	case kindMP3:
		t.feedMP3()
	case kindFLAC:
		t.feedFLAC()
	case kindOpus:
		t.feedOpus()
	case kindAAC:
		t.feedAAC()
	}
}

func (t *Tracker) feedSniff() {
	if t.invalid {
		return
	}
	b := t.buf
	if len(b) == 0 {
		return
	}
	var format string
	switch b[0] {
	case 'R':
		if len(b) < 4 {
			if !prefixMatch(b, "RIFF") {
				t.fail()
			}
			return
		}
		if string(b[:4]) != "RIFF" {
			t.fail()
			return
		}
		if len(b) < 12 {
			return
		}
		if string(b[8:12]) != "WAVE" {
			t.fail()
			return
		}
		format = "wav"
	case 'f':
		if len(b) < 4 {
			if !prefixMatch(b, "fLaC") {
				t.fail()
			}
			return
		}
		if string(b[:4]) != "fLaC" {
			t.fail()
			return
		}
		format = "flac"
	case 'O':
		if len(b) < 4 {
			if !prefixMatch(b, "OggS") {
				t.fail()
			}
			return
		}
		if string(b[:4]) != "OggS" {
			t.fail()
			return
		}
		format = "opus"
	case 'I':
		if len(b) < 3 {
			if !prefixMatch(b, "ID3") {
				t.fail()
			}
			return
		}
		if string(b[:3]) != "ID3" {
			t.fail()
			return
		}
		format = "mp3"
	case 0xFF:
		if len(b) < 2 {
			return
		}
		// 要求 11 位 MPEG 音频同步且 layer 位非 0，避免把 ADTS（layer=0）误判为 mp3。
		if b[1]&0xE0 != 0xE0 || (b[1]>>1)&0x03 == 0 {
			t.fail()
			return
		}
		format = "mp3"
	default:
		t.fail()
		return
	}
	inner := NewFormat(format)
	t.inner = inner
	t.buf = nil
	_, _ = inner.Write(b)
}

func (t *Tracker) feedWAV() {
	if t.invalid || t.wavDone {
		t.buf = nil
		return
	}
	b := t.buf
	if len(b) < 4 {
		if !prefixMatch(b, "RIFF") {
			t.fail()
		}
		return
	}
	if string(b[:4]) != "RIFF" {
		t.fail()
		return
	}
	if len(b) < 12 {
		return
	}
	if string(b[8:12]) != "WAVE" {
		t.fail()
		return
	}
	// 从 offset 12 顺序扫描 chunk，找到 fmt（byteRate）与 data（数据起点）。
	pos := 12
	for {
		if pos+8 > len(b) {
			return
		}
		id := string(b[pos : pos+4])
		size := int64(binary.LittleEndian.Uint32(b[pos+4 : pos+8]))
		switch id {
		case "fmt ":
			if size < 16 {
				t.fail()
				return
			}
			if pos+8+16 > len(b) {
				return
			}
			byteRate := binary.LittleEndian.Uint32(b[pos+16 : pos+20])
			if byteRate == 0 {
				t.fail()
				return
			}
			t.wavByteRate = uint64(byteRate)
		case "data":
			if t.wavByteRate == 0 {
				t.fail()
				return
			}
			t.wavDataOff = int64(pos + 8)
			t.wavDone = true
			t.buf = nil
			return
		}
		next := int64(pos) + 8 + size
		if next < int64(pos) {
			t.fail()
			return
		}
		if next%2 == 1 {
			next++
		}
		if next > int64(len(b)) {
			return
		}
		pos = int(next)
	}
}

func syncsafeInt(b []byte) int64 {
	return int64(b[0]&0x7F)<<21 | int64(b[1]&0x7F)<<14 | int64(b[2]&0x7F)<<7 | int64(b[3]&0x7F)
}

func (t *Tracker) feedMP3() {
	if t.invalid || t.mp3Done {
		t.buf = nil
		return
	}
	b := t.buf
	if len(b) == 0 {
		return
	}
	for {
		if t.mp3State == 0 {
			if b[0] == 'I' {
				if len(b) < 3 {
					t.buf = b
					return
				}
				if string(b[:3]) != "ID3" {
					t.fail()
					return
				}
				if len(b) < 10 {
					t.buf = b
					return
				}
				// 校验 ID3v2 头字段，跳过 10 字节头 + syncsafe 载荷长度（含 footer）。
				if b[3] == 0xFF || b[4] == 0xFF {
					t.fail()
					return
				}
				// 10 字节头在下方单独移除，这里只需跳过载荷（footer 占 10 字节）。
				skip := syncsafeInt(b[6:10])
				if b[5]&0x10 != 0 {
					skip += 10
				}
				t.mp3SkipRemaining = skip
				b = b[10:]
				t.buf = b
				t.mp3State = 1
				continue
			}
			if b[0] != 0xFF {
				t.fail()
				return
			}
			if len(b) < 2 {
				t.buf = b
				return
			}
			if b[1]&0xE0 != 0xE0 {
				t.fail()
				return
			}
			t.mp3State = 2
		}
		if t.mp3State == 1 {
			if t.mp3SkipRemaining > 0 {
				if int64(len(b)) <= t.mp3SkipRemaining {
					t.mp3SkipRemaining -= int64(len(b))
					t.buf = nil
					return
				}
				b = b[t.mp3SkipRemaining:]
				t.mp3SkipRemaining = 0
				t.buf = b
			}
			t.mp3State = 2
		}
		// mp3State == 2：解析音频帧。
		if len(b) == 0 {
			t.buf = nil
			return
		}
		// 帧边界处识别合法尾部元数据标签（ID3v1 / APEv2），干净停止解析并保留已累计时长。
		if tag, pending := mp3TrailingTag(b); tag {
			t.mp3Done = true
			t.buf = nil
			return
		} else if pending {
			t.buf = b
			return
		}
		if b[0] != 0xFF {
			t.fail()
			return
		}
		if len(b) < 4 {
			t.buf = b
			return
		}
		frameLen, samples, sampleRate, ok := parseMP3Header(b[:4])
		if !ok {
			t.fail()
			return
		}
		if len(b) < frameLen {
			t.buf = b
			return
		}
		t.seconds += float64(samples) / float64(sampleRate)
		b = b[frameLen:]
		t.buf = b
	}
}

// mp3TrailingTag 在帧边界判定尾部元数据标签：tag=true 表示识别到 ID3v1（"TAG"）或
// APEv2（"APETAGEX"）标签；pending=true 表示已收到的字节仍可能是标签前缀，需要等待更多数据；
// 两者皆 false 表示不是标签，由调用方按音频帧头继续校验。
func mp3TrailingTag(b []byte) (tag, pending bool) {
	switch b[0] {
	case 'T':
		if len(b) < len("TAG") {
			return false, prefixMatch(b, "TAG")
		}
		return string(b[:len("TAG")]) == "TAG", false
	case 'A':
		if len(b) < len("APETAGEX") {
			return false, prefixMatch(b, "APETAGEX")
		}
		return string(b[:len("APETAGEX")]) == "APETAGEX", false
	}
	return false, false
}

// parseMP3Header 解析 4 字节 MPEG 音频帧头，返回整帧字节数、每帧采样数、采样率与合法性。
func parseMP3Header(h []byte) (frameLen, samples, sampleRate int, ok bool) {
	if len(h) < 4 || h[0] != 0xFF || h[1]&0xE0 != 0xE0 {
		return 0, 0, 0, false
	}
	versionBits := int((h[1] >> 3) & 0x03)
	layerBits := int((h[1] >> 1) & 0x03)
	if versionBits == 1 || layerBits == 0 {
		return 0, 0, 0, false
	}
	bitrateIndex := int((h[2] >> 4) & 0x0F)
	sampleRateIndex := int((h[2] >> 2) & 0x03)
	if bitrateIndex == 0 || bitrateIndex == 15 || sampleRateIndex == 3 {
		return 0, 0, 0, false
	}
	padding := int((h[2] >> 1) & 0x01)

	switch versionBits {
	case 3: // MPEG-1
		sampleRate = [...]int{44100, 48000, 32000}[sampleRateIndex]
	case 2: // MPEG-2
		sampleRate = [...]int{22050, 24000, 16000}[sampleRateIndex]
	default: // MPEG-2.5
		sampleRate = [...]int{11025, 12000, 8000}[sampleRateIndex]
	}

	// bitrate 单位 kbps，返回 1..14 索引对应的码率。
	kbps := mp3Bitrate(versionBits, layerBits, bitrateIndex)
	if kbps <= 0 {
		return 0, 0, 0, false
	}

	switch layerBits {
	case 3: // Layer I
		frameLen = (12*kbps*1000/sampleRate + padding) * 4
		samples = 384
	case 2: // Layer II
		frameLen = 144*kbps*1000/sampleRate + padding
		samples = 1152
	default: // Layer III
		if versionBits == 3 {
			frameLen = 144*kbps*1000/sampleRate + padding
			samples = 1152
		} else {
			frameLen = 72*kbps*1000/sampleRate + padding
			samples = 576
		}
	}
	if frameLen < 4 {
		return 0, 0, 0, false
	}
	return frameLen, samples, sampleRate, true
}

func mp3Bitrate(versionBits, layerBits, index int) int {
	if index < 1 || index > 14 {
		return 0
	}
	if versionBits == 3 {
		switch layerBits {
		case 3: // Layer I
			table := [...]int{32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448}
			return table[index-1]
		case 2: // Layer II
			table := [...]int{32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384}
			return table[index-1]
		default: // Layer III
			table := [...]int{32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}
			return table[index-1]
		}
	}
	if layerBits == 3 { // MPEG-2/2.5 Layer I
		table := [...]int{32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256}
		return table[index-1]
	}
	// MPEG-2/2.5 Layer II/III
	table := [...]int{8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}
	return table[index-1]
}

func (t *Tracker) feedFLAC() {
	if t.invalid || t.flacDone {
		t.buf = nil
		return
	}
	b := t.buf
	if len(b) < 4 {
		if !prefixMatch(b, "fLaC") {
			t.fail()
		}
		return
	}
	if string(b[:4]) != "fLaC" {
		t.fail()
		return
	}
	if len(b) < 5 {
		return
	}
	// 首个元数据块必须是 STREAMINFO（type=0），长度固定 34 字节。
	if b[4]&0x7F != 0 {
		t.fail()
		return
	}
	if len(b) < 8 {
		return
	}
	blockLen := int(b[5])<<16 | int(b[6])<<8 | int(b[7])
	if blockLen != 34 {
		t.fail()
		return
	}
	if len(b) < 42 {
		return
	}
	info := b[8:42]
	v := binary.BigEndian.Uint64(info[10:18])
	sampleRate := (v >> 44) & 0xFFFFF
	totalSamples := v & 0xFFFFFFFFF
	if sampleRate == 0 || totalSamples == 0 {
		t.fail()
		return
	}
	t.flacSampleRate = sampleRate
	t.flacTotalSamples = totalSamples
	t.flacDone = true
	t.buf = nil
}

func (t *Tracker) feedOpus() {
	if t.invalid {
		return
	}
	b := t.buf
	for {
		if len(b) == 0 {
			t.buf = nil
			return
		}
		if len(b) < 4 {
			if !prefixMatch(b, "OggS") {
				t.fail()
				return
			}
			t.buf = b
			return
		}
		if string(b[:4]) != "OggS" {
			t.fail()
			return
		}
		if len(b) < 27 {
			t.buf = b
			return
		}
		if b[4] != 0 {
			t.fail()
			return
		}
		pageSegments := int(b[26])
		headerSize := 27 + pageSegments
		if len(b) < headerSize {
			t.buf = b
			return
		}
		bodySize := 0
		for i := 0; i < pageSegments; i++ {
			bodySize += int(b[27+i])
		}
		pageSize := headerSize + bodySize
		if len(b) < pageSize {
			t.buf = b
			return
		}
		granule := int64(binary.LittleEndian.Uint64(b[6:14]))
		if granule >= 0 {
			t.oggGranule = granule
			t.oggHasGranule = true
		}
		b = b[pageSize:]
		t.buf = b
	}
}

// aacSampleRates 是 ADTS sampling_frequency_index 0..12 对应的采样率，其余索引视为非法。
var aacSampleRates = [...]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

func (t *Tracker) feedAAC() {
	if t.invalid {
		return
	}
	b := t.buf
	for {
		if len(b) == 0 {
			t.buf = nil
			return
		}
		if len(b) < 7 {
			t.buf = b
			return
		}
		// 校验 12 位同步字与 layer=0。
		if b[0] != 0xFF || b[1]&0xF6 != 0xF0 {
			t.fail()
			return
		}
		srIndex := int((b[2] >> 2) & 0x0F)
		if srIndex >= len(aacSampleRates) {
			t.fail()
			return
		}
		sampleRate := aacSampleRates[srIndex]
		headerLen := 7
		if b[1]&0x01 == 0 {
			headerLen = 9 // 带 16 位 CRC
		}
		frameLen := int(b[3]&0x03)<<11 | int(b[4])<<3 | int(b[5]>>5)
		if frameLen < headerLen {
			t.fail()
			return
		}
		if len(b) < frameLen {
			t.buf = b
			return
		}
		rawBlocks := int(b[6] & 0x03)
		t.seconds += float64(1024*(rawBlocks+1)) / float64(sampleRate)
		t.aacFrames++
		b = b[frameLen:]
		t.buf = b
	}
}
