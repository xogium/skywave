// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package codectest checks framers in tests and fuzz targets.
package codectest

import (
	"testing"

	"github.com/xogium/skywave/internal/codec"
)

// CheckSplit feeds stream to a splitter for parse in pieces of step
// bytes and fails t if Split misbehaves: a result outside the input, or
// forwarded bytes that are not the whole units Units reports, each a
// frame parse accepts at its place in the input, all of one key.
func CheckSplit(t testing.TB, parse codec.ParseFunc, stream []byte, step int) {
	t.Helper()
	s := codec.NewSplitter(parse)
	var pending []byte
	for {
		take := min(step, len(stream))
		pending = append(pending, stream[:take]...)
		stream = stream[take:]
		for {
			skip, n := s.Split(pending)
			if skip < 0 || n < 0 || skip+n > len(pending) {
				t.Fatalf("Split returned skip=%d n=%d for %d bytes", skip, n, len(pending))
			}
			checkUnits(t, parse, pending[skip:], n, s.Units())
			pending = pending[skip+n:]
			if skip == 0 && n == 0 {
				break
			}
		}
		if take == 0 {
			return
		}
	}
}

// checkUnits fails t unless the first n bytes of b are the units of
// lengths lens, each a frame that parse accepts given the bytes after
// it, all sharing one key.
func checkUnits(t testing.TB, parse codec.ParseFunc, b []byte, n int, lens []int) {
	t.Helper()
	if n == 0 {
		return
	}
	var key uint32
	at := 0
	for i, l := range lens {
		h, st := parse(b[at:])
		if st != codec.Valid || h.Skip || h.Length != l || l <= 0 {
			t.Fatalf("forwarded unit %d at offset %d is not a whole frame of %d bytes: %+v, %v", i, at, l, h, st)
		}
		if i == 0 {
			key = h.Key
		} else if h.Key != key {
			t.Fatalf("a forwarded run mixes keys %d and %d", key, h.Key)
		}
		at += l
	}
	if at != n {
		t.Fatalf("Units adds up to %d bytes, but Split forwarded %d", at, n)
	}
}
