// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package httpstream

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/codec/ogg/oggtest"
	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/mount"
	"github.com/xogium/skywave/internal/stream"
)

// writeOpus attaches an Ogg Opus source of so many channels to m and
// writes the headers of its stream, then packets of 20 ms, one to a
// page.
func writeOpus(t *testing.T, m *mount.Mount, channels byte, packets int) *mount.Source {
	t.Helper()
	src, err := m.Attach("audio/ogg", func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(src.Close)
	head := append([]byte("OpusHead"), 1, channels, 0x38, 0x01)
	head = binary.LittleEndian.AppendUint32(head, 48000)
	head = append(head, 0, 0, 0)
	const bos = 2
	src.WriteMedia(oggtest.Page(7, 0, bos, 0, false, head), false, stream.Media{})
	src.WriteMedia(oggtest.Page(7, 1, 0, 0, false, []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")), false, stream.Media{})
	for i := range packets {
		pkt := bytes.Repeat([]byte{byte(i)}, 60)
		pkt[0] = 31 << 3
		src.WriteMedia(oggtest.Page(7, uint32(i+2), 0, int64(960*(i+1)), false, pkt), true, stream.Media{Samples: 960, Rate: 48000})
	}
	return src
}

// TestHLSInitOfCurrentSegment changes a stream from stereo to mono, which
// takes another initialization segment, and fetches it while the first
// segment that uses it is still being cut: the playlist lists that
// segment's parts already, which cannot be decoded without it.
func TestHLSInitOfCurrentSegment(t *testing.T) {
	h := newLowLatencyHarness(t)
	writeOpus(t, h.mount, 2, 120).Close()
	writeOpus(t, h.mount, 1, 30)

	r := h.get(t, http.MethodGet, h.open(t))
	parts := hlstest.CheckMedia(t, r.body)
	if len(parts.Parts) == 0 {
		t.Fatalf("the playlist lists no part of the segment being cut:\n%s", r.body)
	}
	var inits int
	for line := range strings.Lines(string(r.body)) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), `#EXT-X-MAP:URI="`)
		if !ok {
			continue
		}
		inits++
		uri := strings.TrimSuffix(rest, `"`)
		if got := h.get(t, http.MethodGet, "/live/"+uri); got.status != http.StatusOK || got.header.Get("Content-Type") != "audio/mp4" || !bytes.Contains(got.body, []byte("moov")) {
			t.Errorf("the initialization segment %s answered %d %v", uri, got.status, got.header)
		}
	}
	if inits != 2 {
		t.Errorf("the playlist names %d initialization segments, want 2:\n%s", inits, r.body)
	}
}
