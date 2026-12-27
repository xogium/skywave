// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package icecast

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/xogium/skywave/internal/codec/mp3/mp3test"
	"github.com/xogium/skywave/internal/eventually"
)

// TestSourceReadInBatches sends frames one by one with each kind of
// HTTP/1 request a source can make, and checks that they all arrive with
// far fewer reads than frames.
func TestSourceReadInBatches(t *testing.T) {
	const auth = "\r\nHost: example.com\r\nContent-Type: audio/mpeg\r\nAuthorization: "
	whole := func(b []byte) []byte { return b }
	for _, tt := range []struct {
		name, head string
		frame      func([]byte) []byte
	}{
		{"SOURCE", "SOURCE /live HTTP/1.0" + auth, whole},
		{"PUT without a length", "PUT /live HTTP/1.1" + auth, whole},
		{"chunked PUT", "PUT /live HTTP/1.1\r\nTransfer-Encoding: chunked" + auth, func(b []byte) []byte {
			return fmt.Appendf(nil, "%x\r\n%s\r\n", len(b), b)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, 5*time.Second)
			c, br := h.dial(t)
			start := time.Now()
			send(t, c, "%s%s\r\n\r\n", tt.head, basic("source", password))
			const frames = 60
			var want []byte
			for i := range frames {
				f := mp3test.Frame(byte(i + 1))
				want = append(want, f...)
				if _, err := c.Write(tt.frame(f)); err != nil {
					t.Fatal(err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			_ = readStatus(t, br)
			// The splitter keeps the last frame until it sees the next.
			whole := want[:len(want)-mp3test.FrameSize]
			eventually.True(t, 5*time.Second, "the frames to reach the ring", func() bool { return bytes.HasPrefix([]byte(received(h)), whole) })
			// A slow machine spreads the frames over more batches. The
			// head takes a few reads more, and each frame of the first
			// 100 ms, before the source's pace is known, one.
			limit := int64(time.Since(start)/(100*time.Millisecond)) + 16
			if got := h.reads.Load(); got > limit {
				t.Errorf("%d frames took %d reads, want at most %d", frames, got, limit)
			}
		})
	}
}
