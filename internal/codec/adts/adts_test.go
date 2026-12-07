// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package adts

import (
	"bytes"
	"testing"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/codectest"
)

// header builds an MPEG-4 ADTS header without CRC from its fields.
func header(profile, rateIndex, channels byte, length int, blocks byte) []byte {
	return []byte{
		0xFF,
		0xF1, // MPEG-4, layer 0, no CRC.
		profile<<6 | rateIndex<<2 | channels>>2,
		channels<<6 | byte(length>>11&3),
		byte(length >> 3 & 0xFF),
		byte(length&7)<<5 | 0x1F,
		0xFC | (blocks - 1),
	}
}

// frameOf returns a whole frame of n bytes, filled with zeros after the
// header.
func frameOf(rateIndex byte, n int) []byte {
	f := make([]byte, n)
	copy(f, header(1, rateIndex, 2, n, 1))
	return f
}

func TestParse(t *testing.T) {
	tests := []struct {
		name                         string
		in                           []byte
		length, samples, rate, chans int
	}{
		{"AAC-LC 44.1k stereo", header(1, 4, 2, 371, 1), 371, 1024, 44100, 2},
		{"48k mono", header(1, 3, 1, 200, 1), 200, 1024, 48000, 1},
		{"largest frame", header(1, 4, 2, 8191, 1), 8191, 1024, 44100, 2},
		{"four blocks", header(1, 4, 2, 1000, 4), 1000, 4096, 44100, 2},
		{"7.1", header(1, 3, 7, 900, 1), 900, 1024, 48000, 8},
		{"program config element", header(1, 3, 0, 900, 1), 900, 1024, 48000, 0},
		{"7350 Hz", header(1, 12, 1, 64, 1), 64, 1024, 7350, 1},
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
	crc := header(1, 4, 2, 8, 1)
	crc[1] = 0xF0 // Protection present: the header takes 9 bytes.
	tests := []struct {
		name string
		in   []byte
		want codec.Status
	}{
		{"reserved sample rate", header(1, 13, 2, 300, 1), codec.Invalid},
		{"shorter than its header", header(1, 4, 2, 6, 1), codec.Invalid},
		{"shorter than its header with CRC", crc, codec.Invalid},
		{"layer not zero", []byte{0xFF, 0xF3, 0x50, 0x80, 0x2E, 0x7F, 0xFC}, codec.Invalid},
		{"MP3 header", []byte{0xFF, 0xFB, 0x90, 0x00, 0, 0, 0}, codec.Invalid},
		{"empty", nil, codec.Short},
		{"one byte", []byte{0xFF}, codec.Short},
		{"partial header", header(1, 4, 2, 371, 1)[:5], codec.Short},
		{"other byte", []byte{0x12}, codec.Invalid},
	}
	for _, tt := range tests {
		if _, st := Parse(tt.in); st != tt.want {
			t.Errorf("%s: Parse(%x) = %v, want %v", tt.name, tt.in, st, tt.want)
		}
	}
}

func TestKey(t *testing.T) {
	a, _ := Parse(header(1, 4, 2, 371, 1))
	b, _ := Parse(header(1, 4, 2, 372, 2))
	c, _ := Parse(header(1, 3, 2, 371, 1))
	d, _ := Parse(header(1, 4, 1, 371, 1))
	if a.Key != b.Key {
		t.Error("the key changes with the frame length or block count")
	}
	if a.Key == c.Key || a.Key == d.Key {
		t.Error("the key does not change with the sample rate or channel configuration")
	}
}

func FuzzParse(f *testing.F) {
	var stream []byte
	for i := range 4 {
		stream = append(stream, frameOf(4, 300+i)...)
	}
	f.Add(stream, uint8(100))
	f.Add(append([]byte("ID3\x03\x00\x00\x00\x00\x00\x01x"), stream...), uint8(6))
	f.Add(append(bytes.Repeat([]byte{0xFF, 0xF1}, 30), stream...), uint8(0))
	f.Add(header(1, 4, 2, 8191, 1), uint8(255))
	f.Fuzz(func(t *testing.T, stream []byte, step uint8) {
		codectest.CheckSplit(t, Parse, stream, int(step)+1)
	})
}

func TestDescribeKey(t *testing.T) {
	tests := []struct {
		header []byte
		want   string
	}{
		// MPEG-4 AAC LC, 44.1 kHz, 2 channels, a frame of 0x100 bytes.
		{[]byte{0xFF, 0xF1, 0x50, 0x80, 0x20, 0x1F, 0xFC}, "codec=aac mpeg_version=4 profile=LC sample_rate=44100 channel_configuration=2"},
		// MPEG-2 AAC Main, 48 kHz, 1 channel.
		{[]byte{0xFF, 0xF9, 0x0C, 0x40, 0x20, 0x1F, 0xFC}, "codec=aac mpeg_version=2 profile=Main sample_rate=48000 channel_configuration=1"},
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
