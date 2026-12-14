// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"github.com/xogium/skywave/internal/meta"
)

// icyState tracks where a listener is between two ICY metadata blocks.
type icyState struct {
	// title is the metadata of the data being spliced, as the reader
	// reported it, or nil while that data has none.
	title *meta.Block
	// interval is the number of stream bytes between two blocks, and
	// until the number left before the next.
	interval int
	until    int
	// none is the shared empty block.
	none []byte
	// shown is the metadata the last blocks carried, nil while none has
	// carried any, and sent how many blocks in a row have carried it.
	shown *meta.Block
	sent  int
}

// splice appends the stream slices in data to dst, with a metadata block
// after every interval bytes of stream. A slice that crosses a block's
// position is sent as two subslices of the same shared data; nothing is
// copied.
func (s *icyState) splice(dst, data [][]byte) [][]byte {
	for _, d := range data {
		for len(d) >= s.until {
			dst = append(dst, d[:s.until], s.block())
			d = d[s.until:]
			s.until = s.interval
		}
		if len(d) > 0 {
			dst = append(dst, d)
			s.until -= len(d)
		}
	}
	return dst
}

// noTitle is the metadata that clears the title a player shows.
var noTitle = meta.NewBlock("")

// block returns the metadata block to send now: the block of the data
// just before it, so that a listener behind the newest data receives the
// metadata of the audio it is receiving. Metadata is sent in icyRepeats
// blocks in a row once the listener joins or the metadata changes, and
// the empty block is sent after that and while the data has none. Players
// read the empty block as no change, so when the data goes from having
// metadata to having none, such as after a pre-roll with a title, noTitle
// is sent the same way.
func (s *icyState) block() []byte {
	b := s.title
	if b == nil {
		if s.shown == nil {
			return s.none
		}
		b = noTitle
	}
	if !b.Equal(s.shown) {
		s.shown, s.sent = b, 0
	}
	if s.sent >= icyRepeats {
		return s.none
	}
	s.sent++
	return b.Bytes()
}
