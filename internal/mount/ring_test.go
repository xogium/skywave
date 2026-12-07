// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package mount

import (
	"fmt"
	"testing"

	"github.com/xogium/skywave/internal/stream"
)

// held returns how many bytes of data r holds.
func held(r *stream.Ring, slots int) int {
	n := 0
	for _, b := range r.Last(slots + 1) {
		n += len(b)
	}
	return n
}

// TestRingHoldsBufferSize fills a mount's ring with small chunks, the
// sizes of single MP3 and AAC frames and one-packet Ogg Opus pages, and
// checks that buffer_size, not the slot count, limits what it holds.
func TestRingHoldsBufferSize(t *testing.T) {
	for _, size := range []int{65536, 1 << 20} {
		for _, chunk := range []int{minChunk, 104, 153, 209, 418} {
			t.Run(fmt.Sprintf("buffer %d chunk %d", size, chunk), func(t *testing.T) {
				slots := ringSlots(size)
				r := stream.NewRing(size, slots, 0)
				for range 2 * size / chunk {
					r.Append(make([]byte, chunk))
				}
				want := size - size%chunk
				if got := held(r, slots); got != want {
					t.Errorf("the ring holds %d bytes in chunks of %d, want %d of its %d-byte limit", got, chunk, want, size)
				}
			})
		}
	}
}

// TestRingBelowMinChunk checks the documented limit: chunks smaller than
// minChunk run out of slots before they fill buffer_size.
func TestRingBelowMinChunk(t *testing.T) {
	const size, chunk = 65536, minChunk / 2
	slots := ringSlots(size)
	r := stream.NewRing(size, slots, 0)
	for range 2 * size / chunk {
		r.Append(make([]byte, chunk))
	}
	if got, want := held(r, slots), slots*chunk; got != want {
		t.Errorf("the ring holds %d bytes in chunks of %d, want %d, its %d slots full", got, chunk, want, slots)
	}
}
