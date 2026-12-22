// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mp3

import (
	"bytes"
	"slices"
	"testing"
)

// begins returns frame with main_data_begin set to n.
func begins(frame []byte, n int) []byte {
	out := slices.Clone(frame)
	at := headerLen
	if out[1]&1 == 0 {
		at += 2
	}
	if int(out[1]>>3)&3 == version1 {
		out[at], out[at+1] = byte(n>>1&0xFF), out[at+1]&0x7F|byte(n&1)<<7
	} else {
		out[at] = byte(n & 0xFF)
	}
	return out
}

// busy returns a layer III frame whose data after the header is all
// ones, so that a byte that should have been cleared shows.
func busy(t testing.TB, h []byte, begin int) []byte {
	f := frameOf(t, h)
	for i := headerLen; i < len(f); i++ {
		f[i] = 0xFF
	}
	return begins(f, begin)
}

func TestSeam(t *testing.T) {
	// 128 kbit/s at 44.1 kHz: 417 bytes, 381 of them main data.
	stereo := header(version1, layer3, 9, 0, 0, 0)
	for _, tt := range []struct {
		name   string
		header []byte
		size   int // Of the side information.
		begins []int
		silent int // Frames made silent.
	}{
		{"nothing missing", stereo, 32, []int{0, 300}, 0},
		{"one frame", stereo, 32, []int{100, 300, 511}, 1},
		{"two frames", stereo, 32, []int{470, 479, 493, 484}, 2},
		{"mono", header(version1, layer3, 9, 0, 0, 3), 17, []int{1, 2}, 1},
		{"MPEG-2", header(version2, layer3, 8, 0, 0, 0), 17, []int{255, 180}, 1},
		{"MPEG-2 mono", header(version2, layer3, 8, 0, 0, 3), 9, []int{255, 180}, 1},
	} {
		for _, together := range []bool{false, true} {
			var frames, chunks [][]byte
			for _, b := range tt.begins {
				frames = append(frames, busy(t, tt.header, b))
			}
			chunks = frames
			if together {
				chunks = [][]byte{slices.Concat(frames...)}
			}
			before := slices.Concat(frames...)
			var applied Seam
			var whole []byte
			for _, c := range chunks {
				a := applied.Apply(c)
				if &a[0] != &c[0] && bytes.Equal(a, c) {
					t.Errorf("%s: Apply copied a chunk it did not change", tt.name)
				}
				whole = append(whole, a...)
			}
			var s Seam
			var out [][]byte
			for _, c := range chunks {
				out = s.Next(out, c)
			}
			if !s.Done() {
				t.Errorf("%s: the seam is not done", tt.name)
			}
			if !bytes.Equal(slices.Concat(chunks...), before) {
				t.Errorf("%s: the seam changed the stream's own data", tt.name)
			}
			got := slices.Concat(out...)
			if !bytes.Equal(whole, got) {
				t.Errorf("%s: Apply gives other data than Next", tt.name)
			}
			for i, f := range frames {
				g := got[:len(f)]
				got = got[len(f):]
				if i >= tt.silent {
					if !bytes.Equal(g, f) {
						t.Errorf("%s: frame %d, which needs nothing that is missing, was changed", tt.name, i)
					}
					continue
				}
				if !Silent(g) || !Standalone(g) {
					t.Errorf("%s: frame %d still holds audio or refers to other frames", tt.name, i)
				}
				end := headerLen + tt.size
				if !bytes.Equal(g[:headerLen], f[:headerLen]) || !bytes.Equal(g[end:], f[end:]) || slices.Max(g[headerLen:end]) != 0 {
					t.Errorf("%s: more or less than the side information of frame %d was cleared", tt.name, i)
				}
			}
		}
	}
}

// TestSeamCRC checks the CRC of an emptied frame against one worked out
// bit by bit, as ISO/IEC 11172-3 section 2.4.3.1 describes.
func TestSeamCRC(t *testing.T) {
	f := busy(t, withCRC(frameOf(t, header(version1, layer3, 9, 0, 0, 0)))[:headerLen], 400)
	var s Seam
	got := slices.Concat(s.Next(nil, f)...)
	want := uint32(0xFFFF)
	for _, b := range slices.Concat(got[2:4], got[6:38]) {
		for i := 7; i >= 0; i-- {
			top := want >> 15 & 1
			want = want << 1 & 0xFFFF
			if top != uint32(b>>i&1) {
				want ^= 0x8005
			}
		}
	}
	if sum := uint32(got[4])<<8 | uint32(got[5]); sum != want {
		t.Errorf("the CRC is %04x, want %04x", sum, want)
	}
	if !Silent(got) {
		t.Error("the frame is not silent")
	}
}

// FuzzSeam checks that Seam passes on as many bytes as it is given, with
// any data.
func FuzzSeam(f *testing.F) {
	f.Add(busy(f, header(version1, layer3, 9, 0, 0, 0), 470))
	f.Add(busy(f, header(version2, layer3, 8, 0, 0, 3), 200))
	f.Add([]byte{0xFF, 0xFB, 0x90})
	f.Fuzz(func(t *testing.T, chunk []byte) {
		before := slices.Clone(chunk)
		var s Seam
		n := 0
		for _, part := range s.Next(nil, chunk) {
			n += len(part)
		}
		if n != len(chunk) {
			t.Errorf("%d bytes came out of %d", n, len(chunk))
		}
		if !bytes.Equal(before, chunk) {
			t.Error("the chunk was changed")
		}
	})
}
