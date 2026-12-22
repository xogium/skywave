// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package mp3test builds MP3 frames for tests.
package mp3test

import "bytes"

// FrameSize is the size of the frames Frame returns.
const FrameSize = 417

// Frame returns an MPEG-1 Layer III frame at 128 kbit/s and 44.1 kHz
// without padding, 417 bytes and 1152 samples, whose payload is filled
// with fill but for its main_data_begin, the first 9 bits, which is 0:
// the frame needs no data of the frames before it.
func Frame(fill byte) []byte {
	f := bytes.Repeat([]byte{fill}, FrameSize)
	copy(f, []byte{0xFF, 0xFB, 0x90, 0x00, 0x00})
	f[5] &= 0x7F
	return f
}
