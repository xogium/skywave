// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package codectest

// BitWriter builds bytes field by field, most significant bit first, as
// MPEG audio, AAC and FLAC lay out their fields, for tests that build
// frames from a specification's syntax.
type BitWriter struct {
	b []byte
	n int // Bits written.
}

// Write appends the low n bits of v.
func (w *BitWriter) Write(v uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		w.b[len(w.b)-1] |= byte(v>>i&1) << (7 - w.n%8)
		w.n++
	}
}

// WriteInt appends the low n bits of v, which must not be negative, n
// being at most 32.
func (w *BitWriter) WriteInt(v, n int) {
	for i := n - 1; i >= 0; i-- {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		if v>>i&1 == 1 {
			w.b[len(w.b)-1] |= 0x80 >> (w.n % 8)
		}
		w.n++
	}
}

// Len returns the number of bits written.
func (w *BitWriter) Len() int { return w.n }

// Bytes returns what was written, the last byte padded with zeros.
func (w *BitWriter) Bytes() []byte { return w.b }
