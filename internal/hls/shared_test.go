// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// TestSharedPlaylist checks that each playlist of a snapshot is the one
// AppendLowLatency gives, with any suffix, and is encoded only once.
func TestSharedPlaylist(t *testing.T) {
	set := rewinding
	set.OnDisk, set.Part = false, 500*time.Millisecond
	s := NewSegmenter(set, 0)
	s.Start("audio/aac")
	feed(s, aacFrames(43*40+25), 1, 44100, 1024)
	snap := s.Snapshot()
	if len(snap.Segments) < 10 {
		t.Fatalf("there are only %d segments", len(snap.Segments))
	}
	seen := make(map[string]bool)
	for _, delta := range []bool{false, true} {
		for name, view := range map[string]func() *Snapshot{"short": func() *Snapshot { return snap }, "rewind": snap.Rewind} {
			for _, suffix := range []string{"", "?session=abc"} {
				p := view().Shared("../hls/live/", delta)
				var got bytes.Buffer
				if err := p.WriteWith(&got, suffix); err != nil {
					t.Fatal(err)
				}
				want := view().AppendLowLatency(nil, func(dst []byte, seq uint64, ext string) []byte {
					return append(segURI(append(dst, "../hls/live/"...), seq, ext), suffix...)
				}, func(dst []byte, seq uint64, index int, ext string) []byte {
					return append(partURI(append(dst, "../hls/live/"...), seq, index, ext), suffix...)
				}, delta)
				if !bytes.Equal(got.Bytes(), want) {
					t.Errorf("the %s playlist with delta %v and suffix %q is\n%s\nwant\n%s", name, delta, suffix, got.String(), want)
				}
				if p.Size(suffix) != got.Len() {
					t.Errorf("Size = %d for a playlist of %d bytes", p.Size(suffix), got.Len())
				}
				seen[got.String()] = true
			}
			if first := view().Shared("../hls/live/", delta); first != view().Shared("../hls/live/", delta) {
				t.Errorf("two requests for the %s playlist with delta %v did not share it", name, delta)
			}
		}
	}
	if len(seen) != 6 || !strings.Contains(string(snap.Rewind().Shared("", true).body), "EXT-X-SKIP") {
		t.Errorf("there are %d playlists, want the short one, the rewind and its delta update, each with and without a suffix", len(seen))
	}
}
