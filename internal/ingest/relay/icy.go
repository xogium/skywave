// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package relay pulls streams from other servers and serves them as
// local mounts: its own HTTP/1.0 client reads Icecast, RSAS, Shoutcast
// and Skywave responses, ICY metadata is taken out of the stream, and
// each relay reconnects with backoff for as long as it is configured.
package relay

import (
	"errors"
	"fmt"
	"io"
)

// icyReader reads a stream with ICY metadata blocks interleaved: after
// every metaint bytes of audio comes a length byte, giving the block's
// size in units of 16 bytes, and the block. Read returns the audio
// alone, and hands each block that is not empty to onBlock.
type icyReader struct {
	r       io.Reader
	metaint int
	// left is how much audio comes before the next block.
	left    int
	block   [255 * 16]byte
	onBlock func(data []byte)
}

// newICYReader returns an icyReader for r with metaint bytes of audio
// between blocks.
func newICYReader(r io.Reader, metaint int, onBlock func([]byte)) *icyReader {
	return &icyReader{r: r, metaint: metaint, left: metaint, onBlock: onBlock}
}

// Read reads audio into p, reading the block that falls due first.
func (ir *icyReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if ir.left == 0 {
		var size [1]byte
		if _, err := io.ReadFull(ir.r, size[:]); err != nil {
			return 0, err
		}
		n := int(size[0]) * 16
		if _, err := io.ReadFull(ir.r, ir.block[:n]); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return 0, fmt.Errorf("the stream ended inside an ICY metadata block: %w", err)
		}
		if n > 0 {
			ir.onBlock(ir.block[:n])
		}
		ir.left = ir.metaint
	}
	n, err := ir.r.Read(p[:min(len(p), ir.left)])
	ir.left -= n
	return n, err
}
