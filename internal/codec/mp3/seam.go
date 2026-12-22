// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mp3

import (
	"bytes"
	"slices"

	"github.com/xogium/skywave/internal/codec"
)

// maxReservoir is the most bytes of earlier frames a layer III frame can
// refer to: the largest main_data_begin.
const maxReservoir = 1<<9 - 1

// Seam makes the start of a layer III stream that is joined partway safe
// to play after another stream. A frame's audio data may begin in the
// frames before it, up to main_data_begin bytes back. At a seam, a
// decoder still holds the other stream's data there, and plays it as if
// it belonged to the frame, which is heard as a loud click. Seam gives
// each such frame empty side information, so that it decodes to silence
// while still carrying the data that later frames refer to.
//
// The zero Seam is ready to use, at the start of the stream.
type Seam struct {
	// held is how much main data of this stream the decoder has.
	held int
	done bool
}

// Done reports whether every later frame can be played as it is, so that
// Next need not be called again.
func (s *Seam) Done() bool { return s.done }

// Next appends chunk, the next whole frames of the stream, to dst. What
// it changes it writes to memory of its own; everything else of chunk is
// shared and not copied. Once it meets data that is not a layer III
// frame, it passes everything on unchanged.
func (s *Seam) Next(dst [][]byte, chunk []byte) [][]byte {
	for !s.done && len(chunk) > 0 {
		f, ok := sideInfo(chunk)
		if !ok {
			s.done = true
			break
		}
		begin := int(chunk[f.start])
		if f.mpeg1 {
			begin = begin<<1 | int(chunk[f.start+1]>>7)
		}
		if begin <= s.held {
			// From here on, the stream's own frames fill the reservoir
			// as its encoder meant them to.
			s.done = true
			break
		}
		dst = append(dst, emptied(chunk[:f.end], f), chunk[f.end:f.length:f.length])
		s.held = min(s.held+f.length-f.end, maxReservoir)
		chunk = chunk[f.length:]
	}
	if len(chunk) > 0 {
		dst = append(dst, chunk)
	}
	return dst
}

// Apply returns chunk, the next whole frames of the stream, as Next
// changes them: chunk itself when nothing changes, and otherwise a copy.
func (s *Seam) Apply(chunk []byte) []byte {
	if s.done {
		return chunk
	}
	parts := s.Next(nil, chunk)
	if len(parts) == 1 {
		return parts[0]
	}
	return bytes.Join(parts, nil)
}

// layout is where a layer III frame's side information is.
type layout struct {
	start, end, length int
	mpeg1, crc         bool
}

// sideInfo returns the layout of the layer III frame at the start of b,
// and false when there is no such whole frame. The side information
// takes 32 bytes in MPEG-1 stereo, 17 in MPEG-1 mono and MPEG-2 stereo,
// and 9 in MPEG-2 mono (ISO/IEC 11172-3 and 13818-3).
func sideInfo(b []byte) (layout, bool) {
	h, st := Parse(b)
	if st != codec.Valid || h.Skip || h.Length > len(b) || int(b[1]>>1)&3 != layer3 {
		return layout{}, false
	}
	f := layout{start: headerLen, length: h.Length, mpeg1: int(b[1]>>3)&3 == version1, crc: b[1]&1 == 0}
	if f.crc {
		f.start += 2
	}
	size := 17
	switch {
	case f.mpeg1 && h.Channels == 2:
		size = 32
	case !f.mpeg1 && h.Channels == 1:
		size = 9
	}
	f.end = f.start + size
	return f, f.end <= f.length
}

// emptied returns a copy of head, the start of a frame up to the end of
// its side information, with side information that says the frame holds
// no data: every field zero, main_data_begin and each part2_3_length
// among them, and the CRC to match.
func emptied(head []byte, f layout) []byte {
	out := slices.Clone(head)
	clear(out[f.start:])
	if f.crc {
		// It covers the header's last two bytes and the side information.
		sum := crc16(crc16(0xFFFF, out[2:headerLen]), out[f.start:])
		out[headerLen], out[headerLen+1] = byte(sum>>8), byte(sum&0xFF)
	}
	return out
}

// crc16 continues the CRC of MPEG audio, whose polynomial is 0x8005, with
// b.
func crc16(sum uint16, b []byte) uint16 {
	for _, v := range b {
		sum ^= uint16(v) << 8
		for range 8 {
			if sum&0x8000 != 0 {
				sum = sum<<1 ^ 0x8005
			} else {
				sum <<= 1
			}
		}
	}
	return sum
}
