// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package opus

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestPacketSamples(t *testing.T) {
	for _, c := range []struct {
		name   string
		packet []byte
		want   int
		ok     bool
	}{
		{"CELT FB 20 ms, one frame", []byte{31 << 3, 0xAA}, 960, true},
		{"CELT FB 2.5 ms, two frames", []byte{28<<3 | 1, 0xAA}, 240, true},
		{"SILK NB 60 ms, two frames", []byte{3<<3 | 2, 0xAA}, 5760, true},
		{"hybrid FB 10 ms, code 3 with 6 frames", []byte{14<<3 | 3, 6}, 2880, true},
		{"code 3 with 0 frames", []byte{31<<3 | 3, 0}, 0, false},
		{"code 3 over 120 ms", []byte{31<<3 | 3, 7}, 0, false},
		{"code 3 without a count", []byte{31<<3 | 3}, 0, false},
		{"empty", nil, 0, false},
	} {
		got, ok := PacketSamples(c.packet)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: PacketSamples = %d, %v, want %d, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

// head returns an identification header with channels, family and, for
// a family other than 0, streams, coupled and mapping.
func head(channels, family byte, preSkip uint16, table ...byte) []byte {
	p := append([]byte("OpusHead"), 1, channels)
	p = binary.LittleEndian.AppendUint16(p, preSkip)
	p = binary.LittleEndian.AppendUint32(p, 44100)
	p = binary.LittleEndian.AppendUint16(p, 0xFF00) // -1 dB.
	p = append(p, family)
	return append(p, table...)
}

func TestParseHead(t *testing.T) {
	h, err := ParseHead(head(2, 0, 312))
	if err != nil {
		t.Fatal(err)
	}
	if h.Channels != 2 || h.PreSkip != 312 || h.InputRate != 44100 || h.Gain != -256 || h.Family != 0 || h.Streams != 1 || h.Coupled != 1 || h.Mapping != nil {
		t.Errorf("stereo header parsed as %+v", h)
	}
	h, err = ParseHead(head(6, 1, 3840, 4, 2, 0, 4, 1, 2, 3, 5))
	if err != nil {
		t.Fatal(err)
	}
	if h.Streams != 4 || h.Coupled != 2 || !bytes.Equal(h.Mapping, []byte{0, 4, 1, 2, 3, 5}) {
		t.Errorf("5.1 header parsed as %+v", h)
	}
	for name, p := range map[string][]byte{
		"not a header":          []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"),
		"incompatible version":  append(head(2, 0, 0)[:8:8], append([]byte{0x10}, head(2, 0, 0)[9:]...)...),
		"no channels":           head(0, 0, 0),
		"three channels in 0":   head(3, 0, 0),
		"truncated table":       head(6, 1, 0, 4, 2, 0, 4),
		"more coupled than all": head(2, 1, 0, 1, 2, 0, 1),
		"short":                 []byte("OpusHead"),
	} {
		if _, err := ParseHead(p); err == nil {
			t.Errorf("%s: ParseHead accepted %x", name, p)
		}
	}
}

func FuzzPacketSamples(f *testing.F) {
	f.Add([]byte{31 << 3})
	f.Add([]byte{14<<3 | 3, 6})
	f.Fuzz(func(t *testing.T, p []byte) {
		n, ok := PacketSamples(p)
		if ok && (n <= 0 || n > maxPacketSamples) {
			t.Errorf("PacketSamples(%x) = %d", p, n)
		}
	})
}

func FuzzParseHead(f *testing.F) {
	f.Add(head(2, 0, 312))
	f.Add(head(6, 1, 3840, 4, 2, 0, 4, 1, 2, 3, 5))
	f.Fuzz(func(t *testing.T, p []byte) {
		h, err := ParseHead(p)
		if err == nil && (h.Channels == 0 || h.Streams == 0 || (h.Family != 0 && len(h.Mapping) != h.Channels)) {
			t.Errorf("ParseHead(%x) = %+v", p, h)
		}
	})
}
