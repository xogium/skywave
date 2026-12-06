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
// forwarded bytes that are not whole frames of one key each.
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
			checkFrames(t, parse, pending[skip:skip+n])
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

// checkFrames fails t unless run is a sequence of whole frames that
// share one key.
func checkFrames(t testing.TB, parse codec.ParseFunc, run []byte) {
	t.Helper()
	var key uint32
	for at := 0; at < len(run); {
		h, st := parse(run[at:])
		if st != codec.Valid || h.Skip || h.Length <= 0 || at+h.Length > len(run) {
			t.Fatalf("forwarded bytes at offset %d are not a whole frame: %+v, %v", at, h, st)
		}
		if at == 0 {
			key = h.Key
		} else if h.Key != key {
			t.Fatalf("a forwarded run mixes keys %d and %d", key, h.Key)
		}
		at += h.Length
	}
}
