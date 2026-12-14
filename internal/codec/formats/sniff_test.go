// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package formats

import (
	"bytes"
	"testing"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/mp3"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
)

// adtsFrame returns an ADTS frame without CRC, AAC LC at 44.1 kHz in
// stereo, of n bytes.
func adtsFrame(n int) []byte {
	f := make([]byte, n)
	f[0], f[1] = 0xFF, 0xF1
	f[2] = 1<<6 | 4<<2 // AAC LC, 44.1 kHz.
	f[3] = 2<<6 | byte(n>>11&3)
	f[4] = byte(n >> 3) //nolint:gosec // Test frames are below 8 KiB, the 13-bit length field.
	f[5] = byte(n&7)<<5 | 0x1F
	f[6] = 0xFC
	return f
}

// id3 returns an ID3v2.4 tag with size bytes of content.
func id3(size int) []byte {
	return append([]byte{'I', 'D', '3', 4, 0, 0, byte(size >> 21 & 0x7F), byte(size >> 14 & 0x7F), byte(size >> 7 & 0x7F), byte(size & 0x7F)}, make([]byte, size)...)
}

func repeat(f []byte, n int) []byte { return bytes.Repeat(f, n) }

func TestSniff(t *testing.T) {
	mpeg := repeat(mp3test.Frame(0x11), 3)
	aac := repeat(adtsFrame(200), 3)
	tests := []struct {
		name string
		in   []byte
		want string
	}{
		{"ogg", []byte("OggS\x00\x02rest"), SniffedOgg},
		{"native flac", []byte("fLaC\x00\x00\x00\x22"), SniffedFLAC},
		{"mp3", mpeg, SniffedMP3},
		{"mp3 whose last frame is cut", mpeg[:2*mp3test.FrameSize+4], SniffedMP3},
		{"mp3 after an ID3v2 tag", append(id3(300), mpeg...), SniffedMP3},
		{"mp3 joined mid-frame", append([]byte{1, 2, 3, 0xFF, 0x00, 9}, mpeg...), SniffedMP3},
		{"aac", aac, SniffedAAC},
		{"aac after an ID3v2 tag", append(id3(20), aac...), SniffedAAC},
		{"aac joined mid-frame", append(bytes.Repeat([]byte{0x42}, 50), aac...), SniffedAAC},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, st := Sniff(tt.in)
			if st != codec.Valid || got != tt.want {
				t.Errorf("Sniff = %q, %v; want %q, Valid", got, st, tt.want)
			}
		})
	}
}

func TestSniffNeedsMore(t *testing.T) {
	// A changed sample rate breaks the run: the second frame does not
	// continue the first.
	other := mp3test.Frame(0x11)
	other[2] = 0x94 // 48 kHz instead of 44.1.
	tests := []struct {
		name string
		in   []byte
	}{
		{"nothing", nil},
		{"part of a magic", []byte("Ogg")},
		{"two mp3 frames", repeat(mp3test.Frame(0x11), 2)},
		{"two aac frames and part of a header", append(repeat(adtsFrame(200), 2), 0xFF)},
		{"frames with different parameters", append(append(mp3test.Frame(0x11), other...), mp3test.Frame(0x11)...)},
		{"an ID3v2 tag not yet whole", id3(1000)[:500]},
		{"noise", bytes.Repeat([]byte{0x00, 0x7F, 0x13}, 2000)},
		{"html", []byte("<!DOCTYPE html><html><body>hello</body></html>")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, st := Sniff(tt.in); st != codec.Short {
				t.Errorf("Sniff = %q, %v; want Short", got, st)
			}
		})
	}
}

// TestSniffManyTags checks that a long run of empty ID3v2 tags is sniffed
// in time that grows with its length, not with its square, and that the
// frames after it are still recognized.
func TestSniffManyTags(t *testing.T) {
	tags := repeat(id3(0), 6000)
	parsed := 0
	count := func(b []byte) (codec.Header, codec.Status) {
		parsed++
		return mp3.Parse(b)
	}
	for start := range tags {
		if confirmed(tags[start:], count) {
			t.Fatal("tags alone were taken for audio")
		}
	}
	if limit := len(tags) * (maxDropped + 1); parsed > limit {
		t.Errorf("parsed %d headers in %d bytes, want at most %d", parsed, len(tags), limit)
	}
	if got, st := Sniff(append(tags, repeat(mp3test.Frame(0x11), 3)...)); got != SniffedMP3 || st != codec.Valid {
		t.Errorf("Sniff = %q, %v after many tags; want %q", got, st, SniffedMP3)
	}
}

// FuzzSniff checks that Sniff never panics, recognizes only the types it
// names, and that a recognized stream stays recognized as more of it
// arrives.
func FuzzSniff(f *testing.F) {
	f.Add([]byte("OggS"), []byte{})
	f.Add([]byte("fLaC"), []byte{0})
	f.Add(repeat(mp3test.Frame(0x11), 2), mp3test.Frame(0x22))
	f.Add(repeat(adtsFrame(64), 2), adtsFrame(64))
	f.Add(id3(30), repeat(adtsFrame(9), 3))
	f.Add(repeat(id3(0), 20), repeat(adtsFrame(9), 3))
	f.Add([]byte{0xFF, 0xF1, 0x50, 0x80}, []byte{0xFF, 0xFB})
	f.Fuzz(func(t *testing.T, b, more []byte) {
		got, st := Sniff(b)
		switch st {
		case codec.Short:
			if got != "" {
				t.Fatalf("Sniff returned %q with Short", got)
			}
			return
		case codec.Valid:
		default:
			t.Fatalf("Sniff returned status %v", st)
		}
		switch got {
		case SniffedOgg, SniffedFLAC, SniffedMP3, SniffedAAC:
		default:
			t.Fatalf("Sniff returned unknown type %q", got)
		}
		if _, ok := ByContentType(got); !ok {
			t.Fatalf("Sniff returned %q, which has no framer", got)
		}
		if _, st := Sniff(append(b[:len(b):len(b)], more...)); st != codec.Valid {
			t.Fatalf("Sniff no longer recognizes the stream once %d more bytes arrive", len(more))
		}
	})
}
