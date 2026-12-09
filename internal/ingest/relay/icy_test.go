// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package relay

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

// icyStream interleaves audio with blocks every metaint bytes, each block
// given as its data padded to whole units.
func icyStream(audio []byte, metaint int, blocks ...string) []byte {
	var out []byte
	for i := 0; len(audio) > 0; i++ {
		n := min(metaint, len(audio))
		out = append(out, audio[:n]...)
		audio = audio[n:]
		if n < metaint {
			break
		}
		block := ""
		if i < len(blocks) {
			block = blocks[i]
		}
		units := (len(block) + 15) / 16
		out = append(out, byte(units)) //nolint:gosec // Test blocks are short: a few units.
		out = append(out, block...)
		out = append(out, make([]byte, units*16-len(block))...)
	}
	return out
}

func TestICYReader(t *testing.T) {
	audio := bytes.Repeat([]byte("0123456789"), 10)
	stream := icyStream(audio, 16, "StreamTitle='A';", "", "StreamTitle='B';")
	var blocks []string
	r := newICYReader(iotest.OneByteReader(bytes.NewReader(stream)), 16, func(b []byte) {
		blocks = append(blocks, string(bytes.TrimRight(b, "\x00")))
	})
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, audio) {
		t.Errorf("the audio read is %q, %v; want the audio alone", got, err)
	}
	if len(blocks) != 2 || blocks[0] != "StreamTitle='A';" || blocks[1] != "StreamTitle='B';" {
		t.Errorf("the blocks read are %q", blocks)
	}
}

func TestICYReaderTruncatedBlock(t *testing.T) {
	stream := append(bytes.Repeat([]byte{1}, 8), 2, 'S', 't')
	r := newICYReader(bytes.NewReader(stream), 8, func([]byte) {})
	_, err := io.ReadAll(r)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a stream that ends inside a block gave %v", err)
	}
}

// FuzzICYReader checks that reading any stream through an icyReader never
// panics and returns no more audio than the stream held.
func FuzzICYReader(f *testing.F) {
	f.Add(icyStream(bytes.Repeat([]byte{7}, 100), 16, "StreamTitle='x';"), 16)
	f.Add([]byte{0xff, 0xff, 0xff}, 1)
	f.Fuzz(func(t *testing.T, data []byte, metaint int) {
		if metaint < 1 || metaint > MaxMetaint {
			return
		}
		blocks := 0
		r := newICYReader(bytes.NewReader(data), metaint, func(b []byte) {
			if len(b) == 0 || len(b)%16 != 0 {
				t.Fatalf("a block of %d bytes was handed on", len(b))
			}
			blocks += len(b) + 1
		})
		got, _ := io.ReadAll(r)
		if len(got)+blocks > len(data) {
			t.Fatalf("read %d bytes of audio and %d of blocks from %d bytes", len(got), blocks, len(data))
		}
	})
}
