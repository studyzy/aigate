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

package audiodur_test

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/tencentcloud/aigate/internal/audiodur"
)

const durationTolerance = 1e-9

func writeAll(t *testing.T, tr *audiodur.Tracker, p []byte) {
	t.Helper()
	n, err := tr.Write(p)
	if err != nil {
		t.Fatalf("Write 返回错误: %v", err)
	}
	if n != len(p) {
		t.Fatalf("Write 返回 n=%d，期望 %d", n, len(p))
	}
}

func assertDuration(t *testing.T, tr *audiodur.Tracker, want float64) {
	t.Helper()
	got, ok := tr.Seconds()
	if !ok {
		t.Fatalf("Seconds()=(%v, false)，期望 true", got)
	}
	if math.Abs(got-want) > durationTolerance {
		t.Fatalf("Seconds()=%v，期望 %v", got, want)
	}
}

func assertUnknown(t *testing.T, tr *audiodur.Tracker) {
	t.Helper()
	got, ok := tr.Seconds()
	if ok {
		t.Fatalf("Seconds()=(%v, true)，期望 ok=false", got)
	}
}

func writeByteByByte(t *testing.T, tr *audiodur.Tracker, p []byte) {
	t.Helper()
	for i := range p {
		writeAll(t, tr, p[i:i+1])
	}
}

// buildWAV 构造标准 44 字节头的 PCM WAV：单声道、8000Hz 采样率、16 位采样。
func buildWAV(byteRate uint32, data []byte) []byte {
	out := make([]byte, 0, 44+len(data))
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(36+len(data)))
	out = append(out, "WAVE"...)
	out = append(out, "fmt "...)
	out = binary.LittleEndian.AppendUint32(out, 16)
	out = binary.LittleEndian.AppendUint16(out, 1) // PCM
	out = binary.LittleEndian.AppendUint16(out, 1) // 单声道
	out = binary.LittleEndian.AppendUint32(out, 8000)
	out = binary.LittleEndian.AppendUint32(out, byteRate)
	out = binary.LittleEndian.AppendUint16(out, 2) // blockAlign
	out = binary.LittleEndian.AppendUint16(out, 16)
	out = append(out, "data"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	out = append(out, data...)
	return out
}

// buildMP3Frame 构造 MPEG-1 Layer III、44.1kHz、128kbps 的一帧，帧长 417 字节（含 4 字节头）。
func buildMP3Frame() []byte {
	frame := make([]byte, 417)
	copy(frame, []byte{0xFF, 0xFB, 0x90, 0x00})
	return frame
}

func buildMP3Frames(n int) []byte {
	frame := buildMP3Frame()
	out := make([]byte, 0, n*len(frame))
	for i := 0; i < n; i++ {
		out = append(out, frame...)
	}
	return out
}

// buildID3Tag 构造带空载荷的 ID3v2.4 头（10 字节头 + payloadLen 字节填充）。
func buildID3Tag(payloadLen int) []byte {
	out := make([]byte, 0, 10+payloadLen)
	out = append(out, "ID3"...)
	out = append(out, 4, 0, 0) // 版本 2.4、revision 0、flags 0（无 footer）
	out = append(out,
		byte(payloadLen>>21&0x7F),
		byte(payloadLen>>14&0x7F),
		byte(payloadLen>>7&0x7F),
		byte(payloadLen&0x7F),
	)
	out = append(out, make([]byte, payloadLen)...)
	return out
}

// buildID3v1Tag 构造 128 字节 ID3v1 尾标签（以 "TAG" 开头，其余填充 0）。
func buildID3v1Tag() []byte {
	tag := make([]byte, 128)
	copy(tag, "TAG")
	return tag
}

// buildAPEv2Tag 构造带 "APETAGEX" 魔数的 APEv2 标签头（最小 32 字节）。
func buildAPEv2Tag() []byte {
	tag := make([]byte, 32)
	copy(tag, "APETAGEX")
	return tag
}

// buildFLAC 构造 fLaC 魔数 + 34 字节 STREAMINFO 的最小合法 FLAC 头。
func buildFLAC(sampleRate uint32, totalSamples uint64) []byte {
	out := make([]byte, 0, 42)
	out = append(out, "fLaC"...)
	out = append(out, 0x80, 0x00, 0x00, 0x22) // last=1、type=0(STREAMINFO)、length=34
	info := make([]byte, 34)
	binary.BigEndian.PutUint16(info[0:2], 4096)
	binary.BigEndian.PutUint16(info[2:4], 4096)
	packed := (uint64(sampleRate&0xFFFFF) << 44) | (uint64(0) << 41) | (uint64(15) << 36) | (totalSamples & 0xFFFFFFFFF)
	binary.BigEndian.PutUint64(info[10:18], packed)
	out = append(out, info...)
	return out
}

func oggLacing(bodyLen int) []byte {
	if bodyLen == 0 {
		return nil
	}
	var lac []byte
	for bodyLen >= 255 {
		lac = append(lac, 255)
		bodyLen -= 255
	}
	lac = append(lac, byte(bodyLen))
	return lac
}

// buildOggPage 构造一个完整 Ogg 页（27 字节固定头 + segment 表 + 正文）。
func buildOggPage(granule int64, seq uint32, body []byte) []byte {
	lac := oggLacing(len(body))
	page := make([]byte, 27+len(lac)+len(body))
	copy(page[0:4], "OggS")
	page[4] = 0
	page[5] = 0
	binary.LittleEndian.PutUint64(page[6:14], uint64(granule))
	binary.LittleEndian.PutUint32(page[14:18], 0x1234)
	binary.LittleEndian.PutUint32(page[18:22], seq)
	binary.LittleEndian.PutUint32(page[22:26], 0)
	page[26] = byte(len(lac))
	copy(page[27:27+len(lac)], lac)
	copy(page[27+len(lac):], body)
	return page
}

// buildADTSFrame 构造无 CRC 的 ADTS 帧：AAC-LC、单声道，帧长包含 7 字节头。
func buildADTSFrame(sampleRateIndex, payloadLen int) []byte {
	frameLen := 7 + payloadLen
	frame := make([]byte, frameLen)
	frame[0] = 0xFF
	frame[1] = 0xF1 // MPEG-4、layer 0、protection_absent=1
	const aacLCProfile = 1
	const channelConfig = 1
	frame[2] = byte(aacLCProfile<<6) | byte((sampleRateIndex&0x0F)<<2) | byte((channelConfig>>2)&1)
	frame[3] = byte((channelConfig&3)<<6) | byte((frameLen>>11)&0x03)
	frame[4] = byte((frameLen >> 3) & 0xFF)
	frame[5] = byte((frameLen&0x07)<<5) | 0x1F
	frame[6] = 0xFC
	return frame
}

func TestPCM(t *testing.T) {
	tr := audiodur.NewFormat("pcm")
	writeAll(t, tr, make([]byte, 48000))
	assertDuration(t, tr, 1.0)

	split := audiodur.NewFormat("pcm")
	writeAll(t, split, make([]byte, 20000))
	writeAll(t, split, make([]byte, 28000))
	assertDuration(t, split, 1.0)

	empty := audiodur.NewFormat("pcm")
	assertUnknown(t, empty)
}

func TestNewFormatUnknownOrEmpty(t *testing.T) {
	for _, name := range []string{"", "ogg", "unknown", "xyz"} {
		tr := audiodur.NewFormat(name)
		writeAll(t, tr, make([]byte, 48000))
		assertUnknown(t, tr)
	}
}

func TestWAV(t *testing.T) {
	data := make([]byte, 16000)
	raw := buildWAV(16000, data)

	tr := audiodur.NewFormat("wav")
	writeAll(t, tr, raw)
	assertDuration(t, tr, 1.0)

	inc := audiodur.NewFormat("wav")
	writeAll(t, inc, raw[:30])
	writeAll(t, inc, raw[30:200])
	writeAll(t, inc, raw[200:])
	assertDuration(t, inc, 1.0)

	notRIFF := audiodur.NewFormat("wav")
	bad := append([]byte(nil), raw...)
	bad[0] = 'X'
	writeAll(t, notRIFF, bad)
	assertUnknown(t, notRIFF)

	zeroRate := audiodur.NewFormat("wav")
	writeAll(t, zeroRate, buildWAV(0, data))
	assertUnknown(t, zeroRate)

	trunc := audiodur.NewFormat("wav")
	writeAll(t, trunc, raw[:20])
	assertUnknown(t, trunc)

	notWAVE := audiodur.NewFormat("wav")
	badWave := append([]byte(nil), raw...)
	badWave[8] = 'A'
	writeAll(t, notWAVE, badWave)
	assertUnknown(t, notWAVE)
}

func TestMP3(t *testing.T) {
	raw := buildMP3Frames(2)
	want := 2 * 1152.0 / 44100.0

	tr := audiodur.NewFormat("mp3")
	writeAll(t, tr, raw)
	assertDuration(t, tr, want)

	inc := audiodur.NewFormat("mp3")
	writeAll(t, inc, raw[:100])
	writeAll(t, inc, raw[100:])
	assertDuration(t, inc, want)

	withID3 := audiodur.NewFormat("mp3")
	writeAll(t, withID3, append(buildID3Tag(32), raw...))
	assertDuration(t, withID3, want)

	garbage := audiodur.NewFormat("mp3")
	writeAll(t, garbage, []byte("this is definitely not an mp3 stream"))
	assertUnknown(t, garbage)

	corrupt := audiodur.NewFormat("mp3")
	bad := append([]byte(nil), raw...)
	bad[2] = 0xF0 // 保留的 bitrate 索引
	writeAll(t, corrupt, bad)
	assertUnknown(t, corrupt)

	// 带 1 字节填充的帧（bit2=1）：帧长 418 字节
	padded := audiodur.NewFormat("mp3")
	frame := make([]byte, 418)
	copy(frame, []byte{0xFF, 0xFB, 0x92, 0x00})
	writeAll(t, padded, frame)
	assertDuration(t, padded, 1152.0/44100.0)
}

// TestMP3TrailingMetadata 钉住帧边界处的合法尾部元数据标签（ID3v1 / APEv2）应干净停止解析，
// 保留已解析帧的时长并支持增量写入与嗅探。
func TestMP3TrailingMetadata(t *testing.T) {
	want := 2 * 1152.0 / 44100.0
	cases := []struct {
		name string
		tail []byte
	}{
		{"id3v1", buildID3v1Tag()},
		{"apev2", buildAPEv2Tag()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := append(buildMP3Frames(2), tc.tail...)
			one := audiodur.NewFormat("mp3")
			writeAll(t, one, data)
			assertDuration(t, one, want)

			byByte := audiodur.NewFormat("mp3")
			writeByteByByte(t, byByte, data)
			assertDuration(t, byByte, want)

			sniff := audiodur.NewSniffer()
			writeAll(t, sniff, data)
			assertDuration(t, sniff, want)
		})
	}
}

// TestMP3NonTagTrailingJunkAndMidFrameCorruption 钉住未识别垃圾字节与中途帧头损坏仍判无效。
func TestMP3NonTagTrailingJunkAndMidFrameCorruption(t *testing.T) {
	junk := append(buildMP3Frames(2), []byte("this is not a recognized tag")...)
	tr := audiodur.NewFormat("mp3")
	writeAll(t, tr, junk)
	assertUnknown(t, tr)

	mid := buildMP3Frames(2)
	mid[417+2] = 0xF0 // 第二帧保留的 bitrate 索引
	corrupt := audiodur.NewFormat("mp3")
	writeAll(t, corrupt, mid)
	assertUnknown(t, corrupt)
}

func TestFLAC(t *testing.T) {
	tr := audiodur.NewFormat("flac")
	writeAll(t, tr, buildFLAC(44100, 44100))
	assertDuration(t, tr, 1.0)

	tr2 := audiodur.NewFormat("flac")
	writeAll(t, tr2, buildFLAC(48000, 96000))
	assertDuration(t, tr2, 2.0)

	zeroRate := audiodur.NewFormat("flac")
	writeAll(t, zeroRate, buildFLAC(0, 44100))
	assertUnknown(t, zeroRate)

	zeroTotal := audiodur.NewFormat("flac")
	writeAll(t, zeroTotal, buildFLAC(44100, 0))
	assertUnknown(t, zeroTotal)

	badMagic := audiodur.NewFormat("flac")
	raw := buildFLAC(44100, 44100)
	raw[0] = 'x'
	writeAll(t, badMagic, raw)
	assertUnknown(t, badMagic)

	badType := audiodur.NewFormat("flac")
	rawType := buildFLAC(44100, 44100)
	rawType[4] = 0x81 // 首块不是 STREAMINFO
	writeAll(t, badType, rawType)
	assertUnknown(t, badType)

	badLength := audiodur.NewFormat("flac")
	rawLen := buildFLAC(44100, 44100)
	rawLen[7] = 0x23 // STREAMINFO 长度异常
	writeAll(t, badLength, rawLen)
	assertUnknown(t, badLength)

	trunc := audiodur.NewFormat("flac")
	writeAll(t, trunc, buildFLAC(44100, 44100)[:30])
	assertUnknown(t, trunc)
}

func TestOpusOgg(t *testing.T) {
	tr := audiodur.NewFormat("opus")
	writeAll(t, tr, buildOggPage(48000, 0, nil))
	assertDuration(t, tr, 1.0)

	multi := audiodur.NewFormat("opus")
	writeAll(t, multi, buildOggPage(-1, 0, make([]byte, 10)))
	writeAll(t, multi, buildOggPage(24000, 1, make([]byte, 300)))
	writeAll(t, multi, buildOggPage(72000, 2, []byte{1, 2, 3}))
	writeAll(t, multi, buildOggPage(-1, 3, nil))
	assertDuration(t, multi, 72000.0/48000.0)

	notOgg := audiodur.NewFormat("opus")
	writeAll(t, notOgg, []byte("not an ogg stream"))
	assertUnknown(t, notOgg)

	onlyMinusOne := audiodur.NewFormat("opus")
	writeAll(t, onlyMinusOne, buildOggPage(-1, 0, nil))
	assertUnknown(t, onlyMinusOne)

	badVersion := audiodur.NewFormat("opus")
	page := buildOggPage(48000, 0, nil)
	page[4] = 1
	writeAll(t, badVersion, page)
	assertUnknown(t, badVersion)

	trunc := audiodur.NewFormat("opus")
	writeAll(t, trunc, buildOggPage(48000, 0, make([]byte, 10))[:20])
	assertUnknown(t, trunc)
}

func TestAAC(t *testing.T) {
	const srIndex = 4 // 44100Hz
	var raw []byte
	raw = append(raw, buildADTSFrame(srIndex, 10)...)
	raw = append(raw, buildADTSFrame(srIndex, 0)...)
	raw = append(raw, buildADTSFrame(srIndex, 23)...)
	want := 3 * 1024.0 / 44100.0

	tr := audiodur.NewFormat("aac")
	writeAll(t, tr, raw)
	assertDuration(t, tr, want)

	inc := audiodur.NewFormat("aac")
	writeAll(t, inc, raw[:9])
	writeAll(t, inc, raw[9:])
	assertDuration(t, inc, want)

	badSync := audiodur.NewFormat("aac")
	writeAll(t, badSync, []byte{0xFF, 0xE1, 0x50, 0x40, 0x00, 0x1F, 0xFC})
	assertUnknown(t, badSync)

	badSampleRate := audiodur.NewFormat("aac")
	writeAll(t, badSampleRate, buildADTSFrame(15, 4))
	assertUnknown(t, badSampleRate)

	badLength := audiodur.NewFormat("aac")
	frame := buildADTSFrame(4, 0)
	frame[4] = 0
	frame[5] = 0x1F // frame_length < 7
	writeAll(t, badLength, frame)
	assertUnknown(t, badLength)

	// 带 CRC 的 ADTS：9 字节头（protection_absent=0），帧长含 CRC
	crcFrame := make([]byte, 20)
	copy(crcFrame, buildADTSFrame(4, 13))
	crcFrame[1] &^= 0x01 // protection_absent=0
	// 重新按 9 字节头写入 frame_length=20
	crcFrame[3] = (crcFrame[3] & 0xFC) | byte((20>>11)&0x03)
	crcFrame[4] = byte((20 >> 3) & 0xFF)
	crcFrame[5] = (crcFrame[5] & 0x1F) | byte((20&0x07)<<5)
	withCRC := audiodur.NewFormat("aac")
	writeAll(t, withCRC, crcFrame)
	assertDuration(t, withCRC, 1024.0/44100.0)

	garbage := audiodur.NewFormat("aac")
	writeAll(t, garbage, []byte("garbage data for aac"))
	assertUnknown(t, garbage)
}

func TestSniffer(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want float64
	}{
		{"wav", buildWAV(16000, make([]byte, 16000)), 1.0},
		{"flac", buildFLAC(44100, 22050), 0.5},
		{"ogg", buildOggPage(48000, 0, make([]byte, 20)), 1.0},
		{"id3-mp3", append(buildID3Tag(16), buildMP3Frames(2)...), 2 * 1152.0 / 44100.0},
		{"mpeg-sync-mp3", buildMP3Frames(1), 1152.0 / 44100.0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			one := audiodur.NewSniffer()
			writeAll(t, one, tc.data)
			assertDuration(t, one, tc.want)

			byByte := audiodur.NewSniffer()
			writeByteByByte(t, byByte, tc.data)
			assertDuration(t, byByte, tc.want)

			oneGot, oneOK := one.Seconds()
			bwGot, bwOK := byByte.Seconds()
			if oneOK != bwOK || oneGot != bwGot {
				t.Fatalf("逐字节写入 (%v,%v) 与一次性写入 (%v,%v) 不一致", bwGot, bwOK, oneGot, oneOK)
			}
		})
	}

	garbage := audiodur.NewSniffer()
	writeAll(t, garbage, []byte("random garbage bytes not audio"))
	assertUnknown(t, garbage)

	garbageByByte := audiodur.NewSniffer()
	writeByteByByte(t, garbageByByte, []byte("random garbage bytes not audio"))
	assertUnknown(t, garbageByByte)
}

func TestSnifferStaysUnknownAfterFailure(t *testing.T) {
	wav := buildWAV(16000, make([]byte, 16000))
	combined := append([]byte("garbage-prefix"), wav...)

	one := audiodur.NewSniffer()
	writeAll(t, one, combined)
	assertUnknown(t, one)

	byByte := audiodur.NewSniffer()
	writeByteByByte(t, byByte, combined)
	assertUnknown(t, byByte)

	// 先判失败，再单独追写完整 WAV，也必须保持未知
	staged := audiodur.NewSniffer()
	writeAll(t, staged, []byte("garbage-prefix"))
	assertUnknown(t, staged)
	writeAll(t, staged, wav)
	assertUnknown(t, staged)
}

func TestIncrementalWriteMatchesOneShot(t *testing.T) {
	var aac []byte
	aac = append(aac, buildADTSFrame(4, 5)...)
	aac = append(aac, buildADTSFrame(4, 16)...)
	fixtures := []struct {
		format string
		data   []byte
		want   float64
	}{
		{"pcm", make([]byte, 48000), 1.0},
		{"wav", buildWAV(16000, make([]byte, 16000)), 1.0},
		{"mp3", append(buildID3Tag(20), buildMP3Frames(2)...), 2 * 1152.0 / 44100.0},
		{"flac", buildFLAC(48000, 48000), 1.0},
		{"opus", buildOggPage(96000, 0, make([]byte, 40)), 2.0},
		{"aac", aac, 2 * 1024.0 / 44100.0},
	}
	for _, tc := range fixtures {
		t.Run(tc.format, func(t *testing.T) {
			one := audiodur.NewFormat(tc.format)
			writeAll(t, one, tc.data)
			assertDuration(t, one, tc.want)
			oneGot, oneOK := one.Seconds()

			byByte := audiodur.NewFormat(tc.format)
			writeByteByByte(t, byByte, tc.data)
			assertDuration(t, byByte, tc.want)
			bwGot, bwOK := byByte.Seconds()

			if oneOK != bwOK || oneGot != bwGot {
				t.Fatalf("逐字节写入 (%v,%v) 与一次性写入 (%v,%v) 不一致", bwGot, bwOK, oneGot, oneOK)
			}
		})
	}
}

func TestTruncatedAndCorruptInputsAreSafe(t *testing.T) {
	fixtures := [][]byte{
		buildWAV(16000, make([]byte, 64)),
		buildMP3Frames(1),
		buildFLAC(44100, 44100),
		buildOggPage(48000, 0, make([]byte, 10)),
		append(buildID3Tag(8), buildMP3Frames(1)...),
		buildADTSFrame(4, 6),
	}
	formats := []string{"pcm", "wav", "mp3", "opus", "flac", "aac"}
	check := func(t *testing.T, label string, got float64, ok bool) {
		t.Helper()
		if ok && (math.IsNaN(got) || math.IsInf(got, 0) || got < 0) {
			t.Fatalf("%s 返回非法时长 %v", label, got)
		}
	}
	for _, fixture := range fixtures {
		for _, format := range formats {
			for cut := 0; cut <= len(fixture); cut++ {
				tr := audiodur.NewFormat(format)
				writeAll(t, tr, fixture[:cut])
				got, ok := tr.Seconds()
				check(t, format, got, ok)

				sniff := audiodur.NewSniffer()
				writeAll(t, sniff, fixture[:cut])
				got, ok = sniff.Seconds()
				check(t, format+"/sniff", got, ok)
			}
		}
	}
	corrupt := [][]byte{
		nil,
		{0x00},
		{0xFF},
		{0xFF, 0xFB},
		{0xFF, 0xF0, 0x00, 0x00},
		[]byte("RIFFxxxxWAVE"),
		[]byte("fLaC"),
		[]byte("OggS"),
		[]byte("ID3"),
	}
	for _, raw := range corrupt {
		for _, format := range append(append([]string{}, formats...), "") {
			tr := audiodur.NewFormat(format)
			writeAll(t, tr, raw)
			got, ok := tr.Seconds()
			check(t, format, got, ok)
		}
		sniff := audiodur.NewSniffer()
		writeAll(t, sniff, raw)
		got, ok := sniff.Seconds()
		check(t, "sniff", got, ok)
	}
}
