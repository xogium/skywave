// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

// Package audiofiletest builds audio files for tests. Their frames and
// pages are valid, around data that is not real audio.
package audiofiletest

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/xogium/skywave/internal/codec/flac/flactest"
	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
)

// MP3 returns n frames of 1152 samples at 44.1 kHz, frame i filled with a
// byte that makes it neither silent nor the same as the next, and that
// makes its data begin in the frames before it.
func MP3(n int) []byte {
	var b []byte
	for i := range n {
		f := mp3test.Frame(byte(1 + i%100))
		f[4], f[5] = f[6], f[6]
		b = append(b, f...)
	}
	return b
}

// FLAC returns a native FLAC file of n frames of 4096 samples at 44.1
// kHz, with a padding block that a stream leaves out.
func FLAC(n int) []byte {
	b := append([]byte("fLaC"), flactest.StreamInfo(false)...)
	b = append(b, flactest.Block(1, true, make([]byte, 50))...)
	for i := range n {
		b = append(b, flactest.Frame(byte(i%100), 40, byte(i%50))...)
	}
	return b
}

// ADTS returns n frames of AAC-LC in stereo at 44.1 kHz, of 1024 samples
// each.
func ADTS(n int) []byte {
	var b []byte
	for i := range n {
		b = append(b, 0xFF, 0xF1, 0x50, 0x80, 0x02, 0x1F, 0xFC, 0x21, 0x10, 0x04, 0x60, 0x8C, 0x1C, byte(i%100), 0, 0)
	}
	return b
}

// Opus returns an Ogg Opus file of n pages of one second each, with a
// comment header whose title is "Back soon", and its last page marked as
// such when ended is set.
func Opus(serial uint32, n int, ended bool) []byte {
	tags := []byte("OpusTags\x00\x00\x00\x00\x01\x00\x00\x00")
	tags = binary.LittleEndian.AppendUint32(tags, uint32(len("TITLE=Back soon")))
	tags = append(tags, "TITLE=Back soon"...)
	b := oggtest.Page(serial, 0, oggtest.BOS, 0, false, []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00"))
	b = append(b, oggtest.Page(serial, 1, 0, 0, false, tags)...)
	for i := range n {
		var flags byte
		if ended && i == n-1 {
			flags = oggtest.EOS
		}
		b = append(b, oggtest.Page(serial, uint32(2+i), flags, int64(i+1)*48000, false, oggtest.OpusSecond(byte(i))...)...)
	}
	return b
}

// Write writes data to a file called name in a directory of its own and
// returns its path.
func Write(t testing.TB, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
