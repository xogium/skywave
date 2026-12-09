// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package hls

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/xogium/skywave/internal/hls/hlstest"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/stream"
)

// entry returns a metadata block of song with fields, given as name and
// value pairs.
func entry(t *testing.T, song string, fields ...string) *meta.Block {
	t.Helper()
	var f meta.Fields
	for pair := range slices.Chunk(fields, 2) {
		if err := f.Set(pair[0], pair[len(pair)-1]); err != nil {
			t.Fatal(err)
		}
	}
	return meta.NewEntry(song, &f)
}

func TestMetadataTag(t *testing.T) {
	for _, c := range []struct {
		name string
		md   *meta.Block
		want map[string]string
	}{
		{"none", nil, nil},
		{"song only", meta.NewBlock("Artist - Song"), map[string]string{"TIT2": "Artist - Song"}},
		{"every field", entry(t, "Ünïcode - Title",
			"artist", "Ünïcode", "title", "Title", "album", "Album", "year", "2004-05-01",
			"artwork_url", "https://example.com/art/é 1.jpg", "genre", "Score", "tracknumber", "08"),
			map[string]string{"TIT2": "Title", "TPE1": "Ünïcode", "TALB": "Album", "TDRC": "2004-05-01",
				"WXXX": "https://example.com/art/%C3%A9%201.jpg"}},
		{"year that is no date", entry(t, "Song", "year", "circa 2004"), map[string]string{"TIT2": "Song"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tag := metadataTag(nil, c.md)
			if c.want == nil {
				if len(tag) != 0 {
					t.Fatalf("a tag of %d bytes for no metadata", len(tag))
				}
				return
			}
			if got := hlstest.Frames(t, tag); !maps.Equal(got, c.want) {
				t.Errorf("frames %q, want %q", got, c.want)
			}
		})
	}
}

func TestISO8601Years(t *testing.T) {
	for v, want := range map[string]bool{
		"2004": true, "2004-05": true, "2004-05-01": true, "2004-05-01T12": true, "2004-05-01T12:30:15": true,
		"04": false, "2004-5": false, "2004/05/01": false, "2004-05-01 12:30": false, "2004-05-01T12:30:15Z": false,
	} {
		if isID3Time(v) != want {
			t.Errorf("isID3Time(%q) = %t, want %t", v, !want, want)
		}
	}
}

// TestPackedMetadata checks that each packed audio segment carries its
// metadata in a second ID3 tag after its timestamp, that a change of
// metadata ends the segment being cut, that metadata that is equal but
// sent again does not, and that EXTINF carries the song.
func TestPackedMetadata(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/aac")
	a, b := entry(t, "A - One", "artist", "A", "title", "One"), meta.NewBlock("B - Two")
	frames := aacFrames(300)
	for i, f := range frames {
		md := a
		switch {
		case i >= 100:
			md = b
		case i >= 50:
			md = entry(t, "A - One", "artist", "A", "title", "One") // The same, anew.
		}
		s.Chunk(f, true, stream.Media{}, nil, md)
	}
	s.End()
	snap := s.Snapshot()
	want := []struct {
		frames int
		title  string
	}{{100, "One"}, {172, "B - Two"}, {28, "B - Two"}}
	if len(snap.Segments) != len(want) {
		t.Fatalf("%d segments, want %d", len(snap.Segments), len(want))
	}
	for i, seg := range snap.Segments {
		_, rest := hlstest.Timestamp(t, seg.Data)
		frames, audio := hlstest.Metadata(t, rest)
		if frames["TIT2"] != want[i].title || len(audio) != want[i].frames*200 || audio[0] != 0xFF {
			t.Errorf("segment %d: frames %q and %d bytes of audio, want TIT2 %q and %d frames", i, frames, len(audio), want[i].title, want[i].frames)
		}
	}
	m := hlstest.CheckMedia(t, snap.AppendMedia(nil, segURI))
	if m.Segments[0].Title != "A - One" || m.Segments[1].Title != "B - Two" {
		t.Errorf("EXTINF titles %q and %q", m.Segments[0].Title, m.Segments[1].Title)
	}
	// A stream without metadata has no metadata tag and no title.
	s = NewSegmenter(fourSeconds, 0)
	s.Start("audio/aac")
	feed(s, aacFrames(10), 1, 44100, 1024)
	s.End()
	seg := s.Snapshot().Segments[0]
	if _, rest := hlstest.Timestamp(t, seg.Data); rest[0] != 0xFF || seg.Song != "" {
		t.Errorf("a segment without metadata has %x after its timestamp and the song %q", rest[:3], seg.Song)
	}
}

// TestFMP4Metadata checks that an fMP4 segment carries its metadata in
// an emsg box timed at its decode time, and that a segment without
// metadata has none.
func TestFMP4Metadata(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/ogg")
	md := entry(t, "Artist - Title", "artist", "Artist", "title", "Title", "artwork_url", "https://example.com/a.jpg")
	oggOpus(s, 1, 2, 312, 100)
	opusPagesWith(s, 1, 4, 100, md)
	s.End()
	segs := s.Snapshot().Segments
	if len(segs) != 2 {
		t.Fatalf("%d segments, want 2", len(segs))
	}
	if got := hlstest.EmsgMetadata(t, segs[0].Data); got != nil {
		t.Errorf("a segment without metadata has an emsg box with %q", got)
	}
	want := map[string]string{"TIT2": "Title", "TPE1": "Artist", "WXXX": "https://example.com/a.jpg"}
	if got := hlstest.EmsgMetadata(t, segs[1].Data); !maps.Equal(got, want) {
		t.Errorf("emsg frames %q, want %q", got, want)
	}
	if got := hlstest.DecodeTime(t, segs[1].Data); got != 100*960 {
		t.Errorf("the segment after the change decodes at %d, want %d", got, 100*960)
	}
	m := hlstest.CheckMedia(t, s.Snapshot().AppendMedia(nil, segURI))
	if m.Segments[1].Title != "Artist - Title" {
		t.Errorf("EXTINF title %q", m.Segments[1].Title)
	}
}

// TestTitleInjection checks that a song holding line breaks cannot add
// lines to a media playlist, such as a tag ending the playlist or the
// URI of a segment of the attacker's choosing.
func TestTitleInjection(t *testing.T) {
	s := NewSegmenter(fourSeconds, 0)
	s.Start("audio/aac")
	md := meta.NewBlock("Song\n#EXT-X-ENDLIST\r\nhttps://attacker.example.net/x.aac\u2028\x85#EXT-X-KEY:METHOD=AES-128")
	for _, f := range aacFrames(200) {
		s.Chunk(f, true, stream.Media{}, nil, md)
	}
	s.End()
	playlist := string(s.Snapshot().AppendMedia(nil, segURI))
	for line := range strings.Lines(playlist) {
		if strings.HasPrefix(line, "#EXT-X-ENDLIST") || strings.HasPrefix(line, "#EXT-X-KEY") || strings.HasPrefix(line, "https://") {
			t.Errorf("the song added the line %q to the playlist:\n%s", line, playlist)
		}
	}
	// RFC 8216 ends lines only with LF or CRLF; U+2028 may stay.
	for _, sep := range []string{"\r", "\x85"} {
		if strings.Contains(playlist, sep) {
			t.Errorf("the playlist holds the line separator %q:\n%q", sep, playlist)
		}
	}
	hlstest.CheckMedia(t, []byte(playlist))
}
