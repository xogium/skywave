// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package codec

// Bits reads fields from a byte slice, most significant bit first, as
// MPEG audio, AAC and FLAC lay them out. Reading past the end of the
// slice yields zero bits and sets Over, so that a parser of untrusted
// data can read a run of fields and check once, never indexing outside
// the slice.
type Bits struct {
	b   []byte
	pos int // In bits.
	// Over is set once a read went past the end of the slice.
	Over bool
}

// NewBits returns a Bits that reads b from its first bit.
func NewBits(b []byte) *Bits { return &Bits{b: b} }

// Read returns the next n bits, n being at most 64, as an unsigned
// number.
func (r *Bits) Read(n int) uint64 {
	var v uint64
	for range n {
		v <<= 1
		if r.pos>>3 >= len(r.b) {
			r.Over = true
			continue
		}
		v |= uint64(r.b[r.pos>>3]>>(7-r.pos&7)) & 1
		r.pos++
	}
	return v
}

// ReadInt returns the next n bits, n being at most 32, as an int, for
// counts and sizes.
func (r *Bits) ReadInt(n int) int {
	v := 0
	for range min(n, 32) {
		v <<= 1
		if r.pos>>3 >= len(r.b) {
			r.Over = true
			continue
		}
		v |= int(r.b[r.pos>>3]>>(7-r.pos&7)) & 1
		r.pos++
	}
	return v
}

// Skip moves past the next n bits.
func (r *Bits) Skip(n int) {
	r.pos += n
	if r.pos > len(r.b)*8 {
		r.pos, r.Over = len(r.b)*8, true
	}
}

// Align moves to the next byte boundary, if not at one.
func (r *Bits) Align() { r.Skip(-r.pos & 7) }
