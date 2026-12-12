// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mp3

import (
	"bytes"
	"testing"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/codectest"
)

// header builds a frame header from its fields.
func header(version, layer, bitrateIndex, rateIndex, padding, mode byte) []byte {
	return []byte{
		0xFF,
		0xE0 | version<<3 | layer<<1 | 1,
		bitrateIndex<<4 | rateIndex<<2 | padding<<1,
		mode << 6,
	}
}

// frameOf returns a whole frame for the header h, filled with zeros.
func frameOf(t testing.TB, h []byte) []byte {
	t.Helper()
	parsed, st := Parse(h)
	if st != codec.Valid {
		t.Fatalf("Parse(%x) = %v", h, st)
	}
	f := make([]byte, parsed.Length)
	copy(f, h)
	return f
}

func TestParse(t *testing.T) {
	tests := []struct {
		name                         string
		in                           []byte
		length, samples, rate, chans int
	}{
		// 144 * 128000 / 44100 = 417.96.
		{"MPEG-1 layer III 128k 44.1k", header(version1, layer3, 9, 0, 0, 0), 417, 1152, 44100, 2},
		{"with padding", header(version1, layer3, 9, 0, 1, 0), 418, 1152, 44100, 2},
		{"MPEG-1 layer III 320k 48k mono", header(version1, layer3, 14, 1, 0, 3), 960, 1152, 48000, 1},
		// 72 * 64000 / 22050 = 208.98.
		{"MPEG-2 layer III 64k 22.05k", header(version2, layer3, 8, 0, 0, 1), 208, 576, 22050, 2},
		// 72 * 8000 / 8000 = 72.
		{"MPEG-2.5 layer III 8k 8k", header(version25, layer3, 1, 2, 0, 3), 72, 576, 8000, 1},
		// 144 * 384000 / 32000 = 1728, the largest frame.
		{"MPEG-1 layer II 384k 32k", header(version1, layer2, 14, 2, 0, 0), 1728, 1152, 32000, 2},
		// (12 * 448000 / 32000) * 4 = 672.
		{"MPEG-1 layer I 448k 32k", header(version1, layer1, 14, 2, 0, 0), 672, 384, 32000, 2},
		{"MPEG-1 layer I padded", header(version1, layer1, 14, 2, 1, 0), 676, 384, 32000, 2},
	}
	for _, tt := range tests {
		h, st := Parse(tt.in)
		if st != codec.Valid || h.Length != tt.length || h.Samples != tt.samples || h.SampleRate != tt.rate || h.Channels != tt.chans {
			t.Errorf("%s: Parse = %+v, %v; want length %d, %d samples, %d Hz, %d channels",
				tt.name, h, st, tt.length, tt.samples, tt.rate, tt.chans)
		}
	}
}

func TestParseRejects(t *testing.T) {
	tests := []struct {
		name string
		in   []byte
		want codec.Status
	}{
		{"reserved version", header(1, layer3, 9, 0, 0, 0), codec.Invalid},
		{"reserved layer", header(version1, 0, 9, 0, 0, 0), codec.Invalid},
		{"free format", header(version1, layer3, 0, 0, 0, 0), codec.Invalid},
		{"bad bitrate", header(version1, layer3, 15, 0, 0, 0), codec.Invalid},
		{"reserved sample rate", header(version1, layer3, 9, 3, 0, 0), codec.Invalid},
		{"reserved emphasis", append(header(version1, layer3, 9, 0, 0, 0)[:3], 0x02), codec.Invalid},
		{"no sync", []byte{0xFF, 0x00, 0x90, 0x00}, codec.Invalid},
		{"empty", nil, codec.Short},
		{"partial sync", []byte{0xFF}, codec.Short},
		{"partial header", []byte{0xFF, 0xFB, 0x90}, codec.Short},
		{"partial non-header", []byte{0xFF, 0x10}, codec.Invalid},
		{"other byte", []byte{0x12}, codec.Invalid},
	}
	for _, tt := range tests {
		if _, st := Parse(tt.in); st != tt.want {
			t.Errorf("%s: Parse(%x) = %v, want %v", tt.name, tt.in, st, tt.want)
		}
	}
}

func TestKeyIgnoresPerFrameFields(t *testing.T) {
	a, _ := Parse(header(version1, layer3, 9, 0, 0, 0))
	b, _ := Parse(header(version1, layer3, 13, 0, 1, 1)) // Other bitrate, padding, joint stereo.
	c, _ := Parse(header(version1, layer3, 9, 1, 0, 0))  // Other sample rate.
	d, _ := Parse(header(version1, layer3, 9, 0, 0, 3))  // Mono.
	if a.Key != b.Key {
		t.Error("the key changes with bitrate, padding or stereo mode, which vary per frame")
	}
	if a.Key == c.Key || a.Key == d.Key {
		t.Error("the key does not change with the sample rate or channel count")
	}
}

func TestSplitStream(t *testing.T) {
	var stream []byte
	stream = append(stream, "ID3\x04\x00\x00\x00\x00\x00\x03abc"...)
	for i := range 10 {
		stream = append(stream, frameOf(t, header(version1, layer3, byte(9+i%3), 0, byte(i%2), 1))...)
	}
	// The last frame waits for a header after it, which an eleventh
	// frame gives.
	whole := len(stream) - 13
	stream = append(stream, frameOf(t, header(version1, layer3, 9, 0, 0, 1))...)
	s := codec.NewSplitter(Parse)
	skip, n := s.Split(stream)
	if skip != 13 || n != whole {
		t.Errorf("Split = %d, %d; want the tag skipped and the %d bytes of the ten frames", skip, n, whole)
	}
}

func FuzzParse(f *testing.F) {
	var stream []byte
	for i := range 4 {
		stream = append(stream, frameOf(f, header(version1, layer3, 9, 0, byte(i%2), 0))...)
	}
	f.Add(stream, uint8(200))
	f.Add(append([]byte("ID3\x03\x00\x00\x00\x00\x00\x01x"), stream...), uint8(7))
	f.Add(append(bytes.Repeat([]byte{0xFF, 0xFB}, 50), stream...), uint8(0))
	f.Add(frameOf(f, header(version25, layer3, 1, 2, 0, 3)), uint8(1))
	f.Fuzz(func(t *testing.T, stream []byte, step uint8) {
		codectest.CheckSplit(t, Parse, stream, int(step)+1)
	})
}

func TestDescribeKey(t *testing.T) {
	tests := []struct {
		header []byte
		want   string
	}{
		// MPEG-1 Layer III, 128 kbit/s, 44.1 kHz, joint stereo.
		{[]byte{0xFF, 0xFB, 0x90, 0x40}, "codec=mpeg mpeg_version=1 layer=3 sample_rate=44100 channels=2"},
		// MPEG-2 Layer III, 64 kbit/s, 24 kHz, mono.
		{[]byte{0xFF, 0xF3, 0x84, 0xC0}, "codec=mpeg mpeg_version=2 layer=3 sample_rate=24000 channels=1"},
		// MPEG-2.5 Layer III, 8 kbit/s, 8 kHz, stereo.
		{[]byte{0xFF, 0xE3, 0x18, 0x00}, "codec=mpeg mpeg_version=2.5 layer=3 sample_rate=8000 channels=2"},
		// MPEG-1 Layer II, 192 kbit/s, 48 kHz, stereo.
		{[]byte{0xFF, 0xFD, 0xA4, 0x00}, "codec=mpeg mpeg_version=1 layer=2 sample_rate=48000 channels=2"},
	}
	for _, tt := range tests {
		h, st := Parse(tt.header)
		if st != codec.Valid {
			t.Fatalf("Parse(% x) = %v", tt.header, st)
		}
		if got := DescribeKey(h.Key); got != tt.want {
			t.Errorf("DescribeKey for % x = %q, want %q", tt.header, got, tt.want)
		}
	}
}

// withCRC returns a copy of frame with its protection bit cleared, so
// that a CRC follows the header.
func withCRC(frame []byte) []byte {
	f := bytes.Clone(frame)
	f[1] &^= 1
	return f
}

// setBit returns a copy of frame with the bit at offset bit, counted
// from the frame's first bit, set.
func setBit(frame []byte, bit int) []byte {
	f := bytes.Clone(frame)
	f[bit/8] |= 0x80 >> (bit % 8)
	return f
}

func TestSilent(t *testing.T) {
	stereo1 := frameOf(t, header(version1, layer3, 9, 0, 0, 0))
	mono1 := frameOf(t, header(version1, layer3, 9, 0, 0, 3))
	stereo2 := frameOf(t, header(version2, layer3, 8, 0, 0, 1))
	mono25 := frameOf(t, header(version25, layer3, 4, 2, 0, 3))
	// Where each granule and channel's part2_3_length starts, in bits
	// after the header (and CRC): main_data_begin, private bits, scfsi,
	// then 59 bits a block in MPEG-1; 63 bits a block in MPEG-2 and 2.5.
	const head = 32
	tests := []struct {
		name  string
		frame []byte
		want  bool
	}{
		{"MPEG-1 stereo, all granules empty", stereo1, true},
		{"MPEG-1 mono, all granules empty", mono1, true},
		{"MPEG-2 joint stereo, all granules empty", stereo2, true},
		{"MPEG-2.5 mono, all granules empty", mono25, true},
		{"MPEG-1 stereo with a CRC, all granules empty", withCRC(stereo1), true},
		{"MPEG-1 stereo, first granule of the left channel coded", setBit(stereo1, head+20), false},
		{"MPEG-1 stereo, second granule of the right channel coded", setBit(stereo1, head+20+3*59), false},
		{"MPEG-1 stereo, lowest bit of the last part2_3_length", setBit(stereo1, head+20+3*59+11), false},
		{"MPEG-1 stereo, big_values set but no bits coded", setBit(stereo1, head+20+12), true},
		{"MPEG-1 mono, second granule coded", setBit(mono1, head+18+59), false},
		{"MPEG-2 stereo, right channel coded", setBit(stereo2, head+10+63), false},
		{"MPEG-2.5 mono, the channel coded", setBit(mono25, head+9), false},
		{"MPEG-1 stereo with a CRC, right channel coded after it", setBit(withCRC(stereo1), head+16+20+59), false},
		{"layer II frame of zeros", frameOf(t, header(version1, layer2, 9, 0, 0, 0)), false},
		{"layer I frame of zeros", frameOf(t, header(version1, layer1, 9, 0, 0, 0)), false},
		{"frame cut short", stereo1[:len(stereo1)-1], false},
		{"side information cut short", stereo1[:20], false},
		{"not a frame", make([]byte, 417), false},
		{"empty", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Silent(tt.frame); got != tt.want {
				t.Errorf("Silent = %v, want %v", got, tt.want)
			}
		})
	}
}

func FuzzSilent(f *testing.F) {
	f.Add(frameOf(f, header(version1, layer3, 9, 0, 0, 0)))
	f.Add(withCRC(frameOf(f, header(version2, layer3, 8, 0, 0, 3))))
	f.Add(frameOf(f, header(version1, layer2, 9, 0, 0, 0)))
	f.Fuzz(func(t *testing.T, frame []byte) {
		silent := Silent(frame)
		if silent {
			if h, st := Parse(frame); st != codec.Valid || h.Length > len(frame) {
				t.Errorf("Silent reported silence for %x, which is not a whole frame", frame)
			}
		}
	})
}

func TestStandalone(t *testing.T) {
	// fill returns the frame for h with b as the first two bytes of its
	// side information, after a CRC if it has one.
	fill := func(h []byte, crc bool, b0, b1 byte) []byte {
		f := frameOf(t, h)
		at := 4
		if crc {
			f[1] &^= 1
			f[4], f[5] = 0xFF, 0xFF
			at = 6
		}
		f[at], f[at+1] = b0, b1
		return f
	}
	v1, v2 := header(version1, layer3, 9, 0, 0, 0), header(version2, layer3, 8, 0, 0, 1)
	for _, tt := range []struct {
		name string
		in   []byte
		want bool
	}{
		{"MPEG-1 that starts in itself", fill(v1, false, 0, 0x7F), true},
		{"MPEG-1 whose ninth bit is set", fill(v1, false, 0, 0x80), false},
		{"MPEG-1 that starts earlier", fill(v1, false, 1, 0), false},
		{"MPEG-1 with a CRC", fill(v1, true, 0, 0), true},
		{"MPEG-1 with a CRC that starts earlier", fill(v1, true, 1, 0), false},
		{"MPEG-2, whose field has 8 bits", fill(v2, false, 0, 0x80), true},
		{"MPEG-2 that starts earlier", fill(v2, false, 1, 0), false},
		{"layer II", frameOf(t, header(version1, layer2, 14, 2, 0, 0)), false},
		{"a cut frame", fill(v1, false, 0, 0)[:100], false},
		{"nothing", nil, false},
	} {
		if got := Standalone(tt.in); got != tt.want {
			t.Errorf("%s: Standalone = %v", tt.name, got)
		}
	}
}
