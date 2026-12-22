// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package flactest builds native FLAC stream parts for tests, following
// RFC 9639. Frames carry valid headers and CRCs around a payload that is
// not real audio, which is all a framer looks at.
package flactest

// StreamInfo returns a STREAMINFO metadata block, with the last-block
// flag when last is set, for 44.1 kHz stereo 16-bit audio in blocks of
// 4096 samples.
func StreamInfo(last bool) []byte {
	b := []byte{0, 0, 0, 34}
	if last {
		b[0] = 0x80
	}
	body := make([]byte, 34)
	body[0], body[1] = 0x10, 0x00 // Minimum block size 4096.
	body[2], body[3] = 0x10, 0x00 // Maximum block size 4096.
	// 44100 Hz in 20 bits, 2 channels as 1 in 3 bits, 16 bits as 15 in 5.
	body[10], body[11], body[12] = 0x0A, 0xC4, 0x42
	body[13] = 0xF0
	return append(b, body...)
}

// StreamInfo48 returns the block of StreamInfo for 48 kHz.
func StreamInfo48(last bool) []byte {
	b := StreamInfo(last)
	b[4+10], b[4+11], b[4+12] = 0x0B, 0xB8, 0x02
	return b
}

// Block returns a metadata block of type kind holding body.
func Block(kind byte, last bool, body []byte) []byte {
	if last {
		kind |= 0x80
	}
	n := len(body)
	return append([]byte{kind, byte(n >> 16), byte(n >> 8), byte(n)}, body...) //nolint:gosec // The length is cut to its 24-bit field on purpose.
}

// Frame returns a frame with frame number num, 4096 samples of 44.1 kHz
// stereo 16-bit audio, and a payload of payloadLen bytes of fill.
func Frame(num byte, payloadLen int, fill byte) []byte { return frame(9, num, payloadLen, fill) }

// Frame48 returns the frame of Frame for 48 kHz.
func Frame48(num byte, payloadLen int, fill byte) []byte { return frame(10, num, payloadLen, fill) }

// frame returns the frame of Frame with the sample rate code rate.
func frame(rate, num byte, payloadLen int, fill byte) []byte {
	// Sync and fixed blocking; block size code 12 (4096) and the rate
	// code; left/side stereo, 16 bits; the frame number.
	h := []byte{0xFF, 0xF8, 0xC0 | rate, 0x88, num & 0x7F}
	h = append(h, CRC8(h))
	for range payloadLen {
		h = append(h, fill)
	}
	c := CRC16(h)
	return append(h, byte(c>>8), byte(c&0xFF))
}

// CRC8 is the frame header CRC: polynomial 0x07, starting at 0.
func CRC8(b []byte) byte {
	var c byte
	for _, v := range b {
		c ^= v
		for range 8 {
			if c&0x80 != 0 {
				c = c<<1 ^ 0x07
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// CRC16 is the frame CRC: polynomial 0x8005, starting at 0, computed bit
// by bit, unlike package flac's table, so each checks the other.
func CRC16(b []byte) uint16 {
	var c uint16
	for _, v := range b {
		c ^= uint16(v) << 8
		for range 8 {
			if c&0x8000 != 0 {
				c = c<<1 ^ 0x8005
			} else {
				c <<= 1
			}
		}
	}
	return c
}
