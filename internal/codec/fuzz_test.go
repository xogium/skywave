// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package codec_test

import (
	"bytes"
	"testing"

	"github.com/xogium/skywave/internal/codec"
	"github.com/xogium/skywave/internal/codec/codectest"
)

// toy is the toy format of the package's own tests: 0xAA, a length of
// at least 3, a key.
func toy(b []byte) (codec.Header, codec.Status) {
	if len(b) > 0 && b[0] == 'I' {
		return codec.ID3v2(b)
	}
	switch {
	case len(b) == 0:
		return codec.Header{}, codec.Short
	case b[0] != 0xAA:
		return codec.Header{}, codec.Invalid
	case len(b) < 3:
		return codec.Header{}, codec.Short
	case b[1] < 3:
		return codec.Header{}, codec.Invalid
	}
	return codec.Header{Length: int(b[1]), Key: uint32(b[2])}, codec.Valid
}

func frame(n, k byte) []byte {
	f := bytes.Repeat([]byte{0x55}, int(n))
	f[0], f[1], f[2] = 0xAA, n, k
	return f
}

func FuzzSplit(f *testing.F) {
	three := func(n, k byte) []byte { return bytes.Repeat(frame(n, k), 3) }
	f.Add(append(three(5, 1), frame(7, 1)...), uint8(3))
	f.Add(append([]byte{1, 0xAA, 9}, three(5, 1)...), uint8(1))
	f.Add(append([]byte("ID3\x04\x00\x00\x00\x00\x00\x02xx"), three(4, 2)...), uint8(5))
	f.Fuzz(func(t *testing.T, stream []byte, step uint8) {
		codectest.CheckSplit(t, toy, stream, int(step)+1)
	})
}
