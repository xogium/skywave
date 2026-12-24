// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package main

// icyCounter tells audio from ICY metadata in a stream that carries a
// metadata block after every interval bytes of audio. Each block starts
// with one byte that gives its length in units of 16 bytes. An interval
// of 0 means that the stream is audio alone.
type icyCounter struct {
	interval int
	// audio is how many bytes of audio are left before the next length
	// byte, and block how many bytes are left of the current block.
	audio, block int
}

func newICYCounter(interval int) *icyCounter {
	return &icyCounter{interval: interval, audio: interval}
}

// count returns how many bytes of p, the next bytes of the stream, are
// audio.
func (c *icyCounter) count(p []byte) int {
	if c.interval <= 0 {
		return len(p)
	}
	audio := 0
	for len(p) > 0 {
		switch {
		case c.block > 0:
			n := min(c.block, len(p))
			c.block -= n
			p = p[n:]
		case c.audio > 0:
			n := min(c.audio, len(p))
			c.audio -= n
			audio += n
			p = p[n:]
		default:
			c.block = 16 * int(p[0])
			c.audio = c.interval
			p = p[1:]
		}
	}
	return audio
}
